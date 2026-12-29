package ctxresource

import (
	"encoding/json"
	"strings"
	"testing"
	"unicode/utf8"
)

func mem(id, topic, text, at string) Memory {
	return Memory{ID: id, Topic: topic, Text: text, CreatedAt: at}
}

func TestInjectRoundTripValidateAndDedupe(t *testing.T) {
	inj := &Inject{V: SchemaVersion, Entries: []InjectEntry{
		{Kind: KindEvent, Reason: ReasonHit, EventID: "e1", Title: "事件1", Summary: "现状", Memories: []Memory{mem("m1", "t", "a", "2026-01-01T00:00:00Z")}},
		{Kind: KindMemory, Reason: ReasonRelevance, Memory: &Memory{ID: "m2", Text: "b"}},
		{Kind: KindMemory, Reason: ReasonRelevance, Memory: &Memory{ID: "m1", Text: "dup"}}, // 去重保留首次
	}}
	b, err := json.Marshal(inj)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ParseInject(b)
	if err != nil {
		t.Fatalf("ParseInject: %v", err)
	}
	if len(got.Entries) != 2 || len(got.Entries[0].Memories) != 1 || got.Entries[1].Memory.ID != "m2" {
		t.Fatalf("dedupe wrong: %+v", got.Entries)
	}
	// 空 entries 省略为空对象（仍规范化为 v1 空 entries）
	norm := NormalizeInject(&Inject{V: 1, Entries: []InjectEntry{{Kind: KindEvent, Reason: ReasonHit, EventID: "e1"}}})
	if norm == nil || len(norm.Entries) != 0 {
		t.Fatalf("empty hit without summary/memories should drop: %+v", norm)
	}
	if NormalizeInject(nil) != nil {
		t.Fatal("normalize nil should nil")
	}
	emptyJSON, _ := json.Marshal(&Inject{V: 1, Entries: []InjectEntry{}})
	if _, err := ParseInject(emptyJSON); err != nil {
		t.Fatalf("empty inject should parse: %v", err)
	}
}

func TestInjectValidationErrors(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{"bad json", `{`, "parse resource_inject"},
		{"unknown version", `{"v":2,"entries":[]}`, "unsupported resource_inject version"},
		{"bad kind", `{"v":1,"entries":[{"kind":"x","reason":"hit","event_id":"e"}]}`, "invalid kind"},
		{"bad event reason", `{"v":1,"entries":[{"kind":"event","reason":"relevance","event_id":"e"}]}`, "invalid event reason"},
		{"missing event id", `{"v":1,"entries":[{"kind":"event","reason":"hit","summary":"s"}]}`, "event_id is empty"},
		{"empty event memory id", `{"v":1,"entries":[{"kind":"event","reason":"hit","event_id":"e","memories":[{"id":"","text":"x"}]}]}`, "memory id is empty"},
		{"empty event memory text", `{"v":1,"entries":[{"kind":"event","reason":"hit","event_id":"e","memories":[{"id":"m","text":" "}]}]}`, "memory text is empty"},
		{"bad memory reason", `{"v":1,"entries":[{"kind":"memory","reason":"hit","memory":{"id":"m","text":"x"}}]}`, "invalid memory reason"},
		{"nil memory", `{"v":1,"entries":[{"kind":"memory","reason":"relevance"}]}`, "memory is nil"},
		{"empty memory id", `{"v":1,"entries":[{"kind":"memory","reason":"relevance","memory":{"text":"x"}}]}`, "memory id is empty"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseInject([]byte(tc.raw)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want contains %q", err, tc.want)
			}
		})
	}
	if err := ValidateInject(nil); err == nil {
		t.Fatal("nil inject should error")
	}
}

