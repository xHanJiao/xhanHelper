package agent

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

func TestPersonLoopConfigAndPrompts(t *testing.T) {
	cfg := config.PersonConfig{LoopMaxIterations: 5, SummaryMaxRunes: 800}
	got := normalizePersonLoopConfig(cfg)
	if got.LoopMaxIterations != 5 || got.SummaryMaxRunes != 800 || got.MaxCards != config.PersonDefaultMaxCards {
		t.Fatalf("normalizePersonLoopConfig must fill defaults: %+v", got)
	}
	if !strings.Contains(personLoopSystemPrompt, personSummaryTemplate) {
		t.Error("system prompt must embed summary template")
	}
	if !strings.Contains(personLoopSystemPrompt, "不向用户发问确认") {
		t.Error("system prompt must forbid user confirmation")
	}
	if !strings.Contains(personLoopInstruction, "merge_person") || !strings.Contains(personLoopInstruction, "forget_person") {
		t.Error("instruction must list merge/forget rules")
	}
	if !strings.Contains(personLoopFinalRoundPrompt, "不要再调用任何工具") {
		t.Error("final round prompt wrong")
	}
	// 人物摘要口径：人物词条体；不再使用旧事件式小传口径。
	for _, want := range []string{"人物词条体", "首句定位", "中段主题化", "尾段近况", "目标 200–400 字", "语音识别错字", "又称…"} {
		if !strings.Contains(personSummaryTemplate, want) {
			t.Errorf("summary template missing %q", want)
		}
	}
	if regexp.MustCompile(`事件式|小传|300\s*[-–—]\s*600|按时间顺序|按时间/重要度`).MatchString(personSummaryTemplate) {
		t.Error("summary template still contains old wording")
	}

	// nil 依赖必须 panic 炸在明处。
	defer func() {
		if recover() == nil {
			t.Fatal("NewPersonLoop nil deps must panic")
		}
	}()
	NewPersonLoop(nil, config.DefaultPersonConfig())
}

func TestPersonLoopToolDefs(t *testing.T) {
	defs := personLoopToolDefs(8)
	if len(defs) != 1 || defs[0].Name != personToolGroup || len(defs[0].Functions) != 10 {
		t.Fatalf("tool defs wrong: %+v", defs)
	}
	byName := map[string]llm.FuncDef{}
	for _, f := range defs[0].Functions {
		byName[f.Name] = f
		if f.Description == "" {
			t.Errorf("func %s missing description", f.Name)
		}
	}
	required := map[string][]string{
		"search_person":  {"keyword"},
		"get_person":     {"person_id"},
		"create_person":  {"name"},
		"update_person":  {"person_id"},
		"add_fact":       {"person_id", "quote"},
		"replace_fact":   {"fact_id"},
		"remove_fact":    {"fact_id"},
		"update_summary": {"person_id", "summary"},
		"merge_person":   {"keep_id", "merge_id"},
		"forget_person":  {"person_id"},
	}
	for fn, req := range required {
		f, ok := byName[fn]
		if !ok {
			t.Errorf("missing func %s", fn)
			continue
		}
		params, _ := f.Parameters["properties"].(map[string]interface{})
		for _, r := range req {
			if _, ok := params[r]; !ok {
				t.Errorf("func %s missing param %s", fn, r)
			}
		}
	}
}

