package tool

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"unicode/utf8"

	"xhan-helper/internal/agent/ctxresource"
	"xhan-helper/internal/model"
)

func TestNewProjector(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Fatal("nil store should panic")
		}
	}()
	NewProjector(nil, 100)
}

func TestProjector_DefaultMaxChars(t *testing.T) {
	p := NewProjector(newFakeRawStore(), 0)
	if p.maxChars != defaultProjectionMaxChars {
		t.Fatalf("maxChars=%d want %d", p.maxChars, defaultProjectionMaxChars)
	}
}

func TestProjector_UnderThresholdUntouched(t *testing.T) {
	store := newFakeRawStore()
	p := NewProjector(store, 1000)
	res := &Result{Success: true, Data: json.RawMessage(`{"text":"ok"}`)}
	got := p.ProjectResult(&ExecuteContext{Ctx: context.Background()}, ToolCall{Tool: "fs", Function: "read"}, res, true)
	if got != res || got.Projected || store.storeCall != 0 {
		t.Fatalf("under threshold must be untouched: got=%p res=%p projected=%v calls=%d", got, res, got.Projected, store.storeCall)
	}
}

func TestProjector_OverThresholdStoresRawAndReturnsPointerWithMeta(t *testing.T) {
	payload := strings.Repeat("😀", 600)
	data, _ := json.Marshal(map[string]any{
		"artifact_id": "a1", "title": "T", "type": "doc", "summary": "S",
		"id": "doc-1", "char_offset": 123, "has_more": true, "long_scalar": strings.Repeat("z", 200),
		"image_cards": []map[string]any{{"id": "img1", "url": "/api/images/img1/file"}},
		"payload":     payload,
	})
	store := newFakeRawStore()
	p := NewProjector(store, 100)
	res := &Result{Success: true, Data: data, Writes: []WorkerWrite{{Kind: "document", ID: "d1", Action: "updated"}}}
	expectedDataRunes := utf8.RuneCount(data)
	resCopy := *res
	got := p.ProjectResult(&ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"},
		ToolCall{Tool: "document", Function: "get_document"}, res, true)
	if !got.Success || !got.Projected || store.storeCall != 1 {
		t.Fatalf("expected projection: got=%+v calls=%d", got, store.storeCall)
	}
	if len(got.Writes) != 1 || got.Writes[0].ID != "d1" {
		t.Errorf("Writes should be preserved: %+v", got.Writes)
	}
	var ptr struct {
		RawID      string `json:"raw_id"`
		TotalChars int    `json:"total_chars"`
		Truncated  bool   `json:"truncated"`
		Preview    string `json:"preview"`
		Hint       string `json:"hint"`
		ArtifactID string `json:"artifact_id"`
		Title      string `json:"title"`
		Type       string `json:"type"`
		Summary    string `json:"summary"`
		ImageCards []struct {
			ID string `json:"id"`
		} `json:"image_cards"`
		ID         string `json:"id"`
		CharOffset int    `json:"char_offset"`
		HasMore    bool   `json:"has_more"`
		LongScalar string `json:"long_scalar"`
		Payload    string `json:"payload"`
	}
	if err := json.Unmarshal(got.Data, &ptr); err != nil {
		t.Fatalf("pointer must be valid JSON: %v (%s)", err, got.Data)
	}
	if ptr.RawID == "" || !ptr.Truncated || ptr.TotalChars != expectedDataRunes {
		t.Errorf("pointer contract wrong: %+v (want total=%d = raw Data runes)", ptr, expectedDataRunes)
	}
	if utf8.RuneCountInString(ptr.Preview) != projectionPreviewRunes || !utf8.ValidString(ptr.Preview) {
		t.Errorf("preview must be 500 runes and valid UTF-8, got %d", utf8.RuneCountInString(ptr.Preview))
	}
	if ptr.Hint == "" || !strings.Contains(ptr.Hint, "raw_content.read") {
		t.Errorf("hint should point to raw_content.read: %q", ptr.Hint)
	}
	if ptr.ArtifactID != "a1" || ptr.Title != "T" || ptr.Type != "doc" || ptr.Summary != "S" {
		t.Errorf("metadata not preserved: %+v", ptr)
	}
	if len(ptr.ImageCards) != 1 || ptr.ImageCards[0].ID != "img1" {
		t.Errorf("image_cards metadata lost (UI cards would disappear): %+v", ptr.ImageCards)
	}
	if ptr.ID != "doc-1" || ptr.CharOffset != 123 || ptr.HasMore != true {
		t.Errorf("small scalar metadata should be preserved: %+v", ptr)
	}
	if ptr.LongScalar != "" || ptr.Payload != "" {
		t.Errorf("large scalar fields must not be copied into pointer: long=%d payload=%d", len(ptr.LongScalar), len(ptr.Payload))
	}
	if len(got.Data) > 4096 {
		t.Errorf("pointer should stay small, got %d bytes", len(got.Data))
	}
	raw := store.rows[ptr.RawID]
	if raw == nil {
		t.Fatal("raw row missing")
	}
	if raw.Content != string(data) || raw.MimeType != "application/json" || raw.RefType != model.RawContentRefConversation ||
		raw.RefID != "c1" || raw.UserID != "u1" || raw.Untrusted {
		t.Errorf("raw row wrong: %+v", raw)
	}
	if raw.Content != string(resCopy.Data) {
		t.Errorf("raw should be original Data JSON")
	}
}

