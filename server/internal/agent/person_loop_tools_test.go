package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

func personTestState(env *personTestEnv, cand tool.PersonCandidate, candFacts ...string) *personLoopState {
	st := env.newPersonLoopState(config.DefaultPersonConfig(), "u1", "c1", "m1", cand, candFacts, env.now)
	st.candFacts = candFacts
	return st
}

func TestPersonLoopState_BasicsAndArgs(t *testing.T) {
	env := newPersonTestEnv(t)
	st := personTestState(env, tool.PersonCandidate{Name: "常勇"})
	if st.Name() != personToolGroup || st.Description() == "" {
		t.Fatalf("unexpected tool metadata: %q %q", st.Name(), st.Description())
	}
	if st.ReadOnlyFuncs() != nil {
		t.Fatal("loop closure tool ReadOnlyFuncs must be nil (all writable)")
	}
	funcs := st.Functions()
	if len(funcs) != 10 {
		t.Fatalf("want 10 closure funcs, got %d", len(funcs))
	}
	wantFuncs := map[string]bool{"search_person": true, "get_person": true, "create_person": true, "update_person": true,
		"add_fact": true, "replace_fact": true, "remove_fact": true, "update_summary": true, "merge_person": true, "forget_person": true}
	for _, f := range funcs {
		if !wantFuncs[f.Name] {
			t.Errorf("unexpected func %q", f.Name)
		}
	}

	// decodePersonArgs: null/empty allowed; unknown field rejected; malformed rejected.
	var a struct {
		Keyword string `json:"keyword"`
	}
	if err := decodePersonArgs(nil, &a); err != nil {
		t.Fatalf("nil args should decode: %v", err)
	}
	if err := decodePersonArgs(json.RawMessage("null"), &a); err != nil {
		t.Fatalf("null args should decode: %v", err)
	}
	if err := decodePersonArgs(json.RawMessage(`{"keyword":"常勇","unknown":1}`), &a); err == nil || !strings.Contains(err.Error(), "参数解析失败") {
		t.Fatalf("unknown field must fail, got %v", err)
	}
	if err := decodePersonArgs(json.RawMessage(`{bad`), &a); err == nil {
		t.Fatal("malformed json must fail")
	}

	// markAction: strong action wins, lower action cannot override.
	st.markAction("summary_updated", "p1", "甲")
	if st.resultAction != "summary_updated" || st.resultPersonID != "p1" || st.resultName != "甲" {
		t.Fatalf("markAction summary_updated: %+v", st)
	}
	st.markAction("none", "p0", "乙")
	if st.resultAction != "summary_updated" {
		t.Fatalf("weaker action must not override: %s", st.resultAction)
	}
	st.markAction("facts_added", "p2", "丙")
	st.markAction("updated", "p3", "丁")
	st.markAction("created", "p4", "戊")
	st.markAction("merged", "p5", "己")
	st.markAction("forgotten", "p6", "庚")
	if st.resultAction != "forgotten" || st.resultPersonID != "p6" || st.resultName != "庚" {
		t.Fatalf("strongest action must win: %s %s %s", st.resultAction, st.resultPersonID, st.resultName)
	}
	st.noteChange("p9", "变化")
	st.noteCorrection("p9", "纠正")
	if !st.changed["p9"] || !st.corrections["p9"] || len(st.changedNotes["p9"]) != 2 {
		t.Fatalf("noteChange/noteCorrection wrong: %+v %+v", st.changed, st.changedNotes)
	}

	// helpers
	if got := xmlEscape(`a&b<c>`); got != "a&amp;b&lt;c&gt;" {
		t.Errorf("xmlEscape=%q", got)
	}
	if got := truncateRunesForNote(strings.Repeat("字", 61)); len([]rune(got)) != 61 || !strings.HasSuffix(got, "…") {
		t.Errorf("long note truncate wrong: %q", got)
	}
	if got := truncateRunesForNote("短句"); got != "短句" {
		t.Errorf("short note should be unchanged: %q", got)
	}
	brief := personCardBrief(model.Person{ID: "p1", Name: "常勇", Aliases: "", Circle: "家人", Relation: "弟弟"})
	if arr, ok := brief["aliases"].([]string); !ok || len(arr) != 0 {
		t.Errorf("nil aliases should become empty slice: %#v", brief["aliases"])
	}
	factsBrief := personFactsBrief([]model.PersonFact{{ID: "f1", Quote: "原话", Topic: "家庭", SaidAt: env.now, SourceType: model.PersonSourceMessage}})
	if len(factsBrief) != 1 || factsBrief[0]["id"] != "f1" || factsBrief[0]["said_at"] != env.now.UTC().Format(time.RFC3339) {
		t.Errorf("personFactsBrief wrong: %+v", factsBrief)
	}
	if personConvPtr("") != nil || personConvPtr("   ") != nil {
		t.Error("blank conv must be nil")
	}
	if ptr := personConvPtr("c1"); ptr == nil || *ptr != "c1" {
		t.Error("conv ptr wrong")
	}
	rows := []model.Person{{Name: "甲", ID: "p1", Relation: "朋友"}, {Name: "乙", ID: "p2"}}
	if got := joinPersonBriefs(rows); !strings.Contains(got, `甲(p1, relation="朋友")`) || !strings.Contains(got, "乙(p2") {
		t.Errorf("joinPersonBriefs=%q", got)
	}

	// sortFactsAsc: ascending time, tie by id.
	facts := []model.PersonFact{
		{ID: "b", SaidAt: env.now},
		{ID: "c", SaidAt: env.now.Add(time.Hour)},
		{ID: "a", SaidAt: env.now},
	}
	sortFactsAsc(facts)
	if facts[0].ID != "a" || facts[1].ID != "b" || facts[2].ID != "c" {
		t.Errorf("sortFactsAsc wrong: %+v", facts)
	}

	// unknown Execute function.
	if res := personTestExecState(st, "no_such_func", nil); res.Success || !strings.Contains(res.Error, "unknown function") {
		t.Errorf("unknown function result=%+v", res)
	}

	// candidateAliasAllowed
	st.candAliases = []string{"阿勇", "CJ哥"}
	if err := st.candidateAliasAllowed("阿勇"); err != nil {
		t.Errorf("allowed alias rejected: %v", err)
	}
	if err := st.candidateAliasAllowed("路人"); err == nil || !strings.Contains(err.Error(), "不在本轮候选") {
		t.Errorf("non-candidate alias must fail: %v", err)
	}
	if err := st.candidateAliasAllowed("哥"); err == nil {
		t.Error("stopword alias must fail")
	}
	if err := st.candidateAliasAllowed(""); err == nil {
		t.Error("empty alias must fail")
	}

	// personAliasConflictWithOthers
	cards := []model.Person{
		{ID: "self", Name: "自己", Aliases: `["同名"]`, Status: model.PersonStatusActive},
		{ID: "other", Name: "常勇", Aliases: `["阿勇"]`, Status: model.PersonStatusActive},
		{ID: "forgotten", Name: "旧人", Aliases: `["旧名"]`, Status: model.PersonStatusForgotten},
	}
	conf, cerr := personAliasConflictWithOthers(cards, "self", "常勇", []string{"阿勇"})
	if cerr != nil {
		t.Fatalf("alias conflict err: %v", cerr)
	}
	if len(conf) < 2 {
		t.Fatalf("expected name+alias conflicts, got %v", conf)
	}
	if c, cerr := personAliasConflictWithOthers(cards, "other", "", []string{"阿勇"}); cerr != nil || len(c) != 0 {
		t.Fatalf("self card must not conflict: %v", c)
	}
	if c, cerr := personAliasConflictWithOthers(cards, "", "旧人", []string{"旧名"}); cerr != nil || len(c) != 0 {
		t.Fatalf("non-active card must not conflict: %v", c)
	}
	if c, cerr := personAliasConflictWithOthers(cards, "", "同名", nil); cerr != nil || len(c) != 1 {
		t.Fatalf("card alias matching new name must conflict: %v", c)
	}

	// candidateBriefs excludes self and current result, honors error path.
	p1 := env.seedPerson(model.Person{ID: "p1", Name: "甲"})
	p2 := env.seedPerson(model.Person{ID: "p2", Name: "乙"})
	env.seedPerson(model.Person{ID: "p3", Name: "丙", UserID: "u2"})
	st.resultPersonID = p2.ID
	briefs := st.candidateBriefs(context.Background(), p1.ID)
	if len(briefs) != 0 {
		t.Fatalf("excluded all should yield none, got %+v", briefs)
	}
	st.resultPersonID = ""
	briefs = st.candidateBriefs(context.Background(), p1.ID)
	if len(briefs) != 1 || briefs[0]["id"] != p2.ID {
		t.Fatalf("candidateBriefs wrong: %+v", briefs)
	}
}

