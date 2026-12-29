package retrieval

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"go.uber.org/zap"

	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

// PersonSourceName — 人物检索源名（同时是 trace provider 名）。
const PersonSourceName = "person"

// PersonActiveLister — 人物卡读取窄接口（*service.PersonRepo 满足）。
type PersonActiveLister interface {
	ListActive(ctx context.Context, userID string, limit, offset int) ([]model.Person, error)
}

// PersonFactsLister — 人物事实批量读取窄接口（*service.PersonFactRepo 满足）。
type PersonFactsLister interface {
	ListActiveByPersonIDs(ctx context.Context, userID string, personIDs []string, perPerson int) (map[string][]model.PersonFact, error)
}

// PersonSource — 当前用户消息人名/别名规范化精确匹配（无向量、无阈值、不写库）。
type PersonSource struct {
	people PersonActiveLister
	facts  PersonFactsLister
	cfg    config.PersonConfig
}

func NewPersonSource(people PersonActiveLister, facts PersonFactsLister, cfg config.PersonConfig) *PersonSource {
	if people == nil || facts == nil {
		panic("person_source: nil dependency (wiring bug)")
	}
	return &PersonSource{people: people, facts: facts, cfg: cfg.Effective()}
}

func (s *PersonSource) Name() string        { return PersonSourceName }
func (s *PersonSource) EmbeddingFree() bool { return true }
func (s *PersonSource) Warmup(context.Context, *llm.Embedder) {
}

type personAliasCard struct {
	person model.Person
	recAt  time.Time
	id     string
}

type personMatchEvent struct {
	start     int
	aliasNorm string
	cards     []personAliasCard
}

type personSelected struct {
	person       model.Person
	ambiguousVia string
}

// loadActivePeople 分页加载用户全部 active 卡。
func (s *PersonSource) loadActivePeople(ctx context.Context, userID string) ([]model.Person, error) {
	const page = 200
	var out []model.Person
	for offset := 0; ; offset += page {
		rows, err := s.people.ListActive(ctx, userID, page, offset)
		if err != nil {
			return nil, err
		}
		out = append(out, rows...)
		if len(rows) < page {
			break
		}
	}
	return out, nil
}

func isASCIICandidateAlias(nrm string) (bool, int) {
	nrm = strings.TrimSpace(nrm)
	if nrm == "" {
		return false, 0
	}
	hasLetter := false
	letters := 0
	for _, r := range nrm {
		switch {
		case r >= 'a' && r <= 'z':
			hasLetter = true
			letters++
		case r >= '0' && r <= '9':
		case r == ' ':
		default:
			return false, 0
		}
	}
	if !hasLetter {
		return false, 0
	}
	return true, letters
}

// validMatchAlias 匹配侧别名门槛：规范化后 ≥2 rune；纯 ASCII 拉丁别名最短 2 字母；跳过停用词。
func validMatchAlias(nrm string) bool {
	if utf8.RuneCountInString(strings.TrimSpace(nrm)) < 2 {
		return false
	}
	if service.IsPersonAliasStopWord(nrm) {
		return false
	}
	if ascii, letters := isASCIICandidateAlias(nrm); ascii && letters < 2 {
		return false
	}
	return true
}

func personRecency(p model.Person) time.Time {
	if p.LastMentionedAt != nil && !p.LastMentionedAt.IsZero() {
		return *p.LastMentionedAt
	}
	return p.UpdatedAt
}

func sortAliasCards(cards []personAliasCard) {
	sort.SliceStable(cards, func(i, j int) bool {
		if !cards[i].recAt.Equal(cards[j].recAt) {
			return cards[i].recAt.After(cards[j].recAt)
		}
		return cards[i].id > cards[j].id
	})
}

func asciiWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
}

// scanAliasOccurrences 在规范化 query 上扫描某个规范化别名（ASCII 边界 + 不跨已消费 span）。
func scanAliasOccurrences(q, alias string, consumed []bool, out *[]int) {
	if alias == "" || len(alias) > len(q) {
		return
	}
	for from := 0; from+len(alias) <= len(q); {
		idx := strings.Index(q[from:], alias)
		if idx < 0 {
			return
		}
		start := from + idx
		end := start + len(alias)
		ok := true
		if asciiWordByte(alias[0]) && start > 0 && asciiWordByte(q[start-1]) {
			ok = false
		}
		if ok && asciiWordByte(alias[len(alias)-1]) && end < len(q) && asciiWordByte(q[end]) {
			ok = false
		}
		if ok {
			for i := start; i < end; i++ {
				if consumed[i] {
					ok = false
					break
				}
			}
		}
		if ok {
			for i := start; i < end; i++ {
				consumed[i] = true
			}
			*out = append(*out, start)
		}
		from = start + 1
	}
}

