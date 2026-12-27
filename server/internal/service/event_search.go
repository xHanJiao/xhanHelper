package service

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
)

// EventHit — 事件关键词检索结果（event 工具与 person-build 共用）。
type EventHit struct {
	ID           string  `json:"id"`
	Name         string  `json:"name"`
	Summary      string  `json:"summary,omitempty"`
	Mode         string  `json:"mode,omitempty"`
	LastMemoryAt string  `json:"last_memory_at,omitempty"`
	MemoryCount  int     `json:"memory_count"`
	IsDeleted    bool    `json:"is_deleted,omitempty"`
	Score        float64 `json:"score,omitempty"`
}

func formatEventHitTime(t time.Time) string {
	return t.In(config.BJ).Format(time.RFC3339)
}

// SearchEventsByKeyword 关键词搜事件：事件名 / summary / 归属记忆文本，OR 语义。
// 返回结果按「命中字段优先级」排（名称 > summary > 记忆），同组保持 last_memory_at 倒序；
// 归属记忆与 memory_count 均排除无痕会话来源记忆（共享 repo 查询层）。
func SearchEventsByKeyword(ctx context.Context, eventRepo *EventRepo, memRepo *UserMemoryRepo, userID string, keywords []string, limit int) ([]EventHit, error) {
	if len(keywords) == 0 {
		return nil, nil
	}
	if limit <= 0 {
		limit = 5
	}
	memLimit := limit * 4
	if memLimit > 100 {
		memLimit = 100
	}
	// 分页取全部 active 事件（EventRepo.List 单页上限 200，不静默截断）。
	const pageSize = 200
	var active []model.Event
	for offset := 0; ; offset += pageSize {
		page, err := eventRepo.List(ctx, userID, false, pageSize, offset)
		if err != nil {
			return nil, fmt.Errorf("list events (offset %d): %w", offset, err)
		}
		active = append(active, page...)
		if len(page) < pageSize {
			break
		}
	}
	byID := make(map[string]*model.Event, len(active))
	for i := range active {
		byID[active[i].ID] = &active[i]
	}
	rank := make(map[string]int, len(active))
	lower := make([]string, len(keywords))
	for i, kw := range keywords {
		lower[i] = strings.ToLower(kw)
	}
	containsAny := func(s string) bool {
		s = strings.ToLower(s)
		for _, kw := range lower {
			if strings.Contains(s, kw) {
				return true
			}
		}
		return false
	}
	for i := range active {
		e := &active[i]
		switch {
		case containsAny(e.Name):
			rank[e.ID] = 3
		case containsAny(e.Summary):
			rank[e.ID] = 2
		}
	}
	mems, _, err := memRepo.SearchMemoriesByCursor(ctx, userID, keywords, "", nil, nil, nil, memLimit)
	if err != nil {
		return nil, fmt.Errorf("search memories by keyword: %w", err)
	}
	for _, m := range mems {
		if m.EventID == nil {
			continue
		}
		if byID[*m.EventID] == nil {
			continue
		}
		if rank[*m.EventID] < 1 {
			rank[*m.EventID] = 1
		}
	}
	var matched []model.Event
	for i := range active {
		if rank[active[i].ID] > 0 {
			matched = append(matched, active[i])
		}
	}
	sort.SliceStable(matched, func(i, j int) bool { return rank[matched[i].ID] > rank[matched[j].ID] })
	if limit > 0 && len(matched) > limit {
		matched = matched[:limit]
	}
	ids := make([]string, 0, len(matched))
	for i := range matched {
		ids = append(ids, matched[i].ID)
	}
	counts, err := memRepo.CountByEventIDs(ctx, userID, ids)
	if err != nil {
		return nil, fmt.Errorf("count event memories: %w", err)
	}
	out := make([]EventHit, 0, len(matched))
	for i := range matched {
		e := &matched[i]
		h := EventHit{ID: e.ID, Name: e.Name, Summary: e.Summary, MemoryCount: counts[e.ID], IsDeleted: e.IsDeleted}
		if e.LastMemoryAt != nil {
			h.LastMemoryAt = formatEventHitTime(*e.LastMemoryAt)
		}
		out = append(out, h)
	}
	return out, nil
}

// ListAllEvents 分页取用户全部事件（含/不含已删），供 build/unified 查询复用。
func ListAllEvents(ctx context.Context, repo *EventRepo, userID string, includeDeleted bool) ([]model.Event, error) {
	const pageSize = 200
	var out []model.Event
	for offset := 0; ; offset += pageSize {
		page, err := repo.List(ctx, userID, includeDeleted, pageSize, offset)
		if err != nil {
			return nil, fmt.Errorf("list events (offset %d): %w", offset, err)
		}
		out = append(out, page...)
		if len(page) < pageSize {
			return out, nil
		}
	}
}
