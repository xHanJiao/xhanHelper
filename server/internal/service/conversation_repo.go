package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gorm.io/gorm"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// ConversationRepo — 会话数据访问
type ConversationRepo struct {
	db            *gorm.DB
	runtime       *ConversationRuntime
	vectorIndexer MessageVectorIndexer
}

// NewConversationRepo 创建 ConversationRepo（runtime 必需：唯一实例由装配层注入）。
func NewConversationRepo(db *gorm.DB, runtime *ConversationRuntime) *ConversationRepo {
	if runtime == nil {
		panic("conversation_repo: runtime is required (wiring bug)")
	}
	return &ConversationRepo{db: db, runtime: runtime}
}

// DB 暴露底层 gorm.DB
func (r *ConversationRepo) DB() *gorm.DB {
	return r.db
}

// Create 创建新会话（is_ephemeral 列由 extra 派生，单一写 helper）。
func (r *ConversationRepo) Create(ctx context.Context, c *model.Conversation) error {
	eph, err := ephemeralFromExtraJSON(c.Extra)
	if err != nil {
		return fmt.Errorf("create conversation: derive is_ephemeral: %w", err)
	}
	c.IsEphemeral = eph
	return r.db.WithContext(ctx).Create(c).Error
}

// FindByID 根据 ID 查找会话
func (r *ConversationRepo) FindByID(ctx context.Context, id string) (*model.Conversation, error) {
	var c model.Conversation
	err := r.db.WithContext(ctx).Where("id = ?", id).First(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &c, err
}

// FindDefaultByUser 查找用户的默认会话，无则返回 nil
func (r *ConversationRepo) FindDefaultByUser(ctx context.Context, userID string) (*model.Conversation, error) {
	var c model.Conversation
	err := r.db.WithContext(ctx).
		Where("user_id = ? AND is_default = ? AND is_deleted = ? AND hidden = ?", userID, true, false, false).
		First(&c).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	return &c, err
}

// ListByUser 获取用户未删除的会话列表（已 pin 置顶并按 pin 时间倒序，其余按更新时间倒序）。
// 排除子会话（subAgent，parent_id 非空）——子会话不进用户会话列表。
// 注：MySQL/SQLite 均视 NULL 为最小值，故 pinned_at DESC 天然把已 pin 排在前、未 pin（NULL）排在后。
func (r *ConversationRepo) ListByUser(ctx context.Context, userID string, limit, offset int) ([]model.Conversation, int64, error) {
	return r.listByUser(ctx, userID, limit, offset, false)
}

// ListArchivedByUser 获取用户已归档（is_deleted=true）的会话列表，排序同 ListByUser。
func (r *ConversationRepo) ListArchivedByUser(ctx context.Context, userID string, limit, offset int) ([]model.Conversation, int64, error) {
	return r.listByUser(ctx, userID, limit, offset, true)
}

func (r *ConversationRepo) listByUser(ctx context.Context, userID string, limit, offset int, archived bool) ([]model.Conversation, int64, error) {
	if limit <= 0 {
		limit = 50
	}
	q := r.db.WithContext(ctx).Where("user_id = ? AND is_deleted = ? AND parent_id IS NULL AND hidden = ?", userID, archived, false)
	var total int64
	if err := q.Model(&model.Conversation{}).Count(&total).Error; err != nil {
		return nil, 0, err
	}
	var list []model.Conversation
	err := q.Order("pinned_at DESC, updated_at DESC").Limit(limit).Offset(offset).Find(&list).Error
	return list, total, err
}

// Rename 重命名会话
func (r *ConversationRepo) Rename(ctx context.Context, id, title string) error {
	return r.db.WithContext(ctx).Model(&model.Conversation{}).
		Where("id = ?", id).Update("title", title).Error
}

// SetPinned 设置/取消会话置顶。pinned=true 记当前时间为 pin 时间，false 清空。
// 用 UpdateColumn 避免 GORM 自动刷新 updated_at（取消置顶后应回到原更新时间的位置）。
func (r *ConversationRepo) SetPinned(ctx context.Context, id string, pinned bool) error {
	var pinnedAt *time.Time
	if pinned {
		now := time.Now()
		pinnedAt = &now
	}
	return r.db.WithContext(ctx).Model(&model.Conversation{}).
		Where("id = ?", id).UpdateColumn("pinned_at", pinnedAt).Error
}

// Update 更新会话字段（仅写非零值字段，避免 Save 归零 IsDeleted 等）。
// 仅当本次显式带 Extra 时派生并写 is_ephemeral（部分字段更新保留原值，避免把无痕会话重置为普通）。
func (r *ConversationRepo) Update(ctx context.Context, c *model.Conversation) error {
	updateEph := c.Extra != ""
	var eph bool
	if updateEph {
		var err error
		eph, err = ephemeralFromExtraJSON(c.Extra)
		if err != nil {
			return fmt.Errorf("update conversation: derive is_ephemeral: %w", err)
		}
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&model.Conversation{}).Where("id = ?", c.ID).Updates(c).Error; err != nil {
			return err
		}
		if !updateEph {
			return nil
		}
		return tx.Model(&model.Conversation{}).Where("id = ?", c.ID).UpdateColumn("is_ephemeral", eph).Error
	})
}

