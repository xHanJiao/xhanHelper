package agent

import (
	"context"
	"encoding/json"
	"log"
	"sort"
	"strings"
	"time"

	"xhan-helper/internal/activity"
	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/model"
	"xhan-helper/internal/monitor"
	"xhan-helper/internal/util"
)

func (o *Orchestrator) runReActLoop(
	ctx context.Context,
	events chan<- *llm.StreamEvent,
	systemPrompt string,
	retrieveResult *ctxflow.RetrieveResult,
	queryVec []float64,
	req *RunRequest,
) {
	defer close(events)

	loopStart := time.Now()
	defer func() { monitor.RecordRequestLatency(time.Since(loopStart).Milliseconds()) }()

	userMsg := o.buildUserMessage(ctx, req, retrieveResult)

	if err := o.msgRepo.Create(ctx, userMsg); err != nil {
		log.Printf("[orch] save user msg error: %v", err)
		o.sendEvent(events, &llm.StreamEvent{Type: "error", Error: UserErrorMessage(ErrInternal)})
		return
	}

	// 用户消息事件（P4，根）：真实用户发言才落；隐藏轮是控制轮，不算用户发言。
	msgEventID := o.emitUserMessageEvent(req, userMsg)

	// turn 生命周期（设计篇 4.8）：一次 Run = 一个 turn；父 = 上面那条消息事件。
	// 归组键写进 ctx，供 LLM 装饰器给 llm.* 事件挂 turn。
	turn := o.StartTurn(ctx, req.ConversationID, activity.TriggerManual, msgEventID)
	req.TurnID = turn.ID
	ctx = activity.WithTurn(ctx, activity.TurnCtx{TurnID: turn.ID, StartEventID: turn.StartEventID(), ConvID: req.ConversationID})
	outcome := activity.OutcomeCompleted
	var state *reactState
	defer func() {
		if ctx.Err() != nil {
			outcome = activity.OutcomeCancelled // 用户停止（runCtx 取消）；断线不在此列
		} else if state != nil && state.outcome == activity.OutcomeFailed {
			outcome = activity.OutcomeFailed
		}
		turn.Finish(outcome)
	}()

	util.SafeGo(func() {
		if err := o.convRepo.Touch(ctx, req.ConversationID); err != nil {
			log.Printf("[orch] touch conversation error: conv=%s err=%v", req.ConversationID, err)
		}
	})
	// 隐藏轮不落用户消息向量：避免接力提示词污染历史检索/记忆
	if !req.HiddenRound {
		util.SafeGo(func() { o.saveUserMsgEmbedding(userMsg.ID, queryVec, req.UserID, req.ConversationID) })
	}

	// 图片已挂到消息上 → 标记为"被引用"，驱动清理保留期（未被引用的孤儿图短窗口就删）
	if o.imageStore != nil && len(req.UserImageIDs) > 0 {
		if err := o.imageStore.Repo().MarkReferenced(ctx, req.UserImageIDs, req.UserID); err != nil {
			log.Printf("[orch] mark images referenced error: %v", err)
		}
	}

	// 在整个 ReAct 循环结束后通知外部（用于入队延迟任务：post_chat + summary）。
	// 隐藏轮跳过：其消息不进对话记录，后处理无内容可做。
	if o.onChatEnd != nil && !req.HiddenRound {
		defer o.onChatEnd(req.UserID, req.ConversationID, userMsg.ID)
	}

	state = newReActState(req, userMsg)
	// HTML 产物引用挂到本轮最后一条 assistant 消息上（正文在 artifacts 表，消息只存 id）。
	// 用 WithoutCancel：用户点停止/断线不该让卡片丢失。
	defer func() {
		if len(state.artifactRefs) == 0 || state.lastAssistantMsgID == "" {
			return
		}
		b, err := json.Marshal(compactArtifactRefs(state.artifactRefs))
		if err != nil {
			log.Printf("[orch] marshal artifacts error: %v", err)
			return
		}
		if err := o.msgRepo.SetArtifactsJSON(context.WithoutCancel(ctx), state.lastAssistantMsgID, string(b)); err != nil {
			log.Printf("[orch] save artifacts_json error: %v", err)
		}
	}()
	// 生图卡片同样挂到最后一条 assistant 消息：只存引用，读时由 attachImageCards 展开。
	// 用 WithoutCancel：用户点停止/断线不该让卡片丢失。
	defer func() {
		if len(state.imageCards) == 0 || state.lastAssistantMsgID == "" {
			return
		}
		b, err := json.Marshal(compactImageCardRefs(state.imageCards))
		if err != nil {
			log.Printf("[orch] marshal image_cards error: %v", err)
			return
		}
		if err := o.msgRepo.SetImageCardsJSON(context.WithoutCancel(ctx), state.lastAssistantMsgID, string(b)); err != nil {
			log.Printf("[orch] save image_cards_json error: %v", err)
		}
	}()
	o.loadExposure(ctx, req, userMsg, state)
	defer o.persistExposure(ctx, req, userMsg, state)

	maxIter := o.maxIterations
	if req.MaxIterations > 0 {
		maxIter = req.MaxIterations
	}
	for iter := 0; iter < maxIter; iter++ {
		if o.runOneRound(ctx, events, o.pickClient(req), req, systemPrompt, retrieveResult, state, iter) {
			return
		}
	}

	// 达到 max_iterations 仍未收敛：执行收尾轮（注入收尾指令 + 禁用工具，强制输出总结），
	// 不再直接报"任务未完成"硬错误。
	o.runFinalRound(ctx, events, req, systemPrompt, retrieveResult, state, maxIter)
}

