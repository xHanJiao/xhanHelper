package tool

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/logging/logtest"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type personToolEnv struct {
	db     *gorm.DB
	people *service.PersonRepo
	facts  *service.PersonFactRepo
	tool   *PersonTool
}

func setupPersonToolEnv(t *testing.T) *personToolEnv {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Person{}, &model.PersonFact{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if sqlDB, err := db.DB(); err == nil {
		sqlDB.SetMaxOpenConns(1)
	}
	people := service.NewPersonRepo(db)
	facts := service.NewPersonFactRepo(db)
	return &personToolEnv{db: db, people: people, facts: facts, tool: NewPersonTool(people, facts, 20)}
}

func seedPerson(t *testing.T, env *personToolEnv, p model.Person) {
	t.Helper()
	if p.Status == "" {
		p.Status = model.PersonStatusActive
	}
	if p.Aliases == "" {
		raw, err := service.EncodePersonAliases(nil)
		if err != nil {
			t.Fatalf("encode aliases: %v", err)
		}
		p.Aliases = raw
	}
	if p.Name == "" {
		p.Name = "测试人物"
	}
	if err := env.db.Create(&p).Error; err != nil {
		t.Fatalf("seed person %s: %v", p.ID, err)
	}
}

func seedPersonFact(t *testing.T, env *personToolEnv, f model.PersonFact) {
	t.Helper()
	if f.Status == "" {
		f.Status = model.PersonFactStatusActive
	}
	if f.SourceType == "" {
		f.SourceType = model.PersonSourceMessage
	}
	if f.SourceID == "" {
		f.SourceID = f.ID
	}
	if f.QuoteHash == "" {
		f.QuoteHash = service.PersonQuoteHash(f.ID + "|" + f.Quote)
	}
	if err := env.db.Create(&f).Error; err != nil {
		t.Fatalf("seed fact %s: %v", f.ID, err)
	}
}

func personExecute(t *testing.T, tool *PersonTool, userID, fn, args string) *Result {
	t.Helper()
	return tool.Execute(&ExecuteContext{Ctx: context.Background(), UserID: userID}, fn, json.RawMessage(args))
}

func decodePersonData(t *testing.T, res *Result) map[string]any {
	t.Helper()
	if !res.Success {
		t.Fatalf("expected success, got %+v", res)
	}
	var out map[string]any
	if err := json.Unmarshal(res.Data, &out); err != nil {
		t.Fatalf("unmarshal result: %v\n%s", err, res.Data)
	}
	return out
}

func TestNewPersonTool_PanicsOnNilRepos(t *testing.T) {
	t.Run("nil people repo", func(t *testing.T) {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected panic on nil people repo")
			}
		}()
		NewPersonTool(nil, service.NewPersonFactRepo(nil), 20)
	})
	t.Run("nil facts repo", func(t *testing.T) {
		defer func() {
			if r := recover(); r == nil {
				t.Fatal("expected panic on nil facts repo")
			}
		}()
		NewPersonTool(service.NewPersonRepo(nil), nil, 20)
	})
}

func TestNewPersonTool_PageSizeDefaultsAndClamp(t *testing.T) {
	people := service.NewPersonRepo(nil)
	facts := service.NewPersonFactRepo(nil)
	if got := NewPersonTool(people, facts, 0).pageSize; got != 20 {
		t.Errorf("pageSize(0) = %d, want 20", got)
	}
	if got := NewPersonTool(people, facts, -3).pageSize; got != 20 {
		t.Errorf("pageSize(-3) = %d, want 20", got)
	}
	if got := NewPersonTool(people, facts, 7).pageSize; got != 7 {
		t.Errorf("pageSize(7) = %d, want 7", got)
	}
	if got := NewPersonTool(people, facts, 999).pageSize; got != service.PersonSchemaFactsPageSizeMax {
		t.Errorf("pageSize(999) = %d, want %d", got, service.PersonSchemaFactsPageSizeMax)
	}

	tr := NewPersonTool(people, facts, 7)
	if got := tr.clampLimit(0); got != 7 {
		t.Errorf("clampLimit(0) = %d, want 7", got)
	}
	if got := tr.clampLimit(-1); got != 7 {
		t.Errorf("clampLimit(-1) = %d, want 7", got)
	}
	if got := tr.clampLimit(3); got != 3 {
		t.Errorf("clampLimit(3) = %d, want 3", got)
	}
	if got := tr.clampLimit(999); got != service.PersonSchemaFactsPageSizeMax {
		t.Errorf("clampLimit(999) = %d, want %d", got, service.PersonSchemaFactsPageSizeMax)
	}
}

