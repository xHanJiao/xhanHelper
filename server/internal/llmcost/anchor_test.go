package llmcost

import (
	"context"
	"testing"
)

func TestTurnAnchor_BasicAndDetach(t *testing.T) {
	parent := WithTurnAnchor(context.Background(), "msg-1")
	if got := TurnAnchorFromContext(parent); got != "msg-1" {
		t.Fatalf("TurnAnchorFromContext = %q, want msg-1", got)
	}
	detached := DetachTurnAnchor(parent)
	if got := TurnAnchorFromContext(detached); got != "" {
		t.Fatalf("detached anchor = %q, want empty", got)
	}
	// 不影响父 ctx
	if got := TurnAnchorFromContext(parent); got != "msg-1" {
		t.Fatalf("parent anchor changed: %q", got)
	}
	// nil-safe
	if got := TurnAnchorFromContext(nil); got != "" {
		t.Fatalf("nil ctx anchor = %q, want empty", got)
	}
	if DetachTurnAnchor(nil) != nil {
		t.Fatal("DetachTurnAnchor(nil) should stay nil")
	}
	// 无锚点 ctx 调 Detach 返回原 ctx
	bg := context.Background()
	if DetachTurnAnchor(bg) != bg {
		t.Fatal("DetachTurnAnchor without anchor should return original ctx")
	}
}

func TestTurnAnchor_PreservedAcrossScenarioReplacement(t *testing.T) {
	ctx := WithTurnAnchor(context.Background(), "msg-2")
	ctx = WithScenario(ctx, SubReActLoop, ScenarioSpec{UserID: "u1", ConvID: "c1"})
	ctx = WithScenario(ctx, SubRecordMemory, ScenarioSpec{UserID: "u1", ConvID: "c1"})
	if got := TurnAnchorFromContext(ctx); got != "msg-2" {
		t.Fatalf("anchor lost after WithScenario: %q", got)
	}
	if sc, ok := ScenarioFromContext(ctx); !ok || sc.SubCategory != SubRecordMemory {
		t.Fatalf("scenario = %+v ok=%v", sc, ok)
	}
}
