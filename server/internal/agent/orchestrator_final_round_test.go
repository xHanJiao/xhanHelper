package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

// recordingMsgRepo 记录保存的消息内容，供验证"收尾指令不落库 / 总结被保存"。
type recordingMsgRepo struct {
	saved []model.Message
}

func (m *recordingMsgRepo) Create(ctx context.Context, msg *model.Message) error {
	m.saved = append(m.saved, *msg)
	return nil
}

func (m *recordingMsgRepo) SetArtifactsJSON(ctx context.Context, msgID, artifactsJSON string) error {
	return nil
}

func (m *recordingMsgRepo) SetImageCardsJSON(ctx context.Context, msgID, cardsJSON string) error {
	return nil
}

// nativeToolCallResponse 生成原生 function calling 的工具调用响应（done 事件携带 ToolCalls）。
// 工具名指向不存在的工具，执行后返回错误结果但不会 panic，保证循环持续不收敛。
func nativeToolCallResponse() mockLLMResponse {
	return mockLLMResponse{events: []*llm.StreamEvent{{
		Type:  "done",
		Usage: &llm.Usage{PromptTokens: 10, CompletionTokens: 5},
		ToolCalls: []llm.ToolCall{{
			ID:       "call_nonexistent",
			Function: llm.ToolCallFunction{Name: "nonexistent__nope", Arguments: "{}"},
		}},
	}}}
}

// newFinalRoundTestOrchestrator 构造带空 registry 的测试 orchestrator
// （executeConcurrently 需要非 nil registry；nonexistent 工具会走模糊纠错安全返回错误）
func newFinalRoundTestOrchestrator(msgRepo msgCreator, convRepo convToucher) *Orchestrator {
	o := newTestOrchestrator(msgRepo, convRepo)
	o.registry = tool.NewRegistry()
	return o
}

// —— 收尾轮主流程 ——

func TestRunReActLoop_FinalRound_ForcesSummary(t *testing.T) {
	// LLM 前 3 轮（maxIterations=3）都返回工具调用 → 触发收尾轮 → 收尾轮输出总结
	msgRepo := &recordingMsgRepo{}
	convRepo := &mockConvRepo{}
	o := newFinalRoundTestOrchestrator(msgRepo, convRepo)

	summary := `{"reply":"已完成查询，未完成部分是 X，建议下一步做 Y","tool_calls":[]}`
	client := &mockLLMClient{
		responses: []mockLLMResponse{
			nativeToolCallResponse(),                              // 轮 1：调工具
			nativeToolCallResponse(),                              // 轮 2：调工具
			nativeToolCallResponse(),                              // 轮 3：调工具
			{events: append(makeTextDeltas(summary), makeDone())}, // 收尾轮：总结
		},
	}

	ctx := context.Background()
	events := make(chan *llm.StreamEvent, 256)
	req := &RunRequest{
		ConversationID:     "conv-1",
		UserID:             "user-1",
		UserMessageContent: "帮我做一个超长任务",
	}
	o.flashClient = client
	go o.runReActLoop(ctx, events, "test prompt", nil, nil, req)

	var collected []*llm.StreamEvent
	for evt := range events {
		collected = append(collected, evt)
	}

	// 1. 不应有 error 事件（不再是硬失败）
	for _, evt := range collected {
		if evt.Type == "error" {
			t.Fatalf("unexpected error event: %s", evt.Error)
		}
	}
	// 2. done 事件存在
	if !hasDoneEvent(collected) {
		t.Fatal("expected done event")
	}
	// 3. 收尾总结文本出现在流式输出中
	text := collectTextDeltas(collected)
	if !strings.Contains(text, "已完成查询") {
		t.Errorf("expected summary text in stream, got: %s", text)
	}
	// 4. 共 4 次 LLM 调用（3 轮 + 1 收尾轮）
	if client.callCount != 4 {
		t.Errorf("expected 4 LLM calls, got %d", client.callCount)
	}
	// 5. 收尾指令不落库：保存的消息中没有任何一条 content 等于 finalRoundPrompt
	for _, m := range msgRepo.saved {
		if m.Content == finalRoundPrompt {
			t.Error("finalRoundPrompt 不应落库（会污染历史前缀缓存）")
		}
	}
	// 6. 收尾轮总结已保存为最终回复
	foundSummary := false
	for _, m := range msgRepo.saved {
		if m.Role == "assistant" && strings.Contains(m.Content, "已完成查询") {
			foundSummary = true
		}
	}
	if !foundSummary {
		t.Error("收尾轮总结应保存为最终 assistant 消息")
	}
}

