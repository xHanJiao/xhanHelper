package agent

import (
	"context"
	"slices"
	"strings"

	"fmt"
	"go.uber.org/zap"
	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/agent/retrieval"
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

// buildResourceInject 汇总本轮当前 user 的小资源区：检索额外注入 + pinned 新增记忆 delta。
func (o *Orchestrator) buildResourceInject(ctx context.Context, req *RunRequest, rr *ctxflow.RetrieveResult) *ctxresource.Inject {
	var memories []retrieval.ContextPacket
	if rr != nil {
		memories = rr.Packets[ctxflow.TypeMemory]
	}
	events := o.eventPacketsForInject(ctx, req, rr)
	inj := resourceInjectFromPackets(events, memories)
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
	norm := ctxresource.NormalizeInject(inj)
	if len(norm.Entries) == 0 {
		return nil
	}
	return norm
}

// filterInjectAgainstSnapshot 去掉本轮 system 资源快照（含 checkpoint resource_extra 合并）已包含的
// 事件记忆，避免 hit 等条目重复注入当前 user 小资源区；过滤后既无 summary 也无 memories 的事件条目丢弃。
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
	if len(visible) == 0 {
		return inj
	}
	entries := make([]ctxresource.InjectEntry, 0, len(inj.Entries))
	for i := range inj.Entries {
		e := inj.Entries[i]
		if e.Kind == ctxresource.KindEvent {
			kept := make([]ctxresource.Memory, 0, len(e.Memories))
			for _, m := range e.Memories {
				if !visible[m.ID] {
					kept = append(kept, m)
				}
			}
			e.Memories = kept
			if strings.TrimSpace(e.Summary) == "" && len(e.Memories) == 0 {
				continue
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
