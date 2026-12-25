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

func TestArkClient_FullPath(t *testing.T) {
	chunks := []string{
		`{"choices":[{"delta":{"reasoning_content":"想","encrypted_content":"enc"}}]}`,
		`{"choices":[{"delta":{"content":"答"},"index":0}]}`,
		`{"choices":[],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15,"prompt_tokens_details":{"cached_tokens":7}}}`,
		`[DONE]`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("auth header = %q", r.Header.Get("Authorization"))
		}
		var payload map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if strings.Contains(r.URL.Path, "/chat/completions") && payload["stream"] == true {
			w.Header().Set("Content-Type", "text/event-stream")
			for _, c := range chunks {
				io.WriteString(w, "data: "+c+"\n\n")
			}
			return
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"同步","reasoning_content":"r","encrypted_content":"e","tool_calls":[{"id":"c","function":{"name":"f","arguments":"{}"}}]}}],"usage":{"prompt_tokens":1,"completion_tokens":2,"total_tokens":3,"prompt_tokens_details":{"cached_tokens":1}}}`)
	}))
	defer srv.Close()

	cfg := config.LLMConfig{APIKey: "k", BaseURL: srv.URL, Model: "m", StrongModel: "s",
		HTTPTimeoutSecs: 5, StrongHTTPTimeoutSecs: 5}
	client := NewArkClient(cfg, "m")
	client.httpClient = srv.Client()
	if client.ModelName() != "m" {
		t.Fatalf("model = %q", client.ModelName())
	}
	events, err := client.Chat(context.Background(), &ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	var done *StreamEvent
	var text, thought strings.Builder
	for evt := range events {
		switch evt.Type {
		case "text_delta":
			text.WriteString(evt.Content)
		case "thought_delta":
			thought.WriteString(evt.Content)
		case "done":
			done = evt
		}
	}
	if text.String() != "答" || thought.String() != "想" || done == nil {
		t.Fatalf("stream = %q/%q %+v", text.String(), thought.String(), done)
	}
	if done.EncryptedContent != "enc" || done.Usage == nil || done.Usage.PromptCacheHitTokens != 7 || done.Usage.PromptCacheMissTokens != 3 {
		t.Fatalf("done = %+v usage=%+v", done, done.Usage)
	}

	msg, err := client.ChatSync(context.Background(), &ChatRequest{})
	if err != nil || msg.Content != "同步" || msg.EncryptedContent != "e" || len(msg.ToolCalls) != 1 || msg.Usage.TotalTokens != 3 {
		t.Fatalf("ChatSync = %+v %v", msg, err)
	}
	raw, err := client.ChatWithRawJSON(context.Background(), json.RawMessage(`{"messages":[]}`))
	if err != nil || raw.Content != "同步" {
		t.Fatalf("raw = %+v %v", raw, err)
	}
	if _, err := client.ChatWithRawJSON(context.Background(), json.RawMessage(`{`)); err == nil {
		t.Fatal("bad raw json must fail")
	}

	if got := client.BuildSystemPrompt("base", nil); got != "base" {
		t.Fatalf("prompt no tools = %q", got)
	}
	if got := client.BuildSystemPrompt("base", []ToolDefinition{{Name: "t", Functions: []FuncDef{{Name: "f", Description: "d"}}}}); !strings.Contains(got, "f: d") {
		t.Fatalf("prompt tools = %q", got)
	}
}

func TestArkClient_Builders(t *testing.T) {
	client := &ArkClient{model: "m"}
	req := &ChatRequest{
		SystemPrompt: "sys",
		Thinking:     boolPtr(true), Temperature: floatPtr(0.5), MaxTokens: intPtr(100),
		Messages: []Message{
			{Role: "assistant", Content: "c", ReasoningContent: "r", EncryptedContent: "e",
				ToolCalls: []ToolCall{{ID: "c", Function: ToolCallFunction{Name: "f", Arguments: "{}"}}}},
			{Role: "tool", Content: "out", ToolCallID: "c"},
			{Role: "user", Content: ""},
		},
		Tools: []ToolDefinition{{Name: "t", Functions: []FuncDef{{Name: "f"}}}},
	}
	msgs := client.buildMessages(req)
	if len(msgs) != 3 {
		t.Fatalf("messages = %+v", msgs)
	}
	if msgs[1]["encrypted_content"] != "e" || msgs[1]["reasoning_content"] != "r" {
		t.Fatalf("assistant fields lost: %+v", msgs[1])
	}
	payload := map[string]interface{}{}
	client.fillParams(payload, req)
	client.fillTools(payload, req)
	if payload["thinking"].(map[string]string)["type"] != "enabled" || payload["temperature"] != 0.5 || payload["max_tokens"] != 100 {
		t.Fatalf("params = %+v", payload)
	}
	tools := payload["tools"].([]map[string]interface{})
	if len(tools) != 1 || tools[0]["function"].(map[string]interface{})["name"] != "t__f" {
		t.Fatalf("tools = %+v", tools)
	}
	body, _ := client.buildSyncBody(req)
	if !strings.Contains(string(body), `"stream":false`) {
		t.Fatalf("sync body = %s", body)
	}
	streamBody, _ := client.buildStreamBody(req)
	var streamPayload map[string]interface{}
	if err := json.Unmarshal(streamBody, &streamPayload); err != nil {
		t.Fatalf("stream body: %v", err)
	}
	opts, _ := streamPayload["stream_options"].(map[string]interface{})
	if streamPayload["stream"] != true || opts["include_usage"] != true {
		t.Fatalf("stream body must keep include_usage: %+v", streamPayload)
	}

	// usage 映射：顶层字段优先，缺失时用 cached_tokens 推导。
	u := &arkUsageDetails{PromptTokens: 10, PromptTokensDetails: &struct {
		CachedTokens int `json:"cached_tokens"`
	}{CachedTokens: 4}}
	usage := toArkUsage(u)
	if usage.PromptCacheHitTokens != 4 || usage.PromptCacheMissTokens != 6 {
		t.Fatalf("usage = %+v", usage)
	}
	if toArkUsage(nil) != nil {
		t.Fatal("nil usage should map to nil")
	}
}

func TestArkClient_Errors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		io.WriteString(w, "no key")
	}))
	defer srv.Close()
	client := &ArkClient{baseURL: srv.URL, model: "m", apiKey: "k", httpClient: srv.Client()}
	if _, err := client.Chat(context.Background(), &ChatRequest{}); err == nil {
		t.Fatal("stream status must fail")
	}
	if _, err := client.ChatSync(context.Background(), &ChatRequest{}); err == nil {
		t.Fatal("sync status must fail")
	}
	if _, err := client.ChatWithRawJSON(context.Background(), json.RawMessage(`{"messages":[]}`)); err == nil {
		t.Fatal("raw status must fail")
	}
}

func TestDoubaoClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var payload map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if payload["model"] != "db" {
			t.Errorf("model = %v", payload["model"])
		}
		io.WriteString(w, `{"choices":[{"message":{"content":"你好"}}]}`)
	}))
	defer srv.Close()

	cfg := config.LLMConfig{APIKey: "k", BaseURL: srv.URL, Model: "db"}
	client := NewDoubao(cfg)
	client.httpClient = srv.Client()
	if client.ModelName() != "db" {
		t.Fatal("model name")
	}
	events, err := client.Chat(context.Background(), &ChatRequest{Messages: []Message{{Role: "user", Content: "hi"}}})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	var text strings.Builder
	var gotDone bool
	for evt := range events {
		if evt.Type == "text_delta" {
			text.WriteString(evt.Content)
		}
		if evt.Type == "done" {
			gotDone = true
		}
	}
	if text.String() != "你好" || !gotDone {
		t.Fatalf("stream = %q done=%v", text.String(), gotDone)
	}
	msg, err := client.ChatSync(context.Background(), &ChatRequest{})
	if err != nil || msg.Content != "你好" {
		t.Fatalf("sync = %+v %v", msg, err)
	}
	if _, err := client.ChatWithRawJSON(context.Background(), nil); err == nil {
		t.Fatal("doubao raw json should be unimplemented")
	}

	// buildBody：默认 system prompt + tool role 归一为 user + 空消息过滤。
	body, _ := client.buildBody(&ChatRequest{Messages: []Message{
		{Role: "user", Content: "hi"},
		{Role: "tool", Content: "result"},
		{Role: "assistant", Content: ""},
	}})
	var payload struct {
		Messages []map[string]string `json:"messages"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		t.Fatalf("body: %v", err)
	}
	if len(payload.Messages) != 3 || payload.Messages[0]["content"] != defaultSystemPrompt || payload.Messages[2]["role"] != "user" {
		t.Fatalf("messages = %+v", payload.Messages)
	}

	if prompt := client.BuildSystemPrompt("base", nil); !strings.Contains(prompt, "当前时间") {
		t.Fatalf("prompt no tools = %q", prompt)
	}
	tools := []ToolDefinition{
		{
			Name: "t",
			Functions: []FuncDef{
				{
					Name: "f", Description: "d",
					Parameters: map[string]interface{}{
						"properties": map[string]interface{}{
							"a": map[string]interface{}{"type": "string", "description": "aa", "enum": []interface{}{"x", "y"}},
						},
						"required": []interface{}{"a"},
					},
				},
			},
		},
	}
	if prompt := client.BuildSystemPrompt("base", tools); !strings.Contains(prompt, "a (string (必填))") || !strings.Contains(prompt, "x/y") {
		t.Fatalf("prompt tools = %q", prompt)
	}
}

