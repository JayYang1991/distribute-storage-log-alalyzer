package model

import "time"

// Autopilot defines a recurring (cron) or event-driven (webhook) automated
// task trigger targeting a squad or standalone expert agent.
type Autopilot struct {
	ID                string    `json:"id"`
	Name              string    `json:"name"`
	Description       string    `json:"description,omitempty"`
	Enabled           bool      `json:"enabled"`
	Owner             string    `json:"owner"`
	TargetKind        string    `json:"target_kind"` // "squad" or "solo"
	SquadID           string    `json:"squad_id,omitempty"`
	AgentID           string    `json:"agent_id,omitempty"`
	ArchiveMode       string    `json:"archive_mode,omitempty"` // "", "fixed", "latest"
	ArchiveID         string    `json:"archive_id,omitempty"`
	TitleTemplate     string    `json:"title_template,omitempty"`
	Runbook           string    `json:"runbook"`
	Priority          int       `json:"priority,omitempty"` // 0..3
	ExtraSkillIDs     []string  `json:"extra_skill_ids,omitempty"`
	ScheduleCron      string    `json:"schedule_cron,omitempty"` // 5-field cron or @hourly/@daily/@weekly
	Timezone          string    `json:"timezone,omitempty"`      // IANA tz, default "UTC"
	WebhookEnabled    bool      `json:"webhook_enabled,omitempty"`
	WebhookSecret     string    `json:"webhook_secret,omitempty"`
	ExecutionMode     string    `json:"execution_mode,omitempty"`      // "create_task" (default) or "run_only"
	MaxConcurrentRuns int       `json:"max_concurrent_runs,omitempty"` // default 1, range 1..5
	LastTriggeredAt   time.Time `json:"last_triggered_at,omitempty"`
	NextRunAt         time.Time `json:"next_run_at,omitempty"`
	LastStatus        string    `json:"last_status,omitempty"`
	RunCount          int       `json:"run_count,omitempty"`
	FailureCount      int       `json:"failure_count,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
	UpdatedAt         time.Time `json:"updated_at"`
}

// EffectiveMaxConcurrentRuns returns the normalized concurrency cap (1..5).
func (a Autopilot) EffectiveMaxConcurrentRuns() int {
	if a.MaxConcurrentRuns <= 0 {
		return 1
	}
	if a.MaxConcurrentRuns > 5 {
		return 5
	}
	return a.MaxConcurrentRuns
}

// EffectiveExecutionMode returns "run_only" or "create_task" (default).
func (a Autopilot) EffectiveExecutionMode() string {
	if a.ExecutionMode == "run_only" {
		return "run_only"
	}
	return "create_task"
}

// EffectiveTimezone returns the configured timezone or "UTC".
func (a Autopilot) EffectiveTimezone() string {
	if a.Timezone == "" {
		return "UTC"
	}
	return a.Timezone
}

// AutopilotRun records one scheduled, webhook, or manual trigger execution.
type AutopilotRun struct {
	ID             string    `json:"id"`
	AutopilotID    string    `json:"autopilot_id"`
	AutopilotName  string    `json:"autopilot_name,omitempty"`
	TriggerSource  string    `json:"trigger_source"` // "cron", "webhook", "manual"
	TriggerActor   string    `json:"trigger_actor,omitempty"`
	PayloadSummary string    `json:"payload_summary,omitempty"`
	JobID          string    `json:"job_id,omitempty"`
	Status         string    `json:"status"` // "triggered", "running", "done", "failed", "blocked", "cancelled", "skipped"
	Error          string    `json:"error,omitempty"`
	StartedAt      time.Time `json:"started_at"`
	CompletedAt    time.Time `json:"completed_at,omitempty"`
	DurationMs     int64     `json:"duration_ms,omitempty"`
}
