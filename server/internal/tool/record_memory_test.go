package tool

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"reflect"
	"strings"
	"sync"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type fakeRecordRunner struct {
	calls int
	err   error
}

func (f *fakeRecordRunner) RecordInline(ctx context.Context, userID, convID, topic, summary string, facts []string) ([]byte, error) {
	f.calls++
	if f.err != nil {
		return nil, f.err
	}
	return []byte(`{"action":"add","id":"m1"}`), nil
}

type recordMemoryEnv struct {
	db    *gorm.DB
	repo  *service.UserMemoryRepo
	spy   *querySpy
	tool  *RecordMemoryTool
	calls chan string
}

func setupRecordMemoryToolWithDB(t *testing.T, checker EphemeralChecker) *recordMemoryEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserMemory{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	repo := service.NewUserMemoryRepo(db)
	env := &recordMemoryEnv{db: db, repo: repo, tool: NewRecordMemoryTool(nil, repo, checker)}
	env.spy = registerQuerySpy(t, db)
	return env
}

// querySpy 记录 GORM query 回调命中的表，用来断言闸口前没有查 user_memories。
type querySpy struct {
	mu     sync.Mutex
	tables []string
}

func registerQuerySpy(t *testing.T, db *gorm.DB) *querySpy {
	t.Helper()
	spy := &querySpy{}
	name := "test:pushcard_query_spy_" + t.Name()
	if err := db.Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
		spy.mu.Lock()
		spy.tables = append(spy.tables, tx.Statement.Table)
		spy.mu.Unlock()
	}); err != nil {
		t.Fatalf("register query spy: %v", err)
	}
	t.Cleanup(func() {
		if err := db.Callback().Query().Remove(name); err != nil {
			t.Errorf("remove query spy: %v", err)
		}
	})
	return spy
}

func (s *querySpy) count(table string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, tb := range s.tables {
		if tb == table {
			n++
		}
	}
	return n
}

func (s *querySpy) total() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.tables)
}

func seedTestMemory(t *testing.T, repo *service.UserMemoryRepo, id, userID, topic, value string) {
	t.Helper()
	facts := `["用户原话"]`
	raw := `{"raw":true}`
	m := &model.UserMemory{
		ID: id, UserID: userID, MemoryKey: topic, ContentHash: "hash-" + id,
		MemoryValue: value, Topic: topic, Tags: "旅行", Facts: &facts, RawJSON: &raw,
	}
	if err := repo.Create(context.Background(), m); err != nil {
		t.Fatalf("seed memory %s: %v", id, err)
	}
}

func execRecordMemory(t *testing.T, tr *RecordMemoryTool, convID string) *Result {
	t.Helper()
	return tr.Execute(
		&ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: convID},
		"record_memory",
		json.RawMessage(`{"topic":"测试","summary":"一句话"}`),
	)
}

func execPushMemory(tr *RecordMemoryTool, userID, convID, args string) *Result {
	return tr.Execute(
		&ExecuteContext{Ctx: context.Background(), UserID: userID, ConvID: convID},
		"push_card",
		json.RawMessage(args),
	)
}

// 无痕会话：拒写，且决策循环根本不该被调到（少了 LLM 调用与落库）。
func TestRecordMemory_EphemeralConv_DoesNotWrite(t *testing.T) {
	runner := &fakeRecordRunner{}
	tr := NewRecordMemoryTool(runner, service.NewUserMemoryRepo(nil), func(context.Context, string) (bool, error) { return true, nil })

	res := execRecordMemory(t, tr, "conv-ephemeral")
	if res.Success {
		t.Fatalf("expected failure in ephemeral conv, got success: %+v", res)
	}
	if !strings.Contains(res.Error, "无痕会话不写记忆") {
		t.Errorf("expected ephemeral error, got %q", res.Error)
	}
	if runner.calls != 0 {
		t.Errorf("runner must not be called in ephemeral conv, got %d calls", runner.calls)
	}
}

func TestRecordMemory_NormalConv_Writes(t *testing.T) {
	runner := &fakeRecordRunner{}
	tr := NewRecordMemoryTool(runner, service.NewUserMemoryRepo(nil), func(context.Context, string) (bool, error) { return false, nil })

	res := execRecordMemory(t, tr, "conv-normal")
	if !res.Success {
		t.Fatalf("expected success in normal conv, got: %+v", res)
	}
	if runner.calls != 1 {
		t.Errorf("expected 1 runner call, got %d", runner.calls)
	}
}

