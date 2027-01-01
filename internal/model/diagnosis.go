package model

import (
	"strings"
	"time"

	"dist-log-analyzer/internal/logdata"
)

// DiagnosisConfig is administrator-owned. A job retains its own immutable snapshot.
type DiagnosisConfig struct {
	InferenceBudget            *InferenceBudgetPolicy `json:"inference_budget,omitempty"`
	ReActPolicy                *ReActEnginePolicy     `json:"react_policy,omitempty"`
	ReportPolicy               *ReportOutputPolicy    `json:"report_policy,omitempty"`
	ResolvedReportDelivery     *ReportDeliveryPolicy  `json:"resolved_report_delivery,omitempty"`
	Squads                     []AgentSquad           `json:"squads,omitempty"`
	Skills                     []DiagnosisSkill       `json:"skills,omitempty"`
	Revision                   int                    `json:"revision"`
	Agents                     []DiagnosisAgent       `json:"agents"`
	Bindings                   []DiagnosisBinding     `json:"bindings"`
	SREAgentID                 string                 `json:"sre_agent_id"`
	GeneralAgentID             string                 `json:"general_agent_id,omitempty"`
	QueueTimeoutSec            int                    `json:"queue_timeout_sec,omitempty"`
	DebateRoundsLimit          int                    `json:"debate_rounds_limit,omitempty"`
	AgentTimeoutSec            int                    `json:"agent_timeout_sec,omitempty"`
	JobTimeoutHours            int                    `json:"job_timeout_hours,omitempty"`
	ClientMaxRetries           int                    `json:"client_max_retries,omitempty"`
	ToolBudgetScanningMax      int                    `json:"tool_budget_scanning_max,omitempty"`
	ToolBudgetMetadataMax      int                    `json:"tool_budget_metadata_max,omitempty"`
	ToolBudgetCollaborationMax int                    `json:"tool_budget_collaboration_max,omitempty"`
	MaxEvidencePerJob          int                    `json:"max_evidence_per_job,omitempty"`
	MaxPrefetchSingleFileMB    int                    `json:"max_prefetch_single_file_mb,omitempty"`
	MaxPrefetchTotalMB         int                    `json:"max_prefetch_total_mb,omitempty"`
	DataAccessMode             string                 `json:"data_access_mode,omitempty"` // "", "auto", "remote_only", "prefetch"
	MaxConcurrentAutopilotRuns int                    `json:"max_concurrent_autopilot_runs,omitempty"`
	GlobalMaxRunningJobs       int                    `json:"global_max_running_jobs,omitempty"`
	GlobalMaxQueuedJobs        int                    `json:"global_max_queued_jobs,omitempty"`
	OwnerMaxActiveJobs         int                    `json:"owner_max_active_jobs,omitempty"`
	BuiltinMaxConcurrency      int                    `json:"builtin_max_concurrency,omitempty"`
	ModelProxyMaxQueue         int                    `json:"model_proxy_max_queue,omitempty"`
	ThrottleWaitTimeoutSec     int                    `json:"throttle_wait_timeout_sec,omitempty"`
}

const (
	DefaultReportSummaryMaxChars = 500
	MinReportSummaryMaxChars     = 120
	MaxReportSummaryMaxChars     = 1200
)

// ReportOutputPolicy defines administrator-owned global report style, prompt overrides,
// Markdown templates, and IM summary limits while keeping protocol/safety gates locked.
type ReportOutputPolicy struct {
	StyleInstructions   string                `json:"style_instructions,omitempty"`
	SoloPromptOverride  string                `json:"solo_prompt_override,omitempty"`
	SoloReportTemplate  string                `json:"solo_report_template,omitempty"`
	SquadLeaderTemplate string                `json:"squad_leader_template,omitempty"`
	SquadLeaderStyle    string                `json:"squad_leader_style,omitempty"`
	SquadMemberTemplate string                `json:"squad_member_template,omitempty"`
	SummaryGuidance     string                `json:"summary_guidance,omitempty"`
	SummaryMaxChars     int                   `json:"summary_max_chars,omitempty"`
	SoloDelivery        *ReportDeliveryPolicy `json:"solo_delivery,omitempty"`
	SquadDelivery       *ReportDeliveryPolicy `json:"squad_delivery,omitempty"`
}

// EffectiveSummaryMaxChars returns the configured IM summary character cap, clamped
// to [MinReportSummaryMaxChars, MaxReportSummaryMaxChars], or DefaultReportSummaryMaxChars if unset.
func (p *ReportOutputPolicy) EffectiveSummaryMaxChars() int {
	if p == nil || p.SummaryMaxChars <= 0 {
		return DefaultReportSummaryMaxChars
	}
	if p.SummaryMaxChars < MinReportSummaryMaxChars {
		return MinReportSummaryMaxChars
	}
	if p.SummaryMaxChars > MaxReportSummaryMaxChars {
		return MaxReportSummaryMaxChars
	}
	return p.SummaryMaxChars
}

// ReActEnginePolicy controls the agent's iterative reasoning, tool execution, and self-healing loop.
type ReActEnginePolicy struct {
	MaxStepsPerSlice        int `json:"max_steps_per_slice,omitempty"`
	SoftDeadlineWarnSteps   int `json:"soft_deadline_warn_steps,omitempty"`
	MaxParallelTools        int `json:"max_parallel_tools,omitempty"`
	LoopGuardMaxDuplicates  int `json:"loop_guard_max_duplicates,omitempty"`
	LoopGuardMaxZeroHits    int `json:"loop_guard_max_zero_hits,omitempty"`
	ObsMaskHotTurns         int `json:"obs_mask_hot_turns,omitempty"`
	ObsMaskThresholdBytes   int `json:"obs_mask_threshold_bytes,omitempty"`
	CompactionWatermarkPct  int `json:"compaction_watermark_pct,omitempty"`
	InLoopValidationRetries int `json:"in_loop_validation_retries,omitempty"`
}

func DefaultReActEnginePolicy() ReActEnginePolicy {
	return ReActEnginePolicy{
		MaxStepsPerSlice:        20,
		SoftDeadlineWarnSteps:   2,
		MaxParallelTools:        4,
		LoopGuardMaxDuplicates:  2,
		LoopGuardMaxZeroHits:    4,
		ObsMaskHotTurns:         3,
		ObsMaskThresholdBytes:   1500,
		CompactionWatermarkPct:  80,
		InLoopValidationRetries: 2,
	}
}

func (p ReActEnginePolicy) Effective() ReActEnginePolicy {
	def := DefaultReActEnginePolicy()
	if p.MaxStepsPerSlice <= 0 {
		p.MaxStepsPerSlice = def.MaxStepsPerSlice
	} else if p.MaxStepsPerSlice < 5 {
		p.MaxStepsPerSlice = 5
	} else if p.MaxStepsPerSlice > 120 {
		p.MaxStepsPerSlice = 120
	}

	if p.SoftDeadlineWarnSteps <= 0 {
		p.SoftDeadlineWarnSteps = def.SoftDeadlineWarnSteps
	} else if p.SoftDeadlineWarnSteps > 5 {
		p.SoftDeadlineWarnSteps = 5
	}

	if p.MaxParallelTools <= 0 {
		p.MaxParallelTools = def.MaxParallelTools
	} else if p.MaxParallelTools > 8 {
		p.MaxParallelTools = 8
	}

	if p.LoopGuardMaxDuplicates <= 0 {
		p.LoopGuardMaxDuplicates = def.LoopGuardMaxDuplicates
	} else if p.LoopGuardMaxDuplicates > 5 {
		p.LoopGuardMaxDuplicates = 5
	}

	if p.LoopGuardMaxZeroHits <= 0 {
		p.LoopGuardMaxZeroHits = def.LoopGuardMaxZeroHits
	} else if p.LoopGuardMaxZeroHits < 2 {
		p.LoopGuardMaxZeroHits = 2
	} else if p.LoopGuardMaxZeroHits > 10 {
		p.LoopGuardMaxZeroHits = 10
	}

	if p.ObsMaskHotTurns <= 0 {
		p.ObsMaskHotTurns = def.ObsMaskHotTurns
	} else if p.ObsMaskHotTurns > 10 {
		p.ObsMaskHotTurns = 10
	}

	if p.ObsMaskThresholdBytes <= 0 {
		p.ObsMaskThresholdBytes = def.ObsMaskThresholdBytes
	} else if p.ObsMaskThresholdBytes < 500 {
		p.ObsMaskThresholdBytes = 500
	} else if p.ObsMaskThresholdBytes > 32000 {
		p.ObsMaskThresholdBytes = 32000
	}

	if p.CompactionWatermarkPct <= 0 {
		p.CompactionWatermarkPct = def.CompactionWatermarkPct
	} else if p.CompactionWatermarkPct < 50 {
		p.CompactionWatermarkPct = 50
	} else if p.CompactionWatermarkPct > 95 {
		p.CompactionWatermarkPct = 95
	}

	if p.InLoopValidationRetries < 0 {
		p.InLoopValidationRetries = def.InLoopValidationRetries
	} else if p.InLoopValidationRetries > 5 {
		p.InLoopValidationRetries = 5
	}
	return p
}

func (c DiagnosisConfig) EffectiveReActPolicy(agent *DiagnosisAgent) ReActEnginePolicy {
	base := DefaultReActEnginePolicy()
	if c.ReActPolicy != nil {
		base = c.ReActPolicy.Effective()
	}
	if agent != nil && agent.ReActPolicy != nil {
		ov := *agent.ReActPolicy
		if ov.MaxStepsPerSlice > 0 {
			base.MaxStepsPerSlice = ov.MaxStepsPerSlice
		}
		if ov.SoftDeadlineWarnSteps > 0 {
			base.SoftDeadlineWarnSteps = ov.SoftDeadlineWarnSteps
		}
		if ov.MaxParallelTools > 0 {
			base.MaxParallelTools = ov.MaxParallelTools
		}
		if ov.LoopGuardMaxDuplicates > 0 {
			base.LoopGuardMaxDuplicates = ov.LoopGuardMaxDuplicates
		}
		if ov.LoopGuardMaxZeroHits > 0 {
			base.LoopGuardMaxZeroHits = ov.LoopGuardMaxZeroHits
		}
		if ov.ObsMaskHotTurns > 0 {
			base.ObsMaskHotTurns = ov.ObsMaskHotTurns
		}
		if ov.ObsMaskThresholdBytes > 0 {
			base.ObsMaskThresholdBytes = ov.ObsMaskThresholdBytes
		}
		if ov.CompactionWatermarkPct > 0 {
			base.CompactionWatermarkPct = ov.CompactionWatermarkPct
		}
		if ov.InLoopValidationRetries > 0 {
			base.InLoopValidationRetries = ov.InLoopValidationRetries
		}
		base = base.Effective()
	}
	return base
}

