package diagnosisclient

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var safeKeyPattern = regexp.MustCompile(`[^a-zA-Z0-9_\-]+`)

func sanitizeTaskKey(key string) string {
	s := safeKeyPattern.ReplaceAllString(key, "_")
	s = strings.Trim(s, "_")
	if s == "" {
		return "unknown"
	}
	if len(s) > 64 {
		s = s[:64]
	}
	return s
}

// TaskWorkspace represents an isolated directory instance allocated for a single execution run.
type TaskWorkspace struct {
	InstanceID   string `json:"instance_id"`
	RuntimeID    string `json:"runtime_id"`
	JobID        string `json:"job_id"`
	IssueID      string `json:"issue_id"`
	RunID        string `json:"run_id"`
	AttemptUUID  string `json:"attempt_uuid"`
	RootDir      string `json:"root_dir"`
	ManifestsDir string `json:"manifests_dir"`
	InputsDir    string `json:"inputs_dir"`
	WorkspaceDir string `json:"workspace_dir"`
	OutputsDir   string `json:"outputs_dir"`
	TmpDir       string `json:"tmp_dir"`
}

// NewTaskWorkspace allocates and atomically creates an isolated workspace directory structure for a task run.
func NewTaskWorkspace(baseDir, runtimeID, jobID, issueID, runID string) (*TaskWorkspace, error) {
	if baseDir == "" {
		baseDir = "client-state"
	}
	baseDir, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, fmt.Errorf("invalid base directory: %w", err)
	}

	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("generating attempt uuid: %w", err)
	}
	attemptUUID := hex.EncodeToString(b)

	rtKey := sanitizeTaskKey(runtimeID)
	jobKey := sanitizeTaskKey(jobID)
	issueKey := sanitizeTaskKey(issueID)
	runKey := sanitizeTaskKey(runID)

	instanceID := fmt.Sprintf("%s-%s", runKey, attemptUUID)
	taskRoot := filepath.Join(baseDir, "tasks", rtKey, jobKey, issueKey, instanceID)

	ws := &TaskWorkspace{
		InstanceID:   instanceID,
		RuntimeID:    runtimeID,
		JobID:        jobID,
		IssueID:      issueID,
		RunID:        runID,
		AttemptUUID:  attemptUUID,
		RootDir:      taskRoot,
		ManifestsDir: filepath.Join(taskRoot, "manifests"),
		InputsDir:    filepath.Join(taskRoot, "inputs"),
		WorkspaceDir: filepath.Join(taskRoot, "workspace"),
		OutputsDir:   filepath.Join(taskRoot, "outputs"),
		TmpDir:       filepath.Join(taskRoot, "tmp"),
	}

	dirs := []string{
		ws.ManifestsDir,
		ws.InputsDir,
		ws.WorkspaceDir,
		ws.OutputsDir,
		ws.TmpDir,
	}

	for _, d := range dirs {
		if err := os.MkdirAll(d, 0700); err != nil {
			_ = os.RemoveAll(taskRoot)
			return nil, fmt.Errorf("failed creating workspace subdirectory %s: %w", d, err)
		}
	}

	return ws, nil
}

// Cleanup safely removes the entire execution instance directory.
func (w *TaskWorkspace) Cleanup() error {
	if w == nil || w.RootDir == "" {
		return nil
	}
	clean := filepath.Clean(w.RootDir)
	// Safety checks: ensure it is a subfolder under tasks/ and not root or empty
	if !strings.Contains(clean, filepath.Join("tasks", "")) {
		return errors.New("safety check failed: refusing to delete directory outside tasks/")
	}
	if clean == "/" || clean == "." || len(clean) < 10 {
		return errors.New("safety check failed: directory path too short or top-level")
	}
	return os.RemoveAll(clean)
}

// ReapOrphanedWorkspaces scans the task base directory and cleans up stale execution instances.
func ReapOrphanedWorkspaces(baseDir string, activeInstanceIDs map[string]bool, maxAge time.Duration) (int, error) {
	if baseDir == "" {
		baseDir = "client-state"
	}
	tasksRoot := filepath.Join(baseDir, "tasks")
	if _, err := os.Stat(tasksRoot); err != nil {
		if os.IsNotExist(err) {
			return 0, nil
		}
		return 0, err
	}

	reaped := 0
	now := time.Now()

	// Walk up to depth 4: tasks/<rt>/<job>/<issue>/<instance>/
	err := filepath.Walk(tasksRoot, func(p string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if !info.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(tasksRoot, p)
		if err != nil {
			return nil
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		// Instance directory is exactly at depth 4
		if len(parts) == 4 {
			instanceID := parts[3]
			if activeInstanceIDs != nil && activeInstanceIDs[instanceID] {
				return filepath.SkipDir
			}
			if maxAge > 0 && now.Sub(info.ModTime()) < maxAge {
				return filepath.SkipDir
			}
			if removeErr := os.RemoveAll(p); removeErr == nil {
				reaped++
			}
			return filepath.SkipDir
		}
		return nil
	})

	return reaped, err
}

