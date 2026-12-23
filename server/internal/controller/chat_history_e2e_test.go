package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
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
	defaultReply string
	chatSteps    []historyChatStep
	syncSteps    []historySyncStep
	keepTokens   int
	maxOutput    int
	threshold    int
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
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ConversationCompaction{}, &model.ConversationSummary{}, &model.WorkerRole{}); err != nil {
		t.Fatalf("migrate history db: %v", err)
	}
	convRepo := service.NewConversationRepo(db)
	msgRepo := service.NewMessageRepo(db)
	compRepo := service.NewConversationCompactionRepo(db)
	summaryRepo := service.NewConversationSummaryRepo(db)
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
	threshold := opts.threshold
	if threshold == 0 {
		threshold = 100000
	}
	orch := agent.New(&agent.OrchestratorConfig{
		FlashClient:               mock,
		Registry:                  reg,
		PromptBuilder:             pb,
		MsgRepo:                   msgRepo,
		ConvRepo:                  convRepo,
		CompRepo:                  compRepo,
		SummaryRepo:               summaryRepo,
		CompactionThresholdTokens: threshold,
		CompactionKeepTokens:      keepTokens,
		CompactionMaxOutputTokens: maxOutput,
		BackgroundTasksDisabled:   true,
		WorkerRoleRepo:            service.NewWorkerRoleRepo(db),
	})
	cfg := &config.Config{
		Chat: config.ChatConfig{
			HistoryRounds:     10,
			RecentUserMsgs:    3,
			MaxWindowRounds:   800,
			SessionGapMinutes: 30,
			ImageReplayRounds: 0,
		},
	}
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Set("user_id", "u1")
		c.Next()
	})
	r.POST("/api/chat", chat(orch, cfg, convRepo, msgRepo, nil, nil))
	r.POST("/api/conversations/:id/compact", compactConversation(orch, convRepo, nil))
	srv := httptest.NewServer(r)
	t.Cleanup(srv.Close)
	return &historyHarness{
		t: t, db: db, mock: mock, orch: orch, convRepo: convRepo, msgRepo: msgRepo,
		compRepo: compRepo, summaryRepo: summaryRepo, server: srv,
		client: &http.Client{Timeout: 20 * time.Second}, cfg: cfg,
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

func requireHistoryUserExtra(t *testing.T, m *model.Message, wantWindow int, wantSessionStart string) *agent.MsgExtra {
	t.Helper()
	extra, err := agent.ReadMsgExtra(m)
	if err != nil {
		t.Fatalf("ReadMsgExtra: %v", err)
	}
	if extra.WindowSize != wantWindow {
		t.Fatalf("window_size = %d, want %d", extra.WindowSize, wantWindow)
	}
	if extra.SessionStartMsgID != wantSessionStart {
		t.Fatalf("session_start_msg_id = %q, want %q", extra.SessionStartMsgID, wantSessionStart)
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

func TestChatHistory_NoCompactionGapSummaryRecentAndSSEContract(t *testing.T) {
	h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "合成回复-01"})
	convID := "c-api-01"
	h.seedConversation(convID)
	base := time.Now().Add(-3 * time.Hour)
	h.seedRound(convID, 1, base, "很早的问题1", "很早的回答1")
	h.seedRound(convID, 2, base.Add(time.Minute), "问题2", "回答2")
	h.seedRound(convID, 3, base.Add(2*time.Minute), "问题3", "回答3")
	h.seedRound(convID, 4, base.Add(3*time.Minute), "问题4-用户原文", "回答4")
	h.seedSummary(model.ConversationSummary{
		ID: "sum-api01", ConversationID: convID, UserID: "u1", SummaryText: "存量导航摘要-01",
		Status: "active", CreatedAt: time.Now().Add(-2 * time.Hour),
	})
	beforeMsgs := h.count(&model.Message{}, "conversation_id = ?", convID)
	beforeSummaries := h.count(&model.ConversationSummary{}, "conversation_id = ?", convID)

	resp := h.postChat(convID, "当前新问题")
	requireHistorySSESuccess(t, resp, convID, "合成回复-01")

	chatReqs, _, chatCalls, _ := h.mock.snapshot()
	if chatCalls != 1 || len(chatReqs) != 1 {
		t.Fatalf("expected 1 chat request, got calls=%d reqs=%d", chatCalls, len(chatReqs))
	}
	req := chatReqs[0]
	if req.SystemPrompt == "" || len(req.Tools) == 0 {
		t.Fatalf("system prompt/tools must be non-empty: prompt=%q tools=%d", req.SystemPrompt, len(req.Tools))
	}
	if len(req.Messages) != 1 || req.Messages[0].Role != "user" {
		t.Fatalf("no-compaction gap request must only carry current user message, got %+v", req.Messages)
	}
	content := req.Messages[0].Content
	for _, want := range []string{
		"<summaries", "存量导航摘要-01",
		"<recent", "问题2", "回答2", "问题3", "回答3", "问题4-用户原文", "回答4",
		"<current_datetime>", "<user_query>当前新问题</user_query>",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("current user content missing %q:\n%s", want, content)
		}
	}
	if !strings.Contains(content, "存量导航级摘要") || !strings.Contains(content, agentDescFallback()) ||
		strings.Contains(content, "所有会话") || strings.Contains(content, "get_summary") {
		t.Errorf("fallback summary description wrong:\n%s", content)
	}
	if strings.Contains(content, "很早的问题1") || strings.Contains(content, "很早的回答1") {
		t.Errorf("recent injection should only include last 3 rounds:\n%s", content)
	}
	requireHistoryBlockOrder(t, content, "<summaries", "<recent", "<current_datetime>", "<user_query>")
	requireHistoryBlockOrder(t, content, "<recent", "<current_datetime>", "<user_query>")

	userMsg := h.latestMessage(convID, "user")
	if userMsg.Content != "当前新问题" {
		t.Fatalf("persisted user content = %q", userMsg.Content)
	}
	if userMsg.XMLContext == nil || *userMsg.XMLContext != content {
		t.Fatalf("persisted user xml_context mismatch request:\nreq=%s\ndb=%s", content, derefHistoryXML(userMsg.XMLContext))
	}
	extra := requireHistoryUserExtra(t, userMsg, 1, userMsg.ID)
	if !strings.Contains(*userMsg.XMLContext, "<summaries") || !strings.Contains(*userMsg.XMLContext, "<recent ") {
		t.Fatalf("persisted xml_context missing blocks:\n%s", *userMsg.XMLContext)
	}
	_ = extra
	assistantMsg := h.latestMessage(convID, "assistant")
	if assistantMsg.Content != "合成回复-01" {
		t.Fatalf("persisted assistant content = %q", assistantMsg.Content)
	}
	if h.count(&model.Message{}, "conversation_id = ?", convID) != beforeMsgs+2 {
		t.Fatalf("expected user+assistant persisted")
	}
	if h.count(&model.ConversationSummary{}, "conversation_id = ?", convID) != beforeSummaries {
		t.Fatalf("conversation_summaries rows must stay unchanged")
	}
	if h.count(&model.ConversationCompaction{}, "conversation_id = ?", convID) != 0 {
		t.Fatalf("no compaction row should be written")
	}
	// done 帧的 message_id / user_message_id 与落库行一致（T-API-12）
	var done map[string]any
	for _, f := range resp.Frames {
		if f.Event == "done" {
			_ = json.Unmarshal([]byte(f.Data), &done)
			break
		}
	}
	if done["conversation_id"] != convID || done["user_message_id"] != userMsg.ID || done["message_id"] != assistantMsg.ID {
		t.Fatalf("done payload ids mismatch: %+v user=%s assistant=%s", done, userMsg.ID, assistantMsg.ID)
	}
}

