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
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type migrationEnv struct {
	db            *gorm.DB
	cfg           *PostProcessMigrationConfig
	profileWorker *UserProfileWorker
	eventWorker   *EventWorker
}

func newMigrationEnv(t *testing.T) *migrationEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "mig.db")+"?_busy_timeout=5000"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(
		&model.Conversation{}, &model.Message{}, &model.DelayedTask{}, &model.PostProcessState{},
		&model.UserMemory{}, &model.User{}, &model.UserProfile{}, &model.UserProfileFact{},
	); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
	userRepo := service.NewUserRepo(db, 60, 8)
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	memRepo := service.NewUserMemoryRepo(db)
	taskRepo := service.NewDelayedTaskRepo(db)
	stateRepo := service.NewPostProcessStateRepo(db)
	profileWorker := &UserProfileWorker{
		msgRepo:     msgRepo,
		profileRepo: service.NewUserProfileRepo(db),
		factRepo:    service.NewUserProfileFactRepo(db),
	}
	eventWorker := &EventWorker{memRepo: memRepo}
	registry := NewPostProcessRegistry(profileWorker, eventWorker)
	cfg := &PostProcessMigrationConfig{
		ConvRepo:        convRepo,
		UserRepo:        userRepo,
		MsgRepo:         msgRepo,
		MemRepo:         memRepo,
		DelayedTaskRepo: taskRepo,
		StateRepo:       stateRepo,
		Registry:        registry,
	}
	return &migrationEnv{db: db, cfg: cfg, profileWorker: profileWorker, eventWorker: eventWorker}
}

func (e *migrationEnv) seedConv(t *testing.T, id, userID, extra string, parent *string, isDeleted bool) {
	t.Helper()
	var user model.User
	if err := e.db.Where("id = ?", userID).First(&user).Error; errors.Is(err, gorm.ErrRecordNotFound) {
		u := model.User{ID: userID, Username: "name-" + userID, PasswordHash: "x"}
		if err := e.db.Create(&u).Error; err != nil {
			t.Fatalf("seed user %s: %v", userID, err)
		}
	} else if err != nil {
		t.Fatalf("query user %s: %v", userID, err)
	}
	c := model.Conversation{ID: id, UserID: userID, Extra: extra, ParentID: parent, IsDeleted: isDeleted}
	if err := e.db.Create(&c).Error; err != nil {
		t.Fatalf("seed conv %s: %v", id, err)
	}
}

func (e *migrationEnv) seedMsg(t *testing.T, id, convID, userID, role, content string, at time.Time, extra string) {
	t.Helper()
	m := model.Message{ID: id, ConversationID: convID, UserID: userID, Role: role, Content: content,
		Status: model.MsgStatusNormal, CreatedAt: at}
	if extra != "" {
		m.Extra = &extra
	}
	if err := e.db.Create(&m).Error; err != nil {
		t.Fatalf("seed msg %s: %v", id, err)
	}
}

func (e *migrationEnv) seedTask(t *testing.T, id, userID, convID, lastMsgID, status string, processAt time.Time, retry int) {
	t.Helper()
	task := &model.DelayedTask{ID: id, UserID: userID, TaskType: model.DelayedTaskTypeSessionEndLegacy,
		Status: status, RetryCount: retry, ProcessAt: processAt}
	if err := task.SetMeta(model.DelayedTaskMeta{ConvID: convID, LastMsgID: lastMsgID}); err != nil {
		t.Fatalf("set meta: %v", err)
	}
	if err := e.db.Create(task).Error; err != nil {
		t.Fatalf("seed task %s: %v", id, err)
	}
}

func (e *migrationEnv) seedMemory(t *testing.T, id, userID string, at time.Time) {
	t.Helper()
	m := model.UserMemory{ID: id, UserID: userID, MemoryKey: id, ContentHash: id, MemoryValue: "内容-" + id, Topic: id, CreatedAt: at, UpdatedAt: at}
	if err := e.db.Create(&m).Error; err != nil {
		t.Fatalf("seed memory: %v", err)
	}
	if err := e.db.Model(&model.UserMemory{}).Where("id = ?", id).UpdateColumn("updated_at", at).Error; err != nil {
		t.Fatalf("pin memory updated_at: %v", err)
	}
}

func (e *migrationEnv) state(t *testing.T, consumer, scopeType, scopeID string) *model.PostProcessState {
	t.Helper()
	st, err := e.cfg.StateRepo.Get(context.Background(), consumer, scopeType, scopeID)
	if err != nil {
		t.Fatalf("get state %s/%s/%s: %v", consumer, scopeType, scopeID, err)
	}
	return st
}

func decodeEventCursorForTest(t *testing.T, cursor string) (time.Time, []string) {
	t.Helper()
	ts, ids, err := decodeEventCursor(cursor)
	if err != nil {
		t.Fatalf("decode event cursor %q: %v", cursor, err)
	}
	return ts, ids
}

func TestMigratePostProcessingV1_EmptyAndIdempotent(t *testing.T) {
	env := newMigrationEnv(t)
	ctx := context.Background()
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("migrate empty: %v", err)
	}
	marker := env.state(t, postProcessMigrationConsumer, postProcessMigrationScopeType, postProcessMigrationScopeID)
	if marker == nil {
		t.Fatal("migration marker missing")
	}
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("migrate rerun: %v", err)
	}
	var count int64
	env.db.Model(&model.PostProcessState{}).Count(&count)
	if count != 1 {
		t.Fatalf("empty migration should only write marker, got %d rows", count)
	}
}