func TestPersonLoopTool_SearchAndGetPerson(t *testing.T) {
	env := newPersonTestEnv(t)
	p := env.seedPerson(model.Person{ID: "p1", Name: "常勇", Aliases: `["阿勇"]`, Relation: "弟弟", Circle: "家人", Summary: "弟弟常勇"})
	env.seedPerson(model.Person{ID: "p2", Name: "乐乐", Relation: "朋友"})
	env.seedPerson(model.Person{ID: "p3", Name: "常勇二", Status: model.PersonStatusForgotten})
	env.seedPerson(model.Person{ID: "p4", Name: "常勇三", UserID: "u2"})
	st := personTestState(env, tool.PersonCandidate{Name: "常勇"})

	if res := personTestExecState(st, "search_person", map[string]any{"keyword": "  "}); res.Success || !strings.Contains(res.Error, "keyword 不能为空") {
		t.Fatalf("blank keyword should fail: %+v", res)
	}
	if res := personTestExecState(st, "search_person", `{"keyword":"常勇","bad":1}`); res.Success {
		t.Fatalf("bad args should fail: %+v", res)
	}
	out := personTestResultMap(t, personTestExecState(st, "search_person", map[string]any{"keyword": "常勇", "limit": 999}))
	if int(out["count"].(float64)) != 1 {
		t.Fatalf("search should only return active same-user card: %+v", out)
	}
	if !st.idSet[p.ID] {
		t.Error("search result id should be added to idSet")
	}
	// relation substring also matches.
	out = personTestResultMap(t, personTestExecState(st, "search_person", map[string]any{"keyword": "弟弟"}))
	if int(out["count"].(float64)) != 1 {
		t.Fatalf("relation search wrong: %+v", out)
	}
	// default limit branch.
	if res := personTestExecState(st, "search_person", map[string]any{"keyword": "常勇", "limit": 0}); !res.Success {
		t.Fatalf("default limit search failed: %v", res.Error)
	}

	// get_person validation & not found.
	if res := personTestExecState(st, "get_person", map[string]any{"person_id": " "}); res.Success || !strings.Contains(res.Error, "person_id 不能为空") {
		t.Fatalf("blank person_id should fail: %+v", res)
	}
	if res := personTestExecState(st, "get_person", `{"person_id":"p1","x":1}`); res.Success {
		t.Fatalf("unknown field should fail: %+v", res)
	}
	for _, id := range []string{"ghost", "p3", "p4"} {
		if res := personTestExecState(st, "get_person", map[string]any{"person_id": id}); res.Success {
			t.Fatalf("get %s must be not found: %+v", id, res)
		}
	}

	f1 := env.seedFact(model.PersonFact{PersonID: p.ID, Quote: "常勇是弟弟", SaidAt: env.now.Add(-2 * time.Hour), Topic: "家庭"})
	f2 := env.seedFact(model.PersonFact{PersonID: p.ID, Quote: "常勇在西安", SaidAt: env.now.Add(-time.Hour), Topic: "住址"})
	st.idSet = map[string]bool{}
	out = personTestResultMap(t, personTestExecState(st, "get_person", map[string]any{"person_id": "p:p1", "limit": 1}))
	if out["id"] != "p1" || out["summary"] != "弟弟常勇" || out["next_cursor"] == "" {
		t.Fatalf("get_person first page wrong: %+v", out)
	}
	if !st.idSet["p1"] {
		t.Error("get_person should add id to idSet")
	}
	factsArr := out["facts"].([]any)
	if len(factsArr) != 1 || factsArr[0].(map[string]any)["id"] != f2.ID {
		t.Fatalf("facts first page should be newest first: %+v", factsArr)
	}
	// next page via cursor returns f1.
	out = personTestResultMap(t, personTestExecState(st, "get_person", map[string]any{"person_id": "p1", "limit": 1, "cursor": out["next_cursor"]}))
	factsArr = out["facts"].([]any)
	if len(factsArr) != 1 || factsArr[0].(map[string]any)["id"] != f1.ID || out["next_cursor"] != "" {
		t.Fatalf("get_person second page wrong: %+v", out)
	}
	// invalid cursor surfaces corrective message.
	if res := personTestExecState(st, "get_person", map[string]any{"person_id": "p1", "cursor": "not-base64"}); res.Success || !strings.Contains(res.Error, "游标可能失效") {
		t.Fatalf("invalid cursor should fail: %+v", res)
	}
	// limit <=0 uses cfg page size; >50 clamps.
	if res := personTestExecState(st, "get_person", map[string]any{"person_id": "p1", "limit": 0}); !res.Success {
		t.Fatalf("default page size failed: %v", res.Error)
	}
	if res := personTestExecState(st, "get_person", map[string]any{"person_id": "p1", "limit": 999}); !res.Success {
		t.Fatalf("clamped page size failed: %v", res.Error)
	}

	// DB error branches (drop table on fresh env).
	envErr := newPersonTestEnv(t)
	envErr.db.Migrator().DropTable(&model.Person{})
	stErr := personTestState(envErr, tool.PersonCandidate{Name: "常勇"})
	if res := personTestExecState(stErr, "search_person", map[string]any{"keyword": "常勇"}); res.Success || !strings.Contains(res.Error, "搜索人物失败") {
		t.Fatalf("search db error should fail: %+v", res)
	}
	if res := personTestExecState(stErr, "get_person", map[string]any{"person_id": "p1"}); res.Success || !strings.Contains(res.Error, "读取人物卡失败") {
		t.Fatalf("get db error should fail: %+v", res)
	}

	envFactsErr := newPersonTestEnv(t)
	envFactsErr.seedPerson(model.Person{ID: "p1", Name: "常勇"})
	envFactsErr.db.Migrator().DropTable(&model.PersonFact{})
	stFactsErr := personTestState(envFactsErr, tool.PersonCandidate{Name: "常勇"})
	if res := personTestExecState(stFactsErr, "get_person", map[string]any{"person_id": "p1"}); res.Success || !strings.Contains(res.Error, "读取人物事实失败") {
		t.Fatalf("get facts db error should fail: %+v", res)
	}
}

func TestPersonLoopTool_CreatePerson(t *testing.T) {
	env := newPersonTestEnv(t)
	cand := tool.PersonCandidate{Name: "常勇", Aliases: []string{"阿勇", "常勇大侠"}, Relation: "弟弟", Circle: "家人"}
	st := personTestState(env, cand, "常勇是我弟弟", "常勇在西安工作")

	// validation errors
	if res := personTestExecState(st, "create_person", `{"name":"常勇","bad":1}`); res.Success {
		t.Fatalf("bad args should fail: %+v", res)
	}
	if res := personTestExecState(st, "create_person", map[string]any{"name": "常"}); res.Success || !strings.Contains(res.Error, "2–64") {
		t.Fatalf("short name must fail: %+v", res)
	}
	if res := personTestExecState(st, "create_person", map[string]any{"name": "常勇", "relation": strings.Repeat("长", 129)}); res.Success || !strings.Contains(res.Error, "relation") {
		t.Fatalf("long relation must fail: %+v", res)
	}
	if res := personTestExecState(st, "create_person", map[string]any{"name": "常勇", "circle": "全家"}); res.Success || !strings.Contains(res.Error, "circle 非法") {
		t.Fatalf("bad circle must fail: %+v", res)
	}
	if res := personTestExecState(st, "create_person", map[string]any{"name": "常勇", "aliases": []string{"路人"}}); res.Success || !strings.Contains(res.Error, "不在本轮候选") {
		t.Fatalf("non-candidate alias must fail: %+v", res)
	}
	if res := personTestExecState(st, "create_person", map[string]any{"name": "常勇", "aliases": []string{"哥哥"}}); res.Success || !strings.Contains(res.Error, "泛称") {
		t.Fatalf("stopword alias must fail: %+v", res)
	}
	// quote too long passes candFacts filter but fails ValidatePersonQuote.
	stLong := personTestState(env, tool.PersonCandidate{Name: "长名"}, strings.Repeat("字", 2001))
	if res := personTestExecState(stLong, "create_person", map[string]any{"name": "长名", "facts": []string{strings.Repeat("字", 2001)}}); res.Success || !strings.Contains(res.Error, "quote 不超过") {
		t.Fatalf("over-long quote must fail: %+v", res)
	}

	// success: non-candidate facts dropped; fields & fact provenance persisted.
	out := personTestResultMap(t, personTestExecState(st, "create_person", map[string]any{
		"name": "常勇", "circle": "家人", "relation": "弟弟", "aliases": []string{"阿勇"},
		"is_core": true, "facts": []string{"常勇是我弟弟", "这句编的"},
	}))
	id := out["person_id"].(string)
	if out["action"] != "created" || out["name"] != "常勇" || id == "" {
		t.Fatalf("create result wrong: %+v", out)
	}
	if st.resultAction != "created" || st.resultPersonID != id || !st.idSet[id] || !st.createdThisCall[id] || !st.changed[id] {
		t.Fatalf("state not updated: %+v", st)
	}
	person, err := env.people.FindByID(context.Background(), "u1", id)
	if err != nil || person == nil {
		t.Fatalf("person not persisted: %+v err=%v", person, err)
	}
	if person.Name != "常勇" || person.Circle != "家人" || person.Relation != "弟弟" || !person.IsCore {
		t.Errorf("person fields wrong: %+v", person)
	}
	if got := personTestAliases(t, person.Aliases); len(got) != 1 || got[0] != "阿勇" {
		t.Errorf("person aliases wrong: %v", got)
	}
	if person.LastMentionedAt == nil || person.LastMentionedAt.IsZero() {
		t.Error("new person last_mentioned_at must be set")
	}
	facts, _, err := env.facts.ListActiveByCursor(context.Background(), "u1", id, "", 10)
	if err != nil || len(facts) != 1 {
		t.Fatalf("facts wrong: %+v err=%v", facts, err)
	}
	f := facts[0]
	if f.Quote != "常勇是我弟弟" || f.Topic != "其它" || f.SourceType != model.PersonSourceMessage ||
		f.SourceID != "m1" || f.SourceConvID == nil || *f.SourceConvID != "c1" ||
		!f.SaidAt.Equal(env.now) || f.Status != model.PersonFactStatusActive {
		t.Errorf("fact provenance wrong: %+v", f)
	}

	// same-name conflict rejected unless distinguishing relation/alias.
	conflictCand := tool.PersonCandidate{Name: "乐乐", Aliases: []string{"乐乐小名", "小乐"}}
	stConflict := personTestState(env, conflictCand)
	env.seedPerson(model.Person{ID: "p-le", Name: "乐乐", Aliases: `["小乐"]`, Relation: "朋友"})
	if res := personTestExecState(stConflict, "create_person", map[string]any{"name": "乐乐", "relation": "朋友"}); res.Success || !strings.Contains(res.Error, "已存在同名/同别名卡") {
		t.Fatalf("same name without difference must be rejected: %+v", res)
	}
	if res := personTestExecState(stConflict, "create_person", map[string]any{"name": "乐乐", "relation": "朋友", "aliases": []string{"小乐"}}); res.Success {
		t.Fatalf("same name+conflicting alias must be rejected: %+v", res)
	}
	// distinguishing relation allows second same-name card.
	second := personTestExecState(stConflict, "create_person", map[string]any{"name": "乐乐", "relation": "同事"})
	out = personTestResultMap(t, second)
	if out["action"] != "created" {
		t.Fatalf("distinguishing relation should create second card: %+v", out)
	}
	// distinguishing alias allows second card too.
	cand2 := tool.PersonCandidate{Name: "乐乐", Aliases: []string{"乐乐小名"}}
	stConflict2 := personTestState(env, cand2)
	out = personTestResultMap(t, personTestExecState(stConflict2, "create_person", map[string]any{"name": "乐乐", "aliases": []string{"乐乐小名"}}))
	if out["action"] != "created" {
		t.Fatalf("distinguishing alias should create second card: %+v", out)
	}

	// alias global conflict with another card (different name).
	env2 := newPersonTestEnv(t)
	env2.seedPerson(model.Person{ID: "p-other", Name: "别人", Aliases: `["阿勇"]`})
	st2 := personTestState(env2, tool.PersonCandidate{Name: "常勇", Aliases: []string{"阿勇"}})
	if res := personTestExecState(st2, "create_person", map[string]any{"name": "常勇", "aliases": []string{"阿勇"}}); res.Success || !strings.Contains(res.Error, "别名冲突") {
		t.Fatalf("alias conflict must reject: %+v", res)
	}

	// empty conv -> source_conv_id nil; >8 facts truncates; duplicate facts skipped.
	env3 := newPersonTestEnv(t)
	var manyFacts []string
	var manyInput []string
	for i := 0; i < 10; i++ {
		fact := fmt.Sprintf("常勇事实编号%d", i)
		manyFacts = append(manyFacts, fact)
		manyInput = append(manyInput, fact)
	}
	st3 := env3.newPersonLoopState(config.DefaultPersonConfig(), "u1", "", "", tool.PersonCandidate{Name: "常勇"}, manyFacts, env3.now)
	out3 := personTestResultMap(t, personTestExecState(st3, "create_person", map[string]any{"name": "常勇", "facts": manyInput}))
	id3 := out3["person_id"].(string)
	facts3, _, err := env3.facts.ListActiveByCursor(context.Background(), "u1", id3, "", 50)
	if err != nil || len(facts3) != personLoopMaxFactsPerCall {
		t.Fatalf("facts should cap at %d, got %d err=%v", personLoopMaxFactsPerCall, len(facts3), err)
	}
	for _, f := range facts3 {
		if f.SourceConvID != nil {
			t.Errorf("empty conv must persist NULL source_conv_id, got %v", *f.SourceConvID)
		}
		if f.SourceID != "" {
			t.Errorf("empty userMsgID must persist empty source_id, got %q", f.SourceID)
		}
	}

	// transaction rollback when fact insert fails: person must not be left behind.
	envRollback := newPersonTestEnv(t)
	stRollback := personTestState(envRollback, tool.PersonCandidate{Name: "常勇"}, "常勇是我弟弟")
	envRollback.db.Migrator().DropTable(&model.PersonFact{})
	res := personTestExecState(stRollback, "create_person", map[string]any{"name": "常勇", "facts": []string{"常勇是我弟弟"}})
	if res.Success {
		t.Fatalf("create with broken facts table must fail: %+v", res)
	}
	all, _ := envRollback.people.ListActive(context.Background(), "u1", 100, 0)
	if len(all) != 0 {
		t.Fatalf("person create must roll back with failed fact insert: %+v", all)
	}
}

