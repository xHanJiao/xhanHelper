package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"

	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func newWorkerRoleTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{Logger: logger.Discard})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sql db: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.WorkerRole{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

// newRoleTestRegistry — 生产等价工具注册表（真实 Catalog/Functions/ReadOnlyFuncs，零值 repo 不触发 DB 访问）。
func newRoleTestRegistry() *Registry {
	reg := NewRegistry()
	reg.Register(&DocumentTool{})
	reg.Register(&HTMLArtifactTool{})
	reg.Register(&ImageTool{})
	reg.Register(&WebTool{})
	reg.Register(&BookkeepingTool{})
	reg.Register(&ProfileTool{})
	reg.Register(&UnifiedSearchTool{})
	reg.Register(&MessageSearchTool{})
	reg.Register(&GetSummaryTool{})
	reg.Register(&EventTool{})
	reg.Register(&RawContentTool{})
	reg.Register(&DatetimeTool{})
	reg.Register(&CalculatorTool{})
	return reg
}

func newWorkerRoleTestTool(t *testing.T) (*WorkerRoleTool, *service.WorkerRoleRepo, *Registry, *gorm.DB) {
	t.Helper()
	db := newWorkerRoleTestDB(t)
	repo := service.NewWorkerRoleRepo(db)
	reg := newRoleTestRegistry()
	return NewWorkerRoleTool(repo, reg, 40, 1800), repo, reg, db
}

func execWorkerRole(t *testing.T, tl *WorkerRoleTool, userID, fn string, args map[string]interface{}) *Result {
	t.Helper()
	var raw json.RawMessage
	if args == nil {
		raw = json.RawMessage(`{}`)
	} else {
		b, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		raw = b
	}
	return tl.Execute(&ExecuteContext{Ctx: context.Background(), UserID: userID, ConvID: "conv-1"}, fn, raw)
}

func roleResultView(t *testing.T, res *Result) roleView {
	t.Helper()
	if !res.Success {
		t.Fatalf("应成功: %s", res.Error)
	}
	var v roleView
	if err := json.Unmarshal(res.Data, &v); err != nil {
		t.Fatalf("解析角色视图失败: %v (%s)", err, string(res.Data))
	}
	return v
}

func TestWorkerRoleTool_Contract(t *testing.T) {
	tl, _, reg, _ := newWorkerRoleTestTool(t)
	if tl.Name() != "worker_role" {
		t.Fatalf("Name = %q", tl.Name())
	}
	cat, visible := tl.Catalog()
	if !visible || strings.TrimSpace(cat.ShortDesc) == "" || len(cat.Groups) != 0 {
		t.Fatalf("catalog = %+v visible=%v", cat, visible)
	}
	ro := tl.ReadOnlyFuncs()
	if len(ro) != 3 || !ro["list_roles"] || !ro["get_role"] || !ro["inspect_tools"] {
		t.Fatalf("ReadOnlyFuncs = %v", ro)
	}
	if ro["create_role"] || ro["update_role"] || ro["delete_role"] {
		t.Fatalf("写函数不应声明只读: %v", ro)
	}
	names := make(map[string]bool)
	for _, f := range tl.Functions() {
		names[f.Name] = true
	}
	for _, want := range []string{"list_roles", "get_role", "create_role", "update_role", "delete_role", "inspect_tools"} {
		if !names[want] {
			t.Errorf("Functions 缺少 %s", want)
		}
	}
	// plan 模式：只读放行、写拦截（走 Registry 执行层）。
	reg.Register(NewLoggingWrapper(tl, log.New(bytes.NewBuffer(nil), "", 0)))
	reg.ValidateAll()
	planEC := &ExecuteContext{Ctx: context.Background(), UserID: "u1", Mode: model.ConvModePlan}
	if res := reg.ExecuteByName(planEC, "worker_role", "list_roles", json.RawMessage(`{}`)); !res.Success {
		t.Fatalf("plan list_roles 应放行: %+v", res)
	}
	if res := reg.ExecuteByName(planEC, "worker_role", "create_role", json.RawMessage(`{}`)); res.Success || !strings.Contains(res.Error, "计划模式") {
		t.Fatalf("plan create_role 应拒绝: %+v", res)
	}
	if res := reg.ExecuteByName(planEC, "worker_role", "inspect_tools", json.RawMessage(`{}`)); !res.Success {
		t.Fatalf("plan inspect_tools 应放行: %+v", res)
	}
}

func TestWorkerRoleTool_CRUDAndIsolation(t *testing.T) {
	tl, repo, _, db := newWorkerRoleTestTool(t)
	// create_role(enabled=false) 必须落 false；角色白名单与预算规范化。
	res := execWorkerRole(t, tl, "u1", "create_role", map[string]interface{}{
		"name":             "ledger_reviewer",
		"description":      "账单复盘",
		"playbook":         "只读统计",
		"groups":           []string{"bookkeeping", "retrieval"},
		"whitelist":        map[string]interface{}{"bookkeeping": []string{"query_bills", "get_monthly_stats"}},
		"reasoning_effort": "high",
		"max_iterations":   12,
		"timeout_seconds":  120,
		"enabled":          false,
	})
	v := roleResultView(t, res)
	if v.Enabled || v.IsBuiltin || v.ReasoningEffort != "high" || v.MaxIterations != 12 || v.TimeoutSeconds != 120 {
		t.Fatalf("create 返回 = %+v", v)
	}
	stored, err := repo.FindByName(context.Background(), "u1", "ledger_reviewer")
	if err != nil || stored == nil || stored.Enabled {
		t.Fatalf("enabled=false 持久化失败: %+v err=%v", stored, err)
	}
	if result := db.Model(&model.WorkerRole{}).Where("name = ?", "ledger_reviewer").Update("enabled", false); result.Error != nil {
		t.Fatal(result.Error)
	}
	// 重名
	if res := execWorkerRole(t, tl, "u1", "create_role", map[string]interface{}{
		"name": "ledger_reviewer", "description": "x", "playbook": "p", "groups": []string{"content"},
	}); res.Success || !strings.Contains(res.Error, "已存在") {
		t.Fatalf("重名应报错: %+v", res)
	}
	// 跨用户看不到 / 改不了
	if res := execWorkerRole(t, tl, "u2", "get_role", map[string]interface{}{"name": "ledger_reviewer"}); res.Success || !strings.Contains(res.Error, "不存在") {
		t.Fatalf("跨用户 get 应失败: %+v", res)
	}
	listU2 := execWorkerRole(t, tl, "u2", "list_roles", nil)
	var viewsU2 []roleView
	if err := json.Unmarshal(listU2.Data, &viewsU2); err != nil || len(viewsU2) != 0 {
		t.Fatalf("u2 角色列表应为空: %s err=%v", string(listU2.Data), err)
	}
	// list 摘要不返回 playbook
	list := execWorkerRole(t, tl, "u1", "list_roles", nil)
	var views []roleView
	if err := json.Unmarshal(list.Data, &views); err != nil || len(views) != 1 || views[0].Playbook != "" || views[0].Name != "ledger_reviewer" {
		t.Fatalf("list_roles = %s err=%v", string(list.Data), err)
	}
	// get 返回完整 playbook/whitelist
	gv := roleResultView(t, execWorkerRole(t, tl, "u1", "get_role", map[string]interface{}{"name": "ledger_reviewer"}))
	if gv.Playbook != "只读统计" || !strings.Contains(strings.Join(gv.Groups, ","), "bookkeeping") || len(gv.Whitelist["bookkeeping"]) != 2 {
		t.Fatalf("get_role = %+v", gv)
	}
	// update 局部字段：清预算回 0、清 whitelist {}、enabled=false、改 effort；省略字段保持。
	uv := roleResultView(t, execWorkerRole(t, tl, "u1", "update_role", map[string]interface{}{
		"name":            "ledger_reviewer",
		"max_iterations":  0,
		"timeout_seconds": 0,
		"whitelist":       map[string]interface{}{},
		"enabled":         false,
		"description":     "新描述",
	}))
	if uv.MaxIterations != 0 || uv.TimeoutSeconds != 0 || len(uv.Whitelist) != 0 || uv.Enabled || uv.Description != "新描述" {
		t.Fatalf("update 后 = %+v", uv)
	}
	if uv.Playbook != "只读统计" || uv.ReasoningEffort != "high" {
		t.Fatalf("未传字段应保持: %+v", uv)
	}
	// 只更新一个字段，不把其他字段清空
	uv2 := roleResultView(t, execWorkerRole(t, tl, "u1", "update_role", map[string]interface{}{
		"name": "ledger_reviewer", "enabled": true,
	}))
	if !uv2.Enabled || uv2.Description != "新描述" {
		t.Fatalf("仅 enabled 更新 = %+v", uv2)
	}
	// 内置角色：可改不可删
	builtin := &model.WorkerRole{
		ID: "b1", UserID: "u1", Name: "researcher", Description: "d", Playbook: "p",
		ReasoningEffort: "low", IsBuiltin: true, Enabled: true,
	}
	builtin.SetRoleConfig([]string{"content"}, map[string][]string{})
	if err := repo.Create(context.Background(), builtin); err != nil {
		t.Fatal(err)
	}
	if res := execWorkerRole(t, tl, "u1", "update_role", map[string]interface{}{"name": "researcher", "enabled": false}); !res.Success {
		t.Fatalf("内置应可改: %+v", res)
	}
	if res := execWorkerRole(t, tl, "u1", "delete_role", map[string]interface{}{"name": "researcher"}); res.Success || !strings.Contains(res.Error, "内置") {
		t.Fatalf("内置删除应拒绝: %+v", res)
	}
	if res := execWorkerRole(t, tl, "u1", "delete_role", map[string]interface{}{"name": "ledger_reviewer"}); !res.Success {
		t.Fatalf("删除自定义角色失败: %+v", res)
	}
	if res := execWorkerRole(t, tl, "u1", "delete_role", map[string]interface{}{"name": "ledger_reviewer"}); res.Success || !strings.Contains(res.Error, "不存在") {
		t.Fatalf("删除不存在应报错: %+v", res)
	}
	// update 不存在
	if res := execWorkerRole(t, tl, "u1", "update_role", map[string]interface{}{"name": "nope", "description": "x"}); res.Success || !strings.Contains(res.Error, "不存在") {
		t.Fatalf("update 不存在应报错: %+v", res)
	}
}

func TestWorkerRoleTool_ValidationErrors(t *testing.T) {
	tl, _, _, db := newWorkerRoleTestTool(t)
	base := func(over map[string]interface{}) map[string]interface{} {
		m := map[string]interface{}{
			"name": "r1", "description": "d", "playbook": "p", "groups": []string{"content"},
		}
		for k, v := range over {
			if v == nil {
				delete(m, k)
			} else {
				m[k] = v
			}
		}
		return m
	}
	cases := []struct {
		name string
		fn   string
		args map[string]interface{}
		want string
	}{
		{"name 内部空格", "create_role", base(map[string]interface{}{"name": "a b"}), "空白"},
		{"name 换行", "create_role", base(map[string]interface{}{"name": "a\nb"}), "空白"},
		{"name 超长", "create_role", base(map[string]interface{}{"name": strings.Repeat("a", 51)}), "超长"},
		{"name 空", "create_role", base(map[string]interface{}{"name": "  "}), "必填"},
		{"desc 换行", "create_role", base(map[string]interface{}{"description": "a\nb"}), "单行"},
		{"desc 空", "create_role", base(map[string]interface{}{"description": ""}), "必填"},
		{"desc 超长", "create_role", base(map[string]interface{}{"description": strings.Repeat("字", 201)}), "超长"},
		{"playbook 空", "create_role", base(map[string]interface{}{"playbook": " "}), "playbook"},
		{"playbook 超长", "create_role", base(map[string]interface{}{"playbook": strings.Repeat("字", 4001)}), "超长"},
		{"groups 空", "create_role", base(map[string]interface{}{"groups": []string{}}), "groups"},
		{"groups 未知", "create_role", base(map[string]interface{}{"groups": []string{"bogus"}}), "未知工具组"},
		{"whitelist 顶层 null", "create_role", base(map[string]interface{}{"whitelist": nil}), "JSON 对象"},
		{"whitelist 顶层数组", "create_role", base(map[string]interface{}{"whitelist": []string{"x"}}), "JSON 对象"},
		{"whitelist 顶层标量", "create_role", base(map[string]interface{}{"whitelist": "x"}), "JSON 对象"},
		{"whitelist 顶层数字", "create_role", base(map[string]interface{}{"whitelist": 3}), "JSON 对象"},
		{"whitelist 值非数组", "create_role", base(map[string]interface{}{"whitelist": map[string]interface{}{"document": "x"}}), "字符串数组"},
		{"whitelist 通配符", "create_role", base(map[string]interface{}{"whitelist": map[string]interface{}{"document": []string{"*"}}}), "通配符"},
		{"whitelist 函数不存在", "create_role", base(map[string]interface{}{"whitelist": map[string]interface{}{"document": []string{"nope"}}}), "不存在"},
		{"whitelist 组外工具", "create_role", base(map[string]interface{}{"whitelist": map[string]interface{}{"bookkeeping": []string{"query_bills"}}}), "既不是"},
		{"whitelist 企图放行写账单", "create_role", base(map[string]interface{}{"groups": []string{"bookkeeping"}, "whitelist": map[string]interface{}{"bookkeeping": []string{"create_bill"}}}), "只读白名单"},
		{"effort 非法", "create_role", base(map[string]interface{}{"reasoning_effort": "ultra"}), "reasoning_effort"},
		{"max_iterations 过小", "create_role", base(map[string]interface{}{"max_iterations": 1}), "max_iterations"},
		{"max_iterations 超限", "create_role", base(map[string]interface{}{"max_iterations": 41}), "max_iterations"},
		{"timeout 过小", "create_role", base(map[string]interface{}{"timeout_seconds": 29}), "timeout_seconds"},
		{"timeout 超限", "create_role", base(map[string]interface{}{"timeout_seconds": 1801}), "timeout_seconds"},
		{"update 空 groups", "update_role", map[string]interface{}{"name": "r1", "groups": []string{}}, "groups"},
		{"update whitelist 顶层 null", "update_role", map[string]interface{}{"name": "r1", "whitelist": nil}, "JSON 对象"},
		{"update 未知字段", "update_role", map[string]interface{}{"name": "r1", "bogus": 1}, "unknown field"},
	}
	// 先建一个合法角色供 update 用
	roleResultView(t, execWorkerRole(t, tl, "u1", "create_role", base(map[string]interface{}{"name": "r1"})))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := tc.args
			if tc.name == "whitelist 顶层 null" {
				// map nil 会被 omitempty/编码为 null：显式传 whitelist:null
				args = base(map[string]interface{}{})
				args["whitelist"] = nil
			}
			var raw json.RawMessage
			if tc.fn == "create_role" && tc.name == "whitelist 顶层 null" {
				raw = json.RawMessage(`{"name":"r2","description":"d","playbook":"p","groups":["content"],"whitelist":null}`)
			} else {
				b, _ := json.Marshal(args)
				raw = b
			}
			res := tl.Execute(&ExecuteContext{Ctx: context.Background(), UserID: "u1"}, tc.fn, raw)
			if res.Success {
				t.Fatalf("应报错，实际成功: %s", string(res.Data))
			}
			if !strings.Contains(res.Error, tc.want) {
				t.Fatalf("错误 %q 应包含 %q", res.Error, tc.want)
			}
		})
	}
	var n int64
	db.Model(&model.WorkerRole{}).Count(&n)
	if n != 1 {
		t.Fatalf("校验失败不应写库，现有行数=%d", n)
	}
	// top-level whitelist null（create）已覆盖；再验证 Per-key null 在 model 层拒绝
	if _, err := model.ParseWorkerRoleWhitelistJSON(`{"document":null}`); err == nil {
		t.Fatal("per-key null 应报错")
	}
	// 校验失败不改已有角色
	before, _ := service.NewWorkerRoleRepo(db).FindByName(context.Background(), "u1", "r1")
	if before == nil || before.Description != "d" {
		t.Fatalf("原角色被破坏: %+v", before)
	}
}

