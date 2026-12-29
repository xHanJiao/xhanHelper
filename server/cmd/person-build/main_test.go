package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"xhan-helper/internal/llm"
)

type fakeBudgetInner struct {
	syncFn     func(context.Context, *llm.ChatRequest) (llm.Message, error)
	syncCalls  int
	chatCalls  int
	chatCh     chan *llm.StreamEvent
	chatErr    error
	rawCalls   int
	rawMsg     llm.Message
	rawErr     error
	promptOut  string
	modelName  string
	lastReqSys string
}

func (f *fakeBudgetInner) ChatSync(ctx context.Context, req *llm.ChatRequest) (llm.Message, error) {
	f.syncCalls++
	f.lastReqSys = req.SystemPrompt
	if f.syncFn == nil {
		return llm.Message{}, errors.New("unexpected ChatSync call")
	}
	return f.syncFn(ctx, req)
}

func (f *fakeBudgetInner) Chat(_ context.Context, _ *llm.ChatRequest) (<-chan *llm.StreamEvent, error) {
	f.chatCalls++
	return f.chatCh, f.chatErr
}

func (f *fakeBudgetInner) ChatWithRawJSON(_ context.Context, _ json.RawMessage) (llm.Message, error) {
	f.rawCalls++
	return f.rawMsg, f.rawErr
}

func (f *fakeBudgetInner) BuildSystemPrompt(base string, _ []llm.ToolDefinition) string {
	return f.promptOut + base
}

func (f *fakeBudgetInner) ModelName() string { return f.modelName }

func TestBudgetLLM_ChatSyncUsesReportedTokensAndHardStops(t *testing.T) {
	responses := []int{7, 5}
	idx := 0
	inner := &fakeBudgetInner{syncFn: func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		tokens := responses[idx]
		idx++
		return llm.Message{Content: "ok", Usage: &llm.Usage{TotalTokens: tokens}}, nil
	}}
	b := &budgetLLM{inner: inner, limit: 10}

	msg, err := b.ChatSync(context.Background(), &llm.ChatRequest{SystemPrompt: "sys"})
	if err != nil || msg.Content != "ok" {
		t.Fatalf("first call = %+v, %v", msg, err)
	}
	if b.used != 7 || inner.syncCalls != 1 {
		t.Fatalf("after first call used=%d calls=%d", b.used, inner.syncCalls)
	}
	if _, err := b.ChatSync(context.Background(), &llm.ChatRequest{}); err != nil {
		t.Fatalf("second call: %v", err)
	}
	if b.used != 12 || inner.syncCalls != 2 {
		t.Fatalf("after second call used=%d calls=%d", b.used, inner.syncCalls)
	}
	if _, err := b.ChatSync(context.Background(), &llm.ChatRequest{}); !errors.Is(err, errBudgetExhausted) {
		t.Fatalf("third call err = %v, want budget exhausted", err)
	}
	if inner.syncCalls != 2 {
		t.Errorf("inner must not be called once budget exhausted, calls=%d", inner.syncCalls)
	}
}

func TestBudgetLLM_ChatSyncFallbackEstimateAndError(t *testing.T) {
	inner := &fakeBudgetInner{syncFn: func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		return llm.Message{Content: "ijkl"}, nil
	}}
	b := &budgetLLM{inner: inner, limit: 100}
	_, err := b.ChatSync(context.Background(), &llm.ChatRequest{
		SystemPrompt: "abcd",
		Messages:     []llm.Message{{Role: "user", Content: "efgh"}},
	})
	if err != nil {
		t.Fatalf("ChatSync: %v", err)
	}
	// prompt 8 runes / 4 = 2；回复 4 runes / 4 = 1 → 3。
	if b.used != 3 {
		t.Errorf("fallback used = %d, want 3", b.used)
	}

	// Usage 存在但 TotalTokens=0 也走估算。
	inner.syncFn = func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		return llm.Message{Content: "1234", Usage: &llm.Usage{TotalTokens: 0}}, nil
	}
	b2 := &budgetLLM{inner: inner, limit: 100}
	if _, err := b2.ChatSync(context.Background(), &llm.ChatRequest{}); err != nil {
		t.Fatalf("ChatSync zero usage: %v", err)
	}
	if b2.used != 1 {
		t.Errorf("zero usage fallback used = %d, want 1", b2.used)
	}

	// 内部报错不扣预算、原样返回错误。
	innerErr := errors.New("llm down")
	inner.syncFn = func(context.Context, *llm.ChatRequest) (llm.Message, error) {
		return llm.Message{}, innerErr
	}
	b3 := &budgetLLM{inner: inner, limit: 100}
	if _, err := b3.ChatSync(context.Background(), &llm.ChatRequest{}); !errors.Is(err, innerErr) {
		t.Fatalf("error = %v, want inner error", err)
	}
	if b3.used != 0 {
		t.Errorf("used should stay 0 on error, got %d", b3.used)
	}
}

