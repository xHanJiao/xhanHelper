package ctxflow

import (
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/model"
)

// —— ParseResourceZone ——

const samplePrevXML = `<memories description="记忆">
  <memory id="m1" topic="健身" score="0.8123">每天早上跑步五公里</memory>
  <memory id="m2">喜欢喝茶</memory>
</memories>
<notes description="笔记">
  <note id="n1" topic="工作" score="0.9">待办：周报、季度评审</note>
</notes>
<summaries description="摘要">
  <summary id="s1" created_at="2026-07-24 17:27" cover_from="a1" cover_to="a2" parent="p0" topics="t1,t2" score="1">用户去了大理</summary>
</summaries>
<current_datetime>2026年8月15日</current_datetime>
<user_query>原文</user_query>`

func TestParseResourceZone_ExtractsResourceBlocks(t *testing.T) {
	pkts := ParseResourceZone(samplePrevXML)
	// summary 为 sticky 块，解析时忽略；只提取可裁剪资源（2 mem + 1 note）
	if len(pkts) != 3 {
		t.Fatalf("expected 3 packets (2 mem + 1 note, summary ignored), got %d", len(pkts))
	}
	// memory
	if pkts[0].ID != "m1" || pkts[0].Type != TypeMemory {
		t.Errorf("pkt0: %s/%s", pkts[0].Type, pkts[0].ID)
	}
	if em, ok := pkts[0].Meta.(retrieval.EntityMeta); !ok || em.Topic != "健身" || em.Content != "每天早上跑步五公里" {
		t.Errorf("memory meta wrong: %+v", pkts[0].Meta)
	}
	for _, p := range pkts {
		if p.Type == TypeSummary || p.Type == TypeProfile {
			t.Errorf("sticky type %s must not be parsed from previous XMLContext", p.Type)
		}
	}
}

func TestParseResourceZone_EmptyAndInvalid(t *testing.T) {
	if ParseResourceZone("") != nil {
		t.Error("empty xml should return nil")
	}
	if ParseResourceZone("<broken>") != nil {
		t.Error("invalid xml should return nil")
	}
	// 旧 XML：memory/note 无 id → 内容级 key 可用
	pkts := ParseResourceZone(`<memories><memory topic="a">内容</memory></memories>`)
	if len(pkts) != 1 || pkts[0].ID != "" {
		t.Errorf("old xml memory should parse without id: %+v", pkts)
	}
}

func TestParseResourceZone_IgnoresNonResourceBlocks(t *testing.T) {
	pkts := ParseResourceZone(`<history><round><message role="user">hi</message></round></history><user_query>q</user_query><current_datetime>t</current_datetime>`)
	if len(pkts) != 0 {
		t.Errorf("history/user_query/datetime should not enter resource zone, got %d", len(pkts))
	}
}

// —— MergeResourceZone ——

func TestMergeResourceZone_DedupByID(t *testing.T) {
	prev := []retrieval.ContextPacket{
		{ID: "m1", Type: TypeMemory, Text: "旧内容"},
		{ID: "n1", Type: TypeNote, Text: "笔记1"},
	}
	fresh := []retrieval.ContextPacket{
		{ID: "m1", Type: TypeMemory, Text: "新内容"}, // 同 ID 替换
		{ID: "m2", Type: TypeMemory, Text: "新记忆"},
	}
	out := MergeResourceZone(prev, fresh, DefaultZoneQuotas())
	if len(out) != 3 {
		t.Fatalf("expected 3, got %d: %v", len(out), out)
	}
	// m1 被替换为 fresh 版本（保留原位置：第一个）
	if out[0].ID != "m1" || out[0].Text != "新内容" {
		t.Errorf("m1 should be replaced in place: %+v", out[0])
	}
}

