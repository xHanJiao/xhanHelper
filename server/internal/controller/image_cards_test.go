package controller

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestAttachImageCards(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "img.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.ImageAsset{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	repo := service.NewImageAssetRepo(db)
	assets := []model.ImageAsset{
		{ID: "a", UserID: "u1", Ext: "jpg", Mime: "image/jpeg", Bytes: 10, Source: model.ImageSourceGenerated, Visibility: model.ImageVisibilityPrivate, Description: "雪夜小屋，暖黄灯光"},
		{ID: "b", UserID: "u1", Ext: "jpg", Mime: "image/jpeg", Bytes: 20, Source: model.ImageSourceGenerated, Visibility: model.ImageVisibilityPrivate},
		// 同 id 属于别人：越权必须回 unavailable，不能展开
		{ID: "other", UserID: "u2", Ext: "jpg", Mime: "image/jpeg", Bytes: 30, Source: model.ImageSourceGenerated, Visibility: model.ImageVisibilityPrivate},
	}
	if err := db.Create(&assets).Error; err != nil {
		t.Fatalf("seed assets: %v", err)
	}

	refs := []model.ImageCardRef{
		{ID: "b", Width: 1024, Height: 1024, Ratio: "1:1", Resolution: "1K"},
		{ID: "missing", Width: 800, Height: 1424, Ratio: "9:16", Resolution: "2K"},
		{ID: "a", Width: 1024, Height: 1280, Ratio: "4:5", Resolution: "1K"},
		{ID: "other", Width: 1024, Height: 1024, Ratio: "1:1", Resolution: "1K"},
	}
	raw, _ := json.Marshal(refs)
	rawStr := string(raw)
	msgs := []model.Message{
		{ID: "m1", UserID: "u1", Role: "assistant", ImageCardsJSON: &rawStr},
		{ID: "m2", UserID: "u1", Role: "assistant", Content: "无卡片"},
	}

	attachImageCards(context.Background(), repo, msgs)
	if len(msgs[0].ImageCards) != 4 {
		t.Fatalf("cards = %d", len(msgs[0].ImageCards))
	}
	// 顺序必须跟消息里的引用一致，不能跟 IN 查询的返回顺序
	if msgs[0].ImageCards[0].ID != "b" || msgs[0].ImageCards[1].ID != "missing" || msgs[0].ImageCards[2].ID != "a" {
		t.Errorf("order = %+v", msgs[0].ImageCards)
	}
	if msgs[0].ImageCards[3].Available {
		t.Errorf("other user's image must not be available: %+v", msgs[0].ImageCards[3])
	}
	if !msgs[0].ImageCards[0].Available || msgs[0].ImageCards[0].Mime != "image/jpeg" || msgs[0].ImageCards[0].Bytes != 20 {
		t.Errorf("available card = %+v", msgs[0].ImageCards[0])
	}
	// 卡面提示词：生成图的描述就是当时的 prompt；缺失/越权的卡没有。
	if msgs[0].ImageCards[2].Prompt != "雪夜小屋，暖黄灯光" {
		t.Errorf("prompt = %q", msgs[0].ImageCards[2].Prompt)
	}
	if msgs[0].ImageCards[0].Prompt != "" || msgs[0].ImageCards[3].Prompt != "" {
		t.Errorf("unexpected prompt: %+v / %+v", msgs[0].ImageCards[0], msgs[0].ImageCards[3])
	}
	missing := msgs[0].ImageCards[1]
	if missing.Available {
		t.Errorf("missing card should not be available: %+v", missing)
	}
	if missing.Ratio != "9:16" || missing.Resolution != "2K" {
		t.Errorf("missing card should keep ref metadata: %+v", missing)
	}
	if len(msgs[1].ImageCards) != 0 {
		t.Errorf("message without refs got cards: %+v", msgs[1].ImageCards)
	}
}

func TestCleanMessagesKeepsAssistantWithImageCards(t *testing.T) {
	raw := `[{"id":"a","ratio":"4:5","resolution":"1K"}]`
	// 工具轮 + 最终回复会被 mergeConsecutiveAssistant 合成一条；卡片必须跟着合并没有丢。
	msgs := []model.Message{
		{ID: "u1", Role: "user", Content: "画一张"},
		{ID: "a1", Role: "assistant", Content: "", ImageCardsJSON: &raw},
		{ID: "a2", Role: "assistant", Content: ""},
		{ID: "a3", Role: "assistant", Content: "好了"},
	}
	got := cleanMessages(msgs)
	if len(got) != 2 {
		t.Fatalf("len = %d, want 2 (user + merged assistant): %+v", len(got), got)
	}
	if got[1].Content != "好了" {
		t.Errorf("merged content = %q", got[1].Content)
	}
	if got[1].ImageCardsJSON == nil || *got[1].ImageCardsJSON != raw {
		t.Errorf("image cards lost during merge: %+v", got[1].ImageCardsJSON)
	}
}

func TestCleanMessagesDropsEmptyAssistantWithoutCards(t *testing.T) {
	got := cleanMessages([]model.Message{
		{ID: "u1", Role: "user", Content: "hi"},
		{ID: "a1", Role: "assistant", Content: ""},
	})
	if len(got) != 1 || got[0].Role != "user" {
		t.Fatalf("empty assistant should be dropped: %+v", got)
	}
}
