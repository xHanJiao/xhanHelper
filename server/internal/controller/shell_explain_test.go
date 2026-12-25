package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
)

type capturingLLM struct {
	mu       sync.Mutex
	req      *llm.ChatRequest
	scenario llmcost.Scenario
	hasScen  bool
	content  string
	err      error
	delay    time.Duration
}

func (m *capturingLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	sc, ok := llmcost.ScenarioFromContext(ctx)
	m.mu.Lock()
	m.req = req
	m.scenario = sc
	m.hasScen = ok
	delay := m.delay
	m.mu.Unlock()
	if delay > 0 {
		select {
		case <-time.After(delay):
		case <-ctx.Done():
			return llm.Message{}, ctx.Err()
		}
	}
	if m.err != nil {
		return llm.Message{}, m.err
	}
	return llm.Message{Content: m.content}, nil
}

func (m *capturingLLM) Chat(context.Context, *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, fmt.Errorf("not implemented")
}

func (m *capturingLLM) ChatWithRawJSON(context.Context, json.RawMessage) (llm.Message, error) {
	return llm.Message{}, fmt.Errorf("not implemented")
}

func (m *capturingLLM) BuildSystemPrompt(base string, _ []llm.ToolDefinition) string { return base }
func (m *capturingLLM) ModelName() string                                            { return "fake-flash" }

