package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"

	"go.uber.org/zap"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// Fork/Rewind 服务层 sentinel 错误：controller 按固定状态码与文案映射。
var (
	ErrHasForkChildren         = errors.New("conversation has fork children")
	ErrCompactionBoundaryStale = errors.New("compaction boundary stale")
	ErrConversationNotFound    = errors.New("conversation not found")
	ErrConversationForbidden   = errors.New("conversation forbidden")
	ErrConversationArchived    = errors.New("conversation archived")
	ErrConversationNotTopLevel = errors.New("conversation is not top-level")
	ErrForkEphemeralForbidden  = errors.New("ephemeral conversation cannot fork")
	ErrConversationRunning     = errors.New("conversation chat is running")
	ErrMessageNotFound         = errors.New("message not found")
	ErrMessageBoundary         = errors.New("message is not a safe visible boundary")
	ErrTitleTooLong            = errors.New("title too long")
)

// 共享注入检测标记（plan 模式提示写入 user XMLContext；fork 裁剪 legacy XML 时需保留）。
const (
	PlanNoticeMarker     = "当前处于计划模式（只读讨论状态）"
	PlanExitNoticeMarker = "用户已退出计划模式（只读讨论结束）"
)

// forkLegacyReplayKey — fork 复制 legacy user 消息裁掉 XML 后写入 extra 的显式标记；
// BuildMessagesForFlash 见空 XML + 该标记为 true 时按 SimpleUserContent 重放。
const forkLegacyReplayKey = "fork_legacy_replay"

// MessageVectorIndexer — service 侧最小向量热加载接口（由 app 装配层用 agent.VectorStore 实现）。
type MessageVectorIndexer interface {
	UpsertMessage(msgID, userID, convID string, vec []float64) error
}

// ForkInput — Fork 输入（调用方已完成鉴权与请求格式校验）。
type ForkInput struct {
	UserID         string
	ConversationID string
	MessageID      string
	Title          string
}

// RewindInput — Rewind 输入。
type RewindInput struct {
	UserID         string
	ConversationID string
	MessageID      string
}

// SetMessageVectorIndexer 注入 fork 后内存向量热加载实现（装配期调用）。
func (r *ConversationRepo) SetMessageVectorIndexer(idx MessageVectorIndexer) {
	r.vectorIndexer = idx
}

// IsSafeMessageBoundary — 安全可见边界判定（与 compaction safeBoundaryIndex 同一规则）：
// user 消息，或 tool_calls_json 为空/空数组的 assistant；非法 JSON 记日志并按安全放行。
func IsSafeMessageBoundary(m *model.Message) bool {
	if m == nil {
		return false
	}
	switch m.Role {
	case "user":
		return true
	case "assistant":
		if m.ToolCallsJSON == nil || strings.TrimSpace(*m.ToolCallsJSON) == "" {
			return true
		}
		var tcs []json.RawMessage
		if err := json.Unmarshal([]byte(*m.ToolCallsJSON), &tcs); err != nil {
			logging.L().Error(fmt.Sprintf("[fork_rewind] tool_calls_json parse failed (msg=%s), treat assistant as safe boundary", m.ID), zap.Error(err))
			return true
		}
		return len(tcs) == 0
	default:
		return false
	}
}

// GetForkLegacyReplay 读取 fork 复制的 legacy 消息重放标记；解析失败记日志并返回 false（保持原行为）。
func GetForkLegacyReplay(m *model.Message) bool {
	if m == nil || m.Extra == nil || strings.TrimSpace(*m.Extra) == "" {
		return false
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(*m.Extra), &fields); err != nil {
		logging.L().Error(fmt.Sprintf("[fork_rewind] parse message extra failed (msg=%s)", m.ID), zap.Error(err))
		return false
	}
	raw, ok := fields[forkLegacyReplayKey]
	if !ok {
		return false
	}
	var v bool
	if err := json.Unmarshal(raw, &v); err != nil {
		logging.L().Error(fmt.Sprintf("[fork_rewind] parse %s flag failed (msg=%s)", forkLegacyReplayKey, m.ID), zap.Error(err))
		return false
	}
	return v
}

