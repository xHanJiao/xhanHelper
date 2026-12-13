package agent

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

func TestNormalizeWorkerGroups(t *testing.T) {
	got, err := normalizeWorkerGroups([]string{"logs", "content", "content"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"content", "logs"}) {
		t.Errorf("组顺序/去重错误: %v", got)
	}
	if _, err := normalizeWorkerGroups(nil); err == nil {
		t.Error("空 tools 应报错")
	}
	if _, err := normalizeWorkerGroups([]string{"web"}); err == nil || !strings.Contains(err.Error(), "未知工具组") {
		t.Errorf("未知组应报错: %v", err)
	}
}

func TestLegacyWorkerGroups(t *testing.T) {
	cases := map[string]string{
		"web_explore":  "browser",
		"file_explore": "files",
		"file_edit":    "files",
		"user_context": "retrieval",
	}
	for typ, want := range cases {
		got, err := legacyWorkerGroups(typ)
		if err != nil || len(got) != 1 || got[0] != want {
			t.Errorf("%s → %v, err=%v", typ, got, err)
		}
	}
	if _, err := legacyWorkerGroups("explore"); err == nil {
		t.Error("未知旧类型应报错")
	}
}

func TestWorkerGroupsUnion(t *testing.T) {
	got, err := workerGroupsUnion([]string{"retrieval"}, []string{"content"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"content", "retrieval"}) {
		t.Errorf("并集应只增不减且按规范顺序: %v", got)
	}
	// 只传已存组 = 原样
	got, err = workerGroupsUnion([]string{"browser"}, nil)
	if err != nil || !slices.Equal(got, []string{"browser"}) {
		t.Errorf("空请求应返回已存组: %v err=%v", got, err)
	}
}

func TestWorkerGroupsFromExtra(t *testing.T) {
	got, err := workerGroupsFromExtra(&model.ConversationExtra{WorkerTools: []string{"content"}})
	if err != nil || !slices.Equal(got, []string{"content"}) {
		t.Errorf("WorkerTools 优先: %v err=%v", got, err)
	}
	got, err = workerGroupsFromExtra(&model.ConversationExtra{SubAgentType: "web_explore"})
	if err != nil || !slices.Equal(got, []string{"browser"}) {
		t.Errorf("旧类型应推导组: %v err=%v", got, err)
	}
	if _, err := workerGroupsFromExtra(&model.ConversationExtra{SubAgentType: "worker"}); err == nil {
		t.Error("worker 但没有 WorkerTools 应报错")
	}
	if _, err := workerGroupsFromExtra(nil); err == nil {
		t.Error("nil extra 应报错")
	}
}

func TestBuildWorkerToolsetRetrieval(t *testing.T) {
	reg := registryWithUnifiedSearch()
	ts, err := buildWorkerToolset([]string{"retrieval"}, nil, reg)
	if err != nil {
		t.Fatal(err)
	}
	if ts.requiresClient {
		t.Error("retrieval 不应依赖客户端")
	}
	if !containsToolName(ts.defs, "unified_search") || !containsToolName(ts.defs, "expose_tools") {
		t.Errorf("retrieval 应有 unified_search + expose_tools: %+v", toolNames(ts.defs))
	}
	if _, ok := ts.allowed["profile"]; !ok {
		t.Error("允许表应含 profile（即使 registry 未注册，也由白名单声明）")
	}
}