func derefHistoryXML(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func TestChatHistory_NoCompactionGapSummaryVariants(t *testing.T) {
	base := time.Now().Add(-2 * time.Hour)
	seedRecent := func(h *historyHarness, convID string) {
		h.seedConversation(convID)
		h.seedRound(convID, 1, base, "旧问题一", "旧回答一")
		h.seedRound(convID, 2, base.Add(time.Minute), "旧问题二", "旧回答二")
	}
	cases := []struct {
		name        string
		seedSummary func(h *historyHarness, convID string)
		wantSummary bool
	}{
		{
			name: "no summary, superseded only, blank active all skip",
			seedSummary: func(h *historyHarness, convID string) {
				h.seedSummary(model.ConversationSummary{
					ID: "sum-sup", ConversationID: convID, UserID: "u1", SummaryText: "superseded 摘要",
					Status: "superseded", CreatedAt: time.Now().Add(-time.Hour),
				})
				h.seedSummary(model.ConversationSummary{
					ID: "sum-blank", ConversationID: convID, UserID: "u1", SummaryText: "   \n ",
					Status: "active", CreatedAt: time.Now().Add(-30 * time.Minute),
				})
			},
			wantSummary: false,
		},
		{
			name: "five days old active summary still injected",
			seedSummary: func(h *historyHarness, convID string) {
				h.seedSummary(model.ConversationSummary{
					ID: "sum-5d", ConversationID: convID, UserID: "u1", SummaryText: "五天前存量摘要-API03",
					Status: "active", CreatedAt: time.Now().Add(-5 * 24 * time.Hour),
				})
			},
			wantSummary: true,
		},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "变体回复"})
			convID := fmt.Sprintf("c-api-02-%d", i)
			seedRecent(h, convID)
			tc.seedSummary(h, convID)
			beforeSummaries := h.count(&model.ConversationSummary{}, "conversation_id = ?", convID)
			resp := h.postChat(convID, "断档新问题")
			requireHistorySSESuccess(t, resp, convID, "变体回复")
			chatReqs, _, _, _ := h.mock.snapshot()
			content := chatReqs[0].Messages[0].Content
			if !strings.Contains(content, "<recent ") || !strings.Contains(content, "旧问题二") {
				t.Fatalf("recent should be injected:\n%s", content)
			}
			if tc.wantSummary {
				if !strings.Contains(content, "<summaries") || !strings.Contains(content, "五天前存量摘要-API03") {
					t.Fatalf("old active summary should be injected regardless of 3-day window:\n%s", content)
				}
				if !strings.Contains(content, agentDescFallback()) {
					t.Fatalf("fallback description missing:\n%s", content)
				}
				requireHistoryBlockOrder(t, content, "<summaries", "<recent", "<current_datetime>")
			} else if strings.Contains(content, "<summaries") {
				t.Fatalf("no summary should render empty summaries block:\n%s", content)
			}
			userMsg := h.latestMessage(convID, "user")
			requireHistoryUserExtra(t, userMsg, 1, userMsg.ID)
			if h.count(&model.ConversationSummary{}, "conversation_id = ?", convID) != beforeSummaries {
				t.Fatalf("conversation_summaries rows must not change")
			}
		})
	}
}

func agentDescFallback() string {
	return "本会话更早对话的存量导航级摘要（只记话题方向、不含事实细节，可能已过时；具体以最近对话与用户最新陈述为准）"
}

