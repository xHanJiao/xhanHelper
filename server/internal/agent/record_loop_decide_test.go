package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
)

func TestRecordDecisionLoop_PreRetrieveNeighbors(t *testing.T) {
	f := setupRecordLoopIO(t)
	f.store.Upsert(model.VectorPrefixMemory+"mem00001", []float64{1, 0}, map[string]string{
		"type": model.VectorTypeMemory, "user_id": "u1", "topic": "旅行", "content": "杭州",
	})
	f.store.Upsert(model.VectorPrefixMemory+"mem00002", []float64{0, 1}, map[string]string{
		"type": model.VectorTypeMemory, "user_id": "u1", "topic": "记账", "content": "账单",
	})
	f.store.Upsert(model.VectorPrefixNote+"note0001", []float64{1, 0}, map[string]string{
		"type": model.VectorTypeNote, "user_id": "u1", "topic": "旅行", "content": "攻略",
	})
	f.store.Upsert(model.VectorPrefixMemory+"other", []float64{1, 0}, map[string]string{
		"type": model.VectorTypeMemory, "user_id": "u2", "topic": "旅行", "content": "别人的",
	})

	d := NewRecordDecisionLoop(f.deps, RecordLoopConfig{NeighborThresh: 0.5, NeighborTopK: 5}, "post_chat")
	neighbors, vec, err := d.preRetrieve(context.Background(), "u1", "杭州旅行")
	if err != nil {
		t.Fatalf("preRetrieve: %v", err)
	}
	if len(vec) == 0 || len(neighbors) != 2 {
		t.Fatalf("expected 2 neighbors (memory+note) above threshold, got %+v", neighbors)
	}
	got := map[string]string{}
	for _, n := range neighbors {
		got[n.ID] = n.Type
	}
	if got["mem00001"] != model.EntityTypeMemory || got["note0001"] != model.EntityTypeNote {
		t.Errorf("unexpected neighbors: %+v", neighbors)
	}
	if _, ok := got["mem00002"]; ok {
		t.Error("orthogonal vector must be below threshold")
	}
	if _, ok := got["other"]; ok {
		t.Error("other user's vector must be filtered")
	}

	d.deps.Embedder = &recordEmbedder{err: gorm.ErrInvalidDB}
	if _, _, err := d.preRetrieve(context.Background(), "u1", "x"); err == nil {
		t.Fatal("embed error must surface")
	}
}

func TestConfirmTopNeighbor(t *testing.T) {
	d := &RecordDecisionLoop{cfg: RecordLoopConfig{ConfirmThresh: 0.8}}
	neighbors := []recordNeighbor{
		{ID: "note-high", Type: model.EntityTypeNote, Score: 0.99},
		{ID: "mem-low", Type: model.EntityTypeMemory, Score: 0.7},
		{ID: "mem-high", Type: model.EntityTypeMemory, Score: 0.9},
		{ID: "mem-lower", Type: model.EntityTypeMemory, Score: 0.85},
	}
	if got := d.confirmTopNeighbor(neighbors); got != "mem-high" {
		t.Fatalf("expected best memory above threshold, got %q", got)
	}
	if got := d.confirmTopNeighbor([]recordNeighbor{{ID: "mem", Type: model.EntityTypeMemory, Score: 0.1}}); got != "" {
		t.Fatalf("below-threshold neighbor must not confirm, got %q", got)
	}
	if got := d.confirmTopNeighbor(nil); got != "" {
		t.Fatalf("empty neighbors must not confirm, got %q", got)
	}
}

func TestRecordDecisionLoop_DecideConfirmAndSave(t *testing.T) {
	f := setupRecordLoopIO(t)
	f.seedMemory(t, "mem00001", "旅行", "杭州旅行计划")
	f.store.Upsert(model.VectorPrefixMemory+"mem00001", []float64{1, 0}, map[string]string{
		"type": model.VectorTypeMemory, "user_id": "u1", "topic": "旅行", "content": "杭州旅行计划",
	})

	// NONE：模型不调工具 → 对最高分记忆近邻做 confirm。
	mock := &syncMockLLM{responses: []llm.Message{
		{Content: "旅行"},   // nameTopic
		{Content: "无需写入"}, // 决策循环终局
	}}
	d := NewRecordDecisionLoop(f.deps, RecordLoopConfig{
		MaxIterations: 8, NeighborThresh: 0.5, NeighborTopK: 5, ConfirmThresh: 0.8,
	}, "post_chat")
	d.deps.FlashLLM = mock
	res, err := d.Decide(context.Background(), "u1", "", recordCandidate{
		Summary: "杭州旅行计划", Facts: nil, Topic: "旅行",
	})
	if err != nil {
		t.Fatalf("Decide: %v", err)
	}
	if res.Action != "confirm" || res.ID != "mem00001" {
		t.Fatalf("expected confirm mem00001, got %+v", res)
	}

	// 写入：模型调 memory__save_memory，结果里应映射成 add。
	f.store.Delete(model.VectorPrefixMemory + "mem00001")
	mock = &syncMockLLM{responses: []llm.Message{
		{Content: "旅行"},
		{ToolCalls: []llm.ToolCall{
			{ID: "call-1", Function: llm.ToolCallFunction{
				Name: "memory__save_memory", Arguments: `{"topic":"旅行","summary":"计划去杭州"}`,
			}},
		}},
		{Content: "完成"},
	}}
	d = NewRecordDecisionLoop(f.deps, RecordLoopConfig{
		MaxIterations: 2, NeighborThresh: 0.5, NeighborTopK: 5, ConfirmThresh: 0.8,
	}, "post_chat")
	d.deps.FlashLLM = mock
	res, err = d.Decide(context.Background(), "u1", "", recordCandidate{
		Summary: "计划去杭州", Topic: "旅行",
	})
	if err != nil {
		t.Fatalf("Decide save: %v", err)
	}
	if res.Action != "add" || res.ID == "" {
		t.Fatalf("expected add, got %+v", res)
	}
	if m, err := f.memRepo.FindByID(context.Background(), "u1", res.ID); err != nil || m == nil {
		t.Fatalf("memory not persisted: %+v %v", m, err)
	}
}

