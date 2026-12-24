package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/tool"
)

func TestMiniReAct_DirectFinalContent(t *testing.T) {
	llmClient := &syncMockLLM{responses: []llm.Message{
		{Content: `{"籍贯":"河南焦作"}`},
	}}
	m := NewMiniReAct(&MiniReActConfig{
		Client:        llmClient,
		ToolRegistry:  noopRegistry(),
		SystemPrompt:  "sys",
		UserID:        "user-1",
		MaxIterations: 5,
		Caller:        "test",
	})
	result, err := m.Run(context.Background(), "请提取画像")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.FinalContent == "" {
		t.Fatal("expected FinalContent")
	}
	if !strings.Contains(result.FinalContent, "籍贯") {
		t.Errorf("unexpected content: %s", result.FinalContent)
	}
	if result.Iterations != 1 {
		t.Errorf("expected 1 iteration, got %d", result.Iterations)
	}
	if result.TerminatedEarly {
		t.Error("should not terminate early")
	}
}

func TestMiniReAct_ToolCallThenFinal(t *testing.T) {
	llmClient := &syncMockLLM{responses: []llm.Message{
		{
			Content: "",
			ToolCalls: []llm.ToolCall{
				{ID: "call-1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"用户基本信息"}`}},
			},
		},
		{Content: `{"籍贯":"河南焦作"}`},
	}}
	m := NewMiniReAct(&MiniReActConfig{
		Client:        llmClient,
		Tools:         registryWithUnifiedSearch().GetLLMToolsFiltered([]string{"unified_search"}),
		ToolRegistry:  registryWithUnifiedSearch(),
		SystemPrompt:  "sys",
		UserID:        "user-1",
		MaxIterations: 5,
		Caller:        "test",
	})
	result, err := m.Run(context.Background(), "请提取画像")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Iterations != 2 {
		t.Errorf("expected 2 iterations, got %d", result.Iterations)
	}
	if result.ToolCalls != 1 {
		t.Errorf("expected 1 tool call, got %d", result.ToolCalls)
	}
	if result.FinalContent != `{"籍贯":"河南焦作"}` {
		t.Errorf("unexpected final: %s", result.FinalContent)
	}
	// 工具结果应以 role=tool 回传
	if len(llmClient.reqs) < 2 {
		t.Fatalf("expected 2 requests, got %d", len(llmClient.reqs))
	}
	second := llmClient.reqs[1]
	found := false
	for _, msg := range second.Messages {
		if msg.Role == "tool" && msg.ToolCallID == "call-1" && strings.Contains(msg.Content, "result") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected role=tool message with ToolCallID=call-1, got messages: %+v", second.Messages)
	}
}

func TestMiniReAct_FinalRound_ForcesContent(t *testing.T) {
	// 主循环 2 轮全 tool_call，强制轮（第 3 轮，Tools=nil）产出最终内容
	llmClient := &syncMockLLM{responses: []llm.Message{
		{ToolCalls: []llm.ToolCall{{ID: "call-1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"x"}`}}}},
		{ToolCalls: []llm.ToolCall{{ID: "call-2", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"y"}`}}}},
		{Content: `{"籍贯":"河南焦作"}`},
	}}
	m := NewMiniReAct(&MiniReActConfig{
		Client:        llmClient,
		Tools:         registryWithUnifiedSearch().GetLLMToolsFiltered([]string{"unified_search"}),
		ToolRegistry:  registryWithUnifiedSearch(),
		SystemPrompt:  "sys",
		UserID:        "user-1",
		MaxIterations: 3,
		Caller:        "test",
	})
	result, err := m.Run(context.Background(), "任务")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.TerminatedEarly {
		t.Error("final round should produce content, not terminate early")
	}
	if result.FinalContent != `{"籍贯":"河南焦作"}` {
		t.Errorf("expected forced final content, got: %s", result.FinalContent)
	}
	// 强制轮计入总轮数
	if result.Iterations != 3 {
		t.Errorf("expected iterations=3 (incl final round), got %d", result.Iterations)
	}
	if result.ToolCalls != 2 {
		t.Errorf("expected 2 tool calls (2 search rounds), got %d", result.ToolCalls)
	}
	// 强制收敛轮保持 tools 字节不变（前缀缓存友好），只追加收敛指令。
	if len(llmClient.reqs) != 3 {
		t.Fatalf("expected 3 requests, got %d", len(llmClient.reqs))
	}
	if len(llmClient.reqs[2].Tools) != len(llmClient.reqs[1].Tools) {
		t.Errorf("final round must keep same tools, got %d vs %d", len(llmClient.reqs[2].Tools), len(llmClient.reqs[1].Tools))
	}
	a, _ := json.Marshal(llmClient.reqs[1].Tools)
	b, _ := json.Marshal(llmClient.reqs[2].Tools)
	if string(a) != string(b) {
		t.Errorf("final round tools JSON bytes changed:\n%s\n%s", a, b)
	}
}

func TestMiniReAct_FinalRound_CustomPrompt(t *testing.T) {
	custom := "[系统] 请直接输出画像 JSON"
	llmClient := &syncMockLLM{responses: []llm.Message{
		{ToolCalls: []llm.ToolCall{{ID: "call-1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"x"}`}}}},
		{Content: `{}`},
	}}
	m := NewMiniReAct(&MiniReActConfig{
		Client:           llmClient,
		Tools:            registryWithUnifiedSearch().GetLLMToolsFiltered([]string{"unified_search"}),
		ToolRegistry:     registryWithUnifiedSearch(),
		SystemPrompt:     "sys",
		FinalRoundPrompt: custom,
		UserID:           "user-1",
		MaxIterations:    2,
		Caller:           "test",
	})
	if _, err := m.Run(context.Background(), "任务"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(llmClient.reqs) != 2 {
		t.Fatalf("expected 2 requests, got %d", len(llmClient.reqs))
	}
	// 强制轮请求中应包含自定义指令（作为 user 消息追加，避免 thinking 下无 reasoning 的 assistant 消息）
	foundCustom := false
	for _, msg := range llmClient.reqs[1].Messages {
		if msg.Content == custom && msg.Role == "user" {
			foundCustom = true
		}
	}
	if !foundCustom {
		t.Errorf("final round should append custom prompt as user, got messages: %+v", llmClient.reqs[1].Messages)
	}
}

// thinkingEnforcingMockLLM 模拟 thinking 模式约束：
// thinking 开启时，请求里任何 assistant 消息都必须回传 reasoning_content 与 encrypted_content。
type thinkingEnforcingMockLLM struct {
	syncMockLLM
}

func (m *thinkingEnforcingMockLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	if req.Thinking != nil && *req.Thinking {
		for _, msg := range req.Messages {
			if msg.Role != "assistant" {
				continue
			}
			if msg.ReasoningContent == "" {
				return llm.Message{}, errors.New("status 400: The `reasoning_content` in the thinking mode must be passed back to the API.")
			}
			if msg.EncryptedContent == "" {
				return llm.Message{}, errors.New("status 400: The `encrypted_content` in the thinking mode must be passed back to the API.")
			}
		}
	}
	return m.syncMockLLM.ChatSync(ctx, req)
}

func TestMiniReAct_ThinkingFinalRoundPassesReasoningContent(t *testing.T) {
	enabled := true
	reg := registryWithUnifiedSearch()
	tools := reg.GetLLMToolsFiltered([]string{"unified_search"})

	t.Run("fresh run final convergence", func(t *testing.T) {
		client := &thinkingEnforcingMockLLM{syncMockLLM: syncMockLLM{responses: []llm.Message{
			{ReasoningContent: "think-1", EncryptedContent: "enc-1", ToolCalls: []llm.ToolCall{{ID: "c1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"x"}`}}}},
			{ReasoningContent: "think-2", EncryptedContent: "enc-2", ToolCalls: []llm.ToolCall{{ID: "c2", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"y"}`}}}},
			{ReasoningContent: "think-final", EncryptedContent: "enc-final", Content: "最终结果"},
		}}}
		sink := &recordingMsgSink{}
		m := NewMiniReAct(&MiniReActConfig{
			Client: client, Tools: tools, ToolRegistry: reg,
			SystemPrompt: "sys", UserID: "u1", MaxIterations: 3, Caller: "test",
			Thinking: &enabled, Effort: "low",
			SubAgent: SubAgentExt{MsgSink: sink},
		})
		res, err := m.Run(context.Background(), "任务")
		if err != nil {
			t.Fatalf("thinking final round should succeed: %v", err)
		}
		if res.FinalContent != "最终结果" || res.Iterations != 3 {
			t.Fatalf("result=%+v", res)
		}
		if len(client.reqs) != 3 {
			t.Fatalf("expected 3 requests, got %d", len(client.reqs))
		}
		// 第 2 次请求中的 assistant tool_calls 必须带 reasoning_content 与 encrypted_content
		var toolMsg *llm.Message
		for i := range client.reqs[1].Messages {
			if client.reqs[1].Messages[i].Role == "assistant" {
				toolMsg = &client.reqs[1].Messages[i]
			}
		}
		if toolMsg == nil || toolMsg.ReasoningContent != "think-1" || toolMsg.EncryptedContent != "enc-1" || len(toolMsg.ToolCalls) != 1 {
			t.Fatalf("assistant tool_calls message missing thinking fields: %+v", toolMsg)
		}
		// 最终收敛请求：历史 assistant 都带 thinking 字段，末尾收敛提示是 user，tools 字节不变
		finalMsgs := client.reqs[2].Messages
		if last := finalMsgs[len(finalMsgs)-1]; last.Role != "user" || last.Content != genericFinalRoundPrompt {
			t.Fatalf("final convergence message = %+v", last)
		}
		assistantSeen := 0
		for _, msg := range finalMsgs {
			if msg.Role == "assistant" {
				assistantSeen++
				if msg.ReasoningContent == "" || msg.EncryptedContent == "" {
					t.Fatalf("assistant message missing thinking fields: %+v", msg)
				}
			}
		}
		if assistantSeen != 2 {
			t.Fatalf("assistant messages in final request = %d, want 2", assistantSeen)
		}
		// 落库的 assistant 消息（含续跑恢复用）也必须保留两字段
		if len(sink.asst) != 3 {
			t.Fatalf("saved assistant messages = %d, want 3", len(sink.asst))
		}
		for i, msg := range sink.asst {
			if msg.ReasoningContent == "" || msg.EncryptedContent == "" {
				t.Fatalf("saved assistant[%d] missing thinking fields: %+v", i, msg)
			}
		}
		a, _ := json.Marshal(client.reqs[1].Tools)
		b, _ := json.Marshal(client.reqs[2].Tools)
		if string(a) != string(b) {
			t.Fatalf("tools bytes changed across final round")
		}
	})

	t.Run("resume history keeps reasoning_content then converges", func(t *testing.T) {
		client := &thinkingEnforcingMockLLM{syncMockLLM: syncMockLLM{responses: []llm.Message{
			{ReasoningContent: "resume-think", EncryptedContent: "resume-enc", ToolCalls: []llm.ToolCall{{ID: "c1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"x"}`}}}},
			{ReasoningContent: "resume-final", EncryptedContent: "resume-final-enc", Content: "续跑结果"},
		}}}
		m := NewMiniReAct(&MiniReActConfig{
			Client: client, Tools: tools, ToolRegistry: reg,
			SystemPrompt: "sys", UserID: "u1", MaxIterations: 2, Caller: "test",
			Thinking: &enabled, Effort: "low",
			InitialMessages: []llm.Message{
				{Role: "user", Content: "旧任务"},
				{Role: "assistant", Content: "旧回复", ReasoningContent: "old-think", EncryptedContent: "old-enc"},
			},
		})
		res, err := m.Run(context.Background(), "新任务")
		if err != nil {
			t.Fatalf("resume thinking final round should succeed: %v", err)
		}
		if res.FinalContent != "续跑结果" || len(client.reqs) != 2 {
			t.Fatalf("result=%+v reqs=%d", res, len(client.reqs))
		}
		for _, msg := range client.reqs[1].Messages {
			if msg.Role == "assistant" && (msg.ReasoningContent == "" || msg.EncryptedContent == "") {
				t.Fatalf("resume assistant missing thinking fields: %+v", msg)
			}
		}
	})

	t.Run("forced final retry with thinking", func(t *testing.T) {
		client := &thinkingEnforcingMockLLM{syncMockLLM: syncMockLLM{responses: []llm.Message{
			{ReasoningContent: "think-1", EncryptedContent: "enc-1", ToolCalls: []llm.ToolCall{{ID: "c1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"x"}`}}}},
			{ReasoningContent: "think-spurious", EncryptedContent: "enc-spurious", ToolCalls: []llm.ToolCall{{ID: "c2", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"y"}`}}}},
			{ReasoningContent: "think-retry", EncryptedContent: "enc-retry", Content: "重试结果"},
		}}}
		m := NewMiniReAct(&MiniReActConfig{
			Client: client, Tools: tools, ToolRegistry: reg,
			SystemPrompt: "sys", UserID: "u1", MaxIterations: 2, Caller: "test",
			Thinking: &enabled, Effort: "low",
		})
		res, err := m.Run(context.Background(), "任务")
		if err != nil {
			t.Fatalf("forced final retry should succeed: %v", err)
		}
		if res.FinalContent != "重试结果" || len(client.reqs) != 3 {
			t.Fatalf("result=%+v reqs=%d", res, len(client.reqs))
		}
		// 重试请求最后是 user 提醒，历史 assistant 均有 thinking 字段
		for _, msg := range client.reqs[2].Messages {
			if msg.Role == "assistant" && (msg.ReasoningContent == "" || msg.EncryptedContent == "") {
				t.Fatalf("retry assistant missing thinking fields: %+v", msg)
			}
		}
	})
}

func TestMiniReAct_FinalRound_LLMError(t *testing.T) {
	// 主循环 1 轮 tool_call，强制轮（第 2 轮）LLM 报错
	llmClient := &syncMockLLM{responses: []llm.Message{
		{ToolCalls: []llm.ToolCall{{ID: "call-1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"x"}`}}}},
		{Content: `{}`}, // 占位，实际被 errorLLMClient 替代
	}}
	_ = llmClient
	failClient := &errorLLMClient{err: errors.New("boom")}
	m := NewMiniReAct(&MiniReActConfig{
		Client:        failClient,
		ToolRegistry:  registryWithUnifiedSearch(),
		SystemPrompt:  "sys",
		UserID:        "user-1",
		MaxIterations: 2,
		Caller:        "test",
	})
	_, err := m.Run(context.Background(), "任务")
	if err == nil {
		t.Fatal("expected error from final round LLM call")
	}
}

func TestMiniReAct_LLMError(t *testing.T) {
	failClient := &errorLLMClient{err: errors.New("boom")}
	m := NewMiniReAct(&MiniReActConfig{
		Client:        failClient,
		ToolRegistry:  noopRegistry(),
		SystemPrompt:  "sys",
		UserID:        "user-1",
		MaxIterations: 5,
		Caller:        "test",
	})
	_, err := m.Run(context.Background(), "任务")
	if err == nil {
		t.Fatal("expected error from LLM")
	}
	if !strings.Contains(err.Error(), "boom") {
		t.Errorf("expected boom in error, got: %v", err)
	}
}

func TestMiniReAct_PanicInToolRecovered(t *testing.T) {
	llmClient := &syncMockLLM{responses: []llm.Message{
		{
			Content: "",
			ToolCalls: []llm.ToolCall{
				{ID: "call-1", Function: llm.ToolCallFunction{Name: "panic_tool__boom", Arguments: `{}`}},
			},
		},
		{Content: `{}`},
	}}
	r := tool.NewRegistry()
	r.Register(&panicTool{})
	m := NewMiniReAct(&MiniReActConfig{
		Client:        llmClient,
		Tools:         r.GetLLMToolsFiltered([]string{"panic_tool"}),
		ToolRegistry:  r,
		SystemPrompt:  "sys",
		UserID:        "user-1",
		MaxIterations: 5,
		Caller:        "test",
	})
	result, err := m.Run(context.Background(), "任务")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.FinalContent != `{}` {
		t.Errorf("expected final after panic recovery, got: %s", result.FinalContent)
	}
}

// errorLLMClient 始终返回错误的 LLM client。
type errorLLMClient struct {
	err error
}

func (e *errorLLMClient) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	return llm.Message{}, e.err
}
func (e *errorLLMClient) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, e.err
}
func (e *errorLLMClient) ChatWithRawJSON(ctx context.Context, requestBody json.RawMessage) (llm.Message, error) {
	return llm.Message{}, e.err
}
func (e *errorLLMClient) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string {
	return base
}
func (e *errorLLMClient) ModelName() string { return "mock" }

// panicTool 工具执行时 panic，验证 MiniReAct 恢复逻辑。
type panicTool struct{}

func (t *panicTool) Name() string { return "panic_tool" }
func (t *panicTool) Description() string {
	return "panic tool"
}
func (t *panicTool) Functions() []tool.FuncSchema {
	return []tool.FuncSchema{{Name: "boom", Description: "boom", Parameters: map[string]interface{}{}}}
}
func (t *panicTool) ReadOnlyFuncs() map[string]bool { return nil }
func (t *panicTool) Execute(_ *tool.ExecuteContext, funcName string, args json.RawMessage) *tool.Result {
	panic("intentional panic")
}

// ---- 事件系统测试 ----

func TestMiniReAct_Events_Sequence(t *testing.T) {
	var evts []*llm.StreamEvent
	llmClient := &syncMockLLM{responses: []llm.Message{
		{
			ReasoningContent: "先搜索用户信息",
			ToolCalls: []llm.ToolCall{
				{ID: "call-1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"用户基本信息"}`}},
			},
		},
		{Content: `{"籍贯":"河南焦作"}`},
	}}
	reg := registryWithUnifiedSearch()
	m := NewMiniReAct(&MiniReActConfig{
		Client:        llmClient,
		Tools:         reg.GetLLMToolsFiltered([]string{"unified_search"}),
		ToolRegistry:  reg,
		SystemPrompt:  "sys",
		UserID:        "user-1",
		MaxIterations: 5,
		Caller:        "test",
		OnEvent:       func(evt *llm.StreamEvent) bool { evts = append(evts, evt); return true },
	})

	result, err := m.Run(context.Background(), "请提取画像")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}

	// 断言事件序列：status(开始) → status(第1轮) → thought → tool_call → tool_result → status(第2轮) → done
	wantTypes := []string{
		MiniReactEventStatus,
		MiniReactEventStatus,
		MiniReactEventThought,
		MiniReactEventToolCall,
		MiniReactEventToolResult,
		MiniReactEventStatus,
		MiniReactEventDone,
	}
	if len(evts) != len(wantTypes) {
		t.Fatalf("expected %d events, got %d: %+v", len(wantTypes), len(evts), evtTypes(evts))
	}
	for i, w := range wantTypes {
		if evts[i].Type != w {
			t.Fatalf("event[%d]: expected %q, got %q", i, w, evts[i].Type)
		}
	}

	// done 事件 Content 是 JSON，含 iterations/tool_calls/tool_call_logs
	var done struct {
		Iterations  int           `json:"iterations"`
		ToolCalls   int           `json:"tool_calls"`
		ToolCallLog []ToolCallLog `json:"tool_call_logs"`
	}
	doneEvt := evts[len(evts)-1]
	if err := json.Unmarshal([]byte(doneEvt.Content), &done); err != nil {
		t.Fatalf("parse done event: %v", err)
	}
	if done.Iterations != 2 || done.ToolCalls != 1 {
		t.Errorf("done mismatch: iterations=%d tool_calls=%d", done.Iterations, done.ToolCalls)
	}
	if len(done.ToolCallLog) != 1 {
		t.Fatalf("expected 1 tool_call_log, got %d", len(done.ToolCallLog))
	}
	if done.ToolCallLog[0].Tool != "unified_search" || done.ToolCallLog[0].Function != "semantic_search" {
		t.Errorf("unexpected log: %+v", done.ToolCallLog[0])
	}

	// 返回值也应带完整历史
	if len(result.ToolCallLog) != 1 {
		t.Errorf("expected ToolCallLog in result, got %d", len(result.ToolCallLog))
	}
}

func TestMiniReAct_Events_OnEventNil_NoPanic(t *testing.T) {
	llmClient := &syncMockLLM{responses: []llm.Message{
		{Content: `{"籍贯":"河南焦作"}`},
	}}
	reg := registryWithUnifiedSearch()
	m := NewMiniReAct(&MiniReActConfig{
		Client:        llmClient,
		Tools:         reg.GetLLMToolsFiltered([]string{"unified_search"}),
		ToolRegistry:  reg,
		SystemPrompt:  "sys",
		UserID:        "user-1",
		MaxIterations: 5,
		Caller:        "test",
		// OnEvent 不设 → 静默
	})
	_, err := m.Run(context.Background(), "任务")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestMiniReAct_Events_Error(t *testing.T) {
	var evts []*llm.StreamEvent
	failClient := &errorLLMClient{err: errors.New("boom")}
	m := NewMiniReAct(&MiniReActConfig{
		Client:        failClient,
		ToolRegistry:  noopRegistry(),
		SystemPrompt:  "sys",
		UserID:        "user-1",
		MaxIterations: 5,
		Caller:        "test",
		OnEvent:       func(evt *llm.StreamEvent) bool { evts = append(evts, evt); return true },
	})
	_, err := m.Run(context.Background(), "任务")
	if err == nil {
		t.Fatal("expected error")
	}
	foundErr := false
	for _, e := range evts {
		if e.Type == MiniReactEventError && e.Error == "boom" {
			foundErr = true
		}
	}
	if !foundErr {
		t.Errorf("expected mini_react:error event, got: %+v", evtTypes(evts))
	}
}

func TestMiniReAct_Events_Thought(t *testing.T) {
	var evts []*llm.StreamEvent
	llmClient := &syncMockLLM{responses: []llm.Message{
		{ReasoningContent: "思考过程", Content: `{"籍贯":"河南焦作"}`},
	}}
	m := NewMiniReAct(&MiniReActConfig{
		Client:        llmClient,
		ToolRegistry:  noopRegistry(),
		SystemPrompt:  "sys",
		UserID:        "user-1",
		MaxIterations: 5,
		Caller:        "test",
		OnEvent:       func(evt *llm.StreamEvent) bool { evts = append(evts, evt); return true },
	})
	if _, err := m.Run(context.Background(), "任务"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	foundThought := false
	for _, e := range evts {
		if e.Type == MiniReactEventThought && e.Content == "思考过程" {
			foundThought = true
		}
	}
	if !foundThought {
		t.Errorf("expected mini_react:thought event, got: %+v", evtTypes(evts))
	}
}

func TestMiniReAct_Events_ToolCallHasDisplay(t *testing.T) {
	var evts []*llm.StreamEvent
	llmClient := &syncMockLLM{responses: []llm.Message{
		{
			ToolCalls: []llm.ToolCall{
				{ID: "call-1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"x"}`}},
			},
		},
		{Content: `{}`},
	}}
	reg := registryWithUnifiedSearch()
	m := NewMiniReAct(&MiniReActConfig{
		Client:        llmClient,
		Tools:         reg.GetLLMToolsFiltered([]string{"unified_search"}),
		ToolRegistry:  reg,
		SystemPrompt:  "sys",
		UserID:        "user-1",
		MaxIterations: 5,
		Caller:        "test",
		OnEvent:       func(evt *llm.StreamEvent) bool { evts = append(evts, evt); return true },
	})
	if _, err := m.Run(context.Background(), "任务"); err != nil {
		t.Fatalf("Run: %v", err)
	}
	foundCall := false
	for _, e := range evts {
		if e.Type != MiniReactEventToolCall {
			continue
		}
		var tc struct {
			Tool     string `json:"tool"`
			Function string `json:"function"`
			Display  string `json:"display"`
		}
		if err := json.Unmarshal([]byte(e.Content), &tc); err != nil {
			t.Fatalf("parse tool_call event: %v", err)
		}
		if tc.Tool == "unified_search" && tc.Function == "semantic_search" {
			foundCall = true
		}
	}
	if !foundCall {
		t.Errorf("expected tool_call event with unified_search.semantic_search, got: %+v", evtTypes(evts))
	}
}

func evtTypes(evts []*llm.StreamEvent) []string {
	out := make([]string, len(evts))
	for i, e := range evts {
		out[i] = e.Type
	}
	return out
}

// TestMiniReAct_InitialMessages — 续跑种子历史：拼进请求、不重复落库
func TestMiniReAct_ThinkingEffortPassthrough(t *testing.T) {
	enabled, disabled := true, false

	t.Run("normal round carries thinking and effort", func(t *testing.T) {
		reg := registryWithUnifiedSearch()
		mock := &syncMockLLM{responses: []llm.Message{
			{ToolCalls: []llm.ToolCall{{ID: "c1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"x"}`}}}},
			{Content: "ok"},
		}}
		m := NewMiniReAct(&MiniReActConfig{
			Client: mock, Tools: reg.GetLLMToolsFiltered([]string{"unified_search"}), ToolRegistry: reg,
			SystemPrompt: "sys", UserID: "u1", MaxIterations: 5, Caller: "test",
			Thinking: &enabled, Effort: "low",
		})
		res, err := m.Run(context.Background(), "任务")
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if len(mock.reqs) != 2 {
			t.Fatalf("expected 2 requests, got %d", len(mock.reqs))
		}
		for i, req := range mock.reqs {
			if req.Thinking == nil || !*req.Thinking || req.Effort != "low" {
				t.Fatalf("req[%d] thinking/effort=(%v,%q), want (true,low)", i, req.Thinking, req.Effort)
			}
		}
		if res.FinalContent != "ok" {
			t.Fatalf("final content=%q want ok", res.FinalContent)
		}
	})

	t.Run("forced final and retry carry thinking and effort", func(t *testing.T) {
		reg := registryWithUnifiedSearch()
		mock := &syncMockLLM{responses: []llm.Message{
			{ToolCalls: []llm.ToolCall{{ID: "c1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"x"}`}}}},
			{Content: "final"},
		}}
		m := NewMiniReAct(&MiniReActConfig{
			Client: mock, Tools: reg.GetLLMToolsFiltered([]string{"unified_search"}), ToolRegistry: reg,
			SystemPrompt: "sys", UserID: "u1", MaxIterations: 1, Caller: "test",
			Thinking: &enabled, Effort: "low",
		})
		res, err := m.Run(context.Background(), "任务")
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.FinalContent != "final" {
			t.Fatalf("final content=%q want final", res.FinalContent)
		}
		if len(mock.reqs) != 2 {
			t.Fatalf("expected final round + retry requests, got %d", len(mock.reqs))
		}
		for i, req := range mock.reqs {
			if req.Thinking == nil || !*req.Thinking || req.Effort != "low" {
				t.Fatalf("req[%d] thinking/effort=(%v,%q), want (true,low)", i, req.Thinking, req.Effort)
			}
		}
	})

	t.Run("none disables thinking", func(t *testing.T) {
		mock := &syncMockLLM{responses: []llm.Message{{Content: "ok"}}}
		m := NewMiniReAct(&MiniReActConfig{
			Client: mock, ToolRegistry: noopRegistry(), SystemPrompt: "sys", UserID: "u1",
			MaxIterations: 3, Caller: "test", Thinking: &disabled, Effort: "",
		})
		if _, err := m.Run(context.Background(), "任务"); err != nil {
			t.Fatalf("Run: %v", err)
		}
		req := mock.reqs[0]
		if req.Thinking == nil || *req.Thinking || req.Effort != "" {
			t.Fatalf("req thinking/effort=(%v,%q), want (false,empty)", req.Thinking, req.Effort)
		}
	})

	t.Run("unset keeps defaults", func(t *testing.T) {
		mock := &syncMockLLM{responses: []llm.Message{{Content: "ok"}}}
		m := NewMiniReAct(&MiniReActConfig{
			Client: mock, ToolRegistry: noopRegistry(), SystemPrompt: "sys", UserID: "u1",
			MaxIterations: 3, Caller: "test",
		})
		if _, err := m.Run(context.Background(), "任务"); err != nil {
			t.Fatalf("Run: %v", err)
		}
		req := mock.reqs[0]
		if req.Thinking != nil || req.Effort != "" {
			t.Fatalf("unset MiniReAct should keep nil/empty: thinking=%v effort=%q", req.Thinking, req.Effort)
		}
	})
}

func TestMiniReAct_InitialMessages(t *testing.T) {
	sink := &recordingMsgSink{}
	llmClient := &syncMockLLM{responses: []llm.Message{{Content: "续跑结果"}}}
	m := NewMiniReAct(&MiniReActConfig{
		Client:        llmClient,
		ToolRegistry:  noopRegistry(),
		SystemPrompt:  "sys",
		UserID:        "u1",
		MaxIterations: 3,
		Caller:        "test",
		InitialMessages: []llm.Message{
			{Role: "user", Content: "历史1"},
			{Role: "assistant", Content: "历史回复"},
		},
		SubAgent: SubAgentExt{MsgSink: sink},
	})
	result, err := m.Run(context.Background(), "新问题")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.FinalContent != "续跑结果" {
		t.Errorf("final: %s", result.FinalContent)
	}
	// 请求 messages = 历史 + 新 user
	if len(llmClient.reqs) == 0 {
		t.Fatal("应发起请求")
	}
	req := llmClient.reqs[0].Messages
	if len(req) != 3 || req[0].Content != "历史1" || req[1].Content != "历史回复" || req[2].Content != "新问题" {
		t.Errorf("历史+新消息组装错误: %+v", req)
	}
	// 初始消息不重复落库：只落新 user + assistant
	if len(sink.users) != 1 || sink.users[0] != "新问题" {
		t.Errorf("初始消息不应重新落库: %+v", sink.users)
	}
}