func TestChatHistory_NoCompactionGapFollowUpContinuousReplay(t *testing.T) {
	h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "连续回复"})
	convID := "c-api-04"
	h.seedConversation(convID)
	base := time.Now().Add(-2 * time.Hour)
	h.seedRound(convID, 1, base, "旧种子问题", "旧种子回答")
	h.seedSummary(model.ConversationSummary{
		ID: "sum-api04", ConversationID: convID, UserID: "u1", SummaryText: "存量摘要-04",
		Status: "active", CreatedAt: base,
	})
	resp1 := h.postChat(convID, "第一轮新问题")
	requireHistorySSESuccess(t, resp1, convID, "连续回复")
	chatReqs, _, _, _ := h.mock.snapshot()
	firstContent := chatReqs[0].Messages[0].Content
	if !strings.Contains(firstContent, "存量摘要-04") || !strings.Contains(firstContent, "<recent ") {
		t.Fatalf("first turn missing summary/recent:\n%s", firstContent)
	}
	firstUser := h.latestMessage(convID, "user")
	requireHistoryUserExtra(t, firstUser, 1, firstUser.ID)
	if firstUser.XMLContext == nil {
		t.Fatal("first user xml_context nil")
	}
	frozen := *firstUser.XMLContext

	resp2 := h.postChat(convID, "第二轮追问")
	requireHistorySSESuccess(t, resp2, convID, "连续回复")
	chatReqs, _, _, _ = h.mock.snapshot()
	if len(chatReqs) != 2 {
		t.Fatalf("expected 2 chat requests, got %d", len(chatReqs))
	}
	msgs2 := chatReqs[1].Messages
	if len(msgs2) < 4 {
		t.Fatalf("second turn should replay history incl first turn, got %+v", msgs2)
	}
	var sawFrozen, sawAssistant bool
	for i := range msgs2 {
		if msgs2[i].Role == "user" && msgs2[i].Content == frozen {
			sawFrozen = true
			for j := i + 1; j < len(msgs2); j++ {
				if msgs2[j].Role == "assistant" && msgs2[j].Content == "连续回复" {
					sawAssistant = true
					break
				}
			}
		}
	}
	if !sawFrozen || !sawAssistant {
		t.Fatalf("second turn must replay frozen first user XML + assistant: frozen=%v assistant=%v msgs=%+v", sawFrozen, sawAssistant, msgs2)
	}
	current2 := msgs2[len(msgs2)-1].Content
	if strings.Contains(current2, "<summaries") || strings.Contains(current2, "<recent") {
		t.Fatalf("second current user must not fresh inject summaries/recent:\n%s", current2)
	}
	if !strings.Contains(current2, "<user_query>第二轮追问</user_query>") {
		t.Fatalf("second current user query missing:\n%s", current2)
	}
	secondUser := h.latestMessage(convID, "user")
	requireHistoryUserExtra(t, secondUser, 2, firstUser.ID)
	if secondUser.XMLContext == nil || *secondUser.XMLContext != current2 {
		t.Fatalf("second user xml_context mismatch request:\nreq=%s\ndb=%s", current2, derefHistoryXML(secondUser.XMLContext))
	}
	if secondUser.Content != "第二轮追问" {
		t.Fatalf("second user content = %q", secondUser.Content)
	}
	if h.count(&model.ConversationSummary{}, "conversation_id = ?", convID) != 1 {
		t.Fatalf("summary rows must not be created/updated")
	}
}

