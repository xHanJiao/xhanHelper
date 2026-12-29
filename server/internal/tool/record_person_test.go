package tool

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/logging/logtest"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type fakeRecordPersonRunner struct {
	calls      int
	gotUserID  string
	gotConvID  string
	gotUserMsg string
	gotCand    PersonCandidate
	data       []byte
	err        error
}

func (f *fakeRecordPersonRunner) RecordInline(_ context.Context, userID, convID, userMsgID string, cand PersonCandidate) ([]byte, error) {
	f.calls++
	f.gotUserID = userID
	f.gotConvID = convID
	f.gotUserMsg = userMsgID
	f.gotCand = cand
	if f.err != nil {
		return nil, f.err
	}
	if f.data != nil {
		return f.data, nil
	}
	return []byte(`{"action":"created","person_id":"p1","name":"常勇"}`), nil
}

type recordPersonEnv struct {
	db      *gorm.DB
	msgRepo *service.MessageRepo
	tool    *RecordPersonTool
}

func setupRecordPersonEnv(t *testing.T, checker EphemeralChecker) *recordPersonEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Message{}, &model.Person{}, &model.PersonFact{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	return &recordPersonEnv{db: db, msgRepo: msgRepo, tool: NewRecordPersonTool(nil, msgRepo, checker)}
}

func seedRecordPersonMessage(t *testing.T, env *recordPersonEnv, id, convID, role, content string, at time.Time, status int) {
	t.Helper()
	if status == 0 {
		status = model.MsgStatusNormal
	}
	m := &model.Message{
		ID: id, ConversationID: convID, UserID: "u1", Role: role,
		Content: content, Status: status, CreatedAt: at,
	}
	if err := env.msgRepo.Create(context.Background(), m); err != nil {
		t.Fatalf("seed message %s: %v", id, err)
	}
}

func execRecordPerson(env *recordPersonEnv, userID, convID, userMsgID, args string) *Result {
	return env.tool.Execute(
		&ExecuteContext{Ctx: context.Background(), UserID: userID, ConvID: convID, UserMsgID: userMsgID},
		"record_person",
		json.RawMessage(args),
	)
}

func alwaysNormalConv(context.Context, string) (bool, error) { return false, nil }

func TestNewRecordPersonTool_PanicsOnNilDeps(t *testing.T) {
	t.Run("nil msgRepo", func(t *testing.T) {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected panic on nil msgRepo")
			}
		}()
		NewRecordPersonTool(nil, nil, alwaysNormalConv)
	})
	t.Run("nil ephemeralCheck", func(t *testing.T) {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected panic on nil ephemeralCheck")
			}
		}()
		NewRecordPersonTool(nil, service.NewMessageRepo(nil, service.NewConversationRuntime()), nil)
	})
}

