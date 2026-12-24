package agent

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

type compactMockLLM struct {
	steps   []func(ctx context.Context, req *llm.ChatRequest) (llm.Message, error)
	reqs    []*llm.ChatRequest
	ctxs    []llmcost.Scenario
	anchors []string
}

func (m *compactMockLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	m.reqs = append(m.reqs, req)
	m.anchors = append(m.anchors, llmcost.TurnAnchorFromContext(ctx))
	if sc, ok := llmcost.ScenarioFromContext(ctx); ok {
		m.ctxs = append(m.ctxs, sc)
	}
	idx := len(m.reqs) - 1
	if idx < len(m.steps) {
		return m.steps[idx](ctx, req)
	}
	return llm.Message{}, errors.New("mock: no more responses")
}
func (m *compactMockLLM) Chat(context.Context, *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, errors.New("not implemented")
}
func (m *compactMockLLM) ChatWithRawJSON(context.Context, json.RawMessage) (llm.Message, error) {
	return llm.Message{}, errors.New("not implemented")
}
func (m *compactMockLLM) BuildSystemPrompt(base string, _ []llm.ToolDefinition) string { return base }
func (m *compactMockLLM) ModelName() string                                            { return "mock-flash" }

func okSummary(extra string) string {
	var b strings.Builder
	for _, h := range requiredSummaryHeadings {
		b.WriteString(h + "\n")
		if h == "## Objective" && extra != "" {
			b.WriteString(extra + "\n")
		} else {
			b.WriteString("内容\n")
		}
	}
	return b.String()
}

func setupCompactionEnv(t *testing.T, mock *compactMockLLM) (*Orchestrator, *service.MessageRepo, *service.ConversationCompactionRepo, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "compaction.db")), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ConversationCompaction{}); err != nil {
		t.Fatal(err)
	}
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	compRepo := service.NewConversationCompactionRepo(db, service.NewConversationRuntime())
	reg := tool.NewRegistry()
	reg.Register(tool.NewDatetimeTool())
	o := &Orchestrator{
		flashClient:          mock,
		registry:             reg,
		subMsgRepo:           msgRepo,
		subConvRepo:          service.NewConversationRepo(db, service.NewConversationRuntime()),
		compRepo:             compRepo,
		compactionThreshold:  100,
		compactionKeepTokens: 15000,
		compactionMaxOutput:  32000,
		compactionTimeout:    5 * time.Second,
		compactionLocks:      newCompactionLockSet(),
		compactionSem:        make(chan struct{}, 2),
	}
	return o, msgRepo, compRepo, db
}

func seedCompactionConv(t *testing.T, db *gorm.DB, convID string) {
	t.Helper()
	if err := db.Create(&model.Conversation{ID: convID, UserID: "u1"}).Error; err != nil {
		t.Fatal(err)
	}
}

func seedConvMsg(t *testing.T, repo *service.MessageRepo, convID, id, role, content string, at time.Time) {
	t.Helper()
	if err := repo.Create(context.Background(), &model.Message{
		ID: id, ConversationID: convID, UserID: "u1", Role: role, Content: content, Status: model.MsgStatusNormal, CreatedAt: at,
	}); err != nil {
		t.Fatal(err)
	}
}

func TestExecuteCompaction_AutoWarmPrefixAndBoundary(t *testing.T) {
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("warm")}, nil
		},
	}}
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 1000
	seedCompactionConv(t, db, "c1")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c1", "u1", "user", "旧问题", t0)
	seedConvMsg(t, msgRepo, "c1", "a1", "assistant", "旧回答", t0.Add(time.Second))
	seedConvMsg(t, msgRepo, "c1", "u2", "user", "新问题", t0.Add(2*time.Second))
	seedConvMsg(t, msgRepo, "c1", "a2", "assistant", "新回答", t0.Add(3*time.Second))

	temp := 0.7
	thinking := true
	snap := &compactionSnapshot{
		Client:       mock,
		SystemPrompt: "SYS-PROMPT",
		Messages: []llm.Message{
			{Role: "user", Content: "旧问题", ID: "snap-u1"},
			{Role: "assistant", Content: "旧回答"},
			{Role: "user", Content: "新问题"},
		},
		Tools:       []llm.ToolDefinition{{Name: "bookkeeping"}},
		Temperature: &temp,
		Thinking:    &thinking,
	}
	final := &llm.Message{Role: "assistant", Content: "新回答"}
	row, err := o.executeCompaction(context.Background(), compactionJob{
		userID: "u1", conversationID: "c1", triggerMode: model.CompactionTriggerAuto,
		measuredTokens: 123456, snapshot: snap, finalAssistant: final, useWarm: true,
	})
	if err != nil {
		t.Fatalf("executeCompaction: %v", err)
	}
	if len(mock.reqs) != 1 {
		t.Fatalf("expected 1 summary call, got %d", len(mock.reqs))
	}
	req := mock.reqs[0]
	// 前缀逐字节一致：snapshot.Messages + final assistant + summary instruction
	if len(req.Messages) != len(snap.Messages)+2 {
		t.Fatalf("summary messages len=%d want %d", len(req.Messages), len(snap.Messages)+2)
	}
	for i := range snap.Messages {
		if req.Messages[i].Role != snap.Messages[i].Role || req.Messages[i].Content != snap.Messages[i].Content {
			t.Fatalf("prefix message %d changed: %+v vs %+v", i, req.Messages[i], snap.Messages[i])
		}
	}
	if req.Messages[len(snap.Messages)].Role != "assistant" || req.Messages[len(snap.Messages)].Content != "新回答" {
		t.Fatalf("final assistant not appended: %+v", req.Messages[len(snap.Messages)])
	}
	last := req.Messages[len(req.Messages)-1]
	if last.Role != "user" || !strings.Contains(last.Content, "## Objective") {
		t.Fatalf("summary instruction should be last user message: %+v", last)
	}
	if req.SystemPrompt != "SYS-PROMPT" || len(req.Tools) != 1 || req.Temperature == nil || *req.Temperature != 0.7 || req.Thinking == nil || !*req.Thinking {
		t.Fatalf("snapshot params not preserved: sys=%q tools=%d temp=%v thinking=%v", req.SystemPrompt, len(req.Tools), req.Temperature, req.Thinking)
	}
	if req.MaxTokens == nil || *req.MaxTokens != 32000 {
		t.Fatalf("MaxTokens should be 32000, got %v", req.MaxTokens)
	}
	if len(mock.ctxs) != 1 || mock.ctxs[0].SubCategory != llmcost.SubCompaction || mock.ctxs[0].ConvID != "c1" {
		t.Fatalf("scenario wrong: %+v", mock.ctxs)
	}
	if row.ThroughMsgID != "a2" {
		t.Fatalf("through should be last safe boundary a2, got %s", row.ThroughMsgID)
	}
	if row.KeepFromMsgID == nil || *row.KeepFromMsgID != "u2" {
		t.Fatalf("keep_from should be u2 (latest exchange fits), got %v", row.KeepFromMsgID)
	}
	if row.TokensBefore != 123456 || row.TokensAfter <= 0 || row.Model != "mock-flash" || row.TriggerMode != "auto" {
		t.Fatalf("row fields wrong: %+v", row)
	}
	// stored summary stripped, 7 headings present
	if missing := validateSummaryHeadings(row.Summary); len(missing) != 0 {
		t.Fatalf("stored summary missing headings: %v", missing)
	}
	// DB row exists
	latest, _ := compRepo.LatestByConversation(context.Background(), "c1")
	if latest == nil || latest.ID != row.ID {
		t.Fatalf("compaction row not persisted: %+v", latest)
	}
}

func TestExecuteCompaction_ManualNothingAndSuccess(t *testing.T) {
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("manual")}, nil
		},
	}}
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 20
	seedCompactionConv(t, db, "c2")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	// 只有一个很短的消息 → estimate <= keep → nothing
	seedConvMsg(t, msgRepo, "c2", "u1", "user", "hi", t0)
	if _, err := o.CompactConversationNow("u1", "c2", ManualCompactionOptions{}); !errors.Is(err, ErrNothingToCompact) {
		t.Fatalf("short conv should be nothing_to_compact, got %v", err)
	}
	if len(mock.reqs) != 0 {
		t.Fatalf("nothing_to_compact should not call LLM, calls=%d", len(mock.reqs))
	}
	// 加长内容 + 新轮 → 可压
	long := strings.Repeat("长内容", 100)
	seedConvMsg(t, msgRepo, "c2", "a1", "assistant", long, t0.Add(time.Second))
	seedConvMsg(t, msgRepo, "c2", "u2", "user", "再次提问", t0.Add(2*time.Second))
	seedConvMsg(t, msgRepo, "c2", "a2", "assistant", "简短回答", t0.Add(3*time.Second))
	row, err := o.CompactConversationNow("u1", "c2", ManualCompactionOptions{Mode: "work"})
	if err != nil {
		t.Fatalf("manual compact: %v", err)
	}
	if row.TriggerMode != "manual" || row.ThroughMsgID != "a2" || row.TokensBefore <= 0 || row.TokensAfter <= 0 {
		t.Fatalf("manual row wrong: %+v", row)
	}
	if len(mock.reqs) != 1 {
		t.Fatalf("expected 1 summary call, got %d", len(mock.reqs))
	}
	req := mock.reqs[0]
	if req.SystemPrompt == "" {
		t.Error("manual summary should build system prompt")
	}
	if req.Thinking != nil {
		t.Errorf("manual summary should leave Thinking=nil (inherit provider default, do not disable), got %v", *req.Thinking)
	}
	if req.MaxTokens == nil || *req.MaxTokens != 32000 {
		t.Errorf("manual summary MaxTokens should be 32000, got %v", req.MaxTokens)
	}
	if len(req.Tools) == 0 {
		t.Error("manual summary should include server tools for current mode")
	}
	last := req.Messages[len(req.Messages)-1]
	if last.Role != "user" || !strings.Contains(last.Content, "## Objective") {
		t.Fatalf("manual summary instruction missing: %+v", last)
	}
	// 第二次调用同一状态：through 未前进 → nothing_to_compact（不再调 LLM）
	before := len(mock.reqs)
	if _, err := o.CompactConversationNow("u1", "c2", ManualCompactionOptions{Mode: "work"}); !errors.Is(err, ErrNothingToCompact) {
		t.Fatalf("same state should be nothing_to_compact, got %v", err)
	}
	if len(mock.reqs) != before {
		t.Fatalf("nothing should not call LLM again, calls=%d", len(mock.reqs)-before)
	}
	latest, _ := compRepo.LatestByConversation(context.Background(), "c2")
	if latest == nil || latest.ID != row.ID {
		t.Fatalf("manual row not persisted")
	}
}

