package tool

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// PersonTool — 主循环只读人物查询工具（search / get / facts）。
// ReadOnlyFuncs 全为 true：自动暴露给 plan 请求体与批注回复（只读无副作用）。
type PersonTool struct {
	people   *service.PersonRepo
	facts    *service.PersonFactRepo
	pageSize int
}

func NewPersonTool(people *service.PersonRepo, facts *service.PersonFactRepo, pageSize int) *PersonTool {
	if people == nil || facts == nil {
		panic("person tool: people/facts repo nil (wiring bug)")
	}
	if pageSize <= 0 {
		pageSize = 20
	}
	if pageSize > service.PersonSchemaFactsPageSizeMax {
		pageSize = service.PersonSchemaFactsPageSizeMax
	}
	return &PersonTool{people: people, facts: facts, pageSize: pageSize}
}

func (t *PersonTool) Name() string { return "person" }

func (t *PersonTool) Description() string {
	return "只读查询人物卡（关于他人的人物信息：主名/别名/关系/分组/摘要/原话事实）。search 按名字/别名/关系子串搜；get 读整卡 + 第一页 facts；facts 游标分页读全部事实。查不到时不要断言没记过，可换关键词再查或按当前对话上下文判断。"
}

func (t *PersonTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{
		ShortDesc: "只读查询人物卡（search/get/facts）：名字/别名/关系/摘要/原话事实。",
		Funcs:     []string{"search", "get", "facts"},
	}, true
}

func (t *PersonTool) ReadOnlyFuncs() map[string]bool { return AllReadOnly(t) }

func (t *PersonTool) Functions() []FuncSchema {
	return []FuncSchema{
		{
			Name:        "search",
			Display:     "搜索人物",
			Description: "按关键词在当前用户 active 人物卡中搜主名/别名/关系子串匹配的候选；返回 id/name/aliases/circle/relation/summary。查不到时不要断言没记过：可换关键词再查，仍无则如实说不知道。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"keyword": map[string]interface{}{"type": "string", "description": "名字 / 别名 / 关系关键词"},
					"limit":   map[string]interface{}{"type": "integer", "description": "最多返回条数，默认 10，上限 50"},
				},
				"required": []string{"keyword"},
			},
		},
		{
			Name:        "get",
			Display:     "查看人物卡",
			Description: "按 person_id 读取人物卡全文（主名/别名/分组/关系/摘要/是否核心）与第一页 active facts（按时间倒序，带 next_cursor）；越权或已忘掉/已合并返回不存在。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"person_id": map[string]interface{}{"type": "string", "description": "人物卡 id（p_… 或 p: 后的 id）"},
					"cursor":    map[string]interface{}{"type": "string", "description": "游标（从上一页 next_cursor 原样传入，首屏不传）"},
					"limit":     map[string]interface{}{"type": "integer", "description": "每页 facts 条数，默认 20，上限 50"},
				},
				"required": []string{"person_id"},
			},
		},
		{
			Name:        "facts",
			Display:     "分页读人物事实",
			Description: "按 person_id 游标分页读取全部 active facts（时间倒序，带 next_cursor）；next_cursor 为空表示末页。",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"person_id": map[string]interface{}{"type": "string", "description": "人物卡 id"},
					"cursor":    map[string]interface{}{"type": "string", "description": "游标（上一页 next_cursor）"},
					"limit":     map[string]interface{}{"type": "integer", "description": "每页条数，默认 20，上限 50"},
				},
				"required": []string{"person_id"},
			},
		},
	}
}

func (t *PersonTool) clampLimit(limit int) int {
	if limit <= 0 {
		return t.pageSize
	}
	if limit > service.PersonSchemaFactsPageSizeMax {
		return service.PersonSchemaFactsPageSizeMax
	}
	return limit
}

func (t *PersonTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	switch funcName {
	case "search":
		return t.search(ec, args)
	case "get":
		return t.get(ec, args)
	case "facts":
		return t.factsPage(ec, args)
	default:
		return &Result{Success: false, Error: fmt.Sprintf("unknown function: %s", funcName)}
	}
}

type personSearchArgs struct {
	Keyword string `json:"keyword"`
	Limit   int    `json:"limit"`
}

func (t *PersonTool) search(ec *ExecuteContext, args json.RawMessage) *Result {
	var a personSearchArgs
	if err := decodeArgs(args, &a); err != nil {
		return &Result{Success: false, Error: "参数解析失败: " + err.Error()}
	}
	a.Keyword = strings.TrimSpace(a.Keyword)
	if a.Keyword == "" {
		return &Result{Success: false, Error: "keyword 不能为空；请填写名字/别名/关系关键词"}
	}
	limit := a.Limit
	if limit <= 0 {
		limit = 10
	}
	if limit > 50 {
		limit = 50
	}
	rows, err := t.people.SearchActive(ec.Ctx, ec.UserID, a.Keyword, limit)
	if err != nil {
		logging.L().Error("[person] search failed", zap.Error(err))
		return &Result{Success: false, Error: "搜索人物失败，请稍后重试"}
	}
	items := make([]map[string]any, 0, len(rows))
	for i := range rows {
		items = append(items, personCardMap(&rows[i], false))
	}
	if len(items) == 0 {
		return resultJSON(map[string]any{
			"people": []map[string]any{},
			"note":   "未找到匹配的 active 人物卡；可换关键词再查，或检查是否已忘掉/合并（merged 请到保留卡查看）",
		})
	}
	return resultJSON(map[string]any{"people": items, "count": len(items)})
}

