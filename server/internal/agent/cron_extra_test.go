package agent

import (
	"context"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestNewCronRunner_Defaults(t *testing.T) {
	cr := NewCronRunner(&CronRunnerConfig{})
	if cr.archiveInterval != 24*time.Hour || cr.imageCleanupEvery != 12*time.Hour || cr.evictInterval != 24*time.Hour {
		t.Fatalf("defaults not applied: %+v", cr)
	}
	if got := intervalLabel(0); got != "disabled" {
		t.Errorf("intervalLabel(0) = %q", got)
	}
	if got := intervalLabel(90 * time.Second); got != "1m30s" {
		t.Errorf("intervalLabel = %q", got)
	}
	if got := remainingLabel(time.Time{}, time.Now()); got != "disabled" {
		t.Errorf("remainingLabel(zero) = %q", got)
	}
	if got := remainingLabel(time.Now().Add(time.Minute), time.Now()); got == "disabled" || got == "" {
		t.Errorf("remainingLabel should render a duration, got %q", got)
	}
	if shortID("abc") != "abc" || shortID("abcdefghijk") != "abcdefgh" {
		t.Error("shortID must not slice short strings")
	}
}

func TestCronRunner_GetHookStatus(t *testing.T) {
	cr := &CronRunner{}
	status := cr.GetHookStatus()
	if status.ArchiveRemaining != "disabled" || status.ImageCleanupRemaining != "disabled" ||
		status.VectorEvictRemaining != "disabled" || status.DocCleanupRemaining != "disabled" {
		t.Fatalf("zero times should be disabled: %+v", status)
	}
	if status.ActivityRemaining != "" || status.ProfileRewriteRemaining != "" {
		t.Fatalf("nil optional hooks should leave fields empty: %+v", status)
	}
}

func TestCronRunner_CleanupDeletedDocuments(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Document{}, &model.DocumentAnnotation{}, &model.DocumentAnnotationReply{},
		&model.DocumentShare{}, &model.ImageRef{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	doc := &model.Document{ID: "doc-1", UserID: "u1", Title: "旧文档", Content: "x", Status: model.DocumentStatusDeleted}
	if err := db.Create(doc).Error; err != nil {
		t.Fatalf("seed doc: %v", err)
	}
	old := time.Now().AddDate(0, 0, -(documentTrashRetentionDays + 1))
	if err := db.Model(&model.Document{}).Where("id = ?", "doc-1").UpdateColumn("updated_at", old).Error; err != nil {
		t.Fatalf("age doc: %v", err)
	}

	cr := &CronRunner{docRepo: service.NewDocumentRepo(db)}
	cr.cleanupDeletedDocuments(context.Background())
	var count int64
	if err := db.Model(&model.Document{}).Count(&count).Error; err != nil {
		t.Fatalf("count: %v", err)
	}
	if count != 0 {
		t.Fatalf("expired deleted document should be purged, count=%d", count)
	}

	// 未配置 repo 时 no-op。
	(&CronRunner{}).cleanupDeletedDocuments(context.Background())

	// repo 报错只降级。
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	cr.cleanupDeletedDocuments(context.Background())
}

func TestCronRunner_RunProfileRewrite(t *testing.T) {
	env := setupConsolidator(t, &syncMockLLM{})
	cr := &CronRunner{profileRewriter: env.c}
	cr.profileRewriteRunning = true
	cr.runProfileRewrite(context.Background())
	if cr.profileRewriteRunning {
		t.Fatal("runProfileRewrite must clear the running flag")
	}
}

func TestCronRunner_StartStopsOnCanceledContext(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	cr := &CronRunner{
		archiveAfterDays: 1, archiveInterval: time.Hour,
		convRepo: service.NewConversationRepo(db),
	}
	done := make(chan struct{})
	go func() {
		cr.Start(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Start did not return after context cancellation")
	}
}

func TestCronRunner_ProcessSessionEndTasks(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Message{}, &model.DelayedTask{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	msgRepo := service.NewMessageRepo(db)
	taskRepo := service.NewDelayedTaskRepo(db)
	ctx := context.Background()

	msgs := []model.Message{
		{ID: "msg00001", ConversationID: "conv0001", UserID: "user0001", Role: "user", Content: "问题", Status: model.MsgStatusNormal},
		{ID: "msg00002", ConversationID: "conv0001", UserID: "user0001", Role: "assistant", Content: "回答", Status: model.MsgStatusNormal},
	}
	for i := range msgs {
		SetSessionStart(&msgs[i], "msg00001")
		if err := msgRepo.Create(ctx, &msgs[i]); err != nil {
			t.Fatalf("seed message: %v", err)
		}
	}
	worker := &mockPostChatWorker{name: "test"}
	group := NewPostChatWorkerGroup([]PostChatWorker{worker}, msgRepo, &fakeEphemeralPurge{ephemeral: false})
	cr := &CronRunner{delayedTaskRepo: taskRepo, sessionEndGroup: group}

	newTask := func(id, taskType, meta string, retry int) {
		t.Helper()
		task := &model.DelayedTask{ID: id, UserID: "user0001", TaskType: taskType,
			Status: "pending", ProcessAt: time.Now().Add(-time.Minute), RetryCount: retry, TaskMeta: meta}
		if err := taskRepo.Create(ctx, task); err != nil {
			t.Fatalf("create task: %v", err)
		}
	}
	newTask("task0001", "session_end", `{"conv_id":"conv0001","last_msg_id":"msg00002"}`, 0)
	newTask("task0002", "session_end", `{"conv_id":"conv0001","last_msg_id":"msg00002"}`, 0) // duplicate
	newTask("task0003", "session_end", `not-json`, 0)                                        // bad meta

	cr.processSessionEndTasks(ctx)
	if worker.calls != 1 {
		t.Fatalf("duplicate/bad tasks must not process, calls=%d", worker.calls)
	}
	due, err := taskRepo.ListDue(ctx, "session_end", 20)
	if err != nil {
		t.Fatalf("list due: %v", err)
	}
	if len(due) != 0 {
		t.Fatalf("all tasks should be done, still due: %+v", due)
	}

	// 处理阶段失败 → 2 分钟后重试（pending），达到 3 次则 failed。
	// worker 内部失败不返回 error；这里用坏掉的 msgRepo 让 Process 在取消息时失败。
	badDB, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open bad db: %v", err)
	}
	if err := badDB.AutoMigrate(&model.Message{}); err != nil {
		t.Fatalf("migrate bad db: %v", err)
	}
	badSQL, err := badDB.DB()
	if err != nil {
		t.Fatalf("underlying bad db: %v", err)
	}
	if err := badSQL.Close(); err != nil {
		t.Fatalf("close bad db: %v", err)
	}
	badGroup := NewPostChatWorkerGroup(nil, service.NewMessageRepo(badDB), &fakeEphemeralPurge{ephemeral: false})
	cr.sessionEndGroup = badGroup
	newTask("task0004", "session_end", `{"conv_id":"conv0001","last_msg_id":"msg00002"}`, 0)
	cr.processSessionEndTasks(ctx)
	if t4, _ := taskRepo.FindByID(ctx, "task0004"); t4 == nil || t4.Status != "pending" || t4.RetryCount != 1 {
		t.Fatalf("failed task should be rescheduled: %+v", t4)
	}
	newTask("task0005", "session_end", `{"conv_id":"conv0001","last_msg_id":"msg00002"}`, 3)
	cr.processSessionEndTasks(ctx)
	if t5, _ := taskRepo.FindByID(ctx, "task0005"); t5 == nil || t5.Status != "failed" {
		t.Fatalf("task over retry limit should be failed: %+v", t5)
	}
}

func TestCronRunner_GetHookStatusWithTasks(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.DelayedTask{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := service.NewDelayedTaskRepo(db)
	task := &model.DelayedTask{ID: "task0001", UserID: "u1", TaskType: "session_end",
		Status: "pending", ProcessAt: time.Now().Add(time.Hour)}
	if err := task.SetMeta(model.DelayedTaskMeta{ConvID: "c1"}); err != nil {
		t.Fatalf("meta: %v", err)
	}
	if err := repo.Create(context.Background(), task); err != nil {
		t.Fatalf("create task: %v", err)
	}
	cr := &CronRunner{delayedTaskRepo: repo}
	status := cr.GetHookStatus()
	if status.PendingDelayedTasks != 1 || status.NextDelayedTaskAt == "" {
		t.Fatalf("unexpected hook status: %+v", status)
	}
	// StatsByType 在 SQLite 下受 docs/bugs/083 影响（聚合时间列扫描失败），
	// 这里只要求调用不 panic，TaskQueues 允许为空。
}

type fakeActivityRecomputer struct{}

func (fakeActivityRecomputer) Recompute() error                         { return nil }
func (fakeActivityRecomputer) RecomputeDue(time.Duration) (bool, error) { return false, nil }
func (fakeActivityRecomputer) CleanupExpired(int) (int64, error)        { return 0, nil }

func TestCronRunner_GetHookStatusOptionalHooks(t *testing.T) {
	env := setupConsolidator(t, &syncMockLLM{})
	cr := &CronRunner{
		activity:           fakeActivityRecomputer{},
		profileRewriter:    env.c,
		activityNext:       time.Now().Add(time.Minute),
		profileRewriteNext: time.Now().Add(2 * time.Minute),
	}
	status := cr.GetHookStatus()
	if status.ActivityRemaining == "" || status.ProfileRewriteRemaining == "" {
		t.Fatalf("optional hook remaining times missing: %+v", status)
	}
}
