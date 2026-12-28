package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

func TestBuildPersonSummaryInput(t *testing.T) {
	base := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	p := model.Person{Name: "常<勇", Aliases: `["阿&勇","CJ"]`, Circle: "家人", Relation: "弟弟>", IsCore: true}
	facts := []model.PersonFact{
		{ID: "f2", SaidAt: base.Add(2 * time.Hour), Topic: "社交", Quote: "第二条<原话>"},
		{ID: "f1", SaidAt: base.Add(time.Hour), Topic: "家庭", Quote: "第一条&原话"},
		{ID: "f3", SaidAt: base.Add(time.Hour), Topic: "家庭", Quote: "同时间 id 较大"},
	}
	in := BuildPersonSummaryInput(PersonSummaryInput{
		Person: p, Facts: facts, CurrentSummary: "旧<摘要>", Changed: true,
		ChangedNotes: []string{"新增事实: a&b", "改名 x→y"},
	})
	for _, want := range []string{
		"<current_summary>旧&lt;摘要&gt;</current_summary>",
		`<person_meta name="常&lt;勇" circle="家人" relation="弟弟&gt;" aliases="阿&amp;勇 / CJ" is_core="true" changed="true" />`,
		"- [2026-12-27] [家庭]: 第一条&amp;原话",
		"- [2026-12-27] [家庭]: 同时间 id 较大",
		"- [2026-12-27] [社交]: 第二条&lt;原话&gt;",
		"<changed>", "- 新增事实: a&amp;b", "- 改名 x→y", "</changed>",
	} {
		if !strings.Contains(in, want) {
			t.Errorf("summary input missing %q:\n%s", want, in)
		}
	}
	if strings.Index(in, "第一条") > strings.Index(in, "第二条") {
		t.Error("facts must be sorted ascending by said_at")
	}
	// same timestamp tie ordered by ID asc: f3 has id f3 > f2? f2 has later time; compare f1 vs f3 only.
	idxF1 := strings.Index(in, "第一条")
	idxF3 := strings.Index(in, "同时间")
	if idxF1 > idxF3 {
		t.Error("same said_at must tie-break by id asc (f1 before f3)")
	}

	// rune budget drops oldest facts first.
	budget := BuildPersonSummaryInput(PersonSummaryInput{
		Person:        p,
		Facts:         facts,
		MaxInputRunes: 55,
	})
	if strings.Contains(budget, "第一条") || !strings.Contains(budget, "第二条") {
		t.Errorf("rune budget should drop oldest and keep newest:\n%s", budget)
	}
	// budget smaller than every line drops all facts.
	none := BuildPersonSummaryInput(PersonSummaryInput{Person: p, Facts: facts, MaxInputRunes: 1})
	if strings.Contains(none, "[家庭]") || !strings.Contains(none, "<facts>\n</facts>") {
		t.Errorf("tiny budget should leave empty facts block:\n%s", none)
	}
	// empty input / corrupt aliases no panic.
	empty := BuildPersonSummaryInput(PersonSummaryInput{Person: model.Person{Name: "甲", Aliases: "{bad"}})
	if !strings.Contains(empty, `aliases=""`) || !strings.Contains(empty, `changed="false"`) {
		t.Errorf("empty input meta wrong:\n%s", empty)
	}
}

func TestPersonSummaryPromptAndCallLLM(t *testing.T) {
	if !strings.Contains(personSummarySystemPrompt(true), personSummaryPrivacySuffix) {
		t.Error("privacy prompt must include suffix")
	}
	if !strings.Contains(personSummarySystemPrompt(true), "本段优先覆盖前文「保留旧摘要稳定信息」") {
		t.Error("privacy prompt must override stable-info retention")
	}
	if !strings.Contains(personSummarySystemPrompt(false), "已被 replaced/removed 的旧事实") {
		t.Error("normal prompt must exclude replaced/removed facts from stable retention")
	}
	if strings.Contains(personSummarySystemPrompt(false), personSummaryPrivacySuffix) {
		t.Error("normal prompt must not include privacy suffix")
	}
	if _, err := callPersonSummaryLLM(context.Background(), nil, "u1", "in", false); err == nil || !strings.Contains(err.Error(), "nil") {
		t.Fatalf("nil client must error: %v", err)
	}
	fake := &personTestFakeLLM{script: []llm.Message{{Content: "  摘要正文  "}}}
	out, err := callPersonSummaryLLM(context.Background(), fake, "u1", "<facts></facts>", true)
	if err != nil || out != "摘要正文" {
		t.Fatalf("callPersonSummaryLLM out=%q err=%v", out, err)
	}
	if fake.lastReq.SystemPrompt != personSummarySystemPrompt(true) || fake.lastReq.UserID != "u1" ||
		len(fake.lastReq.Messages) != 1 || fake.lastReq.Messages[0].Role != "user" || fake.lastReq.Messages[0].Content != "<facts></facts>" {
		t.Fatalf("request wrong: %+v", fake.lastReq)
	}
	fail := &personTestFakeLLM{errs: map[int]error{0: errors.New("boom")}}
	if _, err := callPersonSummaryLLM(context.Background(), fail, "u1", "in", false); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("llm error must propagate: %v", err)
	}
}

