package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/config"
	"xhan-helper/internal/idgen"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestReadDiscoverReport(t *testing.T) {
	dir := t.TempDir()
	good := filepath.Join(dir, "good.json")
	if err := os.WriteFile(good, []byte(`{"discover":[{"user_id":"u1","candidates":[{"name":"任幸","class":"strong"}]}]}`), 0o600); err != nil {
		t.Fatalf("write report: %v", err)
	}
	users, err := readDiscoverReport(good)
	if err != nil || len(users) != 1 || users[0].UserID != "u1" || len(users[0].Candidates) != 1 {
		t.Fatalf("read good report: users=%+v err=%v", users, err)
	}
	if _, err := readDiscoverReport(filepath.Join(dir, "missing.json")); err == nil || !strings.Contains(err.Error(), "读取 discover 报告") {
		t.Fatalf("missing file err = %v", err)
	}
	bad := filepath.Join(dir, "bad.json")
	if err := os.WriteFile(bad, []byte(`{`), 0o600); err != nil {
		t.Fatalf("write bad: %v", err)
	}
	if _, err := readDiscoverReport(bad); err == nil || !strings.Contains(err.Error(), "解析 discover 报告") {
		t.Fatalf("bad json err = %v", err)
	}
	empty := filepath.Join(dir, "empty.json")
	if err := os.WriteFile(empty, []byte(`{"action":"discover"}`), 0o600); err != nil {
		t.Fatalf("write empty: %v", err)
	}
	if _, err := readDiscoverReport(empty); err == nil || !strings.Contains(err.Error(), "没有 discover 结果") {
		t.Fatalf("empty report err = %v", err)
	}
}

func TestSelectAcceptCandidates(t *testing.T) {
	strong := agent.DiscoverCandidate{Name: "任幸", Class: "strong"}
	strong2 := agent.DiscoverCandidate{Name: "志菲", Class: "strong"}
	weak := agent.DiscoverCandidate{Name: "乐乐", Class: "weak"}
	users := []discoverUserReport{{UserID: "u1", Candidates: []agent.DiscoverCandidate{strong, strong2, weak}}}

	uid, got, err := selectAcceptCandidates(users, "", "任幸，志菲 任幸")
	if err != nil || uid != "u1" || len(got) != 2 || got[0].Name != "任幸" || got[1].Name != "志菲" {
		t.Fatalf("select ok path wrong: uid=%q got=%+v err=%v", uid, got, err)
	}
	if _, _, err := selectAcceptCandidates(users, "u1", "乐乐"); err == nil || !strings.Contains(err.Error(), "不是 strong") {
		t.Fatalf("weak candidate err = %v", err)
	}
	if _, _, err := selectAcceptCandidates(users, "", "不存在"); err == nil || !strings.Contains(err.Error(), "报告中没有候选") {
		t.Fatalf("unknown candidate err = %v", err)
	}
	if _, _, err := selectAcceptCandidates(users, "", " , "); err == nil || !strings.Contains(err.Error(), "--accept 不能为空") {
		t.Fatalf("empty names err = %v", err)
	}
	if _, _, err := selectAcceptCandidates(users, "u2", "任幸"); err == nil || !strings.Contains(err.Error(), "报告中没有用户") {
		t.Fatalf("wrong user err = %v", err)
	}
	if _, _, err := selectAcceptCandidates([]discoverUserReport{users[0], {UserID: "u2"}}, "", "任幸"); err == nil || !strings.Contains(err.Error(), "--user 指定") {
		t.Fatalf("multi-user err = %v", err)
	}
	if uid, got, err := selectAcceptCandidates([]discoverUserReport{users[0], {UserID: "u2"}}, "u1", "任幸"); err != nil || uid != "u1" || len(got) != 1 {
		t.Fatalf("multi-user with --user wrong: uid=%q got=%+v err=%v", uid, got, err)
	}
	if _, _, err := selectAcceptCandidates([]discoverUserReport{{UserID: "u1", Error: "boom"}}, "", "任幸"); err == nil || !strings.Contains(err.Error(), "有错误") {
		t.Fatalf("errored report user err = %v", err)
	}
	if _, _, err := selectAcceptCandidates([]discoverUserReport{{UserID: "u1", BudgetExhausted: true}}, "", "任幸"); err == nil || !strings.Contains(err.Error(), "预算中止") {
		t.Fatalf("budget exhausted report err = %v", err)
	}
	dup := []discoverUserReport{{UserID: "u1", Candidates: []agent.DiscoverCandidate{{Name: "任幸", Class: "strong"}, {Name: "任幸", Class: "strong"}}}}
	if _, _, err := selectAcceptCandidates(dup, "", "任幸"); err == nil || !strings.Contains(err.Error(), "不唯一") {
		t.Fatalf("duplicate candidate err = %v", err)
	}
	if _, _, err := selectAcceptCandidates(nil, "", "任幸"); err == nil || !strings.Contains(err.Error(), "没有 discover 结果") {
		t.Fatalf("no users err = %v", err)
	}
	if _, _, err := selectAcceptCandidates([]discoverUserReport{{UserID: "  "}}, "", "任幸"); err == nil || !strings.Contains(err.Error(), "user_id 为空") {
		t.Fatalf("empty user_id err = %v", err)
	}
}

