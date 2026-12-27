package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

type ctrlReflectionTool struct {
	name  string
	funcs []tool.FuncSchema
}

func (t *ctrlReflectionTool) Name() string        { return t.name }
func (t *ctrlReflectionTool) Description() string { return "fake " + t.name }
func (t *ctrlReflectionTool) Functions() []tool.FuncSchema {
	return t.funcs
}
func (t *ctrlReflectionTool) ReadOnlyFuncs() map[string]bool { return nil }
func (t *ctrlReflectionTool) Catalog() (tool.CatalogEntry, bool) {
	var names []string
	for _, f := range t.funcs {
		names = append(names, f.Name)
	}
	return tool.CatalogEntry{ShortDesc: "fake " + t.name, Funcs: names}, false
}
func (t *ctrlReflectionTool) Execute(ec *tool.ExecuteContext, funcName string, args json.RawMessage) *tool.Result {
	return &tool.Result{Success: true, Data: json.RawMessage(`{}`)}
}

type ctrlDeadlineLLM struct {
	mu       sync.Mutex
	calls    int
	deadline time.Time
	hasDL    bool
	events   []chan struct{}
}

func (m *ctrlDeadlineLLM) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, fmt.Errorf("not used")
}
func (m *ctrlDeadlineLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	m.mu.Lock()
	m.calls++
	if dl, ok := ctx.Deadline(); ok {
		m.deadline = dl
		m.hasDL = true
	}
	m.mu.Unlock()
	return fakeCtrlFinishSilent(), nil
}
func (m *ctrlDeadlineLLM) ChatWithRawJSON(ctx context.Context, body json.RawMessage) (llm.Message, error) {
	return llm.Message{}, fmt.Errorf("not used")
}
func (m *ctrlDeadlineLLM) BuildSystemPrompt(base string, t []llm.ToolDefinition) string { return base }
func (m *ctrlDeadlineLLM) ModelName() string                                            { return "deadline-fake" }

func fakeCtrlFinishSilent() llm.Message {
	b, _ := json.Marshal(map[string]any{"outcome": "silent", "summary": "no value"})
	return llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
		ID:       "f1",
		Function: llm.ToolCallFunction{Name: "proactive_finish__finish", Arguments: string(b)},
	}}}
}

type reflectionCtrlEnv struct {
	repo   *service.ProactiveRepo
	conv   *service.ConversationRepo
	msg    *service.MessageRepo
	orch   *agent.Orchestrator
	h      *ProactiveHandler
	db     *gorm.DB
	cfg    *config.Config
	now    time.Time
	client llm.LLMClient
	reg    *tool.Registry
}

