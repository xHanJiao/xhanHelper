package agent

import (
	"encoding/json"
	"log"
	"slices"
	"strings"
	"testing"

	"xhan-helper/internal/tool"
)

func writeLog(toolName, fn, args, data string) ToolCallLog {
	return ToolCallLog{
		Tool:     toolName,
		Function: fn,
		Args:     json.RawMessage(args),
		Result:   &tool.Result{Success: true, Data: json.RawMessage(data)},
	}
}

// 文档 create + update 同 id 合并成一条：action 以后写为准，update 的标题/标签/摘要覆盖 create。
func TestCollectWorkerWrites_DocumentCreateUpdateMerge(t *testing.T) {
	logs := []ToolCallLog{
		writeLog("document", "get_document", `{}`, `{"id":"d1","content":"old"}`), // 读操作不出卡
		writeLog("document", "create_document",
			`{"title":"手工测试","content":"HAND_TEST_1214","tags":"测试，草稿"}`,
			`{"id":"d1","title":"手工测试"}`),
		writeLog("document", "update_document",
			`{"id":"d1","content":"..."}`,
			`{"id":"d1","title":"手工测试 1214","tags":"","preview":"HAND_TEST_1214\n\n追加段落"}`),
	}
	writes := collectWorkerWrites(logs)
	if len(writes) != 1 {
		t.Fatalf("应合并成 1 条，got %d: %+v", len(writes), writes)
	}
	w := writes[0]
	if w.Kind != "document" || w.ID != "d1" || w.Action != "updated" {
		t.Fatalf("kind/id/action 不对: %+v", w)
	}
	if w.Title != "手工测试 1214" {
		t.Errorf("update 的标题应覆盖: %q", w.Title)
	}
	if w.Tags == nil || *w.Tags != "" {
		t.Errorf("update 显式清空标签应生效且保留空串: %v", w.Tags)
	}
	if w.Preview != "HAND_TEST_1214 追加段落" {
		t.Errorf("preview 应折叠空白并取 update 值: %q", w.Preview)
	}
}

// 灵阅 create + patch 同 id 合并成一条，标题摘要以 patch 为准；读操作不出现。
func TestCollectWorkerWrites_HTMLCreatePatchMerge(t *testing.T) {
	logs := []ToolCallLog{
		writeLog("html", "list_tags", `{}`, `{"tags":["测试"]}`),
		writeLog("html", "create", `{"title":"页","summary":"初版"}`,
			`{"artifact_id":"a1","type":"html","title":"页","summary":"初版"}`),
		writeLog("html", "patch", `{"artifact_id":"a1"}`,
			`{"artifact_id":"a1","title":"页 2","summary":"改版"}`),
	}
	writes := collectWorkerWrites(logs)
	if len(writes) != 1 {
		t.Fatalf("应合并成 1 条，got %d: %+v", len(writes), writes)
	}
	w := writes[0]
	if w.Kind != "html" || w.ID != "a1" || w.Action != "updated" {
		t.Fatalf("kind/id/action 不对: %+v", w)
	}
	if w.Title != "页 2" || w.Summary != "改版" {
		t.Errorf("patch 的标题摘要应覆盖: %+v", w)
	}
}

// 失败的写、无法解析的结果、读操作都不能出卡。
func TestCollectWorkerWrites_SkipsReadsFailuresAndBadJSON(t *testing.T) {
	logs := []ToolCallLog{
		writeLog("document", "list", `{}`, `{"items":[]}`),
		writeLog("html", "get", `{"artifact_id":"a1"}`, `{"artifact_id":"a1"}`),
		{Tool: "document", Function: "create_document", Args: json.RawMessage(`{}`),
			Result: &tool.Result{Success: false, Error: "boom"}},
		{Tool: "html", Function: "create", Args: json.RawMessage(`{}`),
			Result: &tool.Result{Success: true, Data: json.RawMessage(`not json`)}},
	}
	if writes := collectWorkerWrites(logs); len(writes) != 0 {
		t.Fatalf("不该出卡: %+v", writes)
	}
}

// 单任务最多 20 个目标，超出丢弃并继续（不 panic、不截断已有）。
func TestCollectWorkerWrites_CapsAt20(t *testing.T) {
	logs := make([]ToolCallLog, 0, 25)
	for i := 0; i < 25; i++ {
		logs = append(logs, writeLog("document", "update_document", `{}`,
			`{"id":"d`+string(rune('a'+i))+`","title":"文档"}`))
	}
	writes := collectWorkerWrites(logs)
	if len(writes) != workerWriteMax {
		t.Fatalf("应截到 %d 条，got %d", workerWriteMax, len(writes))
	}
}

