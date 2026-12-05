package tool

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"xhan-helper/internal/app"
	"xhan-helper/internal/model"
)

// 笔记写路径已从 Functions() 退役（record_memory 接管），但过渡期代码仍在。
// 这里直接测这些保留函数，锁定「即使被旧调用方误触发也不会写坏数据」的行为。
func TestNoteRecordNote_Branches(t *testing.T) {
	tl, cleanup := setupNoteTool(t)
	defer cleanup()
	ec := &ExecuteContext{Ctx: context.Background(), UserID: "u1"}

	if res := tl.recordNote(ec, json.RawMessage(`{`)); res.Success {
		t.Fatal("bad json must fail")
	}
	if res := tl.recordNote(ec, mustMarshal(t, map[string]string{})); res.Success {
		t.Fatal("missing topic/content must fail")
	}
	if res := tl.recordNote(ec, mustMarshal(t, map[string]string{
		"topic": "t", "content": strings.Repeat("字", maxNoteContentLen+1),
	})); res.Success {
		t.Fatal("overlong content must fail")
	}

	res := tl.recordNote(ec, mustMarshal(t, map[string]any{
		"topic": "旅行", "content": "短笔记", "tags": "t1,t2",
		"variables": map[string]string{"place": "杭州"},
	}))
	if !res.Success {
		t.Fatalf("record: %+v", res)
	}
	var note model.Note
	if err := json.Unmarshal(res.Data, &note); err != nil {
		t.Fatalf("decode note: %v", err)
	}
	if note.Variables == nil || !strings.Contains(*note.Variables, "杭州") {
		t.Fatalf("variables not persisted: %+v", note)
	}
	if _, err := tl.noteRepo.GetByID(context.Background(), note.ID, "u1"); err != nil {
		t.Fatalf("note not saved: %v", err)
	}
}

func TestNoteGetVersionsAndUpdate(t *testing.T) {
	tl, cleanup := setupNoteTool(t)
	defer cleanup()
	ctx := context.Background()
	ec := &ExecuteContext{Ctx: ctx, UserID: "u1"}
	note := &model.Note{ID: "note-1", UserID: "u1", Topic: "旧", Content: "旧内容", Tags: "a"}
	if err := tl.noteRepo.Create(ctx, note); err != nil {
		t.Fatalf("seed note: %v", err)
	}

	if res := tl.getNoteVersions(ec, json.RawMessage(`{`)); res.Success {
		t.Fatal("bad json must fail")
	}
	if res := tl.getNoteVersions(ec, mustMarshal(t, map[string]string{})); res.Success {
		t.Fatal("missing id must fail")
	}
	if res := tl.getNoteVersions(ec, mustMarshal(t, map[string]string{"id": "missing"})); res.Success {
		t.Fatal("missing note must fail")
	}
	res := tl.getNoteVersions(ec, mustMarshal(t, map[string]string{"id": "note-1"}))
	if !res.Success || !strings.Contains(string(res.Data), "versions") {
		t.Fatalf("versions: %+v", res)
	}

	if res := tl.updateNote(ec, json.RawMessage(`{`)); res.Success {
		t.Fatal("bad json must fail")
	}
	if res := tl.updateNote(ec, mustMarshal(t, map[string]string{})); res.Success {
		t.Fatal("missing id must fail")
	}
	if res := tl.updateNote(ec, mustMarshal(t, map[string]string{"id": "note-1", "content": strings.Repeat("字", maxNoteContentLen+1)})); res.Success {
		t.Fatal("overlong content must fail")
	}
	if res := tl.updateNote(ec, mustMarshal(t, map[string]string{"id": "missing"})); res.Success {
		t.Fatal("missing note must fail")
	}
	res = tl.updateNote(ec, mustMarshal(t, map[string]any{
		"id": "note-1", "topic": "新", "content": "新内容", "tags": "b",
		"variables": map[string]string{"k": "v"},
	}))
	if !res.Success {
		t.Fatalf("update: %+v", res)
	}
	got, err := tl.noteRepo.GetByID(ctx, "note-1", "u1")
	if err != nil || got.Content != "新内容" || got.Topic != "新" {
		t.Fatalf("note not updated: %+v %v", got, err)
	}
	// 只改 tags 不触发重新嵌入分支。
	if res := tl.updateNote(ec, mustMarshal(t, map[string]any{"id": "note-1", "tags": "c"})); !res.Success {
		t.Fatalf("tags-only update: %+v", res)
	}
}

func TestNoteRollbackAndEmbed(t *testing.T) {
	tl, cleanup := setupNoteTool(t)
	defer cleanup()
	ctx := context.Background()
	ec := &ExecuteContext{Ctx: ctx, UserID: "u1"}
	note := &model.Note{ID: "note-1", UserID: "u1", Topic: "t", Content: "v1"}
	if err := tl.noteRepo.Create(ctx, note); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if res := tl.updateNote(ec, mustMarshal(t, map[string]string{"id": "note-1", "content": "v2"})); !res.Success {
		t.Fatalf("update: %+v", res)
	}
	res := tl.rollbackNote(ec, json.RawMessage(`{`))
	if res.Success {
		t.Fatal("bad json must fail")
	}
	if res := tl.rollbackNote(ec, mustMarshal(t, map[string]any{"id": "note-1"})); res.Success {
		t.Fatal("missing version must fail")
	}
	if res := tl.rollbackNote(ec, mustMarshal(t, map[string]any{"id": "missing", "version": 1})); res.Success {
		t.Fatal("missing note must fail")
	}
	if res := tl.rollbackNote(ec, mustMarshal(t, map[string]any{"id": "note-1", "version": 999})); res.Success {
		t.Fatal("missing version must fail")
	}
	versions, err := tl.versionRepo.GetVersions(ctx, model.EntityTypeNote, "note-1")
	if err != nil || len(versions) == 0 {
		t.Fatalf("expected snapshot from update: %+v %v", versions, err)
	}
	// 失败的 rollback 也会先建快照；显式回滚到 v1。
	res = tl.rollbackNote(ec, mustMarshal(t, map[string]any{"id": "note-1", "version": 1}))
	if !res.Success {
		t.Fatalf("rollback: %+v", res)
	}
	got, err := tl.noteRepo.GetByID(ctx, "note-1", "u1")
	if err != nil || got == nil {
		t.Fatalf("find rolled back note: %v", err)
	}
	if got.Content != "v1" {
		t.Fatalf("rollback content = %q, want v1", got.Content)
	}

	// embedAll：成功路径写 full 向量；embed 失败只记日志；tags 走 concept。
	vs := &mockVS{}
	tl.vectorStore = vs
	tl.embedder = &mockNoteEmbedder{}
	tl.embedAll(ctx, &model.Note{ID: "note-2", UserID: "u1", Topic: "t", Content: "内容", Tags: "a,b"})
	if len(vs.upserted) != 1 || vs.upserted[0] != model.VectorPrefixNote+"note-2" {
		t.Fatalf("note vector not written: %+v", vs.upserted)
	}
	before := len(vs.upserted)
	tl.embedder = errNoteEmbedder{}
	tl.embedAll(ctx, &model.Note{ID: "note-3", UserID: "u1", Topic: "t", Content: "失败"})
	if len(vs.upserted) != before {
		t.Fatalf("failed embed must not write vector: %+v", vs.upserted)
	}
}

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
