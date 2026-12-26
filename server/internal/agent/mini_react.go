package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

// MiniReAct — 通用 mini ReAct 循环组件。
//
// 与主 Orchestrator 的流式 ReAct 不同，MiniReAct 面向后台任务/子代理（subAgent）场景：
//   - 同步调用（ChatSync），不流式
//   - 原生 function calling（Tools 非空时），工具结果以 role=tool 回传
//   - 自包含：一个实例 = 独立 system prompt + 消息历史 + 工具沙箱，天然适合子代理隔离
//   - 事件回调（可选）：通过 OnEvent 上报执行过程，事件名带 mini_react: 前缀，避免与主对话 SSE 事件串台
//
// 未来扩展方向：
//   - prompt-engineering 模式（Tools 为空时，工具定义拼入 system prompt，结果 role=user）
//   - 工具并发执行
type MiniReAct struct {
	client           llm.LLMClient
	tools            []llm.ToolDefinition // 原生 FC 工具定义；为空则无工具
	toolRegistry     *tool.Registry
	systemPrompt     string
	finalRoundPrompt string        // 强制收敛轮指令（主循环耗尽后追加，禁止再调工具）
	initialMessages  []llm.Message // 续跑种子历史（时间正序），空 = 全新任务；不重复落库
	userID           string
	convID           string // 注入 ExecuteContext（工具按会话上下文工作），空=无
	maxIterations    int
	caller           string
	onEvent          func(evt *llm.StreamEvent) bool // nil = 静默执行（后台 worker 场景）。返回 false 表示事件未送达（如 client_tool_call 转发超时）
	toolCallLog      []ToolCallLog                   // 本轮执行的完整工具调用历史
	thinking         *bool                           // 思考模式（deep mode 用 Pro 时开启），nil 用 LLM 默认
	effort           string                          // reasoning_effort（Thinking=true 时生效），空用 API 默认

	// 主动任务（proactive）扩展：TerminalTool 非空即进入 proactive 模式。
	terminalTool    string
	terminalDefs    []llm.ToolDefinition
	terminalHandler func(tc tool.ToolCall, logs []ToolCallLog) *tool.Result
	toolGate        func(tc tool.ToolCall) *tool.Result

	// subAgent 场景扩展（零值 = 不启用，profile_worker 等既有调用方零变化）
	subAgent               SubAgentExt
	clientIdx              map[string]bool // 运行时构建：server_name → 客户端工具分发索引（Run 内初始化）
	clientToolsUnavailable bool            // 运行时状态：客户端断连/超时后置位，后续客户端工具快速失败
	clientUnavailableAt    time.Time       // 运行时状态：上次置位时间（衰减窗口用，见 clientUnavailableRecoverAfter）
}

// SubAgentExt — MiniReAct 的 subAgent 场景扩展配置（含客户端工具、白名单、持久化回调）。
// 零值 = 不启用，profile_worker 等既有调用方零变化。
type SubAgentExt struct {
	ClientTools       []ClientTool      // 客户端工具定义（browser/fs 等）
	ClientBridge      *ClientToolBridge // 客户端工具结果回传桥
	ClientToolTimeout time.Duration     // 客户端工具执行超时，0 = 240s
	// TurnConvID / TurnID — 继承父 turn 的归组键，写进下发 payload（设计篇 4.8）。
	// subagent 不新开 turn，客户端子事件挂到父会话与父轮次；后台任务为空。
	TurnConvID string
	TurnID     string
	// AllowedTools 运行时白名单 guard，nil map = 不限（既有调用方零变化）。
	// key = server_name（含服务端工具名与客户端 server_name），value = 允许的函数名：
	//   - value 为 nil：该 server 全部函数放行（服务端工具/浏览器整组放行）
	//   - value 非 nil：仅放行列出的函数（如 fs 只留 glob/grep/read，剥写工具）
	//   - key 不存在：拒绝（map 非 nil 时）
	AllowedTools map[string][]string
	MsgSink      MsgSink // 可选持久化回调，nil=纯内存
	// EnableWorkerTools — worker 内部 expose_tools.enable 回调（nil=不启用动态工具组）。
	// 返回新增工具定义、客户端工具与运行时白名单；MiniReAct 负责合并到下一轮请求。
	EnableWorkerTools func(groups []string) (*workerToolEnable, error)
	// OwnerOverride — 客户端工具调用的 owner（空 = 原 "subagent:"+convID）；主动任务传 "proactive:<run_id>"。
	OwnerOverride string
}

// MsgSink — MiniReAct 的可选持久化回调。nil = 纯内存运行（profile_worker 现状）。
// RunSubAgent 注入落库实现，子会话消息完整落库（可观测/可调试）。
type MsgSink interface {
	SaveUserMsg(content string)
	SaveAssistantMsg(msg llm.Message)
	SaveToolMsg(toolCallID, content string)
}

