package config

import (
	"strings"
	"testing"
	"time"
)

func TestProactiveConfig_Defaults(t *testing.T) {
	var c ProactiveConfig
	if err := applyProactiveDefaults(&c); err != nil {
		t.Fatalf("defaults: %v", err)
	}
	if c.TickSeconds != 30 || c.CatchUpWindowHours != 24 || c.MaxOccurrencesPerDay != 96 ||
		c.ScanBatch != 200 || c.MaxConcurrentRuns != 2 || c.ConfirmationTimeoutSeconds != 120 ||
		c.DeliveryTTLDays != 7 || c.DefaultTimezone != "Asia/Shanghai" || c.DefaultMaxAttempts != 6 ||
		c.DefaultDeadlineHours != 6 || c.RunTimeoutSeconds != 1800 || c.RunTimeoutSecondsLimit != 3600 ||
		c.MaxIterations != 100 || c.MaxIterationsLimit != 200 || c.ClientPollSeconds != 30 ||
		c.ClientRetryDelaySeconds != 30 {
		t.Errorf("unexpected proactive defaults: %+v", c)
	}
	if _, err := time.LoadLocation(c.DefaultTimezone); err != nil {
		t.Errorf("default timezone invalid: %v", err)
	}
}

func TestProactiveConfig_RejectsInvalidValues(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*ProactiveConfig)
		sub  string
	}{
		{"negative tick", func(c *ProactiveConfig) { c.TickSeconds = -1 }, "tick_seconds"},
		{"huge tick", func(c *ProactiveConfig) { c.TickSeconds = 3601 }, "tick_seconds"},
		{"negative window", func(c *ProactiveConfig) { c.CatchUpWindowHours = -1 }, "catch_up_window_hours"},
		{"huge max occurrences", func(c *ProactiveConfig) { c.MaxOccurrencesPerDay = 1441 }, "max_occurrences_per_day"},
		{"negative batch", func(c *ProactiveConfig) { c.ScanBatch = -1 }, "scan_batch"},
		{"too many concurrent", func(c *ProactiveConfig) { c.MaxConcurrentRuns = 9 }, "max_concurrent_runs"},
		{"negative confirm timeout", func(c *ProactiveConfig) { c.ConfirmationTimeoutSeconds = -1 }, "confirmation_timeout_seconds"},
		{"delivery ttl too big", func(c *ProactiveConfig) { c.DeliveryTTLDays = 366 }, "delivery_ttl_days"},
		{"bad timezone", func(c *ProactiveConfig) { c.DefaultTimezone = "Mars/Olympus" }, "default_timezone"},
		{"negative attempts", func(c *ProactiveConfig) { c.DefaultMaxAttempts = -1 }, "default_max_attempts"},
		{"attempts too many", func(c *ProactiveConfig) { c.DefaultMaxAttempts = 21 }, "default_max_attempts"},
		{"negative deadline", func(c *ProactiveConfig) { c.DefaultDeadlineHours = -1 }, "default_deadline_hours"},
		{"run timeout > limit", func(c *ProactiveConfig) { c.RunTimeoutSeconds = 5000; c.RunTimeoutSecondsLimit = 4000 }, "run_timeout_seconds"},
		{"run timeout limit too big", func(c *ProactiveConfig) { c.RunTimeoutSecondsLimit = 8000 }, "run_timeout_seconds_limit"},
		{"run timeout negative", func(c *ProactiveConfig) { c.RunTimeoutSeconds = -1 }, "run_timeout_seconds"},
		{"max iterations > limit", func(c *ProactiveConfig) { c.MaxIterations = 300; c.MaxIterationsLimit = 250 }, "max_iterations"},
		{"max iterations limit too big", func(c *ProactiveConfig) { c.MaxIterationsLimit = 600 }, "max_iterations_limit"},
		{"max iterations negative", func(c *ProactiveConfig) { c.MaxIterations = -1 }, "max_iterations"},
		{"poll negative", func(c *ProactiveConfig) { c.ClientPollSeconds = -1 }, "client_poll_seconds"},
		{"retry delay big", func(c *ProactiveConfig) { c.ClientRetryDelaySeconds = 301 }, "client_retry_delay_seconds"},
	}
	for _, tc := range cases {
		var c ProactiveConfig
		tc.mut(&c)
		err := applyProactiveDefaults(&c)
		if err == nil {
			t.Errorf("%s: should be rejected", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.sub) {
			t.Errorf("%s: err=%q want contains %q", tc.name, err.Error(), tc.sub)
		}
	}
}

func TestProactiveConfig_MergeAndValidBoundaries(t *testing.T) {
	dst := &Config{}
	dst.Proactive.DefaultTimezone = "Asia/Shanghai"
	src := &Config{}
	src.Proactive.TickSeconds = 60
	src.Proactive.MaxConcurrentRuns = 3
	src.Proactive.DefaultTimezone = "UTC"
	src.Proactive.MaxIterations = 50
	src.Proactive.MaxIterationsLimit = 80
	src.Proactive.RunTimeoutSeconds = 600
	src.Proactive.RunTimeoutSecondsLimit = 1200
	merge(dst, src)
	if dst.Proactive.TickSeconds != 60 || dst.Proactive.MaxConcurrentRuns != 3 || dst.Proactive.DefaultTimezone != "UTC" ||
		dst.Proactive.MaxIterations != 50 || dst.Proactive.MaxIterationsLimit != 80 ||
		dst.Proactive.RunTimeoutSeconds != 600 || dst.Proactive.RunTimeoutSecondsLimit != 1200 {
		t.Errorf("merge failed: %+v", dst.Proactive)
	}
	if err := applyProactiveDefaults(&dst.Proactive); err != nil {
		t.Fatalf("merged config should validate: %v", err)
	}
	// 边界合法：limit == default；上限值
	edge := ProactiveConfig{RunTimeoutSeconds: 3600, RunTimeoutSecondsLimit: 3600, MaxIterations: 200, MaxIterationsLimit: 200, MaxConcurrentRuns: 8, DefaultMaxAttempts: 20}
	if err := applyProactiveDefaults(&edge); err != nil {
		t.Errorf("edge config should be valid: %v", err)
	}
	// 未设置字段保留默认
	zero := ProactiveConfig{RunTimeoutSecondsLimit: 3600}
	if err := applyProactiveDefaults(&zero); err != nil {
		t.Errorf("zero with limit valid: %v", err)
	}
	if zero.RunTimeoutSeconds != 1800 || zero.TickSeconds != 30 {
		t.Errorf("defaults not applied when zero: %+v", zero)
	}
}
