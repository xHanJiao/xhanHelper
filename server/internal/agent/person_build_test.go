package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

func personTestStrPtr(s string) *string        { return &s }
func personTestTimePtr(t time.Time) *time.Time { return &t }

func TestPersonBuild_SourceRowsAndExtractSeeds(t *testing.T) {
	env := newPersonTestEnv(t)
	r1 := env.seedProfileFact(model.UserProfileFact{ID: "f1", Field: "重要关系", Value: "常勇（阿勇）: 弟弟", Status: model.FactStatusActive})
	r2 := env.seedProfileFact(model.UserProfileFact{ID: "f2", Field: "家庭结构", Value: "弟常勇", Status: model.FactStatusOutdated})
	r3 := env.seedProfileFact(model.UserProfileFact{ID: "f3", Field: "家庭结构", Value: "有妻子", Status: model.FactStatusPending})
	env.seedProfileFact(model.UserProfileFact{ID: "f4", Field: "家庭结构", Value: "被拒", Status: model.FactStatusRejected})
	env.seedProfileFact(model.UserProfileFact{ID: "f5", Field: "称呼", Value: "小明", Status: model.FactStatusActive})
	env.seedProfileFact(model.UserProfileFact{ID: "f6", Field: "家庭结构", Value: "   ", Status: model.FactStatusActive})
	env.seedProfileFact(model.UserProfileFact{ID: "f7", Field: "重要关系", Value: "别人", Status: model.FactStatusActive, UserID: "u2"})

	builder := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{})
	rows, err := builder.BuildSourceRows(context.Background(), "u1")
	if err != nil {
		t.Fatalf("BuildSourceRows: %v", err)
	}
	ids := map[string]bool{}
	for _, r := range rows {
		ids[r.ID] = true
	}
	if len(rows) != 3 || !ids[r1.ID] || !ids[r2.ID] || !ids[r3.ID] {
		t.Fatalf("BuildSourceRows filter wrong: %+v", rows)
	}

	// callSeedLLM: fenced json, retry hint, parse errors, LLM error.
	validJSON := "```json\n" + `{"seeds":[{"name":"常勇","aliases":["阿勇"],"relation":"弟弟","circle":"家人","is_core":true,"source_fact_ids":["f1"]}]}` + "\n```"
	fake := &personTestFakeLLM{script: []llm.Message{
		{Content: validJSON},
		{Content: "```\n" + `{"seeds":[{"name":"常勇哥","source_fact_ids":["f1"]}]}` + "\n```"},
		{Content: "not json"},
		{Content: `{"seeds":[{"name":"","source_fact_ids":["f1"]}]}`},
		{Content: `{"seeds":[{"name":"常勇"}]}`},
		{Content: `{"seeds":[]}`},
	}}
	var f1Row []model.UserProfileFact
	for _, r := range rows {
		if r.ID == r1.ID {
			f1Row = append(f1Row, r)
		}
	}
	if len(f1Row) != 1 {
		t.Fatalf("missing f1 row: %+v", rows)
	}
	builder = env.newBuilder(config.DefaultPersonConfig(), fake)
	seeds, err := builder.callSeedLLM(context.Background(), "u1", f1Row, "上次错误")
	if err != nil || len(seeds) != 1 || seeds[0].Name != "常勇" || len(seeds[0].Aliases) != 1 || !seeds[0].IsCore {
		t.Fatalf("callSeedLLM fenced parse wrong: %+v err=%v", seeds, err)
	}
	if !strings.Contains(fake.reqs[0].Messages[0].Content, "上次输出无法解析：上次错误") ||
		!strings.Contains(fake.reqs[0].Messages[0].Content, `<fact id="f1" field="重要关系" status="active">常勇（阿勇）: 弟弟</fact>`) {
		t.Errorf("seed LLM input wrong: %s", fake.reqs[0].Messages[0].Content)
	}
	if seeds, err := builder.callSeedLLM(context.Background(), "u1", f1Row, ""); err != nil || len(seeds) != 1 || seeds[0].Name != "常勇哥" {
		t.Fatalf("plain fence parse wrong: %+v err=%v", seeds, err)
	}
	if _, err := builder.callSeedLLM(context.Background(), "u1", f1Row, ""); err == nil || !strings.Contains(err.Error(), "parse seeds json") {
		t.Fatalf("bad json must fail: %v", err)
	}
	if _, err := builder.callSeedLLM(context.Background(), "u1", f1Row, ""); err == nil || !strings.Contains(err.Error(), "empty name") {
		t.Fatalf("empty seed name must fail: %v", err)
	}
	if _, err := builder.callSeedLLM(context.Background(), "u1", f1Row, ""); err == nil || !strings.Contains(err.Error(), "missing source_fact_ids") {
		t.Fatalf("missing source_fact_ids must fail: %v", err)
	}
	if seeds, err := builder.callSeedLLM(context.Background(), "u1", f1Row, ""); err != nil || len(seeds) != 0 {
		t.Fatalf("empty seeds should parse: %+v err=%v", seeds, err)
	}
	fakeErr := &personTestFakeLLM{errs: map[int]error{0: errors.New("llm down")}}
	if _, err := env.newBuilder(config.DefaultPersonConfig(), fakeErr).callSeedLLM(context.Background(), "u1", f1Row, ""); err == nil || !strings.Contains(err.Error(), "llm down") {
		t.Fatalf("LLM error must propagate: %v", err)
	}

	// ExtractSeeds no rows => no LLM call.
	emptyEnv := newPersonTestEnv(t)
	emptyFake := &personTestFakeLLM{}
	emptyBuilder := emptyEnv.newBuilder(config.DefaultPersonConfig(), emptyFake)
	seeds, emptyRows, issues, err := emptyBuilder.ExtractSeeds(context.Background(), "u1")
	if err != nil || seeds != nil || len(emptyRows) != 0 || issues != nil || emptyFake.calls != 0 {
		t.Fatalf("ExtractSeeds empty wrong: seeds=%+v rows=%+v issues=%+v err=%v calls=%d", seeds, emptyRows, issues, err, emptyFake.calls)
	}

	// ExtractSeeds first attempt fails schema -> retry once with hint -> success + validation.
	fakeRetry := &personTestFakeLLM{script: []llm.Message{
		{Content: "oops"},
		{Content: `{"seeds":[{"name":"常勇","aliases":["阿勇"],"relation":"弟弟","circle":"家人","is_core":false,"source_fact_ids":["f1"]}]}`},
	}}
	b := env.newBuilder(config.DefaultPersonConfig(), fakeRetry)
	seeds, srcRows, issues, err := b.ExtractSeeds(context.Background(), "u1")
	if err != nil || len(issues) != 0 || len(srcRows) != 3 || len(seeds) != 1 {
		t.Fatalf("ExtractSeeds retry wrong: seeds=%+v rows=%d issues=%+v err=%v", seeds, len(srcRows), issues, err)
	}
	if seeds[0].IsCore || seeds[0].FieldOrigin != "重要关系" {
		t.Fatalf("important-relation seed must keep semantic is_core=false + field origin: %+v", seeds[0])
	}
	if !strings.Contains(fakeRetry.reqs[1].Messages[0].Content, "上次输出无法解析") {
		t.Errorf("retry request missing hint: %s", fakeRetry.reqs[1].Messages[0].Content)
	}
	sc, ok := llmcost.ScenarioFromContext(fakeRetry.ctxs[0])
	if !ok || sc.SubCategory != llmcost.SubPersonBuild || sc.RefID != "phase_a" {
		t.Errorf("phase A scenario wrong: %+v ok=%v", sc, ok)
	}

	// both attempts fail schema -> unresolved issue, no error.
	fakeBothFail := &personTestFakeLLM{script: []llm.Message{{Content: "bad1"}, {Content: "bad2"}}}
	seeds, _, issues, err = env.newBuilder(config.DefaultPersonConfig(), fakeBothFail).ExtractSeeds(context.Background(), "u1")
	if err != nil || seeds != nil || len(issues) != 1 || issues[0].Kind != "unresolved" || !strings.Contains(issues[0].Reason, "seed LLM schema 失败") {
		t.Fatalf("ExtractSeeds double failure wrong: seeds=%+v issues=%+v err=%v", seeds, issues, err)
	}

	// validation issues propagate + coverage retry still failing -> all rewritten unresolved with prefix.
	issueOutput := `{"seeds":[{"name":"常勇","aliases":["哥哥"],"source_fact_ids":["f1","ghost"]}]}`
	fakeIssue := &personTestFakeLLM{script: []llm.Message{{Content: issueOutput}, {Content: issueOutput}}}
	seeds, _, issues, err = env.newBuilder(config.DefaultPersonConfig(), fakeIssue).ExtractSeeds(context.Background(), "u1")
	if err != nil || len(seeds) != 1 || len(issues) < 2 {
		t.Fatalf("ExtractSeeds validation issues wrong: seeds=%+v issues=%+v err=%v", seeds, issues, err)
	}
	for _, is := range issues {
		if is.Kind != "unresolved" || !strings.HasPrefix(is.Reason, "重试 1 次后仍未通过覆盖校验: ") {
			t.Errorf("issue should be rewritten unresolved with prefix: %+v", is)
		}
	}

	// source rows DB error propagates.
	envErr := newPersonTestEnv(t)
	envErr.db.Migrator().DropTable(&model.UserProfileFact{})
	if _, _, _, err := envErr.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).ExtractSeeds(context.Background(), "u1"); err == nil {
		t.Fatal("BuildSourceRows db error must propagate")
	}
}