func cloneStringPtr(p *string) *string {
	if p == nil {
		return nil
	}
	v := *p
	return &v
}

func stringPtr(s string) *string {
	return &s
}

// messageCoordBefore 判断 (t1,id1) 是否严格早于 (t2,id2)（全序 created_at ASC, id ASC）。
func messageCoordBefore(t1 time.Time, id1 string, t2 time.Time, id2 string) bool {
	if !t1.Equal(t2) {
		return t1.Before(t2)
	}
	return id1 < id2
}

// messageCoordAfter 判断 (t1,id1) 是否严格晚于 (t2,id2)（全序 created_at ASC, id ASC）。
func messageCoordAfter(t1 time.Time, id1 string, t2 time.Time, id2 string) bool {
	if !t1.Equal(t2) {
		return t1.After(t2)
	}
	return id1 > id2
}

func conversationExtraEphemeral(extraJSON string) (bool, error) {
	if strings.TrimSpace(extraJSON) == "" || strings.TrimSpace(extraJSON) == "{}" {
		return false, nil
	}
	var extra model.ConversationExtra
	if err := json.Unmarshal([]byte(extraJSON), &extra); err != nil {
		return false, fmt.Errorf("parse conversation extra: %w", err)
	}
	return extra.Ephemeral, nil
}

