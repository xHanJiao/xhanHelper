package service

import (
	"bytes"
	"context"
	"log"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
)

func TestAnchorCost_EmptyAndNoRows(t *testing.T) {
	db := newCostTestDB(t)
	repo := NewLlmCostRepo(db)

	for _, anchor := range []string{"", "msg-none"} {
		res, err := repo.AnchorCost(context.Background(), anchor, nil)
		if err != nil {
			t.Fatalf("AnchorCost(%q): %v", anchor, err)
		}
		if res == nil {
			t.Fatalf("AnchorCost(%q) returned nil", anchor)
		}
		if res.Total != 0 || res.Calls != 0 {
			t.Errorf("AnchorCost(%q) = %+v, want zero", anchor, res)
		}
		if res.Groups == nil || len(res.Groups) != 0 {
			t.Errorf("AnchorCost(%q) Groups should be non-nil empty: %#v", anchor, res.Groups)
		}
		if res.UnpricedModels == nil || len(res.UnpricedModels) != 0 {
			t.Errorf("AnchorCost(%q) UnpricedModels should be non-nil empty: %#v", anchor, res.UnpricedModels)
		}
	}
}

func TestAnchorCost_AggregationAndPricing(t *testing.T) {
	db := newCostTestDB(t)
	repo := NewLlmCostRepo(db)

	segs, err := NormalizePeakSegments("09:00-11:00")
	if err != nil {
		t.Fatal(err)
	}
	// 乱序传入：验证内部按模型分组 + effective_date 升序（08-01 生效价与 08-12 调价）
	prices := []model.LlmModelPrice{
		{Model: "flash", EffectiveDate: "2026-08-12", PeakSegments: segs,
			PriceHit: 2, PriceMiss: 4, PriceOutput: 6, PriceHitOff: 1, PriceMissOff: 2, PriceOutputOff: 3},
		{Model: "pro", EffectiveDate: "2026-08-01", PeakSegments: segs, WeekendAllOff: true,
			PriceHit: 1, PriceMiss: 1, PriceOutput: 1, PriceHitOff: 0.1, PriceMissOff: 0.1, PriceOutputOff: 0.1},
		{Model: "flash", EffectiveDate: "2026-08-01", PeakSegments: segs,
			PriceHit: 1, PriceMiss: 2, PriceOutput: 3, PriceHitOff: 0.5, PriceMissOff: 1, PriceOutputOff: 1.5},
	}

	mk := func(anchor, date, modelName, cat, sub, conv, meta string, at time.Time, hit, miss, output int64) model.LlmCostDetail {
		return model.LlmCostDetail{
			Date: date, UserID: "u1", AnchorMsgID: anchor, Category: cat, SubCategory: sub, ConvID: conv,
			Model: modelName, CreatedAt: at, MetaJSON: meta,
			PromptCacheHitTokens: hit, PromptCacheMissTokens: miss, CompletionTokens: output,
			PromptTokens: hit + miss, TotalTokens: hit + miss + output, Status: "ok",
		}
	}
	mon10 := time.Date(2026, 8, 10, 10, 0, 0, 0, config.BJ) // 周一峰段
	rows := []model.LlmCostDetail{
		// Group A main_chat/re_act_loop/conv-main：2.75 + 3.0 + 1.0 = 6.75, calls 3
		mk("m1", "2026-08-10", "flash", "main_chat", "re_act_loop", "conv-main", "", mon10, 1_000_000, 500_000, 250_000),
		mk("m1", "2026-08-10", "flash", "main_chat", "re_act_loop", "conv-main", "", mon10, 0, 0, 1_000_000),
		mk("m1", "2026-08-12", "flash", "main_chat", "re_act_loop", "conv-main", "", time.Date(2026, 8, 12, 2, 0, 0, 0, config.BJ), 1_000_000, 0, 0),
		// Group B main_chat/sub_agent_run/sub-conv-1：周末 WeekendAllOff → 谷价；同秒两行 description 取首行
		mk("m1", "2026-08-15", "pro", "main_chat", "sub_agent_run", "sub-conv-1", `{"description":"查资料"}`, time.Date(2026, 8, 15, 10, 0, 0, 0, config.BJ), 1_000_000, 0, 0),
		mk("m1", "2026-08-15", "pro", "main_chat", "sub_agent_run", "sub-conv-1", `{"description":"第二个"}`, time.Date(2026, 8, 15, 10, 0, 0, 0, config.BJ), 0, 0, 1_000_000),
		// Group E1/E2 tie cost 0.3：排序按 (category, sub_category, conv_id) 字典序 → title 在 verify 前
		mk("m1", "2026-08-11", "flash", "main_chat", "verify", "conv-x", "", time.Date(2026, 8, 11, 2, 0, 0, 0, config.BJ), 600_000, 0, 0),
		mk("m1", "2026-08-11", "flash", "main_chat", "title", "conv-x", "", time.Date(2026, 8, 11, 2, 0, 0, 0, config.BJ), 600_000, 0, 0),
		// 未定价模型：不计 Calls/金额，进 unpriced_models
		mk("m1", "2026-08-11", "ghost", "tool", "reminder_gen", "", "", time.Date(2026, 8, 11, 2, 0, 0, 0, config.BJ), 1_000_000, 0, 0),
		// 零 token 行（即便模型未定价也不污染 unpriced）
		mk("m1", "2026-08-11", "ghost2", "main_chat", "verify", "conv-x", "", time.Date(2026, 8, 11, 2, 0, 0, 0, config.BJ), 0, 0, 0),
		// 其它锚点行：不得计入
		mk("m2", "2026-08-10", "flash", "main_chat", "re_act_loop", "conv-main", "", mon10, 5_000_000, 0, 0),
	}
	for i := range rows {
		if err := db.Create(&rows[i]).Error; err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}

	res, err := repo.AnchorCost(context.Background(), "m1", prices)
	if err != nil {
		t.Fatalf("AnchorCost: %v", err)
	}
	const wantTotal = 6.75 + 0.2 + 0.6
	if absFloat(res.Total-wantTotal) > 1e-9 {
		t.Errorf("Total = %v, want %v", res.Total, wantTotal)
	}
	if res.Calls != 7 {
		t.Errorf("Calls = %d, want 7", res.Calls)
	}
	if len(res.UnpricedModels) != 1 || res.UnpricedModels[0] != "ghost" {
		t.Errorf("UnpricedModels = %v, want [ghost]", res.UnpricedModels)
	}
	if len(res.Groups) != 4 {
		t.Fatalf("Groups len = %d, want 4: %+v", len(res.Groups), res.Groups)
	}
	// 期望顺序：A(6.75), title(0.3), verify(0.3), B(0.2)
	wantOrder := []struct {
		sub  string
		conv string
		call int64
		cost float64
		desc string
	}{
		{"re_act_loop", "conv-main", 3, 6.75, ""},
		{"title", "conv-x", 1, 0.3, ""},
		{"verify", "conv-x", 1, 0.3, ""},
		{"sub_agent_run", "sub-conv-1", 2, 0.2, "查资料"},
	}
	for i, w := range wantOrder {
		g := res.Groups[i]
		if g.Category != "main_chat" || g.SubCategory != w.sub || g.ConvID != w.conv {
			t.Errorf("Groups[%d] key = %+v, want sub=%s conv=%s", i, g, w.sub, w.conv)
		}
		if g.Calls != w.call || absFloat(g.Cost-w.cost) > 1e-9 {
			t.Errorf("Groups[%d] = calls=%d cost=%v, want %d %v", i, g.Calls, g.Cost, w.call, w.cost)
		}
		if g.Description != w.desc {
			t.Errorf("Groups[%d] Description = %q, want %q", i, g.Description, w.desc)
		}
	}
}