func TestCompactConversationNow_LockBusy(t *testing.T) {
	mock := &compactMockLLM{}
	o, _, _, _ := setupCompactionEnv(t, mock)
	if !o.compactionLocks.tryAcquire("c-busy") {
		t.Fatal("acquire failed")
	}
	defer o.compactionLocks.release("c-busy")
	if _, err := o.CompactConversationNow("u1", "c-busy", ManualCompactionOptions{}); !errors.Is(err, ErrCompactionInProgress) {
		t.Fatalf("expected ErrCompactionInProgress, got %v", err)
	}
}

func TestAutoCompactionDebounceAndSkip(t *testing.T) {
	mock := &compactMockLLM{}
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 5
	seedCompactionConv(t, db, "c3")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c3", "u1", "user", "q", t0)
	seedConvMsg(t, msgRepo, "c3", "a1", "assistant", "a", t0.Add(time.Second))
	// 最新 compaction through == last renderable → nothing
	keep := "u1"
	_ = compRepo.Create(context.Background(), &model.ConversationCompaction{
		ID: "cmp-same", ConversationID: "c3", Summary: "s", KeepFromMsgID: &keep, ThroughMsgID: "a1",
		TriggerMode: model.CompactionTriggerAuto, TokensAfter: 50, Model: "m", CreatedAt: t0,
	})
	_, err := o.executeCompaction(context.Background(), compactionJob{userID: "u1", conversationID: "c3", triggerMode: model.CompactionTriggerAuto, measuredTokens: 500, useWarm: true, snapshot: &compactionSnapshot{Client: mock}, finalAssistant: &llm.Message{Role: "assistant", Content: "a"}})
	if !errors.Is(err, ErrNothingToCompact) {
		t.Fatalf("same through should be nothing, got %v", err)
	}
	// through 前进但最新 tokens_after >= threshold → auto skip
	seedConvMsg(t, msgRepo, "c3", "u2", "user", "q2", t0.Add(2*time.Second))
	seedConvMsg(t, msgRepo, "c3", "a2", "assistant", "a2", t0.Add(3*time.Second))
	_ = compRepo.Create(context.Background(), &model.ConversationCompaction{
		ID: "cmp-high", ConversationID: "c3", Summary: "s", ThroughMsgID: "a1",
		TriggerMode: model.CompactionTriggerAuto, TokensAfter: 500, Model: "m", CreatedAt: t0.Add(time.Minute),
	})
	_, err = o.executeCompaction(context.Background(), compactionJob{userID: "u1", conversationID: "c3", triggerMode: model.CompactionTriggerAuto, measuredTokens: 500, useWarm: true, snapshot: &compactionSnapshot{Client: mock}, finalAssistant: &llm.Message{Role: "assistant", Content: "a2"}})
	if !errors.Is(err, ErrAutoCompactionSkip) {
		t.Fatalf("tokens_after>=threshold should skip auto, got %v", err)
	}
	if len(mock.reqs) != 0 {
		t.Fatalf("debounced/skipped should not call LLM, calls=%d", len(mock.reqs))
	}
	// 手动仍可压（tokens_after 高不阻止手动）
	mock.steps = []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("x")}, nil
		},
	}
	if _, err := o.CompactConversationNow("u1", "c3", ManualCompactionOptions{}); err != nil {
		t.Fatalf("manual should still work despite tokens_after>=threshold: %v", err)
	}
}

func TestCompactSummary_NudgeOnceAndValidation(t *testing.T) {
	// 第一次缺 heading → nudge 一次 → 第二次合法成功
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: "## Objective\n只有一段"}, nil
		},
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: "```markdown\n" + okSummary("fixed") + "\n```"}, nil
		},
	}}
	o, msgRepo, _, db := setupCompactionEnv(t, mock)
	seedCompactionConv(t, db, "c4")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c4", "u1", "user", "q", t0)
	seedConvMsg(t, msgRepo, "c4", "a1", "assistant", "a", t0.Add(time.Second))
	snap := &compactionSnapshot{Client: mock, SystemPrompt: "SYS", Messages: []llm.Message{{Role: "user", Content: "q"}}}
	row, err := o.executeCompaction(context.Background(), compactionJob{userID: "u1", conversationID: "c4", triggerMode: model.CompactionTriggerAuto, measuredTokens: 500, snapshot: snap, finalAssistant: &llm.Message{Role: "assistant", Content: "a"}, useWarm: true})
	if err != nil {
		t.Fatalf("nudge should recover: %v", err)
	}
	if len(mock.reqs) != 2 {
		t.Fatalf("expected 2 calls (initial + nudge), got %d", len(mock.reqs))
	}
	// nudge 请求保留原前缀 + assistant + user nudge
	if len(mock.reqs[1].Messages) < len(mock.reqs[0].Messages)+2 {
		t.Fatalf("nudge should append assistant+user: %d vs %d", len(mock.reqs[1].Messages), len(mock.reqs[0].Messages))
	}
	for i := range mock.reqs[0].Messages {
		if mock.reqs[1].Messages[i].Content != mock.reqs[0].Messages[i].Content {
			t.Fatalf("nudge changed prefix at %d", i)
		}
	}
	if !strings.HasPrefix(row.Summary, "## Objective") || strings.Contains(row.Summary, "```") {
		t.Fatalf("stored summary should be stripped: %q", row.Summary[:40])
	}

	// 两次都缺 heading → 失败不落行
	mock2 := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) { return llm.Message{Content: "bad"}, nil },
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: "still bad"}, nil
		},
	}}
	o2, msgRepo2, compRepo2, db2 := setupCompactionEnv(t, mock2)
	seedCompactionConv(t, db2, "c5")
	seedConvMsg(t, msgRepo2, "c5", "u1", "user", "q", t0)
	seedConvMsg(t, msgRepo2, "c5", "a1", "assistant", "a", t0.Add(time.Second))
	_, err = o2.executeCompaction(context.Background(), compactionJob{userID: "u1", conversationID: "c5", triggerMode: model.CompactionTriggerAuto, measuredTokens: 500, useWarm: true, snapshot: &compactionSnapshot{Client: mock2}, finalAssistant: &llm.Message{Content: "a"}})
	if err == nil {
		t.Fatal("invalid summary after nudge must fail")
	}
	if latest, _ := compRepo2.LatestByConversation(context.Background(), "c5"); latest != nil {
		t.Fatalf("failed summary must not write row: %+v", latest)
	}
	if len(mock2.reqs) != 2 {
		t.Fatalf("nudge must happen exactly once, calls=%d", len(mock2.reqs))
	}

	// finish_reason=length 判失败（即使 heading 齐全）且直接失败不 nudge（对齐 opencode）→ 不落行
	lengthResp := func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		rj := `{"choices":[{"finish_reason":"length"}]}`
		return llm.Message{Content: okSummary("cut"), ResponseJSON: &rj}, nil
	}
	mock3 := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){lengthResp}}
	o3, msgRepo3, compRepo3, db3 := setupCompactionEnv(t, mock3)
	seedCompactionConv(t, db3, "c6")
	seedConvMsg(t, msgRepo3, "c6", "u1", "user", "q", t0)
	seedConvMsg(t, msgRepo3, "c6", "a1", "assistant", "a", t0.Add(time.Second))
	if _, err := o3.executeCompaction(context.Background(), compactionJob{userID: "u1", conversationID: "c6", triggerMode: model.CompactionTriggerAuto, measuredTokens: 500, useWarm: true, snapshot: &compactionSnapshot{Client: mock3}, finalAssistant: &llm.Message{Content: "a"}}); err == nil {
		t.Fatal("finish_reason=length must fail")
	}
	if len(mock3.reqs) != 1 {
		t.Fatalf("finish_reason=length must fail without nudge, calls=%d", len(mock3.reqs))
	}
	if latest, _ := compRepo3.LatestByConversation(context.Background(), "c6"); latest != nil {
		t.Fatalf("length-truncated summary must not write row: %+v", latest)
	}

	// tool_calls 输出判失败
	toolResp := func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		return llm.Message{Content: okSummary("x"), ToolCalls: []llm.ToolCall{{ID: "1", Function: llm.ToolCallFunction{Name: "x"}}}}, nil
	}
	if err := validateCompactionSummaryResponse(&llm.Message{Content: okSummary("x"), ToolCalls: []llm.ToolCall{{ID: "1"}}}); err == nil {
		t.Fatal("tool_calls must be invalid")
	}
	if err := validateCompactionSummaryResponse(mustResp(t, toolResp)); err == nil {
		t.Fatal("tool_calls response must be invalid")
	}
	if err := validateCompactionSummaryResponse(&llm.Message{Content: "   "}); err == nil {
		t.Fatal("empty content must be invalid")
	}
}

func mustResp(t *testing.T, fn func(context.Context, *llm.ChatRequest) (llm.Message, error)) *llm.Message {
	t.Helper()
	m, err := fn(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	return &m
}

func TestCompactionSummary_TruncatesAt32000(t *testing.T) {
	long := okSummary(strings.Repeat("长", 40000))
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) { return llm.Message{Content: long}, nil },
	}}
	o, msgRepo, _, db := setupCompactionEnv(t, mock)
	seedCompactionConv(t, db, "c-long")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-long", "u1", "user", "q", t0)
	seedConvMsg(t, msgRepo, "c-long", "a1", "assistant", "a", t0.Add(time.Second))
	row, err := o.executeCompaction(context.Background(), compactionJob{userID: "u1", conversationID: "c-long", triggerMode: model.CompactionTriggerAuto, measuredTokens: 500, useWarm: true, snapshot: &compactionSnapshot{Client: mock}, finalAssistant: &llm.Message{Content: "a"}})
	if err != nil {
		t.Fatalf("execute: %v", err)
	}
	if utf8.RuneCountInString(row.Summary) != compactionSummaryMaxRunes {
		t.Fatalf("summary should be truncated to %d runes, got %d", compactionSummaryMaxRunes, utf8.RuneCountInString(row.Summary))
	}
}