// runFinalRound — 收尾轮：达到 max_iterations 后的最后一轮 LLM 调用。
// 在 state.msgs 追加收尾指令（仅内存不落库，避免污染历史前缀缓存），
// 并以空工具集调用 LLM，强制其输出最终总结。
func (o *Orchestrator) runFinalRound(
	ctx context.Context,
	events chan<- *llm.StreamEvent,
	req *RunRequest,
	systemPrompt string,
	retrieveResult *ctxflow.RetrieveResult,
	state *reactState,
	iter int,
) {
	state.finalRound = true
	state.msgs = append(state.msgs, llm.Message{Role: "assistant", Content: finalRoundPrompt})
	log.Printf("[orch] final round: max iterations reached, forcing summary (msgs=%d)", len(state.msgs))

	done := o.runOneRound(ctx, events, o.pickClient(req), req, systemPrompt, retrieveResult, state, iter)
	if !done {
		// 兜底：收尾轮仍未结束（如 prompt-eng 模式 LLM 仍返回工具调用），保留硬错误行为
		o.sendEvent(events, &llm.StreamEvent{Type: "error", Error: UserErrorMessage(ErrMaxIterations)})
		state.outcome = activity.OutcomeFailed
		o.emitDone(events, req.ConversationID, state.lastAssistantMsgID, state.userMsgID, "max iterations reached", idsByTypeFromResult(retrieveResult), state.artifactRefs, state.imageCards, state.maxPromptTokens, o.contextWindowFor(req.DeepMode && o.proClient != nil))
	}
}

// exposureWindowKey 返回当前会话窗口的暴露 key（与 prepareUserMsg 的 SessionStart 同口径）。
func exposureWindowKey(req *RunRequest, userMsg *model.Message) string {
	if req.Window.IsNewSession {
		return userMsg.ID
	}
	return req.Window.SessionStartMsgID
}

// loadExposure 从会话 Extra 加载本窗口的已暴露函数。
// key 不匹配（新窗口/无记录）→ 空集。仅 native FC 主循环使用。
// 兼容旧格式：裸组名条目（无 "."）展开为该组全部函数。
func (o *Orchestrator) loadExposure(ctx context.Context, req *RunRequest, userMsg *model.Message, state *reactState) {
	state.exposedTools = map[string]bool{}
	if model.ModeRestrictsTools(req.Mode) {
		return
	}
	extra, err := o.convRepo.GetExtra(ctx, req.ConversationID)
	if err != nil {
		log.Printf("[orch] loadExposure GetExtra error: %v", err)
		return
	}
	if extra == nil || extra.ToolExposure == nil {
		return
	}
	if extra.ToolExposure.SessionStartMsgID != exposureWindowKey(req, userMsg) {
		return // 旧窗口记录，自然失效
	}
	for _, entry := range extra.ToolExposure.Tools {
		if strings.Contains(entry, ".") {
			state.exposedTools[entry] = true
			continue
		}
		if t := o.registry.Get(entry); t != nil {
			for _, f := range t.Functions() {
				state.exposedTools[entry+"."+f.Name] = true
			}
		}
	}
}

