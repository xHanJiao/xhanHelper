package tool

import (
	"encoding/json"
	"fmt"
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/app"
	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/service"
)

const summarySearchThreshold = 0.55

// GetSummaryTool — 获取/搜索对话摘要。
// 支持按 ID 获取 + 语义搜索 + 关键词搜索。
type GetSummaryTool struct {
	summaryRepo *service.ConversationSummaryRepo
	vectorStore app.VectorStore
	embedder    app.Embedder
}

func NewGetSummaryTool(summaryRepo *service.ConversationSummaryRepo, vectorStore app.VectorStore, embedder app.Embedder) *GetSummaryTool {
	return &GetSummaryTool{
		summaryRepo: summaryRepo,
		vectorStore: vectorStore,
		embedder:    embedder,
	}
}

func (t *GetSummaryTool) Name() string { return "get_summary" }

func (t *GetSummaryTool) Description() string {
	return "对话摘要由系统在每次对话 session 结束后自动提取，是对话主题和脉络的高层概括，适合快速了解用户过去某段时间聊了什么、发生了什么事。" +
		"query_by_time 按时间范围拉取摘要（回顾过去几天/几周的对话脉络首选）；" +
		"get_summary 按 ID 获取单条摘要并沿 parent 链回溯。" +
		"相比直接查消息（message_search），摘要提供全局视角和浓缩话题，但丢失了细节信息。" +
		"找到感兴趣的话题后，可配合 message_search.search_by_range 查看覆盖范围内的原始消息。"
}

func (t *GetSummaryTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "对话摘要。按时间/ID 查过去聊了什么。",
		Funcs:     []string{"get_summary", "query_by_time"},
		Groups:    []string{WorkerGroupRetrieval},
	}, true
}

func (t *GetSummaryTool) Functions() []FuncSchema {
	return []FuncSchema{
		{
			Name:        "get_summary",
			Display:     "获取摘要",
			Description: "根据摘要ID获取对话摘要。当你需要了解更早的对话脉络时，使用摘要中提供的 parent 属性作为 summary_id 来追溯前一段摘要。也可用 cover_from/cover_to 配合 message_search.search_by_range 查找该范围内的具体事实",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"summary_id": map[string]interface{}{"type": "string", "description": "摘要ID"},
				},
				"required": []string{"summary_id"},
			},
		},
		{
			Name:        "query_by_time",
			Display:     "按时间查摘要",
			Description: "按时间范围拉取对话摘要，按时间倒序返回，每条带创建时间。用于快速了解用户在某段时间内聊了什么、发生了什么事，是回顾过去几天/几周对话脉络的首选方式。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"start_time": map[string]interface{}{"type": "string", "description": "起始时间，支持 2026-06-15 14:30:00 或 2026-06-15（纯日期按当日 00:00:00）"},
					"end_time":   map[string]interface{}{"type": "string", "description": "结束时间，格式同上（纯日期含当天全部数据）"},
					"limit":      map[string]interface{}{"type": "integer", "description": "返回条数，默认5，最大50"},
				},
				"required": []string{"start_time", "end_time"},
			},
		},
	}
}

func (t *GetSummaryTool) ReadOnlyFuncs() map[string]bool { return AllReadOnly(t) }

func (t *GetSummaryTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	switch funcName {
	case "get_summary":
		return t.getSummary(ec, args)
	case "query_by_time":
		return t.queryByTime(ec, args)
	}
	return &Result{Success: false, Error: fmt.Sprintf("未知函数: %s", funcName)}
}

func (t *GetSummaryTool) getSummary(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		SummaryID string `json:"summary_id"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("参数解析失败: %v", err)}
	}
	if a.SummaryID == "" {
		return &Result{Success: false, Error: "summary_id 不能为空"}
	}

	summary, err := t.summaryRepo.GetByID(ec.Ctx, a.SummaryID, ec.UserID)
	if err != nil {
		logging.L().Error("[get_summary] GetByID", zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("获取摘要失败: %v", err)}
	}
	if summary == nil {
		return &Result{Success: false, Error: "摘要不存在或无权访问"}
	}

	parent := ""
	if summary.ParentSummaryID != nil {
		parent = *summary.ParentSummaryID
	}

	data, _ := json.Marshal(map[string]interface{}{
		"id":                summary.ID,
		"summary_text":      summary.SummaryText,
		"topics":            summary.Topics,
		"parent_summary_id": parent,
		"cover_from_msg_id": summary.CoverFromMsgID,
		"cover_to_msg_id":   summary.CoverToMsgID,
		"created_at":        summary.CreatedAt.In(config.BJ).Format("2006-01-02 15:04"),
	})
	return &Result{Success: true, Data: data}
}

func (t *GetSummaryTool) queryByTime(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		StartTime string `json:"start_time"`
		EndTime   string `json:"end_time"`
		Limit     int    `json:"limit"`
	}
	if err := json.Unmarshal(args, &a); err != nil {
		return &Result{Success: false, Error: fmt.Sprintf("参数解析失败: %v", err)}
	}
	if a.StartTime == "" || a.EndTime == "" {
		return &Result{Success: false, Error: "start_time 和 end_time 不能为空"}
	}
	if a.Limit <= 0 {
		a.Limit = 5
	}
	if a.Limit > 50 {
		a.Limit = 50
	}

	start, err := parseTimeString(a.StartTime)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	end, err := parseTimeString(a.EndTime)
	if err != nil {
		return &Result{Success: false, Error: err.Error()}
	}
	// 纯日期 end_time → 含当日，推到次日 00:00:00
	if isDateOnly(a.EndTime) {
		end = end.Add(24 * time.Hour)
	}
	if !start.Before(end) {
		return &Result{Success: false, Error: "start_time 必须早于 end_time"}
	}

	summaries, err := t.summaryRepo.ListByTimeRange(ec.Ctx, ec.UserID, "", start, end, a.Limit)
	if err != nil {
		logging.L().Error("[get_summary] query_by_time", zap.Error(err))
		return &Result{Success: false, Error: fmt.Sprintf("查询摘要失败: %v", err)}
	}

	out := make([]map[string]interface{}, 0, len(summaries))
	for _, s := range summaries {
		out = append(out, map[string]interface{}{
			"id":           s.ID,
			"summary_text": s.SummaryText,
			"topics":       s.Topics,
			"created_at":   s.CreatedAt.In(config.BJ).Format("2006-01-02 15:04:05"),
		})
	}

	data, _ := json.Marshal(map[string]interface{}{
		"total":     len(out),
		"summaries": out,
	})
	return &Result{Success: true, Data: data}
}