func TestPersonBuild_KeywordAndMarshalHelpers(t *testing.T) {
	seed := service.BuildSeed{Name: " 常勇 ", Aliases: []string{"常勇", "阿勇", " ", "阿勇", ""}}
	got := buildSeedKeywords(seed)
	if len(got) != 2 || got[0] != "常勇" || got[1] != "阿勇" {
		t.Fatalf("buildSeedKeywords wrong: %v", got)
	}
	if got := buildSeedKeywords(service.BuildSeed{Name: "  "}); len(got) != 0 {
		t.Fatalf("blank seed should yield no keywords: %v", got)
	}
	kws := splitBuildKeywords("常勇, 阿勇、常勇 小勇")
	if len(kws) != 3 || kws[0] != "常勇" || kws[1] != "阿勇" || kws[2] != "小勇" {
		t.Fatalf("splitBuildKeywords wrong: %v", kws)
	}
	if truncateBuildText("短文本", 10) != "短文本" {
		t.Error("short text must be unchanged")
	}
	if got := truncateBuildText("一二三四五六", 3); got != "一二三…" || utf8.RuneCountInString(got) != 4 {
		t.Errorf("truncateBuildText wrong: %q", got)
	}

	small := marshalBuildToolItems([]map[string]any{{"id": "1", "content": "x"}}, false)
	var decoded struct {
		Items     []map[string]any `json:"items"`
		Truncated bool             `json:"truncated"`
	}
	if err := json.Unmarshal(small, &decoded); err != nil || len(decoded.Items) != 1 || decoded.Truncated {
		t.Fatalf("small marshal wrong: %s err=%v", small, err)
	}
	// huge items: tail truncated until <= limit.
	big := make([]map[string]any, 20)
	for i := range big {
		big[i] = map[string]any{"id": fmt.Sprint(i), "content": strings.Repeat("长", buildItemMaxRunes)}
	}
	raw := marshalBuildToolItems(big, false)
	if utf8.RuneCount(raw) > buildToolMaxRunes {
		t.Fatalf("marshal output exceeds limit: %d", utf8.RuneCount(raw))
	}
	if err := json.Unmarshal(raw, &decoded); err != nil || !decoded.Truncated || len(decoded.Items) == 0 || len(decoded.Items) >= len(big) {
		t.Fatalf("big marshal truncation wrong: len=%d truncated=%v err=%v", len(decoded.Items), decoded.Truncated, err)
	}
	// single oversized item -> empty items, still truncated.
	huge := marshalBuildToolItems([]map[string]any{{"content": strings.Repeat("长", buildToolMaxRunes)}}, false)
	if err := json.Unmarshal(huge, &decoded); err != nil || !decoded.Truncated || len(decoded.Items) != 0 {
		t.Fatalf("huge marshal should yield empty items: %s err=%v", huge, err)
	}
	// already truncated flag preserved.
	pre := marshalBuildToolItems([]map[string]any{{"id": "1"}}, true)
	if err := json.Unmarshal(pre, &decoded); err != nil || !decoded.Truncated || len(decoded.Items) != 1 {
		t.Fatalf("pre-truncated flag wrong: %s err=%v", pre, err)
	}
}

func TestPersonBuild_PreScan(t *testing.T) {
	env := newPersonTestEnv(t)
	b := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{})

	// no keywords -> 0 light, no query.
	hits, tier, err := b.PreScan(context.Background(), "u1", service.BuildSeed{Name: "  "})
	if err != nil || hits != 0 || tier != buildTierLight {
		t.Fatalf("no-keyword prescan wrong: hits=%d tier=%s err=%v", hits, tier, err)
	}

	// light: 1 memory + 1 event (name) + 1 message = 3.
	env.seedMemory(model.UserMemory{ID: "m1", MemoryValue: "常勇爱跑步"})
	ev := env.seedEvent(model.Event{ID: "e1", Name: "和常勇吃饭", Summary: "一起吃饭"})
	env.seedMessage(model.Message{ID: "msg1", ConversationID: "c1", Role: "user", Content: "今天遇到常勇"})
	hits, tier, err = b.PreScan(context.Background(), "u1", service.BuildSeed{Name: "常勇"})
	if err != nil || hits != 3 || tier != buildTierLight {
		t.Fatalf("light prescan wrong: hits=%d tier=%s err=%v", hits, tier, err)
	}
	// alias keyword matches memory too.
	env.seedMemory(model.UserMemory{ID: "m-alias", MemoryValue: "阿勇来了"})
	hits, tier, err = b.PreScan(context.Background(), "u1", service.BuildSeed{Name: "常勇", Aliases: []string{"阿勇"}})
	if err != nil || hits != 4 || tier != buildTierLight {
		t.Fatalf("alias prescan wrong: hits=%d tier=%s err=%v", hits, tier, err)
	}
	_ = ev

	// boundary: exactly 5 messages -> light; 6 -> normal.
	seedMsgs := func(env *personTestEnv, n int, content string) {
		for i := 0; i < n; i++ {
			env.seedMessage(model.Message{ID: fmt.Sprintf("bmsg-%s-%d", content, i), ConversationID: "cb", Role: "user", Content: content, CreatedAt: env.now.Add(time.Duration(i) * time.Second)})
		}
	}
	env5 := newPersonTestEnv(t)
	seedMsgs(env5, 5, "边界常勇")
	hits, tier, err = env5.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PreScan(context.Background(), "u1", service.BuildSeed{Name: "边界常勇"})
	if err != nil || hits != 5 || tier != buildTierLight {
		t.Fatalf("5 hits boundary wrong: hits=%d tier=%s err=%v", hits, tier, err)
	}
	env6 := newPersonTestEnv(t)
	seedMsgs(env6, 6, "边界常勇")
	hits, tier, err = env6.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PreScan(context.Background(), "u1", service.BuildSeed{Name: "边界常勇"})
	if err != nil || hits != 6 || tier != buildTierNormal {
		t.Fatalf("6 hits boundary wrong: hits=%d tier=%s err=%v", hits, tier, err)
	}
	// heavy: 20 memories + 11 messages = 31 > 30.
	envHeavy := newPersonTestEnv(t)
	for i := 0; i < 20; i++ {
		envHeavy.seedMemory(model.UserMemory{ID: fmt.Sprintf("hm-%d", i), MemoryValue: "常勇记忆"})
	}
	seedMsgs(envHeavy, 11, "常勇消息")
	hits, tier, err = envHeavy.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PreScan(context.Background(), "u1", service.BuildSeed{Name: "常勇"})
	if err != nil || hits != 31 || tier != buildTierHeavy {
		t.Fatalf("heavy prescan wrong: hits=%d tier=%s err=%v", hits, tier, err)
	}
	// continuation tokens: 21 memories => 20 + 20 = 40.
	envManyMem := newPersonTestEnv(t)
	for i := 0; i < 21; i++ {
		envManyMem.seedMemory(model.UserMemory{ID: fmt.Sprintf("mm-%d", i), MemoryValue: "常勇记忆"})
	}
	hits, tier, err = envManyMem.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PreScan(context.Background(), "u1", service.BuildSeed{Name: "常勇"})
	if err != nil || hits != 40 || tier != buildTierHeavy {
		t.Fatalf("memories continuation wrong: hits=%d tier=%s err=%v", hits, tier, err)
	}
	// 21 messages => 20 + 20 = 40.
	envManyMsg := newPersonTestEnv(t)
	seedMsgs(envManyMsg, 21, "常勇消息")
	hits, tier, err = envManyMsg.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PreScan(context.Background(), "u1", service.BuildSeed{Name: "常勇"})
	if err != nil || hits != 40 || tier != buildTierHeavy {
		t.Fatalf("messages continuation wrong: hits=%d tier=%s err=%v", hits, tier, err)
	}

	// error branches.
	envErrMem := newPersonTestEnv(t)
	envErrMem.db.Migrator().DropTable(&model.UserMemory{})
	if _, _, err := envErrMem.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PreScan(context.Background(), "u1", service.BuildSeed{Name: "常勇"}); err == nil || !strings.Contains(err.Error(), "prescan memories") {
		t.Fatalf("prescan memories error wrong: %v", err)
	}
	envErrEv := newPersonTestEnv(t)
	envErrEv.db.Migrator().DropTable(&model.Event{})
	if _, _, err := envErrEv.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PreScan(context.Background(), "u1", service.BuildSeed{Name: "常勇"}); err == nil || !strings.Contains(err.Error(), "prescan events") {
		t.Fatalf("prescan events error wrong: %v", err)
	}
	envErrMsg := newPersonTestEnv(t)
	envErrMsg.db.Migrator().DropTable(&model.Message{})
	if _, _, err := envErrMsg.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PreScan(context.Background(), "u1", service.BuildSeed{Name: "常勇"}); err == nil || !strings.Contains(err.Error(), "prescan messages") {
		t.Fatalf("prescan messages error wrong: %v", err)
	}
}

func TestPersonBuildLoopState_MetaAndTools(t *testing.T) {
	env := newPersonTestEnv(t)
	seed := service.BuildSeed{Name: "常勇", Aliases: []string{"阿勇"}}
	st := env.newBuildState(seed, buildTierLight, 20, nil)
	if st.Name() != "build" || st.Description() == "" || st.ReadOnlyFuncs() != nil || st.seedUserID() != "u1" {
		t.Fatalf("build state meta wrong: %q %q", st.Name(), st.Description())
	}
	if funcs := st.Functions(); len(funcs) != 6 {
		t.Fatalf("want 6 build funcs, got %d", len(funcs))
	}
	if res := personTestExecBuild(st, "unknown_fn", nil); res.Success || !strings.Contains(res.Error, "unknown function") {
		t.Fatalf("unknown build fn must fail: %+v", res)
	}
	if res := st.Execute(&tool.ExecuteContext{UserID: "u1"}, "search_memories", json.RawMessage(`{"keyword":"常勇"}`)); !res.Success {
		t.Fatalf("nil Ctx should still work: %s", res.Error)
	}
	defs := buildToolDefs()
	if len(defs) != 1 || defs[0].Name != "build" || len(defs[0].Functions) != 6 {
		t.Fatalf("buildToolDefs wrong: %+v", defs)
	}
	for _, f := range defs[0].Functions {
		if f.Description == "" {
			t.Errorf("func %s missing description", f.Name)
		}
	}
}