// MiniReActConfig — MiniReAct 依赖配置。
type MiniReActConfig struct {
	Client           llm.LLMClient
	Tools            []llm.ToolDefinition // 原生 FC 工具定义（nil 表示无工具，纯文本对话）
	ToolRegistry     *tool.Registry
	SystemPrompt     string
	FinalRoundPrompt string        // 强制收敛轮指令（主循环耗尽后追加，禁止再调工具），默认 genericFinalRoundPrompt
	InitialMessages  []llm.Message // 续跑种子历史（时间正序，含完整原生 FC 三态），空 = 全新任务；不重复落库
	UserID           string
	ConvID           string                      // 注入 ExecuteContext，空=无
	MaxIterations    int                         // 总轮数上限（含强制收敛轮），默认 10
	Caller           string                      // 日志前缀，便于区分调用方
	Thinking         *bool                       // 思考模式（deep mode 用 Pro 时开启），nil 用 LLM 默认
	Effort           string                      // reasoning_effort（Thinking=true 时生效），空用 API 默认
	OnEvent          func(*llm.StreamEvent) bool // 事件回调，nil = 静默执行（后台 worker 场景）。返回 false 表示未送达

	// subAgent 场景扩展（零值 = 不启用，既有调用方零变化）：
	SubAgent SubAgentExt

	// 主动任务（proactive）模式：TerminalTool 非空时启用。
	// 强制收尾轮替换工具集为仅 TerminalTool，且不追加第二次补救调用；单次 finish 必须独占一轮。
	TerminalTool     string
	TerminalToolDefs []llm.ToolDefinition // 非空时替代 registry 里的同名工具定义（如 reflection 变体 schema）
	TerminalHandler  func(tc tool.ToolCall, logs []ToolCallLog) *tool.Result
	ToolGate         func(tc tool.ToolCall) *tool.Result
}

// genericFinalRoundPrompt — 默认强制收敛轮指令。
const genericFinalRoundPrompt = `[系统] 本轮已达任务的最大步数限制。请不要再调用任何工具，直接输出最终结果。
如信息已充分，正常给出最终回答即可，不必提及内部限制。`

// MiniReAct 事件类型（带 mini_react: 前缀，独立命名空间，避免与主对话 SSE 事件串台）。
const (
	MiniReactEventStatus     = "mini_react:status"      // 阶段状态
	MiniReactEventToolCall   = "mini_react:tool_call"   // 工具调用
	MiniReactEventToolResult = "mini_react:tool_result" // 工具结果
	MiniReactEventThought    = "mini_react:thought"     // 思考内容
	MiniReactEventDone       = "mini_react:done"        // 结束（Content 含 iterations/tool_calls/tool_call_logs）
	MiniReactEventError      = "mini_react:error"       // 错误
)

// NewMiniReAct 创建 MiniReAct。必需依赖为 nil 时 panic（接线 bug 暴露在明处）。
func NewMiniReAct(cfg *MiniReActConfig) *MiniReAct {
	if cfg.Client == nil || cfg.ToolRegistry == nil {
		panic("mini_react: required dependency nil (wiring bug)")
	}
	maxIter := cfg.MaxIterations
	if maxIter <= 0 {
		maxIter = 10
	}
	caller := cfg.Caller
	if caller == "" {
		caller = "mini_react"
	}
	finalPrompt := cfg.FinalRoundPrompt
	if finalPrompt == "" {
		finalPrompt = genericFinalRoundPrompt
	}
	clientToolTimeout := cfg.SubAgent.ClientToolTimeout
	if clientToolTimeout <= 0 {
		clientToolTimeout = 240 * time.Second
	}
	subAgent := cfg.SubAgent
	subAgent.ClientToolTimeout = clientToolTimeout
	return &MiniReAct{
		client:           cfg.Client,
		tools:            cfg.Tools,
		toolRegistry:     cfg.ToolRegistry,
		systemPrompt:     cfg.SystemPrompt,
		finalRoundPrompt: finalPrompt,
		initialMessages:  cfg.InitialMessages,
		userID:           cfg.UserID,
		convID:           cfg.ConvID,
		maxIterations:    maxIter,
		caller:           caller,
		onEvent:          cfg.OnEvent,
		thinking:         cfg.Thinking,
		effort:           cfg.Effort,
		subAgent:         subAgent,
		terminalTool:     cfg.TerminalTool,
		terminalDefs:     cfg.TerminalToolDefs,
		terminalHandler:  cfg.TerminalHandler,
		toolGate:         cfg.ToolGate,
	}
}

// emit 发送事件。onEvent 为 nil 时静默（后台 worker 场景零开销，视为送达）。
// 返回 false 表示事件未送达（onEvent 回调返回 false——如 client_tool_call 转发超时），
// 调用方（execClientTool mustSend）据此快速失败，避免白等整个超时预算。
func (m *MiniReAct) emit(evt *llm.StreamEvent) bool {
	if m.onEvent == nil {
		return true
	}
	return m.onEvent(evt)
}

// MiniReActResult — MiniReAct 运行结果。
type MiniReActResult struct {
	FinalContent    string // LLM 最终响应文本（无工具调用时返回）
	Iterations      int
	ToolCalls       int           // 本轮执行的工具调用总数
	TerminatedEarly bool          // 达到 maxIterations 提前结束（未产出最终内容）
	TerminalCalled  bool          // proactive 模式：TerminalTool 被作为唯一工具调用并执行（参数合法性由 handler 裁决）
	ToolCallLog     []ToolCallLog // 完整工具调用历史（done 事件同款）
	Err             error
}

