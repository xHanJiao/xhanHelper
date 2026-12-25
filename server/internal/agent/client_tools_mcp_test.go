package agent

import (
	"slices"
	"strings"
	"testing"

	"xhan-helper/internal/tool"
)

func TestBuildClientToolDefsMCPFiveFunctions(t *testing.T) {
	reg := tool.NewRegistry()
	inputs := []ClientTool{
		{ServerName: "mcp", Name: "search_tools", Description: "搜", IsReadOnly: true, ServerDescription: "Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）", Parameters: map[string]interface{}{"type": "object", "properties": map[string]interface{}{"query": map[string]interface{}{"type": "string"}}}},
		{ServerName: "mcp", Name: "list_tools", Description: "列", IsReadOnly: true, ServerDescription: "Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）", Parameters: map[string]interface{}{"type": "object"}},
		{ServerName: "mcp", Name: "describe_tool", Description: "看", IsReadOnly: true, ServerDescription: "Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）", Parameters: map[string]interface{}{"type": "object"}},
		{ServerName: "mcp", Name: "call_tool", Description: "调", IsReadOnly: false, ServerDescription: "Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）", Parameters: map[string]interface{}{"type": "object"}},
		{ServerName: "mcp", Name: "result_read_more", Description: "读", IsReadOnly: false, ServerDescription: "Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）", Parameters: map[string]interface{}{"type": "object"}},
	}
	defs := buildClientToolDefs(inputs, reg)
	if len(defs) != 1 {
		t.Fatalf("mcp 5 函数应合并为 1 个 Definition: %d", len(defs))
	}
	if defs[0].Name != "mcp" || defs[0].Description != "Mac 客户端本机 MCP 服务（按需检索与调用，需 Mac 在线）" {
		t.Fatalf("mcp def = %+v", defs[0])
	}
	var names []string
	for _, fn := range defs[0].Functions {
		names = append(names, fn.Name)
	}
	want := []string{"call_tool", "describe_tool", "list_tools", "result_read_more", "search_tools"}
	if !slices.Equal(names, want) {
		t.Fatalf("Functions = %v, want %v", names, want)
	}
	// Parameters 透传
	for _, fn := range defs[0].Functions {
		if fn.Name == "search_tools" {
			props, _ := fn.Parameters["properties"].(map[string]interface{})
			if _, ok := props["query"]; !ok {
				t.Fatalf("search_tools Parameters 未透传: %+v", fn.Parameters)
			}
		}
	}
	if len(inputs) > maxClientTools {
		t.Fatal("5 条远小于 maxClientTools")
	}
}

func TestMainLoopAndPlanRejectMCPClientTools(t *testing.T) {
	if mainLoopAllowsClientTool("mcp", "list_tools") || mainLoopAllowsClientTool("mcp", "call_tool") {
		t.Error("主循环客户端白名单不得放行 mcp")
	}
	if planAllowsClientTool("mcp", "list_tools") || planAllowsClientTool("mcp", "call_tool") {
		t.Error("plan 模式不得放行 mcp（即使 list_tools 标只读）")
	}
	for _, ct := range canonicalMainLoopClientTools(nil) {
		if ct.ServerName == "mcp" {
			t.Fatalf("主循环 canonical 客户端工具不应含 mcp: %+v", ct)
		}
	}
	if mainLoopAllowsServerTool("mcp", "call_tool") {
		t.Error("主循环服务端白名单不应含 mcp")
	}
	// 新客户端上报 mcp 但主循环不使用（旧服务端兼容场景）：defs 正常生成不报错
	defs := buildClientToolDefs([]ClientTool{{ServerName: "mcp", Name: "list_tools", Description: "列"}}, tool.NewRegistry())
	if len(defs) != 1 || defs[0].Name != "mcp" {
		t.Fatalf("buildClientToolDefs 应正常生成 mcp: %+v", defs)
	}
	// mcp 组名包含在 worker group order 中
	if !strings.Contains(strings.Join(tool.WorkerGroupOrder, ","), "mcp") {
		t.Fatal("tool.WorkerGroupOrder 应含 mcp")
	}
}
