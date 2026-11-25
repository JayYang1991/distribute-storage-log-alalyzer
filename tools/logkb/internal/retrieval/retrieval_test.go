package retrieval_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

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

func TestParseRuntimeLogPrefix(t *testing.T) {
	cases := []struct {
		raw      string
		wantFunc string
		wantTID  string
		wantBody string
	}{
		{
			raw:      "[WriteBlock:142][tid:10293] write block 4096 failed, rc=-5",
			wantFunc: "WriteBlock",
			wantTID:  "10293",
			wantBody: "write block 4096 failed, rc=-5",
		},
		{
			raw:      "2026-11-25 10:00:00 ERROR [Engine::WriteBlock] [tid=99] disk full",
			wantFunc: "Engine::WriteBlock",
			wantTID:  "99",
			wantBody: "disk full",
		},
		{
			raw:      "WriteBlock(10293): write block failed",
			wantFunc: "WriteBlock",
			wantTID:  "10293",
			wantBody: "write block failed",
		},
	}

	for _, tc := range cases {
		got := retrieval.ParseRuntimeLogPrefix(tc.raw, "")
		if got.FuncName != tc.wantFunc || got.TID != tc.wantTID || got.CleanBody != tc.wantBody {
			t.Errorf("ParseRuntimeLogPrefix(%q) = %+v, want func=%q tid=%q body=%q",
				tc.raw, got, tc.wantFunc, tc.wantTID, tc.wantBody)
		}
	}
}

func TestRetrievalEngine_MacroPrefixSymbolAndTemplateBoost(t *testing.T) {
	mockQdrant := qdrant.NewMockClient()
	mockEmb := &embedding.MockClient{Dim: 4}

	collName := "macro_collection"
	_ = mockQdrant.CreateStagingCollection(context.Background(), collName, 4, "Cosine")

	// Card 1: different function, same vector
	point1 := qdrant.PointRecord{
		ID: "p-other",
		Vector: map[string][]float32{
			"log_dense":   {1, 0, 0, 0},
			"cause_dense": {1, 0, 0, 0},
		},
		Payload: map[string]interface{}{
			"card_id": "c-other",
			"card": map[string]interface{}{
				"card_id":        "c-other",
				"symbol":         "storage::Engine::ReadBlock",
				"symbol_aliases": []string{"Engine::ReadBlock", "ReadBlock"},
				"log": map[string]interface{}{
					"raw_format": "read block %lu failed",
				},
			},
		},
	}

	// Card 2: target function WriteBlock + matching template_parts
	point2 := qdrant.PointRecord{
		ID: "p-target",
		Vector: map[string][]float32{
			"log_dense":   {1, 0, 0, 0},
			"cause_dense": {1, 0, 0, 0},
		},
		Payload: map[string]interface{}{
			"card_id": "c-target",
			"card": map[string]interface{}{
				"card_id":        "c-target",
				"symbol":         "storage::Engine::WriteBlock",
				"symbol_aliases": []string{"Engine::WriteBlock", "WriteBlock"},
				"log": map[string]interface{}{
					"raw_format": "write block %lu failed, rc=%d",
					"parameters": []string{"block_id", "rc"},
					"template_parts": []map[string]interface{}{
						{"type": "literal", "value": "write block "},
						{"type": "placeholder", "value": "%lu"},
						{"type": "literal", "value": " failed, rc="},
						{"type": "placeholder", "value": "%d"},
					},
				},
			},
		},
	}

	_ = mockQdrant.UpsertBatch(context.Background(), collName, []qdrant.PointRecord{point1, point2})

	engine := retrieval.NewEngine(mockQdrant, mockEmb, "test-profile", "gen-001")
	res, err := engine.Search(context.Background(), collName, retrieval.QueryInput{
		RepoID:  "storage-engine",
		LogText: "[WriteBlock:142][tid:10293] write block 4096 failed, rc=-5",
		TopK:    5,
	})
	if err != nil {
		t.Fatalf("unexpected search error: %v", err)
	}
	if len(res.Matches) < 2 {
		t.Fatalf("expected 2 matches, got %d", len(res.Matches))
	}
	top := res.Matches[0]
	if top.CardID != "c-target" {
		t.Fatalf("expected c-target ranked first via symbol+template boost, got %s", top.CardID)
	}
	if top.MatchConfidence != "high" {
		t.Errorf("expected MatchConfidence 'high', got %q", top.MatchConfidence)
	}
	if top.MatchedParameters["func"] != "WriteBlock" || top.MatchedParameters["tid"] != "10293" {
		t.Errorf("expected func=WriteBlock and tid=10293 in MatchedParameters, got %+v", top.MatchedParameters)
	}
	if top.MatchedParameters["block_id"] != "4096" || top.MatchedParameters["rc"] != "-5" {
		t.Errorf("expected extracted template params block_id=4096 rc=-5, got %+v", top.MatchedParameters)
	}
}

