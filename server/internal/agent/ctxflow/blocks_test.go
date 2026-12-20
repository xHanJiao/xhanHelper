package ctxflow

import (
	"encoding/xml"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/model"
)

func makeTime(y, m, d int) time.Time {
	return time.Date(y, time.Month(m), d, 0, 0, 0, 0, time.UTC)
}

// TestBuildMemoryBlockDateConvertsToBeijing 钉住「UTC 输入按北京日期输出」：
// 库里读回来的 CreatedAt 是 UTC，20:00 UTC 已经是次日北京。
func TestBuildMemoryBlockDateConvertsToBeijing(t *testing.T) {
	items := []retrieval.ContextPacket{
		{Type: "memory", Meta: retrieval.EntityMeta{Content: "x", CreatedAt: time.Date(2026, 6, 15, 20, 0, 0, 0, time.UTC)}},
	}
	got := marshalBlock(t, buildBlock("memory", items))
	if !strings.Contains(got, `date="2026年06月16日"`) {
		t.Errorf("date should be Beijing day: %s", got)
	}
}

func marshalBlock(t *testing.T, block any) string {
	b, err := xml.MarshalIndent(block, "", "  ")
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	return strings.TrimSpace(string(b))
}

func TestBuildMemoryBlock(t *testing.T) {
	items := []retrieval.ContextPacket{
		{Type: "memory", Meta: retrieval.EntityMeta{Content: "昨晚11点睡了", Topic: "睡眠管理", CreatedAt: makeTime(2026, 6, 15)}},
		{Type: "memory", Meta: retrieval.EntityMeta{Content: "戒糖两周了", Topic: "饮食"}},
	}

	got := marshalBlock(t, buildBlock("memory", items))
	if !strings.Contains(got, `memory topic="睡眠管理" date="2026年06月15日"`) {
		t.Errorf("missing topic+date: %s", got)
	}
	if !strings.Contains(got, `memory topic="饮食"`) {
		t.Errorf("missing topic-only: %s", got)
	}
}

func TestBuildMemoryBlockNoTopic(t *testing.T) {
	items := []retrieval.ContextPacket{
		{Type: "memory", Meta: retrieval.EntityMeta{Content: "泛内容"}},
	}
	got := marshalBlock(t, buildBlock("memory", items))
	if !strings.Contains(got, `memory>泛内容</memory>`) {
		t.Errorf("unexpected: %s", got)
	}
}

func TestBuildMemoryBlockEmpty(t *testing.T) {
	got := marshalBlock(t, buildBlock("memory", nil))
	if !strings.Contains(got, "<memories") {
		t.Errorf("should still produce root tag: %s", got)
	}
}

func TestBuildNoteBlock(t *testing.T) {
	items := []retrieval.ContextPacket{
		{Type: "note", Meta: retrieval.EntityMeta{Content: "项目方案", Topic: "工作", CreatedAt: makeTime(2026, 6, 1)}},
	}
	got := marshalBlock(t, buildBlock("note", items))
	if !strings.Contains(got, `note topic="工作" date="2026年06月01日"`) {
		t.Errorf("unexpected: %s", got)
	}
}

func TestBuildHistoryBlock(t *testing.T) {
	items := []retrieval.ContextPacket{
		{Type: "history", Meta: retrieval.HistoryMeta{
			HitDate: ptrTime(makeTime(2026, 6, 10)),
			Messages: []*model.Message{
				{Role: "user", Content: "帮我记账"},
				{Role: "assistant", Content: "好的"},
			},
		}},
	}
	got := marshalBlock(t, buildBlock("history", items))
	if !strings.Contains(got, `round date="2026年06月10日"`) {
		t.Errorf("missing date: %s", got)
	}
	if !strings.Contains(got, `role="user"`) {
		t.Errorf("missing role attr: %s", got)
	}
}

func TestBuildHistoryBlockEmptyMessages(t *testing.T) {
	items := []retrieval.ContextPacket{
		{Type: "history", Meta: retrieval.HistoryMeta{Messages: nil}},
	}
	block := buildBlock("history", items)
	if block != nil {
		t.Errorf("expected nil for empty messages, got %v", block)
	}
}

