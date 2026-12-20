package llm

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"xhan-helper/internal/config"
)

func newFlashForServer(srv *httptest.Server) *FlashClient {
	return &FlashClient{
		baseClient: &baseClient{apiKey: "k", baseURL: srv.URL, httpClient: srv.Client()},
		model:      "flash",
	}
}

func TestDeepSeekFlush_ChatStream(t *testing.T) {
	chunks := []string{
		`{"choices":[{"delta":{"reasoning_content":"思考"},"index":0}]}`,
		`{"choices":[{"delta":{"content":"你"}}]}`,
		`{"choices":[{"delta":{"content":"好"}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"id":"call_1","type":"function","function":{"name":"note__query","arguments":""}}]}}]}`,
		`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"q\":1}"}}]}}]}`,
		`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_cache_hit_tokens":4,"prompt_cache_miss_tokens":6}}`,
		`[DONE]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" || r.Header.Get("Content-Type") != "application/json" {
			t.Errorf("headers missing: %v", r.Header)
		}
		var payload map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if payload["stream"] != true || payload["model"] != "flash" {
			t.Errorf("payload = %+v", payload)
		}
		w.Header().Set("Content-Type", "text/event-stream")
		for _, c := range chunks {
			io.WriteString(w, "data: "+c+"\n\n")
		}
	}))
	defer srv.Close()

	client := newFlashForServer(srv)
	events, err := client.Chat(context.Background(), &ChatRequest{
		SystemPrompt: "sys", Messages: []Message{{Role: "user", Content: "hi"}},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	var text, reasoning strings.Builder
	var done *StreamEvent
	for evt := range events {
		switch evt.Type {
		case "text_delta":
			text.WriteString(evt.Content)
		case "thought_delta":
			reasoning.WriteString(evt.Content)
		case "done":
			done = evt
		}
	}
	if text.String() != "你好" || reasoning.String() != "思考" {
		t.Fatalf("text=%q reasoning=%q", text.String(), reasoning.String())
	}
	if done == nil || done.Usage == nil || done.Usage.TotalTokens != 15 || done.Usage.PromptCacheHitTokens != 4 {
		t.Fatalf("done = %+v", done)
	}
	if len(done.ToolCalls) != 1 || done.ToolCalls[0].Function.Name != "note__query" || done.ToolCalls[0].Function.Arguments != `{"q":1}` {
		t.Fatalf("tool calls = %+v", done.ToolCalls)
	}
	if done.RequestJSON == nil || done.ResponseJSON == nil {
		t.Fatal("request/response JSON missing")
	}
}

func TestDeepSeek_ChatStreamStatusError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadGateway)
		io.WriteString(w, "upstream down")
	}))
	defer srv.Close()
	if _, err := newFlashForServer(srv).Chat(context.Background(), &ChatRequest{}); err == nil {
		t.Fatal("status error must surface")
	}
}

func TestDeepSeek_ChatSyncAndRawJSON(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if payload["stream"] != false {
			t.Errorf("sync payload stream = %v", payload["stream"])
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"hi","reasoning_content":"r","tool_calls":[{"id":"c1","function":{"name":"f","arguments":"{}"}}]}}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3}}`)
	}))
	defer srv.Close()
	client := newFlashForServer(srv)
	msg, err := client.ChatSync(context.Background(), &ChatRequest{})
	if err != nil {
		t.Fatalf("ChatSync: %v", err)
	}
	if msg.Content != "hi" || msg.ReasoningContent != "r" || len(msg.ToolCalls) != 1 || msg.Usage.TotalTokens != 3 {
		t.Fatalf("msg = %+v", msg)
	}
	if msg.RequestJSON == nil || msg.ResponseJSON == nil {
		t.Fatal("sync JSON missing")
	}

	raw, err := client.ChatWithRawJSON(context.Background(), json.RawMessage(`{"model":"x","messages":[]}`))
	if err != nil {
		t.Fatalf("raw: %v", err)
	}
	if raw.Content != "hi" || raw.RequestJSON == nil {
		t.Fatalf("raw msg = %+v", raw)
	}
	if _, err := client.ChatWithRawJSON(context.Background(), json.RawMessage(`{`)); err == nil {
		t.Fatal("bad raw JSON must fail")
	}
}

