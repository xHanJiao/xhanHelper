// Package ctxresource 定义上下文缓存友好布局的冻结资源 schema、确定性渲染与纯合并逻辑。
// 不依赖 model/service（叶子包），供 agent / retrieval / tool / promptbuilder 共用。
package ctxresource

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode/utf8"

	"go.uber.org/zap"

	"xhan-helper/internal/logging"
)

const (
	SchemaVersion = 1

	KindEvent  = "event"
	KindMemory = "memory"
	KindPerson = "person"

	ReasonPin         = "pin"
	ReasonPinDelta    = "pin_delta"
	ReasonHit         = "hit"
	ReasonEventGet    = "event_get"
	ReasonRelevance   = "relevance"
	ReasonPersonMatch = "person_match"

	// 分块安全帽（设计 §6.3）。
	MaxEventMemories     = 20
	MaxFreeMemories      = 20
	MaxSnapshotEvents    = 200
	MaxResourceExtraRune = 50000

	// person schema 硬上限（固定常量，不随运行配置变化；校验用）。
	SchemaPersonNameMaxRunes      = 64
	SchemaPersonRelationMaxRunes  = 128
	SchemaPersonAmbiguousMaxRunes = 32
	SchemaSummaryMaxRunes         = 4000
	SchemaFactQuoteMaxRunes       = 2000
)

// Person — 人物卡快照（message extra / checkpoint resource_extra 共用）。
type Person struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	Circle       string `json:"circle,omitempty"`
	Relation     string `json:"relation,omitempty"`
	Summary      string `json:"summary,omitempty"`
	UpdatedAt    string `json:"updated_at,omitempty"`
	AmbiguousVia string `json:"ambiguous_via,omitempty"`
}

// PersonFactBrief — 注入/extra 里的单条人物事实摘要。
type PersonFactBrief struct {
	Date  string `json:"date"`
	Topic string `json:"topic"`
	Quote string `json:"quote"`
}

// CoreRelation — system 前缀常驻核心关系行（不进 checkpoint）。
type CoreRelation struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Circle   string `json:"circle,omitempty"`
	Relation string `json:"relation,omitempty"`
}

// RenderLimits — RenderInject 渲染期防御截断上限（调用方传当前 person 配置；<=0 用 schema 上限）。
type RenderLimits struct {
	SummaryMaxRunes   int
	FactQuoteMaxChars int
}

// DefaultRenderLimits 返回 schema 硬上限作为渲染截断默认值。
func DefaultRenderLimits() RenderLimits {
	return RenderLimits{SummaryMaxRunes: SchemaSummaryMaxRunes, FactQuoteMaxChars: SchemaFactQuoteMaxRunes}
}

// Memory — 冻结记忆快照（message extra / checkpoint resource_extra 共用）。
type Memory struct {
	ID        string `json:"id"`
	Topic     string `json:"topic,omitempty"`
	Text      string `json:"text"`
	CreatedAt string `json:"created_at,omitempty"`
}

// ProfileEntry — 画像快照条目（完整快照口径）。
type ProfileEntry struct {
	Key       string `json:"key"`
	UpdatedAt string `json:"updated_at,omitempty"`
	Text      string `json:"text"`
}

// Event — checkpoint resource_extra 的事件快照。
type Event struct {
	EventID  string   `json:"event_id"`
	Title    string   `json:"title,omitempty"`
	Summary  string   `json:"summary,omitempty"`
	Memories []Memory `json:"memories,omitempty"`

	// Mode 仅进程内用于系统提示渲染（summary / index），不落库（checkpoint schema 无 mode）。
	Mode string `json:"-"`
}

// Snapshot — checkpoint.resource_extra 的完整资源快照（v1）。
type Snapshot struct {
	V             int            `json:"v"`
	Profile       []ProfileEntry `json:"profile,omitempty"`
	Events        []Event        `json:"events,omitempty"`
	Memories      []Memory       `json:"memories,omitempty"`
	People        []Person       `json:"people,omitempty"`
	CoreRelations []CoreRelation `json:"core_relations,omitempty"`

	// 仅进程内内存字段，不落库 checkpoint。
	ActivePersonIDs       []string `json:"-"`
	ActivePersonIDsLoaded bool     `json:"-"`
}

// InjectEntry — 单条消息小资源区条目。
// Title 为补充字段（设计示例未列），用于小资源区/checkpoint 的可读标题与去重后快照。
type InjectEntry struct {
	Kind        string            `json:"kind"`
	Reason      string            `json:"reason"`
	EventID     string            `json:"event_id,omitempty"`
	Title       string            `json:"title,omitempty"`
	Summary     string            `json:"summary,omitempty"`
	Memories    []Memory          `json:"memories,omitempty"`
	Memory      *Memory           `json:"memory,omitempty"`
	Person      *Person           `json:"person,omitempty"`
	PersonFacts []PersonFactBrief `json:"person_facts,omitempty"`
}

// Inject — message.extra.resource_inject 的 schema（v1）。
type Inject struct {
	V       int           `json:"v"`
	Entries []InjectEntry `json:"entries"`
}

func validEventReason(r string) bool {
	switch r {
	case ReasonPin, ReasonPinDelta, ReasonHit, ReasonEventGet:
		return true
	}
	return false
}

