package agent

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// blockingLLM — ChatSync 阻塞直到 ctx 取消（模拟超时/LLM 挂起）
type blockingLLM struct{}

func (m *blockingLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	<-ctx.Done()
	return llm.Message{}, ctx.Err()
}
func (m *blockingLLM) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, errors.New("not implemented")
}
func (m *blockingLLM) ChatWithRawJSON(ctx context.Context, requestBody json.RawMessage) (llm.Message, error) {
	return llm.Message{}, errors.New("not implemented")
}
func (m *blockingLLM) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string { return base }
func (m *blockingLLM) ModelName() string                                                { return "blocking" }

// recordingMsgSink — 记录 MsgSink 调用
type recordingMsgSink struct {
	users []string
	asst  []llm.Message
	tools []string
}

func (s *recordingMsgSink) SaveUserMsg(content string)       { s.users = append(s.users, content) }
func (s *recordingMsgSink) SaveAssistantMsg(msg llm.Message) { s.asst = append(s.asst, msg) }
func (s *recordingMsgSink) SaveToolMsg(toolCallID, content string) {
	s.tools = append(s.tools, toolCallID+"|"+content)
}

// recordingDebugSink — 记录 DebugJSONSink.Submit 调用
type recordingDebugSink struct {
	submits []struct {
		id  string
		req *string
	}
}

func (s *recordingDebugSink) Submit(id string, req *string) bool {
	s.submits = append(s.submits, struct {
		id  string
		req *string
	}{id, req})
	return true
}

// setupSubAgentRepos 创建 sqlite 的 Conversation/Message repo
func setupSubAgentRepos(t *testing.T) (*service.ConversationRepo, *service.MessageRepo, *gorm.DB, func()) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "subagent.db")), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ConversationCompaction{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	cleanup := func() {
		sqlDB, _ := db.DB()
		if sqlDB != nil {
			sqlDB.Close()
		}
	}
	return convRepo, msgRepo, db, cleanup
}

func newSubAgentOrchestrator(flash llm.LLMClient, convRepo *service.ConversationRepo, msgRepo *service.MessageRepo) *Orchestrator {
	return &Orchestrator{
		flashClient:           flash,
		registry:              noopRegistry(),
		subMsgRepo:            msgRepo,
		subConvRepo:           convRepo,
		subAgentMaxIterations: 6,
		subAgentTimeout:       5 * time.Second,
		clientBridge:          NewClientToolBridge(), // 子 agent 硬要求客户端在线（prod 由 appinit 全局注入）
	}
}

// testClientToolOpts 模拟客户端在线：请求携带浏览器工具（web_explore 依赖）。
func testClientToolOpts() []tool.ClientToolInfo {
	return []tool.ClientToolInfo{{ServerName: "browser", Name: "navigate", IsReadOnly: true}}
}

func TestWorkerThinkingConfig(t *testing.T) {
	cases := []struct {
		input        string
		wantThinking bool
		wantEffort   string
	}{
		{"", true, "low"},
		{"low", true, "low"},
		{"high", true, "high"},
		{"max", true, "max"},
		{" HIGH ", true, "high"},
		{"none", false, ""},
		{"None", false, ""},
		{"unknown", true, "low"},
	}
	for _, tc := range cases {
		t.Run(tc.input, func(t *testing.T) {
			thinking, effort := workerThinkingConfig(tc.input)
			if thinking == nil || *thinking != tc.wantThinking || effort != tc.wantEffort {
				t.Fatalf("workerThinkingConfig(%q)=(%v,%q), want (%v,%q)", tc.input, thinking, effort, tc.wantThinking, tc.wantEffort)
			}
		})
	}
}

func TestOrchestrator_NewWorkerReasoningEffortDefault(t *testing.T) {
	o := New(&OrchestratorConfig{WorkerRoleRepo: noopWorkerRoleStore{}})
	if o.subAgentReasoningEffort != "low" {
		t.Fatalf("default worker reasoning effort=%q want low", o.subAgentReasoningEffort)
	}
	o2 := New(&OrchestratorConfig{SubAgentReasoningEffort: "high", WorkerRoleRepo: noopWorkerRoleStore{}})
	if o2.subAgentReasoningEffort != "high" {
		t.Fatalf("configured worker reasoning effort=%q want high", o2.subAgentReasoningEffort)
	}
}

func TestRunSubAgent_ReasoningEffortVariants(t *testing.T) {
	cases := []struct {
		name         string
		effort       string
		wantThinking bool
		wantEffort   string
	}{
		{"default low", "", true, "low"},
		{"high", "high", true, "high"},
		{"none disables", "none", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
			defer cleanup()
			ctx := context.Background()
			if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
				t.Fatal(err)
			}
			mock := &syncMockLLM{responses: []llm.Message{{Content: `<worker_result><summary>结论</summary></worker_result>`}}}
			orch := newSubAgentOrchestrator(mock, convRepo, msgRepo)
			orch.subAgentReasoningEffort = tc.effort
			res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
				ParentConvID: "main-1", Description: "查资料", Objective: "查", Tools: []string{"retrieval"},
			})
			if !res.Success {
				t.Fatalf("worker run failed: %+v", res)
			}
			if len(mock.reqs) != 1 {
				t.Fatalf("expected 1 worker request, got %d", len(mock.reqs))
			}
			req := mock.reqs[0]
			if req.Thinking == nil || *req.Thinking != tc.wantThinking || req.Effort != tc.wantEffort {
				t.Fatalf("worker request thinking/effort=(%v,%q), want (%v,%q)", req.Thinking, req.Effort, tc.wantThinking, tc.wantEffort)
			}
		})
	}
}

func TestDepthCheck_SubAgentRejectsNested(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()

	mainID := "main-1"
	subID := "sub-1"
	if err := convRepo.Create(ctx, &model.Conversation{ID: mainID, UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	if err := convRepo.Create(ctx, &model.Conversation{ID: subID, UserID: "u1", ParentID: &mainID}); err != nil {
		t.Fatal(err)
	}

	orch := newSubAgentOrchestrator(&syncMockLLM{}, convRepo, msgRepo)
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Tools: []string{"browser"}, Description: "调研", Objective: "p", ParentConvID: subID, ClientTools: testClientToolOpts(),
	})
	if res.Success {
		t.Fatal("子会话再派生子任务应被拒绝")
	}
	if !strings.Contains(res.Error, "深度限制") {
		t.Errorf("错误应说明深度限制: %s", res.Error)
	}
}

func TestRunSubAgent_Completes(t *testing.T) {
	convRepo, msgRepo, db, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()

	mainID := "main-1"
	if err := convRepo.Create(ctx, &model.Conversation{ID: mainID, UserID: "u1"}); err != nil {
		t.Fatal(err)
	}

	llmClient := &syncMockLLM{responses: []llm.Message{
		{Content: `<worker_result><summary>结论</summary></worker_result>`},
	}}
	orch := newSubAgentOrchestrator(llmClient, convRepo, msgRepo)
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Description: "调研LLM", Objective: "去调研", Tools: []string{"browser"}, ParentConvID: mainID, ClientTools: testClientToolOpts(),
	})

	if !res.Success {
		t.Fatalf("应成功: %+v", res)
	}
	if res.State != "completed" || res.ConvID == "" {
		t.Errorf("state/convID 错误: %+v", res)
	}
	if !strings.Contains(res.Text, "<worker_result") || !strings.Contains(res.Text, "结论") {
		t.Errorf("Text 应为 worker_result envelope: %s", res.Text)
	}

	subConv, err := convRepo.FindByID(ctx, res.ConvID)
	if err != nil || subConv == nil {
		t.Fatalf("子会话应存在: %v", err)
	}
	extra, err := convRepo.GetExtra(ctx, res.ConvID)
	if err != nil || extra == nil || extra.SubAgentType != "worker" {
		t.Errorf("子会话 Extra.SubAgentType 应为 worker: %+v", extra)
	}
	if len(extra.WorkerTools) != 1 || extra.WorkerTools[0] != "browser" {
		t.Errorf("子会话应记录工具组: %+v", extra.WorkerTools)
	}
	if subConv.ParentID == nil || *subConv.ParentID != mainID {
		t.Errorf("ParentID 应指向主会话: %v", subConv.ParentID)
	}

	var count int64
	db.Model(&model.Message{}).Where("conversation_id = ?", res.ConvID).Count(&count)
	if count != 2 {
		t.Errorf("子会话应落库 2 条消息, got %d", count)
	}
}

