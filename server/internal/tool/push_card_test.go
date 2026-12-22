package tool

import (
	"context"
	"encoding/json"
	"log"
	"reflect"
	"strings"
	"testing"

	"gorm.io/gorm"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/util"
)

func findPushCardSchema(t *testing.T, tl Tool) FuncSchema {
	t.Helper()
	for _, f := range tl.Functions() {
		if f.Name == "push_card" {
			return f
		}
	}
	t.Fatalf("%s missing push_card function", tl.Name())
	return FuncSchema{}
}

func assertPushCardSchema(t *testing.T, tl Tool, requiredParam string, catalogFuncs []string) {
	t.Helper()
	f := findPushCardSchema(t, tl)
	if f.Display != "推送卡片" {
		t.Errorf("%s push_card display = %q", tl.Name(), f.Display)
	}
	for _, sub := range []string{
		"只在用户明确要看某条内容的卡片/可点入口",
		"普通查询、刚创建/修改（已有自动出卡）都不必再 push",
		"不知道 id 时先用列表/检索函数找",
		"不要为了出卡去修改或新建记录",
	} {
		if !strings.Contains(f.Description, sub) {
			t.Errorf("%s push_card description missing %q: %s", tl.Name(), sub, f.Description)
		}
	}
	params := f.Parameters
	if params["type"] != "object" {
		t.Errorf("%s push_card params type = %v", tl.Name(), params["type"])
	}
	req, ok := params["required"].([]string)
	if !ok || len(req) != 1 || req[0] != requiredParam {
		t.Errorf("%s push_card required = %#v, want [%s]", tl.Name(), params["required"], requiredParam)
	}
	props, ok := params["properties"].(map[string]interface{})
	if !ok || len(props) != 1 {
		t.Fatalf("%s push_card properties = %#v, want only %s", tl.Name(), params["properties"], requiredParam)
	}
	prop, ok := props[requiredParam].(map[string]interface{})
	if !ok || prop["type"] != "string" {
		t.Errorf("%s push_card property %s = %#v", tl.Name(), requiredParam, prop)
	}
	ro := tl.ReadOnlyFuncs()
	if ro == nil || !ro["push_card"] {
		t.Errorf("%s push_card must be declared read-only: %v", tl.Name(), ro)
	}
	cp, ok := tl.(CatalogProvider)
	if !ok {
		t.Fatalf("%s must implement CatalogProvider", tl.Name())
	}
	entry, visible := cp.Catalog()
	if !visible {
		t.Fatalf("%s catalog not visible", tl.Name())
	}
	if !reflect.DeepEqual(entry.Funcs, catalogFuncs) {
		t.Errorf("%s Catalog().Funcs = %v, want unchanged %v", tl.Name(), entry.Funcs, catalogFuncs)
	}
}

// T-PUSH-01：4 个工具的 schema / 只读声明 / Catalog 不变。
func TestPushCardSchemaContract(t *testing.T) {
	doc, _ := setupDocumentToolWithDB(t)
	assertPushCardSchema(t, doc, "id", []string{"get_document", "update_document", "list_annotations", "create_document"})

	htmlTool, _, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	assertPushCardSchema(t, htmlTool, "artifact_id", []string{"create", "list", "get", "patch"})

	bk, _ := setupBookkeepingWithDB(t)
	assertPushCardSchema(t, bk, "id", []string{"create_bill", "update_bill", "query_bills"})

	mem := NewRecordMemoryTool(nil, service.NewUserMemoryRepo(nil), func(context.Context, string) (bool, error) { return false, nil })
	assertPushCardSchema(t, mem, "id", []string{"record_memory"})
}

