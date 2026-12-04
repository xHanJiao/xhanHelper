package service

import (
	"context"
	"testing"
	"time"

	"xhan-helper/internal/model"
)

func TestMessageRepo_CursorAfter(t *testing.T) {
	db := newSvcTestDB(t, &model.Message{})
	repo := NewMessageRepo(db)
	ctx := context.Background()
	base := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	for i, id := range []string{"m1", "m2", "m3"} {
		msg := &model.Message{ID: id, UserID: "u1", ConversationID: "c1", Role: "user", Content: id, Status: model.MsgStatusNormal, CreatedAt: base.Add(time.Duration(i) * time.Minute)}
		if err := repo.Create(ctx, msg); err != nil {
			t.Fatal(err)
		}
	}
	res, err := repo.ListByConversationCursor(ctx, "c1", "m1", "after", 10)
	if err != nil || len(res.Messages) != 2 || res.Messages[0].ID != "m2" || res.Messages[1].ID != "m3" {
		t.Fatalf("after 游标 = %+v, %v", res, err)
	}
	if !res.HasMoreBefore || res.HasMoreAfter {
		t.Fatalf("after 游标标记 = %+v", res)
	}
}

func TestDocumentAnnotationRepo_Extra(t *testing.T) {
	db := newSvcTestDB(t, &model.DocumentAnnotation{})
	repo := NewDocumentAnnotationRepo(db)
	ctx := context.Background()
	base := time.Date(2026, 12, 8, 9, 0, 0, 0, time.UTC)
	for i, ann := range []model.DocumentAnnotation{
		{ID: "a1", UserID: "u1", DocumentID: "d1", Quote: "第一段", StartOffset: 10, EndOffset: 13, Note: "批注", CreatedAt: base},
		{ID: "a2", UserID: "u1", DocumentID: "d1", Quote: "第二段", StartOffset: 2, EndOffset: 5, CreatedAt: base.Add(time.Minute)},
	} {
		if err := repo.Create(ctx, &ann); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}

	list, total, err := repo.List(ctx, "d1", "u1", -1, 0)
	if err != nil || total != 2 || len(list) != 2 || list[0].ID != "a2" {
		t.Fatalf("List 默认 = %+v/%d, %v", list, total, err)
	}
	empty, total, err := repo.List(ctx, "d1", "u1", 0, 0)
	if err != nil || total != 2 || len(empty) != 0 {
		t.Fatalf("List limit=0 = %+v/%d, %v", empty, total, err)
	}
	n, err := repo.CountByDocument(ctx, "d1", "u1")
	if err != nil || n != 2 {
		t.Fatalf("CountByDocument = %d, %v", n, err)
	}
	rows, err := repo.UpdateAnchor(ctx, "a1", "u1", Anchor{Quote: "新引用", Prefix: "前", Suffix: "后", Start: 20}, 23)
	if err != nil || rows != 1 {
		t.Fatalf("UpdateAnchor = %d, %v", rows, err)
	}
	got, _ := repo.GetByID(ctx, "a1", "u1")
	if got.Quote != "新引用" || got.StartOffset != 20 || got.EndOffset != 23 || got.Orphaned {
		t.Fatalf("重挂后 = %+v", got)
	}
}

func TestDocumentShareRepo_Extra(t *testing.T) {
	db := newSvcTestDB(t, &model.Document{}, &model.DocumentShare{})
	docRepo := NewDocumentRepo(db)
	repo := NewDocumentShareRepo(db, docRepo)
	ctx := context.Background()
	doc := &model.Document{ID: "d1", UserID: "u1", Title: "文档", Content: "正文", Tags: "Go,测试", Audience: "internal", Status: model.DocumentStatusActive}
	if err := docRepo.Create(ctx, doc); err != nil {
		t.Fatal(err)
	}
	tags, err := docRepo.ListTags(ctx, "u1", "")
	if err != nil || len(tags) != 2 {
		t.Fatalf("ListTags = %v, %v", tags, err)
	}

	share, err := repo.Create(ctx, "d1", "u1")
	if err != nil {
		t.Fatal(err)
	}
	got, err := repo.GetByDocumentID(ctx, "d1", "u1")
	if err != nil || got.Token != share.Token {
		t.Fatalf("GetByDocumentID = %+v, %v", got, err)
	}
	repo.IncrementVisitCount(ctx, share.Token)
	refreshed, _, err := repo.GetByToken(ctx, share.Token)
	if err != nil || refreshed.VisitCount != 1 {
		t.Fatalf("IncrementVisitCount = %+v, %v", refreshed, err)
	}
}

func TestEventRepo_UpdateSummaryUncapped(t *testing.T) {
	db := newSvcTestDB(t, &model.Event{})
	repo := NewEventRepo(db)
	ctx := context.Background()
	if err := db.Create(&model.Event{ID: "e1", UserID: "u1", Name: "旧名", Summary: "旧摘要"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := repo.UpdateSummaryUncapped(ctx, "u1", "e1", "新名", "新摘要"); err != nil {
		t.Fatal(err)
	}
	var got model.Event
	if err := db.First(&got, "id = ?", "e1").Error; err != nil {
		t.Fatal(err)
	}
	if got.Name != "新名" || got.Summary != "新摘要" {
		t.Fatalf("UpdateSummaryUncapped 后 = %+v", got)
	}
}

func TestSearchUsageRepo_Snapshot(t *testing.T) {
	db := newSvcTestDB(t, &model.SearchUsage{})
	repo := NewSearchUsageRepo(db)
	ctx := context.Background()

	empty := repo.Snapshot(ctx, "tavily")
	if empty["used"] != 0 || empty["provider"] != "tavily" {
		t.Fatalf("空快照 = %+v", empty)
	}
	usage := &model.SearchUsage{ID: "s1", Provider: "tavily", TotalQuota: 100, UsedCount: 3, ExpiresAt: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC)}
	if err := db.Create(usage).Error; err != nil {
		t.Fatal(err)
	}
	got := repo.Snapshot(ctx, "tavily")
	if got["used"] != 3 || got["total_quota"] != 100 || got["expires_at"] != "2026-12-31" {
		t.Fatalf("快照 = %+v", got)
	}
}
