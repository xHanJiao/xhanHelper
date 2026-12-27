package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/gorm"

	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func personTestLoadManifest(t *testing.T, env *personTestEnv, runID string) service.PersonBuildManifest {
	t.Helper()
	run, err := env.runs.FindByID(context.Background(), runID)
	if err != nil || run == nil {
		t.Fatalf("load run %s: %+v err=%v", runID, run, err)
	}
	var m service.PersonBuildManifest
	if err := json.Unmarshal([]byte(run.ManifestJSON), &m); err != nil {
		t.Fatalf("parse manifest: %v (%s)", err, run.ManifestJSON)
	}
	return m
}

func personTestInsertRun(t *testing.T, env *personTestEnv, runID, batchID, userID, status string, m service.PersonBuildManifest) model.PersonBuildRun {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatalf("marshal manifest: %v", err)
	}
	run := model.PersonBuildRun{ID: runID, BatchID: batchID, UserID: userID, Mode: "enrich", Status: status, ManifestJSON: string(b)}
	if err := env.db.Create(&run).Error; err != nil {
		t.Fatalf("insert run: %v", err)
	}
	return run
}

func personTestHash(t *testing.T, table string, row any) string {
	t.Helper()
	h, err := service.CanonicalRowHash(table, row)
	if err != nil {
		t.Fatalf("canonical hash %s: %v", table, err)
	}
	return h
}

func TestPersonBuildWrite_FactRowAndMatchHelpers(t *testing.T) {
	env := newPersonTestEnv(t)
	long := strings.Repeat("长", service.PersonQuoteMaxRunes+10)
	at := env.now.Add(-time.Hour)
	rows := []model.UserProfileFact{
		{ID: "a", Value: "  常勇：弟弟  ", CreatedAt: at},
		{ID: "a", Value: "常勇：弟弟", CreatedAt: at}, // duplicate quote hash skipped
		{ID: "b", Value: long, CreatedAt: at},
		{ID: "c", Value: "   ", CreatedAt: at},
		{ID: "d", Value: "不在种子内", CreatedAt: at},
	}
	seed := service.BuildSeed{Name: "常勇", SourceFactIDs: []string{"a", "b", "c"}}
	facts := buildCandidateFactsFromRows(rows, seed)
	if len(facts) != 2 {
		t.Fatalf("buildCandidateFactsFromRows should keep 2 deduped facts, got %d: %+v", len(facts), facts)
	}
	if facts[0].Quote != "常勇：弟弟" || facts[0].SourceType != model.PersonSourceProfile || facts[0].SourceID != "a" ||
		!facts[0].SaidAt.Equal(at) || facts[0].Topic != "" {
		t.Errorf("first fact wrong: %+v", facts[0])
	}
	if len([]rune(facts[1].Quote)) != service.PersonQuoteMaxRunes || facts[1].SourceID != "b" {
		t.Errorf("long fact should truncate to max runes: len=%d src=%s", len([]rune(facts[1].Quote)), facts[1].SourceID)
	}

	// buildMatchExistingCards
	env.seedPerson(model.Person{ID: "p1", Name: "常勇", Aliases: `["阿勇"]`})
	env.seedPerson(model.Person{ID: "p2", Name: "乐乐"})
	env.seedPerson(model.Person{ID: "p3", Name: "常勇", Status: model.PersonStatusForgotten})
	env.seedPerson(model.Person{ID: "p4", Name: "常勇", UserID: "u2"})
	matches, err := buildMatchExistingCards(context.Background(), env.people, "u1",
		service.BuildSeed{Name: "常勇", Aliases: []string{"阿勇"}}, []string{"乐乐"})
	if err != nil {
		t.Fatalf("buildMatchExistingCards: %v", err)
	}
	ids := map[string]bool{}
	for _, m := range matches {
		ids[m.ID] = true
	}
	if len(matches) != 2 || !ids["p1"] || !ids["p2"] || ids["p3"] || ids["p4"] {
		t.Fatalf("matches wrong: %+v", matches)
	}
	// no tokens -> no matches.
	none, err := buildMatchExistingCards(context.Background(), env.people, "u1", service.BuildSeed{}, nil)
	if err != nil || len(none) != 0 {
		t.Fatalf("empty seed should match none: %+v err=%v", none, err)
	}
	// error path.
	envErr := newPersonTestEnv(t)
	envErr.db.Migrator().DropTable(&model.Person{})
	if _, err := buildMatchExistingCards(context.Background(), envErr.people, "u1", service.BuildSeed{Name: "常勇"}, nil); err == nil {
		t.Fatal("match error must surface")
	}

	// seedContainsSeedText / stripSeedNames
	seed = service.BuildSeed{Name: "常勇", Aliases: []string{"阿勇", "CJ"}}
	if !seedContainsSeedText(&seed, "今天遇到常勇") || !seedContainsSeedText(&seed, "阿勇来了") ||
		!seedContainsSeedText(&seed, "cj") || seedContainsSeedText(&seed, "路人") {
		t.Error("seedContainsSeedText wrong")
	}
	if seedContainsSeedText(&service.BuildSeed{}, "常勇") {
		t.Error("empty seed should not match")
	}
	if got := stripSeedNames("弟弟常勇（阿勇）在家", []service.BuildSeed{seed}); got != "弟弟在家" {
		t.Errorf("stripSeedNames full-width parens wrong: %q", got)
	}
	if got := stripSeedNames("(常勇) 阿勇，还有外婆在西安、", []service.BuildSeed{seed}); got != "还有外婆在西安" {
		t.Errorf("stripSeedNames half-width parens/trim wrong: %q", got)
	}
	if got := stripSeedNames("有妻子", []service.BuildSeed{seed}); got != "有妻子" {
		t.Errorf("stripSeedNames should keep unnamed text: %q", got)
	}
	if got := stripSeedNames("常勇（阿勇", []service.BuildSeed{seed}); got != "（" {
		t.Errorf("stripSeedNames unmatched paren should stop safely: %q", got)
	}
}

func TestPersonBuildWrite_SortAndConflictHelper(t *testing.T) {
	plans := []PersonBuildPlan{
		{Seed: service.BuildSeed{Name: "b"}, Name: "b1"},
		{Seed: service.BuildSeed{Name: "a"}, Name: "a1"},
		{Seed: service.BuildSeed{Name: "b"}, Name: "b2"},
		{Seed: service.BuildSeed{Name: "c"}, Name: "c1"},
	}
	sortPlansByName(plans)
	if plans[0].Name != "a1" || plans[1].Name != "b1" || plans[2].Name != "b2" || plans[3].Name != "c1" {
		t.Fatalf("sortPlansByName should be stable: %+v", plans)
	}
	if !IsRollbackConflict(ErrRollbackConflicts) || !IsRollbackConflict(fmt.Errorf("wrap: %w", errRollbackConflicts)) {
		t.Error("IsRollbackConflict should match wrapped conflicts")
	}
	if IsRollbackConflict(errors.New("other")) || IsRollbackConflict(nil) {
		t.Error("IsRollbackConflict false positives")
	}
	logBuildSummary("test_noop")
}

func TestPersonBuildWrite_PlanUser(t *testing.T) {
	env := newPersonTestEnv(t)
	f1 := env.seedProfileFact(model.UserProfileFact{ID: "f1", Field: "重要关系", Value: "弟弟：常勇", CreatedAt: env.now})
	rows := []model.UserProfileFact{f1}
	seed := service.BuildSeed{Name: "常勇", Aliases: []string{"阿勇"}, Relation: "弟弟", Circle: "家人", SourceFactIDs: []string{"f1"}}

	// profile-only create with summary.
	fake := &personTestFakeLLM{script: []llm.Message{{Content: "常勇是用户的弟弟。"}}}
	b := env.newBuilder(config.DefaultPersonConfig(), fake)
	plans, needs, err := b.PlanUser(context.Background(), "u1", "profile-only", []service.BuildSeed{seed}, rows, nil)
	if err != nil || len(needs) != 0 || len(plans) != 1 {
		t.Fatalf("PlanUser profile-only: plans=%+v needs=%+v err=%v", plans, needs, err)
	}
	plan := plans[0]
	if !plan.Create || plan.TargetID != "" || plan.Name != "常勇" || plan.Relation != "弟弟" || plan.Circle != "家人" ||
		!plan.IsCore == false || plan.Summary != "常勇是用户的弟弟。" || len(plan.Aliases) != 1 || plan.Aliases[0] != "阿勇" ||
		len(plan.Facts) != 1 || plan.Facts[0].Quote != "弟弟：常勇" || plan.Facts[0].SourceType != model.PersonSourceProfile {
		t.Fatalf("create plan wrong: %+v", plan)
	}
	if fake.calls != 1 || !strings.Contains(fake.lastReq.Messages[0].Content, "person-build profile-only 新建人物卡") {
		t.Errorf("create summary call wrong: calls=%d input=%s", fake.calls, fake.lastReq.Messages[0].Content)
	}

	// bare create (no facts, no relation) => empty summary, no LLM call.
	fakeBare := &personTestFakeLLM{}
	bBare := env.newBuilder(config.DefaultPersonConfig(), fakeBare)
	plans, needs, err = bBare.PlanUser(context.Background(), "u1", "profile-only", []service.BuildSeed{{Name: "乐乐"}}, nil, nil)
	if err != nil || len(needs) != 0 || len(plans) != 1 || !plans[0].Create || plans[0].Summary != "" || fakeBare.calls != 0 {
		t.Fatalf("bare create plan wrong: plans=%+v needs=%+v err=%v calls=%d", plans, needs, err, fakeBare.calls)
	}

	// create summary failure => skipped + needs_review.
	fakeFail := &personTestFakeLLM{errs: map[int]error{0: errors.New("summary down")}}
	plans, needs, err = env.newBuilder(config.DefaultPersonConfig(), fakeFail).PlanUser(context.Background(), "u1", "profile-only",
		[]service.BuildSeed{{Name: "乐乐", Relation: "朋友"}}, nil, nil)
	if err != nil || len(plans) != 1 || !strings.Contains(plans[0].SkipReason, "摘要生成失败") ||
		len(needs) != 1 || needs[0].Kind != "person" || !strings.Contains(needs[0].Reason, "summary down") {
		t.Fatalf("create summary failure wrong: plans=%+v needs=%+v err=%v", plans, needs, err)
	}

	// create invalid alias => skipped.
	plans, needs, err = bBare.PlanUser(context.Background(), "u1", "profile-only",
		[]service.BuildSeed{{Name: "常勇", Aliases: []string{"哥哥"}}}, nil, nil)
	if err != nil || len(plans) != 1 || !strings.Contains(plans[0].SkipReason, "别名非法") || len(needs) != 1 {
		t.Fatalf("invalid alias create plan wrong: plans=%+v needs=%+v err=%v", plans, needs, err)
	}

	// enrich mode: extras merged, dedupe facts, needs appended.
	extraKey := service.NormalizePersonText("常勇")
	enrichMap := map[string]*BuildEnrichResult{
		extraKey: {
			AcceptedFacts: []BuildCandidateFact{
				{Quote: "弟弟：常勇", SourceType: model.PersonSourceProfile, SourceID: "f1", SaidAt: env.now}, // same key as profile fact
				{Quote: "常勇是我弟弟", SourceType: model.PersonSourceMessage, SourceID: "m1", SaidAt: env.now.Add(-time.Hour), Topic: "家庭"},
			},
			AcceptedAliases: []BuildCandidateAlias{{Alias: "勇哥", SourceType: model.PersonSourceMessage, SourceID: "m1"}},
			NeedsReview:     []BuildNeedsItem{{Kind: "fact", Text: "别的", Reason: "不含名字"}},
		},
	}
	fakeEnrich := &personTestFakeLLM{script: []llm.Message{{Content: "补全后的摘要"}}}
	plans, needs, err = env.newBuilder(config.DefaultPersonConfig(), fakeEnrich).PlanUser(context.Background(), "u1", "enrich",
		[]service.BuildSeed{seed}, rows, enrichMap)
	if err != nil || len(plans) != 1 || len(needs) != 1 || needs[0].Reason != "不含名字" {
		t.Fatalf("enrich plan wrong: plans=%+v needs=%+v err=%v", plans, needs, err)
	}
	plan = plans[0]
	if len(plan.Facts) != 2 || plan.Facts[0].SourceType != model.PersonSourceProfile || plan.Facts[1].Quote != "常勇是我弟弟" {
		t.Fatalf("enrich facts dedupe/append wrong: %+v", plan.Facts)
	}
	if len(plan.Aliases) != 2 || plan.Aliases[0] != "阿勇" || plan.Aliases[1] != "勇哥" {
		t.Fatalf("enrich aliases merge wrong: %+v", plan.Aliases)
	}
	if plan.Summary != "补全后的摘要" {
		t.Errorf("enrich summary wrong: %q", plan.Summary)
	}
	// enrich with missing result for seed name.
	plans, _, err = bBare.PlanUser(context.Background(), "u1", "enrich", []service.BuildSeed{{Name: "无名"}}, nil, map[string]*BuildEnrichResult{})
	if err != nil || len(plans) != 1 || plans[0].Summary != "" {
		t.Fatalf("enrich missing er wrong: %+v err=%v", plans, err)
	}

	// existing card: noop when nothing changes.
	envEx := newPersonTestEnv(t)
	existing := envEx.seedPerson(model.Person{ID: "p1", Name: "常勇", Aliases: `["阿勇"]`, Relation: "弟弟", Circle: "家人", Summary: "旧摘要"})
	envEx.seedFact(model.PersonFact{PersonID: existing.ID, Quote: "旧事实", Topic: "家庭"})
	seedExisting := service.BuildSeed{Name: "常勇", Aliases: []string{"阿勇"}, Relation: "弟弟", Circle: "家人"}
	fakeNoop := &personTestFakeLLM{}
	plans, needs, err = envEx.newBuilder(config.DefaultPersonConfig(), fakeNoop).PlanUser(context.Background(), "u1", "profile-only", []service.BuildSeed{seedExisting}, nil, nil)
	if err != nil || len(needs) != 0 || len(plans) != 1 || !plans[0].Noop || !strings.Contains(plans[0].SkipReason, "不重写已有 summary") ||
		plans[0].Create || plans[0].TargetID != existing.ID || fakeNoop.calls != 0 {
		t.Fatalf("existing noop plan wrong: plans=%+v needs=%+v err=%v calls=%d", plans, needs, err, fakeNoop.calls)
	}

	// existing card: core change triggers summary; existing facts included.
	fakeCore := &personTestFakeLLM{script: []llm.Message{{Content: "核心更新摘要"}}}
	seedCore := seedExisting
	seedCore.IsCore = true
	plans, _, err = envEx.newBuilder(config.DefaultPersonConfig(), fakeCore).PlanUser(context.Background(), "u1", "profile-only", []service.BuildSeed{seedCore}, nil, nil)
	if err != nil || len(plans) != 1 || plans[0].Noop || plans[0].Create || !plans[0].IsCore || plans[0].TargetID != existing.ID ||
		plans[0].Summary != "核心更新摘要" || len(plans[0].Facts) != 0 {
		t.Fatalf("existing core update plan wrong: plans=%+v err=%v", plans, err)
	}
	if !strings.Contains(fakeCore.lastReq.Messages[0].Content, "旧事实") {
		t.Errorf("existing summary input missing existing facts: %s", fakeCore.lastReq.Messages[0].Content)
	}

	// existing card: alias change + new fact triggers summary.
	envEx2 := newPersonTestEnv(t)
	ex2 := envEx2.seedPerson(model.Person{ID: "p1", Name: "常勇", Aliases: `["阿勇"]`, Relation: "弟弟", Summary: "旧摘要"})
	envEx2.seedFact(model.PersonFact{PersonID: ex2.ID, Quote: "旧事实", Topic: "家庭"})
	pf := envEx2.seedProfileFact(model.UserProfileFact{ID: "f1", Field: "重要关系", Value: "常勇在西安"})
	fakeEx2 := &personTestFakeLLM{script: []llm.Message{{Content: "新增后摘要"}}}
	seedEx2 := service.BuildSeed{Name: "常勇", Aliases: []string{"阿勇", "勇哥"}, SourceFactIDs: []string{"f1"}}
	plans, needs, err = envEx2.newBuilder(config.DefaultPersonConfig(), fakeEx2).PlanUser(context.Background(), "u1", "profile-only",
		[]service.BuildSeed{seedEx2}, []model.UserProfileFact{pf}, nil)
	if err != nil || len(needs) != 0 || len(plans) != 1 || plans[0].SkipReason != "" {
		t.Fatalf("existing update plan wrong: plans=%+v needs=%+v err=%v", plans, needs, err)
	}
	pl := plans[0]
	if pl.Noop || pl.Create || pl.TargetID != ex2.ID || pl.Summary != "新增后摘要" || len(pl.Facts) != 1 || pl.Facts[0].Quote != "常勇在西安" {
		t.Fatalf("existing update plan fields wrong: %+v", pl)
	}
	if len(pl.Aliases) != 2 || pl.Aliases[1] != "勇哥" {
		t.Fatalf("existing alias union wrong: %+v", pl.Aliases)
	}
	if !strings.Contains(fakeEx2.lastReq.Messages[0].Content, "旧事实") || !strings.Contains(fakeEx2.lastReq.Messages[0].Content, "常勇在西安") {
		t.Errorf("existing update summary input missing facts: %s", fakeEx2.lastReq.Messages[0].Content)
	}

	// existing card: summarize failure skipped + needs.
	envExFail := newPersonTestEnv(t)
	exFail := envExFail.seedPerson(model.Person{ID: "p1", Name: "常勇", Aliases: `["阿勇"]`})
	envExFail.seedFact(model.PersonFact{PersonID: exFail.ID, Quote: "旧事实"})
	fakeExFail := &personTestFakeLLM{errs: map[int]error{0: errors.New("down")}}
	plans, needs, err = envExFail.newBuilder(config.DefaultPersonConfig(), fakeExFail).PlanUser(context.Background(), "u1", "profile-only",
		[]service.BuildSeed{{Name: "常勇", Aliases: []string{"阿勇", "勇哥"}}}, nil, nil)
	if err != nil || len(plans) != 1 || !strings.Contains(plans[0].SkipReason, "摘要生成失败") || len(needs) != 1 {
		t.Fatalf("existing summarize fail plan wrong: plans=%+v needs=%+v err=%v", plans, needs, err)
	}

	// multiple existing card matches => skip with needs.
	envMulti := newPersonTestEnv(t)
	envMulti.seedPerson(model.Person{ID: "p1", Name: "常勇"})
	envMulti.seedPerson(model.Person{ID: "p2", Name: "另人", Aliases: `["阿勇"]`})
	fakeMulti := &personTestFakeLLM{}
	plans, needs, err = envMulti.newBuilder(config.DefaultPersonConfig(), fakeMulti).PlanUser(context.Background(), "u1", "profile-only",
		[]service.BuildSeed{{Name: "常勇", Aliases: []string{"阿勇"}}}, nil, nil)
	if err != nil || len(plans) != 1 || !strings.Contains(plans[0].SkipReason, "命中多张卡") || len(needs) != 1 ||
		plans[0].Create || fakeMulti.calls != 0 {
		t.Fatalf("multi-match plan wrong: plans=%+v needs=%+v err=%v", plans, needs, err)
	}

	// match existing error / load existing facts error.
	envErrMatch := newPersonTestEnv(t)
	envErrMatch.db.Migrator().DropTable(&model.Person{})
	if _, _, err := envErrMatch.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PlanUser(context.Background(), "u1", "profile-only",
		[]service.BuildSeed{{Name: "常勇"}}, nil, nil); err == nil || !strings.Contains(err.Error(), "match existing cards") {
		t.Fatalf("match error wrong: %v", err)
	}
	envErrFacts := newPersonTestEnv(t)
	envErrFacts.seedPerson(model.Person{ID: "p1", Name: "常勇"})
	envErrFacts.db.Migrator().DropTable(&model.PersonFact{})
	if _, _, err := envErrFacts.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).PlanUser(context.Background(), "u1", "profile-only",
		[]service.BuildSeed{{Name: "常勇"}}, nil, nil); err == nil || !strings.Contains(err.Error(), "load existing facts") {
		t.Fatalf("load existing facts error wrong: %v", err)
	}
}

