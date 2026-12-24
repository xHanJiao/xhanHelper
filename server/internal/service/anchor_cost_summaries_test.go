package service

import (
	"context"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
)

func TestAnchorCostSummaries_MatchesAnchorCost(t *testing.T) {
	db := newCostTestDB(t)
	repo := NewLlmCostRepo(db)
	segs, err := NormalizePeakSegments("09:00-11:00")
	if err != nil {
		t.Fatal(err)
	}
	prices := []model.LlmModelPrice{
		{Model: "flash", EffectiveDate: "2026-08-12", PeakSegments: segs,
			PriceHit: 2, PriceMiss: 4, PriceOutput: 6, PriceHitOff: 1, PriceMissOff: 2, PriceOutputOff: 3},
		{Model: "flash", EffectiveDate: "2026-08-01", PeakSegments: segs,
			PriceHit: 1, PriceMiss: 2, PriceOutput: 3, PriceHitOff: 0.5, PriceMissOff: 1, PriceOutputOff: 1.5},
	}
	mon10 := time.Date(2026, 8, 10, 10, 0, 0, 0, config.BJ)
	rows := []model.LlmCostDetail{
		{Date: "2026-08-10", UserID: "u1", AnchorMsgID: "m1", Category: "main_chat", SubCategory: "re_act_loop", Model: "flash",
			CreatedAt: mon10, PromptCacheHitTokens: 1_000_000, PromptTokens: 1_000_000, TotalTokens: 1_000_000},
		{Date: "2026-08-12", UserID: "u1", AnchorMsgID: "m1", Category: "main_chat", SubCategory: "verify", Model: "flash",
			CreatedAt: time.Date(2026, 8, 12, 2, 0, 0, 0, config.BJ), PromptCacheHitTokens: 1_000_000, PromptTokens: 1_000_000, TotalTokens: 1_000_000},
		{Date: "2026-08-10", UserID: "u1", AnchorMsgID: "m1", Category: "main_chat", SubCategory: "verify", Model: "ghost",
			CreatedAt: mon10, PromptCacheHitTokens: 100, PromptTokens: 100, TotalTokens: 100},
		{Date: "2026-08-10", UserID: "u1", AnchorMsgID: "m1", Category: "main_chat", SubCategory: "verify", Model: "ghost2",
			CreatedAt: mon10},
		// 用户 ID 为空 / 不一致行：AnchorCost 与摘要都只按 anchor_msg_id 取，口径保持一致
		{Date: "2026-08-10", UserID: "", AnchorMsgID: "m1", Category: "main_chat", SubCategory: "re_act_loop", Model: "flash",
			CreatedAt: mon10, PromptCacheHitTokens: 1_000_000, PromptTokens: 1_000_000, TotalTokens: 1_000_000},
		// 只有未定价模型
		{Date: "2026-08-10", UserID: "u1", AnchorMsgID: "m-unpriced", Category: "tool", SubCategory: "reminder_gen", Model: "ghost",
			CreatedAt: mon10, PromptCacheHitTokens: 100, PromptTokens: 100, TotalTokens: 100},
		// 零 token 行不产生条目
		{Date: "2026-08-10", UserID: "u1", AnchorMsgID: "m-zero", Category: "main_chat", SubCategory: "re_act_loop", Model: "ghost",
			CreatedAt: mon10},
		// 其它锚点不应混入
		{Date: "2026-08-10", UserID: "u1", AnchorMsgID: "m2", Category: "main_chat", SubCategory: "re_act_loop", Model: "flash",
			CreatedAt: mon10, PromptCacheHitTokens: 2_000_000, PromptTokens: 2_000_000, TotalTokens: 2_000_000},
	}
	for i := range rows {
		if err := db.Create(&rows[i]).Error; err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}

	got, err := repo.AnchorCostSummaries(context.Background(), []string{"m1", "m-unpriced", "m-zero", "m-old"}, prices)
	if err != nil {
		t.Fatalf("AnchorCostSummaries: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("summaries = %+v, want m1 + m-unpriced", got)
	}
	full, err := repo.AnchorCost(context.Background(), "m1", prices)
	if err != nil {
		t.Fatal(err)
	}
	s1 := got["m1"]
	if s1.Calls != full.Calls || absFloat(s1.Total-full.Total) > 1e-9 {
		t.Errorf("summary m1 = %+v, AnchorCost = %+v", s1, full)
	}
	if len(s1.UnpricedModels) != 1 || s1.UnpricedModels[0] != "ghost" {
		t.Errorf("m1 unpriced = %v, want [ghost]", s1.UnpricedModels)
	}
	if s1.Calls != 3 || absFloat(s1.Total-3.0) > 1e-9 {
		t.Errorf("m1 = %+v, want calls=3 total=3", s1)
	}
	su := got["m-unpriced"]
	if su.Calls != 0 || su.Total != 0 || len(su.UnpricedModels) != 1 || su.UnpricedModels[0] != "ghost" {
		t.Errorf("m-unpriced = %+v", su)
	}
	if _, ok := got["m-zero"]; ok {
		t.Errorf("zero-token anchor should be omitted")
	}
	if _, ok := got["m-old"]; ok {
		t.Errorf("old anchor without rows should be omitted")
	}

	empty, err := repo.AnchorCostSummaries(context.Background(), nil, prices)
	if err != nil || empty == nil || len(empty) != 0 {
		t.Fatalf("empty ids = %#v, err=%v; want non-nil empty map", empty, err)
	}
}

func TestAnchorCostSummaries_ScanErrorWrapped(t *testing.T) {
	db := newCostTestDB(t)
	repo := NewLlmCostRepo(db)
	if err := db.Migrator().DropTable(&model.LlmCostDetail{}); err != nil {
		t.Fatal(err)
	}
	_, err := repo.AnchorCostSummaries(context.Background(), []string{"m1"}, nil)
	if err == nil || !strings.Contains(err.Error(), "anchor cost summaries:") {
		t.Fatalf("err = %v, want wrapped", err)
	}
}
