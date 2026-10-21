package embedding_test

import (
	"context"
	"errors"
	"math"
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/embedding"
)

func TestValidateAndNormalize_Valid(t *testing.T) {
	vec := []float32{3.0, 4.0}
	err := embedding.ValidateAndNormalize(vec, 2, true)
	if err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}

	// 3/5 = 0.6, 4/5 = 0.8
	if math.Abs(float64(vec[0]-0.6)) > 1e-6 || math.Abs(float64(vec[1]-0.8)) > 1e-6 {
		t.Errorf("expected normalized vector [0.6, 0.8], got %v", vec)
	}
}

func TestValidateAndNormalize_DimMismatch(t *testing.T) {
	vec := []float32{1.0, 2.0}
	err := embedding.ValidateAndNormalize(vec, 3, true)
	if !errors.Is(err, embedding.ErrDimensionMismatch) {
		t.Errorf("expected ErrDimensionMismatch, got %v", err)
	}
}

func TestValidateAndNormalize_ZeroVector(t *testing.T) {
	vec := []float32{0.0, 0.0}
	err := embedding.ValidateAndNormalize(vec, 2, true)
	if !errors.Is(err, embedding.ErrZeroVector) {
		t.Errorf("expected ErrZeroVector, got %v", err)
	}
}

func TestValidateAndNormalize_NaN(t *testing.T) {
	vec := []float32{float32(math.NaN()), 1.0}
	err := embedding.ValidateAndNormalize(vec, 2, true)
	if !errors.Is(err, embedding.ErrNonFiniteVector) {
		t.Errorf("expected ErrNonFiniteVector, got %v", err)
	}
}

func TestMockClient(t *testing.T) {
	mock := &embedding.MockClient{Dim: 1536}
	vecs, err := mock.EmbedDocuments(context.Background(), []string{"test document"})
	if err != nil {
		t.Fatalf("unexpected mock error: %v", err)
	}
	if len(vecs) != 1 || len(vecs[0]) != 1536 {
		t.Errorf("expected 1 vector of dimension 1536, got %d vectors", len(vecs))
	}
}