// forkWhitelistedExtra 只复制会话级白名单字段（used_tool_ids / event_focus），不复制 ephemeral/worker 状态。
func forkWhitelistedExtra(src string) (string, error) {
	if strings.TrimSpace(src) == "" {
		return "{}", nil
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(src), &fields); err != nil {
		return "", fmt.Errorf("parse conversation extra: %w", err)
	}
	out := make(map[string]json.RawMessage)
	for _, k := range []string{"used_tool_ids", "event_focus"} {
		if raw, ok := fields[k]; ok && string(raw) != "null" {
			out[k] = raw
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "", fmt.Errorf("marshal fork conversation extra: %w", err)
	}
	return string(b), nil
}

// buildForkMessageCopy 构造复制行：裁 request_json/response_json，xml_context/extra 按三态矩阵处理。
func buildForkMessageCopy(src *model.Message, newID, newConvID string) *model.Message {
	cp := &model.Message{
		ID:               newID,
		ConversationID:   newConvID,
		UserID:           src.UserID,
		Role:             src.Role,
		Content:          src.Content,
		OriginalContent:  cloneStringPtr(src.OriginalContent),
		ReasoningContent: cloneStringPtr(src.ReasoningContent),
		EncryptedContent: cloneStringPtr(src.EncryptedContent),
		ToolCallsJSON:    cloneStringPtr(src.ToolCallsJSON),
		ToolCallID:       cloneStringPtr(src.ToolCallID),
		ArtifactsJSON:    cloneStringPtr(src.ArtifactsJSON),
		ImageCardsJSON:   cloneStringPtr(src.ImageCardsJSON),
		MemoryIDs:        cloneStringPtr(src.MemoryIDs),
		ImageIDs:         cloneStringPtr(src.ImageIDs),
		IsInternal:       src.IsInternal,
		IsSubAgent:       src.IsSubAgent,
		Extra:            cloneStringPtr(src.Extra),
		Status:           model.MsgStatusNormal,
		CreatedAt:        src.CreatedAt,
	}
	if src.Role != "user" {
		return cp
	}
	extraFields, extraState := parseForkMessageExtra(src.Extra)
	if extraState == forkExtraInvalid {
		// 非空非法 JSON：保守保留原 XML 且不写 marker。
		cp.XMLContext = cloneStringPtr(src.XMLContext)
		return cp
	}
	env := 0
	if raw, ok := extraFields["envelope_v"]; ok {
		if err := json.Unmarshal(raw, &env); err != nil {
			env = 0
		}
	}
	if env >= 1 {
		cp.XMLContext = cloneStringPtr(src.XMLContext)
		return cp
	}
	hasXML := src.XMLContext != nil && *src.XMLContext != ""
	if !hasXML {
		cp.XMLContext = cloneStringPtr(src.XMLContext)
		return cp
	}
	if strings.Contains(*src.XMLContext, PlanNoticeMarker) {
		cp.XMLContext = cloneStringPtr(src.XMLContext)
		return cp
	}
	// legacy 非计划提示 XML：清空并写显式重放标记（保留其余 extra 字段）。
	cp.XMLContext = nil
	extraFields[forkLegacyReplayKey] = json.RawMessage("true")
	b, err := json.Marshal(extraFields)
	if err != nil {
		// map[string]json.RawMessage 中原值来自合法 JSON，marshal 不会失败；仍显式处理。
		logging.L().Error(fmt.Sprintf("[fork_rewind] marshal fork legacy extra failed (msg=%s)", src.ID), zap.Error(err))
		cp.Extra = nil
		return cp
	}
	s := string(b)
	cp.Extra = &s
	return cp
}

type forkExtraState int

const (
	forkExtraEmpty forkExtraState = iota
	forkExtraValid
	forkExtraInvalid
)

func parseForkMessageExtra(extra *string) (map[string]json.RawMessage, forkExtraState) {
	if extra == nil || strings.TrimSpace(*extra) == "" {
		return map[string]json.RawMessage{}, forkExtraEmpty
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(*extra), &fields); err != nil {
		return nil, forkExtraInvalid
	}
	if fields == nil { // JSON null：按空对象处理
		return map[string]json.RawMessage{}, forkExtraEmpty
	}
	return fields, forkExtraValid
}

// ForkConversation — 方案 A：复制边界内完整可见历史到新会话（裁调试列；不共享消息行）。
func (r *ConversationRepo) ForkConversation(ctx context.Context, in ForkInput) (*model.Conversation, error) {
	if in.ConversationID == "" || in.UserID == "" {
		return nil, ErrConversationNotFound
	}
	if strings.TrimSpace(in.MessageID) == "" {
		return nil, ErrMessageBoundary
	}
	trimmedTitle := strings.TrimSpace(in.Title)
	if utf8.RuneCountInString(trimmedTitle) > 200 {
		return nil, ErrTitleTooLong
	}

	unlock := r.runtime.Lock(in.ConversationID)
	defer unlock()
	if r.runtime.IsRunning(in.ConversationID) {
		return nil, ErrConversationRunning
	}

	var result *model.Conversation
	var hotVectors []hotMessageVector
	err := retryOnSQLiteBusy(ctx, func() error {
		result = nil
		hotVectors = nil
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var src model.Conversation
			if err := lockRows(tx).Where("id = ?", in.ConversationID).First(&src).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrConversationNotFound
				}
				return fmt.Errorf("lock source conversation: %w", err)
			}
			if src.UserID != in.UserID {
				return ErrConversationForbidden
			}
			if src.IsDeleted {
				return ErrConversationArchived
			}
			if src.ParentID != nil {
				return ErrConversationNotTopLevel
			}
			ephemeral, err := conversationExtraEphemeral(src.Extra)
			if err != nil {
				return err
			}
			if ephemeral {
				return ErrForkEphemeralForbidden
			}

			var target model.Message
			if err := tx.Where("id = ?", in.MessageID).First(&target).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrMessageNotFound
				}
				return fmt.Errorf("load fork boundary message: %w", err)
			}
			if target.ConversationID != src.ID {
				return ErrMessageNotFound
			}
			if target.Status != model.MsgStatusNormal || target.IsInternal || !IsSafeMessageBoundary(&target) {
				return ErrMessageBoundary
			}

			var srcMsgs []model.Message
			// user 边界严格早于目标（不复制目标本身）；assistant 边界保持 inclusive（仅 API 兼容）。
			coordQuery := "conversation_id = ? AND status = ? AND (created_at < ? OR (created_at = ? AND id <= ?))"
			if target.Role == "user" {
				coordQuery = "conversation_id = ? AND status = ? AND (created_at < ? OR (created_at = ? AND id < ?))"
			}
			if err := tx.Where(coordQuery, src.ID, model.MsgStatusNormal, target.CreatedAt, target.CreatedAt, target.ID).
				Order("created_at ASC, id ASC").
				Find(&srcMsgs).Error; err != nil {
				return fmt.Errorf("load source messages for fork: %w", err)
			}

			newTitle := src.Title
			if trimmedTitle != "" {
				newTitle = trimmedTitle
			}
			convExtra, err := forkWhitelistedExtra(src.Extra)
			if err != nil {
				return err
			}
			newConv := &model.Conversation{
				ID:               uuid.New().String(),
				UserID:           src.UserID,
				Title:            newTitle,
				Mode:             model.NormalizeConvMode(src.Mode),
				Extra:            convExtra,
				AgentID:          cloneStringPtr(src.AgentID),
				ForkedFromConvID: stringPtr(src.ID),
				ForkedFromMsgID:  stringPtr(target.ID),
			}
			if eph, eerr := ephemeralFromExtraJSON(convExtra); eerr != nil {
				return fmt.Errorf("derive fork is_ephemeral: %w", eerr)
			} else {
				newConv.IsEphemeral = eph
			}
			if err := tx.Create(newConv).Error; err != nil {
				return fmt.Errorf("create fork conversation: %w", err)
			}

			oldToNew := make(map[string]string, len(srcMsgs))
			copies := make([]model.Message, 0, len(srcMsgs))
			var profileCursor string
			for i := range srcMsgs {
				old := &srcMsgs[i]
				nid := idgen.NewMessageID()
				oldToNew[old.ID] = nid
				cp := buildForkMessageCopy(old, nid, newConv.ID)
				copies = append(copies, *cp)
				if old.Role == "user" && old.Status == model.MsgStatusNormal && !old.IsInternal && !old.IsSubAgent {
					profileCursor = EncodeMessageCursor(cp.CreatedAt, cp.ID)
				}
			}
			if len(copies) > 0 {
				if err := tx.CreateInBatches(copies, 200).Error; err != nil {
					return fmt.Errorf("copy fork messages: %w", err)
				}
			}

			if err := tx.Create(&model.PostProcessState{
				Consumer:  "profile_extract",
				ScopeType: "conversation",
				ScopeID:   newConv.ID,
				Cursor:    profileCursor,
				Revision:  0,
				UpdatedAt: time.Now(),
			}).Error; err != nil {
				return fmt.Errorf("init fork profile_extract state: %w", err)
			}

			if err := copyLatestCompactionTx(tx, src.ID, newConv.ID, target.CreatedAt, target.ID, oldToNew); err != nil {
				return err
			}

			hotVectors, err = copyForkEmbeddingsTx(tx, oldToNew, newConv.ID)
			if err != nil {
				return err
			}
			result = newConv
			return nil
		})
	})
	if err != nil {
		return nil, err
	}
	if r.vectorIndexer == nil {
		if len(hotVectors) > 0 {
			logging.S().Warnf("[fork] message vector indexer not configured, skip hot upsert conv=%s count=%d", result.ID, len(hotVectors))
		}
		return result, nil
	}
	for _, hv := range hotVectors {
		if err := r.vectorIndexer.UpsertMessage(hv.msgID, hv.userID, hv.convID, hv.vec); err != nil {
			logging.L().Error(fmt.Sprintf("[fork] hot upsert message vector failed (msg=%s conv=%s)", hv.msgID, hv.convID), zap.Error(err))
		}
	}
	return result, nil
}

