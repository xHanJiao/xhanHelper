package service

import (
	"context"
	"fmt"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

// RawContentRepo — raw_contents 通用原文存储。
// 写入/读取供工具 wrapper、默认投影与 raw_content.read 使用；清理两段：TTL 软删 → 宽限后硬删。
type RawContentRepo struct {
	db *gorm.DB
}

func NewRawContentRepo(db *gorm.DB) *RawContentRepo {
	return &RawContentRepo{db: db}
}

// Store 写入一条不可变原文快照并返回新 UUID raw_id。
// 非法 UTF-8 拒绝写入（MySQL utf8mb4 会报错，提前挡掉）；错误由调用方记录一次。
func (r *RawContentRepo) Store(ctx context.Context, userID, mimeType, content, refType, refID string, untrusted bool) (string, error) {
	if !utf8.ValidString(content) {
		return "", fmt.Errorf("raw content is not valid UTF-8")
	}
	id := uuid.New().String()
	row := &model.RawContent{
		ID:        id,
		UserID:    userID,
		MimeType:  mimeType,
		Content:   content,
		SizeBytes: int64(len(content)),
		RefType:   refType,
		RefID:     refID,
		Untrusted: untrusted,
		CreatedAt: time.Now(),
	}
	if err := r.db.WithContext(ctx).Create(row).Error; err != nil {
		return "", fmt.Errorf("store raw content: %w", err)
	}
	return id, nil
}

// Get 按 raw_id + 归属用户读取（默认过滤软删；别人的与不存在同样返回 gorm.ErrRecordNotFound）。
func (r *RawContentRepo) Get(ctx context.Context, rawID, userID string) (*model.RawContent, error) {
	var row model.RawContent
	if err := r.db.WithContext(ctx).Where("id = ? AND user_id = ?", rawID, userID).First(&row).Error; err != nil {
		return nil, err
	}
	return &row, nil
}

// SoftDeleteExpired 把 created_at < createdBefore 且尚未软删的行标记为 deleted_at=deletedAt（最多 batch 行）。
func (r *RawContentRepo) SoftDeleteExpired(ctx context.Context, createdBefore, deletedAt time.Time, batch int) (int64, error) {
	if batch <= 0 {
		batch = 500
	}
	var ids []string
	if err := r.db.WithContext(ctx).Model(&model.RawContent{}).
		Where("deleted_at IS NULL AND created_at < ?", createdBefore).
		Order("created_at ASC").Limit(batch).Pluck("id", &ids).Error; err != nil {
		return 0, fmt.Errorf("list expired raw contents: %w", err)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	res := r.db.WithContext(ctx).Model(&model.RawContent{}).
		Where("id IN ? AND deleted_at IS NULL", ids).
		Update("deleted_at", deletedAt)
	if res.Error != nil {
		return 0, fmt.Errorf("soft delete expired raw contents: %w", res.Error)
	}
	return res.RowsAffected, nil
}

// PurgeDeletedBefore 物理删除 deleted_at < deletedBefore 的软删行（最多 batch 行）。
func (r *RawContentRepo) PurgeDeletedBefore(ctx context.Context, deletedBefore time.Time, batch int) (int64, error) {
	if batch <= 0 {
		batch = 500
	}
	var ids []string
	if err := r.db.WithContext(ctx).Unscoped().Model(&model.RawContent{}).
		Where("deleted_at IS NOT NULL AND deleted_at < ?", deletedBefore).
		Order("deleted_at ASC").Limit(batch).Pluck("id", &ids).Error; err != nil {
		return 0, fmt.Errorf("list purged raw contents: %w", err)
	}
	if len(ids) == 0 {
		return 0, nil
	}
	res := r.db.WithContext(ctx).Unscoped().Where("id IN ?", ids).Delete(&model.RawContent{})
	if res.Error != nil {
		return 0, fmt.Errorf("purge raw contents: %w", res.Error)
	}
	return res.RowsAffected, nil
}

// PurgeByRef 按泛型引用直接硬删（无痕/会话物理删除走这里，不留软删残卷）。
func (r *RawContentRepo) PurgeByRef(ctx context.Context, refType, refID string) (int64, error) {
	res := r.db.WithContext(ctx).Unscoped().
		Where("ref_type = ? AND ref_id = ?", refType, refID).
		Delete(&model.RawContent{})
	if res.Error != nil {
		return 0, fmt.Errorf("purge raw contents by ref: %w", res.Error)
	}
	return res.RowsAffected, nil
}

// Cleanup 执行一轮两段清理：先 TTL 软删，再把宽限期已过的软删行分批物理删除。
func (r *RawContentRepo) Cleanup(ctx context.Context, retentionDays int, purgeAfter time.Duration, batch int, now time.Time) error {
	if batch <= 0 {
		batch = 500
	}
	createdBefore := now.Add(-time.Duration(retentionDays) * 24 * time.Hour)
	for {
		n, err := r.SoftDeleteExpired(ctx, createdBefore, now, batch)
		if err != nil {
			return err
		}
		if n < int64(batch) {
			break
		}
	}
	deletedBefore := now.Add(-purgeAfter)
	for {
		n, err := r.PurgeDeletedBefore(ctx, deletedBefore, batch)
		if err != nil {
			return err
		}
		if n < int64(batch) {
			break
		}
	}
	return nil
}