func TestBuildWorkerToolsetBrowser(t *testing.T) {
	client := []ClientTool{
		{ServerName: "browser", Name: "navigate"},
		{ServerName: "browser", Name: "snapshot"},
	}
	ts, err := buildWorkerToolset([]string{"browser"}, client, tool.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	if !ts.requiresClient {
		t.Error("browser 应依赖客户端")
	}
	if !containsToolName(ts.defs, "browser") || !containsToolName(ts.defs, "ui") {
		t.Errorf("browser 组应注入 browser + ui: %+v", toolNames(ts.defs))
	}
	if _, ok := ts.allowed["ui"]; !ok {
		t.Error("允许表应含 ui")
	}
	if len(ts.clientTools) != 3 { // navigate/snapshot + ask_user
		t.Errorf("客户端工具应含 browser 两函数 + ask_user: %+v", ts.clientTools)
	}
}

func TestBuildWorkerToolsetRequiresClient(t *testing.T) {
	if _, err := buildWorkerToolset([]string{"files"}, nil, tool.NewRegistry()); err == nil || !strings.Contains(err.Error(), "需要 macOS 客户端") {
		t.Errorf("files 无客户端应报错: %v", err)
	}
	onlyBrowser := []ClientTool{{ServerName: "browser", Name: "navigate"}}
	if _, err := buildWorkerToolset([]string{"files"}, onlyBrowser, tool.NewRegistry()); err == nil || !strings.Contains(err.Error(), "files 组") {
		t.Errorf("files 缺 fs 应报错: %v", err)
	}
}

func TestWorkerEnabler(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&ephemeralMockTool{name: "user_action_log", fns: []string{"day_overview"}})
	e := newWorkerEnabler([]string{"retrieval"}, nil, reg)

	add, err := e.Enable([]string{"logs"})
	if err != nil {
		t.Fatal(err)
	}
	if !containsToolName(add.defs, "user_action_log") {
		t.Errorf("enable logs 应返回 user_action_log 定义: %+v", toolNames(add.defs))
	}
	if _, ok := add.allowed["user_action_log"]; !ok {
		t.Error("允许表应新增 user_action_log")
	}
	if !strings.Contains(add.message, "user_action_log") {
		t.Errorf("enable 返回应带 logs playbook: %s", add.message)
	}

	// 幂等：再次 enable 不返回定义
	add2, err := e.Enable([]string{"logs"})
	if err != nil {
		t.Fatal(err)
	}
	if len(add2.defs) != 0 || !strings.Contains(add2.message, "已经启用") {
		t.Errorf("重复 enable 应幂等: %+v", add2)
	}

	if _, err := e.Enable([]string{"bogus"}); err == nil {
		t.Error("未知组应报错")
	}
}

func TestMiniReActEnableWorkerTools(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&fakeUnifiedSearchTool{})
	reg.Register(&ephemeralMockTool{name: "user_action_log", fns: []string{"day_overview"}})

	llmClient := &syncMockLLM{responses: []llm.Message{
		{Content: "", ToolCalls: []llm.ToolCall{{
			ID:       "c1",
			Function: llm.ToolCallFunction{Name: "expose_tools__enable", Arguments: `{"groups":["logs"]}`},
		}}},
		{Content: "done"},
	}}
	tools := reg.GetLLMToolsFiltered([]string{"unified_search", "datetime", "calculator"})
	tools = append(tools, workerExposeDef())
	m := NewMiniReAct(&MiniReActConfig{
		Client:        llmClient,
		Tools:         tools,
		ToolRegistry:  reg,
		SystemPrompt:  "sys",
		UserID:        "u1",
		ConvID:        "sub-1",
		MaxIterations: 5,
		Caller:        "test",
		SubAgent: SubAgentExt{
			AllowedTools:      map[string][]string{"unified_search": nil, "datetime": nil, "calculator": nil, "expose_tools": nil},
			EnableWorkerTools: newWorkerEnabler([]string{"retrieval"}, nil, reg).Enable,
		},
	})
	result, err := m.Run(context.Background(), "任务")
	if err != nil {
		t.Fatal(err)
	}
	if result.FinalContent != "done" {
		t.Errorf("final=%q", result.FinalContent)
	}
	if len(result.ToolCallLog) != 1 || !result.ToolCallLog[0].Result.Success {
		t.Fatalf("enable 调用应成功: %+v", result.ToolCallLog)
	}
	if len(llmClient.reqs) < 2 {
		t.Fatal("应有第二轮请求")
	}
	if !containsToolName(llmClient.reqs[1].Tools, "user_action_log") {
		t.Errorf("第二轮请求应包含新启用的工具: %+v", toolNames(llmClient.reqs[1].Tools))
	}
	if !containsToolName(llmClient.reqs[1].Tools, "unified_search") {
		t.Error("旧工具不应消失")
	}
}

func TestBuildWorkerBrief(t *testing.T) {
	brief := buildWorkerBrief(&tool.SubAgentRunOptions{
		Objective:    "改 <台账>",
		Constraints:  []string{"只改第二节"},
		KnownContext: []string{"doc_id: 1"},
		MustReturn:   []string{"doc_id"},
	})
	for _, want := range []string{"<task_brief>", "<objective>改 &lt;台账&gt;</objective>", "<item>只改第二节</item>", "<item>doc_id: 1</item>"} {
		if !strings.Contains(brief, want) {
			t.Errorf("brief 缺 %q: %s", want, brief)
		}
	}
}