func TestDeepSeek_ThinkingEffortSerialization(t *testing.T) {
	enabled, disabled := true, false
	cases := []struct {
		name        string
		thinking    *bool
		effort      string
		wants       []string
		notContains []string
	}{
		{
			name: "low enabled", thinking: &enabled, effort: "low",
			wants: []string{`"thinking":{"type":"enabled"}`, `"reasoning_effort":"low"`},
		},
		{
			name: "high enabled", thinking: &enabled, effort: "high",
			wants: []string{`"thinking":{"type":"enabled"}`, `"reasoning_effort":"high"`},
		},
		{
			name: "max enabled", thinking: &enabled, effort: "max",
			wants: []string{`"thinking":{"type":"enabled"}`, `"reasoning_effort":"max"`},
		},
		{
			name: "none disabled", thinking: &disabled, effort: "",
			wants:       []string{`"thinking":{"type":"disabled"}`},
			notContains: []string{`"reasoning_effort"`},
		},
		{
			name: "nil keeps api default", thinking: nil, effort: "",
			notContains: []string{`"thinking"`, `"reasoning_effort"`},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := &ChatRequest{
				Messages: []Message{{Role: "user", Content: "hi"}},
				Thinking: tc.thinking,
				Effort:   tc.effort,
			}
			stream, _ := buildStreamBody(req, "m")
			syncBody, _ := buildSyncBody(req, "m")
			for label, body := range map[string][]byte{"stream": stream, "sync": syncBody} {
				for _, want := range tc.wants {
					if !strings.Contains(string(body), want) {
						t.Errorf("%s body missing %s: %s", label, want, body)
					}
				}
				for _, bad := range tc.notContains {
					if strings.Contains(string(body), bad) {
						t.Errorf("%s body should not contain %s: %s", label, bad, body)
					}
				}
			}
		})
	}
}

func TestDeepSeek_BuildersAndSystemPrompts(t *testing.T) {
	temp, max := 0.7, 100
	thinking := true
	req := &ChatRequest{
		SystemPrompt: "sys", Temperature: &temp, MaxTokens: &max, Thinking: &thinking,
		Effort: "high", UserID: "u1",
		Messages: []Message{
			{Role: "user", Content: "hi", Images: []ImageRef{{FileID: "file-1"}, {}}},
			{Role: "assistant", ToolCalls: []ToolCall{{ID: "c", Function: ToolCallFunction{Name: "f", Arguments: "{}"}}}},
			{Role: "tool", Content: "out", ToolCallID: "c"},
		},
		Tools: []ToolDefinition{{Name: "note", Functions: []FuncDef{{Name: "q", Parameters: map[string]interface{}{"type": "object"}}}}},
	}
	body, _ := buildStreamBody(req, "m")
	if !strings.Contains(string(body), `"thinking":{"type":"enabled"}`) || !strings.Contains(string(body), `"reasoning_effort":"high"`) {
		t.Fatalf("stream body missing thinking/effort: %s", body)
	}
	if !strings.Contains(string(body), `"note__q"`) || !strings.Contains(string(body), `"user_id":"u1"`) {
		t.Fatalf("stream body missing tools/user: %s", body)
	}
	syncBody, _ := buildSyncBody(req, "m")
	if !strings.Contains(string(syncBody), `"stream":false`) {
		t.Fatalf("sync body = %s", syncBody)
	}
	legacy := buildRequest(req, "m", true)
	b, _ := io.ReadAll(legacy)
	if !strings.Contains(string(b), `"reasoning_effort":"high"`) {
		t.Fatalf("legacy body = %s", b)
	}

	blocks := buildContentBlocks("text", []ImageRef{{FileID: "f1"}, {}})
	if len(blocks) != 2 || blocks[0]["type"] != "text" || blocks[1]["type"] != "file" {
		t.Fatalf("blocks = %+v", blocks)
	}
	if len(buildContentBlocks("", nil)) != 0 {
		t.Fatal("empty blocks expected")
	}

	flash := &FlashClient{model: "f"}
	if flash.ModelName() != "f" {
		t.Fatal("flash model name")
	}
	if got := flash.BuildSystemPrompt("base", nil); got != "base" {
		t.Fatalf("flash no tools = %q", got)
	}
	if got := flash.BuildSystemPrompt("base", req.Tools); !strings.Contains(got, "note__q") && !strings.Contains(got, "q: ") {
		t.Fatalf("flash prompt = %q", got)
	}
	pro := &ProClient{model: "p"}
	if got := pro.BuildSystemPrompt("base", nil); got != "base" {
		t.Fatalf("pro no tools = %q", got)
	}
	if got := pro.BuildSystemPrompt("base", req.Tools); !strings.Contains(got, "q: ") {
		t.Fatalf("pro prompt = %q", got)
	}
}

