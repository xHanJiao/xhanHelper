package service

import (
	"context"
	"sync"
	"testing"
	"time"

	"xhan-helper/internal/model"
	"xhan-helper/internal/testutil"
)

// L4 MySQL 双驱动对拍（设置 XHAN_MYSQL_TEST_DSN 时运行；未设置自动 Skip）：
// 覆盖唯一索引冲突 / FOR UPDATE 行锁 open 并发幂等 / 条件 claim 串行 与 SQLite 结果一致。
func setupProactiveMySQL(t *testing.T) (*ProactiveRepo, *ConversationRepo) {
	t.Helper()
	db := testutil.OpenL4MySQL(t)
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ProactiveTask{}, &model.ProactiveRun{}, &model.ProactiveDelivery{}); err != nil {
		t.Fatalf("mysql migrate: %v", err)
	}
	prefix := "l4-pro-" + time.Now().Format("150405.000000") + "-"
	t.Cleanup(func() {
		db.Exec("DELETE FROM proactive_deliveries WHERE user_id LIKE ?", prefix+"%")
		db.Exec("DELETE FROM proactive_runs WHERE user_id LIKE ?", prefix+"%")
		db.Exec("DELETE FROM proactive_tasks WHERE user_id LIKE ?", prefix+"%")
		db.Exec("DELETE FROM messages WHERE user_id LIKE ?", prefix+"%")
		db.Exec("DELETE FROM conversations WHERE user_id LIKE ?", prefix+"%")
	})
	return NewProactiveRepo(db), NewConversationRepo(db, NewConversationRuntime())
}

// legacyMySQLProactiveDelivery — 迁移前旧表结构（无 card_title/card_body 列）。
type legacyMySQLProactiveDelivery struct {
	ID                   string    `gorm:"primaryKey;size:36"`
	UserID               string    `gorm:"size:36;not null;index:idx_proactive_deliveries_user_state,priority:1;uniqueIndex:idx_proactive_deliveries_user_ref,priority:1;index:idx_proactive_deliveries_user_created,priority:1"`
	TaskID               string    `gorm:"size:36;not null"`
	TaskName             string    `gorm:"size:200;not null"`
	RunID                string    `gorm:"size:36;not null;uniqueIndex"`
	RefKey               *string   `gorm:"size:80;uniqueIndex:idx_proactive_deliveries_user_ref,priority:2"`
	Kind                 string    `gorm:"size:20;not null"`
	Title                string    `gorm:"size:200;not null"`
	Body                 string    `gorm:"type:text;not null"`
	Question             string    `gorm:"type:text"`
	PermissionDeniedJSON string    `gorm:"type:text"`
	State                string    `gorm:"size:20;not null;index:idx_proactive_deliveries_user_state,priority:2;index:idx_proactive_deliveries_expires_state,priority:2"`
	ConversationID       string    `gorm:"size:36"`
	CreatedAt            time.Time `gorm:"autoCreateTime;index:idx_proactive_deliveries_user_created,priority:2"`
	OpenedAt             *time.Time
	ExpiresAt            time.Time `gorm:"not null;index:idx_proactive_deliveries_expires_state,priority:1"`
}

func (legacyMySQLProactiveDelivery) TableName() string { return "proactive_deliveries" }

// L4 MySQL 老表升级：先注册 cleanup 再 DropTable，避免中途失败把共享测试库留在缺表状态。
func TestProactiveMySQL_AddCardColumnsMigration(t *testing.T) {
	db := testutil.OpenL4MySQL(t)
	oldID := "l4-card-mig-old"
	t.Cleanup(func() {
		if err := db.AutoMigrate(&model.ProactiveDelivery{}); err != nil {
			t.Errorf("restore proactive_deliveries schema: %v", err)
		}
		if err := db.Exec("DELETE FROM proactive_deliveries WHERE id = ?", oldID).Error; err != nil {
			t.Errorf("cleanup old delivery: %v", err)
		}
	})
	if err := db.Migrator().DropTable(&model.ProactiveDelivery{}); err != nil {
		t.Fatalf("drop proactive_deliveries: %v", err)
	}
	if err := db.AutoMigrate(&legacyMySQLProactiveDelivery{}); err != nil {
		t.Fatalf("migrate legacy: %v", err)
	}
	if db.Migrator().HasColumn(&legacyMySQLProactiveDelivery{}, "card_title") || db.Migrator().HasColumn(&legacyMySQLProactiveDelivery{}, "card_body") {
		t.Fatal("legacy table should not have card columns before migrate")
	}
	now := time.Now().UTC().Truncate(time.Second)
	old := legacyMySQLProactiveDelivery{ID: oldID, UserID: "l4-card-mig-u1", TaskID: "t1", TaskName: "旧任务", RunID: "l4-card-mig-r1", Kind: model.ProactiveDeliveryResult, Title: "旧标题", Body: "旧正文", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.ProactiveDelivery{}); err != nil {
		t.Fatalf("AutoMigrate add card columns: %v", err)
	}
	if !db.Migrator().HasColumn(&model.ProactiveDelivery{}, "card_title") || !db.Migrator().HasColumn(&model.ProactiveDelivery{}, "card_body") {
		t.Fatal("card_title/card_body columns missing after AutoMigrate")
	}
	var got model.ProactiveDelivery
	if err := db.Where("id = ?", oldID).First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Title != "旧标题" || got.Body != "旧正文" || got.CardTitle != "" || got.CardBody != "" {
		t.Errorf("legacy mysql row wrong after migrate: %+v", got)
	}
}