func TestRecordInline_DropsFactsWithoutConversation(t *testing.T) {
	f := setupRecordLoopIO(t)
	mock := &syncMockLLM{responses: []llm.Message{
		{Content: "旅行"},
		{Content: "无需写入"},
	}}
	d := NewRecordDecisionLoop(f.deps, RecordLoopConfig{NeighborThresh: 0.5}, "inline")
	d.deps.FlashLLM = mock
	raw, err := d.RecordInline(context.Background(), "u1", "", "旅行", "计划去杭州", []string{"我想去杭州"})
	if err != nil {
		t.Fatalf("RecordInline: %v", err)
	}
	var out map[string]string
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode result: %v", err)
	}
	if out["action"] != "none" {
		t.Fatalf("unexpected action: %s", raw)
	}
	if _, ok := out["topic"]; ok {
		t.Fatalf("no write must not carry card fields: %s", raw)
	}
	if _, ok := out["memory_value"]; ok {
		t.Fatalf("no write must not carry card fields: %s", raw)
	}
	// convID 为空 → facts 全部丢弃，决策循环不应把它们写进记忆。
	if f.store.Size() != 0 {
		t.Fatalf("no memory should be written, store size=%d", f.store.Size())
	}
}

func TestRecordInline_CardFieldsForAddUseFinalTopic(t *testing.T) {
	f := setupRecordLoopIO(t)
	mock := &syncMockLLM{responses: []llm.Message{
		{Content: "旅行"}, // nameTopic 定稿：入参 topic 被改写
		{ToolCalls: []llm.ToolCall{
			{ID: "call-1", Function: llm.ToolCallFunction{
				Name: "memory__save_memory", Arguments: `{"topic":"入参主题","summary":"计划十月去杭州"}`,
			}},
		}},
		{Content: "完成"},
	}}
	d := NewRecordDecisionLoop(f.deps, RecordLoopConfig{MaxIterations: 2, NeighborThresh: 0.5}, "inline")
	d.deps.FlashLLM = mock
	raw, err := d.RecordInline(context.Background(), "u1", "", "入参主题", "计划去杭州", nil)
	if err != nil {
		t.Fatalf("RecordInline: %v", err)
	}
	var out map[string]string
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode result: %v (%s)", err, raw)
	}
	if out["action"] != "add" || out["id"] == "" {
		t.Fatalf("unexpected result: %s", raw)
	}
	if out["topic"] != "旅行" || out["memory_value"] != "计划十月去杭州" {
		t.Fatalf("card fields must use persisted memory, got %+v", out)
	}
	m, err := f.memRepo.FindByID(context.Background(), "u1", out["id"])
	if err != nil || m == nil {
		t.Fatalf("memory not persisted: %+v %v", m, err)
	}
	if m.Topic != out["topic"] || m.MemoryValue != out["memory_value"] {
		t.Fatalf("card fields differ from DB: card=%+v db=%+v", out, m)
	}
}

func TestRecordInline_CardFieldsForUpdateUsePersistedValue(t *testing.T) {
	f := setupRecordLoopIO(t)
	f.seedMemory(t, "mem00001", "旅行", "旧计划")
	f.store.Upsert(model.VectorPrefixMemory+"mem00001", []float64{1, 0}, map[string]string{
		"type": model.VectorTypeMemory, "user_id": "u1", "topic": "旅行", "content": "旧计划",
	})
	mock := &syncMockLLM{responses: []llm.Message{
		{Content: "旅行"},
		{ToolCalls: []llm.ToolCall{
			{ID: "call-1", Function: llm.ToolCallFunction{
				Name: "memory__update_memory", Arguments: `{"target_id":"mem00001","summary":"改期到十一月"}`,
			}},
		}},
		{Content: "完成"},
	}}
	d := NewRecordDecisionLoop(f.deps, RecordLoopConfig{MaxIterations: 2, NeighborThresh: 0.5}, "inline")
	d.deps.FlashLLM = mock
	raw, err := d.RecordInline(context.Background(), "u1", "", "旅行", "改期到十一月", nil)
	if err != nil {
		t.Fatalf("RecordInline: %v", err)
	}
	var out map[string]string
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode result: %v (%s)", err, raw)
	}
	if out["action"] != "update" || out["id"] != "mem00001" {
		t.Fatalf("unexpected result: %s", raw)
	}
	if out["topic"] != "旅行" || out["memory_value"] != "改期到十一月" {
		t.Fatalf("card fields must use persisted memory, got %+v", out)
	}
}

