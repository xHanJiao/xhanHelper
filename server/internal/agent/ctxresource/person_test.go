package ctxresource

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"
)

func validPerson() Person {
	return Person{
		ID:           "p_1",
		Name:         "常勇",
		Circle:       "家人",
		Relation:     "CJ（常姣）的弟弟",
		Summary:      "常勇是常姣的弟弟。",
		UpdatedAt:    "2026-12-27T05:16:42.000Z",
		AmbiguousVia: "小吴",
	}
}

func validPersonFact() PersonFactBrief {
	return PersonFactBrief{Date: "2026-11-29", Topic: "家庭", Quote: "常勇是常姣的弟弟"}
}

func validPersonEntry() InjectEntry {
	return InjectEntry{
		Kind:        KindPerson,
		Reason:      ReasonPersonMatch,
		Person:      ptrPerson(validPerson()),
		PersonFacts: []PersonFactBrief{validPersonFact()},
	}
}

func ptrPerson(p Person) *Person { return &p }

func TestPersonSchemaConstantsAndCircleHelpers(t *testing.T) {
	if KindPerson != "person" || ReasonPersonMatch != "person_match" {
		t.Fatalf("person constants = %q/%q", KindPerson, ReasonPersonMatch)
	}
	if SchemaPersonNameMaxRunes != 64 || SchemaPersonRelationMaxRunes != 128 ||
		SchemaPersonAmbiguousMaxRunes != 32 || SchemaSummaryMaxRunes != 4000 || SchemaFactQuoteMaxRunes != 2000 {
		t.Fatalf("schema constants drifted: name=%d relation=%d ambiguous=%d summary=%d quote=%d",
			SchemaPersonNameMaxRunes, SchemaPersonRelationMaxRunes, SchemaPersonAmbiguousMaxRunes,
			SchemaSummaryMaxRunes, SchemaFactQuoteMaxRunes)
	}
	limits := DefaultRenderLimits()
	if limits.SummaryMaxRunes != 4000 || limits.FactQuoteMaxChars != 2000 {
		t.Fatalf("default render limits = %+v", limits)
	}
	for _, c := range []string{"", "家人", "伴侣", "朋友", "同事", "邻居", "其他"} {
		if !validPersonCircle(c) {
			t.Errorf("circle %q should be valid", c)
		}
	}
	for _, c := range []string{"家庭", "亲戚", "家人 ", "friend", "其他 "} {
		if validPersonCircle(c) {
			t.Errorf("circle %q should be invalid", c)
		}
	}
}

func TestValidatePersonAndFactBrief(t *testing.T) {
	valid := validPerson()
	if err := validatePerson(&valid); err != nil {
		t.Fatalf("valid person rejected: %v", err)
	}
	if err := validatePerson(nil); err == nil || !strings.Contains(err.Error(), "person is nil") {
		t.Fatalf("nil person err = %v", err)
	}
	// 各长度上限等号合法（多字节按 rune 计）。
	edge := Person{
		ID:           "p_edge",
		Name:         strings.Repeat("名", SchemaPersonNameMaxRunes),
		Circle:       "其他",
		Relation:     strings.Repeat("关", SchemaPersonRelationMaxRunes),
		Summary:      strings.Repeat("摘", SchemaSummaryMaxRunes),
		AmbiguousVia: strings.Repeat("歧", SchemaPersonAmbiguousMaxRunes),
	}
	if err := validatePerson(&edge); err != nil {
		t.Fatalf("edge person rejected: %v", err)
	}
	cases := []struct {
		name string
		mut  func(*Person)
		want string
	}{
		{"empty id", func(p *Person) { p.ID = "" }, "person id is empty"},
		{"blank id", func(p *Person) { p.ID = "  " }, "person id is empty"},
		{"empty name", func(p *Person) { p.Name = "" }, "person name is empty"},
		{"blank name", func(p *Person) { p.Name = " \t " }, "person name is empty"},
		{"name too long", func(p *Person) { p.Name = strings.Repeat("名", SchemaPersonNameMaxRunes+1) }, "person name too long"},
		{"invalid circle", func(p *Person) { p.Circle = "家庭" }, "invalid person circle"},
		{"relation too long", func(p *Person) { p.Relation = strings.Repeat("关", SchemaPersonRelationMaxRunes+1) }, "person relation too long"},
		{"summary too long", func(p *Person) { p.Summary = strings.Repeat("摘", SchemaSummaryMaxRunes+1) }, "person summary too long"},
		{"ambiguous too long", func(p *Person) { p.AmbiguousVia = strings.Repeat("歧", SchemaPersonAmbiguousMaxRunes+1) }, "person ambiguous_via too long"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := validPerson()
			tc.mut(&p)
			if err := validatePerson(&p); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want contains %q", err, tc.want)
			}
		})
	}

	if err := validatePersonFactBrief(&PersonFactBrief{Date: "2026-01-01", Topic: "家庭", Quote: "原话"}); err != nil {
		t.Fatalf("valid fact rejected: %v", err)
	}
	longQuote := PersonFactBrief{Date: "2026-01-01", Topic: "家庭", Quote: strings.Repeat("言", SchemaFactQuoteMaxRunes)}
	if err := validatePersonFactBrief(&longQuote); err != nil {
		t.Fatalf("quote at max should pass: %v", err)
	}
	if err := validatePersonFactBrief(nil); err == nil || !strings.Contains(err.Error(), "person fact is nil") {
		t.Fatalf("nil fact err = %v", err)
	}
	factCases := []struct {
		name string
		mut  func(*PersonFactBrief)
		want string
	}{
		{"empty date", func(f *PersonFactBrief) { f.Date = "" }, "person fact date is empty"},
		{"blank date", func(f *PersonFactBrief) { f.Date = " " }, "person fact date is empty"},
		{"empty topic", func(f *PersonFactBrief) { f.Topic = "" }, "person fact topic is empty"},
		{"blank topic", func(f *PersonFactBrief) { f.Topic = "\t" }, "person fact topic is empty"},
		{"empty quote", func(f *PersonFactBrief) { f.Quote = "" }, "person fact quote is empty"},
		{"blank quote", func(f *PersonFactBrief) { f.Quote = "\n" }, "person fact quote is empty"},
		{"quote too long", func(f *PersonFactBrief) { f.Quote = strings.Repeat("言", SchemaFactQuoteMaxRunes+1) }, "person fact quote too long"},
	}
	for _, tc := range factCases {
		t.Run(tc.name, func(t *testing.T) {
			f := validPersonFact()
			tc.mut(&f)
			if err := validatePersonFactBrief(&f); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want contains %q", err, tc.want)
			}
		})
	}
}