// UpdateAgentID 更新或清空会话的 agent_id（支持切换和解绑）
func (r *ConversationRepo) UpdateAgentID(ctx context.Context, convID string, agentID *string) error {
	return r.db.WithContext(ctx).Model(&model.Conversation{}).
		Where("id = ?", convID).Update("agent_id", agentID).Error
}

// SetMode 切换会话模式（work/plan）。模式只能由用户/客户端切换，LLM 无控制权。
func (r *ConversationRepo) SetMode(ctx context.Context, convID, mode string) error {
	return r.db.WithContext(ctx).Model(&model.Conversation{}).
		Where("id = ?", convID).Update("mode", mode).Error
}

// CountActive 统计指定时间段内有活动的会话数
func (r *ConversationRepo) CountActive(ctx context.Context, since time.Duration) (int, error) {
	var count int64
	cutoff := time.Now().Add(-since)
	if err := r.db.WithContext(ctx).Model(&model.Conversation{}).
		Where("updated_at >= ? AND is_deleted = ? AND hidden = ?", cutoff, false, false).
		Count(&count).Error; err != nil {
		return 0, fmt.Errorf("count active conversations: %w", err)
	}
	return int(count), nil
}

// CountTouchedSince 统计该用户在 since 之后有活动的会话数（画像重写的活跃度门槛用）。
func (r *ConversationRepo) CountTouchedSince(ctx context.Context, userID string, since time.Time) (int64, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&model.Conversation{}).
		Where("user_id = ? AND updated_at >= ? AND is_deleted = ? AND hidden = ?", userID, since, false, false).
		Count(&count).Error
	return count, err
}

// Touch 更新会话的 updated_at 到当前时间
func (r *ConversationRepo) Touch(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Model(&model.Conversation{}).Where("id = ?", id).Update("updated_at", time.Now()).Error
}

// SoftDelete 软删除会话。
func (r *ConversationRepo) SoftDelete(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Model(&model.Conversation{}).
		Where("id = ?", id).Update("is_deleted", true).Error
}

// Restore 恢复已归档（软删）的会话。
func (r *ConversationRepo) Restore(ctx context.Context, id string) error {
	return r.db.WithContext(ctx).Model(&model.Conversation{}).
		Where("id = ?", id).Update("is_deleted", false).Error
}

// ArchiveStale 将无活动超过 cutoff 的会话批量归档（is_deleted=true）。
// 排除默认会话（客户端需保留可发消息的默认会话）与已置顶会话（用户显式保留）。
// 单条 UPDATE，无逐行循环。返回受影响行数。
func (r *ConversationRepo) ArchiveStale(ctx context.Context, cutoff time.Time) (int64, error) {
	res := r.db.WithContext(ctx).Model(&model.Conversation{}).
		Where("is_deleted = ? AND is_default = ? AND pinned_at IS NULL AND updated_at < ? AND hidden = ?", false, false, cutoff, false).
		Update("is_deleted", true)
	return res.RowsAffected, res.Error
}

// IsEphemeral 读取会话的无痕标记（is_ephemeral 列）。会话不存在时返回 (false, nil)。
func (r *ConversationRepo) IsEphemeral(ctx context.Context, convID string) (bool, error) {
	var c model.Conversation
	if err := r.db.WithContext(ctx).Select("is_ephemeral").Where("id = ?", convID).First(&c).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return false, nil
		}
		return false, err
	}
	return c.IsEphemeral, nil
}

