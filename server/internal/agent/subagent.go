package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"xhan-helper/internal/activity"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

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

// subAgentFinalRoundPrompt — 子 agent 专用强制收敛轮指令。
// 相比通用版多出"列出未完成事项"，供主任务据此决定是否带 task_id 续跑。
const subAgentFinalRoundPrompt = `[系统] 本轮已达任务的最大步数限制。请不要再调用任何工具，直接输出最终结果。
你必须同时列出：
- 已完成的工作
- 尚未完成/需继续的事项（供主任务决定是否续跑）
如信息已充分，正常给出最终回答即可，不必提及内部限制。`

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

// RunSubAgent 实现 tool.SubAgentRunner：创建/复用子会话 → 通用 worker 循环 →
// 结果（含超时/失败的部分成果）格式化为 <worker_result> 返回给 task 工具。
func (o *Orchestrator) RunSubAgent(ctx context.Context, opts *tool.SubAgentRunOptions) *tool.SubAgentRunResult {
	// 步骤 0 — 工具组来源：新参数 tools 优先；旧 subagent_type 走别名。
	groups, err := requestedWorkerGroups(opts)
	if err != nil {
		return &tool.SubAgentRunResult{Success: false, Error: err.Error()}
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
			Error:   "已达到子任务深度限制（1层）。当前会话已是子任务，不可再派生子任务。请直接完成该任务。",
		}
	}

	// 步骤 2 — 获取主会话 UserID
	mainConv, err := o.subConvRepo.FindByID(ctx, opts.ParentConvID)
	if err != nil || mainConv == nil {
		return &tool.SubAgentRunResult{Success: false, Error: "无法获取父会话信息"}
	}
	userID := mainConv.UserID

	// 步骤 3 — 复用子会话（task_id 续跑）或先校验可复用性。
	// 校验失败（不存在/跨用户/跨主会话/无工具组）→ 报错，不静默新建：
	// 静默新建会让「看似续跑实则重启」的误用无声发生。
	var subConv *model.Conversation
	storedGroups := []string(nil)
	reused := false
	if opts.TaskID != "" {
		sub, err := o.subConvRepo.FindByID(ctx, opts.TaskID)
		if err != nil {
			log.Printf("[worker] task_id=%q 查询子会话失败: %v", opts.TaskID, err)
			return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("查询子会话 %q 失败: %v", opts.TaskID, err)}
		}
		if sub != nil {
			extra, err := o.subConvRepo.GetExtra(ctx, sub.ID)
			if err != nil {
				log.Printf("[worker] task_id=%q 读取子会话扩展失败: %v", opts.TaskID, err)
				return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("读取子会话 %q 的扩展信息失败: %v", opts.TaskID, err)}
			}
			if sub.UserID == userID && sub.ParentID != nil && *sub.ParentID == opts.ParentConvID {
				stored, gerr := workerGroupsFromExtra(extra)
				if gerr == nil {
					merged, merr := workerGroupsUnion(stored, groups)
					if merr == nil {
						subConv = sub
						storedGroups = stored
						groups = merged
						reused = true
					}
				}
			}
		}
		if subConv == nil {
			log.Printf("[worker] task_id=%q 不可复用（不存在/越权/无工具组），报错返回", opts.TaskID)
			return &tool.SubAgentRunResult{
				Success: false,
				Error:   fmt.Sprintf("task_id=%q 不可复用（不存在、不属于当前会话，或没有可用工具组），请去掉 task_id 重新发起新任务", opts.TaskID),
			}
		}
	}

	// 步骤 4 — 客户端与工具定义（在创建子会话之前做完，避免错误路径留下孤儿会话）。
	agentClientTools := toClientTools(opts.ClientTools)
	if workerGroupsRequireClient(groups) && o.clientBridge == nil {
		return &tool.SubAgentRunResult{Success: false, Error: "客户端工具桥未就绪（接线错误），子任务无法执行。请稍后重试。"}
	}
	if workerGroupsRequireClient(groups) && len(agentClientTools) == 0 {
		return &tool.SubAgentRunResult{
			Success: false,
			Error:   "任务需要 macOS 客户端（files/browser 组），当前请求未携带客户端工具。请先打开 Mac 客户端再发起该任务。",
		}
	}
	ts, err := buildWorkerToolset(groups, agentClientTools, o.registry)
	if err != nil {
		return &tool.SubAgentRunResult{Success: false, Error: err.Error()}
	}

	// 步骤 5 — 新建或更新子会话的工具组（只增不减）。
	if subConv == nil {
		extraJSON, err := json.Marshal(&model.ConversationExtra{SubAgentType: "worker", WorkerTools: groups})
		if err != nil {
			return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("序列化子会话扩展失败: %v", err)}
		}
		subConv = &model.Conversation{
			ID:       uuid.New().String(),
			UserID:   userID,
			Title:    fmt.Sprintf("%s (worker)", opts.Description),
			ParentID: &opts.ParentConvID,
			Extra:    string(extraJSON),
			Mode:     model.ConvModeWork,
		}
		if err := o.subConvRepo.Create(ctx, subConv); err != nil {
			return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("创建子会话失败: %v", err)}
		}
	} else if !slices.Equal(storedGroups, groups) {
		if err := o.subConvRepo.UpdateExtraField(ctx, subConv.ID, func(extra *model.ConversationExtra) {
			extra.SubAgentType = "worker"
			extra.WorkerTools = groups
		}); err != nil {
			return &tool.SubAgentRunResult{Success: false, Error: fmt.Sprintf("更新子会话工具组失败: %v", err)}
		}
	}

	// 同子会话串行执行：并发续跑同一 task_id 时互斥（防消息乱序/重复）。
	defer o.lockSubAgent(subConv.ID)()

	// 续跑时加载子会话历史作为 MiniReAct 初始消息（budget 截断见 loadSubAgentHistory）
	var initialMsgs []llm.Message
	if reused {
		initialMsgs = loadSubAgentHistory(ctx, o.subMsgRepo, subConv.ID)
		log.Printf("[worker] resume sub-conversation %s groups=%v (history=%d msgs)", subConv.ID, groups, len(initialMsgs))
	}

	// 步骤 6 — 构造 worker 循环（MiniReAct，静态初始组 + 运行中 enable 新组）。
	maxIter := o.subAgentMaxIterations
	if maxIter <= 0 {
		maxIter = 20
	}
	timeout := o.subAgentTimeout
	if timeout <= 0 {
		timeout = 600 * time.Second
	}
	enabler := newWorkerEnabler(groups, agentClientTools, o.registry)
	react := NewMiniReAct(&MiniReActConfig{
		Client:           o.flashClient, // worker 固定 Flash
		Tools:            ts.defs,
		ToolRegistry:     o.registry,
		SystemPrompt:     buildWorkerSystemPrompt(groups, maxIter, int(timeout.Seconds())),
		UserID:           userID,
		ConvID:           subConv.ID,
		MaxIterations:    maxIter, // 主循环 maxIter-1 轮 + 1 轮强制收敛（MiniReAct 内置）
		MaxToolResult:    workerMaxToolResult(groups),
		Caller:           "worker",
		Activity:         o.activity,
		FinalRoundPrompt: subAgentFinalRoundPrompt,
		InitialMessages:  initialMsgs,
		SubAgent: SubAgentExt{
			ClientTools:       ts.clientTools,
			ClientBridge:      o.clientBridge,
			ClientToolTimeout: o.clientToolTimeout,
			TurnConvID:        opts.ParentConvID, // 继承父会话 + 父 turn（worker 不新开 turn）
			TurnID:            opts.TurnID,
			AllowedTools:      ts.allowed,
			Tainted:           opts.Tainted,
			MsgSink:           &subAgentMsgSink{msgRepo: o.subMsgRepo, convID: subConv.ID, userID: userID, debugPersistJSON: o.debugPersistJSON, debugSink: o.debugJSONSink},
			EnableWorkerTools: enabler.Enable,
		},
		OnEvent: o.makeSubAgentForwarder(opts.MainEvents, subConv.ID, opts.Description),
	})

	// 子任务活动面板：start 事件
	if opts.MainEvents != nil {
		o.sendEvent(opts.MainEvents, &llm.StreamEvent{Type: "subagent", Content: subAgentEventJSON(subConv.ID, opts.Description, "start", "", "started")})
	}

	// 步骤 7 — 超时控制与执行（成本中心：worker LLM 调用记 main_chat/sub_agent_run）
	subCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	subCtx = llmcost.WithScenario(subCtx, llmcost.Scenario{
		Category:    llmcost.CategoryMainChat,
		SubCategory: llmcost.SubSubAgentRun,
		UserID:      userID,
		ConvID:      subConv.ID,
		Meta: map[string]interface{}{
			"subagent_type": "worker",
			"worker_groups": strings.Join(groups, ","),
			"description":   opts.Description,
		},
	})

	// 子任务结束（completed/timeout/failed 三态）：
	// 1) 发 end 事件；2) 关闭本次循环打开的全部浏览器标签；3) 执行结果写回子会话 Extra。
	var result *MiniReActResult
	endState := "completed"
	endSummary := ""
	taskStartID, taskEndID := "", ""
	defer func() {
		if taskStartID != "" {
			outcome, errType := activity.OutcomeCompleted, ""
			switch endState {
			case "completed":
			case "timeout":
				outcome, errType = activity.OutcomeFailed, "timeout"
			default:
				outcome, errType = activity.OutcomeFailed, "worker_error"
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
		if uerr := o.subConvRepo.UpdateExtraField(ctx, subConv.ID, func(extra *model.ConversationExtra) {
			extra.SubAgentResult = &model.SubAgentResult{State: endState, Error: errMsg, EndedAt: time.Now()}
		}); uerr != nil {
			log.Printf("[worker] persist result state error (conv=%s): %v", subConv.ID[:8], uerr)
		}
	}()

	// task.spawned（区间起）：父 = 那次 tool.call.started，biz_key = task_id。
	if o.activity != nil {
		taskStartID, taskEndID = uuid.NewString(), uuid.NewString()
		o.emitSubAgentTask(ctx, activity.TypeTaskSpawned, taskStartID, taskEndID, subConv.ID, opts.ParentConvID, opts.TurnID, "", "", map[string]any{
			"task_id":         subConv.ID,
			"worker_groups":   strings.Join(groups, ","),
			"description_len": len(opts.Description),
		})
	}

	result, err = react.Run(subCtx, buildWorkerBrief(opts))
	if err == nil {
		endState = "completed"
		text := buildWorkerResult(result.FinalContent, "completed", subConv.ID)
		endSummary = truncateToolResult(text, 200)
		return &tool.SubAgentRunResult{
			Success: true,
			State:   "completed",
			Text:    text,
			ConvID:  subConv.ID,
		}
	}

	// 超时/失败部分结果组装（不丢已完成的工作）
	state := "failed"
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(subCtx.Err(), context.DeadlineExceeded) {
		state = "timeout"
	}
	endState = state
	text := buildWorkerResultPartial(result.ToolCallLog, state, subConv.ID)
	endSummary = truncateToolResult(text, 200)
	return &tool.SubAgentRunResult{
		Success: false,
		State:   state,
		Error:   fmt.Sprintf("子任务%s: %v", state, err),
		Text:    text,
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
