package tool

import (
	"slices"
	"strings"
	"testing"
	"xhan-helper/internal/logging/logtest"
)

func mustCatalogEntry(t *testing.T, tl Tool) CatalogEntry {
	t.Helper()
	p, ok := tl.(CatalogProvider)
	if !ok {
		t.Fatalf("%T must implement CatalogProvider", tl)
	}
	entry, visible := p.Catalog()
	if !visible {
		t.Fatalf("%T.Catalog() visible=false", tl)
	}
	return entry
}

func newGroupedStub(name, shortDesc string, groups []string, fns ...string) *governanceStubTool {
	return &governanceStubTool{
		name:    name,
		fns:     stubSchema(fns...),
		catalog: &CatalogEntry{ShortDesc: shortDesc, Funcs: fns, Groups: groups},
	}
}

func expectPanicContains(t *testing.T, fn func(), want string) {
	t.Helper()
	defer func() {
		r := recover()
		if r == nil {
			t.Fatalf("expected panic containing %q, got no panic", want)
		}
		msg := strings.TrimSpace(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(panicText(r)), "\n", " "), "\t", " "))
		if !strings.Contains(msg, want) {
			t.Fatalf("panic = %q, want substring %q", msg, want)
		}
	}()
	fn()
}

func panicText(r any) string {
	switch v := r.(type) {
	case string:
		return v
	case error:
		return v.Error()
	default:
		return strings.TrimSpace(strings.Join([]string{"panic value"}, " "))
	}
}

// expectedProductionEntries 是设计 §2.1.1 / §2.3 中各 worker 工具的真实 Catalog 元数据。
func expectedProductionEntries() map[string]CatalogEntry {
	return map[string]CatalogEntry{
		"document": {
			ShortDesc: "文档。写/查/改/删 Markdown 文档，看用户划的线和批注。逐日流水/台账归这里（有就追加、没有就建）；其余用户明确要求才用。创建时须声明 audience（finished=给用户读 / internal=给助手后续用）。",
			Funcs:     []string{"get_document", "update_document", "list_annotations", "create_document"},
			Groups:    []string{WorkerGroupContent},
		},
		"html": {
			ShortDesc: "灵阅：生成/改/读/删右栏可打开的 HTML 页面（对比/时间线/总结），每页带 1–5 个标签；产出 artifact_id，不是本地 .html 文件",
			Funcs:     []string{"create", "list", "get", "patch"},
			Groups:    []string{WorkerGroupContent},
		},
		"image": {
			ShortDesc: "图片。浏览/搜索用户上传的图片（含描述），给文档或 HTML 页面配图时用来挑图。",
			Funcs:     []string{"list_images", "search_images"},
			Groups:    []string{WorkerGroupContent},
		},
		"web": {
			ShortDesc: "联网。搜索网页 / 抓取网页正文（DeepSeek 官方 Search/Fetch）。",
			Funcs:     []string{"search", "fetch"},
			Groups:    []string{WorkerGroupContent, WorkerGroupBrowser},
		},
		"profile": {
			ShortDesc: "用户画像。只读查询稳定层事实：称呼/出生日期/籍贯/职业/家庭结构等（不具名骨架）。",
			Funcs:     []string{"get"},
			Groups:    []string{WorkerGroupRetrieval},
		},
		"unified_search": {
			ShortDesc: "统一检索。语义/关键词搜记忆、笔记、摘要、事件、历史消息；history 关键词默认最近 90 天。",
			Funcs:     []string{"semantic_search", "keyword_search"},
			Groups:    []string{WorkerGroupRetrieval},
		},
		"message_search": {
			ShortDesc: "历史消息。按时间/ID 精确查。语义/关键词检索走 unified_search。",
			Funcs:     []string{"search_by_time", "search_by_range"},
			Groups:    []string{WorkerGroupRetrieval},
		},
		"get_summary": {
			ShortDesc: "对话摘要。按时间/ID 查过去聊了什么。",
			Funcs:     []string{"get_summary", "query_by_time"},
			Groups:    []string{WorkerGroupRetrieval},
		},
		"event": {
			ShortDesc: "事件管理。查事件全文、关注、改名、删除、合并重复事件。",
			Funcs:     []string{"list", "get", "search", "enable"},
			Groups:    []string{WorkerGroupRetrieval},
		},
	}
}