func TestRunReActLoop_ConvergesBeforeLimit_NoFinalRound(t *testing.T) {
	// LLM 第 1 轮即收敛 → 不触发收尾轮（mock 只有 1 个响应，若触发收尾轮会报 error 事件）
	msgRepo := &mockMsgRepo{}
	convRepo := &mockConvRepo{}
	o := newTestOrchestrator(msgRepo, convRepo)

	client := &mockLLMClient{
		responses: []mockLLMResponse{{
			events: append(makeTextDeltas(`{"reply":"直接回答"}`), makeDone()),
		}},
	}

	ctx := context.Background()
	events := make(chan *llm.StreamEvent, 256)
	req := &RunRequest{
		ConversationID:     "conv-1",
		UserID:             "user-1",
		UserMessageContent: "简单问题",
	}
	o.flashClient = client
	go o.runReActLoop(ctx, events, "test prompt", nil, nil, req)

	var collected []*llm.StreamEvent
	for evt := range events {
		collected = append(collected, evt)
	}

	for _, evt := range collected {
		if evt.Type == "error" {
			t.Fatalf("unexpected error event: %s", evt.Error)
		}
	}
	if client.callCount != 1 {
		t.Errorf("expected only 1 LLM call (no final round), got %d", client.callCount)
	}
}

func TestRunReActLoop_FinalRound_StateMsgsCarryInstruction(t *testing.T) {
	// 验证收尾轮请求的 messages 末尾携带收尾指令、且状态标记 finalRound=true
	msgRepo := &mockMsgRepo{}
	convRepo := &mockConvRepo{}
	o := newFinalRoundTestOrchestrator(msgRepo, convRepo)

	var captured *llm.ChatRequest
	client := &capturingLLMClient{
		responses: []mockLLMResponse{
			nativeToolCallResponse(),
			nativeToolCallResponse(),
			nativeToolCallResponse(),
			{events: append(makeTextDeltas(`{"reply":"收尾总结"}`), makeDone())},
		},
		capture: func(req *llm.ChatRequest) { captured = req },
	}
	o.flashClient = client

	ctx := context.Background()
	events := make(chan *llm.StreamEvent, 256)
	req := &RunRequest{
		ConversationID:     "conv-1",
		UserID:             "user-1",
		UserMessageContent: "任务",
	}
	go o.runReActLoop(ctx, events, "test prompt", nil, nil, req)
	for range events {
	}

	if captured == nil {
		t.Fatal("expected final round request captured")
	}
	last := captured.Messages[len(captured.Messages)-1]
	if last.Role != "user" || last.Content != finalRoundPrompt {
		t.Errorf("收尾轮请求最后一条消息应为 user 收尾指令, got role=%s content=%q", last.Role, last.Content)
	}
}