func setupReflectionCtrl(t *testing.T, client llm.LLMClient) *reflectionCtrlEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "refl-ctrl.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ProactiveTask{}, &model.ProactiveRun{}, &model.ProactiveDelivery{}, &model.Event{}, &model.UserMemory{}); err != nil {
		t.Fatal(err)
	}
	rt := service.NewConversationRuntime()
	convRepo := service.NewConversationRepo(db, rt)
	msgRepo := service.NewMessageRepo(db, rt)
	repo := service.NewProactiveRepo(db)
	eventRepo := service.NewEventRepo(db)
	memRepo := service.NewUserMemoryRepo(db)
	reg := tool.NewRegistry()
	reg.Register(&tool.DatetimeTool{})
	reg.Register(&tool.CalculatorTool{})
	reg.Register(&tool.RawContentTool{})
	reg.Register(&tool.ProactiveFinishTool{})
	reg.Register(&tool.ProactiveHistoryTool{})
	reg.Register(&ctrlReflectionTool{name: "web", funcs: []tool.FuncSchema{{Name: "search"}, {Name: "fetch"}}})
	reg.Register(&ctrlReflectionTool{name: "unified_search", funcs: []tool.FuncSchema{{Name: "semantic_search"}, {Name: "keyword_search"}}})
	reg.HideTool("proactive_history")
	cfg := &config.Config{}
	cfg.Proactive = config.ProactiveConfig{
		CatchUpWindowHours: 24, DefaultDeadlineHours: 6, RunTimeoutSeconds: 30,
		DefaultTimezone: "Asia/Shanghai", MaxIterations: 10, DeliveryTTLDays: 7, ClientRetryDelaySeconds: 30,
		Reflection: config.ProactiveReflectionConfig{
			ClientActiveMinutes: 30, IdleResetSeconds: 180, MinIntervalMinutes: 240,
			MaxEvaluationsPerDay: 2, MaxDeliveriesPerDay: 2, RunTimeoutSeconds: 60,
			MaxIterations: 6, MaxResearchSubagents: 2, ResearchMaxIterations: 4, ResearchTimeoutSeconds: 20,
			FollowUpSoftDays: 7, FollowUpHardDays: 30,
		},
	}
	now := time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)
	orch := agent.New(&agent.OrchestratorConfig{
		FlashClient: client, Registry: reg, MsgRepo: msgRepo, ConvRepo: convRepo,
		WorkerRoleRepo: ctrlRoleStore{}, ProactiveRepo: repo, EventRepo: eventRepo, MemRepo: memRepo,
		ProactiveConfig: cfg.Proactive, ConfirmBroker: agent.NewToolConfirmBroker(), ClientBridge: agent.NewClientToolBridge(),
	})
	reg.Register(tool.NewResearchTool(orch))
	reg.HideTool("research")
	h := NewProactiveHandler(repo, convRepo, orch, cfg).WithProactiveHandlerClock(func() time.Time { return now })
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil && sqlDB != nil {
			_ = sqlDB.Close()
		}
	})
	return &reflectionCtrlEnv{repo: repo, conv: convRepo, msg: msgRepo, orch: orch, h: h, db: db, cfg: cfg, now: now, client: client, reg: reg}
}

func reflectionCtrlEngine(env *reflectionCtrlEnv, user string) *gin.Engine {
	r := gin.New()
	g := r.Group("/api", func(c *gin.Context) { c.Set("user_id", user) })
	g.GET("/proactive/reflection", env.h.GetReflection)
	g.PUT("/proactive/reflection", env.h.PutReflection)
	g.POST("/proactive/reflection/eligible", env.h.ReflectionEligible)
	g.GET("/proactive/pending-run", env.h.PendingRun)
	g.POST("/proactive/runs/:id/execute", env.h.ExecuteRun)
	g.GET("/proactive/pending-deliveries", env.h.PendingDeliveries)
	g.POST("/proactive/deliveries/open", env.h.OpenDeliveries)
	return r
}

