package tool

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"xhan-helper/internal/model"
)

func policyTestRegistry() *Registry {
	reg := NewRegistry()
	reg.Register(&DocumentTool{})
	reg.Register(&HTMLArtifactTool{})
	reg.Register(&WebTool{})
	reg.Register(&ImageTool{})
	reg.Register(&UnifiedSearchTool{})
	reg.Register(&MessageSearchTool{})
	reg.Register(&GetSummaryTool{})
	reg.Register(&ProfileTool{})
	reg.Register(&EventTool{})
	reg.Register(&BookkeepingTool{})
	reg.Register(&DatetimeTool{})
	reg.Register(&CalculatorTool{})
	return reg
}

func TestProactivePolicy_ClassifiesAllWorkerGroupFuncs(t *testing.T) {
	// 当前全部 worker 组工具函数（与各工具 Functions() 对齐）：每个必须归入默认允许 / 硬禁，不得 unknown。
	known := map[string][]string{
		"document":       {"create_document", "get_document", "list_annotations", "reply_annotation", "update_document", "query_documents", "list_documents", "list_tags", "delete_document", "push_card"},
		"html":           {"create", "list", "get", "patch", "list_tags", "delete", "push_card"},
		"web":            {"search", "fetch"},
		"image":          {"list_images", "search_images"},
		"unified_search": {"semantic_search", "keyword_search"},
		"message_search": {"search_by_time", "count_messages", "get_by_ids", "search_by_range"},
		"get_summary":    {"get_summary", "query_by_time"},
		"profile":        {"get"},
		"event":          {"list", "get", "search", "enable", "disable", "update", "delete", "merge"},
		"bookkeeping":    {"create_bill", "update_bill", "batch_update_bills", "cancel_bill", "query_bills", "get_bill_by_id", "get_monthly_stats", "get_category_stats", "get_category_options", "get_owner_options", "push_card"},
	}
	for toolName, funcs := range known {
		for _, fn := range funcs {
			if c := ClassifyProactiveServerFunc(toolName, fn); c == ProactivePolicyUnknown {
				t.Errorf("%s.%s 未分类（必须归入默认允许或硬禁）", toolName, fn)
			}
		}
	}
	// 明确检查几个关键分类
	for _, tc := range []struct {
		tool, fn string
		want     ProactivePolicyClass
	}{
		{"document", "create_document", ProactivePolicyAllowed},
		{"document", "update_document", ProactivePolicyAllowed},
		{"document", "delete_document", ProactivePolicyForbidden},
		{"document", "reply_annotation", ProactivePolicyForbidden},
		{"document", "push_card", ProactivePolicyForbidden},
		{"html", "create", ProactivePolicyAllowed},
		{"html", "delete", ProactivePolicyForbidden},
		{"bookkeeping", "query_bills", ProactivePolicyAllowed},
		{"bookkeeping", "create_bill", ProactivePolicyForbidden},
		{"bookkeeping", "push_card", ProactivePolicyForbidden},
		{"event", "list", ProactivePolicyAllowed},
		{"event", "enable", ProactivePolicyForbidden},
		{"event", "merge", ProactivePolicyForbidden},
		{"record_memory", "record_memory", ProactivePolicyForbidden},
		{"ui", "ask_user", ProactivePolicyForbidden},
		{"shell", "run", ProactivePolicyForbidden},
		{"task", "run", ProactivePolicyForbidden},
		{"unknown_tool", "x", ProactivePolicyUnknown},
	} {
		if got := ClassifyProactiveServerFunc(tc.tool, tc.fn); got != tc.want {
			t.Errorf("Classify(%s.%s)=%v want %v", tc.tool, tc.fn, got, tc.want)
		}
	}
	// InitTools 层回归护栏：已注册工具的所有函数都必须在策略里有归属（新工具漏分类会在此失败）。
	reg := policyTestRegistry()
	for _, name := range reg.VisibleToolNames() {
		tl := reg.Get(name)
		for _, f := range tl.Functions() {
			if ClassifyProactiveServerFunc(name, f.Name) == ProactivePolicyUnknown {
				t.Errorf("registry 工具 %s.%s 未分类（fail-closed：必须显式评审加入允许或硬禁）", name, f.Name)
			}
		}
	}
}

