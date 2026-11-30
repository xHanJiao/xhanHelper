package activity

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRecomputeWritesObservabilityMeta(t *testing.T) {
	s := openTest(t)
	if err := s.Recompute(); err != nil {
		t.Fatalf("recompute: %v", err)
	}
	if v, ok, err := s.GetMeta(recomputeMetaKey); err != nil || !ok || v != recomputeStamp() {
		t.Errorf("recompute_stamp = %q ok=%v err=%v want %q", v, ok, err, recomputeStamp())
	}
	if v, ok, err := s.GetMeta("last_recompute_at"); err != nil || !ok || v == "" {
		t.Errorf("last_recompute_at = %q ok=%v err=%v", v, ok, err)
	}
	// 重建结束必须清掉「正在重建」标记，否则部署门禁会一直以为在跑。
	if v, ok, err := s.GetMeta(recomputeStartedKey); err != nil || ok {
		t.Errorf("recompute_started_at = %q ok=%v err=%v，want 已清除", v, ok, err)
	}
}

// TestNextRecomputeAt 墙钟节拍：每天 03:00，窗口过了就等次日。
func TestNextRecomputeAt(t *testing.T) {
	save := sessionDayLoc
	defer func() { sessionDayLoc = save }()
	sessionDayLoc = time.UTC

	cases := []struct {
		now  time.Time
		want time.Time
	}{
		{time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC), time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)},
		{time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)},
		{time.Date(2026, 11, 30, 4, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 3, 0, 0, 0, time.UTC)},
	}
	for _, c := range cases {
		if got := NextRecomputeAt(c.now); !got.Equal(c.want) {
			t.Errorf("NextRecomputeAt(%s) = %s, want %s", c.now, got, c.want)
		}
	}
}

// TestRecomputeStatus running 只认活着的进程，崩溃残留的标记不能永久挡住部署。
func TestRecomputeStatus(t *testing.T) {
	s := openTest(t)

	st, err := s.RecomputeStatus(RecomputeMaxAge)
	if err != nil {
		t.Fatalf("status before recompute: %v", err)
	}
	if !st.Due || st.Running {
		t.Errorf("首次 status = due:%v running:%v, want due:true running:false", st.Due, st.Running)
	}

	if err := s.Recompute(); err != nil {
		t.Fatalf("recompute: %v", err)
	}
	st, err = s.RecomputeStatus(RecomputeMaxAge)
	if err != nil {
		t.Fatalf("status after recompute: %v", err)
	}
	if st.Due || st.Running {
		t.Errorf("刚算完 status = due:%v running:%v, want false/false", st.Due, st.Running)
	}
	if st.Stamp != recomputeStamp() || st.LastRecomputeAt == "" {
		t.Errorf("status stamp=%q last=%q", st.Stamp, st.LastRecomputeAt)
	}

	// 活着的进程写入的标记 → running。
	live := fmt.Sprintf("%d:%s", os.Getpid(), time.Now().UTC().Format(time.RFC3339))
	if err := s.SetMeta(recomputeStartedKey, live); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	if st, err = s.RecomputeStatus(RecomputeMaxAge); err != nil || !st.Running {
		t.Errorf("活进程标记 running = %v err=%v, want true", st.Running, err)
	}

	// 活 pid 但标记超龄 → 按崩溃残留处理（防 pid 复用把门禁永久卡住）。
	oldLive := fmt.Sprintf("%d:%s", os.Getpid(), time.Now().Add(-recomputeRunningMax-time.Hour).UTC().Format(time.RFC3339))
	if err := s.SetMeta(recomputeStartedKey, oldLive); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	if st, err = s.RecomputeStatus(RecomputeMaxAge); err != nil || st.Running {
		t.Errorf("超龄标记 running = %v err=%v, want false", st.Running, err)
	}

	// 崩溃残留（进程不存在）→ 不算 running；due 仍按 last_recompute_at 判定。
	if err := s.SetMeta(recomputeStartedKey, "99999999:2026-01-01T00:00:00Z"); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	if st, err = s.RecomputeStatus(RecomputeMaxAge); err != nil || st.Running {
		t.Errorf("死进程标记 running = %v err=%v, want false", st.Running, err)
	}

	// 坏标记不 panic、不算 running。
	if err := s.SetMeta(recomputeStartedKey, "not-a-marker"); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	if st, err = s.RecomputeStatus(RecomputeMaxAge); err != nil || st.Running {
		t.Errorf("坏标记 running = %v err=%v, want false", st.Running, err)
	}
}

// TestOpenReadOnly 状态查询用只读连接：主进程持库时能读，写入必须被挡住。
func TestOpenReadOnly(t *testing.T) {
	// 带空格：本地路径（Application Support）真实存在，URI 编码必须能打开。
	dir := filepath.Join(t.TempDir(), "with space")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	path := filepath.Join(dir, "events.db")
	s, err := Open(path, true)
	if err != nil {
		t.Fatalf("open: %v", err)
	}
	defer s.Close()
	if err := s.Recompute(); err != nil {
		t.Fatalf("recompute: %v", err)
	}

	ro, err := OpenReadOnly(path)
	if err != nil {
		t.Fatalf("open read-only: %v", err)
	}
	defer ro.Close()
	st, err := ro.RecomputeStatus(RecomputeMaxAge)
	if err != nil {
		t.Fatalf("status: %v", err)
	}
	if st.Due || st.Running || st.Stamp != recomputeStamp() {
		t.Errorf("status = %+v", st)
	}
	if err := ro.SetMeta("probe", "x"); err == nil {
		t.Errorf("只读连接不应允许写入")
	}
}