func TestValidateInjectPersonBranches(t *testing.T) {
	valid := &Inject{V: SchemaVersion, Entries: []InjectEntry{validPersonEntry()}}
	if err := ValidateInject(valid); err != nil {
		t.Fatalf("valid person inject rejected: %v", err)
	}
	// 混合 event/memory/person 且重复 person id 在 Validate 阶段不报错（先 Normalize 后 Validate 口径）。
	mixed := &Inject{V: SchemaVersion, Entries: []InjectEntry{
		{Kind: KindEvent, Reason: ReasonHit, EventID: "e1", Title: "事件"},
		{Kind: KindMemory, Reason: ReasonRelevance, Memory: &Memory{ID: "m1", Text: "记忆"}},
		validPersonEntry(),
		validPersonEntry(),
	}}
	if err := ValidateInject(mixed); err != nil {
		t.Fatalf("mixed/duplicate person inject rejected: %v", err)
	}

	bad := []struct {
		name string
		mut  func(*Inject)
		want string
	}{
		{"nil inject", func(i *Inject) {}, "resource_inject is nil"},
		{"wrong version", func(i *Inject) { i.V = 2 }, "unsupported resource_inject version"},
		{"wrong reason", func(i *Inject) { i.Entries[0].Reason = ReasonHit }, "invalid person reason"},
		{"empty reason", func(i *Inject) { i.Entries[0].Reason = "" }, "invalid person reason"},
		{"nil person", func(i *Inject) { i.Entries[0].Person = nil }, "entry 0: person is nil"},
		{"empty id", func(i *Inject) { i.Entries[0].Person.ID = " " }, "entry 0: person id is empty"},
		{"empty name", func(i *Inject) { i.Entries[0].Person.Name = "" }, "entry 0: person name is empty"},
		{"name too long", func(i *Inject) { i.Entries[0].Person.Name = strings.Repeat("名", 65) }, "entry 0: person name too long"},
		{"bad circle", func(i *Inject) { i.Entries[0].Person.Circle = "朋友的朋友" }, "entry 0: invalid person circle"},
		{"relation too long", func(i *Inject) { i.Entries[0].Person.Relation = strings.Repeat("关", 129) }, "entry 0: person relation too long"},
		{"summary too long", func(i *Inject) { i.Entries[0].Person.Summary = strings.Repeat("摘", 4001) }, "entry 0: person summary too long"},
		{"ambiguous too long", func(i *Inject) { i.Entries[0].Person.AmbiguousVia = strings.Repeat("歧", 33) }, "entry 0: person ambiguous_via too long"},
		{"fact empty date", func(i *Inject) { i.Entries[0].PersonFacts[0].Date = "" }, "entry 0 person fact 0: person fact date is empty"},
		{"fact empty topic", func(i *Inject) { i.Entries[0].PersonFacts[0].Topic = " " }, "entry 0 person fact 0: person fact topic is empty"},
		{"fact empty quote", func(i *Inject) { i.Entries[0].PersonFacts[0].Quote = "" }, "entry 0 person fact 0: person fact quote is empty"},
		{"fact quote too long", func(i *Inject) { i.Entries[0].PersonFacts[0].Quote = strings.Repeat("言", 2001) }, "entry 0 person fact 0: person fact quote too long"},
		{"unknown kind", func(i *Inject) { i.Entries[0].Kind = "unknown" }, "invalid kind"},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "nil inject" {
				if err := ValidateInject(nil); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("err = %v, want contains %q", err, tc.want)
				}
				return
			}
			inj := &Inject{V: SchemaVersion, Entries: []InjectEntry{validPersonEntry()}}
			tc.mut(inj)
			if err := ValidateInject(inj); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want contains %q", err, tc.want)
			}
		})
	}
}

func TestNormalizeInjectPersonDedupDeepCopyAndParse(t *testing.T) {
	p1 := validPerson()
	facts := []PersonFactBrief{validPersonFact()}
	inj := &Inject{V: SchemaVersion, Entries: []InjectEntry{
		{Kind: KindEvent, Reason: ReasonHit, EventID: "e1", Title: "事件", Memories: []Memory{mem("m1", "", "记忆一", "2026-01-01T00:00:00Z")}},
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: &p1, PersonFacts: facts},
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: ptrPerson(Person{ID: "p_2", Name: "第二人"})},
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: ptrPerson(Person{ID: "p_1", Name: "重复应丢弃"})},
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: nil},
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: &Person{ID: "  ", Name: "空id"}},
	}}
	norm := NormalizeInject(inj)
	if norm == nil || norm.V != SchemaVersion {
		t.Fatalf("normalize result = %+v", norm)
	}
	// event 保留，person 仅保留首次出现的 p_1 与 p_2（空/nil/重复丢弃）。
	if len(norm.Entries) != 3 {
		t.Fatalf("entries = %d, want 3: %+v", len(norm.Entries), norm.Entries)
	}
	if norm.Entries[0].Kind != KindEvent || norm.Entries[1].Person.ID != "p_1" || norm.Entries[2].Person.ID != "p_2" {
		t.Fatalf("order/dedup wrong: %+v", norm.Entries)
	}
	if norm.Entries[1].Person.Name != "常勇" || len(norm.Entries[1].PersonFacts) != 1 {
		t.Fatalf("first person should win: %+v", norm.Entries[1])
	}
	// 深拷贝：改原输入不影响归一化结果。
	p1.Name = "被改"
	facts[0].Quote = "被改"
	inj.Entries[1].PersonFacts = nil
	if norm.Entries[1].Person.Name != "常勇" || norm.Entries[1].PersonFacts[0].Quote != "常勇是常姣的弟弟" {
		t.Fatalf("normalize not deep-copied: %+v", norm.Entries[1])
	}
	// 仅非法 person 条目时归一化为空 entries 非 nil。
	emptyNorm := NormalizeInject(&Inject{V: SchemaVersion, Entries: []InjectEntry{
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: nil},
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: &Person{ID: ""}},
	}})
	if emptyNorm == nil || len(emptyNorm.Entries) != 0 || emptyNorm.Entries == nil || emptyNorm.V != SchemaVersion {
		t.Fatalf("empty normalize = %+v", emptyNorm)
	}
	if NormalizeInject(nil) != nil {
		t.Fatal("normalize nil should nil")
	}

	// ParseInject JSON round-trip + 重复 person id 去重。
	rawObj := &Inject{V: SchemaVersion, Entries: []InjectEntry{
		validPersonEntry(),
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: ptrPerson(Person{ID: "p_1", Name: "重复"})},
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: ptrPerson(Person{ID: "p_2", Name: "第二人"})},
	}}
	b, err := json.Marshal(rawObj)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := ParseInject(b)
	if err != nil {
		t.Fatalf("ParseInject: %v", err)
	}
	if len(parsed.Entries) != 2 || parsed.Entries[0].Person.Name != "常勇" || parsed.Entries[1].Person.ID != "p_2" {
		t.Fatalf("parse dedupe wrong: %+v", parsed.Entries)
	}
	if len(parsed.Entries[0].PersonFacts) != 1 || parsed.Entries[0].PersonFacts[0].Quote != "常勇是常姣的弟弟" {
		t.Fatalf("parse lost facts: %+v", parsed.Entries[0])
	}
	if parsed.Entries[0].Person.AmbiguousVia != "小吴" || parsed.Entries[0].Person.UpdatedAt != "2026-12-27T05:16:42.000Z" {
		t.Fatalf("parse lost person fields: %+v", parsed.Entries[0].Person)
	}
	if _, err := ParseInject([]byte(`{`)); err == nil || !strings.Contains(err.Error(), "parse resource_inject") {
		t.Fatalf("bad json err = %v", err)
	}
	badRaw := []struct {
		name string
		raw  string
		want string
	}{
		{"wrong reason", `{"v":1,"entries":[{"kind":"person","reason":"hit","person":{"id":"p","name":"甲"}}]}`, "invalid person reason"},
		{"nil person", `{"v":1,"entries":[{"kind":"person","reason":"person_match"}]}`, "person is nil"},
		{"empty name", `{"v":1,"entries":[{"kind":"person","reason":"person_match","person":{"id":"p"}}]}`, "person name is empty"},
		{"bad circle", `{"v":1,"entries":[{"kind":"person","reason":"person_match","person":{"id":"p","name":"甲","circle":"x"}}]}`, "invalid person circle"},
		{"bad fact", `{"v":1,"entries":[{"kind":"person","reason":"person_match","person":{"id":"p","name":"甲"},"person_facts":[{"date":"2026-01-01","topic":"家庭","quote":""}]}]}`, "person fact quote is empty"},
	}
	for _, tc := range badRaw {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseInject([]byte(tc.raw)); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want contains %q", err, tc.want)
			}
		})
	}
}