func TestBuildWorkerResult(t *testing.T) {
	raw := `<worker_result>
<summary>改好了</summary>
<artifacts>
document:1:《台账》:updated
</artifacts>
<changes>
doc:1 第二节：新增 1 行
doc:1 第三节：删除 1 行
</changes>
<open_questions>无</open_questions>
</worker_result>`
	out := buildWorkerResult(raw, "completed", "conv-1")
	for _, want := range []string{
		`<worker_result task_id="conv-1" state="completed">`,
		"<summary>改好了</summary>",
		"document:1:《台账》:updated",
		"doc:1 第二节：新增 1 行",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("envelope 缺 %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "<open_questions>无</open_questions>") {
		t.Error("「无」列表应省略，避免占用预算")
	}

	// 缺失 envelope：原文当 summary
	plain := buildWorkerResult("只有结论", "completed", "conv-2")
	if !strings.Contains(plain, "<summary>只有结论</summary>") {
		t.Errorf("缺 envelope 应把原文当 summary: %s", plain)
	}

	// XML 注入：内容里的闭合标签被转义
	injected := buildWorkerResult(`<worker_result><summary>a < b & c</summary></worker_result>`, "completed", "conv-3")
	if strings.Count(injected, "</worker_result>") != 1 || !strings.Contains(injected, "a &lt; b &amp; c") {
		t.Errorf("summary 应转义，不能提前闭合 envelope: %s", injected)
	}

	// 超长：总长 ≤4000，带子会话提示
	long := buildWorkerResult("<worker_result><summary>"+strings.Repeat("字", 6000)+"</summary></worker_result>", "completed", "conv-4")
	if utf8.RuneCountInString(long) > workerResultTotalCap {
		t.Errorf("结果超长: %d", utf8.RuneCountInString(long))
	}
	if !strings.Contains(long, "完整内容在子会话 conv-4") {
		t.Errorf("超长应带子会话提示: %s", long)
	}
}

func TestBuildWorkerResultListCaps(t *testing.T) {
	var b strings.Builder
	b.WriteString("<worker_result><summary>s</summary><changes>")
	for i := 0; i < 20; i++ {
		b.WriteString("\nchange line")
	}
	b.WriteString("</changes></worker_result>")
	out := buildWorkerResult(b.String(), "completed", "conv-1")
	if n := strings.Count(out, "change line"); n != 10 {
		t.Errorf("changes 应截到 10 条, got %d", n)
	}
}

func TestBuildWorkerResultPartial(t *testing.T) {
	out := buildWorkerResultPartial([]ToolCallLog{{Tool: "fs", Function: "read", Result: &tool.Result{Success: false, Error: "失败"}}}, "timeout", "conv-9")
	if !strings.Contains(out, `state="timeout"`) || !strings.Contains(out, "fs.read") || !strings.Contains(out, "conv-9") {
		t.Errorf("部分结果 envelope 错误: %s", out)
	}
}

func TestMainLoopToolSet(t *testing.T) {
	for _, heavy := range []string{"document", "html", "web", "unified_search", "message_search", "get_summary", "event", "image", "user_action_log", "expose_tools"} {
		if slices.Contains(mainLoopServerTools, heavy) {
			t.Errorf("主循环不应保留重工具 %s", heavy)
		}
	}
	for _, want := range []string{"task", "datetime", "calculator", "bookkeeping", "reminder", "record_memory", "plan", "image_gen", "agent"} {
		if !slices.Contains(mainLoopServerTools, want) {
			t.Errorf("主循环缺 %s", want)
		}
	}
	if got := mainLoopClientWhitelist["fs"]; !slices.Equal(got, []string{"glob", "grep", "read"}) {
		t.Errorf("主循环 fs 只应只读: %v", got)
	}
	if got := mainLoopClientWhitelist["shell"]; !slices.Equal(got, []string{"run"}) {
		t.Errorf("主循环 shell 只应 run: %v", got)
	}
	if got := mainLoopResultCap(tool.ToolCall{Tool: "fs", Function: "read"}); got != 8000 {
		t.Errorf("fs.read 上限 8000, got %d", got)
	}
	if got := mainLoopResultCap(tool.ToolCall{Tool: "fs", Function: "grep"}); got != 8000 {
		t.Errorf("fs.grep 上限 8000, got %d", got)
	}
	if got := mainLoopResultCap(tool.ToolCall{Tool: "shell", Function: "run"}); got != 8000 {
		t.Errorf("shell.run 上限 8000, got %d", got)
	}
	if got := mainLoopResultCap(tool.ToolCall{Tool: "agent", Function: "create_agent"}); got != 8000 {
		t.Errorf("agent 写上限 8000, got %d", got)
	}
	if got := mainLoopResultCap(tool.ToolCall{Tool: "datetime", Function: "now"}); got != 0 {
		t.Errorf("其他工具不额外限制, got %d", got)
	}
}

func toolNames(defs []llm.ToolDefinition) []string {
	out := make([]string, len(defs))
	for i, d := range defs {
		out[i] = d.Name
	}
	return out
}

func TestMkLlmChatReq_WorkMode_FixedToolSet(t *testing.T) {
	reg := tool.NewRegistry()
	for _, name := range []string{
		"document", "html", "web", "unified_search", "message_search", "get_summary", "event", "image", "user_action_log", "expose_tools",
		"task", "datetime", "calculator", "bookkeeping", "reminder", "record_memory", "plan", "image_gen", "agent",
	} {
		reg.Register(&ephemeralMockTool{name: name, fns: []string{"fn"}})
	}
	o := &Orchestrator{registry: reg}
	clientTools := []ClientTool{
		{ServerName: "fs", Name: "glob"},
		{ServerName: "fs", Name: "read"},
		{ServerName: "fs", Name: "write"},
		{ServerName: "shell", Name: "run"},
		{ServerName: "browser", Name: "navigate"},
	}
	req := &RunRequest{UserID: "u1", Mode: model.ConvModeWork, ClientTools: clientTools}
	out := o.mkLlmChatReq(req, "sys", &reactState{})
	names := toolNames(out.Tools)
	for _, heavy := range []string{"document", "html", "web", "unified_search", "message_search", "get_summary", "event", "image", "user_action_log", "expose_tools", "browser"} {
		if slices.Contains(names, heavy) {
			t.Errorf("work 请求体不应包含 %s: %v", heavy, names)
		}
	}
	for _, want := range []string{"task", "datetime", "agent", "fs", "shell"} {
		if !slices.Contains(names, want) {
			t.Errorf("work 请求体应包含 %s: %v", want, names)
		}
	}
	for _, d := range out.Tools {
		if d.Name != "fs" {
			continue
		}
		for _, f := range d.Functions {
			if f.Name == "write" || f.Name == "edit" {
				t.Errorf("fs 写函数不应进主循环: %s", f.Name)
			}
		}
	}
}

func TestWorkerEnablerFailureDoesNotMarkEnabled(t *testing.T) {
	e := newWorkerEnabler([]string{"retrieval"}, nil, tool.NewRegistry())
	if _, err := e.Enable([]string{"files"}); err == nil {
		t.Fatal("无客户端 enable files 应失败")
	}
	_, err := e.Enable([]string{"files"})
	if err == nil || strings.Contains(err.Error(), "已经启用") {
		t.Fatalf("失败后不应标记为已启用: %v", err)
	}
}

func TestExecuteConcurrently_MainLoopToolGuard(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&ephemeralMockTool{name: "document", fns: []string{"get_document"}})
	reg.Register(&ephemeralMockTool{name: "datetime", fns: []string{"now"}})
	o := &Orchestrator{registry: reg, enforceMainLoopTools: true, maxConcurrency: 2}
	results := o.executeConcurrently(context.Background(), make(chan *llm.StreamEvent, 8), "u1", "c1", "t1", reg,
		[]tool.ToolCall{
			{Tool: "document", Function: "get_document"},
			{Tool: "datetime", Function: "now"},
		}, nil, &reactState{}, model.ConvModeWork, nil)
	if len(results) != 2 {
		t.Fatalf("results=%d", len(results))
	}
	if results[0].result.Success || !strings.Contains(results[0].result.Error, "主循环无权") {
		t.Errorf("重工具应被主循环 guard 拒绝: %+v", results[0].result)
	}
	if !results[1].result.Success {
		t.Errorf("固定集工具应放行: %+v", results[1].result)
	}
}

