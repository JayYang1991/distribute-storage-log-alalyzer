package state_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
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

func TestStateStore_AppendOnlyMemoryBoundsAndDelete(t *testing.T) {
	tmpDir := t.TempDir()
	st, err := state.OpenStore(tmpDir, "run-mem-guard")
	if err != nil {
		t.Fatalf("failed to open store: %v", err)
	}

	const totalWritten = 1500
	const deleteCount = 100
	const dim = 1024

	for i := 0; i < totalWritten; i++ {
		logVec := make([]float32, dim)
		causeVec := make([]float32, dim)
		logVec[0] = float32(i)
		causeVec[1] = float32(i)

		st.PutTask(&state.TaskItem{
			SiteKey: fmt.Sprintf("site-%04d", i),
			Status:  state.StatusSucceeded,
			Card: &card.KnowledgeCard{
				SchemaVersion: card.CardSchemaVersion,
				CardID:        fmt.Sprintf("card-%04d", i),
				SiteKey:       fmt.Sprintf("site-%04d", i),
				Evidence: []card.EvidenceItem{
					{EvidenceID: "ev-1", Snippet: "if err != nil { log.Error(\"chunk write failed\") }"},
				},
			},
			VectorPointID: fmt.Sprintf("%08x-0000-0000-0000-000000000000", i+1),
			Vectors: map[string][]float32{
				"log_dense":   logVec,
				"cause_dense": causeVec,
			},
		})
		if (i+1)%20 == 0 {
			if err := st.SaveCheckpoint(); err != nil {
				t.Fatalf("SaveCheckpoint failed at %d: %v", i, err)
			}
		}
	}

	for i := 0; i < deleteCount; i++ {
		st.DeleteTask(fmt.Sprintf("site-%04d", i))
	}
	if err := st.SaveCheckpoint(); err != nil {
		t.Fatalf("final SaveCheckpoint failed: %v", err)
	}

	// Ensure GC reclaims all transient cards/vectors not retained by Store.
	runtime.GC()
	runtime.GC()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	if ms.HeapAlloc >= 64*1024*1024 {
		t.Fatalf("expected HeapAlloc < 64 MiB after writing %d heavy vector tasks, got %d bytes", totalWritten, ms.HeapAlloc)
	}

	// Reopen and validate lightweight index + streaming read + random GetTask.
	reopened, err := state.OpenStore(tmpDir, "run-mem-guard")
	if err != nil {
		t.Fatalf("reopen failed: %v", err)
	}

	total, succeeded, failed, pending, quarantined := reopened.TaskSummary()
	wantCount := totalWritten - deleteCount
	if total != wantCount || succeeded != wantCount || failed != 0 || pending != 0 || quarantined != 0 {
		t.Fatalf("unexpected summary: total=%d succ=%d fail=%d pend=%d quar=%d", total, succeeded, failed, pending, quarantined)
	}
	if keys := reopened.SucceededSiteKeys(); len(keys) != wantCount {
		t.Fatalf("expected %d succeeded keys, got %d", wantCount, len(keys))
	}

	streamCount := 0
	if err := reopened.ForEachTask(func(item *state.TaskItem) error {
		streamCount++
		return nil
	}); err != nil {
		t.Fatalf("ForEachTask failed: %v", err)
	}
	if streamCount != wantCount {
		t.Fatalf("expected %d streamed tasks, got %d", wantCount, streamCount)
	}

	if deleted := reopened.GetTask("site-0005"); deleted != nil {
		t.Errorf("expected deleted task site-0005 to be nil")
	}
	kept := reopened.GetTask("site-1234")
	if kept == nil || kept.Card == nil || len(kept.Vectors["log_dense"]) != dim || kept.Vectors["log_dense"][0] != 1234 {
		t.Fatalf("expected intact card & 1024-dim vector for site-1234, got %+v", kept)
	}
}

func TestStateStore_LegacyTasksJSONMigration(t *testing.T) {
	tmpDir := t.TempDir()
	runDir := filepath.Join(tmpDir, "runs", "legacy-run")
	if err := os.MkdirAll(runDir, 0755); err != nil {
		t.Fatal(err)
	}

	legacyItems := []state.TaskItem{
		{
			SiteKey: "legacy-running",
			Status:  state.StatusRunning,
		},
		{
			SiteKey: "legacy-ok",
			Status:  state.StatusSucceeded,
			Vectors: map[string][]float32{"log_dense": {0.25, 0.75}},
		},
	}
	raw, _ := json.MarshalIndent(legacyItems, "", "  ")
	if err := os.WriteFile(filepath.Join(runDir, "tasks.json"), raw, 0644); err != nil {
		t.Fatal(err)
	}

	st, err := state.OpenStore(tmpDir, "legacy-run")
	if err != nil {
		t.Fatalf("OpenStore migration failed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(runDir, "tasks.jsonl")); err != nil {
		t.Fatalf("expected migrated tasks.jsonl to exist: %v", err)
	}

	t1 := st.GetTask("legacy-running")
	if t1 == nil || t1.Status != state.StatusPending {
		t.Fatalf("expected legacy running task recovered to pending, got %+v", t1)
	}
	t2 := st.GetTask("legacy-ok")
	if t2 == nil || t2.Status != state.StatusSucceeded || len(t2.Vectors["log_dense"]) != 2 {
		t.Fatalf("expected legacy succeeded task vectors preserved, got %+v", t2)
	}
}

func TestStore_AnalysisCachePersistence(t *testing.T) {
	tmpDir := t.TempDir()
	st, err := state.OpenStore(tmpDir, "run-cache")
	if err != nil {
		t.Fatalf("OpenStore failed: %v", err)
	}
	key := "cache-key-abc"
	val := json.RawMessage(`{"direct_trigger":{"text":"rc != 0","evidence_ids":["ev-1"]}}`)
	if err := st.PutAnalysisCache(key, val); err != nil {
		t.Fatalf("PutAnalysisCache failed: %v", err)
	}

	st2, err := state.OpenStore(tmpDir, "run-cache")
	if err != nil {
		t.Fatalf("reopen OpenStore failed: %v", err)
	}
	got, ok := st2.GetAnalysisCache(key)
	if !ok || string(got) != string(val) {
		t.Fatalf("expected persisted analysis cache %s, got ok=%v val=%s", string(val), ok, string(got))
	}
}
