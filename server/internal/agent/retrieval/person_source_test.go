package retrieval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
)

type personListCall struct {
	userID string
	limit  int
	offset int
}

type fakePersonActiveLister struct {
	rows          []model.Person
	err           error
	failOffset    int
	hasFailOffset bool
	calls         []personListCall
}

func (f *fakePersonActiveLister) ListActive(ctx context.Context, userID string, limit, offset int) ([]model.Person, error) {
	f.calls = append(f.calls, personListCall{userID: userID, limit: limit, offset: offset})
	if f.err != nil && (!f.hasFailOffset || offset == f.failOffset) {
		return nil, f.err
	}
	if offset >= len(f.rows) {
		return nil, nil
	}
	end := offset + limit
	if limit <= 0 || end > len(f.rows) {
		end = len(f.rows)
	}
	return append([]model.Person(nil), f.rows[offset:end]...), nil
}

type personFactsCall struct {
	userID    string
	personIDs []string
	perPerson int
}

type fakePersonFactsLister struct {
	data  map[string][]model.PersonFact
	err   error
	calls []personFactsCall
}

func (f *fakePersonFactsLister) ListActiveByPersonIDs(ctx context.Context, userID string, personIDs []string, perPerson int) (map[string][]model.PersonFact, error) {
	f.calls = append(f.calls, personFactsCall{
		userID:    userID,
		personIDs: append([]string(nil), personIDs...),
		perPerson: perPerson,
	})
	if f.err != nil {
		return nil, f.err
	}
	out := make(map[string][]model.PersonFact, len(personIDs))
	if perPerson <= 0 {
		return out, nil
	}
	for _, id := range personIDs {
		rows := f.data[id]
		if len(rows) > perPerson {
			rows = rows[:perPerson]
		}
		if len(rows) > 0 {
			out[id] = append([]model.PersonFact(nil), rows...)
		}
	}
	return out, nil
}

func personRow(id, name string, aliases ...string) model.Person {
	b, err := json.Marshal(aliases)
	if err != nil {
		panic(err)
	}
	return model.Person{
		ID:      id,
		UserID:  "u1",
		Name:    name,
		Aliases: string(b),
		Status:  model.PersonStatusActive,
	}
}

func personTimePtr(t time.Time) *time.Time { return &t }

func newPersonTestSource(t *testing.T, people *fakePersonActiveLister, facts *fakePersonFactsLister, cfg config.PersonConfig) *PersonSource {
	t.Helper()
	if facts == nil {
		facts = &fakePersonFactsLister{}
	}
	return NewPersonSource(people, facts, cfg)
}

func fetchOK(t *testing.T, src *PersonSource, userID, query string) ([]ContextPacket, []NearMissItem) {
	t.Helper()
	packets, near, err := src.Fetch(context.Background(), SearchOptions{UserID: userID, Query: query})
	if err != nil {
		t.Fatalf("Fetch(%q) error: %v", query, err)
	}
	return packets, near
}

func mustPanic(t *testing.T, name string, fn func()) {
	t.Helper()
	defer func() {
		if recover() == nil {
			t.Errorf("%s 应当 panic", name)
		}
	}()
	fn()
}

func TestPersonSource_IdentityAndConfigDefaults(t *testing.T) {
	mustPanic(t, "nil people", func() {
		NewPersonSource(nil, &fakePersonFactsLister{}, config.PersonConfig{})
	})
	mustPanic(t, "nil facts", func() {
		NewPersonSource(&fakePersonActiveLister{}, nil, config.PersonConfig{})
	})

	src := newPersonTestSource(t, &fakePersonActiveLister{}, nil, config.PersonConfig{})
	if src.Name() != PersonSourceName || PersonSourceName != "person" {
		t.Fatalf("Name()=%q PersonSourceName=%q", src.Name(), PersonSourceName)
	}
	if !src.EmbeddingFree() {
		t.Fatal("PersonSource 必须声明 EmbeddingFree()=true")
	}
	src.Warmup(context.Background(), nil) // 空实现，不 panic

	if src.cfg != config.DefaultPersonConfig() {
		t.Fatalf("零配置应使用默认值，got %+v want %+v", src.cfg, config.DefaultPersonConfig())
	}

	custom := newPersonTestSource(t, &fakePersonActiveLister{}, nil, config.PersonConfig{
		MaxCards: 2, MaxCandidates: 1, InjectFacts: 4,
		InjectBudgetChars: 100, FactQuoteMaxChars: 50,
		SummaryMaxRunes: 300, SummaryMinChars: 50,
	})
	if custom.cfg.MaxCards != 2 || custom.cfg.MaxCandidates != 1 || custom.cfg.InjectFacts != 4 ||
		custom.cfg.InjectBudgetChars != 100 || custom.cfg.FactQuoteMaxChars != 50 ||
		custom.cfg.SummaryMaxRunes != 300 || custom.cfg.SummaryMinChars != 50 {
		t.Fatalf("自定义配置未生效: %+v", custom.cfg)
	}
	if custom.cfg.CoreRelationsMax != config.PersonDefaultCoreRelationsMax ||
		custom.cfg.FactsPageSize != config.PersonDefaultFactsPageSize ||
		custom.cfg.TopicDedupeSim != config.PersonDefaultTopicDedupeSim {
		t.Fatalf("未指定字段应回落默认值: %+v", custom.cfg)
	}
}

