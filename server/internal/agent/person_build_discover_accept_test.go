package agent

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestPersonBuildDiscoverAccept_PlanAndWrite(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedPerson(model.Person{ID: "p-old", Name: "常勇", Aliases: `["阿勇"]`})
	day1 := env.now.Add(-24 * time.Hour)
	day2 := env.now.Add(-12 * time.Hour)
	regConv := "cReg"
	env.seedConversation(regConv, false)
	m1 := env.seedMemory(model.UserMemory{
		MemoryKey: "k1", ContentHash: "h1", Topic: "家人", CreatedAt: day1, SourceConvID: &regConv,
		MemoryValue: "任幸是CJ的姐姐常珍与姐夫任恒飞的女儿，是用户的外甥女。",
	})
	m2 := env.seedMemory(model.UserMemory{
		MemoryKey: "k2", ContentHash: "h2", Topic: "日常", CreatedAt: day2,
		MemoryValue: "周末小任幸来家里玩。",
	})
	candidates := []DiscoverCandidate{
		{
			Name: "任幸", Aliases: []string{"任幸宝宝", "小任幸", "任星"}, Relation: "用户的外甥女", IsCore: true,
			Class: "strong", MentionRows: 2,
			Evidence: []DiscoverEvidence{
				{MemoryID: m1.ID, Quote: "任幸是CJ的姐姐常珍与姐夫任恒飞的女儿，是用户的外甥女"},
				{MemoryID: m2.ID, Quote: "小任幸来家里玩"},
				{MemoryID: m1.ID, Quote: "这句不在原文里"},
				{MemoryID: "missing-memory", Quote: "不存在的记忆"},
			},
		},
		{Name: "弱候选", Class: "weak", Evidence: []DiscoverEvidence{{MemoryID: m1.ID, Quote: "任幸"}}},
		{Name: "常勇", Aliases: []string{"阿勇"}, Class: "strong", Evidence: []DiscoverEvidence{{MemoryID: m1.ID, Quote: "任幸"}}},
		{Name: "小任幸", Aliases: []string{"任幸宝宝"}, Class: "strong", Evidence: []DiscoverEvidence{{MemoryID: m2.ID, Quote: "周末小任幸来家里玩"}}},
		{Name: "无据者", Class: "strong", Evidence: []DiscoverEvidence{{MemoryID: m1.ID, Quote: "不存在的引文"}}},
	}
	fake := &personTestFakeLLM{script: []llm.Message{
		{Content: "任幸是用户妻子CJ的姐姐常珍与姐夫任恒飞的女儿，是用户的外甥女。"},
	}}
	b := env.newBuilder(config.DefaultPersonConfig(), fake)
	res, err := b.PlanDiscoverAccept(context.Background(), "u1", candidates)
	if err != nil {
		t.Fatalf("PlanDiscoverAccept: %v", err)
	}
	if len(res.Plans) != len(candidates) || len(res.Seeds) != len(candidates) {
		t.Fatalf("seeds/plans len = %d/%d, want %d", len(res.Seeds), len(res.Plans), len(candidates))
	}
	if fake.calls != 1 {
		t.Fatalf("LLM calls = %d, want 1 (summary only, skipped candidates must not call LLM)", fake.calls)
	}
	if !strings.Contains(fake.lastReq.Messages[0].Content, "任幸是CJ的姐姐常珍与姐夫任恒飞的女儿") {
		t.Errorf("summary input missing memory fact quote: %s", fake.lastReq.Messages[0].Content)
	}

	plan := res.Plans[0]
	if !plan.Create || plan.SkipReason != "" {
		t.Fatalf("first plan should create: %+v", plan)
	}
	if plan.Name != "任幸" || plan.Relation != "用户的外甥女" || !plan.IsCore {
		t.Errorf("plan identity fields wrong: %+v", plan)
	}
	if strings.Join(plan.Aliases, "|") != "任幸宝宝|小任幸" {
		t.Errorf("aliases should drop ASR variant 任星 and keep nicknames: %v", plan.Aliases)
	}
	if len(plan.Facts) != 2 {
		t.Fatalf("facts = %d, want 2 valid evidence rows: %+v", len(plan.Facts), plan.Facts)
	}
	for i, want := range []struct {
		quote  string
		topic  string
		saidAt time.Time
		memory string
	}{
		{"任幸是CJ的姐姐常珍与姐夫任恒飞的女儿，是用户的外甥女", "家人", day1, m1.ID},
		{"小任幸来家里玩", "日常", day2, m2.ID},
	} {
		f := plan.Facts[i]
		if f.Quote != want.quote || f.Topic != want.topic || !f.SaidAt.Equal(want.saidAt) ||
			f.SourceType != model.PersonSourceMemory || f.SourceID != want.memory ||
			f.MemoryID == nil || *f.MemoryID != want.memory {
			t.Errorf("fact[%d] wrong: %+v", i, f)
		}
		if i == 0 && (f.SourceConvID == nil || *f.SourceConvID != regConv) {
			t.Errorf("memory fact should carry source_conv_id: %+v", f)
		}
	}
	if !strings.Contains(plan.Summary, "任幸") {
		t.Errorf("summary = %q", plan.Summary)
	}
	if res.Plans[1].SkipReason == "" || !strings.Contains(res.Plans[1].SkipReason, "只接受 strong") {
		t.Errorf("weak candidate skip wrong: %+v", res.Plans[1])
	}
	if !strings.Contains(res.Plans[2].SkipReason, "已存在同名/别名或昵称相近的人物卡") {
		t.Errorf("existing candidate skip wrong: %+v", res.Plans[2])
	}
	if !strings.Contains(res.Plans[3].SkipReason, "本次接受的另一候选") {
		t.Errorf("batch alias conflict skip wrong: %+v", res.Plans[3])
	}
	if !strings.Contains(res.Plans[4].SkipReason, "证据复核失败") {
		t.Errorf("missing evidence skip wrong: %+v", res.Plans[4])
	}

	// 写库复用 WriteUser（mode=discover），并按 manifest 可回滚。
	writeRes, err := b.WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: "batch-discover", Mode: "discover",
		Seeds: res.Seeds, Plans: res.Plans, BackupDir: filepath.Join(t.TempDir(), "bk"),
	})
	if err != nil {
		t.Fatalf("WriteUser: %v", err)
	}
	if writeRes.Created != 1 || writeRes.Updated != 0 || len(writeRes.Skipped) != 4 {
		t.Fatalf("write result wrong: %+v", writeRes)
	}
	run, err := env.runs.FindByID(context.Background(), writeRes.RunID)
	if err != nil || run == nil || run.Mode != "discover" {
		t.Fatalf("run mode wrong: run=%+v err=%v", run, err)
	}
	all, err := env.people.ListAllActive(context.Background(), "u1")
	if err != nil {
		t.Fatalf("list active: %v", err)
	}
	var created *model.Person
	for i := range all {
		if all[i].Name == "任幸" {
			created = &all[i]
		}
	}
	if created == nil {
		t.Fatalf("accepted person not created: %+v", all)
	}
	if created.Relation != "用户的外甥女" || !created.IsCore || created.Aliases != `["任幸宝宝","小任幸"]` ||
		created.Summary != "任幸是用户妻子CJ的姐姐常珍与姐夫任恒飞的女儿，是用户的外甥女。" {
		t.Errorf("created person fields wrong: %+v", created)
	}
	facts, _, err := env.facts.ListActiveByCursor(context.Background(), "u1", created.ID, "", 50)
	if err != nil || len(facts) != 2 {
		t.Fatalf("created facts = %+v err=%v", facts, err)
	}
	for _, f := range facts {
		if f.SourceType != model.PersonSourceMemory || f.MemoryID == nil {
			t.Errorf("created fact source wrong: %+v", f)
		}
		if f.Quote == "任幸是CJ的姐姐常珍与姐夫任恒飞的女儿，是用户的外甥女" && (f.SourceConvID == nil || *f.SourceConvID != regConv) {
			t.Errorf("created memory fact missing source_conv_id: %+v", f)
		}
	}
	rr, err := b.RollbackRun(context.Background(), writeRes.RunID)
	if err != nil {
		t.Fatalf("RollbackRun: %v", err)
	}
	if rr.DeletedPeople != 1 || rr.DeletedFacts != 2 {
		t.Errorf("rollback deleted people/facts = %d/%d, want 1/2", rr.DeletedPeople, rr.DeletedFacts)
	}
}