func TestPersonBuild_SearchTools(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedConversation("c1", false)
	env.seedConversation("eph", true)
	evID := "ev1"
	convID := "c1"
	longText := strings.Repeat("忆", 600)
	env.seedMemory(model.UserMemory{ID: "m1", MemoryValue: "常勇爱跑步", Topic: "运动", EventID: &evID, SourceConvID: &convID, CreatedAt: env.now})
	env.seedMemory(model.UserMemory{ID: "m-long", MemoryValue: "常勇长文本" + longText, Topic: "长", CreatedAt: env.now.Add(-time.Hour)})
	env.seedMemory(model.UserMemory{ID: "m-u2", UserID: "u2", MemoryValue: "常勇别人"})
	env.seedMemory(model.UserMemory{ID: "m-eph", MemoryValue: "常勇无痕", SourceConvID: personTestStrPtr("eph")})
	seed := service.BuildSeed{Name: "常勇"}
	st := env.newBuildState(seed, buildTierNormal, 20, nil)

	if res := personTestExecBuild(st, "search_memories", `{"keyword":"常勇","bad":1}`); res.Success {
		t.Fatal("bad args must fail")
	}
	if res := personTestExecBuild(st, "search_memories", map[string]any{"keyword": " , "}); res.Success || !strings.Contains(res.Error, "keyword 不能为空") {
		t.Fatalf("blank keyword must fail: %+v", res)
	}
	res := personTestExecBuild(st, "search_memories", map[string]any{"keyword": "常勇", "limit": 999})
	if !res.Success {
		t.Fatalf("search_memories failed: %s", res.Error)
	}
	var memOut struct {
		Items     []map[string]any `json:"items"`
		Truncated bool             `json:"truncated"`
	}
	if err := json.Unmarshal(res.Data, &memOut); err != nil || len(memOut.Items) != 2 || memOut.Truncated {
		t.Fatalf("search_memories output wrong: %s err=%v", res.Data, err)
	}
	// find m1 and m-long entries regardless of order.
	byID := map[string]map[string]any{}
	for _, it := range memOut.Items {
		byID[it["id"].(string)] = it
	}
	m1 := byID["m1"]
	if m1["event_id"] != "ev1" || m1["source_conv_id"] != "c1" || m1["topic"] != "运动" || m1["content"] != "常勇爱跑步" {
		t.Errorf("m1 fields wrong: %+v", m1)
	}
	if _, ok := byID["m-eph"]; ok {
		t.Error("ephemeral source memory must be excluded")
	}
	ml := byID["m-long"]
	content := ml["content"].(string)
	if !strings.HasSuffix(content, "…") || utf8.RuneCountInString(content) != buildItemMaxRunes+1 {
		t.Errorf("long content not truncated: %d %q", utf8.RuneCountInString(content), content[len(content)-6:])
	}
	// more than 20 results -> truncated true.
	envMany := newPersonTestEnv(t)
	for i := 0; i < 21; i++ {
		envMany.seedMemory(model.UserMemory{ID: fmt.Sprintf("many-%d", i), MemoryValue: "常勇多"})
	}
	stMany := envMany.newBuildState(seed, buildTierNormal, 20, nil)
	res = personTestExecBuild(stMany, "search_memories", map[string]any{"keyword": "常勇"})
	if err := json.Unmarshal(res.Data, &memOut); err != nil || len(memOut.Items) != 20 || !memOut.Truncated {
		t.Fatalf("many memories truncation wrong: len=%d truncated=%v err=%v", len(memOut.Items), memOut.Truncated, err)
	}
	// default limit branch
	if res := personTestExecBuild(st, "search_memories", map[string]any{"keyword": "常勇", "limit": 0}); !res.Success {
		t.Fatalf("default limit failed: %v", res.Error)
	}
	// DB error
	envErr := newPersonTestEnv(t)
	envErr.db.Migrator().DropTable(&model.UserMemory{})
	if res := personTestExecBuild(envErr.newBuildState(seed, buildTierNormal, 20, nil), "search_memories", map[string]any{"keyword": "常勇"}); res.Success || !strings.Contains(res.Error, "检索记忆失败") {
		t.Fatalf("memories db error wrong: %+v", res)
	}

	// ---- search_events ----
	lastAt := env.now
	ev2 := env.seedEvent(model.Event{ID: "ev2", Name: "常勇毕业", Summary: "常勇" + strings.Repeat("事", 600), LastMemoryAt: &lastAt})
	env.seedMemory(model.UserMemory{ID: "ev-mem", MemoryValue: "常勇毕业记忆", EventID: &ev2.ID})
	env.seedMemory(model.UserMemory{ID: "ev-eph", MemoryValue: "常勇无痕毕业", EventID: &ev2.ID, SourceConvID: personTestStrPtr("eph")})
	env.seedEvent(model.Event{ID: "ev-other", UserID: "u2", Name: "常勇别人"})

	if res := personTestExecBuild(st, "search_events", `{"keyword":"常勇","bad":1}`); res.Success {
		t.Fatal("search_events bad args must fail")
	}
	if res := personTestExecBuild(st, "search_events", map[string]any{"keyword": ""}); res.Success || !strings.Contains(res.Error, "keyword 不能为空") {
		t.Fatalf("search_events blank kw: %+v", res)
	}
	res = personTestExecBuild(st, "search_events", map[string]any{"keyword": "常勇", "limit": 999})
	if !res.Success {
		t.Fatalf("search_events failed: %s", res.Error)
	}
	var evOut struct {
		Items     []map[string]any `json:"items"`
		Truncated bool             `json:"truncated"`
	}
	if err := json.Unmarshal(res.Data, &evOut); err != nil || len(evOut.Items) != 1 {
		t.Fatalf("search_events output wrong: %s err=%v", res.Data, err)
	}
	hit := evOut.Items[0]
	if hit["id"] != "ev2" || hit["name"] != "常勇毕业" || int(hit["memory_count"].(float64)) != 1 || hit["last_memory_at"] == "" {
		t.Errorf("event hit fields wrong: %+v", hit)
	}
	if s := hit["summary"].(string); !strings.HasSuffix(s, "…") || utf8.RuneCountInString(s) != buildItemMaxRunes+1 {
		t.Errorf("event summary not truncated: %d", utf8.RuneCountInString(s))
	}
	// default limit + no hits limit 0.
	if res := personTestExecBuild(st, "search_events", map[string]any{"keyword": "常勇", "limit": 0}); !res.Success {
		t.Fatalf("search_events default limit: %v", res.Error)
	}
	envErrEv := newPersonTestEnv(t)
	envErrEv.db.Migrator().DropTable(&model.Event{})
	if res := personTestExecBuild(envErrEv.newBuildState(seed, buildTierNormal, 20, nil), "search_events", map[string]any{"keyword": "常勇"}); res.Success || !strings.Contains(res.Error, "检索事件失败") {
		t.Fatalf("search_events db error wrong: %+v", res)
	}

	// ---- get_event ----
	if res := personTestExecBuild(st, "get_event", `{"event_id":"x","bad":1}`); res.Success {
		t.Fatal("get_event bad args must fail")
	}
	if res := personTestExecBuild(st, "get_event", map[string]any{"event_id": " "}); res.Success || !strings.Contains(res.Error, "event_id 不能为空") {
		t.Fatalf("get_event blank id: %+v", res)
	}
	if res := personTestExecBuild(st, "get_event", map[string]any{"event_id": "ghost"}); res.Success || !strings.Contains(res.Error, "事件不存在") {
		t.Fatalf("get_event missing: %+v", res)
	}
	// small event: 2 memories, truncated=false.
	res = personTestExecBuild(st, "get_event", map[string]any{"event_id": "ev2"})
	if !res.Success {
		t.Fatalf("get_event failed: %s", res.Error)
	}
	var getOut struct {
		Event     map[string]any   `json:"event"`
		Items     []map[string]any `json:"items"`
		Truncated bool             `json:"truncated"`
	}
	if err := json.Unmarshal(res.Data, &getOut); err != nil || getOut.Truncated || len(getOut.Items) != 1 {
		t.Fatalf("get_event output unexpected: %s err=%v", res.Data, err)
	}
	if getOut.Event["id"] != "ev2" || getOut.Event["name"] != "常勇毕业" {
		t.Errorf("get_event event fields wrong: %+v", getOut.Event)
	}
	// 21 memories -> cap 20 then marshal truncation branch; total output stays bounded by marshal.
	envBig := newPersonTestEnv(t)
	evBig := envBig.seedEvent(model.Event{ID: "ev-big", Name: "大事件", Summary: "摘要"})
	for i := 0; i < 21; i++ {
		envBig.seedMemory(model.UserMemory{ID: fmt.Sprintf("em-%d", i), MemoryValue: "常勇" + strings.Repeat("事", 500), Topic: "t", EventID: &evBig.ID, CreatedAt: envBig.now.Add(time.Duration(i) * time.Second)})
	}
	envBig.seedMemory(model.UserMemory{ID: "em-sc", MemoryValue: "带会话", SourceConvID: personTestStrPtr("conv-x"), EventID: &evBig.ID})
	stBig := envBig.newBuildState(seed, buildTierNormal, 20, nil)
	res = personTestExecBuild(stBig, "get_event", map[string]any{"event_id": "ev-big"})
	if !res.Success {
		t.Fatalf("get_event big failed: %s", res.Error)
	}
	if err := json.Unmarshal(res.Data, &getOut); err != nil || !getOut.Truncated || len(getOut.Items) >= 21 {
		t.Fatalf("get_event big should truncate: len=%d truncated=%v err=%v", len(getOut.Items), getOut.Truncated, err)
	}
	if utf8.RuneCount(res.Data) > buildToolMaxRunes+1000 {
		t.Errorf("get_event big output too large: %d", utf8.RuneCount(res.Data))
	}
	// error: events table missing; memories table missing.
	envErrEv2 := newPersonTestEnv(t)
	envErrEv2.db.Migrator().DropTable(&model.Event{})
	if res := personTestExecBuild(envErrEv2.newBuildState(seed, buildTierNormal, 20, nil), "get_event", map[string]any{"event_id": "ev1"}); res.Success || !strings.Contains(res.Error, "读取事件失败") {
		t.Fatalf("get_event db error wrong: %+v", res)
	}
	envErrMem2 := newPersonTestEnv(t)
	envErrMem2.seedEvent(model.Event{ID: "ev1", Name: "事件"})
	envErrMem2.db.Migrator().DropTable(&model.UserMemory{})
	if res := personTestExecBuild(envErrMem2.newBuildState(seed, buildTierNormal, 20, nil), "get_event", map[string]any{"event_id": "ev1"}); res.Success || !strings.Contains(res.Error, "读取事件关联记忆失败") {
		t.Fatalf("get_event memories error wrong: %+v", res)
	}

	// ---- search_messages ----
	env.seedConversation("c-msg", false)
	original := "常勇原文纠正"
	env.seedMessage(model.Message{ID: "msg-old", ConversationID: "c1", Role: "user", Content: "未纠正", OriginalContent: &original, CreatedAt: env.now.Add(-2 * time.Hour)})
	env.seedMessage(model.Message{ID: "msg-new", ConversationID: "c1", Role: "user", Content: "常勇在西安", OriginalContent: personTestStrPtr("   "), CreatedAt: env.now.Add(-time.Hour)})
	env.seedMessage(model.Message{ID: "msg-assistant", ConversationID: "c1", Role: "assistant", Content: "常勇在西安", CreatedAt: env.now.Add(-time.Hour)})
	env.seedMessage(model.Message{ID: "msg-eph", ConversationID: "eph", Role: "user", Content: "常勇无痕消息", CreatedAt: env.now})
	env.seedMessage(model.Message{ID: "msg-sub", ConversationID: "c1", Role: "user", Content: "常勇子任务", IsSubAgent: true, CreatedAt: env.now})
	env.seedMessage(model.Message{ID: "msg-u2", ConversationID: "c-u2", UserID: "u2", Role: "user", Content: "常勇别人", CreatedAt: env.now})

	if res := personTestExecBuild(st, "search_messages", `{"keyword":"常勇","bad":1}`); res.Success {
		t.Fatal("search_messages bad args must fail")
	}
	if res := personTestExecBuild(st, "search_messages", map[string]any{"keyword": ""}); res.Success || !strings.Contains(res.Error, "keyword 不能为空") {
		t.Fatalf("search_messages empty kw: %+v", res)
	}
	if res := personTestExecBuild(st, "search_messages", map[string]any{"keyword": "常勇", "before": "not-time"}); res.Success || !strings.Contains(res.Error, "RFC3339") {
		t.Fatalf("search_messages bad before: %+v", res)
	}
	res = personTestExecBuild(st, "search_messages", map[string]any{"keyword": "常勇", "limit": 999})
	if !res.Success {
		t.Fatalf("search_messages failed: %s", res.Error)
	}
	var msgOut struct {
		Items     []map[string]any `json:"items"`
		Truncated bool             `json:"truncated"`
	}
	if err := json.Unmarshal(res.Data, &msgOut); err != nil || len(msgOut.Items) != 2 {
		t.Fatalf("search_messages output wrong: %s err=%v", res.Data, err)
	}
	byMsg := map[string]map[string]any{}
	for _, it := range msgOut.Items {
		byMsg[it["id"].(string)] = it
	}
	if byMsg["msg-old"]["content"] != original || byMsg["msg-new"]["content"] != "常勇在西安" {
		t.Errorf("message content fallback wrong: %+v", byMsg)
	}
	if _, ok := byMsg["msg-eph"]; ok {
		t.Error("ephemeral conversation message must be excluded")
	}
	if _, ok := byMsg["msg-sub"]; ok {
		t.Error("sub agent message must be excluded")
	}
	if _, ok := byMsg["msg-u2"]; ok {
		t.Error("other user message must be excluded")
	}
	// before pagination -> only msg-old.
	before := env.now.Add(-90 * time.Minute).UTC().Format(time.RFC3339)
	res = personTestExecBuild(st, "search_messages", map[string]any{"keyword": "常勇", "before": before})
	if err := json.Unmarshal(res.Data, &msgOut); err != nil || len(msgOut.Items) != 1 || msgOut.Items[0]["id"] != "msg-old" {
		t.Fatalf("search_messages before page wrong: %s err=%v", res.Data, err)
	}
	// default limit branch.
	if res := personTestExecBuild(st, "search_messages", map[string]any{"keyword": "常勇", "limit": 0}); !res.Success {
		t.Fatalf("search_messages default limit: %v", res.Error)
	}
	// more than 30 results -> truncated.
	envManyMsg := newPersonTestEnv(t)
	for i := 0; i < 31; i++ {
		envManyMsg.seedMessage(model.Message{ID: fmt.Sprintf("mm-%d", i), ConversationID: "c", Role: "user", Content: "常勇多", CreatedAt: envManyMsg.now.Add(time.Duration(i) * time.Second)})
	}
	res = personTestExecBuild(envManyMsg.newBuildState(seed, buildTierNormal, 20, nil), "search_messages", map[string]any{"keyword": "常勇"})
	if err := json.Unmarshal(res.Data, &msgOut); err != nil || len(msgOut.Items) != 20 || !msgOut.Truncated {
		t.Fatalf("search_messages many wrong: len=%d truncated=%v err=%v", len(msgOut.Items), msgOut.Truncated, err)
	}
	envErrMsg := newPersonTestEnv(t)
	envErrMsg.db.Migrator().DropTable(&model.Message{})
	if res := personTestExecBuild(envErrMsg.newBuildState(seed, buildTierNormal, 20, nil), "search_messages", map[string]any{"keyword": "常勇"}); res.Success || !strings.Contains(res.Error, "检索消息失败") {
		t.Fatalf("search_messages db error wrong: %+v", res)
	}
}

