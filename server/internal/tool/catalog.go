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