func TestPersonSource_LoadActivePeople(t *testing.T) {
	t.Run("普通与空列表", func(t *testing.T) {
		empty := &fakePersonActiveLister{}
		src := newPersonTestSource(t, empty, nil, config.PersonConfig{})
		got, err := src.loadActivePeople(context.Background(), "u1")
		if err != nil || len(got) != 0 {
			t.Fatalf("空列表: %+v err=%v", got, err)
		}
		if len(empty.calls) != 1 || empty.calls[0] != (personListCall{userID: "u1", limit: 200, offset: 0}) {
			t.Fatalf("空列表调用参数不对: %+v", empty.calls)
		}

		one := &fakePersonActiveLister{rows: []model.Person{personRow("p1", "常勇")}}
		src1 := newPersonTestSource(t, one, nil, config.PersonConfig{})
		got, err = src1.loadActivePeople(context.Background(), "u1")
		if err != nil || len(got) != 1 || got[0].ID != "p1" {
			t.Fatalf("单人: %+v err=%v", got, err)
		}
		if len(one.calls) != 1 {
			t.Fatalf("不足一页只应请求一次: %+v", one.calls)
		}
	})

	t.Run("超过200张分页", func(t *testing.T) {
		lister := &fakePersonActiveLister{}
		for i := 0; i < 205; i++ {
			lister.rows = append(lister.rows, personRow(fmt.Sprintf("p%03d", i), fmt.Sprintf("成员%03d", i)))
		}
		src := newPersonTestSource(t, lister, nil, config.PersonConfig{})
		got, err := src.loadActivePeople(context.Background(), "u9")
		if err != nil || len(got) != 205 {
			t.Fatalf("分页加载数量不对: len=%d err=%v", len(got), err)
		}
		if got[0].ID != "p000" || got[204].ID != "p204" {
			t.Fatalf("顺序不对: first=%s last=%s", got[0].ID, got[204].ID)
		}
		if len(lister.calls) != 2 {
			t.Fatalf("205 条应请求 2 页，got %d: %+v", len(lister.calls), lister.calls)
		}
		if lister.calls[0] != (personListCall{userID: "u9", limit: 200, offset: 0}) ||
			lister.calls[1] != (personListCall{userID: "u9", limit: 200, offset: 200}) {
			t.Fatalf("分页参数不对: %+v", lister.calls)
		}
	})

	t.Run("错误传播", func(t *testing.T) {
		sentinel := errors.New("db down")
		lister := &fakePersonActiveLister{err: sentinel}
		src := newPersonTestSource(t, lister, nil, config.PersonConfig{})
		got, err := src.loadActivePeople(context.Background(), "u1")
		if got != nil || !errors.Is(err, sentinel) {
			t.Fatalf("loadActivePeople 错误未原样返回: got=%+v err=%v", got, err)
		}

		// 第二页失败时丢弃已加载的半份结果并返回错误。
		rows := make([]model.Person, 0, 205)
		for i := 0; i < 205; i++ {
			rows = append(rows, personRow(fmt.Sprintf("p%03d", i), fmt.Sprintf("成员%03d", i)))
		}
		second := &fakePersonActiveLister{rows: rows, err: sentinel, failOffset: 200, hasFailOffset: true}
		src2 := newPersonTestSource(t, second, nil, config.PersonConfig{})
		got, err = src2.loadActivePeople(context.Background(), "u1")
		if got != nil || !errors.Is(err, sentinel) || len(second.calls) != 2 {
			t.Fatalf("第二页失败应返回错误并丢弃结果: got=%d err=%v calls=%d", len(got), err, len(second.calls))
		}

		packets, near, err := src.Fetch(context.Background(), SearchOptions{UserID: "u1", Query: "常勇"})
		if !errors.Is(err, sentinel) || packets != nil || near != nil ||
			!strings.Contains(err.Error(), "person source: list active people") {
			t.Fatalf("Fetch 应带上下文包装 people 错误: pkts=%+v near=%+v err=%v", packets, near, err)
		}
	})
}

