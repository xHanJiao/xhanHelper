package agent

import (
	"context"
	"strings"
	"testing"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/tool"
)

func TestMainLoopServerToolWhitelistPartialFuncs(t *testing.T) {
	allowed := [][2]string{
		{"task", "run"},
		{"event", "get"},
		{"document", "query_documents"},
		{"document", "list_documents"},
		{"document", "list_tags"},
		{"document", "push_card"},
		{"html", "list"},
		{"html", "list_tags"},
		{"html", "push_card"},
		{"bookkeeping", "push_card"},
		{"record_memory", "push_card"},
		{"image", "list_images"},
		{"image", "search_images"},
	}
	for _, c := range allowed {
		if !mainLoopAllowsServerTool(c[0], c[1]) {
			t.Errorf("%s.%s should be allowed", c[0], c[1])
		}
	}
	denied := [][2]string{
		{"document", "get_document"},
		{"document", "create_document"},
		{"document", "list_annotations"},
		{"html", "get"},
		{"html", "patch"},
		{"html", "delete"},
		{"web", "search"},
		{"unified_search", "semantic_search"},
		{"note", "semantic_search"},
	}
	for _, c := range denied {
		if mainLoopAllowsServerTool(c[0], c[1]) {
			t.Errorf("%s.%s should be denied", c[0], c[1])
		}
	}
}

func TestMainLoopGuardAllowsPartialFuncsAndBlocksOthers(t *testing.T) {
	reg := tool.NewRegistry()
	reg.Register(&ephemeralMockTool{
		name: "document",
		fns:  []string{"query_documents", "list_documents", "list_tags", "push_card", "get_document", "create_document"},
		readOnly: map[string]bool{
			"query_documents": true, "list_documents": true, "list_tags": true, "push_card": true, "get_document": true,
		},
		catalog: &tool.CatalogEntry{ShortDesc: "doc", Groups: []string{tool.WorkerGroupContent}},
	})
	reg.Register(&ephemeralMockTool{
		name: "html",
		fns:  []string{"list", "list_tags", "push_card", "get", "patch", "create"},
		readOnly: map[string]bool{
			"list": true, "list_tags": true, "push_card": true, "get": true,
		},
		catalog: &tool.CatalogEntry{ShortDesc: "html", Groups: []string{tool.WorkerGroupContent}},
	})
	reg.Register(&ephemeralMockTool{
		name: "bookkeeping", fns: []string{"query_bills", "create_bill", "push_card"},
		readOnly: map[string]bool{"query_bills": true, "push_card": true},
	})
	reg.Register(&ephemeralMockTool{
		name: "record_memory", fns: []string{"record_memory", "push_card"},
		readOnly: map[string]bool{"push_card": true},
	})
	o := &Orchestrator{registry: reg, enforceMainLoopTools: true}
	events := make(chan *llm.StreamEvent, 16)
	clientIdx := map[string]bool{}
	results := o.executeConcurrently(context.Background(), events, "u1", "c1", "t1", reg,
		[]tool.ToolCall{
			{Tool: "document", Function: "list_documents"},
			{Tool: "document", Function: "create_document"},
			{Tool: "document", Function: "push_card"},
			{Tool: "html", Function: "push_card"},
			{Tool: "html", Function: "patch"},
			{Tool: "bookkeeping", Function: "push_card"},
			{Tool: "record_memory", Function: "push_card"},
		}, clientIdx, &reactState{}, model.ConvModeWork, nil)
	if results[0].result == nil || !results[0].result.Success {
		t.Fatalf("whitelisted partial func should run: %+v", results[0].result)
	}
	if results[1].result == nil || results[1].result.Success || !strings.Contains(results[1].result.Error, "主循环无权调用工具") || !strings.Contains(results[1].result.Error, "task worker") {
		t.Fatalf("non-whitelisted func should be blocked with task hint: %+v", results[1].result)
	}
	for _, i := range []int{2, 3, 5, 6} {
		if results[i].result == nil || !results[i].result.Success {
			t.Errorf("push_card call %d should be allowed: %+v", i, results[i].result)
		}
	}
	if results[4].result == nil || results[4].result.Success || !strings.Contains(results[4].result.Error, "主循环无权调用工具") {
		t.Errorf("html.patch should be blocked by main-loop guard: %+v", results[4].result)
	}
}
