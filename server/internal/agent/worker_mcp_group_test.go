package agent

import (
	"slices"
	"strings"
	"testing"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/tool"
)

func mcpClientToolsForTest() []ClientTool {
	return []ClientTool{
		{ServerName: "mcp", Name: "list_tools", Description: "列出本机 MCP 服务/工具的目录", IsReadOnly: true, ServerDescription: "Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）", Parameters: map[string]interface{}{"type": "object"}},
		{ServerName: "mcp", Name: "search_tools", Description: "搜 MCP 工具", IsReadOnly: true, ServerDescription: "Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）", Parameters: map[string]interface{}{"type": "object"}},
		{ServerName: "mcp", Name: "describe_tool", Description: "看工具 schema", IsReadOnly: true, ServerDescription: "Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）", Parameters: map[string]interface{}{"type": "object"}},
		{ServerName: "mcp", Name: "call_tool", Description: "调 MCP 工具", IsReadOnly: false, ServerDescription: "Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）", Parameters: map[string]interface{}{"type": "object"}},
		{ServerName: "mcp", Name: "result_read_more", Description: "分页续读", IsReadOnly: false, ServerDescription: "Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）", Parameters: map[string]interface{}{"type": "object"}},
	}
}

func findDef(t *testing.T, defs []llm.ToolDefinition, name string) *llm.ToolDefinition {
	t.Helper()
	for i := range defs {
		if defs[i].Name == name {
			return &defs[i]
		}
	}
	return nil
}

func TestBuildWorkerToolsetMCPGroupAllowsWholeNamespace(t *testing.T) {
	reg := tool.NewRegistry()
	ts, err := buildWorkerToolset([]string{workerGroupMCP}, nil, mcpClientToolsForTest(), reg, true)
	if err != nil {
		t.Fatalf("mcp 组应成功: %v", err)
	}
	if !ts.requiresClient {
		t.Fatal("mcp 组应依赖客户端")
	}
	def := findDef(t, ts.defs, "mcp")
	if def == nil {
		t.Fatalf("缺少 mcp 工具定义: %+v", ts.defs)
	}
	var names []string
	for _, fn := range def.Functions {
		names = append(names, fn.Name)
	}
	want := []string{"call_tool", "describe_tool", "list_tools", "result_read_more", "search_tools"}
	if !slices.Equal(names, want) {
		t.Fatalf("mcp 函数 = %v, want %v", names, want)
	}
	if def.Description != "Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）" {
		t.Fatalf("mcp 组描述 = %q", def.Description)
	}
	allow, ok := ts.allowed["mcp"]
	if !ok || allow != nil {
		t.Fatalf("allowed[mcp] 应整组放行(nil): ok=%v allow=%v", ok, allow)
	}
	if !containsToolName(ts.defs, "expose_tools") {
		t.Errorf("未启全部组时应带 expose_tools")
	}
	if got, _ := normalizeWorkerGroups([]string{"mcp"}); !slices.Equal(got, []string{"mcp"}) {
		t.Errorf("normalizeWorkerGroups(mcp) = %v", got)
	}

	// 无客户端工具 / 只有其它组工具 → 既有 RequiresClient 错误
	if _, err := buildWorkerToolset([]string{"mcp"}, nil, nil, reg, true); err == nil || !strings.Contains(err.Error(), "任务需要 macOS 客户端（mcp 组）") {
		t.Errorf("无客户端工具报错 = %v", err)
	}
	if _, err := buildWorkerToolset([]string{"mcp"}, nil, []ClientTool{{ServerName: "fs", Name: "glob"}}, reg, true); err == nil || !strings.Contains(err.Error(), "客户端未提供 mcp 组所需的本地工具") {
		t.Errorf("客户端缺 mcp 工具报错 = %v", err)
	}
}

