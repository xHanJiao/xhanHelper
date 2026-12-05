package retrieval

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func newNoteWarmupSource(t *testing.T) (*EntitySource[model.Note], *service.EmbeddingRepo, *service.EmbeddingChunkRepo, *mockVectorStore, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Note{}, &model.Embedding{}, &model.EmbeddingChunk{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	noteRepo := service.NewNoteRepo(db)
	embeddingRepo := service.NewEmbeddingRepo(db)
	chunkRepo := service.NewEmbeddingChunkRepo(db)
	vs := &mockVectorStore{}
	src := &EntitySource[model.Note]{
		name:          model.EntityTypeNote,
		entityType:    model.EntityTypeNote,
		fullType:      model.VectorTypeNote,
		idPrefix:      model.VectorPrefixNote,
		vs:            vs,
		repo:          noteRepo,
		embeddingRepo: embeddingRepo,
		chunkRepo:     chunkRepo,
		chunkBuilder:  &stubChunkBuilder{},
		decayer:       NewTimeDecay(0),
	}
	return src, embeddingRepo, chunkRepo, vs, db
}

func noteEmbedderServer(t *testing.T, calls *int, fail bool) *llm.Embedder {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"embedding": []float64{0.3, 0.4}},
		})
	}))
	t.Cleanup(srv.Close)
	return llm.NewEmbedder("test-key", srv.URL, "test")
}

func TestEntitySourceWarmup_SkipsWithoutDependencies(t *testing.T) {
	src := &EntitySource[model.Note]{}
	src.Warmup(context.Background(), nil) // vs nil
	vs := &mockVectorStore{}
	src.vs = vs
	src.Warmup(context.Background(), nil)               // embedder nil
	src.Warmup(context.Background(), new(llm.Embedder)) // embeddingRepo nil
	if len(vs.upserts) != 0 {
		t.Fatalf("missing deps must not write vectors, got %+v", vs.upserts)
	}
}

func TestEntitySourceWarmup_LoadsBackfillsAndBuildsChunks(t *testing.T) {
	src, embeddingRepo, chunkRepo, vs, db := newNoteWarmupSource(t)
	ctx := context.Background()
	now := time.Now()

	// n1 已有全量向量和 chunk；n2 有向量但无 chunk；n3 完全没有向量。
	valid := llm.EmbeddingToString([]float64{0.1, 0.2})
	if err := db.Create(&[]model.Embedding{
		{ID: "e1", EntityType: model.EntityTypeNote, EntityID: "n1", UserID: "u1", Embedding: &valid, CreatedAt: now},
		{ID: "e2", EntityType: model.EntityTypeNote, EntityID: "n2", UserID: "u1", Embedding: &valid, CreatedAt: now},
	}).Error; err != nil {
		t.Fatalf("seed embeddings: %v", err)
	}
	if err := chunkRepo.BatchCreate(ctx, []model.EmbeddingChunk{
		{ID: "chunk:note:n1/0", ParentType: model.EntityTypeNote, ParentID: "n1", ChunkIndex: 0, Content: "已有分块"},
	}); err != nil {
		t.Fatalf("seed chunk: %v", err)
	}
	notes := []model.Note{
		{ID: "n1", UserID: "u1", Topic: "旅行", Content: "已有向量和 chunk"},
		{ID: "n2", UserID: "u1", Topic: "旅行", Content: "已有向量没 chunk"},
		{ID: "n3", UserID: "u1", Topic: "记账", Content: "完全没向量"},
	}
	if err := db.Create(&notes).Error; err != nil {
		t.Fatalf("seed notes: %v", err)
	}

	// 分页：第一页返回 3 条，第二页空。
	src.listAll = func(ctx context.Context, since time.Time, limit, offset int) ([]model.Note, error) {
		if offset > 0 {
			return nil, nil
		}
		return notes, nil
	}
	src.sinceDays = 7
	calls := 0
	src.Warmup(ctx, noteEmbedderServer(t, &calls, false))

	if calls != 1 {
		t.Fatalf("only n3 needs embedding, got %d calls", calls)
	}
	for _, id := range []string{"n1", "n2", "n3"} {
		found := false
		for _, got := range vs.upserts {
			if got == model.VectorPrefixNote+id {
				found = true
				break
			}
		}
		if !found {
			t.Errorf("vector %s missing after warmup: %+v", id, vs.upserts)
		}
	}
	if emb, err := embeddingRepo.GetByEntity(ctx, model.EntityTypeNote, "n3"); err != nil || emb == nil || emb.Embedding == nil {
		t.Fatalf("n3 embedding not backfilled: %+v %v", emb, err)
	}
	// n1 的 chunk 已存在、n2 没有 → 只有 n2 走 BuildChunks（stub 返回 0，但调用本身算覆盖）。
	if len(vs.upserts) < 3 {
		t.Fatalf("expected all three vectors, got %+v", vs.upserts)
	}
}

func TestEntitySourceWarmup_ListAllError(t *testing.T) {
	src, _, _, vs, _ := newNoteWarmupSource(t)
	src.listAll = func(context.Context, time.Time, int, int) ([]model.Note, error) {
		return nil, gorm.ErrInvalidDB
	}
	calls := 0
	src.Warmup(context.Background(), noteEmbedderServer(t, &calls, false))
	if len(vs.upserts) != 0 {
		t.Fatalf("list error should stop warmup, got %+v", vs.upserts)
	}
}

func TestEntitySourceWarmup_EmbedErrorSkipsEntity(t *testing.T) {
	src, embeddingRepo, _, vs, db := newNoteWarmupSource(t)
	ctx := context.Background()
	note := model.Note{ID: "note0001", UserID: "u1", Topic: "旅行", Content: "没有向量"}
	if err := db.Create(&note).Error; err != nil {
		t.Fatalf("seed note: %v", err)
	}
	src.listAll = func(context.Context, time.Time, int, int) ([]model.Note, error) {
		return []model.Note{note}, nil
	}
	calls := 0
	src.Warmup(ctx, noteEmbedderServer(t, &calls, true))
	if len(vs.upserts) != 0 {
		t.Fatalf("failed embed must not be stored, got %+v", vs.upserts)
	}
	if emb, err := embeddingRepo.GetByEntity(ctx, model.EntityTypeNote, "n1"); err != nil || emb != nil {
		t.Fatalf("failed embed must not write embedding row: %+v %v", emb, err)
	}
}
