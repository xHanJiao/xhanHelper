package tool

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"xhan-helper/internal/app"
	"xhan-helper/internal/llm"
	"xhan-helper/internal/model"
)

type chunkVS struct {
	results []app.VectorMatch
}

func (v *chunkVS) Upsert(string, []float64, map[string]string) {}
func (v *chunkVS) Search(_ []float64, topK int, filter app.VectorFilter) []app.VectorMatch {
	var out []app.VectorMatch
	for _, r := range v.results {
		if filter == nil || filter(r.ID, nil, r.Metadata) {
			out = append(out, r)
		}
	}
	if len(out) > topK {
		out = out[:topK]
	}
	return out
}
func (v *chunkVS) GetVector(string) ([]float64, bool) { return nil, false }
func (v *chunkVS) Delete(string)                      {}
func (v *chunkVS) Size() int                          { return len(v.results) }

func chunkEmbedderServer(t *testing.T, fail bool) *llm.Embedder {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if fail {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"data": map[string]any{"embedding": []float64{1, 0}},
		})
	}))
	t.Cleanup(srv.Close)
	return llm.NewEmbedder("k", srv.URL, "test")
}

func TestSearchChunksAndHelpers(t *testing.T) {
	vs := &chunkVS{results: []app.VectorMatch{
		{ID: "chunk:memory:m1/0", Score: 0.9, Metadata: map[string]string{"type": model.VectorTypeChunk, "parent_type": "memory", "user_id": "u1"}},
		{ID: "chunk:memory:m1/1", Score: 0.8, Metadata: map[string]string{"type": model.VectorTypeChunk, "parent_type": "memory", "user_id": "u1"}},
		{ID: "chunk:memory:m2/0", Score: 0.7, Metadata: map[string]string{"type": model.VectorTypeChunk, "parent_type": "memory", "user_id": "u1"}},
		{ID: "chunk:note:n1/0", Score: 0.9, Metadata: map[string]string{"type": model.VectorTypeChunk, "parent_type": "note", "user_id": "u1"}},
		{ID: "chunk:memory:m3/0", Score: 0.9, Metadata: map[string]string{"type": model.VectorTypeChunk, "parent_type": "memory", "user_id": "u2"}},
	}}
	got := searchChunks(context.Background(), vs, chunkEmbedderServer(t, false), "u1", "查询", "memory", 2)
	if len(got) != 2 || got[0] != "m1" || got[1] != "m2" {
		t.Fatalf("unexpected parent ids: %v", got)
	}
	if got := searchChunks(context.Background(), vs, chunkEmbedderServer(t, true), "u1", "查询", "memory", 2); got != nil {
		t.Fatalf("embed error should return nil, got %v", got)
	}

	if got := dedupParents(nil, 5); len(got) != 0 {
		t.Fatalf("empty hits should return empty, got %v", got)
	}
	hits := []app.VectorMatch{{ID: "chunk:memory:m1/0"}, {ID: "chunk:memory:m1/1"}}
	got = dedupParents(hits, 5)
	if len(got) != 1 || got[0] != "m1" {
		t.Fatalf("dedup should drop duplicate parents: %v", got)
	}

	if formatMatchedChunks(nil) != "" {
		t.Fatal("empty chunks should format to empty")
	}
	text := formatMatchedChunks([]model.EmbeddingChunk{{Content: strings.Repeat("a", 200)}, {Content: "short"}})
	if !strings.Contains(text, strings.Repeat("a", 120)) || !strings.Contains(text, "short") {
		t.Fatalf("formatMatchedChunks wrong: %q", text)
	}
	res := marshalResult("x", 1)
	if !res.Success || !strings.Contains(string(res.Data), `"count":1`) {
		t.Fatalf("marshalResult: %+v", res)
	}
	if res := emptyResult("none"); res.Success != true || !strings.Contains(string(res.Data), `"count":0`) {
		t.Fatalf("emptyResult: %+v", res)
	}
	grouped := groupChunksByParent([]model.EmbeddingChunk{{ParentID: "a"}, {ParentID: "a"}, {ParentID: "b"}})
	if len(grouped["a"]) != 2 || len(grouped["b"]) != 1 {
		t.Fatalf("groupChunksByParent: %+v", grouped)
	}
}

// ===== seeder =====

type fakeToolRepo struct {
	active    []model.ToolRegistry
	created   []*model.ToolRegistry
	updated   []*model.ToolRegistry
	listErr   error
	createErr error
	updateErr error
}

func (f *fakeToolRepo) ListActiveTools(context.Context) ([]model.ToolRegistry, error) {
	return f.active, f.listErr
}
func (f *fakeToolRepo) CreateTool(_ context.Context, t *model.ToolRegistry) error {
	if f.createErr != nil {
		return f.createErr
	}
	f.created = append(f.created, t)
	return nil
}
func (f *fakeToolRepo) UpdateTool(_ context.Context, t *model.ToolRegistry) error {
	if f.updateErr != nil {
		return f.updateErr
	}
	f.updated = append(f.updated, t)
	return nil
}

type fakeEmbSaver struct {
	rows []*model.Embedding
	err  error
}

func (f *fakeEmbSaver) Upsert(_ context.Context, e *model.Embedding) error {
	if f.err != nil {
		return f.err
	}
	f.rows = append(f.rows, e)
	return nil
}

