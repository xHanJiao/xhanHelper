package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// WarmupImageEmbeddings 三条支线各走一次：加载已有向量、清孤儿、回填「有描述没向量」的老图。
// 用 httptest 假 embedding 端点，避免真外呼。
func TestWarmupImageEmbeddingsLoadsPrunesAndBackfills(t *testing.T) {
	ctx := context.Background()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "test.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.ImageAsset{}, &model.Embedding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	newImg := func(id, desc string) model.ImageAsset {
		return model.ImageAsset{
			ID:          id,
			UserID:      "u1",
			Ext:         "png",
			Mime:        "image/png",
			Source:      model.ImageSourceChat,
			Visibility:  model.ImageVisibilityPrivate,
			Description: desc,
		}
	}
	imgs := []model.ImageAsset{
		newImg("img-a", "一只橘猫"), // 已有向量
		newImg("img-b", "海边日落"), // 有描述但没向量 → 回填
		newImg("img-c", ""),     // 没描述 → 不参与
	}
	if err := db.Create(&imgs).Error; err != nil {
		t.Fatalf("seed images: %v", err)
	}

	vec := llm.EmbeddingToString([]float64{0.1, 0.2})
	for _, id := range []string{"img-a", "img-gone"} { // img-gone 没有对应资产 → 孤儿
		if err := db.Create(&model.Embedding{
			ID:         id,
			EntityType: model.EntityTypeImage,
			EntityID:   id,
			UserID:     "u1",
			Model:      "test",
			Embedding:  &vec,
		}).Error; err != nil {
			t.Fatalf("seed embedding %s: %v", id, err)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"embedding": []float64{0.3, 0.4}},
		})
	}))
	defer srv.Close()

	vs := NewVectorStore()
	embeddingRepo := service.NewEmbeddingRepo(db)
	WarmupImageEmbeddings(ctx, NewVectorSearchAdapter(vs), service.NewImageAssetRepo(db), embeddingRepo,
		llm.NewEmbedder("test-key", srv.URL, "test"))

	for _, id := range []string{"img-a", "img-b"} {
		if _, ok := vs.GetVector(model.VectorPrefixImage + id); !ok {
			t.Errorf("vector %s missing after warmup", id)
		}
	}
	if _, ok := vs.GetVector(model.VectorPrefixImage + "img-gone"); ok {
		t.Error("orphan vector should be pruned from store")
	}
	if got := vs.Size(); got != 2 {
		t.Errorf("vector store size = %d, want 2 (a loaded + b backfilled, orphan pruned)", got)
	}
	if emb, err := embeddingRepo.GetByEntity(ctx, model.EntityTypeImage, "img-gone"); err != nil {
		t.Fatalf("query orphan row: %v", err)
	} else if emb != nil {
		t.Error("orphan embedding row should be deleted")
	}
	if emb, err := embeddingRepo.GetByEntity(ctx, model.EntityTypeImage, "img-b"); err != nil {
		t.Fatalf("query backfilled row: %v", err)
	} else if emb == nil {
		t.Error("backfill should create an embedding row for img-b")
	}
	if emb, err := embeddingRepo.GetByEntity(ctx, model.EntityTypeImage, "img-c"); err != nil {
		t.Fatalf("query undescribed row: %v", err)
	} else if emb != nil {
		t.Error("image without description must not be indexed")
	}
}