func pushCardCaptureLog(t *testing.T) *strings.Builder {
	t.Helper()
	var buf strings.Builder
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

func seedPushDoc(t *testing.T, db *gorm.DB, id, userID, title, tags, content string, status int) {
	t.Helper()
	doc := &model.Document{
		ID: id, UserID: userID, Title: title, Content: content, Tags: tags,
		Audience: model.DocumentAudienceFinished, Status: status,
	}
	if err := db.Create(doc).Error; err != nil {
		t.Fatalf("seed document %s: %v", id, err)
	}
}

func docRow(t *testing.T, db *gorm.DB, id string) model.Document {
	t.Helper()
	var d model.Document
	if err := db.Where("id = ?", id).First(&d).Error; err != nil {
		t.Fatalf("load document %s: %v", id, err)
	}
	return d
}

// T-PUSH-02 / 03：document.push_card 成功字段、只读、失败/隔离。
func TestDocumentPushCard(t *testing.T) {
	tl, db := setupDocumentToolWithDB(t)
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}
	spy := registerQuerySpy(t, db)

	long := strings.Repeat("字", docPreviewLen+50)
	seedPushDoc(t, db, "d1", "u1", "旧文档", "技术,Go", long, model.DocumentStatusActive)
	seedPushDoc(t, db, "d-empty-tags", "u1", "无标签", "", "短正文", model.DocumentStatusActive)
	seedPushDoc(t, db, "d-deleted", "u1", "回收站", "", "x", model.DocumentStatusDeleted)
	seedPushDoc(t, db, "d-other", "u2", "别人的", "", "x", model.DocumentStatusActive)

	before := docRow(t, db, "d1")
	spy.tables = nil
	res := tl.Execute(ec, "push_card", json.RawMessage(`{"id":"d1"}`))
	if !res.Success {
		t.Fatalf("push_card failed: %+v", res)
	}
	var data map[string]any
	if err := json.Unmarshal(res.Data, &data); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	wantKeys := map[string]bool{"id": true, "title": true, "tags": true, "preview": true}
	if len(data) != len(wantKeys) {
		t.Fatalf("keys = %v, want exactly %v", data, wantKeys)
	}
	for k := range wantKeys {
		if _, ok := data[k]; !ok {
			t.Errorf("missing key %q in %v", k, data)
		}
	}
	if data["id"] != "d1" || data["title"] != "旧文档" || data["tags"] != "技术,Go" {
		t.Errorf("unexpected data: %v", data)
	}
	wantPreview := util.TruncateContent(long, docPreviewLen)
	if data["preview"] != wantPreview {
		t.Errorf("preview = %q, want %q", data["preview"], wantPreview)
	}
	if got := data["preview"].(string); len([]rune(got)) != docPreviewLen+3 || !strings.HasSuffix(got, "...") {
		t.Errorf("long preview should be %d runes + ..., got %d runes: %q", docPreviewLen, len([]rune(got)), got)
	}
	for _, forbidden := range []string{"content", "audience", "conversation_id", "status"} {
		if _, ok := data[forbidden]; ok {
			t.Errorf("data must not contain %q: %v", forbidden, data)
		}
	}
	if n := spy.count("documents"); n != 1 {
		t.Errorf("expected exactly one docs query, got %d", n)
	}
	after := docRow(t, db, "d1")
	if !reflect.DeepEqual(before, after) {
		t.Errorf("push_card must not modify document:\nbefore=%+v\nafter=%+v", before, after)
	}
	var count int64
	if err := db.Model(&model.Document{}).Count(&count).Error; err != nil || count != 4 {
		t.Errorf("row count = %d err=%v, want 4", count, err)
	}

	// 空 tags 保留键与空串；短 preview 原样。
	res = tl.Execute(ec, "push_card", json.RawMessage(`{"id":"d-empty-tags"}`))
	if !res.Success {
		t.Fatalf("push empty tags failed: %+v", res)
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(res.Data, &raw); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if string(raw["tags"]) != `""` {
		t.Errorf("empty tags must serialize as \"\": %s", res.Data)
	}
	var emptyData map[string]any
	if err := json.Unmarshal(res.Data, &emptyData); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if emptyData["preview"] != "短正文" {
		t.Errorf("short preview = %v, want 短正文", emptyData["preview"])
	}

	// 校验错误不触库。
	for _, tc := range []struct {
		name string
		args string
		want string
	}{
		{"missing id", `{}`, "id 必填"},
		{"empty id", `{"id":""}`, "id 必填"},
		{"blank id", `{"id":"  "}`, "id 必填"},
		{"wrong param", `{"artifact_id":"d1"}`, "invalid args"},
		{"wrong type", `{"id":123}`, "invalid args"},
		{"bad json", `{`, "invalid args"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spy.tables = nil
			res := tl.Execute(ec, "push_card", json.RawMessage(tc.args))
			if res.Success || !strings.Contains(res.Error, tc.want) {
				t.Fatalf("got %+v, want error containing %q", res, tc.want)
			}
			if n := spy.total(); n != 0 {
				t.Errorf("validation error must not hit DB, got %d queries", n)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		userID string
		id     string
	}{
		{"nonexistent", "u1", "nope"},
		{"deleted", "u1", "d-deleted"},
		{"other user", "u1", "d-other"},
		{"wrong user own doc", "u2", "d1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := tl.Execute(&ExecuteContext{Ctx: context.Background(), UserID: tc.userID}, "push_card", json.RawMessage(`{"id":"`+tc.id+`"}`))
			if res.Success || !strings.Contains(res.Error, "文档不存在或已移入回收站") {
				t.Fatalf("got %+v, want not found error", res)
			}
		})
	}

	var buf strings.Builder
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	if err := db.Migrator().DropTable(&model.Document{}); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	res = tl.Execute(ec, "push_card", json.RawMessage(`{"id":"d1"}`))
	if res.Success || !strings.Contains(res.Error, "读取文档失败") {
		t.Fatalf("db error: got %+v, want readable error", res)
	}
	if !strings.Contains(buf.String(), "push_card") || !strings.Contains(buf.String(), "d1") {
		t.Errorf("db error not logged with context: %q", buf.String())
	}
}

func seedPushArtifact(t *testing.T, db *gorm.DB, id, userID, title, summary string) {
	t.Helper()
	source := `<html><body><h1>` + strings.Repeat("长正文", 50) + `</h1></body></html>`
	a := &model.Artifact{
		ID: id, UserID: userID, ConversationID: "c1", Title: title, Summary: summary,
		Tags: "手账,旅行", PolicyVersion: 1, HTML: source, SourceHTML: source,
	}
	if err := db.Create(a).Error; err != nil {
		t.Fatalf("seed artifact %s: %v", id, err)
	}
}

func artifactRow(t *testing.T, db *gorm.DB, id string) model.Artifact {
	t.Helper()
	var a model.Artifact
	if err := db.Unscoped().Where("id = ?", id).First(&a).Error; err != nil {
		t.Fatalf("load artifact %s: %v", id, err)
	}
	return a
}

// T-PUSH-04 / 05：html.push_card 成功字段、只读、ProjectionWrapper 透传、失败/隔离。
func TestHTMLPushCard(t *testing.T) {
	tl, db, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}

	seedPushArtifact(t, db, "a1", "u1", "手账页", "一句话摘要")
	seedPushArtifact(t, db, "a2", "u1", "待删页", "待删")
	if err := db.Delete(&model.Artifact{ID: "a2"}).Error; err != nil {
		t.Fatalf("soft delete a2: %v", err)
	}
	seedPushArtifact(t, db, "a3", "u2", "别人的页", "别人的")

	before := artifactRow(t, db, "a1")
	res := tl.Execute(ec, "push_card", json.RawMessage(`{"artifact_id":"a1"}`))
	if !res.Success {
		t.Fatalf("push_card failed: %+v", res)
	}
	var data map[string]any
	if err := json.Unmarshal(res.Data, &data); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	wantKeys := map[string]bool{"artifact_id": true, "type": true, "title": true, "summary": true}
	if len(data) != len(wantKeys) {
		t.Fatalf("keys = %v, want exactly %v", data, wantKeys)
	}
	for k := range wantKeys {
		if _, ok := data[k]; !ok {
			t.Errorf("missing key %q in %v", k, data)
		}
	}
	if data["artifact_id"] != "a1" || data["type"] != "html" || data["title"] != "手账页" || data["summary"] != "一句话摘要" {
		t.Errorf("unexpected data: %v", data)
	}
	for _, forbidden := range []string{"html", "source_html", "tags", "policy_version", "conversation_id"} {
		if _, ok := data[forbidden]; ok {
			t.Errorf("data must not contain %q: %v", forbidden, data)
		}
	}
	after := artifactRow(t, db, "a1")
	if !reflect.DeepEqual(before, after) {
		t.Errorf("push_card must not modify artifact:\nbefore=%+v\nafter=%+v", before, after)
	}

	// appinit 的 html 工具是 ProjectionWrapper（仅 get 有规则）；push_card 原样透传。
	wrapped := NewProjectionWrapper(tl, map[string]ProjectionRule{"get": HTMLGetProjectionRule()})
	res = wrapped.Execute(ec, "push_card", json.RawMessage(`{"artifact_id":"a1"}`))
	if !res.Success || res.Projected {
		t.Fatalf("projection wrapper push_card: %+v", res)
	}
	var wrappedData map[string]any
	if err := json.Unmarshal(res.Data, &wrappedData); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if wrappedData["artifact_id"] != "a1" || len(wrappedData) != 4 {
		t.Errorf("wrapped push_card should pass through unchanged: %v", wrappedData)
	}

	for _, tc := range []struct {
		name string
		args string
		want string
	}{
		{"missing id", `{}`, "artifact_id 必填"},
		{"empty id", `{"artifact_id":""}`, "artifact_id 必填"},
		{"blank id", `{"artifact_id":"  "}`, "artifact_id 必填"},
		{"wrong param id", `{"id":"a1"}`, "invalid args"},
		{"wrong type", `{"artifact_id":1}`, "invalid args"},
		{"bad json", `{`, "invalid args"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := tl.Execute(ec, "push_card", json.RawMessage(tc.args))
			if res.Success || !strings.Contains(res.Error, tc.want) {
				t.Fatalf("got %+v, want error containing %q", res, tc.want)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		userID string
		id     string
	}{
		{"nonexistent", "u1", "nope"},
		{"soft deleted", "u1", "a2"},
		{"other user", "u1", "a3"},
		{"wrong user own page", "u2", "a1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := tl.Execute(&ExecuteContext{Ctx: context.Background(), UserID: tc.userID}, "push_card", json.RawMessage(`{"artifact_id":"`+tc.id+`"}`))
			if res.Success || !strings.Contains(res.Error, "页面不存在或已被删除") {
				t.Fatalf("got %+v, want not found error", res)
			}
		})
	}

	var buf strings.Builder
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	if err := db.Migrator().DropTable(&model.Artifact{}); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	res = tl.Execute(ec, "push_card", json.RawMessage(`{"artifact_id":"a1"}`))
	if res.Success || !strings.Contains(res.Error, "读取页面失败") {
		t.Fatalf("db error: got %+v, want readable error", res)
	}
	if !strings.Contains(buf.String(), "push_card") || !strings.Contains(buf.String(), "a1") {
		t.Errorf("db error not logged with context: %q", buf.String())
	}
}

func seedPushBill(t *testing.T, db *gorm.DB, id, userID string, status int) {
	t.Helper()
	b := &model.Bill{
		ID: id, UserID: userID, Item: "精酿啤酒", Amount: 80.5, Category1: "餐饮", Category2: "啤酒",
		ConsumeType: "一次性", Date: "2026-06-15", PayType: "现金", Owner: "我",
		Remark: "和朋友一起", Status: status,
	}
	if err := db.Create(b).Error; err != nil {
		t.Fatalf("seed bill %s: %v", id, err)
	}
}

func billRow(t *testing.T, db *gorm.DB, id string) model.Bill {
	t.Helper()
	var b model.Bill
	if err := db.Where("id = ?", id).First(&b).Error; err != nil {
		t.Fatalf("load bill %s: %v", id, err)
	}
	return b
}

// T-PUSH-06 / 07：bookkeeping.push_card 成功字段、只读、失败/隔离。
func TestBookkeepingPushCard(t *testing.T) {
	tl, db := setupBookkeepingWithDB(t)
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}
	spy := registerQuerySpy(t, db)
	seedPushBill(t, db, "b1", "u1", model.BillStatusNormal)
	seedPushBill(t, db, "b2", "u1", model.BillStatusCancel)
	seedPushBill(t, db, "b3", "u2", model.BillStatusNormal)

	before := billRow(t, db, "b1")
	spy.tables = nil
	res := tl.Execute(ec, "push_card", json.RawMessage(`{"id":"b1"}`))
	if !res.Success {
		t.Fatalf("push_card failed: %+v", res)
	}
	var data map[string]any
	if err := json.Unmarshal(res.Data, &data); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	wantKeys := map[string]bool{"id": true, "category1": true, "category2": true, "item": true, "amount": true}
	if len(data) != len(wantKeys) {
		t.Fatalf("keys = %v, want exactly %v", data, wantKeys)
	}
	for k := range wantKeys {
		if _, ok := data[k]; !ok {
			t.Errorf("missing key %q in %v", k, data)
		}
	}
	if data["id"] != "b1" || data["item"] != "精酿啤酒" || data["category1"] != "餐饮" ||
		data["category2"] != "啤酒" || data["amount"] != 80.5 {
		t.Errorf("unexpected data: %v", data)
	}
	for _, forbidden := range []string{"remark", "date", "owner", "status", "consume_type", "pay_type"} {
		if _, ok := data[forbidden]; ok {
			t.Errorf("data must not contain %q: %v", forbidden, data)
		}
	}
	if spy.count("bills") != 1 {
		t.Errorf("expected one bills query, got %d", spy.count("bills"))
	}
	after := billRow(t, db, "b1")
	if !reflect.DeepEqual(before, after) {
		t.Errorf("push_card must not modify bill:\nbefore=%+v\nafter=%+v", before, after)
	}

	for _, tc := range []struct {
		name string
		args string
		want string
	}{
		{"missing id", `{}`, "id 必填"},
		{"empty id", `{"id":""}`, "id 必填"},
		{"blank id", `{"id":" "}`, "id 必填"},
		{"wrong param", `{"artifact_id":"b1"}`, "invalid args"},
		{"wrong type", `{"id":123}`, "invalid args"},
		{"bad json", `{`, "invalid args"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spy.tables = nil
			res := tl.Execute(ec, "push_card", json.RawMessage(tc.args))
			if res.Success || !strings.Contains(res.Error, tc.want) {
				t.Fatalf("got %+v, want error containing %q", res, tc.want)
			}
			if n := spy.total(); n != 0 {
				t.Errorf("validation error must not hit DB, got %d queries", n)
			}
		})
	}

	for _, tc := range []struct {
		name   string
		userID string
		id     string
	}{
		{"nonexistent", "u1", "nope"},
		{"cancelled", "u1", "b2"},
		{"other user", "u1", "b3"},
		{"wrong user own bill", "u2", "b1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := tl.Execute(&ExecuteContext{Ctx: context.Background(), UserID: tc.userID}, "push_card", json.RawMessage(`{"id":"`+tc.id+`"}`))
			if res.Success || !strings.Contains(res.Error, "账单不存在") {
				t.Fatalf("got %+v, want not found error", res)
			}
		})
	}

	var buf strings.Builder
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	if err := db.Migrator().DropTable(&model.Bill{}); err != nil {
		t.Fatalf("drop table: %v", err)
	}
	res = tl.Execute(ec, "push_card", json.RawMessage(`{"id":"b1"}`))
	if res.Success || !strings.Contains(res.Error, "读取账单失败") {
		t.Fatalf("db error: got %+v, want readable error", res)
	}
	if !strings.Contains(buf.String(), "push_card") || !strings.Contains(buf.String(), "b1") {
		t.Errorf("db error not logged with context: %q", buf.String())
	}
}
