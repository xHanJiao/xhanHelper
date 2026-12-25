package promptbuilder

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

type catalogFakeTool struct {
	name      string
	shortDesc string
	groups    []string
	fns       []string
	ro        map[string]bool
}

func (f *catalogFakeTool) Name() string        { return f.name }
func (f *catalogFakeTool) Description() string { return "fake tool desc for " + f.name }
func (f *catalogFakeTool) Functions() []tool.FuncSchema {
	out := make([]tool.FuncSchema, len(f.fns))
	for i, fn := range f.fns {
		out[i] = tool.FuncSchema{
			Name:        fn,
			Description: "fake fn description secret_param",
			Parameters: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"secret_param": map[string]interface{}{"type": "string", "description": "secret param desc"},
				},
			},
		}
	}
	return out
}
func (f *catalogFakeTool) ReadOnlyFuncs() map[string]bool { return f.ro }
func (f *catalogFakeTool) Execute(_ *tool.ExecuteContext, _ string, _ json.RawMessage) *tool.Result {
	return &tool.Result{Success: true}
}
func (f *catalogFakeTool) Catalog() (tool.CatalogEntry, bool) {
	return tool.CatalogEntry{ShortDesc: f.shortDesc, Funcs: f.fns, Groups: f.groups}, true
}

func newCatalogTestRegistry(order []string) *tool.Registry {
	specs := map[string]struct {
		desc   string
		groups []string
		fns    []string
	}{
		"document":       {"doc capability", []string{tool.WorkerGroupContent}, []string{"get_document", "update_document", "query_documents", "list_documents", "list_tags", "push_card"}},
		"html":           {"html capability", []string{tool.WorkerGroupContent}, []string{"create", "patch", "list", "list_tags", "push_card"}},
		"image":          {"image capability", []string{tool.WorkerGroupContent}, []string{"list_images", "search_images"}},
		"web":            {"web capability", []string{tool.WorkerGroupContent, tool.WorkerGroupBrowser}, []string{"search", "fetch"}},
		"profile":        {"profile capability", []string{tool.WorkerGroupRetrieval}, []string{"get"}},
		"unified_search": {"search capability", []string{tool.WorkerGroupRetrieval}, []string{"semantic_search"}},
		"message_search": {"message capability", []string{tool.WorkerGroupRetrieval}, []string{"search_by_time"}},
		"get_summary":    {"summary capability", []string{tool.WorkerGroupRetrieval}, []string{"get_summary"}},
		"event":          {"event capability", []string{tool.WorkerGroupRetrieval}, []string{"get"}},
	}
	reg := tool.NewRegistry()
	for _, name := range order {
		sp := specs[name]
		ro := make(map[string]bool)
		for _, fn := range tool.MainLoopPartialFuncs[name] {
			ro[fn] = true
		}
		reg.Register(&catalogFakeTool{name: name, shortDesc: sp.desc, groups: sp.groups, fns: sp.fns, ro: ro})
	}
	return reg
}

func expectedToolSection() string {
	return strings.Join([]string{
		"## 工具使用",
		"",
		"工具定义已随请求体（原生 function calling）下发，按定义直接调用。",
		"",
		"### 通过 task 使用的工具组",
		"",
		"以下列出的工具可通过 `task` 的 `tools` 参数按指定工具组调用：brief 写清目标、要用的工具与期望产出（如 html 页面 → artifact_id）。主循环请求体里已直接提供的工具（如 event）可直接调用，不必派 task。",
		"",
		"主循环已直接下发（可直接调用，不必派 task）：document.query_documents、document.list_documents、document.list_tags、document.push_card；html.list、html.list_tags、html.push_card；image.list_images、image.search_images",
		"",
		"#### content（文档 / HTML / 联网 / 找图）",
		"",
		"- document：doc capability",
		"- html：html capability",
		"- image：image capability",
		"- web：web capability",
		"",
		"#### retrieval（画像 / 记忆 / 历史 / 事件检索）",
		"",
		"- event：event capability",
		"- get_summary：summary capability",
		"- message_search：message capability",
		"- profile：profile capability",
		"- unified_search：search capability",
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
		"",
		"事件查询/关注可直接用 event 工具（需要多轮深挖时再派 task(tools=[\"retrieval\"])）。",
		"回复时直接输出纯文本即可，**严禁在文本中输出 JSON 格式内容**。如需调用工具，必须使用函数调用接口。",
	}, "\n")
}