func TestChatHistory_CompactionGapContinuousAndQuerySpy(t *testing.T) {
	t.Run("gap with checkpoint skips recent/summary queries", func(t *testing.T) {
		h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "压缩会话回复"})
		convID := "c-api-05"
		h.seedConversation(convID)
		base := time.Now().Add(-2 * time.Hour)
		u1, a1 := h.seedRound(convID, 1, base, "压缩前旧问题", "压缩前旧回答")
		u2, a2 := h.seedRound(convID, 2, base.Add(time.Minute), "保留尾段问题", "保留尾段回答")
		h.seedRound(convID, 3, base.Add(2*time.Minute), "through之后问题", "through之后回答")
		_ = u1
		_ = a1
		_ = u2
		keep := u2
		h.seedCompaction(model.ConversationCompaction{
			ID: "cmp-api05", ConversationID: convID, Summary: "压缩摘要-API05",
			KeepFromMsgID: &keep, ThroughMsgID: a2, TriggerMode: model.CompactionTriggerAuto,
			TokensAfter: 100, Model: "m", CreatedAt: base.Add(90 * time.Minute),
		})
		h.seedSummary(model.ConversationSummary{
			ID: "sum-api05", ConversationID: convID, UserID: "u1", SummaryText: "不应注入旧摘要",
			Status: "active", CreatedAt: base,
		})
		var recentCalls, summaryCalls int
		name := "test:spy_recent_and_summary_" + convID
		if err := h.db.Callback().Query().After("gorm:query").Register(name, func(tx *gorm.DB) {
			sql := tx.Statement.SQL.String()
			if tx.Statement.Table == "messages" && strings.Contains(sql, "role = 'user'") && strings.Contains(sql, "LIMIT 3") {
				recentCalls++
				tx.AddError(errors.New("injected ListRecentRounds failure"))
			}
			if tx.Statement.Table == "conversation_summaries" {
				summaryCalls++
				tx.AddError(errors.New("injected GetLatest failure"))
			}
		}); err != nil {
			t.Fatalf("register query spy: %v", err)
		}
		beforeComp := h.count(&model.ConversationCompaction{}, "conversation_id = ?", convID)
		resp := h.postChat(convID, "断档新问题-05")
		if recentCalls != 0 || summaryCalls != 0 {
			t.Fatalf("compaction path must not query ListRecentRounds/GetLatest: recent=%d summary=%d", recentCalls, summaryCalls)
		}
		if err := h.db.Callback().Query().Remove(name); err != nil {
			t.Fatalf("remove query spy: %v", err)
		}
		requireHistorySSESuccess(t, resp, convID, "压缩会话回复")
		chatReqs, _, _, _ := h.mock.snapshot()
		msgs := chatReqs[0].Messages
		if len(msgs) < 3 {
			t.Fatalf("checkpoint history should include checkpoint + after-through messages, got %+v", msgs)
		}
		if msgs[0].Role != "user" || !strings.HasPrefix(msgs[0].Content, "<conversation-checkpoint>") {
			t.Fatalf("first history msg should be checkpoint: %.120s", msgs[0].Content)
		}
		if !strings.Contains(msgs[0].Content, "压缩摘要-API05") || !strings.Contains(msgs[0].Content, "保留尾段问题") ||
			strings.Contains(msgs[0].Content, "压缩前旧问题") {
			t.Fatalf("checkpoint content wrong: %s", msgs[0].Content)
		}
		var sawAfter bool
		for _, m := range msgs {
			if strings.Contains(m.Content, "through之后问题") {
				sawAfter = true
			}
		}
		if !sawAfter {
			t.Fatalf("through-after message missing from history: %+v", msgs)
		}
		current := msgs[len(msgs)-1].Content
		if strings.Contains(current, "<recent") || strings.Contains(current, "<summaries") {
			t.Fatalf("current user with checkpoint must not inject recent/summary:\n%s", current)
		}
		userMsg := h.latestMessage(convID, "user")
		requireHistoryUserExtra(t, userMsg, 1, userMsg.ID)
		if h.count(&model.ConversationCompaction{}, "conversation_id = ?", convID) != beforeComp {
			t.Fatalf("compaction rows must not change on chat")
		}
		if h.count(&model.ConversationSummary{}, "conversation_id = ?", convID) != 1 {
			t.Fatalf("summary rows must not change")
		}
	})

	t.Run("continuous with checkpoint keeps checkpoint and window fields", func(t *testing.T) {
		h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "连续压缩回复"})
		convID := "c-api-06"
		h.seedConversation(convID)
		base := time.Now().Add(-15 * time.Minute)
		u1, a1 := h.seedRound(convID, 1, base, "旧问题", "旧回答")
		_, a2 := h.seedRoundWithUserExtra(convID, 2, base.Add(time.Minute), "最近问题", "最近回答", func(m *model.Message) {
			agent.SetWindowSize(m, 5)
			agent.SetSessionStart(m, "sess-api06")
		})
		_ = u1
		keep := u1
		h.seedCompaction(model.ConversationCompaction{
			ID: "cmp-api06", ConversationID: convID, Summary: "连续会话压缩摘要",
			KeepFromMsgID: &keep, ThroughMsgID: a1, TriggerMode: model.CompactionTriggerAuto,
			TokensAfter: 10, Model: "m", CreatedAt: base.Add(30 * time.Second),
		})
		resp := h.postChat(convID, "连续新问题")
		requireHistorySSESuccess(t, resp, convID, "连续压缩回复")
		chatReqs, _, _, _ := h.mock.snapshot()
		msgs := chatReqs[0].Messages
		if len(msgs) < 2 || !strings.HasPrefix(msgs[0].Content, "<conversation-checkpoint>") ||
			!strings.Contains(msgs[0].Content, "连续会话压缩摘要") {
			t.Fatalf("continuous compaction history wrong: %+v", msgs)
		}
		current := msgs[len(msgs)-1].Content
		if strings.Contains(current, "<recent") || strings.Contains(current, "<summaries") {
			t.Fatalf("continuous compaction current user must not inject blocks:\n%s", current)
		}
		userMsg := h.latestMessage(convID, "user")
		requireHistoryUserExtra(t, userMsg, 6, "sess-api06")
		_ = a2
	})
}

func TestChatHistory_NoCompactionContinuousWindowFallback(t *testing.T) {
	h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "窗口回复"})
	convID := "c-api-07"
	h.seedConversation(convID)
	base := time.Now().Add(-20 * time.Minute)
	h.seedRound(convID, 1, base, "问题一", "回答一")
	h.seedRound(convID, 2, base.Add(4*time.Minute), "问题二", "回答二")
	h.seedRoundWithUserExtra(convID, 3, base.Add(8*time.Minute), "问题三", "回答三", func(m *model.Message) {
		agent.SetWindowSize(m, 3)
		agent.SetSessionStart(m, "sess-api07")
	})
	resp := h.postChat(convID, "连续追问-07")
	requireHistorySSESuccess(t, resp, convID, "窗口回复")
	chatReqs, _, _, _ := h.mock.snapshot()
	msgs := chatReqs[0].Messages
	// 3 轮旧窗口 = 6 条 + 当前 user = 7 条
	if len(msgs) != 7 {
		t.Fatalf("window fallback expected 7 messages, got %d: %+v", len(msgs), msgs)
	}
	joined := ""
	for _, m := range msgs[:6] {
		joined += m.Content + "\n"
	}
	for _, want := range []string{"问题一", "回答一", "问题二", "回答二", "问题三", "回答三"} {
		if !strings.Contains(joined, want) {
			t.Errorf("window history missing %q:\n%s", want, joined)
		}
	}
	current := msgs[len(msgs)-1].Content
	if strings.Contains(current, "<recent") || strings.Contains(current, "<summaries") {
		t.Fatalf("continuous no-compaction current user must not inject recent/summary:\n%s", current)
	}
	userMsg := h.latestMessage(convID, "user")
	requireHistoryUserExtra(t, userMsg, 4, "sess-api07")
}

