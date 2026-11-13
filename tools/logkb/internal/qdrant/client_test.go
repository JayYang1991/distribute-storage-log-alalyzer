package qdrant_test

import (
	"context"
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/qdrant"
)

func TestMockClientOperations(t *testing.T) {
	client := qdrant.NewMockClient()
	ctx := context.Background()

	// 1. Staging collection creation
	err := client.CreateStagingCollection(ctx, "test_staging", 1536, "Cosine")
	if err != nil {
		t.Fatalf("unexpected error creating collection: %v", err)
	}

	// 2. Batch upserting
	vec1 := make([]float32, 1536)
	vec1[0] = 1.0
	pt := qdrant.PointRecord{
		ID: "pt-001",
		Vector: map[string][]float32{
			"log_dense":   vec1,
			"cause_dense": vec1,
		},
		Payload: map[string]interface{}{
			"repo_id": "storage-engine",
		},
	}
	err = client.UpsertBatch(ctx, "test_staging", []qdrant.PointRecord{pt})
	if err != nil {
		t.Fatalf("unexpected error upserting points: %v", err)
	}

	// 3. Query
	qVec := make([]float32, 1536)
	qVec[0] = 1.0
	results, err := client.QueryVectors(ctx, "test_staging", "log_dense", qVec, 5)
	if err != nil {
		t.Fatalf("unexpected error querying vectors: %v", err)
	}
	if len(results) != 1 || results[0].ID != "pt-001" {
		t.Errorf("expected 1 result with id pt-001, got %v", results)
	}

	// 4. Activate alias
	prev, err := client.ActivateAlias(ctx, "active_alias", "test_staging")
	if err != nil {
		t.Fatalf("unexpected error activating alias: %v", err)
	}
	if prev != "" {
		t.Errorf("expected empty previous alias target, got %s", prev)
	}
	if client.Aliases["active_alias"] != "test_staging" {
		t.Errorf("alias not pointing to test_staging")
	}
}

func TestBuildPointPayload(t *testing.T) {
	c := &card.KnowledgeCard{
		CardID:        "card-123",
		RepoID:        "storage-engine",
		SourceCommit:  "abcdef1234567890abcdef1234567890abcdef12",
		Module:        "storage",
		Language:      "go",
		Log:           card.LogInfo{Level: "ERROR"},
		ParseQuality:  "full_ast",
		Review:        card.ReviewInfo{Status: "unreviewed"},
	}

	payload := qdrant.BuildPointPayload(c, "gen-001", "p-fingerprint")
	if payload["card_id"] != "card-123" {
		t.Errorf("expected card_id card-123, got %v", payload["card_id"])
	}
	if payload["generation_id"] != "gen-001" {
		t.Errorf("expected generation_id gen-001, got %v", payload["generation_id"])
	}
}

func TestCosineSimilarity(t *testing.T) {
	v1 := []float32{1.0, 0.0, 0.0}
	v2 := []float32{1.0, 0.0, 0.0}
	v3 := []float32{0.0, 1.0, 0.0}

	simSame := qdrant.CosineSimilarity(v1, v2)
	if simSame < 0.9999 {
		t.Errorf("expected sim 1.0 for identical vectors, got %f", simSame)
	}

	simOrth := qdrant.CosineSimilarity(v1, v3)
	if simOrth > 0.0001 {
		t.Errorf("expected sim 0.0 for orthogonal vectors, got %f", simOrth)
	}
}
