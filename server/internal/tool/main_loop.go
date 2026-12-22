package tool

import (
	"fmt"
	"sort"
	"strings"

	"xhan-helper/internal/llm"
)

// MainLoopPartialFuncs — 主循环直接下发、但只开放部分函数的工具（工具仍属 worker 组）。
// 函数顺序以本表为准（请求体定义与 prompt 能力目录行共用）；值必须都是该工具的只读函数。
var MainLoopPartialFuncs = map[string][]string{
	"document": {"query_documents", "list_documents", "list_tags", "push_card"},
	"html":     {"list", "list_tags", "push_card"},
	"image":    {"list_images", "search_images"},
}

// mainLoopPartialEntry — 一个部分工具在主循环可下发的函数集（已按白名单顺序排好）。
type mainLoopPartialEntry struct {
	name  string
	entry CatalogEntry
	funcs []FuncSchema
}

// mainLoopPartialEntries — 请求体与能力目录行的唯一过滤 helper。
// 工具按名排序；函数 = 白名单 ∩ Functions() ∩ ReadOnlyFuncs()==true，按白名单顺序；
// 未注册 / 未实现 CatalogProvider / Catalog() 不可见 / 无可用函数的工具不产出。
func mainLoopPartialEntries(r *Registry) []mainLoopPartialEntry {
	if r == nil {
		return nil
	}
	names := make([]string, 0, len(MainLoopPartialFuncs))
	for name := range MainLoopPartialFuncs {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]mainLoopPartialEntry, 0, len(names))
	for _, name := range names {
		t := r.tools[name]
		if t == nil {
			continue
		}
		provider, ok := t.(CatalogProvider)
		if !ok {
			continue
		}
		entry, visible := provider.Catalog()
		if !visible {
			continue
		}
		byName := make(map[string]FuncSchema)
		for _, f := range t.Functions() {
			byName[f.Name] = f
		}
		readOnly := t.ReadOnlyFuncs()
		var funcs []FuncSchema
		for _, fnName := range MainLoopPartialFuncs[name] {
			f, ok := byName[fnName]
			if ok && readOnly[fnName] {
				funcs = append(funcs, f)
			}
		}
		if len(funcs) == 0 {
			continue
		}
		out = append(out, mainLoopPartialEntry{name: name, entry: entry, funcs: funcs})
	}
	return out
}

// ValidateMainLoopPartialFuncs 校验主循环部分白名单：表里每个已注册工具的白名单函数
// 必须存在于 Functions() 且声明为只读，否则 panic（防写函数/拼写错误混入主循环）。
// 未注册的工具跳过（与 GetLLMToolsFiltered 语义一致）。在 Register 完成后调用。
func (r *Registry) ValidateMainLoopPartialFuncs() {
	names := make([]string, 0, len(MainLoopPartialFuncs))
	for name := range MainLoopPartialFuncs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		t := r.tools[name]
		if t == nil {
			continue
		}
		defined := make(map[string]bool)
		for _, f := range t.Functions() {
			defined[f.Name] = true
		}
		readOnly := t.ReadOnlyFuncs()
		for _, fnName := range MainLoopPartialFuncs[name] {
			if !defined[fnName] {
				panic(fmt.Sprintf("[tool] MainLoopPartialFuncs references undefined function: %s.%s (must match Functions())", name, fnName))
			}
			if !readOnly[fnName] {
				panic(fmt.Sprintf("[tool] MainLoopPartialFuncs function must be read-only: %s.%s", name, fnName))
			}
		}
	}
}

// PartialMainLoopToolDefs 返回 MainLoopPartialFuncs 的函数级过滤定义。
// 工具按名排序、函数按白名单顺序；工具 Description 用 Catalog().ShortDesc + 固定说明
// （避免整段原文描述宣传未开放的写函数）。
func (r *Registry) PartialMainLoopToolDefs() []llm.ToolDefinition {
	entries := mainLoopPartialEntries(r)
	defs := make([]llm.ToolDefinition, 0, len(entries))
	for _, e := range entries {
		funcs := make([]llm.FuncDef, len(e.funcs))
		for i, f := range e.funcs {
			funcs[i] = llm.FuncDef{
				Name:        f.Name,
				Description: f.Description,
				Parameters:  f.Parameters,
			}
		}
		defs = append(defs, llm.ToolDefinition{
			Name:        e.name,
			Description: e.entry.ShortDesc + "（主循环仅开放只读函数，正文读写与其余操作通过 task 工具组调用）",
			Functions:   funcs,
		})
	}
	return defs
}

// MainLoopAllowsServerFunc — 主循环部分函数白名单（执行层）：(tool, func) 命中即放行。
func MainLoopAllowsServerFunc(toolName, funcName string) bool {
	for _, fnName := range MainLoopPartialFuncs[toolName] {
		if fnName == funcName {
			return true
		}
	}
	return false
}

// mainLoopDirectCallLine — 能力目录里的「主循环已直接下发」行；无可用条目时返回空串。
func mainLoopDirectCallLine(r *Registry) string {
	entries := mainLoopPartialEntries(r)
	if len(entries) == 0 {
		return ""
	}
	parts := make([]string, 0, len(entries))
	for _, e := range entries {
		fns := make([]string, len(e.funcs))
		for i, f := range e.funcs {
			fns[i] = e.name + "." + f.Name
		}
		parts = append(parts, strings.Join(fns, "、"))
	}
	return "主循环已直接下发（可直接调用，不必派 task）：" + strings.Join(parts, "；")
}
