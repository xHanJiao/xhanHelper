package tool

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
	"xhan-helper/internal/util/htmlpatch"
)

func TestEventReadToolAndSearchEdges(t *testing.T) {
	env := setupEventToolDB(t)
	env.seedEvent(t, "e1", "旅行", "计划中")

	readOnly := env.tool.ReadOnly()
	if readOnly.Name() != "event" || readOnly.Description() == "" {
		t.Fatalf("read tool metadata: %s %s", readOnly.Name(), readOnly.Description())
	}
	if funcs := readOnly.Functions(); len(funcs) != 1 || funcs[0].Name != "get" {
		t.Fatalf("read tool functions: %+v", funcs)
	}
	if _, ok := readOnly.(CatalogProvider).Catalog(); !ok {
		t.Fatal("read tool catalog missing")
	}
	if !readOnly.ReadOnlyFuncs()["get"] {
		t.Fatal("read tool get should be read-only")
	}
	if res := readOnly.Execute(env.ec(), "list", nil); res.Success {
		t.Fatal("read tool must reject non-get")
	}
	if res := readOnly.Execute(env.ec(), "get", mustMarshal(t, map[string]string{"name": "旅行"})); !res.Success {
		t.Fatalf("read tool get: %+v", res)
	}

	// search：参数/关键词/语义不可用/embed 失败。
	if res := env.tool.Execute(env.ec(), "search", json.RawMessage(`{`)); res.Success {
		t.Fatal("bad json must fail")
	}
	if res := env.tool.Execute(env.ec(), "search", mustMarshal(t, map[string]string{})); res.Success {
		t.Fatal("empty query must fail")
	}
	if res := env.tool.Execute(env.ec(), "search", mustMarshal(t, map[string]string{"keyword": " , "})); res.Success {
		t.Fatal("empty keyword must fail")
	}
	if res := env.tool.Execute(env.ec(), "search", mustMarshal(t, map[string]string{"query": "旅行"})); res.Success {
		t.Fatal("semantic search without deps must fail")
	}

	// update/merge 参数校验。
	if res := env.tool.Execute(env.ec(), "update", mustMarshal(t, map[string]string{"event_id": "e1"})); res.Success {
		t.Fatal("update with no fields must fail")
	}
	if res := env.tool.Execute(env.ec(), "update", json.RawMessage(`{`)); res.Success {
		t.Fatal("update bad json must fail")
	}
	if res := env.tool.Execute(env.ec(), "merge", mustMarshal(t, map[string]string{"from_id": "a"})); res.Success {
		t.Fatal("merge missing to_id must fail")
	}
	if res := env.tool.Execute(env.ec(), "delete", mustMarshal(t, map[string]string{})); res.Success {
		t.Fatal("delete missing ref must fail")
	}
}

type failingToolEmbedder struct{}

func (failingToolEmbedder) Embed(context.Context, string) ([]float64, error) {
	return nil, context.Canceled
}
func (failingToolEmbedder) ModelName() string { return "fail" }

func TestHTMLArtifactConstructorPanics(t *testing.T) {
	real, _, images, cleanup := setupArtifactTool(t)
	defer cleanup()
	cases := []struct {
		name string
		fn   func()
	}{
		{"repo", func() { NewHTMLArtifactTool(nil, images, real.refs) }},
		{"images", func() { NewHTMLArtifactTool(real.repo, nil, real.refs) }},
		{"refs", func() { NewHTMLArtifactTool(real.repo, images, nil) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("nil dependency must panic")
				}
			}()
			tc.fn()
		})
	}
}

