package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type debugCostResp struct {
	Data struct {
		AnchorMsg struct {
			ID string `json:"id"`
		} `json:"anchor_msg"`
		Cost service.AnchorCostResult `json:"cost"`
	} `json:"data"`
}

func setupMessageDebugCostEnv(t *testing.T) (*MessageDebugHandler, *gorm.DB) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Message{}, &model.UserMemory{}, &model.Note{}, &model.LlmCostDetail{}, &model.LlmModelPrice{})
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	memRepo := service.NewUserMemoryRepo(db)
	noteRepo := service.NewNoteRepo(db)
	costRepo := service.NewLlmCostRepo(db)
	priceRepo := service.NewLlmPriceRepo(db)
	h := NewMessageDebugHandler(msgRepo, memRepo, noteRepo, costRepo, priceRepo)

	base := time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)
	for _, id := range []string{"u1", "u2", "u3"} {
		if err := msgRepo.Create(context.Background(), &model.Message{
			ID: id, UserID: "u1", ConversationID: "c-" + id, Role: "user", Content: "问", Status: model.MsgStatusNormal, CreatedAt: base,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// 单一价格档：hit=1 / miss=2 / output=3 元每 1M，峰谷同价
	if err := priceRepo.Save(context.Background(), &model.LlmModelPrice{
		Model: "flash", EffectiveDate: "2026-01-01",
		PriceHit: 1, PriceMiss: 2, PriceOutput: 3, PriceHitOff: 1, PriceMissOff: 2, PriceOutputOff: 3,
	}); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 10, 10, 0, 0, 0, time.UTC)
	rows := []model.LlmCostDetail{
		{Date: "2026-12-10", UserID: "u1", AnchorMsgID: "u1", Category: "main_chat", SubCategory: "re_act_loop", ConvID: "main-conv", Model: "flash",
			CreatedAt: at, PromptCacheHitTokens: 1_000_000, PromptTokens: 1_000_000, TotalTokens: 1_000_000},
		{Date: "2026-12-10", UserID: "u1", AnchorMsgID: "u1", Category: "main_chat", SubCategory: "sub_agent_run", ConvID: "sub-conv-1", Model: "flash",
			CreatedAt: at.Add(time.Second), MetaJSON: `{"description":"查资料"}`, PromptCacheHitTokens: 500_000, PromptTokens: 500_000, TotalTokens: 500_000},
		// u3：全未定价模型
		{Date: "2026-12-10", UserID: "u1", AnchorMsgID: "u3", Category: "main_chat", SubCategory: "re_act_loop", ConvID: "c-u3", Model: "ghost",
			CreatedAt: at, PromptCacheHitTokens: 100, PromptTokens: 100, TotalTokens: 100},
	}
	for i := range rows {
		if err := db.Create(&rows[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	return h, db
}

func decodeCost(t *testing.T, body []byte) debugCostResp {
	t.Helper()
	var out debugCostResp
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatalf("decode response: %v (%s)", err, body)
	}
	return out
}

func TestMessageDebugHandler_CostSuccess(t *testing.T) {
	h, _ := setupMessageDebugCostEnv(t)
	c, w := newCtrlContext(http.MethodGet, "/api/admin/messages/u1/debug", "", gin.Params{{Key: "id", Value: "u1"}})
	h.GetMessageDebug(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	resp := decodeCost(t, w.Body.Bytes())
	cost := resp.Data.Cost
	if cost.Total < 1.499 || cost.Total > 1.501 || cost.Calls != 2 {
		t.Errorf("cost mismatch: %+v", cost)
	}
	if len(cost.Groups) != 2 {
		t.Fatalf("groups = %+v", cost.Groups)
	}
	if cost.Groups[0].SubCategory != "re_act_loop" || cost.Groups[0].ConvID != "main-conv" || cost.Groups[0].Calls != 1 {
		t.Errorf("groups[0] mismatch: %+v", cost.Groups[0])
	}
	if cost.Groups[1].SubCategory != "sub_agent_run" || cost.Groups[1].Description != "查资料" || cost.Groups[1].ConvID != "sub-conv-1" {
		t.Errorf("groups[1] mismatch: %+v", cost.Groups[1])
	}
	if len(cost.UnpricedModels) != 0 || cost.UnpricedModels == nil {
		t.Errorf("unpriced = %#v", cost.UnpricedModels)
	}
}

func TestMessageDebugHandler_CostOldMessageEmpty(t *testing.T) {
	h, _ := setupMessageDebugCostEnv(t)
	c, w := newCtrlContext(http.MethodGet, "/api/admin/messages/u2/debug", "", gin.Params{{Key: "id", Value: "u2"}})
	h.GetMessageDebug(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	resp := decodeCost(t, w.Body.Bytes())
	if resp.Data.Cost.Calls != 0 || resp.Data.Cost.Total != 0 {
		t.Errorf("old message should have zero cost: %+v", resp.Data.Cost)
	}
	if resp.Data.Cost.Groups == nil || len(resp.Data.Cost.Groups) != 0 {
		t.Errorf("old message groups should be non-nil empty: %#v", resp.Data.Cost.Groups)
	}
	if resp.Data.Cost.UnpricedModels == nil || len(resp.Data.Cost.UnpricedModels) != 0 {
		t.Errorf("old message unpriced should be non-nil empty: %#v", resp.Data.Cost.UnpricedModels)
	}
	body := w.Body.String()
	if !strings.Contains(body, `"groups":[]`) || !strings.Contains(body, `"unpriced_models":[]`) {
		t.Errorf("空切片应编码为 []: %s", body)
	}
}

func TestMessageDebugHandler_CostAllUnpriced(t *testing.T) {
	h, _ := setupMessageDebugCostEnv(t)
	c, w := newCtrlContext(http.MethodGet, "/api/admin/messages/u3/debug", "", gin.Params{{Key: "id", Value: "u3"}})
	h.GetMessageDebug(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	cost := decodeCost(t, w.Body.Bytes()).Data.Cost
	if cost.Calls != 0 || cost.Total != 0 {
		t.Errorf("all unpriced should be zero: %+v", cost)
	}
	if len(cost.UnpricedModels) != 1 || cost.UnpricedModels[0] != "ghost" {
		t.Errorf("unpriced = %v", cost.UnpricedModels)
	}
}

func TestMessageDebugHandler_CostQueryFailure500Once(t *testing.T) {
	cases := []struct {
		name   string
		drop   any
		marker string
	}{
		{"anchor cost fails", &model.LlmCostDetail{}, "[debug] message cost msg=u1"},
		{"price list fails", &model.LlmModelPrice{}, "[debug] message cost prices msg=u1"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, db := setupMessageDebugCostEnv(t)
			if err := db.Migrator().DropTable(tc.drop); err != nil {
				t.Fatalf("drop table: %v", err)
			}
			var buf bytes.Buffer
			old := log.Writer()
			log.SetOutput(&buf)
			defer log.SetOutput(old)

			c, w := newCtrlContext(http.MethodGet, "/api/admin/messages/u1/debug", "", gin.Params{{Key: "id", Value: "u1"}})
			h.GetMessageDebug(c)
			if w.Code != http.StatusInternalServerError {
				t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
			}
			if !strings.Contains(w.Body.String(), "查询消息消耗失败") {
				t.Errorf("body should carry cost error message: %s", w.Body.String())
			}
			if got := strings.Count(buf.String(), tc.marker); got != 1 {
				t.Errorf("log marker %q count = %d, want 1; logs: %s", tc.marker, got, buf.String())
			}
		})
	}
}
