package diagnosisclient

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/diskutil"
	"dist-log-analyzer/internal/model"
)

// TaskStorageInfo describes the storage footprint and status of an individual task workspace instance.
type TaskStorageInfo struct {
	RuntimeKey string    `json:"runtime_key"`
	JobKey     string    `json:"job_key"`
	IssueKey   string    `json:"issue_key"`
	InstanceID string    `json:"instance_id"`
	Path       string    `json:"path"`
	SizeBytes  int64     `json:"size_bytes"`
	FileCount  int       `json:"file_count"`
	ModTime    time.Time `json:"mod_time"`
	IsActive   bool      `json:"is_active"`
}

// ClientStorageReport contains host filesystem capacity and detailed task workspace usage.
type ClientStorageReport struct {
	Disk            diskutil.DiskCapacity `json:"disk"`
	TasksRoot       string                `json:"tasks_root"`
	TotalTaskBytes  int64                 `json:"total_task_bytes"`
	TotalTaskFiles  int                   `json:"total_task_files"`
	TotalTaskCount  int                   `json:"total_task_count"`
	Tasks           []TaskStorageInfo     `json:"tasks"`
	OtherStateBytes int64                 `json:"other_state_bytes"`
}

// ToRuntimeStorage converts report into model.DiagnosisRuntimeStorage for Manager synchronization.
func (r *ClientStorageReport) ToRuntimeStorage() *model.DiagnosisRuntimeStorage {
	if r == nil {
		return nil
	}
	var taskSummaries []model.TaskStorageSummary
	for _, t := range r.Tasks {
		taskSummaries = append(taskSummaries, model.TaskStorageSummary{
			JobKey:     t.JobKey,
			IssueKey:   t.IssueKey,
			InstanceID: t.InstanceID,
			SizeBytes:  t.SizeBytes,
			FileCount:  t.FileCount,
			ModTime:    t.ModTime,
			IsActive:   t.IsActive,
		})
	}
	return &model.DiagnosisRuntimeStorage{
		DiskTotalBytes:  r.Disk.TotalBytes,
		DiskUsedBytes:   r.Disk.UsedBytes,
		DiskFreeBytes:   r.Disk.FreeBytes,
		DiskUsedPercent: r.Disk.UsedPercent,
		DiskMountPoint:  r.Disk.Path,
		TaskBytes:       r.TotalTaskBytes,
		TaskCount:       r.TotalTaskCount,
		TaskFiles:       r.TotalTaskFiles,
		Tasks:           taskSummaries,
		UpdatedAt:       time.Now().UTC(),
	}
}

// CleanOptions configures workspace cleanup filters and flags.
type CleanOptions struct {
	ActiveInstanceIDs map[string]bool `json:"active_instance_ids"`
	JobKey            string          `json:"job_key,omitempty"`
	OlderThan         time.Duration   `json:"older_than,omitempty"`
	DryRun            bool            `json:"dry_run,omitempty"`
}

// CleanResult reports the count of removed directories and bytes freed.
type CleanResult struct {
	RemovedCount       int      `json:"removed_count"`
	BytesFreed         int64    `json:"bytes_freed"`
	SkippedActiveCount int      `json:"skipped_active_count"`
	RemovedPaths       []string `json:"removed_paths,omitempty"`
	DryRun             bool     `json:"dry_run,omitempty"`
}

// CalculateDirSize recursively calculates the total size and file count in a directory.
func CalculateDirSize(dir string) (int64, int) {
	var totalBytes int64
	var fileCount int
	_ = filepath.WalkDir(dir, func(_ string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			return nil
		}
		fileCount++
		if info, err := d.Info(); err == nil {
			totalBytes += info.Size()
		}
		return nil
	})
	return totalBytes, fileCount
}

// InspectStorage analyzes the host disk capacity, task workspaces and other client-state usage.
func InspectStorage(baseDir string, activeInstanceIDs map[string]bool) (*ClientStorageReport, error) {
	if baseDir == "" {
		baseDir = "client-state"
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		absBase = baseDir
	}

	cap, err := diskutil.GetDiskCapacity(absBase)
	if err != nil {
		// Provide zero capacity fallback while still attempting task discovery
		cap = diskutil.DiskCapacity{Path: absBase}
	}

	tasksRoot := filepath.Join(absBase, "tasks")
	report := &ClientStorageReport{
		Disk:      cap,
		TasksRoot: tasksRoot,
		Tasks:     []TaskStorageInfo{},
	}

	if info, err := os.Stat(tasksRoot); err == nil && info.IsDir() {
		// Tasks are organized at depth 4: tasks/<runtime>/<job>/<issue>/<instance>/
		_ = filepath.Walk(tasksRoot, func(p string, d os.FileInfo, err error) error {
			if err != nil || !d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(tasksRoot, p)
			if err != nil {
				return nil
			}
			parts := strings.Split(filepath.ToSlash(rel), "/")
			if len(parts) == 4 {
				instanceID := parts[3]
				sizeBytes, fileCount := CalculateDirSize(p)
				isActive := activeInstanceIDs != nil && activeInstanceIDs[instanceID]

				item := TaskStorageInfo{
					RuntimeKey: parts[0],
					JobKey:     parts[1],
					IssueKey:   parts[2],
					InstanceID: instanceID,
					Path:       p,
					SizeBytes:  sizeBytes,
					FileCount:  fileCount,
					ModTime:    d.ModTime(),
					IsActive:   isActive,
				}
				report.Tasks = append(report.Tasks, item)
				report.TotalTaskBytes += sizeBytes
				report.TotalTaskFiles += fileCount
				report.TotalTaskCount++
				return filepath.SkipDir
			}
			return nil
		})
	}

	// Sort tasks by ModTime descending (newest first)
	sort.Slice(report.Tasks, func(i, j int) bool {
		return report.Tasks[i].ModTime.After(report.Tasks[j].ModTime)
	})

	// Measure other state directories (log-cache-v2, sessions)
	for _, sub := range []string{"log-cache-v2", "sessions"} {
		subDir := filepath.Join(absBase, sub)
		if st, e := os.Stat(subDir); e == nil && st.IsDir() {
			sz, _ := CalculateDirSize(subDir)
			report.OtherStateBytes += sz
		}
	}

	return report, nil
}

