package agent

import (
	"context"
	"log"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/monitor"
	"xhan-helper/internal/profilefield"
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
		log.Printf("[orch] event lister not configured, event zone skipped")
		return nil
	}
	pkts, err := o.eventLister.ListForInjection(ctx, req.UserID, req.RawUserMessage, req.PinnedEventIDs)
	if err != nil {
		log.Printf("[orch] event list fallback error: %v", err)
		return nil
	}
	return pkts
}

func (o *Orchestrator) tryEmbedContent(ctx context.Context, userMsgContent string) []float64 {
	embStart := time.Now()
	vec, err := o.embedder.Embed(ctx, userMsgContent)
	monitor.RecordEmbedding(time.Since(embStart).Milliseconds())
	if err != nil {
		log.Printf("[vector] embed user msg error: %v", err)
	} else {
		return vec
	}
	return nil
}

// prepareUserMsg 创建用户消息并设置 WindowSize/SessionStart Extra 字段。
func (o *Orchestrator) prepareUserMsg(req *RunRequest) *model.Message {
	userMsg := mkUserMsg(req)
	if req.Window.Size > 0 {
		SetWindowSize(userMsg, req.Window.Size)
	}
	if req.Window.IsNewSession {
		SetSessionStart(userMsg, userMsg.ID)
	} else if req.Window.SessionStartMsgID != "" {
		SetSessionStart(userMsg, req.Window.SessionStartMsgID)
	}
	return userMsg
}

// buildSummaryPackets 拉取当前会话最近的对话摘要，构建摘要 ContextPacket 列表。
// 口径：最多 summaryAttachCount 条，且都在最近 summaryAttachMaxDays 天内；返回按时间旧→新排列。
func (o *Orchestrator) buildSummaryPackets(ctx context.Context, req *RunRequest) []retrieval.ContextPacket {
	if o.summaryRepo == nil {
		log.Printf("[orch] WARNING: summaryRepo is nil, skip summary attachment (check wiring in appinit)")
		return nil
	}
	count := o.summaryAttachCount
	if count <= 0 {
		count = 1
	}
	days := o.summaryAttachMaxDays
	if days <= 0 {
		days = 3
	}

	now := time.Now()
	summaries, err := o.summaryRepo.ListByTimeRange(ctx, req.UserID, req.ConversationID, now.AddDate(0, 0, -days), now, count)
	if err != nil {
		log.Printf("[orch] ListByTimeRange for summary attach error: %v", err)
		return nil
	}
	if len(summaries) == 0 {
		return nil
	}

	// 相邻摘要按 embedding 余弦相似度判重：更相似则丢弃较旧者（增量合并生成的相邻摘要内容高度重叠）。
	// embedding 走 getOrEmbedSummary 缓存（VectorStore/DB），无额外 embed 调用。
	summaries = o.dedupSummaries(ctx, summaries)

	// repo 返回时间倒序，翻转为旧→新，便于 LLM 按时间线阅读
	pkts := make([]retrieval.ContextPacket, 0, len(summaries))
	for i := len(summaries) - 1; i >= 0; i-- {
		s := summaries[i]
		parent := ""
		if s.ParentSummaryID != nil {
			parent = *s.ParentSummaryID
		}
		pkts = append(pkts, retrieval.ContextPacket{
			ID:    s.ID,
			Type:  ctxflow.TypeSummary,
			Text:  s.SummaryText,
			Score: 1.0,
			Meta: retrieval.SummaryMeta{
				SummaryID:       s.ID,
				SummaryText:     s.SummaryText,
				ConversationID:  s.ConversationID,
				CoverFromMsgID:  s.CoverFromMsgID,
				CoverToMsgID:    s.CoverToMsgID,
				ParentSummaryID: parent,
				Topics:          s.Topics,
				CreatedAt:       s.CreatedAt,
			},
		})
	}
	log.Printf("[orch] buildSummaryPackets: attached %d summaries (window=%dd, limit=%d)", len(pkts), days, count)
	return pkts
}

// buildStickyResourceXML 构建资源区 sticky 块（profile + 会话摘要）：每轮 fresh 重建、
// 固定完整注入资源区最前，不参与任何预算/配额裁剪（也不随 resource_zone.enabled 关闭）。
// 已有 compaction checkpoint 时跳过摘要（同 session 内 checkpoint 更全更新鲜）；
// 确定性排序（profile 按层/字段、summary 按时间）；依赖仓库为 nil 时（replay/测试场景）跳过，返回空串。
func (o *Orchestrator) buildStickyResourceXML(ctx context.Context, req *RunRequest) string {
	var pkts []retrieval.ContextPacket
	if o.summaryRepo != nil && !req.CompactionCheckpoint {
		pkts = append(pkts, o.buildSummaryPackets(ctx, req)...)
	}
	if o.profileFactRepo != nil {
		pkts = append(pkts, o.buildProfilePackets(ctx, req.UserID)...)
	}
	if len(pkts) == 0 {
		return ""
	}
	return ctxflow.FormatResourceZone(pkts)
}