func TestPersonSource_AliasHelpers(t *testing.T) {
	asciiCases := []struct {
		in      string
		wantOK  bool
		wantCnt int
	}{
		{"", false, 0},
		{"   ", false, 0},
		{"anna", true, 4},
		{"a b", true, 2},
		{"c1", true, 1},
		{"123", false, 0},
		{"安娜", false, 0},
		{"anna2", true, 4},
		{"an-na", false, 0},
		{"  sam ", true, 3},
		{"a\tb", false, 0},
	}
	for _, tc := range asciiCases {
		ok, cnt := isASCIICandidateAlias(tc.in)
		if ok != tc.wantOK || cnt != tc.wantCnt {
			t.Errorf("isASCIICandidateAlias(%q) = (%v,%d), want (%v,%d)", tc.in, ok, cnt, tc.wantOK, tc.wantCnt)
		}
	}

	matchCases := []struct {
		in   string
		want bool
	}{
		{"", false},
		{"   ", false},
		{"勇", false},
		{"常勇", true},
		{"a", false},
		{"an", false},
		{"he", false},
		{"is", false},
		{"abc", true},
		{"a1", false},
		{"a1b", true},
		{"a12", false},
		{"a b c", true},
		{"1234", true},
		{"anna", true},
		{"弟弟", false},
		{"爸爸", false},
		{"the", false},
		{"mom", false},
		{"中文", true},
		{"我弟", true},
	}
	for _, tc := range matchCases {
		if got := validMatchAlias(tc.in); got != tc.want {
			t.Errorf("validMatchAlias(%q)=%v, want %v", tc.in, got, tc.want)
		}
	}

	for _, b := range []byte{'a', 'z', 'A', 'Z', '0', '9', ' ', '_', '-', 0xC3} {
		want := (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9')
		if got := asciiWordByte(b); got != want {
			t.Errorf("asciiWordByte(%q)=%v want %v", b, got, want)
		}
	}

	t.Run("scanAliasOccurrences边界与消费", func(t *testing.T) {
		scan := func(q, alias string, consumed []bool) []int {
			var out []int
			scanAliasOccurrences(q, alias, consumed, &out)
			return out
		}
		if got := scan("小安泽", "", nil); len(got) != 0 {
			t.Fatalf("空别名不应命中: %v", got)
		}
		if got := scan("安", "安泽", nil); len(got) != 0 {
			t.Fatalf("别名过长不应命中: %v", got)
		}
		if got := scan("小安泽", "安泽", make([]bool, len("小安泽"))); len(got) != 1 || got[0] != 3 {
			t.Fatalf("中文别名应命中: %v", got)
		}
		// consumed span 阻止重叠命中。
		consumed := make([]bool, len("小安泽"))
		consumed[3] = true
		if got := scan("小安泽", "安泽", consumed); len(got) != 0 {
			t.Fatalf("已消费 span 不应重复命中: %v", got)
		}
		// 重叠扫描：第一次命中吃掉 span，第二次重叠被拦。
		overlap := make([]bool, len("常常常"))
		if got := scan("常常常", "常常", overlap); len(got) != 1 || got[0] != 0 {
			t.Fatalf("重叠出现只应保留一次: %v", got)
		}
		if got := scan("annabelle", "anna", make([]bool, len("annabelle"))); len(got) != 0 {
			t.Fatalf("右侧 ASCII 边界应拦截: %v", got)
		}
		if got := scan("xanna", "anna", make([]bool, len("xanna"))); len(got) != 0 {
			t.Fatalf("左侧 ASCII 边界应拦截: %v", got)
		}
		if got := scan("anna!", "anna", make([]bool, len("anna!"))); len(got) != 1 || got[0] != 0 {
			t.Fatalf("标点边界应命中: %v", got)
		}
		if got := scan("anna anna", "anna", make([]bool, len("anna anna"))); len(got) != 2 || got[0] != 0 || got[1] != 5 {
			t.Fatalf("多处出现都应命中: %v", got)
		}
	})
}

func TestPersonSource_Fetch_BasicMetaAndNoHit(t *testing.T) {
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	p1 := personRow("p1", "常勇", "CJX", "常姣")
	p1.Circle = "家人"
	p1.Relation = "CJ（常姣）的弟弟"
	p1.Summary = "常勇是 CJ（常姣）的弟弟"
	p1.LastMentionedAt = personTimePtr(base.Add(2 * time.Hour))
	p1.UpdatedAt = base

	people := &fakePersonActiveLister{rows: []model.Person{p1}}
	f1 := model.PersonFact{ID: "f1", PersonID: "p1", Quote: "常勇是常姣的弟弟", Topic: "家庭", SaidAt: base.Add(time.Hour)}
	f2 := model.PersonFact{ID: "f2", PersonID: "p1", Quote: "下午和常勇一起打扫", Topic: "社交", SaidAt: base}
	f3 := model.PersonFact{ID: "f3", PersonID: "p1", Quote: "更早的事实", Topic: "其它", SaidAt: base.Add(-time.Hour)}
	facts := &fakePersonFactsLister{data: map[string][]model.PersonFact{"p1": {f1, f2, f3}}}

	src := newPersonTestSource(t, people, facts, config.PersonConfig{InjectFacts: 2})
	packets, near := fetchOK(t, src, "u1", "今天和常勇聊了聊")
	if len(near) != 0 {
		t.Fatalf("唯一命中不应有 NearMiss: %+v", near)
	}
	if len(packets) != 1 {
		t.Fatalf("期望 1 张卡，got %d: %+v", len(packets), packets)
	}
	pkt := packets[0]
	if pkt.ID != "p1" || pkt.Type != PersonSourceName || pkt.Score != 0 {
		t.Fatalf("packet 头字段不对: %+v", pkt)
	}
	meta, ok := pkt.Meta.(PersonMeta)
	if !ok {
		t.Fatalf("Meta 类型应为 PersonMeta，got %T", pkt.Meta)
	}
	if meta.PersonID != "p1" || meta.Name != "常勇" || meta.Circle != "家人" ||
		meta.Relation != "CJ（常姣）的弟弟" || meta.Summary != p1.Summary ||
		meta.AmbiguousVia != "" || !meta.UpdatedAt.Equal(p1.UpdatedAt) {
		t.Fatalf("PersonMeta 字段不对: %+v", meta)
	}
	if len(meta.Aliases) != 2 || meta.Aliases[0] != "CJX" || meta.Aliases[1] != "常姣" {
		t.Fatalf("Aliases 不对: %+v", meta.Aliases)
	}
	if len(meta.Facts) != 2 {
		t.Fatalf("facts 应按 InjectFacts=2 截断: %+v", meta.Facts)
	}
	if !meta.Facts[0].SaidAt.Equal(f1.SaidAt) || meta.Facts[0].Topic != "家庭" || meta.Facts[0].Quote != f1.Quote ||
		!meta.Facts[1].SaidAt.Equal(f2.SaidAt) || meta.Facts[1].Topic != "社交" || meta.Facts[1].Quote != f2.Quote {
		t.Fatalf("fact 映射不对: %+v", meta.Facts)
	}
	if pkt.Text != personTraceText(meta) || !strings.Contains(pkt.Text, "常勇") ||
		!strings.Contains(pkt.Text, "家人") || !strings.Contains(pkt.Text, "CJ（常姣）的弟弟") {
		t.Fatalf("trace Text 不对: %q", pkt.Text)
	}
	if strings.Contains(pkt.Text, f1.Quote) {
		t.Fatalf("trace Text 不应带 facts 原文: %q", pkt.Text)
	}
	if len(facts.calls) != 1 {
		t.Fatalf("facts 应批量加载一次: %+v", facts.calls)
	}
	call := facts.calls[0]
	if call.userID != "u1" || call.perPerson != 2 || len(call.personIDs) != 1 || call.personIDs[0] != "p1" {
		t.Fatalf("facts 调用参数不对: %+v", call)
	}
	if len(people.calls) != 1 || people.calls[0].userID != "u1" {
		t.Fatalf("people 应按 user scope 加载: %+v", people.calls)
	}

	// 别名规范化命中（大写 CJX → cjx）。
	packets, _ = fetchOK(t, src, "u1", "CJX最近怎么样")
	if len(packets) != 1 || packets[0].ID != "p1" {
		t.Fatalf("别名大写应命中: %+v", packets)
	}

	// 非命中不发射、不查 facts。
	callsBefore := len(facts.calls)
	if pkts, near := fetchOK(t, src, "u1", "今天天气不错"); len(pkts) != 0 || len(near) != 0 {
		t.Fatalf("未命中应无输出: %+v %+v", pkts, near)
	}
	if len(facts.calls) != callsBefore {
		t.Fatalf("未命中不应查询 facts: calls=%d", len(facts.calls))
	}

	// 空 query / 空 userID 在查库前直接返回。
	peopleBefore := len(people.calls)
	for _, tc := range []struct{ uid, q string }{
		{"u1", "   "},
		{"", "常勇"},
	} {
		if pkts, near := fetchOK(t, src, tc.uid, tc.q); len(pkts) != 0 || len(near) != 0 {
			t.Fatalf("空输入不应输出: %+v %+v", pkts, near)
		}
	}
	if len(people.calls) != peopleBefore {
		t.Fatalf("空输入不应加载人物卡: %d -> %d", peopleBefore, len(people.calls))
	}

	// 用户没有 active 卡：直接返回空，不误报错。
	emptyPeople := &fakePersonActiveLister{}
	emptySrc := newPersonTestSource(t, emptyPeople, nil, config.PersonConfig{})
	if pkts, near := fetchOK(t, emptySrc, "u1", "常勇"); len(pkts) != 0 || len(near) != 0 || len(emptyPeople.calls) != 1 {
		t.Fatalf("无 active 卡应返回空: pkts=%+v near=%+v calls=%d", pkts, near, len(emptyPeople.calls))
	}

	// 所有名字/别名都被门槛过滤（单字、停用词）→ 别名表为空，不发射。
	noAlias := &fakePersonActiveLister{rows: []model.Person{
		personRow("p_single", "乔"),
		personRow("p_stop", "弟弟", "爸爸", "the"),
	}}
	noAliasSrc := newPersonTestSource(t, noAlias, nil, config.PersonConfig{})
	if pkts, near := fetchOK(t, noAliasSrc, "u1", "弟弟说乔爸爸 the"); len(pkts) != 0 || len(near) != 0 || len(noAlias.calls) != 1 {
		t.Fatalf("无有效匹配别名应返回空: pkts=%+v near=%+v calls=%d", pkts, near, len(noAlias.calls))
	}

	// 损坏 aliases 只跳过别名，主名仍可用；Meta.Aliases 为空。
	bad := model.Person{ID: "pb", UserID: "u1", Name: "老王", Aliases: "{bad", Status: model.PersonStatusActive}
	badSrc := newPersonTestSource(t, &fakePersonActiveLister{rows: []model.Person{bad}}, nil, config.PersonConfig{})
	packets, _ = fetchOK(t, badSrc, "u1", "老王来了")
	if len(packets) != 1 {
		t.Fatalf("损坏 aliases 不应影响主名命中: %+v", packets)
	}
	bm := packets[0].Meta.(PersonMeta)
	if len(bm.Aliases) != 0 || bm.Name != "老王" {
		t.Fatalf("损坏 aliases 应按空列表返回: %+v", bm)
	}
	if packets[0].Text == "" {
		t.Fatal("trace Text 不应为空")
	}
}

func TestPersonSource_Fetch_LongestFirstAndSpanConsumption(t *testing.T) {
	t.Run("最长优先并吃掉span", func(t *testing.T) {
		people := &fakePersonActiveLister{rows: []model.Person{
			personRow("p1", "安泽"),
			personRow("p2", "小安泽"),
		}}
		src := newPersonTestSource(t, people, nil, config.PersonConfig{})
		packets, _ := fetchOK(t, src, "u1", "小安泽来了")
		if len(packets) != 1 || packets[0].ID != "p2" {
			t.Fatalf("小安泽片段不应再命中安泽: %+v", packets)
		}

		// 别名互相包含：常姣姣吃掉常姣。
		people2 := &fakePersonActiveLister{rows: []model.Person{
			personRow("p1", "常姣"),
			personRow("p2", "常姣姣"),
		}}
		src2 := newPersonTestSource(t, people2, nil, config.PersonConfig{})
		packets, _ = fetchOK(t, src2, "u1", "常姣姣今天")
		if len(packets) != 1 || packets[0].ID != "p2" {
			t.Fatalf("常姣姣片段不应再命中常姣: %+v", packets)
		}

		// 不重叠的两次出现各自命中、按起始位置排序。
		packets, _ = fetchOK(t, src2, "u1", "常姣和小常姣姣")
		if len(packets) != 2 || packets[0].ID != "p1" || packets[1].ID != "p2" {
			t.Fatalf("不重叠出现应各命中一张并按起始位置排序: %+v", packets)
		}
	})

	t.Run("同人多别名只留一张取首次位置", func(t *testing.T) {
		people := &fakePersonActiveLister{rows: []model.Person{
			personRow("p1", "常勇", "CJX"),
			personRow("p2", "乐乐"),
		}}
		src := newPersonTestSource(t, people, nil, config.PersonConfig{})
		packets, _ := fetchOK(t, src, "u1", "常勇和CJX都来了，常勇又说了一遍")
		if len(packets) != 1 || packets[0].ID != "p1" {
			t.Fatalf("同人多别名/多处出现只应保留一张: %+v", packets)
		}

		packets, _ = fetchOK(t, src, "u1", "乐乐说CJX和常勇")
		if len(packets) != 2 || packets[0].ID != "p2" || packets[1].ID != "p1" {
			t.Fatalf("应按首次出现顺序输出: %+v", packets)
		}
	})

	t.Run("不重叠片段跨人", func(t *testing.T) {
		people := &fakePersonActiveLister{rows: []model.Person{
			personRow("p1", "安泽"),
			personRow("p2", "小安泽"),
		}}
		src := newPersonTestSource(t, people, nil, config.PersonConfig{})
		packets, _ := fetchOK(t, src, "u1", "安泽和小安泽")
		if len(packets) != 2 || packets[0].ID != "p1" || packets[1].ID != "p2" {
			t.Fatalf("前一个安泽与后一个小安泽都应命中: %+v", packets)
		}
	})

	t.Run("唯一命中超过max_cards截断", func(t *testing.T) {
		people := &fakePersonActiveLister{rows: []model.Person{
			personRow("p_le", "乐乐"),
			personRow("p_az", "安泽"),
		}}
		src := newPersonTestSource(t, people, nil, config.PersonConfig{MaxCards: 1})
		packets, near := fetchOK(t, src, "u1", "乐乐和安泽")
		if len(packets) != 1 || packets[0].ID != "p_le" || len(near) != 0 {
			t.Fatalf("唯一命中超槽位应截断且不记 NearMiss: pkts=%+v near=%+v", packets, near)
		}
	})
}

func TestPersonSource_Fetch_ASCIIAndMixedBoundaries(t *testing.T) {
	people := &fakePersonActiveLister{rows: []model.Person{
		personRow("p_anna", "Anna"),
		personRow("p_sam", "Sam"),
		personRow("p_ana", "Ana"),
		personRow("p_mix", "abc安"),
		personRow("p_short", "Jo"),
		personRow("p_cn1", "乔"),
	}}
	src := newPersonTestSource(t, people, nil, config.PersonConfig{})

	hit := func(query string, wantIDs ...string) {
		t.Helper()
		packets, _ := fetchOK(t, src, "u1", query)
		if len(packets) != len(wantIDs) {
			t.Fatalf("query %q: got %d packets %+v, want %v", query, len(packets), packets, wantIDs)
		}
		for i, id := range wantIDs {
			if packets[i].ID != id {
				t.Fatalf("query %q: packet[%d]=%s want %s", query, i, packets[i].ID, id)
			}
		}
	}

	hit("anna", "p_anna")
	hit("今天ANNA来了", "p_anna")
	hit("ＡＮＮＡ最近", "p_anna")  // 全角→半角 + 小写归一
	hit("安娜和小安泽")            // 两个人名都不存在
	hit("annabelle")         // Anna/Ana 右侧都被 ASCII 字母挡住
	hit("banana")            // Ana 左侧被 ASCII 字母挡住
	hit("anna2")             // 数字也算 ASCII 词字符
	hit("anna!", "p_anna")   // 标点边界放行
	hit("和anna聊天", "p_anna") // 中文边界放行
	hit("用户sam中文", "p_sam")
	hit("sam's", "p_sam")
	hit("xSam")          // 左侧 ASCII 字母挡住
	hit("sam2")          // 右侧数字挡住
	hit("sam ", "p_sam") // trim 后命中
	hit("abc安好", "p_mix")
	hit("xabc安")         // 混合别名左侧仍受 ASCII 边界限制
	hit("乔")             // 单字主名不参与匹配（v1 门槛 ≥2 rune）
	hit("jo", "p_short") // 2 字母 ASCII 别名/主名参与匹配
	hit("x安娜")           // 未知中文名不命中
}

func TestPersonSource_Fetch_AmbiguitySortingAndSlots(t *testing.T) {
	base := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)
	pa := personRow("p_a", "吴一", "小吴")
	pa.LastMentionedAt = personTimePtr(base.Add(time.Hour))
	pa.UpdatedAt = base
	pb := personRow("p_b", "吴二", "小吴")
	pb.UpdatedAt = base.Add(2 * time.Hour) // LastMentionedAt 为空回落 UpdatedAt
	pc := personRow("p_c", "吴三", "小吴")
	pc.UpdatedAt = base.Add(2 * time.Hour) // 与 pb 同时间，id 倒序 p_c 在前
	pUnique := personRow("p_u", "吴四")
	pUnique.UpdatedAt = base

	people := &fakePersonActiveLister{rows: []model.Person{pa, pb, pc, pUnique}}

	t.Run("默认排序与字段", func(t *testing.T) {
		facts := &fakePersonFactsLister{}
		src := newPersonTestSource(t, people, facts, config.PersonConfig{})
		packets, near := fetchOK(t, src, "u1", "小吴来了")
		if len(near) != 0 {
			t.Fatalf("默认配置 3 候选全放得下，不应有 NearMiss: %+v", near)
		}
		if len(packets) != 3 {
			t.Fatalf("期望 3 张歧义候选，got %d", len(packets))
		}
		wantOrder := []string{"p_c", "p_b", "p_a"}
		for i, id := range wantOrder {
			if packets[i].ID != id {
				t.Fatalf("歧义组排序错误: got %s want %s", packets[i].ID, id)
			}
			meta := packets[i].Meta.(PersonMeta)
			if meta.AmbiguousVia != "小吴" {
				t.Fatalf("歧义候选应带 AmbiguousVia=小吴: %+v", meta)
			}
			if len(meta.Facts) != 0 {
				t.Fatalf("歧义候选不注入 facts: %+v", meta)
			}
			if !strings.Contains(packets[i].Text, "ambiguous_via=小吴") {
				t.Fatalf("trace Text 应带 ambiguous_via: %q", packets[i].Text)
			}
		}
		if len(facts.calls) != 0 {
			t.Fatalf("只有歧义候选时不应查询 facts: %+v", facts.calls)
		}
	})

	t.Run("max_candidates截断记NearMiss", func(t *testing.T) {
		src := newPersonTestSource(t, people, nil, config.PersonConfig{MaxCandidates: 2})
		packets, near := fetchOK(t, src, "u1", "小吴来了")
		if len(packets) != 2 || packets[0].ID != "p_c" || packets[1].ID != "p_b" {
			t.Fatalf("max_candidates=2 应取前两名: %+v", packets)
		}
		if len(near) != 1 {
			t.Fatalf("超出候选应记 1 条 NearMiss: %+v", near)
		}
		nm := near[0]
		if nm.ID != "小吴" || nm.Reason != "ambiguous_alias" || nm.Text != `{"id":"p_a","name":"吴一"}` {
			t.Fatalf("NearMiss 字段不对: %+v", nm)
		}
	})

	t.Run("唯一命中优先且不挤掉", func(t *testing.T) {
		facts := &fakePersonFactsLister{}
		src := newPersonTestSource(t, people, facts, config.PersonConfig{MaxCards: 2})
		packets, near := fetchOK(t, src, "u1", "小吴和吴四")
		if len(packets) != 2 {
			t.Fatalf("max_cards=2 应返回唯一命中 + 1 张歧义候选: %+v", packets)
		}
		if packets[0].ID != "p_u" || packets[0].Meta.(PersonMeta).AmbiguousVia != "" {
			t.Fatalf("唯一命中应排第一且不带 AmbiguousVia: %+v", packets[0])
		}
		if packets[1].ID != "p_c" || packets[1].Meta.(PersonMeta).AmbiguousVia != "小吴" {
			t.Fatalf("剩余槽位给最高优先级歧义候选: %+v", packets[1])
		}
		if len(near) != 2 || near[0].Text != `{"id":"p_b","name":"吴二"}` || near[1].Text != `{"id":"p_a","name":"吴一"}` {
			t.Fatalf("放不下的歧义候选按组内顺序记 NearMiss: %+v", near)
		}
		if len(facts.calls) != 1 || len(facts.calls[0].personIDs) != 1 || facts.calls[0].personIDs[0] != "p_u" {
			t.Fatalf("只应对唯一命中加载 facts: %+v", facts.calls)
		}

		// max_cards=1 时唯一命中占满，所有歧义候选进 NearMiss。
		src1 := newPersonTestSource(t, people, &fakePersonFactsLister{}, config.PersonConfig{MaxCards: 1})
		packets, near = fetchOK(t, src1, "u1", "小吴和吴四")
		if len(packets) != 1 || packets[0].ID != "p_u" || len(near) != 3 {
			t.Fatalf("max_cards=1: pkts=%+v near=%+v", packets, near)
		}
	})

	t.Run("歧义组排除已唯一命中卡", func(t *testing.T) {
		pu1 := personRow("pu1", "吴一", "小吴")
		pu2 := personRow("pu2", "吴二", "小吴")
		psrc := newPersonTestSource(t, &fakePersonActiveLister{rows: []model.Person{pu1, pu2}}, &fakePersonFactsLister{}, config.PersonConfig{})
		packets, near := fetchOK(t, psrc, "u1", "吴一和小吴")
		if len(near) != 0 {
			t.Fatalf("排除已唯一命中后不应有 NearMiss: %+v", near)
		}
		if len(packets) != 2 {
			t.Fatalf("应返回唯一命中 + 剩余歧义候选: %+v", packets)
		}
		if packets[0].ID != "pu1" || packets[0].Meta.(PersonMeta).AmbiguousVia != "" {
			t.Fatalf("pu1 应以唯一命中身份出现: %+v", packets[0])
		}
		if packets[1].ID != "pu2" || packets[1].Meta.(PersonMeta).AmbiguousVia != "小吴" {
			t.Fatalf("歧义组应排除 pu1: %+v", packets[1])
		}

		// 组内全部已被唯一命中 → 整个歧义组跳过。
		packets, near = fetchOK(t, psrc, "u1", "吴一和吴二和小吴")
		if len(near) != 0 || len(packets) != 2 {
			t.Fatalf("组内全被唯一命中应跳过该组: pkts=%+v near=%+v", packets, near)
		}
		for _, pkt := range packets {
			if pkt.Meta.(PersonMeta).AmbiguousVia != "" {
				t.Fatalf("不应出现歧义标记: %+v", pkt)
			}
		}
	})

	t.Run("跨歧义组同一人只保留首次", func(t *testing.T) {
		px := personRow("px", "吴一", "小吴", "阿吴")
		px.LastMentionedAt = personTimePtr(base.Add(9 * time.Hour))
		py := personRow("py", "吴二", "小吴")
		py.UpdatedAt = base
		pz := personRow("pz", "吴三", "阿吴")
		pz.UpdatedAt = base
		xsrc := newPersonTestSource(t, &fakePersonActiveLister{rows: []model.Person{px, py, pz}}, nil, config.PersonConfig{})
		packets, near := fetchOK(t, xsrc, "u1", "小吴和阿吴")
		if len(near) != 0 {
			t.Fatalf("不应有 NearMiss: %+v", near)
		}
		if len(packets) != 3 {
			t.Fatalf("同一人跨歧义组只应保留一张，got %d: %+v", len(packets), packets)
		}
		seen := map[string]string{}
		for _, pkt := range packets {
			id := pkt.ID
			if _, dup := seen[id]; dup {
				t.Fatalf("人物 %s 重复输出: %+v", id, packets)
			}
			seen[id] = pkt.Meta.(PersonMeta).AmbiguousVia
		}
		if seen["px"] != "小吴" || seen["py"] != "小吴" || seen["pz"] != "阿吴" {
			t.Fatalf("首次位置/歧义别名不对: %+v", seen)
		}
		if packets[0].ID != "px" || packets[1].ID != "py" || packets[2].ID != "pz" {
			t.Fatalf("输出顺序应为首次出现顺序: %+v", packets)
		}
	})
}

