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

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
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
	return []mcpToolDef{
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
			Description: "Fetch a task by job ID (optional compact=true omits full events/messages/config).",
			InputSchema: map[string]interface{}{
				"type":       "object",
				"required":   []string{"job_id"},
				"properties": map[string]interface{}{"job_id": map[string]interface{}{"type": "string"}, "compact": map[string]interface{}{"type": "boolean"}},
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
			Description: "Create and enqueue a new multi-agent squad task.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"title", "squad_id"},
				"properties": map[string]interface{}{
					"title":       map[string]interface{}{"type": "string"},
					"description": map[string]interface{}{"type": "string"},
					"squad_id":    map[string]interface{}{"type": "string"},
					"archive_id":  map[string]interface{}{"type": "string"},
					"priority":    map[string]interface{}{"type": "string"},
				},
			},
		},
		{
			Name:        "create_solo_task",
			Description: "Create and enqueue a direct single-agent solo task.",
			InputSchema: map[string]interface{}{
				"type":     "object",
				"required": []string{"title", "agent_id"},
				"properties": map[string]interface{}{
					"title":       map[string]interface{}{"type": "string"},
					"description": map[string]interface{}{"type": "string"},
					"agent_id":    map[string]interface{}{"type": "string"},
					"archive_id":  map[string]interface{}{"type": "string"},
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
			Name:        "list_agents_and_squads",
			Description: "List agents and squads visible to the authenticated user (including A2A policies).",
			InputSchema: map[string]interface{}{"type": "object"},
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
	u, err := s.authenticateStrictHeader(r)
	if err != nil {
		http.Error(w, "需要有效登录凭据或个人 API Token", http.StatusUnauthorized)
		return
	}
	if u.Status != "active" || u.Role == "guest" {
		http.Error(w, "无权访问 MCP 接口", http.StatusForbidden)
		return
	}
	if r.Method == http.MethodGet {
		tools := mcpToolDefinitions()
		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"name":            "dist-log-analyzer-mcp",
			"version":         "1.1.6",
			"protocolVersion": mcpProtocolVersion,
			"transport":       "streamable-http",
			"tools_count":     len(tools),
		})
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

	switch req.Method {
	case "initialize":
		mcpWriteResult(w, req.ID, map[string]interface{}{
			"protocolVersion": mcpProtocolVersion,
			"capabilities": map[string]interface{}{
				"tools":     map[string]interface{}{},
				"resources": map[string]interface{}{},
			},
			"serverInfo": map[string]interface{}{
				"name":    "dist-log-analyzer",
				"version": "1.1.6",
			},
		})
	case "notifications/initialized":
		w.WriteHeader(http.StatusAccepted)
	case "ping":
		mcpWriteResult(w, req.ID, map[string]interface{}{})
	case "tools/list":
		mcpWriteResult(w, req.ID, map[string]interface{}{
			"tools": mcpToolDefinitions(),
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
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			mcpWriteError(w, req.ID, -32603, err.Error())
			return
		}
		filtered := diagnosis.FilterDiagnosisConfigForUser(cfg, u)
		var payload interface{}
		switch params.URI {
		case "analyzer://agents":
			payload = filtered.Agents
		case "analyzer://squads":
			payload = filtered.Squads
		case "analyzer://skills":
			payload = filtered.Skills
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

func (s *Server) executeMCPTool(ctx context.Context, u *model.User, name string, args map[string]interface{}) (interface{}, error) {
	switch name {
	case "search_tasks":
		var fields []string
		if raw, ok := args["fields"].([]interface{}); ok {
			for _, it := range raw {
				if fs, ok2 := it.(string); ok2 && strings.TrimSpace(fs) != "" {
					fields = append(fields, strings.TrimSpace(fs))
				}
			}
		}
		return s.searchDiagnosisTasks(u, taskSearchOptions{
			Query:     mcpArgString(args, "q"),
			Status:    mcpArgString(args, "status"),
			Kind:      mcpArgString(args, "kind"),
			SquadID:   mcpArgString(args, "squad_id"),
			AgentID:   mcpArgString(args, "agent_id"),
			ArchiveID: mcpArgString(args, "archive_id"),
			Compact:   mcpArgBool(args, "compact"),
			Fields:    fields,
			Limit:     mcpArgInt(args, "limit", 50),
			Offset:    mcpArgInt(args, "offset", 0),
		})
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
			return map[string]interface{}{
				"id":                       job.ID,
				"kind":                     job.Kind,
				"title":                    job.Symptom,
				"status":                   st,
				"phase":                    phase,
				"owner":                    job.Owner,
				"waiting_human":            waiting,
				"blocking_questions_count": bqCount,
			}, nil
		}
		return job, nil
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
		if s.cfg != nil && s.cfg.HAMode != "" && s.cfg.HAMode != "standalone" {
			return nil, errors.New("多 Agent 诊断当前仅支持 standalone Manager")
		}
		title := mcpArgString(args, "title")
		squadID := mcpArgString(args, "squad_id")
		desc := mcpArgString(args, "description")
		archiveID := mcpArgString(args, "archive_id")
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			return nil, err
		}
		for _, sq := range cfg.Squads {
			if sq.ID == squadID && !diagnosis.CanUserUseSquad(u, sq) {
				return nil, errors.New("无权使用所选小队")
			}
		}
		job, err := diagnosis.NewSquadJobWithOptions(u.Username, title, desc, squadID, archiveID, cfg, diagnosis.SquadJobOptions{})
		if err != nil {
			return nil, err
		}
		if p := mcpArgInt(args, "priority", 0); p != 0 {
			job.Priority = p
		}
		if err := s.store.CreateDiagnosis(job); err != nil {
			return nil, err
		}
		return job, nil
	case "create_solo_task":
		if s.cfg != nil && s.cfg.HAMode != "" && s.cfg.HAMode != "standalone" {
			return nil, errors.New("多 Agent 诊断当前仅支持 standalone Manager")
		}
		title := mcpArgString(args, "title")
		agentID := mcpArgString(args, "agent_id")
		desc := mcpArgString(args, "description")
		archiveID := mcpArgString(args, "archive_id")
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			return nil, err
		}
		for _, ag := range cfg.Agents {
			if ag.ID == agentID && !diagnosis.CanUserUseAgent(u, ag) {
				return nil, errors.New("无权使用所选专家 Agent")
			}
		}
		job, err := diagnosis.NewSoloJob(u.Username, title, desc, agentID, archiveID, cfg)
		if err != nil {
			return nil, err
		}
		if err := s.store.CreateDiagnosis(job); err != nil {
			return nil, err
		}
		return job, nil
	case "post_task_comment":
		jobID := mcpArgString(args, "job_id")
		issueID := mcpArgString(args, "issue_id")
		content := mcpArgString(args, "content")
		if jobID == "" || content == "" {
			return nil, errors.New("job_id and content are required")
		}
		var spawnedMentions int
		err := s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
			if !s.canViewDiagnosis(u, job) {
				return errors.New("无任务访问权限")
			}
			if job.Kind == "squad" {
				spawned, e := diagnosis.PostSquadDiscussionWithMentions(job, u.Username, issueID, content, time.Now().UTC())
				spawnedMentions = len(spawned)
				return e
			}
			return diagnosis.PostHumanGuidance(job, u.Username, issueID, content, time.Now().UTC())
		})
		if err != nil {
			return nil, err
		}
		if spawnedMentions > 0 {
			s.notifyTaskAvailable()
		}
		if updated, e := s.store.GetDiagnosis(jobID); e == nil && updated.Kind == "squad" {
			s.notifyMentionsInDiscussion(updated, u.Username, issueID, content)
		}
		return map[string]bool{"ok": true}, nil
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
		}
		return map[string]bool{"ok": true}, nil
	case "rerun_task":
		jobID := mcpArgString(args, "job_id")
		guidance := mcpArgString(args, "guidance")
		err := s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
			if !canManageSquadTask(u, job) || !s.canViewDiagnosis(u, job) {
				return errors.New("无权重试此任务")
			}
			if job.IsSolo() {
				return diagnosis.ResumeSolo(job, guidance, time.Now().UTC(), u.Username)
			}
			return diagnosis.RetrySquadJob(job, guidance, time.Now().UTC(), u.Username)
		})
		if err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	case "list_agents_and_squads":
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			return nil, err
		}
		filtered := diagnosis.FilterDiagnosisConfigForUser(cfg, u)
		return map[string]interface{}{
			"agents": filtered.Agents,
			"squads": filtered.Squads,
		}, nil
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
		if jobID == "" {
			return nil, errors.New("job_id is required")
		}
		lines := []string{}
		if g := mcpArgString(args, "guidance"); g != "" {
			lines = append(lines, g)
		}
		if rawAnswers, ok := args["answers"].([]interface{}); ok && len(rawAnswers) > 0 {
			lines = append(lines, "【人工澄清回答】")
			for _, item := range rawAnswers {
				m, ok := item.(map[string]interface{})
				if !ok {
					continue
				}
				label := mcpArgString(m, "prompt")
				if label == "" {
					label = mcpArgString(m, "id")
				}
				var vals []string
				if rawVals, ok := m["values"].([]interface{}); ok {
					for _, rv := range rawVals {
						if sv, ok2 := rv.(string); ok2 && strings.TrimSpace(sv) != "" {
							vals = append(vals, strings.TrimSpace(sv))
						}
					}
				}
				if len(vals) == 0 {
					continue
				}
				if label != "" {
					lines = append(lines, fmt.Sprintf("- %s：%s", label, strings.Join(vals, "、")))
				} else {
					lines = append(lines, "- "+strings.Join(vals, "、"))
				}
			}
		}
		guidance := strings.Join(lines, "\n")
		err := s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
			if !s.canViewDiagnosis(u, job) {
				return errors.New("无任务访问权限")
			}
			if job.IsSolo() {
				return diagnosis.ResumeSolo(job, guidance, time.Now().UTC(), u.Username)
			}
			return diagnosis.ResumeSquad(job, guidance, time.Now().UTC(), u.Username)
		})
		if err != nil {
			return nil, err
		}
		return map[string]bool{"ok": true}, nil
	default:
		return nil, fmt.Errorf("unknown MCP tool: %s", name)
	}
}
