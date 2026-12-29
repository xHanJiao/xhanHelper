package service

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xhan-helper/internal/model"
)

// PersonFactRepo — 人物事实数据访问（强制 user_id 作用域）。
type PersonFactRepo struct {
	db *gorm.DB
}

func NewPersonFactRepo(db *gorm.DB) *PersonFactRepo { return &PersonFactRepo{db: db} }

func (r *PersonFactRepo) DB() *gorm.DB { return r.db }

// CreateFact 幂等插入：唯一键冲突（同 person/source_type/source_id/quote_hash）跳过并返回 inserted=false。
func (r *PersonFactRepo) CreateFact(ctx context.Context, f *model.PersonFact) (bool, error) {
	res := r.db.WithContext(ctx).Clauses(clause.OnConflict{DoNothing: true}).Create(f)
	return res.RowsAffected > 0, res.Error
}

// CreateFactTx 事务内幂等插入。
func (r *PersonFactRepo) CreateFactTx(tx *gorm.DB, f *model.PersonFact) (bool, error) {
	res := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(f)
	return res.RowsAffected > 0, res.Error
}

// FindFactByID 任意状态读事实（带 user_id 作用域）。
func (r *PersonFactRepo) FindFactByID(ctx context.Context, userID, factID string) (*model.PersonFact, error) {
	if userID == "" || factID == "" {
		return nil, nil
	}
	var f model.PersonFact
	err := r.db.WithContext(ctx).Where("user_id = ? AND id = ?", userID, factID).First(&f).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find person fact: %w", err)
	}
	return &f, nil
}

// FindFactByIDTx 事务内查事实。
func (r *PersonFactRepo) FindFactByIDTx(tx *gorm.DB, userID, factID string) (*model.PersonFact, error) {
	var f model.PersonFact
	err := tx.Where("user_id = ? AND id = ?", userID, factID).First(&f).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &f, nil
}

// SetFactStatus 标 active→replaced/removed（不物理删）；返回受影响行数。
func (r *PersonFactRepo) SetFactStatus(ctx context.Context, userID, factID, status string) (int64, error) {
	res := r.db.WithContext(ctx).Model(&model.PersonFact{}).
		Where("user_id = ? AND id = ? AND status = ?", userID, factID, model.PersonFactStatusActive).
		Updates(map[string]any{"status": status, "updated_at": time.Now()})
	return res.RowsAffected, res.Error
}

// SetFactStatusTx 事务内改状态。
func (r *PersonFactRepo) SetFactStatusTx(tx *gorm.DB, userID, factID, status string) (int64, error) {
	res := tx.Model(&model.PersonFact{}).
		Where("user_id = ? AND id = ? AND status = ?", userID, factID, model.PersonFactStatusActive).
		Updates(map[string]any{"status": status, "updated_at": time.Now()})
	return res.RowsAffected, res.Error
}

// MarkPersonFactsRemoved 把某人全部 active facts 标 removed（forget_person）。
func (r *PersonFactRepo) MarkPersonFactsRemoved(ctx context.Context, userID, personID string) (int64, error) {
	res := r.db.WithContext(ctx).Model(&model.PersonFact{}).
		Where("user_id = ? AND person_id = ? AND status = ?", userID, personID, model.PersonFactStatusActive).
		Updates(map[string]any{"status": model.PersonFactStatusRemoved, "updated_at": time.Now()})
	return res.RowsAffected, res.Error
}

// ListActiveByPerson 分页列 active facts（said_at DESC, id DESC）。
func (r *PersonFactRepo) ListActiveByPerson(ctx context.Context, userID, personID string, limit, offset int) ([]model.PersonFact, error) {
	if limit <= 0 {
		limit = 20
	}
	var out []model.PersonFact
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND person_id = ? AND status = ?", userID, personID, model.PersonFactStatusActive).
		Order("said_at DESC, id DESC").Limit(limit).Offset(offset).Find(&out).Error
	if err != nil {
		return nil, fmt.Errorf("list active person facts: %w", err)
	}
	return out, nil
}

// ListActiveRecent 最近 N 条 active facts（said_at DESC, id DESC）。
func (r *PersonFactRepo) ListActiveRecent(ctx context.Context, userID, personID string, limit int) ([]model.PersonFact, error) {
	if limit <= 0 {
		return nil, nil
	}
	return r.ListActiveByPerson(ctx, userID, personID, limit, 0)
}