func TestWorkerRoleTool_WhitelistExplicitDenyAndClientKeys(t *testing.T) {
	tl, _, _, _ := newWorkerRoleTestTool(t)
	// per-key [] 是合法显式拒绝；客户端 server_name（fs/shell/browser/ui）可作 key。
	v := roleResultView(t, execWorkerRole(t, tl, "u1", "create_role", map[string]interface{}{
		"name":        "deny_role",
		"description": "d",
		"playbook":    "p",
		"groups":      []string{"bookkeeping", "files", "browser"},
		"whitelist": map[string]interface{}{
			"bookkeeping": []string{},
			"fs":          []string{},
			"ui":          []string{"ask_user"},
		},
	}))
	if len(v.Whitelist["bookkeeping"]) != 0 || v.Whitelist["bookkeeping"] == nil {
		t.Fatalf("bookkeeping 显式拒绝应保留空数组: %+v", v.Whitelist)
	}
	if _, ok := v.Whitelist["fs"]; !ok {
		t.Fatalf("fs 显式拒绝应保留: %+v", v.Whitelist)
	}
	// ui.ask_user 作为 key 非法（key 是 server_name）
	res := execWorkerRole(t, tl, "u1", "create_role", map[string]interface{}{
		"name": "bad_client_key", "description": "d", "playbook": "p",
		"groups": []string{"browser"}, "whitelist": map[string]interface{}{"ui.ask_user": []string{"ask_user"}},
	})
	if res.Success || !strings.Contains(res.Error, "既不是") {
		t.Fatalf("展示名作 key 应报错: %+v", res)
	}
}