func TestPersonBuildDiscoverAccept_ErrorAndEmptyPaths(t *testing.T) {
	env := newPersonTestEnv(t)
	empty, err := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PlanDiscoverAccept(context.Background(), "u1", nil)
	if err != nil || len(empty.Plans) != 0 || len(empty.Seeds) != 0 {
		t.Fatalf("empty candidates should succeed with empty result: %+v err=%v", empty, err)
	}

	mem := env.seedMemory(model.UserMemory{MemoryKey: "k", ContentHash: "h", MemoryValue: "常珍是CJ的姐姐。"})
	cand := DiscoverCandidate{Name: "常珍", Class: "strong", Relation: "CJ的姐姐", IsCore: true,
		Evidence: []DiscoverEvidence{{MemoryID: mem.ID, Quote: "常珍是CJ的姐姐"}}}

	// 已有卡别名 JSON 损坏：接受前校验 fail closed，不静默当空别名。
	envCorrupt := newPersonTestEnv(t)
	mCorrupt := envCorrupt.seedMemory(model.UserMemory{MemoryKey: "k", ContentHash: "h", MemoryValue: "常珍是CJ的姐姐。"})
	envCorrupt.seedPerson(model.Person{Name: "某卡", Aliases: `{bad`})
	badCand := DiscoverCandidate{Name: "常珍", Class: "strong", Evidence: []DiscoverEvidence{{MemoryID: mCorrupt.ID, Quote: "常珍是CJ的姐姐"}}}
	if _, err := envCorrupt.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PlanDiscoverAccept(context.Background(), "u1", []DiscoverCandidate{badCand}); err == nil || !strings.Contains(err.Error(), "decode active person") {
		t.Fatalf("corrupt active person aliases must error, got %v", err)
	}

	// 记忆查询失败向上传播。
	envQueryErr := newPersonTestEnv(t)
	mQuery := envQueryErr.seedMemory(model.UserMemory{MemoryKey: "k", ContentHash: "h", MemoryValue: "常珍是CJ的姐姐。"})
	if err := envQueryErr.db.Migrator().DropTable(&model.UserMemory{}); err != nil {
		t.Fatalf("drop memories: %v", err)
	}
	qCand := DiscoverCandidate{Name: "常珍", Class: "strong", Evidence: []DiscoverEvidence{{MemoryID: mQuery.ID, Quote: "常珍是CJ的姐姐"}}}
	if _, err := envQueryErr.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PlanDiscoverAccept(context.Background(), "u1", []DiscoverCandidate{qCand}); err == nil || !strings.Contains(err.Error(), "load discover evidence memories") {
		t.Fatalf("memory load error must propagate, got %v", err)
	}

	// 证据全失效 → 跳过该候选而非建空卡。
	missing := cand
	missing.Evidence = []DiscoverEvidence{{MemoryID: "gone", Quote: "常珍"}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PlanDiscoverAccept(context.Background(), "u1", []DiscoverCandidate{missing})
	if err != nil || len(res.Plans) != 1 || !strings.Contains(res.Plans[0].SkipReason, "证据复核失败") {
		t.Fatalf("missing evidence should skip: %+v err=%v", res, err)
	}

	// 摘要失败 → PlanUser 标记跳过并保留 facts 计划（不写库）。
	fakeFail := &personTestFakeLLM{errs: map[int]error{0: context.DeadlineExceeded}}
	res, err = env.newBuilder(config.DefaultPersonConfig(), fakeFail).PlanDiscoverAccept(context.Background(), "u1", []DiscoverCandidate{cand})
	if err != nil || len(res.Plans) != 1 || !strings.Contains(res.Plans[0].SkipReason, "摘要生成失败") {
		t.Fatalf("summary failure should skip: %+v err=%v", res, err)
	}
}

func TestPersonBuildDiscoverAccept_EphemeralSourceAndLimits(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedConversation("cEph", true)
	ephConv, regConv := "cEph", "cReg"
	env.seedConversation(regConv, false)
	ephMem := env.seedMemory(model.UserMemory{
		MemoryKey: "ke", ContentHash: "he", SourceConvID: &ephConv,
		MemoryValue: "无痕会话里提到秘密人物甲。",
	})
	regMem := env.seedMemory(model.UserMemory{
		MemoryKey: "kr", ContentHash: "hr", SourceConvID: &regConv,
		MemoryValue: "常珍是CJ的姐姐。",
	})
	candEph := DiscoverCandidate{Name: "秘密人物甲", Class: "strong",
		Evidence: []DiscoverEvidence{{MemoryID: ephMem.ID, Quote: "无痕会话里提到秘密人物甲"}}}
	fakeEph := &personTestFakeLLM{}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fakeEph).PlanDiscoverAccept(context.Background(), "u1", []DiscoverCandidate{candEph})
	if err != nil || len(res.Plans) != 1 || !strings.Contains(res.Plans[0].SkipReason, "证据复核失败") || fakeEph.calls != 0 {
		t.Fatalf("ephemeral memory must be skipped without LLM: %+v err=%v calls=%d", res, err, fakeEph.calls)
	}

	// relation 截断到 discoverRelationMaxRunes；旧报告无 is_core 默认 false。
	longRel := strings.Repeat("关", discoverRelationMaxRunes+10)
	cand := DiscoverCandidate{Name: "常珍", Class: "strong", Relation: longRel,
		Evidence: []DiscoverEvidence{{MemoryID: regMem.ID, Quote: "常珍是CJ的姐姐"}}}
	fake := &personTestFakeLLM{script: []llm.Message{{Content: "常珍是CJ的姐姐。"}}}
	res, err = env.newBuilder(config.DefaultPersonConfig(), fake).PlanDiscoverAccept(context.Background(), "u1", []DiscoverCandidate{cand})
	if err != nil || len(res.Plans) != 1 || !res.Plans[0].Create {
		t.Fatalf("valid accept plan failed: %+v err=%v", res, err)
	}
	if got := utf8.RuneCountInString(res.Plans[0].Relation); got != discoverRelationMaxRunes {
		t.Errorf("relation runes = %d, want truncated %d", got, discoverRelationMaxRunes)
	}
	if res.Plans[0].IsCore {
		t.Error("missing is_core must default false")
	}

	// 超长 quote（手工改报告）不写入。
	longQuote := strings.Repeat("长", service.PersonQuoteMaxRunes+10) + "常珍"
	longMem := env.seedMemory(model.UserMemory{MemoryKey: "kl", ContentHash: "hl", MemoryValue: longQuote})
	candLong := DiscoverCandidate{Name: "常珍", Class: "strong",
		Evidence: []DiscoverEvidence{{MemoryID: longMem.ID, Quote: longQuote}}}
	res, err = env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PlanDiscoverAccept(context.Background(), "u1", []DiscoverCandidate{candLong})
	if err != nil || len(res.Plans) != 1 || !strings.Contains(res.Plans[0].SkipReason, "证据复核失败") {
		t.Fatalf("oversized quote must be rejected: %+v err=%v", res, err)
	}

	// IsEphemeral 查询失败向上抛。
	envErr := newPersonTestEnv(t)
	envErr.seedConversation(regConv, false)
	mErr := envErr.seedMemory(model.UserMemory{MemoryKey: "k", ContentHash: "h", SourceConvID: &regConv, MemoryValue: "常珍是CJ的姐姐。"})
	if err := envErr.db.Migrator().DropTable(&model.Conversation{}); err != nil {
		t.Fatalf("drop conversations: %v", err)
	}
	candErr := DiscoverCandidate{Name: "常珍", Class: "strong", Evidence: []DiscoverEvidence{{MemoryID: mErr.ID, Quote: "常珍是CJ的姐姐"}}}
	if _, err := envErr.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PlanDiscoverAccept(context.Background(), "u1", []DiscoverCandidate{candErr}); err == nil || !strings.Contains(err.Error(), "check memory source conversation") {
		t.Fatalf("IsEphemeral error must propagate, got %v", err)
	}
}

