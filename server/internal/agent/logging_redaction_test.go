package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"gorm.io/driver/sqlite"
	"gorm.io/gorm"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/logging/logtest"
	"xhan-helper/internal/model"
	"xhan-helper/internal/service"
	"xhan-helper/internal/tool"
)

// topic_namer 重试日志只记长度/次数，不含用户记忆摘要或模型输出正文。
func TestNameTopicLogsNoContent(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserMemory{}, &model.Note{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	deps := &RecordDeps{MemRepo: service.NewUserMemoryRepo(db), NoteRepo: service.NewNoteRepo(db)}
	mock := &syncMockLLM{responses: []llm.Message{
		{Content: "SECRET_TOPIC_OUTPUT_1"},
		{Content: "SECRET_TOPIC_OUTPUT_2"},
		{Content: "SECRET_TOPIC_OUTPUT_3"},
	}}
	d := NewRecordDecisionLoop(deps, RecordLoopConfig{}, "post_chat")
	d.deps.FlashLLM = mock

	logs := logtest.Capture(t)
	_ = d.nameTopic(context.Background(), "u1", "SECRET_TOPIC_INPUT", "SECRET_SUMMARY_INPUT", []float64{1, 0})
	out := logs.String()
	if strings.Contains(out, "SECRET_") {
		t.Fatalf("topic_namer 日志泄漏正文: %s", out)
	}
	if !strings.Contains(out, `"topic_chars":`) {
		t.Fatalf("topic_namer 日志应记 topic 长度: %s", out)
	}
}

// mini_react 工具调用日志只记 args_bytes，不打印参数正文。
func TestMiniReActLogsNoToolArgsContent(t *testing.T) {
	logs := logtest.Capture(t)
	m := &MiniReAct{caller: "test"}
	m.logToolCallLog([]ToolCallLog{{
		Tool:     "document",
		Function: "create",
		Args:     json.RawMessage(`{"content":"SECRET_MINI_REACT_ARGS"}`),
		Result:   &tool.Result{Success: true},
	}})
	out := logs.String()
	if strings.Contains(out, "SECRET_MINI_REACT_ARGS") {
		t.Fatalf("mini_react 日志泄漏工具参数: %s", out)
	}
	if !strings.Contains(out, `"args_bytes":`) {
		t.Fatalf("mini_react 日志应记 args_bytes: %s", out)
	}
}

// verify 解析失败只记 content_chars，不打印检验模型输出或草稿正文。
func TestVerifyParseErrorLogsNoContent(t *testing.T) {
	orch, _, cleanup := setupOrchForVerify(t)
	defer cleanup()
	orch.verifyMaxRetries = 2
	orch.flashClient = &syncMockLLM{responses: []llm.Message{{Content: "SECRET_VERIFY_MODEL_OUTPUT"}}}
	state := &reactState{}
	events := make(chan *llm.StreamEvent, 16)
	logs := logtest.Capture(t)
	done := orch.verifyAndMaybeRetry(context.Background(), events,
		llm.Message{Content: "SECRET_VERIFY_DRAFT"},
		&RunRequest{ConversationID: "c1", UserID: "u1"}, "sys", nil, state)
	if !done {
		t.Fatal("解析失败应接受草稿结束校验")
	}
	out := logs.String()
	if strings.Contains(out, "SECRET_") {
		t.Fatalf("verify 日志泄漏正文: %s", out)
	}
	if !strings.Contains(out, `"content_chars":`) {
		t.Fatalf("verify 日志应记 content_chars: %s", out)
	}
}

// event assembler 解析失败只记 content_chars，不打印模型输出或记忆正文。
func TestEventAssemblerUnparsedLogsNoContent(t *testing.T) {
	a, db := setupEventAssembler(t, &fakeEmbedder{}, 0.88)
	a.flashClient = &syncMockLLM{responses: []llm.Message{{Role: "assistant", Content: "SECRET_ASSEMBLER_OUTPUT"}}}
	m := seedMemory(t, db, "u1", "m1", "SECRET_ASSEMBLER_MEMORY")

	logs := logtest.Capture(t)
	stats, err := a.Assemble(context.Background(), "u1", []model.UserMemory{*m})
	if err != nil {
		t.Fatalf("assemble: %v", err)
	}
	if stats.Unparsed != 1 {
		t.Fatalf("unparsed = %d, want 1", stats.Unparsed)
	}
	out := logs.String()
	if strings.Contains(out, "SECRET_") {
		t.Fatalf("event assembler 日志泄漏正文: %s", out)
	}
	if !strings.Contains(out, `"content_chars":`) {
		t.Fatalf("event assembler 日志应记 content_chars: %s", out)
	}
}

// profile_worker 解析日志只记 content_chars，非法字段值只记字节数。
func TestProfileWorkerLogsNoContent(t *testing.T) {
	legacyRepo, factRepo := setupProfileRepos(t)
	worker := newTestProfileWorker(&syncMockLLM{responses: []llm.Message{
		{Content: `{not json SECRET_PROFILE_MODEL_OUTPUT`},
	}}, legacyRepo, factRepo)

	logs := logtest.Capture(t)
	if _, err := worker.chatExtractWithQuotaRetry(context.Background(), "u1", "SECRET_PROFILE_INPUT"); err == nil {
		t.Fatal("非法 JSON 应返回错误")
	}
	out := logs.String()
	if strings.Contains(out, "SECRET_") {
		t.Fatalf("profile 日志泄漏正文: %s", out)
	}
	if !strings.Contains(out, `"content_chars":`) {
		t.Fatalf("profile 日志应记 content_chars: %s", out)
	}

	logs.Reset()
	if _, err := parseExtractedFacts(`{"其他":{"x":"SECRET_PROFILE_VALUE"}}`); err != nil {
		t.Fatalf("parseExtractedFacts: %v", err)
	}
	out = logs.String()
	if strings.Contains(out, "SECRET_PROFILE_VALUE") {
		t.Fatalf("profile 字段值日志泄漏正文: %s", out)
	}
	if !strings.Contains(out, `"value_bytes":`) {
		t.Fatalf("profile 字段值日志应记 value_bytes: %s", out)
	}
}

// record_loop 降级日志只记计数/长度，不含 facts 或 topic 正文。
func TestRecordLoopLogsNoContent(t *testing.T) {
	db, err := gorm.Open(sqlite.Open(":memory:"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := db.AutoMigrate(&model.UserMemory{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := db.Migrator().DropTable(&model.UserMemory{}); err != nil {
		t.Fatalf("drop: %v", err)
	}
	d := NewRecordDecisionLoop(&RecordDeps{MemRepo: service.NewUserMemoryRepo(db)},
		RecordLoopConfig{TopicNeighborLimit: 5}, "post_chat")

	logs := logtest.Capture(t)
	if _, n := d.verifyInlineFacts(context.Background(), "u1", "", []string{"SECRET_INLINE_FACT"}); n != 1 {
		t.Fatalf("convID 为空应丢弃 facts, got %d", n)
	}
	if _, total := d.sameTopicRecords(context.Background(), "u1", "SECRET_TOPIC_SENTINEL", nil); total != 0 {
		t.Fatalf("查询失败应降级为 0, got %d", total)
	}
	out := logs.String()
	if strings.Contains(out, "SECRET_") {
		t.Fatalf("record_loop 日志泄漏正文: %s", out)
	}
	if !strings.Contains(out, `"facts": 1`) || !strings.Contains(out, `"topic_chars":`) {
		t.Fatalf("record_loop 日志应记计数/长度: %s", out)
	}
}
