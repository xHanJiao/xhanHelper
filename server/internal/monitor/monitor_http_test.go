package monitor

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/llm"
)

func TestAdminOnly(t *testing.T) {
	gin.SetMode(gin.TestMode)
	newRouter := func(admins []string, userID string) *gin.Engine {
		r := gin.New()
		r.GET("/admin", func(c *gin.Context) { c.Set("user_id", userID) }, AdminOnly(admins), func(c *gin.Context) {
			c.JSON(200, gin.H{"ok": true})
		})
		return r
	}
	cases := []struct {
		name   string
		admins []string
		user   string
		want   int
	}{
		{"no admins", nil, "u1", 403},
		{"non admin", []string{"admin"}, "u1", 403},
		{"admin", []string{"admin"}, "admin", 200},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			req := httptest.NewRequest("GET", "/admin", nil)
			newRouter(tc.admins, tc.user).ServeHTTP(w, req)
			if w.Code != tc.want {
				t.Fatalf("status = %d, want %d body=%s", w.Code, tc.want, w.Body.String())
			}
		})
	}
}

func TestHealthHandlers(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/health", HealthHandler(New()))
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest("GET", "/health", nil))
	if w.Code != 200 {
		t.Fatalf("health status = %d", w.Code)
	}
	var body map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["counters"] == nil {
		t.Fatalf("health body: %s (%v)", w.Body.String(), err)
	}
	// 全局 handler 也要能正常返回 counters。
	gr := gin.New()
	gr.GET("/health", HealthHandlerGlobal())
	gw := httptest.NewRecorder()
	gr.ServeHTTP(gw, httptest.NewRequest("GET", "/health", nil))
	if gw.Code != 200 || !strings.Contains(gw.Body.String(), "counters") {
		t.Fatalf("global health = %d %s", gw.Code, gw.Body.String())
	}
}

type fakeLLM struct {
	chatErr error
	syncErr error
	rawErr  error
	msg     llm.Message
}

func (f *fakeLLM) ModelName() string { return "fake" }
func (f *fakeLLM) BuildSystemPrompt(base string, _ []llm.ToolDefinition) string {
	return base + "-built"
}
func (f *fakeLLM) Chat(context.Context, *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	if f.chatErr != nil {
		return nil, f.chatErr
	}
	ch := make(chan *llm.StreamEvent)
	close(ch)
	return ch, nil
}
func (f *fakeLLM) ChatSync(context.Context, *llm.ChatRequest) (llm.Message, error) {
	return f.msg, f.syncErr
}
func (f *fakeLLM) ChatWithRawJSON(context.Context, json.RawMessage) (llm.Message, error) {
	return f.msg, f.rawErr
}

func globalCounters(caller string) map[string]int64 {
	snap := Global().Snapshot()
	llm := snap["counters"].(map[string]interface{})["llm_calls"].(map[string]interface{})
	row, _ := llm[caller].(map[string]interface{})
	out := map[string]int64{}
	if row != nil {
		if v, ok := row["calls"].(int64); ok {
			out["calls"] = v
		}
		if v, ok := row["errors"].(int64); ok {
			out["errors"] = v
		}
	}
	return out
}

func TestWrapLLMClient(t *testing.T) {
	if WrapLLMClient(nil, "x") != nil {
		t.Fatal("nil inner should return nil")
	}
	inner := &fakeLLM{msg: llm.Message{Content: "hi"}}
	wrapped := WrapLLMClient(inner, "test")
	if wrapped.ModelName() != "fake" || wrapped.BuildSystemPrompt("base", nil) != "base-built" {
		t.Fatal("metadata not delegated")
	}
	if _, err := wrapped.Chat(context.Background(), nil); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if msg, err := wrapped.ChatSync(context.Background(), nil); err != nil || msg.Content != "hi" {
		t.Fatalf("ChatSync: %+v %v", msg, err)
	}
	if msg, err := wrapped.ChatWithRawJSON(context.Background(), nil); err != nil || msg.Content != "hi" {
		t.Fatalf("ChatWithRawJSON: %+v %v", msg, err)
	}

	// 错误路径也要计数。
	before := globalCounters("test")
	inner.chatErr = errors.New("chat")
	inner.syncErr = errors.New("sync")
	inner.rawErr = errors.New("raw")
	if _, err := wrapped.Chat(context.Background(), nil); err == nil {
		t.Fatal("chat error lost")
	}
	if _, err := wrapped.ChatSync(context.Background(), nil); err == nil {
		t.Fatal("sync error lost")
	}
	if _, err := wrapped.ChatWithRawJSON(context.Background(), nil); err == nil {
		t.Fatal("raw error lost")
	}
	after := globalCounters("test")
	if after["calls"] != before["calls"]+3 || after["errors"] != before["errors"]+3 {
		t.Fatalf("wrapper counters not incremented: before=%v after=%v", before, after)
	}
}