func TestPersonTool_MetadataAndSchema(t *testing.T) {
	tr := NewPersonTool(service.NewPersonRepo(nil), service.NewPersonFactRepo(nil), 20)
	if tr.Name() != "person" {
		t.Errorf("Name = %q", tr.Name())
	}
	if !strings.Contains(tr.Description(), "只读") || !strings.Contains(tr.Description(), "search") {
		t.Errorf("Description = %q", tr.Description())
	}
	cat, ok := tr.Catalog()
	if !ok {
		t.Fatal("Catalog not ok")
	}
	if cat.ShortDesc == "" || len(cat.Funcs) != 3 {
		t.Errorf("Catalog = %+v", cat)
	}
	if cat.Funcs[0] != "search" || cat.Funcs[1] != "get" || cat.Funcs[2] != "facts" {
		t.Errorf("Catalog funcs = %v", cat.Funcs)
	}
	funcs := tr.Functions()
	if len(funcs) != 3 {
		t.Fatalf("Functions len = %d", len(funcs))
	}
	wantNames := map[string]bool{"search": true, "get": true, "facts": true}
	for _, f := range funcs {
		if !wantNames[f.Name] {
			t.Errorf("unexpected function %q", f.Name)
		}
		if f.Display == "" || f.Description == "" {
			t.Errorf("function %q missing display/description", f.Name)
		}
	}
	ro := tr.ReadOnlyFuncs()
	if len(ro) != 3 {
		t.Fatalf("ReadOnlyFuncs = %v", ro)
	}
	for _, name := range []string{"search", "get", "facts"} {
		if !ro[name] {
			t.Errorf("ReadOnlyFuncs[%q] should be true", name)
		}
	}
}

func TestPersonTool_UnknownFunctionAndBadJSON(t *testing.T) {
	env := setupPersonToolEnv(t)
	if res := personExecute(t, env.tool, "u1", "delete", `{}`); res.Success || !strings.Contains(res.Error, "unknown function") {
		t.Errorf("unknown function: %+v", res)
	}
	for _, tc := range []struct{ fn, args string }{
		{"search", `{`},
		{"get", `{`},
		{"facts", `{`},
	} {
		if res := personExecute(t, env.tool, "u1", tc.fn, tc.args); res.Success || !strings.Contains(res.Error, "参数解析失败") {
			t.Errorf("%s bad json: %+v", tc.fn, res)
		}
	}
	if res := personExecute(t, env.tool, "u1", "search", `{"keyword":"常勇","extra":1}`); res.Success || !strings.Contains(res.Error, "参数解析失败") {
		t.Errorf("unknown arg field should be rejected: %+v", res)
	}
}

func TestPersonToolSearch_ValidationAndDBError(t *testing.T) {
	env := setupPersonToolEnv(t)
	for _, args := range []string{`{}`, `{"keyword":""}`, `{"keyword":"   "}`} {
		res := personExecute(t, env.tool, "u1", "search", args)
		if res.Success || !strings.Contains(res.Error, "keyword 不能为空") {
			t.Errorf("args=%s got %+v", args, res)
		}
	}

	dropEnv := setupPersonToolEnv(t)
	if err := dropEnv.db.Migrator().DropTable(&model.Person{}); err != nil {
		t.Fatalf("drop people: %v", err)
	}
	buf := logtest.Capture(t)
	res := personExecute(t, dropEnv.tool, "u1", "search", `{"keyword":"常勇"}`)
	if res.Success || !strings.Contains(res.Error, "搜索人物失败，请稍后重试") {
		t.Fatalf("db error: %+v", res)
	}
	if !strings.Contains(buf.String(), "[person] search failed") {
		t.Errorf("expected search error log, got %q", buf.String())
	}
}