func TestSnapshotRoundTripValidationAndSort(t *testing.T) {
	s := &Snapshot{
		V:       SchemaVersion,
		Profile: []ProfileEntry{{Key: "称呼", UpdatedAt: "2026-01-01", Text: "小明"}},
		Events: []Event{
			{EventID: "e2", Title: "B", Summary: "b", Memories: []Memory{mem("m2", "t", "2", "2026-02-01T00:00:00Z"), mem("m1", "t", "1", "2026-01-01T00:00:00Z")}},
			{EventID: "e1", Title: "A", Summary: "a"},
		},
		Memories: []Memory{mem("f2", "", "2", "2026-02-01T00:00:00Z"), mem("f1", "", "1", "2026-01-01T00:00:00Z")},
	}
	raw, err := MarshalSnapshot(s)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	parsed, err := ParseSnapshot(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if parsed.Events[0].EventID != "e1" || parsed.Events[1].EventID != "e2" {
		t.Fatalf("events not sorted: %+v", parsed.Events)
	}
	if parsed.Memories[0].ID != "f1" || parsed.Events[1].Memories[0].ID != "m1" {
		t.Fatalf("memories not sorted: %+v", parsed)
	}
	raw2, _ := MarshalSnapshot(parsed)
	if raw != raw2 {
		t.Fatalf("marshal not canonical:\n%s\n%s", raw, raw2)
	}
	if _, err := MarshalSnapshot(nil); err == nil {
		t.Fatal("marshal nil should error")
	}
	if _, err := ParseSnapshot(""); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty parse err=%v", err)
	}
	if _, err := ParseSnapshot(`{`); err == nil || !strings.Contains(err.Error(), "parse resource snapshot") {
		t.Fatalf("bad json err=%v", err)
	}
	badCases := []string{
		`{"v":2}`,
		`{"v":1,"events":[{"event_id":""}]}`,
		`{"v":1,"events":[{"event_id":"e"},{"event_id":"e"}]}`,
		`{"v":1,"events":[{"event_id":"e","memories":[{"id":"m"}]}]}`,
		`{"v":1,"events":[{"event_id":"e","memories":[{"id":"m","text":"x"},{"id":"m","text":"y"}]}]}`,
		`{"v":1,"memories":[{"id":"m","text":""}]}`,
		`{"v":1,"memories":[{"id":"m","text":"x"},{"id":"m","text":"y"}]}`,
	}
	for _, raw := range badCases {
		if _, err := ParseSnapshot(raw); err == nil {
			t.Errorf("expected error for %s", raw)
		}
	}
	if ValidateSnapshot(nil) == nil {
		t.Fatal("nil snapshot should be invalid")
	}
}

