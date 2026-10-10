package workshop

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/bigfish/go_orm_1/internal/domain/asset"
	"github.com/bigfish/go_orm_1/internal/gamedata"
	"github.com/bigfish/go_orm_1/internal/repo"
	"github.com/bigfish/go_orm_1/internal/repo/model"
	"github.com/bigfish/go_orm_1/internal/testutil/testdb"
	"gorm.io/gorm"
)

type workshopTestRepository struct {
	*repo.DBPlayerRepository
	*repo.DBAssetRepository
	*repo.DBWorkshopRepository
}

func newTestWorkshopService(t *testing.T) (Service, *workshopTestRepository, *gorm.DB) {
	t.Helper()
	db := testdb.OpenGame(t)
	dbRepo := &workshopTestRepository{
		DBPlayerRepository:   repo.NewDBPlayerRepository(db),
		DBAssetRepository:    repo.NewDBAssetRepository(db),
		DBWorkshopRepository: repo.NewDBWorkshopRepository(db),
	}
	if _, err := dbRepo.CreateIfAbsent(context.Background(), repo.Player{UID: "u1", Nickname: "u1", AvatarID: 1, Level: 1}); err != nil {
		t.Fatalf("create player: %v", err)
	}
	items, err := gamedata.NewCatalog([]gamedata.ItemConfig{
		{ItemID: gamedata.ItemIDGold, Key: "gold", StorageType: gamedata.StoragePlayerField, StorageKey: "gold", Stackable: true},
		{ItemID: gamedata.ItemIDBasicMaterial, Key: "basic_material", StorageType: gamedata.StorageInventoryStack, Stackable: true},
	})
	if err != nil {
		t.Fatalf("NewCatalog: %v", err)
	}
	workshopData, err := gamedata.NewWorkshopData([]gamedata.FacilityConfig{{
		FacilityID: "oven",
		Name:       "烤炉",
		MaxLevel:   5,
		Levels: []gamedata.FacilityLevelConfig{
			{Level: 1},
			{Level: 2, UpgradeCosts: []gamedata.CostConfig{{ItemID: gamedata.ItemIDGold, Count: 100}, {ItemID: gamedata.ItemIDBasicMaterial, Count: 2}}},
			{Level: 3, UpgradeCosts: []gamedata.CostConfig{{ItemID: gamedata.ItemIDGold, Count: 300}, {ItemID: gamedata.ItemIDBasicMaterial, Count: 4}}},
			{Level: 4, UpgradeCosts: []gamedata.CostConfig{{ItemID: gamedata.ItemIDGold, Count: 800}, {ItemID: gamedata.ItemIDBasicMaterial, Count: 8}}},
			{Level: 5, UpgradeCosts: []gamedata.CostConfig{{ItemID: gamedata.ItemIDGold, Count: 1600}, {ItemID: gamedata.ItemIDBasicMaterial, Count: 16}}},
		},
	}}, items)
	if err != nil {
		t.Fatalf("NewWorkshopData: %v", err)
	}
	assets := asset.Service{Items: items, PlayerRepo: dbRepo.DBAssetRepository, InventoryRepo: dbRepo.DBAssetRepository, Tx: repo.NewPlayerTxManager(db)}
	return Service{Repo: dbRepo.DBWorkshopRepository, Assets: assets, Tx: repo.NewPlayerTxManager(db), Players: dbRepo.DBPlayerRepository, Data: workshopData}, dbRepo, db
}

func TestGetOverviewCreatesDefaultWorkshop(t *testing.T) {
	svc, _, _ := newTestWorkshopService(t)
	overview, err := svc.GetOverview(context.Background(), "u1")
	if err != nil {
		t.Fatalf("GetOverview returned error: %v", err)
	}
	if overview.Workshop.UID != "u1" {
		t.Fatalf("workshop uid = %q, want u1", overview.Workshop.UID)
	}
	if overview.Workshop.Level != 1 {
		t.Fatalf("workshop level = %d, want 1", overview.Workshop.Level)
	}
	if overview.Workshop.ActiveThemeID != "default" {
		t.Fatalf("active theme = %q, want default", overview.Workshop.ActiveThemeID)
	}
	if overview.Workshop.LastOfflineRewardAt <= 0 {
		t.Fatalf("last_offline_reward_at = %d, want positive unix timestamp", overview.Workshop.LastOfflineRewardAt)
	}
	if len(overview.Facilities) != 0 {
		t.Fatalf("facilities = %+v, want empty before the player upgrades a facility", overview.Facilities)
	}
}

