package tool

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
)

func realPartialRegistry() *Registry {
	reg := NewRegistry()
	reg.Register(&DocumentTool{})
	reg.Register(&HTMLArtifactTool{})
	reg.Register(&ImageTool{})
	reg.Register(&WebTool{})
	return reg
}

func TestMainLoopAllowsServerFunc(t *testing.T) {
	allowed := [][2]string{
		{"document", "query_documents"},
		{"document", "list_documents"},
		{"document", "list_tags"},
		{"document", "push_card"},
		{"html", "list"},
		{"html", "list_tags"},
		{"html", "push_card"},
		{"image", "list_images"},
		{"image", "search_images"},
	}
	for _, c := range allowed {
		if !MainLoopAllowsServerFunc(c[0], c[1]) {
			t.Errorf("%s.%s should be allowed", c[0], c[1])
		}
	}
	denied := [][2]string{
		{"document", "get_document"},
		{"document", "create_document"},
		{"html", "get"},
		{"html", "patch"},
		{"web", "search"},
		{"note", "semantic_search"},
	}
	for _, c := range denied {
		if MainLoopAllowsServerFunc(c[0], c[1]) {
			t.Errorf("%s.%s should be denied", c[0], c[1])
		}
	}
}

func TestPartialMainLoopToolDefs(t *testing.T) {
	reg := realPartialRegistry()
	defs := reg.PartialMainLoopToolDefs()
	gotNames := make([]string, len(defs))
	for i, d := range defs {
		gotNames[i] = d.Name
	}
	if want := []string{"document", "html", "image"}; !slices.Equal(gotNames, want) {
		t.Fatalf("partial tool names = %v, want %v", gotNames, want)
	}
	if len(defs[0].Functions) != 4 || len(defs[1].Functions) != 3 || len(defs[2].Functions) != 2 {
		t.Fatalf("partial func counts = %d/%d/%d", len(defs[0].Functions), len(defs[1].Functions), len(defs[2].Functions))
	}
	for i, d := range defs {
		funcs := make([]string, len(d.Functions))
		for j, f := range d.Functions {
			funcs[j] = f.Name
		}
		if want := MainLoopPartialFuncs[d.Name]; !slices.Equal(funcs, want) {
			t.Errorf("%s funcs = %v, want %v", d.Name, funcs, want)
		}
		entry := mustCatalogEntry(t, reg.tools[d.Name])
		if !strings.HasPrefix(d.Description, entry.ShortDesc) || !strings.Contains(d.Description, "主循环仅开放只读函数，正文读写与其余操作通过 task 工具组调用") {
			t.Errorf("%s description = %q", d.Name, d.Description)
		}
		if strings.Contains(d.Description, "列表/查询函数") {
			t.Errorf("%s description still has old wording: %q", d.Name, d.Description)
		}
		_ = i
	}
	j1, err := json.Marshal(defs)
	if err != nil {
		t.Fatal(err)
	}
	j2, err := json.Marshal(reg.PartialMainLoopToolDefs())
	if err != nil {
		t.Fatal(err)
	}
	if string(j1) != string(j2) {
		t.Error("PartialMainLoopToolDefs is not byte-stable")
	}
	for _, banned := range []string{`"get_document"`, `"create_document"`, `"get"`, `"patch"`, `"create"`} {
		if strings.Contains(string(j1), banned) {
			t.Errorf("partial defs leaked non-whitelisted function %s", banned)
		}
	}
	if strings.Count(string(j1), `"push_card"`) != 2 {
		t.Errorf("partial defs should include exactly two push_card functions: %s", j1)
	}
	// 参数名契约：document 用 id，html 用 artifact_id。
	if !strings.Contains(string(j1), `"required":["id"]`) || !strings.Contains(string(j1), `"required":["artifact_id"]`) {
		t.Errorf("partial defs push_card required params missing: %s", j1)
	}

	// 未注册工具跳过
	onlyDoc := NewRegistry()
	onlyDoc.Register(&DocumentTool{})
	if defs := onlyDoc.PartialMainLoopToolDefs(); len(defs) != 1 || defs[0].Name != "document" {
		t.Errorf("only document = %+v", defs)
	}

	// 注册顺序不影响输出
	rev := NewRegistry()
	rev.Register(&ImageTool{})
	rev.Register(&HTMLArtifactTool{})
	rev.Register(&DocumentTool{})
	rj, err := json.Marshal(rev.PartialMainLoopToolDefs())
	if err != nil {
		t.Fatal(err)
	}
	if string(rj) != string(j1) {
		t.Error("PartialMainLoopToolDefs depends on registration order")
	}
}

