package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

func mkRegistryWithTool(t *testing.T, name string) *tool.Registry {
	t.Helper()
	r := tool.NewRegistry()
	r.Register(&fakeTool{name: name})
	return r
}

func TestBuildClientToolDefs_GroupByServer(t *testing.T) {
	reg := tool.NewRegistry()
	defs := buildClientToolDefs([]ClientTool{
		{ServerName: "browser", Name: "browser_navigate", Description: "nav"},
		{ServerName: "browser", Name: "browser_click", Description: "click"},
		{ServerName: "fs", Name: "read_file", Description: "read"},
	}, reg)

	if len(defs) != 2 {
		t.Fatalf("expected 2 groups, got %d", len(defs))
	}
	if defs[0].Name != "browser" || len(defs[0].Functions) != 2 {
		t.Errorf("browser group wrong: %+v", defs[0])
	}
	if defs[1].Name != "fs" || len(defs[1].Functions) != 1 {
		t.Errorf("fs group wrong: %+v", defs[1])
	}
}

func TestBuildClientToolDefs_SkipInvalid(t *testing.T) {
	reg := mkRegistryWithTool(t, "note")
	defs := buildClientToolDefs([]ClientTool{
		{ServerName: "", Name: "x"},                       // 空 server_name
		{ServerName: "browser", Name: ""},                 // 空 name
		{ServerName: "bad__srv", Name: "x"},               // server_name 含 __
		{ServerName: "browser", Name: "bad__tool"},        // name 含 __
		{ServerName: "note", Name: "hijack"},              // 与 registry 工具冲突
		{ServerName: "browser", Name: "browser_navigate"}, // 唯一合法
	}, reg)

	if len(defs) != 1 || defs[0].Name != "browser" || len(defs[0].Functions) != 1 {
		t.Fatalf("expected only 1 valid tool, got %+v", defs)
	}
}

func TestBuildClientToolDefs_Empty(t *testing.T) {
	if defs := buildClientToolDefs(nil, tool.NewRegistry()); defs != nil {
		t.Errorf("expected nil for empty input, got %+v", defs)
	}
}

func TestBuildClientToolDefs_Truncate(t *testing.T) {
	reg := tool.NewRegistry()
	tools := make([]ClientTool, maxClientTools+10)
	for i := range tools {
		tools[i] = ClientTool{ServerName: "srv", Name: nameN(i)}
	}
	defs := buildClientToolDefs(tools, reg)
	if len(defs) != 1 {
		t.Fatalf("expected 1 group, got %d", len(defs))
	}
	if len(defs[0].Functions) != maxClientTools {
		t.Errorf("expected %d functions after truncate, got %d", maxClientTools, len(defs[0].Functions))
	}
}

func TestClientToolIndex(t *testing.T) {
	reg := tool.NewRegistry()
	idx := clientToolIndex([]ClientTool{
		{ServerName: "browser", Name: "browser_navigate"},
	}, reg)
	if !idx["browser"] {
		t.Error("expected browser in index")
	}
	if idx["note"] {
		t.Error("unexpected note in index")
	}
	if got := clientToolIndex(nil, reg); got != nil {
		t.Errorf("expected nil index for no client tools, got %v", got)
	}
}

func TestFilterSubAgentOnlyClientTools(t *testing.T) {
	groups := []string{"browser", "fs"}
	cs := []ClientTool{
		{ServerName: "browser", Name: "navigate"},
		{ServerName: "fs", Name: "read"},
		{ServerName: "calendar", Name: "list"},
	}
	got := filterSubAgentOnlyClientTools(cs, groups)
	if len(got) != 1 || got[0].ServerName != "calendar" {
		t.Errorf("expected only calendar kept, got %+v", got)
	}
	if out := filterSubAgentOnlyClientTools(cs, nil); len(out) != len(cs) {
		t.Errorf("nil groups should passthrough, got %d", len(out))
	}
	infos := []tool.ClientToolInfo{
		{ServerName: "browser", Name: "navigate"},
		{ServerName: "fs", Name: "read"},
		{ServerName: "calendar", Name: "list"},
	}
	gi := filterSubAgentOnlyClientToolInfos(infos, groups)
	if len(gi) != 1 || gi[0].ServerName != "calendar" {
		t.Errorf("infos filter wrong: %+v", gi)
	}
}

