package appinit

import (
	"context"
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestConversationIdleNotifier_WiringGuard(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "wiring.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.DelayedTask{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := service.NewDelayedTaskRepo(db)
	// CronRunner 自身关闭标记为 false：验证 wiring 层单独兜住
	cron := agent.NewCronRunner(&agent.CronRunnerConfig{DelayedTaskRepo: repo, IdlePostprocessMinutes: 1})

	disabled := true
	cfgOff := &config.Config{Server: config.ServerConfig{DisableBackgroundTasks: &disabled}}
	conversationIdleNotifier(cfgOff, cron)("u1", "c1")
	var cnt int64
	db.Model(&model.DelayedTask{}).Count(&cnt)
	if cnt != 0 {
		t.Fatalf("BackgroundTasksDisabled wiring guard must not enqueue, got %d", cnt)
	}

	enabled := false
	cfgOn := &config.Config{Server: config.ServerConfig{DisableBackgroundTasks: &enabled}}
	conversationIdleNotifier(cfgOn, cron)("u1", "c2")
	tasks, err := repo.FindPendingByUserAndType(context.Background(), "u1", model.DelayedTaskTypeConversationIdle)
	if err != nil || len(tasks) != 1 {
		t.Fatalf("enabled wiring should enqueue 1 task: %+v err=%v", tasks, err)
	}
}