// Fetch 只读 opts.Query（当前 user 消息原文）做名字/别名精确匹配；不写库。
func (s *PersonSource) Fetch(ctx context.Context, opts SearchOptions) ([]ContextPacket, []NearMissItem, error) {
	q := service.NormalizePersonText(opts.Query)
	if q == "" || opts.UserID == "" {
		return nil, nil, nil
	}
	people, err := s.loadActivePeople(ctx, opts.UserID)
	if err != nil {
		return nil, nil, fmt.Errorf("person source: list active people: %w", err)
	}
	if len(people) == 0 {
		return nil, nil, nil
	}
	// 别名表：规范化别名 -> 候选卡（按最近提及/更新倒序、id 倒序）。
	byAlias := make(map[string][]personAliasCard)
	aliasList := make([]string, 0)
	for i := range people {
		p := people[i]
		aliases, err := service.DecodePersonAliases(p.Aliases)
		if err != nil {
			logging.L().Warn("[person_source] decode aliases failed, treat as empty", zap.String("person_id", p.ID), zap.Error(err))
			aliases = nil
		}
		tokens := append([]string{p.Name}, aliases...)
		seenNrm := make(map[string]bool)
		for _, tok := range tokens {
			nrm := service.NormalizePersonText(tok)
			if nrm == "" || seenNrm[nrm] || !validMatchAlias(nrm) {
				continue
			}
			seenNrm[nrm] = true
			if _, exists := byAlias[nrm]; !exists {
				aliasList = append(aliasList, nrm)
			}
			byAlias[nrm] = append(byAlias[nrm], personAliasCard{person: p, recAt: personRecency(p), id: p.ID})
		}
	}
	if len(aliasList) == 0 {
		return nil, nil, nil
	}
	for nrm := range byAlias {
		sortAliasCards(byAlias[nrm])
	}
	// 全局最长优先（同长按规范化别名稳定排序）。
	sort.SliceStable(aliasList, func(i, j int) bool {
		li, lj := utf8.RuneCountInString(aliasList[i]), utf8.RuneCountInString(aliasList[j])
		if li != lj {
			return li > lj
		}
		return aliasList[i] < aliasList[j]
	})

	consumed := make([]bool, len(q))
	var events []personMatchEvent
	for _, alias := range aliasList {
		var starts []int
		scanAliasOccurrences(q, alias, consumed, &starts)
		for _, st := range starts {
			cards := append([]personAliasCard(nil), byAlias[alias]...)
			events = append(events, personMatchEvent{start: st, aliasNorm: alias, cards: cards})
		}
	}
	if len(events) == 0 {
		return nil, nil, nil
	}
	sort.SliceStable(events, func(i, j int) bool { return events[i].start < events[j].start })

	// 两段式发射：先唯一命中（首次出现顺序），再歧义组候选。
	uniqueOrder := make([]personAliasCard, 0)
	uniqueSeen := make(map[string]bool)
	type ambGroup struct {
		alias string
		cards []personAliasCard
	}
	var groups []ambGroup
	groupSeen := make(map[string]bool)
	for _, ev := range events {
		if len(ev.cards) == 1 {
			c := ev.cards[0]
			if !uniqueSeen[c.person.ID] {
				uniqueSeen[c.person.ID] = true
				uniqueOrder = append(uniqueOrder, c)
			}
			continue
		}
		if !groupSeen[ev.aliasNorm] {
			groupSeen[ev.aliasNorm] = true
			groups = append(groups, ambGroup{alias: ev.aliasNorm, cards: ev.cards})
		}
	}

	maxCards := s.cfg.MaxCards
	maxCand := s.cfg.MaxCandidates
	var selected []personSelected
	var nearMiss []NearMissItem
	for _, c := range uniqueOrder {
		if len(selected) >= maxCards {
			break
		}
		selected = append(selected, personSelected{person: c.person})
	}
	for _, g := range groups {
		// 排除已唯一命中的卡；组内按最近提及排序（已排好）。
		var cands []personAliasCard
		for _, c := range g.cards {
			if uniqueSeen[c.person.ID] {
				continue
			}
			cands = append(cands, c)
		}
		if len(cands) == 0 {
			continue
		}
		// 组上限 max_candidates：超出的记 NearMiss(ambiguous_alias)。
		groupCands := cands
		if maxCand > 0 && len(groupCands) > maxCand {
			for _, dropped := range groupCands[maxCand:] {
				nearMiss = append(nearMiss, ambiguousNearMiss(g.alias, dropped.person))
			}
			groupCands = groupCands[:maxCand]
		}
		for _, c := range groupCands {
			if len(selected) >= maxCards {
				nearMiss = append(nearMiss, ambiguousNearMiss(g.alias, c.person))
				continue
			}
			uniqueSeen[c.person.ID] = true
			selected = append(selected, personSelected{person: c.person, ambiguousVia: g.alias})
		}
	}
	if len(selected) == 0 {
		return nil, nearMiss, nil
	}

	// 批量加载 facts：只对非歧义命中（resolved）取注入条数。
	resolvedIDs := make([]string, 0, len(selected))
	for _, sel := range selected {
		if sel.ambiguousVia == "" {
			resolvedIDs = append(resolvedIDs, sel.person.ID)
		}
	}
	factsByPerson := map[string][]model.PersonFact{}
	if len(resolvedIDs) > 0 && s.cfg.InjectFacts > 0 {
		f, ferr := s.facts.ListActiveByPersonIDs(ctx, opts.UserID, resolvedIDs, s.cfg.InjectFacts)
		if ferr != nil {
			return nil, nil, fmt.Errorf("person source: load facts: %w", ferr)
		}
		factsByPerson = f
	}

	out := make([]ContextPacket, 0, len(selected))
	for _, sel := range selected {
		p := sel.person
		aliases, err := service.DecodePersonAliases(p.Aliases)
		if err != nil {
			logging.L().Warn("[person_source] decode aliases failed, treat as empty", zap.String("person_id", p.ID), zap.Error(err))
		}
		meta := PersonMeta{
			PersonID:     p.ID,
			Name:         p.Name,
			Aliases:      aliases,
			Circle:       p.Circle,
			Relation:     p.Relation,
			Summary:      p.Summary,
			AmbiguousVia: sel.ambiguousVia,
			UpdatedAt:    p.UpdatedAt,
		}
		if sel.ambiguousVia == "" {
			for _, f := range factsByPerson[p.ID] {
				meta.Facts = append(meta.Facts, PersonFactBrief{SaidAt: f.SaidAt, Topic: f.Topic, Quote: f.Quote})
			}
		}
		out = append(out, ContextPacket{
			ID:    p.ID,
			Type:  PersonSourceName,
			Score: 0,
			Text:  personTraceText(meta),
			Meta:  meta,
		})
	}
	return out, nearMiss, nil
}

func ambiguousNearMiss(aliasNorm string, p model.Person) NearMissItem {
	text := p.ID + " " + p.Name
	b, err := json.Marshal(map[string]string{"id": p.ID, "name": p.Name})
	if err != nil {
		logging.L().Warn("[person_source] marshal near-miss failed", zap.String("person_id", p.ID), zap.Error(err))
	} else {
		text = string(b)
	}
	if r := []rune(text); len(r) > 120 {
		text = string(r[:120]) + "..."
	}
	return NearMissItem{ID: aliasNorm, Text: text, Reason: "ambiguous_alias"}
}

func personTraceText(m PersonMeta) string {
	parts := []string{m.Name}
	if m.Circle != "" {
		parts = append(parts, m.Circle)
	}
	if m.Relation != "" {
		parts = append(parts, m.Relation)
	}
	if m.AmbiguousVia != "" {
		parts = append(parts, "ambiguous_via="+m.AmbiguousVia)
	}
	base := strings.Join(parts, " · ")
	if m.Summary != "" {
		sum := []rune(m.Summary)
		if len(sum) > 60 {
			sum = sum[:60]
		}
		base += " · " + string(sum)
	}
	return base
}
