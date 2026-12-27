package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging/logtest"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

type reflectionAgentEnv struct {
	o       *Orchestrator
	repo    *service.ProactiveRepo
	conv    *service.ConversationRepo
	msg     *service.MessageRepo
	event   *service.EventRepo
	mem     *service.UserMemoryRepo
	db      *gorm.DB
	reg     *tool.Registry
	web     *fakeProactiveServerTool
	unified *fakeProactiveServerTool
	doc     *fakeProactiveServerTool
	now     time.Time
	seq     int
	client  *proactiveScriptLLM
}

func newReflectionAgentEnv(t *testing.T, client *proactiveScriptLLM) *reflectionAgentEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "reflection-agent.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ProactiveTask{}, &model.ProactiveRun{}, &model.ProactiveDelivery{}, &model.Event{}, &model.UserMemory{}); err != nil {
		t.Fatal(err)
	}
	rt := service.NewConversationRuntime()
	convRepo := service.NewConversationRepo(db, rt)
	msgRepo := service.NewMessageRepo(db, rt)
	prepo := service.NewProactiveRepo(db)
	eventRepo := service.NewEventRepo(db)
	memRepo := service.NewUserMemoryRepo(db)
	web := &fakeProactiveServerTool{name: "web", funcs: []tool.FuncSchema{schema("search"), schema("fetch")}, exec: func(fn string, args json.RawMessage) *tool.Result {
		if fn == "search" {
			return &tool.Result{Success: true, Data: json.RawMessage(`{"results":[{"url":"https://example.com/a","title":"A"}]}`)}
		}
		return &tool.Result{Success: true, Data: json.RawMessage(`{"url":"https://example.com/a","content":"外部新事实"}`)}
	}}
	unified := &fakeProactiveServerTool{name: "unified_search", funcs: []tool.FuncSchema{schema("semantic_search"), schema("keyword_search")}, exec: func(fn string, args json.RawMessage) *tool.Result {
		return &tool.Result{Success: true, Data: json.RawMessage(`{"hits":[]}`)}
	}}
	doc := newDocFakeTool("doc-1")
	reg := tool.NewRegistry()
	reg.Register(&tool.DatetimeTool{})
	reg.Register(&tool.CalculatorTool{})
	reg.Register(&tool.RawContentTool{})
	reg.Register(&tool.ProactiveFinishTool{})
	reg.Register(web)
	reg.Register(unified)
	reg.Register(doc)
	reg.Register(&fakeProactiveServerTool{name: "record_memory", funcs: []tool.FuncSchema{schema("record_memory")}})
	reg.Register(&fakeProactiveServerTool{name: "shell", funcs: []tool.FuncSchema{schema("run")}})
	hist := tool.NewProactiveHistoryTool(prepo, func() time.Time { return time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC) })
	reg.Register(hist)
	reg.HideTool("proactive_history")
	cfg := config.ProactiveConfig{
		DefaultTimezone: "Asia/Shanghai", DefaultMaxAttempts: 6, DefaultDeadlineHours: 6, RunTimeoutSeconds: 30,
		MaxIterations: 25, DeliveryTTLDays: 7, ClientRetryDelaySeconds: 30,
		Reflection: config.ProactiveReflectionConfig{
			ClientActiveMinutes: 30, IdleResetSeconds: 180, MinIntervalMinutes: 240,
			MaxEvaluationsPerDay: 2, MaxDeliveriesPerDay: 2, RunTimeoutSeconds: 600,
			MaxIterations: 10, MaxResearchSubagents: 2, ResearchMaxIterations: 4, ResearchTimeoutSeconds: 30,
			FollowUpSoftDays: 7, FollowUpHardDays: 30,
		},
	}
	orch := New(&OrchestratorConfig{
		FlashClient: client, Registry: reg, MsgRepo: msgRepo, ConvRepo: convRepo,
		WorkerRoleRepo: noopWorkerRoleStore{}, ProactiveRepo: prepo, EventRepo: eventRepo, MemRepo: memRepo,
		ProactiveConfig: cfg, ClientBridge: NewClientToolBridge(),
	})
	reg.Register(tool.NewResearchTool(orch))
	reg.HideTool("research")
	now := time.Date(2026, 12, 26, 2, 0, 0, 0, time.UTC)
	t.Cleanup(func() {
		if sqlDB, err := db.DB(); err == nil && sqlDB != nil {
			_ = sqlDB.Close()
		}
	})
	return &reflectionAgentEnv{o: orch, repo: prepo, conv: convRepo, msg: msgRepo, event: eventRepo, mem: memRepo, db: db, reg: reg, web: web, unified: unified, doc: doc, now: now, client: client}
}

func (e *reflectionAgentEnv) clientTools() []ClientTool {
	out := make([]ClientTool, 0, len(tool.ProactiveReflectionBrowserFuncs))
	for _, fn := range tool.ProactiveReflectionBrowserFuncs {
		out = append(out, ClientTool{ServerName: "browser", Name: fn, Description: fn, Parameters: map[string]interface{}{"type": "object", "properties": map[string]interface{}{}}})
	}
	return out
}

func (e *reflectionAgentEnv) seedRun(t *testing.T, userID string) *model.ProactiveRun {
	t.Helper()
	grant := tool.ReflectionPresetGrant()
	grantJSON, err := json.Marshal(grant)
	if err != nil {
		t.Fatal(err)
	}
	task, err := e.repo.EnsureReflectionTask(context.Background(), userID, e.now, "Asia/Shanghai", service.ReflectionInstruction, string(grantJSON))
	if err != nil {
		t.Fatal(err)
	}
	e.seq++
	id := fmt.Sprintf("ref-run-%d", e.seq)
	snap := model.ProactiveConfigSnapshot{
		TaskName: task.Name, Instruction: task.Instruction, Timezone: task.Timezone,
		Grant: *grant, RequiredOutputs: model.ProactiveRequiredOutputs{}, MaxAttempts: 1, Origin: model.ProactiveOriginReflection,
	}
	snapJSON, err := json.Marshal(&snap)
	if err != nil {
		t.Fatal(err)
	}
	started := e.now
	run := &model.ProactiveRun{
		ID: id, UserID: userID, TaskID: task.ID, Trigger: model.ProactiveTriggerReflection,
		OccurrenceKey: "reflection:" + id, ScheduledFor: e.now, ConfigSnapshotJSON: string(snapJSON),
		RequiresClient: true, State: model.ProactiveRunRunning, AttemptCount: 1, MaxAttempts: 1,
		NextAttemptAt: e.now, StartedAt: &started, CreatedAt: e.now, UpdatedAt: e.now,
	}
	if err := e.db.Create(run).Error; err != nil {
		t.Fatal(err)
	}
	return run
}

