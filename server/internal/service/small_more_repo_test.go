package service

import (
	"context"
	"testing"
	"time"

	"xhan-helper/internal/model"
)

func TestMessageRepo_CursorAfter(t *testing.T) {
	db := newSvcTestDB(t, &model.Message{})
	repo := NewMessageRepo(db, NewConversationRuntime())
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

// ListByConversationCursor 以消息 created_at 为锚点（不按 id tie-break）：
// 同毫秒消息在 before/after 边界被跳过是已知现状契约，测试锁定该限制而非假装全序分页。
func TestMessageRepo_CursorSameTimestampBoundary(t *testing.T) {
	db := newSvcTestDB(t, &model.Message{})
	repo := NewMessageRepo(db, NewConversationRuntime())
	ctx := context.Background()
	same := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	for _, id := range []string{"ms-1", "ms-2", "ms-3"} {
		if err := repo.Create(ctx, &model.Message{ID: id, UserID: "u1", ConversationID: "c-same", Role: "user", Content: id, Status: model.MsgStatusNormal, CreatedAt: same}); err != nil {
			t.Fatal(err)
		}
	}
	all, err := repo.ListByConversationCursor(ctx, "c-same", "", "before", 10)
	if err != nil || len(all.Messages) != 3 ||
		all.Messages[0].ID != "ms-1" || all.Messages[1].ID != "ms-2" || all.Messages[2].ID != "ms-3" {
		t.Fatalf("same-ms no cursor order = %+v, %v", all, err)
	}
	before, err := repo.ListByConversationCursor(ctx, "c-same", "ms-2", "before", 10)
	if err != nil || len(before.Messages) != 0 {
		t.Fatalf("same-ms before anchor must exclude equal timestamp (current limitation): %+v, %v", before, err)
	}
	after, err := repo.ListByConversationCursor(ctx, "c-same", "ms-2", "after", 10)
	if err != nil || len(after.Messages) != 0 {
		t.Fatalf("same-ms after anchor must exclude equal timestamp (current limitation): %+v, %v", after, err)
	}
}

func TestMessageRepo_ConversationIDsAndRoundsByUserMsgIDs(t *testing.T) {
	db := newSvcTestDB(t, &model.Message{})
	repo := NewMessageRepo(db, NewConversationRuntime())
	ctx := context.Background()
	base := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
	msgs := []model.Message{
		{ID: "m1", UserID: "u1", ConversationID: "c1", Role: "user", Content: "q1", Status: model.MsgStatusNormal, CreatedAt: base},
		{ID: "m2", UserID: "u1", ConversationID: "c1", Role: "assistant", Content: "a1", Status: model.MsgStatusNormal, CreatedAt: base.Add(time.Second)},
		{ID: "m3", UserID: "u1", ConversationID: "c2", Role: "user", Content: "q2", Status: model.MsgStatusNormal, CreatedAt: base.Add(2 * time.Second)},
	}
	for i := range msgs {
		if err := repo.Create(ctx, &msgs[i]); err != nil {
			t.Fatal(err)
		}
	}
	got, err := repo.ConversationIDsByMessageIDs(ctx, []string{"m1", "m3", "missing"})
	if err != nil || got["m1"] != "c1" || got["m3"] != "c2" || len(got) != 2 {
		t.Fatalf("ConversationIDsByMessageIDs = %+v err=%v", got, err)
	}
	rounds, err := repo.GetRoundsByUserMsgIDs(ctx, []string{"m1", "m3", "missing"})
	if err != nil || len(rounds) != 2 {
		t.Fatalf("GetRoundsByUserMsgIDs = %+v err=%v", rounds, err)
	}
	if r, err := repo.GetRoundsByUserMsgIDs(ctx, nil); err != nil || r != nil {
		t.Fatalf("empty rounds = %+v err=%v", r, err)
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