func TestExecuteCompaction_OverflowBeforeCurrentTurn(t *testing.T) {
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("ovf")}, nil
		},
	}}
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 5
	seedCompactionConv(t, db, "c-ovf")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-ovf", "u1", "user", "旧问题", t0)
	seedConvMsg(t, msgRepo, "c-ovf", "a1", "assistant", "旧回答", t0.Add(time.Second))
	seedConvMsg(t, msgRepo, "c-ovf", "u2", "user", "当前轮用户消息不应进摘要", t0.Add(2*time.Second))
	row, err := o.executeCompaction(context.Background(), compactionJob{
		userID: "u1", conversationID: "c-ovf", triggerMode: model.CompactionTriggerAuto,
		beforeMsgID: "u2", isOverflow: true, measuredTokens: 999,
		systemPrompt: "SYS-OVF", client: mock,
	})
	if err != nil {
		t.Fatalf("overflow compaction: %v", err)
	}
	if row.ThroughMsgID != "a1" {
		t.Fatalf("overflow through must stop before current user (a1), got %s", row.ThroughMsgID)
	}
	if row.KeepFromMsgID != nil {
		t.Fatalf("with keep=5 latest pre-turn exchange only? expected maybe tail; got %v", row.KeepFromMsgID)
	}
	// 摘要输入不应包含当前轮 user 内容
	for _, m := range mock.reqs[0].Messages {
		if strings.Contains(m.Content, "当前轮用户消息不应进摘要") {
			t.Fatalf("current turn leaked into overflow summary input: %+v", m)
		}
	}
	// 写的是 auto 行
	latest, _ := compRepo.LatestByConversation(context.Background(), "c-ovf")
	if latest == nil || latest.ThroughMsgID != "a1" || latest.TriggerMode != "auto" {
		t.Fatalf("overflow row wrong: %+v", latest)
	}
}

func TestSafeBoundaryIndex(t *testing.T) {
	tc := `[{"id":"call_1","function":{"name":"f","arguments":"{}"}}]`
	msgs := []model.Message{
		{ID: "u1", Role: "user"},
		{ID: "a1", Role: "assistant", Content: "ok"},
		{ID: "atc", Role: "assistant", ToolCallsJSON: &tc},
		{ID: "t1", Role: "tool"},
	}
	if got := safeBoundaryIndex(msgs); got != 1 {
		t.Fatalf("boundary should fall back to a1, got %d", got)
	}
	if got := safeBoundaryIndex(msgs[:1]); got != 0 {
		t.Fatalf("user is safe boundary, got %d", got)
	}
	if got := safeBoundaryIndex(msgs[2:]); got != -1 {
		t.Fatalf("no safe boundary expected, got %d", got)
	}
}

func TestDegradeSummaryRequest(t *testing.T) {
	req := &llm.ChatRequest{
		SystemPrompt: "SYS",
		Tools:        []llm.ToolDefinition{{Name: "web"}},
		Messages: []llm.Message{
			{Role: "user", Content: "old q " + strings.Repeat("o", 5000)},
			{Role: "assistant", Content: "old a"},
			{Role: "tool", Content: "old tool " + strings.Repeat("t", 6000)},
			{Role: "user", Content: "new q"},
			{Role: "assistant", Content: "new a"},
			{Role: "tool", Content: "new tool " + strings.Repeat("n", 6000)},
			{Role: "user", Content: "SUMMARY INSTRUCTION"},
		},
	}
	r85 := degradeSummaryRequest(req, 0.85)
	if len(r85.Tools) != 1 {
		t.Error("0.85 should keep tools")
	}
	if !strings.HasSuffix(r85.Messages[len(r85.Messages)-1].Content, "SUMMARY INSTRUCTION") {
		t.Error("summary instruction must be last and kept")
	}
	if !strings.Contains(r85.Messages[2].Content, "truncated") {
		t.Errorf("old tool output should be head-tail truncated: %.80s", r85.Messages[2].Content)
	}
	if r85.Messages[5].Content != req.Messages[5].Content {
		t.Error("latest exchange tool result should be unchanged at 0.85")
	}
	r70 := degradeSummaryRequest(req, 0.70)
	if len(r70.Tools) != 0 {
		t.Error("0.70 should drop tools")
	}
	if !strings.Contains(r70.Messages[0].Content, "truncated") {
		t.Error("0.70 should truncate old user input")
	}
	r50 := degradeSummaryRequest(req, 0.50)
	for i := 0; i < len(r50.Messages)-1; i++ {
		if r50.Messages[i].Role == "tool" && r50.Messages[i].Content != "[old tool result omitted]" && r50.Messages[i].Content != req.Messages[5].Content {
			t.Errorf("0.50 should omit old tool results, got %.60s", r50.Messages[i].Content)
		}
	}
	r35 := degradeSummaryRequest(req, 0.35)
	for i, m := range r35.Messages {
		if i < len(r35.Messages)-1 && m.Role == "tool" {
			t.Errorf("0.35 should drop tool messages, got %+v", m)
		}
	}
	// 最新 exchange + 指令始终保留
	if r35.Messages[len(r35.Messages)-1].Content != "SUMMARY INSTRUCTION" {
		t.Error("instruction lost at 0.35")
	}
	foundNewQ, foundNewA := false, false
	for _, m := range r35.Messages[:len(r35.Messages)-1] {
		if m.Content == "new q" {
			foundNewQ = true
		}
		if m.Content == "new a" {
			foundNewA = true
		}
	}
	if !foundNewQ || !foundNewA {
		t.Errorf("latest exchange lost at 0.35: %+v", r35.Messages)
	}
	if len(r50.Messages) == 0 || r50.Messages[0].Content != "new q" {
		t.Errorf("0.50 should omit old exchange, got %+v", r50.Messages)
	}
	if len(r35.Messages) != 3 || r35.Messages[0].Content != "new q" || r35.Messages[1].Content != "new a" {
		t.Errorf("0.35 should keep only latest exchange + instruction, got %+v", r35.Messages)
	}
	// 单消息请求也不 panic
	single := &llm.ChatRequest{Messages: []llm.Message{{Role: "user", Content: "only"}}}
	if got := degradeSummaryRequest(single, 0.35); len(got.Messages) != 1 {
		t.Fatalf("single message degrade should keep it: %+v", got.Messages)
	}
}

func TestCompactionSummary_OverflowDegradeLadder(t *testing.T) {
	overflowErr := func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		return llm.Message{}, &llm.StatusError{Code: 400, Body: `{"error":{"message":"maximum context length exceeded"}}`}
	}
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		overflowErr, overflowErr, overflowErr,
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("degraded")}, nil
		},
	}}
	o, msgRepo, _, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 5
	seedCompactionConv(t, db, "c-degrade")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-degrade", "u1", "user", "旧问题 "+strings.Repeat("x", 4000), t0)
	seedConvMsg(t, msgRepo, "c-degrade", "t1", "tool", `{"ok":1}`, t0.Add(time.Second))
	seedConvMsg(t, msgRepo, "c-degrade", "a1", "assistant", "旧回答", t0.Add(2*time.Second))
	row, err := o.executeCompaction(context.Background(), compactionJob{
		userID: "u1", conversationID: "c-degrade", triggerMode: model.CompactionTriggerManual,
		systemPrompt: "SYS", client: mock,
		tools: []llm.ToolDefinition{{Name: "web"}},
	})
	if err != nil {
		t.Fatalf("degrade ladder should eventually succeed: %v", err)
	}
	if len(mock.reqs) != 4 {
		t.Fatalf("expected initial + 3 degraded attempts, got %d", len(mock.reqs))
	}
	if len(mock.reqs[0].Tools) == 0 || len(mock.reqs[1].Tools) == 0 {
		t.Error("0.85 attempt should keep tools")
	}
	// 0.70 attempt (index 2) must drop tools
	if len(mock.reqs[2].Tools) != 0 {
		t.Errorf("0.70 degraded attempt should drop tools, got %d", len(mock.reqs[2].Tools))
	}
	if row.Model != "mock-flash" || row.ThroughMsgID != "a1" {
		t.Fatalf("row wrong after degrade: %+v", row)
	}

	// 全部失败：初始 + 4 级 = 5 次，不落行
	mockAll := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		overflowErr, overflowErr, overflowErr, overflowErr, overflowErr,
	}}
	o2, msgRepo2, compRepo2, db2 := setupCompactionEnv(t, mockAll)
	o2.compactionKeepTokens = 5
	seedCompactionConv(t, db2, "c-allfail")
	seedConvMsg(t, msgRepo2, "c-allfail", "u1", "user", "question content 1234567890", t0)
	seedConvMsg(t, msgRepo2, "c-allfail", "a1", "assistant", "answer content 1234567890", t0.Add(time.Second))
	if _, err := o2.executeCompaction(context.Background(), compactionJob{userID: "u1", conversationID: "c-allfail", triggerMode: model.CompactionTriggerManual, systemPrompt: "SYS", client: mockAll, tools: []llm.ToolDefinition{{Name: "web"}}}); err == nil {
		t.Fatal("all-overflow must fail")
	} else {
		t.Logf("allfail err=%v", err)
	}
	if len(mockAll.reqs) != 5 {
		t.Fatalf("expected 5 attempts (initial + 4 degrade), got %d", len(mockAll.reqs))
	}
	if latest, _ := compRepo2.LatestByConversation(context.Background(), "c-allfail"); latest != nil {
		t.Fatalf("failed overflow compaction must not write row: %+v", latest)
	}
}

func TestTriggerAutoCompaction_WorkerThreshold(t *testing.T) {
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("worker")}, nil
		},
	}}
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionThreshold = 100000 // 主阈值很高
	o.subAgentCompactionThreshold = 1000
	o.compactionKeepTokens = 5
	seedCompactionConv(t, db, "c-worker")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-worker", "u1", "user", "q", t0)
	seedConvMsg(t, msgRepo, "c-worker", "a1", "assistant", "a", t0.Add(time.Second))
	snap := &compactionSnapshot{
		Client: mock, SystemPrompt: "SYS", Messages: []llm.Message{{Role: "user", Content: "q"}},
	}
	final := &llm.Message{Role: "assistant", Content: "a"}

	// 低于 worker 阈值不触发（即使高于主阈值的一半也无用）
	o.triggerAutoCompactionWithThreshold("u1", "c-worker", 999, snap, final, "a1", o.workerCompactionThreshold())
	o.waitCompactions()
	if len(mock.reqs) != 0 {
		t.Fatal("below worker threshold should not call LLM")
	}
	// 高于 worker 阈值但低于主阈值 → 触发
	o.triggerAutoCompactionWithThreshold("u1", "c-worker", 1500, snap, final, "a1", o.workerCompactionThreshold())
	o.waitCompactions()
	if len(mock.reqs) != 1 {
		t.Fatalf("expected 1 worker auto compaction call, got %d", len(mock.reqs))
	}
	latest, _ := compRepo.LatestByConversation(context.Background(), "c-worker")
	if latest == nil || latest.TriggerMode != "auto" || latest.ThroughMsgID != "a1" || latest.TokensBefore != 1500 {
		t.Fatalf("worker auto row wrong: %+v", latest)
	}
	// 主自动压缩关闭 → worker 阈值回退 0，不触发
	o.compactionThreshold = 0
	if got := o.workerCompactionThreshold(); got != 0 {
		t.Fatalf("worker threshold should be 0 when main auto compaction disabled, got %d", got)
	}
}

