package agent

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
	"xhan-helper/internal/profilefield"
)

// EventResourceLoader — 默认事件资源与 pinned 最近记忆的读取能力（*retrieval.EventSource 满足）。
// 与 EventLister 拆开：只实现旧 ListForInjection 的测试 stub 无需跟着实现。
type EventResourceLoader interface {
	ListDefaultResources(ctx context.Context, userID string, pinnedIDs []string, now time.Time) ([]retrieval.ContextPacket, error)
	PinnedMemories(ctx context.Context, userID string, eventIDs []string, limit int) ([]retrieval.ContextPacket, error)
}

// CoreRelationLoader — 核心关系读取能力（*service.PersonRepo 满足）。
type CoreRelationLoader interface {
	ListCoreActive(ctx context.Context, userID string, limit int) ([]model.Person, error)
}

// PersonActiveLoader — active 人物 id 加载能力（*service.PersonRepo 满足）。
type PersonActiveLoader interface {
	ListActivePersonIDs(ctx context.Context, userID string) ([]string, error)
}

// PromptResourceProvider — system prompt 资源段（profile + core_relations + 无条件 events）与首次 compaction 默认基线。
type PromptResourceProvider struct {
	profileRepo  profileFactGetter
	events       EventResourceLoader
	coreLoader   CoreRelationLoader
	activeLoader PersonActiveLoader
	personCfg    config.PersonConfig
	now          func() time.Time
}

func NewPromptResourceProvider(profileRepo profileFactGetter, events EventResourceLoader, coreLoader CoreRelationLoader, activeLoader PersonActiveLoader, personCfg config.PersonConfig) *PromptResourceProvider {
	if coreLoader == nil || activeLoader == nil {
		panic("resource_provider: person loaders are required (wiring bug)")
	}
	return &PromptResourceProvider{
		profileRepo: profileRepo, events: events, coreLoader: coreLoader, activeLoader: activeLoader,
		personCfg: personCfg.Effective(), now: time.Now,
	}
}

func formatResourceTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func memorySnapshotFromModel(m model.UserMemory) ctxresource.Memory {
	return ctxresource.Memory{
		ID:        m.ID,
		Topic:     m.Topic,
		Text:      m.MemoryValue,
		CreatedAt: formatResourceTime(m.CreatedAt),
	}
}

// validResourceMemory — 冻结快照要求 id/text 非空；空正文记忆不得进入资源注入或快照。
func validResourceMemory(m ctxresource.Memory) bool {
	return strings.TrimSpace(m.ID) != "" && strings.TrimSpace(m.Text) != ""
}