func TestPersonToolSearch_MatchingFieldsAndScope(t *testing.T) {
	env := setupPersonToolEnv(t)
	longSummary := strings.Repeat("长", 150)
	seedPerson(t, env, model.Person{
		ID: "p1", UserID: "u1", Name: "常勇", Aliases: `["小勇","CJ"]`,
		Circle: "家人", Relation: "CJ 的弟弟", IsCore: true, Summary: longSummary,
	})
	seedPerson(t, env, model.Person{
		ID: "p2", UserID: "u1", Name: "常静", Aliases: `["静静"]`,
		Circle: "同事", Relation: "同事", Summary: "短摘要",
	})
	seedPerson(t, env, model.Person{ID: "p3", UserID: "u1", Name: "常勇二", Relation: "家人", Status: model.PersonStatusMerged})
	seedPerson(t, env, model.Person{ID: "p4", UserID: "u1", Name: "常勇忘", Relation: "家人", Status: model.PersonStatusForgotten})
	seedPerson(t, env, model.Person{ID: "p5", UserID: "u2", Name: "常勇他人", Relation: "家人"})
	seedPerson(t, env, model.Person{ID: "p6", UserID: "u1", Name: "损坏别名", Aliases: `{bad`, Relation: "其他"})

	cases := []struct {
		name    string
		keyword string
		wantIDs []string
	}{
		{"name", "常勇", []string{"p1"}},
		{"alias", "小勇", []string{"p1"}},
		{"relation", "同事", []string{"p2"}},
		{"name p2", "常静", []string{"p2"}},
		{"alias p2", "静静", []string{"p2"}},
		{"normalized ascii lowercase", "cj", []string{"p1"}},
		{"trimmed fullwidth space", "　常静　", []string{"p2"}},
		{"corrupt aliases still matches name", "损坏", []string{"p6"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := fmt.Sprintf(`{"keyword":%q}`, tc.keyword)
			out := decodePersonData(t, personExecute(t, env.tool, "u1", "search", args))
			items, ok := out["people"].([]any)
			if !ok {
				t.Fatalf("people not array: %v", out)
			}
			var got []string
			for _, it := range items {
				got = append(got, it.(map[string]any)["id"].(string))
			}
			if strings.Join(got, ",") != strings.Join(tc.wantIDs, ",") {
				t.Fatalf("ids = %v, want %v", got, tc.wantIDs)
			}
			if float64(len(items)) != out["count"].(float64) {
				t.Errorf("count mismatch: %v", out)
			}
		})
	}

	// 字段口径：search 返回摘要截断到 120 rune、无 updated_at；别名数组完整。
	out := decodePersonData(t, personExecute(t, env.tool, "u1", "search", `{"keyword":"常勇"}`))
	item := out["people"].([]any)[0].(map[string]any)
	if item["name"] != "常勇" || item["circle"] != "家人" || item["relation"] != "CJ 的弟弟" || item["is_core"] != true {
		t.Errorf("person fields mismatch: %v", item)
	}
	aliases := item["aliases"].([]any)
	if len(aliases) != 2 || aliases[0] != "小勇" || aliases[1] != "CJ" {
		t.Errorf("aliases = %v", aliases)
	}
	if got := []rune(item["summary"].(string)); len(got) != 120 {
		t.Errorf("summary rune len = %d, want 120", len(got))
	}
	if _, ok := item["updated_at"]; ok {
		t.Errorf("search result should not include updated_at: %v", item)
	}
	// 短摘要不截断。
	out = decodePersonData(t, personExecute(t, env.tool, "u1", "search", `{"keyword":"常静"}`))
	item = out["people"].([]any)[0].(map[string]any)
	if item["summary"] != "短摘要" {
		t.Errorf("short summary = %v", item["summary"])
	}
	// 损坏 aliases 回退为空数组；空 summary 不输出 summary 键。
	out = decodePersonData(t, personExecute(t, env.tool, "u1", "search", `{"keyword":"损坏"}`))
	item = out["people"].([]any)[0].(map[string]any)
	aliases, ok := item["aliases"].([]any)
	if !ok || len(aliases) != 0 {
		t.Errorf("corrupt aliases should become empty array, got %v", item["aliases"])
	}
	if _, ok := item["summary"]; ok {
		t.Errorf("empty summary should be omitted: %v", item)
	}

	// 空结果：people 为空数组且带 note。
	out = decodePersonData(t, personExecute(t, env.tool, "u1", "search", `{"keyword":"查无此人"}`))
	people, ok := out["people"].([]any)
	if !ok || len(people) != 0 {
		t.Errorf("empty search should return []: %v", out)
	}
	if !strings.Contains(out["note"].(string), "未找到匹配的 active 人物卡") {
		t.Errorf("note = %v", out["note"])
	}
}