func TestPersonBuildWrite_BackupSnapshotAndFile(t *testing.T) {
	env := newPersonTestEnv(t)
	env.seedPerson(model.Person{ID: "p1", Name: "常勇"})
	env.seedPerson(model.Person{ID: "p2", Name: "别人", UserID: "u2"})
	env.seedFact(model.PersonFact{PersonID: "p1", Quote: "常勇是弟弟"})
	env.seedProfileFact(model.UserProfileFact{ID: "f1", Field: "重要关系", Value: "常勇：弟弟"})
	env.seedProfileFact(model.UserProfileFact{ID: "f2", Field: "重要关系", Value: "别人", UserID: "u2"})
	env.db.Create(&model.PersonTopic{ID: "t1", UserID: "u1", Name: "家庭", IsSeed: true})
	snap, err := loadBuildBackupSnapshot(context.Background(), env.db, "u1")
	if err != nil {
		t.Fatalf("loadBuildBackupSnapshot: %v", err)
	}
	if len(snap.People) != 1 || snap.People[0].ID != "p1" || len(snap.Facts) != 1 || len(snap.ProfileFacts) != 1 || len(snap.Topics) != 1 {
		t.Fatalf("snapshot scope wrong: %+v", snap)
	}
	for name, modelPtr := range map[string]any{
		"people":        &model.Person{},
		"facts":         &model.PersonFact{},
		"topics":        &model.PersonTopic{},
		"profile_facts": &model.UserProfileFact{},
	} {
		envErr := newPersonTestEnv(t)
		if err := envErr.db.Migrator().DropTable(modelPtr); err != nil {
			t.Fatalf("drop %s: %v", name, err)
		}
		if _, err := loadBuildBackupSnapshot(context.Background(), envErr.db, "u1"); err == nil {
			t.Fatalf("snapshot %s load error must surface", name)
		}
	}

	dir := filepath.Join(t.TempDir(), "backups")
	path, err := writeBuildBackupFile(dir, "run-1", snap)
	if err != nil {
		t.Fatalf("writeBuildBackupFile: %v", err)
	}
	if path != filepath.Join(dir, "person-build-run-1.json") {
		t.Fatalf("backup path wrong: %s", path)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("backup file mode wrong: %v err=%v", info, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read backup: %v", err)
	}
	var got buildBeforeSnapshot
	if err := json.Unmarshal(raw, &got); err != nil || len(got.People) != 1 || got.People[0].ID != "p1" {
		t.Fatalf("backup content wrong: %s err=%v", raw, err)
	}
	// default dir "data" branch.
	t.Chdir(t.TempDir())
	p2, err := writeBuildBackupFile("", "run-default", snap)
	if err != nil || p2 != filepath.Join("data", "person-build-run-default.json") {
		t.Fatalf("default backup dir wrong: %q err=%v", p2, err)
	}
	if _, err := os.Stat(p2); err != nil {
		t.Fatalf("default backup file missing: %v", err)
	}
	// MkdirAll failure: dir path is an existing file.
	blocked := filepath.Join(t.TempDir(), "blocked")
	if err := os.WriteFile(blocked, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := writeBuildBackupFile(blocked, "run-2", snap); err == nil || !strings.Contains(err.Error(), "create backup dir") {
		t.Fatalf("mkdir failure wrong: %v", err)
	}
	// WriteFile failure: target filename is occupied by a directory.
	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, "person-build-run-dir.json"), 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := writeBuildBackupFile(dir2, "run-dir", snap); err == nil || !strings.Contains(err.Error(), "write backup file") {
		t.Fatalf("write file failure wrong: %v", err)
	}
}

func TestPersonBuildWrite_WriteUserEndToEnd(t *testing.T) {
	env := newPersonTestEnv(t)
	// custom topic embedder: seeds get [1,0], custom word gets [0,1].
	env.embedder.onEmbed = func(text string) ([]float64, error) {
		if text == "自定义主题" {
			return []float64{0, 1}, nil
		}
		return []float64{1, 0}, nil
	}
	imp := env.seedProfileFact(model.UserProfileFact{ID: "imp1", Field: "重要关系", Value: "常勇：弟弟"})
	fam1 := env.seedProfileFact(model.UserProfileFact{ID: "fam1", Field: "家庭结构", Value: "弟弟常勇（阿勇），还有外婆在西安"})
	fam2 := env.seedProfileFact(model.UserProfileFact{ID: "fam2", Field: "家庭结构", Value: "小美（阿美）是妹妹"})
	fam3 := env.seedProfileFact(model.UserProfileFact{ID: "fam3", Field: "家庭结构", Value: "和常勇住一起", Status: model.FactStatusPending})
	fam4 := env.seedProfileFact(model.UserProfileFact{ID: "fam4", Field: "家庭结构", Value: "有丈夫"})
	fam5 := env.seedProfileFact(model.UserProfileFact{ID: "fam5", Field: "家庭结构", Value: "常勇：弟弟", Status: model.FactStatusOutdated})
	rows := []model.UserProfileFact{
		imp, fam1, fam2, fam3, fam4, fam5,
		{ID: "fam-missing", Field: "家庭结构", Value: "常勇：妹妹", Status: model.FactStatusActive},
	}
	up := env.seedPerson(model.Person{ID: "p-up", Name: "旧人", Aliases: `["旧别名"]`, Relation: "朋友", Summary: "旧摘要", IsCore: false})
	env.seedFact(model.PersonFact{PersonID: up.ID, Quote: "旧事实"})
	var upRow model.Person
	if err := env.db.Where("id = ?", up.ID).First(&upRow).Error; err != nil {
		t.Fatalf("load up row: %v", err)
	}
	upHash, herr := service.CanonicalRowHash("people", upRow)
	if herr != nil {
		t.Fatalf("hash up row: %v", herr)
	}

	seed1 := service.BuildSeed{Name: "常勇", Aliases: []string{"阿勇"}, Relation: "弟弟", Circle: "家人", IsCore: true, FieldOrigin: "家庭结构", SourceFactIDs: []string{"imp1", "fam3"}}
	updateSeed := service.BuildSeed{Name: "旧人", Aliases: []string{"旧别名"}, Relation: "朋友"}
	skipSeed := service.BuildSeed{Name: "跳过人"}
	noopSeed := service.BuildSeed{Name: "无操作"}
	plans := []PersonBuildPlan{
		{
			Seed: seed1, Create: true, Name: "常勇", Aliases: []string{"阿勇"}, Relation: "弟弟", Circle: "家人", IsCore: true, Summary: "摘要",
			Facts: []BuildCandidateFact{
				{Quote: "常勇是弟弟", SourceType: model.PersonSourceMessage, SourceID: "m1", Topic: "家庭", SaidAt: env.now},
				{Quote: "常勇是弟弟", SourceType: model.PersonSourceMessage, SourceID: "m1", Topic: "家庭", SaidAt: env.now}, // duplicate key skipped
				{Quote: "   ", SourceType: model.PersonSourceMessage, SourceID: "m2"},
				{Quote: "常勇在西安", SourceType: model.PersonSourceProfile, SourceID: "prof1", Topic: "自定义主题", SaidAt: env.now.Add(-time.Hour)},
			},
		},
		{
			Seed: updateSeed, Create: false, TargetID: up.ID, BeforeHash: upHash, Name: "旧人", Aliases: []string{"新别名"}, Relation: "朋友", Circle: "", IsCore: true, Summary: "更新后摘要",
			Facts: []BuildCandidateFact{{Quote: "更新事实", SourceType: model.PersonSourceMemory, SourceID: "mem1", MemoryID: personTestStrPtr("mem1"), Topic: ""}},
		},
		{Seed: skipSeed, SkipReason: "测试跳过"},
		{Seed: noopSeed, Noop: true, SkipReason: "无需重写"},
	}
	backupDir := filepath.Join(t.TempDir(), "bk")
	fake := &personTestFakeLLM{}
	b := env.newBuilder(config.DefaultPersonConfig(), fake)
	res, err := b.WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: "batch-1", Mode: "enrich", Seeds: []service.BuildSeed{seed1, skipSeed, noopSeed},
		SourceRows: rows, Plans: plans, BackupDir: backupDir,
	})
	if err != nil {
		t.Fatalf("WriteUser: %v", err)
	}
	if res.RunID == "" || res.BatchID != "batch-1" || res.Created != 1 || res.Updated != 1 || len(res.Skipped) != 1 ||
		res.Skipped[0].Text != "跳过人" || res.Noop != 1 {
		t.Fatalf("WriteUser result wrong: %+v", res)
	}
	if fake.calls != 0 {
		t.Errorf("WriteUser must not call summary LLM: %d", fake.calls)
	}
	m := personTestLoadManifest(t, env, res.RunID)
	if len(m.CreatedPeople) != 1 || len(m.UpdatedPeople) != 1 || len(m.CreatedFacts) != 3 ||
		len(m.CreatedProfileFacts) != 3 || len(m.UpdatedProfileFacts) != 3 || len(m.SourceImportantRelations) != 1 ||
		len(m.CreatedPersonTopics) != 1 {
		t.Fatalf("manifest counts wrong: createdPeople=%d updatedPeople=%d createdFacts=%d createdProf=%d updatedProf=%d srcImp=%d topics=%d",
			len(m.CreatedPeople), len(m.UpdatedPeople), len(m.CreatedFacts), len(m.CreatedProfileFacts),
			len(m.UpdatedProfileFacts), len(m.SourceImportantRelations), len(m.CreatedPersonTopics))
	}
	createdID := m.CreatedPeople[0].ID
	created, _ := env.people.FindByID(context.Background(), "u1", createdID)
	if created == nil || created.Name != "常勇" || created.Aliases != `["阿勇"]` || created.Circle != "家人" || created.Relation != "弟弟" ||
		!created.IsCore || created.Summary != "摘要" || created.LastMentionedAt == nil {
		t.Fatalf("created person wrong: %+v", created)
	}
	facts, _, _ := env.facts.ListActiveByCursor(context.Background(), "u1", createdID, "", 50)
	if len(facts) != 2 {
		t.Fatalf("created facts wrong: %+v", facts)
	}
	factTopics := map[string]string{}
	for _, f := range facts {
		factTopics[f.Quote] = f.Topic
	}
	if factTopics["常勇是弟弟"] != "家庭" || factTopics["常勇在西安"] != "自定义主题" {
		t.Errorf("fact topics normalized wrong: %+v", factTopics)
	}
	updated, _ := env.people.FindByID(context.Background(), "u1", up.ID)
	if updated.Aliases != `["新别名"]` || !updated.IsCore || updated.Summary != "更新后摘要" || updated.LastMentionedAt == nil {
		t.Fatalf("updated person wrong: %+v", updated)
	}
	if len(m.UpdatedPeople) != 1 || m.UpdatedPeople[0].Before.Aliases != `["旧别名"]` || m.UpdatedPeople[0].After.Summary != "更新后摘要" {
		t.Errorf("updated people diff wrong: %+v", m.UpdatedPeople)
	}
	upFacts, _, _ := env.facts.ListActiveByCursor(context.Background(), "u1", up.ID, "", 50)
	foundNew := false
	for _, f := range upFacts {
		if f.Quote == "更新事实" {
			foundNew = true
			if f.MemoryID == nil || *f.MemoryID != "mem1" || f.Topic != "其它" || time.Since(f.SaidAt) > time.Minute {
				t.Errorf("updated fact fields wrong: %+v", f)
			}
		}
	}
	if !foundNew {
		t.Errorf("updated fact not inserted: %+v", upFacts)
	}
	// profile rows verified.
	checkProf := func(id string, wantStatus, wantValue string) model.UserProfileFact {
		t.Helper()
		var row model.UserProfileFact
		if err := env.db.Where("id = ? AND user_id = ?", id, "u1").First(&row).Error; err != nil {
			t.Fatalf("load profile row %s: %v", id, err)
		}
		if row.Status != wantStatus || (wantValue != "" && row.Value != wantValue) {
			t.Errorf("profile row %s = status=%s value=%q, want %s %q", id, row.Status, row.Value, wantStatus, wantValue)
		}
		return row
	}
	r1 := checkProf(fam1.ID, model.FactStatusOutdated, fam1.Value)
	if r1.InvalidatedAt == nil {
		t.Error("named family row should set invalidated_at")
	}
	checkProf(fam2.ID, model.FactStatusOutdated, fam2.Value)
	checkProf(fam3.ID, model.FactStatusOutdated, fam3.Value)
	checkProf(fam4.ID, model.FactStatusActive, "有丈夫")
	checkProf(fam5.ID, model.FactStatusOutdated, "常勇：弟弟")
	checkProf(imp.ID, model.FactStatusActive, imp.Value)
	var createdProf []model.UserProfileFact
	if err := env.db.Where("user_id = ? AND id IN ?", "u1", []string{m.CreatedProfileFacts[0].ID, m.CreatedProfileFacts[1].ID, m.CreatedProfileFacts[2].ID}).Find(&createdProf).Error; err != nil || len(createdProf) != 3 {
		t.Fatalf("created profile facts missing: %+v err=%v", createdProf, err)
	}
	values := map[string]bool{}
	for _, r := range createdProf {
		values[r.Value] = true
		if r.Field != "家庭结构" || r.Status != model.FactStatusActive || r.Source != model.FactSourceMigrated || r.BatchID != res.RunID {
			t.Errorf("created profile fact fields wrong: %+v", r)
		}
	}
	for _, v := range []string{"弟弟，还有外婆在西安", "小美是妹妹", "和住一起"} {
		if !values[v] {
			t.Errorf("created unnamed profile value missing %q; got %v", v, values)
		}
	}
	// topics: 12 seeds + 1 custom topic recorded in manifest.
	var topics []model.PersonTopic
	env.db.Where("user_id = ?", "u1").Find(&topics)
	if len(topics) != len(service.PersonTopicSeeds())+1 {
		t.Fatalf("topics count wrong: %d", len(topics))
	}
	if len(m.CreatedPersonTopics) != 1 || m.CreatedPersonTopics[0].Name != "自定义主题" || m.CreatedPersonTopics[0].IsSeed {
		t.Fatalf("created non-seed topic manifest wrong: %+v", m.CreatedPersonTopics)
	}
	// run row & after hashes.
	run, _ := env.runs.FindByID(context.Background(), res.RunID)
	if run == nil || run.Status != model.PersonBuildStatusApplied || run.Mode != "enrich" || run.BatchID != "batch-1" || run.RolledBackAt != nil {
		t.Fatalf("run row wrong: %+v", run)
	}
	for _, key := range []string{
		service.HashKey("people", createdID), service.HashKey("people", up.ID),
		service.HashKey("person_facts", m.CreatedFacts[0].ID), service.HashKey("person_facts", m.CreatedFacts[1].ID),
		service.HashKey("person_facts", m.CreatedFacts[2].ID),
		service.HashKey("person_topics", m.CreatedPersonTopics[0].ID),
	} {
		if m.AfterHashes[key] == "" {
			t.Errorf("missing after hash for %s", key)
		}
	}
	if h := personTestHash(t, "people", *updated); m.AfterHashes[service.HashKey("people", updated.ID)] != h {
		t.Error("updated people after hash mismatch with DB row")
	}
	// backup file snapshots pre-run state.
	backupPath := filepath.Join(backupDir, "person-build-"+res.RunID+".json")
	info, err := os.Stat(backupPath)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("backup file missing/mode wrong: %v err=%v", info, err)
	}
	raw, _ := os.ReadFile(backupPath)
	var snap buildBeforeSnapshot
	if err := json.Unmarshal(raw, &snap); err != nil || len(snap.People) != 1 || snap.People[0].ID != up.ID || len(snap.ProfileFacts) < 5 {
		t.Fatalf("backup snapshot content wrong: err=%v people=%d prof=%d", err, len(snap.People), len(snap.ProfileFacts))
	}
}