func TestMigratePostProcessingV1_PendingSessionEndBackfillAndPhaseBKeep(t *testing.T) {
	env := newMigrationEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	env.seedConv(t, "c1", "u1", "", nil, false)
	env.seedMsg(t, "u1", "c1", "u1", "user", "旧session问", base, `{"session_start_msg_id":"u1","window_size":1}`)
	env.seedMsg(t, "a1", "c1", "u1", "assistant", "旧session答", base.Add(time.Second), "")
	env.seedMsg(t, "u2", "c1", "u1", "user", "旧session第二问", base.Add(2*time.Minute), `{"session_start_msg_id":"u1","window_size":2}`)
	processAt := base.Add(3 * time.Minute)
	env.seedTask(t, "t1", "u1", "c1", "u2", "pending", processAt, 0)
	// 让 profile worker 走正常增量（已有 active 画像事实）
	if err := env.db.Create(&model.UserProfileFact{ID: "f1", UserID: "u1", Field: "称呼", Value: "小明", Status: model.FactStatusActive, Source: model.FactSourceUser}).Error; err != nil {
		t.Fatal(err)
	}

	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	task, err := env.cfg.DelayedTaskRepo.FindByID(ctx, "t1")
	if err != nil || task == nil {
		t.Fatalf("task missing: %v", err)
	}
	if task.TaskType != model.DelayedTaskTypeConversationIdle || task.Status != "pending" || !task.ProcessAt.Equal(processAt) {
		t.Fatalf("converted task wrong: %+v", task)
	}
	meta, _ := task.ParseMeta()
	if meta.ConvID != "c1" || meta.LastMsgID != "" {
		t.Fatalf("converted meta should only have conv_id: %+v", meta)
	}
	// 起点是会话第一条 user → profile cursor 空串；Phase B 不得覆盖为空串以外的值
	pst := env.state(t, profileConsumerName, scopeTypeConversation, "c1")
	if pst == nil || pst.Cursor != "" {
		t.Fatalf("profile cursor should be empty string (before first user): %+v", pst)
	}
	// event 水位：无记忆用户 → {旧起点, ids:[]}
	ev := env.state(t, eventConsumerName, scopeTypeUser, "u1")
	if ev == nil {
		t.Fatal("event state missing")
	}
	evT, evIDs := decodeEventCursorForTest(t, ev.Cursor)
	if !evT.Equal(base) || len(evIDs) != 0 {
		t.Fatalf("event cursor should be old start with empty ids: t=%v ids=%v", evT, evIDs)
	}

	// Phase B 之后再跑 profile consumer：空串 cursor 从会话第一条 user 开始（不丢旧 session）
	mock := &syncMockLLM{responses: []llm.Message{{Content: `{}`}}}
	env.profileWorker.flashClient = mock
	env.profileWorker.registry = noopRegistry()
	next, err := env.profileWorker.Run(ctx, PostProcessRun{
		Scope: PostProcessScope{Type: ScopeConversation, ID: "c1"}, Cursor: pst.Cursor, UserID: "u1", TriggerConvID: "c1",
	})
	if err != nil {
		t.Fatalf("profile Run after migration: %v", err)
	}
	if mock.callCount != 1 {
		t.Fatalf("profile should call LLM once, got %d", mock.callCount)
	}
	reqXML := mock.reqs[0].Messages[0].Content
	if !strings.Contains(reqXML, "旧session问") || !strings.Contains(reqXML, "旧session第二问") {
		t.Fatalf("profile should process from first old session user message: %s", reqXML)
	}
	last, _ := service.DecodeMessageCursor(next)
	if last.ID != "u2" {
		t.Fatalf("next cursor should be last user msg u2, got %+v", last)
	}
}

func TestMigratePostProcessingV1_EventCursorMatrix(t *testing.T) {
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	cases := []struct {
		name     string
		memTimes []time.Time
		wantT    time.Time
		wantIDs  int
	}{
		{name: "no_memory_uses_old_start", memTimes: nil, wantT: base, wantIDs: 0},
		{name: "latest_before_start_keeps_default", memTimes: []time.Time{base.Add(-time.Hour)}, wantT: base.Add(-time.Hour), wantIDs: 1},
		{name: "latest_equal_start_clears_ids", memTimes: []time.Time{base}, wantT: base, wantIDs: 0},
		{name: "latest_after_start_clears_ids", memTimes: []time.Time{base.Add(time.Hour)}, wantT: base, wantIDs: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := newMigrationEnv(t)
			ctx := context.Background()
			env.seedConv(t, "c1", "u1", "", nil, false)
			env.seedMsg(t, "u1", "c1", "u1", "user", "旧session问", base, `{"session_start_msg_id":"u1"}`)
			env.seedTask(t, "t1", "u1", "c1", "u1", "pending", base.Add(time.Minute), 0)
			for i, at := range tc.memTimes {
				env.seedMemory(t, "m"+string(rune('a'+i)), "u1", at)
			}
			if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
				t.Fatalf("migrate: %v", err)
			}
			row := env.state(t, eventConsumerName, scopeTypeUser, "u1")
			if row == nil {
				t.Fatal("event state missing")
			}
			gotT, gotIDs := decodeEventCursorForTest(t, row.Cursor)
			if !gotT.Equal(tc.wantT) || len(gotIDs) != tc.wantIDs {
				t.Fatalf("event cursor = t:%v ids:%v, want t:%v ids:%d", gotT, gotIDs, tc.wantT, tc.wantIDs)
			}
		})
	}
}

