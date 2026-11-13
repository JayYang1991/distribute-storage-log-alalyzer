package bundle_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/bundle"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/embedding"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/qdrant"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/retrieval"
)

func TestCleanRoomImportAndQueryWithoutLLMOrSourceRepo(t *testing.T) {
	cleanDir := t.TempDir()
	bundlePath := filepath.Join(cleanDir, "clean_kb.tar.gz")

	// 1. Prepare card
	sampleCardPath := filepath.Join("..", "..", "testdata", "sample_card.json")
	cardData, err := os.ReadFile(sampleCardPath)
	if err != nil {
		t.Fatalf("failed to read sample_card.json: %v", err)
	}

	var sampleCard card.KnowledgeCard
	if err := json.Unmarshal(cardData, &sampleCard); err != nil {
		t.Fatalf("failed to parse card: %v", err)
	}

	manifest := &bundle.Manifest{
		FormatVersion:               bundle.BundleFormatVersion,
		SchemaVersion:               card.CardSchemaVersion,
		ToolVersion:                 "1.0.0",
		GenerationID:                "gen-clean-room",
		CreatedAt:                   time.Now().UTC().Format(time.RFC3339),
		Sources:                     []bundle.SourceRef{{RepoID: "storage-engine", Commit: "1234567890abcdef1234567890abcdef12345678"}},
		EmbeddingProfileFingerprint: "p-test",
		NormalizationVersion:        "1.0.0",
		VectorNames:                 []string{"log_dense", "cause_dense"},
		Dimensions:                  4,
		Distance:                    "Cosine",
		CardCount:                   1,
		PointCount:                  1,
		SelectedSiteCount:           1,
		ExcludedSiteCount:           0,
		FailedSiteCount:             0,
		Partial:                     false,
		PayloadProjectionVersion:    "1.0.0",
		RequiredCapabilities:        []string{},
		Files:                       []bundle.BundleFile{},
	}

	points := []bundle.VectorPoint{
		{
			PointID: "99999999-9999-9999-9999-999999999999",
			CardID:  sampleCard.CardID,
			Vectors: map[string][]float32{
				"log_dense":   {1, 0, 0, 0},
				"cause_dense": {1, 0, 0, 0},
			},
		},
	}

	// Export bundle
	if err := bundle.CreateBundle(bundlePath, manifest, []card.KnowledgeCard{sampleCard}, points); err != nil {
		t.Fatalf("bundle creation error: %v", err)
	}

	// Verify bundle in clean environment without source repo or LLM API keys
	verifiedManifest, err := bundle.VerifyBundle(bundlePath)
	if err != nil {
		t.Fatalf("offline verify failed: %v", err)
	}
	if verifiedManifest.GenerationID != "gen-clean-room" {
		t.Errorf("unexpected generation: %s", verifiedManifest.GenerationID)
	}

	// Stage into Qdrant mock
	mockQdrant := qdrant.NewMockClient()
	stagingColl := "storage_kb_staging_gen_clean_room"
	_ = mockQdrant.CreateStagingCollection(context.Background(), stagingColl, 4, "Cosine")

	payload := qdrant.BuildPointPayload(&sampleCard, verifiedManifest.GenerationID, verifiedManifest.EmbeddingProfileFingerprint)
	upsertErr := mockQdrant.UpsertBatch(context.Background(), stagingColl, []qdrant.PointRecord{
		{
			ID:      points[0].PointID,
			Vector:  points[0].Vectors,
			Payload: payload,
		},
	})
	if upsertErr != nil {
		t.Fatalf("upsert batch error: %v", upsertErr)
	}

	// Activate alias
	aliasName := "storage_engine_kb"
	_, err = mockQdrant.ActivateAlias(context.Background(), aliasName, stagingColl)
	if err != nil {
		t.Fatalf("alias activation error: %v", err)
	}

	// Query via retrieval engine
	mockEmb := &embedding.MockClient{Dim: 4}
	engine := retrieval.NewEngine(mockQdrant, mockEmb, "p-test", "gen-clean-room")
	res, err := engine.Search(context.Background(), stagingColl, retrieval.QueryInput{
		RepoID:  "storage-engine",
		LogText: "replica write failed",
		TopK:    1,
	})
	if err != nil {
		t.Fatalf("search error: %v", err)
	}

	if len(res.Matches) != 1 {
		t.Fatalf("expected 1 match, got %d", len(res.Matches))
	}
	if res.Matches[0].CardID != sampleCard.CardID {
		t.Errorf("expected card ID %s, got %s", sampleCard.CardID, res.Matches[0].CardID)
	}
}