func TestPersonBuildWrite_WriteUserLockReparseAndErrors(t *testing.T) {
	// create plan conflicts with active card created after planning.
	env := newPersonTestEnv(t)
	env.seedPerson(model.Person{ID: "p-existing", Name: "常勇"})
	b := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{})
	seed := service.BuildSeed{Name: "常勇"}
	plan := PersonBuildPlan{Seed: seed, Create: true, Name: "常勇", Summary: "摘要"}
	res, err := b.WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: "b-create-conflict", Mode: "enrich", Seeds: []service.BuildSeed{seed},
		Plans: []PersonBuildPlan{plan}, BackupDir: filepath.Join(t.TempDir(), "bk"),
	})
	if err != nil {
		t.Fatalf("WriteUser create conflict: %v", err)
	}
	if res.Created != 0 || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0].Reason, "目标卡已存在") {
		t.Fatalf("create reparse skip wrong: %+v", res)
	}
	all, _ := env.people.ListActive(context.Background(), "u1", 100, 0)
	if len(all) != 1 {
		t.Fatalf("no person should be created: %+v", all)
	}

	// update plan: target missing.
	env2 := newPersonTestEnv(t)
	seedU := service.BuildSeed{Name: "常勇"}
	b2 := env2.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{})
	res, err = b2.WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: "b-target-missing", Mode: "enrich", Seeds: []service.BuildSeed{seedU},
		Plans:     []PersonBuildPlan{{Seed: seedU, Create: false, TargetID: "ghost", Name: "常勇", Summary: "摘要"}},
		BackupDir: filepath.Join(t.TempDir(), "bk"),
	})
	if err != nil || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0].Reason, "目标卡状态/匹配已变化") {
		t.Fatalf("update target missing wrong: res=%+v err=%v", res, err)
	}

	// update plan: matches multiple cards -> skip.
	env3 := newPersonTestEnv(t)
	env3.seedPerson(model.Person{ID: "p-target", Name: "常勇"})
	env3.seedPerson(model.Person{ID: "p-alias", Name: "另人", Aliases: `["阿勇"]`})
	seedMulti := service.BuildSeed{Name: "常勇", Aliases: []string{"阿勇"}}
	res, err = env3.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: "b-multi", Mode: "enrich", Seeds: []service.BuildSeed{seedMulti},
		Plans:     []PersonBuildPlan{{Seed: seedMulti, Create: false, TargetID: "p-target", Name: "常勇", Summary: "摘要"}},
		BackupDir: filepath.Join(t.TempDir(), "bk"),
	})
	if err != nil || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0].Reason, "目标卡状态/匹配已变化") {
		t.Fatalf("update multi matches wrong: res=%+v err=%v", res, err)
	}

	// update plan: matches one card but not the planned target.
	env4 := newPersonTestEnv(t)
	env4.seedPerson(model.Person{ID: "p-target", Name: "路人"})
	env4.seedPerson(model.Person{ID: "p-match", Name: "常勇"})
	seedWrongTarget := service.BuildSeed{Name: "常勇"}
	res, err = env4.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: "b-wrong-target", Mode: "enrich", Seeds: []service.BuildSeed{seedWrongTarget},
		Plans:     []PersonBuildPlan{{Seed: seedWrongTarget, Create: false, TargetID: "p-target", Name: "常勇", Summary: "摘要"}},
		BackupDir: filepath.Join(t.TempDir(), "bk"),
	})
	if err != nil || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0].Reason, "目标卡状态/匹配已变化") {
		t.Fatalf("update wrong target wrong: res=%+v err=%v", res, err)
	}

	// alias conflict with another card -> skip.
	env5 := newPersonTestEnv(t)
	env5.seedPerson(model.Person{ID: "p-other", Name: "别人", Aliases: `["阿勇"]`})
	// seed.Name/Source aliases do not match the other card; plan alias (from enrich) conflicts instead.
	seedAlias := service.BuildSeed{Name: "常勇"}
	res, err = env5.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: "b-alias", Mode: "enrich", Seeds: []service.BuildSeed{seedAlias},
		Plans:     []PersonBuildPlan{{Seed: seedAlias, Create: true, Name: "常勇", Aliases: []string{"阿勇"}, Summary: "摘要"}},
		BackupDir: filepath.Join(t.TempDir(), "bk"),
	})
	if err != nil || res.Created != 0 || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0].Reason, "别名与其他卡冲突") {
		t.Fatalf("alias conflict reparse wrong: res=%+v err=%v", res, err)
	}

	// backup write failure: BackupDir is a file.
	env6 := newPersonTestEnv(t)
	blocked := filepath.Join(t.TempDir(), "blocked")
	_ = os.WriteFile(blocked, []byte("x"), 0o600)
	seed6 := service.BuildSeed{Name: "常勇"}
	if _, err := env6.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: "b-blocked", Mode: "enrich", Seeds: []service.BuildSeed{seed6},
		Plans: []PersonBuildPlan{{Seed: seed6, Create: true, Name: "常勇"}}, BackupDir: blocked,
	}); err == nil || !strings.Contains(err.Error(), "create backup dir") {
		t.Fatalf("backup dir error wrong: %v", err)
	}

	// load backup snapshot error.
	env7 := newPersonTestEnv(t)
	env7.db.Migrator().DropTable(&model.Person{})
	seed7 := service.BuildSeed{Name: "常勇"}
	if _, err := env7.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: "b-snap", Mode: "enrich", Seeds: []service.BuildSeed{seed7},
		Plans: []PersonBuildPlan{{Seed: seed7, Create: true, Name: "常勇"}}, BackupDir: filepath.Join(t.TempDir(), "bk"),
	}); err == nil || !strings.Contains(err.Error(), "load backup snapshot") {
		t.Fatalf("snapshot error wrong: %v", err)
	}

	// topic 归并预计算失败（锁外）时降级保留规范化原词，不阻断写入。
	env8 := newPersonTestEnv(t)
	topicCalls := 0
	cbName := "person_test_fail_topics_list"
	env8.db.Callback().Query().Before("gorm:query").Register(cbName, func(tx *gorm.DB) {
		if tx.Statement != nil && tx.Statement.Table == "person_topics" {
			topicCalls++
			if topicCalls == 2 {
				tx.AddError(errors.New("topics down"))
			}
		}
	})
	res8, err := env8.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: "b-topics", Mode: "enrich", Seeds: []service.BuildSeed{service.BuildSeed{Name: "常勇"}},
		Plans: []PersonBuildPlan{{Seed: service.BuildSeed{Name: "常勇"}, Create: true, Name: "常勇", Summary: "s",
			Facts: []BuildCandidateFact{{Quote: "常勇事实", SourceType: model.PersonSourceMessage, SourceID: "m1", Topic: "自定义主题"}}}},
		BackupDir: filepath.Join(t.TempDir(), "bk"),
	})
	env8.db.Callback().Query().Remove(cbName)
	if err != nil || res8 == nil || res8.Created != 1 {
		t.Fatalf("topic resolve failure should fall back and write: res=%+v err=%v", res8, err)
	}
	var topicFallbackFact model.PersonFact
	if err := env8.db.Where("user_id = ? AND quote = ?", "u1", "常勇事实").First(&topicFallbackFact).Error; err != nil || topicFallbackFact.Topic != "自定义主题" {
		t.Fatalf("fallback fact topic wrong: %+v err=%v", topicFallbackFact, err)
	}

	// transaction failure rolls back run row and earlier writes atomically.
	env9 := newPersonTestEnv(t)
	if err := env9.db.Exec(`CREATE TRIGGER fail_person_insert BEFORE INSERT ON people WHEN NEW.name = '失败人' BEGIN SELECT RAISE(ABORT, 'boom'); END`).Error; err != nil {
		t.Fatalf("create trigger: %v", err)
	}
	seedOK := service.BuildSeed{Name: "成功人"}
	seedFail := service.BuildSeed{Name: "失败人"}
	plans := []PersonBuildPlan{
		{Seed: seedOK, Create: true, Name: "成功人", Summary: "s", Facts: []BuildCandidateFact{{Quote: "成功事实", SourceType: model.PersonSourceMessage, SourceID: "m1"}}},
		{Seed: seedFail, Create: true, Name: "失败人", Summary: "s"},
	}
	if _, err := env9.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: "b-rollback", Mode: "enrich", Seeds: []service.BuildSeed{seedOK, seedFail},
		Plans: plans, BackupDir: filepath.Join(t.TempDir(), "bk"),
	}); err == nil || !strings.Contains(err.Error(), "create person") {
		t.Fatalf("trigger failure should surface: %v", err)
	}
	all9, _ := env9.people.ListActive(context.Background(), "u1", 100, 0)
	if len(all9) != 0 {
		t.Fatalf("transaction must roll back earlier created person: %+v", all9)
	}
	runs9, _ := env9.runs.ListByUser(context.Background(), "u1", 10)
	if len(runs9) != 0 {
		t.Fatalf("transaction must roll back run row: %+v", runs9)
	}
	var factCount9 int64
	env9.db.Model(&model.PersonFact{}).Where("user_id = ?", "u1").Count(&factCount9)
	if factCount9 != 0 {
		t.Fatalf("transaction must roll back facts: %d", factCount9)
	}
}

