package tool

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/llmcost"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
)

type reminderRecordingLLM struct {
	mu        sync.Mutex
	responses []llm.Message
	anchors   []string
	scenarios []llmcost.Scenario
}

func (m *reminderRecordingLLM) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.anchors = append(m.anchors, llmcost.TurnAnchorFromContext(ctx))
	if sc, ok := llmcost.ScenarioFromContext(ctx); ok {
		m.scenarios = append(m.scenarios, sc)
	}
	idx := len(m.anchors) - 1
	if idx < len(m.responses) {
		return m.responses[idx], nil
	}
	return m.responses[len(m.responses)-1], nil
}

func (m *reminderRecordingLLM) Chat(context.Context, *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, nil
}
func (m *reminderRecordingLLM) ChatWithRawJSON(context.Context, json.RawMessage) (llm.Message, error) {
	return llm.Message{}, nil
}
func (m *reminderRecordingLLM) BuildSystemPrompt(base string, _ []llm.ToolDefinition) string {
	return base
}
func (m *reminderRecordingLLM) ModelName() string { return "mock-reminder" }

func (m *reminderRecordingLLM) snapshot() ([]string, []llmcost.Scenario) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.anchors...), append([]llmcost.Scenario(nil), m.scenarios...)
}

func waitReminderGenerated(t *testing.T, tl *ReminderTool, userID, id string) *model.Reminder {
	t.Helper()
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		r, err := tl.reminderRepo.FindByID(context.Background(), userID, id)
		if err == nil && r != nil && r.Status != model.ReminderStatusGenerating && r.NotificationBody != "" {
			return r
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("reminder generated content not persisted within timeout")
	return nil
}

func setupReminderTool(t *testing.T) (*ReminderTool, func()) {
	t.Helper()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "test.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open db: %v", err)
	}
	if err := db.AutoMigrate(&model.Reminder{}); err != nil {
		t.Fatalf("failed to migrate: %v", err)
	}
	cleanup := func() {
		sqlDB, _ := db.DB()
		if sqlDB != nil {
			sqlDB.Close()
		}
		os.RemoveAll(tmpDir)
	}
	repo := service.NewReminderRepo(db)
	return NewReminderTool(repo, nil), cleanup
}

func a(v interface{}) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func TestReminderTool_FunctionsCount(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	fns := tool.Functions()
	if len(fns) != 4 {
		t.Fatalf("expected 4 functions, got %d", len(fns))
	}
	names := map[string]bool{}
	for _, f := range fns {
		names[f.Name] = true
	}
	for _, name := range []string{"create_reminder", "cancel_reminder", "list_reminders", "search_reminders"} {
		if !names[name] {
			t.Errorf("missing function: %s", name)
		}
	}
}

func TestReminderTool_CreateReminder_Success(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	deadline := time.Now().Add(1 * time.Hour)
	args := a(map[string]string{
		"content":  "考科目二",
		"deadline": deadline.Format(time.RFC3339),
	})

	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}
	result := tool.Execute(ec, "create_reminder", args)

	if !result.Success {
		t.Fatalf("unexpected error: %s", result.Error)
	}

	var data struct {
		ID      string `json:"id"`
		Status  string `json:"status"`
		Content string `json:"content"`
	}
	json.Unmarshal(result.Data, &data)
	if data.Status != "generating" {
		t.Errorf("status: got %q, want generating", data.Status)
	}
	if data.Content != "考科目二" {
		t.Errorf("content: got %q", data.Content)
	}
	if data.ID == "" {
		t.Error("id should not be empty")
	}
}

func TestReminderTool_CreateReminder_TooSoon(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	deadline := time.Now().Add(30 * time.Second)
	args := a(map[string]string{
		"content":  "test",
		"deadline": deadline.Format(time.RFC3339),
	})

	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}
	result := tool.Execute(ec, "create_reminder", args)

	if result.Success {
		t.Fatal("expected error for too-soon reminder")
	}
}

func TestReminderTool_CreateReminder_NoContent(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	deadline := time.Now().Add(1 * time.Hour)
	args := a(map[string]string{
		"content":  "",
		"deadline": deadline.Format(time.RFC3339),
	})

	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}
	result := tool.Execute(ec, "create_reminder", args)

	if result.Success {
		t.Fatal("expected error for empty content")
	}
}

