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
	"xhan-helper/internal/util"
)

// DefaultCursorRounds — 游标分页默认轮数（轮级/条级通用）
const DefaultCursorRounds = 7

// MessageRepo — 消息数据访问
type MessageRepo struct {
	db      *gorm.DB
	runtime *ConversationRuntime
}

// NewMessageRepo 创建 MessageRepo（runtime 必需：唯一实例由装配层注入）。
func NewMessageRepo(db *gorm.DB, runtime *ConversationRuntime) *MessageRepo {
	if runtime == nil {
		panic("message_repo: runtime is required (wiring bug)")
	}
	return &MessageRepo{db: db, runtime: runtime}
}

// Create 创建新消息（持会话 opLock，与 fork/rewind/压缩写入串行）。
func (r *MessageRepo) Create(ctx context.Context, m *model.Message) error {
	unlock := r.runtime.Lock(m.ConversationID)
	defer unlock()
	return r.db.WithContext(ctx).Create(m).Error
}

// SetArtifactsJSON — 把本轮产出的 HTML 产物引用挂到 assistant 消息上。
// 只在本轮结束时调一次（正文不在这里，见 docs/design/html-artifact §五）。
func (r *MessageRepo) SetArtifactsJSON(ctx context.Context, msgID, artifactsJSON string) error {
	if msgID == "" {
		return nil
	}
	return r.db.WithContext(ctx).Model(&model.Message{}).
		Where("id = ?", msgID).
		Update("artifacts_json", artifactsJSON).Error
}

// SetImageCardsJSON — 把本轮生成的图片引用挂到 assistant 消息上。
// 只在本轮结束时调一次（图片正文在图床，消息只存引用）。
func (r *MessageRepo) SetImageCardsJSON(ctx context.Context, msgID, cardsJSON string) error {
	if msgID == "" {
		return nil
	}
	return r.db.WithContext(ctx).Model(&model.Message{}).
		Where("id = ?", msgID).
		Update("image_cards_json", cardsJSON).Error
}

// DebugJSONUpdate — 单条调试 JSON 落库更新（异步刷盘用）
type DebugJSONUpdate struct {
	MessageID   string
	RequestJSON *string
}

// BatchUpdateDebugJSON 单事务批量更新 request_json（异步刷盘用）。
// 任一条失败整个事务回滚（debug 数据 best-effort，不逐条兜底）。
func (r *MessageRepo) BatchUpdateDebugJSON(ctx context.Context, updates []DebugJSONUpdate) error {
	if len(updates) == 0 {
		return nil
	}
	return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, u := range updates {
			if err := tx.Model(&model.Message{}).
				Where("id = ?", u.MessageID).
				Update("request_json", u.RequestJSON).Error; err != nil {
				return err
			}
		}
		return nil
	})
}

// ClearDebugJSONRange 清空 [after, before) 内消息的 request_json；after 为零值时不设下界。
// 生产按增量窗口调用（上次水位 .. 本次 cutoff），避免「稳态 0 命中」时每次扫完整张表。
func (r *MessageRepo) ClearDebugJSONRange(ctx context.Context, after, before time.Time, limit int) (int64, error) {
	if limit <= 0 {
		limit = 500
	}
	q := r.db.WithContext(ctx).Model(&model.Message{}).
		Where("created_at < ? AND request_json IS NOT NULL", before)
	if !after.IsZero() {
		q = q.Where("created_at >= ?", after)
	}
	res := q.Limit(limit).Update("request_json", nil)
	return res.RowsAffected, res.Error
}

// extraDebugKeys — message.extra 中的检索调试字段（保留清理时整键删除）。
// 功能字段（usage / window_size / session_start_msg_id / no_merge）必须保留，不得列入。
// prompt_trace 是旧格式的 trace 容器，内容仅 providers，整键删除安全。
var extraDebugKeys = []string{"providers", "user_message_prefix", "history_builder_msg_ids", "prompt_trace"}

// ClearExtraDebugRange 清除 [after, before) 内消息 extra 中的调试字段，保留功能字段，
// 返回本批实际改写的行数。after 为零值时不设下界。
// JSON 处理在 Go 侧完成（map 键删除），兼容 SQLite/MySQL。
// 解析失败的脏数据行跳过并记日志，不删除、不报错；无匹配行返回 0。
func (r *MessageRepo) ClearExtraDebugRange(ctx context.Context, after, before time.Time, limit int) (int64, error) {
	if limit <= 0 {
		limit = 500
	}
	var rows []struct {
		ID    string
		Extra *string
	}
	q := r.db.WithContext(ctx).Model(&model.Message{}).
		Select("id, extra").
		Where("created_at < ? AND extra IS NOT NULL AND extra != '' AND "+
			"(extra LIKE ? OR extra LIKE ? OR extra LIKE ?)",
			before, `%"providers"%`, `%user_message_prefix%`, `%history_builder_msg_ids%`)
	if !after.IsZero() {
		q = q.Where("created_at >= ?", after)
	}
	if err := q.Limit(limit).Find(&rows).Error; err != nil {
		return 0, fmt.Errorf("list messages with extra trace: %w", err)
	}
	if len(rows) == 0 {
		return 0, nil
	}
	var cleared int64
	err := r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
		for _, row := range rows {
			if row.Extra == nil || *row.Extra == "" {
				continue
			}
			var fields map[string]json.RawMessage
			if err := json.Unmarshal([]byte(*row.Extra), &fields); err != nil {
				logging.L().Error(fmt.Sprintf("[extra_retention] msg %s extra unmarshal", row.ID), zap.Error(err))
				continue
			}
			changed := false
			for _, k := range extraDebugKeys {
				if _, ok := fields[k]; ok {
					delete(fields, k)
					changed = true
				}
			}
			if !changed {
				continue
			}
			b, err := json.Marshal(fields)
			if err != nil {
				logging.L().Error(fmt.Sprintf("[extra_retention] msg %s extra marshal", row.ID), zap.Error(err))
				continue
			}
			s := string(b)
			if err := tx.Model(&model.Message{}).Where("id = ?", row.ID).Update("extra", s).Error; err != nil {
				return fmt.Errorf("update msg %s extra: %w", row.ID, err)
			}
			cleared++
		}
		return nil
	})
	return cleared, err
}