// Run 执行 mini ReAct 循环。
// 每轮：ChatSync（带原生 FC 工具）→ 有 ToolCalls 则执行工具并回传 role=tool → 继续；
// 无 ToolCalls 视为完成，返回 FinalContent。
// 主循环耗尽（达到 maxIterations-1 轮）后追加一轮强制收敛轮（计入 maxIterations），
// 追加 FinalRoundPrompt 并以空工具集调用，强制 LLM 产出最终内容，避免空手结束。
// 事件序列：status（每轮） → [thought] → [tool_call + tool_result]×N → done | error。
func (m *MiniReAct) Run(ctx context.Context, userMessage string) (*MiniReActResult, error) {
	msgs := make([]llm.Message, 0, len(m.initialMessages)+1)
	msgs = append(msgs, m.initialMessages...)
	msgs = append(msgs, llm.Message{Role: "user", Content: userMessage})
	result := &MiniReActResult{}
	m.toolCallLog = nil
	m.clientIdx = clientToolIndex(m.subAgent.ClientTools, m.toolRegistry)
	m.clientToolsUnavailable = false
	m.clientUnavailableAt = time.Time{}
	proactive := m.terminalTool != ""
	llmCalls := 0

	if m.subAgent.MsgSink != nil {
		m.subAgent.MsgSink.SaveUserMsg(userMessage)
	}

	m.emit(&llm.StreamEvent{
		Type:    MiniReactEventStatus,
		Content: fmt.Sprintf("开始执行（最多 %d 轮）", m.maxIterations),
	})

	// 主循环最多跑 maxIterations-1 轮，预留最后一轮给强制收敛（主动模式为强制收尾轮）
	for iter := 0; iter < m.maxIterations-1; iter++ {
		if ctx.Err() != nil {
			result.Err = ctx.Err()
			result.TerminatedEarly = true
			result.ToolCallLog = m.toolCallLog
			m.emit(&llm.StreamEvent{Type: MiniReactEventError, Error: "上下文已取消"})
			return result, ctx.Err()
		}

		m.emit(&llm.StreamEvent{
			Type:    MiniReactEventStatus,
			Content: fmt.Sprintf("第 %d/%d 轮", iter+1, m.maxIterations),
		})

		chatReq := &llm.ChatRequest{
			SystemPrompt: m.systemPrompt,
			Messages:     cloneMessages(msgs),
			Tools:        m.tools,
			Thinking:     m.thinking,
			Effort:       m.effort,
			UserID:       m.userID,
		}
		resp, err := m.client.ChatSync(ctx, chatReq)
		if err != nil {
			result.Err = err
			result.TerminatedEarly = true
			result.ToolCallLog = m.toolCallLog
			m.logToolCallLog(result.ToolCallLog)
			m.emit(&llm.StreamEvent{Type: MiniReactEventError, Error: err.Error()})
			return result, fmt.Errorf("mini_react[%s] chat iter=%d: %w", m.caller, iter, err)
		}
		llmCalls++
		result.Iterations = llmCalls

		if resp.ReasoningContent != "" {
			m.emit(&llm.StreamEvent{Type: MiniReactEventThought, Content: resp.ReasoningContent})
		}

		if m.subAgent.MsgSink != nil {
			m.subAgent.MsgSink.SaveAssistantMsg(llm.Message{Role: "assistant", Content: resp.Content, ReasoningContent: resp.ReasoningContent, EncryptedContent: resp.EncryptedContent, ToolCalls: resp.ToolCalls, Usage: resp.Usage, RequestJSON: resp.RequestJSON})
		}

		if len(resp.ToolCalls) > 0 {
			logging.L().Info("mini_react iteration",
				zap.String("caller", m.caller),
				zap.Int("iter", iter+1),
				zap.Int("max_iter", m.maxIterations),
				zap.Int("tool_calls", len(resp.ToolCalls)))
			result.ToolCalls += len(resp.ToolCalls)
			assistantMsg := llm.Message{Role: "assistant", Content: resp.Content, ReasoningContent: resp.ReasoningContent, EncryptedContent: resp.EncryptedContent, ToolCalls: resp.ToolCalls}
			internal := nativeToolCallsToInternal(resp.ToolCalls)
			if proactive && containsTerminalCall(internal, m.terminalTool) {
				if len(internal) == 1 && isTerminalCall(internal[0], m.terminalTool) {
					msgs = append(msgs, assistantMsg)
					msgs = m.executeTerminalCall(ctx, msgs, resp.ToolCalls[0], internal[0])
					result.TerminalCalled = true
					result.FinalContent = resp.Content
					result.ToolCallLog = m.toolCallLog
					m.emitDone(result)
					return result, nil
				}
				// 混用/两个 finish：本轮任何工具都不执行，各回错误，循环继续（包括最后一个普通轮）
				msgs = append(msgs, assistantMsg)
				msgs = m.appendTerminalMixedErrors(msgs, resp.ToolCalls, internal)
				continue
			}
			msgs = append(msgs, assistantMsg)
			msgs = m.executeToolCalls(ctx, msgs, resp.ToolCalls)
			continue
		}

		// 无工具调用
		logging.L().Info("mini_react iteration",
			zap.String("caller", m.caller),
			zap.Int("iter", iter+1),
			zap.Int("max_iter", m.maxIterations),
			zap.Int("tool_calls", 0),
			zap.Int("content_bytes", len(resp.Content)))
		result.FinalContent = resp.Content
		if proactive {
			// 主动模式：纯文本不算完成，立即进入强制收尾轮（不消耗剩余普通轮）
			break
		}
		result.ToolCallLog = m.toolCallLog
		m.emitDone(result)
		return result, nil
	}

	// —— 最后一轮（强制收敛 / 主动模式强制收尾轮）——
	if proactive {
		return m.runForcedFinishRound(ctx, msgs, result)
	}

	// 普通模式：主循环耗尽 → 强制收敛轮（计入 maxIterations）
	logging.L().Info("mini_react max iterations reached, forcing final round",
		zap.String("caller", m.caller),
		zap.Int("max_iter", m.maxIterations))
	m.emit(&llm.StreamEvent{
		Type:    MiniReactEventStatus,
		Content: fmt.Sprintf("第 %d/%d 轮（强制收敛）", m.maxIterations, m.maxIterations),
	})

	// 收敛指令用 user 消息追加：thinking 模式下 assistant 消息必须带 reasoning_content，
	// 合成的 assistant 指令没有 reasoning，会被 API 400 拒绝；tools 字节仍保持不变。
	msgs = append(msgs, llm.Message{Role: "user", Content: m.finalRoundPrompt})
	// 强制收敛轮保持 tools 字节不变（不再 Tools:nil，避免前缀缓存断裂），
	// 只靠末尾收敛指令 + 执行层「不执行工具调用、只逼最终文本」实现收束。
	finalReq := &llm.ChatRequest{
		SystemPrompt: m.systemPrompt,
		Messages:     cloneMessages(msgs),
		Tools:        m.tools,
		Thinking:     m.thinking,
		Effort:       m.effort,
		UserID:       m.userID,
	}
	resp, err := m.client.ChatSync(ctx, finalReq)
	result.Iterations = m.maxIterations
	if err != nil {
		result.Err = err
		result.TerminatedEarly = true
		result.ToolCallLog = m.toolCallLog
		m.logToolCallLog(result.ToolCallLog)
		m.emit(&llm.StreamEvent{Type: MiniReactEventError, Error: err.Error()})
		return result, fmt.Errorf("mini_react[%s] final round: %w", m.caller, err)
	}
	// 模型无视收敛指令仍发起工具调用 / 空内容：不执行工具（不写工具结果进上下文），追加收敛提醒再试一次。
	if len(resp.ToolCalls) > 0 || strings.TrimSpace(resp.Content) == "" {
		logging.L().Warn("mini_react final round needs retry",
			zap.String("caller", m.caller),
			zap.Int("tool_calls", len(resp.ToolCalls)))
		// 不把带 tool_calls 的 assistant 响应写回上下文（没有 tool 结果会形成非法消息序列），
		// 也不执行工具；直接在末尾追加收敛提醒重试。
		retryMsgs := cloneMessages(finalReq.Messages)
		retryMsgs = append(retryMsgs, llm.Message{Role: "user", Content: "[系统] 强制收敛轮禁止调用任何工具，工具调用不会被执行。请直接用纯文本输出最终结果。"})
		retryReq := cloneChatRequestForSummary(finalReq)
		retryReq.Messages = retryMsgs
		resp, err = m.client.ChatSync(ctx, retryReq)
		if err != nil {
			result.Err = err
			result.TerminatedEarly = true
			result.ToolCallLog = m.toolCallLog
			m.logToolCallLog(result.ToolCallLog)
			m.emit(&llm.StreamEvent{Type: MiniReactEventError, Error: err.Error()})
			return result, fmt.Errorf("mini_react[%s] final round retry: %w", m.caller, err)
		}
		finalReq = retryReq
		if len(resp.ToolCalls) > 0 {
			logging.L().Warn("mini_react final round retry still returned tool_calls; ignoring",
				zap.String("caller", m.caller),
				zap.Int("tool_calls", len(resp.ToolCalls)))
		}
	}
	if m.subAgent.MsgSink != nil {
		m.subAgent.MsgSink.SaveAssistantMsg(llm.Message{Role: "assistant", Content: resp.Content, ReasoningContent: resp.ReasoningContent, EncryptedContent: resp.EncryptedContent, Usage: resp.Usage, RequestJSON: resp.RequestJSON})
	}

	result.FinalContent = resp.Content
	result.ToolCallLog = m.toolCallLog
	logging.L().Info("mini_react final round done",
		zap.String("caller", m.caller),
		zap.Int("content_bytes", len(resp.Content)))
	m.emitDone(result)
	return result, nil
}