func TestBuildClientToolDefs_DedupDuplicateName(t *testing.T) {
	reg := tool.NewRegistry()
	defs := buildClientToolDefs([]ClientTool{
		{ServerName: "browser", Name: "navigate", Description: "first"},
		{ServerName: "browser", Name: "navigate", Description: "dup"},
		{ServerName: "browser", Name: "click"},
	}, reg)
	if len(defs) != 1 || len(defs[0].Functions) != 2 {
		t.Fatalf("expected 1 group with 2 functions after dedup, got %+v", defs)
	}
	// 组内按名排序（click < navigate），断言按名字查找而非下标
	var navDesc, clickDesc string
	for _, fn := range defs[0].Functions {
		switch fn.Name {
		case "navigate":
			navDesc = fn.Description
		case "click":
			clickDesc = fn.Description
		}
	}
	if navDesc != "first" {
		t.Errorf("dedup should keep first occurrence, got %q", navDesc)
	}
	if clickDesc != "" {
		t.Errorf("click description should be empty, got %q", clickDesc)
	}
}

func TestBuildClientToolDefs_Sorted(t *testing.T) {
	// 输入乱序 → 输出按 server_name 排序、组内函数按名排序、两次调用字节一致
	reg := tool.NewRegistry()
	input := []ClientTool{
		{ServerName: "zeta", Name: "fn_b"},
		{ServerName: "alpha", Name: "fn_b"},
		{ServerName: "zeta", Name: "fn_a"},
		{ServerName: "alpha", Name: "fn_a"},
		{ServerName: "mid", Name: "fn_a"},
	}
	a := buildClientToolDefs(input, reg)
	b := buildClientToolDefs(input, reg)

	if len(a) != 3 {
		t.Fatalf("expected 3 groups, got %d", len(a))
	}
	got := []string{a[0].Name, a[1].Name, a[2].Name}
	want := []string{"alpha", "mid", "zeta"}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("groups 应按 server_name 排序, got %v, want %v", got, want)
		}
	}
	// 组内函数按名排序
	if a[0].Functions[0].Name != "fn_a" || a[0].Functions[1].Name != "fn_b" {
		t.Errorf("alpha 组内函数应按名排序, got %+v", a[0].Functions)
	}

	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	if string(ja) != string(jb) {
		t.Error("buildClientToolDefs 两次调用应字节一致")
	}
}

func TestNormalizeClientToolData(t *testing.T) {
	// 合法 JSON 原样透传
	valid := json.RawMessage(`{"ok":1}`)
	if got := normalizeClientToolData(valid); string(got) != `{"ok":1}` {
		t.Errorf("valid JSON should pass through, got %s", got)
	}

	// 纯文本包装为 JSON 字符串
	if got := normalizeClientToolData(json.RawMessage("plain text")); string(got) != `"plain text"` {
		t.Errorf("plain text should be wrapped, got %s", got)
	}

	// 超长内容不再丢失式截断（过大结果交由默认投影存 raw_contents 并返回指针）
	huge := json.RawMessage(`{"data":"` + strings.Repeat("a", clientToolInjectBudgetBytes+5000) + `"}`)
	got := normalizeClientToolData(huge)
	if string(got) != string(huge) {
		t.Errorf("oversize result should pass through unchanged: %d vs %d bytes", len(got), len(huge))
	}

	// 非法 UTF-8：json.Valid 不校验编码，坏字节必须在这里被替换（否则 MySQL 1366）
	bad := json.RawMessage(string([]byte(`{"a":"`)) + "\xe9" + `"}`)
	gotBad := normalizeClientToolData(bad)
	if !utf8.Valid(gotBad) {
		t.Errorf("invalid UTF-8 should be replaced, got %q", gotBad)
	}
	if !json.Valid(gotBad) {
		t.Errorf("sanitized result must stay valid JSON, got %q", gotBad)
	}

	// 超长 + 非法 UTF-8：只做 UTF-8 归一（不截断），输出必须是合法 UTF-8/JSON
	hugeBad := json.RawMessage(`{"data":"` + strings.Repeat("\xe9", clientToolInjectBudgetBytes+5000) + `"}`)
	gotHugeBad := normalizeClientToolData(hugeBad)
	if !utf8.Valid(gotHugeBad) || !json.Valid(gotHugeBad) {
		t.Errorf("sanitized invalid-UTF8 result must be valid UTF-8 JSON, valid=%v json=%v", utf8.Valid(gotHugeBad), json.Valid(gotHugeBad))
	}
}