func TestPersonBuildWrite_RollbackRunEndToEnd(t *testing.T) {
	env := newPersonTestEnv(t)
	env.embedder.onEmbed = func(text string) ([]float64, error) {
		if text == "自定义主题" {
			return []float64{0, 1}, nil
		}
		return []float64{1, 0}, nil
	}
	imp := env.seedProfileFact(model.UserProfileFact{ID: "imp1", Field: "重要关系", Value: "常勇：弟弟"})
	fam := env.seedProfileFact(model.UserProfileFact{ID: "fam1", Field: "家庭结构", Value: "弟弟常勇（阿勇），还有外婆在西安"})
	seed := service.BuildSeed{Name: "常勇", Aliases: []string{"阿勇"}, Relation: "弟弟", Circle: "家人", IsCore: true, FieldOrigin: "家庭结构", SourceFactIDs: []string{"imp1"}}
	plan := PersonBuildPlan{
		Seed: seed, Create: true, Name: "常勇", Aliases: []string{"阿勇"}, Relation: "弟弟", Circle: "家人", IsCore: true, Summary: "摘要",
		Facts: []BuildCandidateFact{{Quote: "常勇是弟弟", SourceType: model.PersonSourceMessage, SourceID: "m1", Topic: "自定义主题", SaidAt: env.now}},
	}
	b := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{})
	res, err := b.WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: "batch-rb", Mode: "enrich", Seeds: []service.BuildSeed{seed},
		SourceRows: []model.UserProfileFact{imp, fam}, Plans: []PersonBuildPlan{plan},
		BackupDir: filepath.Join(t.TempDir(), "bk"),
	})
	if err != nil {
		t.Fatalf("WriteUser: %v", err)
	}
	m := personTestLoadManifest(t, env, res.RunID)
	if len(m.CreatedPeople) != 1 || len(m.CreatedFacts) != 1 || len(m.CreatedPersonTopics) != 1 || len(m.CreatedProfileFacts) != 1 || len(m.UpdatedProfileFacts) != 1 {
		t.Fatalf("manifest wrong: %+v", m)
	}
	createdPersonID := m.CreatedPeople[0].ID
	createdFactID := m.CreatedFacts[0].ID
	createdTopicID := m.CreatedPersonTopics[0].ID
	createdProfileID := m.CreatedProfileFacts[0].ID

	rb, err := b.RollbackRun(context.Background(), res.RunID)
	if err != nil || rb == nil || rb.Already || len(rb.Conflicts) != 0 {
		t.Fatalf("RollbackRun happy: %+v err=%v", rb, err)
	}
	if rb.DeletedPeople != 1 || rb.DeletedFacts != 1 || rb.DeletedTopics != 1 || rb.RestoredProfile != 1 {
		t.Fatalf("RollbackRun counts wrong: %+v", rb)
	}
	if p, _ := env.people.FindByID(context.Background(), "u1", createdPersonID); p != nil {
		t.Errorf("created person should be deleted: %+v", p)
	}
	if f, _ := env.facts.FindFactByID(context.Background(), "u1", createdFactID); f != nil {
		t.Errorf("created fact should be deleted: %+v", f)
	}
	var topicCount int64
	env.db.Model(&model.PersonTopic{}).Where("user_id = ? AND id = ?", "u1", createdTopicID).Count(&topicCount)
	if topicCount != 0 {
		t.Errorf("unreferenced created topic should be deleted")
	}
	var seedTopicCount int64
	env.db.Model(&model.PersonTopic{}).Where("user_id = ? AND is_seed = ?", "u1", true).Count(&seedTopicCount)
	if int(seedTopicCount) != len(service.PersonTopicSeeds()) {
		t.Errorf("seed topics must be preserved: %d", seedTopicCount)
	}
	var famAfter model.UserProfileFact
	env.db.Where("id = ?", fam.ID).First(&famAfter)
	if famAfter.Status != model.FactStatusActive || famAfter.InvalidatedAt != nil {
		t.Errorf("named family row should restore before state: %+v", famAfter)
	}
	var createdProfileCount int64
	env.db.Model(&model.UserProfileFact{}).Where("id = ?", createdProfileID).Count(&createdProfileCount)
	if createdProfileCount != 0 {
		t.Errorf("created profile fact should be deleted")
	}
	run, _ := env.runs.FindByID(context.Background(), res.RunID)
	if run.Status != model.PersonBuildStatusRolledBack || run.RolledBackAt == nil {
		t.Errorf("run should be rolled_back: %+v", run)
	}
	// second rollback is idempotent.
	rb2, err := b.RollbackRun(context.Background(), res.RunID)
	if err != nil || rb2 == nil || !rb2.Already || len(rb2.Conflicts) != 0 {
		t.Fatalf("second rollback should be already: %+v err=%v", rb2, err)
	}

	// topic kept when another active fact still references its name.
	envKeep := newPersonTestEnv(t)
	envKeep.embedder.onEmbed = env.embedder.onEmbed
	other := envKeep.seedPerson(model.Person{ID: "p-other", Name: "别人"})
	seedK := service.BuildSeed{Name: "常勇"}
	planK := PersonBuildPlan{Seed: seedK, Create: true, Name: "常勇", Summary: "摘要",
		Facts: []BuildCandidateFact{{Quote: "常勇事实", SourceType: model.PersonSourceMessage, SourceID: "m1", Topic: "自定义主题"}}}
	bKeep := envKeep.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{})
	resK, err := bKeep.WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: "batch-keep-topic", Mode: "enrich", Seeds: []service.BuildSeed{seedK},
		Plans: []PersonBuildPlan{planK}, BackupDir: filepath.Join(t.TempDir(), "bk"),
	})
	if err != nil {
		t.Fatalf("WriteUser keep topic: %v", err)
	}
	envKeep.seedFact(model.PersonFact{PersonID: other.ID, Quote: "别人引用主题事实", Topic: "自定义主题"})
	rbK, err := bKeep.RollbackRun(context.Background(), resK.RunID)
	if err != nil || rbK.DeletedTopics != 0 {
		t.Fatalf("topic with refs should be kept: %+v err=%v", rbK, err)
	}
	var topicKept int64
	envKeep.db.Model(&model.PersonTopic{}).Where("user_id = ? AND name = ?", "u1", "自定义主题").Count(&topicKept)
	if topicKept != 1 {
		t.Error("referenced topic should remain")
	}
}

func personTestWriteCreateRun(t *testing.T, env *personTestEnv, batchID, userName string) (*PersonBuildWriteResult, service.PersonBuildManifest) {
	t.Helper()
	seed := service.BuildSeed{Name: userName}
	plan := PersonBuildPlan{Seed: seed, Create: true, Name: userName, Summary: "摘要",
		Facts: []BuildCandidateFact{{Quote: userName + "事实", SourceType: model.PersonSourceMessage, SourceID: "m1"}}}
	b := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{})
	res, err := b.WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: batchID, Mode: "enrich", Seeds: []service.BuildSeed{seed},
		Plans: []PersonBuildPlan{plan}, BackupDir: filepath.Join(t.TempDir(), "bk"),
	})
	if err != nil {
		t.Fatalf("WriteUser helper: %v", err)
	}
	return res, personTestLoadManifest(t, env, res.RunID)
}

func TestPersonBuildWrite_RollbackCreatedPersonConflicts(t *testing.T) {
	// missing created person
	env := newPersonTestEnv(t)
	res, m := personTestWriteCreateRun(t, env, "b-missing", "常勇")
	createdID := m.CreatedPeople[0].ID
	env.db.Where("id = ?", createdID).Delete(&model.Person{})
	rb, err := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).RollbackRun(context.Background(), res.RunID)
	if err == nil || !IsRollbackConflict(err) || rb == nil || len(rb.Conflicts) != 1 ||
		rb.Conflicts[0].Kind != "missing" || rb.Conflicts[0].Table != "people" || rb.Conflicts[0].RowID != createdID {
		t.Fatalf("missing created person conflict wrong: rb=%+v err=%v", rb, err)
	}
	// transaction rolled back: fact untouched, run still applied.
	if f, _ := env.facts.FindFactByID(context.Background(), "u1", m.CreatedFacts[0].ID); f == nil {
		t.Error("conflict rollback must not delete facts")
	}
	if run, _ := env.runs.FindByID(context.Background(), res.RunID); run.Status != model.PersonBuildStatusApplied {
		t.Error("conflict rollback must leave run applied")
	}

	// state_changed (forgotten) + merged_into
	env2 := newPersonTestEnv(t)
	res2, m2 := personTestWriteCreateRun(t, env2, "b-state", "常勇")
	createdID2 := m2.CreatedPeople[0].ID
	env2.db.Model(&model.Person{}).Where("id = ?", createdID2).Updates(map[string]any{"status": model.PersonStatusForgotten})
	rb2, err := env2.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).RollbackRun(context.Background(), res2.RunID)
	if err == nil || !IsRollbackConflict(err) || len(rb2.Conflicts) == 0 || rb2.Conflicts[0].Kind != "state_changed" {
		t.Fatalf("state_changed conflict wrong: %+v err=%v", rb2, err)
	}

	// merged_into non-empty also state_changed
	env3 := newPersonTestEnv(t)
	res3, m3 := personTestWriteCreateRun(t, env3, "b-mergedinto", "常勇")
	createdID3 := m3.CreatedPeople[0].ID
	env3.db.Model(&model.Person{}).Where("id = ?", createdID3).Updates(map[string]any{"merged_into": "other-id"})
	rb3, err := env3.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).RollbackRun(context.Background(), res3.RunID)
	if err == nil || !IsRollbackConflict(err) || len(rb3.Conflicts) == 0 || rb3.Conflicts[0].Kind != "state_changed" {
		t.Fatalf("merged_into state_changed wrong: %+v err=%v", rb3, err)
	}

	// hash_mismatch
	env4 := newPersonTestEnv(t)
	res4, m4 := personTestWriteCreateRun(t, env4, "b-hash", "常勇")
	createdID4 := m4.CreatedPeople[0].ID
	env4.db.Model(&model.Person{}).Where("id = ?", createdID4).Update("summary", "被改过了")
	rb4, err := env4.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).RollbackRun(context.Background(), res4.RunID)
	if err == nil || !IsRollbackConflict(err) || len(rb4.Conflicts) == 0 || rb4.Conflicts[0].Kind != "hash_mismatch" ||
		rb4.Conflicts[0].Expected == "" || rb4.Conflicts[0].Current == "" {
		t.Fatalf("hash_mismatch conflict wrong: %+v err=%v", rb4, err)
	}

	// extra_refs: manifest 之外 fact 引用 created person
	env5 := newPersonTestEnv(t)
	res5, m5 := personTestWriteCreateRun(t, env5, "b-extra", "常勇")
	createdID5 := m5.CreatedPeople[0].ID
	env5.seedFact(model.PersonFact{PersonID: createdID5, Quote: "额外事实", SourceID: "extra-src"})
	rb5, err := env5.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).RollbackRun(context.Background(), res5.RunID)
	if err == nil || !IsRollbackConflict(err) || len(rb5.Conflicts) == 0 || rb5.Conflicts[0].Kind != "extra_refs" ||
		rb5.Conflicts[0].Table != "person_facts" || !strings.Contains(rb5.Conflicts[0].Detail, "manifest 之外") {
		t.Fatalf("extra_refs conflict wrong: %+v err=%v", rb5, err)
	}

	// merged_refs: 别人 merged_into 指向 created person
	env6 := newPersonTestEnv(t)
	res6, m6 := personTestWriteCreateRun(t, env6, "b-mergedrefs", "常勇")
	createdID6 := m6.CreatedPeople[0].ID
	env6.seedPerson(model.Person{ID: "p-ref", Name: "别人", Status: model.PersonStatusMerged, MergedInto: &createdID6, Aliases: "[]"})
	rb6, err := env6.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).RollbackRun(context.Background(), res6.RunID)
	if err == nil || !IsRollbackConflict(err) || len(rb6.Conflicts) == 0 || rb6.Conflicts[0].Kind != "merged_refs" ||
		rb6.Conflicts[0].Table != "people" {
		t.Fatalf("merged_refs conflict wrong: %+v err=%v", rb6, err)
	}

	// run not found / invalid manifest.
	b7 := newPersonTestEnv(t).newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{})
	if _, err := b7.RollbackRun(context.Background(), "no-such-run"); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("missing run error wrong: %v", err)
	}
	envBad := newPersonTestEnv(t)
	envBad.db.Create(&model.PersonBuildRun{ID: "bad-run", BatchID: "b", UserID: "u1", Mode: "enrich", Status: model.PersonBuildStatusApplied, ManifestJSON: "{bad"})
	if _, err := envBad.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).RollbackRun(context.Background(), "bad-run"); err == nil || !strings.Contains(err.Error(), "parse manifest") {
		t.Fatalf("bad manifest error wrong: %v", err)
	}
}

