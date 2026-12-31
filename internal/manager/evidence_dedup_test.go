package manager

import (
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestFindDuplicateEvidenceAndQuotaError(t *testing.T) {
	existing := []model.DiagnosisEvidence{
		{
			ID:        "ev-1",
			File:      "osd/osd.log",
			LineStart: 10,
			LineEnd:   20,
			SHA256:    "abc123",
			Content:   "timeout error",
		},
	}

	// Exact match (same file, line range, hash) reuses ev-1.
	dup := findDuplicateEvidence(existing, model.DiagnosisEvidence{
		ID:        "ev-2",
		File:      " osd/osd.log ",
		LineStart: 10,
		LineEnd:   20,
		SHA256:    "abc123",
		Content:   "timeout error",
	})
	if dup == nil || dup.ID != "ev-1" {
		t.Fatalf("expected duplicate ev-1, got %+v", dup)
	}

	// Different line range is NOT a duplicate.
	if got := findDuplicateEvidence(existing, model.DiagnosisEvidence{
		File:      "osd/osd.log",
		LineStart: 10,
		LineEnd:   21,
		SHA256:    "abc123",
	}); got != nil {
		t.Fatalf("expected nil for different line range, got %+v", got)
	}

	// Different hash at same range is NOT a duplicate.
	if got := findDuplicateEvidence(existing, model.DiagnosisEvidence{
		File:      "osd/osd.log",
		LineStart: 10,
		LineEnd:   20,
		SHA256:    "def456",
	}); got != nil {
		t.Fatalf("expected nil for different hash, got %+v", got)
	}

	// Quota error includes structured code and counts.
	err := evidenceQuotaExhaustedErr(1000, 1000)
	if err == nil || !strings.Contains(err.Error(), "evidence_quota_exhausted") || !strings.Contains(err.Error(), "1000/1000") {
		t.Fatalf("unexpected quota error: %v", err)
	}
}
