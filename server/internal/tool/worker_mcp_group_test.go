package tool

import (
	"slices"
	"strings"
	"testing"
)

func TestWorkerGroupMCPMetaAndValidation(t *testing.T) {
	if !slices.Equal(WorkerGroupOrder, []string{"content", "retrieval", "files", "browser", "bookkeeping", "mcp"}) {
		t.Fatalf("WorkerGroupOrder = %v", WorkerGroupOrder)
	}
	meta, ok := WorkerGroupMetas[WorkerGroupMCP]
	if !ok {
		t.Fatal("WorkerGroupMetas[mcp] 缺失")
	}
	if meta.ID != WorkerGroupMCP || !meta.RequiresClient {
		t.Fatalf("mcp meta = %+v", meta)
	}
	if meta.Label != "mcp（本机 MCP 服务：按需检索与调用，需 Mac 客户端在线）" {
		t.Fatalf("mcp label = %q", meta.Label)
	}
	if len(meta.ClientWhitelist) != 1 {
		t.Fatalf("mcp whitelist = %+v", meta.ClientWhitelist)
	}
	if allow, ok := meta.ClientWhitelist["mcp"]; !ok || allow != nil {
		t.Fatalf("mcp whitelist 应整组放行 {\"mcp\": nil}: %+v", meta.ClientWhitelist)
	}
	if len(meta.ClientTools) != 4 {
		t.Fatalf("mcp ClientTools 应 4 条: %+v", meta.ClientTools)
	}
	wantNames := []string{"mcp.list_tools", "mcp.search_tools", "mcp.describe_tool", "mcp.call_tool"}
	for i, ct := range meta.ClientTools {
		if ct.ServerName != "mcp" || ct.Name != wantNames[i] || ct.ShortDesc == "" {
			t.Fatalf("ClientTools[%d] = %+v", i, ct)
		}
	}
	if meta.ServerFuncWhitelist != nil {
		t.Fatalf("mcp 不应设 ServerFuncWhitelist: %+v", meta.ServerFuncWhitelist)
	}
	if err := validateWorkerGroupMetas(WorkerGroupOrder, WorkerGroupMetas); err != nil {
		t.Fatalf("6 组元数据校验失败: %v", err)
	}

	// 坏表：mcp 缺 whitelist / 缺 ClientTools / ClientTools server_name 不在 whitelist
	clone := func() map[string]WorkerGroupMeta {
		out := make(map[string]WorkerGroupMeta, len(WorkerGroupMetas))
		for k, v := range WorkerGroupMetas {
			out[k] = v
		}
		return out
	}
	bad := clone()
	m := bad[WorkerGroupMCP]
	m.ClientWhitelist = nil
	bad[WorkerGroupMCP] = m
	if err := validateWorkerGroupMetas(WorkerGroupOrder, bad); err == nil {
		t.Fatal("mcp 缺 whitelist 应校验失败")
	}

	bad = clone()
	m = bad[WorkerGroupMCP]
	m.ClientTools = nil
	m.ClientWhitelist = map[string][]string{"mcp": nil}
	bad[WorkerGroupMCP] = m
	if err := validateWorkerGroupMetas(WorkerGroupOrder, bad); err == nil {
		t.Fatal("mcp 缺 ClientTools 应校验失败")
	}

	bad = clone()
	m = bad[WorkerGroupMCP]
	m.ClientWhitelist = map[string][]string{"mcp": nil}
	m.ClientTools = []WorkerClientToolMeta{{ServerName: "bogus", Name: "x", ShortDesc: "x"}}
	bad[WorkerGroupMCP] = m
	if err := validateWorkerGroupMetas(WorkerGroupOrder, bad); err == nil {
		t.Fatal("ClientTools server_name 不在 whitelist 应校验失败")
	}

	reg := NewRegistry()
	if got := reg.WorkerToolsForGroups([]string{WorkerGroupMCP}); len(got) != 0 {
		t.Fatalf("mcp 组无服务端工具，got %v", got)
	}
	if got := WorkerGroupServerFuncWhitelist(reg, []string{WorkerGroupMCP}, "bookkeeping"); got != nil {
		t.Fatalf("mcp 组组级白名单应 nil，got %v", got)
	}
	if err := validateWorkerGroupServerWhitelists(nil, WorkerGroupOrder, WorkerGroupMetas); err != nil {
		t.Fatalf("validateWorkerGroupServerWhitelists 不应因 mcp 失败: %v", err)
	}
}