func productionLikeRegistry(order []string) *Registry {
	entries := expectedProductionEntries()
	reg := NewRegistry()
	for _, name := range order {
		entry := entries[name]
		// stub 的 Functions() = CatalogEntry.Funcs + 主循环部分白名单函数（后者只读）；
		// expectedProductionEntries 保持与真实 Catalog().Funcs 的等值镜像。
		fns := append([]string(nil), entry.Funcs...)
		ro := make(map[string]bool)
		for _, fn := range MainLoopPartialFuncs[name] {
			if !slices.Contains(fns, fn) {
				fns = append(fns, fn)
			}
			ro[fn] = true
		}
		reg.Register(&governanceStubTool{
			name:    name,
			fns:     stubSchema(fns...),
			ro:      ro,
			catalog: &entry,
		})
	}
	return reg
}

func expectedWorkerCatalogGolden() string {
	return strings.Join([]string{
		"### 通过 task 使用的工具组",
		"",
		"以下列出的工具可通过 `task` 的 `tools` 参数按指定工具组调用：brief 写清目标、要用的工具与期望产出（如 html 页面 → artifact_id）。主循环请求体里已直接提供的工具（如 event）可直接调用，不必派 task。",
		"",
		"主循环已直接下发（可直接调用，不必派 task）：document.query_documents、document.list_documents、document.list_tags、document.push_card；html.list、html.list_tags、html.push_card；image.list_images、image.search_images",
		"",
		"#### content（文档 / HTML / 联网 / 找图）",
		"",
		"- document：文档。写/查/改/删 Markdown 文档，看用户划的线和批注。逐日流水/台账归这里（有就追加、没有就建）；其余用户明确要求才用。创建时须声明 audience（finished=给用户读 / internal=给助手后续用）。",
		"- html：灵阅：生成/改/读/删右栏可打开的 HTML 页面（对比/时间线/总结），每页带 1–5 个标签；产出 artifact_id，不是本地 .html 文件",
		"- image：图片。浏览/搜索用户上传的图片（含描述），给文档或 HTML 页面配图时用来挑图。",
		"- web：联网。搜索网页 / 抓取网页正文（DeepSeek 官方 Search/Fetch）。",
		"",
		"#### retrieval（画像 / 记忆 / 历史 / 事件检索）",
		"",
		"- event：事件管理。查事件全文、关注、改名、删除、合并重复事件。",
		"- get_summary：对话摘要。按时间/ID 查过去聊了什么。",
		"- message_search：历史消息。按时间/ID 精确查。语义/关键词检索走 unified_search。",
		"- profile：用户画像。只读查询稳定层事实：称呼/出生日期/籍贯/职业/家庭结构等（不具名骨架）。",
		"- unified_search：统一检索。语义/关键词搜记忆、笔记、摘要、事件、历史消息；history 关键词默认最近 90 天。",
		"",
		"#### files（本地文件与命令，需 Mac 客户端在线）",
		"",
		"- fs：本地文件 glob/grep/read/write/edit",
		"- shell：本地命令 run",
		"",
		"#### browser（网页交互与用户介入，需 Mac 客户端在线）",
		"",
		"- browser：网页交互/标签页",
		"- ui.ask_user：验证码/登录墙等用户介入",
		"- web：同 content",
		"",
		"#### mcp（本机 MCP 服务：按需检索与调用，需 Mac 客户端在线）",
		"",
		"- mcp.list_tools：列出本机 MCP 服务/某服务的工具（分页）",
		"- mcp.search_tools：按关键词检索本机 MCP 工具（多服务）",
		"- mcp.describe_tool：查看某个 MCP 工具的参数 schema",
		"- mcp.call_tool：调用某个 MCP 工具（默认需用户确认）",
	}, "\n")
}

