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

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type testPostProcessConsumer struct {
	name  string
	scope PostProcessScopeType
	run   func(ctx context.Context, run PostProcessRun) (string, error)
	init  func(ctx context.Context, scope PostProcessScope) (string, error)
}

func (c *testPostProcessConsumer) Name() string                { return c.name }
func (c *testPostProcessConsumer) Scope() PostProcessScopeType { return c.scope }
func (c *testPostProcessConsumer) InitCursor(ctx context.Context, scope PostProcessScope) (string, error) {
	if c.init != nil {
		return c.init(ctx, scope)
	}
	return "", nil
}
func (c *testPostProcessConsumer) Run(ctx context.Context, run PostProcessRun) (string, error) {
	return c.run(ctx, run)
}

func TestPostProcessRegistry(t *testing.T) {
	a := &testPostProcessConsumer{name: "a", scope: ScopeConversation}
	b := &testPostProcessConsumer{name: "b", scope: ScopeUser}
	r := NewPostProcessRegistry(a, b)
	if len(r.Consumers()) != 2 || r.Consumers()[0].Name() != "a" || r.Consumers()[1].Name() != "b" {
		t.Fatalf("registry order wrong: %+v", r.Consumers())
	}
	// 重名 panic
	mustPanic := func(name string, fn func()) {
		t.Helper()
		defer func() {
			if recover() == nil {
				t.Fatalf("%s should panic", name)
			}
		}()
		fn()
	}
	mustPanic("nil consumer", func() { r.Register(nil) })
	mustPanic("empty name", func() { r.Register(&testPostProcessConsumer{name: "", scope: ScopeUser}) })
	mustPanic("duplicate name", func() { r.Register(&testPostProcessConsumer{name: "a", scope: ScopeUser}) })
	mustPanic("invalid scope", func() { r.Register(&testPostProcessConsumer{name: "x", scope: "bad"}) })
}

func setupRunnerDB(t *testing.T) (*gorm.DB, *service.ConversationRepo, *service.PostProcessStateRepo, *service.DelayedTaskRepo) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "runner.db")+"?_busy_timeout=5000"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.PostProcessState{}, &model.DelayedTask{},
		&model.UserMemory{}, &model.Embedding{}, &model.EmbeddingChunk{}, &model.ContentVersion{},
		&model.ConversationSummary{}, &model.ConversationPlan{}, &model.MessageShare{}, &model.Artifact{},
		&model.RawContent{}, &model.ConversationCompaction{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db, service.NewConversationRepo(db, service.NewConversationRuntime()), service.NewPostProcessStateRepo(db), service.NewDelayedTaskRepo(db)
}

