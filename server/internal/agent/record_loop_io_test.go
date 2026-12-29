package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// recordEmbedder 可控向量：默认返回同一个单位向量，方便 topic 复用命中。
type recordEmbedder struct {
	vec []float64
	err error
}

func (e *recordEmbedder) Embed(context.Context, string) ([]float64, error) {
	if e.err != nil {
		return nil, e.err
	}
	if e.vec == nil {
		return []float64{1, 0}, nil
	}
	return e.vec, nil
}
func (e *recordEmbedder) ModelName() string { return "record-mock" }

type recordLoopIOFixture struct {
	state     *recordLoopState
	deps      *RecordDeps
	db        *gorm.DB
	memRepo   *service.UserMemoryRepo
	noteRepo  *service.NoteRepo
	embRepo   *service.EmbeddingRepo
	chunkRepo *service.EmbeddingChunkRepo
	store     *VectorStore
}

func setupRecordLoopIO(t *testing.T) *recordLoopIOFixture {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserMemory{}, &model.Note{}, &model.Message{}, &model.Embedding{},
		&model.EmbeddingChunk{}, &model.ConceptEmbedding{}, &model.ContentVersion{}, &model.RawContent{}, &model.Conversation{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	memRepo := service.NewUserMemoryRepo(db)
	noteRepo := service.NewNoteRepo(db)
	embRepo := service.NewEmbeddingRepo(db)
	chunkRepo := service.NewEmbeddingChunkRepo(db)
	store := NewVectorStore()
	embedder := &recordEmbedder{}
	conceptSvc := &ConceptEmbedService{
		conceptRepo:   service.NewConceptEmbeddingRepo(db),
		embeddingRepo: embRepo,
		embedder:      embedder,
	}
	cb := &ChunkBuilder{
		embedder:      embedder,
		chunkRepo:     chunkRepo,
		embeddingRepo: embRepo,
		vectorStore:   NewVectorSearchAdapter(store),
	}
	deps := &RecordDeps{
		MemRepo: memRepo, NoteRepo: noteRepo, MsgRepo: service.NewMessageRepo(db, service.NewConversationRuntime()),
		VectorStore: store, Embedder: embedder, EmbeddingRepo: embRepo,
		ChunkRepo: chunkRepo, ChunkBuilder: cb, ConceptEmbed: conceptSvc,
		EntityPurger: service.NewEntityPurger(embRepo, chunkRepo, service.NewVersionRepo(db), NewVectorSearchAdapter(store)),
		RawContent:   service.NewRawContentRepo(db),
	}
	state := &recordLoopState{
		deps: deps, cfg: RecordLoopConfig{}, userID: "u1", source: model.MemorySourcePostChat,
		candTopic: "旅行", candFacts: []string{"我想去杭州", "下个月出发"},
		idSet: map[string]bool{}, idType: map[string]string{},
	}
	return &recordLoopIOFixture{
		state: state, deps: deps, db: db, memRepo: memRepo, noteRepo: noteRepo,
		embRepo: embRepo, chunkRepo: chunkRepo, store: store,
	}
}

func (f *recordLoopIOFixture) seedMemory(t *testing.T, id, topic, value string) {
	t.Helper()
	if err := f.memRepo.Create(context.Background(), &model.UserMemory{
		ID: id, UserID: "u1", MemoryKey: topic, MemoryValue: value, Topic: topic,
		ContentHash: id, Source: model.MemorySourcePostChat,
	}); err != nil {
		t.Fatalf("seed memory: %v", err)
	}
}

func (f *recordLoopIOFixture) seedNote(t *testing.T, id, topic, content string) {
	t.Helper()
	if err := f.noteRepo.Create(context.Background(), &model.Note{
		ID: id, UserID: "u1", Topic: topic, Content: content, Status: model.NoteStatusNormal,
	}); err != nil {
		t.Fatalf("seed note: %v", err)
	}
}

func (f *recordLoopIOFixture) exec(fn string, args any) *tool.Result {
	raw, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	return f.state.Execute(&tool.ExecuteContext{Ctx: context.Background()}, fn, raw)
}

func resultAction(t *testing.T, res *tool.Result) (string, string) {
	t.Helper()
	if !res.Success {
		t.Fatalf("tool failed: %s", res.Error)
	}
	var out struct {
		Action string `json:"action"`
		ID     string `json:"id"`
	}
	if err := json.Unmarshal(res.Data, &out); err != nil {
		t.Fatalf("decode result: %v (%s)", err, res.Data)
	}
	return out.Action, out.ID
}

func TestRecordLoopSaveMemory_PersistsEverything(t *testing.T) {
	f := setupRecordLoopIO(t)
	res := f.exec("save_memory", map[string]any{
		"topic": "旅行", "summary": "计划十月去杭州",
		"facts": []string{"我想去杭州", "这句是模型编的"},
	})
	action, id := resultAction(t, res)
	if action != "add" || id == "" {
		t.Fatalf("unexpected result: %s %s", action, id)
	}
	if !f.state.saved {
		t.Fatal("state.saved should be set")
	}

	m, err := f.memRepo.FindByID(context.Background(), "u1", id)
	if err != nil || m == nil {
		t.Fatalf("memory not persisted: %+v %v", m, err)
	}
	if m.Topic != "旅行" || m.MemoryValue != "计划十月去杭州" {
		t.Errorf("memory fields wrong: %+v", m)
	}
	if m.Facts == nil || !strings.Contains(*m.Facts, "我想去杭州") || strings.Contains(*m.Facts, "编的") {
		t.Errorf("facts should keep only verbatim candidate facts: %v", m.Facts)
	}
	if _, ok := f.store.GetVector(model.VectorPrefixMemory + id); !ok {
		t.Error("memory vector missing")
	}
	if emb, err := f.embRepo.GetByEntity(context.Background(), model.EntityTypeMemory, id); err != nil || emb == nil {
		t.Errorf("embedding row missing: %+v %v", emb, err)
	}
	var chunks []model.EmbeddingChunk
	if err := f.db.Where("parent_id = ?", id).Find(&chunks).Error; err != nil || len(chunks) == 0 {
		t.Errorf("chunks missing: %+v %v", chunks, err)
	}

	again := f.exec("save_memory", map[string]any{"topic": "旅行", "summary": "第二条"})
	if again.Success || !strings.Contains(again.Error, "只能写一条") {
		t.Fatalf("second save must be rejected, got %+v", again)
	}
}

func TestRecordLoopSaveMemory_ValidationAndDecode(t *testing.T) {
	f := setupRecordLoopIO(t)
	f.state.candTopic = ""
	cases := []struct {
		name string
		args json.RawMessage
		want string
	}{
		{"bad json", json.RawMessage(`{"topic":`), "参数解析失败"},
		{"unknown field", json.RawMessage(`{"topic":"旅行","summary":"x","oops":1}`), "参数解析失败"},
		{"empty summary", json.RawMessage(`{"topic":"旅行","summary":"  "}`), "summary 不能为空"},
		{"empty topic", json.RawMessage(`{"summary":"x"}`), "topic 不能为空"},
		{"topic too long", json.RawMessage(`{"topic":"六个汉字呀啊","summary":"x"}`), "topic 超长"},
		{"bad topic chars", json.RawMessage(`{"topic":"a/b","summary":"x"}`), "只能含中文"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f.state.saved = false
			res := f.state.Execute(&tool.ExecuteContext{Ctx: context.Background()}, "save_memory", tc.args)
			if res.Success || !strings.Contains(res.Error, tc.want) {
				t.Fatalf("got %+v, want error containing %q", res, tc.want)
			}
		})
	}
}