func TestRealToolCatalogWorkerGroups(t *testing.T) {
	realTools := map[string]Tool{
		"document":       &DocumentTool{},
		"html":           &HTMLArtifactTool{},
		"image":          &ImageTool{},
		"web":            &WebTool{},
		"profile":        &ProfileTool{},
		"unified_search": &UnifiedSearchTool{},
		"message_search": &MessageSearchTool{},
		"get_summary":    &GetSummaryTool{},
		"event":          &EventTool{},
	}
	expected := expectedProductionEntries()
	for name, tl := range realTools {
		entry := mustCatalogEntry(t, tl)
		want := expected[name]
		if entry.ShortDesc != want.ShortDesc {
			t.Errorf("%s ShortDesc mismatch:\n got %q\nwant %q", name, entry.ShortDesc, want.ShortDesc)
		}
		if !slices.Equal(entry.Funcs, want.Funcs) {
			t.Errorf("%s Funcs = %v, want %v", name, entry.Funcs, want.Funcs)
		}
		if !slices.Equal(entry.Groups, want.Groups) {
			t.Errorf("%s Groups = %v, want %v", name, entry.Groups, want.Groups)
		}
	}
	htmlEntry := mustCatalogEntry(t, &HTMLArtifactTool{})
	for _, want := range []string{"灵阅", "artifact_id", "不是本地 .html 文件"} {
		if !strings.Contains(htmlEntry.ShortDesc, want) {
			t.Errorf("html ShortDesc missing %q: %s", want, htmlEntry.ShortDesc)
		}
	}
	profileEntry := mustCatalogEntry(t, &ProfileTool{})
	if strings.TrimSpace(profileEntry.ShortDesc) == "" || !slices.Equal(profileEntry.Funcs, []string{"get"}) {
		t.Errorf("profile Catalog = %+v", profileEntry)
	}
	for name, tl := range map[string]Tool{
		"datetime":    NewDatetimeTool(),
		"calculator":  NewCalculatorTool(),
		"raw_content": &RawContentTool{},
		"task":        &TaskTool{},
	} {
		if entry := mustCatalogEntry(t, tl); len(entry.Groups) != 0 {
			t.Errorf("%s should not belong to worker groups: %v", name, entry.Groups)
		}
	}
	if entry := mustCatalogEntry(t, (&EventTool{}).ReadOnly()); len(entry.Groups) != 0 {
		t.Errorf("eventReadTool should not belong to worker groups: %v", entry.Groups)
	}
}

func TestWorkerGroupMetasContract(t *testing.T) {
	if !slices.Equal(WorkerGroupOrder, []string{"content", "retrieval", "files", "browser", "bookkeeping", "mcp"}) {
		t.Fatalf("WorkerGroupOrder = %v", WorkerGroupOrder)
	}
	if len(WorkerGroupMetas) != 6 {
		t.Fatalf("len(WorkerGroupMetas) = %d", len(WorkerGroupMetas))
	}
	if err := validateWorkerGroupMetas(WorkerGroupOrder, WorkerGroupMetas); err != nil {
		t.Fatalf("valid metas failed validation: %v", err)
	}
	wantLabels := map[string]string{
		WorkerGroupContent:     "content（文档 / HTML / 联网 / 找图）",
		WorkerGroupRetrieval:   "retrieval（画像 / 记忆 / 历史 / 事件检索）",
		WorkerGroupFiles:       "files（本地文件与命令，需 Mac 客户端在线）",
		WorkerGroupBrowser:     "browser（网页交互与用户介入，需 Mac 客户端在线）",
		WorkerGroupBookkeeping: "bookkeeping（只读账单查询与统计）",
		WorkerGroupMCP:         "mcp（本机 MCP 服务：按需检索与调用，需 Mac 客户端在线）",
	}
	for g, label := range wantLabels {
		meta, ok := WorkerGroupMetas[g]
		if !ok || meta.Label != label || meta.ID != g {
			t.Errorf("meta %s = %+v", g, meta)
		}
	}
	if WorkerGroupMetas[WorkerGroupContent].RequiresClient || WorkerGroupMetas[WorkerGroupRetrieval].RequiresClient {
		t.Error("content/retrieval should not requiresClient")
	}
	if !WorkerGroupMetas[WorkerGroupFiles].RequiresClient || !WorkerGroupMetas[WorkerGroupBrowser].RequiresClient {
		t.Error("files/browser should requiresClient")
	}
	filesTools := WorkerGroupMetas[WorkerGroupFiles].ClientTools
	if len(filesTools) != 2 || filesTools[0].Name != "fs" || filesTools[1].Name != "shell" {
		t.Errorf("files client tools = %+v", filesTools)
	}
	browserTools := WorkerGroupMetas[WorkerGroupBrowser].ClientTools
	if len(browserTools) != 2 || browserTools[0].Name != "browser" || browserTools[1].Name != "ui.ask_user" || browserTools[1].ServerName != "ui" {
		t.Errorf("browser client tools = %+v", browserTools)
	}
}