func TestPersonLoopPrecandidates(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟", Aliases: `["阿勇"]`})
	env.seedPerson(model.Person{ID: "p2", Name: "乐乐", Relation: "朋友"})
	env.seedPerson(model.Person{ID: "p3", Name: "老王", Relation: "乐乐的朋友"})
	env.seedPerson(model.Person{ID: "p4", Name: "小李", Aliases: `["小勇"]`})
	env.seedPerson(model.Person{ID: "p5", Name: "常勇旧", Status: model.PersonStatusForgotten})
	env.seedPerson(model.Person{ID: "p6", Name: "常勇别", UserID: "u2"})
	loop := env.newPersonLoop(config.DefaultPersonConfig(), &personTestFakeLLM{}, nil)
	got, err := loop.precandidates(context.Background(), "u1", tool.PersonCandidate{
		Name: "常勇", Aliases: []string{"小勇"}, Note: "常勇、乐乐",
	})
	if err != nil {
		t.Fatalf("precandidates: %v", err)
	}
	ids := map[string]bool{}
	for _, p := range got {
		ids[p.ID] = true
	}
	for _, want := range []string{"p1", "p2", "p3", "p4"} {
		if !ids[want] {
			t.Errorf("precandidates missing %s: %+v", want, got)
		}
	}
	for _, unwanted := range []string{"p5", "p6"} {
		if ids[unwanted] {
			t.Errorf("precandidates must exclude %s", unwanted)
		}
	}
	// exact alias match even without keyword search.
	env2 := newPersonTestEnv(t)
	env2.seedPerson(model.Person{ID: "alias-card", Name: "小李", Aliases: `["阿勇"]`})
	loop2 := env2.newPersonLoop(config.DefaultPersonConfig(), &personTestFakeLLM{}, nil)
	got, err = loop2.precandidates(context.Background(), "u1", tool.PersonCandidate{Name: "张全蛋", Aliases: []string{"阿勇"}})
	if err != nil || len(got) != 1 || got[0].ID != "alias-card" {
		t.Fatalf("exact alias match wrong: %+v err=%v", got, err)
	}

	// cap at 20.
	envCap := newPersonTestEnv(t)
	var aliases []string
	for i := 0; i < 25; i++ {
		kw := "关键词" + string(rune('A'+i))
		aliases = append(aliases, kw)
		envCap.seedPerson(model.Person{ID: "cap-" + kw, Name: kw + "卡"})
	}
	loopCap := envCap.newPersonLoop(config.DefaultPersonConfig(), &personTestFakeLLM{}, nil)
	got, err = loopCap.precandidates(context.Background(), "u1", tool.PersonCandidate{Name: "无此人", Aliases: aliases})
	if err != nil || len(got) != 20 {
		t.Fatalf("precandidates cap should be 20, got %d err=%v", len(got), err)
	}

	// DB error propagates.
	envErr := newPersonTestEnv(t)
	envErr.db.Migrator().DropTable(&model.Person{})
	loopErr := envErr.newPersonLoop(config.DefaultPersonConfig(), &personTestFakeLLM{}, nil)
	if _, err := loopErr.precandidates(context.Background(), "u1", tool.PersonCandidate{Name: "常勇"}); err == nil {
		t.Fatal("precandidates must surface db error")
	}
}