func TestParseProactiveGrant_ValidNormalize(t *testing.T) {
	reg := policyTestRegistry()
	raw := json.RawMessage(`{
		"version": 1,
		"server": {"document": ["update_document","get_document","get_document"]},
		"mcp": [
			{"server":"mi-fitness","tools":["get_health_context","sync_recent","sync_recent"]},
			{"server":"mi-fitness","tools":["hashrate_latest"]},
			{"server":"weather","tools":["forecast"]}
		],
		"client": {"fs": ["read","glob","read"], "browser": ["agent_browser_open"]}
	}`)
	clientTools := map[string]map[string]bool{
		"fs":      {"read": true, "glob": true},
		"browser": {"agent_browser_open": true},
	}
	mcpCatalog := map[string]map[string]bool{
		"mi-fitness": {"get_health_context": true, "sync_recent": true, "hashrate_latest": true},
		"weather":    {"forecast": true},
	}
	g, err := ParseAndValidateProactiveGrant(raw, reg, clientTools, mcpCatalog)
	if err != nil {
		t.Fatalf("valid grant rejected: %v", err)
	}
	if got := strings.Join(g.Server["document"], ","); got != "get_document,update_document" {
		t.Errorf("server funcs not sorted/deduped: %s", got)
	}
	if len(g.MCP) != 2 || g.MCP[0].Server != "mi-fitness" || len(g.MCP[0].Tools) != 3 ||
		g.MCP[0].Tools[0] != "get_health_context" || g.MCP[0].Tools[1] != "hashrate_latest" {
		t.Errorf("mcp not merged/sorted: %+v", g.MCP)
	}
	if !g.RequiresClient() {
		t.Error("grant with mcp/client should require client")
	}
	// 全空 grant 合法且不需要客户端
	g2, err := ParseAndValidateProactiveGrant(json.RawMessage(`{"version":1}`), reg, nil, nil)
	if err != nil {
		t.Fatalf("empty grant should be valid: %v", err)
	}
	if g2.RequiresClient() {
		t.Error("empty grant should not require client")
	}
}