func TestRecordPersonTool_MetadataAndSchema(t *testing.T) {
	tr := NewRecordPersonTool(nil, service.NewMessageRepo(nil, service.NewConversationRuntime()), alwaysNormalConv)
	if tr.Name() != "record_person" {
		t.Errorf("Name = %q", tr.Name())
	}
	if !strings.Contains(tr.Description(), "record_memory") || !strings.Contains(tr.Description(), "忘掉") {
		t.Errorf("Description = %q", tr.Description())
	}
	cat, ok := tr.Catalog()
	if !ok {
		t.Fatal("Catalog not ok")
	}
	if cat.ShortDesc == "" || len(cat.Funcs) != 1 || cat.Funcs[0] != "record_person" {
		t.Errorf("Catalog = %+v", cat)
	}
	ro := tr.ReadOnlyFuncs()
	if ro == nil || len(ro) != 0 {
		t.Errorf("ReadOnlyFuncs should be empty map, got %v", ro)
	}
	funcs := tr.Functions()
	if len(funcs) != 1 {
		t.Fatalf("Functions len = %d", len(funcs))
	}
	fn := funcs[0]
	if !strings.Contains(tr.Description(), "语音识别错字") {
		t.Error("record_person description should warn ASR variants are not aliases")
	}
	if fn.Name != "record_person" || fn.Display == "" || fn.Description == "" {
		t.Errorf("function schema = %+v", fn)
	}
	props, ok := fn.Parameters["properties"].(map[string]interface{})
	if !ok {
		t.Fatalf("parameters properties = %v", fn.Parameters["properties"])
	}
	for _, k := range []string{"name", "aliases", "relation", "circle", "facts", "note"} {
		if _, exists := props[k]; !exists {
			t.Errorf("missing parameter %q", k)
		}
	}
	aliasesProp, _ := props["aliases"].(map[string]interface{})
	if desc, _ := aliasesProp["description"].(string); !strings.Contains(desc, "语音识别错字") {
		t.Errorf("aliases param description should warn ASR variants: %q", desc)
	}
	req, _ := fn.Parameters["required"].([]string)
	if len(req) != 1 || req[0] != "name" {
		t.Errorf("required = %v", fn.Parameters["required"])
	}
}

func TestRecordPersonTool_UnknownFunctionAndBadJSON(t *testing.T) {
	env := setupRecordPersonEnv(t, alwaysNormalConv)
	if res := env.tool.Execute(&ExecuteContext{Ctx: context.Background(), UserID: "u1"}, "person", json.RawMessage(`{}`)); res.Success || !strings.Contains(res.Error, "unknown function") {
		t.Errorf("unknown function: %+v", res)
	}
	res := execRecordPerson(env, "u1", "c1", "m1", `{`)
	if res.Success || !strings.Contains(res.Error, "参数解析失败") {
		t.Errorf("bad json: %+v", res)
	}
}

func TestRecordPersonTool_EphemeralGate(t *testing.T) {
	t.Run("ephemeral true rejects before parse and runner", func(t *testing.T) {
		runner := &fakeRecordPersonRunner{}
		env := setupRecordPersonEnv(t, func(context.Context, string) (bool, error) { return true, nil })
		env.tool.SetRunner(runner)
		buf := logtest.Capture(t)
		res := execRecordPerson(env, "u1", "conv-eph", "m1", `{`)
		if res.Success || res.Error != "无痕会话不写人物信息" {
			t.Fatalf("got %+v", res)
		}
		if runner.calls != 0 {
			t.Errorf("runner must not be called, got %d", runner.calls)
		}
		if !strings.Contains(buf.String(), "[record_person] blocked: ephemeral") {
			t.Errorf("expected blocked log, got %q", buf.String())
		}
	})

	t.Run("ephemeral false proceeds", func(t *testing.T) {
		runner := &fakeRecordPersonRunner{}
		env := setupRecordPersonEnv(t, alwaysNormalConv)
		env.tool.SetRunner(runner)
		res := execRecordPerson(env, "u1", "conv-normal", "m1", `{"name":"常勇"}`)
		if !res.Success || runner.calls != 1 {
			t.Fatalf("res=%+v calls=%d", res, runner.calls)
		}
	})

	t.Run("checker error fail closed", func(t *testing.T) {
		runner := &fakeRecordPersonRunner{}
		env := setupRecordPersonEnv(t, func(context.Context, string) (bool, error) {
			return false, errors.New("db down")
		})
		env.tool.SetRunner(runner)
		buf := logtest.Capture(t)
		res := execRecordPerson(env, "u1", "conv-unknown", "m1", `{"name":"常勇"}`)
		if res.Success || res.Error != "无法确认会话类型，已跳过" {
			t.Fatalf("got %+v", res)
		}
		if runner.calls != 0 {
			t.Errorf("runner must not be called, got %d", runner.calls)
		}
		if !strings.Contains(buf.String(), "[record_person] ephemeral check failed") {
			t.Errorf("expected check failed log, got %q", buf.String())
		}
	})

	t.Run("empty conv id skips check", func(t *testing.T) {
		runner := &fakeRecordPersonRunner{}
		env := setupRecordPersonEnv(t, func(context.Context, string) (bool, error) {
			t.Fatal("checker must not be called when convID is empty")
			return true, nil
		})
		env.tool.SetRunner(runner)
		res := execRecordPerson(env, "u1", "", "", `{"name":"常勇"}`)
		if !res.Success || runner.calls != 1 {
			t.Fatalf("res=%+v calls=%d", res, runner.calls)
		}
		if runner.gotConvID != "" {
			t.Errorf("runner convID = %q, want empty", runner.gotConvID)
		}
	})
}

