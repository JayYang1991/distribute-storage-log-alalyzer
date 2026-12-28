package store

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func TestCreateDiagnosisOnceLayeredAdmissionAnd50Plus(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	st, err := NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UTC()
	// Terminal jobs must not count against active or queued limits.
	for i := 0; i < 10; i++ {
		done := &model.DiagnosisJob{
			ID:        fmt.Sprintf("done-%d", i),
			Owner:     "alice",
			CreatedAt: now,
			Issues:    []model.DiagnosisIssue{{ID: "root", Kind: "root", Status: "done"}},
		}
		if err := st.CreateDiagnosis(done); err != nil {
			t.Fatal(err)
		}
	}

	// Default config allows 50 running jobs globally and 64 active per owner (far above old 16 cap).
	for i := 0; i < 55; i++ {
		job := &model.DiagnosisJob{
			ID:        fmt.Sprintf("job-%d", i),
			Owner:     "alice",
			CreatedAt: now.Add(time.Duration(i) * time.Millisecond),
			Issues:    []model.DiagnosisIssue{{ID: "root", Kind: "root", Status: "in_progress"}},
		}
		created, reused, err := st.CreateDiagnosisOnce(job, fmt.Sprintf("key-%d", i), "fp")
		if err != nil {
			t.Fatalf("job %d unexpected error: %v", i, err)
		}
		if reused {
			t.Fatalf("job %d unexpectedly reused", i)
		}
		if i < 50 {
			if created.Issues[0].Status != "in_progress" {
				t.Fatalf("job %d expected in_progress, got %s", i, created.Issues[0].Status)
			}
			if created.StartedAt.IsZero() {
				t.Fatalf("job %d expected StartedAt to be populated", i)
			}
		} else {
			if created.Issues[0].Status != "queued" || created.Issues[0].Phase != "queued" {
				t.Fatalf("job %d expected queued/queued, got %s/%s", i, created.Issues[0].Status, created.Issues[0].Phase)
			}
			if !created.StartedAt.IsZero() {
				t.Fatalf("job %d queued job must not set StartedAt", i)
			}
		}
	}

	running, queued, err := st.CountActiveDiagnosesByStatus()
	if err != nil {
		t.Fatal(err)
	}
	if running != 50 || queued != 5 {
		t.Fatalf("expected running=50 queued=5, got running=%d queued=%d", running, queued)
	}
}

func TestCreateDiagnosisOnceQueueFullAndPriorityHeadroom(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	st, err := NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	diagCfg := model.DiagnosisConfig{
		GlobalMaxRunningJobs: 2,
		GlobalMaxQueuedJobs:  2,
		OwnerMaxActiveJobs:   10,
	}
	now := time.Now().UTC()

	for i := 0; i < 4; i++ {
		job := &model.DiagnosisJob{
			ID:        fmt.Sprintf("j-%d", i),
			Owner:     fmt.Sprintf("user-%d", i),
			Config:    diagCfg,
			CreatedAt: now,
			Issues:    []model.DiagnosisIssue{{ID: "root", Kind: "root", Status: "in_progress"}},
		}
		created, _, err := st.CreateDiagnosisOnce(job, fmt.Sprintf("k-%d", i), "fp")
		if err != nil {
			t.Fatalf("job %d failed: %v", i, err)
		}
		if i >= 2 && created.Issues[0].Status != "queued" {
			t.Fatalf("job %d expected queued, got %s", i, created.Issues[0].Status)
		}
	}

	// Normal priority job must be rejected when running + queued are full.
	normalOverflow := &model.DiagnosisJob{
		ID:        "j-overflow",
		Owner:     "user-overflow",
		Config:    diagCfg,
		Priority:  10,
		CreatedAt: now,
		Issues:    []model.DiagnosisIssue{{ID: "root", Kind: "root", Status: "in_progress"}},
	}
	_, _, err = st.CreateDiagnosisOnce(normalOverflow, "k-overflow", "fp")
	if !errors.Is(err, ErrDiagnosisCapacityExceeded) {
		t.Fatalf("expected ErrDiagnosisCapacityExceeded, got %v", err)
	}
	var capErr *DiagnosisCapacityError
	if !errors.As(err, &capErr) || capErr.RetryAfterSec <= 0 {
		t.Fatalf("expected *DiagnosisCapacityError with RetryAfterSec > 0, got %#v", err)
	}

	// P0 priority job gets headroom above normal cap.
	p0 := &model.DiagnosisJob{
		ID:        "j-p0",
		Owner:     "oncall",
		Config:    diagCfg,
		Priority:  80,
		CreatedAt: now,
		Issues:    []model.DiagnosisIssue{{ID: "root", Kind: "root", Status: "in_progress"}},
	}
	createdP0, _, err := st.CreateDiagnosisOnce(p0, "k-p0", "fp")
	if err != nil {
		t.Fatalf("expected P0 headroom admission, got %v", err)
	}
	if createdP0.Issues[0].Status != "queued" && createdP0.Issues[0].Status != "in_progress" {
		t.Fatalf("unexpected P0 status: %s", createdP0.Issues[0].Status)
	}

	// Owner active limit enforcement.
	ownerCfg := model.DiagnosisConfig{
		GlobalMaxRunningJobs: 10,
		GlobalMaxQueuedJobs:  10,
		OwnerMaxActiveJobs:   1,
	}
	first := &model.DiagnosisJob{
		ID:        "own-1",
		Owner:     "bob",
		Config:    ownerCfg,
		CreatedAt: now,
		Issues:    []model.DiagnosisIssue{{ID: "root", Kind: "root", Status: "in_progress"}},
	}
	if _, _, err := st.CreateDiagnosisOnce(first, "ok-1", "fp"); err != nil {
		t.Fatal(err)
	}
	second := &model.DiagnosisJob{
		ID:        "own-2",
		Owner:     "bob",
		Config:    ownerCfg,
		CreatedAt: now,
		Issues:    []model.DiagnosisIssue{{ID: "root", Kind: "root", Status: "in_progress"}},
	}
	_, _, err = st.CreateDiagnosisOnce(second, "ok-2", "fp")
	if !errors.Is(err, ErrDiagnosisCapacityExceeded) {
		t.Fatalf("expected owner capacity rejection, got %v", err)
	}
}
