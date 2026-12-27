package tool

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"xhan-helper/internal/model"
)

// 主动任务（proactive）权限策略单一事实源：
//   - 默认允许（P3 可授权白名单）只是「可写进 grant 的候选」，不自动注入工具面；
//   - 硬禁（任何 grant 都不行）；未分类的新工具/新函数默认不可用（fail-closed）。
// 工具集合变更后必须更新下面两张表；TestProactivePolicy_ClassifiesAllWorkerFuncs 会守门。

// ProactiveBaseServerTools — 自动随主动 worker 带上的基础工具（不写入 grant）。
var ProactiveBaseServerTools = []string{"datetime", "calculator", "raw_content"}

// ProactiveDefaultAllowedServerFuncs — P3 默认允许（可授权）的函数。
var ProactiveDefaultAllowedServerFuncs = map[string][]string{
	"document":       {"get_document", "list_documents", "query_documents", "create_document", "update_document", "list_annotations"},
	"html":           {"create", "list", "get", "patch"},
	"web":            {"search", "fetch"},
	"image":          {"list_images", "search_images"},
	"unified_search": {"semantic_search", "keyword_search"},
	"message_search": {"search_by_time", "count_messages", "get_by_ids", "search_by_range"},
	"get_summary":    {"get_summary", "query_by_time"},
	"profile":        {"get"},
	"event":          {"list", "get", "search"},
	"bookkeeping":    {"query_bills", "get_bill_by_id", "get_monthly_stats", "get_category_stats", "get_category_options", "get_owner_options"},
}

// proactiveForbiddenTools — 整个工具所有函数硬禁。
var proactiveForbiddenTools = map[string]bool{
	"record_memory":    true,
	"record_person":    true,
	"person":           true,
	"ui":               true,
	"shell":            true,
	"task":             true,
	"worker_role":      true,
	"plan":             true,
	"agent":            true,
	"reminder":         true,
	"image_gen":        true,
	"proactive":        true,
	"proactive_finish": true,
	"expose_tools":     true,
}

// proactiveForbiddenServerFuncs — 工具级部分函数硬禁（含与其他 P3 函数同工具的破坏性函数）。
var proactiveForbiddenServerFuncs = map[string]map[string]bool{
	"document": {
		"delete_document": true, "reply_annotation": true, "push_card": true, "list_tags": true,
	},
	"html": {
		"delete": true, "push_card": true, "list_tags": true,
	},
	"event": {
		"enable": true, "disable": true, "update": true, "delete": true, "merge": true,
	},
	"bookkeeping": {
		"create_bill": true, "update_bill": true, "batch_update_bills": true, "cancel_bill": true, "push_card": true,
	},
	"record_memory": {"record_memory": true, "push_card": true},
}

// ProactiveClientAllowlist — 客户端可授权命名空间 → 函数白名单（静态）。
var ProactiveClientAllowlist = map[string][]string{
	"fs": {"glob", "grep", "read", "write", "edit"},
	"browser": {
		"agent_browser_open", "agent_browser_close", "agent_browser_close_tab", "agent_browser_list_tabs",
		"agent_browser_switch_tab", "agent_browser_read", "agent_browser_snapshot", "agent_browser_get_text",
		"agent_browser_get_value", "agent_browser_get_url", "agent_browser_get_title", "agent_browser_click",
		"agent_browser_click_text", "agent_browser_fill", "agent_browser_type", "agent_browser_press",
		"agent_browser_select", "agent_browser_check", "agent_browser_uncheck", "agent_browser_scroll",
		"agent_browser_wait_for_load", "agent_browser_wait_for_selector", "agent_browser_go_back",
		"agent_browser_go_forward", "agent_browser_get_media_sources", "agent_browser_download",
	},
}

// ProactivePolicyClass — 函数分类。
type ProactivePolicyClass int

const (
	ProactivePolicyUnknown ProactivePolicyClass = iota
	ProactivePolicyAllowed
	ProactivePolicyForbidden
	ProactivePolicyReflectionOnly
)