func TestValidateSnapshotPersonAndCoreRelations(t *testing.T) {
	s := &Snapshot{
		V: SchemaVersion,
		People: []Person{
			validPerson(),
			{ID: "p_2", Name: "小吴"},
		},
		CoreRelations: []CoreRelation{
			{ID: "p_cj", Name: "CJ", Circle: "伴侣", Relation: "用户的妻子"},
			{ID: "p_x", Name: "X"},
		},
	}
	if err := ValidateSnapshot(s); err != nil {
		t.Fatalf("valid snapshot rejected: %v", err)
	}

	personBad := []struct {
		name string
		mut  func(*Snapshot)
		want string
	}{
		{"nil person", func(s *Snapshot) { s.People = []Person{validPerson()}; s.People[0].ID = "" }, "person 0: person id is empty"},
		{"empty name", func(s *Snapshot) { s.People[0].Name = " " }, "person 0: person name is empty"},
		{"name too long", func(s *Snapshot) { s.People[0].Name = strings.Repeat("名", 65) }, "person 0: person name too long"},
		{"bad circle", func(s *Snapshot) { s.People[0].Circle = "bad" }, "person 0: invalid person circle"},
		{"relation too long", func(s *Snapshot) { s.People[0].Relation = strings.Repeat("关", 129) }, "person 0: person relation too long"},
		{"summary too long", func(s *Snapshot) { s.People[0].Summary = strings.Repeat("摘", 4001) }, "person 0: person summary too long"},
		{"ambiguous too long", func(s *Snapshot) { s.People[0].AmbiguousVia = strings.Repeat("歧", 33) }, "person 0: person ambiguous_via too long"},
		{"duplicate person", func(s *Snapshot) { s.People = []Person{validPerson(), {ID: "p_1", Name: "重复"}} }, `duplicate person id "p_1"`},
		{"empty core id", func(s *Snapshot) { s.CoreRelations[0].ID = "" }, "core relation 0: id is empty"},
		{"empty core name", func(s *Snapshot) { s.CoreRelations[0].Name = " " }, "core relation 0: name is empty"},
		{"core name too long", func(s *Snapshot) { s.CoreRelations[0].Name = strings.Repeat("名", 65) }, "core relation 0: name too long"},
		{"bad core circle", func(s *Snapshot) { s.CoreRelations[0].Circle = "bad" }, "core relation 0: invalid circle"},
		{"core relation too long", func(s *Snapshot) { s.CoreRelations[0].Relation = strings.Repeat("关", 129) }, "core relation 0: relation too long"},
		{"duplicate core", func(s *Snapshot) { s.CoreRelations = []CoreRelation{{ID: "c", Name: "甲"}, {ID: "c", Name: "乙"}} }, `duplicate core relation id "c"`},
	}
	for _, tc := range personBad {
		t.Run(tc.name, func(t *testing.T) {
			cp := CloneSnapshot(s)
			tc.mut(cp)
			if err := ValidateSnapshot(cp); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want contains %q", err, tc.want)
			}
		})
	}
	if err := ValidateSnapshot(nil); err == nil || !strings.Contains(err.Error(), "resource snapshot is nil") {
		t.Fatalf("nil snapshot err = %v", err)
	}
	if err := ValidateSnapshot(&Snapshot{V: 2}); err == nil || !strings.Contains(err.Error(), "unsupported") {
		t.Fatalf("bad version err = %v", err)
	}
}

