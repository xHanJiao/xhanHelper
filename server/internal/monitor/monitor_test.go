package monitor

import (
	"sync"
	"testing"
	"time"
)

func TestCounterAndTokenTracker(t *testing.T) {
	var c Counter
	if c.SuccessRate() != 0 {
		t.Fatalf("empty counter success rate = %v", c.SuccessRate())
	}
	c.Inc(false)
	c.Inc(true)
	if c.Calls != 2 || c.Errors != 1 || c.SuccessRate() != 0.5 {
		t.Fatalf("counter = %+v rate=%v", c, c.SuccessRate())
	}

	var tk TokenTracker
	tk.Add(10, 5)
	tk.Add(2, 3)
	if tk.PromptTokens != 12 || tk.CompletionTokens != 8 {
		t.Fatalf("token tracker = %+v", tk)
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
	m.IncLLMCall("orch", false)
	m.IncLLMCall("orch", true)
	m.IncLLMCall("orch", false)
	m.IncToolCall("search", "query", false)
	m.IncToolCall("search", "query", true)
	m.IncToolCall("search", "list", false)
	m.IncSSE()
	m.IncSSE()
	m.DecSSE()
	m.RecordPipelineStep("short", 10)
	m.RecordPipelineStep("short", 20)
	m.RecordLLMCall("orch", 100, 10, 5)
	m.RecordLLMCall("orch", 200, 1, 2)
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
	llm := counters["llm_calls"].(map[string]interface{})["orch"].(map[string]interface{})
	if llm["calls"] != int64(3) || llm["errors"] != int64(1) || llm["success_rate"] != 0.666 {
		t.Fatalf("llm counter = %+v", llm)
	}
	tools := counters["tool_calls"].(map[string]interface{})["search"].(map[string]interface{})
	if tools["query"].(map[string]interface{})["calls"] != int64(4) {
		t.Fatalf("tool counter = %+v", tools)
	}
	if counters["sse_connections"] != int64(1) {
		t.Fatalf("sse gauge = %v", counters["sse_connections"])
	}
	tokens := counters["llm_tokens"].(map[string]interface{})["orch"].(map[string]interface{})
	if tokens["prompt_tokens"] != int64(11) || tokens["completion_tokens"] != int64(7) {
		t.Fatalf("tokens = %+v", tokens)
	}
	panics := counters["panic_counts"].(map[string]interface{})["worker"].(map[string]interface{})
	if panics["calls"] != int64(1) {
		t.Fatalf("panic count = %+v", panics)
	}

	lat := snap["latency"].(map[string]interface{})
	if lat["llm"].(map[string]interface{})["orch"].(map[string]interface{})["count"] != 2 {
		t.Fatalf("llm latency = %+v", lat["llm"])
	}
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
				m.IncLLMCall("c", i%2 == 0)
				m.IncToolCall("t", "f", false)
				m.RecordLLMCall("c", int64(j), 1, 1)
			}
		}(i)
	}
	wg.Wait()
	snap := m.Snapshot()
	llm := snap["counters"].(map[string]interface{})["llm_calls"].(map[string]interface{})["c"].(map[string]interface{})
	if llm["calls"] != int64(1000) {
		t.Fatalf("concurrent calls = %v", llm["calls"])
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
	IncLLMCall("g", false)
	IncToolCall("g", "f", false)
	IncSSE()
	DecSSE()
	RecordPipelineStep("g", 1)
	RecordLLMCall("g", 1, 1, 1)
	IncToolCallWithLatency("g", "f", false, 1)
	RecordEmbedding(1)
	RecordRequestLatency(1)
	Register("g", func() any { return nil })
	RecordPanic("g")
}
