package agent

import (
	"context"
	"log"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"xhan-helper/internal/activity"
	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/retrieval"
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

// embedHistoryUserMessages 从 VectorStore 中按 ID 查最近 N 条用户消息的 embedding
func (o *Orchestrator) embedHistoryUserMessages(messages []llm.Message, n int) [][]float64 {
	if o.vectorStore == nil {
		return nil
	}
	var result [][]float64
	for i := len(messages) - 1; i >= 0 && len(result) < n; i-- {
		if messages[i].Role == "user" && messages[i].ID != "" {
			vec, ok := o.vectorStore.GetVector(model.VectorPrefixMessage + messages[i].ID)
			if ok && len(vec) > 0 {
				result = append(result, vec)
			}
		}
	}
	return result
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
// 确定性排序（profile 按层/字段、summary 按时间）；依赖仓库为 nil 时（replay/测试场景）跳过，返回空串。
func (o *Orchestrator) buildStickyResourceXML(ctx context.Context, req *RunRequest) string {
	var pkts []retrieval.ContextPacket
	if o.summaryRepo != nil {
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

// buildUserMessage 构建 user 消息的完整内容并写入 userMsg.XMLContext。
func (o *Orchestrator) buildUserMessage(
	ctx context.Context,
	req *RunRequest,
	retrieveResult *ctxflow.RetrieveResult,
) *model.Message {

	userMsg := o.prepareUserMsg(req)

	var extraPackets = []retrieval.ContextPacket{ctxflow.DateTimePacket(time.Now())}

	// 模式提示（计划模式约束 / 退出提示）：注入 notice 块，仅 LLM 可见
	if req.ModeNotice != "" {
		extraPackets = append(extraPackets, ctxflow.NoticePacket(req.ModeNotice))
	}

	// —— 资源区 sticky 块：profile + 会话摘要，每轮 fresh 重建，固定完整贴入（不参与裁剪） ——
	stickyXML := o.buildStickyResourceXML(ctx, req)

	// —— 公共资源区可裁剪部分：memory/note/event/recent 走 merge → quota → 预算 ——
	// 增量式：只解析上一条消息的 XMLContext + 本轮检索 merge（去重 → quota → 预算帽），
	// 历史消息重放不再携带注入资源（BuildMessagesForFlash 已简化）。
	// 总预算先扣 sticky 字符数，剩余给可裁剪部分；sticky 自身超预算仍完整注入，可裁剪部分清空。
	var zoneXML string
	var zonePkts []retrieval.ContextPacket
	if o.resourceZoneEnabled {
		var zoneFresh []retrieval.ContextPacket
		if retrieveResult != nil {
			for typ, pkts := range retrieveResult.Packets {
				switch typ {
				case ctxflow.TypeMemory, ctxflow.TypeNote:
					zoneFresh = append(zoneFresh, pkts...)
				}
			}
		}
		// 事件：全量列表（检索正常用本轮结果；跳过检索/事件源失败时回退 EventLister）。
		zoneFresh = append(zoneFresh, o.eventZonePackets(ctx, req, retrieveResult)...)
		// 新窗口首条注入最近对话（用户 + AI 最终回复）到资源区，随后随增量携带、新窗口重置
		if req.Window.IsNewSession {
			zoneFresh = append(zoneFresh, buildRecentUserPackets(req.RecentUserMessages)...)
		}
		// 上一条 XML 已在本轮 Run 里解析过（PrevZonePackets），字符串相同时直接复用。
		prevZone := req.PrevZonePackets
		if req.PreviousUserXMLContext != req.Window.PrevEventXML {
			prevZone = ctxflow.ParseResourceZone(req.PreviousUserXMLContext)
		}
		zonePkts = ctxflow.MergeResourceZone(
			prevZone,
			zoneFresh,
			o.resourceZoneQuotas,
		)
		if o.resourceZoneBudget > 0 {
			trimmableBudget := o.resourceZoneBudget - utf8.RuneCountInString(stickyXML)
			if trimmableBudget <= 0 {
				zonePkts = nil // sticky 超总预算：可裁剪部分清空
			} else {
				zonePkts = ctxflow.BudgetResourceZone(zonePkts, o.resourceZoneBudgets, trimmableBudget)
			}
		} else {
			zonePkts = ctxflow.BudgetResourceZone(zonePkts, o.resourceZoneBudgets, 0)
		}
		if len(zonePkts) > 0 {
			zoneXML = ctxflow.FormatResourceZone(zonePkts)
		}
	}

	// 非资源类 packets（history/datetime/notice）+ user_query 走常规格式化。
	// 资源区已覆盖的类型从常规注入中剔除（避免重复）；resource_zone 关闭时
	// memory/note/event 仍走旧的常规格式化（legacy），但 sticky 的 profile/summary 始终不进常规注入。
	packets := make(map[string][]retrieval.ContextPacket)
	for _, pkt := range extraPackets {
		switch pkt.Type {
		case ctxflow.TypeProfile, ctxflow.TypeSummary:
			continue
		case ctxflow.TypeMemory, ctxflow.TypeNote:
			if o.resourceZoneEnabled {
				continue
			}
		}
		packets[pkt.Type] = append(packets[pkt.Type], pkt)
	}
	if retrieveResult != nil {
		for typ, pkts := range retrieveResult.Packets {
			switch typ {
			case ctxflow.TypeProfile, ctxflow.TypeSummary:
				continue // sticky 已覆盖（避免 retrieval summary 与 attach summary 重复）
			case ctxflow.TypeMemory, ctxflow.TypeNote, ctxflow.TypeEvent:
				if o.resourceZoneEnabled {
					continue
				}
			}
			packets[typ] = append(packets[typ], pkts...)
		}
	}

	userContent := o.contextFormatter.FormatUserMessage(packets, req.UserMessageContent)
	// 拼接顺序：sticky（profile/summaries）→ 可裁剪资源区 → 常规块（history）→ datetime/notice/user_query
	parts := make([]string, 0, 3)
	if stickyXML != "" {
		parts = append(parts, stickyXML)
	}
	if zoneXML != "" {
		parts = append(parts, zoneXML)
	}
	parts = append(parts, userContent)
	userContent = strings.Join(parts, "\n")
	userMsg.XMLContext = &userContent

	// 记忆 confirm_count（口径 B）：本轮 fresh 命中且进入最终注入上下文的，各 +1
	o.recordInjectedMemories(zoneXML, zonePkts, retrieveResult, packets)
	return userMsg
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

// emitUserMessageEvent 落 chat.message.sent（点事件，根）；返回 event_id（供 turn 挂父）。
// 隐藏轮是控制轮、非用户发言，不落。
func (o *Orchestrator) emitUserMessageEvent(req *RunRequest, userMsg *model.Message) string {
	if o.activity == nil {
		return ""
	}
	content := req.RawUserMessage
	if content == "" {
		content = req.UserMessageContent
	}
	o.activity.Emit(activity.Event{
		Type:           activity.TypeChatMessageSent,
		EventID:        userMsg.ID,
		OccurredAt:     time.Now(),
		Actor:          activity.ActorUser,
		Trigger:        activity.TriggerManual,
		ConversationID: req.ConversationID,
		BizKey:         userMsg.ID,
		Attrs: map[string]any{
			"message_id":  userMsg.ID,
			"content_len": len([]rune(content)),
		},
	})
	return userMsg.ID
}

// buildProfilePackets 加载用户画像稳定层（facts 表 active 事实），按字段聚合后生成 ContextPacket。
// 画像为空时不注入任何块。只注入白名单字段（迁移残留的旧字段名不再进上下文），
// 并按 (层, 字段名) 排序：层号小的先注入，超预算时从尾部丢（保身份、丢偏好/骨架）。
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

// checkSummaryRelevance 用 embedding 窗口检查摘要与当前对话的相关性。
// 取当前消息 + 最近 N 条历史用户消息的 embedding，
// 分别与摘要 embedding 做余弦相似度，取最大值判断是否 >= 阈值。
func (o *Orchestrator) checkSummaryRelevance(
	ctx context.Context,
	summary *model.ConversationSummary,
	req *RunRequest,
	queryVec []float64,
) bool {
	summaryVec := o.getOrEmbedSummary(ctx, summary)
	if len(summaryVec) == 0 {
		// embed 失败，乐观附着
		return true
	}

	// 收集查询向量窗口：上游已嵌入的 queryVec + 最近 N 条历史
	var queryVecs [][]float64
	if len(queryVec) > 0 {
		queryVecs = append(queryVecs, queryVec)
	}
	if o.summaryRelevanceHistoryN > 0 {
		queryVecs = append(queryVecs, o.embedHistoryUserMessages(req.Messages, o.summaryRelevanceHistoryN)...)
	}

	if len(queryVecs) == 0 {
		// 无查询向量，乐观附着
		return true
	}

	// 计算 max 相似度
	maxSim := 0.0
	for _, v := range queryVecs {
		if sim := cosineSimilarity(v, summaryVec); sim > maxSim {
			maxSim = sim
		}
	}

	return maxSim >= o.summaryRelevanceThreshold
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

// buildRecentUserPackets 构建新窗口注入的 recent 资源区段 packets。
// 输入为 ReduceRecentRounds 产出的时间正序 user/assistant 序列，每条消息一个 packet，
// 按 role 分块渲染（不含工具调用过程）。单条截断 500 字防超长粘贴。
// ponytail: 单条 500 字硬编码，需要更细粒度时提配置。
func buildRecentUserPackets(msgs []model.Message) []retrieval.ContextPacket {
	if len(msgs) == 0 {
		return nil
	}
	pkts := make([]retrieval.ContextPacket, 0, len(msgs))
	for _, m := range msgs {
		role := m.Role
		if role == "" {
			role = "user"
		}
		pkts = append(pkts, ctxflow.RecentPacket(m.ID, m.CreatedAt, role, recentText(m)))
	}
	return pkts
}

// recentText 取消息原文（优先 OriginalContent），单条截断 500 字。
func recentText(m model.Message) string {
	text := m.Content
	if m.OriginalContent != nil && *m.OriginalContent != "" {
		text = *m.OriginalContent
	}
	if r := []rune(text); len(r) > 500 {
		text = string(r[:500]) + "…"
	}
	return text
}
