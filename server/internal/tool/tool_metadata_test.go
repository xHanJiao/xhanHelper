package tool

import "testing"

// 工具元数据的统一契约：名称/描述/函数定义/只读声明彼此一致。
// 这些方法不依赖 repo，用零值结构体即可覆盖。
func TestToolMetadataContracts(t *testing.T) {
	tools := []Tool{
		&AgentTool{}, &BookkeepingTool{}, NewCalculatorTool(), NewDatetimeTool(),
		&DocumentTool{}, &EventTool{}, &ExposeToolsTool{}, &GetSummaryTool{},
		&HTMLArtifactTool{}, &ImageGenTool{}, &ImageTool{}, &MessageSearchTool{},
		&NoteTool{}, &PlanTool{}, &ProfileTool{}, &RecordMemoryTool{},
		&ReminderTool{}, &TaskTool{}, &UnifiedSearchTool{}, &UserActionLogTool{},
		&WebTool{},
	}
	for _, tl := range tools {
		name := tl.Name()
		if name == "" {
			t.Errorf("%T.Name() is empty", tl)
			continue
		}
		if tl.Description() == "" {
			t.Errorf("%s.Description() is empty", name)
		}
		funcs := tl.Functions()
		if len(funcs) == 0 {
			t.Errorf("%s.Functions() is empty", name)
		}
		defined := map[string]bool{}
		for _, fn := range funcs {
			if fn.Name == "" {
				t.Errorf("%s has a function with empty name", name)
			}
			defined[fn.Name] = true
		}
		for fn := range tl.ReadOnlyFuncs() {
			if !defined[fn] {
				t.Errorf("%s.ReadOnlyFuncs() references undefined function %q", name, fn)
			}
		}
		if c, ok := tl.(CatalogProvider); ok {
			entry, visible := c.Catalog()
			if !visible || entry.ShortDesc == "" {
				t.Errorf("%s.Catalog() = %+v, %v", name, entry, visible)
			}
		}
	}
}

func TestUtilityToolsExecute(t *testing.T) {
	dt := NewDatetimeTool()
	res := dt.Execute(&ExecuteContext{}, "get_current_time", nil)
	if !res.Success || len(res.Data) == 0 {
		t.Fatalf("datetime execute: %+v", res)
	}
	if unknown := NewCalculatorTool().Execute(&ExecuteContext{}, "unknown", nil); unknown.Success {
		t.Fatal("calculator unknown function must fail")
	}
}