// ClassifyProactiveServerFunc 将服务端工具函数归类为默认允许 / 硬禁 / 未知（fail-closed）。
func ClassifyProactiveServerFunc(toolName, funcName string) ProactivePolicyClass {
	for _, b := range ProactiveBaseServerTools {
		if toolName == b {
			return ProactivePolicyAllowed
		}
	}
	if proactiveForbiddenTools[toolName] {
		return ProactivePolicyForbidden
	}
	if proactiveReflectionOnlyFuncs[toolName][funcName] {
		return ProactivePolicyReflectionOnly
	}
	if proactiveForbiddenServerFuncs[toolName][funcName] {
		return ProactivePolicyForbidden
	}
	for _, fn := range ProactiveDefaultAllowedServerFuncs[toolName] {
		if fn == funcName {
			return ProactivePolicyAllowed
		}
	}
	return ProactivePolicyUnknown
}

// ProactiveReflectionBrowserFuncs — reflection 顶层 worker 的浏览器只读白名单（含 open/close；不含 list_tabs/get_value/交互写）。
var ProactiveReflectionBrowserFuncs = []string{
	"agent_browser_open", "agent_browser_close_tab", "agent_browser_close", "agent_browser_read",
	"agent_browser_snapshot", "agent_browser_get_text", "agent_browser_get_url", "agent_browser_get_title",
	"agent_browser_scroll", "agent_browser_wait_for_load", "agent_browser_wait_for_selector",
}

// ProactiveReflectionServerFuncs — reflection 顶层 worker 的额外服务端工具白名单（固定只读 + research）。
var ProactiveReflectionServerFuncs = map[string][]string{
	"web":               {"search", "fetch"},
	"unified_search":    {"semantic_search", "keyword_search"},
	"proactive_history": {"list_deliveries", "get_delivery"},
	"research":          {"run"},
}

// proactiveReflectionOnlyFuncs — 仅 reflection 工具面可见、普通任务 grant 不可授权的函数。
var proactiveReflectionOnlyFuncs = map[string]map[string]bool{
	"proactive_history": {"list_deliveries": true, "get_delivery": true},
	"research":          {"run": true},
}

// ReflectionPresetGrant 返回隐藏 reflection 任务的固定只读 grant。
func ReflectionPresetGrant() *model.ProactiveGrant {
	return &model.ProactiveGrant{
		Version: model.ProactiveGrantVersion,
		Server: map[string][]string{
			"web":            {"fetch", "search"},
			"unified_search": {"keyword_search", "semantic_search"},
		},
		MCP: []model.ProactiveMCPGrant{},
		Client: map[string][]string{
			"browser": append([]string(nil), ProactiveReflectionBrowserFuncs...),
		},
	}
}

// ReflectionPresetGrantJSON 返回规范化后的固定 grant JSON。
func ReflectionPresetGrantJSON() (string, error) {
	g := ReflectionPresetGrant()
	sort.Strings(g.Client["browser"])
	return NormalizeGrantJSON(g)
}

// ReflectionAllowsCall reflection 顶层执行层硬门（独立于普通任务 ProactiveGrantAllowsCall）。
func ReflectionAllowsCall(toolName, funcName string, args json.RawMessage) (bool, model.ProactiveRefusal) {
	for _, b := range ProactiveBaseServerTools {
		if toolName == b {
			return true, model.ProactiveRefusal{}
		}
	}
	if funcs, ok := ProactiveReflectionServerFuncs[toolName]; ok {
		for _, fn := range funcs {
			if fn == funcName {
				return true, model.ProactiveRefusal{}
			}
		}
		return false, model.ProactiveRefusal{Tool: toolName, Function: funcName, Grantable: false}
	}
	if toolName == "browser" {
		allowedFunc := false
		for _, fn := range ProactiveReflectionBrowserFuncs {
			if fn == funcName {
				allowedFunc = true
				break
			}
		}
		if !allowedFunc {
			return false, model.ProactiveRefusal{Tool: toolName, Function: funcName, Grantable: false}
		}
		if funcName == "agent_browser_open" {
			trimmed := bytes.TrimSpace(args)
			if len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
				var a map[string]any
				if err := json.Unmarshal(trimmed, &a); err != nil {
					return false, model.ProactiveRefusal{Tool: toolName, Function: funcName, Grantable: false}
				}
				if v, ok := a["background"]; ok {
					b, ok := v.(bool)
					if !ok || !b {
						return false, model.ProactiveRefusal{Tool: toolName, Function: funcName, Grantable: false}
					}
				}
			}
		}
		return true, model.ProactiveRefusal{}
	}
	return false, model.ProactiveRefusal{Tool: toolName, Function: funcName, Grantable: false}
}