// ListScopeIDs 返回会话及其 parent_id 子会话的 ID（不过滤 is_deleted：
// 无痕销毁 Stage A 会先软删，Stage B 仍需重新推导范围）。
func (r *ConversationRepo) ListScopeIDs(ctx context.Context, convID string) ([]string, error) {
	var subs []string
	if err := r.db.WithContext(ctx).Model(&model.Conversation{}).
		Where("parent_id = ?", convID).Pluck("id", &subs).Error; err != nil {
		return nil, err
	}
	return append([]string{convID}, subs...), nil
}

// BeginPurge 无痕销毁 Stage A：立即隐藏会话及其消息，并清理会话域副表（含 postprocess_states）。
// 与 PATCH ephemeral 共用 extraLock，并在事务内复查 extra.ephemeral 仍为 true 才执行。
// found=false 表示会话不存在或已切回普通会话（幂等 no-op，不隐藏/不删副表）。
// 返回被纳入销毁的会话 ID（自身+子会话），供调用方清理内存向量。
func (r *ConversationRepo) BeginPurge(ctx context.Context, convID string) (scope []string, found bool, err error) {
	unlock := r.runtime.Lock(convID)
	defer unlock()
	err = retryOnSQLiteBusy(ctx, func() error {
		found = false
		scope = nil
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var c model.Conversation
			if e := lockRows(tx).Where("id = ?", convID).First(&c).Error; e != nil {
				if errors.Is(e, gorm.ErrRecordNotFound) {
					return nil
				}
				return e
			}
			ephemeral := false
			if strings.TrimSpace(c.Extra) != "" && strings.TrimSpace(c.Extra) != "{}" {
				var extra model.ConversationExtra
				if e := json.Unmarshal([]byte(c.Extra), &extra); e != nil {
					return fmt.Errorf("parse conversation extra: %w", e)
				}
				ephemeral = extra.Ephemeral
			}
			if !ephemeral {
				return nil
			}
			found = true
			var subs []string
			if e := tx.Model(&model.Conversation{}).Where("parent_id = ?", convID).Pluck("id", &subs).Error; e != nil {
				return e
			}
			scope = append([]string{convID}, subs...)
			if e := tx.Model(&model.Conversation{}).Where("id IN ?", scope).
				Update("is_deleted", true).Error; e != nil {
				return e
			}
			if e := tx.Model(&model.Message{}).Where("conversation_id IN ?", scope).
				Update("status", model.MsgStatusDeleted).Error; e != nil {
				return e
			}
			if e := tx.Where("conversation_id IN ?", scope).Delete(&model.ConversationSummary{}).Error; e != nil {
				return e
			}
			if e := tx.Where("conversation_id IN ?", scope).Delete(&model.ConversationPlan{}).Error; e != nil {
				return e
			}
			if e := tx.Where("conversation_id IN ?", scope).Delete(&model.MessageShare{}).Error; e != nil {
				return e
			}
			// HTML 产物跟着会话走（软删只改 deleted_at，不重写正文，几乎零 IO）。
			// 文档是用户级资产，不在这里清——别照文档的逻辑处理（docs/design/html-artifact §十一）。
			if e := tx.Where("conversation_id IN ?", scope).Delete(&model.Artifact{}).Error; e != nil {
				return e
			}
			if e := purgeRawContentsByScope(tx, scope); e != nil {
				return e
			}
			if e := purgeCompactionsByScope(tx, scope); e != nil {
				return e
			}
			if e := purgeConversationPostProcessStates(tx, scope); e != nil {
				return e
			}
			return nil
		})
	})
	return
}

