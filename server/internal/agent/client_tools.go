package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"xhan-helper/internal/activity"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

// ClientTool — 客户端（Mac App）上报的本地 MCP 工具定义
type ClientTool struct {
	ServerName  string                 `json:"server_name"` // MCP server 分组名，如 "browser"
	Name        string                 `json:"name"`        // MCP 原始工具名，如 "browser_navigate"
	Description string                 `json:"description"`
	Parameters  map[string]interface{} `json:"parameters"`   // JSON Schema，透传
	IsReadOnly  bool                   `json:"is_read_only"` // 只读标记。
	// 组级描述（可选）：同一 server_name 取首个非空作为 ToolDefinition.Description；
	// 缺省回退「Mac 客户端本地工具（组名）」。客户端须保证同一组内该字段字节稳定。
	ServerDescription string `json:"server_description"`
	// 注：plan 模式默认全量禁用客户端工具，唯一例外是 fs 的 glob/grep/read 只读函数
	// （服务端 planModeClientToolFuncs 白名单，不依赖此字段——浏览器把部分写操作也标了只读）。
	// 客户端工具在客户端本地执行，服务端无法拦截执行本身，但分派前（executeConcurrently）会按会话模式拦断。
}

// maxClientTools — 单次请求客户端工具数量上限，防 prompt 膨胀
const maxClientTools = 50

// —— 客户端工具结果预算链（单一来源，勿在别处再定义大小魔数）——
//
//	DB 硬底线:  messages.content TEXT（MySQL 64KB 字节）
//	  ↓ 留 3x 余量（JSON 转义膨胀 + 多字节字符 + 消息信封）
//	注入/落库预算: clientToolInjectBudgetBytes = 20000 字节
//	  ↓ 随 client_tool_call 事件下发（result_budget_bytes 字段）
//	客户端分页:  每页序列化后 ≤ 预算，超大结果走 result_read_more 续读
//	  ↓ 传输护栏（独立维度，防恶意/失控 payload）
//	HTTP 上限:  controller.maxClientToolResultBytes = 256KB
//
// 正常流程下客户端按下发预算分页，服务端截断兜底永不触发；
// 触发即说明客户端未按协议（旧版本客户端），normalizeClientToolData 会打告警日志。
const clientToolInjectBudgetBytes = 20000

// maxClientToolErrorChars — 客户端回传 error 字段的截断上限（字节）。
// 仅作为防御性上限，正常客户端错误信息不应超此长度。
const maxClientToolErrorChars = 2000

// maxClientToolGroupDescRunes — 客户端上报的组级描述（server_description）的截断上限（字符）。
// 防御性：正常客户端只发一行短描述；超长/换行会污染系统 prompt 里的客户端工具目录。
const maxClientToolGroupDescRunes = 200

// clientToolHeartbeatInterval — 等待客户端执行期间的 SSE 心跳间隔，防止长时间静默被代理掐断
const clientToolHeartbeatInterval = 15 * time.Second