func TestAnchorCost_AllUnpricedAndMetaDegrade(t *testing.T) {
	db := newCostTestDB(t)
	repo := NewLlmCostRepo(db)
	at := time.Date(2026, 8, 10, 10, 0, 0, 0, config.BJ)
	rows := []model.LlmCostDetail{
		{Date: "2026-08-10", AnchorMsgID: "m-allunpriced", Category: "main_chat", SubCategory: "re_act_loop", Model: "ghost", CreatedAt: at, PromptTokens: 100, PromptCacheHitTokens: 100, TotalTokens: 100},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	res, err := repo.AnchorCost(context.Background(), "m-allunpriced", nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Total != 0 || res.Calls != 0 {
		t.Errorf("全未定价应 calls=0 total=0: %+v", res)
	}
	if len(res.UnpricedModels) != 1 || res.UnpricedModels[0] != "ghost" {
		t.Errorf("UnpricedModels = %v", res.UnpricedModels)
	}

	// meta_json 非法：只降级 description（一次 AnchorCost 最多一条汇总日志）
	bad := []model.LlmCostDetail{
		{Date: "2026-08-10", AnchorMsgID: "m-badmeta", Category: "main_chat", SubCategory: "sub_agent_run", ConvID: "c1", Model: "flash", CreatedAt: at, MetaJSON: "{bad", PromptCacheHitTokens: 1_000_000, PromptTokens: 1_000_000, TotalTokens: 1_000_000},
		{Date: "2026-08-10", AnchorMsgID: "m-badmeta", Category: "main_chat", SubCategory: "sub_agent_run", ConvID: "c1", Model: "flash", CreatedAt: at.Add(time.Second), MetaJSON: "{also-bad", PromptCacheHitTokens: 1_000_000, PromptTokens: 1_000_000, TotalTokens: 1_000_000},
		{Date: "2026-08-10", AnchorMsgID: "m-badmeta", Category: "main_chat", SubCategory: "sub_agent_run", ConvID: "c1", Model: "flash", CreatedAt: at.Add(2 * time.Second), MetaJSON: `{"description":"兜底描述"}`, PromptCacheHitTokens: 1_000_000, PromptTokens: 1_000_000, TotalTokens: 1_000_000},
	}
	if err := db.Create(&bad).Error; err != nil {
		t.Fatal(err)
	}
	prices := []model.LlmModelPrice{{Model: "flash", EffectiveDate: "2026-08-01", PeakSegments: "", PriceHit: 1, PriceHitOff: 1}}

	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)

	res, err = repo.AnchorCost(context.Background(), "m-badmeta", prices)
	if err != nil {
		t.Fatal(err)
	}
	if res.Calls != 3 || absFloat(res.Total-3) > 1e-9 {
		t.Errorf("坏 meta 不应影响金额/调用数: %+v", res)
	}
	if len(res.Groups) != 1 || res.Groups[0].Description != "兜底描述" {
		t.Errorf("description 应跳过坏行取首个非空: %+v", res.Groups)
	}
	// 只打印一次汇总日志（含 count=2）
	out := buf.String()
	if strings.Count(out, "meta_json parse failed") != 1 {
		t.Errorf("应只打一条汇总日志，got: %s", out)
	}
	if !strings.Contains(out, "2 rows") {
		t.Errorf("日志应汇总坏行数: %s", out)
	}
}

func TestAnchorCost_NullableMetaAndConvColumns(t *testing.T) {
	db := newCostTestDB(t)
	repo := NewLlmCostRepo(db)
	at := time.Date(2026, 8, 10, 10, 0, 0, 0, config.BJ)
	row := model.LlmCostDetail{
		Date: "2026-08-10", AnchorMsgID: "m-null", Category: "main_chat", SubCategory: "sub_agent_run",
		ConvID: "c1", Model: "flash", CreatedAt: at, MetaJSON: `{"description":"会被置空"}`,
		PromptCacheHitTokens: 1_000_000, PromptTokens: 1_000_000, TotalTokens: 1_000_000,
	}
	if err := db.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	// 历史/手工行可能 meta_json、conv_id 为 NULL：查询应降级而非整条失败
	if err := db.Exec("UPDATE llm_cost_details SET meta_json = NULL, conv_id = NULL WHERE id = ?", row.ID).Error; err != nil {
		t.Fatal(err)
	}
	prices := []model.LlmModelPrice{{Model: "flash", EffectiveDate: "2026-08-01", PriceHit: 1, PriceHitOff: 1}}
	res, err := repo.AnchorCost(context.Background(), "m-null", prices)
	if err != nil {
		t.Fatalf("NULL 列不应导致查询失败: %v", err)
	}
	if res.Calls != 1 || absFloat(res.Total-1) > 1e-9 {
		t.Errorf("NULL 列行应正常计价: %+v", res)
	}
	if len(res.Groups) != 1 || res.Groups[0].ConvID != "" || res.Groups[0].Description != "" {
		t.Errorf("NULL 列应降级为空串: %+v", res.Groups)
	}
}

func TestAnchorCost_TieBreakOrder(t *testing.T) {
	db := newCostTestDB(t)
	repo := NewLlmCostRepo(db)
	at := time.Date(2026, 8, 10, 10, 0, 0, 0, config.BJ)
	rows := []model.LlmCostDetail{
		{Date: "2026-08-10", AnchorMsgID: "m-tie", Category: "tool", SubCategory: "reminder_gen", ConvID: "b", Model: "flash", CreatedAt: at,
			PromptCacheHitTokens: 100_000, PromptTokens: 100_000, TotalTokens: 100_000},
		{Date: "2026-08-10", AnchorMsgID: "m-tie", Category: "main_chat", SubCategory: "verify", ConvID: "z", Model: "flash", CreatedAt: at,
			PromptCacheHitTokens: 100_000, PromptTokens: 100_000, TotalTokens: 100_000},
		{Date: "2026-08-10", AnchorMsgID: "m-tie", Category: "main_chat", SubCategory: "verify", ConvID: "a", Model: "flash", CreatedAt: at,
			PromptCacheHitTokens: 100_000, PromptTokens: 100_000, TotalTokens: 100_000},
		{Date: "2026-08-10", AnchorMsgID: "m-tie", Category: "main_chat", SubCategory: "re_act_loop", ConvID: "m", Model: "flash", CreatedAt: at,
			PromptCacheHitTokens: 100_000, PromptTokens: 100_000, TotalTokens: 100_000},
	}
	if err := db.Create(&rows).Error; err != nil {
		t.Fatal(err)
	}
	prices := []model.LlmModelPrice{{Model: "flash", EffectiveDate: "2026-08-01", PriceHit: 1, PriceHitOff: 1}}
	res, err := repo.AnchorCost(context.Background(), "m-tie", prices)
	if err != nil {
		t.Fatal(err)
	}
	want := []struct{ cat, sub, conv string }{
		{"main_chat", "re_act_loop", "m"},
		{"main_chat", "verify", "a"},
		{"main_chat", "verify", "z"},
		{"tool", "reminder_gen", "b"},
	}
	if len(res.Groups) != len(want) {
		t.Fatalf("Groups len = %d, want %d: %+v", len(res.Groups), len(want), res.Groups)
	}
	for i, w := range want {
		g := res.Groups[i]
		if g.Category != w.cat || g.SubCategory != w.sub || g.ConvID != w.conv {
			t.Errorf("Groups[%d] = (%s,%s,%s), want (%s,%s,%s)", i, g.Category, g.SubCategory, g.ConvID, w.cat, w.sub, w.conv)
		}
	}
}

func TestAnchorCost_ScanErrorWrapped(t *testing.T) {
	db := newCostTestDB(t)
	repo := NewLlmCostRepo(db)
	if err := db.Migrator().DropTable(&model.LlmCostDetail{}); err != nil {
		t.Fatal(err)
	}
	_, err := repo.AnchorCost(context.Background(), "m-any", nil)
	if err == nil || !strings.Contains(err.Error(), "anchor cost:") {
		t.Fatalf("err = %v, want wrapped with 'anchor cost:'", err)
	}
}
