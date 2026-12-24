package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type messageCostsResp struct {
	Data struct {
		Costs map[string]service.AnchorCostSummary `json:"costs"`
	} `json:"data"`
}

func setupMessageCostsEnv(t *testing.T) (gin.HandlerFunc, *gorm.DB) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Conversation{}, &model.Message{}, &model.LlmCostDetail{}, &model.LlmModelPrice{})
	rt := service.NewConversationRuntime()
	msgRepo := service.NewMessageRepo(db, rt)
	convRepo := service.NewConversationRepo(db, rt)
	costRepo := service.NewLlmCostRepo(db)
	priceRepo := service.NewLlmPriceRepo(db)
	h := getMessageCosts(msgRepo, convRepo, costRepo, priceRepo)

	if err := db.Create(&model.Conversation{ID: "c1", UserID: "u1", Title: "t", Mode: "work"}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.Conversation{ID: "c2", UserID: "u2", Title: "t2", Mode: "work"}).Error; err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	msgs := []model.Message{
		{ID: "u1", UserID: "u1", ConversationID: "c1", Role: "user", Content: "问", Status: model.MsgStatusNormal, CreatedAt: base},
		{ID: "u2", UserID: "u1", ConversationID: "c1", Role: "user", Content: "问2", Status: model.MsgStatusNormal, CreatedAt: base.Add(time.Second)},
		{ID: "a1", UserID: "u1", ConversationID: "c1", Role: "assistant", Content: "答", Status: model.MsgStatusNormal, CreatedAt: base.Add(2 * time.Second)},
		{ID: "del", UserID: "u1", ConversationID: "c1", Role: "user", Content: "删", Status: model.MsgStatusDeleted, CreatedAt: base.Add(3 * time.Second)},
		{ID: "other", UserID: "u1", ConversationID: "c2", Role: "user", Content: "别会话", Status: model.MsgStatusNormal, CreatedAt: base},
	}
	for i := range msgs {
		if err := db.Create(&msgs[i]).Error; err != nil {
			t.Fatalf("seed msg %d: %v", i, err)
		}
	}
	if err := priceRepo.Save(context.Background(), &model.LlmModelPrice{
		Model: "flash", EffectiveDate: "2026-01-01",
		PriceHit: 1, PriceMiss: 2, PriceOutput: 3, PriceHitOff: 1, PriceMissOff: 2, PriceOutputOff: 3,
	}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	costs := []model.LlmCostDetail{
		{Date: "2026-12-10", UserID: "u1", AnchorMsgID: "u1", Category: "main_chat", SubCategory: "re_act_loop", Model: "flash",
			CreatedAt: at, PromptCacheHitTokens: 1_000_000, PromptTokens: 1_000_000, TotalTokens: 1_000_000},
		{Date: "2026-12-10", UserID: "u1", AnchorMsgID: "u2", Category: "main_chat", SubCategory: "re_act_loop", Model: "ghost",
			CreatedAt: at, PromptCacheHitTokens: 100, PromptTokens: 100, TotalTokens: 100},
		{Date: "2026-12-10", UserID: "u1", AnchorMsgID: "a1", Category: "main_chat", SubCategory: "re_act_loop", Model: "flash",
			CreatedAt: at, PromptCacheHitTokens: 1_000_000, PromptTokens: 1_000_000, TotalTokens: 1_000_000},
	}
	for i := range costs {
		if err := db.Create(&costs[i]).Error; err != nil {
			t.Fatalf("seed cost %d: %v", i, err)
		}
	}
	return h, db
}

func TestMessageCosts_SuccessAndFiltering(t *testing.T) {
	h, _ := setupMessageCostsEnv(t)
	c, w := newCtrlContext(http.MethodGet, "/api/conversations/c1/message-costs?ids=u1,u2,u1,,a1,del,other,nope", "", gin.Params{{Key: "id", Value: "c1"}})
	h(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var out messageCostsResp
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Data.Costs) != 2 {
		t.Fatalf("costs = %+v, want only u1 + u2", out.Data.Costs)
	}
	if c := out.Data.Costs["u1"]; c.Calls != 1 || c.Total != 1 {
		t.Errorf("u1 = %+v", c)
	}
	if c := out.Data.Costs["u2"]; c.Calls != 0 || len(c.UnpricedModels) != 1 || c.UnpricedModels[0] != "ghost" {
		t.Errorf("u2 = %+v", c)
	}
	if _, ok := out.Data.Costs["a1"]; ok {
		t.Errorf("assistant message should not be included")
	}
}

func TestMessageCosts_EmptyIDsAndValidation(t *testing.T) {
	h, _ := setupMessageCostsEnv(t)
	for _, raw := range []string{"", " , ,"} {
		c, w := newCtrlContext(http.MethodGet, "/api/conversations/c1/message-costs?ids="+url.QueryEscape(raw), "", gin.Params{{Key: "id", Value: "c1"}})
		h(c)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"costs":{}`) {
			t.Errorf("ids=%q status=%d body=%s", raw, w.Code, w.Body.String())
		}
	}
	// 超过 100 个 ID → 400
	many := make([]string, 101)
	for i := range many {
		many[i] = "id" + string(rune('a'+i%26)) + string(rune('a'+i/26))
	}
	c, w := newCtrlContext(http.MethodGet, "/api/conversations/c1/message-costs?ids="+strings.Join(many, ","), "", gin.Params{{Key: "id", Value: "c1"}})
	h(c)
	if w.Code != http.StatusBadRequest {
		t.Errorf("too many ids status=%d body=%s", w.Code, w.Body.String())
	}
	// 非属主 → 403
	c, w = newCtrlContext(http.MethodGet, "/api/conversations/c2/message-costs?ids=u1", "", gin.Params{{Key: "id", Value: "c2"}})
	h(c)
	if w.Code != http.StatusForbidden {
		t.Errorf("non-owner status=%d body=%s", w.Code, w.Body.String())
	}
	// 不存在会话 → 404
	c, w = newCtrlContext(http.MethodGet, "/api/conversations/nope/message-costs?ids=u1", "", gin.Params{{Key: "id", Value: "nope"}})
	h(c)
	if w.Code != http.StatusNotFound {
		t.Errorf("missing conv status=%d body=%s", w.Code, w.Body.String())
	}
}

func TestMessageCosts_QueryFailures500Once(t *testing.T) {
	cases := []struct {
		name   string
		drop   any
		marker string
	}{
		{"messages fail", &model.Message{}, "[message-cost] query messages"},
		{"prices fail", &model.LlmModelPrice{}, "[message-cost] list prices"},
		{"summaries fail", &model.LlmCostDetail{}, "[message-cost] anchor summaries"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, db := setupMessageCostsEnv(t)
			if err := db.Migrator().DropTable(tc.drop); err != nil {
				t.Fatal(err)
			}
			var buf bytes.Buffer
			old := log.Writer()
			log.SetOutput(&buf)
			defer log.SetOutput(old)
			c, w := newCtrlContext(http.MethodGet, "/api/conversations/c1/message-costs?ids=u1", "", gin.Params{{Key: "id", Value: "c1"}})
			h(c)
			if w.Code != http.StatusInternalServerError || !strings.Contains(w.Body.String(), "查询消息消耗失败") {
				t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
			}
			if got := strings.Count(buf.String(), tc.marker); got != 1 {
				t.Errorf("log marker %q count=%d logs=%s", tc.marker, got, buf.String())
			}
		})
	}
}
