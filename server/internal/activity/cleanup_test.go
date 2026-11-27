package activity

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// TestCleanupBeforeRemovesExpired 到期事件与其派生边一并删，新事件保留。
func TestCleanupBeforeRemovesExpired(t *testing.T) {
	s := openTest(t)
	defer s.Close()

	old := at(-100 * 24 * time.Hour)
	fresh := at(-time.Hour)
	s.Emit(Event{EventID: "old1", Type: TypeBrowserNavStarted, OccurredAt: old, Actor: ActorUser,
		Attrs: map[string]any{"url": "https://old.com/a"}})
	s.Emit(Event{EventID: "new1", Type: TypeBrowserNavStarted, OccurredAt: fresh, Actor: ActorUser,
		Attrs: map[string]any{"url": "https://new.com/b"}})
	s.Flush()
	if err := s.RebuildResources(); err != nil {
		t.Fatalf("RebuildResources: %v", err)
	}

	n, err := s.CleanupBefore(at(-90 * 24 * time.Hour))
	if err != nil {
		t.Fatalf("CleanupBefore: %v", err)
	}
	if n != 1 {
		t.Errorf("deleted = %d, want 1", n)
	}
	if got := countEvents(t, s); got != 1 {
		t.Errorf("剩余 events = %d, want 1", got)
	}
	var orphan int64
	if err := s.DB().Raw(`SELECT count(*) FROM event_resources WHERE event_id = 'old1'`).Scan(&orphan).Error; err != nil {
		t.Fatalf("query: %v", err)
	}
	if orphan != 0 {
		t.Errorf("old1 的 event_resources 应被清，剩 %d", orphan)
	}
	// 没到期的事件，其派生行必须留着（LEFT JOIN 不能把正常行当孤儿）。
	var live int64
	if err := s.DB().Raw(`SELECT count(*) FROM event_resources WHERE event_id = 'new1'`).Scan(&live).Error; err != nil {
		t.Fatalf("query live: %v", err)
	}
	if live == 0 {
		t.Errorf("new1 的 event_resources 不应被清")
	}
}

// TestCleanupExpiredDisabled retentionDays<=0 不清理。
func TestCleanupExpiredDisabled(t *testing.T) {
	s := openTest(t)
	defer s.Close()

	s.Emit(Event{EventID: "old1", Type: TypeBrowserNavStarted, OccurredAt: at(-200 * 24 * time.Hour), Actor: ActorUser})
	s.Flush()
	if n, err := s.CleanupExpired(0); err != nil || n != 0 {
		t.Errorf("CleanupExpired(0) = (%d,%v), want (0,nil)", n, err)
	}
	if got := countEvents(t, s); got != 1 {
		t.Errorf("events = %d, want 1（未清理）", got)
	}
}

// TestCleanupBeforeRemovesDerivedTables 派生表（sessions/day_stats/day_health/interval_closed/event_session）随到期一并清。
func TestCleanupBeforeRemovesDerivedTables(t *testing.T) {
	path := filepath.Join(t.TempDir(), "events.db")
	s, err := Open(path, true)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()
	save := sessionDayLoc
	sessionDayLoc = time.UTC
	defer func() { sessionDayLoc = save }()

	old := at(-100 * 24 * time.Hour)
	// 一对工具区间 + 一条会进 day 统计的事件。
	s.Emit(Event{EventID: "ts", Type: TypeToolCallStarted, PairID: "te", OccurredAt: old, Actor: ActorAssistant})
	s.Emit(Event{EventID: "te", Type: TypeToolCallEnded, PairID: "ts", OccurredAt: old.Add(time.Minute), Actor: ActorAssistant})
	s.Flush()
	if err := s.Recompute(); err != nil {
		t.Fatalf("Recompute: %v", err)
	}
	// 前置确认派生有东西。
	count := func(table string) int64 {
		var n int64
		if err := s.DB().Raw(`SELECT count(*) FROM ` + table).Scan(&n).Error; err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		return n
	}
	if count("day_stats") == 0 || count("interval_closed") == 0 {
		t.Fatal("前置：派生表应有数据")
	}

	if _, err := s.CleanupBefore(at(-90 * 24 * time.Hour)); err != nil {
		t.Fatalf("CleanupBefore: %v", err)
	}
	for _, table := range []string{"day_stats", "day_health", "interval_closed", "event_session", "sessions"} {
		if n := count(table); n != 0 {
			t.Errorf("清理后 %s = %d, want 0", table, n)
		}
	}
	// checkpointWAL 应把 WAL 截到 0；否则说明 TRUNCATE 没生效，重算后 WAL 仍会长期偏大。
	if fi, statErr := os.Stat(path + "-wal"); statErr != nil {
		t.Fatalf("stat wal: %v", statErr)
	} else if fi.Size() != 0 {
		t.Errorf("清理后 WAL = %d 字节, want 0（wal_checkpoint(TRUNCATE) 未生效）", fi.Size())
	}
}

// TestCleanupBeforeKeepsOpenInterval 起点事件仍在、end_event_id 为 NULL 的区间不是孤儿。
// （inferred/fallback/superseded 的闭合都只填 end_at、不填 end_event_id，NOT IN 对 NULL 不生效。）
func TestCleanupBeforeKeepsOpenInterval(t *testing.T) {
	s := openTest(t)
	defer s.Close()

	s.Emit(Event{EventID: "ts", Type: TypeToolCallStarted, OccurredAt: at(-time.Hour), Actor: ActorAssistant})
	s.Flush()
	if err := s.Recompute(); err != nil {
		t.Fatalf("Recompute: %v", err)
	}

	count := func() int64 {
		var n int64
		if err := s.DB().Raw(`SELECT count(*) FROM interval_closed
			WHERE start_event_id = 'ts' AND end_event_id IS NULL`).Scan(&n).Error; err != nil {
			t.Fatalf("count: %v", err)
		}
		return n
	}
	if count() != 1 {
		t.Fatalf("前置：应有 1 条 end_event_id 为 NULL 的区间")
	}
	if _, err := s.CleanupBefore(at(-90 * 24 * time.Hour)); err != nil {
		t.Fatalf("CleanupBefore: %v", err)
	}
	if got := count(); got != 1 {
		t.Errorf("起点仍存在的开放区间被误删，剩 %d 条", got)
	}
}