func TestPersonLoopTool_UpdatePerson(t *testing.T) {
	env := newPersonTestEnv(t)
	p := env.seedPerson(model.Person{ID: "p1", Name: "常勇", Aliases: `["阿勇"]`, Relation: "弟弟", Circle: "家人"})
	env.seedPerson(model.Person{ID: "p2", Name: "乐乐", Aliases: `["小乐"]`, Relation: "朋友"})
	cand := tool.PersonCandidate{Name: "常勇", Aliases: []string{"阿勇", "勇哥", "小勇", "小乐"}}
	st := personTestState(env, cand, "常勇是我表哥")

	if res := personTestExecState(st, "update_person", `{"person_id":"p1","bad":1}`); res.Success {
		t.Fatalf("bad args: %+v", res)
	}
	if res := personTestExecState(st, "update_person", map[string]any{"person_id": " "}); res.Success || !strings.Contains(res.Error, "person_id 不能为空") {
		t.Fatalf("empty id must fail: %+v", res)
	}
	if res := personTestExecState(st, "update_person", map[string]any{"person_id": "p1", "relation": strings.Repeat("长", 129)}); res.Success {
		t.Fatalf("long relation must fail: %+v", res)
	}
	if res := personTestExecState(st, "update_person", map[string]any{"person_id": "p1", "circle": "全家"}); res.Success {
		t.Fatalf("bad circle must fail: %+v", res)
	}
	if res := personTestExecState(st, "update_person", map[string]any{"person_id": "p1", "new_name": "常"}); res.Success {
		t.Fatalf("bad new_name must fail: %+v", res)
	}
	if res := personTestExecState(st, "update_person", map[string]any{"person_id": "p1", "add_aliases": []string{"路人"}}); res.Success || !strings.Contains(res.Error, "不在本轮候选") {
		t.Fatalf("non-candidate add_alias must fail: %+v", res)
	}
	if res := personTestExecState(st, "update_person", map[string]any{"person_id": "ghost", "relation": "朋友"}); res.Success || !strings.Contains(res.Error, "不存在") {
		t.Fatalf("missing card must fail: %+v", res)
	}
	if res := personTestExecState(st, "update_person", map[string]any{"person_id": "p1", "remove_aliases": []string{"不存在别名"}}); res.Success || !strings.Contains(res.Error, "当前不在该卡上") {
		t.Fatalf("remove missing alias must fail: %+v", res)
	}

	// no-op update succeeds but does not change updated_at or mark changed.
	before, _ := env.people.FindByID(context.Background(), "u1", p.ID)
	noop := personTestResultMap(t, personTestExecState(st, "update_person", map[string]any{
		"person_id": "p1", "relation": "弟弟", "circle": "家人", "is_core": false, "add_aliases": []string{"阿勇"},
	}))
	if noop["action"] != "updated" || noop["name"] != "常勇" {
		t.Fatalf("noop update result wrong: %+v", noop)
	}
	if st.resultAction != "none" {
		t.Fatalf("noop must not mark result action, got %s", st.resultAction)
	}
	after, _ := env.people.FindByID(context.Background(), "u1", p.ID)
	if !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Errorf("noop update must not bump updated_at: before=%v after=%v", before.UpdatedAt, after.UpdatedAt)
	}

	// full update: relation/circle/is_core/add/remove aliases.
	out := personTestResultMap(t, personTestExecState(st, "update_person", map[string]any{
		"person_id": "p1", "relation": "表哥", "circle": "朋友", "is_core": true,
		"add_aliases": []string{"勇哥"}, "remove_aliases": []string{"阿勇"},
	}))
	if out["action"] != "updated" || out["person_id"] != "p1" || out["name"] != "常勇" {
		t.Fatalf("update result wrong: %+v", out)
	}
	updated, _ := env.people.FindByID(context.Background(), "u1", p.ID)
	if updated.Relation != "表哥" || updated.Circle != "朋友" || !updated.IsCore {
		t.Fatalf("updated fields wrong: %+v", updated)
	}
	if got := personTestAliases(t, updated.Aliases); len(got) != 1 || got[0] != "勇哥" {
		t.Fatalf("aliases update wrong: %v", got)
	}
	if !st.changed[p.ID] || !st.corrections[p.ID] || st.resultAction != "updated" {
		t.Fatalf("state correction wrong: changed=%v corrections=%v action=%s", st.changed, st.corrections, st.resultAction)
	}
	if len(st.changedNotes[p.ID]) < 3 {
		t.Errorf("changed notes should include field changes: %v", st.changedNotes[p.ID])
	}

	// rename conflict against other card name / alias.
	if res := personTestExecState(st, "update_person", map[string]any{"person_id": "p1", "new_name": "乐乐"}); res.Success || !strings.Contains(res.Error, "新主名") {
		t.Fatalf("rename to other card name must fail: %+v", res)
	}
	if res := personTestExecState(st, "update_person", map[string]any{"person_id": "p1", "new_name": "小乐"}); res.Success || !strings.Contains(res.Error, "新主名") {
		t.Fatalf("rename to other card alias must fail: %+v", res)
	}
	// adding alias conflicting with other card.
	if res := personTestExecState(st, "update_person", map[string]any{"person_id": "p1", "add_aliases": []string{"小乐"}}); res.Success || !strings.Contains(res.Error, "别名冲突") {
		t.Fatalf("alias conflict must fail: %+v", res)
	}

	// rename moves old primary name into aliases.
	renamed := personTestResultMap(t, personTestExecState(st, "update_person", map[string]any{"person_id": "p1", "new_name": "常勇哥"}))
	if renamed["name"] != "常勇哥" {
		t.Fatalf("rename result wrong: %+v", renamed)
	}
	gotP, _ := env.people.FindByID(context.Background(), "u1", p.ID)
	if gotP.Name != "常勇哥" {
		t.Fatalf("name not updated: %+v", gotP)
	}
	if got := personTestAliases(t, gotP.Aliases); !personTestContainsString(got, "常勇") || !personTestContainsString(got, "勇哥") {
		t.Fatalf("old name should be appended to aliases: %v", got)
	}

	// rename + remove old name: old primary must not be added to aliases.
	env2 := newPersonTestEnv(t)
	env2.seedPerson(model.Person{ID: "p1", Name: "常勇", Aliases: `["阿勇"]`})
	st2 := personTestState(env2, tool.PersonCandidate{Name: "常勇"})
	out2 := personTestResultMap(t, personTestExecState(st2, "update_person", map[string]any{
		"person_id": "p1", "new_name": "常勇哥", "remove_aliases": []string{"常勇"},
	}))
	if out2["name"] != "常勇哥" {
		t.Fatalf("rename+remove result wrong: %+v", out2)
	}
	got2, _ := env2.people.FindByID(context.Background(), "u1", "p1")
	if got2.Name != "常勇哥" {
		t.Fatalf("rename+remove name wrong: %+v", got2)
	}
	if aliases := personTestAliases(t, got2.Aliases); personTestContainsString(aliases, "常勇") || !personTestContainsString(aliases, "阿勇") {
		t.Fatalf("old name should be suppressed when removed, got %v", aliases)
	}
	// same normalized name is a no-op.
	stBefore := *got2
	out3 := personTestResultMap(t, personTestExecState(st2, "update_person", map[string]any{"person_id": "p1", "new_name": "  常勇哥  "}))
	if out3["name"] != "常勇哥" {
		t.Fatalf("normalized same name result wrong: %+v", out3)
	}
	got3, _ := env2.people.FindByID(context.Background(), "u1", "p1")
	if !got3.UpdatedAt.Equal(stBefore.UpdatedAt) {
		t.Error("same normalized name must not update row")
	}

	// alias max 20 exceeded.
	env3 := newPersonTestEnv(t)
	aliases := make([]string, 0, service.PersonMaxAliases)
	for i := 0; i < service.PersonMaxAliases; i++ {
		aliases = append(aliases, fmt.Sprintf("别名%02d", i))
	}
	rawAliases, _ := service.EncodePersonAliases(aliases)
	env3.seedPerson(model.Person{ID: "p1", Name: "常勇", Aliases: rawAliases})
	st3 := personTestState(env3, tool.PersonCandidate{Name: "常勇", Aliases: []string{"新增别名"}})
	if res := personTestExecState(st3, "update_person", map[string]any{"person_id": "p1", "add_aliases": []string{"新增别名"}}); res.Success || !strings.Contains(res.Error, "最多 20 个") {
		t.Fatalf("over max aliases must fail: %+v", res)
	}

	// corrupt stored aliases JSON surfaces error.
	env4 := newPersonTestEnv(t)
	env4.seedPerson(model.Person{ID: "p1", Name: "常勇", Aliases: "{bad"})
	st4 := personTestState(env4, tool.PersonCandidate{Name: "常勇"})
	if res := personTestExecState(st4, "update_person", map[string]any{"person_id": "p1", "circle": "家人"}); res.Success || !strings.Contains(res.Error, "解析现有别名失败") {
		t.Fatalf("corrupt aliases must fail: %+v", res)
	}
}