// runForcedFinishRound — 主动模式强制收尾轮（替换普通轮，不计追加）：只挂 TerminalTool schema，
// 只发 1 次 LLM 调用；唯一调用 finish → 交 handler 裁决；其余（纯文本/别的工具/混用）→ TerminalCalled=false（finish_not_called）。
func (m *MiniReAct) runForcedFinishRound(ctx context.Context, msgs []llm.Message, result *MiniReActResult) (*MiniReActResult, error) {
	if ctx.Err() != nil {
		result.Err = ctx.Err()
		result.TerminatedEarly = true
		result.ToolCallLog = m.toolCallLog
		m.emit(&llm.StreamEvent{Type: MiniReactEventError, Error: "上下文已取消"})
		return result, ctx.Err()
	}
	logging.L().Info("mini_react proactive forced finish round",
		zap.String("caller", m.caller),
		zap.Int("max_iter", m.maxIterations))
	m.emit(&llm.StreamEvent{
		Type:    MiniReactEventStatus,
		Content: fmt.Sprintf("第 %d/%d 轮（强制收尾）", m.maxIterations, m.maxIterations),
	})
	msgs = append(msgs, llm.Message{Role: "user", Content: m.finalRoundPrompt})
	finalReq := &llm.ChatRequest{
		SystemPrompt: m.systemPrompt,
		Messages:     cloneMessages(msgs),
		Tools:        m.terminalToolDefs(),
		Thinking:     m.thinking,
		Effort:       m.effort,
		UserID:       m.userID,
	}
	resp, err := m.client.ChatSync(ctx, finalReq)
	if result.Iterations < m.maxIterations {
		result.Iterations++
	}
	if err != nil {
		result.Err = err
		result.TerminatedEarly = true
		result.ToolCallLog = m.toolCallLog
		m.logToolCallLog(result.ToolCallLog)
		m.emit(&llm.StreamEvent{Type: MiniReactEventError, Error: err.Error()})
		return result, fmt.Errorf("mini_react[%s] forced finish round: %w", m.caller, err)
	}
	if m.subAgent.MsgSink != nil {
		m.subAgent.MsgSink.SaveAssistantMsg(llm.Message{Role: "assistant", Content: resp.Content, ReasoningContent: resp.ReasoningContent, EncryptedContent: resp.EncryptedContent, ToolCalls: resp.ToolCalls, Usage: resp.Usage, RequestJSON: resp.RequestJSON})
	}
	if len(resp.ToolCalls) > 0 {
		result.ToolCalls += len(resp.ToolCalls)
	}
	internal := nativeToolCallsToInternal(resp.ToolCalls)
	if len(internal) == 1 && isTerminalCall(internal[0], m.terminalTool) {
		assistantMsg := llm.Message{Role: "assistant", Content: resp.Content, ReasoningContent: resp.ReasoningContent, EncryptedContent: resp.EncryptedContent, ToolCalls: resp.ToolCalls}
		msgs = append(msgs, assistantMsg)
		msgs = m.executeTerminalCall(ctx, msgs, resp.ToolCalls[0], internal[0])
		result.TerminalCalled = true
		result.FinalContent = resp.Content
		result.ToolCallLog = m.toolCallLog
		m.emitDone(result)
		return result, nil
	}
	result.TerminalCalled = false
	result.FinalContent = resp.Content
	result.ToolCallLog = m.toolCallLog
	logging.L().Warn("mini_react proactive forced finish not called",
		zap.String("caller", m.caller),
		zap.Int("tool_calls", len(resp.ToolCalls)),
		zap.Int("content_bytes", len(resp.Content)))
	m.emitDone(result)
	return result, nil
}