// SoftDelete 软删除消息（标记 status=2；持所属会话 opLock）。
func (r *MessageRepo) SoftDelete(ctx context.Context, id, userID string) error {
	var row model.Message
	err := r.db.WithContext(ctx).Select("conversation_id").
		Where("id = ? AND user_id = ?", id, userID).First(&row).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load message conversation for soft delete: %w", err)
	}
	unlock := r.runtime.Lock(row.ConversationID)
	defer unlock()
	return r.db.WithContext(ctx).
		Model(&model.Message{}).
		Where("id = ? AND user_id = ? AND status = ?", id, userID, 1).
		Update("status", 2).Error
}

// GetByID 按 ID 查单条消息，未找到返回 (nil, nil)
func (r *MessageRepo) GetByID(ctx context.Context, id string) (*model.Message, error) {
	var m model.Message
	err := r.db.WithContext(ctx).Where("id = ? AND status = ?", id, 1).First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// GetByIDCols 按 ID 查单条消息，可指定查询列（跳过 RequestJSON 等大字段）。
// 不传 cols 时默认只查常用字段：id, conversation_id, user_id, role, content, created_at
func (r *MessageRepo) GetByIDCols(ctx context.Context, id string, cols ...string) (*model.Message, error) {
	return r.getByIDCols(ctx, "", id, cols...)
}

// GetByIDColsForUser 按 ID + 归属用户查单条非子会话消息（message_search 锚点用）。
func (r *MessageRepo) GetByIDColsForUser(ctx context.Context, userID, id string, cols ...string) (*model.Message, error) {
	if userID == "" {
		return nil, nil
	}
	return r.getByIDCols(ctx, userID, id, cols...)
}

func (r *MessageRepo) getByIDCols(ctx context.Context, userID, id string, cols ...string) (*model.Message, error) {
	if len(cols) == 0 {
		cols = []string{"id", "conversation_id", "user_id", "role", "content", "created_at"}
	}
	q := r.db.WithContext(ctx).
		Select(cols).
		Where("id = ? AND status = ? AND is_sub_agent = 0", id, 1)
	if userID != "" {
		q = q.Where("user_id = ?", userID)
	}
	var m model.Message
	err := q.First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &m, nil
}

// ListByConversation 获取会话的消息列表（按时间正序）
func (r *MessageRepo) ListByConversation(ctx context.Context, convID string, limit int) ([]model.Message, error) {
	var list []model.Message
	err := r.db.WithContext(ctx).
		Where("conversation_id = ? AND status = ?", convID, model.MsgStatusNormal).
		Order("created_at ASC, id ASC").Limit(limit).
		Find(&list).Error
	return list, err
}

// ListByConversationRecent 获取会话最近 N 条消息，按时间正序返回
func (r *MessageRepo) ListByConversationRecent(ctx context.Context, convID string, limit int) ([]model.Message, error) {
	var list []model.Message
	err := r.db.WithContext(ctx).
		Where("conversation_id = ? AND status = ?", convID, model.MsgStatusNormal).
		Order("created_at DESC, id DESC").Limit(limit).
		Find(&list).Error
	if err != nil {
		return nil, err
	}
	// 反转回时间正序
	for i, j := 0, len(list)-1; i < j; i, j = i+1, j-1 {
		list[i], list[j] = list[j], list[i]
	}
	return list, nil
}

// CursorResult — 游标分页结果
type CursorResult struct {
	Messages      []model.Message `json:"messages"`
	HasMoreBefore bool            `json:"has_more_before"`
	HasMoreAfter  bool            `json:"has_more_after"`
	OldestCursor  string          `json:"oldest_cursor"`
	NewestCursor  string          `json:"newest_cursor"`
}

// ListByConversationCursor 基于游标的分页查询
// cursor: 锚点消息 ID（空则从最新开始）
// direction: "before" 加载更旧消息，"after" 加载更新消息
func (r *MessageRepo) ListByConversationCursor(ctx context.Context, convID, cursor, direction string, limit int) (*CursorResult, error) {
	if limit <= 0 || limit > 50 {
		limit = 10
	}

	var anchorTime *time.Time
	if cursor != "" {
		var m model.Message
		err := r.db.WithContext(ctx).Where("id = ?", cursor).First(&m).Error
		if err == nil {
			anchorTime = &m.CreatedAt
		}
	}

	var messages []model.Message
	var err error

	if direction == "after" && anchorTime != nil {
		messages, err = r.loadAfter(ctx, convID, *anchorTime, limit)
	} else {
		messages, err = r.loadBefore(ctx, convID, anchorTime, limit)
	}
	if err != nil {
		return nil, err
	}

	result := &CursorResult{Messages: messages}
	if len(messages) > 0 {
		result.OldestCursor = messages[0].ID
		result.NewestCursor = messages[len(messages)-1].ID
		result.HasMoreBefore = r.existsBefore(ctx, convID, messages[0].CreatedAt)
		result.HasMoreAfter = r.existsAfter(ctx, convID, messages[len(messages)-1].CreatedAt)
	}
	return result, nil
}

func (r *MessageRepo) loadBefore(ctx context.Context, convID string, anchor *time.Time, limit int) ([]model.Message, error) {
	q := r.db.WithContext(ctx).
		Where("conversation_id = ? AND status = ?", convID, model.MsgStatusNormal)
	if anchor != nil {
		q = q.Where("created_at < ?", *anchor)
	}
	// 取最近的 N 条较旧消息，先倒序再正过来
	var temp []model.Message
	err := q.Order("created_at DESC, id DESC").Limit(limit).Find(&temp).Error
	if err != nil {
		return nil, err
	}
	// 反转为正序
	for i, j := 0, len(temp)-1; i < j; i, j = i+1, j-1 {
		temp[i], temp[j] = temp[j], temp[i]
	}
	return temp, nil
}

func (r *MessageRepo) loadAfter(ctx context.Context, convID string, anchor time.Time, limit int) ([]model.Message, error) {
	var list []model.Message
	err := r.db.WithContext(ctx).
		Where("conversation_id = ? AND created_at > ?", convID, anchor).
		Order("created_at ASC, id ASC").Limit(limit).
		Find(&list).Error
	return list, err
}

func (r *MessageRepo) existsBefore(ctx context.Context, convID string, t time.Time) bool {
	var count int64
	r.db.WithContext(ctx).Model(&model.Message{}).
		Where("conversation_id = ? AND created_at < ? AND status = ?", convID, t, model.MsgStatusNormal).
		Count(&count)
	return count > 0
}

func (r *MessageRepo) existsAfter(ctx context.Context, convID string, t time.Time) bool {
	var count int64
	r.db.WithContext(ctx).Model(&model.Message{}).
		Where("conversation_id = ? AND created_at > ? AND status = ?", convID, t, model.MsgStatusNormal).
		Count(&count)
	return count > 0
}

// ListByConversationCursorByRounds 基于游标的轮级分页。
// 不再逐轮并发查询（buildRoundsFromUserMsgs），改为两次查询：
//  1. 找到目标 user 消息的时间边界
//  2. 一次范围查询拉取区间内全部消息
//
// 大幅降低 SQL 并发度和读放大。
func (r *MessageRepo) ListByConversationCursorByRounds(ctx context.Context, convID, cursor, direction string, rounds int) (*CursorResult, error) {
	if rounds <= 0 || rounds > 50 {
		rounds = DefaultCursorRounds
	}

	var anchorTime *time.Time
	if cursor != "" {
		var m model.Message
		err := r.db.WithContext(ctx).Where("id = ?", cursor).First(&m).Error
		if err == nil {
			anchorTime = &m.CreatedAt
		}
	}

	if anchorTime != nil {
		return r.listRoundsWithCursor(ctx, convID, anchorTime, rounds)
	}
	return r.listRoundsNoCursor(ctx, convID, rounds)
}

// listRoundsNoCursor 无 cursor：拉取最新 N 轮消息。
// 查最新 N 条 user 消息 → 取最旧 user 的时间 → 一次范围查询拉该时间至今的全部消息。
// 没有 user 消息的会话（如主动任务投递的首条就是 assistant）以及最早已选轮为首轮时，
// 从头拉起（包含首条 user 之前的 assistant 开场消息），避免返回空会话/丢开场消息。
func (r *MessageRepo) listRoundsNoCursor(ctx context.Context, convID string, rounds int) (*CursorResult, error) {
	userMsgs, err := r.loadUserMessagesBefore(ctx, convID, nil, rounds)
	if err != nil {
		return nil, err
	}
	if len(userMsgs) == 0 {
		messages, err := r.loadLatestMessagesBefore(ctx, convID, nil, rounds*30, true)
		if err != nil {
			return nil, err
		}
		result := &CursorResult{Messages: messages}
		if len(messages) > 0 {
			result.OldestCursor = messages[0].ID
			result.NewestCursor = messages[len(messages)-1].ID
			hasMoreBefore, err := r.existsMessageBefore(ctx, convID, messages[0].CreatedAt)
			if err != nil {
				return nil, err
			}
			result.HasMoreBefore = hasMoreBefore
		}
		return result, nil
	}

	oldestTime := userMsgs[0].CreatedAt
	hasMoreBefore, err := r.existsUserBefore(ctx, convID, oldestTime)
	if err != nil {
		return nil, err
	}
	var from *time.Time
	if hasMoreBefore {
		from = &oldestTime
	}
	messages, err := r.loadMessagesInRange(ctx, convID, from, nil, rounds*30, true) // 前端分页排除 tool 消息
	if err != nil {
		return nil, err
	}

	result := &CursorResult{Messages: messages}
	if len(messages) > 0 {
		result.OldestCursor = messages[0].ID
		result.NewestCursor = messages[len(messages)-1].ID
		result.HasMoreBefore = hasMoreBefore
		hasMoreAfter, err := r.existsUserAfter(ctx, convID, userMsgs[len(userMsgs)-1].CreatedAt)
		if err != nil {
			return nil, err
		}
		result.HasMoreAfter = hasMoreAfter
	}
	return result, nil
}

// listRoundsWithCursor 有 cursor：拉取 cursor 之前 N 轮消息。
// 查 cursor 之前 N+1 条 user 消息（+1 判 HasMoreBefore）→ 一次范围查询拉 [最旧user时间, cursor时间) 的全部消息；
// 没有 user 消息（或已无更早 user）时直接按消息时间向前翻，保住只有 assistant 的会话。
func (r *MessageRepo) listRoundsWithCursor(ctx context.Context, convID string, cursorTime *time.Time, rounds int) (*CursorResult, error) {
	userMsgs, err := r.loadUserMessagesBefore(ctx, convID, cursorTime, rounds+1)
	if err != nil {
		return nil, err
	}
	if len(userMsgs) == 0 {
		messages, err := r.loadLatestMessagesBefore(ctx, convID, cursorTime, rounds*30, true)
		if err != nil {
			return nil, err
		}
		result := &CursorResult{Messages: messages}
		if len(messages) > 0 {
			result.OldestCursor = messages[0].ID
			result.NewestCursor = messages[len(messages)-1].ID
			hasMoreBefore, err := r.existsMessageBefore(ctx, convID, messages[0].CreatedAt)
			if err != nil {
				return nil, err
			}
			hasMoreAfter, err := r.existsMessageAfter(ctx, convID, messages[len(messages)-1].CreatedAt)
			if err != nil {
				return nil, err
			}
			result.HasMoreBefore = hasMoreBefore
			result.HasMoreAfter = hasMoreAfter
		}
		return result, nil
	}

	hasMoreBefore := false
	if len(userMsgs) > rounds {
		hasMoreBefore = true
		userMsgs = userMsgs[:rounds]
	}

	oldestTime := userMsgs[0].CreatedAt
	var from *time.Time
	if hasMoreBefore {
		from = &oldestTime
	} else {
		earlierUser, err := r.existsUserBefore(ctx, convID, oldestTime)
		if err != nil {
			return nil, err
		}
		if earlierUser {
			from = &oldestTime
		}
	}
	messages, err := r.loadMessagesInRange(ctx, convID, from, cursorTime, rounds*30, true) // 前端分页排除 tool 消息
	if err != nil {
		return nil, err
	}

	result := &CursorResult{Messages: messages}
	if len(messages) > 0 {
		result.OldestCursor = messages[0].ID
		result.NewestCursor = messages[len(messages)-1].ID
		result.HasMoreBefore = hasMoreBefore
		hasMoreAfter, err := r.existsUserAfter(ctx, convID, userMsgs[len(userMsgs)-1].CreatedAt)
		if err != nil {
			return nil, err
		}
		result.HasMoreAfter = hasMoreAfter
	}
	return result, nil
}

// loadLatestMessagesBefore 取 before 之前最新的 limit 条正常消息（排除 tool，按时间正序返回）。
func (r *MessageRepo) loadLatestMessagesBefore(ctx context.Context, convID string, before *time.Time, limit int, excludeTool bool) ([]model.Message, error) {
	q := r.db.WithContext(ctx).
		Where("conversation_id = ? AND status = ?", convID, model.MsgStatusNormal)
	if excludeTool {
		q = q.Where("role != ?", "tool")
	}
	if before != nil {
		q = q.Where("created_at < ?", *before)
	}
	var temp []model.Message
	if err := q.Order("created_at DESC, id DESC").Limit(limit).Find(&temp).Error; err != nil {
		return nil, err
	}
	for i, j := 0, len(temp)-1; i < j; i, j = i+1, j-1 {
		temp[i], temp[j] = temp[j], temp[i]
	}
	return temp, nil
}

func (r *MessageRepo) existsMessageBefore(ctx context.Context, convID string, t time.Time) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&model.Message{}).
		Where("conversation_id = ? AND role != ? AND created_at < ? AND status = ?", convID, "tool", t, model.MsgStatusNormal).
		Count(&count).Error
	return count > 0, err
}

