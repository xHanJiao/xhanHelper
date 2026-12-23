package tool

import (
	"fmt"
	"strings"
)

// ValidateAll 依次执行启动校验：NativeFC / ReadOnlyFuncs / Catalog（含 worker 组元数据）/ 主循环部分白名单。
// 在 Register 完成后调用；晚注册工具后需再次调用（见 appinit.InitAgents）。
func (r *Registry) ValidateAll() {
	r.ValidateNativeFC()
	r.ValidateReadOnlyFuncs()
	r.ValidateCatalog()
	r.ValidateMainLoopPartialFuncs()
}

// ValidateCatalog 校验所有已注册工具（含 hidden，expose_tools 除外）：
// 1) 必须实现 CatalogProvider（否则能力目录/worker 工具集看不到其定制信息，新增工具忘写即 panic）
// 2) ShortDesc 非空；Funcs 中每个函数名必须存在于 Functions()（防拼写错误）
// 3) Groups 中每个组名必须是已知 worker 组且不重复
// 4) worker 组元数据表（validateWorkerGroupMetas）互相一致。
// 在 Register 完成后调用。
func (r *Registry) ValidateCatalog() {
	validGroups := make(map[string]bool, len(WorkerGroupOrder))
	for _, g := range WorkerGroupOrder {
		validGroups[g] = true
	}
	for name, t := range r.tools {
		if name == "expose_tools" {
			continue
		}
		provider, ok := t.(CatalogProvider)
		if !ok {
			panic(fmt.Sprintf("[tool] tool %q must implement CatalogProvider (tool catalog requires custom short description)", name))
		}
		entry, _ := provider.Catalog()
		if strings.TrimSpace(entry.ShortDesc) == "" {
			panic(fmt.Sprintf("[tool] tool %q Catalog().ShortDesc is empty", name))
		}
		defined := make(map[string]bool)
		for _, fn := range t.Functions() {
			defined[fn.Name] = true
		}
		for _, fnName := range entry.Funcs {
			if !defined[fnName] {
				panic(fmt.Sprintf("[tool] tool %q Catalog().Funcs references undefined function: %s (must match Functions())", name, fnName))
			}
		}
		seenGroups := make(map[string]bool, len(entry.Groups))
		for _, g := range entry.Groups {
			if !validGroups[g] {
				panic(fmt.Sprintf("[tool] tool %q Catalog().Groups contains unknown worker group %q (allowed: %s)", name, g, strings.Join(WorkerGroupOrder, ", ")))
			}
			if seenGroups[g] {
				panic(fmt.Sprintf("[tool] tool %q Catalog().Groups contains duplicate worker group %q", name, g))
			}
			seenGroups[g] = true
		}
	}
	if err := validateWorkerGroupMetas(WorkerGroupOrder, WorkerGroupMetas); err != nil {
		panic(fmt.Sprintf("[tool] invalid worker group metadata: %v", err))
	}
	if err := validateWorkerGroupServerWhitelists(r.tools, WorkerGroupOrder, WorkerGroupMetas); err != nil {
		panic(fmt.Sprintf("[tool] invalid worker group server func whitelist: %v", err))
	}
}