// cancelOnChatLLM — 首次 ChatSync 时触发父 ctx 取消，模拟用户中断/停止当前轮。
type cancelOnChatLLM struct {
	cancel context.CancelFunc
}

func (m *cancelOnChatLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	m.cancel()
	return llm.Message{}, ctx.Err()
}
func (m *cancelOnChatLLM) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, errors.New("not implemented")
}
func (m *cancelOnChatLLM) ChatWithRawJSON(ctx context.Context, requestBody json.RawMessage) (llm.Message, error) {
	return llm.Message{}, errors.New("not implemented")
}
func (m *cancelOnChatLLM) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string {
	return base
}
func (m *cancelOnChatLLM) ModelName() string { return "cancel" }

func TestRunSubAgent_PersistsResultOnParentCancel(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	mainID := "main-1"
	if err := convRepo.Create(context.Background(), &model.Conversation{ID: mainID, UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	orch := newSubAgentOrchestrator(&cancelOnChatLLM{cancel: cancel}, convRepo, msgRepo)
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Description: "取消测试", Objective: "p", Tools: []string{"retrieval"}, ParentConvID: mainID,
	})
	if res.Success {
		t.Fatal("canceled worker should fail")
	}
	if res.State != "failed" || res.ConvID == "" {
		t.Fatalf("result should be failed with sub conv id: %+v", res)
	}
	// 用全新的 ctx 读回：父 ctx 已取消，仍必须能看到终态落库
	extra, err := convRepo.GetExtra(context.Background(), res.ConvID)
	if err != nil || extra == nil {
		t.Fatalf("GetExtra: %v %+v", err, extra)
	}
	if extra.SubAgentResult == nil {
		t.Fatal("SubAgentResult should be persisted even when parent ctx canceled")
	}
	if extra.SubAgentResult.State != "failed" || !strings.Contains(extra.SubAgentResult.Error, "context canceled") {
		t.Fatalf("SubAgentResult = %+v, want failed/context canceled", extra.SubAgentResult)
	}
	if extra.SubAgentResult.EndedAt.IsZero() {
		t.Fatal("EndedAt should be set")
	}
}

func TestRunSubAgent_TimeoutSalvagesPartial(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()

	mainID := "main-1"
	if err := convRepo.Create(ctx, &model.Conversation{ID: mainID, UserID: "u1"}); err != nil {
		t.Fatal(err)
	}

	orch := newSubAgentOrchestrator(&blockingLLM{}, convRepo, msgRepo)
	orch.subAgentTimeout = 50 * time.Millisecond

	start := time.Now()
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Description: "调研", Objective: "p", Tools: []string{"browser"}, ParentConvID: mainID, ClientTools: testClientToolOpts(),
	})
	if time.Since(start) > 2*time.Second {
		t.Errorf("超时兜底过慢: %v", time.Since(start))
	}
	if res.Success {
		t.Fatal("超时应失败")
	}
	if res.State != "timeout" {
		t.Errorf("state 应为 timeout, got %s", res.State)
	}
	if !strings.Contains(res.Text, "<worker_result") {
		t.Errorf("超时应返回 worker_result（含部分成果）: %s", res.Text)
	}
}
func TestSubAgent_EventForwarding(t *testing.T) {
	orch := &Orchestrator{}
	mainEvents := make(chan *llm.StreamEvent, 16)
	fwd := orch.makeSubAgentForwarder(mainEvents, "sub-1", "调研LLM")

	// client_tool_call 必须送达
	fwd(&llm.StreamEvent{Type: "client_tool_call", Content: "payload"})
	// status 打包为 subagent 事件（含 conv_id）
	fwd(&llm.StreamEvent{Type: "mini_react:status", Content: "第 2/20 轮"})
	// tool_call 打包为 subagent 事件
	fwd(&llm.StreamEvent{Type: "mini_react:tool_call", Content: `{"tool":"webfetch"}`})
	// thought/done 丢弃
	fwd(&llm.StreamEvent{Type: "mini_react:thought", Content: "思考"})
	fwd(&llm.StreamEvent{Type: "mini_react:done", Content: "{}"})

	close(mainEvents)
	var got []*llm.StreamEvent
	for evt := range mainEvents {
		got = append(got, evt)
	}
	if len(got) != 3 {
		t.Fatalf("应转发 3 个事件, got %d: %+v", len(got), got)
	}
	if got[0].Type != "client_tool_call" || got[0].Content != "payload" {
		t.Errorf("client_tool_call 转发错误: %+v", got[0])
	}
	// subagent 事件：JSON 含 conv_id/description/type/content
	var e1, e2 subAgentEvent
	if err := json.Unmarshal([]byte(got[1].Content), &e1); err != nil {
		t.Fatalf("subagent 事件应为 JSON: %v", err)
	}
	if e1.ConvID != "sub-1" || e1.Description != "调研LLM" || e1.Type != "status" || e1.Content != "第 2/20 轮" {
		t.Errorf("status 打包错误: %+v", e1)
	}
	if err := json.Unmarshal([]byte(got[2].Content), &e2); err != nil {
		t.Fatalf("subagent 事件应为 JSON: %v", err)
	}
	if e2.Type != "tool_call" || !strings.Contains(e2.Content, "webfetch") {
		t.Errorf("tool_call 打包错误: %+v", e2)
	}

	// nil 通道 = 丢弃全部
	noop := orch.makeSubAgentForwarder(nil, "sub-1", "d")
	noop(&llm.StreamEvent{Type: "client_tool_call", Content: "x"})
}

