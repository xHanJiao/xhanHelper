package controller

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestCostHandler_DBErrors(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.LlmCostDetail{}, &model.LlmModelPrice{})
	costRepo := service.NewLlmCostRepo(db)
	priceRepo := service.NewLlmPriceRepo(db)
	h := &CostHandler{repo: costRepo, priceRepo: priceRepo}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatal(err)
	}
	_ = sqlDB.Close()

	cases := []struct {
		name string
		fn   func(*gin.Context)
		url  string
		code int
	}{
		{"Stats", h.Stats, "/api/admin/cost/stats?group_by=date", http.StatusInternalServerError},
		{"Summary", h.Summary, "/api/admin/cost/summary", http.StatusInternalServerError},
		{"Details", h.Details, "/api/admin/cost/details", http.StatusInternalServerError},
		{"Users", h.Users, "/api/admin/cost/users", http.StatusInternalServerError},
		{"Models", h.Models, "/api/admin/cost/models", http.StatusInternalServerError},
		{"Expense", h.Expense, "/api/admin/cost/expense", http.StatusInternalServerError},
		{"Hourly", h.Hourly, "/api/admin/cost/hourly?date=2026-12-01", http.StatusInternalServerError},
		{"Prices", h.Prices, "/api/admin/cost/prices", http.StatusInternalServerError},
	}
	for _, tc := range cases {
		c, w := newCtrlContext(http.MethodGet, tc.url, "", nil)
		tc.fn(c)
		if w.Code != tc.code {
			t.Fatalf("%s = %d %s", tc.name, w.Code, w.Body.String())
		}
	}
	c, w := newCtrlContext(http.MethodPost, "/api/admin/cost/prices", `{"model":"m","effective_date":"2026-12-01"}`, nil)
	h.SavePrice(c)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("SavePrice DB error = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodDelete, "/api/admin/cost/prices/1", "", gin.Params{{Key: "id", Value: "1"}})
	h.DeletePrice(c)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("DeletePrice DB error = %d", w.Code)
	}
}

type fakeLLMClient struct {
	content string
	err     error
}

func (f *fakeLLMClient) Chat(context.Context, *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, f.err
}
func (f *fakeLLMClient) ChatSync(context.Context, *llm.ChatRequest) (llm.Message, error) {
	if f.err != nil {
		return llm.Message{}, f.err
	}
	return llm.Message{Content: f.content}, nil
}
func (f *fakeLLMClient) ChatWithRawJSON(context.Context, json.RawMessage) (llm.Message, error) {
	return llm.Message{}, f.err
}
func (f *fakeLLMClient) BuildSystemPrompt(base string, _ []llm.ToolDefinition) string { return base }
func (f *fakeLLMClient) ModelName() string                                            { return "fake" }

func TestAgentHandler_GenerateSummary(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Agent{})
	repo := service.NewAgentRepo(db)
	h := NewAgentHandler(repo, &fakeLLMClient{content: strings.Repeat("摘", 120)})

	c, w := newCtrlContext(http.MethodPost, "/api/agents", `{"name":"助手","system_prompt":"你是助手"}`, nil)
	h.CreateAgent(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), strings.Repeat("摘", 100)) || strings.Contains(w.Body.String(), strings.Repeat("摘", 101)) {
		t.Fatalf("summary 截断 = %d %s", w.Code, w.Body.String())
	}
	var created struct {
		Data model.Agent `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}

	bad := NewAgentHandler(repo, &fakeLLMClient{err: context.DeadlineExceeded})
	c, w = newCtrlContext(http.MethodPost, "/api/agents", `{"name":"坏摘要","system_prompt":"p"}`, nil)
	bad.CreateAgent(c)
	if w.Code != http.StatusOK {
		t.Fatalf("LLM 失败仍应创建 = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPatch, "/api/agents/"+created.Data.ID, `{"system_prompt":"新提示"}`, gin.Params{{Key: "id", Value: created.Data.ID}})
	bad.UpdateAgent(c)
	if w.Code != http.StatusOK {
		t.Fatalf("Update LLM 失败 = %d", w.Code)
	}
}

func TestChatStreamHandler(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Conversation{})
	convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
	ctx := context.Background()
	for _, conv := range []model.Conversation{
		{ID: "conv-stream-1", UserID: "u1"},
		{ID: "conv-stream-2", UserID: "u1"},
		{ID: "conv-stream-3", UserID: "u2"},
	} {
		if err := convRepo.Create(ctx, &conv); err != nil {
			t.Fatal(err)
		}
	}
	h := chatStream(convRepo)

	c, w := newCtrlContext(http.MethodGet, "/api/chat/stream", "", nil)
	h(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("缺 conv = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/chat/stream?conversation_id=conv-stream-3", "", nil)
	h(c)
	if w.Code != http.StatusForbidden {
		t.Fatalf("越权 = %d", w.Code)
	}

	turn := chatStreams.Begin("conv-stream-1")
	defer turn.Finish()
	turn.Publish("message", `{"delta":"hi"}`)

	reqCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	c, w = newCtrlContext(http.MethodGet, "/api/chat/stream?conversation_id=conv-stream-1&from=0", "", nil)
	c.Request = c.Request.WithContext(reqCtx)
	h(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "message") {
		t.Fatalf("续传 = %d %s", w.Code, w.Body.String())
	}

	c, w = newCtrlContext(http.MethodGet, "/api/chat/stream?conversation_id=conv-stream-1&from=999", "", nil)
	h(c)
	if !strings.Contains(w.Body.String(), "reset") {
		t.Fatalf("reset = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodGet, "/api/chat/stream?conversation_id=conv-stream-1&turn=other", "", nil)
	h(c)
	if !strings.Contains(w.Body.String(), "reset") {
		t.Fatalf("错轮 = %d %s", w.Code, w.Body.String())
	}

	c, w = newCtrlContext(http.MethodGet, "/api/chat/stream?conversation_id=conv-stream-2", "", nil)
	h(c)
	if !strings.Contains(w.Body.String(), "idle") {
		t.Fatalf("idle = %d %s", w.Code, w.Body.String())
	}

	c, w = newCtrlContext(http.MethodGet, "/api/chat/stream?conversation_id=conv-stream-2&from=bad", "", nil)
	h(c)
	if !strings.Contains(w.Body.String(), "idle") {
		t.Fatalf("坏 from 也应 idle = %d %s", w.Code, w.Body.String())
	}

	sweeperCtx, cancelSweeper := context.WithCancel(context.Background())
	StartChatStreamSweeper(sweeperCtx)
	cancelSweeper()

	c, w = newCtrlContext(http.MethodGet, "/x", "", nil)
	setDeadline := newDeadlineSetter(w, "conv")
	setDeadline()
	setDeadline()
}
