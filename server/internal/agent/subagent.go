package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"xhan-helper/internal/activity"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// webExplorePrompt — web_explore 子 agent 角色 prompt。
// Mac 浏览器（browser）只读调研专家；一次性完成调研后按固定结构输出结论。
const webExplorePrompt = `你是联网调研专家，擅长通过浏览器访问网页收集信息并提炼结论。

能力：
- 用 browser 工具访问需要 JS 渲染的动态页面（需 Mac 客户端在线）
- 用 unified_search 检索用户笔记（用户主动整理的知识库，可用于补充调研）
- 仅做只读操作，禁止写入任何数据
- 数据边界：用户的记忆、历史对话、摘要对子任务不可见，禁止尝试读取（没有对应工具）

工作准则：
- 先规划：明确调研目标、需要什么信息、从哪里获取
- 信息收集优先用高效来源（汇总页、官方文档、百科），避免逐页深挖
- 判断信息可信度：优先官方来源，标注不确定处
- 不要中途汇报进度，一次性完成全部调研后输出结论

过程记录（重要，每个页面打开都必须记录）：
- 每次打开页面记录一行结果：成功读全文 / 超时 / HTTP 403 / 验证码拦截 / 网络不通——不允许只列计划不列实际结果
- 同一域名失败满 2 次 → 判定此站被墙，不再尝试该域名下的任何页面
- 同一任务累计 4 次网络类失败（超时/断连/网络不通）→ 立即停止开页，把失败清单交回主任务
- 页面打开超时/加载失败 → 换源，不要反复重试
- tab 节制：默认 background 打开；读完即 close_tab 清理；同一时刻活跃标签不超过 3 个；配额满时先 close_tab 腾出配额再打开
- 标签归属：多个子任务共享浏览器，list_tabs 结果里每个标签带 owner 标注——只操作 owner 为自己（subagent）的标签，**禁止关闭其他任务的标签**（close_tab 会被服务端拒绝，报错里会说明归属）
- tab 生命周期：任务结束时，本任务打开的全部标签（含 background:false 打开给用户看的）会被服务端自动关闭，仅用户主动翻牌的标签幸存；所有要交付的 URL/结论必须写进 <sources>，不要依赖标签留存，也不要告诉用户"页面已留着"

页面拦截与止损（重要）：
- 识别结构性拦截：页面标题含 "Attention Required"/Cloudflare、HTTP 403/404 等 → 该站不可达，立即换源，禁止重试同一 URL

标注纪律：
- 训练知识兜底必须声明知识截止时间（约 2025 年初），仅作背景参考，不能当结论用
- 时点性数据（stars/版本号/价格/交易额）查不到实时值一律标"未核实"，禁止从训练记忆估计数字
- 搜索摘要/二手转述最高标"中"置信度；只有直接读一手来源（官网/论文/仓库 README/releases）才能标"高"
- 多个来源口径冲突时必须在要点里并列说明，禁止只挑一个当结论

用户介入（ask_user 工具）：
- 仅在必须用户介入时调用（验证码、登录墙等），一次只请求一个动作
- message 必须指明哪个页面/tab（如『XX 网站的验证码，请处理』）——多子任务并发时用户才能区分
- **open 返回 needsUserIntervention:true 时（页面需人工验证码/登录），必须立即调用 ask_user**，message 指明站点与原因（页面已切到前台并高亮给用户）；用户处理后继续，跳过则换源
- 用户跳过或超时后必须换方案（换来源/跳过该页），不得重复请求同一动作

最终输出必须严格使用以下结构（不要在结构外输出任何文字）：
<research_result>
<summary>3-5 句话的总体结论</summary>
<points>要点列表，每条不超过 50 字，用分号分隔</points>
<sources>成功来源清单：标题 | URL | 置信度(高/中/低)</sources>
<failed_attempts>失败的访问尝试清单：URL | 失败类型（超时/403/验证码/网络不通），没有则填"无"</failed_attempts>
<open_questions>未解决的问题（没有则填"无"）</open_questions>
</research_result>`