func TestWorkerExposeToolsIncludesMCPAndEnableMerges(t *testing.T) {
	expose := workerExposeDef()
	props := expose.Functions[0].Parameters["properties"].(map[string]interface{})
	enum := props["groups"].(map[string]interface{})["items"].(map[string]interface{})["enum"].([]string)
	if !slices.Equal(enum, tool.WorkerGroupOrder) || !slices.Contains(enum, "mcp") {
		t.Fatalf("expose_tools enum = %v", enum)
	}
	if !strings.Contains(expose.Description, "mcp") {
		t.Errorf("expose_tools description 应含 mcp: %q", expose.Description)
	}

	reg := tool.NewRegistry()
	enabler := newWorkerEnabler(nil, mcpClientToolsForTest(), reg)
	enabled, err := enabler.Enable([]string{"mcp"})
	if err != nil {
		t.Fatalf("Enable(mcp) 失败: %v", err)
	}
	def := findDef(t, enabled.defs, "mcp")
	if def == nil || len(def.Functions) != 5 {
		t.Fatalf("Enable(mcp) defs 应含 5 函数的 mcp 定义: %+v", enabled.defs)
	}
	if len(enabled.clientTools) != 5 {
		t.Fatalf("Enable(mcp) clientTools = %d", len(enabled.clientTools))
	}
	allow, ok := enabled.allowed["mcp"]
	if !ok || allow != nil {
		t.Fatalf("Enable(mcp) allowed[mcp] 应整组放行: ok=%v allow=%v", ok, allow)
	}
	if !strings.Contains(enabled.message, "## mcp") || !strings.Contains(enabled.message, "search_tools") {
		t.Errorf("Enable(mcp) message 应含 mcp playbook: %q", enabled.message)
	}
	// 角色 worker 不下发 expose_tools
	roleTS, err := buildWorkerToolset([]string{"mcp"}, nil, mcpClientToolsForTest(), reg, false)
	if err != nil {
		t.Fatalf("role worker mcp: %v", err)
	}
	if findDef(t, roleTS.defs, "expose_tools") != nil {
		t.Error("角色 worker 不应下发 expose_tools")
	}
	if findDef(t, roleTS.defs, "mcp") == nil {
		t.Error("角色 worker mcp 组应有 mcp 定义")
	}
}

func TestMCPRoleWhitelistSemantics(t *testing.T) {
	reg := tool.NewRegistry()
	// 角色白名单交集：只保留 call_tool
	ts, err := buildWorkerToolset([]string{"mcp"}, map[string][]string{"mcp": {"call_tool"}}, mcpClientToolsForTest(), reg, true)
	if err != nil {
		t.Fatalf("role whitelist call_tool: %v", err)
	}
	def := findDef(t, ts.defs, "mcp")
	if def == nil || len(def.Functions) != 1 || def.Functions[0].Name != "call_tool" {
		t.Fatalf("role whitelist 交集应只剩 call_tool: %+v", def)
	}
	if !slices.Equal(ts.allowed["mcp"], []string{"call_tool"}) || !ts.requiresClient {
		t.Fatalf("allowed[mcp] = %v requires=%v", ts.allowed["mcp"], ts.requiresClient)
	}

	// 显式拒绝 {"mcp": []}：合法通过、requiresClient=false、无 mcp 工具、不报错
	ts, err = buildWorkerToolset([]string{"mcp"}, map[string][]string{"mcp": {}}, mcpClientToolsForTest(), reg, true)
	if err != nil {
		t.Fatalf("显式拒绝 [] 不应报错: %v", err)
	}
	if ts.requiresClient || findDef(t, ts.defs, "mcp") != nil {
		t.Fatalf("显式拒绝后不应要求客户端/下发 mcp: requires=%v defs=%v", ts.requiresClient, ts.defs)
	}

	// {"mcp": ["not_a_real_fn"]}：校验通过，运行期匹配 0 函数报错
	if _, err := buildWorkerToolset([]string{"mcp"}, map[string][]string{"mcp": {"not_a_real_fn"}}, mcpClientToolsForTest(), reg, true); err == nil ||
		!strings.Contains(err.Error(), "角色要求的客户端工具 mcp（not_a_real_fn）未匹配到任何函数") {
		t.Fatalf("角色要求不存在的客户端函数应报错: %v", err)
	}
}

func TestMCPPlaybookAndPromptRendering(t *testing.T) {
	ValidateWorkerGroupSpecs()
	if strings.TrimSpace(mcpPlaybook) == "" {
		t.Fatal("mcpPlaybook 不能为空")
	}
	for _, want := range []string{"list_tools", "search_tools", "describe_tool", "call_tool", "result_read_more"} {
		if !strings.Contains(mcpPlaybook, want) {
			t.Errorf("mcpPlaybook 缺少 %q", want)
		}
	}
	prompt := buildWorkerSystemPrompt([]string{"mcp"}, 20, 300)
	if !strings.Contains(prompt, mcpPlaybook) {
		t.Error("worker system prompt 应含 mcp playbook")
	}
	rolePrompt := buildWorkerRoleSystemPrompt("角色职责", []string{"mcp"}, 20, 300)
	if !strings.Contains(rolePrompt, mcpPlaybook) {
		t.Error("角色 worker system prompt 应含 mcp playbook")
	}
}