// ProactiveDefaultAllowedCopy 返回默认允许函数表的深拷贝（capabilities 输出用，避免调用方改到全局表）。
func ProactiveDefaultAllowedCopy() map[string][]string {
	out := make(map[string][]string, len(ProactiveDefaultAllowedServerFuncs))
	for k, v := range ProactiveDefaultAllowedServerFuncs {
		out[k] = append([]string(nil), v...)
	}
	return out
}

// ParseAndValidateProactiveGrant 解析 + 规范化 + 校验 grant。
// clientTools: 当前 /api/chat 或 execute 请求上报的客户端工具（server→func 集合）；
// mcpCatalog: 当前请求上报的 MCP 目录（server→tool 集合，仅 enabled && ready && 已缓存）；nil/空表示旧客户端未上报。
func ParseAndValidateProactiveGrant(raw json.RawMessage, registry *Registry, clientTools map[string]map[string]bool, mcpCatalog map[string]map[string]bool) (*model.ProactiveGrant, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, fmt.Errorf("grant 必填（即使不需要额外权限也要传 {\"version\":1}）")
	}
	var g model.ProactiveGrant
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&g); err != nil {
		return nil, fmt.Errorf("grant 格式错误：%v", err)
	}
	if g.Version != model.ProactiveGrantVersion {
		return nil, fmt.Errorf("grant.version 必须为 %d（当前 %d）", model.ProactiveGrantVersion, g.Version)
	}
	// —— server ——
	if g.Server != nil {
		out := make(map[string][]string, len(g.Server))
		for toolName, funcs := range g.Server {
			if !validToolName(toolName) {
				return nil, fmt.Errorf("grant.server 含非法工具 %q", toolName)
			}
			if len(funcs) == 0 {
				return nil, fmt.Errorf("grant.server[%s] 函数列表不能为空（不需要该工具请整项省略）", toolName)
			}
			if registry == nil || registry.Get(toolName) == nil {
				return nil, fmt.Errorf("grant.server 工具 %q 不存在或未启用", toolName)
			}
			defined := make(map[string]bool)
			for _, f := range registry.Get(toolName).Functions() {
				defined[f.Name] = true
			}
			set := make(map[string]bool, len(funcs))
			var list []string
			for _, fn := range funcs {
				if !defined[fn] {
					return nil, fmt.Errorf("grant.server[%s] 函数 %q 不存在", toolName, fn)
				}
				if !proactiveFnInDefaultAllowed(toolName, fn) {
					return nil, fmt.Errorf("grant.server[%s] 函数 %q 不允许用于主动任务（硬禁或未分类）", toolName, fn)
				}
				if !set[fn] {
					set[fn] = true
					list = append(list, fn)
				}
			}
			sort.Strings(list)
			out[toolName] = list
		}
		g.Server = out
	}
	// —— mcp ——
	if len(g.MCP) > 0 {
		merged := make(map[string]map[string]bool)
		for _, entry := range g.MCP {
			server := strings.TrimSpace(entry.Server)
			if server == "" {
				return nil, fmt.Errorf("grant.mcp 的 server 不能为空")
			}
			if len(entry.Tools) == 0 {
				return nil, fmt.Errorf("grant.mcp[%s].tools 不能为空（不需要该服务请整项省略）", server)
			}
			if len(mcpCatalog) == 0 {
				return nil, fmt.Errorf("当前客户端未上报 MCP 目录（mcp_catalog），无法授权 MCP 服务 %q；请使用新版 Mac 客户端并确认服务已连接", server)
			}
			serverTools, ok := mcpCatalog[server]
			if !ok || len(serverTools) == 0 {
				return nil, fmt.Errorf("MCP 服务 %q 不在当前可用目录中（未启用、未就绪或尚未缓存工具列表）", server)
			}
			for _, t := range entry.Tools {
				if !serverTools[t] {
					return nil, fmt.Errorf("MCP 工具 %s/%s 不在当前目录中", server, t)
				}
				if merged[server] == nil {
					merged[server] = make(map[string]bool)
				}
				merged[server][t] = true
			}
		}
		g.MCP = make([]model.ProactiveMCPGrant, 0, len(merged))
		for server, set := range merged {
			var tools []string
			for t := range set {
				tools = append(tools, t)
			}
			sort.Strings(tools)
			g.MCP = append(g.MCP, model.ProactiveMCPGrant{Server: server, Tools: tools})
		}
		sort.Slice(g.MCP, func(i, j int) bool { return g.MCP[i].Server < g.MCP[j].Server })
	}
	// —— client ——
	if g.Client != nil {
		out := make(map[string][]string, len(g.Client))
		for ns, funcs := range g.Client {
			allow, ok := ProactiveClientAllowlist[ns]
			if !ok {
				return nil, fmt.Errorf("grant.client 命名空间 %q 不可授权（可选：fs / browser）", ns)
			}
			if len(funcs) == 0 {
				return nil, fmt.Errorf("grant.client[%s] 函数列表不能为空（不需要该能力请整项省略）", ns)
			}
			allowSet := make(map[string]bool, len(allow))
			for _, f := range allow {
				allowSet[f] = true
			}
			set := make(map[string]bool, len(funcs))
			var list []string
			for _, fn := range funcs {
				if !allowSet[fn] {
					return nil, fmt.Errorf("grant.client[%s] 函数 %q 不在可授权清单中", ns, fn)
				}
				if clientTools == nil || !clientTools[ns][fn] {
					return nil, fmt.Errorf("当前客户端未提供能力 %s.%s，无法授权", ns, fn)
				}
				if !set[fn] {
					set[fn] = true
					list = append(list, fn)
				}
			}
			sort.Strings(list)
			out[ns] = list
		}
		g.Client = out
	}
	if g.Server == nil {
		g.Server = map[string][]string{}
	}
	if g.Client == nil {
		g.Client = map[string][]string{}
	}
	if g.MCP == nil {
		g.MCP = []model.ProactiveMCPGrant{}
	}
	return &g, nil
}

