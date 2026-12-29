package agent

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"xhan-helper/internal/agent/ctxflow"
	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/config"
)

func personTestResolvedEntry(id, name, summary string, facts ...ctxresource.PersonFactBrief) ctxresource.InjectEntry {
	return ctxresource.InjectEntry{
		Kind: ctxresource.KindPerson, Reason: ctxresource.ReasonPersonMatch,
		Person:      &ctxresource.Person{ID: id, Name: name, Summary: summary, UpdatedAt: "2026-12-27T08:00:00.000Z"},
		PersonFacts: facts,
	}
}

func personTestAmbiguousEntry(id, name, via string, facts ...ctxresource.PersonFactBrief) ctxresource.InjectEntry {
	return ctxresource.InjectEntry{
		Kind: ctxresource.KindPerson, Reason: ctxresource.ReasonPersonMatch,
		Person:      &ctxresource.Person{ID: id, Name: name, AmbiguousVia: via, Summary: "歧义摘要不渲染"},
		PersonFacts: facts,
	}
}

func TestResourceInjectPerson_Helpers(t *testing.T) {
	if formatPersonUpdatedAt(time.Time{}) != "" {
		t.Error("zero time must format empty")
	}
	ts := time.Date(2026, 12, 27, 8, 0, 0, 123456789, time.FixedZone("CST", 8*3600))
	if got := formatPersonUpdatedAt(ts); got != "2026-12-27T00:00:00.123Z" {
		t.Errorf("formatPersonUpdatedAt millis/UTC wrong: %q", got)
	}
	if truncateRunesHard("abc", 0) != "" || truncateRunesHard("abc", -1) != "" {
		t.Error("non-positive max must yield empty")
	}
	if truncateRunesHard("常勇", 5) != "常勇" {
		t.Error("short text unchanged")
	}
	if got := truncateRunesHard("一二三四五", 3); got != "一二三" || utf8.RuneCountInString(got) != 3 {
		t.Errorf("hard truncate wrong: %q", got)
	}

	item := personTraceDroppedItem("p1", "常勇")
	if item.ID != "p1" || item.Text != "p1/常勇" || item.DiscardReason != "person_budget_dropped" {
		t.Errorf("trace item wrong: %+v", item)
	}
	long := personTraceDroppedItem("p-"+strings.Repeat("x", 80), strings.Repeat("名", 80))
	if !strings.HasSuffix(long.Text, "...") || utf8.RuneCountInString(long.Text) != 123 {
		t.Errorf("long trace text truncation wrong: len=%d text=%q", utf8.RuneCountInString(long.Text), long.Text)
	}

	// memoryIDsForConfirm ignores person entries and dedupes memory ids.
	inj := &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{
		{Kind: ctxresource.KindPerson, Person: &ctxresource.Person{ID: "p1", Name: "常勇"}},
		{Kind: ctxresource.KindMemory, Memory: &ctxresource.Memory{ID: "m1", Text: "x"}},
		{Kind: ctxresource.KindPerson, Person: &ctxresource.Person{ID: "p2", Name: "乐乐"}},
		{Kind: ctxresource.KindMemory, Memory: &ctxresource.Memory{ID: "m1", Text: "x"}},
	}}
	ids := memoryIDsForConfirm(inj)
	if len(ids) != 1 || ids[0] != "m1" {
		t.Fatalf("memoryIDsForConfirm should ignore person entries: %v", ids)
	}
	if memoryIDsForConfirm(&ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{{Kind: ctxresource.KindPerson}}}) != nil {
		t.Error("person-only inject should yield nil confirm ids")
	}

	limits := ctxresource.DefaultRenderLimits()
	if got := renderPersonEntriesRunes(nil, limits); got != 0 {
		t.Errorf("empty entries runes=%d", got)
	}
	entries := []ctxresource.InjectEntry{
		personTestResolvedEntry("p1", "常勇", "摘要", ctxresource.PersonFactBrief{Date: "2026-12-27", Topic: "家庭", Quote: "常勇是弟弟"}),
		personTestAmbiguousEntry("p2", "小吴", "吴", ctxresource.PersonFactBrief{Date: "2026-12-27", Topic: "t", Quote: "q"}),
	}
	wantRunes := utf8.RuneCountInString(ctxresource.RenderInject(&ctxresource.Inject{V: ctxresource.SchemaVersion, Entries: entries}, limits)) -
		utf8.RuneCountInString(personRenderZoneWrapper)
	if got := renderPersonEntriesRunes(entries, limits); got != wantRunes {
		t.Errorf("renderPersonEntriesRunes=%d want %d", got, wantRunes)
	}
	// non-empty slice whose entries all normalize away renders empty -> 0 runes.
	if got := renderPersonEntriesRunes([]ctxresource.InjectEntry{{Kind: ctxresource.KindPerson}}, limits); got != 0 {
		t.Errorf("nil-person entries should render 0 runes, got %d", got)
	}
}