// 执行超时 ≠ 客户端断连（事件已送达、客户端可能只是慢/排队）：不置位 unavailable
func TestExecuteClientTool_TimeoutNotUnavailable(t *testing.T) {
	o := &Orchestrator{clientBridge: NewClientToolBridge(), clientToolTimeout: 50 * time.Millisecond, registry: tool.NewRegistry()}
	events := make(chan *llm.StreamEvent, 16)

	r, unavailable := o.executeClientTool(context.Background(), events, "u1", "c1", "t1", tool.ToolCall{Tool: "browser", Function: "navigate"}, "", "main")
	if r.Success {
		t.Error("expected failure on timeout")
	}
	if unavailable {
		t.Error("执行超时不应标记 unavailable（可重试）")
	}
	if !strings.Contains(r.Error, "超时") || !strings.Contains(r.Error, "重试") {
		t.Errorf("unexpected error: %s", r.Error)
	}
}

// client_tool_call 契约：不再下发 tainted；turn_id / call_id / tool_name 保持。
func TestExecuteClientTool_PayloadContract(t *testing.T) {
	o := &Orchestrator{clientBridge: NewClientToolBridge(), clientToolTimeout: 2 * time.Second, registry: tool.NewRegistry()}
	events := make(chan *llm.StreamEvent, 16)
	got := make(chan map[string]json.RawMessage, 1)

	go func() {
		for evt := range events {
			if evt.Type != "client_tool_call" {
				continue
			}
			var payload map[string]json.RawMessage
			if err := json.Unmarshal([]byte(evt.Content), &payload); err != nil {
				t.Errorf("bad client_tool_call payload: %v", err)
				got <- nil
				return
			}
			got <- payload
			var p struct {
				CallID string `json:"call_id"`
			}
			if err := json.Unmarshal([]byte(evt.Content), &p); err != nil {
				t.Errorf("bad call_id: %v", err)
				return
			}
			_ = o.clientBridge.OnResult(p.CallID, "u1", ClientToolResult{Result: json.RawMessage(`{}`)})
			return
		}
	}()

	r, unavailable := o.executeClientTool(context.Background(), events, "u1", "c1", "turn-9",
		tool.ToolCall{Tool: "browser", Function: "agent_browser_open"}, "", "main")
	if !r.Success || unavailable {
		t.Fatalf("expected success, got %+v unavailable=%v", r, unavailable)
	}
	payload := <-got
	if payload == nil {
		t.Fatal("no client_tool_call payload captured")
	}
	if _, exists := payload["tainted"]; exists {
		t.Fatal("client_tool_call payload 不应再含 tainted 字段")
	}
	for _, key := range []string{"call_id", "tool_name", "turn_id"} {
		if _, exists := payload[key]; !exists {
			t.Errorf("payload 缺少 %s 字段", key)
		}
	}
	var turn string
	if err := json.Unmarshal(payload["turn_id"], &turn); err != nil || turn != "turn-9" {
		t.Errorf("turn_id 应透传 turn-9, got %q err=%v", turn, err)
	}
}

func TestExecuteClientTool_ResultDelivered(t *testing.T) {
	o := &Orchestrator{clientBridge: NewClientToolBridge(), clientToolTimeout: 2 * time.Second, registry: tool.NewRegistry()}
	events := make(chan *llm.StreamEvent, 16)

	go func() {
		for evt := range events {
			if evt.Type != "client_tool_call" {
				continue
			}
			var p struct {
				CallID string `json:"call_id"`
			}
			if err := json.Unmarshal([]byte(evt.Content), &p); err != nil {
				t.Errorf("bad client_tool_call payload: %v", err)
				return
			}
			if err := o.clientBridge.OnResult(p.CallID, "u1", ClientToolResult{Result: json.RawMessage("plain text")}); err != nil {
				t.Errorf("OnResult error: %v", err)
			}
			return
		}
	}()

	r, unavailable := o.executeClientTool(context.Background(), events, "u1", "c1", "t1", tool.ToolCall{Tool: "browser", Function: "navigate"}, "", "main")
	if !r.Success || unavailable {
		t.Fatalf("expected success, got %+v unavailable=%v", r, unavailable)
	}
	if string(r.Data) != `"plain text"` {
		t.Errorf("plain text result should be wrapped, got %s", r.Data)
	}
}

