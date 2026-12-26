package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/app"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

const (
	assistantTruncateChars = 100
	messageSearchThreshold = 0.55
	defaultQueryLimit      = 20
	maxQueryLimit          = 50
)

// ToolMessageOutput — 结构化 JSON 中的单条消息
type ToolMessageOutput struct {
	ID              string              `json:"id"`
	Role            string              `json:"role"`
	Content         string              `json:"content"`
	CreatedAt       string              `json:"created_at"`
	ConversationID  string              `json:"conversation_id"`
	Truncated       bool                `json:"truncated"`
	RelevanceScore  *float64            `json:"relevance_score,omitempty"`
	MatchedKeywords []string            `json:"matched_keywords,omitempty"`
	RoundMessages   []ToolMessageOutput `json:"round_messages,omitempty"`
}

// MessageSearchTool — LLM 可主动调用的历史消息检索工具
type MessageSearchTool struct {
	msgRepo     *service.MessageRepo
	convRepo    *service.ConversationRepo
	embedder    app.Embedder
	vectorStore app.VectorStore
}

func NewMessageSearchTool(msgRepo *service.MessageRepo, convRepo *service.ConversationRepo, embedder app.Embedder, vectorStore app.VectorStore) *MessageSearchTool {
	return &MessageSearchTool{msgRepo: msgRepo, convRepo: convRepo, embedder: embedder, vectorStore: vectorStore}
}

func (t *MessageSearchTool) Name() string { return "message_search" }

func (t *MessageSearchTool) Description() string {
	return "在用户历史消息中按时间/ID 精确查询（语义与关键词检索统一走 unified_search）。" +
		"支持时间范围搜索、按消息ID范围搜索、按ID获取完整内容、统计数量。" +
		"重要提示：做时间范围搜索前先调用 count_messages 评估量级；" +
		"assistant 消息在时间搜索中会被截断，需要完整内容请用 get_by_ids"
}

func (t *MessageSearchTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "历史消息。按时间/ID 精确查。语义/关键词检索走 unified_search。",
		Funcs:     []string{"search_by_time", "search_by_range"},
		Others:    "按ID查、统计数量 等",
		Groups:    []string{WorkerGroupRetrieval},
	}, true
}

