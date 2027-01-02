package model

import (
	"fmt"
	"strings"
)

const (
	// IssueKindReporter marks the dedicated post-diagnosis report writing stage.
	// It runs asynchronously only when a Solo or Squad job reaches terminal status "done".
	IssueKindReporter = "reporter"

	IMDeliveryLinkOnly          = "link_only"
	IMDeliveryFileAttachment    = "file_attachment"
	IMDeliverySummaryImagesFile = "summary_images_file"

	SquadReportDeliveryInherit  = "inherit"
	SquadReportDeliveryCustom   = "custom"
	SquadReportDeliveryDisabled = "disabled"

	MaxReportWriterInstructionsBytes = 4000
	DefaultReportMaxEvidenceBlocks   = 40
	MaxReportMaxEvidenceBlocks       = 100
	DefaultReportMaxLinesPerEvidence = 30
	MaxReportMaxLinesPerEvidence     = 200
	DefaultReportMaxImages           = 10
	MaxReportMaxImages               = 30
	DefaultReportMaxIMFileSizeMB     = 20
	MaxReportMaxIMFileSizeMB         = 100
)

// ReportDeliveryPolicy configures the optional dedicated Reporter agent stage,
// deterministic evidence/image embedding limits, and IM delivery behavior.
// Shared by Solo (ReportOutputPolicy.SoloDelivery), Squad global default
// (ReportOutputPolicy.SquadDelivery), and per-Squad overrides.
// Trigger timing is fixed: runs once only when diagnosis reaches status "done".
type ReportDeliveryPolicy struct {
	Enabled             bool     `json:"enabled,omitempty"`
	ReporterAgentID     string   `json:"reporter_agent_id,omitempty"`
	WriterInstructions  string   `json:"writer_instructions,omitempty"`
	Formats             []string `json:"formats,omitempty"`                // docx | md | html
	IncludeEvidence     *bool    `json:"include_evidence,omitempty"`       // default true
	MaxEvidenceBlocks   int      `json:"max_evidence_blocks,omitempty"`    // 1..100, default 40
	MaxLinesPerEvidence int      `json:"max_lines_per_evidence,omitempty"` // 1..200, default 30
	IncludeChatImages   *bool    `json:"include_chat_images,omitempty"`    // default true
	MaxImages           int      `json:"max_images,omitempty"`             // 1..30, default 10
	IMDeliveryMode      string   `json:"im_delivery_mode,omitempty"`       // link_only | file_attachment | summary_images_file
	MaxIMFileSizeMB     int      `json:"max_im_file_size_mb,omitempty"`    // 1..100, default 20
}

// Clone returns a deep copy of the policy (or nil if receiver is nil).
func (p *ReportDeliveryPolicy) Clone() *ReportDeliveryPolicy {
	if p == nil {
		return nil
	}
	cp := *p
	if p.Formats != nil {
		cp.Formats = append([]string(nil), p.Formats...)
	}
	if p.IncludeEvidence != nil {
		v := *p.IncludeEvidence
		cp.IncludeEvidence = &v
	}
	if p.IncludeChatImages != nil {
		v := *p.IncludeChatImages
		cp.IncludeChatImages = &v
	}
	return &cp
}

func (p *ReportDeliveryPolicy) EffectiveFormats() []string {
	if p == nil || len(p.Formats) == 0 {
		return []string{"docx", "md"}
	}
	seen := make(map[string]bool, len(p.Formats))
	out := make([]string, 0, len(p.Formats))
	for _, f := range p.Formats {
		lf := strings.ToLower(strings.TrimSpace(f))
		if (lf == "docx" || lf == "md" || lf == "html") && !seen[lf] {
			seen[lf] = true
			out = append(out, lf)
		}
	}
	if len(out) == 0 {
		return []string{"docx", "md"}
	}
	return out
}

func (p *ReportDeliveryPolicy) EffectiveIncludeEvidence() bool {
	if p == nil || p.IncludeEvidence == nil {
		return true
	}
	return *p.IncludeEvidence
}

func (p *ReportDeliveryPolicy) EffectiveIncludeChatImages() bool {
	if p == nil || p.IncludeChatImages == nil {
		return true
	}
	return *p.IncludeChatImages
}

func (p *ReportDeliveryPolicy) EffectiveMaxEvidenceBlocks() int {
	if p == nil || p.MaxEvidenceBlocks <= 0 {
		return DefaultReportMaxEvidenceBlocks
	}
	if p.MaxEvidenceBlocks > MaxReportMaxEvidenceBlocks {
		return MaxReportMaxEvidenceBlocks
	}
	return p.MaxEvidenceBlocks
}

func (p *ReportDeliveryPolicy) EffectiveMaxLinesPerEvidence() int {
	if p == nil || p.MaxLinesPerEvidence <= 0 {
		return DefaultReportMaxLinesPerEvidence
	}
	if p.MaxLinesPerEvidence > MaxReportMaxLinesPerEvidence {
		return MaxReportMaxLinesPerEvidence
	}
	return p.MaxLinesPerEvidence
}

func (p *ReportDeliveryPolicy) EffectiveMaxImages() int {
	if p == nil || p.MaxImages <= 0 {
		return DefaultReportMaxImages
	}
	if p.MaxImages > MaxReportMaxImages {
		return MaxReportMaxImages
	}
	return p.MaxImages
}

func (p *ReportDeliveryPolicy) EffectiveIMDeliveryMode() string {
	if p == nil {
		return IMDeliveryLinkOnly
	}
	switch strings.ToLower(strings.TrimSpace(p.IMDeliveryMode)) {
	case IMDeliveryFileAttachment:
		return IMDeliveryFileAttachment
	case IMDeliverySummaryImagesFile:
		return IMDeliverySummaryImagesFile
	default:
		return IMDeliveryLinkOnly
	}
}