func TestPersonLoopRenderPersonInput(t *testing.T) {
	env := newPersonTestEnv(t)
	p := env.seedPerson(model.Person{ID: "p1", Name: "常<勇", Aliases: `["阿&勇"]`, Circle: "家人", Relation: "弟弟", Summary: "摘要<内容>", IsCore: true})
	env.seedFact(model.PersonFact{PersonID: p.ID, Quote: "常勇在<西安>", Topic: "住址", SaidAt: env.now})
	st := personTestState(env, tool.PersonCandidate{Name: "常<勇", Aliases: []string{"阿&勇"}, Relation: "弟弟<", Circle: "家人", Note: "note&<x>"}, "常勇是我弟弟")
	st.resultAction = "none"
	input, err := env.newPersonLoop(config.DefaultPersonConfig(), &personTestFakeLLM{}, nil).renderPersonInput(context.Background(), st, []model.Person{p})
	if err != nil {
		t.Fatalf("renderPersonInput: %v", err)
	}
	for _, want := range []string{
		"<candidate>", "name: 常&lt;勇", "aliases: 阿&amp;勇", "relation: 弟弟&lt;", "circle: 家人",
		"  - 常勇是我弟弟", "note: note&amp;&lt;x&gt;", "</candidate>",
		`<card id="p1" name="常&lt;勇" aliases="阿&amp;勇" circle="家人" relation="弟弟" is_core="true">`,
		"<summary>摘要&lt;内容&gt;</summary>",
		`<fact id="`, `date="` + env.now.UTC().Format("2006-01-02") + `" topic="住址">常勇在&lt;西安&gt;</fact>`,
		"</candidates>",
	} {
		if !strings.Contains(input, want) {
			t.Errorf("render input missing %q:\n%s", want, input)
		}
	}
	// no candidates branch.
	stEmpty := personTestState(env, tool.PersonCandidate{Name: "无候选"})
	empty, err := env.newPersonLoop(config.DefaultPersonConfig(), &personTestFakeLLM{}, nil).renderPersonInput(context.Background(), stEmpty, nil)
	if err != nil || !strings.Contains(empty, "（无候选卡）") {
		t.Fatalf("empty candidates render wrong: %q err=%v", empty, err)
	}
	// candidate facts load failure is degraded (input still renders card without fact lines).
	envNoFacts := newPersonTestEnv(t)
	p2 := envNoFacts.seedPerson(model.Person{ID: "p2", Name: "常勇"})
	envNoFacts.db.Migrator().DropTable(&model.PersonFact{})
	st2 := personTestState(envNoFacts, tool.PersonCandidate{Name: "常勇"})
	in2, err := envNoFacts.newPersonLoop(config.DefaultPersonConfig(), &personTestFakeLLM{}, nil).renderPersonInput(context.Background(), st2, []model.Person{p2})
	if err != nil || !strings.Contains(in2, `<card id="p2"`) || strings.Contains(in2, "<fact ") {
		t.Fatalf("degraded render wrong: %q err=%v", in2, err)
	}
	// InjectFacts <= 0 skips fact query (still renders card).
	zeroCfgLoop := &PersonLoop{deps: env.loopDeps(&personTestFakeLLM{}, nil), cfg: config.PersonConfig{}}
	inZero, err := zeroCfgLoop.renderPersonInput(context.Background(), st2, []model.Person{p2})
	if err != nil || !strings.Contains(inZero, `<card id="p2"`) {
		t.Fatalf("zero inject facts should still render card: %q err=%v", inZero, err)
	}
}

func TestPersonLoopRecordInline_CreateWithFallbackSummary(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedConversation("c1", false)
	msgAt := env.now.Add(-5 * time.Minute).Truncate(time.Millisecond)
	env.seedMessage(model.Message{ID: "m1", ConversationID: "c1", Role: "user", Content: "我弟弟常勇是我弟弟，在西安工作", CreatedAt: msgAt})

	bg := &personTestFakeLLM{script: []llm.Message{
		{ToolCalls: []llm.ToolCall{personTestToolCall("call-1", "person__create_person",
			`{"name":"常勇","relation":"弟弟","circle":"家人","aliases":["阿勇"],"is_core":true,"facts":["常勇是我弟弟"]}`)}},
		{Content: "已记录人物卡"},
	}}
	flash := &personTestFakeLLM{script: []llm.Message{{Content: "  常勇是用户的弟弟。  "}}}
	loop := env.newPersonLoop(config.DefaultPersonConfig(), flash, bg)

	data, err := loop.RecordInline(context.Background(), "u1", "c1", "m1", tool.PersonCandidate{
		Name: "常勇", Aliases: []string{"阿勇"}, Relation: "弟弟", Circle: "家人",
		Facts: []string{"常勇是我弟弟", "不是原话的编造"}, Note: "用户介绍弟弟",
	})
	if err != nil {
		t.Fatalf("RecordInline: %v", err)
	}
	var out map[string]string
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if len(out) != 3 || out["action"] != "created" || out["name"] != "常勇" || out["person_id"] == "" {
		t.Fatalf("result shape wrong (must not include summary): %+v", out)
	}
	pid := out["person_id"]
	person, _ := env.people.FindByID(context.Background(), "u1", pid)
	if person == nil || person.Summary != "常勇是用户的弟弟。" || !person.IsCore || person.Relation != "弟弟" {
		t.Fatalf("person after fallback summary wrong: %+v", person)
	}
	facts, _, _ := env.facts.ListActiveByCursor(context.Background(), "u1", pid, "", 10)
	if len(facts) != 1 {
		t.Fatalf("only verbatim fact should persist, got %+v", facts)
	}
	f := facts[0]
	if f.Quote != "常勇是我弟弟" || f.SourceID != "m1" || f.SourceConvID == nil || *f.SourceConvID != "c1" {
		t.Fatalf("fact provenance wrong: %+v", f)
	}
	if d := f.SaidAt.Sub(msgAt); d < -time.Millisecond || d > time.Millisecond {
		t.Errorf("said_at should come from user message: got %v want %v", f.SaidAt, msgAt)
	}
	// Loop used LLMBG when present; summary fallback used FlashLLM.
	if bg.calls != 2 || flash.calls != 1 {
		t.Fatalf("llm routing wrong: bg=%d flash=%d", bg.calls, flash.calls)
	}
	sc, ok := llmcost.ScenarioFromContext(bg.ctxs[0])
	if !ok || sc.SubCategory != llmcost.SubRecordPerson || sc.UserID != "u1" {
		t.Errorf("loop call scenario wrong: %+v ok=%v", sc, ok)
	}
	// First LLM request carries decision-loop system prompt and person + raw_content tools.
	if bg.reqs[0].SystemPrompt != personLoopSystemPrompt {
		t.Error("loop system prompt mismatch")
	}
	if len(bg.reqs[0].Tools) != 2 {
		t.Errorf("loop should expose person + raw_content tools, got %d", len(bg.reqs[0].Tools))
	}
	if !strings.Contains(bg.reqs[0].Messages[0].Content, "<candidate>") ||
		!strings.Contains(bg.reqs[0].Messages[0].Content, "note: 用户介绍弟弟") ||
		!strings.Contains(bg.reqs[0].Messages[0].Content, "（无候选卡）") {
		t.Errorf("loop input wrong: %s", bg.reqs[0].Messages[0].Content)
	}
	if flash.reqs[0].SystemPrompt != personSummaryTemplate {
		t.Errorf("fallback summary should use summary template: %s", flash.reqs[0].SystemPrompt)
	}
}

