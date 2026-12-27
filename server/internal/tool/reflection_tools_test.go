package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func setupHistoryRepo(t *testing.T) (*service.ProactiveRepo, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "hist.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.ProactiveTask{}, &model.ProactiveRun{}, &model.ProactiveDelivery{}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil && sqlDB != nil {
			_ = sqlDB.Close()
		}
	})
	return service.NewProactiveRepo(db), db
}

func TestReflectionFinishSchemaAndPolicy(t *testing.T) {
	normal := NewProactiveFinishTool().Functions()
	if len(normal) != 1 {
		t.Fatalf("normal finish funcs=%d", len(normal))
	}
	nb, _ := json.Marshal(normal[0].Parameters)
	for _, want := range []string{`"retry"`, `"artifacts"`, `"permission"`} {
		if !strings.Contains(string(nb), want) {
			t.Errorf("normal finish schema missing %s: %s", want, nb)
		}
	}
	for _, no := range []string{`"silent"`, `"sources"`, `"follow_up"`} {
		if strings.Contains(string(nb), no) {
			t.Errorf("normal finish schema must not contain %s: %s", no, nb)
		}
	}
	ref := ProactiveFinishReflectionDefinition()
	if ref.Name != "proactive_finish" || len(ref.Functions) != 1 || ref.Functions[0].Name != "finish" {
		t.Fatalf("reflection finish def wrong: %+v", ref)
	}
	rb, _ := json.Marshal(ref.Functions[0].Parameters)
	for _, want := range []string{`"silent"`, `"sources"`, `"follow_up"`, `"importance_reason"`, `"title"`} {
		if !strings.Contains(string(rb), want) {
			t.Errorf("reflection finish schema missing %s: %s", want, rb)
		}
	}
	for _, no := range []string{`"retry"`, `"artifacts"`, `"permission"`} {
		if strings.Contains(string(rb), no) {
			t.Errorf("reflection finish schema must not contain %s: %s", no, rb)
		}
	}
	// 卡片文案字段：普通 card_title + card_body；reflection 只有 card_body（title 兼作卡片标题）；顶层 required 仍只有 outcome
	normalProps, _ := normal[0].Parameters["properties"].(map[string]interface{})
	for _, key := range []string{"card_title", "card_body"} {
		p, ok := normalProps[key].(map[string]interface{})
		if !ok || p["type"] != "string" || strings.TrimSpace(p["description"].(string)) == "" {
			t.Errorf("normal finish schema missing string field %s: %v", key, normalProps[key])
		}
	}
	refParams := ref.Functions[0].Parameters
	refProps, _ := refParams["properties"].(map[string]interface{})
	if p, ok := refProps["card_body"].(map[string]interface{}); !ok || p["type"] != "string" || strings.TrimSpace(p["description"].(string)) == "" {
		t.Errorf("reflection finish schema missing string card_body: %v", refProps["card_body"])
	}
	if _, ok := refProps["card_title"]; ok {
		t.Error("reflection finish schema should not define card_title (title doubles as card title)")
	}
	if tp, ok := refProps["title"].(map[string]interface{}); !ok || !strings.Contains(tp["description"].(string), "24") {
		t.Errorf("reflection title description should mention 24-char card display: %v", refProps["title"])
	}
	for _, pc := range []struct {
		name   string
		params map[string]interface{}
	}{{"normal", normal[0].Parameters}, {"reflection", refParams}} {
		req, ok := pc.params["required"].([]string)
		if !ok || len(req) != 1 || req[0] != "outcome" {
			t.Errorf("%s finish required=%v want [outcome]", pc.name, pc.params["required"])
		}
	}
	// 字节稳定
	rb2, _ := json.Marshal(ProactiveFinishReflectionDefinition().Functions[0].Parameters)
	if string(rb) != string(rb2) {
		t.Error("reflection finish schema not byte stable")
	}
}