func TestPersonBuildWrite_RollbackUpdatedRowsAndRestore(t *testing.T) {
	env := newPersonTestEnv(t)
	// current rows (after state)
	upAfter := env.seedPerson(model.Person{ID: "up", Name: "新名", Aliases: `["阿勇"]`, Relation: "弟弟", Summary: "新摘要", Circle: "家人", IsCore: true, LastMentionedAt: personTestTimePtr(env.now)})
	upBefore := upAfter
	upBefore.Name = "旧名"
	upBefore.Aliases = `[]`
	upBefore.Relation = ""
	upBefore.Summary = "旧摘要"
	upBefore.IsCore = false
	upBefore.Circle = ""
	upBefore.UpdatedAt = env.now.Add(-24 * time.Hour)

	ufAfter := env.seedFact(model.PersonFact{ID: "uf", PersonID: "up", Quote: "新原话", Topic: "新主题", Status: model.PersonFactStatusRemoved})
	ufBefore := ufAfter
	ufBefore.Quote = "旧原话"
	ufBefore.QuoteHash = service.PersonQuoteHash("旧原话")
	ufBefore.Topic = "旧主题"
	ufBefore.Status = model.PersonFactStatusActive
	ufBefore.UpdatedAt = env.now.Add(-24 * time.Hour)

	pfUpAfter := env.seedProfileFact(model.UserProfileFact{ID: "pf-up", Field: "家庭结构", Value: "新值", Status: model.FactStatusOutdated, InvalidatedAt: personTestTimePtr(env.now)})
	pfUpBefore := pfUpAfter
	pfUpBefore.Value = "旧值"
	pfUpBefore.Status = model.FactStatusActive
	pfUpBefore.InvalidatedAt = nil
	pfUpBefore.BatchID = "old-batch"
	pfUpBefore.Source = model.FactSourceUser
	pfUpBefore.EvidenceCount = 3

	pfCreate := env.seedProfileFact(model.UserProfileFact{ID: "pf-create", Field: "家庭结构", Value: "新增无名", Status: model.FactStatusActive})
	impAfter := env.seedProfileFact(model.UserProfileFact{ID: "imp", Field: "重要关系", Value: "常勇：弟弟", Status: model.FactStatusOutdated, InvalidatedAt: personTestTimePtr(env.now)})
	impBefore := impAfter
	impBefore.Status = model.FactStatusActive
	impBefore.InvalidatedAt = nil

	m := service.PersonBuildManifest{
		UpdatedPeople:            []service.PersonRowDiff{{Before: upBefore, After: upAfter}},
		UpdatedFacts:             []service.PersonFactRowDiff{{Before: ufBefore, After: ufAfter}},
		UpdatedProfileFacts:      []service.ProfileFactRowDiff{{Before: pfUpBefore, After: pfUpAfter}},
		CreatedProfileFacts:      []model.UserProfileFact{pfCreate},
		SourceImportantRelations: []model.UserProfileFact{impBefore},
		AfterHashes: map[string]string{
			service.HashKey("people", upAfter.ID):               personTestHash(t, "people", upAfter),
			service.HashKey("person_facts", ufAfter.ID):         personTestHash(t, "person_facts", ufAfter),
			service.HashKey("user_profile_facts", pfUpAfter.ID): personTestHash(t, "user_profile_facts", pfUpAfter),
			service.HashKey("user_profile_facts", pfCreate.ID):  personTestHash(t, "user_profile_facts", pfCreate),
		},
	}
	run := personTestInsertRun(t, env, "run-updated", "b-updated", "u1", model.PersonBuildStatusApplied, m)
	rb, err := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).RollbackRun(context.Background(), run.ID)
	if err != nil || rb == nil || len(rb.Conflicts) != 0 {
		t.Fatalf("rollback updated rows failed: %+v err=%v", rb, err)
	}
	if rb.RestoredPeople != 1 || rb.RestoredFacts != 1 || rb.RestoredProfile != 1 {
		t.Fatalf("rollback restore counts wrong: %+v", rb)
	}
	gotUp, _ := env.people.FindByID(context.Background(), "u1", "up")
	if gotUp.Name != "旧名" || gotUp.Aliases != `[]` || gotUp.Relation != "" || gotUp.Summary != "旧摘要" || gotUp.IsCore || gotUp.Circle != "" {
		t.Fatalf("updated person not restored: %+v", gotUp)
	}
	gotUF, _ := env.facts.FindFactByID(context.Background(), "u1", "uf")
	if gotUF.Quote != "旧原话" || gotUF.QuoteHash != service.PersonQuoteHash("旧原话") || gotUF.Topic != "旧主题" || gotUF.Status != model.PersonFactStatusActive {
		t.Fatalf("updated fact not restored: %+v", gotUF)
	}
	var gotPF model.UserProfileFact
	env.db.Where("id = ?", "pf-up").First(&gotPF)
	if gotPF.Value != "旧值" || gotPF.Status != model.FactStatusActive || gotPF.InvalidatedAt != nil || gotPF.BatchID != "old-batch" || gotPF.Source != model.FactSourceUser || gotPF.EvidenceCount != 3 {
		t.Fatalf("updated profile fact not restored: %+v", gotPF)
	}
	var createdCount int64
	env.db.Model(&model.UserProfileFact{}).Where("id = ?", "pf-create").Count(&createdCount)
	if createdCount != 0 {
		t.Error("created profile fact should be deleted")
	}
	var gotImp model.UserProfileFact
	env.db.Where("id = ?", "imp").First(&gotImp)
	if gotImp.Status != model.FactStatusActive || gotImp.InvalidatedAt != nil {
		t.Fatalf("important relation source row should restore before status: %+v", gotImp)
	}
	if runAfter, _ := env.runs.FindByID(context.Background(), run.ID); runAfter.Status != model.PersonBuildStatusRolledBack {
		t.Error("run should be marked rolled back")
	}

	// conflict matrix: missing created/updated facts/profile rows + updated people missing.
	envC := newPersonTestEnv(t)
	mc := service.PersonBuildManifest{
		UpdatedPeople:       []service.PersonRowDiff{{After: model.Person{ID: "ghost-people", UserID: "u1"}}},
		UpdatedFacts:        []service.PersonFactRowDiff{{After: model.PersonFact{ID: "ghost-uf", UserID: "u1"}}},
		CreatedFacts:        []model.PersonFact{{ID: "ghost-cf", UserID: "u1"}},
		UpdatedProfileFacts: []service.ProfileFactRowDiff{{After: model.UserProfileFact{ID: "ghost-upf", UserID: "u1"}}},
		CreatedProfileFacts: []model.UserProfileFact{{ID: "ghost-cpf", UserID: "u1"}},
		AfterHashes:         map[string]string{},
	}
	rc := personTestInsertRun(t, envC, "run-missing", "b-missing", "u1", model.PersonBuildStatusApplied, mc)
	rbc, err := envC.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).RollbackRun(context.Background(), rc.ID)
	if err == nil || !IsRollbackConflict(err) || len(rbc.Conflicts) != 5 {
		t.Fatalf("missing conflict matrix wrong: rb=%+v err=%v", rbc, err)
	}
	kinds := map[string]int{}
	for _, c := range rbc.Conflicts {
		kinds[c.Table+":"+c.Kind]++
	}
	if kinds["people:missing"] != 1 || kinds["person_facts:missing"] != 2 || kinds["user_profile_facts:missing"] != 2 {
		t.Errorf("missing conflicts wrong: %+v", rbc.Conflicts)
	}

	// hash mismatch matrix: updated person/fact/profile, created fact/profile, created person.
	envH := newPersonTestEnv(t)
	hPerson := envH.seedPerson(model.Person{ID: "hp", Name: "常勇"})
	hFact := envH.seedFact(model.PersonFact{ID: "hf", PersonID: "hp", Quote: "事实"})
	hPf := envH.seedProfileFact(model.UserProfileFact{ID: "hpf", Field: "家庭结构", Value: "有丈夫"})
	mh := service.PersonBuildManifest{
		CreatedPeople:       []model.Person{hPerson},
		UpdatedPeople:       []service.PersonRowDiff{{After: hPerson}},
		UpdatedFacts:        []service.PersonFactRowDiff{{After: hFact}},
		CreatedFacts:        []model.PersonFact{hFact},
		UpdatedProfileFacts: []service.ProfileFactRowDiff{{After: hPf}},
		CreatedProfileFacts: []model.UserProfileFact{hPf},
		AfterHashes: map[string]string{
			service.HashKey("people", hPerson.ID):         "bad-people",
			service.HashKey("person_facts", hFact.ID):     "bad-fact",
			service.HashKey("user_profile_facts", hPf.ID): "bad-profile",
		},
	}
	rh := personTestInsertRun(t, envH, "run-hashmismatch", "b-hashmismatch", "u1", model.PersonBuildStatusApplied, mh)
	rbh, err := envH.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).RollbackRun(context.Background(), rh.ID)
	if err == nil || !IsRollbackConflict(err) || len(rbh.Conflicts) < 5 {
		t.Fatalf("hash mismatch matrix wrong: rb=%+v err=%v", rbh, err)
	}
	for _, c := range rbh.Conflicts {
		if c.Kind != "hash_mismatch" || c.Expected != "bad-people" && c.Expected != "bad-fact" && c.Expected != "bad-profile" || c.Current == "" {
			t.Errorf("hash mismatch entry wrong: %+v", c)
		}
	}
}

