package agent

import (
	"slices"

	"xhan-helper/internal/tool"
)

// 主循环固定工具集（work 模式）。重内容工具全部移到 worker，防止 P3 回潮。
// 新增主循环工具时改这里 + 设计文档 + 结构回归测试。
var mainLoopServerTools = []string{
	"task",
	"datetime",
	"calculator",
	"bookkeeping",
	"reminder",
	"record_memory",
	"plan",
	"image_gen",
	"agent",
}

// mainLoopClientWhitelist — 主循环可见的客户端函数：只读 fs + shell + 浏览器标签列表。
// 客户端工具按函数粒度下发，未列出的 browser 写/交互函数与 fs.write/edit 一律不可见；
// browser 只放行只读 list_tabs，供主循环把用户当前标签页 tabId 写进 task.known_context。
var mainLoopClientWhitelist = map[string][]string{
	"fs":      {"glob", "grep", "read"},
	"shell":   {"run"},
	"browser": {"agent_browser_list_tabs"},
}

// mainLoopResultCap — 主循环单条工具结果上限（字符）。0 = 不额外限制。
// 只兜住少数大结果；重内容工具已不在主循环。
func mainLoopResultCap(tc tool.ToolCall) int {
	switch tc.Tool {
	case "fs":
		return 8000
	case "shell":
		if tc.Function == "run" {
			return 8000
		}
	case "agent":
		if tc.Function == "create_agent" || tc.Function == "update_agent" {
			return 8000
		}
	}
	return 0
}

// mainLoopAllowsServerTool — 主循环执行级白名单。work 模式下 LLM 只能执行固定集里的服务端工具；
// 请求体不可见是展示层，这里才是执行层兜底（防幻觉/旧历史工具调用绕过）。
func mainLoopAllowsServerTool(name string) bool {
	return slices.Contains(mainLoopServerTools, name)
}

// mainLoopAllowsClientTool — 主循环客户端函数级白名单（执行层）。
func mainLoopAllowsClientTool(serverName, funcName string) bool {
	funcs, ok := mainLoopClientWhitelist[serverName]
	return ok && slices.Contains(funcs, funcName)
}

// mainLoopAllowsClientToolFor — 叠加 subagent_only_client_tools 的隐藏组，执行面不宽于可见面。
func mainLoopAllowsClientToolFor(serverName, funcName string, hidden []string) bool {
	if slices.Contains(hidden, serverName) {
		return false
	}
	return mainLoopAllowsClientTool(serverName, funcName)
}
