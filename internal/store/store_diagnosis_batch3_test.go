package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

func TestDiagnosisRunLogsExternalizedHydratedAndCleaned(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	st, err := NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	largeOut := strings.Repeat("TRACE line payload 0123456789\n", 500)
	job := &model.DiagnosisJob{
		ID:        "job-ext-1",
		Owner:     "alice",
		CreatedAt: time.Now().UTC(),
		Issues:    []model.DiagnosisIssue{{ID: "root", Kind: "root", Status: "in_progress"}},
		Runs:      []model.DiagnosisRun{{ID: "run-1", IssueID: "root", Status: "running", Output: largeOut}},
	}
	if err := st.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}
	// Caller's in-memory job must retain Output.
	if job.Runs[0].Output != largeOut {
		t.Fatalf("CreateDiagnosis mutated caller Run.Output")
	}

	// Main diagnosis_jobs_v1 blob must NOT contain largeOut; it lives in diagnosis_run_logs_v1.
	var rawJob []byte
	var rawLog []byte
	if err := st.view(func(tx *bolt.Tx) error {
		if b := tx.Bucket(diagnosisBucket); b != nil {
			rawJob = append([]byte(nil), b.Get([]byte(job.ID))...)
		}
		if lb := tx.Bucket(diagnosisRunLogsBucket); lb != nil {
			rawLog = append([]byte(nil), lb.Get(runLogKey(job.ID, "run-1"))...)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(rawJob, []byte("TRACE line payload")) {
		t.Fatalf("expected Run.Output stripped from main diagnosis_jobs_v1 blob")
	}
	if string(rawLog) != largeOut {
		t.Fatalf("expected Run.Output persisted in diagnosis_run_logs_v1, got len=%d", len(rawLog))
	}

	// GetDiagnosis transparently hydrates Run.Output.
	got, err := st.GetDiagnosis(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got.Runs[0].Output != largeOut {
		t.Fatalf("expected hydrated Run.Output from GetDiagnosis, got len=%d", len(got.Runs[0].Output))
	}

	// ListActiveDiagnoses intentionally skips hydrating Run.Output.
	active, err := st.ListActiveDiagnoses()
	if err != nil || len(active) != 1 {
		t.Fatalf("unexpected active list: len=%d err=%v", len(active), err)
	}
	if active[0].Runs[0].Output != "" {
		t.Fatalf("expected ListActiveDiagnoses to skip Run.Output hydration, got len=%d", len(active[0].Runs[0].Output))
	}

	// DeleteDiagnosis removes externalized log key too.
	if err := st.DeleteDiagnosis(job.ID); err != nil {
		t.Fatal(err)
	}
	var remainingLog []byte
	_ = st.view(func(tx *bolt.Tx) error {
		if lb := tx.Bucket(diagnosisRunLogsBucket); lb != nil {
			remainingLog = lb.Get(runLogKey(job.ID, "run-1"))
		}
		return nil
	})
	if len(remainingLog) != 0 {
		t.Fatalf("expected diagnosis_run_logs_v1 cleaned up on DeleteDiagnosis")
	}
}

func TestLegacyInlineRunOutputBackwardCompatible(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	st, err := NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	legacy := model.DiagnosisJob{
		ID:        "job-legacy",
		Owner:     "bob",
		CreatedAt: time.Now().UTC(),
		Issues:    []model.DiagnosisIssue{{ID: "root", Kind: "root", Status: "done"}},
		Runs:      []model.DiagnosisRun{{ID: "run-leg", IssueID: "root", Status: "completed", Output: "legacy-inline-output"}},
	}
	raw, _ := json.Marshal(legacy)
	if err := st.update(func(tx *bolt.Tx) error {
		b, err := tx.CreateBucketIfNotExists(diagnosisBucket)
		if err != nil {
			return err
		}
		return b.Put([]byte(legacy.ID), raw)
	}); err != nil {
		t.Fatal(err)
	}
	got, err := st.GetDiagnosis(legacy.ID)
	if err != nil || got.Runs[0].Output != "legacy-inline-output" {
		t.Fatalf("legacy inline output read failed: got=%+v err=%v", got, err)
	}
}

func TestUpdateDiagnosisBatchedConcurrentAndExportSnapshot(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	st, err := NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	const n = 50
	now := time.Now().UTC()
	for i := 0; i < n; i++ {
		id := fmt.Sprintf("batch-%d", i)
		job := &model.DiagnosisJob{
			ID:        id,
			Owner:     "perf",
			CreatedAt: now,
			Issues:    []model.DiagnosisIssue{{ID: "root", Kind: "root", Status: "in_progress"}},
			Runs:      []model.DiagnosisRun{{ID: "r1", IssueID: "root", Status: "running"}},
		}
		if err := st.CreateDiagnosis(job); err != nil {
			t.Fatal(err)
		}
	}

	var wg sync.WaitGroup
	errCh := make(chan error, n)
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			id := fmt.Sprintf("batch-%d", idx)
			if err := st.UpdateDiagnosisBatched(id, func(j *model.DiagnosisJob) error {
				j.Runs[0].Output = fmt.Sprintf("batched-output-%d", idx)
				return nil
			}); err != nil {
				errCh <- err
			}
		}(i)
	}

	// Concurrent snapshot export staged via temp file must produce a valid DB.
	var snap bytes.Buffer
	written, err := st.ExportSnapshot(&snap)
	if err != nil || written == 0 {
		t.Fatalf("ExportSnapshot failed: written=%d err=%v", written, err)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("UpdateDiagnosisBatched failed: %v", err)
	}

	snapPath := filepath.Join(t.TempDir(), "snap.db")
	if err := os.WriteFile(snapPath, snap.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	snapDB, err := bolt.Open(snapPath, 0600, &bolt.Options{Timeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("exported snapshot is not a valid bbolt DB: %v", err)
	}
	_ = snapDB.Close()

	// Spot check hydrated batched update.
	got, err := st.GetDiagnosis("batch-25")
	if err != nil || got.Runs[0].Output != "batched-output-25" {
		t.Fatalf("expected hydrated batched-output-25, got %+v err=%v", got, err)
	}
}