func TestPostProcessRunner_NormalAndConsumerIsolation(t *testing.T) {
	db, convRepo, stateRepo, _ := setupRunnerDB(t)
	ctx := context.Background()
	if err := db.Create(&model.Conversation{ID: "c1", UserID: "u1"}).Error; err != nil {
		t.Fatal(err)
	}
	var runs []PostProcessRun
	profile := &testPostProcessConsumer{name: "profile_extract", scope: ScopeConversation, run: func(ctx context.Context, run PostProcessRun) (string, error) {
		runs = append(runs, run)
		if run.Cursor == "" {
			return "p1", nil
		}
		return run.Cursor, nil
	}}
	event := &testPostProcessConsumer{name: "event_assemble", scope: ScopeUser, run: func(ctx context.Context, run PostProcessRun) (string, error) {
		runs = append(runs, run)
		return "e1", nil
	}}
	purge := &fakePurger{ephemeral: false}
	runner := NewPostProcessRunner(&PostProcessRunnerConfig{
		Runtime:  service.NewConversationRuntime(),
		ConvRepo: convRepo, StateRepo: stateRepo,
		Registry: NewPostProcessRegistry(profile, event), Purge: purge,
	})
	if err := runner.ProcessConversationIdle(ctx, "c1", "u1"); err != nil {
		t.Fatalf("ProcessConversationIdle: %v", err)
	}
	if len(runs) != 2 {
		t.Fatalf("expected 2 consumer runs, got %d", len(runs))
	}
	if runs[0].Scope.Type != ScopeConversation || runs[0].Scope.ID != "c1" || runs[0].UserID != "u1" || runs[0].TriggerConvID != "c1" {
		t.Fatalf("profile run args wrong: %+v", runs[0])
	}
	if runs[1].Scope.Type != ScopeUser || runs[1].Scope.ID != "u1" || runs[1].UserID != "u1" || runs[1].TriggerConvID != "c1" {
		t.Fatalf("event run args wrong: %+v", runs[1])
	}
	stP, err := stateRepo.Get(ctx, "profile_extract", "conversation", "c1")
	if err != nil || stP == nil || stP.Cursor != "p1" || stP.LastError != "" || stP.LastRunAt == nil {
		t.Fatalf("profile state wrong: %+v err=%v", stP, err)
	}
	stE, _ := stateRepo.Get(ctx, "event_assemble", "user", "u1")
	if stE == nil || stE.Cursor != "e1" {
		t.Fatalf("event state wrong: %+v", stE)
	}

	// 再跑一次：传入已存 cursor
	runs = nil
	if err := runner.ProcessConversationIdle(ctx, "c1", "u1"); err != nil {
		t.Fatal(err)
	}
	if runs[0].Cursor != "p1" || runs[1].Cursor != "e1" {
		t.Fatalf("second run cursor wrong: %+v", runs)
	}

	// T-RUN-02：A 失败不推进、写 LastError；B 成功推进；重试 A 从原 cursor 重跑
	failA := true
	var aCursors []string
	var bCursors []string
	a := &testPostProcessConsumer{name: "a", scope: ScopeConversation, run: func(ctx context.Context, run PostProcessRun) (string, error) {
		aCursors = append(aCursors, run.Cursor)
		if failA {
			return "ignored", errors.New("a failed")
		}
		return "a-new", nil
	}}
	b := &testPostProcessConsumer{name: "b", scope: ScopeUser, run: func(ctx context.Context, run PostProcessRun) (string, error) {
		bCursors = append(bCursors, run.Cursor)
		return "b-new", nil
	}}
	runnerAB := NewPostProcessRunner(&PostProcessRunnerConfig{
		Runtime:  service.NewConversationRuntime(),
		ConvRepo: convRepo, StateRepo: stateRepo,
		Registry: NewPostProcessRegistry(a, b), Purge: purge,
	})
	if err := stateRepo.SaveSuccess(ctx, "a", "conversation", "c1", "a-old", timeNow()); err != nil {
		t.Fatal(err)
	}
	if err := stateRepo.SaveSuccess(ctx, "b", "user", "u1", "b-old", timeNow()); err != nil {
		t.Fatal(err)
	}
	err = runnerAB.ProcessConversationIdle(ctx, "c1", "u1")
	if err == nil || !strings.Contains(err.Error(), "a failed") {
		t.Fatalf("expected aggregated error, got %v", err)
	}
	stA, _ := stateRepo.Get(ctx, "a", "conversation", "c1")
	if stA.Cursor != "a-old" || stA.LastError != "a failed" {
		t.Fatalf("failed consumer state wrong: %+v", stA)
	}
	stB, _ := stateRepo.Get(ctx, "b", "user", "u1")
	if stB.Cursor != "b-new" || stB.LastError != "" {
		t.Fatalf("succeeded consumer should advance: %+v", stB)
	}
	failA = false
	if err := runnerAB.ProcessConversationIdle(ctx, "c1", "u1"); err != nil {
		t.Fatalf("retry should succeed: %v", err)
	}
	if len(aCursors) != 2 || aCursors[0] != "a-old" || aCursors[1] != "a-old" {
		t.Fatalf("failed consumer cursor should be replayed from original: %v", aCursors)
	}
	if len(bCursors) != 2 || bCursors[0] != "b-old" || bCursors[1] != "b-new" {
		t.Fatalf("succeeded consumer should advance cursor: %v", bCursors)
	}
	stA, _ = stateRepo.Get(ctx, "a", "conversation", "c1")
	if stA.Cursor != "a-new" || stA.LastError != "" {
		t.Fatalf("retry success should clear error and advance: %+v", stA)
	}

	// T-RUN-03：会话不存在 / user 不匹配 → nil 且不跑 consumer
	calls := 0
	counting := &testPostProcessConsumer{name: "count", scope: ScopeConversation, run: func(ctx context.Context, run PostProcessRun) (string, error) {
		calls++
		return "", nil
	}}
	runnerSkip := NewPostProcessRunner(&PostProcessRunnerConfig{
		Runtime:  service.NewConversationRuntime(),
		ConvRepo: convRepo, StateRepo: stateRepo,
		Registry: NewPostProcessRegistry(counting), Purge: purge,
	})
	if err := runnerSkip.ProcessConversationIdle(ctx, "missing", "u1"); err != nil {
		t.Fatalf("missing conv should nil: %v", err)
	}
	if err := runnerSkip.ProcessConversationIdle(ctx, "c1", "other-user"); err != nil {
		t.Fatalf("user mismatch should nil: %v", err)
	}
	if calls != 0 {
		t.Fatalf("skip cases must not call consumers, got %d", calls)
	}
	// DB 查询错误向上抛
	dbClosed, convRepoClosed, stateRepoClosed, _ := setupRunnerDB(t)
	sqlDB, _ := dbClosed.DB()
	_ = sqlDB.Close()
	runnerErr := NewPostProcessRunner(&PostProcessRunnerConfig{
		Runtime:  service.NewConversationRuntime(),
		ConvRepo: convRepoClosed, StateRepo: stateRepoClosed,
		Registry: NewPostProcessRegistry(counting), Purge: purge,
	})
	if err := runnerErr.ProcessConversationIdle(ctx, "c1", "u1"); err == nil {
		t.Fatal("closed db should return error")
	}
}

