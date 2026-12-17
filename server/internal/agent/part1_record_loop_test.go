package agent

import (
	"context"
	"strings"
	"testing"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
)

// 决策循环搜索结果超默认阈值时必须走默认投影（不再有旧 MaxToolResult 截断）：
// 返回 raw_id 指针，Tool 定义里带 raw_content.read 可续读，完整内容落 raw_contents。
func TestRecordDecisionLoop_ProjectsOversizeSearchResult(t *testing.T) {
	f := setupRecordLoopIO(t)
	huge := "杭州旅行计划 " + strings.Repeat("细节", 6000) // > 12000 runes
	f.seedMemory(t, "mem-big", "旅行", huge)
	f.store.Upsert(model.VectorPrefixMemory+"mem-big", []float64{1, 0}, map[string]string{
		"type": model.VectorTypeMemory, "user_id": "u1", "topic": "旅行", "content": "杭州旅行计划",
	})
	mock := &syncMockLLM{responses: []llm.Message{
		{Content: "旅行"}, // nameTopic
		{ToolCalls: []llm.ToolCall{{ID: "call-1", Function: llm.ToolCallFunction{
			Name: "record_search__search_memory_keyword", Arguments: `{"keywords":"杭州"}`,
		}}}},
		{Content: "无需写入"},
	}}
	d := NewRecordDecisionLoop(f.deps, RecordLoopConfig{
		MaxIterations: 6, NeighborThresh: 0.5, NeighborTopK: 5, ConfirmThresh: 0.8,
	}, "inline")
	d.deps.FlashLLM = mock
	if _, err := d.Decide(context.Background(), "u1", "", recordCandidate{Summary: "计划去杭州", Topic: "旅行"}); err != nil {
		t.Fatalf("Decide: %v", err)
	}
	var sawRawTool bool
	for _, req := range mock.reqs {
		for _, td := range req.Tools {
			if td.Name != "raw_content" {
				continue
			}
			for _, fn := range td.Functions {
				if fn.Name == "read" {
					sawRawTool = true
				}
			}
		}
	}
	if !sawRawTool {
		t.Fatal("record loop should expose raw_content.read when RawContent repo is wired")
	}
	var projected bool
	for _, req := range mock.reqs {
		for _, m := range req.Messages {
			if m.Role == "tool" && strings.Contains(m.Content, `"raw_id"`) && strings.Contains(m.Content, `"truncated":true`) {
				if strings.Contains(m.Content, strings.Repeat("细节", 6000)) {
					t.Fatalf("projected tool message must not contain full body")
				}
				projected = true
			}
		}
	}
	if !projected {
		t.Fatal("oversize search result should be projected into raw_id pointer")
	}
	var rows int64
	if err := f.db.Model(&model.RawContent{}).Count(&rows).Error; err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("expected 1 raw_contents row, got %d", rows)
	}
}