func TestRecordPersonTool_ValidationErrors(t *testing.T) {
	runner := &fakeRecordPersonRunner{}
	env := setupRecordPersonEnv(t, alwaysNormalConv)
	env.tool.SetRunner(runner)

	cases := []struct {
		name string
		args string
		want string
	}{
		{"missing name", `{}`, "name 不能为空；请给出用户实际称呼的主名（2–64 字）后重试"},
		{"blank name", `{"name":"   "}`, "name 不能为空；请给出用户实际称呼的主名（2–64 字）后重试"},
		{"too short name", `{"name":"王"}`, "name 需为 2–64 字（当前 1 字）；请给出用户实际称呼的主名（2–64 字）后重试"},
		{"too long name", `{"name":"` + strings.Repeat("名", 65) + `"}`, "name 需为 2–64 字（当前 65 字）；请给出用户实际称呼的主名（2–64 字）后重试"},
		{"too long relation", `{"name":"常勇","relation":"` + strings.Repeat("关", 129) + `"}`, "relation 不超过 128 字；请把关系压缩到 128 字内"},
		{"invalid circle", `{"name":"常勇","circle":"同学"}`, "circle 非法：\"同学\"（可选：家人/伴侣/朋友/同事/邻居/其他）；请改用 家人/伴侣/朋友/同事/邻居/其他 或留空"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := execRecordPerson(env, "u1", "c1", "m1", tc.args)
			if res.Success {
				t.Fatalf("expected failure, got %+v", res)
			}
			if res.Error != tc.want {
				t.Fatalf("error = %q, want %q", res.Error, tc.want)
			}
		})
	}
	if runner.calls != 0 {
		t.Errorf("validation errors must not call runner, got %d", runner.calls)
	}

	// 边界合法值 + 空白裁剪。
	runner2 := &fakeRecordPersonRunner{}
	env.tool.SetRunner(runner2)
	args := map[string]any{
		"name":     "  " + strings.Repeat("名", 64) + "  ",
		"relation": " " + strings.Repeat("关", 128) + " ",
		"circle":   " 其他 ",
		"facts":    []string{"  原话一  ", "", "   ", "原话二"},
		"note":     "  用户纠正  ",
	}
	raw, _ := json.Marshal(args)
	res := execRecordPerson(env, "u1", "c1", "msg-9", string(raw))
	if !res.Success {
		t.Fatalf("boundary args should succeed: %+v", res)
	}
	cand := runner2.gotCand
	if len([]rune(cand.Name)) != 64 || cand.Name != strings.Repeat("名", 64) {
		t.Errorf("name not trimmed to 64 runes: %q", cand.Name)
	}
	if len([]rune(cand.Relation)) != 128 || cand.Relation != strings.Repeat("关", 128) {
		t.Errorf("relation not trimmed to 128 runes")
	}
	if cand.Circle != "其他" || cand.Note != "用户纠正" {
		t.Errorf("circle/note = %q / %q", cand.Circle, cand.Note)
	}
	if !reflect.DeepEqual(cand.Facts, []string{"原话一", "原话二"}) {
		t.Errorf("facts = %#v", cand.Facts)
	}
	if runner2.gotUserID != "u1" || runner2.gotConvID != "c1" || runner2.gotUserMsg != "msg-9" {
		t.Errorf("runner ctx = %q/%q/%q", runner2.gotUserID, runner2.gotConvID, runner2.gotUserMsg)
	}
}

