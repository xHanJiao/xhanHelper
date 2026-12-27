package retrieval

import (
	"context"
	"fmt"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type eventFixture struct {
	src       *EventSource
	db        *gorm.DB
	memRepo   *service.UserMemoryRepo
	eventRepo *service.EventRepo
	vs        *mockVectorStore
}

func setupEventSource(t *testing.T, cfg EventSourceConfig) *eventFixture {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Event{}, &model.UserMemory{}, &model.Conversation{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	memRepo := service.NewUserMemoryRepo(db)
	eventRepo := service.NewEventRepo(db)
	vs := &mockVectorStore{}
	return &eventFixture{
		src:       NewEventSource(vs, memRepo, eventRepo, cfg, NewTimeDecay(0)),
		db:        db,
		memRepo:   memRepo,
		eventRepo: eventRepo,
		vs:        vs,
	}
}

func seedEventRow(t *testing.T, db *gorm.DB, id, name, summary string) *model.Event {
	t.Helper()
	e := &model.Event{ID: id, UserID: "u1", Name: name, Summary: summary}
	if err := db.Create(e).Error; err != nil {
		t.Fatalf("seed event %s: %v", id, err)
	}
	return e
}

func setEventLastMemoryAt(t *testing.T, db *gorm.DB, id string, at time.Time) {
	t.Helper()
	if err := db.Model(&model.Event{ID: id}).UpdateColumn("last_memory_at", at).Error; err != nil {
		t.Fatalf("set last_memory_at %s: %v", id, err)
	}
}

func setEventCreatedAt(t *testing.T, db *gorm.DB, id string, at time.Time) {
	t.Helper()
	if err := db.Model(&model.Event{ID: id}).UpdateColumn("created_at", at).Error; err != nil {
		t.Fatalf("set created_at %s: %v", id, err)
	}
}

func seedEventMemory(t *testing.T, db *gorm.DB, id, eventID, content string, updatedAt time.Time) {
	t.Helper()
	m := &model.UserMemory{
		ID: id, UserID: "u1", MemoryKey: "k", ContentHash: "h-" + id,
		MemoryValue: content, Topic: "测试",
	}
	if eventID != "" {
		eid := eventID
		m.EventID = &eid
	}
	if err := db.Create(m).Error; err != nil {
		t.Fatalf("seed memory %s: %v", id, err)
	}
	if err := db.Model(&model.UserMemory{ID: id}).UpdateColumn("updated_at", updatedAt).Error; err != nil {
		t.Fatalf("set updated_at %s: %v", id, err)
	}
}

func eventByID(packets []ContextPacket, id string) (EventMeta, bool) {
	for _, p := range packets {
		if meta, ok := p.Meta.(EventMeta); ok && meta.EventID == id {
			return meta, true
		}
	}
	return EventMeta{}, false
}

func allEventOptions() SearchOptions {
	return SearchOptions{
		UserID: "u1", EventsAll: true,
		Event: SourceConfig{Threshold: 0.5, Limit: 20},
	}
}

// ListDefaultResources：最近窗口 summary + 最近 3 条；保留期内老事件 index；过期事件不注入（pinned 豁免）。
func TestEventSource_DefaultResourcesModesAndRetention(t *testing.T) {
	f := setupEventSource(t, EventSourceConfig{RecentMemories: 3})
	now := time.Now()
	seedEventRow(t, f.db, "r1", "最近事件", "最近现状")
	for i := 0; i < 5; i++ {
		seedEventMemory(t, f.db, fmt.Sprintf("rm%d", i), "r1", fmt.Sprintf("记忆%d", i), now.Add(-time.Duration(i)*time.Hour))
	}
	seedEventRow(t, f.db, "o1", "老事件", "老现状")
	seedEventMemory(t, f.db, "om1", "o1", "老记忆", now.AddDate(0, 0, -40))
	setEventLastMemoryAt(t, f.db, "o1", now.AddDate(0, 0, -40))
	seedEventRow(t, f.db, "expired", "过期", "旧")
	setEventLastMemoryAt(t, f.db, "expired", now.AddDate(0, 0, -400))
	seedEventRow(t, f.db, "created-expired", "创建过期", "旧")
	setEventCreatedAt(t, f.db, "created-expired", now.AddDate(0, 0, -400))
	seedEventRow(t, f.db, "p-old", "钉住过期", "钉住现状")
	setEventLastMemoryAt(t, f.db, "p-old", now.AddDate(0, 0, -400))

	packets, err := f.src.ListDefaultResources(context.Background(), "u1", []string{"p-old"}, now)
	if err != nil {
		t.Fatalf("list default: %v", err)
	}
	// 按 event_id 排序；过期非 pinned 不出现。
	if len(packets) != 3 {
		t.Fatalf("expected r1,o1,p-old; got %d: %+v", len(packets), packets)
	}
	if packets[0].ID != "o1" || packets[1].ID != "p-old" || packets[2].ID != "r1" {
		t.Fatalf("events should be sorted by id: %+v", packets)
	}
	old, _ := eventByID(packets, "o1")
	if old.Mode != EventModeIndex || old.Summary != "老现状" || len(old.Memories) != 0 {
		t.Fatalf("old event should be index with no memories: %+v", old)
	}
	recent, _ := eventByID(packets, "r1")
	if recent.Mode != EventModeSummary || len(recent.Memories) != 3 || recent.Memories[0].ID != "rm0" || recent.Memories[2].ID != "rm2" {
		t.Fatalf("recent event should carry summary + newest 3: %+v", recent)
	}
	pinnedOld, _ := eventByID(packets, "p-old")
	if pinnedOld.Mode != EventModeIndex || !pinnedOld.Pinned {
		t.Fatalf("expired pinned should still be retained as index: %+v", pinnedOld)
	}

	// RetentionDays<0 关闭过滤：过期事件重新出现。
	f2 := setupEventSource(t, EventSourceConfig{RetentionDays: -1})
	seedEventRow(t, f2.db, "expired", "过期", "")
	setEventLastMemoryAt(t, f2.db, "expired", now.AddDate(0, 0, -400))
	packets, err = f2.src.ListDefaultResources(context.Background(), "u1", nil, now)
	if err != nil || len(packets) != 1 {
		t.Fatalf("retention disabled should include expired: %+v err=%v", packets, err)
	}
}

// 主对话 Fetch 只返回命中事件的额外资源：
// recent-14 事件剔除 system 默认最近 3 条；index 事件带 summary + 命中记忆；无额外内容不返回。
func TestEventSource_FetchHitExtra(t *testing.T) {
	f := setupEventSource(t, EventSourceConfig{HitMemories: 10, RecentMemories: 3})
	now := time.Now()
	seedEventRow(t, f.db, "r1", "最近事件", "最近现状")
	for i := 0; i < 5; i++ {
		seedEventMemory(t, f.db, fmt.Sprintf("rm%d", i), "r1", fmt.Sprintf("记忆%d", i), now.Add(-time.Duration(i)*time.Hour))
	}
	// rm4 不在最近 3 条（rm0/1/2）内 → 额外注入；rm1 在默认内 → 被剔除。
	f.vs.results = []SearchResult{fullMemResult("rm4", 0.9), fullMemResult("rm1", 0.8)}
	opts := allEventOptions()
	opts.Embedding = []float64{1}
	packets, _, err := f.src.Fetch(context.Background(), opts)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	meta, ok := eventByID(packets, "r1")
	if !ok || meta.Mode != EventModeHit {
		t.Fatalf("expected hit packet, got %+v", packets)
	}
	if meta.Summary != "" {
		t.Errorf("recent hit must not repeat summary: %q", meta.Summary)
	}
	if len(meta.Memories) != 1 || meta.Memories[0].ID != "rm4" {
		t.Fatalf("recent hit should only carry extra non-default memory, got %+v", meta.Memories)
	}

	// 只命中默认 3 条 → 无额外内容，不产生 packet。
	f.vs.results = []SearchResult{fullMemResult("rm1", 0.9)}
	packets, _, err = f.src.Fetch(context.Background(), opts)
	if err != nil || len(packets) != 0 {
		t.Fatalf("hit already in system default should produce no extra: %+v err=%v", packets, err)
	}

	// index 事件：带 summary + 命中记忆。
	seedEventRow(t, f.db, "o1", "旧事件", "旧现状")
	seedEventMemory(t, f.db, "om1", "o1", "旧记忆1", now.AddDate(0, 0, -40))
	seedEventMemory(t, f.db, "om2", "o1", "旧记忆2", now.AddDate(0, 0, -41))
	setEventLastMemoryAt(t, f.db, "o1", now.AddDate(0, 0, -40))
	f.vs.results = []SearchResult{fullMemResult("om1", 0.9)}
	packets, _, err = f.src.Fetch(context.Background(), opts)
	if err != nil || len(packets) != 1 {
		t.Fatalf("index hit expected 1 packet: %+v err=%v", packets, err)
	}
	meta, _ = eventByID(packets, "o1")
	if meta.Summary != "旧现状" || len(meta.Memories) != 1 || meta.Memories[0].ID != "om1" {
		t.Fatalf("index hit should carry summary + hit memory: %+v", meta)
	}
}

// 命中记忆按分数排序、上限生效；命中事件数上限生效。
func TestEventSource_HitLimitsAndScoring(t *testing.T) {
	f := setupEventSource(t, EventSourceConfig{HitMemories: 2, HitMax: 1, RecentWindowDays: 14})
	now := time.Now()
	for i := 0; i < 5; i++ {
		id := fmt.Sprintf("e%d", i)
		seedEventRow(t, f.db, id, "事件"+id, "现状")
		// 6 条 old? 设成 index 事件（不剔除默认 3）
		for j := 0; j < 3; j++ {
			seedEventMemory(t, f.db, fmt.Sprintf("m%d-%d", i, j), id, "内容", now.AddDate(0, 0, -30).Add(-time.Duration(j)*time.Hour))
		}
		setEventLastMemoryAt(t, f.db, id, now.AddDate(0, 0, -30))
		f.vs.results = append(f.vs.results, fullMemResult(fmt.Sprintf("m%d-0", i), 0.9-float64(i)*0.05))
	}
	f.vs.results = append(f.vs.results, fullMemResult("m0-1", 0.7), fullMemResult("m0-2", 0.95))
	opts := allEventOptions()
	opts.Embedding = []float64{1}
	packets, _, err := f.src.Fetch(context.Background(), opts)
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(packets) != 1 {
		t.Fatalf("HitMax=1 should return 1 hit event, got %d", len(packets))
	}
	meta, _ := eventByID(packets, "e0")
	if len(meta.Memories) != 2 || meta.Memories[0].ID != "m0-2" || meta.Memories[1].ID != "m0-0" {
		t.Fatalf("hit memories should be top-2 by score: %+v", meta.Memories)
	}
}

// 字面标题命中：无记忆分数时回退为额外最近的命中记忆（剔除默认 3 条）。
func TestEventSource_LiteralNameHit(t *testing.T) {
	f := setupEventSource(t, EventSourceConfig{HitMemories: 10})
	now := time.Now()
	seedEventRow(t, f.db, "e1", "回西安准备", "打包中")
	for i := 0; i < 5; i++ {
		seedEventMemory(t, f.db, fmt.Sprintf("m%d", i), "e1", "内容", now.Add(-time.Duration(i)*time.Hour))
	}
	packets, _, err := f.src.Fetch(context.Background(), SearchOptions{
		UserID: "u1", Query: "回西安准备得怎么样了", EventsAll: true,
		Event: SourceConfig{Threshold: 0.5, Limit: 20},
	})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	meta, ok := eventByID(packets, "e1")
	if !ok || meta.Mode != EventModeHit {
		t.Fatalf("literal event name hit should mark event as hit: %+v", packets)
	}
	if meta.Summary != "" || len(meta.Memories) != 2 {
		t.Fatalf("recent literal hit should return non-default memories only: %+v", meta)
	}
	// ListForInjection 兜底（query 为空）不产生额外注入。
	if pkts, err := f.src.ListForInjection(context.Background(), "u1", "", nil); err != nil || len(pkts) != 0 {
		t.Fatalf("empty query ListForInjection should be empty: %+v err=%v", pkts, err)
	}
}

// 检索工具路径（EventsAll=false）返回命中事件（summary + 命中记忆），不受 HitMax 限制。
func TestEventSource_SearchModeAndPinnedMemories(t *testing.T) {
	f := setupEventSource(t, EventSourceConfig{})
	now := time.Now()
	seedEventRow(t, f.db, "p1", "钉住事件", "现状")
	seedEventMemory(t, f.db, "pm1", "p1", "内容", now)
	seedEventRow(t, f.db, "h1", "命中事件", "现状")
	seedEventMemory(t, f.db, "hm1", "h1", "内容", now)
	f.vs.results = []SearchResult{fullMemResult("hm1", 0.9)}

	packets, _, err := f.src.Fetch(context.Background(), SearchOptions{
		Embedding: []float64{1}, UserID: "u1",
		PinnedEventIDs: []string{"p1"},
		Event:          SourceConfig{Threshold: 0.5, Limit: 20},
	})
	if err != nil {
		t.Fatalf("fetch: %v", err)
	}
	if len(packets) != 1 {
		t.Fatalf("search mode should return only hits, got %d", len(packets))
	}
	if meta, _ := eventByID(packets, "h1"); meta.Mode != EventModeHit || meta.Summary != "现状" || len(meta.Memories) != 1 {
		t.Fatalf("unexpected search hit: %+v", meta)
	}

	pinned, err := f.src.PinnedMemories(context.Background(), "u1", []string{"p1", "missing"}, 0)
	if err != nil || len(pinned) != 1 {
		t.Fatalf("PinnedMemories: %+v err=%v", pinned, err)
	}
	meta, _ := eventByID(pinned, "p1")
	if meta.Title != "钉住事件" || len(meta.Memories) != 1 || !meta.Pinned {
		t.Fatalf("pinned memories wrong: %+v", meta)
	}
	limited, err := f.src.PinnedMemories(context.Background(), "u1", []string{"p1"}, 0)
	if err != nil || len(limited) != 1 {
		t.Fatalf("PinnedMemories limit=0 default: %+v err=%v", limited, err)
	}
}

func TestEventSource_BelowThresholdDeletedCrossUserDangling(t *testing.T) {
	f := setupEventSource(t, EventSourceConfig{})
	now := time.Now()
	seedEventRow(t, f.db, "e1", "事件", "")
	seedEventMemory(t, f.db, "m1", "e1", "内容", now)
	f.vs.results = []SearchResult{fullMemResult("m1", 0.4)}
	packets, nearMiss, err := f.src.Fetch(context.Background(), SearchOptions{
		Embedding: []float64{1}, UserID: "u1",
		Event: SourceConfig{Threshold: 0.5, Limit: 20},
	})
	if err != nil || len(packets) != 0 || len(nearMiss) != 1 || nearMiss[0].Reason != "below_threshold" {
		t.Fatalf("below threshold should be near miss: pkts=%+v near=%+v err=%v", packets, nearMiss, err)
	}

	// Chunk vector hit resolves to its event.
	f.vs.results = []SearchResult{memChunkResult("chunk:memory:m1/0", "m1", 0.88)}
	packets, _, err = f.src.Fetch(context.Background(), SearchOptions{
		Embedding: []float64{1}, UserID: "u1",
		Event: SourceConfig{Threshold: 0.5, Limit: 20},
	})
	if err != nil || len(packets) != 1 {
		t.Fatalf("chunk hit should resolve to event: %+v err=%v", packets, err)
	}

	// Deleted event excluded.
	if err := f.db.Model(&model.Event{ID: "e1"}).Update("is_deleted", true).Error; err != nil {
		t.Fatal(err)
	}
	packets, _, err = f.src.Fetch(context.Background(), SearchOptions{
		Embedding: []float64{1}, UserID: "u1",
		Event: SourceConfig{Threshold: 0.5, Limit: 20},
	})
	if err != nil || len(packets) != 0 {
		t.Fatalf("deleted event must not inject: %+v err=%v", packets, err)
	}

	// Cross-user and dangling event id.
	f2 := setupEventSource(t, EventSourceConfig{})
	seedEventRow(t, f2.db, "e1", "u1 的事件", "")
	if err := f2.db.Create(&model.UserMemory{ID: "m1", UserID: "u2", MemoryKey: "k", ContentHash: "h1", MemoryValue: "别人的记忆", EventID: stringPtr("e1")}).Error; err != nil {
		t.Fatal(err)
	}
	if err := f2.db.Create(&model.UserMemory{ID: "m2", UserID: "u1", MemoryKey: "k2", ContentHash: "h2", MemoryValue: "悬空记忆", EventID: stringPtr("missing")}).Error; err != nil {
		t.Fatal(err)
	}
	f2.vs.results = []SearchResult{fullMemResult("m1", 0.9), fullMemResult("m2", 0.9)}
	packets, _, err = f2.src.Fetch(context.Background(), SearchOptions{
		Embedding: []float64{1}, UserID: "u1",
		Event: SourceConfig{Threshold: 0.5, Limit: 20},
	})
	if err != nil || len(packets) != 0 {
		t.Fatalf("cross-user/dangling must not inject: %+v err=%v", packets, err)
	}
}

func TestEventSource_LoadActiveEventsPagination(t *testing.T) {
	f := setupEventSource(t, EventSourceConfig{})
	for i := 0; i < 205; i++ {
		seedEventRow(t, f.db, fmt.Sprintf("e%03d", i), fmt.Sprintf("事件%d", i), "")
	}
	active, err := f.src.loadActiveEvents(context.Background(), "u1")
	if err != nil {
		t.Fatalf("load active events: %v", err)
	}
	if len(active) != 205 {
		t.Fatalf("expected all 205 events (paged), got %d", len(active))
	}
}

func stringPtr(s string) *string { return &s }

func TestEventSource_HelpersAndErrorBranches(t *testing.T) {
	// NewEventSource nil decayer + defaults
	src := NewEventSource(nil, nil, nil, EventSourceConfig{}, nil)
	if src.decayer == nil || src.cfg.PinnedMax != 3 || src.cfg.HitMax != 3 || src.cfg.MemoriesPerEvent != 20 || src.cfg.RetentionDays != 365 {
		t.Fatalf("defaults wrong: %+v", src.cfg)
	}
	if src.Name() != EventSourceName {
		t.Fatalf("name=%q", src.Name())
	}
	src.Warmup(context.Background(), nil)

	// Fetch with zero threshold/limit uses defaults; nil repos would panic, so use fixture with no events.
	f := setupEventSource(t, EventSourceConfig{})
	if pkts, near, err := f.src.Fetch(context.Background(), SearchOptions{UserID: "u1"}); err != nil || len(pkts) != 0 || len(near) != 0 {
		t.Fatalf("empty fetch: %+v %+v %v", pkts, near, err)
	}
	// ListDefaultResources zero now / no events
	if pkts, err := f.src.ListDefaultResources(context.Background(), "u1", nil, time.Time{}); err != nil || pkts != nil {
		t.Fatalf("empty default: %+v %v", pkts, err)
	}
	// ListDefaultResources expired-all returns nil
	seedEventRow(t, f.db, "exp", "过期", "")
	setEventLastMemoryAt(t, f.db, "exp", time.Now().AddDate(0, 0, -400))
	if pkts, err := f.src.ListDefaultResources(context.Background(), "u1", nil, time.Now()); err != nil || pkts != nil {
		t.Fatalf("all expired should return nil: %+v %v", pkts, err)
	}
	// PinnedMemories empty / no active id / limit default
	if pkts, err := f.src.PinnedMemories(context.Background(), "u1", nil, 0); err != nil || pkts != nil {
		t.Fatalf("empty pinned: %+v %v", pkts, err)
	}
	if pkts, err := f.src.PinnedMemories(context.Background(), "u1", []string{"missing"}, 0); err != nil || pkts != nil {
		t.Fatalf("missing pinned: %+v %v", pkts, err)
	}
	seedEventRow(t, f.db, "p", "钉住", "")
	seedEventMemory(t, f.db, "pm", "p", "记忆", time.Now())
	if pkts, err := f.src.PinnedMemories(context.Background(), "u1", []string{"p"}, 1); err != nil || len(pkts) != 1 {
		t.Fatalf("pinned limit: %+v %v", pkts, err)
	}
	// excludeMemories empty branches
	ms := []model.UserMemory{{ID: "a"}}
	if got := excludeMemories(nil, ms); len(got) != 0 {
		t.Fatal("nil mems should stay empty")
	}
	if got := excludeMemories(ms, nil); len(got) != 1 {
		t.Fatal("nil exclude should keep mems")
	}
	// firstN/topByScore edge cases
	if firstN(ms, 0) != nil {
		t.Fatal("firstN 0 should nil")
	}
	if topByScore(ms, nil, 0) != nil {
		t.Fatal("topByScore n<=0 should nil")
	}
	if got := topByScore(ms, nil, 5); len(got) != 1 {
		t.Fatal("topByScore no scores fallback firstN")
	}
	two := []model.UserMemory{{ID: "b"}, {ID: "a"}}
	if got := topByScore(two, map[string]float64{"b": 1, "a": 1}, 1); len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("tie should sort by id: %+v", got)
	}
	// sortMemsDesc tie by ID
	tie := []model.UserMemory{{ID: "b"}, {ID: "a"}}
	sortMemsDesc(tie)
	if tie[0].ID != "a" {
		t.Fatalf("tie sort wrong: %+v", tie)
	}
	// countMode, eventTime, eventNewer
	pkts := []ContextPacket{{Meta: EventMeta{Mode: EventModeSummary}}, {Meta: EventMeta{Mode: EventModeSummary}}, {Meta: EventMeta{Mode: EventModeIndex}}}
	if countMode(pkts, EventModeSummary) != 2 {
		t.Fatal("countMode wrong")
	}
	if !eventTime(nil).IsZero() {
		t.Fatal("nil eventTime")
	}
	now := time.Now()
	e1 := &model.Event{ID: "a", UpdatedAt: now}
	if !eventTime(e1).Equal(now) {
		t.Fatal("eventTime fallback updatedAt")
	}
	if eventNewer(nil, e1) || !eventNewer(e1, nil) || eventNewer(nil, nil) {
		t.Fatal("eventNewer nil branches wrong")
	}
	e0 := &model.Event{ID: "b", UpdatedAt: now}
	if !eventNewer(e1, e0) || eventNewer(e0, e1) {
		t.Fatal("eventNewer tie should compare id")
	}
	if !eventNewer(&model.Event{ID: "z", UpdatedAt: now.Add(time.Hour)}, e1) {
		t.Fatal("eventNewer time wrong")
	}
	// expired nil / negative retention
	if src.expired(nil, now) {
		t.Fatal("nil event should not be expired")
	}
	src.cfg.RetentionDays = -1
	if src.expired(&model.Event{CreatedAt: now.AddDate(-10, 0, 0)}, now) {
		t.Fatal("disabled retention should not expire")
	}
	// searchMemoryScores empty query / nil vs / wrong full prefix / chunk invalid id
	if len(src.searchMemoryScores(nil, "u1", 20)) != 0 {
		t.Fatal("empty query scores")
	}
	vs := &mockVectorStore{results: []SearchResult{
		{ID: model.VectorPrefixMemory + "m1", Score: 0.8, Metadata: map[string]string{"type": model.VectorTypeMemory, "user_id": "u1"}},
		{ID: "wrongprefix:m2", Score: 0.9, Metadata: map[string]string{"type": model.VectorTypeMemory, "user_id": "u1"}},
		{ID: "badchunk", Score: 0.9, Metadata: map[string]string{"type": model.VectorTypeChunk, "parent_type": model.EntityTypeMemory, "user_id": "u1"}},
	}}
	src.vs = vs
	scores := src.searchMemoryScores([]float64{1}, "u1", 20)
	if len(scores) != 1 || scores["m1"] != 0.8 {
		t.Fatalf("scores wrong: %+v", scores)
	}
	if hit, err := src.loadHitMemories(context.Background(), "u1", nil); err != nil || hit != nil {
		t.Fatalf("empty load hit: %+v %v", hit, err)
	}

	// Closed DB error branches
	sqlDB, _ := f.db.DB()
	_ = sqlDB.Close()
	if _, err := f.src.ListDefaultResources(context.Background(), "u1", nil, time.Now()); err == nil {
		t.Fatal("closed db ListDefaultResources should error")
	}
	if _, err := f.src.PinnedMemories(context.Background(), "u1", []string{"p"}, 0); err == nil {
		t.Fatal("closed db PinnedMemories should error")
	}
	if _, _, err := f.src.Fetch(context.Background(), SearchOptions{UserID: "u1"}); err == nil {
		t.Fatal("closed db Fetch should error")
	}
	if _, err := f.src.ListForInjection(context.Background(), "u1", "q", nil); err == nil {
		t.Fatal("closed db ListForInjection should error")
	}
	if _, err := LoadActiveEvents(context.Background(), f.eventRepo, "u1"); err == nil {
		t.Fatal("closed db LoadActiveEvents should error")
	}
}
