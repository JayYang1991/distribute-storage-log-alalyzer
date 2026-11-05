package diagnosisclient

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestInspectStorage_Basic(t *testing.T) {
	tempBase, err := os.MkdirTemp("", "inspect-storage-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempBase)

	// Create task 1: tasks/rt1/job1/issue1/inst1
	inst1Dir := filepath.Join(tempBase, "tasks", "rt1", "job1", "issue1", "inst1")
	if err := os.MkdirAll(filepath.Join(inst1Dir, "inputs"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inst1Dir, "inputs", "log.txt"), []byte("hello world 12345"), 0600); err != nil {
		t.Fatal(err)
	}

	// Create task 2: tasks/rt1/job2/issue2/inst2
	inst2Dir := filepath.Join(tempBase, "tasks", "rt1", "job2", "issue2", "inst2")
	if err := os.MkdirAll(filepath.Join(inst2Dir, "outputs"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inst2Dir, "outputs", "res.json"), []byte(`{"status":"ok"}`), 0600); err != nil {
		t.Fatal(err)
	}

	activeMap := map[string]bool{"inst1": true}
	report, err := InspectStorage(tempBase, activeMap)
	if err != nil {
		t.Fatalf("InspectStorage failed: %v", err)
	}

	if report.TotalTaskCount != 2 {
		t.Errorf("expected 2 tasks, got %d", report.TotalTaskCount)
	}
	if report.TotalTaskFiles != 2 {
		t.Errorf("expected 2 files, got %d", report.TotalTaskFiles)
	}
	if report.TotalTaskBytes != int64(len("hello world 12345")+len(`{"status":"ok"}`)) {
		t.Errorf("unexpected total bytes: %d", report.TotalTaskBytes)
	}

	// Check IsActive mapping
	foundInst1, foundInst2 := false, false
	for _, task := range report.Tasks {
		if task.InstanceID == "inst1" {
			foundInst1 = true
			if !task.IsActive {
				t.Errorf("expected inst1 to be active")
			}
		}
		if task.InstanceID == "inst2" {
			foundInst2 = true
			if task.IsActive {
				t.Errorf("expected inst2 to not be active")
			}
		}
	}
	if !foundInst1 || !foundInst2 {
		t.Errorf("expected to find both tasks in report")
	}

	// Test ToRuntimeStorage converter
	rtStorage := report.ToRuntimeStorage()
	if rtStorage == nil || rtStorage.TaskCount != 2 || len(rtStorage.Tasks) != 2 {
		t.Errorf("unexpected runtime storage conversion: %+v", rtStorage)
	}
}

func TestCleanTaskWorkspaces_ActiveTaskProtection(t *testing.T) {
	tempBase, err := os.MkdirTemp("", "clean-storage-active-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempBase)

	// inst-active is running
	activeDir := filepath.Join(tempBase, "tasks", "rt", "job1", "issue1", "inst-active")
	_ = os.MkdirAll(activeDir, 0700)
	_ = os.WriteFile(filepath.Join(activeDir, "data.log"), []byte("active task content"), 0600)

	// inst-stale is historical
	staleDir := filepath.Join(tempBase, "tasks", "rt", "job1", "issue1", "inst-stale")
	_ = os.MkdirAll(staleDir, 0700)
	_ = os.WriteFile(filepath.Join(staleDir, "data.log"), []byte("stale task content"), 0600)

	activeMap := map[string]bool{"inst-active": true}
	res, err := CleanTaskWorkspaces(tempBase, CleanOptions{ActiveInstanceIDs: activeMap})
	if err != nil {
		t.Fatalf("CleanTaskWorkspaces failed: %v", err)
	}

	if res.SkippedActiveCount != 1 {
		t.Errorf("expected 1 active task skipped, got %d", res.SkippedActiveCount)
	}
	if res.RemovedCount != 1 {
		t.Errorf("expected 1 task removed, got %d", res.RemovedCount)
	}

	// Verify inst-active still exists
	if _, err := os.Stat(activeDir); err != nil {
		t.Errorf("active task workspace was deleted: %v", err)
	}
	// Verify inst-stale was deleted
	if _, err := os.Stat(staleDir); !os.IsNotExist(err) {
		t.Errorf("stale task workspace was not deleted")
	}
}

func TestCleanTaskWorkspaces_DryRun(t *testing.T) {
	tempBase, err := os.MkdirTemp("", "clean-storage-dryrun-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempBase)

	instDir := filepath.Join(tempBase, "tasks", "rt", "job1", "issue1", "inst-dry")
	_ = os.MkdirAll(instDir, 0700)
	content := []byte("dry run file content")
	_ = os.WriteFile(filepath.Join(instDir, "data.log"), content, 0600)

	res, err := CleanTaskWorkspaces(tempBase, CleanOptions{DryRun: true})
	if err != nil {
		t.Fatalf("dry run failed: %v", err)
	}

	if res.RemovedCount != 1 || res.BytesFreed != int64(len(content)) {
		t.Errorf("unexpected dry run result: %+v", res)
	}
	// Verify directory still exists after dry-run
	if _, err := os.Stat(instDir); err != nil {
		t.Errorf("dry run deleted workspace unexpectedly: %v", err)
	}
}

func TestCleanTaskWorkspaces_FiltersAndPruneEmptyParents(t *testing.T) {
	tempBase, err := os.MkdirTemp("", "clean-storage-filters-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempBase)

	// Task in job-target
	targetDir := filepath.Join(tempBase, "tasks", "rt", "job-target", "issue1", "inst-target")
	_ = os.MkdirAll(targetDir, 0700)
	_ = os.WriteFile(filepath.Join(targetDir, "file.txt"), []byte("target file"), 0600)

	// Task in job-other
	otherDir := filepath.Join(tempBase, "tasks", "rt", "job-other", "issue2", "inst-other")
	_ = os.MkdirAll(otherDir, 0700)
	_ = os.WriteFile(filepath.Join(otherDir, "file.txt"), []byte("other file"), 0600)

	// Clean only job-target with OlderThan filter
	res, err := CleanTaskWorkspaces(tempBase, CleanOptions{JobKey: "job-target", OlderThan: 1 * time.Nanosecond})
	if err != nil {
		t.Fatalf("cleaning job-target failed: %v", err)
	}

	if res.RemovedCount != 1 {
		t.Errorf("expected 1 task removed, got %d", res.RemovedCount)
	}
	if _, err := os.Stat(targetDir); !os.IsNotExist(err) {
		t.Errorf("target task directory was not removed")
	}
	if _, err := os.Stat(otherDir); err != nil {
		t.Errorf("other task directory was removed unexpectedly")
	}

	// Verify job-target's parent directories were pruned
	targetParent := filepath.Join(tempBase, "tasks", "rt", "job-target")
	if _, err := os.Stat(targetParent); !os.IsNotExist(err) {
		t.Errorf("empty parent directory was not pruned: %s", targetParent)
	}
}

func TestInspectStorage_ResidualAndOrphanDirs(t *testing.T) {
	tempBase, err := os.MkdirTemp("", "inspect-storage-residual-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempBase)

	// 1. Standard depth-4 task: tasks/rt1/job1/issue1/inst1
	stdDir := filepath.Join(tempBase, "tasks", "rt1", "job1", "issue1", "inst1", "inputs")
	if err := os.MkdirAll(stdDir, 0700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(stdDir, "log.txt"), bytesRepeat("a", 100), 0600)

	// 2. Irregular depth-2 task with workspace: tasks/custom-job/run-222/workspace
	markerDir := filepath.Join(tempBase, "tasks", "custom-job", "run-222", "workspace")
	if err := os.MkdirAll(markerDir, 0700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(markerDir, "data.log"), bytesRepeat("b", 200), 0600)

	// 3. Orphaned leaf directory at depth 1: tasks/orphan-leftover
	orphanDir := filepath.Join(tempBase, "tasks", "orphan-leftover")
	if err := os.MkdirAll(orphanDir, 0700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(orphanDir, "leftover.log"), bytesRepeat("c", 300), 0600)

	// 4. Aborted task leaf directory at depth 3: tasks/rt1/job3/aborted-issue
	abortedDir := filepath.Join(tempBase, "tasks", "rt1", "job3", "aborted-issue")
	if err := os.MkdirAll(abortedDir, 0700); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(abortedDir, "crash.log"), bytesRepeat("d", 400), 0600)

	report, err := InspectStorage(tempBase, nil)
	if err != nil {
		t.Fatalf("InspectStorage failed: %v", err)
	}

	if report.TotalTaskCount != 4 {
		t.Errorf("expected 4 tasks/residual directories, got %d", report.TotalTaskCount)
	}
	if report.TotalTaskFiles != 4 {
		t.Errorf("expected 4 files, got %d", report.TotalTaskFiles)
	}
	if report.TotalTaskBytes != 1000 {
		t.Errorf("expected 1000 total bytes, got %d", report.TotalTaskBytes)
	}

	foundStd := false
	foundMarker := false
	foundOrphan := false
	foundAborted := false

	for _, task := range report.Tasks {
		if task.InstanceID == "inst1" {
			foundStd = true
			if task.Residual {
				t.Errorf("expected standard task inst1 to not be residual")
			}
			if task.SizeBytes != 100 {
				t.Errorf("expected inst1 size 100, got %d", task.SizeBytes)
			}
		}
		if task.InstanceID == "run-222" {
			foundMarker = true
			if !task.Residual {
				t.Errorf("expected run-222 to be residual")
			}
			if task.SizeBytes != 200 {
				t.Errorf("expected run-222 size 200, got %d", task.SizeBytes)
			}
		}
		if task.InstanceID == "orphan-leftover" {
			foundOrphan = true
			if !task.Residual {
				t.Errorf("expected orphan-leftover to be residual")
			}
			if task.SizeBytes != 300 {
				t.Errorf("expected orphan-leftover size 300, got %d", task.SizeBytes)
			}
		}
		if task.InstanceID == "aborted-issue" {
			foundAborted = true
			if !task.Residual {
				t.Errorf("expected aborted-issue to be residual")
			}
			if task.SizeBytes != 400 {
				t.Errorf("expected aborted-issue size 400, got %d", task.SizeBytes)
			}
		}
	}

	if !foundStd || !foundMarker || !foundOrphan || !foundAborted {
		t.Fatalf("not all tasks were discovered: std=%v marker=%v orphan=%v aborted=%v", foundStd, foundMarker, foundOrphan, foundAborted)
	}

	// Verify ToRuntimeStorage populates Path, SizeBytes, Bytes, and Residual
	rtStorage := report.ToRuntimeStorage()
	if rtStorage == nil || len(rtStorage.Tasks) != 4 {
		t.Fatalf("unexpected runtime storage conversion: %+v", rtStorage)
	}
	for _, st := range rtStorage.Tasks {
		if st.Path == "" {
			t.Errorf("expected task path to be populated for %s", st.InstanceID)
		}
		if st.SizeBytes <= 0 || st.Bytes != st.SizeBytes {
			t.Errorf("expected SizeBytes == Bytes > 0 for %s: size=%d, bytes=%d", st.InstanceID, st.SizeBytes, st.Bytes)
		}
	}
}

func TestCleanTaskWorkspaces_ResidualDirs(t *testing.T) {
	tempBase, err := os.MkdirTemp("", "clean-storage-residual-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempBase)

	// 1. Standard depth-4 task
	stdDir := filepath.Join(tempBase, "tasks", "rt1", "job1", "issue1", "inst1")
	_ = os.MkdirAll(stdDir, 0700)
	_ = os.WriteFile(filepath.Join(stdDir, "log.txt"), bytesRepeat("a", 100), 0600)

	// 2. Irregular depth-2 task with workspace
	markerDir := filepath.Join(tempBase, "tasks", "custom-job", "run-222", "workspace")
	_ = os.MkdirAll(markerDir, 0700)
	_ = os.WriteFile(filepath.Join(markerDir, "data.log"), bytesRepeat("b", 200), 0600)

	// 3. Orphaned leaf directory at depth 1
	orphanDir := filepath.Join(tempBase, "tasks", "orphan-leftover")
	_ = os.MkdirAll(orphanDir, 0700)
	_ = os.WriteFile(filepath.Join(orphanDir, "leftover.log"), bytesRepeat("c", 300), 0600)

	res, err := CleanTaskWorkspaces(tempBase, CleanOptions{})
	if err != nil {
		t.Fatalf("CleanTaskWorkspaces failed: %v", err)
	}

	if res.RemovedCount != 3 {
		t.Errorf("expected 3 directories cleaned, got %d", res.RemovedCount)
	}
	if res.BytesFreed != 600 {
		t.Errorf("expected 600 bytes freed, got %d", res.BytesFreed)
	}

	for _, d := range []string{stdDir, filepath.Join(tempBase, "tasks", "custom-job", "run-222"), orphanDir} {
		if _, err := os.Stat(d); !os.IsNotExist(err) {
			t.Errorf("expected directory %s to be removed", d)
		}
	}
}

func bytesRepeat(s string, count int) []byte {
	var b []byte
	for i := 0; i < count; i++ {
		b = append(b, []byte(s)...)
	}
	return b
}