func (t *MessageSearchTool) Functions() []FuncSchema {
	return []FuncSchema{
		{
			Name:        "search_by_time",
			Display:     "时间范围搜索",
			Description: "按时间范围搜索用户历史消息。支持绝对日期时间或相对偏移（last_n_days/last_n_hours）。assistant 消息截断至100字+省略提示，需要完整内容请调 get_by_ids。先调 count_messages 评估量级再决定是否搜索。大量结果时用 cursor 翻页。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"start_time":      map[string]interface{}{"type": "string", "description": "起始时间，支持格式: 2026-06-15T14:30:00+08:00 / 2026-06-15 14:30:00 / 2026-06-15 / 2026/06/15"},
					"end_time":        map[string]interface{}{"type": "string", "description": "结束时间，格式同上"},
					"last_n_days":     map[string]interface{}{"type": "integer", "description": "最近 N 天，与 start_time 互斥"},
					"last_n_hours":    map[string]interface{}{"type": "integer", "description": "最近 N 小时，与 start_time 互斥"},
					"conversation_id": map[string]interface{}{"type": "string", "description": "限定会话 ID，不传则跨所有会话搜索"},
					"role":            map[string]interface{}{"type": "string", "description": "消息角色过滤，默认 user，可传 assistant 或 user,assistant"},
					"order":           map[string]interface{}{"type": "string", "description": "排序：asc（最早在前）或 desc（最新在前），默认 desc"},
					"limit":           map[string]interface{}{"type": "integer", "description": "返回条数，默认20，最大50"},
					"cursor":          map[string]interface{}{"type": "string", "description": "分页游标（上一页返回的 next_cursor），首页不传。格式如 2026-06-15T14:30:00+08:00"},
				},
				"required": []string{},
			},
		},
		{
			Name:        "count_messages",
			Display:     "统计消息数量",
			Description: "统计符合条件的消息总数。支持 keyword+time+role+conversation_id 全维度组合过滤。在调用 search_by_time 之前，先调用此函数评估数据量，帮助决定是否有必要搜索以及是否需要缩小范围。注意：keyword 统计没有时间窗时会扫全历史，可能较慢，尽量同时传时间范围。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"query":           map[string]interface{}{"type": "string", "description": "关键词（空格/逗号分隔，OR 关系）"},
					"start_time":      map[string]interface{}{"type": "string", "description": "起始时间，格式同上"},
					"end_time":        map[string]interface{}{"type": "string", "description": "结束时间，格式同上"},
					"last_n_days":     map[string]interface{}{"type": "integer", "description": "最近 N 天"},
					"last_n_hours":    map[string]interface{}{"type": "integer", "description": "最近 N 小时"},
					"conversation_id": map[string]interface{}{"type": "string", "description": "限定会话 ID"},
					"role":            map[string]interface{}{"type": "string", "description": "消息角色过滤，默认 user"},
				},
				"required": []string{},
			},
		},
		{
			Name:        "get_by_ids",
			Display:     "批量获取消息",
			Description: "根据消息 ID 列表获取指定消息ID的完整内容。不受截断限制。查不到的 ID 静默跳过。同一用户的任意会话消息都支持。最多 20 个 ID。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"ids": map[string]interface{}{
						"type":        "array",
						"items":       map[string]interface{}{"type": "string"},
						"description": "消息 ID 列表，最多 20 个",
					},
				},
				"required": []string{"ids"},
			},
		},
		{
			Name:        "search_by_range",
			Display:     "ID 范围搜索",
			Description: "根据两条消息 ID 之间的范围查找用户发言。典型场景：先通过对话摘要了解话题脉络，摘要的 cover_from/cover_to 属性给出了消息 ID 范围，再用此函数查找该范围内的具体细节。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"msg_id_start": map[string]interface{}{"type": "string", "description": "范围起始消息 ID（摘要的 cover_from）"},
					"msg_id_end":   map[string]interface{}{"type": "string", "description": "范围结束消息 ID（摘要的 cover_to）"},
				},
				"required": []string{"msg_id_start", "msg_id_end"},
			},
		},
	}
}

func (t *MessageSearchTool) ReadOnlyFuncs() map[string]bool { return AllReadOnly(t) }

// rejectHiddenConversation 显式指定 conversation_id 时拒绝隐藏 worker 会话，避免探测/读取。
func (t *MessageSearchTool) rejectHiddenConversation(ec *ExecuteContext, convID string) error {
	if convID == "" {
		return nil
	}
	conv, err := t.convRepo.FindByID(ec.Ctx, convID)
	if err != nil {
		return fmt.Errorf("查询会话失败: %w", err)
	}
	if conv != nil && conv.Hidden {
		return fmt.Errorf("会话不存在")
	}
	return nil
}

// Execute — 统一入口
func (t *MessageSearchTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	switch funcName {
	case "search_by_time":
		return t.searchByTime(ec, args)
	case "count_messages":
		return t.countMessages(ec, args)
	case "get_by_ids":
		return t.getByIDs(ec, args)
	case "search_by_range":
		return t.searchByRange(ec, args)
	default:
		return &Result{Success: false, Error: fmt.Sprintf("unknown function: %s", funcName)}
	}
}

// ==================== semantic_search ====================