func cloneWorkerGroupMetas() map[string]WorkerGroupMeta {
	out := make(map[string]WorkerGroupMeta, len(WorkerGroupMetas))
	for k, v := range WorkerGroupMetas {
		cp := v
		if v.ClientWhitelist != nil {
			cp.ClientWhitelist = make(map[string][]string, len(v.ClientWhitelist))
			for wk, wv := range v.ClientWhitelist {
				cp.ClientWhitelist[wk] = wv
			}
		}
		cp.ClientTools = append([]WorkerClientToolMeta(nil), v.ClientTools...)
		if v.ServerFuncWhitelist != nil {
			cp.ServerFuncWhitelist = make(map[string][]string, len(v.ServerFuncWhitelist))
			for wk, wv := range v.ServerFuncWhitelist {
				cp.ServerFuncWhitelist[wk] = append([]string(nil), wv...)
			}
		}
		out[k] = cp
	}
	return out
}

func TestValidateWorkerGroupMetasRejectsBadTables(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(m map[string]WorkerGroupMeta, order *[]string)
	}{
		{
			name: "missing meta",
			mutate: func(m map[string]WorkerGroupMeta, _ *[]string) {
				delete(m, WorkerGroupFiles)
			},
		},
		{
			name: "order references unknown group",
			mutate: func(_ map[string]WorkerGroupMeta, order *[]string) {
				*order = append(append([]string(nil), (*order)...), "bogus")
			},
		},
		{
			name: "empty label",
			mutate: func(m map[string]WorkerGroupMeta, _ *[]string) {
				meta := m[WorkerGroupContent]
				meta.Label = "  "
				m[WorkerGroupContent] = meta
			},
		},
		{
			name: "id mismatch",
			mutate: func(m map[string]WorkerGroupMeta, _ *[]string) {
				meta := m[WorkerGroupContent]
				meta.ID = "other"
				m[WorkerGroupContent] = meta
			},
		},
		{
			name: "requires client true without whitelist",
			mutate: func(m map[string]WorkerGroupMeta, _ *[]string) {
				meta := m[WorkerGroupContent]
				meta.RequiresClient = true
				m[WorkerGroupContent] = meta
			},
		},
		{
			name: "requires client false with whitelist",
			mutate: func(m map[string]WorkerGroupMeta, _ *[]string) {
				meta := m[WorkerGroupFiles]
				meta.RequiresClient = false
				m[WorkerGroupFiles] = meta
			},
		},
		{
			name: "client tool empty fields",
			mutate: func(m map[string]WorkerGroupMeta, _ *[]string) {
				meta := m[WorkerGroupFiles]
				meta.ClientTools[0].Name = ""
				m[WorkerGroupFiles] = meta
			},
		},
		{
			name: "client tool not in whitelist",
			mutate: func(m map[string]WorkerGroupMeta, _ *[]string) {
				meta := m[WorkerGroupBrowser]
				meta.ClientTools = append(meta.ClientTools, WorkerClientToolMeta{ServerName: "fs", Name: "fs", ShortDesc: "x"})
				m[WorkerGroupBrowser] = meta
			},
		},
		{
			name: "whitelist key without display tool",
			mutate: func(m map[string]WorkerGroupMeta, _ *[]string) {
				meta := m[WorkerGroupBrowser]
				meta.ClientTools = meta.ClientTools[:1]
				m[WorkerGroupBrowser] = meta
			},
		},
		{
			name: "client tools without whitelist",
			mutate: func(m map[string]WorkerGroupMeta, _ *[]string) {
				meta := m[WorkerGroupContent]
				meta.ClientTools = []WorkerClientToolMeta{{ServerName: "fs", Name: "fs", ShortDesc: "x"}}
				m[WorkerGroupContent] = meta
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			metas := cloneWorkerGroupMetas()
			order := append([]string(nil), WorkerGroupOrder...)
			tc.mutate(metas, &order)
			if err := validateWorkerGroupMetas(order, metas); err == nil {
				t.Fatal("expected validation error for bad metadata")
			}
		})
	}
}