func TestWorkerRoleTool_LoggingRedactionAndRepoErrors(t *testing.T) {
	tl, _, _, db := newWorkerRoleTestTool(t)
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	roleResultView(t, execWorkerRole(t, tl, "u1", "create_role", map[string]interface{}{
		"name": "secret_role", "description": "d", "playbook": "PLAYBOOK_SECRET_CONTENT", "groups": []string{"content"},
	}))
	logs := buf.String()
	if !strings.Contains(logs, "create_role") || !strings.Contains(logs, "secret_role") {
		t.Fatalf("日志应含操作与角色名: %s", logs)
	}
	if strings.Contains(logs, "PLAYBOOK_SECRET_CONTENT") {
		t.Fatalf("日志不应泄露 playbook 全文: %s", logs)
	}
	// repo 错误向上返回（删表模拟）
	buf.Reset()
	if err := db.Migrator().DropTable(&model.WorkerRole{}); err != nil {
		t.Fatal(err)
	}
	res := execWorkerRole(t, tl, "u1", "list_roles", nil)
	if res.Success || res.Error == "" {
		t.Fatalf("repo 错误应 return Success=false: %+v", res)
	}
	if !strings.Contains(buf.String(), "list_roles") {
		t.Fatalf("repo 错误应打日志: %s", buf.String())
	}
}

func decodeInspect(t *testing.T, res *Result) inspectResult {
	t.Helper()
	if !res.Success {
		t.Fatalf("inspect 应成功: %s", res.Error)
	}
	var out inspectResult
	if err := json.Unmarshal(res.Data, &out); err != nil {
		t.Fatalf("解析 inspect 失败: %v (%s)", err, string(res.Data))
	}
	return out
}

