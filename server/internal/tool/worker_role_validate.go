package tool

import (
	"fmt"
	"strings"

	"xhan-helper/internal/model"
)

// ValidateRoleTooling 校验角色 groups + whitelist 与当前 Registry 的一致性，并返回规范化的
// groups（按 WorkerGroupOrder 排序）与 whitelist。供 worker_role CRUD 与 RunSubAgent 共用：
//   - whitelist key 必须是所选组内的 server 工具名或客户端 server_name；
//   - server 函数必须存在于 Functions()；组级白名单非 nil 时（如 bookkeeping 只读）还必须在组白名单内；
//   - per-key `[]` 是合法显式拒绝；
//   - 客户端函数名运行期才能验证（只校验 key 属于所选组）。
func ValidateRoleTooling(reg *Registry, groups []string, whitelist map[string][]string) ([]string, map[string][]string, error) {
	if reg == nil {
		panic("[tool] nil Registry in ValidateRoleTooling (wiring bug)")
	}
	normGroups, err := model.NormalizeWorkerRoleGroups(groups)
	if err != nil {
		return nil, nil, err
	}
	// 所选组内可用 server 工具 + 客户端 server_name。
	serverTools := make(map[string]bool)
	clientKeys := make(map[string]bool)
	groupOfTool := make(map[string]string) // tool 第一次归属的组（错误提示用）
	available := make([]string, 0)
	for _, g := range normGroups {
		meta := WorkerGroupMetas[g]
		for k := range meta.ClientWhitelist {
			clientKeys[k] = true
			available = append(available, k)
		}
		gTools := reg.WorkerToolsForGroups([]string{g})
		if len(gTools) == 0 && len(meta.ClientTools) == 0 {
			return nil, nil, fmt.Errorf("组 %q 下没有已注册的可用工具（配置可能已过期）", g)
		}
		for _, name := range gTools {
			serverTools[name] = true
			if _, ok := groupOfTool[name]; !ok {
				groupOfTool[name] = g
			}
			available = append(available, name)
		}
	}
	normalized := make(map[string][]string, len(whitelist))
	for rawKey, fns := range whitelist {
		key := strings.TrimSpace(rawKey)
		if key == "" {
			return nil, nil, fmt.Errorf("whitelist key 不能为空")
		}
		if serverTools[key] {
			if len(fns) == 0 {
				normalized[key] = []string{} // 显式拒绝（合法）
				continue
			}
			t := reg.Get(key)
			if t == nil {
				return nil, nil, fmt.Errorf("whitelist 工具 %q 未注册", key)
			}
			defined := make(map[string]bool)
			for _, f := range t.Functions() {
				defined[f.Name] = true
			}
			base := WorkerGroupServerFuncWhitelist(reg, normGroups, key)
			baseSet := make(map[string]bool, len(base))
			for _, fn := range base {
				baseSet[fn] = true
			}
			out := make([]string, 0, len(fns))
			seen := make(map[string]bool, len(fns))
			for _, rawFn := range fns {
				fn := strings.TrimSpace(rawFn)
				if fn == "" {
					return nil, nil, fmt.Errorf("whitelist[%q] 包含空函数名", key)
				}
				if !defined[fn] {
					return nil, nil, fmt.Errorf("whitelist[%q] 函数 %q 不存在（可选：%s）", key, fn, strings.Join(functionNames(t.Functions()), " / "))
				}
				if base != nil && !baseSet[fn] {
					return nil, nil, fmt.Errorf("whitelist[%q] 函数 %q 不在组级只读白名单内，不能放行", key, fn)
				}
				if seen[fn] {
					continue
				}
				seen[fn] = true
				out = append(out, fn)
			}
			normalized[key] = out
			continue
		}
		if clientKeys[key] {
			normalized[key] = append([]string{}, fns...)
			continue
		}
		return nil, nil, fmt.Errorf("whitelist key %q 既不是所选工具组的工具，也不是客户端 server_name（可选：%s）", key, strings.Join(available, " / "))
	}
	return normGroups, normalized, nil
}