func extractToolSection(t *testing.T, prompt string) string {
	t.Helper()
	start := strings.Index(prompt, "## 工具使用")
	if start < 0 {
		t.Fatalf("prompt missing ## 工具使用:\n%s", prompt)
	}
	rest := prompt[start:]
	end := strings.Index(rest, "\n## 子任务优先")
	if end < 0 {
		t.Fatalf("prompt missing ## 子任务优先 after tool section:\n%s", prompt)
	}
	return rest[:end]
}

func TestToolCatalogSectionFullRender(t *testing.T) {
	all := []string{"document", "html", "image", "web", "profile", "unified_search", "message_search", "get_summary", "event"}
	b := NewPromptBuilder("base", newCatalogTestRegistry(all), nil, true)
	res, err := b.Build(context.Background(), BuildOptions{Mode: model.ConvModeWork})
	if err != nil {
		t.Fatal(err)
	}
	if got, want := extractToolSection(t, res.Prompt), expectedToolSection(); got != want {
		t.Fatalf("tool section mismatch:\n--- got ---\n%s\n--- want ---\n%s", got, want)
	}
	toolIdx := strings.Index(res.Prompt, "## 工具使用")
	for _, title := range []string{"## 子任务优先", "## 事件全貌", "## 用户信息深挖"} {
		idx := strings.Index(res.Prompt, title)
		if idx < 0 || idx < toolIdx {
			t.Errorf("section %q should come after ## 工具使用", title)
		}
	}
	if strings.Count(res.Prompt, "事件查询/关注可直接用 event 工具") != 1 {
		t.Error("event direct-call guidance should appear exactly once (catalog tail)")
	}
}

func TestToolCatalogPlanWorkAndStability(t *testing.T) {
	all := []string{"document", "html", "image", "web", "profile", "unified_search", "message_search", "get_summary", "event"}
	ctx := context.Background()
	b := NewPromptBuilder("base", newCatalogTestRegistry(all), nil, true)

	work, err := b.Build(ctx, BuildOptions{Mode: model.ConvModeWork})
	if err != nil {
		t.Fatal(err)
	}
	plan, err := b.Build(ctx, BuildOptions{Mode: model.ConvModePlan})
	if err != nil {
		t.Fatal(err)
	}
	if work.Prompt != plan.Prompt {
		t.Fatal("plan/work system prompt must be byte-identical")
	}
	again, err := b.Build(ctx, BuildOptions{Mode: model.ConvModeWork})
	if err != nil || again.Prompt != work.Prompt {
		t.Fatal("repeated Build must be byte-identical")
	}
	brief, err := b.Build(ctx, BuildOptions{Mode: model.ConvModeWork, BriefAnswer: true})
	if err != nil {
		t.Fatal(err)
	}
	if extractToolSection(t, brief.Prompt) != extractToolSection(t, work.Prompt) {
		t.Error("BriefAnswer should not change tool catalog section bytes")
	}
	if !strings.Contains(brief.Prompt, "## 回答长度") {
		t.Error("BriefAnswer should still add the answer length section")
	}

	reversed := []string{"event", "get_summary", "message_search", "profile", "unified_search", "web", "image", "html", "document"}
	b2 := NewPromptBuilder("base", newCatalogTestRegistry(reversed), nil, true)
	out2, err := b2.Build(ctx, BuildOptions{Mode: model.ConvModeWork})
	if err != nil {
		t.Fatal(err)
	}
	if extractToolSection(t, out2.Prompt) != extractToolSection(t, work.Prompt) {
		t.Error("tool section must not depend on registration order")
	}
}

