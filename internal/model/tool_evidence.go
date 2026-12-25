package model

// ToolEvidenceItem 确凿证据结构 (事实锚点)，供日志检索与调查工具共用。
type ToolEvidenceItem struct {
	EvidenceID string   `json:"evidence_id"`
	FilePath   string   `json:"file_path"`
	LineStart  int64    `json:"line_start"`
	LineEnd    int64    `json:"line_end"`
	RawText    []string `json:"raw_text"`
	Timestamp  string   `json:"timestamp,omitempty"`
	IsSample   bool     `json:"is_sample"`
	Confidence string   `json:"confidence"` // verified_fact | hypothesis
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
	Status    string             `json:"status"` // "success" | "partial" | "failed"
	ErrorCode string             `json:"error_code,omitempty"`
	Retryable bool               `json:"retryable"`
	Data      map[string]any     `json:"data"`
	Evidence  []ToolEvidenceItem `json:"evidence"`
	Meta      ToolExecutionMeta  `json:"meta"`
	Truncated bool               `json:"truncated"`
	Warnings  []string           `json:"warnings"`
	RawText   string             `json:"raw_text,omitempty"`
}
