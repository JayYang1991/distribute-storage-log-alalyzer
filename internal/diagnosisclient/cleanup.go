package diagnosisclient

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

type PendingCleanup struct {
	Report           model.CleanupStatusReport `json:"report"`
	RootDir          string                    `json:"root_dir"`
	BaseDir          string                    `json:"base_dir"`
	InstanceID       string                    `json:"instance_id"`
	Retries          int                       `json:"retries"`
	Reported         bool                      `json:"reported"`
	DirectoryRemoved bool                      `json:"directory_removed"`
	LastError        string                    `json:"last_error,omitempty"`
	ProcessStopError string                    `json:"process_stop_error,omitempty"`
	UpdatedAt        time.Time                 `json:"updated_at"`
}

// TaskCleaner executes forced directory cleanup, manages the persistent cleanup queue, and reports status to Manager.
type TaskCleaner struct {
	client *Client
	mu     sync.Mutex
}

// NewTaskCleaner creates a TaskCleaner instance.
func NewTaskCleaner(client *Client) *TaskCleaner {
	return &TaskCleaner{client: client}
}

func (c *TaskCleaner) queuePath() string {
	base := filepath.Join(os.TempDir(), "diagnosis-client")
	if c.client != nil && c.client.WorkDir != "" {
		base = c.client.WorkDir
	}
	return filepath.Join(base, "cleanup_queue.json")
}

func (c *TaskCleaner) loadQueue() ([]PendingCleanup, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.queuePath()
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var queue []PendingCleanup
	if err := json.Unmarshal(data, &queue); err != nil {
		return nil, err
	}
	return queue, nil
}

func (c *TaskCleaner) saveQueue(queue []PendingCleanup) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	p := c.queuePath()
	_ = os.MkdirAll(filepath.Dir(p), 0700)
	data, err := json.MarshalIndent(queue, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(p, data, 0600)
}

func (c *TaskCleaner) enqueue(entry PendingCleanup) {
	queue, _ := c.loadQueue()
	updated := false
	for i := range queue {
		if queue[i].Report.RunID == entry.Report.RunID && queue[i].InstanceID == entry.InstanceID {
			queue[i] = entry
			updated = true
			break
		}
	}
	if !updated {
		queue = append(queue, entry)
	}
	_ = c.saveQueue(queue)
}

// CleanupInstance stops any running host process, removes the task directory, and reports status.
func (c *TaskCleaner) CleanupInstance(ctx context.Context, ws *TaskWorkspace, procRuntime HostProcessRuntime, cmd *exec.Cmd) error {
	if ws == nil {
		return nil
	}

	// 1. Ensure host process termination
	var stopErr error
	if procRuntime != nil && cmd != nil {
		stopErr = procRuntime.Stop(cmd)
		if errors.Is(stopErr, os.ErrProcessDone) {
			stopErr = nil
		}
	}

	// 2. Safely remove execution instance directory with retries
	var cleanupErr error
	if stopErr != nil {
		cleanupErr = fmt.Errorf("host process termination failed: %w", stopErr)
	}
	for attempt := 0; stopErr == nil && attempt < 3; attempt++ {
		cleanupErr = ws.Cleanup()
		if cleanupErr == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	status := "cleaned"
	errSummary := ""
	dirRemoved := true
	if cleanupErr != nil {
		status = "cleanup_failed"
		errSummary = cleanupErr.Error()
		dirRemoved = false
	}

	report := model.CleanupStatusReport{
		RuntimeID:           ws.RuntimeID,
		JobID:               ws.JobID,
		IssueID:             ws.IssueID,
		RunID:               ws.RunID,
		ExecutionInstanceID: ws.InstanceID,
		Status:              status,
		ErrorSummary:        errSummary,
		CleanedAt:           time.Now().UTC(),
	}

	// 3. Report to manager
	reportCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	reportErr := c.client.call(reportCtx, "cleanup-status", report, nil)
	reported := (reportErr == nil)

	// 4. If directory removal or status report failed, persist to cleanup queue
	if !dirRemoved || !reported {
		stopDetail := ""
		if stopErr != nil {
			stopDetail = stopErr.Error()
		}
		c.enqueue(PendingCleanup{
			Report:           report,
			RootDir:          ws.RootDir,
			BaseDir:          ws.BaseDir,
			InstanceID:       ws.InstanceID,
			Retries:          1,
			Reported:         reported,
			DirectoryRemoved: dirRemoved,
			LastError:        errSummary,
			ProcessStopError: stopDetail,
			UpdatedAt:        time.Now().UTC(),
		})
	}

	if cleanupErr != nil {
		return fmt.Errorf("task directory cleanup failed: %w", cleanupErr)
	}
	if reportErr != nil {
		return fmt.Errorf("cleanup status report failed: %w", reportErr)
	}
	return nil
}

// ProcessPendingCleanups retries queued directory cleanups and reports status to Manager.
func (c *TaskCleaner) ProcessPendingCleanups(ctx context.Context) int {
	queue, err := c.loadQueue()
	if err != nil || len(queue) == 0 {
		return 0
	}

	remaining := make([]PendingCleanup, 0, len(queue))
	processed := 0

	for _, item := range queue {
		if ctx.Err() != nil {
			remaining = append(remaining, item)
			continue
		}

		// Try removing directory if not yet removed
		// A failed stop cannot safely be retried using a stale PID after restart.
		// Preserve its failure and directory for inspection, never claim cleaned.
		if !item.DirectoryRemoved && item.ProcessStopError == "" {
			ws := &TaskWorkspace{
				BaseDir:    item.BaseDir,
				InstanceID: item.InstanceID,
				RootDir:    item.RootDir,
			}
			if err := ws.Cleanup(); err == nil {
				item.DirectoryRemoved = true
				item.Report.Status = "cleaned"
				item.Report.ErrorSummary = ""
				item.LastError = ""
			} else {
				item.Retries++
				item.LastError = err.Error()
				item.Report.Status = "cleanup_failed"
				item.Report.ErrorSummary = err.Error()
			}
		}

		// Try reporting to manager if not yet reported or if status changed to cleaned
		reportCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
		reportErr := c.client.call(reportCtx, "cleanup-status", item.Report, nil)
		cancel()

		if reportErr == nil {
			item.Reported = true
		}

		if item.DirectoryRemoved && item.Reported {
			processed++
		} else {
			item.UpdatedAt = time.Now().UTC()
			remaining = append(remaining, item)
		}
	}

	_ = c.saveQueue(remaining)
	return processed
}
