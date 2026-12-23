package model

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestNormalizeWorkerRoleNameDescriptionPlaybook(t *testing.T) {
	if got, err := NormalizeWorkerRoleName("  role_1  "); err != nil || got != "role_1" {
		t.Fatalf("trim name = %q err=%v", got, err)
	}
	for _, bad := range []string{"", "   ", "a b", "a\tb", "a\nb", "a\rb", "a\x01b", strings.Repeat("a", 51)} {
		if _, err := NormalizeWorkerRoleName(bad); err == nil {
			t.Errorf("name %q 应报错", bad)
		}
	}
	if got, err := NormalizeWorkerRoleDescription(" 单行描述 "); err != nil || got != "单行描述" {
		t.Fatalf("description trim = %q err=%v", got, err)
	}
	for _, bad := range []string{"", "  ", "a\nb", "a\rb", "a\tb", "a\x7fb", strings.Repeat("字", 201)} {
		if _, err := NormalizeWorkerRoleDescription(bad); err == nil {
			t.Errorf("description %q 应报错", bad)
		}
	}
	if got, err := NormalizeWorkerRolePlaybook("  pb "); err != nil || got != "pb" {
		t.Fatalf("playbook trim = %q err=%v", got, err)
	}
	for _, bad := range []string{"", "  ", strings.Repeat("字", 4001)} {
		if _, err := NormalizeWorkerRolePlaybook(bad); err == nil {
			t.Errorf("playbook 长度 %d 应报错", len([]rune(bad)))
		}
	}
}

func TestNormalizeWorkerRoleGroupsEffortBudget(t *testing.T) {
	got, err := NormalizeWorkerRoleGroups([]string{"bookkeeping", "content", "content", "retrieval"})
	if err != nil || strings.Join(got, ",") != "content,retrieval,bookkeeping" {
		t.Fatalf("groups normalize = %v err=%v", got, err)
	}
	for _, bad := range [][]string{nil, {}, {" "}, {"bogus"}, {"content", "content", "bogus"}} {
		if _, err := NormalizeWorkerRoleGroups(bad); err == nil {
			t.Errorf("groups %v 应报错", bad)
		}
	}
	if e, err := NormalizeWorkerRoleEffort(""); err != nil || e != "low" {
		t.Fatalf("empty effort = %q err=%v", e, err)
	}
	if e, err := NormalizeWorkerRoleEffort(" HIGH "); err != nil || e != "high" {
		t.Fatalf("effort lower = %q err=%v", e, err)
	}
	if _, err := NormalizeWorkerRoleEffort("ultra"); err == nil {
		t.Error("非法 effort 应报错")
	}
	if err := ValidateWorkerRoleBudget(0, 0, 40, 1800); err != nil {
		t.Fatalf("0 预算应合法: %v", err)
	}
	if err := ValidateWorkerRoleBudget(2, 30, 40, 1800); err != nil {
		t.Fatalf("下界应合法: %v", err)
	}
	if err := ValidateWorkerRoleBudget(40, 1800, 40, 1800); err != nil {
		t.Fatalf("上界应合法: %v", err)
	}
	for _, b := range [][2]int{{-1, 0}, {1, 0}, {41, 0}, {0, -1}, {0, 29}, {0, 1801}} {
		if err := ValidateWorkerRoleBudget(b[0], b[1], 40, 1800); err == nil {
			t.Errorf("预算 %v 应报错", b)
		}
	}
	// 默认上限（<=0 传参回退 40/1800）
	if err := ValidateWorkerRoleBudget(40, 1800, 0, 0); err != nil {
		t.Fatalf("默认上限回退失败: %v", err)
	}
	if err := ValidateWorkerRoleBudget(41, 0, 0, 0); err == nil {
		t.Error("默认上限 40 应拒绝 41")
	}
}

