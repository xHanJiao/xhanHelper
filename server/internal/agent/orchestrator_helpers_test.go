package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func testEmbeddingServer(t *testing.T, fail bool) *llm.Embedder {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"embedding": []float64{1, 0}},
		})
	}))
	t.Cleanup(srv.Close)
	return llm.NewEmbedder("key", srv.URL, "test")
}

func TestOrchestrator_FlashClientAndPickClient(t *testing.T) {
	flash := &syncMockLLM{}
	pro := &syncMockLLM{}
	o := &Orchestrator{flashClient: flash, proClient: pro}
	if o.FlashClient() != flash {
		t.Fatal("FlashClient must return the flash client")
	}
	if o.pickClient(&RunRequest{DeepMode: true}) != pro {
		t.Error("deep mode with pro client should pick pro")
	}
	if o.pickClient(&RunRequest{DeepMode: false}) != flash {
		t.Error("normal mode should pick flash")
	}
	o.proClient = nil
	if o.pickClient(&RunRequest{DeepMode: true}) != flash {
		t.Error("deep mode without pro client must fall back to flash")
	}
}

func TestOrchestrator_TryEmbedContent(t *testing.T) {
	o := &Orchestrator{embedder: testEmbeddingServer(t, false)}
	if vec := o.tryEmbedContent(context.Background(), "你好"); len(vec) != 2 {
		t.Fatalf("expected embedding, got %v", vec)
	}
	o.embedder = testEmbeddingServer(t, true)
	if vec := o.tryEmbedContent(context.Background(), "你好"); vec != nil {
		t.Fatalf("embedding error must degrade to nil, got %v", vec)
	}
}

func TestOrchestrator_EmbedHistoryUserMessages(t *testing.T) {
	vs := NewVectorStore()
	vs.Upsert(model.VectorPrefixMessage+"msg1", []float64{1, 0}, nil)
	vs.Upsert(model.VectorPrefixMessage+"msg2", []float64{0, 1}, nil)
	o := &Orchestrator{vectorStore: vs}
	msgs := []llm.Message{
		{ID: "msg1", Role: "user"},
		{ID: "a1", Role: "assistant"},
		{ID: "msg2", Role: "user"},
		{ID: "msg3", Role: "user"}, // 没向量
		{ID: "", Role: "user"},     // 无 ID
	}
	got := o.embedHistoryUserMessages(msgs, 2)
	if len(got) != 2 || got[0][0] != 0 || got[1][0] != 1 {
		t.Fatalf("should take the two most recent user vectors, got %v", got)
	}
	if got := o.embedHistoryUserMessages(msgs, 0); len(got) != 0 {
		t.Fatalf("n=0 should return empty, got %v", got)
	}
	o.vectorStore = nil
	if got := o.embedHistoryUserMessages(msgs, 2); got != nil {
		t.Fatalf("nil store must return nil, got %v", got)
	}
}

func summaryFixture(t *testing.T) (*Orchestrator, *service.ConversationSummaryRepo) {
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
	return o, service.NewConversationSummaryRepo(db)
}

func TestOrchestrator_GetOrEmbedSummary(t *testing.T) {
	o, _ := summaryFixture(t)
	summary := &model.ConversationSummary{ID: "summary0001", UserID: "u1", SummaryText: "最近聊了旅行"}
	vec := o.getOrEmbedSummary(context.Background(), summary)
	if len(vec) == 0 {
		t.Fatal("expected embedding")
	}
	if v, ok := o.vectorStore.GetVector(model.VectorPrefixSummary + summary.ID); !ok || len(v) != 2 {
		t.Fatal("summary vector must be cached in store")
	}
	// 缓存命中：换失败 embedder 仍应返回。
	o.embedder = testEmbeddingServer(t, true)
	if v := o.getOrEmbedSummary(context.Background(), summary); len(v) == 0 {
		t.Fatal("cached summary vector must be reused")
	}
	// 未缓存 + embed 失败 → nil。
	missing := &model.ConversationSummary{ID: "summary0002", UserID: "u1", SummaryText: "另一段"}
	if v := o.getOrEmbedSummary(context.Background(), missing); v != nil {
		t.Fatalf("embed error should return nil, got %v", v)
	}
}

func TestOrchestrator_CheckSummaryRelevance(t *testing.T) {
	o, _ := summaryFixture(t)
	o.summaryRelevanceThreshold = 0.9
	summary := &model.ConversationSummary{ID: "summary0003", UserID: "u1", SummaryText: "旅行"}
	o.vectorStore.Upsert(model.VectorPrefixSummary+summary.ID, []float64{1, 0}, nil)

	if !o.checkSummaryRelevance(context.Background(), summary, &RunRequest{}, []float64{1, 0}) {
		t.Error("same-direction query should be relevant")
	}
	if o.checkSummaryRelevance(context.Background(), summary, &RunRequest{}, []float64{0, 1}) {
		t.Error("orthogonal query should not be relevant")
	}
	if !o.checkSummaryRelevance(context.Background(), summary, &RunRequest{}, nil) {
		t.Error("no query vectors should optimistically attach")
	}

	// 历史消息向量参与相关性计算。
	o.summaryRelevanceHistoryN = 2
	o.vectorStore.Upsert(model.VectorPrefixMessage+"msg00001", []float64{1, 0}, nil)
	req := &RunRequest{Messages: []llm.Message{{ID: "msg00001", Role: "user"}}}
	if !o.checkSummaryRelevance(context.Background(), summary, req, nil) {
		t.Error("history vector should count toward relevance")
	}

	// summary 向量拿不到 → 乐观附着。
	bad := &model.ConversationSummary{ID: "summary0004", UserID: "u1", SummaryText: "x"}
	o.embedder = testEmbeddingServer(t, true)
	if !o.checkSummaryRelevance(context.Background(), bad, &RunRequest{}, nil) {
		t.Error("embed failure should optimistically attach")
	}
}

