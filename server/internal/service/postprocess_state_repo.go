package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// PostProcessLastErrorMaxRunes — LastError 列可容纳的最大字符数（按 rune 截断，列宽 512）。
const PostProcessLastErrorMaxRunes = 512

// PostProcessStateRepo — postprocess_states 水位副表数据访问。
type PostProcessStateRepo struct {
	db *gorm.DB
}

// NewPostProcessStateRepo 创建 PostProcessStateRepo。
func NewPostProcessStateRepo(db *gorm.DB) *PostProcessStateRepo {
	return &PostProcessStateRepo{db: db}
}

// Get 读取一个水位行；不存在返回 (nil, nil)。
func (r *PostProcessStateRepo) Get(ctx context.Context, consumer, scopeType, scopeID string) (*model.PostProcessState, error) {
	var st model.PostProcessState
	err := r.db.WithContext(ctx).
		Where("consumer = ? AND scope_type = ? AND scope_id = ?", consumer, scopeType, scopeID).
		First(&st).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get postprocess state: %w", err)
	}
	return &st, nil
}

// PostProcessStateSnapshot — runner 读取的水位快照（用于 CAS 保存）。
type PostProcessStateSnapshot struct {
	Exists   bool
	Revision int64
}

// SaveSuccessIfRevision 按 revision 条件保存成功水位（runner CAS）。
// 行存在：WHERE revision=expected 条件更新 cursor/last_run_at/last_error 并 revision+1；
// 行不存在：INSERT ON CONFLICT DO NOTHING（revision=1）。返回是否写入（false=CAS 失败/no-op）。
func (r *PostProcessStateRepo) SaveSuccessIfRevision(ctx context.Context, consumer, scopeType, scopeID string, snapshot PostProcessStateSnapshot, nextCursor string, at time.Time) (bool, error) {
	now := time.Now()
	if snapshot.Exists {
		res := r.db.WithContext(ctx).Model(&model.PostProcessState{}).
			Where("consumer = ? AND scope_type = ? AND scope_id = ? AND revision = ?", consumer, scopeType, scopeID, snapshot.Revision).
			Updates(map[string]any{
				"cursor":      nextCursor,
				"last_error":  "",
				"last_run_at": at,
				"revision":    gorm.Expr("revision + 1"),
				"updated_at":  now,
			})
		if res.Error != nil {
			return false, fmt.Errorf("save postprocess success if revision: %w", res.Error)
		}
		return res.RowsAffected == 1, nil
	}
	st := &model.PostProcessState{
		Consumer:  consumer,
		ScopeType: scopeType,
		ScopeID:   scopeID,
		Cursor:    nextCursor,
		LastRunAt: &at,
		LastError: "",
		Revision:  1,
		UpdatedAt: now,
	}
	res := r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "consumer"}, {Name: "scope_type"}, {Name: "scope_id"}},
		DoNothing: true,
	}).Create(st)
	if res.Error != nil {
		return false, fmt.Errorf("insert postprocess success if revision: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}

// SaveErrorIfRevision 按 revision 条件保存失败（不改 cursor，仅写 last_error/last_run_at 并 revision+1）；
// 行不存在按 ON CONFLICT DO NOTHING 建行（cursor="", revision=1）。返回是否写入。
func (r *PostProcessStateRepo) SaveErrorIfRevision(ctx context.Context, consumer, scopeType, scopeID string, snapshot PostProcessStateSnapshot, errMsg string, at time.Time) (bool, error) {
	truncated := truncateRunes(errMsg, PostProcessLastErrorMaxRunes)
	now := time.Now()
	if snapshot.Exists {
		res := r.db.WithContext(ctx).Model(&model.PostProcessState{}).
			Where("consumer = ? AND scope_type = ? AND scope_id = ? AND revision = ?", consumer, scopeType, scopeID, snapshot.Revision).
			Updates(map[string]any{
				"last_run_at": at,
				"last_error":  truncated,
				"revision":    gorm.Expr("revision + 1"),
				"updated_at":  now,
			})
		if res.Error != nil {
			return false, fmt.Errorf("save postprocess error if revision: %w", res.Error)
		}
		return res.RowsAffected == 1, nil
	}
	st := &model.PostProcessState{
		Consumer:  consumer,
		ScopeType: scopeType,
		ScopeID:   scopeID,
		Cursor:    "",
		LastRunAt: &at,
		LastError: truncated,
		Revision:  1,
		UpdatedAt: now,
	}
	res := r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "consumer"}, {Name: "scope_type"}, {Name: "scope_id"}},
		DoNothing: true,
	}).Create(st)
	if res.Error != nil {
		return false, fmt.Errorf("insert postprocess error if revision: %w", res.Error)
	}
	return res.RowsAffected == 1, nil
}

