package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/agent/promptbuilder"
	"xhan-helper/internal/config"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

type historyChatStep struct {
	reply string
	err   error
}

type historySyncStep struct {
	reply string
	err   error
}

type historyTestLLM struct {
	mu           sync.Mutex
	defaultReply string
	chatSteps    []historyChatStep
	syncSteps    []historySyncStep
	chatReqs     []*llm.ChatRequest
	syncReqs     []*llm.ChatRequest
	chatCalls    int
	syncCalls    int
}

func (m *historyTestLLM) nextChat() historyChatStep {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.chatSteps) > 0 {
		step := m.chatSteps[0]
		m.chatSteps = m.chatSteps[1:]
		return step
	}
	reply := m.defaultReply
	if reply == "" {
		reply = "mock回复"
	}
	return historyChatStep{reply: reply}
}

func (m *historyTestLLM) nextSync() historySyncStep {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.syncSteps) > 0 {
		step := m.syncSteps[0]
		m.syncSteps = m.syncSteps[1:]
		return step
	}
	return historySyncStep{reply: historyOKSummary("默认摘要")}
}

func cloneHistoryChatRequest(req *llm.ChatRequest) *llm.ChatRequest {
	if req == nil {
		return nil
	}
	cp := *req
	cp.Messages = append([]llm.Message(nil), req.Messages...)
	cp.Tools = append([]llm.ToolDefinition(nil), req.Tools...)
	return &cp
}

func (m *historyTestLLM) Chat(_ context.Context, req *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	step := m.nextChat()
	m.mu.Lock()
	m.chatCalls++
	m.chatReqs = append(m.chatReqs, cloneHistoryChatRequest(req))
	m.mu.Unlock()
	if step.err != nil {
		return nil, step.err
	}
	ch := make(chan *llm.StreamEvent, 2)
	ch <- &llm.StreamEvent{Type: "text_delta", Content: step.reply}
	ch <- &llm.StreamEvent{Type: "done"}
	close(ch)
	return ch, nil
}

func (m *historyTestLLM) ChatSync(_ context.Context, req *llm.ChatRequest) (llm.Message, error) {
	step := m.nextSync()
	m.mu.Lock()
	m.syncCalls++
	m.syncReqs = append(m.syncReqs, cloneHistoryChatRequest(req))
	m.mu.Unlock()
	if step.err != nil {
		return llm.Message{}, step.err
	}
	return llm.Message{Role: "assistant", Content: step.reply}, nil
}

func (m *historyTestLLM) ChatWithRawJSON(context.Context, json.RawMessage) (llm.Message, error) {
	return llm.Message{}, errors.New("history mock: ChatWithRawJSON not implemented")
}

func (m *historyTestLLM) BuildSystemPrompt(base string, _ []llm.ToolDefinition) string {
	return base
}

func (m *historyTestLLM) ModelName() string { return "mock-flash" }

func (m *historyTestLLM) snapshot() (chatReqs, syncReqs []*llm.ChatRequest, chatCalls, syncCalls int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	chatReqs = append([]*llm.ChatRequest(nil), m.chatReqs...)
	syncReqs = append([]*llm.ChatRequest(nil), m.syncReqs...)
	return chatReqs, syncReqs, m.chatCalls, m.syncCalls
}

func historyOKSummary(marker string) string {
	var b strings.Builder
	for _, h := range []string{"## Objective", "## Requirements", "## Decisions", "## Work State", "## Next Move", "## Relevant Files", "## Important Context"} {
		b.WriteString(h + "\n")
		if h == "## Objective" {
			b.WriteString(marker + "\n")
		} else {
			b.WriteString("内容\n")
		}
	}
	return b.String()
}

type historyHarnessOpts struct {
	defaultReply       string
	chatSteps          []historyChatStep
	syncSteps          []historySyncStep
	keepTokens         int
	maxOutput          int
	threshold          int
	thresholdExplicit  bool
	backgroundEnabled  bool
	backgroundDisabled bool
	idleMinutes        int
	onChatEnd          func(userID, convID string)
	patchNotify        func(userID, convID string)
}