type personIDArgs struct {
	PersonID string `json:"person_id"`
	Cursor   string `json:"cursor"`
	Limit    int    `json:"limit"`
}

func normalizePersonID(id string) string {
	id = strings.TrimSpace(id)
	id = strings.TrimPrefix(id, "p:")
	return strings.TrimSpace(id)
}

func (t *PersonTool) get(ec *ExecuteContext, args json.RawMessage) *Result {
	var a personIDArgs
	if err := decodeArgs(args, &a); err != nil {
		return &Result{Success: false, Error: "参数解析失败: " + err.Error()}
	}
	id := normalizePersonID(a.PersonID)
	if id == "" {
		return &Result{Success: false, Error: "person_id 不能为空；请先 person.search 获取人物卡 id"}
	}
	p, err := t.people.FindActiveByID(ec.Ctx, ec.UserID, id)
	if err != nil {
		logging.L().Error("[person] get failed", zap.Error(err))
		return &Result{Success: false, Error: "读取人物卡失败，请稍后重试"}
	}
	if p == nil {
		return &Result{Success: false, Error: "人物不存在或已被忘掉/合并；可用 person.search 按名字/别名重新查找"}
	}
	facts, next, err := t.facts.ListActiveByCursor(ec.Ctx, ec.UserID, id, a.Cursor, t.clampLimit(a.Limit))
	if err != nil {
		logging.L().Warn("[person] get facts failed", zap.Error(err))
		return &Result{Success: false, Error: "读取人物事实失败：游标可能已失效，请不带 cursor 重试第一页"}
	}
	out := personCardMap(p, true)
	out["facts"] = personFactsMaps(facts)
	out["next_cursor"] = next
	return resultJSON(out)
}

func (t *PersonTool) factsPage(ec *ExecuteContext, args json.RawMessage) *Result {
	var a personIDArgs
	if err := decodeArgs(args, &a); err != nil {
		return &Result{Success: false, Error: "参数解析失败: " + err.Error()}
	}
	id := normalizePersonID(a.PersonID)
	if id == "" {
		return &Result{Success: false, Error: "person_id 不能为空；请先 person.search 获取人物卡 id"}
	}
	p, err := t.people.FindActiveByID(ec.Ctx, ec.UserID, id)
	if err != nil {
		logging.L().Error("[person] facts lookup person failed", zap.Error(err))
		return &Result{Success: false, Error: "读取人物卡失败，请稍后重试"}
	}
	if p == nil {
		return &Result{Success: false, Error: "人物不存在或已被忘掉/合并；可用 person.search 按名字/别名重新查找"}
	}
	facts, next, err := t.facts.ListActiveByCursor(ec.Ctx, ec.UserID, id, a.Cursor, t.clampLimit(a.Limit))
	if err != nil {
		logging.L().Warn("[person] facts cursor page failed", zap.Error(err))
		return &Result{Success: false, Error: "事实翻页失败：游标可能已失效，请不带 cursor 重试第一页"}
	}
	return resultJSON(map[string]any{
		"person_id":   id,
		"facts":       personFactsMaps(facts),
		"next_cursor": next,
	})
}

func personCardMap(p *model.Person, withSummary bool) map[string]any {
	aliases, err := service.DecodePersonAliases(p.Aliases)
	if err != nil {
		logging.L().Warn("[person] decode aliases failed, treat as empty", zap.String("person_id", p.ID), zap.Error(err))
		aliases = nil
	}
	if aliases == nil {
		aliases = []string{}
	}
	out := map[string]any{
		"id":       p.ID,
		"name":     p.Name,
		"aliases":  aliases,
		"circle":   p.Circle,
		"relation": p.Relation,
		"is_core":  p.IsCore,
	}
	if withSummary {
		out["summary"] = p.Summary
		out["updated_at"] = p.UpdatedAt.UTC().Format(time.RFC3339)
	} else if p.Summary != "" {
		r := []rune(p.Summary)
		if len(r) > 120 {
			r = r[:120]
		}
		out["summary"] = string(r)
	}
	return out
}

func personFactsMaps(facts []model.PersonFact) []map[string]any {
	out := make([]map[string]any, 0, len(facts))
	for i := range facts {
		f := facts[i]
		m := map[string]any{
			"id":          f.ID,
			"quote":       f.Quote,
			"topic":       f.Topic,
			"said_at":     f.SaidAt.UTC().Format(time.RFC3339),
			"source_type": f.SourceType,
		}
		if f.EventID != nil && *f.EventID != "" {
			m["event_id"] = *f.EventID
		}
		if f.MemoryID != nil && *f.MemoryID != "" {
			m["memory_id"] = *f.MemoryID
		}
		out = append(out, m)
	}
	return out
}
