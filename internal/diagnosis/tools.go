package diagnosis

import (
	"strings"

	"dist-log-analyzer/internal/model"
)

// ToolDefinition is sent by the Manager rather than inferred from the daemon's
// installed version. Examples are tool objects inside Execute's JSON envelope.
type ToolDefinition struct {
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Parameters  map[string]string `json:"parameters"`
	Example     *ToolRequest      `json:"example,omitempty"`
}

// Preserve exact parameters in task context without duplicating verbose
// examples and descriptions on every model turn. list_tools can expand one.
func CompactToolCatalog(catalog []ToolDefinition) []ToolDefinition {
	out := append([]ToolDefinition{}, catalog...)
	for n := range out {
		out[n].Example = nil
		out[n].Description = strings.SplitN(out[n].Description, ". ", 2)[0]
	}
	return out
}

func ToolCatalog() []ToolDefinition {
	return []ToolDefinition{
		{"list_tools", "Discover Manager-supported tools and exact parameters. All file paths are relative to this job's archive; never daemon/Manager/Worker OS paths. Component experts see their assigned files; SRE sees the workflow union. No filesystem shell tools are needed.", map[string]string{"query": "optional exact tool name; use this to expand one tool's full help"}, &ToolRequest{Name: "list_tools", Query: "global_search"}},
		{"list_component_logs", "List assigned file paths (legacy API); prefer paged list_directory/find_files for large scopes.", map[string]string{}, &ToolRequest{Name: "list_component_logs"}},
		{"list_directory", "Browse authorized archive directory entries. Directories are derived only from permitted files; no hidden sibling names. Returns entries,total,next_offset,has_more and scope.", map[string]string{"path": "optional relative directory, default root", "recursive": "boolean, default false", "offset": "integer >=0", "limit": "1..200, default 100"}, &ToolRequest{Name: "list_directory", Path: "", Limit: 100}},
		{"find_files", "Find files by glob against relative path or basename, optionally restricted to a directory. * and ? use Go path.Match (no **); query is a literal path substring. Results are paged metadata, not content.", map[string]string{"path": "optional relative directory", "pattern": "optional glob, e.g. *.log", "query": "optional literal path substring", "case_sensitive": "boolean default false", "offset": "integer >=0", "limit": "1..200, default 100"}, &ToolRequest{Name: "find_files", Pattern: "*.log", Limit: 100}},
		{"search_logs", "Search file content. Omitting file searches every authorized file in batches; query is content, never a filename. Returns registered evidence, search totals and explicit pagination/coverage. Empty query/terms defaults to warning/error samples.", searchParameters(), &ToolRequest{Name: "search_logs", Query: "timeout", Page: 1}},
		{"global_search", "Global keyword search across the issue's entire authorized scope (SRE: workflow components). Same parameters/results as search_logs. Follow page/next_page within a batch and next_file_offset across batches. Global does not grant access to other components or archives.", searchParameters(), &ToolRequest{Name: "global_search", Terms: []string{"disk", "timeout"}, Operator: "AND", Page: 1}},
		{"read_log_context", "Read up to 100 original lines and register evidence. Start at returned next_start_line while has_more. No time filtering of this physical line window.", map[string]string{"file": "required exact relative path from directory/search", "start_line": "required integer 1..10000000", "line_count": "1..100, default 100"}, &ToolRequest{Name: "read_log_context", File: "storage.log", StartLine: 1, LineCount: 50}},
		{"get_log_statistics", "Noise-filtered file scan with platform coverage/truncation statistics and evidence samples; inspect before concluding health from absent warnings.", map[string]string{"file": "required authorized file"}, &ToolRequest{Name: "get_log_statistics", File: "storage.log"}},
		{"compare_files", "Exact line diff of two bounded windows (including config files). Returns equal/add/remove operations referencing registered left/right evidence and physical line numbers. Equality proves only these windows; has_more signals unread content. Requires owner's diff permission.", map[string]string{"file": "required left authorized file", "file_b": "required right authorized file", "start_line": "default 1", "start_line_b": "default 1", "line_count": "1..100, default 100"}, &ToolRequest{Name: "compare_files", File: "node-a/storage.log", FileB: "node-b/storage.log", StartLine: 1, StartLineB: 1, LineCount: 100}},
		{"compare_time_ranges", "Run existing log-pattern/time-range diff engine on one authorized file; includes anomaly and configuration analysis. Report is bounded; use evidence samples to verify differences. Requires diff permission. Time windows must stay within job window when configured.", map[string]string{"file": "required authorized file", "start_time": "left start", "end_time": "left end; at least one left bound required", "start_time_b": "right start", "end_time_b": "right end; at least one right bound required"}, &ToolRequest{Name: "compare_time_ranges", File: "storage.log", StartTime: "2026-10-20 09:00:00", EndTime: "2026-10-20 10:00:00", StartTimeB: "2026-10-20 10:00:00", EndTimeB: "2026-10-20 11:00:00"}},
		{"compare_scopes", "Existing anomaly/template/configuration diff between two directory scopes in this archive. Every file under BOTH directories must be authorized; mixed unauthorized scopes are rejected. Requires diff permission. No cross-archive access.", map[string]string{"path": "required left relative directory (root allowed if fully authorized)", "path_b": "required right relative directory"}, &ToolRequest{Name: "compare_scopes", Path: "node-a", PathB: "node-b"}},
		{"read_evidence", "Read a registered evidence item shared within this job.", map[string]string{"evidence_id": "required platform evidence ID"}, &ToolRequest{Name: "read_evidence", EvidenceID: "ev-..."}},
		{"find_evidence", "Search registered platform evidence by file, query content, entity, collecting issue, or time range. Paged results strictly scoped to authorized files.", map[string]string{"file": "optional relative path substring or exact path", "query": "optional content keyword", "entity": "optional entity name/ID in log or file", "issue_id": "optional collecting issue ID", "start_time": "optional lower time bound", "end_time": "optional upper time bound", "offset": "integer >=0, default 0", "limit": "1..100, default 20"}, &ToolRequest{Name: "find_evidence", Query: "error", Limit: 20}},
		{"get_analysis_coverage", "Get scan and analysis coverage statistics for authorized files and time windows, including lines scanned, sample counts, truncation, noise filtering, and unanalyzed files. Unhit != healthy.", map[string]string{"file": "optional authorized file filter", "path": "optional directory prefix", "offset": "integer >=0, default 0", "limit": "1..100, default 50"}, &ToolRequest{Name: "get_analysis_coverage", Limit: 50}},
		{"list_collaborators", "Current component/SRE issue IDs, expert roles and statuses; roles grant no permissions.", map[string]string{}, &ToolRequest{Name: "list_collaborators"}},
		{"list_specialists", "List configured specialist agents, domain expertise, assigned components, and runtime availability. Use this to discover valid agent IDs before spawn_specialist_inquiry.", map[string]string{}, &ToolRequest{Name: "list_specialists"}},
		{"read_collaboration", "Read up to 12 related request/reply/unavailable messages. Follow next_sequence while has_more; start at 0 if task.collaboration.earlier_messages is true.", map[string]string{"after_sequence": "integer >=0, default 0"}, &ToolRequest{Name: "read_collaboration"}},
		{"request_verification", "Create an authorized verification child. Submit an interim result and memory to yield this run; the same issue/session resumes after replies. Never hold the runtime slot while waiting.", map[string]string{"verification": "object {request_id?: stable retry key, target_issue_id?: component issue ID, target_component?: component name, question: falsifiable question, evidence_ids?: registered IDs}; target ID or component required"}, &ToolRequest{Name: "request_verification", Verification: &model.DiagnosisFollowup{TargetIssueID: "issue-from-collaborators", Question: "Does independent evidence support the observed failure order?"}}},
		{"read_blackboard", "Read incident blackboard events and hypotheses with pagination and incremental filtering.", map[string]string{"since_event_id": "optional event ID cursor for incremental read", "since_version": "optional integer hypothesis version cursor", "component": "optional component filter", "status": "optional hypothesis status filter", "offset": "integer >=0, default 0", "limit": "1..200, default 50"}, &ToolRequest{Name: "read_blackboard", Limit: 50}},
		{"post_blackboard_event", "Post chronological factual event to blackboard. Requires at least one platform evidence ID (anti-hallucination). Event time must reflect incident clock, not posting time.", map[string]string{"event_time": "optional log clock or incident time (keep empty if unknown)", "timestamp": "legacy alias for event_time", "source": "required component or probe source", "summary": "required factual summary", "evidence_ids": "required registered platform evidence IDs (at least 1)"}, &ToolRequest{Name: "post_blackboard_event", Source: "storage", Summary: "Disk I/O timeout detected", EvidenceIDs: []string{"ev-..."}}},
		{"post_blackboard_hypothesis", "Post or update hypothesis on blackboard. Evidence IDs must be registered. Verified status requires supporting evidence, unexcluded alternative analysis if counter-evidence exists, and records verifier.", map[string]string{"id": "optional existing hypothesis ID to update", "version": "optional expected current version for conflict check", "parent_id": "optional parent hypothesis ID", "statement": "required hypothesis statement", "component": "required component name", "status": "proposed, verified, refuted, or insufficient", "confidence": "0.0..1.0 confidence score", "evidence_ids": "platform evidence IDs", "counter_evidence_ids": "counter evidence IDs", "unexcluded_alternative": "unexcluded alternatives or counter-evidence analysis", "verified_by": "optional verifier agent ID"}, &ToolRequest{Name: "post_blackboard_hypothesis", Component: "storage", Statement: "Slow disk caused queue overflow", Status: "verified", Confidence: 0.9, EvidenceIDs: []string{"ev-..."}, VerifiedBy: "storage-expert"}},
		{"spawn_specialist_inquiry", "Recruit a specialist agent for ad-hoc inquiry. Target specialist must exist in catalog.", map[string]string{"agent_id": "required registered specialist agent ID", "component": "required target component", "question": "required falsifiable question", "evidence_ids": "optional array of registered evidence IDs"}, &ToolRequest{Name: "spawn_specialist_inquiry", AgentID: "network-expert", Component: "Network", Question: "Were TCP retransmissions observed during the same interval?"}},
		{"list_metrics", "List available metric series across authorized files (e.g. iostat, mpstat, meminfo, sar_dev). Returns metric names, units, devices, and sampling intervals.", map[string]string{}, &ToolRequest{Name: "list_metrics"}},
		{"query_metrics", "Query time-series metric values from an authorized metric file. Supports aggregation (avg, max, min, raw), device filtering, and interval gaps.", map[string]string{"file": "required authorized metric file", "metric": "required metric name, e.g. %util, r_await, usr", "device": "optional device or core filter", "start_time": "optional lower time bound", "end_time": "optional upper time bound", "aggregation": "avg (default), max, min, or raw", "limit": "1..500, default 100"}, &ToolRequest{Name: "query_metrics", File: "iostat.log", Metric: "%util", Limit: 100}},
		{"resolve_entity", "Resolve relationships between nodes, IPs, processes, OSDs, devices, and files. Preserves 1-to-many ambiguity and evidence basis within authorized scope.", map[string]string{"entity": "required entity identifier (node name, IP, OSD ID, device, process)"}, &ToolRequest{Name: "resolve_entity", Entity: "osd.1"}},
		{"query_event_timeline", "Query chronological events across authorized files with normalized UTC time, raw time, timezone, and clock offset uncertainty.", map[string]string{"query": "optional keyword filter", "file": "optional authorized file", "start_time": "optional lower time bound", "end_time": "optional upper time bound", "level": "ALL (default), WARN, ERROR, CRITICAL", "offset": "integer >=0, default 0", "limit": "1..200, default 50"}, &ToolRequest{Name: "query_event_timeline", Level: "ERROR", Limit: 50}},
		{"trace_request", "Trace request ID, trace ID, or op ID lifecycle across authorized files. Aggregates stages, latency, retries, failures, and evidence references.", map[string]string{"trace_id": "required trace, request, or operation ID", "offset": "integer >=0, default 0", "limit": "1..100, default 50"}, &ToolRequest{Name: "trace_request", TraceID: "req-123", Limit: 50}},
	}
}

func searchParameters() map[string]string {
	return map[string]string{"query": "literal keyword or regex, max 256 bytes", "terms": "up to 8 keywords; overrides query", "operator": "AND (default) or OR", "is_regex": "boolean default false; Go RE2 syntax", "case_sensitive": "boolean default false", "whole_word": "boolean default false", "level": "ALL (default), DEBUG, INFO, WARN, ERROR, CRITICAL, FATAL", "file": "optional exact authorized path; omit for global search", "page": "integer 1..1000, default 1", "limit": "1..20, default 20", "file_offset": "next_file_offset from previous batch, default 0; max 512 files per batch", "start_time": "optional lower time bound (default job start)", "end_time": "optional upper time bound (default job end)"}
}

func FindTool(catalog []ToolDefinition, name string) *ToolDefinition {
	for n := range catalog {
		if catalog[n].Name == name {
			return &catalog[n]
		}
	}
	return nil
}
