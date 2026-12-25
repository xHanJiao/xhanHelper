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
	got, err := normalizeWorkerGroups([]string{"browser", "content", "content"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"content", "browser"}) {
		t.Errorf("组顺序/去重错误: %v", got)
	}
	got, err = normalizeWorkerGroups([]string{"logs", "content"})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, []string{"content"}) {
		t.Errorf("已下线 logs 应被过滤: %v", got)
	}
	if _, err := normalizeWorkerGroups([]string{"logs"}); err == nil {
		t.Error("只含已下线组应报空 tools")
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
	got, err := workerGroupsFromExtra(&model.ConversationExtra{WorkerTools: []string{"content", "logs"}})
	if err != nil || !slices.Equal(got, []string{"content"}) {
		t.Errorf("WorkerTools 优先且过滤 logs: %v err=%v", got, err)
	}
	got, err = workerGroupsFromExtra(&model.ConversationExtra{WorkerTools: []string{"logs"}})
	if err != nil || len(got) != 0 {
		t.Errorf("只含 logs 的旧会话应返回空组不报错: %v err=%v", got, err)
	}
	got, err = workerGroupsUnion([]string{"logs"}, []string{"retrieval"})
	if err != nil || !slices.Equal(got, []string{"retrieval"}) {
		t.Errorf("并集应过滤 logs: %v err=%v", got, err)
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
	reg.Register(&tool.ProfileTool{})
	reg.HideTool("profile")
	ts, err := buildWorkerToolset([]string{"retrieval"}, nil, nil, reg, true)
	if err != nil {
		t.Fatal(err)
	}
	if ts.requiresClient {
		t.Error("retrieval 不应依赖客户端")
	}
	if !containsToolName(ts.defs, "unified_search") || !containsToolName(ts.defs, "profile") || !containsToolName(ts.defs, "expose_tools") {
		t.Errorf("retrieval 应有 unified_search + profile + expose_tools: %+v", toolNames(ts.defs))
	}
	if _, ok := ts.allowed["profile"]; !ok {
		t.Error("允许表应含 profile（由 CatalogEntry.Groups 推导，hidden 也可见）")
	}
	groups := reg.WorkerToolsForGroups([]string{"retrieval"})
	if !slices.Contains(groups, "profile") || !slices.Contains(groups, "unified_search") {
		t.Errorf("WorkerToolsForGroups should include profile/unified_search: %v", groups)
	}
}

func TestBuildWorkerToolsetBrowser(t *testing.T) {
	client := []ClientTool{
		{ServerName: "browser", Name: "navigate"},
		{ServerName: "browser", Name: "snapshot"},
	}
	ts, err := buildWorkerToolset([]string{"browser"}, nil, client, tool.NewRegistry(), true)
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
	if _, err := buildWorkerToolset([]string{"files"}, nil, nil, tool.NewRegistry(), true); err == nil || !strings.Contains(err.Error(), "需要 macOS 客户端") {
		t.Errorf("files 无客户端应报错: %v", err)
	}
	onlyBrowser := []ClientTool{{ServerName: "browser", Name: "navigate"}}
	if _, err := buildWorkerToolset([]string{"files"}, nil, onlyBrowser, tool.NewRegistry(), true); err == nil || !strings.Contains(err.Error(), "files 组") {
		t.Errorf("files 缺 fs 应报错: %v", err)
	}
}

func TestWorkerEnabler(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&fakeUnifiedSearchTool{})
	e := newWorkerEnabler([]string{"content"}, nil, reg)

	add, err := e.Enable([]string{"retrieval"})
	if err != nil {
		t.Fatal(err)
	}
	if !containsToolName(add.defs, "unified_search") {
		t.Errorf("enable retrieval 应返回 unified_search 定义: %+v", toolNames(add.defs))
	}
	if _, ok := add.allowed["unified_search"]; !ok {
		t.Error("允许表应新增 unified_search")
	}
	if !strings.Contains(add.message, "unified_search") {
		t.Errorf("enable 返回应带 retrieval playbook: %s", add.message)
	}

	// 幂等：再次 enable 不返回定义
	add2, err := e.Enable([]string{"retrieval"})
	if err != nil {
		t.Fatal(err)
	}
	if len(add2.defs) != 0 || !strings.Contains(add2.message, "已经启用") {
		t.Errorf("重复 enable 应幂等: %+v", add2)
	}

	if _, err := e.Enable([]string{"bogus"}); err == nil {
		t.Error("未知组应报错")
	}
	if _, err := e.Enable([]string{"logs"}); err == nil {
		t.Error("已下线 logs 组应报错")
	}
}