// SaveRewindProfileStateTx 事务内 rewind 游标回退/建行（专用写方法，禁止复用无条件 SaveSuccessTx）：
// 目标仍可见（assistant 兼容）时按含端点口径，缺失建行 revision=1；存在行损坏或坐标 > 目标则回退到目标安全游标，否则保持；无论是否变化 revision+1。
func (r *PostProcessStateRepo) SaveRewindProfileStateTx(tx *gorm.DB, convID, targetCursor string, targetTime time.Time, targetID string, at time.Time) error {
	return saveRewindProfileStateTx(tx, convID, targetCursor, targetTime, targetID, at)
}

func saveRewindProfileStateTx(tx *gorm.DB, convID, targetCursor string, targetTime time.Time, targetID string, at time.Time) error {
	return saveRewindProfileStateTxBoundary(tx, convID, targetCursor, targetTime, targetID, at, false)
}

// saveRewindProfileStateTxBoundary：targetHidden=true 用于 user 目标（exclusive），
// 此时坐标 >= 目标（含等于目标）的旧游标都指向已隐藏消息，必须回退到严格早于目标的 targetCursor。
func saveRewindProfileStateTxBoundary(tx *gorm.DB, convID, targetCursor string, targetTime time.Time, targetID string, at time.Time, targetHidden bool) error {
	const consumer = "profile_extract"
	const scopeType = "conversation"
	var st model.PostProcessState
	err := lockRows(tx).Where("consumer = ? AND scope_type = ? AND scope_id = ?", consumer, scopeType, convID).First(&st).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		row := &model.PostProcessState{
			Consumer:  consumer,
			ScopeType: scopeType,
			ScopeID:   convID,
			Cursor:    targetCursor,
			Revision:  1,
			UpdatedAt: at,
		}
		if cerr := tx.Create(row).Error; cerr != nil {
			return fmt.Errorf("ensure rewind profile_extract state: %w", cerr)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("load rewind profile_extract state: %w", err)
	}
	newCursor := st.Cursor
	coord, decErr := DecodeMessageCursor(st.Cursor)
	switch {
	case decErr != nil:
		logging.L().Warn(fmt.Sprintf("[fork_rewind] repair corrupt profile_extract cursor conv=%s", convID), zap.Error(decErr))
		newCursor = targetCursor
	case coord.Time.IsZero() && coord.ID == "":
		// 空游标：保持在起点（≤ 目标）
	default:
		stale := messageCoordAfter(coord.Time, coord.ID, targetTime, targetID)
		if targetHidden && !stale {
			// 目标被隐藏时，旧游标即使坐标精度/时间略异，只要 ID 就是目标也视为指向已隐藏消息。
			stale = coord.ID == targetID
		}
		if stale {
			newCursor = targetCursor
		}
	}
	res := tx.Model(&model.PostProcessState{}).
		Where("consumer = ? AND scope_type = ? AND scope_id = ?", consumer, scopeType, convID).
		Updates(map[string]any{
			"cursor":     newCursor,
			"revision":   gorm.Expr("revision + 1"),
			"updated_at": at,
		})
	if res.Error != nil {
		return fmt.Errorf("bump rewind profile_extract state: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("bump rewind profile_extract state: no row updated")
	}
	return nil
}

// SaveSuccess 写入/覆盖水位（成功）：推进 cursor、清 LastError、记 LastRunAt。
func (r *PostProcessStateRepo) SaveSuccess(ctx context.Context, consumer, scopeType, scopeID, cursor string, at time.Time) error {
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return r.SaveSuccessTx(tx, consumer, scopeType, scopeID, cursor, at)
	})
}

// SaveSuccessTx 事务内版本（启动迁移 Phase A 用）。
func (r *PostProcessStateRepo) SaveSuccessTx(tx *gorm.DB, consumer, scopeType, scopeID, cursor string, at time.Time) error {
	now := time.Now()
	st := &model.PostProcessState{
		Consumer:  consumer,
		ScopeType: scopeType,
		ScopeID:   scopeID,
		Cursor:    cursor,
		LastRunAt: &at,
		LastError: "",
		UpdatedAt: now,
	}
	err := tx.Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "consumer"}, {Name: "scope_type"}, {Name: "scope_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"cursor":      cursor,
			"last_run_at": at,
			"last_error":  "",
			"updated_at":  now,
		}),
	}).Create(st).Error
	if err != nil {
		return fmt.Errorf("save postprocess success: %w", err)
	}
	return nil
}