func (t *MessageSearchTool) searchByTime(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		StartTime      string `json:"start_time"`
		EndTime        string `json:"end_time"`
		LastNDays      int    `json:"last_n_days"`
		LastNHours     int    `json:"last_n_hours"`
		ConversationID string `json:"conversation_id"`
		Role           string `json:"role"`
		Order          string `json:"order"`
		Limit          int    `json:"limit"`
		Cursor         string `json:"cursor"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("参数解析失败: %v", err)}
	}
	if a.Limit <= 0 {
		a.Limit = defaultQueryLimit
	}
	if a.Limit > maxQueryLimit {
		a.Limit = maxQueryLimit
	}
	if a.Role == "" {
		a.Role = "user"
	}
	if a.Order == "" {
		a.Order = "desc"
	}
	if a.Order != "asc" && a.Order != "desc" {
		return &Result{Success: false, Error: "order 只能是 asc 或 desc"}
	}

	after, before, err := parseTimeParams(a.StartTime, a.EndTime, a.LastNDays, a.LastNHours)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	if after == nil && before == nil {
		return &Result{Success: false, Error: "请提供时间范围（start_time/end_time 或 last_n_days/last_n_hours）"}
	}
	if err := t.rejectHiddenConversation(ec, a.ConversationID); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}

	var cursorTime *time.Time
	if a.Cursor != "" {
		parsed, err := parseTimeString(a.Cursor)
		if err != nil {
			return &Result{Success: false, Error: fmt.Sprintf("cursor 解析失败: %v", err)}
		}
		cursorTime = &parsed
	}

	msgs, hasMore, err := t.msgRepo.SearchMessagesByTimeCursor(ec.Ctx, ec.UserID, a.Role, a.ConversationID, after, before, cursorTime, a.Order, a.Limit)
	if err != nil {
		logging.L().Error("[message_search] search_by_time", zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("时间范围搜索失败: %v", err)}
	}

	total, err := t.msgRepo.CountMessages(ec.Ctx, ec.UserID, nil, a.Role, a.ConversationID, after, before)
	if err != nil {
		logging.L().Error("[message_search] count", zap.Error(err))
		total = int64(len(msgs))
	}

	output := make([]ToolMessageOutput, 0, len(msgs))
	for _, m := range msgs {
		mo := t.formatMessage(m, nil)
		if m.Role == "assistant" {
			truncated, was := truncateAssistantContent(m.Content, m.ID)
			mo.Content = truncated
			mo.Truncated = was
		}
		output = append(output, mo)
	}

	var nextCursor string
	if hasMore && len(msgs) > 0 {
		nextCursor = formatMsgTime(msgs[len(msgs)-1].CreatedAt)
	}

	resp := map[string]interface{}{
		"total":    total,
		"has_more": hasMore,
		"messages": output,
	}
	if nextCursor != "" {
		resp["next_cursor"] = nextCursor
	}

	data, _ := json.Marshal(resp)
	return &Result{Success: true, Data: data}
}

// ==================== count_messages ====================

func (t *MessageSearchTool) countMessages(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		Query          string `json:"query"`
		StartTime      string `json:"start_time"`
		EndTime        string `json:"end_time"`
		LastNDays      int    `json:"last_n_days"`
		LastNHours     int    `json:"last_n_hours"`
		ConversationID string `json:"conversation_id"`
		Role           string `json:"role"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("参数解析失败: %v", err)}
	}
	if a.Role == "" {
		a.Role = "user"
	}

	after, before, err := parseTimeParams(a.StartTime, a.EndTime, a.LastNDays, a.LastNHours)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	if err := t.rejectHiddenConversation(ec, a.ConversationID); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}

	var keywords []string
	if a.Query != "" {
		keywords = splitKeywords(a.Query)
	}

	count, err := t.msgRepo.CountMessages(ec.Ctx, ec.UserID, keywords, a.Role, a.ConversationID, after, before)
	if err != nil {
		logging.L().Error("[message_search] count_messages", zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("统计失败: %v", err)}
	}

	data, _ := json.Marshal(map[string]interface{}{"count": count})
	return &Result{Success: true, Data: data}
}

// ==================== get_by_ids ====================

