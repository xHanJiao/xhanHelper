package agent

import (
	"slices"
	"strings"
	"testing"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/tool"
)

var allBrowserToolNames = []string{
	"agent_browser_open", "agent_browser_close", "agent_browser_close_tab",
	"agent_browser_list_tabs", "agent_browser_switch_tab", "agent_browser_read",
	"agent_browser_snapshot", "agent_browser_get_text", "agent_browser_get_value",
	"agent_browser_get_url", "agent_browser_get_title", "agent_browser_click",
	"agent_browser_click_text", "agent_browser_fill", "agent_browser_type",
	"agent_browser_press", "agent_browser_select", "agent_browser_check",
	"agent_browser_uncheck", "agent_browser_scroll", "agent_browser_wait_for_load",
	"agent_browser_wait_for_selector", "agent_browser_go_back", "agent_browser_go_forward",
	"agent_browser_get_media_sources", "agent_browser_download",
}

func clientToolsForTests(browserNames []string) []ClientTool {
	var out []ClientTool
	for _, name := range browserNames {
		out = append(out, ClientTool{ServerName: "browser", Name: name, IsReadOnly: true})
	}
	out = append(out,
		ClientTool{ServerName: "fs", Name: "glob", IsReadOnly: true},
		ClientTool{ServerName: "fs", Name: "grep", IsReadOnly: true},
		ClientTool{ServerName: "fs", Name: "read", IsReadOnly: true},
		ClientTool{ServerName: "fs", Name: "write"},
		ClientTool{ServerName: "shell", Name: "run"},
	)
	return out
}

func TestMainLoopBrowserWhitelistOnlyListTabs(t *testing.T) {
	if got := mainLoopClientWhitelist["browser"]; !slices.Equal(got, []string{"agent_browser_list_tabs"}) {
		t.Fatalf("主循环 browser 白名单应只有 list_tabs: %v", got)
	}
	if !mainLoopAllowsClientTool("browser", "agent_browser_list_tabs") {
		t.Error("list_tabs 应放行")
	}
	for _, name := range []string{"agent_browser_click", "agent_browser_fill", "agent_browser_open", "agent_browser_read"} {
		if mainLoopAllowsClientTool("browser", name) {
			t.Errorf("%s 不应在主循环放行", name)
		}
	}
	if mainLoopAllowsClientToolFor("browser", "agent_browser_list_tabs", []string{"browser"}) {
		t.Error("subagent_only_client_tools 隐藏 browser 时应从执行层拦掉 list_tabs")
	}

	cs := clientToolsForTests(allBrowserToolNames)
	work := mainLoopClientTools(cs, nil)
	var browserFuncs []string
	for _, c := range work {
		if c.ServerName == "browser" {
			browserFuncs = append(browserFuncs, c.Name)
		}
	}
	if !slices.Equal(browserFuncs, []string{"agent_browser_list_tabs"}) {
		t.Errorf("26 个 browser 函数在主循环应只剩 list_tabs: %v", browserFuncs)
	}
	defs := buildClientToolDefs(work, tool.NewRegistry())
	for _, d := range defs {
		if d.Name != "browser" {
			continue
		}
		if len(d.Functions) != 1 || d.Functions[0].Name != "agent_browser_list_tabs" {
			t.Errorf("主循环 browser 客户端定义应只含 list_tabs: %+v", d.Functions)
		}
	}

	// plan/work 共用同一份定义；plan 执行层仍用 planAllowsClientTool 拦 browser
	if planAllowsClientTool("browser", "agent_browser_list_tabs") {
		t.Error("plan 模式应继续拦 list_tabs")
	}
}

func TestWorkerBrowserGroupIncludesWebAndUI(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&ephemeralMockTool{
		name: "web", fns: []string{"search", "fetch"},
		catalog: &tool.CatalogEntry{ShortDesc: "联网", Groups: []string{tool.WorkerGroupContent, tool.WorkerGroupBrowser}},
	})
	cs := clientToolsForTests(allBrowserToolNames)
	ts, err := buildWorkerToolset([]string{"browser"}, nil, cs, reg, true)
	if err != nil {
		t.Fatal(err)
	}
	if !ts.requiresClient {
		t.Error("browser 组仍应 requiresClient")
	}
	if !containsToolName(ts.defs, "browser") || !containsToolName(ts.defs, "ui") {
		t.Errorf("browser 组应注入 browser + ui: %v", toolNames(ts.defs))
	}
	web := findToolDef(ts.defs, "web")
	if web == nil {
		t.Fatalf("browser 组应注入服务端 web: %v", toolNames(ts.defs))
	}
	var webFns []string
	for _, f := range web.Functions {
		webFns = append(webFns, f.Name)
	}
	slices.Sort(webFns)
	if !slices.Equal(webFns, []string{"fetch", "search"}) {
		t.Errorf("web 应含 search/fetch: %v", webFns)
	}
	if _, ok := ts.allowed["web"]; !ok {
		t.Error("browser 组白名单应含 web")
	}
	if _, ok := ts.allowed["ui"]; !ok {
		t.Error("browser 组白名单应含 ui")
	}
	browserDef := findToolDef(ts.defs, "browser")
	if browserDef == nil || len(browserDef.Functions) != len(allBrowserToolNames) {
		t.Errorf("browser 客户端定义应含 26 个函数: %+v", browserDef)
	}

	// content 组仍含 web；content + browser 同开时 web 只出现一份
	contentTS, err := buildWorkerToolset([]string{"content"}, nil, nil, reg, true)
	if err != nil {
		t.Fatal(err)
	}
	if findToolDef(contentTS.defs, "web") == nil {
		t.Error("content 组应保持含 web")
	}
	both, err := buildWorkerToolset([]string{"content", "browser"}, nil, cs, reg, true)
	if err != nil {
		t.Fatal(err)
	}
	webCount := 0
	for _, d := range both.defs {
		if d.Name == "web" {
			webCount++
		}
	}
	if webCount != 1 {
		t.Errorf("content+browser 同开时 web 应只出现一份，got %d", webCount)
	}
	if len(workerGroupOrder) != 6 {
		t.Errorf("应为 6 个工具组: %v", workerGroupOrder)
	}
	if len(workerGroupSpecs) != 6 {
		t.Errorf("workerGroupSpecs 应为 6 组: %d", len(workerGroupSpecs))
	}
}

func TestBrowserPlaybookMentionsSearchAndUserTabRules(t *testing.T) {
	prompt := buildWorkerSystemPrompt([]string{"browser"}, 20, 300)
	for _, want := range []string{
		"web.search", "web.fetch", "ownerKind=mine",
		"task_brief 指定了用户标签页的 tabId",
		"首次写/交互会弹一次用户授权确认",
		"不要关闭用户标签",
	} {
		if !strings.Contains(prompt, want) {
			t.Errorf("browser playbook 应含 %q", want)
		}
	}
	reg := tool.NewRegistry()
	reg.Register(&ephemeralMockTool{
		name: "web", fns: []string{"search", "fetch"},
		catalog: &tool.CatalogEntry{ShortDesc: "联网", Groups: []string{tool.WorkerGroupContent, tool.WorkerGroupBrowser}},
	})
	if got := reg.WorkerGroupServerTools(tool.WorkerGroupBrowser); !slices.Contains(got, "web") {
		t.Errorf("browser 组 WorkerGroupServerTools 应含 web: %v", got)
	}
}

func findToolDef(defs []llm.ToolDefinition, name string) *llm.ToolDefinition {
	for i := range defs {
		if defs[i].Name == name {
			return &defs[i]
		}
	}
	return nil
}