// persistExposure 把本窗口的已暴露函数写回会话 Extra。
// 走事务内的 UpdateExtraField 读-改-写，只改 ToolExposure 字段，绝不覆盖并发写入的其它字段
// （used_tool_ids / subagent_type 等）。空集不写（避免无意义 DB 写）。
// 持久化失败降级为日志（下次 run 重新暴露，无副作用）。
func (o *Orchestrator) persistExposure(ctx context.Context, req *RunRequest, userMsg *model.Message, state *reactState) {
	if model.ModeRestrictsTools(req.Mode) || len(state.exposedTools) == 0 {
		return
	}
	state.expMutex.Lock()
	entries := make([]string, 0, len(state.exposedTools))
	for e := range state.exposedTools {
		entries = append(entries, e)
	}
	sort.Strings(entries)
	state.expMutex.Unlock()

	key := exposureWindowKey(req, userMsg)
	err := o.convRepo.UpdateExtraField(ctx, req.ConversationID, func(extra *model.ConversationExtra) {
		if extra.ToolExposure == nil {
			extra.ToolExposure = &model.ToolExposure{}
		}
		extra.ToolExposure.SessionStartMsgID = key
		extra.ToolExposure.Tools = entries
	})
	if err != nil {
		log.Printf("[orch] persistExposure UpdateExtraField error: %v", err)
	}
}

// runOneRound 执行一轮 ReAct：LLM 调用 → 流式收集 → done/error 处理，返回 true 表示对话结束。
func (o *Orchestrator) runOneRound(
	ctx context.Context,
	events chan<- *llm.StreamEvent,
	client llm.LLMClient,
	req *RunRequest,
	systemPrompt string,
	retrieveResult *ctxflow.RetrieveResult,
	state *reactState,
	round int,
) bool {
	if ctx.Err() != nil {
		log.Printf("[orch] context cancelled: %v", ctx.Err())
		o.sendEvent(events, &llm.StreamEvent{Type: "error", Error: UserErrorMessage(ErrContextCancelled)})
		o.sendEvent(events, &llm.StreamEvent{Type: "done"})
		return true
	}

	state.nativeFCTextDeferred = o.shouldVerify(req, state)
	if _, ok := llmcost.ScenarioFromContext(ctx); !ok {
		ctx = llmcost.WithScenario(ctx, llmcost.Scenario{
			Category:    llmcost.CategoryMainChat,
			SubCategory: llmcost.SubReActLoop,
			UserID:      req.UserID,
			ConvID:      req.ConversationID,
		})
	}
	streamEvents, err := client.Chat(ctx, o.mkLlmChatReq(req, systemPrompt, state))
	if err != nil {
		log.Printf("[orch] round %d LLM error: %v", round+1, err)
		// 主动取消/停止（runCtx 被取消）：静默退出，不向用户报"服务出错"
		if ctx.Err() != nil {
			o.sendEvent(events, &llm.StreamEvent{Type: "done"})
			return true
		}
		o.sendEvent(events, &llm.StreamEvent{Type: "error", Error: UserErrorMessage(ErrLLMApi)})
		state.outcome = activity.OutcomeFailed
		return true
	}

	var streamContent, streamReasoning strings.Builder
	for se := range streamEvents {
		switch se.Type {
		case "text_delta":
			streamContent.WriteString(se.Content)
			// verify 轮暂缓推送，待检验通过后再补推，避免把可能被推翻的草稿实时露给用户
			if !state.nativeFCTextDeferred {
				o.sendEvent(events, se)
			}
		case "thought_delta":
			streamReasoning.WriteString(se.Content)
			o.sendEvent(events, se)
		case "done":
			if se.Usage != nil && se.Usage.PromptTokens > state.maxPromptTokens {
				state.maxPromptTokens = se.Usage.PromptTokens
			}
			log.Printf("[orch] round %d response: content=%d, reasoning=%d, tool_calls=%d, voice=%v",
				round+1, streamContent.Len(), streamReasoning.Len(), len(se.ToolCalls), req.VoiceMode)
			return o.finalizeRound(ctx, events, se, streamContent.String(), streamReasoning.String(), req, systemPrompt, retrieveResult, state)
		case "error":
			state.outcome = activity.OutcomeFailed
			o.sendEvent(events, se)
			return true
		}
	}
	return false
}