func TestResourceInjectPerson_EntriesFromPackets(t *testing.T) {
	cfg := config.PersonConfig{SummaryMaxRunes: 8, FactQuoteMaxChars: 5}.Effective()
	o := &Orchestrator{personCfg: cfg}
	if got := o.personEntriesFromPackets(nil); got != nil {
		t.Fatalf("empty packets should yield nil: %+v", got)
	}
	updated := time.Date(2026, 12, 27, 8, 0, 0, 999000000, time.UTC)
	saidA := time.Date(2026, 12, 26, 16, 30, 0, 0, time.UTC) // BJ 2026-12-27
	pkts := []retrieval.ContextPacket{
		{ID: "x", Meta: retrieval.EntityMeta{Content: "非人物"}},
		{ID: "empty-id", Meta: retrieval.PersonMeta{PersonID: "", Name: "常勇"}},
		{ID: "empty-name", Meta: retrieval.PersonMeta{PersonID: "p2", Name: "  "}},
		{ID: "p1", Meta: retrieval.PersonMeta{
			PersonID: "p1", Name: "常勇", Circle: "家人", Relation: "弟弟",
			Summary: "常勇是CJ的弟弟，乐乐的爱人", UpdatedAt: updated,
			Facts: []retrieval.PersonFactBrief{
				{SaidAt: saidA, Topic: "家庭", Quote: "常勇是常姣的弟弟"},
				{SaidAt: saidA, Topic: "空", Quote: "   "},
				{SaidAt: time.Time{}, Topic: "社交", Quote: "常勇爱笑"},
			},
		}},
		{ID: "p3", Meta: retrieval.PersonMeta{
			PersonID: "p3", Name: "小吴", AmbiguousVia: "小吴", Summary: "歧义摘要",
			Facts: []retrieval.PersonFactBrief{{SaidAt: saidA, Topic: "社交", Quote: "不该带 facts"}},
		}},
		{ID: "p4", Meta: retrieval.PersonMeta{PersonID: "p4", Name: "无摘要", UpdatedAt: time.Time{}}},
	}
	entries := o.personEntriesFromPackets(pkts)
	if len(entries) != 3 {
		t.Fatalf("want 3 entries, got %d: %+v", len(entries), entries)
	}
	e0 := entries[0]
	if e0.Kind != ctxresource.KindPerson || e0.Reason != ctxresource.ReasonPersonMatch || e0.Person == nil {
		t.Fatalf("entry kind/reason wrong: %+v", e0)
	}
	if e0.Person.ID != "p1" || e0.Person.Summary != "常勇是CJ的弟弟" /* 8 runes */ ||
		e0.Person.UpdatedAt != "2026-12-27T08:00:00.999Z" || e0.Person.Circle != "家人" || e0.Person.Relation != "弟弟" {
		t.Errorf("normal person fields wrong: %+v", e0.Person)
	}
	if len(e0.PersonFacts) != 2 {
		t.Fatalf("blank quote fact should be skipped: %+v", e0.PersonFacts)
	}
	if e0.PersonFacts[0].Quote != "常勇是常姣" || e0.PersonFacts[0].Topic != "家庭" || e0.PersonFacts[0].Date != formatResourceDate(saidA) {
		t.Errorf("first fact wrong: %+v", e0.PersonFacts[0])
	}
	if e0.PersonFacts[1].Quote != "常勇爱笑" || e0.PersonFacts[1].Date != "" {
		t.Errorf("second fact wrong (zero said_at date should be empty): %+v", e0.PersonFacts[1])
	}
	e1 := entries[1]
	if e1.Person == nil || e1.Person.AmbiguousVia != "小吴" || len(e1.PersonFacts) != 0 {
		t.Errorf("ambiguous person must drop facts: %+v", e1)
	}
	if e1.Person.Summary != "歧义摘要" {
		t.Errorf("ambiguous summary stored but not rendered: %+v", e1.Person)
	}
	e2 := entries[2]
	if e2.Person == nil || e2.Person.UpdatedAt != "" || e2.Person.Summary != "" {
		t.Errorf("zero updated/summary entry wrong: %+v", e2.Person)
	}
}