type acceptTestEmbedder struct{}

func (acceptTestEmbedder) Embed(context.Context, string) ([]float64, error) {
	return []float64{1, 0}, nil
}
func (acceptTestEmbedder) ModelName() string { return "test" }

func TestRunAccept_DryRunWriteAndErrors(t *testing.T) {
	if err := idgen.Init(1); err != nil {
		t.Fatalf("idgen: %v", err)
	}
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "accept_test.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&model.Person{}, &model.PersonFact{}, &model.PersonTopic{}, &model.PersonBuildRun{},
		&model.UserMemory{}, &model.Event{}, &model.Message{}, &model.Conversation{}, &model.UserProfileFact{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	rt := service.NewConversationRuntime()
	people := service.NewPersonRepo(db)
	facts := service.NewPersonFactRepo(db)
	topics := service.NewPersonTopicRepo(db)
	mems := service.NewUserMemoryRepo(db)
	builder := agent.NewPersonBuilder(&agent.PersonBuilderDeps{
		FlashLLM: &fakeBudgetInner{syncFn: func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: "任幸是用户妻子CJ的姐姐常珍与姐夫任恒飞的女儿。", Usage: &llm.Usage{TotalTokens: 12}}, nil
		}},
		People: people, Facts: facts, Topics: topics, Profile: service.NewUserProfileFactRepo(db),
		Memories: mems, Events: service.NewEventRepo(db), Messages: service.NewMessageRepo(db, rt),
		Conversations: service.NewConversationRepo(db, rt), Runs: service.NewPersonBuildRunRepo(db), Embedder: acceptTestEmbedder{},
	}, config.DefaultPersonConfig())
	mem := model.UserMemory{ID: "mem-1", UserID: "u1", MemoryKey: "k1", ContentHash: "h1", Source: "conversation",
		Topic: "家人", MemoryValue: "任幸是CJ的姐姐常珍与姐夫任恒飞的女儿。", CreatedAt: time.Now().UTC()}
	if err := mems.Create(context.Background(), &mem); err != nil {
		t.Fatalf("create memory: %v", err)
	}
	reportPath := filepath.Join(dir, "discover.json")
	reportJSON := `{"discover":[{"user_id":"u1","candidates":[{"name":"任幸","aliases":["小任幸"],"relation":"用户的外甥女","is_core":true,"class":"strong","evidence":[{"memory_id":"mem-1","quote":"任幸是CJ的姐姐常珍与姐夫任恒飞的女儿。","topic":"家人"}]}]}]}`
	if err := os.WriteFile(reportPath, []byte(reportJSON), 0o600); err != nil {
		t.Fatalf("write report: %v", err)
	}
	cfg := &config.Config{DB: config.DBConfig{Driver: "sqlite", Database: dbPath}}

	// dry-run：只预览，不写人物表。
	budget := &budgetLLM{inner: &fakeBudgetInner{syncFn: func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		return llm.Message{Content: "任幸是用户妻子CJ的姐姐常珍与姐夫任恒飞的女儿。", Usage: &llm.Usage{TotalTokens: 12}}, nil
	}}, limit: 1000}
	report := &buildReport{}
	if code := runAccept(context.Background(), builder, cfg, budget, "", reportPath, "任幸", false, report); code != 0 {
		t.Fatalf("dry-run exit=%d report=%+v", code, report)
	}
	if len(report.Accept) != 1 || report.Accept[0].Candidates[0].Action != "planned" ||
		report.Accept[0].Candidates[0].Facts != 1 || report.Accept[0].RunID != "" {
		t.Fatalf("dry-run report wrong: %+v", report.Accept)
	}
	active, err := people.ListAllActive(context.Background(), "u1")
	if err != nil || len(active) != 0 {
		t.Fatalf("dry-run must not write people: %+v err=%v", active, err)
	}

	// --write：建卡 + facts，可用 run 回滚。
	budget2 := &budgetLLM{inner: &fakeBudgetInner{syncFn: func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		return llm.Message{Content: "任幸是用户妻子CJ的姐姐常珍与姐夫任恒飞的女儿。", Usage: &llm.Usage{TotalTokens: 12}}, nil
	}}, limit: 1000}
	report2 := &buildReport{}
	if code := runAccept(context.Background(), builder, cfg, budget2, "", reportPath, "任幸", true, report2); code != 0 {
		t.Fatalf("write exit=%d report=%+v", code, report2)
	}
	if len(report2.Accept) != 1 || report2.Accept[0].Created != 1 || report2.Accept[0].RunID == "" ||
		report2.Accept[0].Candidates[0].Action != "created" {
		t.Fatalf("write report wrong: %+v", report2.Accept)
	}
	active, err = people.ListAllActive(context.Background(), "u1")
	if err != nil || len(active) != 1 || active[0].Name != "任幸" || !active[0].IsCore || active[0].Aliases != `["小任幸"]` {
		t.Fatalf("written person wrong: %+v err=%v", active, err)
	}
	createdFacts, _, err := facts.ListActiveByCursor(context.Background(), "u1", active[0].ID, "", 10)
	if err != nil || len(createdFacts) != 1 || createdFacts[0].MemoryID == nil || *createdFacts[0].MemoryID != "mem-1" {
		t.Fatalf("written facts wrong: %+v err=%v", createdFacts, err)
	}
	rr, err := builder.RollbackRun(context.Background(), report2.Accept[0].RunID)
	if err != nil || rr.DeletedPeople != 1 || rr.DeletedFacts != 1 {
		t.Fatalf("rollback wrong: %+v err=%v", rr, err)
	}

	// 错误路径：报告缺失 / 候选不是 strong / 选人失败均不写库。
	badReport := &buildReport{}
	if code := runAccept(context.Background(), builder, cfg, budget2, "", filepath.Join(dir, "missing.json"), "任幸", true, badReport); code != 1 || badReport.Error == "" {
		t.Fatalf("missing report should fail: code=%d report=%+v", code, badReport)
	}
	weakPath := filepath.Join(dir, "weak.json")
	if err := os.WriteFile(weakPath, []byte(strings.ReplaceAll(reportJSON, `"class":"strong"`, `"class":"weak"`)), 0o600); err != nil {
		t.Fatalf("write weak: %v", err)
	}
	weakReport := &buildReport{}
	if code := runAccept(context.Background(), builder, cfg, budget2, "", weakPath, "任幸", true, weakReport); code != 1 || !strings.Contains(weakReport.Error, "不是 strong") {
		t.Fatalf("weak candidate should fail: code=%d report=%+v", code, weakReport)
	}

	// 旧报告缺 is_core → 默认 false。
	legacyPath := filepath.Join(dir, "legacy.json")
	if err := os.WriteFile(legacyPath, []byte(strings.ReplaceAll(reportJSON, `"is_core":true,`, ``)), 0o600); err != nil {
		t.Fatalf("write legacy report: %v", err)
	}
	legacyReport := &buildReport{}
	budgetLegacy := &budgetLLM{inner: &fakeBudgetInner{syncFn: func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		return llm.Message{Content: "任幸是用户妻子CJ的姐姐常珍与姐夫任恒飞的女儿。", Usage: &llm.Usage{TotalTokens: 12}}, nil
	}}, limit: 1000}
	if code := runAccept(context.Background(), builder, cfg, budgetLegacy, "", legacyPath, "任幸", false, legacyReport); code != 0 {
		t.Fatalf("legacy dry-run exit=%d report=%+v", code, legacyReport)
	}
	if len(legacyReport.Accept) != 1 || legacyReport.Accept[0].Candidates[0].IsCore {
		t.Fatalf("legacy report missing is_core must default false: %+v", legacyReport.Accept)
	}
}