func TestRunReActLoop_FinalRound_DeepModeThinkingValidHistory(t *testing.T) {
	msgRepo := &mockMsgRepo{}
	convRepo := &mockConvRepo{}
	o := newFinalRoundTestOrchestrator(msgRepo, convRepo)

	var reqs []*llm.ChatRequest
	pro := &capturingLLMClient{
		responses: []mockLLMResponse{
			{events: []*llm.StreamEvent{
				{Type: "thought_delta", Content: "思考-1"},
				{Type: "done", Usage: &llm.Usage{PromptTokens: 10, CompletionTokens: 5}, ToolCalls: []llm.ToolCall{{ID: "call_nonexistent", Function: llm.ToolCallFunction{Name: "nonexistent__nope", Arguments: "{}"}}}},
			}},
			{events: append(makeTextDeltas("收尾总结"), makeDone())},
		},
		capture: func(req *llm.ChatRequest) {
			reqs = append(reqs, req)
			if req.Thinking != nil && *req.Thinking {
				for _, msg := range req.Messages {
					if msg.Role == "assistant" && msg.ReasoningContent == "" {
						t.Fatalf("thinking 请求含无 reasoning_content 的 assistant 消息: %+v", req.Messages)
					}
				}
			}
		},
	}
	o.proClient = pro

	events := make(chan *llm.StreamEvent, 256)
	req := &RunRequest{
		ConversationID: "conv-1", UserID: "user-1", UserMessageContent: "任务",
		DeepMode: true, MaxIterations: 1,
	}
	go o.runReActLoop(context.Background(), events, "test prompt", nil, nil, req)
	for range events {
	}
	if len(reqs) != 2 {
		t.Fatalf("expected 2 requests (1 round + final), got %d", len(reqs))
	}
	for i, r := range reqs {
		if r.Thinking == nil || !*r.Thinking {
			t.Fatalf("req[%d] deep mode should enable thinking", i)
		}
	}
	last := reqs[1].Messages[len(reqs[1].Messages)-1]
	if last.Role != "user" || last.Content != finalRoundPrompt {
		t.Fatalf("final convergence message should be user, got %+v", last)
	}
}

// —— mkLlmChatReq 收尾轮禁用工具（native FC）——

func TestMkLlmChatReq_FinalRound_NoTools(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&fakeTool{name: "datetime"})
	o := &Orchestrator{
		contextFormatter: &mockFormatter{},
		registry:         reg,
	}
	req := &RunRequest{UserID: "u1"}
	msgs := []llm.Message{{Role: "user", Content: "hi"}}

	// 正常轮：固定工具集下发（datetime 命中），不再有 expose_tools
	normal := o.mkLlmChatReq(req, "sys", &reactState{msgs: msgs})
	if !containsToolName(normal.Tools, "datetime") {
		t.Error("正常轮应下发固定工具集里的 datetime")
	}
	if containsToolName(normal.Tools, "expose_tools") {
		t.Error("主循环不应再下发 expose_tools")
	}
	// 收尾轮：禁工具
	final := o.mkLlmChatReq(req, "sys", &reactState{msgs: msgs, finalRound: true})
	if final.Tools != nil && len(final.Tools) != 0 {
		t.Errorf("收尾轮 tools 应为空, got %d 个", len(final.Tools))
	}
}

// —— mkLlmChatReq plan 模式隐藏全部工具（native FC）——

func TestMkLlmChatReq_SubAgentOnlyClientTools_NotExposed(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&fakeTool{name: "datetime"})
	o := &Orchestrator{
		contextFormatter:        &mockFormatter{},
		registry:                reg,
		subAgentOnlyClientTools: []string{"browser", "fs"},
	}
	msgs := []llm.Message{{Role: "user", Content: "hi"}}
	req := &RunRequest{UserID: "u1", Mode: model.ConvModeWork, ClientTools: []ClientTool{
		{ServerName: "browser", Name: "navigate"},
		{ServerName: "fs", Name: "read"},
	}}
	state := &reactState{msgs: msgs}
	out := o.mkLlmChatReq(req, "sys", state)
	if !containsToolName(out.Tools, "datetime") {
		t.Fatalf("expected fixed tool datetime in main loop tools, got %+v", out.Tools)
	}
	for _, d := range out.Tools {
		if d.Name == "browser" || d.Name == "fs" {
			t.Errorf("subagent-only client tool leaked in main loop: %s", d.Name)
		}
	}
}

// roFakeTool — 含一读一写函数的测试工具（plan 模式只读下发用）
type roFakeTool struct{}

func (roFakeTool) Name() string        { return "mixed" }
func (roFakeTool) Description() string { return "mixed" }
func (roFakeTool) Functions() []tool.FuncSchema {
	return []tool.FuncSchema{
		{Name: "read_fn"},
		{Name: "write_fn"},
	}
}
func (roFakeTool) ReadOnlyFuncs() map[string]bool { return map[string]bool{"read_fn": true} }
func (roFakeTool) Execute(_ *tool.ExecuteContext, _ string, _ json.RawMessage) *tool.Result {
	return &tool.Result{Success: true}
}

