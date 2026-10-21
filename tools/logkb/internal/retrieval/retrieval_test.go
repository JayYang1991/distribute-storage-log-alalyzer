package retrieval_test

import (
	"context"
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/embedding"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/qdrant"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/retrieval"
)

func TestRetrievalEngine_RRF(t *testing.T) {
	mockQdrant := qdrant.NewMockClient()
	mockEmb := &embedding.MockClient{Dim: 4}

	collName := "test_collection"
	_ = mockQdrant.CreateStagingCollection(context.Background(), collName, 4, "Cosine")

	point1 := qdrant.PointRecord{
		ID: "p-001",
		Vector: map[string][]float32{
			"log_dense":   {1, 0, 0, 0},
			"cause_dense": {1, 0, 0, 0},
		},
		Payload: map[string]interface{}{
			"card_id": "c-001",
			"card": map[string]interface{}{
				"card_id": "c-001",
			},
		},
	}
	_ = mockQdrant.UpsertBatch(context.Background(), collName, []qdrant.PointRecord{point1})

	engine := retrieval.NewEngine(mockQdrant, mockEmb, "test-profile", "gen-001")

	res, err := engine.Search(context.Background(), collName, retrieval.QueryInput{
		RepoID:  "storage-engine",
		LogText: "replica write failed",
		TopK:    5,
	})
	if err != nil {
		t.Fatalf("unexpected search error: %v", err)
	}

	if res.Status != "matched" {
		t.Errorf("expected matched status, got %s", res.Status)
	}
	if len(res.Matches) != 1 {
		t.Fatalf("expected 1 match, got %d", len(res.Matches))
	}
	if res.Matches[0].CardID != "c-001" {
		t.Errorf("expected card c-001, got %s", res.Matches[0].CardID)
	}
}

func TestRetrievalEngine_DegradedMode(t *testing.T) {
	mockQdrant := qdrant.NewMockClient()
	// embeddingClient is nil to simulate embedding unavailability
	engine := retrieval.NewEngine(mockQdrant, nil, "test-profile", "gen-001")

	res, err := engine.Search(context.Background(), "test_collection", retrieval.QueryInput{
		LogText: "any error log",
		TopK:    5,
	})
	if err != nil {
		t.Fatalf("unexpected search error: %v", err)
	}

	if !res.Degraded {
		t.Errorf("expected degraded=true when embedding is nil, got false")
	}
	if len(res.Warnings) == 0 {
		t.Errorf("expected warning message explaining degraded mode")
	}
}