func validPersonCircle(c string) bool {
	switch c {
	case "", "家人", "伴侣", "朋友", "同事", "邻居", "其他":
		return true
	}
	return false
}

func validatePerson(p *Person) error {
	if p == nil {
		return errors.New("person is nil")
	}
	if strings.TrimSpace(p.ID) == "" {
		return errors.New("person id is empty")
	}
	if strings.TrimSpace(p.Name) == "" {
		return errors.New("person name is empty")
	}
	if utf8.RuneCountInString(p.Name) > SchemaPersonNameMaxRunes {
		return fmt.Errorf("person name too long: %d", utf8.RuneCountInString(p.Name))
	}
	if !validPersonCircle(p.Circle) {
		return fmt.Errorf("invalid person circle %q", p.Circle)
	}
	if utf8.RuneCountInString(p.Relation) > SchemaPersonRelationMaxRunes {
		return fmt.Errorf("person relation too long: %d", utf8.RuneCountInString(p.Relation))
	}
	if utf8.RuneCountInString(p.Summary) > SchemaSummaryMaxRunes {
		return fmt.Errorf("person summary too long: %d", utf8.RuneCountInString(p.Summary))
	}
	if utf8.RuneCountInString(p.AmbiguousVia) > SchemaPersonAmbiguousMaxRunes {
		return fmt.Errorf("person ambiguous_via too long: %d", utf8.RuneCountInString(p.AmbiguousVia))
	}
	return nil
}

func validatePersonFactBrief(f *PersonFactBrief) error {
	if f == nil {
		return errors.New("person fact is nil")
	}
	if strings.TrimSpace(f.Date) == "" {
		return errors.New("person fact date is empty")
	}
	if strings.TrimSpace(f.Topic) == "" {
		return errors.New("person fact topic is empty")
	}
	if strings.TrimSpace(f.Quote) == "" {
		return errors.New("person fact quote is empty")
	}
	if utf8.RuneCountInString(f.Quote) > SchemaFactQuoteMaxRunes {
		return fmt.Errorf("person fact quote too long: %d", utf8.RuneCountInString(f.Quote))
	}
	return nil
}

func validateMemory(m *Memory) error {
	if m == nil {
		return errors.New("memory is nil")
	}
	if strings.TrimSpace(m.ID) == "" {
		return errors.New("memory id is empty")
	}
	if strings.TrimSpace(m.Text) == "" {
		return errors.New("memory text is empty")
	}
	return nil
}

// ValidateInject 校验 message.extra.resource_inject（v1）结构；未知版本/非法 kind/reason/空字段均报错。
func ValidateInject(inj *Inject) error {
	if inj == nil {
		return errors.New("resource_inject is nil")
	}
	if inj.V != SchemaVersion {
		return fmt.Errorf("unsupported resource_inject version: %d", inj.V)
	}
	for i := range inj.Entries {
		e := &inj.Entries[i]
		switch e.Kind {
		case KindEvent:
			if !validEventReason(e.Reason) {
				return fmt.Errorf("entry %d: invalid event reason %q", i, e.Reason)
			}
			if strings.TrimSpace(e.EventID) == "" {
				return fmt.Errorf("entry %d: event_id is empty", i)
			}
			for j := range e.Memories {
				if err := validateMemory(&e.Memories[j]); err != nil {
					return fmt.Errorf("entry %d memory %d: %w", i, j, err)
				}
			}
		case KindMemory:
			if e.Reason != ReasonRelevance {
				return fmt.Errorf("entry %d: invalid memory reason %q", i, e.Reason)
			}
			if e.Memory == nil {
				return fmt.Errorf("entry %d: memory is nil", i)
			}
			if err := validateMemory(e.Memory); err != nil {
				return fmt.Errorf("entry %d: %w", i, err)
			}
		case KindPerson:
			if e.Reason != ReasonPersonMatch {
				return fmt.Errorf("entry %d: invalid person reason %q", i, e.Reason)
			}
			if err := validatePerson(e.Person); err != nil {
				return fmt.Errorf("entry %d: %w", i, err)
			}
			for j := range e.PersonFacts {
				if err := validatePersonFactBrief(&e.PersonFacts[j]); err != nil {
					return fmt.Errorf("entry %d person fact %d: %w", i, j, err)
				}
			}
		default:
			return fmt.Errorf("entry %d: invalid kind %q", i, e.Kind)
		}
	}
	return nil
}

// NormalizeInject 单条消息内按 memory id 去重（保留首次出现顺序），并去掉空条目。
func NormalizeInject(inj *Inject) *Inject {
	if inj == nil {
		return nil
	}
	seen := make(map[string]bool)
	out := &Inject{V: inj.V}
	for i := range inj.Entries {
		e := inj.Entries[i]
		switch e.Kind {
		case KindEvent:
			var mems []Memory
			for j := range e.Memories {
				m := e.Memories[j]
				if seen[m.ID] {
					continue
				}
				seen[m.ID] = true
				mems = append(mems, m)
			}
			e.Memories = mems
			if e.Reason == ReasonHit && e.Summary == "" && len(e.Memories) == 0 {
				continue
			}
			if e.EventID == "" {
				continue
			}
			out.Entries = append(out.Entries, e)
		case KindMemory:
			if e.Memory == nil || e.Memory.ID == "" || seen[e.Memory.ID] {
				continue
			}
			seen[e.Memory.ID] = true
			cp := *e.Memory
			e.Memory = &cp
			out.Entries = append(out.Entries, e)
		case KindPerson:
			if e.Person == nil || strings.TrimSpace(e.Person.ID) == "" || seen[e.Person.ID] {
				continue
			}
			seen[e.Person.ID] = true
			cp := *e.Person
			e.Person = &cp
			if len(e.PersonFacts) > 0 {
				facts := make([]PersonFactBrief, len(e.PersonFacts))
				copy(facts, e.PersonFacts)
				e.PersonFacts = facts
			}
			out.Entries = append(out.Entries, e)
		}
	}
	if len(out.Entries) == 0 {
		return &Inject{V: SchemaVersion, Entries: []InjectEntry{}}
	}
	return out
}

