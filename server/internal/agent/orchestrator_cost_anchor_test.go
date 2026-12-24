package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/idgen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

func TestRunReActLoop_TurnAnchorAndScenario(t *testing.T) {
	llmcost.ResetScenarioAnomalyCounts()
	msgRepo := &recordingMsgRepo{}
	o := newFinalRoundTestOrchestrator(msgRepo, &mockConvRepo{})
	client := &mockLLMClient{responses: []mockLLMResponse{
		nativeToolCallResponse(), // 工具调用 → 继续下一轮
		{events: append(makeTextDeltas("完成"), makeDone())},
	}}
	// 上游残留错误场景：runOneRound 必须无条件覆盖为 re_act_loop
	stale := llmcost.WithScenario(context.Background(), llmcost.SubRecordMemory, llmcost.ScenarioSpec{UserID: "stale"})
	events := make(chan *llm.StreamEvent, 256)
	req := &RunRequest{ConversationID: "conv-1", UserID: "user-1", UserMessageContent: "hi"}
	o.flashClient = client
	go o.runReActLoop(stale, events, "sys", nil, nil, req)
	for range events {
	}
	var userMsgID string
	for i := range msgRepo.saved {
		if msgRepo.saved[i].Role == "user" {
			userMsgID = msgRepo.saved[i].ID
		}
	}
	if userMsgID == "" {
		t.Fatal("user message not saved")
	}
	if len(client.callCtxs) < 2 {
		t.Fatalf("expected >=2 LLM calls, got %d", len(client.callCtxs))
	}
	for i, c := range client.callCtxs {
		if c.Anchor != userMsgID {
			t.Errorf("call[%d] anchor = %q, want %q", i, c.Anchor, userMsgID)
		}
		if !c.HasScenario || c.Scenario.Category != llmcost.CategoryMainChat || c.Scenario.SubCategory != llmcost.SubReActLoop {
			t.Errorf("call[%d] scenario = %+v (has=%v), want main_chat/re_act_loop", i, c.Scenario, c.HasScenario)
		}
		if c.Scenario.UserID != "user-1" || c.Scenario.ConvID != "conv-1" {
			t.Errorf("call[%d] scenario user/conv = %+v", i, c.Scenario)
		}
	}
}

func TestVerifyAndMaybeRetry_AnchorAndScenario(t *testing.T) {
	pass := `{"complete":true,"hallucinations":[],"missing_aspects":[],"suggestion":""}`

	t.Run("inherits anchor and overrides scenario", func(t *testing.T) {
		orch, _, cleanup := setupOrchForVerify(t)
		defer cleanup()
		orch.verifyMaxRetries = 2
		mock := &syncMockLLM{responses: []llm.Message{{Content: pass}}}
		orch.flashClient = mock
		ctx := llmcost.WithTurnAnchor(context.Background(), "anchor-verify")
		ctx = llmcost.WithScenario(ctx, llmcost.SubReActLoop, llmcost.ScenarioSpec{UserID: "u1", ConvID: "c1"})
		events := make(chan *llm.StreamEvent, 8)
		orch.verifyAndMaybeRetry(ctx, events, llm.Message{Content: "草稿"},
			&RunRequest{ConversationID: "c1", UserID: "u1"}, "sys", nil, &reactState{})
		if len(mock.scenarios) != 1 {
			t.Fatalf("expected 1 verify call, got %d", len(mock.scenarios))
		}
		sc := mock.scenarios[0]
		if sc.Category != llmcost.CategoryMainChat || sc.SubCategory != llmcost.SubVerify || sc.UserID != "u1" || sc.ConvID != "c1" {
			t.Errorf("verify scenario = %+v", sc)
		}
		if len(mock.anchors) != 1 || mock.anchors[0] != "anchor-verify" {
			t.Errorf("verify anchor = %v, want anchor-verify", mock.anchors)
		}
	})

	t.Run("fallback fills user/conv without scenario or anchor", func(t *testing.T) {
		llmcost.ResetScenarioAnomalyCounts()
		defer llmcost.ResetScenarioAnomalyCounts()
		orch, _, cleanup := setupOrchForVerify(t)
		defer cleanup()
		orch.verifyMaxRetries = 2
		mock := &syncMockLLM{responses: []llm.Message{{Content: pass, Usage: &llm.Usage{PromptTokens: 3, CompletionTokens: 2}}}}
		sink := &captureCostRecorder{ch: make(chan llmcost.UsageRecord, 1)}
		orch.flashClient = llmcost.WrapLLMClient(mock, sink)
		events := make(chan *llm.StreamEvent, 8)
		orch.verifyAndMaybeRetry(context.Background(), events, llm.Message{Content: "草稿"},
			&RunRequest{ConversationID: "c1", UserID: "u1"}, "sys", nil, &reactState{})
		if len(mock.scenarios) != 1 {
			t.Fatalf("expected 1 verify call, got %d", len(mock.scenarios))
		}
		sc := mock.scenarios[0]
		if sc.Category != llmcost.CategoryMainChat || sc.SubCategory != llmcost.SubVerify || sc.UserID != "u1" || sc.ConvID != "c1" {
			t.Errorf("fallback verify scenario = %+v", sc)
		}
		if len(mock.anchors) != 1 || mock.anchors[0] != "" {
			t.Errorf("fallback verify anchor = %v, want empty", mock.anchors)
		}
		var rec llmcost.UsageRecord
		select {
		case rec = <-sink.ch:
		case <-time.After(2 * time.Second):
			t.Fatal("wait record timeout")
		}
		if rec.AnchorMsgID != "" || rec.SubCategory != llmcost.SubVerify {
			t.Errorf("record = %+v, want verify with empty anchor", rec)
		}
		missing, unexpected, unregistered := llmcost.ScenarioAnomalyCounts()
		if missing != 1 || unexpected != 0 || unregistered != 0 {
			t.Errorf("anomaly counts = (%d,%d,%d), want (1,0,0)", missing, unexpected, unregistered)
		}
	})
}