func (m *MiniReAct) terminalToolDefs() []llm.ToolDefinition {
	if len(m.terminalDefs) > 0 {
		return append([]llm.ToolDefinition(nil), m.terminalDefs...)
	}
	for _, d := range m.tools {
		if d.Name == m.terminalTool {
			return []llm.ToolDefinition{d}
		}
	}
	return m.toolRegistry.GetLLMToolsFiltered([]string{m.terminalTool})
}

func containsTerminalCall(tcs []tool.ToolCall, terminal string) bool {
	for _, tc := range tcs {
		if isTerminalCall(tc, terminal) {
			return true
		}
	}
	return false
}

func isTerminalCall(tc tool.ToolCall, terminal string) bool {
	return terminal != "" && tc.Tool == terminal && tc.Function == "finish"
}

// executeTerminalCall 执行 TerminalTool 调用（独占一轮），记录 tool 日志/消息并返回追加后的 msgs。
func (m *MiniReAct) executeTerminalCall(ctx context.Context, msgs []llm.Message, nativeTC llm.ToolCall, tc tool.ToolCall) []llm.Message {
	m.toolRegistry.FillDisplay(&tc)
	if tcJSON, err := json.Marshal(tc); err == nil {
		m.emit(&llm.StreamEvent{Type: MiniReactEventToolCall, Content: string(tcJSON)})
	}
	var result *tool.Result
	if m.terminalHandler != nil {
		logs := append([]ToolCallLog(nil), m.toolCallLog...)
		result = m.terminalHandler(tc, logs)
	}
	if result == nil {
		result = &tool.Result{Success: false, Error: m.terminalTool + " 未被处理（接线错误）"}
	}
	m.toolCallLog = append(m.toolCallLog, ToolCallLog{Tool: tc.Tool, Function: tc.Function, Args: tc.Args, Result: result})
	resJSON, err := json.Marshal(result)
	if err != nil {
		logging.L().Error("mini_react terminal result marshal error",
			zap.String("caller", m.caller), zap.String("tool", tc.Tool), zap.Error(err))
		resJSON = marshalFailedResultJSON(result.Error)
	}
	llmJSON := wrapUntrustedToolResult(tc, result, resJSON)
	if m.subAgent.MsgSink != nil {
		m.subAgent.MsgSink.SaveToolMsg(nativeTC.ID, string(llmJSON))
	}
	logging.L().Info("mini_react terminal tool executed",
		zap.String("caller", m.caller),
		zap.String("tool", tc.Tool),
		zap.Bool("success", result.Success))
	m.emit(&llm.StreamEvent{Type: MiniReactEventToolResult, Content: string(resJSON)})
	return append(msgs, llm.Message{Role: "tool", Content: string(llmJSON), ToolCallID: nativeTC.ID})
}