func TestSnapshotPersonRoundTripSortAndClone(t *testing.T) {
	s := &Snapshot{
		V: SchemaVersion,
		Events: []Event{
			{EventID: "e2"},
			{EventID: "e1", Memories: []Memory{mem("m2", "", "b", "2026-01-02T00:00:00Z"), mem("m1", "", "a", "2026-01-01T00:00:00Z")}},
		},
		People: []Person{
			{ID: "p_2", Name: "乙", Summary: "摘要二"},
			{ID: "p_1", Name: "甲"},
		},
		CoreRelations: []CoreRelation{
			{ID: "c_2", Name: "关系二"},
			{ID: "c_1", Name: "关系一", Circle: "家人"},
		},
		ActivePersonIDs:       []string{"p_1"},
		ActivePersonIDsLoaded: true,
	}
	raw, err := MarshalSnapshot(s)
	if err != nil {
		t.Fatalf("MarshalSnapshot: %v", err)
	}
	for _, want := range []string{`"people"`, `"core_relations"`, `"id":"p_2"`, `"id":"c_2"`} {
		if !strings.Contains(raw, want) {
			t.Fatalf("marshal missing %s: %s", want, raw)
		}
	}
	if strings.Contains(raw, "active_person") || strings.Contains(raw, "ActivePerson") {
		t.Fatalf("in-memory active fields must not be persisted: %s", raw)
	}
	parsed, err := ParseSnapshot(raw)
	if err != nil {
		t.Fatalf("ParseSnapshot: %v", err)
	}
	// events 排序，但 People / CoreRelations 保持原数组顺序。
	if len(parsed.Events) != 2 || parsed.Events[0].EventID != "e1" || parsed.Events[0].Memories[0].ID != "m1" {
		t.Fatalf("events not sorted: %+v", parsed.Events)
	}
	if len(parsed.People) != 2 || parsed.People[0].ID != "p_2" || parsed.People[1].ID != "p_1" {
		t.Fatalf("people order changed: %+v", parsed.People)
	}
	if len(parsed.CoreRelations) != 2 || parsed.CoreRelations[0].ID != "c_2" || parsed.CoreRelations[1].ID != "c_1" {
		t.Fatalf("core relations order changed: %+v", parsed.CoreRelations)
	}
	if parsed.ActivePersonIDsLoaded || len(parsed.ActivePersonIDs) != 0 {
		t.Fatalf("active fields should not decode from json: %+v", parsed)
	}
	raw2, err := MarshalSnapshot(parsed)
	if err != nil || raw != raw2 {
		t.Fatalf("not canonical:\n%s\n%s err=%v", raw, raw2, err)
	}
	// 只含 People / CoreRelations 的快照也能排序且不丢字段。
	SortSnapshot(s)
	if s.Events[0].EventID != "e1" || s.People[0].ID != "p_2" || s.CoreRelations[0].ID != "c_2" {
		t.Fatalf("SortSnapshot touched person/core order: %+v", s)
	}
	// 空 People/CoreRelations 不出现在 JSON。
	emptyRaw, err := MarshalSnapshot(&Snapshot{V: SchemaVersion})
	if err != nil || emptyRaw != `{"v":1}` {
		t.Fatalf("empty marshal = %q err=%v", emptyRaw, err)
	}
	// 非法 person 快照 marshal 失败。
	if _, err := MarshalSnapshot(&Snapshot{V: SchemaVersion, People: []Person{{ID: "", Name: "甲"}}}); err == nil || !strings.Contains(err.Error(), "person 0") {
		t.Fatalf("invalid person marshal err = %v", err)
	}
	// ParseSnapshot 遇到非法 person。
	if _, err := ParseSnapshot(`{"v":1,"people":[{"id":"p","name":"甲","circle":"bad"}]}`); err == nil || !strings.Contains(err.Error(), "person 0") {
		t.Fatalf("invalid person parse err = %v", err)
	}

	// CloneSnapshot People / CoreRelations / active 字段深拷贝。
	cp := CloneSnapshot(s)
	if cp == nil {
		t.Fatal("nil clone")
	}
	cp.People[0].Name = "改"
	cp.CoreRelations[0].Name = "改"
	cp.ActivePersonIDs[0] = "改"
	if s.People[0].Name == "改" || s.CoreRelations[0].Name == "改" || s.ActivePersonIDs[0] == "改" {
		t.Fatalf("CloneSnapshot not deep for person fields: %+v", s)
	}
	if !cp.ActivePersonIDsLoaded {
		t.Fatal("CloneSnapshot lost ActivePersonIDsLoaded")
	}
	sortSnap := &Snapshot{V: SchemaVersion, People: []Person{{ID: "p"}}, CoreRelations: []CoreRelation{{ID: "c", Name: "C"}}}
	cp2 := CloneSnapshot(sortSnap)
	cp2.People = append(cp2.People, Person{ID: "p2"})
	cp2.CoreRelations = append(cp2.CoreRelations, CoreRelation{ID: "c2", Name: "C2"})
	if len(sortSnap.People) != 1 || len(sortSnap.CoreRelations) != 1 {
		t.Fatalf("CloneSnapshot shares backing slices: %+v", sortSnap)
	}
	if CloneSnapshot(nil) != nil {
		t.Fatal("nil snapshot clone should be nil")
	}

	// CloneInject person 深拷贝。
	inj := &Inject{V: SchemaVersion, Entries: []InjectEntry{validPersonEntry()}}
	icp := CloneInject(inj)
	if icp == nil || len(icp.Entries) != 1 || icp.Entries[0].Person == nil || len(icp.Entries[0].PersonFacts) != 1 {
		t.Fatalf("CloneInject person wrong: %+v", icp)
	}
	icp.Entries[0].Person.Name = "改"
	icp.Entries[0].Person.AmbiguousVia = "改"
	icp.Entries[0].PersonFacts[0].Quote = "改"
	if inj.Entries[0].Person.Name == "改" || inj.Entries[0].Person.AmbiguousVia == "改" || inj.Entries[0].PersonFacts[0].Quote == "改" {
		t.Fatalf("CloneInject person not deep: %+v", inj.Entries[0])
	}
	if CloneInject(nil) != nil {
		t.Fatal("nil inject clone should be nil")
	}
}

