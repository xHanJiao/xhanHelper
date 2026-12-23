package service

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"

	"xhan-helper/internal/model"
)

// ConversationCompactionRepo — conversation_compactions 表的读写。
type ConversationCompactionRepo struct {
	db *gorm.DB
}

func NewConversationCompactionRepo(db *gorm.DB) *ConversationCompactionRepo {
	return &ConversationCompactionRepo{db: db}
}

// Create 插入一条 compaction 成功记录（id/created_at 为空时自动填充）。
func (r *ConversationCompactionRepo) Create(ctx context.Context, c *model.ConversationCompaction) error {
	if c.ID == "" {
		c.ID = uuid.New().String()
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now()
	}
	if err := r.db.WithContext(ctx).Create(c).Error; err != nil {
		return fmt.Errorf("create conversation compaction: %w", err)
	}
	return nil
}

// createIfActiveMaxAttempts — SQLite login 并发忙碌（async cost/embedding writer）重试上限。
const createIfActiveMaxAttempts = 5

// isSQLiteBusyError 判断是否 SQLite 写锁竞争（busy_timeout 不会重试快照升级失败）。
func isSQLiteBusyError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "database table is locked") ||
		strings.Contains(msg, "sqlite_busy")
}

// CreateIfConversationActive 在事务内校验会话仍存在且未删除（非 purge 中）后插入；
// 防止无痕销毁/会话软删后慢摘要落成孤儿行。返回是否真的写入。
// SQLite 下事务先读会话再写 compaction，与异步成本/向量落库并发时可能收到 SQLITE_BUSY
// （快照升级不可等），对该类错误做有限重试；其它数据库错误直接返回。
func (r *ConversationCompactionRepo) CreateIfConversationActive(ctx context.Context, c *model.ConversationCompaction) (bool, error) {
	if c.ID == "" {
		c.ID = uuid.New().String()
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now()
	}
	var lastErr error
	for attempt := 0; attempt < createIfActiveMaxAttempts; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-time.After(time.Duration(attempt) * 20 * time.Millisecond):
			}
		}
		inserted := false
		err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var conv model.Conversation
			err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).
				Where("id = ? AND is_deleted = ?", c.ConversationID, false).
				First(&conv).Error
			if err == gorm.ErrRecordNotFound {
				return nil
			}
			if err != nil {
				return fmt.Errorf("check conversation active: %w", err)
			}
			if err := tx.Create(c).Error; err != nil {
				return fmt.Errorf("insert conversation compaction: %w", err)
			}
			inserted = true
			return nil
		})
		if err == nil {
			return inserted, nil
		}
		if !isSQLiteBusyError(err) {
			return false, err
		}
		lastErr = err
	}
	return false, lastErr
}

// LatestByConversation 取最新一条（全序 created_at DESC, id DESC）；无记录返回 (nil, nil)。
func (r *ConversationCompactionRepo) LatestByConversation(ctx context.Context, convID string) (*model.ConversationCompaction, error) {
	var row model.ConversationCompaction
	err := r.db.WithContext(ctx).
		Where("conversation_id = ?", convID).
		Order("created_at DESC, id DESC").First(&row).Error
	if err == gorm.ErrRecordNotFound {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("latest conversation compaction: %w", err)
	}
	return &row, nil
}

// ListRecentByConversation 按 created_at DESC, id DESC 取最近 limit 条（用于跳过损坏边界，最多取 5 条）。
func (r *ConversationCompactionRepo) ListRecentByConversation(ctx context.Context, convID string, limit int) ([]model.ConversationCompaction, error) {
	if limit <= 0 {
		limit = 5
	}
	var rows []model.ConversationCompaction
	if err := r.db.WithContext(ctx).
		Where("conversation_id = ?", convID).
		Order("created_at DESC, id DESC").Limit(limit).
		Find(&rows).Error; err != nil {
		return nil, fmt.Errorf("list recent conversation compactions: %w", err)
	}
	return rows, nil
}

// LatestValid 取最近 5 条内最新合法 compaction（through 消息物理存在即合法，任意 status/软删仍有效）。
// loader 与 /usage 共用同一口径；无合法行返回 (nil, nil, nil)。
func (r *ConversationCompactionRepo) LatestValid(ctx context.Context, convID string, msgRepo *MessageRepo) (*model.ConversationCompaction, *model.Message, error) {
	if msgRepo == nil {
		return nil, nil, fmt.Errorf("latest valid compaction: message repo is nil")
	}
	comps, err := r.ListRecentByConversation(ctx, convID, 5)
	if err != nil {
		return nil, nil, err
	}
	if len(comps) == 0 {
		return nil, nil, nil
	}
	throughIDs := make([]string, 0, len(comps))
	for i := range comps {
		throughIDs = append(throughIDs, comps[i].ThroughMsgID)
	}
	throughByID, err := msgRepo.GetByIDsAnyStatus(ctx, throughIDs)
	if err != nil {
		return nil, nil, fmt.Errorf("load compaction through messages: %w", err)
	}
	for i := range comps {
		comp := &comps[i]
		throughRow := throughByID[comp.ThroughMsgID]
		if throughRow == nil {
			log.Printf("[compaction] compaction %s through message %s missing, skip (conv=%s)",
				comp.ID, comp.ThroughMsgID, convID)
			continue
		}
		return comp, throughRow, nil
	}
	return nil, nil, nil
}

// ListByConversation admin 分页列表（created_at DESC, id DESC）。
func (r *ConversationCompactionRepo) ListByConversation(ctx context.Context, convID string, limit, offset int) ([]model.ConversationCompaction, int64, error) {
	if limit <= 0 {
		limit = 20
	}
	if offset < 0 {
		offset = 0
	}
	var total int64
	if err := r.db.WithContext(ctx).Model(&model.ConversationCompaction{}).
		Where("conversation_id = ?", convID).Count(&total).Error; err != nil {
		return nil, 0, fmt.Errorf("count conversation compactions: %w", err)
	}
	var rows []model.ConversationCompaction
	if err := r.db.WithContext(ctx).
		Where("conversation_id = ?", convID).
		Order("created_at DESC, id DESC").Limit(limit).Offset(offset).
		Find(&rows).Error; err != nil {
		return nil, 0, fmt.Errorf("list conversation compactions: %w", err)
	}
	return rows, total, nil
}

// DeleteByConversationIDs 按会话 ID 批量物理删除（无痕/物理销毁用，不留残卷）。
func (r *ConversationCompactionRepo) DeleteByConversationIDs(ctx context.Context, convIDs []string) (int64, error) {
	if len(convIDs) == 0 {
		return 0, nil
	}
	res := r.db.WithContext(ctx).
		Where("conversation_id IN ?", convIDs).
		Delete(&model.ConversationCompaction{})
	if res.Error != nil {
		return 0, fmt.Errorf("delete conversation compactions: %w", res.Error)
	}
	return res.RowsAffected, nil
}
