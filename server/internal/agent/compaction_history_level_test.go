package agent

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
)

func autoCompactionJob(convID, through string, threshold int, mock *compactMockLLM) compactionJob {
	return compactionJob{
		userID: "u1", conversationID: convID, triggerMode: model.CompactionTriggerAuto,
		measuredTokens: 500, throughMsgID: through, autoThreshold: threshold, useWarm: true,
		snapshot:       &compactionSnapshot{Client: mock, SystemPrompt: "SYS", Messages: []llm.Message{{Role: "user", Content: "x"}}},
		finalAssistant: &llm.Message{Role: "assistant", Content: "a"},
	}
}

func TestExecuteCompaction_ConversationLevelPrevAcrossSessionsAndBrokenRow(t *testing.T) {
	mock := makeCompactionSummaryMock("v2")
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 5
	seedCompactionConv(t, db, "c-cross-prev")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-cross-prev", "u1", "user", "旧 session 问题", t0)
	seedConvMsg(t, msgRepo, "c-cross-prev", "a1", "assistant", "旧 session 回答", t0.Add(time.Second))
	prevSnapJSON, err := ctxresource.MarshalSnapshot(&ctxresource.Snapshot{V: ctxresource.SchemaVersion})
	if err != nil {
		t.Fatal(err)
	}
	if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
		ID: "cmp-old-session", ConversationID: "c-cross-prev", Summary: "旧 session 摘要 v1",
		ResourceExtra: &prevSnapJSON, ThroughMsgID: "a1", TriggerMode: model.CompactionTriggerAuto,
		TokensAfter: 10, Model: "m", CreatedAt: t0.Add(2 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	// 新 session 消息（2 小时后，跨 session 边界）：prev 仍应选中旧 session 的合法行。
	seedConvMsg(t, msgRepo, "c-cross-prev", "u2", "user", "新 session 问题", t0.Add(2*time.Hour))
	seedConvMsg(t, msgRepo, "c-cross-prev", "a2", "assistant", "新 session 回答", t0.Add(2*time.Hour+time.Second))
	row, err := o.CompactConversationNow("u1", "c-cross-prev", ManualCompactionOptions{Mode: "work"})
	if err != nil {
		t.Fatalf("manual compact across session: %v", err)
	}
	if row.ThroughMsgID != "a2" || row.TriggerMode != model.CompactionTriggerManual {
		t.Fatalf("new compaction row wrong: %+v", row)
	}
	if len(mock.reqs) != 1 {
		t.Fatalf("expected 1 summary call, got %d", len(mock.reqs))
	}
	req := mock.reqs[0]
	if len(req.Messages) == 0 || !strings.HasPrefix(req.Messages[0].Content, checkpointOpenTag) ||
		!strings.Contains(req.Messages[0].Content, "旧 session 摘要 v1") {
		t.Fatalf("old-session prev should be used as checkpoint input: %+v", req.Messages)
	}
	last := req.Messages[len(req.Messages)-1]
	if last.Role != "user" || !strings.Contains(last.Content, "合并更新") {
		t.Fatalf("update prompt expected for incremental prev: %.120s", last.Content)
	}
	for _, m := range req.Messages {
		if strings.Contains(m.Content, "旧 session 问题") || strings.Contains(m.Content, "旧 session 回答") {
			t.Fatalf("effective update history should not re-send raw old session messages: %+v", m)
		}
	}

	// 最新 compaction 行 through 缺失（损坏）→ 跳过它，仍选中上一条合法行。
	mock.steps = append(mock.steps, func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		return llm.Message{Content: okSummary("v3")}, nil
	})
	if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
		ID: "cmp-broken-latest", ConversationID: "c-cross-prev", Summary: "坏行摘要不应进入 checkpoint",
		ThroughMsgID: "missing-through-row", TriggerMode: model.CompactionTriggerAuto,
		TokensAfter: 10, Model: "m", CreatedAt: t0.Add(2*time.Hour + 2*time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	seedConvMsg(t, msgRepo, "c-cross-prev", "u3", "user", "第三轮问题", t0.Add(2*time.Hour+3*time.Second))
	seedConvMsg(t, msgRepo, "c-cross-prev", "a3", "assistant", "第三轮回答", t0.Add(2*time.Hour+4*time.Second))
	row2, err := o.CompactConversationNow("u1", "c-cross-prev", ManualCompactionOptions{Mode: "work"})
	if err != nil {
		t.Fatalf("manual compact after broken latest: %v", err)
	}
	if row2.ThroughMsgID != "a3" || len(mock.reqs) != 2 {
		t.Fatalf("second compaction row/req wrong: row=%+v reqs=%d", row2, len(mock.reqs))
	}
	req2 := mock.reqs[1]
	if !strings.Contains(req2.Messages[0].Content, "v2") || strings.Contains(req2.Messages[0].Content, "坏行摘要不应进入 checkpoint") {
		t.Fatalf("broken latest row should be skipped to previous valid row: %.160s", req2.Messages[0].Content)
	}
}

func TestExecuteCompaction_HighTokensAfterGrowthThrottle(t *testing.T) {
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	okStep := func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		return llm.Message{Content: okSummary("growth")}, nil
	}

	t.Run("cross gap old prev small growth skips then sufficient growth proceeds", func(t *testing.T) {
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep}}
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		o.compactionThreshold = 1000
		o.compactionKeepTokens = 5
		seedCompactionConv(t, db, "c-growth-cross")
		seedConvMsg(t, msgRepo, "c-growth-cross", "u1", "user", "旧 session 问", base)
		seedConvMsg(t, msgRepo, "c-growth-cross", "a1", "assistant", "旧 session 答", base.Add(time.Second))
		if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
			ID: "cmp-high-old", ConversationID: "c-growth-cross", Summary: "旧摘要",
			ThroughMsgID: "a1", TriggerMode: model.CompactionTriggerAuto, TokensAfter: 1200,
			Model: "m", CreatedAt: base.Add(2 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		// 断档 2 小时后的新 session：小增量 < max(5, 1000/4)=250 → skip（prev 不再按 session 重置）。
		seedConvMsg(t, msgRepo, "c-growth-cross", "u2", "user", "新 session 小问", base.Add(2*time.Hour))
		seedConvMsg(t, msgRepo, "c-growth-cross", "a2", "assistant", "小答", base.Add(2*time.Hour+time.Second))
		_, err := o.executeCompaction(context.Background(), autoCompactionJob("c-growth-cross", "a2", 1000, mock))
		if !errors.Is(err, ErrAutoCompactionSkip) {
			t.Fatalf("small growth across gap should auto skip, got %v", err)
		}
		if len(mock.reqs) != 0 {
			t.Fatalf("skip must not call LLM: %d", len(mock.reqs))
		}
		// 新增内容达到阈值 → 正常增量压缩（跨断档不永久锁死）。
		seedConvMsg(t, msgRepo, "c-growth-cross", "u3", "user", strings.Repeat("新", 400), base.Add(2*time.Hour+2*time.Second))
		seedConvMsg(t, msgRepo, "c-growth-cross", "a3", "assistant", "大答", base.Add(2*time.Hour+3*time.Second))
		row, err := o.executeCompaction(context.Background(), autoCompactionJob("c-growth-cross", "a3", 1000, mock))
		if err != nil {
			t.Fatalf("sufficient growth should compact: %v", err)
		}
		if row.ThroughMsgID != "a3" || len(mock.reqs) != 1 {
			t.Fatalf("growth compaction row/req wrong: row=%+v reqs=%d", row, len(mock.reqs))
		}
		lastReqMsg := mock.reqs[0].Messages[len(mock.reqs[0].Messages)-1]
		if !strings.Contains(lastReqMsg.Content, "合并更新") {
			t.Fatalf("cross-gap prev must be selected so summary prompt is update variant: %.120s", lastReqMsg.Content)
		}
	})

	t.Run("dev keep 300 threshold 40000 uses quarter threshold", func(t *testing.T) {
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep}}
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		o.compactionThreshold = 40000
		o.compactionKeepTokens = 300 // dev 配置：阈值 max(300, 40000/4)=10000，小增量仍 skip
		seedCompactionConv(t, db, "c-growth-dev")
		seedConvMsg(t, msgRepo, "c-growth-dev", "u1", "user", "起点", base)
		seedConvMsg(t, msgRepo, "c-growth-dev", "a1", "assistant", "起点答", base.Add(time.Second))
		if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
			ID: "cmp-high-dev", ConversationID: "c-growth-dev", Summary: "高 TokensAfter 摘要",
			ThroughMsgID: "a1", TriggerMode: model.CompactionTriggerAuto, TokensAfter: 40000,
			Model: "m", CreatedAt: base.Add(2 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		seedConvMsg(t, msgRepo, "c-growth-dev", "u2", "user", strings.Repeat("小", 500), base.Add(3*time.Second))
		seedConvMsg(t, msgRepo, "c-growth-dev", "a2", "assistant", "小答", base.Add(4*time.Second))
		if _, err := o.executeCompaction(context.Background(), autoCompactionJob("c-growth-dev", "a2", 40000, mock)); !errors.Is(err, ErrAutoCompactionSkip) {
			t.Fatalf("dev config small growth should skip, got %v", err)
		}
		if len(mock.reqs) != 0 {
			t.Fatalf("dev small growth skip must not call LLM: %d", len(mock.reqs))
		}
		seedConvMsg(t, msgRepo, "c-growth-dev", "u3", "user", strings.Repeat("大", 12000), base.Add(5*time.Second))
		seedConvMsg(t, msgRepo, "c-growth-dev", "a3", "assistant", "大答", base.Add(6*time.Second))
		row, err := o.executeCompaction(context.Background(), autoCompactionJob("c-growth-dev", "a3", 40000, mock))
		if err != nil || row.ThroughMsgID != "a3" || len(mock.reqs) != 1 {
			t.Fatalf("dev config growth >= quarter threshold should compact: row=%+v err=%v reqs=%d", row, err, len(mock.reqs))
		}
	})

	t.Run("production keep 15000 threshold 150000 quarter dominates keep", func(t *testing.T) {
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep}}
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		o.compactionThreshold = 150000
		o.compactionKeepTokens = 15000 // max(15000, 37500)=37500
		seedCompactionConv(t, db, "c-growth-prod")
		seedConvMsg(t, msgRepo, "c-growth-prod", "u1", "user", "起点", base)
		seedConvMsg(t, msgRepo, "c-growth-prod", "a1", "assistant", "起点答", base.Add(time.Second))
		if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
			ID: "cmp-high-prod", ConversationID: "c-growth-prod", Summary: "生产高 TokensAfter",
			ThroughMsgID: "a1", TriggerMode: model.CompactionTriggerAuto, TokensAfter: 150000,
			Model: "m", CreatedAt: base.Add(2 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		// 20000 > keep_tokens(15000) 但 < 37500 → 仍 skip（证明阈值是 autoThreshold/4）。
		seedConvMsg(t, msgRepo, "c-growth-prod", "u2", "user", strings.Repeat("中", 20000), base.Add(3*time.Second))
		seedConvMsg(t, msgRepo, "c-growth-prod", "a2", "assistant", "答", base.Add(4*time.Second))
		if _, err := o.executeCompaction(context.Background(), autoCompactionJob("c-growth-prod", "a2", 150000, mock)); !errors.Is(err, ErrAutoCompactionSkip) {
			t.Fatalf("production growth 20000 < 37500 should skip, got %v", err)
		}
		if len(mock.reqs) != 0 {
			t.Fatalf("production skip must not call LLM: %d", len(mock.reqs))
		}
		seedConvMsg(t, msgRepo, "c-growth-prod", "u3", "user", strings.Repeat("大", 25000), base.Add(5*time.Second))
		seedConvMsg(t, msgRepo, "c-growth-prod", "a3", "assistant", "答", base.Add(6*time.Second))
		row, err := o.executeCompaction(context.Background(), autoCompactionJob("c-growth-prod", "a3", 150000, mock))
		if err != nil || row.ThroughMsgID != "a3" || len(mock.reqs) != 1 {
			t.Fatalf("production growth >= 37500 should compact: row=%+v err=%v reqs=%d", row, err, len(mock.reqs))
		}
	})

	t.Run("soft deleted prev through filtered by coord", func(t *testing.T) {
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep}}
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		o.compactionThreshold = 1000
		o.compactionKeepTokens = 5
		seedCompactionConv(t, db, "c-growth-soft")
		seedConvMsg(t, msgRepo, "c-growth-soft", "m0", "user", "更早旧消息", base)
		seedConvMsg(t, msgRepo, "c-growth-soft", "prev-del", "assistant", "软删 prev through", base.Add(time.Second))
		if err := db.Model(&model.Message{}).Where("id = ?", "prev-del").Update("status", model.MsgStatusDeleted).Error; err != nil {
			t.Fatal(err)
		}
		if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
			ID: "cmp-soft-prev", ConversationID: "c-growth-soft", Summary: "软删 through 前摘要",
			ThroughMsgID: "prev-del", TriggerMode: model.CompactionTriggerAuto, TokensAfter: 1200,
			Model: "m", CreatedAt: base.Add(2 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		// 隐藏消息不应计入新增量；prev.through 不在 snapMsgs 中，必须按坐标过滤新增消息。
		seedConvMsg(t, msgRepo, "c-growth-soft", "hidden", "user", strings.Repeat("隐", 5000), base.Add(3*time.Second))
		if err := db.Model(&model.Message{}).Where("id = ?", "hidden").Update("status", model.MsgStatusHidden).Error; err != nil {
			t.Fatal(err)
		}
		seedConvMsg(t, msgRepo, "c-growth-soft", "u-new", "user", strings.Repeat("新", 400), base.Add(4*time.Second))
		seedConvMsg(t, msgRepo, "c-growth-soft", "a-new", "assistant", "新答", base.Add(5*time.Second))
		row, err := o.executeCompaction(context.Background(), autoCompactionJob("c-growth-soft", "a-new", 1000, mock))
		if err != nil {
			t.Fatalf("soft-deleted prev through should be filtered by coord and proceed: %v", err)
		}
		if row.ThroughMsgID != "a-new" || len(mock.reqs) != 1 {
			t.Fatalf("soft prev row/req wrong: row=%+v reqs=%d", row, len(mock.reqs))
		}
		lastReqMsg := mock.reqs[0].Messages[len(mock.reqs[0].Messages)-1]
		if !strings.Contains(lastReqMsg.Content, "合并更新") {
			t.Fatalf("soft-deleted prev through must still select prev: %.120s", lastReqMsg.Content)
		}
	})

	t.Run("new row still high keeps throttle on following turn", func(t *testing.T) {
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep, okStep}}
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		o.compactionThreshold = 1000
		o.compactionKeepTokens = 5000
		seedCompactionConv(t, db, "c-growth-repeat")
		// 首轮压缩需至少两个 exchange 才能保留尾段；最后一段足够长使新行 TokensAfter 仍超阈值。
		seedConvMsg(t, msgRepo, "c-growth-repeat", "u1", "user", "第一问", base)
		seedConvMsg(t, msgRepo, "c-growth-repeat", "a1", "assistant", "第一答", base.Add(time.Second))
		seedConvMsg(t, msgRepo, "c-growth-repeat", "u2", "user", strings.Repeat("旧", 1500), base.Add(2*time.Second))
		seedConvMsg(t, msgRepo, "c-growth-repeat", "a2", "assistant", "旧答", base.Add(3*time.Second))
		first, err := o.executeCompaction(context.Background(), autoCompactionJob("c-growth-repeat", "a2", 1000, mock))
		if err != nil {
			t.Fatalf("first auto compaction: %v", err)
		}
		if first.TokensAfter < 1000 {
			t.Fatalf("test fixture expected new row TokensAfter >= threshold, got %d", first.TokensAfter)
		}
		seedConvMsg(t, msgRepo, "c-growth-repeat", "u3", "user", "小增量", base.Add(4*time.Second))
		seedConvMsg(t, msgRepo, "c-growth-repeat", "a3", "assistant", "小答", base.Add(5*time.Second))
		if _, err := o.executeCompaction(context.Background(), autoCompactionJob("c-growth-repeat", "a3", 1000, mock)); !errors.Is(err, ErrAutoCompactionSkip) {
			t.Fatalf("following turn with high TokensAfter and tiny growth should skip, got %v", err)
		}
		if len(mock.reqs) != 1 {
			t.Fatalf("tiny growth skip must not call LLM again: %d", len(mock.reqs))
		}
		seedConvMsg(t, msgRepo, "c-growth-repeat", "u4", "user", strings.Repeat("大", 6000), base.Add(6*time.Second))
		seedConvMsg(t, msgRepo, "c-growth-repeat", "a4", "assistant", "大答", base.Add(7*time.Second))
		second, err := o.executeCompaction(context.Background(), autoCompactionJob("c-growth-repeat", "a4", 1000, mock))
		if err != nil || second.ThroughMsgID != "a4" || len(mock.reqs) != 2 {
			t.Fatalf("following turn with enough growth should compact again: row=%+v err=%v reqs=%d", second, err, len(mock.reqs))
		}
		latest, _ := compRepo.LatestByConversation(context.Background(), "c-growth-repeat")
		if latest == nil || latest.ID != second.ID {
			t.Fatalf("latest compaction row mismatch: %+v", latest)
		}
	})

	t.Run("nothing to compact checked before guard", func(t *testing.T) {
		mock := &compactMockLLM{}
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		o.compactionThreshold = 1000
		o.compactionKeepTokens = 5
		seedCompactionConv(t, db, "c-growth-nothing")
		seedConvMsg(t, msgRepo, "c-growth-nothing", "u1", "user", "问", base)
		seedConvMsg(t, msgRepo, "c-growth-nothing", "a1", "assistant", "答", base.Add(time.Second))
		if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
			ID: "cmp-nothing", ConversationID: "c-growth-nothing", Summary: "s", ThroughMsgID: "a1",
			TriggerMode: model.CompactionTriggerAuto, TokensAfter: 9999, Model: "m", CreatedAt: base,
		}); err != nil {
			t.Fatal(err)
		}
		_, err := o.executeCompaction(context.Background(), autoCompactionJob("c-growth-nothing", "a1", 1000, mock))
		if !errors.Is(err, ErrNothingToCompact) {
			t.Fatalf("same through with high TokensAfter must return ErrNothingToCompact before guard, got %v", err)
		}
	})
}