func (e *reflectionAgentEnv) seedEvent(t *testing.T, userID, id string, memAge time.Duration, deleted bool) {
	t.Helper()
	ev := &model.Event{ID: id, UserID: userID, Name: "事件 " + id, Summary: "事件摘要 " + id, IsDeleted: deleted}
	if err := e.db.Create(ev).Error; err != nil {
		t.Fatal(err)
	}
	updated := e.now.Add(-memAge)
	if err := e.db.Model(&model.Event{}).Where("id = ?", id).UpdateColumns(map[string]any{"updated_at": updated, "created_at": updated}).Error; err != nil {
		t.Fatal(err)
	}
	evID := id
	mem := &model.UserMemory{ID: "mem-" + id, UserID: userID, MemoryKey: "topic-" + id, ContentHash: "h-" + id, MemoryValue: "用户说今天要处理 " + id, Topic: "topic", EventID: &evID}
	if err := e.db.Create(mem).Error; err != nil {
		t.Fatal(err)
	}
	if err := e.db.Model(&model.UserMemory{}).Where("id = ?", mem.ID).UpdateColumn("updated_at", updated).Error; err != nil {
		t.Fatal(err)
	}
}

func (e *reflectionAgentEnv) run(t *testing.T, run *model.ProactiveRun) {
	t.Helper()
	if err := e.o.RunProactiveWorker(context.Background(), run, ProactiveAttemptOptions{ClientTools: e.clientTools(), Now: func() time.Time { return e.now }}); err != nil {
		t.Fatalf("RunProactiveWorker: %v", err)
	}
}

func (e *reflectionAgentEnv) getRun(t *testing.T, id string) *model.ProactiveRun {
	t.Helper()
	r, err := e.repo.FindRunByIDAny(context.Background(), id)
	if err != nil || r == nil {
		t.Fatalf("get run %s: %+v err=%v", id, r, err)
	}
	return r
}

func (e *reflectionAgentEnv) deliveries(t *testing.T, runID string) []model.ProactiveDelivery {
	t.Helper()
	var out []model.ProactiveDelivery
	if err := e.db.Where("run_id = ?", runID).Find(&out).Error; err != nil {
		t.Fatal(err)
	}
	return out
}

func TestReflectionRunner_DoneSourcesSilentRetryFailed(t *testing.T) {
	// 1) done with sources -> delivery result, sources appended
	client := &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("c1", "web__fetch", `{"url":"https://example.com/a"}`),
		fakeFinishCall("f1", map[string]any{
			"outcome": "done", "title": "睡眠新研究", "summary": "发现一项新的外部事实",
			"sources": []string{"https://example.com/a", "https://example.com/a", "https://example.org/b"},
		}),
	}}
	env := newReflectionAgentEnv(t, client)
	run := env.seedRun(t, "u1")
	env.run(t, run)
	got := env.getRun(t, run.ID)
	if got.State != model.ProactiveRunDone || got.Summary != "发现一项新的外部事实" {
		t.Fatalf("done run wrong: %+v", got)
	}
	ds := env.deliveries(t, run.ID)
	if len(ds) != 1 || ds[0].Kind != model.ProactiveDeliveryResult || ds[0].Title != "睡眠新研究" || ds[0].TaskName != "主动发现" {
		t.Fatalf("delivery wrong: %+v", ds)
	}
	if !strings.Contains(ds[0].Body, "来源：\n- https://example.com/a\n- https://example.org/b") {
		t.Errorf("sources not appended/deduped: %s", ds[0].Body)
	}
	// 请求工具面固定且不含写工具
	reqs := client.requests()
	if len(reqs) == 0 {
		t.Fatal("no requests")
	}
	toolNames := map[string]bool{}
	var finishSchema string
	for _, d := range reqs[0].Tools {
		toolNames[d.Name] = true
		if d.Name == "proactive_finish" {
			b, _ := json.Marshal(d.Functions)
			finishSchema = string(b)
		}
	}
	for _, want := range []string{"datetime", "calculator", "raw_content", "web", "unified_search", "proactive_history", "research", "browser", "proactive_finish"} {
		if !toolNames[want] {
			t.Errorf("reflection toolset missing %s: %v", want, toolNames)
		}
	}
	for _, notWant := range []string{"document", "record_memory", "shell", "task", "proactive", "fs", "mcp", "ui", "expose_tools"} {
		if toolNames[notWant] {
			t.Errorf("reflection toolset contains forbidden %s", notWant)
		}
	}
	if !strings.Contains(finishSchema, `"silent"`) || !strings.Contains(finishSchema, `"sources"`) || !strings.Contains(finishSchema, `"follow_up"`) || strings.Contains(finishSchema, `"retry"`) {
		t.Errorf("reflection finish schema in request wrong: %s", finishSchema)
	}
	// 输入 brief 含规则与数据段
	if !strings.Contains(reqs[0].Messages[len(reqs[0].Messages)-1].Content, "<reflection_context>") {
		t.Errorf("brief missing reflection context marker")
	}

	// 2) 缺 sources / 非法 sources / 空白 summary -> silent 无 delivery
	cases := []struct {
		name string
		args map[string]any
		rees string
	}{
		{"missing_sources", map[string]any{"outcome": "done", "summary": "s"}, "missing_sources"},
		{"empty_sources", map[string]any{"outcome": "done", "summary": "s", "sources": []string{" ", ""}}, "missing_sources"},
		{"invalid_scheme", map[string]any{"outcome": "done", "summary": "s", "sources": []string{"ftp://example.com/x"}}, "invalid_sources"},
		{"relative_url", map[string]any{"outcome": "done", "summary": "s", "sources": []string{"/relative"}}, "invalid_sources"},
		{"too_many_sources", map[string]any{"outcome": "done", "summary": "s", "sources": []string{"https://a.com", "https://b.com", "https://c.com", "https://d.com", "https://e.com", "https://f.com"}}, "invalid_sources"},
		{"long_url", map[string]any{"outcome": "done", "summary": "s", "sources": []string{"https://example.com/" + strings.Repeat("a", 2001)}}, "invalid_sources"},
		{"blank_summary", map[string]any{"outcome": "done", "summary": "  ", "sources": []string{"https://example.com"}}, "missing_summary"},
		{"retry", map[string]any{"outcome": "retry", "summary": "x"}, "reflection_no_retry"},
		{"silent", map[string]any{"outcome": "silent", "summary": "没新东西"}, "没新东西"},
		{"silent_no_summary", map[string]any{"outcome": "silent"}, "silent"},
		{"permission_kind", map[string]any{"outcome": "need_user", "summary": "s", "need": map[string]any{"kind": "permission", "question": "q"}}, "kind_not_allowed"},
		{"missing_follow_up", map[string]any{"outcome": "need_user", "summary": "s", "need": map[string]any{"kind": "info", "question": "q"}}, "missing_follow_up"},
		{"missing_event_id", map[string]any{"outcome": "need_user", "summary": "s", "need": map[string]any{"kind": "info", "question": "q"}, "follow_up": map[string]any{"event_id": " "}}, "missing_event_id"},
		{"blank_question", map[string]any{"outcome": "need_user", "summary": "s", "need": map[string]any{"kind": "info", "question": " "}, "follow_up": map[string]any{"event_id": "e"}}, "missing_question"},
		{"invalid_importance", map[string]any{"outcome": "need_user", "summary": "s", "need": map[string]any{"kind": "info", "question": "q"}, "follow_up": map[string]any{"event_id": "e", "importance": "urgent"}}, "invalid_importance"},
		{"high_no_reason", map[string]any{"outcome": "need_user", "summary": "s", "need": map[string]any{"kind": "info", "question": "q"}, "follow_up": map[string]any{"event_id": "e", "importance": "high"}}, "missing_importance_reason"},
	}
	for _, tc := range cases {
		c := &proactiveScriptLLM{responses: []llm.Message{fakeFinishCall("f", tc.args)}}
		e := newReflectionAgentEnv(t, c)
		r := e.seedRun(t, "u1")
		e.run(t, r)
		got := e.getRun(t, r.ID)
		if got.State != model.ProactiveRunSilent || got.Summary != tc.rees || got.Error != "" {
			t.Errorf("%s: run want silent/%s got state=%s summary=%q err=%q", tc.name, tc.rees, got.State, got.Summary, got.Error)
		}
		if ds := e.deliveries(t, r.ID); len(ds) != 0 {
			t.Errorf("%s: silent created delivery %+v", tc.name, ds)
		}
	}

	// 3) failed / unknown outcome / parse invalid
	failedCases := []struct {
		name string
		args map[string]any
		code string
	}{
		{"failed", map[string]any{"outcome": "failed", "error": "接口 500"}, "接口 500"},
		{"failed_blank", map[string]any{"outcome": "failed", "error": " "}, "finish_invalid"},
		{"unknown_outcome", map[string]any{"outcome": "bogus"}, "finish_invalid"},
	}
	for _, tc := range failedCases {
		c := &proactiveScriptLLM{responses: []llm.Message{fakeFinishCall("f", tc.args)}}
		e := newReflectionAgentEnv(t, c)
		r := e.seedRun(t, "u1")
		e.run(t, r)
		got := e.getRun(t, r.ID)
		if got.State != model.ProactiveRunFailed || !strings.Contains(got.Error, tc.code) {
			t.Errorf("%s: want failed/%s got state=%s err=%s", tc.name, tc.code, got.State, got.Error)
		}
		if ds := e.deliveries(t, r.ID); len(ds) != 0 {
			t.Errorf("%s: failed created delivery", tc.name)
		}
		if got.MaxAttempts != 1 || got.State == model.ProactiveRunPendingClient {
			t.Errorf("%s: reflection must not retry", tc.name)
		}
	}

	// 4) 未调用 finish（强制轮纯文本）-> failed finish_not_called，无 delivery
	c4 := &proactiveScriptLLM{responses: []llm.Message{{Content: "只输出文本"}, {Content: "还是不调用"}}}
	e4 := newReflectionAgentEnv(t, c4)
	r4 := e4.seedRun(t, "u1")
	e4.run(t, r4)
	got4 := e4.getRun(t, r4.ID)
	if got4.State != model.ProactiveRunFailed || !strings.Contains(got4.Error, "finish_not_called") {
		t.Errorf("finish_not_called wrong: %+v", got4)
	}
	// 强制收尾轮工具定义必须是 reflection 变体（有 silent/sources/follow_up，无 retry）
	req4 := c4.requests()
	if len(req4) != 2 || len(req4[1].Tools) != 1 || req4[1].Tools[0].Name != "proactive_finish" {
		t.Fatalf("forced round tools wrong: %+v", req4)
	}
	fb, _ := json.Marshal(req4[1].Tools[0].Functions)
	if !strings.Contains(string(fb), `"silent"`) || !strings.Contains(string(fb), `"sources"`) || strings.Contains(string(fb), `"retry"`) {
		t.Errorf("forced round finish schema not reflection variant: %s", fb)
	}
	if len(e4.deliveries(t, r4.ID)) != 0 {
		t.Error("forced no-finish created delivery")
	}
	// 强制轮成功调用 silent -> silent
	c5 := &proactiveScriptLLM{responses: []llm.Message{{Content: "先总结"}, fakeFinishCall("f", map[string]any{"outcome": "silent", "summary": "强制轮判断无价值"})}}
	e5 := newReflectionAgentEnv(t, c5)
	r5 := e5.seedRun(t, "u1")
	e5.run(t, r5)
	got5 := e5.getRun(t, r5.ID)
	if got5.State != model.ProactiveRunSilent || got5.Summary != "强制轮判断无价值" {
		t.Errorf("forced silent wrong: %+v", got5)
	}
}

