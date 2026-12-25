package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"go.uber.org/zap"

	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// verifyResult — Flash 检验返回的结构
type verifyResult struct {
	Complete       bool     `json:"complete"`
	Hallucinations []string `json:"hallucinations"`
	MissingAspects []string `json:"missing_aspects"`
	Suggestion     string   `json:"suggestion"`
}

func (o *Orchestrator) shouldVerify(req *RunRequest, state *reactState) bool {
	enabled := o.verifyEnabled
	if req.VerifyEnabled != nil {
		enabled = *req.VerifyEnabled
	}
	return enabled && len(state.allToolCalls) > 0 && !req.SkipRetrieval && !state.finalRound
}

func (o *Orchestrator) verifyAndMaybeRetry(
	ctx context.Context,
	events chan<- *llm.StreamEvent,
	msg llm.Message,
	req *RunRequest,
	systemPrompt string,
	retrieveResult *ctxflow.RetrieveResult,
	state *reactState,
) bool {
	if state.verifyRetries >= o.verifyMaxRetries {
		logging.L().Warn("[verify] max retries reached, accepting draft",
			zap.Int("retries", state.verifyRetries),
			zap.Int("max_retries", o.verifyMaxRetries))
		state.lastAssistantMsgID = o.saveAssistantMsg(ctx, req.ConversationID, req.UserID, msg, traceFromResult(retrieveResult))
		o.markTurnFinal(state, &msg)
		return true
	}

	state.verifyRetries++
	logging.L().Info("[verify] round start",
		zap.Int("retries", state.verifyRetries),
		zap.Int("max_retries", o.verifyMaxRetries))

	// 发 verify:checking 事件
	o.sendVerifyEvent(events, "checking", state.verifyRetries, "")

	// 选模型
	client := o.flashClient
	if o.verifyModel == "pro" && o.proClient != nil {
		client = o.proClient
	}

	// 构建检验请求——复用对话的 system prompt（与上一次主对话调用完全一致 → 前缀缓存命中），
	// 检验指令 + 被检验的对话上下文编码为追加的一条用户消息（不修改 system prompt 与历史）。
	verifyPrompt := o.buildVerifyPrompt(msg)
	verifyInstructions := `你是一个内容检验助手。请判断模型的回复是否完整、准确。

严格按以下 JSON 格式回复，不要加任何额外文字：
{"complete":true或false,"hallucinations":["模型捏造的事实，必须能在工具返回数据中找到依据，没有则为空数组"],"missing_aspects":["还缺少的信息维度，如未查笔记/未查记忆/未查账单等，没有则为空数组"],"suggestion":"针对缺失或幻觉的具体建议，complete为true且无幻觉时留空"}

检验标准：
- complete: 用户问题是否已被充分回答？信息源是否需要多角度交叉验证？
- hallucinations: 回复中的数据必须在【工具返回数据】或【system prompt 检索上下文】中找到依据。检索上下文中的信息是合法的已知事实，模型引用它们不算幻觉。
- 不要因为措辞风格标记为幻觉，只标记实质性的数据错误`

	// 完整历史 + 检验任务 = 最终消息列表；history 前缀与上次主对话调用一致 → 缓存命中，仅增量 token 付费
	verifyMsgs := make([]llm.Message, 0, len(state.msgs)+1)
	verifyMsgs = append(verifyMsgs, state.msgs...)
	verifyMsgs = append(verifyMsgs, llm.Message{Role: "user", Content: verifyInstructions + "\n\n" + verifyPrompt})

	// 保存检验请求到 DB（调试页可见）；无条件覆盖，保留无上游场景时的 UserID/ConvID 兜底。
	ctx = llmcost.WithScenario(ctx, llmcost.SubVerify, llmcost.ScenarioSpec{
		UserID: req.UserID,
		ConvID: req.ConversationID,
	})
	verifyMsg, err := client.ChatSync(ctx, &llm.ChatRequest{
		SystemPrompt: systemPrompt,
		Messages:     verifyMsgs,
	})
	if err != nil {
		logging.L().Warn("[verify] LLM call error", zap.Error(err))
		o.sendVerifyEvent(events, "done", state.verifyRetries, "")
		state.lastAssistantMsgID = o.saveAssistantMsg(ctx, req.ConversationID, req.UserID, msg, traceFromResult(retrieveResult))
		o.markTurnFinal(state, &msg)
		return true
	}

	var vr verifyResult
	if err := json.Unmarshal([]byte(verifyMsg.Content), &vr); err != nil {
		logging.L().Warn("[verify] parse result error",
			zap.Int("content_chars", utf8.RuneCountInString(verifyMsg.Content)),
			zap.Error(err))
		o.sendVerifyEvent(events, "done", state.verifyRetries, "")
		state.lastAssistantMsgID = o.saveAssistantMsg(ctx, req.ConversationID, req.UserID, msg, traceFromResult(retrieveResult))
		o.markTurnFinal(state, &msg)
		return true
	}

	logging.L().Info("[verify] result",
		zap.Bool("complete", vr.Complete),
		zap.Int("hallucinations", len(vr.Hallucinations)),
		zap.Int("missing", len(vr.MissingAspects)))

	// 通过：无幻觉且完成
	if vr.Complete && len(vr.Hallucinations) == 0 {
		o.saveVerifyFeedback(ctx, req.ConversationID, req.UserID, "检验通过：无幻觉，回复完整", systemPrompt, verifyInstructions+"\n\n"+verifyPrompt)
		logging.L().Info("[verify] round passed", zap.Int("retries", state.verifyRetries))
		o.sendVerifyEvent(events, "done", state.verifyRetries, "")
		state.lastAssistantMsgID = o.saveAssistantMsg(ctx, req.ConversationID, req.UserID, msg, traceFromResult(retrieveResult))
		o.markTurnFinal(state, &msg)
		return true
	}

	// 不通过：存档草稿（IsInternal），注入反馈，继续
	logging.L().Warn("[verify] round failed",
		zap.Int("retries", state.verifyRetries),
		zap.Bool("complete", vr.Complete),
		zap.Int("hallucinations", len(vr.Hallucinations)),
		zap.Int("missing", len(vr.MissingAspects)))
	o.sendVerifyEvent(events, "retry", state.verifyRetries, vr.Suggestion)
	o.saveAssistantMsgInternal(ctx, req.ConversationID, req.UserID, msg, traceFromResult(retrieveResult))

	feedback := o.buildVerifyFeedback(vr)
	o.saveVerifyFeedback(ctx, req.ConversationID, req.UserID, feedback, systemPrompt, verifyInstructions+"\n\n"+verifyPrompt)
	state.msgs = append(state.msgs, llm.Message{Role: "assistant", Content: msg.Content, ReasoningContent: msg.ReasoningContent, EncryptedContent: msg.EncryptedContent})
	state.msgs = append(state.msgs, llm.Message{
		Role:    "user",
		Content: feedback,
	})
	return false
}