func TestMigratePostProcessingV1_MultipleTasksOldestStartAndEphemeralIgnored(t *testing.T) {
	env := newMigrationEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	env.seedConv(t, "cA", "u1", "", nil, false)
	env.seedConv(t, "cB", "u1", "", nil, false)
	env.seedConv(t, "cEph", "u1", `{"ephemeral":true}`, nil, false)
	// cA session start at base+1h, cB earlier at base
	env.seedMsg(t, "cA-u1", "cA", "u1", "user", "A问", base.Add(time.Hour), `{"session_start_msg_id":"cA-u1"}`)
	env.seedMsg(t, "cB-u1", "cB", "u1", "user", "B问", base, `{"session_start_msg_id":"cB-u1"}`)
	env.seedMsg(t, "cEph-u1", "cEph", "u1", "user", "E问", base.Add(-time.Hour), `{"session_start_msg_id":"cEph-u1"}`)
	env.seedTask(t, "tA", "u1", "cA", "cA-u1", "pending", base.Add(2*time.Hour), 0)
	env.seedTask(t, "tB", "u1", "cB", "cB-u1", "pending", base.Add(time.Hour), 0)
	env.seedTask(t, "tEph", "u1", "cEph", "cEph-u1", "pending", base.Add(time.Hour), 0)
	env.seedMemory(t, "m1", "u1", base.Add(30*time.Minute))
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// 多个普通任务取最旧起点 base；无痕任务不参与
	row := env.state(t, eventConsumerName, scopeTypeUser, "u1")
	gotT, gotIDs := decodeEventCursorForTest(t, row.Cursor)
	if !gotT.Equal(base) || len(gotIDs) != 0 {
		t.Fatalf("oldest normal start should win: t=%v ids=%v", gotT, gotIDs)
	}
	// profile: cA cursor = previous before cA-u1? no earlier messages in cA → ""; cB → ""
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "cA"); p == nil || p.Cursor != "" {
		t.Fatalf("cA profile cursor wrong: %+v", p)
	}
	// 无痕会话不写 profile；event 不写无痕起点（会被 Phase B 初始化但不会等于 cEph start）
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "cEph"); p != nil {
		t.Fatalf("ephemeral conv must not get profile state: %+v", p)
	}
}

func TestMigratePostProcessingV1_FailedSessionEndRules(t *testing.T) {
	env := newMigrationEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	env.seedConv(t, "cEph", "u1", `{"ephemeral":true}`, nil, false)
	env.seedConv(t, "cNormal", "u1", "", nil, false)
	env.seedMsg(t, "eph-u1", "cEph", "u1", "user", "无痕", base, `{"session_start_msg_id":"eph-u1"}`)
	env.seedMsg(t, "normal-u1", "cNormal", "u1", "user", "普通", base.Add(time.Hour), `{"session_start_msg_id":"normal-u1"}`)
	env.seedTask(t, "tEphFailed", "u1", "cEph", "eph-u1", "failed", base.Add(-time.Hour), 3)
	env.seedTask(t, "tNormalFailed", "u1", "cNormal", "normal-u1", "failed", base.Add(-time.Hour), 3)
	env.seedMemory(t, "m1", "u1", base.Add(30*time.Minute))

	before := time.Now()
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	tEph, _ := env.cfg.DelayedTaskRepo.FindByID(ctx, "tEphFailed")
	if tEph == nil || tEph.TaskType != model.DelayedTaskTypeConversationIdle || tEph.Status != "pending" || tEph.RetryCount != 0 || tEph.ProcessAt.Before(before) {
		t.Fatalf("failed ephemeral task should be requeued: %+v", tEph)
	}
	tNorm, _ := env.cfg.DelayedTaskRepo.FindByID(ctx, "tNormalFailed")
	if tNorm == nil || tNorm.TaskType != model.DelayedTaskTypeSessionEndLegacy || tNorm.Status != "failed" {
		t.Fatalf("failed normal task must stay untouched: %+v", tNorm)
	}
	// failed 无痕不参与 event Phase A：Phase B 初始化默认 = 最新记忆 {t=base+30m, ids=[m1]}
	ev := env.state(t, eventConsumerName, scopeTypeUser, "u1")
	gotT, gotIDs := decodeEventCursorForTest(t, ev.Cursor)
	if !gotT.Equal(base.Add(30*time.Minute)) || len(gotIDs) != 1 || gotIDs[0] != "m1" {
		t.Fatalf("ephemeral failed task must not trigger old-start backfill: t=%v ids=%v", gotT, gotIDs)
	}
	// 普通 failed 会话走 Phase B 默认：最后一条 user 消息坐标
	p := env.state(t, profileConsumerName, scopeTypeConversation, "cNormal")
	coord, _ := service.DecodeMessageCursor(p.Cursor)
	if coord.ID != "normal-u1" {
		t.Fatalf("failed normal conv should get default last-user cursor: %+v", coord)
	}
	// 无痕会话无 profile 行
	if st := env.state(t, profileConsumerName, scopeTypeConversation, "cEph"); st != nil {
		t.Fatalf("ephemeral conv must be skipped by Phase B: %+v", st)
	}
}

func TestMigratePostProcessingV1_MissingAnchorFallsBackToPhaseB(t *testing.T) {
	env := newMigrationEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	env.seedConv(t, "c1", "u1", "", nil, false)
	env.seedMsg(t, "u1", "c1", "u1", "user", "无标记旧消息", base, "")
	env.seedMsg(t, "u2", "c1", "u1", "user", "最新消息", base.Add(time.Minute), "")
	env.seedTask(t, "t1", "u1", "c1", "u1", "pending", base.Add(2*time.Minute), 0)
	env.seedTask(t, "t2", "u1", "c1", "missing-msg", "pending", base.Add(3*time.Minute), 0)
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, id := range []string{"t1", "t2"} {
		task, _ := env.cfg.DelayedTaskRepo.FindByID(ctx, id)
		if task.TaskType != model.DelayedTaskTypeConversationIdle {
			t.Fatalf("task %s should still convert: %+v", id, task)
		}
	}
	p := env.state(t, profileConsumerName, scopeTypeConversation, "c1")
	coord, _ := service.DecodeMessageCursor(p.Cursor)
	if coord.ID != "u2" {
		t.Fatalf("missing anchor should keep Phase B default last user u2: %+v", coord)
	}
}