func TestDecideProactiveReflectionFinish_CardCopy(t *testing.T) {
	now := time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC)
	run := testRunForDecision(now, 1, 6, nil)
	run.Trigger = model.ProactiveTriggerReflection
	snap := testProactiveSnapshot("")
	snap.Origin = model.ProactiveOriginReflection
	// done 带 card_body：Title 保持 ≤100 原值、CardTitle 截 24；来源只进完整 Body
	longTitle := strings.Repeat("标", 100)
	args, _ := json.Marshal(map[string]any{
		"outcome": "done", "title": longTitle, "card_body": "  新研究说\n每天走路 30 分钟更好  ",
		"summary": "完整总结 " + strings.Repeat("长", 300), "sources": []string{"https://example.com/news"},
	})
	dec, res := decideProactiveReflectionFinish(context.Background(), args, run, snap, now, nil, config.ProactiveReflectionConfig{})
	if dec.state != model.ProactiveRunDone || !res.Success {
		t.Fatalf("reflection done with card_body failed: dec=%+v res=%+v", dec, res)
	}
	if dec.deliveryTitle != longTitle || dec.deliveryCardTitle != strings.Repeat("标", 24) {
		t.Errorf("title split wrong: titleLen=%d cardTitle=%q", len([]rune(dec.deliveryTitle)), dec.deliveryCardTitle)
	}
	if dec.deliveryCardBody != "新研究说 每天走路 30 分钟更好" {
		t.Errorf("card body wrong: %q", dec.deliveryCardBody)
	}
	if !strings.Contains(dec.deliveryBody, "https://example.com/news") || strings.Contains(dec.deliveryCardBody, "https://") {
		t.Errorf("sources should only be in full body: cardBody=%q", dec.deliveryCardBody)
	}
	// 缺省 / null / 带 card_title 忽略 / card_body 超长截断
	shortTitleArgs, _ := json.Marshal(map[string]any{"outcome": "done", "title": "睡眠新研究", "summary": "s", "sources": []string{"https://example.com/a"}})
	dec, res = decideProactiveReflectionFinish(context.Background(), shortTitleArgs, run, snap, now, nil, config.ProactiveReflectionConfig{})
	if dec.state != model.ProactiveRunDone || !res.Success || dec.deliveryCardTitle != "睡眠新研究" || dec.deliveryCardBody != "" {
		t.Errorf("missing card_body should not silent: %+v res=%+v", dec, res)
	}
	ignoreTitleArgs, _ := json.Marshal(map[string]any{"outcome": "done", "card_title": "误带的普通标题", "card_body": strings.Repeat("文", 100), "summary": "s", "sources": []string{"https://example.com/a"}})
	dec, res = decideProactiveReflectionFinish(context.Background(), ignoreTitleArgs, run, snap, now, nil, config.ProactiveReflectionConfig{})
	if dec.state != model.ProactiveRunDone || !res.Success || dec.deliveryTitle != "主动发现" || dec.deliveryCardTitle != "主动发现" || dec.deliveryCardBody != strings.Repeat("文", 80) {
		t.Errorf("reflection card_title should be ignored and card_body truncated: %+v res=%+v", dec, res)
	}
	nullArgs, _ := json.Marshal(map[string]any{"outcome": "done", "summary": "s", "sources": []string{"https://example.com/a"}, "card_body": nil})
	dec, res = decideProactiveReflectionFinish(context.Background(), nullArgs, run, snap, now, nil, config.ProactiveReflectionConfig{})
	if dec.state != model.ProactiveRunDone || !res.Success || dec.deliveryCardBody != "" {
		t.Errorf("null card_body should be empty: %+v res=%+v", dec, res)
	}
	// 非字符串类型严格失败
	for _, raw := range []string{
		`{"outcome":"done","summary":"s","sources":["https://example.com/a"],"card_body":123}`,
		`{"outcome":"done","summary":"s","sources":["https://example.com/a"],"card_title":["x"]}`,
	} {
		dec, _ := decideProactiveReflectionFinish(context.Background(), json.RawMessage(raw), run, snap, now, nil, config.ProactiveReflectionConfig{})
		if dec.state != model.ProactiveRunFailed || dec.errCode != "finish_invalid" {
			t.Errorf("non-string %s should fail strict decode: %+v", raw, dec)
		}
	}
	// silent / failed 带合法字符串卡片字段：忽略不判 invalid
	for _, raw := range []string{
		`{"outcome":"silent","summary":"没新东西","card_title":"x","card_body":"y"}`,
		`{"outcome":"failed","error":"boom","card_title":"x","card_body":"y"}`,
	} {
		dec, _ := decideProactiveReflectionFinish(context.Background(), json.RawMessage(raw), run, snap, now, nil, config.ProactiveReflectionConfig{})
		want := model.ProactiveRunSilent
		if strings.Contains(raw, `"failed"`) {
			want = model.ProactiveRunFailed
		}
		if dec.state != want || dec.errCode == "finish_invalid" || dec.deliveryCardTitle != "" || dec.deliveryCardBody != "" {
			t.Errorf("reflection %s should ignore card fields: %+v", raw, dec)
		}
	}
}

