package tool

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"

	"xhan-helper/internal/logging"
	"xhan-helper/internal/service"
)

// ProactiveHistoryTool — reflection 专用隐藏只读工具：查本人最近 30 天投递历史（不进入主循环/普通 worker）。
type ProactiveHistoryTool struct {
	repo *service.ProactiveRepo
	now  func() time.Time
}

func NewProactiveHistoryTool(repo *service.ProactiveRepo, now func() time.Time) *ProactiveHistoryTool {
	if repo == nil {
		panic("[proactive_history] repo is required (wiring bug)")
	}
	if now == nil {
		now = time.Now
	}
	return &ProactiveHistoryTool{repo: repo, now: now}
}

func (t *ProactiveHistoryTool) Name() string { return "proactive_history" }

func (t *ProactiveHistoryTool) Description() string {
	return "查询本人主动任务/主动发现的历史投递（默认近 30 天，分页），用于避免重复投递或重复追问；只读。"
}

func (t *ProactiveHistoryTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "主动发现历史投递（只读，内部）",
		Funcs:     []string{"list_deliveries", "get_delivery"},
	}, false
}

func (t *ProactiveHistoryTool) ReadOnlyFuncs() map[string]bool {
	return map[string]bool{"list_deliveries": true, "get_delivery": true}
}

func (t *ProactiveHistoryTool) Functions() []FuncSchema {
	return []FuncSchema{
		{
			Name:        "list_deliveries",
			Description: "分页列出本人历史投递（默认近 30 天，按创建时间倒序）；可按时间/状态/关键词过滤。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"from":    map[string]interface{}{"type": "string", "description": "可选 RFC3339，默认 now-30d"},
					"to":      map[string]interface{}{"type": "string", "description": "可选 RFC3339，默认 now"},
					"state":   map[string]interface{}{"type": "string", "enum": []string{"pending", "opened", "dismissed", "expired"}, "description": "可选状态过滤"},
					"keyword": map[string]interface{}{"type": "string", "description": "可选关键词（≤100 字，仅匹配标题/正文）"},
					"limit":   map[string]interface{}{"type": "integer", "description": "每页条数，默认 20，1..50（传 0 用默认）"},
					"offset":  map[string]interface{}{"type": "integer", "description": "偏移量，默认 0，不能为负"},
				},
			},
		},
		{
			Name:        "get_delivery",
			Description: "按 id 读取本人某条投递完整正文与状态/时间。",
			Parameters: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{"id": map[string]interface{}{"type": "string", "description": "投递 ID"}},
				"required":   []string{"id"},
			},
		},
	}
}

func (t *ProactiveHistoryTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	switch funcName {
	case "list_deliveries":
		return t.execList(ec, args)
	case "get_delivery":
		return t.execGet(ec, args)
	default:
		return &Result{Success: false, Error: fmt.Sprintf("未知函数 %q", funcName)}
	}
}

func (t *ProactiveHistoryTool) execList(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		From    string `json:"from"`
		To      string `json:"to"`
		State   string `json:"state"`
		Keyword string `json:"keyword"`
		Limit   int    `json:"limit"`
		Offset  int    `json:"offset"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return toolErr(err.Error())
	}
	now := t.now().UTC()
	to := now
	from := now.Add(-30 * 24 * time.Hour)
	if strings.TrimSpace(a.To) != "" {
		v, err := time.Parse(time.RFC3339, strings.TrimSpace(a.To))
		if err != nil {
			return toolErr("to 必须是 RFC3339 时间")
		}
		to = v.UTC()
	}
	if strings.TrimSpace(a.From) != "" {
		v, err := time.Parse(time.RFC3339, strings.TrimSpace(a.From))
		if err != nil {
			return toolErr("from 必须是 RFC3339 时间")
		}
		from = v.UTC()
	}
	if from.After(to) {
		return toolErr("from 不能晚于 to")
	}
	switch a.State {
	case "", "pending", "opened", "dismissed", "expired":
	default:
		return toolErr("非法 state（可选：pending/opened/dismissed/expired）")
	}
	kw := strings.TrimSpace(a.Keyword)
	if len([]rune(kw)) > 100 {
		return toolErr("keyword 不能超过 100 字")
	}
	if a.Limit < 0 || a.Limit > 50 {
		return toolErr("limit 必须在 0..50（0=默认 20）")
	}
	if a.Limit == 0 {
		a.Limit = 20
	}
	if a.Offset < 0 {
		return toolErr("offset 不能为负")
	}
	filter := service.DeliveryHistoryFilter{From: &from, To: &to, State: a.State, Keyword: kw}
	rows, total, err := t.repo.ListDeliveriesForUser(ec.Ctx, ec.UserID, filter, a.Limit, a.Offset)
	if err != nil {
		logging.L().Error("[proactive_history] list deliveries failed", zap.Error(err))
		return toolErr("查询投递历史失败：服务内部错误")
	}
	items := make([]map[string]any, 0, len(rows))
	for i := range rows {
		d := &rows[i]
		item := map[string]any{
			"id":         d.ID,
			"created_at": d.CreatedAt,
			"title":      d.Title,
			"kind":       d.Kind,
			"state":      d.State,
			"opened_at":  d.OpenedAt,
			"body":       truncateRunesForTool(d.Body, 300),
		}
		if d.RefKey != nil {
			item["ref_key"] = *d.RefKey
		}
		items = append(items, item)
	}
	hasMore := int64(a.Offset+len(rows)) < total
	return jsonResult(map[string]any{"items": items, "total": total, "has_more": hasMore})
}

func (t *ProactiveHistoryTool) execGet(ec *ExecuteContext, args json.RawMessage) *Result {
	var a struct {
		ID string `json:"id"`
	}
	if err := decodeArgs(args, &a); err != nil {
		return toolErr(err.Error())
	}
	id := strings.TrimSpace(a.ID)
	if id == "" {
		return toolErr("id 必填")
	}
	d, err := t.repo.GetDeliveryForUser(ec.Ctx, ec.UserID, id)
	if err != nil {
		logging.L().Error("[proactive_history] get delivery failed", zap.Error(err))
		return toolErr("查询投递失败：服务内部错误")
	}
	if d == nil {
		return toolErr("投递不存在")
	}
	out := map[string]any{
		"id":              d.ID,
		"created_at":      d.CreatedAt,
		"task_name":       d.TaskName,
		"title":           d.Title,
		"body":            d.Body,
		"kind":            d.Kind,
		"state":           d.State,
		"opened_at":       d.OpenedAt,
		"expires_at":      d.ExpiresAt,
		"conversation_id": d.ConversationID,
	}
	if d.RefKey != nil {
		out["ref_key"] = *d.RefKey
	}
	return jsonResult(out)
}