type captureCostRecorder struct {
	ch chan llmcost.UsageRecord
}

func (r *captureCostRecorder) Record(rec llmcost.UsageRecord) {
	r.ch <- rec
}

func TestRecordInline_OverridesScenarioKeepsAnchor(t *testing.T) {
	f := setupRecordLoopIO(t)
	mock := &syncMockLLM{responses: []llm.Message{
		{Content: "旅行"},
		{Content: "无需写入"},
	}}
	d := NewRecordDecisionLoop(f.deps, RecordLoopConfig{NeighborThresh: 0.5}, "inline")
	d.deps.FlashLLM = mock
	ctx := llmcost.WithTurnAnchor(context.Background(), "anchor-rec")
	ctx = llmcost.WithScenario(ctx, llmcost.SubReActLoop, llmcost.ScenarioSpec{UserID: "u1", ConvID: "c1"})
	if _, err := d.RecordInline(ctx, "u1", "c1", "旅行", "计划去杭州", nil); err != nil {
		t.Fatalf("RecordInline: %v", err)
	}
	if len(mock.scenarios) == 0 {
		t.Fatal("expected LLM calls")
	}
	for i := range mock.scenarios {
		sc := mock.scenarios[i]
		if sc.Category != llmcost.CategoryTool || sc.SubCategory != llmcost.SubRecordMemory || sc.UserID != "u1" || sc.ConvID != "c1" {
			t.Errorf("call[%d] scenario = %+v", i, sc)
		}
		if mock.anchors[i] != "anchor-rec" {
			t.Errorf("call[%d] anchor = %q, want anchor-rec", i, mock.anchors[i])
		}
	}
}

func TestRunSubAgent_WorkerInheritsAnchorAndScenario(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	mock := &syncMockLLM{responses: []llm.Message{
		{Content: `<worker_result><summary>调研结论</summary></worker_result>`, Usage: &llm.Usage{PromptTokens: 10, CompletionTokens: 5}},
	}}
	orch := newSubAgentOrchestrator(mock, convRepo, msgRepo)
	runCtx := llmcost.WithTurnAnchor(ctx, "anchor-worker")
	res := orch.RunSubAgent(runCtx, &tool.SubAgentRunOptions{
		Tools: []string{"browser"}, Description: "调研", Objective: "查资料", ParentConvID: "main-1", ClientTools: testClientToolOpts(),
	})
	if !res.Success {
		t.Fatalf("RunSubAgent failed: %+v", res)
	}
	if len(mock.scenarios) == 0 {
		t.Fatal("no LLM calls recorded")
	}
	for i := range mock.scenarios {
		sc := mock.scenarios[i]
		if sc.Category != llmcost.CategoryMainChat || sc.SubCategory != llmcost.SubSubAgentRun || sc.ConvID != res.ConvID || sc.UserID != "u1" {
			t.Errorf("call[%d] scenario = %+v", i, sc)
		}
		if sc.Meta["description"] != "调研" {
			t.Errorf("call[%d] meta description = %v", i, sc.Meta["description"])
		}
		if mock.anchors[i] != "anchor-worker" {
			t.Errorf("call[%d] anchor = %q, want anchor-worker", i, mock.anchors[i])
		}
	}
}