func (c DiagnosisConfig) GetAgentTimeout() time.Duration {
	if c.AgentTimeoutSec < 7200 {
		return 2 * time.Hour
	}
	return time.Duration(c.AgentTimeoutSec) * time.Second
}

func (c DiagnosisConfig) GetJobTimeout() time.Duration {
	if c.JobTimeoutHours <= 0 {
		return 12 * time.Hour
	}
	return time.Duration(c.JobTimeoutHours) * time.Hour
}

func (c DiagnosisConfig) GetClientMaxRetries() int {
	if c.ClientMaxRetries <= 0 {
		return 3
	}
	if c.ClientMaxRetries > 10 {
		return 10
	}
	return c.ClientMaxRetries
}

func (c DiagnosisConfig) GetDebateRoundsLimit() int {
	if c.DebateRoundsLimit <= 0 {
		return 2
	}
	if c.DebateRoundsLimit > 5 {
		return 5
	}
	return c.DebateRoundsLimit
}

func (c DiagnosisConfig) GetToolBudgetScanningMax() int {
	if c.ToolBudgetScanningMax <= 0 {
		return 30
	}
	return c.ToolBudgetScanningMax
}

func (c DiagnosisConfig) GetToolBudgetMetadataMax() int {
	if c.ToolBudgetMetadataMax <= 0 {
		return 50
	}
	return c.ToolBudgetMetadataMax
}

func (c DiagnosisConfig) GetToolBudgetCollaborationMax() int {
	if c.ToolBudgetCollaborationMax <= 0 {
		return 15
	}
	return c.ToolBudgetCollaborationMax
}

func (c DiagnosisConfig) GetMaxEvidencePerJob() int {
	if c.MaxEvidencePerJob <= 0 {
		return 1000
	}
	return c.MaxEvidencePerJob
}

func (c DiagnosisConfig) GetMaxPrefetchSingleFileMB() int {
	if c.MaxPrefetchSingleFileMB <= 0 {
		return 100
	}
	return c.MaxPrefetchSingleFileMB
}

func (c DiagnosisConfig) GetMaxPrefetchTotalMB() int {
	if c.MaxPrefetchTotalMB <= 0 {
		return 500
	}
	return c.MaxPrefetchTotalMB
}

// UsesRemoteSandboxDefault returns true when jobs should prefer zero-download
// Worker Docker sandbox execution and mount the authorized log directory read-only.
// When DataAccessMode is "" or "auto", leaving both prefetch limits unset (0)
// activates remote_sandbox mode automatically.
func (c DiagnosisConfig) UsesRemoteSandboxDefault() bool {
	switch strings.ToLower(strings.TrimSpace(c.DataAccessMode)) {
	case "remote_only":
		return true
	case "prefetch":
		return false
	default:
		return c.MaxPrefetchSingleFileMB <= 0 && c.MaxPrefetchTotalMB <= 0
	}
}

func (c DiagnosisConfig) GetMaxConcurrentAutopilotRuns() int {
	if c.MaxConcurrentAutopilotRuns <= 0 {
		return 4
	}
	if c.MaxConcurrentAutopilotRuns > 32 {
		return 32
	}
	return c.MaxConcurrentAutopilotRuns
}

func (c DiagnosisConfig) GetGlobalMaxRunningJobs() int {
	if c.GlobalMaxRunningJobs <= 0 {
		return 50
	}
	if c.GlobalMaxRunningJobs > 500 {
		return 500
	}
	return c.GlobalMaxRunningJobs
}

func (c DiagnosisConfig) GetGlobalMaxQueuedJobs() int {
	if c.GlobalMaxQueuedJobs <= 0 {
		return 150
	}
	if c.GlobalMaxQueuedJobs > 2000 {
		return 2000
	}
	return c.GlobalMaxQueuedJobs
}

func (c DiagnosisConfig) GetOwnerMaxActiveJobs() int {
	if c.OwnerMaxActiveJobs <= 0 {
		return 64
	}
	if c.OwnerMaxActiveJobs > 500 {
		return 500
	}
	return c.OwnerMaxActiveJobs
}

func (c DiagnosisConfig) GetBuiltinMaxConcurrency() int {
	if c.BuiltinMaxConcurrency <= 0 {
		return 16
	}
	if c.BuiltinMaxConcurrency > 128 {
		return 128
	}
	return c.BuiltinMaxConcurrency
}

func (c DiagnosisConfig) GetModelProxyMaxQueue() int {
	if c.ModelProxyMaxQueue <= 0 {
		return 512
	}
	if c.ModelProxyMaxQueue < 32 {
		return 32
	}
	if c.ModelProxyMaxQueue > 4096 {
		return 4096
	}
	return c.ModelProxyMaxQueue
}

func (c DiagnosisConfig) GetThrottleWaitTimeout() time.Duration {
	if c.ThrottleWaitTimeoutSec <= 0 {
		return 1800 * time.Second
	}
	return time.Duration(c.ThrottleWaitTimeoutSec) * time.Second
}

// AgentMCPServer defines a managed MCP server injected into an agent's task workspace.
type AgentMCPServer struct {
	Name      string            `json:"name"`
	Transport string            `json:"transport,omitempty"` // "stdio" (default), "http", "sse"
	Command   string            `json:"command,omitempty"`
	Args      []string          `json:"args,omitempty"`
	URL       string            `json:"url,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Headers   map[string]string `json:"headers,omitempty"`
	Disabled  bool              `json:"disabled,omitempty"`
}

type DiagnosisAgent struct {
	SkillIDs            []string           `json:"skill_ids,omitempty"`
	ID                  string             `json:"id"`
	Name                string             `json:"name"`
	Instructions        string             `json:"instructions"`
	ReportTemplate      string             `json:"report_template,omitempty"`
	Knowledge           string             `json:"knowledge,omitempty"`
	Executor            string             `json:"executor"` // builtin or remote
	RuntimeIDs          []string           `json:"runtime_ids,omitempty"`
	ExecutorID          string             `json:"executor_id,omitempty"`
	ModelGroup          string             `json:"model_group,omitempty"`
	ModelIDs            []string           `json:"model_ids,omitempty"`
	RuntimeGroup        string             `json:"runtime_group,omitempty"`
	MaxConcurrentRuns   int                `json:"max_concurrent_runs,omitempty"`
	ReActPolicy         *ReActEnginePolicy `json:"react_policy,omitempty"`
	Visibility          string             `json:"visibility,omitempty"` // "", "workspace", "private", "restricted"
	AllowedUsers        []string           `json:"allowed_users,omitempty"`
	Owner               string             `json:"owner,omitempty"`
	A2APolicy           string             `json:"a2a_policy,omitempty"`            // "", "any_agent", "squad_leaders", "specific_agents", "disabled"
	AllowedCallerAgents []string           `json:"allowed_caller_agents,omitempty"` // explicit caller agent IDs when a2a_policy == "specific_agents"
	MCPServers          []AgentMCPServer   `json:"mcp_servers,omitempty"`           // per-agent managed MCP server configs
}

type ComponentFileAccess struct {
	Mode    string   `json:"mode"`              // "legacy" or "custom"
	Include []string `json:"include"`           // relative glob patterns; if mode == "custom" and empty, denies all
	Exclude []string `json:"exclude,omitempty"` // relative glob patterns; exclusion takes priority
}

type DiagnosisBinding struct {
	Component       string               `json:"component"`
	AgentID         string               `json:"agent_id"`
	FallbackAgentID string               `json:"fallback_agent_id,omitempty"`
	FileAccess      *ComponentFileAccess `json:"file_access,omitempty"`
	LogKBBundleIDs  []string             `json:"logkb_bundle_ids,omitempty"`
	SkillIDs        []string             `json:"skill_ids,omitempty"`
}

type SquadMemoryEntry struct {
	Version       int    `json:"version,omitempty"`
	SourceEpoch   int    `json:"source_epoch,omitempty"`
	Status        string `json:"status,omitempty"`
	InvalidReason string `json:"invalid_reason,omitempty"`
	Truncated     bool   `json:"truncated,omitempty"`
	OriginalBytes int    `json:"original_bytes,omitempty"`
	SourceHash    string `json:"source_hash,omitempty"`
	IssueID       string `json:"issue_id"`
	Revision      int    `json:"revision"`
	Content       string `json:"content"`
}

type DiagnosisJob struct {
	WorkContinuations          int                               `json:"work_continuations,omitempty"`
	EnableLogKBPreTriage       bool                              `json:"enable_logkb_pre_triage,omitempty"`
	LogKBPreTriage             []LogKBScopeCandidate             `json:"logkb_pre_triage,omitempty"`
	ReportHierarchy            *SquadReportHierarchy             `json:"report_hierarchy,omitempty"`
	InferenceBudget            *InferenceBudgetState             `json:"inference_budget,omitempty"`
	SquadMemory                []SquadMemoryEntry                `json:"squad_memory,omitempty"`
	LogAnalyses                []LogAnalysisRecord               `json:"log_analyses,omitempty"`
	Acceptance                 *SquadAcceptance                  `json:"acceptance,omitempty"`
	Kind                       string                            `json:"kind,omitempty"`
	ExecutionMode              string                            `json:"execution_mode,omitempty"`
	DirectAgentID              string                            `json:"direct_agent_id,omitempty"`
	DirectComponent            string                            `json:"direct_component,omitempty"`
	EscalatedFromJobID         string                            `json:"escalated_from_job_id,omitempty"`
	Squad                      *AgentSquad                       `json:"squad,omitempty"`
	TaskDescription            string                            `json:"task_description,omitempty"`
	CanManage                  bool                              `json:"can_manage"`
	ID                         string                            `json:"id"`
	Owner                      string                            `json:"owner"`
	ArchiveID                  string                            `json:"archive_id"`
	ArchiveTag                 string                            `json:"archive_tag,omitempty"`
	ArchiveTags                []string                          `json:"archive_tags,omitempty"`
	ArchiveName                string                            `json:"archive_name,omitempty"`
	ArchiveRemark              string                            `json:"archive_remark,omitempty"`
	Symptom                    string                            `json:"symptom"`
	Config                     DiagnosisConfig                   `json:"config"`
	SkillLocks                 map[string]SkillLockEntry         `json:"skill_locks,omitempty"`
	ExtraSkillIDs              []string                          `json:"extra_skill_ids,omitempty"`
	Revision                   int                               `json:"revision"`
	LastFencingEpoch           uint64                            `json:"last_fencing_epoch,omitempty"`
	Priority                   int                               `json:"priority"`
	WindowStart                string                            `json:"window_start,omitempty"`
	WindowEnd                  string                            `json:"window_end,omitempty"`
	CreatedAt                  time.Time                         `json:"created_at"`
	StartedAt                  time.Time                         `json:"started_at,omitempty"`
	UpdatedAt                  time.Time                         `json:"updated_at"`
	DurationMs                 int64                             `json:"duration_ms,omitempty"`
	TimingBreakdown            *JobTimingBreakdown               `json:"timing_breakdown,omitempty"`
	Issues                     []DiagnosisIssue                  `json:"issues"`
	Runs                       []DiagnosisRun                    `json:"runs"`
	Evidence                   []DiagnosisEvidence               `json:"evidence"`
	Events                     []WorkflowDiagnosisEvent          `json:"events"`
	Problems                   []DiagnosisProblem                `json:"problems,omitempty"`
	Messages                   []DiagnosisMessage                `json:"messages,omitempty"`
	CoverageRecords            []AnalysisCoverageRecord          `json:"coverage_records,omitempty"`
	Blackboard                 IncidentBlackboard                `json:"blackboard"`
	HumanGuidance              []DiagnosisHumanGuidance          `json:"human_guidance,omitempty"`
	SquadDirectives            []SquadLeaderDirective            `json:"squad_directives,omitempty"`
	AdditionalEvidenceRequests []AdditionalEvidenceRequest       `json:"additional_evidence_requests,omitempty"`
	ToolBudgets                map[string]*ToolBudgetRecord      `json:"tool_budgets,omitempty"`
	Materializations           map[string]*MaterializationRecord `json:"materializations,omitempty"`
	Artifacts                  []AnalysisArtifact                `json:"artifacts,omitempty"`
	SoloTurns                  []SoloTurn                        `json:"solo_turns,omitempty"`
	SoloSessionGen             int                               `json:"solo_session_gen,omitempty"`
	AutopilotID                string                            `json:"autopilot_id,omitempty"`
	AutopilotRunID             string                            `json:"autopilot_run_id,omitempty"`
	TriggerSource              string                            `json:"trigger_source,omitempty"`
	TriggerActor               string                            `json:"trigger_actor,omitempty"`
	IdempotencyKey             string                            `json:"idempotency_key,omitempty"`
	CallbackURL                string                            `json:"callback_url,omitempty"`
	CallbackSecret             string                            `json:"callback_secret,omitempty"`
	ExternalChannel            string                            `json:"external_channel,omitempty"`
	ExternalGroupID            string                            `json:"external_group_id,omitempty"`
	ExternalThreadID           string                            `json:"external_thread_id,omitempty"`
	ExternalMessageID          string                            `json:"external_message_id,omitempty"`
}

// SoloTurn records one conversational turn of a standalone single-expert task.
type SoloTurn struct {
	Turn         int       `json:"turn"`
	SessionGen   int       `json:"session_gen,omitempty"`
	IssueID      string    `json:"issue_id"`
	RunID        string    `json:"run_id,omitempty"`
	Author       string    `json:"author,omitempty"`
	Prompt       string    `json:"prompt"`
	Summary      string    `json:"summary,omitempty"`
	Report       string    `json:"report,omitempty"`
	Status       string    `json:"status"` // queued, running, done, failed, cancelled
	Error        string    `json:"error,omitempty"`
	SessionReset bool      `json:"session_reset,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
	CompletedAt  time.Time `json:"completed_at,omitempty"`
}