func TestProjector_UntrustedSourceMarksRawAndPointer(t *testing.T) {
	store := newFakeRawStore()
	p := NewProjector(store, 50)
	// task 结果带 untrusted 标记（worker 读过网页）：raw 行与指针都必须保留 untrusted
	res := &Result{Success: true, Data: json.RawMessage(`{"untrusted":true,"content":"` + strings.Repeat("页", 300) + `"}`)}
	got := p.ProjectResult(&ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"},
		ToolCall{Tool: "task", Function: "run"}, res, true)
	if !got.Projected {
		t.Fatal("expected projected")
	}
	var ptr struct {
		RawID     string `json:"raw_id"`
		Untrusted bool   `json:"untrusted"`
	}
	_ = json.Unmarshal(got.Data, &ptr)
	if !ptr.Untrusted || !store.rows[ptr.RawID].Untrusted {
		t.Fatalf("untrusted source must mark both raw row and pointer: ptr=%+v", ptr)
	}
	if !IsUntrustedToolResult(ToolCall{Tool: "raw_content", Function: "read"}, got) {
		t.Error("projected untrusted pointer must stay untrusted for provenance wrapping")
	}
}

func TestProjector_StoreFailureSemantics(t *testing.T) {
	store := newFakeRawStore()
	store.failStore = errors.New("db down")
	p := NewProjector(store, 50)
	big := json.RawMessage(`{"text":"` + strings.Repeat("x", 300) + `"}`)

	// 只读：返回失败，不把空/残片当成功
	roRes := &Result{Success: true, Data: big}
	got := p.ProjectResult(&ExecuteContext{Ctx: context.Background()}, ToolCall{Tool: "unified_search", Function: "search"}, roRes, true)
	if got.Success || got.Error == "" || len(got.Data) != 0 {
		t.Fatalf("readonly store failure should fail: %+v", got)
	}

	// 有副作用：保持成功，提示不要重复执行；保留 Writes / 元数据 / 预览
	wData, _ := json.Marshal(map[string]any{"artifact_id": "a1", "title": "T", "summary": "S", "untrusted": true, "bill_id": "bill-9", "image_cards": []map[string]string{{"id": "img1"}}, "text": strings.Repeat("x", 300)})
	writeRes := &Result{Success: true, Data: wData, Writes: []WorkerWrite{{Kind: "document", ID: "d1", Action: "updated"}}}
	got = p.ProjectResult(&ExecuteContext{Ctx: context.Background()}, ToolCall{Tool: "document", Function: "update_document"}, writeRes, false)
	if !got.Success || !got.Projected {
		t.Fatalf("side-effect store failure must stay success: %+v", got)
	}
	if len(got.Writes) != 1 {
		t.Errorf("Writes should be preserved")
	}
	var out map[string]any
	if err := json.Unmarshal(got.Data, &out); err != nil {
		t.Fatal(err)
	}
	if out["raw_store_failed"] != true || !strings.Contains(out["note"].(string), "请勿重复执行") {
		t.Errorf("missing raw_store_failed note: %v", out)
	}
	if out["artifact_id"] != "a1" || out["title"] != "T" || out["summary"] != "S" || out["untrusted"] != true {
		t.Errorf("metadata missing: %v", out)
	}
	if _, ok := out["preview"].(string); !ok {
		t.Errorf("preview missing: %v", out)
	}
	if _, ok := out["image_cards"]; !ok {
		t.Errorf("image_cards metadata missing in store-failure result: %v", out)
	}
	if out["bill_id"] != "bill-9" {
		t.Errorf("small scalar metadata missing in store-failure result: %v", out)
	}
	if _, has := out["raw_id"]; has {
		t.Errorf("failed store must not invent raw_id: %v", out)
	}
}