func TestMkLlmChatReq_PlanAndWorkSameToolBytes(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&fakeTool{name: "note"})
	reg.Register(roFakeTool{})
	o := &Orchestrator{
		contextFormatter: &mockFormatter{},
		registry:         reg,
	}
	msgs := []llm.Message{{Role: "user", Content: "hi"}}
	clientTools := []ClientTool{
		{ServerName: "browser", Name: "navigate"},
		{ServerName: "fs", Name: "read"},
		{ServerName: "fs", Name: "write"},
	}

	// work：主循环固定工具集 + canonical 客户端工具（fs glob/grep/read、shell.run、browser.list_tabs；写操作/重工具不下发）
	work := o.mkLlmChatReq(&RunRequest{UserID: "u1", Mode: model.ConvModeWork, ClientTools: clientTools}, "sys", &reactState{msgs: msgs})
	var fsDef *llm.ToolDefinition
	for i := range work.Tools {
		switch work.Tools[i].Name {
		case "fs":
			fsDef = &work.Tools[i]
		case "browser":
			if len(work.Tools[i].Functions) != 1 || work.Tools[i].Functions[0].Name != "agent_browser_list_tabs" {
				t.Errorf("work 模式 browser 只应下发 list_tabs: %+v", work.Tools[i])
			}
		case "shell":
			if len(work.Tools[i].Functions) != 1 || work.Tools[i].Functions[0].Name != "run" {
				t.Errorf("work 模式 shell 只应下发 run: %+v", work.Tools[i])
			}
		case "expose_tools", "mixed":
			t.Errorf("work 模式不应下发 %s", work.Tools[i].Name)
		}
	}
	if fsDef == nil {
		t.Fatal("work 模式应下发 fs 只读定义")
	}
	for _, f := range fsDef.Functions {
		if f.Name != "glob" && f.Name != "grep" && f.Name != "read" {
			t.Errorf("work 模式 fs 不应下发 %s", f.Name)
		}
	}

	// plan：与 work 逐字节相同的 tools 定义（前缀缓存友好）；只读限制靠执行层拦截
	plan := o.mkLlmChatReq(&RunRequest{UserID: "u1", Mode: model.ConvModePlan, ClientTools: clientTools}, "sys", &reactState{msgs: msgs})
	wb, _ := json.Marshal(work.Tools)
	pb, _ := json.Marshal(plan.Tools)
	if string(wb) != string(pb) {
		t.Errorf("plan/work tools 定义必须逐字节一致:\nwork=%s\nplan=%s", wb, pb)
	}
}

// —— shouldVerify 收尾轮跳过 ——

func TestShouldVerify_SkipInFinalRound(t *testing.T) {
	o := &Orchestrator{verifyEnabled: true}
	state := &reactState{
		allToolCalls: []tool.ToolCall{{Tool: "note", Function: "record_note"}},
	}
	req := &RunRequest{}

	if !o.shouldVerify(req, state) {
		t.Error("正常轮有工具调用时应 verify")
	}
	state.finalRound = true
	if o.shouldVerify(req, state) {
		t.Error("收尾轮应跳过 verify")
	}
}

// —— 辅助 mock ——

// capturingLLMClient 在每次 Chat 调用时捕获请求。
type capturingLLMClient struct {
	responses []mockLLMResponse
	callCount int
	capture   func(req *llm.ChatRequest)
}

func (m *capturingLLMClient) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	if m.capture != nil {
		m.capture(req)
	}
	if m.callCount >= len(m.responses) {
		return nil, fmt.Errorf("mock: no more responses")
	}
	resp := m.responses[m.callCount]
	m.callCount++
	if resp.err != nil {
		return nil, resp.err
	}
	ch := make(chan *llm.StreamEvent, len(resp.events))
	for _, e := range resp.events {
		ch <- e
	}
	close(ch)
	return ch, nil
}

func (m *capturingLLMClient) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	return llm.Message{}, nil
}

func (m *capturingLLMClient) ChatWithRawJSON(ctx context.Context, requestBody json.RawMessage) (llm.Message, error) {
	return llm.Message{}, fmt.Errorf("mock: no more responses")
}

func (m *capturingLLMClient) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string {
	return base
}

func (m *capturingLLMClient) ModelName() string { return "mock" }
