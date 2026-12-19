package agent

import (
	"context"
	"fmt"
	"log"
	"strings"
	"time"

	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/model"
)

// conversationPinnedEventIDs — 读取会话 EventFocus.Enabled（仅用于 retention 豁免/裁剪优先级；失败记日志降级）。
func (o *Orchestrator) conversationPinnedEventIDs(ctx context.Context, convID string) []string {
	if o.subConvRepo == nil || convID == "" {
		return nil
	}
	extra, err := o.subConvRepo.GetExtra(ctx, convID)
	if err != nil {
		log.Printf("[compaction] load conversation extra for pinned events failed (conv=%s): %v", convID, err)
		return nil
	}
	if extra == nil || extra.EventFocus == nil {
		return nil
	}
	return append([]string(nil), extra.EventFocus.Enabled...)
}

// isSubConversation 判断是否 worker 子会话（ParentID 非空）；查询失败记日志按主会话降级。
func (o *Orchestrator) isSubConversation(ctx context.Context, convID string) bool {
	if o.subConvRepo == nil || convID == "" {
		return false
	}
	conv, err := o.subConvRepo.FindByID(ctx, convID)
	if err != nil {
		log.Printf("[compaction] load conversation for resource baseline failed (conv=%s): %v", convID, err)
		return false
	}
	return conv != nil && conv.ParentID != nil
}

// buildCompactionResourceSnapshot — checkpoint.resource_extra 收集（纯扫描 message extra，不查 DB 补 pinned 正文）：
//   - 有 prev 且 prev.resource_extra 非空：继承快照，扫描 (prev.through, through] 的消息；
//   - 首次 / 旧行 resource_extra=NULL：默认基线（profile + 无条件 events），扫描 session 起点 → through；
//   - 单条消息 extra 损坏/未知版本：日志 warning 并跳过；prev snapshot 损坏：直接失败。
func (o *Orchestrator) buildCompactionResourceSnapshot(
	ctx context.Context,
	job compactionJob,
	prev *model.ConversationCompaction,
	prevThrough *model.Message,
	sessionStart *model.Message,
	snapMsgs []model.Message,
) (*ctxresource.Snapshot, string, error) {
	pinnedIDs := o.conversationPinnedEventIDs(ctx, job.conversationID)
	var base *ctxresource.Snapshot
	inherit := prev != nil && prev.ResourceExtra != nil && strings.TrimSpace(*prev.ResourceExtra) != ""
	if inherit {
		parsed, err := ctxresource.ParseSnapshot(*prev.ResourceExtra)
		if err != nil {
			return nil, "", fmt.Errorf("compaction: parse prev resource_extra: %w", err)
		}
		base = parsed
	} else if o.isSubConversation(ctx, job.conversationID) {
		// worker 子会话不注入主会话 profile/events 资源（默认基线为空快照）。
		base = &ctxresource.Snapshot{V: ctxresource.SchemaVersion}
	} else {
		fresh, err := o.DefaultResourceSnapshotForCompaction(ctx, job.userID, job.conversationID, pinnedIDs, time.Now())
		if err != nil {
			return nil, "", fmt.Errorf("compaction: build default resource snapshot: %w", err)
		}
		base = fresh
	}
	if base.V == 0 {
		base.V = ctxresource.SchemaVersion
	}
	extraMemories := make(map[string]bool)
	skippedCorrupt := 0
	for i := range snapMsgs {
		msg := &snapMsgs[i]
		if inherit {
			if prevThrough == nil || !msgCoordAfter(msg.CreatedAt, msg.ID, prevThrough.CreatedAt, prevThrough.ID) {
				continue
			}
		} else if sessionStart != nil {
			if msgCoordAfter(sessionStart.CreatedAt, sessionStart.ID, msg.CreatedAt, msg.ID) {
				continue
			}
		}
		inj, err := GetResourceInject(msg)
		if err != nil {
			skippedCorrupt++
			log.Printf("[compaction] resource_inject invalid msg=%s conv=%s (skip): %v", msgDebugID(msg), job.conversationID, err)
			continue
		}
		if inj == nil {
			continue
		}
		ctxresource.MergeInjectIntoSnapshot(base, inj, extraMemories)
	}
	maxRunes := o.compactionResourceMaxRunes
	if maxRunes == 0 {
		maxRunes = ctxresource.MaxResourceExtraRune
	}
	capped, rendered, stats := ctxresource.CapSnapshot(base, pinnedIDs, extraMemories, ctxresource.CapConfig{MaxRunes: maxRunes})
	if stats.Trimmed {
		log.Printf("[compaction] resource_extra trimmed conv=%s events_dropped=%d event_memories_dropped=%d free_memories_dropped=%d profile_dropped=%d runes_before=%d runes_after=%d",
			job.conversationID, stats.EventsDropped, stats.EventMemoriesDropped, stats.FreeMemoriesDropped, stats.ProfileDropped, stats.RunesBefore, stats.RunesAfter)
	} else {
		log.Printf("[compaction] resource_extra conv=%s runes=%d events=%d memories=%d skipped_corrupt=%d",
			job.conversationID, stats.RunesAfter, len(capped.Events), len(capped.Memories), skippedCorrupt)
	}
	return capped, rendered, nil
}
