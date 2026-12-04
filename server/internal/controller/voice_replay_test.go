package controller

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestVoiceHandler_ConfigAndTickets(t *testing.T) {
	gin.SetMode(gin.TestMode)
	off := NewVoiceHandler(&config.VoiceConfig{})
	c, w := newCtrlContext(http.MethodGet, "/api/voice/config", "", nil)
	off.Status(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"enabled":false`) {
		t.Fatalf("Status = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPost, "/api/voice/asr-ticket", "", nil)
	off.Ticket(c)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("未配置 ticket = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/voice/tts", `{"text":"hi"}`, nil)
	off.TTS(c)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("未配置 tts = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodGet, "/api/voice/asr?ticket=x", "", nil)
	off.ASR(c)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("未配置 asr = %d", w.Code)
	}

	on := NewVoiceHandler(&config.VoiceConfig{Enabled: true, APIKey: "k"})
	c, w = newCtrlContext(http.MethodPost, "/api/voice/asr-ticket", "", nil)
	on.Ticket(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "ticket") {
		t.Fatalf("Ticket = %d %s", w.Code, w.Body.String())
	}
	ticket := on.tickets
	if got, ok := ticket.consume(""); ok || got != "" {
		t.Fatal("空 ticket 应无效")
	}
	c, w = newCtrlContext(http.MethodGet, "/api/voice/asr?ticket=bad", "", nil)
	on.ASR(c)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("坏 ticket = %d", w.Code)
	}

	store := newVoiceTicketStore(50 * time.Millisecond)
	tok, ttl := store.issue("u1")
	if ttl <= 0 || tok == "" {
		t.Fatal("issue 返回不对")
	}
	if got, ok := store.consume(tok); !ok || got != "u1" {
		t.Fatalf("consume = %q %v", got, ok)
	}
	if _, ok := store.consume(tok); ok {
		t.Fatal("ticket 应一次性")
	}
	expired, _ := store.issue("u2")
	time.Sleep(60 * time.Millisecond)
	if _, ok := store.consume(expired); ok {
		t.Fatal("过期 ticket 应无效")
	}

	if !on.acquireContinuous("u1") || on.acquireContinuous("u1") {
		t.Fatal("continuous 抢占不对")
	}
	on.releaseContinuous("u1")
	if !on.acquireContinuous("u1") {
		t.Fatal("release 后应可再抢")
	}

	defer func() {
		if recover() == nil {
			t.Fatal("nil config 应 panic")
		}
	}()
	NewVoiceHandler(nil)
}

func TestReplayHandler_ValidationAndSideA(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := newCtrlTestDB(t, &model.Message{})
	msgRepo := service.NewMessageRepo(db)
	h := NewReplayHandler(msgRepo, nil, nil)
	ctx := context.Background()
	base := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
	reqJSON := `{"model":"flash","temperature":0.7,"messages":[{"role":"system","content":"历史 SP"},{"role":"user","content":"问"}]}`
	msgs := []model.Message{
		{ID: "u1", UserID: "u1", ConversationID: "c1", Role: "user", Content: "问题", Status: model.MsgStatusNormal, CreatedAt: base},
		{ID: "a1", UserID: "u1", ConversationID: "c1", Role: "assistant", Content: "回答", RequestJSON: &reqJSON, Status: model.MsgStatusNormal, CreatedAt: base.Add(time.Second)},
		{ID: "t1", UserID: "u1", ConversationID: "c1", Role: "tool", Content: "工具", Status: model.MsgStatusNormal, CreatedAt: base.Add(2 * time.Second)},
		{ID: "u2", UserID: "u1", ConversationID: "c1", Role: "user", Content: "下一轮", Status: model.MsgStatusNormal, CreatedAt: base.Add(3 * time.Second)},
	}
	for i := range msgs {
		if err := msgRepo.Create(ctx, &msgs[i]); err != nil {
			t.Fatalf("seed %d: %v", i, err)
		}
	}

	ctx2, _ := newCtrlContext(http.MethodGet, "/", "", nil)
	sideA := h.buildSideA(ctx2, &msgs[0])
	if len(sideA.Messages) != 2 || sideA.Messages[0].Role != "assistant" || sideA.SystemPrompt != "历史 SP" || sideA.ModelName != "flash" || sideA.Temperature == nil {
		t.Fatalf("buildSideA = %+v", sideA)
	}
	sp, modelName, temp := h.extractHistoricalPrompt(ctx2, &msgs[0])
	if sp != "历史 SP" || modelName != "flash" || temp == nil || *temp != 0.7 {
		t.Fatalf("extractHistoricalPrompt = %q %q %v", sp, modelName, temp)
	}

	// c.Request 为 nil 会阻止 msgRepo 查询；这里只需要校验早返回分支。
	c, w := newCtrlContext(http.MethodPost, "/api/admin/replay/preview", `not-json`, nil)
	h.PreviewReplay(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("preview 非法 body = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/admin/replay/compare", `not-json`, nil)
	h.CompareReplay(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("compare 非法 body = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/admin/replay/preview", `{"anchor_message_id":"a1"}`, nil)
	h.PreviewReplay(c)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("preview 非 user 锚点 = %d %s", w.Code, w.Body.String())
	}
	c, w = newCtrlContext(http.MethodPost, "/api/admin/replay/preview", `{"anchor_message_id":"nope"}`, nil)
	h.PreviewReplay(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("preview 锚点不存在 = %d", w.Code)
	}
	c, w = newCtrlContext(http.MethodPost, "/api/admin/replay/compare", `{"anchor_message_id":"nope"}`, nil)
	h.CompareReplay(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("compare 锚点不存在 = %d", w.Code)
	}
}
