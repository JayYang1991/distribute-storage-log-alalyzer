package manager

import (
	"fmt"
	"net/http"
	"strings"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/diagnosis"
)

func requestBaseURL(r *http.Request) string {
	scheme := "http"
	if r.TLS != nil || strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		scheme = "https"
	}
	host := strings.TrimSpace(r.Host)
	if host == "" {
		host = "localhost:8080"
	}
	return scheme + "://" + host
}

// handleAgentCard serves the A2A-compatible Agent Card at /.well-known/agent.json
// and /.well-known/agent-card.json. Unauthenticated callers receive safe static metadata;
// authenticated active non-guest callers also receive their visible squads and agents as skills.
func (s *Server) handleAgentCard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	base := requestBaseURL(r)
	skills := []map[string]interface{}{
		{
			"id":          "log-intelligence",
			"name":        "Log Archive Intelligence",
			"description": "List archives/files, inspect rule reports, search logs, read bounded line/time windows, compare baselines, and query LogKB.",
			"tags":        []string{"logs", "search", "diff", "logkb"},
		},
		{
			"id":          "async-diagnosis",
			"name":        "Multi-Agent & Solo Diagnosis",
			"description": "Dispatch idempotent squad or solo root-cause diagnosis tasks, wait for completion, send follow-up turns, and receive signed webhooks.",
			"tags":        []string{"diagnosis", "squad", "solo", "webhook"},
		},
	}

	if strings.TrimSpace(r.Header.Get("Authorization")) != "" {
		if u, err := s.authenticateStrictHeader(r); err == nil && u != nil && u.Status == "active" && u.Role != "guest" && s.store != nil {
			if cfg, cErr := s.store.GetDiagnosisConfig(); cErr == nil {
				filtered := diagnosis.FilterDiagnosisConfigForUser(cfg, u)
				for _, sq := range filtered.Squads {
					skills = append(skills, map[string]interface{}{
						"id":          "squad:" + sq.ID,
						"name":        sq.Name,
						"description": fmt.Sprintf("Squad (%s workflow, leader=%s)", sq.EffectiveWorkflowType(), sq.LeaderAgentID),
						"tags":        []string{"squad", sq.EffectiveWorkflowType()},
					})
				}
				for _, ag := range filtered.Agents {
					skills = append(skills, map[string]interface{}{
						"id":          "agent:" + ag.ID,
						"name":        ag.Name,
						"description": fmt.Sprintf("Expert agent (executor=%s, a2a=%s)", ag.Executor, ag.A2APolicy),
						"tags":        []string{"agent"},
					})
				}
			}
		}
	}

	diagnosisJSON(w, http.StatusOK, map[string]interface{}{
		"name":        "Distributed Storage Log Analyzer",
		"description": "Distributed system log analysis, baseline diff, LogKB hybrid retrieval, and multi-agent root-cause diagnosis platform.",
		"version":     config.DisplayVersion(),
		"url":         base + "/api/agent/v1",
		"provider": map[string]interface{}{
			"organization": "dist-log-analyzer",
			"url":          base,
		},
		"capabilities": map[string]interface{}{
			"streaming":              true,
			"pushNotifications":      true,
			"stateTransitionHistory": true,
		},
		"defaultInputModes":  []string{"text/plain", "application/json"},
		"defaultOutputModes": []string{"application/json", "text/markdown"},
		"authentication": map[string]interface{}{
			"schemes":     []string{"bearer"},
			"credentials": "Personal or service API token (dlat_*) via Authorization: Bearer <token>",
		},
		"protocols": map[string]interface{}{
			"mcp":            base + "/api/mcp",
			"mcp_transport":  "streamable-http",
			"openapi":        base + "/api/agent/openapi.json",
			"rest_v1":        base + "/api/agent/v1",
			"a2a_agent_card": base + "/.well-known/agent.json",
		},
		"skills": skills,
	})
}

