package eval_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/embedding"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/eval"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/qdrant"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/retrieval"
)

type failingEmbeddingClient struct {
	dim int
}

func (f *failingEmbeddingClient) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	return nil, errors.New("embedding service down")
}

func (f *failingEmbeddingClient) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	return nil, errors.New("embedding service down")
}

func (f *failingEmbeddingClient) Dimensions() int { return f.dim }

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
				"card": &card.KnowledgeCard{
					CardID: cardID,
					Log:    card.LogInfo{RawFormat: "replica write failed peer=%s err=%d"},
					CandidateCauses: []card.CandidateCause{
						{CauseID: "cause-1", Description: "network timeout"},
					},
				},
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
	if report.PositiveQueries != 1 || report.NegativeQueries != 1 {
		t.Errorf("expected 1 positive and 1 negative query, got %d/%d", report.PositiveQueries, report.NegativeQueries)
	}
	if report.RecallAt1 != 1.0 {
		t.Errorf("expected Recall@1 == 1.0 on positive query, got %f", report.RecallAt1)
	}
	if report.CauseHitRate != 1.0 {
		t.Errorf("expected CauseHitRate == 1.0, got %f", report.CauseHitRate)
	}
	if report.FalsePositiveRate != 1.0 {
		// MockClient matches any vector when no threshold is applied on single point
		t.Errorf("expected FalsePositiveRate == 1.0 in single-point mock, got %f", report.FalsePositiveRate)
	}
	if report.DegradedRate != 0.0 {
		t.Errorf("expected DegradedRate == 0.0, got %f", report.DegradedRate)
	}
	if report.UncalibratedRate != 1.0 {
		t.Errorf("expected UncalibratedRate == 1.0 for vector uncalibrated matches, got %f", report.UncalibratedRate)
	}
	if _, ok := report.ByModule["replication"]; !ok {
		t.Errorf("expected module 'replication' in ByModule")
	}
}

func TestRunEvaluation_DegradedEmbeddingMetrics(t *testing.T) {
	mockQdrant := qdrant.NewMockClient()
	collName := "eval_degraded"
	_ = mockQdrant.CreateStagingCollection(context.Background(), collName, 4, "Cosine")

	cardID := "b1b2c3d4e5f67890123456789abcdef0123456789abcdef0123456789abcdef0"
	_ = mockQdrant.UpsertBatch(context.Background(), collName, []qdrant.PointRecord{
		{
			ID:     "pt-1",
			Vector: map[string][]float32{"log_dense": {1, 0, 0, 0}, "cause_dense": {1, 0, 0, 0}},
			Payload: map[string]interface{}{
				"card_id":     cardID,
				"search_text": "replica write failed",
				"card": &card.KnowledgeCard{
					CardID: cardID,
					Log:    card.LogInfo{RawFormat: "replica write failed"},
				},
			},
		},
	})

	dsPath := filepath.Join(t.TempDir(), "ds.jsonl")
	dsContent := `{"log_text": "replica write failed peer=node1", "expected_card_id": "` + cardID + `", "module": "storage"}
{"log_text": "completely unrelated heartbeat ok", "expected_card_id": "", "module": "health"}
`
	if err := os.WriteFile(dsPath, []byte(dsContent), 0644); err != nil {
		t.Fatal(err)
	}

	engine := retrieval.NewEngine(mockQdrant, &failingEmbeddingClient{dim: 4}, "p-eval", "gen-eval")
	report, err := eval.RunEvaluation(context.Background(), engine, collName, dsPath)
	if err != nil {
		t.Fatalf("eval failed: %v", err)
	}

	if report.DegradedRate != 1.0 {
		t.Errorf("expected DegradedRate == 1.0 when embedding fails, got %f", report.DegradedRate)
	}
	// Lexical fallback sets MatchConfidence="medium", not "uncalibrated"
	if report.UncalibratedRate != 0.0 {
		t.Errorf("expected UncalibratedRate == 0.0 for calibrated lexical fallback, got %f", report.UncalibratedRate)
	}
	if report.FalsePositiveRate != 0.0 {
		t.Errorf("expected FalsePositiveRate == 0.0 on unmatched negative query, got %f", report.FalsePositiveRate)
	}
	if report.RecallAt1 != 1.0 {
		t.Errorf("expected RecallAt1 == 1.0 via lexical fallback, got %f", report.RecallAt1)
	}
}