func TestPersonLoopRecordInline_ExistingCardAndUpdateSummarySkipsFallback(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedConversation("c1", false)
	env.seedMessage(model.Message{ID: "m1", ConversationID: "c1", Role: "user", Content: "常勇是我弟弟"})
	p := env.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟", Summary: "旧摘要"})
	env.seedFact(model.PersonFact{PersonID: p.ID, Quote: "旧事实原话", Topic: "家庭"})

	bg := &personTestFakeLLM{script: []llm.Message{
		{ToolCalls: []llm.ToolCall{personTestToolCall("c1", "person__add_fact", `{"person_id":"p1","quote":"常勇是我弟弟"}`)}},
		{ToolCalls: []llm.ToolCall{personTestToolCall("c2", "person__update_summary", `{"person_id":"p1","summary":"循环写的摘要"}`)}},
		{Content: "完成"},
	}}
	flash := &personTestFakeLLM{}
	loop := env.newPersonLoop(config.DefaultPersonConfig(), flash, bg)
	data, err := loop.RecordInline(context.Background(), "u1", "c1", "m1", tool.PersonCandidate{
		Name: "常勇", Facts: []string{"常勇是我弟弟"},
	})
	if err != nil {
		t.Fatalf("RecordInline: %v", err)
	}
	var out map[string]string
	_ = json.Unmarshal(data, &out)
	if out["action"] != "facts_added" || out["person_id"] != "p1" {
		t.Fatalf("result wrong: %+v", out)
	}
	if flash.calls != 0 {
		t.Errorf("fallback summary must not call LLM when loop already wrote summary: calls=%d", flash.calls)
	}
	got, _ := env.people.FindByID(context.Background(), "u1", "p1")
	if got.Summary != "循环写的摘要" {
		t.Errorf("summary should come from loop update_summary: %q", got.Summary)
	}
	// existing candidate card + its fact must be rendered into the loop input.
	in := bg.reqs[0].Messages[0].Content
	if !strings.Contains(in, `<card id="p1"`) || !strings.Contains(in, "旧摘要") ||
		!strings.Contains(in, `<fact id="`) || !strings.Contains(in, "旧事实原话") {
		t.Errorf("candidate card/facts missing from input: %s", in)
	}
}

