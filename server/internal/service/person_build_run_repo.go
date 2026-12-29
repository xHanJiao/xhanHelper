package service

import (
	"context"
	"errors"
	"fmt"
	"time"

	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

// PersonBuildRunRepo — person-build 运行记录（manifest 完整行快照，供回滚）。
type PersonBuildRunRepo struct {
	db *gorm.DB
}

func NewPersonBuildRunRepo(db *gorm.DB) *PersonBuildRunRepo { return &PersonBuildRunRepo{db: db} }

func (r *PersonBuildRunRepo) DB() *gorm.DB { return r.db }

func (r *PersonBuildRunRepo) Create(ctx context.Context, run *model.PersonBuildRun) error {
	return r.db.WithContext(ctx).Create(run).Error
}

func (r *PersonBuildRunRepo) CreateTx(tx *gorm.DB, run *model.PersonBuildRun) error {
	return tx.Create(run).Error
}

func (r *PersonBuildRunRepo) FindByID(ctx context.Context, id string) (*model.PersonBuildRun, error) {
	if id == "" {
		return nil, nil
	}
	var run model.PersonBuildRun
	err := r.db.WithContext(ctx).Where("id = ?", id).First(&run).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("find person build run: %w", err)
	}
	return &run, nil
}

func (r *PersonBuildRunRepo) ListByBatch(ctx context.Context, batchID string) ([]model.PersonBuildRun, error) {
	var out []model.PersonBuildRun
	if err := r.db.WithContext(ctx).Where("batch_id = ?", batchID).Order("created_at ASC, id ASC").Find(&out).Error; err != nil {
		return nil, fmt.Errorf("list person build runs by batch: %w", err)
	}
	return out, nil
}

// ListRecent 列最近 runs（--list-runs）。
func (r *PersonBuildRunRepo) ListRecent(ctx context.Context, limit int) ([]model.PersonBuildRun, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []model.PersonBuildRun
	if err := r.db.WithContext(ctx).Order("created_at DESC, id DESC").Limit(limit).Find(&out).Error; err != nil {
		return nil, fmt.Errorf("list person build runs: %w", err)
	}
	return out, nil
}

// ListByUser 某用户全部 runs（新→旧）。
func (r *PersonBuildRunRepo) ListByUser(ctx context.Context, userID string, limit int) ([]model.PersonBuildRun, error) {
	if limit <= 0 {
		limit = 50
	}
	var out []model.PersonBuildRun
	if err := r.db.WithContext(ctx).Where("user_id = ?", userID).Order("created_at DESC, id DESC").Limit(limit).Find(&out).Error; err != nil {
		return nil, fmt.Errorf("list person build runs by user: %w", err)
	}
	return out, nil
}

// UpdateManifest 同事务更新 manifest（写入后回读生成 after 快照）。
func (r *PersonBuildRunRepo) UpdateManifest(ctx context.Context, runID, manifest string) error {
	return r.db.WithContext(ctx).Model(&model.PersonBuildRun{}).Where("id = ?", runID).
		Update("manifest_json", manifest).Error
}

func (r *PersonBuildRunRepo) UpdateManifestTx(tx *gorm.DB, runID, manifest string) error {
	return tx.Model(&model.PersonBuildRun{}).Where("id = ?", runID).
		Update("manifest_json", manifest).Error
}

func (r *PersonBuildRunRepo) MarkRolledBack(ctx context.Context, runID string) error {
	now := time.Now()
	return r.db.WithContext(ctx).Model(&model.PersonBuildRun{}).
		Where("id = ? AND status = ?", runID, model.PersonBuildStatusApplied).
		Updates(map[string]any{"status": model.PersonBuildStatusRolledBack, "rolled_back_at": &now}).Error
}

func (r *PersonBuildRunRepo) MarkRolledBackTx(tx *gorm.DB, runID string) error {
	now := time.Now()
	return tx.Model(&model.PersonBuildRun{}).
		Where("id = ? AND status = ?", runID, model.PersonBuildStatusApplied).
		Updates(map[string]any{"status": model.PersonBuildStatusRolledBack, "rolled_back_at": &now}).Error
}

// LatestStatusByUser 返回该用户最近一条 run 状态（无运行记录 found=false）。
// 表缺失/查询失败返回 error（调用方按「无 rolled_back」继续 + Warn）。
func (r *PersonBuildRunRepo) LatestStatusByUser(ctx context.Context, userID string) (status string, found bool, err error) {
	var run model.PersonBuildRun
	err = r.db.WithContext(ctx).Where("user_id = ?", userID).
		Order("created_at DESC, id DESC").Limit(1).First(&run).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	return run.Status, true, nil
}

// LatestRolledBackUserIDs 找出「最近一条 run 状态为 rolled_back」的用户集合（启动迁移跳过重退用）。
// LatestRolledBackUserIDs 找出「最近一条 run 状态为 rolled_back」的用户集合（启动迁移跳过重退用）。
// 一次查询按 user_id 分组取 created_at/id 最大者（runs 量小，内存归组）。
func LatestRolledBackUserIDs(ctx context.Context, db *gorm.DB) (map[string]bool, error) {
	var rows []model.PersonBuildRun
	if err := db.WithContext(ctx).Select("user_id, status, created_at, id").
		Order("user_id ASC, created_at DESC, id DESC").Find(&rows).Error; err != nil {
		return nil, err
	}
	seen := make(map[string]bool, len(rows))
	out := make(map[string]bool)
	for _, r := range rows {
		if seen[r.UserID] {
			continue
		}
		seen[r.UserID] = true
		if r.Status == model.PersonBuildStatusRolledBack {
			out[r.UserID] = true
		}
	}
	return out, nil
}