func TestReflectionRunner_NeedUserFollowUpWindowAndHistory(t *testing.T) {
	// 近 7 天事件：先查历史（无记录）→ need_user info → 投递 question + ref_key
	client := &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("h1", "proactive_history__list_deliveries", `{}`),
		fakeFinishCall("f1", map[string]any{
			"outcome": "need_user", "title": "上次那个事怎样了", "card_body": "上次的事后来如何？", "summary": "看到你之前提到这件事",
			"need":      map[string]any{"kind": "info", "question": "事件 e-recent：后来结果如何？"},
			"follow_up": map[string]any{"event_id": "e-recent"},
		}),
	}}
	env := newReflectionAgentEnv(t, client)
	env.seedEvent(t, "u1", "e-recent", 2*24*time.Hour, false)
	run := env.seedRun(t, "u1")
	env.run(t, run)
	got := env.getRun(t, run.ID)
	if got.State != model.ProactiveRunNeedUser {
		t.Fatalf("need_user run wrong: %+v", got)
	}
	ds := env.deliveries(t, run.ID)
	if len(ds) != 1 || ds[0].Kind != model.ProactiveDeliveryQuestion || ds[0].Title != "上次那个事怎样了" ||
		ds[0].CardTitle != "上次那个事怎样了" || ds[0].CardBody != "上次的事后来如何？" ||
		ds[0].Question != "事件 e-recent：后来结果如何？" || ds[0].RefKey == nil || *ds[0].RefKey != "follow_up:e-recent" {
		t.Fatalf("question delivery wrong: %+v", ds)
	}
	if !strings.Contains(ds[0].Body, "看到你之前提到这件事\n\n事件 e-recent：后来结果如何？") {
		t.Errorf("question body wrong: %s", ds[0].Body)
	}
	// 同事件第二个 run → silent already_asked（先查历史工具能看到，但硬门也会拒）
	client2 := &proactiveScriptLLM{responses: []llm.Message{
		fakeFinishCall("f2", map[string]any{
			"outcome": "need_user", "summary": "s",
			"need":      map[string]any{"kind": "info", "question": "再问一次"},
			"follow_up": map[string]any{"event_id": "e-recent"},
		}),
	}}
	env.client.responses = client2.responses
	run2 := env.seedRun(t, "u1")
	env.run(t, run2)
	if got2 := env.getRun(t, run2.ID); got2.State != model.ProactiveRunSilent || got2.Summary != "already_asked" {
		t.Errorf("duplicate follow-up should silent already_asked: %+v", got2)
	}
	if len(env.deliveries(t, run2.ID)) != 0 {
		t.Error("duplicate follow-up created delivery")
	}

	// 8 天事件：普通拒（too_old_need_high）；high+理由允许；>30 天 high 拒（too_old）
	env2 := newReflectionAgentEnv(t, &proactiveScriptLLM{})
	env2.seedEvent(t, "u1", "e-mid", 10*24*time.Hour, false)
	env2.seedEvent(t, "u1", "e-old", 31*24*time.Hour, false)
	env2.seedEvent(t, "u1", "e-del", 1*time.Hour, true)
	cases := []struct {
		name   string
		args   map[string]any
		reason string
		state  string
	}{
		{"mid_normal", map[string]any{"outcome": "need_user", "summary": "s", "need": map[string]any{"kind": "info", "question": "q"}, "follow_up": map[string]any{"event_id": "e-mid"}}, "too_old_need_high", model.ProactiveRunSilent},
		{"mid_high_no_reason", map[string]any{"outcome": "need_user", "summary": "s", "need": map[string]any{"kind": "info", "question": "q"}, "follow_up": map[string]any{"event_id": "e-mid", "importance": "high"}}, "missing_importance_reason", model.ProactiveRunSilent},
		{"old_high", map[string]any{"outcome": "need_user", "summary": "s", "need": map[string]any{"kind": "info", "question": "q"}, "follow_up": map[string]any{"event_id": "e-old", "importance": "high", "importance_reason": "重要"}}, "too_old", model.ProactiveRunSilent},
		{"deleted", map[string]any{"outcome": "need_user", "summary": "s", "need": map[string]any{"kind": "info", "question": "q"}, "follow_up": map[string]any{"event_id": "e-del"}}, "event_not_found", model.ProactiveRunSilent},
		{"missing", map[string]any{"outcome": "need_user", "summary": "s", "need": map[string]any{"kind": "info", "question": "q"}, "follow_up": map[string]any{"event_id": "no-such"}}, "event_not_found", model.ProactiveRunSilent},
	}
	for _, tc := range cases {
		env2.client.responses = []llm.Message{fakeFinishCall("f", tc.args)}
		r := env2.seedRun(t, "u1")
		env2.run(t, r)
		got := env2.getRun(t, r.ID)
		if got.State != tc.state || got.Summary != tc.reason {
			t.Errorf("%s: state=%s summary=%q want %s/%s", tc.name, got.State, got.Summary, tc.state, tc.reason)
		}
		if len(env2.deliveries(t, r.ID)) != 0 {
			t.Errorf("%s: silent created delivery", tc.name)
		}
	}
	// mid high+reason 允许
	env2.client.responses = []llm.Message{fakeFinishCall("f", map[string]any{
		"outcome": "need_user", "summary": "s", "need": map[string]any{"kind": "info", "question": "q"},
		"follow_up": map[string]any{"event_id": "e-mid", "importance": "high", "importance_reason": "用户正在等这个结果"},
	})}
	rOK := env2.seedRun(t, "u1")
	env2.run(t, rOK)
	if got := env2.getRun(t, rOK.ID); got.State != model.ProactiveRunNeedUser {
		t.Errorf("mid high+reason should allow: %+v", got)
	}
}