// buildClientToolDefs 校验客户端工具并按 server_name 分组为 llm.ToolDefinition。
// 校验规则（不合格跳过 + 日志）：
//   - server_name / name 为空
//   - server_name 与 registry 现有工具名冲突（防劫持服务端工具）
//   - server_name 或 name 含 "__"（破坏扁平名 LastIndex 拆分）
//   - server_name+name 重复（防扁平名重复导致 LLM API 报错）
//   - 总数超过 maxClientTools 的部分丢弃
func buildClientToolDefs(clientTools []ClientTool, registry *tool.Registry) []llm.ToolDefinition {
	if len(clientTools) == 0 {
		return nil
	}
	if len(clientTools) > maxClientTools {
		log.Printf("[orch] client_tools truncated: %d > %d", len(clientTools), maxClientTools)
		clientTools = clientTools[:maxClientTools]
	}

	grouped := make(map[string][]llm.FuncDef)
	groupDesc := make(map[string]string) // server_name → 组级描述（首个非空）
	seen := make(map[string]bool)
	var order []string
	for _, ct := range clientTools {
		if ct.ServerName == "" || ct.Name == "" {
			log.Printf("[orch] client tool skipped: empty server_name or name (%q.%q)", ct.ServerName, ct.Name)
			continue
		}
		if strings.Contains(ct.ServerName, "__") || strings.Contains(ct.Name, "__") {
			log.Printf("[orch] client tool skipped: name contains reserved separator __ (%s.%s)", ct.ServerName, ct.Name)
			continue
		}
		if registry.Has(ct.ServerName) {
			log.Printf("[orch] client tool skipped: server_name conflicts with server tool (%s)", ct.ServerName)
			continue
		}
		flatName := ct.ServerName + "__" + ct.Name
		if seen[flatName] {
			log.Printf("[orch] client tool skipped: duplicate name (%s.%s)", ct.ServerName, ct.Name)
			continue
		}
		seen[flatName] = true
		if _, ok := grouped[ct.ServerName]; !ok {
			order = append(order, ct.ServerName)
		}
		if groupDesc[ct.ServerName] == "" && ct.ServerDescription != "" {
			groupDesc[ct.ServerName] = sanitizeGroupDescription(ct.ServerDescription)
		}
		grouped[ct.ServerName] = append(grouped[ct.ServerName], llm.FuncDef{
			Name:        ct.Name,
			Description: ct.Description,
			Parameters:  ct.Parameters,
		})
	}

	// 按 server_name 排序 + 组内函数按名排序，保证同集合请求的 tools 数组字节稳定
	// （客户端上报顺序可能随连接状态变化，排序后与缓存前缀对齐）
	sort.Strings(order)
	defs := make([]llm.ToolDefinition, 0, len(order))
	for _, name := range order {
		funcs := grouped[name]
		sort.Slice(funcs, func(i, j int) bool { return funcs[i].Name < funcs[j].Name })
		desc := groupDesc[name]
		if desc == "" {
			desc = "Mac 客户端本地工具（" + name + "）"
		}
		defs = append(defs, llm.ToolDefinition{
			Name:        name,
			Description: desc,
			Functions:   funcs,
		})
	}
	return defs
}

// sanitizeGroupDescription — 客户端组级描述的防御性清洗：换行/回车归一为空格（防污染系统 prompt
// 的目录行结构），超长按字符截断并打日志。
func sanitizeGroupDescription(s string) string {
	s = strings.NewReplacer("\r\n", " ", "\r", " ", "\n", " ").Replace(s)
	if r := []rune(s); len(r) > maxClientToolGroupDescRunes {
		log.Printf("[orch] client tool group description truncated: %d > %d runes", len(r), maxClientToolGroupDescRunes)
		s = string(r[:maxClientToolGroupDescRunes])
	}
	return s
}

// clientToolIndex 构建 server_name → true 的分发索引（复用 buildClientToolDefs 的校验口径）。
// 返回 nil 表示本次请求没有客户端工具。
func clientToolIndex(clientTools []ClientTool, registry *tool.Registry) map[string]bool {
	defs := buildClientToolDefs(clientTools, registry)
	if len(defs) == 0 {
		return nil
	}
	idx := make(map[string]bool, len(defs))
	for _, d := range defs {
		idx[d.Name] = true
	}
	return idx
}

