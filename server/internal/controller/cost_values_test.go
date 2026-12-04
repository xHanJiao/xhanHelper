package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// 关键返回值断言：避免 Stats/Summary 等只验证 200、不钉金额与 token 合计。
func TestCostHandler_Values(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.LlmCostDetail{}, &model.LlmModelPrice{})
	costRepo := service.NewLlmCostRepo(db)
	priceRepo := service.NewLlmPriceRepo(db)
	h := &CostHandler{repo: costRepo, priceRepo: priceRepo}
	ctx := context.Background()
	today := time.Now().Format("2006-01-02")
	yesterday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	rows := []model.LlmCostDetail{
		{Date: "2026-12-01", UserID: "u1", Category: "main_chat", SubCategory: "react", Model: "flash", ConvID: "c1", PromptTokens: 10, PromptCacheHitTokens: 5, PromptCacheMissTokens: 5, CompletionTokens: 2, TotalTokens: 12},
		{Date: "2026-12-01", UserID: "u2", Category: "post_chat", SubCategory: "summary", Model: "pro", PromptTokens: 20, CompletionTokens: 3, TotalTokens: 23},
		{Date: today, UserID: "u1", Category: "main_chat", SubCategory: "react", Model: "flash", PromptTokens: 7, TotalTokens: 7},
		{Date: yesterday, UserID: "u1", Category: "main_chat", SubCategory: "react", Model: "flash", PromptTokens: 5, TotalTokens: 5},
	}
	for i := range rows {
		if err := costRepo.Insert(ctx, &rows[i]); err != nil {
			t.Fatal(err)
		}
	}
	if err := priceRepo.Save(ctx, &model.LlmModelPrice{Model: "flash", EffectiveDate: "2026-01-01", PriceHit: 1, PriceMiss: 2, PriceOutput: 3, PriceHitOff: 1, PriceMissOff: 2, PriceOutputOff: 3}); err != nil {
		t.Fatal(err)
	}

	get := func(url string, fn func(*gin.Context)) map[string]json.RawMessage {
		t.Helper()
		c, w := newCtrlContext(http.MethodGet, url, "", nil)
		fn(c)
		if w.Code != http.StatusOK {
			t.Fatalf("%s = %d %s", url, w.Code, w.Body.String())
		}
		var body struct {
			Data json.RawMessage `json:"data"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s decode: %v", url, err)
		}
		var out map[string]json.RawMessage
		if err := json.Unmarshal(body.Data, &out); err != nil {
			t.Fatalf("%s data decode: %v", url, err)
		}
		return out
	}

	stats := get("/api/admin/cost/stats?group_by=date&start=2026-12-01&end=2026-12-02&user_id=u1", h.Stats)
	var total struct {
		TotalTokens int64 `json:"total_tokens"`
		CallCount   int64 `json:"call_count"`
		CacheHit    int64 `json:"prompt_cache_hit"`
	}
	if err := json.Unmarshal(stats["total"], &total); err != nil {
		t.Fatal(err)
	}
	if total.TotalTokens != 12 || total.CallCount != 1 || total.CacheHit != 5 {
		t.Fatalf("Stats total = %+v", total)
	}
	var groups []struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(stats["groups"], &groups); err != nil || len(groups) != 1 || groups[0].Key != "2026-12-01" {
		t.Fatalf("Stats groups = %+v, %v", groups, err)
	}

	summary := get("/api/admin/cost/summary?user_id=u1", h.Summary)
	for key, want := range map[string]int64{"today": 7, "yesterday": 5} {
		var bucket struct {
			TotalTokens int64 `json:"total_tokens"`
		}
		if err := json.Unmarshal(summary[key], &bucket); err != nil || bucket.TotalTokens != want {
			t.Fatalf("Summary %s = %+v, %v (want %d)", key, bucket, err, want)
		}
	}

	details := get("/api/admin/cost/details?page=1&page_size=10", h.Details)
	var detailTotal int64
	var detailRows []json.RawMessage
	if err := json.Unmarshal(details["total"], &detailTotal); err != nil || detailTotal != 4 {
		t.Fatalf("Details total = %d, %v", detailTotal, err)
	}
	if err := json.Unmarshal(details["rows"], &detailRows); err != nil || len(detailRows) != 4 {
		t.Fatalf("Details rows = %d, %v", len(detailRows), err)
	}

	c, w := newCtrlContext(http.MethodGet, "/api/admin/cost/models", "", nil)
	h.Models(c)
	var modelResp struct {
		Data []string `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &modelResp); err != nil || len(modelResp.Data) != 2 || modelResp.Data[0] != "flash" || modelResp.Data[1] != "pro" {
		t.Fatalf("Models = %+v, %v", modelResp.Data, err)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/admin/cost/users", "", nil)
	h.Users(c)
	var userResp struct {
		Data []service.UserCostSummary `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &userResp); err != nil || len(userResp.Data) != 2 {
		t.Fatalf("Users = %+v, %v", userResp.Data, err)
	}

	expense := get("/api/admin/cost/expense?start=2026-12-01&end=2026-12-02", h.Expense)
	var expenseTotal float64
	var days []json.RawMessage
	if err := json.Unmarshal(expense["total"], &expenseTotal); err != nil || expenseTotal <= 0 {
		t.Fatalf("Expense total = %v, %v", expenseTotal, err)
	}
	if err := json.Unmarshal(expense["days"], &days); err != nil || len(days) != 1 {
		t.Fatalf("Expense days = %d, %v", len(days), err)
	}

	hourly := get("/api/admin/cost/hourly?date=2026-12-01", h.Hourly)
	var hours []json.RawMessage
	if err := json.Unmarshal(hourly["hours"], &hours); err != nil || len(hours) != 24 {
		t.Fatalf("Hourly hours = %d, %v", len(hours), err)
	}

	c, w = newCtrlContext(http.MethodGet, "/api/admin/cost/prices", "", nil)
	h.Prices(c)
	var priceResp struct {
		Data []model.LlmModelPrice `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &priceResp); err != nil || len(priceResp.Data) != 1 {
		t.Fatalf("Prices = %+v, %v", priceResp.Data, err)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/admin/cost/categories", "", nil)
	h.Categories(c)
	var catResp struct {
		Data []string `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &catResp); err != nil || len(catResp.Data) != 5 {
		t.Fatalf("Categories = %+v, %v", catResp.Data, err)
	}
}
