package agent

import (
	"context"
	"slices"
	"strings"
	"testing"

	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

func newRequestCatalogRegistry() *tool.Registry {
	reg := tool.NewRegistry()
	// 主循环固定工具（其中 event 同时在 retrieval worker 组）
	reg.Register(&ephemeralMockTool{name: "task", fns: []string{"run"}})
	reg.Register(&ephemeralMockTool{name: "datetime", fns: []string{"now"}})
	reg.Register(&ephemeralMockTool{
		name: "event", fns: []string{"get"},
		catalog: &tool.CatalogEntry{ShortDesc: "事件管理。查事件全文、关注、改名、删除、合并重复事件。", Funcs: []string{"get"}, Groups: []string{tool.WorkerGroupRetrieval}},
	})
	// 仅 worker 可见的重工具（document/html/image 的主循环白名单函数也在 stub 里，带只读声明）
	workerSpecs := []struct {
		name   string
		desc   string
		groups []string
		fns    []string
	}{
		{"document", "文档。写/查/改/删 Markdown 文档。", []string{tool.WorkerGroupContent}, []string{"get_document", "query_documents", "list_documents", "list_tags", "push_card"}},
		{"html", "灵阅：生成/改/读/删右栏可打开的 HTML 页面；产出 artifact_id，不是本地 .html 文件", []string{tool.WorkerGroupContent}, []string{"create", "patch", "list", "list_tags", "push_card"}},
		{"image", "图片。浏览/搜索用户上传的图片。", []string{tool.WorkerGroupContent}, []string{"list_images", "search_images"}},
		{"web", "联网。搜索网页 / 抓取网页正文。", []string{tool.WorkerGroupContent, tool.WorkerGroupBrowser}, []string{"search", "fetch"}},
		{"profile", "用户画像。只读查询稳定层事实。", []string{tool.WorkerGroupRetrieval}, []string{"get"}},
		{"unified_search", "统一检索。语义/关键词搜记忆、笔记、摘要、事件、历史消息。", []string{tool.WorkerGroupRetrieval}, []string{"semantic_search"}},
		{"message_search", "历史消息。按时间/ID 精确查。", []string{tool.WorkerGroupRetrieval}, []string{"search_by_time"}},
		{"get_summary", "对话摘要。按时间/ID 查过去聊了什么。", []string{tool.WorkerGroupRetrieval}, []string{"get_summary"}},
	}
	for _, sp := range workerSpecs {
		ro := make(map[string]bool)
		for _, fn := range tool.MainLoopPartialFuncs[sp.name] {
			ro[fn] = true
		}
		reg.Register(&ephemeralMockTool{
			name: sp.name, fns: sp.fns, readOnly: ro,
			catalog: &tool.CatalogEntry{ShortDesc: sp.desc, Funcs: sp.fns, Groups: sp.groups},
		})
	}
	// 主循环整工具下发的 bookkeeping / record_memory 也带 push_card。
	reg.Register(&ephemeralMockTool{
		name: "bookkeeping", fns: []string{"create_bill", "update_bill", "query_bills", "get_bill_by_id", "push_card"},
		readOnly: map[string]bool{"query_bills": true, "get_bill_by_id": true, "push_card": true},
		catalog:  &tool.CatalogEntry{ShortDesc: "记账。", Funcs: []string{"create_bill", "update_bill", "query_bills"}},
	})
	reg.Register(&ephemeralMockTool{
		name: "record_memory", fns: []string{"record_memory", "push_card"},
		readOnly: map[string]bool{"push_card": true},
		catalog:  &tool.CatalogEntry{ShortDesc: "记录长期记忆。", Funcs: []string{"record_memory"}},
	})
	reg.HideTool("profile")
	return reg
}

func TestPromptBuilderToChatRequest_CatalogAndToolBoundary(t *testing.T) {
	ctx := context.Background()
	reg := newRequestCatalogRegistry()
	pb := promptbuilder.NewPromptBuilder("base", reg, nil, false)
	builtWork, err := pb.Build(ctx, promptbuilder.BuildOptions{Mode: model.ConvModeWork})
	if err != nil {
		t.Fatal(err)
	}
	builtPlan, err := pb.Build(ctx, promptbuilder.BuildOptions{Mode: model.ConvModePlan})
	if err != nil {
		t.Fatal(err)
	}
	if builtWork.Prompt != builtPlan.Prompt {
		t.Fatal("plan/work system prompt must be byte-identical")
	}
	o := &Orchestrator{registry: reg}
	clientTools := []ClientTool{
		{ServerName: "fs", Name: "glob"},
		{ServerName: "fs", Name: "read"},
		{ServerName: "shell", Name: "run"},
		{ServerName: "browser", Name: "agent_browser_list_tabs"},
	}
	workReq := &RunRequest{UserID: "u1", Mode: model.ConvModeWork, ClientTools: clientTools}
	outWork := o.mkLlmChatReq(workReq, builtWork.Prompt, &reactState{})
	if outWork.SystemPrompt != builtWork.Prompt {
		t.Fatal("request SystemPrompt should equal real PromptBuilder output")
	}
	for _, want := range []string{
		"### 通过 task 使用的工具组",
		"#### content（文档 / HTML / 联网 / 找图）",
		"- html：灵阅：",
		"artifact_id，不是本地 .html 文件",
		"- profile：用户画像。",
		"- web：同 content",
	} {
		if !strings.Contains(outWork.SystemPrompt, want) {
			t.Errorf("SystemPrompt missing %q", want)
		}
	}
	names := toolNames(outWork.Tools)
	for _, heavy := range []string{"web", "unified_search", "message_search", "get_summary", "profile", "expose_tools"} {
		if slices.Contains(names, heavy) {
			t.Errorf("main-loop request must not contain worker tool %s: %v", heavy, names)
		}
	}
	for _, want := range []string{"task", "datetime", "event", "document", "html", "image", "bookkeeping", "record_memory", "fs", "shell", "browser"} {
		if !slices.Contains(names, want) {
			t.Errorf("main-loop request should contain %s: %v", want, names)
		}
	}
	defsJSON := toolDefsJSON(t, outWork)
	for _, banned := range []string{`"unified_search"`, `"profile"`, `"get_document"`, `"create"`, `"patch"`, `"expose_tools"`} {
		if strings.Contains(defsJSON, banned) {
			t.Errorf("request tools leaked %s: %s", banned, defsJSON)
		}
	}
	for _, want := range []string{`"query_documents"`, `"list_documents"`, `"list_tags"`, `"list"`, `"list_images"`, `"search_images"`, `"push_card"`} {
		if !strings.Contains(defsJSON, want) {
			t.Errorf("request tools missing partial function %s", want)
		}
	}
	if n := strings.Count(defsJSON, `"Name":"push_card"`); n != 4 {
		t.Errorf("request tools should expose push_card on 4 tools (document/html/bookkeeping/record_memory), got %d: %s", n, defsJSON)
	}

	planReq := &RunRequest{UserID: "u1", Mode: model.ConvModePlan, ClientTools: clientTools}
	outPlan := o.mkLlmChatReq(planReq, builtPlan.Prompt, &reactState{})
	if outPlan.SystemPrompt != outWork.SystemPrompt {
		t.Error("plan/work request SystemPrompt must be byte-identical")
	}
	if toolDefsJSON(t, outPlan) != defsJSON {
		t.Error("plan/work request Tools bytes must be identical")
	}

	// tool_excludes 只过滤主循环请求，不影响目录（目录反映 worker 可用能力）
	ex := &Orchestrator{registry: reg, toolExcludes: []string{"event"}}
	outEx := ex.mkLlmChatReq(workReq, builtWork.Prompt, &reactState{})
	if slices.Contains(toolNames(outEx.Tools), "event") {
		t.Error("tool_excludes should filter event from main-loop request Tools")
	}
	if !strings.Contains(outEx.SystemPrompt, "- event：事件管理。") {
		t.Error("tool_excludes must not remove tool from worker capability catalog")
	}
	exPartial := &Orchestrator{registry: reg, toolExcludes: []string{"document"}}
	outExPartial := exPartial.mkLlmChatReq(workReq, builtWork.Prompt, &reactState{})
	exNames := toolNames(outExPartial.Tools)
	if slices.Contains(exNames, "document") {
		t.Errorf("tool_excludes should filter partial tool document: %v", exNames)
	}
	for _, want := range []string{"html", "image"} {
		if !slices.Contains(exNames, want) {
			t.Errorf("tool_excludes document must keep partial tool %s: %v", want, exNames)
		}
	}
}