func (j *DiagnosisJob) EffectiveWorkflowType() string {
	if j == nil {
		return "generic"
	}
	if j.Kind == "solo" {
		return "generic"
	}
	if j.Kind != "squad" {
		return "diagnostic"
	}
	if j.Squad != nil {
		return j.Squad.EffectiveWorkflowType()
	}
	return "generic"
}

func (j *DiagnosisJob) EffectiveExecutionMode() string {
	if j != nil && (j.Kind == "solo" || j.ExecutionMode == "direct") {
		return "direct"
	}
	return "orchestrated"
}

// IsSolo reports whether this job is a standalone single-expert AI task
// (including legacy direct-dispatch squad jobs for backward compatibility).
func (j *DiagnosisJob) IsSolo() bool {
	return j != nil && (j.Kind == "solo" || (j.Kind == "squad" && j.ExecutionMode == "direct"))
}

// ComputeDurationMs 计算任务执行累计耗时（毫秒）；执行中任务根据当前时间计算，已完成任务根据完成时间计算。
func (j *DiagnosisJob) ComputeDurationMs() int64 {
	if j == nil || j.CreatedAt.IsZero() {
		return 0
	}
	end := j.UpdatedAt
	isRunning := false
	if len(j.Issues) > 0 {
		st := j.Issues[0].Status
		if st == "in_progress" || st == "running" || st == "todo" {
			isRunning = true
		}
	}
	if isRunning || end.IsZero() {
		end = time.Now().UTC()
	}
	if !end.After(j.CreatedAt) {
		return 0
	}
	return end.Sub(j.CreatedAt).Milliseconds()
}

// ComputeTimingBreakdown aggregates the 5-segment timing breakdown (queue, prep,
// inference, tool, retry) across all runs of the job.
func (j *DiagnosisJob) ComputeTimingBreakdown() *JobTimingBreakdown {
	if j == nil {
		return nil
	}
	tb := &JobTimingBreakdown{
		TotalDurationMs: j.ComputeDurationMs(),
	}
	if !j.CreatedAt.IsZero() && !j.StartedAt.IsZero() && j.StartedAt.After(j.CreatedAt) {
		tb.AdmissionQueueMs = j.StartedAt.Sub(j.CreatedAt).Milliseconds()
	}
	for _, run := range j.Runs {
		tb.RunCount++
		if run.Status == "failed" || run.Status == "timed_out" || run.Status == "error" {
			tb.FailedRunCount++
		}
		stageQueue := run.QueueWaitMs
		if stageQueue <= 0 && run.Timing != nil && run.Timing.QueueWaitMs > 0 {
			stageQueue = run.Timing.QueueWaitMs
		}
		if stageQueue > 0 {
			tb.StageQueueWaitMs += stageQueue
		}
		if run.Timing != nil {
			tb.TimingReportedRuns++
			if run.Timing.PrepMs > 0 {
				tb.PrepMs += run.Timing.PrepMs
			}
			if run.Timing.InferenceMs > 0 {
				tb.InferenceMs += run.Timing.InferenceMs
			}
			if run.Timing.ToolMs > 0 {
				tb.ToolMs += run.Timing.ToolMs
			}
			if run.Timing.RetryOverheadMs > 0 {
				tb.RetryOverheadMs += run.Timing.RetryOverheadMs
			}
			if run.Timing.InferenceCalls > 0 {
				tb.InferenceCalls += run.Timing.InferenceCalls
			}
			if run.Timing.ToolCalls > 0 {
				tb.ToolCalls += run.Timing.ToolCalls
			}
		} else {
			tb.TimingMissingRuns++
		}
	}
	if tb.TimingMissingRuns > 0 {
		tb.InferenceCallsScope = "reported_runs_only"
	} else if tb.RunCount > 0 {
		tb.InferenceCallsScope = "all_runs"
	}
	tb.QueueWaitMs = tb.AdmissionQueueMs + tb.StageQueueWaitMs

	var maxVal int64
	for _, p := range []struct {
		name string
		ms   int64
	}{
		{"queue", tb.QueueWaitMs},
		{"prep", tb.PrepMs},
		{"inference", tb.InferenceMs},
		{"tool", tb.ToolMs},
		{"retry", tb.RetryOverheadMs},
	} {
		if p.ms > maxVal {
			maxVal = p.ms
			tb.DominantPhase = p.name
		}
	}
	return tb
}

func (j *DiagnosisJob) EffectiveDiagnosticConfig() SquadDiagnosticConfig {
	if j == nil || j.Squad == nil {
		return DefaultSquadDiagnosticConfig()
	}
	return j.Squad.EffectiveDiagnosticConfig()
}

// DiagnosisMessage is a platform-authored request/reply/challenge, never a model-supplied
// identity or an instruction granting additional access. ThreadID is a verification issue.
type DiagnosisMessage struct {
	Author          string    `json:"author,omitempty"`
	Sequence        int       `json:"sequence"`
	ThreadID        string    `json:"thread_id"`
	Kind            string    `json:"kind"` // request, reply, challenge, unavailable
	FromIssueID     string    `json:"from_issue_id"`
	ToIssueID       string    `json:"to_issue_id"`
	AgentID         string    `json:"agent_id,omitempty"`
	Body            string    `json:"body"`
	Verdict         string    `json:"verdict,omitempty"`
	EvidenceIDs     []string  `json:"evidence_ids,omitempty"`
	Round           int       `json:"round,omitempty"`
	ParentMessageID int       `json:"parent_message_id,omitempty"`
	Status          string    `json:"status,omitempty"` // pending, agreed, diverged
	At              time.Time `json:"at"`
}

type DiagnosisProblem struct {
	ID       string    `json:"id"`
	IssueID  string    `json:"issue_id"`
	AgentID  string    `json:"agent_id,omitempty"`
	Code     string    `json:"code"`
	Severity string    `json:"severity"`
	Message  string    `json:"message"`
	At       time.Time `json:"at"`
}

type DiagnosisToolReceipt struct {
	ResultRef string `json:"result_ref,omitempty"`
	RunID     string `json:"run_id"`
	Tool      string `json:"tool"`
	Request   string `json:"request"`
	Result    string `json:"result"`
	Error     string `json:"error,omitempty"`
	Truncated bool   `json:"truncated,omitempty"`
}

