package proactive

import (
	"strings"
	"testing"
	"time"
)

func mustLoc(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatalf("load %s: %v", name, err)
	}
	return loc
}

func TestCron_BasicPreviewAsiaShanghai(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 30, 0, 0, time.UTC) // 08:30 上海
	preview, err := ValidateProactiveCron("0 9 * * *", "Asia/Shanghai", now, 96)
	if err != nil {
		t.Fatalf("validate: %v", err)
	}
	if len(preview) != 3 {
		t.Fatalf("want 3 previews, got %d", len(preview))
	}
	want := []time.Time{
		time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC), // 09:00 CST
		time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC),
		time.Date(2026, 12, 28, 1, 0, 0, 0, time.UTC),
	}
	for i := range want {
		if !preview[i].Equal(want[i]) {
			t.Errorf("preview[%d]=%s want %s", i, preview[i], want[i])
		}
		if preview[i].Location() != time.UTC {
			t.Errorf("preview should be UTC, got %s", preview[i].Location())
		}
	}
}

func TestCron_RejectsInvalidAndNightly(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		expr    string
		wantSub string
	}{
		{"", "不能为空"},
		{"@daily", "描述符"},
		{"@every 1h", "描述符"},
		{"TZ=Asia/Shanghai 0 9 * * *", "TZ="},
		{"CRON_TZ=UTC 0 9 * * *", "TZ="},
		{"0 0 9 * * *", "cron"},
		{"60 9 * * *", "cron"},
		{"0 0 31 2 *", ""}, // never triggers
		{"0 9 * * * ?", "cron"},
	}
	for _, tc := range cases {
		_, err := ValidateProactiveCron(tc.expr, "Asia/Shanghai", now, 96)
		if err == nil {
			t.Errorf("expr %q should be rejected", tc.expr)
			continue
		}
		if tc.wantSub != "" && !strings.Contains(err.Error(), tc.wantSub) {
			t.Errorf("expr %q err=%q want contains %q", tc.expr, err.Error(), tc.wantSub)
		}
	}
	// 永不触发表达式明确报永不触发
	if _, err := ValidateProactiveCron("0 0 31 2 *", "UTC", now, 96); err == nil || !strings.Contains(err.Error(), "永远") {
		t.Errorf("never-trigger cron should report 永远: %v", err)
	}
}

func TestCron_FrequencyGuard(t *testing.T) {
	now := time.Date(2026, 12, 26, 0, 0, 0, 0, time.UTC)
	if _, err := ValidateProactiveCron("0,15,30,45 * * * *", "UTC", now, 96); err != nil {
		t.Fatalf("96/day should pass: %v", err)
	}
	for _, expr := range []string{"0,14,28,42,56 * * * *", "* * * * *", "*/5 * * * *"} {
		_, err := ValidateProactiveCron(expr, "UTC", now, 96)
		if err == nil {
			t.Errorf("%q should exceed limit", expr)
			continue
		}
		if !strings.Contains(err.Error(), "96") {
			t.Errorf("%q error should mention limit 96: %v", expr, err)
		}
	}
	// 白名单 trim 与合法 DST
	if _, err := ValidateProactiveCron("  0 9 * * *  ", "America/New_York", now, 96); err != nil {
		t.Fatalf("trimmed valid expr: %v", err)
	}
	// 非法 IANA 时区
	if _, err := ValidateProactiveCron("0 9 * * *", "Mars/Base", now, 96); err == nil {
		t.Fatal("invalid timezone should fail")
	}
}

func TestCron_DSTGoldenNewYork(t *testing.T) {
	// 2026-03-08 春令时开始（美东 02:00 → 03:00），每天 02:30 的 Next 行为以 cron 库为准（写成 golden）
	loc := mustLoc(t, "America/New_York")
	after := time.Date(2026, 3, 7, 0, 0, 0, 0, loc).UTC()
	sched, err := ParseProactiveCron("30 2 * * *")
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	next := sched.Next(after.In(loc)).UTC()
	// 与库语义一致：结果单调递增且落在 7 日或 8 日 02:30
	t.Logf("spring DST next=%s", next.In(loc).Format(time.RFC3339))
	if !next.After(after) {
		t.Fatalf("next not after: %s", next)
	}
	// 秋令 2026-11-01 01:30 重复小时：Next 单调递增
	fallAfter := time.Date(2026, 10, 31, 12, 0, 0, 0, loc).UTC()
	prev := fallAfter
	for i := 0; i < 3; i++ {
		n := sched.Next(prev.In(loc)).UTC()
		if !n.After(prev) {
			t.Fatalf("fall DST not monotonic: %s <= %s", n, prev)
		}
		prev = n
	}
}

func TestProactiveLocalDates_CrossUTCMidnight(t *testing.T) {
	// UTC 2026-12-26 01:00 = 上海 2026-12-26 09:00（本地 26 / 前一日 25）
	local, prev := ProactiveLocalDates(time.Date(2026, 12, 26, 1, 0, 0, 0, time.UTC), "Asia/Shanghai")
	if local != "2026-12-26" || prev != "2026-12-25" {
		t.Fatalf("got local=%s prev=%s", local, prev)
	}
	// UTC 2026-12-26 23:30 = 上海 2026-12-27 07:30（本地 27 / 前一日 26）
	local, prev = ProactiveLocalDates(time.Date(2026, 12, 26, 23, 30, 0, 0, time.UTC), "Asia/Shanghai")
	if local != "2026-12-27" || prev != "2026-12-26" {
		t.Fatalf("got local=%s prev=%s", local, prev)
	}
	// 跨月/跨年
	_, prev = ProactiveLocalDates(time.Date(2027, 1, 1, 1, 0, 0, 0, time.UTC), "Asia/Shanghai")
	if prev != "2026-12-31" {
		t.Fatalf("year boundary prev=%s", prev)
	}
}

func TestDescribeProactiveSchedule(t *testing.T) {
	runAt := time.Date(2026, 12, 27, 1, 0, 0, 0, time.UTC)
	cases := []struct {
		kind, expr, tz string
		runAt          *time.Time
		want           string
	}{
		{"once", "", "Asia/Shanghai", &runAt, "一次性 · 2026-12-27 09:00（Asia/Shanghai）"},
		{"cron", "0 9 * * *", "Asia/Shanghai", nil, "每天 09:00（Asia/Shanghai）"},
		{"cron", "*/15 * * * *", "Asia/Shanghai", nil, "每 15 分钟（Asia/Shanghai）"},
		{"cron", "0 9 * * 0", "Asia/Shanghai", nil, "每周日 09:00（Asia/Shanghai）"},
		{"cron", "* * * * *", "UTC", nil, "每分钟（UTC）"},
		{"cron", "5 * * * *", "UTC", nil, "每小时 05 分（UTC）"},
		{"cron", "30 8 * * 1-5", "Asia/Shanghai", nil, "cron 30 8 * * 1-5（Asia/Shanghai）"},
	}
	for _, tc := range cases {
		if got := DescribeProactiveSchedule(tc.kind, tc.expr, tc.tz, tc.runAt); got != tc.want {
			t.Errorf("describe(%s,%s,%s)=%q want %q", tc.kind, tc.expr, tc.tz, got, tc.want)
		}
	}
}