func TestTaskToolMCPGroupInSchemaAndValidation(t *testing.T) {
	tl := NewTaskTool(nil, 20, 600, 40, 1800)
	desc := tl.Description()
	for _, want := range []string{
		"tools 参数 1–6 个组",
		"mcp（本机 MCP 服务）",
		"files / browser / mcp 需要 macOS 客户端在线",
	} {
		if !strings.Contains(desc, want) {
			t.Errorf("task Description 缺少 %q", want)
		}
	}
	if desc == "" || strings.Contains(desc, "1–5") {
		t.Errorf("task Description 不应再出现 1–5")
	}
	cat, visible := tl.Catalog()
	if !visible || !strings.Contains(cat.ShortDesc, "mcp") {
		t.Errorf("task Catalog.ShortDesc = %q", cat.ShortDesc)
	}
	fns := tl.Functions()
	if len(fns) != 1 {
		t.Fatalf("task Functions len = %d", len(fns))
	}
	props := fns[0].Parameters["properties"].(map[string]interface{})
	toolsProp := props["tools"].(map[string]interface{})
	if !strings.Contains(toolsProp["description"].(string), "1–6 个") {
		t.Errorf("tools 参数 description = %q", toolsProp["description"])
	}
	items := toolsProp["items"].(map[string]interface{})
	enum := items["enum"].([]string)
	if !slices.Equal(enum, []string{"content", "retrieval", "files", "browser", "bookkeeping", "mcp"}) {
		t.Errorf("tools enum = %v", enum)
	}

	valid := &taskRunParams{
		Description: "查一下",
		Objective:   "用 mcp 查知识库",
		Tools:       []string{"content", "retrieval", "files", "browser", "bookkeeping", "mcp"},
	}
	if err := valid.validate(40, 1800); err != nil {
		t.Fatalf("6 组（含 mcp）应通过校验: %v", err)
	}
	tooMany := &taskRunParams{Description: "x", Objective: "y", Tools: []string{"content", "retrieval", "files", "browser", "bookkeeping", "mcp", "unknown"}}
	if err := tooMany.validate(40, 1800); err == nil || !strings.Contains(err.Error(), "最多 6 个组") {
		t.Fatalf("7 个组应报最多 6 个: %v", err)
	}
	unknown := &taskRunParams{Description: "x", Objective: "y", Tools: []string{"nope"}}
	if err := unknown.validate(40, 1800); err == nil || !strings.Contains(err.Error(), "未知工具组") || !strings.Contains(err.Error(), "mcp") {
		t.Fatalf("未知组报错应列出 mcp: %v", err)
	}
	none := &taskRunParams{Description: "x", Objective: "y"}
	if err := none.validate(40, 1800); err == nil || !strings.Contains(err.Error(), "1–6 个组") {
		t.Fatalf("缺 tools 报错应写 1–6 个组: %v", err)
	}
	roleAndTools := &taskRunParams{Description: "x", Objective: "y", Role: "r1", Tools: []string{"mcp"}}
	if err := roleAndTools.validate(40, 1800); err == nil || !strings.Contains(err.Error(), "互斥") {
		t.Fatalf("role 与 tools 互斥保持不变: %v", err)
	}
}

func TestWorkerRoleToolMCPGroupDescriptionsAndInspect(t *testing.T) {
	tl := &WorkerRoleTool{}
	var createGroups, updateGroups, inspectGroups, whitelistDesc string
	for _, fn := range tl.Functions() {
		props, _ := fn.Parameters["properties"].(map[string]interface{})
		switch fn.Name {
		case "create_role":
			createGroups = props["groups"].(map[string]interface{})["description"].(string)
			whitelistDesc = props["whitelist"].(map[string]interface{})["description"].(string)
		case "update_role":
			updateGroups = props["groups"].(map[string]interface{})["description"].(string)
		case "inspect_tools":
			inspectGroups = props["groups"].(map[string]interface{})["description"].(string)
		}
	}
	for name, got := range map[string]string{
		"create_role.groups":   createGroups,
		"update_role.groups":   updateGroups,
		"inspect_tools.groups": inspectGroups,
	} {
		if !strings.Contains(got, "1–6") || !strings.Contains(got, "mcp") {
			t.Errorf("%s 描述应含 1–6 与 mcp: %q", name, got)
		}
	}
	if !strings.Contains(whitelistDesc, "fs/shell/browser/ui/mcp") {
		t.Errorf("whitelistDesc 应列 mcp: %q", whitelistDesc)
	}

	tl2, _, _, _ := newWorkerRoleTestTool(t)
	all := decodeInspect(t, execWorkerRole(t, tl2, "u1", "inspect_tools", nil))
	var mcpGroup *inspectGroup
	for i := range all.Groups {
		if all.Groups[i].ID == WorkerGroupMCP {
			mcpGroup = &all.Groups[i]
			break
		}
	}
	if mcpGroup == nil {
		t.Fatalf("inspect_tools 应含 mcp 组: %+v", all.Groups)
	}
	if !mcpGroup.RequiresClient || len(mcpGroup.Tools) != 4 {
		t.Fatalf("mcp group = %+v", mcpGroup)
	}
	for i, want := range []string{"mcp.list_tools", "mcp.search_tools", "mcp.describe_tool", "mcp.call_tool"} {
		if mcpGroup.Tools[i].Name != want || mcpGroup.Tools[i].ServerName != "mcp" || !mcpGroup.Tools[i].Client {
			t.Fatalf("mcp tool[%d] = %+v", i, mcpGroup.Tools[i])
		}
	}
	only := decodeInspect(t, execWorkerRole(t, tl2, "u1", "inspect_tools", map[string]interface{}{"groups": []string{"mcp"}}))
	if len(only.Groups) != 1 || only.Groups[0].ID != WorkerGroupMCP || len(only.Groups[0].Tools) != 4 {
		t.Fatalf("groups 过滤 mcp = %+v", only)
	}
	// ValidateRoleTooling 对客户端函数名只校验 key（mcp 合法、函数名运行期核对）
	_ = only
}