// PurgeMessageBatch 无痕销毁 Stage B：删除一批消息及其向量，返回本批行数。
// 每批独立事务（非全局原子），靠 WHERE 谓词幂等续跑。
func (r *ConversationRepo) PurgeMessageBatch(ctx context.Context, scope []string, limit int) (int, error) {
	if len(scope) == 0 {
		return 0, nil
	}
	if limit <= 0 {
		limit = 300
	}
	var count int
	err := retryOnSQLiteBusy(ctx, func() error {
		count = 0
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var ids []string
			if e := tx.Model(&model.Message{}).Where("conversation_id IN ?", scope).
				Order("created_at ASC").Limit(limit).Pluck("id", &ids).Error; e != nil {
				return e
			}
			if len(ids) == 0 {
				return nil
			}
			if e := tx.Where("entity_type = ? AND entity_id IN ?", model.EntityTypeMessage, ids).
				Delete(&model.Embedding{}).Error; e != nil {
				return e
			}
			if e := tx.Where("id IN ?", ids).Delete(&model.Message{}).Error; e != nil {
				return e
			}
			count = len(ids)
			return nil
		})
	})
	return count, err
}

// FinishPurge 无痕销毁 Stage B 收尾：硬删会话行（最后一步，保证可恢复）。
func (r *ConversationRepo) FinishPurge(ctx context.Context, scope []string) error {
	if len(scope) == 0 {
		return nil
	}
	unlock := r.runtime.LockIDs(scope)
	defer unlock()
	return retryOnSQLiteBusy(ctx, func() error {
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			// 产物随会话一起物理删（一条按 conversation 的批删，不逐条）。
			if e := tx.Unscoped().Where("conversation_id IN ?", scope).Delete(&model.Artifact{}).Error; e != nil {
				return e
			}
			if e := purgeRawContentsByScope(tx, scope); e != nil {
				return e
			}
			if e := purgeCompactionsByScope(tx, scope); e != nil {
				return e
			}
			if e := purgeConversationPostProcessStates(tx, scope); e != nil {
				return e
			}
			return tx.Where("id IN ?", scope).Delete(&model.Conversation{}).Error
		})
	})
}

// purgeConversationPostProcessStates 无痕销毁时幂等清理会话域后处理水位（用户级 event 水位保留）。
func purgeConversationPostProcessStates(tx *gorm.DB, scope []string) error {
	if len(scope) == 0 {
		return nil
	}
	return tx.Where("scope_type = ? AND scope_id IN ?", "conversation", scope).
		Delete(&model.PostProcessState{}).Error
}

// purgeRawContentsByScope 无痕/物理删除：按 ref_type=conversation + scope 硬删原文（隐私要求不留软删残卷）。
func purgeRawContentsByScope(tx *gorm.DB, scope []string) error {
	if len(scope) == 0 {
		return nil
	}
	return tx.Unscoped().
		Where("ref_type = ? AND ref_id IN ?", model.RawContentRefConversation, scope).
		Delete(&model.RawContent{}).Error
}

// GetExtra — 读取会话的 extra 数据
func (r *ConversationRepo) GetExtra(ctx context.Context, convID string) (*model.ConversationExtra, error) {
	var c model.Conversation
	if err := r.db.WithContext(ctx).Where("id = ?", convID).Select("extra").First(&c).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, nil
		}
		return nil, err
	}

	var extra model.ConversationExtra
	if c.Extra == "" || c.Extra == "{}" {
		return &extra, nil
	}

	if err := json.Unmarshal([]byte(c.Extra), &extra); err != nil {
		return nil, err
	}

	return &extra, nil
}

// SaveExtra — 保存会话的 extra 数据（同步派生 is_ephemeral 列，false 也显式写入）。
func (r *ConversationRepo) SaveExtra(ctx context.Context, convID string, extra *model.ConversationExtra) error {
	var extraJSON string
	if extra != nil {
		b, err := json.Marshal(extra)
		if err != nil {
			return err
		}
		extraJSON = string(b)
	} else {
		extraJSON = "{}"
	}
	eph, err := ephemeralFromExtra(extra)
	if err != nil {
		return err
	}
	return r.db.WithContext(ctx).Model(&model.Conversation{}).
		Where("id = ?", convID).Updates(map[string]any{"extra": extraJSON, "is_ephemeral": eph}).Error
}

