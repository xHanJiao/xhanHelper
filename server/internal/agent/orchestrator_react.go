package agent

import (
	"context"
	"encoding/json"
	"strings"
	"time"

	"github.com/google/uuid"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/logging"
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
		logging.L().Error("[orch] save user msg", zap.Error(err))
		o.sendEvent(events, &llm.StreamEvent{Type: "error", Error: UserErrorMessage(ErrInternal)})
		return
	}
	// 本轮消耗归属锚点：其后所有派生 ctx（工具执行/verify/subagent/reminder 等）自动继承。
	ctx = llmcost.WithTurnAnchor(ctx, userMsg.ID)

	// 本轮 turn id：仍下发给客户端工具 payload 做归组（协议字段保留）；活动埋点下线后不再挂事件。
	req.TurnID = uuid.NewString()
	var state *reactState

	util.SafeGo(func() {
		if err := o.convRepo.Touch(ctx, req.ConversationID); err != nil {
			logging.L().Error(fmt.Sprintf("[orch] touch conversation conv=%s", req.ConversationID), zap.Error(err))
		}
	})
	util.SafeGo(func() { o.saveUserMsgEmbedding(userMsg.ID, queryVec, req.UserID, req.ConversationID) })

	// 图片已挂到消息上 → 标记为"被引用"，驱动清理保留期（未被引用的孤儿图短窗口就删）
	if o.imageStore != nil && len(req.UserImageIDs) > 0 {
		if err := o.imageStore.Repo().MarkReferenced(ctx, req.UserImageIDs, req.UserID); err != nil {
			logging.L().Error("[orch] mark images referenced", zap.Error(err))
		}
	}

	// 在整个 ReAct 循环结束后通知外部（用于重置会话空闲后处理任务）。
	if o.onChatEnd != nil {
		defer o.onChatEnd(req.UserID, req.ConversationID)
	}

	state = newReActState(req, userMsg)
	state.confirm = o.makeConfirmFunc(ctx, req, req.TurnID, events)
	state.confirmSupported = req.SupportsToolConfirm && state.confirm != nil
	state.mcpCatalog = req.MCPCatalog
	// 完整一轮结束后判断自动 compaction（每 Run 一次；失败/停止/无最终回复不触发）
	defer o.maybeTriggerAutoCompactionForTurn(ctx, req, state)
	// HTML 产物引用挂到本轮最后一条 assistant 消息上（正文在 artifacts 表，消息只存 id）。
	// 用 WithoutCancel：用户点停止/断线不该让卡片丢失。
	defer func() {
		if len(state.artifactRefs) == 0 || state.lastAssistantMsgID == "" {
			return
		}
		b, err := json.Marshal(compactArtifactRefs(state.artifactRefs))
		if err != nil {
			logging.L().Error("[orch] marshal artifacts", zap.Error(err))
			return
		}
		if err := o.msgRepo.SetArtifactsJSON(context.WithoutCancel(ctx), state.lastAssistantMsgID, string(b)); err != nil {
			logging.L().Error("[orch] save artifacts_json", zap.Error(err))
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
			logging.L().Error("[orch] marshal image_cards", zap.Error(err))
			return
		}
		if err := o.msgRepo.SetImageCardsJSON(context.WithoutCancel(ctx), state.lastAssistantMsgID, string(b)); err != nil {
			logging.L().Error("[orch] save image_cards_json", zap.Error(err))
		}
	}()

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
	// 收尾指令用 user 消息追加：deep mode thinking 下 assistant 消息必须带 reasoning_content，
	// 合成 assistant 指令没有 reasoning，会被 API 400 拒绝。
	state.msgs = append(state.msgs, llm.Message{Role: "user", Content: finalRoundPrompt})
	logging.S().Infof("[orch] final round: max iterations reached, forcing summary (msgs=%d)", len(state.msgs))

	done := o.runOneRound(ctx, events, o.pickClient(req), req, systemPrompt, retrieveResult, state, iter)
	if !done {
		// 兜底：收尾轮仍未结束（如 prompt-eng 模式 LLM 仍返回工具调用），保留硬错误行为
		o.sendEvent(events, &llm.StreamEvent{Type: "error", Error: UserErrorMessage(ErrMaxIterations)})
		state.failed = true
		o.emitDone(events, req.ConversationID, state.lastAssistantMsgID, state.userMsgID, "max iterations reached", idsByTypeFromResult(retrieveResult), state.artifactRefs, state.imageCards, state.maxPromptTokens, o.contextWindowFor(req.DeepMode && o.proClient != nil))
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
		logging.L().Warn("[orch] context cancelled", zap.Error(ctx.Err()))
		o.sendEvent(events, &llm.StreamEvent{Type: "error", Error: UserErrorMessage(ErrContextCancelled)})
		o.sendEvent(events, &llm.StreamEvent{Type: "done"})
		return true
	}

	state.nativeFCTextDeferred = o.shouldVerify(req, state)
	// 无条件覆盖：避免上游残留 Scenario（如工具内循环）沿用错误子场景。
	ctx = llmcost.WithScenario(ctx, llmcost.SubReActLoop, llmcost.ScenarioSpec{
		UserID: req.UserID,
		ConvID: req.ConversationID,
	})
	chatReq := o.mkLlmChatReq(req, systemPrompt, state)
	if snap := newCompactionSnapshot(client, chatReq); snap != nil {
		snap.CurrentUserIdx = state.turnStartIdx
		snap.CurrentUserText = state.currentUserText
		state.lastMainSnapshot = snap
	}
	streamEvents, err := client.Chat(ctx, chatReq)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[orch] round %d LLM", round+1), zap.Error(err))
		// 主动取消/停止（runCtx 被取消）：静默退出，不向用户报"服务出错"
		if ctx.Err() != nil {
			o.sendEvent(events, &llm.StreamEvent{Type: "done"})
			return true
		}
		// 上下文超限：同步压缩当前轮之前的历史后重发一次（不递归，只一次）
		if llm.IsContextOverflowError(err) {
			recovered, rerr := o.recoverMainOverflow(ctx, req, state, systemPrompt, client)
			if recovered {
				return o.runOneRound(ctx, events, client, req, systemPrompt, retrieveResult, state, round)
			}
			if rerr != nil {
				o.sendEvent(events, &llm.StreamEvent{Type: "error", Error: UserErrorMessage(rerr)})
				state.failed = true
				return true
			}
		}
		o.sendEvent(events, &llm.StreamEvent{Type: "error", Error: UserErrorMessage(ErrLLMApi)})
		state.failed = true
		// 不发 done：客户端以 error 为终帧；万一 error 帧丢失、流以 2xx 关闭，
		// 由 SSEClient.onComplete 兜底收尾（见 Swift 断线兜底）。裸 done 还会触发
		// controller 的 mergeTitle，给错误提示多搭一次标题 LLM 调用。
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
			logging.S().Infof("[orch] round %d response: content=%d, reasoning=%d, tool_calls=%d, voice=%v", round+1, streamContent.Len(), streamReasoning.Len(), len(se.ToolCalls), req.VoiceMode)
			return o.finalizeRound(ctx, events, se, streamContent.String(), streamReasoning.String(), req, systemPrompt, retrieveResult, state)
		case "error":
			if ctx.Err() == nil && llm.IsContextOverflowText(se.Error) {
				recovered, rerr := o.recoverMainOverflow(ctx, req, state, systemPrompt, client)
				if recovered {
					go func(ch <-chan *llm.StreamEvent) {
						for range ch {
						}
					}(streamEvents)
					return o.runOneRound(ctx, events, client, req, systemPrompt, retrieveResult, state, round)
				}
				if rerr != nil {
					state.failed = true
					o.sendEvent(events, &llm.StreamEvent{Type: "error", Error: UserErrorMessage(rerr)})
					return true
				}
			}
			state.failed = true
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
	if !state.finalRound {
		// P3 / Part 3：plan/work 共用同一份 tools 定义字节（主循环固定工具集 + 客户端主循环白名单），
		// plan 的只读限制放在执行层（Registry plan 校验 + executeConcurrently 客户端拦截）。
		tools = filterToolDefs(o.registry.GetLLMToolsFiltered(mainLoopServerTools), excludes)
		tools = append(tools, filterToolDefs(o.registry.PartialMainLoopToolDefs(), excludes)...)
		mainClient := mainLoopClientTools(nil, o.subAgentOnlyClientTools)
		clientDefs := buildClientToolDefs(mainClient, o.registry)
		tools = append(tools, filterToolDefs(clientDefs, excludes)...)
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
		state.lastAssistantMsgID = o.saveAssistantMsg(ctx, req.ConversationID, req.UserID, msg, traceFromResult(retrieveResult))
		state.msgs = append(state.msgs, msg)
		state.allToolCalls = append(state.allToolCalls, internalTCs...)
		mainClients := mainLoopClientTools(nil, o.subAgentOnlyClientTools)
		toolCallResults := o.executeConcurrently(ctx, events, req.UserID, req.ConversationID, req.TurnID, o.registry, internalTCs, clientToolIndex(mainClients, o.registry), state, req.Mode, toToolClientInfos(req.ClientTools))
		state.artifactRefs = mergeArtifactRefs(state.artifactRefs, artifactRefsFromResults(toolCallResults))
		state.imageCards = mergeImageCards(state.imageCards, imageCardsFromResults(toolCallResults))
		state.msgs = o.collectToolResultsNative(ctx, internalTCs, msg.ToolCalls, toolCallResults, events, req.ConversationID, req.UserID, state.msgs)
		return false
	}

	// 无工具调用：纯文本回复（文本已在 runOneRound 中实时/收尾推送）
	if o.shouldVerify(req, state) {
		return o.verifyAndMaybeRetry(ctx, events, msg, req, systemPrompt, retrieveResult, state)
	}
	state.lastAssistantMsgID = o.saveAssistantMsg(ctx, req.ConversationID, req.UserID, msg, traceFromResult(retrieveResult))
	o.markTurnFinal(state, &msg)
	return true
}

// ephemeralToolExcludes — 无痕会话对模型隐藏的写记忆工具。
// 无痕只销毁会话域痕迹，记忆行会永留（见 docs/design/ephemeral-conversation.md）；
// 这里只是不给模型机会（省一轮），真正的闸口是 record_memory 的 EphemeralChecker。
func ephemeralToolExcludes(req *RunRequest) []string {
	if req == nil || !req.Ephemeral {
		return nil
	}
	return []string{"record_memory", "record_person"}
}

// newReActState 构造本轮循环状态。单独提出来是为了让「req.Ephemeral → extraExcludes」
// 这条接线可测：测试从 RunRequest 走到 state，而不是手工往 state 里塞字段。
func newReActState(req *RunRequest, userMsg *model.Message) *reactState {
	return &reactState{
		msgs:            append(req.Messages, llm.Message{Role: "user", Content: *userMsg.XMLContext, Images: req.UserImages}),
		userMsgID:       userMsg.ID,
		userImageIDs:    req.UserImageIDs,
		extraExcludes:   ephemeralToolExcludes(req),
		turnStartIdx:    len(req.Messages),
		currentUserText: SimpleUserContent(userMsg),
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