func TestResourceInjectPerson_TrimBudget(t *testing.T) {
	limits := ctxresource.RenderLimits{SummaryMaxRunes: 100, FactQuoteMaxChars: 100}
	baseCfg := config.PersonConfig{InjectBudgetChars: 1000, SummaryMinChars: 5, SummaryMaxRunes: 100, FactQuoteMaxChars: 100}.Effective()

	// empty + within budget.
	if got, stats := trimPersonEntriesBudget(nil, baseCfg, limits); len(got) != 0 || stats.Cards != 0 || stats.Runes != 0 || stats.Budget != 1000 {
		t.Fatalf("empty trim stats wrong: %+v", stats)
	}
	small := []ctxresource.InjectEntry{personTestResolvedEntry("p1", "常勇", "摘要")}
	got, stats := trimPersonEntriesBudget(append([]ctxresource.InjectEntry{}, small...), baseCfg, limits)
	if len(got) != 1 || stats.Runes > 1000 || stats.FactsDropped != 0 || stats.SummariesTrimmed != 0 ||
		stats.CardsDropped != 0 || stats.AmbiguousDropped != 0 || stats.Ambiguous != 0 {
		t.Fatalf("within budget should not trim: %+v entries=%+v", stats, got)
	}

	facts3 := []ctxresource.PersonFactBrief{
		{Date: "2026-12-27", Topic: "家庭", Quote: "最新事实一"},
		{Date: "2026-12-26", Topic: "家庭", Quote: "中间事实二"},
		{Date: "2026-12-25", Topic: "家庭", Quote: "最旧事实三"},
	}
	full := []ctxresource.InjectEntry{personTestResolvedEntry("p1", "常勇", "摘要", facts3...)}
	// budget allows 1 fact only -> drop oldest until 1 remains (keep newest).
	budgetOneFact := renderPersonEntriesRunes([]ctxresource.InjectEntry{personTestResolvedEntry("p1", "常勇", "摘要", facts3[:1]...)}, limits)
	cfg := baseCfg
	cfg.InjectBudgetChars = budgetOneFact
	trimmed, st := trimPersonEntriesBudget(append([]ctxresource.InjectEntry{}, full...), cfg, limits)
	if len(trimmed) != 1 || len(trimmed[0].PersonFacts) != 1 || trimmed[0].PersonFacts[0].Quote != "最新事实一" {
		t.Fatalf("facts should trim to newest only: %+v", trimmed)
	}
	if st.FactsDropped != 2 || st.Runes > budgetOneFact || st.Runes != budgetOneFact {
		t.Errorf("facts trim stats wrong: %+v budget=%d", st, budgetOneFact)
	}
	// budget allows 0 facts -> drop remaining fact.
	budgetZeroFact := renderPersonEntriesRunes([]ctxresource.InjectEntry{personTestResolvedEntry("p1", "常勇", "摘要")}, limits)
	cfg.InjectBudgetChars = budgetZeroFact
	trimmed, st = trimPersonEntriesBudget(append([]ctxresource.InjectEntry{}, full...), cfg, limits)
	if len(trimmed) != 1 || len(trimmed[0].PersonFacts) != 0 || st.FactsDropped != 3 || st.Runes > budgetZeroFact {
		t.Fatalf("facts should trim to zero: %+v stats=%+v", trimmed, st)
	}

	// summary trim to SummaryMinChars + "…" (facts already empty).
	longSummary := "一二三四五六七八九十"
	trimmedEntry := personTestResolvedEntry("p1", "常勇", "一二三四五…")
	budgetSummary := renderPersonEntriesRunes([]ctxresource.InjectEntry{trimmedEntry}, limits)
	cfg.InjectBudgetChars = budgetSummary
	fullSummary := []ctxresource.InjectEntry{personTestResolvedEntry("p1", "常勇", longSummary)}
	trimmed, st = trimPersonEntriesBudget(append([]ctxresource.InjectEntry{}, fullSummary...), cfg, limits)
	if len(trimmed) != 1 || trimmed[0].Person.Summary != "一二三四五…" || st.SummariesTrimmed != 1 || st.Runes > budgetSummary {
		t.Fatalf("summary trim wrong: entries=%+v stats=%+v", trimmed, st)
	}

	// resolved card dropped from end, trace recorded, earlier card kept.
	twoResolved := []ctxresource.InjectEntry{
		personTestResolvedEntry("p1", "常勇", ""),
		personTestResolvedEntry("p2", "乐乐", ""),
	}
	budgetOneCard := renderPersonEntriesRunes(twoResolved[:1], limits)
	cfg.InjectBudgetChars = budgetOneCard
	trimmed, st = trimPersonEntriesBudget(append([]ctxresource.InjectEntry{}, twoResolved...), cfg, limits)
	if len(trimmed) != 1 || trimmed[0].Person.ID != "p1" || st.CardsDropped != 1 || len(st.DroppedTraceItems) != 1 ||
		st.DroppedTraceItems[0].ID != "p2" || st.DroppedTraceItems[0].DiscardReason != "person_budget_dropped" {
		t.Fatalf("resolved card drop wrong: entries=%+v stats=%+v", trimmed, st)
	}

	// 按 §6.2 顺序：超预算先丢末尾 resolved 卡，只剩歧义紧凑行时若满足预算则保留。
	priority := []ctxresource.InjectEntry{
		personTestResolvedEntry("p1", "常勇", ""),
		personTestAmbiguousEntry("p2", "小吴", "吴"),
	}
	budgetAmbiguousOnly := renderPersonEntriesRunes(priority[1:], limits)
	cfg.InjectBudgetChars = budgetAmbiguousOnly
	trimmed, st = trimPersonEntriesBudget(append([]ctxresource.InjectEntry{}, priority...), cfg, limits)
	if len(trimmed) != 1 || trimmed[0].Person.ID != "p2" || st.CardsDropped != 1 || st.AmbiguousDropped != 0 || len(st.DroppedTraceItems) != 1 ||
		st.DroppedTraceItems[0].ID != "p1" {
		t.Fatalf("resolved drop before ambiguous wrong: entries=%+v stats=%+v", trimmed, st)
	}
	// short resolved summary (<= SummaryMinChars) is skipped by summary trim, then card drops.
	shortSummary := []ctxresource.InjectEntry{personTestResolvedEntry("p1", "常勇", "短")}
	cfg.InjectBudgetChars = 1
	trimmed, st = trimPersonEntriesBudget(append([]ctxresource.InjectEntry{}, shortSummary...), cfg, limits)
	if len(trimmed) != 0 || st.SummariesTrimmed != 0 || st.CardsDropped != 1 {
		t.Fatalf("short summary should skip trim and drop card: entries=%+v stats=%+v", trimmed, st)
	}
	// over() stays true with no resolved/ambiguous person entries -> both drop loops break defensively.
	cfg.InjectBudgetChars = -1
	nilPerson := []ctxresource.InjectEntry{{Kind: ctxresource.KindPerson, Reason: ctxresource.ReasonPersonMatch}}
	trimmed, st = trimPersonEntriesBudget(append([]ctxresource.InjectEntry{}, nilPerson...), cfg, limits)
	if len(trimmed) != 1 || st.CardsDropped != 0 || st.AmbiguousDropped != 0 || st.Runes != 0 {
		t.Fatalf("defensive nil-person budget break wrong: entries=%+v stats=%+v", trimmed, st)
	}
	// ambiguous summary is never summary-trimmed; only dropped as compact line.
	ambLong := []ctxresource.InjectEntry{personTestAmbiguousEntry("p2", "小吴", "吴")}
	cfg.InjectBudgetChars = 1
	trimmed, st = trimPersonEntriesBudget(append([]ctxresource.InjectEntry{}, ambLong...), cfg, limits)
	if len(trimmed) != 0 || st.SummariesTrimmed != 0 || st.AmbiguousDropped != 1 || st.Runes != 0 {
		t.Fatalf("ambiguous summary trim/drop wrong: entries=%+v stats=%+v", trimmed, st)
	}
	_ = baseCfg.InjectBudgetChars
}

