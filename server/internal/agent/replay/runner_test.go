package replay

import (
	"context"
	"strings"
	"testing"

	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

func TestNewRunner(t *testing.T) {
	pb := promptbuilder.NewPromptBuilder("base", tool.NewRegistry(), nil, false)
	r := NewRunner(&RunnerConfig{PromptBuilder: pb, MaxIterations: 6, ToolMaxConcurrency: 2})
	if r.promptBuilder != pb || r.maxIterations != 6 || r.toolMaxConcurrency != 2 {
		t.Fatalf("runner = %+v", r)
	}
}

func TestCollectEvents(t *testing.T) {
	r := &Runner{}
	events := make(chan *llm.StreamEvent, 10)
	events <- &llm.StreamEvent{Type: "tool_call", Content: `{"tool":"note","function":"query","args":{"q":1}}`}
	events <- &llm.StreamEvent{Type: "tool_result", Content: `{"ok":true}`}
	events <- &llm.StreamEvent{Type: "tool_result", Content: `{"second":true}`}
	events <- &llm.StreamEvent{Type: "text_delta", Content: "你好"}
	events <- &llm.StreamEvent{Type: "thought_delta", Content: "思考"}
	events <- &llm.StreamEvent{Type: "thought_done"}
	events <- &llm.StreamEvent{Type: "thought_delta", Content: "未完"}
	close(events)
	res := r.collectEvents("conv", events)
	if res.ConversationID != "conv" || res.Reply != "你好" {
		t.Fatalf("result = %+v", res)
	}
	if len(res.ToolCalls) != 1 || res.ToolCalls[0].Tool != "note" || string(res.ToolCalls[0].Result) != `{"ok":true}` {
		t.Fatalf("tool calls = %+v", res.ToolCalls)
	}
	if len(res.Reasoning) != 2 || res.Reasoning[0] != "思考" || res.Reasoning[1] != "未完" {
		t.Fatalf("reasoning = %+v", res.Reasoning)
	}

	// 坏 tool_call JSON 被忽略；error 事件提前结束。
	events = make(chan *llm.StreamEvent, 4)
	events <- &llm.StreamEvent{Type: "tool_call", Content: "not-json"}
	events <- &llm.StreamEvent{Type: "error", Error: "boom"}
	events <- &llm.StreamEvent{Type: "text_delta", Content: "after"}
	close(events)
	res = r.collectEvents("c", events)
	if len(res.ToolCalls) != 0 || res.Reply != "" {
		t.Fatalf("error should stop collection: %+v", res)
	}
}

func TestPreview(t *testing.T) {
	pb := promptbuilder.NewPromptBuilder("base prompt", tool.NewRegistry(), nil, false)
	r := NewRunner(&RunnerConfig{PromptBuilder: pb})
	anchor := &model.Message{ID: "msg00001", UserID: "u1", ConversationID: "c1", Content: "你好"}
	preview, err := r.Preview(context.Background(), anchor, nil, &Config{SkipRetrieval: true})
	if err != nil {
		t.Fatalf("Preview: %v", err)
	}
	if !strings.Contains(preview.SystemPrompt, "base prompt") {
		t.Fatalf("system prompt = %q", preview.SystemPrompt)
	}
	if len(preview.Messages) != 1 || preview.Messages[0].Content != "你好" {
		t.Fatalf("messages = %+v", preview.Messages)
	}

	// prompt builder 为空（未接线）时 panic 是预期；这里只验证正常路径不返回 trace。
	if preview.Trace != nil {
		t.Fatalf("skip_retrieval should not produce trace: %+v", preview.Trace)
	}
}