// 查不到会话类型就拒写（隐私侧 fail-closed），不能因为一次 DB 抖动把记忆写进可能是无痕的会话。
func TestRecordMemory_CheckerError_FailsClosed(t *testing.T) {
	runner := &fakeRecordRunner{}
	tr := NewRecordMemoryTool(runner, service.NewUserMemoryRepo(nil), func(context.Context, string) (bool, error) {
		return false, errors.New("db down")
	})

	res := execRecordMemory(t, tr, "conv-unknown")
	if res.Success {
		t.Fatalf("expected failure when checker errors, got success: %+v", res)
	}
	if runner.calls != 0 {
		t.Errorf("runner must not be called when checker errors, got %d calls", runner.calls)
	}
}

// 无会话上下文（replay / eval）不查：按非无痕放行。
func TestRecordMemory_EmptyConvID_SkipsCheck(t *testing.T) {
	runner := &fakeRecordRunner{}
	tr := NewRecordMemoryTool(runner, service.NewUserMemoryRepo(nil), func(context.Context, string) (bool, error) {
		t.Fatal("checker must not be called when convID is empty")
		return true, nil
	})

	if res := execRecordMemory(t, tr, ""); !res.Success {
		t.Fatalf("expected success without convID, got: %+v", res)
	}
	if runner.calls != 1 {
		t.Errorf("expected 1 runner call, got %d", runner.calls)
	}
}

func TestNewRecordMemoryTool_NilCheckerPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on nil ephemeralCheck (wiring bug)")
		}
	}()
	NewRecordMemoryTool(&fakeRecordRunner{}, service.NewUserMemoryRepo(nil), nil)
}

func TestNewRecordMemoryTool_NilMemRepoPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("expected panic on nil memRepo (wiring bug)")
		}
	}()
	NewRecordMemoryTool(&fakeRecordRunner{}, nil, func(context.Context, string) (bool, error) { return false, nil })
}

// T-PUSH-08：push_card 成功返回轻量卡片字段、不写库、不调 runner。
func TestRecordMemoryPushCard_SuccessAndReadOnly(t *testing.T) {
	env := setupRecordMemoryToolWithDB(t, func(context.Context, string) (bool, error) { return false, nil })
	runner := &fakeRecordRunner{}
	env.tool.runner = runner
	seedTestMemory(t, env.repo, "m1", "u1", "旅行", "计划十月去杭州")

	before, err := env.repo.FindByID(context.Background(), "u1", "m1")
	if err != nil || before == nil {
		t.Fatalf("load before: %v %+v", err, before)
	}
	env.spy.tables = nil

	res := execPushMemory(env.tool, "u1", "conv-normal", `{"id":"m1"}`)
	if !res.Success {
		t.Fatalf("push_card failed: %+v", res)
	}
	var data map[string]any
	if err := json.Unmarshal(res.Data, &data); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	wantKeys := map[string]bool{"id": true, "topic": true, "memory_value": true}
	if len(data) != len(wantKeys) {
		t.Fatalf("keys = %v, want exactly %v", data, wantKeys)
	}
	for k := range wantKeys {
		if _, ok := data[k]; !ok {
			t.Errorf("missing key %q in %v", k, data)
		}
	}
	if data["id"] != "m1" || data["topic"] != "旅行" || data["memory_value"] != "计划十月去杭州" {
		t.Errorf("unexpected data: %v", data)
	}
	for _, forbidden := range []string{"facts", "raw_json", "event_id", "tags", "action"} {
		if _, ok := data[forbidden]; ok {
			t.Errorf("data must not contain %q: %v", forbidden, data)
		}
	}

	after, err := env.repo.FindByID(context.Background(), "u1", "m1")
	if err != nil || after == nil {
		t.Fatalf("load after: %v %+v", err, after)
	}
	if !reflect.DeepEqual(before, after) {
		t.Errorf("push_card must not modify memory row:\nbefore=%+v\nafter=%+v", before, after)
	}
	var count int64
	if err := env.db.Model(&model.UserMemory{}).Count(&count).Error; err != nil || count != 1 {
		t.Errorf("row count = %d err=%v, want 1", count, err)
	}
	if runner.calls != 0 {
		t.Errorf("push_card must not call RecordInline, got %d", runner.calls)
	}
}

