package agent

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type summaryWorkerFixture struct {
	w       *SummaryWorker
	db      *gorm.DB
	summary *service.ConversationSummaryRepo
	emb     *service.EmbeddingRepo
	store   *VectorStore
}

func setupSummaryWorker(t *testing.T, client llm.LLMClient, embedder chunkEmbedder) *summaryWorkerFixture {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "summary.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.ConversationSummary{}, &model.Embedding{}, &model.EmbeddingChunk{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	summaryRepo := service.NewConversationSummaryRepo(db)
	embRepo := service.NewEmbeddingRepo(db)
	chunkRepo := service.NewEmbeddingChunkRepo(db)
	store := NewVectorStore()
	cb := &ChunkBuilder{embedder: embedder, chunkRepo: chunkRepo, embeddingRepo: embRepo,
		vectorStore: NewVectorSearchAdapter(store)}
	w := NewSummaryWorker(&SummaryWorkerConfig{
		FlashClient: client, SummaryRepo: summaryRepo, Embedder: embedder,
		ChunkBuilder: cb, EmbeddingRepo: embRepo, VectorStore: NewVectorSearchAdapter(store),
	})
	return &summaryWorkerFixture{w: w, db: db, summary: summaryRepo, emb: embRepo, store: store}
}

func TestSummaryWorker_ProcessPersistsAndEmbeds(t *testing.T) {
	mock := &syncMockLLM{responses: []llm.Message{{Content: "讨论了方案选型；倾向方案B"}}}
	f := setupSummaryWorker(t, mock, &mockEmbedderForChunk{})
	if f.w.Name() != "summary" {
		t.Fatalf("unexpected name: %q", f.w.Name())
	}
	sess := &SessionSnapshot{ConvID: "conv0001", UserID: "u1", msgs: []model.Message{
		{ID: "msg00001", Role: "user", Content: "方案A和B哪个好"},
		{ID: "msg00002", Role: "assistant", Content: "建议B"},
	}}
	if err := f.w.Process(context.Background(), sess); err != nil {
		t.Fatalf("Process: %v", err)
	}
	latest, err := f.summary.GetLatest(context.Background(), "conv0001")
	if err != nil || latest == nil {
		t.Fatalf("summary not saved: %+v %v", latest, err)
	}
	if latest.SummaryText != "讨论了方案选型；倾向方案B" || latest.CoverFromMsgID != "msg00001" || latest.CoverToMsgID != "msg00002" {
		t.Errorf("summary fields wrong: %+v", latest)
	}
	if latest.ParentSummaryID != nil {
		t.Errorf("first summary should have no parent: %v", *latest.ParentSummaryID)
	}
	// 异步 embedding/chunk：等待写入。
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, ok := f.store.GetVector(model.VectorPrefixSummary + latest.ID); ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := f.store.GetVector(model.VectorPrefixSummary + latest.ID); !ok {
		t.Fatal("summary vector was not built")
	}
	if row, err := f.emb.GetByEntity(context.Background(), model.EntityTypeSummary, latest.ID); err != nil || row == nil {
		t.Fatalf("summary embedding row missing: %+v %v", row, err)
	}
}

func TestSummaryWorker_ProcessSupersedesPrevious(t *testing.T) {
	prev := &model.ConversationSummary{ID: "sum00001", ConversationID: "conv0001", UserID: "u1",
		SummaryText: "旧摘要", Status: "active", CoverFromMsgID: "m0", CoverToMsgID: "m1"}
	f := setupSummaryWorker(t, &syncMockLLM{responses: []llm.Message{{Content: "新摘要"}}}, &mockEmbedderForChunk{})
	if err := f.db.Create(prev).Error; err != nil {
		t.Fatalf("seed prev: %v", err)
	}
	sess := &SessionSnapshot{ConvID: "conv0001", UserID: "u1", msgs: []model.Message{
		{ID: "msg00003", Role: "user", Content: "继续"},
	}}
	if err := f.w.Process(context.Background(), sess); err != nil {
		t.Fatalf("Process: %v", err)
	}
	latest, err := f.summary.GetLatest(context.Background(), "conv0001")
	if err != nil || latest == nil {
		t.Fatalf("latest: %+v %v", latest, err)
	}
	if latest.ParentSummaryID == nil || *latest.ParentSummaryID != prev.ID {
		t.Errorf("new summary should point at previous: %+v", latest)
	}
	var old model.ConversationSummary
	if err := f.db.Where("id = ?", prev.ID).First(&old).Error; err != nil {
		t.Fatalf("load old: %v", err)
	}
	if old.Status != "superseded" {
		t.Errorf("old summary should be superseded, got %q", old.Status)
	}
}