func TestPersonBuildWrite_RollbackBatch(t *testing.T) {
	env := newPersonTestEnv(t)
	// two users in same batch.
	mk := func(userID, name string) (*PersonBuildWriteResult, service.PersonBuildManifest) {
		seed := service.BuildSeed{Name: name}
		plan := PersonBuildPlan{Seed: seed, Create: true, Name: name, Summary: "摘要",
			Facts: []BuildCandidateFact{{Quote: name + "事实", SourceType: model.PersonSourceMessage, SourceID: "m1"}}}
		b := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{})
		res, err := b.WriteUser(context.Background(), PersonBuildWriteOptions{
			UserID: userID, BatchID: "batch-x", Mode: "enrich", Seeds: []service.BuildSeed{seed},
			Plans: []PersonBuildPlan{plan}, BackupDir: filepath.Join(t.TempDir(), "bk"),
		})
		if err != nil {
			t.Fatalf("WriteUser %s: %v", userID, err)
		}
		return res, personTestLoadManifest(t, env, res.RunID)
	}
	res1, m1 := mk("u1", "甲人")
	res2, _ := mk("u2", "乙人")
	// make u1 conflict by changing summary.
	env.db.Model(&model.Person{}).Where("id = ?", m1.CreatedPeople[0].ID).Update("summary", "改坏")
	b := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{})
	out, err := b.RollbackBatch(context.Background(), "batch-x")
	if err == nil || out == nil || out.BatchID != "batch-x" || len(out.Results) != 2 || len(out.Conflicts) != 1 {
		t.Fatalf("batch rollback with conflict wrong: out=%+v err=%v", out, err)
	}
	if !strings.Contains(out.Conflicts[0].Detail, "run "+res1.RunID+":") {
		t.Errorf("batch conflict detail should prefix run id: %+v", out.Conflicts[0])
	}
	if r2, _ := env.runs.FindByID(context.Background(), res2.RunID); r2.Status != model.PersonBuildStatusRolledBack {
		t.Error("clean run in batch should be rolled back")
	}
	if r1, _ := env.runs.FindByID(context.Background(), res1.RunID); r1.Status != model.PersonBuildStatusApplied {
		t.Error("conflicting run should stay applied")
	}

	// clean batch + rerun idempotent.
	envClean := newPersonTestEnv(t)
	mkClean := func(userID, name string) *PersonBuildWriteResult {
		seed := service.BuildSeed{Name: name}
		plan := PersonBuildPlan{Seed: seed, Create: true, Name: name, Summary: "摘要"}
		res, err := envClean.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
			UserID: userID, BatchID: "batch-clean", Mode: "enrich", Seeds: []service.BuildSeed{seed},
			Plans: []PersonBuildPlan{plan}, BackupDir: filepath.Join(t.TempDir(), "bk"),
		})
		if err != nil {
			t.Fatalf("clean write: %v", err)
		}
		return res
	}
	mkClean("u1", "甲人")
	mkClean("u2", "乙人")
	bc := envClean.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{})
	out, err = bc.RollbackBatch(context.Background(), "batch-clean")
	if err != nil || out == nil || len(out.Results) != 2 || len(out.Conflicts) != 0 || len(out.Errors) != 0 {
		t.Fatalf("clean batch rollback wrong: out=%+v err=%v", out, err)
	}
	out, err = bc.RollbackBatch(context.Background(), "batch-clean")
	if err != nil || out == nil || len(out.Results) != 2 {
		t.Fatalf("rerun clean batch wrong: out=%+v err=%v", out, err)
	}
	for _, r := range out.Results {
		if !r.Already {
			t.Errorf("rerun should be already rolled back: %+v", r)
		}
	}

	// nonexistent batch.
	if _, err := bc.RollbackBatch(context.Background(), "batch-none"); err == nil || !strings.Contains(err.Error(), "不存在") {
		t.Fatalf("missing batch error wrong: %v", err)
	}

	// corrupt manifest + clean run in same batch.
	envErr := newPersonTestEnv(t)
	seedE := service.BuildSeed{Name: "甲人"}
	resE, err := envErr.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
		UserID: "u1", BatchID: "batch-err", Mode: "enrich", Seeds: []service.BuildSeed{seedE},
		Plans:     []PersonBuildPlan{{Seed: seedE, Create: true, Name: "甲人", Summary: "摘要"}},
		BackupDir: filepath.Join(t.TempDir(), "bk"),
	})
	if err != nil {
		t.Fatal(err)
	}
	envErr.db.Create(&model.PersonBuildRun{ID: "corrupt-run", BatchID: "batch-err", UserID: "u2", Mode: "enrich", Status: model.PersonBuildStatusApplied, ManifestJSON: "{bad"})
	out, err = envErr.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).RollbackBatch(context.Background(), "batch-err")
	if err == nil || out == nil || len(out.Errors) != 1 || !strings.Contains(out.Errors[0], "corrupt-run") || len(out.Results) != 1 || out.Results[0].RunID != resE.RunID {
		t.Fatalf("batch errors path wrong: out=%+v err=%v", out, err)
	}
}

func TestPersonBuildWrite_FinalizeManifestErrorPaths(t *testing.T) {
	env := newPersonTestEnv(t)
	b := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{})
	// empty manifest initializes hashes.
	m := service.PersonBuildManifest{}
	if err := env.db.Transaction(func(tx *gorm.DB) error { return b.finalizeManifestTx(tx, "u1", &m) }); err != nil {
		t.Fatalf("empty finalize: %v", err)
	}
	if m.AfterHashes == nil {
		t.Fatal("AfterHashes should be initialized")
	}
	// success covers UpdatedPeople/UpdatedFacts/CreatedPersonTopics/CreatedProfileFacts/UpdatedProfileFacts loops.
	pUpd := env.seedPerson(model.Person{ID: "p-upd", Name: "常勇"})
	fUpd := env.seedFact(model.PersonFact{ID: "f-upd", PersonID: "p-upd", Quote: "旧事实"})
	env.db.Create(&model.PersonTopic{ID: "t-upd", UserID: "u1", Name: "家庭", IsSeed: true})
	pfUpd := env.seedProfileFact(model.UserProfileFact{ID: "pf-upd", Field: "家庭结构", Value: "有丈夫"})
	mAll := service.PersonBuildManifest{
		UpdatedPeople:       []service.PersonRowDiff{{After: pUpd}},
		UpdatedFacts:        []service.PersonFactRowDiff{{After: fUpd}},
		CreatedPersonTopics: []model.PersonTopic{{ID: "t-upd"}},
		CreatedProfileFacts: []model.UserProfileFact{pfUpd},
		UpdatedProfileFacts: []service.ProfileFactRowDiff{{After: pfUpd}},
	}
	if err := env.db.Transaction(func(tx *gorm.DB) error { return b.finalizeManifestTx(tx, "u1", &mAll) }); err != nil {
		t.Fatalf("finalize all loops: %v", err)
	}
	for _, key := range []string{
		service.HashKey("people", pUpd.ID), service.HashKey("person_facts", fUpd.ID),
		service.HashKey("person_topics", "t-upd"), service.HashKey("user_profile_facts", pfUpd.ID),
	} {
		if mAll.AfterHashes[key] == "" {
			t.Errorf("missing after hash for %s", key)
		}
	}
	// missing row for every loop errors.
	for name, man := range map[string]service.PersonBuildManifest{
		"created_people":        {CreatedPeople: []model.Person{{ID: "ghost", UserID: "u1"}}},
		"updated_people":        {UpdatedPeople: []service.PersonRowDiff{{After: model.Person{ID: "ghost", UserID: "u1"}}}},
		"created_facts":         {CreatedFacts: []model.PersonFact{{ID: "ghost", UserID: "u1"}}},
		"updated_facts":         {UpdatedFacts: []service.PersonFactRowDiff{{After: model.PersonFact{ID: "ghost", UserID: "u1"}}}},
		"created_person_topics": {CreatedPersonTopics: []model.PersonTopic{{ID: "ghost", UserID: "u1"}}},
		"created_profile_facts": {CreatedProfileFacts: []model.UserProfileFact{{ID: "ghost", UserID: "u1"}}},
		"updated_profile_facts": {UpdatedProfileFacts: []service.ProfileFactRowDiff{{After: model.UserProfileFact{ID: "ghost", UserID: "u1"}}}},
	} {
		mm := man
		if err := env.db.Transaction(func(tx *gorm.DB) error { return b.finalizeManifestTx(tx, "u1", &mm) }); err == nil {
			t.Errorf("missing %s row must error", name)
		}
	}
	// insertPlanFactsTx: blank skipped, duplicate skipped, zero saidAt now.
	fact := &model.PersonFact{ID: "existed", UserID: "u1", PersonID: "p1", Quote: "重复事实", QuoteHash: service.PersonQuoteHash("重复事实"), Topic: "其它", SourceType: model.PersonSourceMessage, Status: model.PersonFactStatusActive}
	env.db.Create(fact)
	man := service.PersonBuildManifest{}
	err := env.db.Transaction(func(tx *gorm.DB) error {
		return b.insertPlanFactsTx(tx, "u1", "p1", []BuildCandidateFact{
			{Quote: "  "},
			{Quote: "重复事实", SourceType: model.PersonSourceMessage, SourceID: ""},
			{Quote: "新事实", SourceType: model.PersonSourceMessage, SourceID: "m1"},
		}, &man)
	})
	if err != nil || len(man.CreatedFacts) != 1 || man.CreatedFacts[0].Quote != "新事实" || man.CreatedFacts[0].SaidAt.IsZero() {
		t.Fatalf("insertPlanFactsTx helper path wrong: man=%+v err=%v", man.CreatedFacts, err)
	}
}

