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
	if status.ProfileRewriteRemaining != "" {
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
		convRepo: service.NewConversationRepo(db, service.NewConversationRuntime()),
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

func TestCronRunner_GetHookStatusOptionalHooks(t *testing.T) {
	env := setupConsolidator(t, &syncMockLLM{})
	cr := &CronRunner{
		profileRewriter:    env.c,
		profileRewriteNext: time.Now().Add(2 * time.Minute),
	}
	status := cr.GetHookStatus()
	if status.ProfileRewriteRemaining == "" {
		t.Fatalf("optional hook remaining times missing: %+v", status)
	}
}