func TestUpgradeFacilityConsumesGoldAndLevelsUp(t *testing.T) {
	svc, dbRepo, _ := newTestWorkshopService(t)
	ctx := context.Background()
	if _, err := svc.Assets.Grant(ctx, "u1", []asset.RewardItem{{ItemID: gamedata.ItemIDGold, Count: 200}}, "test.grant", "gold-r1"); err != nil {
		t.Fatalf("grant gold: %v", err)
	}
	if _, err := svc.Assets.Grant(ctx, "u1", []asset.RewardItem{{ItemID: gamedata.ItemIDBasicMaterial, Count: 5}}, "test.grant", "mat-r1"); err != nil {
		t.Fatalf("grant material: %v", err)
	}

	result, err := svc.UpgradeFacility(ctx, "u1", "oven", "facility-r1")
	if err != nil {
		t.Fatalf("UpgradeFacility returned error: %v", err)
	}
	if result.Facility.Level != 2 || result.OldLevel != 1 || result.NewLevel != 2 || len(result.Costs) != 2 {
		t.Fatalf("upgrade result = %+v, want level 1 -> 2 cost gold 100 and material 2", result)
	}
	player, err := dbRepo.GetByUID(ctx, "u1")
	if err != nil {
		t.Fatalf("GetByUID: %v", err)
	}
	if player.Gold != 100 {
		t.Fatalf("gold = %d, want 100", player.Gold)
	}
	items, err := dbRepo.GetInventory(ctx, "u1")
	if err != nil {
		t.Fatalf("GetInventory: %v", err)
	}
	if len(items) != 1 || items[0].Count != 3 {
		t.Fatalf("items = %+v, want material count 3", items)
	}

}

func TestUpgradeFacilityUpdatesExistingFacility(t *testing.T) {
	svc, _, _ := newTestWorkshopService(t)
	ctx := context.Background()
	if _, err := svc.Assets.Grant(ctx, "u1", []asset.RewardItem{{ItemID: gamedata.ItemIDGold, Count: 500}}, "test.grant", "gold-r1"); err != nil {
		t.Fatalf("grant gold: %v", err)
	}
	if _, err := svc.Assets.Grant(ctx, "u1", []asset.RewardItem{{ItemID: gamedata.ItemIDBasicMaterial, Count: 10}}, "test.grant", "mat-r1"); err != nil {
		t.Fatalf("grant material: %v", err)
	}
	if _, err := svc.UpgradeFacility(ctx, "u1", "oven", "facility-r1"); err != nil {
		t.Fatalf("first UpgradeFacility: %v", err)
	}
	result, err := svc.UpgradeFacility(ctx, "u1", "oven", "facility-r2")
	if err != nil {
		t.Fatalf("second UpgradeFacility: %v", err)
	}
	if result.OldLevel != 2 || result.NewLevel != 3 || result.Facility.Level != 3 {
		t.Fatalf("second upgrade result = %+v, want level 2 -> 3", result)
	}
}

func TestUpgradeFacilityRejectsUnknownFacility(t *testing.T) {
	svc, _, _ := newTestWorkshopService(t)
	_, err := svc.UpgradeFacility(context.Background(), "u1", "unknown", "facility-r1")
	if !errors.Is(err, ErrFacilityNotFound) {
		t.Fatalf("err = %v, want ErrFacilityNotFound", err)
	}
}

func TestClaimOfflineRewardGrantsGoldAndMaterial(t *testing.T) {
	svc, dbRepo, db := newTestWorkshopService(t)
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	svc.Now = func() time.Time { return now }

	if _, err := svc.GetOverview(ctx, "u1"); err != nil {
		t.Fatalf("GetOverview: %v", err)
	}
	if err := db.Model(&model.PlayerWorkshop{}).
		Where("uid = ?", "u1").
		Update("last_offline_reward_at", now.Add(-2*time.Hour)).Error; err != nil {
		t.Fatalf("set last_offline_reward_at: %v", err)
	}

	overview, err := svc.GetOverview(ctx, "u1")
	if err != nil {
		t.Fatalf("GetOverview after offline: %v", err)
	}
	if overview.OfflineRewardPreview.OfflineSeconds != 7200 || overview.OfflineRewardPreview.Gold != 40 || overview.OfflineRewardPreview.BasicMaterial != 2 {
		t.Fatalf("preview = %+v, want 7200 seconds, 40 gold and 2 material", overview.OfflineRewardPreview)
	}

	result, err := svc.ClaimOfflineReward(ctx, "u1", "offline-r1")
	if err != nil {
		t.Fatalf("ClaimOfflineReward returned error: %v", err)
	}
	if result.EffectiveSeconds != 7200 || result.Gold != 40 || result.Preview.BasicMaterial != 2 || len(result.Rewards) != 2 {
		t.Fatalf("claim result = %+v, want 7200 seconds, 40 gold and 2 material", result)
	}
	player, err := dbRepo.GetByUID(ctx, "u1")
	if err != nil {
		t.Fatalf("GetByUID: %v", err)
	}
	if player.Gold != 40 {
		t.Fatalf("gold = %d, want 40", player.Gold)
	}
	items, err := dbRepo.GetInventory(ctx, "u1")
	if err != nil {
		t.Fatalf("GetInventory: %v", err)
	}
	if len(items) != 1 || items[0].ItemID != gamedata.ItemIDBasicMaterial || items[0].Count != 2 {
		t.Fatalf("items = %+v, want basic material count 2", items)
	}

}