func TestValidatePersonSummaryOutput(t *testing.T) {
	if err := validatePersonSummaryOutput("正常摘要", 10, 1, "弟弟"); err != nil {
		t.Errorf("valid summary rejected: %v", err)
	}
	if err := validatePersonSummaryOutput(strings.Repeat("字", 11), 10, 1, "弟弟"); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Errorf("over-limit summary must fail: %v", err)
	}
	if err := validatePersonSummaryOutput("", 10, 1, ""); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Errorf("empty with facts must fail: %v", err)
	}
	if err := validatePersonSummaryOutput("  ", 10, 0, "弟弟"); err == nil {
		t.Error("empty with relation must fail")
	}
	if err := validatePersonSummaryOutput("", 10, 0, " "); err != nil {
		t.Errorf("empty without facts/relation should pass: %v", err)
	}
}

func TestLoadPersonSummaryFacts(t *testing.T) {
	env := newPersonTestEnv(t)
	p := env.seedPerson(model.Person{ID: "p1", Name: "常勇"})
	for i := 0; i < 5; i++ {
		env.seedFact(model.PersonFact{PersonID: p.ID, Quote: "事实" + string(rune('A'+i)), SaidAt: env.now.Add(time.Duration(i) * time.Hour)})
	}
	cfg := config.PersonConfig{SummaryInputFacts: 2}.Effective()
	deps := env.loopDeps(&personTestFakeLLM{}, nil)
	recent, err := loadPersonSummaryFacts(context.Background(), deps, cfg, "u1", p.ID, false)
	if err != nil || len(recent) != 2 {
		t.Fatalf("recent facts wrong: %+v err=%v", recent, err)
	}
	if recent[0].Quote != "事实E" || recent[1].Quote != "事实D" {
		t.Errorf("recent should be newest first: %+v", recent)
	}
	all, err := loadPersonSummaryFacts(context.Background(), deps, cfg, "u1", p.ID, true)
	if err != nil || len(all) != 5 {
		t.Fatalf("privacy facts should be all: %+v err=%v", all, err)
	}
	// error path.
	env.db.Migrator().DropTable(&model.PersonFact{})
	if _, err := loadPersonSummaryFacts(context.Background(), deps, cfg, "u1", p.ID, false); err == nil {
		t.Fatal("non-privacy load must surface error")
	}
	if _, err := loadPersonSummaryFacts(context.Background(), deps, cfg, "u1", p.ID, true); err == nil {
		t.Fatal("privacy load must surface error")
	}
}

