package util

import (
	"math"
	"testing"
)

func TestCosineSimilarity(t *testing.T) {
	if got := CosineSimilarity([]float64{1, 0}, []float64{1, 0}); got != 1 {
		t.Fatalf("same = %v", got)
	}
	if got := CosineSimilarity([]float64{1, 0}, []float64{0, 1}); got != 0 {
		t.Fatalf("orthogonal = %v", got)
	}
	if got := CosineSimilarity(nil, []float64{1}); got != 0 {
		t.Fatalf("empty = %v", got)
	}
	if got := CosineSimilarity([]float64{1}, []float64{1, 2}); got != 0 {
		t.Fatalf("length mismatch = %v", got)
	}
	if got := CosineSimilarity([]float64{0, 0}, []float64{1, 0}); got != 0 {
		t.Fatalf("zero norm = %v", got)
	}
	if got := CosineSimilarity([]float64{1, 1}, []float64{1, 1}); math.Abs(got-1) > 1e-9 {
		t.Fatalf("diagonal = %v", got)
	}
}

func TestClusterVectors(t *testing.T) {
	if got := ClusterVectors(nil, 0.9); len(got) != 0 {
		t.Fatalf("empty clusters = %+v", got)
	}
	vecs := map[string][]float64{
		"a": {1, 0},
		"b": {0.99, 0.01},
		"c": {0, 1},
	}
	clusters := ClusterVectors(vecs, 0.9)
	if len(clusters) != 2 {
		t.Fatalf("clusters = %+v", clusters)
	}
	sizes := map[int]bool{}
	for _, c := range clusters {
		sizes[len(c.Members)] = true
		if c.MainTopic != c.Members[0] {
			t.Errorf("main topic %q not first member %v", c.MainTopic, c.Members)
		}
	}
	if !sizes[2] || !sizes[1] {
		t.Fatalf("cluster sizes = %+v", clusters)
	}
	// 阈值 0 → 全部合并。
	if got := ClusterVectors(vecs, -1); len(got) != 1 || len(got[0].Members) != 3 {
		t.Fatalf("all-merge = %+v", got)
	}
}