func TestBuildHistoryBlockFallbackDate(t *testing.T) {
	items := []retrieval.ContextPacket{
		{Type: "history", Meta: retrieval.HistoryMeta{
			Messages: []*model.Message{
				{Role: "user", Content: "今天天气?", CreatedAt: makeTime(2026, 5, 1)},
			},
		}},
	}
	got := marshalBlock(t, buildBlock("history", items))
	if !strings.Contains(got, `2026年05月01日`) {
		t.Errorf("should fallback to Messages[0].CreatedAt: %s", got)
	}
}

func TestBuildHistoryBlockHitDatePrecedence(t *testing.T) {
	items := []retrieval.ContextPacket{
		{Type: "history", Meta: retrieval.HistoryMeta{
			HitDate: ptrTime(makeTime(2026, 3, 15)),
			Messages: []*model.Message{
				{Role: "user", Content: "x", CreatedAt: makeTime(2026, 1, 1)},
			},
		}},
	}
	got := marshalBlock(t, buildBlock("history", items))
	if strings.Contains(got, "2026年01月01日") {
		t.Errorf("should prefer HitDate: %s", got)
	}
	if !strings.Contains(got, "2026年03月15日") {
		t.Errorf("missing HitDate: %s", got)
	}
}

func ptrTime(t time.Time) *time.Time { return &t }

func TestMergePackets_Empty(t *testing.T) {
	got := MergePackets(nil)
	if len(got) != 0 {
		t.Errorf("expected empty map, got %d entries", len(got))
	}
}

func TestMergePackets_ExtraOnly(t *testing.T) {
	got := MergePackets(nil,
		retrieval.ContextPacket{Type: TypeCurrentDatetime, Text: "now"},
		retrieval.ContextPacket{Type: TypeMemory, Text: "memory text"},
	)
	if len(got) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(got))
	}
	if len(got[TypeCurrentDatetime]) != 1 || got[TypeCurrentDatetime][0].Text != "now" {
		t.Errorf("missing datetime: %v", got)
	}
	if len(got[TypeMemory]) != 1 || got[TypeMemory][0].Text != "memory text" {
		t.Errorf("missing memory: %v", got)
	}
}

func TestMergePackets_RetrieveOnly(t *testing.T) {
	rr := &RetrieveResult{
		Packets: map[string][]retrieval.ContextPacket{
			TypeMemory: {{Type: TypeMemory, Text: "m1"}, {Type: TypeMemory, Text: "m2"}},
			TypeNote:   {{Type: TypeNote, Text: "n1"}},
		},
	}
	got := MergePackets(rr)
	if len(got) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(got))
	}
	if len(got[TypeMemory]) != 2 {
		t.Errorf("expected 2 memory packets, got %d", len(got[TypeMemory]))
	}
}

func TestMergePackets_MergeSameType(t *testing.T) {
	rr := &RetrieveResult{
		Packets: map[string][]retrieval.ContextPacket{
			TypeMemory: {{Type: TypeMemory, Text: "retrieved memory"}},
		},
	}
	got := MergePackets(rr,
		retrieval.ContextPacket{Type: TypeMemory, Text: "extra memory"},
		retrieval.ContextPacket{Type: TypeCurrentDatetime, Text: "now"},
	)
	if len(got) != 2 {
		t.Fatalf("expected 2 entries, got %d", len(got))
	}
	if len(got[TypeMemory]) != 2 {
		t.Errorf("expected 2 memory packets (1 extra + 1 retrieved), got %d", len(got[TypeMemory]))
	}
	if got[TypeMemory][0].Text != "extra memory" {
		t.Errorf("extra should come first, got %q", got[TypeMemory][0].Text)
	}
	if got[TypeMemory][1].Text != "retrieved memory" {
		t.Errorf("retrieved should come second, got %q", got[TypeMemory][1].Text)
	}
	if len(got[TypeCurrentDatetime]) != 1 {
		t.Errorf("expected 1 datetime packet, got %d", len(got[TypeCurrentDatetime]))
	}
}

func TestMergePackets_RetrieveNilPackets(t *testing.T) {
	rr := &RetrieveResult{Packets: nil}
	got := MergePackets(rr,
		retrieval.ContextPacket{Type: TypeCurrentDatetime, Text: "now"},
	)
	if len(got) != 1 {
		t.Fatalf("expected 1 entry, got %d", len(got))
	}
	if got[TypeCurrentDatetime][0].Text != "now" {
		t.Errorf("missing datetime: %v", got)
	}
}

