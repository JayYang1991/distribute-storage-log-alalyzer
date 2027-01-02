package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

const mcpProtocolVersion = "2025-03-26"

type mcpRPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type mcpToolDef struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description"`
	InputSchema map[string]interface{} `json:"inputSchema"`
}

func mcpToolDefinitions() []mcpToolDef {
	base := []mcpToolDef{
		{
			Name:        "search_tasks",
			Description: "Search squad, solo, and diagnosis tasks with optional compact projection and field selection.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"q":          map[string]interface{}{"type": "string"},
					"status":     map[string]interface{}{"type": "string"},
					"kind":       map[string]interface{}{"type": "string", "enum": []string{"all", "squad", "solo", "diagnosis"}},
					"squad_id":   map[string]interface{}{"type": "string"},
					"agent_id":   map[string]interface{}{"type": "string"},
					"archive_id": map[string]interface{}{"type": "string"},
					"compact":    map[string]interface{}{"type": "boolean"},
					"fields":     map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"limit":      map[string]interface{}{"type": "integer"},
					"offset":     map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "get_task",
			Description: "Fetch a task by job ID including direct-open share links web_url and report_url (optional compact=true omits full events/messages/config).",
			InputSchema: map[string]interface{}{
				"type":       "object",
				"required":   []string{"job_id"},
				"properties": map[string]interface{}{"job_id": map[string]interface{}{"type": "string"}, "compact": map[string]interface{}{"type": "boolean"}},
			},
		},
		{
			Name:        "get_task_result",
			Description: "Fetch structured, bounded deliverable (summary, verdict, root cause, final report, acceptance checks, evidence, stages, blocking questions, plus direct-open share links web_url and report_url) for a task.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"job_id"},
				"properties": map[string]interface{}{
					"job_id":           map[string]interface{}{"type": "string"},
					"max_report_chars": map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "wait_for_task",
			Description: "Long-poll until a task reaches done, failed, cancelled, or blocked (1..55s timeout), returning its structured result.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"job_id"},
				"properties": map[string]interface{}{
					"job_id":      map[string]interface{}{"type": "string"},
					"timeout_sec": map[string]interface{}{"type": "integer", "minimum": 1, "maximum": 55},
				},
			},
		},
		{
			Name:        "list_task_runs",
			Description: "List flattened execution runs across all stages of a task.",
			InputSchema: map[string]interface{}{
				"type":       "object",
				"required":   []string{"job_id"},
				"properties": map[string]interface{}{"job_id": map[string]interface{}{"type": "string"}},
			},
		},
		{
			Name:        "upload_task_artifact",
			Description: "Upload and bind a generated file artifact (report, script, CSV/JSON, etc.) to a task, returning download_url and share_download_url.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"job_id", "filename", "content"},
				"properties": map[string]interface{}{
					"job_id":           map[string]interface{}{"type": "string"},
					"filename":         map[string]interface{}{"type": "string"},
					"description":      map[string]interface{}{"type": "string", "description": "Purpose of the generated file shown in UI and IM chat"},
					"file_type":        map[string]interface{}{"type": "string"},
					"content":          map[string]interface{}{"type": "string"},
					"content_encoding": map[string]interface{}{"type": "string", "enum": []string{"utf-8", "base64"}},
				},
			},
		},
		{
			Name:        "get_run_messages",
			Description: "Inspect chronological events, collaboration messages, and run outputs for a task.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"job_id"},
				"properties": map[string]interface{}{
					"job_id":   map[string]interface{}{"type": "string"},
					"issue_id": map[string]interface{}{"type": "string"},
					"run_id":   map[string]interface{}{"type": "string"},
					"limit":    map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "create_squad_task",
			Description: "Create and enqueue a new multi-agent squad task with optional idempotency key and HMAC webhook callback.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"title", "squad_id"},
				"properties": map[string]interface{}{
					"title":                   map[string]interface{}{"type": "string"},
					"description":             map[string]interface{}{"type": "string"},
					"squad_id":                map[string]interface{}{"type": "string"},
					"archive_id":              map[string]interface{}{"type": "string"},
					"workflow_type":           map[string]interface{}{"type": "string", "enum": []string{"generic", "diagnostic"}},
					"priority":                map[string]interface{}{"description": "0..3 or low/normal/high/urgent"},
					"window_start":            map[string]interface{}{"type": "string"},
					"window_end":              map[string]interface{}{"type": "string"},
					"enable_logkb_pre_triage": map[string]interface{}{"type": "boolean"},
					"extra_skill_ids":         map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"dispatch_mode":           map[string]interface{}{"type": "string", "enum": []string{"leader_free", "blueprint_seed", "blueprint_strict"}},
					"stage_preset_id":         map[string]interface{}{"type": "string"},
					"require_agents":          map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"exclude_agents":          map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"target_components":       map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"idempotency_key":         map[string]interface{}{"type": "string"},
					"callback_url":            map[string]interface{}{"type": "string"},
					"callback_secret":         map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "create_solo_task",
			Description: "Create and enqueue a direct single-agent solo task with optional idempotency key and HMAC webhook callback.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"title", "agent_id"},
				"properties": map[string]interface{}{
					"title":                   map[string]interface{}{"type": "string"},
					"description":             map[string]interface{}{"type": "string"},
					"agent_id":                map[string]interface{}{"type": "string"},
					"archive_id":              map[string]interface{}{"type": "string"},
					"priority":                map[string]interface{}{"description": "0..3 or low/normal/high/urgent"},
					"window_start":            map[string]interface{}{"type": "string"},
					"window_end":              map[string]interface{}{"type": "string"},
					"enable_logkb_pre_triage": map[string]interface{}{"type": "boolean"},
					"extra_skill_ids":         map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"idempotency_key":         map[string]interface{}{"type": "string"},
					"callback_url":            map[string]interface{}{"type": "string"},
					"callback_secret":         map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "send_solo_turn",
			Description: "Send a follow-up conversational turn to an existing single-agent solo task.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"job_id", "message"},
				"properties": map[string]interface{}{
					"job_id":        map[string]interface{}{"type": "string"},
					"message":       map[string]interface{}{"type": "string"},
					"reset_session": map[string]interface{}{"type": "boolean"},
				},
			},
		},
		{
			Name:        "post_task_comment",
			Description: "Post human guidance or discussion comment onto a task (supports @username mentions).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"job_id", "content"},
				"properties": map[string]interface{}{
					"job_id":   map[string]interface{}{"type": "string"},
					"issue_id": map[string]interface{}{"type": "string"},
					"content":  map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "cancel_task",
			Description: "Cancel an active task.",
			InputSchema: map[string]interface{}{
				"type":       "object",
				"required":   []string{"job_id"},
				"properties": map[string]interface{}{"job_id": map[string]interface{}{"type": "string"}},
			},
		},
		{
			Name:        "rerun_task",
			Description: "Retry or resume a squad or solo task with optional guidance.",
			InputSchema: map[string]interface{}{
				"type":       "object",
				"required":   []string{"job_id"},
				"properties": map[string]interface{}{"job_id": map[string]interface{}{"type": "string"}, "guidance": map[string]interface{}{"type": "string"}},
			},
		},
		{
			Name:        "regenerate_task_report",
			Description: "Regenerate the formal report for a completed (done) diagnosis job by invoking its bound reporter agent (or deterministic rerender). Strictly read-only on diagnosis conclusions; never triggers re-diagnosis.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"job_id"},
				"properties": map[string]interface{}{
					"job_id":            map[string]interface{}{"type": "string"},
					"format":            map[string]interface{}{"type": "string", "enum": []string{"docx", "md", "html"}},
					"reporter_agent_id": map[string]interface{}{"type": "string", "description": "Optional explicit reporter agent ID override"},
					"mode":              map[string]interface{}{"type": "string", "enum": []string{"reporter", "rerender"}, "description": "reporter (default) re-invokes reporter agent; rerender deterministically re-renders existing markdown"},
				},
			},
		},
		{
			Name:        "send_task_report",
			Description: "Send an existing formal report file of a completed (done) task directly into the current IM chat (hydrating deterministically on demand if needed; never triggers re-diagnosis). Outside IM sessions, ensures the report artifact exists and returns its download links.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"job_id"},
				"properties": map[string]interface{}{
					"job_id": map[string]interface{}{"type": "string"},
					"format": map[string]interface{}{"type": "string", "enum": []string{"docx", "md", "html"}},
				},
			},
		},
		{
			Name:        "escalate_solo_task",
			Description: "Escalate an existing standalone Solo task into a full multi-agent Squad diagnosis task (preserving history and archive binding).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"job_id"},
				"properties": map[string]interface{}{
					"job_id":   map[string]interface{}{"type": "string"},
					"squad_id": map[string]interface{}{"type": "string", "description": "Optional target squad ID"},
					"guidance": map[string]interface{}{"type": "string", "description": "Optional extra instruction for the squad"},
				},
			},
		},
		{
			Name:        "steer_task",
			Description: "Dynamically steer a squad diagnosis task with new clues/guidance, optionally preempting the active stage or injecting a targeted member agent stage.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"job_id", "guidance"},
				"properties": map[string]interface{}{
					"job_id":          map[string]interface{}{"type": "string"},
					"guidance":        map[string]interface{}{"type": "string"},
					"stage_id":        map[string]interface{}{"type": "string", "description": "Optional target stage/issue ID (defaults to root/leader issue)"},
					"preempt":         map[string]interface{}{"type": "boolean", "description": "Interrupt active run on target stage before applying guidance"},
					"target_agent_id": map[string]interface{}{"type": "string", "description": "Optional member agent ID to inject as a new targeted stage"},
				},
			},
		},
		{
			Name:        "list_agents_and_squads",
			Description: "List agents and squads visible to the authenticated user (including A2A policies).",
			InputSchema: map[string]interface{}{"type": "object"},
		},
		{
			Name:        "get_system_health",
			Description: "Inspect platform version, HA role/mode, online cluster nodes, diagnosis runtimes, executors, and active job counts.",
			InputSchema: map[string]interface{}{"type": "object"},
		},
		{
			Name:        "export_system_config",
			Description: "Export full user-defined system configuration backup (v2, including rules, scripts, version rules, autopilots, squad templates, diagnosis config, AI config, and chat gateway). Defaults to masked mode; encrypted mode requires password (>=6 chars). Requires admin or user:export permission.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"mode":     map[string]interface{}{"type": "string", "enum": []string{"masked", "encrypted"}, "description": "masked (default) or encrypted"},
					"password": map[string]interface{}{"type": "string", "description": "Encryption passphrase (>=6 chars) required when mode=encrypted"},
				},
			},
		},
		{
			Name:        "import_system_config",
			Description: "Validate (dry_run=true) or restore a v2 full_system_config backup package (plaintext backup or encrypted envelope + password). Requires admin role.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"backup":   map[string]interface{}{"type": "object", "description": "v2 FullConfigBackupPackage object"},
					"envelope": map[string]interface{}{"type": "object", "description": "Encrypted BackupEnvelope object"},
					"password": map[string]interface{}{"type": "string", "description": "Decryption passphrase when envelope is provided"},
					"dry_run":  map[string]interface{}{"type": "boolean", "description": "If true, validate and return summary without writing changes"},
				},
			},
		},
		{
			Name:        "list_archives",
			Description: "List accessible log archives with optional tag, keyword, status filters and pagination.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"tag":     map[string]interface{}{"type": "string"},
					"keyword": map[string]interface{}{"type": "string"},
					"status":  map[string]interface{}{"type": "string"},
					"limit":   map[string]interface{}{"type": "integer"},
					"offset":  map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "get_archive",
			Description: "Get metadata, detected software versions, and compact rule report summary for an archive.",
			InputSchema: map[string]interface{}{
				"type":       "object",
				"required":   []string{"archive_id"},
				"properties": map[string]interface{}{"archive_id": map[string]interface{}{"type": "string"}},
			},
		},
		{
			Name:        "list_archive_files",
			Description: "List files inside a ready log archive with optional substring/glob pattern filter.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"archive_id"},
				"properties": map[string]interface{}{
					"archive_id": map[string]interface{}{"type": "string"},
					"pattern":    map[string]interface{}{"type": "string"},
					"limit":      map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "list_archive_chat_media",
			Description: "List group chat images/screenshots bundled inside a log archive (_chat_context/images/), including image_id, original_name, sender, sent_at, context_text, and vision_summary.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"archive_id"},
				"properties": map[string]interface{}{
					"archive_id": map[string]interface{}{"type": "string"},
					"limit":      map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "get_archive_report",
			Description: "Fetch the automated rule diagnosis report for an archive, optionally filtered by severity.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"archive_id"},
				"properties": map[string]interface{}{
					"archive_id": map[string]interface{}{"type": "string"},
					"severity":   map[string]interface{}{"type": "string"},
					"limit":      map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "search_logs",
			Description: "Search logs inside an archive by keyword, terms, regex, level, file path, and time window.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"archive_id"},
				"properties": map[string]interface{}{
					"archive_id":     map[string]interface{}{"type": "string"},
					"keyword":        map[string]interface{}{"type": "string"},
					"terms":          map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"operator":       map[string]interface{}{"type": "string", "enum": []string{"AND", "OR"}},
					"file_path":      map[string]interface{}{"type": "string"},
					"file_paths":     map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"is_regex":       map[string]interface{}{"type": "boolean"},
					"case_sensitive": map[string]interface{}{"type": "boolean"},
					"whole_word":     map[string]interface{}{"type": "boolean"},
					"level":          map[string]interface{}{"type": "string"},
					"start_time":     map[string]interface{}{"type": "string"},
					"end_time":       map[string]interface{}{"type": "string"},
					"limit":          map[string]interface{}{"type": "integer"},
					"offset":         map[string]interface{}{"type": "integer"},
					"context_lines":  map[string]interface{}{"type": "integer"},
					"group_by_file":  map[string]interface{}{"type": "boolean"},
				},
			},
		},
		{
			Name:        "read_log_lines",
			Description: "Read a bounded slice of lines from a specific log file inside an archive.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"archive_id", "path"},
				"properties": map[string]interface{}{
					"archive_id": map[string]interface{}{"type": "string"},
					"path":       map[string]interface{}{"type": "string"},
					"start_line": map[string]interface{}{"type": "integer"},
					"limit":      map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "read_log_by_time",
			Description: "Read log lines centered on a target timestamp inside a specific file of an archive.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"archive_id", "path", "timestamp"},
				"properties": map[string]interface{}{
					"archive_id": map[string]interface{}{"type": "string"},
					"path":       map[string]interface{}{"type": "string"},
					"timestamp":  map[string]interface{}{"type": "string"},
					"query":      map[string]interface{}{"type": "string"},
					"window_sec": map[string]interface{}{"type": "integer"},
					"limit":      map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "compare_archives",
			Description: "Run baseline differential comparison between two archives (new errors, new/surging templates, file diffs).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"archive_id_a", "archive_id_b"},
				"properties": map[string]interface{}{
					"archive_id_a": map[string]interface{}{"type": "string"},
					"sub_path_a":   map[string]interface{}{"type": "string"},
					"archive_id_b": map[string]interface{}{"type": "string"},
					"sub_path_b":   map[string]interface{}{"type": "string"},
					"log_levels":   map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
				},
			},
		},
		{
			Name:        "search_logkb",
			Description: "Hybrid template/lexical/vector search across loaded LogKB source knowledge bundles.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"query"},
				"properties": map[string]interface{}{
					"query":     map[string]interface{}{"type": "string"},
					"component": map[string]interface{}{"type": "string"},
					"top_k":     map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "list_autopilots",
			Description: "List scheduled and webhook autopilots accessible to the authenticated user.",
			InputSchema: map[string]interface{}{"type": "object"},
		},
		{
			Name:        "trigger_autopilot",
			Description: "Manually trigger an autopilot with an optional payload.",
			InputSchema: map[string]interface{}{
				"type":       "object",
				"required":   []string{"id"},
				"properties": map[string]interface{}{"id": map[string]interface{}{"type": "string"}, "payload": map[string]interface{}{"type": "string"}},
			},
		},
		{
			Name:        "list_inbox",
			Description: "List inbox notifications for the authenticated user.",
			InputSchema: map[string]interface{}{
				"type":       "object",
				"properties": map[string]interface{}{"status": map[string]interface{}{"type": "string"}, "limit": map[string]interface{}{"type": "integer"}},
			},
		},
		{
			Name:        "answer_blocking_question",
			Description: "Submit structured answers or guidance to resume a blocked task.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"job_id"},
				"properties": map[string]interface{}{
					"job_id":   map[string]interface{}{"type": "string"},
					"guidance": map[string]interface{}{"type": "string"},
					"answers": map[string]interface{}{
						"type": "array",
						"items": map[string]interface{}{
							"type": "object",
							"properties": map[string]interface{}{
								"id":     map[string]interface{}{"type": "string"},
								"prompt": map[string]interface{}{"type": "string"},
								"values": map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
							},
						},
					},
				},
			},
		},
		{
			Name:        "im_get_context",
			Description: "Fetch sanitized group chat messages or a specific quoted message (falls back to live bridge RPC when refresh_from_bridge=true or message_id is set).",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"channel":             map[string]interface{}{"type": "string"},
					"group_id":            map[string]interface{}{"type": "string"},
					"message_id":          map[string]interface{}{"type": "string"},
					"window_minutes":      map[string]interface{}{"type": "integer"},
					"limit":               map[string]interface{}{"type": "integer"},
					"keyword":             map[string]interface{}{"type": "string"},
					"refresh_from_bridge": map[string]interface{}{"type": "boolean"},
				},
			},
		},
		{
			Name:        "reset_chat_session",
			Description: "Reset persisted conversation memory, rolling summary, and active context pointers for the current IM group/direct chat or topic thread (does NOT delete archives or diagnosis jobs).",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"channel":   map[string]interface{}{"type": "string", "description": "Optional IM channel (defaults to current IM session channel; admin only outside IM)."},
					"group_id":  map[string]interface{}{"type": "string", "description": "Optional group or direct chat ID (defaults to current IM session group_id; non-admin cannot target another session)."},
					"thread_id": map[string]interface{}{"type": "string", "description": "Optional topic thread ID (defaults to current IM session thread_id)."},
				},
			},
		},
		{
			Name:        "im_list_files",
			Description: "List candidate files from the current IM group context (or via live bridge RPC), annotated with uploadability and dedup status.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"channel":             map[string]interface{}{"type": "string"},
					"group_id":            map[string]interface{}{"type": "string"},
					"only_uploadable":     map[string]interface{}{"type": "boolean"},
					"refresh_from_bridge": map[string]interface{}{"type": "boolean"},
				},
			},
		},
		{
			Name:        "im_trigger_upload",
			Description: "Asynchronously trigger streaming upload of referenced IM log archives (performs RBAC, quota, allowlist, and dedup checks immediately without blocking).",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"target_ref_ids"},
				"properties": map[string]interface{}{
					"target_ref_ids":     map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"merge_archives":     map[string]interface{}{"type": "boolean"},
					"tags":               map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"remark":             map[string]interface{}{"type": "string"},
					"software_version":   map[string]interface{}{"type": "string"},
					"incident_summary":   map[string]interface{}{"type": "string"},
					"follow_up_mode":     map[string]interface{}{"type": "string", "description": "Optional async pipeline mode after upload: report | solo | squad"},
					"follow_up_squad_id": map[string]interface{}{"type": "string"},
					"follow_up_agent_id": map[string]interface{}{"type": "string"},
					"follow_up_title":    map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "submit_chat_pipeline",
			Description: "Submit a durable event-driven IM pipeline (upload -> report/diagnosis -> outbound reply/webhook). IMPORTANT: For new uploads, you MUST call im_trigger_upload first to emit the bridge upload action and obtain a cact- upload_action_id (do NOT pass a ref_id). Returns immediately without blocking the executor timeout.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"preset":              map[string]interface{}{"type": "string", "description": "upload_and_report | upload_and_solo | upload_and_squad | upload_report_and_escalate"},
					"archive_ids":         map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
					"upload_action_id":    map[string]interface{}{"type": "string", "description": "MUST be the cact-... action_id returned by im_trigger_upload; NEVER pass an im_list_files ref_id (f-...)."},
					"squad_id":            map[string]interface{}{"type": "string"},
					"agent_id":            map[string]interface{}{"type": "string"},
					"title":               map[string]interface{}{"type": "string"},
					"description":         map[string]interface{}{"type": "string"},
					"workflow_type":       map[string]interface{}{"type": "string"},
					"webhook_url":         map[string]interface{}{"type": "string"},
					"group_id":            map[string]interface{}{"type": "string"},
					"thread_id":           map[string]interface{}{"type": "string"},
					"idempotency_key":     map[string]interface{}{"type": "string"},
					"allow_blank_symptom": map[string]interface{}{"type": "boolean", "description": "Set true ONLY when the user explicitly chose skip / full exploratory healthcheck with no specific fault symptom."},
				},
			},
		},
		{
			Name:        "get_chat_pipeline",
			Description: "Get status and step details of a chat pipeline run.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"pipeline_id"},
				"properties": map[string]interface{}{
					"pipeline_id": map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "list_chat_pipelines",
			Description: "List chat pipeline runs visible to the current user.",
			InputSchema: map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"owner":  map[string]interface{}{"type": "string"},
					"status": map[string]interface{}{"type": "string"},
					"limit":  map[string]interface{}{"type": "integer"},
				},
			},
		},
		{
			Name:        "cancel_chat_pipeline",
			Description: "Cancel an active chat pipeline run and its linked diagnosis task.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"pipeline_id"},
				"properties": map[string]interface{}{
					"pipeline_id": map[string]interface{}{"type": "string"},
				},
			},
		},
	}
	return append(base, platformMCPToolDefinitions()...)
}