// appendTerminalMixedErrors 同一响应混有 TerminalTool 与其他调用（或两个 finish）：
// 本轮任何工具都不执行，每个调用各回 role=tool 错误，循环继续。
func (m *MiniReAct) appendTerminalMixedErrors(msgs []llm.Message, nativeTCs []llm.ToolCall, internal []tool.ToolCall) []llm.Message {
	for i, tc := range internal {
		m.toolRegistry.FillDisplay(&tc)
		if tcJSON, err := json.Marshal(tc); err == nil {
			m.emit(&llm.StreamEvent{Type: MiniReactEventToolCall, Content: string(tcJSON)})
		}
		msg := m.terminalTool + " 必须单独调用：本轮包含其它工具调用或重复调用，所有工具均未执行。请下一轮只调用一次 " + m.terminalTool + "（outcome=...），不要再附带其它工具。"
		result := &tool.Result{Success: false, Error: msg}
		m.toolCallLog = append(m.toolCallLog, ToolCallLog{Tool: tc.Tool, Function: tc.Function, Args: tc.Args, Result: result})
		resJSON, err := json.Marshal(result)
		if err != nil {
			resJSON = marshalFailedResultJSON(result.Error)
		}
		llmJSON := wrapUntrustedToolResult(tc, result, resJSON)
		if m.subAgent.MsgSink != nil {
			m.subAgent.MsgSink.SaveToolMsg(nativeTCs[i].ID, string(llmJSON))
		}
		logging.L().Warn("mini_react terminal mixed call rejected",
			zap.String("caller", m.caller),
			zap.String("tool", tc.Tool),
			zap.String("function", tc.Function))
		m.emit(&llm.StreamEvent{Type: MiniReactEventToolResult, Content: string(resJSON)})
		msgs = append(msgs, llm.Message{Role: "tool", Content: string(llmJSON), ToolCallID: nativeTCs[i].ID})
	}
	return msgs
}

// logToolCallLog 打印工具调用历史摘要（出错/提前结束时调用，便于诊断）。
func (m *MiniReAct) logToolCallLog(logs []ToolCallLog) {
	if len(logs) == 0 {
		logging.L().Warn("mini_react terminated without tool calls", zap.String("caller", m.caller))
		return
	}
	logging.L().Warn("mini_react terminated",
		zap.String("caller", m.caller),
		zap.Int("tool_calls", len(logs)))
	for i, tc := range logs {
		ok := "fail"
		if tc.Result != nil && tc.Result.Success {
			ok = "success"
		}
		logging.L().Info("mini_react tool call",
			zap.String("caller", m.caller),
			zap.Int("index", i+1),
			zap.String("tool", tc.Tool),
			zap.String("function", tc.Function),
			zap.Int("args_bytes", len(tc.Args)),
			zap.String("result", ok))
	}
}

// emitDone 发送 done 事件，Content 为 JSON（含 iterations/tool_calls/tool_call_logs）。
func (m *MiniReAct) emitDone(result *MiniReActResult) {
	b, err := json.Marshal(struct {
		Iterations  int           `json:"iterations"`
		ToolCalls   int           `json:"tool_calls"`
		ToolCallLog []ToolCallLog `json:"tool_call_logs"`
	}{
		Iterations:  result.Iterations,
		ToolCalls:   result.ToolCalls,
		ToolCallLog: result.ToolCallLog,
	})
	if err != nil {
		logging.L().Error("mini_react marshal done event error", zap.String("caller", m.caller), zap.Error(err))
		return
	}
	m.emit(&llm.StreamEvent{Type: MiniReactEventDone, Content: string(b)})
}

// executeToolCalls 执行原生 FC 返回的工具调用，将结果以 role=tool 追加到 msgs。
// 每次调用发送 tool_call + tool_result 事件，并累积到 m.toolCallLog。
// 分发顺序：白名单 guard → 客户端工具（clientIdx）→ 服务端 registry。
func (m *MiniReAct) executeToolCalls(ctx context.Context, msgs []llm.Message, nativeTCs []llm.ToolCall) []llm.Message {
	internal := nativeToolCallsToInternal(nativeTCs)
	for i, tc := range internal {
		m.toolRegistry.FillDisplay(&tc)
		if tcJSON, err := json.Marshal(tc); err == nil {
			m.emit(&llm.StreamEvent{Type: MiniReactEventToolCall, Content: string(tcJSON)})
		}

		var result *tool.Result
		if m.toolGate != nil {
			result = m.toolGate(tc)
		}
		if result != nil {
			// gate 已拒绝（主动任务 grant/硬禁/未知 permit），跳过执行
		} else if tc.Tool == "expose_tools" && m.subAgent.EnableWorkerTools != nil {
			result = m.enableWorkerTools(tc)
		} else if m.subAgent.AllowedTools != nil {
			// 白名单 guard：LLM 幻觉出未授权工具/函数（原生 FC 下本不应发生，防御性拦截）。
			// key 不存在 → 拒绝；value nil → 该 server 全部函数放行；value 非 nil → 函数级过滤
			funcs, restricted := m.subAgent.AllowedTools[tc.Tool]
			if !restricted || (funcs != nil && !slices.Contains(funcs, tc.Function)) {
				logging.L().Warn("mini_react whitelist guard rejected tool call",
					zap.String("caller", m.caller),
					zap.String("tool", tc.Tool),
					zap.String("function", tc.Function))
				result = &tool.Result{Success: false, Error: fmt.Sprintf("子任务无权调用工具 '%s__%s'（不在白名单中）", tc.Tool, tc.Function)}
			}
		}
		if result != nil {
			// 白名单 guard 已拒绝，跳过执行
		} else if m.clientIdx[tc.Tool] {
			result, _ = m.execClientTool(ctx, tc)
		} else {
			func() {
				defer func() {
					if p := recover(); p != nil {
						logging.L().Error("mini_react tool exec panic",
							zap.String("caller", m.caller),
							zap.String("tool", tc.Tool),
							zap.String("function", tc.Function),
							zap.String("panic_type", fmt.Sprintf("%T", p)),
							zap.Int("panic_chars", utf8.RuneCountInString(fmt.Sprint(p))))
						result = &tool.Result{Success: false, Error: fmt.Sprintf("工具执行异常: %v", p)}
					}
				}()
				ec := &tool.ExecuteContext{Ctx: ctx, UserID: m.userID, ConvID: m.convID, TurnID: m.subAgent.TurnID, ToolCallID: tc.ID, Mode: model.ConvModeWork}
				result = m.toolRegistry.ExecuteByName(ec, tc.Tool, tc.Function, tc.Args)
			}()
		}

		m.toolCallLog = append(m.toolCallLog, ToolCallLog{
			Tool:     tc.Tool,
			Function: tc.Function,
			Args:     tc.Args,
			Result:   result,
		})

		resJSON, err := json.Marshal(result)
		if err != nil {
			logging.L().Error("mini_react tool result marshal error",
				zap.String("caller", m.caller),
				zap.String("tool", tc.Tool),
				zap.String("function", tc.Function),
				zap.Error(err))
			resJSON = marshalFailedResultJSON(result.Error)
		}
		// 客户端展示/子事件用原始结果；LLM 上下文与落库用带来源信封的版本。
		llmJSON := wrapUntrustedToolResult(tc, result, resJSON)
		if m.subAgent.MsgSink != nil {
			m.subAgent.MsgSink.SaveToolMsg(nativeTCs[i].ID, string(llmJSON))
		}
		logging.L().Info("mini_react tool executed",
			zap.String("caller", m.caller),
			zap.String("tool", tc.Tool),
			zap.String("function", tc.Function),
			zap.Bool("success", result.Success),
			zap.Int("result_bytes", len(resJSON)))
		m.emit(&llm.StreamEvent{Type: MiniReactEventToolResult, Content: string(resJSON)})
		msgs = append(msgs, llm.Message{Role: "tool", Content: string(llmJSON), ToolCallID: nativeTCs[i].ID})
	}
	return msgs
}

