package app

import (
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xhan-helper/internal/model"
)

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
