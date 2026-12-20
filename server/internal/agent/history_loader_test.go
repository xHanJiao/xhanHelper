package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func setupHistoryLoader(t *testing.T) (*Orchestrator, *service.MessageRepo, *service.ConversationCompactionRepo, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ConversationCompaction{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	msgRepo := service.NewMessageRepo(db)
	compRepo := service.NewConversationCompactionRepo(db)
	return &Orchestrator{subMsgRepo: msgRepo, compRepo: compRepo}, msgRepo, compRepo, db
}

func seedMsg(t *testing.T, repo *service.MessageRepo, m model.Message) {
	t.Helper()
	if m.Status == 0 {
		m.Status = model.MsgStatusNormal
	}
	if m.UserID == "" {
		m.UserID = "u1"
	}
	if err := repo.Create(context.Background(), &m); err != nil {
		t.Fatalf("seed msg %s: %v", m.ID, err)
	}
}

func TestLoadHistory_FallbackWindowAndWorkerAllNormal(t *testing.T) {
	o, msgRepo, _, _ := setupHistoryLoader(t)
	ctx := context.Background()
	conv := "c-fallback"
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedMsg(t, msgRepo, model.Message{ID: "u1", ConversationID: conv, Role: "user", Content: "q1", CreatedAt: base})
	seedMsg(t, msgRepo, model.Message{ID: "a1", ConversationID: conv, Role: "assistant", Content: "r1", CreatedAt: base.Add(time.Second)})
	seedMsg(t, msgRepo, model.Message{ID: "sys", ConversationID: conv, Role: "system", Content: "verify", CreatedAt: base.Add(2 * time.Second)})
	seedMsg(t, msgRepo, model.Message{ID: "draft", ConversationID: conv, Role: "assistant", Content: "draft", IsInternal: true, CreatedAt: base.Add(2800 * time.Millisecond)})
	tcs := `[{"id":"call_1","type":"function","function":{"name":"fs__read","arguments":"{}"}}]`
	seedMsg(t, msgRepo, model.Message{ID: "atc", ConversationID: conv, Role: "assistant", ToolCallsJSON: &tcs, CreatedAt: base.Add(4 * time.Second)})
	seedMsg(t, msgRepo, model.Message{ID: "t1", ConversationID: conv, Role: "tool", Content: `{"ok":1}`, IsInternal: true, ToolCallID: strPtr("call_1"), CreatedAt: base.Add(5 * time.Second)})
	seedMsg(t, msgRepo, model.Message{ID: "u2", ConversationID: conv, Role: "user", Content: "q2", CreatedAt: base.Add(10 * time.Second)})
	seedMsg(t, msgRepo, model.Message{ID: "a2", ConversationID: conv, Role: "assistant", Content: "r2", CreatedAt: base.Add(11 * time.Second)})
	seedMsg(t, msgRepo, model.Message{ID: "del", ConversationID: conv, Role: "user", Content: "deleted", Status: model.MsgStatusDeleted, CreatedAt: base.Add(12 * time.Second)})
	seedMsg(t, msgRepo, model.Message{ID: "legacy", ConversationID: conv, Role: "user", Content: "legacy hidden", Status: model.MsgStatusHidden, CreatedAt: base.Add(13 * time.Second)})

	res, err := o.LoadHistory(ctx, HistoryLoadInput{ConvID: conv, WindowRounds: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res.Compaction != nil {
		t.Fatal("no compaction expected")
	}
	if len(res.Messages) != 2 || res.Messages[0].Content != "q2" || res.Messages[1].Content != "r2" {
		t.Fatalf("window=1 should load last round only: %+v", res.Messages)
	}

	// worker AllNormal：全部正常消息（过滤 system / internal assistant，保留 internal tool）
	res, err = o.LoadHistory(ctx, HistoryLoadInput{ConvID: conv, AllNormal: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Messages) != 6 {
		t.Fatalf("AllNormal expected 6 messages (u1,a1,atc,t1,u2,a2), got %d: %+v", len(res.Messages), res.Messages)
	}
	var toolMsg *llm.Message
	for i := range res.Messages {
		if res.Messages[i].Role == "tool" {
			toolMsg = &res.Messages[i]
		}
	}
	if toolMsg == nil || toolMsg.Content != `{"ok":1}` || toolMsg.ToolCallID != "call_1" {
		t.Fatalf("internal tool should be kept as tool message: %+v", res.Messages)
	}
	for _, m := range res.Messages {
		if strings.Contains(m.Content, "deleted") || strings.Contains(m.Content, "draft") || strings.Contains(m.Content, "legacy hidden") || m.Content == "verify" {
			t.Fatalf("non-renderable message leaked: %+v", m)
		}
	}

	// SkipHistory：空，不加载历史/checkpoint
	res, err = o.LoadHistory(ctx, HistoryLoadInput{ConvID: conv, SkipHistory: true, WindowRounds: 1})
	if err != nil || len(res.Messages) != 0 || res.Compaction != nil {
		t.Fatalf("SkipHistory should return empty: %+v err=%v", res, err)
	}
}

func TestLoadHistory_CompactionCheckpointTailAndNewMessages(t *testing.T) {
	o, msgRepo, compRepo, db := setupHistoryLoader(t)
	ctx := context.Background()
	conv := "c-compact"
	// 同毫秒多条：靠 (created_at, id) 全序
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	t1 := t0.Add(time.Minute)
	seedMsg(t, msgRepo, model.Message{ID: "m1", ConversationID: conv, Role: "user", Content: "old q", CreatedAt: t0})
	seedMsg(t, msgRepo, model.Message{ID: "m2", ConversationID: conv, Role: "assistant", Content: "old a", CreatedAt: t0})
	seedMsg(t, msgRepo, model.Message{ID: "m3", ConversationID: conv, Role: "user", Content: "tail q", CreatedAt: t0})
	seedMsg(t, msgRepo, model.Message{ID: "m4", ConversationID: conv, Role: "assistant", Content: "tail a", CreatedAt: t0})
	seedMsg(t, msgRepo, model.Message{ID: "m5", ConversationID: conv, Role: "user", Content: "new q", CreatedAt: t1})
	seedMsg(t, msgRepo, model.Message{ID: "m6", ConversationID: conv, Role: "assistant", Content: "new a", CreatedAt: t1.Add(time.Second)})
	seedMsg(t, msgRepo, model.Message{ID: "m7", ConversationID: conv, Role: "user", Content: "soft deleted", Status: model.MsgStatusDeleted, CreatedAt: t1.Add(2 * time.Second)})

	keep := "m3"
	if err := compRepo.Create(ctx, &model.ConversationCompaction{
		ID: "cmp1", ConversationID: conv, Summary: "## Objective\n旧摘要", KeepFromMsgID: &keep, ThroughMsgID: "m4",
		TriggerMode: model.CompactionTriggerAuto, TokensBefore: 200000, TokensAfter: 18000, Model: "flash",
	}); err != nil {
		t.Fatal(err)
	}
	res, err := o.LoadHistory(ctx, HistoryLoadInput{ConvID: conv, WindowRounds: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res.Compaction == nil || res.Compaction.ID != "cmp1" {
		t.Fatalf("expected compaction cmp1, got %+v", res.Compaction)
	}
	if len(res.Messages) != 3 {
		t.Fatalf("expected checkpoint + 2 new messages, got %d: %+v", len(res.Messages), res.Messages)
	}
	cp := res.Messages[0]
	if cp.Role != "user" || !strings.HasPrefix(cp.Content, "<conversation-checkpoint>") ||
		!strings.Contains(cp.Content, "旧摘要") || !strings.Contains(cp.Content, "tail q") || !strings.Contains(cp.Content, "tail a") ||
		strings.Contains(cp.Content, "old q") || strings.Contains(cp.Content, "new q") {
		t.Fatalf("checkpoint content wrong: %s", cp.Content)
	}
	if res.Messages[1].Content != "new q" || res.Messages[2].Content != "new a" {
		t.Fatalf("new messages wrong: %+v", res.Messages[1:])
	}
	// 确定性：两次加载字节相同
	res2, _ := o.LoadHistory(ctx, HistoryLoadInput{ConvID: conv, WindowRounds: 1})
	if res2.Messages[0].Content != cp.Content {
		t.Fatal("checkpoint bytes must be deterministic")
	}

	_ = db
}

func TestLoadHistory_SoftDeletedThroughAndKeepFrom(t *testing.T) {
	o, msgRepo, compRepo, db := setupHistoryLoader(t)
	ctx := context.Background()
	conv := "c-deleted"
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedMsg(t, msgRepo, model.Message{ID: "u1", ConversationID: conv, Role: "user", Content: "q1", CreatedAt: t0})
	seedMsg(t, msgRepo, model.Message{ID: "a1", ConversationID: conv, Role: "assistant", Content: "a1", CreatedAt: t0.Add(time.Second)})
	seedMsg(t, msgRepo, model.Message{ID: "u2", ConversationID: conv, Role: "user", Content: "q2", CreatedAt: t0.Add(2 * time.Second)})
	seedMsg(t, msgRepo, model.Message{ID: "a2", ConversationID: conv, Role: "assistant", Content: "a2", CreatedAt: t0.Add(3 * time.Second)})
	// keep_from=u1 软删 → 尾段顺延到 u2/a2；through=a2 软删 → 边界仍有效（按 ID 不限 status）
	if err := db.Model(&model.Message{}).Where("id IN ?", []string{"u1", "a2"}).Update("status", model.MsgStatusDeleted).Error; err != nil {
		t.Fatal(err)
	}
	seedMsg(t, msgRepo, model.Message{ID: "u3", ConversationID: conv, Role: "user", Content: "q3", CreatedAt: t0.Add(4 * time.Second)})
	keep := "u1"
	if err := compRepo.Create(ctx, &model.ConversationCompaction{
		ID: "cmp-del", ConversationID: conv, Summary: "S", KeepFromMsgID: &keep, ThroughMsgID: "a2",
		TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: t0,
	}); err != nil {
		t.Fatal(err)
	}
	res, err := o.LoadHistory(ctx, HistoryLoadInput{ConvID: conv, AllNormal: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Compaction == nil || res.Compaction.ID != "cmp-del" {
		t.Fatalf("soft-deleted through boundary should stay valid: %+v", res.Compaction)
	}
	cp := res.Messages[0].Content
	// status=1 过滤：u1（keep_from）与 a2（through）均已软删不渲染；范围从 u1 坐标起 → 保留 a1、q2
	if strings.Contains(cp, "q1") || strings.Contains(cp, "a2") || !strings.Contains(cp, "a1") || !strings.Contains(cp, "q2") {
		t.Fatalf("tail should skip deleted rows and include remaining range: %s", cp)
	}
	if len(res.Messages) != 2 || res.Messages[1].Content != "q3" {
		t.Fatalf("new messages after through wrong: %+v", res.Messages)
	}

	// keep_from 行物理不存在 → 空尾段固定格式
	db.Unscoped().Where("id = ?", "u1").Delete(&model.Message{})
	before := res.Messages[1].Content
	_ = before
	if err := compRepo.Create(ctx, &model.ConversationCompaction{
		ID: "cmp-keep-missing", ConversationID: conv, Summary: "S2", KeepFromMsgID: &keep, ThroughMsgID: "a2",
		TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: t0.Add(10 * time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	res, err = o.LoadHistory(ctx, HistoryLoadInput{ConvID: conv, AllNormal: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Compaction == nil || res.Compaction.ID != "cmp-keep-missing" {
		t.Fatalf("latest compaction expected: %+v", res.Compaction)
	}
	if !strings.Contains(res.Messages[0].Content, "<recent-context>\n</recent-context>") {
		t.Fatalf("missing keep_from row should yield fixed empty recent block: %s", res.Messages[0].Content)
	}
}

func TestLoadHistory_BrokenThroughFallsBackToPreviousOrWindow(t *testing.T) {
	o, msgRepo, compRepo, db := setupHistoryLoader(t)
	ctx := context.Background()
	conv := "c-broken"
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedMsg(t, msgRepo, model.Message{ID: "u1", ConversationID: conv, Role: "user", Content: "q1", CreatedAt: t0})
	seedMsg(t, msgRepo, model.Message{ID: "a1", ConversationID: conv, Role: "assistant", Content: "a1", CreatedAt: t0.Add(time.Second)})
	seedMsg(t, msgRepo, model.Message{ID: "u2", ConversationID: conv, Role: "user", Content: "q2", CreatedAt: t0.Add(2 * time.Second)})
	seedMsg(t, msgRepo, model.Message{ID: "a2", ConversationID: conv, Role: "assistant", Content: "a2", CreatedAt: t0.Add(3 * time.Second)})
	// older valid compaction
	keep := "u2"
	if err := compRepo.Create(ctx, &model.ConversationCompaction{
		ID: "cmp-old", ConversationID: conv, Summary: "OLD", KeepFromMsgID: &keep, ThroughMsgID: "a2",
		TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: t0,
	}); err != nil {
		t.Fatal(err)
	}
	// newer broken compaction: through row physically missing
	if err := compRepo.Create(ctx, &model.ConversationCompaction{
		ID: "cmp-broken", ConversationID: conv, Summary: "BROKEN", ThroughMsgID: "gone-row",
		TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: t0.Add(time.Minute),
	}); err != nil {
		t.Fatal(err)
	}
	res, err := o.LoadHistory(ctx, HistoryLoadInput{ConvID: conv, WindowRounds: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res.Compaction == nil || res.Compaction.ID != "cmp-old" {
		t.Fatalf("should fall back to previous valid compaction, got %+v", res.Compaction)
	}
	if !strings.Contains(res.Messages[0].Content, "OLD") || strings.Contains(res.Messages[0].Content, "BROKEN") {
		t.Fatalf("wrong checkpoint used: %s", res.Messages[0].Content)
	}
	// 全部损坏 → 回退原窗口 loader
	_ = db.Model(&model.ConversationCompaction{}).Where("id = ?", "cmp-old").Update("through_msg_id", "also-gone").Error
	res, err = o.LoadHistory(ctx, HistoryLoadInput{ConvID: conv, WindowRounds: 1})
	if err != nil {
		t.Fatal(err)
	}
	if res.Compaction != nil {
		t.Fatalf("all broken should fall back window, got %+v", res.Compaction)
	}
	if len(res.Messages) != 2 || res.Messages[0].Content != "q2" {
		t.Fatalf("window fallback wrong: %+v", res.Messages)
	}
}

func TestLoadHistory_SessionBoundary(t *testing.T) {
	o, msgRepo, compRepo, _ := setupHistoryLoader(t)
	ctx := context.Background()
	conv := "c-session"
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedMsg(t, msgRepo, model.Message{ID: "s0", ConversationID: conv, Role: "user", Content: "session old", CreatedAt: t0})
	seedMsg(t, msgRepo, model.Message{ID: "u1", ConversationID: conv, Role: "user", Content: "q1", CreatedAt: t0.Add(time.Minute)})
	seedMsg(t, msgRepo, model.Message{ID: "a1", ConversationID: conv, Role: "assistant", Content: "a1", CreatedAt: t0.Add(time.Minute + time.Second)})
	seedMsg(t, msgRepo, model.Message{ID: "u2", ConversationID: conv, Role: "user", Content: "q2", CreatedAt: t0.Add(2 * time.Minute)})
	if err := compRepo.Create(ctx, &model.ConversationCompaction{
		ID: "cmp", ConversationID: conv, Summary: "S", ThroughMsgID: "a1",
		TriggerMode: model.CompactionTriggerAuto, Model: "m",
	}); err != nil {
		t.Fatal(err)
	}

	// 合法 compaction 为会话级：即使新 session 起点/断档 SkipHistory 仍优先使用 checkpoint + through 后消息。
	for _, skip := range []bool{false, true} {
		res, err := o.LoadHistory(ctx, HistoryLoadInput{ConvID: conv, SkipHistory: skip, WindowRounds: 1})
		if err != nil || res.Compaction == nil || res.Compaction.ID != "cmp" {
			t.Fatalf("compaction should win across session boundary (skip=%v): %+v err=%v", skip, res.Compaction, err)
		}
		if len(res.Messages) != 2 || res.Messages[1].Content != "q2" {
			t.Fatalf("compaction should yield checkpoint + after-through message (skip=%v): %+v", skip, res.Messages)
		}
	}
	// worker AllNormal 同样优先 compaction。
	res, err := o.LoadHistory(ctx, HistoryLoadInput{ConvID: conv, AllNormal: true})
	if err != nil || res.Compaction == nil || len(res.Messages) != 2 {
		t.Fatalf("worker should use compaction: %+v err=%v", res, err)
	}
}

func TestHistoryLoader_EdgeAndErrorPaths(t *testing.T) {
	ctx := context.Background()
	// nil subMsgRepo fallback
	oNil := &Orchestrator{}
	if msgs, err := oNil.loadFallbackHistory(ctx, HistoryLoadInput{ConvID: "c"}); err != nil || msgs != nil {
		t.Fatalf("nil repo fallback should be empty: %+v %v", msgs, err)
	}
	// keep_from after through -> empty tail
	o, msgRepo, compRepo, db := setupHistoryLoader(t)
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedMsg(t, msgRepo, model.Message{ID: "m1", ConversationID: "c-tail", Role: "user", Content: "q", CreatedAt: t0})
	seedMsg(t, msgRepo, model.Message{ID: "m2", ConversationID: "c-tail", Role: "assistant", Content: "a", CreatedAt: t0.Add(time.Second)})
	through := throughRowOf(t, msgRepo, "m1")
	keepAfter := "m2"
	comp := &model.ConversationCompaction{ID: "cmp-tail", ConversationID: "c-tail", KeepFromMsgID: &keepAfter}
	if tail, err := o.loadCompactionTail(ctx, comp, through); err != nil || tail != nil {
		t.Fatalf("keep_from after through should yield empty tail: %+v %v", tail, err)
	}
	// 旧 session 的 compaction 仍会话级生效：返回 checkpoint + 之后新消息（即使 SkipHistory）。
	keep := "m1"
	if err := compRepo.Create(ctx, &model.ConversationCompaction{
		ID: "cmp-old", ConversationID: "c-tail", Summary: "S", KeepFromMsgID: &keep, ThroughMsgID: "m1",
		TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: t0,
	}); err != nil {
		t.Fatal(err)
	}
	seedMsg(t, msgRepo, model.Message{ID: "u-new", ConversationID: "c-tail", Role: "user", Content: "new", CreatedAt: t0.Add(time.Minute)})
	res, err := o.LoadHistory(ctx, HistoryLoadInput{ConvID: "c-tail", SkipHistory: true, WindowRounds: 1})
	if err != nil || res.Compaction == nil || len(res.Messages) != 3 ||
		!strings.HasPrefix(res.Messages[0].Content, checkpointOpenTag) || res.Messages[len(res.Messages)-1].Content != "new" {
		t.Fatalf("older compaction should still apply across session boundary: %+v err=%v", res, err)
	}

	// compaction table only DB: ListRecent succeeds but messages table missing -> error wrap paths
	db2, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db2.AutoMigrate(&model.ConversationCompaction{}); err != nil {
		t.Fatal(err)
	}
	if err := db2.Create(&model.ConversationCompaction{
		ID: "cmp-x", ConversationID: "c-x", Summary: "s", ThroughMsgID: "m1", TriggerMode: model.CompactionTriggerAuto, Model: "m",
	}).Error; err != nil {
		t.Fatal(err)
	}
	o2 := &Orchestrator{subMsgRepo: service.NewMessageRepo(db2), compRepo: service.NewConversationCompactionRepo(db2)}
	if _, err := o2.LoadHistory(ctx, HistoryLoadInput{ConvID: "c-x"}); err == nil || !strings.Contains(err.Error(), "load compaction through messages") {
		t.Fatalf("missing messages table should surface through-message load error: %v", err)
	}
	// 最近 5 条上限：最新 5 条损坏、第 6 条更早的合法行不参与查找 → 回落无 compaction
	dbLimit, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := dbLimit.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ConversationCompaction{}); err != nil {
		t.Fatal(err)
	}
	msgRepoL := service.NewMessageRepo(dbLimit)
	compRepoL := service.NewConversationCompactionRepo(dbLimit)
	seedMsg(t, msgRepoL, model.Message{ID: "m1", ConversationID: "c-limit", Role: "user", Content: "target q", CreatedAt: t0})
	seedMsg(t, msgRepoL, model.Message{ID: "m2", ConversationID: "c-limit", Role: "assistant", Content: "target a", CreatedAt: t0.Add(time.Second)})
	if err := compRepoL.Create(ctx, &model.ConversationCompaction{
		ID: "cmp-6th-valid", ConversationID: "c-limit", Summary: "SIXTH", ThroughMsgID: "m1",
		TriggerMode: model.CompactionTriggerAuto, Model: "m", CreatedAt: t0,
	}); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 5; i++ {
		if err := compRepoL.Create(ctx, &model.ConversationCompaction{
			ID: "cmp-broken-" + string(rune('0'+i)), ConversationID: "c-limit", Summary: "BROKEN",
			ThroughMsgID: "missing-" + string(rune('0'+i)), TriggerMode: model.CompactionTriggerAuto,
			Model: "m", CreatedAt: t0.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	oLimit := &Orchestrator{subMsgRepo: msgRepoL, compRepo: compRepoL}
	resLimit, err := oLimit.LoadHistory(ctx, HistoryLoadInput{ConvID: "c-limit", WindowRounds: 1})
	if err != nil {
		t.Fatal(err)
	}
	if resLimit.Compaction != nil || len(resLimit.Messages) != 2 || resLimit.Messages[0].Content != "target q" {
		t.Fatalf("6th older valid compaction must not be searched beyond 5 recent rows: %+v", resLimit)
	}
	// 修复最新 5 条中的一条（最近一条）→ 应重新命中 compaction
	if err := dbLimit.Model(&model.ConversationCompaction{}).Where("id = ?", "cmp-broken-5").Update("through_msg_id", "m1").Error; err != nil {
		t.Fatal(err)
	}
	resLimit, err = oLimit.LoadHistory(ctx, HistoryLoadInput{ConvID: "c-limit", WindowRounds: 1})
	if err != nil || resLimit.Compaction == nil || resLimit.Compaction.ID != "cmp-broken-5" {
		t.Fatalf("valid row within recent 5 should be picked: %+v err=%v", resLimit.Compaction, err)
	}

	// compRepo nil + subMsgRepo 非 nil：无 compaction 直接回落窗口
	oNoComp := &Orchestrator{subMsgRepo: msgRepoL}
	resNoComp, err := oNoComp.LoadHistory(ctx, HistoryLoadInput{ConvID: "c-limit", WindowRounds: 1})
	if err != nil || resNoComp.Compaction != nil || len(resNoComp.Messages) != 2 {
		t.Fatalf("nil compRepo should fall back to window: %+v err=%v", resNoComp, err)
	}

	// ListRecentByConversation 报错带语境
	dbErr, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := dbErr.AutoMigrate(&model.Message{}); err != nil {
		t.Fatal(err)
	}
	oErr := &Orchestrator{subMsgRepo: service.NewMessageRepo(dbErr), compRepo: service.NewConversationCompactionRepo(dbErr)}
	if _, err := oErr.LoadHistory(ctx, HistoryLoadInput{ConvID: "c-err"}); err == nil || !strings.Contains(err.Error(), "load recent compactions") {
		t.Fatalf("compactions table missing should surface list error: %v", err)
	}

	// closed DB error paths
	sqlDB, _ := db.DB()
	_ = sqlDB.Close()
	if _, err := o.LoadHistory(ctx, HistoryLoadInput{ConvID: "c-tail"}); err == nil {
		t.Fatal("closed db LoadHistory should error")
	}
	if _, err := o.loadFallbackHistory(ctx, HistoryLoadInput{ConvID: "c-tail", AllNormal: true}); err == nil {
		t.Fatal("closed db AllNormal fallback should error")
	}
	if _, err := o.loadFallbackHistory(ctx, HistoryLoadInput{ConvID: "c-tail", WindowRounds: 1}); err == nil {
		t.Fatal("closed db rounds fallback should error")
	}
	if _, err := o.loadCompactionTail(ctx, comp, through); err == nil {
		t.Fatal("closed db loadCompactionTail should error")
	}
}