// filterSubAgentOnlyClientTools 剔除仅 subAgent 可用的客户端工具组（work 模式主循环视角）。
// work 模式对 LLM 隐藏这些组（目录/defs/分发索引/expose 校验均剔除）；plan 模式不调用本函数，
// 改为走 planAllowedClientTools 的 fs 只读白名单。
// 子循环经 task 工具透传的 ec.ClientTools 保持完整，不受影响。groups 为空 = 不限制（默认）。
func filterSubAgentOnlyClientTools(cs []ClientTool, groups []string) []ClientTool {
	if len(cs) == 0 || len(groups) == 0 {
		return cs
	}
	out := make([]ClientTool, 0, len(cs))
	for _, c := range cs {
		if slices.Contains(groups, c.ServerName) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// filterSubAgentOnlyClientToolInfos 同上的 tool.ClientToolInfo 版本（clientGroups 构建用）。
func filterSubAgentOnlyClientToolInfos(cs []tool.ClientToolInfo, groups []string) []tool.ClientToolInfo {
	if len(cs) == 0 || len(groups) == 0 {
		return cs
	}
	out := make([]tool.ClientToolInfo, 0, len(cs))
	for _, c := range cs {
		if slices.Contains(groups, c.ServerName) {
			continue
		}
		out = append(out, c)
	}
	return out
}

// planModeClientToolFuncs — 计划模式放行的客户端函数白名单（仅本地文件读取）。
// 不依赖客户端的 is_read_only：BrowserToolProvider 把 click/fill 等写操作也标成了只读，
// 按标记放行等于让计划模式操作浏览器。服务端按 server_name + 函数名显式收窄。
//
// shortcut: 只按 server_name 字符串匹配——用户若把 MCP server 命名成 "fs" 且函数名恰好是
// glob/grep/read，也会被放行；升级点是需要区分内置 fs 与 MCP 来源时改用来源标记。
var planModeClientToolFuncs = map[string]map[string]bool{
	"fs": {"glob": true, "grep": true, "read": true},
}

// planAllowedClientTools 过滤出计划模式可用的客户端工具函数（fs 的 glob/grep/read）。
func planAllowedClientTools(cs []ClientTool) []ClientTool {
	if len(cs) == 0 {
		return nil
	}
	out := make([]ClientTool, 0, len(cs))
	for _, c := range cs {
		if planAllowsClientTool(c.ServerName, c.Name) {
			out = append(out, c)
		}
	}
	return out
}

// planAllowsClientTool 判断某个客户端函数在计划模式下是否放行。
func planAllowsClientTool(serverName, funcName string) bool {
	return planModeClientToolFuncs[serverName][funcName]
}

// mainLoopClientTools — 主循环可见的客户端工具集合。
// work：剔除 subAgent-only 组（默认名单为空，即全部可见，包括 fs/shell），维持渐进暴露；
// plan：只放行 fs 只读三函数，其余（含 shell/browser）一律不可见。
func mainLoopClientTools(cs []ClientTool, subAgentOnlyGroups []string, mode string) []ClientTool {
	if model.ModeRestrictsTools(mode) {
		return planAllowedClientTools(cs)
	}
	return filterSubAgentOnlyClientTools(cs, subAgentOnlyGroups)
}

// mainOwner 主循环的标签归属（客户端据此做标签隔离与用户标签写入授权的任务级缓存）。
// 必须按会话隔离：恒定的 "main" 会让客户端 userTabGrants（按 owner 缓存、App 运行期不清理）
// 从"每任务一次确认"退化成"每 App 运行期一次确认"——首个会话点过允许后，后续所有会话
// 对用户标签的写操作不再弹确认。与子任务 "subagent:<convID>" 同构。
func mainOwner(convID string) string {
	return "main:" + convID
}

// clientToolGroupMap 构建 server_name → 函数名集合 索引（makeExposeFn 校验用）。
// 用原始上报数据即可：buildClientToolDefs 会拒绝的非法条目（__ 分隔符/与 registry 冲突），
// 即使被暴露，filterExposedFuncDefs 也匹配不到定义，自然不注入——无害发散，不额外校验。
func clientToolGroupMap(infos []tool.ClientToolInfo) map[string]map[string]bool {
	if len(infos) == 0 {
		return nil
	}
	m := make(map[string]map[string]bool)
	for _, ct := range infos {
		if ct.ServerName == "" || ct.Name == "" {
			continue
		}
		if m[ct.ServerName] == nil {
			m[ct.ServerName] = make(map[string]bool)
		}
		m[ct.ServerName][ct.Name] = true
	}
	return m
}

// clientToolCatalog 生成客户端工具目录文本（组名+描述+函数名，无 schema）。
// 复用 buildClientToolDefs 的校验/排序，保证目录与可注入定义一致、字节稳定。
// 客户端工具不再无条件下发后，这是 LLM 发现客户端工具的唯一渠道。defs 为空返回 ""。
func clientToolCatalog(clientTools []ClientTool, registry *tool.Registry) string {
	defs := buildClientToolDefs(clientTools, registry)
	if len(defs) == 0 {
		return ""
	}
	var buf bytes.Buffer
	buf.WriteString("客户端工具组（Mac 客户端在线时可用，同样按需启用：先调用 expose_tools.enable，启用后下一轮即可直接调用）：\n")
	for _, d := range defs {
		buf.WriteString(fmt.Sprintf("- %s: %s\n", d.Name, d.Description))
		names := make([]string, len(d.Functions))
		for i, f := range d.Functions {
			names[i] = f.Name
		}
		buf.WriteString(fmt.Sprintf("  函数: %s\n", strings.Join(names, ", ")))
	}
	return buf.String()
}

// buildAskUserDef 构造 ui server 的 ask_user 工具定义（子循环注入用）。
// ask_user 是"用户介入"特殊客户端工具：仅 subAgent 可见，主循环 defs 不含它——
// 由 RunSubAgent 注入 SubAgentExt.ClientTools，客户端 handleClientToolCall 识别
// ui__ask_user 走 AskUserBar 分支（弹条 + 系统通知 + 等待用户 ok/deny）。
func buildAskUserDef() llm.ToolDefinition {
	return llm.ToolDefinition{
		Name:        "ui",
		Description: "Mac 客户端 UI 工具",
		Functions: []llm.FuncDef{
			{
				Name:        "ask_user",
				Description: "必须用户介入时调用：请求用户处理浏览器页面上的问题（如验证码、登录墙）。用户确认后继续当前操作；用户跳过或超时后必须换方案（换来源/跳过该页），不得重复请求同一动作。一次只请求一个动作，message 必须指明哪个页面/tab。",
				Parameters: map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"message": map[string]interface{}{
							"type":        "string",
							"description": "展示给用户的话术，须指明页面/tab（如『XX 网站的验证码，请处理』）",
						},
					},
					"required": []interface{}{"message"},
				},
			},
		},
	}
}