func TestReflectionAllowsCallAndPresetGrant(t *testing.T) {
	allow := []struct {
		tool, fn string
		args     string
	}{
		{"datetime", "now", `{}`},
		{"calculator", "evaluate", `{}`},
		{"raw_content", "read", `{}`},
		{"web", "search", `{"query":"x"}`},
		{"web", "fetch", `{"url":"https://example.com"}`},
		{"unified_search", "semantic_search", `{}`},
		{"unified_search", "keyword_search", `{}`},
		{"proactive_history", "list_deliveries", `{}`},
		{"proactive_history", "get_delivery", `{}`},
		{"research", "run", `{"objective":"x"}`},
		{"browser", "agent_browser_open", `{"url":"https://example.com","background":true}`},
		{"browser", "agent_browser_open", `{"url":"https://example.com"}`},
		{"browser", "agent_browser_open", ``},
		{"browser", "agent_browser_read", `{"tabId":"t"}`},
		{"browser", "agent_browser_snapshot", `{}`},
		{"browser", "agent_browser_get_text", `{}`},
		{"browser", "agent_browser_get_url", `{}`},
		{"browser", "agent_browser_get_title", `{}`},
		{"browser", "agent_browser_scroll", `{}`},
		{"browser", "agent_browser_wait_for_load", `{}`},
		{"browser", "agent_browser_wait_for_selector", `{}`},
		{"browser", "agent_browser_close_tab", `{"tabId":"t"}`},
		{"browser", "agent_browser_close", `{}`},
	}
	for _, tc := range allow {
		ok, refusal := ReflectionAllowsCall(tc.tool, tc.fn, json.RawMessage(tc.args))
		if !ok {
			t.Errorf("%s.%s should allow: %+v", tc.tool, tc.fn, refusal)
		}
	}
	deny := []struct {
		tool, fn, args string
	}{
		{"document", "create_document", `{}`},
		{"bookkeeping", "create_bill", `{}`},
		{"record_memory", "record_memory", `{}`},
		{"task", "run", `{}`},
		{"shell", "run", `{}`},
		{"fs", "write", `{}`},
		{"proactive_finish", "finish", `{}`},
		{"research", "other", `{}`},
		{"proactive_history", "delete", `{}`},
		{"browser", "agent_browser_list_tabs", `{}`},
		{"browser", "agent_browser_click", `{}`},
		{"browser", "agent_browser_fill", `{}`},
		{"browser", "agent_browser_type", `{}`},
		{"browser", "agent_browser_press", `{}`},
		{"browser", "agent_browser_select", `{}`},
		{"browser", "agent_browser_check", `{}`},
		{"browser", "agent_browser_uncheck", `{}`},
		{"browser", "agent_browser_download", `{}`},
		{"browser", "agent_browser_switch_tab", `{}`},
		{"browser", "agent_browser_go_back", `{}`},
		{"browser", "agent_browser_go_forward", `{}`},
		{"browser", "agent_browser_get_media_sources", `{}`},
		{"browser", "agent_browser_get_value", `{}`},
		{"browser", "agent_browser_open", `{"background":false}`},
		{"browser", "agent_browser_open", `{"background":"true"}`},
		{"browser", "agent_browser_open", `not-json`},
	}
	for _, tc := range deny {
		ok, refusal := ReflectionAllowsCall(tc.tool, tc.fn, json.RawMessage(tc.args))
		if ok {
			t.Errorf("%s.%s must be denied", tc.tool, tc.fn)
		}
		if refusal.Grantable {
			t.Errorf("%s.%s refusal should be non-grantable", tc.tool, tc.fn)
		}
	}
	// policy 分类：reflection-only 不等同于可授权
	for _, tc := range [][2]string{{"research", "run"}, {"proactive_history", "list_deliveries"}, {"proactive_history", "get_delivery"}} {
		if c := ClassifyProactiveServerFunc(tc[0], tc[1]); c != ProactivePolicyReflectionOnly {
			t.Errorf("classify %s.%s = %v want ReflectionOnly", tc[0], tc[1], c)
		}
	}
	// 固定 grant：只读预设，不含 list_tabs/写交互/get_value；可由普通 grant 校验器接受（clientTools 齐全）
	grantJSON, err := ReflectionPresetGrantJSON()
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"agent_browser_list_tabs", "agent_browser_click", "agent_browser_fill", "agent_browser_get_value", "agent_browser_download", "agent_browser_switch_tab"} {
		if strings.Contains(grantJSON, bad) {
			t.Errorf("reflection preset grant contains forbidden %s: %s", bad, grantJSON)
		}
	}
	// 注册 research/proactive_history 的 registry 拒绝把 reflection-only 工具写进普通 grant
	reg := NewRegistry()
	reg.Register(&fakeCatalogTool{name: "research", funcs: []string{"run"}})
	reg.Register(&fakeCatalogTool{name: "proactive_history", funcs: []string{"list_deliveries", "get_delivery"}})
	reg.Register(&WebTool{})
	reg.Register(&UnifiedSearchTool{})
	reg.Register(&DatetimeTool{})
	for _, raw := range []string{
		`{"version":1,"server":{"research":["run"]}}`,
		`{"version":1,"server":{"proactive_history":["list_deliveries"]}}`,
		`{"version":1,"server":{"research":["other"]}}`,
	} {
		if _, err := ParseAndValidateProactiveGrant(json.RawMessage(raw), reg, map[string]map[string]bool{"browser": {"agent_browser_click": true}}, nil); err == nil {
			t.Errorf("grant should be rejected: %s", raw)
		}
	}
}