// ParseInject 严格解析 message extra 中的 resource_inject JSON 字节。
func ParseInject(raw []byte) (*Inject, error) {
	var inj Inject
	if err := json.Unmarshal(raw, &inj); err != nil {
		return nil, fmt.Errorf("parse resource_inject: %w", err)
	}
	if err := ValidateInject(&inj); err != nil {
		return nil, err
	}
	return NormalizeInject(&inj), nil
}

// ValidateSnapshot 校验 checkpoint resource_extra（v1）。
func ValidateSnapshot(s *Snapshot) error {
	if s == nil {
		return errors.New("resource snapshot is nil")
	}
	if s.V != SchemaVersion {
		return fmt.Errorf("unsupported resource snapshot version: %d", s.V)
	}
	seenEvents := make(map[string]bool)
	for i := range s.Events {
		e := &s.Events[i]
		if strings.TrimSpace(e.EventID) == "" {
			return fmt.Errorf("event %d: event_id is empty", i)
		}
		if seenEvents[e.EventID] {
			return fmt.Errorf("duplicate event_id %q", e.EventID)
		}
		seenEvents[e.EventID] = true
		seenMem := make(map[string]bool)
		for j := range e.Memories {
			m := &e.Memories[j]
			if err := validateMemory(m); err != nil {
				return fmt.Errorf("event %s memory %d: %w", e.EventID, j, err)
			}
			if seenMem[m.ID] {
				return fmt.Errorf("event %s duplicate memory id %q", e.EventID, m.ID)
			}
			seenMem[m.ID] = true
		}
	}
	seenMem := make(map[string]bool)
	for i := range s.Memories {
		m := &s.Memories[i]
		if err := validateMemory(m); err != nil {
			return fmt.Errorf("memory %d: %w", i, err)
		}
		if seenMem[m.ID] {
			return fmt.Errorf("duplicate memory id %q", m.ID)
		}
		seenMem[m.ID] = true
	}
	seenPeople := make(map[string]bool, len(s.People))
	for i := range s.People {
		p := &s.People[i]
		if err := validatePerson(p); err != nil {
			return fmt.Errorf("person %d: %w", i, err)
		}
		if seenPeople[p.ID] {
			return fmt.Errorf("duplicate person id %q", p.ID)
		}
		seenPeople[p.ID] = true
	}
	seenCore := make(map[string]bool, len(s.CoreRelations))
	for i := range s.CoreRelations {
		c := &s.CoreRelations[i]
		if strings.TrimSpace(c.ID) == "" {
			return fmt.Errorf("core relation %d: id is empty", i)
		}
		if strings.TrimSpace(c.Name) == "" {
			return fmt.Errorf("core relation %d: name is empty", i)
		}
		if utf8.RuneCountInString(c.Name) > SchemaPersonNameMaxRunes {
			return fmt.Errorf("core relation %d: name too long", i)
		}
		if !validPersonCircle(c.Circle) {
			return fmt.Errorf("core relation %d: invalid circle %q", i, c.Circle)
		}
		if utf8.RuneCountInString(c.Relation) > SchemaPersonRelationMaxRunes {
			return fmt.Errorf("core relation %d: relation too long", i)
		}
		if seenCore[c.ID] {
			return fmt.Errorf("duplicate core relation id %q", c.ID)
		}
		seenCore[c.ID] = true
	}
	return nil
}

// ParseSnapshot 严格解析 checkpoint.resource_extra JSON 字符串。
func ParseSnapshot(raw string) (*Snapshot, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, errors.New("resource snapshot is empty")
	}
	var s Snapshot
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil, fmt.Errorf("parse resource snapshot: %w", err)
	}
	if err := ValidateSnapshot(&s); err != nil {
		return nil, err
	}
	SortSnapshot(&s)
	return &s, nil
}

// MarshalSnapshot 序列化快照（排序后输出，保证确定字节）。
func MarshalSnapshot(s *Snapshot) (string, error) {
	if s == nil {
		return "", errors.New("resource snapshot is nil")
	}
	cp := CloneSnapshot(s)
	if cp.V == 0 {
		cp.V = SchemaVersion
	}
	SortSnapshot(cp)
	if err := ValidateSnapshot(cp); err != nil {
		return "", err
	}
	b, err := json.Marshal(cp)
	if err != nil {
		return "", fmt.Errorf("marshal resource snapshot: %w", err)
	}
	return string(b), nil
}