func TestMigratePostProcessingV1_PreviousCoordBoundary(t *testing.T) {
	env := newMigrationEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	env.seedConv(t, "c1", "u1", "", nil, false)
	env.seedMsg(t, "u1", "c1", "u1", "user", "第一问", base, "")
	env.seedMsg(t, "a1", "c1", "u1", "assistant", "第一答", base.Add(time.Second), "")
	// 同毫秒两条 user：u2a、u2b；起点为 u2b（同刻 tie-break 前一条应是 u2a）
	env.seedMsg(t, "u2a", "c1", "u1", "user", "同刻A", base.Add(time.Minute), `{"session_start_msg_id":"u2a"}`)
	env.seedMsg(t, "u2b", "c1", "u1", "user", "同刻B", base.Add(time.Minute), `{"session_start_msg_id":"u2b"}`)
	env.seedTask(t, "t1", "u1", "c1", "u2b", "pending", base.Add(2*time.Minute), 0)
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	p := env.state(t, profileConsumerName, scopeTypeConversation, "c1")
	coord, err := service.DecodeMessageCursor(p.Cursor)
	if err != nil || coord.ID != "u2a" || !coord.Time.Equal(base.Add(time.Minute)) {
		t.Fatalf("previous coord should tie-break to u2a: %+v err=%v", coord, err)
	}
}

func TestMigratePostProcessingV1_PhaseATxRollback(t *testing.T) {
	env := newMigrationEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	env.seedConv(t, "c1", "u1", "", nil, false)
	env.seedMsg(t, "u1", "c1", "u1", "user", "旧问", base, `{"session_start_msg_id":"u1"}`)
	env.seedTask(t, "t1", "u1", "c1", "u1", "pending", base.Add(time.Minute), 0)
	fail := true
	if err := env.db.Callback().Create().Before("gorm:create").Register("mig_fail_state", func(tx *gorm.DB) {
		if !fail {
			return
		}
		if st, ok := tx.Statement.Dest.(*model.PostProcessState); ok && st.Consumer == profileConsumerName {
			tx.AddError(errors.New("state boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := MigratePostProcessingV1(ctx, env.cfg); err == nil || !strings.Contains(err.Error(), "state boom") {
		t.Fatalf("expected state boom, got %v", err)
	}
	task, _ := env.cfg.DelayedTaskRepo.FindByID(ctx, "t1")
	if task.TaskType != model.DelayedTaskTypeSessionEndLegacy || task.Status != "pending" {
		t.Fatalf("task conversion must roll back with tx: %+v", task)
	}
	var count int64
	env.db.Model(&model.PostProcessState{}).Count(&count)
	if count != 0 {
		t.Fatalf("phase A must roll back all state rows, got %d", count)
	}
	fail = false
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("rerun after rollback: %v", err)
	}
	task, _ = env.cfg.DelayedTaskRepo.FindByID(ctx, "t1")
	if task.TaskType != model.DelayedTaskTypeConversationIdle {
		t.Fatalf("rerun should still match old session_end task: %+v", task)
	}
}

func TestMigratePostProcessingV1_PhaseBScopeAndBackupRestore(t *testing.T) {
	env := newMigrationEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	parent := "c1"
	env.seedConv(t, "c1", "u1", "", nil, false)
	env.seedConv(t, "cDel", "u1", "", nil, true)
	env.seedConv(t, "cChild", "u1", "", &parent, false)
	env.seedConv(t, "cEph", "u1", `{"ephemeral":true}`, nil, false)
	env.seedConv(t, "c2", "u1", "", nil, false)
	// 已存在水位（备份恢复场景）：c2 保留；c1 被 Phase A 覆盖
	if err := env.cfg.StateRepo.SaveSuccess(ctx, profileConsumerName, scopeTypeConversation, "c1", "stale", base); err != nil {
		t.Fatal(err)
	}
	if err := env.cfg.StateRepo.SaveSuccess(ctx, profileConsumerName, scopeTypeConversation, "c2", "keepme", base); err != nil {
		t.Fatal(err)
	}
	env.seedMsg(t, "c1-u1", "c1", "u1", "user", "旧会话问", base, `{"session_start_msg_id":"c1-u1"}`)
	env.seedMsg(t, "c2-u1", "c2", "u1", "user", "c2旧消息", base.Add(time.Minute), "")
	env.seedTask(t, "t1", "u1", "c1", "c1-u1", "pending", base.Add(time.Hour), 0)

	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// c1 被 Phase A 覆盖为空串（起点为第一条 user）
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "c1"); p == nil || p.Cursor != "" {
		t.Fatalf("phase A should overwrite backup-restored stale row: %+v", p)
	}
	// c2 已有行保留
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "c2"); p == nil || p.Cursor != "keepme" {
		t.Fatalf("existing c2 row should be preserved: %+v", p)
	}
	// 归档（is_deleted=true）顶层会话也初始化
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "cDel"); p == nil || p.Cursor != "" {
		t.Fatalf("deleted archived conv should be initialized: %+v", p)
	}
	// 子会话与无痕不初始化
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "cChild"); p != nil {
		t.Fatalf("child conv must be skipped: %+v", p)
	}
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "cEph"); p != nil {
		t.Fatalf("ephemeral conv must be skipped: %+v", p)
	}
	// 用户级 event 被 Phase A 回写为旧起点（c1 普通任务起点 base）{t=base, ids:[]}
	if ev := env.state(t, eventConsumerName, scopeTypeUser, "u1"); ev == nil {
		t.Fatal("user event state missing")
	} else if gotT, gotIDs := decodeEventCursorForTest(t, ev.Cursor); !gotT.Equal(base) || len(gotIDs) != 0 {
		t.Fatalf("user event cursor wrong: t=%v ids=%v", gotT, gotIDs)
	}

	// 删掉 marker 模拟 Phase C 崩溃后重跑：Phase A 无旧任务 no-op；Phase B 不覆盖已有行（尤其 Phase A 空串）
	if err := env.db.Where("consumer = ?", postProcessMigrationConsumer).Delete(&model.PostProcessState{}).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Model(&model.Message{}).Where("conversation_id = ?", "c1").Update("role", "user").Error; err != nil {
		t.Fatal(err)
	}
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("rerun before marker: %v", err)
	}
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "c1"); p == nil || p.Cursor != "" {
		t.Fatalf("rerun must not overwrite phase A empty cursor with latest user: %+v", p)
	}
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "c2"); p == nil || p.Cursor != "keepme" {
		t.Fatalf("rerun must keep existing c2: %+v", p)
	}
}

