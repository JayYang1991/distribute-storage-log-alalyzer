package state_test

import (
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/state"
)

func TestStatePersistenceAndRecovery(t *testing.T) {
	tmpDir := t.TempDir()

	store1, err := state.OpenStore(tmpDir, "run-101")
	if err != nil {
		t.Fatalf("failed to open store: %v", err)
	}

	store1.PutTask(&state.TaskItem{
		SiteKey: "site-abc",
		Status:  state.StatusRunning, // Simulate crash while running
	})
	store1.PutTask(&state.TaskItem{
		SiteKey: "site-def",
		Status:  state.StatusSucceeded,
		Vectors: map[string][]float32{
			"log_dense": {0.1, 0.9},
		},
	})

	meta := &state.RunMetadata{
		RunID:          "run-101",
		RepoID:         "repo-xyz",
		ResolvedCommit: "deadbeef1234",
		Dimensions:     2,
		Distance:       "Cosine",
	}
	if err := store1.SaveMetadata(meta); err != nil {
		t.Fatalf("failed to save metadata: %v", err)
	}

	// Reopen store to test recovery
	store2, err := state.OpenStore(tmpDir, "run-101")
	if err != nil {
		t.Fatalf("failed to reopen store: %v", err)
	}

	task1 := store2.GetTask("site-abc")
	if task1 == nil {
		t.Fatal("expected site-abc to exist")
	}
	if task1.Status != state.StatusPending {
		t.Errorf("expected running task to recover to pending, got %s", task1.Status)
	}

	task2 := store2.GetTask("site-def")
	if task2 == nil || task2.Status != state.StatusSucceeded {
		t.Errorf("expected succeeded task to remain succeeded")
	}
	if len(task2.Vectors["log_dense"]) != 2 {
		t.Errorf("expected 2-dim log_dense vector preserved, got %v", task2.Vectors)
	}

	meta2 := store2.GetMetadata()
	if meta2 == nil || meta2.ResolvedCommit != "deadbeef1234" {
		t.Errorf("expected metadata recovered with commit deadbeef1234, got %+v", meta2)
	}
}
