package tool

import (
	"fmt"
	"sort"
	"strings"
)

// worker 工具组 ID（协议的一部分，改动需同步 task 工具 schema 与设计文档）。
const (
	WorkerGroupContent   = "content"
	WorkerGroupRetrieval = "retrieval"
	WorkerGroupFiles     = "files"
	WorkerGroupBrowser   = "browser"
)

// WorkerGroupOrder — 固定组顺序（目录输出 + worker 规范化共用，字节稳定）。
var WorkerGroupOrder = []string{WorkerGroupContent, WorkerGroupRetrieval, WorkerGroupFiles, WorkerGroupBrowser}

// WorkerClientToolMeta — 客户端工具组的静态展示条目（客户端工具不在服务端 registry）。
type WorkerClientToolMeta struct {
	ServerName string // 对应 ClientWhitelist 的 key，如 "fs" / "browser" / "ui"
	Name       string // 展示名，如 "fs" / "ui.ask_user"
	ShortDesc  string
}

// WorkerGroupMeta — 一个 worker 组的展示/依赖/客户端白名单元数据。
// server 工具成员由 registry.CatalogEntry.Groups 推导，不在这里重复；
// ClientWhitelist 与 ClientTools 同属这一份元数据（展示名与执行白名单不再分属两个包）。
type WorkerGroupMeta struct {
	ID              string
	Label           string                 // 展示标题：如 "content（文档 / HTML / 联网 / 找图）"
	RequiresClient  bool                   // 需 Mac 客户端在线（静态备注；须与 ClientWhitelist 非空一致）
	ClientWhitelist map[string][]string    // server_name → 允许函数（nil=整组放行），仅 files/browser 非空
	ClientTools     []WorkerClientToolMeta // 展示条目，须覆盖 ClientWhitelist 的每个 server_name
}

// WorkerGroupMetas — 四组 worker 元数据（展示标题 / 客户端依赖 / 客户端白名单与展示条目）。
var WorkerGroupMetas = map[string]WorkerGroupMeta{
	WorkerGroupContent: {
		ID:    WorkerGroupContent,
		Label: "content（文档 / HTML / 联网 / 找图）",
	},
	WorkerGroupRetrieval: {
		ID:    WorkerGroupRetrieval,
		Label: "retrieval（画像 / 记忆 / 历史 / 事件检索）",
	},
	WorkerGroupFiles: {
		ID:              WorkerGroupFiles,
		Label:           "files（本地文件与命令，需 Mac 客户端在线）",
		RequiresClient:  true,
		ClientWhitelist: map[string][]string{"fs": nil, "shell": nil},
		ClientTools: []WorkerClientToolMeta{
			{ServerName: "fs", Name: "fs", ShortDesc: "本地文件 glob/grep/read/write/edit"},
			{ServerName: "shell", Name: "shell", ShortDesc: "本地命令 run"},
		},
	},
	WorkerGroupBrowser: {
		ID:              WorkerGroupBrowser,
		Label:           "browser（网页交互与用户介入，需 Mac 客户端在线）",
		RequiresClient:  true,
		ClientWhitelist: map[string][]string{"browser": nil, "ui": nil},
		ClientTools: []WorkerClientToolMeta{
			{ServerName: "browser", Name: "browser", ShortDesc: "网页交互/标签页"},
			{ServerName: "ui", Name: "ui.ask_user", ShortDesc: "验证码/登录墙等用户介入"},
		},
	},
}

// WorkerToolsForGroups 返回这些 worker 组可用的已注册 server 工具名
// （由所有工具的 CatalogEntry.Groups 与 groups 交集推导；包含 HideTool 的 profile；
// 未注册的可选工具自然缺席；结果按工具名字典序，字节稳定）。
func (r *Registry) WorkerToolsForGroups(groups []string) []string {
	if r == nil {
		panic("[tool] nil Registry in WorkerToolsForGroups (wiring bug)")
	}
	want := make(map[string]bool, len(groups))
	for _, g := range groups {
		want[g] = true
	}
	if len(want) == 0 {
		return []string{}
	}
	out := make([]string, 0)
	for name, t := range r.tools {
		provider, ok := t.(CatalogProvider)
		if !ok {
			continue
		}
		entry, visible := provider.Catalog()
		if !visible {
			continue
		}
		for _, g := range entry.Groups {
			if want[g] {
				out = append(out, name)
				break
			}
		}
	}
	sort.Strings(out)
	return out
}

// WorkerGroupServerTools 返回某一组当前的 server 工具名（按字典序）。
func (r *Registry) WorkerGroupServerTools(group string) []string {
	if r == nil {
		panic("[tool] nil Registry in WorkerGroupServerTools (wiring bug)")
	}
	return r.WorkerToolsForGroups([]string{group})
}

// WorkerCapabilityCatalog 生成主循环 prompt 的「通过 task 使用的工具组」Markdown 片段。
// 固定组顺序；组内先 client 工具（元数据顺序）后 server 工具（名称字典序）；空组省略。
// 输出确定：与 map 遍历顺序、注册顺序无关。nil receiver 返回空串（PromptBuilder 测试降级路径）。
func (r *Registry) WorkerCapabilityCatalog() string {
	if r == nil {
		return ""
	}
	var b strings.Builder
	b.WriteString("### 通过 task 使用的工具组\n\n")
	b.WriteString("以下列出的工具可通过 `task` 的 `tools` 参数按指定工具组调用：brief 写清目标、要用的工具与期望产出（如 html 页面 → artifact_id）。主循环请求体里已直接提供的工具（如 event）可直接调用，不必派 task。")
	if direct := mainLoopDirectCallLine(r); direct != "" {
		b.WriteString("\n\n")
		b.WriteString(direct)
	}
	firstGroup := make(map[string]string)
	for _, group := range WorkerGroupOrder {
		meta, ok := WorkerGroupMetas[group]
		if !ok {
			continue
		}
		var lines []string
		for _, ct := range meta.ClientTools {
			lines = append(lines, fmt.Sprintf("- %s：%s", ct.Name, ct.ShortDesc))
		}
		for _, name := range r.WorkerGroupServerTools(group) {
			t := r.tools[name]
			provider, ok := t.(CatalogProvider)
			if !ok {
				continue
			}
			entry, visible := provider.Catalog()
			if !visible {
				continue
			}
			if first, seen := firstGroup[name]; seen {
				lines = append(lines, fmt.Sprintf("- %s：同 %s", name, first))
				continue
			}
			firstGroup[name] = group
			lines = append(lines, fmt.Sprintf("- %s：%s", name, entry.ShortDesc))
		}
		if len(lines) == 0 {
			continue
		}
		b.WriteString("\n\n#### ")
		b.WriteString(meta.Label)
		b.WriteString("\n\n")
		b.WriteString(strings.Join(lines, "\n"))
	}
	return b.String()
}
