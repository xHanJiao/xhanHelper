package agent

// 本文件补齐 orchestrator 拆分后各文件的剩余可达分支：
// 纯函数边界、错误降级路径、窗口/曝光/落库分支。只钉行为，不追求为不可达的
// json.Marshal 错误硬造输入（见交付说明）。

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/activity"
	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// —— 可注入错误的 fakes ——

type covMsgRepo struct {
	createErr     error
	artifactsErr  error
	imageCardsErr error
	created       []model.Message
	artifacts     map[string]string
	imageCards    map[string]string
}

func (m *covMsgRepo) Create(ctx context.Context, msg *model.Message) error {
	if m.createErr != nil {
		return m.createErr
	}
	m.created = append(m.created, *msg)
	return nil
}

func (m *covMsgRepo) SetArtifactsJSON(ctx context.Context, msgID, artifactsJSON string) error {
	if m.artifactsErr != nil {
		return m.artifactsErr
	}
	if m.artifacts == nil {
		m.artifacts = map[string]string{}
	}
	m.artifacts[msgID] = artifactsJSON
	return nil
}

func (m *covMsgRepo) SetImageCardsJSON(ctx context.Context, msgID, cardsJSON string) error {
	if m.imageCardsErr != nil {
		return m.imageCardsErr
	}
	if m.imageCards == nil {
		m.imageCards = map[string]string{}
	}
	m.imageCards[msgID] = cardsJSON
	return nil
}

type covConvRepo struct {
	mockConvRepo
	touchErr    error
	getExtraErr error
	updateErr   error
	updateCalls int
	touched     chan struct{}
}

func (m *covConvRepo) Touch(ctx context.Context, id string) error {
	if m.touched != nil {
		close(m.touched)
	}
	return m.touchErr
}

func (m *covConvRepo) GetExtra(ctx context.Context, convID string) (*model.ConversationExtra, error) {
	if m.getExtraErr != nil {
		return nil, m.getExtraErr
	}
	return m.mockConvRepo.GetExtra(ctx, convID)
}

func (m *covConvRepo) UpdateExtraField(ctx context.Context, convID string, fn func(extra *model.ConversationExtra)) error {
	m.updateCalls++
	if m.updateErr != nil {
		return m.updateErr
	}
	return m.mockConvRepo.UpdateExtraField(ctx, convID, fn)
}

// covTool — 按函数名分派的测试工具，可注入 panic。
type covTool struct {
	name string
	fns  map[string]func(ec *tool.ExecuteContext, args json.RawMessage) *tool.Result
}

func (m *covTool) Name() string                   { return m.name }
func (m *covTool) Description() string            { return "cov tool " + m.name }
func (m *covTool) ReadOnlyFuncs() map[string]bool { return nil }
func (m *covTool) Functions() []tool.FuncSchema {
	out := make([]tool.FuncSchema, 0, len(m.fns))
	for name := range m.fns {
		out = append(out, tool.FuncSchema{Name: name})
	}
	return out
}

func (m *covTool) Execute(ec *tool.ExecuteContext, funcName string, args json.RawMessage) *tool.Result {
	fn := m.fns[funcName]
	if fn == nil {
		return &tool.Result{Success: false, Error: "unknown func"}
	}
	return fn(ec, args)
}

func covSummaryEnv(t *testing.T) (*Orchestrator, *service.ConversationSummaryRepo, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Embedding{}, &model.ConversationSummary{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	o := &Orchestrator{
		embedder:      testEmbeddingServer(t, false),
		vectorStore:   NewVectorStore(),
		embeddingRepo: service.NewEmbeddingRepo(db),
	}
	return o, service.NewConversationSummaryRepo(db), db
}

// —— orchestrator.go ——

func TestNew_PanicsWhenDebugPersistJSONWithoutSink(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("DebugPersistJSON 开启但 sink 为 nil 必须 panic（接线 bug）")
		}
	}()
	New(&OrchestratorConfig{DebugPersistJSON: true})
}

func TestOrchestrator_SendEventDropsWhenChannelFull(t *testing.T) {
	ch := make(chan *llm.StreamEvent, 1)
	ch <- &llm.StreamEvent{Type: "fill"}
	done := make(chan struct{})
	go func() {
		(&Orchestrator{}).sendEvent(ch, &llm.StreamEvent{Type: "dropped"})
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("sendEvent 在满 channel 上必须非阻塞丢弃")
	}
	if got := <-ch; got.Type != "fill" {
		t.Fatalf("不应覆盖已有事件, got %q", got.Type)
	}
}

func TestOrchestrator_StreamTextChunksCancelledDuringDelay(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch := make(chan *llm.StreamEvent, 16)
	go func() {
		time.Sleep(10 * time.Millisecond)
		cancel()
	}()
	(&Orchestrator{}).streamTextChunks(ctx, ch, "123456789")
	// 首块发出后进入 30ms 延时，取消应立即返回；不要求后续块齐全。
	if len(ch) == 0 {
		t.Fatal("取消前应至少发出首块")
	}
}