func TestPersonSource_Fetch_FactsLoading(t *testing.T) {
	base := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	p1 := personRow("p1", "常勇")
	p2 := personRow("p2", "吴二", "小吴")
	p2.UpdatedAt = base.Add(2 * time.Hour)
	p3 := personRow("p3", "吴三", "小吴")
	p3.UpdatedAt = base

	people := &fakePersonActiveLister{rows: []model.Person{p1, p2, p3}}
	facts := &fakePersonFactsLister{data: map[string][]model.PersonFact{
		"p1": {
			{ID: "f1", PersonID: "p1", Quote: "q1", Topic: "家庭", SaidAt: base},
			{ID: "f2", PersonID: "p1", Quote: "q2", Topic: "社交", SaidAt: base.Add(-time.Hour)},
			{ID: "f3", PersonID: "p1", Quote: "q3", Topic: "其它", SaidAt: base.Add(-2 * time.Hour)},
			{ID: "f4", PersonID: "p1", Quote: "q4", Topic: "其它", SaidAt: base.Add(-3 * time.Hour)},
		},
		"p2": {
			{ID: "x1", PersonID: "p2", Quote: "歧义卡不应加载", Topic: "社交", SaidAt: base},
		},
	}}

	// 默认 InjectFacts=3。
	srcDefault := newPersonTestSource(t, people, facts, config.PersonConfig{})
	packets, _ := fetchOK(t, srcDefault, "u1", "常勇和小吴")
	if len(packets) != 3 {
		t.Fatalf("期望 1 唯一 + 2 歧义: %+v", packets)
	}
	if packets[0].ID != "p1" {
		t.Fatalf("唯一命中应最先输出: %+v", packets)
	}
	meta := packets[0].Meta.(PersonMeta)
	if len(meta.Facts) != 3 || meta.Facts[0].Quote != "q1" || meta.Facts[2].Quote != "q3" {
		t.Fatalf("默认应取最近 3 条 facts: %+v", meta.Facts)
	}
	if call := facts.calls[len(facts.calls)-1]; call.perPerson != 3 || call.userID != "u1" ||
		len(call.personIDs) != 1 || call.personIDs[0] != "p1" {
		t.Fatalf("默认 facts 加载参数不对: %+v", call)
	}
	for _, pkt := range packets[1:] {
		if len(pkt.Meta.(PersonMeta).Facts) != 0 {
			t.Fatalf("歧义候选不应带 facts: %+v", pkt)
		}
	}

	// facts 查询失败向上返回错误（带语境），不静默降级成无 facts 的卡。
	srcErr := newPersonTestSource(t, people, &fakePersonFactsLister{err: errors.New("facts db down")}, config.PersonConfig{})
	packets, near, err := srcErr.Fetch(context.Background(), SearchOptions{UserID: "u1", Query: "常勇"})
	if err == nil || !strings.Contains(err.Error(), "person source: load facts") {
		t.Fatalf("facts 错误应向上包装返回: err=%v", err)
	}
	if packets != nil || near != nil {
		t.Fatalf("facts 错误时不应返回半成品: pkts=%+v near=%+v", packets, near)
	}

	// 负数 InjectFacts（跳过 facts 加载，不调用 facts lister）。
	noFacts := &fakePersonFactsLister{err: errors.New("不应被调用")}
	srcSkip := newPersonTestSource(t, people, noFacts, config.PersonConfig{InjectFacts: -1})
	packets, _ = fetchOK(t, srcSkip, "u1", "常勇")
	if len(packets) != 1 || len(packets[0].Meta.(PersonMeta).Facts) != 0 {
		t.Fatalf("InjectFacts<=0 应跳过 facts: %+v", packets)
	}
	if len(noFacts.calls) != 0 {
		t.Fatalf("InjectFacts<=0 不应调用 facts lister: %+v", noFacts.calls)
	}

	// maxCards 为负的极端配置：不选任何卡，歧义候选全部记 NearMiss。
	neg := newPersonTestSource(t, people, nil, config.PersonConfig{MaxCards: -1})
	packets, near = fetchOK(t, neg, "u1", "小吴")
	if len(packets) != 0 || len(near) != 2 {
		t.Fatalf("极端 maxCards 配置应只记 NearMiss: pkts=%+v near=%+v", packets, near)
	}
}

