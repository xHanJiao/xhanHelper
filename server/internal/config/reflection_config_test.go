package config

import (
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

func TestProactiveReflectionConfig_YAMLExplicitZero(t *testing.T) {
	parse := func(t *testing.T, y string) ProactiveConfig {
		t.Helper()
		var pc struct {
			Proactive ProactiveConfig `yaml:"proactive"`
		}
		if err := yaml.Unmarshal([]byte(y), &pc); err != nil {
			t.Fatal(err)
		}
		return pc.Proactive
	}
	// 缺省字段用默认；显式 0 保留 0
	var base ProactiveConfig
	if err := applyProactiveDefaults(&base); err != nil {
		t.Fatal(err)
	}
	zero := parse(t, "proactive:\n  reflection:\n    min_interval_minutes: 0\n    max_research_subagents: 0\n")
	mergeProactiveConfig(&base, &zero)
	if err := applyProactiveDefaults(&base); err != nil {
		t.Fatal(err)
	}
	if base.Reflection.MinIntervalMinutes != 0 || base.Reflection.MaxResearchSubagents != 0 {
		t.Fatalf("explicit zero lost: %+v", base.Reflection)
	}
	if base.Reflection.ClientActiveMinutes != 30 || base.Reflection.MaxEvaluationsPerDay != 2 {
		t.Fatalf("omitted fields should keep defaults: %+v", base.Reflection)
	}
	// 仅写 min_interval 不影响 max_research_subagents 默认
	partial := parse(t, "proactive:\n  reflection:\n    min_interval_minutes: 0\n")
	if err := applyProactiveDefaults(&partial); err != nil {
		t.Fatal(err)
	}
	if partial.Reflection.MinIntervalMinutes != 0 || partial.Reflection.MaxResearchSubagents != 2 {
		t.Fatalf("partial explicit zero wrong: %+v", partial.Reflection)
	}
	// 非零覆盖
	nz := parse(t, "proactive:\n  reflection:\n    min_interval_minutes: 480\n")
	mergeProactiveConfig(&base, &nz)
	if err := applyProactiveDefaults(&base); err != nil {
		t.Fatal(err)
	}
	if base.Reflection.MinIntervalMinutes != 480 {
		t.Fatalf("non-zero override lost: %+v", base.Reflection)
	}
}

func TestProactiveReflectionConfig_DefaultsAndMerge(t *testing.T) {
	var c ProactiveConfig
	if err := applyProactiveDefaults(&c); err != nil {
		t.Fatalf("defaults: %v", err)
	}
	r := c.Reflection
	if r.ClientActiveMinutes != 30 || r.IdleResetSeconds != 180 || r.MinIntervalMinutes != 240 ||
		r.MaxEvaluationsPerDay != 2 || r.MaxDeliveriesPerDay != 2 || r.RunTimeoutSeconds != 600 ||
		r.MaxIterations != 60 || r.MaxResearchSubagents != 2 || r.ResearchMaxIterations != 8 ||
		r.ResearchTimeoutSeconds != 180 || r.FollowUpSoftDays != 7 || r.FollowUpHardDays != 30 {
		t.Errorf("unexpected reflection defaults: %+v", r)
	}
	// 0 值保留默认；非零覆盖合并
	dst := &ProactiveConfig{}
	if err := applyProactiveDefaults(dst); err != nil {
		t.Fatal(err)
	}
	src := &ProactiveConfig{}
	src.Reflection.ClientActiveMinutes = 5
	src.Reflection.MaxEvaluationsPerDay = 3
	src.Reflection.MaxDeliveriesPerDay = 1
	src.Reflection.FollowUpSoftDays = 10
	src.Reflection.FollowUpHardDays = 20
	mergeProactiveConfig(dst, src)
	if dst.Reflection.ClientActiveMinutes != 5 || dst.Reflection.MaxEvaluationsPerDay != 3 ||
		dst.Reflection.MaxDeliveriesPerDay != 1 || dst.Reflection.FollowUpSoftDays != 10 ||
		dst.Reflection.FollowUpHardDays != 20 || dst.Reflection.IdleResetSeconds != 180 {
		t.Errorf("reflection merge wrong: %+v", dst.Reflection)
	}
	if _, err := time.LoadLocation(dst.DefaultTimezone); err != nil {
		t.Errorf("timezone: %v", err)
	}
}

func TestProactiveReflectionConfig_RejectsInvalid(t *testing.T) {
	cases := []struct {
		name string
		mut  func(*ProactiveConfig)
		sub  string
	}{
		{"active too big", func(c *ProactiveConfig) { c.Reflection.ClientActiveMinutes = 241 }, "client_active_minutes"},
		{"active negative", func(c *ProactiveConfig) { c.Reflection.ClientActiveMinutes = -1 }, "client_active_minutes"},
		{"idle too small", func(c *ProactiveConfig) { c.Reflection.IdleResetSeconds = 29 }, "idle_reset_seconds"},
		{"idle too big", func(c *ProactiveConfig) { c.Reflection.IdleResetSeconds = 1801 }, "idle_reset_seconds"},
		{"interval negative", func(c *ProactiveConfig) { c.Reflection.MinIntervalMinutes = -1 }, "min_interval_minutes"},
		{"interval too big", func(c *ProactiveConfig) { c.Reflection.MinIntervalMinutes = 1441 }, "min_interval_minutes"},
		{"evals too big", func(c *ProactiveConfig) { c.Reflection.MaxEvaluationsPerDay = 25 }, "max_evaluations_per_day"},
		{"deliveries too big", func(c *ProactiveConfig) { c.Reflection.MaxDeliveriesPerDay = 25 }, "max_deliveries_per_day"},
		{"deliveries > evals", func(c *ProactiveConfig) {
			c.Reflection.MaxEvaluationsPerDay = 2
			c.Reflection.MaxDeliveriesPerDay = 3
		}, "max_deliveries_per_day"},
		{"run timeout too small", func(c *ProactiveConfig) { c.Reflection.RunTimeoutSeconds = 59 }, "run_timeout_seconds"},
		{"run timeout too big", func(c *ProactiveConfig) { c.Reflection.RunTimeoutSeconds = 1801 }, "run_timeout_seconds"},
		{"iterations too small", func(c *ProactiveConfig) { c.Reflection.MaxIterations = 9 }, "max_iterations"},
		{"iterations too big", func(c *ProactiveConfig) { c.Reflection.MaxIterations = 201 }, "max_iterations"},
		{"research subagents too big", func(c *ProactiveConfig) { c.Reflection.MaxResearchSubagents = 5 }, "max_research_subagents"},
		{"research iterations too small", func(c *ProactiveConfig) { c.Reflection.ResearchMaxIterations = 1 }, "research_max_iterations"},
		{"research iterations too big", func(c *ProactiveConfig) { c.Reflection.ResearchMaxIterations = 21 }, "research_max_iterations"},
		{"research timeout too small", func(c *ProactiveConfig) { c.Reflection.ResearchTimeoutSeconds = 29 }, "research_timeout_seconds"},
		{"research timeout too big", func(c *ProactiveConfig) { c.Reflection.ResearchTimeoutSeconds = 901 }, "research_timeout_seconds"},
		{"soft too big", func(c *ProactiveConfig) { c.Reflection.FollowUpSoftDays = 31 }, "follow_up_soft_days"},
		{"hard too big", func(c *ProactiveConfig) { c.Reflection.FollowUpHardDays = 91 }, "follow_up_hard_days"},
		{"soft > hard", func(c *ProactiveConfig) {
			c.Reflection.FollowUpSoftDays = 20
			c.Reflection.FollowUpHardDays = 10
		}, "follow_up_soft_days"},
	}
	for _, tc := range cases {
		var c ProactiveConfig
		tc.mut(&c)
		err := applyProactiveDefaults(&c)
		if err == nil {
			t.Errorf("%s: should fail", tc.name)
			continue
		}
		if !strings.Contains(err.Error(), tc.sub) {
			t.Errorf("%s: err=%q want %q", tc.name, err.Error(), tc.sub)
		}
	}
	// 合法边界
	var edge ProactiveConfig
	edge.Reflection.ClientActiveMinutes = 240
	edge.Reflection.IdleResetSeconds = 1800
	edge.Reflection.MinIntervalMinutes = 1440
	edge.Reflection.MaxEvaluationsPerDay = 24
	edge.Reflection.MaxDeliveriesPerDay = 24
	edge.Reflection.RunTimeoutSeconds = 1800
	edge.Reflection.MaxIterations = 200
	edge.Reflection.MaxResearchSubagents = 4
	edge.Reflection.ResearchMaxIterations = 20
	edge.Reflection.ResearchTimeoutSeconds = 900
	edge.Reflection.FollowUpSoftDays = 30
	edge.Reflection.FollowUpHardDays = 90
	if err := applyProactiveDefaults(&edge); err != nil {
		t.Errorf("legal boundary rejected: %v", err)
	}
}