func TestReflectionRunner_ToolGateAndBrief(t *testing.T) {
	// 幻觉写工具/未授权浏览器函数被拒且无副作用；refusal 记录
	client := &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("w1", "document__create_document", `{"title":"x","content":"y"}`),
		fakeToolCall("w2", "record_memory__record_memory", `{"topic":"t","value":"v"}`),
		fakeToolCall("w3", "browser__agent_browser_list_tabs", `{}`),
		fakeToolCall("w4", "browser__agent_browser_click", `{"tabId":"t1","ref":"@e1"}`),
		fakeToolCall("w5", "browser__agent_browser_open", `{"url":"https://example.com","background":false}`),
		fakeToolCall("w6", "browser__agent_browser_get_value", `{"tabId":"t1"}`),
		fakeFinishCall("f1", map[string]any{"outcome": "silent", "summary": "没有价值"}),
	}}
	env := newReflectionAgentEnv(t, client)
	run := env.seedRun(t, "u1")
	env.run(t, run)
	if env.doc.callCount() != 0 {
		t.Errorf("hallucinated document write executed %d", env.doc.callCount())
	}
	if env.reg.Get("record_memory").(*fakeProactiveServerTool).callCount() != 0 {
		t.Error("hallucinated record_memory executed")
	}
	got := env.getRun(t, run.ID)
	if got.State != model.ProactiveRunSilent {
		t.Fatalf("run should silent: %+v", got)
	}
	refs, err := got.ParseRefusals()
	if err != nil || len(refs) < 5 {
		t.Errorf("refusals not recorded: %+v err=%v", refs, err)
	}
	// 工具面中 browser 只含只读子集（无 list_tabs/click/get_value）
	reqs := client.requests()
	var browserDef *llm.ToolDefinition
	for i := range reqs[0].Tools {
		if reqs[0].Tools[i].Name == "browser" {
			browserDef = &reqs[0].Tools[i]
		}
	}
	if browserDef == nil {
		t.Fatal("browser def missing")
	}
	gotNames := map[string]bool{}
	for _, f := range browserDef.Functions {
		gotNames[f.Name] = true
	}
	for _, fn := range tool.ProactiveReflectionBrowserFuncs {
		if !gotNames[fn] {
			t.Errorf("browser def missing allowed %s", fn)
		}
	}
	for _, bad := range []string{"agent_browser_list_tabs", "agent_browser_click", "agent_browser_get_value", "agent_browser_download"} {
		if gotNames[bad] {
			t.Errorf("browser def contains forbidden %s", bad)
		}
	}
	// 请求里没有 grant 之外的 server 函数：web 只 search/fetch，unified_search 只两函数
	for _, d := range reqs[0].Tools {
		if d.Name == "web" && len(d.Functions) != 2 {
			t.Errorf("web funcs wrong: %+v", d.Functions)
		}
		if d.Name == "unified_search" && len(d.Functions) != 2 {
			t.Errorf("unified funcs wrong: %+v", d.Functions)
		}
	}

	// brief: 用户文本 XML 转义 + 规则/hist hint + 有界 ≤6000 + DB 错误返回 error
	env2 := newReflectionAgentEnv(t, &proactiveScriptLLM{})
	ev := &model.Event{ID: "e1", UserID: "u1", Name: "<script>alert(1)</script>", Summary: strings.Repeat("摘", 300)}
	if err := env2.db.Create(ev).Error; err != nil {
		t.Fatal(err)
	}
	mem := &model.UserMemory{ID: "m1", UserID: "u1", MemoryKey: "k", ContentHash: "hash-m1", MemoryValue: "记忆 <b>敏感</b> " + strings.Repeat("长", 300), Topic: "t"}
	if err := env2.db.Create(mem).Error; err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 12; i++ {
		d := &model.ProactiveDelivery{ID: fmt.Sprintf("bd-%d", i), UserID: "u1", TaskID: "t", TaskName: "主动发现", RunID: fmt.Sprintf("br-%d", i), Kind: model.ProactiveDeliveryResult, Title: fmt.Sprintf("旧投递%d", i), Body: "旧正文 " + strings.Repeat("文", 200), State: model.ProactiveDeliveryPending, CreatedAt: env2.now.Add(-time.Duration(i) * time.Hour), ExpiresAt: env2.now.Add(time.Hour)}
		if err := env2.db.Create(d).Error; err != nil {
			t.Fatal(err)
		}
	}
	brief, err := env2.o.buildReflectionBrief(context.Background(), "u1", env2.now, env2.o.reflectionConfig())
	if err != nil {
		t.Fatalf("brief err: %v", err)
	}
	if strings.Contains(brief, "<script>") || strings.Contains(brief, "<b>") || !strings.Contains(brief, "&lt;script&gt;") {
		t.Errorf("brief not escaped: %s", brief[:min(len(brief), 500)])
	}
	if !strings.Contains(brief, "proactive_history") || !strings.Contains(brief, "<data>") {
		t.Errorf("brief missing history hint/data marker")
	}
	if n := len([]rune(brief)); n > 6000 {
		t.Errorf("brief too long: %d runes", n)
	}
	// 缺少必需 repo -> error
	oBad := &Orchestrator{}
	if _, err := oBad.buildReflectionBrief(context.Background(), "u1", env2.now, env2.o.reflectionConfig()); err == nil {
		t.Error("brief without repos should error")
	}
	// 注入 DB 错误（关闭 db）-> error
	sqlDB, _ := env2.db.DB()
	_ = sqlDB.Close()
	if _, err := env2.o.buildReflectionBrief(context.Background(), "u1", env2.now, env2.o.reflectionConfig()); err == nil {
		t.Error("brief with closed db should error")
	}
}