// WarmupAll：chunk 分页加载、disabled parent 跳过、坏向量跳过；tool 向量单独加载。
func TestWarmupAll_ChunkAndToolVectors(t *testing.T) {
	ctx := context.Background()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "warmup.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Embedding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	vec := llm.EmbeddingToString([]float64{0.1, 0.2})
	bad := "bad-vector"

	rows := make([]model.Embedding, 0, 206)
	// 201 条有效 chunk，覆盖 200 一页的分页边界。
	for i := 0; i < 201; i++ {
		id := "chunk:note:n" + string(rune('a'+i%26)) + "/" + string(rune('0'+i%10))
		// 保证 key 唯一，用真实索引拼更直观的 ID。
		id = model.ChunkVectorKey("note", "note-"+string(rune('a'+i%26)), i)
		rows = append(rows, model.Embedding{
			ID: id, EntityType: model.EntityTypeChunk, EntityID: id, UserID: "u1", Embedding: &vec,
		})
	}
	rows = append(rows,
		model.Embedding{ID: model.ChunkVectorKey("memory", "m1", 0), EntityType: model.EntityTypeChunk,
			EntityID: model.ChunkVectorKey("memory", "m1", 0), UserID: "u1", Embedding: &vec},
		model.Embedding{ID: "chunk:nil/0", EntityType: model.EntityTypeChunk, EntityID: "chunk:nil/0", UserID: "u1"},
		model.Embedding{ID: "chunk:note:bad/0", EntityType: model.EntityTypeChunk, EntityID: "chunk:note:bad/0", UserID: "u1", Embedding: &bad},
		model.Embedding{ID: "tool-valid", EntityType: model.EntityTypeTool, EntityID: "tool-valid", UserID: "u1", Embedding: &vec},
		model.Embedding{ID: "tool-invalid", EntityType: model.EntityTypeTool, EntityID: "tool-invalid", UserID: "u1", Embedding: &bad},
	)
	if err := db.CreateInBatches(&rows, 100).Error; err != nil {
		t.Fatalf("seed embeddings: %v", err)
	}

	store := NewVectorStore()
	WarmupAll(ctx, NewVectorSearchAdapter(store), service.NewEmbeddingRepo(db), []string{"memory"})

	if store.Size() != 202 { // 201 chunk + 1 tool
		t.Fatalf("unexpected store size: %d", store.Size())
	}
	if _, ok := store.GetVector(model.ChunkVectorKey("memory", "m1", 0)); ok {
		t.Fatal("disabled parent chunk must be skipped")
	}
	if _, ok := store.GetVector("chunk:note:bad/0"); ok {
		t.Fatal("bad embedding must be skipped")
	}
	if v, ok := store.GetVector(model.VectorPrefixTool + "tool-valid"); !ok || len(v) != 2 {
		t.Fatalf("tool vector missing: %v %v", v, ok)
	}
}

func TestWarmupAll_DegradesOnRepoError(t *testing.T) {
	ctx := context.Background()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Embedding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	store := NewVectorStore()
	WarmupAll(ctx, NewVectorSearchAdapter(store), service.NewEmbeddingRepo(db), nil)
	if store.Size() != 0 {
		t.Fatalf("repo error must leave store empty, got %d", store.Size())
	}
}

func TestWarmupImageEmbeddings_PanicsOnNilDeps(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("nil dependency must panic (wiring bug)")
		}
	}()
	WarmupImageEmbeddings(context.Background(), NewVectorSearchAdapter(NewVectorStore()), nil, nil, nil)
}

func TestWarmupImageEmbeddings_EmbedFailureSkipsBackfill(t *testing.T) {
	ctx := context.Background()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "img.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.ImageAsset{}, &model.Embedding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	img := model.ImageAsset{ID: "img-fail", UserID: "u1", Ext: "png", Mime: "image/png",
		Source: model.ImageSourceChat, Visibility: model.ImageVisibilityPrivate, Description: "有描述"}
	if err := db.Create(&img).Error; err != nil {
		t.Fatalf("seed image: %v", err)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer srv.Close()
	vs := NewVectorStore()
	WarmupImageEmbeddings(ctx, NewVectorSearchAdapter(vs), service.NewImageAssetRepo(db),
		service.NewEmbeddingRepo(db), llm.NewEmbedder("k", srv.URL, "test"))
	if _, ok := vs.GetVector(model.VectorPrefixImage + img.ID); ok {
		t.Fatal("failed embed must not be indexed")
	}
}