func TestFallbackSummary(t *testing.T) {
	env := newPersonTestEnv(t)
	p := env.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟", Summary: "旧摘要"})
	env.seedFact(model.PersonFact{PersonID: p.ID, Quote: "常勇是我弟弟"})
	cfg := config.PersonConfig{SummaryMaxRunes: 20}.Effective()

	// person missing => nil no LLM call.
	flash := &personTestFakeLLM{}
	loop := env.newPersonLoop(cfg, flash, nil)
	if err := loop.fallbackSummary(context.Background(), personTestState(env, tool.PersonCandidate{Name: "常勇"}), "ghost"); err != nil {
		t.Fatalf("missing person should no-op: %v", err)
	}
	if flash.calls != 0 {
		t.Errorf("missing person must not call LLM: %d", flash.calls)
	}

	// created bare card (no facts, no relation) => no summary.
	freshEnv := newPersonTestEnv(t)
	bare := freshEnv.seedPerson(model.Person{ID: "bare", Name: "常勇"})
	relCard := freshEnv.seedPerson(model.Person{ID: "rel", Name: "常勇哥", Relation: "弟弟"})
	flashBare := &personTestFakeLLM{}
	loopBare := freshEnv.newPersonLoop(cfg, flashBare, nil)
	stBare := personTestState(freshEnv, tool.PersonCandidate{Name: "常勇"})
	stBare.createdThisCall[bare.ID] = true
	if err := loopBare.fallbackSummary(context.Background(), stBare, bare.ID); err != nil {
		t.Fatalf("bare new card should skip: %v", err)
	}
	if flashBare.calls != 0 {
		t.Error("bare new card must not call LLM")
	}
	// created card with relation still generates summary.
	flashRel := &personTestFakeLLM{script: []llm.Message{{Content: "常勇是用户的弟弟。"}}}
	loopRel := freshEnv.newPersonLoop(cfg, flashRel, nil)
	stRel := personTestState(freshEnv, tool.PersonCandidate{Name: "常勇"})
	stRel.createdThisCall[relCard.ID] = true
	if err := loopRel.fallbackSummary(context.Background(), stRel, relCard.ID); err != nil {
		t.Fatalf("created card with relation should summarize: %v", err)
	}
	if flashRel.calls != 1 {
		t.Errorf("created card with relation should call LLM once: %d", flashRel.calls)
	}

	st := personTestState(env, tool.PersonCandidate{Name: "常勇"})
	st.changedNotes[p.ID] = []string{"新增事实: 常勇是我弟弟"}

	// LLM error.
	flash.errs = map[int]error{0: errors.New("llm down")}
	if err := loop.fallbackSummary(context.Background(), st, p.ID); err == nil || !strings.Contains(err.Error(), "summary llm") {
		t.Fatalf("llm error must propagate: %v", err)
	}

	// validation error (too long) keeps old summary.
	flashErr := &personTestFakeLLM{script: []llm.Message{{Content: strings.Repeat("长", 21)}}}
	loopErr := env.newPersonLoop(cfg, flashErr, nil)
	if err := loopErr.fallbackSummary(context.Background(), st, p.ID); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("too-long summary must fail: %v", err)
	}
	got, _ := env.people.FindByID(context.Background(), "u1", p.ID)
	if got.Summary != "旧摘要" {
		t.Fatalf("old summary should be kept on validation error: %q", got.Summary)
	}

	// success writes summary and sends normal prompt with changed notes.
	flashOK := &personTestFakeLLM{script: []llm.Message{{Content: "常勇是用户的弟弟。"}}}
	loopOK := env.newPersonLoop(cfg, flashOK, nil)
	if err := loopOK.fallbackSummary(context.Background(), st, p.ID); err != nil {
		t.Fatalf("fallback summary success: %v", err)
	}
	got, _ = env.people.FindByID(context.Background(), "u1", p.ID)
	if got.Summary != "常勇是用户的弟弟。" {
		t.Fatalf("summary not persisted: %q", got.Summary)
	}
	if flashOK.lastReq.SystemPrompt != personSummaryTemplate {
		t.Error("fallback should use normal summary prompt")
	}
	if !strings.Contains(flashOK.lastReq.Messages[0].Content, "新增事实: 常勇是我弟弟") ||
		!strings.Contains(flashOK.lastReq.Messages[0].Content, "常勇是我弟弟") {
		t.Errorf("fallback input missing facts/notes: %s", flashOK.lastReq.Messages[0].Content)
	}

	// person disappears before write -> no-op, no error.
	envGone := newPersonTestEnv(t)
	pGone := envGone.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟"})
	envGone.seedFact(model.PersonFact{PersonID: pGone.ID, Quote: "常勇是我弟弟"})
	flashGone := &personTestFakeLLM{onCall: func(int, *llm.ChatRequest) (llm.Message, error, bool) {
		envGone.db.Delete(&model.Person{}, "id = ?", pGone.ID)
		return llm.Message{Content: "摘要"}, nil, true
	}}
	loopGone := envGone.newPersonLoop(cfg, flashGone, nil)
	if err := loopGone.fallbackSummary(context.Background(), personTestState(envGone, tool.PersonCandidate{Name: "常勇"}), pGone.ID); err != nil {
		t.Fatalf("disappeared person should no-op: %v", err)
	}

	// load facts error.
	envErr := newPersonTestEnv(t)
	envErr.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟"})
	envErr.db.Migrator().DropTable(&model.PersonFact{})
	loopErr2 := envErr.newPersonLoop(cfg, &personTestFakeLLM{script: []llm.Message{{Content: "摘要"}}}, nil)
	if err := loopErr2.fallbackSummary(context.Background(), personTestState(envErr, tool.PersonCandidate{Name: "常勇"}), "p1"); err == nil {
		t.Fatal("facts load error must surface")
	}
}

