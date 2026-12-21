package agent

import (
	"encoding/json"
	"testing"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

// ephemeralMockTool — 可指定名字 / 函数 / 只读白名单，用来同时覆盖 work 与 plan 两条工具分支。
type ephemeralMockTool struct {
	name     string
	fns      []string
	readOnly map[string]bool
	catalog  *tool.CatalogEntry
}

func (m *ephemeralMockTool) Name() string                   { return m.name }
func (m *ephemeralMockTool) Description() string            { return "mock tool: " + m.name }
func (m *ephemeralMockTool) ReadOnlyFuncs() map[string]bool { return m.readOnly }
func (m *ephemeralMockTool) Catalog() (tool.CatalogEntry, bool) {
	if m.catalog == nil {
		return tool.CatalogEntry{}, false
	}
	return *m.catalog, true
}
func (m *ephemeralMockTool) Functions() []tool.FuncSchema {
	out := make([]tool.FuncSchema, len(m.fns))
	for i, f := range m.fns {
		out[i] = tool.FuncSchema{Name: f}
	}
	return out
}
func (m *ephemeralMockTool) Execute(*tool.ExecuteContext, string, json.RawMessage) *tool.Result {
	return &tool.Result{Success: true}
}

func newEphemeralTestOrch() *Orchestrator {
	reg := tool.NewRegistry()
	// 两个工具都声明只读白名单：否则 plan 分支拿不到它们，过滤断言会变成空断言。
	reg.Register(&ephemeralMockTool{
		name: "record_memory", fns: []string{"record_memory"},
		readOnly: map[string]bool{"record_memory": true},
	})
	reg.Register(&ephemeralMockTool{
		name: "datetime", fns: []string{"now"},
		readOnly: map[string]bool{"now": true},
	})
	return &Orchestrator{registry: reg}
}

func containsToolName(defs []llm.ToolDefinition, name string) bool {
	for _, d := range defs {
		if d.Name == name {
			return true
		}
	}
	return false
}

// 无痕会话：模型不该看到 record_memory（请求体 tools、expose 的 available 都藏）。
// 走 newReActState 而不是手工塞 extraExcludes——接线断了（req.Ephemeral 不再进 state）这条测试必须挂。
func TestMkLlmChatReq_Ephemeral_HidesRecordMemory(t *testing.T) {
	o := newEphemeralTestOrch()
	ctxXML := "资源区占位"

	for _, mode := range []string{model.ConvModeWork, model.ConvModePlan} {
		req := &RunRequest{UserID: "u1", Mode: mode}
		newState := func() *reactState {
			st := newReActState(req, &model.Message{ID: "msg-1", XMLContext: &ctxXML})
			return st
		}

		if !containsToolName(o.mkLlmChatReq(req, "sys", newState()).Tools, "record_memory") {
			t.Fatalf("mode=%s: 普通会话必须下发 record_memory", mode)
		}

		req.Ephemeral = true
		defs := o.mkLlmChatReq(req, "sys", newState()).Tools
		if containsToolName(defs, "record_memory") {
			t.Errorf("mode=%s: 无痕会话不该下发 record_memory", mode)
		}
		if !containsToolName(defs, "datetime") {
			t.Errorf("mode=%s: 其他工具不该被连坐隐藏", mode)
		}
	}
}