func TestPersonLoopTool_AddFact(t *testing.T) {
	env := newPersonTestEnv(t)
	p := env.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟"})
	st := personTestState(env, tool.PersonCandidate{Name: "常勇"}, "常勇是我弟弟", "常勇在西安工作")

	if res := personTestExecState(st, "add_fact", `{"person_id":"p1","bad":1}`); res.Success {
		t.Fatalf("bad args: %+v", res)
	}
	if res := personTestExecState(st, "add_fact", map[string]any{"person_id": " ", "quote": "常勇是我弟弟"}); res.Success || !strings.Contains(res.Error, "person_id 不能为空") {
		t.Fatalf("empty id must fail: %+v", res)
	}
	if res := personTestExecState(st, "add_fact", map[string]any{"person_id": "p1", "quote": "   "}); res.Success || !strings.Contains(res.Error, "quote 不能为空") {
		t.Fatalf("empty quote must fail: %+v", res)
	}
	if res := personTestExecState(st, "add_fact", map[string]any{"person_id": "p1", "quote": "编造的一句话"}); res.Success || !strings.Contains(res.Error, "逐字") {
		t.Fatalf("non-verbatim quote must fail: %+v", res)
	}
	if res := personTestExecState(st, "add_fact", map[string]any{"person_id": "ghost", "quote": "常勇是我弟弟"}); res.Success || !strings.Contains(res.Error, "不存在") {
		t.Fatalf("missing card must fail: %+v", res)
	}

	// success with explicit topic + provenance.
	out := personTestResultMap(t, personTestExecState(st, "add_fact", map[string]any{
		"person_id": "p1", "quote": " 常勇是我弟弟 ", "topic": "家庭",
	}))
	if out["action"] != "facts_added" || out["person_id"] != "p1" || out["name"] != "常勇" || out["duplicate"] != false {
		t.Fatalf("add_fact result wrong: %+v", out)
	}
	if st.resultAction != "facts_added" || !st.changed[p.ID] {
		t.Fatalf("state not updated: %+v", st)
	}
	facts, _, _ := env.facts.ListActiveByCursor(context.Background(), "u1", p.ID, "", 10)
	if len(facts) != 1 {
		t.Fatalf("want 1 fact, got %d", len(facts))
	}
	f := facts[0]
	if f.Quote != "常勇是我弟弟" || f.Topic != "家庭" || f.SourceID != "m1" || f.SourceConvID == nil || *f.SourceConvID != "c1" || !f.SaidAt.Equal(env.now) {
		t.Fatalf("fact fields wrong: %+v", f)
	}
	updated, _ := env.people.FindByID(context.Background(), "u1", p.ID)
	if updated.LastMentionedAt == nil {
		t.Error("last_mentioned_at should update")
	}
	if notes := st.changedNotes[p.ID]; len(notes) == 0 || !strings.Contains(notes[len(notes)-1], "新增事实") {
		t.Errorf("changed notes missing fact note: %v", notes)
	}

	// duplicate returns duplicate=true and does not change action.
	st2 := personTestState(env, tool.PersonCandidate{Name: "常勇"}, "常勇是我弟弟")
	out = personTestResultMap(t, personTestExecState(st2, "add_fact", map[string]any{"person_id": "p1", "quote": "常勇是我弟弟"}))
	if out["duplicate"] != true || out["action"] != "facts_added" {
		t.Fatalf("duplicate result wrong: %+v", out)
	}
	if st2.resultAction != "none" || len(st2.changed) != 0 {
		t.Fatalf("duplicate must not mark change: action=%s changed=%v", st2.resultAction, st2.changed)
	}

	// zero saidAt falls back to now.
	envZero := newPersonTestEnv(t)
	pz := envZero.seedPerson(model.Person{ID: "p1", Name: "常勇"})
	stz := envZero.newPersonLoopState(config.DefaultPersonConfig(), "u1", "c1", "m1", tool.PersonCandidate{Name: "常勇"}, []string{"常勇在西安工作"}, time.Time{})
	personTestResultMap(t, personTestExecState(stz, "add_fact", map[string]any{"person_id": "p1", "quote": "常勇在西安工作"}))
	fz, _, _ := envZero.facts.ListActiveByCursor(context.Background(), "u1", pz.ID, "", 10)
	if len(fz) != 1 || fz[0].SaidAt.IsZero() || time.Since(fz[0].SaidAt) > time.Minute {
		t.Fatalf("zero saidAt should fall back to now: %+v", fz)
	}

	// embed error -> topic falls back to raw word with warn.
	envEmbErr := newPersonTestEnv(t)
	envEmbErr.seedPerson(model.Person{ID: "p1", Name: "常勇"})
	envEmbErr.embedder.err = errors.New("embed down")
	stEmb := personTestState(envEmbErr, tool.PersonCandidate{Name: "常勇"}, "常勇养了一只猫")
	personTestResultMap(t, personTestExecState(stEmb, "add_fact", map[string]any{"person_id": "p1", "quote": "常勇养了一只猫", "topic": "宠物"}))
	fEmb, _, _ := envEmbErr.facts.ListActiveByCursor(context.Background(), "u1", "p1", "", 10)
	if len(fEmb) != 1 || fEmb[0].Topic != "宠物" {
		t.Fatalf("embed failure should keep raw topic: %+v", fEmb)
	}

	// topic repo failure -> fallback NormalizePersonTopic (truncates to 32 runes).
	envTopicErr := newPersonTestEnv(t)
	envTopicErr.seedPerson(model.Person{ID: "p1", Name: "常勇"})
	envTopicErr.db.Migrator().DropTable(&model.PersonTopic{})
	stTopic := personTestState(envTopicErr, tool.PersonCandidate{Name: "常勇"}, "常勇养了一只猫")
	longTopic := strings.Repeat("长主题", 20)
	personTestResultMap(t, personTestExecState(stTopic, "add_fact", map[string]any{"person_id": "p1", "quote": "常勇养了一只猫", "topic": longTopic}))
	fTopic, _, _ := envTopicErr.facts.ListActiveByCursor(context.Background(), "u1", "p1", "", 10)
	if len(fTopic) != 1 || len([]rune(fTopic[0].Topic)) != service.PersonTopicMaxRunes {
		t.Fatalf("topic fallback should truncate to %d runes: %+v", service.PersonTopicMaxRunes, fTopic)
	}

	// fact create db error.
	envDBErr := newPersonTestEnv(t)
	envDBErr.seedPerson(model.Person{ID: "p1", Name: "常勇"})
	envDBErr.db.Migrator().DropTable(&model.PersonFact{})
	stDB := personTestState(envDBErr, tool.PersonCandidate{Name: "常勇"}, "常勇是我弟弟")
	if res := personTestExecState(stDB, "add_fact", map[string]any{"person_id": "p1", "quote": "常勇是我弟弟"}); res.Success {
		t.Fatalf("fact db error should fail: %+v", res)
	}
}