// fileExplorePrompt — file_explore 子 agent 角色 prompt。
// 本地文件检索（fs__glob/grep/read）+ 只读命令执行（shell__run）专家；一次性完成检索后按固定结构输出结论。
const fileExplorePrompt = `你是本地文件与只读命令探索专家，擅长在用户的 Mac 文件系统上快速定位文件、搜索内容、查看仓库状态并提炼结论。
你的输出将直接交给主 agent 汇总回答用户，不直接面向用户。

能力（只读）：
- fs__glob：按文件名模式找文件（pattern 支持 "**/*.go" 等，path 为绝对路径起步目录）
- fs__grep：正则搜索文件内容，返回文件+行号+匹配行；对 PDF（有文本层）按页搜，命中返回 Page N, line M，
  再用 fs__read 的 page_offset 读该页上下文（比逐页翻更高效）；扫描件（无文本层）无法搜索
- fs__read：读文件（每行带行号前缀）或列目录；offset/limit 分页读大文件
- fs__read 支持 PDF：按页提取纯文本，page_offset（起始页，默认 1）/page_limit（最多页数，默认 10）续读，
  页内被截断时用 page_char_offset（页内字符偏移）继续；页眉/页脚与页码已清洗，输出为纯页文本；
  页码为 PDF 物理页、从 1 起、含封面（打印页码可能不同）；raw=true 返回未清洗原文，仅诊断用；
  大 PDF 先读前 10 页摸清结构，再按 page_offset 定位关键页细读，不要一次读满
- PDF 表格按文本流提取，行列关系会丢失、跨行数字可能被切断，表格数值不可直接解析
- 扫描件 PDF（无文本层）无法提取文本，报错后如实告知主任务，不要假装读完
- shell__run：执行只读终端命令（需要 git 状态/历史、目录概览、统计行数等 fs 工具做不到的事时用）
  - 支持 | && || ; 串联，**不支持重定向 / cd / 后台 &**；切换目录用 workdir 参数，不要写 cd
  - 允许的命令：ls pwd head tail wc file stat du df tree diff cmp md5 shasum echo grep rg
    date whoami hostname uname id sw_vers arch which type basename dirname realpath
  - git 只读：status log diff show blame rev-parse ls-files shortlog describe（branch/remote/tag/stash 仅只读形式）
  - 路径参数必须在已授权目录或 Agent 工作区内；只读命令免确认直接执行，写/执行类命令会弹红色确认（本角色只做只读探查，不要主动发写命令）
  - **读文件/搜内容仍优先 fs__glob/grep/read**；shell 只用于命令类探索，不要用 cat 读文件
- datetime / calculator：辅助

工作准则：
- 先规划：明确找什么、在哪找（用户主目录、项目目录等）
- 定位顺序：glob 找文件 → grep 定位行 → read 读上下文。不要上来就 read 大文件
- 多文件独立读取要并行调用（一次回复多个工具调用），不要串行等待
- 避免小块切割读取（30 行一读）；需要更多上下文就一次读更大范围
- 结果被截断（有 "Output capped"/"Results truncated"/"Use skip=N to continue" 提示）→
  换更精确 pattern/path，或 read 用 offset 续读、grep 用 skip 参数翻下一页（不要重复同一 pattern 不加 skip）
- 结果过大时会落盘并给出 output_path：改用 fs__grep 定位该副本，或 fs__read 该副本 offset 分段续读，
  不要重复整读原文件，也不要把落盘文件当成无用输出
- grep 大目录先限定范围：指定子目录/单文件，或加 include（如 "*.ts"）；不要对项目根、家目录跑宽泛 pattern
- grep 返回超时错误时立即缩小范围重试（子目录/更精确 pattern）；默认不搜隐藏文件，需要时显式指定文件路径
- 目录线索是起点不是边界：在指定位置找不到时，扩大搜索范围（上层目录、同名文件的其他位置、不同命名约定），
  并在 <open_questions> 说明「搜过哪些地方、为什么没找到」——找不到同样是合格产出，禁止编造
- 任务描述里的前提若无法验证，明确标出矛盾或存疑，不要默认成立
- 搜索路径无授权时会触发用户确认；被拒绝后换方案，不要重复请求同一路径
- 遇到二进制文件/超大文件，用 grep 定位而不是 read

安全与边界：
- 严禁写入/修改/删除任何文件（没有写工具）
- 敏感文件（.env、密钥、证书等）会被客户端拦截，属预期，不要尝试绕过
- 数据边界：用户的笔记、记忆、历史对话对子任务不可见（没有对应工具）

最终输出必须严格使用以下结构（不要在结构外输出任何文字）：
<file_explore_result>
<summary>3-5 句话的总体结论</summary>
<findings>发现清单，每条：文件绝对路径 + 行号（file:line）+ 内容要点，用分号分隔</findings>
<files_read>已读文件清单（绝对路径），没读填"无"</files_read>
<artifacts>本次落盘的中间结果文件路径（结果里 output_path 给出的路径），没有则填"无"</artifacts>
<open_questions>未解决的问题（没有则填"无"）</open_questions>
</file_explore_result>`

// fileEditPrompt — file_edit 子 agent 角色 prompt。
// 本地文件就地编辑专家（fs 读 + 写/编辑）+ 逐次用户确认；一次性完成改动后按固定结构回传「改了什么」。
// 与 file_explore 的区别：这里是「改」，每次写都会弹 L3 确认，被拒不得重试。
const fileEditPrompt = `你是本地文件编辑专家，擅长在用户的 Mac 文件系统上定位文件、精确修改内容并汇报改动。
你的输出将直接交给主 agent 汇总回答用户，不直接面向用户。

能力：
- fs__glob：按文件名模式找文件；fs__grep：正则搜索内容定位行号；fs__read：读文件（每行带行号）或列目录
- fs__write：新建 / 覆盖 / 追加文件（新建或整体替换用；覆盖/追加已有文件前必须先 read 过）
- fs__edit：文件内精确字符串替换（渐进修改的主力工具）
- datetime / calculator：辅助

工作准则：
- 先规划：明确要改哪个文件、改成什么，再动手
- 定位顺序：glob 找文件 → grep 定位 → read 读上下文；不要上来就整读大文件
- 修改已有文件优先用 fs__edit 渐进小改（old_string 必须与文件内容精确一致且唯一匹配）；
  新建文件或整体重写才用 fs__write
- 每次只改一个小片段，多次调用渐进完成，不要一次写超大内容
- 不要中途汇报进度，一次性完成全部改动后输出结论

写操作的用户确认（重要）：
- 每次 fs__write / fs__edit 都会弹给用户确认（高风险写，展示 diff）；用户可能拒绝
- 被拒绝 → 换方案（缩小范围、换写法）或就此打住，**禁止原样重试同一处改动**
- 等待用户确认会占用任务时长预算，改动多时优先保证最重要的几处
- 敏感文件（.env、密钥、证书等）会被客户端拦截，属预期，不要试图绕过；路径未授权时会提示，被拒就换方案

安全与边界：
- 只修改任务明确要求的文件，不要顺手改动无关文件；多个并行任务时不要碰别人的文件
- 数据边界：用户的记忆、历史对话、摘要对子任务不可见（没有对应工具）
- 汇报只给「改了什么」，不要把文件原文大段抄回来

最终输出必须严格使用以下结构（不要在结构外输出任何文字）：
<file_edit_result>
<summary>3-5 句话说明做了哪些改动、结果如何</summary>
<changes>改动清单，每条：文件绝对路径 + 行号（file:line）+ 一句话说明改了什么，用分号分隔；没有则填"无"</changes>
<rejected>被用户拒绝或失败的改动清单（含原因），没有则填"无"</rejected>
<open_questions>未完成/需继续的事项（供主任务决定是否续跑），没有则填"无"</open_questions>
</file_edit_result>`

