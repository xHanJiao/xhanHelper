package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
)

func setupCompactionRepo(t *testing.T) (*ConversationCompactionRepo, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ConversationCompaction{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return NewConversationCompactionRepo(db, NewConversationRuntime()), db
}

func TestConversationCompactionRepo_LatestOrderAndPaging(t *testing.T) {
	repo, db := setupCompactionRepo(t)
	ctx := context.Background()
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	// 同毫秒两条靠 id 倒序定序；另一会话不串
	rows := []model.ConversationCompaction{
		{ID: "a", ConversationID: "c1", Summary: "s-a", ThroughMsgID: "m1", TriggerMode: "auto", Model: "m", CreatedAt: base},
		{ID: "b", ConversationID: "c1", Summary: "s-b", ThroughMsgID: "m2", TriggerMode: "auto", Model: "m", CreatedAt: base},
		{ID: "c", ConversationID: "c1", Summary: "s-c", ThroughMsgID: "m3", TriggerMode: "manual", Model: "m", CreatedAt: base.Add(-time.Minute)},
		{ID: "other", ConversationID: "c2", Summary: "s-o", ThroughMsgID: "mx", TriggerMode: "auto", Model: "m", CreatedAt: base.Add(time.Hour)},
	}
	for i := range rows {
		if err := repo.Create(ctx, &rows[i]); err != nil {
			t.Fatalf("Create: %v", err)
		}
	}
	if rows[0].ID == "" || rows[0].CreatedAt.IsZero() {
		t.Fatal("Create should fill ID/CreatedAt")
	}

	latest, err := repo.LatestByConversation(ctx, "c1")
	if err != nil || latest == nil {
		t.Fatalf("Latest: %v %v", latest, err)
	}
	if latest.ID != "b" {
		t.Fatalf("latest should be b (same ms tie-break id desc), got %s", latest.ID)
	}
	recent, err := repo.ListRecentByConversation(ctx, "c1", 2)
	if err != nil || len(recent) != 2 || recent[0].ID != "b" || recent[1].ID != "a" {
		t.Fatalf("recent order wrong: %+v err=%v", recent, err)
	}
	page, total, err := repo.ListByConversation(ctx, "c1", 2, 1)
	if err != nil || total != 3 || len(page) != 2 || page[0].ID != "a" || page[1].ID != "c" {
		t.Fatalf("paging wrong: total=%d page=%+v err=%v", total, page, err)
	}

	if err := repo.Create(ctx, &model.ConversationCompaction{ConversationID: "c1", Summary: "nil-keep", ThroughMsgID: "m4", TriggerMode: "auto", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	latest, _ = repo.LatestByConversation(ctx, "c1")
	if latest == nil || latest.KeepFromMsgID != nil {
		t.Fatalf("KeepFromMsgID NULL should round-trip: %+v", latest)
	}

	n, err := repo.DeleteByConversationIDs(ctx, []string{"c1", "c2"})
	if err != nil || n < 4 {
		t.Fatalf("DeleteByConversationIDs: n=%d err=%v", n, err)
	}
	var count int64
	db.Model(&model.ConversationCompaction{}).Count(&count)
	if count != 0 {
		t.Fatalf("expected 0 rows after delete, got %d", count)
	}
	empty, err := repo.LatestByConversation(ctx, "missing")
	if err != nil || empty != nil {
		t.Fatalf("empty latest: %+v err=%v", empty, err)
	}
}

func TestConversationCompactionRepo_CreateIfConversationActive(t *testing.T) {
	repo, db := setupCompactionRepo(t)
	ctx := context.Background()
	db.Create(&model.Conversation{ID: "active", UserID: "u1"})
	db.Create(&model.Conversation{ID: "deleted", UserID: "u1", IsDeleted: true})
	db.Create(&model.Message{ID: "m", ConversationID: "active", UserID: "u1", Role: "user", Content: "x", Status: model.MsgStatusNormal})

	ok, err := repo.CreateIfConversationActive(ctx, &model.ConversationCompaction{ConversationID: "active", Summary: "s", ThroughMsgID: "m", TriggerMode: "auto", Model: "m"})
	if err != nil || !ok {
		t.Fatalf("active conv should insert: ok=%v err=%v", ok, err)
	}
	ok, err = repo.CreateIfConversationActive(ctx, &model.ConversationCompaction{ConversationID: "deleted", Summary: "s", ThroughMsgID: "m", TriggerMode: "auto", Model: "m"})
	if err != nil || ok {
		t.Fatalf("deleted conv should not insert: ok=%v err=%v", ok, err)
	}
	ok, err = repo.CreateIfConversationActive(ctx, &model.ConversationCompaction{ConversationID: "missing", Summary: "s", ThroughMsgID: "m", TriggerMode: "auto", Model: "m"})
	if err != nil || ok {
		t.Fatalf("missing conv should not insert: ok=%v err=%v", ok, err)
	}
	keep := "m"
	ok, err = repo.CreateIfConversationActive(ctx, &model.ConversationCompaction{ConversationID: "active", Summary: "s-keep", ThroughMsgID: "m", KeepFromMsgID: &keep, TriggerMode: "auto", Model: "m"})
	if err != nil || !ok {
		t.Fatalf("valid keep_from should insert: ok=%v err=%v", ok, err)
	}
	missingKeep := "missing-keep"
	ok, err = repo.CreateIfConversationActive(ctx, &model.ConversationCompaction{ConversationID: "active", Summary: "s-bad-keep", ThroughMsgID: "m", KeepFromMsgID: &missingKeep, TriggerMode: "auto", Model: "m"})
	if ok || !errors.Is(err, ErrCompactionBoundaryStale) {
		t.Fatalf("missing keep_from should be stale: ok=%v err=%v", ok, err)
	}
	var count int64
	db.Model(&model.ConversationCompaction{}).Count(&count)
	if count != 2 {
		t.Fatalf("expected exactly 2 rows, got %d", count)
	}
}
