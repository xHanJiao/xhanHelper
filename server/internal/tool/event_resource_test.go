package tool

import (
	"testing"
	"time"

	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/model"
)

func setMemoryUpdatedAt(t *testing.T, env *eventTestEnv, id string, at time.Time) {
	t.Helper()
	if err := env.db.Table("user_memories").Where("id = ?", id).UpdateColumn("updated_at", at).Error; err != nil {
		t.Fatalf("set memory updated_at: %v", err)
	}
}

func setEventLastAt(t *testing.T, env *eventTestEnv, id string, at time.Time) {
	t.Helper()
	if err := env.db.Table("events").Where("id = ?", id).UpdateColumn("last_memory_at", at).Error; err != nil {
		t.Fatalf("set event last_memory_at: %v", err)
	}
}

func TestEventTool_ResourceSnapshot_GetEnableSearch(t *testing.T) {
	env := setupEventToolDB(t)
	env.seedEvent(t, "e1", "最近事件", "当前摘要")
	now := time.Now()
	for i, id := range []string{"m0", "m1", "m2", "m3", "m4"} {
		eid := "e1"
		env.seedMemory(t, id, "内容"+id, &eid)
		setMemoryUpdatedAt(t, env, id, now.Add(-time.Duration(i)*time.Hour))
	}

	// get：完整事件快照（reason=event_get，含全部记忆与 summary）。
	getRes := env.tool.Execute(env.ec(), "get", mustMarshal(t, map[string]string{"event_id": "e1"}))
	if !getRes.Success || getRes.ResourceInject == nil {
		t.Fatalf("get should attach resource snapshot: %+v", getRes)
	}
	e := getRes.ResourceInject.Entries[0]
	if e.Kind != ctxresource.KindEvent || e.Reason != ctxresource.ReasonEventGet || e.EventID != "e1" || e.Summary != "当前摘要" || len(e.Memories) != 5 {
		t.Fatalf("get snapshot wrong: %+v", e)
	}

	// enable：recent-14 事件 system 已有 summary+最近3 → pin 包仅其余 2 条记忆、无 summary。
	en := env.tool.Execute(env.ec(), "enable", mustMarshal(t, map[string]string{"event_id": "e1"}))
	if !en.Success || en.ResourceInject == nil {
		t.Fatalf("enable should attach pin snapshot: %+v", en)
	}
	pe := en.ResourceInject.Entries[0]
	if pe.Reason != ctxresource.ReasonPin || pe.Summary != "" || len(pe.Memories) != 2 {
		t.Fatalf("recent pin package should exclude default 3 and summary: %+v", pe)
	}
	if pe.Memories[0].ID != "m3" || pe.Memories[1].ID != "m4" {
		t.Fatalf("pin package should keep remaining recent memories: %+v", pe.Memories)
	}

	// 重复 enable：首包只写一次，不重复返回 pin 快照。
	again := env.tool.Execute(env.ec(), "enable", mustMarshal(t, map[string]string{"event_id": "e1"}))
	if !again.Success || again.ResourceInject != nil {
		t.Fatalf("re-enable must not duplicate pin snapshot: %+v", again.ResourceInject)
	}

	// keyword search：记录 event_get 摘要快照（无记忆正文）。
	sr := env.tool.Execute(env.ec(), "search", mustMarshal(t, map[string]string{"keyword": "最近事件"}))
	if !sr.Success || sr.ResourceInject == nil || len(sr.ResourceInject.Entries) != 1 {
		t.Fatalf("search should attach summary snapshot: %+v", sr)
	}
	se := sr.ResourceInject.Entries[0]
	if se.Reason != ctxresource.ReasonEventGet || se.EventID != "e1" || se.Summary != "当前摘要" || len(se.Memories) != 0 {
		t.Fatalf("search snapshot wrong: %+v", se)
	}

	// 旧（index）事件：pin 包带 summary + 最近 N 条记忆。
	env.seedEvent(t, "old", "旧事件", "旧摘要")
	oldEID := "old"
	env.seedMemory(t, "om1", "旧记忆", &oldEID)
	setEventLastAt(t, env, "old", now.AddDate(0, 0, -40))
	oldEn := env.tool.Execute(env.ec(), "enable", mustMarshal(t, map[string]string{"event_id": "old"}))
	if !oldEn.Success || oldEn.ResourceInject == nil {
		t.Fatalf("old enable pin snapshot missing: %+v", oldEn)
	}
	oe := oldEn.ResourceInject.Entries[0]
	if oe.Summary != "旧摘要" || len(oe.Memories) != 1 || oe.Memories[0].ID != "om1" {
		t.Fatalf("index pin package should include summary + memories: %+v", oe)
	}

	// 无额外记忆的 recent 事件 enable：pin 包为空，不写小资源区。
	env.seedEvent(t, "tiny", "小事件", "摘要")
	tinyEID := "tiny"
	env.seedMemory(t, "tm1", "唯一", &tinyEID)
	setEventLastAt(t, env, "tiny", now)
	tiny := env.tool.Execute(env.ec(), "enable", mustMarshal(t, map[string]string{"event_id": "tiny"}))
	if !tiny.Success || tiny.ResourceInject != nil {
		t.Fatalf("recent event with only default memories needs no pin snapshot: %+v", tiny.ResourceInject)
	}
}

