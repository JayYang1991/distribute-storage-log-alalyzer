package diagnostictools

import (
	"bytes"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
)

type ToolRequest struct {
	MemoryRecord             *model.DiagnosisMemoryRecord    `json:"memory_record,omitempty"`
	SourceHash               string                          `json:"source_hash,omitempty"`
	Timezone                 string                          `json:"timezone,omitempty"`
	Name                     string                          `json:"name"`
	File                     string                          `json:"file,omitempty"`
	FileID                   string                          `json:"file_id,omitempty"`
	Selection                *model.MaterializationSelection `json:"selection,omitempty"`
	MaterializationID        string                          `json:"materialization_id,omitempty"`
	EndLine                  int                             `json:"end_line,omitempty"`
	Excerpt                  string                          `json:"excerpt,omitempty"`
	Filename                 string                          `json:"filename,omitempty"`
	FileType                 string                          `json:"file_type,omitempty"`
	Description              string                          `json:"description,omitempty"`
	Content                  string                          `json:"content,omitempty"`
	ContentEncoding          string                          `json:"content_encoding,omitempty"`
	SourcePath               string                          `json:"source_path,omitempty"`
	SourceMaterialization    []string                        `json:"source_materializations,omitempty"`
	Script                   string                          `json:"script,omitempty"`
	SkillID                  string                          `json:"skill_id,omitempty"`
	Query                    string                          `json:"query,omitempty"`
	StartLine                int                             `json:"start_line,omitempty"`
	EvidenceID               string                          `json:"evidence_id,omitempty"`
	AfterSequence            int                             `json:"after_sequence,omitempty"`
	Verification             *model.DiagnosisFollowup        `json:"verification,omitempty"`
	Path                     string                          `json:"path,omitempty"`
	Pattern                  string                          `json:"pattern,omitempty"`
	GroupBy                  string                          `json:"group_by,omitempty"`
	MetricField              string                          `json:"metric_field,omitempty"`
	Recursive                bool                            `json:"recursive,omitempty"`
	Offset                   int                             `json:"offset,omitempty"`
	Limit                    int                             `json:"limit,omitempty"`
	Page                     int                             `json:"page,omitempty"`
	FileOffset               int                             `json:"file_offset,omitempty"`
	Terms                    []string                        `json:"terms,omitempty"`
	Operator                 string                          `json:"operator,omitempty"`
	IsRegex                  bool                            `json:"is_regex,omitempty"`
	CaseSensitive            bool                            `json:"case_sensitive,omitempty"`
	WholeWord                bool                            `json:"whole_word,omitempty"`
	Level                    string                          `json:"level,omitempty"`
	StartTime                string                          `json:"start_time,omitempty"`
	EndTime                  string                          `json:"end_time,omitempty"`
	ContextLines             int                             `json:"context_lines,omitempty"`
	WindowSec                int                             `json:"window_sec,omitempty"`
	TopK                     int                             `json:"top_k,omitempty"`
	SortBy                   string                          `json:"sort_by,omitempty"`
	Process                  string                          `json:"process,omitempty"`
	FileB                    string                          `json:"file_b,omitempty"`
	StartLineB               int                             `json:"start_line_b,omitempty"`
	LineCount                int                             `json:"line_count,omitempty"`
	PathB                    string                          `json:"path_b,omitempty"`
	StartTimeB               string                          `json:"start_time_b,omitempty"`
	EndTimeB                 string                          `json:"end_time_b,omitempty"`
	Timestamp                string                          `json:"timestamp,omitempty"`
	EventTime                string                          `json:"event_time,omitempty"`
	Source                   string                          `json:"source,omitempty"`
	Summary                  string                          `json:"summary,omitempty"`
	EvidenceIDs              []string                        `json:"evidence_ids,omitempty"`
	CounterEvidenceIDs       []string                        `json:"counter_evidence_ids,omitempty"`
	ID                       string                          `json:"id,omitempty"`
	ParentID                 string                          `json:"parent_id,omitempty"`
	Version                  int                             `json:"version,omitempty"`
	Statement                string                          `json:"statement,omitempty"`
	Component                string                          `json:"component,omitempty"`
	Status                   string                          `json:"status,omitempty"`
	Confidence               float64                         `json:"confidence,omitempty"`
	VerifiedBy               string                          `json:"verified_by,omitempty"`
	UnexcludedAlternative    string                          `json:"unexcluded_alternative,omitempty"`
	SinceEventID             string                          `json:"since_event_id,omitempty"`
	SinceVersion             int                             `json:"since_version,omitempty"`
	Entity                   string                          `json:"entity,omitempty"`
	IssueID                  string                          `json:"issue_id,omitempty"`
	Metric                   string                          `json:"metric,omitempty"`
	Device                   string                          `json:"device,omitempty"`
	Aggregation              string                          `json:"aggregation,omitempty"`
	StepSeconds              int                             `json:"step_seconds,omitempty"`
	TraceID                  string                          `json:"trace_id,omitempty"`
	AgentID                  string                          `json:"agent_id,omitempty"`
	Question                 string                          `json:"question,omitempty"`
	ErrorCode                string                          `json:"error_code,omitempty"`
	SoftwareVersion          string                          `json:"software_version,omitempty"`
	ConfigKey                string                          `json:"config_key,omitempty"`
	BaselineArchiveID        string                          `json:"baseline_archive_id,omitempty"`
	BaselineFile             string                          `json:"baseline_file,omitempty"`
	Mode                     string                          `json:"mode,omitempty"`
	MissingType              string                          `json:"missing_type,omitempty"`
	TargetNode               string                          `json:"target_node,omitempty"`
	TargetIdentifier         string                          `json:"target_identifier,omitempty"`
	TimeWindow               string                          `json:"time_window,omitempty"`
	Reason                   string                          `json:"reason,omitempty"`
	HypothesisID             string                          `json:"hypothesis_id,omitempty"`
	SuggestedReadOnlyCommand string                          `json:"suggested_read_only_command,omitempty"`
	Items                    []json.RawMessage               `json:"items,omitempty"`
	Dest                     string                          `json:"dest,omitempty"`
	Command                  string                          `json:"command,omitempty"`
	WorkDir                  string                          `json:"work_dir,omitempty"`
	TimeoutSec               int                             `json:"timeout_sec,omitempty"`
	MaxBytes                 int                             `json:"max_bytes,omitempty"`
	ImageID                  string                          `json:"image_id,omitempty"`
}