func TestFilterActivePeople(t *testing.T) {
	p1 := Person{ID: "p1", Name: "甲"}
	p2 := Person{ID: "p2", Name: "乙"}
	p3 := Person{ID: "p3", Name: "丙"}
	people := []Person{p1, p2, p3}

	// loaded=false：未加载语义，跳过过滤（即使 activeIDs 非空）。
	kept, dropped := FilterActivePeople(people, []string{"p2"}, false)
	if len(kept) != 3 || dropped != 0 || kept[0].ID != "p1" {
		t.Fatalf("loaded=false should skip filter: kept=%+v dropped=%d", kept, dropped)
	}
	kept, dropped = FilterActivePeople(people, nil, false)
	if len(kept) != 3 || dropped != 0 {
		t.Fatalf("loaded=false nil active should keep all: %+v/%d", kept, dropped)
	}
	// 空 people 直接返回。
	if k, d := FilterActivePeople(nil, []string{"p1"}, true); len(k) != 0 || d != 0 {
		t.Fatalf("empty people: %+v/%d", k, d)
	}
	// loaded=true：子集按原顺序保留，返回剔除数。
	kept, dropped = FilterActivePeople(people, []string{"p3", "p1", "p1"}, true)
	if len(kept) != 2 || dropped != 1 || kept[0].ID != "p1" || kept[1].ID != "p3" {
		t.Fatalf("subset filter wrong: kept=%+v dropped=%d", kept, dropped)
	}
	// loaded=true + nil/空集：严格过滤（空集 != 未加载）。
	kept, dropped = FilterActivePeople(people, nil, true)
	if len(kept) != 0 || dropped != 3 || kept == nil {
		t.Fatalf("loaded=true empty active must drop all: kept=%#v dropped=%d", kept, dropped)
	}
	kept, dropped = FilterActivePeople(people, []string{}, true)
	if len(kept) != 0 || dropped != 3 {
		t.Fatalf("loaded=true empty slice must drop all: kept=%#v dropped=%d", kept, dropped)
	}
	// 全部 active。
	kept, dropped = FilterActivePeople(people, []string{"p1", "p2", "p3"}, true)
	if len(kept) != 3 || dropped != 0 || kept[2].ID != "p3" {
		t.Fatalf("all active wrong: %+v/%d", kept, dropped)
	}
}

func TestMergeSnapshotsForSystemPeopleAndCoreRelations(t *testing.T) {
	p := func(id, name string) Person { return Person{ID: id, Name: name} }

	// 1) loaded=true：checkpoint 非 active 的 People 被过滤；同 id move-to-end 且覆盖；CoreRelations 只取 fresh。
	fresh := &Snapshot{
		V:                     SchemaVersion,
		ActivePersonIDs:       []string{"p1", "p2", "p3"},
		ActivePersonIDsLoaded: true,
		People:                []Person{p("p1", "fresh-p1"), p("p5", "fresh-p5")},
		CoreRelations:         []CoreRelation{{ID: "c_fresh", Name: "Fresh"}},
		Events:                []Event{{EventID: "e1", Title: "新"}},
	}
	cp := &Snapshot{
		V:             SchemaVersion,
		People:        []Person{p("p2", "cp-p2"), p("p1", "cp-p1"), p("p4", "cp-p4")},
		CoreRelations: []CoreRelation{{ID: "c_old", Name: "Old"}},
	}
	merged := MergeSnapshotsForSystem(fresh, cp, nil)
	if len(merged.People) != 3 {
		t.Fatalf("merged people = %+v, want 3", merged.People)
	}
	names := []string{merged.People[0].Name, merged.People[1].Name, merged.People[2].Name}
	want := []string{"fresh-p5", "cp-p2", "cp-p1"}
	for i := range want {
		if names[i] != want[i] {
			t.Fatalf("merged order/override = %v, want %v", names, want)
		}
	}
	if len(merged.CoreRelations) != 1 || merged.CoreRelations[0].ID != "c_fresh" {
		t.Fatalf("core relations must come from fresh only: %+v", merged.CoreRelations)
	}
	if len(fresh.People) != 2 || fresh.People[0].Name != "fresh-p1" {
		t.Fatalf("fresh snapshot mutated: %+v", fresh.People)
	}

	// 2) loaded=false：跳过过滤，checkpoint 全部 People 合并（同 id move-to-end，cp 值覆盖）。
	fresh2 := &Snapshot{
		V:               SchemaVersion,
		ActivePersonIDs: []string{"p1"},
		People:          []Person{p("p1", "fresh-p1"), p("p5", "fresh-p5")},
	}
	cp2 := &Snapshot{V: SchemaVersion, People: []Person{p("p2", "cp-p2"), p("p1", "cp-p1"), p("p4", "cp-p4")}}
	merged2 := MergeSnapshotsForSystem(fresh2, cp2, nil)
	want2 := []string{"fresh-p5", "cp-p2", "cp-p1", "cp-p4"}
	if len(merged2.People) != len(want2) {
		t.Fatalf("loaded=false people = %+v, want %v", merged2.People, want2)
	}
	for i := range want2 {
		if merged2.People[i].Name != want2[i] {
			t.Fatalf("loaded=false order = %+v, want %v", merged2.People, want2)
		}
	}

	// 3) loaded=true + 空 active 集合：checkpoint People 全部滤掉；fresh People 原样保留。
	fresh3 := &Snapshot{
		V:                     SchemaVersion,
		ActivePersonIDs:       []string{},
		ActivePersonIDsLoaded: true,
		People:                []Person{p("p9", "fresh-p9")},
	}
	merged3 := MergeSnapshotsForSystem(fresh3, cp2, nil)
	if len(merged3.People) != 1 || merged3.People[0].ID != "p9" {
		t.Fatalf("empty active should drop checkpoint people only: %+v", merged3.People)
	}

	// 4) fresh 无 CoreRelations：checkpoint 旧值也不得带入；nil fresh 合并 checkpoint People。
	fresh4 := &Snapshot{V: SchemaVersion, Events: []Event{{EventID: "e1"}}}
	merged4 := MergeSnapshotsForSystem(fresh4, cp, nil)
	if len(merged4.CoreRelations) != 0 {
		t.Fatalf("checkpoint core relations leaked: %+v", merged4.CoreRelations)
	}
	mergedNil := MergeSnapshotsForSystem(nil, cp, nil)
	if mergedNil == nil || mergedNil.V != SchemaVersion {
		t.Fatalf("nil fresh result = %+v", mergedNil)
	}
	if len(mergedNil.People) != 3 || mergedNil.People[0].ID != "p2" || mergedNil.People[1].ID != "p1" || mergedNil.People[2].ID != "p4" {
		t.Fatalf("nil fresh should merge checkpoint people in order: %+v", mergedNil.People)
	}
	if len(mergedNil.CoreRelations) != 0 {
		t.Fatalf("nil fresh must not inherit checkpoint core relations: %+v", mergedNil.CoreRelations)
	}

	// 5) nil checkpoint：fresh clone，active 字段保留。
	nc := MergeSnapshotsForSystem(fresh, nil, nil)
	if len(nc.People) != 2 || nc.People[0].ID != "p1" || !nc.ActivePersonIDsLoaded || len(nc.ActivePersonIDs) != 3 {
		t.Fatalf("nil checkpoint merge wrong: %+v", nc)
	}
}

