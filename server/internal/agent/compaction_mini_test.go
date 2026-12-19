package agent

import (
	"context"
	"testing"

	"xhan-helper/internal/llm"
)

// worker MiniReAct 完成时必须留下最后一轮实际请求快照与最终 assistant（供自动压缩 warm 复用）。
func TestMiniReAct_CapturesFinalSnapshot(t *testing.T) {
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
	if res.finalSnapshot == nil || res.finalAssistant == nil {
		t.Fatal("final snapshot/assistant not captured")
	}
	snap := res.finalSnapshot
	if snap.SystemPrompt != "WORKER-SYS" || snap.Client != mock || len(snap.Tools) != 1 {
		t.Fatalf("snapshot fields wrong: sys=%q tools=%d", snap.SystemPrompt, len(snap.Tools))
	}
	if len(snap.Messages) != 1 || snap.Messages[0].Role != "user" || snap.Messages[0].Content != "任务 brief" {
		t.Fatalf("snapshot messages wrong: %+v", snap.Messages)
	}
	if res.finalAssistant.Role != "assistant" || res.finalAssistant.Content != "最终结论" {
		t.Fatalf("final assistant wrong: %+v", res.finalAssistant)
	}
	if len(mock.reqs) != 1 || mock.reqs[0].SystemPrompt != "WORKER-SYS" {
		t.Fatalf("request recorded wrong: %+v", mock.reqs)
	}
}

// 强制收敛轮快照保持 tools 与普通轮一致 + synthetic 消息。
func TestMiniReAct_FinalRoundSnapshotKeepsTools(t *testing.T) {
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
	if res.finalSnapshot == nil {
		t.Fatal("missing final round snapshot")
	}
	if len(res.finalSnapshot.Tools) != 1 {
		t.Fatalf("finalRound snapshot should keep tools, got %d", len(res.finalSnapshot.Tools))
	}
	msgs := res.finalSnapshot.Messages
	if len(msgs) != 2 || msgs[1].Content != genericFinalRoundPrompt {
		t.Fatalf("finalRound snapshot should keep synthetic message: %+v", msgs)
	}
}
