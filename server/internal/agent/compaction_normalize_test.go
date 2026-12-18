package agent

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

func TestRunOneRound_SnapshotRecordsCurrentUserAndSummaryRequestNormalizes(t *testing.T) {
	t0 := time.Date(2026, 12, 18, 1, 52, 0, 0, time.UTC) // 北京时间 2026-12-18 09:52
	xmlCtx := "<events>旧事件</events><current_datetime>2026年12月18日</current_datetime><user_query>真实问题</user_query>"
	userMsg := &model.Message{ID: "u2", Content: "真实问题", CreatedAt: t0, XMLContext: &xmlCtx}
	req := &RunRequest{
		UserID: "u1", ConversationID: "c1",
		Messages: []llm.Message{
			{Role: "user", Content: "[2026-12-17 10:00] 旧问题", ID: "u1"},
			{Role: "assistant", Content: "旧回答", ID: "a1"},
		},
	}
	state := newReActState(req, userMsg)
	if state.turnStartIdx != 2 || state.currentUserText != "[2026-12-18 09:52] 真实问题" {
		t.Fatalf("state current user meta wrong: idx=%d text=%q", state.turnStartIdx, state.currentUserText)
	}

	o := newTestOrch()
	mock := &mockLLMClient{responses: []mockLLMResponse{{
		events: append(makeTextDeltas("新回答"), makeDone()),
	}}}
	events := make(chan *llm.StreamEvent, 16)
	if !o.runOneRound(context.Background(), events, mock, req, "SYS", nil, state, 0) {
		t.Fatal("runOneRound should finish")
	}
	snap := state.lastMainSnapshot
	if snap == nil {
		t.Fatal("snapshot missing")
	}
	if snap.CurrentUserIdx != 2 || snap.CurrentUserText != "[2026-12-18 09:52] 真实问题" {
		t.Fatalf("snapshot current user meta wrong: idx=%d text=%q", snap.CurrentUserIdx, snap.CurrentUserText)
	}
	if !strings.Contains(snap.Messages[2].Content, "<events>") {
		t.Fatalf("warm snapshot should keep original request bytes: %q", snap.Messages[2].Content)
	}

	sumReq, _, err := o.buildCompactionSummaryRequest(compactionJob{
		userID: "u1", conversationID: "c1",
		snapshot: snap, finalAssistant: state.finalAssistant, useWarm: true,
	}, false, "INSTR", nil)
	if err != nil {
		t.Fatalf("buildCompactionSummaryRequest: %v", err)
	}
	if sumReq.SystemPrompt != "SYS" {
		t.Errorf("system prompt changed: %q", sumReq.SystemPrompt)
	}
	if sumReq.Messages[2].Content != "[2026-12-18 09:52] 真实问题" {
		t.Fatalf("current user should be normalized, got %q", sumReq.Messages[2].Content)
	}
	for _, leaked := range []string{"<events>", "<user_query>", "旧事件"} {
		if strings.Contains(sumReq.Messages[2].Content, leaked) {
			t.Errorf("normalized current user must not contain %q: %q", leaked, sumReq.Messages[2].Content)
		}
	}
	// 历史消息与最终 assistant 不变
	if sumReq.Messages[0].Content != "[2026-12-17 10:00] 旧问题" || sumReq.Messages[1].Content != "旧回答" {
		t.Errorf("history changed: %+v", sumReq.Messages[:2])
	}
	if sumReq.Messages[3].Role != "assistant" || sumReq.Messages[3].Content != "新回答" {
		t.Errorf("final assistant wrong: %+v", sumReq.Messages[3])
	}
	if last := sumReq.Messages[len(sumReq.Messages)-1]; last.Role != "user" || last.Content != "INSTR" {
		t.Errorf("instruction should be last: %+v", last)
	}
	// warm 快照本身不被修改（后续轮次前缀缓存仍用原始请求字节）
	if !strings.Contains(state.lastMainSnapshot.Messages[2].Content, "<events>") {
		t.Errorf("snapshot messages must not be mutated: %q", state.lastMainSnapshot.Messages[2].Content)
	}
}

