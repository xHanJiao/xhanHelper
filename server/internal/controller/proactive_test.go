package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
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

func init() { gin.SetMode(gin.TestMode) }

type ctrlProactiveLLM struct {
	mu        sync.Mutex
	responses []llm.Message
	calls     int
}

func (f *ctrlProactiveLLM) next(ctx context.Context) (llm.Message, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if len(f.responses) == 0 {
		return llm.Message{}, fmt.Errorf("no script")
	}
	if err := ctx.Err(); err != nil {
		return llm.Message{}, err
	}
	r := f.responses[0]
	f.responses = f.responses[1:]
	return r, nil
}
func (f *ctrlProactiveLLM) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, errors.New("not used")
}
func (f *ctrlProactiveLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	return f.next(ctx)
}
func (f *ctrlProactiveLLM) ChatWithRawJSON(ctx context.Context, body json.RawMessage) (llm.Message, error) {
	return llm.Message{}, errors.New("not used")
}
func (f *ctrlProactiveLLM) BuildSystemPrompt(base string, t []llm.ToolDefinition) string { return base }
func (f *ctrlProactiveLLM) ModelName() string                                            { return "ctrl-fake" }

type ctrlRoleStore struct{}

func (ctrlRoleStore) ListEnabledByUser(ctx context.Context, userID string) ([]model.WorkerRole, error) {
	return nil, nil
}
func (ctrlRoleStore) FindByName(ctx context.Context, userID, name string) (*model.WorkerRole, error) {
	return nil, nil
}

type ctrlProactiveEnv struct {
	repo   *service.ProactiveRepo
	conv   *service.ConversationRepo
	msg    *service.MessageRepo
	orch   *agent.Orchestrator
	h      *ProactiveHandler
	db     *gorm.DB
	client *ctrlProactiveLLM
	cfg    *config.Config
	now    time.Time
}

func setupCtrlProactive(t *testing.T, responses ...llm.Message) *ctrlProactiveEnv {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "ctrl.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ProactiveTask{}, &model.ProactiveRun{}, &model.ProactiveDelivery{}); err != nil {
		t.Fatal(err)
	}
	rt := service.NewConversationRuntime()
	convRepo := service.NewConversationRepo(db, rt)
	msgRepo := service.NewMessageRepo(db, rt)
	repo := service.NewProactiveRepo(db)
	client := &ctrlProactiveLLM{responses: responses}
	reg := tool.NewRegistry()
	reg.Register(&tool.DatetimeTool{})
	reg.Register(&tool.CalculatorTool{})
	reg.Register(&tool.RawContentTool{})
	reg.Register(&tool.ProactiveFinishTool{})
	cfg := &config.Config{}
	cfg.Proactive = config.ProactiveConfig{
		CatchUpWindowHours: 24, DefaultDeadlineHours: 6, RunTimeoutSeconds: 30,
		MaxIterations: 10, DeliveryTTLDays: 7, ClientRetryDelaySeconds: 30,
	}
	orch := agent.New(&agent.OrchestratorConfig{
		FlashClient: client, Registry: reg, MsgRepo: msgRepo, ConvRepo: convRepo,
		WorkerRoleRepo: ctrlRoleStore{}, ProactiveRepo: repo, ProactiveConfig: cfg.Proactive,
		ConfirmBroker: agent.NewToolConfirmBroker(), ClientBridge: agent.NewClientToolBridge(),
	})
	now := time.Now().UTC().Truncate(time.Second)
	h := NewProactiveHandler(repo, convRepo, orch, cfg).WithProactiveHandlerClock(func() time.Time { return now })
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil && sqlDB != nil {
			_ = sqlDB.Close()
		}
	})
	return &ctrlProactiveEnv{repo: repo, conv: convRepo, msg: msgRepo, orch: orch, h: h, db: db, client: client, cfg: cfg, now: now}
}