func TestPersonBuild_LoadSource(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedConversation("c1", false)
	env.seedConversation("eph", true)
	orig := "常勇原话纠正版"
	msg := env.seedMessage(model.Message{ID: "msg1", ConversationID: "c1", Role: "user", Content: "常勇原话", OriginalContent: &orig, CreatedAt: env.now})
	env.seedMessage(model.Message{ID: "msg-asst", ConversationID: "c1", Role: "assistant", Content: "常勇回复", CreatedAt: env.now})
	env.seedMessage(model.Message{ID: "msg-eph", ConversationID: "eph", Role: "user", Content: "常勇无痕", CreatedAt: env.now})
	env.seedMessage(model.Message{ID: "msg-u2", ConversationID: "c1", UserID: "u2", Role: "user", Content: "常勇别人", CreatedAt: env.now})
	evID := "ev1"
	mem := env.seedMemory(model.UserMemory{ID: "mem1", MemoryValue: "常勇爱跑步", EventID: &evID, SourceConvID: personTestStrPtr("c1"), CreatedAt: env.now})
	env.seedMemory(model.UserMemory{ID: "mem-eph", MemoryValue: "常勇无痕记忆", SourceConvID: personTestStrPtr("eph")})
	pf := env.seedProfileFact(model.UserProfileFact{ID: "pf1", Field: "重要关系", Value: "常勇：弟弟", CreatedAt: env.now})
	seed := service.BuildSeed{Name: "常勇"}
	st := env.newBuildState(seed, buildTierNormal, 20, nil)

	// message success + cache.
	text, meta, err := st.loadSource(context.Background(), model.PersonSourceMessage, msg.ID)
	if err != nil || text != orig || meta["said_at"].(time.Time).IsZero() {
		t.Fatalf("load message source wrong: %q meta=%+v err=%v", text, meta, err)
	}
	env.db.Model(&model.Message{}).Where("id = ?", msg.ID).Update("original_content", "改过")
	text, _, err = st.loadSource(context.Background(), model.PersonSourceMessage, msg.ID)
	if err != nil || text != orig {
		t.Fatalf("source cache should return cached text: %q err=%v", text, err)
	}
	// message errors.
	if _, _, err := st.loadSource(context.Background(), model.PersonSourceMessage, "ghost"); err == nil || !strings.Contains(err.Error(), "消息不存在") {
		t.Fatalf("missing message error: %v", err)
	}
	if _, _, err := st.loadSource(context.Background(), model.PersonSourceMessage, "msg-asst"); err == nil || !strings.Contains(err.Error(), "必须是用户消息") {
		t.Fatalf("assistant message error: %v", err)
	}
	if _, _, err := st.loadSource(context.Background(), model.PersonSourceMessage, "msg-eph"); err == nil || !strings.Contains(err.Error(), "无痕会话") {
		t.Fatalf("ephemeral message error: %v", err)
	}
	if _, _, err := st.loadSource(context.Background(), model.PersonSourceMessage, "msg-u2"); err == nil || !strings.Contains(err.Error(), "消息不存在") {
		t.Fatalf("other user message must be not found: %v", err)
	}
	// memory success + meta.
	text, meta, err = st.loadSource(context.Background(), model.PersonSourceMemory, mem.ID)
	if err != nil || text != "常勇爱跑步" {
		t.Fatalf("load memory source wrong: %q err=%v", text, err)
	}
	if meta["memory_id"] != mem.ID || meta["event_id"].(*string) == nil || *meta["event_id"].(*string) != evID || meta["said_at"].(time.Time).IsZero() {
		t.Errorf("memory source meta wrong: %+v", meta)
	}
	// memory nil SourceConvID skips ephemeral check.
	plainMem := env.seedMemory(model.UserMemory{ID: "mem-plain", MemoryValue: "普通记忆"})
	if text, _, err := st.loadSource(context.Background(), model.PersonSourceMemory, plainMem.ID); err != nil || text != "普通记忆" {
		t.Fatalf("plain memory source wrong: %q err=%v", text, err)
	}
	if _, _, err := st.loadSource(context.Background(), model.PersonSourceMemory, "mem-eph"); err == nil || !strings.Contains(err.Error(), "无痕会话记忆") {
		t.Fatalf("ephemeral memory error: %v", err)
	}
	if _, _, err := st.loadSource(context.Background(), model.PersonSourceMemory, "ghost"); err == nil || !strings.Contains(err.Error(), "记忆不存在") {
		t.Fatalf("missing memory error: %v", err)
	}
	// profile success; missing profile propagates repo not found error.
	text, meta, err = st.loadSource(context.Background(), model.PersonSourceProfile, pf.ID)
	if err != nil || text != "常勇：弟弟" || meta["said_at"].(time.Time).IsZero() {
		t.Fatalf("load profile source wrong: %q meta=%+v err=%v", text, meta, err)
	}
	if _, _, err := st.loadSource(context.Background(), model.PersonSourceProfile, "ghost"); err == nil || !strings.Contains(err.Error(), "读取画像事实失败") {
		t.Fatalf("missing profile error: %v", err)
	}
	if _, _, err := st.loadSource(context.Background(), "bogus", "x"); err == nil || !strings.Contains(err.Error(), "source_type 非法") {
		t.Fatalf("invalid source type error: %v", err)
	}

	// DB error branches.
	envMsgErr := newPersonTestEnv(t)
	envMsgErr.db.Migrator().DropTable(&model.Message{})
	if _, _, err := envMsgErr.newBuildState(seed, buildTierNormal, 20, nil).loadSource(context.Background(), model.PersonSourceMessage, "m"); err == nil || !strings.Contains(err.Error(), "读取消息失败") {
		t.Fatalf("message db error: %v", err)
	}
	envConvErr := newPersonTestEnv(t)
	envConvErr.seedMessage(model.Message{ID: "msg1", ConversationID: "c1", Role: "user", Content: "常勇"})
	envConvErr.db.Migrator().DropTable(&model.Conversation{})
	if _, _, err := envConvErr.newBuildState(seed, buildTierNormal, 20, nil).loadSource(context.Background(), model.PersonSourceMessage, "msg1"); err == nil || !strings.Contains(err.Error(), "检查会话无痕失败") {
		t.Fatalf("message conv check error: %v", err)
	}
	envMemErr := newPersonTestEnv(t)
	envMemErr.db.Migrator().DropTable(&model.UserMemory{})
	if _, _, err := envMemErr.newBuildState(seed, buildTierNormal, 20, nil).loadSource(context.Background(), model.PersonSourceMemory, "m"); err == nil || !strings.Contains(err.Error(), "读取记忆失败") {
		t.Fatalf("memory db error: %v", err)
	}
	envMemConvErr := newPersonTestEnv(t)
	envMemConvErr.seedMemory(model.UserMemory{ID: "mem1", MemoryValue: "常勇", SourceConvID: personTestStrPtr("c1")})
	envMemConvErr.db.Migrator().DropTable(&model.Conversation{})
	if _, _, err := envMemConvErr.newBuildState(seed, buildTierNormal, 20, nil).loadSource(context.Background(), model.PersonSourceMemory, "mem1"); err == nil || !strings.Contains(err.Error(), "检查记忆来源会话失败") {
		t.Fatalf("memory conv check error: %v", err)
	}
}

