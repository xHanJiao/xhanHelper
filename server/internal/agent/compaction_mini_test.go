package agent

import (
	"context"
	"testing"

	"xhan-helper/internal/llm"
)

func TestMiniReAct_RecordsFinalRequest(t *testing.T) {
	reg := registryWithUnifiedSearch()
	mock := &syncMockLLM{responses: []llm.Message{{Content: "最终结论"}}}
	m := NewMiniReAct(&MiniReActConfig{
		Client:        mock,
		Tools:         reg.GetLLMToolsFiltered([]string{"unified_search"}),
		ToolRegistry:  reg,
		SystemPrompt:  "WORKER-SYS",
		UserID:        "u1",
		ConvID:        "sub-1",
		Caller:        "test",
		MaxIterations: 8,
	})
	res, err := m.Run(context.Background(), "任务 brief")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.FinalContent != "最终结论" {
		t.Fatalf("final content=%q want 最终结论", res.FinalContent)
	}
	if len(mock.reqs) != 1 {
		t.Fatalf("expected 1 request, got %d", len(mock.reqs))
	}
	req := mock.reqs[0]
	if req.SystemPrompt != "WORKER-SYS" || len(req.Tools) != 1 {
		t.Fatalf("request fields wrong: sys=%q tools=%d", req.SystemPrompt, len(req.Tools))
	}
	if len(req.Messages) != 1 || req.Messages[0].Role != "user" || req.Messages[0].Content != "任务 brief" {
		t.Fatalf("request messages wrong: %+v", req.Messages)
	}
}

func TestMiniReAct_FinalRoundRequestKeepsToolsAndSyntheticMessage(t *testing.T) {
	reg := registryWithUnifiedSearch()
	// MaxIterations=1 → 主循环 0 轮，直接强制收敛轮
	mock := &syncMockLLM{responses: []llm.Message{{Content: "收敛总结"}}}
	m := NewMiniReAct(&MiniReActConfig{
		Client:        mock,
		Tools:         reg.GetLLMToolsFiltered([]string{"unified_search"}),
		ToolRegistry:  reg,
		SystemPrompt:  "SYS",
		UserID:        "u1",
		MaxIterations: 1,
		Caller:        "test",
	})
	res, err := m.Run(context.Background(), "brief")
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if res.FinalContent != "收敛总结" {
		t.Fatalf("final content=%q want 收敛总结", res.FinalContent)
	}
	if len(mock.reqs) != 1 {
		t.Fatalf("expected 1 final round request, got %d", len(mock.reqs))
	}
	req := mock.reqs[0]
	if len(req.Tools) != 1 {
		t.Fatalf("final round request should keep tools, got %d", len(req.Tools))
	}
	if len(req.Messages) != 2 || req.Messages[1].Content != genericFinalRoundPrompt {
		t.Fatalf("final round request should keep synthetic message: %+v", req.Messages)
	}
}
