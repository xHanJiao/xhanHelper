package retrieval

import (
	"context"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type historyFixture struct {
	src      *HistorySource
	msgRepo  *service.MessageRepo
	embRepo  *service.EmbeddingRepo
	db       *gorm.DB
	mock     *mockVectorStore
	messages []model.Message
}

func setupHistorySource(t *testing.T) *historyFixture {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Message{}, &model.Embedding{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	embRepo := service.NewEmbeddingRepo(db)
	mock := &mockVectorStore{}
	return &historyFixture{
		src:     NewHistorySource(mock, msgRepo, embRepo, NewTimeDecay(0), 0),
		msgRepo: msgRepo,
		embRepo: embRepo,
		db:      db,
		mock:    mock,
	}
}

func (f *historyFixture) seedMessage(t *testing.T, msg model.Message) {
	t.Helper()
	msg.Status = model.MsgStatusNormal
	if err := f.db.Create(&msg).Error; err != nil {
		t.Fatalf("seed message %s: %v", msg.ID, err)
	}
}

func messageResult(id, userID string, score float64) SearchResult {
	return SearchResult{
		ID:    model.VectorPrefixMessage + id,
		Score: score,
		Metadata: map[string]string{
			"type":    model.VectorTypeMessage,
			"user_id": userID,
		},
	}
}

// Fetch 全链路：向量命中 → 查消息 → 扩展整轮 → 补前一条 user 消息 → 过滤阈值/限额。
func TestHistorySource_FetchBuildsRoundWithPreviousUserMessage(t *testing.T) {
	f := setupHistorySource(t)
	now := time.Now()
	conv := "c1"
	f.seedMessage(t, model.Message{ID: "u0", ConversationID: conv, UserID: "u1", Role: "user", Content: "上周的计划", CreatedAt: now.Add(-2 * time.Hour)})
	f.seedMessage(t, model.Message{ID: "u1", ConversationID: conv, UserID: "u1", Role: "user", Content: "这周改计划了", CreatedAt: now.Add(-time.Hour)})
	f.seedMessage(t, model.Message{ID: "a1", ConversationID: conv, UserID: "u1", Role: "assistant", Content: "好的", CreatedAt: now.Add(-time.Hour + time.Second)})

	f.mock.results = []SearchResult{messageResult("u1", "u1", 0.9)}
	packets, nearMiss, err := f.src.Fetch(context.Background(), SearchOptions{
		UserID: "u1", Embedding: []float64{1},
		History: SourceConfig{Threshold: 0.5, Limit: 5},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(nearMiss) != 0 {
		t.Errorf("unexpected near miss: %+v", nearMiss)
	}
	if len(packets) != 1 {
		t.Fatalf("expected 1 packet, got %d", len(packets))
	}
	meta, ok := packets[0].Meta.(HistoryMeta)
	if !ok {
		t.Fatal("expected HistoryMeta")
	}
	if len(meta.Messages) != 3 {
		t.Fatalf("expected prev + user + assistant = 3 messages, got %d", len(meta.Messages))
	}
	if meta.Messages[0].ID != "u0" || meta.Messages[1].ID != "u1" || meta.Messages[2].ID != "a1" {
		t.Errorf("round order wrong: %+v", meta.Messages)
	}
	if meta.HitDate == nil || !meta.HitDate.Equal(now.Add(-time.Hour)) {
		t.Errorf("HitDate wrong: %v", meta.HitDate)
	}
}

// filterHits 的各类丢弃原因都要落 nearMiss，而不是静默消失。
func TestHistorySource_FetchNearMissReasons(t *testing.T) {
	f := setupHistorySource(t)
	now := time.Now()
	f.seedMessage(t, model.Message{ID: "other", ConversationID: "c1", UserID: "u2", Role: "user", Content: "别人的", CreatedAt: now})
	f.seedMessage(t, model.Message{ID: "u1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "我的", CreatedAt: now})
	f.seedMessage(t, model.Message{ID: "a1", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "回复", CreatedAt: now.Add(time.Second)})

	results := []SearchResult{
		{ID: "not-prefixed", Score: 0.9, Metadata: map[string]string{"type": model.VectorTypeMessage, "user_id": "u1"}},
		messageResult("missing", "u1", 0.9),
		messageResult("other", "u1", 0.9), // 向量 metadata 说是 u1，但消息属于 u2
		messageResult("u1", "u1", 0.2),    // 低于阈值
		messageResult("a1", "u1", 0.9),    // 命中 assistant：拿不到以 user 开头的 round
	}
	for _, r := range results {
		if r.Metadata == nil {
			r.Metadata = map[string]string{}
		}
		r.Metadata["type"] = model.VectorTypeMessage
		r.Metadata["user_id"] = "u1"
		f.mock.results = append(f.mock.results, r)
	}

	packets, nearMiss, err := f.src.Fetch(context.Background(), SearchOptions{
		UserID: "u1", Embedding: []float64{1},
		History: SourceConfig{Threshold: 0.5, Limit: 5},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(packets) != 0 {
		t.Fatalf("expected no packets, got %+v", packets)
	}
	reasons := map[string]int{}
	for _, n := range nearMiss {
		reasons[n.Reason]++
	}
	for _, want := range []string{"wrong_prefix", "db_not_found", "not_owner", "below_threshold", "round_empty"} {
		if reasons[want] != 1 {
			t.Errorf("reason %s: got %d, all=%+v", want, reasons[want], nearMiss)
		}
	}
}

func TestHistorySource_FetchExcludeAndLimit(t *testing.T) {
	f := setupHistorySource(t)
	now := time.Now()
	for i, id := range []string{"u1", "u2"} {
		conv := "c" + id
		f.seedMessage(t, model.Message{ID: id, ConversationID: conv, UserID: "u1", Role: "user", Content: "内容", CreatedAt: now.Add(time.Duration(i) * time.Minute)})
		f.seedMessage(t, model.Message{ID: "a" + id, ConversationID: conv, UserID: "u1", Role: "assistant", Content: "回复", CreatedAt: now.Add(time.Duration(i)*time.Minute + time.Second)})
	}
	f.mock.results = []SearchResult{
		messageResult("u1", "u1", 0.9),
		messageResult("u2", "u1", 0.8),
	}

	packets, nearMiss, err := f.src.Fetch(context.Background(), SearchOptions{
		UserID: "u1", Embedding: []float64{1},
		History:       SourceConfig{Threshold: 0.5, Limit: 1},
		ExcludeMsgIDs: map[string]bool{"u1": true},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(packets) != 1 || packets[0].ID != "u2" {
		t.Fatalf("excluded/limit result wrong: %+v", packets)
	}
	// u1 被排除；u2 正常。
	if len(nearMiss) != 1 || nearMiss[0].Reason != "already_in_context" {
		t.Errorf("unexpected near miss: %+v", nearMiss)
	}

	// 限额：两条都通过 → 只留 1 条，另一条记 over_limit。
	f.mock.results = []SearchResult{
		messageResult("u1", "u1", 0.9),
		messageResult("u2", "u1", 0.8),
	}
	packets, nearMiss, err = f.src.Fetch(context.Background(), SearchOptions{
		UserID: "u1", Embedding: []float64{1},
		History: SourceConfig{Threshold: 0.5, Limit: 1},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(packets) != 1 || packets[0].ID != "u1" {
		t.Fatalf("top limit wrong: %+v", packets)
	}
	if len(nearMiss) != 1 || nearMiss[0].Reason != "over_limit" {
		t.Errorf("expected over_limit near miss, got %+v", nearMiss)
	}
}

func TestHistorySource_FetchEmptyStore(t *testing.T) {
	f := setupHistorySource(t)
	packets, nearMiss, err := f.src.Fetch(context.Background(), SearchOptions{UserID: "u1", Embedding: []float64{1}})
	if err != nil || packets != nil || nearMiss != nil {
		t.Fatalf("empty store should return nils: %+v %+v %v", packets, nearMiss, err)
	}
}

func TestHistorySource_WarmupLoadsPersistedVectors(t *testing.T) {
	f := setupHistorySource(t)
	ctx := context.Background()
	now := time.Now()
	valid := llm.EmbeddingToString([]float64{0.1, 0.2})
	bad := "not-a-vector"
	rows := []model.Embedding{
		{ID: "e1", EntityType: model.EntityTypeMessage, EntityID: "m1", UserID: "u1", Embedding: &valid, CreatedAt: now},
		{ID: "e2", EntityType: model.EntityTypeMessage, EntityID: "m2", UserID: "u1", Embedding: nil, CreatedAt: now},
		{ID: "e3", EntityType: model.EntityTypeMessage, EntityID: "m3", UserID: "u1", Embedding: &bad, CreatedAt: now},
		{ID: "e4", EntityType: model.EntityTypeMessage, EntityID: "missing-msg", UserID: "u1", Embedding: &valid, CreatedAt: now},
	}
	if err := f.db.Create(&rows).Error; err != nil {
		t.Fatalf("seed embeddings: %v", err)
	}

	// 归属查询需要消息存在：m1 存在、m3 存在但向量损坏；m2 无消息（其 embedding 为 nil）。
	f.seedMessage(t, model.Message{ID: "m1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "x"})
	f.seedMessage(t, model.Message{ID: "m3", ConversationID: "c1", UserID: "u1", Role: "user", Content: "x"})

	// retentionDays=0 → ListByType 路径。
	f.src.Warmup(ctx, nil)
	if len(f.mock.upserts) != 1 || f.mock.upserts[0] != model.VectorPrefixMessage+"m1" {
		t.Fatalf("warmup should load only the valid embedding, got %+v", f.mock.metas)
	}
	if f.mock.metas[0]["conv_id"] != "c1" {
		t.Fatalf("warmup must attach conv_id metadata, got %+v", f.mock.metas[0])
	}

	// retentionDays>0 → ListByTypeSince 路径。
	f.mock.upserts = nil
	f.src = NewHistorySource(f.mock, f.msgRepo, f.embRepo, NewTimeDecay(0), 30)
	f.src.Warmup(ctx, nil)
	if len(f.mock.upserts) != 1 {
		t.Fatalf("retention warmup should still load recent row, got %+v", f.mock.upserts)
	}
}

func TestHistorySource_WarmupSkipsPageOnConversationLookupError(t *testing.T) {
	f := setupHistorySource(t)
	valid := llm.EmbeddingToString([]float64{0.1, 0.2})
	if err := f.db.Create(&model.Embedding{ID: "e1", EntityType: model.EntityTypeMessage, EntityID: "m1", UserID: "u1", Embedding: &valid, CreatedAt: time.Now()}).Error; err != nil {
		t.Fatalf("seed embedding: %v", err)
	}
	if err := f.db.Migrator().DropTable(&model.Message{}); err != nil {
		t.Fatalf("drop messages: %v", err)
	}
	f.src.Warmup(context.Background(), nil) // 查归属失败：只跳过本页，不 panic、不 Upsert
	if len(f.mock.upserts) != 0 {
		t.Fatalf("conversation lookup error should skip page, got upserts=%+v", f.mock.upserts)
	}
}

func TestHistorySource_WarmupDegradesOnRepoError(t *testing.T) {
	f := setupHistorySource(t)
	sqlDB, err := f.db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	f.src.Warmup(context.Background(), nil) // 不应 panic
	if len(f.mock.upserts) != 0 {
		t.Fatalf("no vectors should load on error, got %+v", f.mock.upserts)
	}
}

func TestHistorySource_WarmupPanicsWithoutConfig(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("nil store/repo must panic (wiring bug), not silently skip")
		}
	}()
	(&HistorySource{}).Warmup(context.Background(), nil)
}

// ===== SimpleHistorySource =====

func TestSimpleHistorySource_Fetch(t *testing.T) {
	f := setupHistorySource(t)
	now := time.Now()
	f.seedMessage(t, model.Message{ID: "u1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "我的发言", CreatedAt: now})
	f.seedMessage(t, model.Message{ID: "a1", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "助手回复", CreatedAt: now.Add(time.Second)})

	src := NewSimpleHistorySource(f.mock, f.msgRepo)
	f.mock.results = []SearchResult{
		messageResult("u1", "u1", 0.9),
		messageResult("a1", "u1", 0.8),
		messageResult("missing", "u1", 0.7),
	}
	packets, nearMiss, err := src.Fetch(context.Background(), SearchOptions{
		UserID: "u1", Embedding: []float64{1},
		History: SourceConfig{Threshold: 0.5, Limit: 5},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(nearMiss) != 0 {
		t.Errorf("unexpected near miss: %+v", nearMiss)
	}
	if len(packets) != 1 || packets[0].ID != "u1" {
		t.Fatalf("only the user message should be returned: %+v", packets)
	}
	meta, ok := packets[0].Meta.(MessageMeta)
	if !ok || meta.Content != "我的发言" || meta.ConversationID != "c1" {
		t.Fatalf("meta wrong: %+v", packets[0].Meta)
	}
	if packets[0].Score != 0.9 {
		t.Errorf("score should come from the hit, got %v", packets[0].Score)
	}
}

func TestSimpleHistorySource_FetchEdges(t *testing.T) {
	f := setupHistorySource(t)
	now := time.Now()
	for i, id := range []string{"u1", "u2", "u3", "u4", "u5", "u6"} {
		f.seedMessage(t, model.Message{ID: id, ConversationID: "c1", UserID: "u1", Role: "user", Content: id, CreatedAt: now.Add(time.Duration(i) * time.Minute)})
	}
	f.mock.results = []SearchResult{
		messageResult("u1", "u1", 0.9),
		messageResult("u2", "u1", 0.9),
		messageResult("u3", "u1", 0.9),
		messageResult("u4", "u1", 0.9),
		messageResult("u5", "u1", 0.9),
		messageResult("u6", "u1", 0.9),
		{ID: "not-prefixed", Score: 0.9, Metadata: map[string]string{"type": model.VectorTypeMessage, "user_id": "u1"}},
		messageResult("u1", "u1", 0.1),
	}
	src := NewSimpleHistorySource(f.mock, f.msgRepo)
	// 默认 threshold=0.55, limit=5。
	packets, nearMiss, err := src.Fetch(context.Background(), SearchOptions{UserID: "u1", Embedding: []float64{1}})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(packets) != 5 {
		t.Fatalf("expected 5 packets, got %d", len(packets))
	}
	reasons := map[string]int{}
	for _, n := range nearMiss {
		reasons[n.Reason]++
	}
	if reasons["wrong_prefix"] != 1 || reasons["below_threshold"] != 1 || reasons["over_limit"] != 1 {
		t.Fatalf("unexpected near misses: %+v", nearMiss)
	}

	// 空结果直接返回。
	f.mock.results = nil
	if p, n, err := src.Fetch(context.Background(), SearchOptions{UserID: "u1"}); err != nil || p != nil || n != nil {
		t.Fatalf("empty store should return nils: %+v %+v %v", p, n, err)
	}
}

func TestSimpleHistorySource_FetchDegradesOnRepoError(t *testing.T) {
	f := setupHistorySource(t)
	now := time.Now()
	f.seedMessage(t, model.Message{ID: "u1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "内容", CreatedAt: now})
	f.mock.results = []SearchResult{messageResult("u1", "u1", 0.9)}

	sqlDB, err := f.db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	packets, _, err := NewSimpleHistorySource(f.mock, f.msgRepo).Fetch(context.Background(), SearchOptions{
		UserID: "u1", Embedding: []float64{1},
		History: SourceConfig{Threshold: 0.5, Limit: 5},
	})
	if err != nil {
		t.Fatalf("repo error is a degraded path, must not surface: %v", err)
	}
	if packets != nil {
		t.Fatalf("expected no packets on repo error, got %+v", packets)
	}
}
