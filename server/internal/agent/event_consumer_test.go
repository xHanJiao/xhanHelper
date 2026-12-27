package agent

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type eventConsumerEnv struct {
	db        *gorm.DB
	worker    *EventWorker
	assembler *EventAssembler
	mock      *syncMockLLM
	memRepo   *service.UserMemoryRepo
}

func newEventConsumerEnv(t *testing.T) *eventConsumerEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "event.db")+"?_busy_timeout=5000"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Event{}, &model.UserMemory{}, &model.Embedding{}, &model.Conversation{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	mock := &syncMockLLM{}
	memRepo := service.NewUserMemoryRepo(db)
	assembler := NewEventAssembler(&EventAssemblerConfig{
		FlashClient:   mock,
		Registry:      noopRegistry(),
		EventRepo:     service.NewEventRepo(db),
		MemRepo:       memRepo,
		EmbeddingRepo: service.NewEmbeddingRepo(db),
		Embedder:      &fakeEmbedder{},
		BatchSize:     500,
	})
	worker := &EventWorker{memRepo: memRepo, assembler: assembler}
	return &eventConsumerEnv{db: db, worker: worker, assembler: assembler, mock: mock, memRepo: memRepo}
}

func (e *eventConsumerEnv) seedMem(t *testing.T, id, userID string, updatedAt time.Time, value string) {
	t.Helper()
	row := model.UserMemory{
		ID: id, UserID: userID, MemoryKey: id, ContentHash: "h-" + id,
		MemoryValue: value, Topic: id, Source: model.MemorySourceInline,
		CreatedAt: updatedAt, UpdatedAt: updatedAt,
	}
	if err := e.db.Create(&row).Error; err != nil {
		t.Fatalf("seed memory %s: %v", id, err)
	}
	if err := e.db.Model(&model.UserMemory{}).Where("id = ?", id).UpdateColumn("updated_at", updatedAt).Error; err != nil {
		t.Fatalf("pin updated_at %s: %v", id, err)
	}
}

func TestEventConsumer_CursorCodecAndAdvance(t *testing.T) {
	if _, _, err := decodeEventCursor("   "); err != nil {
		t.Fatalf("blank cursor should be zero: %v", err)
	}
	if gotT, gotIDs, err := decodeEventCursor("{}"); err != nil || !gotT.IsZero() || len(gotIDs) != 0 {
		t.Fatalf("empty object cursor should be zero: t=%v ids=%v err=%v", gotT, gotIDs, err)
	}
	if _, _, err := decodeEventCursor("not-json"); err == nil {
		t.Fatal("invalid JSON should error")
	}
	if _, _, err := decodeEventCursor(`{"ids":["m1"]}`); err == nil {
		t.Fatal("ids without t should error")
	}
	if _, _, err := decodeEventCursor(`{"t":"bad-time","ids":[]}`); err == nil {
		t.Fatal("bad time should error")
	}
	if got := encodeEventCursor(time.Time{}, nil); got != "" {
		t.Fatalf("zero time should encode empty, got %q", got)
	}
	base := time.Date(2026, 12, 1, 10, 0, 0, 123456000, time.UTC)
	enc := encodeEventCursor(base, nil)
	gotT, gotIDs, err := decodeEventCursor(enc)
	if err != nil || !gotT.Equal(base) || len(gotIDs) != 0 {
		t.Fatalf("roundtrip wrong: t=%v ids=%v err=%v", gotT, gotIDs, err)
	}

	t0 := base
	m1 := model.UserMemory{ID: "m1", UpdatedAt: t0}
	m2 := model.UserMemory{ID: "m2", UpdatedAt: t0}
	m3 := model.UserMemory{ID: "m3", UpdatedAt: t0.Add(time.Second)}
	// 同刻多行 → 收集全部 ID
	curT, ids := advanceEventCursor(time.Time{}, nil, []model.UserMemory{m1, m2})
	if !curT.Equal(t0) || len(ids) != 2 {
		t.Fatalf("same-time batch should collect ids: t=%v ids=%v", curT, ids)
	}
	// 下一批时间前进 → 旧 ids 丢弃；同刻新 ID 追加
	curT, ids = advanceEventCursor(curT, ids, []model.UserMemory{m3})
	if !curT.Equal(t0.Add(time.Second)) || len(ids) != 1 || ids[0] != "m3" {
		t.Fatalf("later time should reset ids: t=%v ids=%v", curT, ids)
	}
	// 同刻追加不重复
	curT, ids = advanceEventCursor(curT, ids, []model.UserMemory{m3, {ID: "m4", UpdatedAt: t0.Add(time.Second)}})
	if !curT.Equal(t0.Add(time.Second)) || len(ids) != 2 {
		t.Fatalf("same-time batch should dedupe and append: t=%v ids=%v", curT, ids)
	}
	// 空批不动
	curT, ids = advanceEventCursor(curT, ids, nil)
	if !curT.Equal(t0.Add(time.Second)) || len(ids) != 2 {
		t.Fatalf("empty batch should not move cursor: t=%v ids=%v", curT, ids)
	}
}