func TestMergeResourceZone_DedupByContentForOldXML(t *testing.T) {
	// 旧 XML memory 无 id → topic+content 匹配去重
	prev := []retrieval.ContextPacket{
		{Type: TypeMemory, Meta: retrieval.EntityMeta{Content: "跑步五公里", Topic: "健身"}},
	}
	fresh := []retrieval.ContextPacket{
		{ID: "m-x", Type: TypeMemory, Meta: retrieval.EntityMeta{Content: "跑步五公里", Topic: "健身"}},
	}
	out := MergeResourceZone(prev, fresh, DefaultZoneQuotas())
	if len(out) != 1 {
		t.Fatalf("expected 1 (content dedup), got %d", len(out))
	}
	if out[0].ID != "m-x" {
		t.Errorf("fresh version should win: %+v", out[0])
	}
}

func TestMergeResourceZone_QuotaTrimsOldest(t *testing.T) {
	q := DefaultZoneQuotas()
	q.Note = 2
	prev := []retrieval.ContextPacket{
		{ID: "n1", Type: TypeNote, Text: "n1"},
		{ID: "n2", Type: TypeNote, Text: "n2"},
	}
	fresh := []retrieval.ContextPacket{
		{ID: "n3", Type: TypeNote, Text: "n3"},
	}
	out := MergeResourceZone(prev, fresh, q)
	if len(out) != 2 {
		t.Fatalf("quota 2 should keep 2, got %d", len(out))
	}
	if out[0].ID != "n2" || out[1].ID != "n3" {
		t.Errorf("oldest should be trimmed, keep newest: %v", out)
	}
}

func TestMergeResourceZone_TypeGroupedOrder(t *testing.T) {
	prev := []retrieval.ContextPacket{
		{ID: "m1", Type: TypeMemory, Text: "m1"},
	}
	fresh := []retrieval.ContextPacket{
		{ID: "s1", Type: TypeSummary, Text: "s1"}, // sticky：不进 merge
		{ID: "n1", Type: TypeNote, Text: "n1"},
		{ID: "r1", Type: TypeRecent, Text: "r1"},
	}
	out := MergeResourceZone(prev, fresh, DefaultZoneQuotas())
	// zoneTypeOrder: recent, memory, note（summary 为 sticky 被忽略）
	var types []string
	for _, p := range out {
		types = append(types, p.Type)
	}
	got := strings.Join(types, ",")
	if got != "recent,memory,note" {
		t.Errorf("expected recent,memory,note got %s", got)
	}
}

func TestMergeResourceZone_ReplaceCleansOldContentKey(t *testing.T) {
	// 回归：同 ID 更新内容后，残留的旧内容 key 不得把"同内容不同 ID"的新资源误定位替换
	prev := []retrieval.ContextPacket{
		{ID: "m1", Type: TypeMemory, Text: "旧内容X"},
	}
	fresh := []retrieval.ContextPacket{
		{ID: "m1", Type: TypeMemory, Text: "新内容Y"}, // 同 ID 更新
		{ID: "m2", Type: TypeMemory, Text: "旧内容X"}, // 内容恰等于旧版 X（不同 ID）
	}
	out := MergeResourceZone(prev, fresh, DefaultZoneQuotas())
	if len(out) != 2 {
		t.Fatalf("expected 2 (m1-updated + m2), got %d: %v", len(out), out)
	}
	if out[0].ID != "m1" || out[0].Text != "新内容Y" {
		t.Errorf("m1 updated version should be kept in place: %+v", out[0])
	}
	if out[1].ID != "m2" {
		t.Errorf("m2 (same content as old m1) should be appended, got: %+v", out[1])
	}
}

func TestMergeResourceZone_IgnoresNonZoneTypes(t *testing.T) {
	prev := []retrieval.ContextPacket{{ID: "h1", Type: TypeHistory, Text: "h"}}
	fresh := []retrieval.ContextPacket{{ID: "d1", Type: TypeCurrentDatetime, Text: "d"}}
	out := MergeResourceZone(prev, fresh, DefaultZoneQuotas())
	if len(out) != 0 {
		t.Errorf("history/datetime should not enter zone: %v", out)
	}
}

// —— BudgetResourceZone ——