func TestRecordPersonTool_AliasFiltering(t *testing.T) {
	runner := &fakeRecordPersonRunner{}
	env := setupRecordPersonEnv(t, alwaysNormalConv)
	env.tool.SetRunner(runner)

	base := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	// 最旧一条包含「老勇」，但会被最近 10 条窗口挤出。
	seedRecordPersonMessage(t, env, "old", "c1", "user", "老勇昨天说的", base, model.MsgStatusNormal)
	// assistant 与非正常状态消息不应作为原话来源。
	seedRecordPersonMessage(t, env, "a1", "c1", "assistant", "助手说的", base.Add(1*time.Second), model.MsgStatusNormal)
	seedRecordPersonMessage(t, env, "del", "c1", "user", "已删别名", base.Add(2*time.Second), 2)
	recentContents := []string{"小勇", "Alex", "普通3", "普通4", "普通5", "普通6", "普通7", "普通8", "普通9", "普通10"}
	for i, content := range recentContents {
		seedRecordPersonMessage(t, env, "r"+string(rune('a'+i)), "c1", "user", content, base.Add(time.Duration(3+i)*time.Second), model.MsgStatusNormal)
	}

	args := map[string]any{
		"name":     "常勇",
		"aliases":  []string{"小勇", " Alex ", "朋友", "Jo", "", "老勇", "小勇", "助手说的", "已删别名", "   "},
		"relation": "  弟弟  ",
		"circle":   " 家人 ",
		"facts":    []string{" 原话 ", ""},
		"note":     "  用户纠正  ",
	}
	raw, _ := json.Marshal(args)
	buf := logtest.Capture(t)
	res := execRecordPerson(env, "u1", "c1", "m-current", string(raw))
	if !res.Success {
		t.Fatalf("expected success, got %+v", res)
	}
	if runner.calls != 1 {
		t.Fatalf("runner calls = %d", runner.calls)
	}
	if !reflect.DeepEqual(runner.gotCand.Aliases, []string{"小勇", "Alex"}) {
		t.Errorf("aliases = %#v, want [小勇 Alex]", runner.gotCand.Aliases)
	}
	if runner.gotCand.Name != "常勇" || runner.gotCand.Relation != "弟弟" || runner.gotCand.Circle != "家人" || runner.gotCand.Note != "用户纠正" {
		t.Errorf("candidate fields not trimmed: %+v", runner.gotCand)
	}
	if !reflect.DeepEqual(runner.gotCand.Facts, []string{"原话"}) {
		t.Errorf("facts = %#v", runner.gotCand.Facts)
	}
	if !strings.Contains(buf.String(), "[record_person] aliases dropped") {
		t.Errorf("expected dropped alias warn log, got %q", buf.String())
	}

	// 无 aliases：不读消息表、不产生 dropped 日志。
	runner2 := &fakeRecordPersonRunner{}
	env.tool.SetRunner(runner2)
	buf2 := logtest.Capture(t)
	res = execRecordPerson(env, "u1", "c1", "m2", `{"name":"常勇","aliases":[]}`)
	if !res.Success {
		t.Fatalf("expected success: %+v", res)
	}
	if runner2.gotCand.Aliases != nil {
		t.Errorf("empty aliases should stay nil, got %#v", runner2.gotCand.Aliases)
	}
	if strings.Contains(buf2.String(), "aliases dropped") {
		t.Errorf("no aliases should not log dropped: %q", buf2.String())
	}
}