func TestReflectionResearch_FixedToolsetDepthGateAndLimit(t *testing.T) {
	// 父 worker 调 research；子 agent 试图幻觉调用写工具/research 递归被拒；最终返回 worker_result；父 finish done
	client := &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("r1", "research__run", `{"objective":"查一下最新研究","must_return":["事实"]}`),
		fakeToolCall("sub1", "document__create_document", `{"title":"should-not","content":"x"}`),
		fakeToolCall("sub2", "research__run", `{"objective":"递归"}`),
		{Content: `<worker_result><summary>找到新事实</summary><key_facts><item>事实A — https://example.com/a</item></key_facts></worker_result>`},
		fakeFinishCall("pf", map[string]any{"outcome": "done", "summary": "新事实A", "sources": []string{"https://example.com/a"}}),
	}}
	env := newReflectionAgentEnv(t, client)
	run := env.seedRun(t, "u1")
	env.run(t, run)
	got := env.getRun(t, run.ID)
	if got.State != model.ProactiveRunDone {
		t.Fatalf("parent run should done: %+v", got)
	}
	ds := env.deliveries(t, run.ID)
	if len(ds) != 1 || !strings.Contains(ds[0].Body, "https://example.com/a") {
		t.Errorf("parent delivery wrong: %+v", ds)
	}
	if env.doc.callCount() != 0 {
		t.Errorf("research subagent hallucinated write executed %d", env.doc.callCount())
	}
	// 子会话隐藏、ParentID=worker conv、extra subagent_type、消息 IsSubAgent
	var convs []model.Conversation
	if err := env.db.Where("hidden = ? AND parent_id IS NOT NULL", true).Find(&convs).Error; err != nil {
		t.Fatal(err)
	}
	var researchConv *model.Conversation
	for i := range convs {
		var extra model.ConversationExtra
		_ = json.Unmarshal([]byte(convs[i].Extra), &extra)
		if extra.SubAgentType == "reflection_research" {
			researchConv = &convs[i]
		}
	}
	if researchConv == nil || !strings.HasPrefix(researchConv.Title, "主动发现研究 ·") || researchConv.ParentID == nil {
		t.Fatalf("research hidden conv wrong: %+v", researchConv)
	}
	var msgs []model.Message
	env.db.Where("conversation_id = ?", researchConv.ID).Find(&msgs)
	if len(msgs) == 0 {
		t.Error("research conv no messages")
	}
	for _, m := range msgs {
		if !m.IsSubAgent {
			t.Errorf("research message must IsSubAgent: %+v", m)
		}
	}
	// 用户会话列表看不到隐藏会话
	userConvs, total, err := env.conv.ListByUser(context.Background(), "u1", 20, 0)
	if err != nil || total != 0 || len(userConvs) != 0 {
		t.Errorf("hidden conv leaked into user list: total=%d convs=%+v err=%v", total, userConvs, err)
	}
	// 子 agent 请求工具面固定：只 datetime/calculator/raw_content/web/unified_search；无 research/task/finish/history/browser/doc/shell
	reqs := client.requests()
	if len(reqs) < 3 {
		t.Fatalf("expected parent+research requests, got %d", len(reqs))
	}
	subReq := reqs[1]
	allowedTools := map[string]bool{"datetime": true, "calculator": true, "raw_content": true, "web": true, "unified_search": true}
	if len(subReq.Tools) != 5 {
		t.Errorf("research sub tools count=%d want 5: %+v", len(subReq.Tools), subReq.Tools)
	}
	for _, d := range subReq.Tools {
		if !allowedTools[d.Name] {
			t.Errorf("research sub has forbidden tool %s", d.Name)
		}
		if d.Name == "web" && len(d.Functions) != 2 {
			t.Errorf("research web def wrong: %+v", d.Functions)
		}
		if d.Name == "unified_search" && len(d.Functions) != 2 {
			t.Errorf("research unified def wrong: %+v", d.Functions)
		}
	}
	// 子 agent 幻觉工具被拒绝（工具结果含 permission_denied），且没有产生第二个子会话
	subMsgs := reqs[2].Messages
	foundDenied := false
	for _, m := range subMsgs {
		if m.Role == "tool" && strings.Contains(m.Content, "permission_denied") {
			foundDenied = true
		}
	}
	if !foundDenied {
		t.Errorf("research gate should return permission_denied tool results")
	}
	var researchConvCount int64
	env.db.Model(&model.Conversation{}).Where("title LIKE ?", "主动发现研究 ·%").Count(&researchConvCount)
	if researchConvCount != 1 {
		t.Errorf("recursive research created extra conv: %d", researchConvCount)
	}
	// 子 agent 系统提示包含不可写/不可递归规则与 worker_result 契约
	subSystemContains := false
	for _, m := range subReq.Messages {
		if strings.Contains(m.Content, "<research_brief>") {
			subSystemContains = true
		}
	}
	if !subSystemContains {
		t.Error("research brief missing <research_brief>")
	}

	// 单 run 最多 2 次：第三次 research 被拒且不再起子任务
	c2 := &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("a1", "research__run", `{"objective":"一"}`),
		{Content: `<worker_result><summary>r1</summary></worker_result>`},
		fakeToolCall("a2", "research__run", `{"objective":"二"}`),
		{Content: `<worker_result><summary>r2</summary></worker_result>`},
		fakeToolCall("a3", "research__run", `{"objective":"三"}`),
		fakeFinishCall("pf", map[string]any{"outcome": "silent", "summary": "没新价值"}),
	}}
	e2 := newReflectionAgentEnv(t, c2)
	r2 := e2.seedRun(t, "u1")
	e2.run(t, r2)
	req2 := c2.requests()
	if len(req2) != 6 {
		t.Errorf("third research should not start subagent; LLM calls=%d want 6 (parent+2 sub+finish)", len(req2))
	}
	// 第三次的 tool 结果应含上限错误
	limitSeen := false
	for _, m := range req2[5].Messages {
		if m.Role == "tool" && strings.Contains(m.Content, "上限") {
			limitSeen = true
		}
	}
	if !limitSeen {
		t.Errorf("third research limit error not returned to parent")
	}
	var count2 int64
	e2.db.Model(&model.Conversation{}).Where("title LIKE ?", "主动发现研究 ·%").Count(&count2)
	if count2 != 2 {
		t.Errorf("research conv count=%d want 2", count2)
	}

	// max_research_subagents=0：工具不下发，幻觉调用被拒
	maxZeroCfg := e2.o.proactiveCfg
	maxZeroCfg.Reflection.MaxResearchSubagents = 0
	e2.o.proactiveCfg = maxZeroCfg
	c3 := &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("z1", "research__run", `{"objective":"不该跑"}`),
		fakeFinishCall("pf", map[string]any{"outcome": "silent"}),
	}}
	e2.o.flashClient = c3
	r3 := e2.seedRun(t, "u1")
	if err := e2.o.RunProactiveWorker(context.Background(), r3, ProactiveAttemptOptions{ClientTools: e2.clientTools(), Now: func() time.Time { return e2.now }}); err != nil {
		t.Fatal(err)
	}
	req3 := c3.requests()
	if len(req3) != 2 {
		t.Fatalf("max=0 calls=%d", len(req3))
	}
	for _, d := range req3[0].Tools {
		if d.Name == "research" {
			t.Error("max_research_subagents=0 still exposes research tool")
		}
	}
	if got3 := e2.getRun(t, r3.ID); got3.State != model.ProactiveRunSilent {
		t.Errorf("max=0 run should silent: %+v", got3)
	}

	// 子 agent 模型错误/超时：返回失败 envelope；父 worker 继续 finish silent；无自动重试
	c4 := &proactiveScriptLLM{step: func(ctx context.Context, req *llm.ChatRequest, call int) (llm.Message, error) {
		switch call {
		case 1:
			return fakeToolCall("r1", "research__run", `{"objective":"失败研究"}`), nil
		case 2:
			return llm.Message{}, errors.New("sub model down")
		default:
			return fakeFinishCall("pf", map[string]any{"outcome": "silent", "summary": "研究失败后静默"}), nil
		}
	}}
	e4 := newReflectionAgentEnv(t, c4)
	r4 := e4.seedRun(t, "u1")
	e4.run(t, r4)
	if got4 := e4.getRun(t, r4.ID); got4.State != model.ProactiveRunSilent || len(e4.deliveries(t, r4.ID)) != 0 {
		t.Errorf("subagent failure should not break parent silent: %+v", got4)
	}
	if c4.callCount() != 3 {
		t.Errorf("subagent failure call count=%d want 3 (no retry)", c4.callCount())
	}
	var failedConv int64
	e4.db.Model(&model.Conversation{}).Joins("JOIN messages ON messages.conversation_id = conversations.id").
		Where("conversations.title LIKE ? AND messages.is_sub_agent = ?", "主动发现研究 ·%", true).Count(&failedConv)
	if failedConv == 0 {
		t.Error("failed research sub conversation should be kept for troubleshooting")
	}
}

