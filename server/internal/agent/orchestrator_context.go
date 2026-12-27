package agent

import (
	"context"
	"time"
	"unicode/utf8"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/monitor"
)

func mkSearchOptions(req *RunRequest, queryVec []float64) retrieval.SearchOptions {
	// 从已有消息中采集 DB ID，供检索时去重
	excludeMsgIDs := make(map[string]bool)
	for _, m := range req.Messages {
		if m.ID != "" {
			excludeMsgIDs[m.ID] = true
		}
	}
	return retrieval.SearchOptions{
		Query:          req.UserMessageContent,
		UserID:         req.UserID,
		ConversationID: req.ConversationID,
		Embedding:      queryVec,
		Memory:         req.Memory,
		Note:           req.Note,
		History:        req.History,
		Summary:        req.Summary,
		Event:          req.Event,
		EventsAll:      true,
		PinnedEventIDs: req.PinnedEventIDs,
		ExcludeMsgIDs:  excludeMsgIDs,
	}
}

// EventLister 事件全量列表（短输入 / 检索失败时的兜底，不跑向量检索）。
type EventLister interface {
	ListForInjection(ctx context.Context, userID, query string, pinnedIDs []string) ([]retrieval.ContextPacket, error)
}

// eventZonePackets 决定本轮事件区来源：
//   - 检索正常跑过且 EventSource 没报错 → 用本轮结果（全量列表 + 命中附记忆）；
//   - 跳过检索（短输入）、embedding 失败、EventSource 报错、或检索器没注册 event 源
//     → 直接向 EventLister 要全量列表（不携带上一轮：事件每轮从 DB 重建）。
func (o *Orchestrator) eventZonePackets(
	ctx context.Context,
	req *RunRequest,
	retrieveResult *ctxflow.RetrieveResult,
) []retrieval.ContextPacket {
	if retrieveResult != nil && retrieveResult.Trace != nil {
		for _, p := range retrieveResult.Trace.Providers {
			if p.Name != retrieval.EventSourceName {
				continue
			}
			if p.Error == "" {
				return retrieveResult.Packets[ctxflow.TypeEvent]
			}
			break
		}
	}
	if o.eventLister == nil {
		logging.S().Warnf("[orch] event lister not configured, event zone skipped")
		return nil
	}
	pkts, err := o.eventLister.ListForInjection(ctx, req.UserID, req.RawUserMessage, req.PinnedEventIDs)
	if err != nil {
		logging.L().Warn("[orch] event list fallback", zap.Error(err))
		return nil
	}
	return pkts
}

func (o *Orchestrator) tryEmbedContent(ctx context.Context, userMsgContent string) []float64 {
	embStart := time.Now()
	vec, err := o.embedder.Embed(ctx, userMsgContent)
	monitor.RecordEmbedding(time.Since(embStart).Milliseconds())
	if err != nil {
		logging.L().Error("[vector] embed user msg", zap.Error(err))
	} else {
		return vec
	}
	return nil
}

// buildUserMessage 构建当前 user 消息（缓存友好布局）：
//   - system prompt 已承载 profile + 无条件 events；
//   - 当前 user 只带自己的小资源区（hit/relevance/pin_delta，可能为空）+ datetime/notice/user_query；
//   - 不再注入 <recent>/<summaries>（历史边界只认 compaction checkpoint）；
//   - XMLContext 发送时冻结，extra.resource_inject 为结构化事实源，extra.envelope_v=1 标记可原字节重放。
func (o *Orchestrator) buildUserMessage(
	ctx context.Context,
	req *RunRequest,
	retrieveResult *ctxflow.RetrieveResult,
) *model.Message {
	userMsg := mkUserMsg(req)
	now := time.Now()
	if !req.ResourceNow.IsZero() {
		now = req.ResourceNow
	}
	packets := map[string][]retrieval.ContextPacket{}
	packets[ctxflow.TypeCurrentDatetime] = []retrieval.ContextPacket{ctxflow.DateTimePacket(now)}
	if req.ModeNotice != "" {
		packets[ctxflow.TypeNotice] = []retrieval.ContextPacket{ctxflow.NoticePacket(req.ModeNotice)}
	}
	formatter := o.contextFormatter
	if formatter == nil {
		formatter = ctxflow.NewXMLFormatter()
	}
	userContent := formatter.FormatUserMessage(packets, req.UserMessageContent)
	inj := o.buildResourceInject(ctx, req, retrieveResult)
	limits := ctxresource.RenderLimits{
		SummaryMaxRunes:   o.personCfg.SummaryMaxRunes,
		FactQuoteMaxChars: o.personCfg.FactQuoteMaxChars,
	}
	accepted, injXML := applyResourceInjectWithLimits(userMsg, inj, req.ConversationID, limits)
	if injXML != "" {
		userContent = injXML + "\n" + userContent
	}
	SetEnvelopeV(userMsg, 1)
	userMsg.XMLContext = &userContent
	// 仅对校验通过且实际渲染的 inject 计 confirm_count（被拒整包不得产生副作用）。
	o.recordResourceInjectMemories(accepted)
	return userMsg
}