// UpdateExtraField — 事务内读取最新 extra，调用 fn 修改后写回。
// 读-改-写在单事务内完成，避免并发写入覆盖其它字段（对齐 mergeMsgExtra 的单字段合并语义）。
// fn 内只改自己关心的字段，其它字段原样保留。
func (r *ConversationRepo) UpdateExtraField(ctx context.Context, convID string, fn func(extra *model.ConversationExtra)) error {
	unlock := r.runtime.Lock(convID)
	defer unlock()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		var c model.Conversation
		if err := lockRows(tx).Where("id = ?", convID).Select("extra").First(&c).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gorm.ErrRecordNotFound
			}
			return err
		}

		var extra model.ConversationExtra
		if c.Extra != "" && c.Extra != "{}" {
			if err := json.Unmarshal([]byte(c.Extra), &extra); err != nil {
				return err
			}
		}

		fn(&extra)
		b, err := json.Marshal(&extra)
		if err != nil {
			return err
		}
		return tx.Model(&model.Conversation{}).Where("id = ?", convID).
			Updates(map[string]any{"extra": string(b), "is_ephemeral": extra.Ephemeral}).Error
	})
}

// SubConversationRow — 子会话列表行（含消息数）。
// msg_count 来自 SQL 子查询，非模型字段。
type SubConversationRow struct {
	model.Conversation
	MsgCount int64 `gorm:"column:msg_count"`
}

// ListSubConversationIDs 返回某父会话下全部子会话 ID（未删除）。
func (r *ConversationRepo) ListSubConversationIDs(ctx context.Context, parentID string) ([]string, error) {
	if parentID == "" {
		return nil, nil
	}
	var ids []string
	err := r.db.WithContext(ctx).
		Model(&model.Conversation{}).
		Where("parent_id = ? AND is_deleted = ?", parentID, false).
		Pluck("id", &ids).Error
	return ids, err
}

// ListSubConversations 分页列出子会话（parent_id IS NOT NULL），按创建时间倒序。
// 返回 (rows, hasMore)。消息数用一条子查询聚合，避免 N+1。
func (r *ConversationRepo) ListSubConversations(ctx context.Context, limit, offset int) ([]SubConversationRow, bool, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	var rows []SubConversationRow
	err := r.db.WithContext(ctx).
		Table("conversations").
		Select("conversations.*, (SELECT COUNT(*) FROM messages m WHERE m.conversation_id = conversations.id AND m.status = ?) AS msg_count", model.MsgStatusNormal).
		Where("parent_id IS NOT NULL AND is_deleted = ?", false).
		Order("created_at DESC").
		Limit(limit + 1).Offset(offset).
		Scan(&rows).Error
	if err != nil {
		return nil, false, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	return rows, hasMore, nil
}

// UpdateEphemeral 切换会话无痕标记：与 BeginPurge 共用 extraLock + 事务内条件更新（WHERE is_deleted=false），
// 保证「已销毁/隐藏的会话不会被 PATCH 复活」以及「PATCH false 与 BeginPurge 竞争时要么普通会话存活且水位保留、
// 要么已销毁」两条结果之一。会话不存在或已隐藏返回 gorm.ErrRecordNotFound。
func (r *ConversationRepo) UpdateEphemeral(ctx context.Context, convID string, ephemeral bool) error {
	unlock := r.runtime.Lock(convID)
	defer unlock()
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		// 被 fork 过的源禁止切无痕（含已归档源与归档的直接 fork 子会话，否则子会话引用会悬空）。
		if ephemeral {
			var forkChildren int64
			if err := tx.Model(&model.Conversation{}).Where("forked_from_conv_id = ?", convID).Count(&forkChildren).Error; err != nil {
				return fmt.Errorf("check fork children: %w", err)
			}
			if forkChildren > 0 {
				return ErrHasForkChildren
			}
		}
		var c model.Conversation
		if err := lockRows(tx).Where("id = ? AND is_deleted = ?", convID, false).First(&c).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				return gorm.ErrRecordNotFound
			}
			return err
		}
		var extra model.ConversationExtra
		if strings.TrimSpace(c.Extra) != "" && strings.TrimSpace(c.Extra) != "{}" {
			if err := json.Unmarshal([]byte(c.Extra), &extra); err != nil {
				return fmt.Errorf("parse conversation extra: %w", err)
			}
		}
		extra.Ephemeral = ephemeral
		b, err := json.Marshal(&extra)
		if err != nil {
			return err
		}
		res := tx.Model(&model.Conversation{}).
			Where("id = ? AND is_deleted = ?", convID, false).
			Updates(map[string]any{"extra": string(b), "is_ephemeral": ephemeral})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return gorm.ErrRecordNotFound
		}
		return nil
	})
}

