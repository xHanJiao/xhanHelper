package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// finalizeRound 处理一轮 ReAct 的 done 事件，返回 true 表示本轮对话结束。
func (o *Orchestrator) finalizeRound(
	ctx context.Context,
	events chan<- *llm.StreamEvent,
	se *llm.StreamEvent,
	streamContent, streamReasoning string,
	req *RunRequest,
	systemPrompt string,
	retrieveResult *ctxflow.RetrieveResult,
	state *reactState,
) bool {
	if streamReasoning != "" {
		o.sendEvent(events, &llm.StreamEvent{Type: "thought_done", Content: ""})
	}

	msg := newAssistantMessage(streamContent, streamReasoning, se)

	done := o.handleOneRoundResponse(ctx, events, msg, req, systemPrompt, retrieveResult, state)
	if done {
		// verify 轮文本曾被暂缓推送，收尾时按整段补推（假流式），与实时聊天观感一致
		if state.nativeFCTextDeferred && streamContent != "" {
			o.streamTextChunks(ctx, events, streamContent)
		}
		o.emitDone(events, req.ConversationID, state.lastAssistantMsgID, state.userMsgID, "", idsByTypeFromResult(retrieveResult), state.artifactRefs, state.imageCards, state.maxPromptTokens, o.contextWindowFor(req.DeepMode && o.proClient != nil))
	}
	return done
}

func newAssistantMessage(streamContent string, streamReasoning string, se *llm.StreamEvent) llm.Message {
	return llm.Message{
		Role:             "assistant",
		Content:          streamContent,
		ReasoningContent: streamReasoning,
		EncryptedContent: se.EncryptedContent,
		ToolCalls:        se.ToolCalls,
		RequestJSON:      se.RequestJSON,
		ResponseJSON:     se.ResponseJSON,
		Usage:            se.Usage,
	}
}

// —— 单轮响应处理 ——

// saveAssistantMsgInternal 以 IsInternal=true 保存草稿，仅存档不展示
func (o *Orchestrator) saveAssistantMsgInternal(ctx context.Context, convID, userID string, msg llm.Message, trace *ctxflow.RetrieveTrace) string {
	return o.saveAssistantMsgWithFlags(ctx, convID, userID, msg, trace, true)
}

// DebugJSONSink — 调试 JSON 异步持久化接口：消息落库后把 request_json 交给后台限频写入。
type DebugJSONSink interface {
	Submit(msgID string, reqJSON *string) bool
}

// NoopDebugJSONSink — debug_persist_json 关闭时的空实现。
type NoopDebugJSONSink struct{}

func (NoopDebugJSONSink) Submit(string, *string) bool { return false }

func (o *Orchestrator) saveAssistantMsgWithFlags(ctx context.Context, convID, userID string, msg llm.Message, trace *ctxflow.RetrieveTrace, isInternal bool) string {
	if o.msgRepo == nil || convID == "" {
		return ""
	}
	mid := idgen.NewMessageID()
	modelMsg := &model.Message{
		ID:             mid,
		UserID:         userID,
		ConversationID: convID,
		Role:           "assistant",
		Content:        msg.Content,
		IsInternal:     isInternal,
		Status:         model.MsgStatusNormal,
	}
	mergeMsgExtra(modelMsg, func(extra *MsgExtra) {
		if msg.Usage != nil {
			extra.Usage = msg.Usage
		}
		if trace != nil {
			extra.Providers = trace.Providers
		}
	})
	if msg.ReasoningContent != "" {
		rc := msg.ReasoningContent
		modelMsg.ReasoningContent = &rc
	}
	if msg.EncryptedContent != "" {
		ec := msg.EncryptedContent
		modelMsg.EncryptedContent = &ec
	}
	// 主聊天只走原生 FC，工具调用直接来自 msg.ToolCalls（done 事件已解析）。
	// 不再回头从 Content 里抽 tool_calls——那会把正文内联 JSON 误当信封。
	if len(msg.ToolCalls) > 0 {
		b, err := json.Marshal(msg.ToolCalls)
		if err != nil {
			logging.L().Error("[orch] marshal tool_calls", zap.Error(err))
		} else {
			s := string(b)
			modelMsg.ToolCallsJSON = &s
		}
	}
	if err := o.msgRepo.Create(ctx, modelMsg); err != nil {
		logging.L().Error("[orch] save assistant msg", zap.Error(err))
		return ""
	}
	// 消息落库成功后才异步刷 request_json（避免对不存在的行做无效 UPDATE）
	if o.debugPersistJSON && msg.RequestJSON != nil {
		o.debugJSONSink.Submit(mid, msg.RequestJSON)
	}
	return mid
}

// --- helpers for working with ctxflow types ---

func traceFromResult(r *ctxflow.RetrieveResult) *ctxflow.RetrieveTrace {
	if r == nil {
		return nil
	}
	return r.Trace
}

func idsByTypeFromResult(r *ctxflow.RetrieveResult) map[string][]string {
	if r == nil {
		return nil
	}
	ids := make(map[string][]string)
	for typ, packets := range r.Packets {
		for _, pkt := range packets {
			ids[typ] = append(ids[typ], pkt.ID)
		}
	}
	return ids
}