func TestPersonLoopRecordInline_NoneAndErrors(t *testing.T) {
	// none decision (model calls no tool) -> action none, no summary LLM.
	env := newPersonTestEnv(t)
	bg := &personTestFakeLLM{script: []llm.Message{{Content: "无需写入"}}}
	flash := &personTestFakeLLM{}
	loop := env.newPersonLoop(config.DefaultPersonConfig(), flash, bg)
	data, err := loop.RecordInline(context.Background(), "u1", "c1", "", tool.PersonCandidate{Name: "常勇"})
	if err != nil {
		t.Fatalf("RecordInline none: %v", err)
	}
	var out map[string]string
	_ = json.Unmarshal(data, &out)
	if len(out) != 3 || out["action"] != "none" || out["person_id"] != "" || out["name"] != "" {
		t.Fatalf("none result wrong: %+v", out)
	}
	if flash.calls != 0 {
		t.Error("none must not trigger fallback summary")
	}
	all, _ := env.people.ListActive(context.Background(), "u1", 10, 0)
	if len(all) != 0 {
		t.Fatalf("none must not write people: %+v", all)
	}

	// LLM error propagates wrapped.
	envErr := newPersonTestEnv(t)
	bgErr := &personTestFakeLLM{errs: map[int]error{0: errors.New("llm down")}}
	loopErr := envErr.newPersonLoop(config.DefaultPersonConfig(), &personTestFakeLLM{}, bgErr)
	if _, err := loopErr.RecordInline(context.Background(), "u1", "", "", tool.PersonCandidate{Name: "常勇"}); err == nil || !strings.Contains(err.Error(), "person loop run") {
		t.Fatalf("LLM error must propagate: %v", err)
	}

	// precandidates error propagates wrapped.
	envPre := newPersonTestEnv(t)
	envPre.db.Migrator().DropTable(&model.Person{})
	loopPre := envPre.newPersonLoop(config.DefaultPersonConfig(), &personTestFakeLLM{}, &personTestFakeLLM{})
	if _, err := loopPre.RecordInline(context.Background(), "u1", "", "", tool.PersonCandidate{Name: "常勇"}); err == nil || !strings.Contains(err.Error(), "person loop precandidates") {
		t.Fatalf("precandidates error must propagate: %v", err)
	}
}