func TestWorkerRoleTool_InspectSummaryAndFilters(t *testing.T) {
	tl, _, _, _ := newWorkerRoleTestTool(t)
	all := decodeInspect(t, execWorkerRole(t, tl, "u1", "inspect_tools", nil))
	gotGroups := make([]string, len(all.Groups))
	for i, g := range all.Groups {
		gotGroups[i] = g.ID
	}
	if strings.Join(gotGroups, ",") != "content,retrieval,files,browser,bookkeeping,mcp" {
		t.Fatalf("groups 顺序 = %v", gotGroups)
	}
	if len(all.Groups[4].Tools) != 1 || all.Groups[4].Tools[0].Name != "bookkeeping" {
		t.Fatalf("bookkeeping 组工具 = %+v", all.Groups[4].Tools)
	}
	bk := all.Groups[4].Tools[0]
	wantRO := []string{"query_bills", "get_bill_by_id", "get_monthly_stats", "get_category_stats", "get_category_options", "get_owner_options", "push_card"}
	if len(bk.Functions) != len(wantRO) {
		t.Fatalf("bookkeeping 只应列只读函数 %d 个: %+v", len(wantRO), bk.Functions)
	}
	for i, f := range bk.Functions {
		if f.Name != wantRO[i] || !f.ReadOnly {
			t.Fatalf("bookkeeping func[%d] = %+v", i, f)
		}
		if f.Parameters != nil {
			t.Fatalf("summary 不应返回 parameters: %+v", f)
		}
	}
	if all.Note == "" {
		t.Error("summary 应带 note 提示 detail=full/交集语义")
	}
	// 客户端组：ui 输出 runtime 函数名 ask_user；其它组静态元数据无伪造 schema。
	browser := all.Groups[3]
	var uiTool, browserTool *inspectTool
	for i := range browser.Tools {
		switch browser.Tools[i].ServerName {
		case "ui":
			uiTool = &browser.Tools[i]
		case "browser":
			browserTool = &browser.Tools[i]
		}
	}
	if uiTool == nil || len(uiTool.Functions) != 1 || uiTool.Functions[0].Name != "ask_user" || uiTool.Name != "ui.ask_user" {
		t.Fatalf("ui 客户端条目 = %+v", uiTool)
	}
	if browserTool == nil || len(browserTool.Functions) != 0 || browserTool.Note == "" {
		t.Fatalf("browser 客户端条目 = %+v", browserTool)
	}
	// 过滤：按组
	onlyBK := decodeInspect(t, execWorkerRole(t, tl, "u1", "inspect_tools", map[string]interface{}{"groups": []string{"bookkeeping"}}))
	if len(onlyBK.Groups) != 1 || onlyBK.Groups[0].ID != "bookkeeping" {
		t.Fatalf("groups 过滤 = %+v", onlyBK)
	}
	// 过滤：按工具
	onlyDoc := decodeInspect(t, execWorkerRole(t, tl, "u1", "inspect_tools", map[string]interface{}{"tools": []string{"document"}}))
	if len(onlyDoc.Groups) != 1 || onlyDoc.Groups[0].ID != "content" {
		t.Fatalf("tools 过滤 groups = %+v", onlyDoc.Groups)
	}
	foundDoc := false
	for _, g := range onlyDoc.Groups {
		for _, tool := range g.Tools {
			if tool.Name == "document" {
				foundDoc = true
			} else {
				t.Errorf("tools 过滤应只剩 document: %+v", tool.Name)
			}
		}
	}
	if !foundDoc {
		t.Fatal("tools 过滤缺少 document")
	}
	// 交集：groups+工具的共有组内只剩指定工具
	inter := decodeInspect(t, execWorkerRole(t, tl, "u1", "inspect_tools", map[string]interface{}{
		"groups": []string{"bookkeeping", "content"}, "tools": []string{"document", "bookkeeping"},
	}))
	if len(inter.Groups) != 2 {
		t.Fatalf("交集 groups = %+v", inter.Groups)
	}
	for _, g := range inter.Groups {
		if len(g.Tools) != 1 {
			t.Fatalf("交集应每组只剩 1 个工具: %+v", g.Tools)
		}
	}
	// detail=full 带完整描述与参数 schema
	full := decodeInspect(t, execWorkerRole(t, tl, "u1", "inspect_tools", map[string]interface{}{
		"groups": []string{"bookkeeping"}, "detail": "full",
	}))
	if full.Groups[0].Tools[0].Functions[0].Parameters == nil {
		t.Fatal("full 应返回 parameters")
	}
	// 错误路径
	for _, tc := range []struct {
		args map[string]interface{}
		want string
	}{
		{map[string]interface{}{"detail": "huge"}, "detail"},
		{map[string]interface{}{"groups": []string{"nope"}}, "未知工具组"},
		{map[string]interface{}{"tools": []string{"nope"}}, "未知工具"},
		{map[string]interface{}{"tools": []string{""}}, "不能为空"},
	} {
		res := execWorkerRole(t, tl, "u1", "inspect_tools", tc.args)
		if res.Success || !strings.Contains(res.Error, tc.want) {
			t.Errorf("args=%v 应报错含 %q: %+v", tc.args, tc.want, res)
		}
	}
	// 工具过滤匹配客户端 server_name
	uiFiltered := decodeInspect(t, execWorkerRole(t, tl, "u1", "inspect_tools", map[string]interface{}{"tools": []string{"ui"}}))
	if len(uiFiltered.Groups) != 1 || len(uiFiltered.Groups[0].Tools) != 1 || uiFiltered.Groups[0].Tools[0].ServerName != "ui" {
		t.Fatalf("按客户端 server_name 过滤失败: %+v", uiFiltered)
	}
}

func TestWorkerRoleTool_InspectSummarySizeAndProjection(t *testing.T) {
	reg := newRoleTestRegistry()
	tl := NewWorkerRoleTool(service.NewWorkerRoleRepo(newWorkerRoleTestDB(t)), reg, 40, 1800)
	res := execWorkerRole(t, tl, "u1", "inspect_tools", nil)
	if !res.Success {
		t.Fatalf("inspect: %s", res.Error)
	}
	if n := len(res.Data); n > 8*1024 {
		t.Fatalf("summary 体积 %d bytes 超过 8KB", n)
	}
	// 投影：真实 registry + projector(阈值调小触发原文外置)
	store := newFakeRawStore()
	reg.SetProjector(NewProjector(store, 500))
	reg.Register(NewLoggingWrapper(tl, log.New(bytes.NewBuffer(nil), "", 0)))
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "conv-1"}
	proj := reg.ExecuteByName(ec, "worker_role", "inspect_tools", json.RawMessage(`{"detail":"full"}`))
	if !proj.Success {
		t.Fatalf("full inspect: %s", proj.Error)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(proj.Data, &m); err != nil {
		t.Fatal(err)
	}
	if m["raw_id"] == nil || m["truncated"] != true {
		t.Fatalf("full 超阈值应投影为 raw_id 指针: %s", string(proj.Data))
	}
}