func TestRecordPersonTool_AliasReadFailureDegrades(t *testing.T) {
	runner := &fakeRecordPersonRunner{}
	env := setupRecordPersonEnv(t, alwaysNormalConv)
	env.tool.SetRunner(runner)
	if err := env.db.Migrator().DropTable(&model.Message{}); err != nil {
		t.Fatalf("drop messages: %v", err)
	}
	buf := logtest.Capture(t)
	res := execRecordPerson(env, "u1", "c1", "m1", `{"name":"常勇","aliases":["小勇","小勇"]}`)
	if !res.Success {
		t.Fatalf("message repo failure must degrade, got %+v", res)
	}
	if runner.calls != 1 {
		t.Fatalf("runner calls = %d", runner.calls)
	}
	if len(runner.gotCand.Aliases) != 0 {
		t.Errorf("aliases should be empty when message read fails: %#v", runner.gotCand.Aliases)
	}
	logs := buf.String()
	if !strings.Contains(logs, "read recent user messages failed, drop aliases") {
		t.Errorf("expected read failure log, got %q", logs)
	}
	if !strings.Contains(logs, "[record_person] aliases dropped") {
		t.Errorf("expected dropped alias log, got %q", logs)
	}
}

func TestRecordPersonTool_EmptyConvIDSkipsAliasLookup(t *testing.T) {
	runner := &fakeRecordPersonRunner{}
	env := setupRecordPersonEnv(t, func(context.Context, string) (bool, error) {
		t.Fatal("checker must not be called")
		return true, nil
	})
	env.tool.SetRunner(runner)
	res := execRecordPerson(env, "u1", "", "", `{"name":"常勇","aliases":["小勇"]}`)
	if !res.Success {
		t.Fatalf("expected success: %+v", res)
	}
	if len(runner.gotCand.Aliases) != 0 {
		t.Errorf("aliases need verbatim messages, should be dropped with empty conv: %#v", runner.gotCand.Aliases)
	}
}

func TestRecordPersonTool_RunnerNilErrorAndSuccess(t *testing.T) {
	env := setupRecordPersonEnv(t, alwaysNormalConv)

	// 校验先于 runner nil：坏名字仍报名字错误。
	if res := execRecordPerson(env, "u1", "c1", "m1", `{"name":"王"}`); res.Success || !strings.Contains(res.Error, "name 需为") {
		t.Errorf("validation should run before runner nil: %+v", res)
	}
	// runner 未注入：可读错误，不 panic。
	res := execRecordPerson(env, "u1", "c1", "m1", `{"name":"常勇"}`)
	if res.Success || res.Error != "人物写入未初始化（接线错误）" {
		t.Fatalf("runner nil: %+v", res)
	}

	// runner 返回错误：透传错误文本并记日志。
	errRunner := &fakeRecordPersonRunner{err: errors.New("decision loop failed")}
	env.tool.SetRunner(errRunner)
	buf := logtest.Capture(t)
	res = execRecordPerson(env, "u1", "c1", "m1", `{"name":"常勇"}`)
	if res.Success || res.Error != "记录人物失败，请稍后重试" {
		t.Fatalf("runner error: %+v", res)
	}
	if !strings.Contains(buf.String(), "[record_person] record inline failed") {
		t.Errorf("expected record inline error log, got %q", buf.String())
	}

	// runner 成功：原样返回决策 JSON。
	okData := []byte(`{"action":"updated","person_id":"p2","name":"常勇"}`)
	okRunner := &fakeRecordPersonRunner{data: okData}
	env.tool.SetRunner(okRunner)
	res = execRecordPerson(env, "u1", "c1", "m1", `{"name":"常勇"}`)
	if !res.Success {
		t.Fatalf("runner success: %+v", res)
	}
	if string(res.Data) != string(okData) {
		t.Errorf("data = %s, want %s", res.Data, okData)
	}
	if okRunner.calls != 1 || okRunner.gotCand.Name != "常勇" {
		t.Errorf("runner not called correctly: %+v", okRunner)
	}
}
