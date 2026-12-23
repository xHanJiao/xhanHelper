package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
)

// mockSubAgentRunner — 测试用 runner，记录收到的 opts，返回预设结果
type mockSubAgentRunner struct {
	gotOpts *SubAgentRunOptions
	result  *SubAgentRunResult
}

func (m *mockSubAgentRunner) RunSubAgent(ctx context.Context, opts *SubAgentRunOptions) *SubAgentRunResult {
	m.gotOpts = opts
	return m.result
}

func newTaskTestTool(runner *mockSubAgentRunner) *TaskTool {
	return NewTaskTool(runner, 20, 600, 40, 1800)
}

func runTask(t *testing.T, tool *TaskTool, ec *ExecuteContext, args map[string]interface{}) *Result {
	t.Helper()
	b, _ := json.Marshal(args)
	return tool.Execute(ec, "run", b)
}

func resultText(t *testing.T, res *Result) string {
	t.Helper()
	if !res.Success {
		t.Fatalf("应成功: %s", res.Error)
	}
	var m map[string]interface{}
	if err := json.Unmarshal(res.Data, &m); err != nil {
		t.Fatal(err)
	}
	return m["result"].(string)
}

func TestTaskTool_PassesThroughWorkerResult(t *testing.T) {
	envelope := `<worker_result task_id="sub-1" state="completed"><summary>调研结论</summary></worker_result>`
	r := &mockSubAgentRunner{result: &SubAgentRunResult{Success: true, State: "completed", Text: envelope, ConvID: "sub-1"}}
	tool := newTaskTestTool(r)
	res := runTask(t, tool, &ExecuteContext{ConvID: "main-1"}, map[string]interface{}{
		"description": "调研LLM",
		"objective":   "去调研",
		"constraints": []string{"只读"},
		"tools":       []string{"content", "retrieval"},
	})

	out := resultText(t, res)
	if out != envelope {
		t.Errorf("task 应原样回传 envelope, got %s", out)
	}
	if r.gotOpts == nil {
		t.Fatal("runner 应收到 opts")
	}
	if r.gotOpts.ParentConvID != "main-1" || r.gotOpts.Objective != "去调研" {
		t.Errorf("opts 透传错误: %+v", r.gotOpts)
	}
	if len(r.gotOpts.Tools) != 2 || r.gotOpts.Tools[0] != "content" {
		t.Errorf("tools 透传错误: %+v", r.gotOpts.Tools)
	}
	if len(r.gotOpts.Constraints) != 1 || r.gotOpts.Constraints[0] != "只读" {
		t.Errorf("constraints 透传错误: %+v", r.gotOpts.Constraints)
	}
}

func TestTaskTool_PartialResultOnTimeout(t *testing.T) {
	envelope := `<worker_result task_id="sub-2" state="timeout"><summary>工具日志摘要</summary></worker_result>`
	r := &mockSubAgentRunner{result: &SubAgentRunResult{
		Success: false, State: "timeout", Error: "子任务超时", Text: envelope, ConvID: "sub-2",
	}}
	tool := newTaskTestTool(r)
	res := runTask(t, tool, &ExecuteContext{}, map[string]interface{}{
		"description": "调研", "objective": "p", "tools": []string{"browser"},
	})

	out := resultText(t, res)
	if !strings.Contains(out, `state="timeout"`) || !strings.Contains(out, "工具日志摘要") {
		t.Errorf("应含部分成果: %s", out)
	}
}

func TestTaskTool_HardErrorWhenNoText(t *testing.T) {
	r := &mockSubAgentRunner{result: &SubAgentRunResult{Success: false, State: "failed", Error: "LLM API 错误"}}
	tool := newTaskTestTool(r)
	res := runTask(t, tool, &ExecuteContext{}, map[string]interface{}{
		"description": "调研", "objective": "p", "tools": []string{"browser"},
	})
	if res.Success {
		t.Fatal("无产出失败应返回硬错误")
	}
	if !strings.Contains(res.Error, "LLM API 错误") {
		t.Errorf("应透传错误: %s", res.Error)
	}
}

func TestTaskTool_ClientToolsPropagated(t *testing.T) {
	r := &mockSubAgentRunner{result: &SubAgentRunResult{Success: true, Text: "x", ConvID: "sub-4"}}
	tool := newTaskTestTool(r)
	cts := []ClientToolInfo{{ServerName: "browser", Name: "navigate", IsReadOnly: true}}
	runTask(t, tool, &ExecuteContext{ClientTools: cts}, map[string]interface{}{
		"description": "d", "objective": "p", "tools": []string{"browser"},
	})
	if len(r.gotOpts.ClientTools) != 1 || r.gotOpts.ClientTools[0].ServerName != "browser" {
		t.Errorf("ClientTools 应透传: %+v", r.gotOpts.ClientTools)
	}
}

func TestTaskTool_RunnerNil(t *testing.T) {
	tool := NewTaskTool(nil, 0, 0, 40, 1800)
	res := runTask(t, tool, &ExecuteContext{}, map[string]interface{}{
		"description": "d", "objective": "p", "tools": []string{"content"},
	})
	if res.Success || !strings.Contains(res.Error, "未启用") {
		t.Errorf("runner 未注入应报未启用: %+v", res)
	}
}

func TestTaskTool_BadArgs(t *testing.T) {
	tool := NewTaskTool(nil, 0, 0, 40, 1800)
	res := tool.Execute(&ExecuteContext{}, "run", json.RawMessage(`{"bad`))
	if res.Success {
		t.Fatal("非法参数应失败")
	}
	res = tool.Execute(&ExecuteContext{}, "nope", nil)
	if res.Success {
		t.Fatal("未知函数应失败")
	}
}