func TestPersonBuildWrite_WriteUserErrorAndSourceBranches(t *testing.T) {
	t.Run("existing_topic_and_long_unnamed_source", func(t *testing.T) {
		env := newPersonTestEnv(t)
		oldTopic := model.PersonTopic{ID: "old-topic", UserID: "u1", Name: "旧主题", IsSeed: false}
		if err := env.db.Create(&oldTopic).Error; err != nil {
			t.Fatal(err)
		}
		famLong := env.seedProfileFact(model.UserProfileFact{ID: "fam-long", Field: "家庭结构",
			Value: "小美（阿美）是妹妹，" + strings.Repeat("长", 50), Status: model.FactStatusActive})
		famStale := env.seedProfileFact(model.UserProfileFact{ID: "fam-stale", Field: "家庭结构",
			Value: "常勇：弟弟", Status: model.FactStatusOutdated})
		seed := service.BuildSeed{Name: "小美", Aliases: []string{"阿美"}, FieldOrigin: "家庭结构"}
		plan := PersonBuildPlan{Seed: seed, Create: true, Name: "小美", Aliases: []string{"阿美"}, Summary: ""}
		// opts row claims active for fam-stale while DB row is outdated -> skipped by before.Status check.
		staleAsActive := famStale
		staleAsActive.Status = model.FactStatusActive
		res, err := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
			UserID: "u1", BatchID: "b-long", Mode: "enrich", Seeds: []service.BuildSeed{seed},
			SourceRows: []model.UserProfileFact{famLong, staleAsActive}, Plans: []PersonBuildPlan{plan},
			BackupDir: filepath.Join(t.TempDir(), "bk"),
		})
		if err != nil {
			t.Fatalf("WriteUser: %v", err)
		}
		m := personTestLoadManifest(t, env, res.RunID)
		if len(m.CreatedPersonTopics) != 0 {
			t.Fatalf("existing topic should not be recorded as created: %+v", m.CreatedPersonTopics)
		}
		if len(m.CreatedProfileFacts) != 1 || len([]rune(m.CreatedProfileFacts[0].Value)) != 40 ||
			!strings.HasPrefix(m.CreatedProfileFacts[0].Value, "是妹妹") {
			t.Fatalf("long unnamed family fact should truncate to 40 runes: %+v", m.CreatedProfileFacts)
		}
		if len(m.UpdatedProfileFacts) != 1 || m.UpdatedProfileFacts[0].After.ID != famLong.ID {
			t.Fatalf("already-outdated DB row should be skipped: %+v", m.UpdatedProfileFacts)
		}
		var stale model.UserProfileFact
		env.db.Where("id = ?", "fam-stale").First(&stale)
		if stale.Status != model.FactStatusOutdated {
			t.Fatalf("stale row status must remain outdated: %+v", stale)
		}
	})

	t.Run("topic_create_in_tx_error_rolls_back", func(t *testing.T) {
		env := newPersonTestEnv(t)
		// 预置空 embedding 的种子 topic，避免默认测试 embedder 的 [1,0] 把新词并入种子 topic。
		var seedTopics []model.PersonTopic
		for i, name := range service.PersonTopicSeeds() {
			seedTopics = append(seedTopics, model.PersonTopic{ID: "seed-" + string(rune('a'+i)), UserID: "u1", Name: name, IsSeed: true})
		}
		if err := env.db.Create(&seedTopics).Error; err != nil {
			t.Fatalf("seed topics: %v", err)
		}
		if err := env.db.Exec(`CREATE TRIGGER pb_topic_ins_fail BEFORE INSERT ON person_topics WHEN NEW.name = '新主题' BEGIN SELECT RAISE(ABORT, 'topic boom'); END`).Error; err != nil {
			t.Fatalf("create trigger: %v", err)
		}
		seed := service.BuildSeed{Name: "常勇"}
		_, err := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
			UserID: "u1", BatchID: "b-after", Mode: "enrich", Seeds: []service.BuildSeed{seed},
			Plans: []PersonBuildPlan{{Seed: seed, Create: true, Name: "常勇", Summary: "s",
				Facts: []BuildCandidateFact{{Quote: "常勇事实", SourceType: model.PersonSourceMessage, SourceID: "m1", Topic: "新主题"}}}},
			BackupDir: filepath.Join(t.TempDir(), "bk"),
		})
		if err == nil || !strings.Contains(err.Error(), "ensure plan topic") {
			t.Fatalf("topic create error wrong: %v", err)
		}
		var peopleN, runN, factN, topicN int64
		env.db.Model(&model.Person{}).Where("user_id = ?", "u1").Count(&peopleN)
		env.db.Model(&model.PersonBuildRun{}).Where("user_id = ?", "u1").Count(&runN)
		env.db.Model(&model.PersonFact{}).Where("user_id = ?", "u1").Count(&factN)
		env.db.Model(&model.PersonTopic{}).Where("user_id = ? AND name = ?", "u1", "新主题").Count(&topicN)
		if peopleN != 0 || runN != 0 || factN != 0 || topicN != 0 {
			t.Fatalf("topic create failure must roll back tx: people=%d run=%d fact=%d topic=%d", peopleN, runN, factN, topicN)
		}
	})

	t.Run("insert_run_error", func(t *testing.T) {
		env := newPersonTestEnv(t)
		seed := service.BuildSeed{Name: "常勇"}
		failDestroyerGorm(env.db, "pb_insert_run", "create", "person_build_runs")
		_, err := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
			UserID: "u1", BatchID: "b-runerr", Mode: "enrich", Seeds: []service.BuildSeed{seed},
			Plans: []PersonBuildPlan{{Seed: seed, Create: true, Name: "常勇"}}, BackupDir: filepath.Join(t.TempDir(), "bk"),
		})
		removeDestroyerGorm(env.db, "pb_insert_run", "create")
		if err == nil || !strings.Contains(err.Error(), "insert run") {
			t.Fatalf("insert run error wrong: %v", err)
		}
	})

	t.Run("active_people_query_error", func(t *testing.T) {
		env := newPersonTestEnv(t)
		calls := 0
		cb := "pb_active_people_fail"
		env.db.Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "people" {
				calls++
				if calls == 2 {
					tx.AddError(errors.New("active people down"))
				}
			}
		})
		seed := service.BuildSeed{Name: "常勇"}
		_, err := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
			UserID: "u1", BatchID: "b-activeerr", Mode: "enrich", Seeds: []service.BuildSeed{seed},
			Plans: []PersonBuildPlan{{Seed: seed, Create: true, Name: "常勇"}}, BackupDir: filepath.Join(t.TempDir(), "bk"),
		})
		env.db.Callback().Query().Remove(cb)
		if err == nil || !strings.Contains(err.Error(), "active people down") {
			t.Fatalf("active people query error wrong: %v", err)
		}
	})

	t.Run("person_facts_insert_and_update_and_profile_errors", func(t *testing.T) {
		// create path fact insert error rolls back person and run.
		env := newPersonTestEnv(t)
		seed := service.BuildSeed{Name: "常勇"}
		failDestroyerGorm(env.db, "pb_cf_fail", "create", "person_facts")
		_, err := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
			UserID: "u1", BatchID: "b-cf", Mode: "enrich", Seeds: []service.BuildSeed{seed},
			Plans: []PersonBuildPlan{{Seed: seed, Create: true, Name: "常勇", Summary: "s",
				Facts: []BuildCandidateFact{{Quote: "常勇事实", SourceType: model.PersonSourceMessage, SourceID: "m1"}}}},
			BackupDir: filepath.Join(t.TempDir(), "bk"),
		})
		removeDestroyerGorm(env.db, "pb_cf_fail", "create")
		if err == nil || !strings.Contains(err.Error(), "insert person fact") {
			t.Fatalf("create fact insert error wrong: %v", err)
		}
		var n int64
		env.db.Model(&model.Person{}).Where("user_id = ?", "u1").Count(&n)
		if n != 0 {
			t.Fatalf("create fact failure must roll back person: %d", n)
		}
		env.db.Model(&model.PersonBuildRun{}).Where("user_id = ?", "u1").Count(&n)
		if n != 0 {
			t.Fatalf("create fact failure must roll back run: %d", n)
		}

		// update path fact insert error rolls back person update.
		env2 := newPersonTestEnv(t)
		p := env2.seedPerson(model.Person{ID: "p-upd", Name: "常勇", Aliases: "[]", Summary: "旧摘要"})
		var pRow model.Person
		if err := env2.db.Where("id = ?", p.ID).First(&pRow).Error; err != nil {
			t.Fatalf("load p row: %v", err)
		}
		pHash, herr := service.CanonicalRowHash("people", pRow)
		if herr != nil {
			t.Fatalf("hash p row: %v", herr)
		}
		seedU := service.BuildSeed{Name: "常勇"}
		failDestroyerGorm(env2.db, "pb_uf_fail", "create", "person_facts")
		_, err = env2.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
			UserID: "u1", BatchID: "b-uf", Mode: "enrich", Seeds: []service.BuildSeed{seedU},
			Plans: []PersonBuildPlan{{Seed: seedU, Create: false, TargetID: p.ID, BeforeHash: pHash, Name: "常勇", Summary: "新摘要",
				Facts: []BuildCandidateFact{{Quote: "更新事实", SourceType: model.PersonSourceMessage, SourceID: "m1"}}}},
			BackupDir: filepath.Join(t.TempDir(), "bk"),
		})
		removeDestroyerGorm(env2.db, "pb_uf_fail", "create")
		if err == nil || !strings.Contains(err.Error(), "insert person fact") {
			t.Fatalf("update fact insert error wrong: %v", err)
		}
		got, _ := env2.people.FindByID(context.Background(), "u1", p.ID)
		if got.Summary != "旧摘要" {
			t.Fatalf("update fact failure must roll back person summary: %q", got.Summary)
		}
	})

	t.Run("update_person_error", func(t *testing.T) {
		env := newPersonTestEnv(t)
		p := env.seedPerson(model.Person{ID: "p-upd", Name: "常勇", Aliases: "[]", Summary: "旧摘要"})
		var pRow model.Person
		if err := env.db.Where("id = ?", p.ID).First(&pRow).Error; err != nil {
			t.Fatalf("load p row: %v", err)
		}
		pHash, herr := service.CanonicalRowHash("people", pRow)
		if herr != nil {
			t.Fatalf("hash p row: %v", herr)
		}
		if err := env.db.Exec(`CREATE TRIGGER pb_upd_person BEFORE UPDATE ON people WHEN OLD.id = 'p-upd' BEGIN SELECT RAISE(ABORT, 'upd boom'); END`).Error; err != nil {
			t.Fatal(err)
		}
		seed := service.BuildSeed{Name: "常勇"}
		_, err := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
			UserID: "u1", BatchID: "b-upd", Mode: "enrich", Seeds: []service.BuildSeed{seed},
			Plans:     []PersonBuildPlan{{Seed: seed, Create: false, TargetID: p.ID, BeforeHash: pHash, Name: "常勇", Summary: "新摘要"}},
			BackupDir: filepath.Join(t.TempDir(), "bk"),
		})
		if err == nil || !strings.Contains(err.Error(), "upd boom") {
			t.Fatalf("update person error wrong: %v", err)
		}
		got, _ := env.people.FindByID(context.Background(), "u1", p.ID)
		if got.Summary != "旧摘要" {
			t.Fatalf("failed update should roll back summary: %q", got.Summary)
		}
	})

	t.Run("source_row_read_update_create_errors", func(t *testing.T) {
		// source row read error (2nd user_profile_facts query inside tx).
		env := newPersonTestEnv(t)
		calls := 0
		cb := "pb_src_read_fail"
		env.db.Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "user_profile_facts" {
				calls++
				if calls == 2 {
					tx.AddError(errors.New("source row read down"))
				}
			}
		})
		row := model.UserProfileFact{ID: "fam-read", Field: "家庭结构", Value: "常勇：弟弟", Status: model.FactStatusActive}
		_, err := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
			UserID: "u1", BatchID: "b-src-read", Mode: "enrich", SourceRows: []model.UserProfileFact{row},
			BackupDir: filepath.Join(t.TempDir(), "bk"),
		})
		env.db.Callback().Query().Remove(cb)
		if err == nil || !strings.Contains(err.Error(), "source row read down") {
			t.Fatalf("source row read error wrong: %v", err)
		}

		// source row update error.
		env2 := newPersonTestEnv(t)
		env2.seedProfileFact(model.UserProfileFact{ID: "fam-upd", Field: "家庭结构", Value: "常勇：弟弟"})
		failDestroyerGorm(env2.db, "pb_src_upd", "update", "user_profile_facts")
		_, err = env2.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
			UserID: "u1", BatchID: "b-src-upd", Mode: "enrich",
			SourceRows: []model.UserProfileFact{{ID: "fam-upd", Field: "家庭结构", Value: "常勇：弟弟", Status: model.FactStatusActive}},
			BackupDir:  filepath.Join(t.TempDir(), "bk"),
		})
		removeDestroyerGorm(env2.db, "pb_src_upd", "update")
		if err == nil || !strings.Contains(err.Error(), "forced update boom") {
			t.Fatalf("source row update error wrong: %v", err)
		}

		// unnamed family fact create error rolls back status update.
		env3 := newPersonTestEnv(t)
		env3.seedProfileFact(model.UserProfileFact{ID: "fam-ins", Field: "家庭结构", Value: "常勇：弟弟，还有外婆在西安"})
		failDestroyerGorm(env3.db, "pb_src_ins", "create", "user_profile_facts")
		_, err = env3.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
			UserID: "u1", BatchID: "b-src-ins", Mode: "enrich",
			SourceRows: []model.UserProfileFact{{ID: "fam-ins", Field: "家庭结构", Value: "常勇：弟弟，还有外婆在西安", Status: model.FactStatusActive}},
			BackupDir:  filepath.Join(t.TempDir(), "bk"),
		})
		removeDestroyerGorm(env3.db, "pb_src_ins", "create")
		if err == nil || !strings.Contains(err.Error(), "create unnamed family fact") {
			t.Fatalf("unnamed family create error wrong: %v", err)
		}
		var rowAfter model.UserProfileFact
		env3.db.Where("id = ?", "fam-ins").First(&rowAfter)
		if rowAfter.Status != model.FactStatusActive {
			t.Fatalf("failed unnamed create must roll back status: %+v", rowAfter)
		}
	})
}