// TestSubAgent_MsgSinkPersists — 子循环消息完整落库（可观测/可调试）
func TestSubAgent_MsgSinkPersists(t *testing.T) {
	sink := &recordingMsgSink{}
	llmClient := &syncMockLLM{responses: []llm.Message{
		{Content: "第一轮", ToolCalls: []llm.ToolCall{{ID: "call-1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{}`}}}},
		{Content: "最终结果"},
	}}
	m := NewMiniReAct(&MiniReActConfig{
		Client:        llmClient,
		Tools:         registryWithUnifiedSearch().GetLLMToolsFiltered([]string{"unified_search"}),
		ToolRegistry:  registryWithUnifiedSearch(),
		SystemPrompt:  "sys",
		UserID:        "u1",
		ConvID:        "sub-1",
		MaxIterations: 5,
		Caller:        "test",
		SubAgent:      SubAgentExt{MsgSink: sink},
	})
	result, err := m.Run(context.Background(), "任务")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.FinalContent != "最终结果" {
		t.Errorf("unexpected final: %s", result.FinalContent)
	}
	if len(sink.users) != 1 || sink.users[0] != "任务" {
		t.Errorf("user 消息未落库: %+v", sink.users)
	}
	if len(sink.asst) != 2 {
		t.Errorf("assistant 消息应落库 2 条（含工具轮）, got %d", len(sink.asst))
	}
	if len(sink.tools) != 1 || !strings.Contains(sink.tools[0], "call-1") {
		t.Errorf("tool 消息未落库: %+v", sink.tools)
	}
}

func TestMiniReAct_WhitelistGuard(t *testing.T) {
	llmClient := &syncMockLLM{responses: []llm.Message{
		{Content: "", ToolCalls: []llm.ToolCall{{ID: "c1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{}`}}}},
		{Content: "done"},
	}}
	m := NewMiniReAct(&MiniReActConfig{
		Client:        llmClient,
		Tools:         registryWithUnifiedSearch().GetLLMToolsFiltered([]string{"unified_search"}),
		ToolRegistry:  registryWithUnifiedSearch(),
		SystemPrompt:  "sys",
		UserID:        "u1",
		MaxIterations: 5,
		Caller:        "test",
		SubAgent:      SubAgentExt{AllowedTools: map[string][]string{}}, // 空 map = 全部拒绝，不含 unified_search
	})
	result, err := m.Run(context.Background(), "任务")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if len(result.ToolCallLog) != 1 {
		t.Fatalf("应记录 1 次工具调用, got %d", len(result.ToolCallLog))
	}
	if result.ToolCallLog[0].Result.Success {
		t.Error("白名单外工具应被拦截")
	}
	if !strings.Contains(result.ToolCallLog[0].Result.Error, "不在白名单中") {
		t.Errorf("拦截错误信息: %s", result.ToolCallLog[0].Result.Error)
	}
}

// 执行超时不置位 unavailable（客户端可能只是慢，可重试）
func TestMiniReAct_ClientToolTimeoutNoFastFail(t *testing.T) {
	bridge := NewClientToolBridge()
	m := NewMiniReAct(&MiniReActConfig{
		Client:        &blockingLLM{},
		ToolRegistry:  noopRegistry(),
		SystemPrompt:  "sys",
		UserID:        "u1",
		MaxIterations: 5,
		Caller:        "test",
		SubAgent: SubAgentExt{
			ClientTools:       []ClientTool{{ServerName: "browser", Name: "navigate", IsReadOnly: true}},
			ClientBridge:      bridge,
			ClientToolTimeout: 30 * time.Millisecond,
		},
		OnEvent: func(*llm.StreamEvent) bool { return true },
	})
	// 首个超时：不置位，可重试
	_, unavailable := m.execClientTool(context.Background(), tool.ToolCall{Tool: "browser", Function: "navigate"})
	if unavailable {
		t.Fatal("执行超时不应标记不可用")
	}
	if m.clientToolsUnavailable {
		t.Fatal("执行超时不应置位 clientToolsUnavailable")
	}
	// 后续调用真实执行（再超时），而非快速失败
	r, _ := m.execClientTool(context.Background(), tool.ToolCall{Tool: "browser", Function: "navigate"})
	if r.Success || strings.Contains(r.Error, "已跳过") {
		t.Errorf("超时后应可重试（真实执行）: %+v", r)
	}
}

// 送达失败（事件未到客户端）= 真断连：置位 unavailable，后续快速失败
func TestMiniReAct_ClientToolSendFailFastFails(t *testing.T) {
	bridge := NewClientToolBridge()
	m := NewMiniReAct(&MiniReActConfig{
		Client:        &blockingLLM{},
		ToolRegistry:  noopRegistry(),
		SystemPrompt:  "sys",
		UserID:        "u1",
		MaxIterations: 5,
		Caller:        "test",
		SubAgent: SubAgentExt{
			ClientTools:       []ClientTool{{ServerName: "browser", Name: "navigate", IsReadOnly: true}},
			ClientBridge:      bridge,
			ClientToolTimeout: 2 * time.Second,
		},
		// 模拟事件送达失败（forwarder 5s 超时丢弃）：OnEvent 返回 false
		OnEvent: func(*llm.StreamEvent) bool { return false },
	})
	_, unavailable := m.execClientTool(context.Background(), tool.ToolCall{Tool: "browser", Function: "navigate"})
	if !unavailable {
		t.Fatal("送达失败应标记不可用（真断连）")
	}
	if !m.clientToolsUnavailable {
		t.Fatal("送达失败应置位 clientToolsUnavailable")
	}
	// 后续快速失败
	r, _ := m.execClientTool(context.Background(), tool.ToolCall{Tool: "browser", Function: "navigate"})
	if r.Success || !strings.Contains(r.Error, "已跳过") {
		t.Errorf("断连后后续客户端工具应快速失败: %+v", r)
	}
}

func TestSummarizeToolCallLog(t *testing.T) {
	logs := []ToolCallLog{
		{Tool: "webfetch", Function: "fetch_url", Result: &tool.Result{Success: true, Data: json.RawMessage(`{"text":"内容"}`)}},
		{Tool: "webfetch", Function: "fetch_url", Result: &tool.Result{Success: false, Error: "抓取失败"}},
	}
	s := summarizeToolCallLog(logs)
	if !strings.Contains(s, "[1] webfetch.fetch_url → 成功") || !strings.Contains(s, "内容") {
		t.Errorf("成功条目格式错误: %s", s)
	}
	if !strings.Contains(s, "[2] webfetch.fetch_url → 失败") || !strings.Contains(s, "抓取失败") {
		t.Errorf("失败条目格式错误: %s", s)
	}
	if s2 := summarizeToolCallLog(nil); !strings.Contains(s2, "尚未产生") {
		t.Errorf("空日志应说明: %s", s2)
	}
}

func TestBuildWorkerSystemPrompt(t *testing.T) {
	p := buildWorkerSystemPrompt([]string{"content", "retrieval"}, 20, 600)
	if !strings.Contains(p, "worker") || !strings.Contains(p, "<worker_result>") {
		t.Errorf("worker prompt 应含角色与输出契约: %s", p)
	}
	if !strings.Contains(p, "最多执行 19 轮工具调用") || !strings.Contains(p, "第 20 轮为强制总结轮") || !strings.Contains(p, "总时长约 600 秒") {
		t.Errorf("worker prompt 应含固定预算: %s", p)
	}
	if !strings.Contains(p, contentPlaybook) || !strings.Contains(p, retrievalPlaybook) {
		t.Errorf("worker prompt 应含初始组 playbook")
	}
	if strings.Contains(p, filesPlaybook) {
		t.Errorf("未启用的组 playbook 不应进 system prompt")
	}
}

func TestWorkerGroupSpecs(t *testing.T) {
	if len(workerGroupSpecs) != 6 {
		t.Fatalf("应有 6 个工具组: %+v", workerGroupSpecs)
	}
	if !slices.Equal(tool.WorkerGroupOrder, []string{"content", "retrieval", "files", "browser", "bookkeeping", "mcp"}) {
		t.Fatalf("组顺序固定: %v", tool.WorkerGroupOrder)
	}
	reg := tool.NewRegistry()
	for _, tc := range []struct {
		name   string
		groups []string
	}{
		{"document", []string{tool.WorkerGroupContent}},
		{"html", []string{tool.WorkerGroupContent}},
		{"web", []string{tool.WorkerGroupContent, tool.WorkerGroupBrowser}},
		{"image", []string{tool.WorkerGroupContent}},
		{"profile", []string{tool.WorkerGroupRetrieval}},
		{"unified_search", []string{tool.WorkerGroupRetrieval}},
		{"message_search", []string{tool.WorkerGroupRetrieval}},
		{"get_summary", []string{tool.WorkerGroupRetrieval}},
		{"event", []string{tool.WorkerGroupRetrieval}},
	} {
		reg.Register(&ephemeralMockTool{
			name: tc.name, fns: []string{"fn"},
			catalog: &tool.CatalogEntry{ShortDesc: tc.name, Groups: tc.groups},
		})
	}
	if got, want := reg.WorkerToolsForGroups([]string{tool.WorkerGroupContent}), []string{"document", "html", "image", "web"}; !slices.Equal(got, want) {
		t.Errorf("content 组推导工具不等: got %v want %v", got, want)
	}
	if got, want := reg.WorkerToolsForGroups([]string{tool.WorkerGroupRetrieval}), []string{"event", "get_summary", "message_search", "profile", "unified_search"}; !slices.Equal(got, want) {
		t.Errorf("retrieval 组推导工具不等: got %v want %v", got, want)
	}
	files := tool.WorkerGroupMetas[tool.WorkerGroupFiles]
	if !files.RequiresClient {
		t.Error("files 组应 requiresClient")
	}
	if files.ClientWhitelist["fs"] != nil || files.ClientWhitelist["shell"] != nil {
		t.Errorf("files 组 fs/shell 应整组放行: %+v", files.ClientWhitelist)
	}
	browser := tool.WorkerGroupMetas[tool.WorkerGroupBrowser]
	if !browser.RequiresClient {
		t.Error("browser 组应 requiresClient")
	}
	if _, ok := browser.ClientWhitelist["ui"]; !ok {
		t.Error("browser 组应含 ui")
	}
	for _, g := range []string{workerGroupContent, workerGroupRetrieval, workerGroupFiles, workerGroupBrowser, workerGroupBookkeeping} {
		if workerGroupSpecs[g].playbook == "" {
			t.Errorf("组 %s 缺 playbook", g)
		}
	}
	if _, ok := workerGroupSpecs["logs"]; ok {
		t.Error("logs 组已下线，不应注册")
	}
}

func TestRunSubAgent_UnknownType(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	orch := newSubAgentOrchestrator(&syncMockLLM{}, convRepo, msgRepo)
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		SubAgentType: "explore", Description: "调研", Prompt: "p", ParentConvID: "main-1", ClientTools: testClientToolOpts(),
	})
	if res.Success {
		t.Fatal("未知类型应失败")
	}
	if !strings.Contains(res.Error, "未知子任务类型") {
		t.Errorf("应提示未知类型: %s", res.Error)
	}
	// 不创建子会话
	var count int64
	convRepo.DB().Model(&model.Conversation{}).Where("parent_id = ?", "main-1").Count(&count)
	if count != 0 {
		t.Errorf("未知类型不应创建子会话, got %d", count)
	}
}

func TestRunSubAgent_RequiresClient(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	orch := newSubAgentOrchestrator(&syncMockLLM{}, convRepo, msgRepo)
	// 请求未携带客户端工具（客户端离线）
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Tools: []string{"browser"}, Description: "调研", Objective: "p", ParentConvID: "main-1",
	})
	if res.Success {
		t.Fatal("客户端离线应失败")
	}
	if !strings.Contains(res.Error, "需要 macOS 客户端") {
		t.Errorf("应提示客户端在线要求: %s", res.Error)
	}
	// file_explore 同理
	res2 := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Tools: []string{"files"}, Description: "检索", Objective: "p", ParentConvID: "main-1",
	})
	if res2.Success || !strings.Contains(res2.Error, "需要 macOS 客户端") {
		t.Errorf("file_explore 离线应失败: %+v", res2)
	}
	// 不创建子会话
	var count int64
	convRepo.DB().Model(&model.Conversation{}).Where("parent_id = ?", "main-1").Count(&count)
	if count != 0 {
		t.Errorf("离线失败不应创建子会话, got %d", count)
	}
}

