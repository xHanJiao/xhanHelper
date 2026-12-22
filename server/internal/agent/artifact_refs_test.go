package agent

import (
	"encoding/json"
	"testing"

	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

// 只有「出卡」的 html create / patch / push_card 才挂卡：get 的 outline / block / full 也带
// artifact_id，但读一下不该在聊天里多一张卡；其他工具的 push_card 不是 artifact。
func TestArtifactRefsFromResultsCreatePatchPush(t *testing.T) {
	data, err := json.Marshal(map[string]string{
		"artifact_id": "a1", "type": "html", "title": "10.18 手账", "summary": "一周记录",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	pushData, err := json.Marshal(map[string]any{
		"artifact_id": "a1", "type": "html", "title": "10.18 手账", "summary": "一周记录",
	})
	if err != nil {
		t.Fatalf("marshal push: %v", err)
	}
	results := []toolExecResult{
		{tc: tool.ToolCall{Tool: "html", Function: "create"}, result: &tool.Result{Success: true, Data: data}},
		{tc: tool.ToolCall{Tool: "html", Function: "get"}, result: &tool.Result{Success: true, Data: data}},
		{tc: tool.ToolCall{Tool: "html", Function: "list"}, result: &tool.Result{Success: true, Data: data}},
		{tc: tool.ToolCall{Tool: "html", Function: "patch"}, result: &tool.Result{Success: true, Data: data}},
		{tc: tool.ToolCall{Tool: "html", Function: "push_card"}, result: &tool.Result{Success: true, Data: pushData}},
		{tc: tool.ToolCall{Tool: "document", Function: "create"}, result: &tool.Result{Success: true, Data: data}},
		{tc: tool.ToolCall{Tool: "document", Function: "push_card"}, result: &tool.Result{Success: true, Data: json.RawMessage(`{"id":"d1","title":"文档","tags":"","preview":"p"}`)}},
		{tc: tool.ToolCall{Tool: "bookkeeping", Function: "push_card"}, result: &tool.Result{Success: true, Data: json.RawMessage(`{"id":"b1","item":"x","amount":1}`)}},
		{tc: tool.ToolCall{Tool: "record_memory", Function: "push_card"}, result: &tool.Result{Success: true, Data: json.RawMessage(`{"id":"m1","topic":"t","memory_value":"v"}`)}},
		{tc: tool.ToolCall{Tool: "html", Function: "create"}, result: &tool.Result{Success: false}},
		{tc: tool.ToolCall{Tool: "html", Function: "push_card"}, result: &tool.Result{Success: false, Data: pushData}},
	}
	refs := artifactRefsFromResults(results)
	if len(refs) != 3 {
		t.Fatalf("只该有 create + patch + push_card 三条，实际 %d: %+v", len(refs), refs)
	}
	for _, r := range refs {
		if r.ID != "a1" || r.Type != "html" {
			t.Fatalf("引用不对: %+v", r)
		}
		if r.Title != "10.18 手账" || r.Summary != "一周记录" {
			t.Fatalf("标题摘要应带出（done 事件要用）: %+v", r)
		}
	}
}

// 一轮里 patch 同一页多次只留一张卡，标题以最后一次为准。
func TestMergeArtifactRefsDedupeByID(t *testing.T) {
	old := []model.ArtifactRef{{ID: "a1", Type: "html", Title: "旧标题"}}
	got := mergeArtifactRefs(old, []model.ArtifactRef{
		{ID: "a2", Type: "html", Title: "第二页"},
		{ID: "a1", Type: "html", Title: "新标题"},
	})
	if len(got) != 2 {
		t.Fatalf("应去重成 2 条，实际 %d: %+v", len(got), got)
	}
	if got[0].ID != "a1" || got[0].Title != "新标题" {
		t.Fatalf("a1 应被覆盖且留在首位: %+v", got)
	}
	if got[1].ID != "a2" {
		t.Fatalf("顺序应保持首次出现: %+v", got)
	}
}

// 落库只存 id/type：标题摘要改动不该把消息表写脏。
func TestCompactArtifactRefsDropsTitleSummary(t *testing.T) {
	got := compactArtifactRefs([]model.ArtifactRef{{ID: "a1", Type: "html", Title: "t", Summary: "s"}})
	if len(got) != 1 || got[0].ID != "a1" || got[0].Title != "" || got[0].Summary != "" {
		t.Fatalf("应只保留 id/type: %+v", got)
	}
}

// task 里 worker 写的灵阅页也要挂卡；文档写不产生 artifacts。
func TestArtifactRefsFromResultsTaskWrites(t *testing.T) {
	results := []toolExecResult{{
		tc: tool.ToolCall{Tool: "task", Function: "run"},
		result: &tool.Result{
			Success: true,
			Data:    json.RawMessage(`{"result":"<worker_result/>"}`),
			Writes: []tool.WorkerWrite{
				{Kind: "html", ID: "a1", Action: "created", Title: "页", Summary: "摘要"},
				{Kind: "html", ID: "a2", Action: "pushed", Title: "推的页", Summary: "推摘要"},
				{Kind: "document", ID: "d1", Action: "updated", Title: "文档"},
				{Kind: "document", ID: "d2", Action: "pushed", Title: "推文档"},
				{Kind: "html", ID: ""},
			},
		},
	}}
	refs := artifactRefsFromResults(results)
	if len(refs) != 2 {
		t.Fatalf("只该有 html 两张卡，实际 %d: %+v", len(refs), refs)
	}
	if refs[0].ID != "a1" || refs[0].Type != "html" || refs[0].Title != "页" || refs[0].Summary != "摘要" {
		t.Fatalf("引用不对: %+v", refs[0])
	}
	if refs[1].ID != "a2" || refs[1].Type != "html" || refs[1].Title != "推的页" || refs[1].Summary != "推摘要" {
		t.Fatalf("pushed 引用不对: %+v", refs[1])
	}
}