func mcpPromptDefinitions() []map[string]interface{} {
	return []map[string]interface{}{
		{
			"name":        "triage_archive",
			"description": "Guided rapid triage workflow for a newly uploaded log archive.",
			"arguments": []map[string]interface{}{
				{"name": "archive_id", "description": "Target log archive ID", "required": true},
				{"name": "symptom", "description": "Observed symptom or alert summary", "required": false},
			},
		},
		{
			"name":        "compare_with_baseline",
			"description": "Guided baseline vs. fault archive differential analysis workflow.",
			"arguments": []map[string]interface{}{
				{"name": "archive_id_a", "description": "Healthy baseline archive ID", "required": true},
				{"name": "archive_id_b", "description": "Faulty target archive ID", "required": true},
			},
		},
		{
			"name":        "deep_squad_diagnosis",
			"description": "Dispatch a multi-agent squad diagnosis and monitor its structured deliverable.",
			"arguments": []map[string]interface{}{
				{"name": "squad_id", "description": "Squad ID to execute", "required": true},
				{"name": "archive_id", "description": "Optional log archive ID", "required": false},
				{"name": "symptom", "description": "Incident description", "required": true},
			},
		},
	}
}

func mcpWriteResult(w http.ResponseWriter, id json.RawMessage, result interface{}) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	diagnosisJSON(w, http.StatusOK, map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func mcpWriteError(w http.ResponseWriter, id json.RawMessage, code int, msg string) {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	diagnosisJSON(w, http.StatusOK, map[string]interface{}{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]interface{}{
			"code":    code,
			"message": msg,
		},
	})
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("token") != "" || r.URL.Query().Get("api_token") != "" {
		http.Error(w, "禁止在 URL Query 中传递 Token，必须使用 Authorization: Bearer <token> 请求头", http.StatusUnauthorized)
		return
	}
	var (
		u      *model.User
		imSess *chatEphemeralMCPSession
		err    error
	)
	authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
	rawBearer := ""
	if len(authHdr) >= 7 && strings.EqualFold(authHdr[:7], "Bearer ") {
		rawBearer = strings.TrimSpace(authHdr[7:])
	}
	if strings.HasPrefix(rawBearer, chatEphemeralTokenPrefix) {
		u, imSess, err = s.authenticateChatEphemeralMCPToken(rawBearer)
		if err != nil {
			http.Error(w, err.Error(), http.StatusUnauthorized)
			return
		}
		r = r.WithContext(withChatMCPSession(r.Context(), imSess))
	} else {
		u, err = s.authenticateStrictHeader(r)
		if err != nil {
			http.Error(w, "需要有效登录凭据或个人 API Token", http.StatusUnauthorized)
			return
		}
	}
	if u.Status != "active" || u.Role == "guest" {
		http.Error(w, "无权访问 MCP 接口", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodGet {
		tools := filterMCPToolsForIMSession(mcpToolDefinitions(), u, imSess)
		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"name":            "dist-log-analyzer-mcp",
			"version":         config.DisplayVersion(),
			"protocolVersion": mcpProtocolVersion,
			"transport":       "streamable-http",
			"tools_count":     len(tools),
		})
		return
	}
	if r.Method == http.MethodDelete {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	rawBody, err := io.ReadAll(r.Body)
	if err != nil {
		mcpWriteError(w, nil, -32700, "invalid request body: "+err.Error())
		return
	}
	var req mcpRPCRequest
	if err := json.Unmarshal(rawBody, &req); err != nil {
		mcpWriteError(w, nil, -32700, "parse error: "+err.Error())
		return
	}
	if req.JSONRPC == "" {
		req.JSONRPC = "2.0"
	}

	if strings.HasPrefix(req.Method, "notifications/") {
		w.WriteHeader(http.StatusAccepted)
		return
	}

	switch req.Method {
	case "initialize":
		mcpWriteResult(w, req.ID, map[string]interface{}{
			"protocolVersion": mcpProtocolVersion,
			"capabilities": map[string]interface{}{
				"tools":     map[string]interface{}{},
				"resources": map[string]interface{}{},
				"prompts":   map[string]interface{}{},
			},
			"serverInfo": map[string]interface{}{
				"name":    "dist-log-analyzer",
				"version": config.DisplayVersion(),
			},
		})
	case "ping":
		mcpWriteResult(w, req.ID, map[string]interface{}{})
	case "tools/list":
		mcpWriteResult(w, req.ID, map[string]interface{}{
			"tools": filterMCPToolsForIMSession(mcpToolDefinitions(), u, imSess),
		})
	case "tools/call":
		var params struct {
			Name      string                 `json:"name"`
			Arguments map[string]interface{} `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			mcpWriteError(w, req.ID, -32602, "invalid tools/call params: "+err.Error())
			return
		}
		if !isMCPToolAllowedForIMSession(u, imSess, params.Name) {
			mcpWriteResult(w, req.ID, map[string]interface{}{
				"content": []map[string]interface{}{{"type": "text", "text": fmt.Sprintf("工具 %s 不在当前 IM 会话允许调用的白名单内", params.Name)}},
				"isError": true,
			})
			return
		}
		if imSess != nil {
			imSess.recordToolCall(params.Name)
		}
		res, callErr := s.executeMCPTool(r.Context(), u, params.Name, params.Arguments)
		if callErr != nil {
			mcpWriteResult(w, req.ID, map[string]interface{}{
				"content": []map[string]interface{}{{"type": "text", "text": callErr.Error()}},
				"isError": true,
			})
			return
		}
		encoded, _ := json.Marshal(res)
		mcpWriteResult(w, req.ID, map[string]interface{}{
			"content": []map[string]interface{}{{"type": "text", "text": string(encoded)}},
			"isError": false,
		})
	case "resources/list":
		mcpWriteResult(w, req.ID, map[string]interface{}{
			"resources": []map[string]interface{}{
				{"uri": "analyzer://agents", "name": "Visible Agents", "mimeType": "application/json"},
				{"uri": "analyzer://squads", "name": "Visible Squads", "mimeType": "application/json"},
				{"uri": "analyzer://skills", "name": "Shared Skills", "mimeType": "application/json"},
				{"uri": "analyzer://archives", "name": "Accessible Log Archives", "mimeType": "application/json"},
			},
		})
	case "resources/templates/list":
		mcpWriteResult(w, req.ID, map[string]interface{}{
			"resourceTemplates": []map[string]interface{}{
				{
					"uriTemplate": "analyzer://archives/{archive_id}/report",
					"name":        "Archive Rule Diagnosis Report",
					"description": "Bounded automated diagnosis report for a specific log archive.",
					"mimeType":    "application/json",
				},
				{
					"uriTemplate": "analyzer://tasks/{job_id}/result",
					"name":        "Task Structured Result",
					"description": "Structured deliverable for a squad, solo, or diagnosis job.",
					"mimeType":    "application/json",
				},
			},
		})
	case "resources/read":
		var params struct {
			URI string `json:"uri"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			mcpWriteError(w, req.ID, -32602, "invalid resources/read params")
			return
		}
		var payload interface{}
		switch {
		case params.URI == "analyzer://agents" || params.URI == "analyzer://squads" || params.URI == "analyzer://skills":
			cfg, err := s.store.GetDiagnosisConfig()
			if err != nil {
				mcpWriteError(w, req.ID, -32603, err.Error())
				return
			}
			filtered := diagnosis.FilterDiagnosisConfigForUser(cfg, u)
			switch params.URI {
			case "analyzer://agents":
				payload = filtered.Agents
			case "analyzer://squads":
				payload = filtered.Squads
			case "analyzer://skills":
				payload = filtered.Skills
			}
		case params.URI == "analyzer://archives":
			res, err := s.agentListArchives(u, "", "", "", 50, 0)
			if err != nil {
				mcpWriteError(w, req.ID, -32000, err.Error())
				return
			}
			payload = res
		case strings.HasPrefix(params.URI, "analyzer://archives/") && strings.HasSuffix(params.URI, "/report"):
			id := strings.TrimSuffix(strings.TrimPrefix(params.URI, "analyzer://archives/"), "/report")
			res, err := s.agentGetArchiveReport(u, id, "", 100)
			if err != nil {
				mcpWriteError(w, req.ID, -32000, err.Error())
				return
			}
			payload = res
		case strings.HasPrefix(params.URI, "analyzer://tasks/") && strings.HasSuffix(params.URI, "/result"):
			id := strings.TrimSuffix(strings.TrimPrefix(params.URI, "analyzer://tasks/"), "/result")
			res, err := s.agentGetTaskResult(u, id, 16000)
			if err != nil {
				mcpWriteError(w, req.ID, -32000, err.Error())
				return
			}
			payload = res
		default:
			mcpWriteError(w, req.ID, -32602, "unknown resource URI: "+params.URI)
			return
		}
		encoded, _ := json.Marshal(payload)
		mcpWriteResult(w, req.ID, map[string]interface{}{
			"contents": []map[string]interface{}{
				{"uri": params.URI, "mimeType": "application/json", "text": string(encoded)},
			},
		})
	case "prompts/list":
		mcpWriteResult(w, req.ID, map[string]interface{}{
			"prompts": mcpPromptDefinitions(),
		})
	case "prompts/get":
		var params struct {
			Name      string                 `json:"name"`
			Arguments map[string]interface{} `json:"arguments"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			mcpWriteError(w, req.ID, -32602, "invalid prompts/get params")
			return
		}
		var desc, promptText string
		switch params.Name {
		case "triage_archive":
			arcID := mcpArgString(params.Arguments, "archive_id")
			symptom := mcpArgString(params.Arguments, "symptom")
			desc = "Rapid triage workflow for a log archive."
			promptText = fmt.Sprintf("Perform rapid triage on archive %q (symptom: %q). Steps: 1) Call get_archive and get_archive_report. 2) Call list_archive_files to locate key logs. 3) Call search_logs / read_log_by_time around the earliest fatal/error events. 4) Query search_logkb for matching error templates. Summarize facts, likely root cause, and next actions.", arcID, symptom)
		case "compare_with_baseline":
			a := mcpArgString(params.Arguments, "archive_id_a")
			b := mcpArgString(params.Arguments, "archive_id_b")
			desc = "Baseline differential comparison workflow."
			promptText = fmt.Sprintf("Compare healthy baseline archive %q against faulty archive %q. Call compare_archives, inspect new_fatal_events and surging_templates, then verify top anomalies with read_log_lines or read_log_by_time in archive %q.", a, b, b)
		case "deep_squad_diagnosis":
			sq := mcpArgString(params.Arguments, "squad_id")
			arcID := mcpArgString(params.Arguments, "archive_id")
			symptom := mcpArgString(params.Arguments, "symptom")
			desc = "Multi-agent squad root-cause diagnosis workflow."
			promptText = fmt.Sprintf("Dispatch squad %q for incident %q (archive_id=%q) using create_squad_task (with an idempotency_key). Then call wait_for_task (or poll get_task_result) until completed/blocked, and report the structured verdict, root cause, and evidence.", sq, symptom, arcID)
		default:
			mcpWriteError(w, req.ID, -32602, "unknown prompt: "+params.Name)
			return
		}
		mcpWriteResult(w, req.ID, map[string]interface{}{
			"description": desc,
			"messages": []map[string]interface{}{
				{
					"role":    "user",
					"content": map[string]interface{}{"type": "text", "text": promptText},
				},
			},
		})
	default:
		mcpWriteError(w, req.ID, -32601, "method not found: "+req.Method)
	}
}

func mcpArgString(args map[string]interface{}, key string) string {
	if args == nil {
		return ""
	}
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

func mcpArgStringSlice(args map[string]interface{}, key string) []string {
	if args == nil {
		return nil
	}
	raw, ok := args[key].([]interface{})
	if !ok {
		return nil
	}
	var out []string
	for _, it := range raw {
		if s, ok2 := it.(string); ok2 && strings.TrimSpace(s) != "" {
			out = append(out, strings.TrimSpace(s))
		}
	}
	return out
}

func mcpArgInt(args map[string]interface{}, key string, fallback int) int {
	if args == nil {
		return fallback
	}
	v, ok := args[key]
	if !ok || v == nil {
		return fallback
	}
	switch n := v.(type) {
	case float64:
		return int(n)
	case int:
		return n
	default:
		return fallback
	}
}

func mcpArgBool(args map[string]interface{}, key string) bool {
	if args == nil {
		return false
	}
	b, _ := args[key].(bool)
	return b
}

func mcpArgBoolPtr(args map[string]interface{}, key string) *bool {
	if args == nil {
		return nil
	}
	v, ok := args[key]
	if !ok || v == nil {
		return nil
	}
	b, ok := v.(bool)
	if !ok {
		return nil
	}
	return &b
}

func mcpArgPriority(args map[string]interface{}) int {
	if args == nil {
		return 0
	}
	v, ok := args["priority"]
	if !ok || v == nil {
		return 0
	}
	switch p := v.(type) {
	case float64:
		return int(p)
	case int:
		return p
	case string:
		switch strings.ToLower(strings.TrimSpace(p)) {
		case "low", "p3":
			return 0
		case "normal", "medium", "p2":
			return 1
		case "high", "p1":
			return 2
		case "urgent", "critical", "p0":
			return 3
		}
	}
	return 0
}

func applyChatSessionToTaskReq(ctx context.Context, req *agentCreateTaskRequest) *chatEphemeralMCPSession {
	if req == nil {
		return nil
	}
	sess := chatMCPSessionFromContext(ctx)
	if sess == nil {
		return nil
	}
	if ch := strings.TrimSpace(sess.InboundReq.Channel); ch != "" {
		req.ExternalChannel = ch
	}
	if gid := strings.TrimSpace(sess.InboundReq.GroupID); gid != "" {
		req.ExternalGroupID = gid
	}
	if tid := strings.TrimSpace(sess.InboundReq.ThreadID); tid != "" {
		req.ExternalThreadID = tid
	}
	if mid := strings.TrimSpace(sess.InboundReq.MessageID); mid != "" {
		req.ExternalMessageID = mid
	}
	if req.ExternalChannel != "" || req.ExternalGroupID != "" {
		req.TriggerSource = "chat_gateway"
	}
	return sess
}

func (s *Server) bindChatJobToMCPSession(sess *chatEphemeralMCPSession, u *model.User, job *model.DiagnosisJob) {
	if sess == nil || job == nil {
		return
	}
	bindingID := ""
	ch := strings.TrimSpace(sess.InboundReq.Channel)
	gid := strings.TrimSpace(sess.InboundReq.GroupID)
	if s.store != nil && ch != "" && gid != "" {
		owner := job.Owner
		if owner == "" && u != nil {
			owner = u.Username
		}
		bindingID = diagnosis.ID("cbind-")
		if err := s.store.SaveChatBinding(&model.ChatBindingRecord{
			ID:        bindingID,
			Channel:   ch,
			GroupID:   gid,
			ThreadID:  strings.TrimSpace(sess.InboundReq.ThreadID),
			JobID:     job.ID,
			Owner:     owner,
			CreatedAt: time.Now().UTC(),
		}); err != nil {
			bindingID = ""
		}
	}
	sess.mu.Lock()
	sess.JobID = job.ID
	if bindingID != "" {
		sess.BindingID = bindingID
	}
	sess.mu.Unlock()
}

func (s *Server) executeMCPTool(ctx context.Context, u *model.User, name string, args map[string]interface{}) (res interface{}, err error) {
	if sess := chatMCPSessionFromContext(ctx); sess != nil {
		start := time.Now()
		defer func() {
			s.auditIMMCPToolCall(sess, u, s.effectiveChatGatewayConfig().RoutingMode, name, args, res, err, time.Since(start).Milliseconds())
		}()
	}
	switch name {
	case "search_tasks":
		res, err := s.searchDiagnosisTasks(u, taskSearchOptions{
			Query:     mcpArgString(args, "q"),
			Status:    mcpArgString(args, "status"),
			Kind:      mcpArgString(args, "kind"),
			SquadID:   mcpArgString(args, "squad_id"),
			AgentID:   mcpArgString(args, "agent_id"),
			ArchiveID: mcpArgString(args, "archive_id"),
			Compact:   mcpArgBool(args, "compact"),
			Fields:    mcpArgStringSlice(args, "fields"),
			Limit:     mcpArgInt(args, "limit", 50),
			Offset:    mcpArgInt(args, "offset", 0),
		})
		if err != nil {
			return nil, err
		}
		if sess := chatMCPSessionFromContext(ctx); sess != nil {
			if rawItems, ok := res["items"].([]map[string]interface{}); ok && len(rawItems) > 0 {
				entries := make([]model.ChatTaskListEntry, 0, len(rawItems))
				for i, item := range rawItems {
					item["display_index"] = i + 1
					if i >= 20 {
						continue
					}
					jid, _ := item["id"].(string)
					title, _ := item["title"].(string)
					kind, _ := item["kind"].(string)
					status, _ := item["status"].(string)
					entries = append(entries, model.ChatTaskListEntry{
						Index:  i + 1,
						JobID:  jid,
						Title:  title,
						Kind:   kind,
						Status: status,
					})
				}
				s.recordChatSessionTaskList(sess.InboundReq.Channel, sess.InboundReq.GroupID, sess.InboundReq.ThreadID, entries)
			}
		}
		return res, nil
	case "get_task":
		jobID := mcpArgString(args, "job_id")
		if jobID == "" {
			return nil, errors.New("job_id is required")
		}
		job, err := s.store.GetDiagnosis(jobID)
		if err != nil {
			return nil, err
		}
		if !s.canViewDiagnosis(u, job) {
			return nil, errors.New("无任务访问权限")
		}
		if mcpArgBool(args, "compact") {
			st, phase := jobRootStatusPhase(job)
			waiting, bqCount := jobWaitingHumanInfo(job)
			resp := map[string]interface{}{
				"id":                       job.ID,
				"kind":                     job.Kind,
				"title":                    job.Symptom,
				"status":                   st,
				"phase":                    phase,
				"owner":                    job.Owner,
				"waiting_human":            waiting,
				"blocking_questions_count": bqCount,
			}
			if webURL := s.ensureJobShareURL(job.ID, job.ArchiveID, u.Username); webURL != "" {
				resp["web_url"] = webURL
				resp["report_url"] = webURL
			}
			if len(job.Artifacts) > 0 {
				s.populateJobArtifactLinks(job, u.Username)
				var arts []map[string]interface{}
				for _, a := range job.Artifacts {
					if a.Status != "finalized" && a.Status != "verified" {
						continue
					}
					arts = append(arts, map[string]interface{}{
						"id":                 a.ID,
						"filename":           a.Filename,
						"file_type":          a.FileType,
						"description":        a.Description,
						"size_bytes":         a.SizeBytes,
						"download_url":       a.DownloadURL,
						"share_download_url": a.ShareDownloadURL,
					})
				}
				if len(arts) > 0 {
					resp["artifacts"] = arts
				}
			}
			return resp, nil
		}
		return s.agentJobWithShareURLs(job, u.Username), nil
	case "upload_task_artifact":
		jobID := mcpArgString(args, "job_id")
		if jobID == "" {
			return nil, errors.New("job_id is required")
		}
		filename := mcpArgString(args, "filename")
		content := mcpArgString(args, "content")
		if filename == "" || content == "" {
			return nil, errors.New("filename and content are required")
		}
		job, err := s.store.GetDiagnosis(jobID)
		if err != nil {
			return nil, err
		}
		if !s.canViewDiagnosis(u, job) || !canManageSquadTask(u, job) {
			return nil, errors.New("仅管理员和任务创建者可以上传任务产物")
		}
		art, err := s.createDirectTaskArtifact(job, "mcp", "", "mcp", model.TaskOutputFileSpec{
			Filename:        filename,
			FileType:        mcpArgString(args, "file_type"),
			Description:     mcpArgString(args, "description"),
			Content:         content,
			ContentEncoding: mcpArgString(args, "content_encoding"),
		}, nil, "")
		if err != nil {
			return nil, err
		}
		return map[string]interface{}{
			"artifact_id":        art.ID,
			"job_id":             job.ID,
			"filename":           art.Filename,
			"file_type":          art.FileType,
			"description":        art.Description,
			"size_bytes":         art.SizeBytes,
			"sha256":             art.SHA256,
			"download_url":       art.DownloadURL,
			"share_download_url": art.ShareDownloadURL,
			"status":             art.Status,
		}, nil
	case "get_task_result":
		return s.agentGetTaskResult(u, mcpArgString(args, "job_id"), mcpArgInt(args, "max_report_chars", 16000))
	case "wait_for_task":
		return s.agentWaitForTask(ctx, u, mcpArgString(args, "job_id"), mcpArgInt(args, "timeout_sec", 20))
	case "list_task_runs":
		jobID := mcpArgString(args, "job_id")
		if jobID == "" {
			return nil, errors.New("job_id is required")
		}
		return s.listDiagnosisTaskRuns(u, jobID)
	case "get_run_messages":
		jobID := mcpArgString(args, "job_id")
		if jobID == "" {
			return nil, errors.New("job_id is required")
		}
		return s.getDiagnosisRunMessages(u, jobID, mcpArgString(args, "issue_id"), mcpArgString(args, "run_id"), mcpArgInt(args, "limit", 50))
	case "create_squad_task":
		taskReq := agentCreateTaskRequest{
			Kind:                 "squad",
			SquadID:              mcpArgString(args, "squad_id"),
			ArchiveID:            mcpArgString(args, "archive_id"),
			Title:                mcpArgString(args, "title"),
			Description:          mcpArgString(args, "description"),
			WorkflowType:         mcpArgString(args, "workflow_type"),
			Priority:             mcpArgPriority(args),
			WindowStart:          mcpArgString(args, "window_start"),
			WindowEnd:            mcpArgString(args, "window_end"),
			EnableLogKBPreTriage: mcpArgBoolPtr(args, "enable_logkb_pre_triage"),
			ExtraSkillIDs:        mcpArgStringSlice(args, "extra_skill_ids"),
			DispatchMode:         mcpArgString(args, "dispatch_mode"),
			StagePresetID:        mcpArgString(args, "stage_preset_id"),
			RequireAgents:        mcpArgStringSlice(args, "require_agents"),
			ExcludeAgents:        mcpArgStringSlice(args, "exclude_agents"),
			TargetComponents:     mcpArgStringSlice(args, "target_components"),
			IdempotencyKey:       mcpArgString(args, "idempotency_key"),
			CallbackURL:          mcpArgString(args, "callback_url"),
			CallbackSecret:       mcpArgString(args, "callback_secret"),
			TriggerSource:        "mcp",
		}
		sess := applyChatSessionToTaskReq(ctx, &taskReq)
		isGroup := sess != nil && !sess.InboundReq.IsDirectChat() && strings.TrimSpace(taskReq.ExternalGroupID) != ""
		if isGroup {
			s.chatGroupSlotMu.Lock()
			if conflictMsg, ok := s.checkGroupDiagnosisSlot(taskReq.ExternalChannel, taskReq.ExternalGroupID, s.effectiveChatGatewayConfig()); !ok {
				s.chatGroupSlotMu.Unlock()
				return nil, errors.New(conflictMsg)
			}
		}
		job, _, err := s.agentCreateTask(u, taskReq)
		if isGroup {
			s.chatGroupSlotMu.Unlock()
		}
		if err != nil {
			return nil, err
		}
		s.bindChatJobToMCPSession(sess, u, job)
		return s.agentJobWithShareURLs(job, u.Username), nil
	case "create_solo_task":
		taskReq := agentCreateTaskRequest{
			Kind:                 "solo",
			AgentID:              mcpArgString(args, "agent_id"),
			ArchiveID:            mcpArgString(args, "archive_id"),
			Title:                mcpArgString(args, "title"),
			Description:          mcpArgString(args, "description"),
			Priority:             mcpArgPriority(args),
			WindowStart:          mcpArgString(args, "window_start"),
			WindowEnd:            mcpArgString(args, "window_end"),
			EnableLogKBPreTriage: mcpArgBoolPtr(args, "enable_logkb_pre_triage"),
			ExtraSkillIDs:        mcpArgStringSlice(args, "extra_skill_ids"),
			IdempotencyKey:       mcpArgString(args, "idempotency_key"),
			CallbackURL:          mcpArgString(args, "callback_url"),
			CallbackSecret:       mcpArgString(args, "callback_secret"),
			TriggerSource:        "mcp",
		}
		sess := applyChatSessionToTaskReq(ctx, &taskReq)
		isGroup := sess != nil && !sess.InboundReq.IsDirectChat() && strings.TrimSpace(taskReq.ExternalGroupID) != ""
		if isGroup {
			s.chatGroupSlotMu.Lock()
			if conflictMsg, ok := s.checkGroupDiagnosisSlot(taskReq.ExternalChannel, taskReq.ExternalGroupID, s.effectiveChatGatewayConfig()); !ok {
				s.chatGroupSlotMu.Unlock()
				return nil, errors.New(conflictMsg)
			}
		}
		job, _, err := s.agentCreateTask(u, taskReq)
		if isGroup {
			s.chatGroupSlotMu.Unlock()
		}
		if err != nil {
			return nil, err
		}
		s.bindChatJobToMCPSession(sess, u, job)
		return s.agentJobWithShareURLs(job, u.Username), nil
	case "send_solo_turn":
		jobID := mcpArgString(args, "job_id")
		res, err := s.agentSendSoloTurn(u, jobID, mcpArgString(args, "message"), mcpArgBool(args, "reset_session"))
		if err != nil {
			return nil, err
		}
		if sess := chatMCPSessionFromContext(ctx); sess != nil {
			if updated, e := s.store.GetDiagnosis(jobID); e == nil {
				s.bindChatJobToMCPSession(sess, u, updated)
				s.refreshJobChatOrigin(jobID, sess.InboundReq)
			}
		}
		return res, nil
	case "post_task_comment":
		jobID := mcpArgString(args, "job_id")
		if err := s.agentPostTaskComment(u, jobID, mcpArgString(args, "issue_id"), mcpArgString(args, "content")); err != nil {
			return nil, err
		}
		return map[string]interface{}{"ok": true, "job_id": jobID}, nil
	case "cancel_task":
		jobID := mcpArgString(args, "job_id")
		job, err := s.store.GetDiagnosis(jobID)
		if err != nil {
			return nil, err
		}
		if u.Role != model.RoleAdmin && job.Owner != u.Username {
			return nil, errors.New("仅管理员和任务创建者可以停止任务")
		}
		if err := s.store.UpdateDiagnosis(jobID, diagnosis.Cancel); err != nil {
			return nil, err
		}
		if updated, e := s.store.GetDiagnosis(jobID); e == nil {
			s.syncAutopilotRunForJob(updated)
			s.dispatchJobCallbackAsync(updated, "cancelled")
			s.publishChatJobEvent(updated, "cancelled", nil)
		}
		return map[string]bool{"ok": true}, nil
	case "rerun_task":
		jobID := mcpArgString(args, "job_id")
		guidance := mcpArgString(args, "guidance")
		err := s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
			if !canManageSquadTask(u, job) || !s.canViewDiagnosis(u, job) {
				return errors.New("无权重试此任务")
			}
			now := time.Now().UTC()
			if job.IsSolo() {
				return diagnosis.ResumeSolo(job, guidance, now, u.Username)
			}
			if len(job.Issues) > 0 && job.Issues[0].Status == "done" && strings.TrimSpace(guidance) != "" {
				return diagnosis.SteerSquadStage(job, job.Issues[0].ID, guidance, false, now, u.Username)
			}
			return diagnosis.RetrySquadJob(job, guidance, now, u.Username)
		})
		if err != nil {
			return nil, err
		}
		if sess := chatMCPSessionFromContext(ctx); sess != nil {
			if updated, e := s.store.GetDiagnosis(jobID); e == nil {
				s.bindChatJobToMCPSession(sess, u, updated)
				s.refreshJobChatOrigin(jobID, sess.InboundReq)
			}
		}
		s.notifyTaskAvailable()
		return map[string]interface{}{"ok": true, "job_id": jobID}, nil
	case "regenerate_task_report":
		jobID := mcpArgString(args, "job_id")
		format := mcpArgString(args, "format")
		reporterAgentID := mcpArgString(args, "reporter_agent_id")
		mode := strings.ToLower(strings.TrimSpace(mcpArgString(args, "mode")))
		if mode == "" {
			mode = "reporter"
		}
		job, err := s.store.GetDiagnosis(jobID)
		if err != nil || job == nil {
			if err == nil {
				err = errors.New("任务不存在")
			}
			return nil, err
		}
		if !s.canViewDiagnosis(u, job) || !canManageSquadTask(u, job) {
			return nil, errors.New("无权重新生成此任务报告")
		}
		if len(job.Issues) == 0 || job.Issues[0].Status != "done" {
			return nil, errors.New("仅诊断完成的任务支持重新生成报告（不会触发重新诊断）")
		}
		if mode == "rerender" {
			normFmt, fErr := normalizeReportFormat(format)
			if fErr != nil {
				return nil, fErr
			}
			skeleton := ""
			repIssueID := job.Issues[0].ID
			for idx := range job.Issues {
				if job.Issues[idx].Kind == model.IssueKindReporter && job.Issues[idx].Result != nil && strings.TrimSpace(job.Issues[idx].Result.Report) != "" {
					skeleton = job.Issues[idx].Result.Report
					repIssueID = job.Issues[idx].ID
					break
				}
			}
			if skeleton == "" && job.Issues[0].Result != nil {
				skeleton = strings.TrimSpace(job.Issues[0].Result.Report)
				if skeleton == "" {
					skeleton = strings.TrimSpace(job.Issues[0].Result.Summary)
				}
			}
			if skeleton == "" {
				return nil, errors.New("任务尚无可用于渲染的报告内容")
			}
			pol := job.Config.ResolvedReportDelivery.Clone()
			if pol == nil {
				pol = &model.ReportDeliveryPolicy{}
			}
			if normFmt != "" {
				pol.Formats = []string{normFmt}
			}
			created, warnings, _, hErr := s.hydrateAndPersistJobReports(ctx, job, repIssueID, skeleton, pol)
			if hErr != nil {
				return nil, hErr
			}
			return map[string]interface{}{
				"ok":        true,
				"job_id":    job.ID,
				"mode":      "rerender",
				"artifacts": created,
				"warnings":  warnings,
			}, nil
		}
		if sess := chatMCPSessionFromContext(ctx); sess != nil {
			agent, rErr := s.startReporterRerunAsync(job.ID, reporterAgentID, format, &sess.InboundReq)
			if rErr != nil {
				return nil, rErr
			}
			s.bindChatJobToMCPSession(sess, u, job)
			return map[string]interface{}{
				"ok":                  true,
				"async":               true,
				"job_id":              job.ID,
				"reporter_agent_id":   agent.ID,
				"reporter_agent_name": agent.Name,
				"message":             "已触发专职报告员基于既有诊断结论异步重新生成报告（不会触发重新诊断），完成后自动推送至群聊。",
			}, nil
		}
		repIssueID, pol, agent, pErr := s.prepareReporterRerun(job.ID, reporterAgentID, format)
		if pErr != nil {
			return nil, pErr
		}
		rCtx, cancel := context.WithTimeout(ctx, reporterStageTimeout)
		defer cancel()
		created, warnings, runErr := s.runReporterIssue(rCtx, job.ID, repIssueID, pol, nil)
		if runErr != nil {
			return nil, runErr
		}
		return map[string]interface{}{
			"ok":                  true,
			"job_id":              job.ID,
			"reporter_agent_id":   agent.ID,
			"reporter_agent_name": agent.Name,
			"artifacts":           created,
			"warnings":            warnings,
		}, nil
	case "send_task_report":
		jobID := mcpArgString(args, "job_id")
		normFmt, fErr := normalizeReportFormat(mcpArgString(args, "format"))
		if fErr != nil {
			return nil, fErr
		}
		job, err := s.store.GetDiagnosis(jobID)
		if err != nil || job == nil {
			if err == nil {
				err = errors.New("任务不存在")
			}
			return nil, err
		}
		if !s.canViewDiagnosis(u, job) {
			return nil, errors.New("无任务访问权限")
		}
		if len(job.Issues) == 0 || job.Issues[0].Status != "done" {
			return nil, errors.New("仅诊断完成（done）的任务支持发送或导出正式报告（不会触发重新诊断）")
		}
		webURL := s.chatWebURL("job", job.ID)
		if sess := chatMCPSessionFromContext(ctx); sess != nil {
			s.refreshJobChatOrigin(job.ID, sess.InboundReq)
			s.bindChatJobToMCPSession(sess, u, job)
			binding := &model.ChatBindingRecord{
				ID:       diagnosis.ID("cbind-"),
				Channel:  sess.InboundReq.Channel,
				GroupID:  sess.InboundReq.GroupID,
				ThreadID: sess.InboundReq.ThreadID,
				JobID:    job.ID,
				Owner:    job.Owner,
			}
			resp := s.handleSendReportReply(ctx, sess.InboundReq, job, binding, "done", normFmt, "", webURL)
			if resp.Action == "error" {
				return nil, errors.New(resp.ReplyText)
			}
			return map[string]interface{}{
				"ok":      resp.Action == "send_report",
				"action":  resp.Action,
				"job_id":  job.ID,
				"message": resp.ReplyText,
				"web_url": resp.WebURL,
			}, nil
		}
		chosen := s.selectPreferredReportLink(job, normFmt)
		if chosen == nil {
			skeleton := ""
			repIssueID := job.Issues[0].ID
			for idx := range job.Issues {
				if job.Issues[idx].Kind == model.IssueKindReporter && job.Issues[idx].Result != nil && strings.TrimSpace(job.Issues[idx].Result.Report) != "" {
					skeleton = job.Issues[idx].Result.Report
					repIssueID = job.Issues[idx].ID
					break
				}
			}
			if skeleton == "" && job.Issues[0].Result != nil {
				skeleton = strings.TrimSpace(job.Issues[0].Result.Report)
				if skeleton == "" {
					skeleton = strings.TrimSpace(job.Issues[0].Result.Summary)
				}
			}
			if skeleton == "" {
				return nil, errors.New("任务尚无可用于导出的报告内容")
			}
			pol := job.Config.ResolvedReportDelivery.Clone()
			if pol == nil {
				pol = &model.ReportDeliveryPolicy{}
			}
			if normFmt != "" {
				pol.Formats = []string{normFmt}
			} else {
				pol.Formats = []string{"docx", "md"}
			}
			if _, _, _, hErr := s.hydrateAndPersistJobReports(ctx, job, repIssueID, skeleton, pol); hErr != nil {
				return nil, hErr
			}
			if fresh, gErr := s.store.GetDiagnosis(job.ID); gErr == nil && fresh != nil {
				job = fresh
			}
			chosen = s.selectPreferredReportLink(job, normFmt)
		}
		if chosen == nil {
			return nil, errors.New("任务尚无可用于导出的报告内容")
		}
		return map[string]interface{}{
			"ok":       true,
			"job_id":   job.ID,
			"artifact": chosen,
			"web_url":  webURL,
		}, nil
	case "escalate_solo_task":
		jobID := mcpArgString(args, "job_id")
		if jobID == "" {
			return nil, errors.New("job_id is required")
		}
		job, err := s.store.GetDiagnosis(jobID)
		if err != nil || job == nil {
			if err == nil {
				err = errors.New("任务不存在")
			}
			return nil, err
		}
		if !s.canViewDiagnosis(u, job) || !canManageSquadTask(u, job) {
			return nil, errors.New("无权升级此任务")
		}
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			return nil, err
		}
		escalated, err := diagnosis.EscalateSoloToSquadJob(job, u.Username, mcpArgString(args, "squad_id"), mcpArgString(args, "guidance"), cfg, time.Now().UTC())
		if err != nil {
			return nil, err
		}
		if err := s.store.CreateDiagnosis(escalated); err != nil {
			return nil, err
		}
		if sess := chatMCPSessionFromContext(ctx); sess != nil {
			s.refreshJobChatOrigin(escalated.ID, sess.InboundReq)
			s.bindChatJobToMCPSession(sess, u, escalated)
		}
		s.notifyTaskAvailable()
		sqID, sqName := "", ""
		if escalated.Squad != nil {
			sqID = escalated.Squad.ID
			sqName = escalated.Squad.Name
		}
		return map[string]interface{}{
			"ok":            true,
			"job_id":        escalated.ID,
			"source_job_id": job.ID,
			"squad_id":      sqID,
			"squad_name":    sqName,
			"web_url":       s.chatWebURL("job", escalated.ID),
		}, nil
	case "steer_task":
		jobID := mcpArgString(args, "job_id")
		guidance := strings.TrimSpace(mcpArgString(args, "guidance"))
		if jobID == "" || guidance == "" {
			return nil, errors.New("job_id and guidance are required")
		}
		stageID := strings.TrimSpace(mcpArgString(args, "stage_id"))
		preempt := mcpArgBool(args, "preempt")
		targetAgentID := strings.TrimSpace(mcpArgString(args, "target_agent_id"))
		resolvedStageID := ""
		mode := "steer"
		err := s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
			if !s.canViewDiagnosis(u, job) || !canManageSquadTask(u, job) {
				return errors.New("无权操作此任务")
			}
			if job.IsSolo() {
				return errors.New("Solo 任务请使用 send_solo_turn 追问或 escalate_solo_task 升级为小队任务")
			}
			if len(job.Issues) == 0 {
				return errors.New("任务状态异常，缺少根阶段")
			}
			now := time.Now().UTC()
			if targetAgentID != "" {
				injected, iErr := diagnosis.InjectSquadStage(job, model.SquadInjectStageRequest{
					AgentID:      targetAgentID,
					Title:        truncateChatText(guidance, 60),
					Instructions: guidance,
				}, now)
				if iErr != nil {
					return iErr
				}
				resolvedStageID = injected.ID
				mode = "inject"
				return nil
			}
			if stageID == "" {
				stageID = job.Issues[0].ID
			}
			if sErr := diagnosis.SteerSquadStage(job, stageID, guidance, preempt, now, u.Username); sErr != nil {
				return sErr
			}
			resolvedStageID = stageID
			if preempt {
				mode = "preempt"
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
		if sess := chatMCPSessionFromContext(ctx); sess != nil {
			if updated, gErr := s.store.GetDiagnosis(jobID); gErr == nil && updated != nil {
				s.refreshJobChatOrigin(jobID, sess.InboundReq)
				s.bindChatJobToMCPSession(sess, u, updated)
			}
		}
		s.notifyTaskAvailable()
		return map[string]interface{}{
			"ok":       true,
			"job_id":   jobID,
			"stage_id": resolvedStageID,
			"mode":     mode,
			"preempt":  preempt,
			"web_url":  s.chatWebURL("job", jobID),
		}, nil
	case "list_agents_and_squads":
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			return nil, err
		}
		filtered := diagnosis.FilterDiagnosisConfigForUser(cfg, u)
		return map[string]interface{}{
			"agents":        filtered.Agents,
			"squads":        filtered.Squads,
			"report_policy": cfg.ReportPolicy,
		}, nil
	case "get_system_health":
		return s.agentGetSystemHealth(u)
	case "export_system_config":
		return s.agentExportSystemConfig(u, mcpArgString(args, "mode"), mcpArgString(args, "password"))
	case "import_system_config":
		var req agentImportConfigRequest
		raw, err := json.Marshal(args)
		if err != nil {
			return nil, newAgentError(http.StatusBadRequest, "invalid_arguments", "invalid arguments: "+err.Error())
		}
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, newAgentError(http.StatusBadRequest, "invalid_arguments", "invalid arguments: "+err.Error())
		}
		return s.agentImportSystemConfig(u, req)
	case "list_archives":
		return s.agentListArchives(u, mcpArgString(args, "tag"), mcpArgString(args, "keyword"), mcpArgString(args, "status"), mcpArgInt(args, "limit", 30), mcpArgInt(args, "offset", 0))
	case "get_archive":
		return s.agentGetArchive(u, mcpArgString(args, "archive_id"))
	case "list_archive_files":
		return s.agentListArchiveFiles(ctx, u, mcpArgString(args, "archive_id"), mcpArgString(args, "pattern"), mcpArgInt(args, "limit", 100))
	case "list_archive_chat_media":
		archiveID := strings.TrimSpace(mcpArgString(args, "archive_id"))
		if archiveID == "" {
			return nil, errors.New("archive_id is required")
		}
		if !s.canUserAccessArchive(u, archiveID) {
			return nil, errors.New("无归档访问权限或归档不存在")
		}
		arc, err := s.store.GetArchive(archiveID)
		if err != nil || arc == nil {
			if err == nil {
				err = errors.New("归档不存在")
			}
			return nil, err
		}
		manifest, mErr := s.loadArchiveChatMediaManifest(ctx, arc)
		if mErr != nil || manifest == nil || len(manifest.Items) == 0 {
			return map[string]interface{}{
				"archive_id": archiveID,
				"total":      0,
				"truncated":  false,
				"items":      []interface{}{},
			}, nil
		}
		limit := mcpArgInt(args, "limit", 50)
		if limit <= 0 {
			limit = 50
		}
		if limit > 200 {
			limit = 200
		}
		count := len(manifest.Items)
		truncated := false
		if count > limit {
			count = limit
			truncated = true
		}
		items := make([]map[string]interface{}, 0, count)
		for i := 0; i < count; i++ {
			it := manifest.Items[i]
			items = append(items, map[string]interface{}{
				"image_id":       it.ImageID,
				"rel_path":       it.RelPath,
				"original_name":  it.OriginalName,
				"mime_type":      it.MimeType,
				"size_bytes":     it.SizeBytes,
				"sender_name":    it.SenderName,
				"sent_at":        it.SentAt,
				"context_text":   it.ContextText,
				"vision_summary": it.VisionSummary,
			})
		}
		return map[string]interface{}{
			"archive_id": archiveID,
			"total":      len(manifest.Items),
			"truncated":  truncated,
			"items":      items,
		}, nil
	case "get_archive_report":
		return s.agentGetArchiveReport(u, mcpArgString(args, "archive_id"), mcpArgString(args, "severity"), mcpArgInt(args, "limit", 50))
	case "search_logs":
		return s.agentSearchLogs(ctx, u, agentSearchLogsRequest{
			ArchiveID:     mcpArgString(args, "archive_id"),
			Keyword:       mcpArgString(args, "keyword"),
			Terms:         mcpArgStringSlice(args, "terms"),
			Operator:      mcpArgString(args, "operator"),
			FilePath:      mcpArgString(args, "file_path"),
			FilePaths:     mcpArgStringSlice(args, "file_paths"),
			IsRegex:       mcpArgBool(args, "is_regex"),
			CaseSensitive: mcpArgBool(args, "case_sensitive"),
			WholeWord:     mcpArgBool(args, "whole_word"),
			Level:         mcpArgString(args, "level"),
			StartTime:     mcpArgString(args, "start_time"),
			EndTime:       mcpArgString(args, "end_time"),
			Limit:         mcpArgInt(args, "limit", 50),
			Offset:        mcpArgInt(args, "offset", 0),
			ContextLines:  mcpArgInt(args, "context_lines", 0),
			GroupByFile:   mcpArgBool(args, "group_by_file"),
		})
	case "read_log_lines":
		return s.agentReadLogLines(ctx, u, mcpArgString(args, "archive_id"), mcpArgString(args, "path"), mcpArgInt(args, "start_line", 1), mcpArgInt(args, "limit", 100))
	case "read_log_by_time":
		return s.agentReadLogByTime(ctx, u, agentReadLogByTimeRequest{
			ArchiveID: mcpArgString(args, "archive_id"),
			Path:      mcpArgString(args, "path"),
			Timestamp: mcpArgString(args, "timestamp"),
			Query:     mcpArgString(args, "query"),
			WindowSec: mcpArgInt(args, "window_sec", 60),
			Limit:     mcpArgInt(args, "limit", 100),
		})
	case "compare_archives":
		return s.agentCompareArchives(ctx, u, agentCompareArchivesRequest{
			ArchiveIDA: mcpArgString(args, "archive_id_a"),
			SubPathA:   mcpArgString(args, "sub_path_a"),
			ArchiveIDB: mcpArgString(args, "archive_id_b"),
			SubPathB:   mcpArgString(args, "sub_path_b"),
			LogLevels:  mcpArgStringSlice(args, "log_levels"),
		})
	case "search_logkb":
		return s.agentSearchLogKB(ctx, u, mcpArgString(args, "query"), mcpArgString(args, "component"), mcpArgInt(args, "top_k", 5))
	case "list_autopilots":
		aps, err := s.store.ListAutopilots()
		if err != nil {
			return nil, err
		}
		out := make([]model.Autopilot, 0, len(aps))
		for _, ap := range aps {
			if canManageAutopilot(u, ap) {
				ap.WebhookSecret = ""
				out = append(out, ap)
			}
		}
		return out, nil
	case "trigger_autopilot":
		apID := mcpArgString(args, "id")
		if apID == "" {
			return nil, errors.New("id is required")
		}
		existing, err := s.store.GetAutopilot(apID)
		if err != nil {
			return nil, err
		}
		if !canManageAutopilot(u, *existing) {
			return nil, errors.New("无权触发此自动化巡检")
		}
		run, job, err := s.triggerAutopilot(ctx, *existing, "mcp", u.Username, mcpArgString(args, "payload"))
		if err != nil {
			return nil, err
		}
		return map[string]interface{}{"run": run, "job_id": job.ID}, nil
	case "list_inbox":
		status := mcpArgString(args, "status")
		if status == "" {
			status = "all"
		}
		items, err := s.store.ListInboxItems(u.Username, status, mcpArgInt(args, "limit", 50))
		if err != nil {
			return nil, err
		}
		unread, attention, _ := s.store.GetInboxSummary(u.Username)
		return map[string]interface{}{"items": items, "unread": unread, "attention": attention}, nil
	case "answer_blocking_question":
		jobID := mcpArgString(args, "job_id")
		var answers []agentBlockingAnswer
		if rawAnswers, ok := args["answers"].([]interface{}); ok {
			for _, item := range rawAnswers {
				m, ok := item.(map[string]interface{})
				if !ok {
					continue
				}
				var vals []string
				if rawVals, ok := m["values"].([]interface{}); ok {
					for _, rv := range rawVals {
						if sv, ok2 := rv.(string); ok2 && strings.TrimSpace(sv) != "" {
							vals = append(vals, strings.TrimSpace(sv))
						}
					}
				}
				answers = append(answers, agentBlockingAnswer{
					ID:     mcpArgString(m, "id"),
					Prompt: mcpArgString(m, "prompt"),
					Values: vals,
				})
			}
		}
		if err := s.agentAnswerBlockingQuestion(u, jobID, mcpArgString(args, "guidance"), answers, false); err != nil {
			return nil, err
		}
		if sess := chatMCPSessionFromContext(ctx); sess != nil {
			if updated, e := s.store.GetDiagnosis(jobID); e == nil {
				s.bindChatJobToMCPSession(sess, u, updated)
				s.refreshJobChatOrigin(jobID, sess.InboundReq)
			}
		}
		return map[string]interface{}{"ok": true, "job_id": jobID}, nil
	case "im_get_context":
		return s.mcpIMGetContext(ctx, u, args)
	case "reset_chat_session":
		sess := chatMCPSessionFromContext(ctx)
		channel := strings.TrimSpace(mcpArgString(args, "channel"))
		groupID := strings.TrimSpace(mcpArgString(args, "group_id"))
		threadID := strings.TrimSpace(mcpArgString(args, "thread_id"))
		if sess != nil {
			reqCh := normalizeChatChannel(sess.InboundReq.Channel)
			reqGrp := strings.TrimSpace(sess.InboundReq.GroupID)
			reqThr := strings.TrimSpace(sess.InboundReq.ThreadID)
			if channel == "" {
				channel = reqCh
			}
			if groupID == "" {
				groupID = reqGrp
			}
			if _, hasThr := args["thread_id"]; !hasThr {
				threadID = reqThr
			}
			if u.Role != "admin" && (normalizeChatChannel(channel) != reqCh || groupID != reqGrp || threadID != reqThr) {
				return nil, errors.New("无权清空其他群聊或话题的会话记忆")
			}
		} else {
			if u.Role != "admin" {
				return nil, errors.New("非管理员仅可在 IM 会话内重置当前会话记忆")
			}
			if groupID == "" {
				return nil, errors.New("group_id is required when outside an IM session")
			}
			channel = normalizeChatChannel(channel)
		}
		if s.store == nil {
			return nil, errors.New("store unavailable")
		}
		sessKey := store.ChatSessionKey(channel, groupID, threadID)
		unlock := s.chatSessionMu.Lock(sessKey)
		cleared, err := s.store.ResetChatSession(channel, groupID, threadID)
		unlock()
		if err != nil {
			return nil, err
		}
		return map[string]interface{}{
			"ok":        true,
			"channel":   cleared.Channel,
			"group_id":  cleared.GroupID,
			"thread_id": cleared.ThreadID,
			"reset_at":  cleared.ResetAt,
			"message":   "已开启新话题并清空当前会话记忆与活跃上下文指针（历史归档与诊断任务已保留）。",
		}, nil
	case "im_list_files":
		return s.mcpIMListFiles(ctx, u, args)
	case "im_trigger_upload":
		return s.mcpIMTriggerUpload(ctx, u, args)
	case "submit_chat_pipeline":
		return s.mcpSubmitChatPipeline(ctx, u, args)
	case "get_chat_pipeline":
		return s.mcpGetChatPipeline(ctx, u, args)
	case "list_chat_pipelines":
		return s.mcpListChatPipelines(ctx, u, args)
	case "cancel_chat_pipeline":
		return s.mcpCancelChatPipeline(ctx, u, args)
	default:
		if res, handled, err := s.executePlatformMCPTool(ctx, u, name, args); handled {
			return res, err
		}
		return nil, fmt.Errorf("unknown MCP tool: %s", name)
	}
}