// CloneSnapshot 深拷贝。
func CloneSnapshot(s *Snapshot) *Snapshot {
	if s == nil {
		return nil
	}
	out := &Snapshot{V: s.V}
	if len(s.Profile) > 0 {
		out.Profile = append([]ProfileEntry(nil), s.Profile...)
	}
	if len(s.Events) > 0 {
		out.Events = make([]Event, len(s.Events))
		for i := range s.Events {
			e := s.Events[i]
			e.Memories = append([]Memory(nil), s.Events[i].Memories...)
			out.Events[i] = e
		}
	}
	if len(s.Memories) > 0 {
		out.Memories = append([]Memory(nil), s.Memories...)
	}
	if len(s.People) > 0 {
		out.People = append([]Person(nil), s.People...)
	}
	if len(s.CoreRelations) > 0 {
		out.CoreRelations = append([]CoreRelation(nil), s.CoreRelations...)
	}
	if len(s.ActivePersonIDs) > 0 {
		out.ActivePersonIDs = append([]string(nil), s.ActivePersonIDs...)
	}
	out.ActivePersonIDsLoaded = s.ActivePersonIDsLoaded
	return out
}

// CloneInject 深拷贝。
func CloneInject(inj *Inject) *Inject {
	if inj == nil {
		return nil
	}
	out := &Inject{V: inj.V, Entries: make([]InjectEntry, len(inj.Entries))}
	for i := range inj.Entries {
		e := inj.Entries[i]
		e.Memories = append([]Memory(nil), inj.Entries[i].Memories...)
		if inj.Entries[i].Memory != nil {
			m := *inj.Entries[i].Memory
			e.Memory = &m
		}
		if inj.Entries[i].Person != nil {
			p := *inj.Entries[i].Person
			e.Person = &p
		}
		if len(inj.Entries[i].PersonFacts) > 0 {
			facts := make([]PersonFactBrief, len(inj.Entries[i].PersonFacts))
			copy(facts, inj.Entries[i].PersonFacts)
			e.PersonFacts = facts
		}
		out.Entries[i] = e
	}
	return out
}

// SortSnapshot 确定性排序：events 按 event_id；记忆按 (created_at, id) 升序。
func SortSnapshot(s *Snapshot) {
	if s == nil {
		return
	}
	sort.SliceStable(s.Events, func(i, j int) bool { return s.Events[i].EventID < s.Events[j].EventID })
	for i := range s.Events {
		sortMemories(s.Events[i].Memories)
	}
	sortMemories(s.Memories)
}

func sortMemories(mems []Memory) {
	sort.SliceStable(mems, func(i, j int) bool {
		if mems[i].CreatedAt != mems[j].CreatedAt {
			return mems[i].CreatedAt < mems[j].CreatedAt
		}
		return mems[i].ID < mems[j].ID
	})
}

// FilterActivePeople 按 active id 集合过滤人物条目。
// loaded=false（nil/未加载：测试 stub/降级）跳过过滤；loaded=true（含空集）严格过滤。
// 返回保留列表与被剔除数量。
func FilterActivePeople(people []Person, activeIDs []string, loaded bool) ([]Person, int) {
	if !loaded || len(people) == 0 {
		return people, 0
	}
	set := make(map[string]bool, len(activeIDs))
	for _, id := range activeIDs {
		set[id] = true
	}
	out := make([]Person, 0, len(people))
	for _, p := range people {
		if set[p.ID] {
			out = append(out, p)
		}
	}
	return out, len(people) - len(out)
}

// upsertPersonMoveEnd 同 id 已存在则移出旧位置并追加到末尾（数组顺序＝最近提及顺序）。
func upsertPersonMoveEnd(list []Person, p Person) []Person {
	for i := range list {
		if list[i].ID == p.ID {
			list = append(list[:i], list[i+1:]...)
			break
		}
	}
	return append(list, p)
}

// MergeSnapshotsForSystem — fresh default（当前 profile/事件形态优先）+ checkpoint 额外资源。
// 规则：fresh profile 覆盖；fresh 事件的 title/summary/mode 优先，checkpoint 额外 memories 按 id 并集追加；
// snapshot 中 fresh 没有的事件仅 pinned 保留；free memories 并集去重；
// People：按 fresh active ids（已加载时）过滤 checkpoint 旧 People 后合并（同 id move-to-end）；
// CoreRelations 一律取 fresh（checkpoint 旧值忽略）。
func MergeSnapshotsForSystem(fresh, checkpoint *Snapshot, pinnedIDs []string) *Snapshot {
	out := CloneSnapshot(fresh)
	if out == nil {
		out = &Snapshot{V: SchemaVersion}
	}
	out.V = SchemaVersion
	if out.Events == nil {
		out.Events = []Event{}
	}
	if checkpoint == nil {
		SortSnapshot(out)
		return out
	}
	cp := CloneSnapshot(checkpoint)
	SortSnapshot(cp)
	pinned := make(map[string]bool, len(pinnedIDs))
	for _, id := range pinnedIDs {
		pinned[id] = true
	}
	freshIdx := make(map[string]int, len(out.Events))
	for i := range out.Events {
		freshIdx[out.Events[i].EventID] = i
	}
	for _, ce := range cp.Events {
		if idx, ok := freshIdx[ce.EventID]; ok {
			// fresh 是当前默认资源（当前文本优先）；checkpoint 仅追加缺失的额外记忆。
			out.Events[idx].Memories = mergeMemoryLists(ce.Memories, out.Events[idx].Memories)
			continue
		}
		if pinned[ce.EventID] {
			out.Events = append(out.Events, ce)
			freshIdx[ce.EventID] = len(out.Events) - 1
		}
	}
	out.Memories = mergeMemoryLists(cp.Memories, out.Memories)
	// People：先按 fresh active ids 过滤 checkpoint 旧 People，再按出现顺序合并（同 id 覆盖 move-to-end）。
	cpPeople, dropped := FilterActivePeople(cp.People, out.ActivePersonIDs, out.ActivePersonIDsLoaded)
	if dropped > 0 {
		logging.L().Info("[ctxresource] people_hidden_dropped", zap.Int("dropped", dropped))
	}
	for _, p := range cpPeople {
		out.People = upsertPersonMoveEnd(out.People, p)
	}
	// CoreRelations 一律 fresh 优先（不合并 checkpoint 旧值，也不清空 fresh）。
	SortSnapshot(out)
	return out
}