// copyLatestCompactionTx 复制最新合法 compaction（重映射 through/keep_from 到新消息 ID）；
// 边界早于 checkpoint 或 through/keep_from 未被复制（如历史 status=2）则跳过。
func copyLatestCompactionTx(tx *gorm.DB, srcConvID, newConvID string, targetTime time.Time, targetID string, mapping map[string]string) error {
	var comps []model.ConversationCompaction
	if err := tx.Where("conversation_id = ?", srcConvID).
		Order("created_at DESC, id DESC").Limit(5).Find(&comps).Error; err != nil {
		return fmt.Errorf("list source compactions: %w", err)
	}
	if len(comps) == 0 {
		return nil
	}
	throughIDs := make([]string, 0, len(comps))
	for i := range comps {
		throughIDs = append(throughIDs, comps[i].ThroughMsgID)
	}
	throughByID, err := messageRowsByIDsAnyStatusTx(tx, srcConvID, throughIDs)
	if err != nil {
		return fmt.Errorf("load source compaction through messages: %w", err)
	}
	var chosen *model.ConversationCompaction
	var throughRow *model.Message
	for i := range comps {
		row := throughByID[comps[i].ThroughMsgID]
		if row == nil {
			logging.S().Warnf("[fork] compaction %s through message %s missing, skip", comps[i].ID, comps[i].ThroughMsgID)
			continue
		}
		chosen = &comps[i]
		throughRow = row
		break
	}
	if chosen == nil {
		return nil
	}
	if messageCoordAfter(throughRow.CreatedAt, throughRow.ID, targetTime, targetID) {
		return nil
	}
	newThrough, ok := mapping[chosen.ThroughMsgID]
	if !ok {
		logging.S().Warnf("[fork] compaction %s through %s not copied (hidden/deleted), skip copy", chosen.ID, chosen.ThroughMsgID)
		return nil
	}
	var newKeep *string
	if chosen.KeepFromMsgID != nil && *chosen.KeepFromMsgID != "" {
		nk, ok := mapping[*chosen.KeepFromMsgID]
		if !ok {
			logging.S().Warnf("[fork] compaction %s keep_from %s not copied, skip copy", chosen.ID, *chosen.KeepFromMsgID)
			return nil
		}
		newKeep = &nk
	}
	row := &model.ConversationCompaction{
		ID:             uuid.New().String(),
		ConversationID: newConvID,
		Summary:        chosen.Summary,
		ResourceExtra:  cloneStringPtr(chosen.ResourceExtra),
		KeepFromMsgID:  newKeep,
		ThroughMsgID:   newThrough,
		TriggerMode:    chosen.TriggerMode,
		TokensBefore:   chosen.TokensBefore,
		TokensAfter:    chosen.TokensAfter,
		Model:          chosen.Model,
		CreatedAt:      chosen.CreatedAt,
	}
	if err := tx.Create(row).Error; err != nil {
		return fmt.Errorf("copy fork compaction: %w", err)
	}
	return nil
}