func TestRecoverMainOverflow_SkipHistoryGateAndCheckpointAllow(t *testing.T) {
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	okStep := func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		return llm.Message{Content: okSummary("ovf")}, nil
	}

	t.Run("no checkpoint recovers via sync compaction", func(t *testing.T) {
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep}}
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		o.compactionKeepTokens = 5
		seedCompactionConv(t, db, "c-ovf-gate")
		seedConvMsg(t, msgRepo, "c-ovf-gate", "old-u", "user", "旧问题", base)
		seedConvMsg(t, msgRepo, "c-ovf-gate", "old-a", "assistant", "旧回答", base.Add(time.Second))
		seedConvMsg(t, msgRepo, "c-ovf-gate", "cur", "user", "当前问题", base.Add(2*time.Second))
		state := &reactState{
			msgs: []llm.Message{{Role: "user", Content: "CUR"}}, userMsgID: "cur", turnStartIdx: 0,
		}
		req := &RunRequest{
			UserID: "u1", ConversationID: "c-ovf-gate", Mode: "work",
		}
		if ok, _ := o.recoverMainOverflow(context.Background(), req, state, "SYS", mock); !ok {
			t.Fatal("no checkpoint should still recover via sync compaction")
		}
		if state.overflowRetries != 1 {
			t.Fatalf("overflowRetries = %d, want 1", state.overflowRetries)
		}
		if len(state.msgs) != 2 || !strings.HasPrefix(state.msgs[0].Content, checkpointOpenTag) || state.msgs[1].Content != "CUR" {
			t.Fatalf("recovered state wrong: %+v", state.msgs)
		}
		if len(mock.reqs) != 1 {
			t.Fatalf("expected 1 summary call, got %d", len(mock.reqs))
		}
		latest, _ := compRepo.LatestByConversation(context.Background(), "c-ovf-gate")
		if latest == nil || latest.ThroughMsgID != "old-a" || latest.TriggerMode != model.CompactionTriggerAuto {
			t.Fatalf("compaction row wrong: %+v", latest)
		}
	})

	t.Run("missing deps or bad state rejected", func(t *testing.T) {
		if ok, _ := (&Orchestrator{}).recoverMainOverflow(context.Background(), &RunRequest{}, &reactState{}, "SYS", &compactMockLLM{}); ok {
			t.Fatal("nil repos must reject")
		}
		o, _, _, _ := setupCompactionEnv(t, &compactMockLLM{})
		req := &RunRequest{UserID: "u1", ConversationID: "c"}
		if ok, _ := o.recoverMainOverflow(context.Background(), req, nil, "SYS", &compactMockLLM{}); ok {
			t.Fatal("nil state must reject")
		}
		if ok, _ := o.recoverMainOverflow(context.Background(), req, &reactState{overflowRetries: 1}, "SYS", &compactMockLLM{}); ok {
			t.Fatal("retry exhausted must reject")
		}
	})

	t.Run("skip history with checkpoint allows compaction and reload", func(t *testing.T) {
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep}}
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		o.compactionKeepTokens = 5
		seedCompactionConv(t, db, "c-ovf-allow")
		seedConvMsg(t, msgRepo, "c-ovf-allow", "old-u", "user", "旧 session 问", base)
		seedConvMsg(t, msgRepo, "c-ovf-allow", "old-a", "assistant", "旧 session 答", base.Add(time.Second))
		seedConvMsg(t, msgRepo, "c-ovf-allow", "mid-u", "user", "断档后中间问题", base.Add(2*time.Hour))
		seedConvMsg(t, msgRepo, "c-ovf-allow", "mid-a", "assistant", "断档后中间回答", base.Add(2*time.Hour+time.Second))
		seedConvMsg(t, msgRepo, "c-ovf-allow", "cur-u", "user", "当前问题不应进摘要", base.Add(2*time.Hour+2*time.Second))
		if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
			ID: "cmp-existing", ConversationID: "c-ovf-allow", Summary: "旧 checkpoint 摘要",
			ThroughMsgID: "old-a", TriggerMode: model.CompactionTriggerAuto, TokensAfter: 100,
			Model: "m", CreatedAt: base.Add(2 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		state := &reactState{
			msgs: []llm.Message{
				{Role: "user", Content: "OLD-PLACEHOLDER"},
				{Role: "user", Content: "CURRENT-TURN-XML"},
				{Role: "assistant", Content: "当前轮已做工具调用"},
			},
			userMsgID: "cur-u", turnStartIdx: 1,
			lastMainSnapshot: &compactionSnapshot{Client: mock, Tools: []llm.ToolDefinition{{Name: "web"}}},
		}
		req := &RunRequest{
			UserID: "u1", ConversationID: "c-ovf-allow", Mode: "work",

			CompactionCheckpoint: true,
		}
		if ok, _ := o.recoverMainOverflow(context.Background(), req, state, "SYS", mock); !ok {
			t.Fatal("SkipHistory with checkpoint must allow overflow recovery")
		}
		if state.overflowRetries != 1 {
			t.Fatalf("overflowRetries = %d, want 1", state.overflowRetries)
		}
		if len(state.msgs) != 3 || state.turnStartIdx != 1 ||
			!strings.HasPrefix(state.msgs[0].Content, checkpointOpenTag) ||
			!strings.Contains(state.msgs[0].Content, "ovf") ||
			state.msgs[1].Content != "CURRENT-TURN-XML" || state.msgs[2].Content != "当前轮已做工具调用" {
			t.Fatalf("state not rebuilt with new checkpoint + current turn: idx=%d msgs=%+v", state.turnStartIdx, state.msgs)
		}
		latest, _ := compRepo.LatestByConversation(context.Background(), "c-ovf-allow")
		if latest == nil || latest.ThroughMsgID != "mid-a" || latest.TriggerMode != model.CompactionTriggerAuto {
			t.Fatalf("overflow compaction row wrong: %+v", latest)
		}
		if len(mock.reqs) != 1 {
			t.Fatalf("expected 1 summary call, got %d", len(mock.reqs))
		}
		for _, m := range mock.reqs[0].Messages {
			if strings.Contains(m.Content, "当前问题不应进摘要") {
				t.Fatalf("current turn user leaked into overflow summary: %+v", m)
			}
		}
		if ok, _ := o.recoverMainOverflow(context.Background(), req, state, "SYS", mock); ok {
			t.Fatal("second recovery call must be rejected (no recursion)")
		}
	})

	t.Run("initial false checkpoint flag is set when reload returns checkpoint", func(t *testing.T) {
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep}}
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		o.compactionKeepTokens = 5
		seedCompactionConv(t, db, "c-ovf-flag")
		seedConvMsg(t, msgRepo, "c-ovf-flag", "old-u", "user", "旧问题", base)
		seedConvMsg(t, msgRepo, "c-ovf-flag", "old-a", "assistant", "旧回答", base.Add(time.Second))
		seedConvMsg(t, msgRepo, "c-ovf-flag", "cur-u", "user", "当前问题", base.Add(2*time.Second))
		state := &reactState{
			msgs: []llm.Message{
				{Role: "user", Content: "OLD-CONTEXT"},
				{Role: "user", Content: "CURRENT-TURN"},
			},
			userMsgID: "cur-u", turnStartIdx: 1,
			lastMainSnapshot: &compactionSnapshot{Client: mock},
		}
		req := &RunRequest{
			UserID: "u1", ConversationID: "c-ovf-flag", Mode: "work",

			CompactionCheckpoint: false,
		}
		if ok, _ := o.recoverMainOverflow(context.Background(), req, state, "SYS", mock); !ok {
			t.Fatal("continuous overflow recovery should succeed")
		}
		if !req.CompactionCheckpoint {
			t.Fatal("reload returning checkpoint must set req.CompactionCheckpoint=true even when initially false")
		}
		if len(state.msgs) != 2 || state.turnStartIdx != 1 ||
			!strings.HasPrefix(state.msgs[0].Content, checkpointOpenTag) ||
			!strings.Contains(state.msgs[0].Content, "ovf") ||
			state.msgs[1].Content != "CURRENT-TURN" {
			t.Fatalf("reload state wrong: idx=%d msgs=%+v", state.turnStartIdx, state.msgs)
		}
		latest, _ := compRepo.LatestByConversation(context.Background(), "c-ovf-flag")
		if latest == nil || latest.ThroughMsgID != "old-a" || len(mock.reqs) != 1 {
			t.Fatalf("overflow compaction row/req wrong: row=%+v reqs=%d", latest, len(mock.reqs))
		}
	})

	t.Run("nothing to compact still reloads existing checkpoint", func(t *testing.T) {
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep}}
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		o.compactionKeepTokens = 5
		seedCompactionConv(t, db, "c-ovf-nothing")
		seedConvMsg(t, msgRepo, "c-ovf-nothing", "old-u", "user", "旧问题", base)
		seedConvMsg(t, msgRepo, "c-ovf-nothing", "old-a", "assistant", "旧回答", base.Add(time.Second))
		seedConvMsg(t, msgRepo, "c-ovf-nothing", "cur-u", "user", "当前问题", base.Add(2*time.Second))
		if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
			ID: "cmp-cover-all", ConversationID: "c-ovf-nothing", Summary: "已覆盖全部历史的摘要",
			ThroughMsgID: "old-a", TriggerMode: model.CompactionTriggerAuto, TokensAfter: 100,
			Model: "m", CreatedAt: base.Add(2 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		state := &reactState{
			msgs: []llm.Message{
				{Role: "user", Content: "CURRENT-XML"},
				{Role: "assistant", Content: "当前轮工具"},
			},
			userMsgID: "cur-u", turnStartIdx: 0,
		}
		req := &RunRequest{
			UserID: "u1", ConversationID: "c-ovf-nothing", Mode: "work",

			CompactionCheckpoint: true,
		}
		if ok, _ := o.recoverMainOverflow(context.Background(), req, state, "SYS", mock); !ok {
			t.Fatal("ErrNothingToCompact should still reload checkpoint and allow retry")
		}
		if len(mock.reqs) != 0 {
			t.Fatalf("ErrNothingToCompact must not call summary LLM: %d", len(mock.reqs))
		}
		if len(state.msgs) != 3 || state.turnStartIdx != 1 ||
			!strings.HasPrefix(state.msgs[0].Content, checkpointOpenTag) ||
			!strings.Contains(state.msgs[0].Content, "已覆盖全部历史的摘要") ||
			state.msgs[1].Content != "CURRENT-XML" || state.msgs[2].Content != "当前轮工具" {
			t.Fatalf("ErrNothing reload state wrong: idx=%d msgs=%+v", state.turnStartIdx, state.msgs)
		}
	})

	t.Run("invalid turnStartIdx returns false", func(t *testing.T) {
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep}}
		o, msgRepo, _, db := setupCompactionEnv(t, mock)
		o.compactionKeepTokens = 5
		seedCompactionConv(t, db, "c-ovf-idx")
		seedConvMsg(t, msgRepo, "c-ovf-idx", "old-u", "user", "旧问题", base)
		seedConvMsg(t, msgRepo, "c-ovf-idx", "old-a", "assistant", "旧回答", base.Add(time.Second))
		seedConvMsg(t, msgRepo, "c-ovf-idx", "cur-u", "user", "当前问题", base.Add(2*time.Second))
		state := &reactState{msgs: []llm.Message{{Role: "user", Content: "X"}}, userMsgID: "cur-u", turnStartIdx: -1}
		req := &RunRequest{UserID: "u1", ConversationID: "c-ovf-idx", Mode: "work"}
		if ok, _ := o.recoverMainOverflow(context.Background(), req, state, "SYS", mock); ok {
			t.Fatal("invalid turnStartIdx must return false")
		}
		if len(mock.reqs) != 1 {
			t.Fatalf("expected compaction attempted before invalid index check, reqs=%d", len(mock.reqs))
		}
	})

	t.Run("lock busy and compaction failure return false", func(t *testing.T) {
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
			func(context.Context, *llm.ChatRequest) (llm.Message, error) {
				return llm.Message{}, errors.New("summary failed")
			},
		}}
		o, msgRepo, _, db := setupCompactionEnv(t, mock)
		seedCompactionConv(t, db, "c-ovf-fail")
		seedConvMsg(t, msgRepo, "c-ovf-fail", "u1", "user", "旧问", base)
		seedConvMsg(t, msgRepo, "c-ovf-fail", "a1", "assistant", "旧答", base.Add(time.Second))
		seedConvMsg(t, msgRepo, "c-ovf-fail", "cur-u", "user", "当前问", base.Add(2*time.Second))

		// 锁被占用：短 ctx 等锁超时返回 false
		if !o.compactionLocks.tryAcquire("c-ovf-fail") {
			t.Fatal("acquire lock")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
		state := &reactState{msgs: []llm.Message{{Role: "user", Content: "CUR"}}, userMsgID: "cur-u", turnStartIdx: 0}
		req := &RunRequest{UserID: "u1", ConversationID: "c-ovf-fail", Mode: "work"}
		if ok, _ := o.recoverMainOverflow(ctx, req, state, "SYS", mock); ok {
			cancel()
			t.Fatal("lock busy should return false")
		}
		cancel()
		o.compactionLocks.release("c-ovf-fail")

		// 摘要失败：只记日志并返回 false，不写行、不替换 state（换新 state 避免上次重试计数拦截）
		state = &reactState{msgs: []llm.Message{{Role: "user", Content: "CUR"}}, userMsgID: "cur-u", turnStartIdx: 0}
		beforeMsgs := append([]llm.Message(nil), state.msgs...)
		if ok, _ := o.recoverMainOverflow(context.Background(), req, state, "SYS", mock); ok {
			t.Fatal("summary failure should return false")
		}
		if len(mock.reqs) != 1 {
			t.Fatalf("expected one failed summary attempt, got %d", len(mock.reqs))
		}
		if len(state.msgs) != len(beforeMsgs) || state.msgs[0].Content != "CUR" {
			t.Fatalf("failed compaction must not replace state msgs: %+v", state.msgs)
		}
	})
}