// ListActiveAll 某人全部 active facts（隐私清理摘要重算用，全量放宽）。
func (r *PersonFactRepo) ListActiveAll(ctx context.Context, userID, personID string) ([]model.PersonFact, error) {
	var out []model.PersonFact
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND person_id = ? AND status = ?", userID, personID, model.PersonFactStatusActive).
		Order("said_at DESC, id DESC").Find(&out).Error
	if err != nil {
		return nil, fmt.Errorf("list all active person facts: %w", err)
	}
	return out, nil
}

// ListActiveByPersonIDs 批量加载多人的 active facts（一次查询，禁止 N+1）；内存按人取前 N。
func (r *PersonFactRepo) ListActiveByPersonIDs(ctx context.Context, userID string, personIDs []string, perPerson int) (map[string][]model.PersonFact, error) {
	out := make(map[string][]model.PersonFact, len(personIDs))
	if len(personIDs) == 0 || perPerson <= 0 {
		return out, nil
	}
	var rows []model.PersonFact
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND person_id IN ? AND status = ?", userID, personIDs, model.PersonFactStatusActive).
		Order("person_id ASC, said_at DESC, id DESC").Find(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("list active person facts by ids: %w", err)
	}
	for i := range rows {
		f := rows[i]
		if len(out[f.PersonID]) < perPerson {
			out[f.PersonID] = append(out[f.PersonID], f)
		}
	}
	return out, nil
}

// CountActive 某人 active facts 数。
func (r *PersonFactRepo) CountActive(ctx context.Context, userID, personID string) (int64, error) {
	var n int64
	err := r.db.WithContext(ctx).Model(&model.PersonFact{}).
		Where("user_id = ? AND person_id = ? AND status = ?", userID, personID, model.PersonFactStatusActive).
		Count(&n).Error
	return n, err
}

// encodeFactCursor / decodeFactCursor (said_at, id) base64 游标。
func encodeFactCursor(f model.PersonFact) string {
	raw := f.SaidAt.UTC().Format(time.RFC3339Nano) + "|" + f.ID
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeFactCursor(cursor string) (time.Time, string, error) {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(cursor))
	if err != nil {
		return time.Time{}, "", fmt.Errorf("invalid cursor: %w", err)
	}
	parts := strings.SplitN(string(b), "|", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return time.Time{}, "", errors.New("invalid cursor payload")
	}
	t, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return time.Time{}, "", fmt.Errorf("invalid cursor time: %w", err)
	}
	return t, parts[1], nil
}

// ListActiveByCursor 游标分页（said_at DESC, id DESC；同 said_at 用 id tie-break）。
func (r *PersonFactRepo) ListActiveByCursor(ctx context.Context, userID, personID, cursor string, limit int) ([]model.PersonFact, string, error) {
	if limit <= 0 {
		limit = 20
	}
	q := r.db.WithContext(ctx).
		Where("user_id = ? AND person_id = ? AND status = ?", userID, personID, model.PersonFactStatusActive)
	if strings.TrimSpace(cursor) != "" {
		t, id, err := decodeFactCursor(cursor)
		if err != nil {
			return nil, "", err
		}
		q = q.Where("(said_at < ? OR (said_at = ? AND id < ?))", t, t, id)
	}
	var rows []model.PersonFact
	if err := q.Order("said_at DESC, id DESC").Limit(limit + 1).Find(&rows).Error; err != nil {
		return nil, "", fmt.Errorf("list person facts cursor: %w", err)
	}
	next := ""
	if len(rows) > limit {
		rows = rows[:limit]
		next = encodeFactCursor(rows[len(rows)-1])
	}
	return rows, next, nil
}

// ListUserIDsBySourceConvs 返回 scope 内 person_facts 的 distinct user_id（会话行已缺失时仍能定位事实归属）。
func (r *PersonFactRepo) ListUserIDsBySourceConvs(ctx context.Context, scope []string) ([]string, error) {
	if len(scope) == 0 {
		return nil, nil
	}
	var ids []string
	if err := r.db.WithContext(ctx).Model(&model.PersonFact{}).
		Where("source_conv_id IN ?", scope).
		Distinct("user_id").Pluck("user_id", &ids).Error; err != nil {
		return nil, fmt.Errorf("list person fact user ids by source convs: %w", err)
	}
	return ids, nil
}