type historyHarness struct {
	t           *testing.T
	db          *gorm.DB
	mock        *historyTestLLM
	orch        *agent.Orchestrator
	convRepo    *service.ConversationRepo
	msgRepo     *service.MessageRepo
	compRepo    *service.ConversationCompactionRepo
	summaryRepo *service.ConversationSummaryRepo
	taskRepo    *service.DelayedTaskRepo
	stateRepo   *service.PostProcessStateRepo
	server      *httptest.Server
	client      *http.Client
	cfg         *config.Config
}

func newHistoryHarness(t *testing.T, opts historyHarnessOpts) *historyHarness {
	t.Helper()
	// 使用临时文件 SQLite：请求结束会取消 runCtx，后台 Touch 的查询被取消后 database/sql 可能丢弃连接；
	// :memory: 重开连接会得到一个空库，文件库则始终共享同一份表。
	db, err := gorm.Open(sqlite.Open(filepath.Join(t.TempDir(), "chat_history.db")+"?_busy_timeout=5000"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open history db: %v", err)
	}
	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("get history sql db: %v", err)
	}
	sqlDB.SetMaxOpenConns(1)
	t.Cleanup(func() { _ = sqlDB.Close() })
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ConversationCompaction{},
		&model.ConversationSummary{}, &model.WorkerRole{}, &model.DelayedTask{}, &model.PostProcessState{}); err != nil {
		t.Fatalf("migrate history db: %v", err)
	}
	convRepo := service.NewConversationRepo(db, service.NewConversationRuntime())
	msgRepo := service.NewMessageRepo(db, service.NewConversationRuntime())
	compRepo := service.NewConversationCompactionRepo(db, service.NewConversationRuntime())
	summaryRepo := service.NewConversationSummaryRepo(db)
	taskRepo := service.NewDelayedTaskRepo(db)
	stateRepo := service.NewPostProcessStateRepo(db)
	mock := &historyTestLLM{
		defaultReply: opts.defaultReply,
		chatSteps:    append([]historyChatStep(nil), opts.chatSteps...),
		syncSteps:    append([]historySyncStep(nil), opts.syncSteps...),
	}
	reg := tool.NewRegistry()
	reg.Register(tool.NewDatetimeTool())
	reg.Register(tool.NewCalculatorTool())
	pb := promptbuilder.NewPromptBuilder("BASE-SYSTEM", reg, nil, false)
	keepTokens := opts.keepTokens
	if keepTokens == 0 {
		keepTokens = 20
	}
	maxOutput := opts.maxOutput
	if maxOutput == 0 {
		maxOutput = 2048
	}
	idleMinutes := opts.idleMinutes
	if idleMinutes == 0 {
		idleMinutes = 30
	}
	cron := agent.NewCronRunner(&agent.CronRunnerConfig{
		DelayedTaskRepo:         taskRepo,
		IdlePostprocessMinutes:  idleMinutes,
		BackgroundTasksDisabled: opts.backgroundDisabled,
	})
	threshold := opts.threshold
	if threshold == 0 && !opts.thresholdExplicit {
		threshold = 100000
	}
	onChatEnd := func(userID, convID string) {
		if opts.onChatEnd != nil {
			opts.onChatEnd(userID, convID)
			return
		}
		if opts.backgroundDisabled {
			return
		}
		cron.ScheduleConversationIdle(userID, convID)
	}
	orch := agent.New(&agent.OrchestratorConfig{
		FlashClient:   mock,
		Registry:      reg,
		PromptBuilder: pb,
		MsgRepo:       msgRepo,
		ConvRepo:      convRepo,
		CompRepo:      compRepo,

		CompactionThresholdTokens: threshold,
		CompactionKeepTokens:      keepTokens,
		CompactionMaxOutputTokens: maxOutput,
		BackgroundTasksDisabled:   !opts.backgroundEnabled,
		WorkerRoleRepo:            service.NewWorkerRoleRepo(db),
		OnChatEnd:                 onChatEnd,
	})
	cfg := &config.Config{
		Chat: config.ChatConfig{
			IdlePostprocessMinutes: idleMinutes,
			HistoryRounds:          10,
			RecentUserMsgs:         3,
			MaxWindowRounds:        800,
			ImageReplayRounds:      0,
		},
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("user_id", "u1")
		c.Next()
	})
	runtime := service.NewConversationRuntime()
	r.POST("/api/chat", chat(orch, cfg, convRepo, msgRepo, nil, nil, runtime))
	r.POST("/api/conversations/:id/compact", compactConversation(orch, convRepo, nil, runtime))
	r.PATCH("/api/conversations/:id/ephemeral", updateConversationEphemeral(convRepo, func(userID, convID string) {
		if opts.patchNotify != nil {
			opts.patchNotify(userID, convID)
			return
		}
		if opts.backgroundDisabled {
			return
		}
		cron.ScheduleConversationIdle(userID, convID)
	}))
	r.GET("/api/conversations/:id/messages", getMessages(convRepo, msgRepo, nil, nil))
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return &historyHarness{
		t: t, db: db, mock: mock, orch: orch, convRepo: convRepo, msgRepo: msgRepo,
		compRepo: compRepo, summaryRepo: summaryRepo, taskRepo: taskRepo, stateRepo: stateRepo,
		server: srv, client: &http.Client{Timeout: 20 * time.Second}, cfg: cfg,
	}
}

