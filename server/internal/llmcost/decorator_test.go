package llmcost

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"xhan-helper/internal/llm"
)

// mockRecorder 收集上报的 UsageRecord
type mockRecorder struct {
	mu      sync.Mutex
	records []UsageRecord
}

func (m *mockRecorder) Record(record UsageRecord) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.records = append(m.records, record)
}

func (m *mockRecorder) count() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.records)
}

// mockClient 可定制的 LLMClient
type mockClient struct {
	chatFn     func(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error)
	chatSyncFn func(ctx context.Context, req *llm.ChatRequest) (llm.Message, error)
	modelName  string
}

func (m *mockClient) Chat(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return m.chatFn(ctx, req)
}

func (m *mockClient) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	return m.chatSyncFn(ctx, req)
}

func (m *mockClient) ChatWithRawJSON(ctx context.Context, requestBody json.RawMessage) (llm.Message, error) {
	return llm.Message{}, nil
}

func (m *mockClient) BuildSystemPrompt(base string, tools []llm.ToolDefinition) string {
	return base
}

func (m *mockClient) ModelName() string { return m.modelName }

func waitRecords(r *mockRecorder, n int) bool {
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if r.count() >= n {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

func TestWrapLLMClient_NilRecorder_ReturnsInner(t *testing.T) {
	inner := &mockClient{modelName: "flash"}
	got := WrapLLMClient(inner, nil)
	if got != inner {
		t.Fatal("nil recorder should return inner client unchanged")
	}
}

func TestChat_RecordsUsageFromDoneEvent(t *testing.T) {
	rec := &mockRecorder{}
	inner := &mockClient{
		modelName: "deepseek-v4-flash",
		chatFn: func(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
			time.Sleep(3 * time.Millisecond) // 让耗时断言不依赖调度速度
			ch := make(chan *llm.StreamEvent, 2)
			ch <- &llm.StreamEvent{Type: "text_delta", Content: "hi"}
			ch <- &llm.StreamEvent{Type: "done", Usage: &llm.Usage{PromptTokens: 100, PromptCacheHitTokens: 60, PromptCacheMissTokens: 40, CompletionTokens: 50, TotalTokens: 150}}
			close(ch)
			return ch, nil
		},
	}
	tracker := WrapLLMClient(inner, rec).(*CostTracker)

	ctx := WithScenario(context.Background(), SubReActLoop, ScenarioSpec{
		ConvID: "conv-1",
		UserID: "user-1",
	})
	ch, err := tracker.Chat(ctx, &llm.ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var events []*llm.StreamEvent
	for evt := range ch {
		events = append(events, evt)
	}
	if len(events) != 2 {
		t.Fatalf("expected 2 events forwarded, got %d", len(events))
	}
	if !waitRecords(rec, 1) {
		t.Fatal("record not reported within timeout")
	}

	got := rec.records[0]
	if got.Category != CategoryMainChat || got.SubCategory != SubReActLoop {
		t.Errorf("scenario mismatch: %+v", got)
	}
	if got.ConvID != "conv-1" || got.UserID != "user-1" {
		t.Errorf("conv/user mismatch: %+v", got)
	}
	if got.Model != "deepseek-v4-flash" {
		t.Errorf("model mismatch: %s", got.Model)
	}
	if got.TotalTokens != 150 || got.PromptTokens != 100 || got.CompletionTokens != 50 {
		t.Errorf("token mismatch: %+v", got)
	}
	if got.PromptCacheHitTokens != 60 || got.PromptCacheMissTokens != 40 {
		t.Errorf("cache token mismatch: %+v", got)
	}
	if got.Status != StatusOK {
		t.Errorf("status = %q, want ok", got.Status)
	}
	if got.LatencyMs < 3 {
		t.Errorf("latency should cover the call duration: %d", got.LatencyMs)
	}
	if got.Date.IsZero() {
		t.Error("Date should be set")
	}
}

func TestChat_DoneEventWithoutUsage_Skips(t *testing.T) {
	rec := &mockRecorder{}
	inner := &mockClient{
		chatFn: func(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
			ch := make(chan *llm.StreamEvent, 1)
			ch <- &llm.StreamEvent{Type: "done"} // Usage nil
			close(ch)
			return ch, nil
		},
	}
	tracker := WrapLLMClient(inner, rec).(*CostTracker)
	ch, err := tracker.Chat(context.Background(), &llm.ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	time.Sleep(50 * time.Millisecond)
	if rec.count() != 0 {
		t.Fatalf("expected no records for nil usage, got %d", rec.count())
	}
}

func TestChatSync_RecordsUsage(t *testing.T) {
	rec := &mockRecorder{}
	inner := &mockClient{
		modelName: "deepseek-v4-pro",
		chatSyncFn: func(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{
				Usage: &llm.Usage{PromptTokens: 10, CompletionTokens: 20, TotalTokens: 30},
			}, nil
		},
	}
	tracker := WrapLLMClient(inner, rec).(*CostTracker)

	ctx := WithScenario(context.Background(), SubEventAssemble, ScenarioSpec{})
	if _, err := tracker.ChatSync(ctx, &llm.ChatRequest{UserID: "user-9"}); err != nil {
		t.Fatal(err)
	}
	if !waitRecords(rec, 1) {
		t.Fatal("record not reported within timeout")
	}

	got := rec.records[0]
	if got.Category != CategoryPostChat || got.SubCategory != SubEventAssemble {
		t.Errorf("scenario mismatch: %+v", got)
	}
	// scenario.UserID 为空时 fallback 到 req.UserID
	if got.UserID != "user-9" {
		t.Errorf("user fallback mismatch: %s", got.UserID)
	}
	if got.TotalTokens != 30 {
		t.Errorf("token mismatch: %+v", got)
	}
	if got.Status != StatusOK {
		t.Errorf("status = %q, want ok", got.Status)
	}
}

func TestChat_ImmediateError_RecordsError(t *testing.T) {
	rec := &mockRecorder{}
	inner := &mockClient{
		modelName: "flash",
		chatFn: func(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
			return nil, errors.New("upstream down")
		},
	}
	tracker := WrapLLMClient(inner, rec).(*CostTracker)
	if _, err := tracker.Chat(context.Background(), &llm.ChatRequest{UserID: "u1"}); err == nil {
		t.Fatal("expected error")
	}
	if !waitRecords(rec, 1) {
		t.Fatal("error record not reported")
	}
	got := rec.records[0]
	if got.Status != StatusError || got.UserID != "u1" || got.Model != "flash" {
		t.Errorf("error record mismatch: %+v", got)
	}
	if got.TotalTokens != 0 {
		t.Errorf("error record should have zero tokens: %+v", got)
	}
}

func TestChat_StreamErrorEvent_RecordsOnlyOnce(t *testing.T) {
	rec := &mockRecorder{}
	inner := &mockClient{
		modelName: "flash",
		chatFn: func(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
			ch := make(chan *llm.StreamEvent, 2)
			ch <- &llm.StreamEvent{Type: "error", Error: "boom"}
			ch <- &llm.StreamEvent{Type: "error", Error: "boom again"}
			close(ch)
			return ch, nil
		},
	}
	tracker := WrapLLMClient(inner, rec).(*CostTracker)
	ch, err := tracker.Chat(context.Background(), &llm.ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if !waitRecords(rec, 1) {
		t.Fatal("error record not reported")
	}
	time.Sleep(50 * time.Millisecond)
	if rec.count() != 1 {
		t.Fatalf("expected exactly one record, got %d", rec.count())
	}
	if rec.records[0].Status != StatusError {
		t.Errorf("status = %q, want error", rec.records[0].Status)
	}
}

func TestChat_CancelOnContextCancel_RecordsCancel(t *testing.T) {
	rec := &mockRecorder{}
	inner := &mockClient{
		modelName: "flash",
		chatFn: func(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
			ch := make(chan *llm.StreamEvent)
			close(ch)
			return ch, nil
		},
	}
	tracker := WrapLLMClient(inner, rec).(*CostTracker)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	ch, err := tracker.Chat(ctx, &llm.ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if !waitRecords(rec, 1) {
		t.Fatal("cancel record not reported")
	}
	if rec.records[0].Status != StatusCancel {
		t.Errorf("status = %q, want cancel", rec.records[0].Status)
	}
}

func TestChat_SyncErrorWithCanceledContext_RecordsCancel(t *testing.T) {
	rec := &mockRecorder{}
	inner := &mockClient{
		chatFn: func(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
			return nil, context.Canceled
		},
	}
	tracker := WrapLLMClient(inner, rec).(*CostTracker)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tracker.Chat(ctx, &llm.ChatRequest{}); err == nil {
		t.Fatal("expected error")
	}
	if !waitRecords(rec, 1) {
		t.Fatal("cancel record not reported")
	}
	if rec.records[0].Status != StatusCancel {
		t.Errorf("status = %q, want cancel", rec.records[0].Status)
	}
}

func TestChatSync_CanceledContext_RecordsCancel(t *testing.T) {
	rec := &mockRecorder{}
	inner := &mockClient{
		chatSyncFn: func(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{}, context.Canceled
		},
	}
	tracker := WrapLLMClient(inner, rec).(*CostTracker)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := tracker.ChatSync(ctx, &llm.ChatRequest{}); err == nil {
		t.Fatal("expected error")
	}
	if !waitRecords(rec, 1) {
		t.Fatal("cancel record not reported")
	}
	if rec.records[0].Status != StatusCancel {
		t.Errorf("status = %q, want cancel", rec.records[0].Status)
	}
}

func TestChat_DeadlineWithoutEvents_RecordsError(t *testing.T) {
	rec := &mockRecorder{}
	inner := &mockClient{
		chatFn: func(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
			ch := make(chan *llm.StreamEvent)
			close(ch)
			return ch, nil
		},
	}
	tracker := WrapLLMClient(inner, rec).(*CostTracker)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	ch, err := tracker.Chat(ctx, &llm.ChatRequest{})
	if err != nil {
		t.Fatal(err)
	}
	for range ch {
	}
	if !waitRecords(rec, 1) {
		t.Fatal("deadline record not reported")
	}
	if rec.records[0].Status != StatusError {
		t.Errorf("status = %q, want error", rec.records[0].Status)
	}
}

func TestChatSync_ErrorRecordsErrorAndNilUsageSkips(t *testing.T) {
	t.Run("error", func(t *testing.T) {
		rec := &mockRecorder{}
		inner := &mockClient{
			modelName: "flash",
			chatSyncFn: func(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
				return llm.Message{}, context.DeadlineExceeded
			},
		}
		tracker := WrapLLMClient(inner, rec).(*CostTracker)
		if _, err := tracker.ChatSync(context.Background(), &llm.ChatRequest{UserID: "u2"}); err == nil {
			t.Fatal("expected error")
		}
		if !waitRecords(rec, 1) {
			t.Fatal("error record not reported")
		}
		if rec.records[0].Status != StatusError || rec.records[0].TotalTokens != 0 || rec.records[0].UserID != "u2" {
			t.Fatalf("error record mismatch: %+v", rec.records[0])
		}
	})

	t.Run("nil usage", func(t *testing.T) {
		rec := &mockRecorder{}
		inner := &mockClient{
			chatSyncFn: func(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
				return llm.Message{}, nil // Usage nil
			},
		}
		tracker := WrapLLMClient(inner, rec).(*CostTracker)
		if _, err := tracker.ChatSync(context.Background(), &llm.ChatRequest{}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(50 * time.Millisecond)
		if rec.count() != 0 {
			t.Fatal("should not record on nil usage")
		}
	})
}

func TestChatSync_NoScenario_SkipsRecordButKeepsUserFallback(t *testing.T) {
	rec := &mockRecorder{}
	inner := &mockClient{
		modelName: "flash",
		chatSyncFn: func(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Usage: &llm.Usage{TotalTokens: 1}}, nil
		},
	}
	tracker := WrapLLMClient(inner, rec).(*CostTracker)
	// 无 Scenario 的 ctx
	if _, err := tracker.ChatSync(context.Background(), &llm.ChatRequest{UserID: "u"}); err != nil {
		t.Fatal(err)
	}
	if !waitRecords(rec, 1) {
		t.Fatal("record not reported")
	}
	if rec.records[0].UserID != "u" {
		t.Errorf("user fallback mismatch: %s", rec.records[0].UserID)
	}
}

func TestRecord_CarriesAnchorMsgID(t *testing.T) {
	t.Run("chat done", func(t *testing.T) {
		rec := &mockRecorder{}
		inner := &mockClient{
			modelName: "flash",
			chatFn: func(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
				ch := make(chan *llm.StreamEvent, 1)
				ch <- &llm.StreamEvent{Type: "done", Usage: &llm.Usage{TotalTokens: 1}}
				close(ch)
				return ch, nil
			},
		}
		tracker := WrapLLMClient(inner, rec).(*CostTracker)
		ctx := WithTurnAnchor(context.Background(), "msg-chat")
		ctx = WithScenario(ctx, SubReActLoop, ScenarioSpec{UserID: "u1", ConvID: "c1"})
		ch, err := tracker.Chat(ctx, &llm.ChatRequest{})
		if err != nil {
			t.Fatal(err)
		}
		for range ch {
		}
		if !waitRecords(rec, 1) {
			t.Fatal("record not reported")
		}
		if rec.records[0].AnchorMsgID != "msg-chat" {
			t.Errorf("AnchorMsgID = %q, want msg-chat", rec.records[0].AnchorMsgID)
		}
	})
	t.Run("chat error", func(t *testing.T) {
		rec := &mockRecorder{}
		inner := &mockClient{
			modelName: "flash",
			chatFn: func(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
				return nil, errors.New("boom")
			},
		}
		tracker := WrapLLMClient(inner, rec).(*CostTracker)
		ctx := WithTurnAnchor(context.Background(), "msg-err")
		ctx = WithScenario(ctx, SubVerify, ScenarioSpec{UserID: "u1"})
		if _, err := tracker.Chat(ctx, &llm.ChatRequest{}); err == nil {
			t.Fatal("expected error")
		}
		if !waitRecords(rec, 1) {
			t.Fatal("error record not reported")
		}
		if rec.records[0].AnchorMsgID != "msg-err" || rec.records[0].Status != StatusError {
			t.Errorf("record = %+v", rec.records[0])
		}
	})
	t.Run("chat cancel", func(t *testing.T) {
		rec := &mockRecorder{}
		inner := &mockClient{
			modelName: "flash",
			chatFn: func(ctx context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
				ch := make(chan *llm.StreamEvent)
				close(ch)
				return ch, nil
			},
		}
		tracker := WrapLLMClient(inner, rec).(*CostTracker)
		parent, cancel := context.WithCancel(context.Background())
		ctx := WithTurnAnchor(parent, "msg-cancel")
		ctx = WithScenario(ctx, SubSubAgentRun, ScenarioSpec{UserID: "u1"})
		cancel()
		ch, err := tracker.Chat(ctx, &llm.ChatRequest{})
		if err != nil {
			t.Fatal(err)
		}
		for range ch {
		}
		if !waitRecords(rec, 1) {
			t.Fatal("cancel record not reported")
		}
		if rec.records[0].AnchorMsgID != "msg-cancel" || rec.records[0].Status != StatusCancel {
			t.Errorf("record = %+v", rec.records[0])
		}
	})
	t.Run("chat sync error", func(t *testing.T) {
		rec := &mockRecorder{}
		inner := &mockClient{
			modelName: "flash",
			chatSyncFn: func(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
				return llm.Message{}, errors.New("sync boom")
			},
		}
		tracker := WrapLLMClient(inner, rec).(*CostTracker)
		ctx := WithTurnAnchor(context.Background(), "msg-sync")
		ctx = WithScenario(ctx, SubReminderGen, ScenarioSpec{UserID: "u1"})
		if _, err := tracker.ChatSync(ctx, &llm.ChatRequest{}); err == nil {
			t.Fatal("expected error")
		}
		if !waitRecords(rec, 1) {
			t.Fatal("sync error record not reported")
		}
		if rec.records[0].AnchorMsgID != "msg-sync" {
			t.Errorf("AnchorMsgID = %q, want msg-sync", rec.records[0].AnchorMsgID)
		}
	})
}

func TestRecord_ScenarioAnchorAnomalies(t *testing.T) {
	newTracker := func() (*CostTracker, *mockRecorder) {
		rec := &mockRecorder{}
		inner := &mockClient{
			modelName: "flash",
			chatSyncFn: func(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
				return llm.Message{Usage: &llm.Usage{TotalTokens: 1}}, nil
			},
		}
		return WrapLLMClient(inner, rec).(*CostTracker), rec
	}

	t.Run("missing anchor counted but recorded", func(t *testing.T) {
		ResetScenarioAnomalyCounts()
		tracker, rec := newTracker()
		ctx := WithScenario(context.Background(), SubReActLoop, ScenarioSpec{UserID: "u1"})
		if _, err := tracker.ChatSync(ctx, &llm.ChatRequest{}); err != nil {
			t.Fatal(err)
		}
		if !waitRecords(rec, 1) {
			t.Fatal("record not reported")
		}
		missing, unexpected, unregistered := ScenarioAnomalyCounts()
		if missing != 1 || unexpected != 0 || unregistered != 0 {
			t.Errorf("counts = %d/%d/%d, want 1/0/0", missing, unexpected, unregistered)
		}
		if rec.records[0].AnchorMsgID != "" || rec.records[0].SubCategory != SubReActLoop {
			t.Errorf("record = %+v", rec.records[0])
		}
	})

	t.Run("unexpected anchor counted", func(t *testing.T) {
		ResetScenarioAnomalyCounts()
		tracker, rec := newTracker()
		ctx := WithTurnAnchor(context.Background(), "msg-1")
		ctx = WithScenario(ctx, SubCompaction, ScenarioSpec{UserID: "u1"})
		if _, err := tracker.ChatSync(ctx, &llm.ChatRequest{}); err != nil {
			t.Fatal(err)
		}
		if !waitRecords(rec, 1) {
			t.Fatal("record not reported")
		}
		missing, unexpected, unregistered := ScenarioAnomalyCounts()
		if missing != 0 || unexpected != 1 || unregistered != 0 {
			t.Errorf("counts = %d/%d/%d, want 0/1/0", missing, unexpected, unregistered)
		}
	})

	t.Run("unregistered scenario counted", func(t *testing.T) {
		ResetScenarioAnomalyCounts()
		tracker, rec := newTracker()
		if _, err := tracker.ChatSync(context.Background(), &llm.ChatRequest{}); err != nil {
			t.Fatal(err)
		}
		if !waitRecords(rec, 1) {
			t.Fatal("record not reported")
		}
		missing, unexpected, unregistered := ScenarioAnomalyCounts()
		if missing != 0 || unexpected != 0 || unregistered != 1 {
			t.Errorf("counts = %d/%d/%d, want 0/0/1", missing, unexpected, unregistered)
		}
	})
}