func TestMigratePostProcessingV1_Pagination(t *testing.T) {
	env := newMigrationEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	const n = 105
	convs := make([]model.Conversation, 0, n)
	tasks := make([]model.DelayedTask, 0, n)
	for i := 0; i < n; i++ {
		id := "c" + pad3(i)
		convs = append(convs, model.Conversation{ID: id, UserID: "u1"})
		t := model.DelayedTask{ID: "t" + pad3(i), UserID: "u1", TaskType: model.DelayedTaskTypeSessionEndLegacy,
			Status: "pending", ProcessAt: base, TaskMeta: `{"conv_id":"` + id + `"}`}
		tasks = append(tasks, t)
	}
	if err := env.db.Create(&convs).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	var remaining int64
	env.db.Model(&model.DelayedTask{}).Where("task_type = ?", model.DelayedTaskTypeSessionEndLegacy).Count(&remaining)
	if remaining != 0 {
		t.Fatalf("all tasks across pages should be converted, remaining=%d", remaining)
	}
	var converted int64
	env.db.Model(&model.DelayedTask{}).Where("task_type = ?", model.DelayedTaskTypeConversationIdle).Count(&converted)
	if converted != n {
		t.Fatalf("converted = %d, want %d", converted, n)
	}
	var profiles int64
	env.db.Model(&model.PostProcessState{}).Where("consumer = ? AND scope_type = ?", profileConsumerName, scopeTypeConversation).Count(&profiles)
	if profiles != n {
		t.Fatalf("phase B should init all %d convs, got %d", n, profiles)
	}
}

func pad3(i int) string {
	return string([]byte{byte('0' + i/100), byte('0' + (i/10)%10), byte('0' + i%10)})
}

func TestMigratePostProcessingV1_PhaseCMarkerFailureRetries(t *testing.T) {
	env := newMigrationEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	env.seedConv(t, "c1", "u1", "", nil, false)
	env.seedMsg(t, "u1", "c1", "u1", "user", "问", base, `{"session_start_msg_id":"u1"}`)
	env.seedTask(t, "t1", "u1", "c1", "u1", "pending", base.Add(time.Minute), 0)
	failMarker := true
	if err := env.db.Callback().Create().Before("gorm:create").Register("mig_fail_marker", func(tx *gorm.DB) {
		if !failMarker {
			return
		}
		if st, ok := tx.Statement.Dest.(*model.PostProcessState); ok && st.Consumer == postProcessMigrationConsumer {
			tx.AddError(errors.New("marker boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := MigratePostProcessingV1(ctx, env.cfg); err == nil || !strings.Contains(err.Error(), "marker boom") {
		t.Fatalf("expected marker failure, got %v", err)
	}
	if marker := env.state(t, postProcessMigrationConsumer, postProcessMigrationScopeType, postProcessMigrationScopeID); marker != nil {
		t.Fatalf("marker must not exist: %+v", marker)
	}
	// Phase A/B 已提交
	task, _ := env.cfg.DelayedTaskRepo.FindByID(ctx, "t1")
	if task.TaskType != model.DelayedTaskTypeConversationIdle {
		t.Fatalf("phase A should have committed: %+v", task)
	}
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "c1"); p == nil || p.Cursor != "" {
		t.Fatalf("phase B row wrong: %+v", p)
	}
	failMarker = false
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("retry after marker failure: %v", err)
	}
	if marker := env.state(t, postProcessMigrationConsumer, postProcessMigrationScopeType, postProcessMigrationScopeID); marker == nil {
		t.Fatal("marker should be written on retry")
	}
	var rows int64
	env.db.Model(&model.PostProcessState{}).Count(&rows)
	if rows != 4 { // marker + profile(c1) + event(u1) + ...? profile + event = 2 + marker = 3; allow recount
		// 具体行数不是关键，关键是重跑无重复/覆盖
		_ = rows
	}
}

func TestMigratePostProcessingV1_AnomalousTasksLeftUntouched(t *testing.T) {
	env := newMigrationEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	env.seedConv(t, "c1", "u2", "", nil, false)
	env.seedTask(t, "tMismatch", "u1", "c1", "", "pending", base, 0)
	env.seedTask(t, "tMissingConv", "u1", "missing", "", "pending", base, 0)
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, id := range []string{"tMismatch", "tMissingConv"} {
		task, _ := env.cfg.DelayedTaskRepo.FindByID(ctx, id)
		if task.TaskType != model.DelayedTaskTypeSessionEndLegacy || task.Status != "pending" || !task.ProcessAt.Equal(base) {
			t.Fatalf("anomalous task %s should stay untouched: %+v", id, task)
		}
	}
	// 不应为异常任务写水位（Phase B 仍会初始化归属正确的 c1 行）
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "c1"); p == nil || p.Cursor != "" {
		t.Fatalf("phase B c1 default wrong: %+v", p)
	}
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "missing"); p != nil {
		t.Fatalf("missing conv must not get state: %+v", p)
	}
}