func TestRetrievalEngine_ErrorCodeAndSameTIDContextBoost(t *testing.T) {
	mockQdrant := qdrant.NewMockClient()
	mockEmb := &embedding.MockClient{Dim: 4}

	collName := "tid_err_collection"
	_ = mockQdrant.CreateStagingCollection(context.Background(), collName, 4, "Cosine")

	point1 := qdrant.PointRecord{
		ID: "p-generic",
		Vector: map[string][]float32{
			"log_dense":   {1, 0, 0, 0},
			"cause_dense": {1, 0, 0, 0},
		},
		Payload: map[string]interface{}{
			"card_id": "c-generic",
			"card": map[string]interface{}{
				"card_id": "c-generic",
				"symbol":  "GenericOp",
				"log": map[string]interface{}{
					"raw_format": "operation failed",
				},
			},
		},
	}

	point2 := qdrant.PointRecord{
		ID: "p-diskfull",
		Vector: map[string][]float32{
			"log_dense":   {1, 0, 0, 0},
			"cause_dense": {1, 0, 0, 0},
		},
		Payload: map[string]interface{}{
			"card_id": "c-diskfull",
			"card": map[string]interface{}{
				"card_id": "c-diskfull",
				"symbol":  "storage::Engine::WriteBlock",
				"log": map[string]interface{}{
					"raw_format":     "disk full",
					"error_codes":    []string{"ERR_DISK_FULL"},
					"anchor_phrases": []string{"disk full"},
				},
			},
		},
	}

	_ = mockQdrant.UpsertBatch(context.Background(), collName, []qdrant.PointRecord{point1, point2})

	engine := retrieval.NewEngine(mockQdrant, mockEmb, "test-profile", "gen-001")
	res, err := engine.Search(context.Background(), collName, retrieval.QueryInput{
		RepoID:  "storage-engine",
		LogText: "[WriteBlock][tid:7788] write failed ERR_DISK_FULL",
		ContextLines: []string{
			"[WriteBlock][tid:7788] disk full detected",
			"[OtherFunc][tid:9999] unrelated",
		},
		TopK: 5,
	})
	if err != nil {
		t.Fatalf("unexpected search error: %v", err)
	}
	if len(res.Matches) < 2 || res.Matches[0].CardID != "c-diskfull" {
		t.Fatalf("expected c-diskfull ranked first via error_code+tid_context boost, got %+v", res.Matches)
	}
}