// 显式清空标签经 JSON 后必须是 "tags":""，不能被 omitempty 吃掉（客户端靠它区分「清空」与「没带」）。
func TestWorkerWriteTagsEmptySurvivesJSON(t *testing.T) {
	empty := ""
	b, err := json.Marshal([]tool.WorkerWrite{{Kind: "document", ID: "d1", Tags: &empty}})
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatal(err)
	}
	v, ok := got[0]["tags"]
	if !ok || v != "" {
		t.Fatalf(`空标签应序列化为 "tags":"": %s`, b)
	}
}

// patch 只改标签、summary 为空时，不能把 create 带出的摘要清空。
func TestCollectWorkerWrites_EmptyPatchSummaryKeepsOld(t *testing.T) {
	logs := []ToolCallLog{
		writeLog("html", "create", `{}`,
			`{"artifact_id":"a1","title":"页","summary":"初版"}`),
		writeLog("html", "patch", `{}`,
			`{"artifact_id":"a1","title":"页","summary":""}`),
	}
	writes := collectWorkerWrites(logs)
	if len(writes) != 1 || writes[0].Summary != "初版" {
		t.Fatalf("空 summary 不应清掉旧值: %+v", writes)
	}
}

// preview 折叠空白并截 200 字，避免把整篇正文塞进 SSE。
func TestWorkerPreview_CollapsesAndTruncates(t *testing.T) {
	if got := workerPreview("  a \n\n b\t c  "); got != "a b c" {
		t.Errorf("应折叠空白: %q", got)
	}
	long := strings.Repeat("字", 300)
	got := workerPreview(long)
	if !strings.HasSuffix(got, "...") {
		t.Errorf("超长应补省略号: %q", got[:20])
	}
	if n := len([]rune(got)); n != workerWritePreviewMax+3 {
		t.Errorf("应截到 %d 字 + ...，got %d", workerWritePreviewMax, n)
	}
}