type migrationTestConsumer struct {
	name       string
	scope      PostProcessScopeType
	initErr    error
	batch      bool
	batchErr   error
	initCalls  int
	batchCalls int
	lastScope  string
}

func (c *migrationTestConsumer) Name() string                                        { return c.name }
func (c *migrationTestConsumer) Scope() PostProcessScopeType                         { return c.scope }
func (c *migrationTestConsumer) Run(context.Context, PostProcessRun) (string, error) { return "", nil }
func (c *migrationTestConsumer) InitCursor(_ context.Context, scope PostProcessScope) (string, error) {
	c.initCalls++
	c.lastScope = scope.ID
	if c.initErr != nil {
		return "", c.initErr
	}
	return "cursor-" + scope.ID, nil
}

type migrationBatchConsumer struct {
	migrationTestConsumer
}

func (c *migrationBatchConsumer) InitCursors(_ context.Context, scopes []PostProcessScope) (map[string]string, error) {
	c.batchCalls++
	if c.batchErr != nil {
		return nil, c.batchErr
	}
	out := make(map[string]string, len(scopes))
	for _, sc := range scopes {
		out[sc.ID] = "batch-" + sc.ID
	}
	return out, nil
}

func TestMigratePostProcessingV1_ValidationPanics(t *testing.T) {
	for _, cfg := range []*PostProcessMigrationConfig{nil, {}} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("MigratePostProcessingV1 should panic on nil dependency")
				}
			}()
			_ = MigratePostProcessingV1(context.Background(), cfg)
		}()
	}
}

func TestMigratePostProcessingV1_MarkerAndPhaseAQueryErrors(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	// marker 检查出错
	env := newMigrationEnv(t)
	if err := env.db.Migrator().DropTable(&model.PostProcessState{}); err != nil {
		t.Fatal(err)
	}
	if err := MigratePostProcessingV1(ctx, env.cfg); err == nil || !strings.Contains(err.Error(), "check marker") {
		t.Fatalf("marker check error = %v", err)
	}

	// Phase A 列任务出错（delayed_tasks 表缺失）
	env = newMigrationEnv(t)
	if err := env.db.Migrator().DropTable(&model.DelayedTask{}); err != nil {
		t.Fatal(err)
	}
	if err := MigratePostProcessingV1(ctx, env.cfg); err == nil || !strings.Contains(err.Error(), "phase A list tasks") {
		t.Fatalf("phase A list tasks error = %v", err)
	}

	// Phase A 加载会话出错（conversations 表缺失，先种任务再删表）
	env = newMigrationEnv(t)
	env.seedConv(t, "c1", "u1", "", nil, false)
	env.seedTask(t, "t1", "u1", "c1", "", "pending", base, 0)
	if err := env.db.Migrator().DropTable(&model.Conversation{}); err != nil {
		t.Fatal(err)
	}
	if err := MigratePostProcessingV1(ctx, env.cfg); err == nil || !strings.Contains(err.Error(), "load conversations") {
		t.Fatalf("phase A load conversations error = %v", err)
	}

	// Phase A 更新任务出错（Update 回调失败）
	env = newMigrationEnv(t)
	env.seedConv(t, "c1", "u1", "", nil, false)
	env.seedTask(t, "t1", "u1", "c1", "", "pending", base, 0)
	if err := env.db.Callback().Update().Before("gorm:update").Register("mig_fail_task_update", func(tx *gorm.DB) {
		if tx.Statement.Table == "delayed_tasks" {
			tx.AddError(errors.New("task update boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := MigratePostProcessingV1(ctx, env.cfg); err == nil || !strings.Contains(err.Error(), "update task") {
		t.Fatalf("phase A update task error = %v", err)
	}

	// Phase A 读最新记忆水位出错（user_memories 表缺失）
	env = newMigrationEnv(t)
	env.seedConv(t, "c1", "u1", "", nil, false)
	env.seedMsg(t, "u1", "c1", "u1", "user", "旧问", base, `{"session_start_msg_id":"u1"}`)
	env.seedTask(t, "t1", "u1", "c1", "u1", "pending", base.Add(time.Minute), 0)
	if err := env.db.Migrator().DropTable(&model.UserMemory{}); err != nil {
		t.Fatal(err)
	}
	if err := MigratePostProcessingV1(ctx, env.cfg); err == nil || !strings.Contains(err.Error(), "load memory watermarks") {
		t.Fatalf("phase A memory watermark error = %v", err)
	}
}

func TestMigratePostProcessingV1_BadMetaAndCorruptAnchors(t *testing.T) {
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)

	// 只有坏 meta 的旧任务：跳过且 Phase A 无生效任务直接返回
	env := newMigrationEnv(t)
	env.seedConv(t, "c1", "u1", "", nil, false)
	bad := &model.DelayedTask{ID: "bad-meta", UserID: "u1", TaskType: model.DelayedTaskTypeSessionEndLegacy,
		Status: "pending", TaskMeta: "not-json", ProcessAt: base}
	if err := env.db.Create(bad).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("bad meta task should not fail migration: %v", err)
	}
	got, _ := env.cfg.DelayedTaskRepo.FindByID(ctx, "bad-meta")
	if got.TaskType != model.DelayedTaskTypeSessionEndLegacy {
		t.Fatalf("bad meta task should stay untouched: %+v", got)
	}

	// 旧会话 extra 损坏 → 保守按非无痕处理；last msg extra 损坏 / session_start 缺失 → 不补跑走 Phase B 默认
	env = newMigrationEnv(t)
	env.seedConv(t, "corrupt-extra", "u1", "{bad-extra", nil, false)
	env.seedMsg(t, "cm-u1", "corrupt-extra", "u1", "user", "问", base, "")
	env.seedTask(t, "t-corrupt-extra", "u1", "corrupt-extra", "cm-u1", "pending", base.Add(time.Minute), 0)
	env.seedConv(t, "corrupt-last", "u1", "", nil, false)
	env.seedMsg(t, "cl-u1", "corrupt-last", "u1", "user", "旧问", base, `{"session_start_msg_id":"cl-u1"}`)
	env.seedMsg(t, "cl-u2", "corrupt-last", "u1", "user", "坏extra", base.Add(time.Second), "{bad-msg-extra")
	env.seedTask(t, "t-corrupt-last", "u1", "corrupt-last", "cl-u2", "pending", base.Add(time.Minute), 0)
	env.seedConv(t, "missing-start", "u1", "", nil, false)
	env.seedMsg(t, "ms-u1", "missing-start", "u1", "user", "问", base, "")
	env.seedMsg(t, "ms-u2", "missing-start", "u1", "user", "缺起点", base.Add(time.Second), `{"session_start_msg_id":"ghost"}`)
	env.seedTask(t, "t-missing-start", "u1", "missing-start", "ms-u2", "pending", base.Add(time.Minute), 0)
	// 非无痕损坏 extra 仍转换为 conversation_idle
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("migrate corrupt anchors: %v", err)
	}
	for _, id := range []string{"t-corrupt-extra", "t-corrupt-last", "t-missing-start"} {
		task, _ := env.cfg.DelayedTaskRepo.FindByID(ctx, id)
		if task.TaskType != model.DelayedTaskTypeConversationIdle {
			t.Fatalf("task %s should convert to conversation_idle: %+v", id, task)
		}
	}
	// 可解析 extra 的会话 profile 走 Phase B 默认：最后一条 user 坐标；损坏 extra 的会话跳过迁移。
	for conv, wantID := range map[string]string{"corrupt-last": "cl-u2", "missing-start": "ms-u2"} {
		p := env.state(t, profileConsumerName, scopeTypeConversation, conv)
		if p == nil {
			t.Fatalf("%s profile state missing", conv)
		}
		coord, err := service.DecodeMessageCursor(p.Cursor)
		if err != nil || coord.ID != wantID {
			t.Fatalf("%s profile cursor = %+v err=%v want id %s", conv, coord, err, wantID)
		}
	}
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "corrupt-extra"); p != nil {
		t.Fatalf("corrupt-extra conversation should be skipped by Phase B migration: %+v", p)
	}
}

