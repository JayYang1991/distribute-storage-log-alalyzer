package model

import "time"

// InboxItem represents one actionable or informational notification for a user.
type InboxItem struct {
	ID                string                      `json:"id"`
	Recipient         string                      `json:"recipient"`
	Kind              string                      `json:"kind"`     // "task_done", "task_blocked", "task_failed", "mention", "stage_handoff", "autopilot_failed", "autopilot_done"
	Severity          string                      `json:"severity"` // "info", "success", "warning", "danger"
	Title             string                      `json:"title"`
	Summary           string                      `json:"summary,omitempty"`
	JobID             string                      `json:"job_id,omitempty"`
	JobKind           string                      `json:"job_kind,omitempty"`
	IssueID           string                      `json:"issue_id,omitempty"`
	AutopilotID       string                      `json:"autopilot_id,omitempty"`
	Actor             string                      `json:"actor,omitempty"`
	BlockingQuestions []DiagnosisBlockingQuestion `json:"blocking_questions,omitempty"`
	Read              bool                        `json:"read"`
	Archived          bool                        `json:"archived"`
	CreatedAt         time.Time                   `json:"created_at"`
	ReadAt            time.Time                   `json:"read_at,omitempty"`
}

// InboxPreferences controls per-user notification delivery behavior.
type InboxPreferences struct {
	Username             string `json:"username"`
	IncludeStageHandoffs bool   `json:"include_stage_handoffs"`
}
