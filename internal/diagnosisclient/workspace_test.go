package diagnosisclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestTaskWorkspaceCreationAndCleanup(t *testing.T) {
	tempBase := t.TempDir()

	ws1, err := NewTaskWorkspace(tempBase, "rt:invalid/key", "job-1", "issue-1", "run-1")
	if err != nil {
		t.Fatalf("failed creating workspace: %v", err)
	}

	// Verify sanitized keys
	relativeRoot, err := filepath.Rel(tempBase, ws1.RootDir)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(relativeRoot, ":") || strings.Contains(relativeRoot, "invalid/key") {
		t.Fatalf("workspace root contains unsanitized key: %s", ws1.RootDir)
	}

	// Verify all subdirectories exist
	for _, dir := range []string{ws1.ManifestsDir, ws1.InputsDir, ws1.WorkspaceDir, ws1.OutputsDir, ws1.TmpDir} {
		info, err := os.Stat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("expected subdirectory %s to exist as directory", dir)
		}
	}

	// Write dummy file in workspace
	testFile := filepath.Join(ws1.WorkspaceDir, "agent_script.py")
	if err := os.WriteFile(testFile, []byte("print('hello')\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// Create second workspace for same task (retry scenario)
	ws2, err := NewTaskWorkspace(tempBase, "rt:invalid/key", "job-1", "issue-1", "run-1")
	if err != nil {
		t.Fatal(err)
	}
	if ws1.RootDir == ws2.RootDir || ws1.InstanceID == ws2.InstanceID {
		t.Fatalf("retried run must get a brand new execution instance directory")
	}

	// Cleanup first workspace
	if err := ws1.Cleanup(); err != nil {
		t.Fatalf("cleanup failed: %v", err)
	}
	if _, err := os.Stat(ws1.RootDir); !os.IsNotExist(err) {
		t.Fatalf("expected workspace root to be deleted")
	}

	// Verify ws2 is unaffected
	if _, err := os.Stat(ws2.RootDir); err != nil {
		t.Fatalf("sibling workspace should not be deleted")
	}
	_ = ws2.Cleanup()
}

func TestReapOrphanedWorkspaces(t *testing.T) {
	tempBase := t.TempDir()

	// Create 3 workspaces: wsActive, wsStale1, wsStale2
	wsActive, err := NewTaskWorkspace(tempBase, "rt-1", "job-1", "issue-1", "run-active")
	if err != nil {
		t.Fatal(err)
	}
	wsStale1, err := NewTaskWorkspace(tempBase, "rt-1", "job-1", "issue-1", "run-stale1")
	if err != nil {
		t.Fatal(err)
	}
	wsStale2, err := NewTaskWorkspace(tempBase, "rt-1", "job-2", "issue-2", "run-stale2")
	if err != nil {
		t.Fatal(err)
	}

	activeMap := map[string]bool{
		wsActive.InstanceID: true,
	}

	reaped, err := ReapOrphanedWorkspaces(tempBase, activeMap, 0)
	if err != nil {
		t.Fatalf("reap failed: %v", err)
	}
	if reaped != 2 {
		t.Fatalf("expected 2 reaped directories, got %d", reaped)
	}

	if _, err := os.Stat(wsActive.RootDir); err != nil {
		t.Fatalf("active workspace should not be reaped")
	}
	if _, err := os.Stat(wsStale1.RootDir); !os.IsNotExist(err) {
		t.Fatalf("stale workspace 1 should have been reaped")
	}
	if _, err := os.Stat(wsStale2.RootDir); !os.IsNotExist(err) {
		t.Fatalf("stale workspace 2 should have been reaped")
	}

	_ = wsActive.Cleanup()
}

func TestReapSessions_ProtectsActiveTaskAndLongRunningWorkspaces(t *testing.T) {
	tempBase := t.TempDir()
	c := &Client{WorkDir: tempBase}

	// 1. wsActive: has an active task running
	wsActive, err := NewTaskWorkspace(tempBase, "rt-1", "job-1", "issue-1", "run-active")
	if err != nil {
		t.Fatal(err)
	}
	// Simulate it being older than 1 hour (e.g. 2 hours old)
	oldTime := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(wsActive.RootDir, oldTime, oldTime)

	// Register in activeTasks
	c.trackTaskStart(&ActiveTask{
		RunID:      "run-active",
		InstanceID: wsActive.InstanceID,
	})

	// 2. wsInactive2h: no active task, but only 2 hours old (< 24h threshold)
	wsInactive2h, err := NewTaskWorkspace(tempBase, "rt-1", "job-1", "issue-1", "run-2h")
	if err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(wsInactive2h.RootDir, oldTime, oldTime)

	// 3. wsInactive26h: no active task, 26 hours old (> 24h threshold)
	wsInactive26h, err := NewTaskWorkspace(tempBase, "rt-1", "job-1", "issue-1", "run-26h")
	if err != nil {
		t.Fatal(err)
	}
	staleTime := time.Now().Add(-26 * time.Hour)
	_ = os.Chtimes(wsInactive26h.RootDir, staleTime, staleTime)

	// Run reapSessions
	c.reapSessions(context.Background())

	// Verify wsActive is NOT deleted (protected by activeInstanceIDs)
	if _, err := os.Stat(wsActive.RootDir); err != nil {
		t.Fatalf("active task workspace must not be deleted even if >1h old: %v", err)
	}

	// Verify wsInactive2h is NOT deleted (protected by 24h TTL)
	if _, err := os.Stat(wsInactive2h.RootDir); err != nil {
		t.Fatalf("workspace <24h old must not be deleted: %v", err)
	}

	// Verify wsInactive26h IS deleted (>24h stale)
	if _, err := os.Stat(wsInactive26h.RootDir); !os.IsNotExist(err) {
		t.Fatalf("workspace >24h old should have been reaped: %v", err)
	}
}

func TestDownloaderAtomicAndChecksumVerification(t *testing.T) {
	content := []byte("2026-10-23 00:00:00 osd.1 reported heartbeat timeout\n")
	h := sha256.Sum256(content)
	correctHash := hex.EncodeToString(h[:])

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/content") {
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write(content)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client := &Client{
		ManagerURL: server.URL,
		Token:      "test-token",
		HTTP:       server.Client(),
	}

	ws, err := NewTaskWorkspace(t.TempDir(), "rt-1", "job-1", "issue-1", "run-1")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Cleanup()

	downloader := NewDownloader(client)

	// 1. Successful download with correct hash
	manifest := model.MaterializationManifest{
		MaterializationID: "mat-success",
		JobID:             "job-1",
		ContentSHA256:     correctHash,
		ContentSize:       int64(len(content)),
		LocalRelativePath: "inputs/mat-success/osd.1.log",
	}

	localPath, err := downloader.Download(context.Background(), ws, manifest)
	if err != nil {
		t.Fatalf("download failed: %v", err)
	}
	downloadedBytes, err := os.ReadFile(localPath)
	if err != nil || string(downloadedBytes) != string(content) {
		t.Fatalf("downloaded file content mismatch")
	}

	// 2. Download with tampered expected hash -> must fail and remove .part
	badManifest := model.MaterializationManifest{
		MaterializationID: "mat-tampered",
		JobID:             "job-1",
		ContentSHA256:     "deadbeef00000000000000000000000000000000000000000000000000000000",
		ContentSize:       int64(len(content)),
		LocalRelativePath: "inputs/mat-tampered/osd.1.log",
	}

	_, err = downloader.Download(context.Background(), ws, badManifest)
	if err == nil || !strings.Contains(err.Error(), "checksum_mismatch") {
		t.Fatalf("expected checksum_mismatch error, got: %v", err)
	}
	partFile := filepath.Join(ws.RootDir, "inputs/mat-tampered/osd.1.log.part")
	if _, statErr := os.Stat(partFile); !os.IsNotExist(statErr) {
		t.Fatalf("expected .part file to be removed after checksum failure")
	}
}

func TestHostProcessRuntimePreparation(t *testing.T) {
	ws, err := NewTaskWorkspace(t.TempDir(), "rt-1", "job-1", "issue-1", "run-1")
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Cleanup()

	cmdName := "sh"
	if runtime.GOOS == "windows" {
		cmdName = "cmd.exe"
	}

	runtimeManager := NewDefaultHostProcessRuntime()
	cmd, err := runtimeManager.Prepare(context.Background(), ws, cmdName, nil, map[string]string{
		"MY_VAR": "custom_val",
	})
	if err != nil {
		t.Fatalf("prepare failed: %v", err)
	}

	if cmd.Dir != ws.WorkspaceDir {
		t.Fatalf("expected cmd.Dir to be workspace dir %s, got %s", ws.WorkspaceDir, cmd.Dir)
	}

	foundTmp, foundCustom := false, false
	for _, env := range cmd.Env {
		if strings.HasPrefix(env, "TMPDIR="+ws.TmpDir) || strings.HasPrefix(env, "TEMP="+ws.TmpDir) {
			foundTmp = true
		}
		if env == "MY_VAR=custom_val" {
			foundCustom = true
		}
		// Confirm secret tokens are absent
		if strings.Contains(env, "CLUSTER_TOKEN") || strings.Contains(env, "RUNTIME_TOKEN") {
			t.Fatalf("secret token found in command environment: %s", env)
		}
	}
	if !foundTmp || !foundCustom {
		t.Fatalf("expected TMPDIR and custom env to be configured")
	}
}

func TestClientDoctorPreflight(t *testing.T) {
	tempBase := t.TempDir()
	client := &Client{
		WorkDir: tempBase,
		Executors: []Executor{
			{ID: "local-sh", Kind: "command", Command: "sh"},
		},
	}
	if runtime.GOOS == "windows" {
		client.Executors[0].Command = "cmd.exe"
	}

	report := client.Doctor(context.Background())
	if !report.CanWriteWorkspace {
		t.Fatalf("expected CanWriteWorkspace to be true")
	}
	if !report.HasShell {
		t.Fatalf("expected HasShell to be true")
	}
	if !report.Ready {
		t.Fatalf("expected Ready to be true in doctor report: %+v", report)
	}
}

func TestTaskCleanerForcedReporting(t *testing.T) {
	reportedStatus := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/cleanup-status") {
			var rep model.CleanupStatusReport
			_ = json.NewDecoder(r.Body).Decode(&rep)
			reportedStatus = rep.Status
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"recorded"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()

	client := &Client{
		ManagerURL: server.URL,
		Token:      "clean-token",
		HTTP:       server.Client(),
	}

	ws, err := NewTaskWorkspace(t.TempDir(), "rt-clean", "job-clean", "issue-clean", "run-clean")
	if err != nil {
		t.Fatal(err)
	}

	cleaner := NewTaskCleaner(client)
	err = cleaner.CleanupInstance(context.Background(), ws, nil, nil)
	if err != nil {
		t.Fatalf("cleanup instance error: %v", err)
	}

	if reportedStatus != "cleaned" {
		t.Fatalf("expected reportedStatus to be cleaned, got: %s", reportedStatus)
	}

	if _, statErr := os.Stat(ws.RootDir); !os.IsNotExist(statErr) {
		t.Fatalf("expected workspace root to be removed")
	}
}

func TestConcurrentRunsIsolationForSameExpert(t *testing.T) {
	tempBase := t.TempDir()

	// Same expert / runtime concurrently running two distinct runs
	wsA, err := NewTaskWorkspace(tempBase, "rt-expert", "job-1", "issue-1", "run-A")
	if err != nil {
		t.Fatal(err)
	}
	wsB, err := NewTaskWorkspace(tempBase, "rt-expert", "job-2", "issue-2", "run-B")
	if err != nil {
		t.Fatal(err)
	}

	if wsA.RootDir == wsB.RootDir || wsA.WorkspaceDir == wsB.WorkspaceDir || wsA.TmpDir == wsB.TmpDir {
		t.Fatalf("concurrent workspaces must have strictly distinct paths")
	}

	// Write conflicting identically named files in both workspaces
	fileA := filepath.Join(wsA.WorkspaceDir, "diagnose.py")
	fileB := filepath.Join(wsB.WorkspaceDir, "diagnose.py")
	_ = os.WriteFile(fileA, []byte("# Script A logic\nprint('task A')\n"), 0600)
	_ = os.WriteFile(fileB, []byte("# Script B logic\nprint('task B')\n"), 0600)

	outA := filepath.Join(wsA.OutputsDir, "result.json")
	outB := filepath.Join(wsB.OutputsDir, "result.json")
	_ = os.WriteFile(outA, []byte(`{"task":"A"}`), 0600)
	_ = os.WriteFile(outB, []byte(`{"task":"B"}`), 0600)

	// Verify isolation
	dataA, _ := os.ReadFile(fileA)
	dataB, _ := os.ReadFile(fileB)
	if string(dataA) == string(dataB) || !strings.Contains(string(dataA), "task A") || !strings.Contains(string(dataB), "task B") {
		t.Fatalf("concurrent files collided")
	}

	// Run A finishes and cleans up
	if err := wsA.Cleanup(); err != nil {
		t.Fatalf("cleanup wsA failed: %v", err)
	}
	if _, err := os.Stat(wsA.RootDir); !os.IsNotExist(err) {
		t.Fatalf("wsA directory should be removed")
	}

	// Verify wsB is completely unharmed and accessible
	stillB, err := os.ReadFile(outB)
	if err != nil || string(stillB) != `{"task":"B"}` {
		t.Fatalf("wsB outputs should remain intact after wsA was cleaned up")
	}

	_ = wsB.Cleanup()
}

func TestCleanupNotBlockedOnNetworkError(t *testing.T) {
	// Configure dead manager URL
	client := &Client{
		ManagerURL: "http://127.0.0.1:59999",
		Token:      "dead-token",
		HTTP:       &http.Client{Timeout: 50 * time.Millisecond},
	}

	ws, err := NewTaskWorkspace(t.TempDir(), "rt-offline", "job-offline", "issue-offline", "run-offline")
	if err != nil {
		t.Fatal(err)
	}

	dummyPath := filepath.Join(ws.WorkspaceDir, "scratch.log")
	_ = os.WriteFile(dummyPath, []byte("scratch logs\n"), 0600)

	cleaner := NewTaskCleaner(client)
	// Even though reporting to manager fails due to network error, local directory must still be completely removed
	_ = cleaner.CleanupInstance(context.Background(), ws, nil, nil)

	if _, statErr := os.Stat(ws.RootDir); !os.IsNotExist(statErr) {
		t.Fatalf("workspace root must be deleted even if reporting status over network fails")
	}
}

func TestWorkspaceCleanupReadOnlyInputsPreservesCache(t *testing.T) {
	base := t.TempDir()
	ws, e := NewTaskWorkspace(base, "r", "j", "i", "run")
	if e != nil {
		t.Fatal(e)
	}
	input := filepath.Join(ws.InputsDir, "readonly.log")
	if e = os.WriteFile(input, []byte("input"), 0400); e != nil {
		t.Fatal(e)
	}
	cache := filepath.Join(base, "cached.data")
	_ = os.WriteFile(cache, []byte("keep"), 0600)
	if e = ws.Cleanup(); e != nil {
		t.Fatal(e)
	}
	if _, e = os.Stat(cache); e != nil {
		t.Fatal("task cleanup removed shared cache")
	}
}
