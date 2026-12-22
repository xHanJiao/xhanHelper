package tool

import (
	"context"
	"errors"
	"strings"
	"testing"

	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/llm"
)

type mockNoteEmbedder struct{}

func (m *mockNoteEmbedder) Embed(_ context.Context, _ string) ([]float64, error) {
	return []float64{0.1}, nil
}
func (m *mockNoteEmbedder) ModelName() string { return "mock-embedder" }

type eventSourceStub struct {
	packets []retrieval.ContextPacket
	err     error
}

func (s *eventSourceStub) Name() string { return retrieval.EventSourceName }
func (s *eventSourceStub) Fetch(context.Context, retrieval.SearchOptions) ([]retrieval.ContextPacket, []retrieval.NearMissItem, error) {
	return s.packets, nil, s.err
}
func (s *eventSourceStub) Warmup(context.Context, *llm.Embedder) {}

func TestEventSearchSemantic(t *testing.T) {
	env := setupEventToolDB(t)
	env.seedEvent(t, "e1", "旅行", "计划去杭州")
	env.tool.embedder = &mockNoteEmbedder{}
	env.tool.source = &eventSourceStub{packets: []retrieval.ContextPacket{{
		ID: "e1", Type: "event", Score: 0.9,
		Meta: retrieval.EventMeta{EventID: "e1", Title: "旅行", Summary: "计划去杭州", MemoryCount: 2},
	}}}
	res := env.tool.Execute(env.ec(), "search", mustMarshal(t, map[string]any{"query": "杭州", "top_k": 5}))
	if !res.Success || !containsAll(string(res.Data), "e1", "旅行") {
		t.Fatalf("semantic search: %+v", res)
	}

	env.tool.source = &eventSourceStub{err: errors.New("source down")}
	if res := env.tool.Execute(env.ec(), "search", mustMarshal(t, map[string]string{"query": "杭州"})); res.Success {
		t.Fatal("source error must fail")
	}
	env.tool.embedder = failingToolEmbedder{}
	if res := env.tool.Execute(env.ec(), "search", mustMarshal(t, map[string]string{"query": "杭州"})); res.Success {
		t.Fatal("embed error must fail")
	}
}

func TestEventTool_ErrorBranches(t *testing.T) {
	env := setupEventToolDB(t)
	env.seedEvent(t, "e1", "旅行", "计划")
	ec := env.ec()

	// 关注/取消关注缺会话、已删除事件、关注上限。
	noConv := &ExecuteContext{Ctx: context.Background(), UserID: env.userID}
	if res := env.tool.Execute(noConv, "enable", mustMarshal(t, map[string]string{"name": "旅行"})); res.Success {
		t.Fatal("enable without conversation must fail")
	}
	if res := env.tool.Execute(noConv, "disable", mustMarshal(t, map[string]string{"name": "旅行"})); res.Success {
		t.Fatal("disable without conversation must fail")
	}
	if err := env.event.Delete(context.Background(), env.userID, "e1"); err != nil {
		t.Fatalf("delete event: %v", err)
	}
	env.seedEvent(t, "e2", "已删", "x")
	if err := env.event.Delete(context.Background(), env.userID, "e2"); err != nil {
		t.Fatalf("delete e2: %v", err)
	}
	if res := env.tool.Execute(ec, "enable", mustMarshal(t, map[string]string{"name": "已删"})); res.Success {
		t.Fatal("enable deleted event must fail")
	}
	if res := env.tool.Execute(ec, "update", mustMarshal(t, map[string]string{"name": "已删", "new_name": "新"})); res.Success {
		t.Fatal("update deleted event must fail")
	}

	// 名称解析失败。
	if res := env.tool.Execute(ec, "get", mustMarshal(t, map[string]string{})); res.Success {
		t.Fatal("missing event ref must fail")
	}
	if res := env.tool.Execute(ec, "get", mustMarshal(t, map[string]string{"event_id": "missing"})); res.Success {
		t.Fatal("missing event id must fail")
	}

	// 关闭 DB 后的读写错误分支。
	sqlDB, err := env.db.DB()
	if err != nil {
		t.Fatalf("underlying db: %v", err)
	}
	if err := sqlDB.Close(); err != nil {
		t.Fatalf("close: %v", err)
	}
	if res := env.tool.Execute(ec, "list", nil); res.Success {
		t.Fatal("list on closed db must fail")
	}
	if res := env.tool.Execute(ec, "get", mustMarshal(t, map[string]string{"event_id": "x"})); res.Success {
		t.Fatal("get on closed db must fail")
	}
	if res := env.tool.Execute(ec, "delete", mustMarshal(t, map[string]string{"event_id": "x"})); res.Success {
		t.Fatal("delete on closed db must fail")
	}
	if res := env.tool.Execute(ec, "update", mustMarshal(t, map[string]string{"event_id": "x", "new_name": "n"})); res.Success {
		t.Fatal("update on closed db must fail")
	}
	if res := env.tool.Execute(ec, "merge", mustMarshal(t, map[string]string{"from_id": "a", "to_id": "b"})); res.Success {
		t.Fatal("merge on closed db must fail")
	}
	if res := env.tool.Execute(ec, "search", mustMarshal(t, map[string]string{"keyword": "x"})); res.Success {
		t.Fatal("keyword search on closed db must fail")
	}
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}