func TestChatHistory_ComputeWindowSizeWindowRules(t *testing.T) {
	db := newCtrlTestDB(t, &model.Conversation{}, &model.Message{})
	msgRepo := service.NewMessageRepo(db)
	cfg := &config.Config{Chat: config.ChatConfig{
		HistoryRounds: 10, RecentUserMsgs: 3, MaxWindowRounds: 800, SessionGapMinutes: 30,
	}}
	ctx := context.Background()
	convID := "c-window-rules"
	if err := db.Create(&model.Conversation{ID: convID, UserID: "u1"}).Error; err != nil {
		t.Fatal(err)
	}
	// 无上一条 user 消息 → 首条窗口 Size=3, IsNewSession=true, SkipHistory=false
	wr := computeWindowSize(ctx, msgRepo, convID, cfg)
	if wr.Size != 3 || !wr.IsNewSession || wr.SkipHistory {
		t.Fatalf("first turn window wrong: %+v", wr)
	}
	// 断档 >30m → Size=1, new session, SkipHistory, 带 PrevEventXML
	old := time.Now().Add(-2 * time.Hour)
	oldXML := "<current_datetime>x</current_datetime><user_query>旧</user_query>"
	oldUser := model.Message{ID: "u-old", ConversationID: convID, UserID: "u1", Role: "user", Content: "旧", XMLContext: &oldXML, Status: model.MsgStatusNormal, CreatedAt: old}
	agent.SetWindowSize(&oldUser, 7)
	if err := msgRepo.Create(ctx, &oldUser); err != nil {
		t.Fatal(err)
	}
	wr = computeWindowSize(ctx, msgRepo, convID, cfg)
	if wr.Size != 1 || !wr.IsNewSession || !wr.SkipHistory || wr.PrevEventXML != oldXML || wr.PrevUserXML != "" {
		t.Fatalf("gap window wrong: %+v", wr)
	}
	// 连续：lastWindow 7 → 8；继承 SessionStart 与 PrevUserXML
	recent := time.Now().Add(-5 * time.Minute)
	recentXML := "<current_datetime>y</current_datetime><user_query>最近</user_query>"
	recentUser := model.Message{ID: "u-recent", ConversationID: convID, UserID: "u1", Role: "user", Content: "最近", XMLContext: &recentXML, Status: model.MsgStatusNormal, CreatedAt: recent}
	agent.SetWindowSize(&recentUser, 7)
	agent.SetSessionStart(&recentUser, "sess-start")
	if err := msgRepo.Create(ctx, &recentUser); err != nil {
		t.Fatal(err)
	}
	wr = computeWindowSize(ctx, msgRepo, convID, cfg)
	if wr.Size != 8 || wr.IsNewSession || wr.SkipHistory || wr.SessionStartMsgID != "sess-start" || wr.PrevUserXML != recentXML || wr.PrevEventXML != recentXML {
		t.Fatalf("continuous window wrong: %+v", wr)
	}
	// 800 折半为 400（799+1 >= 800 与 800+1 >= 800 都折半）
	for _, last := range []int{799, 800} {
		m := model.Message{ID: fmt.Sprintf("u-fold-%d", last), ConversationID: convID, UserID: "u1", Role: "user", Content: "折半", Status: model.MsgStatusNormal, CreatedAt: time.Now().Add(-time.Duration(last) * time.Nanosecond)}
		agent.SetWindowSize(&m, last)
		if err := msgRepo.Create(ctx, &m); err != nil {
			t.Fatal(err)
		}
		wr = computeWindowSize(ctx, msgRepo, convID, cfg)
		if wr.Size != 400 || wr.IsNewSession || wr.SkipHistory {
			t.Fatalf("fold window for last=%d wrong: %+v", last, wr)
		}
		// 让下一条作为最后一条时也保持 recent 时间
		if err := db.Delete(&m).Error; err != nil {
			t.Fatal(err)
		}
	}
}

func TestChatHistory_BrokenCompactionRowsFallbackAndPrev(t *testing.T) {
	t.Run("broken latest skips to previous valid compaction", func(t *testing.T) {
		h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "坏行回退回复"})
		convID := "c-api-08a"
		h.seedConversation(convID)
		base := time.Now().Add(-2 * time.Hour)
		_, a1 := h.seedRound(convID, 1, base, "旧问题一", "旧回答一")
		h.seedRound(convID, 2, base.Add(time.Minute), "旧问题二", "旧回答二")
		h.seedCompaction(model.ConversationCompaction{
			ID: "cmp-valid-old", ConversationID: convID, Summary: "旧合法压缩摘要",
			ThroughMsgID: a1, TriggerMode: model.CompactionTriggerAuto, TokensAfter: 10, Model: "m",
			CreatedAt: time.Now().Add(-90 * time.Minute),
		})
		h.seedCompaction(model.ConversationCompaction{
			ID: "cmp-broken-latest", ConversationID: convID, Summary: "最新坏行摘要",
			ThroughMsgID: "missing-through", TriggerMode: model.CompactionTriggerAuto, TokensAfter: 10, Model: "m",
			CreatedAt: time.Now().Add(-30 * time.Minute),
		})
		h.seedSummary(model.ConversationSummary{
			ID: "sum-api08a", ConversationID: convID, UserID: "u1", SummaryText: "有压缩时不应注入旧摘要",
			Status: "active", CreatedAt: base,
		})
		resp := h.postChat(convID, "坏行后新问题")
		requireHistorySSESuccess(t, resp, convID, "坏行回退回复")
		chatReqs, _, _, _ := h.mock.snapshot()
		msgs := chatReqs[0].Messages
		if len(msgs) < 2 || !strings.HasPrefix(msgs[0].Content, "<conversation-checkpoint>") ||
			!strings.Contains(msgs[0].Content, "旧合法压缩摘要") || strings.Contains(msgs[0].Content, "最新坏行摘要") {
			t.Fatalf("should fall back to previous valid compaction: %+v", msgs)
		}
		current := msgs[len(msgs)-1].Content
		if strings.Contains(current, "<recent") || strings.Contains(current, "<summaries") {
			t.Fatalf("valid compaction path must not inject recent/summary:\n%s", current)
		}
	})

	t.Run("five broken rows fallback to no compaction injection", func(t *testing.T) {
		h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "全部损坏回退回复"})
		convID := "c-api-08b"
		h.seedConversation(convID)
		base := time.Now().Add(-2 * time.Hour)
		h.seedRound(convID, 1, base, "旧问题一", "旧回答一")
		h.seedRound(convID, 2, base.Add(time.Minute), "旧问题二", "旧回答二")
		h.seedSummary(model.ConversationSummary{
			ID: "sum-api08b", ConversationID: convID, UserID: "u1", SummaryText: "全部损坏时注入旧摘要",
			Status: "active", CreatedAt: base,
		})
		for i := 0; i < 5; i++ {
			h.seedCompaction(model.ConversationCompaction{
				ID: fmt.Sprintf("cmp-broken-%d", i), ConversationID: convID, Summary: "坏行",
				ThroughMsgID: fmt.Sprintf("missing-%d", i), TriggerMode: model.CompactionTriggerAuto,
				TokensAfter: 10, Model: "m", CreatedAt: time.Now().Add(-time.Duration(50-i) * time.Minute),
			})
		}
		resp := h.postChat(convID, "五条坏行后新问题")
		requireHistorySSESuccess(t, resp, convID, "全部损坏回退回复")
		chatReqs, _, _, _ := h.mock.snapshot()
		msgs := chatReqs[0].Messages
		if len(msgs) != 1 {
			t.Fatalf("fallback no-compaction should only carry current user history, got %+v", msgs)
		}
		content := msgs[0].Content
		if !strings.Contains(content, "<summaries") || !strings.Contains(content, "全部损坏时注入旧摘要") ||
			!strings.Contains(content, "<recent") || !strings.Contains(content, "旧问题二") {
			t.Fatalf("all-broken fallback should inject summary+recent:\n%s", content)
		}
		requireHistoryBlockOrder(t, content, "<summaries", "<recent", "<current_datetime>")
	})
}