func TestExecuteCompaction_EdgeErrorBranches(t *testing.T) {
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	okStep := func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		return llm.Message{Content: okSummary("edge")}, nil
	}

	// 未配置 repo（接线错误）
	if _, err := (&Orchestrator{}).executeCompaction(context.Background(), compactionJob{}); err == nil || !strings.Contains(err.Error(), "repo not configured") {
		t.Fatalf("nil repos should error: %v", err)
	}
	if _, err := (&Orchestrator{}).CompactConversationNow("u1", "c", ManualCompactionOptions{}); err == nil || !strings.Contains(err.Error(), "repo not configured") {
		t.Fatalf("nil repos manual compact should error: %v", err)
	}

	// 加载消息 / 最近 compaction 错误
	t.Run("load messages and load recent compactions errors", func(t *testing.T) {
		o, _, _, db := setupCompactionEnv(t, &compactMockLLM{})
		seedCompactionConv(t, db, "c-edge-msg")
		if err := db.Migrator().DropTable(&model.Message{}); err != nil {
			t.Fatal(err)
		}
		if _, err := o.executeCompaction(context.Background(), compactionJob{userID: "u1", conversationID: "c-edge-msg", triggerMode: model.CompactionTriggerManual}); err == nil || !strings.Contains(err.Error(), "load messages") {
			t.Fatalf("missing messages table should surface load messages error: %v", err)
		}
		o2, _, _, db2 := setupCompactionEnv(t, &compactMockLLM{})
		seedCompactionConv(t, db2, "c-edge-comp")
		if err := db2.Migrator().DropTable(&model.ConversationCompaction{}); err != nil {
			t.Fatal(err)
		}
		if _, err := o2.executeCompaction(context.Background(), compactionJob{userID: "u1", conversationID: "c-edge-comp", triggerMode: model.CompactionTriggerManual}); err == nil || !strings.Contains(err.Error(), "load recent compactions") {
			t.Fatalf("missing compactions table should surface load recent compactions error: %v", err)
		}
	})

	// beforeMsgID / pinned through 不存在
	t.Run("before and pinned through missing are nothing to compact", func(t *testing.T) {
		mock := &compactMockLLM{}
		o, msgRepo, _, db := setupCompactionEnv(t, mock)
		seedCompactionConv(t, db, "c-edge-bounds")
		seedConvMsg(t, msgRepo, "c-edge-bounds", "u1", "user", "问", base)
		seedConvMsg(t, msgRepo, "c-edge-bounds", "a1", "assistant", "答", base.Add(time.Second))
		if _, err := o.executeCompaction(context.Background(), compactionJob{
			userID: "u1", conversationID: "c-edge-bounds", triggerMode: model.CompactionTriggerAuto,
			beforeMsgID: "missing-before", isOverflow: true,
		}); !errors.Is(err, ErrNothingToCompact) {
			t.Fatalf("missing before row should be nothing to compact, got %v", err)
		}
		if _, err := o.executeCompaction(context.Background(), compactionJob{
			userID: "u1", conversationID: "c-edge-bounds", triggerMode: model.CompactionTriggerAuto,
			throughMsgID: "missing-through",
		}); !errors.Is(err, ErrNothingToCompact) {
			t.Fatalf("pinned through not in snapshot should be nothing to compact, got %v", err)
		}
	})

	// prev 比本次 through 更晚（异常）→ 忽略 prev，按首次压缩处理
	t.Run("prev later than through is ignored", func(t *testing.T) {
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep}}
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		o.compactionKeepTokens = 5
		seedCompactionConv(t, db, "c-edge-prev-later")
		seedConvMsg(t, msgRepo, "c-edge-prev-later", "u1", "user", "第一问", base)
		seedConvMsg(t, msgRepo, "c-edge-prev-later", "a1", "assistant", "第一答", base.Add(time.Second))
		seedConvMsg(t, msgRepo, "c-edge-prev-later", "u2", "user", "第二问", base.Add(2*time.Second))
		seedConvMsg(t, msgRepo, "c-edge-prev-later", "a2", "assistant", "第二答", base.Add(3*time.Second))
		if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
			ID: "cmp-prev-later", ConversationID: "c-edge-prev-later", Summary: "更晚的异常 prev",
			ThroughMsgID: "a2", TriggerMode: model.CompactionTriggerAuto, TokensAfter: 10, Model: "m",
			CreatedAt: base.Add(4 * time.Second),
		}); err != nil {
			t.Fatal(err)
		}
		row, err := o.executeCompaction(context.Background(), autoCompactionJob("c-edge-prev-later", "a1", 1000, mock))
		if err != nil {
			t.Fatalf("prev later than through should be ignored and compact: %v", err)
		}
		if row.ThroughMsgID != "a1" || len(mock.reqs) != 1 {
			t.Fatalf("prev-later compaction row wrong: %+v reqs=%d", row, len(mock.reqs))
		}
		last := mock.reqs[0].Messages[len(mock.reqs[0].Messages)-1]
		if strings.Contains(last.Content, "合并更新") {
			t.Fatalf("ignored prev should not produce update prompt: %.120s", last.Content)
		}
	})

	// 会话不存在/已删除：摘要成功但 CreateIfConversationActive 返回 false → ErrConversationInactive
	t.Run("inactive conversation returns ErrConversationInactive", func(t *testing.T) {
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep}}
		o, msgRepo, compRepo, _ := setupCompactionEnv(t, mock)
		o.compactionKeepTokens = 5
		prevSnap, err := ctxresource.MarshalSnapshot(&ctxresource.Snapshot{V: ctxresource.SchemaVersion})
		if err != nil {
			t.Fatal(err)
		}
		seedConvMsg(t, msgRepo, "c-inactive", "u1", "user", "旧问", base)
		seedConvMsg(t, msgRepo, "c-inactive", "a1", "assistant", "旧答", base.Add(time.Second))
		seedConvMsg(t, msgRepo, "c-inactive", "u2", "user", "新问", base.Add(2*time.Second))
		seedConvMsg(t, msgRepo, "c-inactive", "a2", "assistant", "新答", base.Add(3*time.Second))
		if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
			ID: "cmp-inactive-prev", ConversationID: "c-inactive", Summary: "旧摘要",
			ResourceExtra: &prevSnap, ThroughMsgID: "a1", TriggerMode: model.CompactionTriggerAuto,
			TokensAfter: 10, Model: "m", CreatedAt: base.Add(1500 * time.Millisecond),
		}); err != nil {
			t.Fatal(err)
		}
		// 故意不创建 conversation 行；prev 有 resource_extra 走继承路径，最终写行时返回 inactive。
		if _, err := o.executeCompaction(context.Background(), compactionJob{
			userID: "u1", conversationID: "c-inactive", triggerMode: model.CompactionTriggerManual,
			systemPrompt: "SYS", client: mock,
		}); !errors.Is(err, ErrConversationInactive) {
			t.Fatalf("inactive conversation should return ErrConversationInactive, got %v", err)
		}
		if len(mock.reqs) != 1 {
			t.Fatalf("summary should be generated before inactive check, reqs=%d", len(mock.reqs))
		}
	})
}
