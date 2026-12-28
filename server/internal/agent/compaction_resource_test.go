package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/agent/retrieval"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func seedMsgWithInject(t *testing.T, repo *service.MessageRepo, convID, id, role, content string, at time.Time, reason string, eventID string, mems ...ctxresource.Memory) {
	t.Helper()
	m := &model.Message{
		ID: id, ConversationID: convID, UserID: "u1", Role: role, Content: content,
		Status: model.MsgStatusNormal, CreatedAt: at,
	}
	if eventID != "" || len(mems) > 0 {
		var entries []ctxresource.InjectEntry
		if eventID != "" {
			entries = append(entries, ctxresource.InjectEntry{Kind: ctxresource.KindEvent, Reason: reason, EventID: eventID, Title: "事件" + eventID, Summary: "摘要" + eventID, Memories: mems})
		} else {
			for i := range mems {
				mm := mems[i]
				entries = append(entries, ctxresource.InjectEntry{Kind: ctxresource.KindMemory, Reason: ctxresource.ReasonRelevance, Memory: &mm})
			}
		}
		SetResourceInject(m, &ctxresource.Inject{V: 1, Entries: entries})
	}
	if err := repo.Create(context.Background(), m); err != nil {
		t.Fatalf("seed msg %s: %v", id, err)
	}
}

func defaultProviderForEvents(pkts ...retrieval.ContextPacket) *PromptResourceProvider {
	return &PromptResourceProvider{events: &layoutFakeEventLoader{defaultPkts: pkts}}
}

func makeCompactionSummaryMock(extra string) *compactMockLLM {
	return &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary(extra)}, nil
		},
	}}
}