func TestPersonBuild_AddCandidateFact(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedConversation("c1", false)
	env.seedConversation("eph", true)
	msgAt := env.now.Add(-2 * time.Hour)
	msg := env.seedMessage(model.Message{ID: "msg1", ConversationID: "c1", Role: "user", Content: "常勇是我弟弟，常勇在西安工作，闲话第一句，闲话第二句", CreatedAt: msgAt})
	evID := "ev1"
	mem := env.seedMemory(model.UserMemory{ID: "mem1", MemoryValue: "常勇爱跑步", EventID: &evID, CreatedAt: env.now.Add(-time.Hour)})
	pf := env.seedProfileFact(model.UserProfileFact{ID: "pf1", Field: "重要关系", Value: "弟弟：常勇（阿勇）", CreatedAt: env.now.Add(-3 * time.Hour)})
	env.seedMessage(model.Message{ID: "eph-msg", ConversationID: "eph", Role: "user", Content: "常勇无痕"})
	seed := service.BuildSeed{Name: "常勇", Aliases: []string{"阿勇"}}
	st := env.newBuildState(seed, buildTierNormal, 20, nil)

	if res := personTestExecBuild(st, "add_candidate_fact", `{"quote":"x","bad":1}`); res.Success {
		t.Fatal("bad args must fail")
	}
	if res := personTestExecBuild(st, "add_candidate_fact", map[string]any{"quote": " ", "source_type": "message", "source_id": "msg1"}); res.Success || !strings.Contains(res.Error, "必填") {
		t.Fatalf("empty quote must fail: %+v", res)
	}
	if res := personTestExecBuild(st, "add_candidate_fact", map[string]any{"quote": "常勇", "source_type": "message", "source_id": " "}); res.Success || !strings.Contains(res.Error, "必填") {
		t.Fatalf("empty source id must fail: %+v", res)
	}
	longQuote := strings.Repeat("字", service.PersonQuoteMaxRunes+1)
	if res := personTestExecBuild(st, "add_candidate_fact", map[string]any{"quote": longQuote, "source_type": "message", "source_id": "msg1"}); res.Success || !strings.Contains(res.Error, "quote 不超过") {
		t.Fatalf("too-long quote must fail: %+v", res)
	}
	if res := personTestExecBuild(st, "add_candidate_fact", map[string]any{"quote": "常勇", "source_type": "bogus", "source_id": "x"}); res.Success || !strings.Contains(res.Error, "source_type 非法") {
		t.Fatalf("bad source type must fail: %+v", res)
	}
	if res := personTestExecBuild(st, "add_candidate_fact", map[string]any{"quote": "常勇", "source_type": "message", "source_id": "eph-msg"}); res.Success || !strings.Contains(res.Error, "无痕") {
		t.Fatalf("ephemeral source must fail: %+v", res)
	}
	if res := personTestExecBuild(st, "add_candidate_fact", map[string]any{"quote": "改写的一句", "source_type": "message", "source_id": "msg1"}); res.Success || !strings.Contains(res.Error, "连续子串") {
		t.Fatalf("non-substring quote must fail: %+v", res)
	}

	// quote without seed identity -> needs_review.
	res := personTestExecBuild(st, "add_candidate_fact", map[string]any{
		"quote": "闲话第一句", "source_type": "message", "source_id": msg.ID,
	})
	out := personTestResultMap(t, res)
	if out["status"] != "needs_review" || out["accepted"] != false {
		t.Fatalf("unknown-identity quote should be needs_review: %+v", out)
	}
	if len(st.res.NeedsReview) != 1 || st.res.NeedsReview[0].Kind != "fact" || st.res.NeedsReview[0].Text != "闲话第一句" {
		t.Fatalf("needs_review record wrong: %+v", st.res.NeedsReview)
	}

	// duplicate + accepted with message metadata.
	res = personTestExecBuild(st, "add_candidate_fact", map[string]any{
		"quote": "常勇是我弟弟", "source_type": "message", "source_id": msg.ID, "topic": " 家庭 ",
	})
	out = personTestResultMap(t, res)
	if out["status"] != "accepted" || out["accepted"] != true || out["source_type"] != "message" || out["source_id"] != msg.ID {
		t.Fatalf("accepted fact result wrong: %+v", out)
	}
	accepted := st.res.AcceptedFacts[0]
	if accepted.Quote != "常勇是我弟弟" || accepted.Topic != "家庭" || accepted.SourceType != "message" ||
		accepted.SourceID != msg.ID || !accepted.SaidAt.Equal(msgAt) || accepted.MemoryID != nil || accepted.EventID != nil {
		t.Fatalf("accepted fact fields wrong: %+v", accepted)
	}
	dup := personTestResultMap(t, personTestExecBuild(st, "add_candidate_fact", map[string]any{
		"quote": "常勇是我弟弟", "source_type": "message", "source_id": msg.ID,
	}))
	if dup["status"] != "duplicate" || dup["accepted"] != false {
		t.Fatalf("duplicate result wrong: %+v", dup)
	}
	if st.accepted != 1 {
		t.Errorf("duplicate must not increment accepted: %d", st.accepted)
	}

	// memory source picks memory_id/event_id; explicit said_at/event_id override.
	res = personTestExecBuild(st, "add_candidate_fact", map[string]any{
		"quote": "常勇爱跑步", "source_type": "memory", "source_id": mem.ID,
		"said_at": "2026-01-02T03:04:05Z", "event_id": "explicit-ev",
	})
	out = personTestResultMap(t, res)
	if out["status"] != "accepted" {
		t.Fatalf("memory fact rejected: %+v", out)
	}
	mf := st.res.AcceptedFacts[1]
	if mf.MemoryID == nil || *mf.MemoryID != mem.ID || mf.EventID == nil || *mf.EventID != "explicit-ev" {
		t.Errorf("memory fact ids wrong: %+v", mf)
	}
	if mf.SourceConvID != nil {
		t.Errorf("memory without source_conv_id should keep nil: %+v", mf.SourceConvID)
	}
	if !mf.SaidAt.Equal(time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)) {
		t.Errorf("explicit said_at should override: %v", mf.SaidAt)
	}
	// invalid explicit said_at falls back to source time; event_id from memory meta kept when omitted.
	stNoOverride := env.newBuildState(seed, buildTierNormal, 20, nil)
	res = personTestExecBuild(stNoOverride, "add_candidate_fact", map[string]any{
		"quote": "常勇爱跑步", "source_type": "memory", "source_id": mem.ID, "said_at": "bad-time",
	})
	out = personTestResultMap(t, res)
	_ = out
	mf2 := stNoOverride.res.AcceptedFacts[0]
	if !mf2.SaidAt.Equal(env.now.Add(-time.Hour)) || mf2.EventID == nil || *mf2.EventID != evID {
		t.Errorf("memory meta fallback wrong: %+v", mf2)
	}
	// memory with source conversation carries source_conv_id into the fact.
	convID := "c1"
	memConv := env.seedMemory(model.UserMemory{ID: "mem2", MemoryValue: "常勇在西安工作", SourceConvID: &convID, CreatedAt: env.now.Add(-30 * time.Minute)})
	stConv := env.newBuildState(seed, buildTierNormal, 20, nil)
	res = personTestExecBuild(stConv, "add_candidate_fact", map[string]any{
		"quote": "常勇在西安工作", "source_type": "memory", "source_id": memConv.ID,
	})
	if out = personTestResultMap(t, res); out["status"] != "accepted" {
		t.Fatalf("memory conv fact rejected: %+v", out)
	}
	mfConv := stConv.res.AcceptedFacts[0]
	if mfConv.SourceConvID == nil || *mfConv.SourceConvID != convID || mfConv.MemoryID == nil || *mfConv.MemoryID != memConv.ID {
		t.Errorf("memory fact should carry source_conv_id: %+v", mfConv)
	}
	// profile source.
	res = personTestExecBuild(st, "add_candidate_fact", map[string]any{
		"quote": "弟弟：常勇（阿勇）", "source_type": "profile", "source_id": pf.ID,
	})
	out = personTestResultMap(t, res)
	if out["status"] != "accepted" {
		t.Fatalf("profile fact rejected: %+v", out)
	}
	profFact := st.res.AcceptedFacts[2]
	if profFact.SourceType != model.PersonSourceProfile || profFact.MemoryID != nil || profFact.EventID != nil || profFact.SourceConvID != nil {
		t.Errorf("profile fact fields wrong: %+v", profFact)
	}

	// accepted cap reached.
	envCap := newPersonTestEnv(t)
	envCap.seedMessage(model.Message{ID: "msg1", ConversationID: "c1", Role: "user", Content: "常勇是我弟弟，常勇在西安工作"})
	stCap := envCap.newBuildState(seed, buildTierNormal, 1, nil)
	if out := personTestResultMap(t, personTestExecBuild(stCap, "add_candidate_fact", map[string]any{"quote": "常勇是我弟弟", "source_type": "message", "source_id": "msg1"})); out["status"] != "accepted" {
		t.Fatalf("first accepted wrong: %+v", out)
	}
	out = personTestResultMap(t, personTestExecBuild(stCap, "add_candidate_fact", map[string]any{"quote": "常勇在西安工作", "source_type": "message", "source_id": "msg1"}))
	if out["status"] != "rejected" || !strings.Contains(out["reason"].(string), "已达分档上限") || !stCap.res.HitLimit {
		t.Fatalf("accepted cap rejection wrong: %+v hit=%v", out, stCap.res.HitLimit)
	}

	// needs_review cap 20 -> 21st rejected.
	envNR := newPersonTestEnv(t)
	var sentences []string
	for i := 0; i < 21; i++ {
		sentences = append(sentences, fmt.Sprintf("普通内容编号%02d", i))
	}
	envNR.seedMessage(model.Message{ID: "msg-nr", ConversationID: "c1", Role: "user", Content: strings.Join(sentences, "，")})
	stNR := envNR.newBuildState(seed, buildTierNormal, 100, nil)
	for i := 0; i < 20; i++ {
		out := personTestResultMap(t, personTestExecBuild(stNR, "add_candidate_fact", map[string]any{
			"quote": sentences[i], "source_type": "message", "source_id": "msg-nr",
		}))
		if out["status"] != "needs_review" {
			t.Fatalf("needs_review[%d] wrong: %+v", i, out)
		}
	}
	out = personTestResultMap(t, personTestExecBuild(stNR, "add_candidate_fact", map[string]any{
		"quote": sentences[20], "source_type": "message", "source_id": "msg-nr",
	}))
	if out["status"] != "rejected" || !strings.Contains(out["reason"].(string), "needs_review 已达上限") {
		t.Fatalf("needs_review cap rejection wrong: %+v", out)
	}
	if len(stNR.res.NeedsReview) != buildNeedsReviewCap {
		t.Errorf("needs_review cap wrong: %d", len(stNR.res.NeedsReview))
	}
}

