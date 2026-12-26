package agent

import (
	"fmt"
	"sort"
	"strings"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

// proactiveToolset — 主动 worker 的工具集（fail-closed：只下发显式授权的函数 + 基础工具 + proactive_finish）。
type proactiveToolset struct {
	defs        []llm.ToolDefinition
	clientTools []ClientTool
	allowed     map[string][]string // server_name → 允许函数（非 nil 显式白名单；基础工具 nil=全放行）
}

// buildProactiveToolset 按 grant 构建主动 worker 工具面（不走 buildWorkerToolset 的缺省全量语义）。
// 规则：
//   - 仅显式写入 grant.Server 的函数 + 自动基础工具（datetime/calculator/raw_content）+ proactive_finish；
//   - MCP：grant 含 mcp 时下发元工具（list_tools/search_tools/describe_tool/call_tool/result_read_more），call_tool 对 pair 的校验由执行层 gate 完成；
//   - 客户端能力：仅 grant.Client 内函数；当前请求缺所需客户端函数则报错（不静默空跑）；
//   - ui / shell / expose_tools / record_memory / 管理工具永不进入下发面；顺序/字节稳定（重试一致）。
func buildProactiveToolset(grant *model.ProactiveGrant, clientTools []ClientTool, registry *tool.Registry) (*proactiveToolset, error) {
	if registry == nil {
		return nil, fmt.Errorf("proactive toolset: registry is nil (wiring bug)")
	}
	if grant == nil {
		grant = &model.ProactiveGrant{Version: model.ProactiveGrantVersion}
	}
	ts := &proactiveToolset{allowed: make(map[string][]string)}

	// —— 服务端工具：基础 + grant.Server ——
	serverSet := make(map[string]bool)
	for _, b := range tool.ProactiveBaseServerTools {
		if registry.Get(b) != nil {
			serverSet[b] = true
			ts.allowed[b] = nil // 基础工具全部函数安全
		}
	}
	for toolName, funcs := range grant.Server {
		if len(funcs) == 0 {
			continue
		}
		if registry.Get(toolName) == nil {
			return nil, fmt.Errorf("grant 引用的服务端工具 %q 未注册", toolName)
		}
		serverSet[toolName] = true
		ts.allowed[toolName] = append([]string(nil), funcs...)
	}
	serverNames := make([]string, 0, len(serverSet))
	for n := range serverSet {
		serverNames = append(serverNames, n)
	}
	sort.Strings(serverNames)

	// 过滤函数定义：grant 工具只保留授权函数（基础工具全量）。
	for _, name := range serverNames {
		defs := registry.GetLLMToolsFiltered([]string{name})
		for _, d := range defs {
			if allowed := ts.allowed[name]; allowed != nil {
				want := make(map[string]bool, len(allowed))
				for _, fn := range allowed {
					want[fn] = true
				}
				funcs := make([]llm.FuncDef, 0, len(d.Functions))
				for _, f := range d.Functions {
					if want[f.Name] {
						funcs = append(funcs, f)
					}
				}
				d.Functions = funcs
			}
			if len(d.Functions) > 0 {
				ts.defs = append(ts.defs, d)
			}
		}
	}

	// —— 客户端工具：grant.Client + MCP 元工具 ——
	wantClients := make(map[string]map[string]bool)
	for ns, funcs := range grant.Client {
		if len(funcs) == 0 {
			continue
		}
		wantClients[ns] = make(map[string]bool, len(funcs))
		for _, fn := range funcs {
			wantClients[ns][fn] = true
		}
	}
	if len(grant.MCP) > 0 {
		meta := map[string]bool{}
		for _, fn := range []string{"list_tools", "search_tools", "describe_tool", "call_tool", "result_read_more"} {
			meta[fn] = true
		}
		wantClients["mcp"] = meta
	}
	if len(wantClients) > 0 {
		if len(clientTools) == 0 {
			return nil, fmt.Errorf("任务需要 macOS 客户端能力，但当前未提供客户端工具")
		}
		// 校验所需客户端函数齐全
		have := make(map[string]map[string]bool)
		filtered := make([]ClientTool, 0)
		for _, ct := range clientTools {
			if want, ok := wantClients[ct.ServerName]; ok && want[ct.Name] {
				filtered = append(filtered, ct)
				if have[ct.ServerName] == nil {
					have[ct.ServerName] = make(map[string]bool)
				}
				have[ct.ServerName][ct.Name] = true
			}
		}
		var missing []string
		nsList := make([]string, 0, len(wantClients))
		for ns := range wantClients {
			nsList = append(nsList, ns)
		}
		sort.Strings(nsList)
		for _, ns := range nsList {
			for fn := range wantClients[ns] {
				// MCP 只硬性要求 call_tool（meta 工具随客户端提供；主循环只放行提供出来的）
				if ns == "mcp" && fn != "call_tool" {
					continue
				}
				if !have[ns][fn] {
					missing = append(missing, ns+"."+fn)
				}
			}
		}
		if len(missing) > 0 {
			sort.Strings(missing)
			return nil, fmt.Errorf("当前客户端缺少任务所需能力：%s", strings.Join(missing, "、"))
		}
		// 客户端白名单：显式列出授权函数（不留 nil 全放行）；mcp 仅列实际提供的元工具
		for _, ns := range nsList {
			funcs := make([]string, 0, len(wantClients[ns]))
			for fn := range wantClients[ns] {
				if ns == "mcp" && !have[ns][fn] {
					continue
				}
				funcs = append(funcs, fn)
			}
			sort.Strings(funcs)
			ts.allowed[ns] = funcs
		}
		sort.Slice(filtered, func(i, j int) bool {
			if filtered[i].ServerName != filtered[j].ServerName {
				return filtered[i].ServerName < filtered[j].ServerName
			}
			return filtered[i].Name < filtered[j].Name
		})
		ts.clientTools = filtered
		ts.defs = append(ts.defs, buildClientToolDefs(filtered, registry)...)
	}

	// —— 收尾工具：仅主动 worker 显式注入 ——
	finishDefs := registry.GetLLMToolsFiltered([]string{"proactive_finish"})
	ts.defs = append(ts.defs, finishDefs...)
	return ts, nil
}

// buildReflectionToolset reflection 顶层 worker 固定只读工具面（不按任意 grant 展开；顺序/字节稳定）。
func buildReflectionToolset(grant *model.ProactiveGrant, clientTools []ClientTool, registry *tool.Registry, maxResearchSubagents int) (*proactiveToolset, error) {
	if registry == nil {
		return nil, fmt.Errorf("reflection toolset: registry is nil (wiring bug)")
	}
	if grant == nil {
		grant = tool.ReflectionPresetGrant()
	}
	ts := &proactiveToolset{allowed: make(map[string][]string)}
	serverSet := make(map[string]bool)
	for _, b := range tool.ProactiveBaseServerTools {
		if registry.Get(b) != nil {
			serverSet[b] = true
			ts.allowed[b] = nil
		}
	}
	for _, name := range []string{"web", "unified_search"} {
		if registry.Get(name) == nil {
			continue
		}
		funcs := append([]string(nil), tool.ProactiveReflectionServerFuncs[name]...)
		sort.Strings(funcs)
		serverSet[name] = true
		ts.allowed[name] = funcs
	}
	historyFuncs := append([]string(nil), tool.ProactiveReflectionServerFuncs["proactive_history"]...)
	if registry.Get("proactive_history") == nil {
		return nil, fmt.Errorf("reflection toolset: proactive_history not registered")
	}
	sort.Strings(historyFuncs)
	serverSet["proactive_history"] = true
	ts.allowed["proactive_history"] = historyFuncs
	if maxResearchSubagents > 0 {
		if registry.Get("research") == nil {
			return nil, fmt.Errorf("reflection toolset: research not registered")
		}
		serverSet["research"] = true
		ts.allowed["research"] = []string{"run"}
	}
	serverNames := make([]string, 0, len(serverSet))
	for n := range serverSet {
		serverNames = append(serverNames, n)
	}
	sort.Strings(serverNames)
	for _, name := range serverNames {
		allowed := ts.allowed[name]
		for _, d := range registry.GetLLMToolsFiltered([]string{name}) {
			if allowed != nil {
				want := make(map[string]bool, len(allowed))
				for _, fn := range allowed {
					want[fn] = true
				}
				funcs := make([]llm.FuncDef, 0, len(d.Functions))
				for _, f := range d.Functions {
					if want[f.Name] {
						funcs = append(funcs, f)
					}
				}
				d.Functions = funcs
			}
			if len(d.Functions) > 0 {
				ts.defs = append(ts.defs, d)
			}
		}
	}
	// 客户端浏览器只读子集：只取固定白名单 ∩ grant；所需函数必须由当前客户端提供。
	allowedBrowser := make(map[string]bool, len(tool.ProactiveReflectionBrowserFuncs))
	for _, fn := range tool.ProactiveReflectionBrowserFuncs {
		allowedBrowser[fn] = true
	}
	var wanted []string
	seenWanted := make(map[string]bool)
	for _, fn := range grant.Client["browser"] {
		if allowedBrowser[fn] && !seenWanted[fn] {
			seenWanted[fn] = true
			wanted = append(wanted, fn)
		}
	}
	if len(wanted) > 0 {
		if len(clientTools) == 0 {
			return nil, fmt.Errorf("任务需要 macOS 客户端能力，但当前未提供客户端工具")
		}
		have := make(map[string]bool)
		filtered := make([]ClientTool, 0)
		for _, ct := range clientTools {
			if ct.ServerName == "browser" && seenWanted[ct.Name] {
				filtered = append(filtered, ct)
				have[ct.Name] = true
			}
		}
		wantedSorted := append([]string(nil), wanted...)
		sort.Strings(wantedSorted)
		var missing []string
		for _, fn := range wantedSorted {
			if !have[fn] {
				missing = append(missing, "browser."+fn)
			}
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf("当前客户端缺少任务所需能力：%s", strings.Join(missing, "、"))
		}
		ts.allowed["browser"] = wantedSorted
		sort.Slice(filtered, func(i, j int) bool { return filtered[i].Name < filtered[j].Name })
		ts.clientTools = filtered
		ts.defs = append(ts.defs, buildClientToolDefs(filtered, registry)...)
	}
	ts.defs = append(ts.defs, tool.ProactiveFinishReflectionDefinition())
	return ts, nil
}

// collectProactiveArtifacts 从本次 attempt 的成功工具日志提取真实写出的产出引用
// （document create/update、html create/patch；去重稳定排序；模型自报 id 不采信）。
func collectProactiveArtifacts(logs []ToolCallLog) []model.ProactiveArtifact {
	writes := collectWorkerWrites(logs)
	if len(writes) == 0 {
		return nil
	}
	seen := make(map[string]bool)
	var out []model.ProactiveArtifact
	for _, w := range writes {
		if w.Kind != workerWriteKindDocument && w.Kind != workerWriteKindHTML {
			continue
		}
		if w.Action != workerWriteActionCreated && w.Action != workerWriteActionUpdated {
			continue
		}
		key := w.Kind + "|" + w.ID
		if seen[key] || w.ID == "" {
			continue
		}
		seen[key] = true
		out = append(out, model.ProactiveArtifact{Type: w.Kind, ID: w.ID})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Type != out[j].Type {
			return out[i].Type < out[j].Type
		}
		return out[i].ID < out[j].ID
	})
	if len(out) == 0 {
		return nil
	}
	return out
}

// hasProactiveDurableWrite 本次 attempt 是否已有成功的 durable write（document create/update、html create/patch）。
func hasProactiveDurableWrite(logs []ToolCallLog) bool {
	for _, l := range logs {
		if l.Result == nil || !l.Result.Success {
			continue
		}
		switch l.Tool {
		case "document":
			if l.Function == "create_document" || l.Function == "update_document" {
				return true
			}
		case "html":
			if l.Function == "create" || l.Function == "patch" {
				return true
			}
		}
	}
	return false
}

// isProactiveDurableCall 调用是否属于 durable write 类（用于「已发出」断流保险判定）。
func isProactiveDurableCall(toolName, funcName string) bool {
	switch toolName {
	case "document":
		return funcName == "create_document" || funcName == "update_document"
	case "html":
		return funcName == "create" || funcName == "patch"
	case "fs":
		return funcName == "write" || funcName == "edit"
	}
	return false
}