func TestDoubaoClient_Errors(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, "boom")
	}))
	defer srv.Close()
	client := NewDoubao(config.LLMConfig{APIKey: "k", BaseURL: srv.URL, Model: "d"})
	client.httpClient = srv.Client()
	if _, err := client.ChatSync(context.Background(), &ChatRequest{}); err == nil {
		t.Fatal("status must fail")
	}
	// 解析失败：200 但不是合法 JSON。
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "not-json")
	}))
	defer bad.Close()
	client = NewDoubao(config.LLMConfig{APIKey: "k", BaseURL: bad.URL, Model: "d"})
	client.httpClient = bad.Client()
	if _, err := client.ChatSync(context.Background(), &ChatRequest{}); err == nil {
		t.Fatal("parse error must fail")
	}
}

func TestFilesClient(t *testing.T) {
	if NewFilesClient("k", "").baseURL != "https://api.deepseek.com" {
		t.Fatal("default files base URL")
	}
	var gotPurpose string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("multipart: %v", err)
		}
		gotPurpose = r.FormValue("purpose")
		io.WriteString(w, `{"id":"file-1","object":"file"}`)
	}))
	defer srv.Close()
	id, err := NewFilesClient("k", srv.URL).Upload(context.Background(), "a.png", []byte("data"))
	if err != nil || id != "file-1" || gotPurpose != "user_data" {
		t.Fatalf("upload = %q purpose=%q err=%v", id, gotPurpose, err)
	}

	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":{"message":"SECRET_FILES_BODY"}}`)
	}))
	defer fail.Close()
	if _, err := NewFilesClient("k", fail.URL).Upload(context.Background(), "a", nil); err == nil ||
		!strings.Contains(err.Error(), "status 400") || !strings.Contains(err.Error(), "body_len=") ||
		strings.Contains(err.Error(), "SECRET_FILES_BODY") {
		t.Fatalf("upload fail 应只记状态与长度: %v", err)
	}

	empty := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{}`)
	}))
	defer empty.Close()
	if _, err := NewFilesClient("k", empty.URL).Upload(context.Background(), "a", nil); err == nil {
		t.Fatal("empty file id must fail")
	}
	badJSON := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "not-json")
	}))
	defer badJSON.Close()
	if _, err := NewFilesClient("k", badJSON.URL).Upload(context.Background(), "a", nil); err == nil {
		t.Fatal("bad json must fail")
	}
}

func TestEmbedderAndSerialization(t *testing.T) {
	if e := NewEmbedder("k", "", ""); e.baseURL == "" || e.model == "" || e.ModelName() == "" {
		t.Fatalf("defaults = %+v", e)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer k" {
			t.Errorf("auth = %q", r.Header.Get("Authorization"))
		}
		io.WriteString(w, `{"data":{"embedding":[0.1,0.2]}}`)
	}))
	defer srv.Close()
	e := NewEmbedder("k", srv.URL, "m")
	e.httpClient = srv.Client()
	vec, err := e.Embed(context.Background(), "文本")
	if err != nil || len(vec) != 2 || vec[1] != 0.2 {
		t.Fatalf("embed = %v %v", vec, err)
	}
	if got := EmbeddingToString(vec); got != "[0.1,0.2]" {
		t.Fatalf("to string = %q", got)
	}
	if back, err := StringToEmbedding("[0.1,0.2]"); err != nil || len(back) != 2 {
		t.Fatalf("from string = %v %v", back, err)
	}
	if _, err := StringToEmbedding("bad"); err == nil {
		t.Fatal("bad embedding json must fail")
	}

	fail := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, "boom")
	}))
	defer fail.Close()
	e = NewEmbedder("k", fail.URL, "m")
	e.httpClient = fail.Client()
	if _, err := e.Embed(context.Background(), "x"); err == nil {
		t.Fatal("status must fail")
	}
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, "not-json")
	}))
	defer bad.Close()
	e = NewEmbedder("k", bad.URL, "m")
	e.httpClient = bad.Client()
	if _, err := e.Embed(context.Background(), "x"); err == nil {
		t.Fatal("parse must fail")
	}
}

func TestFactoryAndClaudeStub(t *testing.T) {
	cfg := config.LLMConfig{Provider: "doubao", APIKey: "k", BaseURL: "http://x", Model: "m"}
	c, err := NewClient(cfg)
	if err != nil || c.ModelName() != "m" {
		t.Fatalf("doubao client = %+v %v", c, err)
	}
	cfg.Provider = "deepseek"
	if c, err = NewClient(cfg); err != nil || c.ModelName() != "m" {
		t.Fatalf("deepseek client = %+v %v", c, err)
	}
	cfg.Provider = "ark"
	cfg.StrongModel = "s"
	if c, err = NewClient(cfg); err != nil || c.ModelName() != "m" {
		t.Fatalf("ark client = %+v %v", c, err)
	}
	cfg.Provider = "claude"
	if c, err = NewClient(cfg); err != nil {
		t.Fatalf("claude client: %v", err)
	}
	cfg.Provider = "unknown"
	if _, err = NewClient(cfg); err == nil {
		t.Fatal("unknown provider must fail")
	}

	cfg.Provider = "deepseek"
	if c, err = NewStrongClient(cfg); err != nil || c.ModelName() != "s" {
		t.Fatalf("deepseek strong = %+v %v", c, err)
	}
	cfg.StrongModel = ""
	if c, err = NewStrongClient(cfg); err != nil || c.ModelName() != "m" {
		t.Fatalf("deepseek strong fallback = %+v %v", c, err)
	}
	cfg.Provider = "ark"
	cfg.StrongModel = "s"
	if c, err = NewStrongClient(cfg); err != nil || c.ModelName() != "s" {
		t.Fatalf("ark strong = %+v %v", c, err)
	}
	cfg.Provider = "doubao"
	if c, err = NewStrongClient(cfg); err != nil || c != nil {
		t.Fatalf("doubao strong = %+v %v", c, err)
	}
	cfg.Provider = "claude"
	if c, err = NewStrongClient(cfg); err != nil || c != nil {
		t.Fatalf("claude strong = %+v %v", c, err)
	}

	claude := NewClaude(cfg)
	if claude.ModelName() == "" {
		t.Fatal("claude model name")
	}
	if _, err := claude.Chat(context.Background(), nil); err == nil {
		t.Fatal("claude Chat should be stub")
	}
	if _, err := claude.ChatSync(context.Background(), nil); err == nil {
		t.Fatal("claude ChatSync should be stub")
	}
	if _, err := claude.ChatWithRawJSON(context.Background(), nil); err == nil {
		t.Fatal("claude raw should be stub")
	}
	if got := claude.BuildSystemPrompt("base", nil); got == "" {
		t.Fatal("claude prompt empty")
	}
}

func boolPtr(b bool) *bool        { return &b }
func floatPtr(f float64) *float64 { return &f }
func intPtr(i int) *int           { return &i }