type fakeCatalogTool struct {
	name  string
	funcs []string
}

func (t *fakeCatalogTool) Name() string        { return t.name }
func (t *fakeCatalogTool) Description() string { return "fake " + t.name }
func (t *fakeCatalogTool) Functions() []FuncSchema {
	out := make([]FuncSchema, 0, len(t.funcs))
	for _, f := range t.funcs {
		out = append(out, FuncSchema{Name: f, Description: f})
	}
	return out
}
func (t *fakeCatalogTool) ReadOnlyFuncs() map[string]bool { return nil }
func (t *fakeCatalogTool) Catalog() (CatalogEntry, bool) {
	return CatalogEntry{ShortDesc: "fake " + t.name, Funcs: t.funcs}, false
}
func (t *fakeCatalogTool) Execute(ec *ExecuteContext, funcName string, args json.RawMessage) *Result {
	return &Result{Success: true}
}

func TestProactiveHistoryToolQueryAndValidation(t *testing.T) {
	repo, db := setupHistoryRepo(t)
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	longBody := strings.Repeat("长", 400)
	refKey := "follow_up:e1"
	rows := []model.ProactiveDelivery{
		{ID: "h1", UserID: "u1", TaskID: "t", TaskName: "T", RunID: "r1", Kind: model.ProactiveDeliveryResult, Title: "100% 完成", Body: longBody, State: model.ProactiveDeliveryPending, CreatedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour)},
		{ID: "h2", UserID: "u1", TaskID: "t", TaskName: "T", RunID: "r2", RefKey: &refKey, Kind: model.ProactiveDeliveryQuestion, Title: "追问", Body: "问了吗", Question: "q", State: model.ProactiveDeliveryOpened, ConversationID: "c1", CreatedAt: now.Add(-2 * time.Hour), ExpiresAt: now.Add(time.Hour), OpenedAt: &now},
		{ID: "h3", UserID: "u1", TaskID: "t", TaskName: "T", RunID: "r3", Kind: model.ProactiveDeliveryResult, Title: "旧投递", Body: "旧", State: model.ProactiveDeliveryExpired, CreatedAt: now.Add(-40 * 24 * time.Hour), ExpiresAt: now.Add(-39 * 24 * time.Hour)},
		{ID: "h-other", UserID: "u2", TaskID: "t", TaskName: "T", RunID: "r4", Kind: model.ProactiveDeliveryResult, Title: "别人的", Body: "别的", State: model.ProactiveDeliveryPending, CreatedAt: now.Add(-time.Hour), ExpiresAt: now.Add(time.Hour)},
	}
	for i := range rows {
		if err := db.Create(&rows[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	tool := NewProactiveHistoryTool(repo, func() time.Time { return now })
	if tool.Name() != "proactive_history" {
		t.Fatalf("name=%s", tool.Name())
	}
	ro := tool.ReadOnlyFuncs()
	if !ro["list_deliveries"] || !ro["get_delivery"] || len(ro) != 2 {
		t.Errorf("readonly wrong: %+v", ro)
	}
	entry, visible := tool.Catalog()
	if visible || entry.ShortDesc == "" || len(entry.Funcs) != 2 || len(entry.Groups) != 0 {
		t.Errorf("catalog wrong: %+v visible=%v", entry, visible)
	}
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "u1", Mode: model.ConvModeWork}
	// 默认近 30 天 + 倒序 + 截断 + ref_key
	res := tool.Execute(ec, "list_deliveries", json.RawMessage(`{}`))
	if !res.Success {
		t.Fatalf("list failed: %s", res.Error)
	}
	var out struct {
		Items []struct {
			ID     string `json:"id"`
			Body   string `json:"body"`
			RefKey string `json:"ref_key"`
			State  string `json:"state"`
		} `json:"items"`
		Total   int64 `json:"total"`
		HasMore bool  `json:"has_more"`
	}
	if err := json.Unmarshal(res.Data, &out); err != nil {
		t.Fatal(err)
	}
	if out.Total != 2 || len(out.Items) != 2 || out.Items[0].ID != "h1" || out.Items[1].ID != "h2" {
		t.Fatalf("default window/order wrong: %+v", out)
	}
	if got := len([]rune(out.Items[0].Body)); got != 301 || !strings.HasSuffix(out.Items[0].Body, "…") {
		t.Errorf("body truncate want 300 runes + ellipsis got %d (%q)", got, out.Items[0].Body[max(0, got-3):])
	}
	if out.Items[1].RefKey != refKey || out.Items[1].State != "opened" {
		t.Errorf("ref_key/state missing: %+v", out.Items[1])
	}
	// 分页 has_more
	res = tool.Execute(ec, "list_deliveries", json.RawMessage(`{"limit":1,"offset":0}`))
	_ = json.Unmarshal(res.Data, &out)
	if out.Total != 2 || len(out.Items) != 1 || !out.HasMore {
		t.Errorf("pagination page1 wrong: %+v", out)
	}
	res = tool.Execute(ec, "list_deliveries", json.RawMessage(`{"limit":1,"offset":1}`))
	_ = json.Unmarshal(res.Data, &out)
	if out.Total != 2 || len(out.Items) != 1 || out.HasMore || out.Items[0].ID != "h2" {
		t.Errorf("pagination page2 wrong: %+v", out)
	}
	// 显式 from 可含 40 天前旧投递；state/keyword 过滤
	from := now.Add(-60 * 24 * time.Hour).Format(time.RFC3339)
	res = tool.Execute(ec, "list_deliveries", json.RawMessage(fmt.Sprintf(`{"from":%q,"limit":50}`, from)))
	_ = json.Unmarshal(res.Data, &out)
	if out.Total != 3 || len(out.Items) != 3 {
		t.Errorf("explicit from wrong: %+v", out)
	}
	res = tool.Execute(ec, "list_deliveries", json.RawMessage(`{"state":"opened"}`))
	_ = json.Unmarshal(res.Data, &out)
	if out.Total != 1 || len(out.Items) != 1 || out.Items[0].ID != "h2" {
		t.Errorf("state filter wrong: %+v", out)
	}
	res = tool.Execute(ec, "list_deliveries", json.RawMessage(fmt.Sprintf(`{"state":"expired","from":%q}`, from)))
	_ = json.Unmarshal(res.Data, &out)
	if out.Total != 1 || len(out.Items) != 1 || out.Items[0].ID != "h3" {
		t.Errorf("expired state with from wrong: %+v", out)
	}
	res = tool.Execute(ec, "list_deliveries", json.RawMessage(`{"keyword":"100%"}`))
	_ = json.Unmarshal(res.Data, &out)
	if out.Total != 1 || out.Items[0].ID != "h1" {
		t.Errorf("keyword filter wrong: %+v", out)
	}
	// get_delivery 完整正文 + 隔离 / 不存在
	res = tool.Execute(ec, "get_delivery", json.RawMessage(`{"id":"h1"}`))
	if !res.Success {
		t.Fatalf("get failed: %s", res.Error)
	}
	var got map[string]any
	_ = json.Unmarshal(res.Data, &got)
	if got["id"] != "h1" || got["body"] != longBody || got["title"] != "100% 完成" {
		t.Errorf("get delivery wrong: %+v", got)
	}
	for _, id := range []string{"h-other", "none"} {
		res = tool.Execute(ec, "get_delivery", json.RawMessage(fmt.Sprintf(`{"id":%q}`, id)))
		if res.Success || !strings.Contains(res.Error, "投递不存在") {
			t.Errorf("get %s should fail uniformly, got %+v", id, res)
		}
	}
	// 非法参数
	bad := []struct {
		fn, args string
	}{
		{"list_deliveries", `{"unknown":1}`},
		{"list_deliveries", `{"from":"bad"}`},
		{"list_deliveries", `{"to":"bad"}`},
		{"list_deliveries", fmt.Sprintf(`{"from":%q,"to":%q}`, now.Format(time.RFC3339), now.Add(-time.Hour).Format(time.RFC3339))},
		{"list_deliveries", `{"state":"bogus"}`},
		{"list_deliveries", fmt.Sprintf(`{"keyword":%q}`, strings.Repeat("长", 101))},
		{"list_deliveries", `{"limit":51}`},
		{"list_deliveries", `{"limit":-1}`},
		{"list_deliveries", `{"offset":-1}`},
		{"get_delivery", `{}`},
		{"get_delivery", `{"id":"  "}`},
		{"get_delivery", `{"id":"h1","x":1}`},
		{"unknown", `{}`},
	}
	for _, tc := range bad {
		res := tool.Execute(ec, tc.fn, json.RawMessage(tc.args))
		if res.Success {
			t.Errorf("bad args %s %s should fail", tc.fn, tc.args)
		}
	}
	// HideTool 生效（目录/只读定义不含）
	reg := NewRegistry()
	reg.Register(NewProactiveHistoryTool(repo, func() time.Time { return now }))
	reg.HideTool("proactive_history")
	for _, n := range reg.VisibleToolNames() {
		if n == "proactive_history" {
			t.Error("hidden tool leaked into VisibleToolNames")
		}
	}
	for _, d := range reg.ReadOnlyToolDefinitions() {
		if d.Name == "proactive_history" {
			t.Error("hidden tool leaked into ReadOnlyToolDefinitions")
		}
	}
}

func TestResearchToolValidationBudgetAndConcurrency(t *testing.T) {
	var calls atomic.Int32
	runner := &fakeResearchRunner{fn: func(ctx context.Context, req ReflectionResearchRequest) ReflectionResearchResult {
		calls.Add(1)
		return ReflectionResearchResult{Success: true, State: "completed", ConvID: "conv-x", Text: "<worker_result state=\"completed\"><summary>facts https://example.com</summary></worker_result>"}
	}}
	tool := NewResearchTool(runner)
	if tool.Name() != "research" || tool.ReadOnlyFuncs() != nil {
		t.Fatal("research tool metadata wrong")
	}
	entry, visible := tool.Catalog()
	if visible || entry.ShortDesc == "" || len(entry.Funcs) != 1 || entry.Funcs[0] != "run" || len(entry.Groups) != 0 {
		t.Errorf("research catalog wrong: %+v visible=%v", entry, visible)
	}
	// 参数校验不启动 runner
	ctx := WithReflectionRunState(context.Background(), NewReflectionRunState(2))
	ec := &ExecuteContext{Ctx: ctx, UserID: "u1", ConvID: "parent-1", Mode: model.ConvModeWork}
	bad := []string{
		`{}`,
		`{"objective":"  "}`,
		fmt.Sprintf(`{"objective":%q}`, strings.Repeat("长", 501)),
		fmt.Sprintf(`{"objective":"x","must_return":["a","b","c","d","e","f"]}`),
		fmt.Sprintf(`{"objective":"x","must_return":[%q]}`, strings.Repeat("长", 201)),
		`{"objective":"x","role":"r"}`,
		`{"objective":"x","tools":["web"]}`,
		`{"objective":"x","task_id":"t"}`,
		`{"objective":"x","client":true}`,
	}
	for _, args := range bad {
		res := tool.Execute(ec, "run", json.RawMessage(args))
		if res.Success {
			t.Errorf("bad research args should fail: %s", args)
		}
	}
	if calls.Load() != 0 {
		t.Fatalf("bad args invoked runner %d", calls.Load())
	}
	if res := tool.Execute(ec, "other", json.RawMessage(`{"objective":"x"}`)); res.Success {
		t.Error("unknown func should fail")
	}
	// 无 run state 拒绝
	res := tool.Execute(&ExecuteContext{Ctx: context.Background(), UserID: "u1"}, "run", json.RawMessage(`{"objective":"x"}`))
	if res.Success || !strings.Contains(res.Error, "上限") {
		t.Errorf("missing run state should reject, got %+v", res)
	}
	// max 2：前两次成功，第三次拒绝；result 含 <research_result>
	for i := 0; i < 2; i++ {
		res = tool.Execute(ec, "run", json.RawMessage(`{"objective":"查一下","must_return":["a",""]}`))
		if !res.Success {
			t.Fatalf("research call %d failed: %s", i, res.Error)
		}
		var dataMap map[string]any
		_ = json.Unmarshal(res.Data, &dataMap)
		text, _ := dataMap["result"].(string)
		if !strings.Contains(text, "<research_result>") || !strings.Contains(text, "worker_result") || dataMap["state"] != "completed" {
			t.Errorf("research result envelope wrong: %s", res.Data)
		}
	}
	res = tool.Execute(ec, "run", json.RawMessage(`{"objective":"第三次"}`))
	if res.Success || !strings.Contains(res.Error, "上限") {
		t.Errorf("third research should hit limit, got %+v", res)
	}
	if calls.Load() != 2 {
		t.Errorf("runner calls=%d want 2", calls.Load())
	}
	// 失败释放名额：max 1，先失败不改计数，再成功 1 次，第 2 次成功被拒
	failFirst := true
	fr := &fakeResearchRunner{fn: func(ctx context.Context, req ReflectionResearchRequest) ReflectionResearchResult {
		if failFirst {
			failFirst = false
			return ReflectionResearchResult{Success: false, State: "failed", Error: "boom"}
		}
		return ReflectionResearchResult{Success: true, State: "completed", Text: "<worker_result><summary>ok</summary></worker_result>"}
	}}
	ft := NewResearchTool(fr)
	fctx := WithReflectionRunState(context.Background(), NewReflectionRunState(1))
	fec := &ExecuteContext{Ctx: fctx, UserID: "u1"}
	if r := ft.Execute(fec, "run", json.RawMessage(`{"objective":"a"}`)); r.Success || !strings.Contains(r.Error, "boom") {
		t.Errorf("failed research without text should return error, got %+v", r)
	}
	if r := ft.Execute(fec, "run", json.RawMessage(`{"objective":"b"}`)); !r.Success {
		t.Errorf("retry after failure should succeed: %+v", r)
	}
	if r := ft.Execute(fec, "run", json.RawMessage(`{"objective":"c"}`)); r.Success {
		t.Error("second success should exceed limit")
	}
	// 并发 5 个 max 2：并发执行 ≤2 且成功 ≤2
	var active, maxActive atomic.Int32
	slow := &fakeResearchRunner{fn: func(ctx context.Context, req ReflectionResearchRequest) ReflectionResearchResult {
		cur := active.Add(1)
		for {
			old := maxActive.Load()
			if cur <= old || maxActive.CompareAndSwap(old, cur) {
				break
			}
		}
		time.Sleep(15 * time.Millisecond)
		active.Add(-1)
		return ReflectionResearchResult{Success: true, State: "completed", Text: "<worker_result><summary>ok</summary></worker_result>"}
	}}
	st := NewResearchTool(slow)
	cctx := WithReflectionRunState(context.Background(), NewReflectionRunState(2))
	cec := &ExecuteContext{Ctx: cctx, UserID: "u1"}
	var wg sync.WaitGroup
	var okCount atomic.Int32
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := st.Execute(cec, "run", json.RawMessage(fmt.Sprintf(`{"objective":"job-%d"}`, i)))
			if r.Success {
				okCount.Add(1)
			}
		}(i)
	}
	wg.Wait()
	if okCount.Load() != 2 || maxActive.Load() > 2 {
		t.Errorf("concurrent research ok=%d maxActive=%d want 2/<=2", okCount.Load(), maxActive.Load())
	}
	// 失败但带部分文本：Success true + state=failed envelope（父可继续）
	partial := NewResearchTool(&fakeResearchRunner{fn: func(ctx context.Context, req ReflectionResearchRequest) ReflectionResearchResult {
		return ReflectionResearchResult{Success: false, State: "timeout", Text: "<worker_result state=\"timeout\"><summary>部分</summary></worker_result>"}
	}})
	pec := &ExecuteContext{Ctx: WithReflectionRunState(context.Background(), NewReflectionRunState(1)), UserID: "u1"}
	pres := partial.Execute(pec, "run", json.RawMessage(`{"objective":"x"}`))
	if !pres.Success || !strings.Contains(string(pres.Data), "timeout") {
		t.Errorf("partial research result should be success envelope: %+v", pres)
	}
}