func TestCollectToolResultsNative_CapsMainLoopResults(t *testing.T) {
	o := &Orchestrator{msgRepo: &covMsgRepo{}}
	big := strings.Repeat("a", 20000)
	res := &tool.Result{Success: true, Data: json.RawMessage(`{"text":"` + big + `"}`)}
	internal := []tool.ToolCall{{Tool: "fs", Function: "read", ID: "c1"}}
	native := []llm.ToolCall{{ID: "call-1", Function: llm.ToolCallFunction{Name: "fs__read"}}}
	msgs := o.collectToolResultsNative(context.Background(), internal, native,
		[]toolExecResult{{tc: internal[0], result: res}}, make(chan *llm.StreamEvent, 4), "c1", "u1", nil, false)
	if len(msgs) != 1 {
		t.Fatalf("msgs=%d", len(msgs))
	}
	content := msgs[0].Content
	if len(content) > 8200 {
		t.Errorf("fs.read 结果应截到 8k 级, got %d", len(content))
	}
	if !json.Valid([]byte(content)) {
		t.Error("截断后必须是合法 JSON")
	}
	if !strings.Contains(content, "已截断") {
		t.Errorf("应带截断标记: %s", content[:200])
	}

	// 小结果原样保留
	small := &tool.Result{Success: true, Data: json.RawMessage(`{"text":"ok"}`)}
	msgs = o.collectToolResultsNative(context.Background(), internal, native,
		[]toolExecResult{{tc: internal[0], result: small}}, make(chan *llm.StreamEvent, 4), "c1", "u1", nil, false)
	if !strings.Contains(msgs[0].Content, `"ok"`) || strings.Contains(msgs[0].Content, "已截断") {
		t.Errorf("小结果不应截断: %s", msgs[0].Content)
	}
}

