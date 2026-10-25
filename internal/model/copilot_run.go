package model

// CopilotRunStatus 任务生命周期状态
type CopilotRunStatus string

const (
	RunStatusCreated     CopilotRunStatus = "created"
	RunStatusRunning     CopilotRunStatus = "running"
	RunStatusCompleted   CopilotRunStatus = "completed"
	RunStatusFailed      CopilotRunStatus = "failed"
	RunStatusCancelled   CopilotRunStatus = "cancelled"
	RunStatusInterrupted CopilotRunStatus = "interrupted"
)

// CopilotClientContext 客户端非权威状态注入 (仅作为上下文提示，权威数据由后端核查)
type CopilotClientContext struct {
	ActiveTab       string `json:"active_tab,omitempty"`        // 如 "diagnosis", "diff", "search", "charts"
	ActiveFile      string `json:"active_file,omitempty"`       // 当前选中的相对路径
	ActiveTimeRange string `json:"active_time_range,omitempty"` // 当前时间窗口
	DiffReportID    string `json:"diff_report_id,omitempty"`    // 当前差分报告ID
	DiffItemKey     string `json:"diff_item_key,omitempty"`     // 聚焦的差分项
}

// CopilotRunRequest 创建任务请求体
type CopilotRunRequest struct {
	SessionID     string               `json:"session_id,omitempty"`
	ArchiveID     string               `json:"archive_id"`
	Message       string               `json:"message"`
	ClientContext CopilotClientContext `json:"client_context,omitempty"`
}

// CopilotEvidenceItem 确凿证据结构 (事实锚点)
type CopilotEvidenceItem struct {
	EvidenceID string   `json:"evidence_id"`
	FilePath   string   `json:"file_path"`
	LineStart  int64    `json:"line_start"`
	LineEnd    int64    `json:"line_end"`
	RawText    []string `json:"raw_text"`
	Timestamp  string   `json:"timestamp,omitempty"`
	IsSample   bool     `json:"is_sample"`
	Confidence string   `json:"confidence"` // verified_fact | hypothesis
}

// CopilotActionQuery 结构化检索语义
type CopilotActionQuery struct {
	Operator      string   `json:"operator"` // "any" | "all"
	Terms         []string `json:"terms"`
	Keyword       string   `json:"keyword,omitempty"`
	Mode          string   `json:"mode"` // "literal" | "regex"
	CaseSensitive bool     `json:"case_sensitive,omitempty"`
	Level         string   `json:"level,omitempty"`
	StartTime     string   `json:"start_time,omitempty"`
	EndTime       string   `json:"end_time,omitempty"`
}

// CopilotTimeRange 结构化时间范围
type CopilotTimeRange struct {
	RawText    string `json:"raw_text,omitempty"`
	Start      string `json:"start,omitempty"` // RFC3339 或常见日志时间格式
	End        string `json:"end,omitempty"`   // RFC3339 或常见日志时间格式
	StartTime  string `json:"start_time,omitempty"`
	EndTime    string `json:"end_time,omitempty"`
	Confidence string `json:"confidence,omitempty"`
}

// CopilotActionParams 结构化动作参数载荷
type CopilotActionParams struct {
	ArchiveID         string              `json:"archive_id"`
	TargetFiles       []string            `json:"target_files,omitempty"`
	Query             *CopilotActionQuery `json:"query,omitempty"`
	TimeRange         *CopilotTimeRange   `json:"time_range,omitempty"`
	Level             string              `json:"level,omitempty"`
	StartTime         string              `json:"start_time,omitempty"`
	EndTime           string              `json:"end_time,omitempty"`
	CaseSensitive     *bool               `json:"case_sensitive,omitempty"`
	BaselineArchiveID string              `json:"baseline_archive_id,omitempty"`
	Mode              string              `json:"mode,omitempty"`
	JumpToLine        int64               `json:"jump_to_line,omitempty"`
	ChartFilter       string              `json:"chart_filter,omitempty"`
	FileName          string              `json:"file_name,omitempty"`
	RuleID            string              `json:"rule_id,omitempty"`
	FileCandidates    []string            `json:"file_candidates,omitempty"`
}

// CopilotActionProposal 服务端校验通过的动作提议
type CopilotActionProposal struct {
	SchemaVersion   string              `json:"schema_version"` // "1.0"
	ActionID        string              `json:"action_id"`
	RunID           string              `json:"run_id"`
	Type            string              `json:"type"`             // open_search, open_diff, open_single_file_ai, open_charts, open_file_viewer
	ExecutionPolicy string              `json:"execution_policy"` // direct_execute, user_confirm, rejected
	Tier            string              `json:"tier"`             // tier_1, tier_2, tier_3, tier_4
	Title           string              `json:"title"`
	Summary         string              `json:"summary"`
	Params          CopilotActionParams `json:"params"`
	ValidationErr   string              `json:"validation_error,omitempty"`
}

// CopilotSSEEvent 单向事件负载
type CopilotSSEEvent struct {
	Event string      `json:"event"`
	Data  interface{} `json:"data"`
	ID    string      `json:"id,omitempty"`
}

// ToolExecutionMeta 工具执行元数据
type ToolExecutionMeta struct {
	ScannedLines   int     `json:"scanned_lines"`
	CoveragePct    float64 `json:"coverage_pct"`
	IsSampled      bool    `json:"is_sampled"`
	ArchiveVersion string  `json:"archive_version,omitempty"`
	Timezone       string  `json:"timezone,omitempty"`
}

// ToolResult 统一结构化工具执行结果
type ToolResult struct {
	Status    string                `json:"status"` // "success" | "partial" | "failed"
	ErrorCode string                `json:"error_code,omitempty"`
	Retryable bool                  `json:"retryable"`
	Data      map[string]any        `json:"data"`
	Evidence  []CopilotEvidenceItem `json:"evidence"`
	Meta      ToolExecutionMeta     `json:"meta"`
	Truncated bool                  `json:"truncated"`
	Warnings  []string              `json:"warnings"`
	RawText   string                `json:"raw_text,omitempty"`
}