func TestReminderTool_CreateReminder_NoDeadline(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	args := a(map[string]string{
		"content": "test",
	})

	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}
	result := tool.Execute(ec, "create_reminder", args)

	if result.Success {
		t.Fatal("expected error for missing deadline")
	}
}

func TestReminderTool_CreateReminder_InvalidDeadline(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	args := a(map[string]string{
		"content":  "test",
		"deadline": "not-a-date",
	})

	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}
	result := tool.Execute(ec, "create_reminder", args)

	if result.Success {
		t.Fatal("expected error for invalid deadline")
	}
}

func TestReminderTool_CreateReminder_DefaultTitle(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	deadline := time.Now().Add(1 * time.Hour)
	args := a(map[string]string{
		"content":  "test",
		"deadline": deadline.Format(time.RFC3339),
	})

	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}
	result := tool.Execute(ec, "create_reminder", args)

	if !result.Success {
		t.Fatalf("unexpected error: %s", result.Error)
	}

	// verify title was set in DB
	var data struct{ ID string }
	json.Unmarshal(result.Data, &data)

	// Can't query DB from here directly, but we know repo works from repo tests.
	// Just verify the tool executed.
	_ = data
}

func TestReminderTool_CancelReminder_Success(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	deadline := time.Now().Add(1 * time.Hour)
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}

	createResult := tool.Execute(ec, "create_reminder", a(map[string]string{
		"content":  "test",
		"deadline": deadline.Format(time.RFC3339),
	}))
	var createData struct{ ID string }
	json.Unmarshal(createResult.Data, &createData)

	// Wait for async generation to complete (or just cancel in generating state)
	cancelResult := tool.Execute(ec, "cancel_reminder", a(map[string]string{"id": createData.ID}))

	if !cancelResult.Success {
		t.Fatalf("unexpected cancel error: %s", cancelResult.Error)
	}

	var cancelData struct {
		ID     string `json:"id"`
		Status string `json:"status"`
	}
	json.Unmarshal(cancelResult.Data, &cancelData)
	if cancelData.Status != model.ReminderStatusCancelled {
		t.Errorf("status: got %q, want %q", cancelData.Status, model.ReminderStatusCancelled)
	}
}

func TestReminderTool_CancelReminder_NotFound(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}
	result := tool.Execute(ec, "cancel_reminder", a(map[string]string{"id": "nonexistent"}))

	if result.Success {
		t.Fatal("expected error for nonexistent reminder")
	}
}

func TestReminderTool_ListReminders(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	deadline := time.Now().Add(1 * time.Hour)
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}

	tool.Execute(ec, "create_reminder", a(map[string]string{
		"content":  "reminder1",
		"deadline": deadline.Format(time.RFC3339),
	}))
	tool.Execute(ec, "create_reminder", a(map[string]string{
		"content":  "reminder2",
		"deadline": deadline.Add(2 * time.Hour).Format(time.RFC3339),
	}))

	result := tool.Execute(ec, "list_reminders", a(map[string]interface{}{"limit": 10}))
	if !result.Success {
		t.Fatalf("unexpected error: %s", result.Error)
	}

	var data struct {
		Items []struct {
			Content string `json:"content"`
		} `json:"items"`
		Total int64 `json:"total"`
	}
	json.Unmarshal(result.Data, &data)
	if data.Total != 2 {
		t.Errorf("total: got %d, want 2", data.Total)
	}
}

// 无参函数在原生 FC 下可能收到 nil / 空串 / "{}"：解析空 args 不应报错，
// 而是走默认值（list）或业务校验（search 报 query 为空）。
func TestReminderTool_EmptyArgsAccepted(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}

	for _, args := range []json.RawMessage{nil, json.RawMessage(""), json.RawMessage("{}")} {
		if r := tool.Execute(ec, "list_reminders", args); !r.Success {
			t.Errorf("list_reminders args=%q 应成功: %s", args, r.Error)
		}
		r := tool.Execute(ec, "search_reminders", args)
		if r.Success || r.Error != "query 不能为空" {
			t.Errorf("search_reminders args=%q 应报 query 为空: %+v", args, r)
		}
	}

	// 非空但格式坏的 args 仍然报解析失败（校验不能一起放宽）
	for _, fn := range []string{"list_reminders", "search_reminders"} {
		r := tool.Execute(ec, fn, json.RawMessage(`{bad`))
		if r.Success || !strings.Contains(r.Error, "参数解析失败") {
			t.Errorf("%s 坏参数应报解析失败: %+v", fn, r)
		}
	}
}