// SaveError 记录失败：保留已有 cursor 不动，写 LastError（按 rune 截断）与 LastRunAt；首次失败也建行。
func (r *PostProcessStateRepo) SaveError(ctx context.Context, consumer, scopeType, scopeID, errMsg string, at time.Time) error {
	truncated := truncateRunes(errMsg, PostProcessLastErrorMaxRunes)
	now := time.Now()
	st := &model.PostProcessState{
		Consumer:  consumer,
		ScopeType: scopeType,
		ScopeID:   scopeID,
		Cursor:    "",
		LastRunAt: &at,
		LastError: truncated,
		UpdatedAt: now,
	}
	err := r.db.WithContext(ctx).Clauses(clause.OnConflict{
		Columns: []clause.Column{{Name: "consumer"}, {Name: "scope_type"}, {Name: "scope_id"}},
		DoUpdates: clause.Assignments(map[string]any{
			"last_run_at": at,
			"last_error":  truncated,
			"updated_at":  now,
		}),
	}).Create(st).Error
	if err != nil {
		return fmt.Errorf("save postprocess error: %w", err)
	}
	return nil
}

// DeleteByScope 幂等删除一个作用域的全部 consumer 水位。
func (r *PostProcessStateRepo) DeleteByScope(ctx context.Context, scopeType, scopeID string) error {
	return r.DeleteByScopeTx(r.db.WithContext(ctx), scopeType, scopeID)
}

// DeleteByScopeTx 事务内删除一个作用域的全部 consumer 水位。
func (r *PostProcessStateRepo) DeleteByScopeTx(tx *gorm.DB, scopeType, scopeID string) error {
	if err := tx.Where("scope_type = ? AND scope_id = ?", scopeType, scopeID).
		Delete(&model.PostProcessState{}).Error; err != nil {
		return fmt.Errorf("delete postprocess state by scope: %w", err)
	}
	return nil
}

// ListByConsumer 列出某 consumer 的全部水位行（迁移/排查用）。
func (r *PostProcessStateRepo) ListByConsumer(ctx context.Context, consumer string) ([]model.PostProcessState, error) {
	var list []model.PostProcessState
	if err := r.db.WithContext(ctx).Where("consumer = ?", consumer).
		Order("scope_type ASC, scope_id ASC").Find(&list).Error; err != nil {
		return nil, fmt.Errorf("list postprocess states by consumer: %w", err)
	}
	return list, nil
}

// ExistingScopeIDs 批量查某 consumer 在某 scope_type 下已存在水位行的 scope_id 集合。
func (r *PostProcessStateRepo) ExistingScopeIDs(ctx context.Context, consumer, scopeType string, scopeIDs []string) (map[string]bool, error) {
	out := make(map[string]bool, len(scopeIDs))
	if len(scopeIDs) == 0 {
		return out, nil
	}
	var ids []string
	if err := r.db.WithContext(ctx).Model(&model.PostProcessState{}).
		Where("consumer = ? AND scope_type = ? AND scope_id IN ?", consumer, scopeType, scopeIDs).
		Pluck("scope_id", &ids).Error; err != nil {
		return nil, fmt.Errorf("existing postprocess scope ids: %w", err)
	}
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

// PostProcessSuccessWrite — 批量写入水位的一项。
type PostProcessSuccessWrite struct {
	Consumer  string
	ScopeType string
	ScopeID   string
	Cursor    string
}

// SaveSuccessBatchTx 事务内批量 upsert 多条水位（Phase B 每批一个事务）。
func (r *PostProcessStateRepo) SaveSuccessBatchTx(tx *gorm.DB, writes []PostProcessSuccessWrite, at time.Time) error {
	for _, w := range writes {
		if err := r.SaveSuccessTx(tx, w.Consumer, w.ScopeType, w.ScopeID, w.Cursor, at); err != nil {
			return err
		}
	}
	return nil
}

// SaveSuccessBatch 独立事务批量 upsert 多条水位（启动迁移 Phase B 每批用）。
func (r *PostProcessStateRepo) SaveSuccessBatch(ctx context.Context, writes []PostProcessSuccessWrite, at time.Time) error {
	if len(writes) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		return r.SaveSuccessBatchTx(tx, writes, at)
	})
}

// truncateRunes 按 rune 截断字符串到最多 n 个字符。
func truncateRunes(s string, n int) string {
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return string(runes[:n])
}
