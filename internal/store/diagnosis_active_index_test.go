package store

import (
	"encoding/json"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
)

func TestDiagnosisActiveIndexLifecycleAndBackfill(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	st, err := NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UTC()
	activeJob := &model.DiagnosisJob{
		ID:        "job-active",
		Owner:     "alice",
		CreatedAt: now,
		Issues:    []model.DiagnosisIssue{{ID: "root-1", Kind: "root", Status: "in_progress"}},
	}
	doneJob := &model.DiagnosisJob{
		ID:        "job-done",
		Owner:     "alice",
		CreatedAt: now.Add(-time.Minute),
		Issues:    []model.DiagnosisIssue{{ID: "root-2", Kind: "root", Status: "done"}},
	}

	if err := st.CreateDiagnosis(activeJob); err != nil {
		t.Fatal(err)
	}
	if err := st.CreateDiagnosis(doneJob); err != nil {
		t.Fatal(err)
	}

	active, err := st.ListActiveDiagnoses()
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 || active[0].ID != "job-active" {
		t.Fatalf("expected only job-active in active index, got %+v", active)
	}

	// Transition job-active to done -> removed from active index.
	if err := st.UpdateDiagnosis("job-active", func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "done"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	active, err = st.ListActiveDiagnoses()
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 0 {
		t.Fatalf("expected empty active index after completion, got %d", len(active))
	}

	// Simulate legacy DB upgrade: drop diagnosis_active_idx_v1 and insert a raw in_progress job.
	if err := st.update(func(tx *bolt.Tx) error {
		if err := tx.DeleteBucket(diagnosisActiveIndexBucket); err != nil {
			return err
		}
		legacy := &model.DiagnosisJob{
			ID:        "job-legacy",
			Owner:     "bob",
			CreatedAt: now.Add(time.Second),
			Issues:    []model.DiagnosisIssue{{ID: "root-3", Kind: "root", Status: "in_progress"}},
		}
		raw, _ := json.Marshal(legacy)
		return tx.Bucket(diagnosisBucket).Put([]byte(legacy.ID), raw)
	}); err != nil {
		t.Fatal(err)
	}

	backfilled, err := st.ListActiveDiagnoses()
	if err != nil {
		t.Fatal(err)
	}
	if len(backfilled) != 1 || backfilled[0].ID != "job-legacy" {
		t.Fatalf("expected lazy backfill to recover job-legacy, got %+v", backfilled)
	}

	// Delete removes from index too.
	if err := st.DeleteDiagnosis("job-legacy"); err != nil {
		t.Fatal(err)
	}
	afterDel, err := st.ListActiveDiagnoses()
	if err != nil {
		t.Fatal(err)
	}
	if len(afterDel) != 0 {
		t.Fatalf("expected empty active index after delete, got %d", len(afterDel))
	}
}