func TestRecordLoopUpdateMemory(t *testing.T) {
	f := setupRecordLoopIO(t)
	f.seedMemory(t, "mem00001", "旧主题", "旧内容")
	f.state.idSet["mem00001"] = true
	f.state.idType["mem00001"] = model.EntityTypeMemory

	res := f.exec("update_memory", map[string]any{
		"target_id": "mem00001", "summary": "新内容", "facts": []string{"我想去杭州"},
	})
	action, id := resultAction(t, res)
	if action != "update" || id != "mem00001" {
		t.Fatalf("unexpected result: %s %s", action, id)
	}
	m, err := f.memRepo.FindByID(context.Background(), "u1", "mem00001")
	if err != nil || m == nil {
		t.Fatalf("find memory: %v", err)
	}
	if m.MemoryValue != "新内容" {
		t.Errorf("summary not updated: %+v", m)
	}
	// candTopic 是权威值，LLM 没传 topic 也应保留。
	if m.Topic != "旅行" {
		t.Errorf("topic should use candTopic, got %q", m.Topic)
	}
	if _, ok := f.store.GetVector(model.VectorPrefixMemory + "mem00001"); !ok {
		t.Error("updated memory vector missing")
	}

	// 目标行被并发删除：不报错、不算写入。
	f.state.idSet["gone0001"] = true
	f.state.idType["gone0001"] = model.EntityTypeMemory
	missing := f.exec("update_memory", map[string]any{"target_id": "gone0001", "summary": "x"})
	if missing.Success || !strings.Contains(missing.Error, "目标记忆不存在") {
		t.Fatalf("missing target should fail softly, got %+v", missing)
	}

	// 类型不匹配 / 目标不在 idSet。
	wrongType := f.exec("delete_note", map[string]any{"target_id": "mem00001"})
	if wrongType.Success || !strings.Contains(wrongType.Error, "类型不符") {
		t.Fatalf("type mismatch must fail, got %+v", wrongType)
	}
	ghost := f.exec("update_memory", map[string]any{"target_id": "ghost0001", "summary": "x"})
	if ghost.Success || !strings.Contains(ghost.Error, "不存在") {
		t.Fatalf("ghost id must fail, got %+v", ghost)
	}
}

