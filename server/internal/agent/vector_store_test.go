package agent

import (
	"testing"

	"xhan-helper/internal/agent/retrieval"
)

// TestVectorStore_Float32RoundTrip：Upsert(float64) → Search 排序与预期一致，GetVector 可读回。
func TestVectorStore_Float32RoundTrip(t *testing.T) {
	vs := NewVectorStore()
	vs.Upsert("a", []float64{1, 0, 0}, nil)
	vs.Upsert("b", []float64{0, 1, 0}, nil)
	vs.Upsert("c", []float64{0.9, 0.1, 0}, nil)

	res := vs.Search([]float64{1, 0, 0}, 2, nil)
	if len(res) != 2 {
		t.Fatalf("expected 2 results, got %d", len(res))
	}
	if res[0].ID != "a" || res[1].ID != "c" {
		t.Fatalf("unexpected order: %s, %s", res[0].ID, res[1].ID)
	}
	if v, ok := vs.GetVector("a"); !ok || len(v) != 3 {
		t.Fatalf("GetVector failed: %v %v", v, ok)
	}
}

// TestVectorStore_DeleteByIDs：批量删除命中项，未列出的保留。
func TestVectorStore_DeleteByIDs(t *testing.T) {
	vs := NewVectorStore()
	vs.Upsert("msg:1", []float64{1, 0}, map[string]string{"type": "msg"})
	vs.Upsert("msg:2", []float64{0, 1}, map[string]string{"type": "msg"})
	vs.Upsert("msg:3", []float64{1, 1}, map[string]string{"type": "msg"})

	vs.DeleteByIDs([]string{"msg:1", "msg:3", "msg:absent"})

	if vs.Size() != 1 {
		t.Fatalf("expected size 1, got %d", vs.Size())
	}
	if _, ok := vs.GetVector("msg:2"); !ok {
		t.Fatal("msg:2 should remain")
	}
}

func TestVectorStore_UpsertUpdateAndMetadata(t *testing.T) {
	vs := NewVectorStore()
	vs.Upsert("a", []float64{1, 0}, map[string]string{"type": "old"})
	vs.Upsert("a", []float64{0, 1}, map[string]string{"type": "new"})
	if vs.Size() != 1 {
		t.Fatalf("update must not grow store, size=%d", vs.Size())
	}
	if v, _ := vs.GetVector("a"); v[0] != 0 || v[1] != 1 {
		t.Fatalf("vector was not replaced: %v", v)
	}
	res := vs.Search([]float64{0, 1}, 1, nil)
	if len(res) != 1 || res[0].Metadata["type"] != "new" {
		t.Fatalf("metadata was not replaced: %+v", res)
	}

	// nil metadata on update keeps the old one; on insert creates an empty map.
	vs.Upsert("a", []float64{1, 1}, nil)
	res = vs.Search([]float64{1, 1}, 1, nil)
	if res[0].Metadata["type"] != "new" {
		t.Fatalf("nil metadata must keep previous: %+v", res[0].Metadata)
	}
	vs.Upsert("b", []float64{1, 0}, nil)
	stats := vs.Stats()
	if stats["total_entries"] != 2 {
		t.Fatalf("unexpected stats: %+v", stats)
	}
}

func TestVectorStore_SearchEdges(t *testing.T) {
	vs := NewVectorStore()
	if got := vs.Search([]float64{1, 0}, 5, nil); got != nil {
		t.Fatalf("empty store should return nil, got %+v", got)
	}

	vs.Upsert("a", []float64{1, 0}, map[string]string{"type": "msg"})
	vs.Upsert("b", []float64{0, 1}, map[string]string{"type": "mem"})

	if got := vs.Search([]float64{1, 0}, 0, nil); got != nil {
		t.Fatalf("topK<=0 should return nil, got %+v", got)
	}
	if got := vs.Search([]float64{1, 0}, 5, func(retrieval.Entry) bool { return false }); got != nil {
		t.Fatalf("filtered-out store should return nil, got %+v", got)
	}
	got := vs.Search([]float64{1, 0}, 5, func(e retrieval.Entry) bool { return e.Metadata["type"] == "msg" })
	if len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("filter should keep only msg, got %+v", got)
	}
	// topK > eligible 时返回全部，且按分数从高到低。
	got = vs.Search([]float64{1, 0}, 99, nil)
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("unexpected order: %+v", got)
	}
}

