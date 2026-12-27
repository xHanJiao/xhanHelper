package agent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
)

type personTestCoreLoader struct {
	cores  []model.Person
	err    error
	userID string
	limit  int
	calls  int
}

func (l *personTestCoreLoader) ListCoreActive(_ context.Context, userID string, limit int) ([]model.Person, error) {
	l.calls++
	l.userID = userID
	l.limit = limit
	if l.err != nil {
		return nil, l.err
	}
	return l.cores, nil
}

type personTestActiveLoader struct {
	ids    []string
	err    error
	userID string
	calls  int
}

func (l *personTestActiveLoader) ListActivePersonIDs(_ context.Context, userID string) ([]string, error) {
	l.calls++
	l.userID = userID
	if l.err != nil {
		return nil, l.err
	}
	return l.ids, nil
}

func TestNewPromptResourceProvider_NilPersonLoadersPanic(t *testing.T) {
	cases := []struct {
		name   string
		core   CoreRelationLoader
		active PersonActiveLoader
	}{
		{"nil core", nil, &personTestActiveLoader{}},
		{"nil active", &personTestCoreLoader{}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("%s loader must panic", tc.name)
				}
			}()
			NewPromptResourceProvider(nil, nil, tc.core, tc.active, config.DefaultPersonConfig())
		})
	}
	// Valid construction applies defaults.
	p := NewPromptResourceProvider(nil, nil, &personTestCoreLoader{}, &personTestActiveLoader{}, config.PersonConfig{})
	if p == nil || p.personCfg.CoreRelationsMax != config.PersonDefaultCoreRelationsMax {
		t.Fatalf("provider defaults wrong: %+v", p)
	}
}

func TestPromptResourceProvider_BuildDefault_PersonLoaders(t *testing.T) {
	core := &personTestCoreLoader{cores: []model.Person{
		{ID: "p1", Name: "常勇", Circle: "家人", Relation: "弟弟", IsCore: true},
		{ID: "p2", Name: "乐乐", Circle: "朋友", Relation: "朋友"},
	}}
	active := &personTestActiveLoader{ids: []string{"p1"}}
	events := &layoutFakeEventLoader{defaultPkts: []retrieval.ContextPacket{{
		ID: "e1", Type: retrieval.EventSourceName,
		Meta: retrieval.EventMeta{EventID: "e1", Title: "事件", Summary: "摘要", Mode: retrieval.EventModeIndex,
			Memories: []model.UserMemory{{ID: "mem-empty", MemoryValue: " "}}},
	}}}
	// Zero personCfg -> limit <= 0 falls back to default max.
	p := &PromptResourceProvider{coreLoader: core, activeLoader: active, events: events}
	snap, err := p.BuildDefault(context.Background(), promptbuilder.ResourceBuildOptions{UserID: "u1"})
	if err != nil {
		t.Fatalf("BuildDefault: %v", err)
	}
	if core.calls != 1 || core.userID != "u1" || core.limit != config.PersonDefaultCoreRelationsMax {
		t.Fatalf("core loader call wrong: %+v", core)
	}
	if len(snap.CoreRelations) != 2 {
		t.Fatalf("core relations should map all rows: %+v", snap.CoreRelations)
	}
	if c := snap.CoreRelations[0]; c.ID != "p1" || c.Name != "常勇" || c.Circle != "家人" || c.Relation != "弟弟" {
		t.Errorf("core relation fields wrong: %+v", c)
	}
	if c := snap.CoreRelations[1]; c.ID != "p2" || c.Name != "乐乐" || c.Circle != "朋友" || c.Relation != "朋友" {
		t.Errorf("second core relation fields wrong: %+v", c)
	}
	if active.calls != 1 || active.userID != "u1" || !snap.ActivePersonIDsLoaded ||
		len(snap.ActivePersonIDs) != 1 || snap.ActivePersonIDs[0] != "p1" {
		t.Fatalf("active loader result wrong: loaded=%v ids=%+v calls=%d", snap.ActivePersonIDsLoaded, snap.ActivePersonIDs, active.calls)
	}
	if len(snap.Events) != 1 || len(snap.Events[0].Memories) != 0 {
		t.Fatalf("all-invalid memories event should have nil memories: %+v", snap.Events)
	}

	// Custom limit via constructor; empty cores + empty active ids (non-nil empty set loaded).
	core2 := &personTestCoreLoader{cores: []model.Person{}}
	active2 := &personTestActiveLoader{ids: []string{}}
	p2 := NewPromptResourceProvider(nil, nil, core2, active2, config.PersonConfig{CoreRelationsMax: 3})
	snap2, err := p2.BuildDefault(context.Background(), promptbuilder.ResourceBuildOptions{UserID: "u2"})
	if err != nil {
		t.Fatalf("BuildDefault custom: %v", err)
	}
	if core2.limit != 3 || len(snap2.CoreRelations) != 0 {
		t.Fatalf("custom limit/empty cores wrong: limit=%d cores=%+v", core2.limit, snap2.CoreRelations)
	}
	if !snap2.ActivePersonIDsLoaded || len(snap2.ActivePersonIDs) != 0 {
		t.Fatalf("empty active set must still mark loaded: loaded=%v ids=%+v", snap2.ActivePersonIDsLoaded, snap2.ActivePersonIDs)
	}

	// core loader error propagates and skips active loader.
	coreErr := errors.New("core down")
	active3 := &personTestActiveLoader{ids: []string{"p1"}}
	p3 := NewPromptResourceProvider(nil, nil, &personTestCoreLoader{err: coreErr}, active3, config.DefaultPersonConfig())
	if _, err := p3.BuildDefault(context.Background(), promptbuilder.ResourceBuildOptions{UserID: "u1"}); err == nil || !strings.Contains(err.Error(), "load core relations") || !strings.Contains(err.Error(), "core down") {
		t.Fatalf("core error must propagate: %v", err)
	}
	if active3.calls != 0 {
		t.Error("core error should stop before active loader")
	}

	// active loader error propagates.
	p4 := NewPromptResourceProvider(nil, nil, &personTestCoreLoader{}, &personTestActiveLoader{err: errors.New("active down")}, config.DefaultPersonConfig())
	if _, err := p4.BuildDefault(context.Background(), promptbuilder.ResourceBuildOptions{UserID: "u1"}); err == nil || !strings.Contains(err.Error(), "load active person ids") || !strings.Contains(err.Error(), "active down") {
		t.Fatalf("active error must propagate: %v", err)
	}

	// Direct nil loaders still work defensively (no panic, no CoreRelations/active set).
	pNil := &PromptResourceProvider{}
	snapNil, err := pNil.BuildDefault(context.Background(), promptbuilder.ResourceBuildOptions{UserID: "u1"})
	if err != nil || len(snapNil.CoreRelations) != 0 || snapNil.ActivePersonIDsLoaded {
		t.Fatalf("nil loaders BuildDefault wrong: %+v err=%v", snapNil, err)
	}
}

func TestPromptResourceProvider_CoreErrorSkippedWhenAllNil(t *testing.T) {
	// sanity: nil events / profile with only core loader returning error still returns error.
	coreErr := errors.New("boom")
	p := &PromptResourceProvider{coreLoader: &personTestCoreLoader{err: coreErr}, activeLoader: &personTestActiveLoader{}}
	if _, err := p.BuildDefault(context.Background(), promptbuilder.ResourceBuildOptions{UserID: "u1"}); err == nil {
		t.Fatal("expected core error")
	}
}