func (r *MessageRepo) existsMessageAfter(ctx context.Context, convID string, t time.Time) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&model.Message{}).
		Where("conversation_id = ? AND role != ? AND created_at > ? AND status = ?", convID, "tool", t, model.MsgStatusNormal).
		Count(&count).Error
	return count > 0, err
}

// loadMessagesInRange 拉取指定时间范围内的全部正常消息。
// loadMessagesInRange 拉取指定时间范围内的正常消息。
// excludeTool=true 时排除 role='tool' 消息（前端分页用：tool 结果最终被 cleanMessages
// 丢弃并注入 assistant，查询时直接过滤可避免巨型工具轮撑爆 limit 截断最新消息）。
func (r *MessageRepo) loadMessagesInRange(ctx context.Context, convID string, from, to *time.Time, limit int, excludeTool bool) ([]model.Message, error) {
	q := r.db.WithContext(ctx).
		Where("conversation_id = ? AND status = ?", convID, model.MsgStatusNormal)
	if excludeTool {
		q = q.Where("role != ?", "tool")
	}
	if from != nil {
		q = q.Where("created_at >= ?", *from)
	}
	if to != nil {
		q = q.Where("created_at < ?", *to)
	}
	var msgs []model.Message
	err := q.Order("created_at ASC, id ASC").Limit(limit).Find(&msgs).Error
	return msgs, err
}