func TestBudgetResourceZone_TrimsOldestByPriority(t *testing.T) {
	// 3 条 note（大内容）+ 1 条 summary，预算只够 1 条 note + summary
	pkts := []retrieval.ContextPacket{
		{ID: "n1", Type: TypeNote, Text: strings.Repeat("a", 800)},
		{ID: "n2", Type: TypeNote, Text: strings.Repeat("b", 800)},
		{ID: "n3", Type: TypeNote, Text: strings.Repeat("c", 800)},
		{ID: "s1", Type: TypeSummary, Text: strings.Repeat("d", 800)},
	}
	out := BudgetResourceZone(pkts, ZoneBudgets{Note: 3000, Summary: 800, Memory: 600, Profile: 1600}, 2500)
	if len(out) > 2 {
		t.Fatalf("budget 2500 should trim to <=2 items, got %d", len(out))
	}
	// 优先级：memory > note > theme > summary → summary 保留
	for _, p := range out {
		if p.Type != TypeSummary && p.Type != TypeNote {
			t.Errorf("unexpected type %s in result", p.Type)
		}
	}
	// 预算按字符数（rune count，与实现口径一致）
	if len([]rune(FormatResourceZone(out))) > 2500 {
		t.Error("budget not respected")
	}
}

func TestBudgetResourceZone_UnderBudgetUntouched(t *testing.T) {
	pkts := []retrieval.ContextPacket{
		{ID: "n1", Type: TypeNote, Text: "short"},
	}
	out := BudgetResourceZone(pkts, ZoneBudgets{Note: 3000, Summary: 800, Memory: 600, Profile: 1600}, 100000)
	if len(out) != 1 {
		t.Errorf("should keep all when under budget: %d", len(out))
	}
}

// —— FormatResourceZone ——

func TestFormatResourceZone_PreservesOrder(t *testing.T) {
	pkts := []retrieval.ContextPacket{
		{ID: "s1", Type: TypeSummary, Text: "摘要", Meta: retrieval.SummaryMeta{SummaryID: "s1", SummaryText: "摘要"}},
		{ID: "m1", Type: TypeMemory, Text: "记忆", Meta: retrieval.EntityMeta{Content: "记忆"}},
	}
	xml := FormatResourceZone(pkts)
	// 顺序：summaries 块在 memories 块前
	si := strings.Index(xml, "<summaries")
	mi := strings.Index(xml, "<memories")
	if si < 0 || mi < 0 || si > mi {
		t.Errorf("order wrong: summaries idx=%d memories idx=%d\n%s", si, mi, xml)
	}
	// round-trip：summary 为 sticky 不从上一条携带，解析只还原可裁剪的 memory
	reparsed := ParseResourceZone(xml)
	if len(reparsed) != 1 || reparsed[0].Type != TypeMemory || reparsed[0].ID != "m1" {
		t.Fatalf("round-trip should keep memory and ignore sticky summary, got %+v", reparsed)
	}
}

// —— 分组编码 ——

func TestFormatResourceZone_GroupsByType(t *testing.T) {
	pkts := []retrieval.ContextPacket{
		{ID: "n1", Type: TypeNote, Text: "n1", Meta: retrieval.EntityMeta{Content: "n1"}},
		{ID: "n2", Type: TypeNote, Text: "n2", Meta: retrieval.EntityMeta{Content: "n2"}},
		{ID: "m1", Type: TypeMemory, Text: "m1", Meta: retrieval.EntityMeta{Content: "m1"}},
	}
	xml := FormatResourceZone(pkts)
	// 同类型只出现一个块
	if c := strings.Count(xml, "<notes"); c != 1 {
		t.Errorf("expected 1 <notes> block, got %d\n%s", c, xml)
	}
	if c := strings.Count(xml, "<memories"); c != 1 {
		t.Errorf("expected 1 <memories> block, got %d", c)
	}
	// notes 块内两条
	if c := strings.Count(xml, "<note "); c != 2 {
		t.Errorf("expected 2 <note> items in one block, got %d", c)
	}
}

// —— per-type 预算 ——

