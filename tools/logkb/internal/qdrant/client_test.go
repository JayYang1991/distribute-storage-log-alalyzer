package qdrant_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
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

func TestHTTPClient_QueryVectorsFilteredAndScroll(t *testing.T) {
	var seenSearchFilter bool
	var seenScroll bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/collections/c1/points/search":
			raw, _ := io.ReadAll(r.Body)
			if strings.Contains(string(raw), `"filter"`) && strings.Contains(string(raw), `"storage-engine"`) {
				seenSearchFilter = true
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":[{"id":"p1","score":0.95,"payload":{"card_id":"card-1","repo_id":"storage-engine"}}]}`))
		case "/collections/c1/points/scroll":
			seenScroll = true
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":{"points":[{"id":"p1","payload":{"card_id":"card-1","search_text":"disk full"}}]}}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := qdrant.NewHTTPClient(srv.URL, "k", 5*time.Second)
	pts, err := client.QueryVectorsFiltered(context.Background(), "c1", "log_dense", []float32{1, 0}, 5, map[string]string{"repo_id": "storage-engine"})
	if err != nil || len(pts) != 1 || !seenSearchFilter {
		t.Fatalf("QueryVectorsFiltered failed: err=%v len=%d seenFilter=%v", err, len(pts), seenSearchFilter)
	}

	sPts, err := client.ScrollByPayload(context.Background(), "c1", map[string]string{"repo_id": "storage-engine"}, 10)
	if err != nil || len(sPts) != 1 || !seenScroll {
		t.Fatalf("ScrollByPayload failed: err=%v len=%d seenScroll=%v", err, len(sPts), seenScroll)
	}

	tPts, err := client.ScrollByTextQuery(context.Background(), "c1", "disk full", map[string]string{"repo_id": "storage-engine"}, 50)
	if err != nil || len(tPts) != 1 {
		t.Fatalf("ScrollByTextQuery failed: err=%v len=%d", err, len(tPts))
	}
}

func TestHTTPClient_SparseSchemaUpsertAndScrollPagination(t *testing.T) {
	var seenSparseSchema bool
	var seenUpsertSparse bool
	scrollPage := 0

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		switch {
		case r.Method == http.MethodPut && r.URL.Path == "/collections/c_sparse":
			if strings.Contains(string(raw), `"sparse_vectors"`) && strings.Contains(string(raw), `"sparse_bm25"`) {
				seenSparseSchema = true
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPut && r.URL.Path == "/collections/c_sparse/points":
			if strings.Contains(string(raw), `"sparse_bm25"`) && strings.Contains(string(raw), `"indices"`) {
				seenUpsertSparse = true
			}
			w.WriteHeader(http.StatusOK)
		case r.Method == http.MethodPost && r.URL.Path == "/collections/c_sparse/points/scroll":
			scrollPage++
			w.Header().Set("Content-Type", "application/json")
			if scrollPage == 1 {
				_, _ = w.Write([]byte(`{"result":{"points":[{"id":"p1","payload":{"card_id":"c1"}}],"next_page_offset":"off-2"}}`))
			} else {
				_, _ = w.Write([]byte(`{"result":{"points":[{"id":"p2","payload":{"card_id":"c2"}}],"next_page_offset":null}}`))
			}
		default:
			http.Error(w, "unexpected: "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}))
	defer srv.Close()

	client := qdrant.NewHTTPClient(srv.URL, "k", 5*time.Second)
	ctx := context.Background()

	if err := client.CreateStagingCollection(ctx, "c_sparse", 4, "Cosine"); err != nil || !seenSparseSchema {
		t.Fatalf("CreateStagingCollection failed: err=%v seenSparseSchema=%v", err, seenSparseSchema)
	}
	err := client.UpsertBatch(ctx, "c_sparse", []qdrant.PointRecord{{
		ID:            "p1",
		Vector:        map[string][]float32{"log_dense": {1, 0, 0, 0}},
		SparseVectors: map[string]qdrant.SparseVector{"sparse_bm25": {Indices: []uint32{1, 2}, Values: []float32{0.6, 0.8}}},
		Payload:       map[string]interface{}{"card_id": "c1"},
	}})
	if err != nil || !seenUpsertSparse {
		t.Fatalf("UpsertBatch sparse failed: err=%v seenUpsertSparse=%v", err, seenUpsertSparse)
	}

	pts, err := client.ScrollByTextQuery(ctx, "c_sparse", "disk", nil, 10)
	if err != nil || len(pts) != 2 || scrollPage != 2 {
		t.Fatalf("expected 2 paginated scroll points across 2 pages, got err=%v len=%d pages=%d", err, len(pts), scrollPage)
	}
}