func TestPersonToolSearch_LimitDefaultAndCap(t *testing.T) {
	env := setupPersonToolEnv(t)
	rows := make([]model.Person, 0, 55)
	for i := 1; i <= 55; i++ {
		rows = append(rows, model.Person{
			ID: fmt.Sprintf("p%02d", i), UserID: "u1", Name: fmt.Sprintf("人物%02d", i),
			Aliases: `[]`, Relation: "同学", Status: model.PersonStatusActive,
		})
	}
	if err := env.db.Create(&rows).Error; err != nil {
		t.Fatalf("seed people: %v", err)
	}

	check := func(args string, want int) []string {
		t.Helper()
		out := decodePersonData(t, personExecute(t, env.tool, "u1", "search", args))
		items := out["people"].([]any)
		if len(items) != want {
			t.Fatalf("args=%s len=%d want=%d", args, len(items), want)
		}
		if int(out["count"].(float64)) != want {
			t.Fatalf("args=%s count=%v want=%d", args, out["count"], want)
		}
		ids := make([]string, 0, len(items))
		for _, it := range items {
			ids = append(ids, it.(map[string]any)["id"].(string))
		}
		return ids
	}

	ids := check(`{"keyword":"同学"}`, 10)
	if ids[0] != "p01" || ids[9] != "p10" {
		t.Errorf("default limit ids = %v", ids)
	}
	check(`{"keyword":"同学","limit":-1}`, 10)
	ids = check(`{"keyword":"同学","limit":3}`, 3)
	if ids[0] != "p01" || ids[2] != "p03" {
		t.Errorf("limit 3 ids = %v", ids)
	}
	check(`{"keyword":"同学","limit":100}`, 50)
}