func TestMaybeCompactWorkerResumeHistory_SkipCooldownAndLock(t *testing.T) {
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("resume")}, nil
		},
	}}
	o, _, _, db := setupCompactionEnv(t, mock)
	seedCompactionConv(t, db, "c-resume")
	o.compactionThreshold = 100000
	o.subAgentCompactionThreshold = 1
	o.initCompactionRuntime()
	loaded := HistoryLoadResult{Messages: []llm.Message{{Role: "user", Content: "旧历史"}}}
	tools := []llm.ToolDefinition{{Name: "web"}}

	// 冷却中：跳过
	o.markAutoCompactionFailed("c-resume")
	got := o.maybeCompactWorkerResumeHistory(context.Background(), "u1", "c-resume", "SYS", tools, loaded)
	if len(mock.reqs) != 0 || len(got.Messages) != len(loaded.Messages) {
		t.Fatalf("cooldown should skip compaction: reqs=%d msgs=%d", len(mock.reqs), len(got.Messages))
	}
	// 锁忙：短 ctx 下放弃等待，跳过
	o.clearAutoCompactionFailure("c-resume")
	if !o.compactionLocks.tryAcquire("c-resume") {
		t.Fatal("acquire lock")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	got = o.maybeCompactWorkerResumeHistory(ctx, "u1", "c-resume", "SYS", tools, loaded)
	o.compactionLocks.release("c-resume")
	if len(mock.reqs) != 0 || len(got.Messages) != len(loaded.Messages) {
		t.Fatalf("lock busy should skip compaction: reqs=%d msgs=%d", len(mock.reqs), len(got.Messages))
	}
}

func TestMaybeCompactWorkerResumeHistory_WaitsForLockAndCompacts(t *testing.T) {
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("resume-after-lock")}, nil
		},
	}}
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	seedCompactionConv(t, db, "c-resume-wait")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-resume-wait", "u1", "user", "旧问题", t0)
	seedConvMsg(t, msgRepo, "c-resume-wait", "a1", "assistant", "旧回答", t0.Add(time.Second))
	o.compactionThreshold = 100000
	o.subAgentCompactionThreshold = 1
	o.compactionKeepTokens = 5
	o.initCompactionRuntime()

	// 后台压缩持锁 30ms 后释放；续跑应等待并拿到锁后完成同步压缩
	if !o.compactionLocks.tryAcquire("c-resume-wait") {
		t.Fatal("acquire lock")
	}
	go func() {
		time.Sleep(30 * time.Millisecond)
		o.compactionLocks.release("c-resume-wait")
	}()

	loaded, err := o.LoadHistory(context.Background(), HistoryLoadInput{ConvID: "c-resume-wait"})
	if err != nil || len(loaded.Messages) == 0 {
		t.Fatalf("seed history: %v msgs=%d", err, len(loaded.Messages))
	}
	got := o.maybeCompactWorkerResumeHistory(context.Background(), "u1", "c-resume-wait", "SYS", []llm.ToolDefinition{{Name: "web"}}, loaded)
	if len(mock.reqs) != 1 {
		t.Fatalf("等锁释放后应发起 1 次压缩摘要请求, got %d", len(mock.reqs))
	}
	comp, err := compRepo.LatestByConversation(context.Background(), "c-resume-wait")
	if err != nil || comp == nil || comp.TriggerMode != model.CompactionTriggerAuto || comp.ThroughMsgID != "a1" {
		t.Fatalf("应落 auto compaction 行: comp=%+v err=%v", comp, err)
	}
	if len(got.Messages) == 0 || !strings.HasPrefix(got.Messages[0].Content, checkpointOpenTag) {
		t.Fatalf("压缩后应重载出 checkpoint: %+v", got.Messages)
	}
}

func TestTriggerAutoCompaction_ThresholdDisabledAndLock(t *testing.T) {
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("auto")}, nil
		},
	}}
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionThreshold = 1000
	o.compactionKeepTokens = 5
	seedCompactionConv(t, db, "c-auto")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-auto", "u1", "user", "q", t0)
	seedConvMsg(t, msgRepo, "c-auto", "a1", "assistant", "a", t0.Add(time.Second))
	temp := 0.7
	thinking := true
	snap := &compactionSnapshot{
		Client: mock, SystemPrompt: "SYS", Messages: []llm.Message{{Role: "user", Content: "q"}},
		Tools: []llm.ToolDefinition{{Name: "web"}}, Temperature: &temp, Thinking: &thinking,
	}
	final := &llm.Message{Role: "assistant", Content: "a"}

	// 低于阈值不触发
	o.triggerAutoCompactionIfNeeded("u1", "c-auto", 999, snap, final, "a1")
	if len(mock.reqs) != 0 {
		t.Fatal("below threshold should not call LLM")
	}
	// 后台任务关闭不触发
	o.compactionDisabled = true
	o.triggerAutoCompactionIfNeeded("u1", "c-auto", 5000, snap, final, "a1")
	if len(mock.reqs) != 0 {
		t.Fatal("disabled background tasks should not auto compact")
	}
	o.compactionDisabled = false
	// 单飞锁被占：跳过
	if !o.compactionLocks.tryAcquire("c-auto") {
		t.Fatal("lock")
	}
	o.triggerAutoCompactionIfNeeded("u1", "c-auto", 5000, snap, final, "a1")
	if len(mock.reqs) != 0 {
		t.Fatal("lock busy should skip auto")
	}
	o.compactionLocks.release("c-auto")
	// 正常触发（后台 goroutine；waitCompactions 等它跑完）
	o.triggerAutoCompactionIfNeeded("u1", "c-auto", 5000, snap, final, "a1")
	o.waitCompactions()
	if len(mock.reqs) != 1 {
		t.Fatalf("expected 1 auto summary call, got %d", len(mock.reqs))
	}
	// 生产自动路径必须走 warm 快照（SystemPrompt/Tools/温度/thinking 原样复用，而不是空重建）
	if mock.reqs[0].SystemPrompt != "SYS" || len(mock.reqs[0].Tools) != 1 || mock.reqs[0].Temperature == nil || *mock.reqs[0].Temperature != 0.7 || mock.reqs[0].Thinking == nil || !*mock.reqs[0].Thinking {
		t.Fatalf("auto summary request should reuse warm snapshot: sys=%q tools=%d temp=%v thinking=%v", mock.reqs[0].SystemPrompt, len(mock.reqs[0].Tools), mock.reqs[0].Temperature, mock.reqs[0].Thinking)
	}
	if len(mock.reqs[0].Messages) != 3 || mock.reqs[0].Messages[0].Content != "q" || mock.reqs[0].Messages[1].Content != "a" {
		t.Fatalf("warm prefix not preserved: %+v", mock.reqs[0].Messages)
	}
	latest, _ := compRepo.LatestByConversation(context.Background(), "c-auto")
	if latest == nil || latest.TriggerMode != "auto" || latest.ThroughMsgID != "a1" || latest.TokensBefore != 5000 {
		t.Fatalf("auto row wrong: %+v", latest)
	}
	if latest.KeepFromMsgID != nil {
		t.Fatalf("keep=5 with short latest? expected tail maybe; got %v", latest.KeepFromMsgID)
	}
}

func TestRecoverMainOverflow(t *testing.T) {
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("ovf")}, nil
		},
	}}
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 5
	seedCompactionConv(t, db, "c-rec")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-rec", "old-u", "user", "旧问题", t0)
	seedConvMsg(t, msgRepo, "c-rec", "old-a", "assistant", "旧回答", t0.Add(time.Second))
	seedConvMsg(t, msgRepo, "c-rec", "cur-u", "user", "当前问题", t0.Add(2*time.Second)) // 已落库

	state := &reactState{
		msgs: []llm.Message{
			{Role: "user", Content: "旧问题"},
			{Role: "assistant", Content: "旧回答"},
			{Role: "user", Content: "CURRENT-TURN-XML"},
			{Role: "assistant", Content: "当前轮已做的工具调用"},
		},
		userMsgID:        "cur-u",
		turnStartIdx:     2,
		lastMainSnapshot: &compactionSnapshot{Client: mock, Tools: []llm.ToolDefinition{{Name: "web"}}},
	}
	req := &RunRequest{UserID: "u1", ConversationID: "c-rec", Mode: "work"}
	if ok, _ := o.recoverMainOverflow(context.Background(), req, state, "SYS", mock); !ok {
		t.Fatal("recoverMainOverflow should succeed")
	}
	if len(state.msgs) != 3 || state.turnStartIdx != 1 {
		t.Fatalf("state msgs rebuilt wrong: len=%d idx=%d", len(state.msgs), state.turnStartIdx)
	}
	if !strings.HasPrefix(state.msgs[0].Content, checkpointOpenTag) || !strings.Contains(state.msgs[0].Content, "ovf") {
		t.Fatalf("checkpoint missing summary: %.120s", state.msgs[0].Content)
	}
	if state.msgs[1].Content != "CURRENT-TURN-XML" || state.msgs[2].Content != "当前轮已做的工具调用" {
		t.Fatalf("current turn not preserved: %+v", state.msgs[1:])
	}
	latest, _ := compRepo.LatestByConversation(context.Background(), "c-rec")
	if latest == nil || latest.ThroughMsgID != "old-a" || latest.TriggerMode != "auto" {
		t.Fatalf("overflow compaction row wrong: %+v", latest)
	}
	// 只重试一次
	if ok, _ := o.recoverMainOverflow(context.Background(), req, state, "SYS", mock); ok {
		t.Fatal("second recover must be refused")
	}
}