func (p *ReportDeliveryPolicy) EffectiveMaxIMFileSizeMB() int {
	if p == nil || p.MaxIMFileSizeMB <= 0 {
		return DefaultReportMaxIMFileSizeMB
	}
	if p.MaxIMFileSizeMB > MaxReportMaxIMFileSizeMB {
		return MaxReportMaxIMFileSizeMB
	}
	return p.MaxIMFileSizeMB
}

// Validate checks enums and numeric bounds on ReportDeliveryPolicy.
func (p *ReportDeliveryPolicy) Validate(label string) error {
	if p == nil {
		return nil
	}
	if label == "" {
		label = "report_delivery"
	}
	if len(p.WriterInstructions) > MaxReportWriterInstructionsBytes {
		return fmt.Errorf("%s.writer_instructions exceeds %d bytes", label, MaxReportWriterInstructionsBytes)
	}
	if p.Enabled && strings.TrimSpace(p.ReporterAgentID) == "" {
		return fmt.Errorf("%s.reporter_agent_id is required when enabled", label)
	}
	for _, f := range p.Formats {
		switch strings.ToLower(strings.TrimSpace(f)) {
		case "docx", "md", "html":
		default:
			return fmt.Errorf("%s.formats contains unsupported format %q (allowed: docx, md, html)", label, f)
		}
	}
	if p.MaxEvidenceBlocks != 0 && (p.MaxEvidenceBlocks < 1 || p.MaxEvidenceBlocks > MaxReportMaxEvidenceBlocks) {
		return fmt.Errorf("%s.max_evidence_blocks must be 0 or 1..%d", label, MaxReportMaxEvidenceBlocks)
	}
	if p.MaxLinesPerEvidence != 0 && (p.MaxLinesPerEvidence < 1 || p.MaxLinesPerEvidence > MaxReportMaxLinesPerEvidence) {
		return fmt.Errorf("%s.max_lines_per_evidence must be 0 or 1..%d", label, MaxReportMaxLinesPerEvidence)
	}
	if p.MaxImages != 0 && (p.MaxImages < 1 || p.MaxImages > MaxReportMaxImages) {
		return fmt.Errorf("%s.max_images must be 0 or 1..%d", label, MaxReportMaxImages)
	}
	if m := strings.ToLower(strings.TrimSpace(p.IMDeliveryMode)); m != "" &&
		m != IMDeliveryLinkOnly && m != IMDeliveryFileAttachment && m != IMDeliverySummaryImagesFile {
		return fmt.Errorf("%s.im_delivery_mode %q invalid (allowed: link_only, file_attachment, summary_images_file)", label, p.IMDeliveryMode)
	}
	if p.MaxIMFileSizeMB != 0 && (p.MaxIMFileSizeMB < 1 || p.MaxIMFileSizeMB > MaxReportMaxIMFileSizeMB) {
		return fmt.Errorf("%s.max_im_file_size_mb must be 0 or 1..%d", label, MaxReportMaxIMFileSizeMB)
	}
	return nil
}

// ReporterMemberReport captures a completed squad member stage report for the reporter workspace.
type ReporterMemberReport struct {
	IssueID   string `json:"issue_id"`
	Title     string `json:"title,omitempty"`
	Component string `json:"component,omitempty"`
	Status    string `json:"status,omitempty"`
	Summary   string `json:"summary,omitempty"`
	Report    string `json:"report,omitempty"`
}

// ReporterEvidenceItem carries verified log evidence metadata and verbatim content.
type ReporterEvidenceItem struct {
	ID          string `json:"id"`
	File        string `json:"file,omitempty"`
	LineStart   int64  `json:"line_start,omitempty"`
	LineEnd     int64  `json:"line_end,omitempty"`
	SHA256Short string `json:"sha256_short,omitempty"`
	Content     string `json:"content,omitempty"`
}

// ReporterMediaItem indexes an archived group chat screenshot without duplicating image bytes.
type ReporterMediaItem struct {
	ImageID       string `json:"image_id"`
	RelPath       string `json:"rel_path,omitempty"`
	OriginalName  string `json:"original_name,omitempty"`
	MimeType      string `json:"mime_type,omitempty"`
	SenderName    string `json:"sender_name,omitempty"`
	SentAt        string `json:"sent_at,omitempty"`
	ContextText   string `json:"context_text,omitempty"`
	VisionSummary string `json:"vision_summary,omitempty"`
}

// ReporterContextPayload is written to inputs/report_context.json in a remote reporter task workspace.
// It conveys only Manager-owned structured state (conclusions, verified evidences, templates, and
// screenshot indices) so remote executors reuse existing read-only archive mounts instead of copying logs.
type ReporterContextPayload struct {
	JobID              string                 `json:"job_id"`
	ArchiveID          string                 `json:"archive_id,omitempty"`
	Symptom            string                 `json:"symptom,omitempty"`
	Title              string                 `json:"title,omitempty"`
	RootCauseComponent string                 `json:"root_cause_component,omitempty"`
	RootSummary        string                 `json:"root_summary,omitempty"`
	RootReport         string                 `json:"root_report,omitempty"`
	MemberReports      []ReporterMemberReport `json:"member_reports,omitempty"`
	Evidence           []ReporterEvidenceItem `json:"evidence,omitempty"`
	MediaItems         []ReporterMediaItem    `json:"media_items,omitempty"`
	ReportTemplate     string                 `json:"report_template,omitempty"`
	WriterInstructions string                 `json:"writer_instructions,omitempty"`
	AgentInstructions  string                 `json:"agent_instructions,omitempty"`
	Formats            []string               `json:"formats,omitempty"`
	BaseFilename       string                 `json:"base_filename,omitempty"`
}