func TestPersonBuildWrite_RollbackRunErrorBranches(t *testing.T) {
	ctx := context.Background()
	env := newPersonTestEnv(t)
	b := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{})

	pClean := env.seedPerson(model.Person{ID: "p-clean", Name: "待删人", Aliases: "[]"})
	pUpAfter := env.seedPerson(model.Person{ID: "p-upd-rb", Name: "新名", Aliases: `["阿勇"]`, Summary: "新摘要"})
	pUpBefore := pUpAfter
	pUpBefore.Name = "旧名"
	pUpBefore.Aliases = "[]"
	pUpBefore.Summary = "旧摘要"
	fUpAfter := env.seedFact(model.PersonFact{ID: "f-upd-rb", PersonID: pUpAfter.ID, Quote: "新事实", Topic: "新"})
	fUpBefore := fUpAfter
	fUpBefore.Quote = "旧事实"
	fUpBefore.QuoteHash = service.PersonQuoteHash("旧事实")
	fUpBefore.Topic = "旧"
	pfUpAfter := env.seedProfileFact(model.UserProfileFact{ID: "pf-upd-rb", Field: "家庭结构", Value: "新值", Status: model.FactStatusOutdated})
	pfUpBefore := pfUpAfter
	pfUpBefore.Value = "旧值"
	pfUpBefore.Status = model.FactStatusActive
	pfCreated := env.seedProfileFact(model.UserProfileFact{ID: "pf-created-rb", Field: "家庭结构", Value: "新增无名", Status: model.FactStatusActive})
	pfSource := env.seedProfileFact(model.UserProfileFact{ID: "pf-src-rb", Field: "重要关系", Value: "常勇：弟弟", Status: model.FactStatusOutdated})
	nonSeedTopic := model.PersonTopic{ID: "topic-rb-x", UserID: "u1", Name: "自定义主题", IsSeed: false}
	seedTopic := model.PersonTopic{ID: "topic-rb-seed", UserID: "u1", Name: "家庭", IsSeed: true}
	if err := env.db.Create(&nonSeedTopic).Error; err != nil {
		t.Fatal(err)
	}
	if err := env.db.Create(&seedTopic).Error; err != nil {
		t.Fatal(err)
	}
	pCleanHash := personTestHash(t, "people", pClean)
	pUpHash := personTestHash(t, "people", pUpAfter)
	fUpHash := personTestHash(t, "person_facts", fUpAfter)
	pfUpHash := personTestHash(t, "user_profile_facts", pfUpAfter)
	pfCreatedHash := personTestHash(t, "user_profile_facts", pfCreated)
	runSeq := 0
	mkRun := func(m service.PersonBuildManifest) string {
		runSeq++
		id := fmt.Sprintf("rb-err-run-%d", runSeq)
		personTestInsertRun(t, env, id, "batch-rb-err", "u1", model.PersonBuildStatusApplied, m)
		return id
	}

	t.Run("run_lookup_error", func(t *testing.T) {
		failDestroyerGorm(env.db, "rb_lookup_q", "query", "person_build_runs")
		_, err := b.RollbackRun(ctx, "any-run")
		removeDestroyerGorm(env.db, "rb_lookup_q", "query")
		if err == nil || !strings.Contains(err.Error(), "forced query boom") {
			t.Fatalf("run lookup error wrong: %v", err)
		}
	})

	t.Run("rollback_batch_list_error", func(t *testing.T) {
		failDestroyerGorm(env.db, "rb_batch_q", "query", "person_build_runs")
		_, err := b.RollbackBatch(ctx, "batch-err")
		removeDestroyerGorm(env.db, "rb_batch_q", "query")
		if err == nil || !strings.Contains(err.Error(), "forced query boom") {
			t.Fatalf("batch list error wrong: %v", err)
		}
	})

	t.Run("created_people_query_error", func(t *testing.T) {
		id := mkRun(service.PersonBuildManifest{CreatedPeople: []model.Person{pClean}})
		failDestroyerGorm(env.db, "rb_cp_q", "query", "people")
		_, err := b.RollbackRun(ctx, id)
		removeDestroyerGorm(env.db, "rb_cp_q", "query")
		if err == nil || !strings.Contains(err.Error(), "forced query boom") {
			t.Fatalf("created people query error wrong: %v", err)
		}
	})

	t.Run("updated_people_query_error", func(t *testing.T) {
		id := mkRun(service.PersonBuildManifest{UpdatedPeople: []service.PersonRowDiff{{Before: pUpBefore, After: pUpAfter}}})
		failDestroyerGorm(env.db, "rb_up_q", "query", "people")
		_, err := b.RollbackRun(ctx, id)
		removeDestroyerGorm(env.db, "rb_up_q", "query")
		if err == nil || !strings.Contains(err.Error(), "forced query boom") {
			t.Fatalf("updated people query error wrong: %v", err)
		}
	})

	t.Run("updated_and_created_fact_query_errors", func(t *testing.T) {
		failDestroyerGorm(env.db, "rb_uf_q", "query", "person_facts")
		id := mkRun(service.PersonBuildManifest{UpdatedFacts: []service.PersonFactRowDiff{{Before: fUpBefore, After: fUpAfter}}})
		_, err := b.RollbackRun(ctx, id)
		removeDestroyerGorm(env.db, "rb_uf_q", "query")
		if err == nil || !strings.Contains(err.Error(), "forced query boom") {
			t.Fatalf("updated fact query error wrong: %v", err)
		}
		failDestroyerGorm(env.db, "rb_cf_q", "query", "person_facts")
		id2 := mkRun(service.PersonBuildManifest{CreatedFacts: []model.PersonFact{fUpAfter}})
		_, err = b.RollbackRun(ctx, id2)
		removeDestroyerGorm(env.db, "rb_cf_q", "query")
		if err == nil || !strings.Contains(err.Error(), "forced query boom") {
			t.Fatalf("created fact query error wrong: %v", err)
		}
	})

	t.Run("created_and_updated_profile_query_errors", func(t *testing.T) {
		failDestroyerGorm(env.db, "rb_cpf_q", "query", "user_profile_facts")
		id := mkRun(service.PersonBuildManifest{CreatedProfileFacts: []model.UserProfileFact{pfCreated}})
		_, err := b.RollbackRun(ctx, id)
		removeDestroyerGorm(env.db, "rb_cpf_q", "query")
		if err == nil || !strings.Contains(err.Error(), "forced query boom") {
			t.Fatalf("created profile query error wrong: %v", err)
		}
		failDestroyerGorm(env.db, "rb_upf_q", "query", "user_profile_facts")
		id2 := mkRun(service.PersonBuildManifest{UpdatedProfileFacts: []service.ProfileFactRowDiff{{Before: pfUpBefore, After: pfUpAfter}}})
		_, err = b.RollbackRun(ctx, id2)
		removeDestroyerGorm(env.db, "rb_upf_q", "query")
		if err == nil || !strings.Contains(err.Error(), "forced query boom") {
			t.Fatalf("updated profile query error wrong: %v", err)
		}
	})

	t.Run("created_person_extra_and_merged_refs_query_errors", func(t *testing.T) {
		m := service.PersonBuildManifest{
			CreatedPeople: []model.Person{pClean},
			AfterHashes:   map[string]string{service.HashKey("people", pClean.ID): pCleanHash},
		}
		id := mkRun(m)
		failDestroyerGorm(env.db, "rb_extra_q", "query", "person_facts")
		_, err := b.RollbackRun(ctx, id)
		removeDestroyerGorm(env.db, "rb_extra_q", "query")
		if err == nil || !strings.Contains(err.Error(), "forced query boom") {
			t.Fatalf("extra facts query error wrong: %v", err)
		}
		id2 := mkRun(m)
		calls := 0
		cb := "rb_merged_q"
		env.db.Callback().Query().Before("gorm:query").Register(cb, func(tx *gorm.DB) {
			if tx.Statement != nil && tx.Statement.Table == "people" {
				calls++
				if calls == 2 {
					tx.AddError(errors.New("merged refs down"))
				}
			}
		})
		_, err = b.RollbackRun(ctx, id2)
		env.db.Callback().Query().Remove(cb)
		if err == nil || !strings.Contains(err.Error(), "merged refs down") {
			t.Fatalf("merged refs query error wrong: %v", err)
		}
	})

	t.Run("inverse_operation_errors", func(t *testing.T) {
		// delete created facts / people
		id := mkRun(service.PersonBuildManifest{CreatedFacts: []model.PersonFact{fUpAfter}, AfterHashes: map[string]string{service.HashKey("person_facts", fUpAfter.ID): fUpHash}})
		failDestroyerGorm(env.db, "rb_del_cf", "delete", "person_facts")
		_, err := b.RollbackRun(ctx, id)
		removeDestroyerGorm(env.db, "rb_del_cf", "delete")
		if err == nil || !strings.Contains(err.Error(), "forced delete boom") {
			t.Fatalf("delete created facts error wrong: %v", err)
		}
		mClean := service.PersonBuildManifest{CreatedPeople: []model.Person{pClean}, AfterHashes: map[string]string{service.HashKey("people", pClean.ID): pCleanHash}}
		id2 := mkRun(mClean)
		failDestroyerGorm(env.db, "rb_del_cp", "delete", "people")
		_, err = b.RollbackRun(ctx, id2)
		removeDestroyerGorm(env.db, "rb_del_cp", "delete")
		if err == nil || !strings.Contains(err.Error(), "forced delete boom") {
			t.Fatalf("delete created people error wrong: %v", err)
		}
		// restore updated people / facts / profile
		id3 := mkRun(service.PersonBuildManifest{UpdatedPeople: []service.PersonRowDiff{{Before: pUpBefore, After: pUpAfter}}, AfterHashes: map[string]string{service.HashKey("people", pUpAfter.ID): pUpHash}})
		failDestroyerGorm(env.db, "rb_upd_up", "update", "people")
		_, err = b.RollbackRun(ctx, id3)
		removeDestroyerGorm(env.db, "rb_upd_up", "update")
		if err == nil || !strings.Contains(err.Error(), "forced update boom") {
			t.Fatalf("restore updated people error wrong: %v", err)
		}
		id4 := mkRun(service.PersonBuildManifest{UpdatedFacts: []service.PersonFactRowDiff{{Before: fUpBefore, After: fUpAfter}}, AfterHashes: map[string]string{service.HashKey("person_facts", fUpAfter.ID): fUpHash}})
		failDestroyerGorm(env.db, "rb_upd_uf", "update", "person_facts")
		_, err = b.RollbackRun(ctx, id4)
		removeDestroyerGorm(env.db, "rb_upd_uf", "update")
		if err == nil || !strings.Contains(err.Error(), "forced update boom") {
			t.Fatalf("restore updated facts error wrong: %v", err)
		}
		id5 := mkRun(service.PersonBuildManifest{UpdatedProfileFacts: []service.ProfileFactRowDiff{{Before: pfUpBefore, After: pfUpAfter}}, AfterHashes: map[string]string{service.HashKey("user_profile_facts", pfUpAfter.ID): pfUpHash}})
		failDestroyerGorm(env.db, "rb_upd_upf", "update", "user_profile_facts")
		_, err = b.RollbackRun(ctx, id5)
		removeDestroyerGorm(env.db, "rb_upd_upf", "update")
		if err == nil || !strings.Contains(err.Error(), "forced update boom") {
			t.Fatalf("restore updated profile error wrong: %v", err)
		}
		// delete created profile
		id6 := mkRun(service.PersonBuildManifest{CreatedProfileFacts: []model.UserProfileFact{pfCreated}, AfterHashes: map[string]string{service.HashKey("user_profile_facts", pfCreated.ID): pfCreatedHash}})
		failDestroyerGorm(env.db, "rb_del_cpf", "delete", "user_profile_facts")
		_, err = b.RollbackRun(ctx, id6)
		removeDestroyerGorm(env.db, "rb_del_cpf", "delete")
		if err == nil || !strings.Contains(err.Error(), "forced delete boom") {
			t.Fatalf("delete created profile error wrong: %v", err)
		}
		// restore source important relations
		id7 := mkRun(service.PersonBuildManifest{SourceImportantRelations: []model.UserProfileFact{*(&pfSource)}})
		failDestroyerGorm(env.db, "rb_src_imp", "update", "user_profile_facts")
		_, err = b.RollbackRun(ctx, id7)
		removeDestroyerGorm(env.db, "rb_src_imp", "update")
		if err == nil || !strings.Contains(err.Error(), "forced update boom") {
			t.Fatalf("restore source important relations error wrong: %v", err)
		}
	})

	t.Run("topic_refs_count_and_delete_errors_and_seed_skip", func(t *testing.T) {
		mTopic := service.PersonBuildManifest{CreatedPersonTopics: []model.PersonTopic{nonSeedTopic}}
		id := mkRun(mTopic)
		failDestroyerGorm(env.db, "rb_topic_cnt", "query", "person_facts")
		_, err := b.RollbackRun(ctx, id)
		removeDestroyerGorm(env.db, "rb_topic_cnt", "query")
		if err == nil || !strings.Contains(err.Error(), "forced query boom") {
			t.Fatalf("topic refs count error wrong: %v", err)
		}
		id2 := mkRun(mTopic)
		failDestroyerGorm(env.db, "rb_topic_del", "delete", "person_topics")
		_, err = b.RollbackRun(ctx, id2)
		removeDestroyerGorm(env.db, "rb_topic_del", "delete")
		if err == nil || !strings.Contains(err.Error(), "forced delete boom") {
			t.Fatalf("topic delete error wrong: %v", err)
		}
		// seed topic is skipped on rollback and succeeds.
		id3 := mkRun(service.PersonBuildManifest{CreatedPersonTopics: []model.PersonTopic{seedTopic}})
		rb, err := b.RollbackRun(ctx, id3)
		if err != nil || rb == nil || rb.Already || rb.DeletedTopics != 0 || len(rb.Conflicts) != 0 {
			t.Fatalf("seed topic rollback should skip/no-op: rb=%+v err=%v", rb, err)
		}
		var cnt int64
		env.db.Model(&model.PersonTopic{}).Where("id = ?", seedTopic.ID).Count(&cnt)
		if cnt != 1 {
			t.Fatalf("seed topic must remain: count=%d", cnt)
		}
	})
}

func TestPersonBuildWrite_ReviewRegressionGuards(t *testing.T) {
	t.Run("pure_unnamed_family_row_not_migrated_even_with_user_seed", func(t *testing.T) {
		env := newPersonTestEnv(t)
		row := env.seedProfileFact(model.UserProfileFact{ID: "fam-cj", Field: "家庭结构", Value: "CJ的外婆同住", Status: model.FactStatusActive})
		seed := service.BuildSeed{Name: "CJ", FieldOrigin: "重要关系", SourceFactIDs: []string{"imp-other"}}
		plan := PersonBuildPlan{Seed: seed, Create: true, Name: "CJ", Summary: ""}
		res, err := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
			UserID: "u1", BatchID: "b-cj", Mode: "profile-only", Seeds: []service.BuildSeed{seed},
			SourceRows: []model.UserProfileFact{row}, Plans: []PersonBuildPlan{plan},
			BackupDir: filepath.Join(t.TempDir(), "bk"),
		})
		if err != nil || res.Created != 1 {
			t.Fatalf("WriteUser: res=%+v err=%v", res, err)
		}
		var after model.UserProfileFact
		if err := env.db.Where("id = ?", row.ID).First(&after).Error; err != nil {
			t.Fatalf("load row: %v", err)
		}
		if after.Status != model.FactStatusActive {
			t.Fatalf("pure unnamed row must stay active, got %s", after.Status)
		}
		m := personTestLoadManifest(t, env, res.RunID)
		if len(m.UpdatedProfileFacts) != 0 || len(m.CreatedProfileFacts) != 0 {
			t.Fatalf("pure unnamed row must not produce profile diffs: %+v", m)
		}
	})

	t.Run("skipped_plan_preserves_family_source_row", func(t *testing.T) {
		env := newPersonTestEnv(t)
		row := env.seedProfileFact(model.UserProfileFact{ID: "fam-skip", Field: "家庭结构", Value: "常勇：弟弟", Status: model.FactStatusActive})
		seed := service.BuildSeed{Name: "常勇", FieldOrigin: "家庭结构", SourceFactIDs: []string{row.ID}}
		plan := PersonBuildPlan{Seed: seed, Create: true, Name: "常勇", SkipReason: "摘要生成失败/空/超限，跳过该人: boom"}
		res, err := env.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
			UserID: "u1", BatchID: "b-skip-src", Mode: "enrich", Seeds: []service.BuildSeed{seed},
			SourceRows: []model.UserProfileFact{row}, Plans: []PersonBuildPlan{plan},
			BackupDir: filepath.Join(t.TempDir(), "bk"),
		})
		if err != nil || res.Created != 0 || len(res.Skipped) != 1 {
			t.Fatalf("WriteUser: res=%+v err=%v", res, err)
		}
		var after model.UserProfileFact
		if err := env.db.Where("id = ?", row.ID).First(&after).Error; err != nil {
			t.Fatalf("load row: %v", err)
		}
		if after.Status != model.FactStatusActive {
			t.Fatalf("skipped plan must keep source row active, got %s", after.Status)
		}
		m := personTestLoadManifest(t, env, res.RunID)
		if len(m.UpdatedProfileFacts) != 0 || len(m.CreatedProfileFacts) != 0 {
			t.Fatalf("skipped plan must not migrate profile rows: %+v", m)
		}
	})

	t.Run("update_hash_mismatch_skips_and_keeps_card", func(t *testing.T) {
		env := newPersonTestEnv(t)
		p := env.seedPerson(model.Person{ID: "p-hash", Name: "常勇", Aliases: "[]", Summary: "旧摘要"})
		row := env.seedProfileFact(model.UserProfileFact{ID: "fam-hash", Field: "家庭结构", Value: "常勇：弟弟", Status: model.FactStatusActive})
		seed := service.BuildSeed{Name: "常勇", FieldOrigin: "家庭结构", SourceFactIDs: []string{row.ID}}
		for _, beforeHash := range []string{"bogus-hash", ""} {
			env2 := newPersonTestEnv(t)
			p2 := env2.seedPerson(model.Person{ID: "p-hash", Name: "常勇", Aliases: "[]", Summary: "旧摘要"})
			row2 := env2.seedProfileFact(model.UserProfileFact{ID: "fam-hash", Field: "家庭结构", Value: "常勇：弟弟", Status: model.FactStatusActive})
			seed2 := service.BuildSeed{Name: "常勇", FieldOrigin: "家庭结构", SourceFactIDs: []string{row2.ID}}
			plan := PersonBuildPlan{Seed: seed2, Create: false, TargetID: p2.ID, BeforeHash: beforeHash, Name: "常勇", Summary: "新摘要"}
			res, err := env2.newBuilder(config.DefaultPersonConfig(), &personTestFakeLLM{}).WriteUser(context.Background(), PersonBuildWriteOptions{
				UserID: "u1", BatchID: "b-hash", Mode: "enrich", Seeds: []service.BuildSeed{seed2},
				SourceRows: []model.UserProfileFact{row2}, Plans: []PersonBuildPlan{plan},
				BackupDir: filepath.Join(t.TempDir(), "bk"),
			})
			if err != nil || res.Updated != 0 || len(res.Skipped) != 1 || !strings.Contains(res.Skipped[0].Reason, "目标卡内容已变化") {
				t.Fatalf("hash %q: res=%+v err=%v", beforeHash, res, err)
			}
			got, _ := env2.people.FindByID(context.Background(), "u1", p2.ID)
			if got == nil || got.Summary != "旧摘要" {
				t.Fatalf("hash %q: old card must not be overwritten: %+v", beforeHash, got)
			}
			var rowAfter model.UserProfileFact
			env2.db.Where("id = ?", row2.ID).First(&rowAfter)
			if rowAfter.Status != model.FactStatusActive {
				t.Fatalf("hash %q: skipped plan must keep source row active: %+v", beforeHash, rowAfter)
			}
		}
		_ = p
		_ = seed
	})
}