func TestExecuteCompaction_SecondCompactionUpdateAndCandidates(t *testing.T) {
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("v1")}, nil
		},
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("v2")}, nil
		},
	}}
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 50
	seedCompactionConv(t, db, "c-twice")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-twice", "u1", "user", "第一问 "+strings.Repeat("旧", 80), t0)
	seedConvMsg(t, msgRepo, "c-twice", "a1", "assistant", "第一答", t0.Add(time.Second))
	seedConvMsg(t, msgRepo, "c-twice", "u2", "user", "第二问", t0.Add(2*time.Second))
	seedConvMsg(t, msgRepo, "c-twice", "a2", "assistant", "第二答", t0.Add(3*time.Second))
	first, err := o.CompactConversationNow("u1", "c-twice", ManualCompactionOptions{Mode: "work"})
	if err != nil {
		t.Fatalf("first compact: %v", err)
	}
	// 新增一轮后再次压缩：输入含旧 checkpoint + 新消息；prompt 用更新版（合并更新）
	seedConvMsg(t, msgRepo, "c-twice", "u3", "user", "第三问", t0.Add(4*time.Second))
	seedConvMsg(t, msgRepo, "c-twice", "a3", "assistant", "第三答", t0.Add(5*time.Second))
	second, err := o.CompactConversationNow("u1", "c-twice", ManualCompactionOptions{Mode: "work"})
	if err != nil {
		t.Fatalf("second compact: %v", err)
	}
	if second.ID == first.ID || second.ThroughMsgID != "a3" || second.TriggerMode != "manual" {
		t.Fatalf("second row wrong: %+v", second)
	}
	// 旧行保留
	recent, _ := compRepo.ListRecentByConversation(context.Background(), "c-twice", 5)
	if len(recent) != 2 {
		t.Fatalf("old compaction row should be kept (2 rows), got %d", len(recent))
	}
	// 第二次摘要输入首条是旧 checkpoint（含 v1），且最后指令是更新版（合并更新）
	req2 := mock.reqs[1]
	if !strings.HasPrefix(req2.Messages[0].Content, checkpointOpenTag) || !strings.Contains(req2.Messages[0].Content, "v1") {
		t.Fatalf("second input should include old checkpoint summary: %.120s", req2.Messages[0].Content)
	}
	last := req2.Messages[len(req2.Messages)-1]
	if last.Role != "user" || !strings.Contains(last.Content, "合并更新") {
		t.Fatalf("second summary prompt should be update variant: %.120s", last.Content)
	}
	// 新 keep_from 必须是候选内原始 user id（或 NULL）
	if second.KeepFromMsgID != nil {
		valid := false
		for _, id := range []string{"u3", "u2", "u1"} {
			if *second.KeepFromMsgID == id {
				valid = true
			}
		}
		if !valid {
			t.Fatalf("new keep_from not in candidates: %s", *second.KeepFromMsgID)
		}
	}
}

func TestRunSubAgent_CompletedSkipsWorkerCompaction(t *testing.T) {
	convRepo, msgRepo, db, cleanup := setupSubAgentRepos(t)
	defer cleanup()
	ctx := context.Background()
	if err := convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"}); err != nil {
		t.Fatal(err)
	}
	compRepo := service.NewConversationCompactionRepo(db, service.NewConversationRuntime())
	mock := &syncMockLLM{responses: []llm.Message{
		{Content: `<worker_result><summary>完成了</summary></worker_result>`, Usage: &llm.Usage{PromptTokens: 90000, CompletionTokens: 20000}},
	}}
	orch := newSubAgentOrchestrator(mock, convRepo, msgRepo)
	orch.compRepo = compRepo
	orch.compactionThreshold = 100
	orch.subAgentCompactionThreshold = 100
	orch.compactionKeepTokens = 5
	orch.compactionMaxOutput = 32000
	orch.compactionTimeout = 5 * time.Second
	orch.compactionLocks = newCompactionLockSet()
	orch.compactionSem = make(chan struct{}, 2)

	res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{
		ParentConvID: "main-1", Description: "整理记录", Objective: "整理", Tools: []string{"retrieval"},
	})
	if !res.Success {
		t.Fatalf("worker run failed: %+v", res)
	}
	orch.waitCompactions()
	if len(mock.reqs) != 1 {
		t.Fatalf("worker completion must not issue compaction summary request, calls=%d", len(mock.reqs))
	}
	if mock.reqs[0].Thinking == nil || !*mock.reqs[0].Thinking || mock.reqs[0].Effort != "low" {
		t.Fatalf("worker request should carry default low thinking: thinking=%v effort=%q", mock.reqs[0].Thinking, mock.reqs[0].Effort)
	}
	var n int64
	db.Model(&model.ConversationCompaction{}).Count(&n)
	if n != 0 {
		t.Fatalf("completed worker must not write compaction row, got %d", n)
	}
	latest, err := compRepo.LatestByConversation(ctx, res.ConvID)
	if err != nil || latest != nil {
		t.Fatalf("completed worker should have no compaction row: latest=%+v err=%v", latest, err)
	}
}

func TestCompactionSnapshotAndSummaryRequest_EffortPassthrough(t *testing.T) {
	mock := &compactMockLLM{}
	enabled := true
	req := &llm.ChatRequest{
		SystemPrompt: "SYS",
		Messages:     []llm.Message{{Role: "user", Content: "u"}},
		Thinking:     &enabled,
		Effort:       "low",
	}
	snap := newCompactionSnapshot(mock, req)
	if snap == nil || snap.Effort != "low" || snap.Thinking == nil || !*snap.Thinking {
		t.Fatalf("snapshot should keep thinking/effort: %+v", snap)
	}
	if newCompactionSnapshot(nil, req) != nil || newCompactionSnapshot(mock, nil) != nil {
		t.Fatal("nil client/request should return nil snapshot")
	}

	o := &Orchestrator{}
	warmReq, client, err := o.buildCompactionSummaryRequest(compactionJob{
		userID: "u1", snapshot: snap, finalAssistant: &llm.Message{Role: "assistant", Content: "a"}, useWarm: true,
	}, false, "INSTR", nil)
	if err != nil {
		t.Fatalf("warm build: %v", err)
	}
	if client != mock || warmReq.Effort != "low" || warmReq.Thinking == nil || !*warmReq.Thinking {
		t.Fatalf("warm request should restore snapshot thinking/effort: client=%v req=%+v", client, warmReq)
	}

	jobReq, client, err := o.buildCompactionSummaryRequest(compactionJob{
		userID: "u1", systemPrompt: "SYS2", client: mock, thinking: &enabled, effort: "high",
	}, false, "INSTR", []llm.Message{{Role: "user", Content: "u"}})
	if err != nil {
		t.Fatalf("non-warm build: %v", err)
	}
	if client != mock || jobReq.Effort != "high" || jobReq.Thinking == nil || !*jobReq.Thinking {
		t.Fatalf("non-warm request should use job thinking/effort: client=%v req=%+v", client, jobReq)
	}

	mainReq, _, err := o.buildCompactionSummaryRequest(compactionJob{
		userID: "u1", systemPrompt: "SYS3", client: mock,
	}, false, "INSTR", []llm.Message{{Role: "user", Content: "u"}})
	if err != nil {
		t.Fatalf("main build: %v", err)
	}
	if mainReq.Thinking != nil || mainReq.Effort != "" {
		t.Fatalf("main compaction request must not set thinking/effort: %+v", mainReq)
	}
}

func TestRunSubAgent_FailedOrTimeoutDoesNotTriggerCompaction(t *testing.T) {
	t.Run("failed", func(t *testing.T) {
		convRepo, msgRepo, db, cleanup := setupSubAgentRepos(t)
		defer cleanup()
		ctx := context.Background()
		convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"})
		compRepo := service.NewConversationCompactionRepo(db, service.NewConversationRuntime())
		mock := &syncMockLLM{} // 无响应 → ChatSync 返回错误 → worker failed
		orch := newSubAgentOrchestrator(mock, convRepo, msgRepo)
		orch.compRepo = compRepo
		orch.compactionThreshold = 1
		orch.compactionLocks = newCompactionLockSet()
		orch.compactionSem = make(chan struct{}, 2)
		orch.compactionTimeout = time.Second
		res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{ParentConvID: "main-1", Description: "失败任务", Objective: "x", Tools: []string{"retrieval"}})
		if res.Success {
			t.Fatal("expected worker failure")
		}
		orch.waitCompactions()
		if len(mock.reqs) != 1 {
			t.Fatalf("failed worker should not issue summary request, calls=%d", len(mock.reqs))
		}
		var n int64
		db.Model(&model.ConversationCompaction{}).Count(&n)
		if n != 0 {
			t.Fatalf("failed worker must not write compaction row, got %d", n)
		}
	})
	t.Run("timeout", func(t *testing.T) {
		convRepo, msgRepo, db, cleanup := setupSubAgentRepos(t)
		defer cleanup()
		ctx := context.Background()
		convRepo.Create(ctx, &model.Conversation{ID: "main-1", UserID: "u1"})
		compRepo := service.NewConversationCompactionRepo(db, service.NewConversationRuntime())
		orch := newSubAgentOrchestrator(&blockingLLM{}, convRepo, msgRepo)
		orch.subAgentTimeout = 50 * time.Millisecond
		orch.compRepo = compRepo
		orch.compactionThreshold = 1
		orch.compactionLocks = newCompactionLockSet()
		orch.compactionSem = make(chan struct{}, 2)
		orch.compactionTimeout = time.Second
		res := orch.RunSubAgent(ctx, &tool.SubAgentRunOptions{ParentConvID: "main-1", Description: "超时任务", Objective: "x", Tools: []string{"retrieval"}})
		if res.Success || res.State != "timeout" {
			t.Fatalf("expected timeout, got %+v", res)
		}
		orch.waitCompactions()
		var n int64
		db.Model(&model.ConversationCompaction{}).Count(&n)
		if n != 0 {
			t.Fatalf("timeout worker must not write compaction row, got %d", n)
		}
	})
}