type historySSEFrame struct {
	ID    int64
	Event string
	Data  string
}

type historyChatHTTPResponse struct {
	StatusCode  int
	ContentType string
	Body        string
	Frames      []historySSEFrame
}

func parseHistorySSE(raw string) []historySSEFrame {
	raw = strings.ReplaceAll(raw, "\r\n", "\n")
	var frames []historySSEFrame
	for _, block := range strings.Split(raw, "\n\n") {
		if strings.TrimSpace(block) == "" {
			continue
		}
		var f historySSEFrame
		var dataLines []string
		for _, line := range strings.Split(block, "\n") {
			switch {
			case strings.HasPrefix(line, ":"):
				continue
			case strings.HasPrefix(line, "id: "):
				f.ID, _ = strconv.ParseInt(strings.TrimSpace(strings.TrimPrefix(line, "id: ")), 10, 64)
			case strings.HasPrefix(line, "event: "):
				f.Event = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				dataLines = append(dataLines, strings.TrimPrefix(line, "data: "))
			case strings.HasPrefix(line, "data:"):
				dataLines = append(dataLines, strings.TrimPrefix(line, "data:"))
			}
		}
		if f.Event != "" {
			f.Data = strings.Join(dataLines, "\n")
			frames = append(frames, f)
		}
	}
	return frames
}