func TestEventConsumer_RunMultipleBatchesAndScenario(t *testing.T) {
	env := newEventConsumerEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const n = eventAssembleBatchLimit + 5
	for i := 0; i < n; i++ {
		id := "m" + pad3(i)
		// 前 3 条同毫秒，验证同刻 ids 收集
		at := base.Add(time.Duration(i) * time.Second)
		if i < 3 {
			at = base
		}
		env.seedMem(t, id, "u1", at, "内容-"+id)
	}
	plan := `{"assignments":[],"new_events":[],"event_updates":[],"merge":[]}`
	env.mock.responses = []llm.Message{{Content: plan}, {Content: plan}}
	cur, err := env.worker.Run(ctx, PostProcessRun{
		Scope: PostProcessScope{Type: ScopeUser, ID: "u1"}, TriggerConvID: "conv-trigger",
	})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if env.mock.callCount != 2 {
		t.Fatalf("expected 2 batches (limit %d), got %d calls", eventAssembleBatchLimit, env.mock.callCount)
	}
	gotT, gotIDs, err := decodeEventCursor(cur)
	if err != nil {
		t.Fatalf("decode returned cursor: %v", err)
	}
	wantT := base.Add(time.Duration(n-1) * time.Second)
	if !gotT.Equal(wantT) || len(gotIDs) != 1 || gotIDs[0] != "m"+pad3(n-1) {
		t.Fatalf("final cursor wrong: t=%v ids=%v want t=%v", gotT, gotIDs, wantT)
	}
	if len(env.mock.scenarios) == 0 {
		t.Fatal("scenario not recorded")
	}
	sc := env.mock.scenarios[len(env.mock.scenarios)-1]
	if sc.Category != llmcost.CategoryPostChat || sc.SubCategory != llmcost.SubEventAssemble ||
		sc.UserID != "u1" || sc.ConvID != "conv-trigger" {
		t.Fatalf("event scenario wrong: %+v", sc)
	}
	// 再跑无新记忆：不调 LLM，原 cursor 原样返回
	before := env.mock.callCount
	cur2, err := env.worker.Run(ctx, PostProcessRun{
		Scope: PostProcessScope{Type: ScopeUser, ID: "u1"}, Cursor: cur, TriggerConvID: "conv-trigger",
	})
	if err != nil || cur2 != cur || env.mock.callCount != before {
		t.Fatalf("empty run should no-op: cur2=%q err=%v calls=%d", cur2, err, env.mock.callCount-before)
	}
}

func TestEventConsumer_UnparsedAdvances(t *testing.T) {
	env := newEventConsumerEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	env.seedMem(t, "m1", "u1", base, "内容")
	env.mock.responses = []llm.Message{{Content: "我觉得这条应该归到某个事件"}}
	cur, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeUser, ID: "u1"}, TriggerConvID: "c1"})
	if err != nil {
		t.Fatalf("Unparsed should not error: %v", err)
	}
	gotT, gotIDs, err := decodeEventCursor(cur)
	if err != nil || !gotT.Equal(base) || len(gotIDs) != 1 || gotIDs[0] != "m1" {
		t.Fatalf("Unparsed batch must advance cursor (best-effort): t=%v ids=%v err=%v", gotT, gotIDs, err)
	}
}

