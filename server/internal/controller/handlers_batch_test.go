package controller

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestCostHandler_All(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.LlmCostDetail{}, &model.LlmModelPrice{})
	costRepo := service.NewLlmCostRepo(db)
	priceRepo := service.NewLlmPriceRepo(db)
	h := &CostHandler{repo: costRepo, priceRepo: priceRepo}
	ctx := context.Background()
	for _, row := range []model.LlmCostDetail{
		{Date: "2026-12-01", UserID: "u1", Category: "main_chat", SubCategory: "react", Model: "flash", ConvID: "c1", PromptTokens: 10, PromptCacheHitTokens: 5, PromptCacheMissTokens: 5, CompletionTokens: 2, TotalTokens: 12},
		{Date: "2026-12-01", UserID: "u2", Category: "post_chat", SubCategory: "summary", Model: "pro", PromptTokens: 20, CompletionTokens: 3, TotalTokens: 23},
	} {
		if err := costRepo.Insert(ctx, &row); err != nil {
			t.Fatal(err)
		}
	}
	price := &model.LlmModelPrice{Model: "flash", EffectiveDate: "2026-01-01", PriceHit: 1, PriceMiss: 2, PriceOutput: 3, PriceHitOff: 1, PriceMissOff: 2, PriceOutputOff: 3}
	if err := priceRepo.Save(ctx, price); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name string
		fn   func(*gin.Context)
		url  string
		code int
	}{
		{"Stats 缺 group_by", h.Stats, "/api/admin/cost/stats", http.StatusBadRequest},
		{"Stats", h.Stats, "/api/admin/cost/stats?group_by=date&start=2026-12-01&end=2026-12-02&user_id=u1", http.StatusOK},
		{"Summary", h.Summary, "/api/admin/cost/summary?user_id=u1", http.StatusOK},
		{"Details", h.Details, "/api/admin/cost/details?page=1&page_size=10", http.StatusOK},
		{"Categories", h.Categories, "/api/admin/cost/categories", http.StatusOK},
		{"Users", h.Users, "/api/admin/cost/users?start=2026-12-01&end=2026-12-31", http.StatusOK},
		{"Models", h.Models, "/api/admin/cost/models", http.StatusOK},
		{"Expense", h.Expense, "/api/admin/cost/expense?start=2026-12-01&end=2026-12-02", http.StatusOK},
		{"Hourly 缺日期", h.Hourly, "/api/admin/cost/hourly", http.StatusBadRequest},
		{"Hourly", h.Hourly, "/api/admin/cost/hourly?date=2026-12-01", http.StatusOK},
		{"Prices", h.Prices, "/api/admin/cost/prices", http.StatusOK},
	}
	for _, tc := range cases {
		c, w := newCtrlContext(http.MethodGet, tc.url, "", nil)
		tc.fn(c)
		if w.Code != tc.code {
			t.Fatalf("%s = %d %s (want %d)", tc.name, w.Code, w.Body.String(), tc.code)
		}
	}

	c, w := newCtrlContext(http.MethodPost, "/api/admin/cost/prices", `{"model":"","effective_date":"2026-12-01"}`, nil)
	h.SavePrice(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("SavePrice 缺 model = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/admin/cost/prices", `{"model":"flash","effective_date":"bad"}`, nil)
	h.SavePrice(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("SavePrice 坏日期 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/admin/cost/prices", `{"model":"flash","effective_date":"2026-12-01","price_hit":-1}`, nil)
	h.SavePrice(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("SavePrice 负价 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/admin/cost/prices", `{"model":"flash","effective_date":"2026-12-01","price_hit":1,"price_miss":2,"price_output":3,"price_hit_off":1,"price_miss_off":2,"price_output_off":3,"peak_segments":"08:30-12:00"}`, nil)
	h.SavePrice(c)
	if w.Code != http.StatusOK {
		t.Fatalf("SavePrice = %d %s", w.Code, w.Body.String())
	}
	var saved struct {
		Data model.LlmModelPrice `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &saved); err != nil {
		t.Fatal(err)
	}

	c, w = newCtrlContext(http.MethodDelete, "/api/admin/cost/prices/bad", "", gin.Params{{Key: "id", Value: "bad"}})
	h.DeletePrice(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("DeletePrice 非法 id = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/admin/cost/prices/1", "", gin.Params{{Key: "id", Value: fmt.Sprint(saved.Data.ID)}})
	h.DeletePrice(c)
	if w.Code != http.StatusOK {
		t.Fatalf("DeletePrice = %d %s", w.Code, w.Body.String())
	}
	if !contains([]string{"a"}, "a") || min(2, 1) != 1 {
		t.Fatal("helper")
	}
}

func TestDocumentShareHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Document{}, &model.DocumentShare{})
	docRepo := service.NewDocumentRepo(db)
	repo := service.NewDocumentShareRepo(db, docRepo)
	h := NewDocumentShareHandler(repo)
	doc := &model.Document{ID: "d1", UserID: "u1", Title: "文档", Content: "正文", Tags: "Go", Audience: "internal", Status: model.DocumentStatusActive}
	if err := docRepo.Create(context.Background(), doc); err != nil {
		t.Fatal(err)
	}

	c, w := newCtrlContext(http.MethodPost, "/api/documents/d1/share", "", gin.Params{{Key: "id", Value: "d1"}})
	h.CreateShare(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "/s/") {
		t.Fatalf("CreateShare = %d %s", w.Code, w.Body.String())
	}
	var share struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &share); err != nil {
		t.Fatal(err)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/documents/d1/share", "", gin.Params{{Key: "id", Value: "d1"}})
	h.GetShare(c)
	if w.Code != http.StatusOK {
		t.Fatalf("GetShare = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/share/"+share.Data.Token, "", gin.Params{{Key: "token", Value: share.Data.Token}})
	h.ViewSharedDocument(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "正文") {
		t.Fatalf("ViewSharedDocument = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/share/nope", "", gin.Params{{Key: "token", Value: "nope"}})
	h.ViewSharedDocument(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("坏 token = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/documents/nope/share", "", gin.Params{{Key: "id", Value: "nope"}})
	h.CreateShare(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("文档不存在 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/documents/d1/share", "", gin.Params{{Key: "id", Value: "d1"}})
	NewDocumentShareHandler(service.NewDocumentShareRepo(db, docRepo)).GetShare(c)
	if w.Code != http.StatusOK {
		t.Fatalf("重复 GetShare = %d", w.Code)
	}

	// 30 天过期：过期后公开页与 owner 查询都按失效处理，重新分享生成新 token。
	oldToken := share.Data.Token
	if err := db.Model(&model.DocumentShare{}).Where("document_id = ?", "d1").
		Update("expires_at", time.Now().Add(-time.Minute)).Error; err != nil {
		t.Fatalf("backdate share expiry: %v", err)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/share/"+oldToken, "", gin.Params{{Key: "token", Value: oldToken}})
	h.ViewSharedDocument(c)
	if w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "已过期") {
		t.Fatalf("过期分享页 = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/documents/d1/share", "", gin.Params{{Key: "id", Value: "d1"}})
	h.GetShare(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("过期后 GetShare 应 404 = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPost, "/api/documents/d1/share", "", gin.Params{{Key: "id", Value: "d1"}})
	h.CreateShare(c)
	if w.Code != http.StatusOK {
		t.Fatalf("过期后重新分享 = %d %s", w.Code, w.Body.String())
	}
	var renewed struct {
		Data struct {
			Token string `json:"token"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &renewed); err != nil {
		t.Fatal(err)
	}
	if renewed.Data.Token == "" || renewed.Data.Token == oldToken {
		t.Fatalf("过期后重新分享应生成新 token，old=%s new=%s", oldToken, renewed.Data.Token)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/share/"+renewed.Data.Token, "", gin.Params{{Key: "token", Value: renewed.Data.Token}})
	h.ViewSharedDocument(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "正文") {
		t.Fatalf("新 token 应可访问 = %d %s", w.Code, w.Body.String())
	}
}

func TestLLMIOAndTraceHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.LLMCallIO{}, &model.Message{})
	ioRepo := service.NewLLMCallIORepo(db)
	h := NewLLMIOAuditHandler(ioRepo)
	if err := ioRepo.Create(context.Background(), &model.LLMCallIO{ID: "io1", Category: "post_chat", SubCategory: "summary", ConvID: "c1", Model: "m"}); err != nil {
		t.Fatal(err)
	}
	c, w := newCtrlContext(http.MethodGet, "/api/admin/llm-io?category=post_chat", "", nil)
	h.List(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"total":1`) {
		t.Fatalf("LLMIO List = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/admin/llm-io/io1", "", gin.Params{{Key: "id", Value: "io1"}})
	h.Get(c)
	if w.Code != http.StatusOK {
		t.Fatalf("LLMIO Get = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/admin/llm-io/nope", "", gin.Params{{Key: "id", Value: "nope"}})
	h.Get(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("LLMIO Get 不存在 = %d", w.Code)
	}

}