func TestAddCardFields_DegradesOnLookupError(t *testing.T) {
	f := setupRecordLoopIO(t)
	sqlDB, err := f.db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close db: %v", err)
	}

	d := &RecordDecisionLoop{deps: f.deps}
	out := map[string]string{"action": "add", "id": "mem00001", "summary": "x"}
	d.addCardFields(context.Background(), "u1", &recordLoopResult{Action: "add", ID: "mem00001"}, out)

	if _, ok := out["topic"]; ok {
		t.Fatalf("lookup error must not write topic: %+v", out)
	}
	if _, ok := out["memory_value"]; ok {
		t.Fatalf("lookup error must not write memory_value: %+v", out)
	}
	if out["action"] != "add" || out["id"] != "mem00001" || out["summary"] != "x" {
		t.Fatalf("lookup error must keep original fields: %+v", out)
	}
}

func TestAddCardFields_SkipsNonWriteActions(t *testing.T) {
	// MemRepo 故意置 nil：非 add/update 根本不该查库。
	d := &RecordDecisionLoop{deps: &RecordDeps{}}
	for _, action := range []string{"none", "confirm", "delete"} {
		out := map[string]string{"action": action, "id": "m1"}
		d.addCardFields(context.Background(), "u1", &recordLoopResult{Action: action, ID: "m1"}, out)
		if len(out) != 2 {
			t.Fatalf("%s must not touch card fields: %+v", action, out)
		}
	}
}

func TestVerifyInlineFacts_Branches(t *testing.T) {
	f := setupRecordLoopIO(t)
	d := NewRecordDecisionLoop(f.deps, RecordLoopConfig{}, "inline")
	ctx := context.Background()

	if kept, dropped := d.verifyInlineFacts(ctx, "u1", "c1", nil); kept != nil || dropped != 0 {
		t.Fatalf("empty facts must be a no-op: %v %d", kept, dropped)
	}
	if kept, dropped := d.verifyInlineFacts(ctx, "u1", "", []string{"原话"}); kept != nil || dropped != 1 {
		t.Fatalf("empty convID must drop all facts: %v %d", kept, dropped)
	}

	// 会话里有匹配的 user 原话 → 保留；改写过的丢弃。
	if err := f.deps.MsgRepo.Create(ctx, &model.Message{
		ID: "msg00001", ConversationID: "c1", UserID: "u1", Role: "user",
		Content: "我想去杭州，下个月出发", Status: model.MsgStatusNormal,
	}); err != nil {
		t.Fatalf("seed message: %v", err)
	}
	kept, dropped := d.verifyInlineFacts(ctx, "u1", "c1", []string{"我想去杭州", "改写过的话"})
	if len(kept) != 1 || kept[0] != "我想去杭州" || dropped != 1 {
		t.Fatalf("unexpected verification: %v dropped=%d", kept, dropped)
	}

	// repo 报错 → 丢弃全部，不进去决策循环。
	sqlDB, err := f.db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if kept, dropped := d.verifyInlineFacts(ctx, "u1", "c1", []string{"原话"}); kept != nil || dropped != 1 {
		t.Fatalf("repo error must drop all facts: %v %d", kept, dropped)
	}
}

func TestDecide_Errors(t *testing.T) {
	f := setupRecordLoopIO(t)
	mock := &syncMockLLM{responses: []llm.Message{
		{Content: "旅行"},
		{Content: "%%%"},
	}}
	d := NewRecordDecisionLoop(f.deps, RecordLoopConfig{}, "post_chat")
	d.deps.FlashLLM = mock
	res, err := d.Decide(context.Background(), "u1", "", recordCandidate{Summary: "x"})
	if err != nil {
		t.Fatalf("Decide should accept a no-tool final answer: %v", err)
	}
	if res.Action != "none" {
		t.Fatalf("no write and no neighbor should be none, got %+v", res)
	}

	d.deps.Embedder = &recordEmbedder{err: gorm.ErrInvalidDB}
	if _, err := d.Decide(context.Background(), "u1", "", recordCandidate{Summary: "x"}); err == nil ||
		!strings.Contains(err.Error(), "pre-retrieve") {
		t.Fatalf("pre-retrieve error must surface, got %v", err)
	}
}