func TestPersonBuildDiscoverAccept_ConflictOnlyCountsWritablePlan(t *testing.T) {
	env := newPersonTestEnv(t)
	m1 := env.seedMemory(model.UserMemory{MemoryKey: "k1", ContentHash: "h1", MemoryValue: "小任幸来家里玩。"})
	m2 := env.seedMemory(model.UserMemory{MemoryKey: "k2", ContentHash: "h2", MemoryValue: "任幸是姐姐的女儿。"})
	cands := []DiscoverCandidate{
		{Name: "小任幸", Aliases: []string{"任幸宝宝"}, Class: "strong", Relation: "小孩",
			Evidence: []DiscoverEvidence{{MemoryID: m1.ID, Quote: "小任幸来家里玩"}}},
		{Name: "任幸", Aliases: []string{"任幸宝宝"}, Class: "strong", Relation: "小孩",
			Evidence: []DiscoverEvidence{{MemoryID: m2.ID, Quote: "任幸是姐姐的女儿"}}},
	}
	// 第一个候选摘要失败 → 不占用批内冲突名额，第二个候选照常可写。
	fake := &personTestFakeLLM{script: []llm.Message{{Content: "unused"}, {Content: "任幸是家里的小孩。"}}, errs: map[int]error{0: errors.New("summary down")}}
	res, err := env.newBuilder(config.DefaultPersonConfig(), fake).PlanDiscoverAccept(context.Background(), "u1", cands)
	if err != nil || len(res.Plans) != 2 {
		t.Fatalf("PlanDiscoverAccept: %+v err=%v", res, err)
	}
	if !strings.Contains(res.Plans[0].SkipReason, "摘要生成失败") {
		t.Fatalf("first plan should fail summary: %+v", res.Plans[0])
	}
	if !res.Plans[1].Create || res.Plans[1].SkipReason != "" || res.Plans[1].Summary != "任幸是家里的小孩。" {
		t.Fatalf("second plan should not be blocked by failed first: %+v", res.Plans[1])
	}
}

