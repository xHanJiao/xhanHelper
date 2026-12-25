package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

func toolDefsJSON(t *testing.T, req *llm.ChatRequest) string {
	t.Helper()
	b, err := json.Marshal(req.Tools)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestClientToolsCanonicalBytesStableAcrossClientState(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&ephemeralMockTool{name: "bookkeeping", fns: []string{"read"}})
	o := &Orchestrator{registry: reg}
	msgs := []llm.Message{{Role: "user", Content: "hi"}}

	offline := o.mkLlmChatReq(&RunRequest{UserID: "u1", Mode: model.ConvModeWork}, "sys", &reactState{msgs: msgs})
	online := o.mkLlmChatReq(&RunRequest{UserID: "u1", Mode: model.ConvModeWork,
		ModeNotice: "<shell_authorized_commands>\n- tool (`/opt/tool`)\n</shell_authorized_commands>",
		ClientTools: []ClientTool{
			{ServerName: "fs", Name: "read", Description: "v1", Parameters: map[string]interface{}{"type": "object", "properties": map[string]interface{}{"filePath": map[string]interface{}{"type": "string", "description": "dynamic dirs"}}}},
			{ServerName: "browser", Name: "agent_browser_list_tabs"},
			{ServerName: "shell", Name: "run"},
		}}, "sys", &reactState{msgs: msgs})
	reordered := o.mkLlmChatReq(&RunRequest{UserID: "u1", Mode: model.ConvModeWork,
		ModeNotice: "another notice",
		ClientTools: []ClientTool{
			{ServerName: "shell", Name: "run", Description: "changed"},
			{ServerName: "fs", Name: "glob"}, {ServerName: "fs", Name: "write"},
		}}, "sys", &reactState{msgs: msgs})
	plan := o.mkLlmChatReq(&RunRequest{UserID: "u1", Mode: model.ConvModePlan, ClientTools: nil}, "sys", &reactState{msgs: msgs})
	noClientToolsList := o.mkLlmChatReq(&RunRequest{UserID: "u1", Mode: model.ConvModeWork, ClientTools: []ClientTool{}}, "sys", &reactState{msgs: msgs})

	base := toolDefsJSON(t, offline)
	for name, req := range map[string]*llm.ChatRequest{"online": online, "reordered": reordered, "plan": plan, "empty": noClientToolsList} {
		if got := toolDefsJSON(t, req); got != base {
			t.Fatalf("%s tools bytes drifted:\n%s\nvs\n%s", name, got, base)
		}
	}
	// canonical 5 个函数 + 固定定义
	var fsDef, shellDef, browserDef *llm.ToolDefinition
	for i := range offline.Tools {
		d := &offline.Tools[i]
		switch d.Name {
		case "fs":
			fsDef = d
		case "shell":
			shellDef = d
		case "browser":
			browserDef = d
		}
	}
	if fsDef == nil || shellDef == nil || browserDef == nil {
		t.Fatalf("canonical client tools missing: %v", toolNames(offline.Tools))
	}
	var fsFns []string
	for _, f := range fsDef.Functions {
		fsFns = append(fsFns, f.Name)
	}
	if !slices.Equal(fsFns, []string{"glob", "grep", "read"}) {
		t.Fatalf("fs funcs = %v", fsFns)
	}
	if len(shellDef.Functions) != 1 || shellDef.Functions[0].Name != "run" {
		t.Fatalf("shell funcs wrong: %+v", shellDef.Functions)
	}
	// 漂移防护：canonical shell.run 描述必须与客户端高危表代表例子同步（每次执行都会确认）
	shellDesc := shellDef.Functions[0].Description
	for _, needle := range []string{"python3", "node", "npx", "uv", "curl", "sh", "osascript",
		"每次执行都会由用户确认", "<shell_authorized_commands>"} {
		if !strings.Contains(shellDesc, needle) {
			t.Fatalf("canonical shell.run description missing %q: %s", needle, shellDesc)
		}
	}
	if len(browserDef.Functions) != 1 || browserDef.Functions[0].Name != "agent_browser_list_tabs" {
		t.Fatalf("browser funcs wrong: %+v", browserDef.Functions)
	}
	// 客户端写工具/其它浏览器函数永不下发
	for _, d := range offline.Tools {
		for _, f := range d.Functions {
			if f.Name == "write" || f.Name == "edit" || f.Name == "agent_browser_click" {
				t.Fatalf("non-whitelisted client func leaked: %s.%s", d.Name, f.Name)
			}
		}
	}
}