func TestBudgetLLM_ChatDelegationAndCap(t *testing.T) {
	ch := make(chan *llm.StreamEvent)
	inner := &fakeBudgetInner{chatCh: ch}
	blocked := &budgetLLM{inner: inner, limit: 10, used: 10}
	if _, err := blocked.Chat(context.Background(), &llm.ChatRequest{}); !errors.Is(err, errBudgetExhausted) {
		t.Fatalf("exhausted Chat err = %v", err)
	}
	if inner.chatCalls != 0 {
		t.Errorf("inner Chat must not be called when exhausted")
	}
	allowed := &budgetLLM{inner: inner, limit: 10, used: 1}
	got, err := allowed.Chat(context.Background(), &llm.ChatRequest{})
	if err != nil || got != ch {
		t.Fatalf("Chat = %v, %v; want same channel", got, err)
	}
	if inner.chatCalls != 1 {
		t.Errorf("inner Chat calls = %d", inner.chatCalls)
	}
	inner.chatErr = errors.New("chat boom")
	if _, err := allowed.Chat(context.Background(), &llm.ChatRequest{}); !errors.Is(err, inner.chatErr) {
		t.Fatalf("Chat error = %v", err)
	}
}

func TestBudgetLLM_OtherMethodsDelegate(t *testing.T) {
	inner := &fakeBudgetInner{rawMsg: llm.Message{Content: "raw"}, promptOut: "pre-", modelName: "flash-x"}
	b := &budgetLLM{inner: inner, limit: 10}

	msg, err := b.ChatWithRawJSON(context.Background(), json.RawMessage(`{"x":1}`))
	if err != nil || msg.Content != "raw" || inner.rawCalls != 1 {
		t.Errorf("ChatWithRawJSON = %+v, %v calls=%d", msg, err, inner.rawCalls)
	}
	if got := b.BuildSystemPrompt("base", nil); got != "pre-base" {
		t.Errorf("BuildSystemPrompt = %q", got)
	}
	if got := b.ModelName(); got != "flash-x" {
		t.Errorf("ModelName = %q", got)
	}
}

