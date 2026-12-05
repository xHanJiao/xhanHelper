package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"xhan-helper/internal/app"
	"xhan-helper/internal/model"
)

// 笔记写路径已移除，只剩检索与作废。这里锁定语义检索的合并、过滤与失败分支。

type noteSemanticVS struct {
	full, chunk []app.VectorMatch
}

func (v *noteSemanticVS) Upsert(string, []float64, map[string]string) {}
func (v *noteSemanticVS) Search(_ []float64, _ int, filter app.VectorFilter) []app.VectorMatch {
	var out []app.VectorMatch
	for _, r := range append(append([]app.VectorMatch{}, v.full...), v.chunk...) {
		if filter == nil || filter(r.ID, nil, r.Metadata) {
			out = append(out, r)
		}
	}
	return out
}
func (v *noteSemanticVS) GetVector(string) ([]float64, bool) { return nil, false }
func (v *noteSemanticVS) Delete(string)                      {}
func (v *noteSemanticVS) Size() int                          { return len(v.full) + len(v.chunk) }

func TestNoteSemanticSearch(t *testing.T) {
	tl, cleanup := setupNoteTool(t)
	defer cleanup()
	ctx := context.Background()
	ec := &ExecuteContext{Ctx: ctx, UserID: "u1"}
	for _, n := range []model.Note{
		{ID: "note-a", UserID: "u1", Topic: "旅行", Content: "杭州"},
		{ID: "note-b", UserID: "u1", Topic: "记账", Content: "账单"},
	} {
		if err := tl.noteRepo.Create(ctx, &n); err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	vs := &noteSemanticVS{
		full: []app.VectorMatch{{ID: "note:note-a", Score: 0.8, Metadata: map[string]string{
			"type": model.VectorTypeNote, "user_id": "u1", "topic": "旅行",
		}}},
		chunk: []app.VectorMatch{{ID: model.ChunkVectorKey("note", "note-b", 0), Score: 0.9, Metadata: map[string]string{
			"type": model.VectorTypeChunk, "parent_type": "note", "user_id": "u1", "topic": "记账",
		}}},
	}
	tl.vectorStore = vs

	if res := tl.semanticSearch(ec, json.RawMessage(`{`)); res.Success {
		t.Fatal("bad json must fail")
	}
	if res := tl.semanticSearch(ec, mustMarshal(t, map[string]string{})); res.Success {
		t.Fatal("empty query must fail")
	}
	res := tl.semanticSearch(ec, mustMarshal(t, map[string]any{"query": "杭州", "top_k": 99}))
	if !res.Success {
		t.Fatalf("semantic: %+v", res)
	}
	var out struct {
		Total int `json:"total"`
		Notes []struct {
			ID    string  `json:"id"`
			Score float64 `json:"relevance_score"`
		} `json:"notes"`
	}
	if err := json.Unmarshal(res.Data, &out); err != nil || out.Total != 2 {
		t.Fatalf("semantic result: %s (%v)", res.Data, err)
	}
	for _, n := range out.Notes {
		if n.ID == "note-a" && n.Score != 0.8 {
			t.Errorf("note-a score = %v", n.Score)
		}
	}
	// topic 过滤：只留旅行。
	res = tl.semanticSearch(ec, mustMarshal(t, map[string]any{"query": "杭州", "topic": "旅行"}))
	if !res.Success || !strings.Contains(string(res.Data), "note-a") || strings.Contains(string(res.Data), "note-b") {
		t.Fatalf("topic filter failed: %s", res.Data)
	}
	// 无命中返回 0。
	tl.vectorStore = &noteSemanticVS{}
	if res := tl.semanticSearch(ec, mustMarshal(t, map[string]any{"query": "无"})); !res.Success || !strings.Contains(string(res.Data), `"total":0`) {
		t.Fatalf("empty search: %+v", res)
	}
	// embed 失败。
	tl.embedder = errNoteEmbedder{}
	if res := tl.semanticSearch(ec, mustMarshal(t, map[string]any{"query": "x"})); res.Success {
		t.Fatal("embed error must fail")
	}
}

type errNoteEmbedder struct{}

func (errNoteEmbedder) Embed(context.Context, string) ([]float64, error) {
	return nil, context.Canceled
}
func (errNoteEmbedder) ModelName() string { return "err" }
