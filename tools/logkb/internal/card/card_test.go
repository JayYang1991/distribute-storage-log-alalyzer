package card_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
)

func TestSampleCardValid(t *testing.T) {
	samplePath := filepath.Join("..", "..", "testdata", "sample_card.json")
	data, err := os.ReadFile(samplePath)
	if err != nil {
		t.Fatalf("failed to read sample_card.json: %v", err)
	}

	var c card.KnowledgeCard
	if err := json.Unmarshal(data, &c); err != nil {
		t.Fatalf("failed to unmarshal sample_card: %v", err)
	}

	if err := c.Validate(); err != nil {
		t.Fatalf("expected sample_card to be valid, got: %v", err)
	}

	literals := c.TemplateLiterals()
	if literals != "replica write failed" {
		t.Errorf("unexpected template literals: %s", literals)
	}
}

func TestCardValidation_MissingEvidenceRef(t *testing.T) {
	c := card.KnowledgeCard{
		SchemaVersion: card.CardSchemaVersion,
		CardID:        "a1b2c3d4e5f67890123456789abcdef0123456789abcdef0123456789abcdef0",
		SiteKey:       "b1b2c3d4e5f67890123456789abcdef0123456789abcdef0123456789abcdef0",
		TemplateID:    "c1b2c3d4e5f67890123456789abcdef0123456789abcdef0123456789abcdef0",
		RepoID:        "storage-engine",
		SourceCommit:  "1234567890abcdef1234567890abcdef12345678",
		DirectTrigger: card.DirectTrigger{
			Text:        "disk full",
			EvidenceIDs: []string{"non-existent-ev"},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatal("expected error on non-existent evidence reference, got nil")
	}
}
