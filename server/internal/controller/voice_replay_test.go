package controller

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/config"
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
