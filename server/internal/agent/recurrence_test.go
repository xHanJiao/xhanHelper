package agent

import (
	"testing"
	"time"
)

// NextDeadline 四种规则各走一次，外加非法输入。
func TestNextDeadline_DailyWeekdayWeeklyMonthly(t *testing.T) {
	loc := time.UTC
	// 2026-12-05 是周六。
	from := time.Date(2026, 12, 5, 10, 0, 0, 0, loc)

	cases := []struct {
		name string
		rule *RecurrenceRule
		want time.Time
	}{
		{
			name: "daily 今天还没到点",
			rule: &RecurrenceRule{Type: "daily", Time: "15:04"},
			want: time.Date(2026, 12, 5, 15, 4, 0, 0, loc),
		},
		{
			name: "daily 今天已过点，顺延到明天",
			rule: &RecurrenceRule{Type: "daily", Time: "09:00"},
			want: time.Date(2026, 12, 6, 9, 0, 0, 0, loc),
		},
		{
			name: "weekday 周六顺延到周一",
			rule: &RecurrenceRule{Type: "weekday", Time: "08:30"},
			want: time.Date(2026, 12, 7, 8, 30, 0, 0, loc),
		},
		{
			name: "weekly 指定周一",
			rule: &RecurrenceRule{Type: "weekly", Time: "08:30", Days: []string{"monday"}},
			want: time.Date(2026, 12, 7, 8, 30, 0, 0, loc),
		},
		{
			name: "monthly 月末截断到 28 号",
			rule: &RecurrenceRule{Type: "monthly", Time: "12:00", MonthDays: []interface{}{float64(31)}},
			// 从 2026-12-05 起，12 月 31 日还没到，不应截断；用 2 月验证另算。
			want: time.Date(2026, 12, 31, 12, 0, 0, 0, loc),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NextDeadline(tc.rule, from)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !got.Equal(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNextDeadline_MonthlyClampsToLastDay(t *testing.T) {
	loc := time.UTC
	from := time.Date(2026, 2, 1, 10, 0, 0, 0, loc)
	got, err := NextDeadline(&RecurrenceRule{
		Type: "monthly", Time: "12:00", MonthDays: []interface{}{float64(31)},
	}, from)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	want := time.Date(2026, 2, 28, 12, 0, 0, 0, loc)
	if !got.Equal(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestNextDeadline_Errors(t *testing.T) {
	from := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	cases := []*RecurrenceRule{
		{Type: "daily", Time: "not-a-time"},
		{Type: "weekly", Time: "09:00"},
		{Type: "monthly", Time: "09:00"},
		{Type: "unknown"},
	}
	for _, rule := range cases {
		if _, err := NextDeadline(rule, from); err == nil {
			t.Errorf("rule %+v: expected error", rule)
		}
	}
}

func TestNextDeadline_WeeklyInvalidDayDoesNotPanic(t *testing.T) {
	from := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	// 非法星期名只应落空，最后报 no matching weekday，而不是按周日兜底。
	if _, err := NextDeadline(&RecurrenceRule{Type: "weekly", Time: "09:00", Days: []string{"funday"}}, from); err == nil {
		t.Fatal("expected error for invalid weekday")
	}
}

func TestParseRecurrenceRule(t *testing.T) {
	rule, err := ParseRecurrenceRule(`{"type":"weekly","time":"09:30","days":["monday"]}`)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if rule.Type != "weekly" || rule.Time != "09:30" || len(rule.Days) != 1 || rule.Days[0] != "monday" {
		t.Fatalf("unexpected rule: %+v", rule)
	}
	if _, err := ParseRecurrenceRule(`{"time":"09:30"}`); err == nil {
		t.Fatal("empty type must fail")
	}
	if _, err := ParseRecurrenceRule(`not json`); err == nil {
		t.Fatal("invalid json must fail")
	}
}

func TestParseRecurrenceDays(t *testing.T) {
	got := ParseRecurrenceDays([]interface{}{float64(1), 15, "x", nil})
	if len(got) != 2 || got[0] != 1 || got[1] != 15 {
		t.Fatalf("unexpected days: %v", got)
	}
	if got := ParseRecurrenceDays(nil); got != nil {
		t.Fatalf("nil input should yield nil, got %v", got)
	}
}