func TestToolCatalogNilAndEmptyRegistry(t *testing.T) {
	ctx := context.Background()
	t.Run("nil registry", func(t *testing.T) {
		b := NewPromptBuilder("base", nil, nil, false)
		res, err := b.Build(ctx, BuildOptions{Mode: model.ConvModeWork})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(res.Prompt, "### 通过 task 使用的工具组") {
			t.Error("nil registry should not render worker capability catalog")
		}
		for _, want := range []string{"工具定义已随请求体", "严禁在文本中输出 JSON 格式内容", "函数调用接口"} {
			if !strings.Contains(res.Prompt, want) {
				t.Errorf("nil registry prompt missing %q", want)
			}
		}
		plan, err := b.Build(ctx, BuildOptions{Mode: model.ConvModePlan})
		if err != nil || plan.Prompt != res.Prompt {
			t.Fatal("nil registry plan/work prompt should still be identical")
		}
	})
	t.Run("empty registry", func(t *testing.T) {
		b := NewPromptBuilder("base", tool.NewRegistry(), nil, false)
		res, err := b.Build(ctx, BuildOptions{Mode: model.ConvModeWork})
		if err != nil {
			t.Fatal(err)
		}
		section := extractToolSection(t, res.Prompt)
		for _, want := range []string{
			"### 通过 task 使用的工具组",
			"#### files（本地文件与命令，需 Mac 客户端在线）",
			"- fs：本地文件 glob/grep/read/write/edit",
			"- shell：本地命令 run",
			"#### browser（网页交互与用户介入，需 Mac 客户端在线）",
			"- browser：网页交互/标签页",
			"- ui.ask_user：验证码/登录墙等用户介入",
			"事件查询/关注可直接用 event 工具",
		} {
			if !strings.Contains(section, want) {
				t.Errorf("empty registry section missing %q:\n%s", want, section)
			}
		}
		for _, banned := range []string{"#### content", "#### retrieval", "- ：", "- \n"} {
			if strings.Contains(section, banned) {
				t.Errorf("empty registry section should not contain %q:\n%s", banned, section)
			}
		}
	})
}

func TestToolCatalogNoSchemaOrFunctionLeak(t *testing.T) {
	b := NewPromptBuilder("base", newCatalogTestRegistry([]string{"document", "html", "event"}), nil, false)
	res, err := b.Build(context.Background(), BuildOptions{Mode: model.ConvModeWork})
	if err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"get_document", "update_document", "create", "patch", "search_by_time", "secret_param", "fake fn description"} {
		if strings.Contains(res.Prompt, banned) {
			t.Errorf("prompt leaked function/schema detail %q", banned)
		}
	}
	if strings.Contains(res.Prompt, "主循环不直接持有这些工具") {
		t.Error("prompt should not contain the contradictory old intro")
	}
}

func TestSubagentPriorityRuleDelegatesCapabilitiesToCatalog(t *testing.T) {
	for _, banned := range []string{"改文档 / 改 HTML", "联网调研", "content：文档 / HTML", "浏览器交互：task", "事件查询/关注可直接用 event 工具（get/list/search/enable）"} {
		if strings.Contains(subagentPriorityRule, banned) {
			t.Errorf("subagentPriorityRule should not hand-maintain capability mapping %q", banned)
		}
	}
	for _, want := range []string{"「工具使用」目录", "task(tools=", "一次写进 tools", "browser.list_tabs", "task_id", "worker_result"} {
		if !strings.Contains(subagentPriorityRule, want) {
			t.Errorf("subagentPriorityRule missing operational rule %q", want)
		}
	}
	taskTool := tool.NewTaskTool(nil, 20, 600, 40, 1800)
	desc := taskTool.Description()
	for _, want := range []string{"content / retrieval / files / browser", "「工具使用」目录", "需要 macOS 客户端在线", "预声明工具组", "一次声明"} {
		if !strings.Contains(desc, want) {
			t.Errorf("task Description missing %q", want)
		}
	}
	for _, banned := range []string{
		"content：文档 / HTML", "改文档 / HTML / 网页调研",
		"查用户自身信息（画像/记忆/历史/事件）做多轮深挖",
		"本地文件大范围探索 / 长命令 / 就地修改",
		"需要浏览器交互或用户处理验证码",
	} {
		if strings.Contains(desc, banned) {
			t.Errorf("task Description should not hand-maintain capability enumeration %q", banned)
		}
	}
	entry, ok := taskTool.Catalog()
	if !ok || !strings.Contains(entry.ShortDesc, "content / retrieval / files / browser") {
		t.Errorf("task Catalog ShortDesc should keep group list: %+v %v", entry, ok)
	}
	if len(entry.Groups) != 0 {
		t.Errorf("task should not belong to worker groups: %v", entry.Groups)
	}
}
