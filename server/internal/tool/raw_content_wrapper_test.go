package tool

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"testing"
	"unicode/utf8"

	"xhan-helper/internal/config"
	"xhan-helper/internal/model"
)

func TestRawContentWrapper_DelegatesMetadata(t *testing.T) {
	inner := &governanceStubTool{
		name:    "demo",
		fns:     stubSchema("fetch", "search"),
		ro:      map[string]bool{"fetch": true, "search": true},
		catalog: &CatalogEntry{ShortDesc: "demo tool", Funcs: []string{"fetch", "search"}},
	}
	w := NewRawContentWrapper(inner, newFakeRawStore(), map[string]RawOverflowRule{})
	if w.Name() != "demo" || w.Description() != inner.Description() {
		t.Fatal("name/description not delegated")
	}
	if len(w.Functions()) != 2 || !w.ReadOnlyFuncs()["fetch"] {
		t.Fatal("functions/readonly not delegated")
	}
	entry, ok := w.Catalog()
	if !ok || entry.ShortDesc != "demo tool" {
		t.Fatalf("catalog not delegated: %+v %v", entry, ok)
	}
	plain := NewRawContentWrapper(&governanceStubTool{name: "plain"}, newFakeRawStore(), nil)
	if _, ok := plain.Catalog(); ok {
		t.Fatal("inner without CatalogProvider should return false")
	}
}

func TestRawContentWrapper_NilDepsPanic(t *testing.T) {
	for _, tc := range []struct {
		name string
		fn   func()
	}{
		{"nil inner", func() { NewRawContentWrapper(nil, newFakeRawStore(), nil) }},
		{"nil store", func() { NewRawContentWrapper(&governanceStubTool{name: "x"}, nil, nil) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatal("expected panic on nil dependency")
				}
			}()
			tc.fn()
		})
	}
}

func TestRawContentWrapper_StoreFailureFailsWithoutLeakingContent(t *testing.T) {
	store := newFakeRawStore()
	store.failStore = errors.New("db down")
	long := strings.Repeat("a", 100)
	inner := &governanceStubTool{
		name: "demo",
		run: func(*ExecuteContext, string, json.RawMessage) *Result {
			return &Result{Success: true, Data: json.RawMessage(`{"content":"` + long + `"}`)}
		},
	}
	rules := map[string]RawOverflowRule{
		"fetch": {
			ThresholdChars: 10,
			Extract: func(data json.RawMessage) (string, bool, error) {
				var d struct{ Content string }
				if err := json.Unmarshal(data, &d); err != nil {
					return "", false, err
				}
				return d.Content, true, nil
			},
			Project: func(data json.RawMessage, rawID string, total int) (json.RawMessage, error) {
				return json.RawMessage(`{"content":"projected"}`), nil
			},
		},
	}
	w := NewRawContentWrapper(inner, store, rules)
	res := w.Execute(&ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}, "fetch", nil)
	if res.Success {
		t.Fatal("store failure must fail the result (never fall back to full content)")
	}
	if res.Error == "" || len(res.Data) != 0 {
		t.Fatalf("failure should not carry data: %+v", res)
	}
}

func TestRawContentWrapper_SkipsWhenNotNeededFailedOrAlreadyProjected(t *testing.T) {
	store := newFakeRawStore()
	rule := RawOverflowRule{
		ThresholdChars: 5,
		Extract: func(data json.RawMessage) (string, bool, error) {
			return string(data), true, nil
		},
		Project: func(data json.RawMessage, rawID string, total int) (json.RawMessage, error) {
			return json.RawMessage(`{"ok":true}`), nil
		},
	}
	rules := map[string]RawOverflowRule{"f": rule}

	cases := []struct {
		name string
		res  *Result
	}{
		{"failed", &Result{Success: false, Error: "boom"}},
		{"already projected", &Result{Success: true, Data: json.RawMessage(`{"big":"1234567890"}`), Projected: true}},
		{"under threshold", &Result{Success: true, Data: json.RawMessage(`{}`)}},
	}
	for _, c := range cases {
		inner := &governanceStubTool{name: "demo", run: func(*ExecuteContext, string, json.RawMessage) *Result { return c.res }}
		got := NewRawContentWrapper(inner, store, rules).Execute(&ExecuteContext{}, "f", nil)
		if got != c.res {
			t.Errorf("%s: expected original result pointer unchanged, got %+v", c.name, got)
		}
	}
	if store.storeCall != 0 {
		t.Errorf("store should not be called, got %d calls", store.storeCall)
	}
	// 未命中规则也不动
	inner := &governanceStubTool{name: "demo", run: func(*ExecuteContext, string, json.RawMessage) *Result {
		return &Result{Success: true, Data: json.RawMessage(`{"big":"1234567890"}`)}
	}}
	got := NewRawContentWrapper(inner, store, rules).Execute(&ExecuteContext{}, "other", nil)
	if got.Projected || store.storeCall != 0 {
		t.Fatalf("unknown func should pass through: %+v", got)
	}
}