// covRecordingEmbedder — 记录每次送进 embedding 的原文，用于钉住 raw fallback 口径。
func covRecordingEmbedder(t *testing.T, got *[]string) *llm.Embedder {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Input []struct {
				Text string `json:"text"`
			} `json:"input"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode embedding request: %v", err)
		}
		if len(body.Input) > 0 {
			*got = append(*got, body.Input[0].Text)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"embedding": []float64{1, 0}},
		})
	}))
	t.Cleanup(srv.Close)
	return llm.NewEmbedder("key", srv.URL, "test")
}

func TestOrchestrator_RunEmbedsRawMessageAndRetrieves(t *testing.T) {
	cases := []struct {
		name    string
		raw     string
		content string
		want    string
	}{
		{"raw message", "用户原话", "整理后口径", "用户原话"},
		{"fallback to content", "", "整理后口径", "整理后口径"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var embedded []string
			o := &Orchestrator{
				flashClient:         &mockLLMClient{responses: []mockLLMResponse{{events: append(makeTextDeltas("ok"), makeDone())}}},
				contextFormatter:    &mockFormatter{},
				systemPromptBuilder: &mockPromptBuilder{result: &promptbuilder.BuildResult{Prompt: "sys"}},
				embedder:            covRecordingEmbedder(t, &embedded),
				contextRetriever:    ctxflow.NewContextRetriever(nil, nil),
				msgRepo:             &mockMsgRepo{},
				convRepo:            &mockConvRepo{},
				registry:            tool.NewRegistry(),
			}
			req := &RunRequest{
				ConversationID:     "conv",
				UserID:             "user",
				UserMessageContent: tc.content,
				RawUserMessage:     tc.raw,
			}
			events, err := o.Run(context.Background(), req)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			for range events {
			}
			if len(embedded) != 1 || embedded[0] != tc.want {
				t.Fatalf("embedding 输入 = %v, want [%q]", embedded, tc.want)
			}
		})
	}
}

// —— orchestrator_context.go ——

func TestOrchestrator_EventZonePacketsDegrades(t *testing.T) {
	req := &RunRequest{UserID: "u1", RawUserMessage: "继续"}

	lister := &stubEventLister{pkts: []retrieval.ContextPacket{listedEventPacket()}}
	o := &Orchestrator{eventLister: lister}
	// trace 里有其他 provider 但没 event provider：跳过 continue 后走 lister。
	other := &ctxflow.RetrieveResult{Trace: &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{{Name: "memory"}}}}
	if got := o.eventZonePackets(context.Background(), req, other); len(got) != 1 || lister.calls != 1 {
		t.Fatalf("无 event provider 时应回退 lister, got %+v", got)
	}

	// lister 报错：降级 nil。
	o.eventLister = &stubEventLister{err: errors.New("db down")}
	if got := o.eventZonePackets(context.Background(), req, nil); got != nil {
		t.Fatalf("lister 报错应降级 nil, got %+v", got)
	}

	// lister 未配置：降级 nil。
	o.eventLister = nil
	if got := o.eventZonePackets(context.Background(), req, nil); got != nil {
		t.Fatalf("lister 为 nil 应降级 nil, got %+v", got)
	}
}

func TestOrchestrator_PrepareUserMsgWindowFields(t *testing.T) {
	o := &Orchestrator{}
	msg := o.prepareUserMsg(&RunRequest{
		ConversationID: "c", UserID: "u", UserMessageContent: "hi",
		Window: WindowResult{Size: 5, IsNewSession: true},
	})
	if GetWindowSize(msg) != 5 {
		t.Fatalf("window size = %d", GetWindowSize(msg))
	}
	if got := GetSessionStart(msg); got != msg.ID {
		t.Fatalf("新 session 起点应为当前消息 id, got %q", got)
	}

	msg = o.prepareUserMsg(&RunRequest{
		ConversationID: "c", UserID: "u", UserMessageContent: "hi",
		Window: WindowResult{SessionStartMsgID: "start-1"},
	})
	if got := GetSessionStart(msg); got != "start-1" {
		t.Fatalf("应沿用小 session 起点, got %q", got)
	}
}

func TestOrchestrator_MkUserMsgKeepsOriginalAndImages(t *testing.T) {
	msg := mkUserMsg(&RunRequest{
		ConversationID: "c", UserID: "u", UserMessageContent: "整理后的输入",
		RawUserMessage: "用户原话", UserImageIDs: []string{"img1"},
	})
	if msg.OriginalContent == nil || *msg.OriginalContent != "用户原话" {
		t.Fatalf("原文应保留, got %+v", msg.OriginalContent)
	}
	ids := GetImageIDs(msg)
	if len(ids) != 1 || ids[0] != "img1" {
		t.Fatalf("图片 id 未写入: %+v", ids)
	}
}

func TestBuildRecentUserPackets_RoleDefaultAndOriginalText(t *testing.T) {
	orig := "原始输入"
	msgs := []model.Message{{ID: "m1", Role: "", Content: "整理后", OriginalContent: &orig, CreatedAt: time.Now()}}
	pkts := buildRecentUserPackets(msgs)
	if len(pkts) != 1 || pkts[0].Text != orig {
		t.Fatalf("应优先取 OriginalContent, got %+v", pkts)
	}
	meta, ok := pkts[0].Meta.(retrieval.RecentMeta)
	if !ok || meta.Role != "user" {
		t.Fatalf("空 role 应回退 user, got %+v", pkts[0].Meta)
	}
}

func TestOrchestrator_BuildSummaryPacketsBranches(t *testing.T) {
	req := &RunRequest{UserID: "u1", ConversationID: "c1"}

	if got := (&Orchestrator{}).buildSummaryPackets(context.Background(), req); got != nil {
		t.Fatalf("summaryRepo 为 nil 应降级 nil, got %+v", got)
	}

	o, repo, _ := covSummaryEnv(t)
	o.summaryRepo = repo
	if got := o.buildSummaryPackets(context.Background(), req); got != nil {
		t.Fatalf("空摘要应返回 nil, got %+v", got)
	}

	parent := "sum00000"
	if err := repo.Create(context.Background(), &model.ConversationSummary{
		ID: "sum00001", ConversationID: "c1", UserID: "u1", SummaryText: "最近聊了旅行",
		Status: "active", ParentSummaryID: &parent,
	}); err != nil {
		t.Fatalf("seed summary: %v", err)
	}
	// count/days 为 0 → 走默认值分支
	got := o.buildSummaryPackets(context.Background(), req)
	if len(got) != 1 {
		t.Fatalf("应附着 1 条摘要, got %+v", got)
	}
	meta, ok := got[0].Meta.(retrieval.SummaryMeta)
	if !ok || meta.ParentSummaryID != parent {
		t.Fatalf("ParentSummaryID 未透传: %+v", got[0].Meta)
	}

	// repo 报错：关库后降级 nil。
	_, repo2, db2 := covSummaryEnv(t)
	sqlDB, err := db2.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	o2 := &Orchestrator{summaryRepo: repo2}
	if got := o2.buildSummaryPackets(context.Background(), req); got != nil {
		t.Fatalf("repo 报错应降级 nil, got %+v", got)
	}
}

func TestOrchestrator_GetOrEmbedSummaryDBErrorDegrades(t *testing.T) {
	o, _, db := covSummaryEnv(t)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	vec := o.getOrEmbedSummary(context.Background(), &model.ConversationSummary{ID: "sum00001", UserID: "u1", SummaryText: "x"})
	if len(vec) == 0 {
		t.Fatal("embed 成功但 DB 写失败时应仍返回向量")
	}
	if _, ok := o.vectorStore.GetVector(model.VectorPrefixSummary + "sum00001"); !ok {
		t.Fatal("DB 写失败不应影响内存缓存")
	}
}

func TestOrchestrator_BuildUserMessageNoticePreviousZoneAndHistory(t *testing.T) {
	t.Run("mode notice", func(t *testing.T) {
		o := &Orchestrator{contextFormatter: ctxflow.NewXMLFormatter()}
		req := &RunRequest{UserID: "u1", ConversationID: "c1", UserMessageContent: "hi", ModeNotice: "NOTICE-XYZ"}
		msg := o.buildUserMessage(context.Background(), req, nil)
		if msg.XMLContext == nil || !strings.Contains(*msg.XMLContext, "NOTICE-XYZ") {
			t.Fatalf("notice 未注入: %s", derefXML(msg.XMLContext))
		}
	})

	t.Run("previous zone and history append", func(t *testing.T) {
		o := newEventZoneOrchestrator()
		o.eventLister = &stubEventLister{pkts: []retrieval.ContextPacket{listedEventPacket()}}
		prev := ctxflow.FormatResourceZone([]retrieval.ContextPacket{{
			ID: "m9", Type: ctxflow.TypeMemory, Text: "旧窗口记忆",
		}})
		req := &RunRequest{
			UserID: "u1", ConversationID: "c1", UserMessageContent: "继续",
			PreviousUserXMLContext: prev,
			Window:                 WindowResult{PrevEventXML: "<another/>"},
		}
		rr := &ctxflow.RetrieveResult{
			Packets: map[string][]retrieval.ContextPacket{
				ctxflow.TypeEvent: {listedEventPacket()},
				ctxflow.TypeHistory: {{ID: "h1", Type: ctxflow.TypeHistory, Meta: retrieval.HistoryMeta{
					Messages: []*model.Message{{ID: "hm1", Role: "user", Content: "历史消息内容", CreatedAt: time.Now()}},
				}}},
			},
			Trace: &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{{Name: retrieval.EventSourceName}}},
		}
		msg := o.buildUserMessage(context.Background(), req, rr)
		xml := derefXML(msg.XMLContext)
		for _, want := range []string{"旧窗口记忆", "历史消息内容"} {
			if !strings.Contains(xml, want) {
				t.Errorf("XMLContext 缺少 %q:\n%s", want, xml)
			}
		}
	})
}

func derefXML(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func TestOrchestrator_EmitUserMessageEventContentFallback(t *testing.T) {
	store, err := activity.Open(filepath.Join(t.TempDir(), "events.db"), true)
	if err != nil {
		t.Fatalf("open activity: %v", err)
	}
	o := &Orchestrator{activity: store}
	msg := &model.Message{ID: "msg-1"}
	got := o.emitUserMessageEvent(&RunRequest{
		ConversationID: "c1", UserMessageContent: "你看到了吗",
	}, msg)
	if got != "msg-1" {
		t.Fatalf("event id 应为消息 id, got %q", got)
	}
	if got := o.emitUserMessageEvent(&RunRequest{HiddenRound: true}, msg); got != "" {
		t.Fatalf("隐藏轮不应落事件, got %q", got)
	}
}

func TestOrchestrator_BuildProfilePacketsTimestampsAndOrder(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserProfileFact{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	observed := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	lastSeen := time.Date(2026, 2, 1, 0, 0, 0, 0, time.UTC)
	facts := []model.UserProfileFact{
		{ID: "f1", UserID: "u1", Field: "职业阶段", Value: "后端工程师", Status: model.FactStatusActive, ObservedAt: &observed},
		{ID: "f2", UserID: "u1", Field: "称呼", Value: "小明", Status: model.FactStatusActive},
		{ID: "f3", UserID: "u1", Field: "性别", Value: "男", Status: model.FactStatusActive, LastSeenAt: &lastSeen},
	}
	if err := db.Create(&facts).Error; err != nil {
		t.Fatalf("seed facts: %v", err)
	}
	o := &Orchestrator{profileFactRepo: service.NewUserProfileFactRepo(db)}
	pkts := o.buildProfilePackets(context.Background(), "u1")
	if len(pkts) != 3 {
		t.Fatalf("应 3 个字段 packet, got %+v", pkts)
	}
	// 身份层在前、骨架层在后：称呼/性别应在职业阶段之前。
	idx := map[string]int{}
	for i, p := range pkts {
		idx[p.ID] = i
	}
	if idx["称呼"] > idx["职业阶段"] {
		t.Fatalf("分层排序错误: %+v", pkts)
	}
}

// —— orchestrator_verify.go ——

func TestOrchestrator_VerifyAndMaybeRetryUsesProClient(t *testing.T) {
	o := &Orchestrator{
		verifyEnabled:    true,
		verifyMaxRetries: 2,
		verifyModel:      "pro",
		proClient:        &syncMockLLM{responses: []llm.Message{{Content: `{"complete":true}`}}},
		msgRepo:          &mockMsgRepo{},
		contextFormatter: &mockFormatter{},
	}
	state := &reactState{}
	events := make(chan *llm.StreamEvent, 8)
	done := o.verifyAndMaybeRetry(context.Background(), events, llm.Message{Content: "draft"},
		&RunRequest{ConversationID: "c1", UserID: "u1"}, "sys", nil, state)
	if !done {
		t.Fatal("pro 检验通过应结束本轮")
	}
	if state.lastAssistantMsgID == "" {
		t.Fatal("通过的草稿应落库")
	}
}

func TestOrchestrator_SaveVerifyFeedbackSkipsAndHandlesCreateError(t *testing.T) {
	// msgRepo nil：无落库可断言，只要不 panic。
	(&Orchestrator{}).saveVerifyFeedback(context.Background(), "c1", "u1", "fb", "sys", "user", false)

	// convID 空：不得落库。
	skipRepo := &covMsgRepo{}
	(&Orchestrator{msgRepo: skipRepo}).saveVerifyFeedback(context.Background(), "", "u1", "fb", "sys", "user", false)
	if len(skipRepo.created) != 0 {
		t.Fatalf("空 convID 不应落库, got %+v", skipRepo.created)
	}

	// 落库失败：降级返回，不得部分写入。
	failRepo := &covMsgRepo{createErr: errors.New("db down")}
	(&Orchestrator{msgRepo: failRepo}).saveVerifyFeedback(context.Background(), "c1", "u1", "fb", "sys", "user", false)
	if len(failRepo.created) != 0 {
		t.Fatalf("创建失败不应有落库记录, got %+v", failRepo.created)
	}
}

// —— orchestrator_tools.go ——

func TestOrchestrator_ExposeToolsDefinitionFromRegistry(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&covTool{name: "expose_tools", fns: map[string]func(*tool.ExecuteContext, json.RawMessage) *tool.Result{
		"expose": func(*tool.ExecuteContext, json.RawMessage) *tool.Result { return &tool.Result{Success: true} },
	}})
	def := (&Orchestrator{registry: reg}).exposeToolsDefinition()
	if def.Name != "expose_tools" || len(def.Functions) != 1 || def.Functions[0].Name != "expose" {
		t.Fatalf("unexpected definition: %+v", def)
	}
}

func TestOrchestrator_CollectToolResultsNativeSavesMessages(t *testing.T) {
	repo := &covMsgRepo{}
	o := &Orchestrator{msgRepo: repo, contextFormatter: &mockFormatter{}}
	internalTCs := []tool.ToolCall{{Tool: "web", Function: "search", ID: "c1"}}
	nativeTCs := []llm.ToolCall{{ID: "call-1", Function: llm.ToolCallFunction{Name: "web__search"}}}
	results := []toolExecResult{{tc: internalTCs[0], result: &tool.Result{Success: true, Data: json.RawMessage(`{"ok":1}`)}}}
	msgs := o.collectToolResultsNative(context.Background(), internalTCs, nativeTCs, results,
		make(chan *llm.StreamEvent, 8), "c1", "u1", nil, false)
	if len(msgs) != 1 || msgs[0].Role != "tool" || msgs[0].ToolCallID != "call-1" {
		t.Fatalf("tool 消息不正确: %+v", msgs)
	}
	if len(repo.created) != 1 || repo.created[0].Role != "tool" {
		t.Fatalf("tool 消息应落库: %+v", repo.created)
	}
}

// —— orchestrator_persist.go ——

func TestNoopDebugJSONSinkSubmit(t *testing.T) {
	if (NoopDebugJSONSink{}).Submit("id", strPtr("{}")) {
		t.Fatal("noop sink 必须返回 false")
	}
}

func TestOrchestrator_SaveUserMsgEmbedding(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Embedding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	o := &Orchestrator{
		embedder:      testEmbeddingServer(t, false),
		vectorStore:   NewVectorStore(),
		embeddingRepo: service.NewEmbeddingRepo(db),
	}
	o.saveUserMsgEmbedding("msg-1", []float64{1, 0}, "u1", "c1")
	if _, ok := o.vectorStore.GetVector(model.VectorPrefixMessage + "msg-1"); !ok {
		t.Fatal("向量应写入内存 store")
	}
	var count int64
	if err := db.Model(&model.Embedding{}).Count(&count).Error; err != nil {
		t.Fatalf("count embeddings: %v", err)
	}
	if count != 1 {
		t.Fatalf("embedding 应落库, count=%d", count)
	}

	// DB 写失败：内存缓存仍在，不 panic。
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	o.saveUserMsgEmbedding("msg-2", []float64{0, 1}, "u1", "c1")
	if _, ok := o.vectorStore.GetVector(model.VectorPrefixMessage + "msg-2"); !ok {
		t.Fatal("DB 失败时内存向量仍应保留")
	}
}

func TestOrchestrator_EmitDoneAllFields(t *testing.T) {
	ch := make(chan *llm.StreamEvent, 1)
	(&Orchestrator{}).emitDone(ch, "conv1", "msg1", "user1", "quoted \"err\"\nline",
		map[string][]string{"memory": {"m1"}, "note": {"n1"}},
		[]model.ArtifactRef{{ID: "a1", Type: "html"}},
		[]model.ImageCard{{ID: "img1"}}, 100, 200)
	evt := <-ch
	if evt.Type != "done" {
		t.Fatalf("event type = %q", evt.Type)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(evt.Content), &payload); err != nil {
		t.Fatalf("done 必须是合法 JSON: %v\n%s", err, evt.Content)
	}
	for k, want := range map[string]any{
		"conversation_id": "conv1", "message_id": "msg1", "user_message_id": "user1",
		"error": "quoted \"err\"\nline", "context_tokens": 100.0, "context_window": 200.0,
	} {
		if payload[k] != want {
			t.Errorf("%s = %v, want %v", k, payload[k], want)
		}
	}
	if ids, ok := payload["memory_ids"].([]any); !ok || len(ids) != 1 {
		t.Errorf("memory_ids 缺失: %v", payload["memory_ids"])
	}
	if _, ok := payload["artifacts"].([]any); !ok {
		t.Errorf("artifacts 缺失: %v", payload["artifacts"])
	}
	if _, ok := payload["image_cards"].([]any); !ok {
		t.Errorf("image_cards 缺失: %v", payload["image_cards"])
	}
}

func TestArtifactRefsFromResultsBranches(t *testing.T) {
	results := []toolExecResult{
		{result: nil},
		{tc: tool.ToolCall{Tool: "html", Function: "create"}, result: &tool.Result{Success: false}},
		{tc: tool.ToolCall{Tool: "html", Function: "get"}, result: &tool.Result{Success: true, Data: json.RawMessage(`{"artifact_id":"ignored"}`)}},
		{tc: tool.ToolCall{Tool: "html", Function: "create"}, result: &tool.Result{Success: true, Data: json.RawMessage(`not-json`)}},
		{tc: tool.ToolCall{Tool: "html", Function: "create"}, result: &tool.Result{Success: true, Data: json.RawMessage(`{"artifact_id":""}`)}},
		{tc: tool.ToolCall{Tool: "html", Function: "create"}, result: &tool.Result{Success: true, Data: json.RawMessage(`{"artifact_id":"a1","title":"T","summary":"S"}`)}},
		{tc: tool.ToolCall{Tool: "html", Function: "patch"}, result: &tool.Result{Success: true, Data: json.RawMessage(`{"artifact_id":"a2","type":"pdf"}`)}},
	}
	refs := artifactRefsFromResults(results)
	if len(refs) != 2 {
		t.Fatalf("应保留 2 条合法引用, got %+v", refs)
	}
	if refs[0].ID != "a1" || refs[0].Type != model.ArtifactTypeHTML {
		t.Fatalf("空 type 应回退 html: %+v", refs[0])
	}
	if refs[1].ID != "a2" || refs[1].Type != "pdf" {
		t.Fatalf("显式 type 应保留: %+v", refs[1])
	}
}

func TestImageCardsFromResultsBranches(t *testing.T) {
	results := []toolExecResult{
		{tc: tool.ToolCall{Tool: "image_gen", Function: "generate_image"}, result: &tool.Result{Success: true, Data: json.RawMessage(`bad`)}},
		{tc: tool.ToolCall{Tool: "image_gen", Function: "generate_image"}, result: &tool.Result{Success: true, Data: json.RawMessage(`{"image_cards":[{"id":""},{"id":"img1"}]}`)}},
		{tc: tool.ToolCall{Tool: "html", Function: "create"}, result: &tool.Result{Success: true, Data: json.RawMessage(`{"image_cards":[{"id":"x"}]}`)}},
	}
	cards := imageCardsFromResults(results)
	if len(cards) != 1 || cards[0].ID != "img1" {
		t.Fatalf("只应保留非空 id 的卡片, got %+v", cards)
	}
}

func TestOrchestrator_SaveToolMsgCreateError(t *testing.T) {
	repo := &covMsgRepo{createErr: errors.New("db down")}
	(&Orchestrator{msgRepo: repo}).saveToolMsg(context.Background(), "c1", "u1", "call-1", "content", false)
	if len(repo.created) != 0 {
		t.Fatalf("创建失败不应有落库记录, got %+v", repo.created)
	}
}

// —— orchestrator_react.go ——

func TestOrchestrator_RunReActLoopUserMsgCreateError(t *testing.T) {
	o := newTestOrchestrator(&covMsgRepo{createErr: errors.New("db down")}, &mockConvRepo{})
	events := make(chan *llm.StreamEvent, 8)
	o.runReActLoop(context.Background(), events, "sys", nil, nil, &RunRequest{
		ConversationID: "c1", UserID: "u1", UserMessageContent: "hi", SkipRetrieval: true,
	})
	var sawError bool
	for evt := range events {
		if evt.Type == "error" {
			sawError = true
		}
	}
	if !sawError {
		t.Fatal("用户消息落库失败应发 error 事件")
	}
}

func TestOrchestrator_RunReActLoopTouchErrorAndOnChatEnd(t *testing.T) {
	conv := &covConvRepo{touchErr: errors.New("touch failed"), touched: make(chan struct{})}
	o := newTestOrchestrator(&mockMsgRepo{}, conv)
	o.flashClient = &mockLLMClient{responses: []mockLLMResponse{{events: append(makeTextDeltas("ok"), makeDone())}}}
	chatEnd := make(chan struct{}, 1)
	o.onChatEnd = func(userID, convID, userMsgID string) { chatEnd <- struct{}{} }

	events := make(chan *llm.StreamEvent, 64)
	o.runReActLoop(context.Background(), events, "sys", nil, nil, &RunRequest{
		ConversationID: "c1", UserID: "u1", UserMessageContent: "hi", SkipRetrieval: true,
	})
	for range events {
	}
	select {
	case <-conv.touched:
	case <-time.After(time.Second):
		t.Fatal("Touch 未执行")
	}
	select {
	case <-chatEnd:
	case <-time.After(time.Second):
		t.Fatal("onChatEnd 未回调")
	}
}

func TestOrchestrator_RunReActLoopPersistsArtifactsAndImageCards(t *testing.T) {
	htmlData, _ := json.Marshal(map[string]any{"artifact_id": "a1", "title": "页面", "summary": "摘要"})
	cardsData, _ := json.Marshal(map[string]any{"image_cards": []map[string]any{{"id": "img1"}}})
	reg := tool.NewRegistry()
	reg.Register(&covTool{name: "html", fns: map[string]func(*tool.ExecuteContext, json.RawMessage) *tool.Result{
		"create": func(*tool.ExecuteContext, json.RawMessage) *tool.Result {
			return &tool.Result{Success: true, Data: htmlData}
		},
	}})
	reg.Register(&covTool{name: "image_gen", fns: map[string]func(*tool.ExecuteContext, json.RawMessage) *tool.Result{
		"generate_image": func(*tool.ExecuteContext, json.RawMessage) *tool.Result {
			return &tool.Result{Success: true, Data: cardsData}
		},
	}})

	repo := &covMsgRepo{}
	o := newTestOrchestrator(repo, &mockConvRepo{})
	o.registry = reg
	o.flashClient = &mockLLMClient{responses: []mockLLMResponse{
		{events: []*llm.StreamEvent{{Type: "done", ToolCalls: []llm.ToolCall{
			{ID: "c1", Function: llm.ToolCallFunction{Name: "html__create", Arguments: "{}"}},
			{ID: "c2", Function: llm.ToolCallFunction{Name: "image_gen__generate_image", Arguments: "{}"}},
		}}}},
		{events: append(makeTextDeltas("done"), makeDone())},
	}}
	events := make(chan *llm.StreamEvent, 128)
	o.runReActLoop(context.Background(), events, "sys", nil, nil, &RunRequest{
		ConversationID: "c1", UserID: "u1", UserMessageContent: "hi", SkipRetrieval: true,
	})
	for range events {
	}
	if len(repo.artifacts) != 1 {
		t.Fatalf("artifacts 应落库: %+v", repo.artifacts)
	}
	for _, v := range repo.artifacts {
		if !strings.Contains(v, "a1") {
			t.Fatalf("artifacts 内容错误: %s", v)
		}
	}
	if len(repo.imageCards) != 1 {
		t.Fatalf("image_cards 应落库: %+v", repo.imageCards)
	}
	for _, v := range repo.imageCards {
		if !strings.Contains(v, "img1") {
			t.Fatalf("image_cards 内容错误: %s", v)
		}
	}

	// 落库失败只降级日志：不 panic、循环照常结束。
	repo2 := &covMsgRepo{artifactsErr: errors.New("artifacts down"), imageCardsErr: errors.New("cards down")}
	o2 := newTestOrchestrator(repo2, &mockConvRepo{})
	o2.registry = reg
	o2.flashClient = &mockLLMClient{responses: []mockLLMResponse{
		{events: []*llm.StreamEvent{{Type: "done", ToolCalls: []llm.ToolCall{
			{ID: "c1", Function: llm.ToolCallFunction{Name: "html__create", Arguments: "{}"}},
			{ID: "c2", Function: llm.ToolCallFunction{Name: "image_gen__generate_image", Arguments: "{}"}},
		}}}},
		{events: append(makeTextDeltas("done"), makeDone())},
	}}
	events2 := make(chan *llm.StreamEvent, 128)
	o2.runReActLoop(context.Background(), events2, "sys", nil, nil, &RunRequest{
		ConversationID: "c1", UserID: "u1", UserMessageContent: "hi", SkipRetrieval: true,
	})
	for range events2 {
	}
}

func TestOrchestrator_RunReActLoopMarkImagesError(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.ImageAsset{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	store := service.NewImageStore(t.TempDir(), 1<<20, service.NewImageAssetRepo(db), nil)

	repo := &covMsgRepo{}
	o := newTestOrchestrator(repo, &mockConvRepo{})
	o.imageStore = store
	o.flashClient = &mockLLMClient{responses: []mockLLMResponse{{events: append(makeTextDeltas("ok"), makeDone())}}}
	events := make(chan *llm.StreamEvent, 32)
	o.runReActLoop(context.Background(), events, "sys", nil, nil, &RunRequest{
		ConversationID: "c1", UserID: "u1", UserMessageContent: "hi", SkipRetrieval: true,
		UserImageIDs: []string{"img1"},
	})
	for evt := range events {
		if evt.Type == "error" {
			t.Fatalf("图片标记失败应降级，不应中断循环: %+v", evt)
		}
	}
	if len(repo.created) < 2 {
		t.Fatalf("用户消息与助手消息都应落库, got %d", len(repo.created))
	}
}

func TestOrchestrator_LoadExposureBranches(t *testing.T) {
	// plan 模式直接跳过。
	state := &reactState{}
	(&Orchestrator{}).loadExposure(context.Background(), &RunRequest{Mode: model.ConvModePlan}, &model.Message{ID: "u1"}, state)
	if len(state.exposedTools) != 0 {
		t.Fatalf("plan 模式不应加载曝光, got %+v", state.exposedTools)
	}

	// GetExtra 报错降级为空集。
	o := &Orchestrator{convRepo: &covConvRepo{getExtraErr: errors.New("db down")}}
	state = &reactState{}
	o.loadExposure(context.Background(), &RunRequest{Mode: model.ConvModeWork}, &model.Message{ID: "u1"}, state)
	if len(state.exposedTools) != 0 {
		t.Fatalf("GetExtra 报错应降级空集, got %+v", state.exposedTools)
	}

	// 新 session 窗口 key = 当前消息 id。
	req := &RunRequest{Window: WindowResult{IsNewSession: true}}
	if got := exposureWindowKey(req, &model.Message{ID: "u1"}); got != "u1" {
		t.Fatalf("新 session key = %q", got)
	}
	req = &RunRequest{Window: WindowResult{SessionStartMsgID: "s1"}}
	if got := exposureWindowKey(req, &model.Message{ID: "u1"}); got != "s1" {
		t.Fatalf("旧 session key = %q", got)
	}
}

func TestOrchestrator_PersistExposureUpdateError(t *testing.T) {
	conv := &covConvRepo{updateErr: errors.New("db down")}
	o := &Orchestrator{convRepo: conv}
	state := &reactState{exposedTools: map[string]bool{"note.record_note": true}}
	o.persistExposure(context.Background(), &RunRequest{ConversationID: "c1"}, &model.Message{ID: "u1"}, state)
	if conv.updateCalls != 1 {
		t.Fatalf("应恰好尝试写回一次曝光集, got %d", conv.updateCalls)
	}
	if conv.extra != nil {
		t.Fatalf("更新失败不应改写会话 Extra, got %+v", conv.extra)
	}
}

func TestOrchestrator_RunOneRoundContextCancelled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	events := make(chan *llm.StreamEvent, 8)
	done := (&Orchestrator{}).runOneRound(ctx, events, &mockLLMClient{},
		&RunRequest{ConversationID: "c1", UserID: "u1"}, "sys", nil, &reactState{}, 0)
	if !done {
		t.Fatal("ctx 取消应结束本轮")
	}
	var sawDone bool
	for len(events) > 0 {
		if evt := <-events; evt.Type == "done" {
			sawDone = true
		}
	}
	if !sawDone {
		t.Fatal("ctx 取消应发 done 事件")
	}
}

func TestOrchestrator_RunFinalRoundNotDone(t *testing.T) {
	o := newTestOrchestrator(&mockMsgRepo{}, &mockConvRepo{})
	o.registry = tool.NewRegistry()
	o.flashClient = &mockLLMClient{responses: []mockLLMResponse{nativeToolCallResponse()}}
	state := &reactState{userMsgID: "u1", lastAssistantMsgID: "a1", exposedTools: map[string]bool{}}
	events := make(chan *llm.StreamEvent, 64)
	o.runFinalRound(context.Background(), events, &RunRequest{ConversationID: "c1", UserID: "u1"}, "sys", nil, state, 0)
	if state.outcome != activity.OutcomeFailed {
		t.Fatalf("收尾轮仍未收敛应标记 failed, got %q", state.outcome)
	}
	var sawError bool
	for len(events) > 0 {
		if evt := <-events; evt.Type == "error" {
			sawError = true
		}
	}
	if !sawError {
		t.Fatal("收尾轮未收敛应发 error 事件")
	}
}

func TestOrchestrator_HandleOneRoundResponseMarksTainted(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&covTool{name: "web", fns: map[string]func(*tool.ExecuteContext, json.RawMessage) *tool.Result{
		"search": func(*tool.ExecuteContext, json.RawMessage) *tool.Result {
			return &tool.Result{Success: true, Data: json.RawMessage(`{"results":[]}`)}
		},
	}})
	o := newTestOrchestrator(&mockMsgRepo{}, &mockConvRepo{})
	o.registry = reg
	req := &RunRequest{ConversationID: "c1", UserID: "u1"}
	state := newReActState(req, &model.Message{ID: "u1", XMLContext: strPtr("<user_query>q</user_query>")})
	msg := llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{
		{ID: "c1", Function: llm.ToolCallFunction{Name: "web__search", Arguments: "{}"}},
	}}
	events := make(chan *llm.StreamEvent, 32)
	done := o.handleOneRoundResponse(context.Background(), events, msg, req, "sys", nil, state)
	if done {
		t.Fatal("有工具调用应继续循环")
	}
	if !state.tainted {
		t.Fatal("web 成功结果应把本轮标记为 tainted")
	}
}

func TestOrchestrator_ExecuteConcurrentlyRecoversPanic(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&covTool{name: "boom", fns: map[string]func(*tool.ExecuteContext, json.RawMessage) *tool.Result{
		"explode": func(*tool.ExecuteContext, json.RawMessage) *tool.Result { panic("kaboom") },
	}})
	o := &Orchestrator{registry: reg, maxConcurrency: 1}
	state := &reactState{exposedTools: map[string]bool{}}
	events := make(chan *llm.StreamEvent, 8)
	results := o.executeConcurrently(context.Background(), events, "u1", "c1", "t1", reg,
		[]tool.ToolCall{{Tool: "boom", Function: "explode"}}, nil, state, model.ConvModeWork, nil)
	if len(results) != 1 || results[0].result == nil || results[0].result.Success {
		t.Fatalf("panic 应被 recover 成失败结果, got %+v", results)
	}
	if !strings.Contains(results[0].result.Error, "工具执行异常") {
		t.Fatalf("错误文案不对: %q", results[0].result.Error)
	}
}

func TestOrchestrator_ExecuteConcurrentlyClientFastFail(t *testing.T) {
	state := &reactState{exposedTools: map[string]bool{}, clientToolsUnavailable: true}
	o := &Orchestrator{maxConcurrency: 1}
	events := make(chan *llm.StreamEvent, 8)
	results := o.executeConcurrently(context.Background(), events, "u1", "c1", "t1", tool.NewRegistry(),
		[]tool.ToolCall{{Tool: "browser", Function: "browser_navigate"}},
		map[string]bool{"browser": true}, state, model.ConvModeWork, nil)
	if len(results) != 1 || results[0].result.Success || !strings.Contains(results[0].result.Error, "不可用") {
		t.Fatalf("客户端已断连应快速失败, got %+v", results[0].result)
	}
}

func TestOrchestrator_ExecuteClientToolBridgeNilPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("clientBridge 为 nil 必须 panic（接线 bug）")
		}
	}()
	(&Orchestrator{}).executeClientTool(context.Background(), make(chan *llm.StreamEvent, 1),
		"u1", "c1", "t1", tool.ToolCall{Tool: "browser", Function: "browser_navigate"},
		model.ConvModeWork, "main:c1", false)
}

// —— 剩余可达分支 ——

func TestOrchestrator_RecordInjectedMemoriesFreshAndError(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(testDBPath(t)), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserMemory{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	o := &Orchestrator{memRepo: service.NewUserMemoryRepo(db)}

	// retrieveResult 非 nil 但最终没有可计数 id → 提前返回。
	rr := &ctxflow.RetrieveResult{Packets: map[string][]retrieval.ContextPacket{
		ctxflow.TypeMemory: {{ID: "mem00001", Type: ctxflow.TypeMemory}},
	}}
	o.recordInjectedMemories("", nil, rr, nil)

	// 有 id 且 repo 报错：用 GORM 回调把异步分支变成可等待事件，避免 sleep 抖动。
	updateTried := make(chan struct{}, 1)
	db.Callback().Update().Before("gorm:update").Register("cov:fail_update", func(tx *gorm.DB) {
		select {
		case updateTried <- struct{}{}:
		default:
		}
		tx.AddError(errors.New("forced update failure"))
	})
	packets := map[string][]retrieval.ContextPacket{
		ctxflow.TypeMemory: {{ID: "mem00001", Type: ctxflow.TypeMemory}},
	}
	o.recordInjectedMemories("", nil, nil, packets)
	select {
	case <-updateTried:
	case <-time.After(time.Second):
		t.Fatal("confirm_count 异步更新分支未执行")
	}
}

func TestBuildMessagesForFlashRemainingBranches(t *testing.T) {
	enc := "encrypted-reasoning"
	badTC := "not-json"
	goodTC := `[{"id":"call-1","function":{"name":"web__search"}}]`
	history := []model.Message{
		{ID: "s1", Role: "system", Content: "内部系统消息"},
		{ID: "u1", Role: "user", Content: "整理后口径", XMLContext: strPtr("<resource_zone>旧资源</resource_zone>"), CreatedAt: time.Now()},
		{ID: "a1", Role: "assistant", Content: "答复", EncryptedContent: &enc, ToolCallsJSON: &goodTC},
		{ID: "t1", Role: "tool", Content: "工具结果", ToolCallID: strPtr("call-1")},
		{ID: "a2", Role: "assistant", Content: "坏 tool_calls", ToolCallsJSON: &badTC},
	}
	msgs := BuildMessagesForFlash(history, 2000, true, false)
	if len(msgs) != 4 {
		t.Fatalf("system 应被过滤, got %d: %+v", len(msgs), msgs)
	}
	if !strings.Contains(msgs[0].Content, "[20") || !strings.Contains(msgs[0].Content, "整理后口径") {
		t.Fatalf("历史 user 应简化为时间戳+原文: %q", msgs[0].Content)
	}
	if msgs[0].Content == history[1].Content {
		t.Fatalf("不应原样重放 XMLContext: %q", msgs[0].Content)
	}
	if msgs[1].EncryptedContent != enc {
		t.Fatalf("encrypted_content 未恢复: %+v", msgs[1])
	}
	if msgs[2].ToolCallID != "call-1" {
		t.Fatalf("tool 消息应保留 tool_call_id: %+v", msgs[2])
	}
	if len(msgs[3].ToolCalls) != 0 {
		t.Fatalf("坏 JSON 不应产出 tool calls: %+v", msgs[3].ToolCalls)
	}
}

func TestReduceRecentRoundsSkipsRoundWithoutUser(t *testing.T) {
	got := ReduceRecentRounds([][]model.Message{{{Role: "assistant", Content: "没有 user 的轮次"}}})
	if len(got) != 0 {
		t.Fatalf("无 user 的轮次应整轮跳过, got %+v", got)
	}
}

func TestOrchestrator_ExecuteConcurrentlyDropsToolCallEventWhenFull(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&covTool{name: "ok", fns: map[string]func(*tool.ExecuteContext, json.RawMessage) *tool.Result{
		"run": func(*tool.ExecuteContext, json.RawMessage) *tool.Result { return &tool.Result{Success: true} },
	}})
	events := make(chan *llm.StreamEvent, 1)
	events <- &llm.StreamEvent{Type: "occupied"}
	o := &Orchestrator{maxConcurrency: 1, registry: reg}
	results := o.executeConcurrently(context.Background(), events, "u1", "c1", "t1", reg,
		[]tool.ToolCall{{Tool: "ok", Function: "run"}}, nil, &reactState{exposedTools: map[string]bool{}},
		model.ConvModeWork, nil)
	if len(results) != 1 || !results[0].result.Success {
		t.Fatalf("事件通道满不应影响工具执行: %+v", results)
	}
}

// covScriptedLLM — Chat 行为由函数注入，其余方法给最小实现。
type covScriptedLLM struct {
	chat func(ctx context.Context) (<-chan *llm.StreamEvent, error)
}

func (m *covScriptedLLM) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return m.chat(ctx)
}
func (m *covScriptedLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	return llm.Message{}, nil
}
func (m *covScriptedLLM) ChatWithRawJSON(ctx context.Context, body json.RawMessage) (llm.Message, error) {
	return llm.Message{}, nil
}
func (m *covScriptedLLM) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string {
	return base
}
func (m *covScriptedLLM) ModelName() string { return "cov" }

func TestOrchestrator_RunOneRoundCancelledDuringLLMCall(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := &covScriptedLLM{chat: func(context.Context) (<-chan *llm.StreamEvent, error) {
		cancel()
		return nil, errors.New("upstream down")
	}}
	events := make(chan *llm.StreamEvent, 8)
	done := (&Orchestrator{registry: tool.NewRegistry()}).runOneRound(ctx, events, client,
		&RunRequest{ConversationID: "c1", UserID: "u1"}, "sys", nil, &reactState{}, 0)
	if !done {
		t.Fatal("取消后的 LLM 错误应静默结束本轮")
	}
	var sawDone bool
	for len(events) > 0 {
		if evt := <-events; evt.Type == "done" {
			sawDone = true
		}
	}
	if !sawDone {
		t.Fatal("取消场景应发 done 而非 error")
	}
}

// covRecordingLLM — 与 mockLLMClient 行为一致，额外记录每次 ChatRequest，供钉住请求形态。
type covRecordingLLM struct {
	responses []mockLLMResponse
	callCount int
	reqs      []*llm.ChatRequest
}

func (m *covRecordingLLM) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	m.reqs = append(m.reqs, req)
	if m.callCount >= len(m.responses) {
		return nil, errors.New("cov: no more responses")
	}
	resp := m.responses[m.callCount]
	m.callCount++
	if resp.err != nil {
		return nil, resp.err
	}
	ch := make(chan *llm.StreamEvent, len(resp.events))
	for _, e := range resp.events {
		ch <- e
	}
	close(ch)
	return ch, nil
}
func (m *covRecordingLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	return llm.Message{}, nil
}
func (m *covRecordingLLM) ChatWithRawJSON(ctx context.Context, body json.RawMessage) (llm.Message, error) {
	return llm.Message{}, nil
}
func (m *covRecordingLLM) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string {
	return base
}
func (m *covRecordingLLM) ModelName() string { return "cov" }

func TestOrchestrator_RunReActLoopMaxIterationsOverride(t *testing.T) {
	client := &covRecordingLLM{responses: []mockLLMResponse{
		{events: []*llm.StreamEvent{{Type: "done", ToolCalls: []llm.ToolCall{
			{ID: "c1", Function: llm.ToolCallFunction{Name: "nonexistent__nope", Arguments: "{}"}},
		}}}},
		{events: append(makeTextDeltas("收尾"), makeDone())},
	}}
	o := newTestOrchestrator(&mockMsgRepo{}, &mockConvRepo{})
	o.flashClient = client
	events := make(chan *llm.StreamEvent, 64)
	o.runReActLoop(context.Background(), events, "sys", nil, nil, &RunRequest{
		ConversationID: "c1", UserID: "u1", UserMessageContent: "hi", SkipRetrieval: true, MaxIterations: 1,
	})
	for range events {
	}
	if client.callCount != 2 || len(client.reqs) != 2 {
		t.Fatalf("MaxIterations=1 应只走 1 轮 + 1 次收尾（2 次调用），got %d", client.callCount)
	}
	// 第 2 次必须是收尾轮：不带工具定义，末尾是 finalRoundPrompt。
	if len(client.reqs[1].Tools) != 0 {
		t.Fatalf("收尾轮不应携带工具定义, got %d", len(client.reqs[1].Tools))
	}
	last := client.reqs[1].Messages[len(client.reqs[1].Messages)-1]
	if !strings.Contains(last.Content, finalRoundPrompt) {
		t.Fatalf("收尾轮末尾应为 finalRoundPrompt, got %q", last.Content)
	}
}

func TestOrchestrator_RunReActLoopCancelledOutcome(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	store, err := activity.Open(filepath.Join(t.TempDir(), "events.db"), true)
	if err != nil {
		t.Fatalf("open activity: %v", err)
	}
	o := newTestOrchestrator(&mockMsgRepo{}, &mockConvRepo{})
	o.activity = store
	o.flashClient = &covScriptedLLM{chat: func(context.Context) (<-chan *llm.StreamEvent, error) {
		cancel()
		ch := make(chan *llm.StreamEvent, 2)
		ch <- &llm.StreamEvent{Type: "text_delta", Content: "ok"}
		ch <- makeDone()
		close(ch)
		return ch, nil
	}}
	events := make(chan *llm.StreamEvent, 32)
	o.runReActLoop(ctx, events, "sys", nil, nil, &RunRequest{
		ConversationID: "c1", UserID: "u1", UserMessageContent: "hi", SkipRetrieval: true,
	})
	for evt := range events {
		if evt.Type == "error" {
			t.Fatalf("用户停止不应发 error 事件: %+v", evt)
		}
	}
	store.Flush()
	endEvents, err := store.ListEvents(time.Now().Add(-time.Minute), time.Now().Add(time.Minute),
		activity.EventFilter{Type: activity.TypeChatTurnEnded}, 10)
	if err != nil {
		t.Fatalf("list turn events: %v", err)
	}
	if len(endEvents) != 1 || endEvents[0].Outcome != activity.OutcomeCancelled {
		t.Fatalf("turn 应以 cancelled 收尾, got %+v", endEvents)
	}
}