// T-WW-01：document.push_card 提炼权威字段，空 tags 保留非 nil，preview 走 workerPreview。
func TestCollectWorkerWrites_DocumentPushCard(t *testing.T) {
	writes := collectWorkerWrites([]ToolCallLog{
		writeLog("document", "push_card", `{"id":"d1"}`,
			`{"id":"d1","title":"旧文","tags":"a，b","preview":"摘要\n 多行"}`),
	})
	if len(writes) != 1 {
		t.Fatalf("want 1 write, got %d: %+v", len(writes), writes)
	}
	w := writes[0]
	if w.Kind != "document" || w.ID != "d1" || w.Action != "pushed" {
		t.Fatalf("kind/id/action wrong: %+v", w)
	}
	if w.Title != "旧文" {
		t.Errorf("title = %q", w.Title)
	}
	if w.Tags == nil || *w.Tags != "a，b" {
		t.Errorf("tags = %v, want a，b", w.Tags)
	}
	if w.Preview != "摘要 多行" {
		t.Errorf("preview should collapse whitespace: %q", w.Preview)
	}

	empty := collectWorkerWrites([]ToolCallLog{
		writeLog("document", "push_card", `{"id":"d1"}`,
			`{"id":"d1","title":"无标签","tags":"","preview":"短"}`),
	})
	if len(empty) != 1 || empty[0].Tags == nil || *empty[0].Tags != "" {
		t.Fatalf("empty tags must stay non-nil empty string: %+v", empty)
	}
	b, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"tags":""`) {
		t.Errorf(`empty tags must serialize as "tags":"": %s`, b)
	}

	long := collectWorkerWrites([]ToolCallLog{
		writeLog("document", "push_card", `{"id":"d1"}`,
			`{"id":"d1","title":"长","tags":"x","preview":"`+strings.Repeat("字", 260)+`"}`),
	})
	if len(long) != 1 || !strings.HasSuffix(long[0].Preview, "...") {
		t.Fatalf("long preview should be truncated with ...: %+v", long)
	}
	if n := len([]rune(long[0].Preview)); n != workerWritePreviewMax+3 {
		t.Errorf("long preview runes = %d, want %d", n, workerWritePreviewMax+3)
	}
}

// T-WW-02：html.push_card 提炼。
func TestCollectWorkerWrites_HTMLPushCard(t *testing.T) {
	writes := collectWorkerWrites([]ToolCallLog{
		writeLog("html", "push_card", `{"artifact_id":"a1"}`,
			`{"artifact_id":"a1","type":"html","title":"页","summary":"摘要"}`),
	})
	if len(writes) != 1 || writes[0].Kind != "html" || writes[0].ID != "a1" ||
		writes[0].Action != "pushed" || writes[0].Title != "页" || writes[0].Summary != "摘要" {
		t.Fatalf("unexpected html push write: %+v", writes)
	}

	emptySummary := collectWorkerWrites([]ToolCallLog{
		writeLog("html", "push_card", `{"artifact_id":"a2"}`,
			`{"artifact_id":"a2","type":"html","title":"页","summary":""}`),
	})
	if len(emptySummary) != 1 || emptySummary[0].Summary != "" || emptySummary[0].Action != "pushed" {
		t.Fatalf("empty summary should not crash or drop write: %+v", emptySummary)
	}
}

// T-WW-03：失败结果 / 坏 JSON / 缺 id / 非 push 读函数都不产出 write。
func TestCollectWorkerWrites_PushBadInputSkipped(t *testing.T) {
	logs := []ToolCallLog{
		{Tool: "document", Function: "push_card", Args: json.RawMessage(`{"id":"d1"}`),
			Result: &tool.Result{Success: false, Error: "not found"}},
		writeLog("document", "push_card", `{}`, `not json`),
		writeLog("document", "push_card", `{}`, `{"title":"缺 id"}`),
		writeLog("document", "push_card", `{}`, `{"id":"","title":"空 id"}`),
		writeLog("html", "push_card", `{}`, `{"title":"缺 artifact_id"}`),
		writeLog("html", "push_card", `{}`, `{"artifact_id":""}`),
		writeLog("html", "push_card", `{}`, `not json`),
		writeLog("document", "query_documents", `{}`, `{"documents":[{"id":"d1"}]}`),
		writeLog("html", "list", `{}`, `{"items":[{"artifact_id":"a1"}]}`),
	}
	if writes := collectWorkerWrites(logs); len(writes) != 0 {
		t.Fatalf("bad inputs should not produce writes: %+v", writes)
	}

	// create/update 的缺失/坏输入分支：只跳过对应条目，不 panic、不吞成功写。
	logs = []ToolCallLog{
		// create args 坏 JSON：只丢 preview/tags，仍按 data 产出卡片。
		writeLog("document", "create_document", `not json`, `{"id":"d-badargs","title":"合法"}`),
		writeLog("document", "create_document", `{}`, `not json`),
		writeLog("document", "create_document", `{}`, `{"title":"缺 id"}`),
		writeLog("document", "update_document", `{}`, `not json`),
		writeLog("document", "update_document", `{}`, `{"title":"缺 id"}`),
	}
	writes := collectWorkerWrites(logs)
	if len(writes) != 1 || writes[0].ID != "d-badargs" || writes[0].Title != "合法" || writes[0].Action != "created" {
		t.Fatalf("bad create/update inputs should only keep valid write: %+v", writes)
	}
}

// T-WW-04：合并序列 create→push / push→update / push→patch / push→push。
func TestCollectWorkerWrites_PushMergeSequences(t *testing.T) {
	t.Run("document create then push uses push authoritative fields", func(t *testing.T) {
		writes := collectWorkerWrites([]ToolCallLog{
			writeLog("document", "create_document", `{"title":"初稿","content":"正文","tags":"旧"}`,
				`{"id":"d1","title":"初稿"}`),
			writeLog("document", "push_card", `{"id":"d1"}`,
				`{"id":"d1","title":"权威标题","tags":"新,标签","preview":"权威摘要"}`),
		})
		if len(writes) != 1 || writes[0].Action != "pushed" || writes[0].Title != "权威标题" ||
			writes[0].Tags == nil || *writes[0].Tags != "新,标签" || writes[0].Preview != "权威摘要" {
			t.Fatalf("create→push merge wrong: %+v", writes)
		}
	})

	t.Run("document push then update uses update fields", func(t *testing.T) {
		writes := collectWorkerWrites([]ToolCallLog{
			writeLog("document", "push_card", `{"id":"d1"}`,
				`{"id":"d1","title":"旧","tags":"旧","preview":"旧摘要"}`),
			writeLog("document", "update_document", `{"id":"d1"}`,
				`{"id":"d1","title":"新","tags":"新","preview":"新摘要"}`),
		})
		if len(writes) != 1 || writes[0].Action != "updated" || writes[0].Title != "新" ||
			writes[0].Tags == nil || *writes[0].Tags != "新" || writes[0].Preview != "新摘要" {
			t.Fatalf("push→update merge wrong: %+v", writes)
		}
	})

	t.Run("document push then push later wins", func(t *testing.T) {
		writes := collectWorkerWrites([]ToolCallLog{
			writeLog("document", "push_card", `{}`,
				`{"id":"d1","title":"第一次","tags":"a","preview":"一"}`),
			writeLog("document", "push_card", `{}`,
				`{"id":"d1","title":"第二次","tags":"","preview":"二"}`),
		})
		if len(writes) != 1 || writes[0].Action != "pushed" || writes[0].Title != "第二次" ||
			writes[0].Tags == nil || *writes[0].Tags != "" || writes[0].Preview != "二" {
			t.Fatalf("push→push merge wrong: %+v", writes)
		}
	})

	t.Run("html create then push uses push action and fields", func(t *testing.T) {
		writes := collectWorkerWrites([]ToolCallLog{
			writeLog("html", "create", `{}`, `{"artifact_id":"a1","title":"旧页","summary":"旧摘要"}`),
			writeLog("html", "push_card", `{}`, `{"artifact_id":"a1","title":"权威页","summary":"权威摘要"}`),
		})
		if len(writes) != 1 || writes[0].Action != "pushed" || writes[0].Title != "权威页" || writes[0].Summary != "权威摘要" {
			t.Fatalf("html create→push wrong: %+v", writes)
		}
	})

	t.Run("html push then patch uses patch fields and keeps old summary when patch empty", func(t *testing.T) {
		writes := collectWorkerWrites([]ToolCallLog{
			writeLog("html", "push_card", `{}`, `{"artifact_id":"a1","title":"旧页","summary":"旧摘要"}`),
			writeLog("html", "patch", `{}`, `{"artifact_id":"a1","title":"新页","summary":""}`),
		})
		if len(writes) != 1 || writes[0].Action != "updated" || writes[0].Title != "新页" || writes[0].Summary != "旧摘要" {
			t.Fatalf("html push→patch wrong: %+v", writes)
		}
	})
}

// T-WW-05：配额分池——真实写 20、纯 push 10，merge 后筛选，真实写不被 push 挤掉。
func TestCollectWorkerWrites_PushQuotaPools(t *testing.T) {
	if workerWriteMax != 20 || workerPushMax != 10 {
		t.Fatalf("quota constants = %d/%d, want 20/10", workerWriteMax, workerPushMax)
	}

	t.Run("20 pushes then 1 real write keeps write and caps pushes at 10", func(t *testing.T) {
		logs := make([]ToolCallLog, 0, 21)
		for i := 0; i < 20; i++ {
			id := "p" + string(rune('a'+i))
			logs = append(logs, writeLog("document", "push_card", `{}`,
				`{"id":"`+id+`","title":"推","tags":"","preview":"x"}`))
		}
		logs = append(logs, writeLog("document", "update_document", `{}`,
			`{"id":"real","title":"真写","tags":"","preview":"y"}`))
		var buf strings.Builder
		old := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(old)

		writes := collectWorkerWrites(logs)
		if len(writes) != workerPushMax+1 {
			t.Fatalf("want %d writes (10 pushes + 1 real), got %d: %+v", workerPushMax+1, len(writes), writes)
		}
		foundReal := false
		pushes := 0
		for _, w := range writes {
			if w.ID == "real" {
				foundReal = true
				if w.Action != "updated" {
					t.Errorf("real write action = %q", w.Action)
				}
				continue
			}
			if w.Action == "pushed" {
				pushes++
			}
		}
		if !foundReal {
			t.Error("real write must survive pushes")
		}
		if pushes != workerPushMax {
			t.Errorf("pushes kept = %d, want %d", pushes, workerPushMax)
		}
		// 首次出现前 10 保留。
		for i := 0; i < workerPushMax; i++ {
			wantID := "p" + string(rune('a'+i))
			if writes[i].ID != wantID || writes[i].Action != "pushed" {
				t.Errorf("push[%d] = %s/%s, want %s/pushed", i, writes[i].ID, writes[i].Action, wantID)
			}
		}
		if !strings.Contains(buf.String(), "push cap reached (10)") {
			t.Errorf("overflow drop should be logged: %q", buf.String())
		}
	})

	t.Run("25 pure pushes cap at 10", func(t *testing.T) {
		logs := make([]ToolCallLog, 0, 25)
		for i := 0; i < 25; i++ {
			id := "p" + string(rune('a'+i))
			logs = append(logs, writeLog("html", "push_card", `{}`,
				`{"artifact_id":"`+id+`","title":"页","summary":"s"}`))
		}
		var buf strings.Builder
		old := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(old)
		writes := collectWorkerWrites(logs)
		if len(writes) != workerPushMax {
			t.Fatalf("25 pushes should cap at %d, got %d", workerPushMax, len(writes))
		}
		if !strings.Contains(buf.String(), "push cap reached (10)") {
			t.Errorf("expected push cap log, got %q", buf.String())
		}
	})

	t.Run("write then push same id counts to write pool", func(t *testing.T) {
		logs := make([]ToolCallLog, 0, 40)
		for i := 0; i < 20; i++ {
			id := "w" + string(rune('a'+i))
			logs = append(logs,
				writeLog("document", "create_document", `{"title":"t","content":"c","tags":"t"}`,
					`{"id":"`+id+`","title":"t"}`),
				writeLog("document", "push_card", `{}`,
					`{"id":"`+id+`","title":"t2","tags":"","preview":"p"}`),
			)
		}
		writes := collectWorkerWrites(logs)
		if len(writes) != 20 {
			t.Fatalf("20 write→push ids should all stay in write pool, got %d", len(writes))
		}
		for _, w := range writes {
			if w.Action != "pushed" {
				t.Errorf("merged action should be last push: %+v", w)
			}
		}
	})

	t.Run("10 pure pushes plus 20 real writes all kept", func(t *testing.T) {
		logs := make([]ToolCallLog, 0, 30)
		for i := 0; i < 10; i++ {
			id := "p" + string(rune('a'+i))
			logs = append(logs, writeLog("html", "push_card", `{}`,
				`{"artifact_id":"`+id+`","title":"页","summary":"s"}`))
		}
		for i := 0; i < 20; i++ {
			id := "w" + string(rune('a'+i))
			logs = append(logs, writeLog("html", "patch", `{}`,
				`{"artifact_id":"`+id+`","title":"页","summary":"s"}`))
		}
		writes := collectWorkerWrites(logs)
		if len(writes) != 30 {
			t.Fatalf("10 pushes + 20 writes should all be kept, got %d", len(writes))
		}
	})
}

// T-WW-06：Wire 协议 JSON 带 action=pushed。
func TestWorkerWritePushedActionJSON(t *testing.T) {
	b, err := json.Marshal(tool.WorkerWrite{Kind: "html", ID: "a1", Action: "pushed"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"action":"pushed"`) {
		t.Errorf("pushed action missing in JSON: %s", b)
	}
}