func TestWorkerLogUsedUntrusted(t *testing.T) {
	cases := []struct {
		logs []ToolCallLog
		want bool
	}{
		{[]ToolCallLog{{Tool: "web", Function: "fetch"}}, true},
		{[]ToolCallLog{{Tool: "browser", Function: "agent_browser_read"}}, true},
		{[]ToolCallLog{{Tool: "browser", Function: "agent_browser_click"}}, false},
		{[]ToolCallLog{{Tool: "document", Function: "update_document"}}, false},
	}
	for _, c := range cases {
		if got := workerLogUsedUntrusted(c.logs); got != c.want {
			t.Errorf("%+v → %v, want %v", c.logs, got, c.want)
		}
	}
}

func TestTaskResultUntrusted(t *testing.T) {
	trueData, _ := json.Marshal(map[string]interface{}{"result": "x", "untrusted": true})
	falseData, _ := json.Marshal(map[string]interface{}{"result": "x", "untrusted": false})
	tc := tool.ToolCall{Tool: "task", Function: "run", Args: json.RawMessage(`{"tools":["content"]}`)}
	if !toolResultIsUntrusted(tc, &tool.Result{Success: true, Data: trueData}) {
		t.Error("worker 实际读过 web 的 task 结果应 taint")
	}
	if toolResultIsUntrusted(tc, &tool.Result{Success: true, Data: falseData}) {
		t.Error("只改文档的 content worker 不应仅因组名 taint")
	}
}

func TestExecuteConcurrently_WorkModeClientFuncGuard(t *testing.T) {
	o := &Orchestrator{enforceMainLoopTools: true} // 无 bridge：guard 必须先于 executeClientTool，否则 panic
	results := o.executeConcurrently(context.Background(), make(chan *llm.StreamEvent, 4), "u1", "c1", "t1",
		tool.NewRegistry(),
		[]tool.ToolCall{{Tool: "fs", Function: "write", Args: json.RawMessage(`{"path":"x"}`)}},
		map[string]bool{"fs": true}, &reactState{}, model.ConvModeWork, nil)
	if len(results) != 1 || results[0].result.Success || !strings.Contains(results[0].result.Error, "主循环无权") {
		t.Fatalf("fs.write 应被主循环 guard 拒绝: %+v", results)
	}
	if !mainLoopAllowsClientTool("fs", "read") || mainLoopAllowsClientTool("fs", "write") || mainLoopAllowsClientTool("browser", "navigate") {
		t.Error("客户端函数白名单语义错误")
	}
	if mainLoopAllowsClientToolFor("fs", "read", []string{"fs"}) {
		t.Error("subagent_only_client_tools 隐藏组不应在执行层放行")
	}
}