// executeClientTool 必须透传 owner（标签归属）：子任务清理传 "subagent:<convID>"，
// 若被写成 "main" 客户端归属保护会拒绝关闭。
func TestExecuteClientTool_ForwardsOwner(t *testing.T) {
	o := &Orchestrator{clientBridge: NewClientToolBridge(), clientToolTimeout: 2 * time.Second, registry: tool.NewRegistry()}
	events := make(chan *llm.StreamEvent, 16)

	go func() {
		for evt := range events {
			if evt.Type != "client_tool_call" {
				continue
			}
			var p struct {
				CallID string `json:"call_id"`
				Owner  string `json:"owner"`
			}
			if err := json.Unmarshal([]byte(evt.Content), &p); err != nil {
				t.Errorf("bad payload: %v", err)
				return
			}
			if p.Owner != "subagent:sub-9" {
				t.Errorf("owner 应透传 subagent:sub-9, got %q", p.Owner)
			}
			_ = o.clientBridge.OnResult(p.CallID, "u1", ClientToolResult{Result: json.RawMessage(`{"closed":true}`)})
			return
		}
	}()

	r, unavailable := o.executeClientTool(context.Background(), events, "u1", "c1", "",
		tool.ToolCall{Tool: "browser", Function: "agent_browser_close"}, "", "subagent:sub-9")
	if !r.Success || unavailable {
		t.Fatalf("expected success, got %+v unavailable=%v", r, unavailable)
	}
}

// 主循环 owner 必须按会话隔离（main:<convID>）：客户端 userTabGrants 按 owner 缓存且 App 运行期
// 不清理，恒定的 "main" 会让用户标签写入授权从"每任务一次确认"退化成"每 App 运行期一次确认"。
func TestExecuteConcurrently_MainOwnerIsPerConversation(t *testing.T) {
	o := &Orchestrator{clientBridge: NewClientToolBridge(), clientToolTimeout: 2 * time.Second, registry: tool.NewRegistry()}
	events := make(chan *llm.StreamEvent, 16)

	go func() {
		for evt := range events {
			if evt.Type != "client_tool_call" {
				continue
			}
			var p struct {
				CallID string `json:"call_id"`
				Owner  string `json:"owner"`
			}
			if err := json.Unmarshal([]byte(evt.Content), &p); err != nil {
				t.Errorf("bad payload: %v", err)
				return
			}
			if p.Owner != "main:c1" {
				t.Errorf("主循环 owner 应为 main:c1, got %q", p.Owner)
			}
			_ = o.clientBridge.OnResult(p.CallID, "u1", ClientToolResult{Result: json.RawMessage(`{}`)})
			return
		}
	}()

	o.executeConcurrently(context.Background(), events, "u1", "c1", "t1",
		tool.NewRegistry(), []tool.ToolCall{{Tool: "browser", Function: "agent_browser_list_tabs"}},
		map[string]bool{"browser": true}, &reactState{}, "", nil)
}

// 执行超时不置位 unavailable（可重试）：两个调用都真实执行并各自超时
func TestExecuteConcurrently_TimeoutDoesNotSetUnavailable(t *testing.T) {
	o := &Orchestrator{clientBridge: NewClientToolBridge(), clientToolTimeout: 30 * time.Millisecond, registry: tool.NewRegistry()}
	events := make(chan *llm.StreamEvent, 32)
	state := &reactState{}
	calls := []tool.ToolCall{
		{Tool: "browser", Function: "navigate"},
		{Tool: "browser", Function: "click"},
	}

	results := o.executeConcurrently(context.Background(), events, "u1", "c1", "t1",
		tool.NewRegistry(), calls, map[string]bool{"browser": true}, state, "", nil)

	if state.clientToolsUnavailable {
		t.Error("执行超时不应置位 clientToolsUnavailable（可重试）")
	}
	if results[0].result.Success || results[1].result.Success {
		t.Error("both client calls should fail")
	}
	if strings.Contains(results[1].result.Error, "已跳过") {
		t.Errorf("超时不快速失败，second call 应真实执行: %s", results[1].result.Error)
	}
}

func nameN(i int) string {
	return "tool_" + string(rune('a'+i%26)) + string(rune('a'+(i/26)%26))
}

// —— plan 模式客户端工具分派拦截 ——