func TestValidateCatalogAndValidateAll(t *testing.T) {
	t.Run("valid full and hidden tool pass", func(t *testing.T) {
		reg := productionLikeRegistry([]string{"document", "html", "image", "web", "profile", "unified_search", "message_search", "get_summary", "event"})
		reg.HideTool("profile")
		reg.ValidateAll()
	})
	t.Run("web missing is allowed", func(t *testing.T) {
		reg := productionLikeRegistry([]string{"document", "html", "image"})
		reg.ValidateAll()
		if got := reg.WorkerToolsForGroups([]string{WorkerGroupContent}); !slices.Equal(got, []string{"document", "html", "image"}) {
			t.Fatalf("content groups without web = %v", got)
		}
	})
	t.Run("expose_tools skipped", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(&governanceStubTool{name: "expose_tools", fns: stubSchema("enable")})
		reg.Register(newGroupedStub("ok", "ok", nil, "fn"))
		reg.ValidateAll()
	})
	t.Run("tool without catalog panics", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(&mockOrderTool{name: "nocat", fns: []FuncSchema{{Name: "fn"}}})
		expectPanicContains(t, reg.ValidateCatalog, "must implement CatalogProvider")
	})
	t.Run("hidden tool without catalog panics", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(&mockOrderTool{name: "hidden_bad", fns: []FuncSchema{{Name: "fn"}}})
		reg.HideTool("hidden_bad")
		expectPanicContains(t, reg.ValidateCatalog, "must implement CatalogProvider")
	})
	t.Run("empty short desc panics", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(&governanceStubTool{name: "x", fns: stubSchema("fn"), catalog: &CatalogEntry{ShortDesc: "   "}})
		expectPanicContains(t, reg.ValidateCatalog, "ShortDesc is empty")
	})
	t.Run("undefined funcs panic", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(&governanceStubTool{name: "x", fns: stubSchema("fn"), catalog: &CatalogEntry{ShortDesc: "x", Funcs: []string{"missing"}}})
		expectPanicContains(t, reg.ValidateCatalog, "references undefined function")
	})
	t.Run("unknown group panics", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(newGroupedStub("x", "x", []string{"bogus"}, "fn"))
		expectPanicContains(t, reg.ValidateCatalog, "unknown worker group")
	})
	t.Run("empty group name panics", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(newGroupedStub("x", "x", []string{""}, "fn"))
		expectPanicContains(t, reg.ValidateCatalog, "unknown worker group")
	})
	t.Run("duplicate group panics", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(newGroupedStub("x", "x", []string{WorkerGroupContent, WorkerGroupContent}, "fn"))
		expectPanicContains(t, reg.ValidateCatalog, "duplicate worker group")
	})
	t.Run("late registered bad groups panics on second ValidateAll", func(t *testing.T) {
		reg := productionLikeRegistry([]string{"document", "html", "image"})
		reg.ValidateAll()
		reg.Register(newGroupedStub("late_bad", "x", []string{"bogus"}, "fn"))
		expectPanicContains(t, reg.ValidateAll, "unknown worker group")
	})
	t.Run("ValidateAll covers NativeFC violation", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(&governanceStubTool{name: "bad_native", fns: stubSchema("a__b"), catalog: &CatalogEntry{ShortDesc: "x"}})
		expectPanicContains(t, reg.ValidateAll, "reserved separator")
	})
	t.Run("ValidateAll covers ReadOnlyFuncs violation", func(t *testing.T) {
		reg := NewRegistry()
		reg.Register(&governanceStubTool{
			name: "bad_ro", fns: stubSchema("fn"),
			ro:      map[string]bool{"missing": true},
			catalog: &CatalogEntry{ShortDesc: "x"},
		})
		expectPanicContains(t, reg.ValidateAll, "ReadOnlyFuncs references undefined function")
	})
}

