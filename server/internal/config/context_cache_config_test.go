package config

import "testing"

func intPtr(v int) *int { return &v }

func TestEventRetentionDaysDefaultAndExplicitZero(t *testing.T) {
	var w SourceWeights
	if got := w.EffectiveEventRetentionDays(); got != 365 {
		t.Fatalf("default retention days = %d, want 365", got)
	}
	w.RetentionDays = intPtr(30)
	if got := w.EffectiveEventRetentionDays(); got != 30 {
		t.Fatalf("configured retention days = %d, want 30", got)
	}
	w.RetentionDays = intPtr(0)
	if got := w.EffectiveEventRetentionDays(); got != 0 {
		t.Fatalf("explicit 0 should disable retention, got %d", got)
	}
	w.RetentionDays = intPtr(-1)
	if got := w.EffectiveEventRetentionDays(); got != -1 {
		t.Fatalf("negative retention should disable, got %d", got)
	}

	// merge：base 365，env 显式 0 必须覆盖（<=0 关闭）。
	base := Config{}
	base.Retrieval.Event.RetentionDays = intPtr(365)
	merge(&base, &Config{})
	if *base.Retrieval.Event.RetentionDays != 365 {
		t.Fatal("absent env must keep base retention")
	}
	merge(&base, &Config{Retrieval: RetrievalConfig{Event: SourceWeights{RetentionDays: intPtr(0)}}})
	if *base.Retrieval.Event.RetentionDays != 0 {
		t.Fatalf("explicit 0 must override base, got %d", *base.Retrieval.Event.RetentionDays)
	}
	// event 其它权重也参与 merge（此前漏 merge Event）
	merge(&base, &Config{Retrieval: RetrievalConfig{Event: SourceWeights{FreshnessDecay: 0.02, Threshold: 0.7, Limit: 9}}})
	if base.Retrieval.Event.FreshnessDecay != 0.02 || base.Retrieval.Event.Threshold != 0.7 || base.Retrieval.Event.Limit != 9 {
		t.Fatalf("event weights merge wrong: %+v", base.Retrieval.Event)
	}
}

func TestCompactionResourceExtraMaxCharsDefaultAndMerge(t *testing.T) {
	var c CompactionConfig
	if got := c.EffectiveResourceExtraMaxChars(); got != 50000 {
		t.Fatalf("default resource_extra max = %d, want 50000", got)
	}
	c.ResourceExtraMaxChars = intPtr(12345)
	if got := c.EffectiveResourceExtraMaxChars(); got != 12345 {
		t.Fatalf("configured max = %d", got)
	}
	c.ResourceExtraMaxChars = intPtr(0)
	if got := c.EffectiveResourceExtraMaxChars(); got != 0 {
		t.Fatalf("explicit 0 should disable cap, got %d", got)
	}
	c.ResourceExtraMaxChars = intPtr(-1)
	if got := c.EffectiveResourceExtraMaxChars(); got != -1 {
		t.Fatalf("negative should pass through, got %d", got)
	}

	base := Config{}
	base.Compaction.ResourceExtraMaxChars = intPtr(50000)
	merge(&base, &Config{})
	if *base.Compaction.ResourceExtraMaxChars != 50000 {
		t.Fatal("absent env must keep base max")
	}
	merge(&base, &Config{Compaction: CompactionConfig{ResourceExtraMaxChars: intPtr(0)}})
	if *base.Compaction.ResourceExtraMaxChars != 0 {
		t.Fatalf("explicit 0 must override base, got %d", *base.Compaction.ResourceExtraMaxChars)
	}
	merge(&base, &Config{Compaction: CompactionConfig{ResourceExtraMaxChars: intPtr(777)}})
	if *base.Compaction.ResourceExtraMaxChars != 777 {
		t.Fatalf("positive override wrong: %d", *base.Compaction.ResourceExtraMaxChars)
	}
	// 现有阈值/保留下限字段回归
	if (CompactionConfig{}).EffectiveThresholdTokens() != 150000 || (CompactionConfig{}).EffectiveKeepTokens() != 15000 || (CompactionConfig{}).EffectiveMaxOutputTokens() != 32000 {
		t.Fatal("compaction defaults drifted")
	}
}
