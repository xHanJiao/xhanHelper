package tool

import "encoding/json"

// governanceStubTool — Part 1 wrapper/projector/registry 测试共用的最小 Tool（可选 CatalogProvider）。
type governanceStubTool struct {
	name    string
	fns     []FuncSchema
	ro      map[string]bool
	run     func(ec *ExecuteContext, fn string, args json.RawMessage) *Result
	catalog *CatalogEntry
}

func (t *governanceStubTool) Name() string                   { return t.name }
func (t *governanceStubTool) Description() string            { return "stub " + t.name }
func (t *governanceStubTool) Functions() []FuncSchema        { return t.fns }
func (t *governanceStubTool) ReadOnlyFuncs() map[string]bool { return t.ro }
func (t *governanceStubTool) Execute(ec *ExecuteContext, fn string, args json.RawMessage) *Result {
	if t.run == nil {
		return &Result{Success: true, Data: json.RawMessage(`{}`)}
	}
	return t.run(ec, fn, args)
}
func (t *governanceStubTool) Catalog() (CatalogEntry, bool) {
	if t.catalog == nil {
		return CatalogEntry{}, false
	}
	return *t.catalog, true
}

func stubSchema(names ...string) []FuncSchema {
	out := make([]FuncSchema, 0, len(names))
	for _, n := range names {
		out = append(out, FuncSchema{Name: n, Description: "fn " + n})
	}
	return out
}