func TestDeepSeek_CollectStreamAndParse(t *testing.T) {
	ch := make(chan *StreamEvent, 3)
	req := "req"
	resp := "resp"
	ch <- &StreamEvent{Type: "text_delta", Content: "a"}
	ch <- &StreamEvent{Type: "thought_delta", Content: "b"}
	ch <- &StreamEvent{Type: "done", ToolCalls: []ToolCall{{ID: "c"}}, RequestJSON: &req, ResponseJSON: &resp}
	close(ch)
	msg := collectStream(ch)
	if msg.Content != "a" || msg.ReasoningContent != "b" || len(msg.ToolCalls) != 1 || *msg.RequestJSON != req {
		t.Fatalf("collected = %+v", msg)
	}

	if got, err := parseChatResponse([]byte(`{"choices":[{"message":{"content":"ok"}}]}`)); err != nil || got != "ok" {
		t.Fatalf("parse = %q %v", got, err)
	}
	if _, err := parseChatResponse([]byte(`{"error":{"message":"boom"}}`)); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("api error = %v", err)
	}
	if _, err := parseChatResponse([]byte(`{"choices":[]}`)); err == nil {
		t.Fatal("no choices must fail")
	}
	if _, err := parseChatResponse([]byte(`{`)); err == nil {
		t.Fatal("bad json must fail")
	}
}

func TestDeepSeek_Constructors(t *testing.T) {
	cfg := config.LLMConfig{APIKey: "k", BaseURL: "http://x", Model: "m", StrongModel: "p",
		HTTPTimeoutSecs: 1, StrongHTTPTimeoutSecs: 2}
	f := NewFlashClient(cfg)
	if f.ModelName() != "m" || f.apiKey != "k" || f.baseURL != "http://x" {
		t.Fatalf("flash = %+v", f)
	}
	p := NewProClient(cfg, "p")
	if p.ModelName() != "p" || p.apiKey != "k" {
		t.Fatalf("pro = %+v", p)
	}
}

func TestDeepSeek_ProClientMethods(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if payload["stream"] == true {
			th, _ := payload["thinking"].(map[string]interface{})
			if th == nil || th["type"] != "enabled" {
				t.Errorf("Pro.Chat should default thinking enabled: %+v", payload["thinking"])
			}
			w.Header().Set("Content-Type", "text/event-stream")
			io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"}}]}\n\ndata: [DONE]\n\n")
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"sync"}}]}`)
	}))
	defer srv.Close()
	pro := &ProClient{baseClient: &baseClient{apiKey: "k", baseURL: srv.URL, httpClient: srv.Client()}, model: "p"}
	events, err := pro.Chat(context.Background(), &ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("Pro.Chat: %v", err)
	}
	var text string
	for evt := range events {
		if evt.Type == "text_delta" {
			text += evt.Content
		}
	}
	if text != "ok" {
		t.Fatalf("Pro.Chat text = %q", text)
	}
	if msg, err := pro.ChatSync(context.Background(), &ChatRequest{}); err != nil || msg.Content != "sync" {
		t.Fatalf("Pro.ChatSync = %+v %v", msg, err)
	}
	if msg, err := pro.ChatWithRawJSON(context.Background(), json.RawMessage(`{"messages":[]}`)); err != nil || msg.Content != "sync" {
		t.Fatalf("Pro.ChatWithRawJSON = %+v %v", msg, err)
	}
}