func TestWriteJSONReport(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "report.json")
	report := &buildReport{Action: "compare", Mode: "enrich", BudgetTokens: 1000, Error: "含中文"}
	if err := writeJSONReport(path, report); err != nil {
		t.Fatalf("writeJSONReport: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat report: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("new report perm = %o, want 600", perm)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read report: %v", err)
	}
	var got buildReport
	if err := json.Unmarshal(b, &got); err != nil {
		t.Fatalf("unmarshal report: %v", err)
	}
	if got.Action != "compare" || got.Mode != "enrich" || got.BudgetTokens != 1000 || got.Error != "含中文" {
		t.Errorf("report round trip = %+v", got)
	}

	// 覆盖已存在的宽权限文件后必须收紧回 0600（报告含个人数据）。
	wide := filepath.Join(dir, "wide.json")
	if err := os.WriteFile(wide, []byte("old"), 0o644); err != nil {
		t.Fatalf("seed wide file: %v", err)
	}
	if err := os.Chmod(wide, 0o644); err != nil {
		t.Fatalf("chmod wide file: %v", err)
	}
	if err := writeJSONReport(wide, map[string]any{"ok": true}); err != nil {
		t.Fatalf("overwrite wide report: %v", err)
	}
	info, err = os.Stat(wide)
	if err != nil {
		t.Fatalf("stat wide: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("overwritten report perm = %o, want 600", perm)
	}

	// 序列化失败返回错误且不创建文件。
	bad := filepath.Join(dir, "bad.json")
	if err := writeJSONReport(bad, make(chan int)); err == nil {
		t.Fatal("expected marshal error for chan value")
	}
	if _, err := os.Stat(bad); !os.IsNotExist(err) {
		t.Errorf("bad report file should not exist, stat err=%v", err)
	}

	// 写入路径不可用（目录）时返回错误。
	dirPath := filepath.Join(dir, "as-dir")
	if err := os.Mkdir(dirPath, 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := writeJSONReport(dirPath, map[string]any{"a": 1}); err == nil {
		t.Error("expected error writing report to directory path")
	}
}

func TestWriteLabelAndTimePtrText(t *testing.T) {
	if got := writeLabel(true); !strings.Contains(got, "--write") {
		t.Errorf("writeLabel(true) = %q", got)
	}
	if got := writeLabel(false); got != "dry-run" {
		t.Errorf("writeLabel(false) = %q", got)
	}
	if got := timePtrText(nil); got != "" {
		t.Errorf("timePtrText(nil) = %q", got)
	}
	zero := time.Time{}
	if got := timePtrText(&zero); got != "" {
		t.Errorf("timePtrText(zero) = %q", got)
	}
	ts := time.Date(2026, 12, 27, 1, 2, 3, 0, time.FixedZone("X", 8*3600))
	if got := timePtrText(&ts); got != "2026-12-26T17:02:03Z" {
		t.Errorf("timePtrText = %q", got)
	}
}

func TestValidateCLIFlags(t *testing.T) {
	base := cliFlags{budget: 1000}
	cases := []struct {
		name    string
		modify  func(*cliFlags)
		wantErr string
		want    string
	}{
		{"default compare", func(f *cliFlags) {}, "", "compare"},
		{"profile-only dry-run", func(f *cliFlags) { f.mode = "profile-only"; f.modeSet = true }, "", "profile-only"},
		{"enrich write", func(f *cliFlags) { f.mode = "enrich"; f.modeSet = true; f.write = true }, "", "enrich"},
		{"profile-only write", func(f *cliFlags) { f.mode = "profile-only"; f.modeSet = true; f.write = true }, "", "profile-only"},
		{"discover alone", func(f *cliFlags) { f.discover = true }, "", "compare"},
		{"discover with user/report/budget", func(f *cliFlags) { f.discover = true; f.userFlag = "u1"; f.budget = 500 }, "", "compare"},
		{"discover write", func(f *cliFlags) { f.discover = true; f.write = true }, "--discover 是只读报告模式", ""},
		{"discover explicit mode", func(f *cliFlags) { f.discover = true; f.mode = "enrich"; f.modeSet = true }, "--discover 不能与 --mode", ""},
		{"discover rollback", func(f *cliFlags) { f.discover = true; f.rollback = "r1" }, "--rollback/--rollback-batch", ""},
		{"discover rollback-batch", func(f *cliFlags) { f.discover = true; f.rollbackBatch = "b1" }, "--rollback/--rollback-batch", ""},
		{"discover list-runs", func(f *cliFlags) { f.discover = true; f.listRuns = true }, "--list-runs", ""},
		{"accept dry-run", func(f *cliFlags) { f.acceptFrom = "r.json"; f.acceptNames = "任幸,志菲" }, "", "discover-accept"},
		{"accept write", func(f *cliFlags) { f.acceptFrom = "r.json"; f.acceptNames = "任幸"; f.write = true }, "", "discover-accept"},
		{"accept with user/budget", func(f *cliFlags) {
			f.acceptFrom = "r.json"
			f.acceptNames = "任幸"
			f.userFlag = "u1"
			f.budget = 500
		}, "", "discover-accept"},
		{"accept missing from", func(f *cliFlags) { f.acceptNames = "任幸" }, "--accept-from 与 --accept 必须同时提供", ""},
		{"accept missing names", func(f *cliFlags) { f.acceptFrom = "r.json" }, "--accept-from 与 --accept 必须同时提供", ""},
		{"accept blank names", func(f *cliFlags) { f.acceptFrom = "r.json"; f.acceptNames = "  " }, "--accept-from 与 --accept 必须同时提供", ""},
		{"accept with discover", func(f *cliFlags) { f.acceptFrom = "r.json"; f.acceptNames = "任幸"; f.discover = true }, "--accept-from/--accept 不能与", ""},
		{"accept with mode", func(f *cliFlags) {
			f.acceptFrom = "r.json"
			f.acceptNames = "任幸"
			f.mode = "enrich"
			f.modeSet = true
		}, "--accept-from/--accept 不能与", ""},
		{"accept with list-runs", func(f *cliFlags) { f.acceptFrom = "r.json"; f.acceptNames = "任幸"; f.listRuns = true }, "--accept-from/--accept 不能与", ""},
		{"accept with rollback", func(f *cliFlags) { f.acceptFrom = "r.json"; f.acceptNames = "任幸"; f.rollback = "r1" }, "--accept-from/--accept 不能与", ""},
		{"accept zero budget", func(f *cliFlags) { f.acceptFrom = "r.json"; f.acceptNames = "任幸"; f.budget = 0 }, "--budget-tokens 必须 > 0", ""},
		{"list-runs discover", func(f *cliFlags) { f.listRuns = true; f.discover = true }, "--list-runs", ""},
		{"list-runs user", func(f *cliFlags) { f.listRuns = true; f.userFlag = "u1" }, "--list-runs", ""},
		{"rollback and rollback-batch", func(f *cliFlags) { f.rollback = "r1"; f.rollbackBatch = "b1" }, "--rollback 与 --rollback-batch 互斥", ""},
		{"rollback with write", func(f *cliFlags) { f.rollback = "r1"; f.write = true }, "--rollback/--rollback-batch", ""},
		{"rollback with budget", func(f *cliFlags) { f.rollback = "r1"; f.budgetSet = true }, "--rollback/--rollback-batch", ""},
		{"write without mode", func(f *cliFlags) { f.write = true }, "--write 必须显式指定", ""},
		{"write compare", func(f *cliFlags) { f.write = true; f.mode = "compare"; f.modeSet = true }, "--write 必须显式指定", ""},
		{"bad mode", func(f *cliFlags) { f.mode = "yolo"; f.modeSet = true }, "--mode 非法", ""},
		{"zero budget", func(f *cliFlags) { f.budget = 0 }, "--budget-tokens 必须 > 0", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := base
			tc.modify(&f)
			got, err := validateCLIFlags(f)
			if tc.wantErr == "" {
				if err != nil || got != tc.want {
					t.Fatalf("validateCLIFlags = %q, %v; want %q, nil", got, err, tc.want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want contains %q", err, tc.wantErr)
			}
		})
	}
}