func TestNoticeBlock_RendersInUserMessage(t *testing.T) {
	f := NewXMLFormatter()
	packets := map[string][]retrieval.ContextPacket{
		TypeNotice: {NoticePacket("[计划模式] 只读讨论")},
	}
	out := f.FormatUserMessage(packets, "帮我调研")
	if !strings.Contains(out, "<notice>") || !strings.Contains(out, "[计划模式] 只读讨论") {
		t.Errorf("notice 块应渲染进 user 消息: %s", out)
	}
	if !strings.Contains(out, "<user_query>") {
		t.Errorf("user_query 应保留: %s", out)
	}
}

func TestBuildProfileBlock(t *testing.T) {
	items := []retrieval.ContextPacket{
		ProfilePacket("硬约束", "不吃辣\n对海鲜过敏", makeTime(2026, 8, 7)),
	}
	got := marshalBlock(t, buildBlock(TypeProfile, items))
	if !strings.Contains(got, `<profile`) {
		t.Errorf("should produce profile root: %s", got)
	}
	if !strings.Contains(got, `key="硬约束"`) {
		t.Errorf("missing field key: %s", got)
	}
	if !strings.Contains(got, `updated_at="2026-08-07"`) {
		t.Errorf("missing updated_at attr: %s", got)
	}
	if !strings.Contains(got, ">不吃辣&#xA;对海鲜过敏</field>") {
		t.Errorf("missing field value: %s", got)
	}
}

// 画像字段的 source 恒为空（字段名不再派生置信度，来源在 facts 表的 source 列）。
func TestProfilePacket_NoSource(t *testing.T) {
	pkt := ProfilePacket("籍贯", "河南焦作", makeTime(2026, 8, 7))
	meta := pkt.Meta.(retrieval.ProfileMeta)
	if meta.Source != "" {
		t.Errorf("profile packet source should be empty, got %q", meta.Source)
	}
}

func TestBuildProfileBlock_EmptyReturnsNil(t *testing.T) {
	if buildBlock(TypeProfile, nil) != nil {
		t.Error("empty profile should return nil (not injected)")
	}
}

func TestProfileBlock_RendersFirstInUserMessage(t *testing.T) {
	f := NewXMLFormatter()
	packets := map[string][]retrieval.ContextPacket{
		TypeProfile: {
			ProfilePacket("籍贯", "河南焦作", makeTime(2026, 8, 7)),
		},
		TypeCurrentDatetime: {DateTimePacket(makeTime(2026, 8, 8))},
		TypeMemory:          {retrieval.ContextPacket{Type: TypeMemory, Text: "某记忆"}},
	}
	out := f.FormatUserMessage(packets, "你好")
	if !strings.Contains(out, "<profile ") && !strings.Contains(out, "<profile>") {
		t.Errorf("profile block should render: %s", out)
	}
	profileIdx := strings.Index(out, "<profile")
	datetimeIdx := strings.Index(out, "<current_datetime>")
	if profileIdx < 0 || datetimeIdx < 0 || profileIdx > datetimeIdx {
		t.Errorf("profile should render before current_datetime: %s", out)
	}
}

func TestSortPacketsByType_ProfileByLayer(t *testing.T) {
	// 乱序输入，期望按 (层, 字段名) 输出：身份层最前、白名单外字段排最后（确定性，与更新时间无关）
	pkts := []retrieval.ContextPacket{
		ProfilePacket("补充说明", "旧字段", makeTime(2026, 8, 9)),
		ProfilePacket("籍贯", "河南焦作", makeTime(2026, 8, 1)),
		ProfilePacket("称呼", "哥", makeTime(2026, 8, 7)),
		ProfilePacket("长期目标", "回西安定居", makeTime(2026, 8, 8)),
	}
	sortPacketsByType(TypeProfile, pkts)
	got := make([]string, 0, len(pkts))
	for _, p := range pkts {
		got = append(got, p.ID)
	}
	want := []string{"称呼", "籍贯", "长期目标", "补充说明"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("expected %v, got %v", want, got)
		}
	}
}

func TestSortPacketsByType_ScoreDescThenID(t *testing.T) {
	pkts := []retrieval.ContextPacket{
		{ID: "b", Score: 0.5, Text: "low"},
		{ID: "c", Score: 0.9, Text: "high-c"},
		{ID: "a", Score: 0.9, Text: "high-a"},
	}
	sortPacketsByType(TypeMemory, pkts)
	if pkts[0].ID != "a" || pkts[1].ID != "c" || pkts[2].ID != "b" {
		t.Fatalf("expected a,c,b got %s,%s,%s", pkts[0].ID, pkts[1].ID, pkts[2].ID)
	}
}