// loadUserMessagesBefore 查询最近 N 条 role=user 消息（时间 < anchor），按时间正序返回。
func (r *MessageRepo) loadUserMessagesBefore(ctx context.Context, convID string, anchor *time.Time, limit int) ([]model.Message, error) {
	q := r.db.WithContext(ctx).
		Where("conversation_id = ? AND role = 'user' AND status = ?", convID, model.MsgStatusNormal)
	if anchor != nil {
		q = q.Where("created_at < ?", *anchor)
	}
	var temp []model.Message
	err := q.Order("created_at DESC, id DESC").Limit(limit).Find(&temp).Error
	if err != nil {
		return nil, err
	}
	for i, j := 0, len(temp)-1; i < j; i, j = i+1, j-1 {
		temp[i], temp[j] = temp[j], temp[i]
	}
	return temp, nil
}

// existsUserBefore 检查是否存在更早的 user 消息。
func (r *MessageRepo) existsUserBefore(ctx context.Context, convID string, t time.Time) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&model.Message{}).
		Where("conversation_id = ? AND role = 'user' AND created_at < ? AND status = ?", convID, t, model.MsgStatusNormal).
		Count(&count).Error
	return count > 0, err
}

// existsUserAfter 检查是否存在更新的 user 消息。
func (r *MessageRepo) existsUserAfter(ctx context.Context, convID string, t time.Time) (bool, error) {
	var count int64
	err := r.db.WithContext(ctx).Model(&model.Message{}).
		Where("conversation_id = ? AND role = 'user' AND created_at > ? AND status = ?", convID, t, model.MsgStatusNormal).
		Count(&count).Error
	return count > 0, err
}

// ListRecentRounds 取最近 N 轮，每轮是一个 user 消息及其后所有消息（直到下一个 user）
func (r *MessageRepo) ListRecentRounds(ctx context.Context, convID string, n int) ([][]model.Message, error) {
	// 1. 找到最近 N 条 user 消息
	var userMsgs []model.Message
	err := r.db.WithContext(ctx).
		Where("conversation_id = ? AND role = 'user' AND status = ?", convID, model.MsgStatusNormal).
		Order("created_at DESC, id DESC").Limit(n).
		Find(&userMsgs).Error
	if err != nil || len(userMsgs) == 0 {
		return nil, err
	}

	// 还原时间正序
	for i, j := 0, len(userMsgs)-1; i < j; i, j = i+1, j-1 {
		userMsgs[i], userMsgs[j] = userMsgs[j], userMsgs[i]
	}

	return r.buildRoundsFromUserMsgs(ctx, userMsgs, nil)
}

// GetRoundsByUserMsgIDs 根据一批 user 消息 ID 取出完整轮（不限制会话，支持跨会话检索）
func (r *MessageRepo) GetRoundsByUserMsgIDs(ctx context.Context, userMsgIDs []string) ([][]model.Message, error) {
	if len(userMsgIDs) == 0 {
		return nil, nil
	}
	var userMsgs []model.Message
	err := r.db.WithContext(ctx).
		Where("id IN ? AND status = ?", userMsgIDs, model.MsgStatusNormal).
		Order("created_at ASC, id ASC").
		Find(&userMsgs).Error
	if err != nil {
		return nil, err
	}
	return r.buildRoundsFromUserMsgs(ctx, userMsgs, nil)
}