func TestShellExplain_ValidRequestAndResponseEnvelope(t *testing.T) {
	gin.SetMode(gin.TestMode)
	client := &capturingLLM{content: "```json\n" + `{"summary":"  打印数字 123\n","risk":"LOW","reasons":["只读打印","含控制符\u001b[31m"]}` + "\n```"}
	h := NewShellExplainHandler(client)
	command := strings.Repeat("a", 4000)
	scripts := []map[string]string{
		{"path": "/tmp/a.py", "content": strings.Repeat("x", 16384)},
		{"path": "/tmp/b.py", "content": strings.Repeat("y", 16384)},
	}
	body, _ := json.Marshal(map[string]interface{}{
		"command":             command,
		"workdir":             "/Users/me/proj",
		"scripts":             scripts,
		"uninspected_scripts": 0,
	})
	c, w := newCtrlContext(http.MethodPost, "/api/shell/explain", string(body), nil)
	h.Explain(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Status string               `json:"status"`
		Data   shellExplainResponse `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if resp.Status != "ok" || resp.Data.Risk != "low" || resp.Data.Summary != "打印数字 123" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if len(resp.Data.Reasons) != 2 || strings.ContainsAny(resp.Data.Reasons[1], "\x1b[") {
		t.Fatalf("reasons not sanitized: %#v", resp.Data.Reasons)
	}
	if client.req == nil {
		t.Fatal("llm not called")
	}
	req := client.req
	if req.Thinking == nil || *req.Thinking {
		t.Fatalf("thinking = %v, want false", req.Thinking)
	}
	if req.Temperature == nil || *req.Temperature != 0 {
		t.Fatalf("temperature = %v, want 0", req.Temperature)
	}
	if req.MaxTokens == nil || *req.MaxTokens != 800 {
		t.Fatalf("max tokens = %v, want 800", req.MaxTokens)
	}
	if len(req.Tools) != 0 {
		t.Fatalf("tools should be empty: %v", req.Tools)
	}
	if req.UserID != "u1" || len(req.Messages) != 1 || !strings.Contains(req.Messages[0].Content, "<untrusted_input_json>") {
		t.Fatalf("bad request: %+v", req)
	}
	if !strings.Contains(req.SystemPrompt, "uninspected_scripts > 0") ||
		!strings.Contains(req.SystemPrompt, "另有 N 个脚本未分析") {
		t.Fatalf("system prompt missing uninspected-scripts requirement: %s", req.SystemPrompt)
	}
	if !client.hasScen || client.scenario.Category != llmcost.CategoryTool ||
		client.scenario.SubCategory != llmcost.SubShellExplain || client.scenario.UserID != "u1" {
		t.Fatalf("scenario = %+v (ok=%v), want tool/shell_explain for u1", client.scenario, client.hasScen)
	}
}

func TestShellExplain_BadRequests(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewShellExplainHandler(&capturingLLM{content: `{"summary":"s","risk":"low","reasons":[]}`})
	mk := func(v interface{}) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	cases := []struct {
		name string
		body string
		code int
	}{
		{"empty command", mk(map[string]interface{}{"command": "  "}), http.StatusBadRequest},
		{"command too long", mk(map[string]interface{}{"command": strings.Repeat("字", 4001)}), http.StatusBadRequest},
		{"workdir too long", mk(map[string]interface{}{"command": "ls", "workdir": strings.Repeat("a", 1025)}), http.StatusBadRequest},
		{"too many scripts", mk(map[string]interface{}{"command": "python3 a.py", "scripts": []map[string]string{{"path": "1"}, {"path": "2"}, {"path": "3"}, {"path": "4"}}}), http.StatusBadRequest},
		{"single script too large", mk(map[string]interface{}{"command": "python3 a.py", "scripts": []map[string]string{{"path": "/a", "content": strings.Repeat("x", 16385)}}}), http.StatusBadRequest},
		{"total scripts too large", mk(map[string]interface{}{"command": "python3 a.py", "scripts": []map[string]string{
			{"path": "/a", "content": strings.Repeat("x", 16384)}, {"path": "/b", "content": strings.Repeat("y", 16384)}, {"path": "/c", "content": "z"},
		}}), http.StatusBadRequest},
		{"uninspected negative", mk(map[string]interface{}{"command": "ls", "uninspected_scripts": -1}), http.StatusBadRequest},
		{"uninspected too large", mk(map[string]interface{}{"command": "ls", "uninspected_scripts": 21}), http.StatusBadRequest},
		{"invalid json", `{"command":`, http.StatusBadRequest},
		{"body too large", `{"command":"` + strings.Repeat("a", 140000) + `"}`, http.StatusRequestEntityTooLarge},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, w := newCtrlContext(http.MethodPost, "/api/shell/explain", tc.body, nil)
			h.Explain(c)
			if w.Code != tc.code {
				t.Fatalf("status = %d want %d body=%s", w.Code, tc.code, w.Body.String())
			}
		})
	}
}

func TestShellExplain_ModelFailuresNeverDefaultLow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	cases := []struct {
		name       string
		client     *capturingLLM
		timeout    time.Duration
		wantStatus int
	}{
		{"llm error", &capturingLLM{err: fmt.Errorf("boom")}, time.Second, http.StatusBadGateway},
		{"invalid json", &capturingLLM{content: "not json"}, time.Second, http.StatusBadGateway},
		{"invalid risk", &capturingLLM{content: `{"summary":"s","risk":"safe","reasons":[]}`}, time.Second, http.StatusBadGateway},
		{"empty summary", &capturingLLM{content: `{"summary":"  ","risk":"low","reasons":[]}`}, time.Second, http.StatusBadGateway},
		{"timeout", &capturingLLM{content: `{}`, delay: 200 * time.Millisecond}, 10 * time.Millisecond, http.StatusGatewayTimeout},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := NewShellExplainHandler(tc.client)
			h.timeout = tc.timeout
			c, w := newCtrlContext(http.MethodPost, "/api/shell/explain", `{"command":"ls"}`, nil)
			h.Explain(c)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d want %d body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			if strings.Contains(w.Body.String(), `"risk":"low"`) {
				t.Fatalf("failure must not return low risk: %s", w.Body.String())
			}
		})
	}
}

func TestShellExplain_UnauthorizedAndRateLimited(t *testing.T) {
	gin.SetMode(gin.TestMode)
	h := NewShellExplainHandler(&capturingLLM{content: `{"summary":"s","risk":"low","reasons":[]}`})
	c, w := newCtrlContext(http.MethodPost, "/api/shell/explain", `{"command":"ls"}`, nil)
	c.Set("user_id", "")
	h.Explain(c)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("missing user status = %d", w.Code)
	}

	h.limiter.limit = 2
	h.limiter.window = time.Minute
	for i := 0; i < 2; i++ {
		c, w = newCtrlContext(http.MethodPost, "/api/shell/explain", `{"command":"ls"}`, nil)
		h.Explain(c)
		if w.Code != http.StatusOK {
			t.Fatalf("call %d status = %d body=%s", i, w.Code, w.Body.String())
		}
	}
	c, w = newCtrlContext(http.MethodPost, "/api/shell/explain", `{"command":"ls"}`, nil)
	h.Explain(c)
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("third call status = %d want 429", w.Code)
	}
}

func TestShellExplainLimiter_WindowPruneAndEvictConcurrent(t *testing.T) {
	now := time.Unix(1000, 0)
	l := newShellExplainLimiter()
	l.limit = 2
	l.window = time.Minute
	l.maxKeys = 3
	l.pruneEvery = time.Second
	l.now = func() time.Time { return now }

	if !l.allow("u1") || !l.allow("u1") || l.allow("u1") {
		t.Fatal("fixed window limit broken")
	}
	now = now.Add(time.Minute + time.Second)
	if !l.allow("u1") {
		t.Fatal("window should reset after expiry")
	}
	// fill beyond maxKeys -> evict old
	now = now.Add(2 * time.Minute)
	for _, k := range []string{"a", "b", "c", "d"} {
		l.allow(k)
	}
	if len(l.entries) > l.maxKeys {
		t.Fatalf("entries = %d > maxKeys %d", len(l.entries), l.maxKeys)
	}
	// concurrent safety smoke
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 10; j++ {
				l.allow(fmt.Sprintf("user-%d", i))
			}
		}(i)
	}
	wg.Wait()
}

func TestParseShellExplainResponse_TruncatesAndSanitizes(t *testing.T) {
	r, err := parseShellExplainResponse(`prefix {"summary":"` + strings.Repeat("长", 300) + `","risk":"high","reasons":["` +
		strings.Repeat("因", 100) + `","a\tb","c\nd","e","f"]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len([]rune(r.Summary)) != 200 {
		t.Fatalf("summary runes = %d", len([]rune(r.Summary)))
	}
	if len(r.Reasons) != 3 || len([]rune(r.Reasons[0])) != 80 || r.Reasons[1] != "a b" || r.Reasons[2] != "c d" {
		t.Fatalf("reasons = %#v", r.Reasons)
	}
}

func captureShellExplainLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	oldOut := log.Writer()
	oldFlags := log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(oldOut)
		log.SetFlags(oldFlags)
	})
	return &buf
}

func logLineCount(buf *bytes.Buffer) int {
	trimmed := strings.TrimSpace(buf.String())
	if trimmed == "" {
		return 0
	}
	return strings.Count(trimmed, "\n") + 1
}

func TestShellExplain_LogsOnceAndNeverIncludesBody(t *testing.T) {
	gin.SetMode(gin.TestMode)
	const sentinel = "SHELL_SENTINEL_DO_NOT_LOG"
	cases := []struct {
		name       string
		body       string
		client     *capturingLLM
		timeout    time.Duration
		wantStatus int
	}{
		{
			name:       "invalid json",
			body:       `{"command":"` + sentinel,
			client:     &capturingLLM{content: `{"summary":"s","risk":"low","reasons":[]}`},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "validation failure",
			body:       `{"command":"echo ` + sentinel + `","workdir":"` + strings.Repeat("w", 1025) + `"}`,
			client:     &capturingLLM{content: `{"summary":"s","risk":"low","reasons":[]}`},
			wantStatus: http.StatusBadRequest,
		},
		{
			name:       "body too large",
			body:       `{"command":"` + strings.Repeat(sentinel, 8000) + `"}`,
			client:     &capturingLLM{content: `{"summary":"s","risk":"low","reasons":[]}`},
			wantStatus: http.StatusRequestEntityTooLarge,
		},
		{
			name:       "llm error",
			body:       `{"command":"echo ` + sentinel + `"}`,
			client:     &capturingLLM{err: fmt.Errorf("upstream boom")},
			wantStatus: http.StatusBadGateway,
		},
		{
			name:       "bad model output",
			body:       `{"command":"echo ` + sentinel + `"}`,
			client:     &capturingLLM{content: "not-json"},
			wantStatus: http.StatusBadGateway,
		},
		{
			name:       "timeout",
			body:       `{"command":"echo ` + sentinel + `"}`,
			client:     &capturingLLM{content: `{}`, delay: 200 * time.Millisecond},
			timeout:    10 * time.Millisecond,
			wantStatus: http.StatusGatewayTimeout,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			buf := captureShellExplainLog(t)
			h := NewShellExplainHandler(tc.client)
			if tc.timeout > 0 {
				h.timeout = tc.timeout
			}
			c, w := newCtrlContext(http.MethodPost, "/api/shell/explain", tc.body, nil)
			h.Explain(c)
			if w.Code != tc.wantStatus {
				t.Fatalf("status = %d want %d body=%s", w.Code, tc.wantStatus, w.Body.String())
			}
			if got := logLineCount(buf); got != 1 {
				t.Fatalf("log lines = %d, want 1: %q", got, buf.String())
			}
			if strings.Contains(buf.String(), sentinel) {
				t.Fatalf("log leaked request body/command: %q", buf.String())
			}
		})
	}
}