func TestBudgetResourceZone_PerTypeIndependent(t *testing.T) {
	// notes 超预算（4 条 × 800 字 = 3200 > note 预算 3000）→ 只砍 note 最旧，summary 不受影响
	long := strings.Repeat("x", 800)
	pkts := []retrieval.ContextPacket{
		{ID: "n1", Type: TypeNote, Text: long, Meta: retrieval.EntityMeta{Content: long}},
		{ID: "n2", Type: TypeNote, Text: long, Meta: retrieval.EntityMeta{Content: long}},
		{ID: "n3", Type: TypeNote, Text: long, Meta: retrieval.EntityMeta{Content: long}},
		{ID: "n4", Type: TypeNote, Text: long, Meta: retrieval.EntityMeta{Content: long}},
		{ID: "s1", Type: TypeSummary, Text: strings.Repeat("y", 200), Meta: retrieval.SummaryMeta{SummaryID: "s1", SummaryText: strings.Repeat("y", 200)}},
	}
	out := BudgetResourceZone(pkts, ZoneBudgets{Note: 3000, Summary: 800, Memory: 600, Profile: 1600}, 100000)
	// note 砍到 3 条（3×800+开销 ≈ 2.6k ≤ 3000；4 条 ≈ 3.4k > 3000），summary 保留
	nNotes, nSummary := 0, 0
	for _, p := range out {
		switch p.Type {
		case TypeNote:
			nNotes++
		case TypeSummary:
			nSummary++
		}
	}
	if nNotes != 3 {
		t.Errorf("expected 3 notes after per-type budget (3000/800字), got %d", nNotes)
	}
	if nSummary != 1 {
		t.Errorf("summary should be untouched by note overflow, got %d", nSummary)
	}
	// 最旧（n1）被砍
	for _, p := range out {
		if p.Type == TypeNote && p.ID == "n1" {
			t.Error("oldest note n1 should be trimmed")
		}
	}
}

// —— sticky（profile/summary）不进 merge/parse/预算 ——

func TestMergeResourceZone_IgnoresStickyTypes(t *testing.T) {
	prev := []retrieval.ContextPacket{
		{ID: "职业领域", Type: TypeProfile, Meta: retrieval.ProfileMeta{Key: "职业领域", Value: "旧值"}},
		{ID: "s1", Type: TypeSummary, Text: "旧摘要"},
		{ID: "m1", Type: TypeMemory, Text: "记忆"},
	}
	fresh := []retrieval.ContextPacket{
		{ID: "职业领域", Type: TypeProfile, Meta: retrieval.ProfileMeta{Key: "职业领域", Value: "新值"}},
		{ID: "s2", Type: TypeSummary, Text: "新摘要"},
		{ID: "n1", Type: TypeNote, Text: "笔记"},
	}
	out := MergeResourceZone(prev, fresh, DefaultZoneQuotas())
	if len(out) != 2 {
		t.Fatalf("expected only trimmable memory+note, got %+v", out)
	}
	for _, p := range out {
		if p.Type == TypeProfile || p.Type == TypeSummary {
			t.Errorf("sticky type %s must not enter MergeResourceZone: %+v", p.Type, p)
		}
	}
}

func TestParseResourceZone_IgnoresProfileAndSummary(t *testing.T) {
	xml := `<profile description="画像"><field key="性别" source="explicit">男</field></profile>` +
		`<summaries description="摘要"><summary id="s1">用户去了大理</summary></summaries>` +
		`<memories><memory id="m1">记忆</memory></memories>`
	pkts := ParseResourceZone(xml)
	if len(pkts) != 1 || pkts[0].Type != TypeMemory || pkts[0].ID != "m1" {
		t.Fatalf("profile/summary must be ignored, only memory parsed: %+v", pkts)
	}
}

