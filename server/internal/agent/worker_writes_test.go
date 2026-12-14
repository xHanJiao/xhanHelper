package agent

import (
	"encoding/json"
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
	if w.Tags != "" {
		t.Errorf("update 显式清空标签应生效: %q", w.Tags)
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