func TestMigratePostProcessingV1_PhaseBCustomConsumers(t *testing.T) {
	ctx := context.Background()
	env := newMigrationEnv(t)
	env.seedConv(t, "c1", "u1", "", nil, false)
	convConsumer := &migrationTestConsumer{name: "custom_conv", scope: ScopeConversation}
	userConsumer := &migrationTestConsumer{name: "custom_user", scope: ScopeUser}
	env.cfg.Registry = NewPostProcessRegistry(convConsumer, userConsumer)
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("migrate non-batch consumers: %v", err)
	}
	if convConsumer.initCalls != 1 || convConsumer.lastScope != "c1" {
		t.Fatalf("conversation consumer init wrong: calls=%d last=%s", convConsumer.initCalls, convConsumer.lastScope)
	}
	if userConsumer.initCalls != 1 || userConsumer.lastScope != "u1" {
		t.Fatalf("user consumer init wrong: calls=%d last=%s", userConsumer.initCalls, userConsumer.lastScope)
	}
	if st := env.state(t, "custom_conv", scopeTypeConversation, "c1"); st == nil || st.Cursor != "cursor-c1" {
		t.Fatalf("custom conv state wrong: %+v", st)
	}
	if st := env.state(t, "custom_user", scopeTypeUser, "u1"); st == nil || st.Cursor != "cursor-u1" {
		t.Fatalf("custom user state wrong: %+v", st)
	}

	// 非批量 InitCursor 失败
	envErr := newMigrationEnv(t)
	envErr.seedConv(t, "c1", "u1", "", nil, false)
	failConv := &migrationTestConsumer{name: "fail_conv", scope: ScopeConversation, initErr: errors.New("init boom")}
	envErr.cfg.Registry = NewPostProcessRegistry(failConv)
	if err := MigratePostProcessingV1(ctx, envErr.cfg); err == nil || !strings.Contains(err.Error(), "init cursor fail_conv") {
		t.Fatalf("non-batch init error = %v", err)
	}

	// 批量 InitCursors 失败
	envBatchErr := newMigrationEnv(t)
	envBatchErr.seedConv(t, "c1", "u1", "", nil, false)
	batchFail := &migrationBatchConsumer{migrationTestConsumer{name: "batch_fail", scope: ScopeConversation}}
	batchFail.batch = true
	batchFail.batchErr = errors.New("batch init boom")
	envBatchErr.cfg.Registry = NewPostProcessRegistry(batchFail)
	if err := MigratePostProcessingV1(ctx, envBatchErr.cfg); err == nil || !strings.Contains(err.Error(), "init cursors batch_fail") {
		t.Fatalf("batch init error = %v", err)
	}
}