func TestProjector_SkipsFailedAndAlreadyProjected(t *testing.T) {
	store := newFakeRawStore()
	p := NewProjector(store, 10)
	failed := &Result{Success: false, Error: "boom"}
	if got := p.ProjectResult(&ExecuteContext{}, ToolCall{Tool: "fs", Function: "read"}, failed, true); got != failed {
		t.Fatal("failed result must stay untouched")
	}
	proj := &Result{Success: true, Data: json.RawMessage(`{"big":"` + strings.Repeat("x", 100) + `"}`), Projected: true}
	if got := p.ProjectResult(&ExecuteContext{}, ToolCall{Tool: "fs", Function: "read"}, proj, true); got != proj || store.storeCall != 0 {
		t.Fatal("already projected result must be skipped")
	}
	if got := p.ProjectResult(&ExecuteContext{}, ToolCall{Tool: "fs", Function: "read"}, nil, true); got != nil {
		t.Fatal("nil result must stay nil")
	}
	var nilP *Projector
	if got := nilP.ProjectResult(&ExecuteContext{}, ToolCall{}, failed, true); got != failed {
		t.Fatal("nil projector should pass through")
	}
}

func TestProjector_ClientPointerRuleFS(t *testing.T) {
	store := newFakeRawStore()
	p := NewProjector(store, 100) // 阈值设很小，验证指针规则优先于默认投影
	longPreview := strings.Repeat("行", 5000)
	data, _ := json.Marshal(map[string]any{
		"output_path": "/tmp/out.txt", "truncated": true, "total_bytes": 99999,
		"note": "full output saved", "preview": longPreview,
	})
	res := &Result{Success: true, Data: data}
	got := p.ProjectResult(&ExecuteContext{Ctx: context.Background()}, ToolCall{Tool: "fs", Function: "read"}, res, false)
	if !got.Success || !got.Projected || store.storeCall != 0 {
		t.Fatalf("fs pointer result should be clipped in place, not stored: %+v calls=%d", got, store.storeCall)
	}
	var out map[string]any
	if err := json.Unmarshal(got.Data, &out); err != nil {
		t.Fatal(err)
	}
	preview := out["preview"].(string)
	if !strings.HasPrefix(preview, strings.Repeat("行", 10)) {
		t.Errorf("preview head lost")
	}
	if utf8.RuneCountInString(preview) > clientPointerPreviewRunes+100 {
		t.Errorf("preview not clipped: %d runes", utf8.RuneCountInString(preview))
	}
	if !strings.Contains(preview, "preview 已截短") {
		t.Errorf("missing clip marker")
	}
	if out["output_path"] != "/tmp/out.txt" || out["truncated"] != true || out["total_bytes"] != float64(99999) || out["note"] != "full output saved" {
		t.Errorf("pointer fields lost: %v", out)
	}
	for _, fn := range []string{"glob", "grep"} {
		got := p.ProjectResult(&ExecuteContext{}, ToolCall{Tool: "fs", Function: fn}, &Result{Success: true, Data: data}, false)
		if !got.Projected || store.storeCall != 0 {
			t.Errorf("fs.%s should clip too", fn)
		}
	}
}