func TestExecuteConcurrently_PlanModeBlocksClientWrite(t *testing.T) {
	// plan 模式：客户端写工具（IsReadOnly=false）在分派前被拦，不会发到客户端
	o := &Orchestrator{clientBridge: NewClientToolBridge(), clientToolTimeout: 2 * time.Second, registry: tool.NewRegistry()}
	events := make(chan *llm.StreamEvent, 16)
	state := &reactState{}
	calls := []tool.ToolCall{
		{Tool: "browser", Function: "agent_browser_click"}, // 写
		{Tool: "chart", Function: "render"},                // 写
	}

	results := o.executeConcurrently(context.Background(), events, "u1", "c1", "t1",
		tool.NewRegistry(), calls, map[string]bool{"browser": true, "chart": true}, state,
		model.ConvModePlan, nil)

	if len(results) != len(calls) {
		t.Fatalf("expected one result per call, got %d want %d", len(results), len(calls))
	}
	for i, res := range results {
		if res.result.Success {
			t.Errorf("plan 模式客户端写工具 #%d 应被拦截", i)
		}
		if !strings.Contains(res.result.Error, "计划模式") {
			t.Errorf("拦截错误应说明计划模式, #%d: %s", i, res.result.Error)
		}
	}
	if state.clientToolsUnavailable {
		t.Error("拦截不应标记客户端不可用")
	}
}

func TestExecuteConcurrently_PlanModeBlocksClientReadOnly(t *testing.T) {
	// 2026-10-31 起 plan 模式只放行 fs 的 glob/grep/read；浏览器的只读标记不算数（历史特例），继续拦截。
	o := &Orchestrator{clientBridge: NewClientToolBridge(), clientToolTimeout: 50 * time.Millisecond, registry: tool.NewRegistry()}
	events := make(chan *llm.StreamEvent, 16)
	state := &reactState{}
	calls := []tool.ToolCall{
		{Tool: "browser", Function: "agent_browser_open"}, // 只读（旧特例，现同样拦截）
	}

	results := o.executeConcurrently(context.Background(), events, "u1", "c1", "t1",
		tool.NewRegistry(), calls, map[string]bool{"browser": true}, state,
		model.ConvModePlan, nil)

	if results[0].result.Success {
		t.Fatal("plan 模式只读客户端工具应被拦截")
	}
	if !strings.Contains(results[0].result.Error, "计划模式") {
		t.Errorf("拦截错误应说明计划模式, got: %s", results[0].result.Error)
	}
	if state.clientToolsUnavailable {
		t.Error("拦截不应标记客户端不可用")
	}
}

func TestExecuteConcurrently_PlanModeAllowsFSRead(t *testing.T) {
	o := &Orchestrator{clientBridge: NewClientToolBridge(), clientToolTimeout: 20 * time.Millisecond, registry: tool.NewRegistry()}
	events := make(chan *llm.StreamEvent, 16)
	state := &reactState{}
	calls := []tool.ToolCall{{Tool: "fs", Function: "read"}}
	clientTools := []ClientTool{{ServerName: "fs", Name: "read", IsReadOnly: true}}

	// 模拟真实链路：clientIdx 由 plan 模式可见集合构建
	clientIdx := clientToolIndex(mainLoopClientTools(clientTools, nil), tool.NewRegistry())
	if !clientIdx["fs"] {
		t.Fatal("plan 模式 clientIdx 应包含 fs")
	}

	results := o.executeConcurrently(context.Background(), events, "u1", "c1", "t1",
		tool.NewRegistry(), calls, clientIdx, state,
		model.ConvModePlan, toToolClientInfos(clientTools))

	if strings.Contains(results[0].result.Error, "计划模式") {
		t.Fatalf("plan 模式 fs.read 不应被计划模式拦截, got: %s", results[0].result.Error)
	}
	// 只有真的走到 executeClientTool 才会得到桥接超时；若 clientIdx 漏了 fs，
	// 会落到服务端注册表报「未找到工具」，这条断言能拦住那种假通过。
	if !strings.Contains(results[0].result.Error, "客户端工具执行超时") {
		t.Fatalf("fs.read 应被分派到客户端执行，got: %s", results[0].result.Error)
	}
}

func TestPlanModeClientToolWhitelist(t *testing.T) {
	cs := []ClientTool{
		{ServerName: "fs", Name: "glob", IsReadOnly: true},
		{ServerName: "fs", Name: "grep", IsReadOnly: true},
		{ServerName: "fs", Name: "read", IsReadOnly: true},
		{ServerName: "fs", Name: "write"},
		{ServerName: "fs", Name: "edit"},
		{ServerName: "shell", Name: "run", IsReadOnly: true},
		{ServerName: "browser", Name: "agent_browser_open", IsReadOnly: true},
	}

	allowed := 0
	for _, ct := range cs {
		if planAllowsClientTool(ct.ServerName, ct.Name) {
			allowed++
			if ct.ServerName != "fs" {
				t.Errorf("不应放行 %s.%s", ct.ServerName, ct.Name)
			}
		}
	}
	if allowed != 3 {
		t.Fatalf("plan 白名单应只有 fs 的 glob/grep/read 3 个，got %d", allowed)
	}
	for _, fn := range []string{"write", "edit"} {
		if planAllowsClientTool("fs", fn) {
			t.Errorf("plan 模式不应放行 fs.%s", fn)
		}
	}
	if planAllowsClientTool("shell", "run") || planAllowsClientTool("browser", "agent_browser_open") {
		t.Error("plan 模式不应放行 shell/browser")
	}
}