func TestClientToolsOfflineCallReturnsExplicitError(t *testing.T) {
	reg := tool.NewRegistry()
	o := &Orchestrator{registry: reg, enforceMainLoopTools: true, clientBridge: NewClientToolBridge(), clientToolTimeout: 20 * time.Millisecond}
	events := make(chan *llm.StreamEvent, 16)
	clientIdx := clientToolIndex(mainLoopClientTools(nil, nil), reg)
	if !clientIdx["fs"] || !clientIdx["shell"] || !clientIdx["browser"] {
		t.Fatalf("canonical client index should route fs/shell/browser: %+v", clientIdx)
	}
	// 离线（未上报任何 client tool）：不 panic（bridge nil），给出明确未连接错误
	results := o.executeConcurrently(context.Background(), events, "u1", "c1", "t1", reg,
		[]tool.ToolCall{{Tool: "fs", Function: "read"}}, clientIdx, &reactState{}, model.ConvModeWork, nil)
	if results[0].result == nil || results[0].result.Success || !strings.Contains(results[0].result.Error, "未连接") {
		t.Fatalf("offline client call should return explicit error: %+v", results[0].result)
	}
	// 在线但缺少该函数（只上报 fs.read，调用 fs.glob）→ 明确不支持
	results = o.executeConcurrently(context.Background(), events, "u1", "c1", "t1", reg,
		[]tool.ToolCall{{Tool: "fs", Function: "glob"}}, clientIdx, &reactState{}, model.ConvModeWork,
		[]tool.ClientToolInfo{{ServerName: "fs", Name: "read"}})
	if results[0].result == nil || results[0].result.Success || !strings.Contains(results[0].result.Error, "不支持") {
		t.Fatalf("missing client func should return explicit error: %+v", results[0].result)
	}
	// plan 模式：fs 只读放行（过了计划模式与在线检查，进入桥接执行）；shell/browser 仍被计划模式拦
	results = o.executeConcurrently(context.Background(), events, "u1", "c1", "t1", reg,
		[]tool.ToolCall{{Tool: "fs", Function: "read"}, {Tool: "shell", Function: "run"}},
		clientIdx, &reactState{}, model.ConvModePlan,
		[]tool.ClientToolInfo{{ServerName: "fs", Name: "read"}, {ServerName: "shell", Name: "run"}})
	if strings.Contains(results[0].result.Error, "计划模式") || strings.Contains(results[0].result.Error, "未连接") {
		t.Fatalf("plan fs.read should reach client dispatch path: %+v", results[0].result)
	}
	if results[1].result.Success || !strings.Contains(results[1].result.Error, "计划模式") {
		t.Fatalf("plan shell.run should be blocked: %+v", results[1].result)
	}
}

func TestMiniReAct_FinalRoundKeepsToolsAndRepromptsOnToolCalls(t *testing.T) {
	reg := registryWithUnifiedSearch()
	tools := reg.GetLLMToolsFiltered([]string{"unified_search"})
	llmClient := &syncMockLLM{responses: []llm.Message{
		{ToolCalls: []llm.ToolCall{{ID: "call-1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"x"}`}}}},
		{ToolCalls: []llm.ToolCall{{ID: "call-final", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"y"}`}}}},
		{Content: "最终总结"},
	}}
	m := NewMiniReAct(&MiniReActConfig{
		Client: llmClient, Tools: tools, ToolRegistry: reg, SystemPrompt: "sys",
		UserID: "u1", MaxIterations: 2, Caller: "test",
	})
	res, err := m.Run(context.Background(), "任务")
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.FinalContent != "最终总结" || res.ToolCalls != 1 {
		t.Fatalf("final content/tool calls wrong: %+v", res)
	}
	if len(llmClient.reqs) != 3 {
		t.Fatalf("expected 3 requests (main + final + reprompt), got %d", len(llmClient.reqs))
	}
	normalJSON := toolDefsJSON(t, llmClient.reqs[0])
	if toolDefsJSON(t, llmClient.reqs[1]) != normalJSON || toolDefsJSON(t, llmClient.reqs[2]) != normalJSON {
		t.Fatal("final/retry round must keep tools bytes identical to normal round")
	}
	// 强制轮与重试都不执行工具：上下文中不应出现 call-final 对应的 tool 结果消息
	for _, msg := range llmClient.reqs[2].Messages {
		if msg.Role == "tool" && msg.ToolCallID == "call-final" {
			t.Fatalf("final round tool call must not be executed/injected: %+v", msg)
		}
	}
	last := llmClient.reqs[2].Messages[len(llmClient.reqs[2].Messages)-1]
	if last.Role != "user" || !strings.Contains(last.Content, "强制收敛轮禁止") {
		t.Fatalf("retry should append convergence reminder: %+v", last)
	}
}

func TestEventRuleAndTaskPredeclareText(t *testing.T) {
	b := promptbuilder.NewPromptBuilder("base", tool.NewRegistry(), nil, false)
	res, err := b.Build(context.Background(), promptbuilder.BuildOptions{Mode: model.ConvModeWork})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Prompt, "event.get") || !strings.Contains(res.Prompt, "event.enable") {
		t.Errorf("event overview rule should tell model to use event.get/enable directly: %s", res.Prompt)
	}
	if strings.Contains(res.Prompt, "先派 task（tools=[\"retrieval\"]）取事件全文") {
		t.Error("event overview rule should no longer route event lookup through worker")
	}
	if !strings.Contains(res.Prompt, "预声明") && !strings.Contains(res.Prompt, "一次写进 tools") {
		t.Error("prompt should include task predeclare tool groups guidance")
	}
	taskTool := tool.NewTaskTool(nil, 15, 300, 40, 1800)
	if desc := taskTool.Description(); !strings.Contains(desc, "预声明工具组") || !strings.Contains(desc, "一次声明") {
		t.Error("task description missing predeclare rule")
	}
	fns := taskTool.Functions()
	if len(fns) != 1 || !strings.Contains(fns[0].Parameters["properties"].(map[string]interface{})["tools"].(map[string]interface{})["description"].(string), "一次声明") {
		t.Error("task.tools description missing predeclare rule")
	}
	if !strings.Contains(workerBasePrompt, "预声明") {
		t.Error("worker base prompt missing predeclare guidance")
	}
}

func TestEventToolInMainLoopAndPlanReadOnly(t *testing.T) {
	if !mainLoopAllowsServerTool("event", "get") {
		t.Fatal("main loop server tools must include event")
	}
	et := &tool.EventTool{}
	ro := et.ReadOnlyFuncs()
	for _, fn := range []string{"get", "list", "search"} {
		if !ro[fn] {
			t.Errorf("event.%s should be read-only allowed", fn)
		}
	}
	for _, fn := range []string{"enable", "disable", "update", "delete", "merge"} {
		if ro[fn] {
			t.Errorf("event.%s must be write (blocked in plan)", fn)
		}
	}
}
