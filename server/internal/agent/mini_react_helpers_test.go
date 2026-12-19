package agent

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/tool"
)

func TestMiniReAct_MergeHelpers(t *testing.T) {
	// mergeToolDefs：added 为空 / 新工具追加 / 已有工具补缺失函数（不重复）
	if got := mergeToolDefs(nil, nil); got != nil {
		t.Fatalf("nil added should return existing: %+v", got)
	}
	existing := []llm.ToolDefinition{
		{Name: "a", Functions: []llm.FuncDef{{Name: "f1"}}},
	}
	added := []llm.ToolDefinition{
		{Name: "a", Functions: []llm.FuncDef{{Name: "f1"}, {Name: "f2"}}},
		{Name: "b", Functions: []llm.FuncDef{{Name: "g"}}},
	}
	merged := mergeToolDefs(existing, added)
	if len(merged) != 2 || len(merged[0].Functions) != 2 || merged[1].Name != "b" {
		t.Fatalf("mergeToolDefs wrong: %+v", merged)
	}

	// mergeAllowedTools：空 / 新建 map / 已有 nil 优先 / 函数并集去重
	m := &MiniReAct{}
	m.mergeAllowedTools(nil)
	if m.subAgent.AllowedTools != nil {
		t.Fatal("empty added should not init map")
	}
	m.mergeAllowedTools(map[string][]string{"fs": {"read"}})
	if len(m.subAgent.AllowedTools["fs"]) != 1 {
		t.Fatalf("new map branch wrong: %+v", m.subAgent.AllowedTools)
	}
	m.mergeAllowedTools(map[string][]string{"fs": {"read", "glob"}, "shell": {"run"}})
	if len(m.subAgent.AllowedTools["fs"]) != 2 || len(m.subAgent.AllowedTools["shell"]) != 1 {
		t.Fatalf("union branch wrong: %+v", m.subAgent.AllowedTools)
	}
	m.mergeAllowedTools(map[string][]string{"shell": nil})
	if m.subAgent.AllowedTools["shell"] != nil {
		t.Fatalf("nil added should make whole group allowed: %+v", m.subAgent.AllowedTools)
	}
	m2 := &MiniReAct{subAgent: SubAgentExt{AllowedTools: map[string][]string{"browser": nil}}}
	m2.mergeAllowedTools(map[string][]string{"browser": {"open"}})
	if m2.subAgent.AllowedTools["browser"] != nil {
		t.Fatalf("existing nil group should stay nil: %+v", m2.subAgent.AllowedTools)
	}

	// appendClientTools：空 / 去重 / 追加
	existingClient := []ClientTool{{ServerName: "fs", Name: "read"}}
	if got := appendClientTools(existingClient, nil); len(got) != 1 {
		t.Fatalf("nil added should return existing: %+v", got)
	}
	gotClients := appendClientTools(existingClient, []ClientTool{
		{ServerName: "fs", Name: "read"},
		{ServerName: "fs", Name: "glob"},
	})
	if len(gotClients) != 2 || gotClients[1].Name != "glob" {
		t.Fatalf("appendClientTools dedupe wrong: %+v", gotClients)
	}
}