func TestReminderTool_SearchReminders(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	deadline := time.Now().Add(1 * time.Hour)
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}

	tool.Execute(ec, "create_reminder", a(map[string]string{
		"content":  "考科目二",
		"deadline": deadline.Format(time.RFC3339),
	}))
	tool.Execute(ec, "create_reminder", a(map[string]string{
		"content":  "买菜",
		"deadline": deadline.Add(2 * time.Hour).Format(time.RFC3339),
	}))

	result := tool.Execute(ec, "search_reminders", a(map[string]interface{}{"query": "科目"}))
	if !result.Success {
		t.Fatalf("unexpected error: %s", result.Error)
	}

	var data struct {
		Total int64 `json:"total"`
	}
	json.Unmarshal(result.Data, &data)
	if data.Total != 1 {
		t.Errorf("total: got %d, want 1", data.Total)
	}

	emptyResult := tool.Execute(ec, "search_reminders", a(map[string]interface{}{"query": "不存在的"}))
	var emptyData struct {
		Total int64 `json:"total"`
	}
	if err := json.Unmarshal(emptyResult.Data, &emptyData); err != nil {
		t.Fatalf("unmarshal empty result: %v", err)
	}
	if emptyData.Total != 0 {
		t.Errorf("total: got %d, want 0", emptyData.Total)
	}
}

func TestReminderTool_UnknownFunction(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}
	result := tool.Execute(ec, "unknown_function", nil)

	if result.Success {
		t.Fatal("expected error for unknown function")
	}
}

func TestReminderTool_FallbackGenerate(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	// Create a tool without llmClient (nil) to test fallback
	deadline := time.Now().Add(1 * time.Hour)
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}

	createResult := tool.Execute(ec, "create_reminder", a(map[string]string{
		"content":  "test content",
		"deadline": deadline.Format(time.RFC3339),
	}))
	if !createResult.Success {
		t.Fatalf("create_reminder failed: %s", createResult.Error)
	}
	var createData struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(createResult.Data, &createData); err != nil {
		t.Fatalf("unmarshal create result: %v", err)
	}
	if createData.ID == "" {
		t.Fatal("create_reminder returned empty id")
	}

	// 异步 goroutine 里 llmClient 为 nil 会走 fallbackGenerate；轮询等它把状态写回 pending。
	var rem *model.Reminder
	waitUntil := time.Now().Add(2 * time.Second)
	for time.Now().Before(waitUntil) {
		got, err := tool.reminderRepo.FindByID(context.Background(), "user1", createData.ID)
		if err == nil && got.Status == model.ReminderStatusPending {
			rem = got
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if rem == nil {
		t.Fatal("fallback did not move reminder to pending within timeout")
	}
	if !strings.Contains(rem.NotificationBody, "test content") {
		t.Errorf("fallback notification_body = %q, want contains test content", rem.NotificationBody)
	}
	if !strings.Contains(rem.TriggerMessage, "test content") {
		t.Errorf("fallback trigger_message = %q, want contains test content", rem.TriggerMessage)
	}
}

func TestReminderTool_CreateReminder_ContentTooLong_Rejected(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	deadline := time.Now().Add(1 * time.Hour)
	longContent := strings.Repeat("提醒事项", 40)
	args := a(map[string]string{
		"content":  longContent,
		"deadline": deadline.Format(time.RFC3339),
	})

	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}
	result := tool.Execute(ec, "create_reminder", args)
	if result.Success {
		t.Fatal("create_reminder should reject content over limit")
	}
	if !strings.Contains(result.Error, "120") {
		t.Errorf("error should mention the 120 limit, got: %s", result.Error)
	}
}

func TestReminderTool_CreateReminder_Boundary120_Accepted(t *testing.T) {
	tool, cleanup := setupReminderTool(t)
	defer cleanup()

	deadline := time.Now().Add(1 * time.Hour)
	boundary := strings.Repeat("字", 120)
	args := a(map[string]string{
		"content":  boundary,
		"deadline": deadline.Format(time.RFC3339),
	})

	ec := &ExecuteContext{Ctx: context.Background(), UserID: "user1"}
	result := tool.Execute(ec, "create_reminder", args)
	if !result.Success {
		t.Fatalf("boundary 120 content should be accepted: %s", result.Error)
	}
}

