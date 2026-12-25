package tool

import (
	"slices"
	"strings"
	"testing"
)

func TestTaskTool_SchemaRoleAndBudgetStatic(t *testing.T) {
	tl := NewTaskTool(nil, 20, 600, 40, 1800)
	fns := tl.Functions()
	if len(fns) != 1 || fns[0].Name != "run" {
		t.Fatalf("Functions = %+v", fns)
	}
	params := fns[0].Parameters
	props := params["properties"].(map[string]interface{})
	for _, key := range []string{"role", "max_iterations", "timeout_seconds", "tools", "task_id"} {
		if _, ok := props[key]; !ok {
			t.Errorf("properties 缺少 %s", key)
		}
	}
	req, ok := params["required"].([]interface{})
	if !ok || len(req) != 2 || req[0] != "description" || req[1] != "objective" {
		t.Fatalf("required 应为 [description, objective]（不含 tools）: %#v", params["required"])
	}
	roleProp := props["role"].(map[string]interface{})
	if _, hasEnum := roleProp["enum"]; hasEnum {
		t.Fatal("role 不应有 enum（避免角色增删改导致请求体工具定义字节变化）")
	}
	toolsProp := props["tools"].(map[string]interface{})
	items := toolsProp["items"].(map[string]interface{})
	if !slices.Equal(items["enum"].([]string), []string{"content", "retrieval", "files", "browser", "bookkeeping", "mcp"}) {
		t.Fatalf("tools enum = %#v", items["enum"])
	}
	if !strings.Contains(toolsProp["description"].(string), "未传 role") {
		t.Fatalf("tools description 应写明未传 role 时必填: %s", toolsProp["description"])
	}
	if !strings.Contains(tl.Description(), "优先用系统提示「可用子代理角色」") || !strings.Contains(tl.Description(), "role 与 tools 互斥") {
		t.Fatalf("task Description 应角色优先且说明互斥: %s", tl.Description())
	}
	cat, _ := tl.Catalog()
	if !strings.Contains(cat.ShortDesc, "role") || !strings.Contains(cat.ShortDesc, "bookkeeping") {
		t.Fatalf("Catalog ShortDesc = %q", cat.ShortDesc)
	}
	if ro := tl.ReadOnlyFuncs(); ro != nil {
		t.Fatalf("task ReadOnlyFuncs 应为 nil: %v", ro)
	}
}