func TestEventConsumer_FailedDoesNotAdvance(t *testing.T) {
	env := newEventConsumerEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	eventRepo := service.NewEventRepo(env.db)
	e := &model.Event{UserID: "u1", Name: "旧事件", Summary: "旧摘要"}
	if err := eventRepo.Create(ctx, e); err != nil {
		t.Fatalf("seed event: %v", err)
	}
	env.seedMem(t, "m1", "u1", base, "内容")
	env.mock.responses = []llm.Message{{Content: `{"assignments":[{"memory_id":"m1","event_id":"` + e.ID + `"}]}`}}
	if err := env.db.Callback().Update().Before("gorm:update").Register("fail_assign", func(tx *gorm.DB) {
		if tx.Statement.Table == "user_memories" {
			tx.AddError(errors.New("assign boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	cur, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeUser, ID: "u1"}, TriggerConvID: "c1"})
	if err == nil || !strings.Contains(err.Error(), "write failures") {
		t.Fatalf("stats.Failed must return error, got %v", err)
	}
	if cur != "" {
		t.Fatalf("failed batch must keep original cursor, got %q", cur)
	}
	// 记忆仍在普通池，未被标记归属
	var m model.UserMemory
	if err := env.db.Where("id = ?", "m1").First(&m).Error; err != nil {
		t.Fatal(err)
	}
	if m.EventID != nil {
		t.Fatalf("failed assignment must roll back transaction: %+v", m.EventID)
	}
}

func TestEventConsumer_HardErrorAndListError(t *testing.T) {
	env := newEventConsumerEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	// 非法 scope / 损坏 cursor / 缺 userID
	if _, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeConversation, ID: "c1"}}); err == nil {
		t.Fatal("invalid scope should error")
	}
	if _, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeUser, ID: "u1"}, Cursor: "broken"}); err == nil || !strings.Contains(err.Error(), "decode cursor") {
		t.Fatalf("corrupt cursor error = %v", err)
	}
	env.seedMem(t, "m1", "u1", base, "内容")
	// assembler 硬错误（events 表丢失）
	if err := env.db.Migrator().DropTable(&model.Event{}); err != nil {
		t.Fatal(err)
	}
	if cur, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeUser, ID: "u1"}, TriggerConvID: "c1"}); err == nil || cur != "" {
		t.Fatalf("assembler hard error should return original cursor+err: cur=%q err=%v", cur, err)
	}
	// ListChangedAfter 错误（user_memories 表丢失）
	if err := env.db.Migrator().DropTable(&model.UserMemory{}); err != nil {
		t.Fatal(err)
	}
	if cur, err := env.worker.Run(ctx, PostProcessRun{Scope: PostProcessScope{Type: ScopeUser, ID: "u1"}, Cursor: `{"t":"2026-12-01T10:00:00Z","ids":[]}`}); err == nil || !strings.Contains(err.Error(), "list changed") || cur == "" {
		t.Fatalf("list error should keep cursor+err: cur=%q err=%v", cur, err)
	}
}