// DiagnosisRecovery is platform state; model memory cannot replace it.
type DiagnosisRecovery struct {
	Version    int       `json:"version"`
	Generation int       `json:"generation"`
	State      string    `json:"state"`
	Action     string    `json:"action"`
	RunID      string    `json:"run_id"`
	StartedAt  time.Time `json:"started_at"`
	UpdatedAt  time.Time `json:"updated_at"`
	LastError  string    `json:"last_error,omitempty"`
}

type DiagnosisIssue struct {
	MemoryEpoch          int                     `json:"memory_epoch,omitempty"`
	MemoryRecords        []DiagnosisMemoryRecord `json:"memory_records,omitempty"`
	UnverifiedOperations int                     `json:"unverified_operations,omitempty"`
	Recovery             *DiagnosisRecovery      `json:"recovery,omitempty"`
	ContextCompactions   int                     `json:"context_compactions,omitempty"`
	ContextRecoveries    int                     `json:"context_recoveries,omitempty"`
	LastRecoveryRun      string                  `json:"last_recovery_run,omitempty"`
	LastRecoveryRevision int                     `json:"last_recovery_revision,omitempty"`
	LastRecoveryPhase    string                  `json:"last_recovery_phase,omitempty"`

	ToolReceipts         []DiagnosisToolReceipt `json:"tool_receipts,omitempty"`
	ID                   string                 `json:"id"`
	ParentID             string                 `json:"parent_id,omitempty"`
	Kind                 string                 `json:"kind"` // root, component, verification, synthesis
	Title                string                 `json:"title"`
	Question             string                 `json:"question,omitempty"`
	Component            string                 `json:"component,omitempty"`
	WindowStart          string                 `json:"window_start,omitempty"`
	WindowEnd            string                 `json:"window_end,omitempty"`
	AgentID              string                 `json:"agent_id"`
	ArtifactIssueIDs     []string               `json:"artifact_issue_ids,omitempty"`
	Dependencies         []string               `json:"dependencies,omitempty"`
	SourceIssueID        string                 `json:"source_issue_id,omitempty"`
	TargetIssueID        string                 `json:"target_issue_id,omitempty"`
	RequestedEvidenceIDs []string               `json:"requested_evidence_ids,omitempty"`
	Status               string                 `json:"status"` // todo, in_progress, blocked, in_review, done, failed, cancelled
	Phase                string                 `json:"phase"`
	Error                string                 `json:"error,omitempty"`
	Attempts             int                    `json:"attempts"`
	MemoryRevision       int                    `json:"memory_revision"`
	Memory               string                 `json:"memory,omitempty"`
	Result               *DiagnosisFinding      `json:"result,omitempty"`
	StartedAt            time.Time              `json:"started_at,omitempty"`
	QueuedAt             time.Time              `json:"queued_at,omitempty"`
	ThrottleStartedAt    time.Time              `json:"throttle_started_at,omitempty"`
	LastSessionID        string                 `json:"last_session_id,omitempty"`
	LastRuntimeID        string                 `json:"last_runtime_id,omitempty"`
	RoutingTried         []string               `json:"routing_tried,omitempty"`
	Unverified           bool                   `json:"unverified,omitempty"`
	RequestKey           string                 `json:"request_key,omitempty"`
	RequestHash          string                 `json:"request_hash,omitempty"`
	RequestAliases       []string               `json:"request_aliases,omitempty"`
	InjectedBy           string                 `json:"injected_by,omitempty"`
	SoloTurn             int                    `json:"solo_turn,omitempty"`
	SoloSessionGen       int                    `json:"solo_session_gen,omitempty"`
	TriageOutput         string                 `json:"triage_output,omitempty"`
	TriagePrompt         string                 `json:"triage_prompt,omitempty"`
	TriageSystem         string                 `json:"triage_system,omitempty"`
}

type DiagnosisRun struct {
	SourceReportHashes  map[string]string   `json:"source_report_hashes,omitempty"`
	ID                  string              `json:"id"`
	IssueID             string              `json:"issue_id"`
	RuntimeID           string              `json:"runtime_id"`
	Status              string              `json:"status"`
	StartedAt           time.Time           `json:"started_at"`
	LeaseUntil          time.Time           `json:"lease_until"`
	Deadline            time.Time           `json:"deadline"`
	CompletedAt         time.Time           `json:"completed_at,omitempty"`
	ResultHash          string              `json:"result_hash,omitempty"`
	Output              string              `json:"output,omitempty"`
	Usage               DiagnosisUsage      `json:"usage"`
	MessageSequence     int                 `json:"message_sequence,omitempty"`
	ExecutionInstanceID string              `json:"execution_instance_id,omitempty"`
	CleanupStatus       string              `json:"cleanup_status,omitempty"` // pending, cleaning, cleaned, cleanup_failed
	CleanupError        string              `json:"cleanup_error,omitempty"`
	CleanedAt           time.Time           `json:"cleaned_at,omitempty"`
	ResolvedModelID     string              `json:"resolved_model_id,omitempty"`
	ResolvedModelName   string              `json:"resolved_model_name,omitempty"`
	ExecutorSessionID   string              `json:"executor_session_id,omitempty"`
	ExecutorKind        string              `json:"executor_kind,omitempty"`
	QueueWaitMs         int64               `json:"queue_wait_ms,omitempty"`
	Timing              *RunTimingBreakdown `json:"timing,omitempty"`
	FencingEpoch        uint64              `json:"fencing_epoch,omitempty"`
}

// RunTimingBreakdown records end-to-end phase timings for a single run execution.
type RunTimingBreakdown struct {
	QueueWaitMs     int64 `json:"queue_wait_ms,omitempty"`
	PrepMs          int64 `json:"prep_ms,omitempty"`
	SkillMs         int64 `json:"skill_ms,omitempty"`
	MCPMs           int64 `json:"mcp_ms,omitempty"`
	EnvCheckMs      int64 `json:"env_check_ms,omitempty"`
	MaterializeMs   int64 `json:"materialize_ms,omitempty"`
	SessionMs       int64 `json:"session_ms,omitempty"`
	InferenceMs     int64 `json:"inference_ms,omitempty"`
	FirstChunkMs    int64 `json:"first_chunk_ms,omitempty"`
	InferenceCalls  int   `json:"inference_calls,omitempty"`
	ToolMs          int64 `json:"tool_ms,omitempty"`
	ToolCalls       int   `json:"tool_calls,omitempty"`
	RetryOverheadMs int64 `json:"retry_overhead_ms,omitempty"`
}

// JobTimingBreakdown aggregates the 5-segment timing breakdown across a job's runs.
// Note: InferenceCalls sums run.Timing.InferenceCalls only across runs that reported timing
// (see TimingReportedRuns/TimingMissingRuns and InferenceCallsScope), which may be lower than
// the job-level inference_budget.calls counter when older agent-cli runtimes omit timing.
type JobTimingBreakdown struct {
	TotalDurationMs     int64  `json:"total_duration_ms"`
	AdmissionQueueMs    int64  `json:"admission_queue_ms,omitempty"`
	StageQueueWaitMs    int64  `json:"stage_queue_wait_ms,omitempty"`
	QueueWaitMs         int64  `json:"queue_wait_ms,omitempty"`
	PrepMs              int64  `json:"prep_ms,omitempty"`
	InferenceMs         int64  `json:"inference_ms,omitempty"`
	ToolMs              int64  `json:"tool_ms,omitempty"`
	RetryOverheadMs     int64  `json:"retry_overhead_ms,omitempty"`
	RunCount            int    `json:"run_count"`
	FailedRunCount      int    `json:"failed_run_count,omitempty"`
	TimingReportedRuns  int    `json:"timing_reported_runs,omitempty"`
	TimingMissingRuns   int    `json:"timing_missing_runs,omitempty"`
	InferenceCalls      int    `json:"inference_calls,omitempty"`
	InferenceCallsScope string `json:"inference_calls_scope,omitempty"` // "all_runs" | "reported_runs_only"
	ToolCalls           int    `json:"tool_calls,omitempty"`
	DominantPhase       string `json:"dominant_phase,omitempty"`
}

type DiagnosisUsage struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// TimeWindowInference represents the structured result of an inferred time window.
type TimeWindowInference struct {
	StartTime  string `json:"start_time"`
	EndTime    string `json:"end_time"`
	Reason     string `json:"reason,omitempty"`
	Source     string `json:"source,omitempty"` // "regex_standard", "regex_chinese", "model"
	IsSinglePt bool   `json:"is_single_point,omitempty"`
}

// DiagnosisBlockingQuestion represents an interactive structured question
// raised by an agent when pausing a task for human clarification.
type DiagnosisBlockingQuestion struct {
	ID          string   `json:"id"`
	Prompt      string   `json:"prompt"`
	Options     []string `json:"options,omitempty"`
	AllowCustom bool     `json:"allow_custom,omitempty"`
	MultiSelect bool     `json:"multi_select,omitempty"`
}

// Findings distinguish observations from hypotheses; evidence location validation
// does not assert that an inference is semantically correct.
type DiagnosisFinding struct {
	MemoryRecords      []DiagnosisMemoryRecord     `json:"memory_records,omitempty"`
	MemoryReferences   []DiagnosisMemoryReference  `json:"memory_references,omitempty"`
	BlockingReason     string                      `json:"blocking_reason,omitempty"`
	BlockingResource   string                      `json:"blocking_resource,omitempty"`
	BlockingQuestions  []DiagnosisBlockingQuestion `json:"blocking_questions,omitempty"`
	InferredTimeWindow *TimeWindowInference        `json:"inferred_time_window,omitempty"`
	AcceptanceCriteria []SquadAcceptanceCriterion  `json:"acceptance_criteria,omitempty"`
	AcceptanceChecks   []SquadAcceptanceCheck      `json:"acceptance_checks,omitempty"`
	WorkflowAction     string                      `json:"workflow_action,omitempty"`
	CancelIssueIDs     []string                    `json:"cancel_issue_ids,omitempty"`
	Assignments        []SquadAssignment           `json:"assignments,omitempty"`
	Summary            string                      `json:"summary"`
	Verdict            string                      `json:"verdict"` // supported, refuted, partial, insufficient
	Observations       []DiagnosisClaim            `json:"observations"`
	Hypotheses         []DiagnosisClaim            `json:"hypotheses"`
	Unknowns           []string                    `json:"unknowns"`
	RootCauseComponent string                      `json:"root_cause_component,omitempty"`
	Report             string                      `json:"report,omitempty"`
	Memory             string                      `json:"memory"`
	RegisterEvidences  []LocalEvidenceRegisterItem `json:"register_evidences,omitempty"`
	Followups          []DiagnosisFollowup         `json:"followups,omitempty"`
	SuggestedActions   []SuggestedAction           `json:"suggested_actions,omitempty"`
	CausalLinks        []DiagnosisCausalLink       `json:"causal_links,omitempty"`
	SchedulingProblems []DiagnosisProblem          `json:"scheduling_problems,omitempty"`
	OutputFiles        []TaskOutputFileSpec        `json:"output_files,omitempty"`
}