func TestMainLoopPartialFilterAndCatalogLine(t *testing.T) {
	// 缺白名单函数 / 只读未声明 / Catalog 不可见 → helper 跳过，请求体与目录行同步消失
	reg := NewRegistry()
	reg.Register(&governanceStubTool{name: "document", fns: []FuncSchema{{Name: "query_documents"}}, catalog: &CatalogEntry{ShortDesc: "doc", Groups: []string{WorkerGroupContent}}})
	reg.Register(&governanceStubTool{
		name: "html", fns: stubSchema("list", "list_tags"),
		catalog: &CatalogEntry{ShortDesc: "html", Groups: []string{WorkerGroupContent}},
	})
	reg.Register(&governanceStubTool{
		name: "image", fns: stubSchema("list_images", "search_images"),
		ro:      map[string]bool{"list_images": true, "search_images": true},
		catalog: &CatalogEntry{ShortDesc: "img", Groups: []string{WorkerGroupContent}},
	})
	defs := reg.PartialMainLoopToolDefs()
	if len(defs) != 1 || defs[0].Name != "image" {
		t.Fatalf("partial defs = %+v, want only image", defs)
	}
	catalog := reg.WorkerCapabilityCatalog()
	if !strings.Contains(catalog, "主循环已直接下发（可直接调用，不必派 task）：image.list_images、image.search_images") {
		t.Errorf("catalog line missing/skewed:\n%s", catalog)
	}
	if strings.Contains(catalog, "document.") || strings.Contains(catalog, "html.") {
		t.Errorf("catalog line should skip tools without usable partial funcs:\n%s", catalog)
	}

	// 未实现 CatalogProvider / Catalog() 不可见 → 跳过
	noCatalog := NewRegistry()
	noCatalog.Register(&mockOrderTool{name: "document", fns: []FuncSchema{{Name: "query_documents"}}})
	noCatalog.Register(&governanceStubTool{
		name: "html", fns: stubSchema("list", "list_tags"),
		ro: map[string]bool{"list": true, "list_tags": true},
	})
	if defs := noCatalog.PartialMainLoopToolDefs(); len(defs) != 0 {
		t.Errorf("no-catalog/invisible stubs should be skipped: %+v", defs)
	}
}

func TestMainLoopPartialEntriesNilRegistry(t *testing.T) {
	if got := mainLoopPartialEntries(nil); got != nil {
		t.Errorf("nil registry = %v, want nil", got)
	}
	if got := (*Registry)(nil).PartialMainLoopToolDefs(); len(got) != 0 {
		t.Errorf("nil registry defs = %v, want empty", got)
	}
}

func TestWorkerCapabilityCatalog_DirectLineFromRealTools(t *testing.T) {
	reg := realPartialRegistry()
	line := mainLoopDirectCallLine(reg)
	want := "主循环已直接下发（可直接调用，不必派 task）：document.query_documents、document.list_documents、document.list_tags、document.push_card；html.list、html.list_tags、html.push_card；image.list_images、image.search_images"
	if line != want {
		t.Fatalf("direct line = %q\nwant %q", line, want)
	}
	if again := mainLoopDirectCallLine(reg); again != line {
		t.Error("direct line is not deterministic")
	}
	if got := (&Registry{}).WorkerCapabilityCatalog(); strings.Contains(got, "主循环已直接下发") {
		t.Errorf("empty registry must not emit direct-call line:\n%s", got)
	}
}

func TestValidateMainLoopPartialFuncs(t *testing.T) {
	realPartialRegistry().ValidateMainLoopPartialFuncs()

	t.Run("unregistered tools skipped", func(t *testing.T) {
		NewRegistry().ValidateMainLoopPartialFuncs()
	})
	t.Run("undefined function panics", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(&governanceStubTool{
			name: "document", fns: stubSchema("query_documents", "list_documents"),
			ro:      map[string]bool{"query_documents": true, "list_documents": true},
			catalog: &CatalogEntry{ShortDesc: "doc"},
		})
		expectPanicContains(t, reg.ValidateMainLoopPartialFuncs, "references undefined function: document.list_tags")
	})
	t.Run("non read-only function panics", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(&governanceStubTool{
			name: "html", fns: stubSchema("list", "list_tags"),
			ro:      map[string]bool{"list": true},
			catalog: &CatalogEntry{ShortDesc: "html"},
		})
		expectPanicContains(t, reg.ValidateMainLoopPartialFuncs, "must be read-only: html.list_tags")
	})
	t.Run("missing push_card panics", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(&governanceStubTool{
			name: "document", fns: stubSchema("query_documents", "list_documents", "list_tags"),
			ro:      map[string]bool{"query_documents": true, "list_documents": true, "list_tags": true},
			catalog: &CatalogEntry{ShortDesc: "doc"},
		})
		expectPanicContains(t, reg.ValidateMainLoopPartialFuncs, "references undefined function: document.push_card")
	})
	t.Run("push_card not read-only panics", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(&governanceStubTool{
			name: "html", fns: stubSchema("list", "list_tags", "push_card"),
			ro:      map[string]bool{"list": true, "list_tags": true},
			catalog: &CatalogEntry{ShortDesc: "html"},
		})
		expectPanicContains(t, reg.ValidateMainLoopPartialFuncs, "must be read-only: html.push_card")
	})
	t.Run("ValidateAll includes partial validation", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(&governanceStubTool{
			name: "image", fns: stubSchema("list_images", "search_images"),
			ro:      map[string]bool{"list_images": true},
			catalog: &CatalogEntry{ShortDesc: "img"},
		})
		expectPanicContains(t, reg.ValidateAll, "must be read-only: image.search_images")
	})
}

func TestNoteToolRemovedFromRegistry(t *testing.T) {
	reg := realPartialRegistry()
	reg.ValidateAll()
	for _, d := range reg.ReadOnlyToolDefinitions() {
		if d.Name == "note" {
			t.Fatal("note must not be present in read-only tool definitions")
		}
	}
	if strings.Contains(reg.WorkerCapabilityCatalog(), "note") {
		t.Errorf("catalog must not mention note:\n%s", reg.WorkerCapabilityCatalog())
	}
}