func TestEventConsumer_InitCursorsTiesAndBoundary(t *testing.T) {
	env := newEventConsumerEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	// u1: 一条旧记忆 + 同刻两条最新记忆；u2: 一条；u3: 无记忆
	env.seedMem(t, "m0", "u1", base, "旧")
	env.seedMem(t, "mA", "u1", base.Add(time.Minute), "同刻A")
	env.seedMem(t, "mB", "u1", base.Add(time.Minute), "同刻B")
	env.seedMem(t, "mU2", "u2", base.Add(2*time.Minute), "u2记忆")

	single, err := env.worker.InitCursor(ctx, PostProcessScope{Type: ScopeUser, ID: "u3"})
	if err != nil || single != "" {
		t.Fatalf("no-memory InitCursor should be empty: %q err=%v", single, err)
	}
	singleU1, err := env.worker.InitCursor(ctx, PostProcessScope{Type: ScopeUser, ID: "u1"})
	if err != nil {
		t.Fatalf("u1 InitCursor: %v", err)
	}
	if singleT, singleIDs, derr := decodeEventCursor(singleU1); derr != nil || !singleT.Equal(base.Add(time.Minute)) || len(singleIDs) != 2 {
		t.Fatalf("u1 InitCursor wrong: t=%v ids=%v err=%v", singleT, singleIDs, derr)
	}
	out, err := env.worker.InitCursors(ctx, []PostProcessScope{
		{Type: ScopeUser, ID: "u1"}, {Type: ScopeUser, ID: "u2"}, {Type: ScopeUser, ID: "u3"},
	})
	if err != nil {
		t.Fatalf("InitCursors: %v", err)
	}
	if out["u3"] != "" {
		t.Fatalf("u3 should map empty, got %q", out["u3"])
	}
	u1T, u1IDs, err := decodeEventCursor(out["u1"])
	if err != nil || !u1T.Equal(base.Add(time.Minute)) || len(u1IDs) != 2 {
		t.Fatalf("u1 cursor wrong: t=%v ids=%v err=%v", u1T, u1IDs, err)
	}
	if (u1IDs[0] != "mA" && u1IDs[0] != "mB") || (u1IDs[1] != "mA" && u1IDs[1] != "mB") || u1IDs[0] == u1IDs[1] {
		t.Fatalf("u1 tie ids wrong: %v", u1IDs)
	}
	u2T, u2IDs, err := decodeEventCursor(out["u2"])
	if err != nil || !u2T.Equal(base.Add(2*time.Minute)) || len(u2IDs) != 1 || u2IDs[0] != "mU2" {
		t.Fatalf("u2 cursor wrong: t=%v ids=%v err=%v", u2T, u2IDs, err)
	}
	// 游标推进后同刻迟到新 ID 仍被查出（{t,ids} 不跳行）
	env.seedMem(t, "mC", "u1", base.Add(time.Minute), "迟到同刻")
	got, err := env.memRepo.ListChangedAfter(ctx, "u1", u1T, u1IDs, 50)
	if err != nil {
		t.Fatalf("ListChangedAfter: %v", err)
	}
	if len(got) != 1 || got[0].ID != "mC" {
		t.Fatalf("late same-time memory should be found, got %+v", got)
	}
	// 模拟 MySQL datetime(3) 截断：cursor 时间截到毫秒后边界不丢（允许重放）
	nanoT := base.Add(123456789 * time.Nanosecond)
	env.seedMem(t, "mNano", "u9", nanoT, "纳秒")
	truncCursor := encodeEventCursor(nanoT.Truncate(time.Millisecond), nil)
	truncT, truncIDs, err := decodeEventCursor(truncCursor)
	if err != nil {
		t.Fatal(err)
	}
	gotNano, err := env.memRepo.ListChangedAfter(ctx, "u9", truncT, truncIDs, 50)
	if err != nil || len(gotNano) != 1 || gotNano[0].ID != "mNano" {
		t.Fatalf("millisecond-truncated cursor must not lose rows: %+v err=%v", gotNano, err)
	}
	// ids 中不存在的 ID 不报错
	got, err = env.memRepo.ListChangedAfter(ctx, "u1", u1T, []string{"ghost", "mA", "mB"}, 50)
	if err != nil || len(got) != 1 || got[0].ID != "mC" {
		t.Fatalf("ghost ids in cursor should be ignored: %+v err=%v", got, err)
	}
	// InitCursors DB 错误
	if err := env.db.Migrator().DropTable(&model.UserMemory{}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.worker.InitCursors(ctx, []PostProcessScope{{Type: ScopeUser, ID: "u1"}}); err == nil {
		t.Fatal("InitCursors dropped table should error")
	}
	if _, err := env.worker.InitCursor(ctx, PostProcessScope{Type: ScopeUser, ID: "u1"}); err == nil {
		t.Fatal("InitCursor dropped table should error")
	}
}