// TaskOutputFileSpec declares a generated file artifact to bind and upload with a task result.
type TaskOutputFileSpec struct {
	Filename        string `json:"filename"`
	FileType        string `json:"file_type,omitempty"`
	Description     string `json:"description,omitempty"`
	Content         string `json:"content,omitempty"`
	ContentEncoding string `json:"content_encoding,omitempty"` // utf-8 (default) or base64
	SourcePath      string `json:"source_path,omitempty"`      // optional relative path under outputs/ or workspace/
	ArtifactID      string `json:"artifact_id,omitempty"`      // populated after upload
}

type DiagnosisCausalLink struct {
	From        string   `json:"from"`
	To          string   `json:"to"`
	Explanation string   `json:"explanation"`
	EvidenceIDs []string `json:"evidence_ids"`
}

type DiagnosisClaim struct {
	Statement          string   `json:"statement"`
	EvidenceIDs        []string `json:"evidence_ids"`
	CounterEvidenceIDs []string `json:"counter_evidence_ids,omitempty"`
}

type DiagnosisFollowup struct {
	RequestID       string   `json:"request_id,omitempty"`
	TargetIssueID   string   `json:"target_issue_id"`
	TargetComponent string   `json:"target_component,omitempty"`
	Question        string   `json:"question"`
	EvidenceIDs     []string `json:"evidence_ids,omitempty"`
}