func TestPersonLoopTool_ReplaceAndRemoveFact(t *testing.T) {
	env := newPersonTestEnv(t)
	p := env.seedPerson(model.Person{ID: "p1", Name: "常勇", Relation: "弟弟"})
	oldFact := env.seedFact(model.PersonFact{PersonID: p.ID, Quote: "常勇是我弟弟", Topic: "家庭", SaidAt: env.now.Add(-time.Hour)})
	st := personTestState(env, tool.PersonCandidate{Name: "常勇"}, "常勇其实是我表哥", "常勇是我表哥")

	if res := personTestExecState(st, "replace_fact", `{"fact_id":"x","bad":1}`); res.Success {
		t.Fatalf("bad args: %+v", res)
	}
	if res := personTestExecState(st, "replace_fact", map[string]any{"fact_id": " ", "new_quote": "常勇其实是我表哥"}); res.Success || !strings.Contains(res.Error, "fact_id 不能为空") {
		t.Fatalf("empty fact_id must fail: %+v", res)
	}
	if res := personTestExecState(st, "replace_fact", map[string]any{"fact_id": oldFact.ID, "new_quote": "编的"}); res.Success || !strings.Contains(res.Error, "逐字") {
		t.Fatalf("non-verbatim quote must fail: %+v", res)
	}
	if res := personTestExecState(st, "replace_fact", map[string]any{"fact_id": "ghost", "new_quote": "常勇其实是我表哥"}); res.Success || !strings.Contains(res.Error, "不存在") {
		t.Fatalf("missing fact must fail: %+v", res)
	}

	// success: old marked replaced, new active with same topic and new provenance.
	out := personTestResultMap(t, personTestExecState(st, "replace_fact", map[string]any{
		"fact_id": oldFact.ID, "new_quote": "常勇其实是我表哥",
	}))
	if out["action"] != "updated" || out["person_id"] != p.ID || out["name"] != "常勇" {
		t.Fatalf("replace result wrong: %+v", out)
	}
	oldAfter, _ := env.facts.FindFactByID(context.Background(), "u1", oldFact.ID)
	if oldAfter.Status != model.PersonFactStatusReplaced || oldAfter.Quote != oldFact.Quote {
		t.Fatalf("old fact should be replaced with history retained: %+v", oldAfter)
	}
	active, _, _ := env.facts.ListActiveByCursor(context.Background(), "u1", p.ID, "", 10)
	if len(active) != 1 || active[0].Quote != "常勇其实是我表哥" || active[0].Topic != "家庭" ||
		active[0].SourceID != "m1" || active[0].SourceConvID == nil || *active[0].SourceConvID != "c1" || !active[0].SaidAt.Equal(env.now) {
		t.Fatalf("new fact wrong: %+v", active)
	}
	if !st.corrections[p.ID] || st.resultAction != "updated" {
		t.Fatalf("replace should mark correction: %+v", st)
	}

	// replace with explicit new_topic.
	old2 := env.seedFact(model.PersonFact{PersonID: p.ID, Quote: "常勇在西安", Topic: "住址", SaidAt: env.now.Add(-2 * time.Hour)})
	st2 := personTestState(env, tool.PersonCandidate{Name: "常勇"}, "常勇在西安上班")
	personTestResultMap(t, personTestExecState(st2, "replace_fact", map[string]any{
		"fact_id": old2.ID, "new_quote": "常勇在西安上班", "new_topic": "工作",
	}))
	active2, _, _ := env.facts.ListActiveByCursor(context.Background(), "u1", p.ID, "", 10)
	var foundTopic string
	for _, f := range active2 {
		if f.Quote == "常勇在西安上班" {
			foundTopic = f.Topic
		}
	}
	if foundTopic != "工作" {
		t.Fatalf("new_topic should be applied, got %q (%+v)", foundTopic, active2)
	}

	// topic-only correction: no new quote required, row updated in place (no duplicate unique key).
	if res := personTestExecState(st, "replace_fact", map[string]any{"fact_id": old2.ID}); res.Success || !strings.Contains(res.Error, "至少提供一个") {
		t.Fatalf("replace without quote/topic must fail: %+v", res)
	}
	if err := env.db.Create(&model.PersonTopic{ID: "t-diet", UserID: "u1", Name: "咖啡话题"}).Error; err != nil {
		t.Fatalf("seed topic: %v", err)
	}
	old3 := env.seedFact(model.PersonFact{PersonID: p.ID, Quote: "常勇爱喝咖啡", Topic: "习惯", SaidAt: env.now.Add(-3 * time.Hour)})
	st3 := personTestState(env, tool.PersonCandidate{Name: "常勇"}, "常勇爱喝咖啡")
	out3 := personTestResultMap(t, personTestExecState(st3, "replace_fact", map[string]any{
		"fact_id": old3.ID, "new_topic": "咖啡话题",
	}))
	if out3["action"] != "updated" {
		t.Fatalf("topic-only replace result wrong: %+v", out3)
	}
	old3After, _ := env.facts.FindFactByID(context.Background(), "u1", old3.ID)
	if old3After.Quote != "常勇爱喝咖啡" || old3After.Topic != "咖啡话题" || old3After.Status != model.PersonFactStatusActive {
		t.Fatalf("topic-only replace should update row in place: %+v", old3After)
	}
	active3, _, _ := env.facts.ListActiveByCursor(context.Background(), "u1", p.ID, "", 10)
	countCoffee := 0
	for _, f := range active3 {
		if f.Quote == "常勇爱喝咖啡" {
			countCoffee++
		}
	}
	if countCoffee != 1 {
		t.Fatalf("topic-only replace must not create duplicate row: %d (%+v)", countCoffee, active3)
	}

	// duplicate replacement rolls back old status.
	envDup := newPersonTestEnv(t)
	envDup.seedPerson(model.Person{ID: "p1", Name: "常勇"})
	oldDup := envDup.seedFact(model.PersonFact{PersonID: "p1", Quote: "旧事实", SourceID: "m1"})
	envDup.seedFact(model.PersonFact{PersonID: "p1", Quote: "新事实", SourceID: "m1"})
	stDup := personTestState(envDup, tool.PersonCandidate{Name: "常勇"}, "新事实")
	res := personTestExecState(stDup, "replace_fact", map[string]any{"fact_id": oldDup.ID, "new_quote": "新事实"})
	if res.Success || !strings.Contains(res.Error, "与已有事实重复") {
		t.Fatalf("duplicate replace must fail: %+v", res)
	}
	oldAfterDup, _ := envDup.facts.FindFactByID(context.Background(), "u1", oldDup.ID)
	if oldAfterDup.Status != model.PersonFactStatusActive {
		t.Fatalf("failed replace must roll back old status: %+v", oldAfterDup)
	}

	// replace with fact whose person is forgotten/gone.
	envGone := newPersonTestEnv(t)
	envGone.seedFact(model.PersonFact{ID: "f-ghost", PersonID: "ghost", Quote: "旧事实"})
	stGone := personTestState(envGone, tool.PersonCandidate{Name: "常勇"}, "新事实")
	if res := personTestExecState(stGone, "replace_fact", map[string]any{"fact_id": "f-ghost", "new_quote": "新事实"}); res.Success || !strings.Contains(res.Error, "所属人物卡不存在") {
		t.Fatalf("replace fact on missing person must fail: %+v", res)
	}

	// remove_fact validation + success.
	if res := personTestExecState(st, "remove_fact", `{"fact_id":"x","bad":1}`); res.Success {
		t.Fatalf("remove bad args: %+v", res)
	}
	if res := personTestExecState(st, "remove_fact", map[string]any{"fact_id": " "}); res.Success || !strings.Contains(res.Error, "fact_id 不能为空") {
		t.Fatalf("remove empty id must fail: %+v", res)
	}
	if res := personTestExecState(st, "remove_fact", map[string]any{"fact_id": oldFact.ID}); res.Success || !strings.Contains(res.Error, "不存在或已被移除") {
		t.Fatalf("remove already replaced fact must fail: %+v", res)
	}
	activeNow, _, _ := env.facts.ListActiveByCursor(context.Background(), "u1", p.ID, "", 10)
	var target *model.PersonFact
	for i := range activeNow {
		if activeNow[i].Quote == "常勇其实是我表哥" {
			target = &activeNow[i]
		}
	}
	if target == nil {
		t.Fatalf("target fact missing: %+v", activeNow)
	}
	stRem := personTestState(env, tool.PersonCandidate{Name: "常勇"})
	remOut := personTestResultMap(t, personTestExecState(stRem, "remove_fact", map[string]any{"fact_id": target.ID}))
	if remOut["action"] != "updated" || remOut["person_id"] != p.ID || remOut["name"] != "常勇" {
		t.Fatalf("remove result wrong: %+v", remOut)
	}
	removed, _ := env.facts.FindFactByID(context.Background(), "u1", target.ID)
	if removed.Status != model.PersonFactStatusRemoved || removed.Quote != target.Quote {
		t.Fatalf("removed fact should keep row: %+v", removed)
	}
	if !stRem.corrections[p.ID] || stRem.resultAction != "updated" {
		t.Fatalf("remove should mark correction: %+v", stRem)
	}
	// remove fact whose person missing.
	envGone2 := newPersonTestEnv(t)
	envGone2.seedFact(model.PersonFact{ID: "f-ghost", PersonID: "ghost", Quote: "旧事实"})
	stGone2 := personTestState(envGone2, tool.PersonCandidate{Name: "常勇"})
	if res := personTestExecState(stGone2, "remove_fact", map[string]any{"fact_id": "f-ghost"}); res.Success || !strings.Contains(res.Error, "所属人物卡不存在") {
		t.Fatalf("remove fact on missing person must fail: %+v", res)
	}
}