func TestBudgetResourceZone_StickyNotTrimmed(t *testing.T) {
	// sticky 块（profile/summary）不参与任何裁剪：预算再小也完整保留，只裁 memory/event
	big := strings.Repeat("z", 500)
	profilePkts := []retrieval.ContextPacket{
		ProfilePacket("p1", big, makeTime(2026, 8, 1)),
		ProfilePacket("p2", big, makeTime(2026, 8, 1)),
	}
	summaryPkts := []retrieval.ContextPacket{
		{ID: "s1", Type: TypeSummary, Text: big, Meta: retrieval.SummaryMeta{SummaryID: "s1", SummaryText: big}},
	}
	memPkts := []retrieval.ContextPacket{
		{ID: "m1", Type: TypeMemory, Text: big, Meta: retrieval.EntityMeta{Content: big}},
	}
	mixed := append(append(append([]retrieval.ContextPacket{}, profilePkts...), summaryPkts...), memPkts...)
	out := BudgetResourceZone(mixed, ZoneBudgets{Profile: 10, Summary: 10, Memory: 10}, 10)
	if !hasType(out, TypeProfile) || len(out) != len(profilePkts)+len(summaryPkts) {
		t.Fatalf("sticky profile/summary must survive tiny budget, got %+v", out)
	}
	if hasType(out, TypeMemory) {
		t.Errorf("trimmable memory should be dropped under tiny budget, got %+v", out)
	}
	// per-type 预算也不砍 sticky
	out = BudgetResourceZone(mixed, ZoneBudgets{Profile: 10, Summary: 10, Memory: 10}, 0)
	if !hasType(out, TypeProfile) || !hasType(out, TypeSummary) || hasType(out, TypeMemory) {
		t.Fatalf("per-type budget must not trim sticky: %+v", out)
	}
}

// —— recent 资源区段 ——

func TestRecentBlock_RoundtripAndCarry(t *testing.T) {
	// 构建 packets → Format → Parse 往返保真
	pkts := []retrieval.ContextPacket{
		RecentPacket("m1", time.Date(2026, 8, 18, 10, 0, 0, 0, time.UTC), "user", "记录一下今天买了咖啡"),
		RecentPacket("m2", time.Date(2026, 8, 18, 10, 0, 30, 0, time.UTC), "assistant", "好的，已记下"),
		RecentPacket("m3", time.Date(2026, 8, 18, 10, 5, 0, 0, time.UTC), "user", "把昨天的账也记上"),
	}
	xml := FormatResourceZone(pkts)
	if !strings.Contains(xml, "<recent") || !strings.Contains(xml, "记录一下今天买了咖啡") {
		t.Fatalf("recent 块未渲染:\n%s", xml)
	}
	parsed := ParseResourceZone(xml)
	if len(parsed) != 3 {
		t.Fatalf("expected 3 recent packets, got %d", len(parsed))
	}
	if parsed[0].Type != TypeRecent || parsed[0].ID != "m1" || parsed[0].Text != "记录一下今天买了咖啡" {
		t.Errorf("recent roundtrip wrong: %+v", parsed[0])
	}
	rm, ok := parsed[0].Meta.(retrieval.RecentMeta)
	if !ok || rm.Content != "记录一下今天买了咖啡" || rm.Role != "user" || rm.CreatedAt.IsZero() {
		t.Errorf("recent meta wrong: %+v", parsed[0].Meta)
	}
	if am, ok := parsed[1].Meta.(retrieval.RecentMeta); !ok || am.Role != "assistant" || am.Content != "好的，已记下" {
		t.Errorf("assistant recent meta wrong: %+v", parsed[1].Meta)
	}

	// 携带：窗口内下一条 merge(prev 含 recent, fresh 空) 应保留 recent（quota 豁免）
	carried := MergeResourceZone(parsed, nil, DefaultZoneQuotas())
	if len(carried) != 3 || carried[0].ID != "m1" {
		t.Fatalf("recent 应随窗口携带, got %+v", carried)
	}

	// 预算压力下不被优先砍（不在 budgetTypePriority）
	big := strings.Repeat("z", 500)
	underPressure := []retrieval.ContextPacket{
		{ID: "m1", Type: TypeMemory, Text: big, Meta: retrieval.EntityMeta{Content: big}},
		{ID: "m1", Type: TypeRecent, Text: "recent", Meta: retrieval.RecentMeta{Content: "recent"}},
	}
	out := BudgetResourceZone(underPressure, DefaultZoneBudgets(), 100)
	if !hasType(out, TypeRecent) {
		t.Error("recent 不应被总预算优先砍掉")
	}
}

// —— 事件块 ——

