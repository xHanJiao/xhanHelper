package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func setupTestDelayedTaskRepo(t *testing.T) (*service.DelayedTaskRepo, func()) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.DelayedTask{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := service.NewDelayedTaskRepo(db)
	cleanup := func() {
		sqlDB, _ := db.DB()
		if sqlDB != nil {
			sqlDB.Close()
		}
	}
	return repo, cleanup
}

func newTestCronRunner(repo *service.DelayedTaskRepo) *CronRunner {
	return &CronRunner{
		delayedTaskRepo: repo,
		idleMinutes:     15,
	}
}

func TestConversationIdle_CreatesNewWhenNoPending(t *testing.T) {
	repo, cleanup := setupTestDelayedTaskRepo(t)
	defer cleanup()

	cr := newTestCronRunner(repo)
	cr.ScheduleConversationIdle("user-0001", "conv-0001")

	tasks, err := repo.FindPendingByUserAndType(context.Background(), "user-0001", model.DelayedTaskTypeConversationIdle)
	if err != nil {
		t.Fatalf("FindPendingByUserAndType: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("expected 1 pending conversation_idle task, got %d", len(tasks))
	}
	if tasks[0].TaskType != model.DelayedTaskTypeConversationIdle {
		t.Fatalf("task type = %q", tasks[0].TaskType)
	}
	meta, err := tasks[0].ParseMeta()
	if err != nil {
		t.Fatalf("ParseMeta: %v", err)
	}
	if meta.ConvID != "conv-0001" || meta.LastMsgID != "" {
		t.Errorf("unexpected meta: %+v", meta)
	}
	expected := time.Now().Add(15 * time.Minute)
	if diff := tasks[0].ProcessAt.Sub(expected); diff > time.Minute || diff < -time.Minute {
		t.Errorf("process_at should be ~15min in future, got %v (diff %v)", tasks[0].ProcessAt, diff)
	}
}

func TestConversationIdle_DebounceAndIsolation(t *testing.T) {
	repo, cleanup := setupTestDelayedTaskRepo(t)
	defer cleanup()

	cr := newTestCronRunner(repo)
	cr.ScheduleConversationIdle("user-0001", "conv-0001")
	tasks, _ := repo.FindPendingByUserAndType(context.Background(), "user-0001", model.DelayedTaskTypeConversationIdle)
	first := tasks[0]
	firstProcessAt := first.ProcessAt

	time.Sleep(20 * time.Millisecond)
	cr.ScheduleConversationIdle("user-0001", "conv-0001")
	tasks2, _ := repo.FindPendingByUserAndType(context.Background(), "user-0001", model.DelayedTaskTypeConversationIdle)
	if len(tasks2) != 1 {
		t.Fatalf("expected still 1 pending task (debounced), got %d", len(tasks2))
	}
	if !tasks2[0].ProcessAt.After(firstProcessAt) {
		t.Errorf("expected process_at pushed back, got %v vs %v", tasks2[0].ProcessAt, firstProcessAt)
	}
	meta, _ := tasks2[0].ParseMeta()
	if meta.ConvID != "conv-0001" || meta.LastMsgID != "" {
		t.Errorf("unexpected debounced meta: %+v", meta)
	}

	// 不同 conv 各自一条
	cr.ScheduleConversationIdle("user-0001", "conv-0002")
	all, _ := repo.FindPendingByUserAndType(context.Background(), "user-0001", model.DelayedTaskTypeConversationIdle)
	if len(all) != 2 {
		t.Fatalf("different conv should create separate task, got %d", len(all))
	}
}

func TestConversationIdle_BackgroundDisabledNoTask(t *testing.T) {
	repo, cleanup := setupTestDelayedTaskRepo(t)
	defer cleanup()

	cr := newTestCronRunner(repo)
	cr.backgroundTasksDisabled = true
	cr.ScheduleConversationIdle("user-0001", "conv-0001")
	tasks, _ := repo.FindPendingByUserAndType(context.Background(), "user-0001", model.DelayedTaskTypeConversationIdle)
	if len(tasks) != 0 {
		t.Fatalf("disabled background tasks must not enqueue, got %d", len(tasks))
	}
}

type fakeIdleProcessor struct {
	calls  int
	fail   bool
	onCall func(convID, userID string)
}

func (f *fakeIdleProcessor) ProcessConversationIdle(_ context.Context, convID, userID string) error {
	f.calls++
	if f.onCall != nil {
		f.onCall(convID, userID)
	}
	if f.fail {
		return errors.New("idle process failed")
	}
	return nil
}

func insertIdleTask(t *testing.T, repo *service.DelayedTaskRepo, id, userID, convID, meta string, retry int, processAt time.Time) {
	t.Helper()
	job := &model.DelayedTask{ID: id, UserID: userID, TaskType: model.DelayedTaskTypeConversationIdle,
		Status: "pending", RetryCount: retry, ProcessAt: processAt, TaskMeta: meta}
	if err := repo.Create(context.Background(), job); err != nil {
		t.Fatalf("create idle task: %v", err)
	}
}

func TestConversationIdle_ProcessDedupAndBadMeta(t *testing.T) {
	repo, cleanup := setupTestDelayedTaskRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now().Add(-time.Minute)
	proc := &fakeIdleProcessor{}
	cr := &CronRunner{delayedTaskRepo: repo, idleProcessor: proc}

	insertIdleTask(t, repo, "task-0001", "user-0001", "conv-0001", `{"conv_id":"conv-0001"}`, 0, now)
	insertIdleTask(t, repo, "task-0002", "user-0001", "conv-0002", `{"conv_id":"conv-0002"}`, 0, now)
	insertIdleTask(t, repo, "task-0003", "user-0001", "conv-0003", `not-json`, 0, now)

	cr.processConversationIdleTasks(ctx)
	if proc.calls != 2 {
		t.Fatalf("bad meta/duplicate must not process extra, calls=%d", proc.calls)
	}
	due, _ := repo.ListDue(ctx, model.DelayedTaskTypeConversationIdle, 20)
	if len(due) != 0 {
		t.Fatalf("all tasks should be done, still due: %+v", due)
	}

	// 同批同 user+conv 去重：只处理一条，其余标 done
	proc.calls = 0
	insertIdleTask(t, repo, "task-0010", "user-0001", "conv-0009", `{"conv_id":"conv-0009"}`, 0, now)
	insertIdleTask(t, repo, "task-0011", "user-0001", "conv-0009", `{"conv_id":"conv-0009"}`, 0, now)
	cr.processConversationIdleTasks(ctx)
	if proc.calls != 1 {
		t.Fatalf("duplicate user|conv should process once, calls=%d", proc.calls)
	}
	due2, _ := repo.ListDue(ctx, model.DelayedTaskTypeConversationIdle, 20)
	if len(due2) != 0 {
		t.Fatalf("duplicate tasks should be marked done, due=%d", len(due2))
	}
}

func TestConversationIdle_DebouncedWhileProcessingStaysPending(t *testing.T) {
	repo, cleanup := setupTestDelayedTaskRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now().Add(-time.Minute)
	insertIdleTask(t, repo, "task-0100", "user-0001", "conv-0001", `{"conv_id":"conv-0001"}`, 0, now)
	future := time.Now().Add(20 * time.Minute)
	proc := &fakeIdleProcessor{onCall: func(convID, userID string) {
		// 模拟处理期间新消息触发 debounce：process_at 后移
		if err := repo.UpdateProcessAtAndMeta(ctx, "task-0100", future, `{"conv_id":"conv-0001"}`); err != nil {
			t.Fatalf("debounce update: %v", err)
		}
	}}
	cr := &CronRunner{delayedTaskRepo: repo, idleProcessor: proc}
	cr.processConversationIdleTasks(ctx)
	if proc.calls != 1 {
		t.Fatalf("expected 1 call, got %d", proc.calls)
	}
	task, _ := repo.FindByID(ctx, "task-0100")
	if task == nil || task.Status != "pending" {
		t.Fatalf("debounced task must stay pending, got %+v", task)
	}
}

func TestConversationIdle_FailureRetriesAndEphemeralFallback(t *testing.T) {
	repo, cleanup := setupTestDelayedTaskRepo(t)
	defer cleanup()
	ctx := context.Background()
	now := time.Now().Add(-time.Minute)

	proc := &fakeIdleProcessor{fail: true}
	fp := &fakePurger{ephemeral: true}
	cr := &CronRunner{delayedTaskRepo: repo, idleProcessor: proc, ephemeralPurger: fp}

	insertIdleTask(t, repo, "task-0200", "user-0001", "conv-0001", `{"conv_id":"conv-0001"}`, 0, now)
	cr.processConversationIdleTasks(ctx)
	task, _ := repo.FindByID(ctx, "task-0200")
	if task == nil || task.Status != "pending" || task.RetryCount != 1 {
		t.Fatalf("first failure should schedule retry: %+v", task)
	}

	insertIdleTask(t, repo, "task-0201", "user-0001", "conv-0002", `{"conv_id":"conv-0002"}`, 3, now)
	cr.processConversationIdleTasks(ctx)
	task2, _ := repo.FindByID(ctx, "task-0201")
	if task2 == nil || task2.Status != "failed" {
		t.Fatalf("retry-exhausted task should be failed: %+v", task2)
	}
	if fp.scheduleCalls != 1 {
		t.Fatalf("still-ephemeral failed task should schedule purge, got %d", fp.scheduleCalls)
	}

	// 已切回普通会话的不入队
	fp2 := &fakePurger{ephemeral: false}
	cr.ephemeralPurger = fp2
	insertIdleTask(t, repo, "task-0202", "user-0001", "conv-0003", `{"conv_id":"conv-0003"}`, 3, now)
	cr.processConversationIdleTasks(ctx)
	if fp2.scheduleCalls != 0 {
		t.Fatalf("non-ephemeral failed task must not schedule purge, got %d", fp2.scheduleCalls)
	}
}

// ---- ephemeral_purge 任务处理 ----

type fakePurger struct {
	ephemeral     bool
	purgeCalls    int
	scheduleCalls int
	destroyCalls  int
	fail          bool
	destroyErr    error
	checkErr      error
	scheduleErr   error
}

func (f *fakePurger) IsEphemeral(_ context.Context, _ string) (bool, error) {
	if f.checkErr != nil {
		return false, f.checkErr
	}
	return f.ephemeral, nil
}
func (f *fakePurger) BeginDestroy(_ context.Context, _, _ string) error {
	f.destroyCalls++
	return f.destroyErr
}
func (f *fakePurger) SchedulePurge(_ context.Context, _, _ string) error {
	f.scheduleCalls++
	return f.scheduleErr
}
func (f *fakePurger) RunPurge(_ context.Context, _ string) error {
	if f.fail {
		return errors.New("purge failed")
	}
	f.purgeCalls++
	return nil
}

func insertPurgeTask(t *testing.T, repo *service.DelayedTaskRepo, id, userID, convID string) {
	t.Helper()
	job := &model.DelayedTask{
		ID: id, UserID: userID, TaskType: TaskTypeEphemeralPurge,
		Status: "pending", ProcessAt: time.Now().Add(-time.Minute),
	}
	if err := job.SetMeta(model.DelayedTaskMeta{ConvID: convID}); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	if err := repo.Create(context.Background(), job); err != nil {
		t.Fatalf("create purge task: %v", err)
	}
}

func TestProcessPurgeTasks_SuccessMarksDone(t *testing.T) {
	repo, cleanup := setupTestDelayedTaskRepo(t)
	defer cleanup()
	insertPurgeTask(t, repo, "task-purge-0001", "user-0001", "conv-0001")

	fp := &fakePurger{}
	cr := &CronRunner{delayedTaskRepo: repo, ephemeralPurger: fp}
	cr.processPurgeTasks(context.Background())

	if fp.purgeCalls != 1 {
		t.Fatalf("expected 1 purge call, got %d", fp.purgeCalls)
	}
	due, _ := repo.ListDue(context.Background(), TaskTypeEphemeralPurge, 20)
	if len(due) != 0 {
		t.Errorf("task should be marked done, still %d due", len(due))
	}
}

func TestProcessPurgeTasks_FailureSchedulesRetry(t *testing.T) {
	repo, cleanup := setupTestDelayedTaskRepo(t)
	defer cleanup()
	insertPurgeTask(t, repo, "task-purge-0002", "user-0001", "conv-0002")

	fp := &fakePurger{fail: true}
	cr := &CronRunner{delayedTaskRepo: repo, ephemeralPurger: fp}
	cr.processPurgeTasks(context.Background())

	tasks, _ := repo.FindPendingByUserAndType(context.Background(), "user-0001", TaskTypeEphemeralPurge)
	if len(tasks) != 1 {
		t.Fatalf("task should remain pending for retry, got %d", len(tasks))
	}
	if tasks[0].RetryCount != 1 {
		t.Errorf("expected retry_count=1, got %d", tasks[0].RetryCount)
	}
}

func TestCronRunnerConfig_IdleMinutesAndDisabledGuard(t *testing.T) {
	repo, cleanup := setupTestDelayedTaskRepo(t)
	defer cleanup()
	before := time.Now()
	cr := NewCronRunner(&CronRunnerConfig{DelayedTaskRepo: repo, IdlePostprocessMinutes: 1})
	cr.ScheduleConversationIdle("user-0001", "conv-0001")
	tasks, _ := repo.FindPendingByUserAndType(context.Background(), "user-0001", model.DelayedTaskTypeConversationIdle)
	if len(tasks) != 1 {
		t.Fatalf("expected 1 task, got %d", len(tasks))
	}
	want := before.Add(time.Minute)
	if diff := tasks[0].ProcessAt.Sub(want); diff > 30*time.Second || diff < -30*time.Second {
		t.Fatalf("process_at should be ~now+1m (not default 30m), got %v (want ~%v)", tasks[0].ProcessAt, want)
	}

	repo2, cleanup2 := setupTestDelayedTaskRepo(t)
	defer cleanup2()
	cr2 := NewCronRunner(&CronRunnerConfig{DelayedTaskRepo: repo2, BackgroundTasksDisabled: true})
	cr2.ScheduleConversationIdle("user-0001", "conv-0001")
	tasks2, _ := repo2.FindPendingByUserAndType(context.Background(), "user-0001", model.DelayedTaskTypeConversationIdle)
	if len(tasks2) != 0 {
		t.Fatalf("BackgroundTasksDisabled must not enqueue, got %d", len(tasks2))
	}
}

func setupCronErrorDB(t *testing.T) (*service.DelayedTaskRepo, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.DelayedTask{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return service.NewDelayedTaskRepo(db), db
}

func failDelayedTaskUpdates(db *gorm.DB, name string) {
	db.Callback().Update().Before("gorm:update").Register(name, func(tx *gorm.DB) {
		if tx.Statement.Table == "delayed_tasks" {
			tx.AddError(errors.New("forced update failure"))
		}
	})
}

func TestConversationIdle_ScheduleErrorBranches(t *testing.T) {
	repo, db := setupCronErrorDB(t)
	ctx := context.Background()
	cr := &CronRunner{delayedTaskRepo: repo, idleMinutes: 15}

	// create 错误分支（FindPending 正常空，Create 失败）
	if err := db.Callback().Create().Before("gorm:create").Register("cron_err_create", func(tx *gorm.DB) {
		if tx.Statement.Table == "delayed_tasks" {
			tx.AddError(errors.New("create boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	cr.ScheduleConversationIdle("u1", "c1")
	var cnt int64
	db.Model(&model.DelayedTask{}).Count(&cnt)
	if cnt != 0 {
		t.Fatalf("create error should leave 0 tasks, got %d", cnt)
	}
	db.Callback().Create().Remove("cron_err_create")

	// FindPending 查询错误 → 回退走 insert（仍能建任务）
	if err := db.Callback().Query().Before("gorm:query").Register("cron_err_query", func(tx *gorm.DB) {
		if tx.Statement.Table == "delayed_tasks" {
			tx.AddError(errors.New("query boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	cr.ScheduleConversationIdle("u1", "c2")
	db.Callback().Query().Remove("cron_err_query")
	db.Model(&model.DelayedTask{}).Count(&cnt)
	if cnt != 1 {
		t.Fatalf("query error should fallback to create, got %d", cnt)
	}
	db.Where("1 = 1").Delete(&model.DelayedTask{})

	// debounce 更新错误分支（FindPending 找到，Update 失败）
	insertIdleTask(t, repo, "task-deb-1", "u1", "c3", `{"conv_id":"c3"}`, 0, time.Now().Add(-time.Minute))
	before, _ := repo.FindByID(ctx, "task-deb-1")
	if err := db.Callback().Update().Before("gorm:update").Register("cron_err_update", func(tx *gorm.DB) {
		if tx.Statement.Table == "delayed_tasks" {
			tx.AddError(errors.New("update boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	cr.ScheduleConversationIdle("u1", "c3")
	after, _ := repo.FindByID(ctx, "task-deb-1")
	if !after.ProcessAt.Equal(before.ProcessAt) {
		t.Fatalf("debounce update error should keep process_at: %v vs %v", after.ProcessAt, before.ProcessAt)
	}
	db.Callback().Update().Remove("cron_err_update")
}

func TestConversationIdle_ProcessErrorBranches(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Add(-time.Minute)

	// ListDue 查询错误分支
	repo, db := setupCronErrorDB(t)
	proc := &fakeIdleProcessor{}
	cr := &CronRunner{delayedTaskRepo: repo, idleProcessor: proc}
	if err := db.Callback().Query().Before("gorm:query").Register("cron_err_listdue", func(tx *gorm.DB) {
		if tx.Statement.Table == "delayed_tasks" {
			tx.AddError(errors.New("listdue boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	cr.processConversationIdleTasks(ctx)
	db.Callback().Query().Remove("cron_err_listdue")
	if proc.calls != 0 {
		t.Fatalf("listdue error should not process, calls=%d", proc.calls)
	}

	// 坏 meta MarkDone 失败 + 重复任务 MarkDone 失败
	insertIdleTask(t, repo, "task-badmeta", "u1", "", "not-json", 0, now)
	insertIdleTask(t, repo, "task-dup1", "u1", "c-dup", `{"conv_id":"c-dup"}`, 0, now)
	insertIdleTask(t, repo, "task-dup2", "u1", "c-dup", `{"conv_id":"c-dup"}`, 0, now)
	if err := db.Callback().Update().Before("gorm:update").Register("cron_err_markdone", func(tx *gorm.DB) {
		if tx.Statement.Table == "delayed_tasks" {
			tx.AddError(errors.New("markdone boom"))
		}
	}); err != nil {
		t.Fatal(err)
	}
	cr.processConversationIdleTasks(ctx)
	db.Callback().Update().Remove("cron_err_markdone")
	if proc.calls != 1 {
		t.Fatalf("duplicate should process once, calls=%d", proc.calls)
	}
	// 清理
	db.Where("1 = 1").Delete(&model.DelayedTask{})

	// ScheduleRetry 失败分支
	failProc := &fakeIdleProcessor{fail: true}
	crFail := &CronRunner{delayedTaskRepo: repo, idleProcessor: failProc}
	insertIdleTask(t, repo, "task-retry-err", "u1", "c-r", `{"conv_id":"c-r"}`, 0, now)
	failDelayedTaskUpdates(db, "cron_err_retry")
	crFail.processConversationIdleTasks(ctx)
	db.Callback().Update().Remove("cron_err_retry")
	if task, _ := repo.FindByID(ctx, "task-retry-err"); task == nil || task.Status != "pending" || task.RetryCount != 0 {
		t.Fatalf("ScheduleRetry error should leave task unchanged: %+v", task)
	}
	db.Where("1 = 1").Delete(&model.DelayedTask{})

	// MarkFailed 失败分支
	insertIdleTask(t, repo, "task-fail-err", "u1", "c-f", `{"conv_id":"c-f"}`, 3, now)
	failDelayedTaskUpdates(db, "cron_err_fail")
	crFail.processConversationIdleTasks(ctx)
	db.Callback().Update().Remove("cron_err_fail")
	if task, _ := repo.FindByID(ctx, "task-fail-err"); task == nil || task.Status != "pending" {
		t.Fatalf("MarkFailed error should leave pending: %+v", task)
	}
	db.Where("1 = 1").Delete(&model.DelayedTask{})

	// MarkFailed 后 IsEphemeral 检查失败（不入队）
	fpCheckErr := &fakePurger{ephemeral: true, checkErr: errors.New("eph check boom")}
	crFail.ephemeralPurger = fpCheckErr
	insertIdleTask(t, repo, "task-eph-checkerr", "u1", "c-ec", `{"conv_id":"c-ec"}`, 3, now)
	crFail.processConversationIdleTasks(ctx)
	if fpCheckErr.scheduleCalls != 0 {
		t.Fatalf("IsEphemeral error should not schedule purge, got %d", fpCheckErr.scheduleCalls)
	}
	if task, _ := repo.FindByID(ctx, "task-eph-checkerr"); task == nil || task.Status != "failed" {
		t.Fatalf("task should be failed: %+v", task)
	}
	db.Where("1 = 1").Delete(&model.DelayedTask{})

	// MarkFailed 后 SchedulePurge 失败
	fpSchedErr := &fakePurger{ephemeral: true, scheduleErr: errors.New("schedule purge boom")}
	crFail.ephemeralPurger = fpSchedErr
	insertIdleTask(t, repo, "task-eph-schederr", "u1", "c-es", `{"conv_id":"c-es"}`, 3, now)
	crFail.processConversationIdleTasks(ctx)
	if fpSchedErr.scheduleCalls != 1 {
		t.Fatalf("schedule purge should be attempted once, got %d", fpSchedErr.scheduleCalls)
	}
	db.Where("1 = 1").Delete(&model.DelayedTask{})

	// MarkDoneIfUnchanged 失败分支
	okProc := &fakeIdleProcessor{}
	crOk := &CronRunner{delayedTaskRepo: repo, idleProcessor: okProc}
	insertIdleTask(t, repo, "task-markdone-err", "u1", "c-m", `{"conv_id":"c-m"}`, 0, now)
	failDelayedTaskUpdates(db, "cron_err_markdone_iu")
	crOk.processConversationIdleTasks(ctx)
	db.Callback().Update().Remove("cron_err_markdone_iu")
	if task, _ := repo.FindByID(ctx, "task-markdone-err"); task == nil || task.Status != "pending" {
		t.Fatalf("MarkDoneIfUnchanged error should leave pending: %+v", task)
	}
}

func TestConversationIdle_ProcessNilDepsNoPanic(t *testing.T) {
	ctx := context.Background()
	(&CronRunner{}).processConversationIdleTasks(ctx)
	repo, cleanup := setupTestDelayedTaskRepo(t)
	defer cleanup()
	(&CronRunner{delayedTaskRepo: repo}).processConversationIdleTasks(ctx)
}

func TestConversationIdle_FailureDoesNotOverwriteDebounce(t *testing.T) {
	ctx := context.Background()
	now := time.Now().Add(-time.Minute)

	// 重试路径：处理期间被 debounce → ScheduleRetryIfUnchanged 不覆盖新 process_at
	repo, cleanup := setupTestDelayedTaskRepo(t)
	defer cleanup()
	insertIdleTask(t, repo, "task-deb-retry", "u1", "c-deb", `{"conv_id":"c-deb"}`, 0, now)
	debouncedAt := time.Now().Add(30 * time.Minute)
	proc := &fakeIdleProcessor{fail: true, onCall: func(_, _ string) {
		if err := repo.UpdateProcessAtAndMeta(ctx, "task-deb-retry", debouncedAt, `{"conv_id":"c-deb"}`); err != nil {
			t.Errorf("simulate debounce: %v", err)
		}
	}}
	cr := &CronRunner{delayedTaskRepo: repo, idleProcessor: proc}
	cr.processConversationIdleTasks(ctx)
	got, _ := repo.FindByID(ctx, "task-deb-retry")
	if got == nil || got.Status != "pending" || got.RetryCount != 0 || !got.ProcessAt.Equal(debouncedAt) {
		t.Fatalf("debounced task must keep new process_at and retry_count: %+v", got)
	}

	// 耗尽路径：处理期间被 debounce → 不 MarkFailed、不提前入队无痕销毁
	repo2, cleanup2 := setupTestDelayedTaskRepo(t)
	defer cleanup2()
	insertIdleTask(t, repo2, "task-deb-failed", "u1", "c-deb2", `{"conv_id":"c-deb2"}`, 3, now)
	fp := &fakePurger{ephemeral: true}
	proc2 := &fakeIdleProcessor{fail: true, onCall: func(_, _ string) {
		if err := repo2.UpdateProcessAtAndMeta(ctx, "task-deb-failed", debouncedAt, `{"conv_id":"c-deb2"}`); err != nil {
			t.Errorf("simulate debounce: %v", err)
		}
	}}
	cr2 := &CronRunner{delayedTaskRepo: repo2, idleProcessor: proc2, ephemeralPurger: fp}
	cr2.processConversationIdleTasks(ctx)
	got2, _ := repo2.FindByID(ctx, "task-deb-failed")
	if got2 == nil || got2.Status != "pending" || !got2.ProcessAt.Equal(debouncedAt) {
		t.Fatalf("debounced exhausted task must stay pending at debounced time: %+v", got2)
	}
	if fp.scheduleCalls != 0 {
		t.Fatalf("debounced task must not schedule purge early, calls=%d", fp.scheduleCalls)
	}
}