// buildVerifyPrompt 输出待检验的模型回复草稿。
// 对话历史（用户问题、工具调用、工具返回）经 verifyMsgs 以原始消息格式传给检验 LLM，
// 草稿回复是消息列表中尚不存在的内容，这里单独补充。
func (o *Orchestrator) buildVerifyPrompt(msg llm.Message) string {
	return "【模型回复草稿】\n" + msg.Content
}

func (o *Orchestrator) buildVerifyFeedback(vr verifyResult) string {
	var parts []string
	parts = append(parts, "[系统] 内部检验发现以下问题：")

	for i, h := range vr.Hallucinations {
		parts = append(parts, fmt.Sprintf("(%d) 幻觉：%s", i+1, h))
	}
	for i, m := range vr.MissingAspects {
		parts = append(parts, fmt.Sprintf("(%d) 缺失：%s", i+1, m))
	}
	if vr.Suggestion != "" {
		parts = append(parts, "建议："+vr.Suggestion)
	}
	parts = append(parts, "请修正你的回复并重新输出，确保所有事实都有依据，信息维度完整。注意：这是内部质量检查，不要对这段话道歉或解释（如'你说得对，我确实算错了'），直接生成修正后的最终回复，就像它是你对用户问题的第一次回答。")

	return strings.Join(parts, "\n")
}

func (o *Orchestrator) sendVerifyEvent(events chan<- *llm.StreamEvent, status string, retry int, reason string) {
	content, _ := json.Marshal(map[string]interface{}{
		"status": status,
		"retry":  retry,
		"reason": reason,
	})
	o.sendEvent(events, &llm.StreamEvent{Type: "verify", Content: string(content)})
}

// saveVerifyFeedback 将检验反馈存为内部系统消息（含检验请求 request_json），调试页可见
func (o *Orchestrator) saveVerifyFeedback(ctx context.Context, convID, userID, feedback, systemPrompt, userPrompt string) {
	if o.msgRepo == nil || convID == "" {
		return
	}
	reqJSON, err := json.Marshal(map[string]interface{}{
		"messages": []map[string]string{
			{"role": "system", "content": systemPrompt},
			{"role": "user", "content": userPrompt},
		},
	})
	if err != nil {
		logging.L().Error("[verify] marshal request error", zap.Error(err))
		return
	}
	reqStr := string(reqJSON)
	msg := &model.Message{
		ID:             idgen.NewMessageID(),
		UserID:         userID,
		ConversationID: convID,
		Role:           "system",
		Content:        feedback,
		IsInternal:     true,
		Status:         model.MsgStatusNormal,
	}
	if err := o.msgRepo.Create(ctx, msg); err != nil {
		logging.L().Error("[verify] save feedback error", zap.Error(err))
		return
	}
	// 消息落库成功后才异步刷 request_json（避免对不存在的行做无效 UPDATE）
	if o.debugPersistJSON {
		o.debugJSONSink.Submit(msg.ID, &reqStr)
	}
}