func TestRecomputeDerivesAllTables(t *testing.T) {
	save := sessionDayLoc
	defer func() { sessionDayLoc = save }()
	sessionDayLoc = time.UTC

	s := openTest(t)
	// 一对工具区间 + 一段 L2 在场，应同时产出 interval/session/day_stats。
	s.Emit(Event{EventID: "s1", Type: TypeToolCallStarted, PairID: "e1", OccurredAt: at(0)})
	s.Emit(Event{EventID: "e1", Type: TypeToolCallEnded, PairID: "s1", OccurredAt: at(2 * time.Second)})
	s.Emit(Event{EventID: "f1", Type: TypeClientFocusGained, FocusEpochID: "fp1", OccurredAt: at(0)})
	s.Emit(Event{EventID: "f2", Type: TypeClientFocusLost, FocusEpochID: "fp1", OccurredAt: at(time.Minute)})
	s.Flush()

	if err := s.Recompute(); err != nil {
		t.Fatalf("recompute: %v", err)
	}
	for _, tbl := range []string{"interval_closed", "sessions", "day_stats", "day_health"} {
		if n := count(t, s, `SELECT count(*) FROM `+tbl); n == 0 {
			t.Errorf("%s empty after recompute", tbl)
		}
	}
}

func TestRecomputeHoldsWriteGate(t *testing.T) {
	s := openTest(t)
	// 模拟在途写（IngestBatch/emit 持读锁）：Recompute 必须等它放锁才开始。
	s.writeMu.RLock()
	done := make(chan error, 1)
	go func() { done <- s.Recompute() }()
	select {
	case <-done:
		t.Fatalf("Recompute finished while a write lock was held")
	case <-time.After(50 * time.Millisecond):
	}
	s.writeMu.RUnlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Recompute after release: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatalf("Recompute did not finish after lock released")
	}
}

func TestRecomputePausesIngestThenFlushes(t *testing.T) {
	s := openTest(t)
	if err := s.Recompute(); err != nil {
		t.Fatalf("recompute: %v", err)
	}
	// 重算期间 emitter 处于暂停；结束后 emit 仍能正常落库（resume 生效）。
	s.Emit(Event{EventID: "x1", Type: TypeToolCallStarted, OccurredAt: at(0)})
	s.Flush()
	if n := countEvents(t, s); n != 1 {
		t.Errorf("events after recompute = %d, want 1", n)
	}
}

// TestRecomputeDue 启动补算的门槛：没算过 / 时间戳坏掉 / 超过 maxAge 都算过期，
// 刚算完的算新鲜（回归：每次进程启动都全量重建，部署后必有一次读 IO 尖峰）。
func TestRecomputeDue(t *testing.T) {
	s := openTest(t)

	// 从没算过 → 过期。
	if due, err := s.RecomputeDue(24 * time.Hour); err != nil || !due {
		t.Fatalf("首次 RecomputeDue = %v/%v，want true/nil", due, err)
	}

	// 刚算完 → 新鲜。
	if err := s.Recompute(); err != nil {
		t.Fatalf("recompute: %v", err)
	}
	if due, err := s.RecomputeDue(24 * time.Hour); err != nil || due {
		t.Fatalf("刚算完 RecomputeDue = %v/%v，want false/nil", due, err)
	}

	// 规则版本变了 → 即便刚算完也算过期（派生层不能带着旧规则的产物继续服务）。
	if err := s.SetMeta(recomputeMetaKey, "r0/t0/n0/f0"); err != nil {
		t.Fatalf("SetMeta stamp: %v", err)
	}
	if due, err := s.RecomputeDue(24 * time.Hour); err != nil || !due {
		t.Fatalf("规则版本变化 RecomputeDue = %v/%v，want true/nil", due, err)
	}
	if err := s.Recompute(); err != nil {
		t.Fatalf("recompute: %v", err)
	}

	// 时间戳退到 25 小时前 → 过期。
	old := time.Now().Add(-25 * time.Hour).UTC().Format(time.RFC3339)
	if err := s.SetMeta("last_recompute_at", old); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	if due, err := s.RecomputeDue(24 * time.Hour); err != nil || !due {
		t.Fatalf("25h 前 RecomputeDue = %v/%v，want true/nil", due, err)
	}

	// 时间戳坏掉 → 按过期处理（重算会覆盖成合法值）。
	if err := s.SetMeta("last_recompute_at", "not-a-time"); err != nil {
		t.Fatalf("SetMeta: %v", err)
	}
	if due, err := s.RecomputeDue(24 * time.Hour); err != nil || !due {
		t.Fatalf("坏时间戳 RecomputeDue = %v/%v，want true/nil", due, err)
	}
}