// ConversationRef — 迁移扫描用顶层会话引用（不加载其它大字段）。
type ConversationRef struct {
	ID     string
	UserID string
	Extra  string
}

// ListScopeRefsAfter 按 id ASC 游标分页扫描顶层会话（parent_id IS NULL，包含 is_deleted=true 归档可恢复会话）。
// Go 侧解析 extra 过滤无痕（解析失败记 Error 并跳过该行，不按普通会话迁移）；过滤后不足 limit 继续翻页凑满批。
func (r *ConversationRepo) ListScopeRefsAfter(ctx context.Context, afterID string, limit int) ([]ConversationRef, error) {
	if limit <= 0 {
		limit = 200
	}
	var out []ConversationRef
	cursor := afterID
	pageSize := limit * 2
	if pageSize < 200 {
		pageSize = 200
	}
	for len(out) < limit {
		var rows []ConversationRef
		q := r.db.WithContext(ctx).Table("conversations").
			Select("id, user_id, extra").
			Where("parent_id IS NULL AND hidden = ?", false)
		if cursor != "" {
			q = q.Where("id > ?", cursor)
		}
		if err := q.Order("id ASC").Limit(pageSize).Scan(&rows).Error; err != nil {
			return nil, fmt.Errorf("list conversation scope refs: %w", err)
		}
		if len(rows) == 0 {
			break
		}
		cursor = rows[len(rows)-1].ID
		for _, row := range rows {
			eph, eerr := conversationExtraIsEphemeral(row.Extra)
			if eerr != nil {
				logging.L().Error("[conversation] parse extra failed, skip scope ref", zap.String("conv_id", row.ID), zap.Error(eerr))
				continue
			}
			if eph {
				continue
			}
			out = append(out, row)
			if len(out) >= limit {
				return out, nil
			}
		}
		if len(rows) < pageSize {
			break
		}
	}
	return out, nil
}

// ephemeralFromExtraJSON 从 extra JSON 派生 is_ephemeral（写路径用；损坏返回错误，不静默）。
func ephemeralFromExtraJSON(extraJSON string) (bool, error) {
	if strings.TrimSpace(extraJSON) == "" || strings.TrimSpace(extraJSON) == "{}" {
		return false, nil
	}
	var extra model.ConversationExtra
	if err := json.Unmarshal([]byte(extraJSON), &extra); err != nil {
		return false, fmt.Errorf("parse conversation extra: %w", err)
	}
	return extra.Ephemeral, nil
}

func ephemeralFromExtra(extra *model.ConversationExtra) (bool, error) {
	if extra == nil {
		return false, nil
	}
	b, err := json.Marshal(extra)
	if err != nil {
		return false, fmt.Errorf("marshal conversation extra: %w", err)
	}
	return ephemeralFromExtraJSON(string(b))
}

// BackfillIsEphemeral 按 Go 逐行解析 extra 回填 conversations.is_ephemeral（幂等；MySQL/SQLite 同逻辑）。
// 返回扫描行数与实际更新行数。
func BackfillIsEphemeral(ctx context.Context, db *gorm.DB) (scanned, updated int64, err error) {
	type row struct {
		ID    string
		Extra string
		IsEph bool
	}
	const page = 500
	var lastID string
	for {
		var rows []row
		q := db.WithContext(ctx).Table("conversations").Select("id, extra, is_ephemeral AS is_eph")
		if lastID != "" {
			q = q.Where("id > ?", lastID)
		}
		if err := q.Order("id ASC").Limit(page).Scan(&rows).Error; err != nil {
			return scanned, updated, fmt.Errorf("backfill is_ephemeral scan: %w", err)
		}
		if len(rows) == 0 {
			break
		}
		lastID = rows[len(rows)-1].ID
		scanned += int64(len(rows))
		for _, r := range rows {
			eph, perr := conversationExtraIsEphemeral(r.Extra)
			if perr != nil {
				return scanned, updated, fmt.Errorf("backfill is_ephemeral parse extra id=%s: %w", r.ID, perr)
			}
			if eph == r.IsEph {
				continue
			}
			op := "false"
			if eph {
				op = "true"
			}
			// CAS：仅当 extra 仍是扫描时的值才更新，避免覆盖扫描与更新之间并发的 PATCH。
			res := db.WithContext(ctx).Model(&model.Conversation{}).
				Where("id = ? AND extra = ?", r.ID, r.Extra).
				UpdateColumn("is_ephemeral", eph)
			if res.Error != nil {
				return scanned, updated, fmt.Errorf("backfill is_ephemeral set %s: %w", op, res.Error)
			}
			updated += res.RowsAffected
		}
	}
	return scanned, updated, nil
}

