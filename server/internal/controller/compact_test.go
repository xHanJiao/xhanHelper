package controller

import (
	"bytes"
	"context"
	"encoding/json"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/agent"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

type compactCtrlLLM struct {
	mu      sync.Mutex
	started chan struct{}
	release chan struct{}
	block   bool
	reply   func(req *llm.ChatRequest) (llm.Message, error)
	calls   int
}

func (m *compactCtrlLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	m.mu.Lock()
	m.calls++
	block := m.block
	started, release := m.started, m.release
	reply := m.reply
	m.mu.Unlock()
	if block {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
	}
	if reply != nil {
		return reply(req)
	}
	var b strings.Builder
	for _, h := range []string{"## Objective", "## Requirements", "## Decisions", "## Work State", "## Next Move", "## Relevant Files", "## Important Context"} {
		b.WriteString(h + "\n内容\n")
	}
	return llm.Message{Content: b.String()}, nil
}
func (m *compactCtrlLLM) Chat(context.Context, *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, nil
}
func (m *compactCtrlLLM) ChatWithRawJSON(context.Context, json.RawMessage) (llm.Message, error) {
	return llm.Message{}, nil
}
func (m *compactCtrlLLM) BuildSystemPrompt(base string, _ []llm.ToolDefinition) string { return base }
func (m *compactCtrlLLM) ModelName() string                                            { return "mock-flash" }

func setupCompactCtrl(t *testing.T, mock *compactCtrlLLM, convID string, msgs ...model.Message) (*agent.Orchestrator, *service.ConversationRepo, *service.ConversationCompactionRepo, *service.ConversationRuntime, *gorm.DB) {
	t.Helper()
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.Conversation{}, &model.Message{}, &model.ConversationCompaction{}, &model.WorkerRole{}); err != nil {
		t.Fatal(err)
	}
	runtime := service.NewConversationRuntime()
	convRepo := service.NewConversationRepo(db, runtime)
	msgRepo := service.NewMessageRepo(db, runtime)
	compRepo := service.NewConversationCompactionRepo(db, runtime)
	db.Create(&model.Conversation{ID: convID, UserID: "u1", Mode: "work"})
	for i := range msgs {
		m := msgs[i]
		if m.Status == 0 {
			m.Status = model.MsgStatusNormal
		}
		if m.UserID == "" {
			m.UserID = "u1"
		}
		if m.ConversationID == "" {
			m.ConversationID = convID
		}
		if err := msgRepo.Create(context.Background(), &m); err != nil {
			t.Fatal(err)
		}
	}
	orch := agent.New(&agent.OrchestratorConfig{
		FlashClient:               mock,
		Registry:                  tool.NewRegistry(),
		MsgRepo:                   msgRepo,
		ConvRepo:                  convRepo,
		CompRepo:                  compRepo,
		CompactionThresholdTokens: 100,
		CompactionKeepTokens:      20,
		CompactionMaxOutputTokens: 2048,
		WorkerRoleRepo:            service.NewWorkerRoleRepo(db),
	})
	return orch, convRepo, compRepo, runtime, db
}

func newCompactRequest(t *testing.T, method, target, convID, userID, body string) (*gin.Context, *httptest.ResponseRecorder) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequest(method, target, bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	c.Params = gin.Params{{Key: "id", Value: convID}}
	c.Set("user_id", userID)
	return c, w
}

func TestCompactConversationHandler_SuccessNothingAndErrors(t *testing.T) {
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	long := strings.Repeat("长内容", 80)
	msgs := []model.Message{
		{ID: "u1", Role: "user", Content: "旧问题 " + long, CreatedAt: base},
		{ID: "a1", Role: "assistant", Content: "旧回答 " + long, CreatedAt: base.Add(time.Second)},
		{ID: "u2", Role: "user", Content: "新问题", CreatedAt: base.Add(2 * time.Second)},
		{ID: "a2", Role: "assistant", Content: "新回答", CreatedAt: base.Add(3 * time.Second)},
	}
	mock := &compactCtrlLLM{}
	orch, convRepo, compRepo, runtime, _ := setupCompactCtrl(t, mock, "c1", msgs...)
	h := compactConversation(orch, convRepo, nil, runtime)

	// 非 owner → 403
	c, w := newCompactRequest(t, http.MethodPost, "/api/conversations/c1/compact", "c1", "u2", "")
	h(c)
	if w.Code != http.StatusForbidden {
		t.Fatalf("non-owner should 403, got %d %s", w.Code, w.Body.String())
	}
	// 不存在 → 404
	c, w = newCompactRequest(t, http.MethodPost, "/api/conversations/nope/compact", "nope", "u1", "")
	h(c)
	if w.Code != http.StatusNotFound {
		t.Fatalf("missing conv should 404, got %d", w.Code)
	}
	// 流式中 → 409 正在生成
	ch := runtime.Register("c1")
	c, w = newCompactRequest(t, http.MethodPost, "/api/conversations/c1/compact", "c1", "u1", "")
	h(c)
	runtime.Unregister("c1", ch)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "正在生成") {
		t.Fatalf("streaming should 409 正在生成, got %d %s", w.Code, w.Body.String())
	}
	// 成功
	c, w = newCompactRequest(t, http.MethodPost, "/api/conversations/c1/compact", "c1", "u1", "")
	h(c)
	if w.Code != http.StatusOK {
		t.Fatalf("compact failed: %d %s", w.Code, w.Body.String())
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
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v body=%s", err, w.Body.String())
	}
	if resp.Status != "ok" || resp.Data.Status != "ok" || resp.Data.Compaction.ID == "" ||
		resp.Data.Compaction.TokensBefore <= 0 || resp.Data.Compaction.TokensAfter <= 0 || resp.Data.Compaction.CreatedAt == "" {
		t.Fatalf("success response wrong: %s", w.Body.String())
	}
	if latest, _ := compRepo.LatestByConversation(context.Background(), "c1"); latest == nil || latest.ID != resp.Data.Compaction.ID {
		t.Fatalf("compaction not persisted: %+v", latest)
	}
	// 再次 → nothing_to_compact
	c, w = newCompactRequest(t, http.MethodPost, "/api/conversations/c1/compact", "c1", "u1", "")
	h(c)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `"nothing_to_compact"`) {
		t.Fatalf("repeat should nothing_to_compact: %d %s", w.Code, w.Body.String())
	}
	if mock.calls != 1 {
		t.Fatalf("nothing_to_compact should not call LLM, calls=%d", mock.calls)
	}
}