type fakeResearchRunner struct {
	fn func(ctx context.Context, req ReflectionResearchRequest) ReflectionResearchResult
}

func (f *fakeResearchRunner) RunReflectionResearch(ctx context.Context, req ReflectionResearchRequest) ReflectionResearchResult {
	return f.fn(ctx, req)
}

func TestProactiveTool_HiddenReflectionTaskAndRunInvisible(t *testing.T) {
	repo, db := setupHistoryRepo(t)
	now := time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)
	task, err := repo.SetReflectionEnabled(context.Background(), "u1", true, now, "Asia/Shanghai", service.ReflectionInstruction, `{"version":1}`)
	if err != nil || task == nil {
		t.Fatalf("enable reflection: %+v err=%v", task, err)
	}
	run := &model.ProactiveRun{ID: "hidden-run", UserID: "u1", TaskID: task.ID, Trigger: model.ProactiveTriggerReflection, OccurrenceKey: "reflection:hidden-run", ScheduledFor: now, ConfigSnapshotJSON: `{"task_name":"主动发现","instruction":"x","timezone":"Asia/Shanghai","grant":{"version":1},"required_outputs":{},"origin":"reflection"}`, RequiresClient: true, State: model.ProactiveRunDone, MaxAttempts: 1, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now}
	if err := db.Create(run).Error; err != nil {
		t.Fatal(err)
	}
	delivery := &model.ProactiveDelivery{ID: "hidden-delivery", UserID: "u1", TaskID: task.ID, TaskName: "主动发现", RunID: run.ID, Kind: model.ProactiveDeliveryResult, Title: "T", Body: "B", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := db.Create(delivery).Error; err != nil {
		t.Fatal(err)
	}
	reg := NewRegistry()
	pt := NewProactiveTool(repo, reg, ProactiveDefaults{DefaultTimezone: "Asia/Shanghai"}, WithProactiveNow(func() time.Time { return now }))
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "u1", Mode: model.ConvModeWork}
	// list_tasks 不列隐藏任务
	res := pt.Execute(ec, "list_tasks", json.RawMessage(`{}`))
	if !res.Success {
		t.Fatalf("list_tasks failed: %s", res.Error)
	}
	var listOut struct {
		Tasks []map[string]any `json:"tasks"`
		Total int64            `json:"total"`
	}
	_ = json.Unmarshal(res.Data, &listOut)
	if listOut.Total != 0 || len(listOut.Tasks) != 0 {
		t.Errorf("list_tasks leaked hidden task: %+v", listOut)
	}
	// list_runs 不列隐藏 run
	res = pt.Execute(ec, "list_runs", json.RawMessage(`{}`))
	if !res.Success {
		t.Fatalf("list_runs failed: %s", res.Error)
	}
	var runOut struct {
		Runs  []map[string]any `json:"runs"`
		Total int64            `json:"total"`
	}
	_ = json.Unmarshal(res.Data, &runOut)
	if runOut.Total != 0 || len(runOut.Runs) != 0 {
		t.Errorf("list_runs leaked hidden run: %+v", runOut)
	}
	// 所有按 id 操作都等同不存在
	for _, fn := range []string{"get_task", "update_task", "delete_task", "pause_task", "resume_task", "run_now"} {
		args := fmt.Sprintf(`{"task_id":%q}`, task.ID)
		if fn == "update_task" {
			args = fmt.Sprintf(`{"task_id":%q,"name":"hacked"}`, task.ID)
		}
		r := pt.Execute(ec, fn, json.RawMessage(args))
		if r.Success || !strings.Contains(r.Error, "任务不存在") {
			t.Errorf("%s hidden task should look missing, got %+v", fn, r)
		}
	}
	if r := pt.Execute(ec, "get_run", json.RawMessage(`{"run_id":"hidden-run"}`)); r.Success || !strings.Contains(r.Error, "不存在") {
		t.Errorf("get_run hidden should look missing, got %+v", r)
	}
	// 历史工具仍能读到隐藏任务投递（用户可见投递历史）
	hist := NewProactiveHistoryTool(repo, func() time.Time { return now })
	if r := hist.Execute(ec, "list_deliveries", json.RawMessage(`{}`)); !r.Success || !strings.Contains(string(r.Data), "hidden-delivery") {
		t.Errorf("proactive_history should include reflection delivery: %+v", r)
	}
}