// mergeMemoryLists 合并两个记忆列表：先加入 base，随后 override 覆盖同 id（调用方把 fresh 放在 override）。
func mergeMemoryLists(base, override []Memory) []Memory {
	idx := make(map[string]int, len(base))
	out := make([]Memory, 0, len(base)+len(override))
	for _, m := range base {
		if m.ID == "" {
			continue
		}
		if _, ok := idx[m.ID]; ok {
			continue
		}
		idx[m.ID] = len(out)
		out = append(out, m)
	}
	for _, m := range override {
		if m.ID == "" {
			continue
		}
		if i, ok := idx[m.ID]; ok {
			out[i] = m
		} else {
			idx[m.ID] = len(out)
			out = append(out, m)
		}
	}
	sortMemories(out)
	return out
}

// MergeInjectIntoSnapshot 把一条消息的 resource_inject 合并进快照：
// 同 event_id/memory_id 后出现覆盖先出现；extraMemories 标记本次额外收集（供裁剪优先级）。
func MergeInjectIntoSnapshot(snap *Snapshot, inj *Inject, extraMemories map[string]bool) {
	if snap == nil || inj == nil {
		return
	}
	if snap.V == 0 {
		snap.V = SchemaVersion
	}
	if extraMemories == nil {
		extraMemories = make(map[string]bool)
	}
	eventIdx := make(map[string]int, len(snap.Events))
	for i := range snap.Events {
		eventIdx[snap.Events[i].EventID] = i
	}
	for _, e := range inj.Entries {
		switch e.Kind {
		case KindEvent:
			if e.EventID == "" {
				continue
			}
			i, ok := eventIdx[e.EventID]
			if !ok {
				snap.Events = append(snap.Events, Event{EventID: e.EventID})
				i = len(snap.Events) - 1
				eventIdx[e.EventID] = i
			}
			ev := &snap.Events[i]
			if e.Title != "" {
				ev.Title = e.Title
			}
			if e.Summary != "" {
				ev.Summary = e.Summary
			}
			for _, m := range e.Memories {
				extraMemories[m.ID] = true
				upsertEventMemory(ev, m)
				snap.Memories = removeMemoryByID(snap.Memories, m.ID)
			}
		case KindMemory:
			if e.Memory == nil || e.Memory.ID == "" {
				continue
			}
			m := *e.Memory
			extraMemories[m.ID] = true
			snap.Memories = upsertMemory(snap.Memories, m)
			for ei := range snap.Events {
				snap.Events[ei].Memories = removeMemoryByID(snap.Events[ei].Memories, m.ID)
			}
		case KindPerson:
			if e.Person == nil || strings.TrimSpace(e.Person.ID) == "" {
				continue
			}
			p := *e.Person
			// AmbiguousVia 只属当轮提示，不进快照；PersonFacts 不入快照。
			p.AmbiguousVia = ""
			snap.People = upsertPersonMoveEnd(snap.People, p)
		}
	}
}

func upsertMemory(list []Memory, m Memory) []Memory {
	for i := range list {
		if list[i].ID == m.ID {
			list[i] = m
			return list
		}
	}
	return append(list, m)
}

func upsertEventMemory(ev *Event, m Memory) {
	ev.Memories = upsertMemory(ev.Memories, m)
}

func removeMemoryByID(list []Memory, id string) []Memory {
	if len(list) == 0 {
		return list
	}
	out := list[:0]
	for _, m := range list {
		if m.ID != id {
			out = append(out, m)
		}
	}
	return out
}

func compactLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "&", "&amp;")
	s = strings.ReplaceAll(s, "<", "&lt;")
	s = strings.ReplaceAll(s, ">", "&gt;")
	return strings.TrimSpace(s)
}

func memoryLine(m Memory) string {
	line := "- "
	if topic := compactLine(m.Topic); topic != "" {
		line += topic + "："
	}
	line += compactLine(m.Text)
	return line
}

// eventLine 渲染 system <events> 的事件行：标题 + 完整 event id（event.get 要用）。
func eventLine(e Event) string {
	line := "- "
	if title := compactLine(e.Title); title != "" {
		line += title + " "
	}
	line += "[event:" + compactLine(e.EventID) + "]"
	return line
}