func TestPersonLoopTool_UpdateSummaryMergeForget(t *testing.T) {
	// ---- update_summary ----
	env := newPersonTestEnv(t)
	cfg := config.PersonConfig{SummaryMaxRunes: 20}
	p := env.seedPerson(model.Person{ID: "p1", Name: "常勇"})
	env.seedPerson(model.Person{ID: "p2", Name: "乐乐", Relation: "朋友"})
	st := env.newPersonLoopState(cfg, "u1", "c1", "m1", tool.PersonCandidate{Name: "常勇"}, nil, env.now)

	if res := personTestExecState(st, "update_summary", `{"person_id":"p1","bad":1}`); res.Success {
		t.Fatalf("bad args: %+v", res)
	}
	if res := personTestExecState(st, "update_summary", map[string]any{"person_id": " ", "summary": "摘要"}); res.Success || !strings.Contains(res.Error, "person_id 不能为空") {
		t.Fatalf("empty id: %+v", res)
	}
	tooLong := strings.Repeat("字", 21)
	if res := personTestExecState(st, "update_summary", map[string]any{"person_id": "p1", "summary": tooLong}); res.Success || !strings.Contains(res.Error, "摘要超 20 字") {
		t.Fatalf("over-long summary must fail: %+v", res)
	}
	if res := personTestExecState(st, "update_summary", map[string]any{"person_id": "ghost", "summary": "摘要"}); res.Success || !strings.Contains(res.Error, "不存在") {
		t.Fatalf("missing card: %+v", res)
	}
	// empty allowed when no facts and no relation.
	out := personTestResultMap(t, personTestExecState(st, "update_summary", map[string]any{"person_id": "p1", "summary": "  "}))
	if out["action"] != "summary_updated" || !st.summaryWritten[p.ID] || st.resultAction != "summary_updated" {
		t.Fatalf("empty summary on bare card wrong: %+v state=%+v", out, st)
	}
	// empty rejected when relation non-empty.
	if res := personTestExecState(st, "update_summary", map[string]any{"person_id": "p2", "summary": ""}); res.Success || !strings.Contains(res.Error, "摘要为空仅在无 active 事实且无关系时允许") {
		t.Fatalf("empty summary with relation must fail: %+v", res)
	}
	// empty rejected when active facts exist; success normal; last call wins.
	env.seedFact(model.PersonFact{PersonID: p.ID, Quote: "常勇是弟弟"})
	if res := personTestExecState(st, "update_summary", map[string]any{"person_id": "p1", "summary": ""}); res.Success || !strings.Contains(res.Error, "摘要为空仅在") {
		t.Fatalf("empty summary with facts must fail: %+v", res)
	}
	personTestResultMap(t, personTestExecState(st, "update_summary", map[string]any{"person_id": "p1", "summary": "第一版"}))
	personTestResultMap(t, personTestExecState(st, "update_summary", map[string]any{"person_id": "p1", "summary": "最终版"}))
	gotP, _ := env.people.FindByID(context.Background(), "u1", p.ID)
	if gotP.Summary != "最终版" {
		t.Fatalf("last update_summary should win: %q", gotP.Summary)
	}

	// ---- merge_person ----
	envM := newPersonTestEnv(t)
	keepTime := envM.now.Add(-time.Hour)
	mergeTime := envM.now
	keep := envM.seedPerson(model.Person{ID: "keep", Name: "常勇", Aliases: `["阿勇"]`, LastMentionedAt: &keepTime})
	merge := envM.seedPerson(model.Person{ID: "merge", Name: "常勇哥", Aliases: `["CJ哥","小常"]`, Relation: "表哥", Summary: "旧摘要", IsCore: true, LastMentionedAt: &mergeTime})
	other := envM.seedPerson(model.Person{ID: "other", Name: "别人", Aliases: `["小常"]`})
	// duplicate fact key conflict + distinct fact moved.
	envM.seedFact(model.PersonFact{PersonID: keep.ID, Quote: "共同事实", SourceType: model.PersonSourceMessage, SourceID: "s1"})
	dupFact := envM.seedFact(model.PersonFact{PersonID: merge.ID, Quote: "共同事实", SourceType: model.PersonSourceMessage, SourceID: "s1"})
	movedFact := envM.seedFact(model.PersonFact{PersonID: merge.ID, Quote: "搬过来的事实", SourceType: model.PersonSourceMessage, SourceID: "s2"})
	envM.seedFact(model.PersonFact{PersonID: other.ID, Quote: "别人的事实"})
	stM := personTestState(envM, tool.PersonCandidate{Name: "常勇"})

	if res := personTestExecState(stM, "merge_person", `{"keep_id":"keep","merge_id":"merge","bad":1}`); res.Success {
		t.Fatalf("bad merge args: %+v", res)
	}
	if res := personTestExecState(stM, "merge_person", map[string]any{"keep_id": "", "merge_id": "merge"}); res.Success || !strings.Contains(res.Error, "必填") {
		t.Fatalf("empty merge ids: %+v", res)
	}
	if res := personTestExecState(stM, "merge_person", map[string]any{"keep_id": "keep", "merge_id": "keep"}); res.Success || !strings.Contains(res.Error, "不能相同") {
		t.Fatalf("same merge ids: %+v", res)
	}
	if res := personTestExecState(stM, "merge_person", map[string]any{"keep_id": "ghost", "merge_id": "merge"}); res.Success || !strings.Contains(res.Error, "保留卡不存在") {
		t.Fatalf("missing keep: %+v", res)
	}
	if res := personTestExecState(stM, "merge_person", map[string]any{"keep_id": "keep", "merge_id": "ghost"}); res.Success || !strings.Contains(res.Error, "被合并卡不存在") {
		t.Fatalf("missing merge: %+v", res)
	}
	envM.seedPerson(model.Person{ID: "m-other", Name: "别用户", UserID: "u2"})
	if res := personTestExecState(stM, "merge_person", map[string]any{"keep_id": "keep", "merge_id": "m-other"}); res.Success || !strings.Contains(res.Error, "被合并卡不存在") {
		t.Fatalf("cross-user merge must fail: %+v", res)
	}

	mout := personTestResultMap(t, personTestExecState(stM, "merge_person", map[string]any{"keep_id": "p:keep", "merge_id": "p:merge"}))
	if mout["action"] != "merged" || mout["person_id"] != "keep" || mout["name"] != "常勇" {
		t.Fatalf("merge result wrong: %+v", mout)
	}
	if stM.resultAction != "merged" || stM.resultPersonID != "keep" || !stM.changed["keep"] {
		t.Fatalf("merge state wrong: %+v", stM)
	}
	gotKeep, _ := envM.people.FindByID(context.Background(), "u1", "keep")
	if gotKeep.Relation != "表哥" || gotKeep.Summary != "旧摘要" || !gotKeep.IsCore || gotKeep.LastMentionedAt == nil || !gotKeep.LastMentionedAt.Equal(mergeTime) {
		t.Fatalf("keep fields should merge fallback values: %+v", gotKeep)
	}
	keepAliases := personTestAliases(t, gotKeep.Aliases)
	if !personTestContainsString(keepAliases, "阿勇") || !personTestContainsString(keepAliases, "常勇哥") || !personTestContainsString(keepAliases, "CJ哥") {
		t.Fatalf("keep aliases should union: %v", keepAliases)
	}
	if personTestContainsString(keepAliases, "小常") || personTestContainsString(keepAliases, "常勇") {
		t.Fatalf("conflicting/own-name aliases must be dropped: %v", keepAliases)
	}
	gotMerge, _ := envM.people.FindByID(context.Background(), "u1", "merge")
	if gotMerge.Status != model.PersonStatusMerged || gotMerge.MergedInto == nil || *gotMerge.MergedInto != "keep" || gotMerge.IsCore {
		t.Fatalf("merged card state wrong: %+v", gotMerge)
	}
	moved, _ := envM.facts.FindFactByID(context.Background(), "u1", movedFact.ID)
	if moved.PersonID != "keep" || moved.Status != model.PersonFactStatusActive {
		t.Fatalf("fact should move to keep: %+v", moved)
	}
	dup, _ := envM.facts.FindFactByID(context.Background(), "u1", dupFact.ID)
	if dup.Status != model.PersonFactStatusRemoved {
		t.Fatalf("duplicate fact on merge card should be removed: %+v", dup)
	}

	// merge keeps existing non-empty keep fields and later timestamp; is_core OR false.
	envM2 := newPersonTestEnv(t)
	keep2Time := envM2.now
	merge2Time := envM2.now.Add(-time.Hour)
	envM2.seedPerson(model.Person{ID: "keep2", Name: "甲哥", Aliases: `["阿甲"]`, Relation: "朋友", Summary: "留存摘要", IsCore: true, LastMentionedAt: &keep2Time})
	envM2.seedPerson(model.Person{ID: "merge2", Name: "甲", Aliases: `["小甲"]`, Relation: "同事", Summary: "被合并摘要", IsCore: false, LastMentionedAt: &merge2Time})
	stM2 := personTestState(envM2, tool.PersonCandidate{Name: "甲哥"})
	personTestResultMap(t, personTestExecState(stM2, "merge_person", map[string]any{"keep_id": "keep2", "merge_id": "merge2"}))
	gotKeep2, _ := envM2.people.FindByID(context.Background(), "u1", "keep2")
	if gotKeep2.Relation != "朋友" || gotKeep2.Summary != "留存摘要" || !gotKeep2.IsCore || gotKeep2.LastMentionedAt == nil || !gotKeep2.LastMentionedAt.Equal(keep2Time) {
		t.Fatalf("keep non-empty fields should win: %+v", gotKeep2)
	}

	// merge truncates aliases union to max 20.
	envM3 := newPersonTestEnv(t)
	var maxAliases []string
	for i := 0; i < service.PersonMaxAliases; i++ {
		maxAliases = append(maxAliases, fmt.Sprintf("旧别名%02d", i))
	}
	rawA, _ := service.EncodePersonAliases(maxAliases)
	envM3.seedPerson(model.Person{ID: "keep3", Name: "甲哥", Aliases: rawA})
	envM3.seedPerson(model.Person{ID: "merge3", Name: "乙二", Aliases: `["新别名甲"]`})
	stM3 := personTestState(envM3, tool.PersonCandidate{Name: "甲哥"})
	personTestResultMap(t, personTestExecState(stM3, "merge_person", map[string]any{"keep_id": "keep3", "merge_id": "merge3"}))
	gotKeep3, _ := envM3.people.FindByID(context.Background(), "u1", "keep3")
	if len(personTestAliases(t, gotKeep3.Aliases)) != service.PersonMaxAliases {
		t.Fatalf("merge alias union should cap at %d, got %v", service.PersonMaxAliases, personTestAliases(t, gotKeep3.Aliases))
	}

	// ---- forget_person ----
	envF := newPersonTestEnv(t)
	fp := envF.seedPerson(model.Person{ID: "fp", Name: "常勇", Aliases: `["阿勇"]`, Relation: "弟弟", Circle: "家人", Summary: "摘要", IsCore: true})
	activeFact := envF.seedFact(model.PersonFact{PersonID: fp.ID, Quote: "常勇是弟弟"})
	envF.seedPerson(model.Person{ID: "forgotten", Name: "已忘", Status: model.PersonStatusForgotten})
	stF := personTestState(envF, tool.PersonCandidate{Name: "常勇"})
	if res := personTestExecState(stF, "forget_person", `{"person_id":"fp","bad":1}`); res.Success {
		t.Fatalf("bad forget args: %+v", res)
	}
	if res := personTestExecState(stF, "forget_person", map[string]any{"person_id": " "}); res.Success || !strings.Contains(res.Error, "person_id 不能为空") {
		t.Fatalf("empty forget id: %+v", res)
	}
	if res := personTestExecState(stF, "forget_person", map[string]any{"person_id": "ghost"}); res.Success || !strings.Contains(res.Error, "不存在或非 active") {
		t.Fatalf("missing forget card: %+v", res)
	}
	if res := personTestExecState(stF, "forget_person", map[string]any{"person_id": "forgotten"}); res.Success || !strings.Contains(res.Error, "不存在或非 active") {
		t.Fatalf("already forgotten card must fail: %+v", res)
	}
	fout := personTestResultMap(t, personTestExecState(stF, "forget_person", map[string]any{"person_id": "p:fp"}))
	if fout["action"] != "forgotten" || fout["person_id"] != "fp" || fout["name"] != "常勇" {
		t.Fatalf("forget result wrong: %+v", fout)
	}
	if stF.resultAction != "forgotten" || !stF.summaryWritten["fp"] {
		t.Fatalf("forget state wrong: %+v", stF)
	}
	gotF, _ := envF.people.FindByID(context.Background(), "u1", "fp")
	if gotF.Status != model.PersonStatusForgotten || gotF.Aliases != "[]" || gotF.Circle != "" || gotF.Relation != "" ||
		gotF.Summary != "" || gotF.IsCore || gotF.MergedInto != nil || gotF.LastMentionedAt == nil {
		t.Fatalf("forgotten person fields wrong: %+v", gotF)
	}
	ff, _ := envF.facts.FindFactByID(context.Background(), "u1", activeFact.ID)
	if ff.Status != model.PersonFactStatusRemoved {
		t.Fatalf("forget must mark facts removed: %+v", ff)
	}
}

func personTestContainsString(list []string, target string) bool {
	for _, s := range list {
		if s == target {
			return true
		}
	}
	return false
}