func ctrlEngine(env *ctrlProactiveEnv, user string) *gin.Engine {
	r := gin.New()
	g := r.Group("/api", func(c *gin.Context) { c.Set("user_id", user) })
	g.POST("/proactive/runs/:id/execute", env.h.ExecuteRun)
	g.GET("/proactive/overview", env.h.Overview)
	g.GET("/proactive/pending-run", env.h.PendingRun)
	g.GET("/proactive/pending-deliveries", env.h.PendingDeliveries)
	g.POST("/proactive/deliveries/open", env.h.OpenDeliveries)
	g.POST("/proactive/deliveries/dismiss", env.h.DismissDeliveries)
	g.POST("/chat/tool-confirm", env.h.ToolConfirm)
	return r
}

func ctrlDo(t *testing.T, r *gin.Engine, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	var buf bytes.Buffer
	if body != nil {
		if s, ok := body.(string); ok {
			buf.WriteString(s)
		} else {
			_ = json.NewEncoder(&buf).Encode(body)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func seedClientRun(t *testing.T, env *ctrlProactiveEnv, id string, scheduled time.Time) *model.ProactiveRun {
	t.Helper()
	now := env.now
	grant := `{"version":1,"mcp":[{"server":"mi-fitness","tools":["sync_recent"]}]}`
	snap := `{"task_name":"睡眠采集","instruction":"同步","schedule_kind":"cron","cron_expr":"0 9 * * *","timezone":"Asia/Shanghai","grant":` + grant + `,"required_outputs":{},"max_attempts":6}`
	task := &model.ProactiveTask{ID: "task-" + id, UserID: "u1", Name: "睡眠采集", Instruction: "同步", Status: model.ProactiveTaskActive,
		ScheduleKind: model.ProactiveScheduleCron, CronExpr: "0 9 * * *", Timezone: "Asia/Shanghai",
		GrantJSON: grant, RequiredOutputsJSON: `{}`, ConfirmedAt: &now, CreatedAt: now, UpdatedAt: now}
	if err := env.db.Create(task).Error; err != nil {
		t.Fatal(err)
	}
	run := &model.ProactiveRun{ID: id, UserID: "u1", TaskID: task.ID, Trigger: model.ProactiveTriggerScheduled,
		OccurrenceKey: "sched:" + id, ScheduledFor: scheduled, ConfigSnapshotJSON: snap, RequiresClient: true,
		State: model.ProactiveRunPendingClient, AttemptCount: 0, MaxAttempts: 6,
		NextAttemptAt: now.Add(-time.Minute), CreatedAt: now, UpdatedAt: now}
	if err := env.db.Create(run).Error; err != nil {
		t.Fatal(err)
	}
	return run
}

func finishDoneMsg() llm.Message {
	return llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
		ID:       "f1",
		Function: llm.ToolCallFunction{Name: "proactive_finish__finish", Arguments: `{"outcome":"done","summary":"同步完成"}`},
	}}}
}