func TestTaskTool_RoleValidationMatrix(t *testing.T) {
	r := &mockSubAgentRunner{result: &SubAgentRunResult{Success: true, Text: "ok", ConvID: "s1"}}
	tl := NewTaskTool(r, 20, 600, 40, 1800)
	base := func(extra map[string]interface{}) map[string]interface{} {
		m := map[string]interface{}{"description": "d", "objective": "o"}
		for k, v := range extra {
			m[k] = v
		}
		return m
	}
	okCases := []struct {
		name string
		args map[string]interface{}
	}{
		{"仅 role", base(map[string]interface{}{"role": "researcher"})},
		{"仅 tools", base(map[string]interface{}{"tools": []string{"content"}})},
		{"续跑空 role/tools", base(map[string]interface{}{"task_id": "sub-1"})},
		{"role 前后空白 trim", base(map[string]interface{}{"role": "  researcher  "})},
		{"tools 5 个组（含 bookkeeping）", base(map[string]interface{}{"tools": []string{"content", "retrieval", "files", "browser", "bookkeeping"}})},
		{"budget 省略 0", base(map[string]interface{}{"role": "researcher"})},
		{"budget 下界", base(map[string]interface{}{"role": "researcher", "max_iterations": 2, "timeout_seconds": 30})},
		{"budget 上界", base(map[string]interface{}{"role": "researcher", "max_iterations": 40, "timeout_seconds": 1800})},
		{"legacy subagent_type", base(map[string]interface{}{"subagent_type": "web_explore"})},
	}
	for _, tc := range okCases {
		t.Run("ok/"+tc.name, func(t *testing.T) {
			res := runTask(t, tl, &ExecuteContext{}, tc.args)
			if !res.Success {
				t.Fatalf("应成功: %s", res.Error)
			}
		})
	}
	// trim 后传给 runner 的 role 已规范化
	runTask(t, tl, &ExecuteContext{}, base(map[string]interface{}{"role": "  researcher  "}))
	if r.gotOpts == nil || r.gotOpts.Role != "researcher" {
		t.Fatalf("role 未 trim 透传: %+v", r.gotOpts)
	}
	runTask(t, tl, &ExecuteContext{}, base(map[string]interface{}{"role": "r1", "max_iterations": 7, "timeout_seconds": 90}))
	if r.gotOpts.Role != "r1" || r.gotOpts.MaxIterations != 7 || r.gotOpts.TimeoutSeconds != 90 {
		t.Fatalf("role/budget 透传错误: %+v", r.gotOpts)
	}
	errCases := []struct {
		name string
		args map[string]interface{}
		want string
	}{
		{"新任务缺 role/tools", base(map[string]interface{}{}), "role"},
		{"role 与 tools 互斥", base(map[string]interface{}{"role": "researcher", "tools": []string{"content"}}), "互斥"},
		{"续跑 role+tools 仍互斥", base(map[string]interface{}{"task_id": "sub-1", "role": "researcher", "tools": []string{"content"}}), "互斥"},
		{"role + legacy 别名", base(map[string]interface{}{"role": "researcher", "subagent_type": "web_explore"}), "subagent_type"},
		{"role 内部空格", base(map[string]interface{}{"role": "a b"}), "空白"},
		{"role 换行", base(map[string]interface{}{"role": "a\nb"}), "空白"},
		{"role 控制字符", base(map[string]interface{}{"role": "a\x01b"}), "空白"},
		{"role 超长", base(map[string]interface{}{"role": strings.Repeat("a", 51)}), "超长"},
		{"tools 7 个", base(map[string]interface{}{"tools": []string{"content", "retrieval", "files", "browser", "bookkeeping", "mcp", "logs"}}), "最多"},
		{"未知工具组", base(map[string]interface{}{"tools": []string{"logs"}}), "未知工具组"},
		{"max_iterations 1", base(map[string]interface{}{"role": "r", "max_iterations": 1}), "max_iterations"},
		{"max_iterations 41", base(map[string]interface{}{"role": "r", "max_iterations": 41}), "max_iterations"},
		{"max_iterations 负数", base(map[string]interface{}{"role": "r", "max_iterations": -1}), "max_iterations"},
		{"timeout_seconds 29", base(map[string]interface{}{"role": "r", "timeout_seconds": 29}), "timeout_seconds"},
		{"timeout_seconds 1801", base(map[string]interface{}{"role": "r", "timeout_seconds": 1801}), "timeout_seconds"},
		{"timeout_seconds 负数", base(map[string]interface{}{"role": "r", "timeout_seconds": -1}), "timeout_seconds"},
	}
	for _, tc := range errCases {
		t.Run("err/"+tc.name, func(t *testing.T) {
			res := runTask(t, tl, &ExecuteContext{}, tc.args)
			if res.Success {
				t.Fatalf("应报错，实际成功: %s", string(res.Data))
			}
			if !strings.Contains(res.Error, tc.want) {
				t.Fatalf("错误 %q 应包含 %q", res.Error, tc.want)
			}
		})
	}
	// 注入自定义上限后按新上限校验（不硬编码 40/1800）
	tight := NewTaskTool(r, 10, 100, 10, 100)
	if res := runTask(t, tight, &ExecuteContext{}, base(map[string]interface{}{"role": "r", "max_iterations": 10, "timeout_seconds": 100})); !res.Success {
		t.Fatalf("等于自定义上限应通过: %s", res.Error)
	}
	if res := runTask(t, tight, &ExecuteContext{}, base(map[string]interface{}{"role": "r", "max_iterations": 11})); res.Success || !strings.Contains(res.Error, "2..10") {
		t.Fatalf("超自定义上限应报错含实际上限: %+v", res)
	}
	if res := runTask(t, tight, &ExecuteContext{}, base(map[string]interface{}{"role": "r", "timeout_seconds": 101})); res.Success || !strings.Contains(res.Error, "30..100") {
		t.Fatalf("超自定义 timeout 上限应报错含实际上限: %+v", res)
	}
}