func TestPersonBuild_AddCandidateAlias(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedConversation("c1", false)
	env.seedConversation("eph", true)
	env.seedMessage(model.Message{ID: "msg1", ConversationID: "c1", Role: "user", Content: "常勇是我弟弟，以后叫他勇哥"})
	env.seedMessage(model.Message{ID: "msg2", ConversationID: "c1", Role: "user", Content: "勇哥今天来了"})
	env.seedMessage(model.Message{ID: "msg3", ConversationID: "c1", Role: "user", Content: "常勇和小乐一起吃饭"})
	env.seedMessage(model.Message{ID: "msg4", ConversationID: "c1", Role: "user", Content: "常勇来了"})
	env.seedMessage(model.Message{ID: "msg5", ConversationID: "c1", Role: "user", Content: "勇哥和小勇来了"})
	env.seedMessage(model.Message{ID: "msg-eph", ConversationID: "eph", Role: "user", Content: "常勇叫小勇"})
	env.seedPerson(model.Person{ID: "p-le", Name: "乐乐", Aliases: `["小乐"]`})
	seed := service.BuildSeed{Name: "常勇", Aliases: []string{"阿勇"}}
	st := env.newBuildState(seed, buildTierNormal, 20, nil)

	if res := personTestExecBuild(st, "add_candidate_alias", `{"alias":"x","bad":1}`); res.Success {
		t.Fatal("bad args must fail")
	}
	if res := personTestExecBuild(st, "add_candidate_alias", map[string]any{"alias": " ", "source_type": "message", "source_id": "msg1"}); res.Success || !strings.Contains(res.Error, "必填") {
		t.Fatalf("empty alias must fail: %+v", res)
	}
	if res := personTestExecBuild(st, "add_candidate_alias", map[string]any{"alias": "勇哥", "source_type": "memory", "source_id": "msg1"}); res.Success || !strings.Contains(res.Error, "只允许来自用户消息原文") {
		t.Fatalf("non-message alias must fail: %+v", res)
	}
	// invalid alias -> needs_review (success result with status + recorded in report).
	out := personTestResultMap(t, personTestExecBuild(st, "add_candidate_alias", map[string]any{"alias": "哥哥", "source_type": "message", "source_id": "msg1"}))
	if out["status"] != "needs_review" || out["accepted"] != false {
		t.Fatalf("invalid alias should be needs_review: %+v", out)
	}
	if len(st.res.NeedsReview) == 0 || st.res.NeedsReview[len(st.res.NeedsReview)-1].Kind != "alias" ||
		st.res.NeedsReview[len(st.res.NeedsReview)-1].Text != "哥哥" {
		t.Fatalf("invalid alias must be recorded in NeedsReview: %+v", st.res.NeedsReview)
	}
	if res := personTestExecBuild(st, "add_candidate_alias", map[string]any{"alias": "勇哥", "source_type": "message", "source_id": "msg-eph"}); res.Success || !strings.Contains(res.Error, "无痕") {
		t.Fatalf("ephemeral alias source must fail: %+v", res)
	}
	if res := personTestExecBuild(st, "add_candidate_alias", map[string]any{"alias": "小勇", "source_type": "message", "source_id": "msg1"}); res.Success || !strings.Contains(res.Error, "连续子串") {
		t.Fatalf("alias not substring must fail: %+v", res)
	}
	// cooccur false -> needs_review.
	out = personTestResultMap(t, personTestExecBuild(st, "add_candidate_alias", map[string]any{"alias": "勇哥", "source_type": "message", "source_id": "msg2"}))
	if out["status"] != "needs_review" || out["accepted"] != false {
		t.Fatalf("no cooccur should be needs_review: %+v", out)
	}
	// conflict with existing card alias -> needs_review.
	out = personTestResultMap(t, personTestExecBuild(st, "add_candidate_alias", map[string]any{"alias": "小乐", "source_type": "message", "source_id": "msg3"}))
	if out["status"] != "needs_review" || out["accepted"] != false {
		t.Fatalf("conflict alias result wrong: %+v", out)
	}
	if last := st.res.NeedsReview[len(st.res.NeedsReview)-1]; !strings.Contains(last.Reason, "与已有卡 p-le 别名冲突") {
		t.Errorf("conflict alias needs_review reason wrong: %+v", last)
	}
	// accepted + duplicate.
	out = personTestResultMap(t, personTestExecBuild(st, "add_candidate_alias", map[string]any{"alias": "勇哥", "source_type": "message", "source_id": "msg1"}))
	if out["status"] != "accepted" || out["accepted"] != true {
		t.Fatalf("accepted alias result wrong: %+v", out)
	}
	if len(st.res.AcceptedAliases) != 1 || st.res.AcceptedAliases[0].Alias != "勇哥" || st.res.AcceptedAliases[0].SourceID != "msg1" {
		t.Fatalf("accepted alias record wrong: %+v", st.res.AcceptedAliases)
	}
	if !st.knownAliases[service.NormalizePersonText("勇哥")] {
		t.Error("accepted alias should be added to knownAliases")
	}
	out = personTestResultMap(t, personTestExecBuild(st, "add_candidate_alias", map[string]any{"alias": "勇哥", "source_type": "message", "source_id": "msg1"}))
	if out["status"] != "duplicate" || out["accepted"] != false {
		t.Fatalf("duplicate alias result wrong: %+v", out)
	}
	// cooccur via knownAliases from previously accepted alias (no seed name in msg5).
	out = personTestResultMap(t, personTestExecBuild(st, "add_candidate_alias", map[string]any{"alias": "小勇", "source_type": "message", "source_id": "msg5"}))
	if out["status"] != "accepted" || out["accepted"] != true {
		t.Fatalf("known alias cooccur should accept: %+v", out)
	}

	// cooccur via seed alias (msg4 has 阿勇? create message with 阿勇) -> accepted.
	envSeedAlias := newPersonTestEnv(t)
	envSeedAlias.seedConversation("c1", false)
	envSeedAlias.seedMessage(model.Message{ID: "msg-alias", ConversationID: "c1", Role: "user", Content: "阿勇说以后叫他勇哥"})
	stAlias := envSeedAlias.newBuildState(seed, buildTierNormal, 20, nil)
	out = personTestResultMap(t, personTestExecBuild(stAlias, "add_candidate_alias", map[string]any{"alias": "勇哥", "source_type": "message", "source_id": "msg-alias"}))
	if out["status"] != "accepted" {
		t.Fatalf("seed alias cooccur should accept: %+v", out)
	}

	// needs_review cap branches: cooccur false and conflict.
	envCap := newPersonTestEnv(t)
	envCap.seedConversation("c1", false)
	envCap.seedMessage(model.Message{ID: "msg-nc", ConversationID: "c1", Role: "user", Content: "勇哥来了"})
	envCap.seedMessage(model.Message{ID: "msg-cf", ConversationID: "c1", Role: "user", Content: "常勇和小乐"})
	envCap.seedPerson(model.Person{ID: "p-le", Name: "乐乐", Aliases: `["小乐"]`})
	stCap := envCap.newBuildState(seed, buildTierNormal, 20, nil)
	for i := 0; i < buildNeedsReviewCap; i++ {
		stCap.res.NeedsReview = append(stCap.res.NeedsReview, BuildNeedsItem{Kind: "alias", Text: fmt.Sprint(i), Reason: "fill"})
	}
	out = personTestResultMap(t, personTestExecBuild(stCap, "add_candidate_alias", map[string]any{"alias": "勇哥", "source_type": "message", "source_id": "msg-nc"}))
	if out["status"] != "rejected" || !strings.Contains(out["reason"].(string), "needs_review 已达上限") {
		t.Fatalf("alias cooccur cap rejection wrong: %+v", out)
	}
	out = personTestResultMap(t, personTestExecBuild(stCap, "add_candidate_alias", map[string]any{"alias": "小乐", "source_type": "message", "source_id": "msg-cf"}))
	if out["status"] != "rejected" || !strings.Contains(out["reason"].(string), "needs_review 已达上限") {
		t.Fatalf("alias conflict cap rejection wrong: %+v", out)
	}

	// people list error -> tool error.
	envErr := newPersonTestEnv(t)
	envErr.seedConversation("c1", false)
	envErr.seedMessage(model.Message{ID: "msg1", ConversationID: "c1", Role: "user", Content: "常勇说叫他勇哥"})
	envErr.db.Migrator().DropTable(&model.Person{})
	if res := personTestExecBuild(envErr.newBuildState(seed, buildTierNormal, 20, nil), "add_candidate_alias", map[string]any{"alias": "勇哥", "source_type": "message", "source_id": "msg1"}); res.Success || !strings.Contains(res.Error, "检查已有卡别名冲突失败") {
		t.Fatalf("alias people list error wrong: %+v", res)
	}
}

