package diagnosisclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestJobCacheLifecycleAndReferenceCounting(t *testing.T) {
	tempBase := t.TempDir()
	cacheDir := filepath.Join(tempBase, "log-cache-v2")
	if err := os.MkdirAll(cacheDir, 0700); err != nil {
		t.Fatal(err)
	}

	// Create two fake cache files
	fileShared := filepath.Join(cacheDir, "shared_log.data")
	fileJobAOnly := filepath.Join(cacheDir, "job_a_only.data")
	if err := os.WriteFile(fileShared, []byte("shared content 100 bytes"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(fileJobAOnly, []byte("job a only content"), 0600); err != nil {
		t.Fatal(err)
	}

	jobA := "job-alpha"
	jobB := "job-beta"

	// 1. Record Job A uses shared and job_a_only
	if err := RecordJobCache(tempBase, jobA, fileShared); err != nil {
		t.Fatalf("record jobA shared failed: %v", err)
	}
	if err := RecordJobCache(tempBase, jobA, fileJobAOnly); err != nil {
		t.Fatalf("record jobA exclusive failed: %v", err)
	}

	// 2. Record Job B also uses shared
	if err := RecordJobCache(tempBase, jobB, fileShared); err != nil {
		t.Fatalf("record jobB shared failed: %v", err)
	}

	tracked := TrackedJobIDs(tempBase)
	if len(tracked) != 2 {
		t.Fatalf("expected 2 tracked jobs, got %v", tracked)
	}

	// 3. Purge Job A while Job A has an active task running: must be protected and NOT purged
	freed, err := PurgeJobCache(tempBase, jobA, []string{jobA})
	if err != nil {
		t.Fatalf("purge with active job failed: %v", err)
	}
	if freed != 0 {
		t.Fatalf("expected 0 freed for active job, got %d", freed)
	}
	if _, err := os.Stat(fileJobAOnly); os.IsNotExist(err) {
		t.Fatalf("job_a_only should NOT be deleted while job is active")
	}

	// 4. Purge Job A when Job A is not active:
	// fileJobAOnly should be deleted.
	// fileShared should NOT be deleted because jobB still references it.
	freed, err = PurgeJobCache(tempBase, jobA, []string{jobB})
	if err != nil {
		t.Fatalf("purge jobA failed: %v", err)
	}
	if freed != int64(len("job a only content")) {
		t.Fatalf("expected freed bytes %d, got %d", len("job a only content"), freed)
	}
	if _, err := os.Stat(fileJobAOnly); !os.IsNotExist(err) {
		t.Fatalf("expected fileJobAOnly to be deleted")
	}
	if _, err := os.Stat(fileShared); err != nil {
		t.Fatalf("expected fileShared to still exist for jobB, got error: %v", err)
	}

	// 5. Purge Job B:
	// Now fileShared has 0 remaining references, so it must be deleted.
	freed, err = PurgeJobCache(tempBase, jobB, nil)
	if err != nil {
		t.Fatalf("purge jobB failed: %v", err)
	}
	if freed != int64(len("shared content 100 bytes")) {
		t.Fatalf("expected freed bytes %d, got %d", len("shared content 100 bytes"), freed)
	}
	if _, err := os.Stat(fileShared); !os.IsNotExist(err) {
		t.Fatalf("expected fileShared to be deleted")
	}

	// 6. Verify all jobs untracked
	trackedAfter := TrackedJobIDs(tempBase)
	if len(trackedAfter) != 0 {
		t.Fatalf("expected 0 tracked jobs, got %v", trackedAfter)
	}
}

func TestReapJobCachesTerminalStatus(t *testing.T) {
	tempBase := t.TempDir()
	cacheDir := filepath.Join(tempBase, "log-cache-v2")
	_ = os.MkdirAll(cacheDir, 0700)
	cacheFile := filepath.Join(cacheDir, "target.data")
	_ = os.WriteFile(cacheFile, []byte("data to be reaped"), 0600)

	jobID := "job-reap-test"
	_ = RecordJobCache(tempBase, jobID, cacheFile)

	// Mock manager server returning terminal status for job-status
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/diagnosis/client/job-status" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"done","terminal":true}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client := &Client{
		ManagerURL: server.URL,
		Token:      "test-token",
		WorkDir:    tempBase,
		HTTP:       server.Client(),
	}

	client.reapJobCaches(context.Background())

	// Cache file should now be reaped
	if _, err := os.Stat(cacheFile); !os.IsNotExist(err) {
		t.Fatalf("expected cacheFile to be reaped by background check")
	}
	if len(TrackedJobIDs(tempBase)) != 0 {
		t.Fatalf("expected job to be untracked after reap")
	}
}
