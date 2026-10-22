package store

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestDeleteDiagnosis(t *testing.T) {
	s, cleanup := setupTestStore(t)
	defer cleanup()

	job := &model.DiagnosisJob{
		ID:        "job-test-delete",
		Owner:     "alice",
		ArchiveID: "archive-123",
		Symptom:   "disk latency timeout",
		CreatedAt: time.Now(),
		Issues: []model.DiagnosisIssue{
			{ID: "issue-1", Kind: "root", Status: "done"},
		},
	}

	created, reused, err := s.CreateDiagnosisOnce(job, "idemp-key-1", "fp-1")
	if err != nil || reused || created == nil {
		t.Fatalf("failed to create diagnosis: %v", err)
	}

	// Verify it exists
	got, err := s.GetDiagnosis("job-test-delete")
	if err != nil || got.ID != "job-test-delete" {
		t.Fatalf("failed to get diagnosis: %v", err)
	}

	// Delete it
	if err := s.DeleteDiagnosis("job-test-delete"); err != nil {
		t.Fatalf("failed to delete diagnosis: %v", err)
	}

	// Verify not found
	_, err = s.GetDiagnosis("job-test-delete")
	if err != ErrDiagnosisNotFound {
		t.Fatalf("expected ErrDiagnosisNotFound, got %v", err)
	}

	// Delete again should return ErrDiagnosisNotFound
	if err := s.DeleteDiagnosis("job-test-delete"); err != ErrDiagnosisNotFound {
		t.Fatalf("expected ErrDiagnosisNotFound on second delete, got %v", err)
	}
}