func TestResourceInjectPerson_AppendBudgetTrace(t *testing.T) {
	items := []ctxflow.TraceItem{personTraceDroppedItem("p1", "常勇")}
	stats := personBudgetStats{Cards: 1, Runes: 100, Budget: 10, CardsDropped: 1, DroppedTraceItems: items}
	// existing person provider gets appended.
	rr := &ctxflow.RetrieveResult{Trace: &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{
		{Name: "event", Items: []ctxflow.TraceItem{{ID: "e1"}}},
		{Name: retrieval.PersonSourceName, Items: []ctxflow.TraceItem{{ID: "old"}}},
	}}}
	appendPersonBudgetTrace(rr, "c1", stats)
	if len(rr.Trace.Providers) != 2 || len(rr.Trace.Providers[1].Items) != 2 ||
		rr.Trace.Providers[1].Items[0].ID != "old" || rr.Trace.Providers[1].Items[1].ID != "p1" {
		t.Fatalf("trace append existing provider wrong: %+v", rr.Trace.Providers)
	}
	// missing person provider gets new one.
	rr2 := &ctxflow.RetrieveResult{Trace: &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{{Name: "event"}}}}
	appendPersonBudgetTrace(rr2, "c1", stats)
	if len(rr2.Trace.Providers) != 2 || rr2.Trace.Providers[1].Name != retrieval.PersonSourceName ||
		rr2.Trace.Providers[1].Type != "search" || len(rr2.Trace.Providers[1].Items) != 1 {
		t.Fatalf("trace append new provider wrong: %+v", rr2.Trace.Providers)
	}
	// nil rr / nil trace / stats without dropped items do not panic.
	appendPersonBudgetTrace(nil, "c1", stats)
	appendPersonBudgetTrace(&ctxflow.RetrieveResult{}, "c1", stats)
	rr3 := &ctxflow.RetrieveResult{Trace: &ctxflow.RetrieveTrace{}}
	appendPersonBudgetTrace(rr3, "c1", personBudgetStats{FactsDropped: 1, SummariesTrimmed: 1})
	if len(rr3.Trace.Providers) != 0 {
		t.Fatalf("no dropped trace items should not create provider: %+v", rr3.Trace.Providers)
	}
	appendPersonBudgetTrace(rr3, "c1", personBudgetStats{})
}

