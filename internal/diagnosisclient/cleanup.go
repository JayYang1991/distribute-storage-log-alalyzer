package diagnosisclient

import (
	"context"
	"fmt"
	"os/exec"
	"time"

	"dist-log-analyzer/internal/model"
)

// TaskCleaner executes forced directory cleanup and reports status to the Manager.
type TaskCleaner struct {
	client *Client
}

// NewTaskCleaner creates a TaskCleaner instance.
func NewTaskCleaner(client *Client) *TaskCleaner {
	return &TaskCleaner{client: client}
}

// CleanupInstance stops any running host process, removes the task directory, and reports status.
func (c *TaskCleaner) CleanupInstance(ctx context.Context, ws *TaskWorkspace, procRuntime HostProcessRuntime, cmd *exec.Cmd) error {
	if ws == nil {
		return nil
	}

	// 1. Ensure process termination
	if procRuntime != nil && cmd != nil {
		_ = procRuntime.Stop(cmd)
	}

	// 2. Safely remove execution instance directory with retries
	var cleanupErr error
	for attempt := 0; attempt < 3; attempt++ {
		cleanupErr = ws.Cleanup()
		if cleanupErr == nil {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}

	// 3. Report cleanup status to Manager
	status := "cleaned"
	errSummary := ""
	if cleanupErr != nil {
		status = "cleanup_failed"
		errSummary = cleanupErr.Error()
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

	// Report to manager with short timeout
	reportCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	_ = c.client.call(reportCtx, "cleanup-status", report, nil)

	if cleanupErr != nil {
		return fmt.Errorf("task directory cleanup failed: %w", cleanupErr)
	}
	return nil
}