func validToolName(s string) bool {
	return s != "" && !strings.Contains(s, "__")
}

func proactiveFnInDefaultAllowed(toolName, fn string) bool {
	for _, f := range ProactiveDefaultAllowedServerFuncs[toolName] {
		if f == fn {
			return true
		}
	}
	return false
}

// ProactiveGrantAllowsCall 判定主动 worker 的一次工具调用是否被 grant 放行（第二道 / 服务端分派前）。
// 返回 refusal 供权限申请清单汇聚（grantable=可授权项）。
func ProactiveGrantAllowsCall(g *model.ProactiveGrant, toolName, funcName string, args json.RawMessage) (bool, model.ProactiveRefusal) {
	if g == nil {
		g = &model.ProactiveGrant{}
	}
	// 基础工具自动允许
	for _, b := range ProactiveBaseServerTools {
		if toolName == b {
			return true, model.ProactiveRefusal{}
		}
	}
	if toolName == "mcp" {
		if len(g.MCP) == 0 {
			return false, model.ProactiveRefusal{Tool: "mcp", Function: funcName, Grantable: true}
		}
		switch funcName {
		case "list_tools", "search_tools", "describe_tool", "result_read_more":
			return true, model.ProactiveRefusal{}
		case "call_tool":
			var a struct {
				Server string `json:"server"`
				Tool   string `json:"tool"`
			}
			if err := json.Unmarshal(args, &a); err != nil || strings.TrimSpace(a.Server) == "" || strings.TrimSpace(a.Tool) == "" {
				return false, model.ProactiveRefusal{Tool: "mcp", Function: funcName, Grantable: false}
			}
			for _, m := range g.MCP {
				if m.Server != a.Server {
					continue
				}
				for _, t := range m.Tools {
					if t == a.Tool {
						return true, model.ProactiveRefusal{}
					}
				}
			}
			return false, model.ProactiveRefusal{Server: a.Server, MCPTool: a.Tool, Grantable: true}
		default:
			return false, model.ProactiveRefusal{Tool: "mcp", Function: funcName, Grantable: false}
		}
	}
	if _, ok := ProactiveClientAllowlist[toolName]; ok {
		for _, fn := range g.Client[toolName] {
			if fn == funcName {
				return true, model.ProactiveRefusal{}
			}
		}
		staticOK := false
		for _, fn := range ProactiveClientAllowlist[toolName] {
			if fn == funcName {
				staticOK = true
				break
			}
		}
		return false, model.ProactiveRefusal{Tool: toolName, Function: funcName, Grantable: staticOK}
	}
	if proactiveForbiddenTools[toolName] || proactiveForbiddenServerFuncs[toolName][funcName] {
		return false, model.ProactiveRefusal{Tool: toolName, Function: funcName, Grantable: false}
	}
	if proactiveFnInDefaultAllowed(toolName, funcName) {
		for _, fn := range g.Server[toolName] {
			if fn == funcName {
				return true, model.ProactiveRefusal{}
			}
		}
		return false, model.ProactiveRefusal{Tool: toolName, Function: funcName, Grantable: true}
	}
	return false, model.ProactiveRefusal{Tool: toolName, Function: funcName, Grantable: false}
}

