package monitor

import (
	"sync"
	"testing"
	"time"
)

func TestCounter(t *testing.T) {
	var c Counter
	if c.SuccessRate() != 0 {
		t.Fatalf("empty counter success rate = %v", c.SuccessRate())
	}
	c.Inc(false)
	c.Inc(true)
	if c.Calls != 2 || c.Errors != 1 || c.SuccessRate() != 0.5 {
		t.Fatalf("counter = %+v rate=%v", c, c.SuccessRate())
	}
}

func TestLatencyTimer(t *testing.T) {
	lt := NewLatencyTimer(time.Hour)
	if stats := lt.Stats(); stats["count"] != 0 || stats["avg_ms"] != 0 {
		t.Fatalf("empty stats = %+v", stats)
	}
	for i := int64(1); i <= 100; i++ {
		lt.Record(i)
	}
	stats := lt.Stats()
	if stats["count"] != 100 || stats["avg_ms"] != 50.5 || stats["p50_ms"] != int64(51) || stats["p99_ms"] != int64(100) {
		t.Fatalf("stats = %+v", stats)
	}
	recent := stats["recent"].([]int64)
	if len(recent) != 100 || recent[99] != 100 {
		t.Fatalf("recent = %v", recent)
	}
	if stats["memory_bytes"] != 100*24 {
		t.Fatalf("memory_bytes = %v", stats["memory_bytes"])
	}

	// maxAge 过期样本被清掉。
	old := NewLatencyTimer(time.Nanosecond)
	old.samples = []LatencySample{{Timestamp: time.Now().Add(-time.Hour), Ms: 1}}
	old.Record(2)
	if got := old.Stats()["count"]; got != 1 {
		t.Fatalf("expired samples should be evicted, count=%v", got)
	}
}

func TestMonitorCountersAndLatency(t *testing.T) {
	m := NewWithAge(time.Hour)
	m.IncToolCall("search", "query", false)
	m.IncToolCall("search", "query", true)
	m.IncToolCall("search", "list", false)
	m.IncSSE()
	m.IncSSE()
	m.DecSSE()
	m.RecordPipelineStep("short", 10)
	m.RecordPipelineStep("short", 20)
	m.IncToolCallWithLatency("search", "query", false, 12)
	m.IncToolCallWithLatency("search", "query", true, 13)
	m.RecordEmbedding(5)
	m.RecordEmbedding(7)
	m.RecordRequestLatency(30)
	m.RecordPanic("worker")
	m.Register("custom", func() any { return "ok" })

	snap := m.Snapshot()
	if snap["uptime_seconds"] == nil || snap["goroutines"] == nil {
		t.Fatalf("snapshot missing basics: %+v", snap)
	}
	counters := snap["counters"].(map[string]interface{})
	tools := counters["tool_calls"].(map[string]interface{})["search"].(map[string]interface{})
	if tools["query"].(map[string]interface{})["calls"] != int64(4) {
		t.Fatalf("tool counter = %+v", tools)
	}
	if counters["sse_connections"] != int64(1) {
		t.Fatalf("sse gauge = %v", counters["sse_connections"])
	}
	panics := counters["panic_counts"].(map[string]interface{})["worker"].(map[string]interface{})
	if panics["calls"] != int64(1) {
		t.Fatalf("panic count = %+v", panics)
	}

	lat := snap["latency"].(map[string]interface{})
	if lat["pipeline"].(map[string]interface{})["short"].(map[string]interface{})["count"] != 2 {
		t.Fatalf("pipeline latency = %+v", lat["pipeline"])
	}
	if lat["tool"].(map[string]interface{})["search"].(map[string]interface{})["query"].(map[string]interface{})["count"] != 2 {
		t.Fatalf("tool latency = %+v", lat["tool"])
	}
	if lat["embedding"].(map[string]interface{})["count"] != 2 || lat["request"].(map[string]interface{})["count"] != 1 {
		t.Fatalf("embedding/request latency = %+v", lat)
	}
	if snap["snapshots"].(map[string]interface{})["custom"] != "ok" {
		t.Fatalf("registered snapshot missing: %+v", snap["snapshots"])
	}
}

func TestMonitorConcurrentCounters(t *testing.T) {
	m := New()
	var wg sync.WaitGroup
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			for j := 0; j < 100; j++ {
				m.IncToolCall("t", "f", false)
			}
		}(i)
	}
	wg.Wait()
	snap := m.Snapshot()
	tools := snap["counters"].(map[string]interface{})["tool_calls"].(map[string]interface{})["t"].(map[string]interface{})
	if tools["f"].(map[string]interface{})["calls"] != int64(1000) {
		t.Fatalf("concurrent calls = %v", tools["f"])
	}
}

func TestMonitorDefaultsAndHelpers(t *testing.T) {
	if New().sampleMaxAge != defaultSampleMaxAge {
		t.Fatal("New should use default max age")
	}
	if round(1.23456) != 1.234 {
		t.Fatalf("round = %v", round(1.23456))
	}
	if roundMB(1024*1024) != 1 {
		t.Fatalf("roundMB = %v", roundMB(1024*1024))
	}
	if Global() == nil {
		t.Fatal("global monitor nil")
	}
	IncToolCall("g", "f", false)
	IncSSE()
	DecSSE()
	RecordPipelineStep("g", 1)
	IncToolCallWithLatency("g", "f", false, 1)
	RecordEmbedding(1)
	RecordRequestLatency(1)
	Register("g", func() any { return nil })
	RecordPanic("g")
}