func TestPersonLoopTool_CreatePersonIdentityGuards(t *testing.T) {
	// 模糊撞卡：无 relation / 同 relation 拒绝，不同非空 relation 允许（命中卡 relation 为空也拒绝）。
	env := newPersonTestEnv(t)
	env.seedPerson(model.Person{ID: "pYong", Name: "常勇", Relation: "弟弟", Aliases: `["阿勇","常勇哥"]`})
	env.seedPerson(model.Person{ID: "pYuan", Name: "任恒远", Relation: "同学"})
	env.seedPerson(model.Person{ID: "pEmpty", Name: "长征", Relation: ""})
	stLong := personTestState(env, tool.PersonCandidate{Name: "常龙"})
	if res := personTestExecState(stLong, "create_person", map[string]any{"name": "常龙"}); res.Success || !strings.Contains(res.Error, "与已有卡名字相近") ||
		!strings.Contains(res.Error, "pYong") || !strings.Contains(res.Error, "edit_same_len") {
		t.Fatalf("fuzzy collision without relation must reject with candidates/signals: %+v", res)
	}
	if !stLong.idSet["pYong"] {
		t.Errorf("guard rejection must add matched card id to idSet: %v", stLong.idSet)
	}

	envAllow := newPersonTestEnv(t)
	envAllow.seedPerson(model.Person{ID: "pYong", Name: "常勇", Relation: "弟弟"})
	stAllow := personTestState(envAllow, tool.PersonCandidate{Name: "常龙"})
	out := personTestResultMap(t, personTestExecState(stAllow, "create_person", map[string]any{"name": "常龙", "relation": "哥哥"}))
	if out["action"] != "created" {
		t.Fatalf("distinguishing non-empty relation should allow create: %+v", out)
	}

	envYuan := newPersonTestEnv(t)
	envYuan.seedPerson(model.Person{ID: "pYuan", Name: "任恒远", Relation: "同学"})
	for _, tc := range []struct {
		relation string
		ok       bool
	}{
		{"", false},
		{"同学", false},
		{"同事", true},
	} {
		st := personTestState(envYuan, tool.PersonCandidate{Name: "任恒飞"})
		res := personTestExecState(st, "create_person", map[string]any{"name": "任恒飞", "relation": tc.relation})
		if res.Success != tc.ok {
			t.Errorf("任恒飞 relation=%q success=%v want %v: %+v", tc.relation, res.Success, tc.ok, res)
		}
	}

	envEmpty := newPersonTestEnv(t)
	envEmpty.seedPerson(model.Person{ID: "pEmpty", Name: "长征", Relation: ""})
	stEmpty := personTestState(envEmpty, tool.PersonCandidate{Name: "常珍"})
	if res := personTestExecState(stEmpty, "create_person", map[string]any{"name": "常珍", "relation": "姐姐"}); res.Success || !strings.Contains(res.Error, "与已有卡名字相近") {
		t.Fatalf("matched card with empty relation must reject: %+v", res)
	}

	// initials-only 不硬拦截（张伟明/张婉敏）。
	envIni := newPersonTestEnv(t)
	envIni.seedPerson(model.Person{ID: "pIni", Name: "张伟明", Relation: "朋友"})
	stIni := personTestState(envIni, tool.PersonCandidate{Name: "张婉敏"})
	if out := personTestResultMap(t, personTestExecState(stIni, "create_person", map[string]any{"name": "张婉敏"})); out["action"] != "created" {
		t.Fatalf("initials-only must not hard block create: %+v", out)
	}

	// ASCII 缩写不做编辑距离硬拦截：CJ vs CQ、CJ vs CJX 允许分别建卡，别名也不被其它卡硬拦。
	envASCII := newPersonTestEnv(t)
	envASCII.seedPerson(model.Person{ID: "pCJ", Name: "CJ", Relation: "朋友"})
	for _, name := range []string{"CQ", "CJX"} {
		st := personTestState(envASCII, tool.PersonCandidate{Name: name})
		if out := personTestResultMap(t, personTestExecState(st, "create_person", map[string]any{"name": name})); out["action"] != "created" {
			t.Fatalf("ASCII %s must not be blocked by CJ edit distance: %+v", name, out)
		}
	}
	envASCIIAlias := newPersonTestEnv(t)
	envASCIIAlias.seedPerson(model.Person{ID: "pCJ", Name: "CJ", Relation: "朋友"})
	stAlias := personTestState(envASCIIAlias, tool.PersonCandidate{Name: "李雷", Aliases: []string{"CQ", "CJX"}})
	if out := personTestResultMap(t, personTestExecState(stAlias, "create_person", map[string]any{"name": "李雷", "aliases": []string{"CQ", "CJX"}})); out["action"] != "created" {
		t.Fatalf("ASCII aliases CQ/CJX must not be blocked by CJ: %+v", out)
	}
	envASCIIUpdate := newPersonTestEnv(t)
	envASCIIUpdate.seedPerson(model.Person{ID: "pCJ", Name: "CJ", Relation: "朋友"})
	envASCIIUpdate.seedPerson(model.Person{ID: "pLi", Name: "李雷", Relation: "同事"})
	stUpdateAlias := personTestState(envASCIIUpdate, tool.PersonCandidate{Name: "李雷", Aliases: []string{"CQ", "CJX"}})
	if res := personTestExecState(stUpdateAlias, "update_person", map[string]any{"person_id": "pLi", "add_aliases": []string{"CQ", "CJX"}}); !res.Success {
		t.Fatalf("ASCII aliases CQ/CJX must not be blocked on update: %+v", res)
	}

	// 别名 self ASR 拒绝；短昵称/前缀昵称豁免。
	envAlias := newPersonTestEnv(t)
	envAlias.seedPerson(model.Person{ID: "pRen", Name: "任幸", Aliases: `["小任幸"]`})
	stBad := personTestState(envAlias, tool.PersonCandidate{Name: "常勇", Aliases: []string{"常龙"}})
	if res := personTestExecState(stBad, "create_person", map[string]any{"name": "常勇", "aliases": []string{"常龙"}}); res.Success || !strings.Contains(res.Error, "疑似语音识别错字") {
		t.Fatalf("ASR variant alias must reject: %+v", res)
	}
	stNick := personTestState(envAlias, tool.PersonCandidate{Name: "王伟", Aliases: []string{"小伟"}})
	if out := personTestResultMap(t, personTestExecState(stNick, "create_person", map[string]any{"name": "王伟", "aliases": []string{"小伟"}})); out["action"] != "created" {
		t.Fatalf("short nickname alias should pass: %+v", out)
	}
	envNick := newPersonTestEnv(t)
	stNick2 := personTestState(envNick, tool.PersonCandidate{Name: "常勇", Aliases: []string{"阿勇", "常勇哥"}})
	if out := personTestResultMap(t, personTestExecState(stNick2, "create_person", map[string]any{"name": "常勇", "aliases": []string{"阿勇", "常勇哥"}})); out["action"] != "created" {
		t.Fatalf("short/prefix nickname aliases should pass: %+v", out)
	}
	// 别名与其它卡 (Name+Aliases) 近似拒绝。
	envOther := newPersonTestEnv(t)
	envOther.seedPerson(model.Person{ID: "pOther", Name: "常勇", Aliases: `["阿勇"]`})
	stOther := personTestState(envOther, tool.PersonCandidate{Name: "李雷", Aliases: []string{"小勇"}})
	if res := personTestExecState(stOther, "create_person", map[string]any{"name": "李雷", "aliases": []string{"小勇"}}); res.Success || !strings.Contains(res.Error, "别名") || !strings.Contains(res.Error, "与已有卡名字相近") {
		t.Fatalf("alias near other card must reject: %+v", res)
	}

	// 其它卡别名损坏 fail closed。
	envCorrupt := newPersonTestEnv(t)
	envCorrupt.seedPerson(model.Person{ID: "pCorrupt", Name: "常勇", Aliases: "{bad"})
	stCorrupt := personTestState(envCorrupt, tool.PersonCandidate{Name: "李雷"})
	if res := personTestExecState(stCorrupt, "create_person", map[string]any{"name": "李雷"}); res.Success || !strings.Contains(res.Error, "别名失败") {
		t.Fatalf("corrupt other aliases must fail closed: %+v", res)
	}
}