func TestTaskTool_TaskIDPropagated(t *testing.T) {
	r := &mockSubAgentRunner{result: &SubAgentRunResult{Success: true, Text: "x", ConvID: "sub-5"}}
	tool := newTaskTestTool(r)
	runTask(t, tool, &ExecuteContext{ConvID: "main-1"}, map[string]interface{}{
		"description": "d", "objective": "p", "tools": []string{"content"}, "task_id": "sub-5",
	})
	if r.gotOpts.TaskID != "sub-5" {
		t.Errorf("task_id 应透传: %+v", r.gotOpts)
	}
	desc := tool.Description()
	for _, want := range []string{"task_id", "拆分范式", "列清单", "分批细查", "新阶段、新主题、新交付物一律不传 task_id"} {
		if !strings.Contains(desc, want) {
			t.Errorf("描述应含拆分/task_id 约束 %q: %s", want, desc)
		}
	}
	fn := tool.Functions()[0]
	props := fn.Parameters["properties"].(map[string]interface{})
	taskIDDesc := props["task_id"].(map[string]interface{})["description"].(string)
	for _, want := range []string{"同一交付物", "超时/未完成", "新阶段", "不传"} {
		if !strings.Contains(taskIDDesc, want) {
			t.Errorf("task_id schema 描述应含 %q: %s", want, taskIDDesc)
		}
	}
}

func TestTaskTool_DescriptionContainsBudget(t *testing.T) {
	tool := NewTaskTool(nil, 20, 600, 40, 1800)
	desc := tool.Description()
	if !strings.Contains(desc, "最多执行 19 轮工具调用") || !strings.Contains(desc, "第 20 轮为强制收敛轮") || !strings.Contains(desc, "总时长约 600 秒") {
		t.Errorf("描述应注入 worker 预算数字: %s", desc)
	}
	tool0 := NewTaskTool(nil, 0, 0, 40, 1800)
	if !strings.Contains(tool0.Description(), "最多执行 19 轮工具调用") {
		t.Errorf("零值应回落默认预算: %s", tool0.Description())
	}
	for _, g := range []string{"content", "retrieval", "files", "browser"} {
		if !strings.Contains(desc, g) {
			t.Errorf("描述应列出工具组 %s", g)
		}
	}
}

func TestTaskTool_ValidatesBriefCaps(t *testing.T) {
	tool := newTaskTestTool(&mockSubAgentRunner{result: &SubAgentRunResult{Success: true, Text: "x"}})
	base := map[string]interface{}{"description": "d", "objective": "p", "tools": []string{"content"}}

	cases := []struct {
		name string
		args map[string]interface{}
		want string
	}{
		{"objective 超长", mergeArgs(base, "objective", strings.Repeat("字", 501)), "objective 超长"},
		{"tools 为空", mergeArgs(base, "tools", []string{}), "tools 必填"},
		{"未知组", mergeArgs(base, "tools", []string{"web"}), "未知工具组"},
		{"已下线组 logs", mergeArgs(base, "tools", []string{"logs"}), "未知工具组"},
		{"constraints 超过 10 条", mergeArgs(base, "constraints", tenStrings("c")), "constraints 最多"},
		{"constraints 单条超长", mergeArgs(base, "constraints", []string{strings.Repeat("字", 201)}), "constraints 单条超长"},
		{"known_context 单条超长", mergeArgs(base, "known_context", []string{strings.Repeat("字", 501)}), "known_context 单条超长"},
		{"must_return 单条超长", mergeArgs(base, "must_return", []string{strings.Repeat("字", 201)}), "must_return 单条超长"},
	}
	for _, tc := range cases {
		res := runTask(t, tool, &ExecuteContext{}, tc.args)
		if res.Success || !strings.Contains(res.Error, tc.want) {
			t.Errorf("%s: want error %q, got %+v", tc.name, tc.want, res)
		}
	}
}

func TestTaskTool_LegacyAlias(t *testing.T) {
	r := &mockSubAgentRunner{result: &SubAgentRunResult{Success: true, Text: "x"}}
	tool := newTaskTestTool(r)
	res := runTask(t, tool, &ExecuteContext{}, map[string]interface{}{
		"description": "d", "subagent_type": "web_explore", "prompt": "旧任务",
	})
	if !res.Success {
		t.Fatalf("旧 subagent_type 应兼容: %s", res.Error)
	}
	if r.gotOpts.Objective != "旧任务" || r.gotOpts.SubAgentType != "web_explore" {
		t.Errorf("旧字段应透传: %+v", r.gotOpts)
	}
}

func mergeArgs(base map[string]interface{}, key string, value interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(base)+1)
	for k, v := range base {
		out[k] = v
	}
	out[key] = value
	return out
}

func tenStrings(s string) []string {
	out := make([]string, 11)
	for i := range out {
		out[i] = s
	}
	return out
}

// writes 透传给事件层，但不能混进 Data（Data 会回灌 LLM / 落库）。
func TestTaskTool_PassesWritesWithoutLeakingIntoData(t *testing.T) {
	r := &mockSubAgentRunner{result: &SubAgentRunResult{
		Success: true, State: "completed", Text: "<worker_result/>", ConvID: "sub-1",
		Writes: []WorkerWrite{{Kind: "document", ID: "d1", Action: "created", Title: "文档"}},
	}}
	tl := newTaskTestTool(r)
	res := runTask(t, tl, &ExecuteContext{ConvID: "main-1"}, map[string]interface{}{
		"description": "写文档", "objective": "写一篇", "tools": []string{"content"},
	})
	if len(res.Writes) != 1 || res.Writes[0].ID != "d1" {
		t.Fatalf("writes 应透传: %+v", res.Writes)
	}
	if strings.Contains(string(res.Data), "writes") {
		t.Fatalf("Data 不许带 writes: %s", res.Data)
	}
}
