package model

import (
	"time"
)

// SingleFileAIRunStatus 任务生命周期状态
type SingleFileAIRunStatus string

const (
	SingleFileRunStatusQueued      SingleFileAIRunStatus = "queued"
	SingleFileRunStatusRunning     SingleFileAIRunStatus = "running"
	SingleFileRunStatusCompleted   SingleFileAIRunStatus = "completed"
	SingleFileRunStatusPartial     SingleFileAIRunStatus = "partial"
	SingleFileRunStatusCancelled   SingleFileAIRunStatus = "cancelled"
	SingleFileRunStatusFailed      SingleFileAIRunStatus = "failed"
	SingleFileRunStatusInterrupted SingleFileAIRunStatus = "interrupted"
)

// IsTerminal 判断任务状态是否为终态
func (s SingleFileAIRunStatus) IsTerminal() bool {
	switch s {
	case SingleFileRunStatusCompleted, SingleFileRunStatusPartial, SingleFileRunStatusCancelled, SingleFileRunStatusFailed, SingleFileRunStatusInterrupted:
		return true
	default:
		return false
	}
}

// SingleFileAIRunStage 任务执行阶段
type SingleFileAIRunStage string

const (
	SingleFileStageQueue    SingleFileAIRunStage = "queue"
	SingleFileStageTransfer SingleFileAIRunStage = "transfer"
	SingleFileStageScan     SingleFileAIRunStage = "scan"
	SingleFileStageModel    SingleFileAIRunStage = "model"
	SingleFileStageVerify   SingleFileAIRunStage = "verify"
	SingleFileStageDone     SingleFileAIRunStage = "done"
)

// SingleFileAIRunRequest 创建或复用单文件分析任务请求体
type SingleFileAIRunRequest struct {
	ArchiveID       string   `json:"archive_id"`
	FilePath        string   `json:"file_path"`
	Levels          []string `json:"levels,omitempty"`
	StartTime       string   `json:"start_time,omitempty"`
	EndTime         string   `json:"end_time,omitempty"`
	TailLines       int      `json:"tail_lines,omitempty"`
	ForceRefresh    bool     `json:"force_refresh,omitempty"`
	EnableAgentHops bool     `json:"enable_agent_hops,omitempty"`
	MaxHops         int      `json:"max_hops,omitempty"`
	IdempotencyKey  string   `json:"idempotency_key,omitempty"`
}

// SingleFileAIRun 单文件 AI 深度分析后台作业实体
type SingleFileAIRun struct {
	RunID            string                      `json:"run_id"`
	Username         string                      `json:"username"`
	ArchiveID        string                      `json:"archive_id"`
	FilePath         string                      `json:"file_path"`
	NormalizedLevels []string                    `json:"levels"`
	Options          SingleFileAIScanOptions     `json:"options"`
	Status           SingleFileAIRunStatus       `json:"status"`
	Stage            SingleFileAIRunStage        `json:"stage"`
	StatusMessage    string                      `json:"status_message,omitempty"`
	CreatedAt        time.Time                   `json:"created_at"`
	StartedAt        time.Time                   `json:"started_at,omitempty"`
	CompletedAt      time.Time                   `json:"completed_at,omitempty"`
	UpdatedAt        time.Time                   `json:"updated_at"`
	CoverageWarnings []string                    `json:"coverage_warnings,omitempty"`
	Stats            *SingleFileAIScanStats      `json:"stats,omitempty"`
	Events           []SingleFileEvent           `json:"events,omitempty"`
	Result           *SingleFileAIAnalysisResult `json:"result,omitempty"`
	Error            string                      `json:"error,omitempty"`
	IdempotencyKey   string                      `json:"idempotency_key,omitempty"`
	DeduplicationKey string                      `json:"deduplication_key,omitempty"`
	RuleVersion      string                      `json:"rule_version,omitempty"`
	Model            string                      `json:"model,omitempty"`
	Provider         string                      `json:"provider,omitempty"`
	TotalDurationMs  int64                       `json:"total_duration_ms,omitempty"`
	ScanDurationMs   int64                       `json:"scan_duration_ms,omitempty"`
	ModelDurationMs  int64                       `json:"model_duration_ms,omitempty"`
	Reused           bool                        `json:"reused,omitempty"`
	LiveContent      string                      `json:"live_content,omitempty"`
	CurrentEventID   int64                       `json:"current_event_id,omitempty"`
	CapturedIdentity string                      `json:"captured_identity,omitempty"`
	IdemFingerprint  string                      `json:"idem_fingerprint,omitempty"`
}