func TestRenderSystemResourcesGoldenEscapingAndDeterminism(t *testing.T) {
	s := &Snapshot{V: 1,
		Profile: []ProfileEntry{
			{Key: "称呼", UpdatedAt: "2026-01-01", Text: "小明"},
			{Key: "饮食", Text: "不吃辣\n<a&b>"},
		},
		Events: []Event{
			{EventID: "e1", Title: "生活", Summary: "第一行\n第二行 <tag>", Memories: []Memory{mem("m1", "习惯", "早睡", "2026-01-01T00:00:00Z")}},
			{EventID: "e2", Title: "老事件", Summary: "不显示", Mode: "index"},
		},
		Memories: []Memory{mem("f1", "", "自由记忆", "2026-01-02T00:00:00Z")},
	}
	got := RenderSystemResources(s)
	want := `<profile>
称呼: 小明
饮食: 不吃辣 &lt;a&amp;b&gt;
</profile>
<events>
近期事件（含摘要）：
- 生活 [event:e1]
  摘要：第一行 第二行 &lt;tag&gt;
  - 习惯：早睡

更早事件（仅标题，问及细节先调 event.get）：
- 老事件 [event:e2]
</events>
<memories>
- 自由记忆
</memories>`
	if got != want {
		t.Fatalf("render mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
	// 乱序输入同字节
	s2 := CloneSnapshot(s)
	s2.Events[0], s2.Events[1] = s2.Events[1], s2.Events[0]
	if RenderSystemResources(s2) != got {
		t.Fatal("render should be deterministic across input order")
	}
	if RenderSystemResources(nil) != "" {
		t.Fatal("nil snapshot should render empty")
	}
	if got := RenderSystemResources(&Snapshot{V: 1}); got != "" {
		t.Fatalf("empty snapshot should render empty: %q", got)
	}
	// index 事件带额外 memories 时仍只显示标题+记忆（不显示 summary）
	s3 := &Snapshot{V: 1, Events: []Event{{EventID: "e3", Title: "老", Summary: "隐藏", Mode: "index", Memories: []Memory{mem("m3", "", "额外", "")}}}}
	out := RenderSystemResources(s3)
	if strings.Contains(out, "隐藏") || !strings.Contains(out, "  - 额外") {
		t.Fatalf("index render wrong: %s", out)
	}
	// index-only 无近期组、无前导空行；空标题事件行精确 golden。
	s4 := &Snapshot{V: 1, Events: []Event{{EventID: "e9", Mode: "index"}}}
	wantIndexOnly := "<events>\n更早事件（仅标题，问及细节先调 event.get）：\n- [event:e9]\n</events>"
	if got := RenderSystemResources(s4); got != wantIndexOnly {
		t.Fatalf("index-only render mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, wantIndexOnly)
	}
}

func TestRenderInjectGoldenAndEmpty(t *testing.T) {
	inj := &Inject{V: 1, Entries: []InjectEntry{
		{Kind: KindEvent, Reason: ReasonHit, EventID: "e1", Title: "驾照", Summary: "科三待补考", Memories: []Memory{mem("m1", "考试", "挂了两次", "2026-01-01T00:00:00Z")}},
		{Kind: KindMemory, Reason: ReasonRelevance, Memory: &Memory{ID: "m2", Topic: "饮食", Text: "不吃辣"}},
	}}
	want := `<resource_zone>
#e1 驾照
科三待补考
- 考试：挂了两次
- 饮食：不吃辣
</resource_zone>`
	if got := RenderInject(inj, DefaultRenderLimits()); got != want {
		t.Fatalf("render inject mismatch:\n%s\nwant:\n%s", got, want)
	}
	if RenderInject(nil, DefaultRenderLimits()) != "" || RenderInject(&Inject{V: 1}, DefaultRenderLimits()) != "" {
		t.Fatal("empty inject should render empty")
	}
	// 只有 event_id 没有 title/summary/memory 保留 #id 行
	out := RenderInject(&Inject{V: 1, Entries: []InjectEntry{{Kind: KindEvent, Reason: ReasonPinDelta, EventID: "e9"}}}, DefaultRenderLimits())
	if !strings.Contains(out, "#e9") {
		t.Fatalf("event id line missing: %s", out)
	}
}

func TestMergeSnapshotsForSystem(t *testing.T) {
	fresh := &Snapshot{V: 1,
		Profile: []ProfileEntry{{Key: "称呼", Text: "新名字"}},
		Events: []Event{
			{EventID: "e1", Title: "新标题", Summary: "新摘要", Mode: "summary", Memories: []Memory{mem("m1", "", "一最新", "2026-01-01T00:00:00Z")}},
			{EventID: "e2", Title: "老事件", Mode: "index"},
		},
		Memories: []Memory{mem("f1", "", "自由最新", "2026-01-03T00:00:00Z")},
	}
	cp := &Snapshot{V: 1,
		Profile: []ProfileEntry{{Key: "称呼", Text: "旧名字"}},
		Events: []Event{
			{EventID: "e1", Title: "旧标题", Summary: "旧摘要", Memories: []Memory{mem("m1", "", "旧一", "2026-01-01T00:00:00Z"), mem("m2", "", "二", "2026-01-02T00:00:00Z")}},
			{EventID: "e2", Summary: "老摘要", Memories: []Memory{mem("m3", "", "三", "")}},
			{EventID: "gone", Title: "已删", Summary: "旧"},
			{EventID: "pin-only", Title: "旧 pinned", Summary: "钉住", Memories: []Memory{mem("m4", "", "四", "")}},
		},
		Memories: []Memory{mem("f1", "", "自由", "2026-01-03T00:00:00Z"), mem("f2", "", "旧自由", "")},
	}
	merged := MergeSnapshotsForSystem(fresh, cp, []string{"pin-only"})
	if len(merged.Profile) != 1 || merged.Profile[0].Text != "新名字" {
		t.Fatalf("fresh profile should win: %+v", merged.Profile)
	}
	if len(merged.Events) != 3 {
		t.Fatalf("expected e1,e2,pin-only; got %+v", merged.Events)
	}
	// 排序后 e1, e2, pin-only
	byID := map[string]Event{}
	for _, e := range merged.Events {
		byID[e.EventID] = e
	}
	if e1 := byID["e1"]; e1.Title != "新标题" || e1.Summary != "新摘要" || e1.Mode != "summary" || len(e1.Memories) != 2 {
		t.Fatalf("e1 merge wrong: %+v", e1)
	} else {
		for _, m := range e1.Memories {
			if m.ID == "m1" && m.Text != "一最新" {
				t.Fatalf("fresh memory text must win over checkpoint: %+v", m)
			}
		}
	}
	if e2 := byID["e2"]; e2.Mode != "index" || e2.Summary != "" || len(e2.Memories) != 1 || e2.Memories[0].ID != "m3" {
		t.Fatalf("e2 merge wrong: %+v", e2)
	}
	if _, ok := byID["gone"]; ok {
		t.Fatal("non-pinned snapshot-only event must be dropped")
	}
	if p := byID["pin-only"]; p.Title != "旧 pinned" || len(p.Memories) != 1 {
		t.Fatalf("pinned snapshot event missing: %+v", p)
	}
	if len(merged.Memories) != 2 || merged.Memories[0].ID != "f2" || merged.Memories[1].ID != "f1" {
		t.Fatalf("free memories merge wrong: %+v", merged.Memories)
	}
	if merged.Memories[1].Text != "自由最新" {
		t.Fatalf("fresh free memory text must win over checkpoint: %+v", merged.Memories[1])
	}
	// nil fresh / nil checkpoint
	if nf := MergeSnapshotsForSystem(nil, cp, nil); nf == nil || nf.V != 1 {
		t.Fatalf("nil fresh should yield v1 snapshot: %+v", nf)
	}
	if nc := MergeSnapshotsForSystem(fresh, nil, nil); len(nc.Events) != 2 {
		t.Fatalf("nil checkpoint should return fresh clone: %+v", nc)
	}
	// fresh clone independence
	fresh.Events[0].Memories[0].Text = "mutated"
	if merged.Events[0].Memories[0].Text == "mutated" {
		t.Fatal("merge must clone fresh")
	}
}

func TestMergeInjectIntoSnapshotOverwriteAndMove(t *testing.T) {
	snap := &Snapshot{V: 1,
		Events:   []Event{{EventID: "e1", Title: "旧标题", Summary: "旧", Memories: []Memory{mem("m1", "", "旧一", "")}}},
		Memories: []Memory{mem("f1", "", "自由1", "")},
	}
	extra := map[string]bool{}
	MergeInjectIntoSnapshot(snap, &Inject{V: 1, Entries: []InjectEntry{
		{Kind: KindEvent, Reason: ReasonHit, EventID: "e1", Title: "新标题", Summary: "新摘要", Memories: []Memory{mem("m1", "", "一更新", "2026-01-02T00:00:00Z")}},
		{Kind: KindEvent, Reason: ReasonPinDelta, EventID: "e2", Title: "新事件", Memories: []Memory{mem("f1", "", "自由1变事件", "2026-01-03T00:00:00Z")}},
		{Kind: KindMemory, Reason: ReasonRelevance, Memory: &Memory{ID: "f1", Text: "自由1新"}},
		{Kind: KindMemory, Reason: ReasonRelevance, Memory: &Memory{ID: "f2", Text: "自由2"}},
		{Kind: KindEvent, Reason: ReasonHit, EventID: ""}, // ignored
		{Kind: KindMemory, Reason: ReasonRelevance},       // ignored
	}}, extra)
	MergeInjectIntoSnapshot(nil, &Inject{V: 1}, nil)
	MergeInjectIntoSnapshot(&Snapshot{}, &Inject{V: 1, Entries: []InjectEntry{{Kind: KindEvent, Reason: ReasonHit, EventID: "e9", Memories: []Memory{mem("m9", "", "x", "")}}}}, nil)
	if snap.V != 1 || len(snap.Events) != 2 {
		t.Fatalf("events wrong: %+v", snap.Events)
	}
	e1 := snap.Events[0]
	if e1.Title != "新标题" || len(e1.Memories) != 1 || e1.Memories[0].Text != "一更新" {
		t.Fatalf("e1 overwrite wrong: %+v", e1)
	}
	if !extra["m1"] || !extra["f1"] || !extra["f2"] {
		t.Fatalf("extra memory markers wrong: %+v", extra)
	}
	// f1 moved from free into e2 then re-added as free (last wins based on entry order) and removed from event
	if len(snap.Memories) != 2 {
		t.Fatalf("free memories wrong: %+v", snap.Memories)
	}
	for _, m := range snap.Memories {
		if m.ID == "f1" && m.Text != "自由1新" {
			t.Fatalf("f1 free overwrite wrong: %+v", m)
		}
	}
	// nil extra map should not panic
	MergeInjectIntoSnapshot(&Snapshot{}, &Inject{V: 1, Entries: []InjectEntry{{Kind: KindEvent, Reason: ReasonHit, EventID: "e", Memories: []Memory{mem("m", "", "t", "")}}}}, nil)
}

func TestCapSnapshotHardCaps(t *testing.T) {
	// per event 20：额外收集优先，其次较新
	var mems []Memory
	for i := 0; i < 25; i++ {
		mems = append(mems, Memory{ID: "m" + string(rune('a'+i)), Text: "x", CreatedAt: "2026-01-01T00:00:00Z"})
	}
	mems[0].CreatedAt = "2026-01-25T00:00:00Z" // 额外收集但最旧
	snap := &Snapshot{V: 1, Events: []Event{{EventID: "e1", Memories: mems}}}
	out, _, stats := CapSnapshot(snap, nil, map[string]bool{mems[0].ID: true}, CapConfig{})
	if len(out.Events[0].Memories) != MaxEventMemories || stats.EventMemoriesDropped != 5 {
		t.Fatalf("event memory cap wrong: len=%d stats=%+v", len(out.Events[0].Memories), stats)
	}
	foundExtra := false
	for _, m := range out.Events[0].Memories {
		if m.ID == mems[0].ID {
			foundExtra = true
		}
	}
	if !foundExtra {
		t.Fatal("extra collected memory should be prioritized")
	}
	// free memories 20：保留最新
	var free []Memory
	for i := 0; i < 25; i++ {
		free = append(free, Memory{ID: "f" + string(rune('a'+i)), Text: "x", CreatedAt: "2026-01-0" + string(rune('1'+i%9)) + "T00:00:00Z"})
	}
	snap2 := &Snapshot{V: 1, Memories: free}
	out2, _, stats2 := CapSnapshot(snap2, nil, nil, CapConfig{})
	if len(out2.Memories) != MaxFreeMemories || stats2.FreeMemoriesDropped != 5 {
		t.Fatalf("free cap wrong: len=%d stats=%+v", len(out2.Memories), stats2)
	}
	if out2.Memories[len(out2.Memories)-1].CreatedAt == "" {
		t.Fatal("free memory missing createdAt")
	}
	// events 200：pinned 豁免，其余按活跃度
	var events []Event
	for i := 0; i < 205; i++ {
		id := "e" + strings.Repeat("0", 3) + string(rune('a'+i%26)) + string(rune('a'+i/26))
		events = append(events, Event{EventID: id, Title: id, Memories: []Memory{{ID: "m" + id, Text: "x", CreatedAt: "2026-01-01T00:00:00Z"}}})
	}
	pinnedID := events[0].EventID
	events[0].Memories[0].CreatedAt = "2020-01-01T00:00:00Z" // 最旧但 pinned
	events[204].Memories[0].CreatedAt = "2026-12-01T00:00:00Z"
	snap3 := &Snapshot{V: 1, Events: events}
	out3, _, stats3 := CapSnapshot(snap3, []string{pinnedID}, nil, CapConfig{})
	if len(out3.Events) != MaxSnapshotEvents {
		t.Fatalf("events cap wrong: got %d want %d", len(out3.Events), MaxSnapshotEvents)
	}
	if stats3.EventsDropped != 5 {
		t.Fatalf("events dropped=%d want 5", stats3.EventsDropped)
	}
	keepPinned, keepNewest := false, false
	for _, e := range out3.Events {
		if e.EventID == pinnedID {
			keepPinned = true
		}
		if e.EventID == events[204].EventID {
			keepNewest = true
		}
	}
	if !keepPinned || !keepNewest {
		t.Fatal("pinned/newest events must be kept")
	}
	// nil snapshot / default configs / unlimited runes
	o, _, st := CapSnapshot(nil, nil, nil, CapConfig{})
	if o == nil || o.V != SchemaVersion || st.Trimmed {
		t.Fatalf("nil cap should yield empty v1: %+v %+v", o, st)
	}
}

func TestCapSnapshotRuneLimitPriorityAndNoBodyTruncation(t *testing.T) {
	big := strings.Repeat("长", 40)
	snap := &Snapshot{
		V:       1,
		Profile: []ProfileEntry{{Key: "k", Text: "v"}},
		Events: []Event{
			{EventID: "pin", Title: "pinned", Summary: "s", Memories: []Memory{mem("pm", "", big, "2026-01-01T00:00:00Z")}},
			{EventID: "idx", Title: "index"},
			{EventID: "nonpin", Title: "n", Summary: "s", Memories: []Memory{mem("nm", "", big, "2026-01-01T00:00:00Z")}},
		},
		Memories: []Memory{mem("f1", "", big, "2026-01-01T00:00:00Z")},
	}
	// 计算一个刚好要求大幅裁剪的阈值：先裁自由记忆，再 index，再非 pinned 记忆，pinned 最后。
	baseLen := utf8.RuneCountInString(RenderSystemResources(snap))
	maxRunes := baseLen - 10 // 需要裁掉少量字符
	out, rendered, stats := CapSnapshot(snap, []string{"pin"}, nil, CapConfig{MaxRunes: maxRunes})
	if !stats.Trimmed || stats.RunesAfter > maxRunes {
		t.Fatalf("expected trimmed to %d: got %d stats=%+v", maxRunes, stats.RunesAfter, stats)
	}
	if len(out.Memories) != 0 || stats.FreeMemoriesDropped != 1 {
		t.Fatalf("free memories should be trimmed first: %+v", out.Memories)
	}
	if len(out.Events) != 3 {
		t.Fatalf("one free memory trim should suffice; events=%+v", out.Events)
	}
	hasPinned := false
	for _, e := range out.Events {
		if e.EventID == "pin" {
			hasPinned = true
		}
	}
	if !hasPinned {
		t.Fatalf("pinned event must remain; events=%+v", out.Events)
	}
	// 极紧阈值：pinned 最后也被裁，但单条正文不被截断
	tiny, _, stats2 := CapSnapshot(snap, []string{"pin"}, nil, CapConfig{MaxRunes: 180})
	if !stats2.Trimmed || stats2.RunesAfter > 180 {
		if stats2.RunesAfter > 180 && len(tiny.Profile) > 0 {
			t.Fatalf("should fit or only profile remain: runes=%d stats=%+v", stats2.RunesAfter, stats2)
		}
	}
	for _, e := range tiny.Events {
		for _, m := range e.Memories {
			if m.Text != big {
				t.Fatalf("single memory body must not be truncated: %q", m.Text)
			}
		}
	}
	// 0 threshold (empty profile only) eventually empty
	empty, renderedEmpty, _ := CapSnapshot(&Snapshot{V: 1, Events: []Event{{EventID: "e", Title: "t", Summary: "s"}}}, nil, nil, CapConfig{MaxRunes: 1})
	if len(empty.Events) != 0 || renderedEmpty != "" {
		t.Fatalf("all removable content should be dropped: %+v %q", empty, renderedEmpty)
	}
	_ = rendered
	// 负上限 = 不裁剪
	unlimited, _, stats3 := CapSnapshot(snap, nil, nil, CapConfig{MaxRunes: -1})
	if stats3.Trimmed || len(unlimited.Events) != 3 || len(unlimited.Memories) != 1 {
		t.Fatalf("negative max runes should disable trimming: stats=%+v", stats3)
	}
	// profile 兜底裁剪
	prof := &Snapshot{V: 1, Profile: []ProfileEntry{{Key: "a", Text: strings.Repeat("x", 1000)}}}
	pcap, _, pstats := CapSnapshot(prof, nil, nil, CapConfig{MaxRunes: 10})
	if len(pcap.Profile) != 0 || pstats.ProfileDropped == 0 {
		t.Fatalf("profile fallback trim wrong: %+v %+v", pcap.Profile, pstats)
	}
}

func TestCapSnapshotTrimAllPrioritiesToEmpty(t *testing.T) {
	// MaxRunes=1 强制走完所有确定性裁剪优先级：free → index → nonpinned 记忆/摘要/事件 → pinned 记忆/摘要/事件 → profile。
	snap := &Snapshot{
		V:       1,
		Profile: []ProfileEntry{{Key: "k", Text: "value"}},
		Events: []Event{
			{EventID: "idx", Title: "index"},
			{EventID: "nonpin", Title: "n", Summary: "s", Memories: []Memory{mem("nm", "", "body", "2026-01-01T00:00:00Z")}},
			{EventID: "pin", Title: "p", Summary: "s", Memories: []Memory{mem("pm", "", "body", "2026-01-01T00:00:00Z")}},
		},
		Memories: []Memory{mem("f1", "", "free", "2026-01-01T00:00:00Z")},
	}
	out, rendered, stats := CapSnapshot(snap, []string{"pin"}, nil, CapConfig{MaxRunes: 1})
	if len(out.Events) != 0 || len(out.Memories) != 0 || len(out.Profile) != 0 || rendered != "" {
		t.Fatalf("all content should be trimmed: snap=%+v rendered=%q", out, rendered)
	}
	if !stats.Trimmed || stats.FreeMemoriesDropped != 1 || stats.EventsDropped < 3 || stats.EventMemoriesDropped < 2 || stats.EventSummariesCleared < 2 || stats.ProfileDropped != 1 {
		t.Fatalf("stats should count every dropped unit (incl summaries cleared): %+v", stats)
	}
	// 没有可裁内容时立即退出（不无限循环）
	_, _, st := CapSnapshot(&Snapshot{V: 1}, nil, nil, CapConfig{MaxRunes: 1})
	if st.Trimmed {
		t.Fatalf("empty snapshot should not trim: %+v", st)
	}
}

func TestMarshalSnapshotInvalidAndTieSort(t *testing.T) {
	if _, err := MarshalSnapshot(&Snapshot{V: 2}); err == nil {
		t.Fatal("invalid version should fail marshal validation")
	}
	s := &Snapshot{V: 1, Memories: []Memory{
		mem("b", "", "x", "2026-01-01T00:00:00Z"),
		mem("a", "", "x", "2026-01-01T00:00:00Z"),
	}}
	raw, err := MarshalSnapshot(s)
	if err != nil || !strings.Contains(raw, `"id":"a"`) || strings.Index(raw, `"id":"a"`) > strings.Index(raw, `"id":"b"`) {
		t.Fatalf("tie sort by id wrong: %s err=%v", raw, err)
	}
	// empty nil slices omitted
	rawEmpty, _ := MarshalSnapshot(&Snapshot{V: 1})
	if rawEmpty != `{"v":1}` {
		t.Fatalf("empty snapshot json=%s", rawEmpty)
	}
	// inject with event no memories and summary empty, nonempty memory entry; normalization dup path
	n := NormalizeInject(&Inject{V: 1, Entries: []InjectEntry{
		{Kind: KindMemory, Reason: ReasonRelevance, Memory: &Memory{ID: "m", Text: "1"}},
		{Kind: KindMemory, Reason: ReasonRelevance, Memory: &Memory{ID: "m", Text: "2"}},
		{Kind: KindMemory, Reason: ReasonRelevance},
		{Kind: KindEvent, Reason: ReasonHit, EventID: "", Memories: []Memory{{ID: "x", Text: "x"}}},
	}})
	if len(n.Entries) != 1 || n.Entries[0].Memory.Text != "1" {
		t.Fatalf("normalize edge wrong: %+v", n.Entries)
	}
	// validateMemory nil
	if err := validateMemory(nil); err == nil {
		t.Fatal("nil memory should fail")
	}
}

func TestCloneInjectAndSnapshot(t *testing.T) {
	if CloneInject(nil) != nil || CloneSnapshot(nil) != nil {
		t.Fatal("nil clone should nil")
	}
	inj := &Inject{V: 1, Entries: []InjectEntry{{Kind: KindEvent, EventID: "e", Memories: []Memory{{ID: "m", Text: "t"}}, Memory: &Memory{ID: "f", Text: "x"}}}}
	cp := CloneInject(inj)
	cp.Entries[0].Memories[0].Text = "mut"
	cp.Entries[0].Memory.Text = "mut"
	if inj.Entries[0].Memories[0].Text != "t" || inj.Entries[0].Memory.Text != "x" {
		t.Fatal("CloneInject not deep")
	}
	s := &Snapshot{V: 1, Events: []Event{{EventID: "e", Memories: []Memory{{ID: "m", Text: "t"}}}}}
	s2 := &Snapshot{V: 1, Profile: []ProfileEntry{{Key: "k"}}, Memories: []Memory{{ID: "f", Text: "x"}}}
	cs := CloneSnapshot(s)
	cs.Events[0].Memories[0].Text = "mut"
	if s.Events[0].Memories[0].Text != "t" {
		t.Fatal("CloneSnapshot not deep")
	}
	cs2 := CloneSnapshot(s2)
	if len(cs2.Profile) != 1 || len(cs2.Memories) != 1 {
		t.Fatalf("clone profile/memories wrong: %+v", cs2)
	}
}

func TestMergeMemoryListsDedupAndEmptyIDs(t *testing.T) {
	base := []Memory{
		mem("", "", "空id", ""),
		mem("m1", "", "base-first", "2026-01-01T00:00:00Z"),
		mem("m1", "", "base-dup", "2026-01-02T00:00:00Z"),
	}
	override := []Memory{
		mem("", "", "空id2", ""),
		mem("m2", "", "override-new", "2026-01-03T00:00:00Z"),
		mem("m1", "", "override-m1", "2026-01-04T00:00:00Z"),
	}
	got := mergeMemoryLists(base, override)
	if len(got) != 2 {
		t.Fatalf("want m1+m2 after filtering empty ids: %+v", got)
	}
	for _, m := range got {
		if m.ID == "" {
			t.Fatal("empty id must be filtered")
		}
		if m.ID == "m1" && m.Text != "override-m1" {
			t.Fatalf("override should win over duplicate base: %+v", m)
		}
	}
	// base 重复 id 且无 override：保留 first（确定性）
	onlyBase := mergeMemoryLists(base, nil)
	if len(onlyBase) != 1 || onlyBase[0].Text != "base-first" {
		t.Fatalf("duplicate base should keep first: %+v", onlyBase)
	}
}
