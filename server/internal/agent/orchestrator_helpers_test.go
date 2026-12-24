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
	if got := o.GenerateTitle(context.Background(), "u1", "c1", "随便"); got != "旅行计划" {
		t.Fatalf("unexpected title: %q", got)
	}
	long := ""
	for i := 0; i < 30; i++ {
		long += "字"
	}
	o.flashClient = &syncMockLLM{responses: []llm.Message{{Content: long}}}
	if got := o.GenerateTitle(context.Background(), "u1", "c1", "x"); len([]rune(got)) != 20 {
		t.Fatalf("title should be capped to 20 runes, got %d", len([]rune(got)))
	}
	o.flashClient = &syncMockLLM{responses: nil}
	if got := o.GenerateTitle(context.Background(), "u1", "c1", "x"); got != "" {
		t.Fatalf("LLM error should return empty title, got %q", got)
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