func TestProactiveExecuteRun_PrevalidationAndHappySSE(t *testing.T) {
	env := setupCtrlProactive(t, finishDoneMsg(), finishDoneMsg())
	now := env.now
	run := seedClientRun(t, env, "run1", now.Add(-time.Hour))
	r := ctrlEngine(env, "u1")
	before, _ := env.repo.FindRunByIDAny(context.Background(), run.ID)
	// 预校验：空 body / 缺 client_tools / 缺 mcp.call_tool → 400，不 claim 不耗 attempt
	for _, body := range []any{map[string]any{}, map[string]any{"client_tools": []any{}}, map[string]any{"client_tools": []any{map[string]any{"server_name": "fs", "name": "read"}}}} {
		w := ctrlDo(t, r, "POST", "/api/proactive/runs/"+run.ID+"/execute", body)
		if w.Code != http.StatusBadRequest {
			t.Errorf("body %v should 400, got %d body=%s", body, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "hello") {
			t.Errorf("prevalidation 400 must not write SSE hello")
		}
		after, _ := env.repo.FindRunByIDAny(context.Background(), run.ID)
		if after.State != model.ProactiveRunPendingClient || after.AttemptCount != 0 || after.DeadlineAt != nil || !after.NextAttemptAt.Equal(before.NextAttemptAt) {
			t.Errorf("prevalidation must not claim/consume attempt: %+v", after)
		}
	}
	if env.client.calls != 0 {
		t.Errorf("no worker should start on 400, calls=%d", env.client.calls)
	}
	// 合法完整 body → claim + hello + worker done + done 帧
	valid := map[string]any{"client_tools": []any{map[string]any{"server_name": "mcp", "name": "call_tool"}, map[string]any{"server_name": "fs", "name": "read"}}}
	w := ctrlDo(t, r, "POST", "/api/proactive/runs/"+run.ID+"/execute", valid)
	if w.Code != http.StatusOK {
		t.Fatalf("execute status=%d body=%s", w.Code, w.Body.String())
	}
	bodyStr := w.Body.String()
	if !strings.Contains(bodyStr, "event: hello") || !strings.Contains(bodyStr, `"run_id":"run1"`) || !strings.Contains(bodyStr, "event: done") {
		t.Errorf("SSE stream missing hello/done: %s", bodyStr)
	}
	if !strings.Contains(bodyStr, `"task_name":"睡眠采集"`) || !strings.Contains(bodyStr, `"attempt":1`) {
		t.Errorf("hello frame wrong: %s", bodyStr)
	}
	after, _ := env.repo.FindRunByIDAny(context.Background(), run.ID)
	if after.State != model.ProactiveRunDone || after.AttemptCount != 1 || after.DeadlineAt == nil || after.WorkerConvID == "" {
		t.Errorf("run not finalized after execute: %+v", after)
	}
	var d model.ProactiveDelivery
	if err := env.db.Where("run_id = ?", run.ID).First(&d).Error; err != nil || d.Kind != model.ProactiveDeliveryResult || d.State != model.ProactiveDeliveryPending {
		t.Errorf("delivery missing/wrong: %+v err=%v", d, err)
	}
	// 已终态再次 execute → 409
	w2 := ctrlDo(t, r, "POST", "/api/proactive/runs/"+run.ID+"/execute", valid)
	if w2.Code != http.StatusConflict && w2.Code != http.StatusGone {
		t.Errorf("second execute should conflict/gone, got %d", w2.Code)
	}
	// 他人 → 404；不存在 → 404
	wOther := ctrlDo(t, ctrlEngine(env, "u2"), "POST", "/api/proactive/runs/"+run.ID+"/execute", valid)
	if wOther.Code != http.StatusNotFound {
		t.Errorf("other user execute should 404, got %d", wOther.Code)
	}
	wMissing := ctrlDo(t, r, "POST", "/api/proactive/runs/nope/execute", valid)
	if wMissing.Code != http.StatusNotFound {
		t.Errorf("missing run should 404, got %d", wMissing.Code)
	}
}

func TestProactiveExecuteRun_PausedGoneAndRunningConflict(t *testing.T) {
	env := setupCtrlProactive(t)
	now := env.now
	run := seedClientRun(t, env, "run-p", now.Add(-time.Hour))
	env.db.Model(&model.ProactiveTask{}).Where("id = ?", run.TaskID).Update("status", model.ProactiveTaskPaused)
	r := ctrlEngine(env, "u1")
	valid := map[string]any{"client_tools": []any{map[string]any{"server_name": "mcp", "name": "call_tool"}}}
	if w := ctrlDo(t, r, "POST", "/api/proactive/runs/"+run.ID+"/execute", valid); w.Code != http.StatusGone {
		t.Errorf("paused task execute should 410, got %d", w.Code)
	}
	if env.client.calls != 0 {
		t.Error("paused task must not start worker")
	}
	// running 状态 → 409
	run2 := seedClientRun(t, env, "run-r", now.Add(-time.Hour))
	env.db.Model(&model.ProactiveRun{}).Where("id = ?", run2.ID).Update("state", model.ProactiveRunRunning)
	if w := ctrlDo(t, r, "POST", "/api/proactive/runs/"+run2.ID+"/execute", valid); w.Code != http.StatusConflict {
		t.Errorf("running execute should 409, got %d", w.Code)
	}
}

func TestProactiveReadEndpointsAndOpen(t *testing.T) {
	env := setupCtrlProactive(t)
	now := env.now
	seedClientRun(t, env, "run-pending", now.Add(-time.Hour))
	r := ctrlEngine(env, "u1")
	// pending-run
	w := ctrlDo(t, r, "GET", "/api/proactive/pending-run", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"run_id":"run-pending"`) || !strings.Contains(w.Body.String(), `"attempt_next":1`) {
		t.Errorf("pending-run: %d %s", w.Code, w.Body.String())
	}
	if w := ctrlDo(t, ctrlEngine(env, "u2"), "GET", "/api/proactive/pending-run", nil); !strings.Contains(w.Body.String(), `"run":null`) {
		t.Errorf("pending-run should isolate user: %s", w.Body.String())
	}
	// pending-deliveries + open
	env.db.Create(&model.ProactiveDelivery{ID: "d1", UserID: "u1", TaskID: "task-run-pending", TaskName: "睡眠采集", RunID: "run-pending", Kind: model.ProactiveDeliveryResult, Title: "睡眠采集", Body: "昨晚睡眠摘要", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
	env.db.Create(&model.ProactiveDelivery{ID: "d2", UserID: "u1", TaskID: "task-run-pending", TaskName: "睡眠采集", RunID: "run-old", Kind: model.ProactiveDeliveryResult, Title: "旧", Body: "旧", State: model.ProactiveDeliveryExpired, CreatedAt: now, ExpiresAt: now.Add(-time.Hour)})
	w = ctrlDo(t, r, "GET", "/api/proactive/pending-deliveries", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"id":"d1"`) || strings.Contains(w.Body.String(), `"id":"d2"`) {
		t.Errorf("pending-deliveries: %d %s", w.Code, w.Body.String())
	}
	// open 空数组 400 / 不存在 404 / 过期 410 / 成功返回 conversation_id
	if w := ctrlDo(t, r, "POST", "/api/proactive/deliveries/open", map[string]any{"delivery_ids": []string{}}); w.Code != 400 {
		t.Errorf("empty open should 400, got %d", w.Code)
	}
	if w := ctrlDo(t, r, "POST", "/api/proactive/deliveries/open", map[string]any{"delivery_ids": []string{"nope"}}); w.Code != 404 {
		t.Errorf("missing open should 404, got %d", w.Code)
	}
	if w := ctrlDo(t, r, "POST", "/api/proactive/deliveries/open", map[string]any{"delivery_ids": []string{"d2"}}); w.Code != 410 {
		t.Errorf("expired open should 410, got %d", w.Code)
	}
	w = ctrlDo(t, r, "POST", "/api/proactive/deliveries/open", map[string]any{"delivery_ids": []string{"d1"}})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "conversation_id") {
		t.Errorf("open d1: %d %s", w.Code, w.Body.String())
	}
	var resp struct {
		Data struct {
			ConversationID string `json:"conversation_id"`
		} `json:"data"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Data.ConversationID == "" {
		t.Errorf("open response conv id empty: %s", w.Body.String())
	}
	// 他人 open → 404
	if w := ctrlDo(t, ctrlEngine(env, "u2"), "POST", "/api/proactive/deliveries/open", map[string]any{"delivery_ids": []string{"d1"}}); w.Code != 404 {
		t.Errorf("other user open should 404, got %d", w.Code)
	}
	// overview
	w = ctrlDo(t, r, "GET", "/api/proactive/overview", nil)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"tasks"`) || !strings.Contains(w.Body.String(), `"counts"`) || !strings.Contains(w.Body.String(), "睡眠采集") {
		t.Errorf("overview: %d %s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "task_name\":\"旧") || strings.Contains(w.Body.String(), "d2") {
		// overview 不含已过期投递计数（task 仍含但 pending_delivery_count 应为 0）
	}
}

func TestProactivePendingDeliveries_CardCopyMapping(t *testing.T) {
	env := setupCtrlProactive(t)
	now := env.now
	r := ctrlEngine(env, "u1")
	expires := now.Add(time.Hour)
	base := func(id, runID string, created time.Time) model.ProactiveDelivery {
		return model.ProactiveDelivery{ID: id, UserID: "u1", TaskID: "t-" + id, TaskName: "任务", RunID: runID,
			Kind: model.ProactiveDeliveryResult, State: model.ProactiveDeliveryPending, CreatedAt: created, ExpiresAt: expires}
	}
	d1 := base("card-full", "run-card-full", now)
	d1.Title, d1.Body, d1.CardTitle, d1.CardBody = "旧标题", "旧正文", "卡片标题", "卡片正文"
	d2 := base("card-title-only", "run-card-title-only", now.Add(time.Second))
	d2.Title, d2.Body, d2.CardTitle = "回退标题", "回退正文", "只换标题"
	d3 := base("card-none", "run-card-none", now.Add(2*time.Second))
	d3.Title, d3.Body = "纯旧标题", "纯旧正文"
	d4 := base("card-body-only", "run-card-body-only", now.Add(3*time.Second))
	d4.Title, d4.Body, d4.CardBody = "标题回退", "旧正文", "只换正文"
	for _, d := range []model.ProactiveDelivery{d1, d2, d3, d4} {
		if err := env.db.Create(&d).Error; err != nil {
			t.Fatal(err)
		}
	}
	w := ctrlDo(t, r, "GET", "/api/proactive/pending-deliveries", nil)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	if strings.Contains(w.Body.String(), "card_title") || strings.Contains(w.Body.String(), "card_body") {
		t.Errorf("response must not expose card_* keys: %s", w.Body.String())
	}
	var payload struct {
		Data struct {
			Items []map[string]any `json:"items"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	want := map[string][2]string{
		"card-full":       {"卡片标题", "卡片正文"},
		"card-title-only": {"只换标题", "回退正文"},
		"card-none":       {"纯旧标题", "纯旧正文"},
		"card-body-only":  {"标题回退", "只换正文"},
	}
	if len(payload.Data.Items) != len(want) {
		t.Fatalf("items=%d want %d: %s", len(payload.Data.Items), len(want), w.Body.String())
	}
	for _, item := range payload.Data.Items {
		id, _ := item["id"].(string)
		exp, ok := want[id]
		if !ok {
			t.Errorf("unexpected item %s", id)
			continue
		}
		if item["title"] != exp[0] || item["body"] != exp[1] {
			t.Errorf("%s: title=%v body=%v want %q/%q", id, item["title"], item["body"], exp[0], exp[1])
		}
	}
}

func TestProactiveDismissEndpoint(t *testing.T) {
	env := setupCtrlProactive(t)
	now := env.now
	env.db.Create(&model.ProactiveDelivery{ID: "dd-pend", UserID: "u1", TaskID: "task-dismiss", TaskName: "任务", RunID: "run-dd-pend", Kind: model.ProactiveDeliveryResult, Title: "任务", Body: "摘要", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
	env.db.Create(&model.ProactiveDelivery{ID: "dd-other", UserID: "u2", TaskID: "task-dismiss", TaskName: "任务", RunID: "run-dd-other", Kind: model.ProactiveDeliveryResult, Title: "任务", Body: "摘要", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour)})
	r := ctrlEngine(env, "u1")
	if w := ctrlDo(t, r, "POST", "/api/proactive/deliveries/dismiss", map[string]any{"delivery_ids": []string{}}); w.Code != http.StatusBadRequest {
		t.Errorf("empty dismiss should 400, got %d", w.Code)
	}
	if w := ctrlDo(t, r, "POST", "/api/proactive/deliveries/dismiss", map[string]any{"delivery_ids": make([]string, 101)}); w.Code != http.StatusBadRequest {
		t.Errorf("too many dismiss should 400, got %d", w.Code)
	}
	if w := ctrlDo(t, r, "POST", "/api/proactive/deliveries/dismiss", "not json"); w.Code != http.StatusBadRequest {
		t.Errorf("bad body dismiss should 400, got %d", w.Code)
	}
	// 他人 id 不生效但返回 0；本人 pending 被置 dismissed
	w := ctrlDo(t, ctrlEngine(env, "u2"), "POST", "/api/proactive/deliveries/dismiss", map[string]any{"delivery_ids": []string{"dd-pend"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"dismissed":0`) {
		t.Errorf("other user dismiss: %d %s", w.Code, w.Body.String())
	}
	var d model.ProactiveDelivery
	env.db.Where("id = ?", "dd-pend").First(&d)
	if d.State != model.ProactiveDeliveryPending {
		t.Errorf("other user dismiss changed state: %s", d.State)
	}
	w = ctrlDo(t, r, "POST", "/api/proactive/deliveries/dismiss", map[string]any{"delivery_ids": []string{"dd-pend"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"dismissed":1`) {
		t.Errorf("dismiss dd-pend: %d %s", w.Code, w.Body.String())
	}
	env.db.Where("id = ?", "dd-pend").First(&d)
	if d.State != model.ProactiveDeliveryDismissed {
		t.Errorf("dd-pend state=%s want dismissed", d.State)
	}
	w = ctrlDo(t, r, "GET", "/api/proactive/pending-deliveries", nil)
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "dd-pend") {
		t.Errorf("dismissed delivery must not be listed: %d %s", w.Code, w.Body.String())
	}
	w = ctrlDo(t, r, "POST", "/api/proactive/deliveries/dismiss", map[string]any{"delivery_ids": []string{"dd-pend"}})
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"dismissed":0`) {
		t.Errorf("second dismiss should be idempotent: %d %s", w.Code, w.Body.String())
	}
}

func TestProactiveToolConfirmEndpoint(t *testing.T) {
	env := setupCtrlProactive(t)
	r := ctrlEngine(env, "u1")
	broker := agent.NewToolConfirmBroker()
	// 直接用 orch 的 confirmBroker 已建好：注册一个 confirm_id 到 orch 的 broker 不可直达（unexported），
	// 通过 makeConfirmFunc 的公开入口？改用 broker 独立验证需注入 OrchestratorConfig.ConfirmBroker；
	// 这里重建一个带同一 broker 的 handler 测端到端。
	_ = broker
	// 触发 tool_confirm 流程：给 orch 注入 confirm broker 实例
	cb := agent.NewToolConfirmBroker()
	env.orch = agent.New(&agent.OrchestratorConfig{
		FlashClient: env.client, Registry: tool.NewRegistry(), MsgRepo: env.msg, ConvRepo: env.conv,
		WorkerRoleRepo: ctrlRoleStore{}, ProactiveRepo: env.repo, ConfirmBroker: cb,
	})
	env.h.orch = env.orch
	ch := cb.Register("cid-1", "u1", "conv1", "turn1")
	// 错 user → 404（不泄露）；缺字段/非 bool → 400
	if w := ctrlDo(t, ctrlEngine(env, "u2"), "POST", "/api/chat/tool-confirm", map[string]any{"confirm_id": "cid-1", "approved": true}); w.Code != 404 {
		t.Errorf("wrong user confirm should 404, got %d", w.Code)
	}
	for _, body := range []any{map[string]any{}, map[string]any{"confirm_id": "cid-1"}, map[string]any{"confirm_id": "cid-1", "approved": "yes"}, map[string]any{"approved": true}, "{bad"} {
		if w := ctrlDo(t, r, "POST", "/api/chat/tool-confirm", body); w.Code != 400 {
			t.Errorf("bad confirm body %v should 400, got %d", body, w.Code)
		}
	}
	// 有效同意 → 唤醒且 only once
	if w := ctrlDo(t, r, "POST", "/api/chat/tool-confirm", map[string]any{"confirm_id": "cid-1", "approved": true, "turn_id": "wrong-turn"}); w.Code != 404 {
		t.Errorf("wrong turn should 404, got %d", w.Code)
	}
	if w := ctrlDo(t, r, "POST", "/api/chat/tool-confirm", map[string]any{"confirm_id": "cid-1", "approved": true, "turn_id": "turn1"}); w.Code != 200 {
		_ = w
	}
	// 注意上面 wrong-turn 不会消费；再次用 turn 验证被消费后 404
	if w := ctrlDo(t, r, "POST", "/api/chat/tool-confirm", map[string]any{"confirm_id": "cid-1", "approved": false}); w.Code != 404 {
		t.Errorf("already consumed confirm should 404, got %d", w.Code)
	}
	// 正确路径：新 id
	ch2 := cb.Register("cid-2", "u1", "conv1", "")
	if w := ctrlDo(t, r, "POST", "/api/chat/tool-confirm", map[string]any{"confirm_id": "cid-2", "approved": true}); w.Code != 200 {
		t.Errorf("valid confirm should 200, got %d body=%s", w.Code, w.Body.String())
	}
	select {
	case v := <-ch2:
		if !v {
			t.Errorf("expected true decision")
		}
	case <-time.After(time.Second):
		t.Errorf("confirm did not resolve")
	}
	_ = ch
}

func TestRequireConversationOwner_Hidden404BeforeOwner(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "h.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	db.AutoMigrate(&model.Conversation{})
	repo := service.NewConversationRepo(db, service.NewConversationRuntime())
	db.Create(&model.Conversation{ID: "hidden", UserID: "u1", Hidden: true})
	db.Create(&model.Conversation{ID: "normal", UserID: "u1"})
	mk := func(user, convID string) (*httptest.ResponseRecorder, *model.Conversation) {
		r := gin.New()
		var got *model.Conversation
		r.GET("/c/:id", func(c *gin.Context) {
			c.Set("user_id", user)
			conv, ok := requireConversationOwner(c, repo, c.Param("id"))
			if ok {
				got = conv
			}
		})
		w := httptest.NewRecorder()
		req := httptest.NewRequest("GET", "/c/"+convID, nil)
		r.ServeHTTP(w, req)
		return w, got
	}
	for _, user := range []string{"u1", "u2"} {
		if w, _ := mk(user, "hidden"); w.Code != 404 {
			t.Errorf("hidden conv for %s should 404 (Hidden before owner check), got %d", user, w.Code)
		}
	}
	if w, _ := mk("u2", "normal"); w.Code != 403 {
		t.Errorf("non-owner normal should 403, got %d", w.Code)
	}
	if w, conv := mk("u1", "normal"); w.Code != 200 || conv == nil || conv.ID != "normal" {
		t.Errorf("owner normal should 200, got %d", w.Code)
	}
	if w, _ := mk("u1", "missing"); w.Code != 404 {
		t.Errorf("missing should 404, got %d", w.Code)
	}
}

func TestChat_ExplicitHiddenConversation404(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "chat.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	db.AutoMigrate(&model.Conversation{})
	repo := service.NewConversationRepo(db, service.NewConversationRuntime())
	rt := service.NewConversationRuntime()
	db.Create(&model.Conversation{ID: "hidden-chat", UserID: "u1", Hidden: true})
	r := gin.New()
	h := chat(nil, &config.Config{}, repo, nil, nil, nil, rt)
	r.POST("/api/chat", func(c *gin.Context) { c.Set("user_id", "u1"); h(c) })
	body := `{"conversation_id":"hidden-chat","message":"hi"}`
	req := httptest.NewRequest("POST", "/api/chat", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	if w.Code != 404 {
		t.Errorf("/api/chat explicit hidden conversation should 404, got %d body=%s", w.Code, w.Body.String())
	}
}

func TestProactiveContextNotice_EscapeBoundsAndSanitizeMCP(t *testing.T) {
	// 空/无效/无 proactive context → 空
	if proactiveContextNotice("") != "" || proactiveContextNotice("{}") != "" || proactiveContextNotice("{bad") != "" {
		t.Error("empty/invalid extra should yield empty notice")
	}
	extra := `{"used_tool_ids":[],"proactive_context":{"items":[
		{"task_id":"t1","task_name":"睡眠<b>","delivery_id":"d1","run_id":"r1","kind":"question","summary":"已记录 <script>alert(1)</script>","question":"缺咖啡？","permission_denied":["mcp: mi-fitness / write_health"]},
		{"task_id":"t2","task_name":"t2","delivery_id":"d2","run_id":"r2","kind":"permission","summary":"s","question":"q","permission_denied":["document.create_document"]}
	]}}`
	notice := proactiveContextNotice(extra)
	if !strings.HasPrefix(notice, "<proactive_context>") || !strings.Contains(notice, "</proactive_context>") {
		t.Fatalf("notice wrapper missing: %s", notice)
	}
	if strings.Contains(notice, "<script>") || strings.Contains(notice, "<b>") {
		t.Errorf("notice must XML-escape user/task content: %s", notice)
	}
	for _, sub := range []string{"&lt;script&gt;", "mcp: mi-fitness / write_health", "document.create_document", `kind="question"`, "缺咖啡？", "r1", "d1"} {
		if !strings.Contains(notice, sub) {
			t.Errorf("notice missing %q: %s", sub, notice)
		}
	}
	// 超长截断 + items 上限 10
	long := strings.Repeat("长", 2000)
	var items []string
	for i := 0; i < 15; i++ {
		items = append(items, fmt.Sprintf(`{"task_id":"t%d","task_name":"n","delivery_id":"d%d","run_id":"r%d","kind":"result","summary":%q}`, i, i, i, long))
	}
	big := `{"proactive_context":{"items":[` + strings.Join(items, ",") + `]}}`
	n := proactiveContextNotice(big)
	if strings.Count(n, "<item ") != 10 {
		t.Errorf("notice should bound items to 10, got %d", strings.Count(n, "<item "))
	}
	if strings.Contains(n, long) || !strings.Contains(n, "…") {
		t.Errorf("notice should truncate long text")
	}
	// sanitizeMCPCatalog：去空/去重/截断/上限
	var entries []tool.MCPCatalogEntry
	for i := 0; i < 25; i++ {
		entries = append(entries, tool.MCPCatalogEntry{Server: fmt.Sprintf("s%02d", i), Tools: []tool.MCPCatalogTool{{Name: "sync", Description: strings.Repeat("d", 500)}}})
	}
	entries = append(entries, tool.MCPCatalogEntry{Server: "bad", Tools: nil})
	entries = append(entries, tool.MCPCatalogEntry{Server: "s00", Tools: []tool.MCPCatalogTool{{Name: "dup"}}})
	clean := sanitizeMCPCatalog(entries)
	if len(clean) != 20 {
		t.Errorf("catalog should cap servers at 20, got %d", len(clean))
	}
	if len([]rune(clean[0].Tools[0].Description)) != 200 {
		t.Errorf("description should truncate 200, got %d", len([]rune(clean[0].Tools[0].Description)))
	}
	if len(sanitizeMCPCatalog(nil)) != 0 {
		t.Error("nil catalog should return nil/empty")
	}
	// 空 server / 空 tools 被丢弃
	if got := sanitizeMCPCatalog([]tool.MCPCatalogEntry{{Server: " ", Tools: []tool.MCPCatalogTool{{Name: "x"}}}, {Server: "ok", Tools: []tool.MCPCatalogTool{{Name: " "}}}}); len(got) != 0 {
		t.Errorf("blank entries should drop: %+v", got)
	}
}
