package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"errors"
	"strings"
	"time"
)

var ErrWorkSlice = errors.New("expert work slice exhausted; persisted continuation required")

// ToolSliceLimit reserves navigation capacity for larger squads without removing a hard bound.
func ToolSliceLimit(t Task) int {
	n := 20
	if t.ReActPolicy != nil && t.ReActPolicy.MaxStepsPerSlice > 0 {
		n = t.ReActPolicy.MaxStepsPerSlice
	}
	if t.Squad != nil {
		n += 2 * len(t.Squad.Tasks)
	}
	if n > 120 {
		n = 120
	}
	return n
}

// resumeWorkSlice requires a durable task-wide inference ledger and refuses uncertain operations.
func resumeWorkSlice(j *model.DiagnosisJob, i *model.DiagnosisIssue, message string, now time.Time) bool {
	if !strings.Contains(message, ErrWorkSlice.Error()) || j.InferenceBudget == nil || j.WorkContinuations >= 8 || i.Memory == "" {
		return false
	}
	for _, issue := range j.Issues {
		if issue.UnverifiedOperations > 0 {
			return false
		}
	}
	policy := model.InferenceBudgetPolicy{}
	if j.Config.InferenceBudget != nil {
		policy = *j.Config.InferenceBudget
	}
	policy = policy.Effective()
	b := j.InferenceBudget
	if b.Calls >= policy.MaxCalls || b.InputTokens >= policy.MaxInputTokens || b.OutputTokens >= policy.MaxOutputTokens || (policy.MaxCostMicrousd > 0 && (b.UnknownCost || b.CostMicrousd >= policy.MaxCostMicrousd)) {
		return false
	}
	// Continuations share the original job execution horizon, not a fresh timeout.
	first := now
	for _, run := range j.Runs {
		if !run.StartedAt.IsZero() && run.StartedAt.Before(first) {
			first = run.StartedAt
		}
	}
	if !now.Before(first.Add(j.Config.GetAgentTimeout())) {
		return false
	}
	j.WorkContinuations++
	i.Status, i.Phase, i.Error = "todo", "continuation_queued", ""
	i.QueuedAt = now
	Event(j, i.ID, "issue.continuation_queued", "执行片段结束；保留检查点并继续使用原任务预算")
	return true
}