func TestWorkerGroupBookkeepingAndWhitelistFailClosed(t *testing.T) {
	// 组元数据 / 白名单常量
	if !strings.Contains(WorkerGroupMetas[WorkerGroupBookkeeping].Label, "只读") {
		t.Fatalf("bookkeeping label = %q", WorkerGroupMetas[WorkerGroupBookkeeping].Label)
	}
	wl := WorkerGroupMetas[WorkerGroupBookkeeping].ServerFuncWhitelist["bookkeeping"]
	want := []string{"query_bills", "get_bill_by_id", "get_monthly_stats", "get_category_stats", "get_category_options", "get_owner_options", "push_card"}
	if len(wl) != len(want) {
		t.Fatalf("bookkeeping whitelist = %v", wl)
	}
	for i := range want {
		if wl[i] != want[i] {
			t.Fatalf("whitelist order = %v want %v", wl, want)
		}
	}
	reg := newRoleTestRegistry()
	if got := WorkerGroupServerFuncWhitelist(reg, []string{"bookkeeping"}, "bookkeeping"); len(got) != len(want) {
		t.Fatalf("WorkerGroupServerFuncWhitelist = %v", got)
	}
	if got := WorkerGroupServerFuncWhitelist(reg, []string{"content"}, "document"); got != nil {
		t.Fatalf("无白名单组应返回 nil: %v", got)
	}
	if got := WorkerGroupServerFuncWhitelist(reg, []string{"bookkeeping", "retrieval"}, "unified_search"); got != nil {
		t.Fatalf("bookkeeping 不应误杀其他组工具 unified_search: %#v", got)
	}
	if got := WorkerGroupServerFuncWhitelist(reg, []string{"bookkeeping", "retrieval"}, "bookkeeping"); len(got) != len(want) {
		t.Fatalf("组合组 bookkeeping 白名单 = %v", got)
	}
	// 真实 BookkeepingTool Catalog / ShortDesc / 写函数仍存在（主循环全量）
	bk := &BookkeepingTool{}
	entry, visible := bk.Catalog()
	if !visible || !sliceHas(entry.Groups, WorkerGroupBookkeeping) {
		t.Fatalf("Bookkeeping Catalog = %+v", entry)
	}
	if !strings.Contains(entry.ShortDesc, "只读") || !strings.Contains(entry.ShortDesc, "仅主循环") {
		t.Fatalf("Bookkeeping ShortDesc = %q", entry.ShortDesc)
	}
	if !strings.Contains(entry.ShortDesc, "只读") || strings.Contains(entry.ShortDesc, "加/改") {
		t.Fatalf("ShortDesc 不应把 worker 宣传成可写: %q", entry.ShortDesc)
	}
	allFn := make(map[string]bool)
	for _, f := range bk.Functions() {
		allFn[f.Name] = true
	}
	for _, wantFn := range []string{"create_bill", "update_bill", "batch_update_bills", "cancel_bill", "query_bills", "push_card"} {
		if !allFn[wantFn] {
			t.Errorf("主循环 bookkeeping 应仍含 %s", wantFn)
		}
	}
	// fail-closed 校验：用 stub 构造注册表
	stub := func(name string, fns []string, ro map[string]bool) *governanceStubTool {
		return &governanceStubTool{
			name: name, fns: stubSchema(fns...), ro: ro,
			catalog: &CatalogEntry{ShortDesc: "x", Funcs: fns[:1], Groups: []string{WorkerGroupBookkeeping}},
		}
	}
	goodTools := func() map[string]Tool {
		return map[string]Tool{
			"bookkeeping": stub("bookkeeping", []string{"query_bills", "create_bill"}, map[string]bool{"query_bills": true}),
		}
	}
	goodMeta := func() map[string]WorkerGroupMeta {
		m := cloneWorkerGroupMetas()
		m[WorkerGroupBookkeeping] = WorkerGroupMeta{
			ID: WorkerGroupBookkeeping, Label: "bookkeeping",
			ServerFuncWhitelist: map[string][]string{"bookkeeping": {"query_bills"}},
		}
		return m
	}
	if err := validateWorkerGroupServerWhitelists(goodTools(), WorkerGroupOrder, goodMeta()); err != nil {
		t.Fatalf("合法白名单应通过: %v", err)
	}
	badCases := []struct {
		name  string
		tools map[string]Tool
		meta  map[string]WorkerGroupMeta
		want  string
	}{
		{"缺 key", goodTools(), func() map[string]WorkerGroupMeta {
			m := goodMeta()
			meta := m[WorkerGroupBookkeeping]
			meta.ServerFuncWhitelist = map[string][]string{}
			m[WorkerGroupBookkeeping] = meta
			return m
		}(), "missing registered tool"},
		{"空数组", goodTools(), func() map[string]WorkerGroupMeta {
			m := goodMeta()
			meta := m[WorkerGroupBookkeeping]
			meta.ServerFuncWhitelist = map[string][]string{"bookkeeping": {}}
			m[WorkerGroupBookkeeping] = meta
			return m
		}(), "empty"},
		{"函数不存在", goodTools(), func() map[string]WorkerGroupMeta {
			m := goodMeta()
			meta := m[WorkerGroupBookkeeping]
			meta.ServerFuncWhitelist = map[string][]string{"bookkeeping": {"nope"}}
			m[WorkerGroupBookkeeping] = meta
			return m
		}(), "undefined function"},
		{"非只读函数", goodTools(), func() map[string]WorkerGroupMeta {
			m := goodMeta()
			meta := m[WorkerGroupBookkeeping]
			meta.ServerFuncWhitelist = map[string][]string{"bookkeeping": {"create_bill"}}
			m[WorkerGroupBookkeeping] = meta
			return m
		}(), "must be read-only"},
		{"工具不属于组", map[string]Tool{
			"document": &governanceStubTool{name: "document", fns: stubSchema("get_document"), ro: map[string]bool{"get_document": true}, catalog: &CatalogEntry{ShortDesc: "x", Funcs: []string{"get_document"}, Groups: []string{WorkerGroupContent}}},
		}, func() map[string]WorkerGroupMeta {
			m := goodMeta()
			meta := m[WorkerGroupBookkeeping]
			meta.ServerFuncWhitelist = map[string][]string{"document": {"get_document"}}
			m[WorkerGroupBookkeeping] = meta
			return m
		}(), "does not belong"},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateWorkerGroupServerWhitelists(tc.tools, WorkerGroupOrder, tc.meta)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("want error %q, got %v", tc.want, err)
			}
		})
	}
	// 未注册的可选工具跳过（不 panic）
	optionalTools := goodTools()
	delete(optionalTools, "bookkeeping")
	if err := validateWorkerGroupServerWhitelists(optionalTools, WorkerGroupOrder, goodMeta()); err != nil {
		t.Fatalf("bookkeeping 未注册时白名单应跳过: %v", err)
	}
	// 结构校验拒绝空条目
	badStruct := goodMeta()
	meta := badStruct[WorkerGroupBookkeeping]
	meta.ServerFuncWhitelist = map[string][]string{"bookkeeping": {}}
	badStruct[WorkerGroupBookkeeping] = meta
	if err := validateWorkerGroupMetas(WorkerGroupOrder, badStruct); err == nil || !strings.Contains(err.Error(), "empty") {
		t.Fatalf("空白名单应结构报错: %v", err)
	}
	// 继承上一段 reg 目录输出：注册真实 bookkeeping 后出现只读组
	cat := reg.WorkerCapabilityCatalog()
	if !strings.Contains(cat, "#### bookkeeping（只读账单查询与统计）") {
		t.Fatalf("目录缺少 bookkeeping 组:\n%s", cat)
	}
	if !strings.Contains(cat, "- bookkeeping：只读账单查询与统计") {
		t.Fatalf("bookkeeping 行应带只读说明:\n%s", cat)
	}
	for _, banned := range []string{"create_bill", "update_bill", "cancel_bill"} {
		if strings.Contains(cat, banned) {
			t.Fatalf("目录泄露写函数 %s", banned)
		}
	}
}