func TestPersonToolGet_SuccessAndPagination(t *testing.T) {
	env := setupPersonToolEnv(t)
	env.tool = NewPersonTool(env.people, env.facts, 2)
	updated := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	longSummary := strings.Repeat("述", 150)
	seedPerson(t, env, model.Person{
		ID: "p1", UserID: "u1", Name: "常勇", Aliases: `["小勇"]`,
		Circle: "家人", Relation: "弟弟", IsCore: true, Summary: longSummary, UpdatedAt: updated,
	})
	seedPerson(t, env, model.Person{ID: "p2", UserID: "u1", Name: "无事实", Summary: ""})

	eventID := "ev1"
	memID := "mem1"
	empty := ""
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	facts := []model.PersonFact{
		{ID: "f1", UserID: "u1", PersonID: "p1", Quote: "原话1", Topic: "家庭", SaidAt: base.Add(4 * time.Hour), SourceType: model.PersonSourceMessage, EventID: &eventID, MemoryID: &memID},
		{ID: "f2", UserID: "u1", PersonID: "p1", Quote: "原话2", Topic: "社交", SaidAt: base.Add(3 * time.Hour), SourceType: model.PersonSourceMessage},
		{ID: "f3", UserID: "u1", PersonID: "p1", Quote: "原话3", Topic: "工作", SaidAt: base.Add(2 * time.Hour), SourceType: model.PersonSourceMessage, EventID: &empty, MemoryID: &empty},
		{ID: "f4", UserID: "u1", PersonID: "p1", Quote: "原话4", Topic: "兴趣", SaidAt: base.Add(1 * time.Hour), SourceType: model.PersonSourceMessage},
		{ID: "f5", UserID: "u1", PersonID: "p1", Quote: "原话5", Topic: "其它", SaidAt: base, SourceType: model.PersonSourceMessage},
	}
	for _, f := range facts {
		seedPersonFact(t, env, f)
	}

	// p: 前缀 + 默认 pageSize=2。
	out := decodePersonData(t, personExecute(t, env.tool, "u1", "get", `{"person_id":" p:p1 "}`))
	if out["id"] != "p1" || out["name"] != "常勇" || out["circle"] != "家人" || out["relation"] != "弟弟" || out["is_core"] != true {
		t.Errorf("card fields mismatch: %v", out)
	}
	if out["summary"] != longSummary {
		t.Errorf("get should return full summary, got %d runes", len([]rune(out["summary"].(string))))
	}
	if out["updated_at"] != "2026-12-01T08:00:00Z" {
		t.Errorf("updated_at = %v", out["updated_at"])
	}
	page1, ok := out["facts"].([]any)
	if !ok || len(page1) != 2 {
		t.Fatalf("page1 facts = %v", out["facts"])
	}
	f1 := page1[0].(map[string]any)
	if f1["id"] != "f1" || f1["quote"] != "原话1" || f1["topic"] != "家庭" ||
		f1["said_at"] != "2026-12-01T13:00:00Z" || f1["source_type"] != "message" ||
		f1["event_id"] != "ev1" || f1["memory_id"] != "mem1" {
		t.Errorf("f1 map mismatch: %v", f1)
	}
	f2 := page1[1].(map[string]any)
	if f2["id"] != "f2" {
		t.Errorf("page1[1] = %v", f2)
	}
	for _, k := range []string{"event_id", "memory_id"} {
		if _, ok := f2[k]; ok {
			t.Errorf("f2 should omit %s: %v", k, f2)
		}
	}
	cursor1, _ := out["next_cursor"].(string)
	if cursor1 == "" {
		t.Fatal("expected next_cursor on page1")
	}

	args := fmt.Sprintf(`{"person_id":"p1","cursor":%q,"limit":2}`, cursor1)
	out = decodePersonData(t, personExecute(t, env.tool, "u1", "get", args))
	page2 := out["facts"].([]any)
	if len(page2) != 2 || page2[0].(map[string]any)["id"] != "f3" || page2[1].(map[string]any)["id"] != "f4" {
		t.Fatalf("page2 = %v", page2)
	}
	f3 := page2[0].(map[string]any)
	for _, k := range []string{"event_id", "memory_id"} {
		if _, ok := f3[k]; ok {
			t.Errorf("empty pointer %s should be omitted: %v", k, f3)
		}
	}
	cursor2, _ := out["next_cursor"].(string)
	if cursor2 == "" {
		t.Fatal("expected next_cursor on page2")
	}

	args = fmt.Sprintf(`{"person_id":"p1","cursor":%q,"limit":2}`, cursor2)
	out = decodePersonData(t, personExecute(t, env.tool, "u1", "get", args))
	page3 := out["facts"].([]any)
	if len(page3) != 1 || page3[0].(map[string]any)["id"] != "f5" {
		t.Fatalf("page3 = %v", page3)
	}
	if out["next_cursor"] != "" {
		t.Errorf("last page next_cursor = %v", out["next_cursor"])
	}

	// limit <= 0 使用 pageSize；超上限按 50 截断（此处仅 5 条全部返回）。
	out = decodePersonData(t, personExecute(t, env.tool, "u1", "get", `{"person_id":"p1","limit":-5}`))
	if len(out["facts"].([]any)) != 2 || out["next_cursor"] == "" {
		t.Errorf("negative limit should use pageSize=2: %v", out)
	}
	out = decodePersonData(t, personExecute(t, env.tool, "u1", "get", `{"person_id":"p1","limit":999}`))
	if len(out["facts"].([]any)) != 5 || out["next_cursor"] != "" {
		t.Errorf("large limit should return all 5: %v", out)
	}

	// 无 facts 的卡：facts 为空数组、summary 空串仍保留键。
	out = decodePersonData(t, personExecute(t, env.tool, "u1", "get", `{"person_id":"p2"}`))
	if facts, ok := out["facts"].([]any); !ok || len(facts) != 0 {
		t.Errorf("empty facts should be []: %v", out["facts"])
	}
	if s, ok := out["summary"]; !ok || s != "" {
		t.Errorf("get summary key should exist even when empty: %v", out)
	}
}