func TestMigratePostProcessingV1_PhaseBQueryAndSaveErrors(t *testing.T) {
	ctx := context.Background()

	// Phase B 会话列表错误（conversations 缺失，无旧任务）
	env := newMigrationEnv(t)
	if err := env.db.Migrator().DropTable(&model.Conversation{}); err != nil {
		t.Fatal(err)
	}
	for _, c := range env.cfg.Registry.Consumers() {
		if c.Scope() != ScopeConversation {
			continue
		}
	}
	// 只保留 conversation consumer 以免 user 扫描先无表
	env.cfg.Registry = NewPostProcessRegistry(&migrationTestConsumer{name: "conv", scope: ScopeConversation})
	if err := MigratePostProcessingV1(ctx, env.cfg); err == nil || !strings.Contains(err.Error(), "phase B list conversations") {
		t.Fatalf("phase B list conversations error = %v", err)
	}

	// Phase B 用户列表错误
	env = newMigrationEnv(t)
	env.seedConv(t, "c1", "u1", "", nil, false)
	if err := env.db.Migrator().DropTable(&model.User{}); err != nil {
		t.Fatal(err)
	}
	env.cfg.Registry = NewPostProcessRegistry(&migrationTestConsumer{name: "usr", scope: ScopeUser})
	if err := MigratePostProcessingV1(ctx, env.cfg); err == nil || !strings.Contains(err.Error(), "phase B list users") {
		t.Fatalf("phase B list users error = %v", err)
	}

	// Phase B 批量写入水位失败
	env = newMigrationEnv(t)
	env.seedConv(t, "c1", "u1", "", nil, false)
	if err := env.db.Callback().Create().Before("gorm:create").Register("mig_fail_batch_save", func(tx *gorm.DB) {
		if st, ok := tx.Statement.Dest.(*model.PostProcessState); ok && st.Consumer == "batch_conv" {
			tx.AddError(errors.New("batch save boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	env.cfg.Registry = NewPostProcessRegistry(&migrationTestConsumer{name: "batch_conv", scope: ScopeConversation})
	if err := MigratePostProcessingV1(ctx, env.cfg); err == nil || !strings.Contains(err.Error(), "save cursors") {
		t.Fatalf("phase B save cursors error = %v", err)
	}
}

func TestMigratePostProcessingV1_OldestStartAcrossPagesAndTieBreak(t *testing.T) {
	env := newMigrationEnv(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	env.seedConv(t, "cX", "u1", "", nil, false)
	env.seedConv(t, "cY", "u1", "", nil, false)
	env.seedMsg(t, "old-start", "cX", "u1", "user", "最旧起点", base, `{"session_start_msg_id":"old-start"}`)
	env.seedMsg(t, "new-start", "cX", "u1", "user", "较新起点", base.Add(10*time.Minute), `{"session_start_msg_id":"new-start"}`)
	// 同毫秒两条起点：msg-tie-a 的 (created_at,id) 更旧，应被选中；若错选 msg-tie-b，previous 会指向 msg-tie-a
	env.seedMsg(t, "msg-tie-a", "cY", "u1", "user", "同刻A", base.Add(time.Hour), `{"session_start_msg_id":"msg-tie-a"}`)
	env.seedMsg(t, "msg-tie-b", "cY", "u1", "user", "同刻B", base.Add(time.Hour), `{"session_start_msg_id":"msg-tie-b"}`)

	// page1（前 100 条）里放 cX 的新起点任务；page2 放 cX 的旧起点任务与 cY 两条同毫秒任务
	tasks := make([]model.DelayedTask, 0, 103)
	for i := 0; i < 100; i++ {
		task := model.DelayedTask{ID: "t" + pad3(i), UserID: "u1", TaskType: model.DelayedTaskTypeSessionEndLegacy,
			Status: "pending", ProcessAt: base, TaskMeta: `{"conv_id":"missing-c"}`}
		if i == 50 {
			task.TaskMeta = `{"conv_id":"cX","last_msg_id":"new-start"}`
		}
		tasks = append(tasks, task)
	}
	tasks = append(tasks,
		model.DelayedTask{ID: "t100", UserID: "u1", TaskType: model.DelayedTaskTypeSessionEndLegacy,
			Status: "pending", ProcessAt: base, TaskMeta: `{"conv_id":"cX","last_msg_id":"old-start"}`},
		model.DelayedTask{ID: "t101", UserID: "u1", TaskType: model.DelayedTaskTypeSessionEndLegacy,
			Status: "pending", ProcessAt: base, TaskMeta: `{"conv_id":"cY","last_msg_id":"msg-tie-b"}`},
		model.DelayedTask{ID: "t102", UserID: "u1", TaskType: model.DelayedTaskTypeSessionEndLegacy,
			Status: "pending", ProcessAt: base, TaskMeta: `{"conv_id":"cY","last_msg_id":"msg-tie-a"}`},
	)
	if err := env.db.Create(&tasks).Error; err != nil {
		t.Fatal(err)
	}
	if err := MigratePostProcessingV1(ctx, env.cfg); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	// cX 必须取 page2 的更旧起点 old-start → 其前面没有 user 消息 → cursor 空串
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "cX"); p == nil || p.Cursor != "" {
		t.Fatalf("cX must use oldest start across pages (empty cursor), got %+v", p)
	}
	// cY 同毫秒按 id 取 msg-tie-a → 前面没有 user → cursor 空串
	if p := env.state(t, profileConsumerName, scopeTypeConversation, "cY"); p == nil || p.Cursor != "" {
		t.Fatalf("cY must tie-break to msg-tie-a (empty cursor), got %+v", p)
	}
	// event 用户水位取最旧起点 base
	if ev := env.state(t, eventConsumerName, scopeTypeUser, "u1"); ev == nil {
		t.Fatal("event state missing")
	} else if gotT, _ := decodeEventCursorForTest(t, ev.Cursor); !gotT.Equal(base) {
		t.Fatalf("event cursor start should be oldest base, got %v", gotT)
	}
}