func TestNormalizeCompactionSnapshotUser(t *testing.T) {
	msgs := []llm.Message{{Role: "user", Content: "a"}, {Role: "user", Content: "b"}}
	normalizeCompactionSnapshotUser(msgs, &compactionSnapshot{CurrentUserIdx: 5, CurrentUserText: "x"})
	if msgs[0].Content != "a" || msgs[1].Content != "b" {
		t.Errorf("out-of-range index should not change messages: %+v", msgs)
	}
	normalizeCompactionSnapshotUser(msgs, &compactionSnapshot{CurrentUserIdx: 1})
	if msgs[1].Content != "b" {
		t.Errorf("empty CurrentUserText should not replace: %+v", msgs)
	}
	normalizeCompactionSnapshotUser(msgs, &compactionSnapshot{CurrentUserIdx: 1, CurrentUserText: "[t] b"})
	if msgs[1].Content != "[t] b" || msgs[0].Content != "a" {
		t.Errorf("only current user should be replaced: %+v", msgs)
	}
}

func TestCompactionSummaryInput_AutoAndManualAligned(t *testing.T) {
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("aligned")}, nil
		},
	}}
	o, msgRepo, _, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 5
	o.systemPromptBuilder = promptbuilder.NewPromptBuilder("base", o.registry, nil, false)
	seedCompactionConv(t, db, "c-align")
	// 接上画像/摘要仓库并种数据：若 manual 路径重新拼 stable context，system prompt 断言必须能抓到。
	if err := db.AutoMigrate(&model.ConversationSummary{}, &model.UserProfileFact{}); err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.ConversationSummary{
		ID: "sum-align", UserID: "u1", ConversationID: "c-align",
		SummaryText: "测试摘要文本", CreatedAt: time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Create(&model.UserProfileFact{
		ID: "f-align", UserID: "u1", Field: "称呼", Value: "测试画像值",
		Status: model.FactStatusActive, CreatedAt: time.Now(),
	}).Error; err != nil {
		t.Fatal(err)
	}
	o.summaryRepo = service.NewConversationSummaryRepo(db)
	o.profileFactRepo = service.NewUserProfileFactRepo(db)
	o.vectorStore = NewVectorStore()
	o.summaryAttachCount = 10
	o.summaryAttachMaxDays = 3
	t0 := time.Date(2026, 12, 18, 1, 52, 0, 0, time.UTC)
	u1XML := "<events>旧事件</events><user_query>旧问题</user_query>"
	u2XML := "<profile>旧画像</profile><events>旧事件</events><user_query>真实问题</user_query>"
	rows := []model.Message{
		{ID: "u1", ConversationID: "c-align", UserID: "u1", Role: "user", Content: "旧问题", XMLContext: &u1XML, Status: model.MsgStatusNormal, CreatedAt: t0},
		{ID: "a1", ConversationID: "c-align", UserID: "u1", Role: "assistant", Content: "旧回答", Status: model.MsgStatusNormal, CreatedAt: t0.Add(time.Second)},
		{ID: "u2", ConversationID: "c-align", UserID: "u1", Role: "user", Content: "真实问题", XMLContext: &u2XML, Status: model.MsgStatusNormal, CreatedAt: t0.Add(2 * time.Second)},
		{ID: "a2", ConversationID: "c-align", UserID: "u1", Role: "assistant", Content: "新回答", Status: model.MsgStatusNormal, CreatedAt: t0.Add(3 * time.Second)},
	}
	for i := range rows {
		if err := msgRepo.Create(context.Background(), &rows[i]); err != nil {
			t.Fatal(err)
		}
	}

	// 手动路径：DB 重建 → BuildMessagesForFlash 简化
	if _, err := o.CompactConversationNow("u1", "c-align", ManualCompactionOptions{Mode: "work"}); err != nil {
		t.Fatalf("manual compact: %v", err)
	}
	if len(mock.reqs) != 1 {
		t.Fatalf("expected 1 manual summary call, got %d", len(mock.reqs))
	}
	manualReq := mock.reqs[0]
	for _, forbidden := range []string{"<profile", "<summaries", "测试画像值", "测试摘要文本", "旧画像"} {
		if strings.Contains(manualReq.SystemPrompt, forbidden) {
			t.Fatalf("manual summary system prompt must not contain %q:\n%s", forbidden, manualReq.SystemPrompt)
		}
	}

	// 自动路径：主循环快照（历史 + 当前 user XMLContext）+ 最终 assistant
	history := BuildMessagesForFlash(filterRenderableMessages(rows[:2]), true)
	autoState := newReActState(&RunRequest{Messages: history}, &rows[2])
	autoSnap := newCompactionSnapshot(mock, &llm.ChatRequest{SystemPrompt: manualReq.SystemPrompt, Messages: autoState.msgs})
	autoSnap.CurrentUserIdx = autoState.turnStartIdx
	autoSnap.CurrentUserText = autoState.currentUserText
	autoReq, _, err := o.buildCompactionSummaryRequest(compactionJob{
		userID: "u1", conversationID: "c-align", snapshot: autoSnap,
		finalAssistant: &llm.Message{Role: "assistant", Content: "新回答"}, useWarm: true,
	}, false, buildSummaryPrompt(false), nil)
	if err != nil {
		t.Fatalf("build auto summary request: %v", err)
	}

	if len(autoReq.Messages) != len(manualReq.Messages) {
		t.Fatalf("auto/manual message count differ: auto=%d manual=%d", len(autoReq.Messages), len(manualReq.Messages))
	}
	for i := range manualReq.Messages {
		am, mm := autoReq.Messages[i], manualReq.Messages[i]
		if am.Role != mm.Role || am.Content != mm.Content {
			t.Fatalf("message %d mismatch auto=(%s,%q) manual=(%s,%q)", i, am.Role, am.Content, mm.Role, mm.Content)
		}
		if i < len(manualReq.Messages)-1 && (strings.Contains(am.Content, "<events>") || strings.Contains(am.Content, "<profile>") ||
			strings.Contains(am.Content, "<user_query>")) {
			t.Fatalf("normalized summary input must not contain injected XML: %q", am.Content)
		}
	}
	if !strings.Contains(manualReq.Messages[2].Content, "[2026-12-18 09:52] 真实问题") {
		t.Errorf("current user should be SimpleUserContent form, got %q", manualReq.Messages[2].Content)
	}
	last := manualReq.Messages[len(manualReq.Messages)-1]
	for _, want := range []string{"只总结用户与助手的实际对话", "不要抄进摘要", "<profile>", "<events>"} {
		if !strings.Contains(last.Content, want) {
			t.Errorf("summary prompt missing rule %q", want)
		}
	}
}