func TestMergeInjectIntoSnapshotPerson(t *testing.T) {
	snap := &Snapshot{
		People: []Person{
			{ID: "p1", Name: "旧名", Summary: "旧摘要"},
			{ID: "p2", Name: "乙"},
		},
	}
	entryPerson := Person{ID: "p1", Name: "新名", Circle: "家人", Relation: "弟弟", Summary: "新摘要", AmbiguousVia: "小吴", UpdatedAt: "2026-12-27T00:00:00.000Z"}
	inj := &Inject{V: SchemaVersion, Entries: []InjectEntry{
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: &entryPerson, PersonFacts: []PersonFactBrief{validPersonFact()}},
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: ptrPerson(Person{ID: "p3", Name: "丙"})},
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: nil},
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: ptrPerson(Person{ID: "  ", Name: "空"})},
	}}
	extra := map[string]bool{}
	MergeInjectIntoSnapshot(snap, inj, extra)
	if snap.V != SchemaVersion {
		t.Fatalf("V should default to schema version: %d", snap.V)
	}
	if len(snap.People) != 3 {
		t.Fatalf("people = %+v, want 3", snap.People)
	}
	// p1 移到末尾且覆盖；p2 保留在前；p3 追加。
	if snap.People[0].ID != "p2" || snap.People[1].ID != "p1" || snap.People[2].ID != "p3" {
		t.Fatalf("people order wrong: %+v", snap.People)
	}
	got := snap.People[1]
	if got.Name != "新名" || got.Summary != "新摘要" || got.Relation != "弟弟" || got.Circle != "家人" {
		t.Fatalf("p1 overwrite wrong: %+v", got)
	}
	if got.AmbiguousVia != "" {
		t.Fatalf("AmbiguousVia must be cleared in snapshot: %q", got.AmbiguousVia)
	}
	// 只清副本，不改入参。
	if entryPerson.AmbiguousVia != "小吴" {
		t.Fatalf("input person mutated: %q", entryPerson.AmbiguousVia)
	}
	// PersonFacts 不进快照；person 不写 extraMemories。
	if len(extra) != 0 {
		t.Fatalf("person entry should not touch extra memories: %+v", extra)
	}
	// 再次合并同 id 继续 move-to-end。
	MergeInjectIntoSnapshot(snap, &Inject{V: SchemaVersion, Entries: []InjectEntry{
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: ptrPerson(Person{ID: "p2", Name: "乙新"})},
	}}, nil)
	if len(snap.People) != 3 || snap.People[2].ID != "p2" || snap.People[2].Name != "乙新" {
		t.Fatalf("second upsert move-to-end wrong: %+v", snap.People)
	}
	// nil 入参安全。
	MergeInjectIntoSnapshot(nil, inj, nil)
	MergeInjectIntoSnapshot(snap, nil, nil)
}

func TestCapSnapshotPeopleHardCapCoreRelationsAndRunePriority(t *testing.T) {
	makePeople := func(n int) []Person {
		out := make([]Person, 0, n)
		for i := 1; i <= n; i++ {
			out = append(out, Person{ID: fmt.Sprintf("p%d", i), Name: fmt.Sprintf("人%d", i)})
		}
		return out
	}

	// 默认硬帽 8：淘汰数组头部最久未提及的条目，保留尾部顺序。
	snap := &Snapshot{
		V:             SchemaVersion,
		People:        makePeople(10),
		CoreRelations: []CoreRelation{{ID: "c1", Name: "CJ"}},
	}
	out, rendered, stats := CapSnapshot(snap, nil, nil, CapConfig{})
	if len(out.People) != 8 || out.People[0].ID != "p3" || out.People[7].ID != "p10" {
		t.Fatalf("default people cap wrong: %+v", out.People)
	}
	if stats.PeopleDropped != 2 || !stats.Trimmed {
		t.Fatalf("people cap stats wrong: %+v", stats)
	}
	if len(out.CoreRelations) != 0 {
		t.Fatalf("CoreRelations must never enter checkpoint: %+v", out.CoreRelations)
	}
	if strings.Contains(rendered, "<core_relations>") || !strings.Contains(rendered, "<people>") {
		t.Fatalf("rendered core/people wrong: %s", rendered)
	}
	if len(snap.People) != 10 || len(snap.CoreRelations) != 1 || snap.People[0].ID != "p1" {
		t.Fatalf("CapSnapshot mutated input: %+v", snap)
	}
	// 自定义配额 2。
	out2, _, stats2 := CapSnapshot(snap, nil, nil, CapConfig{MaxSnapshotPeople: 2})
	if len(out2.People) != 2 || out2.People[0].ID != "p9" || out2.People[1].ID != "p10" || stats2.PeopleDropped != 8 {
		t.Fatalf("custom people cap wrong: %+v stats=%+v", out2.People, stats2)
	}
	// 显式负 MaxRunes 只关 rune 裁剪，硬帽仍生效；少量人时全部保留。
	small := &Snapshot{V: SchemaVersion, People: makePeople(2), CoreRelations: []CoreRelation{{ID: "c1", Name: "CJ"}}}
	outSmall, renderedSmall, statsSmall := CapSnapshot(small, nil, nil, CapConfig{MaxRunes: -1})
	if len(outSmall.People) != 2 || statsSmall.Trimmed || len(outSmall.CoreRelations) != 0 {
		t.Fatalf("unlimited cap wrong: %+v stats=%+v", outSmall, statsSmall)
	}
	if strings.Contains(renderedSmall, "<core_relations>") {
		t.Fatalf("unlimited cap rendered core relations: %s", renderedSmall)
	}

	// 仅 CoreRelations 的快照：清理后渲染为空、不计 rune 预算。
	coreOnly, coreRendered, coreStats := CapSnapshot(&Snapshot{V: SchemaVersion, CoreRelations: []CoreRelation{{ID: "c1", Name: "CJ"}}}, nil, nil, CapConfig{MaxRunes: 1})
	if coreRendered != "" || coreStats.Trimmed || len(coreOnly.CoreRelations) != 0 {
		t.Fatalf("core-only snapshot should clear and render empty: rendered=%q stats=%+v out=%+v", coreRendered, coreStats, coreOnly)
	}

	// rune 预算裁剪：先裁 events（清 summary），People 在 events 之后裁，Profile 最后裁。
	evSnap := &Snapshot{
		V:       SchemaVersion,
		Profile: []ProfileEntry{{Key: "k", Text: "v"}},
		Events:  []Event{{EventID: "e1", Title: "标题", Summary: strings.Repeat("摘", 30)}},
		People:  []Person{{ID: "p1", Name: "甲"}},
	}
	fullEv := utf8.RuneCountInString(RenderSystemResources(evSnap))
	outEv, renderedEv, statsEv := CapSnapshot(evSnap, nil, nil, CapConfig{MaxRunes: fullEv - 1})
	if statsEv.EventSummariesCleared != 1 || statsEv.PeopleDropped != 0 || statsEv.ProfileDropped != 0 {
		t.Fatalf("events must be trimmed before people/profile: %+v", statsEv)
	}
	if len(outEv.People) != 1 || outEv.Events[0].Summary != "" || outEv.Events[0].Title != "标题" {
		t.Fatalf("event summary trim should keep people: %+v", outEv)
	}
	if utf8.RuneCountInString(renderedEv) > fullEv-1 {
		t.Fatalf("rendered over budget: %d > %d", utf8.RuneCountInString(renderedEv), fullEv-1)
	}

	// People 逐条从头部裁：阈值恰好等于“仅保留第二人 + profile”的长度。
	p1 := Person{ID: "p1", Name: "甲", Summary: strings.Repeat("甲", 20)}
	p2 := Person{ID: "p2", Name: "乙", Summary: "短"}
	prof := []ProfileEntry{{Key: "k", Text: "v"}}
	peopleSnap := &Snapshot{V: SchemaVersion, Profile: prof, People: []Person{p1, p2}}
	onlyP2 := RenderSystemResources(&Snapshot{V: SchemaVersion, Profile: prof, People: []Person{p2}})
	budget := utf8.RuneCountInString(onlyP2)
	fullPeople := utf8.RuneCountInString(RenderSystemResources(peopleSnap))
	if budget >= fullPeople {
		t.Fatalf("test setup invalid: budget=%d full=%d", budget, fullPeople)
	}
	outP, renderedP, statsP := CapSnapshot(peopleSnap, nil, nil, CapConfig{MaxRunes: budget})
	if len(outP.People) != 1 || outP.People[0].ID != "p2" {
		t.Fatalf("people head trim wrong: %+v", outP.People)
	}
	if statsP.PeopleDropped != 1 || statsP.ProfileDropped != 0 || !statsP.Trimmed {
		t.Fatalf("people trim stats wrong: %+v", statsP)
	}
	if renderedP != onlyP2 {
		t.Fatalf("rendered after people trim:\n%s\nwant:\n%s", renderedP, onlyP2)
	}

	// 极紧预算：events/people 清完后 profile 最后兜底。
	outT, renderedT, statsT := CapSnapshot(evSnap, nil, nil, CapConfig{MaxRunes: 1})
	if renderedT != "" || statsT.PeopleDropped != 1 || statsT.ProfileDropped != 1 || statsT.EventSummariesCleared != 1 {
		t.Fatalf("tight budget trim wrong: rendered=%q stats=%+v", renderedT, statsT)
	}
	if len(outT.People) != 0 || len(outT.Profile) != 0 {
		t.Fatalf("tight budget should empty people/profile: %+v", outT)
	}
}

