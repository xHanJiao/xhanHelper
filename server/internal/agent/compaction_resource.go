package agent

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"go.uber.org/zap"
	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
)

// conversationPinnedEventIDs — 读取会话 EventFocus.Enabled（用于 retention 豁免/裁剪优先级）。
// 读取失败必须让本次 compaction 失败：静默退化会失去 pinned 的保留期豁免与裁剪保护。
func (o *Orchestrator) conversationPinnedEventIDs(ctx context.Context, convID string) ([]string, error) {
	if o.subConvRepo == nil {
		return nil, errors.New("compaction: conversation repo not configured (wiring bug)")
	}
	if convID == "" {
		return nil, errors.New("compaction: conversation id is empty")
	}
	extra, err := o.subConvRepo.GetExtra(ctx, convID)
	if err != nil {
		return nil, fmt.Errorf("compaction: load conversation extra for pinned events: %w", err)
	}
	if extra == nil || extra.EventFocus == nil {
		return nil, nil
	}
	return append([]string(nil), extra.EventFocus.Enabled...), nil
}

// isSubConversation 判断是否 worker 子会话（ParentID 非空）；查询失败必须让 compaction 失败，
// 否则会把主用户 profile/events 混进 worker 快照。
func (o *Orchestrator) isSubConversation(ctx context.Context, convID string) (bool, error) {
	if o.subConvRepo == nil {
		return false, errors.New("compaction: conversation repo not configured (wiring bug)")
	}
	conv, err := o.subConvRepo.FindByID(ctx, convID)
	if err != nil {
		return false, fmt.Errorf("compaction: load conversation for resource baseline: %w", err)
	}
	if conv == nil {
		return false, fmt.Errorf("compaction: conversation %s not found", convID)
	}
	return conv.ParentID != nil, nil
}

// buildCompactionResourceSnapshot — checkpoint.resource_extra 收集（纯扫描 message extra，不查 DB 补 pinned 正文）：
//   - 有 prev 且 prev.resource_extra 非空：继承快照，扫描 (prev.through, through] 的消息；
//   - 首次 / 旧行 resource_extra=NULL：默认基线（profile + 无条件 events），扫描会话起点 → through；
//   - 单条消息 extra 损坏/未知版本：日志 warning 并跳过；prev snapshot 损坏：直接失败。
func (o *Orchestrator) buildCompactionResourceSnapshot(
	ctx context.Context,
	job compactionJob,
	prev *model.ConversationCompaction,
	prevThrough *model.Message,
	snapMsgs []model.Message,
) (*ctxresource.Snapshot, string, error) {
	pinnedIDs, err := o.conversationPinnedEventIDs(ctx, job.conversationID)
	if err != nil {
		return nil, "", err
	}
	var base *ctxresource.Snapshot
	inherit := prev != nil && prev.ResourceExtra != nil && strings.TrimSpace(*prev.ResourceExtra) != ""
	if inherit {
		parsed, perr := ctxresource.ParseSnapshot(*prev.ResourceExtra)
		if perr != nil {
			return nil, "", fmt.Errorf("compaction: parse prev resource_extra: %w", perr)
		}
		base = parsed
	} else {
		isSub, serr := o.isSubConversation(ctx, job.conversationID)
		if serr != nil {
			return nil, "", serr
		}
		if isSub {
			// worker 子会话不注入主会话 profile/events 资源（默认基线为空快照）。
			base = &ctxresource.Snapshot{V: ctxresource.SchemaVersion}
		} else {
			fresh, ferr := o.DefaultResourceSnapshotForCompaction(ctx, job.userID, job.conversationID, pinnedIDs, time.Now())
			if ferr != nil {
				return nil, "", fmt.Errorf("compaction: build default resource snapshot: %w", ferr)
			}
			base = fresh
		}
	}
	if base.V == 0 {
		base.V = ctxresource.SchemaVersion
	}
	// inherit=true 路径基线来自 ParseSnapshot(prev)（json:"-" 无 active 集合）：显式加载 active ids 过滤旧 People。
	if inherit {
		if o.personRepo != nil {
			activeIDs, aerr := o.personRepo.ListActivePersonIDs(ctx, job.userID)
			if aerr != nil {
				return nil, "", fmt.Errorf("compaction: list active person ids for inherit snapshot: %w", aerr)
			}
			base.ActivePersonIDs = activeIDs
			base.ActivePersonIDsLoaded = true
			filtered, dropped := ctxresource.FilterActivePeople(base.People, activeIDs, true)
			base.People = filtered
			if dropped > 0 {
				logging.L().Info("[compaction] people_hidden_dropped", zap.String("conv", job.conversationID), zap.Int("dropped", dropped))
			}
		} else {
			logging.L().Warn("[compaction] person repo not configured; inherit snapshot keeps checkpoint people unfiltered")
		}
	}
	// CoreRelations 只属 system 前缀实时渲染，绝不进 checkpoint。
	base.CoreRelations = nil
	extraMemories := make(map[string]bool)
	skippedCorrupt := 0
	for i := range snapMsgs {
		msg := &snapMsgs[i]
		if inherit {
			if prevThrough == nil || !msgCoordAfter(msg.CreatedAt, msg.ID, prevThrough.CreatedAt, prevThrough.ID) {
				continue
			}
		}
		inj, err := GetResourceInject(msg)
		if err != nil {
			skippedCorrupt++
			logging.L().Warn(fmt.Sprintf("[compaction] resource_inject invalid msg=%s conv=%s (skip)", msgDebugID(msg), job.conversationID), zap.Error(err))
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
	capped, rendered, stats := ctxresource.CapSnapshot(base, pinnedIDs, extraMemories, ctxresource.CapConfig{
		MaxRunes:          maxRunes,
		MaxSnapshotPeople: o.personCfg.MaxSnapshotPeople,
	})
	capped.CoreRelations = nil
	if stats.Trimmed {
		logging.S().Warnf("[compaction] resource_extra trimmed conv=%s events_dropped=%d event_memories_dropped=%d free_memories_dropped=%d summaries_cleared=%d profile_dropped=%d people_dropped=%d runes_before=%d runes_after=%d", job.conversationID, stats.EventsDropped, stats.EventMemoriesDropped, stats.FreeMemoriesDropped, stats.EventSummariesCleared, stats.ProfileDropped, stats.PeopleDropped, stats.RunesBefore, stats.RunesAfter)
	} else {
		logging.S().Infof("[compaction] resource_extra conv=%s runes=%d events=%d memories=%d people=%d skipped_corrupt=%d", job.conversationID, stats.RunesAfter, len(capped.Events), len(capped.Memories), len(capped.People), skippedCorrupt)
	}
	return capped, rendered, nil
}
