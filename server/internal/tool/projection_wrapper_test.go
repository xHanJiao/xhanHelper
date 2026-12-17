package tool

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"strings"
	"testing"
)

func TestProjectionWrapper_DelegatesMetadataAndPanicsOnNil(t *testing.T) {
	inner := &governanceStubTool{
		name:    "html",
		fns:     stubSchema("get", "patch"),
		ro:      map[string]bool{"get": true, "patch": false},
		catalog: &CatalogEntry{ShortDesc: "html tool", Funcs: []string{"get", "patch"}},
	}
	w := NewProjectionWrapper(inner, nil)
	if w.Name() != "html" || w.Description() != inner.Description() || len(w.Functions()) != 2 || w.ReadOnlyFuncs()["patch"] {
		t.Fatal("metadata not delegated")
	}
	if entry, ok := w.Catalog(); !ok || entry.ShortDesc != "html tool" {
		t.Fatalf("catalog not delegated: %+v %v", entry, ok)
	}
	if _, ok := NewProjectionWrapper(&governanceStubTool{name: "p"}, nil).Catalog(); ok {
		t.Fatal("non-catalog inner should return false")
	}
	defer func() {
		if recover() == nil {
			t.Fatal("nil inner should panic")
		}
	}()
	NewProjectionWrapper(nil, nil)
}

func TestHTMLGetStubData(t *testing.T) {
	// 整页 html 无条件换 stub，即使很小
	doc := map[string]any{
		"artifact_id": "a1", "title": "手账", "summary": "摘要",
		"html": "<p>hi</p>",
	}
	stub, changed := HTMLGetStubData(doc)
	if !changed || stub["html_omitted"] != true || stub["page_bytes"] != len("<p>hi</p>") {
		t.Fatalf("full page should be stubbed: %+v", stub)
	}
	if _, has := stub["html"]; has {
		t.Fatal("stub must not carry html body")
	}
	if stub["artifact_id"] != "a1" || stub["title"] != "手账" || stub["summary"] != "摘要" {
		t.Fatalf("metadata missing: %+v", stub)
	}
	if !strings.Contains(stub["hint"].(string), "html.patch") || !strings.Contains(stub["hint"].(string), "insert") {
		t.Fatalf("hint should point to outline + patch: %v", stub["hint"])
	}

	// 空 html 字段也是整页结果（键存在即命中）
	if stub, changed := HTMLGetStubData(map[string]any{"html": ""}); !changed || stub["html_omitted"] != true || stub["page_bytes"] != 0 {
		t.Fatalf("empty html string should still stub: %+v %v", stub, changed)
	}
	// html:null 不算命中
	if _, changed := HTMLGetStubData(map[string]any{"html": nil}); changed {
		t.Fatal("null html must not be treated as page")
	}
	// outline（无 html/inner/outer）不换
	if _, changed := HTMLGetStubData(map[string]any{"artifact_id": "a1", "blocks": []any{}}); changed {
		t.Fatal("outline must not be stubbed")
	}

	// block：inner+outer 恰好 2048 不换，2049 换；保留 nid/artifact_id/title/summary
	exact := map[string]any{"inner": strings.Repeat("i", 1024), "outer": strings.Repeat("o", 1024)}
	if _, changed := HTMLGetStubData(exact); changed {
		t.Fatal("block exactly at 2KB threshold should not be stubbed")
	}
	big := map[string]any{
		"nid": "e5", "hash": "h", "artifact_id": "a1", "title": "T", "summary": "S",
		"inner": strings.Repeat("i", 1025), "outer": strings.Repeat("o", 1024),
	}
	stub, changed = HTMLGetStubData(big)
	if !changed || stub["block_omitted"] != true || stub["block_bytes"] != 2049 || stub["nid"] != "e5" {
		t.Fatalf("big block stub wrong: %+v", stub)
	}
	if _, has := stub["inner"]; has {
		t.Fatal("stub must not carry inner")
	}
	if _, has := stub["outer"]; has {
		t.Fatal("stub must not carry outer")
	}
	if stub["artifact_id"] != "a1" || stub["title"] != "T" || stub["summary"] != "S" {
		t.Fatalf("block metadata missing: %+v", stub)
	}
	if !strings.Contains(stub["hint"].(string), `view="block"`) {
		t.Fatalf("block hint should point to re-get block: %v", stub["hint"])
	}
	// 空 nid 不塞进 stub
	bigNoNid := map[string]any{"nid": "", "inner": strings.Repeat("i", 2049)}
	if stub, changed := HTMLGetStubData(bigNoNid); !changed {
		t.Fatal("should stub")
	} else if _, has := stub["nid"]; has {
		t.Fatalf("empty nid should be omitted: %+v", stub)
	}
}