// TestRunSubAgent_UserContext_NoClientRequired — user_context 纯服务端，无客户端工具也能跑
// （对比 web/file 的离线失败用例）。无 ClientTools、bridge 为 nil 均不阻塞。
func TestRunSubAgent_UserContext_NoClientRequired(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	orch := newSubAgentOrchestrator(&syncMockLLM{responses: []llm.Message{{Content: `<worker_result><summary>结论</summary></worker_result>`}}}, convRepo, msgRepo)
	orch.clientBridge = nil // user_context 不依赖客户端桥
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Tools: []string{"retrieval"}, Description: "查我上次说的计划", Objective: "p", ParentConvID: "main-1",
	})
	if !res.Success {
		t.Fatalf("无客户端工具也应成功: %+v", res)
	}
	if res.State != "completed" || res.ConvID == "" {
		t.Errorf("state/convID 错误: %+v", res)
	}
	if !strings.Contains(res.Text, "<worker_result") {
		t.Errorf("Text 应为 worker_result envelope: %s", res.Text)
	}
}

func TestRunSubAgent_FileExplore_ClientWithoutFs(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	orch := newSubAgentOrchestrator(&syncMockLLM{}, convRepo, msgRepo)
	// 客户端在线但只带浏览器工具（无 fs）
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Tools: []string{"files"}, Description: "检索", Objective: "p", ParentConvID: "main-1", ClientTools: testClientToolOpts(),
	})
	if res.Success {
		t.Fatal("file_explore 无 fs 工具应失败")
	}
	if !strings.Contains(res.Error, "客户端未提供") {
		t.Errorf("应提示缺少本地工具: %s", res.Error)
	}
	// 不留下孤儿子会话（错误路径在创建子会话之前）
	var count int64
	convRepo.DB().Model(&model.Conversation{}).Where("parent_id = ?", "main-1").Count(&count)
	if count != 0 {
		t.Errorf("缺少工具失败不应创建子会话, got %d", count)
	}
}

// TestRunSubAgent_Resume — 续跑复用同一子会话：不新建、历史装载、预算重置
func TestRunSubAgent_Resume(t *testing.T) {
	convRepo, msgRepo, db, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}

	// 首跑：完成
	orch := newSubAgentOrchestrator(&syncMockLLM{responses: []llm.Message{{Content: "结果A"}}}, convRepo, msgRepo)
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Tools: []string{"browser"}, Description: "调研", Objective: "首跑任务", ParentConvID: "main-1", ClientTools: testClientToolOpts(),
	})
	if !res.Success {
		t.Fatalf("首跑应成功: %+v", res)
	}

	// 续跑：带 task_id 复用同一子会话，历史装载进 LLM 上下文
	llm2 := &syncMockLLM{responses: []llm.Message{{Content: "结果B"}}}
	orch2 := newSubAgentOrchestrator(llm2, convRepo, msgRepo)
	res2 := orch2.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Tools: []string{"browser"}, Description: "调研", Objective: "继续调研", ParentConvID: "main-1",
		ClientTools: testClientToolOpts(), TaskID: res.ConvID,
	})
	if !res2.Success {
		t.Fatalf("续跑应成功: %+v", res2)
	}
	if res2.ConvID != res.ConvID {
		t.Errorf("续跑应复用同一子会话: %s != %s", res2.ConvID, res.ConvID)
	}

	// 只创建 1 个子会话
	var convCount int64
	db.Model(&model.Conversation{}).Where("parent_id = ?", "main-1").Count(&convCount)
	if convCount != 1 {
		t.Errorf("应只有 1 个子会话, got %d", convCount)
	}

	// 续跑请求 messages = 历史（首跑 user 消息）+ 新 user 消息
	if len(llm2.reqs) == 0 || len(llm2.reqs[0].Messages) < 3 {
		t.Fatalf("续跑请求应含历史+新消息: %+v", llm2.reqs)
	}
	req := llm2.reqs[0].Messages
	if req[0].Role != "user" || !strings.Contains(req[0].Content, "首跑任务") {
		t.Errorf("历史首条应为首跑 user 消息: %+v", req[0])
	}
	if req[len(req)-1].Role != "user" || !strings.Contains(req[len(req)-1].Content, "继续调研") {
		t.Errorf("末条应为新 user 消息: %+v", req[len(req)-1])
	}

	// 落库：2 轮 × (user+assistant) = 4 条
	var msgCount int64
	db.Model(&model.Message{}).Where("conversation_id = ?", res.ConvID).Count(&msgCount)
	if msgCount != 4 {
		t.Errorf("子会话应落库 4 条消息, got %d", msgCount)
	}
}

