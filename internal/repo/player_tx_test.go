package repo

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/bigfish/go_orm_1/internal/repo/model"
	"github.com/bigfish/go_orm_1/internal/testutil/testdb"
	"gorm.io/gorm"
)

func newPlayerTxTestDB(t *testing.T, uids ...string) *gorm.DB {
	t.Helper()
	db := testdb.Open(t, &model.Player{})
	players := NewDBPlayerRepository(db)
	for _, uid := range uids {
		if _, err := players.CreateIfAbsent(context.Background(), Player{UID: uid, Nickname: uid, AvatarID: 1, Level: 1}); err != nil {
			t.Fatalf("create player %s: %v", uid, err)
		}
	}
	return db
}

func TestPlayerTxRejectsMissingPlayer(t *testing.T) {
	manager := NewPlayerTxManager(newPlayerTxTestDB(t))

	called := false
	err := manager.Do(context.Background(), "missing", func(tx *gorm.DB) error {
		called = true
		return nil
	})
	if !errors.Is(err, ErrPlayerNotFound) {
		t.Fatalf("err = %v, want ErrPlayerNotFound", err)
	}
	if called {
		t.Fatal("transaction function ran without a locked player row")
	}
}

func TestPlayerTxRollsBackOnError(t *testing.T) {
	db := newPlayerTxTestDB(t, "u1")
	manager := NewPlayerTxManager(db)
	wantErr := errors.New("rollback")

	err := manager.Do(context.Background(), "u1", func(tx *gorm.DB) error {
		if err := tx.Model(&model.Player{}).Where("uid = ?", "u1").Update("gold", 10).Error; err != nil {
			return err
		}
		return wantErr
	})
	if !errors.Is(err, wantErr) {
		t.Fatalf("err = %v, want %v", err, wantErr)
	}
	player, err := NewDBPlayerRepository(db).GetByUID(context.Background(), "u1")
	if err != nil {
		t.Fatalf("GetByUID: %v", err)
	}
	if player.Gold != 0 {
		t.Fatalf("gold = %d, want rollback to 0", player.Gold)
	}
}

// 同一玩家的第二个事务要等第一个提交后才执行，并且锁后普通读能看到第一个事务的提交结果。
func TestPlayerTxSerializesSamePlayerAndReadsLatestCommit(t *testing.T) {
	db := newPlayerTxTestDB(t, "u1")
	manager := NewPlayerTxManager(db)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	var wg sync.WaitGroup
	// 断言失败也先取消并等事务退出，再由 testdb 清理表，避免持锁事务阻塞清理。
	defer func() {
		cancel()
		wg.Wait()
	}()

	firstLocked := make(chan struct{})
	releaseFirst := make(chan struct{})
	firstDone := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		firstDone <- manager.Do(ctx, "u1", func(tx *gorm.DB) error {
			close(firstLocked)
			select {
			case <-releaseFirst:
			case <-ctx.Done():
				return ctx.Err()
			}
			return tx.Model(&model.Player{}).Where("uid = ?", "u1").Update("gold", 10).Error
		})
	}()
	select {
	case <-firstLocked:
	case err := <-firstDone:
		t.Fatalf("first transaction exited before acquiring lock: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	secondEntered := make(chan struct{})
	secondDone := make(chan error, 1)
	var seenGold int64
	wg.Add(1)
	go func() {
		defer wg.Done()
		secondDone <- manager.Do(ctx, "u1", func(tx *gorm.DB) error {
			close(secondEntered)
			player, err := NewDBPlayerRepository(tx).GetByUID(ctx, "u1")
			seenGold = player.Gold
			return err
		})
	}()

	select {
	case <-secondEntered:
		t.Fatal("second transaction entered while the first one still held the player lock")
	case err := <-secondDone:
		t.Fatalf("second transaction exited before lock release: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	case <-time.After(300 * time.Millisecond):
	}
	close(releaseFirst)
	if err := waitPlayerTx(t, ctx, firstDone); err != nil {
		t.Fatalf("first transaction: %v", err)
	}
	if err := waitPlayerTx(t, ctx, secondDone); err != nil {
		t.Fatalf("second transaction: %v", err)
	}
	if seenGold != 10 {
		t.Fatalf("second transaction read gold = %d, want first commit 10", seenGold)
	}
}

func TestPlayerTxDoesNotBlockOtherPlayers(t *testing.T) {
	db := newPlayerTxTestDB(t, "u1", "u2")
	manager := NewPlayerTxManager(db)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()

	firstLocked := make(chan struct{})
	releaseFirst := make(chan struct{})
	firstDone := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		firstDone <- manager.Do(ctx, "u1", func(tx *gorm.DB) error {
			close(firstLocked)
			select {
			case <-releaseFirst:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	select {
	case <-firstLocked:
	case err := <-firstDone:
		t.Fatalf("first transaction exited before acquiring lock: %v", err)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}

	otherDone := make(chan error, 1)
	wg.Add(1)
	go func() {
		defer wg.Done()
		otherDone <- manager.Do(ctx, "u2", func(tx *gorm.DB) error { return nil })
	}()
	select {
	case err := <-otherDone:
		if err != nil {
			t.Fatalf("u2 transaction: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("u2 transaction was blocked by u1 player lock")
	}
	close(releaseFirst)
	if err := waitPlayerTx(t, ctx, firstDone); err != nil {
		t.Fatalf("first transaction: %v", err)
	}
}

// waitPlayerTx 为事务完成等待设置上限，避免故障时测试永久挂起。
func waitPlayerTx(t *testing.T, ctx context.Context, done <-chan error) error {
	t.Helper()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		t.Fatal(ctx.Err())
		return ctx.Err()
	}
}
