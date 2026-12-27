package agent

import (
	"context"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/config"
	"xhan-helper/internal/logging"
)

// resourceInjectFromPackets 把事件/自由记忆检索结果转成当前 user 小资源区条目：
// hit 事件只带 system 未包含的额外记忆（EventSource 已消重），自由记忆只收 relevance 命中。
func resourceInjectFromPackets(events, memories []retrieval.ContextPacket) *ctxresource.Inject {
	inj := &ctxresource.Inject{V: ctxresource.SchemaVersion}
	for _, pkt := range events {
		meta, ok := pkt.Meta.(retrieval.EventMeta)
		if !ok || meta.EventID == "" {
			continue
		}
		mems := memorySnapshotsFromModels(meta.Memories)
		// event entry 自身必须有 id；无 summary 且无有效记忆时不注入空壳。
		if meta.EventID == "" || (strings.TrimSpace(meta.Summary) == "" && len(mems) == 0) {
			continue
		}
		inj.Entries = append(inj.Entries, ctxresource.InjectEntry{
			Kind:     ctxresource.KindEvent,
			Reason:   ctxresource.ReasonHit,
			EventID:  meta.EventID,
			Title:    meta.Title,
			Summary:  meta.Summary,
			Memories: mems,
		})
	}
	for _, pkt := range memories {
		m := memorySnapshotFromPacket(pkt)
		if !validResourceMemory(m) {
			continue
		}
		inj.Entries = append(inj.Entries, ctxresource.InjectEntry{
			Kind:   ctxresource.KindMemory,
			Reason: ctxresource.ReasonRelevance,
			Memory: &m,
		})
	}
	if len(inj.Entries) == 0 {
		return nil
	}
	return ctxresource.NormalizeInject(inj)
}

// ctxflow.RetrieveResult alias avoids importing ctxflow in this file's signature; see resource_inject_alias.go.
func memorySnapshotFromPacket(pkt retrieval.ContextPacket) ctxresource.Memory {
	m := ctxresource.Memory{ID: pkt.ID, Text: pkt.Text}
	if meta, ok := pkt.Meta.(retrieval.EntityMeta); ok {
		if meta.Content != "" {
			m.Text = meta.Content
		}
		m.Topic = meta.Topic
		m.CreatedAt = formatResourceTime(meta.CreatedAt)
	}
	return m
}

const personFactDateFormat = "2006-01-02"