func TestRunEvaluation_MacroPartialAndErrorCode(t *testing.T) {
	mockQdrant := qdrant.NewMockClient()
	mockEmb := &embedding.MockClient{Dim: 4}
	collName := "eval_macro_coll"
	_ = mockQdrant.CreateStagingCollection(context.Background(), collName, 4, "Cosine")

	cardDisk := "c1b2c3d4e5f67890123456789abcdef0123456789abcdef0123456789abcdef0"
	cardNet := "d1b2c3d4e5f67890123456789abcdef0123456789abcdef0123456789abcdef0"
	_ = mockQdrant.UpsertBatch(context.Background(), collName, []qdrant.PointRecord{
		{
			ID:     "pt-disk",
			Vector: map[string][]float32{"log_dense": {1, 0, 0, 0}, "cause_dense": {1, 0, 0, 0}},
			Payload: map[string]interface{}{
				"card_id":     cardDisk,
				"search_text": "disk full: free_bytes= required=",
				"card": map[string]interface{}{
					"card_id":        cardDisk,
					"symbol":         "storage::Engine::WriteBlock",
					"symbol_aliases": []string{"Engine::WriteBlock", "WriteBlock"},
					"log": map[string]interface{}{
						"raw_format":     "disk full: free_bytes=%lu required=%lu",
						"error_codes":    []string{"ERR_DISK_FULL"},
						"anchor_phrases": []string{"disk full: free_bytes=", "required="},
					},
				},
			},
		},
		{
			ID:     "pt-net",
			Vector: map[string][]float32{"log_dense": {1, 0, 0, 0}, "cause_dense": {1, 0, 0, 0}},
			Payload: map[string]interface{}{
				"card_id":     cardNet,
				"search_text": "replica rpc timeout",
				"card": map[string]interface{}{
					"card_id":        cardNet,
					"symbol":         "rpc::Client::Send",
					"symbol_aliases": []string{"Client::Send", "Send"},
					"log": map[string]interface{}{
						"raw_format":     "replica rpc timeout peer=%s",
						"error_codes":    []string{"ETIMEDOUT"},
						"anchor_phrases": []string{"replica rpc timeout"},
					},
				},
			},
		},
	})

	dsPath := filepath.Join(t.TempDir(), "macro_ds.jsonl")
	dsContent := `{"log_text": "[WriteBlock:142][tid:10293] disk full: free_bytes=1024 required=4096", "expected_card_id": "` + cardDisk + `", "module": "storage"}
{"log_text": "disk full: free_bytes", "expected_card_id": "` + cardDisk + `", "module": "storage"}
{"log_text": "write failed ERR_DISK_FULL", "expected_card_id": "` + cardDisk + `", "module": "storage"}
{"log_text": "[Send:88][tid:2048] replica rpc timeout peer=node-2 ETIMEDOUT", "expected_card_id": "` + cardNet + `", "module": "rpc"}
`
	if err := os.WriteFile(dsPath, []byte(dsContent), 0644); err != nil {
		t.Fatal(err)
	}

	engine := retrieval.NewEngine(mockQdrant, mockEmb, "p-eval", "gen-eval")
	report, err := eval.RunEvaluation(context.Background(), engine, collName, dsPath)
	if err != nil {
		t.Fatalf("eval failed: %v", err)
	}
	if report.RecallAt1 != 1.0 || report.MRR != 1.0 {
		t.Errorf("expected RecallAt1=1.0 and MRR=1.0 on macro/partial/error-code benchmark, got Recall@1=%f MRR=%f", report.RecallAt1, report.MRR)
	}
}
