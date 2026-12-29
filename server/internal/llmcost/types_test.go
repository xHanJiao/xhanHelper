package llmcost

import (
	"context"
	"testing"
)

func TestScenarioRegistry_CompleteAndConsistent(t *testing.T) {
	seen := make(map[string]bool, len(AllSubCategories))
	for _, sub := range AllSubCategories {
		if seen[sub] {
			t.Errorf("duplicate sub category in AllSubCategories: %q", sub)
		}
		seen[sub] = true
		meta, ok := scenarioRegistry[sub]
		if !ok {
			t.Errorf("sub category %q missing from scenarioRegistry", sub)
			continue
		}
		switch meta.Category {
		case CategoryMainChat, CategoryPostChat, CategoryReflection, CategoryTool, CategoryAdmin:
		default:
			t.Errorf("sub category %q has invalid category %q", sub, meta.Category)
		}
	}
	for sub := range scenarioRegistry {
		if !seen[sub] {
			t.Errorf("scenarioRegistry has unlisted sub category: %q", sub)
		}
	}
	// TurnScoped 显式声明（本轮归属场景 true，排除/后台场景 false）：覆盖全部登记场景
	turnScoped := map[string]bool{
		SubReActLoop: true, SubVerify: true, SubSubAgentRun: true, SubReminderGen: true, SubRecordMemory: true,
		SubShellExplain: false,
		SubTitle:        false, SubAnnotationReply: false, SubCompaction: false, SubEventAssemble: false,
		SubProfileExtract: false, SubProfileColdStart: false, SubProfileRewrite: false,
		SubSummary: false, SubImageDescribe: false,
		SubThemeDiscoverConv: false, SubThemeDiscoverStats: false, SubThemeAnalyze: false,
		SubStateVerify: false, SubStateUpdate: false,
		SubAgentSummary: false, SubEvalPreLabel: false,
		SubRecordPerson: true, SubPersonBuild: false,
	}
	if len(turnScoped) != len(AllSubCategories) {
		t.Fatalf("turnScoped has %d entries, AllSubCategories has %d", len(turnScoped), len(AllSubCategories))
	}
	for _, sub := range AllSubCategories {
		want, ok := turnScoped[sub]
		if !ok {
			t.Errorf("turnScoped missing sub category %q", sub)
			continue
		}
		if got := scenarioRegistry[sub].TurnScoped; got != want {
			t.Errorf("TurnScoped(%q) = %v, want %v", sub, got, want)
		}
	}
}

func TestWithScenario_UnknownSubPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("WithScenario with unregistered sub should panic")
		}
	}()
	WithScenario(context.Background(), "not_registered", ScenarioSpec{})
}

func TestWithScenario_FieldsAndCategoryFromRegistry(t *testing.T) {
	meta := map[string]interface{}{"k": "v"}
	ctx := WithScenario(context.Background(), SubSubAgentRun, ScenarioSpec{
		UserID: "u1", ConvID: "c1", RefType: "reminder", RefID: "r1", Meta: meta,
	})
	sc, ok := ScenarioFromContext(ctx)
	if !ok {
		t.Fatal("ScenarioFromContext ok=false")
	}
	if sc.Category != CategoryMainChat || sc.SubCategory != SubSubAgentRun {
		t.Errorf("category/sub mismatch: %+v", sc)
	}
	if sc.UserID != "u1" || sc.ConvID != "c1" || sc.RefType != "reminder" || sc.RefID != "r1" || sc.Meta["k"] != "v" {
		t.Errorf("spec fields mismatch: %+v", sc)
	}
	if _, ok := ScenarioFromContext(context.Background()); ok {
		t.Error("background ctx should have no scenario")
	}
	if _, ok := ScenarioFromContext(nil); ok {
		t.Error("nil ctx should have no scenario")
	}
}