func memorySnapshotsFromModels(ms []model.UserMemory) []ctxresource.Memory {
	if len(ms) == 0 {
		return nil
	}
	out := make([]ctxresource.Memory, 0, len(ms))
	for _, m := range ms {
		snap := memorySnapshotFromModel(m)
		if !validResourceMemory(snap) {
			continue
		}
		out = append(out, snap)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// BuildDefault 构建当前默认资源快照：profile（活跃白名单字段）+ 保留期内 events（recent-14 summary+最近3 / 老 index）。
func (p *PromptResourceProvider) BuildDefault(ctx context.Context, opts promptbuilder.ResourceBuildOptions) (*ctxresource.Snapshot, error) {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	snap := &ctxresource.Snapshot{V: ctxresource.SchemaVersion}
	if p.profileRepo != nil {
		facts, err := p.profileRepo.GetActiveByUser(ctx, opts.UserID)
		if err != nil {
			return nil, fmt.Errorf("resource provider: load profile facts: %w", err)
		}
		snap.Profile = buildProfileSnapshot(facts)
	}
	// 核心关系常驻（people.is_core=1 AND active），每轮 fresh 派生；不进 checkpoint。
	if p.coreLoader != nil {
		limit := p.personCfg.CoreRelationsMax
		if limit <= 0 {
			limit = config.PersonDefaultCoreRelationsMax
		}
		cores, err := p.coreLoader.ListCoreActive(ctx, opts.UserID, limit)
		if err != nil {
			return nil, fmt.Errorf("resource provider: load core relations: %w", err)
		}
		for i := range cores {
			c := cores[i]
			snap.CoreRelations = append(snap.CoreRelations, ctxresource.CoreRelation{
				ID: c.ID, Name: c.Name, Circle: c.Circle, Relation: c.Relation,
			})
		}
	}
	// 当前用户 active person id 集合（仅内存字段，公式过滤 checkpoint 旧 People 用）。
	if p.activeLoader != nil {
		ids, err := p.activeLoader.ListActivePersonIDs(ctx, opts.UserID)
		if err != nil {
			return nil, fmt.Errorf("resource provider: load active person ids: %w", err)
		}
		snap.ActivePersonIDs = ids
		snap.ActivePersonIDsLoaded = true
	}
	if p.events != nil {
		pkts, err := p.events.ListDefaultResources(ctx, opts.UserID, opts.PinnedEventIDs, now)
		if err != nil {
			return nil, fmt.Errorf("resource provider: list default events: %w", err)
		}
		for _, pkt := range pkts {
			meta, ok := pkt.Meta.(retrieval.EventMeta)
			if !ok {
				continue
			}
			snap.Events = append(snap.Events, ctxresource.Event{
				EventID:  meta.EventID,
				Title:    meta.Title,
				Summary:  meta.Summary,
				Memories: memorySnapshotsFromModels(meta.Memories),
				Mode:     meta.Mode,
			})
		}
	}
	ctxresource.SortSnapshot(snap)
	return snap, nil
}

func (p *PromptResourceProvider) Render(_ context.Context, snap *ctxresource.Snapshot) (string, error) {
	return ctxresource.RenderSystemResources(snap), nil
}

func buildProfileSnapshot(facts []model.UserProfileFact) []ctxresource.ProfileEntry {
	type agg struct {
		values    []string
		updatedAt time.Time
	}
	byField := make(map[string]*agg, 8)
	for _, f := range facts {
		if !profilefield.InProfileWhitelist(f.Field) {
			continue
		}
		a := byField[f.Field]
		if a == nil {
			a = &agg{}
			byField[f.Field] = a
		}
		a.values = append(a.values, f.Value)
		seen := f.CreatedAt
		if f.ObservedAt != nil {
			seen = *f.ObservedAt
		}
		if f.LastSeenAt != nil {
			seen = *f.LastSeenAt
		}
		if seen.After(a.updatedAt) {
			a.updatedAt = seen
		}
	}
	out := make([]ctxresource.ProfileEntry, 0, len(byField))
	for field, a := range byField {
		out = append(out, ctxresource.ProfileEntry{
			Key:       field,
			UpdatedAt: formatResourceDate(a.updatedAt),
			Text:      strings.Join(a.values, "\n"),
		})
	}
	sort.SliceStable(out, func(i, j int) bool {
		li, ni := profilefield.SortKey(out[i].Key)
		lj, nj := profilefield.SortKey(out[j].Key)
		if li != lj {
			return li < lj
		}
		return ni < nj
	})
	return out
}

func formatResourceDate(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.In(config.BJ).Format("2006-01-02")
}

// DefaultResourceSnapshotForCompaction — 首次 compaction 基线；provider 未配置时返回空 v1 快照。
func (o *Orchestrator) DefaultResourceSnapshotForCompaction(ctx context.Context, userID, convID string, pinnedIDs []string, now time.Time) (*ctxresource.Snapshot, error) {
	if o.resourceProvider == nil {
		// 兼容仅通过 PromptBuilder 注入 provider 的装配：回退到 builder 的 BuildDefaultResource。
		if pb, ok := o.systemPromptBuilder.(interface {
			BuildDefaultResource(context.Context, promptbuilder.BuildOptions) (*ctxresource.Snapshot, error)
		}); ok && pb != nil {
			return pb.BuildDefaultResource(ctx, promptbuilder.BuildOptions{
				UserID: userID, ConversationID: convID, PinnedEventIDs: pinnedIDs, ResourceNow: now,
			})
		}
		return &ctxresource.Snapshot{V: ctxresource.SchemaVersion}, nil
	}
	return o.resourceProvider.BuildDefault(ctx, promptbuilder.ResourceBuildOptions{
		UserID:         userID,
		ConversationID: convID,
		PinnedEventIDs: pinnedIDs,
		Now:            now,
	})
}