func UnwrapToolParams(data []byte) []byte {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(data, &raw); err != nil {
		return data
	}
	var paramsRaw json.RawMessage
	if p, ok := raw["params"]; ok {
		paramsRaw = p
		delete(raw, "params")
	} else if p, ok := raw["parameters"]; ok {
		paramsRaw = p
		delete(raw, "parameters")
	}
	if paramsRaw != nil {
		var inner map[string]json.RawMessage
		if err := json.Unmarshal(paramsRaw, &inner); err == nil {
			for k, v := range inner {
				if _, exists := raw[k]; !exists {
					raw[k] = v
				}
			}
			reencoded, err := json.Marshal(raw)
			if err == nil {
				return reencoded
			}
		}
	}
	return data
}

// Unknown parameters must be reported, rather than silently turning a model's
// misspelled filter into a wider/default search.
func (r *ToolRequest) UnmarshalJSON(data []byte) error {
	data = UnwrapToolParams(data)
	type wire ToolRequest
	var decoded wire
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&decoded); err != nil {
		return err
	}
	if definition := FindTool(ToolCatalog(), decoded.Name); definition != nil {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(data, &fields); err != nil {
			return err
		}
		for key := range fields {
			if key != "name" {
				if _, ok := definition.Parameters[key]; !ok {
					return fmt.Errorf("parameter %q is not supported by %s; use list_tools query=%s", key, decoded.Name, decoded.Name)
				}
			}
		}
	}
	*r = ToolRequest(decoded)
	return nil
}
