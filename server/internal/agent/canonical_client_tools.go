package agent

import "slices"

// canonicalMainLoopClientTools — 服务端固定主循环客户端工具定义（canonical）：
// 白名单 5 个函数的 schema/描述/顺序与在线状态无关，保证同一请求 tools 字节稳定；
// 客户端离线/版本变化只在执行层返回明确错误，不删除请求 schema。
// shortcut: 描述为服务端 canonical 精简版（不含客户端动态目录授权块）；客户端 schema 变更时需同步这里。
func canonicalMainLoopClientTools(subAgentOnlyGroups []string) []ClientTool {
	all := []ClientTool{
		{
			ServerName:        "browser",
			Name:              "agent_browser_list_tabs",
			Description:       "列出当前所有打开的标签页（id/url/title/owner/ownerKind）。ownerKind 三值：user=用户自己的标签、mine=本任务自己的 agent 标签、other=其他并发任务的标签。activeTabId 是用户当前正在看的页。用户明确要求操作其页面或 brief 指定 tabId 时，直接用 ownerKind=user 的 tabId；不要关闭用户标签",
			Parameters:        map[string]interface{}{"type": "object", "properties": map[string]interface{}{}},
			IsReadOnly:        true,
			ServerDescription: "Mac 客户端浏览器工具（主循环只读标签列表）",
		},
		{
			ServerName:        "fs",
			Name:              "glob",
			Description:       "快速文件模式匹配工具。支持 glob 模式如 **/*.go 或 src/**/*.ts；返回匹配的文件列表（绝对路径+字节数，最多 100 条，自动尊重 .gitignore）。按文件名模式查找时使用；不确定路径时先用 glob 再用 read。",
			Parameters:        map[string]interface{}{"type": "object", "properties": map[string]interface{}{"pattern": map[string]interface{}{"type": "string", "description": "Glob 模式，如 **/*.go 或 src/**/*.ts"}, "path": map[string]interface{}{"type": "string", "description": "搜索起始目录，必须为绝对路径"}}, "required": []interface{}{"pattern", "path"}},
			IsReadOnly:        true,
			ServerDescription: "Mac 客户端本地文件只读工具",
		},
		{
			ServerName:        "fs",
			Name:              "grep",
			Description:       "文件内容正则搜索工具。支持完整正则语法；通过 include 过滤文件类型；返回文件路径、行号与匹配行内容，每页最多 100 条，skip 翻页。敏感文件自动省略。先用 grep 定位，再用 read 读上下文。",
			Parameters:        map[string]interface{}{"type": "object", "properties": map[string]interface{}{"pattern": map[string]interface{}{"type": "string", "description": "正则表达式，如 log.*Error 或 func\\s+\\w+"}, "path": map[string]interface{}{"type": "string", "description": "搜索起始目录，必须为绝对路径"}, "include": map[string]interface{}{"type": "string", "description": "文件类型过滤，如 *.go 或 *.{ts,tsx}。可选。"}, "skip": map[string]interface{}{"type": "integer", "description": "从第 N 条匹配开始返回（翻页用，默认 0）"}}, "required": []interface{}{"pattern", "path"}},
			IsReadOnly:        true,
			ServerDescription: "Mac 客户端本地文件只读工具",
		},
		{
			ServerName:        "fs",
			Name:              "read",
			Description:       "读取本地文件系统中的文件或目录。filePath 必须是绝对路径；默认从开头返回最多 2000 行，offset 为起始行号（1-indexed），limit 控制行数。长行文件用 char_offset/char_limit 按字符窗口读取。PDF/图片等支持按页/编码返回；结果超预算时自动落盘并给 output_path，可用 fs.grep 定位或 read 续读。",
			Parameters:        map[string]interface{}{"type": "object", "properties": map[string]interface{}{"filePath": map[string]interface{}{"type": "string", "description": "文件或目录的绝对路径"}, "offset": map[string]interface{}{"type": "integer", "description": "起始行号（1-indexed），默认 1"}, "limit": map[string]interface{}{"type": "integer", "description": "最大行数，默认 2000"}, "char_offset": map[string]interface{}{"type": "integer", "description": "字符偏移（0-indexed，长行/无换行文件按字符定位；提供后忽略 offset/limit，按字符窗口返回）"}, "char_limit": map[string]interface{}{"type": "integer", "description": "char_offset 模式的字符数上限，默认 4000"}, "page_offset": map[string]interface{}{"type": "integer", "description": "PDF 起始页偏移（0-indexed）"}, "page_limit": map[string]interface{}{"type": "integer", "description": "PDF 读取页数"}, "page_char_offset": map[string]interface{}{"type": "integer", "description": "页内字符偏移"}, "raw": map[string]interface{}{"type": "boolean", "description": "PDF 返回未清洗原始文本（诊断用）"}}, "required": []interface{}{"filePath"}},
			IsReadOnly:        true,
			ServerDescription: "Mac 客户端本地文件只读工具",
		},
		{
			ServerName:        "shell",
			Name:              "run",
			Description:       "在用户 Mac 上执行一条终端命令（macOS 本机 shell.run）。内置只读命令免确认，内置写/删命令（rm/mv/cp/git 写等）每次红色确认。高危命令（python3、node、npx、uv、curl、sh、wget、osascript 等）无需预先授权，可直接请求，但每次执行都会由用户确认；被拒绝后不要原样重试。用户已授权免确认的本地命令列在当前用户消息的 <shell_authorized_commands> 中（用绝对路径调用）。参数里的文件路径必须在用户已授权目录内；裸名只在固定 PATH 查找，自定义安装路径用绝对路径。支持管道与串联（| && || ;）；不支持变量展开、通配符、重定向、cd、后台。输出上限 2MB，注入约 20KB，超过自动落盘并返回 output_path（用 fs 工具续读）。",
			Parameters:        map[string]interface{}{"type": "object", "properties": map[string]interface{}{"command": map[string]interface{}{"type": "string", "description": "要执行的命令，如 git status 或 ls -la | head -20"}, "workdir": map[string]interface{}{"type": "string", "description": "工作目录绝对路径（可选，默认 Agent 工作区）"}, "timeout_secs": map[string]interface{}{"type": "integer", "description": "超时秒数（可选，默认 60，上限 100）"}}, "required": []interface{}{"command"}},
			IsReadOnly:        false,
			ServerDescription: "Mac 客户端本地 shell 工具",
		},
	}
	if len(subAgentOnlyGroups) == 0 {
		return all
	}
	out := make([]ClientTool, 0, len(all))
	for _, ct := range all {
		if !slices.Contains(subAgentOnlyGroups, ct.ServerName) {
			out = append(out, ct)
		}
	}
	return out
}