func TestOrchestrator_SelectInjectedMemoryIDs(t *testing.T) {
	fresh := map[string]bool{"m1": true, "m2": true}
	zone := []retrieval.ContextPacket{
		{ID: "m1", Type: ctxflow.TypeMemory},
		{ID: "m2", Type: ctxflow.TypeMemory},
		{ID: "old", Type: ctxflow.TypeMemory},
	}
	if got := selectInjectedMemoryIDs("zone", zone, fresh, nil); len(got) != 2 || got[0] != "m1" || got[1] != "m2" {
		t.Fatalf("zone path wrong: %v", got)
	}
	packets := map[string][]retrieval.ContextPacket{
		ctxflow.TypeMemory: {{ID: "m1", Type: ctxflow.TypeMemory}, {ID: "m1", Type: ctxflow.TypeMemory}, {ID: "m2", Type: ctxflow.TypeMemory}},
	}
	if got := selectInjectedMemoryIDs("", nil, nil, packets); len(got) != 2 {
		t.Fatalf("non-zone path should dedupe: %v", got)
	}
}

func TestOrchestrator_RecordInjectedMemories(t *testing.T) {
	o := &Orchestrator{}
	o.recordInjectedMemories("", nil, nil, nil) // nil repo → no-op

	db, err := gorm.Open(sqlite.Open(testDBPath(t)), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserMemory{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := service.NewUserMemoryRepo(db)
	if err := repo.Create(context.Background(), &model.UserMemory{
		ID: "mem00001", UserID: "u1", MemoryKey: "旅行", MemoryValue: "内容", ContentHash: "h",
		Topic: "旅行", Source: model.MemorySourcePostChat,
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}
	o.memRepo = repo
	packets := map[string][]retrieval.ContextPacket{
		ctxflow.TypeMemory: {{ID: "mem00001", Type: ctxflow.TypeMemory}},
	}
	o.recordInjectedMemories("", nil, nil, packets)
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		m, err := repo.FindByID(context.Background(), "u1", "mem00001")
		if err == nil && m != nil && m.ConfirmCount == 1 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("confirm_count was not incremented in time")
}

func TestOrchestrator_GenerateTitle(t *testing.T) {
	o := &Orchestrator{flashClient: &syncMockLLM{responses: []llm.Message{{Content: "  旅行计划  "}}}}
	if got := o.GenerateTitle(context.Background(), "随便"); got != "旅行计划" {
		t.Fatalf("unexpected title: %q", got)
	}
	long := ""
	for i := 0; i < 30; i++ {
		long += "字"
	}
	o.flashClient = &syncMockLLM{responses: []llm.Message{{Content: long}}}
	if got := o.GenerateTitle(context.Background(), "x"); len([]rune(got)) != 20 {
		t.Fatalf("title should be capped to 20 runes, got %d", len([]rune(got)))
	}
	o.flashClient = &syncMockLLM{responses: nil}
	if got := o.GenerateTitle(context.Background(), "x"); got != "" {
		t.Fatalf("LLM error should return empty title, got %q", got)
	}
}

func TestOrchestrator_BuildProfilePackets(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserProfileFact{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := service.NewUserProfileFactRepo(db)
	facts := []model.UserProfileFact{
		{ID: "f1", UserID: "u1", Field: "称呼", Value: "小明", Status: model.FactStatusActive},
		{ID: "f2", UserID: "u1", Field: "称呼", Value: "明明", Status: model.FactStatusActive},
		{ID: "f3", UserID: "u1", Field: "not_a_field", Value: "脏数据", Status: model.FactStatusActive},
	}
	if err := db.Create(&facts).Error; err != nil {
		t.Fatalf("seed facts: %v", err)
	}
	o := &Orchestrator{profileFactRepo: repo}
	packets := o.buildProfilePackets(context.Background(), "u1")
	if len(packets) != 1 {
		t.Fatalf("only whitelist field should be injected, got %+v", packets)
	}
	if packets[0].ID != "称呼" {
		t.Fatalf("unexpected field packet: %+v", packets[0])
	}
	closed, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open closed db: %v", err)
	}
	if err := closed.AutoMigrate(&model.UserProfileFact{}); err != nil {
		t.Fatalf("migrate closed db: %v", err)
	}
	sqlDB, err := closed.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	o.profileFactRepo = service.NewUserProfileFactRepo(closed)
	if o.buildProfilePackets(context.Background(), "u1") != nil {
		t.Fatal("repo error should degrade to nil")
	}
}

func testDBPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "test.db")
}

func TestRun_HappyPathLaunchesLoop(t *testing.T) {
	o := newTestOrchestrator(&mockMsgRepo{}, &mockConvRepo{})
	o.systemPromptBuilder = &mockPromptBuilder{result: &promptbuilder.BuildResult{Prompt: "sys"}}
	o.flashClient = &mockLLMClient{responses: []mockLLMResponse{{
		events: append(makeTextDeltas(`{"reply":"你好"}`), makeDone()),
	}}}
	req := &RunRequest{
		ConversationID: "conv-1", UserID: "user-1", UserMessageContent: "hi",
		SkipRetrieval: true,
		Window:        WindowResult{PrevEventXML: "<resource_zone></resource_zone>"},
	}
	events, err := o.Run(context.Background(), req)
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	count := 0
	for range events {
		count++
	}
	if count == 0 {
		t.Fatal("Run should stream events")
	}
}