func TestVectorStore_DeleteSwapsLast(t *testing.T) {
	vs := NewVectorStore()
	vs.Upsert("a", []float64{1, 0}, nil)
	vs.Upsert("b", []float64{0, 1}, nil)
	vs.Upsert("c", []float64{1, 1}, nil)

	vs.Delete("a") // 不是最后一个 → 用尾元素补位
	if vs.Delete("a"); vs.Size() != 2 {
		t.Fatalf("deleting absent id must be a no-op, size=%d", vs.Size())
	}
	for _, id := range []string{"b", "c"} {
		if _, ok := vs.GetVector(id); !ok {
			t.Fatalf("%s should survive swap-remove", id)
		}
	}
	if _, ok := vs.GetVector("missing"); ok {
		t.Fatal("missing vector must report false")
	}
}

func TestVectorStore_DeleteByMetadataAndStats(t *testing.T) {
	vs := NewVectorStore()
	vs.Upsert("a", []float64{1, 0}, map[string]string{"type": "chunk"})
	vs.Upsert("b", []float64{1, 0}, map[string]string{"type": "chunk"})
	vs.Upsert("c", []float64{1, 0}, map[string]string{"type": "msg"})
	vs.Upsert("d", []float64{1, 0}, nil)

	if n := vs.DeleteByMetadata("type", "chunk"); n != 2 {
		t.Fatalf("expected 2 chunk deletions, got %d", n)
	}
	if n := vs.DeleteByMetadata("type", "absent"); n != 0 {
		t.Fatalf("expected no deletion, got %d", n)
	}
	stats := vs.Stats()
	byType, ok := stats["by_type"].(map[string]int)
	if !ok || byType["msg"] != 1 || byType["unknown"] != 1 {
		t.Fatalf("unexpected by_type: %+v", stats)
	}
	if stats["estimated_bytes"] != 16 { // 2 条 × 2 维 × 4 字节
		t.Fatalf("unexpected bytes: %+v", stats)
	}
}

func TestCosineSimilarity(t *testing.T) {
	if got := cosineSimilarity([]float64{1, 0}, []float64{0, 1}); got != 0 {
		t.Fatalf("orthogonal vectors should score 0, got %v", got)
	}
	if got := cosineSimilarity([]float64{1}, []float64{1, 2}); got != 0 {
		t.Fatalf("dimension mismatch should score 0, got %v", got)
	}
	if got := cosineSimilarity([]float64{0, 0}, []float64{1, 0}); got != 0 {
		t.Fatalf("zero vector should score 0, got %v", got)
	}
	if got := cosineSimilarity32([]float32{1, 0}, []float32{1, 0}); got != 1 {
		t.Fatalf("same vector should score 1, got %v", got)
	}
	if got := cosineSimilarity32([]float32{1}, []float32{1, 2}); got != 0 {
		t.Fatalf("dimension mismatch should score 0, got %v", got)
	}
	if got := toFloat32(nil); got != nil {
		t.Fatalf("toFloat32(nil) = %v", got)
	}
	if got := toFloat64(nil); got != nil {
		t.Fatalf("toFloat64(nil) = %v", got)
	}
}

func TestHeapTopK_Edges(t *testing.T) {
	if got := heapTopK(nil, 2); got != nil {
		t.Fatalf("empty candidates should return nil, got %+v", got)
	}
	cands := []candidate{{id: "a", score: 0.1}, {id: "b", score: 0.9}, {id: "c", score: 0.5}}
	if got := heapTopK(cands, 0); got != nil {
		t.Fatalf("k<=0 should return nil, got %+v", got)
	}
	if got := heapTopK(cands, 2); len(got) != 2 || got[0].ID != "b" || got[1].ID != "c" {
		t.Fatalf("unexpected top-k: %+v", got)
	}
}