// Snapshot 生成并发安全的只读深拷贝快照 (脱敏并隔离全部内部指针与切片)
func (r *SingleFileAIRun) Snapshot() *SingleFileAIRun {
	if r == nil {
		return nil
	}
	cp := *r

	if len(r.NormalizedLevels) > 0 {
		cp.NormalizedLevels = append([]string(nil), r.NormalizedLevels...)
	}
	if len(r.CoverageWarnings) > 0 {
		cp.CoverageWarnings = append([]string(nil), r.CoverageWarnings...)
	}
	if len(r.Events) > 0 {
		cp.Events = append([]SingleFileEvent(nil), r.Events...)
	}

	// 拷贝 Options 中的切片与指针
	if len(r.Options.FaultRules) > 0 {
		cp.Options.FaultRules = append([]*Rule(nil), r.Options.FaultRules...)
	}
	if len(r.Options.PrecomputedEvents) > 0 {
		cp.Options.PrecomputedEvents = append([]SingleFileEvent(nil), r.Options.PrecomputedEvents...)
	}
	if r.Options.PrecomputedStats != nil {
		preStats := *r.Options.PrecomputedStats
		if len(r.Options.PrecomputedStats.SaliencyInfoEvents) > 0 {
			preStats.SaliencyInfoEvents = append([]PreIncidentSaliencyEvent(nil), r.Options.PrecomputedStats.SaliencyInfoEvents...)
		}
		if len(r.Options.PrecomputedStats.CoverageWarnings) > 0 {
			preStats.CoverageWarnings = append([]string(nil), r.Options.PrecomputedStats.CoverageWarnings...)
		}
		cp.Options.PrecomputedStats = &preStats
	}

	if r.Stats != nil {
		statsCp := *r.Stats
		if len(r.Stats.SaliencyInfoEvents) > 0 {
			statsCp.SaliencyInfoEvents = append([]PreIncidentSaliencyEvent(nil), r.Stats.SaliencyInfoEvents...)
		}
		if len(r.Stats.CoverageWarnings) > 0 {
			statsCp.CoverageWarnings = append([]string(nil), r.Stats.CoverageWarnings...)
		}
		cp.Stats = &statsCp
	}

	if r.Result != nil {
		resCp := *r.Result
		if len(r.Result.Events) > 0 {
			resCp.Events = append([]SingleFileEvent(nil), r.Result.Events...)
		}
		if len(r.Result.SaliencyInfoEvents) > 0 {
			resCp.SaliencyInfoEvents = append([]PreIncidentSaliencyEvent(nil), r.Result.SaliencyInfoEvents...)
		}
		if len(r.Result.AgentTraces) > 0 {
			resCp.AgentTraces = append([]AgentHopTrace(nil), r.Result.AgentTraces...)
		}
		if len(r.Result.PeerEvidences) > 0 {
			resCp.PeerEvidences = append([]PeerLogEvidence(nil), r.Result.PeerEvidences...)
		}
		if len(r.Result.CoverageWarnings) > 0 {
			resCp.CoverageWarnings = append([]string(nil), r.Result.CoverageWarnings...)
		}
		// 复制 Result.Stats
		if len(r.Result.Stats.SaliencyInfoEvents) > 0 {
			resCp.Stats.SaliencyInfoEvents = append([]PreIncidentSaliencyEvent(nil), r.Result.Stats.SaliencyInfoEvents...)
		}
		if len(r.Result.Stats.CoverageWarnings) > 0 {
			resCp.Stats.CoverageWarnings = append([]string(nil), r.Result.Stats.CoverageWarnings...)
		}

		if r.Result.AIAnalysis != nil {
			aiCp := *r.Result.AIAnalysis
			if len(r.Result.AIAnalysis.PropagationChain) > 0 {
				aiCp.PropagationChain = append([]string(nil), r.Result.AIAnalysis.PropagationChain...)
			}
			if len(r.Result.AIAnalysis.IgnoredNoises) > 0 {
				aiCp.IgnoredNoises = append([]string(nil), r.Result.AIAnalysis.IgnoredNoises...)
			}
			if len(r.Result.AIAnalysis.ActionPlan) > 0 {
				aiCp.ActionPlan = append([]string(nil), r.Result.AIAnalysis.ActionPlan...)
			}
			if len(r.Result.AIAnalysis.SuggestedActions) > 0 {
				aiCp.SuggestedActions = append([]SuggestedAction(nil), r.Result.AIAnalysis.SuggestedActions...)
			}
			if len(r.Result.AIAnalysis.MetricAnomalies) > 0 {
				aiCp.MetricAnomalies = append([]MetricAnomaly(nil), r.Result.AIAnalysis.MetricAnomalies...)
			}
			resCp.AIAnalysis = &aiCp
		}

		if r.Result.CitationReport != nil {
			citCp := *r.Result.CitationReport
			if len(r.Result.CitationReport.Warnings) > 0 {
				citCp.Warnings = append([]string(nil), r.Result.CitationReport.Warnings...)
			}
			if len(r.Result.CitationReport.Details) > 0 {
				citCp.Details = append([]CitationVerificationDetail(nil), r.Result.CitationReport.Details...)
			}
			resCp.CitationReport = &citCp
		}

		cp.Result = &resCp
	}
	return &cp
}

// SingleFileSSEEvent 单向 SSE 事件流实体
type SingleFileSSEEvent struct {
	ID        int64       `json:"id"`
	Event     string      `json:"event"`
	Data      interface{} `json:"data"`
	Timestamp time.Time   `json:"timestamp"`
}