func TestExecuteCompaction_DetachesAnchorAndSetsScenario(t *testing.T) {
	mock := &compactMockLLM{steps: []func(ctx context.Context, req *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("anchor")}, nil
		},
	}}
	o, msgRepo, _, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 20
	seedCompactionConv(t, db, "c-anchor")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	long := strings.Repeat("长内容", 100)
	seedConvMsg(t, msgRepo, "c-anchor", "u1", "user", "旧问题", t0)
	seedConvMsg(t, msgRepo, "c-anchor", "a1", "assistant", long, t0.Add(time.Second))
	seedConvMsg(t, msgRepo, "c-anchor", "u2", "user", "新问题", t0.Add(2*time.Second))
	seedConvMsg(t, msgRepo, "c-anchor", "a2", "assistant", "简短回答", t0.Add(3*time.Second))

	ctx := llmcost.WithTurnAnchor(context.Background(), "anchor-turn")
	ctx = llmcost.WithScenario(ctx, llmcost.SubReActLoop, llmcost.ScenarioSpec{UserID: "u1", ConvID: "c-anchor"})
	if _, err := o.executeCompaction(ctx, compactionJob{
		userID: "u1", conversationID: "c-anchor", triggerMode: model.CompactionTriggerManual,
		systemPrompt: "SYS", client: mock,
	}); err != nil {
		t.Fatalf("executeCompaction: %v", err)
	}
	if len(mock.anchors) != 1 || mock.anchors[0] != "" {
		t.Fatalf("compaction must detach anchor, got %v", mock.anchors)
	}
	if len(mock.ctxs) != 1 || mock.ctxs[0].Category != llmcost.CategoryMainChat || mock.ctxs[0].SubCategory != llmcost.SubCompaction {
		t.Fatalf("compaction scenario mismatch: %+v", mock.ctxs)
	}
	if mock.ctxs[0].UserID != "u1" || mock.ctxs[0].ConvID != "c-anchor" {
		t.Errorf("compaction scenario user/conv = %+v", mock.ctxs[0])
	}
}

func TestGenerateTitle_DetachesAnchorAndSetsScenario(t *testing.T) {
	mock := &syncMockLLM{responses: []llm.Message{{Content: "标题"}}}
	o := &Orchestrator{flashClient: mock}
	ctx := llmcost.WithTurnAnchor(context.Background(), "anchor-title")
	ctx = llmcost.WithScenario(ctx, llmcost.SubReActLoop, llmcost.ScenarioSpec{UserID: "u1", ConvID: "c1"})
	if got := o.GenerateTitle(ctx, "u1", "c1", "用户消息"); got != "标题" {
		t.Fatalf("title = %q", got)
	}
	if len(mock.anchors) != 1 || mock.anchors[0] != "" {
		t.Errorf("title must detach anchor, got %v", mock.anchors)
	}
	sc := mock.scenarios[0]
	if sc.Category != llmcost.CategoryMainChat || sc.SubCategory != llmcost.SubTitle || sc.UserID != "u1" || sc.ConvID != "c1" {
		t.Errorf("title scenario = %+v", sc)
	}
}

func TestAnnotationReply_DetachesAnchor(t *testing.T) {
	idgen.Init(1)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Document{}, &model.DocumentAnnotation{}, &model.DocumentAnnotationReply{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx := context.Background()
	if err := db.Create(&model.Document{ID: "doc-1", UserID: "u1", Title: "T", Content: "正文"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.DocumentAnnotation{ID: "anno-1", UserID: "u1", DocumentID: "doc-1", Quote: "原文", Note: "为什么"}).Error; err != nil {
		t.Fatal(err)
	}
	client := &syncMockLLM{responses: []llm.Message{{Content: "因为如此。"}}}
	replier := NewAnnotationReplier(&AnnotationReplierConfig{
		AnnoRepo:  service.NewDocumentAnnotationRepo(db),
		DocRepo:   service.NewDocumentRepo(db),
		ReplyRepo: service.NewDocumentAnnotationReplyRepo(db),
		Client:    client,
		Registry:  noopRegistry(),
	})
	anchored := llmcost.WithTurnAnchor(ctx, "anchor-anno")
	anchored = llmcost.WithScenario(anchored, llmcost.SubReActLoop, llmcost.ScenarioSpec{UserID: "u1"})
	if _, err := replier.Generate(anchored, "u1", "anno-1", "为什么"); err != nil {
		t.Fatalf("Generate: %v", err)
	}
	if len(client.anchors) != 1 || client.anchors[0] != "" {
		t.Errorf("annotation reply must detach anchor, got %v", client.anchors)
	}
	if len(client.scenarios) != 1 || client.scenarios[0].SubCategory != llmcost.SubAnnotationReply || client.scenarios[0].Category != llmcost.CategoryMainChat {
		t.Errorf("annotation scenario = %+v", client.scenarios)
	}
}
