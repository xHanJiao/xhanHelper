package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

type planCacheServerTool struct{ name string }

func (p *planCacheServerTool) Name() string        { return p.name }
func (p *planCacheServerTool) Description() string { return "plan cache test tool" }
func (p *planCacheServerTool) Functions() []tool.FuncSchema {
	return []tool.FuncSchema{{Name: "read"}, {Name: "write"}}
}
func (p *planCacheServerTool) ReadOnlyFuncs() map[string]bool { return map[string]bool{"read": true} }
func (p *planCacheServerTool) Execute(_ *tool.ExecuteContext, fn string, _ json.RawMessage) *tool.Result {
	return &tool.Result{Success: true, Data: json.RawMessage(`{"fn":"` + fn + `"}`)}
}

// plan/work 共用 tools 定义后，plan 的只读限制必须由执行层兜底：
// 主循环服务端工具（bookkeeping 等）写函数被 Registry 计划模式校验拦，重工具被主循环白名单拦。
func TestExecuteConcurrently_PlanModeServerToolGuards(t *testing.T) {
	o := &Orchestrator{enforceMainLoopTools: true, maxConcurrency: 1}
	events := make(chan *llm.StreamEvent, 32)

	reg := tool.NewRegistry()
	reg.Register(&planCacheServerTool{name: "bookkeeping"})
	results := o.executeConcurrently(context.Background(), events, "u1", "c1", "t1", reg,
		[]tool.ToolCall{
			{Tool: "bookkeeping", Function: "read"},
			{Tool: "bookkeeping", Function: "write"},
		}, nil, &reactState{}, model.ConvModePlan, nil)
	if len(results) != 2 {
		t.Fatalf("results=%d", len(results))
	}
	if !results[0].result.Success {
		t.Errorf("plan 模式应放行只读函数: %+v", results[0].result)
	}
	if results[1].result.Success || !strings.Contains(results[1].result.Error, "计划模式") {
		t.Errorf("plan 模式必须拦截写函数: %+v", results[1].result)
	}

	// 重工具（web 等不在主循环固定集）即使声明只读，本质在主循环也不可调
	heavy := tool.NewRegistry()
	heavy.Register(&planCacheServerTool{name: "web"})
	heavyResults := o.executeConcurrently(context.Background(), events, "u1", "c1", "t1", heavy,
		[]tool.ToolCall{{Tool: "web", Function: "read"}}, nil, &reactState{}, model.ConvModePlan, nil)
	if heavyResults[0].result.Success || !strings.Contains(heavyResults[0].result.Error, "主循环无权调用") {
		t.Errorf("plan 主循环重工具应被白名单拦: %+v", heavyResults[0].result)
	}
}

// subagent_only_client_tools 对 plan/work 同样生效（共用同一工具集且字节一致）：
// 隐藏 fs 时两者都不下发 fs 定义；不隐藏时 plan 执行层仍只允许 fs 只读三函数。
func TestMkLlmChatReq_SubAgentOnlyClientToolsAppliesToBothModes(t *testing.T) {
	cs := []ClientTool{
		{ServerName: "fs", Name: "read", IsReadOnly: true},
		{ServerName: "fs", Name: "glob", IsReadOnly: true},
		{ServerName: "fs", Name: "grep", IsReadOnly: true},
		{ServerName: "fs", Name: "write"},
	}
	reg := tool.NewRegistry()
	reg.Register(&planCacheServerTool{name: "bookkeeping"})
	o := &Orchestrator{registry: reg, subAgentOnlyClientTools: []string{"fs"}}
	msgs := []llm.Message{{Role: "user", Content: "hi"}}
	work := o.mkLlmChatReq(&RunRequest{UserID: "u1", Mode: model.ConvModeWork, ClientTools: cs}, "sys", &reactState{msgs: msgs})
	plan := o.mkLlmChatReq(&RunRequest{UserID: "u1", Mode: model.ConvModePlan, ClientTools: cs}, "sys", &reactState{msgs: msgs})
	if !containsToolName(work.Tools, "bookkeeping") || !containsToolName(plan.Tools, "bookkeeping") {
		t.Fatalf("expected fixed tool bookkeeping in both modes: work=%+v plan=%+v", work.Tools, plan.Tools)
	}
	wb, _ := json.Marshal(work.Tools)
	pb, _ := json.Marshal(plan.Tools)
	if string(wb) != string(pb) {
		t.Fatalf("hidden fs: plan/work tools bytes differ: %s vs %s", wb, pb)
	}
	for _, d := range work.Tools {
		if d.Name == "fs" {
			t.Fatalf("subagent_only_client_tools=[fs] should hide fs from main loop in both modes: %+v", work.Tools)
		}
	}
}