type fakeAcceptBuilder struct {
	plan       *agent.DiscoverAcceptPlan
	planErr    error
	writeRes   *agent.PersonBuildWriteResult
	writeErr   error
	writeCalls int
	lastWrite  agent.PersonBuildWriteOptions
}

func (f *fakeAcceptBuilder) PlanDiscoverAccept(_ context.Context, _ string, _ []agent.DiscoverCandidate) (*agent.DiscoverAcceptPlan, error) {
	if f.planErr != nil {
		return nil, f.planErr
	}
	return f.plan, nil
}

func (f *fakeAcceptBuilder) WriteUser(_ context.Context, opts agent.PersonBuildWriteOptions) (*agent.PersonBuildWriteResult, error) {
	f.writeCalls++
	f.lastWrite = opts
	if f.writeErr != nil {
		return nil, f.writeErr
	}
	return f.writeRes, nil
}

func captureAcceptStdout(t *testing.T, fn func()) string {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("pipe: %v", err)
	}
	os.Stdout = w
	defer func() { os.Stdout = old }()
	fn()
	if err := w.Close(); err != nil {
		t.Fatalf("close pipe: %v", err)
	}
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatalf("read stdout: %v", err)
	}
	if err := r.Close(); err != nil {
		t.Fatalf("close read pipe: %v", err)
	}
	return string(out)
}