type hotMessageVector struct {
	msgID  string
	userID string
	convID string
	vec    []float64
}

// copyForkEmbeddingsTx 复制事务快照内已存在的 message embedding 行（保留源 created_at）。
func copyForkEmbeddingsTx(tx *gorm.DB, oldToNew map[string]string, newConvID string) ([]hotMessageVector, error) {
	if len(oldToNew) == 0 {
		return nil, nil
	}
	oldIDs := make([]string, 0, len(oldToNew))
	for id := range oldToNew {
		oldIDs = append(oldIDs, id)
	}
	sort.Strings(oldIDs)

	const chunkSize = 200
	var rows []model.Embedding
	for start := 0; start < len(oldIDs); start += chunkSize {
		end := min(start+chunkSize, len(oldIDs))
		var chunkRows []model.Embedding
		if err := tx.Where("entity_type = ? AND entity_id IN ?", model.EntityTypeMessage, oldIDs[start:end]).
			Find(&chunkRows).Error; err != nil {
			return nil, fmt.Errorf("load source message embeddings: %w", err)
		}
		rows = append(rows, chunkRows...)
	}
	if len(rows) == 0 {
		return nil, nil
	}
	newRows := make([]model.Embedding, 0, len(rows))
	hot := make([]hotMessageVector, 0, len(rows))
	for i := range rows {
		e := rows[i]
		newMsgID, ok := oldToNew[e.EntityID]
		if !ok {
			continue
		}
		newRows = append(newRows, model.Embedding{
			ID:         newMsgID,
			EntityType: model.EntityTypeMessage,
			EntityID:   newMsgID,
			UserID:     e.UserID,
			Model:      e.Model,
			Embedding:  cloneStringPtr(e.Embedding),
			CreatedAt:  e.CreatedAt,
		})
		if e.Embedding == nil || *e.Embedding == "" {
			continue
		}
		vec, err := llm.StringToEmbedding(*e.Embedding)
		if err != nil || len(vec) == 0 {
			logging.L().Error(fmt.Sprintf("[fork] parse source message embedding failed (entity=%s)", e.EntityID), zap.Error(err))
			continue
		}
		hot = append(hot, hotMessageVector{msgID: newMsgID, userID: e.UserID, convID: newConvID, vec: vec})
	}
	if len(newRows) > 0 {
		if err := tx.CreateInBatches(newRows, 200).Error; err != nil {
			return nil, fmt.Errorf("copy fork message embeddings: %w", err)
		}
	}
	return hot, nil
}