func TestMaybeTriggerAutoCompactionForTurn_FullPath(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	setup := func(t *testing.T, mock *compactMockLLM, convID string) (*Orchestrator, *service.MessageRepo, *service.ConversationCompactionRepo, *gorm.DB) {
		t.Helper()
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		o.compactionThreshold = 10
		o.compactionKeepTokens = 5
		seedCompactionConv(t, db, convID)
		seedConvMsg(t, msgRepo, convID, "u1", "user", "旧问题内容足够长1234567890", t0)
		seedConvMsg(t, msgRepo, convID, "a1", "assistant", "旧回答内容也足够长1234567890", t0.Add(time.Second))
		return o, msgRepo, compRepo, db
	}
	mkSnap := func(mock *compactMockLLM) *compactionSnapshot {
		return &compactionSnapshot{Client: mock, SystemPrompt: "SYS", Messages: []llm.Message{{Role: "user", Content: "旧问题内容足够长1234567890"}}}
	}
	mkState := func(mock *compactMockLLM) *reactState {
		return &reactState{finalAssistant: &llm.Message{Role: "assistant", Content: "旧回答内容也足够长1234567890"}, lastAssistantMsgID: "a1", lastMainSnapshot: mkSnap(mock), userMsgID: "a1"}
	}

	t.Run("non qualifying turns do not trigger", func(t *testing.T) {
		mock := &compactMockLLM{}
		o, _, _, _ := setup(t, mock, "c-turn-neg")
		req := &RunRequest{UserID: "u1", ConversationID: "c-turn-neg"}

		// failed outcome（回退估算本身 > 阈值 10，只差 failed 拦截）
		st := mkState(mock)
		st.failed = true
		o.maybeTriggerAutoCompactionForTurn(context.Background(), req, st)

		// ctx canceled
		st2 := mkState(mock)
		canceled, cancel := context.WithCancel(context.Background())
		cancel()
		o.maybeTriggerAutoCompactionForTurn(canceled, req, st2)

		// 本轮 usage 低于阈值（9 < 10）
		st4 := mkState(mock)
		st4.finalUsage = &llm.Usage{PromptTokens: 5, CompletionTokens: 4}
		o.maybeTriggerAutoCompactionForTurn(context.Background(), req, st4)

		// 无最终 assistant
		st5 := &reactState{lastMainSnapshot: mkSnap(mock), finalUsage: &llm.Usage{PromptTokens: 100, CompletionTokens: 100}}
		o.maybeTriggerAutoCompactionForTurn(context.Background(), req, st5)

		o.waitCompactions()
		if len(mock.reqs) != 0 {
			t.Fatalf("non-qualifying turns should not trigger compaction, calls=%d", len(mock.reqs))
		}
	})

	t.Run("usage missing fallback, once per run, background ctx survives caller cancel", func(t *testing.T) {
		started := make(chan struct{}, 1)
		release := make(chan struct{})
		var ctxCanceledErr error
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
			func(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
				started <- struct{}{}
				<-release
				ctxCanceledErr = ctx.Err()
				return llm.Message{Content: okSummary("turn")}, nil
			},
		}}
		o, _, compRepo, _ := setup(t, mock, "c-turn2")
		st := mkState(mock)
		st.finalUsage = nil // 缺失 → 回退估算（有效历史渲染 > 10）
		req := &RunRequest{UserID: "u1", ConversationID: "c-turn2"}
		callerCtx, cancelCaller := context.WithCancel(context.Background())
		o.maybeTriggerAutoCompactionForTurn(callerCtx, req, st)
		// 同一 Run 第二次调用（取消调用方 ctx 之前）必须被 autoCompactChecked 拦截
		o.maybeTriggerAutoCompactionForTurn(callerCtx, req, st)
		<-started
		cancelCaller()
		close(release)
		o.waitCompactions()
		if len(mock.reqs) != 1 {
			t.Fatalf("per-turn trigger should call summary exactly once, got %d", len(mock.reqs))
		}
		if ctxCanceledErr != nil {
			t.Fatalf("background compaction ctx must not be canceled by caller ctx: %v", ctxCanceledErr)
		}
		latest, _ := compRepo.LatestByConversation(context.Background(), "c-turn2")
		if latest == nil || latest.ThroughMsgID != "a1" || latest.TokensBefore <= 0 {
			t.Fatalf("fallback-estimate auto compaction row wrong: %+v", latest)
		}
	})
}
func TestExecuteCompaction_ConcurrentNewMessagesNotSwallowed(t *testing.T) {
	started := make(chan struct{}, 1)
	release := make(chan struct{})
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			started <- struct{}{}
			<-release
			return llm.Message{Content: okSummary("slow")}, nil
		},
	}}
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionThreshold = 100
	o.compactionKeepTokens = 5
	seedCompactionConv(t, db, "c-slow")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-slow", "u1", "user", "旧问题", t0)
	seedConvMsg(t, msgRepo, "c-slow", "a1", "assistant", "旧回答", t0.Add(time.Second))
	seedConvMsg(t, msgRepo, "c-slow", "u2", "user", "新问题", t0.Add(2*time.Second))
	seedConvMsg(t, msgRepo, "c-slow", "a2", "assistant", "新回答", t0.Add(3*time.Second))
	snap := &compactionSnapshot{Client: mock, SystemPrompt: "SYS", Messages: []llm.Message{{Role: "user", Content: "新问题"}}}
	final := &llm.Message{Role: "assistant", Content: "新回答"}
	o.triggerAutoCompactionIfNeeded("u1", "c-slow", 5000, snap, final, "a2")
	<-started
	// 摘要 LLM 调用进行中，下一条 user 消息 + 回复已落库
	seedConvMsg(t, msgRepo, "c-slow", "u3", "user", "并发下的下一问", t0.Add(4*time.Second))
	seedConvMsg(t, msgRepo, "c-slow", "a3", "assistant", "并发下的下一答", t0.Add(5*time.Second))
	close(release)
	o.waitCompactions()
	latest, _ := compRepo.LatestByConversation(context.Background(), "c-slow")
	if latest == nil {
		t.Fatal("compaction row missing")
	}
	if latest.ThroughMsgID != "a2" {
		t.Fatalf("through must stay pinned to a2 (not swallow concurrent u3/a3), got %s", latest.ThroughMsgID)
	}
	// 下一轮 loader：checkpoint + 并发落库的 u3/a3 正常重放（不被吞）
	res, err := o.LoadHistory(context.Background(), HistoryLoadInput{ConvID: "c-slow"})
	if err != nil {
		t.Fatal(err)
	}
	if res.Compaction == nil || len(res.Messages) != 3 || res.Messages[1].Content == "" || !strings.Contains(res.Messages[1].Content, "并发下的下一问") {
		t.Fatalf("messages after pinned through should be replayed next turn: %+v", res.Messages)
	}
}

func TestRunOneRound_OverflowRetriesOnceAndDegradesCurrentTurn(t *testing.T) {
	o, msgRepo, compRepo, db := setupCompactionEnv(t, &compactMockLLM{})
	seedCompactionConv(t, db, "c-round")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-round", "cur", "user", "当前问题", t0)
	oc := &overflowCountingClient{}
	o.flashClient = oc
	o.registry = tool.NewRegistry()
	o.compactionKeepTokens = 5

	hugeTool := strings.Repeat("工", 6000)
	state := &reactState{
		msgs: []llm.Message{
			{Role: "user", Content: "当前问题的大型上下文 " + strings.Repeat("问", 5000)},
			{Role: "tool", Content: hugeTool},
		},
		userMsgID:    "cur",
		turnStartIdx: 0,
	}
	req := &RunRequest{UserID: "u1", ConversationID: "c-round", Mode: "work"}
	events := make(chan *llm.StreamEvent, 16)
	done := o.runOneRound(context.Background(), events, oc, req, "SYS", nil, state, 0)
	if !done {
		t.Fatal("runOneRound should terminate on second overflow")
	}
	if oc.chatCalls != 2 {
		t.Fatalf("overflow retry must resend exactly once (2 Chat calls), got %d", oc.chatCalls)
	}
	var sawError bool
	for len(events) > 0 {
		evt := <-events
		if evt.Type == "error" {
			sawError = true
		}
	}
	if !sawError {
		t.Fatal("second overflow should emit error event")
	}
	if !strings.Contains(state.msgs[1].Content, "truncated") {
		t.Fatalf("current turn huge tool output should be degraded for retry only: %.80s", state.msgs[1].Content)
	}
	if latest, _ := compRepo.LatestByConversation(context.Background(), "c-round"); latest != nil {
		t.Fatalf("current-turn-only overflow must not write a compaction row: %+v", latest)
	}
}

type overflowCountingClient struct{ chatCalls int }

func (c *overflowCountingClient) Chat(context.Context, *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	c.chatCalls++
	return nil, &llm.StatusError{Code: 400, Body: `{"error":{"message":"This model's maximum context length is 128000 tokens"}}`}
}
func (c *overflowCountingClient) ChatSync(context.Context, *llm.ChatRequest) (llm.Message, error) {
	return llm.Message{}, errors.New("not used")
}
func (c *overflowCountingClient) ChatWithRawJSON(context.Context, json.RawMessage) (llm.Message, error) {
	return llm.Message{}, errors.New("not used")
}
func (c *overflowCountingClient) BuildSystemPrompt(base string, _ []llm.ToolDefinition) string {
	return base
}
func (c *overflowCountingClient) ModelName() string { return "overflow-mock" }

func TestRecoverMainOverflow_PreservesResidualTailMessages(t *testing.T) {
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("ovf")}, nil
		},
	}}
	o, msgRepo, _, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 5
	seedCompactionConv(t, db, "c-res")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-res", "old-u", "user", "旧问题", t0)
	seedConvMsg(t, msgRepo, "c-res", "old-a", "assistant", "旧回答", t0.Add(time.Second))
	// 旧安全边界之后、当前轮 user 之前的非安全残留：assistant(tool_calls)+tool
	tcs := `[{"id":"call_r","function":{"name":"fs__read","arguments":"{}"}}]`
	if err := msgRepo.Create(context.Background(), &model.Message{
		ID: "res-atc", ConversationID: "c-res", UserID: "u1", Role: "assistant", ToolCallsJSON: &tcs,
		Status: model.MsgStatusNormal, CreatedAt: t0.Add(1500 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}
	resToolCallID := "call_r"
	if err := msgRepo.Create(context.Background(), &model.Message{
		ID: "res-tool", ConversationID: "c-res", UserID: "u1", Role: "tool", Content: `{"success":true,"data":{"ok":1}}`,
		ToolCallID: &resToolCallID, Status: model.MsgStatusNormal, CreatedAt: t0.Add(1600 * time.Millisecond),
	}); err != nil {
		t.Fatal(err)
	}
	seedConvMsg(t, msgRepo, "c-res", "cur-u", "user", "当前问题", t0.Add(2*time.Second))

	state := &reactState{
		msgs: []llm.Message{
			{Role: "user", Content: "旧问题"},
			{Role: "assistant", Content: "旧回答"},
			{Role: "user", Content: "CURRENT-TURN"},
		},
		userMsgID:        "cur-u",
		turnStartIdx:     2,
		lastMainSnapshot: &compactionSnapshot{Client: mock},
	}
	req := &RunRequest{UserID: "u1", ConversationID: "c-res", Mode: "work"}
	if ok, _ := o.recoverMainOverflow(context.Background(), req, state, "SYS", mock); !ok {
		t.Fatal("recover should succeed")
	}
	// 结果应为 [checkpoint, 残留 assistant(tool_calls), 残留 tool, 当前轮 user...]
	if len(state.msgs) < 4 {
		t.Fatalf("residual tail messages lost: %d %+v", len(state.msgs), state.msgs)
	}
	if !strings.HasPrefix(state.msgs[0].Content, checkpointOpenTag) {
		t.Fatalf("first should be checkpoint: %.60s", state.msgs[0].Content)
	}
	if len(state.msgs[1].ToolCalls) != 1 || state.msgs[1].ToolCalls[0].ID != "call_r" {
		t.Fatalf("residual assistant tool_calls not preserved: %+v", state.msgs[1])
	}
	if state.msgs[2].Role != "tool" || state.msgs[2].Content == "" {
		t.Fatalf("residual tool result not preserved: %+v", state.msgs[2])
	}
	if state.msgs[3].Content != "CURRENT-TURN" || state.turnStartIdx != 3 {
		t.Fatalf("current turn should follow residuals: startIdx=%d msgs=%+v", state.turnStartIdx, state.msgs[3:])
	}
}

type overflowStreamClient struct{ chatCalls int }

func (c *overflowStreamClient) Chat(context.Context, *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	c.chatCalls++
	ch := make(chan *llm.StreamEvent, 1)
	ch <- &llm.StreamEvent{Type: "error", Error: "maximum context length exceeded"}
	close(ch)
	return ch, nil
}
func (c *overflowStreamClient) ChatSync(context.Context, *llm.ChatRequest) (llm.Message, error) {
	return llm.Message{}, errors.New("not used")
}
func (c *overflowStreamClient) ChatWithRawJSON(context.Context, json.RawMessage) (llm.Message, error) {
	return llm.Message{}, errors.New("not used")
}
func (c *overflowStreamClient) BuildSystemPrompt(base string, _ []llm.ToolDefinition) string {
	return base
}
func (c *overflowStreamClient) ModelName() string { return "overflow-stream" }

func TestRunOneRound_StreamErrorFrameOverflowsRetriesOnce(t *testing.T) {
	o, msgRepo, _, db := setupCompactionEnv(t, &compactMockLLM{})
	seedCompactionConv(t, db, "c-stream")
	seedConvMsg(t, msgRepo, "c-stream", "cur", "user", "当前问题", time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC))
	oc := &overflowStreamClient{}
	o.flashClient = oc
	o.registry = tool.NewRegistry()
	state := &reactState{
		msgs:         []llm.Message{{Role: "user", Content: "当前问题"}},
		userMsgID:    "cur",
		turnStartIdx: 0,
	}
	events := make(chan *llm.StreamEvent, 16)
	done := o.runOneRound(context.Background(), events, oc, &RunRequest{UserID: "u1", ConversationID: "c-stream", Mode: "work"}, "SYS", nil, state, 0)
	if !done {
		t.Fatal("runOneRound should terminate")
	}
	if oc.chatCalls != 2 {
		t.Fatalf("stream error overflow should retry exactly once (2 calls), got %d", oc.chatCalls)
	}
	sawError := false
	for len(events) > 0 {
		if evt := <-events; evt.Type == "error" {
			sawError = true
		}
	}
	if !sawError {
		t.Fatal("second stream overflow should emit error event")
	}
}