func TestSeedBuiltinTools_AllBranches(t *testing.T) {
	repo := &fakeToolRepo{active: []model.ToolRegistry{
		{ID: "t-retired", Name: "search_memories", UserID: systemUserID, Status: "active"},
		{ID: "t-missing-emb", Name: "bookkeeping", UserID: systemUserID, Status: "active"},
		{ID: "t-ok", Name: "datetime", UserID: systemUserID, Status: "active", EmbeddingID: "emb-1"},
	}}
	if err := SeedBuiltinTools(context.Background(), repo, nil, nil); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if len(repo.updated) != 2 { // retired inactive + missing embedding update
		t.Fatalf("expected 2 updates, got %d: %+v", len(repo.updated), repo.updated)
	}
	if repo.updated[0].Status != "inactive" {
		t.Errorf("retired tool not inactivated: %+v", repo.updated[0])
	}
	// 除已存在的 bookkeeping/datetime 外，其余 seed 都应创建。
	if len(repo.created) != len(builtinToolSeeds)-2 {
		t.Fatalf("created %d tools, want %d", len(repo.created), len(builtinToolSeeds)-2)
	}

	// 列表错误直接返回。
	if err := SeedBuiltinTools(context.Background(), &fakeToolRepo{listErr: errors.New("db")}, nil, nil); err == nil {
		t.Fatal("list error must surface")
	}

	// 创建/更新错误只记日志，继续后续 seed。
	bad := &fakeToolRepo{createErr: errors.New("create"), updateErr: errors.New("update"),
		active: []model.ToolRegistry{{ID: "t1", Name: "bookkeeping", UserID: systemUserID}}}
	if err := SeedBuiltinTools(context.Background(), bad, nil, nil); err != nil {
		t.Fatalf("create/update errors should not abort seed: %v", err)
	}
}

func TestSeedBuiltinTools_Embedding(t *testing.T) {
	repo := &fakeToolRepo{}
	saver := &fakeEmbSaver{}
	if err := SeedBuiltinTools(context.Background(), repo, chunkEmbedderServer(t, false), saver); err != nil {
		t.Fatalf("seed: %v", err)
	}
	if len(saver.rows) != len(builtinToolSeeds) {
		t.Fatalf("expected %d embeddings, got %d", len(builtinToolSeeds), len(saver.rows))
	}
	for _, row := range saver.rows {
		if row.EntityType != model.EntityTypeTool || row.Embedding == nil {
			t.Fatalf("bad embedding row: %+v", row)
		}
	}
	for _, created := range repo.created {
		if created.EmbeddingID != created.ID {
			t.Errorf("created tool %s missing embedding id", created.Name)
		}
	}

	// embed 失败 → 仍创建工具，但无 embedding。
	failRepo := &fakeToolRepo{}
	if err := SeedBuiltinTools(context.Background(), failRepo, chunkEmbedderServer(t, true), &fakeEmbSaver{}); err != nil {
		t.Fatalf("embed failure should not abort seed: %v", err)
	}
	for _, created := range failRepo.created {
		if created.EmbeddingID != "" {
			t.Errorf("embed failure must leave embedding id empty: %s", created.Name)
		}
	}

	// saver 失败 → 只记日志，工具照建且不带 embedding id。
	saverErr := &fakeEmbSaver{err: errors.New("save")}
	saverRepo := &fakeToolRepo{}
	if err := SeedBuiltinTools(context.Background(), saverRepo, chunkEmbedderServer(t, false), saverErr); err != nil {
		t.Fatalf("saver error should not abort seed: %v", err)
	}
	if len(saverRepo.created) != len(builtinToolSeeds) {
		t.Fatalf("saver error must still create all tools, got %d", len(saverRepo.created))
	}
	for _, created := range saverRepo.created {
		if created.EmbeddingID != "" {
			t.Errorf("saver error must leave embedding id empty: %s", created.Name)
		}
	}
}

// ===== logging wrapper =====

func TestLoggingWrapper(t *testing.T) {
	inner := NewDatetimeTool()
	var buf bytes.Buffer
	w := NewLoggingWrapper(inner, log.New(&buf, "", 0))
	if w.Name() != inner.Name() || w.Description() != inner.Description() ||
		len(w.Functions()) != len(inner.Functions()) || len(w.ReadOnlyFuncs()) != len(inner.ReadOnlyFuncs()) {
		t.Fatal("wrapper metadata not delegated")
	}
	if entry, ok := w.Catalog(); !ok || entry.ShortDesc == "" {
		t.Fatalf("wrapper catalog not delegated: %+v %v", entry, ok)
	}
	res := w.Execute(&ExecuteContext{}, "get_current_time", nil)
	if !res.Success {
		t.Fatalf("wrapper execute: %+v", res)
	}
	out := buf.String()
	if !strings.Contains(out, "datetime.get_current_time") || !strings.Contains(out, "INPUT") || !strings.Contains(out, "OUTPUT") {
		t.Fatalf("log output missing: %s", out)
	}

	// inner 不实现 CatalogProvider 时返回 false。
	plain := &plainTool{}
	if _, ok := NewLoggingWrapper(plain, log.New(&buf, "", 0)).Catalog(); ok {
		t.Fatal("plain tool should not expose catalog")
	}
}

type plainTool struct{}

func (plainTool) Name() string                   { return "plain" }
func (plainTool) Description() string            { return "plain" }
func (plainTool) Functions() []FuncSchema        { return nil }
func (plainTool) ReadOnlyFuncs() map[string]bool { return nil }
func (plainTool) Execute(*ExecuteContext, string, json.RawMessage) *Result {
	return &Result{Success: true}
}