func TestRenderSystemResourcesPeopleAndCoreRelations(t *testing.T) {
	s := &Snapshot{
		V:       SchemaVersion,
		Profile: []ProfileEntry{{Key: "称呼", Text: "小明"}},
		CoreRelations: []CoreRelation{
			{ID: "p_cj", Name: "CJ", Circle: "伴侣", Relation: "用户的<妻子>"},
			{ID: "p_x", Name: "X"},
		},
		Events:   []Event{{EventID: "e1", Title: "生活"}},
		Memories: []Memory{mem("f1", "", "自由", "2026-01-02T00:00:00Z")},
		People: []Person{
			{ID: "p_2", Name: "常勇", Circle: "家人", Relation: "CJ的弟弟", Summary: "第一行\n<a&b>", UpdatedAt: "2026-12-27T00:00:00.000Z"},
			{ID: "p_1", Name: "小吴"},
			{ID: "p_3", Name: "无总结", Relation: "同事"},
		},
	}
	want := `<profile>
称呼: 小明
</profile>
<core_relations>
p:p_cj CJ[伴侣] 用户的&lt;妻子&gt;
p:p_x X
</core_relations>
<events>
近期事件（含摘要）：
- 生活 [event:e1]
</events>
<memories>
- 自由
</memories>
<people>
p:p_2 常勇[家人] CJ的弟弟: 第一行 &lt;a&amp;b&gt;
p:p_1 小吴
p:p_3 无总结 同事
</people>`
	got := RenderSystemResources(s)
	if got != want {
		t.Fatalf("system render mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
	// 顺序不稳定输入：People/CoreRelations 保持数组顺序（不排序），两次渲染字节一致。
	if RenderSystemResources(CloneSnapshot(s)) != got {
		t.Fatal("system render not deterministic")
	}
	// 仅 people。
	onlyPeople := &Snapshot{V: SchemaVersion, People: []Person{{ID: "p1", Name: "甲", Circle: "朋友", Relation: "同学", Summary: "摘要"}}}
	wantPeople := "<people>\np:p1 甲[朋友] 同学: 摘要\n</people>"
	if got := RenderSystemResources(onlyPeople); got != wantPeople {
		t.Fatalf("people-only render = %q, want %q", got, wantPeople)
	}
	// 仅 core_relations。
	onlyCore := &Snapshot{V: SchemaVersion, CoreRelations: []CoreRelation{{ID: "c1", Name: "CJ", Circle: "伴侣", Relation: "妻子"}}}
	wantCore := "<core_relations>\np:c1 CJ[伴侣] 妻子\n</core_relations>"
	if got := RenderSystemResources(onlyCore); got != wantCore {
		t.Fatalf("core-only render = %q, want %q", got, wantCore)
	}
	// 空 People/CoreRelations 不输出块（老输出字节不变）。
	if got := RenderSystemResources(&Snapshot{V: SchemaVersion, Memories: []Memory{mem("m1", "", "x", "")}}); got != "<memories>\n- x\n</memories>" {
		t.Fatalf("empty person blocks should be omitted: %q", got)
	}
	if RenderSystemResources(nil) != "" || RenderSystemResources(&Snapshot{V: SchemaVersion}) != "" {
		t.Fatal("empty snapshot render should be empty")
	}
	// 字段全转义：core relation 与 people 都过 compactLine（换行折空格、& < > 转义）。
	esc := &Snapshot{
		V:             SchemaVersion,
		CoreRelations: []CoreRelation{{ID: "c<1>", Name: "A&B", Circle: "家人", Relation: "关 系"}},
		People:        []Person{{ID: "p<1>", Name: "甲&乙", Summary: "a\r\nb>c"}},
	}
	escOut := RenderSystemResources(esc)
	for _, wantFrag := range []string{"p:c&lt;1&gt; A&amp;B[家人] 关 系", "p:p&lt;1&gt; 甲&amp;乙: a b&gt;c"} {
		if !strings.Contains(escOut, wantFrag) {
			t.Fatalf("escaped core/people missing %q in:\n%s", wantFrag, escOut)
		}
	}
}

func TestRenderInjectPersonGoldenLimitsAndEscaping(t *testing.T) {
	inj := &Inject{V: SchemaVersion, Entries: []InjectEntry{
		{Kind: KindEvent, Reason: ReasonPin, EventID: "e1", Title: "事件"},
		{Kind: KindPerson, Reason: ReasonPersonMatch,
			Person: &Person{ID: "p_1", Name: "常勇", Circle: "家人", Relation: "CJ的弟弟", Summary: "常勇是<弟弟>\n&爱人"},
			PersonFacts: []PersonFactBrief{
				{Date: "2026-11-29", Topic: "家庭", Quote: "常勇是常姣的弟弟\n<a&b>"},
				{Date: "2026-11-28", Topic: "社交", Quote: "下午一起打扫"},
			}},
		{Kind: KindPerson, Reason: ReasonPersonMatch,
			Person:      &Person{ID: "p_2", Name: "小吴", Circle: "同事", Relation: "同事", Summary: "不应出现", AmbiguousVia: "被叫<小吴>"},
			PersonFacts: []PersonFactBrief{{Date: "2026-11-01", Topic: "社交", Quote: "不应出现"}}},
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: &Person{ID: "p_3", Name: "小安泽"}},
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: &Person{ID: "p_4", Name: "小吴别名", AmbiguousVia: "小吴"}},
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: &Person{ID: "p_1", Name: "重复应丢弃", Summary: "重复"}},
	}}
	want := `<resource_zone>
#e1 事件
- p:p_1 常勇[家人] CJ的弟弟: 常勇是&lt;弟弟&gt; &amp;爱人
  - 2026-11-29 · 家庭: 常勇是常姣的弟弟 &lt;a&amp;b&gt;
  - 2026-11-28 · 社交: 下午一起打扫
- p:p_2 小吴[同事] 同事 ambiguous_via=被叫&lt;小吴&gt;
- p:p_3 小安泽
- p:p_4 小吴别名 ambiguous_via=小吴
</resource_zone>`
	if got := RenderInject(inj, DefaultRenderLimits()); got != want {
		t.Fatalf("render inject mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
	// 歧义候选不带 summary / facts。
	if strings.Contains(want, "不应出现") {
		t.Fatal("golden should not contain ambiguous summary/facts")
	}
	if RenderInject(nil, DefaultRenderLimits()) != "" || RenderInject(&Inject{V: SchemaVersion}, DefaultRenderLimits()) != "" {
		t.Fatal("empty inject should render empty")
	}
	// person-only 也产出非空 <resource_zone>。
	personOnly := RenderInject(&Inject{V: SchemaVersion, Entries: []InjectEntry{
		{Kind: KindPerson, Reason: ReasonPersonMatch, Person: &Person{ID: "p9", Name: "甲"}},
	}}, DefaultRenderLimits())
	if personOnly != "<resource_zone>\n- p:p9 甲\n</resource_zone>" {
		t.Fatalf("person-only render = %q", personOnly)
	}

	// 渲染期截断：summary 与 fact quote 按 limits 截断并加 …；不改原始 extra。
	longSummary := "一二三四五六七八九十"
	longQuote := "甲乙丙丁戊己庚辛壬癸"
	limitInj := &Inject{V: SchemaVersion, Entries: []InjectEntry{
		{Kind: KindPerson, Reason: ReasonPersonMatch,
			Person:      &Person{ID: "p1", Name: "甲", Summary: longSummary},
			PersonFacts: []PersonFactBrief{{Date: "2026-01-01", Topic: "家庭", Quote: longQuote}}},
	}}
	limited := RenderInject(limitInj, RenderLimits{SummaryMaxRunes: 4, FactQuoteMaxChars: 3})
	for _, frag := range []string{": 一二三四…", ": 甲乙丙…"} {
		if !strings.Contains(limited, frag) {
			t.Fatalf("limited render missing %q:\n%s", frag, limited)
		}
	}
	if strings.Contains(limited, longSummary) || strings.Contains(limited, longQuote) {
		t.Fatalf("limits not applied: %s", limited)
	}
	if limitInj.Entries[0].Person.Summary != longSummary || limitInj.Entries[0].PersonFacts[0].Quote != longQuote {
		t.Fatalf("RenderInject mutated extra: %+v", limitInj.Entries[0])
	}
	// 长度未超限不截断（多少限制不改变正常输出）。
	exact := RenderInject(limitInj, RenderLimits{SummaryMaxRunes: utf8.RuneCountInString(longSummary), FactQuoteMaxChars: utf8.RuneCountInString(longQuote)})
	if strings.Contains(exact, "…") || !strings.Contains(exact, ": "+longSummary) || !strings.Contains(exact, ": "+longQuote) {
		t.Fatalf("exact-limit render should not add ellipsis: %s", exact)
	}
	// limits <=0 回落 schema 上限（4000 / 2000）。
	hugeSummary := strings.Repeat("字", SchemaSummaryMaxRunes+5)
	hugeQuote := strings.Repeat("言", SchemaFactQuoteMaxRunes+5)
	hugeInj := &Inject{V: SchemaVersion, Entries: []InjectEntry{
		{Kind: KindPerson, Reason: ReasonPersonMatch,
			Person:      &Person{ID: "p1", Name: "甲", Summary: hugeSummary},
			PersonFacts: []PersonFactBrief{{Date: "2026-01-01", Topic: "家庭", Quote: hugeQuote}}},
	}}
	for _, limits := range []RenderLimits{{}, {SummaryMaxRunes: -1, FactQuoteMaxChars: -1}} {
		out := RenderInject(hugeInj, limits)
		if !strings.Contains(out, strings.Repeat("字", SchemaSummaryMaxRunes)+"…") ||
			!strings.Contains(out, strings.Repeat("言", SchemaFactQuoteMaxRunes)+"…") {
			t.Fatalf("fallback limits %+v did not truncate to schema max (len=%d)", limits, len(out))
		}
	}
}