func TestSortPacketsByType_SummaryKeepsChronological(t *testing.T) {
	pkts := []retrieval.ContextPacket{
		{ID: "s3", Type: TypeSummary, Score: 1.0, Meta: retrieval.SummaryMeta{CreatedAt: makeTime(2026, 8, 8)}},
		{ID: "s1", Type: TypeSummary, Score: 1.0, Meta: retrieval.SummaryMeta{CreatedAt: makeTime(2026, 8, 6)}},
		{ID: "s2", Type: TypeSummary, Score: 1.0, Meta: retrieval.SummaryMeta{CreatedAt: makeTime(2026, 8, 7)}},
	}
	sortPacketsByType(TypeSummary, pkts)
	got := []string{pkts[0].ID, pkts[1].ID, pkts[2].ID}
	want := []string{"s1", "s2", "s3"} // 时间旧→新
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("expected %v, got %v", want, got)
		}
	}
}

func TestFormatUserMessage_SummaryAndRecentOrderAndMetadata(t *testing.T) {
	f := NewXMLFormatter()
	summaryAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	packets := map[string][]retrieval.ContextPacket{
		TypeSummary: {{
			ID: "sum-1", Type: TypeSummary, Text: "更早的存量摘要", Score: 1,
			Meta: retrieval.SummaryMeta{
				SummaryID: "sum-1", SummaryText: "更早的存量摘要",
				CoverFromMsgID: "m-from", CoverToMsgID: "m-to", ParentSummaryID: "sum-parent",
				Topics: "话题一,话题二", CreatedAt: summaryAt,
				Description: retrieval.DescFallbackSummary,
			},
		}},
		TypeRecent: {
			RecentPacket("r1", time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC), "user", "最近用户消息"),
			RecentPacket("r2", time.Date(2026, 12, 20, 10, 1, 0, 0, time.UTC), "assistant", "最近助手回复"),
		},
		TypeCurrentDatetime: {DateTimePacket(time.Date(2026, 12, 20, 10, 2, 0, 0, time.UTC))},
		TypeNotice:          {NoticePacket("模式提示")},
	}
	out := f.FormatUserMessage(packets, "当前问题")
	for _, want := range []string{
		"<summaries ", retrieval.DescFallbackSummary, "更早的存量摘要",
		`id="sum-1"`, `parent="sum-parent"`, `topics="话题一,话题二"`,
		`cover_from="m-from"`, `cover_to="m-to"`, `created_at="2026-12-01 08:00"`,
		"<recent ", `id="r1"`, `role="user"`, "最近用户消息",
		`id="r2"`, `role="assistant"`, "最近助手回复",
		"<current_datetime>", "<notice>模式提示</notice>", "<user_query>当前问题</user_query>",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("formatted user message missing %q:\n%s", want, out)
		}
	}
	idx := func(s string) int { return strings.Index(out, s) }
	if !(idx("<summaries") >= 0 && idx("<summaries") < idx("<recent") &&
		idx("<recent") < idx("<current_datetime>") && idx("<current_datetime>") < idx("<notice>") &&
		idx("<notice>") < idx("<user_query>")) {
		t.Fatalf("block order must be summaries -> recent -> current_datetime -> notice -> user_query:\n%s", out)
	}
}

func TestBuildSummariesBlock_DescriptionOverrideAndDefault(t *testing.T) {
	// 空 Description 沿用默认 DescSummary
	def := buildSummariesBlock([]retrieval.ContextPacket{{
		ID: "s1", Type: TypeSummary, Text: "摘要正文", Meta: retrieval.SummaryMeta{
			SummaryID: "s1", SummaryText: "摘要正文", CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		},
	}})
	defGot := marshalBlock(t, def)
	if !strings.Contains(defGot, `description="`+retrieval.DescSummary+`"`) {
		t.Fatalf("empty Description should keep DescSummary: %s", defGot)
	}
	// 非空 Description 覆盖默认文案
	override := buildSummariesBlock([]retrieval.ContextPacket{{
		ID: "s2", Type: TypeSummary, Text: "兜底摘要", Meta: retrieval.SummaryMeta{
			SummaryID: "s2", SummaryText: "兜底摘要", Description: retrieval.DescFallbackSummary,
			CreatedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
		},
	}})
	got := marshalBlock(t, override)
	if !strings.Contains(got, `description="`+retrieval.DescFallbackSummary+`"`) {
		t.Fatalf("Description override missing: %s", got)
	}
	if strings.Contains(got, retrieval.DescSummary) {
		t.Fatalf("override should not leak default DescSummary: %s", got)
	}
}