// TestRunSubAgent_ResumeCompactsLargeHistoryBeforeReplay — 续跑超过 worker 阈值时先同步压缩再装 checkpoint
func TestRunSubAgent_ResumeCompactsLargeHistoryBeforeReplay(t *testing.T) {
	convRepo, msgRepo, db, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}

	// 首跑：无 compRepo，不触发后台压缩，留下 user+assistant 两条历史
	llm1 := &syncMockLLM{responses: []llm.Message{
		{Content: `<worker_result><summary>首跑结论</summary></worker_result>`},
	}}
	orch1 := newSubAgentOrchestrator(llm1, convRepo, msgRepo)
	firstCtx := llmcost.WithTurnAnchor(ctx, "anchor-first")
	res1 := orch1.RunSubAgent(firstCtx, &tool.SubAgentRunOptions{
		Tools: []string{"browser"}, Description: "调研", Objective: "首跑任务", ParentConvID: "main-1", ClientTools: testClientToolOpts(),
	})
	if !res1.Success {
		t.Fatalf("首跑应成功: %+v", res1)
	}
	if len(llm1.anchors) != 1 || llm1.anchors[0] != "anchor-first" {
		t.Fatalf("首跑 worker 锚点应为 anchor-first: %v", llm1.anchors)
	}

	// 续跑：worker 阈值很低 → 先同步压缩（第 1 次 ChatSync），再带 checkpoint 跑 worker（第 2 次 ChatSync）
	llm2 := &syncMockLLM{responses: []llm.Message{
		{Content: okSummary("续跑前压缩")},
		{Content: `<worker_result><summary>续跑结论</summary></worker_result>`, Usage: &llm.Usage{PromptTokens: 10, CompletionTokens: 10}},
	}}
	orch2 := newSubAgentOrchestrator(llm2, convRepo, msgRepo)
	orch2.compRepo = service.NewConversationCompactionRepo(db, service.NewConversationRuntime())
	orch2.compactionThreshold = 100000
	orch2.subAgentCompactionThreshold = 100 // system prompt + tools 估算已远超 100
	orch2.compactionKeepTokens = 5
	defer orch2.waitCompactions()
	// 模拟主循环调用上下文：父 ctx 已挂锚点 + main_chat/re_act_loop scenario，验证续跑压缩显式脱钩覆盖
	runCtx := llmcost.WithTurnAnchor(ctx, "anchor-resume")
	runCtx = llmcost.WithScenario(runCtx, llmcost.SubReActLoop, llmcost.ScenarioSpec{
		UserID: "u1",
		ConvID: "main-1",
	})
	res2 := orch2.RunSubAgent(runCtx, &tool.SubAgentRunOptions{
		Tools: []string{"browser"}, Description: "续跑", Objective: "继续调研", ParentConvID: "main-1", ClientTools: testClientToolOpts(), TaskID: res1.ConvID,
	})
	if !res2.Success || res2.ConvID != res1.ConvID {
		t.Fatalf("续跑应成功并复用子会话: %+v", res2)
	}
	if len(llm2.reqs) != 2 {
		t.Fatalf("应出现 压缩 + worker 两次请求, got %d", len(llm2.reqs))
	}
	for i := 0; i < 2; i++ {
		if llm2.reqs[i].Thinking == nil || !*llm2.reqs[i].Thinking || llm2.reqs[i].Effort != "low" {
			t.Fatalf("req[%d] 应带默认 worker low thinking: thinking=%v effort=%q", i, llm2.reqs[i].Thinking, llm2.reqs[i].Effort)
		}
	}
	// 压缩调用应记 compaction 场景 + 子会话（不能沿用父主循环 re_act_loop scenario）
	if len(llm2.scenarios) < 1 {
		t.Fatal("缺少 LLM scenario 记录")
	}
	sc := llm2.scenarios[0]
	if sc.Category != llmcost.CategoryMainChat || sc.SubCategory != llmcost.SubCompaction ||
		sc.UserID != "u1" || sc.ConvID != res1.ConvID {
		t.Fatalf("续跑前压缩应覆盖为 compaction + 子会话: %+v", sc)
	}
	if len(llm2.anchors) != 2 || llm2.anchors[0] != "" || llm2.anchors[1] != "anchor-resume" {
		t.Fatalf("续跑压缩应脱钩锚点、worker 调用继承当前轮锚点: %v", llm2.anchors)
	}
	if len(llm2.scenarios) < 2 || llm2.scenarios[1].SubCategory != llmcost.SubSubAgentRun || llm2.scenarios[1].ConvID != res1.ConvID {
		t.Fatalf("worker 调用场景应为 sub_agent_run + 子会话: %+v", llm2.scenarios)
	}
	// 第 1 次：压缩摘要请求（worker 静态 system prompt + 摘要指令，不含新 brief）
	if !strings.Contains(llm2.reqs[0].SystemPrompt, "你是 xhanHelper 的 worker") {
		t.Errorf("压缩请求应使用 worker system prompt: %s", llm2.reqs[0].SystemPrompt)
	}
	if len(llm2.reqs[0].Tools) == 0 {
		t.Error("压缩请求应携带 worker 工具定义（缓存/口径一致）")
	}
	lastSummaryMsg := llm2.reqs[0].Messages[len(llm2.reqs[0].Messages)-1]
	if strings.Contains(lastSummaryMsg.Content, "继续调研") {
		t.Errorf("压缩摘要请求不应包含本次新 brief: %s", lastSummaryMsg.Content)
	}
	// 第 2 次：worker 请求首条为 checkpoint，末尾是本次 brief
	workerMsgs := llm2.reqs[1].Messages
	if len(workerMsgs) < 2 || !strings.HasPrefix(workerMsgs[0].Content, checkpointOpenTag) {
		t.Fatalf("续跑 worker 首条应为 checkpoint: %+v", workerMsgs)
	}
	if last := workerMsgs[len(workerMsgs)-1]; last.Role != "user" || !strings.Contains(last.Content, "继续调研") {
		t.Errorf("续跑 worker 末条应为新 brief: %+v", last)
	}
	comp, err := orch2.compRepo.LatestByConversation(ctx, res1.ConvID)
	if err != nil || comp == nil || comp.TriggerMode != model.CompactionTriggerAuto || comp.ThroughMsgID == "" {
		t.Fatalf("续跑前应落一条 auto compaction: comp=%+v err=%v", comp, err)
	}
}

func TestRunSubAgent_ResumeCompactionReasoningEffortVariants(t *testing.T) {
	cases := []struct {
		name         string
		effort       string
		wantThinking bool
		wantEffort   string
	}{
		{"high", "high", true, "high"},
		{"none", "none", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			convRepo, msgRepo, db, cleanup := setupSubAgentRepos(t)
			defer cleanup()
			ctx := context.Background()
			if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
				t.Fatal(err)
			}
			orch1 := newSubAgentOrchestrator(&syncMockLLM{responses: []llm.Message{
				{Content: `<worker_result><summary>首跑结论</summary></worker_result>`},
			}}, convRepo, msgRepo)
			res1 := orch1.RunSubAgent(ctx, &tool.SubAgentRunOptions{
				Tools: []string{"retrieval"}, Description: "调研", Objective: "首跑任务", ParentConvID: "main-1",
			})
			if !res1.Success {
				t.Fatalf("首跑应成功: %+v", res1)
			}

			llm2 := &syncMockLLM{responses: []llm.Message{
				{Content: okSummary("续跑前压缩")},
				{Content: `<worker_result><summary>续跑结论</summary></worker_result>`, Usage: &llm.Usage{PromptTokens: 10, CompletionTokens: 10}},
			}}
			orch2 := newSubAgentOrchestrator(llm2, convRepo, msgRepo)
			orch2.compRepo = service.NewConversationCompactionRepo(db, service.NewConversationRuntime())
			orch2.compactionThreshold = 100000
			orch2.subAgentCompactionThreshold = 100
			orch2.compactionKeepTokens = 5
			orch2.subAgentReasoningEffort = tc.effort
			res2 := orch2.RunSubAgent(ctx, &tool.SubAgentRunOptions{
				Tools: []string{"retrieval"}, Description: "续跑", Objective: "继续调研", ParentConvID: "main-1", TaskID: res1.ConvID,
			})
			if !res2.Success {
				t.Fatalf("续跑应成功: %+v", res2)
			}
			if len(llm2.reqs) != 2 {
				t.Fatalf("应出现 压缩 + worker 两次请求, got %d", len(llm2.reqs))
			}
			for i := 0; i < 2; i++ {
				req := llm2.reqs[i]
				if req.Thinking == nil || *req.Thinking != tc.wantThinking || req.Effort != tc.wantEffort {
					t.Fatalf("req[%d] thinking/effort=(%v,%q), want (%v,%q)", i, req.Thinking, req.Effort, tc.wantThinking, tc.wantEffort)
				}
			}
		})
	}
}