func TestProjectionWrapper_HTMLGetFullAndBlock(t *testing.T) {
	pageData := func() json.RawMessage {
		b, _ := json.Marshal(map[string]any{
			"artifact_id": "a1", "title": "T", "summary": "S", "html": "<p>body</p>",
		})
		return b
	}
	var current json.RawMessage = pageData()
	inner := &governanceStubTool{name: "html", fns: stubSchema("get"), ro: map[string]bool{"get": true},
		run: func(*ExecuteContext, string, json.RawMessage) *Result {
			return &Result{Success: true, Data: current}
		}}
	w := NewProjectionWrapper(inner, map[string]ProjectionRule{"get": HTMLGetProjectionRule()})
	res := w.Execute(&ExecuteContext{Ctx: context.Background()}, "get", nil)
	if !res.Success || !res.Projected {
		t.Fatalf("expected projected result: %+v", res)
	}
	var stub map[string]any
	if err := json.Unmarshal(res.Data, &stub); err != nil {
		t.Fatalf("projected data must be valid JSON: %v", err)
	}
	if stub["html_omitted"] != true || stub["artifact_id"] != "a1" {
		t.Fatalf("unexpected stub: %+v", stub)
	}
	if _, has := stub["html"]; has {
		t.Fatal("html body leaked")
	}

	// 小块原样且不标记 Projected
	small, _ := json.Marshal(map[string]any{"nid": "e1", "inner": "42", "outer": "<div>42</div>"})
	current = small
	res = w.Execute(&ExecuteContext{}, "get", nil)
	if res.Projected || string(res.Data) != string(small) {
		t.Fatalf("small block should pass through: %+v", res)
	}

	// 已 Projected 跳过
	already := &Result{Success: true, Data: []byte(`{"html":"<p>x</p>"}`), Projected: true}
	inner.run = func(*ExecuteContext, string, json.RawMessage) *Result { return already }
	res = w.Execute(&ExecuteContext{}, "get", nil)
	if res != already || string(res.Data) != `{"html":"<p>x</p>"}` {
		t.Fatal("already projected result should not be touched twice")
	}

	// 失败结果跳过
	inner.run = func(*ExecuteContext, string, json.RawMessage) *Result { return &Result{Success: false, Error: "boom"} }
	res = w.Execute(&ExecuteContext{}, "get", nil)
	if res.Success || res.Error != "boom" {
		t.Fatalf("failed result should pass through: %+v", res)
	}
}

func TestProjectionWrapper_BadJSONAndRuleErrorsKeepOriginal(t *testing.T) {
	orig := json.RawMessage(`not json`)
	inner := &governanceStubTool{name: "html", fns: stubSchema("get"), run: func(*ExecuteContext, string, json.RawMessage) *Result {
		return &Result{Success: true, Data: orig}
	}}
	w := NewProjectionWrapper(inner, map[string]ProjectionRule{"get": HTMLGetProjectionRule()})
	res := w.Execute(&ExecuteContext{}, "get", nil)
	if res.Projected || string(res.Data) != string(orig) {
		t.Fatalf("invalid JSON data should be preserved untouched: %+v", res)
	}

	var buf strings.Builder
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	errRule := NewProjectionWrapper(inner, map[string]ProjectionRule{
		"get": {
			ThresholdChars: 1,
			Project: func(json.RawMessage, int) (json.RawMessage, error) {
				return nil, errors.New("project failed")
			},
		},
	})
	res = errRule.Execute(&ExecuteContext{}, "get", nil)
	if !res.Success || res.Projected || string(res.Data) != string(orig) {
		t.Fatalf("project error should preserve original: %+v", res)
	}
	if !strings.Contains(buf.String(), "projection failed") {
		t.Errorf("project error should be logged: %s", buf.String())
	}

	// 阈值：未超过阈值不调用 Project
	called := false
	thresholded := NewProjectionWrapper(inner, map[string]ProjectionRule{
		"get": {
			ThresholdChars: 100,
			Project: func(data json.RawMessage, total int) (json.RawMessage, error) {
				called = true
				return json.RawMessage(`{"changed":true}`), nil
			},
		},
	})
	res = thresholded.Execute(&ExecuteContext{}, "get", nil)
	if called || res.Projected || string(res.Data) != string(orig) {
		t.Fatalf("below threshold must not call project: called=%v res=%+v", called, res)
	}
	// 超过阈值 → 调用并标记 Projected
	inner.run = func(*ExecuteContext, string, json.RawMessage) *Result {
		return &Result{Success: true, Data: json.RawMessage(`{"v":"` + strings.Repeat("x", 200) + `"}`)}
	}
	res = thresholded.Execute(&ExecuteContext{}, "get", nil)
	if !called || !res.Projected || string(res.Data) != `{"changed":true}` {
		t.Fatalf("over threshold should project: called=%v res=%+v", called, res)
	}
	// 未命中函数不投影
	inner.run = func(*ExecuteContext, string, json.RawMessage) *Result {
		return &Result{Success: true, Data: json.RawMessage(`{"v":"` + strings.Repeat("x", 200) + `"}`)}
	}
	res = thresholded.Execute(&ExecuteContext{}, "other", nil)
	if res.Projected {
		t.Fatalf("unknown func should pass through: %+v", res)
	}
}
