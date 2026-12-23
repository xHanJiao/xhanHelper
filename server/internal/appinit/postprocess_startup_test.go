package appinit

import (
	"context"
	"errors"
	"strings"
	"testing"
)

func TestRunStartupMigration(t *testing.T) {
	ctx := context.Background()
	if err := runStartupMigration(ctx, nil, func(string, ...any) { t.Fatal("nil migrate must not fatal") }); err != nil {
		t.Fatalf("nil migrate should be no-op: %v", err)
	}
	called := false
	if err := runStartupMigration(ctx, func(context.Context) error {
		called = true
		return nil
	}, func(string, ...any) { t.Fatal("success must not fatal") }); err != nil || !called {
		t.Fatalf("success migrate: called=%v err=%v", called, err)
	}
	boom := errors.New("migrate boom")
	var fatalMsg string
	err := runStartupMigration(ctx, func(context.Context) error { return boom }, func(format string, args ...any) {
		fatalMsg = format
		if len(args) == 0 {
			t.Fatal("fatal should carry error arg")
		}
	})
	if !errors.Is(err, boom) {
		t.Fatalf("fatal branch should return original error, got %v", err)
	}
	if !strings.Contains(fatalMsg, "postprocess") {
		t.Fatalf("fatal message should mention postprocess: %q", fatalMsg)
	}
	// onFatal 为 nil 时不 panic
	if err := runStartupMigration(ctx, func(context.Context) error { return boom }, nil); !errors.Is(err, boom) {
		t.Fatalf("nil onFatal should still return error: %v", err)
	}
}
