package tool

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"xhan-helper/internal/model"
)

type registryTestTool struct {
	name  string
	funcs []FuncSchema
	ro    map[string]bool
}

func (t *registryTestTool) Name() string                   { return t.name }
func (t *registryTestTool) Description() string            { return "测试工具 " + t.name }
func (t *registryTestTool) Functions() []FuncSchema        { return t.funcs }
func (t *registryTestTool) ReadOnlyFuncs() map[string]bool { return t.ro }
func (t *registryTestTool) Execute(*ExecuteContext, string, json.RawMessage) *Result {
	return &Result{Success: true}
}

func TestRegistryLookupAndDisplay(t *testing.T) {
	r := NewRegistry()
	tl := &registryTestTool{
		name: "demo",
		funcs: []FuncSchema{{
			Name: "save", Display: "保存", Description: "保存内容",
			Parameters: map[string]interface{}{
				"properties": map[string]interface{}{
					"topic": map[string]interface{}{"type": "string", "description": "主题"},
				},
				"required": []interface{}{"topic"},
			},
		}},
		ro: map[string]bool{"save": true},
	}
	r.Register(tl)
	if r.Get("demo") != tl || !r.Has("demo") || r.Get("missing") != nil || r.Has("missing") {
		t.Fatal("Get/Has mismatch")
	}
	if r.IsHidden("demo") {
		t.Fatal("not hidden yet")
	}
	r.HideTool("demo")
	if !r.IsHidden("demo") {
		t.Fatal("HideTool failed")
	}
	if names := r.VisibleToolNames(); len(names) != 0 {
		t.Fatalf("hidden tool should not be visible: %v", names)
	}

	r.HideTool("demo") // idempotent
	delete(r.hiddenNames, "demo")
	tc := &ToolCall{Tool: "demo", Function: "save"}
	r.FillDisplay(tc)
	if tc.Display != "保存" || tc.ArgLabels["topic"] != "主题" {
		t.Fatalf("FillDisplay: %+v", tc)
	}
	if tc.String() != "demo.save" {
		t.Fatalf("String: %q", tc.String())
	}
	// 未知工具/函数安全返回。
	r.FillDisplay(&ToolCall{Tool: "missing", Function: "x"})
	r.FillDisplay(&ToolCall{Tool: "demo", Function: "missing"})

	// Display 为空时回退 Description。
	tl.funcs[0].Display = ""
	tc = &ToolCall{Tool: "demo", Function: "save"}
	r.FillDisplay(tc)
	if tc.Display != "保存内容" {
		t.Fatalf("fallback display = %q", tc.Display)
	}
}

func TestRegistryWriteFunctionDef(t *testing.T) {
	r := NewRegistry()
	fn := FuncSchema{
		Name: "query", Description: "查询",
		Parameters: map[string]interface{}{
			"properties": map[string]interface{}{
				"kind": map[string]interface{}{"type": "string", "description": "类型", "enum": []interface{}{"a", "b"}},
				"raw":  "not-a-map",
			},
			"required": []interface{}{"kind", 7},
		},
	}
	var buf bytes.Buffer
	r.writeFunctionDef(&buf, fn)
	out := buf.String()
	for _, want := range []string{"query: 查询", "kind (string (必填)): 类型", "可选值: a/b", "raw"} {
		if want == "raw" {
			if strings.Contains(out, "raw") {
				t.Errorf("non-map property should be skipped: %s", out)
			}
			continue
		}
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}

	// Parameters 不是 object schema 时不写子项，但仍写函数行。
	buf.Reset()
	r.writeFunctionDef(&buf, FuncSchema{Name: "noargs", Description: "无参"})
	if !strings.Contains(buf.String(), "noargs: 无参") {
		t.Fatalf("noargs missing: %s", buf.String())
	}
}

func TestRegistryExecuteByNameEdges(t *testing.T) {
	r := NewRegistry()
	r.Register(&registryTestTool{name: "demo", ro: map[string]bool{"read": true}})
	if res := r.ExecuteByName(&ExecuteContext{}, "nope", "x", nil); res.Success {
		t.Fatal("unknown tool must fail")
	}
	// 模糊纠错：失败名能搜到相似工具。
	res := r.ExecuteByName(&ExecuteContext{}, "dem", "x", nil)
	if res.Success || !strings.Contains(res.Error, "你是否想使用") {
		t.Fatalf("fuzzy suggestion missing: %+v", res)
	}
	// plan 模式写函数被拦。
	planRes := r.ExecuteByName(&ExecuteContext{Mode: model.ConvModePlan}, "demo", "write", nil)
	if planRes.Success || !strings.Contains(planRes.Error, "计划模式") {
		t.Fatalf("plan write should be blocked: %+v", planRes)
	}
	// plan 模式只读函数放行（registryTestTool.Execute 返回成功）。
	if res := r.ExecuteByName(&ExecuteContext{Mode: model.ConvModePlan}, "demo", "read", nil); !res.Success {
		t.Fatalf("plan read should pass: %+v", res)
	}

	// SearchTools 跳过 hidden。
	r.HideTool("demo")
	if got := r.SearchTools("测试工具"); len(got) != 0 {
		t.Fatalf("hidden tool should not be searchable: %+v", got)
	}
	r.hiddenNames = map[string]bool{}
	if got := r.SearchTools("demo"); len(got) != 1 || got[0].Name != "demo" {
		t.Fatalf("SearchTools: %+v", got)
	}
	if got := r.GetLLMToolsFiltered([]string{"missing"}); len(got) != 0 {
		t.Fatalf("missing tools should be skipped: %+v", got)
	}
}
