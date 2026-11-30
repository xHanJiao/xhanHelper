package service

import (
	"context"
	"errors"
	"fmt"

	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xhan-helper/internal/model"
)

// ImageRefRepo — 作品对图片的引用（pin）关系。表小、读写都按 owner 或 image 精确命中。
type ImageRefRepo struct {
	db *gorm.DB
}

func NewImageRefRepo(db *gorm.DB) *ImageRefRepo {
	if db == nil {
		panic("image_ref_repo: nil db (wiring bug)")
	}
	return &ImageRefRepo{db: db}
}

// Sync — 把 owner 的引用集合对齐到 imageIDs（先删后插，事务内）。
// 集合最多十几张，删除重插比求差集简单，也避免依赖各数据库的 upsert 语法差异。
func (r *ImageRefRepo) Sync(ctx context.Context, ownerType, ownerID string, imageIDs []string) error {
	if ownerType == "" || ownerID == "" {
		return errors.New("image_ref: owner_type / owner_id 不能为空")
	}
	ids := dedupeNonEmpty(imageIDs)
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("owner_type = ? AND owner_id = ?", ownerType, ownerID).
			Delete(&model.ImageRef{}).Error; err != nil {
			return fmt.Errorf("delete image refs: %w", err)
		}
		if len(ids) == 0 {
			return nil
		}
		rows := make([]model.ImageRef, 0, len(ids))
		for _, id := range ids {
			rows = append(rows, model.ImageRef{ImageID: id, OwnerType: ownerType, OwnerID: ownerID})
		}
		// OnConflict 兜跨进程的重复（正常路径刚删过，不会命中）；DoNothing 保证不会因主键冲突整笔回滚
		if err := tx.Clauses(clause.OnConflict{DoNothing: true}).Create(&rows).Error; err != nil {
			return fmt.Errorf("insert image refs: %w", err)
		}
		return nil
	})
}

// Unpin — 删除一批 owner 的全部引用（owner 被删时调用）。不存在不算错。
func (r *ImageRefRepo) Unpin(ctx context.Context, ownerType string, ownerIDs []string) error {
	if ownerType == "" || len(ownerIDs) == 0 {
		return nil
	}
	if err := r.db.WithContext(ctx).
		Where("owner_type = ? AND owner_id IN ?", ownerType, dedupeNonEmpty(ownerIDs)).
		Delete(&model.ImageRef{}).Error; err != nil {
		return fmt.Errorf("unpin image refs: %w", err)
	}
	return nil
}

// HasRef — 这张图是否被任何作品引用（删图保护 / 清理豁免用）。
func (r *ImageRefRepo) HasRef(ctx context.Context, imageID string) (bool, error) {
	return r.exists(ctx, "image_id = ?", imageID)
}

// HasOwnerRef — 这张图是否属于该 owner（分享页图鉴权用：token 只放行页面自己的引用）。
func (r *ImageRefRepo) HasOwnerRef(ctx context.Context, ownerType, ownerID, imageID string) (bool, error) {
	return r.exists(ctx, "image_id = ? AND owner_type = ? AND owner_id = ?", imageID, ownerType, ownerID)
}

func (r *ImageRefRepo) exists(ctx context.Context, where string, args ...any) (bool, error) {
	var n int64
	if err := r.db.WithContext(ctx).Model(&model.ImageRef{}).
		Where(where, args...).Limit(1).Count(&n).Error; err != nil {
		return false, fmt.Errorf("count image refs: %w", err)
	}
	return n > 0, nil
}

// ImageRefPruneStats — 一次对账清掉的引用数。
type ImageRefPruneStats struct {
	MissingImages int64 // 图片记录已不存在
	MissingOwners int64 // owner 已删除/不存在（灵阅软删也算）
}

// Prune — 每轮图片清理时对账（默认 12h）：图片没了的 ref、owner 没了的 ref 都删掉。
// 只清「指向不存在对象」的行，不会误删有效引用（漏解绑最多多留图）。
func (r *ImageRefRepo) Prune(ctx context.Context) (ImageRefPruneStats, error) {
	var stats ImageRefPruneStats
	res := r.db.WithContext(ctx).
		Where("image_id NOT IN (SELECT id FROM image_assets)").
		Delete(&model.ImageRef{})
	if res.Error != nil {
		return stats, fmt.Errorf("prune refs with missing image: %w", res.Error)
	}
	stats.MissingImages = res.RowsAffected

	// 灵阅软删即终态，引用随之清掉。
	res = r.db.WithContext(ctx).
		Where("owner_type = ? AND owner_id NOT IN (SELECT id FROM artifacts WHERE deleted_at IS NULL)", model.ImageOwnerArtifact).
		Delete(&model.ImageRef{})
	if res.Error != nil {
		return stats, fmt.Errorf("prune refs with missing owner: %w", res.Error)
	}
	stats.MissingOwners += res.RowsAffected

	// 文档有回收站：软删（status=1）仍是 owner，图必须留着等恢复，所以这里不筛 status。
	res = r.db.WithContext(ctx).
		Where("owner_type = ? AND owner_id NOT IN (SELECT id FROM documents)", model.ImageOwnerDocument).
		Delete(&model.ImageRef{})
	if res.Error != nil {
		return stats, fmt.Errorf("prune refs with missing document: %w", res.Error)
	}
	stats.MissingOwners += res.RowsAffected
	return stats, nil
}

func dedupeNonEmpty(ids []string) []string {
	seen := make(map[string]struct{}, len(ids))
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if id == "" {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		out = append(out, id)
	}
	return out
}