func TestPostProcessRunner_EphemeralBranchAndRaceSeam(t *testing.T) {
	ctx := context.Background()

	// 无痕会话：只销毁，不跑 consumer、不写水位
	db, convRepo, stateRepo, _ := setupRunnerDB(t)
	if err := db.Create(&model.Conversation{ID: "c-eph", UserID: "u1", Extra: `{"ephemeral":true}`, IsEphemeral: true}).Error; err != nil {
		t.Fatal(err)
	}
	called := false
	never := &testPostProcessConsumer{name: "never", scope: ScopeConversation, run: func(ctx context.Context, run PostProcessRun) (string, error) {
		called = true
		return "x", nil
	}}
	purge := &fakePurger{ephemeral: true}
	runner := NewPostProcessRunner(&PostProcessRunnerConfig{
		Runtime:  service.NewConversationRuntime(),
		ConvRepo: convRepo, StateRepo: stateRepo,
		Registry: NewPostProcessRegistry(never), Purge: purge,
	})
	if err := runner.ProcessConversationIdle(ctx, "c-eph", "u1"); err != nil {
		t.Fatalf("ephemeral destroy: %v", err)
	}
	if purge.destroyCalls != 1 || called {
		t.Fatalf("ephemeral should only destroy: destroy=%d called=%v", purge.destroyCalls, called)
	}
	if st, _ := stateRepo.Get(ctx, "never", "conversation", "c-eph"); st != nil {
		t.Fatalf("ephemeral should not write state: %+v", st)
	}

	// BeginDestroy 报错传播触发重试
	purgeErr := &fakePurger{ephemeral: true, destroyErr: errors.New("destroy boom")}
	runnerErr := NewPostProcessRunner(&PostProcessRunnerConfig{
		Runtime:  service.NewConversationRuntime(),
		ConvRepo: convRepo, StateRepo: stateRepo,
		Registry: NewPostProcessRegistry(never), Purge: purgeErr,
	})
	if err := runnerErr.ProcessConversationIdle(ctx, "c-eph", "u1"); err == nil || !strings.Contains(err.Error(), "destroy boom") {
		t.Fatalf("destroy error should propagate: %v", err)
	}

	// T-RUN-05②：runner 已读到 IsEphemeral=true 后、BeginDestroy 前被 PATCH false → BeginDestroy no-op
	db2, convRepo2, stateRepo2, taskRepo2 := setupRunnerDB(t)
	if err := db2.Create(&model.Conversation{ID: "c-race", UserID: "u1", Extra: `{"ephemeral":true}`, IsEphemeral: true}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db2.Create(&model.Message{ID: "m-race", ConversationID: "c-race", UserID: "u1", Role: "user", Content: "x", Status: 1}).Error; err != nil {
		t.Fatal(err)
	}
	purger := service.NewEntityPurger(service.NewEmbeddingRepo(db2), service.NewEmbeddingChunkRepo(db2),
		service.NewVersionRepo(db2), NewVectorStore())
	destroyer := NewEphemeralDestroyer(convRepo2, service.NewUserMemoryRepo(db2), service.NewPersonFactRepo(db2), nopSummaryRecomputer{}, purger, NewVectorStore(), taskRepo2)
	racePurger := &flipOnIsEphemeralPurger{inner: destroyer, convRepo: convRepo2}
	raceCalled := false
	raceRunner := NewPostProcessRunner(&PostProcessRunnerConfig{
		Runtime:  service.NewConversationRuntime(),
		ConvRepo: convRepo2, StateRepo: stateRepo2,
		Registry: NewPostProcessRegistry(&testPostProcessConsumer{name: "never2", scope: ScopeConversation, run: func(ctx context.Context, run PostProcessRun) (string, error) {
			raceCalled = true
			return "", nil
		}}),
		Purge: racePurger,
	})
	if err := raceRunner.ProcessConversationIdle(ctx, "c-race", "u1"); err != nil {
		t.Fatalf("race runner should no-op: %v", err)
	}
	if raceCalled {
		t.Fatal("race: must not run consumers")
	}
	var conv model.Conversation
	db2.First(&conv, "id = ?", "c-race")
	if conv.IsDeleted {
		t.Fatal("race: flipped-normal conversation must not be hidden/deleted")
	}
	extra, _ := convRepo2.GetExtra(ctx, "c-race")
	if extra.Ephemeral {
		t.Fatal("race: conversation should be normal after PATCH false")
	}
	due, _ := taskRepo2.FindPendingByUserAndType(ctx, "u1", TaskTypeEphemeralPurge)
	if len(due) != 0 {
		t.Fatalf("race: must not enqueue ephemeral_purge, got %+v", due)
	}
	if st, _ := stateRepo2.Get(ctx, "never2", "conversation", "c-race"); st != nil {
		t.Fatalf("race: must not write state: %+v", st)
	}
}

type flipOnIsEphemeralPurger struct {
	inner    EphemeralPurger
	convRepo *service.ConversationRepo
	flipped  bool
}

func (p *flipOnIsEphemeralPurger) IsEphemeral(ctx context.Context, convID string) (bool, error) {
	ok, err := p.inner.IsEphemeral(ctx, convID)
	if err == nil && ok && !p.flipped {
		p.flipped = true
		if ferr := p.convRepo.UpdateEphemeral(ctx, convID, false); ferr != nil {
			return false, ferr
		}
	}
	return ok, err
}
func (p *flipOnIsEphemeralPurger) BeginDestroy(ctx context.Context, convID, userID string) error {
	return p.inner.BeginDestroy(ctx, convID, userID)
}
func (p *flipOnIsEphemeralPurger) SchedulePurge(ctx context.Context, userID, convID string) error {
	return p.inner.SchedulePurge(ctx, userID, convID)
}
func (p *flipOnIsEphemeralPurger) RunPurge(ctx context.Context, convID string) error {
	return p.inner.RunPurge(ctx, convID)
}

func timeNow() (t time.Time) { return time.Now() }

func TestPostProcessRunner_ErrorBranches(t *testing.T) {
	ctx := context.Background()
	// 构造器依赖缺失 panic
	for _, cfg := range []*PostProcessRunnerConfig{
		nil,
		{},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Fatal("NewPostProcessRunner should panic on missing dependency")
				}
			}()
			NewPostProcessRunner(cfg)
		}()
	}

	db, convRepo, stateRepo, _ := setupRunnerDB(t)
	if err := db.Create(&model.Conversation{ID: "c1", UserID: "u1"}).Error; err != nil {
		t.Fatal(err)
	}
	ok := &testPostProcessConsumer{name: "ok", scope: ScopeConversation, run: func(ctx context.Context, run PostProcessRun) (string, error) {
		return "cur", nil
	}}

	// IsEphemeral 错误上抛
	runner := NewPostProcessRunner(&PostProcessRunnerConfig{
		Runtime:  service.NewConversationRuntime(),
		ConvRepo: convRepo, StateRepo: stateRepo,
		Registry: NewPostProcessRegistry(ok), Purge: &fakePurger{checkErr: errors.New("eph check boom")},
	})
	if err := runner.ProcessConversationIdle(ctx, "c1", "u1"); err == nil || !strings.Contains(err.Error(), "eph check boom") {
		t.Fatalf("IsEphemeral error should propagate: %v", err)
	}

	// Get state 错误（postprocess_states 查询注入失败）
	runner = NewPostProcessRunner(&PostProcessRunnerConfig{
		Runtime:  service.NewConversationRuntime(),
		ConvRepo: convRepo, StateRepo: stateRepo,
		Registry: NewPostProcessRegistry(ok), Purge: &fakePurger{},
	})
	if err := db.Callback().Query().Before("gorm:query").Register("pp_fail_state_get", func(tx *gorm.DB) {
		if tx.Statement.Table == "postprocess_states" {
			tx.AddError(errors.New("state get boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := runner.ProcessConversationIdle(ctx, "c1", "u1"); err == nil || !strings.Contains(err.Error(), "state get boom") {
		t.Fatalf("state get error should propagate: %v", err)
	}
	db.Callback().Query().Remove("pp_fail_state_get")

	// 失败 consumer + SaveError 失败：两个错误都聚合
	failConsumer := &testPostProcessConsumer{name: "fail", scope: ScopeConversation, run: func(ctx context.Context, run PostProcessRun) (string, error) {
		return run.Cursor, errors.New("consumer boom")
	}}
	runnerFail := NewPostProcessRunner(&PostProcessRunnerConfig{
		Runtime:  service.NewConversationRuntime(),
		ConvRepo: convRepo, StateRepo: stateRepo,
		Registry: NewPostProcessRegistry(failConsumer), Purge: &fakePurger{},
	})
	if err := db.Callback().Create().Before("gorm:create").Register("pp_fail_state_save", func(tx *gorm.DB) {
		if tx.Statement.Table == "postprocess_states" {
			tx.AddError(errors.New("state save boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	err := runnerFail.ProcessConversationIdle(ctx, "c1", "u1")
	if err == nil || !strings.Contains(err.Error(), "consumer boom") || !strings.Contains(err.Error(), "state save boom") {
		t.Fatalf("aggregate error wrong: %v", err)
	}
	db.Callback().Create().Remove("pp_fail_state_save")
}