func TestPersonBuild_EnrichAndSummarize(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedConversation("c1", false)
	msgAt := env.now.Add(-time.Hour)
	msg := env.seedMessage(model.Message{ID: "msg1", ConversationID: "c1", Role: "user", Content: "常勇是我弟弟，也可以叫他勇哥", CreatedAt: msgAt})
	seed := service.BuildSeed{Name: "常勇", Aliases: []string{"阿勇"}, Relation: "弟弟", Circle: "家人", IsCore: true, SourceFactIDs: []string{"f1"}}

	// light enrich: one assistant response with 3 tool calls, then final text.
	toolCalls := []llm.ToolCall{
		personTestToolCall("c1", "build__search_messages", `{"keyword":"常勇"}`),
		personTestToolCall("c2", "build__add_candidate_fact", fmt.Sprintf(`{"quote":"常勇是我弟弟","source_type":"message","source_id":%q,"topic":"家庭"}`, msg.ID)),
		personTestToolCall("c3", "build__add_candidate_alias", fmt.Sprintf(`{"alias":"勇哥","source_type":"message","source_id":%q}`, msg.ID)),
	}
	fake := &personTestFakeLLM{script: []llm.Message{
		{ToolCalls: toolCalls},
		{Content: "完成"},
	}}
	builder := env.newBuilder(config.DefaultPersonConfig(), fake)
	res, err := builder.Enrich(context.Background(), "u1", seed, buildTierLight, 5)
	if err != nil {
		t.Fatalf("Enrich: %v", err)
	}
	if res.Seed.Name != "常勇" || res.Tier != buildTierLight || res.PrescanHits != 5 || res.Rounds != 2 {
		t.Fatalf("enrich result meta wrong: %+v", res)
	}
	if len(res.AcceptedFacts) != 1 || res.AcceptedFacts[0].Quote != "常勇是我弟弟" || res.AcceptedFacts[0].Topic != "家庭" || !res.AcceptedFacts[0].SaidAt.Equal(msgAt) {
		t.Fatalf("enrich accepted facts wrong: %+v", res.AcceptedFacts)
	}
	if len(res.AcceptedAliases) != 1 || res.AcceptedAliases[0].Alias != "勇哥" {
		t.Fatalf("enrich accepted aliases wrong: %+v", res.AcceptedAliases)
	}
	if fake.reqs[0].SystemPrompt != personBuildEnrichSystemPrompt {
		t.Error("enrich system prompt wrong")
	}
	in := fake.reqs[0].Messages[0].Content
	if !strings.Contains(in, `tier="light"`) || !strings.Contains(in, `accepted_cap=20`) || !strings.Contains(in, `rounds=2`) || !strings.Contains(in, `prescan_hits=5`) {
		t.Errorf("enrich input wrong: %s", in)
	}
	if len(fake.reqs[0].Tools) != 1 || fake.reqs[0].Tools[0].Name != "build" {
		t.Errorf("enrich tools wrong: %+v", fake.reqs[0].Tools)
	}
	sc, ok := llmcost.ScenarioFromContext(fake.ctxs[0])
	if !ok || sc.SubCategory != llmcost.SubPersonBuild || sc.RefID != "phase_b" {
		t.Errorf("enrich scenario wrong: %+v ok=%v", sc, ok)
	}

	// normal & heavy tiers: caps/rounds in input and loop switching.
	for _, tc := range []struct {
		tier       string
		wantRounds string
		wantCap    string
	}{
		{buildTierNormal, "rounds=6", "accepted_cap=20"},
		{buildTierHeavy, "rounds=12", "accepted_cap=60"},
	} {
		f := &personTestFakeLLM{script: []llm.Message{{Content: "done"}}}
		r, err := env.newBuilder(config.DefaultPersonConfig(), f).Enrich(context.Background(), "u1", seed, tc.tier, 1)
		if err != nil || r.Rounds != 1 || r.Tier != tc.tier {
			t.Fatalf("enrich %s wrong: %+v err=%v", tc.tier, r, err)
		}
		in := f.reqs[0].Messages[0].Content
		if !strings.Contains(in, tc.wantRounds) || !strings.Contains(in, tc.wantCap) {
			t.Errorf("enrich %s input missing %s/%s: %s", tc.tier, tc.wantRounds, tc.wantCap, in)
		}
	}
	// LLM error.
	fErr := &personTestFakeLLM{errs: map[int]error{0: errors.New("llm down")}}
	if _, err := env.newBuilder(config.DefaultPersonConfig(), fErr).Enrich(context.Background(), "u1", seed, buildTierLight, 0); err == nil || !strings.Contains(err.Error(), "enrich loop") {
		t.Fatalf("enrich llm error wrong: %v", err)
	}

	// ---- Summarize ----
	activeAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	req := BuildSummaryRequest{
		Name: "常勇", Aliases: []string{"阿勇"}, Circle: "家人", Relation: "弟弟", IsCore: true,
		CurrentSummary: "旧摘要",
		Facts: []model.PersonFact{
			{Quote: "常勇是我弟弟", Topic: "家庭", SaidAt: activeAt, Status: model.PersonFactStatusActive},
			{Quote: "旧事实", Topic: "家庭", SaidAt: activeAt, Status: model.PersonFactStatusReplaced},
		},
		ChangedNotes: []string{"build 更新"},
	}
	sumFake := &personTestFakeLLM{script: []llm.Message{{Content: " 常勇是用户的弟弟。 "}}}
	sumB := env.newBuilder(config.DefaultPersonConfig(), sumFake)
	out, err := sumB.Summarize(context.Background(), "u1", req)
	if err != nil || out != "常勇是用户的弟弟。" {
		t.Fatalf("Summarize wrong: %q err=%v", out, err)
	}
	if sumFake.reqs[0].SystemPrompt != personSummaryTemplate {
		t.Error("Summarize must use normal summary template")
	}
	in = sumFake.reqs[0].Messages[0].Content
	if !strings.Contains(in, "常勇是我弟弟") || !strings.Contains(in, "旧摘要") || !strings.Contains(in, "build 更新") {
		t.Errorf("summarize input wrong: %s", in)
	}
	if sc, ok := llmcost.ScenarioFromContext(sumFake.ctxs[0]); !ok || sc.RefID != "phase_c" {
		t.Errorf("summarize scenario wrong: %+v ok=%v", sc, ok)
	}
	// empty output with only replaced facts + no relation is allowed (activeCount 0).
	emptyB := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{script: []llm.Message{{Content: ""}}})
	if out, err := emptyB.Summarize(context.Background(), "u1", BuildSummaryRequest{
		Name: "常勇", Facts: []model.PersonFact{{Quote: "旧", Status: model.PersonFactStatusReplaced}},
	}); err != nil || out != "" {
		t.Fatalf("empty summary with no active facts should pass: %q err=%v", out, err)
	}
	// empty output with active fact (status "") fails.
	emptyB2 := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{script: []llm.Message{{Content: ""}}})
	if _, err := emptyB2.Summarize(context.Background(), "u1", BuildSummaryRequest{
		Name: "常勇", Facts: []model.PersonFact{{Quote: "新"}},
	}); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("empty summary with active fact must fail: %v", err)
	}
	// too long fails.
	longB := env.newBuilder(config.PersonConfig{SummaryMaxRunes: 5}.Effective(), &personTestFakeLLM{script: []llm.Message{{Content: "一二三四五六"}}})
	if _, err := longB.Summarize(context.Background(), "u1", BuildSummaryRequest{Name: "常勇", Relation: "弟弟"}); err == nil || !strings.Contains(err.Error(), "too long") {
		t.Fatalf("long summary must fail: %v", err)
	}
	// LLM error fails.
	errB := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{errs: map[int]error{0: errors.New("down")}})
	if _, err := errB.Summarize(context.Background(), "u1", req); err == nil || !strings.Contains(err.Error(), "down") {
		t.Fatalf("summarize llm error must fail: %v", err)
	}
}

func TestPersonBuild_NormalizeBuildTopic(t *testing.T) {
	env := newPersonTestEnv(t)
	b := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{})
	// ensure seed topics with failing embedder -> empty embeddings.
	env.embedder.err = errors.New("embed down")
	if got := b.NormalizeBuildTopic(context.Background(), "u1", "家庭"); got != "家庭" {
		t.Fatalf("exact seed topic wrong: %q", got)
	}
	topics, err := env.topics.ListByUser(context.Background(), "u1")
	if err != nil || len(topics) != len(service.PersonTopicSeeds()) {
		t.Fatalf("seed topics should be ensured: %d err=%v", len(topics), err)
	}
	// embed error -> fallback raw truncated.
	longRaw := strings.Repeat("长", service.PersonTopicMaxRunes+5)
	if got := b.NormalizeBuildTopic(context.Background(), "u1", longRaw); got != string([]rune(longRaw)[:service.PersonTopicMaxRunes]) {
		t.Fatalf("embed failure fallback wrong: %q", got)
	}
	// empty raw -> 其它.
	if got := b.NormalizeBuildTopic(context.Background(), "u1", "  "); got != "其它" {
		t.Fatalf("empty topic should be 其它: %q", got)
	}
	// custom topic create + similarity merge.
	env.embedder.err = nil
	env.embedder.vec = []float64{0, 1}
	if got := b.NormalizeBuildTopic(context.Background(), "u1", "宠物"); got != "宠物" {
		t.Fatalf("custom topic create wrong: %q", got)
	}
	if got := b.NormalizeBuildTopic(context.Background(), "u1", "小动物"); got != "宠物" {
		t.Fatalf("similar topic should merge to 宠物: %q", got)
	}
	// exact match case-insensitive.
	env.embedder.vec = []float64{1, 0}
	if got := b.NormalizeBuildTopic(context.Background(), "u1", "PET"); got != "PET" {
		t.Fatalf("ASCII topic create wrong: %q", got)
	}
	if got := b.NormalizeBuildTopic(context.Background(), "u1", "pet"); got != "PET" {
		t.Fatalf("case-insensitive exact topic reuse wrong: %q", got)
	}
	// topics repo error -> fallback normalized raw.
	env.db.Migrator().DropTable(&model.PersonTopic{})
	if got := b.NormalizeBuildTopic(context.Background(), "u1", " 工作 "); got != "工作" {
		t.Fatalf("topic repo error fallback wrong: %q", got)
	}
}