func messageRowsByIDsAnyStatusTx(tx *gorm.DB, convID string, ids []string) (map[string]*model.Message, error) {
	out := make(map[string]*model.Message, len(ids))
	if len(ids) == 0 {
		return out, nil
	}
	const chunkSize = 200
	for start := 0; start < len(ids); start += chunkSize {
		end := min(start+chunkSize, len(ids))
		var list []model.Message
		if err := tx.Select("id, conversation_id, created_at, status").
			Where("conversation_id = ? AND id IN ?", convID, ids[start:end]).Find(&list).Error; err != nil {
			return nil, fmt.Errorf("load messages by ids: %w", err)
		}
		for i := range list {
			m := list[i]
			out[m.ID] = &m
		}
	}
	return out, nil
}

// RewindConversation — 截断顶层会话到目标消息：目标为 user 时隐藏目标本身及之后（exclusive），
// 目标为 assistant（仅 API 兼容）时保留目标、隐藏其后（inclusive）；删越界 compaction/计划，
// 回退并确保 profile_extract 游标且递增 revision；不删费用/产物/提醒/分享/摘要/worker 子会话。
func (r *ConversationRepo) RewindConversation(ctx context.Context, in RewindInput) error {
	if in.ConversationID == "" || in.UserID == "" {
		return ErrConversationNotFound
	}
	if strings.TrimSpace(in.MessageID) == "" {
		return ErrMessageBoundary
	}
	unlock := r.runtime.Lock(in.ConversationID)
	defer unlock()
	if r.runtime.IsRunning(in.ConversationID) {
		return ErrConversationRunning
	}
	return retryOnSQLiteBusy(ctx, func() error {
		return r.db.WithContext(ctx).Transaction(func(tx *gorm.DB) error {
			var conv model.Conversation
			if err := lockRows(tx).Where("id = ?", in.ConversationID).First(&conv).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrConversationNotFound
				}
				return fmt.Errorf("lock conversation for rewind: %w", err)
			}
			if conv.UserID != in.UserID {
				return ErrConversationForbidden
			}
			if conv.IsDeleted {
				return ErrConversationArchived
			}
			if conv.ParentID != nil {
				return ErrConversationNotTopLevel
			}

			var target model.Message
			if err := tx.Where("id = ?", in.MessageID).First(&target).Error; err != nil {
				if errors.Is(err, gorm.ErrRecordNotFound) {
					return ErrMessageNotFound
				}
				return fmt.Errorf("load rewind target message: %w", err)
			}
			if target.ConversationID != conv.ID {
				return ErrMessageNotFound
			}
			if target.Status != model.MsgStatusNormal || target.IsInternal || !IsSafeMessageBoundary(&target) {
				return ErrMessageBoundary
			}

			// user 目标：隐藏目标本身及全序在其之后的行（同毫秒 id >= 目标）；
			// assistant 目标（仅 API 兼容）：保留目标，只隐藏严格晚于目标的行。
			softDeleteWhere := "(created_at > ? OR (created_at = ? AND id > ?))"
			if target.Role == "user" {
				softDeleteWhere = "(created_at > ? OR (created_at = ? AND id >= ?))"
			}
			if err := tx.Model(&model.Message{}).
				Where("conversation_id = ? AND status = ?", conv.ID, model.MsgStatusNormal).
				Where(softDeleteWhere, target.CreatedAt, target.CreatedAt, target.ID).
				Update("status", model.MsgStatusDeleted).Error; err != nil {
				return fmt.Errorf("rewind soft delete tail: %w", err)
			}

			// 删越界 compaction；through 物理不存在的损坏行一并清理。
			// user 目标隐藏目标自身，through >= 目标即越界；assistant 目标保留 through == 目标。
			var comps []model.ConversationCompaction
			if err := tx.Where("conversation_id = ?", conv.ID).Find(&comps).Error; err != nil {
				return fmt.Errorf("load compactions for rewind: %w", err)
			}
			if len(comps) > 0 {
				throughIDs := make([]string, 0, len(comps))
				for i := range comps {
					throughIDs = append(throughIDs, comps[i].ThroughMsgID)
				}
				throughByID, err := messageRowsByIDsAnyStatusTx(tx, conv.ID, throughIDs)
				if err != nil {
					return fmt.Errorf("load compaction through messages for rewind: %w", err)
				}
				var delIDs []string
				for i := range comps {
					row := throughByID[comps[i].ThroughMsgID]
					stale := row == nil
					if !stale {
						if target.Role == "user" {
							stale = !messageCoordBefore(row.CreatedAt, row.ID, target.CreatedAt, target.ID)
						} else {
							stale = messageCoordAfter(row.CreatedAt, row.ID, target.CreatedAt, target.ID)
						}
					}
					if stale {
						delIDs = append(delIDs, comps[i].ID)
					}
				}
				if len(delIDs) > 0 {
					if err := tx.Where("id IN ?", delIDs).Delete(&model.ConversationCompaction{}).Error; err != nil {
						return fmt.Errorf("delete out-of-bound compactions: %w", err)
					}
				}
			}

			if err := tx.Where("conversation_id = ?", conv.ID).Delete(&model.ConversationPlan{}).Error; err != nil {
				return fmt.Errorf("clear conversation plans: %w", err)
			}

			// user 目标本身已隐藏，游标只能指向严格早于目标的可见 user 消息；assistant 目标保持含端点。
			coord, err := lastUserMessageCoordTx(tx, conv.ID, target.CreatedAt, target.ID, target.Role != "user")
			if err != nil {
				return err
			}
			targetCursor := EncodeMessageCursor(coord.Time, coord.ID)
			if err := saveRewindProfileStateTxBoundary(tx, conv.ID, targetCursor, target.CreatedAt, target.ID, time.Now(), target.Role == "user"); err != nil {
				return err
			}
			return nil
		})
	})
}

func lastUserMessageCoordTx(tx *gorm.DB, convID string, at time.Time, id string, inclusive bool) (MessageCoord, error) {
	var rows []struct {
		ID        string
		CreatedAt time.Time
	}
	q := tx.Table("messages").
		Select("id, created_at").
		Where("conversation_id = ? AND role = 'user' AND status = ? AND is_internal = 0 AND is_sub_agent = 0",
			convID, model.MsgStatusNormal)
	if inclusive {
		q = q.Where("(created_at < ? OR (created_at = ? AND id <= ?))", at, at, id)
	} else {
		q = q.Where("(created_at < ? OR (created_at = ? AND id < ?))", at, at, id)
	}
	if err := q.Order("created_at DESC, id DESC").
		Limit(1).
		Scan(&rows).Error; err != nil {
		return MessageCoord{}, fmt.Errorf("last user message coord before target: %w", err)
	}
	if len(rows) == 0 {
		return MessageCoord{}, nil
	}
	return MessageCoord{Time: rows[0].CreatedAt, ID: rows[0].ID}, nil
}