func TestBuildResourceInject_PersonOnlyAndMixed(t *testing.T) {
	cfg := config.DefaultPersonConfig()
	o := &Orchestrator{personCfg: cfg}
	updated := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	pkt := func(id, name, via string, facts ...retrieval.PersonFactBrief) retrieval.ContextPacket {
		return retrieval.ContextPacket{
			ID: id, Type: ctxflow.TypePerson,
			Meta: retrieval.PersonMeta{
				PersonID: id, Name: name, Circle: "家人", Relation: "弟弟", Summary: "常勇的摘要",
				UpdatedAt: updated, AmbiguousVia: via, Facts: facts,
			},
		}
	}
	req := &RunRequest{UserID: "u1", ConversationID: "c1"}
	rr := &ctxflow.RetrieveResult{Packets: map[string][]retrieval.ContextPacket{
		ctxflow.TypePerson: {pkt("p1", "常勇", "", retrieval.PersonFactBrief{SaidAt: updated, Topic: "家庭", Quote: "常勇是弟弟"})},
	}}
	inj := o.buildResourceInject(context.Background(), req, rr)
	if inj == nil || len(inj.Entries) != 1 || inj.Entries[0].Kind != ctxresource.KindPerson || inj.V != ctxresource.SchemaVersion {
		t.Fatalf("person-only inject wrong: %+v", inj)
	}
	pe := inj.Entries[0]
	if pe.Person == nil || pe.Person.ID != "p1" || pe.Person.Name != "常勇" || pe.Person.UpdatedAt != "2026-12-27T08:00:00.000Z" ||
		len(pe.PersonFacts) != 1 || pe.PersonFacts[0].Quote != "常勇是弟弟" {
		t.Fatalf("person entry wrong: %+v", pe)
	}
	rendered := ctxresource.RenderInject(inj, ctxresource.DefaultRenderLimits())
	if !strings.Contains(rendered, "- p:p1 常勇[家人] 弟弟: 常勇的摘要") || !strings.Contains(rendered, "  - 2026-12-27 · 家庭: 常勇是弟弟") {
		t.Errorf("person rendering wrong:\n%s", rendered)
	}

	// duplicate person ids normalized/deduped (first survives).
	rrDup := &ctxflow.RetrieveResult{Packets: map[string][]retrieval.ContextPacket{
		ctxflow.TypePerson: {pkt("p1", "常勇", ""), pkt("p1", "常勇二", "")},
	}}
	inj = o.buildResourceInject(context.Background(), req, rrDup)
	if inj == nil || len(inj.Entries) != 1 || inj.Entries[0].Person.Name != "常勇" {
		t.Fatalf("duplicate person packets should dedupe: %+v", inj)
	}

	// ambiguous entry compact rendering (no facts/summary).
	rrAmb := &ctxflow.RetrieveResult{Packets: map[string][]retrieval.ContextPacket{
		ctxflow.TypePerson: {pkt("p2", "小吴", "吴", retrieval.PersonFactBrief{SaidAt: updated, Topic: "t", Quote: "q"})},
	}}
	inj = o.buildResourceInject(context.Background(), req, rrAmb)
	if inj == nil || len(inj.Entries) != 1 || inj.Entries[0].Person.AmbiguousVia != "吴" || len(inj.Entries[0].PersonFacts) != 0 {
		t.Fatalf("ambiguous inject wrong: %+v", inj)
	}
	rendered = ctxresource.RenderInject(inj, ctxresource.DefaultRenderLimits())
	if !strings.Contains(rendered, "- p:p2 小吴[家人] 弟弟 ambiguous_via=吴") || strings.Contains(rendered, "常勇的摘要") || strings.Contains(rendered, "  - ") {
		t.Errorf("ambiguous compact render wrong:\n%s", rendered)
	}

	// mixed event + memory + person keeps order and normalizes.
	rrMix := &ctxflow.RetrieveResult{
		Packets: map[string][]retrieval.ContextPacket{
			ctxflow.TypeEvent:  {layoutEventPacket("e1", "事件", "摘要", layoutMemory("m1", "记忆", updated))},
			ctxflow.TypeMemory: {{ID: "m2", Type: ctxflow.TypeMemory, Text: "x", Meta: retrieval.EntityMeta{Content: "自由记忆", Topic: "生活"}}},
			ctxflow.TypePerson: {pkt("p1", "常勇", "")},
		},
		Trace: &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{{Name: retrieval.EventSourceName}}},
	}
	inj = o.buildResourceInject(context.Background(), req, rrMix)
	if inj == nil || len(inj.Entries) != 3 || inj.Entries[0].Kind != ctxresource.KindEvent ||
		inj.Entries[1].Kind != ctxresource.KindMemory || inj.Entries[2].Kind != ctxresource.KindPerson {
		t.Fatalf("mixed inject wrong: %+v", inj)
	}

	// custom truncation limits applied in write path.
	cfgCut := config.PersonConfig{SummaryMaxRunes: 4, FactQuoteMaxChars: 3}.Effective()
	oC := &Orchestrator{personCfg: cfgCut}
	rrCut := &ctxflow.RetrieveResult{Packets: map[string][]retrieval.ContextPacket{
		ctxflow.TypePerson: {pkt("p1", "常勇", "", retrieval.PersonFactBrief{SaidAt: updated, Topic: "家庭", Quote: "常勇是弟弟"})},
	}}
	inj = oC.buildResourceInject(context.Background(), req, rrCut)
	if inj == nil || inj.Entries[0].Person.Summary != "常勇的摘" || inj.Entries[0].PersonFacts[0].Quote != "常勇是" {
		t.Fatalf("write-path truncation wrong: %+v", inj)
	}
}