// TestRunSubAgent_ResumeInvalidTaskID_Errors — task_id 不可复用 → 报错，不静默新建
func TestRunSubAgent_ResumeInvalidTaskID_Errors(t *testing.T) {
	convRepo, msgRepo, db, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	extraJSON, _ := json.Marshal(&model.ConversationExtra{SubAgentType: "web_explore"})
	mainID := "main-1"
	// 跨用户
	if err := convRepo.Create(ctx, &model.Conversation{ID: "other-sub", UserID: "u2", ParentID: &mainID, Extra: string(extraJSON)}); err != nil {
		t.Fatal(err)
	}
	// 跨主会话（同用户挂别的父会话）
	otherMain := "other-main"
	if err := convRepo.Create(ctx, &model.Conversation{ID: "other-parent-sub", UserID: "u1", ParentID: &otherMain, Extra: string(extraJSON)}); err != nil {
		t.Fatal(err)
	}
	orch := newSubAgentOrchestrator(&syncMockLLM{responses: []llm.Message{{Content: "结果"}}}, convRepo, msgRepo)
	for _, tid := range []string{"nonexistent", "other-sub", "other-parent-sub"} {
		res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
			Tools: []string{"browser"}, Description: "调研", Objective: "p", ParentConvID: "main-1", ClientTools: testClientToolOpts(), TaskID: tid,
		})
		if res.Success {
			t.Fatalf("task_id=%s 应报错而非静默新建: %+v", tid, res)
		}
		if !strings.Contains(res.Error, "不可复用") {
			t.Errorf("task_id=%s 错误应提示不可复用: %s", tid, res.Error)
		}
	}
	// main-1 下子会话 = other-sub = 1（无效 task_id 不新建）
	var count int64
	db.Model(&model.Conversation{}).Where("parent_id = ?", "main-1").Count(&count)
	if count != 1 {
		t.Errorf("无效 task_id 不应新建子会话, 应 1 个, got %d", count)
	}
}

// ---- 成本中心接入测试 ----

type costRecorder struct {
	mu      sync.Mutex
	records []llmcost.UsageRecord
}

func (r *costRecorder) Record(rec llmcost.UsageRecord) {
	r.mu.Lock()
	r.records = append(r.records, rec)
	r.mu.Unlock()
}

func (r *costRecorder) snapshot() []llmcost.UsageRecord {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]llmcost.UsageRecord(nil), r.records...)
}

// TestRunSubAgent_CostScenario — 子循环 LLM 调用记入成本中心（main_chat/sub_agent_run，ConvID=子会话）
func TestRunSubAgent_CostScenario(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()

	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}

	rec := &costRecorder{}
	llmClient := &syncMockLLM{responses: []llm.Message{{Content: "调研结论", Usage: &llm.Usage{PromptTokens: 10, CompletionTokens: 20}}}}
	wrapped := llmcost.WrapLLMClient(llmClient, rec)

	orch := newSubAgentOrchestrator(wrapped, convRepo, msgRepo)
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Tools: []string{"browser"}, Description: "调研", Objective: "p", ParentConvID: "main-1", ClientTools: testClientToolOpts(),
	})
	if !res.Success {
		t.Fatalf("RunSubAgent: %+v", res)
	}
	// CostTracker record 是异步的（go t.record），轮询等待
	deadline := time.Now().Add(2 * time.Second)
	for len(rec.snapshot()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	records := rec.snapshot()
	if len(records) != 1 {
		t.Fatalf("应记录 1 条成本, got %d", len(records))
	}
	r := records[0]
	if r.Category != llmcost.CategoryMainChat || r.SubCategory != llmcost.SubSubAgentRun {
		t.Errorf("场景应为 main_chat/sub_agent_run, got %s/%s", r.Category, r.SubCategory)
	}
	if r.ConvID != res.ConvID {
		t.Errorf("ConvID 应为子会话 %s, got %s", res.ConvID, r.ConvID)
	}
	if r.UserID != "u1" {
		t.Errorf("UserID 错误: %s", r.UserID)
	}
}

// ---- 标签清理 ----

func TestSubAgentOpenedBrowserTabs(t *testing.T) {
	logs := []ToolCallLog{
		{Tool: "browser", Function: "agent_browser_open", Result: &tool.Result{Success: true, Data: json.RawMessage(`{"tabId":"browser-1"}`)}},
		{Tool: "browser", Function: "agent_browser_snapshot", Result: &tool.Result{Success: true}},
		{Tool: "unified_search", Function: "semantic_search", Result: &tool.Result{Success: true}},
	}
	if !subAgentOpenedBrowserTabs(logs) {
		t.Error("含 agent_browser_open 应返回 true")
	}
	// 失败/被拦截的 open 也应算（标签已入池，必须清理）
	failed := []ToolCallLog{{Tool: "browser", Function: "agent_browser_open", Result: &tool.Result{Success: false, Error: "打开失败"}}}
	if !subAgentOpenedBrowserTabs(failed) {
		t.Error("失败的 open 也应返回 true")
	}
	if subAgentOpenedBrowserTabs(nil) {
		t.Error("空日志应返回 false")
	}
	if subAgentOpenedBrowserTabs([]ToolCallLog{{Tool: "browser", Function: "agent_browser_snapshot"}}) {
		t.Error("未 open 应返回 false")
	}
}

// TestRunSubAgent_ClosesTabsOnEnd — 子任务结束后按 owner 批量发 agent_browser_close 清理
func TestRunSubAgent_ClosesTabsOnEnd(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}

	bridge := NewClientToolBridge()
	mainEvents := make(chan *llm.StreamEvent, 64)
	orch := newSubAgentOrchestrator(nil, convRepo, msgRepo)
	orch.clientBridge = bridge
	orch.registry = noopRegistry()
	orch.clientToolTimeout = 2 * time.Second
	orch.subAgentCleanupTimeout = 2 * time.Second
	orch.flashClient = &syncMockLLM{responses: []llm.Message{
		{Content: "", ToolCalls: []llm.ToolCall{{ID: "c1", Function: llm.ToolCallFunction{Name: "browser__agent_browser_open", Arguments: `{"url":"https://example.com","background":true}`}}}},
		{Content: "调研完成"},
	}}

	// 模拟客户端：消费 client_tool_call，open 回传 tabId，agent_browser_close 回传成功
	type closeEvt struct{ owner string }
	closed := make(chan closeEvt, 4)
	go func() {
		for evt := range mainEvents {
			if evt.Type != "client_tool_call" {
				continue
			}
			var payload struct {
				CallID   string                 `json:"call_id"`
				ToolName string                 `json:"tool_name"`
				Args     map[string]interface{} `json:"arguments"`
				Owner    string                 `json:"owner"`
			}
			if json.Unmarshal([]byte(evt.Content), &payload) != nil {
				continue
			}
			if payload.ToolName == "browser__agent_browser_open" {
				res := ClientToolResult{Result: json.RawMessage(`{"tabId":"browser-1","title":"Example"}`)}
				_ = bridge.OnResult(payload.CallID, "u1", res)
			} else if payload.ToolName == "browser__agent_browser_close" {
				closed <- closeEvt{owner: payload.Owner}
				_ = bridge.OnResult(payload.CallID, "u1", ClientToolResult{Result: json.RawMessage(`{"closed":true,"count":1}`)})
			}
		}
	}()

	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Tools: []string{"browser"}, Description: "调研", Objective: "p", ParentConvID: "main-1", MainEvents: mainEvents,
		ClientTools: []tool.ClientToolInfo{{ServerName: "browser", Name: "agent_browser_open", IsReadOnly: true}},
	})
	if !res.Success {
		t.Fatalf("RunSubAgent: %+v", res)
	}
	select {
	case evt := <-closed:
		if !strings.HasPrefix(evt.owner, "subagent:") {
			t.Errorf("清理必须带子任务 owner（否则客户端归属保护会拒绝），got %q", evt.owner)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("未收到 agent_browser_close 清理事件")
	}
	select {
	case evt := <-closed:
		t.Errorf("不应重复关闭: owner=%s", evt.owner)
	default:
	}
}