func TestCompactConversationHandler_Compacting409AndFailure500(t *testing.T) {
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	msgs := []model.Message{
		{ID: "u1", Role: "user", Content: "q " + strings.Repeat("长", 60), CreatedAt: base},
		{ID: "a1", Role: "assistant", Content: "a " + strings.Repeat("长", 60), CreatedAt: base.Add(time.Second)},
	}
	blockMock := &compactCtrlLLM{block: true, started: make(chan struct{}, 1), release: make(chan struct{})}
	orch, convRepo, _, runtime, _ := setupCompactCtrl(t, blockMock, "c-busy", msgs...)
	h := compactConversation(orch, convRepo, nil, runtime)
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		c, w := newCompactRequest(t, http.MethodPost, "/api/conversations/c-busy/compact", "c-busy", "u1", "")
		h(c)
		done <- w
	}()
	<-blockMock.started
	// 压缩中再次请求 → 409 正在压缩
	c, w := newCompactRequest(t, http.MethodPost, "/api/conversations/c-busy/compact", "c-busy", "u1", "")
	h(c)
	if w.Code != http.StatusConflict || !strings.Contains(w.Body.String(), "正在压缩") {
		close(blockMock.release)
		<-done
		t.Fatalf("compacting should 409 正在压缩, got %d %s", w.Code, w.Body.String())
	}
	close(blockMock.release)
	if first := <-done; first.Code != http.StatusOK {
		t.Fatalf("first compact should succeed, got %d %s", first.Code, first.Body.String())
	}

	// 失败 500 + 一次原始 error 日志
	failMock := &compactCtrlLLM{reply: func(*llm.ChatRequest) (llm.Message, error) {
		return llm.Message{Content: "bad summary"}, nil
	}}
	orch2, convRepo2, _, runtime2, _ := setupCompactCtrl(t, failMock, "c-fail", msgs...)
	h2 := compactConversation(orch2, convRepo2, nil, runtime2)
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(old)
	c, w = newCompactRequest(t, http.MethodPost, "/api/conversations/c-fail/compact", "c-fail", "u1", "")
	h2(c)
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("failure should 500, got %d %s", w.Code, w.Body.String())
	}
	if strings.Count(buf.String(), "[compact] manual compaction failed") != 1 {
		t.Fatalf("failure should log raw error once: %s", buf.String())
	}
}

func TestListConversationCompactionsHandler(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&model.ConversationCompaction{}); err != nil {
		t.Fatal(err)
	}
	repo := service.NewConversationCompactionRepo(db, service.NewConversationRuntime())
	base := time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)
	for i, id := range []string{"c-a", "c-b", "c-c"} {
		if err := repo.Create(context.Background(), &model.ConversationCompaction{
			ID: id, ConversationID: "conv-x", Summary: "s-" + id, ThroughMsgID: "m", TriggerMode: "auto", Model: "m",
			CreatedAt: base.Add(time.Duration(i) * time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := repo.Create(context.Background(), &model.ConversationCompaction{
		ID: "other", ConversationID: "conv-y", Summary: "other", ThroughMsgID: "m", TriggerMode: "auto", Model: "m",
	}); err != nil {
		t.Fatal(err)
	}
	h := listConversationCompactions(repo)
	c, w := newCompactRequest(t, http.MethodGet, "/api/admin/conversations/conv-x/compactions?limit=1&offset=1", "conv-x", "admin", "")
	h(c)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var resp struct {
		Status string `json:"status"`
		Data   struct {
			Compactions []model.ConversationCompaction `json:"compactions"`
			Total       int64                          `json:"total"`
			Limit       int                            `json:"limit"`
			Offset      int                            `json:"offset"`
		} `json:"data"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Data.Total != 3 || len(resp.Data.Compactions) != 1 || resp.Data.Compactions[0].ID != "c-b" || resp.Data.Limit != 1 || resp.Data.Offset != 1 {
		t.Fatalf("admin list wrong: %+v", resp.Data)
	}
	// limit 上限 100
	c, w = newCompactRequest(t, http.MethodGet, "/api/admin/conversations/conv-x/compactions?limit=999", "conv-x", "admin", "")
	h(c)
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if resp.Data.Limit != 100 {
		t.Fatalf("limit should clamp to 100, got %d", resp.Data.Limit)
	}
	_ = httptest.NewRecorder
	_ = gorm.ErrRecordNotFound
}