// voiceToolRoundReminder — 语音轮在工具返回后补的一句提醒（只进本次请求，不落库）。
// 工具轮的大段 tool 结果是上下文末尾离模型最近的内容，最容易诱发复述；
// system prompt 里的语音约束此时已隔了几万 token，靠尾巴这句把注意力拉回来。
const voiceToolRoundReminder = "（语音轮）只回结论和关键依据，不要复述上面的工具返回细节。"

// mkLlmChatReq 组装单轮 LLM 请求。
func (o *Orchestrator) mkLlmChatReq(req *RunRequest, systemPrompt string, state *reactState) *llm.ChatRequest {
	isProMode := req.DeepMode && o.proClient != nil
	temperature := req.Temperature
	if temperature == nil {
		temperature = o.defaultTemperature
	}
	maxTokens := req.MaxTokens
	if maxTokens == nil {
		maxTokens = o.defaultMaxTokens
	}
	thinking := req.Thinking
	if thinking == nil && isProMode {
		t := true
		thinking = &t
	}
	var tools []llm.ToolDefinition
	excludes := o.runExcludes(state)
	// plan：服务端只读函数 + 客户端 fs 只读三函数（写操作执行级仍被拦截）；work：渐进式暴露。
	if !state.finalRound && req.Mode == model.ConvModePlan {
		tools = filterToolDefs(o.registry.ReadOnlyToolDefinitions(), excludes)
		tools = append(tools, filterToolDefs(buildClientToolDefs(planAllowedClientTools(req.ClientTools), o.registry), excludes)...)
	} else if !state.finalRound {
		// 渐进式暴露：常驻 expose_tools + 已暴露函数（函数粒度）的完整定义 + 客户端工具。
		state.expMutex.Lock()
		exposed := make([]string, 0, len(state.exposedTools))
		for e := range state.exposedTools {
			exposed = append(exposed, e)
		}
		sort.Strings(exposed)
		state.expMutex.Unlock()
		tools = append(tools, o.exposeToolsDefinition())
		exposedDefs := o.registry.GetLLMToolsFiltered(exposedFuncTools(exposed))
		tools = append(tools, filterExposedFuncDefs(exposedDefs, exposed)...)
		tools = append(tools, filterExposedFuncDefs(buildClientToolDefs(filterSubAgentOnlyClientTools(req.ClientTools, o.subAgentOnlyClientTools), o.registry), exposed)...)
		tools = filterToolDefs(tools, excludes)
	}
	// 语音轮：最后一次工具返回后补一句「只回结论」。只改本次请求的副本，
	// state.msgs 与落库内容都不动；消息序列仍是 assistant(tool_calls) → tool，不插 user 消息。
	msgs := state.msgs
	if req.VoiceMode && len(msgs) > 0 && msgs[len(msgs)-1].Role == "tool" {
		msgs = append([]llm.Message(nil), msgs...)
		msgs[len(msgs)-1].Content += "\n\n" + voiceToolRoundReminder
	}
	return &llm.ChatRequest{
		SystemPrompt: systemPrompt,
		Messages:     msgs,
		Tools:        tools,
		Temperature:  temperature,
		MaxTokens:    maxTokens,
		UserID:       req.UserID,
		Thinking:     thinking,
	}
}

