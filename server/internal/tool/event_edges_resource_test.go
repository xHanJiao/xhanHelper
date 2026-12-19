package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
)

type eventStubSource struct {
	pkts []retrieval.ContextPacket
	err  error
}

func (s *eventStubSource) Name() string { return retrieval.EventSourceName }
func (s *eventStubSource) Fetch(context.Context, retrieval.SearchOptions) ([]retrieval.ContextPacket, []retrieval.NearMissItem, error) {
	return s.pkts, nil, s.err
}
func (s *eventStubSource) Warmup(context.Context, *llm.Embedder) {}

func TestEventTool_ErrorAndEdgePaths(t *testing.T) {
	env := setupEventToolDB(t)
	ctx := context.Background()

	// NewEventTool maxPinned<=0 default
	et := NewEventTool(env.event, env.mem, env.conv, nil, nil, 0)
	if et.maxPinned != 3 || et.recentWindowDays != 14 || et.recentMemories != 3 || et.pinMemories != 20 {
		t.Fatalf("defaults wrong: %+v", et)
	}
	// formatEventResourceTime zero
	if formatEventResourceTime(time.Time{}) != "" {
		t.Fatal("zero time should format empty")
	}
	// unknown action
	if res := env.tool.Execute(env.ec(), "bogus", nil); res.Success {
		t.Fatal("unknown function should fail")
	}
	// decode args errors across functions
	for _, fn := range []string{"list", "get", "search", "enable", "disable", "update", "delete", "merge"} {
		if res := env.tool.Execute(env.ec(), fn, json.RawMessage(`{"unknown_field":1}`)); res.Success {
			t.Errorf("%s unknown field should fail: %+v", fn, res)
		}
	}

	env.seedEvent(t, "e1", "事件一", "摘要")
	eid := "e1"
	env.seedMemory(t, "m1", "内容", &eid)
	env.seedEvent(t, "e2", "事件二", "")
	if res := env.tool.Execute(env.ec(), "delete", mustMarshal(t, map[string]string{"event_id": "e2"})); !res.Success {
		t.Fatalf("delete e2: %s", res.Error)
	}
	// list include_deleted + limit clamp
	res := env.tool.Execute(env.ec(), "list", mustMarshal(t, map[string]interface{}{"include_deleted": true, "limit": 1}))
	if !res.Success {
		t.Fatalf("list: %s", res.Error)
	}
	res = env.tool.Execute(env.ec(), "list", mustMarshal(t, map[string]interface{}{"include_deleted": true, "limit": 999}))
	var listOut struct {
		Events []eventHit `json:"events"`
	}
	if err := json.Unmarshal(res.Data, &listOut); err != nil || len(listOut.Events) != 2 {
		t.Fatalf("include deleted list wrong: %+v err=%v", listOut, err)
	}

	// resolveEvent errors
	if res := env.tool.Execute(env.ec(), "get", mustMarshal(t, map[string]string{})); res.Success || !strings.Contains(res.Error, "需要提供") {
		t.Errorf("missing ref: %+v", res)
	}
	if res := env.tool.Execute(env.ec(), "get", mustMarshal(t, map[string]string{"event_id": "missing"})); res.Success || !strings.Contains(res.Error, "事件不存在") {
		t.Errorf("missing id: %+v", res)
	}
	if res := env.tool.Execute(env.ec(), "get", mustMarshal(t, map[string]string{"name": "missing"})); res.Success || !strings.Contains(res.Error, "事件不存在") {
		t.Errorf("missing name: %+v", res)
	}
	// deleted by name for enable (includeDeleted false) / get (true)
	if res := env.tool.Execute(env.ec(), "get", mustMarshal(t, map[string]string{"name": "事件二"})); !res.Success {
		t.Errorf("get deleted by name should succeed: %s", res.Error)
	}
	if res := env.tool.Execute(env.ec(), "enable", mustMarshal(t, map[string]string{"name": "事件二"})); res.Success || !strings.Contains(res.Error, "已删除") {
		t.Errorf("enable deleted by name should fail: %+v", res)
	}
	// enable deleted by ID / empty conv / cap / success
	if res := env.tool.Execute(env.ec(), "enable", mustMarshal(t, map[string]string{"event_id": "e2"})); res.Success || !strings.Contains(res.Error, "已删除") {
		t.Errorf("enable deleted by id: %+v", res)
	}
	ecNoConv := &ExecuteContext{Ctx: ctx, UserID: env.userID}
	if res := env.tool.Execute(ecNoConv, "enable", mustMarshal(t, map[string]string{"event_id": "e1"})); res.Success || !strings.Contains(res.Error, "没有会话") {
		t.Errorf("enable without conv: %+v", res)
	}
	if res := env.tool.Execute(ecNoConv, "disable", mustMarshal(t, map[string]string{"event_id": "e1"})); res.Success || !strings.Contains(res.Error, "没有会话") {
		t.Errorf("disable without conv: %+v", res)
	}
	if res := env.tool.Execute(env.ec(), "disable", mustMarshal(t, map[string]string{"event_id": "e1"})); !res.Success {
		t.Errorf("disable before enable: %+v", res)
	}
	if res := env.tool.Execute(env.ec(), "enable", mustMarshal(t, map[string]string{"event_id": "e1"})); !res.Success {
		t.Errorf("enable e1: %+v", res)
	}
	if res := env.tool.Execute(env.ec(), "disable", mustMarshal(t, map[string]string{"event_id": "e1"})); !res.Success {
		t.Errorf("disable e1: %+v", res)
	}
	// disable on conversation without EventFocus (nil branch)
	if err := env.conv.Create(ctx, &model.Conversation{ID: "conv-empty", UserID: env.userID, Extra: "{}"}); err != nil {
		t.Fatal(err)
	}
	ecEmpty := &ExecuteContext{Ctx: ctx, UserID: env.userID, ConvID: "conv-empty"}
	if res := env.tool.Execute(ecEmpty, "disable", mustMarshal(t, map[string]string{"event_id": "e1"})); !res.Success {
		t.Errorf("disable with no focus: %+v", res)
	}

	// update validation and deleted
	if res := env.tool.Execute(env.ec(), "update", mustMarshal(t, map[string]string{"event_id": "e1"})); res.Success || !strings.Contains(res.Error, "至少提供") {
		t.Errorf("update no fields: %+v", res)
	}
	if res := env.tool.Execute(env.ec(), "update", mustMarshal(t, map[string]string{"event_id": "e2", "new_name": "x"})); res.Success || !strings.Contains(res.Error, "已删除") {
		t.Errorf("update deleted: %+v", res)
	}
	// update success path
	if res := env.tool.Execute(env.ec(), "update", mustMarshal(t, map[string]string{"event_id": "e1", "summary": "新摘要"})); !res.Success {
		t.Errorf("update e1: %+v", res)
	}

	// merge validation / error (nonexistent target)
	if res := env.tool.Execute(env.ec(), "merge", mustMarshal(t, map[string]string{"from_id": "e1"})); res.Success || !strings.Contains(res.Error, "不能为空") {
		t.Errorf("merge missing to: %+v", res)
	}
	if res := env.tool.Execute(env.ec(), "merge", mustMarshal(t, map[string]string{"from_id": "e1", "to_id": "missing"})); res.Success {
		t.Errorf("merge to missing should fail: %+v", res)
	}

	// search validation + embedder/source error paths
	if res := env.tool.Execute(env.ec(), "search", mustMarshal(t, map[string]string{"keyword": " , "})); res.Success || !strings.Contains(res.Error, "没有有效关键词") {
		t.Errorf("keyword empty: %+v", res)
	}
	if res := env.tool.Execute(env.ec(), "search", mustMarshal(t, map[string]string{})); res.Success || !strings.Contains(res.Error, "至少提供一个") {
		t.Errorf("search empty: %+v", res)
	}
	if res := env.tool.Execute(env.ec(), "search", mustMarshal(t, map[string]string{"query": "x"})); res.Success || !strings.Contains(res.Error, "语义搜索不可用") {
		t.Errorf("semantic unavailable: %+v", res)
	}
	env.tool.embedder = failingToolEmbedder{}
	env.tool.source = &eventStubSource{}
	if res := env.tool.Execute(env.ec(), "search", mustMarshal(t, map[string]string{"query": "x"})); res.Success || !strings.Contains(res.Error, "生成查询向量失败") {
		t.Errorf("embed error: %+v", res)
	}
	env.tool.embedder = &mockEmbedder{}
	env.tool.source = &eventStubSource{err: context.DeadlineExceeded}
	if res := env.tool.Execute(env.ec(), "search", mustMarshal(t, map[string]string{"query": "x"})); res.Success || !strings.Contains(res.Error, "搜索事件失败") {
		t.Errorf("source error: %+v", res)
	}
	env.tool.source = &eventStubSource{pkts: []retrieval.ContextPacket{
		{ID: "e1", Type: retrieval.EventSourceName, Score: 0.8, Meta: retrieval.EventMeta{EventID: "e1", Title: "事件一", Summary: "摘要", MemoryCount: 1}},
		{ID: "bad", Type: retrieval.EventSourceName, Meta: retrieval.EventMeta{}},
	}}
	res = env.tool.Execute(env.ec(), "search", mustMarshal(t, map[string]interface{}{"query": "x", "top_k": 1}))
	if !res.Success {
		t.Fatalf("semantic search success path failed: %s", res.Error)
	}
	var searchOut struct {
		Events []eventHit `json:"events"`
	}
	if err := json.Unmarshal(res.Data, &searchOut); err != nil || len(searchOut.Events) != 1 || searchOut.Events[0].ID != "e1" {
		t.Fatalf("semantic search result wrong: %+v err=%v", searchOut, err)
	}
	if res.ResourceInject == nil || res.ResourceInject.Entries[0].EventID != "e1" {
		t.Fatalf("semantic search resource snapshot wrong: %+v", res.ResourceInject)
	}

	// pinSnapshotInject edge branches: nil event; zero options; recent with <=3 memories (no extra); LastMemoryAt nil uses UpdatedAt
	toolDefault := &EventTool{}
	if toolDefault.pinSnapshotInject(nil, nil) != nil {
		t.Fatal("nil event pin should nil")
	}
	now := time.Now()
	evRecent := &model.Event{ID: "er", Name: "r", Summary: "s", UpdatedAt: now, LastMemoryAt: &now}
	if got := toolDefault.pinSnapshotInject(evRecent, []model.UserMemory{{ID: "m1", MemoryValue: "x"}}); got != nil {
		t.Fatalf("recent event with only default memory should not create pin extra: %+v", got)
	}
	evRecent.LastMemoryAt = nil
	if got := toolDefault.pinSnapshotInject(evRecent, []model.UserMemory{{ID: "m1", MemoryValue: "1"}, {ID: "m2", MemoryValue: "2"}, {ID: "m3", MemoryValue: "3"}, {ID: "m4", MemoryValue: "4"}}); got == nil || len(got.Entries[0].Memories) != 1 || got.Entries[0].Memories[0].ID != "m4" {
		t.Fatalf("nil LastMemoryAt should use UpdatedAt + exclude default 3: %+v", got)
	}
	evOld := &model.Event{ID: "eo", Name: "o", Summary: "s", UpdatedAt: now.AddDate(0, 0, -30)}
	toolDefault.recentWindowDays = 0
	toolDefault.pinMemories = 0
	if got := toolDefault.pinSnapshotInject(evOld, nil); got == nil || got.Entries[0].Summary != "s" || len(got.Entries[0].Memories) != 0 {
		t.Fatalf("old event summary-only pin snapshot wrong: %+v", got)
	}

	// Closed DB error paths for list/get/enable/disable/update/delete/merge/search keyword
	db := env.db
	closedEnv := &eventTestEnv{db: db, tool: env.tool, event: env.event, mem: env.mem, conv: env.conv, convID: env.convID, userID: env.userID}
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	closedEC := &ExecuteContext{Ctx: ctx, UserID: env.userID, ConvID: env.convID}
	_ = env.tool.Execute(closedEC, "list", nil)
	_ = env.tool.Execute(closedEC, "get", mustMarshal(t, map[string]string{"event_id": "e1"}))
	_ = env.tool.Execute(closedEC, "enable", mustMarshal(t, map[string]string{"event_id": "e1"}))
	_ = env.tool.Execute(closedEC, "disable", mustMarshal(t, map[string]string{"event_id": "e1"}))
	_ = env.tool.Execute(closedEC, "update", mustMarshal(t, map[string]string{"event_id": "e1", "summary": "s"}))
	_ = env.tool.Execute(closedEC, "delete", mustMarshal(t, map[string]string{"event_id": "e1"}))
	_ = env.tool.Execute(closedEC, "merge", mustMarshal(t, map[string]string{"from_id": "e1", "to_id": "e2"}))
	_ = env.tool.Execute(closedEC, "search", mustMarshal(t, map[string]string{"keyword": "x"}))
	_ = closedEnv
	// eventDetail direct error path
	env.tool.embedder = nil
	env.tool.source = nil
	if _, err := env.tool.eventDetail(ctx, env.userID, &model.Event{ID: "e1"}); err == nil {
		t.Fatal("eventDetail on closed db should error")
	}
	if _, err := env.tool.loadEventMemories(ctx, env.userID, &model.Event{ID: "e1"}); err == nil {
		t.Fatal("loadEventMemories on closed db should error")
	}
	// pinSnapshotInject nil summary/memories with old event -> nil
	if got := (&EventTool{}).pinSnapshotInject(&model.Event{ID: "x", UpdatedAt: untilZero()}, nil); got != nil {
		t.Fatalf("empty event pin should nil: %+v", got)
	}
}

func untilZero() (t time.Time) { return }
