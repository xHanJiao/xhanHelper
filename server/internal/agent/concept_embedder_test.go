package agent

import (
	"context"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging/logtest"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// mockEmbedderForChunk 返回固定向量，单测里不调真实嵌入 API。
type mockEmbedderForChunk struct{}

func (m *mockEmbedderForChunk) Embed(_ context.Context, _ string) ([]float64, error) {
	return []float64{0.1, 0.2, 0.3}, nil
}
func (m *mockEmbedderForChunk) ModelName() string { return "mock" }

// GetOrEmbed 的自愈：概念行在、向量行缺失时**补嵌并写回**，不再返回空向量。
// 这是线上 `embed existing topic "房产投资" error: <nil> (skip)` 的根因
// ——孤儿概念行永久用不了，见 docs/bugs/037。
func TestGetOrEmbed_SelfHealsMissingVector(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.ConceptEmbedding{}, &model.Embedding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	conceptRepo := service.NewConceptEmbeddingRepo(db)
	embeddingRepo := service.NewEmbeddingRepo(db)
	svc := &ConceptEmbedService{conceptRepo: conceptRepo, embeddingRepo: embeddingRepo, embedder: &mockEmbedderForChunk{}}

	// 造一条「有概念行、无向量行」的孤儿——正是线上那条 "房产投资" 的状态。
	if err := conceptRepo.Create(context.Background(), &model.ConceptEmbedding{
		ID: "c1", Type: "topic", Value: "房产投资", UserID: "u1",
	}); err != nil {
		t.Fatalf("create concept: %v", err)
	}

	vec, err := svc.GetOrEmbed(context.Background(), "topic", "房产投资", "u1")
	if err != nil {
		t.Fatalf("孤儿概念行必须自愈，不该报错: %v", err)
	}
	if len(vec) == 0 {
		t.Fatal("孤儿概念行必须补嵌，不能返回空向量")
	}

	// 向量必须写回（否则下次还是孤儿）。
	emb, err := embeddingRepo.GetByEntity(context.Background(), model.EntityTypeConcept, "c1")
	if err != nil {
		t.Fatalf("get embedding: %v", err)
	}
	if emb == nil || emb.Embedding == nil || *emb.Embedding == "" {
		t.Fatalf("补嵌后向量必须写回: %+v", emb)
	}

	// 写回后第二次调用走缓存：把 embedder 换成会失败的，仍应拿到向量。
	svc.embedder = failingEmbedder{}
	if vec2, err := svc.GetOrEmbed(context.Background(), "topic", "房产投资", "u1"); err != nil || len(vec2) == 0 {
		t.Fatalf("第二次应命中缓存、不再调 embedder: vec=%v err=%v", vec2, err)
	}
}

// failingEmbedder 任何嵌入都报错，用来证明"没有落在嵌入调用上"。
type failingEmbedder struct{}

func (failingEmbedder) Embed(context.Context, string) ([]float64, error) {
	return nil, gorm.ErrInvalidDB
}
func (failingEmbedder) ModelName() string { return "failing" }

// embedder 返回空向量（API 返 200 但没带向量）时必须**报错且不写回**：
// 写回 "[]" 会让下次读出来还是空、判「重新嵌入」——变成每次调用都打一次网络请求（见 docs/bugs/037）。
func TestGetOrEmbed_RejectsEmptyVector(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.ConceptEmbedding{}, &model.Embedding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	conceptRepo := service.NewConceptEmbeddingRepo(db)
	embeddingRepo := service.NewEmbeddingRepo(db)
	svc := &ConceptEmbedService{conceptRepo: conceptRepo, embeddingRepo: embeddingRepo, embedder: emptyEmbedder{}}

	if _, err := svc.GetOrEmbed(context.Background(), "topic", "新主题", "u1"); err == nil {
		t.Fatal("空向量必须报错，不能当成功返回")
	}
	// 不能把 "[]" 写进库。
	c, err := conceptRepo.GetByValue(context.Background(), "topic", "新主题", "u1")
	if err != nil {
		t.Fatalf("get concept: %v", err)
	}
	if c != nil {
		if emb, err := embeddingRepo.GetByEntity(context.Background(), model.EntityTypeConcept, c.ID); err != nil {
			t.Fatalf("get embedding: %v", err)
		} else if emb != nil && emb.Embedding != nil {
			t.Errorf("空向量不该写回，却写了: %q", *emb.Embedding)
		}
	}
}

// emptyEmbedder 成功返回一个空向量（模拟 Embed 的 `return result.Data.Embedding, nil` 在字段缺失时）。
type emptyEmbedder struct{}

func (emptyEmbedder) Embed(context.Context, string) ([]float64, error) { return []float64{}, nil }
func (emptyEmbedder) ModelName() string                                { return "empty" }

func conceptFixture(t *testing.T) (*service.ConceptEmbeddingRepo, *service.EmbeddingRepo, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.ConceptEmbedding{}, &model.Embedding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return service.NewConceptEmbeddingRepo(db), service.NewEmbeddingRepo(db), db
}

func TestGetOrEmbed_EmptyValueIsNoop(t *testing.T) {
	conceptRepo, embeddingRepo, _ := conceptFixture(t)
	svc := &ConceptEmbedService{conceptRepo: conceptRepo, embeddingRepo: embeddingRepo, embedder: &mockEmbedderForChunk{}}
	vec, err := svc.GetOrEmbed(context.Background(), "topic", "", "u1")
	if err != nil || vec != nil {
		t.Fatalf("empty value should return nil,nil; got %v,%v", vec, err)
	}
}

func TestGetOrEmbed_ExistingValidVectorSkipsEmbedder(t *testing.T) {
	conceptRepo, embeddingRepo, _ := conceptFixture(t)
	ctx := context.Background()
	concept := &model.ConceptEmbedding{ID: "c1", Type: "topic", Value: "房产", UserID: "u1"}
	if err := conceptRepo.Create(ctx, concept); err != nil {
		t.Fatalf("create concept: %v", err)
	}
	raw := llm.EmbeddingToString([]float64{0.4, 0.5})
	if err := embeddingRepo.Upsert(ctx, &model.Embedding{
		ID: "c1", EntityType: model.EntityTypeConcept, EntityID: "c1", UserID: "u1", Embedding: &raw,
	}); err != nil {
		t.Fatalf("seed embedding: %v", err)
	}
	svc := &ConceptEmbedService{conceptRepo: conceptRepo, embeddingRepo: embeddingRepo, embedder: failingEmbedder{}}
	vec, err := svc.GetOrEmbed(ctx, "topic", "房产", "u1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(vec) != 2 || vec[0] != 0.4 || vec[1] != 0.5 {
		t.Fatalf("cached vector mismatch: %v", vec)
	}
}

func TestGetOrEmbed_CorruptVectorReembeds(t *testing.T) {
	conceptRepo, embeddingRepo, _ := conceptFixture(t)
	ctx := context.Background()
	concept := &model.ConceptEmbedding{ID: "c1", Type: "topic", Value: "房产", UserID: "u1"}
	if err := conceptRepo.Create(ctx, concept); err != nil {
		t.Fatalf("create concept: %v", err)
	}
	bad := "not-an-embedding"
	if err := embeddingRepo.Upsert(ctx, &model.Embedding{
		ID: "c1", EntityType: model.EntityTypeConcept, EntityID: "c1", UserID: "u1", Embedding: &bad,
	}); err != nil {
		t.Fatalf("seed embedding: %v", err)
	}
	svc := &ConceptEmbedService{conceptRepo: conceptRepo, embeddingRepo: embeddingRepo, embedder: &mockEmbedderForChunk{}}
	vec, err := svc.GetOrEmbed(ctx, "topic", "房产", "u1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(vec) == 0 {
		t.Fatal("corrupt vector should be re-embedded")
	}
	emb, err := embeddingRepo.GetByEntity(ctx, model.EntityTypeConcept, "c1")
	if err != nil || emb == nil || emb.Embedding == nil {
		t.Fatalf("re-embedded vector must be persisted: %+v %v", emb, err)
	}
	if *emb.Embedding == bad {
		t.Fatal("corrupt vector was not overwritten")
	}
}

func TestGetOrEmbed_RepoError(t *testing.T) {
	conceptRepo, embeddingRepo, db := conceptFixture(t)
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	svc := &ConceptEmbedService{conceptRepo: conceptRepo, embeddingRepo: embeddingRepo, embedder: &mockEmbedderForChunk{}}
	if _, err := svc.GetOrEmbed(context.Background(), "topic", "房产", "u1"); err == nil {
		t.Fatal("repo error must surface")
	}
}

func TestGetOrEmbed_EmbedError(t *testing.T) {
	conceptRepo, embeddingRepo, _ := conceptFixture(t)
	svc := &ConceptEmbedService{conceptRepo: conceptRepo, embeddingRepo: embeddingRepo, embedder: failingEmbedder{}}
	if _, err := svc.GetOrEmbed(context.Background(), "topic", "新主题", "u1"); err == nil {
		t.Fatal("embed error must surface")
	}
}

func TestEmbedAndSave_EmbeddingWriteFailureDoesNotBlock(t *testing.T) {
	conceptRepo, _, _ := conceptFixture(t)
	closedDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := closedDB.AutoMigrate(&model.Embedding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	sqlDB, err := closedDB.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	svc := &ConceptEmbedService{
		conceptRepo: conceptRepo, embeddingRepo: service.NewEmbeddingRepo(closedDB), embedder: &mockEmbedderForChunk{},
	}
	vec, err := svc.GetOrEmbed(context.Background(), "topic", "新主题", "u1")
	if err != nil {
		t.Fatalf("向量写回失败不应阻断调用方: %v", err)
	}
	if len(vec) == 0 {
		t.Fatal("expected vector even when persistence fails")
	}
}

func TestEnsureTopicEmbedded_CreatesOnce(t *testing.T) {
	conceptRepo, embeddingRepo, _ := conceptFixture(t)
	svc := &ConceptEmbedService{conceptRepo: conceptRepo, embeddingRepo: embeddingRepo, embedder: &mockEmbedderForChunk{}}
	ctx := context.Background()
	svc.EnsureTopicEmbedded(ctx, "u1", "旅行", model.EntityTypeMemory, "m1")
	svc.EnsureTopicEmbedded(ctx, "u1", "旅行", model.EntityTypeMemory, "m2")

	concept, err := conceptRepo.GetByValue(ctx, "topic", "旅行", "u1")
	if err != nil || concept == nil {
		t.Fatalf("concept not created: %+v %v", concept, err)
	}
	if concept.ParentType != model.EntityTypeMemory || concept.ParentID != "m1" {
		t.Errorf("first parent should win, got %+v", concept)
	}
	emb, err := embeddingRepo.GetByEntity(ctx, model.EntityTypeConcept, concept.ID)
	if err != nil || emb == nil || emb.Embedding == nil {
		t.Fatalf("embedding not written: %+v %v", emb, err)
	}
}

func TestEnsureTopicEmbedded_EmptyNoop(t *testing.T) {
	conceptRepo, embeddingRepo, _ := conceptFixture(t)
	svc := &ConceptEmbedService{conceptRepo: conceptRepo, embeddingRepo: embeddingRepo, embedder: &mockEmbedderForChunk{}}
	svc.EnsureTopicEmbedded(context.Background(), "u1", "", model.EntityTypeMemory, "m1")
	list, err := conceptRepo.ListByType(context.Background(), "topic", "u1")
	if err != nil || len(list) != 0 {
		t.Fatalf("empty topic must not create concept: %v %v", list, err)
	}
}

func TestEnsureTopicEmbedded_EmbedErrorsLeaveConceptUnvectorized(t *testing.T) {
	for name, emb := range map[string]appEmbedder{"error": failingEmbedder{}, "empty": emptyEmbedder{}} {
		t.Run(name, func(t *testing.T) {
			conceptRepo, embeddingRepo, _ := conceptFixture(t)
			svc := &ConceptEmbedService{conceptRepo: conceptRepo, embeddingRepo: embeddingRepo, embedder: emb}
			ctx := context.Background()
			svc.EnsureTopicEmbedded(ctx, "u1", "旅行", model.EntityTypeMemory, "m1")
			concept, err := conceptRepo.GetByValue(ctx, "topic", "旅行", "u1")
			if err != nil || concept == nil {
				t.Fatalf("concept should still be created: %+v %v", concept, err)
			}
			embRow, err := embeddingRepo.GetByEntity(ctx, model.EntityTypeConcept, concept.ID)
			if err != nil {
				t.Fatalf("get embedding: %v", err)
			}
			if embRow != nil && embRow.Embedding != nil {
				t.Fatalf("failed/empty embed must not write a vector: %q", *embRow.Embedding)
			}
		})
	}
}

// appEmbedder 是测试里可注入的 app.Embedder 别名，避免两个 map 分支类型不一致。
type appEmbedder interface {
	Embed(context.Context, string) ([]float64, error)
	ModelName() string
}

func TestEnsureTagsEmbedded_Noop(t *testing.T) {
	conceptRepo, embeddingRepo, _ := conceptFixture(t)
	svc := &ConceptEmbedService{conceptRepo: conceptRepo, embeddingRepo: embeddingRepo, embedder: &mockEmbedderForChunk{}}
	svc.EnsureTagsEmbedded(context.Background(), "u1", "a,b", model.EntityTypeMemory, "m1")
	list, err := conceptRepo.ListByType(context.Background(), "tag", "u1")
	if err != nil || len(list) != 0 {
		t.Fatalf("tags path must stay retired: %v %v", list, err)
	}
}

// concept 日志只记 value 长度，不含 topic/tag 正文。
func TestConceptEmbedLogsNoValue(t *testing.T) {
	ctx := context.Background()
	conceptRepo, embeddingRepo, _ := conceptFixture(t)
	svc := &ConceptEmbedService{conceptRepo: conceptRepo, embeddingRepo: embeddingRepo, embedder: &mockEmbedderForChunk{}}

	logs := logtest.Capture(t)
	if _, err := svc.GetOrEmbed(ctx, "topic", "SECRET_CONCEPT_NEW", "u1"); err != nil {
		t.Fatalf("get-or-embed: %v", err)
	}
	if strings.Contains(logs.String(), "SECRET_CONCEPT") {
		t.Fatalf("GetOrEmbed 日志泄漏概念正文: %s", logs.String())
	}

	// 孤儿概念行补嵌路径
	if err := conceptRepo.Create(ctx, &model.ConceptEmbedding{ID: "c2", Type: "topic", Value: "SECRET_CONCEPT_ORPHAN", UserID: "u1"}); err != nil {
		t.Fatalf("create concept: %v", err)
	}
	logs.Reset()
	if _, err := svc.GetOrEmbed(ctx, "topic", "SECRET_CONCEPT_ORPHAN", "u1"); err != nil {
		t.Fatalf("heal: %v", err)
	}
	if strings.Contains(logs.String(), "SECRET_CONCEPT") {
		t.Fatalf("补嵌日志泄漏概念正文: %s", logs.String())
	}

	// 嵌入失败 / 空向量路径
	if err := conceptRepo.Create(ctx, &model.ConceptEmbedding{ID: "c3", Type: "topic", Value: "SECRET_CONCEPT_CORRUPT", UserID: "u1"}); err != nil {
		t.Fatalf("create concept: %v", err)
	}
	bad := "not-an-embedding"
	if err := embeddingRepo.Upsert(ctx, &model.Embedding{
		ID: "c3", EntityType: model.EntityTypeConcept, EntityID: "c3", UserID: "u1", Embedding: &bad,
	}); err != nil {
		t.Fatalf("seed embedding: %v", err)
	}
	svc.embedder = failingEmbedder{}
	logs.Reset()
	if _, err := svc.GetOrEmbed(ctx, "topic", "SECRET_CONCEPT_CORRUPT", "u1"); err == nil {
		t.Fatal("failing embedder 应报错")
	}
	if strings.Contains(logs.String(), "SECRET_CONCEPT") {
		t.Fatalf("嵌入失败日志泄漏概念正文: %s", logs.String())
	}

	svc.embedder = emptyEmbedder{}
	logs.Reset()
	if _, err := svc.GetOrEmbed(ctx, "topic", "SECRET_CONCEPT_EMPTY", "u1"); err == nil {
		t.Fatal("空向量应报错")
	} else if strings.Contains(err.Error(), "SECRET_CONCEPT_EMPTY") {
		t.Fatalf("空向量错误值泄漏概念正文: %v", err)
	}
	if strings.Contains(logs.String(), "SECRET_CONCEPT") {
		t.Fatalf("空向量日志泄漏概念正文: %s", logs.String())
	}
}

// ensureEmbedded 路径（成功 / 空向量 / 嵌入失败）日志只记长度，不含 topic 正文。
func TestEnsureTopicEmbeddedLogsNoValue(t *testing.T) {
	ctx := context.Background()
	conceptRepo, embeddingRepo, _ := conceptFixture(t)
	svc := &ConceptEmbedService{conceptRepo: conceptRepo, embeddingRepo: embeddingRepo, embedder: &mockEmbedderForChunk{}}
	logs := logtest.Capture(t)

	svc.EnsureTopicEmbedded(ctx, "u1", "SECRET_ENSURE_OK", model.EntityTypeMemory, "m1")
	if strings.Contains(logs.String(), "SECRET_ENSURE") {
		t.Fatalf("成功补嵌日志泄漏正文: %s", logs.String())
	}

	svc.embedder = emptyEmbedder{}
	logs.Reset()
	svc.EnsureTopicEmbedded(ctx, "u1", "SECRET_ENSURE_EMPTY", model.EntityTypeMemory, "m1")
	if strings.Contains(logs.String(), "SECRET_ENSURE") {
		t.Fatalf("空向量日志泄漏正文: %s", logs.String())
	}

	svc.embedder = failingEmbedder{}
	logs.Reset()
	svc.EnsureTopicEmbedded(ctx, "u1", "SECRET_ENSURE_FAIL", model.EntityTypeMemory, "m1")
	if strings.Contains(logs.String(), "SECRET_ENSURE") {
		t.Fatalf("嵌入失败日志泄漏正文: %s", logs.String())
	}
}