// validateWorkerGroupMetas 校验 worker 组元数据表（纯函数，便于单测坏表不污染全局）。
func validateWorkerGroupMetas(order []string, metas map[string]WorkerGroupMeta) error {
	for _, g := range order {
		meta, ok := metas[g]
		if !ok {
			return fmt.Errorf("group %q missing metadata", g)
		}
		if meta.ID != g {
			return fmt.Errorf("group %q metadata ID=%q mismatch", g, meta.ID)
		}
		if strings.TrimSpace(meta.Label) == "" {
			return fmt.Errorf("group %q label is empty", g)
		}
		hasWhitelist := len(meta.ClientWhitelist) > 0
		if meta.RequiresClient != hasWhitelist {
			return fmt.Errorf("group %q requires_client=%v inconsistent with client whitelist (len=%d)", g, meta.RequiresClient, len(meta.ClientWhitelist))
		}
		if hasWhitelist {
			names := make(map[string]bool, len(meta.ClientTools))
			for i, ct := range meta.ClientTools {
				if strings.TrimSpace(ct.ServerName) == "" || strings.TrimSpace(ct.Name) == "" || strings.TrimSpace(ct.ShortDesc) == "" {
					return fmt.Errorf("group %q client tool #%d has empty ServerName/Name/ShortDesc", g, i)
				}
				if _, ok := meta.ClientWhitelist[ct.ServerName]; !ok {
					return fmt.Errorf("group %q client tool %q (%s) not in client whitelist", g, ct.Name, ct.ServerName)
				}
				names[ct.ServerName] = true
			}
			for serverName := range meta.ClientWhitelist {
				if !names[serverName] {
					return fmt.Errorf("group %q client whitelist entry %q has no display tool metadata", g, serverName)
				}
			}
		} else if len(meta.ClientTools) > 0 {
			return fmt.Errorf("group %q has client tools without a client whitelist", g)
		}
		if meta.ServerFuncWhitelist != nil {
			for toolName, fns := range meta.ServerFuncWhitelist {
				if strings.TrimSpace(toolName) == "" {
					return fmt.Errorf("group %q server func whitelist has empty tool name", g)
				}
				if len(fns) == 0 {
					return fmt.Errorf("group %q server func whitelist[%q] is empty (fail-closed: 必须列出允许的函数)", g, toolName)
				}
				seen := make(map[string]bool, len(fns))
				for _, fn := range fns {
					if strings.TrimSpace(fn) == "" {
						return fmt.Errorf("group %q server func whitelist[%q] has empty function name", g, toolName)
					}
					if seen[fn] {
						return fmt.Errorf("group %q server func whitelist[%q] has duplicate function %q", g, toolName, fn)
					}
					seen[fn] = true
				}
			}
		}
	}
	return nil
}

// validateWorkerGroupServerWhitelists 校验组级 server 函数白名单（fail-closed，注册表相关部分）：
//   - 非 nil map = allowlist：组内每个已注册 server 工具必须有非空白名单（缺 key / 空数组 panic）；
//   - 白名单里函数必须存在于该工具 Functions() 且 ReadOnlyFuncs()==true；
//   - 白名单 key 指向的已注册工具必须属于该组（组外工具 panic）；未注册的可选工具跳过（与既有 web 可选口径一致）。
func validateWorkerGroupServerWhitelists(tools map[string]Tool, order []string, metas map[string]WorkerGroupMeta) error {
	type toolInfo struct {
		funcs    map[string]bool
		readOnly map[string]bool
		groups   map[string]bool
	}
	infos := make(map[string]toolInfo, len(tools))
	for name, t := range tools {
		if name == "expose_tools" {
			continue
		}
		info := toolInfo{funcs: map[string]bool{}, readOnly: t.ReadOnlyFuncs(), groups: map[string]bool{}}
		for _, f := range t.Functions() {
			info.funcs[f.Name] = true
		}
		if p, ok := t.(CatalogProvider); ok {
			entry, _ := p.Catalog()
			for _, g := range entry.Groups {
				info.groups[g] = true
			}
		}
		infos[name] = info
	}
	for _, g := range order {
		meta, ok := metas[g]
		if !ok || meta.ServerFuncWhitelist == nil {
			continue
		}
		// 组内已注册工具缺 key → panic（fail-closed，禁止回落全量）。
		for name, info := range infos {
			if !info.groups[g] {
				continue
			}
			fns, ok := meta.ServerFuncWhitelist[name]
			if !ok {
				return fmt.Errorf("group %q server func whitelist missing registered tool %q (fail-closed)", g, name)
			}
			if len(fns) == 0 {
				return fmt.Errorf("group %q server func whitelist[%q] is empty (fail-closed)", g, name)
			}
		}
		for toolName, fns := range meta.ServerFuncWhitelist {
			info, ok := infos[toolName]
			if !ok {
				continue // 未注册的可选工具（如 web 未启用）跳过
			}
			if !info.groups[g] {
				return fmt.Errorf("group %q server func whitelist tool %q does not belong to group", g, toolName)
			}
			for _, fn := range fns {
				if !info.funcs[fn] {
					return fmt.Errorf("group %q server func whitelist[%q] references undefined function %q", g, toolName, fn)
				}
				if !info.readOnly[fn] {
					return fmt.Errorf("group %q server func whitelist[%q] function %q must be read-only", g, toolName, fn)
				}
			}
		}
	}
	return nil
}

func functionNames(funcs []FuncSchema) []string {
	names := make([]string, len(funcs))
	for i, f := range funcs {
		names[i] = f.Name
	}
	return names
}