// TestRunSubAgent_EmitsStartEnd — 子任务活动面板 start/end 事件
func TestRunSubAgent_EmitsStartEnd(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}

	orch := newSubAgentOrchestrator(&syncMockLLM{responses: []llm.Message{{Content: "结论"}}}, convRepo, msgRepo)
	mainEvents := make(chan *llm.StreamEvent, 16)
	startCh := make(chan subAgentEvent, 2)
	go func() {
		for evt := range mainEvents {
			if evt.Type != "subagent" {
				continue
			}
			var e subAgentEvent
			if json.Unmarshal([]byte(evt.Content), &e) == nil {
				startCh <- e
			}
		}
	}()

	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Tools: []string{"browser"}, Description: "调研", Objective: "p", ParentConvID: "main-1", ClientTools: testClientToolOpts(), MainEvents: mainEvents,
	})
	if !res.Success {
		t.Fatalf("RunSubAgent: %+v", res)
	}
	// start 事件
	select {
	case e := <-startCh:
		if e.Type != "start" || e.State != "started" || e.ConvID != res.ConvID || e.Description != "调研" {
			t.Errorf("start 事件错误: %+v", e)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("未收到 start 事件")
	}
	// end 事件（跳过中间的 status/tool_call）
	deadline := time.After(2 * time.Second)
	for {
		select {
		case e := <-startCh:
			if e.Type == "end" {
				if e.State != "completed" || e.ConvID != res.ConvID {
					t.Errorf("end 事件错误: %+v", e)
				}
				return
			}
		case <-deadline:
			t.Fatal("未收到 end 事件")
		}
	}
}

func TestTruncateStringKeepHeadTail_NoUTF8Split(t *testing.T) {
	s := strings.Repeat("中文内容", 3000) // 12000 字符
	out := truncateStringKeepHeadTail(s, 2000)
	if !utf8.ValidString(out) {
		t.Fatal("截断后必须是合法 UTF-8")
	}
	if !strings.Contains(out, "已截断") || !strings.HasPrefix(out, "中文内容") || !strings.HasSuffix(out, "内容") {
		t.Errorf("头尾保留错误: %s...", out[:30])
	}
	// 短字符串不动
	if got := truncateStringKeepHeadTail("short", 100); got != "short" {
		t.Errorf("短字符串不应截断: %s", got)
	}
}

// TestSubAgentMsgSink_PersistsRequestJSONAndUsage — 子消息落库后 request_json 入异步 sink、
// token 用量进 Extra（msgDebug 各 tab 对齐主聊天）。
func TestSubAgentMsgSink_PersistsRequestJSONAndUsage(t *testing.T) {
	_, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	req := `{"model":"deepseek-v4-flash","messages":[{"role":"system","content":"sys"}]}`
	sink := &recordingDebugSink{}
	s := &subAgentMsgSink{msgRepo: msgRepo, convID: "sub-1", userID: "u1", debugPersistJSON: true, debugSink: sink}

	s.SaveAssistantMsg(llm.Message{
		Content:     "回复",
		Usage:       &llm.Usage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
		RequestJSON: &req,
	})

	if len(sink.submits) != 1 {
		t.Fatalf("request_json 应提交 1 次, got %d", len(sink.submits))
	}
	if *sink.submits[0].req != req {
		t.Errorf("提交的 request_json 不符: %s", *sink.submits[0].req)
	}

	m, err := msgRepo.GetByID(context.Background(), sink.submits[0].id)
	if err != nil || m == nil {
		t.Fatalf("消息应落库: %v", err)
	}
	if m.RequestJSON == nil || *m.RequestJSON != req {
		t.Errorf("消息 request_json 未落库: %v", m.RequestJSON)
	}
	if m.Extra == nil {
		t.Fatal("Extra 应写入 usage")
	}
	var extra MsgExtra
	if err := json.Unmarshal([]byte(*m.Extra), &extra); err != nil {
		t.Fatalf("Extra 解析失败: %v", err)
	}
	if extra.Usage == nil || extra.Usage.TotalTokens != 15 {
		t.Errorf("Extra.Usage 错误: %+v", extra.Usage)
	}
}

// TestSubAgentMsgSink_DebugPersistOff_NoSubmit — debug_persist_json 关闭时不提交 request_json
func TestSubAgentMsgSink_DebugPersistOff_NoSubmit(t *testing.T) {
	_, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	req := `{"messages":[]}`
	sink := &recordingDebugSink{}
	s := &subAgentMsgSink{msgRepo: msgRepo, convID: "sub-1", userID: "u1", debugPersistJSON: false, debugSink: sink}

	s.SaveAssistantMsg(llm.Message{Content: "回复", RequestJSON: &req})
	if len(sink.submits) != 0 {
		t.Fatalf("开关关闭不应提交, got %d", len(sink.submits))
	}
}

// TestRunSubAgent_ResumeUnionGroups — 续跑工具组只增不减，并写回子会话。
func TestRunSubAgent_ResumeUnionGroups(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	llm1 := &syncMockLLM{responses: []llm.Message{{Content: `<worker_result><summary>查完了</summary></worker_result>`}}}
	orch := newSubAgentOrchestrator(llm1, convRepo, msgRepo)
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Description: "查资料", Objective: "查记忆", Tools: []string{"retrieval"}, ParentConvID: "main-1",
	})
	if !res.Success {
		t.Fatalf("首跑失败: %+v", res)
	}

	llm2 := &syncMockLLM{responses: []llm.Message{{Content: `<worker_result><summary>改完了</summary></worker_result>`}}}
	orch2 := newSubAgentOrchestrator(llm2, convRepo, msgRepo)
	res2 := orch2.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Description: "改文档", Objective: "改台账", Tools: []string{"content"}, TaskID: res.ConvID, ParentConvID: "main-1",
	})
	if !res2.Success || res2.ConvID != res.ConvID {
		t.Fatalf("续跑失败或换了子会话: %+v", res2)
	}
	extra, err := convRepo.GetExtra(ctx, res.ConvID)
	if err != nil || extra == nil {
		t.Fatal(err)
	}
	if !slices.Equal(extra.WorkerTools, []string{"content", "retrieval"}) {
		t.Errorf("工具组应并集写回: %v", extra.WorkerTools)
	}
	if extra.SubAgentType != "worker" {
		t.Errorf("续跑后类型应为 worker: %s", extra.SubAgentType)
	}
}

// TestRunSubAgent_LegacyResume — 旧 task_id（无 WorkerTools）按类型推导组并可并集。
func TestRunSubAgent_LegacyResume(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	mainID := "main-1"
	extraJSON, _ := json.Marshal(&model.ConversationExtra{SubAgentType: "web_explore"})
	if err := convRepo.Create(ctx, &model.Conversation{ID: "old-sub", UserID: "u1", ParentID: &mainID, Extra: string(extraJSON)}); err != nil {
		t.Fatal(err)
	}
	llm1 := &syncMockLLM{responses: []llm.Message{{Content: `<worker_result><summary>旧会话续跑</summary></worker_result>`}}}
	orch := newSubAgentOrchestrator(llm1, convRepo, msgRepo)
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Description: "继续", Objective: "继续旧任务", Tools: []string{"retrieval"}, TaskID: "old-sub", ParentConvID: "main-1",
		ClientTools: testClientToolOpts(),
	})
	if !res.Success || res.ConvID != "old-sub" {
		t.Fatalf("旧 task_id 应可续跑: %+v", res)
	}
	extra, err := convRepo.GetExtra(ctx, "old-sub")
	if err != nil || extra == nil {
		t.Fatal(err)
	}
	if !slices.Equal(extra.WorkerTools, []string{"retrieval", "browser"}) {
		t.Errorf("旧类型 + 新组应并集: %v", extra.WorkerTools)
	}
}

