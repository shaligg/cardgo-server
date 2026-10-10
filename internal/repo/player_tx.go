package repo

import (
	"context"
	"fmt"

	"gorm.io/gorm"
)

// PlayerTxRunner 是玩家个人数据写事务入口。
//
// 资产、卡牌、关卡、工坊等只属于单个玩家的写操作统一走这里，
// 事务第一条语句锁定 players 行，使同一玩家的写事务在跨节点切换的重叠窗口内也按顺序执行。
type PlayerTxRunner interface {
	Do(ctx context.Context, uid string, fn func(tx *gorm.DB) error) error
}

// PlayerTxManager 在开启事务后先锁定玩家行，再执行业务函数。
//
// 约定：
//   - 是否可领、余额、等级上限、领取时间等判定数据，必须在 fn 内用同一个 tx 读取；
//   - fn 内不调用外部服务，也不使用 tx 以外的连接，避免持锁等待；
//   - 需要同时修改多个玩家时不用本入口，按 UID 排序后逐个 LockByUID（参考公会事务）。
type PlayerTxManager struct {
	db *gorm.DB
}

// NewPlayerTxManager 创建玩家写事务入口。
func NewPlayerTxManager(db *gorm.DB) PlayerTxManager {
	return PlayerTxManager{db: db}
}

// Do 锁定玩家行后在同一事务内执行 fn。
//
// 玩家行不存在时返回 ErrPlayerNotFound，fn 不会执行；fn 返回 error 时整个事务回滚。
func (m PlayerTxManager) Do(ctx context.Context, uid string, fn func(tx *gorm.DB) error) error {
	if m.db == nil {
		return fmt.Errorf("db is nil")
	}
	if fn == nil {
		return fmt.Errorf("transaction function is nil")
	}
	return m.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 锁定读必须是事务内第一条查询：之后的普通读才会基于锁释放后的最新提交建立快照。
		if err := NewDBPlayerRepository(tx).LockByUID(ctx, uid); err != nil {
			return err
		}
		return fn(tx)
	})
}