func TestPersonLoopTool_UpdatePersonIdentityGuards(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedPerson(model.Person{ID: "pA", Name: "张伟", Relation: "同事"})
	env.seedPerson(model.Person{ID: "pD", Name: "王强", Relation: "朋友"})
	env.seedPerson(model.Person{ID: "pE", Name: "王明", Relation: "同事"})
	env.seedPerson(model.Person{ID: "pF", Name: "王亮", Relation: ""})

	// 改名同时传 relation：用本次生效后 relation 判定，不能靠同时改 relation 绕过。
	stD := personTestState(env, tool.PersonCandidate{Name: "王强"})
	if res := personTestExecState(stD, "update_person", map[string]any{"person_id": "pD", "new_name": "张玮", "relation": "同事"}); res.Success || !strings.Contains(res.Error, "新主名与已有卡名字相近") {
		t.Fatalf("rename+relation bypass must reject: %+v", res)
	}
	if !stD.idSet["pA"] {
		t.Errorf("rename guard must add matched card to idSet: %v", stD.idSet)
	}
	stE := personTestState(env, tool.PersonCandidate{Name: "王明"})
	if res := personTestExecState(stE, "update_person", map[string]any{"person_id": "pE", "new_name": "张玮"}); res.Success || !strings.Contains(res.Error, "新主名与已有卡名字相近") {
		t.Fatalf("rename with same effective relation must reject: %+v", res)
	}
	stF := personTestState(env, tool.PersonCandidate{Name: "王亮"})
	if res := personTestExecState(stF, "update_person", map[string]any{"person_id": "pF", "new_name": "张玮"}); res.Success || !strings.Contains(res.Error, "新主名与已有卡名字相近") {
		t.Fatalf("rename with empty effective relation must reject: %+v", res)
	}

	// 生效 relation 不同则允许改名；旧非 ASR 主名并入别名。
	out := personTestResultMap(t, personTestExecState(stD, "update_person", map[string]any{"person_id": "pD", "new_name": "张玮"}))
	if out["name"] != "张玮" {
		t.Fatalf("allowed rename result wrong: %+v", out)
	}
	gotD, _ := env.people.FindByID(context.Background(), "u1", "pD")
	if got := personTestAliases(t, gotD.Aliases); !personTestContainsString(got, "王强") {
		t.Fatalf("old non-ASR name should stay as alias: %v", got)
	}

	// 旧 ASR 主名改名不留别名；旧昵称保留。
	env2 := newPersonTestEnv(t)
	env2.seedPerson(model.Person{ID: "pLong", Name: "常龙", Relation: "哥哥"})
	st2 := personTestState(env2, tool.PersonCandidate{Name: "常龙"})
	personTestResultMap(t, personTestExecState(st2, "update_person", map[string]any{"person_id": "pLong", "new_name": "常勇"}))
	got2, _ := env2.people.FindByID(context.Background(), "u1", "pLong")
	if got := personTestAliases(t, got2.Aliases); personTestContainsString(got, "常龙") {
		t.Fatalf("old ASR name must not become alias: %v", got)
	}

	env3 := newPersonTestEnv(t)
	env3.seedPerson(model.Person{ID: "pRen", Name: "任幸", Relation: "外甥女"})
	st3 := personTestState(env3, tool.PersonCandidate{Name: "任幸"})
	personTestResultMap(t, personTestExecState(st3, "update_person", map[string]any{"person_id": "pRen", "new_name": "小任幸"}))
	got3, _ := env3.people.FindByID(context.Background(), "u1", "pRen")
	if got := personTestAliases(t, got3.Aliases); !personTestContainsString(got, "任幸") {
		t.Fatalf("old nickname name should stay as alias: %v", got)
	}

	// 普通更新也会清掉现有 ASR 别名、保留昵称。
	env4 := newPersonTestEnv(t)
	env4.seedPerson(model.Person{ID: "pRen4", Name: "任幸", Aliases: `["小任幸","任星"]`, Relation: "外甥女"})
	st4 := personTestState(env4, tool.PersonCandidate{Name: "任幸"})
	personTestResultMap(t, personTestExecState(st4, "update_person", map[string]any{"person_id": "pRen4", "relation": "侄女"}))
	got4, _ := env4.people.FindByID(context.Background(), "u1", "pRen4")
	al4 := personTestAliases(t, got4.Aliases)
	if !personTestContainsString(al4, "小任幸") || personTestContainsString(al4, "任星") {
		t.Fatalf("update aliases filter wrong: %v", al4)
	}

	// add_aliases：相对本卡完整 tokens（主名+现有别名）的 ASR 拒绝。
	env5 := newPersonTestEnv(t)
	env5.seedPerson(model.Person{ID: "pRen5", Name: "任幸", Aliases: `["小任幸"]`})
	st5 := personTestState(env5, tool.PersonCandidate{Name: "任幸", Aliases: []string{"小任星"}})
	if res := personTestExecState(st5, "update_person", map[string]any{"person_id": "pRen5", "add_aliases": []string{"小任星"}}); res.Success || !strings.Contains(res.Error, "疑似语音识别错字") {
		t.Fatalf("add alias ASR against existing alias must reject: %+v", res)
	}

	// 昵称豁免：阿勇/常勇哥 允许；常龙 拒绝。
	env6 := newPersonTestEnv(t)
	env6.seedPerson(model.Person{ID: "pYong6", Name: "常勇", Aliases: `["阿勇"]`})
	st6 := personTestState(env6, tool.PersonCandidate{Name: "常勇", Aliases: []string{"常龙", "阿勇", "常勇哥"}})
	if res := personTestExecState(st6, "update_person", map[string]any{"person_id": "pYong6", "add_aliases": []string{"常龙"}}); res.Success || !strings.Contains(res.Error, "疑似语音识别错字") {
		t.Fatalf("常龙 as alias of 常勇 must reject: %+v", res)
	}
	personTestResultMap(t, personTestExecState(st6, "update_person", map[string]any{"person_id": "pYong6", "add_aliases": []string{"阿勇", "常勇哥"}}))
	got6, _ := env6.people.FindByID(context.Background(), "u1", "pYong6")
	if al := personTestAliases(t, got6.Aliases); !personTestContainsString(al, "阿勇") || !personTestContainsString(al, "常勇哥") {
		t.Fatalf("nickname aliases should be allowed: %v", al)
	}

	// 别名撞其它卡 (Name+Aliases) 近似拒绝。
	env7 := newPersonTestEnv(t)
	env7.seedPerson(model.Person{ID: "pOther7", Name: "常勇", Aliases: `["阿勇"]`})
	env7.seedPerson(model.Person{ID: "pSelf7", Name: "李雷", Aliases: `["李雷哥"]`})
	st7 := personTestState(env7, tool.PersonCandidate{Name: "李雷", Aliases: []string{"小勇"}})
	if res := personTestExecState(st7, "update_person", map[string]any{"person_id": "pSelf7", "add_aliases": []string{"小勇"}}); res.Success || !strings.Contains(res.Error, "别名") || !strings.Contains(res.Error, "与已有卡名字相近") {
		t.Fatalf("update alias near other card must reject: %+v", res)
	}

	// 其它卡别名损坏 fail closed（exact conflict helper 同步返回 error）。
	env8 := newPersonTestEnv(t)
	env8.seedPerson(model.Person{ID: "pSelf8", Name: "李雷", Relation: "朋友"})
	env8.seedPerson(model.Person{ID: "pCorrupt8", Name: "张三", Aliases: "{bad"})
	st8 := personTestState(env8, tool.PersonCandidate{Name: "李雷"})
	if res := personTestExecState(st8, "update_person", map[string]any{"person_id": "pSelf8", "relation": "同事"}); res.Success || !strings.Contains(res.Error, "别名失败") {
		t.Fatalf("corrupt other aliases must fail closed on update: %+v", res)
	}
}

func TestPersonLoopTool_MergePersonIdentityGuards(t *testing.T) {
	env := newPersonTestEnv(t)
	k := env.seedPerson(model.Person{ID: "keep", Name: "常勇", Aliases: `["阿勇"]`, Relation: "弟弟"})
	m := env.seedPerson(model.Person{ID: "merge", Name: "常龙", Aliases: `["常龙老弟","小常"]`, Relation: "弟弟"})
	fact := env.seedFact(model.PersonFact{PersonID: m.ID, Quote: "常龙是弟弟"})
	st := personTestState(env, tool.PersonCandidate{Name: "常龙"})
	if res := personTestExecState(st, "merge_person", map[string]any{"keep_id": "keep", "merge_id": "merge"}); res.Success || !strings.Contains(res.Error, "主名疑似同音/错字变体") {
		t.Fatalf("merge keep=常勇 merge=常龙 must reject: %+v", res)
	}
	if res := personTestExecState(st, "merge_person", map[string]any{"keep_id": "merge", "merge_id": "keep"}); res.Success || !strings.Contains(res.Error, "主名疑似同音/错字变体") {
		t.Fatalf("merge keep=常龙 merge=常勇 must reject: %+v", res)
	}
	gotFact, _ := env.facts.FindFactByID(context.Background(), "u1", fact.ID)
	if gotFact.PersonID != m.ID || gotFact.Status != model.PersonFactStatusActive {
		t.Fatalf("rejected merge must not move facts: %+v", gotFact)
	}
	gotK, _ := env.people.FindActiveByID(context.Background(), "u1", k.ID)
	if gotK == nil || gotK.Name != "常勇" {
		t.Fatalf("rejected merge must keep cards unchanged: %+v", gotK)
	}

	// 允许：常勇 + 常勇哥（称呼后缀昵称），merge 侧 ASR 别名 常龙 被过滤，昵称保留。
	env2 := newPersonTestEnv(t)
	env2.seedPerson(model.Person{ID: "keep2", Name: "常勇", Aliases: `["阿勇"]`, Relation: "弟弟"})
	m2 := env2.seedPerson(model.Person{ID: "merge2", Name: "常勇哥", Aliases: `["常龙","小常"]`, Relation: "表哥"})
	env2.seedFact(model.PersonFact{PersonID: m2.ID, Quote: "常勇哥是表哥"})
	st2 := personTestState(env2, tool.PersonCandidate{Name: "常勇"})
	out := personTestResultMap(t, personTestExecState(st2, "merge_person", map[string]any{"keep_id": "keep2", "merge_id": "merge2"}))
	if out["action"] != "merged" {
		t.Fatalf("allowed merge result wrong: %+v", out)
	}
	got2, _ := env2.people.FindByID(context.Background(), "u1", "keep2")
	al2 := personTestAliases(t, got2.Aliases)
	for _, want := range []string{"阿勇", "常勇哥", "小常"} {
		if !personTestContainsString(al2, want) {
			t.Errorf("merged aliases missing %q: %v", want, al2)
		}
	}
	if personTestContainsString(al2, "常龙") || personTestContainsString(al2, "常勇") {
		t.Errorf("merged aliases must drop ASR variant/own name: %v", al2)
	}

	// keep 既有 ASR 别名在合并时清掉、昵称保留。
	env3 := newPersonTestEnv(t)
	env3.seedPerson(model.Person{ID: "keep3", Name: "常勇", Aliases: `["常龙","阿勇"]`, Relation: "弟弟"})
	env3.seedPerson(model.Person{ID: "merge3", Name: "常勇哥", Aliases: `["小常"]`})
	st3 := personTestState(env3, tool.PersonCandidate{Name: "常勇"})
	personTestResultMap(t, personTestExecState(st3, "merge_person", map[string]any{"keep_id": "keep3", "merge_id": "merge3"}))
	got3, _ := env3.people.FindByID(context.Background(), "u1", "keep3")
	al3 := personTestAliases(t, got3.Aliases)
	if !personTestContainsString(al3, "阿勇") || personTestContainsString(al3, "常龙") {
		t.Fatalf("keep existing ASR alias filter wrong: %v", al3)
	}

	// 其它卡别名损坏 fail closed。
	env4 := newPersonTestEnv(t)
	env4.seedPerson(model.Person{ID: "keep4", Name: "常勇", Aliases: `["阿勇"]`})
	env4.seedPerson(model.Person{ID: "merge4", Name: "常勇哥", Aliases: `["小常"]`})
	env4.seedPerson(model.Person{ID: "corrupt4", Name: "张三", Aliases: "{bad"})
	st4 := personTestState(env4, tool.PersonCandidate{Name: "常勇"})
	if res := personTestExecState(st4, "merge_person", map[string]any{"keep_id": "keep4", "merge_id": "merge4"}); res.Success || !strings.Contains(res.Error, "别名失败") {
		t.Fatalf("merge corrupt other aliases must fail closed: %+v", res)
	}
}