func TestPersonLoopRecordInline_FactsCapsAndEmptyConv(t *testing.T) {
	// >8 facts are truncated at entry; create_person caps again.
	env := newPersonTestEnv(t)
	env.seedConversation("c1", false)
	facts := make([]string, 0, 10)
	for i := 0; i < 10; i++ {
		facts = append(facts, "常勇事实编号"+string(rune('A'+i)))
	}
	env.seedMessage(model.Message{ID: "m1", ConversationID: "c1", Role: "user", Content: strings.Join(facts, "；")})
	factsJSON, _ := json.Marshal(map[string]any{"name": "常勇", "relation": "弟弟", "facts": facts})
	bg := &personTestFakeLLM{script: []llm.Message{
		{ToolCalls: []llm.ToolCall{personTestToolCall("c1", "person__create_person", string(factsJSON))}},
		{Content: "完成"},
	}}
	flash := &personTestFakeLLM{script: []llm.Message{{Content: "常勇是用户的弟弟。"}}}
	loop := env.newPersonLoop(config.DefaultPersonConfig(), flash, bg)
	data, err := loop.RecordInline(context.Background(), "u1", "c1", "m1", tool.PersonCandidate{
		Name: "常勇", Relation: "弟弟", Facts: facts,
	})
	if err != nil {
		t.Fatalf("RecordInline: %v", err)
	}
	var out map[string]string
	_ = json.Unmarshal(data, &out)
	persisted, _, _ := env.facts.ListActiveByCursor(context.Background(), "u1", out["person_id"], "", 50)
	if len(persisted) != personLoopMaxFactsPerCall {
		t.Fatalf("facts should cap at %d, got %d", personLoopMaxFactsPerCall, len(persisted))
	}

	// empty conv => facts dropped; bare card gets no summary LLM call.
	envEmpty := newPersonTestEnv(t)
	bgE := &personTestFakeLLM{script: []llm.Message{
		{ToolCalls: []llm.ToolCall{personTestToolCall("c1", "person__create_person", `{"name":"常勇","facts":["常勇是我弟弟"]}`)}},
		{Content: "完成"},
	}}
	flashE := &personTestFakeLLM{}
	loopE := envEmpty.newPersonLoop(config.DefaultPersonConfig(), flashE, bgE)
	data, err = loopE.RecordInline(context.Background(), "u1", "", "", tool.PersonCandidate{
		Name: "常勇", Facts: []string{"常勇是我弟弟"},
	})
	if err != nil {
		t.Fatalf("RecordInline empty conv: %v", err)
	}
	_ = json.Unmarshal(data, &out)
	if out["action"] != "created" {
		t.Fatalf("empty conv create result wrong: %+v", out)
	}
	persisted, _, _ = envEmpty.facts.ListActiveByCursor(context.Background(), "u1", out["person_id"], "", 50)
	if len(persisted) != 0 {
		t.Fatalf("empty conv must drop all facts, got %+v", persisted)
	}
	if flashE.calls != 0 {
		t.Fatalf("bare new card must skip summary LLM, calls=%d", flashE.calls)
	}
	gotE, _ := envEmpty.people.FindByID(context.Background(), "u1", out["person_id"])
	if gotE.Summary != "" {
		t.Fatalf("bare card summary should stay empty: %q", gotE.Summary)
	}

	// missing userMsgID/said_at fallback to now; message table broken still degrades.
	envNoMsg := newPersonTestEnv(t)
	envNoMsg.db.Migrator().DropTable(&model.Message{})
	bgN := &personTestFakeLLM{script: []llm.Message{
		{ToolCalls: []llm.ToolCall{personTestToolCall("c1", "person__create_person", `{"name":"常勇"}`)}},
		{Content: "完成"},
	}}
	loopN := envNoMsg.newPersonLoop(config.DefaultPersonConfig(), &personTestFakeLLM{}, bgN)
	data, err = loopN.RecordInline(context.Background(), "u1", "c1", "missing-msg", tool.PersonCandidate{
		Name: "常勇", Facts: []string{"常勇是我弟弟"},
	})
	if err != nil {
		t.Fatalf("RecordInline broken messages should still create bare card: %v", err)
	}
	_ = json.Unmarshal(data, &out)
	if out["action"] != "created" {
		t.Fatalf("broken messages result wrong: %+v", out)
	}
}

func TestPersonLoopRecordInline_UserMsgTimeLookup(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedConversation("c1", false)
	env.seedMessage(model.Message{ID: "m1", ConversationID: "c1", Role: "user", Content: "常勇是我弟弟", CreatedAt: env.now.Add(-2 * time.Hour)})
	env.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟"})
	bg := &personTestFakeLLM{script: []llm.Message{
		{ToolCalls: []llm.ToolCall{personTestToolCall("c1", "person__add_fact", `{"person_id":"p1","quote":"常勇是我弟弟"}`)}},
		{Content: "完成"},
	}}
	flash := &personTestFakeLLM{script: []llm.Message{{Content: "摘要"}}}
	loop := env.newPersonLoop(config.DefaultPersonConfig(), flash, bg)
	if _, err := loop.RecordInline(context.Background(), "u1", "c1", "missing-msg", tool.PersonCandidate{
		Name: "常勇", Facts: []string{"常勇是我弟弟"},
	}); err != nil {
		t.Fatalf("RecordInline: %v", err)
	}
	facts, _, _ := env.facts.ListActiveByCursor(context.Background(), "u1", "p1", "", 10)
	if len(facts) != 1 {
		t.Fatalf("fact missing: %+v", facts)
	}
	if time.Since(facts[0].SaidAt) > time.Minute {
		t.Errorf("missing userMsgID should fallback said_at to now: %v", facts[0].SaidAt)
	}
}