// DeleteBySourceConvs 无痕销毁：按 scope 硬删 source_conv_id 命中事实，返回受影响 distinct person_id 与删除行数。
func (r *PersonFactRepo) DeleteBySourceConvs(ctx context.Context, userID string, scope []string) ([]string, int64, error) {
	if len(scope) == 0 {
		return nil, 0, nil
	}
	var personIDs []string
	var deleted int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		personIDs = nil
		deleted = 0
		base := tx.Model(&model.PersonFact{}).
			Where("user_id = ? AND source_conv_id IN ?", userID, scope)
		if err := base.Distinct("person_id").Pluck("person_id", &personIDs).Error; err != nil {
			return err
		}
		if len(personIDs) == 0 {
			return nil
		}
		res := tx.Where("user_id = ? AND source_conv_id IN ?", userID, scope).Delete(&model.PersonFact{})
		deleted = res.RowsAffected
		return res.Error
	})
	if err != nil {
		return nil, 0, fmt.Errorf("delete person facts by source convs: %w", err)
	}
	return personIDs, deleted, nil
}

// ListActiveKeysByPersonTx 事务内读取某人 active facts 的幂等键集合与行（merge 去重用）。
func (r *PersonFactRepo) ListActiveByPersonTx(tx *gorm.DB, userID, personID string) ([]model.PersonFact, error) {
	var rows []model.PersonFact
	err := tx.Where("user_id = ? AND person_id = ? AND status = ?", userID, personID, model.PersonFactStatusActive).
		Find(&rows).Error
	return rows, err
}

// MoveFactsToKeepTx 合并卡：把被合并卡 active facts 迁到保留卡（在调用方事务内）。
// 唯一键 (person_id, source_type, source_id, quote_hash) 冲突的被合并卡行标 removed（保留卡原行不动）。
func (r *PersonFactRepo) MoveFactsToKeepTx(tx *gorm.DB, userID, keepID, mergeID string) (moved, conflicts int, err error) {
	keepFacts, err := r.ListActiveByPersonTx(tx, userID, keepID)
	if err != nil {
		return 0, 0, err
	}
	mergeFacts, err := r.ListActiveByPersonTx(tx, userID, mergeID)
	if err != nil {
		return 0, 0, err
	}
	type key struct{ srcType, srcID, hash string }
	keepKeys := make(map[key]bool, len(keepFacts))
	for _, f := range keepFacts {
		keepKeys[key{f.SourceType, f.SourceID, f.QuoteHash}] = true
	}
	var moveIDs, conflictIDs []string
	for _, f := range mergeFacts {
		if keepKeys[key{f.SourceType, f.SourceID, f.QuoteHash}] {
			conflictIDs = append(conflictIDs, f.ID)
		} else {
			moveIDs = append(moveIDs, f.ID)
			keepKeys[key{f.SourceType, f.SourceID, f.QuoteHash}] = true
		}
	}
	now := time.Now()
	if len(moveIDs) > 0 {
		if err := tx.Model(&model.PersonFact{}).Where("user_id = ? AND id IN ?", userID, moveIDs).
			Updates(map[string]any{"person_id": keepID, "updated_at": now}).Error; err != nil {
			return 0, 0, err
		}
	}
	if len(conflictIDs) > 0 {
		if err := tx.Model(&model.PersonFact{}).Where("user_id = ? AND id IN ?", userID, conflictIDs).
			Updates(map[string]any{"status": model.PersonFactStatusRemoved, "updated_at": now}).Error; err != nil {
			return 0, 0, err
		}
	}
	return len(moveIDs), len(conflictIDs), nil
}

// CountByEventIDs 统计每个事件的事件归属记忆数（事件检索用，由 UserMemoryRepo 提供）。
// 本文件不实现，避免各自为政。

// CountAllByPersonIDs 批量统计每个人 active facts 数（build 报告/测试用）。
func (r *PersonFactRepo) CountAllByPersonIDs(ctx context.Context, userID string, personIDs []string) (map[string]int64, error) {
	out := make(map[string]int64, len(personIDs))
	if len(personIDs) == 0 {
		return out, nil
	}
	type row struct {
		PersonID string
		Cnt      int64
	}
	var rows []row
	err := r.db.WithContext(ctx).Model(&model.PersonFact{}).
		Select("person_id, COUNT(*) AS cnt").
		Where("user_id = ? AND person_id IN ? AND status = ?", userID, personIDs, model.PersonFactStatusActive).
		Group("person_id").Scan(&rows).Error
	if err != nil {
		return nil, fmt.Errorf("count active person facts: %w", err)
	}
	for _, rw := range rows {
		out[rw.PersonID] = rw.Cnt
	}
	return out, nil
}