func eventPacket(id, title, mode string) retrieval.ContextPacket {
	return retrieval.ContextPacket{
		ID: id, Type: TypeEvent,
		Meta: retrieval.EventMeta{
			EventID: id, Title: title, Summary: title + "的现状",
			Mode: mode,
		},
	}
}

func TestMergeResourceZone_DropsPrevEvents(t *testing.T) {
	prev := []retrieval.ContextPacket{eventPacket("e1", "旧事件", retrieval.EventModeFull)}
	out := MergeResourceZone(prev, nil, DefaultZoneQuotas())
	if len(out) != 0 {
		t.Fatalf("prev events must not be carried by the zone, got %+v", out)
	}

	fresh := []retrieval.ContextPacket{eventPacket("e2", "新事件", retrieval.EventModeFull)}
	out = MergeResourceZone(prev, fresh, DefaultZoneQuotas())
	if len(out) != 1 || out[0].ID != "e2" {
		t.Fatalf("fresh events must be kept, got %+v", out)
	}
}

func TestBudgetResourceZone_TrimsEventFromTail(t *testing.T) {
	long := strings.Repeat("状", 100)
	pkts := []retrieval.ContextPacket{
		{ID: "e1", Type: TypeEvent, Meta: retrieval.EventMeta{EventID: "e1", Title: "第一", Summary: long, Mode: retrieval.EventModeFull, Pinned: true}},
		{ID: "e2", Type: TypeEvent, Meta: retrieval.EventMeta{EventID: "e2", Title: "第二", Summary: long, Mode: retrieval.EventModeSummary}},
		{ID: "e3", Type: TypeEvent, Meta: retrieval.EventMeta{EventID: "e3", Title: "第三", Summary: long, Mode: retrieval.EventModeIndex}},
	}
	one := []retrieval.ContextPacket{pkts[0]}
	budget := utf8.RuneCountInString(FormatResourceZone(one)) + 10

	out := BudgetResourceZone(pkts, ZoneBudgets{Event: budget}, 0)
	if len(out) == 0 || out[0].ID != "e1" || !out[0].Meta.(retrieval.EventMeta).Pinned {
		t.Fatalf("pinned event must survive, got %+v", out)
	}
	if len(out) == len(pkts) {
		t.Fatalf("event block should be trimmed, got %d", len(out))
	}
}

// summary 先降 index、index 再丢（不再先丢 index）。
func TestBudgetResourceZone_DemotesSummaryBeforeDroppingIndex(t *testing.T) {
	long := strings.Repeat("状", 100)
	pkts := []retrieval.ContextPacket{
		{ID: "e1", Type: TypeEvent, Meta: retrieval.EventMeta{EventID: "e1", Title: "第一", Summary: long, Mode: retrieval.EventModeSummary}},
		{ID: "e2", Type: TypeEvent, Meta: retrieval.EventMeta{EventID: "e2", Title: "第二", Summary: long, Mode: retrieval.EventModeIndex}},
	}
	summaryOnly := utf8.RuneCountInString(FormatResourceZone(pkts[:1]))
	budget := summaryOnly + 20 // 放不下两条，但放得下「e1 降级成 index + e2」

	out := BudgetResourceZone(pkts, ZoneBudgets{Event: budget}, 0)
	if len(out) != 2 {
		t.Fatalf("summary should be demoted, not dropped: %+v", out)
	}
	if meta := out[0].Meta.(retrieval.EventMeta); meta.Mode != retrieval.EventModeIndex {
		t.Fatalf("first event should be demoted to index, got %s", meta.Mode)
	}
}

func TestBudgetResourceZone_EventDroppedLast(t *testing.T) {
	eventPkts := []retrieval.ContextPacket{eventPacket("e1", "事件", retrieval.EventModeFull)}
	memPkts := []retrieval.ContextPacket{
		{ID: "m1", Type: TypeMemory, Meta: retrieval.EntityMeta{Content: "记忆一"}},
		{ID: "m2", Type: TypeMemory, Meta: retrieval.EntityMeta{Content: "记忆二"}},
	}
	merged := MergeResourceZone(nil, append(memPkts, eventPkts...), DefaultZoneQuotas())
	total := utf8.RuneCountInString(FormatResourceZone(eventPkts)) + 5

	out := BudgetResourceZone(merged, ZoneBudgets{Memory: 1000, Event: 12000}, total)
	for _, p := range out {
		if p.Type == TypeMemory {
			t.Fatalf("memory should be dropped before events, got %+v", out)
		}
	}
	if len(out) == 0 || out[0].Type != TypeEvent {
		t.Fatalf("event must survive the total budget, got %+v", out)
	}
}

