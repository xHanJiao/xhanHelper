package llm

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"xhan-helper/internal/config"
	"xhan-helper/internal/logging/logtest"
)

// StatusError.Error 只暴露状态码；响应正文留在 Body 供 overflow 判定，不进 err.Error() 日志链。
func TestStatusError_ErrorOmitsBody(t *testing.T) {
	err := &StatusError{Code: 400, Body: `{"error":{"message":"SECRET_BODY max context length"}}`}
	if strings.Contains(err.Error(), "SECRET_BODY") {
		t.Fatalf("Error() 泄漏响应正文: %q", err.Error())
	}
	if err.Error() != "status 400" {
		t.Fatalf("Error() = %q, want status 400", err.Error())
	}
	if !IsContextOverflowError(err) {
		t.Fatal("去掉正文后 overflow 判定仍应命中")
	}
}

// Embedder 日志与非 200 错误都不能带 API Key、输入文本或响应正文。
func TestEmbedderLogsNoSecretsOrContent(t *testing.T) {
	const apiKey = "SECRET_EMBED_KEY"
	const input = "SECRET_USER_INPUT_TEXT"
	const respBody = `{"error":"SECRET_RESPONSE_BODY"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+apiKey {
			t.Errorf("Authorization = %q", got)
		}
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(respBody))
	}))
	defer srv.Close()

	logs := logtest.Capture(t)
	e := NewEmbedder(apiKey, srv.URL, "embed-model")
	_, err := e.Embed(context.Background(), input)
	if err == nil {
		t.Fatal("非 200 应返回错误")
	}
	if !strings.Contains(err.Error(), "500") || !strings.Contains(err.Error(), "body_len=") {
		t.Fatalf("错误应只含状态码和 body 长度: %v", err)
	}
	got := logs.String()
	if !strings.Contains(got, "[embed] request") || !strings.Contains(got, "text_chars") {
		t.Fatalf("缺少请求日志或长度字段: %s", got)
	}
	for _, secret := range []string{apiKey, input, respBody, "SECRET_"} {
		if strings.Contains(got, secret) || strings.Contains(err.Error(), secret) {
			t.Fatalf("日志或错误泄漏 %q:\nlog=%s\nerr=%v", secret, got, err)
		}
	}
}

// Embedder 成功路径日志也仅保留长度/维度，不落输入文本。
func TestEmbedderSuccessLogsLengthOnly(t *testing.T) {
	const input = "SECRET_SUCCESS_INPUT"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"data":{"embedding":[0.1,0.2]}}`))
	}))
	defer srv.Close()

	logs := logtest.Capture(t)
	e := NewEmbedder("SECRET_KEY", srv.URL, "embed-model")
	vec, err := e.Embed(context.Background(), input)
	if err != nil || len(vec) != 2 {
		t.Fatalf("Embed() = %v, %v", vec, err)
	}
	got := logs.String()
	if strings.Contains(got, input) || strings.Contains(got, "SECRET_KEY") {
		t.Fatalf("成功日志泄漏输入或 key: %s", got)
	}
	if !strings.Contains(got, `"dim": 2`) || !strings.Contains(got, "text_chars") {
		t.Fatalf("成功日志缺少摘要字段: %s", got)
	}
}

// Doubao 非 200 错误的日志与返回值只保留状态码/长度，不带用户输入、API Key 或响应正文。
func TestDoubaoNon200OmitsContent(t *testing.T) {
	const apiKey = "SECRET_DOUBAO_KEY"
	const input = "SECRET_DOUBAO_INPUT"
	const respBody = `{"error":"SECRET_DOUBAO_RESPONSE"}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+apiKey {
			t.Errorf("Authorization = %q", got)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode request: %v", err)
		}
		w.WriteHeader(http.StatusBadGateway)
		_, _ = w.Write([]byte(respBody))
	}))
	defer srv.Close()

	logs := logtest.Capture(t)
	client := NewDoubao(config.LLMConfig{APIKey: apiKey, Model: "d", BaseURL: srv.URL})
	_, err := client.ChatSync(context.Background(), &ChatRequest{
		Messages: []Message{{Role: "user", Content: input}},
	})
	if err == nil {
		t.Fatal("非 200 应返回错误")
	}
	if !strings.Contains(err.Error(), "502") || !strings.Contains(err.Error(), "body_len=") {
		t.Fatalf("错误应只含状态码和 body 长度: %v", err)
	}
	got := logs.String()
	for _, secret := range []string{apiKey, input, respBody, "SECRET_"} {
		if strings.Contains(got, secret) || strings.Contains(err.Error(), secret) {
			t.Fatalf("日志或错误泄漏 %q:\nlog=%s\nerr=%v", secret, got, err)
		}
	}
}

// Doubao 成功路径日志只记长度，响应正文不回显到日志。
func TestDoubaoSuccessLogsLengthOnly(t *testing.T) {
	const content = "SECRET_MODEL_OUTPUT"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"` + content + `"}}]}`))
	}))
	defer srv.Close()

	logs := logtest.Capture(t)
	client := NewDoubao(config.LLMConfig{APIKey: "SECRET_KEY", Model: "d", BaseURL: srv.URL})
	msg, err := client.ChatSync(context.Background(), &ChatRequest{
		Messages: []Message{{Role: "user", Content: "SECRET_INPUT"}},
	})
	if err != nil || msg.Content != content {
		t.Fatalf("ChatSync() = %+v, %v", msg, err)
	}
	got := logs.String()
	if strings.Contains(got, content) || strings.Contains(got, "SECRET_INPUT") || strings.Contains(got, "SECRET_KEY") {
		t.Fatalf("成功日志泄漏内容或 key: %s", got)
	}
}
