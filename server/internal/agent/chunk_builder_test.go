package agent

import (
	"context"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/app"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// mockVSForChunk 记录 Upsert/Delete 调用，用于验证 chunk 的写入行为。
// mockEmbedderForChunk 见 concept_embedder_test.go（同包共用）。
type mockVSForChunk struct {
	upserted map[string]bool
	deleted  map[string]bool
	meta     map[string]map[string]string
}

func (m *mockVSForChunk) Upsert(id string, vec []float64, metadata map[string]string) {
	m.upserted[id] = true
	m.meta[id] = metadata
}
func (m *mockVSForChunk) Search(query []float64, topK int, filter app.VectorFilter) []app.VectorMatch {
	return nil
}
func (m *mockVSForChunk) GetVector(id string) ([]float64, bool) { return nil, false }
func (m *mockVSForChunk) Delete(id string)                      { m.deleted[id] = true }
func (m *mockVSForChunk) Size() int                             { return 0 }

type chunkBuilderFixture struct {
	builder *ChunkBuilder
	vs      *mockVSForChunk
	db      *gorm.DB
}

// setupChunkBuilder 初始化测试环境：SQLite 内存库 + mock embedder + mock 向量库
func setupChunkBuilder(t *testing.T) *chunkBuilderFixture {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.EmbeddingChunk{}, &model.Embedding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}

	chunkRepo := service.NewEmbeddingChunkRepo(db)
	embeddingRepo := service.NewEmbeddingRepo(db)
	vs := &mockVSForChunk{
		upserted: make(map[string]bool),
		deleted:  make(map[string]bool),
		meta:     make(map[string]map[string]string),
	}

	builder := &ChunkBuilder{
		embedder:      &mockEmbedderForChunk{},
		chunkRepo:     chunkRepo,
		embeddingRepo: embeddingRepo,
		vectorStore:   vs,
	}

	return &chunkBuilderFixture{builder: builder, vs: vs, db: db}
}

// TestBuildChunks_DisabledParent：禁用父类型直接短路，不嵌入、不写库、不写向量库。
func TestBuildChunks_DisabledParent(t *testing.T) {
	fx := setupChunkBuilder(t)
	fx.builder.disabledParents = map[string]bool{"memory": true}

	n, err := fx.builder.BuildChunks(context.Background(), "u0000001", "memory", "m0000001", "第一句。第二句。", nil)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 0 {
		t.Fatalf("expected 0 chunks for disabled parent, got %d", n)
	}
	if len(fx.vs.upserted) != 0 {
		t.Fatalf("expected no vector upserts, got %d", len(fx.vs.upserted))
	}
}

// errEmbedder 固定返回错误，用来验证 BuildChunks 不吞嵌入失败。
type errEmbedder struct{}

func (errEmbedder) Embed(_ context.Context, _ string) ([]float64, error) {
	return nil, context.Canceled
}
func (errEmbedder) ModelName() string { return "err" }

func TestBuildChunks_PersistsChunksEmbeddingsAndVectors(t *testing.T) {
	fx := setupChunkBuilder(t)
	n, err := fx.builder.BuildChunks(context.Background(), "u1", "memory", "m0000001",
		"第一句内容。第二句内容。", map[string]string{"source": "chat", "type": "override"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if n != 2 {
		t.Fatalf("expected 2 chunks, got %d", n)
	}

	var chunks []model.EmbeddingChunk
	if err := fx.db.Find(&chunks).Error; err != nil {
		t.Fatalf("list chunks: %v", err)
	}
	if len(chunks) != 2 {
		t.Fatalf("expected 2 chunk rows, got %d", len(chunks))
	}
	if chunks[0].Content != "第一句内容" || chunks[1].Content != "第二句内容" {
		t.Errorf("chunk contents wrong: %+v", chunks)
	}

	var embs []model.Embedding
	if err := fx.db.Find(&embs).Error; err != nil {
		t.Fatalf("list embeddings: %v", err)
	}
	if len(embs) != 2 {
		t.Fatalf("expected 2 embedding rows, got %d", len(embs))
	}
	// 基础 metadata 键不能被调用方覆盖；自定义键保留。
	if !fx.vs.upserted[model.ChunkVectorKey("memory", "m0000001", 0)] {
		t.Errorf("chunk 0 must be upserted into vector store")
	}
	vec, ok := fx.vs.meta[model.ChunkVectorKey("memory", "m0000001", 0)]
	if !ok {
		t.Fatal("chunk metadata missing")
	}
	if vec["type"] != model.VectorTypeChunk || vec["source"] != "chat" {
		t.Errorf("chunk metadata wrong: %+v", vec)
	}
}

func TestBuildChunks_NoSentences(t *testing.T) {
	fx := setupChunkBuilder(t)
	for _, text := range []string{"", "a。", " \n\t "} {
		n, err := fx.builder.BuildChunks(context.Background(), "u1", "memory", "m0000001", text, nil)
		if err != nil || n != 0 {
			t.Errorf("text %q: expected 0/nil, got %d/%v", text, n, err)
		}
	}
}

func TestBuildChunks_EmbedErrorAborts(t *testing.T) {
	fx := setupChunkBuilder(t)
	fx.builder.embedder = errEmbedder{}
	n, err := fx.builder.BuildChunks(context.Background(), "u1", "memory", "m0000001", "第一句。第二句。", nil)
	if err == nil {
		t.Fatal("embed error must surface")
	}
	if n != 0 {
		t.Fatalf("no chunk should be reported on first embed failure, got %d", n)
	}
}

func TestBuildChunks_ChunkBatchCreateError(t *testing.T) {
	fx := setupChunkBuilder(t)
	sqlDB, err := fx.db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}
	if _, err := fx.builder.BuildChunks(context.Background(), "u1", "memory", "m0000001", "第一句。", nil); err == nil {
		t.Fatal("chunk batch create error must surface")
	}
}

func TestBuildChunks_EmbeddingUpsertError(t *testing.T) {
	fx := setupChunkBuilder(t)
	// chunk 写 A 库、embedding 写已关闭的 B 库：验证第二步失败会返回错误。
	otherDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open other db: %v", err)
	}
	if err := otherDB.AutoMigrate(&model.Embedding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sqlDB, err := otherDB.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	fx.builder.embeddingRepo = service.NewEmbeddingRepo(otherDB)
	if _, err := fx.builder.BuildChunks(context.Background(), "u1", "memory", "m0000001", "第一句。", nil); err == nil {
		t.Fatal("embedding upsert error must surface")
	}
}

func TestSplitSentences(t *testing.T) {
	got := splitSentences(" 第一句。第二句！ 第三句？\n第四句 ")
	want := []string{"第一句", "第二句", "第三句", "第四句"}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("sentence %d: got %q, want %q", i, got[i], want[i])
		}
	}
	if got := splitSentences("。。。"); len(got) != 0 {
		t.Errorf("short fragments must be dropped, got %v", got)
	}
}

func TestBuildChunkMeta(t *testing.T) {
	md := buildChunkMeta("memory", "m1", "u1", map[string]string{
		"type": "hijack", "parent_id": "other", "topic": "睡眠",
	})
	if md["type"] != model.VectorTypeChunk || md["parent_id"] != "m1" {
		t.Errorf("base keys must not be overridden: %+v", md)
	}
	if md["parent_type"] != "memory" || md["user_id"] != "u1" || md["topic"] != "睡眠" {
		t.Errorf("metadata wrong: %+v", md)
	}
}