func TestPersonToolGet_Errors(t *testing.T) {
	env := setupPersonToolEnv(t)
	seedPerson(t, env, model.Person{ID: "p1", UserID: "u1", Name: "常勇"})
	seedPerson(t, env, model.Person{ID: "p2", UserID: "u1", Name: "已合并", Status: model.PersonStatusMerged})
	seedPerson(t, env, model.Person{ID: "p3", UserID: "u1", Name: "已忘掉", Status: model.PersonStatusForgotten})
	seedPerson(t, env, model.Person{ID: "p4", UserID: "u2", Name: "别人的"})

	for _, tc := range []struct {
		name string
		args string
		want string
	}{
		{"missing id", `{}`, "person_id 不能为空"},
		{"blank id", `{"person_id":"   "}`, "person_id 不能为空"},
		{"prefix only", `{"person_id":"p:"}`, "person_id 不能为空"},
		{"nonexistent", `{"person_id":"nope"}`, "人物不存在或已被忘掉/合并"},
		{"merged", `{"person_id":"p2"}`, "人物不存在或已被忘掉/合并"},
		{"forgotten", `{"person_id":"p3"}`, "人物不存在或已被忘掉/合并"},
		{"other user", `{"person_id":"p4"}`, "人物不存在或已被忘掉/合并"},
		{"bad cursor", `{"person_id":"p1","cursor":"!!!"}`, "读取人物事实失败：游标可能已失效"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := personExecute(t, env.tool, "u1", "get", tc.args)
			if res.Success || !strings.Contains(res.Error, tc.want) {
				t.Fatalf("got %+v, want error containing %q", res, tc.want)
			}
		})
	}

	t.Run("people db error", func(t *testing.T) {
		dropEnv := setupPersonToolEnv(t)
		if err := dropEnv.db.Migrator().DropTable(&model.Person{}); err != nil {
			t.Fatalf("drop people: %v", err)
		}
		buf := logtest.Capture(t)
		res := personExecute(t, dropEnv.tool, "u1", "get", `{"person_id":"p1"}`)
		if res.Success || !strings.Contains(res.Error, "读取人物卡失败，请稍后重试") {
			t.Fatalf("got %+v", res)
		}
		if !strings.Contains(buf.String(), "[person] get failed") {
			t.Errorf("expected get error log, got %q", buf.String())
		}
	})

	t.Run("facts db error", func(t *testing.T) {
		dropEnv := setupPersonToolEnv(t)
		seedPerson(t, dropEnv, model.Person{ID: "p1", UserID: "u1", Name: "常勇"})
		if err := dropEnv.db.Migrator().DropTable(&model.PersonFact{}); err != nil {
			t.Fatalf("drop person_facts: %v", err)
		}
		buf := logtest.Capture(t)
		res := personExecute(t, dropEnv.tool, "u1", "get", `{"person_id":"p1"}`)
		if res.Success || !strings.Contains(res.Error, "读取人物事实失败") {
			t.Fatalf("got %+v", res)
		}
		if !strings.Contains(buf.String(), "[person] get facts failed") {
			t.Errorf("expected get facts warn log, got %q", buf.String())
		}
	})
}