// 首次 compaction：默认基线（profile + 无条件 events）+ 扫描会话起点→through 的所有 message extra；
// 不查 DB 补 pinned；tokens_after 计入 resource_extra 渲染。
func TestCompactionResource_FirstBaselineAndScan(t *testing.T) {
	mock := makeCompactionSummaryMock("first")
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 1
	o.subConvRepo = service.NewConversationRepo(db, service.NewConversationRuntime())
	seedCompactionConv(t, db, "c-first")
	// 默认基线：e1 + 默认记忆 m0；profile 由 provider 提供。
	m0 := layoutMemory("m0", "默认记忆", time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC))
	basePkts := []retrieval.ContextPacket{
		{ID: "e1", Type: retrieval.EventSourceName, Meta: retrieval.EventMeta{
			EventID: "e1", Title: "默认事件", Summary: "默认摘要", Mode: retrieval.EventModeSummary,
			Memories: []model.UserMemory{m0},
		}},
	}
	o.resourceProvider = defaultProviderForEvents(basePkts...)
	// 会话 extra 带 pinned 用于 retention 豁免与裁剪。
	if err := db.Model(&model.Conversation{ID: "c-first"}).Update("extra", `{"event_focus":{"enabled":["e1"]}}`).Error; err != nil {
		t.Fatal(err)
	}

	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	// 会话起点之前的旧 session 消息（首次压缩扫描会话起点→through，必须被扫描）
	seedMsgWithInject(t, msgRepo, "c-first", "old", "user", "旧消息", t0.Add(-time.Hour), ctxresource.ReasonPinDelta, "e1", ctxresource.Memory{ID: "m-old", Text: "旧"})
	seedConvMsg(t, msgRepo, "c-first", "u1", "user", "起点", t0)
	// user 消息：pin_delta m1 + 自由记忆 f1
	seedMsgWithInject(t, msgRepo, "c-first", "u2", "user", "第二轮", t0.Add(time.Second), ctxresource.ReasonPinDelta, "e1",
		ctxresource.Memory{ID: "m1", Text: "一", CreatedAt: "2026-01-02T00:00:00Z"})
	// tool 消息：event_get e2（会覆盖 e2 摘要）+ m2；之后同一 memory 后写覆盖前写
	seedMsgWithInject(t, msgRepo, "c-first", "t1", "tool", "工具结果", t0.Add(2*time.Second), ctxresource.ReasonEventGet, "e2",
		ctxresource.Memory{ID: "m2", Text: "旧二", CreatedAt: "2026-01-03T00:00:00Z"},
		ctxresource.Memory{ID: "m3", Text: "新三", CreatedAt: "2026-01-04T00:00:00Z"})
	seedMsgWithInject(t, msgRepo, "c-first", "u3", "user", "第三轮", t0.Add(3*time.Second), ctxresource.ReasonEventGet, "e2",
		ctxresource.Memory{ID: "m2", Text: "新二", CreatedAt: "2026-01-05T00:00:00Z"})
	// assistant 的 free memory 与普通 assistant（无 extra）
	seedMsgWithInject(t, msgRepo, "c-first", "a1", "assistant", "回答", t0.Add(4*time.Second), ctxresource.ReasonRelevance, "",
		ctxresource.Memory{ID: "f1", Text: "自由记忆", CreatedAt: "2026-01-06T00:00:00Z"})
	seedConvMsg(t, msgRepo, "c-first", "a2", "assistant", "收尾", t0.Add(5*time.Second))

	row, err := o.executeCompaction(context.Background(), compactionJob{
		userID: "u1", conversationID: "c-first", triggerMode: model.CompactionTriggerManual,
		systemPrompt: "SYS", client: mock,
	})
	if err != nil {
		t.Fatalf("executeCompaction: %v", err)
	}
	if row.ResourceExtra == nil {
		t.Fatal("resource_extra not written")
	}
	snap, err := ctxresource.ParseSnapshot(*row.ResourceExtra)
	if err != nil {
		t.Fatalf("parse resource_extra: %v", err)
	}
	// 默认 e1 + 额外 e2；e-old 不应出现；未注入事件不查 DB 补。
	if len(snap.Events) != 2 {
		t.Fatalf("events = %+v", snap.Events)
	}
	byID := map[string]ctxresource.Event{}
	for _, e := range snap.Events {
		byID[e.EventID] = e
	}
	if e1 := byID["e1"]; len(e1.Memories) != 3 {
		t.Fatalf("e1 should have default m0 + old session m-old + m1, got %+v", e1.Memories)
	}
	var sawOld bool
	for _, m := range byID["e1"].Memories {
		if m.ID == "m-old" {
			sawOld = true
		}
	}
	if !sawOld {
		t.Fatal("first compaction must scan from conversation start including old session message")
	}
	e2 := byID["e2"]
	if e2.Title != "事件e2" || e2.Summary != "摘要e2" || len(e2.Memories) != 2 {
		t.Fatalf("e2 collect wrong: %+v", e2)
	}
	for _, m := range e2.Memories {
		if m.ID == "m2" && m.Text != "新二" {
			t.Fatalf("later snapshot should overwrite earlier: %+v", m)
		}
	}
	if len(snap.Memories) != 1 || snap.Memories[0].ID != "f1" || snap.Memories[0].Text != "自由记忆" {
		t.Fatalf("free memories wrong: %+v", snap.Memories)
	}

	// tokens_after 计入 resource_extra 渲染（比不含资源时大）
	rendered := ctxresource.RenderSystemResources(snap)
	if rendered == "" {
		t.Fatal("render empty")
	}
	// 手工重建 tokens_after：summary + tail + resourceRendered
	all, err := msgRepo.ListRenderableMessages(context.Background(), "c-first")
	if err != nil {
		t.Fatal(err)
	}
	_, tail := selectTail(all, o.compactionKeepTokens)
	wantTokens := estimateTokens(row.Summary + renderRecent(tail) + rendered)
	if row.TokensAfter != wantTokens {
		t.Fatalf("tokens_after=%d want=%d (must include resource_extra)", row.TokensAfter, wantTokens)
	}
	// 旧消息未被改/删
	var count int64
	if err := db.Model(&model.Message{}).Where("conversation_id = ?", "c-first").Count(&count).Error; err != nil || count != 7 {
		t.Fatalf("messages modified/deleted: count=%d err=%v", count, err)
	}
	// 落库行可回读
	latest, err := compRepo.LatestByConversation(context.Background(), "c-first")
	if err != nil || latest == nil || latest.ID != row.ID || latest.ResourceExtra == nil {
		t.Fatalf("persisted row wrong: %+v err=%v", latest, err)
	}
}

