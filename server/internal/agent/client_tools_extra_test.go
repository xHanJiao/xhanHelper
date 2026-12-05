package agent

import (
	"encoding/json"
	"strings"
	"testing"

	"xhan-helper/internal/app"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/tool"
)

func TestSanitizeGroupDescription(t *testing.T) {
	if got := sanitizeGroupDescription("a\r\nb\rc\nd"); got != "a b c d" {
		t.Fatalf("newlines not normalized: %q", got)
	}
	long := strings.Repeat("字", maxClientToolGroupDescRunes+7)
	got := sanitizeGroupDescription(long)
	if len([]rune(got)) != maxClientToolGroupDescRunes {
		t.Fatalf("expected truncation to %d runes, got %d", maxClientToolGroupDescRunes, len([]rune(got)))
	}
}

func TestClientToolGroupMapAndInfos(t *testing.T) {
	if got := clientToolGroupMap(nil); got != nil {
		t.Fatalf("nil infos should return nil, got %+v", got)
	}
	infos := []tool.ClientToolInfo{
		{ServerName: "browser", Name: "navigate"},
		{ServerName: "browser", Name: "click"},
		{ServerName: "", Name: "skip"},
		{ServerName: "fs", Name: ""},
	}
	m := clientToolGroupMap(infos)
	if len(m) != 1 || !m["browser"]["navigate"] || !m["browser"]["click"] {
		t.Fatalf("unexpected group map: %+v", m)
	}

	if got := toToolClientInfos(nil); got != nil {
		t.Fatalf("nil input should return nil, got %+v", got)
	}
	converted := toToolClientInfos([]ClientTool{{
		ServerName: "browser", Name: "navigate", Description: "打开网页",
		Parameters: map[string]interface{}{"type": "object"}, IsReadOnly: true,
	}})
	if len(converted) != 1 || converted[0].ServerName != "browser" || converted[0].Name != "navigate" ||
		converted[0].Description != "打开网页" || !converted[0].IsReadOnly {
		t.Fatalf("unexpected conversion: %+v", converted)
	}
}

func TestNewChunkBuilderAndConceptService(t *testing.T) {
	cb := NewChunkBuilder(&app.Infra{}, nil, nil, []string{"memory", "note"})
	if cb == nil || !cb.disabledParents["memory"] || !cb.disabledParents["note"] {
		t.Fatalf("disabled parents not set: %+v", cb)
	}
	cb = NewChunkBuilder(&app.Infra{}, nil, nil, nil)
	if cb.disabledParents != nil {
		t.Fatalf("nil disabled list should keep map nil: %+v", cb.disabledParents)
	}

	svc := NewConceptEmbedService(&app.Infra{Embedder: (*llm.Embedder)(nil)}, nil, nil)
	if svc == nil || svc.conceptRepo != nil || svc.embeddingRepo != nil {
		t.Fatalf("unexpected service: %+v", svc)
	}
}

func TestWriteFuncAction(t *testing.T) {
	cases := map[string]string{
		"save_memory": "add", "update_memory": "update", "delete_memory": "delete",
		"delete_note": "delete", "search_memory": "none",
	}
	for fn, want := range cases {
		if got := writeFuncAction(fn); got != want {
			t.Errorf("writeFuncAction(%q) = %q, want %q", fn, got, want)
		}
	}
}

func TestMiniReAct_LogToolCallLogAndEmitDone(t *testing.T) {
	m := &MiniReAct{caller: "test"}
	m.logToolCallLog(nil)
	m.logToolCallLog([]ToolCallLog{
		{Tool: "memory", Function: "save_memory", Args: json.RawMessage(`{"x":1}`), Result: &tool.Result{Success: true}},
		{Tool: "memory", Function: "update_memory", Args: json.RawMessage(`{"x":2}`), Result: &tool.Result{Success: false}},
	})

	var got []*llm.StreamEvent
	m.onEvent = func(evt *llm.StreamEvent) bool {
		got = append(got, evt)
		return true
	}
	m.emitDone(&MiniReActResult{Iterations: 2, ToolCalls: 1})
	if len(got) != 1 || got[0].Type != MiniReactEventDone {
		t.Fatalf("unexpected emit: %+v", got)
	}
	var payload struct {
		Iterations int `json:"iterations"`
		ToolCalls  int `json:"tool_calls"`
	}
	if err := json.Unmarshal([]byte(got[0].Content), &payload); err != nil || payload.Iterations != 2 || payload.ToolCalls != 1 {
		t.Fatalf("unexpected done payload: %s (%v)", got[0].Content, err)
	}

	// onEvent nil → emit no-op，不 panic。
	m.onEvent = nil
	m.emitDone(&MiniReActResult{})
}