func TestPatchErrorMessageAndTags(t *testing.T) {
	cases := []struct {
		err  error
		want string
	}{
		{htmlpatch.ErrHashMismatch, "重新 html.get"},
		{htmlpatch.ErrStyleHash, "view=\"style\""},
		{htmlpatch.ErrRichBlock, "ops.html"},
		{htmlpatch.ErrNoSuchBlock, "view=\"outline\""},
		{htmlpatch.ErrNoHead, "整页改"},
		{htmlpatch.ErrEditConflict, "两次 patch"},
		{htmlpatch.ErrBadFragment, htmlpatch.ErrBadFragment.Error()},
		{htmlpatch.ErrBadAnchor, "父容器"},
		{htmlpatch.ErrNoInner, htmlpatch.ErrNoInner.Error()},
		{htmlpatch.ErrTextTooLong, htmlpatch.ErrTextTooLong.Error()},
		{htmlpatch.ErrDuplicateNID, htmlpatch.ErrDuplicateNID.Error()},
		{htmlpatch.ErrMixedOp, htmlpatch.ErrMixedOp.Error()},
		{htmlpatch.ErrNotTextBlock, htmlpatch.ErrNotTextBlock.Error()},
		{htmlpatch.ErrNotImageBlock, htmlpatch.ErrNotImageBlock.Error()},
		{htmlpatch.ErrBadImageRef, htmlpatch.ErrBadImageRef.Error()},
		{errors.New("other"), "修改页面失败"},
	}
	for _, tc := range cases {
		if got := patchErrorMessage(tc.err); !strings.Contains(got, tc.want) {
			t.Errorf("patchErrorMessage(%v) = %q, want contains %q", tc.err, got, tc.want)
		}
	}

	if _, msg := validateArtifactTags(""); !strings.Contains(msg, "必填") {
		t.Errorf("empty tags msg = %q", msg)
	}
	if _, msg := validateArtifactTags("a,b,c,d,e,f"); !strings.Contains(msg, "最多") {
		t.Errorf("too many tags msg = %q", msg)
	}
	got, msg := validateArtifactTags(" 旅行，手账 ")
	if msg != "" || got != "旅行,手账" {
		t.Errorf("normalize tags = %q %q", got, msg)
	}
}

func TestHTMLArtifactListTagsAndResultJSON(t *testing.T) {
	tl, _, _, cleanup := setupArtifactTool(t)
	defer cleanup()
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "u1"}
	res := tl.Execute(ec, "list_tags", nil)
	if !res.Success {
		t.Fatalf("list_tags: %+v", res)
	}
	if res := tl.Execute(ec, "list_tags", json.RawMessage(`{`)); res.Success {
		t.Fatal("bad json must fail")
	}
	if res := resultJSON(map[string]any{"ok": true}); !res.Success || !strings.Contains(string(res.Data), "ok") {
		t.Fatalf("resultJSON: %+v", res)
	}
}

func TestWebHelpers(t *testing.T) {
	ue := &webUpstreamError{Stage: "api", Status: 500, Reason: "target_error", Message: "boom"}
	if !strings.Contains(ue.Error(), "status=500") {
		t.Fatalf("Error() = %q", ue.Error())
	}
	if got := wrapWebNetworkError(context.Canceled); got.Reason != "canceled" {
		t.Errorf("canceled reason = %q", got.Reason)
	}
	if got := wrapWebNetworkError(context.DeadlineExceeded); got.Reason != "timeout" {
		t.Errorf("deadline reason = %q", got.Reason)
	}
	if got := wrapWebNetworkError(errors.New("boom")); got.Reason != "network_error" {
		t.Errorf("other reason = %q", got.Reason)
	}
	if clean, rid := splitWebRequestID("bad thing (request_id: abc-123)"); rid != "abc-123" || strings.Contains(clean, "request_id") {
		t.Errorf("splitWebRequestID = %q %q", clean, rid)
	}
	if clean, rid := splitWebRequestID("plain"); clean != "plain" || rid != "" {
		t.Errorf("splitWebRequestID plain = %q %q", clean, rid)
	}
	for status, want := range map[int]string{
		400: "bad_request", 401: "bad_key", 402: "insufficient_balance", 403: "blocked",
		404: "not_found", 408: "timeout", 429: "rate_limited", 500: "upstream_error",
	} {
		if got := webReasonForStatus(status); got != want {
			t.Errorf("webReasonForStatus(%d) = %q, want %q", status, got, want)
		}
	}
	for _, tc := range []struct {
		status int
		ct     string
		want   string
	}{
		{429, "text/html", "rate_limited"},
		{403, "text/html", "blocked"},
		{404, "text/html", "not_found"},
		{500, "text/html", "target_error"},
		{200, "image/png", "unsupported_content"},
		{200, "text/html", "upstream_only"},
		{200, "", "upstream_only"},
	} {
		if got, _ := classifyTargetResponse(tc.status, tc.ct); got != tc.want {
			t.Errorf("classifyTargetResponse(%d,%q) = %q, want %q", tc.status, tc.ct, got, tc.want)
		}
	}

	if reason, _, _ := probeFetchTarget(context.Background(), "://bad"); reason != "bad_url" {
		t.Errorf("bad url reason = %q", reason)
	}
	if reason, _, _ := probeFetchTarget(context.Background(), "http://localhost:1"); reason != "private_address" {
		t.Errorf("localhost reason = %q", reason)
	}
	if got := truncateRunes("abcdef", 3); got != "abc" {
		t.Errorf("truncateRunes = %q", got)
	}
	if got := truncateRunes("abc", 3); got != "abc" {
		t.Errorf("truncateRunes short = %q", got)
	}
	if webSymbolRatio("abc") != 0 || webSymbolRatio("") != 0 {
		t.Errorf("webSymbolRatio unexpected")
	}
}