func TestReflectionRunner_DisabledDowngradeAndDisconnectNoRetry(t *testing.T) {
	// 运行中任务被禁用（paused）：finalize 降级 silent 无 delivery
	client := &proactiveScriptLLM{responses: []llm.Message{
		fakeFinishCall("f", map[string]any{"outcome": "done", "summary": "x", "sources": []string{"https://example.com/a"}}),
	}}
	env := newReflectionAgentEnv(t, client)
	run := env.seedRun(t, "u1")
	if _, err := env.repo.SetReflectionEnabled(context.Background(), "u1", false, env.now, "Asia/Shanghai", service.ReflectionInstruction, "{}"); err != nil {
		t.Fatal(err)
	}
	env.run(t, run)
	got := env.getRun(t, run.ID)
	if got.State != model.ProactiveRunSilent || got.Error != "" || len(env.deliveries(t, run.ID)) != 0 {
		t.Errorf("disabled run should downgrade silent: %+v ds=%+v", got, env.deliveries(t, run.ID))
	}

	// 断流（MaxAttempts=1）：不走重试，failed 无 delivery
	c2 := &proactiveScriptLLM{responses: []llm.Message{{Content: "x"}}}
	e2 := newReflectionAgentEnv(t, c2)
	r2 := e2.seedRun(t, "u1")
	if err := e2.o.RunProactiveWorker(context.Background(), r2, ProactiveAttemptOptions{
		ClientTools: e2.clientTools(), Now: func() time.Time { return e2.now },
		ClientDisconnected: func() bool { return true },
	}); err != nil {
		t.Fatal(err)
	}
	got2 := e2.getRun(t, r2.ID)
	if got2.State != model.ProactiveRunFailed || got2.State == model.ProactiveRunPendingClient || len(e2.deliveries(t, r2.ID)) != 0 {
		t.Errorf("disconnect should fail without retry: %+v", got2)
	}
}

func TestReflectionToolsetBuildErrorsAndPolicies(t *testing.T) {
	env := newReflectionAgentEnv(t, &proactiveScriptLLM{})
	// 缺少浏览器所需客户端函数 -> 错
	_, err := buildReflectionToolset(tool.ReflectionPresetGrant(), nil, env.reg, 2)
	if err == nil || !strings.Contains(err.Error(), "客户端") {
		t.Errorf("missing browser client tools should error: %v", err)
	}
	// 缺少 proactive_history -> 错
	reg2 := tool.NewRegistry()
	_, err = buildReflectionToolset(tool.ReflectionPresetGrant(), env.clientTools(), reg2, 2)
	if err == nil {
		t.Error("missing proactive_history should error")
	}
	// maxResearch=0 不下发 research 且不要求注册
	ts, err := buildReflectionToolset(tool.ReflectionPresetGrant(), env.clientTools(), env.reg, 0)
	if err != nil {
		t.Fatalf("max 0 build: %v", err)
	}
	for _, d := range ts.defs {
		if d.Name == "research" {
			t.Error("max=0 should omit research def")
		}
	}
	// 即使 grant 含越权 browser 函数也不下发
	g := tool.ReflectionPresetGrant()
	g.Client["browser"] = append(g.Client["browser"], "agent_browser_list_tabs", "agent_browser_click")
	ts2, err := buildReflectionToolset(g, env.clientTools(), env.reg, 2)
	if err != nil {
		t.Fatalf("build with extra grant: %v", err)
	}
	for _, d := range ts2.defs {
		if d.Name == "browser" {
			for _, f := range d.Functions {
				if f.Name == "agent_browser_list_tabs" || f.Name == "agent_browser_click" {
					t.Errorf("forbidden browser func leaked from grant: %s", f.Name)
				}
			}
		}
		if d.Name == "proactive_finish" {
			if len(d.Functions) != 1 || d.Functions[0].Name != "finish" {
				t.Errorf("finish def wrong: %+v", d)
			}
		}
	}
}

func TestReflectionBriefAndPromptContainAcceptedRiskWording(t *testing.T) {
	prompt := buildReflectionWorkerSystemPrompt(10, 600, 7, 30)
	for _, want := range []string{"问题须引用事件名/事件内容", "importance_reason 须引用用户事实", "sources", "silent", "不要调用 ui.ask_user", "最多 2 次", "card_body"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("reflection system prompt missing %q", want)
		}
	}
	if !strings.Contains(proactiveReflectionForcedFinishPrompt, "proactive_finish") || !strings.Contains(proactiveReflectionForcedFinishPrompt, "silent") || !strings.Contains(proactiveReflectionForcedFinishPrompt, "card_body") {
		t.Errorf("forced prompt missing rules: %s", proactiveReflectionForcedFinishPrompt)
	}
	briefRules := proactiveReflectionBriefRules
	if !strings.Contains(briefRules, "问题须引用事件名/事件内容") || !strings.Contains(briefRules, "importance_reason 须引用用户事实") {
		t.Errorf("brief rules missing wording")
	}
}