func TestPersonBuild_SeedIssuesRetryHintAndCoverageRetry(t *testing.T) {
	// prompt contains the calibrated "every named person" rule.
	if !strings.Contains(personBuildSeedPrompt, "原文里每个有名字的人物都要拆成 seed") ||
		!strings.Contains(personBuildSeedPrompt, "第三方") ||
		!strings.Contains(personBuildSeedPrompt, "无名角色") {
		t.Error("seed prompt missing named-person coverage rule")
	}

	if !strings.Contains(personBuildSeedPrompt, "两类 seed 统一按关系语义判断 is_core") ||
		!strings.Contains(personBuildSeedPrompt, "语音识别错字") {
		t.Error("seed prompt missing core/alias rules")
	}
	if strings.Contains(personBuildSeedPrompt, "重要关系的 seed 固定 is_core=true") {
		t.Error("seed prompt still forces 重要关系 is_core=true")
	}
	if !strings.Contains(personBuildEnrichSystemPrompt, "语音识别错字") {
		t.Error("enrich prompt missing ASR alias rejection rule")
	}
	foundAliasTool := false
	for _, td := range buildToolDefs() {
		for _, fn := range td.Functions {
			if fn.Name == "add_candidate_alias" {
				foundAliasTool = true
				if !strings.Contains(fn.Description, "语音识别错字") {
					t.Errorf("add_candidate_alias description missing ASR rule: %s", fn.Description)
				}
			}
		}
	}
	if !foundAliasTool {
		t.Error("buildToolDefs missing add_candidate_alias")
	}

	// seedIssuesRetryHint includes fact ids and truncates after 12 issues.
	hint := seedIssuesRetryHint([]service.BuildSeedIssue{
		{Kind: "coverage_missing", FactID: "f1", Reason: `token "阿勇" 未匹配任何 seed`},
		{Kind: "coverage_missing", Reason: "no fact id"},
	})
	if !strings.Contains(hint, "上次输出未通过覆盖校验") || !strings.Contains(hint, `token "阿勇" 未匹配任何 seed (fact f1)`) ||
		!strings.Contains(hint, "no fact id") || !strings.Contains(hint, "请补齐所有具名人物") {
		t.Fatalf("retry hint wrong: %s", hint)
	}
	var many []service.BuildSeedIssue
	for i := 0; i < 15; i++ {
		fid := ""
		if i == 0 {
			fid = "fA"
		}
		many = append(many, service.BuildSeedIssue{Kind: "coverage_missing", FactID: fid, Reason: fmt.Sprintf("原因%02d", i)})
	}
	hintMany := seedIssuesRetryHint(many)
	if !strings.Contains(hintMany, "(fact fA)") || !strings.Contains(hintMany, "原因00") || !strings.Contains(hintMany, "原因11") {
		t.Errorf("retry hint lost first 12 issues/fact id: %s", hintMany)
	}
	if strings.Contains(hintMany, "原因12") || strings.Contains(hintMany, "原因14") {
		t.Errorf("retry hint should truncate after 12 issues: %s", hintMany)
	}
	if !strings.Contains(hintMany, "…等共 15 条") {
		t.Errorf("retry hint missing total count: %s", hintMany)
	}

	newEnv := func() *personTestEnv {
		env := newPersonTestEnv(t)
		env.seedProfileFact(model.UserProfileFact{ID: "f1", Field: "重要关系", Value: "常勇（阿勇）、林兰: 弟弟"})
		return env
	}

	// first coverage failure (missing 林兰) -> retry succeeds -> seeds/issues nil.
	envOK := newEnv()
	fakeOK := &personTestFakeLLM{script: []llm.Message{
		{Content: `{"seeds":[{"name":"常勇","source_fact_ids":["f1"]}]}`},
		{Content: `{"seeds":[{"name":"常勇","aliases":["阿勇"],"is_core":true,"source_fact_ids":["f1"]},{"name":"林兰","source_fact_ids":["f1"]}]}`},
	}}
	seeds, rows, issues, err := envOK.newBuilder(config.DefaultPersonConfig(), fakeOK).ExtractSeeds(context.Background(), "u1")
	if err != nil || len(issues) != 0 || len(rows) != 1 || len(seeds) != 2 || len(seeds[0].Aliases) != 1 || seeds[0].Aliases[0] != "阿勇" || !seeds[0].IsCore {
		t.Fatalf("coverage retry success wrong: seeds=%+v issues=%+v err=%v", seeds, issues, err)
	}
	if fakeOK.calls != 2 {
		t.Fatalf("coverage retry should call LLM twice, got %d", fakeOK.calls)
	}
	if strings.Contains(fakeOK.reqs[0].Messages[0].Content, "上次输出未通过覆盖校验") {
		t.Error("first attempt must not carry coverage retry hint")
	}
	retryInput := fakeOK.reqs[1].Messages[0].Content
	if !strings.Contains(retryInput, "上次输出未通过覆盖校验") || !strings.Contains(retryInput, "(fact f1)") {
		t.Errorf("coverage retry input missing hint: %s", retryInput)
	}

	// first failure -> retry still fails -> all issues unresolved with prefix.
	envStill := newEnv()
	fakeStill := &personTestFakeLLM{script: []llm.Message{
		{Content: `{"seeds":[{"name":"常勇","source_fact_ids":["f1"]}]}`},
		{Content: `{"seeds":[{"name":"常勇","source_fact_ids":["f1"]}]}`},
	}}
	seeds, _, issues, err = envStill.newBuilder(config.DefaultPersonConfig(), fakeStill).ExtractSeeds(context.Background(), "u1")
	if err != nil || len(seeds) != 1 || len(issues) == 0 {
		t.Fatalf("coverage retry still failing wrong: seeds=%+v issues=%+v err=%v", seeds, issues, err)
	}
	for _, is := range issues {
		if is.Kind != "unresolved" || !strings.HasPrefix(is.Reason, "重试 1 次后仍未通过覆盖校验: ") {
			t.Errorf("unresolved rewrite wrong: %+v", is)
		}
	}
	if fakeStill.calls != 2 {
		t.Errorf("expected 2 LLM calls, got %d", fakeStill.calls)
	}

	// first failure -> retry returns schema-invalid output -> keep first issues, rewrite unresolved + prefix.
	envBad := newEnv()
	fakeBad := &personTestFakeLLM{script: []llm.Message{
		{Content: `{"seeds":[{"name":"常勇","source_fact_ids":["f1"]}]}`},
		{Content: "not json at all"},
	}}
	seeds, _, issues, err = envBad.newBuilder(config.DefaultPersonConfig(), fakeBad).ExtractSeeds(context.Background(), "u1")
	if err != nil || len(seeds) != 1 || len(issues) == 0 {
		t.Fatalf("coverage retry schema-invalid wrong: seeds=%+v issues=%+v err=%v", seeds, issues, err)
	}
	for _, is := range issues {
		if is.Kind != "unresolved" || !strings.HasPrefix(is.Reason, "重试 1 次后仍未通过覆盖校验: ") {
			t.Errorf("schema-invalid retry should keep prefixed unresolved issues: %+v", is)
		}
	}
	if fakeBad.calls != 2 || !strings.Contains(fakeBad.reqs[1].Messages[0].Content, "上次输出未通过覆盖校验") {
		t.Errorf("schema-invalid retry request wrong: calls=%d", fakeBad.calls)
	}
}

func TestPersonBuild_BudgetErrorsPropagate(t *testing.T) {
	ctx := context.Background()
	seedRow := model.UserProfileFact{ID: "bf1", Field: "重要关系", Value: "常勇（阿勇）: 弟弟", Status: model.FactStatusActive}

	// ExtractSeeds: first attempt budget exhaustion propagates immediately (no retry).
	env1 := newPersonTestEnv(t)
	env1.seedProfileFact(seedRow)
	fake1 := &personTestFakeLLM{errs: map[int]error{0: ErrBudgetExhausted}}
	if _, _, _, err := env1.newBuilder(config.DefaultPersonConfig(), fake1).ExtractSeeds(ctx, "u1"); !errors.Is(err, ErrBudgetExhausted) || fake1.calls != 1 {
		t.Fatalf("first attempt budget: err=%v calls=%d", err, fake1.calls)
	}

	// ExtractSeeds: retry attempt budget exhaustion propagates.
	env2 := newPersonTestEnv(t)
	env2.seedProfileFact(seedRow)
	fake2 := &personTestFakeLLM{errs: map[int]error{0: errors.New("first failed"), 1: ErrBudgetExhausted}}
	if _, _, _, err := env2.newBuilder(config.DefaultPersonConfig(), fake2).ExtractSeeds(ctx, "u1"); !errors.Is(err, ErrBudgetExhausted) || fake2.calls != 2 {
		t.Fatalf("retry attempt budget: err=%v calls=%d", err, fake2.calls)
	}

	// ExtractSeeds: coverage retry budget exhaustion propagates.
	env3 := newPersonTestEnv(t)
	env3.seedProfileFact(seedRow)
	fake3 := &personTestFakeLLM{script: []llm.Message{{Content: `{"seeds":[]}`}}, errs: map[int]error{1: ErrBudgetExhausted}}
	if _, _, _, err := env3.newBuilder(config.DefaultPersonConfig(), fake3).ExtractSeeds(ctx, "u1"); !errors.Is(err, ErrBudgetExhausted) || fake3.calls != 2 {
		t.Fatalf("coverage retry budget: err=%v calls=%d", err, fake3.calls)
	}

	// PlanUser create path: summary budget exhaustion propagates.
	env4 := newPersonTestEnv(t)
	fake4 := &personTestFakeLLM{errs: map[int]error{0: ErrBudgetExhausted}}
	seedNew := service.BuildSeed{Name: "常勇", Relation: "弟弟"}
	if _, _, err := env4.newBuilder(config.DefaultPersonConfig(), fake4).PlanUser(ctx, "u1", "profile-only", []service.BuildSeed{seedNew}, nil, nil); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("PlanUser create budget: err=%v", err)
	}

	// PlanUser existing card update path: summary budget exhaustion propagates.
	env5 := newPersonTestEnv(t)
	env5.seedPerson(model.Person{ID: "p-b", Name: "常勇", Aliases: "[]", Summary: "旧"})
	fake5 := &personTestFakeLLM{errs: map[int]error{0: ErrBudgetExhausted}}
	seedExisting := service.BuildSeed{Name: "常勇", Aliases: []string{"阿勇"}}
	if _, _, err := env5.newBuilder(config.DefaultPersonConfig(), fake5).PlanUser(ctx, "u1", "profile-only", []service.BuildSeed{seedExisting}, nil, nil); !errors.Is(err, ErrBudgetExhausted) {
		t.Fatalf("PlanUser existing budget: err=%v", err)
	}

	// ResolveBuildTopic DB error falls back to normalized raw word without pending.
	env6 := newPersonTestEnv(t)
	if err := env6.db.Migrator().DropTable(&model.PersonTopic{}); err != nil {
		t.Fatalf("drop person_topics: %v", err)
	}
	name, pending := env6.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).ResolveBuildTopic(ctx, "u1", "  自定义  ")
	if name != "自定义" || pending != nil {
		t.Fatalf("ResolveBuildTopic fallback = %q pending=%v", name, pending)
	}
}