// applyResourceInject 校验 → 渲染 → 写入 message.extra（单事实源），返回（被接受的 inject, XML 资源区文本）。
// 非法 inject 整包拒绝：既不放 xml_context，也不写 extra，返回值 accepted=nil（调用方不得对其做 confirm/投递等副作用）。
func applyResourceInject(userMsg *model.Message, inj *ctxresource.Inject, convID string) (*ctxresource.Inject, string) {
	return applyResourceInjectWithLimits(userMsg, inj, convID, ctxresource.DefaultRenderLimits())
}

func applyResourceInjectWithLimits(userMsg *model.Message, inj *ctxresource.Inject, convID string, limits ctxresource.RenderLimits) (*ctxresource.Inject, string) {
	if inj == nil {
		return nil, ""
	}
	if err := ctxresource.ValidateInject(inj); err != nil {
		logging.L().Warn(fmt.Sprintf("[orch] resource_inject invalid, skip conv=%s", convID), zap.Error(err))
		return nil, ""
	}
	injXML := ctxresource.RenderInject(inj, limits)
	if injXML == "" {
		return nil, ""
	}
	SetResourceInject(userMsg, inj)
	logging.S().Infof("[orch] resource_inject: conv=%s entries=%d runes=%d bytes=%d", convID, len(inj.Entries), utf8.RuneCountInString(injXML), len(injXML))
	return inj, injXML
}

// recordInjectedMemories 统计「被当轮新召回且进入最终注入上下文」的记忆并异步 +1。
// 口径 B：只算本轮 fresh 检索命中、且确实出现在最终注入里的（资源区 budget 之后，或常规合并之后）；
// 跨轮携带、被 quota/budget 裁掉的一律不计。见 docs/design/memory-audit。
func (o *Orchestrator) recordInjectedMemories(
	zoneXML string,
	zonePkts []retrieval.ContextPacket,
	retrieveResult *ctxflow.RetrieveResult,
	packets map[string][]retrieval.ContextPacket,
) {
	if o.memRepo == nil {
		return
	}
	fresh := make(map[string]bool)
	if retrieveResult != nil {
		for _, p := range retrieveResult.Packets[ctxflow.TypeMemory] {
			fresh[p.ID] = true
		}
	}
	ids := selectInjectedMemoryIDs(zoneXML, zonePkts, fresh, packets)
	if len(ids) == 0 {
		return
	}
	go func() {
		if err := o.memRepo.BatchUpdateConfirm(context.Background(), ids); err != nil {
			logging.L().Error("[orch] record injected memories", zap.Error(err))
		}
	}()
}

// selectInjectedMemoryIDs 选出「本轮 fresh 命中且进入最终注入上下文」的记忆 id（口径 B）。
// zone 路径：最终资源区里的 memory ∩ fresh；非 zone 路径：常规合并后的 memory 全部（均来自本轮 fresh）。
func selectInjectedMemoryIDs(
	zoneXML string,
	zonePkts []retrieval.ContextPacket,
	fresh map[string]bool,
	packets map[string][]retrieval.ContextPacket,
) []string {
	var ids []string
	seen := make(map[string]bool)
	if zoneXML != "" {
		for _, p := range zonePkts {
			if p.Type == ctxflow.TypeMemory && fresh[p.ID] && !seen[p.ID] {
				seen[p.ID] = true
				ids = append(ids, p.ID)
			}
		}
		return ids
	}
	// 未启用资源区 / 资源区为空：记忆经常规格式化注入，全部为本轮 fresh
	for _, p := range packets[ctxflow.TypeMemory] {
		if !seen[p.ID] {
			seen[p.ID] = true
			ids = append(ids, p.ID)
		}
	}
	return ids
}

func mkUserMsg(req *RunRequest) *model.Message {
	m := &model.Message{
		ID:             idgen.NewMessageID(),
		ConversationID: req.ConversationID,
		UserID:         req.UserID,
		Role:           "user",
		Content:        req.UserMessageContent,
		Status:         model.MsgStatusNormal,
	}
	if req.RawUserMessage != "" && req.RawUserMessage != req.UserMessageContent {
		raw := req.RawUserMessage
		m.OriginalContent = &raw
	}
	SetImageIDs(m, req.UserImageIDs)
	return m
}