func TestBuildRecentBlock_EmptyAndDefaults(t *testing.T) {
	if buildBlock(TypeRecent, nil) != nil {
		t.Fatal("empty recent should return nil block")
	}
	b := buildRecentBlock([]retrieval.ContextPacket{{ID: "r1", Type: TypeRecent, Text: "默认正文"}})
	if b == nil {
		t.Fatal("recent block should be built")
	}
	got := marshalBlock(t, b)
	for _, want := range []string{"<recent ", "默认正文", `id="r1"`, `role="user"`} {
		if !strings.Contains(got, want) {
			t.Errorf("recent block missing %q: %s", want, got)
		}
	}
}

func TestFormatUserMessage_ProfileItemsSorted(t *testing.T) {
	f := NewXMLFormatter()
	packets := map[string][]retrieval.ContextPacket{
		TypeProfile: {
			ProfilePacket("籍贯", "河南焦作", makeTime(2026, 8, 1)),
			ProfilePacket("称呼", "哥", makeTime(2026, 8, 7)),
			ProfilePacket("补充说明", "旧字段", makeTime(2026, 8, 1)),
		},
	}
	out := f.FormatUserMessage(packets, "你好")
	nameIdx := strings.Index(out, `key="称呼"`)
	hometownIdx := strings.Index(out, `key="籍贯"`)
	legacyIdx := strings.Index(out, `key="补充说明"`)
	if nameIdx < 0 || hometownIdx < 0 || legacyIdx < 0 {
		t.Fatalf("expected all fields in output: %s", out)
	}
	if nameIdx > hometownIdx {
		t.Errorf("identity layer should come first (称呼 before 籍贯): %s", out)
	}
	if legacyIdx < hometownIdx {
		t.Errorf("non-whitelist field should come last (补充说明 after 籍贯): %s", out)
	}
}

func TestBuildEventsBlock_FullAndIndex(t *testing.T) {
	items := []retrieval.ContextPacket{
		{ID: "e1", Type: TypeEvent, Meta: retrieval.EventMeta{
			EventID: "e1", Title: "驾照考取", Summary: "科三待补考", Mode: retrieval.EventModeFull,
			Score: 0.83, UpdatedAt: makeTime(2026, 11, 3), Pinned: true, MemoryCount: 1,
			Memories: []model.UserMemory{{
				ID: "m1", Topic: "学习计划", MemoryValue: "科三挂了",
				CreatedAt: makeTime(2026, 11, 3),
			}},
		}},
		{ID: "e2", Type: TypeEvent, Meta: retrieval.EventMeta{
			EventID: "e2", Title: "求职", Mode: retrieval.EventModeIndex,
		}},
	}

	got := marshalBlock(t, buildBlock(TypeEvent, items))
	for _, want := range []string{
		`<event id="e1" title="驾照考取" mode="full" score="0.83" updated="2026-11-03" memory_count="1" pinned="1">`,
		`<summary>科三待补考</summary>`,
		`<memory id="m1" topic="学习计划" date="2026年11月03日">科三挂了</memory>`,
		`<event id="e2" title="求职" mode="index"></event>`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
	if strings.Contains(got, `<summary></summary>`) {
		t.Errorf("index event must not render an empty summary: %s", got)
	}
}

func TestBuildEventsBlock_HitMode(t *testing.T) {
	items := []retrieval.ContextPacket{
		{ID: "e1", Type: TypeEvent, Meta: retrieval.EventMeta{
			EventID: "e1", Title: "回西安准备", Summary: "打包中",
			Mode: retrieval.EventModeHit,
			Memories: []model.UserMemory{{
				ID: "m1", MemoryValue: "科三挂了",
			}},
		}},
	}
	got := marshalBlock(t, buildBlock(TypeEvent, items))
	if !strings.Contains(got, `mode="hit"`) {
		t.Errorf("missing hit mode: %s", got)
	}
	if !strings.Contains(got, `<memory id="m1"`) {
		t.Errorf("hit mode should render memories: %s", got)
	}
	if strings.Contains(got, `carried=`) || strings.Contains(got, `miss=`) {
		t.Errorf("carried/miss markers are retired: %s", got)
	}
}
