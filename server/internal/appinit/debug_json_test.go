package appinit

import (
	"context"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/config"
)

func TestRetentionWindowLabel(t *testing.T) {
	now := time.Date(2026, 12, 5, 10, 30, 0, 0, time.UTC)
	if got := retentionWindowLabel(time.Time{}, now); !strings.HasPrefix(got, "all..") || !strings.Contains(got, "2026-12-05 10:30") {
		t.Fatalf("zero window = %q", got)
	}
	after := now.Add(-24 * time.Hour)
	if got := retentionWindowLabel(after, now); !strings.Contains(got, "2026-12-04 10:30..2026-12-05 10:30") {
		t.Fatalf("window = %q", got)
	}
}

func TestInitDebugJSONBranches(t *testing.T) {
	cfg := &config.Config{}
	if _, ok := InitDebugJSON(cfg, nil, context.Background()).(interface{ Submit(string, *string) bool }); !ok {
		t.Fatal("disabled debug json should still return a sink")
	}

	enabled := true
	cfg.LLM.DebugPersistJSON = &enabled
	cfg.LLM.DebugJSON = config.DebugJSONConfig{
		FlushIntervalMs: 10, MaxBytesPerFlush: 1, QueueMaxEntries: 1, QueueMaxBytes: 1,
		MaxPayloadBytes: 1, RetentionDays: 1, CleanupIntervalHours: 1, CleanupBatchRows: 1,
	}
	disabledBg := true
	cfg.Server.DisableBackgroundTasks = &disabledBg
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sink := InitDebugJSON(cfg, nil, ctx)
	if sink == nil {
		t.Fatal("enabled debug json should return queue sink")
	}
}