func TestRecordLoopDeleteMemoryAndNote(t *testing.T) {
	f := setupRecordLoopIO(t)
	f.seedMemory(t, "mem00001", "旅行", "内容")
	f.seedNote(t, "note0001", "旅行", "笔记内容")
	f.state.idSet["mem00001"] = true
	f.state.idType["mem00001"] = model.EntityTypeMemory
	f.state.idSet["note0001"] = true
	f.state.idType["note0001"] = model.EntityTypeNote
	f.store.Upsert(model.VectorPrefixMemory+"mem00001", []float64{1}, map[string]string{"type": model.VectorTypeMemory})
	f.store.Upsert(model.VectorPrefixNote+"note0001", []float64{1}, map[string]string{"type": model.VectorTypeNote})

	action, id := resultAction(t, f.exec("delete_memory", map[string]any{"target_id": "mem00001"}))
	if action != "delete" || id != "mem00001" {
		t.Fatalf("unexpected delete result: %s %s", action, id)
	}
	if m, err := f.memRepo.FindByID(context.Background(), "u1", "mem00001"); err != nil || m != nil {
		t.Fatalf("memory should be gone: %+v %v", m, err)
	}
	if _, ok := f.store.GetVector(model.VectorPrefixMemory + "mem00001"); ok {
		t.Error("memory vector should be purged")
	}

	action, id = resultAction(t, f.exec("delete_note", map[string]any{"target_id": "note0001"}))
	if action != "delete" || id != "note0001" {
		t.Fatalf("unexpected delete result: %s %s", action, id)
	}
	var note model.Note
	if err := f.db.Where("id = ?", "note0001").First(&note).Error; err != nil {
		t.Fatalf("find note: %v", err)
	}
	if note.Status != model.NoteStatusCancelled {
		t.Errorf("note should be soft deleted, status=%d", note.Status)
	}
	if _, ok := f.store.GetVector(model.VectorPrefixNote + "note0001"); ok {
		t.Error("note vector should be purged")
	}

	// 未知函数走兜底。
	unknown := f.exec("wat", map[string]any{})
	if unknown.Success || !strings.Contains(unknown.Error, "unknown function") {
		t.Fatalf("unknown function should fail, got %+v", unknown)
	}
}

func TestRecordLoopSearchKeywordAndNeighbors(t *testing.T) {
	f := setupRecordLoopIO(t)
	f.seedMemory(t, "mem00001", "旅行", "杭州西湖游玩")
	f.seedNote(t, "note0001", "旅行", "西湖攻略")

	res := f.exec("search_memory_keyword", map[string]any{"keywords": "西湖, 杭州", "top_k": 99})
	if !res.Success {
		t.Fatalf("search failed: %s", res.Error)
	}
	if !f.state.idSet["mem00001"] || f.state.idType["mem00001"] != model.EntityTypeMemory {
		t.Error("keyword search results must join idSet")
	}
	var mems []struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(res.Data, &mems); err != nil || len(mems) != 1 || mems[0].ID != "mem00001" {
		t.Fatalf("unexpected memory search result: %s (%v)", res.Data, err)
	}

	res = f.exec("search_note_keyword", map[string]any{"keywords": "西湖", "topic": "旅行"})
	if !res.Success || !f.state.idSet["note0001"] {
		t.Fatalf("note search failed: %+v", res)
	}

	empty := f.exec("search_memory_keyword", map[string]any{"keywords": " , "})
	if empty.Success {
		t.Fatal("empty keywords must fail")
	}
	bad := f.state.Execute(&tool.ExecuteContext{Ctx: context.Background()}, "search_memory_keyword", json.RawMessage(`{"keywords":`))
	if bad.Success || !strings.Contains(bad.Error, "参数解析失败") {
		t.Fatalf("bad json must fail, got %+v", bad)
	}

	// packetsResult：EntityMeta 会被展开；非 EntityMeta 也能安全落零值。
	packets := []retrieval.ContextPacket{
		{ID: "mem00001", Score: 0.87654, Meta: retrieval.EntityMeta{Topic: "旅行", Content: "内容"}},
		{ID: "m2", Score: 0.5},
	}
	got := f.state.packetsResult(model.EntityTypeMemory, packets, true)
	if !got.Success {
		t.Fatalf("packetsResult failed: %s", got.Error)
	}
	var out []struct {
		ID    string  `json:"id"`
		Topic string  `json:"topic"`
		Score float64 `json:"score"`
	}
	if err := json.Unmarshal(got.Data, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out) != 2 || out[0].Topic != "旅行" || out[0].Score != 0.877 {
		t.Fatalf("unexpected packets result: %+v", out)
	}
	if !f.state.idSet["m2"] {
		t.Error("packetsResult must add ids to idSet")
	}
}