type workshopTxFunc func(context.Context, string, func(*gorm.DB) error) error

func (f workshopTxFunc) Do(ctx context.Context, uid string, fn func(*gorm.DB) error) error {
	return f(ctx, uid, fn)
}

func TestClaimOfflineRewardReadsPlayerLevelInTx(t *testing.T) {
	svc, dbRepo, db := newTestWorkshopService(t)
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	svc.Now = func() time.Time { return now }
	if _, err := dbRepo.CreateWorkshopIfAbsent(ctx, repo.PlayerWorkshop{
		UID: "u1", Level: 1, ActiveThemeID: "default", LastOfflineRewardAt: now.Add(-2 * time.Hour).Unix(),
	}); err != nil {
		t.Fatalf("create workshop: %v", err)
	}
	playerTx := repo.NewPlayerTxManager(db)
	svc.Tx = workshopTxFunc(func(ctx context.Context, uid string, fn func(*gorm.DB) error) error {
		return playerTx.Do(ctx, uid, func(tx *gorm.DB) error {
			// 该等级尚未提交，只有锁后使用同一个 tx 读取才能看到。
			if err := tx.Model(&model.Player{}).Where("uid = ?", uid).Update("level", 2).Error; err != nil {
				return err
			}
			return fn(tx)
		})
	})
	result, err := svc.ClaimOfflineReward(ctx, "u1", "offline-level-in-tx")
	if err != nil {
		t.Fatalf("ClaimOfflineReward: %v", err)
	}
	if result.Gold != 80 {
		t.Fatalf("gold = %d, want 80 from level 2 in the same transaction", result.Gold)
	}
}

// 新旧节点同时领取离线收益时，只有先拿到玩家锁的一次发奖；后一次在锁后读到已推进的领取时间。
func TestConcurrentClaimOfflineRewardGrantsOnce(t *testing.T) {
	svc, dbRepo, db := newTestWorkshopService(t)
	ctx := context.Background()
	now := time.Unix(1_700_000_000, 0)
	svc.Now = func() time.Time { return now }

	if _, err := svc.GetOverview(ctx, "u1"); err != nil {
		t.Fatalf("GetOverview: %v", err)
	}
	if err := db.Model(&model.PlayerWorkshop{}).
		Where("uid = ?", "u1").
		Update("last_offline_reward_at", now.Add(-2*time.Hour)).Error; err != nil {
		t.Fatalf("set last_offline_reward_at: %v", err)
	}

	const claims = 4
	var wg sync.WaitGroup
	results := make(chan OfflineRewardClaimResult, claims)
	errs := make(chan error, claims)
	for i := 0; i < claims; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			result, err := svc.ClaimOfflineReward(ctx, "u1", fmt.Sprintf("offline-node-%d", i))
			if err != nil {
				errs <- err
				return
			}
			results <- result
		}(i)
	}
	wg.Wait()
	close(results)
	close(errs)
	for err := range errs {
		t.Fatalf("ClaimOfflineReward: %v", err)
	}

	granted := 0
	for result := range results {
		if len(result.Rewards) > 0 {
			granted++
			continue
		}
		if result.EffectiveSeconds != 0 || result.Gold != 0 {
			t.Fatalf("later claim result = %+v, want no reward", result)
		}
	}
	if granted != 1 {
		t.Fatalf("granted claims = %d, want 1", granted)
	}
	player, err := dbRepo.GetByUID(ctx, "u1")
	if err != nil {
		t.Fatalf("GetByUID: %v", err)
	}
	if player.Gold != 40 {
		t.Fatalf("gold = %d, want 40 from a single claim", player.Gold)
	}
	items, err := dbRepo.GetInventory(ctx, "u1")
	if err != nil {
		t.Fatalf("GetInventory: %v", err)
	}
	if len(items) != 1 || items[0].Count != 2 {
		t.Fatalf("items = %+v, want basic material count 2", items)
	}
}