func (t *MessageSearchTool) getByIDs(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		IDs []string `json:"ids"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("参数解析失败: %v", err)}
	}
	if len(a.IDs) == 0 {
		return &Result{Success: false, Error: "ids 不能为空"}
	}
	if len(a.IDs) > 20 {
		return &Result{Success: false, Error: "ids 最多 20 个"}
	}

	msgs, err := t.msgRepo.GetByIDs(ec.Ctx, a.IDs, ec.UserID)
	if err != nil {
		logging.L().Error("[message_search] get_by_ids", zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("获取消息失败: %v", err)}
	}

	output := make([]ToolMessageOutput, 0, len(msgs))
	for _, m := range msgs {
		mo := t.formatMessage(m, nil)
		if m.Role == "user" {
			mo.RoundMessages = t.getRoundMessages(ec.Ctx, m)
		}
		output = append(output, mo)
	}

	data, _ := json.Marshal(map[string]interface{}{"messages": output})
	return &Result{Success: true, Data: data}
}

// ==================== search_by_range ====================

func (t *MessageSearchTool) searchByRange(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		MsgIDStart string `json:"msg_id_start"`
		MsgIDEnd   string `json:"msg_id_end"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("参数解析失败: %v", err)}
	}
	if a.MsgIDStart == "" || a.MsgIDEnd == "" {
		return &Result{Success: false, Error: "msg_id_start 和 msg_id_end 不能为空"}
	}

	startMsg, err := t.msgRepo.GetByIDColsForUser(ec.Ctx, ec.UserID, a.MsgIDStart, "id", "conversation_id", "created_at")
	if err != nil {
		logging.L().Error("[message_search] get start anchor failed", zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("消息 %s 不存在", a.MsgIDStart)}
	}
	if startMsg == nil {
		return &Result{Success: false, Error: fmt.Sprintf("消息 %s 不存在", a.MsgIDStart)}
	}
	endMsg, err := t.msgRepo.GetByIDColsForUser(ec.Ctx, ec.UserID, a.MsgIDEnd, "id", "created_at")
	if err != nil {
		logging.L().Error("[message_search] get end anchor failed", zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("消息 %s 不存在", a.MsgIDEnd)}
	}
	if endMsg == nil {
		return &Result{Success: false, Error: fmt.Sprintf("消息 %s 不存在", a.MsgIDEnd)}
	}
	if err := t.rejectHiddenConversation(ec, startMsg.ConversationID); err != nil {
		return &Result{Success: false, Error: err.Error()}
	}

	after := startMsg.CreatedAt
	before := endMsg.CreatedAt
	if after.After(before) {
		after, before = before, after
	}

	msgs, err := t.msgRepo.ListUserMessagesBetween(ec.Ctx, startMsg.ConversationID, after, before, 0)
	if err != nil {
		logging.L().Error("[message_search] search_by_range", zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("范围查询失败: %v", err)}
	}

	output := make([]ToolMessageOutput, 0, len(msgs))
	for _, m := range msgs {
		output = append(output, t.formatMessage(m, nil))
	}

	data, _ := json.Marshal(map[string]interface{}{
		"total":    len(output),
		"messages": output,
	})
	return &Result{Success: true, Data: data}
}

// ==================== format helpers ====================

// formatMessage 将 model.Message 转为 ToolMessageOutput。
// matchedKeywords 由调用方设置，不在此方法内计算。
func (t *MessageSearchTool) formatMessage(m model.Message, matchedKeywords []string) ToolMessageOutput {
	return ToolMessageOutput{
		ID:              m.ID,
		Role:            m.Role,
		Content:         m.Content,
		CreatedAt:       formatMsgTime(m.CreatedAt),
		ConversationID:  m.ConversationID,
		Truncated:       false,
		MatchedKeywords: matchedKeywords,
	}
}

// getRoundMessages 获取匹配消息所在对话轮的上下文。
// 从该 user 消息的时间开始，向前收集直到遇到下一条不同 ID 的 user 消息或搜索窗口结束。
func (t *MessageSearchTool) getRoundMessages(ctx context.Context, matched model.Message) []ToolMessageOutput {
	msgs, err := t.msgRepo.GetMessagesSince(ctx, matched.ConversationID, matched.CreatedAt, 100)
	if err != nil {
		logging.L().Error("[message_search] getRoundMessages", zap.Error(err))
		return nil
	}

	var result []ToolMessageOutput
	for _, m := range msgs {
		if m.Role == "tool" || m.IsInternal {
			continue
		}
		// 遇到下一条不同 ID 的 user 消息，停止
		if m.Role == "user" && m.ID != matched.ID {
			break
		}
		mo := t.formatMessage(m, nil)
		// 不截断 round 内的 assistant 消息（上下文保持完整）
		result = append(result, mo)
	}
	return result
}

// truncateAssistantContent 截断超过 100 汉字的内容并加省略提示
func truncateAssistantContent(content, msgID string) (string, bool) {
	runes := []rune(content)
	if len(runes) <= assistantTruncateChars {
		return content, false
	}
	truncated := string(runes[:assistantTruncateChars]) + fmt.Sprintf("（内容已截断，完整内容请用 get_by_ids 查询，消息ID: %s）", msgID)
	return truncated, true
}