func TestRecordLoopSearchSemantic(t *testing.T) {
	f := setupRecordLoopIO(t)
	f.seedMemory(t, "mem00001", "旅行", "杭州西湖")
	f.seedNote(t, "note0001", "旅行", "西湖攻略")
	// 全量向量：EntitySource 需要按 metadata 过滤并回落 GetByIDs。
	f.store.Upsert(model.VectorPrefixMemory+"mem00001", []float64{1, 0}, map[string]string{
		"type": model.VectorTypeMemory, "user_id": "u1", "topic": "旅行", "content": "杭州西湖",
	})
	f.store.Upsert(model.VectorPrefixNote+"note0001", []float64{1, 0}, map[string]string{
		"type": model.VectorTypeNote, "user_id": "u1", "topic": "旅行", "content": "西湖攻略",
	})
	f.deps.MemSource = retrieval.NewEntitySource[model.UserMemory]("memory", f.store, f.memRepo,
		f.embRepo, f.chunkRepo, nil, retrieval.NewTimeDecay(0), retrieval.EntityConfig[model.UserMemory]{
			EntityType: model.EntityTypeMemory, FullType: model.VectorTypeMemory, IDPrefix: model.VectorPrefixMemory,
			ConfigPicker: func(o retrieval.SearchOptions) retrieval.SourceConfig { return o.Memory },
		})
	f.deps.NoteSource = retrieval.NewEntitySource[model.Note]("note", f.store, f.noteRepo,
		f.embRepo, f.chunkRepo, nil, retrieval.NewTimeDecay(0), retrieval.EntityConfig[model.Note]{
			EntityType: model.EntityTypeNote, FullType: model.VectorTypeNote, IDPrefix: model.VectorPrefixNote,
			ConfigPicker: func(o retrieval.SearchOptions) retrieval.SourceConfig { return o.Note },
		})

	for _, fn := range []string{"search_memory_semantic", "search_note_semantic"} {
		res := f.exec(fn, map[string]any{"query": "西湖", "top_k": 3})
		if !res.Success {
			t.Fatalf("%s failed: %s", fn, res.Error)
		}
	}
	if !f.state.idSet["mem00001"] || !f.state.idSet["note0001"] {
		t.Errorf("semantic results must join idSet: %+v", f.state.idSet)
	}

	empty := f.exec("search_memory_semantic", map[string]any{"query": ""})
	if empty.Success {
		t.Fatal("empty query must fail")
	}
	f.deps.Embedder = &recordEmbedder{err: gorm.ErrInvalidDB}
	embedErr := f.exec("search_memory_semantic", map[string]any{"query": "x"})
	if embedErr.Success || !strings.Contains(embedErr.Error, "embed query") {
		t.Fatalf("embed error must surface, got %+v", embedErr)
	}
}

func TestRecordLoopPersistDegradesOnEmbedAndChunkErrors(t *testing.T) {
	f := setupRecordLoopIO(t)
	f.deps.Embedder = &recordEmbedder{err: gorm.ErrInvalidDB}
	res := f.exec("save_memory", map[string]any{"topic": "旅行", "summary": "嵌入会失败"})
	if !res.Success {
		t.Fatalf("embed failure is a degraded path, memory should still be created: %+v", res)
	}
	if f.store.Size() != 0 {
		t.Fatalf("no vector should be written on embed error, size=%d", f.store.Size())
	}

	// chunkBuilder 失败只记日志，不翻转成功。
	f = setupRecordLoopIO(t)
	f.deps.ChunkBuilder = &ChunkBuilder{embedder: errEmbedder{}, chunkRepo: f.chunkRepo,
		embeddingRepo: f.embRepo, vectorStore: NewVectorSearchAdapter(f.store)}
	res = f.exec("save_memory", map[string]any{"topic": "旅行", "summary": "分块会失败"})
	if !res.Success {
		t.Fatalf("chunk failure must not fail the memory write: %+v", res)
	}
}