func ctrlDoReq(t *testing.T, r *gin.Engine, method, path, contentType string, body []byte, headers map[string]string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func parseRespData(t *testing.T, w *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var payload struct {
		Status string         `json:"status"`
		Data   map[string]any `json:"data"`
		ErrMsg string         `json:"errMsg"`
		Error  string         `json:"error"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response %q: %v", w.Body.String(), err)
	}
	return payload.Data
}

func reflectionCtrlClientTools() []map[string]any {
	out := make([]map[string]any, 0)
	for _, fn := range tool.ProactiveReflectionBrowserFuncs {
		out = append(out, map[string]any{
			"server_name": "browser", "name": fn, "description": fn,
			"parameters": map[string]any{"type": "object", "properties": map[string]any{}},
		})
	}
	return out
}

func TestReflectionHandler_GetPutValidationAndEligible(t *testing.T) {
	env := setupReflectionCtrl(t, &ctrlDeadlineLLM{})
	r := reflectionCtrlEngine(env, "u1")
	// GET 未开启
	w := ctrlDoReq(t, r, "GET", "/api/proactive/reflection", "", nil, nil)
	if w.Code != 200 {
		t.Fatalf("get status=%d body=%s", w.Code, w.Body.String())
	}
	data := parseRespData(t, w)
	if data["enabled"] != false || data["active_seconds"] != float64(1800) || data["idle_reset_seconds"] != float64(180) {
		t.Errorf("get default data wrong: %+v", data)
	}
	// PUT 非法 body：空/未知字段/非 bool/缺失/trailing/非法 JSON
	badBodies := []struct {
		body string
		code int
	}{
		{"", 400},
		{"{}", 400},
		{`{"enabled":"yes"}`, 400},
		{`{"enabled":true,"extra":1}`, 400},
		{`{"enabled":true}{"x":1}`, 400},
		{"not-json", 400},
		{`{"enabled":null}`, 400},
		{`{"enabled":true,"pad":"` + strings.Repeat("x", 1<<20) + `"}`, 413},
	}
	for _, tc := range badBodies {
		w := ctrlDoReq(t, r, "PUT", "/api/proactive/reflection", "application/json", []byte(tc.body), nil)
		if w.Code != tc.code {
			t.Errorf("bad put body %.30q status=%d want %d body=%s", tc.body, w.Code, tc.code, w.Body.String())
		}
	}
	var cnt int64
	env.db.Model(&model.ProactiveTask{}).Where("origin = ?", model.ProactiveOriginReflection).Count(&cnt)
	if cnt != 0 {
		t.Fatalf("bad PUT created tasks: %d", cnt)
	}
	// PUT true 创建隐藏任务
	w = ctrlDoReq(t, r, "PUT", "/api/proactive/reflection", "application/json", []byte(`{"enabled":true}`), nil)
	if w.Code != 200 {
		t.Fatalf("put true status=%d body=%s", w.Code, w.Body.String())
	}
	data = parseRespData(t, w)
	if data["enabled"] != true {
		t.Errorf("put true data=%+v", data)
	}
	var task model.ProactiveTask
	if err := env.db.Where("system_key = ?", "reflection:u1").First(&task).Error; err != nil {
		t.Fatalf("reflection task missing: %v", err)
	}
	if task.Status != model.ProactiveTaskActive || task.Origin != model.ProactiveOriginReflection || task.Name != "主动发现" {
		t.Errorf("task fields wrong: %+v", task)
	}
	// PUT false 暂停；再次 false 幂等
	for i := 0; i < 2; i++ {
		w = ctrlDoReq(t, r, "PUT", "/api/proactive/reflection", "application/json", []byte(`{"enabled":false}`), nil)
		if w.Code != 200 {
			t.Fatalf("put false status=%d", w.Code)
		}
		data = parseRespData(t, w)
		if data["enabled"] != false {
			t.Errorf("put false data=%+v", data)
		}
	}
	// eligible：未开启 → disabled 200
	eligible := func(body string) *httptest.ResponseRecorder {
		return ctrlDoReq(t, r, "POST", "/api/proactive/reflection/eligible", "application/json", []byte(body), nil)
	}
	w = eligible("")
	if w.Code != 200 {
		t.Fatalf("eligible disabled status=%d body=%s", w.Code, w.Body.String())
	}
	data = parseRespData(t, w)
	if data["accepted"] != false || data["reason"] != "disabled" {
		t.Errorf("eligible disabled data=%+v", data)
	}
	// 开启后 accepted；冷却中再次 eligible cooldown 带 next_eligible_at RFC3339
	if w := ctrlDoReq(t, r, "PUT", "/api/proactive/reflection", "application/json", []byte(`{"enabled":true}`), nil); w.Code != 200 {
		t.Fatal("enable failed")
	}
	w = eligible("")
	if w.Code != 200 {
		t.Fatalf("eligible accepted status=%d body=%s", w.Code, w.Body.String())
	}
	data = parseRespData(t, w)
	if data["accepted"] != true || data["reason"] != "accepted" || data["next_eligible_at"] != "2026-12-26T06:00:00Z" {
		t.Errorf("eligible accepted data=%+v", data)
	}
	// 把 run 置 done 后再次 eligible：cooldown + next RFC3339
	env.db.Model(&model.ProactiveRun{}).Where("user_id = ?", "u1").Updates(map[string]any{"state": model.ProactiveRunDone})
	w = eligible("{}")
	data = parseRespData(t, w)
	if data["accepted"] != false || data["reason"] != "cooldown" || data["next_eligible_at"] != "2026-12-26T06:00:00Z" {
		t.Errorf("eligible cooldown data=%+v", data)
	}
	// 非法/多余字段 body → 400 安全文案且无新 run
	for _, body := range []string{`{"active_seconds":1}`, `not-json`, `null`, `{"x":1}`} {
		w = eligible(body)
		if w.Code != 400 {
			t.Errorf("eligible bad body %s status=%d body=%s", body, w.Code, w.Body.String())
		}
	}
	var runCnt int64
	env.db.Model(&model.ProactiveRun{}).Where("user_id = ?", "u1").Count(&runCnt)
	if runCnt != 1 {
		t.Errorf("bad eligible bodies created runs: %d", runCnt)
	}
	// DB 错误：关闭库 → eligible/GET 500 并记录日志
	sqlDB, _ := env.db.DB()
	_ = sqlDB.Close()
	w = eligible("{}")
	if w.Code != 500 {
		t.Errorf("db closed eligible status=%d body=%s", w.Code, w.Body.String())
	}
	w = ctrlDoReq(t, r, "GET", "/api/proactive/reflection", "", nil, nil)
	if w.Code != 500 {
		t.Errorf("db closed get status=%d", w.Code)
	}
}

func TestReflectionHandler_PendingRunCapabilityExecuteHelloOriginTimeout(t *testing.T) {
	client := &ctrlDeadlineLLM{}
	env := setupReflectionCtrl(t, client)
	r := reflectionCtrlEngine(env, "u1")
	now := env.now
	// 开 reflection 并创建一个 reflection pending_client run + 一个普通 pending_client run
	task, err := env.repo.SetReflectionEnabled(context.Background(), "u1", true, now, "Asia/Shanghai", service.ReflectionInstruction, `{"version":1}`)
	if err != nil {
		t.Fatal(err)
	}
	grantJSON, _ := tool.ReflectionPresetGrantJSON()
	task.GrantJSON = grantJSON
	env.db.Model(&model.ProactiveTask{}).Where("id = ?", task.ID).Update("grant_json", grantJSON)
	grant := tool.ReflectionPresetGrant()
	refSnap := model.ProactiveConfigSnapshot{TaskName: "主动发现", Instruction: service.ReflectionInstruction, Timezone: "Asia/Shanghai", Grant: *grant, RequiredOutputs: model.ProactiveRequiredOutputs{}, MaxAttempts: 1, Origin: model.ProactiveOriginReflection}
	refSnapJSON, _ := json.Marshal(&refSnap)
	refRun := &model.ProactiveRun{ID: "ref-ctrl-1", UserID: "u1", TaskID: task.ID, Trigger: model.ProactiveTriggerReflection, OccurrenceKey: "reflection:ref-ctrl-1", ScheduledFor: now.Add(-time.Minute), ConfigSnapshotJSON: string(refSnapJSON), RequiresClient: true, State: model.ProactiveRunPendingClient, MaxAttempts: 1, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now}
	if err := env.db.Create(refRun).Error; err != nil {
		t.Fatal(err)
	}
	ordTask := &model.ProactiveTask{ID: "ord-ctrl", UserID: "u1", Name: "普通任务", Instruction: "x", Status: model.ProactiveTaskActive, Origin: model.ProactiveOriginUser, TriggerKind: model.ProactiveTriggerKindSchedule, ScheduleKind: model.ProactiveScheduleCron, Timezone: "Asia/Shanghai", GrantJSON: `{"version":1}`, RequiredOutputsJSON: "{}", CreatedAt: now, UpdatedAt: now}
	if err := env.db.Create(ordTask).Error; err != nil {
		t.Fatal(err)
	}
	ordSnap := `{"task_name":"普通任务","instruction":"x","schedule_kind":"cron","timezone":"Asia/Shanghai","grant":{"version":1},"required_outputs":{}}`
	ordRun := &model.ProactiveRun{ID: "ord-ctrl-run", UserID: "u1", TaskID: ordTask.ID, Trigger: model.ProactiveTriggerManual, OccurrenceKey: "manual:ord-ctrl-run", ScheduledFor: now, ConfigSnapshotJSON: ordSnap, RequiresClient: false, State: model.ProactiveRunPendingClient, MaxAttempts: 6, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now}
	if err := env.db.Create(ordRun).Error; err != nil {
		t.Fatal(err)
	}
	// pending-run：旧客户端（无 capability）只拿到普通 run
	w := ctrlDoReq(t, r, "GET", "/api/proactive/pending-run", "", nil, nil)
	if w.Code != 200 {
		t.Fatalf("pending-run status=%d", w.Code)
	}
	data := parseRespData(t, w)
	runMap, _ := data["run"].(map[string]any)
	if runMap == nil || runMap["run_id"] != "ord-ctrl-run" {
		t.Errorf("old client pending-run wrong: %+v", data)
	}
	// 带 capability 拿到更早的 reflection run
	w = ctrlDoReq(t, r, "GET", "/api/proactive/pending-run", "", nil, map[string]string{"X-Client-Capabilities": "reflection_v1"})
	data = parseRespData(t, w)
	runMap, _ = data["run"].(map[string]any)
	if runMap == nil || runMap["run_id"] != "ref-ctrl-1" {
		t.Errorf("new client pending-run wrong: %+v", data)
	}
	// ExecuteRun 缺 capability → 409/400 且不 claim
	body, _ := json.Marshal(map[string]any{"client_tools": reflectionCtrlClientTools()})
	w = ctrlDoReq(t, r, "POST", "/api/proactive/runs/ref-ctrl-1/execute", "application/json", body, map[string]string{"Accept": "text/event-stream"})
	if w.Code != http.StatusConflict && w.Code != http.StatusBadRequest {
		t.Errorf("execute without capability status=%d body=%s", w.Code, w.Body.String())
	}
	got, _ := env.repo.FindRunByIDAny(context.Background(), "ref-ctrl-1")
	if got.State != model.ProactiveRunPendingClient || got.AttemptCount != 0 || got.DeadlineAt != nil {
		t.Errorf("execute without capability claimed run: %+v", got)
	}
	// 缺浏览器只读 client_tools → 400 不 claim
	bodyMissing, _ := json.Marshal(map[string]any{"client_tools": []map[string]any{}})
	w = ctrlDoReq(t, r, "POST", "/api/proactive/runs/ref-ctrl-1/execute", "application/json", bodyMissing, map[string]string{
		"Accept": "text/event-stream", "X-Client-Capabilities": "reflection_v1",
	})
	if w.Code != 400 {
		t.Errorf("execute missing client_tools status=%d body=%s", w.Code, w.Body.String())
	}
	got, _ = env.repo.FindRunByIDAny(context.Background(), "ref-ctrl-1")
	if got.State != model.ProactiveRunPendingClient || got.AttemptCount != 0 {
		t.Errorf("missing client_tools claimed run: %+v", got)
	}
	// 带 capability + 完整 client_tools → claim → hello(origin=reflection) → worker silent → done SSE
	w = ctrlDoReq(t, r, "POST", "/api/proactive/runs/ref-ctrl-1/execute", "application/json", body, map[string]string{
		"Accept": "text/event-stream", "X-Client-Capabilities": "reflection_v1",
	})
	if w.Code != 200 {
		t.Fatalf("execute reflection status=%d body=%s", w.Code, w.Body.String())
	}
	bodyText := w.Body.String()
	if !strings.Contains(bodyText, "event: hello") || !strings.Contains(bodyText, `"origin":"reflection"`) {
		t.Errorf("hello missing origin=reflection: %s", bodyText)
	}
	if !strings.Contains(bodyText, "event: done") {
		t.Errorf("done SSE missing: %s", bodyText)
	}
	got, _ = env.repo.FindRunByIDAny(context.Background(), "ref-ctrl-1")
	if got.State != model.ProactiveRunSilent || got.AttemptCount != 1 {
		t.Errorf("reflection execute result wrong: %+v", got)
	}
	// 超时接线：reflection attempt context 使用 reflection.run_timeout_seconds (60s) 而非全局 30s；普通任务用全局 30s
	client.mu.Lock()
	dl, has := client.deadline, client.hasDL
	client.mu.Unlock()
	if !has {
		t.Fatal("llm did not observe ctx deadline")
	}
	// 允许少量执行耗时；reflection 配置 60s 与全局 30s 明显可区分
	if remaining := time.Until(dl); remaining < 45*time.Second || remaining > 61*time.Second {
		t.Errorf("reflection attempt deadline remaining=%v want ~60s", remaining)
	}
	// 普通任务（server? 这里用 client run requires_client false 通过 pending-run? ExecuteRun normal run state pending_client)
	ordRun2 := &model.ProactiveRun{ID: "ord-ctrl-run2", UserID: "u1", TaskID: ordTask.ID, Trigger: model.ProactiveTriggerManual, OccurrenceKey: "manual:ord-ctrl-run2", ScheduledFor: now, ConfigSnapshotJSON: ordSnap, RequiresClient: false, State: model.ProactiveRunPendingClient, MaxAttempts: 6, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now}
	if err := env.db.Create(ordRun2).Error; err != nil {
		t.Fatal(err)
	}
	ordBody, _ := json.Marshal(map[string]any{"client_tools": []map[string]any{}})
	w = ctrlDoReq(t, r, "POST", "/api/proactive/runs/ord-ctrl-run2/execute", "application/json", ordBody, map[string]string{"Accept": "text/event-stream"})
	if w.Code != 200 {
		t.Fatalf("normal execute status=%d body=%s", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"origin":"user"`) {
		t.Errorf("normal hello should have origin=user: %s", w.Body.String())
	}
	client.mu.Lock()
	dl2, has2 := client.deadline, client.hasDL
	client.mu.Unlock()
	if !has2 {
		t.Fatal("normal llm did not observe deadline")
	}
	if remaining := time.Until(dl2); remaining < 20*time.Second || remaining > 31*time.Second {
		t.Errorf("normal attempt deadline remaining=%v want ~30s", remaining)
	}
}

func TestReflectionE2E_EnableEligibleExecuteDeliveryOpen(t *testing.T) {
	toolCall := llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
		ID: "s1", Function: llm.ToolCallFunction{Name: "web__search", Arguments: `{"query":"new fact"}`},
	}}}
	finishArgs := `{"outcome":"done","title":"一个新的发现","card_body":"新发现来了，点开看详情","summary":"找到外部新事实","sources":["https://example.com/news"]}`
	finish := llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
		ID: "f1", Function: llm.ToolCallFunction{Name: "proactive_finish__finish", Arguments: finishArgs},
	}}}
	client := &ctrlProactiveLLM{responses: []llm.Message{toolCall, finish}}
	env := setupReflectionCtrl(t, client)
	r := reflectionCtrlEngine(env, "u1")
	// opt-in
	if w := ctrlDoReq(t, r, "PUT", "/api/proactive/reflection", "application/json", []byte(`{"enabled":true}`), nil); w.Code != 200 {
		t.Fatalf("enable status=%d body=%s", w.Code, w.Body.String())
	}
	// eligible -> accepted
	w := ctrlDoReq(t, r, "POST", "/api/proactive/reflection/eligible", "application/json", []byte(`{}`), nil)
	if w.Code != 200 {
		t.Fatalf("eligible status=%d body=%s", w.Code, w.Body.String())
	}
	data := parseRespData(t, w)
	if data["accepted"] != true || data["reason"] != "accepted" {
		t.Fatalf("eligible not accepted: %+v", data)
	}
	// pending-run with capability
	w = ctrlDoReq(t, r, "GET", "/api/proactive/pending-run", "", nil, map[string]string{"X-Client-Capabilities": "reflection_v1"})
	data = parseRespData(t, w)
	runMap, _ := data["run"].(map[string]any)
	if runMap == nil || runMap["run_id"] == "" {
		t.Fatalf("pending run missing: %+v", data)
	}
	runID, _ := runMap["run_id"].(string)
	// execute SSE with capability
	body, _ := json.Marshal(map[string]any{"client_tools": reflectionCtrlClientTools()})
	w = ctrlDoReq(t, r, "POST", "/api/proactive/runs/"+runID+"/execute", "application/json", body, map[string]string{
		"Accept": "text/event-stream", "X-Client-Capabilities": "reflection_v1",
	})
	if w.Code != 200 {
		t.Fatalf("execute status=%d body=%s", w.Code, w.Body.String())
	}
	sse := w.Body.String()
	if !strings.Contains(sse, "event: hello") || !strings.Contains(sse, `"origin":"reflection"`) || !strings.Contains(sse, "event: done") {
		t.Errorf("execute SSE wrong: %s", sse)
	}
	// pending-deliveries shows result with source; no delivery for silent only
	w = ctrlDoReq(t, r, "GET", "/api/proactive/pending-deliveries", "", nil, nil)
	data = parseRespData(t, w)
	items, _ := data["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("pending deliveries want 1 got %+v", data)
	}
	item, _ := items[0].(map[string]any)
	deliveryID, _ := item["id"].(string)
	if item["title"] != "一个新的发现" || item["task_name"] != "主动发现" || item["body"] != "新发现来了，点开看详情" || strings.Contains(item["body"].(string), "https://example.com/news") {
		t.Errorf("delivery item wrong (card copy without sources): %+v", item)
	}
	// open -> lazy conversation with delivery title, first message includes source
	w = ctrlDoReq(t, r, "POST", "/api/proactive/deliveries/open", "application/json", []byte(fmt.Sprintf(`{"delivery_ids":[%q]}`, deliveryID)), nil)
	if w.Code != 200 {
		t.Fatalf("open status=%d body=%s", w.Code, w.Body.String())
	}
	data = parseRespData(t, w)
	convID, _ := data["conversation_id"].(string)
	if convID == "" {
		t.Fatalf("open missing conversation_id: %+v", data)
	}
	var conv model.Conversation
	if err := env.db.Where("id = ?", convID).First(&conv).Error; err != nil {
		t.Fatal(err)
	}
	if conv.Title != "一个新的发现" {
		t.Errorf("opened conversation title=%q want delivery title", conv.Title)
	}
	var msgs []model.Message
	env.db.Where("conversation_id = ?", convID).Find(&msgs)
	if len(msgs) != 1 || !strings.Contains(msgs[0].Content, "https://example.com/news") {
		t.Errorf("opened conversation messages wrong: %+v", msgs)
	}
	// 不产生写副作用（无写工具/无隐藏任务泄漏）
	var run model.ProactiveRun
	env.db.Where("id = ?", runID).First(&run)
	if run.State != model.ProactiveRunDone || run.FinishedAt == nil {
		t.Errorf("run result wrong: %+v", run)
	}
	// 旧失败回归：只复述（无 sources）→ silent 无 delivery/通知
	client2 := &ctrlProactiveLLM{responses: []llm.Message{{Role: "assistant", ToolCalls: []llm.ToolCall{{
		ID: "f2", Function: llm.ToolCallFunction{Name: "proactive_finish__finish", Arguments: `{"outcome":"done","summary":"重复用户已知信息"}`},
	}}}}}
	env2 := setupReflectionCtrl(t, client2)
	r2 := reflectionCtrlEngine(env2, "u1")
	_ = ctrlDoReq(t, r2, "PUT", "/api/proactive/reflection", "application/json", []byte(`{"enabled":true}`), nil)
	_ = ctrlDoReq(t, r2, "POST", "/api/proactive/reflection/eligible", "application/json", []byte(`{}`), nil)
	w = ctrlDoReq(t, r2, "GET", "/api/proactive/pending-run", "", nil, map[string]string{"X-Client-Capabilities": "reflection_v1"})
	runMap2, _ := parseRespData(t, w)["run"].(map[string]any)
	runID2, _ := runMap2["run_id"].(string)
	w = ctrlDoReq(t, r2, "POST", "/api/proactive/runs/"+runID2+"/execute", "application/json", body, map[string]string{
		"Accept": "text/event-stream", "X-Client-Capabilities": "reflection_v1",
	})
	if w.Code != 200 {
		t.Fatalf("second execute status=%d body=%s", w.Code, w.Body.String())
	}
	var run2 model.ProactiveRun
	env2.db.Where("id = ?", runID2).First(&run2)
	if run2.State != model.ProactiveRunSilent {
		t.Errorf("restatement-only run should silent: %+v", run2)
	}
	w = ctrlDoReq(t, r2, "GET", "/api/proactive/pending-deliveries", "", nil, nil)
	items2, _ := parseRespData(t, w)["items"].([]any)
	if len(items2) != 0 {
		t.Errorf("restatement-only silent created delivery: %+v", items2)
	}
}
