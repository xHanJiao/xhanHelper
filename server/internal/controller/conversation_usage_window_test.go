package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func setupUsageHandler(t *testing.T) (*gin.Engine, *service.MessageRepo, *service.ConversationCompactionRepo, *service.LlmCostRepo, *service.LlmPriceRepo) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ConversationCompaction{}, &model.LlmCostDetail{}, &model.LlmModelPrice{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	compRepo := service.NewConversationCompactionRepo(db, service.NewConversationRuntime())
	costRepo := service.NewLlmCostRepo(db)
	priceRepo := service.NewLlmPriceRepo(db)
	if err := convRepo.Create(ctx, &model.Conversation{ID: "c1", UserID: "u1", Title: "t"}); err != nil {
		t.Fatal(err)
	}
	segs, err := service.NormalizePeakSegments("")
	if err != nil {
		t.Fatal(err)
	}
	if err := priceRepo.Save(ctx, &model.LlmModelPrice{
		Model: "flash", EffectiveDate: "2026-08-01", PeakSegments: segs,
		PriceHit: 1, PriceMiss: 1, PriceOutput: 1, PriceHitOff: 1, PriceMissOff: 1, PriceOutputOff: 1,
	}); err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	r.GET("/api/conversations/:id/usage", func(c *gin.Context) {
		c.Set("user_id", "u1")
		getConversationUsage(convRepo, msgRepo, compRepo, costRepo, priceRepo, nil)(c)
	})
	return r, msgRepo, compRepo, costRepo, priceRepo
}

type usageResp struct {
	Data struct {
		WindowCost       float64 `json:"window_cost"`
		ConversationCost float64 `json:"conversation_cost"`
	} `json:"data"`
}

func fetchUsage(t *testing.T, r *gin.Engine) usageResp {
	t.Helper()
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/conversations/c1/usage", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out usageResp
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestGetConversationUsage_WindowBoundaryAndNoCompaction(t *testing.T) {
	r, msgRepo, compRepo, costRepo, _ := setupUsageHandler(t)
	ctx := context.Background()
	t0 := time.Date(2026, 8, 10, 11, 0, 0, 0, config.BJ)
	if err := msgRepo.Create(ctx, &model.Message{ID: "m0", UserID: "u1", ConversationID: "c1", Role: "user", Content: "q", CreatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	// 无 compaction → 窗口 = 全量
	costs := []model.LlmCostDetail{
		{Date: "2026-08-10", UserID: "u1", Category: "main_chat", Model: "flash", ConvID: "c1", CreatedAt: t0.Add(-time.Second), PromptCacheHitTokens: 1_000_000},
		{Date: "2026-08-10", UserID: "u1", Category: "main_chat", Model: "flash", ConvID: "c1", CreatedAt: t0, PromptCacheHitTokens: 2_000_000},
		{Date: "2026-08-10", UserID: "u1", Category: "main_chat", Model: "flash", ConvID: "c1", CreatedAt: t0.Add(time.Second), PromptCacheHitTokens: 4_000_000},
	}
	for i := range costs {
		if err := costRepo.Insert(ctx, &costs[i]); err != nil {
			t.Fatal(err)
		}
	}
	noComp := fetchUsage(t, r)
	if noComp.Data.ConversationCost < 6.99 || noComp.Data.ConversationCost > 7.01 {
		t.Fatalf("no compaction total want 7 got %v", noComp.Data.ConversationCost)
	}
	if noComp.Data.WindowCost != noComp.Data.ConversationCost {
		t.Fatalf("no compaction window should equal total: window=%v total=%v", noComp.Data.WindowCost, noComp.Data.ConversationCost)
	}

	// 加一条损坏 compaction（through 缺失）应被跳过；加合法 compaction → 窗口起点 = t0
	if err := compRepo.Create(ctx, &model.ConversationCompaction{
		ID: "cmp-bad", ConversationID: "c1", Summary: "bad", ThroughMsgID: "missing-msg",
		TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: t0.Add(-time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	if err := compRepo.Create(ctx, &model.ConversationCompaction{
		ID: "cmp-good", ConversationID: "c1", Summary: "good", ThroughMsgID: "m0",
		TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: t0,
	}); err != nil {
		t.Fatal(err)
	}
	withComp := fetchUsage(t, r)
	if withComp.Data.ConversationCost < 6.99 || withComp.Data.ConversationCost > 7.01 {
		t.Fatalf("total should still be 7 got %v", withComp.Data.ConversationCost)
	}
	// 边界：CreatedAt == windowStart 计入窗口（2 + 4），t0 之前 1M 不计入
	if withComp.Data.WindowCost < 5.99 || withComp.Data.WindowCost > 6.01 {
		t.Fatalf("window should include CreatedAt == windowStart and after (want ~6) got %v", withComp.Data.WindowCost)
	}
}

func TestGetConversationUsage_CompactionRepoNilDegrades(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.LlmCostDetail{}, &model.LlmModelPrice{}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	costRepo := service.NewLlmCostRepo(db)
	priceRepo := service.NewLlmPriceRepo(db)
	if err := convRepo.Create(ctx, &model.Conversation{ID: "c1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	t0 := time.Date(2026, 8, 10, 11, 0, 0, 0, config.BJ)
	if err := msgRepo.Create(ctx, &model.Message{ID: "m0", UserID: "u1", ConversationID: "c1", Role: "user", Content: "q", CreatedAt: t0}); err != nil {
		t.Fatal(err)
	}
	segs, _ := service.NormalizePeakSegments("")
	if err := priceRepo.Save(ctx, &model.LlmModelPrice{
		Model: "flash", EffectiveDate: "2026-08-01", PeakSegments: segs,
		PriceHit: 1, PriceMiss: 1, PriceOutput: 1, PriceHitOff: 1, PriceMissOff: 1, PriceOutputOff: 1,
	}); err != nil {
		t.Fatal(err)
	}
	row := model.LlmCostDetail{Date: "2026-08-10", UserID: "u1", Category: "main_chat", Model: "flash", ConvID: "c1", CreatedAt: t0, PromptCacheHitTokens: 1_000_000}
	if err := costRepo.Insert(ctx, &row); err != nil {
		t.Fatal(err)
	}
	r := gin.New()
	r.GET("/api/conversations/:id/usage", func(c *gin.Context) {
		c.Set("user_id", "u1")
		getConversationUsage(convRepo, msgRepo, nil, costRepo, priceRepo, nil)(c)
	})
	resp := fetchUsage(t, r)
	if resp.Data.WindowCost != resp.Data.ConversationCost || resp.Data.ConversationCost < 0.99 || resp.Data.ConversationCost > 1.01 {
		t.Fatalf("nil compRepo should degrade to full conversation cost: %+v", resp.Data)
	}
}