// 后继 compaction：继承 prev.resource_extra + 只扫描 (prev.through, through]；包含 tail；后写覆盖；旧消息不改。
func TestCompactionResource_InheritPrevAndTail(t *testing.T) {
	mock := makeCompactionSummaryMock("second")
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 1
	o.subConvRepo = service.NewConversationRepo(db, service.NewConversationRuntime())
	seedCompactionConv(t, db, "c-second")
	o.compactionKeepTokens = 10000
	o.resourceProvider = defaultProviderForEvents()

	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-second", "u1", "user", "旧问题", t0)
	seedMsgWithInject(t, msgRepo, "c-second", "a1", "assistant", "旧回答", t0.Add(time.Second), ctxresource.ReasonEventGet, "e1",
		ctxresource.Memory{ID: "m1", Text: "一", CreatedAt: "2026-01-01T00:00:00Z"})
	// prev through = a1，ResourceExtra 含 e1/m1
	prevSnap := &ctxresource.Snapshot{V: 1, Events: []ctxresource.Event{{EventID: "e1", Title: "事件e1", Summary: "旧摘要", Memories: []ctxresource.Memory{{ID: "m1", Text: "一", CreatedAt: "2026-01-01T00:00:00Z"}}}}}
	prevJSON, _ := ctxresource.MarshalSnapshot(prevSnap)
	keepU1 := "u1"
	if err := db.Create(&model.ConversationCompaction{
		ID: "cmp-prev", ConversationID: "c-second", Summary: okSummary("prev"), ResourceExtra: &prevJSON, KeepFromMsgID: &keepU1,
		ThroughMsgID: "a1", TriggerMode: model.CompactionTriggerAuto, TokensAfter: 10, Model: "m", CreatedAt: t0.Add(2 * time.Second),
	}).Error; err != nil {
		t.Fatal(err)
	}
	// prev through 之前的旧消息（有注入也不应被重新扫描）
	// 新范围 (a1, through]：u2/a2 为 tail，其中带注入；tool 消息带覆盖 m1 的新文本；corrupt extra 跳过。
	seedMsgWithInject(t, msgRepo, "c-second", "u2", "user", "新问题", t0.Add(3*time.Second), ctxresource.ReasonEventGet, "e1",
		ctxresource.Memory{ID: "m2", Text: "二", CreatedAt: "2026-01-02T00:00:00Z"})
	badExtra := "{bad"
	if err := msgRepo.Create(context.Background(), &model.Message{ID: "bad", ConversationID: "c-second", UserID: "u1", Role: "tool", Content: "坏", Extra: &badExtra, Status: model.MsgStatusNormal, CreatedAt: t0.Add(4 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	seedMsgWithInject(t, msgRepo, "c-second", "a2", "assistant", "新回答", t0.Add(5*time.Second), ctxresource.ReasonEventGet, "e1",
		ctxresource.Memory{ID: "m1", Text: "一更新", CreatedAt: "2026-01-01T00:00:00Z"})
	// through=a2
	row, err := o.executeCompaction(context.Background(), compactionJob{
		userID: "u1", conversationID: "c-second", triggerMode: model.CompactionTriggerAuto,
		measuredTokens: 500, throughMsgID: "a2", useWarm: true,
		snapshot:       &compactionSnapshot{Client: mock, SystemPrompt: "SYS", Messages: []llm.Message{{Role: "user", Content: "x"}}},
		finalAssistant: &llm.Message{Role: "assistant", Content: "答"},
	})
	if err != nil {
		t.Fatalf("second compaction: %v", err)
	}
	if row.ThroughMsgID != "a2" {
		t.Fatalf("through = %s, want a2", row.ThroughMsgID)
	}
	if row.KeepFromMsgID == nil || *row.KeepFromMsgID != "u2" {
		t.Fatalf("tail keepFrom should be u2 (includes injected message in tail): %v", row.KeepFromMsgID)
	}
	snap, err := ctxresource.ParseSnapshot(*row.ResourceExtra)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Events) != 1 || snap.Events[0].EventID != "e1" {
		t.Fatalf("events not inherited: %+v", snap.Events)
	}
	mems := snap.Events[0].Memories
	if len(mems) != 2 {
		t.Fatalf("expected m1(updated)+m2 from tail, got %+v", mems)
	}
	byID := map[string]string{}
	for _, m := range mems {
		byID[m.ID] = m.Text
	}
	if byID["m1"] != "一更新" || byID["m2"] != "二" {
		t.Fatalf("inherit/overwrite wrong: %+v", byID)
	}
	// 新行两行存在，旧行不变
	latest, _ := compRepo.LatestByConversation(context.Background(), "c-second")
	if latest == nil || latest.ID != row.ID {
		t.Fatalf("latest row: %+v", latest)
	}
	// 确定性：同一输入重复生成 collector 快照字节一致
	snapMsgs, err := msgRepo.ListRenderableMessages(context.Background(), "c-second")
	if err != nil {
		t.Fatal(err)
	}
	filtered := filterRenderableMessages(snapMsgs)
	a, _, err := o.buildCompactionResourceSnapshot(context.Background(), compactionJob{userID: "u1", conversationID: "c-second"}, &model.ConversationCompaction{ResourceExtra: &prevJSON}, throughRowOf(t, msgRepo, "a1"), filtered)
	if err != nil {
		t.Fatal(err)
	}
	b, _, err := o.buildCompactionResourceSnapshot(context.Background(), compactionJob{userID: "u1", conversationID: "c-second"}, &model.ConversationCompaction{ResourceExtra: &prevJSON}, throughRowOf(t, msgRepo, "a1"), filtered)
	if err != nil {
		t.Fatal(err)
	}
	ja, _ := ctxresource.MarshalSnapshot(a)
	jb, _ := ctxresource.MarshalSnapshot(b)
	if ja != jb {
		t.Fatal("collector not deterministic")
	}
}

func throughRowOf(t *testing.T, repo *service.MessageRepo, id string) *model.Message {
	t.Helper()
	m, err := repo.GetByIDAnyStatus(context.Background(), id)
	if err != nil || m == nil {
		t.Fatalf("get row %s: %+v err=%v", id, m, err)
	}
	return m
}

// prev resource_extra 损坏 → compaction 直接失败（不调 LLM、不落行、走失败冷却）；损坏消息 extra → 跳过。
func TestCompactionResource_CorruptPrevFailsAndCorruptMsgSkipped(t *testing.T) {
	mock := makeCompactionSummaryMock("ok")
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 1
	seedCompactionConv(t, db, "c-corrupt")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-corrupt", "u1", "user", "问题", t0)
	seedConvMsg(t, msgRepo, "c-corrupt", "a1", "assistant", "回答", t0.Add(time.Second))
	seedConvMsg(t, msgRepo, "c-corrupt", "u2", "user", "新问题", t0.Add(2*time.Second))
	seedConvMsg(t, msgRepo, "c-corrupt", "a2", "assistant", "新回答", t0.Add(3*time.Second))
	badSnap := "{bad-json"
	if err := db.Create(&model.ConversationCompaction{
		ID: "cmp-bad", ConversationID: "c-corrupt", Summary: okSummary("prev"), ResourceExtra: &badSnap,
		ThroughMsgID: "a1", TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: t0.Add(1500 * time.Millisecond),
	}).Error; err != nil {
		t.Fatal(err)
	}
	_, err := o.executeCompaction(context.Background(), compactionJob{
		userID: "u1", conversationID: "c-corrupt", triggerMode: model.CompactionTriggerManual,
		systemPrompt: "SYS", client: mock,
	})
	if err == nil || !strings.Contains(err.Error(), "parse prev resource_extra") {
		t.Fatalf("corrupt prev snapshot must fail compaction: %v", err)
	}
	if len(mock.reqs) != 0 {
		t.Fatalf("must fail before LLM call, calls=%d", len(mock.reqs))
	}
	latest, _ := compRepo.LatestByConversation(context.Background(), "c-corrupt")
	if latest == nil || latest.ID != "cmp-bad" {
		t.Fatalf("no new row should be written: %+v", latest)
	}

	// 损坏消息 extra：跳过且成功；旧 prev resource_extra=NULL → 默认基线 + 从 session 起点扫描（含 prev through 前的新消息）。
	o2, msgRepo2, _, db2 := setupCompactionEnv(t, makeCompactionSummaryMock("ok2"))
	o2.compactionKeepTokens = 1
	seedCompactionConv(t, db2, "c-old-prev")
	seedMsgWithInject(t, msgRepo2, "c-old-prev", "u1", "user", "起点", t0, ctxresource.ReasonEventGet, "e0", ctxresource.Memory{ID: "m0", Text: "旧段也收"})
	seedConvMsg(t, msgRepo2, "c-old-prev", "u2", "user", "问题", t0.Add(time.Second))
	badExtra := "{bad"
	if err := msgRepo2.Create(context.Background(), &model.Message{ID: "bad2", ConversationID: "c-old-prev", UserID: "u1", Role: "tool", Content: "坏", Extra: &badExtra, Status: model.MsgStatusNormal, CreatedAt: t0.Add(2 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	seedMsgWithInject(t, msgRepo2, "c-old-prev", "a2", "assistant", "答", t0.Add(3*time.Second), ctxresource.ReasonEventGet, "e1", ctxresource.Memory{ID: "m1", Text: "新段"})
	// prev throughput = u2? 旧 compaction row ResourceExtra=NULL
	if err := db2.Create(&model.ConversationCompaction{
		ID: "cmp-old", ConversationID: "c-old-prev", Summary: okSummary("old"), ThroughMsgID: "u2",
		TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: t0.Add(1500 * time.Millisecond),
	}).Error; err != nil {
		t.Fatal(err)
	}
	o2.resourceProvider = defaultProviderForEvents()
	row, err := o2.executeCompaction(context.Background(), compactionJob{
		userID: "u1", conversationID: "c-old-prev", triggerMode: model.CompactionTriggerManual,
		systemPrompt: "SYS", client: makeCompactionSummaryMock("ok3"),
	})
	if err != nil {
		t.Fatalf("old prev NULL resource_extra should fallback default+scan: %v", err)
	}
	snap, _ := ctxresource.ParseSnapshot(*row.ResourceExtra)
	if len(snap.Events) != 2 {
		t.Fatalf("old prev nil should scan from session start including pre-through msgs: %+v", snap.Events)
	}
}

func TestCompactionResource_DefaultBaselineWithoutProviderAndPinnedNotBackfilled(t *testing.T) {
	mock := makeCompactionSummaryMock("ok")
	o, msgRepo, _, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 1
	seedCompactionConv(t, db, "c-noprov")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-noprov", "u1", "user", "问题", t0)
	seedConvMsg(t, msgRepo, "c-noprov", "a1", "assistant", "回答", t0.Add(time.Second))
	row, err := o.executeCompaction(context.Background(), compactionJob{
		userID: "u1", conversationID: "c-noprov", triggerMode: model.CompactionTriggerManual, systemPrompt: "SYS", client: mock,
	})
	if err != nil || row.ResourceExtra == nil {
		t.Fatalf("nil provider compaction should succeed with empty v1 snapshot: %v %+v", err, row)
	}
	snap, _ := ctxresource.ParseSnapshot(*row.ResourceExtra)
	if len(snap.Events) != 0 || len(snap.Memories) != 0 {
		t.Fatalf("no provider should yield empty snapshot: %+v", snap)
	}

	// pinned 事件只在 message extra 出现才进 snapshot，不查 DB 补。
	o2, msgRepo2, _, db2 := setupCompactionEnv(t, makeCompactionSummaryMock("ok2"))
	o2.compactionKeepTokens = 1
	o2.subConvRepo = service.NewConversationRepo(db2, service.NewConversationRuntime())
	seedCompactionConv(t, db2, "c-pin")
	if err := db2.Model(&model.Conversation{ID: "c-pin"}).Update("extra", `{"event_focus":{"enabled":["e-pin"]}}`).Error; err != nil {
		t.Fatal(err)
	}
	loader := &layoutFakeEventLoader{}
	o2.resourceProvider = &PromptResourceProvider{events: loader}
	seedConvMsg(t, msgRepo2, "c-pin", "u1", "user", "问题", t0)
	seedConvMsg(t, msgRepo2, "c-pin", "a1", "assistant", "回答", t0.Add(time.Second))
	row2, err := o2.executeCompaction(context.Background(), compactionJob{
		userID: "u1", conversationID: "c-pin", triggerMode: model.CompactionTriggerManual, systemPrompt: "SYS", client: makeCompactionSummaryMock("ok3"),
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(loader.gotPinned) != 1 || loader.gotPinned[0] != "e-pin" {
		t.Fatalf("pinned IDs should pass to provider for retention exemption: %+v", loader.gotPinned)
	}
	snap2, _ := ctxresource.ParseSnapshot(*row2.ResourceExtra)
	if len(snap2.Events) != 0 {
		t.Fatalf("pinned without message extra must not be DB backfilled: %+v", snap2.Events)
	}

	// conversationPinnedEventIDs 错误/空路径：接线/DB 错误必须报错（不得静默失去 pinned 保护）。
	o3 := &Orchestrator{}
	if _, err := o3.conversationPinnedEventIDs(context.Background(), "c"); err == nil || !strings.Contains(err.Error(), "conversation repo not configured") {
		t.Fatalf("nil conv repo must error: %v", err)
	}
	o3.subConvRepo = service.NewConversationRepo(db2, service.NewConversationRuntime())
	if _, err := o3.conversationPinnedEventIDs(context.Background(), ""); err == nil || !strings.Contains(err.Error(), "conversation id is empty") {
		t.Fatalf("empty conv must error: %v", err)
	}
	// extra 无 focus / 会话不存在 → 空 pinned 非错误
	if err := db2.Model(&model.Conversation{ID: "c-pin"}).Update("extra", `{}`).Error; err != nil {
		t.Fatal(err)
	}
	if got, err := o3.conversationPinnedEventIDs(context.Background(), "c-pin"); err != nil || got != nil {
		t.Fatalf("no focus should be nil,nil: %+v err=%v", got, err)
	}
	if got, err := o3.conversationPinnedEventIDs(context.Background(), "conv-missing"); err != nil || got != nil {
		t.Fatalf("missing conversation extra should be nil,nil: %+v err=%v", got, err)
	}
	// closed DB error propagates
	sqlDB, _ := db2.DB()
	_ = sqlDB.Close()
	if _, err := o3.conversationPinnedEventIDs(context.Background(), "c-pin"); err == nil || !strings.Contains(err.Error(), "load conversation extra") {
		t.Fatalf("db error must propagate: %v", err)
	}
}

func TestCompactionResource_CapsRuneLimitAndChain(t *testing.T) {
	// 50k/小上限裁剪 + 单条正文不截断
	mock := makeCompactionSummaryMock("cap")
	o, msgRepo, _, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 1
	o.compactionResourceMaxRunes = 260
	seedCompactionConv(t, db, "c-caps")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-caps", "u1", "user", "问题", t0)
	var mems []ctxresource.Memory
	for i := 0; i < 25; i++ {
		mems = append(mems, ctxresource.Memory{ID: "m" + string(rune('a'+i)), Text: "内容" + strings.Repeat("长", 30), CreatedAt: time.Date(2026, 1, 1+i, 0, 0, 0, 0, time.UTC).Format(time.RFC3339)})
	}
	seedMsgWithInject(t, msgRepo, "c-caps", "a1", "assistant", "回答", t0.Add(time.Second), ctxresource.ReasonPinDelta, "e1", mems...)
	seedMsgWithInject(t, msgRepo, "c-caps", "u2", "user", "自由", t0.Add(2*time.Second), ctxresource.ReasonRelevance, "", mems...)
	row, err := o.executeCompaction(context.Background(), compactionJob{
		userID: "u1", conversationID: "c-caps", triggerMode: model.CompactionTriggerManual, systemPrompt: "SYS", client: mock,
	})
	if err != nil {
		t.Fatal(err)
	}
	snap, err := ctxresource.ParseSnapshot(*row.ResourceExtra)
	if err != nil {
		t.Fatal(err)
	}
	rendered := ctxresource.RenderSystemResources(snap)
	if n := len([]rune(rendered)); n > 260 {
		t.Fatalf("resource_extra rendered %d runes > 260:\n%s", n, rendered)
	}
	if len(snap.Events) > 0 && len(snap.Events[0].Memories) > 20 {
		t.Fatalf("per-event memories cap not applied: %d", len(snap.Events[0].Memories))
	}
	if len(snap.Memories) > 20 {
		t.Fatalf("free memories cap not applied: %d", len(snap.Memories))
	}
	for _, e := range snap.Events {
		for _, m := range e.Memories {
			if m.Text != "内容"+strings.Repeat("长", 30) {
				t.Fatalf("single memory text was truncated: %q", m.Text)
			}
		}
	}

	// 链式 3 次 compaction：继承 + 不抖 + 旧行保留 + 下一轮 system prompt 合并 checkpoint resource_extra
	mock2 := &compactMockLLM{}
	for i := 0; i < 4; i++ {
		mock2.steps = append(mock2.steps, func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("chain")}, nil
		})
	}
	o2, msgRepo2, compRepo2, db2 := setupCompactionEnv(t, mock2)
	o2.compactionKeepTokens = 1
	o2.resourceProvider = defaultProviderForEvents(retrieval.ContextPacket{
		ID: "e1", Type: retrieval.EventSourceName,
		Meta: retrieval.EventMeta{EventID: "e1", Title: "事件e1", Summary: "默认摘要", Mode: retrieval.EventModeIndex},
	})
	seedCompactionConv(t, db2, "c-chain")
	t1 := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	seedMsgWithInject(t, msgRepo2, "c-chain", "u1", "user", "一", t1, ctxresource.ReasonPinDelta, "e1", ctxresource.Memory{ID: "m1", Text: "一", CreatedAt: "2026-01-01T00:00:00Z"})
	seedConvMsg(t, msgRepo2, "c-chain", "a1", "assistant", "答一", t1.Add(time.Second))
	row1, err := o2.executeCompaction(context.Background(), compactionJob{userID: "u1", conversationID: "c-chain", triggerMode: model.CompactionTriggerManual, systemPrompt: "SYS", client: mock2})
	if err != nil {
		t.Fatal(err)
	}
	seedMsgWithInject(t, msgRepo2, "c-chain", "u2", "user", "二", t1.Add(2*time.Second), ctxresource.ReasonPinDelta, "e1", ctxresource.Memory{ID: "m2", Text: "二", CreatedAt: "2026-01-02T00:00:00Z"})
	seedConvMsg(t, msgRepo2, "c-chain", "a2", "assistant", "答二", t1.Add(3*time.Second))
	row2, err := o2.executeCompaction(context.Background(), compactionJob{userID: "u1", conversationID: "c-chain", triggerMode: model.CompactionTriggerManual, systemPrompt: "SYS", client: mock2})
	if err != nil {
		t.Fatal(err)
	}
	seedMsgWithInject(t, msgRepo2, "c-chain", "u3", "user", "三", t1.Add(4*time.Second), ctxresource.ReasonRelevance, "", ctxresource.Memory{ID: "f1", Text: "自由", CreatedAt: "2026-01-03T00:00:00Z"})
	seedConvMsg(t, msgRepo2, "c-chain", "a3", "assistant", "答三", t1.Add(5*time.Second))
	row3, err := o2.executeCompaction(context.Background(), compactionJob{userID: "u1", conversationID: "c-chain", triggerMode: model.CompactionTriggerManual, systemPrompt: "SYS", client: mock2})
	if err != nil {
		t.Fatal(err)
	}
	s3, _ := ctxresource.ParseSnapshot(*row3.ResourceExtra)
	if len(s3.Events) != 1 || len(s3.Events[0].Memories) != 2 || len(s3.Memories) != 1 {
		t.Fatalf("chain cumulative resource wrong: %+v", s3)
	}
	if row1.ID == row2.ID || row2.ID == row3.ID {
		t.Fatal("each compaction should create a new row")
	}
	latest, _ := compRepo2.LatestByConversation(context.Background(), "c-chain")
	if latest == nil || latest.ID != row3.ID || latest.ResourceExtra == nil {
		t.Fatalf("latest chain row wrong: %+v", latest)
	}
	// 三次摘要都成功，且 count 行数 3
	var compCount int64
	if err := db2.Model(&model.ConversationCompaction{}).Where("conversation_id = ?", "c-chain").Count(&compCount).Error; err != nil || compCount != 3 {
		t.Fatalf("compaction rows=%d err=%v", compCount, err)
	}
	// PromptBuilder 合并 checkpoint 后 system prompt 带上收集到的 m1/m2/f1
	pb := promptbuilder.NewPromptBuilder("base", nil, nil, false)
	pb.SetResourceProvider(o2.resourceProvider)
	res, err := pb.Build(context.Background(), promptbuilder.BuildOptions{
		UserID: "u1", ConversationID: "c-chain", CheckpointResourceExtra: *row3.ResourceExtra,
	})
	if err != nil {
		t.Fatalf("prompt build with checkpoint: %v", err)
	}
	for _, want := range []string{"[event:e1]", "  - 一", "  - 二", "<memories>", "- 自由"} {
		if !strings.Contains(res.Prompt, want) {
			t.Errorf("system prompt after compaction missing %q:\n%s", want, res.Prompt)
		}
	}
	// buildCompactionResourceSnapshot 错误分支：provider 失败
	badProv := &layoutFakeEventLoader{defaultErr: errors.New("db down")}
	o2.resourceProvider = &PromptResourceProvider{events: badProv}
	if _, _, err := o2.buildCompactionResourceSnapshot(context.Background(), compactionJob{userID: "u1", conversationID: "c-chain"}, nil, nil, nil); err == nil {
		t.Fatal("provider error should fail snapshot build")
	}
}

// worker 子会话 compaction 不使用主会话 provider 基线（默认快照为空）；isSubConversation 的边界也覆盖。
func TestCompactionResource_SubConversationSkipsProviderBaseline(t *testing.T) {
	_, _, _, db := setupCompactionEnv(t, &compactMockLLM{})
	o := &Orchestrator{}
	if _, err := o.isSubConversation(context.Background(), "c"); err == nil || !strings.Contains(err.Error(), "conversation repo not configured") {
		t.Fatalf("nil conv repo must error: %v", err)
	}
	o.subConvRepo = service.NewConversationRepo(db, service.NewConversationRuntime())
	if _, err := o.isSubConversation(context.Background(), "missing"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("missing conversation must error: %v", err)
	}
	parent := "parent-conv"
	if err := db.Create(&model.Conversation{ID: "sub-conv", UserID: "u1", ParentID: &parent}).Error; err != nil {
		t.Fatal(err)
	}
	if isSub, err := o.isSubConversation(context.Background(), "sub-conv"); err != nil || !isSub {
		t.Fatalf("child conversation should be detected: sub=%v err=%v", isSub, err)
	}
	if err := db.Create(&model.Conversation{ID: "main-conv", UserID: "u1"}).Error; err != nil {
		t.Fatal(err)
	}
	if isSub, err := o.isSubConversation(context.Background(), "main-conv"); err != nil || isSub {
		t.Fatalf("main conversation should not be sub: sub=%v err=%v", isSub, err)
	}
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := o.isSubConversation(context.Background(), "sub-conv"); err == nil || !strings.Contains(err.Error(), "load conversation") {
		t.Fatalf("closed db must propagate error: %v", err)
	}

	// 子会话首次 compaction：provider 不应被调用，resource_extra 为空快照。
	o2, msgRepo, _, db2 := setupCompactionEnv(t, makeCompactionSummaryMock("sub"))
	o2.compactionKeepTokens = 1
	o2.subConvRepo = service.NewConversationRepo(db2, service.NewConversationRuntime())
	parent2 := "parent"
	if err := db2.Create(&model.Conversation{ID: "sub2", UserID: "u1", ParentID: &parent2}).Error; err != nil {
		t.Fatal(err)
	}
	loader := &layoutFakeEventLoader{defaultPkts: []retrieval.ContextPacket{layoutEventPacket("e1", "事件", "摘要", layoutMemory("m1", "记忆", time.Now()))}}
	o2.resourceProvider = &PromptResourceProvider{events: loader}
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "sub2", "u1", "user", "问题", t0)
	seedConvMsg(t, msgRepo, "sub2", "a1", "assistant", "回答", t0.Add(time.Second))
	row, err := o2.executeCompaction(context.Background(), compactionJob{
		userID: "u1", conversationID: "sub2", triggerMode: model.CompactionTriggerManual, systemPrompt: "SYS", client: makeCompactionSummaryMock("sub"),
	})
	if err != nil {
		t.Fatalf("sub compaction: %v", err)
	}
	if loader.defaultCall != 0 {
		t.Fatalf("worker sub-conversation must not call provider baseline, calls=%d", loader.defaultCall)
	}
	snap, err := ctxresource.ParseSnapshot(*row.ResourceExtra)
	if err != nil || len(snap.Events) != 0 || len(snap.Profile) != 0 {
		t.Fatalf("sub-conversation snapshot should be empty: %+v err=%v", snap, err)
	}
}

// pinned/子会话判定失败时 compaction 必须报错且不调 LLM/不落行（走既有失败处理）。
func TestCompactionResource_ConversationLookupFailureFailsCompaction(t *testing.T) {
	mock := makeCompactionSummaryMock("must-not-call")
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 1
	// 故意不创建 conversation 行：isSubConversation 应报 not found。
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-missing-conv", "u1", "user", "问题", t0)
	seedConvMsg(t, msgRepo, "c-missing-conv", "a1", "assistant", "回答", t0.Add(time.Second))
	_, err := o.executeCompaction(context.Background(), compactionJob{
		userID: "u1", conversationID: "c-missing-conv", triggerMode: model.CompactionTriggerManual,
		systemPrompt: "SYS", client: mock,
	})
	if err == nil || !strings.Contains(err.Error(), "conversation c-missing-conv not found") {
		t.Fatalf("missing conversation should fail compaction: %v", err)
	}
	if len(mock.reqs) != 0 {
		t.Fatalf("must fail before LLM call, calls=%d", len(mock.reqs))
	}
	if latest, _ := compRepo.LatestByConversation(context.Background(), "c-missing-conv"); latest != nil {
		t.Fatalf("failed compaction must not write row: %+v", latest)
	}
	// 接线缺失（subConvRepo nil）同样失败且不调 LLM。
	oNil := &Orchestrator{subMsgRepo: msgRepo, compRepo: compRepo, flashClient: mock, compactionKeepTokens: 1}
	if _, err := oNil.executeCompaction(context.Background(), compactionJob{
		userID: "u1", conversationID: "c-missing-conv", triggerMode: model.CompactionTriggerManual,
		systemPrompt: "SYS", client: mock,
	}); err == nil || !strings.Contains(err.Error(), "conversation repo not configured") {
		t.Fatalf("nil conv repo should fail compaction: %v", err)
	}
	_ = db
}