func TestMkLlmChatReq_PlanModeSharesWorkToolBytes(t *testing.T) {
	o := &Orchestrator{registry: tool.NewRegistry()}
	cs := []ClientTool{
		{ServerName: "fs", Name: "read", IsReadOnly: true},
		{ServerName: "fs", Name: "glob", IsReadOnly: true},
		{ServerName: "fs", Name: "grep", IsReadOnly: true},
		{ServerName: "fs", Name: "write"},
		{ServerName: "fs", Name: "edit"},
		{ServerName: "browser", Name: "agent_browser_open", IsReadOnly: true},
	}
	work := o.mkLlmChatReq(&RunRequest{UserID: "u1", Mode: model.ConvModeWork, ClientTools: cs}, "sys",
		&reactState{msgs: []llm.Message{{Role: "user", Content: "hi"}}})
	plan := o.mkLlmChatReq(&RunRequest{UserID: "u1", Mode: model.ConvModePlan, ClientTools: cs}, "sys",
		&reactState{msgs: []llm.Message{{Role: "user", Content: "hi"}}})

	wb, _ := json.Marshal(work.Tools)
	pb, _ := json.Marshal(plan.Tools)
	if string(wb) != string(pb) {
		t.Fatalf("plan/work 请求 tools 必须逐字节一致:\nwork=%s\nplan=%s", wb, pb)
	}
	var fsDef *llm.ToolDefinition
	for i := range plan.Tools {
		switch plan.Tools[i].Name {
		case "fs":
			fsDef = &plan.Tools[i]
		case "browser":
			if len(plan.Tools[i].Functions) != 1 || plan.Tools[i].Functions[0].Name != "agent_browser_list_tabs" {
				t.Errorf("主循环 browser 只应下发 list_tabs: %+v", plan.Tools[i])
			}
		case "shell":
			if len(plan.Tools[i].Functions) != 1 || plan.Tools[i].Functions[0].Name != "run" {
				t.Errorf("主循环 shell 只应下发 run: %+v", plan.Tools[i])
			}
		case "expose_tools":
			t.Errorf("主循环不应下发 %s", plan.Tools[i].Name)
		}
	}
	if fsDef == nil {
		t.Fatal("应下发 fs 只读定义")
	}
	var names []string
	for _, fn := range fsDef.Functions {
		names = append(names, fn.Name)
	}
	if strings.Join(names, ",") != "glob,grep,read" {
		t.Errorf("fs 应只含 glob/grep/read，got %v", names)
	}
}

func TestExecuteConcurrently_WorkModeRejectsClientWrite(t *testing.T) {
	o := &Orchestrator{enforceMainLoopTools: true}
	events := make(chan *llm.StreamEvent, 16)
	state := &reactState{}
	calls := []tool.ToolCall{{Tool: "browser", Function: "agent_browser_click"}}

	results := o.executeConcurrently(context.Background(), events, "u1", "c1", "t1",
		tool.NewRegistry(), calls, map[string]bool{"browser": true}, state,
		model.ConvModeWork, nil)

	if results[0].result.Success || !strings.Contains(results[0].result.Error, "主循环无权") {
		t.Errorf("work 模式浏览器写应被主循环 guard 拒绝, got: %+v", results[0].result)
	}
}

// fakeTool — 测试用最小工具实现
type fakeTool struct{ name string }

func (f *fakeTool) Name() string                   { return f.name }
func (f *fakeTool) Description() string            { return "fake" }
func (f *fakeTool) Functions() []tool.FuncSchema   { return nil }
func (f *fakeTool) ReadOnlyFuncs() map[string]bool { return nil }

func (f *fakeTool) Execute(ec *tool.ExecuteContext, funcName string, args json.RawMessage) *tool.Result {
	return &tool.Result{Success: true}
}