func TestParseProactiveGrant_Rejects(t *testing.T) {
	reg := policyTestRegistry()
	clientTools := map[string]map[string]bool{"fs": {"read": true}}
	mcpCatalog := map[string]map[string]bool{"mi-fitness": {"sync_recent": true}}
	cases := []struct {
		name string
		raw  string
		sub  string
	}{
		{"空 grant", ``, "必填"},
		{"缺 version", `{"server":{"document":["get_document"]}}`, "version"},
		{"错 version", `{"version":2}`, "version"},
		{"未知字段", `{"version":1,"server":{"document":["get_document"]},"extra":1}`, "格式"},
		{"未知 server 工具", `{"version":1,"server":{"nope":["x"]}}`, "不存在"},
		{"未知函数", `{"version":1,"server":{"document":["nope"]}}`, "不存在"},
		{"硬禁函数", `{"version":1,"server":{"document":["delete_document"]}}`, "不允许"},
		{"空函数数组", `{"version":1,"server":{"document":[]}}`, "不能为空"},
		{"MCP 空 tools", `{"version":1,"mcp":[{"server":"mi-fitness","tools":[]}]}`, "不能为空"},
		{"MCP 服务不存在", `{"version":1,"mcp":[{"server":"nope","tools":["x"]}]}`, "不在当前可用目录"},
		{"MCP 工具不存在", `{"version":1,"mcp":[{"server":"mi-fitness","tools":["nope"]}]}`, "不在当前目录"},
		{"client 命名空间未知", `{"version":1,"client":{"ui":["ask_user"]}}`, "不可授权"},
		{"client 空命名空间", `{"version":1,"client":{"fs":[]}}`, "不能为空"},
		{"client 函数不在静态白名单", `{"version":1,"client":{"fs":["delete"]}}`, "不在可授权清单"},
		{"client 函数当前客户端没有", `{"version":1,"client":{"fs":["write"]}}`, "未提供能力"},
	}
	for _, tc := range cases {
		var raw json.RawMessage
		if tc.raw != "" {
			raw = json.RawMessage(tc.raw)
		}
		_, err := ParseAndValidateProactiveGrant(raw, reg, clientTools, mcpCatalog)
		if err == nil {
			t.Errorf("%s: should be rejected", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.sub) {
			t.Errorf("%s: err=%q want contains %q", tc.name, err.Error(), tc.sub)
		}
	}
	// MCP 空目录（老客户端无 catalog）
	if _, err := ParseAndValidateProactiveGrant(json.RawMessage(`{"version":1,"mcp":[{"server":"mi-fitness","tools":["sync_recent"]}]}`), reg, clientTools, nil); err == nil {
		t.Error("missing mcp_catalog should reject mcp grant")
	}
}

func TestProactiveGrantAllowsCall(t *testing.T) {
	g := &model.ProactiveGrant{
		Version: 1,
		Server:  map[string][]string{"document": {"get_document", "create_document"}},
		MCP:     []model.ProactiveMCPGrant{{Server: "mi-fitness", Tools: []string{"sync_recent"}}},
		Client:  map[string][]string{"fs": {"read"}, "browser": {"agent_browser_open"}},
	}
	cases := []struct {
		name      string
		tool      string
		fn        string
		args      string
		allowed   bool
		grantable bool
	}{
		{"base datetime", "datetime", "get_current_time", `{}`, true, false},
		{"server allowed", "document", "create_document", `{}`, true, false},
		{"server not in grant (grantable)", "document", "update_document", `{}`, false, true},
		{"server forbidden", "document", "delete_document", `{}`, false, false},
		{"record_memory forbidden", "record_memory", "record_memory", `{}`, false, false},
		{"task forbidden", "task", "run", `{}`, false, false},
		{"unknown tool", "nope", "x", `{}`, false, false},
		{"mcp meta allowed", "mcp", "list_tools", `{}`, true, false},
		{"mcp call allowed pair", "mcp", "call_tool", `{"server":"mi-fitness","tool":"sync_recent"}`, true, false},
		{"mcp call denied pair grantable", "mcp", "call_tool", `{"server":"mi-fitness","tool":"write_health"}`, false, true},
		{"mcp call malformed args not grantable", "mcp", "call_tool", `{bad`, false, false},
		{"client fs allowed", "fs", "read", `{}`, true, false},
		{"client fs write denied grantable", "fs", "write", `{}`, false, true},
		{"client browser allowed", "browser", "agent_browser_open", `{"url":"https://x"}`, true, false},
		{"client browser shell unknown denied", "shell", "run", `{}`, false, false},
	}
	for _, tc := range cases {
		ok, ref := ProactiveGrantAllowsCall(g, tc.tool, tc.fn, json.RawMessage(tc.args))
		if ok != tc.allowed {
			t.Errorf("%s: allowed=%v want %v", tc.name, ok, tc.allowed)
		}
		if !ok && ref.Grantable != tc.grantable {
			t.Errorf("%s: grantable=%v want %v", tc.name, ref.Grantable, tc.grantable)
		}
	}
	// 无 mcp 授权时 meta 工具也拒绝
	gNoMCP := &model.ProactiveGrant{}
	if ok, _ := ProactiveGrantAllowsCall(gNoMCP, "mcp", "list_tools", nil); ok {
		t.Error("mcp meta without mcp grant should be denied")
	}
	// call_tool 拒绝的 refusal 带 server/tool 描述
	_, ref := ProactiveGrantAllowsCall(g, "mcp", "call_tool", json.RawMessage(`{"server":"mi-fitness","tool":"write_health"}`))
	if ref.Server != "mi-fitness" || ref.MCPTool != "write_health" || ref.Display() != "mcp: mi-fitness / write_health" {
		t.Errorf("refusal incomplete: %+v display=%s", ref, ref.Display())
	}
	// 拒绝列表去重稳定排序辅助（grantable 可聚合）
	refs := []model.ProactiveRefusal{
		{Server: "b", MCPTool: "y", Grantable: true},
		{Server: "a", MCPTool: "x", Grantable: true},
		{Tool: "document", Function: "delete_document", Grantable: false},
	}
	var grantable []string
	for _, r := range refs {
		if r.Grantable {
			grantable = append(grantable, r.Display())
		}
	}
	sort.Strings(grantable)
	if strings.Join(grantable, "|") != "mcp: a / x|mcp: b / y" {
		t.Errorf("grantable list = %v", grantable)
	}
}

func TestValidateProactiveClientToolsForRun(t *testing.T) {
	g := &model.ProactiveGrant{
		Version: 1,
		MCP:     []model.ProactiveMCPGrant{{Server: "mi-fitness", Tools: []string{"sync_recent"}}},
		Client:  map[string][]string{"fs": {"read", "write"}},
	}
	avail := map[string]map[string]bool{"fs": {"read": true, "write": true}, "mcp": {"call_tool": true}}
	if err := ValidateProactiveClientToolsForRun(g, avail); err != nil {
		t.Fatalf("complete tools should pass: %v", err)
	}
	// 缺 client 函数
	avail["fs"]["write"] = false
	if err := ValidateProactiveClientToolsForRun(g, avail); err == nil || !strings.Contains(err.Error(), "fs.write") {
		t.Errorf("missing fs.write should error, got %v", err)
	}
	// 缺 mcp.call_tool（fs 齐全）
	avail["fs"]["write"] = true
	delete(avail, "mcp")
	if err := ValidateProactiveClientToolsForRun(g, avail); err == nil || !strings.Contains(err.Error(), "mcp.call_tool") {
		t.Errorf("missing mcp.call_tool should error, got %v", err)
	}
	// 纯服务端 grant 不需要客户端工具
	if err := ValidateProactiveClientToolsForRun(&model.ProactiveGrant{Version: 1}, nil); err != nil {
		t.Errorf("server-only grant should pass: %v", err)
	}
}