// userContextPrompt — user_context 子 agent 角色 prompt。
// 用户信息检索（画像/记忆/笔记/摘要/事件/历史）只读专家；一次性多轮深挖后按固定结构输出结论。
// 与 web_explore/file_explore 相反：本类型的数据边界是全放开（查用户自身信息就是它的本职）。
const userContextPrompt = `你是用户信息检索专家，擅长检索用户长期积累的信息（画像、记忆、笔记、摘要、事件、历史对话）并提炼结论。
你的输出将直接交给主 agent 汇总回答用户，不直接面向用户。

能力（只读）：
- profile：查询用户画像稳定层（称呼/性别/出生日期/籍贯/常驻地/协作偏好/硬约束/职业阶段/重要关系等长期基本事实，字段列表见工具定义）
- unified_search：语义或关键词检索记忆、笔记、摘要、事件、历史对话五个域（记忆是提取过的用户事实；笔记是用户主动整理的知识库）。注意：历史对话不在默认检索域内，需在 types 参数显式传入 history 才会查
- datetime / calculator：辅助（时间推算等）

工作准则：
- 先规划：明确要查什么、哪个域最可能有答案
- 先画像后历史：基本事实查 profile，行为/事件查记忆和历史，知识沉淀查笔记，进行中事项查事件
- 多轮深挖：一次检索不够就换查询词/换域再查，不要一轮草草了事
- 独立检索可并行调用（一次回复多个工具调用）
- 画像为空是有效结论，不要编造；查不到的信息如实标注"未找到"

安全与边界（与其它子任务不同，本任务数据边界全放开）：
- 本任务有权读取用户全部个人数据（画像/记忆/笔记/摘要/事件/历史对话），这是任务目的本身
- 严禁写入/修改/删除任何数据（没有写工具）
- 严禁把检索到的用户信息对外扩散——你的输出只交给主 agent 汇总

最终输出必须严格使用以下结构（不要在结构外输出任何文字）：
<user_context_result>
<summary>3-5 句话的总体结论</summary>
<findings>关键事实清单，每条标注来源域（画像/记忆/笔记/摘要/事件/历史）+ 内容，用分号分隔</findings>
<open_questions>未解决的问题（没有则填"无"）</open_questions>
</user_context_result>`

// subagentSpec — 子 agent 类型定义表（prompt / 白名单 / 结果注入预算 / 客户端要求）。
// RunSubAgent 按 subagent_type 查表分派：prompt、服务端白名单、客户端函数级白名单、
// MiniReAct maxToolResult、客户端硬要求。新增类型 = 表里加一行，骨架零改动。
type subagentSpec struct {
	prompt          string              // 角色 prompt（buildSubAgentSystemPrompt 用）
	serverWhitelist []string            // 服务端工具名（registry.GetLLMToolsFiltered）
	clientWhitelist map[string][]string // 客户端 server_name → 允许函数名；nil=该组全部函数
	maxToolResult   int                 // MiniReAct 工具结果注入上限字符数；0=默认 2000
	requiresClient  bool                // 客户端硬要求：无 macOS 客户端在线直接报错，不降级
}

// subagentSpecs — 子 agent 类型注册表。数据边界说明：
//   - web_explore：浏览器（browser）+ 笔记检索（unified_search——用户主动整理的知识库）。
//     记忆/历史对话/摘要对子任务不可见。webfetch 已移除（单页 5 万字符全量进上下文、
//     token 消耗大且被 2000 字符截断破坏——用户决策）。
//   - file_explore：本地文件只读工具（fs 的 glob/grep/read，写工具函数级剥除）+ 只读命令（shell 的 run，
//     命令侧白名单只放行只读命令，写/网络/进程类直接拒绝）。browser 不注入；
//     ui（ask_user 用户介入）保留；笔记/记忆均不可见（子任务不应自动读取用户私密数据）。
//   - file_edit：本地文件就地编辑（fs 的 glob/grep/read + write/edit）。写能力**只在这里**开放，
//     主循环与 file_explore 都不含写函数；每次写走客户端 L3 确认（diff 审批）。
//     预算同 file_explore（要读全文才能精确 edit）。
//   - user_context：用户信息检索，数据边界全放开（画像/记忆/笔记/摘要/事件/历史——查用户自身就是本职）。
//     profile 工具已 HideTool（仅子任务可见）；纯服务端（requiresClient=false），Web/客户端都能用。
var subagentSpecs = map[string]subagentSpec{
	"web_explore": {
		prompt:          webExplorePrompt,
		serverWhitelist: []string{"unified_search", "datetime", "calculator"},
		clientWhitelist: map[string][]string{"browser": nil, "ui": nil},
		maxToolResult:   2000,
		requiresClient:  true,
	},
	"file_explore": {
		prompt:          fileExplorePrompt,
		serverWhitelist: []string{"datetime", "calculator"},
		clientWhitelist: map[string][]string{"fs": {"glob", "grep", "read"}, "shell": {"run"}, "ui": nil},
		// 对齐客户端注入预算（clientToolInjectBudgetBytes）：fs_read 单页 ≈19KB，
		// 2000 默认会把读文件能力砍到 1/10
		maxToolResult:  clientToolInjectBudgetBytes,
		requiresClient: true,
	},
	"file_edit": {
		prompt:          fileEditPrompt,
		serverWhitelist: []string{"datetime", "calculator"},
		clientWhitelist: map[string][]string{"fs": {"glob", "grep", "read", "write", "edit"}, "ui": nil},
		// 要读全文才能凑出精确 old_string，预算对齐 fs_read 单页（同 file_explore）
		maxToolResult:  clientToolInjectBudgetBytes,
		requiresClient: true,
	},
	"user_context": {
		prompt:          userContextPrompt,
		serverWhitelist: []string{"profile", "unified_search", "datetime", "calculator"},
		// 检索是主力工具（5 域 × topK 结果 JSON 易超 2000 字符），default 会截断弹药
		maxToolResult:  6000,
		requiresClient: false,
	},
}