func TestPersonSource_Fetch_PaginationOver200(t *testing.T) {
	base := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	lister := &fakePersonActiveLister{}
	for i := 0; i < 205; i++ {
		row := personRow(fmt.Sprintf("p%03d", i), fmt.Sprintf("成员%03d", i))
		row.UpdatedAt = base.Add(time.Duration(i) * time.Minute)
		lister.rows = append(lister.rows, row)
	}
	lister.rows[0].Aliases = `["老友"]`
	lister.rows[204].Aliases = `["老友"]`

	src := newPersonTestSource(t, lister, nil, config.PersonConfig{})
	packets, _ := fetchOK(t, src, "u1", "找成员204")
	if len(packets) != 1 || packets[0].ID != "p204" {
		t.Fatalf("第 2 页人物应可见: %+v", packets)
	}
	if len(lister.calls) != 2 || lister.calls[0].offset != 0 || lister.calls[1].offset != 200 {
		t.Fatalf("应分页加载全部 active 卡: %+v", lister.calls)
	}

	packets, near := fetchOK(t, src, "u1", "老友来了")
	if len(near) != 0 || len(packets) != 2 {
		t.Fatalf("跨页同名别名应形成歧义组: pkts=%+v near=%+v", packets, near)
	}
	if packets[0].ID != "p204" || packets[1].ID != "p000" {
		t.Fatalf("跨页歧义组应按最近更新倒序: %+v", packets)
	}
	for _, pkt := range packets {
		if pkt.Meta.(PersonMeta).AmbiguousVia != "老友" {
			t.Fatalf("跨页歧义候选应带 AmbiguousVia: %+v", pkt)
		}
	}
}

