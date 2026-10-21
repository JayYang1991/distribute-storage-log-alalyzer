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

func TestCardValidation_OversizedSnippet(t *testing.T) {
	oversizedSnippet := make([]byte, card.MaxSnippetBytes+100)
	for i := range oversizedSnippet {
		oversizedSnippet[i] = 'a'
	}

	c := card.KnowledgeCard{
		SchemaVersion: card.CardSchemaVersion,
		CardID:        "a1b2c3d4e5f67890123456789abcdef0123456789abcdef0123456789abcdef0",
		SiteKey:       "b1b2c3d4e5f67890123456789abcdef0123456789abcdef0123456789abcdef0",
		TemplateID:    "c1b2c3d4e5f67890123456789abcdef0123456789abcdef0123456789abcdef0",
		RepoID:        "storage-engine",
		SourceCommit:  "1234567890abcdef1234567890abcdef12345678",
		Evidence: []card.EvidenceItem{
			{
				EvidenceID: "ev-large",
				Snippet:    string(oversizedSnippet),
			},
		},
	}

	err := c.Validate()
	if err == nil {
		t.Fatal("expected error on oversized snippet > 8KiB, got nil")
	}
}

func TestSiteKey_LineNumberExcluded(t *testing.T) {
	k1 := card.ComputeSiteKey("repo", "main.go", "fn", "raw fmt", 0)
	k2 := card.ComputeSiteKey("repo", "main.go", "fn", "raw fmt", 0)
	k3 := card.ComputeSiteKey("repo", "main.go", "fn", "raw fmt", 1)

	if k1 != k2 {
		t.Errorf("expected deterministic site key")
	}
	if k1 == k3 {
		t.Errorf("expected different site key for different call index")
	}
}

func TestCanonicalJSON_Determinism(t *testing.T) {
	obj1 := map[string]interface{}{"b": 2, "a": 1}
	obj2 := map[string]interface{}{"a": 1, "b": 2}

	b1, err1 := card.CanonicalJSON(obj1)
	b2, err2 := card.CanonicalJSON(obj2)

	if err1 != nil || err2 != nil {
		t.Fatalf("unexpected error: %v %v", err1, err2)
	}
	if string(b1) != string(b2) {
		t.Errorf("canonical JSON encoding not deterministic: %s vs %s", string(b1), string(b2))
	}
}