// T-PUSH-09：缺失/不存在/他人/已删/坏参数/DB 错误。
func TestRecordMemoryPushCard_Errors(t *testing.T) {
	env := setupRecordMemoryToolWithDB(t, func(context.Context, string) (bool, error) { return false, nil })
	seedTestMemory(t, env.repo, "m1", "u1", "旅行", "正文")
	seedTestMemory(t, env.repo, "m2", "u2", "别人的", "别人的正文")

	for _, tc := range []struct {
		name string
		args string
	}{
		{"missing id", `{}`},
		{"empty id", `{"id":""}`},
		{"blank id", `{"id":"   "}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env.spy.tables = nil
			res := execPushMemory(env.tool, "u1", "conv-normal", tc.args)
			if res.Success || !strings.Contains(res.Error, "id 必填") {
				t.Fatalf("got %+v, want id required error", res)
			}
			if n := env.spy.total(); n != 0 {
				t.Errorf("validation error must not hit DB, got %d queries", n)
			}
		})
	}

	for _, tc := range []struct {
		name string
		args string
	}{
		{"bad json", `{`},
		{"wrong type", `{"id":123}`},
		{"wrong param name", `{"artifact_id":"m1"}`},
		{"unknown field", `{"id":"m1","extra":1}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env.spy.tables = nil
			res := execPushMemory(env.tool, "u1", "conv-normal", tc.args)
			if res.Success || !strings.Contains(res.Error, "invalid args") {
				t.Fatalf("got %+v, want invalid args", res)
			}
			if n := env.spy.total(); n != 0 {
				t.Errorf("parse error must not hit DB, got %d queries", n)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		userID string
		id     string
	}{
		{"nonexistent", "u1", "nope"},
		{"other user", "u1", "m2"},
		{"blank trimmed to empty", "u1", " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := execPushMemory(env.tool, tc.userID, "conv-normal", `{"id":"`+tc.id+`"}`)
			if tc.id == " " {
				if res.Success || !strings.Contains(res.Error, "id 必填") {
					t.Fatalf("got %+v, want id required", res)
				}
				return
			}
			if res.Success || !strings.Contains(res.Error, "记忆不存在或已删除") {
				t.Fatalf("got %+v, want not found error", res)
			}
		})
	}

	// 硬删后查不到。
	if err := env.db.Unscoped().Where("id = ?", "m1").Delete(&model.UserMemory{}).Error; err != nil {
		t.Fatalf("delete memory: %v", err)
	}
	res := execPushMemory(env.tool, "u1", "conv-normal", `{"id":"m1"}`)
	if res.Success || !strings.Contains(res.Error, "记忆不存在或已删除") {
		t.Fatalf("deleted memory: got %+v", res)
	}

	// DB 报错：可读错误 + 顶层日志一次，不吞原始原因。
	var buf strings.Builder
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	if err := env.db.Migrator().DropTable(&model.UserMemory{}); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	res = execPushMemory(env.tool, "u1", "conv-normal", `{"id":"m1"}`)
	if res.Success || !strings.Contains(res.Error, "读取记忆失败") {
		t.Fatalf("db error: got %+v, want readable error", res)
	}
	if !strings.Contains(buf.String(), "push_card") || !strings.Contains(buf.String(), "m1") {
		t.Errorf("db error not logged with context: %q", buf.String())
	}
}

// T-PUSH-10：无痕会话拒读（含历史/幻觉强制调用）；checker 报错 fail-closed 且不查记忆。
func TestRecordMemoryPushCard_EphemeralGate(t *testing.T) {
	t.Run("ephemeral refuses without querying memories", func(t *testing.T) {
		env := setupRecordMemoryToolWithDB(t, func(context.Context, string) (bool, error) { return true, nil })
		runner := &fakeRecordRunner{}
		env.tool.runner = runner
		seedTestMemory(t, env.repo, "m1", "u1", "旅行", "正文")
		env.spy.tables = nil

		var buf strings.Builder
		old := log.Writer()
		log.SetOutput(&buf)
		t.Cleanup(func() { log.SetOutput(old) })

		res := execPushMemory(env.tool, "u1", "conv-ephemeral", `{"id":"m1"}`)
		if res.Success || !strings.Contains(res.Error, "无痕会话不展示记忆") {
			t.Fatalf("got %+v, want ephemeral refusal", res)
		}
		if n := env.spy.count("user_memories"); n != 0 {
			t.Errorf("must not query user_memories in ephemeral conv, got %d", n)
		}
		if runner.calls != 0 {
			t.Errorf("runner must not be called, got %d", runner.calls)
		}
		if !strings.Contains(buf.String(), "ephemeral") {
			t.Errorf("expected ephemeral block log, got %q", buf.String())
		}
	})

	t.Run("checker error fails closed without querying memories", func(t *testing.T) {
		env := setupRecordMemoryToolWithDB(t, func(context.Context, string) (bool, error) {
			return false, errors.New("db down")
		})
		seedTestMemory(t, env.repo, "m1", "u1", "旅行", "正文")
		env.spy.tables = nil

		var buf strings.Builder
		old := log.Writer()
		log.SetOutput(&buf)
		t.Cleanup(func() { log.SetOutput(old) })

		res := execPushMemory(env.tool, "u1", "conv-unknown", `{"id":"m1"}`)
		if res.Success || !strings.Contains(res.Error, "无法确认会话类型") {
			t.Fatalf("got %+v, want fail-closed error", res)
		}
		if n := env.spy.count("user_memories"); n != 0 {
			t.Errorf("must not query user_memories when checker errors, got %d", n)
		}
		if !strings.Contains(buf.String(), "ephemeral check failed") {
			t.Errorf("expected ephemeral check error log, got %q", buf.String())
		}
	})

	t.Run("empty conv id skips check", func(t *testing.T) {
		env := setupRecordMemoryToolWithDB(t, func(context.Context, string) (bool, error) {
			t.Fatal("checker must not be called when convID is empty")
			return true, nil
		})
		seedTestMemory(t, env.repo, "m1", "u1", "旅行", "正文")
		res := execPushMemory(env.tool, "u1", "", `{"id":"m1"}`)
		if !res.Success {
			t.Fatalf("expected success without conv id, got %+v", res)
		}
	})

	t.Run("normal conv succeeds", func(t *testing.T) {
		env := setupRecordMemoryToolWithDB(t, func(context.Context, string) (bool, error) { return false, nil })
		seedTestMemory(t, env.repo, "m1", "u1", "旅行", "正文")
		res := execPushMemory(env.tool, "u1", "conv-normal", `{"id":"m1"}`)
		if !res.Success {
			t.Fatalf("expected success in normal conv, got %+v", res)
		}
	})
}

// record_memory 原函数参数/未知函数回归（重构 Execute 后保持覆盖）。
func TestRecordMemory_OriginalFunctionEdges(t *testing.T) {
	tr := NewRecordMemoryTool(&fakeRecordRunner{}, service.NewUserMemoryRepo(nil), func(context.Context, string) (bool, error) { return false, nil })
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "u1"}

	if res := tr.Execute(ec, "nope", json.RawMessage(`{}`)); res.Success || !strings.Contains(res.Error, "unknown function") {
		t.Errorf("unknown func: %+v", res)
	}
	if res := tr.Execute(ec, "record_memory", json.RawMessage(`{`)); res.Success || !strings.Contains(res.Error, "参数解析失败") {
		t.Errorf("bad json: %+v", res)
	}
	if res := tr.Execute(ec, "record_memory", json.RawMessage(`{"topic":"测试"}`)); res.Success || !strings.Contains(res.Error, "summary 不能为空") {
		t.Errorf("empty summary: %+v", res)
	}
	runner := &fakeRecordRunner{err: errors.New("runner boom")}
	tr2 := NewRecordMemoryTool(runner, service.NewUserMemoryRepo(nil), func(context.Context, string) (bool, error) { return false, nil })
	if res := tr2.Execute(ec, "record_memory", json.RawMessage(`{"topic":"测试","summary":"一句话"}`)); res.Success || !strings.Contains(res.Error, "runner boom") {
		t.Errorf("runner error: %+v", res)
	}
}