// buildRoundsFromUserMsgs 给定已排序的 user 消息列表，并发取出每轮的完整消息。
// 每条 user 消息使用其自身的 ConversationID，支持跨会话的轮组装。
// endTime 可选：不为 nil 时作为最后一个 user 消息的上界（避免末轮无界溢出到相邻批次）。
//
// 为什么用逐轮查询 + 并发，而不是一次全量拉取？
// 上游 userMsgs 来自「最近 N 轮 + 向量检索 Top-M 轮」混合策略，命中点可能稀疏分布在消息历史中。
// 一次 WHERE created_at >= earliestTime 会拖出最早到最晚之间的所有消息，读放大严重。
// 逐轮查询每轮有 < nextUserMsg.CreatedAt 的紧上限 + Limit(20)，结果集小且可控；
// 再通过 LoadConcurrent 以最大并发度 5 并行，总延迟接近单次查询，但没有读放大。
func (r *MessageRepo) buildRoundsFromUserMsgs(ctx context.Context, userMsgs []model.Message, endTime *time.Time) ([][]model.Message, error) {
	if len(userMsgs) == 0 {
		return nil, nil
	}

	tasks := make([]func(ctx context.Context) ([]model.Message, error), len(userMsgs))
	for i, um := range userMsgs {
		idx := i
		userMsg := um
		tasks[idx] = func(taskCtx context.Context) ([]model.Message, error) {
			q := r.db.WithContext(taskCtx).
				Where("conversation_id = ? AND created_at >= ? AND status = ?", userMsg.ConversationID, userMsg.CreatedAt, model.MsgStatusNormal)
			// 上界优先级：下一个 user 消息 > endTime 参数
			if idx+1 < len(userMsgs) && userMsgs[idx+1].ConversationID == userMsg.ConversationID {
				q = q.Where("created_at < ?", userMsgs[idx+1].CreatedAt)
			} else if endTime != nil {
				q = q.Where("created_at < ?", *endTime)
			}
			var msgs []model.Message
			// 无 Limit：每轮查询已有 created_at 紧上界（< 下一条 user 消息），
			// 拉取的是该轮真实消息数（巨型 ReAct 轮可达 150+ 条）——这是 LLM 后续推理必需的数据，
			// 设上限会截断轮尾（孤儿 tool_call、后续对话丢失该轮内容）。
			err := q.Order("created_at ASC, id ASC").Find(&msgs).Error
			return msgs, err
		}
	}

	return util.LoadConcurrent(ctx, 5, tasks)
}

// GetMessagesSince 获取从指定时间开始的消息（同会话，按时间正序），用于启发式获取一轮对话
func (r *MessageRepo) GetMessagesSince(ctx context.Context, convID string, since time.Time, limit int) ([]model.Message, error) {
	if limit <= 0 {
		limit = 50
	}
	var list []model.Message
	err := r.db.WithContext(ctx).
		Where("conversation_id = ? AND created_at >= ? AND status = ?", convID, since, 1).
		Order("created_at ASC, id ASC").Limit(limit).
		Find(&list).Error
	return list, err
}

// ListRecentUserMessages 获取会话最近 N 条 role=user 消息，按时间倒序
func (r *MessageRepo) ListRecentUserMessages(ctx context.Context, convID string, limit int) ([]model.Message, error) {
	var list []model.Message
	err := r.db.WithContext(ctx).
		Where("conversation_id = ? AND role = 'user' AND status = ?", convID, model.MsgStatusNormal).
		Order("created_at DESC, id DESC").Limit(limit).
		Find(&list).Error
	return list, err
}

// ListRecentUserMessageContents 只取最近 N 条 user 消息的正文，按时间倒序。
// 给「校验 facts 是不是用户原话」这类只需要正文的调用方用：不拉 xml_context / request_json
// 这些大字段（record_memory 是每轮对话都走的热路径）。
func (r *MessageRepo) ListRecentUserMessageContents(ctx context.Context, convID string, limit int) ([]string, error) {
	var out []string
	err := r.db.WithContext(ctx).Model(&model.Message{}).
		Where("conversation_id = ? AND role = 'user' AND status = ?", convID, model.MsgStatusNormal).
		Order("created_at DESC, id DESC").Limit(limit).
		Pluck("content", &out).Error
	return out, err
}

// ListUserMessagesBefore 查询指定时间之前会话的 user role 消息，取最近的 limit 条（按时间正序返回）。
// 内部用 DESC+反转，确保冷启动时取到窗口外最近的消息而非最老的。
func (r *MessageRepo) ListUserMessagesBefore(ctx context.Context, convID string, before time.Time, limit int) ([]model.Message, error) {
	if limit <= 0 {
		limit = 50
	}
	var list []model.Message
	err := r.db.WithContext(ctx).
		Where("conversation_id = ? AND role = 'user' AND created_at < ? AND status = ?",
			convID, before, model.MsgStatusNormal).
		Order("created_at DESC, id DESC").Limit(limit).
		Find(&list).Error
	if err != nil {
		return nil, err
	}
	// 反转回时间正序
	for i, j := 0, len(list)-1; i < j; i, j = i+1, j-1 {
		list[i], list[j] = list[j], list[i]
	}
	return list, nil
}