// 真实链路：消息经 repo.Create 落库（CreatedAt 由 GORM 自动填充），
// 再读回交给 newReActState，currentUserText 的时间必须来自持久化 CreatedAt（北京时间）。
func TestSimpleUserContent_UsesPersistedCreatedAtFromCreate(t *testing.T) {
	o, msgRepo, _, db := setupCompactionEnv(t, &compactMockLLM{})
	seedCompactionConv(t, db, "c-created")
	ctx := context.Background()

	before := time.Now().Add(-time.Second)
	xmlCtx := "<user_query>真实问题</user_query>"
	msg := &model.Message{
		ID: "u-auto-time", ConversationID: "c-created", UserID: "u1",
		Role: "user", Content: "真实问题", XMLContext: &xmlCtx, Status: model.MsgStatusNormal,
	}
	if err := msgRepo.Create(ctx, msg); err != nil {
		t.Fatalf("create message: %v", err)
	}
	if msg.CreatedAt.IsZero() {
		t.Fatal("Create should auto-populate CreatedAt")
	}
	if msg.CreatedAt.Before(before) || msg.CreatedAt.After(time.Now().Add(time.Second)) {
		t.Fatalf("CreatedAt not around now: %v", msg.CreatedAt)
	}

	loaded, err := o.subMsgRepo.GetByIDAnyStatus(ctx, "u-auto-time")
	if err != nil || loaded == nil {
		t.Fatalf("reload message: loaded=%v err=%v", loaded, err)
	}
	if loaded.CreatedAt.IsZero() {
		t.Fatal("reloaded CreatedAt must not be zero")
	}
	state := newReActState(&RunRequest{}, loaded)
	want := fmt.Sprintf("[%s] 真实问题", loaded.CreatedAt.In(config.BJ).Format("2006-01-02 15:04"))
	if state.currentUserText != want {
		t.Fatalf("currentUserText=%q want %q", state.currentUserText, want)
	}
	if strings.Contains(state.currentUserText, "0001-01-01") {
		t.Fatalf("time source must be persisted CreatedAt, got %q", state.currentUserText)
	}
}