func TestRawContentWrapper_ExtractAndProjectErrors(t *testing.T) {
	store := newFakeRawStore()
	inner := &governanceStubTool{name: "demo", run: func(*ExecuteContext, string, json.RawMessage) *Result {
		return &Result{Success: true, Data: json.RawMessage(`{"content":"123456789012345"}`)}
	}}
	var buf strings.Builder
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })

	extractFail := NewRawContentWrapper(inner, store, map[string]RawOverflowRule{
		"f": {
			Extract: func(json.RawMessage) (string, bool, error) { return "", false, errors.New("bad shape") },
			Project: func(json.RawMessage, string, int) (json.RawMessage, error) { return nil, nil },
		},
	})
	res := extractFail.Execute(&ExecuteContext{}, "f", nil)
	if res.Success || res.Error == "" || len(res.Data) != 0 {
		t.Fatalf("extract error must fail closed (never leak original content): %+v", res)
	}
	if !strings.Contains(buf.String(), "raw extract failed") {
		t.Errorf("extract error should be logged: %s", buf.String())
	}
	if store.storeCall != 0 {
		t.Fatalf("store should not be called on extract error")
	}

	projectFail := NewRawContentWrapper(inner, store, map[string]RawOverflowRule{
		"f": {
			ThresholdChars: 1,
			Extract:        func(data json.RawMessage) (string, bool, error) { return string(data), true, nil },
			Project:        func(json.RawMessage, string, int) (json.RawMessage, error) { return nil, errors.New("bad project") },
		},
	})
	res = projectFail.Execute(&ExecuteContext{}, "f", nil)
	if res.Success || res.Error == "" {
		t.Fatalf("project error should fail result: %+v", res)
	}
	if !strings.Contains(buf.String(), "raw project failed") {
		t.Errorf("project error should be logged: %s", buf.String())
	}
}