// RenderSystemResources 渲染 system prompt 资源段（顶层 XML 分块 + 紧凑行格式）。
// 空资源返回空串。输出无尾随换行，便于调用方拼接。
func RenderSystemResources(snap *Snapshot) string {
	if snap == nil {
		return ""
	}
	cp := CloneSnapshot(snap)
	SortSnapshot(cp)
	var b strings.Builder
	if len(cp.Profile) > 0 {
		b.WriteString("<profile>\n")
		for _, p := range cp.Profile {
			line := compactLine(p.Key)
			if strings.TrimSpace(p.Text) != "" {
				line += ": " + compactLine(p.Text)
			}
			b.WriteString(line)
			b.WriteByte('\n')
		}
		b.WriteString("</profile>")
	}
	coreLine := func(c CoreRelation) string {
		line := "p:" + compactLine(c.ID) + " " + compactLine(c.Name)
		if c.Circle != "" {
			line += "[" + compactLine(c.Circle) + "]"
		}
		if c.Relation != "" {
			line += " " + compactLine(c.Relation)
		}
		return line
	}
	if len(cp.CoreRelations) > 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("<core_relations>\n")
		for _, c := range cp.CoreRelations {
			b.WriteString(coreLine(c) + "\n")
		}
		b.WriteString("</core_relations>")
	}
	if len(cp.Events) > 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("<events>\n")
		var recent, index []Event
		for _, e := range cp.Events {
			if e.Mode == "index" {
				index = append(index, e)
			} else {
				recent = append(recent, e)
			}
		}
		writeEvent := func(e Event, withSummary bool) {
			b.WriteString(eventLine(e) + "\n")
			if withSummary && strings.TrimSpace(e.Summary) != "" {
				b.WriteString("  摘要：" + compactLine(e.Summary) + "\n")
			}
			for _, m := range e.Memories {
				b.WriteString("  " + memoryLine(m) + "\n")
			}
		}
		if len(recent) > 0 {
			b.WriteString("近期事件（含摘要）：\n")
			for _, e := range recent {
				writeEvent(e, true)
			}
		}
		if len(index) > 0 {
			if len(recent) > 0 {
				b.WriteByte('\n')
			}
			b.WriteString("更早事件（仅标题，问及细节先调 event.get）：\n")
			for _, e := range index {
				writeEvent(e, false)
			}
		}
		b.WriteString("</events>")
	}
	if len(cp.Memories) > 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("<memories>\n")
		for _, m := range cp.Memories {
			b.WriteString(memoryLine(m) + "\n")
		}
		b.WriteString("</memories>")
	}
	if len(cp.People) > 0 {
		if b.Len() > 0 {
			b.WriteByte('\n')
		}
		b.WriteString("<people>\n")
		for _, p := range cp.People {
			line := "p:" + compactLine(p.ID) + " " + compactLine(p.Name)
			if p.Circle != "" {
				line += "[" + compactLine(p.Circle) + "]"
			}
			if p.Relation != "" {
				line += " " + compactLine(p.Relation)
			}
			if p.Summary != "" {
				line += ": " + compactLine(p.Summary)
			}
			b.WriteString(line + "\n")
		}
		b.WriteString("</people>")
	}
	return b.String()
}

// truncateRunes 多字节安全截断（超出加 …）。
func truncateRunes(s string, max int) string {
	if max <= 0 || utf8.RuneCountInString(s) <= max {
		return s
	}
	runes := []rune(s)
	return string(runes[:max]) + "…"
}

// RenderInject 渲染消息小资源区（<resource_zone> 顶层块 + 紧凑行）；空 entries 返回空串。
// limits 用于对已存 extra 做渲染期防御性截断（不修改 extra），零值回落 schema 上限。
func RenderInject(inj *Inject, limits RenderLimits) string {
	if inj == nil {
		return ""
	}
	if limits.SummaryMaxRunes <= 0 {
		limits.SummaryMaxRunes = SchemaSummaryMaxRunes
	}
	if limits.FactQuoteMaxChars <= 0 {
		limits.FactQuoteMaxChars = SchemaFactQuoteMaxRunes
	}
	norm := NormalizeInject(inj)
	if len(norm.Entries) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("<resource_zone>\n")
	for _, e := range norm.Entries {
		switch e.Kind {
		case KindEvent:
			b.WriteString("#" + compactLine(e.EventID))
			if e.Title != "" {
				b.WriteString(" " + compactLine(e.Title))
			}
			b.WriteByte('\n')
			if strings.TrimSpace(e.Summary) != "" {
				b.WriteString(compactLine(e.Summary) + "\n")
			}
			for _, m := range e.Memories {
				b.WriteString(memoryLine(m) + "\n")
			}
		case KindMemory:
			if e.Memory != nil {
				b.WriteString(memoryLine(*e.Memory) + "\n")
			}
		case KindPerson:
			if e.Person == nil {
				continue
			}
			p := e.Person
			line := "- p:" + compactLine(p.ID) + " " + compactLine(p.Name)
			if p.Circle != "" {
				line += "[" + compactLine(p.Circle) + "]"
			}
			if p.AmbiguousVia != "" {
				// 歧义候选降级为紧凑行：只带 id/name/circle/relation + ambiguous_via，不带 summary/facts。
				if p.Relation != "" {
					line += " " + compactLine(p.Relation)
				}
				line += " ambiguous_via=" + compactLine(p.AmbiguousVia)
				b.WriteString(line + "\n")
				continue
			}
			if p.Relation != "" {
				line += " " + compactLine(p.Relation)
			}
			if p.Summary != "" {
				line += ": " + compactLine(truncateRunes(p.Summary, limits.SummaryMaxRunes))
			}
			b.WriteString(line + "\n")
			for _, f := range e.PersonFacts {
				b.WriteString("  - " + compactLine(f.Date) + " · " + compactLine(f.Topic) + ": " +
					compactLine(truncateRunes(f.Quote, limits.FactQuoteMaxChars)) + "\n")
			}
		}
	}
	b.WriteString("</resource_zone>")
	return b.String()
}

