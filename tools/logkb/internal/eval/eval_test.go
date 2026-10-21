package eval_test

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/embedding"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/eval"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/qdrant"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/retrieval"
)

func TestRunEvaluation(t *testing.T) {
	mockQdrant := qdrant.NewMockClient()
	mockEmb := &embedding.MockClient{Dim: 4}

	collName := "eval_coll"
	_ = mockQdrant.CreateStagingCollection(context.Background(), collName, 4, "Cosine")

	cardID := "a1b2c3d4e5f67890123456789abcdef0123456789abcdef0123456789abcdef0"
	_ = mockQdrant.UpsertBatch(context.Background(), collName, []qdrant.PointRecord{
		{
			ID: "pt-1",
			Vector: map[string][]float32{
				"log_dense":   {1, 0, 0, 0},
				"cause_dense": {1, 0, 0, 0},
			},
			Payload: map[string]interface{}{
				"card_id": cardID,
			},
		},
	})

	engine := retrieval.NewEngine(mockQdrant, mockEmb, "p-eval", "gen-eval")
	datasetPath := filepath.Join("..", "..", "testdata", "labeled_dataset.jsonl")

	report, err := eval.RunEvaluation(context.Background(), engine, collName, datasetPath)
	if err != nil {
		t.Fatalf("eval execution error: %v", err)
	}

	if report.TotalQueries != 2 {
		t.Errorf("expected 2 queries, got %d", report.TotalQueries)
	}
	if report.RecallAt1 <= 0 {
		t.Errorf("expected non-zero Recall@1, got %f", report.RecallAt1)
	}
}
