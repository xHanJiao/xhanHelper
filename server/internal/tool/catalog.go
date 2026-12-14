package tool

import (
	"fmt"
	"strings"
)

// ValidateCatalog 校验所有可见（非 hidden、非 expose_tools）工具：
// 1) 必须实现 CatalogProvider（否则 LLM 目录里看不到其定制信息，新增工具忘写即 panic）
// 2) ShortDesc 非空；Funcs 中每个函数名必须存在于 Functions()（防拼写错误）。
// 在 Register 完成后调用。
func (r *Registry) ValidateCatalog() {
	for name, t := range r.tools {
		if name == "expose_tools" || r.hiddenNames[name] {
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
	}
}

func functionNames(funcs []FuncSchema) []string {
	names := make([]string, len(funcs))
	for i, f := range funcs {
		names[i] = f.Name
	}
	return names
}
