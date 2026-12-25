package retrieval

import (
	"context"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// 事件注入形态（缓存友好布局）：
//   - summary：最近窗口内有活动 → system 资源前缀里 summary + 最近 3 条记忆
//   - index：保留期内但超过窗口 → system 资源前缀里只有 id + 标题
//   - hit：本轮命中 → 只输出「system 未包含的额外记忆」（recent-14 剔除已有 3 条；index 带 summary）
//   - full：仅事件工具/兼容保留，主循环不再每轮 full 注入 pinned
const (
	EventModeFull    = "full"
	EventModeHit     = "hit"
	EventModeSummary = "summary"
	EventModeIndex   = "index"
)

// EventSourceName — EventSource 的名字，同时用作检索 trace 的 provider 名。
// 必须与 ctxflow.TypeEvent（资源区块类型）保持一致，否则 orchestrator 匹配不到
// trace、会误走「携带上一轮」路径。
const EventSourceName = "event"

// EventSourceConfig — 事件注入的静态配额（来自配置）。
type EventSourceConfig struct {
	PinnedMax        int // pinned 上限（event.enable 工具用）
	HitMax           int // 命中事件上限
	HitMemories      int // 命中事件附带记忆条数
	RecentMemories   int // 最近窗口事件附带记忆条数
	RecentWindowDays int // 摘要窗口天数
	MemoriesPerEvent int // pinned 附带记忆条数
	// RetentionDays — 事件保留期（天）；0=默认 365，<0 关闭过滤（调用方把配置 <=0 映射为 -1）。
	RetentionDays int
}

// EventSource — 事件上下文源。
//
// 系统提示默认资源（ListDefaultResources）给全量保留期事件；主对话 Fetch（EventsAll=true）
// 只返回命中事件的「额外」资源（写入当前 user 小资源区）。
type EventSource struct {
	vs        VectorStore
	memRepo   *service.UserMemoryRepo
	eventRepo *service.EventRepo
	decayer   *TimeDecay
	cfg       EventSourceConfig
}

func NewEventSource(
	vs VectorStore,
	memRepo *service.UserMemoryRepo,
	eventRepo *service.EventRepo,
	cfg EventSourceConfig,
	decayer *TimeDecay,
) *EventSource {
	if decayer == nil {
		decayer = NewTimeDecay(0)
	}
	if cfg.PinnedMax <= 0 {
		cfg.PinnedMax = 3
	}
	if cfg.HitMax <= 0 {
		cfg.HitMax = 3
	}
	if cfg.HitMemories <= 0 {
		cfg.HitMemories = 10
	}
	if cfg.RecentMemories <= 0 {
		cfg.RecentMemories = 3
	}
	if cfg.RecentWindowDays <= 0 {
		cfg.RecentWindowDays = 14
	}
	if cfg.MemoriesPerEvent <= 0 {
		cfg.MemoriesPerEvent = 20
	}
	if cfg.RetentionDays == 0 {
		cfg.RetentionDays = 365
	}
	return &EventSource{vs: vs, memRepo: memRepo, eventRepo: eventRepo, decayer: decayer, cfg: cfg}
}

func (s *EventSource) Name() string { return EventSourceName }

// Fetch 主对话注入路径（EventsAll=true）返回本轮命中的「额外」事件资源；
// 工具语义检索路径（EventsAll=false）返回命中事件（summary + 命中记忆）。
func (s *EventSource) Fetch(ctx context.Context, opts SearchOptions) ([]ContextPacket, []NearMissItem, error) {
	threshold := opts.Event.Threshold
	if threshold <= 0 {
		threshold = 0.5
	}
	limit := opts.Event.Limit
	if limit <= 0 {
		limit = 20
	}
	return s.build(ctx, opts.UserID, opts.Query, opts.Embedding, threshold, limit, opts.PinnedEventIDs, opts.EventsAll, time.Now())
}

// ListForInjection 不跑向量检索（短输入 / embedding 失败 / 事件源报错兜底）。
// 默认资源已在 system prompt，这里只返回字面命中事件的额外资源。
func (s *EventSource) ListForInjection(ctx context.Context, userID, query string, pinnedIDs []string) ([]ContextPacket, error) {
	pkts, _, err := s.build(ctx, userID, query, nil, 0.5, 20, pinnedIDs, true, time.Now())
	return pkts, err
}

// ListDefaultResources 生成 system prompt 的默认事件资源：
// 保留期内（pinned 豁免）最近窗口 summary + 最近 N 条记忆，其余 index（仅 id+title）。
func (s *EventSource) ListDefaultResources(ctx context.Context, userID string, pinnedIDs []string, now time.Time) ([]ContextPacket, error) {
	active, err := s.loadActiveEvents(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	if len(active) == 0 {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	pinned := make(map[string]bool, len(pinnedIDs))
	for _, id := range pinnedIDs {
		pinned[id] = true
	}
	recentCutoff := now.AddDate(0, 0, -s.cfg.RecentWindowDays)
	modes := make(map[string]string, len(active))
	var summaryIDs []string
	for id, e := range active {
		if !pinned[id] && s.expired(e, now) {
			continue
		}
		if !eventTime(e).Before(recentCutoff) {
			modes[id] = EventModeSummary
			summaryIDs = append(summaryIDs, id)
		} else {
			modes[id] = EventModeIndex
		}
	}
	if len(modes) == 0 {
		return nil, nil
	}
	memsByEvent := make(map[string][]model.UserMemory)
	if len(summaryIDs) > 0 {
		allMems, err := s.memRepo.ListByEventIDs(ctx, userID, summaryIDs)
		if err != nil {
			return nil, fmt.Errorf("list event memories: %w", err)
		}
		for _, m := range allMems {
			if m.EventID == nil {
				continue
			}
			memsByEvent[*m.EventID] = append(memsByEvent[*m.EventID], m)
		}
		for id := range memsByEvent {
			sortMemsDesc(memsByEvent[id])
		}
	}
	ids := make([]string, 0, len(modes))
	for id := range modes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	packets := make([]ContextPacket, 0, len(ids))
	for _, id := range ids {
		e := active[id]
		if e == nil {
			continue
		}
		mode := modes[id]
		var mems []model.UserMemory
		total := 0
		if mode == EventModeSummary {
			total = len(memsByEvent[id])
			mems = firstN(memsByEvent[id], s.cfg.RecentMemories)
		}
		packets = append(packets, ContextPacket{
			ID:   e.ID,
			Type: EventSourceName,
			Text: e.Summary,
			Meta: EventMeta{
				EventID:     e.ID,
				Title:       e.Name,
				Summary:     e.Summary,
				Mode:        mode,
				UpdatedAt:   eventTime(e),
				Pinned:      pinned[id],
				Memories:    mems,
				MemoryCount: total,
			},
		})
	}
	return packets, nil
}

// PinnedMemories 返回 pinned 事件当前最近 N 条记忆（供 pin_delta 计算未投递增量）。
func (s *EventSource) PinnedMemories(ctx context.Context, userID string, eventIDs []string, limit int) ([]ContextPacket, error) {
	if len(eventIDs) == 0 {
		return nil, nil
	}
	active, err := s.loadActiveEvents(ctx, userID)
	if err != nil {
		return nil, fmt.Errorf("list events: %w", err)
	}
	if limit <= 0 {
		limit = s.cfg.MemoriesPerEvent
	}
	var ids []string
	for _, id := range eventIDs {
		if active[id] != nil {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, nil
	}
	allMems, err := s.memRepo.ListByEventIDs(ctx, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("list event memories: %w", err)
	}
	memsByEvent := make(map[string][]model.UserMemory, len(ids))
	for _, m := range allMems {
		if m.EventID == nil {
			continue
		}
		memsByEvent[*m.EventID] = append(memsByEvent[*m.EventID], m)
	}
	for id := range memsByEvent {
		sortMemsDesc(memsByEvent[id])
	}
	out := make([]ContextPacket, 0, len(ids))
	for _, id := range ids {
		e := active[id]
		total := len(memsByEvent[id])
		out = append(out, ContextPacket{
			ID:   e.ID,
			Type: EventSourceName,
			Text: e.Summary,
			Meta: EventMeta{
				EventID:     e.ID,
				Title:       e.Name,
				Summary:     e.Summary,
				Mode:        EventModeSummary,
				UpdatedAt:   eventTime(e),
				Pinned:      true,
				Memories:    firstN(memsByEvent[id], limit),
				MemoryCount: total,
			},
		})
	}
	return out, nil
}

func (s *EventSource) build(
	ctx context.Context,
	userID, query string,
	embedding []float64,
	threshold float64,
	limit int,
	pinnedIDs []string,
	all bool,
	now time.Time,
) ([]ContextPacket, []NearMissItem, error) {
	active, err := s.loadActiveEvents(ctx, userID)
	if err != nil {
		return nil, nil, fmt.Errorf("list events: %w", err)
	}
	if len(active) == 0 {
		return nil, nil, nil
	}
	pinned := make(map[string]bool, len(pinnedIDs))
	for _, id := range pinnedIDs {
		pinned[id] = true
	}
	// 注入路径（all=true）只对保留期内事件做 hit；过期事件不再注入（pinned 豁免）。
	eligible := active
	if all {
		eligible = make(map[string]*model.Event, len(active))
		for id, e := range active {
			if pinned[id] || !s.expired(e, now) {
				eligible[id] = e
			}
		}
		if len(eligible) == 0 {
			return nil, nil, nil
		}
	}

	hitScore := make(map[string]float64)
	hitMemScore := make(map[string]map[string]float64)
	if len(embedding) > 0 {
		scores := s.searchMemoryScores(embedding, userID, limit)
		memories, err := s.loadHitMemories(ctx, userID, scores)
		if err != nil {
			return nil, nil, err
		}
		for _, m := range memories {
			if m.EventID == nil {
				continue
			}
			eid := *m.EventID
			if eligible[eid] == nil {
				continue
			}
			sc := scores[m.ID] * s.decayer.Freshness(m.UpdatedAt)
			if sc > hitScore[eid] {
				hitScore[eid] = sc
			}
			if hitMemScore[eid] == nil {
				hitMemScore[eid] = make(map[string]float64)
			}
			hitMemScore[eid][m.ID] = sc
		}
	}
	if q := strings.TrimSpace(query); q != "" {
		for id, e := range eligible {
			name := strings.TrimSpace(e.Name)
			if len([]rune(name)) >= 2 && strings.Contains(q, name) {
				if sc := threshold + 0.1; sc > hitScore[id] {
					hitScore[id] = sc
				}
			}
		}
	}

	var nearMiss []NearMissItem
	for id, sc := range hitScore {
		if sc < threshold {
			if e := eligible[id]; e != nil {
				nearMiss = append(nearMiss, NearMissItem{
					ID: id, Text: e.Name, VectorScore: sc, Reason: "below_threshold",
				})
			}
			delete(hitScore, id)
		}
	}

	hitCap := s.cfg.HitMax
	if !all {
		hitCap = limit
	}
	hitIDs := make([]string, 0, len(hitScore))
	for id := range hitScore {
		hitIDs = append(hitIDs, id)
	}
	sort.Slice(hitIDs, func(i, j int) bool {
		a, b := hitIDs[i], hitIDs[j]
		if hitScore[a] != hitScore[b] {
			return hitScore[a] > hitScore[b]
		}
		return eventNewer(eligible[a], eligible[b])
	})
	if len(hitIDs) > hitCap {
		hitIDs = hitIDs[:hitCap]
	}
	if len(hitIDs) == 0 {
		return nil, nearMiss, nil
	}

	allMems, err := s.memRepo.ListByEventIDs(ctx, userID, hitIDs)
	if err != nil {
		return nil, nil, fmt.Errorf("list event memories: %w", err)
	}
	memoriesByEvent := make(map[string][]model.UserMemory, len(hitIDs))
	for _, m := range allMems {
		if m.EventID == nil {
			continue
		}
		if eligible[*m.EventID] == nil {
			continue
		}
		memoriesByEvent[*m.EventID] = append(memoriesByEvent[*m.EventID], m)
	}
	for id := range memoriesByEvent {
		sortMemsDesc(memoriesByEvent[id])
	}

	recentCutoff := now.AddDate(0, 0, -s.cfg.RecentWindowDays)
	packets := make([]ContextPacket, 0, len(hitIDs))
	for _, id := range hitIDs {
		e := eligible[id]
		if e == nil {
			continue
		}
		mems := memoriesByEvent[id]
		hitMems := topByScore(mems, hitMemScore[id], s.cfg.HitMemories)
		recent := !eventTime(e).Before(recentCutoff)
		summary := e.Summary
		if all {
			// 缓存友好布局：system 已有 recent-14 summary+最近 3 条；小资源区只补额外命中记忆。
			if recent {
				summary = ""
				hitMems = excludeMemories(hitMems, firstN(mems, s.cfg.RecentMemories))
				if len(hitMems) == 0 {
					continue
				}
			}
		}
		score := hitScore[id]
		packets = append(packets, ContextPacket{
			ID:    e.ID,
			Type:  EventSourceName,
			Text:  summary,
			Score: math.Round(score*10000) / 10000,
			Meta: EventMeta{
				EventID:     e.ID,
				Title:       e.Name,
				Summary:     summary,
				Mode:        EventModeHit,
				Score:       score,
				UpdatedAt:   eventTime(e),
				Pinned:      false,
				Memories:    hitMems,
				MemoryCount: len(mems),
			},
		})
	}

	logging.S().Infof("[event] inject: user=%s active=%d eligible=%d hit=%d selected=%d", userID, len(active), len(eligible), len(hitIDs), len(packets))
	return packets, nearMiss, nil
}

func excludeMemories(mems, exclude []model.UserMemory) []model.UserMemory {
	if len(mems) == 0 || len(exclude) == 0 {
		return mems
	}
	ex := make(map[string]bool, len(exclude))
	for _, m := range exclude {
		ex[m.ID] = true
	}
	out := make([]model.UserMemory, 0, len(mems))
	for _, m := range mems {
		if !ex[m.ID] {
			out = append(out, m)
		}
	}
	return out
}

func sortMemsDesc(mems []model.UserMemory) {
	sort.Slice(mems, func(i, j int) bool {
		a, b := mems[i], mems[j]
		if !a.UpdatedAt.Equal(b.UpdatedAt) {
			return a.UpdatedAt.After(b.UpdatedAt)
		}
		return a.ID < b.ID
	})
}

// expired 判断事件是否超过保留期（pinned 豁免在调用方过滤）。last_memory_at 为 NULL 回退 created_at。
func (s *EventSource) expired(e *model.Event, now time.Time) bool {
	if s.cfg.RetentionDays < 0 || e == nil {
		return false
	}
	ref := e.CreatedAt
	if e.LastMemoryAt != nil {
		ref = *e.LastMemoryAt
	}
	cutoff := now.AddDate(0, 0, -s.cfg.RetentionDays)
	return ref.Before(cutoff)
}

// LoadActiveEvents 分页加载用户全部未删除事件（不静默截断）。
func LoadActiveEvents(ctx context.Context, repo *service.EventRepo, userID string) (map[string]*model.Event, error) {
	const pageSize = 200
	out := make(map[string]*model.Event)
	for offset := 0; ; offset += pageSize {
		page, err := repo.List(ctx, userID, false, pageSize, offset)
		if err != nil {
			return nil, fmt.Errorf("list events (offset %d): %w", offset, err)
		}
		for i := range page {
			out[page[i].ID] = &page[i]
		}
		if len(page) < pageSize {
			break
		}
	}
	return out, nil
}

func (s *EventSource) loadActiveEvents(ctx context.Context, userID string) (map[string]*model.Event, error) {
	return LoadActiveEvents(ctx, s.eventRepo, userID)
}

// searchMemoryScores 复用记忆向量（chunk + 全量），返回 memoryID → 最高分。
func (s *EventSource) searchMemoryScores(query []float64, userID string, limit int) map[string]float64 {
	out := make(map[string]float64)
	if len(query) == 0 || s.vs == nil {
		return out
	}
	for _, res := range s.vs.Search(query, limit*8, func(e Entry) bool {
		return e.Metadata["type"] == model.VectorTypeChunk &&
			e.Metadata["parent_type"] == model.EntityTypeMemory &&
			e.Metadata["user_id"] == userID
	}) {
		_, id := model.ParseChunkVectorKey(res.ID)
		if id != "" && res.Score > out[id] {
			out[id] = res.Score
		}
	}
	for _, res := range s.vs.Search(query, limit*2, func(e Entry) bool {
		return e.Metadata["type"] == model.VectorTypeMemory && e.Metadata["user_id"] == userID
	}) {
		if !strings.HasPrefix(res.ID, model.VectorPrefixMemory) {
			continue
		}
		id := strings.TrimPrefix(res.ID, model.VectorPrefixMemory)
		if res.Score > out[id] {
			out[id] = res.Score
		}
	}
	return out
}

// loadHitMemories 按 id 取记忆并过滤到本用户（GetByIDs 不带 user 条件）。
func (s *EventSource) loadHitMemories(ctx context.Context, userID string, scores map[string]float64) ([]model.UserMemory, error) {
	if len(scores) == 0 {
		return nil, nil
	}
	ids := make([]string, 0, len(scores))
	for id := range scores {
		ids = append(ids, id)
	}
	list, err := s.memRepo.GetByIDs(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("load hit memories: %w", err)
	}
	out := list[:0]
	for _, m := range list {
		if m.UserID == userID {
			out = append(out, m)
		}
	}
	return out, nil
}

// firstN 取前 n 条（调用方已按 updated_at DESC 排好）。
func firstN(mems []model.UserMemory, n int) []model.UserMemory {
	if n <= 0 {
		return nil
	}
	if len(mems) > n {
		return mems[:n]
	}
	return mems
}

// topByScore 取命中记忆里分数最高的 n 条（同分按 ID，保证确定性）。
// 字面命中（消息里直接点名事件）没有记忆级分数，回退为最近 n 条。
func topByScore(mems []model.UserMemory, scores map[string]float64, n int) []model.UserMemory {
	if n <= 0 {
		return nil
	}
	if len(scores) == 0 {
		return firstN(mems, n)
	}
	out := make([]model.UserMemory, 0, len(mems))
	for _, m := range mems {
		if _, ok := scores[m.ID]; ok {
			out = append(out, m)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		si, sj := scores[out[i].ID], scores[out[j].ID]
		if si != sj {
			return si > sj
		}
		return out[i].ID < out[j].ID
	})
	if len(out) > n {
		out = out[:n]
	}
	return out
}

// countMode 统计各形态条数（日志/测试用）。
func countMode(packets []ContextPacket, mode string) int {
	n := 0
	for _, p := range packets {
		if meta, ok := p.Meta.(EventMeta); ok && meta.Mode == mode {
			n++
		}
	}
	return n
}

// eventTime 取事件的「最近活动时间」：last_memory_at 优先，缺失回退 updated_at。
func eventTime(e *model.Event) time.Time {
	if e == nil {
		return time.Time{}
	}
	if e.LastMemoryAt != nil {
		return *e.LastMemoryAt
	}
	return e.UpdatedAt
}

// eventNewer 供排序：最后记忆时间更近的在前，平局按 ID（确定性）。
func eventNewer(a, b *model.Event) bool {
	if a == nil || b == nil {
		return a != nil
	}
	ta, tb := eventTime(a), eventTime(b)
	if !ta.Equal(tb) {
		return ta.After(tb)
	}
	return a.ID < b.ID
}

func (s *EventSource) Warmup(ctx context.Context, embedder *llm.Embedder) {
	// 复用记忆向量，由 MemorySource 预热，这里无需额外动作。
}