func TestPersonSource_NearMissAndTraceText(t *testing.T) {
	nm := ambiguousNearMiss("小吴", model.Person{ID: "p1", Name: "吴一"})
	if nm.ID != "小吴" || nm.Text != `{"id":"p1","name":"吴一"}` || nm.Reason != "ambiguous_alias" || nm.VectorScore != 0 {
		t.Fatalf("ambiguousNearMiss 短文本不对: %+v", nm)
	}
	longName := strings.Repeat("长", 200)
	nmLong := ambiguousNearMiss("老友", model.Person{ID: "p2", Name: longName})
	full := `{"id":"p2","name":"` + longName + `"}`
	wantText := string([]rune(full)[:120]) + "..."
	if nmLong.Text != wantText || utf8.RuneCountInString(nmLong.Text) != 123 || !strings.HasSuffix(nmLong.Text, "...") {
		t.Fatalf("ambiguousNearMiss 长文本应按 120 rune 截断: gotLen=%d text=%q", utf8.RuneCountInString(nmLong.Text), nmLong.Text)
	}

	traceCases := []struct {
		name string
		meta PersonMeta
		want string
	}{
		{
			"全字段",
			PersonMeta{Name: "常勇", Circle: "家人", Relation: "CJ 的弟弟", AmbiguousVia: "小吴", Summary: "摘要"},
			"常勇 · 家人 · CJ 的弟弟 · ambiguous_via=小吴 · 摘要",
		},
		{
			"仅名字",
			PersonMeta{Name: "常勇"},
			"常勇",
		},
		{
			"summary超60截断",
			PersonMeta{Name: "常勇", Summary: strings.Repeat("字", 80)},
			"常勇 · " + strings.Repeat("字", 60),
		},
	}
	for _, tc := range traceCases {
		if got := personTraceText(tc.meta); got != tc.want {
			t.Errorf("%s: personTraceText=%q want %q", tc.name, got, tc.want)
		}
	}

	// personRecency: LastMentionedAt 优先（零值回落 UpdatedAt）。
	upd := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	mention := upd.Add(2 * time.Hour)
	zero := time.Time{}
	if got := personRecency(model.Person{UpdatedAt: upd}); !got.Equal(upd) {
		t.Fatalf("nil last_mentioned_at 应回落 UpdatedAt: %v", got)
	}
	if got := personRecency(model.Person{UpdatedAt: upd, LastMentionedAt: &zero}); !got.Equal(upd) {
		t.Fatalf("零值 last_mentioned_at 应回落 UpdatedAt: %v", got)
	}
	if got := personRecency(model.Person{UpdatedAt: upd, LastMentionedAt: &mention}); !got.Equal(mention) {
		t.Fatalf("非零 last_mentioned_at 应优先: %v", got)
	}

	// sortAliasCards: 时间倒序，同时间 id 倒序。
	cards := []personAliasCard{
		{id: "b", recAt: upd},
		{id: "a", recAt: upd},
		{id: "c", recAt: mention},
	}
	sortAliasCards(cards)
	if cards[0].id != "c" || cards[1].id != "b" || cards[2].id != "a" {
		t.Fatalf("sortAliasCards 排序不对: %+v", cards)
	}
}