func TestPersonToolFacts_FullPaginationAndTieBreak(t *testing.T) {
	env := setupPersonToolEnv(t)
	env.tool = NewPersonTool(env.people, env.facts, 2)
	seedPerson(t, env, model.Person{ID: "p1", UserID: "u1", Name: "常勇"})
	seedPerson(t, env, model.Person{ID: "p2", UserID: "u1", Name: "无事实"})
	t0 := time.Date(2026, 12, 2, 10, 0, 0, 0, time.UTC)
	rows := []model.PersonFact{
		{ID: "f1", UserID: "u1", PersonID: "p1", Quote: "同时间1", SaidAt: t0, Status: model.PersonFactStatusActive, SourceType: model.PersonSourceMessage, SourceID: "f1", QuoteHash: "h1"},
		{ID: "f2", UserID: "u1", PersonID: "p1", Quote: "同时间2", SaidAt: t0, Status: model.PersonFactStatusActive, SourceType: model.PersonSourceMessage, SourceID: "f2", QuoteHash: "h2"},
		{ID: "f3", UserID: "u1", PersonID: "p1", Quote: "同时间3", SaidAt: t0, Status: model.PersonFactStatusActive, SourceType: model.PersonSourceMessage, SourceID: "f3", QuoteHash: "h3"},
		{ID: "f4", UserID: "u1", PersonID: "p1", Quote: "较新", SaidAt: t0.Add(time.Second), Status: model.PersonFactStatusActive, SourceType: model.PersonSourceMessage, SourceID: "f4", QuoteHash: "h4"},
		{ID: "f5", UserID: "u1", PersonID: "p1", Quote: "最新", SaidAt: t0.Add(2 * time.Second), Status: model.PersonFactStatusActive, SourceType: model.PersonSourceMessage, SourceID: "f5", QuoteHash: "h5"},
		// 非 active 事实不应出现。
		{ID: "f6", UserID: "u1", PersonID: "p1", Quote: "已替换", SaidAt: t0.Add(10 * time.Second), Status: model.PersonFactStatusReplaced, SourceType: model.PersonSourceMessage, SourceID: "f6", QuoteHash: "h6"},
		{ID: "f7", UserID: "u2", PersonID: "p1", Quote: "别人的", SaidAt: t0.Add(11 * time.Second), Status: model.PersonFactStatusActive, SourceType: model.PersonSourceMessage, SourceID: "f7", QuoteHash: "h7"},
	}
	if err := env.db.Create(&rows).Error; err != nil {
		t.Fatalf("seed facts: %v", err)
	}

	var all []string
	cursor := ""
	for page := 0; page < 5; page++ {
		args := fmt.Sprintf(`{"person_id":"p:p1","cursor":%q,"limit":2}`, cursor)
		out := decodePersonData(t, personExecute(t, env.tool, "u1", "facts", args))
		if out["person_id"] != "p1" {
			t.Errorf("person_id = %v", out["person_id"])
		}
		items := out["facts"].([]any)
		for _, it := range items {
			all = append(all, it.(map[string]any)["id"].(string))
		}
		cursor, _ = out["next_cursor"].(string)
		if cursor == "" {
			break
		}
	}
	want := "f5,f4,f3,f2,f1"
	if strings.Join(all, ",") != want {
		t.Errorf("paged ids = %v, want %s", all, want)
	}
	if cursor != "" {
		t.Errorf("final cursor should be empty, got %q", cursor)
	}

	// 空结果仍返回 []。
	out := decodePersonData(t, personExecute(t, env.tool, "u1", "facts", `{"person_id":"p2"}`))
	if facts, ok := out["facts"].([]any); !ok || len(facts) != 0 {
		t.Errorf("empty facts should be []: %v", out["facts"])
	}
	if out["next_cursor"] != "" {
		t.Errorf("empty facts next_cursor = %v", out["next_cursor"])
	}
}