func TestChatHistory_ErrorBranches(t *testing.T) {
	t.Run("LoadHistory failure returns 500 JSON without LLM or write", func(t *testing.T) {
		h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "不应调用"})
		convID := "c-api-09a"
		h.seedConversation(convID)
		h.seedRound(convID, 1, time.Now().Add(-2*time.Hour), "旧问题", "旧回答")
		if err := h.db.Migrator().DropTable(&model.ConversationCompaction{}); err != nil {
			t.Fatalf("drop compactions: %v", err)
		}
		var buf bytes.Buffer
		old := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(old)
		beforeMsgs := h.count(&model.Message{}, "conversation_id = ?", convID)
		resp := h.postChat(convID, "加载失败新问题")
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("LoadHistory failure should 500, got %d body=%s", resp.StatusCode, resp.Body)
		}
		if strings.HasPrefix(resp.ContentType, "text/event-stream") || strings.Contains(resp.Body, "event:") {
			t.Fatalf("LoadHistory failure should return JSON, not SSE: ct=%q body=%s", resp.ContentType, resp.Body)
		}
		if !strings.Contains(resp.Body, "加载历史消息失败") {
			t.Fatalf("500 body missing error message: %s", resp.Body)
		}
		_, _, chatCalls, _ := h.mock.snapshot()
		if chatCalls != 0 {
			t.Fatalf("LLM must not be called on LoadHistory failure: %d", chatCalls)
		}
		if h.count(&model.Message{}, "conversation_id = ?", convID) != beforeMsgs {
			t.Fatalf("message must not be written on LoadHistory failure")
		}
		if !strings.Contains(buf.String(), "[chat] LoadHistory error") {
			t.Fatalf("LoadHistory error must be logged: %q", buf.String())
		}
	})

	t.Run("recent ListRecentRounds failure returns 500 JSON without LLM", func(t *testing.T) {
		h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "不应调用"})
		convID := "c-api-09b"
		h.seedConversation(convID)
		h.seedRound(convID, 1, time.Now().Add(-2*time.Hour), "旧问题", "旧回答")
		if err := h.db.Callback().Query().After("gorm:query").Register("test:fail_recent_"+convID, func(tx *gorm.DB) {
			sql := tx.Statement.SQL.String()
			if tx.Statement.Table == "messages" && strings.Contains(sql, "role = 'user'") && strings.Contains(sql, "LIMIT 3") {
				tx.AddError(errors.New("injected recent rounds failure"))
			}
		}); err != nil {
			t.Fatalf("register recent error callback: %v", err)
		}
		var buf bytes.Buffer
		old := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(old)
		beforeMsgs := h.count(&model.Message{}, "conversation_id = ?", convID)
		resp := h.postChat(convID, "recent失败新问题")
		if resp.StatusCode != http.StatusInternalServerError {
			t.Fatalf("recent failure should 500, got %d body=%s", resp.StatusCode, resp.Body)
		}
		if strings.HasPrefix(resp.ContentType, "text/event-stream") || strings.Contains(resp.Body, "event:") {
			t.Fatalf("recent failure should return JSON, not SSE: ct=%q body=%s", resp.ContentType, resp.Body)
		}
		_, _, chatCalls, _ := h.mock.snapshot()
		if chatCalls != 0 {
			t.Fatalf("LLM must not be called on recent failure: %d", chatCalls)
		}
		if h.count(&model.Message{}, "conversation_id = ?", convID) != beforeMsgs {
			t.Fatalf("message must not be written on recent failure")
		}
		if !strings.Contains(buf.String(), "[chat] ListRecentRounds (recent) error") {
			t.Fatalf("recent error must be logged: %q", buf.String())
		}
	})

	t.Run("GetLatest failure degrades to 200 SSE with recent only", func(t *testing.T) {
		h := newHistoryHarness(t, historyHarnessOpts{defaultReply: "降级成功回复"})
		convID := "c-api-09c"
		h.seedConversation(convID)
		h.seedRound(convID, 1, time.Now().Add(-2*time.Hour), "旧问题", "旧回答")
		if err := h.db.Migrator().DropTable(&model.ConversationSummary{}); err != nil {
			t.Fatalf("drop summaries: %v", err)
		}
		var buf bytes.Buffer
		old := log.Writer()
		log.SetOutput(&buf)
		defer log.SetOutput(old)
		resp := h.postChat(convID, "摘要读取失败新问题")
		requireHistorySSESuccess(t, resp, convID, "降级成功回复")
		chatReqs, _, _, _ := h.mock.snapshot()
		content := chatReqs[0].Messages[0].Content
		if strings.Contains(content, "<summaries") {
			t.Fatalf("GetLatest failure must not inject summaries:\n%s", content)
		}
		if !strings.Contains(content, "<recent ") || !strings.Contains(content, "旧问题") {
			t.Fatalf("recent should still be injected after GetLatest failure:\n%s", content)
		}
		if !strings.Contains(buf.String(), "GetLatest for fallback summary error") {
			t.Fatalf("GetLatest error must be logged: %q", buf.String())
		}
	})
}

