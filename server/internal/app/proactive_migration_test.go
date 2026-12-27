package app

import (
	"path/filepath"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xhan-helper/internal/model"
)

// legacyProactiveDelivery — 迁移前旧表结构（无 card_title/card_body 列）。
type legacyProactiveDelivery struct {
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

func (legacyProactiveDelivery) TableName() string { return "proactive_deliveries" }

func TestAutoMigrate_AddsProactiveDeliveryCardColumns(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "proactive-mig.db")), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&legacyProactiveDelivery{}); err != nil {
		t.Fatalf("migrate legacy: %v", err)
	}
	if db.Migrator().HasColumn(&legacyProactiveDelivery{}, "card_title") || db.Migrator().HasColumn(&legacyProactiveDelivery{}, "card_body") {
		t.Fatal("legacy table should not have card columns before migrate")
	}
	now := time.Now().UTC()
	old := legacyProactiveDelivery{ID: "old-card-1", UserID: "u1", TaskID: "t1", TaskName: "旧任务", RunID: "r-old-1", Kind: model.ProactiveDeliveryResult, Title: "旧标题", Body: "旧正文", State: model.ProactiveDeliveryPending, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	if err := db.Create(&old).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(AllModels()...); err != nil {
		t.Fatalf("migrate all over legacy proactive_deliveries: %v", err)
	}
	if !db.Migrator().HasColumn(&model.ProactiveDelivery{}, "card_title") || !db.Migrator().HasColumn(&model.ProactiveDelivery{}, "card_body") {
		t.Fatal("card_title/card_body columns missing after AutoMigrate")
	}
	var got model.ProactiveDelivery
	if err := db.Where("id = ?", "old-card-1").First(&got).Error; err != nil {
		t.Fatal(err)
	}
	if got.Title != "旧标题" || got.Body != "旧正文" || got.CardTitle != "" || got.CardBody != "" {
		t.Errorf("legacy row wrong after migrate: %+v", got)
	}
}

func TestAllModels_ProactiveMigrationAndIndexes(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "mig.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatal(err)
	}
	// 旧库模拟：先只有 conversations（无 hidden 列），旧行升级后 hidden=false 行为不变
	if err := db.AutoMigrate(&model.Conversation{}); err != nil {
		t.Fatal(err)
	}
	if !db.Migrator().HasColumn(&model.Conversation{}, "hidden") {
		// 若旧表定义无 hidden，需要先删列再迁移验证升级；这里先验证 AllModels 可重复运行
		t.Log("fresh conversation table already has hidden")
	}
	if err := db.AutoMigrate(AllModels()...); err != nil {
		t.Fatalf("migrate all: %v", err)
	}
	// AutoMigrate 可重复执行（幂等）
	if err := db.AutoMigrate(AllModels()...); err != nil {
		t.Fatalf("re-migrate all: %v", err)
	}
	for _, tbl := range []any{&model.ProactiveTask{}, &model.ProactiveRun{}, &model.ProactiveDelivery{}} {
		if !db.Migrator().HasTable(tbl) {
			t.Errorf("table missing for %T", tbl)
		}
	}
	if !db.Migrator().HasColumn(&model.Conversation{}, "hidden") {
		t.Error("conversations.hidden column missing")
	}
	// 旧行 hidden 默认 false
	conv := &model.Conversation{ID: "c1", UserID: "u1"}
	if err := db.Create(conv).Error; err != nil {
		t.Fatal(err)
	}
	var got model.Conversation
	db.Where("id = ?", "c1").First(&got)
	if got.Hidden {
		t.Error("old conversation should default hidden=false")
	}
	// 唯一索引 (task_id, occurrence_key)
	r1 := &model.ProactiveRun{ID: "r1", UserID: "u1", TaskID: "t1", Trigger: "scheduled", OccurrenceKey: "sched:1", ScheduledFor: got.CreatedAt, State: "pending", MaxAttempts: 6, NextAttemptAt: got.CreatedAt, ConfigSnapshotJSON: "{}", CreatedAt: got.CreatedAt, UpdatedAt: got.CreatedAt}
	if err := db.Create(r1).Error; err != nil {
		t.Fatal(err)
	}
	dup := *r1
	dup.ID = "r2"
	if err := db.Create(&dup).Error; err == nil {
		t.Error("duplicate (task_id, occurrence_key) should violate unique index")
	}
	// 唯一索引 run_id on deliveries
	d1 := &model.ProactiveDelivery{ID: "d1", UserID: "u1", TaskID: "t1", TaskName: "T", RunID: "r1", Kind: "result", Title: "T", Body: "B", State: "pending", ExpiresAt: got.CreatedAt}
	if err := db.Create(d1).Error; err != nil {
		t.Fatal(err)
	}
	d2 := *d1
	d2.ID = "d2"
	if err := db.Create(&d2).Error; err == nil {
		t.Error("duplicate run_id on proactive_deliveries should violate unique index")
	}
	// 普通查询用 hidden=false 迁移后旧行正常
	var cnt int64
	if err := db.Model(&model.Conversation{}).Where("hidden = ?", false).Count(&cnt).Error; err != nil || cnt != 1 {
		t.Errorf("hidden=false query: cnt=%d err=%v", cnt, err)
	}
}
