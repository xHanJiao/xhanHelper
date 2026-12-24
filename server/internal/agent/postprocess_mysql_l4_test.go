package agent

import (
	"context"
	"testing"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/testutil"
)

// TestL4MySQL_MigratePostProcessingV1Idempotent 在 dev MySQL 上验证启动迁移 Phase A/B/C 与二次启动幂等。
// 仅当 XHAN_MYSQL_TEST_DSN 指向 dev 测试库、postprocess_states 为空时运行；结束后恢复旧任务行并清空该表。
func TestL4MySQL_MigratePostProcessingV1Idempotent(t *testing.T) {
	db := testutil.OpenL4MySQL(t)
	ctx := context.Background()
	if err := db.AutoMigrate(&model.PostProcessState{}); err != nil {
		t.Fatalf("automigrate postprocess_states: %v", err)
	}
	var existing int64
	if err := db.Model(&model.PostProcessState{}).Count(&existing).Error; err != nil {
		t.Fatalf("count postprocess_states: %v", err)
	}
	if existing > 0 {
		t.Skipf("postprocess_states 非空（%d 行），跳过共享 dev 库上的整库启动迁移验证", existing)
	}

	// 快照旧 pending/failed session_end 任务，结束后原样恢复，避免污染 dev 数据。
	var legacy []model.DelayedTask
	if err := db.Where("task_type = ? AND status IN ?", model.DelayedTaskTypeSessionEndLegacy, []string{"pending", "failed"}).
		Order("id ASC").Find(&legacy).Error; err != nil {
		t.Fatalf("snapshot legacy tasks: %v", err)
	}
	restored := false
	restore := func() {
		if restored {
			return
		}
		restored = true
		for _, task := range legacy {
			if err := db.Model(&model.DelayedTask{}).Where("id = ?", task.ID).Updates(map[string]any{
				"task_type":   task.TaskType,
				"task_meta":   task.TaskMeta,
				"status":      task.Status,
				"retry_count": task.RetryCount,
				"process_at":  task.ProcessAt,
			}).Error; err != nil {
				t.Errorf("restore legacy task %s: %v", task.ID, err)
			}
		}
		if err := db.Exec("DELETE FROM postprocess_states").Error; err != nil {
			t.Errorf("cleanup postprocess_states: %v", err)
		}
	}
	t.Cleanup(restore)

	convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
	userRepo := service.NewUserRepo(db, 0, 0)
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	memRepo := service.NewUserMemoryRepo(db)
	taskRepo := service.NewDelayedTaskRepo(db)
	stateRepo := service.NewPostProcessStateRepo(db)
	reg := NewPostProcessRegistry()
	reg.Register(&UserProfileWorker{msgRepo: msgRepo})
	reg.Register(&EventWorker{memRepo: memRepo})
	cfg := &PostProcessMigrationConfig{
		ConvRepo:        convRepo,
		UserRepo:        userRepo,
		MsgRepo:         msgRepo,
		MemRepo:         memRepo,
		DelayedTaskRepo: taskRepo,
		StateRepo:       stateRepo,
		Registry:        reg,
	}
	if err := MigratePostProcessingV1(ctx, cfg); err != nil {
		t.Fatalf("first migration run: %v", err)
	}
	marker, err := stateRepo.Get(ctx, postProcessMigrationConsumer, postProcessMigrationScopeType, postProcessMigrationScopeID)
	if err != nil || marker == nil {
		t.Fatalf("migration marker missing: %+v err=%v", marker, err)
	}
	var firstTotal int64
	if err := db.Model(&model.PostProcessState{}).Count(&firstTotal).Error; err != nil {
		t.Fatalf("count states after first run: %v", err)
	}
	var profileCount, eventCount int64
	if err := db.Model(&model.PostProcessState{}).Where("consumer = ?", profileConsumerName).Count(&profileCount).Error; err != nil {
		t.Fatalf("count profile states: %v", err)
	}
	if err := db.Model(&model.PostProcessState{}).Where("consumer = ?", eventConsumerName).Count(&eventCount).Error; err != nil {
		t.Fatalf("count event states: %v", err)
	}
	if profileCount == 0 || eventCount == 0 {
		t.Fatalf("phase B should initialize scopes: profile=%d event=%d", profileCount, eventCount)
	}
	// event_assemble 是用户域：每个用户一行；profile_extract 是会话域：至少覆盖非无痕顶层会话（本次测试库有数据）。
	var userCount int64
	if err := db.Model(&model.User{}).Count(&userCount).Error; err != nil {
		t.Fatalf("count users: %v", err)
	}
	if eventCount != userCount {
		t.Fatalf("event_assemble user states=%d, want %d", eventCount, userCount)
	}

	// 二次启动幂等：marker 命中直接返回，不新增/改动水位行。
	if err := MigratePostProcessingV1(ctx, cfg); err != nil {
		t.Fatalf("second migration run: %v", err)
	}
	var secondTotal int64
	if err := db.Model(&model.PostProcessState{}).Count(&secondTotal).Error; err != nil {
		t.Fatalf("count states after second run: %v", err)
	}
	if secondTotal != firstTotal {
		t.Fatalf("second run should be idempotent: first=%d second=%d", firstTotal, secondTotal)
	}

	// 恢复并校验旧任务与空表。
	restore()
	if err := db.Model(&model.PostProcessState{}).Count(&existing).Error; err != nil || existing != 0 {
		t.Fatalf("postprocess_states should be empty after restore: count=%d err=%v", existing, err)
	}
	for _, want := range legacy {
		got, err := taskRepo.FindByID(ctx, want.ID)
		if err != nil || got == nil {
			t.Fatalf("restore legacy task %s missing: %+v err=%v", want.ID, got, err)
		}
		if got.TaskType != want.TaskType || got.TaskMeta != want.TaskMeta || got.Status != want.Status ||
			got.RetryCount != want.RetryCount || !got.ProcessAt.Equal(want.ProcessAt) {
			t.Fatalf("legacy task %s not restored: got=%+v want=%+v", want.ID, got, want)
		}
	}
}
