package service

import (
	"context"
	"testing"
	"time"

	"xhan-helper/internal/model"
)

func TestMessageRepo_Extra(t *testing.T) {
	db := newSvcTestDB(t, &model.Message{})
	repo := NewMessageRepo(db)
	ctx := context.Background()
	base := time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	rows := []model.Message{
		{ID: "m1", UserID: "u1", ConversationID: "c1", Role: "user", Content: "第一条", Status: model.MsgStatusNormal, CreatedAt: base},
		{ID: "m2", UserID: "u1", ConversationID: "c1", Role: "assistant", Content: "回答一", Status: model.MsgStatusNormal, CreatedAt: base.Add(time.Minute)},
		{ID: "m3", UserID: "u1", ConversationID: "c1", Role: "user", Content: "第二条", Status: model.MsgStatusNormal, CreatedAt: base.Add(2 * time.Minute)},
		{ID: "m4", UserID: "u1", ConversationID: "c2", Role: "user", Content: "另一会话", Status: model.MsgStatusNormal, CreatedAt: base.Add(3 * time.Minute)},
		{ID: "m5", UserID: "u2", ConversationID: "c1", Role: "user", Content: "别人的", Status: model.MsgStatusNormal, CreatedAt: base.Add(4 * time.Minute)},
		{ID: "m6", UserID: "u1", ConversationID: "c1", Role: "assistant", Content: "已删", Status: model.MsgStatusDeleted, CreatedAt: base.Add(5 * time.Minute)},
	}
	for i := range rows {
		if err := repo.Create(ctx, &rows[i]); err != nil {
			t.Fatal(err)
		}
	}

	if err := repo.SetArtifactsJSON(ctx, "", "[]"); err != nil {
		t.Fatalf("空 msgID 应 no-op: %v", err)
	}
	if err := repo.SetArtifactsJSON(ctx, "m2", `[{"id":"a1"}]`); err != nil {
		t.Fatal(err)
	}
	got, _ := repo.GetByID(ctx, "m2")
	if got.ArtifactsJSON == nil || *got.ArtifactsJSON != `[{"id":"a1"}]` {
		t.Fatalf("SetArtifactsJSON 后 = %+v", got)
	}
	if err := repo.SoftDelete(ctx, "m3", "u1"); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.GetByID(ctx, "m3"); got != nil {
		t.Fatal("SoftDelete 后应查不到")
	}

	cols, err := repo.GetByIDCols(ctx, "m1")
	if err != nil || cols.Content != "第一条" {
		t.Fatalf("GetByIDCols 默认 = %+v, %v", cols, err)
	}
	cols, err = repo.GetByIDCols(ctx, "m1", "id", "role")
	if err != nil || cols.Role != "user" || cols.Content != "" {
		t.Fatalf("GetByIDCols 指定列 = %+v, %v", cols, err)
	}
	if got, err := repo.GetByIDCols(ctx, "nope"); err != nil || got != nil {
		t.Fatalf("GetByIDCols 不存在 = %+v, %v", got, err)
	}

	list, err := repo.ListByConversation(ctx, "c1", 10)
	if err != nil || len(list) != 3 || list[0].ID != "m1" {
		t.Fatalf("ListByConversation = %+v, %v", list, err)
	}
	recent, err := repo.ListByConversationRecent(ctx, "c1", 2)
	if err != nil || len(recent) != 2 || recent[0].ID != "m2" || recent[1].ID != "m5" {
		t.Fatalf("ListByConversationRecent = %+v, %v", recent, err)
	}

	between, err := repo.ListMessagesBetweenMsgIDs(ctx, "c1", "m2", "m1", 0)
	if err != nil || len(between) != 2 || between[0].ID != "m1" {
		t.Fatalf("ListMessagesBetweenMsgIDs = %+v, %v", between, err)
	}
	between, err = repo.ListMessagesBetweenMsgIDs(ctx, "c1", "m1", "m2", 1)
	if err != nil || len(between) != 1 {
		t.Fatalf("ListMessagesBetweenMsgIDs limit = %+v, %v", between, err)
	}
	if got, err := repo.ListMessagesBetweenMsgIDs(ctx, "c1", "nope", "m1", 0); err != nil || got != nil {
		t.Fatalf("缺 from = %+v, %v", got, err)
	}
	if got, err := repo.ListMessagesBetweenMsgIDs(ctx, "c1", "m1", "nope", 0); err != nil || got != nil {
		t.Fatalf("缺 to = %+v, %v", got, err)
	}

	since, err := repo.GetMessagesSince(ctx, "c1", base.Add(time.Minute), 0)
	if err != nil || len(since) != 2 || since[0].ID != "m2" {
		t.Fatalf("GetMessagesSince = %+v, %v", since, err)
	}
	userMsgs, err := repo.ListRecentUserMessages(ctx, "c1", 10)
	if err != nil || len(userMsgs) != 2 || userMsgs[0].ID != "m5" || userMsgs[1].ID != "m1" {
		t.Fatalf("ListRecentUserMessages = %+v, %v", userMsgs, err)
	}
	contents, err := repo.ListRecentUserMessageContents(ctx, "c1", 10)
	if err != nil || len(contents) != 2 || contents[0] != "别人的" {
		t.Fatalf("ListRecentUserMessageContents = %v, %v", contents, err)
	}
	before, err := repo.ListUserMessagesBefore(ctx, "c1", base.Add(time.Minute), 0)
	if err != nil || len(before) != 1 || before[0].ID != "m1" {
		t.Fatalf("ListUserMessagesBefore = %+v, %v", before, err)
	}

	after, beforeTime := base.Add(-time.Hour), base.Add(3*time.Minute)
	searched, more, err := repo.SearchMessagesByTimeCursor(ctx, "u1", "", "c1", &after, &beforeTime, nil, "asc", 10)
	if err != nil || len(searched) != 2 || more || searched[0].ID != "m1" {
		t.Fatalf("SearchMessagesByTimeCursor asc = %+v more=%v, %v", searched, more, err)
	}
	cursor := searched[1].CreatedAt
	searched, more, err = repo.SearchMessagesByTimeCursor(ctx, "u1", "", "", nil, nil, &cursor, "desc", 1)
	if err != nil || len(searched) != 1 || more {
		t.Fatalf("SearchMessagesByTimeCursor cursor = %+v more=%v, %v", searched, more, err)
	}

	if got, err := repo.GetByIDs(ctx, nil, "u1"); err != nil || got != nil {
		t.Fatalf("空 GetByIDs = %+v, %v", got, err)
	}
	byIDs, err := repo.GetByIDs(ctx, []string{"m1", "m4", "m5"}, "u1")
	if err != nil || len(byIDs) != 2 || byIDs[0].ID != "m1" || byIDs[1].ID != "m4" {
		t.Fatalf("GetByIDs = %+v, %v", byIDs, err)
	}
}