func TestWorkerToolsForGroups(t *testing.T) {
	all := []string{"document", "html", "image", "web", "profile", "unified_search", "message_search", "get_summary", "event"}
	reg := productionLikeRegistry(all)
	reg.HideTool("profile")

	gotContent := reg.WorkerToolsForGroups([]string{WorkerGroupContent})
	if want := []string{"document", "html", "image", "web"}; !slices.Equal(gotContent, want) {
		t.Errorf("content = %v, want %v", gotContent, want)
	}
	gotRetrieval := reg.WorkerToolsForGroups([]string{WorkerGroupRetrieval})
	if want := []string{"event", "get_summary", "message_search", "profile", "unified_search"}; !slices.Equal(gotRetrieval, want) {
		t.Errorf("retrieval = %v, want %v", gotRetrieval, want)
	}
	if got := reg.WorkerToolsForGroups([]string{WorkerGroupBrowser}); !slices.Equal(got, []string{"web"}) {
		t.Errorf("browser = %v, want [web]", got)
	}
	if got := reg.WorkerToolsForGroups([]string{WorkerGroupFiles}); len(got) != 0 {
		t.Errorf("files = %v, want empty", got)
	}
	gotUnion := reg.WorkerToolsForGroups([]string{WorkerGroupContent, WorkerGroupBrowser})
	if want := []string{"document", "html", "image", "web"}; !slices.Equal(gotUnion, want) {
		t.Errorf("content+browser = %v, want %v", gotUnion, want)
	}
	if got := reg.WorkerToolsForGroups([]string{"unknown"}); len(got) != 0 {
		t.Errorf("unknown group = %v, want empty", got)
	}
	if got := reg.WorkerToolsForGroups(nil); len(got) != 0 {
		t.Errorf("nil groups = %v, want empty", got)
	}
	if !slices.Equal(reg.WorkerToolsForGroups([]string{WorkerGroupRetrieval}), reg.WorkerToolsForGroups([]string{WorkerGroupRetrieval})) {
		t.Error("repeated calls should be deterministic")
	}

	// 未注册 web：自然缺席、不 panic
	noWeb := productionLikeRegistry([]string{"document", "html", "image"})
	if got := noWeb.WorkerToolsForGroups([]string{WorkerGroupContent}); !slices.Equal(got, []string{"document", "html", "image"}) {
		t.Errorf("content without web = %v", got)
	}
	if got := noWeb.WorkerGroupServerTools(WorkerGroupBrowser); len(got) != 0 {
		t.Errorf("browser without web = %v, want empty", got)
	}

	// 未实现 CatalogProvider 或 Catalog() visible=false 的工具跳过
	partial := NewRegistry()
	partial.Register(&mockOrderTool{name: "plain", fns: []FuncSchema{{Name: "fn"}}})
	partial.Register(&governanceStubTool{name: "hidden_catalog", fns: stubSchema("fn")})
	partial.Register(newGroupedStub("real", "real", []string{WorkerGroupContent}, "fn"))
	if got := partial.WorkerToolsForGroups([]string{WorkerGroupContent}); !slices.Equal(got, []string{"real"}) {
		t.Errorf("partial groups = %v, want [real]", got)
	}

	// WorkerGroupServerTools 与单组 WorkerToolsForGroups 一致
	for _, g := range WorkerGroupOrder {
		if a, b := reg.WorkerGroupServerTools(g), reg.WorkerToolsForGroups([]string{g}); !slices.Equal(a, b) {
			t.Errorf("WorkerGroupServerTools(%s) = %v, want %v", g, a, b)
		}
	}
	if got := reg.WorkerGroupServerTools("unknown"); len(got) != 0 {
		t.Errorf("WorkerGroupServerTools(unknown) = %v", got)
	}

	// nil receiver 必须 panic（仅 WorkerCapabilityCatalog 返回空串）
	var nilReg *Registry
	expectPanicContains(t, func() { nilReg.WorkerToolsForGroups([]string{WorkerGroupContent}) }, "nil Registry")
	expectPanicContains(t, func() { nilReg.WorkerGroupServerTools(WorkerGroupContent) }, "nil Registry")
	if got := nilReg.WorkerCapabilityCatalog(); got != "" {
		t.Errorf("nil registry catalog = %q, want empty", got)
	}
}