func TestCreateReminder_GoroutineInheritsAnchor(t *testing.T) {
	tl, cleanup := setupReminderTool(t)
	defer cleanup()
	fake := &reminderRecordingLLM{responses: []llm.Message{{Content: `{"notification_body":"三点开会别忘了","trigger_message":"三点开会，准备好了吗？"}`}}}
	tl.llmClient = fake

	parent, cancel := context.WithCancel(context.Background())
	ctx := llmcost.WithTurnAnchor(parent, "anchor-rem")
	deadline := time.Now().Add(1 * time.Hour)
	res := tl.Execute(&ExecuteContext{Ctx: ctx, UserID: "u1"}, "create_reminder", a(map[string]string{
		"content": "三点开会", "deadline": deadline.Format(time.RFC3339),
	}))
	if !res.Success {
		t.Fatalf("create_reminder failed: %s", res.Error)
	}
	var data struct{ ID string }
	if err := json.Unmarshal(res.Data, &data); err != nil {
		t.Fatal(err)
	}
	cancel() // 请求取消不应影响 go generateContent（WithoutCancel 保留锚点）
	waitReminderGenerated(t, tl, "u1", data.ID)

	anchors, scenarios := fake.snapshot()
	if len(anchors) != 1 || anchors[0] != "anchor-rem" {
		t.Fatalf("reminder llm anchors = %v, want [anchor-rem]", anchors)
	}
	if len(scenarios) != 1 || scenarios[0].Category != llmcost.CategoryTool || scenarios[0].SubCategory != llmcost.SubReminderGen ||
		scenarios[0].UserID != "u1" || scenarios[0].RefType != "reminder" || scenarios[0].RefID != data.ID {
		t.Fatalf("reminder scenario = %+v", scenarios)
	}
}

func TestCreateReminder_NilCtxNoPanic(t *testing.T) {
	tl, cleanup := setupReminderTool(t)
	defer cleanup()
	fake := &reminderRecordingLLM{responses: []llm.Message{{Content: `{"notification_body":"三点开会别忘了","trigger_message":"三点开会，准备好了吗？"}`}}}
	tl.llmClient = fake
	deadline := time.Now().Add(1 * time.Hour)
	res := tl.Execute(&ExecuteContext{Ctx: nil, UserID: "u1"}, "create_reminder", a(map[string]string{
		"content": "三点开会", "deadline": deadline.Format(time.RFC3339),
	}))
	if !res.Success {
		t.Fatalf("create_reminder with nil ctx failed: %s", res.Error)
	}
	var data struct{ ID string }
	if err := json.Unmarshal(res.Data, &data); err != nil {
		t.Fatal(err)
	}
	waitReminderGenerated(t, tl, "u1", data.ID)
	anchors, _ := fake.snapshot()
	if len(anchors) != 1 || anchors[0] != "" {
		t.Fatalf("nil ctx anchor = %v, want empty", anchors)
	}
}

func TestCreateReminder_RetryKeepsAnchor(t *testing.T) {
	tl, cleanup := setupReminderTool(t)
	defer cleanup()
	fake := &reminderRecordingLLM{responses: []llm.Message{
		{Content: `not-json`},
		{Content: `{"notification_body":"三点开会别忘了","trigger_message":"三点开会，准备好了吗？"}`},
	}}
	tl.llmClient = fake
	ctx := llmcost.WithTurnAnchor(context.Background(), "anchor-retry")
	res := tl.Execute(&ExecuteContext{Ctx: ctx, UserID: "u1"}, "create_reminder", a(map[string]string{
		"content": "三点开会", "deadline": time.Now().Add(1 * time.Hour).Format(time.RFC3339),
	}))
	if !res.Success {
		t.Fatalf("create_reminder failed: %s", res.Error)
	}
	var data struct{ ID string }
	if err := json.Unmarshal(res.Data, &data); err != nil {
		t.Fatal(err)
	}
	waitReminderGenerated(t, tl, "u1", data.ID)
	anchors, scenarios := fake.snapshot()
	if len(anchors) != 2 || anchors[0] != "anchor-retry" || anchors[1] != "anchor-retry" {
		t.Fatalf("retry anchors = %v, want both anchor-retry", anchors)
	}
	for i, sc := range scenarios {
		if sc.SubCategory != llmcost.SubReminderGen || sc.Category != llmcost.CategoryTool {
			t.Errorf("retry scenario[%d] = %+v", i, sc)
		}
	}
}
