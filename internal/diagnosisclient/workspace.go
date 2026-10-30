package diagnosisclient

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"
	"unicode/utf16"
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
	BaseDir      string `json:"base_dir"`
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
func NewTaskWorkspace(baseDir, runtimeID, jobID, issueID, runID string, logFn ...func(string)) (*TaskWorkspace, error) {
	emit := func(msg string) {
		if len(logFn) > 0 && logFn[0] != nil {
			logFn[0](msg)
		}
	}
	if baseDir == "" {
		baseDir = "client-state"
	}
	baseDir, err := filepath.Abs(baseDir)
	if err != nil {
		emit(fmt.Sprintf("  • 基础目录解析失败 [%s]: %v\n", baseDir, err))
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

	if runtime.GOOS == "windows" {
		rtKey, jobKey, issueKey, runKey = compactWindowsTaskKeys(runtimeID, jobID, issueID, runID)
	}
	instanceID := fmt.Sprintf("%s-%s", runKey, attemptUUID)
	taskRoot := filepath.Join(baseDir, "tasks", rtKey, jobKey, issueKey, instanceID)
	if runtime.GOOS == "windows" && len(utf16.Encode([]rune(filepath.Join(taskRoot, "workspace")))) > 240 {
		return nil, fmt.Errorf("Windows task working directory exceeds safe process path length; configure a shorter state_dir")
	}
	emit(fmt.Sprintf("  • 规划隔离工作根路径: %s\n", taskRoot))

	ws := &TaskWorkspace{
		BaseDir:      baseDir,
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

	dirs := []struct {
		path string
		name string
		desc string
	}{
		{ws.ManifestsDir, "manifests/", "元数据与物化清单"},
		{ws.InputsDir, "inputs/", "只读授权日志挂载"},
		{ws.WorkspaceDir, "workspace/", "智能体执行隔离空间"},
		{ws.OutputsDir, "outputs/", "分析成果与导出产物"},
		{ws.TmpDir, "tmp/", "临时执行与缓存数据"},
	}

	for _, d := range dirs {
		if err := os.MkdirAll(d.path, 0700); err != nil {
			_ = os.RemoveAll(taskRoot)
			emit(fmt.Sprintf("  • [FAIL] 创建目录 %s 失败: %v\n", d.name, err))
			return nil, fmt.Errorf("failed creating workspace subdirectory %s: %w", d.path, err)
		}
		emit(fmt.Sprintf("  • [OK] 创建私有隔离目录 %-12s (权限 0700) -> %s\n", d.name, d.desc))
	}

	return ws, nil
}

// Cleanup safely removes the entire execution instance directory with strict attribution and symlink protection.
func (w *TaskWorkspace) Cleanup() error {
	if w == nil || w.RootDir == "" {
		return nil
	}
	clean := filepath.Clean(w.RootDir)
	base := w.BaseDir
	if base == "" {
		base = "client-state"
	}
	baseAbs, err := filepath.Abs(base)
	if err != nil {
		return fmt.Errorf("safety check failed resolving base dir: %w", err)
	}
	expectedTasksRoot := filepath.Clean(filepath.Join(baseAbs, "tasks"))

	rel, err := filepath.Rel(expectedTasksRoot, clean)
	if err != nil || strings.HasPrefix(rel, "..") || rel == "." {
		return fmt.Errorf("safety check failed: refusing to delete directory outside tasks/: %s", clean)
	}

	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 4 {
		return fmt.Errorf("safety check failed: directory depth is %d, expected exactly 4 parts: %s", len(parts), clean)
	}
	if w.InstanceID != "" && parts[3] != w.InstanceID {
		return fmt.Errorf("safety check failed: directory instance %q does not match workspace %q", parts[3], w.InstanceID)
	}

	// Verify no component along the ancestor path down to clean is a symlink
	curr := expectedTasksRoot
	for _, p := range parts {
		curr = filepath.Join(curr, p)
		lstat, err := os.Lstat(curr)
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return fmt.Errorf("safety check failed reading %s: %w", curr, err)
		}
		if lstat.Mode()&os.ModeSymlink != 0 {
			if curr == clean {
				return os.Remove(curr)
			}
			return fmt.Errorf("safety check failed: ancestor path %s is a symlink", curr)
		}
	}

	// Task inputs are read-only during execution. Windows needs the readonly
	// attribute cleared before deletion; never follow links while doing so.
	if err := filepath.WalkDir(clean, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.Type()&os.ModeSymlink != 0 || entry.IsDir() {
			return nil
		}
		info, e := entry.Info()
		if e != nil {
			return e
		}
		if info.Mode().IsRegular() {
			return os.Chmod(path, 0600)
		}
		return nil
	}); err != nil {
		return err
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

// Compact filesystem keys preserve the original identities in the manifest.
// CreateProcess's working-directory limit is stricter than Go filesystem I/O.
func compactWindowsTaskKeys(runtimeID, jobID, issueID, runID string) (string, string, string, string) {
	key := func(id string) string { sum := sha256.Sum256([]byte(id)); return hex.EncodeToString(sum[:10]) }
	return key(runtimeID), key(jobID), key(issueID), key(runID)
}