func TestWorkerRoleWhitelistParseAndMarshal(t *testing.T) {
	wl, err := ParseWorkerRoleWhitelistJSON(`{"bookkeeping":["query_bills","query_bills"],"fs":[]}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(wl["bookkeeping"]) != 1 || wl["bookkeeping"][0] != "query_bills" {
		t.Fatalf("dedupe = %#v", wl)
	}
	if wl["fs"] == nil || len(wl["fs"]) != 0 {
		t.Fatalf("per-key [] 应保留为空非 nil: %#v", wl["fs"])
	}
	if wl2, err := ParseWorkerRoleWhitelistJSON(""); err != nil || len(wl2) != 0 {
		t.Fatalf("空串应返回空 map: %#v err=%v", wl2, err)
	}
	raw := MarshalWorkerRoleWhitelist(wl)
	if raw != `{"bookkeeping":["query_bills"],"fs":[]}` {
		t.Fatalf("marshal = %s", raw)
	}
	if MarshalWorkerRoleWhitelist(nil) != "{}" || MarshalWorkerRoleWhitelist(map[string][]string{}) != "{}" {
		t.Fatal("空 map 应 marshal 为 {}")
	}
	if MarshalWorkerRoleWhitelist(map[string][]string{"x": nil}) != `{"x":[]}` {
		t.Fatal("nil 值应 marshal 为 []")
	}
	for _, bad := range []string{
		"null", "[]", `"x"`, "3", `{"bookkeeping":"x"}`, `{"bookkeeping":null}`,
		`{"bookkeeping":[""]}`, `{"bookkeeping":["*"]}`, `{"bookkeeping":[1]}`, `{"":[]}`, `{bad`,
	} {
		if _, err := ParseWorkerRoleWhitelistJSON(bad); err == nil {
			t.Errorf("whitelist %s 应报错", bad)
		}
	}
	if _, err := DecodeWorkerRoleWhitelistRaw(nil); err != nil {
		t.Fatalf("空 RawMessage 应视为空 map: %v", err)
	}
	if _, err := DecodeWorkerRoleWhitelistRaw(json.RawMessage(`null`)); err == nil {
		t.Error("显式 null 应报错")
	}
}

func TestWorkerRoleJSONHelpersAndBuiltinSpecs(t *testing.T) {
	role := &WorkerRole{Name: "r"}
	if groups, err := role.RoleGroups(); err != nil || groups != nil {
		t.Fatalf("空 GroupsJSON = %v err=%v", groups, err)
	}
	if wl, err := role.RoleWhitelist(); err != nil || len(wl) != 0 {
		t.Fatalf("空 WhitelistJSON = %v err=%v", wl, err)
	}
	role.GroupsJSON = "{bad"
	if _, err := role.RoleGroups(); err == nil {
		t.Error("坏 groups_json 应报错")
	}
	role.WhitelistJSON = "[]"
	if _, err := role.RoleWhitelist(); err == nil {
		t.Error("坏 whitelist_json 应报错")
	}
	role.SetRoleConfig([]string{"bookkeeping"}, map[string][]string{"bookkeeping": []string{}})
	if role.GroupsJSON != `["bookkeeping"]` || role.WhitelistJSON != `{"bookkeeping":[]}` {
		t.Fatalf("SetRoleConfig = %s / %s", role.GroupsJSON, role.WhitelistJSON)
	}
	// 内置角色 4 个且字段合法/名称固定
	specs := BuiltinWorkerRoles()
	if len(specs) != 4 {
		t.Fatalf("内置角色数 = %d", len(specs))
	}
	wantNames := []string{"researcher", "ledger_keeper", "doc_builder", "bookkeeping_review"}
	for i, spec := range specs {
		if spec.Name != wantNames[i] {
			t.Errorf("内置角色[%d] = %q want %q", i, spec.Name, wantNames[i])
		}
		if _, err := NormalizeWorkerRoleName(spec.Name); err != nil {
			t.Errorf("%s name invalid: %v", spec.Name, err)
		}
		if _, err := NormalizeWorkerRoleDescription(spec.Description); err != nil {
			t.Errorf("%s description invalid: %v", spec.Name, err)
		}
		if _, err := NormalizeWorkerRolePlaybook(spec.Playbook); err != nil {
			t.Errorf("%s playbook invalid: %v", spec.Name, err)
		}
		if _, err := NormalizeWorkerRoleGroups(spec.Groups); err != nil {
			t.Errorf("%s groups invalid: %v", spec.Name, err)
		}
		if _, err := NormalizeWorkerRoleEffort(spec.ReasoningEffort); err != nil || spec.ReasoningEffort != "low" {
			t.Errorf("%s effort = %q err=%v", spec.Name, spec.ReasoningEffort, err)
		}
	}
	// bookkeeping_review 必须含只读组 + retrieval；researcher 含 browser
	byName := map[string]BuiltinWorkerRoleSpec{}
	for _, s := range specs {
		byName[s.Name] = s
	}
	normGroups := func(name string) string {
		g, err := NormalizeWorkerRoleGroups(byName[name].Groups)
		if err != nil {
			t.Fatalf("%s groups invalid: %v", name, err)
		}
		return strings.Join(g, ",")
	}
	if got := normGroups("bookkeeping_review"); got != "retrieval,bookkeeping" {
		t.Fatalf("bookkeeping_review groups = %s", got)
	}
	if got := normGroups("researcher"); got != "content,retrieval,browser" {
		t.Fatalf("researcher groups = %s", got)
	}
	if got := normGroups("ledger_keeper"); got != "content,retrieval,files" {
		t.Fatalf("ledger_keeper groups = %s", got)
	}
	if got := normGroups("doc_builder"); got != "content" {
		t.Fatalf("doc_builder groups = %s", got)
	}
	if !strings.Contains(byName["bookkeeping_review"].Playbook, "只读") || !strings.Contains(byName["bookkeeping_review"].Playbook, "open_questions") {
		t.Fatal("bookkeeping_review playbook 应声明只读与 open_questions")
	}
}

func TestConversationExtraWorkerSnapshotJSONCompatibility(t *testing.T) {
	// 旧 JSON（无角色/预算字段）解析不报错且新字段为空
	var old ConversationExtra
	if err := json.Unmarshal([]byte(`{"used_tool_ids":["x"],"subagent_type":"worker","worker_tools":["content"]}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.WorkerRole != "" || old.WorkerRoleSnapshot != nil || old.WorkerBudget != nil {
		t.Fatalf("旧 JSON 新字段应零值: %+v", old)
	}
	// 新字段 marshal/读出往返一致
	in := ConversationExtra{
		SubAgentType: "worker",
		WorkerTools:  []string{"bookkeeping", "retrieval"},
		WorkerRole:   "reviewer",
		WorkerRoleSnapshot: &WorkerRoleSnapshot{
			Name: "reviewer", Playbook: "pb", Groups: []string{"bookkeeping"},
			Whitelist: map[string][]string{"bookkeeping": {"query_bills"}, "ui": {}}, ReasoningEffort: "high",
		},
		WorkerBudget: &WorkerBudget{MaxIterations: 8, TimeoutSeconds: 120},
	}
	b, err := json.Marshal(&in)
	if err != nil {
		t.Fatal(err)
	}
	var out ConversationExtra
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	if out.WorkerRole != "reviewer" || out.WorkerRoleSnapshot == nil || out.WorkerRoleSnapshot.Playbook != "pb" ||
		out.WorkerBudget == nil || out.WorkerBudget.MaxIterations != 8 || out.WorkerBudget.TimeoutSeconds != 120 {
		t.Fatalf("往返不一致: %+v", out)
	}
	if got := out.WorkerRoleSnapshot.Whitelist["ui"]; got == nil || len(got) != 0 {
		t.Fatalf("显式拒绝 [] 往返后应保留: %#v", out.WorkerRoleSnapshot.Whitelist)
	}
}