func TestRunAccept_BuilderErrorAndWriteBranches(t *testing.T) {
	dir := t.TempDir()
	reportPath := filepath.Join(dir, "report.json")
	if err := os.WriteFile(reportPath, []byte(`{"discover":[{"user_id":"u1","candidates":[{"name":"任幸","class":"strong"}]}]}`), 0o600); err != nil {
		t.Fatalf("write report: %v", err)
	}
	cfg := &config.Config{DB: config.DBConfig{Driver: "sqlite", Database: filepath.Join(dir, "fake_test.db")}}
	budget := &budgetLLM{inner: &fakeBudgetInner{}, limit: 1000}
	okPlan := &agent.DiscoverAcceptPlan{
		Seeds: []service.BuildSeed{{Name: "任幸"}},
		Plans: []agent.PersonBuildPlan{{Seed: service.BuildSeed{Name: "任幸", IsCore: true}, Create: true, Name: "任幸", IsCore: true, Summary: "摘要", Facts: []agent.BuildCandidateFact{{Quote: "任幸"}}}},
	}

	// plan 预算耗尽 / 普通错误 / 计划数不匹配。
	r := &buildReport{}
	code := runAccept(context.Background(), &fakeAcceptBuilder{planErr: agent.ErrBudgetExhausted}, cfg, budget, "", reportPath, "任幸", true, r)
	if code != 1 || len(r.Accept) != 1 || !r.Accept[0].BudgetExhausted || !strings.Contains(r.Accept[0].Error, "token 预算耗尽") {
		t.Fatalf("plan budget error branch wrong: code=%d report=%+v", code, r)
	}
	r = &buildReport{}
	code = runAccept(context.Background(), &fakeAcceptBuilder{planErr: errors.New("plan boom")}, cfg, budget, "", reportPath, "任幸", false, r)
	if code != 1 || !strings.Contains(r.Error, "plan boom") || len(r.Accept) != 1 || r.Accept[0].Error != "plan boom" {
		t.Fatalf("plan generic error branch wrong: code=%d report=%+v", code, r)
	}
	r = &buildReport{}
	code = runAccept(context.Background(), &fakeAcceptBuilder{plan: &agent.DiscoverAcceptPlan{}}, cfg, budget, "", reportPath, "任幸", false, r)
	if code != 1 || !strings.Contains(r.Error, "计划数与候选数不一致") {
		t.Fatalf("plan mismatch branch wrong: code=%d report=%+v", code, r)
	}

	// 全部预先跳过：--write 不产生空 run，有 skipped 退出码非 0 且输出原因。
	skipPlan := &agent.DiscoverAcceptPlan{
		Seeds: []service.BuildSeed{{Name: "任幸"}},
		Plans: []agent.PersonBuildPlan{{Seed: service.BuildSeed{Name: "任幸"}, Name: "任幸", SkipReason: "证据复核失败"}},
	}
	fb := &fakeAcceptBuilder{plan: skipPlan, writeRes: &agent.PersonBuildWriteResult{RunID: "should-not-run"}}
	r = &buildReport{}
	code = runAccept(context.Background(), fb, cfg, budget, "", reportPath, "任幸", true, r)
	if code != 1 || fb.writeCalls != 0 || len(r.Accept) != 1 || r.Accept[0].Skipped != 1 || r.Accept[0].RunID != "" ||
		r.Accept[0].Candidates[0].Action != "skipped" || r.Accept[0].Candidates[0].SkippedReason != "证据复核失败" {
		t.Fatalf("all-skipped write branch wrong: code=%d calls=%d accept=%+v", code, fb.writeCalls, r.Accept)
	}

	// 写库锁忙 / 写库错误。
	fb = &fakeAcceptBuilder{plan: okPlan, writeErr: service.ErrPersonLockBusy}
	r = &buildReport{}
	code = runAccept(context.Background(), fb, cfg, budget, "", reportPath, "任幸", true, r)
	if code != 1 || fb.writeCalls != 1 || !strings.Contains(r.Error, "skipped_locked") {
		t.Fatalf("lock busy branch wrong: code=%d calls=%d report=%+v", code, fb.writeCalls, r)
	}
	fb = &fakeAcceptBuilder{plan: okPlan, writeErr: errors.New("write boom")}
	r = &buildReport{}
	code = runAccept(context.Background(), fb, cfg, budget, "", reportPath, "任幸", true, r)
	if code != 1 || !strings.Contains(r.Error, "write boom") {
		t.Fatalf("write error branch wrong: code=%d report=%+v", code, r)
	}
	if fb.lastWrite.UserID != "u1" || fb.lastWrite.Mode != "discover" {
		t.Errorf("write options wrong: %+v", fb.lastWrite)
	}

	// 写库成功但返回 skipped（锁内冲突）：候选改 skipped、退出码非 0。
	fb = &fakeAcceptBuilder{plan: okPlan, writeRes: &agent.PersonBuildWriteResult{
		RunID: "run-1", Skipped: []agent.BuildNeedsItem{{Kind: "person", Text: "任幸", Reason: "锁内冲突"}},
	}}
	r = &buildReport{}
	code = runAccept(context.Background(), fb, cfg, budget, "", reportPath, "任幸", true, r)
	if code != 1 || len(r.Accept) != 1 || r.Accept[0].RunID != "run-1" || r.Accept[0].Skipped != 1 ||
		r.Accept[0].Candidates[0].Action != "skipped" || r.Accept[0].Candidates[0].SkippedReason != "锁内冲突" {
		t.Fatalf("write result skipped branch wrong: code=%d accept=%+v", code, r.Accept)
	}

	// 写库成功 + --report 输出字段完整可回读。
	fb = &fakeAcceptBuilder{plan: okPlan, writeRes: &agent.PersonBuildWriteResult{RunID: "run-2", Created: 1}}
	r = &buildReport{Action: "accept", Mode: "discover-accept"}
	var codeOut int
	stdout := captureAcceptStdout(t, func() {
		codeOut = runAccept(context.Background(), fb, cfg, budget, "", reportPath, "任幸", true, r)
	})
	code = codeOut
	if code != 0 || len(r.Accept) != 1 || r.Accept[0].Created != 1 || r.Accept[0].Candidates[0].Action != "created" {
		t.Fatalf("write success branch wrong: code=%d accept=%+v", code, r.Accept)
	}
	for _, want := range []string{"accept user=u1 write=true candidates=1 created=1", "[created] 任幸", "core=true", "run=run-2"} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout missing %q: %s", want, stdout)
		}
	}
	outPath := filepath.Join(dir, "out.json")
	if err := writeJSONReport(outPath, r); err != nil {
		t.Fatalf("writeJSONReport: %v", err)
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	var got buildReport
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	if len(got.Accept) != 1 || got.Accept[0].UserID != "u1" || !got.Accept[0].Write || got.Accept[0].RunID != "run-2" ||
		got.Accept[0].Created != 1 || got.Accept[0].Candidates[0].Action != "created" {
		t.Fatalf("accept report round-trip wrong: %+v", got.Accept)
	}
}
