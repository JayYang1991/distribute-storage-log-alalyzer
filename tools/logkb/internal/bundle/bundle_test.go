package bundle_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/bundle"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
)

func TestBundleRoundTrip(t *testing.T) {
	tmpDir := t.TempDir()
	bundlePath := filepath.Join(tmpDir, "test_kb.tar.gz")

	sampleCardPath := filepath.Join("..", "..", "testdata", "sample_card.json")
	cardData, err := os.ReadFile(sampleCardPath)
	if err != nil {
		t.Fatalf("failed to read sample_card.json: %v", err)
	}

	var c card.KnowledgeCard
	if err := json.Unmarshal(cardData, &c); err != nil {
		t.Fatalf("failed to unmarshal sample card: %v", err)
	}

	manifest := &bundle.Manifest{
		FormatVersion:              bundle.BundleFormatVersion,
		SchemaVersion:              card.CardSchemaVersion,
		ToolVersion:                "1.0.0",
		GenerationID:               "gen-001",
		CreatedAt:                  time.Now().UTC().Format(time.RFC3339),
		Sources:                    []bundle.SourceRef{{RepoID: "storage-engine", Commit: "1234567890abcdef1234567890abcdef12345678"}},
		EmbeddingProfileFingerprint: "p-123456",
		NormalizationVersion:       "1.0.0",
		VectorNames:                []string{"log_dense", "cause_dense"},
		Dimensions:                 2,
		Distance:                   "Cosine",
		CardCount:                  1,
		PointCount:                 1,
		SelectedSiteCount:          1,
		ExcludedSiteCount:          0,
		FailedSiteCount:            0,
		Partial:                    false,
		PayloadProjectionVersion:   "1.0.0",
		RequiredCapabilities:       []string{},
		Files:                      []bundle.BundleFile{},
	}

	points := []bundle.VectorPoint{
		{
			PointID: "12345678-1234-5678-1234-567812345678",
			CardID:  c.CardID,
			Vectors: map[string][]float32{
				"log_dense":   {0.1, 0.2},
				"cause_dense": {0.3, 0.4},
			},
		},
	}

	err = bundle.CreateBundle(bundlePath, manifest, []card.KnowledgeCard{c}, points)
	if err != nil {
		t.Fatalf("failed to create bundle: %v", err)
	}

	verifiedManifest, err := bundle.VerifyBundle(bundlePath)
	if err != nil {
		t.Fatalf("failed to verify bundle: %v", err)
	}

	if verifiedManifest.CardCount != 1 {
		t.Errorf("expected 1 card in verified manifest, got %d", verifiedManifest.CardCount)
	}
}