func TestSummaryWorker_ProcessEmptyAndErrors(t *testing.T) {
	// 空摘要 → 不落库。
	f := setupSummaryWorker(t, &syncMockLLM{responses: []llm.Message{{Content: "   "}}}, &mockEmbedderForChunk{})
	sess := &SessionSnapshot{ConvID: "conv0001", UserID: "u1", msgs: []model.Message{{ID: "msg00001", Role: "user", Content: "x"}}}
	if err := f.w.Process(context.Background(), sess); err != nil {
		t.Fatalf("empty summary should be a no-op: %v", err)
	}
	if latest, _ := f.summary.GetLatest(context.Background(), "conv0001"); latest != nil {
		t.Fatalf("empty summary must not be saved: %+v", latest)
	}

	// LLM 报错 → Process 返回错误。
	f = setupSummaryWorker(t, &syncMockLLM{}, &mockEmbedderForChunk{})
	if err := f.w.Process(context.Background(), sess); err == nil {
		t.Fatal("LLM error must surface")
	}

	// GetLatest 报错 → 降级继续；Create 报错 → 返回错误。
	f = setupSummaryWorker(t, &syncMockLLM{responses: []llm.Message{{Content: "摘要"}}}, &mockEmbedderForChunk{})
	sqlDB, err := f.db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if err := f.w.Process(context.Background(), sess); err == nil {
		t.Fatal("Create failure must surface")
	}
}

func TestSummaryWorker_PersistDebugAndEmbedErrors(t *testing.T) {
	req := `{"req":1}`
	resp := `{"resp":1}`
	mock := &syncMockLLM{responses: []llm.Message{{Content: "摘要", RequestJSON: &req, ResponseJSON: &resp}}}
	f := setupSummaryWorker(t, mock, &mockEmbedderForChunk{})
	f.w.persistDebug = true
	sess := &SessionSnapshot{ConvID: "conv0001", UserID: "u1", msgs: []model.Message{{ID: "msg00001", Role: "user", Content: "x"}}}
	if err := f.w.Process(context.Background(), sess); err != nil {
		t.Fatalf("Process: %v", err)
	}
	latest, _ := f.summary.GetLatest(context.Background(), "conv0001")
	if latest == nil || latest.RequestJSON == nil || *latest.RequestJSON != req {
		t.Fatalf("debug JSON not persisted: %+v", latest)
	}

	// embed 失败：不写 embedding / vector，但仍建 chunk。
	f = setupSummaryWorker(t, &syncMockLLM{responses: []llm.Message{{Content: "摘要"}}}, errEmbedder{})
	s := &model.ConversationSummary{ID: "sum-embed-fail-1", ConversationID: "c1", UserID: "u1", SummaryText: "摘要"}
	f.w.buildEmbeddingAndChunks(context.Background(), s)
	if _, ok := f.store.GetVector(model.VectorPrefixSummary + s.ID); ok {
		t.Fatal("failed embed must not write vector")
	}
	if row, err := f.emb.GetByEntity(context.Background(), model.EntityTypeSummary, s.ID); err != nil || row != nil {
		t.Fatalf("failed embed must not write row: %+v %v", row, err)
	}
}