// enableWorkerTools 处理 worker 的 expose_tools.enable：合并新组定义 / 客户端工具 / 白名单。
// 只影响后续轮次请求；当前轮工具结果照常回填。
func (m *MiniReAct) enableWorkerTools(tc tool.ToolCall) *tool.Result {
	var a struct {
		Groups []string `json:"groups"`
	}
	if err := json.Unmarshal(tc.Args, &a); err != nil {
		return &tool.Result{Success: false, Error: "expose_tools 参数解析失败: " + err.Error()}
	}
	add, err := m.subAgent.EnableWorkerTools(a.Groups)
	if err != nil {
		return &tool.Result{Success: false, Error: err.Error()}
	}
	if add == nil {
		return &tool.Result{Success: false, Error: "expose_tools 未返回结果"}
	}
	m.tools = mergeToolDefs(m.tools, add.defs)
	m.subAgent.ClientTools = appendClientTools(m.subAgent.ClientTools, add.clientTools)
	m.clientIdx = clientToolIndex(m.subAgent.ClientTools, m.toolRegistry)
	m.mergeAllowedTools(add.allowed)
	data, err := json.Marshal(map[string]string{"message": add.message})
	if err != nil {
		return &tool.Result{Success: false, Error: "expose_tools 结果序列化失败: " + err.Error()}
	}
	logging.L().Info("mini_react expose_tools enabled",
		zap.String("caller", m.caller),
		zap.Strings("groups", a.Groups),
		zap.Int("new_defs", len(add.defs)))
	return &tool.Result{Success: true, Data: data}
}

// mergeToolDefs 按工具名合并定义：已有工具只补缺失函数，新工具追加。保持原有顺序。
func mergeToolDefs(existing, added []llm.ToolDefinition) []llm.ToolDefinition {
	if len(added) == 0 {
		return existing
	}
	idx := make(map[string]int, len(existing))
	for i := range existing {
		idx[existing[i].Name] = i
	}
	for _, d := range added {
		if i, ok := idx[d.Name]; ok {
			have := make(map[string]bool, len(existing[i].Functions))
			for _, f := range existing[i].Functions {
				have[f.Name] = true
			}
			for _, f := range d.Functions {
				if !have[f.Name] {
					existing[i].Functions = append(existing[i].Functions, f)
				}
			}
			continue
		}
		idx[d.Name] = len(existing)
		existing = append(existing, d)
	}
	return existing
}

// mergeAllowedTools 合并白名单：已有 nil（整组放行）优先；否则做函数并集。
func (m *MiniReAct) mergeAllowedTools(added map[string][]string) {
	if len(added) == 0 {
		return
	}
	if m.subAgent.AllowedTools == nil {
		m.subAgent.AllowedTools = make(map[string][]string, len(added))
	}
	for k, v := range added {
		cur, ok := m.subAgent.AllowedTools[k]
		if !ok {
			m.subAgent.AllowedTools[k] = v
			continue
		}
		if cur == nil || v == nil {
			m.subAgent.AllowedTools[k] = nil
			continue
		}
		for _, f := range v {
			if !slices.Contains(cur, f) {
				cur = append(cur, f)
			}
		}
		m.subAgent.AllowedTools[k] = cur
	}
}