func TestPersonToolFacts_LimitsErrorsAndDBFailure(t *testing.T) {
	env := setupPersonToolEnv(t)
	env.tool = NewPersonTool(env.people, env.facts, 3)
	seedPerson(t, env, model.Person{ID: "p1", UserID: "u1", Name: "常勇"})
	seedPerson(t, env, model.Person{ID: "p2", UserID: "u1", Name: "大量事实"})
	seedPerson(t, env, model.Person{ID: "p3", UserID: "u1", Name: "已合并", Status: model.PersonStatusMerged})
	seedPerson(t, env, model.Person{ID: "p4", UserID: "u1", Name: "已忘掉", Status: model.PersonStatusForgotten})
	seedPerson(t, env, model.Person{ID: "p5", UserID: "u2", Name: "别人的"})

	base := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 6; i++ {
		seedPersonFact(t, env, model.PersonFact{
			ID: fmt.Sprintf("s%d", i), UserID: "u1", PersonID: "p1",
			Quote: fmt.Sprintf("小事实%d", i), SaidAt: base.Add(time.Duration(i) * time.Second),
		})
	}
	many := make([]model.PersonFact, 0, 55)
	for i := 0; i < 55; i++ {
		many = append(many, model.PersonFact{
			ID: fmt.Sprintf("m%02d", i), UserID: "u1", PersonID: "p2",
			Quote: fmt.Sprintf("大量%d", i), SaidAt: base.Add(time.Duration(i) * time.Second),
			Status: model.PersonFactStatusActive, SourceType: model.PersonSourceMessage,
			SourceID: fmt.Sprintf("m%02d", i), QuoteHash: fmt.Sprintf("hm%02d", i),
		})
	}
	if err := env.db.Create(&many).Error; err != nil {
		t.Fatalf("seed many facts: %v", err)
	}

	for _, tc := range []struct {
		name string
		args string
		want string
	}{
		{"missing id", `{}`, "person_id 不能为空"},
		{"prefix only", `{"person_id":"p:"}`, "person_id 不能为空"},
		{"nonexistent", `{"person_id":"nope"}`, "人物不存在或已被忘掉/合并"},
		{"merged", `{"person_id":"p3"}`, "人物不存在或已被忘掉/合并"},
		{"forgotten", `{"person_id":"p4"}`, "人物不存在或已被忘掉/合并"},
		{"other user", `{"person_id":"p5"}`, "人物不存在或已被忘掉/合并"},
		{"bad cursor", `{"person_id":"p1","cursor":"!!!"}`, "事实翻页失败：游标可能已失效"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := personExecute(t, env.tool, "u1", "facts", tc.args)
			if res.Success || !strings.Contains(res.Error, tc.want) {
				t.Fatalf("got %+v, want %q", res, tc.want)
			}
		})
	}

	// limit 0 / 负数使用 pageSize=3。
	for _, args := range []string{`{"person_id":"p1","limit":0}`, `{"person_id":"p1","limit":-2}`} {
		out := decodePersonData(t, personExecute(t, env.tool, "u1", "facts", args))
		if len(out["facts"].([]any)) != 3 || out["next_cursor"] == "" {
			t.Errorf("args=%s want 3 facts + cursor, got %v", args, out)
		}
	}
	// limit > 50 截断为 50。
	out := decodePersonData(t, personExecute(t, env.tool, "u1", "facts", `{"person_id":"p2","limit":999}`))
	if len(out["facts"].([]any)) != 50 || out["next_cursor"] == "" {
		t.Errorf("limit 999 should cap at 50, got %d cursor=%v", len(out["facts"].([]any)), out["next_cursor"])
	}

	t.Run("person lookup db error", func(t *testing.T) {
		dropEnv := setupPersonToolEnv(t)
		if err := dropEnv.db.Migrator().DropTable(&model.Person{}); err != nil {
			t.Fatalf("drop people: %v", err)
		}
		buf := logtest.Capture(t)
		res := personExecute(t, dropEnv.tool, "u1", "facts", `{"person_id":"p1"}`)
		if res.Success || !strings.Contains(res.Error, "读取人物卡失败，请稍后重试") {
			t.Fatalf("got %+v", res)
		}
		if !strings.Contains(buf.String(), "[person] facts lookup person failed") {
			t.Errorf("expected log, got %q", buf.String())
		}
	})

	t.Run("facts query db error", func(t *testing.T) {
		dropEnv := setupPersonToolEnv(t)
		seedPerson(t, dropEnv, model.Person{ID: "p1", UserID: "u1", Name: "常勇"})
		if err := dropEnv.db.Migrator().DropTable(&model.PersonFact{}); err != nil {
			t.Fatalf("drop person_facts: %v", err)
		}
		buf := logtest.Capture(t)
		res := personExecute(t, dropEnv.tool, "u1", "facts", `{"person_id":"p1"}`)
		if res.Success || !strings.Contains(res.Error, "事实翻页失败：游标可能已失效") {
			t.Fatalf("got %+v", res)
		}
		if !strings.Contains(buf.String(), "[person] facts cursor page failed") {
			t.Errorf("expected log, got %q", buf.String())
		}
	})
}