func TestWorkerCapabilityCatalogGolden(t *testing.T) {
	all := []string{"document", "html", "image", "web", "profile", "unified_search", "message_search", "get_summary", "event"}
	reg := productionLikeRegistry(all)
	got := reg.WorkerCapabilityCatalog()
	want := expectedWorkerCatalogGolden()
	if got != want {
		t.Fatalf("catalog mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
	if strings.Contains(got, "主循环不直接持有这些工具") {
		t.Error("catalog must not claim main loop has no direct tools")
	}
	for _, banned := range []string{"get_document", "semantic_search", "create", "Funcs", "Others"} {
		if strings.Contains(got, banned) {
			t.Errorf("catalog leaks function/schema detail %q", banned)
		}
	}
	if strings.Count(got, "- web：同 content") != 1 {
		t.Errorf("web dedupe row should appear once: %s", got)
	}
	if !strings.Contains(got, "- web：联网。搜索网页 / 抓取网页正文（DeepSeek 官方 Search/Fetch）。") {
		t.Error("content group should carry web's full ShortDesc")
	}

	// 注册顺序不影响输出；重复调用字节一致
	rev := []string{"event", "get_summary", "message_search", "profile", "unified_search", "web", "image", "html", "document"}
	reg2 := productionLikeRegistry(rev)
	if got2 := reg2.WorkerCapabilityCatalog(); got2 != want {
		t.Errorf("catalog depends on registration order:\n%s", got2)
	}
	if reg2.WorkerCapabilityCatalog() != got {
		t.Error("catalog is not byte-stable across calls")
	}
}

func TestWorkerCapabilityCatalog_ConditionalHiddenAndEmpty(t *testing.T) {
	t.Run("web missing", func(t *testing.T) {
		reg := productionLikeRegistry([]string{"document", "html", "image", "profile", "unified_search", "message_search", "get_summary", "event"})
		got := reg.WorkerCapabilityCatalog()
		if strings.Contains(got, "- web：") {
			t.Errorf("web row should be absent when web unregistered:\n%s", got)
		}
		for _, want := range []string{"- document：", "- html：", "- image：", "- browser：网页交互/标签页", "- ui.ask_user：验证码/登录墙等用户介入"} {
			if !strings.Contains(got, want) {
				t.Errorf("catalog missing %q:\n%s", want, got)
			}
		}
	})

	t.Run("hidden profile still listed", func(t *testing.T) {
		reg := productionLikeRegistry([]string{"profile", "unified_search"})
		reg.HideTool("profile")
		got := reg.WorkerCapabilityCatalog()
		if !strings.Contains(got, "- profile：用户画像。") {
			t.Errorf("hidden profile should still be listed:\n%s", got)
		}
		if !slices.Contains(reg.WorkerToolsForGroups([]string{WorkerGroupRetrieval}), "profile") {
			t.Error("hidden profile should still be in retrieval worker toolset")
		}
	})

	t.Run("empty registry renders only static client groups", func(t *testing.T) {
		got := NewRegistry().WorkerCapabilityCatalog()
		for _, banned := range []string{"#### content", "#### retrieval", "- ：", "- \n"} {
			if strings.Contains(got, banned) {
				t.Errorf("empty registry catalog should not contain %q:\n%s", banned, got)
			}
		}
		for _, want := range []string{
			"### 通过 task 使用的工具组",
			"#### files（本地文件与命令，需 Mac 客户端在线）",
			"- fs：本地文件 glob/grep/read/write/edit",
			"- shell：本地命令 run",
			"#### browser（网页交互与用户介入，需 Mac 客户端在线）",
			"- browser：网页交互/标签页",
			"- ui.ask_user：验证码/登录墙等用户介入",
		} {
			if !strings.Contains(got, want) {
				t.Errorf("empty registry catalog missing %q:\n%s", want, got)
			}
		}
		if strings.HasSuffix(got, "\n") {
			t.Errorf("catalog should not end with newline: %q", got)
		}
	})
}

func TestWorkerCapabilityCatalog_AutoSyncWithToolMetadata(t *testing.T) {
	reg := productionLikeRegistry([]string{"document", "html"})
	stub := newGroupedStub("foo", "新能力", []string{WorkerGroupContent}, "fn")
	reg.Register(stub)
	got := reg.WorkerCapabilityCatalog()
	if !strings.Contains(got, "- foo：新能力") {
		t.Fatalf("new tool not auto-synced into catalog:\n%s", got)
	}
	if strings.Index(got, "- document：") > strings.Index(got, "- foo：") || strings.Index(got, "- foo：新能力") > strings.Index(got, "- html：") {
		t.Errorf("foo should be sorted between document and html:\n%s", got)
	}
	if !slices.Contains(reg.WorkerToolsForGroups([]string{WorkerGroupContent}), "foo") {
		t.Error("new tool not auto-synced into worker toolset")
	}

	stub.catalog.ShortDesc = "改过的能力"
	if got := reg.WorkerCapabilityCatalog(); !strings.Contains(got, "- foo：改过的能力") {
		t.Errorf("short desc change not reflected:\n%s", got)
	}

	stub.catalog.Groups = nil
	if got := reg.WorkerCapabilityCatalog(); strings.Contains(got, "- foo：") {
		t.Errorf("cleared groups should remove catalog row:\n%s", got)
	}
	if slices.Contains(reg.WorkerToolsForGroups([]string{WorkerGroupContent}), "foo") {
		t.Error("cleared groups should remove worker toolset entry")
	}

	stub.catalog.Groups = []string{"bogus"}
	expectPanicContains(t, reg.ValidateCatalog, "unknown worker group")
}

func TestWrappersPreserveWorkerGroups(t *testing.T) {
	inner := &governanceStubTool{
		name:    "wrapped",
		fns:     stubSchema("fn"),
		catalog: &CatalogEntry{ShortDesc: "wrapped desc", Funcs: []string{"fn"}, Groups: []string{WorkerGroupContent}},
	}
	wrappers := []struct {
		name string
		w    Tool
	}{
		{"logging", NewLoggingWrapper(inner, logtest.New(t))},
		{"projection", NewProjectionWrapper(inner, nil)},
		{"raw_content", NewRawContentWrapper(inner, newFakeRawStore(), nil)},
	}
	for _, tc := range wrappers {
		t.Run(tc.name, func(t *testing.T) {
			provider, ok := tc.w.(CatalogProvider)
			if !ok {
				t.Fatalf("%s wrapper must implement CatalogProvider", tc.name)
			}
			entry, visible := provider.Catalog()
			if !visible || entry.ShortDesc != "wrapped desc" || !slices.Equal(entry.Groups, []string{WorkerGroupContent}) {
				t.Fatalf("%s wrapper catalog = %+v, %v", tc.name, entry, visible)
			}
			reg := NewRegistry()
			reg.Register(tc.w)
			if got := reg.WorkerToolsForGroups([]string{WorkerGroupContent}); !slices.Equal(got, []string{"wrapped"}) {
				t.Errorf("%s wrapper not discovered by WorkerToolsForGroups: %v", tc.name, got)
			}
			if got := reg.WorkerCapabilityCatalog(); !strings.Contains(got, "- wrapped：wrapped desc") {
				t.Errorf("%s wrapper catalog missing from capability catalog:\n%s", tc.name, got)
			}
		})
	}
}