func (h *historyHarness) postChat(convID, message string) historyChatHTTPResponse {
	h.t.Helper()
	body, _ := json.Marshal(map[string]string{"conversation_id": convID, "message": message})
	resp, err := h.client.Post(h.server.URL+"/api/chat", "application/json", bytes.NewReader(body))
	if err != nil {
		h.t.Fatalf("POST /api/chat: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatalf("read chat response: %v", err)
	}
	out := historyChatHTTPResponse{
		StatusCode:  resp.StatusCode,
		ContentType: resp.Header.Get("Content-Type"),
		Body:        string(raw),
	}
	if strings.HasPrefix(out.ContentType, "text/event-stream") {
		out.Frames = parseHistorySSE(out.Body)
	}
	return out
}

func (h *historyHarness) postCompact(convID string) (int, string) {
	h.t.Helper()
	resp, err := h.client.Post(h.server.URL+"/api/conversations/"+convID+"/compact", "application/json", strings.NewReader("{}"))
	if err != nil {
		h.t.Fatalf("POST compact: %v", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		h.t.Fatalf("read compact response: %v", err)
	}
	return resp.StatusCode, string(raw)
}

func requireHistorySSESuccess(t *testing.T, resp historyChatHTTPResponse, convID, wantReply string) ([]historySSEFrame, string, map[string]any) {
	t.Helper()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("chat should 200 SSE, got %d body=%s", resp.StatusCode, resp.Body)
	}
	if !strings.HasPrefix(resp.ContentType, "text/event-stream") {
		t.Fatalf("chat Content-Type = %q, want text/event-stream; body=%s", resp.ContentType, resp.Body)
	}
	var sawMeta, sawDone bool
	var reply strings.Builder
	var donePayload map[string]any
	for _, f := range resp.Frames {
		switch f.Event {
		case "meta":
			sawMeta = true
			var m map[string]string
			if err := json.Unmarshal([]byte(f.Data), &m); err != nil {
				t.Fatalf("parse meta frame: %v data=%q", err, f.Data)
			}
			if m["turn_id"] == "" || m["conversation_id"] != convID {
				t.Fatalf("meta payload wrong: %+v", m)
			}
		case "message":
			var m struct {
				Delta string `json:"delta"`
			}
			if err := json.Unmarshal([]byte(f.Data), &m); err != nil {
				t.Fatalf("parse message frame: %v data=%q", err, f.Data)
			}
			reply.WriteString(m.Delta)
		case "done":
			sawDone = true
			if err := json.Unmarshal([]byte(f.Data), &donePayload); err != nil {
				t.Fatalf("parse done frame: %v data=%q", err, f.Data)
			}
		case "error":
			t.Fatalf("success SSE must not contain error frame: %s", f.Data)
		}
	}
	if !sawMeta || !sawDone || reply.String() != wantReply {
		t.Fatalf("SSE frames wrong: meta=%v done=%v reply=%q want=%q frames=%+v", sawMeta, sawDone, reply.String(), wantReply, resp.Frames)
	}
	return resp.Frames, reply.String(), donePayload
}

func (h *historyHarness) seedConversation(convID string) {
	h.t.Helper()
	if err := h.convRepo.Create(context.Background(), &model.Conversation{
		ID: convID, UserID: "u1", Title: "历史测试", Mode: "work",
	}); err != nil {
		h.t.Fatalf("seed conversation %s: %v", convID, err)
	}
}

func (h *historyHarness) seedMessage(m model.Message) *model.Message {
	h.t.Helper()
	if m.Status == 0 {
		m.Status = model.MsgStatusNormal
	}
	if m.UserID == "" {
		m.UserID = "u1"
	}
	if err := h.msgRepo.Create(context.Background(), &m); err != nil {
		h.t.Fatalf("seed message %s: %v", m.ID, err)
	}
	return &m
}

func (h *historyHarness) seedRound(convID string, idx int, at time.Time, userText, assistantText string) (string, string) {
	h.t.Helper()
	return h.seedRoundWithUserExtra(convID, idx, at, userText, assistantText, nil)
}

func (h *historyHarness) seedRoundWithUserExtra(convID string, idx int, at time.Time, userText, assistantText string, mutate func(*model.Message)) (string, string) {
	h.t.Helper()
	uid := fmt.Sprintf("%s-u%d", convID, idx)
	aid := fmt.Sprintf("%s-a%d", convID, idx)
	um := model.Message{
		ID: uid, ConversationID: convID, UserID: "u1", Role: "user", Content: userText,
		Status: model.MsgStatusNormal, CreatedAt: at,
	}
	if mutate != nil {
		mutate(&um)
	}
	h.seedMessage(um)
	h.seedMessage(model.Message{
		ID: aid, ConversationID: convID, UserID: "u1", Role: "assistant", Content: assistantText,
		Status: model.MsgStatusNormal, CreatedAt: at.Add(time.Second),
	})
	return uid, aid
}

func (h *historyHarness) seedCompaction(c model.ConversationCompaction) *model.ConversationCompaction {
	h.t.Helper()
	if err := h.compRepo.Create(context.Background(), &c); err != nil {
		h.t.Fatalf("seed compaction %s: %v", c.ID, err)
	}
	return &c
}

func (h *historyHarness) seedSummary(s model.ConversationSummary) {
	h.t.Helper()
	if s.Status == "" {
		s.Status = "active"
	}
	if err := h.summaryRepo.Create(context.Background(), &s); err != nil {
		h.t.Fatalf("seed summary %s: %v", s.ID, err)
	}
}

func (h *historyHarness) latestMessage(convID, role string) *model.Message {
	h.t.Helper()
	var m model.Message
	if err := h.db.Where("conversation_id = ? AND role = ?", convID, role).Order("created_at DESC, id DESC").First(&m).Error; err != nil {
		h.t.Fatalf("latest %s message: %v", role, err)
	}
	return &m
}

func (h *historyHarness) count(modelAny any, where string, args ...any) int64 {
	h.t.Helper()
	var n int64
	q := h.db.Model(modelAny)
	if where != "" {
		q = q.Where(where, args...)
	}
	if err := q.Count(&n).Error; err != nil {
		h.t.Fatalf("count: %v", err)
	}
	return n
}

func requireHistoryUserExtra(t *testing.T, m *model.Message) *agent.MsgExtra {
	t.Helper()
	extra, err := agent.ReadMsgExtra(m)
	if err != nil {
		t.Fatalf("ReadMsgExtra: %v", err)
	}
	if extra.WindowSize != 0 || extra.SessionStartMsgID != "" {
		t.Fatalf("new user message must not write legacy window fields: %+v", extra)
	}
	if extra.EnvelopeV != 1 {
		t.Fatalf("envelope_v = %d, want 1", extra.EnvelopeV)
	}
	if extra.ResourceInject != nil {
		t.Fatalf("resource_inject should be empty, got %+v", extra.ResourceInject)
	}
	return extra
}

func requireHistoryBlockOrder(t *testing.T, s string, blocks ...string) {
	t.Helper()
	last := -1
	for _, block := range blocks {
		idx := strings.Index(s, block)
		if idx < 0 {
			t.Fatalf("content missing %q:\n%s", block, s)
		}
		if idx <= last {
			t.Fatalf("block %q order wrong (idx=%d last=%d):\n%s", block, idx, last, s)
		}
		last = idx
	}
}

func (h *historyHarness) patchEphemeral(convID string, ephemeral bool) (int, string) {
	h.t.Helper()
	body, _ := json.Marshal(map[string]bool{"ephemeral": ephemeral})
	req, err := http.NewRequest(http.MethodPatch, h.server.URL+"/api/conversations/"+convID+"/ephemeral", bytes.NewReader(body))
	if err != nil {
		h.t.Fatalf("create patch request: %v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := h.client.Do(req)
	if err != nil {
		h.t.Fatalf("PATCH ephemeral: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func (h *historyHarness) getMessages(convID string) (int, string) {
	h.t.Helper()
	resp, err := h.client.Get(h.server.URL + "/api/conversations/" + convID + "/messages")
	if err != nil {
		h.t.Fatalf("GET messages: %v", err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

func TestContextCompaction_NoCompactionFullHistoryAndIdleQueue(t *testing.T) {
	h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "全量回复", idleMinutes: 1})
	convID := "c-ctx-01"
	h.seedConversation(convID)
	base := time.Now().Add(-3 * time.Hour)
	for i := 1; i <= 5; i++ {
		h.seedRound(convID, i, base.Add(time.Duration(i)*30*time.Minute), fmt.Sprintf("问题%d", i), fmt.Sprintf("回答%d", i))
	}
	resp := h.postChat(convID, "最新问题")
	requireHistorySSESuccess(t, resp, convID, "全量回复")
	chatReqs, _, _, _ := h.mock.snapshot()
	if len(chatReqs) != 1 {
		t.Fatalf("expected 1 chat req, got %d", len(chatReqs))
	}
	msgs := chatReqs[0].Messages
	if len(msgs) != 11 { // 5 rounds * 2 + current user
		t.Fatalf("no-compaction history should contain all messages, got %d: %+v", len(msgs), msgs)
	}
	joined := ""
	for _, m := range msgs[:10] {
		joined += m.Content + "\n"
	}
	for _, want := range []string{"问题1", "回答1", "问题5", "回答5"} {
		if !strings.Contains(joined, want) {
			t.Fatalf("history missing %q:\n%s", want, joined)
		}
	}
	current := msgs[len(msgs)-1].Content
	if strings.Contains(current, "<recent") || strings.Contains(current, "<summaries") {
		t.Fatalf("current user must not inject recent/summaries:\n%s", current)
	}
	userMsg := h.latestMessage(convID, "user")
	requireHistoryUserExtra(t, userMsg)

	tasks, err := h.taskRepo.FindPendingByUserAndType(context.Background(), "u1", model.DelayedTaskTypeConversationIdle)
	if err != nil {
		t.Fatalf("find idle tasks: %v", err)
	}
	if len(tasks) != 1 {
		t.Fatalf("expected 1 conversation_idle task, got %d", len(tasks))
	}
	meta, err := tasks[0].ParseMeta()
	if err != nil || meta.ConvID != convID || meta.LastMsgID != "" {
		t.Fatalf("idle task meta wrong: %+v err=%v", meta, err)
	}
	diff := tasks[0].ProcessAt.Sub(time.Now())
	if diff < 50*time.Second || diff > 70*time.Second {
		t.Fatalf("idle process_at should be ~1m, got %v", diff)
	}
	firstProcessAt := tasks[0].ProcessAt

	// debounce：再次聊天仍 1 条、process_at 后移
	time.Sleep(20 * time.Millisecond)
	resp2 := h.postChat(convID, "第二问")
	requireHistorySSESuccess(t, resp2, convID, "全量回复")
	tasks2, _ := h.taskRepo.FindPendingByUserAndType(context.Background(), "u1", model.DelayedTaskTypeConversationIdle)
	if len(tasks2) != 1 {
		t.Fatalf("debounce should keep 1 task, got %d", len(tasks2))
	}
	if !tasks2[0].ProcessAt.After(firstProcessAt) {
		t.Fatalf("debounce should push process_at later: %v vs %v", tasks2[0].ProcessAt, firstProcessAt)
	}
}

func TestContextCompaction_CheckpointAndCompactEndpoint(t *testing.T) {
	h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "压缩回复", keepTokens: 5})
	convID := "c-ctx-02"
	h.seedConversation(convID)
	base := time.Now().Add(-30 * time.Minute)
	u1, a1 := h.seedRound(convID, 1, base, "旧问题一", "旧回答一")
	h.seedRound(convID, 2, base.Add(5*time.Minute), "旧问题二", "旧回答二")
	keep := u1
	h.seedCompaction(model.ConversationCompaction{
		ID: "cmp-ctx-02", ConversationID: convID, Summary: "已有压缩摘要",
		KeepFromMsgID: &keep, ThroughMsgID: a1, TriggerMode: model.CompactionTriggerAuto,
		TokensAfter: 10, Model: "m", CreatedAt: base.Add(2 * time.Minute),
	})
	// 旧摘要表不可读也不影响（主上下文不再读取 ConversationSummary）
	if err := h.db.Migrator().DropTable(&model.ConversationSummary{}); err != nil {
		t.Fatalf("drop summaries: %v", err)
	}
	resp := h.postChat(convID, "压缩后的新问题")
	requireHistorySSESuccess(t, resp, convID, "压缩回复")
	chatReqs, _, _, _ := h.mock.snapshot()
	msgs := chatReqs[0].Messages
	if len(msgs) < 2 || !strings.HasPrefix(msgs[0].Content, "<conversation-checkpoint>") {
		t.Fatalf("checkpoint history wrong: %+v", msgs)
	}
	if !strings.Contains(msgs[0].Content, "已有压缩摘要") {
		t.Fatalf("checkpoint summary missing: %s", msgs[0].Content)
	}
	current := msgs[len(msgs)-1].Content
	if strings.Contains(current, "<recent") || strings.Contains(current, "<summaries") {
		t.Fatalf("checkpoint turn must not inject recent/summaries:\n%s", current)
	}
	requireHistoryUserExtra(t, h.latestMessage(convID, "user"))

	// 手动压缩端点 + 下一轮走 checkpoint
	conv2 := "c-ctx-02b"
	h.seedConversation(conv2)
	base2 := time.Now().Add(-20 * time.Minute)
	h.seedRound(conv2, 1, base2, "手工旧问题一 "+strings.Repeat("内容", 40), "手工旧回答一 "+strings.Repeat("回答", 40))
	h.seedRound(conv2, 2, base2.Add(5*time.Minute), "手工旧问题二 "+strings.Repeat("内容", 40), "手工旧回答二 "+strings.Repeat("回答", 40))
	h.mock.mu.Lock()
	h.mock.syncSteps = append(h.mock.syncSteps, historySyncStep{reply: historyOKSummary("手动压缩摘要")})
	h.mock.mu.Unlock()
	status, body := h.postCompact(conv2)
	if status != http.StatusOK {
		t.Fatalf("manual compact should 200, got %d body=%s", status, body)
	}
	if h.count(&model.ConversationCompaction{}, "conversation_id = ?", conv2) != 1 {
		t.Fatalf("manual compact should create compaction row")
	}
	resp2 := h.postChat(conv2, "压缩后的追问")
	requireHistorySSESuccess(t, resp2, conv2, "压缩回复")
	chatReqs2, _, _, _ := h.mock.snapshot()
	lastReq := chatReqs2[len(chatReqs2)-1]
	if !strings.HasPrefix(lastReq.Messages[0].Content, "<conversation-checkpoint>") || !strings.Contains(lastReq.Messages[0].Content, "手动压缩摘要") {
		t.Fatalf("next turn should use new checkpoint: %.200s", lastReq.Messages[0].Content)
	}
	requireHistoryUserExtra(t, h.latestMessage(conv2, "user"))
}

func TestContextCompaction_OverflowInterface(t *testing.T) {
	for _, tc := range []struct {
		name              string
		threshold         int
		thresholdExplicit bool
		backgroundEnabled bool
	}{
		{name: "default_threshold", threshold: 100000, thresholdExplicit: true, backgroundEnabled: false},
		{name: "threshold_zero_disables_auto_but_overflow_works", threshold: 0, thresholdExplicit: true, backgroundEnabled: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHistoryHarness(t, historyHarnessOpts{
				defaultReply:      "非预期",
				keepTokens:        5,
				threshold:         tc.threshold,
				thresholdExplicit: tc.thresholdExplicit,
				backgroundEnabled: tc.backgroundEnabled,
				chatSteps: []historyChatStep{
					{err: errors.New("maximum context length exceeded")},
					{reply: "溢出恢复成功"},
				},
				syncSteps: []historySyncStep{{reply: historyOKSummary("溢出摘要")}},
			})
			convID := "c-ctx-ovf-" + tc.name
			h.seedConversation(convID)
			base := time.Now().Add(-15 * time.Minute)
			h.seedRound(convID, 1, base, "旧问题一 "+strings.Repeat("内容", 30), "旧回答一 "+strings.Repeat("回答", 30))
			h.seedRound(convID, 2, base.Add(2*time.Minute), "旧问题二 "+strings.Repeat("内容", 30), "旧回答二 "+strings.Repeat("回答", 30))

			resp := h.postChat(convID, "溢出后的当前问题")
			requireHistorySSESuccess(t, resp, convID, "溢出恢复成功")
			chatReqs, syncReqs, _, _ := h.mock.snapshot()
			if len(syncReqs) < 1 {
				t.Fatalf("overflow should trigger sync summary compaction")
			}
			if len(chatReqs) < 2 {
				t.Fatalf("overflow should retry Chat once, got %d chat calls", len(chatReqs))
			}
			retried := chatReqs[len(chatReqs)-1]
			if len(retried.Messages) == 0 || !strings.HasPrefix(retried.Messages[0].Content, "<conversation-checkpoint>") {
				t.Fatalf("retry should start with checkpoint: %+v", retried.Messages)
			}
			if h.count(&model.ConversationCompaction{}, "conversation_id = ?", convID) != 1 {
				t.Fatalf("overflow should create compaction row")
			}
		})
	}
}

func TestContextCompaction_IdlePatchEphemeralAndEdgeCases(t *testing.T) {
	h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "切换回复", idleMinutes: 1})
	convID := "c-ctx-03"
	h.seedConversation(convID)
	resp := h.postChat(convID, "第一问")
	requireHistorySSESuccess(t, resp, convID, "切换回复")
	tasks, _ := h.taskRepo.FindPendingByUserAndType(context.Background(), "u1", model.DelayedTaskTypeConversationIdle)
	if len(tasks) != 1 {
		t.Fatalf("expected 1 idle task, got %d", len(tasks))
	}
	firstProcessAt := tasks[0].ProcessAt

	time.Sleep(20 * time.Millisecond)
	status, body := h.patchEphemeral(convID, true)
	if status != http.StatusOK || !strings.Contains(body, `"ephemeral":true`) {
		t.Fatalf("PATCH ephemeral=true failed: %d %s", status, body)
	}
	tasks2, _ := h.taskRepo.FindPendingByUserAndType(context.Background(), "u1", model.DelayedTaskTypeConversationIdle)
	if len(tasks2) != 1 || !tasks2[0].ProcessAt.After(firstProcessAt) {
		t.Fatalf("PATCH ephemeral=true should debounce existing task: %+v", tasks2)
	}
	debouncedAt := tasks2[0].ProcessAt

	time.Sleep(20 * time.Millisecond)
	status, body = h.patchEphemeral(convID, false)
	if status != http.StatusOK || !strings.Contains(body, `"ephemeral":false`) {
		t.Fatalf("PATCH ephemeral=false failed: %d %s", status, body)
	}
	tasks3, _ := h.taskRepo.FindPendingByUserAndType(context.Background(), "u1", model.DelayedTaskTypeConversationIdle)
	if len(tasks3) != 1 || tasks3[0].ProcessAt.After(debouncedAt) {
		t.Fatalf("PATCH ephemeral=false must not schedule/debounce: %+v", tasks3)
	}

	// 空历史新会话首条
	emptyConv := "c-ctx-empty"
	h.seedConversation(emptyConv)
	respEmpty := h.postChat(emptyConv, "首条消息")
	requireHistorySSESuccess(t, respEmpty, emptyConv, "切换回复")
	if h.count(&model.Message{}, "conversation_id = ? AND role = ?", emptyConv, "user") != 1 ||
		h.count(&model.Message{}, "conversation_id = ? AND role = ?", emptyConv, "assistant") != 1 {
		t.Fatalf("new conversation should persist user+assistant")
	}
	requireHistoryUserExtra(t, h.latestMessage(emptyConv, "user"))

	// 软删会话仍按现有契约 200 + 落库 + 入队
	delConv := "c-ctx-deleted"
	h.seedConversation(delConv)
	if err := h.db.Model(&model.Conversation{}).Where("id = ?", delConv).Update("is_deleted", true).Error; err != nil {
		t.Fatalf("soft delete conv: %v", err)
	}
	respDel := h.postChat(delConv, "软删后的消息")
	requireHistorySSESuccess(t, respDel, delConv, "切换回复")
	if h.count(&model.Message{}, "conversation_id = ? AND role = ?", delConv, "user") != 1 {
		t.Fatalf("soft-deleted conversation should still persist user message per current contract")
	}
	delTasks, _ := h.taskRepo.FindPendingByUserAndType(context.Background(), "u1", model.DelayedTaskTypeConversationIdle)
	foundDel := false
	for _, task := range delTasks {
		if meta, err := task.ParseMeta(); err == nil && meta.ConvID == delConv {
			foundDel = true
		}
	}
	if !foundDel {
		t.Fatalf("soft-deleted conversation chat should enqueue idle task")
	}

	// 新消息 extra 无旧窗口字段
	newUser := h.latestMessage(convID, "user")
	if newUser.Extra != nil && strings.Contains(*newUser.Extra, "window_size") {
		t.Fatalf("new message extra must not contain window_size: %s", *newUser.Extra)
	}
	// 消息接口：旧消息 extra 含旧窗口字段仍可返回
	legacyExtra := `{"window_size":3,"session_start_msg_id":"old"}`
	h.seedMessage(model.Message{ID: "legacy-msg", ConversationID: convID, UserID: "u1", Role: "user", Content: "旧消息", Status: model.MsgStatusNormal, Extra: &legacyExtra})
	status, body = h.getMessages(convID)
	if status != http.StatusOK || !strings.Contains(body, "window_size") {
		t.Fatalf("messages endpoint should keep old extra compatible: %d %s", status, body)
	}
}