// ProactiveGrantAllowsToolCall — flatName 形状（如 "mcp__call_tool" / "fs__read"）的便捷版本。
func ProactiveGrantAllowsToolCall(g *model.ProactiveGrant, flatName string, args json.RawMessage) (bool, model.ProactiveRefusal) {
	parts := strings.SplitN(flatName, "__", 2)
	if len(parts) != 2 {
		return false, model.ProactiveRefusal{Tool: flatName, Grantable: false}
	}
	return ProactiveGrantAllowsCall(g, parts[0], parts[1], args)
}

// ProactiveRequiredClientFuncs 返回 run 的 grant 所需的客户端函数（含 MCP 的 call_tool）。
func ProactiveRequiredClientFuncs(g *model.ProactiveGrant) map[string][]string {
	need := make(map[string][]string)
	for ns, funcs := range g.Client {
		need[ns] = append([]string(nil), funcs...)
	}
	if len(g.MCP) > 0 {
		need["mcp"] = append(need["mcp"], "call_tool")
	}
	return need
}

// ValidateProactiveClientToolsForRun 校验 execute/claim 前 body 的 client_tools 是否覆盖 grant 所需客户端函数。
func ValidateProactiveClientToolsForRun(g *model.ProactiveGrant, available map[string]map[string]bool) error {
	need := ProactiveRequiredClientFuncs(g)
	nsList := make([]string, 0, len(need))
	for ns := range need {
		nsList = append(nsList, ns)
	}
	sort.Strings(nsList)
	var missing []string
	for _, ns := range nsList {
		for _, fn := range need[ns] {
			if !available[ns][fn] {
				missing = append(missing, ns+"."+fn)
			}
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return fmt.Errorf("当前客户端未提供任务所需能力：%s（请更新/打开 Mac 客户端并重试）", strings.Join(missing, "、"))
	}
	return nil
}

// ProactiveClientToolsMap 将 tool.ClientToolInfo / ClientTool 形状压成 server→func→bool。
func ClientToolInfoMap(tools []ClientToolInfo) map[string]map[string]bool {
	if len(tools) == 0 {
		return nil
	}
	out := make(map[string]map[string]bool)
	for _, ct := range tools {
		if out[ct.ServerName] == nil {
			out[ct.ServerName] = make(map[string]bool)
		}
		out[ct.ServerName][ct.Name] = true
	}
	return out
}

// NormalizeGrantJSON 规范化 grant 的 JSON（存库用）。
func NormalizeGrantJSON(g *model.ProactiveGrant) (string, error) {
	if g == nil {
		g = &model.ProactiveGrant{Version: model.ProactiveGrantVersion}
	}
	if g.Server == nil {
		g.Server = map[string][]string{}
	}
	if g.Client == nil {
		g.Client = map[string][]string{}
	}
	if g.MCP == nil {
		g.MCP = []model.ProactiveMCPGrant{}
	}
	b, err := json.Marshal(g)
	if err != nil {
		return "", err
	}
	return string(b), nil
}