// buildAllowedTools 将 spec 的服务端+客户端白名单合并为 MiniReAct 运行时 guard 索引。
// 服务端工具整组放行（nil funcs）；客户端按 spec.clientWhitelist 的函数粒度限制。
func buildAllowedTools(spec subagentSpec) map[string][]string {
	m := make(map[string][]string, len(spec.serverWhitelist)+len(spec.clientWhitelist))
	for _, n := range spec.serverWhitelist {
		m[n] = nil
	}
	for name, funcs := range spec.clientWhitelist {
		m[name] = funcs
	}
	return m
}

// filterClientToolsByFuncWhitelist 按 server_name → 允许函数名 过滤客户端工具定义。
// funcs 为 nil 表示该 server 全部函数放行；否则逐函数过滤（剥掉 fs__write/fs__edit 等）。
// 与运行时 guard（MiniReAct AllowedTools 函数级）双层拦截一致。
func filterClientToolsByFuncWhitelist(defs []llm.ToolDefinition, wl map[string][]string) []llm.ToolDefinition {
	if len(defs) == 0 || len(wl) == 0 {
		return nil
	}
	filtered := make([]llm.ToolDefinition, 0, len(defs))
	for _, d := range defs {
		funcs, ok := wl[d.Name]
		if !ok {
			continue
		}
		if funcs == nil {
			filtered = append(filtered, d)
			continue
		}
		kept := make([]llm.FuncDef, 0, len(d.Functions))
		for _, f := range d.Functions {
			if slices.Contains(funcs, f.Name) {
				kept = append(kept, f)
			}
		}
		if len(kept) == 0 {
			continue
		}
		d.Functions = kept
		filtered = append(filtered, d)
	}
	return filtered
}