func TestProjector_ClientPointerRuleShell(t *testing.T) {
	store := newFakeRawStore()
	p := NewProjector(store, 100)
	longOutput := strings.Repeat("0123456789", 500) // 5000 runes
	data, _ := json.Marshal(map[string]any{
		"output_path": "/tmp/out.txt", "truncated": true, "exit_code": 0, "output": longOutput,
	})
	res := &Result{Success: true, Data: data}
	got := p.ProjectResult(&ExecuteContext{Ctx: context.Background()}, ToolCall{Tool: "shell", Function: "run"}, res, false)
	if !got.Success || !got.Projected || store.storeCall != 0 {
		t.Fatalf("shell pointer result should be clipped in place: %+v", got)
	}
	var out map[string]any
	if err := json.Unmarshal(got.Data, &out); err != nil {
		t.Fatal(err)
	}
	output := out["output"].(string)
	if !strings.HasSuffix(output, longOutput[len(longOutput)-clientPointerPreviewRunes:]) {
		t.Errorf("shell output should keep last 4000 runes")
	}
	if !strings.Contains(output, "output 尾部预览已截短") {
		t.Errorf("missing clip marker")
	}
	if out["output_path"] != "/tmp/out.txt" || out["truncated"] != true || out["exit_code"] != float64(0) {
		t.Errorf("pointer fields lost: %v", out)
	}
	// 未超 4000 字符不动
	shortData, _ := json.Marshal(map[string]any{"output_path": "/tmp/o", "output": "ok"})
	got = p.ProjectResult(&ExecuteContext{}, ToolCall{Tool: "shell", Function: "run"}, &Result{Success: true, Data: shortData}, false)
	if got.Projected || store.storeCall != 0 {
		t.Fatalf("short shell output should stay untouched: %+v", got)
	}
	// capture_truncated=true：裁剪标记不能宣称 output_path 完整（采集上限丢的字节无法恢复）
	capData, _ := json.Marshal(map[string]any{
		"output_path": "/tmp/partial.txt", "truncated": true, "capture_truncated": true,
		"note": "输出超过采集上限，output_path 不是完整输出", "output": longOutput,
	})
	got = p.ProjectResult(&ExecuteContext{Ctx: context.Background()}, ToolCall{Tool: "shell", Function: "run"}, &Result{Success: true, Data: capData}, false)
	if !got.Projected {
		t.Fatalf("capture_truncated shell result should be clipped: %+v", got)
	}
	var capOut map[string]any
	if err := json.Unmarshal(got.Data, &capOut); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(capOut["output"].(string), "capture_truncated=true") || strings.Contains(capOut["output"].(string), "完整内容见 output_path") {
		t.Errorf("capture_truncated marker must not claim output_path is complete: %.120s", capOut["output"])
	}
	if capOut["capture_truncated"] != true || capOut["note"] != "输出超过采集上限，output_path 不是完整输出" {
		t.Errorf("capture_truncated/note must be preserved: %v", capOut)
	}
	// 无 output_path 时走默认投影（超阈值则存 raw）
	noPathData := json.RawMessage(`{"exit_code":0,"output":"` + strings.Repeat("x", 300) + `"}`)
	noPath := &Result{Success: true, Data: noPathData}
	got = p.ProjectResult(&ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}, ToolCall{Tool: "shell", Function: "run"}, noPath, false)
	if !got.Projected || store.storeCall != 1 {
		t.Fatalf("without output_path should fall back to default projection: %+v", got)
	}
	// 非 run 函数不走指针规则
	got = p.ProjectResult(&ExecuteContext{Ctx: context.Background()}, ToolCall{Tool: "shell", Function: "list"}, &Result{Success: true, Data: shortData}, false)
	if got.Projected {
		t.Fatalf("shell.list should not use pointer rule")
	}
}

func TestProjector_ClientPagedEnvelopeExempt(t *testing.T) {
	store := newFakeRawStore()
	p := NewProjector(store, 50)
	big := json.RawMessage(`{"truncated":true,"page_token":"tok","page":"` + strings.Repeat("x", 100) + `"}`)
	// result_read_more 续读页：按函数名豁免
	if got := p.ProjectResult(&ExecuteContext{}, ToolCall{Tool: "browser", Function: "result_read_more"}, &Result{Success: true, Data: big}, false); got.Projected || store.storeCall != 0 {
		t.Fatalf("result_read_more must be exempt: %+v", got)
	}
	// 首页分页信封：truncated=true + non-empty page_token
	if got := p.ProjectResult(&ExecuteContext{}, ToolCall{Tool: "mcp", Function: "call"}, &Result{Success: true, Data: big}, false); got.Projected || store.storeCall != 0 {
		t.Fatalf("paged envelope must be exempt: %+v", got)
	}
	// truncated=true 但无 page_token：不是分页信封 → 走默认投影
	noToken := json.RawMessage(`{"truncated":true,"data":"` + strings.Repeat("x", 100) + `"}`)
	got := p.ProjectResult(&ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}, ToolCall{Tool: "mcp", Function: "call"}, &Result{Success: true, Data: noToken}, false)
	if !got.Projected || store.storeCall != 1 {
		t.Fatalf("truncated without page_token should be projected: %+v", got)
	}
}