func TestEventTool_PinLimitsOption(t *testing.T) {
	env := setupEventToolDB(t)
	env.tool = NewEventTool(env.event, env.mem, env.conv, nil, nil, 3, WithEventPinLimits(1, 2), WithEventPinRecentMemories(1))
	env.seedEvent(t, "e1", "事件", "摘要")
	eid := "e1"
	now := time.Now()
	for i, id := range []string{"m1", "m2", "m3"} {
		env.seedMemory(t, id, id, &eid)
		setMemoryUpdatedAt(t, env, id, now.Add(-time.Duration(i)*time.Hour))
	}
	// 1 天窗口 → 事件变成 index 形态；pinMemories=2 → 只带前 2 条 + summary。
	setEventLastAt(t, env, "e1", now.AddDate(0, 0, -5))
	res := env.tool.Execute(env.ec(), "enable", mustMarshal(t, map[string]string{"event_id": "e1"}))
	if !res.Success || res.ResourceInject == nil {
		t.Fatalf("enable: %+v", res)
	}
	entry := res.ResourceInject.Entries[0]
	if entry.Summary != "摘要" || len(entry.Memories) != 2 {
		t.Fatalf("option limits not applied: %+v", entry)
	}
	// 自定义 recentMemories=1：最近事件 system 仅展示 1 条，pin 包应保留其余（按 id 去重）。
	env2 := setupEventToolDB(t)
	env2.tool = NewEventTool(env2.event, env2.mem, env2.conv, nil, nil, 3, WithEventPinLimits(14, 20), WithEventPinRecentMemories(1))
	env2.seedEvent(t, "r1", "最近", "摘要")
	r1 := "r1"
	for i, id := range []string{"a1", "a2", "a3"} {
		env2.seedMemory(t, id, id, &r1)
		setMemoryUpdatedAt(t, env2, id, now.Add(-time.Duration(i)*time.Hour))
	}
	rr := env2.tool.Execute(env2.ec(), "enable", mustMarshal(t, map[string]string{"event_id": "r1"}))
	if !rr.Success || rr.ResourceInject == nil || len(rr.ResourceInject.Entries[0].Memories) != 2 {
		t.Fatalf("recentMemories=1 should exclude only newest one by id: %+v", rr.ResourceInject)
	}
	for _, m := range rr.ResourceInject.Entries[0].Memories {
		if m.ID == "a1" {
			t.Fatalf("newest default memory should be excluded: %+v", rr.ResourceInject.Entries[0])
		}
	}
	// nil option ignored
	env.tool = NewEventTool(env.event, env.mem, env.conv, nil, nil, 3, nil)
	if env.tool.recentWindowDays != 14 || env.tool.recentMemories != 3 || env.tool.pinMemories != 20 {
		t.Fatalf("defaults wrong: %+v", env.tool)
	}
	// WithEventPinRecentMemories(0/-1) ignored
	env.tool = NewEventTool(env.event, env.mem, env.conv, nil, nil, 3, WithEventPinRecentMemories(0), WithEventPinRecentMemories(-1))
	if env.tool.recentMemories != 3 {
		t.Fatalf("non-positive recent memories option should be ignored: %d", env.tool.recentMemories)
	}
}

func TestEventHitsSnapshotInject_Empty(t *testing.T) {
	if eventHitsSnapshotInject(nil) != nil {
		t.Fatal("empty hits should produce nil snapshot")
	}
	if eventHitsSnapshotInject([]eventHit{{ID: ""}}) != nil {
		t.Fatal("hit without id should be skipped")
	}
	if eventSnapshotInject(nil, ctxresource.ReasonEventGet, "", nil) != nil {
		t.Fatal("nil event should produce nil snapshot")
	}
	if eventSnapshotInject(&model.Event{}, ctxresource.ReasonEventGet, "", nil) != nil {
		t.Fatal("empty event should produce nil snapshot")
	}
}