// appendAskUserTool 客户端在线（ClientTools 非空）时注入 ui 工具（ask_user）。
// 同时返回更新后的 tools（LLM 可见 def）与 clientTools（MiniReAct clientIdx 分发索引）——
// 两者缺一不可：只加 def 会让 LLM 能调用但路由不到客户端（"未找到工具 'ui'"）。
func appendAskUserTool(tools []llm.ToolDefinition, clientTools []ClientTool) ([]llm.ToolDefinition, []ClientTool) {
	if len(clientTools) == 0 {
		return tools, clientTools
	}
	tools = append(tools, buildAskUserDef())
	clientTools = append(clientTools, ClientTool{
		ServerName:  "ui",
		Name:        "ask_user",
		Description: "请求用户介入（验证码/登录墙等）",
		Parameters: map[string]interface{}{
			"type": "object",
			"properties": map[string]interface{}{
				"message": map[string]interface{}{
					"type":        "string",
					"description": "展示给用户的话术",
				},
			},
			"required": []interface{}{"message"},
		},
		IsReadOnly: true,
	})
	return tools, clientTools
}

// toToolClientInfos 将 agent.ClientTool 转换为 tool.ClientToolInfo（ExecuteContext 注入用）。
// 普通工具无需使用；task 工具通过 ExecuteContext.ClientTools 透传给子循环。
func toToolClientInfos(clientTools []ClientTool) []tool.ClientToolInfo {
	if len(clientTools) == 0 {
		return nil
	}
	infos := make([]tool.ClientToolInfo, len(clientTools))
	for i, ct := range clientTools {
		infos[i] = tool.ClientToolInfo{
			ServerName:  ct.ServerName,
			Name:        ct.Name,
			Description: ct.Description,
			Parameters:  ct.Parameters,
			IsReadOnly:  ct.IsReadOnly,
		}
	}
	return infos
}

// normalizeClientToolData 保证客户端回传数据可安全序列化并控制体积。
// 正常流程下客户端按下发预算分页，此兜底应永不触发；
// 触发截断时打告警日志（说明客户端未按协议或为旧版本）。
//   - 超过 clientToolInjectBudgetBytes：截断后包装为 JSON 字符串（截断会破坏 JSON 结构，必须整体转义）
//   - 非法 JSON（客户端回传纯文本）：包装为 JSON 字符串
//   - 其余原样透传
func normalizeClientToolData(data json.RawMessage) json.RawMessage {
	if len(data) > clientToolInjectBudgetBytes {
		log.Printf("[orch] client tool result exceeded injection budget (%d > %d bytes) — fallback truncation triggered. The client should paginate via result_read_more.", len(data), clientToolInjectBudgetBytes)
		// 字节截断可能切在多字节字符中间，清理边界上的非法 UTF-8 再转义
		truncated := strings.ToValidUTF8(truncateToolResult(string(data), clientToolInjectBudgetBytes), "")
		wrapped, _ := json.Marshal(truncated)
		return wrapped
	}
	// json.Valid 不校验 UTF-8，坏字节能混过下面的 JSON 判断直达消息内容（MySQL 1366）。
	// 放在预算判定之后：替换字节会变长（1→3），可能把刚好在预算内的结果顶过阈值，
	// 打出一条「客户端未按协议」的误导日志。
	if !utf8.Valid(data) {
		log.Printf("[orch] client tool result contained invalid UTF-8 (%d bytes) — replaced bad bytes with U+FFFD", len(data))
		data = json.RawMessage(strings.ToValidUTF8(string(data), "\uFFFD"))
	}
	if !json.Valid(data) {
		wrapped, _ := json.Marshal(string(data))
		return wrapped
	}
	return data
}