func TestRecordLoopReuseTopicAndDistinctTopics(t *testing.T) {
	f := setupRecordLoopIO(t)
	f.seedMemory(t, "mem00001", "旧主题", "旧内容")
	f.state.cfg.TopicReuseThresh = 0.9
	// 所有 topic 的 mock 向量相同 → 最相似的候选是第一个（按引用次数/名称排序）。
	if got := f.state.reuseTopic(context.Background(), "新主题"); got != "旧主题" {
		t.Fatalf("expected topic reuse, got %q", got)
	}
	if got := f.state.reuseTopic(context.Background(), ""); got != "" {
		t.Fatalf("empty topic must stay empty, got %q", got)
	}
	f.state.cfg.TopicReuseThresh = 0
	if got := f.state.reuseTopic(context.Background(), "新主题"); got != "新主题" {
		t.Fatalf("threshold 0 must skip reuse, got %q", got)
	}

	f.state.cfg.TopicReuseThresh = 0.9
	f.deps.ConceptEmbed.embedder = &recordEmbedder{err: gorm.ErrInvalidDB}
	if got := f.state.reuseTopic(context.Background(), "未缓存的新主题"); got != "未缓存的新主题" {
		t.Fatalf("concept embed error must fall back to new topic, got %q", got)
	}

	topics, err := f.deps.distinctTopics(context.Background(), "u1")
	if err != nil || len(topics) != 1 || topics[0] != "旧主题" {
		t.Fatalf("unexpected distinct topics: %+v %v", topics, err)
	}
	refs, err := f.deps.distinctTopicsWithCount(context.Background(), "u1")
	if err != nil || len(refs) != 1 || refs[0].Topic != "旧主题" || refs[0].Count != 1 {
		t.Fatalf("unexpected topic refs: %+v %v", refs, err)
	}
}

func TestRecordLoopReuseTopic_NoCandidatesAndEmptyVector(t *testing.T) {
	f := setupRecordLoopIO(t)
	f.state.cfg.TopicReuseThresh = 0.9
	// 没有任何 note/memory topic → 直接用新 topic。
	if got := f.state.reuseTopic(context.Background(), "新主题"); got != "新主题" {
		t.Fatalf("no candidates should keep new topic, got %q", got)
	}

	// 有候选，但 concept 返回空向量 → 跳过、用新 topic。
	f.seedMemory(t, "mem00001", "旧主题", "内容")
	f.deps.ConceptEmbed = &ConceptEmbedService{
		conceptRepo: f.deps.ConceptEmbed.conceptRepo, embeddingRepo: f.embRepo, embedder: emptyEmbedder{},
	}
	if got := f.state.reuseTopic(context.Background(), "新主题"); got != "新主题" {
		t.Fatalf("empty concept vector should fall back, got %q", got)
	}

	// distinctTopics 的 repo 错误路径。
	sqlDB, err := f.db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if _, err := f.deps.distinctTopics(context.Background(), "u1"); err == nil {
		t.Fatal("closed db must surface distinctTopics error")
	}
	if _, err := f.deps.distinctTopicsWithCount(context.Background(), "u1"); err == nil {
		t.Fatal("closed db must surface distinctTopicsWithCount error")
	}
}

func TestRankNeighborsCap(t *testing.T) {
	in := make([]topicNeighbor, 0, 30)
	for i := 0; i < 30; i++ {
		in = append(in, topicNeighbor{Topic: "t", Similarity: float64(i % 5), RefCount: int64(i)})
	}
	if got := rankNeighbors(in); len(got) != topicNeighborTopK {
		t.Fatalf("rankNeighbors should cap at %d, got %d", topicNeighborTopK, len(got))
	}
	if got := buildTopicNamerInput("摘要", []topicNeighbor{{Topic: "旅行", RefCount: 2, Similarity: 0.9}}); !strings.Contains(got, "旅行") || !strings.Contains(got, "摘要") {
		t.Fatalf("unexpected topic namer input: %s", got)
	}
}