func TestMiniReActEnableWorkerTools(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&fakeUnifiedSearchTool{})
	reg.Register(&ephemeralMockTool{
		name: "document", fns: []string{"get_document"},
		catalog: &tool.CatalogEntry{ShortDesc: "文档", Groups: []string{tool.WorkerGroupContent}},
	})

	llmClient := &syncMockLLM{responses: []llm.Message{
		{Content: "", ToolCalls: []llm.ToolCall{{
			ID:       "c1",
			Function: llm.ToolCallFunction{Name: "expose_tools__enable", Arguments: `{"groups":["content"]}`},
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
	if !containsToolName(llmClient.reqs[1].Tools, "document") {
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
	for _, heavy := range []string{"document", "html", "web", "unified_search", "message_search", "get_summary", "image", "expose_tools"} {
		if slices.Contains(mainLoopServerTools, heavy) {
			t.Errorf("主循环不应保留重工具 %s", heavy)
		}
	}
	for _, want := range []string{"task", "datetime", "calculator", "bookkeeping", "reminder", "record_memory", "plan", "image_gen", "agent", "worker_role", "raw_content", "event"} {
		if !slices.Contains(mainLoopServerTools, want) {
			t.Errorf("主循环缺 %s", want)
		}
	}
	if !mainLoopAllowsServerTool("worker_role", "list_roles") {
		t.Error("主循环执行层应放行 worker_role（plan 写函数由 Registry 拦截）")
	}
	if got := mainLoopClientWhitelist["fs"]; !slices.Equal(got, []string{"glob", "grep", "read"}) {
		t.Errorf("主循环 fs 只应只读: %v", got)
	}
	if got := mainLoopClientWhitelist["shell"]; !slices.Equal(got, []string{"run"}) {
		t.Errorf("主循环 shell 只应 run: %v", got)
	}
	// 部分白名单表结构回归：键集固定，每个函数都在该工具只读声明里。
	keys := make([]string, 0, len(tool.MainLoopPartialFuncs))
	wantFns := map[string][]string{
		"document": {"query_documents", "list_documents", "list_tags", "push_card"},
		"html":     {"list", "list_tags", "push_card"},
		"image":    {"list_images", "search_images"},
	}
	for name, fns := range tool.MainLoopPartialFuncs {
		keys = append(keys, name)
		if !slices.Equal(fns, wantFns[name]) {
			t.Errorf("MainLoopPartialFuncs[%s] = %v, want %v", name, fns, wantFns[name])
		}
	}
	if len(keys) != len(wantFns) {
		t.Errorf("MainLoopPartialFuncs keys = %v, want %v", keys, wantFns)
	}
	for name, tl := range map[string]tool.Tool{
		"document": &tool.DocumentTool{},
		"html":     &tool.HTMLArtifactTool{},
		"image":    &tool.ImageTool{},
	} {
		ro := tl.ReadOnlyFuncs()
		for _, fn := range tool.MainLoopPartialFuncs[name] {
			if !ro[fn] {
				t.Errorf("MainLoopPartialFuncs %s.%s 必须只读", name, fn)
			}
		}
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
		"web", "unified_search", "message_search", "get_summary", "event", "expose_tools",
		"task", "datetime", "calculator", "bookkeeping", "reminder", "record_memory", "plan", "image_gen", "agent",
	} {
		reg.Register(&ephemeralMockTool{name: name, fns: []string{"fn"}})
	}
	for _, name := range []string{"document", "html", "image"} {
		fns := append([]string{"fn"}, tool.MainLoopPartialFuncs[name]...)
		ro := make(map[string]bool)
		for _, fn := range tool.MainLoopPartialFuncs[name] {
			ro[fn] = true
		}
		reg.Register(&ephemeralMockTool{
			name: name, fns: fns, readOnly: ro,
			catalog: &tool.CatalogEntry{ShortDesc: name + " capability", Funcs: fns, Groups: []string{tool.WorkerGroupContent}},
		})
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
	for _, heavy := range []string{"web", "unified_search", "message_search", "get_summary", "expose_tools"} {
		if slices.Contains(names, heavy) {
			t.Errorf("work 请求体不应包含 %s: %v", heavy, names)
		}
	}
	for _, want := range []string{"task", "datetime", "agent", "event", "document", "html", "image", "fs", "shell", "browser"} {
		if !slices.Contains(names, want) {
			t.Errorf("work 请求体应包含 %s: %v", want, names)
		}
	}
	for _, d := range out.Tools {
		if d.Name != "document" && d.Name != "html" && d.Name != "image" {
			continue
		}
		got := make([]string, len(d.Functions))
		for i, f := range d.Functions {
			got[i] = f.Name
		}
		want := tool.MainLoopPartialFuncs[d.Name]
		if !slices.Equal(got, want) {
			t.Errorf("%s 主循环函数应恰为白名单 %v，实际 %v", d.Name, want, got)
		}
	}
	// 顺序：固定服务端工具 → 部分工具（document/html/image）→ client 工具
	idx := func(name string) int { return slices.Index(names, name) }
	if idx("document") < idx("task") || idx("html") < idx("document") || idx("image") < idx("html") || idx("fs") < idx("image") {
		t.Errorf("tools order should be server → partial → client: %v", names)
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

func TestBuildWorkerToolset_DerivedFromCatalogGroups(t *testing.T) {
	reg := tool.NewRegistry()
	specs := []struct {
		name   string
		groups []string
	}{
		{"document", []string{tool.WorkerGroupContent}},
		{"html", []string{tool.WorkerGroupContent}},
		{"image", []string{tool.WorkerGroupContent}},
		{"web", []string{tool.WorkerGroupContent, tool.WorkerGroupBrowser}},
		{"profile", []string{tool.WorkerGroupRetrieval}},
		{"unified_search", []string{tool.WorkerGroupRetrieval}},
		{"message_search", []string{tool.WorkerGroupRetrieval}},
		{"get_summary", []string{tool.WorkerGroupRetrieval}},
		{"event", []string{tool.WorkerGroupRetrieval}},
		{"datetime", nil},
		{"calculator", nil},
		{"raw_content", nil},
	}
	for _, sp := range specs {
		reg.Register(&ephemeralMockTool{
			name: sp.name, fns: []string{"fn"},
			catalog: &tool.CatalogEntry{ShortDesc: sp.name, Funcs: []string{"fn"}, Groups: sp.groups},
		})
	}
	reg.HideTool("profile")

	ts, err := buildWorkerToolset([]string{"content"}, nil, nil, reg, true)
	if err != nil {
		t.Fatal(err)
	}
	if ts.requiresClient {
		t.Error("content should not require client")
	}
	for _, want := range []string{"document", "html", "image", "web", "datetime", "calculator", "raw_content", "expose_tools"} {
		if !containsToolName(ts.defs, want) {
			t.Errorf("content toolset missing %s: %v", want, toolNames(ts.defs))
		}
	}
	for _, unwanted := range []string{"profile", "unified_search", "message_search", "get_summary", "event"} {
		if containsToolName(ts.defs, unwanted) {
			t.Errorf("content toolset should not contain %s: %v", unwanted, toolNames(ts.defs))
		}
	}

	ts, err = buildWorkerToolset([]string{"retrieval"}, nil, nil, reg, true)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"event", "get_summary", "message_search", "profile", "unified_search", "datetime", "calculator", "raw_content", "expose_tools"} {
		if !containsToolName(ts.defs, want) {
			t.Errorf("retrieval toolset missing %s: %v", want, toolNames(ts.defs))
		}
	}
	if containsToolName(ts.defs, "document") || containsToolName(ts.defs, "html") {
		t.Errorf("retrieval toolset leaked content tools: %v", toolNames(ts.defs))
	}

	clientTools := []ClientTool{
		{ServerName: "fs", Name: "glob", IsReadOnly: true},
		{ServerName: "fs", Name: "grep", IsReadOnly: true},
		{ServerName: "fs", Name: "read", IsReadOnly: true},
		{ServerName: "fs", Name: "write"},
		{ServerName: "shell", Name: "run"},
		{ServerName: "browser", Name: "agent_browser_open"},
		{ServerName: "browser", Name: "agent_browser_read", IsReadOnly: true},
		{ServerName: "mcp", Name: "list_tools", IsReadOnly: true},
		{ServerName: "mcp", Name: "search_tools", IsReadOnly: true},
		{ServerName: "mcp", Name: "describe_tool", IsReadOnly: true},
		{ServerName: "mcp", Name: "call_tool"},
		{ServerName: "mcp", Name: "result_read_more"},
	}
	ts, err = buildWorkerToolset([]string{"browser"}, nil, clientTools, reg, true)
	if err != nil {
		t.Fatal(err)
	}
	if !ts.requiresClient {
		t.Error("browser should require client")
	}
	for _, want := range []string{"web", "browser", "ui", "datetime", "calculator", "raw_content", "expose_tools"} {
		if !containsToolName(ts.defs, want) {
			t.Errorf("browser toolset missing %s: %v", want, toolNames(ts.defs))
		}
	}

	ts, err = buildWorkerToolset([]string{"files"}, nil, clientTools, reg, true)
	if err != nil {
		t.Fatal(err)
	}
	if !ts.requiresClient || !containsToolName(ts.defs, "fs") || !containsToolName(ts.defs, "shell") {
		t.Errorf("files toolset wrong: requiresClient=%v defs=%v", ts.requiresClient, toolNames(ts.defs))
	}

	all, err := buildWorkerToolset([]string{"content", "retrieval", "files", "browser", "bookkeeping", "mcp"}, nil, clientTools, reg, true)
	if err != nil {
		t.Fatal(err)
	}
	if containsToolName(all.defs, "expose_tools") {
		t.Errorf("all groups enabled should not include expose_tools: %v", toolNames(all.defs))
	}
	webCount := 0
	for _, d := range all.defs {
		if d.Name == "web" {
			webCount++
		}
	}
	if webCount != 1 {
		t.Errorf("web should appear once across content+browser, got %d", webCount)
	}
	for _, want := range []string{"document", "html", "image", "web", "event", "profile", "unified_search", "fs", "shell", "browser", "ui", "mcp", "datetime", "calculator", "raw_content"} {
		if !containsToolName(all.defs, want) {
			t.Errorf("all-groups toolset missing %s: %v", want, toolNames(all.defs))
		}
	}
	if workerGroupsRequireClient([]string{"content", "retrieval"}) || !workerGroupsRequireClient([]string{"files"}) || !workerGroupsRequireClient([]string{"browser"}) {
		t.Error("workerGroupsRequireClient should read tool.WorkerGroupMetas.RequiresClient")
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

func TestCollectToolResultsNative_NoLossyCap(t *testing.T) {
	// 主循环不再做丢失式截断：超长结果已在执行时由默认投影转成 raw_contents 指针，这里原样回填。
	o := &Orchestrator{msgRepo: &covMsgRepo{}}
	big := strings.Repeat("a", 20000)
	res := &tool.Result{Success: true, Data: json.RawMessage(`{"text":"` + big + `"}`)}
	internal := []tool.ToolCall{{Tool: "fs", Function: "read", ID: "c1"}}
	native := []llm.ToolCall{{ID: "call-1", Function: llm.ToolCallFunction{Name: "fs__read"}}}
	msgs := o.collectToolResultsNative(context.Background(), internal, native,
		[]toolExecResult{{tc: internal[0], result: res}}, make(chan *llm.StreamEvent, 4), "c1", "u1", nil)
	if len(msgs) != 1 {
		t.Fatalf("msgs=%d", len(msgs))
	}
	content := msgs[0].Content
	if !json.Valid([]byte(content)) {
		t.Fatal("tool 消息必须是合法 JSON")
	}
	if !strings.Contains(content, big) {
		t.Fatalf("超长结果应原样保留，got %d bytes", len(content))
	}
	if strings.Contains(content, "已截断") {
		t.Errorf("不应出现丢失式截断标记: %s", content[:200])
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
		{[]ToolCallLog{{Tool: "browser", Function: "agent_browser_download"}}, true},
		{[]ToolCallLog{{Tool: "document", Function: "update_document"}}, false},
		{[]ToolCallLog{{Tool: "raw_content", Function: "read", Result: &tool.Result{Success: true, Data: json.RawMessage(`{"untrusted":true,"content":"x"}`)}}}, true},
		{[]ToolCallLog{{Tool: "raw_content", Function: "read", Result: &tool.Result{Success: true, Data: json.RawMessage(`{"content":"x"}`)}}}, false},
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
		t.Error("worker 实际读过 web 的 task 结果应包来源信封")
	}
	if toolResultIsUntrusted(tc, &tool.Result{Success: true, Data: falseData}) {
		t.Error("只改文档的 content worker 不应仅因组名被当成网页来源")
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