// CleanTaskWorkspaces safely deletes task workspace instances subject to active-task guards.
func CleanTaskWorkspaces(baseDir string, opts CleanOptions) (*CleanResult, error) {
	if baseDir == "" {
		baseDir = "client-state"
	}
	absBase, err := filepath.Abs(baseDir)
	if err != nil {
		return nil, fmt.Errorf("resolving base directory: %w", err)
	}
	tasksRoot := filepath.Clean(filepath.Join(absBase, "tasks"))

	result := &CleanResult{
		DryRun:       opts.DryRun,
		RemovedPaths: []string{},
	}

	if _, err := os.Stat(tasksRoot); err != nil {
		if os.IsNotExist(err) {
			return result, nil
		}
		return nil, err
	}

	now := time.Now()
	var targets []TaskStorageInfo

	// Walk up to depth 4: tasks/<rt>/<job>/<issue>/<instance>/
	err = filepath.Walk(tasksRoot, func(p string, d os.FileInfo, err error) error {
		if err != nil || !d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(tasksRoot, p)
		if err != nil {
			return nil
		}
		parts := strings.Split(filepath.ToSlash(rel), "/")
		if len(parts) == 4 {
			rtKey := parts[0]
			jobKey := parts[1]
			issueKey := parts[2]
			instanceID := parts[3]

			// 1. Never clean currently executing active tasks
			if opts.ActiveInstanceIDs != nil && opts.ActiveInstanceIDs[instanceID] {
				result.SkippedActiveCount++
				return filepath.SkipDir
			}

			// 2. Filter by Job Key if requested
			if opts.JobKey != "" && jobKey != opts.JobKey {
				return filepath.SkipDir
			}

			// 3. Filter by Age if requested
			if opts.OlderThan > 0 && now.Sub(d.ModTime()) < opts.OlderThan {
				return filepath.SkipDir
			}

			sizeBytes, fileCount := CalculateDirSize(p)
			targets = append(targets, TaskStorageInfo{
				RuntimeKey: rtKey,
				JobKey:     jobKey,
				IssueKey:   issueKey,
				InstanceID: instanceID,
				Path:       p,
				SizeBytes:  sizeBytes,
				FileCount:  fileCount,
				ModTime:    d.ModTime(),
			})
			return filepath.SkipDir
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	for _, item := range targets {
		result.BytesFreed += item.SizeBytes
		result.RemovedCount++
		result.RemovedPaths = append(result.RemovedPaths, item.Path)

		if !opts.DryRun {
			// Clear readonly attributes on files (especially inputs/ with 0400 on Windows)
			_ = filepath.WalkDir(item.Path, func(path string, entry os.DirEntry, walkErr error) error {
				if walkErr != nil || entry.IsDir() || entry.Type()&os.ModeSymlink != 0 {
					return nil
				}
				if info, e := entry.Info(); e == nil && info.Mode().IsRegular() {
					_ = os.Chmod(path, 0600)
				}
				return nil
			})

			// Remove instance directory
			if rmErr := os.RemoveAll(item.Path); rmErr != nil {
				return result, fmt.Errorf("removing task directory %s: %w", item.Path, rmErr)
			}

			// Prune empty parent directories (issue -> job -> runtime)
			pruneEmptyParents(item.Path, tasksRoot)
		}
	}

	return result, nil
}

// pruneEmptyParents removes empty parent directories up to tasksRoot.
func pruneEmptyParents(dir, boundary string) {
	parent := filepath.Dir(dir)
	for parent != boundary && strings.HasPrefix(parent, boundary) {
		entries, err := os.ReadDir(parent)
		if err != nil || len(entries) > 0 {
			break
		}
		if err := os.Remove(parent); err != nil {
			break
		}
		parent = filepath.Dir(parent)
	}
}