// handleAgentOpenAPI serves the OpenAPI 3.1.0 specification for /api/agent/v1.
func (s *Server) handleAgentOpenAPI(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	base := requestBaseURL(r)
	spec := map[string]interface{}{
		"openapi": "3.1.0",
		"info": map[string]interface{}{
			"title":       "Distributed Storage Log Analyzer - External Agent API",
			"version":     config.DisplayVersion(),
			"description": "Versioned REST gateway for external AI agents, automation pipelines, and Function Calling integrations.",
		},
		"servers": []map[string]interface{}{
			{"url": base},
		},
		"security": []map[string]interface{}{
			{"bearerAuth": []string{}},
		},
		"components": map[string]interface{}{
			"securitySchemes": map[string]interface{}{
				"bearerAuth": map[string]interface{}{
					"type":         "http",
					"scheme":       "bearer",
					"description":  "Service API token (dlat_*) or active session token. Query-string tokens are forbidden.",
					"bearerFormat": "dlat_*",
				},
			},
			"schemas": map[string]interface{}{
				"Error": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"code":  map[string]interface{}{"type": "string"},
						"error": map[string]interface{}{"type": "string"},
					},
				},
				"SearchLogsRequest": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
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
						"limit":          map[string]interface{}{"type": "integer", "maximum": 200},
						"offset":         map[string]interface{}{"type": "integer"},
						"context_lines":  map[string]interface{}{"type": "integer", "maximum": 10},
						"group_by_file":  map[string]interface{}{"type": "boolean"},
					},
				},
				"CreateTaskRequest": map[string]interface{}{
					"type":     "object",
					"required": []string{"title"},
					"properties": map[string]interface{}{
						"kind":                    map[string]interface{}{"type": "string", "enum": []string{"squad", "solo"}},
						"squad_id":                map[string]interface{}{"type": "string"},
						"agent_id":                map[string]interface{}{"type": "string"},
						"archive_id":              map[string]interface{}{"type": "string"},
						"title":                   map[string]interface{}{"type": "string"},
						"description":             map[string]interface{}{"type": "string"},
						"workflow_type":           map[string]interface{}{"type": "string", "enum": []string{"generic", "diagnostic"}},
						"priority":                map[string]interface{}{"type": "integer", "minimum": 0, "maximum": 3},
						"window_start":            map[string]interface{}{"type": "string"},
						"window_end":              map[string]interface{}{"type": "string"},
						"enable_logkb_pre_triage": map[string]interface{}{"type": "boolean"},
						"logkb_top_k":             map[string]interface{}{"type": "integer"},
						"extra_skill_ids":         map[string]interface{}{"type": "array", "items": map[string]interface{}{"type": "string"}},
						"idempotency_key":         map[string]interface{}{"type": "string"},
						"callback_url":            map[string]interface{}{"type": "string", "format": "uri"},
						"callback_secret":         map[string]interface{}{"type": "string"},
					},
				},
			},
		},
		"paths": map[string]interface{}{
			"/api/agent/v1/capabilities": map[string]interface{}{
				"get": map[string]interface{}{
					"operationId": "getCapabilities",
					"summary":     "List platform protocols, health, and visible agents/squads/skills.",
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Capabilities payload"}},
				},
			},
			"/api/agent/v1/health": map[string]interface{}{
				"get": map[string]interface{}{
					"operationId": "getSystemHealth",
					"summary":     "Return version, HA state, cluster nodes, runtimes, and job counts.",
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "System health"}},
				},
			},
			"/api/agent/v1/archives": map[string]interface{}{
				"get": map[string]interface{}{
					"operationId": "listArchives",
					"summary":     "List accessible log archives with optional filters.",
					"parameters": []map[string]interface{}{
						{"name": "tag", "in": "query", "schema": map[string]interface{}{"type": "string"}},
						{"name": "keyword", "in": "query", "schema": map[string]interface{}{"type": "string"}},
						{"name": "status", "in": "query", "schema": map[string]interface{}{"type": "string"}},
						{"name": "limit", "in": "query", "schema": map[string]interface{}{"type": "integer"}},
						{"name": "offset", "in": "query", "schema": map[string]interface{}{"type": "integer"}},
					},
					"responses": map[string]interface{}{"200": map[string]interface{}{"description": "Paginated archives"}},
				},
			},
			"/api/agent/v1/archives/upload": map[string]interface{}{
				"post": map[string]interface{}{
					"operationId": "uploadArchive",
					"summary":     "Upload one or more log archives (multipart/form-data field 'file' or 'files'; auto-generates unique tag if omitted).",
					"responses": map[string]interface{}{
						"200": map[string]interface{}{"description": "Uploaded archive metadata"},
						"400": map[string]interface{}{"description": "Validation or worker error"},
					},
				},
			},
			"/api/agent/v1/archives/{id}": map[string]interface{}{
				"get": map[string]interface{}{
					"operationId": "getArchive",
					"summary":     "Get archive metadata, detected versions, and compact rule report summary.",
					"parameters":  []map[string]interface{}{{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}}},
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Archive details"}},
				},
			},
			"/api/agent/v1/archives/{id}/files": map[string]interface{}{
				"get": map[string]interface{}{
					"operationId": "listArchiveFiles",
					"summary":     "List files within a ready archive.",
					"parameters": []map[string]interface{}{
						{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}},
						{"name": "pattern", "in": "query", "schema": map[string]interface{}{"type": "string"}},
						{"name": "limit", "in": "query", "schema": map[string]interface{}{"type": "integer"}},
					},
					"responses": map[string]interface{}{"200": map[string]interface{}{"description": "Bounded file list"}},
				},
			},
			"/api/agent/v1/archives/{id}/report": map[string]interface{}{
				"get": map[string]interface{}{
					"operationId": "getArchiveReport",
					"summary":     "Read automated rule diagnosis report for an archive.",
					"parameters": []map[string]interface{}{
						{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}},
						{"name": "severity", "in": "query", "schema": map[string]interface{}{"type": "string"}},
						{"name": "limit", "in": "query", "schema": map[string]interface{}{"type": "integer"}},
					},
					"responses": map[string]interface{}{"200": map[string]interface{}{"description": "Diagnosis report"}},
				},
			},
			"/api/agent/v1/archives/{id}/search": map[string]interface{}{
				"post": map[string]interface{}{
					"operationId": "searchLogs",
					"summary":     "Search logs inside an archive.",
					"parameters":  []map[string]interface{}{{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}}},
					"requestBody": map[string]interface{}{"required": true, "content": map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]interface{}{"$ref": "#/components/schemas/SearchLogsRequest"}}}},
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Search results"}},
				},
			},
			"/api/agent/v1/archives/{id}/read-lines": map[string]interface{}{
				"post": map[string]interface{}{
					"operationId": "readLogLines",
					"summary":     "Read bounded lines from an archive log file.",
					"parameters":  []map[string]interface{}{{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}}},
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Log lines"}},
				},
			},
			"/api/agent/v1/archives/{id}/read-by-time": map[string]interface{}{
				"post": map[string]interface{}{
					"operationId": "readLogByTime",
					"summary":     "Read log lines centered on a target timestamp.",
					"parameters":  []map[string]interface{}{{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}}},
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Time-window log lines"}},
				},
			},
			"/api/agent/v1/archives/diff": map[string]interface{}{
				"post": map[string]interface{}{
					"operationId": "compareArchives",
					"summary":     "Run baseline differential comparison between two archives.",
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Compact diff report"}},
				},
			},
			"/api/agent/v1/logkb/search": map[string]interface{}{
				"post": map[string]interface{}{
					"operationId": "searchLogKB",
					"summary":     "Run hybrid search over LogKB bundles.",
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Knowledge hits"}},
				},
			},
			"/api/agent/v1/tasks": map[string]interface{}{
				"get": map[string]interface{}{
					"operationId": "searchTasks",
					"summary":     "Search visible squad, solo, and diagnosis tasks.",
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Task list"}},
				},
				"post": map[string]interface{}{
					"operationId": "createTask",
					"summary":     "Create an idempotent squad or solo task with optional webhook callback.",
					"parameters": []map[string]interface{}{
						{"name": "Idempotency-Key", "in": "header", "schema": map[string]interface{}{"type": "string"}},
					},
					"requestBody": map[string]interface{}{"required": true, "content": map[string]interface{}{"application/json": map[string]interface{}{"schema": map[string]interface{}{"$ref": "#/components/schemas/CreateTaskRequest"}}}},
					"responses": map[string]interface{}{
						"200": map[string]interface{}{"description": "Idempotent replay"},
						"201": map[string]interface{}{"description": "Task created"},
					},
				},
			},
			"/api/agent/v1/tasks/{id}": map[string]interface{}{
				"get": map[string]interface{}{
					"operationId": "getTask",
					"summary":     "Fetch task status or full details (secrets redacted).",
					"parameters": []map[string]interface{}{
						{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}},
						{"name": "compact", "in": "query", "schema": map[string]interface{}{"type": "boolean"}},
					},
					"responses": map[string]interface{}{"200": map[string]interface{}{"description": "Task object"}},
				},
			},
			"/api/agent/v1/tasks/{id}/result": map[string]interface{}{
				"get": map[string]interface{}{
					"operationId": "getTaskResult",
					"summary":     "Fetch structured, bounded deliverable for a task.",
					"parameters": []map[string]interface{}{
						{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}},
						{"name": "max_report_chars", "in": "query", "schema": map[string]interface{}{"type": "integer"}},
					},
					"responses": map[string]interface{}{"200": map[string]interface{}{"description": "Structured task result"}},
				},
			},
			"/api/agent/v1/tasks/{id}/wait": map[string]interface{}{
				"post": map[string]interface{}{
					"operationId": "waitForTask",
					"summary":     "Long-poll until a task reaches done, failed, cancelled, or blocked.",
					"parameters":  []map[string]interface{}{{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}}},
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Wait outcome with result"}},
				},
			},
			"/api/agent/v1/tasks/{id}/turns": map[string]interface{}{
				"post": map[string]interface{}{
					"operationId": "sendTaskTurn",
					"summary":     "Send follow-up turn to a solo task, or comment/answer/resume a squad task.",
					"parameters":  []map[string]interface{}{{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}}},
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Turn accepted"}},
				},
			},
			"/api/agent/v1/tasks/{id}/answer": map[string]interface{}{
				"post": map[string]interface{}{
					"operationId": "answerBlockingQuestion",
					"summary":     "Submit structured answers or guidance to resume a blocked task.",
					"parameters":  []map[string]interface{}{{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}}},
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Task resumed"}},
				},
			},
			"/api/agent/v1/tasks/{id}/comments": map[string]interface{}{
				"post": map[string]interface{}{
					"operationId": "postTaskComment",
					"summary":     "Post human guidance or discussion comment onto a task.",
					"parameters":  []map[string]interface{}{{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}}},
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Comment posted"}},
				},
			},
			"/api/agent/v1/tasks/{id}/cancel": map[string]interface{}{
				"post": map[string]interface{}{
					"operationId": "cancelTask",
					"summary":     "Cancel an active task.",
					"parameters":  []map[string]interface{}{{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}}},
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Task cancelled"}},
				},
			},
			"/api/agent/v1/tasks/{id}/rerun": map[string]interface{}{
				"post": map[string]interface{}{
					"operationId": "rerunTask",
					"summary":     "Retry or resume a failed/blocked task.",
					"parameters":  []map[string]interface{}{{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}}},
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Task rerun scheduled"}},
				},
			},
			"/api/agent/v1/tasks/{id}/events": map[string]interface{}{
				"get": map[string]interface{}{
					"operationId": "streamTaskEvents",
					"summary":     "Subscribe to SSE task lifecycle events.",
					"parameters":  []map[string]interface{}{{"name": "id", "in": "path", "required": true, "schema": map[string]interface{}{"type": "string"}}},
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "text/event-stream"}},
				},
			},
			"/api/agent/v1/config/export": map[string]interface{}{
				"post": map[string]interface{}{
					"operationId": "exportSystemConfig",
					"summary":     "Export v2 full user-defined system configuration backup (masked or encrypted). Requires admin or user:export.",
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "FullConfigBackupPackage (masked) or BackupEnvelope (encrypted)"}},
				},
			},
			"/api/agent/v1/config/import": map[string]interface{}{
				"post": map[string]interface{}{
					"operationId": "importSystemConfig",
					"summary":     "Validate (dry_run=true) or restore a v2 full_system_config backup package. Requires admin role.",
					"responses":   map[string]interface{}{"200": map[string]interface{}{"description": "Dry-run preview or restore summary"}},
				},
			},
		},
	}
	diagnosisJSON(w, http.StatusOK, spec)
}