// appendClientTools 按 server_name + 函数名去重追加客户端工具。
func appendClientTools(existing, added []ClientTool) []ClientTool {
	if len(added) == 0 {
		return existing
	}
	seen := make(map[string]bool, len(existing))
	for _, c := range existing {
		seen[c.ServerName+"__"+c.Name] = true
	}
	for _, c := range added {
		key := c.ServerName + "__" + c.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		existing = append(existing, c)
	}
	return existing
}

// truncateToolResult 截断过长的工具结果（展示/摘要用途），保留头尾，中间标注截断量。
// 按 rune 截断（复用 truncateStringKeepHeadTail），不劈多字节字符。
func truncateToolResult(content string, maxLen int) string {
	return truncateStringKeepHeadTail(content, maxLen)
}

// truncateStringKeepHeadTail 按字符截断字符串：留头 70% + 尾 20%，中间标注截断量。
// 与 truncateToolResult（字节切片）不同：按 rune 切，不劈多字节字符。
func truncateStringKeepHeadTail(s string, maxLen int) string {
	if maxLen <= 0 || utf8.RuneCountInString(s) <= maxLen {
		return s
	}
	rs := []rune(s)
	head := maxLen * 7 / 10
	tail := maxLen * 2 / 10
	if head+tail > maxLen {
		tail = maxLen - head
	}
	truncated := len(rs) - head - tail
	return string(rs[:head]) + fmt.Sprintf("\n…[已截断 %d 字符]…\n", truncated) + string(rs[len(rs)-tail:])
}

// clientToolBudgetFor 计算客户端工具的执行预算（clientToolCaller 的等待超时）。
// ui server（ask_user 用户介入）特判：用户思考时间不计入 240s 默认预算，
// 用 ctx 剩余时间（subAgent 600s 总预算自然封顶）；无 deadline 时回退默认值。
func (m *MiniReAct) clientToolBudgetFor(ctx context.Context, toolName string) time.Duration {
	if toolName == "ui" {
		if dl, ok := ctx.Deadline(); ok {
			if remaining := time.Until(dl); remaining > 0 {
				return remaining
			}
		}
	}
	return m.subAgent.ClientToolTimeout
}

// clientProbeFuncs — 浏览器只读探活函数：轻量、可验证客户端存活。
// 客户端工具不可用标志下仍允许真实执行；执行成功即认为客户端已恢复，清除标志。
var clientProbeFuncs = map[string]bool{
	"agent_browser_list_tabs": true,
	"agent_browser_get_url":   true,
	"agent_browser_get_title": true,
	"agent_browser_snapshot":  true,
}

// clientUnavailableRecoverAfter — unavailable 标志的时间衰减窗口。
// 超时/断连后经过该窗口，允许再次真实调用（客户端可能只是瞬时忙/排队），
// 成功则恢复；防止"一次超时锁死整个子任务到结束"（并行任务实测 Bad Case）。
const clientUnavailableRecoverAfter = 30 * time.Second

// execClientTool 经共享 clientToolCaller 分派客户端工具。
// 超时/断连后置位 clientToolsUnavailable，后续客户端工具快速失败，但：
//   - ui 工具（ask_user 用户介入）豁免：只依赖客户端 UI 展示，不依赖浏览器链路
//   - 探活函数（list_tabs 等只读轻操作）豁免：真实执行，成功即清除标志（客户端恢复）
//   - 时间衰减：距上次失败 ≥ clientUnavailableRecoverAfter 允许再次真实调用
//
// 目的：一次 open 超时（可能是事件送达竞争/客户端瞬时忙）不应让整个子任务
// 剩余浏览器调用全部白等——探活能确认客户端真实状态并恢复。
func (m *MiniReAct) execClientTool(ctx context.Context, tc tool.ToolCall) (*tool.Result, bool) {
	if m.clientToolsUnavailable && tc.Tool != "ui" && !clientProbeFuncs[tc.Function] &&
		time.Since(m.clientUnavailableAt) < clientUnavailableRecoverAfter {
		return &tool.Result{Success: false,
			Error: "客户端本地工具不可用（本轮已发生断连或超时），已跳过 " + tc.Tool + "." + tc.Function + "。"}, false
	}
	cc := &clientToolCaller{bridge: m.subAgent.ClientBridge, timeout: m.clientToolBudgetFor(ctx, tc.Tool), projector: m.toolRegistry.Projector()}
	owner := m.subAgent.OwnerOverride
	if owner == "" {
		owner = "subagent:" + m.convID
	}
	r, unavailable := cc.Call(ctx,
		// MiniReAct 无内部 channel：事件经 onEvent 回调转发（RunSubAgent 的 forwarder 提供阻塞送达语义）。
		// emit 返回送达结果：client_tool_call 未送达（如转发 5s 超时）→ mustSend false →
		// clientToolCaller 立即失败，不再白等整个预算。
		func(evt *llm.StreamEvent) bool {
			return m.emit(evt)
		},
		func(evt *llm.StreamEvent) { m.emit(evt) },
		m.userID, tc, model.ConvModeWork, owner, m.subAgent.TurnConvID, m.subAgent.TurnID)
	if unavailable {
		m.clientToolsUnavailable = true
		m.clientUnavailableAt = time.Now()
	} else if r.Success && (tc.Tool == "ui" || clientProbeFuncs[tc.Function]) {
		// 探活/用户介入成功 = 客户端可用，恢复
		m.clientToolsUnavailable = false
	}
	return r, unavailable
}