func TestRegistry_ProjectorHook(t *testing.T) {
	store := newFakeRawStore()
	reg := NewRegistry()
	if reg.Projector() != nil {
		t.Fatal("projector should be nil before SetProjector")
	}
	reg.SetProjector(NewProjector(store, 50))
	if reg.Projector() == nil || reg.Projector().store != store {
		t.Fatal("Projector getter mismatch")
	}
	big := json.RawMessage(`{"payload":"` + strings.Repeat("x", 300) + `"}`)
	reg.Register(&governanceStubTool{
		name: "demo", fns: stubSchema("read", "write"),
		ro: map[string]bool{"read": true},
		run: func(_ *ExecuteContext, _ string, _ json.RawMessage) *Result {
			return &Result{Success: true, Data: big}
		},
	})
	reg.Register(&governanceStubTool{
		name: "small", fns: stubSchema("read"), ro: map[string]bool{"read": true},
		run: func(_ *ExecuteContext, _ string, _ json.RawMessage) *Result {
			return &Result{Success: true, Data: json.RawMessage(`{"ok":1}`)}
		},
	})
	got := reg.ExecuteByName(&ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}, "demo", "read", nil)
	if !got.Success || !got.Projected || store.storeCall != 1 {
		t.Fatalf("server tool should be projected: %+v calls=%d", got, store.storeCall)
	}
	small := reg.ExecuteByName(&ExecuteContext{}, "small", "read", nil)
	if small.Projected || string(small.Data) != `{"ok":1}` {
		t.Fatalf("small result should stay untouched: %+v", small)
	}
	// 写函数 store 失败时保留 success=true（不诱发重复执行）
	store.failStore = errors.New("db down")
	got = reg.ExecuteByName(&ExecuteContext{}, "demo", "write", nil)
	if !got.Success || !strings.Contains(string(got.Data), `"raw_store_failed":true`) {
		t.Fatalf("write store failure semantics wrong: %+v", got)
	}
}

// 投影不得丢 tool.Result.ResourceInject（event.get 大结果被投影后仍需把快照落 tool 消息 extra）。
func TestProjector_PreservesResourceInject(t *testing.T) {
	inj := &ctxresource.Inject{V: 1, Entries: []ctxresource.InjectEntry{{Kind: ctxresource.KindEvent, Reason: ctxresource.ReasonEventGet, EventID: "e1", Summary: "s"}}}
	res := &Result{Success: true, Data: json.RawMessage(`{"text":"` + strings.Repeat("x", 500) + `"}`), ResourceInject: inj}
	p := NewProjector(newFakeRawStore(), 50)
	got := p.ProjectResult(&ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}, ToolCall{Tool: "event", Function: "get"}, res, true)
	if !got.Projected || got.ResourceInject != inj {
		t.Fatalf("projected result lost ResourceInject: projected=%v inject=%v", got.Projected, got.ResourceInject)
	}
	// raw store 失败分支也保留
	badStore := &failingRawStore{}
	p2 := NewProjector(badStore, 50)
	res2 := &Result{Success: true, Data: json.RawMessage(`{"text":"` + strings.Repeat("x", 500) + `"}`), ResourceInject: inj}
	got2 := p2.ProjectResult(&ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}, ToolCall{Tool: "event", Function: "get"}, res2, false)
	if got2.ResourceInject != inj {
		t.Fatalf("raw-store-failure branch lost ResourceInject: %+v", got2)
	}
	res3 := &Result{Success: true, Data: json.RawMessage(`{"text":"` + strings.Repeat("x", 500) + `"}`), ResourceInject: inj}
	got3 := p2.ProjectResult(&ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}, ToolCall{Tool: "event", Function: "get"}, res3, true)
	if got3.ResourceInject != inj {
		t.Fatalf("readonly raw-store-failure branch lost ResourceInject: %+v", got3)
	}
}

type failingRawStore struct{}

func (f *failingRawStore) Store(context.Context, string, string, string, string, string, bool) (string, error) {
	return "", errors.New("store down")
}
func (f *failingRawStore) Get(context.Context, string, string) (*model.RawContent, error) {
	return nil, errors.New("not found")
}