type DiagnosisEvidence struct {
	ID          string    `json:"id"`
	IssueID     string    `json:"issue_id"`
	File        string    `json:"file"`
	LineStart   int64     `json:"line_start"`
	LineEnd     int64     `json:"line_end"`
	Content     string    `json:"content"`
	SHA256      string    `json:"sha256"`
	FileVersion string    `json:"file_version,omitempty"`
	Verified    bool      `json:"verified,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

type WorkflowDiagnosisEvent struct {
	Sequence int       `json:"sequence"`
	IssueID  string    `json:"issue_id"`
	Type     string    `json:"type"`
	Message  string    `json:"message"`
	At       time.Time `json:"at"`
}

// Runtime secrets are never serialized in administrator responses.
type DiagnosisRuntime struct {
	AutoUpgrade         bool           `json:"auto_upgrade,omitempty"`
	LatestClientVersion string         `json:"latest_client_version,omitempty"`
	UpgradeAvailable    bool           `json:"upgrade_available,omitempty"`
	Upgrade             *ClientUpgrade `json:"upgrade,omitempty"`

	ModelProxy          bool                                  `json:"model_proxy,omitempty"`
	RemoteConfigPolicy  string                                `json:"remote_config_policy,omitempty"`
	ID                  string                                `json:"id"`
	Name                string                                `json:"name"`
	Group               string                                `json:"group,omitempty"`
	Groups              []string                              `json:"groups,omitempty"`
	Tags                []string                              `json:"tags,omitempty"`
	Approved            bool                                  `json:"approved"`
	Online              bool                                  `json:"online"`
	TokenHash           string                                `json:"-"`
	ApprovedToken       string                                `json:"-"`
	RegistrationKeyHash string                                `json:"-"`
	LastSeen            time.Time                             `json:"last_seen"`
	Platform            string                                `json:"platform,omitempty"`
	ClientVersion       string                                `json:"client_version,omitempty"`
	Agents              []DiagnosisCapability                 `json:"agents,omitempty"`
	HostCapability      *HostExecutionCapability              `json:"host_capability,omitempty"`
	Storage             *DiagnosisRuntimeStorage              `json:"storage,omitempty"`
	CleanRequest        *RuntimeCleanRequest                  `json:"clean_request,omitempty"`
	CleanResult         *RuntimeCleanResult                   `json:"clean_result,omitempty"`
	ConfigUpdateRequest *RuntimeConfigUpdateRequest           `json:"config_update_request,omitempty"`
	ConfigUpdateResult  *RuntimeConfigUpdateResult            `json:"config_update_result,omitempty"`
	ExecutorTestResults map[string]*RuntimeExecutorTestResult `json:"executor_test_results,omitempty"`
	LocalSkills         []DiscoveredRuntimeSkill              `json:"local_skills,omitempty"`
	SkillSyncRequest    *RuntimeSkillSyncRequest              `json:"skill_sync_request,omitempty"`
	SkillSyncResult     *RuntimeSkillSyncResult               `json:"skill_sync_result,omitempty"`
}

// DiagnosisRuntimeStorage reports the host filesystem capacity and client task disk usage.
type DiagnosisRuntimeStorage struct {
	DiskTotalBytes  int64                `json:"disk_total_bytes"`
	DiskUsedBytes   int64                `json:"disk_used_bytes"`
	DiskFreeBytes   int64                `json:"disk_free_bytes"`
	DiskUsedPercent float64              `json:"disk_used_percent"`
	DiskMountPoint  string               `json:"disk_mount_point,omitempty"`
	TaskBytes       int64                `json:"task_bytes"`
	TaskCount       int                  `json:"task_count"`
	TaskFiles       int                  `json:"task_files"`
	OtherStateBytes int64                `json:"other_state_bytes,omitempty"`
	Tasks           []TaskStorageSummary `json:"tasks,omitempty"`
	UpdatedAt       time.Time            `json:"updated_at"`
}

// TaskStorageSummary describes storage consumption of an individual task workspace instance.
type TaskStorageSummary struct {
	JobKey     string    `json:"job_key"`
	IssueKey   string    `json:"issue_key"`
	InstanceID string    `json:"instance_id"`
	Path       string    `json:"path,omitempty"`
	SizeBytes  int64     `json:"size_bytes"`
	Bytes      int64     `json:"bytes,omitempty"`
	FileCount  int       `json:"file_count"`
	ModTime    time.Time `json:"mod_time"`
	IsActive   bool      `json:"is_active"`
	Residual   bool      `json:"residual,omitempty"`
}

// RuntimeCleanRequest encapsulates an admin request to clean task workspaces on a runtime node.
type RuntimeCleanRequest struct {
	RequestID string    `json:"request_id"`
	JobKey    string    `json:"job_key,omitempty"`
	OlderThan string    `json:"older_than,omitempty"`
	DryRun    bool      `json:"dry_run,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// RuntimeCleanResult reports the outcome of a completed clean request.
type RuntimeCleanResult struct {
	RequestID          string                   `json:"request_id"`
	RemovedCount       int                      `json:"removed_count"`
	BytesFreed         int64                    `json:"bytes_freed"`
	SkippedActiveCount int                      `json:"skipped_active_count"`
	DryRun             bool                     `json:"dry_run,omitempty"`
	CleanedAt          time.Time                `json:"cleaned_at"`
	Storage            *DiagnosisRuntimeStorage `json:"storage,omitempty"`
}

// HasGroup 检查当前执行环境是否属于指定分组（不区分大小写与首尾空格）
func (r DiagnosisRuntime) HasGroup(targetGroup string) bool {
	target := strings.TrimSpace(targetGroup)
	if target == "" {
		return false
	}
	for _, g := range r.AllGroups() {
		if strings.EqualFold(g, target) {
			return true
		}
	}
	return false
}

// AllGroups 返回当前执行环境所属的去重分组列表（已去除首尾空格）
func (r DiagnosisRuntime) AllGroups() []string {
	seen := make(map[string]bool)
	var list []string
	add := func(g string) {
		trimmed := strings.TrimSpace(g)
		if trimmed != "" && !seen[strings.ToLower(trimmed)] {
			seen[strings.ToLower(trimmed)] = true
			list = append(list, trimmed)
		}
	}
	for _, g := range r.Groups {
		add(g)
	}
	if r.Group != "" {
		add(r.Group)
	}
	return list
}

// ExecutorDeclaredCapabilities declares optional runtime capabilities reported by a command executor.
type ExecutorDeclaredCapabilities struct {
	SupportsHostShell *bool `json:"supports_host_shell,omitempty"`
	SupportsMCP       *bool `json:"supports_mcp,omitempty"`
	SupportsStream    *bool `json:"supports_stream,omitempty"`
	ContextWindow     int   `json:"context_window,omitempty"`
}

type DiagnosisCapability struct {
	ContextSupport         *DiagnosisContextSupport      `json:"context_support,omitempty"`
	ContextProtocolVersion int                           `json:"context_protocol_version,omitempty"`
	APIStream              bool                          `json:"api_stream,omitempty"`
	APIForward             bool                          `json:"api_forward,omitempty"`
	ID                     string                        `json:"id"`
	Name                   string                        `json:"name"`
	Kind                   string                        `json:"kind"`
	Available              bool                          `json:"available"`
	Version                string                        `json:"version,omitempty"`
	HealthError            string                        `json:"health_error,omitempty"`
	DeclaredCapabilities   *ExecutorDeclaredCapabilities `json:"declared_capabilities,omitempty"`
	Config                 *ExecutorConfigSnapshot       `json:"config,omitempty"`
}

// ExecutorEnvEntry represents a single environment variable entry with optional secret redaction.
type ExecutorEnvEntry struct {
	Key      string `json:"key"`
	Value    string `json:"value,omitempty"`
	Redacted bool   `json:"redacted,omitempty"`
}

// ExecutorModelSnapshot exposes non-secret model binding fields for an executor.
type ExecutorModelSnapshot struct {
	Provider  string `json:"provider,omitempty"`
	BaseURL   string `json:"base_url,omitempty"`
	Model     string `json:"model,omitempty"`
	MaxTokens int    `json:"max_tokens,omitempty"`
	HasAPIKey bool   `json:"has_api_key,omitempty"`
}

// ExecutorConfigSnapshot captures a sanitized, read-only view of an executor's active configuration.
type ExecutorConfigSnapshot struct {
	Command                 string                        `json:"command,omitempty"`
	Preset                  string                        `json:"preset,omitempty"`
	Protocol                string                        `json:"protocol,omitempty"`
	SandboxMode             string                        `json:"sandbox_mode,omitempty"`
	InputMode               string                        `json:"input_mode,omitempty"`
	OutputFormat            string                        `json:"output_format,omitempty"`
	ResultField             string                        `json:"result_field,omitempty"`
	DeltaField              string                        `json:"delta_field,omitempty"`
	UsageInputField         string                        `json:"usage_input_field,omitempty"`
	UsageOutputField        string                        `json:"usage_output_field,omitempty"`
	UsageCacheReadField     string                        `json:"usage_cache_read_field,omitempty"`
	CostField               string                        `json:"cost_field,omitempty"`
	TraceFormat             string                        `json:"trace_format,omitempty"`
	TraceTypeField          string                        `json:"trace_type_field,omitempty"`
	TraceToolField          string                        `json:"trace_tool_field,omitempty"`
	TraceTextField          string                        `json:"trace_text_field,omitempty"`
	SessionMode             string                        `json:"session_mode,omitempty"`
	SessionIDField          string                        `json:"session_id_field,omitempty"`
	MCPMode                 string                        `json:"mcp_mode,omitempty"`
	Args                    []string                      `json:"args,omitempty"`
	ResumeArgs              []string                      `json:"resume_args,omitempty"`
	StatelessArgs           []string                      `json:"stateless_args,omitempty"`
	ModelArgs               []string                      `json:"model_args,omitempty"`
	MCPArgs                 []string                      `json:"mcp_args,omitempty"`
	SystemArgs              []string                      `json:"system_args,omitempty"`
	LiveTraceArgs           []string                      `json:"live_trace_args,omitempty"`
	QuietArgs               []string                      `json:"quiet_args,omitempty"`
	CleanupArgs             []string                      `json:"cleanup_args,omitempty"`
	CleanupIgnorePatterns   []string                      `json:"cleanup_ignore_patterns,omitempty"`
	VersionArgs             []string                      `json:"version_args,omitempty"`
	MinVersion              string                        `json:"min_version,omitempty"`
	HealthArgs              []string                      `json:"health_args,omitempty"`
	Capabilities            *ExecutorDeclaredCapabilities `json:"capabilities,omitempty"`
	SkillDirs               []string                      `json:"skill_dirs,omitempty"`
	FatalErrorPatterns      []string                      `json:"fatal_error_patterns,omitempty"`
	ContextExceededPatterns []string                      `json:"context_exceeded_patterns,omitempty"`
	Env                     []ExecutorEnvEntry            `json:"env,omitempty"`
	Model                   *ExecutorModelSnapshot        `json:"model,omitempty"`
	APIKeyEnv               string                        `json:"api_key_env,omitempty"`
	ForwardOnly             bool                          `json:"forward_only,omitempty"`
	DisableLiveTrace        bool                          `json:"disable_live_trace,omitempty"`
	ConfigHash              string                        `json:"config_hash,omitempty"`
	RemoteConfigPolicy      string                        `json:"remote_config_policy,omitempty"`
	CommandPreview          string                        `json:"command_preview,omitempty"`
}

// ExecutorEnvPatch describes targeted key updates and deletions for executor environment variables.
type ExecutorEnvPatch struct {
	Set    map[string]string `json:"set,omitempty"`
	Delete []string          `json:"delete,omitempty"`
}

// RuntimeExecutorConfigPatch carries partial remote configuration updates for a single executor.
type RuntimeExecutorConfigPatch struct {
	Name                    *string                       `json:"name,omitempty"`
	Command                 *string                       `json:"command,omitempty"`
	Preset                  *string                       `json:"preset,omitempty"`
	Protocol                *string                       `json:"protocol,omitempty"`
	SandboxMode             *string                       `json:"sandbox_mode,omitempty"`
	InputMode               *string                       `json:"input_mode,omitempty"`
	OutputFormat            *string                       `json:"output_format,omitempty"`
	ResultField             *string                       `json:"result_field,omitempty"`
	DeltaField              *string                       `json:"delta_field,omitempty"`
	UsageInputField         *string                       `json:"usage_input_field,omitempty"`
	UsageOutputField        *string                       `json:"usage_output_field,omitempty"`
	UsageCacheReadField     *string                       `json:"usage_cache_read_field,omitempty"`
	CostField               *string                       `json:"cost_field,omitempty"`
	TraceFormat             *string                       `json:"trace_format,omitempty"`
	TraceTypeField          *string                       `json:"trace_type_field,omitempty"`
	TraceToolField          *string                       `json:"trace_tool_field,omitempty"`
	TraceTextField          *string                       `json:"trace_text_field,omitempty"`
	SessionMode             *string                       `json:"session_mode,omitempty"`
	SessionIDField          *string                       `json:"session_id_field,omitempty"`
	MCPMode                 *string                       `json:"mcp_mode,omitempty"`
	Args                    *[]string                     `json:"args,omitempty"`
	ResumeArgs              *[]string                     `json:"resume_args,omitempty"`
	StatelessArgs           *[]string                     `json:"stateless_args,omitempty"`
	ModelArgs               *[]string                     `json:"model_args,omitempty"`
	MCPArgs                 *[]string                     `json:"mcp_args,omitempty"`
	SystemArgs              *[]string                     `json:"system_args,omitempty"`
	LiveTraceArgs           *[]string                     `json:"live_trace_args,omitempty"`
	QuietArgs               *[]string                     `json:"quiet_args,omitempty"`
	CleanupArgs             *[]string                     `json:"cleanup_args,omitempty"`
	CleanupIgnorePatterns   *[]string                     `json:"cleanup_ignore_patterns,omitempty"`
	VersionArgs             *[]string                     `json:"version_args,omitempty"`
	MinVersion              *string                       `json:"min_version,omitempty"`
	HealthArgs              *[]string                     `json:"health_args,omitempty"`
	Capabilities            *ExecutorDeclaredCapabilities `json:"capabilities,omitempty"`
	SkillDirs               *[]string                     `json:"skill_dirs,omitempty"`
	FatalErrorPatterns      *[]string                     `json:"fatal_error_patterns,omitempty"`
	ContextExceededPatterns *[]string                     `json:"context_exceeded_patterns,omitempty"`
	Env                     *ExecutorEnvPatch             `json:"env,omitempty"`
	Model                   *string                       `json:"model,omitempty"`
	BaseURL                 *string                       `json:"base_url,omitempty"`
	MaxTokens               *int                          `json:"max_tokens,omitempty"`
	APIKey                  *string                       `json:"api_key,omitempty"`
	ClearAPIKey             *bool                         `json:"clear_api_key,omitempty"`
	APIKeyEnv               *string                       `json:"api_key_env,omitempty"`
	ForwardOnly             *bool                         `json:"forward_only,omitempty"`
	DisableLiveTrace        *bool                         `json:"disable_live_trace,omitempty"`
}

// RuntimeConfigUpdateRequest encapsulates a Manager-queued executor config change for an agent-cli node.
type RuntimeConfigUpdateRequest struct {
	RequestID      string                     `json:"request_id"`
	ExecutorID     string                     `json:"executor_id"`
	BaseConfigHash string                     `json:"base_config_hash,omitempty"`
	Patch          RuntimeExecutorConfigPatch `json:"patch"`
	RequestedBy    string                     `json:"requested_by,omitempty"`
	CreatedAt      time.Time                  `json:"created_at"`
}

// RuntimeConfigUpdateResult reports the outcome after agent-cli applies and hot-reloads a config patch.
type RuntimeConfigUpdateResult struct {
	RequestID  string                `json:"request_id"`
	ExecutorID string                `json:"executor_id"`
	Status     string                `json:"status"` // applied, failed
	Message    string                `json:"message,omitempty"`
	AppliedAt  time.Time             `json:"applied_at"`
	Agents     []DiagnosisCapability `json:"agents,omitempty"`
}

// RuntimeExecutorTestRequest encapsulates a Manager-queued single-executor probe for an agent-cli node.
type RuntimeExecutorTestRequest struct {
	RequestID   string    `json:"request_id"`
	ExecutorID  string    `json:"executor_id"`
	Prompt      string    `json:"prompt,omitempty"`
	TimeoutSec  int       `json:"timeout_sec,omitempty"`
	RequestedBy string    `json:"requested_by,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
}

// RuntimeExecutorTestResult records live progress and final outcome of a single-executor test.
type RuntimeExecutorTestResult struct {
	RequestID   string                `json:"request_id"`
	ExecutorID  string                `json:"executor_id"`
	Kind        string                `json:"kind,omitempty"`
	Executable  string                `json:"executable,omitempty"`
	InputMode   string                `json:"input_mode,omitempty"`
	Args        []string              `json:"args,omitempty"`
	Status      string                `json:"status"` // queued, running, passed, failed, timeout, canceled
	Success     bool                  `json:"success"`
	Prompt      string                `json:"prompt,omitempty"`
	Response    string                `json:"response,omitempty"`
	LiveOutput  string                `json:"live_output,omitempty"`
	Error       string                `json:"error,omitempty"`
	Hints       []string              `json:"hints,omitempty"`
	DurationMs  int64                 `json:"duration_ms"`
	RequestedBy string                `json:"requested_by,omitempty"`
	CreatedAt   time.Time             `json:"created_at,omitempty"`
	StartedAt   time.Time             `json:"started_at,omitempty"`
	CompletedAt time.Time             `json:"completed_at,omitempty"`
	Agents      []DiagnosisCapability `json:"agents,omitempty"`
}

// RuntimeSkillBuildRequest dispatches a workspace-backed skill authoring and zip-packaging task to agent-cli.
type RuntimeSkillBuildRequest struct {
	RequestID         string    `json:"request_id"`
	ExecutorID        string    `json:"executor_id"`
	AgentID           string    `json:"agent_id"`
	AgentName         string    `json:"agent_name,omitempty"`
	AgentInstructions string    `json:"agent_instructions,omitempty"`
	AgentKnowledge    string    `json:"agent_knowledge,omitempty"`
	Steps             string    `json:"steps"`
	SuggestedSkillID  string    `json:"suggested_skill_id,omitempty"`
	ShareMode         string    `json:"share_mode,omitempty"`
	TimeoutSec        int       `json:"timeout_sec,omitempty"`
	RequestedBy       string    `json:"requested_by,omitempty"`
	CreatedAt         time.Time `json:"created_at"`
}

// SkillBuildFileEntry summarizes one generated file packaged into the skill zip bundle.
type SkillBuildFileEntry struct {
	Path       string `json:"path"`
	Bytes      int    `json:"bytes"`
	Executable bool   `json:"executable,omitempty"`
}

// RuntimeSkillBuildReport carries the packaged zip archive and execution telemetry from agent-cli to Manager.
type RuntimeSkillBuildReport struct {
	RequestID   string                `json:"request_id"`
	ExecutorID  string                `json:"executor_id"`
	Status      string                `json:"status"` // packaged, failed, timeout, canceled
	ZipBase64   string                `json:"zip_base64,omitempty"`
	ZipBytes    int                   `json:"zip_bytes,omitempty"`
	ZipSHA256   string                `json:"zip_sha256,omitempty"`
	Files       []SkillBuildFileEntry `json:"files,omitempty"`
	Summary     string                `json:"summary,omitempty"`
	LiveOutput  string                `json:"live_output,omitempty"`
	Error       string                `json:"error,omitempty"`
	DurationMs  int64                 `json:"duration_ms"`
	StartedAt   time.Time             `json:"started_at,omitempty"`
	CompletedAt time.Time             `json:"completed_at,omitempty"`
}

// AnalysisCoverageRecord tracks scan and coverage statistics per file.
type AnalysisCoverageRecord struct {
	File                 string    `json:"file"`
	Tool                 string    `json:"tool"`
	StartTime            string    `json:"start_time,omitempty"`
	EndTime              string    `json:"end_time,omitempty"`
	LinesScanned         int64     `json:"lines_scanned,omitempty"`
	Hits                 int64     `json:"hits,omitempty"`
	Sampled              int64     `json:"sampled,omitempty"`
	Truncated            bool      `json:"truncated,omitempty"`
	PaginationIncomplete bool      `json:"pagination_incomplete,omitempty"`
	NoTimestampCount     int64     `json:"no_timestamp_count,omitempty"`
	NoiseFiltered        int64     `json:"noise_filtered,omitempty"`
	Failed               bool      `json:"failed,omitempty"`
	FailureReason        string    `json:"failure_reason,omitempty"`
	LastScannedAt        time.Time `json:"last_scanned_at"`
}

// BlackboardEvent represents a chronological factual event on the incident blackboard.
// EventTime reflects log/incident clock (empty if unknown); RecordedAt reflects platform registration time.
type BlackboardEvent struct {
	ID          string    `json:"id"`
	EventTime   string    `json:"event_time,omitempty"` // Log clock or incident time; empty if unknown
	Timestamp   string    `json:"timestamp,omitempty"`  // Compatibility alias for EventTime
	RecordedAt  time.Time `json:"recorded_at"`          // Platform time when event was posted
	CreatedAt   time.Time `json:"created_at"`           // Compatibility alias for RecordedAt
	Source      string    `json:"source"`               // Component, probe, or agent ID
	Summary     string    `json:"summary"`
	EvidenceIDs []string  `json:"evidence_ids,omitempty"`
}

// BlackboardHypothesisVersion stores historical versions of a hypothesis.
type BlackboardHypothesisVersion struct {
	Version               int       `json:"version"`
	Statement             string    `json:"statement"`
	Status                string    `json:"status"`
	Confidence            float64   `json:"confidence"`
	EvidenceIDs           []string  `json:"evidence_ids,omitempty"`
	CounterEvidenceIDs    []string  `json:"counter_evidence_ids,omitempty"`
	VerifiedBy            string    `json:"verified_by,omitempty"`
	UnexcludedAlternative string    `json:"unexcluded_alternative,omitempty"`
	UpdatedBy             string    `json:"updated_by"`
	UpdatedAt             time.Time `json:"updated_at"`
}

// BlackboardHypothesis represents a hypothesis node in the real-time hypothesis tree.
type BlackboardHypothesis struct {
	ID                    string                        `json:"id"`
	ParentID              string                        `json:"parent_id,omitempty"`
	Version               int                           `json:"version"`
	Statement             string                        `json:"statement"`
	Component             string                        `json:"component"`
	Status                string                        `json:"status"` // proposed, verified, refuted, insufficient
	Confidence            float64                       `json:"confidence"`
	EvidenceIDs           []string                      `json:"evidence_ids,omitempty"`
	CounterEvidenceIDs    []string                      `json:"counter_evidence_ids,omitempty"`
	ProposedBy            string                        `json:"proposed_by"`
	VerifiedBy            string                        `json:"verified_by,omitempty"`
	UnexcludedAlternative string                        `json:"unexcluded_alternative,omitempty"`
	History               []BlackboardHypothesisVersion `json:"history,omitempty"`
	CreatedAt             time.Time                     `json:"created_at"`
	UpdatedAt             time.Time                     `json:"updated_at"`
}

// IncidentBlackboard aggregates the chronological event timeline and hypothesis tree.
type IncidentBlackboard struct {
	Events     []BlackboardEvent      `json:"events,omitempty"`
	Hypotheses []BlackboardHypothesis `json:"hypotheses,omitempty"`
}

// DiagnosisHumanGuidance stores non-blocking expert input injected during diagnosis.
type DiagnosisHumanGuidance struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"`
	IssueID   string    `json:"issue_id,omitempty"`
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
}

// SquadLeaderDirective stores mandatory dispatch constraints and directives for the squad leader.
type SquadLeaderDirective struct {
	ID                string    `json:"id"`
	Author            string    `json:"author"`
	Directive         string    `json:"directive"`
	RequireAgents     []string  `json:"require_agents,omitempty"`
	ExcludeAgents     []string  `json:"exclude_agents,omitempty"`
	RequireComponents []string  `json:"require_components,omitempty"`
	Status            string    `json:"status"` // "pending", "applied", "cancelled"
	CreatedAt         time.Time `json:"created_at"`
	AppliedAt         time.Time `json:"applied_at,omitempty"`
}

// SquadInjectStageRequest represents an operator request to directly inject or append an expert stage.
type SquadInjectStageRequest struct {
	AgentID          string   `json:"agent_id"`
	Component        string   `json:"component,omitempty"`
	Title            string   `json:"title"`
	Instructions     string   `json:"instructions"`
	WindowStart      string   `json:"window_start,omitempty"`
	WindowEnd        string   `json:"window_end,omitempty"`
	ArtifactIssueIDs []string `json:"artifact_issue_ids,omitempty"`
	Author           string   `json:"author,omitempty"`
}

// ToolBudgetRecord tracks categorized invocation limits and remaining budgets per issue.
type ToolBudgetRecord struct {
	IssueID                 string `json:"issue_id"`
	MetadataUsed            int    `json:"metadata_used"`
	MetadataMax             int    `json:"metadata_max"`
	ScanningUsed            int    `json:"scanning_used"`
	ScanningMax             int    `json:"scanning_max"`
	CollaborationUsed       int    `json:"collaboration_used"`
	CollaborationMax        int    `json:"collaboration_max"`
	LowBudgetWarningTrigger bool   `json:"low_budget_warning_trigger,omitempty"`
}

// RemainingMetadata returns remaining metadata calls.
func (b *ToolBudgetRecord) RemainingMetadata() int {
	rem := b.MetadataMax - b.MetadataUsed
	if rem < 0 {
		return 0
	}
	return rem
}

// RemainingScanning returns remaining scanning calls.
func (b *ToolBudgetRecord) RemainingScanning() int {
	rem := b.ScanningMax - b.ScanningUsed
	if rem < 0 {
		return 0
	}
	return rem
}

// RemainingCollaboration returns remaining collaboration calls.
func (b *ToolBudgetRecord) RemainingCollaboration() int {
	rem := b.CollaborationMax - b.CollaborationUsed
	if rem < 0 {
		return 0
	}
	return rem
}

// AdditionalEvidenceRequest represents a structured request for missing data.
type AdditionalEvidenceRequest struct {
	ID                       string    `json:"id"`
	IssueID                  string    `json:"issue_id"`
	AgentID                  string    `json:"agent_id,omitempty"`
	MissingType              string    `json:"missing_type"` // file, metric, config, log
	TargetNode               string    `json:"target_node,omitempty"`
	TargetIdentifier         string    `json:"target_identifier"` // filename, metric name, device
	TimeWindow               string    `json:"time_window,omitempty"`
	Reason                   string    `json:"reason"`
	HypothesisID             string    `json:"hypothesis_id,omitempty"`
	SuggestedReadOnlyCommand string    `json:"suggested_read_only_command,omitempty"`
	Status                   string    `json:"status"` // pending, fulfilled, unavailable
	CreatedAt                time.Time `json:"created_at"`
	UpdatedAt                time.Time `json:"updated_at"`
}

// BaselineDiscoveryItem describes an authorized baseline archive candidate.
type BaselineDiscoveryItem struct {
	ArchiveID           string   `json:"archive_id"`
	ArchiveName         string   `json:"archive_name"`
	ClusterVersion      string   `json:"cluster_version,omitempty"`
	NodeRoles           []string `json:"node_roles,omitempty"`
	TimeWindow          string   `json:"time_window,omitempty"`
	IsComparable        bool     `json:"is_comparable"`
	IncomparableReasons []string `json:"incomparable_reasons,omitempty"`
	Completeness        string   `json:"completeness,omitempty"`
	HealthNotice        string   `json:"health_notice"`
}

// DiagnosticKnowledgeItem represents an entry retrieved from local knowledge/rules.
type DiagnosticKnowledgeItem struct {
	Source             string   `json:"source"` // fault_rule, glossary, noise_shield, manual
	Key                string   `json:"key"`
	Title              string   `json:"title"`
	Content            string   `json:"content"`
	ApplicableServices []string `json:"applicable_services,omitempty"`
	ApplicableVersion  string   `json:"applicable_version,omitempty"`
	KnowledgeVersion   string   `json:"knowledge_version"`
	Suggestion         string   `json:"suggestion,omitempty"`
}

// HostExecutionCapability describes a client runtime's host native execution abilities.
type HostExecutionCapability struct {
	ProtocolVersions []string `json:"protocol_versions,omitempty"` // e.g. ["host_native/v1"]
	HostNative       bool     `json:"host_native,omitempty"`
	OS               string   `json:"os,omitempty"`
	Arch             string   `json:"arch,omitempty"`
	ExecutorVersion  string   `json:"executor_version,omitempty"`
	CanCleanup       bool     `json:"can_cleanup,omitempty"`
	MaxConcurrency   int      `json:"max_concurrency,omitempty"`
}

// MaterializationSelection specifies which part of a file to download.
type MaterializationSelection struct {
	Timezone  string `json:"timezone,omitempty"`
	Kind      string `json:"kind"` // "full", "line_window", "time_window"
	StartLine int64  `json:"start_line,omitempty"`
	EndLine   int64  `json:"end_line,omitempty"`
	StartTime string `json:"start_time,omitempty"`
	EndTime   string `json:"end_time,omitempty"`
}

// MaterializationManifest is the server-authoritative specification of materialized content.
type MaterializationManifest struct {
	SelectionComplete   bool                     `json:"selection_complete"`
	ActualStartLine     int64                    `json:"actual_start_line,omitempty"`
	ActualEndLine       int64                    `json:"actual_end_line,omitempty"`
	UnparsedRecords     int64                    `json:"unparsed_records,omitempty"`
	ExcludedNoTimestamp int64                    `json:"excluded_no_timestamp,omitempty"`
	Owner               string                   `json:"owner,omitempty"`
	SchemaVersion       int                      `json:"schema_version"`
	MaterializationID   string                   `json:"materialization_id"`
	JobID               string                   `json:"job_id"`
	IssueID             string                   `json:"issue_id"`
	PolicyRevision      int                      `json:"policy_revision"`
	ArchiveID           string                   `json:"archive_id"`
	FileID              string                   `json:"file_id"`
	SourceRelativePath  string                   `json:"source_relative_path"`
	SourceVersion       string                   `json:"source_version"`
	SourceSHA256        string                   `json:"source_sha256,omitempty"`
	ContentSHA256       string                   `json:"content_sha256"`
	ContentSize         int64                    `json:"content_size"`
	Selection           MaterializationSelection `json:"selection"`
	LocalRelativePath   string                   `json:"local_relative_path"`
	LineMapID           string                   `json:"line_map_id,omitempty"`
	Complete            bool                     `json:"complete"`
	Encoding            string                   `json:"encoding"`
}

// MaterializationRecord tracks an authorized download artifact on the Manager.
type MaterializationRecord struct {
	Manifest       MaterializationManifest `json:"manifest"`
	Status         string                  `json:"status"` // preparing, ready, downloading, verified, available, failed, cancelled, expired
	ErrorMessage   string                  `json:"error_message,omitempty"`
	ExpiresAt      time.Time               `json:"expires_at"`
	CreatedAt      time.Time               `json:"created_at"`
	IdempotencyKey string                  `json:"idempotency_key,omitempty"`
	RuntimeID      string                  `json:"runtime_id"`
	RunID          string                  `json:"run_id"`
	SourceData     []byte                  `json:"source_data,omitempty"`
}

// MaterializationBundleRequest requests streaming bundle download for multiple files or a component.
type MaterializationBundleRequest struct {
	JobID          string                   `json:"job_id"`
	RunID          string                   `json:"run_id"`
	Component      string                   `json:"component,omitempty"`
	Files          []string                 `json:"files,omitempty"`
	Selection      MaterializationSelection `json:"selection,omitempty"`
	MaxTotalBytes  int64                    `json:"max_total_bytes,omitempty"`
	MaxSingleBytes int64                    `json:"max_single_bytes,omitempty"`
}

// MaterializationBundleManifest describes the contents of a streaming bundle archive.
type MaterializationBundleManifest struct {
	SchemaVersion int                       `json:"schema_version"`
	JobID         string                    `json:"job_id"`
	RunID         string                    `json:"run_id"`
	Component     string                    `json:"component,omitempty"`
	TotalFiles    int                       `json:"total_files"`
	TotalBytes    int64                     `json:"total_bytes"`
	Entries       []MaterializationManifest `json:"entries"`
	SkippedFiles  []string                  `json:"skipped_files,omitempty"`
}

// LocalEvidenceRegisterItem allows an agent finding to register platform evidence inline during completion.
type LocalEvidenceRegisterItem struct {
	MaterializationID string `json:"materialization_id,omitempty"`
	File              string `json:"file,omitempty"`
	StartLine         int64  `json:"start_line"`
	EndLine           int64  `json:"end_line"`
	Excerpt           string `json:"excerpt,omitempty"`
	Statement         string `json:"statement,omitempty"`
}

// LocalEvidenceRegisterRequest requests server-side validation of client local observations.
type LocalEvidenceRegisterRequest struct {
	JobID             string `json:"job_id"`
	RunID             string `json:"run_id"`
	MaterializationID string `json:"materialization_id"`
	LocalStartLine    int64  `json:"local_start_line"`
	LocalEndLine      int64  `json:"local_end_line"`
	Excerpt           string `json:"excerpt,omitempty"`
	Statement         string `json:"statement,omitempty"`
}

// AnalysisArtifactPrepareRequest reserves quota for a derived analysis artifact.
type AnalysisArtifactPrepareRequest struct {
	JobID                 string   `json:"job_id"`
	RunID                 string   `json:"run_id"`
	Filename              string   `json:"filename"`
	FileType              string   `json:"file_type"` // chart, table, script, log, json, csv, report, data, archive
	Description           string   `json:"description,omitempty"`
	ContentType           string   `json:"content_type,omitempty"`
	SizeBytes             int64    `json:"size_bytes"`
	SHA256                string   `json:"sha256,omitempty"`
	SourceMaterialization []string `json:"source_materializations,omitempty"`
	ReproducibleScript    string   `json:"reproducible_script,omitempty"`
}

// AnalysisArtifact records an uploaded output artifact.
type AnalysisArtifact struct {
	ID                    string    `json:"id"`
	JobID                 string    `json:"job_id"`
	IssueID               string    `json:"issue_id,omitempty"`
	RunID                 string    `json:"run_id"`
	RuntimeID             string    `json:"runtime_id,omitempty"`
	Filename              string    `json:"filename"`
	FileType              string    `json:"file_type"`
	Description           string    `json:"description,omitempty"`
	ContentType           string    `json:"content_type,omitempty"`
	SizeBytes             int64     `json:"size_bytes"`
	SHA256                string    `json:"sha256"`
	ExpectedSizeBytes     int64     `json:"expected_size_bytes,omitempty"`
	ExpectedSHA256        string    `json:"expected_sha256,omitempty"`
	SourceMaterialization []string  `json:"source_materializations,omitempty"`
	ReproducibleScript    string    `json:"reproducible_script,omitempty"`
	Status                string    `json:"status"` // prepared, uploaded, finalized, verified
	DownloadURL           string    `json:"download_url,omitempty"`
	ShareDownloadURL      string    `json:"share_download_url,omitempty"`
	StoragePath           string    `json:"-"`
	CreatedAt             time.Time `json:"created_at"`
}

// CleanupStatusReport records client directory cleanup state per execution instance.
type CleanupStatusReport struct {
	RuntimeID           string    `json:"runtime_id"`
	JobID               string    `json:"job_id"`
	IssueID             string    `json:"issue_id"`
	RunID               string    `json:"run_id"`
	ExecutionInstanceID string    `json:"execution_instance_id"`
	Status              string    `json:"status"` // pending, cleaning, cleaned, cleanup_failed
	ErrorSummary        string    `json:"error_summary,omitempty"`
	CleanedAt           time.Time `json:"cleaned_at"`
}

// LogAnalysisRecord separates execution attestation from raw-evidence verification.
type LogAnalysisRecord struct {
	DatasetAvailable  bool               `json:"dataset_available"`
	ID                string             `json:"id"`
	IssueID           string             `json:"issue_id"`
	RunID             string             `json:"run_id"`
	File              string             `json:"file"`
	SourceVersion     string             `json:"source_version"`
	MaterializationID string             `json:"materialization_id,omitempty"`
	Execution         string             `json:"execution"`
	ResultKey         string             `json:"result_key"`
	Result            logdata.ScanResult `json:"result"`
	CreatedAt         time.Time          `json:"created_at"`
}

// DiagnosisMemoryRecord is an append-only, issue-scoped assertion, not an automatic verification.
type DiagnosisMemoryRecord struct {
	MemoryReferences []DiagnosisMemoryReference `json:"memory_references,omitempty"`
	Version          int                        `json:"version,omitempty"`
	Status           string                     `json:"status,omitempty"`
	InvalidReason    string                     `json:"invalid_reason,omitempty"`
	SourceIssueIDs   []string                   `json:"source_issue_ids,omitempty"`
	Sources          []DiagnosisMemorySource    `json:"sources,omitempty"`
	EvidenceHashes   map[string]string          `json:"evidence_hashes,omitempty"`
	ID               string                     `json:"id"`
	Kind             string                     `json:"kind"`
	Content          string                     `json:"content"`
	EvidenceIDs      []string                   `json:"evidence_ids,omitempty"`
	Supersedes       string                     `json:"supersedes,omitempty"`
	Revision         int                        `json:"revision"`
	RunID            string                     `json:"run_id"`
	CreatedAt        time.Time                  `json:"created_at"`
}

// DiagnosisContextSupport describes platform guarantees, not unobservable native runtime internals.
type DiagnosisContextSupport struct {
	Version          int    `json:"version"`
	Window           int    `json:"window,omitempty"`
	Visibility       string `json:"visibility"`
	Recovery         string `json:"recovery"`
	TokenAccounting  string `json:"token_accounting"`
	NativeCompaction string `json:"native_compaction"`
}

// Memory epochs advance when a stage or its prerequisites are invalidated.
type DiagnosisMemorySource struct {
	IssueID    string `json:"issue_id"`
	Epoch      int    `json:"epoch"`
	ReportHash string `json:"report_hash,omitempty"`
}
type DiagnosisMemoryReference struct {
	SourceHash string `json:"source_hash,omitempty"`
	IssueID    string `json:"issue_id"`
	RecordID   string `json:"record_id"`
}