// T-WW-07：worker 引导文案与 content 组工具面（含 push_card，不含 bookkeeping/record_memory）。
func TestWorkerPushCardGuidanceAndToolSurface(t *testing.T) {
	for _, sub := range []string{
		"document.push_card",
		"html.push_card",
		"不要为了出卡去修改内容或新建页面",
	} {
		if !strings.Contains(contentPlaybook, sub) {
			t.Errorf("contentPlaybook missing %q", sub)
		}
	}
	reg := tool.NewRegistry()
	reg.Register(&ephemeralMockTool{
		name: "document", fns: []string{"get_document", "push_card", "create_document"},
		catalog: &tool.CatalogEntry{ShortDesc: "doc", Groups: []string{tool.WorkerGroupContent}},
	})
	reg.Register(&ephemeralMockTool{
		name: "html", fns: []string{"create", "push_card"},
		catalog: &tool.CatalogEntry{ShortDesc: "html", Groups: []string{tool.WorkerGroupContent}},
	})
	reg.Register(&ephemeralMockTool{
		name: "bookkeeping", fns: []string{"create_bill", "push_card"},
		catalog: &tool.CatalogEntry{ShortDesc: "bill"},
	})
	reg.Register(&ephemeralMockTool{
		name: "record_memory", fns: []string{"record_memory", "push_card"},
		catalog: &tool.CatalogEntry{ShortDesc: "mem"},
	})
	ts, err := buildWorkerToolset([]string{tool.WorkerGroupContent}, nil, nil, reg, true)
	if err != nil {
		t.Fatalf("buildWorkerToolset: %v", err)
	}
	byTool := map[string][]string{}
	for _, d := range ts.defs {
		fns := make([]string, len(d.Functions))
		for i, f := range d.Functions {
			fns[i] = f.Name
		}
		byTool[d.Name] = fns
	}
	if fns := byTool["document"]; !slices.Contains(fns, "push_card") {
		t.Errorf("document worker defs missing push_card: %v", fns)
	}
	if fns := byTool["html"]; !slices.Contains(fns, "push_card") {
		t.Errorf("html worker defs missing push_card: %v", fns)
	}
	if _, ok := byTool["bookkeeping"]; ok {
		t.Error("worker content toolset must not include bookkeeping")
	}
	if _, ok := byTool["record_memory"]; ok {
		t.Error("worker content toolset must not include record_memory")
	}
}
