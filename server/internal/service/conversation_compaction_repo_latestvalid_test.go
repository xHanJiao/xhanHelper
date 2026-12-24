package service

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func setupCompactionLatestValid(t *testing.T) (*ConversationCompactionRepo, *MessageRepo, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "cmp.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Message{}, &model.ConversationCompaction{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return NewConversationCompactionRepo(db, NewConversationRuntime()), NewMessageRepo(db, NewConversationRuntime()), db
}

func TestConversationCompactionRepo_LatestValid(t *testing.T) {
	repo, msgRepo, db := setupCompactionLatestValid(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := db.Create(&model.Message{ID: "m1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "q", Status: model.MsgStatusDeleted, CreatedAt: base}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Message{ID: "m2", ConversationID: "c1", UserID: "u1", Role: "assistant", Content: "a", Status: model.MsgStatusNormal, CreatedAt: base.Add(time.Second)}).Error; err != nil {
		t.Fatal(err)
	}
	if comp, row, err := repo.LatestValid(ctx, "c1", msgRepo); err != nil || comp != nil || row != nil {
		t.Fatalf("no compactions: %+v %+v err=%v", comp, row, err)
	}
	rows := []model.ConversationCompaction{
		{ID: "old", ConversationID: "c1", Summary: "old", ThroughMsgID: "m1", TriggerMode: "auto", Model: "m", CreatedAt: base},
		{ID: "bad", ConversationID: "c1", Summary: "bad", ThroughMsgID: "missing", TriggerMode: "auto", Model: "m", CreatedAt: base.Add(time.Minute)},
		{ID: "ok", ConversationID: "c1", Summary: "ok", ThroughMsgID: "m2", TriggerMode: "auto", Model: "m", CreatedAt: base.Add(2 * time.Minute)},
		{ID: "bad2", ConversationID: "c1", Summary: "bad2", ThroughMsgID: "missing2", TriggerMode: "auto", Model: "m", CreatedAt: base.Add(3 * time.Minute)},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	comp, through, err := repo.LatestValid(ctx, "c1", msgRepo)
	if err != nil {
		t.Fatal(err)
	}
	if comp == nil || comp.ID != "ok" || through == nil || through.ID != "m2" {
		t.Fatalf("latest valid wrong: comp=%+v through=%+v", comp, through)
	}
	// 软删 through 行仍有效
	if err := db.Model(&model.Message{}).Where("id = ?", "m2").Update("status", model.MsgStatusDeleted).Error; err != nil {
		t.Fatal(err)
	}
	comp, through, err = repo.LatestValid(ctx, "c1", msgRepo)
	if err != nil || comp == nil || comp.ID != "ok" || through == nil || through.ID != "m2" {
		t.Fatalf("soft-deleted through should stay valid: %+v %+v err=%v", comp, through, err)
	}
	for i := 0; i < 5; i++ {
		row := model.ConversationCompaction{ID: "newer-bad-" + string(rune('a'+i)), ConversationID: "c1", Summary: "b", ThroughMsgID: "nope", TriggerMode: "auto", Model: "m", CreatedAt: base.Add(time.Duration(10+i) * time.Minute)}
		if err := db.Create(&row).Error; err != nil {
			t.Fatal(err)
		}
	}
	if comp, through, err := repo.LatestValid(ctx, "c1", msgRepo); err != nil || comp != nil || through != nil {
		t.Fatalf("beyond recent 5 should not find valid row: %+v %+v err=%v", comp, through, err)
	}
	if _, _, err := repo.LatestValid(ctx, "c1", nil); err == nil || !strings.Contains(err.Error(), "message repo is nil") {
		t.Fatalf("nil msgRepo error = %v", err)
	}
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, _, err := repo.LatestValid(ctx, "c1", msgRepo); err == nil || !strings.Contains(err.Error(), "list recent conversation compactions") {
		t.Fatalf("closed db error = %v", err)
	}
}
