package agent

import "testing"

// —— cosineSimilarity ——

func TestCosineSimilarity_Identical(t *testing.T) {
	a := []float64{1, 2, 3}
	b := []float64{1, 2, 3}
	sim := cosineSimilarity(a, b)
	if sim < 0.9999 {
		t.Errorf("expected ~1.0 for identical vectors, got %.6f", sim)
	}
}

func TestCosineSimilarity_Orthogonal(t *testing.T) {
	a := []float64{1, 0, 0}
	b := []float64{0, 1, 0}
	sim := cosineSimilarity(a, b)
	if sim != 0 {
		t.Errorf("expected 0 for orthogonal vectors, got %.6f", sim)
	}
}

func TestCosineSimilarity_Opposite(t *testing.T) {
	a := []float64{1, 0}
	b := []float64{-1, 0}
	sim := cosineSimilarity(a, b)
	if sim > -0.9999 {
		t.Errorf("expected ~-1.0 for opposite vectors, got %.6f", sim)
	}
}

func TestCosineSimilarity_DifferentLength(t *testing.T) {
	a := []float64{1, 2}
	b := []float64{1, 2, 3}
	sim := cosineSimilarity(a, b)
	if sim != 0 {
		t.Errorf("expected 0 for different length vectors, got %.6f", sim)
	}
}

func TestCosineSimilarity_ZeroVector(t *testing.T) {
	a := []float64{0, 0, 0}
	b := []float64{1, 2, 3}
	sim := cosineSimilarity(a, b)
	if sim != 0 {
		t.Errorf("expected 0 for zero vector, got %.6f", sim)
	}
}

func TestCosineSimilarity_AllZeros(t *testing.T) {
	a := []float64{0, 0}
	b := []float64{0, 0}
	sim := cosineSimilarity(a, b)
	if sim != 0 {
		t.Errorf("expected 0 for all-zero vectors, got %.6f", sim)
	}
}

func TestCosineSimilarity_AboveThreshold(t *testing.T) {
	// ~30° angle → cos ≈ 0.866
	a := []float64{1, 0}
	b := []float64{0.866, 0.5}
	sim := cosineSimilarity(a, b)
	if sim < 0.86 || sim > 0.87 {
		t.Errorf("expected ~0.866, got %.6f", sim)
	}
}

func TestCosineSimilarity_BelowThreshold(t *testing.T) {
	// ~60° angle → cos = 0.5
	a := []float64{1, 0}
	b := []float64{0.5, 0.866}
	sim := cosineSimilarity(a, b)
	if sim < 0.49 || sim > 0.51 {
		t.Errorf("expected ~0.5, got %.6f", sim)
	}
}

// —— getOrEmbedSummary ——