// artifactRefsFromResults — 从工具结果里挑出 HTML 产物引用（只认带 artifact_id 的）。
// 只留 id/type 落库：标题摘要读时由 attachArtifacts 一次 IN 展开，别冗余一份（docs/design/html-artifact §5）。
func artifactRefsFromResults(results []toolExecResult) []model.ArtifactRef {
	refs := make([]model.ArtifactRef, 0, len(results))
	for _, r := range results {
		if r.result == nil || !r.result.Success {
			continue
		}
		// task 的产物在子会话里完成：writes 是服务端从真实工具日志提炼的副作用清单，
		// 与主循环 html.create/patch 走同一套卡片与落库路径。
		if r.tc.Tool == "task" {
			for _, w := range r.result.Writes {
				if w.Kind != workerWriteKindHTML || w.ID == "" {
					continue
				}
				refs = append(refs, model.ArtifactRef{
					ID: w.ID, Type: model.ArtifactTypeHTML, Title: w.Title, Summary: w.Summary,
				})
			}
			continue
		}
		if len(r.result.Data) == 0 {
			continue
		}
		// 只认「出卡」：get 的 outline / block / full 也带 artifact_id，
		// 但只是读一下不该在聊天里多挂一张卡。
		if r.tc.Tool != "html" || (r.tc.Function != "create" && r.tc.Function != "patch" && r.tc.Function != "push_card") {
			continue
		}
		var d struct {
			ArtifactID string `json:"artifact_id"`
			Type       string `json:"type"`
			Title      string `json:"title"`
			Summary    string `json:"summary"`
		}
		if err := json.Unmarshal(r.result.Data, &d); err != nil {
			logging.L().Warn("[orch] parse artifact ref", zap.Error(err))
			continue
		}
		if d.ArtifactID == "" {
			continue
		}
		typ := d.Type
		if typ == "" {
			typ = model.ArtifactTypeHTML
		}
		refs = append(refs, model.ArtifactRef{ID: d.ArtifactID, Type: typ, Title: d.Title, Summary: d.Summary})
	}
	return refs
}

// mergeArtifactRefs — 按 id 合并（后到的覆盖），保持首次出现顺序。
// 一轮里对同一页 patch 多次只该留一张卡，标题以最后一次为准。
func mergeArtifactRefs(old, add []model.ArtifactRef) []model.ArtifactRef {
	if len(add) == 0 {
		return old
	}
	idx := make(map[string]int, len(old))
	for i, r := range old {
		idx[r.ID] = i
	}
	for _, r := range add {
		if i, ok := idx[r.ID]; ok {
			old[i] = r
			continue
		}
		idx[r.ID] = len(old)
		old = append(old, r)
	}
	return old
}

// compactArtifactRefs — 落库前的裁剪：消息表只存 {id,type}，
// 标题摘要读时由 attachArtifacts 一次 IN 展开（docs/design/html-artifact design §5）。
func compactArtifactRefs(refs []model.ArtifactRef) []model.ArtifactRef {
	out := make([]model.ArtifactRef, len(refs))
	for i, r := range refs {
		out[i] = model.ArtifactRef{ID: r.ID, Type: r.Type}
	}
	return out
}

// imageCardsFromResults — 从工具结果里挑出生图卡片（只认 image_gen 的 generate_image / edit_image 成功结果）。
func imageCardsFromResults(results []toolExecResult) []model.ImageCard {
	var cards []model.ImageCard
	for _, r := range results {
		if r.result == nil || !r.result.Success || len(r.result.Data) == 0 {
			continue
		}
		if r.tc.Tool != "image_gen" || (r.tc.Function != "generate_image" && r.tc.Function != "edit_image") {
			continue
		}
		var d struct {
			ImageCards []model.ImageCard `json:"image_cards"`
		}
		if err := json.Unmarshal(r.result.Data, &d); err != nil {
			logging.L().Warn("[orch] parse image cards", zap.Error(err))
			continue
		}
		for _, c := range d.ImageCards {
			if c.ID != "" {
				cards = append(cards, c)
			}
		}
	}
	return cards
}

// mergeImageCards — 按图片 id 合并（后到的覆盖），保持首次出现顺序。
func mergeImageCards(old, add []model.ImageCard) []model.ImageCard {
	if len(add) == 0 {
		return old
	}
	idx := make(map[string]int, len(old))
	for i, c := range old {
		idx[c.ID] = i
	}
	for _, c := range add {
		if i, ok := idx[c.ID]; ok {
			old[i] = c
			continue
		}
		idx[c.ID] = len(old)
		old = append(old, c)
	}
	return old
}

// compactImageCardRefs — 落库前裁剪：消息表只存 id/宽高/比例/分辨率，URL 读时展开。
func compactImageCardRefs(cards []model.ImageCard) []model.ImageCardRef {
	out := make([]model.ImageCardRef, len(cards))
	for i, c := range cards {
		out[i] = model.ImageCardRef{
			ID: c.ID, Width: c.Width, Height: c.Height,
			Ratio: c.Ratio, Resolution: c.Resolution,
		}
	}
	return out
}