// CapConfig — checkpoint 快照裁剪上限（<=0 用默认；Runes<=0 不限制）。
type CapConfig struct {
	MaxEventMemories  int
	MaxFreeMemories   int
	MaxEvents         int
	MaxSnapshotPeople int
	MaxRunes          int
}

// CapStats — 裁剪统计（日志用）。
type CapStats struct {
	EventMemoriesDropped  int
	FreeMemoriesDropped   int
	EventsDropped         int
	EventSummariesCleared int
	ProfileDropped        int
	PeopleDropped         int
	Trimmed               bool
	RunesBefore           int
	RunesAfter            int
}

func activityTime(e Event) string {
	latest := ""
	for _, m := range e.Memories {
		if m.CreatedAt > latest {
			latest = m.CreatedAt
		}
	}
	return latest
}

// keepNewestMemories 保留较新的 n 条（按 created_at,id 升序排序后取尾部）。
func trimMemoriesTo(list []Memory, n int, extra map[string]bool) []Memory {
	if n <= 0 || len(list) <= n {
		return list
	}
	sortMemories(list)
	kept := make([]Memory, 0, n)
	keptIDs := make(map[string]bool, n)
	// 额外收集优先（同批消息后写入，语义上更相关）；各组内取较新。
	if extra != nil {
		for i := len(list) - 1; i >= 0 && len(kept) < n; i-- {
			if extra[list[i].ID] {
				kept = append(kept, list[i])
				keptIDs[list[i].ID] = true
			}
		}
	}
	for i := len(list) - 1; i >= 0 && len(kept) < n; i-- {
		if keptIDs[list[i].ID] {
			continue
		}
		kept = append(kept, list[i])
	}
	sortMemories(kept)
	return kept
}

// CapSnapshot 对快照副本做确定性裁剪并返回渲染结果。
// 优先级：先按 20/20/200 硬帽，再按 50k runes 逐级裁（free memory → index event →
// 非 pinned 记忆/摘要/事件 → pinned 最后）；不截断单条正文。
func CapSnapshot(snap *Snapshot, pinnedIDs []string, extraMemories map[string]bool, cfg CapConfig) (*Snapshot, string, CapStats) {
	stats := CapStats{}
	out := CloneSnapshot(snap)
	if out == nil {
		out = &Snapshot{V: SchemaVersion}
	}
	out.V = SchemaVersion
	if out.Events == nil {
		out.Events = []Event{}
	}
	if out.Memories == nil {
		out.Memories = []Memory{}
	}
	// CoreRelations 只属 system 前缀实时渲染，绝不进 checkpoint，也不计 rune 预算。
	out.CoreRelations = nil
	maxPeople := cfg.MaxSnapshotPeople
	if maxPeople <= 0 {
		maxPeople = 8
	}
	maxEventMems := cfg.MaxEventMemories
	if maxEventMems <= 0 {
		maxEventMems = MaxEventMemories
	}
	maxFree := cfg.MaxFreeMemories
	if maxFree <= 0 {
		maxFree = MaxFreeMemories
	}
	maxEvents := cfg.MaxEvents
	if maxEvents <= 0 {
		maxEvents = MaxSnapshotEvents
	}
	maxRunes := cfg.MaxRunes
	if maxRunes == 0 {
		maxRunes = MaxResourceExtraRune
	}
	beforeRender := RenderSystemResources(out)
	stats.RunesBefore = utf8.RuneCountInString(beforeRender)

	// 1) per-event memory cap
	for i := range out.Events {
		ev := &out.Events[i]
		if len(ev.Memories) > maxEventMems {
			before := len(ev.Memories)
			ev.Memories = append([]Memory(nil), trimMemoriesTo(ev.Memories, maxEventMems, extraMemories)...)
			stats.EventMemoriesDropped += before - len(ev.Memories)
		}
		sortMemories(ev.Memories)
	}
	// 2) free memory cap
	sortMemories(out.Memories)
	if len(out.Memories) > maxFree {
		stats.FreeMemoriesDropped += len(out.Memories) - maxFree
		out.Memories = append([]Memory(nil), out.Memories[len(out.Memories)-maxFree:]...)
	}
	// 3.5) people cap：淘汰数组头部最久未提及的条目
	if len(out.People) > maxPeople {
		stats.PeopleDropped += len(out.People) - maxPeople
		out.People = append([]Person(nil), out.People[len(out.People)-maxPeople:]...)
	}
	// 3) events cap（pinned 不计入裁剪；非 pinned 按最近活跃优先保留）
	pinned := make(map[string]bool, len(pinnedIDs))
	for _, id := range pinnedIDs {
		pinned[id] = true
	}
	if len(out.Events) > maxEvents {
		var kept []Event
		var nonPinned []Event
		for _, e := range out.Events {
			if pinned[e.EventID] {
				kept = append(kept, e)
			} else {
				nonPinned = append(nonPinned, e)
			}
		}
		// 安全帽 200 包含 pinned；pinned 永不裁剪（若 pinned 本身超过 200 则超帽保留）。
		remaining := maxEvents - len(kept)
		if remaining < 0 {
			remaining = 0
		}
		limit := remaining
		if limit > len(nonPinned) {
			limit = len(nonPinned)
		}
		sort.SliceStable(nonPinned, func(i, j int) bool {
			ai, aj := activityTime(nonPinned[i]), activityTime(nonPinned[j])
			if ai != aj {
				return ai > aj
			}
			return nonPinned[i].EventID < nonPinned[j].EventID
		})
		dropped := len(nonPinned) - limit
		if dropped > 0 {
			stats.EventsDropped += dropped
		}
		kept = append(kept, nonPinned[:limit]...)
		out.Events = kept
	}
	SortSnapshot(out)

	// 4) 50k runes 逐级确定性裁剪（maxRunes<0 关闭）
	rendered := RenderSystemResources(out)
	for maxRunes >= 0 && utf8.RuneCountInString(rendered) > maxRunes {
		action := trimOnceForRunes(out, pinned)
		if action == "" {
			break
		}
		stats.Trimmed = true
		switch action {
		case "free":
			stats.FreeMemoriesDropped++
		case "index_event", "event", "pinned_event":
			stats.EventsDropped++
		case "event_memory", "pinned_memory":
			stats.EventMemoriesDropped++
		case "event_summary", "pinned_summary":
			stats.EventSummariesCleared++
		case "profile":
			stats.ProfileDropped++
		case "person":
			stats.PeopleDropped++
		}
		rendered = RenderSystemResources(out)
	}
	stats.RunesAfter = utf8.RuneCountInString(rendered)
	if stats.EventMemoriesDropped+stats.FreeMemoriesDropped+stats.EventsDropped+stats.EventSummariesCleared+stats.ProfileDropped+stats.PeopleDropped > 0 {
		stats.Trimmed = true
	}
	return out, rendered, stats
}