func TestWebRawRules_SearchProjectsSummaryAndContent(t *testing.T) {
	longSummary := strings.Repeat("摘", 600)
	longContent := strings.Repeat("😀", 4500)
	data, err := json.Marshal(webSearchData{
		Today: "2026-12-17", RequestedCount: 5, ReturnedCount: 2,
		Results: []webSearchItem{
			{Title: "A", URL: "https://a", Summary: longSummary},
			{Title: "B", URL: "https://b", Content: longContent},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	store := newFakeRawStore()
	inner := &governanceStubTool{name: "web", run: func(*ExecuteContext, string, json.RawMessage) *Result {
		return &Result{Success: true, Data: data}
	}}
	cfg := config.WebToolsConfig{SearchCount: 5, MaxContentChars: 4000, SearchMaxChars: 6000, SearchSummaryMaxChars: 500}
	w := NewRawContentWrapper(inner, store, WebRawRules(cfg))
	res := w.Execute(&ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c9"}, "search", nil)
	if !res.Success || !res.Projected {
		t.Fatalf("should be projected: %+v", res)
	}
	var out webSearchData
	if err := json.Unmarshal(res.Data, &out); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(out.Results) != 2 {
		t.Fatalf("总预算足够装下两条（500+4000=4500 ≤ 6000），got %d", len(out.Results))
	}
	if utf8.RuneCountInString(out.Results[0].Summary) != 500 || !utf8.ValidString(out.Results[0].Summary) {
		t.Errorf("summary 应截到 500 rune 且合法 UTF-8，got %d", utf8.RuneCountInString(out.Results[0].Summary))
	}
	if utf8.RuneCountInString(out.Results[1].Content) != 4000 || !utf8.ValidString(out.Results[1].Content) {
		t.Errorf("content 应截到 4000 rune 且不劈 emoji，got %d", utf8.RuneCountInString(out.Results[1].Content))
	}
	if !out.Truncated || out.RawID == "" || out.TotalChars == 0 || out.Hint == "" || out.ReturnedCount != 2 {
		t.Errorf("投影元数据不全: %+v", out)
	}
	if !strings.Contains(out.Note, "截短") || strings.Contains(out.Note, "减少 count") {
		t.Errorf("未截条时 note 只说明截短，got %q", out.Note)
	}
	raw := store.rows[out.RawID]
	if raw == nil || raw.MimeType != "application/json" || !raw.Untrusted || raw.RefID != "c9" {
		t.Fatalf("raw 元数据不对: %+v", raw)
	}
	var orig webSearchData
	if err := json.Unmarshal([]byte(raw.Content), &orig); err != nil {
		t.Fatalf("raw 应是完整结果 JSON: %v", err)
	}
	if utf8.RuneCountInString(orig.Results[0].Summary) != 600 || utf8.RuneCountInString(orig.Results[1].Content) != 4500 {
		t.Errorf("raw 应保留未截断的完整条目，got summary=%d content=%d",
			utf8.RuneCountInString(orig.Results[0].Summary), utf8.RuneCountInString(orig.Results[1].Content))
	}
}

func TestWebRawRules_SearchFitsNoStore(t *testing.T) {
	data, _ := json.Marshal(webSearchData{
		Today: "2026-12-17", RequestedCount: 5, ReturnedCount: 1,
		Results: []webSearchItem{{Title: "A", URL: "https://a", Summary: "短摘要"}},
	})
	store := newFakeRawStore()
	inner := &governanceStubTool{name: "web", run: func(*ExecuteContext, string, json.RawMessage) *Result {
		return &Result{Success: true, Data: data}
	}}
	cfg := config.WebToolsConfig{MaxContentChars: 4000, SearchMaxChars: 6000, SearchSummaryMaxChars: 500}
	w := NewRawContentWrapper(inner, store, WebRawRules(cfg))
	res := w.Execute(&ExecuteContext{Ctx: context.Background()}, "search", nil)
	if !res.Success || res.Projected || store.storeCall != 0 {
		t.Fatalf("fits within limits should pass through: %+v storeCalls=%d", res, store.storeCall)
	}
	if string(res.Data) != string(data) {
		t.Fatal("data should be unchanged")
	}
}

func TestWebRawRules_SearchContentWithLongSummaryAlsoTriggers(t *testing.T) {
	// content 与 summary 同时存在且 content 未超限、summary 超限，也应触发投影。
	data, _ := json.Marshal(webSearchData{
		Today: "2026-12-17", RequestedCount: 24, ReturnedCount: 1,
		Results: []webSearchItem{{Title: "A", URL: "https://a", Summary: strings.Repeat("s", 501), Content: "short"}},
	})
	store := newFakeRawStore()
	inner := &governanceStubTool{name: "web", run: func(*ExecuteContext, string, json.RawMessage) *Result {
		return &Result{Success: true, Data: data}
	}}
	cfg := config.WebToolsConfig{MaxContentChars: 4000, SearchMaxChars: 6000, SearchSummaryMaxChars: 500}
	w := NewRawContentWrapper(inner, store, WebRawRules(cfg))
	res := w.Execute(&ExecuteContext{Ctx: context.Background()}, "search", nil)
	if !res.Success || !res.Projected {
		t.Fatalf("summary > 500 should trigger projection: %+v", res)
	}
	var out webSearchData
	if err := json.Unmarshal(res.Data, &out); err != nil {
		t.Fatal(err)
	}
	if utf8.RuneCountInString(out.Results[0].Summary) != 500 || out.Results[0].Content != "short" {
		t.Errorf("summary should be truncated, content kept: %+v", out.Results[0])
	}
}

func TestWebRawRules_FetchInvalidDataFailsClosed(t *testing.T) {
	store := newFakeRawStore()
	inner := &governanceStubTool{name: "web", run: func(*ExecuteContext, string, json.RawMessage) *Result {
		return &Result{Success: true, Data: json.RawMessage(`"not-an-object"`)}
	}}
	w := NewRawContentWrapper(inner, store, WebRawRules(config.WebToolsConfig{}))
	res := w.Execute(&ExecuteContext{}, "fetch", nil)
	if res.Success || res.Error == "" || len(res.Data) != 0 || store.storeCall != 0 {
		t.Fatalf("bad fetch shape must fail closed: %+v", res)
	}
}

func TestWebRawRules_ZeroConfigUsesNewDefaults(t *testing.T) {
	// 零值 cfg 兜底：fetch 正文 2500、search 总预算 3500（2026-12-18 调低，防回退旧值）
	store := newFakeRawStore()
	fetchInner := &governanceStubTool{name: "web", run: func(*ExecuteContext, string, json.RawMessage) *Result {
		b, _ := json.Marshal(map[string]string{"url": "https://e.com", "title": "T", "content": strings.Repeat("正", 2501)})
		return &Result{Success: true, Data: b}
	}}
	w := NewRawContentWrapper(fetchInner, store, WebRawRules(config.WebToolsConfig{}))
	res := w.Execute(&ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}, "fetch", nil)
	if !res.Success || !res.Projected {
		t.Fatalf("2501 字符 fetch 应触发零值默认投影: %+v", res)
	}
	var fetchOut map[string]any
	if err := json.Unmarshal(res.Data, &fetchOut); err != nil {
		t.Fatal(err)
	}
	if got := utf8.RuneCountInString(fetchOut["content"].(string)); got != 2500 {
		t.Errorf("fetch 默认截断应为 2500 rune, got %d", got)
	}

	// search：3 条各 1500 字符 → 零值预算 3500 只保留前 2 条
	searchData, err := json.Marshal(webSearchData{
		Today: "2026-12-18", RequestedCount: 3, ReturnedCount: 3,
		Results: []webSearchItem{
			{Title: "A", URL: "https://a", Content: strings.Repeat("a", 1500)},
			{Title: "B", URL: "https://b", Content: strings.Repeat("b", 1500)},
			{Title: "C", URL: "https://c", Content: strings.Repeat("c", 1500)},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	searchInner := &governanceStubTool{name: "web", run: func(*ExecuteContext, string, json.RawMessage) *Result {
		return &Result{Success: true, Data: searchData}
	}}
	sw := NewRawContentWrapper(searchInner, store, WebRawRules(config.WebToolsConfig{}))
	sres := sw.Execute(&ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}, "search", nil)
	if !sres.Success || !sres.Projected {
		t.Fatalf("4500 字符 search 应触发零值默认投影: %+v", sres)
	}
	var out webSearchData
	if err := json.Unmarshal(sres.Data, &out); err != nil {
		t.Fatal(err)
	}
	if out.ReturnedCount != 2 || len(out.Results) != 2 {
		t.Errorf("零值 search 总预算 3500 应只保留 2 条（3×1500），got returned=%d len=%d", out.ReturnedCount, len(out.Results))
	}
}

func TestWebRawRules_FetchStoresOnlyWhenOverMaxContent(t *testing.T) {
	store := newFakeRawStore()
	build := func(content string) *RawContentWrapper {
		inner := &governanceStubTool{name: "web", run: func(*ExecuteContext, string, json.RawMessage) *Result {
			b, _ := json.Marshal(map[string]string{"url": "https://e.com", "title": "T", "content": content})
			return &Result{Success: true, Data: b}
		}}
		return NewRawContentWrapper(inner, store, WebRawRules(config.WebToolsConfig{MaxContentChars: 10}))
	}
	res := build(strings.Repeat("正", 10)).Execute(&ExecuteContext{}, "fetch", nil)
	if res.Projected || store.storeCall != 0 {
		t.Fatalf("exactly at threshold should not project: %+v", res)
	}
	res = build(strings.Repeat("正", 11)).Execute(&ExecuteContext{Ctx: context.Background(), UserID: "u1", ConvID: "c1"}, "fetch", nil)
	if !res.Success || !res.Projected {
		t.Fatalf("over threshold should project: %+v", res)
	}
	var out map[string]any
	_ = json.Unmarshal(res.Data, &out)
	if out["truncated"] != true || out["raw_id"] == "" || out["total_chars"] != float64(11) {
		t.Errorf("pointer fields wrong: %v", out)
	}
	if utf8.RuneCountInString(out["content"].(string)) != 10 {
		t.Errorf("content should be truncated to 10 runes")
	}
	if raw := store.rows[out["raw_id"].(string)]; raw == nil || raw.RefType != model.RawContentRefConversation {
		t.Errorf("raw ref metadata wrong: %+v", raw)
	}
}