func TestReflectionLogsDoNotLeakUserContent(t *testing.T) {
	sentinel := "SENTINEL_SECRET_9382_URL?token=abc"
	client := &proactiveScriptLLM{responses: []llm.Message{
		fakeToolCall("w1", "web__fetch", `{"url":"https://example.com/?token=`+sentinel+`"}`),
		fakeFinishCall("f1", map[string]any{"outcome": "done", "summary": "正文含 " + sentinel, "sources": []string{"https://example.com/?token=" + sentinel}}),
	}}
	env := newReflectionAgentEnv(t, client)
	env.seedEvent(t, "u1", "e-sentinel", 1*time.Hour, false)
	env.seedRun(t, "u1")
	// 注入含哨兵的事件/记忆文本
	env.db.Model(&model.Event{}).Where("id = ?", "e-sentinel").Updates(map[string]any{"name": "事件 " + sentinel, "summary": "摘要 " + sentinel})
	env.db.Model(&model.UserMemory{}).Where("id = ?", "mem-e-sentinel").Update("memory_value", "记忆 "+sentinel)
	posts := logtest.Capture(t)
	run := env.seedRun(t, "u1")
	env.run(t, run)
	got := env.getRun(t, run.ID)
	if got.State != model.ProactiveRunDone {
		t.Fatalf("run should done: %+v", got)
	}
	if ds := env.deliveries(t, run.ID); len(ds) != 1 || !strings.Contains(ds[0].Body, sentinel) {
		t.Fatalf("delivery should include body/source: %+v", ds)
	}
	if strings.Contains(posts.String(), sentinel) {
		t.Errorf("logs leaked user/web content sentinel: %s", posts.String())
	}
	// 静默分支也不得把模型 silent summary 写进日志
	c2 := &proactiveScriptLLM{responses: []llm.Message{fakeFinishCall("f2", map[string]any{"outcome": "silent", "summary": sentinel})}}
	env.client = c2
	env.o.flashClient = c2
	posts.Reset()
	run2 := env.seedRun(t, "u1")
	env.run(t, run2)
	if got2 := env.getRun(t, run2.ID); got2.State != model.ProactiveRunSilent {
		t.Fatalf("run2 should silent: %+v", got2)
	}
	if strings.Contains(posts.String(), sentinel) {
		t.Errorf("silent logs leaked model summary sentinel: %s", posts.String())
	}
	// 校验失败 reason code 仍记日志（可排障，且不含正文）
	c3 := &proactiveScriptLLM{responses: []llm.Message{fakeFinishCall("f3", map[string]any{"outcome": "done", "summary": sentinel})}}
	env.client = c3
	env.o.flashClient = c3
	posts.Reset()
	run3 := env.seedRun(t, "u1")
	env.run(t, run3)
	if got3 := env.getRun(t, run3.ID); got3.State != model.ProactiveRunSilent || got3.Summary != "missing_sources" {
		t.Fatalf("run3 should silent missing_sources: %+v", got3)
	}
	if !strings.Contains(posts.String(), "missing_sources") || strings.Contains(posts.String(), sentinel) {
		t.Errorf("validation reason log wrong/leaky: %s", posts.String())
	}
}

func TestReflectionRunner_FailureBranchesAndRecover(t *testing.T) {
	// toolset 构建失败（缺客户端工具）→ failed client_tools_missing，无 delivery
	client := &proactiveScriptLLM{responses: []llm.Message{{Content: "x"}}}
	env := newReflectionAgentEnv(t, client)
	run := env.seedRun(t, "u1")
	if err := env.o.RunProactiveWorker(context.Background(), run, ProactiveAttemptOptions{Now: func() time.Time { return env.now }}); err != nil {
		t.Fatal(err)
	}
	got := env.getRun(t, run.ID)
	if got.State != model.ProactiveRunFailed || !strings.Contains(got.Error, "client_tools_missing") || len(env.deliveries(t, run.ID)) != 0 {
		t.Errorf("missing client tools should fail without delivery: %+v", got)
	}
	// brief 构建失败（事件表被删）→ failed reflection_context_failed，无 delivery
	env2 := newReflectionAgentEnv(t, &proactiveScriptLLM{responses: []llm.Message{{Content: "x"}}})
	run2 := env2.seedRun(t, "u1")
	if err := env2.db.Migrator().DropTable(&model.Event{}); err != nil {
		t.Fatal(err)
	}
	if err := env2.o.RunProactiveWorker(context.Background(), run2, ProactiveAttemptOptions{ClientTools: env2.clientTools(), Now: func() time.Time { return env2.now }}); err != nil {
		t.Fatalf("brief failure worker err=%v", err)
	}
	got2 := env2.getRun(t, run2.ID)
	if got2.State != model.ProactiveRunFailed || !strings.Contains(got2.Error, "reflection_context_failed") || len(env2.deliveries(t, run2.ID)) != 0 {
		t.Errorf("brief failure should failed without delivery: %+v", got2)
	}
	// research panic 被 recover 转为失败结果（不向上 panic）
	env3 := newReflectionAgentEnv(t, &proactiveScriptLLM{})
	env3.o.subConvRepo = nil
	res := env3.o.RunReflectionResearch(context.Background(), tool.ReflectionResearchRequest{UserID: "u1", ParentConvID: "p", Objective: "x"})
	if res.Success || res.State != "failed" || res.Text == "" {
		t.Errorf("research panic should recover to failed result: %+v", res)
	}
	// 缺 userID 直接失败
	res2 := env3.o.RunReflectionResearch(context.Background(), tool.ReflectionResearchRequest{Objective: "x"})
	if res2.Success || res2.State != "failed" {
		t.Errorf("research missing user should fail: %+v", res2)
	}
	// registry 为空时 research 工具面构建失败 → failed 结果（不 panic）
	env4 := newReflectionAgentEnv(t, &proactiveScriptLLM{})
	env4.o.registry = nil
	res3 := env4.o.RunReflectionResearch(context.Background(), tool.ReflectionResearchRequest{UserID: "u1", ParentConvID: "p", Objective: "x"})
	if res3.Success || res3.State != "failed" {
		t.Errorf("research nil registry should fail: %+v", res3)
	}
	// 子会话创建失败（父 conv repo 指向关闭 db）→ failed 结果
	env5 := newReflectionAgentEnv(t, &proactiveScriptLLM{})
	sqlDB5, _ := env5.db.DB()
	_ = sqlDB5.Close()
	res4 := env5.o.RunReflectionResearch(context.Background(), tool.ReflectionResearchRequest{UserID: "u1", ParentConvID: "p", Objective: "x"})
	if res4.Success || res4.State != "failed" {
		t.Errorf("research conv create failure should fail: %+v", res4)
	}
}