type toolMockLLM struct {
	responses []llm.Message
	calls     int
}

func (m *toolMockLLM) ChatSync(context.Context, *llm.ChatRequest) (llm.Message, error) {
	if m.calls >= len(m.responses) {
		return llm.Message{}, errors.New("no more")
	}
	msg := m.responses[m.calls]
	m.calls++
	return msg, nil
}
func (m *toolMockLLM) Chat(context.Context, *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	return nil, errors.New("not implemented")
}
func (m *toolMockLLM) ChatWithRawJSON(context.Context, json.RawMessage) (llm.Message, error) {
	return llm.Message{}, errors.New("not implemented")
}
func (m *toolMockLLM) BuildSystemPrompt(base string, _ []llm.ToolDefinition) string { return base }
func (m *toolMockLLM) ModelName() string                                            { return "mock" }

func TestReminderGenerateContent(t *testing.T) {
	tl, cleanup := setupReminderTool(t)
	defer cleanup()
	ctx := context.Background()
	content := "明天下午三点开会"
	deadline := time.Now().Add(2 * time.Hour)

	// 直接插入 generating 行，避免 create_reminder 的异步 goroutine 与测试写 llmClient 竞争。
	newReminder := func(id string) {
		t.Helper()
		rem := &model.Reminder{
			ID: id, UserID: "u1", Content: content, Deadline: deadline,
			Status: model.ReminderStatusGenerating, NotificationTitle: reminderNotificationTitle,
		}
		if err := tl.reminderRepo.Create(ctx, rem); err != nil {
			t.Fatalf("seed reminder: %v", err)
		}
	}

	newReminder("reminder-0001")
	mock := &toolMockLLM{responses: []llm.Message{{
		Content: `{"notification_body":"三点开会别忘了","trigger_message":"三点开会，准备得怎么样了？"}`,
	}}}
	tl.llmClient = mock
	tl.generateContent(context.Background(), "reminder-0001", "u1", content, deadline)
	if mock.calls != 1 {
		t.Fatalf("expected 1 LLM call, got %d", mock.calls)
	}
	r, err := tl.reminderRepo.FindByID(ctx, "u1", "reminder-0001")
	if err != nil || r == nil || r.NotificationBody != "三点开会别忘了" || r.Status != model.ReminderStatusPending {
		t.Fatalf("generated content not persisted: %+v %v", r, err)
	}

	// nil client → 兜底文案。
	newReminder("reminder-0002")
	tl.llmClient = nil
	tl.generateContent(context.Background(), "reminder-0002", "u1", content, deadline)
	r, err = tl.reminderRepo.FindByID(ctx, "u1", "reminder-0002")
	if err != nil || r == nil || r.NotificationBody != "别忘了: "+content || r.Status != model.ReminderStatusPending {
		t.Fatalf("fallback not persisted: %+v %v", r, err)
	}
}