func TestPersonBuildWrite_PlanUserDiscoverSkipsExistingWithoutLLM(t *testing.T) {
	env := newPersonTestEnv(t)
	existing := env.seedPerson(model.Person{Name: "常勇", Aliases: `["阿勇"]`})
	fake := &personTestFakeLLM{}
	facts := []BuildCandidateFact{{Quote: "常勇是弟弟", SourceType: model.PersonSourceMessage, SourceID: "m1"}}
	enrich := map[string]*BuildEnrichResult{
		service.NormalizePersonText("常勇"): {AcceptedFacts: facts},
	}
	plans, needs, err := env.newBuilder(config.DefaultPersonConfig(), fake).PlanUser(context.Background(), "u1", "discover",
		[]service.BuildSeed{{Name: "常勇", Relation: "弟弟"}}, nil, enrich)
	if err != nil || len(plans) != 1 || len(needs) != 1 {
		t.Fatalf("PlanUser discover existing: plans=%+v needs=%+v err=%v", plans, needs, err)
	}
	if plans[0].Create || !strings.Contains(plans[0].SkipReason, existing.Name) || !strings.Contains(plans[0].SkipReason, "不自动更新") {
		t.Fatalf("discover mode must skip existing without update plan: %+v", plans[0])
	}
	if fake.calls != 0 {
		t.Errorf("discover mode existing skip must not call summary LLM, calls=%d", fake.calls)
	}
}
