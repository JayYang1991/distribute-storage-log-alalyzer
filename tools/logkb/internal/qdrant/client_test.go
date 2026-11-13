package qdrant_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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
		CardID:       "card-123",
		RepoID:       "storage-engine",
		SourceCommit: "abcdef1234567890abcdef1234567890abcdef12",
		Module:       "storage",
		Language:     "go",
		Log:          card.LogInfo{Level: "ERROR"},
		ParseQuality: "full_ast",
		Review:       card.ReviewInfo{Status: "unreviewed"},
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

func TestHTTPClientActivateAlias_UsesCollectionsAliasesEndpoint(t *testing.T) {
	aliases := map[string]string{}
	var postPaths []string
	var lastActions []map[string]interface{}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/aliases" {
			var list []map[string]string
			for a, c := range aliases {
				list = append(list, map[string]string{"alias_name": a, "collection_name": c})
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"result": map[string]interface{}{"aliases": list},
			})
			return
		}
		if r.Method == http.MethodPost && r.URL.Path == "/collections/aliases" {
			postPaths = append(postPaths, r.URL.Path)
			var body struct {
				Actions []map[string]interface{} `json:"actions"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Fatalf("decode actions: %v", err)
			}
			lastActions = body.Actions
			for _, act := range body.Actions {
				if del, ok := act["delete_alias"].(map[string]interface{}); ok {
					delete(aliases, del["alias_name"].(string))
				}
				if crt, ok := act["create_alias"].(map[string]interface{}); ok {
					aliases[crt["alias_name"].(string)] = crt["collection_name"].(string)
				}
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"result": true})
			return
		}
		http.Error(w, "unexpected path: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
	}))
	defer srv.Close()

	client := qdrant.NewHTTPClient(srv.URL, "test-key", 5*time.Second)
	ctx := context.Background()

	// First activation: create_alias only
	prev, err := client.ActivateAlias(ctx, "prod_kb", "kb_staging_run1")
	if err != nil {
		t.Fatalf("first ActivateAlias failed: %v", err)
	}
	if prev != "" {
		t.Fatalf("expected empty prev on first activation, got %q", prev)
	}
	if aliases["prod_kb"] != "kb_staging_run1" {
		t.Fatalf("expected alias prod_kb -> kb_staging_run1, got %v", aliases)
	}

	// Second activation: delete_alias + create_alias, returning previous target
	prev, err = client.ActivateAlias(ctx, "prod_kb", "kb_staging_run2")
	if err != nil {
		t.Fatalf("second ActivateAlias failed: %v", err)
	}
	if prev != "kb_staging_run1" {
		t.Fatalf("expected prev kb_staging_run1, got %q", prev)
	}
	if len(lastActions) != 2 {
		t.Fatalf("expected 2 actions (delete_alias + create_alias), got %d", len(lastActions))
	}
	if aliases["prod_kb"] != "kb_staging_run2" {
		t.Fatalf("expected alias prod_kb -> kb_staging_run2, got %v", aliases)
	}
	if len(postPaths) != 2 || postPaths[0] != "/collections/aliases" || postPaths[1] != "/collections/aliases" {
		t.Fatalf("expected POST /collections/aliases, got %v", postPaths)
	}
}