// handleOneRoundResponse 处理一轮响应，更新 state 中的消息和工具调用状态。
// 返回 true 表示本轮对话结束。
//
// 主聊天只走原生 function calling：工具调用已由 API 在 done 事件中解析进 msg.ToolCalls，
// 文本一律视为 markdown 原文。绝不再对文本做「Flash JSON 信封」解析——那会把正文里
// 内联的 JSON（代码块、JSON-RPC 示例等）当成信封，从第一个 '{' 起截断后落库。
func (o *Orchestrator) handleOneRoundResponse(
	ctx context.Context,
	events chan<- *llm.StreamEvent,
	msg llm.Message,
	req *RunRequest,
	systemPrompt string,
	retrieveResult *ctxflow.RetrieveResult,
	state *reactState,
) bool {
	// 有工具调用：保存 assistant（含 tool_calls）→ 并发执行 → 收集结果，继续 ReAct 循环
	if len(msg.ToolCalls) > 0 {
		internalTCs := nativeToolCallsToInternal(msg.ToolCalls)
		state.lastAssistantMsgID = o.saveAssistantMsg(ctx, req.ConversationID, req.UserID, msg, traceFromResult(retrieveResult), req.HiddenRound)
		state.msgs = append(state.msgs, msg)
		state.allToolCalls = append(state.allToolCalls, internalTCs...)
		mainClients := mainLoopClientTools(req.ClientTools, o.subAgentOnlyClientTools, req.Mode)
		toolCallResults := o.executeConcurrently(ctx, events, req.UserID, req.ConversationID, req.TurnID, o.registry, internalTCs, clientToolIndex(mainClients, o.registry), state, req.Mode, toToolClientInfos(req.ClientTools))
		for i := range toolCallResults {
			if toolResultIsUntrusted(internalTCs[i], toolCallResults[i].result) {
				if !state.tainted {
					log.Printf("[provenance] run tainted by %s.%s", internalTCs[i].Tool, internalTCs[i].Function)
				}
				state.tainted = true
			}
		}
		state.artifactRefs = mergeArtifactRefs(state.artifactRefs, artifactRefsFromResults(toolCallResults))
		state.imageCards = mergeImageCards(state.imageCards, imageCardsFromResults(toolCallResults))
		state.msgs = o.collectToolResultsNative(ctx, internalTCs, msg.ToolCalls, toolCallResults, events, req.ConversationID, req.UserID, state.msgs, req.HiddenRound)
		return false
	}

	// 无工具调用：纯文本回复（文本已在 runOneRound 中实时/收尾推送）
	if o.shouldVerify(req, state) {
		return o.verifyAndMaybeRetry(ctx, events, msg, req, systemPrompt, retrieveResult, state)
	}
	state.lastAssistantMsgID = o.saveAssistantMsg(ctx, req.ConversationID, req.UserID, msg, traceFromResult(retrieveResult), req.HiddenRound)
	return true
}

// ephemeralToolExcludes — 无痕会话对模型隐藏的写记忆工具。
// 无痕只销毁会话域痕迹，记忆行会永留（见 docs/design/ephemeral-conversation.md）；
// 这里只是不给模型机会（省一轮），真正的闸口是 record_memory 的 EphemeralChecker。
func ephemeralToolExcludes(req *RunRequest) []string {
	if req == nil || !req.Ephemeral {
		return nil
	}
	return []string{"record_memory"}
}

// newReActState 构造本轮循环状态。单独提出来是为了让「req.Ephemeral → extraExcludes」
// 这条接线可测：测试从 RunRequest 走到 state，而不是手工往 state 里塞字段。
func newReActState(req *RunRequest, userMsg *model.Message) *reactState {
	return &reactState{
		msgs:          append(req.Messages, llm.Message{Role: "user", Content: *userMsg.XMLContext, Images: req.UserImages}),
		userMsgID:     userMsg.ID,
		userImageIDs:  req.UserImageIDs,
		outcome:       activity.OutcomeCompleted,
		extraExcludes: ephemeralToolExcludes(req),
	}
}

// runExcludes — 本轮生效的隐藏工具：全局 chat.tool_excludes + 本轮追加。
// 有追加时返回新切片，绝不原地 append o.toolExcludes（会污染全局配置的底层数组）。
func (o *Orchestrator) runExcludes(state *reactState) []string {
	if state == nil || len(state.extraExcludes) == 0 {
		return o.toolExcludes
	}
	out := make([]string, 0, len(o.toolExcludes)+len(state.extraExcludes))
	out = append(out, o.toolExcludes...)
	return append(out, state.extraExcludes...)
}