func TestPersonSource_ChangYongBadcaseAndResourceInject(t *testing.T) {
	base := time.Date(2026, 12, 27, 5, 16, 42, 0, time.UTC)
	p1 := personRow("p_cy", "常勇", "CJ", "常姣")
	p1.Circle = "家人"
	p1.Relation = "CJ（常姣）的弟弟"
	p1.Summary = "常勇是 CJ（常姣）的弟弟，乐乐的爱人、小安泽的爸爸。"
	p1.UpdatedAt = base
	p2 := personRow("p_w1", "吴一", "小吴")
	p2.Circle = "同事"
	p2.Relation = "市场部同事"
	p2.Summary = "吴一的摘要不应出现在歧义行"
	p2.UpdatedAt = base
	p3 := personRow("p_w2", "吴二", "小吴")
	p3.UpdatedAt = base
	p3.LastMentionedAt = personTimePtr(base.Add(-time.Minute))

	people := &fakePersonActiveLister{rows: []model.Person{p1, p2, p3}}
	facts := &fakePersonFactsLister{data: map[string][]model.PersonFact{
		"p_cy": {
			{ID: "f1", PersonID: "p_cy", Quote: "常勇是常姣（CJ）的弟弟", Topic: "家庭", SaidAt: time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)},
			{ID: "f2", PersonID: "p_cy", Quote: "下午和常勇一起彻底打扫", Topic: "社交", SaidAt: time.Date(2026, 11, 28, 0, 0, 0, 0, time.UTC)},
		},
	}}
	src := newPersonTestSource(t, people, facts, config.PersonConfig{})

	// 模拟 embed 为空 / SkipRetrieval：Embedding=nil，PersonSource 仅靠当前消息原文命中。
	opts := SearchOptions{
		UserID: "u1", ConversationID: "c1", Query: "我弟常勇最近怎么样",
		Memory: SourceConfig{Threshold: 0.99, Limit: 1},
		Event:  SourceConfig{Threshold: 0.99, Limit: 1},
	}
	if len(opts.Embedding) != 0 {
		t.Fatal("测试前提：Embedding 为空")
	}
	packets, near, err := src.Fetch(context.Background(), opts)
	if err != nil {
		t.Fatalf("Fetch 失败: %v", err)
	}
	if len(near) != 0 || len(packets) != 1 || packets[0].ID != "p_cy" {
		t.Fatalf("低相关阈值/无 embedding 下仍应命中常勇: pkts=%+v near=%+v", packets, near)
	}
	meta := packets[0].Meta.(PersonMeta)
	if meta.AmbiguousVia != "" || len(meta.Facts) != 2 {
		t.Fatalf("常勇应唯一命中并带 facts: %+v", meta)
	}

	// 短输入同样命中（SkipRetrieval 场景只依赖 Query 原文）。
	shortPackets, _ := fetchOK(t, src, "u1", "常勇？")
	if len(shortPackets) != 1 || shortPackets[0].ID != "p_cy" {
		t.Fatalf("短输入应命中: %+v", shortPackets)
	}

	limits := ctxresource.RenderLimits{
		SummaryMaxRunes:   src.cfg.SummaryMaxRunes,
		FactQuoteMaxChars: src.cfg.FactQuoteMaxChars,
	}
	entries := make([]ctxresource.InjectEntry, 0, len(packets))
	for _, pkt := range packets {
		m := pkt.Meta.(PersonMeta)
		p := &ctxresource.Person{
			ID:           m.PersonID,
			Name:         m.Name,
			Circle:       m.Circle,
			Relation:     m.Relation,
			Summary:      m.Summary,
			UpdatedAt:    m.UpdatedAt.UTC().Format("2006-01-02T15:04:05.000Z"),
			AmbiguousVia: m.AmbiguousVia,
		}
		var briefs []ctxresource.PersonFactBrief
		for _, f := range m.Facts {
			briefs = append(briefs, ctxresource.PersonFactBrief{
				Date:  f.SaidAt.UTC().Format("2006-01-02"),
				Topic: f.Topic,
				Quote: f.Quote,
			})
		}
		entries = append(entries, ctxresource.InjectEntry{
			Kind:        ctxresource.KindPerson,
			Reason:      ctxresource.ReasonPersonMatch,
			Person:      p,
			PersonFacts: briefs,
		})
	}
	inj := ctxresource.NormalizeInject(&ctxresource.Inject{V: ctxresource.SchemaVersion, Entries: entries})
	if err := ctxresource.ValidateInject(inj); err != nil {
		t.Fatalf("从 PersonMeta 构造的 Inject 应通过校验: %v", err)
	}
	rendered := ctxresource.RenderInject(inj, limits)
	for _, want := range []string{
		"<resource_zone>\n",
		"- p:p_cy 常勇[家人] CJ（常姣）的弟弟: 常勇是 CJ（常姣）的弟弟，乐乐的爱人、小安泽的爸爸。\n",
		"  - 2026-11-29 · 家庭: 常勇是常姣（CJ）的弟弟\n",
		"  - 2026-11-28 · 社交: 下午和常勇一起彻底打扫\n",
		"</resource_zone>",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("渲染缺 %q:\n%s", want, rendered)
		}
	}
	// extra 往返后渲染一致（strict ParseInject → NormalizeInject → RenderInject）。
	raw, err := json.Marshal(inj)
	if err != nil {
		t.Fatalf("marshal inject: %v", err)
	}
	parsed, err := ctxresource.ParseInject(raw)
	if err != nil {
		t.Fatalf("ParseInject roundtrip: %v", err)
	}
	if again := ctxresource.RenderInject(parsed, limits); again != rendered {
		t.Fatalf("extra 往返渲染不一致:\n--- first ---\n%s\n--- again ---\n%s", rendered, again)
	}

	// 歧义候选走同一条 Inject/RenderInject 链路，渲染紧凑行且不泄露摘要。
	ambPackets, _ := fetchOK(t, src, "u1", "小吴最近")
	if len(ambPackets) != 2 {
		t.Fatalf("期望 2 张歧义候选: %+v", ambPackets)
	}
	var ambEntries []ctxresource.InjectEntry
	for _, pkt := range ambPackets {
		m := pkt.Meta.(PersonMeta)
		ambEntries = append(ambEntries, ctxresource.InjectEntry{
			Kind:   ctxresource.KindPerson,
			Reason: ctxresource.ReasonPersonMatch,
			Person: &ctxresource.Person{
				ID: m.PersonID, Name: m.Name, Circle: m.Circle, Relation: m.Relation,
				Summary: m.Summary, UpdatedAt: m.UpdatedAt.UTC().Format("2006-01-02T15:04:05.000Z"),
				AmbiguousVia: m.AmbiguousVia,
			},
		})
	}
	ambInj := ctxresource.NormalizeInject(&ctxresource.Inject{V: ctxresource.SchemaVersion, Entries: ambEntries})
	if err := ctxresource.ValidateInject(ambInj); err != nil {
		t.Fatalf("歧义候选 Inject 应通过校验: %v", err)
	}
	ambRendered := ctxresource.RenderInject(ambInj, limits)
	if !strings.Contains(ambRendered, "- p:p_w1 吴一[同事] 市场部同事 ambiguous_via=小吴\n") ||
		!strings.Contains(ambRendered, "- p:p_w2 吴二") ||
		!strings.Contains(ambRendered, "ambiguous_via=小吴\n") {
		t.Fatalf("歧义候选渲染不对:\n%s", ambRendered)
	}
	if strings.Contains(ambRendered, p2.Summary) || strings.Contains(ambRendered, "  - ") {
		t.Fatalf("歧义行不应带摘要/facts:\n%s", ambRendered)
	}

	// 未命中：无 packets → 空 Inject → RenderInject 不输出。
	none, _ := fetchOK(t, src, "u1", "今天天气不错")
	if len(none) != 0 {
		t.Fatalf("未命中不应有 packet: %+v", none)
	}
	emptyInj := ctxresource.NormalizeInject(&ctxresource.Inject{V: ctxresource.SchemaVersion})
	if got := ctxresource.RenderInject(emptyInj, limits); got != "" {
		t.Fatalf("未命中不应渲染 resource_zone: %q", got)
	}
}