func TestBuildResourceInject_PersonSnapshotDedup(t *testing.T) {
	o := &Orchestrator{personCfg: config.DefaultPersonConfig()}
	cur := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	pkt := retrieval.ContextPacket{
		ID: "p1", Type: ctxflow.TypePerson,
		Meta: retrieval.PersonMeta{PersonID: "p1", Name: "常勇", Summary: "摘要", UpdatedAt: cur},
	}
	reqWith := func(snap *ctxresource.Snapshot) *RunRequest {
		return &RunRequest{UserID: "u1", ConversationID: "c1", DefaultResourceSnapshot: snap}
	}
	// equal UpdatedAt -> filtered, even when snapshot has only People (no events).
	injj := o.buildResourceInject(context.Background(), reqWith(&ctxresource.Snapshot{V: 1, People: []ctxresource.Person{{ID: "p1", Name: "常勇", UpdatedAt: "2026-12-27T08:00:00.000Z"}}}),
		&ctxflow.RetrieveResult{Packets: map[string][]retrieval.ContextPacket{ctxflow.TypePerson: {pkt}}})
	if injj != nil {
		t.Fatalf("equal updated_at should be filtered: %+v", injj)
	}
	// snapshot newer -> filtered.
	injj = o.buildResourceInject(context.Background(), reqWith(&ctxresource.Snapshot{V: 1, People: []ctxresource.Person{{ID: "p1", UpdatedAt: "2026-12-27T09:00:00.000Z"}}}),
		&ctxflow.RetrieveResult{Packets: map[string][]retrieval.ContextPacket{ctxflow.TypePerson: {pkt}}})
	if injj != nil {
		t.Fatalf("newer snapshot should filter inject: %+v", injj)
	}
	// snapshot older -> kept (card updated after compaction).
	injj = o.buildResourceInject(context.Background(), reqWith(&ctxresource.Snapshot{V: 1, People: []ctxresource.Person{{ID: "p1", UpdatedAt: "2026-12-27T07:00:00.000Z"}}}),
		&ctxflow.RetrieveResult{Packets: map[string][]retrieval.ContextPacket{ctxflow.TypePerson: {pkt}}})
	if injj == nil || len(injj.Entries) != 1 {
		t.Fatalf("older snapshot should keep inject: %+v", injj)
	}
	// empty/invalid snapshot updated_at -> keep inject (no fatal) and Warn.
	for _, bad := range []string{"", "not-a-time"} {
		injj = o.buildResourceInject(context.Background(), reqWith(&ctxresource.Snapshot{V: 1, People: []ctxresource.Person{{ID: "p1", UpdatedAt: bad}}}),
			&ctxflow.RetrieveResult{Packets: map[string][]retrieval.ContextPacket{ctxflow.TypePerson: {pkt}}})
		if injj == nil || len(injj.Entries) != 1 {
			t.Fatalf("bad snapshot time %q must keep inject: %+v", bad, injj)
		}
	}
	// mixed memory + snapshot-deduped person: memory survives.
	rrMix := &ctxflow.RetrieveResult{Packets: map[string][]retrieval.ContextPacket{
		ctxflow.TypeMemory: {{ID: "m1", Type: ctxflow.TypeMemory, Text: "x", Meta: retrieval.EntityMeta{Content: "记忆", Topic: "生活"}}},
		ctxflow.TypePerson: {pkt},
	}}
	injj = o.buildResourceInject(context.Background(), reqWith(&ctxresource.Snapshot{V: 1, People: []ctxresource.Person{{ID: "p1", UpdatedAt: "2026-12-27T08:00:00.000Z"}}}), rrMix)
	if injj == nil || len(injj.Entries) != 1 || injj.Entries[0].Kind != ctxresource.KindMemory {
		t.Fatalf("memory should survive person dedupe: %+v", injj)
	}
}

func TestFilterInjectAgainstSnapshot_PersonEdges(t *testing.T) {
	cur := "2026-12-27T08:00:00.000Z"
	snap := &ctxresource.Snapshot{V: 1, People: []ctxresource.Person{{ID: "p1", UpdatedAt: cur}}}
	if got := filterInjectAgainstSnapshot(nil, snap); got != nil {
		t.Fatalf("nil inject should stay nil: %+v", got)
	}
	src := &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{
		{Kind: ctxresource.KindPerson, Person: nil},
		{Kind: ctxresource.KindPerson, Person: &ctxresource.Person{ID: "p-other", UpdatedAt: cur}},
		{Kind: ctxresource.KindPerson, Person: &ctxresource.Person{ID: "p2", UpdatedAt: cur}},
	}}
	got := filterInjectAgainstSnapshot(src, snap)
	if got == nil || len(got.Entries) != 3 || got.V != 1 {
		t.Fatalf("unrelated/nil person entries should be kept: %+v", got)
	}
	// same id: bad current time keeps; both bad kept; newer snapshot filters.
	bad := &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{
		{Kind: ctxresource.KindPerson, Person: &ctxresource.Person{ID: "p1", UpdatedAt: ""}},
		{Kind: ctxresource.KindPerson, Person: &ctxresource.Person{ID: "p1", UpdatedAt: "bad"}},
		{Kind: ctxresource.KindPerson, Person: &ctxresource.Person{ID: "p1", UpdatedAt: "2026-12-27T07:00:00.000Z"}},
	}}
	warnSnap := &ctxresource.Snapshot{V: 1, People: []ctxresource.Person{{ID: "p1", UpdatedAt: "bad"}}}
	got = filterInjectAgainstSnapshot(bad, warnSnap)
	if got == nil || len(got.Entries) != 3 {
		t.Fatalf("bad times should keep entries: %+v", got)
	}
	// snapshot newer filters only newer/equal; older current kept.
	mixed := &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{
		{Kind: ctxresource.KindPerson, Person: &ctxresource.Person{ID: "p1", UpdatedAt: "2026-12-27T09:00:00.000Z"}},
		{Kind: ctxresource.KindPerson, Person: &ctxresource.Person{ID: "p1", UpdatedAt: "2026-12-27T08:00:00.000Z"}},
	}}
	got = filterInjectAgainstSnapshot(mixed, snap)
	if got == nil || len(got.Entries) != 1 || got.Entries[0].Person.UpdatedAt != "2026-12-27T09:00:00.000Z" {
		t.Fatalf("mixed snapshot dedupe wrong: %+v", got)
	}
	// all filtered -> nil.
	only := &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{{Kind: ctxresource.KindPerson, Person: &ctxresource.Person{ID: "p1", UpdatedAt: cur}}}}
	if got := filterInjectAgainstSnapshot(only, snap); got != nil {
		t.Fatalf("all filtered should be nil: %+v", got)
	}
	// empty entries / nil snapshot pass through.
	if got := filterInjectAgainstSnapshot(&ctxresource.Inject{V: 1}, snap); got == nil || len(got.Entries) != 0 {
		t.Fatalf("empty inject pass-through wrong: %+v", got)
	}
	if got := filterInjectAgainstSnapshot(mixed, nil); got != mixed {
		t.Fatalf("nil snapshot should pass through: %+v", got)
	}
}