// TestRunSubAgent_DynamicEnablePersists — worker 运行中 enable 的组写回 Extra，续跑仍可用。
func TestRunSubAgent_DynamicEnablePersists(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	reg := tool.NewRegistry()
	reg.Register(&fakeUnifiedSearchTool{})
	reg.Register(&ephemeralMockTool{
		name: "document", fns: []string{"get_document"},
		catalog: &tool.CatalogEntry{ShortDesc: "文档", Groups: []string{tool.WorkerGroupContent}},
	})

	llm1 := &syncMockLLM{responses: []llm.Message{
		{Content: "", ToolCalls: []llm.ToolCall{{
			ID:       "c1",
			Function: llm.ToolCallFunction{Name: "expose_tools__enable", Arguments: `{"groups":["content"]}`},
		}}},
		{Content: `<worker_result><summary>改完了</summary></worker_result>`},
	}}
	orch := newSubAgentOrchestrator(llm1, convRepo, msgRepo)
	orch.registry = reg
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Description: "改文档", Objective: "改台账", Tools: []string{"retrieval"}, ParentConvID: "main-1",
	})
	if !res.Success {
		t.Fatalf("首跑失败: %+v", res)
	}
	extra, err := convRepo.GetExtra(ctx, res.ConvID)
	if err != nil || extra == nil {
		t.Fatal(err)
	}
	if !slices.Equal(extra.WorkerTools, []string{"content", "retrieval"}) {
		t.Fatalf("动态 enable 的组应持久化: %v", extra.WorkerTools)
	}

	llm2 := &syncMockLLM{responses: []llm.Message{{Content: `<worker_result><summary>续跑</summary></worker_result>`}}}
	orch2 := newSubAgentOrchestrator(llm2, convRepo, msgRepo)
	orch2.registry = reg
	res2 := orch2.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Description: "继续", Objective: "继续改", Tools: []string{"retrieval"}, TaskID: res.ConvID, ParentConvID: "main-1",
	})
	if !res2.Success || res2.ConvID != res.ConvID {
		t.Fatalf("续跑失败: %+v", res2)
	}
	if len(llm2.reqs) == 0 || !containsToolName(llm2.reqs[0].Tools, "document") {
		t.Fatalf("续跑应带上已持久化的 content 组工具: %+v", toolNames(llm2.reqs[0].Tools))
	}
}

// TestRunSubAgent_RetiredLogsGroupResume — 旧会话只持久化了下线的 logs 组：续跑不报错，按本次 tools 重建组清单。
func TestRunSubAgent_RetiredLogsGroupResume(t *testing.T) {
	convRepo, msgRepo, _, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	mainID := "main-1"
	extraJSON, _ := json.Marshal(&model.ConversationExtra{SubAgentType: "worker", WorkerTools: []string{"logs"}})
	if err := convRepo.Create(ctx, &model.Conversation{ID: "logs-sub", UserID: "u1", ParentID: &mainID, Extra: string(extraJSON)}); err != nil {
		t.Fatal(err)
	}
	llm1 := &syncMockLLM{responses: []llm.Message{{Content: `<worker_result><summary>续跑成功</summary></worker_result>`}}}
	orch := newSubAgentOrchestrator(llm1, convRepo, msgRepo)
	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Description: "继续", Objective: "继续旧任务", Tools: []string{"retrieval"}, TaskID: "logs-sub", ParentConvID: "main-1",
	})
	if !res.Success || res.ConvID != "logs-sub" {
		t.Fatalf("只含 logs 的旧子会话应可用本次 tools 续跑: %+v", res)
	}
	extra, err := convRepo.GetExtra(ctx, "logs-sub")
	if err != nil || extra == nil {
		t.Fatal(err)
	}
	if !slices.Equal(extra.WorkerTools, []string{"retrieval"}) {
		t.Fatalf("logs 应被过滤、写回本次组: %v", extra.WorkerTools)
	}
}

// deadlineRecordingLLM — ChatSync 入口记录 ctx 剩余预算后阻塞到 ctx 取消。
type deadlineRecordingLLM struct {
	mu         sync.Mutex
	remainings []time.Duration
}

func (m *deadlineRecordingLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	if dl, ok := ctx.Deadline(); ok {
		// 必须在入口算剩余时间：调用返回后再算会被「等到截止」抹平，分不清原本给了多长预算。
		remain := time.Until(dl)
		m.mu.Lock()
		m.remainings = append(m.remainings, remain)
		m.mu.Unlock()
	}
	<-ctx.Done()
	return llm.Message{}, ctx.Err()
}
func (m *deadlineRecordingLLM) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, errors.New("not implemented")
}
func (m *deadlineRecordingLLM) ChatWithRawJSON(ctx context.Context, requestBody json.RawMessage) (llm.Message, error) {
	return llm.Message{}, errors.New("not implemented")
}
func (m *deadlineRecordingLLM) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string {
	return base
}
func (m *deadlineRecordingLLM) ModelName() string { return "deadline-recording" }
func (m *deadlineRecordingLLM) snapshotRemainings() []time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]time.Duration(nil), m.remainings...)
}

// TestRunSubAgent_ResumeCompactionCountsAgainstWorkerTimeout — 续跑前同步压缩必须计入 worker 总超时预算：
// 压缩请求的 ctx 截止时间应受 worker timeout 约束（而不是只受 compactionTimeout 约束），
// 超时后 worker 直接 timeout 且不落 compaction 行。
func TestRunSubAgent_ResumeCompactionCountsAgainstWorkerTimeout(t *testing.T) {
	convRepo, msgRepo, db, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}

	// 首跑：留下需要续跑压缩的历史
	orch1 := newSubAgentOrchestrator(&syncMockLLM{responses: []llm.Message{
		{Content: `<worker_result><summary>首跑结论</summary></worker_result>`},
	}}, convRepo, msgRepo)
	// 首跑解析并写入预算快照（300ms → 快照按秒向上取整为 1s），续跑沿用快照预算而非 orch2 的新配置。
	orch1.subAgentTimeout = 300 * time.Millisecond
	res1 := orch1.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Tools: []string{"browser"}, Description: "调研", Objective: "首跑任务", ParentConvID: "main-1", ClientTools: testClientToolOpts(),
	})
	if !res1.Success {
		t.Fatalf("首跑应成功: %+v", res1)
	}

	llm2 := &deadlineRecordingLLM{}
	orch2 := newSubAgentOrchestrator(llm2, convRepo, msgRepo)
	orch2.compRepo = service.NewConversationCompactionRepo(db, service.NewConversationRuntime())
	orch2.compactionThreshold = 100000
	orch2.subAgentCompactionThreshold = 100 // system prompt + tools 估算已远超 100
	orch2.compactionKeepTokens = 5
	orch2.compactionTimeout = 5 * time.Second // 若压缩不并入 worker 预算，会拿到约 5s
	orch2.subAgentTimeout = 5 * time.Second   // 续跑应沿用快照预算（~1s），忽略本次 orch 默认
	start := time.Now()
	res2 := orch2.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		Tools: []string{"browser"}, Description: "续跑", Objective: "继续调研", ParentConvID: "main-1", ClientTools: testClientToolOpts(), TaskID: res1.ConvID,
	})
	elapsed := time.Since(start)
	if res2.Success || res2.State != "timeout" {
		t.Fatalf("worker 应因总超时 budget 耗尽而 timeout, got %+v", res2)
	}
	remainings := llm2.snapshotRemainings()
	if len(remainings) == 0 {
		t.Fatal("续跑前压缩应发起 LLM 请求并带截止时间")
	}
	if r := remainings[0]; r <= 0 || r > 1200*time.Millisecond {
		t.Fatalf("续跑前压缩入口剩余预算应受快照预算(~1s)约束，实际 %v", r)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("worker 总耗时应被 worker timeout 限制（~300ms），实际 %v", elapsed)
	}
	if comp, err := service.NewConversationCompactionRepo(db, service.NewConversationRuntime()).LatestByConversation(ctx, res1.ConvID); err != nil || comp != nil {
		t.Fatalf("被 worker 预算取消的压缩不应落行: comp=%+v err=%v", comp, err)
	}
}