func formatPersonUpdatedAt(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// truncateRunesHard 多字节安全硬截断（不追加省略号，用于写路径 extra 截断）。
func truncateRunesHard(s string, max int) string {
	if max <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// personEntriesFromPackets 把 PersonSource packets 转成 KindPerson entries（写路径按配置截断）。
func (o *Orchestrator) personEntriesFromPackets(pkts []retrieval.ContextPacket) []ctxresource.InjectEntry {
	if len(pkts) == 0 {
		return nil
	}
	cfg := o.personCfg
	entries := make([]ctxresource.InjectEntry, 0, len(pkts))
	for _, pkt := range pkts {
		meta, ok := pkt.Meta.(retrieval.PersonMeta)
		if !ok || meta.PersonID == "" || strings.TrimSpace(meta.Name) == "" {
			continue
		}
		p := &ctxresource.Person{
			ID:           meta.PersonID,
			Name:         meta.Name,
			Circle:       meta.Circle,
			Relation:     meta.Relation,
			Summary:      truncateRunesHard(meta.Summary, cfg.SummaryMaxRunes),
			UpdatedAt:    formatPersonUpdatedAt(meta.UpdatedAt),
			AmbiguousVia: meta.AmbiguousVia,
		}
		var facts []ctxresource.PersonFactBrief
		if meta.AmbiguousVia == "" {
			for _, f := range meta.Facts {
				q := truncateRunesHard(f.Quote, cfg.FactQuoteMaxChars)
				if strings.TrimSpace(q) == "" {
					continue
				}
				facts = append(facts, ctxresource.PersonFactBrief{
					Date:  formatResourceDate(f.SaidAt),
					Topic: f.Topic,
					Quote: q,
				})
			}
		}
		entries = append(entries, ctxresource.InjectEntry{
			Kind:        ctxresource.KindPerson,
			Reason:      ctxresource.ReasonPersonMatch,
			Person:      p,
			PersonFacts: facts,
		})
	}
	return entries
}

type personBudgetStats struct {
	Cards             int
	Ambiguous         int
	Runes             int
	Budget            int
	FactsDropped      int
	SummariesTrimmed  int
	CardsDropped      int
	AmbiguousDropped  int
	DroppedTraceItems []ctxflow.TraceItem
}

const personRenderZoneWrapper = "<resource_zone>\n</resource_zone>"

// renderPersonEntriesRunes 计算 person 条目渲染后 rune 数（含行头/缩进行/换行，不含 resource_zone 包裹标签）。
func renderPersonEntriesRunes(entries []ctxresource.InjectEntry, limits ctxresource.RenderLimits) int {
	if len(entries) == 0 {
		return 0
	}
	s := ctxresource.RenderInject(&ctxresource.Inject{V: ctxresource.SchemaVersion, Entries: entries}, limits)
	if s == "" {
		return 0
	}
	return utf8.RuneCountInString(s) - utf8.RuneCountInString(personRenderZoneWrapper)
}

func personTraceDroppedItem(id, name string) ctxflow.TraceItem {
	text := id + "/" + name
	if r := []rune(text); len(r) > 120 {
		text = string(r[:120]) + "..."
	}
	return ctxflow.TraceItem{ID: id, Text: text, DiscardReason: "person_budget_dropped"}
}

// trimPersonEntriesBudget 按设计 §6.2 顺序裁剪超预算 person 条目：
// facts 最旧删起 → summary 尾部截断保 min 头 → 末尾整卡丢弃 resolved → 歧义紧凑行最后清。
func trimPersonEntriesBudget(entries []ctxresource.InjectEntry, cfg config.PersonConfig, limits ctxresource.RenderLimits) ([]ctxresource.InjectEntry, personBudgetStats) {
	stats := personBudgetStats{Cards: len(entries), Budget: cfg.InjectBudgetChars}
	for _, e := range entries {
		if e.Person != nil && e.Person.AmbiguousVia != "" {
			stats.Ambiguous++
		}
	}
	stats.Runes = renderPersonEntriesRunes(entries, limits)
	if len(entries) == 0 || stats.Runes <= cfg.InjectBudgetChars {
		return entries, stats
	}
	over := func() bool {
		stats.Runes = renderPersonEntriesRunes(entries, limits)
		return stats.Runes > cfg.InjectBudgetChars
	}
	// ① 每卡 facts 从最旧删起：先全部压到只留最新 1 条，再逐条删到 0。
	for idx := range entries {
		for len(entries[idx].PersonFacts) > 1 && over() {
			entries[idx].PersonFacts = entries[idx].PersonFacts[:len(entries[idx].PersonFacts)-1]
			stats.FactsDropped++
		}
	}
	for idx := range entries {
		for len(entries[idx].PersonFacts) > 0 && over() {
			entries[idx].PersonFacts = entries[idx].PersonFacts[:len(entries[idx].PersonFacts)-1]
			stats.FactsDropped++
		}
	}
	// ② summary 从尾部截断（保留至少 summary_min_chars 头部 + …）。
	if over() {
		minChars := cfg.SummaryMinChars
		for idx := range entries {
			p := entries[idx].Person
			if p == nil || p.Summary == "" || p.AmbiguousVia != "" {
				continue
			}
			r := []rune(p.Summary)
			if len(r) <= minChars {
				continue
			}
			p.Summary = string(r[:minChars]) + "…"
			stats.SummariesTrimmed++
			if !over() {
				break
			}
		}
	}
	// ③ 末尾整卡丢弃 resolved 卡（不改先出现的卡顺序）。
	if over() {
		for over() {
			dropIdx := -1
			for i := len(entries) - 1; i >= 0; i-- {
				if entries[i].Person != nil && entries[i].Person.AmbiguousVia == "" {
					dropIdx = i
					break
				}
			}
			if dropIdx < 0 {
				break
			}
			p := entries[dropIdx].Person
			stats.CardsDropped++
			stats.DroppedTraceItems = append(stats.DroppedTraceItems, personTraceDroppedItem(p.ID, p.Name))
			entries = append(entries[:dropIdx], entries[dropIdx+1:]...)
		}
	}
	// ④ 歧义紧凑行最后清（每清一条记 NearMiss person_budget_dropped）。
	if over() {
		for over() {
			dropIdx := -1
			for i := len(entries) - 1; i >= 0; i-- {
				if entries[i].Person != nil && entries[i].Person.AmbiguousVia != "" {
					dropIdx = i
					break
				}
			}
			if dropIdx < 0 {
				break
			}
			p := entries[dropIdx].Person
			stats.AmbiguousDropped++
			stats.DroppedTraceItems = append(stats.DroppedTraceItems, personTraceDroppedItem(p.ID, p.Name))
			entries = append(entries[:dropIdx], entries[dropIdx+1:]...)
		}
	}
	stats.Runes = renderPersonEntriesRunes(entries, limits)
	return entries, stats
}

// appendPersonBudgetTrace 把预算裁剪丢弃项写入 trace（person provider）并输出结构化日志计数。
func appendPersonBudgetTrace(rr *ctxflow.RetrieveResult, convID string, stats personBudgetStats) {
	if len(stats.DroppedTraceItems) > 0 && rr != nil && rr.Trace != nil {
		found := false
		for i := range rr.Trace.Providers {
			if rr.Trace.Providers[i].Name == retrieval.PersonSourceName {
				rr.Trace.Providers[i].Items = append(rr.Trace.Providers[i].Items, stats.DroppedTraceItems...)
				found = true
				break
			}
		}
		if !found {
			rr.Trace.Providers = append(rr.Trace.Providers, ctxflow.ProviderTrace{
				Name: retrieval.PersonSourceName, Type: "search", Items: stats.DroppedTraceItems,
			})
		}
	}
	if len(stats.DroppedTraceItems) > 0 || stats.FactsDropped > 0 || stats.SummariesTrimmed > 0 {
		logging.L().Info("[orch] person_budget_dropped",
			zap.String("conv", convID),
			zap.Int("cards", stats.Cards), zap.Int("ambiguous", stats.Ambiguous),
			zap.Int("runes", stats.Runes), zap.Int("budget", stats.Budget),
			zap.Int("facts_dropped", stats.FactsDropped),
			zap.Int("summaries_trimmed", stats.SummariesTrimmed),
			zap.Int("cards_dropped", stats.CardsDropped),
			zap.Int("ambiguous_dropped", stats.AmbiguousDropped))
	}
}

// eventPacketsForInject 决定本轮事件额外注入来源：检索正常用本轮 EventSource 结果；
// 跳过检索/事件源缺失/报错时回退 EventLister（字面命中仍生效；默认资源已在 system prompt）。
func (o *Orchestrator) eventPacketsForInject(ctx context.Context, req *RunRequest, rr *ctxflow.RetrieveResult) []retrieval.ContextPacket {
	useResult := false
	if rr != nil && rr.Trace != nil {
		for _, p := range rr.Trace.Providers {
			if p.Name != retrieval.EventSourceName {
				continue
			}
			useResult = p.Error == ""
			break
		}
	}
	if useResult {
		return rr.Packets[ctxflow.TypeEvent]
	}
	if o.eventLister == nil {
		return nil
	}
	pkts, err := o.eventLister.ListForInjection(ctx, req.UserID, req.RawUserMessage, req.PinnedEventIDs)
	if err != nil {
		logging.L().Warn("[orch] event list fallback", zap.Error(err))
		return nil
	}
	return pkts
}

// buildResourceInject 汇总本轮当前 user 的小资源区：检索额外注入 + pinned 新增记忆 delta + 人物卡。
func (o *Orchestrator) buildResourceInject(ctx context.Context, req *RunRequest, rr *ctxflow.RetrieveResult) *ctxresource.Inject {
	var memories []retrieval.ContextPacket
	var personPkts []retrieval.ContextPacket
	if rr != nil {
		memories = rr.Packets[ctxflow.TypeMemory]
		personPkts = rr.Packets[ctxflow.TypePerson]
	}
	events := o.eventPacketsForInject(ctx, req, rr)
	inj := resourceInjectFromPackets(events, memories)
	if personEntries := o.personEntriesFromPackets(personPkts); len(personEntries) > 0 {
		if inj == nil {
			inj = &ctxresource.Inject{V: ctxresource.SchemaVersion}
		}
		inj.Entries = append(inj.Entries, personEntries...)
	}
	if deltas := o.buildPinnedDeltaEntries(ctx, req); len(deltas) > 0 {
		if inj == nil {
			inj = &ctxresource.Inject{V: ctxresource.SchemaVersion}
		}
		inj.Entries = append(inj.Entries, deltas...)
	}
	inj = filterInjectAgainstSnapshot(inj, req.DefaultResourceSnapshot)
	if inj == nil || len(inj.Entries) == 0 {
		return nil
	}
	// person 小资源区预算裁剪：只约束 KindPerson 条目，不动 event/memory（裁完才写 extra，保证 extra==渲染）。
	personIdx := make([]int, 0)
	personEntries := make([]ctxresource.InjectEntry, 0)
	for i := range inj.Entries {
		if inj.Entries[i].Kind == ctxresource.KindPerson {
			personIdx = append(personIdx, i)
			personEntries = append(personEntries, inj.Entries[i])
		}
	}
	if len(personEntries) > 0 {
		limits := ctxresource.RenderLimits{
			SummaryMaxRunes:   o.personCfg.SummaryMaxRunes,
			FactQuoteMaxChars: o.personCfg.FactQuoteMaxChars,
		}
		trimmed, stats := trimPersonEntriesBudget(personEntries, o.personCfg, limits)
		appendPersonBudgetTrace(rr, req.ConversationID, stats)
		if len(trimmed) != len(personEntries) {
			kept := make([]ctxresource.InjectEntry, 0, len(inj.Entries)-len(personEntries)+len(trimmed))
			ti := 0
			for i := range inj.Entries {
				if inj.Entries[i].Kind != ctxresource.KindPerson {
					kept = append(kept, inj.Entries[i])
					continue
				}
				if ti < len(trimmed) {
					kept = append(kept, trimmed[ti])
					ti++
				}
			}
			inj = &ctxresource.Inject{V: inj.V, Entries: kept}
		} else {
			// 同长度但内部 facts/summary 可能被裁，按位置回填。
			entries := make([]ctxresource.InjectEntry, len(inj.Entries))
			copy(entries, inj.Entries)
			for j, idx := range personIdx {
				entries[idx] = trimmed[j]
			}
			inj = &ctxresource.Inject{V: inj.V, Entries: entries}
		}
	}
	norm := ctxresource.NormalizeInject(inj)
	if len(norm.Entries) == 0 {
		return nil
	}
	return norm
}

// filterInjectAgainstSnapshot 去掉本轮 system 资源快照（含 checkpoint resource_extra 合并）已包含的
// 事件记忆，避免 hit 等条目重复注入当前 user 小资源区；过滤后既无 summary 也无 memories 的事件条目丢弃。
// person 分支：快照 People 有同 person_id 且快照 UpdatedAt 不早于当前卡 → 过滤掉该条目；
// 空/坏 UpdatedAt 按「不旧」保留注入并 Warn（宁可重复展示不误删）。
func filterInjectAgainstSnapshot(inj *ctxresource.Inject, snap *ctxresource.Snapshot) *ctxresource.Inject {
	if inj == nil || snap == nil || len(inj.Entries) == 0 {
		return inj
	}
	visible := make(map[string]bool)
	for i := range snap.Events {
		for j := range snap.Events[i].Memories {
			if id := snap.Events[i].Memories[j].ID; id != "" {
				visible[id] = true
			}
		}
	}
	snapPeopleUpdated := make(map[string]string, len(snap.People))
	for i := range snap.People {
		if id := snap.People[i].ID; id != "" {
			snapPeopleUpdated[id] = snap.People[i].UpdatedAt
		}
	}
	if len(visible) == 0 && len(snapPeopleUpdated) == 0 {
		return inj
	}
	entries := make([]ctxresource.InjectEntry, 0, len(inj.Entries))
	badTimeWarned := false
	for i := range inj.Entries {
		e := inj.Entries[i]
		switch e.Kind {
		case ctxresource.KindEvent:
			if len(visible) > 0 {
				kept := make([]ctxresource.Memory, 0, len(e.Memories))
				for _, m := range e.Memories {
					if !visible[m.ID] {
						kept = append(kept, m)
					}
				}
				e.Memories = kept
			}
			if strings.TrimSpace(e.Summary) == "" && len(e.Memories) == 0 {
				continue
			}
		case ctxresource.KindPerson:
			if e.Person != nil {
				if snapUpd, ok := snapPeopleUpdated[e.Person.ID]; ok {
					curT, err1 := time.Parse(time.RFC3339Nano, e.Person.UpdatedAt)
					snapT, err2 := time.Parse(time.RFC3339Nano, snapUpd)
					if strings.TrimSpace(e.Person.UpdatedAt) == "" || strings.TrimSpace(snapUpd) == "" || err1 != nil || err2 != nil {
						if !badTimeWarned {
							logging.L().Warn("[orch] person snapshot dedupe skipped: invalid updated_at (keep inject)",
								zap.String("person_id", e.Person.ID),
								zap.String("cur_updated_at", e.Person.UpdatedAt),
								zap.String("snap_updated_at", snapUpd))
							badTimeWarned = true
						}
					} else if !snapT.Before(curT) {
						// 快照更新（不早于当前卡）→ 本轮不重复注入
						continue
					}
				}
			}
		}
		entries = append(entries, e)
	}
	if len(entries) == 0 {
		return nil
	}
	return &ctxresource.Inject{V: inj.V, Entries: entries}
}

// buildPinnedDeltaEntries 计算已关注事件尚未投递给本会话的新增记忆。
// 已投递来源：checkpoint.resource_extra 快照 + 历史消息 extra.resource_inject（含 tool 消息）+ 当前 system 默认可见记忆。
// 不查 DB 补齐 pinned 正文（只查事件当前记忆列表用于 delta 判定，不删改历史）。
func (o *Orchestrator) buildPinnedDeltaEntries(ctx context.Context, req *RunRequest) []ctxresource.InjectEntry {
	if req == nil || len(req.PinnedEventIDs) == 0 || o.eventResources == nil {
		return nil
	}
	delivered := o.deliveredMemoryIDs(ctx, req)
	// 当前 system 资源快照可见的 pinned 记忆无需 delta，也不算「新增未投递」。
	// 只使用本轮 PromptBuilder 渲染成功时返回的实际快照：provider/render 降级时为 nil，
	// 此时 system 没有资源前缀，绝不能回头查 provider 把未注入记忆误标为已投递。
	snap := req.DefaultResourceSnapshot
	if snap != nil {
		for _, ev := range snap.Events {
			if !slices.Contains(req.PinnedEventIDs, ev.EventID) {
				continue
			}
			for _, m := range ev.Memories {
				delivered[m.ID] = true
			}
		}
	}
	pkts, err := o.eventResources.PinnedMemories(ctx, req.UserID, req.PinnedEventIDs, 0)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[orch] pinned delta: list pinned memories error (conv=%s)", req.ConversationID), zap.Error(err))
		return nil
	}
	var out []ctxresource.InjectEntry
	for _, pkt := range pkts {
		meta, ok := pkt.Meta.(retrieval.EventMeta)
		if !ok || meta.EventID == "" {
			continue
		}
		var fresh []ctxresource.Memory
		for _, m := range meta.Memories {
			if delivered[m.ID] {
				continue
			}
			snap := memorySnapshotFromModel(m)
			if !validResourceMemory(snap) {
				continue
			}
			fresh = append(fresh, snap)
		}
		if len(fresh) == 0 {
			continue
		}
		out = append(out, ctxresource.InjectEntry{
			Kind:     ctxresource.KindEvent,
			Reason:   ctxresource.ReasonPinDelta,
			EventID:  meta.EventID,
			Title:    meta.Title,
			Memories: fresh,
		})
	}
	return out
}

// deliveredMemoryIDs 汇总 checkpoint 快照 + 历史消息 extra 中所有 event 记忆 id。
func (o *Orchestrator) deliveredMemoryIDs(ctx context.Context, req *RunRequest) map[string]bool {
	out := make(map[string]bool)
	if req.CompactionResourceExtra != "" {
		if snap, err := ctxresource.ParseSnapshot(req.CompactionResourceExtra); err == nil {
			for _, ev := range snap.Events {
				for _, m := range ev.Memories {
					out[m.ID] = true
				}
			}
		} else {
			logging.L().Error(fmt.Sprintf("[orch] pinned delta: parse checkpoint resource_extra error (conv=%s)", req.ConversationID), zap.Error(err))
		}
	}
	if o.subMsgRepo == nil {
		return out
	}
	msgs, err := o.subMsgRepo.ListRenderableExtras(ctx, req.ConversationID)
	if err != nil {
		logging.L().Error(fmt.Sprintf("[orch] pinned delta: list message extras error (conv=%s)", req.ConversationID), zap.Error(err))
		return out
	}
	for i := range msgs {
		inj, err := GetResourceInject(&msgs[i])
		if err != nil {
			logging.L().Warn(fmt.Sprintf("[orch] pinned delta: skip corrupt message extra msg=%s", msgDebugID(&msgs[i])), zap.Error(err))
			continue
		}
		if inj == nil {
			continue
		}
		for _, e := range inj.Entries {
			if e.Kind != ctxresource.KindEvent {
				continue
			}
			for _, m := range e.Memories {
				out[m.ID] = true
			}
		}
	}
	return out
}

// memoryIDsForConfirm 返回本轮 freshly 注入的小资源区自由记忆 id（用于 confirm_count +1）。
func memoryIDsForConfirm(inj *ctxresource.Inject) []string {
	if inj == nil {
		return nil
	}
	seen := make(map[string]bool)
	var ids []string
	for _, e := range inj.Entries {
		if e.Kind != ctxresource.KindMemory || e.Memory == nil || e.Memory.ID == "" || seen[e.Memory.ID] {
			continue
		}
		seen[e.Memory.ID] = true
		ids = append(ids, e.Memory.ID)
	}
	return ids
}

// recordResourceInjectMemories 对进入当前 user 小资源区的 relevance 记忆累加 confirm_count（异步，失败记录日志）。
func (o *Orchestrator) recordResourceInjectMemories(inj *ctxresource.Inject) {
	if o.memRepo == nil {
		return
	}
	ids := memoryIDsForConfirm(inj)
	if len(ids) == 0 {
		return
	}
	go func() {
		if err := o.memRepo.BatchUpdateConfirm(context.Background(), ids); err != nil {
			logging.L().Error("[orch] record injected memories", zap.Error(err))
		}
	}()
}