func TestRetrievalEngine_PartialTruncatedQueryAndDegraded(t *testing.T) {
	mockQdrant := qdrant.NewMockClient()
	mockEmb := &embedding.MockClient{Dim: 4}

	collName := "partial_collection"
	_ = mockQdrant.CreateStagingCollection(context.Background(), collName, 4, "Cosine")

	point1 := qdrant.PointRecord{
		ID: "p-unrelated",
		Vector: map[string][]float32{
			"log_dense":   {1, 0, 0, 0},
			"cause_dense": {1, 0, 0, 0},
		},
		Payload: map[string]interface{}{
			"card_id":     "c-unrelated",
			"search_text": "heartbeat ok",
			"card": map[string]interface{}{
				"card_id": "c-unrelated",
				"log": map[string]interface{}{
					"raw_format":     "heartbeat ok",
					"anchor_phrases": []string{"heartbeat ok"},
				},
			},
		},
	}

	point2 := qdrant.PointRecord{
		ID: "p-diskfull",
		Vector: map[string][]float32{
			"log_dense":   {1, 0, 0, 0},
			"cause_dense": {1, 0, 0, 0},
		},
		Payload: map[string]interface{}{
			"card_id":     "c-diskfull",
			"search_text": "disk full: free_bytes= required= block=",
			"card": map[string]interface{}{
				"card_id": "c-diskfull",
				"log": map[string]interface{}{
					"raw_format":     "disk full: free_bytes=%lu required=%lu block=%s",
					"anchor_phrases": []string{"disk full: free_bytes=", "required=", "block="},
				},
			},
		},
	}

	_ = mockQdrant.UpsertBatch(context.Background(), collName, []qdrant.PointRecord{point1, point2})

	// 1. Truncated query in normal RRF mode
	engine := retrieval.NewEngine(mockQdrant, mockEmb, "test-profile", "gen-001")
	res, err := engine.Search(context.Background(), collName, retrieval.QueryInput{
		LogText: "disk full: free_bytes",
		TopK:    5,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Matches) == 0 || res.Matches[0].CardID != "c-diskfull" {
		t.Fatalf("expected c-diskfull first for truncated query, got %+v", res.Matches)
	}
	if res.Matches[0].MatchConfidence != "medium" {
		t.Errorf("expected medium confidence on partial match, got %q", res.Matches[0].MatchConfidence)
	}

	// 2. Truncated query in degraded lexical mode
	degradedEngine := retrieval.NewEngine(mockQdrant, nil, "test-profile", "gen-001")
	dRes, err := degradedEngine.Search(context.Background(), collName, retrieval.QueryInput{
		LogText: "disk full: free_bytes",
		TopK:    5,
	})
	if err != nil {
		t.Fatalf("unexpected degraded error: %v", err)
	}
	if !dRes.Degraded || len(dRes.Matches) == 0 || dRes.Matches[0].CardID != "c-diskfull" {
		t.Fatalf("expected c-diskfull in degraded truncated query, got %+v", dRes.Matches)
	}
}

func TestRetrievalEngine_DegradedScrollHTTPClient(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/collections/prod_coll/points/scroll" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"result":{"points":[{"id":"p1","payload":{"card_id":"c-http-1","search_text":"disk full","card":{"card_id":"c-http-1","log":{"raw_format":"disk full: free_bytes=%lu","anchor_phrases":["disk full:"]}}}}]}}`))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()

	qClient := qdrant.NewHTTPClient(srv.URL, "", 5*time.Second)
	engine := retrieval.NewEngine(qClient, nil, "test-profile", "gen-001")
	res, err := engine.Search(context.Background(), "prod_coll", retrieval.QueryInput{
		RepoID:  "storage-engine",
		LogText: "disk full: free_bytes",
		TopK:    5,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.Degraded || len(res.Matches) != 1 || res.Matches[0].CardID != "c-http-1" {
		t.Fatalf("expected HTTP scroll degraded match c-http-1, got %+v", res.Matches)
	}
}

func TestExtractStackTraceFramesAndSparseBM25Rerank(t *testing.T) {
	frames := retrieval.ExtractStackTraceFrames([]string{
		`at com.storage.StorageNode.appendLog(StorageNode.java:42)`,
		`File "client.py", line 12, in write_chunk`,
		`#0 0x7f1234 in storage::Engine::WriteBlock (this=0x1)`,
		`dist-log-analyzer/internal/worker.(*Runner).Execute(0xc0001)`,
	})
	if len(frames) < 4 {
		t.Fatalf("expected extracted frames from Java/Python/C++/Go, got %+v", frames)
	}

	mockQdrant := qdrant.NewMockClient()
	mockEmb := &embedding.MockClient{Dim: 4}
	collName := "stack_bm25_coll"
	_ = mockQdrant.CreateStagingCollection(context.Background(), collName, 4, "Cosine")

	_ = mockQdrant.UpsertBatch(context.Background(), collName, []qdrant.PointRecord{
		{
			ID:     "p-other",
			Vector: map[string][]float32{"log_dense": {1, 0, 0, 0}, "cause_dense": {1, 0, 0, 0}},
			Payload: map[string]interface{}{
				"card_id": "c-other",
				"card": map[string]interface{}{
					"card_id": "c-other",
					"symbol":  "UnrelatedFunc",
					"log":     map[string]interface{}{"raw_format": "heartbeat ok"},
				},
			},
		},
		{
			ID:     "p-stack",
			Vector: map[string][]float32{"log_dense": {1, 0, 0, 0}, "cause_dense": {1, 0, 0, 0}},
			Payload: map[string]interface{}{
				"card_id": "c-stack",
				"card": map[string]interface{}{
					"card_id":        "c-stack",
					"symbol":         "storage::Engine::WriteBlock",
					"symbol_aliases": []string{"Engine::WriteBlock", "WriteBlock"},
					"log": map[string]interface{}{
						"raw_format":     "nvme queue timeout",
						"anchor_phrases": []string{"nvme queue timeout"},
					},
				},
			},
		},
	})

	engine := retrieval.NewEngine(mockQdrant, mockEmb, "test-profile", "gen-001")
	res, err := engine.Search(context.Background(), collName, retrieval.QueryInput{
		LogText: "nvme queue timeout",
		ContextLines: []string{
			"#0 0x7f1234 in storage::Engine::WriteBlock (this=0x1)",
		},
		TopK: 5,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Matches) == 0 || res.Matches[0].CardID != "c-stack" {
		t.Fatalf("expected c-stack ranked first via stack_frame+sparse_bm25, got %+v", res.Matches)
	}
}

func TestRetrievalEngine_ServerSparseRecallAndReviewStatus(t *testing.T) {
	mockQdrant := qdrant.NewMockClient()
	mockEmb := &embedding.MockClient{Dim: 4}
	collName := "sparse_review_coll"
	_ = mockQdrant.CreateStagingCollection(context.Background(), collName, 4, "Cosine")

	// Point 1: rejected card with matching dense vector
	// Point 2: accepted card with orthogonal dense vector {0,1,0,0} (misses dense query {1,0,0,0})
	//          but matches via server-side sparse_bm25 channel!
	sparseMap := retrieval.BuildSparseBM25Vector("rare_errno_9912 nvme reset")
	sv := qdrant.SparseVector{}
	for idx, val := range sparseMap {
		sv.Indices = append(sv.Indices, idx)
		sv.Values = append(sv.Values, val)
	}

	_ = mockQdrant.UpsertBatch(context.Background(), collName, []qdrant.PointRecord{
		{
			ID:     "p-rejected",
			Vector: map[string][]float32{"log_dense": {1, 0, 0, 0}, "cause_dense": {1, 0, 0, 0}},
			Payload: map[string]interface{}{
				"card_id": "c-rejected",
				"card": map[string]interface{}{
					"card_id": "c-rejected",
					"review":  map[string]interface{}{"status": "rejected"},
					"log":     map[string]interface{}{"raw_format": "generic error"},
				},
			},
		},
		{
			ID:            "p-accepted",
			Vector:        map[string][]float32{"log_dense": {0, 1, 0, 0}, "cause_dense": {0, 1, 0, 0}},
			SparseVectors: map[string]qdrant.SparseVector{"sparse_bm25": sv},
			Payload: map[string]interface{}{
				"card_id": "c-accepted",
				"card": map[string]interface{}{
					"card_id": "c-accepted",
					"review":  map[string]interface{}{"status": "accepted"},
					"log":     map[string]interface{}{"raw_format": "rare_errno_9912 nvme reset"},
				},
			},
		},
	})

	engine := retrieval.NewEngine(mockQdrant, mockEmb, "test-profile", "gen-001")
	res, err := engine.Search(context.Background(), collName, retrieval.QueryInput{
		LogText: "rare_errno_9912 nvme reset",
		TopK:    5,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(res.Matches) == 0 || res.Matches[0].CardID != "c-accepted" {
		t.Fatalf("expected c-accepted ranked first via server sparse_bm25 + accepted boost, got %+v", res.Matches)
	}
}