// CountEphemeralInconsistent 启动自检：统计 is_ephemeral 列与 extra 不一致的会话数（只读）。
func CountEphemeralInconsistent(ctx context.Context, db *gorm.DB) (int64, error) {
	_, mismatched, err := BackfillIsEphemeralDry(ctx, db)
	return mismatched, err
}

// BackfillIsEphemeralDry 只读统计不一致行数（启动自检用，不写库）。
func BackfillIsEphemeralDry(ctx context.Context, db *gorm.DB) (scanned, mismatched int64, err error) {
	type row struct {
		ID    string
		Extra string
		IsEph bool
	}
	const page = 500
	var lastID string
	for {
		var rows []row
		q := db.WithContext(ctx).Table("conversations").Select("id, extra, is_ephemeral AS is_eph")
		if lastID != "" {
			q = q.Where("id > ?", lastID)
		}
		if err := q.Order("id ASC").Limit(page).Scan(&rows).Error; err != nil {
			return scanned, mismatched, fmt.Errorf("audit is_ephemeral scan: %w", err)
		}
		if len(rows) == 0 {
			break
		}
		lastID = rows[len(rows)-1].ID
		scanned += int64(len(rows))
		for _, r := range rows {
			eph, perr := conversationExtraIsEphemeral(r.Extra)
			if perr != nil {
				return scanned, mismatched, fmt.Errorf("audit is_ephemeral parse extra id=%s: %w", r.ID, perr)
			}
			if eph != r.IsEph {
				mismatched++
			}
		}
	}
	return scanned, mismatched, nil
}

// conversationExtraIsEphemeral 解析 extra 判断无痕；空/{} 为非无痕，损坏 JSON 返回错误（不静默当普通会话）。
func conversationExtraIsEphemeral(extraJSON string) (bool, error) {
	if strings.TrimSpace(extraJSON) == "" || strings.TrimSpace(extraJSON) == "{}" {
		return false, nil
	}
	var extra model.ConversationExtra
	if err := json.Unmarshal([]byte(extraJSON), &extra); err != nil {
		return false, fmt.Errorf("parse conversation extra: %w", err)
	}
	return extra.Ephemeral, nil
}

// ListRefsByIDs 批量取会话引用（Phase A 一次性取任务对应会话的 user/extra）。
func (r *ConversationRepo) ListRefsByIDs(ctx context.Context, ids []string) ([]ConversationRef, error) {
	return r.listRefsByIDs(r.db.WithContext(ctx), ids)
}

// ListRefsByIDsTx 事务内版本（Phase A）。
func (r *ConversationRepo) ListRefsByIDsTx(tx *gorm.DB, ids []string) ([]ConversationRef, error) {
	return r.listRefsByIDs(tx, ids)
}

func (r *ConversationRepo) listRefsByIDs(q *gorm.DB, ids []string) ([]ConversationRef, error) {
	var out []ConversationRef
	const chunkSize = 200
	for start := 0; start < len(ids); start += chunkSize {
		end := min(start+chunkSize, len(ids))
		var rows []ConversationRef
		if err := q.Table("conversations").Select("id, user_id, extra").
			Where("id IN ?", ids[start:end]).Scan(&rows).Error; err != nil {
			return nil, fmt.Errorf("list conversation refs by ids: %w", err)
		}
		out = append(out, rows...)
	}
	return out, nil
}

// purgeCompactionsByScope 无痕/物理删除：按会话 scope 硬删 compaction 记录（普通软删/归档保留）。
func purgeCompactionsByScope(tx *gorm.DB, scope []string) error {
	if len(scope) == 0 {
		return nil
	}
	if err := tx.Where("conversation_id IN ?", scope).Delete(&model.ConversationCompaction{}).Error; err != nil {
		return err
	}
	return nil
}