func TestChatHistory_ManualCompactEndpointAndNextGap(t *testing.T) {
	h := newHistoryHarness(t, historyHarnessOpts{
		defaultReply: "压缩后真实回复",
		syncSteps:    []historySyncStep{{reply: historyOKSummary("API10-COMPACT-UPDATE")}},
		keepTokens:   20,
	})
	convID := "c-api-10"
	h.seedConversation(convID)
	long := strings.Repeat("长", 120)
	base := time.Now().Add(-4 * time.Hour)
	u1, a1 := h.seedRound(convID, 1, base, "旧 session 问题 "+long, "旧 session 回答 "+long)
	_ = u1
	h.seedCompaction(model.ConversationCompaction{
		ID: "cmp-api10-old", ConversationID: convID, Summary: "旧摘要API10",
		ThroughMsgID: a1, TriggerMode: model.CompactionTriggerManual, TokensAfter: 10, Model: "m",
		CreatedAt: base.Add(30 * time.Minute),
	})
	u2, a2 := h.seedRound(convID, 2, time.Now().Add(-3*time.Hour), "新 session 问题-10 "+long, "新 session 回答-10 "+long)
	_ = u2
	beforeComp := h.count(&model.ConversationCompaction{}, "conversation_id = ?", convID)

	status, body := h.postCompact(convID)
	if status != http.StatusOK {
		t.Fatalf("manual compact should 200, got %d body=%s", status, body)
	}
	var resp struct {
		Status string `json:"status"`
		Data   struct {
			Status     string `json:"status"`
			Compaction struct {
				ID           string `json:"id"`
				TokensBefore int    `json:"tokens_before"`
				TokensAfter  int    `json:"tokens_after"`
				CreatedAt    string `json:"created_at"`
			} `json:"compaction"`
		} `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil {
		t.Fatalf("decode compact response: %v body=%s", err, body)
	}
	if resp.Status != "ok" || resp.Data.Status != "ok" || resp.Data.Compaction.ID == "" ||
		resp.Data.Compaction.TokensBefore <= 0 || resp.Data.Compaction.TokensAfter <= 0 || resp.Data.Compaction.CreatedAt == "" {
		t.Fatalf("manual compact response wrong (must not be nothing_to_compact): %s", body)
	}
	if strings.Contains(body, "nothing_to_compact") {
		t.Fatalf("manual compact returned nothing_to_compact: %s", body)
	}
	if h.count(&model.ConversationCompaction{}, "conversation_id = ?", convID) != beforeComp+1 {
		t.Fatalf("manual compact must write exactly one new row")
	}
	latest, err := h.compRepo.LatestByConversation(context.Background(), convID)
	if err != nil || latest == nil || latest.ID != resp.Data.Compaction.ID || latest.ThroughMsgID != a2 {
		t.Fatalf("persisted manual compaction wrong: %+v err=%v", latest, err)
	}
	_, syncReqs, _, syncCalls := h.mock.snapshot()
	if syncCalls != 1 || len(syncReqs) != 1 {
		t.Fatalf("manual compact should call ChatSync once: calls=%d reqs=%d", syncCalls, len(syncReqs))
	}
	syncMsgs := syncReqs[0].Messages
	if len(syncMsgs) == 0 || !strings.HasPrefix(syncMsgs[0].Content, "<conversation-checkpoint>") ||
		!strings.Contains(syncMsgs[0].Content, "旧摘要API10") {
		t.Fatalf("manual compact summary input should include old checkpoint: %+v", syncMsgs)
	}
	lastSync := syncMsgs[len(syncMsgs)-1]
	if lastSync.Role != "user" || !strings.Contains(lastSync.Content, "合并更新") {
		t.Fatalf("manual compact update prompt missing: %.120s", lastSync.Content)
	}
	var sawNew bool
	for _, m := range syncMsgs {
		if strings.Contains(m.Content, "新 session 问题-10") {
			sawNew = true
		}
		if strings.Contains(m.Content, "旧 session 问题") {
			t.Fatalf("manual update should not resend old session raw messages: %+v", m)
		}
	}
	if !sawNew {
		t.Fatalf("manual compact input should include incremental new messages: %+v", syncMsgs)
	}

	// 再次手动压缩（无新消息）→ nothing_to_compact
	status, body = h.postCompact(convID)
	if status != http.StatusOK || !strings.Contains(body, `"nothing_to_compact"`) {
		t.Fatalf("repeat compact should nothing_to_compact, got %d body=%s", status, body)
	}

	// 下一轮即使断档仍立即走新 checkpoint，不注入 recent/summary。
	respChat := h.postChat(convID, "压缩后新问题-10")
	requireHistorySSESuccess(t, respChat, convID, "压缩后真实回复")
	chatReqs, _, chatCalls, _ := h.mock.snapshot()
	if chatCalls != 1 || len(chatReqs) != 1 {
		t.Fatalf("expected 1 chat request after manual compact, calls=%d reqs=%d", chatCalls, len(chatReqs))
	}
	msgs := chatReqs[0].Messages
	if len(msgs) != 2 || !strings.HasPrefix(msgs[0].Content, "<conversation-checkpoint>") ||
		!strings.Contains(msgs[0].Content, "API10-COMPACT-UPDATE") ||
		!strings.Contains(msgs[1].Content, "<user_query>压缩后新问题-10</user_query>") {
		t.Fatalf("post-manual-compact gap history should be new checkpoint + current turn: %+v", msgs)
	}
	if strings.Contains(msgs[1].Content, "<recent ") || strings.Contains(msgs[1].Content, "<summaries") {
		t.Fatalf("post-manual-compact current user must not include recent/summary:\n%s", msgs[1].Content)
	}
	userMsg := h.latestMessage(convID, "user")
	requireHistoryUserExtra(t, userMsg, 1, userMsg.ID)
	if h.count(&model.ConversationCompaction{}, "conversation_id = ?", convID) != beforeComp+1 {
		t.Fatalf("chat must not add extra compaction rows")
	}
}

func TestChatHistory_OverflowInterface(t *testing.T) {
	t.Run("with checkpoint and gap recovers via sync compaction once", func(t *testing.T) {
		h := newHistoryHarness(t, historyHarnessOpts{
			defaultReply: "恢复后的回复",
			chatSteps:    []historyChatStep{{err: &llm.StatusError{Code: 400, Body: "context length exceeded"}}},
			syncSteps:    []historySyncStep{{reply: historyOKSummary("OVERFLOW-NEW")}},
		})
		convID := "c-api-11a"
		h.seedConversation(convID)
		base := time.Now().Add(-4 * time.Hour)
		_, a1 := h.seedRound(convID, 1, base, "旧问题", "旧回答")
		h.seedCompaction(model.ConversationCompaction{
			ID: "cmp-api11-old", ConversationID: convID, Summary: "旧摘要-11",
			ThroughMsgID: a1, TriggerMode: model.CompactionTriggerAuto, TokensAfter: 10, Model: "m",
			CreatedAt: base.Add(30 * time.Minute),
		})
		_, a2 := h.seedRound(convID, 2, time.Now().Add(-2*time.Hour), "中间问题-11", "中间回答-11")
		_ = a2
		resp := h.postChat(convID, "当前溢出问题-11")
		requireHistorySSESuccess(t, resp, convID, "恢复后的回复")
		chatReqs, syncReqs, chatCalls, syncCalls := h.mock.snapshot()
		if chatCalls != 2 {
			t.Fatalf("overflow recovery must retry Chat exactly once (2 calls), got %d", chatCalls)
		}
		if syncCalls != 1 || len(syncReqs) != 1 {
			t.Fatalf("overflow recovery must sync compact once, syncCalls=%d reqs=%d", syncCalls, len(syncReqs))
		}
		for _, m := range syncReqs[0].Messages {
			if strings.Contains(m.Content, "当前溢出问题-11") {
				t.Fatalf("overflow summary must exclude current turn user: %+v", m)
			}
		}
		if len(chatReqs) != 2 {
			t.Fatalf("chat reqs len = %d", len(chatReqs))
		}
		latest, err := h.compRepo.LatestByConversation(context.Background(), convID)
		if err != nil || latest == nil || latest.ThroughMsgID != "c-api-11a-a2" || !strings.Contains(latest.Summary, "OVERFLOW-NEW") {
			t.Fatalf("overflow compaction row wrong: %+v err=%v", latest, err)
		}
		if h.count(&model.ConversationCompaction{}, "conversation_id = ?", convID) != 2 {
			t.Fatalf("expected existing + overflow compaction rows")
		}
		retryLast := chatReqs[1].Messages[len(chatReqs[1].Messages)-1]
		if !strings.Contains(retryLast.Content, "<user_query>当前溢出问题-11</user_query>") {
			t.Fatalf("retry request missing current user query: %+v", retryLast)
		}
		userMsg := h.latestMessage(convID, "user")
		requireHistoryUserExtra(t, userMsg, 1, userMsg.ID)
	})

	t.Run("without compaction and gap does not recover and returns SSE error", func(t *testing.T) {
		h := newHistoryHarness(t, historyHarnessOpts{
			defaultReply: "不应成功",
			chatSteps:    []historyChatStep{{err: &llm.StatusError{Code: 400, Body: "context length exceeded"}}},
		})
		convID := "c-api-11b"
		h.seedConversation(convID)
		h.seedRound(convID, 1, time.Now().Add(-2*time.Hour), "旧问题", "旧回答")
		resp := h.postChat(convID, "无压缩溢出-11")
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("runtime overflow should still 200 SSE, got %d body=%s", resp.StatusCode, resp.Body)
		}
		if !strings.HasPrefix(resp.ContentType, "text/event-stream") {
			t.Fatalf("runtime overflow Content-Type = %q", resp.ContentType)
		}
		var sawMeta, sawError, sawDone bool
		for _, f := range resp.Frames {
			switch f.Event {
			case "meta":
				sawMeta = true
			case "error":
				sawError = true
			case "done":
				sawDone = true
			}
		}
		if !sawMeta || !sawError || sawDone {
			t.Fatalf("no-compaction overflow SSE should be meta + error without done: %+v", resp.Frames)
		}
		_, syncReqs, chatCalls, syncCalls := h.mock.snapshot()
		if chatCalls != 1 || syncCalls != 0 || len(syncReqs) != 0 {
			t.Fatalf("no-compaction overflow must not retry/compress: chat=%d sync=%d", chatCalls, syncCalls)
		}
		if h.count(&model.ConversationCompaction{}, "conversation_id = ?", convID) != 0 {
			t.Fatalf("no-compaction overflow must not write compaction row")
		}
	})
}