func (o *Orchestrator) saveAssistantMsg(ctx context.Context, convID, userID string, msg llm.Message, trace *ctxflow.RetrieveTrace) string {
	return o.saveAssistantMsgWithFlags(ctx, convID, userID, msg, trace, false)
}

func (o *Orchestrator) saveToolMsg(ctx context.Context, convID, userID, toolCallID string, content string) {
	o.saveToolMsgWithInject(ctx, convID, userID, toolCallID, content, nil)
}

// saveToolMsgWithInject 落库 tool 消息；若工具返回了冻结资源快照（event.get/enable 等），同条消息 extra 记录 resource_inject。
func (o *Orchestrator) saveToolMsgWithInject(ctx context.Context, convID, userID, toolCallID string, content string, inject *ctxresource.Inject) {
	if o.msgRepo == nil || convID == "" {
		return
	}
	tcid := toolCallID
	msgID := idgen.NewMessageID()
	msg := &model.Message{
		UserID:         userID,
		ID:             msgID,
		ConversationID: convID,
		Role:           "tool",
		Content:        content,
		ToolCallID:     &tcid,
		IsInternal:     true,
		Status:         model.MsgStatusNormal,
	}
	if inject != nil {
		SetResourceInject(msg, inject)
	}
	if err := o.msgRepo.Create(ctx, msg); err != nil {
		logging.L().Error("[orch] save tool msg", zap.Error(err))
		return
	}
	logging.S().Infof("[orch] saved tool message: id=%s tool_call_id=%s", msgID, toolCallID)
}

func (o *Orchestrator) saveUserMsgEmbedding(userMsgID string, vec []float64, userID, convID string) {
	if len(vec) == 0 || o.vectorStore == nil || o.embeddingRepo == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	o.vectorStore.Upsert(model.VectorPrefixMessage+userMsgID, vec, map[string]string{
		"type":    model.VectorTypeMessage,
		"conv_id": convID,
		"user_id": userID,
	})
	embStr := llm.EmbeddingToString(vec)
	err := o.embeddingRepo.Upsert(ctx, &model.Embedding{
		ID:         userMsgID,
		EntityType: model.EntityTypeMessage,
		EntityID:   userMsgID,
		UserID:     userID,
		Model:      o.embedder.ModelName(),
		Embedding:  &embStr,
	})
	if err != nil {
		logging.L().Error("[orch] save message embedding", zap.Error(err))
	}
}

func (o *Orchestrator) emitDone(events chan<- *llm.StreamEvent, convID, assistantMsgID, userMsgID, errStr string, resourceIDs map[string][]string, artifacts []model.ArtifactRef, images []model.ImageCard, contextTokens, contextWindow int) {
	parts := make([]string, 0)
	if convID != "" {
		parts = append(parts, fmt.Sprintf(`"conversation_id":"%s"`, convID))
	}
	if assistantMsgID != "" {
		parts = append(parts, fmt.Sprintf(`"message_id":"%s"`, assistantMsgID))
	}
	if userMsgID != "" {
		parts = append(parts, fmt.Sprintf(`"user_message_id":"%s"`, userMsgID))
	}
	if contextTokens > 0 {
		parts = append(parts, fmt.Sprintf(`"context_tokens":%d`, contextTokens))
	}
	if contextWindow > 0 {
		parts = append(parts, fmt.Sprintf(`"context_window":%d`, contextWindow))
	}
	for _, typ := range []string{"memory", "note"} {
		if ids := resourceIDs[typ]; len(ids) > 0 {
			b, _ := json.Marshal(ids)
			parts = append(parts, fmt.Sprintf(`"%s_ids":%s`, typ, string(b)))
		}
	}
	// 本轮产出的 HTML 页面引用（含标题摘要）：流一结束就能渲染卡片，不用再拉一次消息列表。
	if len(artifacts) > 0 {
		if b, err := json.Marshal(artifacts); err == nil {
			parts = append(parts, `"artifacts":`+string(b))
		} else {
			logging.L().Warn("[orch] marshal done artifacts", zap.Error(err))
		}
	}
	// 本轮生成的图片卡（权威列表）：流一结束就能渲染，不用再拉一次消息列表。
	if len(images) > 0 {
		if b, err := json.Marshal(images); err == nil {
			parts = append(parts, `"image_cards":`+string(b))
		} else {
			logging.L().Warn("[orch] marshal done image_cards", zap.Error(err))
		}
	}
	if errStr != "" {
		// 错误文案可能带引号/换行，手拼 JSON 会产出非法载荷，前端 JSON.parse 失败就丢掉整个 done
		b, err := json.Marshal(errStr)
		if err != nil {
			logging.L().Error("[orch] marshal done", zap.Error(err))
		} else {
			parts = append(parts, `"error":`+string(b))
		}
	}
	o.sendEvent(events, &llm.StreamEvent{Type: "done", Content: "{" + strings.Join(parts, ",") + "}"})
}