func TestBuildResourceInject_PersonBudgetIntegration(t *testing.T) {
	limitsBase := config.PersonConfig{SummaryMinChars: 5, SummaryMaxRunes: 100, FactQuoteMaxChars: 100}.Effective()
	updated := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)
	pkt1 := retrieval.ContextPacket{ID: "p1", Type: ctxflow.TypePerson, Meta: retrieval.PersonMeta{
		PersonID: "p1", Name: "常勇", Summary: "一二三四五六七八九十的摘要",
		UpdatedAt: updated, Facts: []retrieval.PersonFactBrief{
			{SaidAt: updated, Topic: "家庭", Quote: "最新事实一"},
			{SaidAt: updated.Add(-time.Hour), Topic: "家庭", Quote: "较旧事实二"},
		},
	}}
	pkt2 := retrieval.ContextPacket{ID: "p2", Type: ctxflow.TypePerson, Meta: retrieval.PersonMeta{
		PersonID: "p2", Name: "乐乐", Summary: "乐乐的摘要", UpdatedAt: updated,
	}}

	// Compute rendered runes for entries produced by personEntriesFromPackets.
	pre := &Orchestrator{personCfg: limitsBase}
	entries1 := pre.personEntriesFromPackets([]retrieval.ContextPacket{pkt1})
	entriesBoth := pre.personEntriesFromPackets([]retrieval.ContextPacket{pkt1, pkt2})
	limits := ctxresource.RenderLimits{SummaryMaxRunes: limitsBase.SummaryMaxRunes, FactQuoteMaxChars: limitsBase.FactQuoteMaxChars}
	runesBoth := renderPersonEntriesRunes(entriesBoth, limits)
	runesOne := renderPersonEntriesRunes(entries1, limits)
	if runesBoth <= runesOne {
		t.Fatalf("test premise broken: both=%d one=%d", runesBoth, runesOne)
	}

	// Case 1: budget fits one minimal card -> second resolved card dropped; trace records drop.
	pktA := retrieval.ContextPacket{ID: "pa", Type: ctxflow.TypePerson, Meta: retrieval.PersonMeta{
		PersonID: "pa", Name: "常勇", UpdatedAt: updated,
	}}
	pktB := retrieval.ContextPacket{ID: "pb", Type: ctxflow.TypePerson, Meta: retrieval.PersonMeta{
		PersonID: "pb", Name: "乐乐", UpdatedAt: updated,
	}}
	entryA := pre.personEntriesFromPackets([]retrieval.ContextPacket{pktA})
	budgetOneCard := renderPersonEntriesRunes(entryA, limits)
	cfgDrop := limitsBase
	cfgDrop.InjectBudgetChars = budgetOneCard
	oDrop := &Orchestrator{personCfg: cfgDrop}
	rr := &ctxflow.RetrieveResult{
		Packets: map[string][]retrieval.ContextPacket{ctxflow.TypePerson: {pktA, pktB}},
		Trace:   &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{{Name: retrieval.PersonSourceName}}},
	}
	inj := oDrop.buildResourceInject(context.Background(), &RunRequest{UserID: "u1", ConversationID: "c1"}, rr)
	if inj == nil || len(inj.Entries) != 1 || inj.Entries[0].Person.ID != "pa" {
		t.Fatalf("budget drop wrong: %+v", inj)
	}
	if len(rr.Trace.Providers) != 1 || len(rr.Trace.Providers[0].Items) == 0 ||
		rr.Trace.Providers[0].Items[0].DiscardReason != "person_budget_dropped" || rr.Trace.Providers[0].Items[0].ID != "pb" {
		t.Fatalf("budget drop trace wrong: %+v", rr.Trace.Providers)
	}

	// Case 2: same number of cards, internal facts/summary trimmed (position refill branch) with non-person preserved.
	// Budget = render runes of p1 after trimming facts to 0 and summary trimmed? Easier use one person with 2 facts
	// and budget = runes of that person with 1 fact (facts trimmed, card count unchanged).
	oneFactEntry := pre.personEntriesFromPackets([]retrieval.ContextPacket{{ID: "p1", Type: ctxflow.TypePerson, Meta: retrieval.PersonMeta{
		PersonID: "p1", Name: "常勇", Summary: "一二三四五六七八九十的摘要", UpdatedAt: updated,
		Facts: pkt1.Meta.(retrieval.PersonMeta).Facts[:1],
	}}})
	runesOneFact := renderPersonEntriesRunes(oneFactEntry, limits)
	cfgTrim := limitsBase
	cfgTrim.InjectBudgetChars = runesOneFact
	oTrim := &Orchestrator{personCfg: cfgTrim}
	rrTrim := &ctxflow.RetrieveResult{
		Packets: map[string][]retrieval.ContextPacket{
			ctxflow.TypeMemory: {{ID: "m1", Type: ctxflow.TypeMemory, Text: "x", Meta: retrieval.EntityMeta{Content: "记忆", Topic: "生活"}}},
			ctxflow.TypePerson: {pkt1},
		},
		Trace: &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{{Name: retrieval.EventSourceName}}},
	}
	inj = oTrim.buildResourceInject(context.Background(), &RunRequest{UserID: "u1", ConversationID: "c1"}, rrTrim)
	if inj == nil || len(inj.Entries) != 2 || inj.Entries[0].Kind != ctxresource.KindMemory ||
		inj.Entries[1].Kind != ctxresource.KindPerson || len(inj.Entries[1].PersonFacts) != 1 ||
		inj.Entries[1].PersonFacts[0].Quote != "最新事实一" {
		t.Fatalf("same-length internal trim wrong: %+v", inj)
	}
	if len(rrTrim.Trace.Providers) != 1 || rrTrim.Trace.Providers[0].Name != retrieval.EventSourceName {
		t.Fatalf("fact-only trim should not add dropped trace items: %+v", rrTrim.Trace.Providers)
	}

	// Case 3: non-person entries are not subject to person budget; only person survives even when budget tiny if fits.
	cfgTiny := limitsBase
	cfgTiny.InjectBudgetChars = 1
	oTiny := &Orchestrator{personCfg: cfgTiny}
	rrTiny := &ctxflow.RetrieveResult{
		Packets: map[string][]retrieval.ContextPacket{
			ctxflow.TypeMemory: {{ID: "m1", Type: ctxflow.TypeMemory, Text: "x", Meta: retrieval.EntityMeta{Content: "记忆", Topic: "生活"}}},
			ctxflow.TypePerson: {pkt1},
		},
	}
	inj = oTiny.buildResourceInject(context.Background(), &RunRequest{UserID: "u1", ConversationID: "c1"}, rrTiny)
	if inj == nil || len(inj.Entries) != 1 || inj.Entries[0].Kind != ctxresource.KindMemory {
		t.Fatalf("tiny budget should drop person only, keep memory: %+v", inj)
	}
	rrOnlyPerson := &ctxflow.RetrieveResult{Packets: map[string][]retrieval.ContextPacket{ctxflow.TypePerson: {pkt1}}}
	if inj := oTiny.buildResourceInject(context.Background(), &RunRequest{UserID: "u1", ConversationID: "c1"}, rrOnlyPerson); inj != nil {
		t.Fatalf("all persons dropped leaves nil inject: %+v", inj)
	}

	// Case 4: ambiguous candidate budget drop records trace.
	ambPkt := retrieval.ContextPacket{ID: "p3", Type: ctxflow.TypePerson, Meta: retrieval.PersonMeta{
		PersonID: "p3", Name: "小吴", AmbiguousVia: "吴", UpdatedAt: updated,
	}}
	rrAmbDrop := &ctxflow.RetrieveResult{
		Packets: map[string][]retrieval.ContextPacket{ctxflow.TypePerson: {ambPkt}},
		Trace:   &ctxflow.RetrieveTrace{Providers: []ctxflow.ProviderTrace{{Name: retrieval.EventSourceName}}},
	}
	if inj := oTiny.buildResourceInject(context.Background(), &RunRequest{UserID: "u1", ConversationID: "c1"}, rrAmbDrop); inj != nil {
		t.Fatalf("tiny budget ambiguous should drop: %+v", inj)
	}
	if len(rrAmbDrop.Trace.Providers) != 2 || rrAmbDrop.Trace.Providers[1].Name != retrieval.PersonSourceName ||
		len(rrAmbDrop.Trace.Providers[1].Items) != 1 || rrAmbDrop.Trace.Providers[1].Items[0].ID != "p3" {
		t.Fatalf("ambiguous drop trace wrong: %+v", rrAmbDrop.Trace.Providers)
	}
}