func TestMergeResourceZone_KeepsSameTitleEvents(t *testing.T) {
	fresh := []retrieval.ContextPacket{
		{ID: "e1", Type: TypeEvent, Meta: retrieval.EventMeta{EventID: "e1", Title: "同名事件", Mode: retrieval.EventModeFull}},
		{ID: "e2", Type: TypeEvent, Meta: retrieval.EventMeta{EventID: "e2", Title: "同名事件", Mode: retrieval.EventModeFull}},
	}
	out := MergeResourceZone(nil, fresh, DefaultZoneQuotas())
	if len(out) != 2 {
		t.Fatalf("events with the same title must not be deduped by content, got %+v", out)
	}
}

func TestBudgetResourceZone_DemotesBeforeDropping(t *testing.T) {
	mems := make([]model.UserMemory, 20)
	for i := range mems {
		mems[i] = model.UserMemory{ID: "m" + string(rune('a'+i)), MemoryValue: strings.Repeat("记", 20)}
	}
	long := strings.Repeat("状", 100)
	full := func(id string) retrieval.ContextPacket {
		return retrieval.ContextPacket{ID: id, Type: TypeEvent, Meta: retrieval.EventMeta{
			EventID: id, Title: id, Summary: long, Mode: retrieval.EventModeFull, Memories: mems,
		}}
	}
	pkts := []retrieval.ContextPacket{full("e1"), full("e2")}
	summary := retrieval.ContextPacket{ID: "e2", Type: TypeEvent, Meta: retrieval.EventMeta{
		EventID: "e2", Title: "e2", Summary: long, Mode: retrieval.EventModeSummary,
	}}
	fullSize := utf8.RuneCountInString(FormatResourceZone(pkts[:1]))
	summarySize := utf8.RuneCountInString(FormatResourceZone([]retrieval.ContextPacket{summary}))
	budget := fullSize + summarySize + 20

	out := BudgetResourceZone(pkts, ZoneBudgets{Event: budget}, 0)
	if len(out) != 2 {
		t.Fatalf("second event should be demoted, not dropped: %+v", out)
	}
	meta := out[1].Meta.(retrieval.EventMeta)
	if meta.Mode != retrieval.EventModeIndex {
		t.Fatalf("second event should be demoted to index: %+v", meta)
	}
	if len(meta.Memories) != 0 {
		t.Fatalf("demoted event should drop memories, got %d", len(meta.Memories))
	}
}

func TestSortPacketsByType_EventModeOrder(t *testing.T) {
	pkts := []retrieval.ContextPacket{
		{ID: "e3", Type: TypeEvent, Score: 0.9, Meta: retrieval.EventMeta{EventID: "e3", Mode: retrieval.EventModeIndex}},
		{ID: "e1", Type: TypeEvent, Score: 0, Meta: retrieval.EventMeta{EventID: "e1", Mode: retrieval.EventModeFull}},
		{ID: "e2", Type: TypeEvent, Score: 0.5, Meta: retrieval.EventMeta{EventID: "e2", Mode: retrieval.EventModeHit}},
	}
	sortPacketsByType(TypeEvent, pkts)
	if pkts[0].ID != "e1" || pkts[1].ID != "e2" || pkts[2].ID != "e3" {
		t.Fatalf("events must be ordered by mode, not score: %+v", pkts)
	}
}