func TestAutoCompactionFailureCooldownAndManualBypass(t *testing.T) {
	lengthResp := func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		rj := `{"choices":[{"finish_reason":"length"}]}`
		return llm.Message{Content: okSummary("cut"), ResponseJSON: &rj}, nil
	}
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){lengthResp}}
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	o.compactionKeepTokens = 5
	seedCompactionConv(t, db, "c-cool")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	long := strings.Repeat("长内容", 100)
	seedConvMsg(t, msgRepo, "c-cool", "u1", "user", "q", t0)
	seedConvMsg(t, msgRepo, "c-cool", "a1", "assistant", long, t0.Add(time.Second))
	snap := &compactionSnapshot{Client: mock, SystemPrompt: "SYS", Messages: []llm.Message{{Role: "user", Content: "q"}}}
	final := &llm.Message{Role: "assistant", Content: "a"}

	// 第一次自动压缩失败（length 直接失败，只 1 次 LLM 调用）→ 记录冷却
	o.triggerAutoCompactionIfNeeded("u1", "c-cool", 500, snap, final, "")
	o.waitCompactions()
	if len(mock.reqs) != 1 {
		t.Fatalf("first auto failure should call LLM once, got %d", len(mock.reqs))
	}
	if !o.autoCompactionCoolingDown("c-cool") {
		t.Fatal("failed auto compaction should enter cooldown")
	}
	if latest, _ := compRepo.LatestByConversation(context.Background(), "c-cool"); latest != nil {
		t.Fatalf("failed auto compaction must not write row: %+v", latest)
	}

	// 冷却中再次触发自动压缩：直接跳过，不再调 LLM
	o.triggerAutoCompactionIfNeeded("u1", "c-cool", 500, snap, final, "")
	o.waitCompactions()
	if len(mock.reqs) != 1 {
		t.Fatalf("cooling auto compaction should skip, calls=%d", len(mock.reqs))
	}

	// 手动压缩不受冷却限制；成功后清除冷却
	mock.steps = append(mock.steps, func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		return llm.Message{Content: okSummary("manual-ok")}, nil
	})
	if _, err := o.CompactConversationNow("u1", "c-cool", ManualCompactionOptions{Mode: "work"}); err != nil {
		t.Fatalf("manual compaction should bypass cooldown: %v", err)
	}
	if o.autoCompactionCoolingDown("c-cool") {
		t.Fatal("manual success should clear auto cooldown")
	}

	// 冷却到期自动解除
	o.compactionFailCooldown = 10 * time.Millisecond
	o.markAutoCompactionFailed("c-exp")
	if !o.autoCompactionCoolingDown("c-exp") {
		t.Fatal("fresh failure should cool down")
	}
	time.Sleep(20 * time.Millisecond)
	if o.autoCompactionCoolingDown("c-exp") {
		t.Fatal("cooldown should expire")
	}
}

func TestWorkerCompactionThreshold_Branches(t *testing.T) {
	cases := []struct {
		name            string
		mainThreshold   int
		workerThreshold int
		disabled        bool
		want            int
	}{
		{"worker configured wins", 100000, 50000, false, 50000},
		{"zero worker falls back to main", 100000, 0, false, 100000},
		{"negative worker falls back to main", 100000, -1, false, 100000},
		{"disabled background tasks returns 0", 100000, 50000, true, 0},
		{"main threshold disabled returns 0", 0, 50000, false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := &Orchestrator{
				compactionThreshold:         tc.mainThreshold,
				subAgentCompactionThreshold: tc.workerThreshold,
				compactionDisabled:          tc.disabled,
			}
			if got := o.workerCompactionThreshold(); got != tc.want {
				t.Fatalf("workerCompactionThreshold()=%d want %d", got, tc.want)
			}
		})
	}
}

func TestExecuteCompaction_AutoThresholdSkipBranches(t *testing.T) {
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	okStep := func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		return llm.Message{Content: okSummary("threshold")}, nil
	}

	t.Run("job autoThreshold overrides main threshold", func(t *testing.T) {
		newEnv := func(convID string) (*Orchestrator, *compactMockLLM, *service.MessageRepo, *service.ConversationCompactionRepo, *gorm.DB) {
			mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep}}
			o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
			o.compactionThreshold = 5000 // 主阈值很高：若误用主阈值不会 skip
			o.compactionKeepTokens = 5
			seedCompactionConv(t, db, convID)
			seedConvMsg(t, msgRepo, convID, "u1", "user", "q", t0)
			seedConvMsg(t, msgRepo, convID, "a1", "assistant", "a", t0.Add(time.Second))
			seedConvMsg(t, msgRepo, convID, "u2", "user", "q2", t0.Add(2*time.Second))
			seedConvMsg(t, msgRepo, convID, "a2", "assistant", "a2", t0.Add(3*time.Second))
			if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
				ID: "cmp-prev", ConversationID: convID, Summary: "s", ThroughMsgID: "a1",
				TriggerMode: model.CompactionTriggerAuto, TokensAfter: 1200, Model: "m", CreatedAt: t0,
			}); err != nil {
				t.Fatal(err)
			}
			return o, mock, msgRepo, compRepo, db
		}
		snap := &compactionSnapshot{Client: &compactMockLLM{}, SystemPrompt: "SYS", Messages: []llm.Message{{Role: "user", Content: "q2"}}}
		final := &llm.Message{Role: "assistant", Content: "a2"}

		// worker 阈值 1000 < prev.TokensAfter 1200 → skip（即使主阈值 5000 远高于 1200）
		o, mock, _, _, _ := newEnv("c-thr-skip")
		snap.Client = mock
		_, err := o.executeCompaction(context.Background(), compactionJob{
			userID: "u1", conversationID: "c-thr-skip", triggerMode: model.CompactionTriggerAuto,
			measuredTokens: 500, snapshot: snap, finalAssistant: final, useWarm: true, autoThreshold: 1000,
		})
		if !errors.Is(err, ErrAutoCompactionSkip) {
			t.Fatalf("autoThreshold 1000 < prev 1200 should skip, got %v", err)
		}
		if len(mock.reqs) != 0 {
			t.Fatalf("skipped compaction must not call LLM, calls=%d", len(mock.reqs))
		}

		// worker 阈值 2000 > prev.TokensAfter 1200 → 正常压缩
		o2, mock2, _, compRepo2, _ := newEnv("c-thr-pass")
		snap2 := &compactionSnapshot{Client: mock2, SystemPrompt: "SYS", Messages: []llm.Message{{Role: "user", Content: "q2"}}}
		row, err := o2.executeCompaction(context.Background(), compactionJob{
			userID: "u1", conversationID: "c-thr-pass", triggerMode: model.CompactionTriggerAuto,
			measuredTokens: 500, snapshot: snap2, finalAssistant: final, useWarm: true, autoThreshold: 2000,
		})
		if err != nil {
			t.Fatalf("autoThreshold 2000 > prev 1200 should compact: %v", err)
		}
		if len(mock2.reqs) != 1 || row.ThroughMsgID != "a2" {
			t.Fatalf("expected 1 summary call through a2, reqs=%d row=%+v", len(mock2.reqs), row)
		}
		if latest, _ := compRepo2.LatestByConversation(context.Background(), "c-thr-pass"); latest == nil || latest.ID != row.ID {
			t.Fatalf("compaction row not persisted: %+v", latest)
		}
	})

	t.Run("autoThreshold<=0 falls back to main threshold", func(t *testing.T) {
		setup := func(convID string, mainThreshold int) (*Orchestrator, *compactMockLLM, *service.ConversationCompactionRepo) {
			mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep, okStep}}
			o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
			o.compactionThreshold = mainThreshold
			o.compactionKeepTokens = 5
			seedCompactionConv(t, db, convID)
			seedConvMsg(t, msgRepo, convID, "u1", "user", "q", t0)
			seedConvMsg(t, msgRepo, convID, "a1", "assistant", "a", t0.Add(time.Second))
			seedConvMsg(t, msgRepo, convID, "u2", "user", "q2", t0.Add(2*time.Second))
			seedConvMsg(t, msgRepo, convID, "a2", "assistant", "a2", t0.Add(3*time.Second))
			if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
				ID: "cmp-" + convID, ConversationID: convID, Summary: "s", ThroughMsgID: "a1",
				TriggerMode: model.CompactionTriggerAuto, TokensAfter: 1200, Model: "m", CreatedAt: t0,
			}); err != nil {
				t.Fatal(err)
			}
			return o, mock, compRepo
		}

		// 主阈值 1000 < prev 1200：autoThreshold=0 回退主阈值 → skip
		o, mock, _ := setup("c-fallback-skip", 1000)
		snap := &compactionSnapshot{Client: mock, SystemPrompt: "SYS", Messages: []llm.Message{{Role: "user", Content: "q2"}}}
		_, err := o.executeCompaction(context.Background(), compactionJob{
			userID: "u1", conversationID: "c-fallback-skip", triggerMode: model.CompactionTriggerAuto,
			measuredTokens: 500, snapshot: snap, finalAssistant: &llm.Message{Role: "assistant", Content: "a2"},
			useWarm: true, autoThreshold: 0,
		})
		if !errors.Is(err, ErrAutoCompactionSkip) {
			t.Fatalf("fallback main threshold 1000 < prev 1200 should skip, got %v", err)
		}
		if len(mock.reqs) != 0 {
			t.Fatalf("skipped fallback must not call LLM, calls=%d", len(mock.reqs))
		}
		// manual 不受 autoThreshold skip 限制（同一会话仍可手动压缩）
		if row, err := o.executeCompaction(context.Background(), compactionJob{
			userID: "u1", conversationID: "c-fallback-skip", triggerMode: model.CompactionTriggerManual,
			systemPrompt: "SYS", client: mock, autoThreshold: 1000,
		}); err != nil || row == nil || row.TriggerMode != model.CompactionTriggerManual {
			t.Fatalf("manual should bypass auto skip: row=%+v err=%v", row, err)
		}
		if len(mock.reqs) != 1 {
			t.Fatalf("manual should call LLM once, calls=%d", len(mock.reqs))
		}

		// 主阈值 5000 > prev 1200：autoThreshold=0 回退主阈值 → 正常压缩
		// （若删掉回退逻辑，autoThreshold 保持 0，prev 1200 >= 0 会误 skip，此断言必须挂）
		o2, mock2, compRepo2 := setup("c-fallback-pass", 5000)
		snap2 := &compactionSnapshot{Client: mock2, SystemPrompt: "SYS", Messages: []llm.Message{{Role: "user", Content: "q2"}}}
		row, err := o2.executeCompaction(context.Background(), compactionJob{
			userID: "u1", conversationID: "c-fallback-pass", triggerMode: model.CompactionTriggerAuto,
			measuredTokens: 500, snapshot: snap2, finalAssistant: &llm.Message{Role: "assistant", Content: "a2"},
			useWarm: true, autoThreshold: 0,
		})
		if err != nil {
			t.Fatalf("autoThreshold=0 fallback main 5000 > prev 1200 should compact: %v", err)
		}
		if len(mock2.reqs) != 1 || row.ThroughMsgID != "a2" {
			t.Fatalf("expected 1 summary call through a2, reqs=%d row=%+v", len(mock2.reqs), row)
		}
		if latest, _ := compRepo2.LatestByConversation(context.Background(), "c-fallback-pass"); latest == nil || latest.ID != row.ID {
			t.Fatalf("compaction row not persisted: %+v", latest)
		}
	})

	t.Run("overflow bypasses auto skip", func(t *testing.T) {
		mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){okStep}}
		o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
		o.compactionThreshold = 5000
		o.compactionKeepTokens = 5
		seedCompactionConv(t, db, "c-overflow")
		seedConvMsg(t, msgRepo, "c-overflow", "u1", "user", "q", t0)
		seedConvMsg(t, msgRepo, "c-overflow", "a1", "assistant", "a", t0.Add(time.Second))
		seedConvMsg(t, msgRepo, "c-overflow", "u2", "user", "q2", t0.Add(2*time.Second))
		seedConvMsg(t, msgRepo, "c-overflow", "a2", "assistant", "a2", t0.Add(3*time.Second))
		seedConvMsg(t, msgRepo, "c-overflow", "u3", "user", "current", t0.Add(4*time.Second))
		if err := compRepo.Create(context.Background(), &model.ConversationCompaction{
			ID: "cmp-overflow", ConversationID: "c-overflow", Summary: "s", ThroughMsgID: "a1",
			TriggerMode: model.CompactionTriggerAuto, TokensAfter: 1200, Model: "m", CreatedAt: t0,
		}); err != nil {
			t.Fatal(err)
		}
		row, err := o.executeCompaction(context.Background(), compactionJob{
			userID: "u1", conversationID: "c-overflow", triggerMode: model.CompactionTriggerAuto,
			beforeMsgID: "u3", isOverflow: true, systemPrompt: "SYS", client: mock, autoThreshold: 1000,
		})
		if err != nil {
			t.Fatalf("overflow should bypass auto skip: %v", err)
		}
		if len(mock.reqs) != 1 || row.ThroughMsgID != "a2" {
			t.Fatalf("overflow should compact through a2, reqs=%d row=%+v", len(mock.reqs), row)
		}
	})
}