// ListUserMessagesBetween 查询指定时间范围内会话的 user role 消息（按时间正序）。
// after 和 before 为闭区间（含边界）。
// limit <= 0 表示不限制数量。
func (r *MessageRepo) ListUserMessagesBetween(ctx context.Context, convID string, after, before time.Time, limit int) ([]model.Message, error) {
	var list []model.Message
	q := r.db.WithContext(ctx).
		Where("conversation_id = ? AND role = 'user' AND created_at >= ? AND created_at <= ? AND status = ? AND is_sub_agent = 0",
			convID, after, before, model.MsgStatusNormal).
		Order("created_at ASC, id ASC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	err := q.Find(&list).Error
	if err != nil {
		return nil, err
	}
	return list, nil
}

// ListChatMessagesBetween 查询指定时间范围内会话的真实对话消息（user + assistant），按时间正序。
// 排除 tool 消息（可能是巨型 longtext）与内部消息（verify 草稿 / 工具结果）。
// after 和 before 为闭区间（含边界）。limit <= 0 表示不限制数量。
func (r *MessageRepo) ListChatMessagesBetween(ctx context.Context, convID string, after, before time.Time, limit int) ([]model.Message, error) {
	var list []model.Message
	q := r.db.WithContext(ctx).
		Where("conversation_id = ? AND role IN ('user','assistant') AND is_internal = 0 AND created_at >= ? AND created_at <= ? AND status = ?",
			convID, after, before, model.MsgStatusNormal).
		Order("created_at ASC, id ASC")
	if limit > 0 {
		q = q.Limit(limit)
	}
	err := q.Find(&list).Error
	if err != nil {
		return nil, err
	}
	return list, nil
}

// buildMessageFilterQuery — 构造共享的 WHERE 过滤条件（user_id, status, role, keywords, convID, time range）。
// subConversationExclusion — 排除子会话（subAgent）消息的 SQL 条件。
// 子会话消息（MsgSink 落库时置 IsSubAgent=true）只服务于其任务本身，
// 不参与任何"按用户扫描"的后台统计/检索聚合（后台反思的活动统计、
// message_search 等），避免污染用户活动数据。
const subConversationExclusion = "is_sub_agent = 0"

// ephemeralConversationExclusion — 排除无痕会话的消息（conversations.is_ephemeral 单一来源列）。
const ephemeralConversationExclusion = "NOT EXISTS (SELECT 1 FROM conversations c WHERE c.id = messages.conversation_id AND c.is_ephemeral = 1)"

func (r *MessageRepo) buildMessageFilterQuery(ctx context.Context, userID string, keywords []string, role, convID string, after, before *time.Time) *gorm.DB {
	q := r.db.WithContext(ctx).Model(&model.Message{}).
		Where("user_id = ? AND status = ?", userID, model.MsgStatusNormal).
		Where(subConversationExclusion).
		Where(ephemeralConversationExclusion)

	if role != "" {
		q = q.Where("role IN ?", util.SplitAndTrim(role))
	}
	if len(keywords) > 0 {
		var ors []string
		var args []any
		for _, kw := range keywords {
			kw = strings.TrimSpace(kw)
			if kw == "" {
				continue
			}
			ors = append(ors, "(content LIKE ? OR original_content LIKE ?)")
			args = append(args, "%"+kw+"%", "%"+kw+"%")
		}
		if len(ors) > 0 {
			q = q.Where("("+strings.Join(ors, " OR ")+")", args...)
		}
	}
	if convID != "" {
		q = q.Where("conversation_id = ?", convID)
	}
	if after != nil {
		q = q.Where("created_at > ?", *after)
	}
	if before != nil {
		q = q.Where("created_at < ?", *before)
	}
	return q
}

// searchMessages — 在 buildMessageFilterQuery 基础上叠加 cursor + order + limit+1 分页。
func (r *MessageRepo) searchMessages(ctx context.Context, userID string, keywords []string, role, convID string, after, before *time.Time, cursor *time.Time, direction string, limit int) ([]model.Message, bool, error) {
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	q := r.buildMessageFilterQuery(ctx, userID, keywords, role, convID, after, before)

	isAsc := direction == "asc"

	if cursor != nil {
		if isAsc {
			q = q.Where("created_at > ?", *cursor)
		} else {
			q = q.Where("created_at < ?", *cursor)
		}
	}

	if isAsc {
		q = q.Order("created_at ASC, id ASC")
	} else {
		q = q.Order("created_at DESC, id DESC")
	}

	// limit+1 detect hasMore
	var list []model.Message
	if err := q.Limit(limit + 1).Find(&list).Error; err != nil {
		return nil, false, err
	}

	hasMore := len(list) > limit
	if hasMore {
		list = list[:limit]
	}
	return list, hasMore, nil
}

// SearchMessagesByCursor 按关键词搜索消息，cursor 分页（DESC，最新在前）。
// keywords 之间为 OR 关系。role 为空时不过滤 role（查全部角色），支持逗号分隔多 role。
// convID 为空时跨所有会话搜索。after 非 nil 时只搜该时间之后的消息（调用方用于收窄扫描范围）。
// cursor 为 nil 表示首页。
func (r *MessageRepo) SearchMessagesByCursor(ctx context.Context, userID string, keywords []string, role, convID string, after *time.Time, cursor *time.Time, limit int) ([]model.Message, bool, error) {
	return r.searchMessages(ctx, userID, keywords, role, convID, after, nil, cursor, "desc", limit)
}

// SearchMessagesByTimeCursor 按时间范围搜索消息，cursor 分页。
// after/before 为 nil 表示不限制该方向。direction 为 "asc" 或 "desc"。cursor 为 nil 表示首页。
func (r *MessageRepo) SearchMessagesByTimeCursor(ctx context.Context, userID, role, convID string, after, before *time.Time, cursor *time.Time, direction string, limit int) ([]model.Message, bool, error) {
	return r.searchMessages(ctx, userID, nil, role, convID, after, before, cursor, direction, limit)
}

// CountMessages 统计符合条件的消息总数。支持 keyword+time+role+convID 全维度组合。
func (r *MessageRepo) CountMessages(ctx context.Context, userID string, keywords []string, role, convID string, after, before *time.Time) (int64, error) {
	var count int64
	err := r.buildMessageFilterQuery(ctx, userID, keywords, role, convID, after, before).Count(&count).Error
	if err != nil {
		return 0, err
	}
	return count, nil
}

// GetByIDs 批量按 ID 获取消息（同一用户范围，静默跳过不存在的）。
func (r *MessageRepo) GetByIDs(ctx context.Context, ids []string, userID string) ([]model.Message, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	var list []model.Message
	if err := r.db.WithContext(ctx).
		Where("id IN ? AND user_id = ? AND status = ? AND is_sub_agent = 0", ids, userID, model.MsgStatusNormal).
		Order("created_at ASC, id ASC").
		Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

// GetUserConversationMessagesByIDs 批量取某用户在某会话内的正常 user 消息（用于锚点成本归属校验，静默跳过不存在的）。
func (r *MessageRepo) GetUserConversationMessagesByIDs(ctx context.Context, convID, userID string, ids []string) ([]model.Message, error) {
	if len(ids) == 0 || convID == "" || userID == "" {
		return nil, nil
	}
	var list []model.Message
	if err := r.db.WithContext(ctx).
		Where("id IN ? AND conversation_id = ? AND user_id = ? AND role = ? AND status = ?",
			ids, convID, userID, "user", model.MsgStatusNormal).
		Find(&list).Error; err != nil {
		return nil, err
	}
	return list, nil
}

// ConversationIDsByMessageIDs 批量查消息所属会话 ID（Warmup 补 conv_id metadata 用；不按 status 过滤）。
func (r *MessageRepo) ConversationIDsByMessageIDs(ctx context.Context, ids []string) (map[string]string, error) {
	out := make(map[string]string, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	const chunkSize = 500
	for start := 0; start < len(ids); start += chunkSize {
		end := min(start+chunkSize, len(ids))
		var rows []struct {
			ID             string
			ConversationID string
		}
		if err := r.db.WithContext(ctx).Table("messages").
			Select("id, conversation_id").
			Where("id IN ?", ids[start:end]).Scan(&rows).Error; err != nil {
			return nil, fmt.Errorf("conversation ids by message ids: %w", err)
		}
		for _, row := range rows {
			out[row.ID] = row.ConversationID
		}
	}
	return out, nil
}

// —— compaction 历史加载/快照查询（统一 (created_at ASC, id ASC) 全序）——

// compactionMessageCols — 历史加载/渲染需要的列（跳过 request_json/response_json 等大字段）。
const compactionMessageCols = "id, conversation_id, user_id, role, content, original_content, xml_context, reasoning_content, encrypted_content, tool_calls_json, tool_call_id, image_ids, is_internal, extra, status, created_at"

// GetByIDAnyStatus 按 ID 查单条消息（不带 status 过滤）：边界重建看软删行是否仍在。物理不存在返回 (nil, nil)。
func (r *MessageRepo) GetByIDAnyStatus(ctx context.Context, id string) (*model.Message, error) {
	if id == "" {
		return nil, nil
	}
	var m model.Message
	err := r.db.WithContext(ctx).Select(compactionMessageCols).Where("id = ?", id).First(&m).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("get message by id: %w", err)
	}
	return &m, nil
}

// GetByIDsAnyStatus 批量按 ID 查消息（不带 status 过滤），返回 id→消息；物理不存在的 ID 不在 map 中。
func (r *MessageRepo) GetByIDsAnyStatus(ctx context.Context, ids []string) (map[string]*model.Message, error) {
	out := make(map[string]*model.Message, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var list []model.Message
	if err := r.db.WithContext(ctx).Select(compactionMessageCols).Where("id IN ?", ids).Find(&list).Error; err != nil {
		return nil, fmt.Errorf("get messages by ids any status: %w", err)
	}
	for i := range list {
		m := list[i]
		out[m.ID] = &m
	}
	return out, nil
}

// ListRenderableMessages 全部 status=1 消息，按 (created_at ASC, id ASC) 全序。
func (r *MessageRepo) ListRenderableMessages(ctx context.Context, convID string) ([]model.Message, error) {
	var list []model.Message
	if err := r.db.WithContext(ctx).
		Select(compactionMessageCols).
		Where("conversation_id = ? AND status = ?", convID, model.MsgStatusNormal).
		Order("created_at ASC, id ASC").Find(&list).Error; err != nil {
		return nil, fmt.Errorf("list renderable messages: %w", err)
	}
	return list, nil
}

// ListRenderableExtras 轻量扫描会话内可渲染消息的 extra（只取 id/extra 两列，避免 pinned delta 每轮拉全量正文）。
func (r *MessageRepo) ListRenderableExtras(ctx context.Context, convID string) ([]model.Message, error) {
	var list []model.Message
	if err := r.db.WithContext(ctx).
		Select("id, extra").
		Where("conversation_id = ? AND status = ?", convID, model.MsgStatusNormal).
		Order("created_at ASC, id ASC").Find(&list).Error; err != nil {
		return nil, fmt.Errorf("list renderable message extras: %w", err)
	}
	return list, nil
}

// ListRenderableMessagesAfterCoord 取全序严格位于 (t, id) 之后且 status=1 的消息。
func (r *MessageRepo) ListRenderableMessagesAfterCoord(ctx context.Context, convID string, t time.Time, id string) ([]model.Message, error) {
	var list []model.Message
	if err := r.db.WithContext(ctx).
		Select(compactionMessageCols).
		Where("conversation_id = ? AND status = ?", convID, model.MsgStatusNormal).
		Where("(created_at > ? OR (created_at = ? AND id > ?))", t, t, id).
		Order("created_at ASC, id ASC").Find(&list).Error; err != nil {
		return nil, fmt.Errorf("list renderable messages after coord: %w", err)
	}
	return list, nil
}

// ListRenderableMessagesBetweenCoords 取全序 [start, end] 闭区间内且 status=1 的消息。
func (r *MessageRepo) ListRenderableMessagesBetweenCoords(ctx context.Context, convID string, startT time.Time, startID string, endT time.Time, endID string) ([]model.Message, error) {
	var list []model.Message
	if err := r.db.WithContext(ctx).
		Select(compactionMessageCols).
		Where("conversation_id = ? AND status = ?", convID, model.MsgStatusNormal).
		Where("(created_at > ? OR (created_at = ? AND id >= ?))", startT, startT, startID).
		Where("(created_at < ? OR (created_at = ? AND id <= ?))", endT, endT, endID).
		Order("created_at ASC, id ASC").Find(&list).Error; err != nil {
		return nil, fmt.Errorf("list renderable messages between coords: %w", err)
	}
	return list, nil
}

// —— 后处理水位查询（profile_extract / event_assemble）——

// MessageCoord — 消息全序坐标 (created_at, id)。
type MessageCoord struct {
	Time time.Time
	ID   string
}

// messageCursorJSON — profile_extract 水位游标 JSON 形态：{"t":"RFC3339Nano","id":"<msgID>"}。
type messageCursorJSON struct {
	T  string `json:"t"`
	ID string `json:"id"`
}

// EncodeMessageCursor 把消息坐标编码为 profile_extract 水位字符串；空坐标编码为空串。
func EncodeMessageCursor(t time.Time, id string) string {
	if t.IsZero() || id == "" {
		return ""
	}
	b, err := json.Marshal(messageCursorJSON{T: t.Format(time.RFC3339Nano), ID: id})
	if err != nil {
		// 只含 string 字段，Marshal 不会失败；仍显式处理避免静默吞错。
		logging.L().Error("[message_repo] encode message cursor", zap.Error(err))
		return ""
	}
	return string(b)
}

// DecodeMessageCursor 解析 profile_extract 水位；空串返回零坐标。损坏/时间非法返回 error（不静默从头重抽）。
func DecodeMessageCursor(cursor string) (MessageCoord, error) {
	if strings.TrimSpace(cursor) == "" {
		return MessageCoord{}, nil
	}
	var raw messageCursorJSON
	if err := json.Unmarshal([]byte(cursor), &raw); err != nil {
		return MessageCoord{}, fmt.Errorf("decode message cursor: %w", err)
	}
	if raw.T == "" || raw.ID == "" {
		return MessageCoord{}, fmt.Errorf("decode message cursor: missing t/id")
	}
	t, err := time.Parse(time.RFC3339Nano, raw.T)
	if err != nil {
		return MessageCoord{}, fmt.Errorf("decode message cursor time: %w", err)
	}
	return MessageCoord{Time: t, ID: raw.ID}, nil
}

// ListUserMessagesAfterCoord 取会话内坐标严格大于 (t, id) 的原始 user 消息（role=user,status=1,is_internal=0,is_sub_agent=0），
// 按 (created_at, id) 升序全量返回。坐标为零值时即从第一条 user 消息开始。
func (r *MessageRepo) ListUserMessagesAfterCoord(ctx context.Context, convID string, t time.Time, id string) ([]model.Message, error) {
	var list []model.Message
	q := r.db.WithContext(ctx).
		Select("id, conversation_id, user_id, role, content, original_content, created_at, status, is_internal, is_sub_agent").
		Where("conversation_id = ? AND role = 'user' AND status = ? AND is_internal = 0 AND is_sub_agent = 0", convID, model.MsgStatusNormal)
	if !t.IsZero() || id != "" {
		q = q.Where("(created_at > ? OR (created_at = ? AND id > ?))", t, t, id)
	}
	if err := q.Order("created_at ASC, id ASC").Find(&list).Error; err != nil {
		return nil, fmt.Errorf("list user messages after coord: %w", err)
	}
	return list, nil
}

// LatestUserMessageCoords 批量取各会话最后一条同口径 user 消息坐标（编码后的游标字符串）；
// 无 user 消息的会话不出现在 map 中（调用方按空串处理）。按 200 会话分块，单块一条 SQL（窗口函数取每组第一条）。
func (r *MessageRepo) LatestUserMessageCoords(ctx context.Context, convIDs []string) (map[string]string, error) {
	out := make(map[string]string, len(convIDs))
	const chunkSize = 200
	for start := 0; start < len(convIDs); start += chunkSize {
		end := min(start+chunkSize, len(convIDs))
		chunk := convIDs[start:end]
		var rows []struct {
			ConversationID string
			ID             string
			CreatedAt      time.Time
		}
		err := r.db.WithContext(ctx).Raw(`
			SELECT conversation_id, id, created_at FROM (
				SELECT conversation_id, id, created_at,
					ROW_NUMBER() OVER (PARTITION BY conversation_id ORDER BY created_at DESC, id DESC) AS rn
				FROM messages
				WHERE conversation_id IN ? AND role = 'user' AND status = ? AND is_internal = 0 AND is_sub_agent = 0
			) t WHERE rn = 1`, chunk, model.MsgStatusNormal).Scan(&rows).Error
		if err != nil {
			return nil, fmt.Errorf("latest user message coords: %w", err)
		}
		for _, row := range rows {
			out[row.ConversationID] = EncodeMessageCursor(row.CreatedAt, row.ID)
		}
	}
	return out, nil
}

// PreviousUserMessageCoordsBefore 批量取各会话「起点坐标之前」的最后一条同口径 user 消息坐标（编码游标；
// 不存在则为空串）。starts 为会话 ID → 起点坐标；同毫秒按 (created_at, id) 严格小于。
func (r *MessageRepo) PreviousUserMessageCoordsBefore(ctx context.Context, starts map[string]MessageCoord) (map[string]string, error) {
	return r.previousUserMessageCoordsBefore(r.db.WithContext(ctx), starts)
}

// PreviousUserMessageCoordsBeforeTx 事务内版本（启动迁移 Phase A 用）。
func (r *MessageRepo) PreviousUserMessageCoordsBeforeTx(tx *gorm.DB, starts map[string]MessageCoord) (map[string]string, error) {
	return r.previousUserMessageCoordsBefore(tx, starts)
}

func (r *MessageRepo) previousUserMessageCoordsBefore(q *gorm.DB, starts map[string]MessageCoord) (map[string]string, error) {
	out := make(map[string]string, len(starts))
	if len(starts) == 0 {
		return out, nil
	}
	type kv struct {
		convID string
		coord  MessageCoord
	}
	items := make([]kv, 0, len(starts))
	for convID, c := range starts {
		if convID == "" {
			continue
		}
		items = append(items, kv{convID: convID, coord: c})
		out[convID] = ""
	}
	const chunkSize = 100
	for start := 0; start < len(items); start += chunkSize {
		end := min(start+chunkSize, len(items))
		chunk := items[start:end]
		convIDs := make([]string, 0, len(chunk))
		var args []any
		var conds []string
		for _, it := range chunk {
			convIDs = append(convIDs, it.convID)
			conds = append(conds, "(conversation_id = ? AND created_at <= ? AND (created_at < ? OR id < ?))")
			args = append(args, it.convID, it.coord.Time, it.coord.Time, it.coord.ID)
		}
		var rows []struct {
			ConversationID string
			ID             string
			CreatedAt      time.Time
		}
		query := fmt.Sprintf(`
			SELECT conversation_id, id, created_at FROM (
				SELECT conversation_id, id, created_at,
					ROW_NUMBER() OVER (PARTITION BY conversation_id ORDER BY created_at DESC, id DESC) AS rn
				FROM messages
				WHERE conversation_id IN ? AND role = 'user' AND status = ? AND is_internal = 0 AND is_sub_agent = 0
					AND (%s)
			) t WHERE rn = 1`, strings.Join(conds, " OR "))
		allArgs := append([]any{convIDs, model.MsgStatusNormal}, args...)
		if err := q.Raw(query, allArgs...).Scan(&rows).Error; err != nil {
			return nil, fmt.Errorf("previous user message coords before: %w", err)
		}
		for _, row := range rows {
			out[row.ConversationID] = EncodeMessageCursor(row.CreatedAt, row.ID)
		}
	}
	return out, nil
}

// GetByIDsAnyStatusTx 事务内批量按 ID 查消息（不带 status 过滤）。
func (r *MessageRepo) GetByIDsAnyStatusTx(tx *gorm.DB, ids []string) (map[string]*model.Message, error) {
	out := make(map[string]*model.Message, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	var list []model.Message
	if err := tx.Select(compactionMessageCols).Where("id IN ?", ids).Find(&list).Error; err != nil {
		return nil, fmt.Errorf("get messages by ids any status (tx): %w", err)
	}
	for i := range list {
		m := list[i]
		out[m.ID] = &m
	}
	return out, nil
}