func TestBudgetResourceZone_PinnedNotDegraded(t *testing.T) {
	long := strings.Repeat("状", 100)
	mems := []model.UserMemory{{ID: "m1", MemoryValue: strings.Repeat("记", 50)}}
	pinned := retrieval.ContextPacket{ID: "p1", Type: TypeEvent, Meta: retrieval.EventMeta{
		EventID: "p1", Title: "p1", Summary: long, Mode: retrieval.EventModeFull,
		Pinned: true, Memories: mems,
	}}
	other := retrieval.ContextPacket{ID: "e2", Type: TypeEvent, Meta: retrieval.EventMeta{
		EventID: "e2", Title: "e2", Summary: long, Mode: retrieval.EventModeFull,
	}}
	pkts := []retrieval.ContextPacket{pinned, other}

	// per-type 预算极小：只能砍非 pinned
	out := BudgetResourceZone(pkts, ZoneBudgets{Event: 10}, 0)
	var got *retrieval.ContextPacket
	for i := range out {
		if out[i].ID == "p1" {
			got = &out[i]
		}
	}
	if got == nil {
		t.Fatal("pinned event must survive budget trim")
	}
	meta := got.Meta.(retrieval.EventMeta)
	if meta.Mode != retrieval.EventModeFull || len(meta.Memories) != 1 {
		t.Fatalf("pinned event must not be demoted: %+v", meta)
	}

	// 全是 pinned：总预算再小也不动
	onlyPinned := []retrieval.ContextPacket{pinned}
	out = BudgetResourceZone(onlyPinned, ZoneBudgets{Event: 10}, 10)
	if len(out) != 1 {
		t.Fatalf("all-pinned zone must accept over-budget instead of dropping, got %+v", out)
	}
	if meta := out[0].Meta.(retrieval.EventMeta); meta.Mode != retrieval.EventModeFull {
		t.Fatalf("all-pinned zone must not demote: %+v", meta)
	}
}

// 命中事件与 pinned 一样受保护：预算再紧也不降不丢。
func TestBudgetResourceZone_HitNotDegraded(t *testing.T) {
	long := strings.Repeat("状", 100)
	mems := []model.UserMemory{{ID: "m1", MemoryValue: strings.Repeat("记", 50)}}
	hit := retrieval.ContextPacket{ID: "h1", Type: TypeEvent, Meta: retrieval.EventMeta{
		EventID: "h1", Title: "h1", Summary: long, Mode: retrieval.EventModeHit, Memories: mems,
	}}
	other := retrieval.ContextPacket{ID: "e2", Type: TypeEvent, Meta: retrieval.EventMeta{
		EventID: "e2", Title: "e2", Summary: long, Mode: retrieval.EventModeSummary,
	}}

	out := BudgetResourceZone([]retrieval.ContextPacket{hit, other}, ZoneBudgets{Event: 10}, 0)
	if len(out) != 1 || out[0].ID != "h1" {
		t.Fatalf("hit event must survive, summary event should be trimmed, got %+v", out)
	}
	if meta := out[0].Meta.(retrieval.EventMeta); meta.Mode != retrieval.EventModeHit || len(meta.Memories) != 1 {
		t.Fatalf("hit event must not be demoted: %+v", meta)
	}
}

func TestBudgetResourceZone_ProfileNeverTrimmed(t *testing.T) {
	// sticky：profile 为固定完整注入，超预算也不丢任何字段
	big := strings.Repeat("字", 300)
	pkts := []retrieval.ContextPacket{
		ProfilePacket("称呼", big, makeTime(2026, 8, 1)),
		ProfilePacket("协作偏好", big, makeTime(2026, 8, 1)),
		ProfilePacket("饮食偏好", big, makeTime(2026, 8, 1)),
		ProfilePacket("重要关系", big, makeTime(2026, 8, 1)),
	}
	out := BudgetResourceZone(pkts, ZoneBudgets{Profile: 700}, 0)
	if len(out) != len(pkts) {
		t.Fatalf("profile must not be trimmed by per-type budget, got %d/%d", len(out), len(pkts))
	}
	out = BudgetResourceZone(pkts, ZoneBudgets{Profile: 700}, 100)
	if len(out) != len(pkts) {
		t.Fatalf("profile must not be trimmed by total budget, got %d/%d", len(out), len(pkts))
	}
}