func TestProactiveMySQL_OpenConcurrentIdempotentAndClaimSerial(t *testing.T) {
	repo, convRepo := setupProactiveMySQL(t)
	ctx := context.Background()
	uid := "l4-pro-" + time.Now().Format("150405.000000") + "-u1"
	now := time.Now().UTC().Truncate(time.Second)
	// open 并发：同一 delivery 同时 4 个 goroutine，MySQL FOR UPDATE 串行化，只建 1 会话 / 1 消息
	d := &model.ProactiveDelivery{ID: uid + "-d1", UserID: uid, TaskID: "t1", TaskName: "T", RunID: uid + "-r1", Kind: model.ProactiveDeliveryResult, Title: "T", Body: "B", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := repo.DB().Create(d).Error; err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	start := make(chan struct{})
	results := make([]string, 4)
	errs := make([]error, 4)
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			results[i], errs[i] = repo.OpenDeliveries(ctx, uid, []string{d.ID}, now)
		}(i)
	}
	close(start)
	wg.Wait()
	for i := 0; i < 4; i++ {
		if errs[i] != nil {
			t.Fatalf("concurrent open err[%d]=%v", i, errs[i])
		}
		if results[i] != results[0] || results[0] == "" {
			t.Fatalf("concurrent open different conv: %v", results)
		}
	}
	var convCnt, msgCnt int64
	repo.DB().Model(&model.Conversation{}).Where("user_id = ?", uid).Count(&convCnt)
	repo.DB().Model(&model.Message{}).Where("user_id = ?", uid).Count(&msgCnt)
	if convCnt != 1 || msgCnt != 1 {
		t.Errorf("mysql concurrent open conv=%d msg=%d want 1/1", convCnt, msgCnt)
	}
	if c, err := convRepo.FindByID(ctx, results[0]); err != nil || c == nil {
		t.Errorf("conversation missing: %v", err)
	}
	// 同 task 两条 pending + 并发 claim：只成功一条；attempt_count 只 +1
	task := &model.ProactiveTask{ID: uid + "-task", UserID: uid, Name: "T", Instruction: "x", Status: model.ProactiveTaskActive, ScheduleKind: model.ProactiveScheduleCron, CronExpr: "0 9 * * *", Timezone: "Asia/Shanghai", GrantJSON: `{"version":1}`, RequiredOutputsJSON: `{}`, ConfirmedAt: &now, CreatedAt: now, UpdatedAt: now}
	if err := repo.DB().Create(task).Error; err != nil {
		t.Fatal(err)
	}
	snap := `{"task_name":"T","instruction":"x","schedule_kind":"cron","timezone":"Asia/Shanghai","grant":{"version":1},"required_outputs":{}}`
	for i, occ := range []string{"sched:1", "sched:2"} {
		r := &model.ProactiveRun{ID: uid + "-run" + string(rune('1'+i)), UserID: uid, TaskID: task.ID, Trigger: model.ProactiveTriggerScheduled, OccurrenceKey: occ, ScheduledFor: now.Add(-time.Duration(2-i) * time.Hour), ConfigSnapshotJSON: snap, State: model.ProactiveRunPending, MaxAttempts: 6, NextAttemptAt: now, CreatedAt: now, UpdatedAt: now}
		if err := repo.DB().Create(r).Error; err != nil {
			t.Fatal(err)
		}
	}
	var wg2 sync.WaitGroup
	start2 := make(chan struct{})
	claimed := make([]*model.ProactiveRun, 3)
	for i := 0; i < 3; i++ {
		wg2.Add(1)
		go func(i int) {
			defer wg2.Done()
			<-start2
			claimed[i], _ = repo.ClaimNextServerRun(ctx, now, 24*time.Hour, 6*time.Hour)
		}(i)
	}
	close(start2)
	wg2.Wait()
	got := 0
	for _, r := range claimed {
		if r != nil {
			got++
			if r.DeadlineAt == nil || !r.DeadlineAt.Equal(now.Add(6*time.Hour)) {
				t.Errorf("first claim deadline wrong: %+v", r.DeadlineAt)
			}
		}
	}
	if got != 1 {
		t.Errorf("mysql concurrent claim same task should succeed exactly once, got %d", got)
	}
	var runs []model.ProactiveRun
	repo.DB().Where("task_id = ?", task.ID).Find(&runs)
	running := 0
	for _, r := range runs {
		if r.State == model.ProactiveRunRunning {
			running++
			if r.AttemptCount != 1 {
				t.Errorf("running attempt=%d want 1", r.AttemptCount)
			}
		} else if r.AttemptCount != 0 {
			t.Errorf("unclaimed attempt=%d want 0", r.AttemptCount)
		}
	}
	if running != 1 {
		t.Errorf("running runs=%d want 1", running)
	}
}
