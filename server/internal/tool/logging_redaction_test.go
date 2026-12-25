package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging/logtest"
	"xhan-helper/internal/model"
)

// LoggingWrapper 的 INPUT 只记字段名/长度：密码与正文值不进日志；大 payload 不解析。
func TestLoggingWrapperInputOmitsValues(t *testing.T) {
	inner := &governanceStubTool{
		name: "demo", fns: stubSchema("f"),
		run: func(*ExecuteContext, string, json.RawMessage) *Result {
			return &Result{Success: true, Data: json.RawMessage(`{}`)}
		},
	}
	var buf bytes.Buffer
	w := NewLoggingWrapper(inner, logtest.New(t, &buf))

	w.Execute(&ExecuteContext{}, "f", json.RawMessage(`{"password":"SECRET_PASSWORD","content":"SECRET_CONTENT"}`))
	out := buf.String()
	if strings.Contains(out, "SECRET_") {
		t.Fatalf("INPUT 日志泄漏参数值: %s", out)
	}
	if !strings.Contains(out, `"args_fields": ["content", "password"]`) {
		t.Fatalf("INPUT 日志应记字段名列表: %s", out)
	}
	if !strings.Contains(out, `"args_bytes":`) {
		t.Fatalf("INPUT 日志应记 args_bytes: %s", out)
	}

	// 超过 4096 字节：不解析、不复制，只记长度和跳过标记。
	buf.Reset()
	big := `{"content":"` + strings.Repeat("x", 5000) + `","secret":"SECRET_LARGE_VALUE"}`
	w.Execute(&ExecuteContext{}, "f", json.RawMessage(big))
	out = buf.String()
	if strings.Contains(out, "SECRET_") || strings.Contains(out, "args_fields") {
		t.Fatalf("大 payload 不应解析/打印字段: %s", out)
	}
	if !strings.Contains(out, `"args_parse_skipped": true`) || !strings.Contains(out, "args_bytes") {
		t.Fatalf("大 payload 应记跳过标记与长度: %s", out)
	}

	// 坏 JSON：只记长度与解析错误，不回显原值。
	buf.Reset()
	w.Execute(&ExecuteContext{}, "f", json.RawMessage(`{"password":"SECRET_BAD_JSON"`))
	out = buf.String()
	if strings.Contains(out, "SECRET_") {
		t.Fatalf("坏 JSON 日志泄漏原值: %s", out)
	}
}

// reminder 生成日志只记计数，不含提醒原文或模型生成文案。
func TestReminderGenerateLogsNoContent(t *testing.T) {
	tl, cleanup := setupReminderTool(t)
	defer cleanup()

	const (
		id      = "reminder-sentinel-1"
		content = "SECRET_REMINDER_CONTENT"
	)
	deadline := time.Now().Add(time.Hour)
	if err := tl.reminderRepo.Create(context.Background(), &model.Reminder{
		ID: id, UserID: "u1", Content: content, Deadline: deadline, Status: model.ReminderStatusGenerating,
	}); err != nil {
		t.Fatal(err)
	}
	tl.llmClient = &reminderRecordingLLM{responses: []llm.Message{
		{Content: `{"notification_body":"SECRET_GENERATED_BODY","trigger_message":"SECRET_GENERATED_TRIGGER"}`},
	}}

	logs := logtest.Capture(t)
	tl.generateContent(context.Background(), id, "u1", content, deadline)
	out := logs.String()
	if strings.Contains(out, "SECRET_") {
		t.Fatalf("reminder 生成日志泄漏正文: %s", out)
	}
	if !strings.Contains(out, "[reminder] generated content") {
		t.Fatalf("应记录生成完成日志: %s", out)
	}
}

// unified_search embedding 失败日志只记长度，不含查询文本。
func TestUnifiedSearchEmbedLogsNoQuery(t *testing.T) {
	ec := unifiedTestCtx()
	tl := NewUnifiedSearchTool(nil, errEmbedder{}, nil, nil, nil, nil, nil)

	logs := logtest.Capture(t)
	if res := tl.Execute(ec, "semantic_search", mustMarshal(t, map[string]any{"query": "SECRET_SINGLE_QUERY"})); res.Success {
		t.Fatalf("单查询 embedding 失败应报错, got %+v", res)
	}
	if strings.Contains(logs.String(), "SECRET_") {
		t.Fatalf("embed 错误日志泄漏查询: %s", logs.String())
	}

	logs.Reset()
	if res := tl.Execute(ec, "semantic_search", mustMarshal(t, map[string]any{"query": "SECRET_SUB_QUERY one"})); !res.Success {
		t.Fatalf("多子查询失败应降级, got %+v", res)
	}
	if strings.Contains(logs.String(), "SECRET_") {
		t.Fatalf("子查询失败日志泄漏查询: %s", logs.String())
	}
}