// clientToolCaller — 客户端工具执行器（orchestrator / MiniReAct 共用，消除重复实现）。
type clientToolCaller struct {
	bridge   *ClientToolBridge
	timeout  time.Duration
	activity *activity.Store // 活动埋点 sink；nil = 不采集（tool.bridge.* 不发）
}

// Call 分派一次客户端工具调用，阻塞等待客户端回传。
// mustSend：指令类事件（client_tool_call）必须送达，由调用方保证阻塞语义（5s 兜底）；
// 返回 false 表示未送达（发送超时/ctx 取消），本方法据此判定客户端不可用。
// bestEffort：展示/心跳类事件，非阻塞丢失只影响展示。
// 返回 (result, unavailable)：unavailable=true 仅表示**送达失败（真断连）**，
// 调用方据此置位 fast-fail 标志；执行超时（事件已送达客户端但未回传）返回 unavailable=false——
// 客户端可能只是慢/排队，不应锁死整个任务。
func (cc *clientToolCaller) Call(
	ctx context.Context,
	mustSend func(*llm.StreamEvent) bool,
	bestEffort func(*llm.StreamEvent),
	userID string,
	call tool.ToolCall,
	mode string,
	owner string, // 标签归属：mainOwner(convID)（主循环，形如 "main:<convID>"）或 "subagent:<convID>"。客户端据此做标签隔离（list_tabs 标注 / close_tab 保护）与用户标签写入授权的任务级缓存
	convID string, // 会话 id（客户端子事件归组用，见设计篇 4.8）
	turnID string, // 本轮 turn id；后台任务为空
	tainted bool, // 本次 Run 是否已读过网页/浏览器等不可信内容；客户端据此强制高风险 sink 确认（全信任也不豁免）
) (*tool.Result, bool) {
	if cc.bridge == nil {
		// 接线 bug：请求携带了 client_tools 却没有注入桥，炸在明处
		panic("[clientToolCaller] bridge is nil but client tool call dispatched")
	}
	display := call.Tool + "." + call.Function
	flatName := call.Tool + "__" + call.Function

	// UI 展示事件（非阻塞，丢失只影响展示）
	call.Display = display
	tcJSON, _ := json.Marshal(call)
	bestEffort(&llm.StreamEvent{Type: "tool_call", Content: string(tcJSON)})

	callID := uuid.New().String()
	ch := cc.bridge.Register(callID, userID)
	defer cc.bridge.Unregister(callID)

	// 预分配 bridge.dispatched 的 event_id：客户端执行视角的 client.tool.exec.* 要挂它为父
	// （附表 A「客户端执行视角、真实耗时」）。采集关闭时不带该键（没有对应事件可挂）。
	bridgeEventID := ""
	if cc.activity != nil {
		bridgeEventID = uuid.NewString()
	}
	payloadMap := map[string]interface{}{
		"call_id":             callID,
		"tool_name":           flatName,
		"arguments":           call.Args,
		"result_budget_bytes": clientToolInjectBudgetBytes,
		"timeout_secs":        int(cc.timeout.Seconds()),
		"mode":                mode, // 会话模式，客户端可按需做二次拦截/展示
		"owner":               owner,
		"conversation_id":     convID,
		"turn_id":             turnID,
		"tainted":             tainted,
	}
	if bridgeEventID != "" {
		payloadMap["bridge_event_id"] = bridgeEventID
	}
	payload, err := json.Marshal(payloadMap)
	if err != nil {
		log.Printf("[clientToolCaller] client tool payload marshal error: %v", err)
		return &tool.Result{Success: false, Error: "客户端工具调用序列化失败"}, false
	}

	// 指令事件必须送达：阻塞发送 + 超时兜底（5s）
	if !mustSend(&llm.StreamEvent{Type: "client_tool_call", Content: string(payload)}) {
		if ctx.Err() != nil {
			return &tool.Result{Success: false, Error: "请求已取消"}, false
		}
		log.Printf("[clientToolCaller] client_tool_call send timeout: %s (client disconnected?)", display)
		// 送达失败 = 真断连（客户端收不到事件）：置位 unavailable（后续快速失败）
		return &tool.Result{Success: false, Error: "客户端未连接，无法执行本地工具 " + display + "。请不要再调用客户端本地工具，直接告知用户即可。"}, true
	}

	// 服务端桥接视角（附表 A `tool.bridge.*`）：派发成功才落 dispatched，returned 覆盖全部终态。
	// 未送达（上面 return）时整条链不存在，避免产生无 dispatched 的孤儿 returned。
	// 这行日志与客户端 `client.tool.exec.started` 对账：call_id 两边一致，
	// 服务端等满超时但客户端没有 started 时，可直接判定事件没送到客户端。
	log.Printf("[clientToolCaller] dispatched call_id=%s tool=%s owner=%s turn=%s", callID, display, owner, turnID)
	bridgeOutcome := activity.OutcomeCompleted
	if cc.activity != nil {
		cc.emitBridge(ctx, activity.TypeToolBridgeDispatched, bridgeEventID, callID, convID, turnID, flatName, "")
		defer func() {
			// returned 用各自新 id（只认 dispatched 的 id 作客户端父）；biz_key 仍 = call_id。
			cc.emitBridge(ctx, activity.TypeToolBridgeReturned, uuid.NewString(), callID, convID, turnID, flatName, bridgeOutcome)
		}()
	}

	// 等待客户端回传：期间定期发心跳，防止 SSE 长时间静默被代理/客户端掐断
	timeout := time.NewTimer(cc.timeout)
	defer timeout.Stop()
	heartbeat := time.NewTicker(clientToolHeartbeatInterval)
	defer heartbeat.Stop()
	for {
		select {
		case r := <-ch:
			if r.Error != "" {
				bridgeOutcome = activity.OutcomeFailed
				errMsg := r.Error
				if len(errMsg) > maxClientToolErrorChars {
					errMsg = truncateToolResult(errMsg, maxClientToolErrorChars)
				}
				log.Printf("[clientToolCaller] client tool exec: %s error=%s", display, errMsg)
				return &tool.Result{Success: false, Error: errMsg}, false
			}
			log.Printf("[clientToolCaller] client tool exec: %s success, result=%d bytes", display, len(r.Result))
			return &tool.Result{Success: true, Data: normalizeClientToolData(r.Result)}, false
		case <-heartbeat.C:
			bestEffort(&llm.StreamEvent{Type: "status", Content: "正在等待客户端执行 " + display + "…"})
		case <-timeout.C:
			bridgeOutcome = activity.OutcomeFailed
			log.Printf("[clientToolCaller] client tool timeout after %v: %s", cc.timeout, display)
			// 执行超时 ≠ 客户端断连（事件已送达、客户端可能只是慢/排队）：不置位 unavailable，
			// 仅本次调用失败，LLM 可重试或换方案——避免一次慢调用锁死整个子任务。
			return &tool.Result{Success: false, Error: fmt.Sprintf("客户端工具执行超时（%v）：%s。可稍后重试或换方案。", cc.timeout, display)}, false
		case <-ctx.Done():
			bridgeOutcome = activity.OutcomeCancelled
			return &tool.Result{Success: false, Error: "请求已取消"}, false
		}
	}
}

// emitBridge 发 tool.bridge.dispatched/returned（点事件，服务端视角）。
// 父 = 本 turn 的 chat.turn.started（无 turn → 根）；biz_key = call_id；outcome 空表示派发（无终态）。
// eventID 由调用方预分配（dispatched 的 id 会随 client_tool_call 下发，作客户端 client.tool.exec.* 的父）。
func (cc *clientToolCaller) emitBridge(ctx context.Context, typ, eventID, callID, convID, turnID, toolName, outcome string) {
	if cc.activity == nil {
		return
	}
	turn, hasTurn := activity.TurnFromContext(ctx)
	trigger := activity.TriggerBatch
	if hasTurn || turnID != "" {
		trigger = activity.TriggerManual
	}
	cc.activity.Emit(activity.Event{
		Type:           typ,
		EventID:        eventID,
		OccurredAt:     time.Now(),
		Actor:          activity.ActorAssistant,
		Trigger:        trigger,
		Outcome:        outcome,
		ConversationID: convID,
		TurnID:         turnID,
		CallID:         callID,
		BizKey:         callID,
		ParentEventID:  turn.StartEventID,
		Attrs:          map[string]any{"tool_name": toolName},
	})
}