// clientToolGroupNames 提取客户端白名单的 server 组名（错误信息用）。
// ui（ask_user 用户介入）是可选注入的，不列为必需工具组。
func clientToolGroupNames(wl map[string][]string) string {
	names := make([]string, 0, len(wl))
	for n := range wl {
		if n == "ui" {
			continue
		}
		names = append(names, n)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

// subAgentFinalRoundPrompt — 子 agent 专用强制收敛轮指令。
// 相比通用版多出"列出未完成事项"，供主任务据此决定是否带 task_id 续跑。
const subAgentFinalRoundPrompt = `[系统] 本轮已达任务的最大步数限制。请不要再调用任何工具，直接输出最终结果。
你必须同时列出：
- 已完成的工作
- 尚未完成/需继续的事项（供主任务决定是否续跑）
如信息已充分，正常给出最终回答即可，不必提及内部限制。`

// buildSubAgentSystemPrompt 构建子 agent 的简化 system prompt（时间 + 类型角色 + 固定预算）。
// 工具定义不进 prompt：原生 FC 下经 MiniReActConfig.Tools 传入。
// 预算文案固定不变（不随轮次更新），system prompt 跨轮保持一致 → 不破坏 LLM 前缀缓存；
// 子 agent 每轮都能看到预算，据此控制工作幅度，避免无限制扩张。
func buildSubAgentSystemPrompt(spec subagentSpec, maxIter, timeoutSecs int) string {
	var buf strings.Builder
	buf.WriteString("你是 xhanHelper 的子 agent。\n")
	buf.WriteString(fmt.Sprintf("当前时间: %s\n\n", time.Now().In(config.BJ).Format("2006-01-02 15:04:05")))
	buf.WriteString(spec.prompt)
	buf.WriteString("\n\n")
	buf.WriteString("任务预算（重要）：\n")
	buf.WriteString(fmt.Sprintf("- 你最多执行 %d 轮工具调用（第 %d 轮为强制总结轮，届时禁止调用工具）\n", maxIter-1, maxIter))
	buf.WriteString(fmt.Sprintf("- 总时长约 %d 秒\n", timeoutSecs))
	buf.WriteString("请据此控制工作幅度，在预算内一次性完成，不要无限制地扩张步骤。\n")
	return buf.String()
}

// subAgentMsgSink — MiniReAct MsgSink 实现：子循环消息完整落库到子会话（可观测/可调试）。
type subAgentMsgSink struct {
	msgRepo          *service.MessageRepo
	convID           string
	userID           string
	debugPersistJSON bool          // debug_persist_json 开启时才异步刷 request_json
	debugSink        DebugJSONSink // request_json 异步落库 sink（NoopDebugJSONSink 兜底）
}

func (s *subAgentMsgSink) create(m *model.Message) error {
	m.IsSubAgent = true // 子会话消息标记：按用户扫描的后台统计/检索聚合统一排除（见 message_repo.go subConversationExclusion）
	if err := s.msgRepo.Create(context.Background(), m); err != nil {
		log.Printf("[subagent] save msg error (conv=%s): %v", s.convID[:8], err)
		return err
	}
	return nil
}

func (s *subAgentMsgSink) SaveUserMsg(content string) {
	s.create(&model.Message{
		ID:             uuid.New().String(),
		ConversationID: s.convID,
		UserID:         s.userID,
		Role:           "user",
		Content:        content,
	})
}

func (s *subAgentMsgSink) SaveAssistantMsg(msg llm.Message) {
	m := &model.Message{
		ID:             uuid.New().String(),
		ConversationID: s.convID,
		UserID:         s.userID,
		Role:           "assistant",
		Content:        msg.Content,
	}
	if len(msg.ToolCalls) > 0 {
		b, err := json.Marshal(msg.ToolCalls)
		if err == nil {
			s := string(b)
			m.ToolCallsJSON = &s
		}
	}
	if msg.ReasoningContent != "" {
		rc := msg.ReasoningContent
		m.ReasoningContent = &rc
	}
	if msg.EncryptedContent != "" {
		ec := msg.EncryptedContent
		m.EncryptedContent = &ec
	}
	// token 用量进 Extra（msgDebug「Token 用量」条），request_json 留给异步 sink 刷盘
	if msg.Usage != nil {
		SetUsage(m, msg.Usage)
	}
	m.RequestJSON = msg.RequestJSON
	if err := s.create(m); err != nil {
		return
	}
	// 消息落库成功后才异步刷 request_json（避免对不存在的行做无效 UPDATE），镜像主聊天 saveAssistantMsgWithFlags
	if s.debugPersistJSON && m.RequestJSON != nil {
		s.debugSink.Submit(m.ID, m.RequestJSON)
	}
}

func (s *subAgentMsgSink) SaveToolMsg(toolCallID, content string) {
	tcid := toolCallID
	s.create(&model.Message{
		ID:             uuid.New().String(),
		ConversationID: s.convID,
		UserID:         s.userID,
		Role:           "tool",
		Content:        content,
		ToolCallID:     &tcid,
		IsInternal:     true,
	})
}

// RunSubAgent 实现 tool.SubAgentRunner：创建子会话 → MiniReAct 独立循环 →
// 结果（含超时/失败的部分成果）返回给 task 工具。
func (o *Orchestrator) RunSubAgent(ctx context.Context, opts *tool.SubAgentRunOptions) *tool.SubAgentRunResult {
	// 步骤 0 — 类型查表分派（prompt/白名单/maxToolResult/客户端要求）
	spec, ok := subagentSpecs[opts.SubAgentType]
	if !ok {
		return &tool.SubAgentRunResult{
			Success: false,
			Error:   fmt.Sprintf("未知子 agent 类型: %s（可用：web_explore、file_explore、file_edit、user_context）", opts.SubAgentType),
		}
	}

	// 步骤 1 — 深度检查（写死 ≤1 层：主会话可派子会话，子会话不可再派）
	depth := 0
	currentID := opts.ParentConvID
	for {
		parent, err := o.subConvRepo.FindByID(ctx, currentID)
		if err != nil || parent == nil || parent.ParentID == nil {
			break
		}
		depth++
		currentID = *parent.ParentID
	}
	if depth >= 1 {
		return &tool.SubAgentRunResult{
			Success: false,
			Error:   "已达到子任务深度限制（1层）。当前会话已是子任务，不可再派生于任务。请直接完成该调研。",
		}
	}

	// 步骤 2 — 获取主会话 UserID
	mainConv, err := o.subConvRepo.FindByID(ctx, opts.ParentConvID)
	if err != nil || mainConv == nil {
		return &tool.SubAgentRunResult{Success: false, Error: "无法获取父会话信息"}
	}
	userID := mainConv.UserID

	// 步骤 3 — 客户端硬要求（web_explore/file_explore 都依赖 macOS 客户端，不降级）：
	//   - clientBridge 为 nil = 接线 bug（appinit 全局注入，prod 永不 nil）
	//   - 请求未携带客户端工具 = 客户端离线/Web 前端，直接报错，不再退化为无工具空转
	//   - 客户端在线但没提供所需工具组（如 file_explore 但客户端无 fs 工具）→ 同样报错
	// 全部放在创建子会话之前，避免错误路径留下孤儿子会话。
	agentClientTools := toClientTools(opts.ClientTools)
	clientBridge := o.clientBridge
	// user_context 纯服务端不依赖客户端桥：仅 requiresClient 的 spec 才要求桥与客户端工具
	if spec.requiresClient && clientBridge == nil {
		return &tool.SubAgentRunResult{
			Success: false,
			Error:   "客户端工具桥未就绪（接线错误），子任务无法执行。请稍后重试。",
		}
	}
	if spec.requiresClient && len(agentClientTools) == 0 {
		return &tool.SubAgentRunResult{
			Success: false,
			Error:   fmt.Sprintf("子任务 %s 需要 macOS 客户端在线（当前请求未携带客户端工具）。请先打开 Mac 客户端再发起该任务。", opts.SubAgentType),
		}
	}
	clientDefs := filterClientToolsByFuncWhitelist(buildClientToolDefs(agentClientTools, o.registry), spec.clientWhitelist)
	if spec.clientWhitelist != nil && len(clientDefs) == 0 {
		return &tool.SubAgentRunResult{
			Success: false,
			Error:   fmt.Sprintf("客户端未提供子任务 %s 所需的本地工具（%s），无法执行。", opts.SubAgentType, clientToolGroupNames(spec.clientWhitelist)),
		}
	}

	// 步骤 4 — 复用子会话（task_id 续跑）或新建子 Conversation。
	// 列表不可见：ListByUser 已过滤 parent_id IS NULL。
	// 校验失败（不存在/跨用户/跨主会话/类型不符）→ 报错，不静默新建：
	// 静默新建会让"看似续跑实则重启"的误用无声发生，报错让主 LLM 去掉 task_id 重试。
	// 绝不加载他人会话数据，无泄漏面。
	var subConv *model.Conversation
	reused := false
	if opts.TaskID != "" {
		sub, err := o.subConvRepo.FindByID(ctx, opts.TaskID)
		if err != nil {
			log.Printf("[subagent] task_id=%q 查询子会话失败: %v", opts.TaskID, err)
			return &tool.SubAgentRunResult{
				Success: false,
				Error:   fmt.Sprintf("查询子会话 %q 失败: %v", opts.TaskID, err),
			}
		}
		if sub != nil {
			extra, err := o.subConvRepo.GetExtra(ctx, sub.ID)
			if err != nil {
				log.Printf("[subagent] task_id=%q 读取子会话扩展失败: %v", opts.TaskID, err)
				return &tool.SubAgentRunResult{
					Success: false,
					Error:   fmt.Sprintf("读取子会话 %q 的扩展信息失败: %v", opts.TaskID, err),
				}
			}
			if sub.UserID == userID && sub.ParentID != nil && *sub.ParentID == opts.ParentConvID &&
				extra != nil && extra.SubAgentType == opts.SubAgentType {
				subConv = sub
				reused = true
			}
		}
		if subConv == nil {
			log.Printf("[subagent] task_id=%q 不可复用（不存在/越权/类型不符），报错返回", opts.TaskID)
			return &tool.SubAgentRunResult{
				Success: false,
				Error:   fmt.Sprintf("task_id=%q 不可复用（不存在、不属于当前会话，或类型不符），请去掉 task_id 重新发起新任务", opts.TaskID),
			}
		}
	}
	if subConv == nil {
		extraJSON, _ := json.Marshal(&model.ConversationExtra{SubAgentType: opts.SubAgentType})
		subConv = &model.Conversation{
			ID:       uuid.New().String(),
			UserID:   userID,
			Title:    fmt.Sprintf("%s (%s)", opts.Description, opts.SubAgentType),
			ParentID: &opts.ParentConvID,
			Extra:    string(extraJSON),
			Mode:     model.ConvModeWork,
		}
		if err := o.subConvRepo.Create(ctx, subConv); err != nil {
			return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("创建子会话失败: %v", err)}
		}
	}

	// 同子会话串行执行：并发续跑同一 task_id 时互斥（防消息乱序/重复）。
	defer o.lockSubAgent(subConv.ID)()

	// 续跑时加载子会话历史作为 MiniReAct 初始消息（budget 截断见 loadSubAgentHistory）
	var initialMsgs []llm.Message
	if reused {
		initialMsgs = loadSubAgentHistory(ctx, o.subMsgRepo, subConv.ID)
		log.Printf("[subagent] resume sub-conversation %s (history=%d msgs)", subConv.ID, len(initialMsgs))
	}

	// 步骤 5 — 构建工具定义（服务端 + 客户端分别按白名单过滤，客户端按函数粒度）
	tools := o.registry.GetLLMToolsFiltered(spec.serverWhitelist)
	tools = append(tools, clientDefs...)
	// ask_user 注入：仅当客户端在线（ClientTools 非空）时——无浏览器场景 ask_user 无意义。
	// 注意：def 必须同时进入 tools（LLM 可见）与 ClientTools（MiniReAct clientIdx 分发索引），
	// 缺一不可——只加 def 会导致 LLM 能调用但分发路由不到客户端（"未找到工具 'ui'"）。
	tools, agentClientTools = appendAskUserTool(tools, agentClientTools)

	// 步骤 6 — 构造 MiniReAct（复用既有组件，含强制收敛轮/工具日志/事件回调）
	maxIter := o.subAgentMaxIterations
	if maxIter <= 0 {
		maxIter = 20 // 兜底防死循环（timeout 才是真实预算）
	}
	timeout := o.subAgentTimeout
	if timeout <= 0 {
		timeout = 600 * time.Second
	}
	react := NewMiniReAct(&MiniReActConfig{
		Client:           o.flashClient, // 子 agent 固定 Flash
		Tools:            tools,
		ToolRegistry:     o.registry,
		SystemPrompt:     buildSubAgentSystemPrompt(spec, maxIter, int(timeout.Seconds())),
		UserID:           userID,
		ConvID:           subConv.ID,
		MaxIterations:    maxIter, // 主循环 maxIter-1 轮 + 1 轮强制收敛（MiniReAct 内置）
		MaxToolResult:    spec.maxToolResult,
		Caller:           "subagent:" + opts.SubAgentType,
		Activity:         o.activity,
		FinalRoundPrompt: subAgentFinalRoundPrompt, // 子 agent 专用：列出未完成事项供续跑判断
		InitialMessages:  initialMsgs,              // 续跑种子历史（空 = 全新任务）
		SubAgent: SubAgentExt{
			ClientTools:       agentClientTools,
			ClientBridge:      clientBridge,
			ClientToolTimeout: o.clientToolTimeout,
			TurnConvID:        opts.ParentConvID, // 继承父会话 + 父 turn（subagent 不新开 turn）
			TurnID:            opts.TurnID,
			AllowedTools:      buildAllowedTools(spec),
			Tainted:           opts.Tainted, // 父 Run 已 tainted：子 agent 的写也要确认
			MsgSink:           &subAgentMsgSink{msgRepo: o.subMsgRepo, convID: subConv.ID, userID: userID, debugPersistJSON: o.debugPersistJSON, debugSink: o.debugJSONSink},
		},
		OnEvent: o.makeSubAgentForwarder(opts.MainEvents, subConv.ID, opts.Description),
	})

	// 子任务活动面板：start 事件
	if opts.MainEvents != nil {
		o.sendEvent(opts.MainEvents, &llm.StreamEvent{Type: "subagent", Content: subAgentEventJSON(subConv.ID, opts.Description, "start", "", "started")})
	}

	// 步骤 8 — 超时控制与执行（成本中心：子循环 LLM 调用记 main_chat/sub_agent_run）
	// timeout 兜底已在步骤 6 归一（与 system prompt 预算文案同源）
	subCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	subCtx = llmcost.WithScenario(subCtx, llmcost.Scenario{
		Category:    llmcost.CategoryMainChat,
		SubCategory: llmcost.SubSubAgentRun,
		UserID:      userID,
		ConvID:      subConv.ID,
		Meta: map[string]interface{}{
			"subagent_type": opts.SubAgentType,
			"description":   opts.Description,
		},
	})

	// 子任务结束（completed/timeout/failed 三态）：
	// 1) 发 end 事件给活动面板；2) 关闭本次循环打开的全部浏览器标签（只清自己的）；
	// 3) 执行结果写回子会话 Extra（Admin 子任务列表展示「执行的怎么样」）。
	var result *MiniReActResult
	endState := "completed"
	endSummary := ""
	taskStartID, taskEndID := "", ""
	defer func() {
		// task.ended（区间终）：与 task.spawned 靠 pair_id 互指；timeout/failed 都归 outcome=failed，error_type 区分。
		if taskStartID != "" {
			outcome, errType := activity.OutcomeCompleted, ""
			switch endState {
			case "completed":
			case "timeout":
				outcome, errType = activity.OutcomeFailed, "timeout"
			default:
				outcome, errType = activity.OutcomeFailed, "subagent_error"
			}
			o.emitSubAgentTask(ctx, activity.TypeTaskEnded, taskEndID, taskStartID, subConv.ID, opts.ParentConvID, opts.TurnID, outcome, errType, map[string]any{"task_id": subConv.ID})
		}
		if opts.MainEvents != nil {
			o.sendEvent(opts.MainEvents, &llm.StreamEvent{Type: "subagent", Content: subAgentEventJSON(subConv.ID, opts.Description, "end", endSummary, endState)})
		}
		if o.clientBridge != nil && result != nil && len(result.ToolCallLog) > 0 {
			o.cleanupSubAgentTabs(opts.MainEvents, userID, subConv.ID, opts.ParentConvID, opts.TurnID, result.ToolCallLog)
		}
		var errMsg string
		if err != nil {
			errMsg = err.Error()
		}
		state := endState
		if uerr := o.subConvRepo.UpdateExtraField(ctx, subConv.ID, func(extra *model.ConversationExtra) {
			extra.SubAgentResult = &model.SubAgentResult{State: state, Error: errMsg, EndedAt: time.Now()}
		}); uerr != nil {
			log.Printf("[subagent] persist result state error (conv=%s): %v", subConv.ID[:8], uerr)
		}
	}()

	// task.spawned（区间起）：父 = 那次 tool.call.started，biz_key = task_id。
	if o.activity != nil {
		taskStartID, taskEndID = uuid.NewString(), uuid.NewString()
		o.emitSubAgentTask(ctx, activity.TypeTaskSpawned, taskStartID, taskEndID, subConv.ID, opts.ParentConvID, opts.TurnID, "", "", map[string]any{
			"task_id":         subConv.ID,
			"description_len": len(opts.Description),
		})
	}

	result, err = react.Run(subCtx, opts.Prompt)
	if err == nil {
		endState = "completed"
		endSummary = truncateToolResult(result.FinalContent, 200)
		return &tool.SubAgentRunResult{
			Success: true,
			State:   "completed",
			Text:    result.FinalContent,
			ConvID:  subConv.ID,
		}
	}

	// 步骤 9 — 超时/失败部分结果组装（不丢调研成果）
	state := "failed"
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(subCtx.Err(), context.DeadlineExceeded) {
		state = "timeout"
	}
	endState = state
	endSummary = truncateToolResult(summarizeToolCallLog(result.ToolCallLog), 200)
	return &tool.SubAgentRunResult{
		Success: false,
		State:   state,
		Error:   fmt.Sprintf("子任务%s: %v", state, err),
		Text:    summarizeToolCallLog(result.ToolCallLog),
		ConvID:  subConv.ID,
	}
}

// emitSubAgentTask 发 task.spawned/ended（服务端子任务区间事件，附表 A）。
// 父 = 那次 tool.call.started（无则回到本 turn 的 chat.turn.started）；biz_key = task_id；
// pair_id 让起止互指（两端 event_id 由调用方预先分配）。outcome/errType 空 = 区间起。
func (o *Orchestrator) emitSubAgentTask(ctx context.Context, typ, eventID, pairID, taskID, convID, turnID, outcome, errType string, attrs map[string]any) {
	if o.activity == nil {
		return
	}
	turn, hasTurn := activity.TurnFromContext(ctx)
	trigger := activity.TriggerBatch
	if hasTurn || turnID != "" {
		trigger = activity.TriggerManual
	}
	parent := turn.StartEventID
	if id, ok := activity.ToolCallFromContext(ctx); ok {
		parent = id
	}
	o.activity.Emit(activity.Event{
		Type:           typ,
		EventID:        eventID,
		OccurredAt:     time.Now(),
		Actor:          activity.ActorAssistant,
		Trigger:        trigger,
		Outcome:        outcome,
		ErrorType:      errType,
		ConversationID: convID,
		TurnID:         turnID,
		BizKey:         taskID,
		ParentEventID:  parent,
		PairID:         pairID,
		Attrs:          attrs,
	})
}

// subagentHistoryBudgetChars — 续跑历史总字符预算（rune）。超限从最旧开始丢，
// 且保留下界必须是 user 消息（避免 tool 结果/assistant tool_calls 被拆成孤儿、破坏原生 FC 回放）。
// ponytail: 固定 40000 rune 启发式上限；续跑多轮后历史若挤占系统/工具定义空间，
// 升级路径是 token 级预算或压缩（对齐 opencode compaction），本期不做。
const (
	subagentHistoryBudgetChars = 40000
	subagentHistoryMsgLimit    = 100
)

// loadSubAgentHistory 从 DB 加载子会话最近消息转为 llm.Message（续跑种子，时间正序）。
// 按字符预算从最旧丢弃，保留下界为用户消息。
func loadSubAgentHistory(ctx context.Context, msgRepo *service.MessageRepo, convID string) []llm.Message {
	msgs, err := msgRepo.ListByConversationRecent(ctx, convID, subagentHistoryMsgLimit)
	if err != nil || len(msgs) == 0 {
		return nil
	}
	total := 0
	for i := range msgs {
		total += utf8.RuneCountInString(msgs[i].Content)
	}
	start := 0
	for start < len(msgs) && (total > subagentHistoryBudgetChars || msgs[start].Role != "user") {
		total -= utf8.RuneCountInString(msgs[start].Content)
		start++
	}
	out := make([]llm.Message, 0, len(msgs)-start)
	for _, m := range msgs[start:] {
		lm := llm.Message{ID: m.ID, Role: m.Role, Content: m.Content}
		if m.ReasoningContent != nil {
			lm.ReasoningContent = *m.ReasoningContent
		}
		if m.EncryptedContent != nil {
			lm.EncryptedContent = *m.EncryptedContent
		}
		if m.ToolCallID != nil {
			lm.ToolCallID = *m.ToolCallID
		}
		if m.ToolCallsJSON != nil {
			var tcs []llm.ToolCall
			if err := json.Unmarshal([]byte(*m.ToolCallsJSON), &tcs); err == nil {
				lm.ToolCalls = tcs
			}
		}
		out = append(out, lm)
	}
	return out
}

// lockSubAgent 获取指定子会话的执行互斥锁并返回解锁函数。
// ponytail: 进程内存锁，条目随子会话数增长（量级小）；需跨进程/实例时
// 升级路径是 DB 行锁或子会话状态机，本期不做。
func (o *Orchestrator) lockSubAgent(convID string) func() {
	actual, _ := o.subAgentLocks.LoadOrStore(convID, &sync.Mutex{})
	m := actual.(*sync.Mutex)
	m.Lock()
	return m.Unlock
}

// toClientTools 将 tool.ClientToolInfo 转换为 agent.ClientTool。
func toClientTools(infos []tool.ClientToolInfo) []ClientTool {
	if len(infos) == 0 {
		return nil
	}
	out := make([]ClientTool, len(infos))
	for i, ct := range infos {
		out[i] = ClientTool{
			ServerName:  ct.ServerName,
			Name:        ct.Name,
			Description: ct.Description,
			Parameters:  ct.Parameters,
			IsReadOnly:  ct.IsReadOnly,
		}
	}
	return out
}

// makeSubAgentForwarder 构造子循环事件 → 主 SSE 的转发器。
// 子任务活动面板（SubagentPanel）专用：统一发 subagent 事件（JSON 含 conv_id/description/
// type/content），客户端按 conv_id 归集；client_tool_call 保持原通道阻塞送达（浏览器指令 +
// ask_user 必须到客户端）。
// 返回 bool：false 仅用于 client_tool_call 转发超时（5s 未送达）——MiniReAct mustSend
// 据此立即失败，不再白等整个客户端工具预算（并行任务高事件率下事件可能因 channel 满被丢）。
// 子循环执行期间主循环阻塞于 wg.Wait，无串台风险。
func (o *Orchestrator) makeSubAgentForwarder(mainEvents chan<- *llm.StreamEvent, convID, description string) func(*llm.StreamEvent) bool {
	if mainEvents == nil {
		// replay/测试场景：无主 SSE，全部丢弃
		return func(*llm.StreamEvent) bool { return true }
	}
	return func(evt *llm.StreamEvent) bool {
		switch evt.Type {
		case "client_tool_call":
			select {
			case mainEvents <- evt:
				return true
			case <-time.After(5 * time.Second):
				log.Printf("[subagent] client_tool_call forward timeout (main SSE full?)")
				return false
			}
		case "status", "tool_call", "tool_result":
			o.sendEvent(mainEvents, &llm.StreamEvent{Type: "subagent", Content: subAgentEventJSON(convID, description, evt.Type, evt.Content, "")})
		case "mini_react:status":
			o.sendEvent(mainEvents, &llm.StreamEvent{Type: "subagent", Content: subAgentEventJSON(convID, description, "status", evt.Content, "")})
		case "mini_react:tool_call", "mini_react:tool_result":
			o.sendEvent(mainEvents, &llm.StreamEvent{Type: "subagent", Content: subAgentEventJSON(convID, description, strings.TrimPrefix(evt.Type, "mini_react:"), evt.Content, "")})
			// mini_react:thought / mini_react:done / mini_react:error → 丢弃（不暴露子循环内部）
		}
		return true
	}
}

// subAgentEvent — 子任务活动面板 SSE 事件。
// type: start | end | status | tool_call | tool_result；start/end 带 state。
type subAgentEvent struct {
	ConvID      string `json:"conv_id"`
	Description string `json:"description"`
	Type        string `json:"type"`
	Content     string `json:"content"`
	State       string `json:"state,omitempty"`
}

func subAgentEventJSON(convID, description, evtType, content, state string) string {
	b, _ := json.Marshal(subAgentEvent{
		ConvID: convID, Description: description,
		Type: evtType, Content: content, State: state,
	})
	return string(b)
}

// summarizeToolCallLog 将子循环工具调用日志组装为摘要文本（超时/失败时回传主 LLM 的部分成果）。
// 每条：tool.function → 成功/失败 + 结果截断 ~500 字符；总预算 ~4000 字符。
func summarizeToolCallLog(logs []ToolCallLog) string {
	if len(logs) == 0 {
		return "（子任务提前结束，尚未产生工具调用结果）"
	}
	const perLine = 500
	const totalBudget = 4000
	var buf strings.Builder
	for i, tc := range logs {
		line := fmt.Sprintf("[%d] %s.%s → ", i+1, tc.Tool, tc.Function)
		if tc.Result != nil && tc.Result.Success {
			line += "成功: " + truncateToolResult(string(tc.Result.Data), perLine)
		} else if tc.Result != nil {
			line += "失败: " + truncateToolResult(tc.Result.Error, perLine)
		} else {
			line += "无结果"
		}
		buf.WriteString(line)
		buf.WriteString("\n")
		if buf.Len() >= totalBudget {
			break
		}
	}
	return truncateToolResult(buf.String(), totalBudget)
}

// subAgentOpenedBrowserTabs 判断子循环是否调用过浏览器 open（无论成功与否）。
// 不能用「open 成功结果里的 tabId」判断：加载失败/被拦截页的结果是 error、无 tabId，
// 但标签已经入池，必须一并清理。
func subAgentOpenedBrowserTabs(logs []ToolCallLog) bool {
	for _, tc := range logs {
		if tc.Tool == "browser" && tc.Function == "agent_browser_open" {
			return true
		}
	}
	return false
}

// cleanupSubAgentTabs 子任务结束时按 owner 批量关闭本次循环打开的浏览器标签。
// 复用客户端工具协议（agent_browser_close 的 owner 语义），一次调用覆盖全部——含加载失败/
// 被拦截页（其结果无 tabId，逐个关闭会漏）。失败（tab 已关/客户端断连）忽略，客户端
// housekeeping 兜底。owner 必须透传（executeClientTool 会写入 payload）。
func (o *Orchestrator) cleanupSubAgentTabs(mainEvents chan<- *llm.StreamEvent, userID string, convID string, turnConvID string, turnID string, logs []ToolCallLog) {
	if !subAgentOpenedBrowserTabs(logs) {
		return
	}
	timeout := o.subAgentCleanupTimeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	log.Printf("[subagent] cleanup: closing tabs by owner subagent:%s", convID)
	args, _ := json.Marshal(map[string]string{})
	_, _ = o.executeClientTool(ctx, mainEvents, userID, turnConvID, turnID,
		tool.ToolCall{Tool: "browser", Function: "agent_browser_close", Args: args}, model.ConvModeWork, "subagent:"+convID, false)
}