// buildUserMessage 构建当前 user 消息（缓存友好布局）：
//   - system prompt 已承载 profile + 无条件 events；
//   - 当前 user 只带自己的小资源区（hit/relevance/pin_delta，可能为空）+ datetime/notice/user_query；
//   - 无 compaction 断档首条额外注入 <summaries>（存量 active 摘要，若有）→ <recent>（最近轮）；
//   - XMLContext 发送时冻结，extra.resource_inject 为结构化事实源，extra.envelope_v=1 标记可原字节重放。
func (o *Orchestrator) buildUserMessage(
	ctx context.Context,
	req *RunRequest,
	retrieveResult *ctxflow.RetrieveResult,
) *model.Message {
	userMsg := o.prepareUserMsg(req)
	now := time.Now()
	if !req.ResourceNow.IsZero() {
		now = req.ResourceNow
	}
	packets := map[string][]retrieval.ContextPacket{}
	packets[ctxflow.TypeCurrentDatetime] = []retrieval.ContextPacket{ctxflow.DateTimePacket(now)}
	if req.ModeNotice != "" {
		packets[ctxflow.TypeNotice] = []retrieval.ContextPacket{ctxflow.NoticePacket(req.ModeNotice)}
	}
	// 无 compaction 的断档新窗口首条：注入最近几轮对话与（若有）存量旧摘要；有 checkpoint 时两者都不注入。
	if !req.CompactionCheckpoint && req.Window.IsNewSession && len(req.RecentUserMessages) > 0 {
		packets[ctxflow.TypeRecent] = buildRecentUserPackets(req.RecentUserMessages, o.recentMaxChars)
	}
	if !req.CompactionCheckpoint && req.Window.SkipHistory {
		if o.summaryRepo == nil {
			log.Printf("[orch] WARNING: summaryRepo is nil, skip fallback summary attachment (check wiring in appinit)")
		} else {
			s, serr := o.summaryRepo.GetLatest(ctx, req.ConversationID)
			if serr != nil {
				log.Printf("[orch] GetLatest for fallback summary error: %v", serr)
			} else if s != nil && strings.TrimSpace(s.SummaryText) != "" {
				parent := ""
				if s.ParentSummaryID != nil {
					parent = *s.ParentSummaryID
				}
				packets[ctxflow.TypeSummary] = []retrieval.ContextPacket{{
					ID:    s.ID,
					Type:  ctxflow.TypeSummary,
					Text:  s.SummaryText,
					Score: 1.0,
					Meta: retrieval.SummaryMeta{
						SummaryID:       s.ID,
						SummaryText:     s.SummaryText,
						ConversationID:  s.ConversationID,
						CoverFromMsgID:  s.CoverFromMsgID,
						CoverToMsgID:    s.CoverToMsgID,
						ParentSummaryID: parent,
						Topics:          s.Topics,
						CreatedAt:       s.CreatedAt,
						Description:     retrieval.DescFallbackSummary,
					},
				}}
			}
		}
	}
	formatter := o.contextFormatter
	if formatter == nil {
		formatter = ctxflow.NewXMLFormatter()
	}
	userContent := formatter.FormatUserMessage(packets, req.UserMessageContent)
	inj := o.buildResourceInject(ctx, req, retrieveResult)
	accepted, injXML := applyResourceInject(userMsg, inj, req.ConversationID)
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
	if inj == nil {
		return nil, ""
	}
	if err := ctxresource.ValidateInject(inj); err != nil {
		log.Printf("[orch] resource_inject invalid, skip conv=%s: %v", convID, err)
		return nil, ""
	}
	injXML := ctxresource.RenderInject(inj)
	if injXML == "" {
		return nil, ""
	}
	SetResourceInject(userMsg, inj)
	log.Printf("[orch] resource_inject: conv=%s entries=%d runes=%d bytes=%d", convID, len(inj.Entries), utf8.RuneCountInString(injXML), len(injXML))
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
			log.Printf("[orch] record injected memories error: %v", err)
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

// buildProfilePackets 加载用户画像稳定层（facts 表 active 事实），按字段聚合后生成 ContextPacket。
// 画像为空时不注入任何块。只注入白名单字段（迁移残留的旧字段名不再进上下文），
// 并按 (层, 字段名) 排序：层号小的先注入（确定性/缓存友好）；画像为 sticky 块，完整注入不参与预算裁剪。
func (o *Orchestrator) buildProfilePackets(ctx context.Context, userID string) []retrieval.ContextPacket {
	facts, err := o.profileFactRepo.GetActiveByUser(ctx, userID)
	if err != nil {
		log.Printf("[orch] profile GetActiveByUser error: %v", err)
		return nil
	}
	byField := make(map[string]struct {
		values    []string
		updatedAt time.Time
	}, 8)
	for _, f := range facts {
		if !profilefield.InProfileWhitelist(f.Field) {
			continue
		}
		agg := byField[f.Field]
		agg.values = append(agg.values, f.Value)
		// 注入的 updated_at = 最近一次被证实的时间（没有就退回观察时间/写入时间）
		seen := f.CreatedAt
		if f.ObservedAt != nil {
			seen = *f.ObservedAt
		}
		if f.LastSeenAt != nil {
			seen = *f.LastSeenAt
		}
		if seen.After(agg.updatedAt) {
			agg.updatedAt = seen
		}
		byField[f.Field] = agg
	}
	packets := make([]retrieval.ContextPacket, 0, len(byField))
	for field, agg := range byField {
		// 聚合用换行分隔每条 fact（行 = fact 边界，避免与 fact 内部的全角分号混淆）
		packets = append(packets, ctxflow.ProfilePacket(field, strings.Join(agg.values, "\n"), agg.updatedAt))
	}
	sort.SliceStable(packets, func(i, j int) bool {
		li, ni := profilefield.SortKey(packets[i].ID)
		lj, nj := profilefield.SortKey(packets[j].ID)
		if li != lj {
			return li < lj
		}
		return ni < nj
	})
	return packets
}

// dedupSummaries 相邻摘要按 embedding 余弦相似度判重：相似度 >= 阈值时丢弃较旧者，保留最新。
// summaries 需按时间旧→新排列（与 buildSummaryPackets 的阅读顺序一致）。
// embedding 缺失时乐观保留（不判重），避免误丢。
func (o *Orchestrator) dedupSummaries(ctx context.Context, summaries []model.ConversationSummary) []model.ConversationSummary {
	threshold := o.summaryDedupThreshold
	if threshold <= 0 {
		threshold = 0.85
	}
	result := make([]model.ConversationSummary, 0, len(summaries))
	for _, s := range summaries {
		if len(result) > 0 {
			last := &result[len(result)-1]
			cur := s
			lastVec := o.getOrEmbedSummary(ctx, last)
			vec := o.getOrEmbedSummary(ctx, &cur)
			if len(lastVec) > 0 && len(vec) > 0 && cosineSimilarity(lastVec, vec) >= threshold {
				// 相邻摘要内容重叠：丢弃较旧者（result 尾部即较旧者）
				result[len(result)-1] = s
				continue
			}
		}
		result = append(result, s)
	}
	return result
}

// getOrEmbedSummary 获取摘要的 embedding（惰性 embed → VectorStore + DB 双写）。
func (o *Orchestrator) getOrEmbedSummary(ctx context.Context, summary *model.ConversationSummary) []float64 {
	vsKey := model.VectorPrefixSummary + summary.ID
	if vec, ok := o.vectorStore.GetVector(vsKey); ok {
		return vec
	}

	vec, err := o.embedder.Embed(ctx, summary.SummaryText)
	if err != nil {
		log.Printf("[summary] embed summary %s error: %v", summary.ID[:8], err)
		return nil
	}

	// 写入内存 VectorStore
	o.vectorStore.Upsert(vsKey, vec, map[string]string{
		"type":       model.VectorTypeSummary,
		"summary_id": summary.ID,
		"user_id":    summary.UserID,
	})

	// 写入 DB embeddings 表，供 warmup 恢复
	embStr := llm.EmbeddingToString(vec)
	if err := o.embeddingRepo.Upsert(ctx, &model.Embedding{
		ID:         summary.ID,
		EntityType: model.EntityTypeSummary,
		EntityID:   summary.ID,
		UserID:     summary.UserID,
		Model:      o.embedder.ModelName(),
		Embedding:  &embStr,
	}); err != nil {
		log.Printf("[summary] save embedding to DB error: %v", err)
	}

	return vec
}

func mkUserMsg(req *RunRequest) *model.Message {
	m := &model.Message{
		ID:             uuid.New().String(),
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

// buildRecentUserPackets 构建新窗口 <recent> 块的 packets（注入当前 user XML 顶层）。
// 输入为 ReduceRecentRounds 产出的时间正序 user/assistant 序列，每条消息一个 packet，
// 按 role 分块渲染（不含工具调用过程）。单条截断 maxRunes 字防超长粘贴（0=默认 2000，<0 不裁剪）。
func buildRecentUserPackets(msgs []model.Message, maxRunes int) []retrieval.ContextPacket {
	if len(msgs) == 0 {
		return nil
	}
	pkts := make([]retrieval.ContextPacket, 0, len(msgs))
	for _, m := range msgs {
		role := m.Role
		if role == "" {
			role = "user"
		}
		pkts = append(pkts, ctxflow.RecentPacket(m.ID, m.CreatedAt, role, recentText(m, maxRunes)))
	}
	return pkts
}

// recentText 取消息原文（优先 OriginalContent），按 maxRunes 截断（0=默认 2000，<0 不裁剪）。
func recentText(m model.Message, maxRunes int) string {
	if maxRunes == 0 {
		maxRunes = config.ChatDefaultRecentMaxChars
	}
	text := m.Content
	if m.OriginalContent != nil && *m.OriginalContent != "" {
		text = *m.OriginalContent
	}
	if maxRunes > 0 {
		if r := []rune(text); len(r) > maxRunes {
			text = string(r[:maxRunes]) + "…"
		}
	}
	return text
}
