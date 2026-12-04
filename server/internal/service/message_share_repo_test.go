package service

import (
	"context"
	"testing"
	"time"

	"xhan-helper/internal/model"
)

func TestMessageShareRepo(t *testing.T) {
	db := newSvcTestDB(t, &model.Message{}, &model.MessageShare{})
	ctx := context.Background()
	msgRepo := NewMessageRepo(db)
	repo := NewMessageShareRepo(db, msgRepo)

	base := time.Date(2026, 12, 2, 9, 0, 0, 0, time.UTC)
	msgs := []model.Message{
		{ID: "u1", UserID: "owner", ConversationID: "c1", Role: "user", Content: "问题一", Status: model.MsgStatusNormal, CreatedAt: base},
		{ID: "a1", UserID: "owner", ConversationID: "c1", Role: "assistant", Content: "回答一", Status: model.MsgStatusNormal, CreatedAt: base.Add(time.Second)},
		{ID: "tool1", UserID: "owner", ConversationID: "c1", Role: "tool", Content: "工具结果", Status: model.MsgStatusNormal, CreatedAt: base.Add(2 * time.Second)},
		{ID: "hidden", UserID: "owner", ConversationID: "c1", Role: "assistant", Content: "内部消息", IsInternal: true, Status: model.MsgStatusNormal, CreatedAt: base.Add(3 * time.Second)},
		{ID: "u2", UserID: "owner", ConversationID: "c1", Role: "user", Content: "问题二", Status: model.MsgStatusNormal, CreatedAt: base.Add(4 * time.Second)},
		{ID: "a2", UserID: "owner", ConversationID: "c1", Role: "assistant", Content: "回答二", Status: model.MsgStatusNormal, CreatedAt: base.Add(5 * time.Second)},
		{ID: "deleted", UserID: "owner", ConversationID: "c1", Role: "assistant", Content: "已删", Status: model.MsgStatusDeleted, CreatedAt: base.Add(6 * time.Second)},
	}
	for i := range msgs {
		if err := msgRepo.Create(ctx, &msgs[i]); err != nil {
			t.Fatalf("seed msg %d: %v", i, err)
		}
	}

	if _, err := repo.Create(ctx, "c1", "stranger", []string{"u1"}); err == nil {
		t.Fatal("非本人消息应拒绝分享")
	}
	if _, err := repo.Create(ctx, "c1", "owner", []string{"a1"}); err == nil {
		t.Fatal("非 user 消息应拒绝分享")
	}

	share, err := repo.Create(ctx, "c1", "owner", []string{"u1", "u2"})
	if err != nil {
		t.Fatalf("Create: %v", err)
	}
	views, err := repo.GetMessagesByToken(ctx, share.Token)
	if err != nil {
		t.Fatalf("GetMessagesByToken: %v", err)
	}
	if len(views) != 4 || views[0].ID != "u1" || views[1].ID != "a1" || views[2].ID != "u2" || views[3].ID != "a2" {
		t.Fatalf("分享视图 = %+v (应过滤 tool/internal/deleted)", views)
	}

	// 单轮分享：另一条会话里只有一个 user，验证 tool/internal 被过滤。
	oneRound := []model.Message{
		{ID: "u3", UserID: "owner", ConversationID: "c2", Role: "user", Content: "单轮问题", Status: model.MsgStatusNormal, CreatedAt: base},
		{ID: "a3", UserID: "owner", ConversationID: "c2", Role: "assistant", Content: "单轮回答", Status: model.MsgStatusNormal, CreatedAt: base.Add(time.Second)},
		{ID: "tool3", UserID: "owner", ConversationID: "c2", Role: "tool", Content: "工具结果", Status: model.MsgStatusNormal, CreatedAt: base.Add(2 * time.Second)},
		{ID: "hidden3", UserID: "owner", ConversationID: "c2", Role: "assistant", Content: "内部消息", IsInternal: true, Status: model.MsgStatusNormal, CreatedAt: base.Add(3 * time.Second)},
	}
	for i := range oneRound {
		if err := msgRepo.Create(ctx, &oneRound[i]); err != nil {
			t.Fatalf("seed 单轮 %d: %v", i, err)
		}
	}
	single, err := repo.Create(ctx, "c2", "owner", []string{"u3"})
	if err != nil {
		t.Fatalf("Create 单轮: %v", err)
	}
	views, err = repo.GetMessagesByToken(ctx, single.Token)
	if err != nil || len(views) != 2 || views[0].ID != "u3" || views[1].ID != "a3" {
		t.Fatalf("单轮分享视图 = %+v, %v", views, err)
	}

	repo.IncrementVisitCount(ctx, share.Token)
	visit, _ := repo.GetByToken(ctx, share.Token)
	if visit.VisitCount != 1 {
		t.Fatalf("VisitCount = %d", visit.VisitCount)
	}

	if _, err := repo.GetByToken(ctx, "no-token"); err == nil {
		t.Fatal("不存在的 token 应报错")
	}

	broken := &model.MessageShare{ID: "s-bad", Token: "bad-token", ConversationID: "c1", MessageIDs: "not-json", CreatedBy: "owner"}
	if err := db.Create(broken).Error; err != nil {
		t.Fatal(err)
	}
	if _, err := repo.GetMessagesByToken(ctx, "bad-token"); err == nil {
		t.Fatal("非法 message_ids 应报错")
	}

	empty := &model.MessageShare{ID: "s-empty", Token: "empty-token", ConversationID: "c1", MessageIDs: "[]", CreatedBy: "owner"}
	if err := db.Create(empty).Error; err != nil {
		t.Fatal(err)
	}
	views, err = repo.GetMessagesByToken(ctx, "empty-token")
	if err != nil || len(views) != 0 {
		t.Fatalf("空分享 = %+v, %v", views, err)
	}
}