func TestMiniReAct_EnableWorkerToolsErrorsAndSuccess(t *testing.T) {
	reg := registryWithUnifiedSearch()
	var called []string
	m := NewMiniReAct(&MiniReActConfig{
		Client: &syncMockLLM{}, ToolRegistry: reg, Tools: reg.GetLLMToolsFiltered([]string{"unified_search"}),
		SubAgent: SubAgentExt{EnableWorkerTools: func(groups []string) (*workerToolEnable, error) {
			called = groups
			return nil, errors.New("boom")
		}},
	})
	if res := m.enableWorkerTools(tool.ToolCall{Args: json.RawMessage(`{bad`)}); res.Success || !strings.Contains(res.Error, "解析失败") {
		t.Fatalf("bad args should fail: %+v", res)
	}
	if res := m.enableWorkerTools(tool.ToolCall{Args: json.RawMessage(`{"groups":["content"]}`)}); res.Success || !strings.Contains(res.Error, "boom") || len(called) != 1 {
		t.Fatalf("callback error should surface: %+v called=%v", res, called)
	}
	m.subAgent.EnableWorkerTools = func(groups []string) (*workerToolEnable, error) { return nil, nil }
	if res := m.enableWorkerTools(tool.ToolCall{Args: json.RawMessage(`{"groups":["content"]}`)}); res.Success || !strings.Contains(res.Error, "未返回结果") {
		t.Fatalf("nil result should fail: %+v", res)
	}
	m.subAgent.EnableWorkerTools = func(groups []string) (*workerToolEnable, error) {
		return &workerToolEnable{
			defs:        []llm.ToolDefinition{{Name: "newtool", Functions: []llm.FuncDef{{Name: "run"}}}},
			clientTools: []ClientTool{{ServerName: "fs", Name: "read"}},
			allowed:     map[string][]string{"newtool": nil},
			message:     "ok",
		}, nil
	}
	res := m.enableWorkerTools(tool.ToolCall{Args: json.RawMessage(`{"groups":["content"]}`)})
	if !res.Success || !containsToolName(m.tools, "newtool") || m.subAgent.AllowedTools["newtool"] != nil {
		t.Fatalf("success enable wrong: %+v tools=%v allowed=%v", res, toolNames(m.tools), m.subAgent.AllowedTools)
	}
	// marshal 失败分支（message 合法 JSON 不会失败）由成功路径覆盖主要逻辑
}

func TestMiniReAct_TruncateStringAndEmitDone(t *testing.T) {
	if got := truncateStringKeepHeadTail("short", 10); got != "short" {
		t.Fatalf("short string changed: %q", got)
	}
	if got := truncateStringKeepHeadTail("short", 0); got != "short" {
		t.Fatalf("maxLen<=0 should passthrough: %q", got)
	}
	long := strings.Repeat("字", 100)
	got := truncateStringKeepHeadTail(long, 10)
	if !strings.Contains(got, "已截断") || len([]rune(got)) > 50 {
		t.Fatalf("long truncation wrong: %q", got)
	}
	// emitDone with nil callback no panic; with callback captures valid JSON
	m := &MiniReAct{caller: "test"}
	m.emitDone(&MiniReActResult{Iterations: 2, ToolCalls: 1, ToolCallLog: []ToolCallLog{{Tool: "x", Function: "y"}}})
	var captured *llm.StreamEvent
	m.onEvent = func(evt *llm.StreamEvent) bool { captured = evt; return true }
	m.emitDone(&MiniReActResult{Iterations: 1})
	if captured == nil || captured.Type != MiniReactEventDone || !strings.Contains(captured.Content, `"iterations":1`) {
		t.Fatalf("emitDone event wrong: %+v", captured)
	}
}

func TestMiniReAct_CanceledAndRetryError(t *testing.T) {
	// ctx 已取消
	m := NewMiniReAct(&MiniReActConfig{Client: &syncMockLLM{}, ToolRegistry: noopRegistry(), MaxIterations: 2})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := m.Run(ctx, "task"); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx should error: %v", err)
	}
	// 强制轮 retry 失败路径
	reg := registryWithUnifiedSearch()
	client := &syncMockLLM{responses: []llm.Message{
		{ToolCalls: []llm.ToolCall{{ID: "c1", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"x"}`}}}},
		{ToolCalls: []llm.ToolCall{{ID: "cf", Function: llm.ToolCallFunction{Name: "unified_search__semantic_search", Arguments: `{"query":"y"}`}}}},
		// 第三次响应缺失 → retry 返回错误
	}}
	m2 := NewMiniReAct(&MiniReActConfig{
		Client: client, Tools: reg.GetLLMToolsFiltered([]string{"unified_search"}), ToolRegistry: reg,
		MaxIterations: 2, Caller: "test",
	})
	res, err := m2.Run(context.Background(), "task")
	if err == nil || res == nil || !res.TerminatedEarly {
		t.Fatalf("final retry error should surface: res=%+v err=%v", res, err)
	}
}