func TestStartAutoCompaction_SkipsWhenCoolingDown(t *testing.T) {
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("after-cooldown")}, nil
		},
	}}
	o, msgRepo, compRepo, db := setupCompactionEnv(t, mock)
	seedCompactionConv(t, db, "c-auto-cd")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-auto-cd", "u1", "user", "q", t0)
	seedConvMsg(t, msgRepo, "c-auto-cd", "a1", "assistant", "a", t0.Add(time.Second))
	o.compactionKeepTokens = 5
	snap := &compactionSnapshot{Client: mock, SystemPrompt: "SYS", Messages: []llm.Message{{Role: "user", Content: "q"}}}
	final := &llm.Message{Role: "assistant", Content: "a"}

	o.markAutoCompactionFailed("c-auto-cd")
	o.startAutoCompaction("u1", "c-auto-cd", 5000, snap, final, "a1", 1000)
	o.waitCompactions()
	if len(mock.reqs) != 0 {
		t.Fatalf("cooling down should skip before goroutine, calls=%d", len(mock.reqs))
	}
	if o.compactionLocks.isBusy("c-auto-cd") {
		t.Fatal("lock must be released when cooling down skip")
	}
	if latest, _ := compRepo.LatestByConversation(context.Background(), "c-auto-cd"); latest != nil {
		t.Fatalf("skipped compaction must not write row: %+v", latest)
	}

	o.clearAutoCompactionFailure("c-auto-cd")
	o.startAutoCompaction("u1", "c-auto-cd", 5000, snap, final, "a1", 1000)
	o.waitCompactions()
	if len(mock.reqs) != 1 {
		t.Fatalf("after clearing cooldown should compact, calls=%d", len(mock.reqs))
	}
}

func TestMaybeCompactWorkerResumeHistory_RechecksCooldownAfterLock(t *testing.T) {
	mock := &compactMockLLM{steps: []func(context.Context, *llm.ChatRequest) (llm.Message, error){
		func(context.Context, *llm.ChatRequest) (llm.Message, error) {
			return llm.Message{Content: okSummary("should-not-run")}, nil
		},
	}}
	o, msgRepo, _, db := setupCompactionEnv(t, mock)
	seedCompactionConv(t, db, "c-resume-cd")
	t0 := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	seedConvMsg(t, msgRepo, "c-resume-cd", "u1", "user", "旧问题", t0)
	seedConvMsg(t, msgRepo, "c-resume-cd", "a1", "assistant", "旧回答", t0.Add(time.Second))
	o.compactionThreshold = 100000
	o.subAgentCompactionThreshold = 1
	o.compactionKeepTokens = 5
	o.initCompactionRuntime()

	loaded, err := o.LoadHistory(context.Background(), HistoryLoadInput{ConvID: "c-resume-cd"})
	if err != nil || len(loaded.Messages) == 0 {
		t.Fatalf("seed history: %v msgs=%d", err, len(loaded.Messages))
	}
	// 等锁期间另一路压缩失败写入冷却：拿到锁后应复查并放弃
	if !o.compactionLocks.tryAcquire("c-resume-cd") {
		t.Fatal("acquire lock")
	}
	go func() {
		time.Sleep(20 * time.Millisecond)
		o.markAutoCompactionFailed("c-resume-cd")
		o.compactionLocks.release("c-resume-cd")
	}()
	got := o.maybeCompactWorkerResumeHistory(context.Background(), "u1", "c-resume-cd", "SYS", []llm.ToolDefinition{{Name: "web"}}, loaded)
	if len(mock.reqs) != 0 {
		t.Fatalf("cooldown written while waiting lock should skip compaction, calls=%d", len(mock.reqs))
	}
	if len(got.Messages) != len(loaded.Messages) {
		t.Fatalf("skipped resume should fall back to original history: got=%d want=%d", len(got.Messages), len(loaded.Messages))
	}
	if o.compactionLocks.isBusy("c-resume-cd") {
		t.Fatal("lock must be released after cooldown skip")
	}
}

func TestCompaction_ReloadFallbackEstimateAndNilClient(t *testing.T) {
	ctx := context.Background()
	fallback := HistoryLoadResult{Messages: []llm.Message{{Role: "user", Content: "fallback"}}}

	// 正常 reload
	db, o, msgRepo, _ := setupHistoryErrorDB(t)
	base := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if err := msgRepo.Create(ctx, &model.Message{ID: "h1", ConversationID: "c1", UserID: "u1", Role: "user", Content: "hi", Status: 1, CreatedAt: base}); err != nil {
		t.Fatal(err)
	}
	got := o.reloadWorkerHistory(ctx, "c1", fallback)
	if len(got.Messages) != 1 || got.Messages[0].Content != "hi" {
		t.Fatalf("reload success wrong: %+v", got.Messages)
	}
	// 估算成功路径
	if n := o.estimateEffectiveHistoryTokens(ctx, HistoryLoadInput{ConvID: "c1"}); n <= 0 {
		t.Fatalf("estimate should be >0, got %d", n)
	}
	// 错误路径：messages 表缺失 → reload 返回 fallback，估算返回 0
	if err := db.Migrator().DropTable(&model.Message{}); err != nil {
		t.Fatal(err)
	}
	gotErr := o.reloadWorkerHistory(ctx, "c1", fallback)
	if len(gotErr.Messages) != 1 || gotErr.Messages[0].Content != "fallback" {
		t.Fatalf("reload failure should return fallback: %+v", gotErr.Messages)
	}
	if n := o.estimateEffectiveHistoryTokens(ctx, HistoryLoadInput{ConvID: "c1"}); n != 0 {
		t.Fatalf("estimate failure should return 0, got %d", n)
	}
	// render 覆盖 tool_calls 分支
	rendered := renderLLMMessagesForEstimate([]llm.Message{{
		Role: "assistant", Content: "answer",
		ToolCalls: []llm.ToolCall{{Function: llm.ToolCallFunction{Name: "toolA", Arguments: `{"k":1}`}}},
	}})
	if !strings.Contains(rendered, "toolA") || !strings.Contains(rendered, `{"k":1}`) {
		t.Fatalf("render tool_calls wrong: %q", rendered)
	}
	// generateCompactionSummary：无 client 报错
	if _, _, err := (&Orchestrator{}).generateCompactionSummary(ctx, compactionJob{}, nil, nil); err == nil || !strings.Contains(err.Error(), "summary client not configured") {
		t.Fatalf("nil client error = %v", err)
	}
}