func TestRecomputeAfterPurge(t *testing.T) {
	// success + dedupe + skip merged/forgotten/ghost/empty.
	env := newPersonTestEnv(t)
	p := env.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟", Summary: "旧摘要：常勇爱吃苹果"})
	env.seedFact(model.PersonFact{PersonID: p.ID, Quote: "常勇在西安工作"})
	merged := env.seedPerson(model.Person{ID: "merged", Name: "合并卡", Status: model.PersonStatusMerged, Summary: "保留合并摘要"})
	forgotten := env.seedPerson(model.Person{ID: "forgotten", Name: "忘掉卡", Status: model.PersonStatusForgotten, Summary: "保留忘掉摘要"})
	flash := &personTestFakeLLM{script: []llm.Message{{Content: "常勇是用户的弟弟。"}}}
	loop := env.newPersonLoop(config.DefaultPersonConfig(), flash, nil)
	loop.RecomputeAfterPurge(context.Background(), "u1", []string{"", "p1", "p1", merged.ID, forgotten.ID, "ghost"})
	if flash.calls != 1 {
		t.Fatalf("dedupe/skip should yield 1 LLM call, got %d", flash.calls)
	}
	got, _ := env.people.FindByID(context.Background(), "u1", p.ID)
	if got.Summary != "常勇是用户的弟弟。" {
		t.Fatalf("summary not recomputed: %q", got.Summary)
	}
	if flash.lastReq.SystemPrompt != personSummarySystemPrompt(true) {
		t.Error("purge recompute must use privacy summary prompt")
	}
	if !strings.Contains(flash.lastReq.Messages[0].Content, "常勇在西安工作") ||
		!strings.Contains(flash.lastReq.Messages[0].Content, "<current_summary>旧摘要：常勇爱吃苹果</current_summary>") {
		t.Errorf("purge input missing current summary or remaining facts: %s", flash.lastReq.Messages[0].Content)
	}
	gotM, _ := env.people.FindByID(context.Background(), "u1", merged.ID)
	gotF, _ := env.people.FindByID(context.Background(), "u1", forgotten.ID)
	if gotM.Summary != "保留合并摘要" || gotF.Summary != "保留忘掉摘要" {
		t.Errorf("skipped cards must keep summaries: %q %q", gotM.Summary, gotF.Summary)
	}

	// LLM failure keeps old summary, no panic.
	envFail := newPersonTestEnv(t)
	pFail := envFail.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟", Summary: "旧摘要"})
	envFail.seedFact(model.PersonFact{PersonID: pFail.ID, Quote: "常勇在西安"})
	loopFail := envFail.newPersonLoop(config.DefaultPersonConfig(), &personTestFakeLLM{errs: map[int]error{0: errors.New("down")}}, nil)
	loopFail.RecomputeAfterPurge(context.Background(), "u1", []string{pFail.ID})
	gotFail, _ := envFail.people.FindByID(context.Background(), "u1", pFail.ID)
	if gotFail.Summary != "旧摘要" {
		t.Fatalf("LLM failure must keep old summary: %q", gotFail.Summary)
	}

	// invalid output (too long) keeps old summary.
	envLong := newPersonTestEnv(t)
	pLong := envLong.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟", Summary: "旧摘要"})
	envLong.seedFact(model.PersonFact{PersonID: pLong.ID, Quote: "常勇在西安"})
	loopLong := envLong.newPersonLoop(config.PersonConfig{SummaryMaxRunes: 10}.Effective(),
		&personTestFakeLLM{script: []llm.Message{{Content: strings.Repeat("长", 11)}}}, nil)
	loopLong.RecomputeAfterPurge(context.Background(), "u1", []string{pLong.ID})
	gotLong, _ := envLong.people.FindByID(context.Background(), "u1", pLong.ID)
	if gotLong.Summary != "旧摘要" {
		t.Fatalf("too-long output must keep old summary: %q", gotLong.Summary)
	}

	// facts changed during LLM call -> signature mismatch, old summary kept.
	envChange := newPersonTestEnv(t)
	pChange := envChange.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟", Summary: "旧摘要"})
	envChange.seedFact(model.PersonFact{PersonID: pChange.ID, Quote: "常勇在西安"})
	flashChange := &personTestFakeLLM{onCall: func(int, *llm.ChatRequest) (llm.Message, error, bool) {
		envChange.seedFact(model.PersonFact{PersonID: pChange.ID, Quote: "并发新增事实"})
		return llm.Message{Content: "新摘要"}, nil, true
	}}
	loopChange := envChange.newPersonLoop(config.DefaultPersonConfig(), flashChange, nil)
	loopChange.RecomputeAfterPurge(context.Background(), "u1", []string{pChange.ID})
	gotChange, _ := envChange.people.FindByID(context.Background(), "u1", pChange.ID)
	if gotChange.Summary != "旧摘要" {
		t.Fatalf("facts change during recompute must keep old summary: %q", gotChange.Summary)
	}

	// empty output allowed when no facts and no relation.
	envEmpty := newPersonTestEnv(t)
	pEmpty := envEmpty.seedPerson(model.Person{ID: "p1", Name: "常勇", Summary: "旧摘要"})
	flashEmpty := &personTestFakeLLM{script: []llm.Message{{Content: "   "}}}
	loopEmpty := envEmpty.newPersonLoop(config.DefaultPersonConfig(), flashEmpty, nil)
	loopEmpty.RecomputeAfterPurge(context.Background(), "u1", []string{pEmpty.ID})
	gotEmpty, _ := envEmpty.people.FindByID(context.Background(), "u1", pEmpty.ID)
	if gotEmpty.Summary != "" {
		t.Fatalf("empty summary should clear card when no facts/relation: %q", gotEmpty.Summary)
	}

	// huge facts trigger rune-budget warn path but still write valid summary.
	envBig := newPersonTestEnv(t)
	pBig := envBig.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟", Summary: "旧摘要"})
	envBig.seedFact(model.PersonFact{PersonID: pBig.ID, Quote: strings.Repeat("事", 50)})
	envBig.seedFact(model.PersonFact{PersonID: pBig.ID, Quote: strings.Repeat("实", 50)})
	loopBig := envBig.newPersonLoop(config.PersonConfig{SummaryInputMaxRunes: 40}.Effective(),
		&personTestFakeLLM{script: []llm.Message{{Content: "压缩后的摘要"}}}, nil)
	loopBig.RecomputeAfterPurge(context.Background(), "u1", []string{pBig.ID})
	gotBig, _ := envBig.people.FindByID(context.Background(), "u1", pBig.ID)
	if gotBig.Summary != "压缩后的摘要" {
		t.Fatalf("big facts recompute should still write summary: %q", gotBig.Summary)
	}

	// DB error branches do not panic.
	envBroken := newPersonTestEnv(t)
	envBroken.db.Migrator().DropTable(&model.Person{})
	loopBroken := envBroken.newPersonLoop(config.DefaultPersonConfig(), &personTestFakeLLM{script: []llm.Message{{Content: "x"}}}, nil)
	loopBroken.RecomputeAfterPurge(context.Background(), "u1", []string{"p1"})

	envFactBroken := newPersonTestEnv(t)
	envFactBroken.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟"})
	envFactBroken.db.Migrator().DropTable(&model.PersonFact{})
	loopFactBroken := envFactBroken.newPersonLoop(config.DefaultPersonConfig(), &personTestFakeLLM{script: []llm.Message{{Content: "x"}}}, nil)
	loopFactBroken.RecomputeAfterPurge(context.Background(), "u1", []string{"p1"})

	// card disappears before final write -> no-op.
	envGone := newPersonTestEnv(t)
	pGone := envGone.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟", Summary: "旧摘要"})
	envGone.seedFact(model.PersonFact{PersonID: pGone.ID, Quote: "常勇在西安"})
	flashGone := &personTestFakeLLM{onCall: func(int, *llm.ChatRequest) (llm.Message, error, bool) {
		envGone.db.Delete(&model.Person{}, "id = ?", pGone.ID)
		return llm.Message{Content: "新摘要"}, nil, true
	}}
	loopGone := envGone.newPersonLoop(config.DefaultPersonConfig(), flashGone, nil)
	if err := loopGone.recomputeOneAfterPurge(context.Background(), "u1", pGone.ID); err != nil {
		t.Fatalf("disappeared card should no-op: %v", err)
	}
}