// trimOnceForRunes 每次只裁一个最小单位（确定性优先级），返回裁剪动作名（空=无可裁）。
func trimOnceForRunes(s *Snapshot, pinned map[string]bool) string {
	// 1) 自由记忆：最旧
	if len(s.Memories) > 0 {
		s.Memories = s.Memories[1:]
		return "free"
	}
	// 2) 非 pinned 的 index 事件（无 summary、无 memories）
	for i, e := range s.Events {
		if pinned[e.EventID] {
			continue
		}
		if strings.TrimSpace(e.Summary) == "" && len(e.Memories) == 0 {
			s.Events = append(s.Events[:i], s.Events[i+1:]...)
			return "index_event"
		}
	}
	// 3) 非 pinned 事件最旧记忆
	for i := range s.Events {
		if pinned[s.Events[i].EventID] || len(s.Events[i].Memories) == 0 {
			continue
		}
		s.Events[i].Memories = s.Events[i].Memories[1:]
		return "event_memory"
	}
	// 4) 非 pinned 事件 summary 清空（降为 index）
	for i := range s.Events {
		if pinned[s.Events[i].EventID] || strings.TrimSpace(s.Events[i].Summary) == "" {
			continue
		}
		s.Events[i].Summary = ""
		return "event_summary"
	}
	// 5) 丢弃非 pinned 事件（最旧活跃在前）
	best := -1
	for i, e := range s.Events {
		if pinned[e.EventID] {
			continue
		}
		if best < 0 || activityTime(e) <= activityTime(s.Events[best]) {
			best = i
		}
	}
	if best >= 0 {
		s.Events = append(s.Events[:best], s.Events[best+1:]...)
		return "event"
	}
	// 6) pinned 事件最旧记忆
	for i := range s.Events {
		if len(s.Events[i].Memories) > 0 {
			s.Events[i].Memories = s.Events[i].Memories[1:]
			return "pinned_memory"
		}
	}
	// 7) pinned 事件 summary / 事件本身
	for i := range s.Events {
		if strings.TrimSpace(s.Events[i].Summary) != "" {
			s.Events[i].Summary = ""
			return "pinned_summary"
		}
	}
	if len(s.Events) > 0 {
		best := 0
		for i := 1; i < len(s.Events); i++ {
			if activityTime(s.Events[i]) <= activityTime(s.Events[best]) {
				best = i
			}
		}
		s.Events = append(s.Events[:best], s.Events[best+1:]...)
		return "pinned_event"
	}
	// 8) people 头部逐条淘汰（在 events/memories 之后、profile 之前）
	if len(s.People) > 0 {
		s.People = s.People[1:]
		return "person"
	}
	// 9) profile 兜底（最后手段，避免异常大 profile 撑破上限）
	if len(s.Profile) > 0 {
		s.Profile = s.Profile[:len(s.Profile)-1]
		return "profile"
	}
	return ""
}