func sliceHas(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}

func TestWorkerRoleTool_InspectAutoSyncWithToolMetadata(t *testing.T) {
	tl, _, reg, _ := newWorkerRoleTestTool(t)
	first := decodeInspect(t, execWorkerRole(t, tl, "u1", "inspect_tools", map[string]interface{}{"groups": []string{"content"}}))
	found := false
	for _, g := range first.Groups {
		for _, tool := range g.Tools {
			if tool.Name == "document" {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("初始 inspect 应含 document")
	}
	// 注册新工具 + 改 ShortDesc 后 inspect 自动同步（无第二份手写名单）
	reg.Register(&governanceStubTool{
		name: "new_tool", fns: stubSchema("fn_a"),
		ro:      map[string]bool{"fn_a": true},
		catalog: &CatalogEntry{ShortDesc: "新能力描述", Funcs: []string{"fn_a"}, Groups: []string{WorkerGroupContent}},
	})
	got := decodeInspect(t, execWorkerRole(t, tl, "u1", "inspect_tools", map[string]interface{}{"tools": []string{"new_tool"}}))
	if len(got.Groups) != 1 || len(got.Groups[0].Tools) != 1 || got.Groups[0].Tools[0].ShortDesc != "新能力描述" {
		t.Fatalf("inspect 未自动同步新工具: %+v", got)
	}
	for _, fn := range got.Groups[0].Tools[0].Functions {
		if fn.Name != "fn_a" || !fn.ReadOnly {
			t.Fatalf("新工具函数元数据不符: %+v", fn)
		}
	}
	// 写账单函数在任何 detail/filter 下永不出现
	full := execWorkerRole(t, tl, "u1", "inspect_tools", map[string]interface{}{"detail": "full"})
	for _, banned := range []string{"create_bill", "update_bill", "batch_update_bills", "cancel_bill"} {
		if strings.Contains(string(full.Data), banned) {
			t.Fatalf("inspect_tools 不应出现写账单函数 %s", banned)
		}
	}
}

func TestWorkerGroupMetasCloneAndBadWhitelistShapes(t *testing.T) {
	metas := cloneWorkerGroupMetas()
	meta := metas[WorkerGroupBookkeeping]
	meta.ServerFuncWhitelist["bookkeeping"] = nil
	metas[WorkerGroupBookkeeping] = meta
	if err := validateWorkerGroupMetas(WorkerGroupOrder, metas); err == nil {
		t.Fatal("空函数名数组应报错")
	}
	metas = cloneWorkerGroupMetas()
	meta = metas[WorkerGroupBookkeeping]
	meta.ServerFuncWhitelist = map[string][]string{"bookkeeping": {"query_bills", "query_bills"}}
	metas[WorkerGroupBookkeeping] = meta
	if err := validateWorkerGroupMetas(WorkerGroupOrder, metas); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Fatalf("重复函数应报错: %v", err)
	}
	metas = cloneWorkerGroupMetas()
	meta = metas[WorkerGroupBookkeeping]
	meta.ServerFuncWhitelist = map[string][]string{"": {"query_bills"}}
	metas[WorkerGroupBookkeeping] = meta
	if err := validateWorkerGroupMetas(WorkerGroupOrder, metas); err == nil || !strings.Contains(err.Error(), "empty tool name") {
		t.Fatalf("空工具名应报错: %v", err)
	}
}

func TestWorkerRoleTool_ErrorBranchesAndDefaults(t *testing.T) {
	// 构造默认 limits 回退
	tlDefault := NewWorkerRoleTool(nil, nil, 0, 0)
	if tlDefault.maxIterLimit != 40 || tlDefault.timeoutLimit != 1800 {
		t.Fatalf("limits fallback = %d/%d", tlDefault.maxIterLimit, tlDefault.timeoutLimit)
	}
	if tlDefault.Description() == "" {
		t.Fatal("Description 不应为空")
	}
	if res := tlDefault.Execute(nil, "list_roles", nil); res.Success || !strings.Contains(res.Error, "上下文") {
		t.Fatalf("nil ec 应报错: %+v", res)
	}
	tl, _, _, db := newWorkerRoleTestTool(t)
	if res := execWorkerRole(t, tl, "u1", "bogus_fn", nil); res.Success || !strings.Contains(res.Error, "未知函数") {
		t.Fatalf("未知函数应报错: %+v", res)
	}
	// decodeArgs 错误 / 名字非法
	if res := tl.Execute(&ExecuteContext{UserID: "u1"}, "get_role", json.RawMessage(`{"bogus":1}`)); res.Success || !strings.Contains(res.Error, "unknown field") {
		t.Fatalf("get_role 未知字段应报错: %+v", res)
	}
	if res := tl.Execute(&ExecuteContext{UserID: "u1"}, "get_role", json.RawMessage(`{"name":"a b"}`)); res.Success || !strings.Contains(res.Error, "空白") {
		t.Fatalf("get_role 非法 name 应报错: %+v", res)
	}
	if res := tl.Execute(&ExecuteContext{UserID: "u1"}, "update_role", json.RawMessage(`{bad`)); res.Success {
		t.Fatal("update_role 非法 JSON 应报错")
	}
	if res := tl.Execute(&ExecuteContext{UserID: "u1"}, "create_role", json.RawMessage(`{bad`)); res.Success {
		t.Fatal("create_role 非法 JSON 应报错")
	}
	if res := execWorkerRole(t, tl, "u1", "delete_role", map[string]interface{}{"name": "a b"}); res.Success || !strings.Contains(res.Error, "空白") {
		t.Fatalf("delete_role 非法 name 应报错: %+v", res)
	}
	// 删除不存在 / roleNotFoundError 列表查询失败降级
	roleResultView(t, execWorkerRole(t, tl, "u1", "create_role", map[string]interface{}{"name": "r1", "description": "d", "playbook": "p", "groups": []string{"content"}}))
	if res := execWorkerRole(t, tl, "u1", "update_role", map[string]interface{}{"name": "nope", "description": "x"}); res.Success || !strings.Contains(res.Error, "不存在") || !strings.Contains(res.Error, "r1") {
		t.Fatalf("update 不存在应列可用角色: %+v", res)
	}
	// update 校验分支
	badUpdates := []map[string]interface{}{
		{"name": "r1", "description": "a\nb"},
		{"name": "r1", "playbook": " "},
		{"name": "r1", "reasoning_effort": "ultra"},
		{"name": "r1", "whitelist": map[string]interface{}{"document": []string{"nope"}}},
		{"name": "r1", "max_iterations": 99},
	}
	for _, args := range badUpdates {
		if res := execWorkerRole(t, tl, "u1", "update_role", args); res.Success {
			t.Fatalf("update 非法 %v 应报错", args)
		}
	}
	// 存量坏 JSON 角色：get/list/update 均返回明确错误
	bad := &model.WorkerRole{ID: "bad1", UserID: "u1", Name: "broken", Description: "d", Playbook: "p", GroupsJSON: "{bad", WhitelistJSON: "{}", ReasoningEffort: "low", Enabled: true}
	if err := db.Create(bad).Error; err != nil {
		t.Fatal(err)
	}
	if res := execWorkerRole(t, tl, "u1", "get_role", map[string]interface{}{"name": "broken"}); res.Success || !strings.Contains(res.Error, "解析失败") {
		t.Fatalf("坏 groups_json get 应报错: %+v", res)
	}
	if res := execWorkerRole(t, tl, "u1", "list_roles", nil); res.Success || !strings.Contains(res.Error, "解析失败") {
		t.Fatalf("坏 groups_json list 应报错: %+v", res)
	}
	if res := execWorkerRole(t, tl, "u1", "update_role", map[string]interface{}{"name": "broken", "description": "x"}); res.Success || !strings.Contains(res.Error, "解析失败") {
		t.Fatalf("坏 groups_json update 应报错: %+v", res)
	}
	// whitelist 坏 JSON
	if err := db.Model(&model.WorkerRole{}).Where("id = ?", "bad1").Updates(map[string]any{"groups_json": `["content"]`, "whitelist_json": "[]"}).Error; err != nil {
		t.Fatal(err)
	}
	if res := execWorkerRole(t, tl, "u1", "get_role", map[string]interface{}{"name": "broken"}); res.Success || !strings.Contains(res.Error, "解析失败") {
		t.Fatalf("坏 whitelist_json get 应报错: %+v", res)
	}
	if res := execWorkerRole(t, tl, "u1", "update_role", map[string]interface{}{"name": "broken", "description": "x"}); res.Success || !strings.Contains(res.Error, "解析失败") {
		t.Fatalf("坏 whitelist_json update 应报错: %+v", res)
	}
	// 用 gorm callback 注入各操作错误，覆盖 repo error 分支
	boom := errors.New("boom")
	failOp := map[string]bool{}
	addCB := func(name string, cb interface {
		Before(string) interface {
			Register(string, func(*gorm.DB)) error
		}
	}, before string, key string) {
		_ = name
		_ = cb
		_ = before
		_ = key
	}
	_ = addCB
	if err := db.Callback().Query().Before("gorm:query").Register("test:fail_query", func(tx *gorm.DB) {
		if failOp["query"] {
			_ = tx.AddError(boom)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Callback().Create().Before("gorm:create").Register("test:fail_create", func(tx *gorm.DB) {
		if failOp["create"] {
			_ = tx.AddError(boom)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Callback().Update().Before("gorm:update").Register("test:fail_update", func(tx *gorm.DB) {
		if failOp["update"] {
			_ = tx.AddError(boom)
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.Callback().Delete().Before("gorm:delete").Register("test:fail_delete", func(tx *gorm.DB) {
		if failOp["delete"] {
			_ = tx.AddError(boom)
		}
	}); err != nil {
		t.Fatal(err)
	}
	failOp["query"] = true
	if res := execWorkerRole(t, tl, "u1", "list_roles", nil); res.Success || !strings.Contains(res.Error, "boom") {
		t.Fatalf("list repo error 应返回: %+v", res)
	}
	if res := execWorkerRole(t, tl, "u1", "get_role", map[string]interface{}{"name": "r1"}); res.Success || !strings.Contains(res.Error, "boom") {
		t.Fatalf("get repo error 应返回: %+v", res)
	}
	if res := execWorkerRole(t, tl, "u1", "create_role", map[string]interface{}{"name": "r2", "description": "d", "playbook": "p", "groups": []string{"content"}}); res.Success || !strings.Contains(res.Error, "boom") {
		t.Fatalf("create FindByName repo error 应返回: %+v", res)
	}
	if res := execWorkerRole(t, tl, "u1", "update_role", map[string]interface{}{"name": "r1", "description": "x"}); res.Success || !strings.Contains(res.Error, "boom") {
		t.Fatalf("update FindByName repo error 应返回: %+v", res)
	}
	if res := execWorkerRole(t, tl, "u1", "delete_role", map[string]interface{}{"name": "r1"}); res.Success || !strings.Contains(res.Error, "boom") {
		t.Fatalf("delete FindByName repo error 应返回: %+v", res)
	}
	// 查询失败时角色不存在路径也返回 repo 错误
	if res := execWorkerRole(t, tl, "u1", "get_role", map[string]interface{}{"name": "missing"}); res.Success || !strings.Contains(res.Error, "boom") {
		t.Fatalf("查询失败 get 应返回 repo 错误: %+v", res)
	}
	failOp["query"] = false
	failOp["create"] = true
	if res := execWorkerRole(t, tl, "u1", "create_role", map[string]interface{}{"name": "r2", "description": "d", "playbook": "p", "groups": []string{"content"}}); res.Success || !strings.Contains(res.Error, "boom") {
		t.Fatalf("create repo error 应返回: %+v", res)
	}
	failOp["create"] = false
	failOp["update"] = true
	if res := execWorkerRole(t, tl, "u1", "update_role", map[string]interface{}{"name": "r1", "description": "x"}); res.Success || !strings.Contains(res.Error, "boom") {
		t.Fatalf("update repo error 应返回: %+v", res)
	}
	failOp["update"] = false
	failOp["delete"] = true
	if res := execWorkerRole(t, tl, "u1", "delete_role", map[string]interface{}{"name": "r1"}); res.Success || !strings.Contains(res.Error, "boom") {
		t.Fatalf("delete repo error 应返回: %+v", res)
	}
}

func TestWorkerGroupServerFuncWhitelistEdges(t *testing.T) {
	// 临时注入带组白名单的测试组验证交集/缺 key/disjoint/跨组跳过（测试结束恢复全局表）
	orig := WorkerGroupMetas
	metas := cloneWorkerGroupMetas()
	metas["ta"] = WorkerGroupMeta{ID: "ta", Label: "ta", ServerFuncWhitelist: map[string][]string{"x": {"a", "b"}}}
	metas["tb"] = WorkerGroupMeta{ID: "tb", Label: "tb", ServerFuncWhitelist: map[string][]string{"x": {"b", "c"}}}
	metas["tc"] = WorkerGroupMeta{ID: "tc", Label: "tc", ServerFuncWhitelist: map[string][]string{"x": {"z"}}}
	metas["plain"] = WorkerGroupMeta{ID: "plain", Label: "plain"}
	WorkerGroupMetas = metas
	defer func() { WorkerGroupMetas = orig }()
	reg := NewRegistry()
	stub := func(name string, groups []string) *governanceStubTool {
		return &governanceStubTool{
			name: name, fns: stubSchema("f"), ro: map[string]bool{"f": true},
			catalog: &CatalogEntry{ShortDesc: "x", Funcs: []string{"f"}, Groups: groups},
		}
	}
	reg.Register(stub("x", []string{"ta", "tb", "tc"}))
	reg.Register(stub("y", []string{"ta"}))
	reg.Register(stub("plain_tool", []string{"plain"}))
	if got := WorkerGroupServerFuncWhitelist(reg, []string{"ta", "tb"}, "x"); len(got) != 1 || got[0] != "b" {
		t.Fatalf("多组白名单交集 = %v, want [b]", got)
	}
	if got := WorkerGroupServerFuncWhitelist(reg, []string{"ta", "tb"}, "y"); got == nil || len(got) != 0 {
		t.Fatalf("组内工具缺 key 应 fail-closed 返回空（非 nil）: %#v", got)
	}
	// 不相交 → 空切片（非 nil）
	if got := WorkerGroupServerFuncWhitelist(reg, []string{"ta", "tc"}, "x"); got == nil || len(got) != 0 {
		t.Fatalf("不相交交集应返回空切片: %#v", got)
	}
	// 白名单组 + 无白名单组：无白名单组的工具不受限制
	if got := WorkerGroupServerFuncWhitelist(reg, []string{"ta", "plain"}, "plain_tool"); got != nil {
		t.Fatalf("无白名单组工具不应被误杀: %#v", got)
	}
	if got := WorkerGroupServerFuncWhitelist(reg, []string{"unknown"}, "x"); got != nil {
		t.Fatalf("未知组应返回 nil: %#v", got)
	}
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("nil registry should panic (wiring bug)")
			}
		}()
		WorkerGroupServerFuncWhitelist(nil, []string{"ta"}, "x")
	}()
}

func TestValidateRoleTooling_BookkeepingWithOtherGroups(t *testing.T) {
	reg := newRoleTestRegistry()
	groups, wl, err := ValidateRoleTooling(reg, []string{"bookkeeping", "retrieval"}, map[string][]string{"unified_search": {"keyword_search"}})
	if err != nil {
		t.Fatalf("bookkeeping+retrieval 白名单应通过: %v", err)
	}
	if len(groups) != 2 || groups[0] != WorkerGroupRetrieval || groups[1] != WorkerGroupBookkeeping {
		t.Fatalf("规范化 groups = %v", groups)
	}
	if len(wl["unified_search"]) != 1 || wl["unified_search"][0] != "keyword_search" {
		t.Fatalf("unified_search whitelist = %v", wl["unified_search"])
	}
}

func TestValidateRoleToolingEdges(t *testing.T) {
	reg := newRoleTestRegistry()
	if _, _, err := ValidateRoleTooling(reg, nil, nil); err == nil {
		t.Fatal("空 groups 应报错")
	}
	if _, _, err := ValidateRoleTooling(reg, []string{"content"}, map[string][]string{"": {"x"}}); err == nil || !strings.Contains(err.Error(), "key") {
		t.Fatalf("空 whitelist key 应报错: %v", err)
	}
	if _, _, err := ValidateRoleTooling(reg, []string{"content"}, map[string][]string{"document": {""}}); err == nil || !strings.Contains(err.Error(), "空函数名") {
		t.Fatalf("空函数名应报错: %v", err)
	}
	if _, _, err := ValidateRoleTooling(reg, []string{"content"}, map[string][]string{"document": {"get_document", "get_document"}}); err != nil {
		t.Fatalf("重复函数应去重成功: %v", err)
	} else if got := mustRoleWL(t, reg, []string{"content"}, map[string][]string{"document": {"get_document", "get_document"}}); len(got["document"]) != 1 {
		t.Fatalf("重复函数未去重: %v", got)
	}
	if _, _, err := ValidateRoleTooling(reg, []string{"content"}, map[string][]string{"bookkeeping": {"query_bills"}}); err == nil || !strings.Contains(err.Error(), "既不是") {
		t.Fatalf("组外 key 应报错: %v", err)
	}
	if _, _, err := ValidateRoleTooling(reg, []string{"bookkeeping"}, nil); err != nil {
		t.Fatalf("bookkeeping 正常应通过: %v", err)
	}
	// 组下无注册工具 → 配置过期
	emptyReg := NewRegistry()
	if _, _, err := ValidateRoleTooling(emptyReg, []string{"bookkeeping"}, nil); err == nil || !strings.Contains(err.Error(), "没有已注册") {
		t.Fatalf("空组应报错: %v", err)
	}
	defer func() {
		if r := recover(); r == nil {
			t.Fatal("nil registry 应 panic")
		}
	}()
	_, _, _ = ValidateRoleTooling(nil, []string{"content"}, nil)
}

func mustRoleWL(t *testing.T, reg *Registry, groups []string, wl map[string][]string) map[string][]string {
	t.Helper()
	_, out, err := ValidateRoleTooling(reg, groups, wl)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestTaskTool_ZeroLimitsFallback(t *testing.T) {
	tl := NewTaskTool(nil, 0, 0, 0, 0)
	if tl.maxIterationsLimit != 40 || tl.timeoutSecondsLimit != 1800 {
		t.Fatalf("limits fallback = %d/%d", tl.maxIterationsLimit, tl.timeoutSecondsLimit)
	}
	if !strings.Contains(tl.Description(), "最多执行 19 轮工具调用") || !strings.Contains(tl.Description(), "总时长约 600 秒") {
		t.Fatalf("budget display fallback = %s", tl.Description())
	}
}
