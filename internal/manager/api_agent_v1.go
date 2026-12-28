package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func writeAgentJSON(w http.ResponseWriter, status int, payload interface{}) {
	diagnosisJSON(w, status, payload)
}

func writeAgentError(w http.ResponseWriter, err error) {
	if err == nil {
		writeAgentJSON(w, http.StatusInternalServerError, map[string]string{"code": "internal_error", "error": "unknown error"})
		return
	}
	var apiErr *agentAPIError
	if errors.As(err, &apiErr) {
		writeAgentJSON(w, apiErr.Status, map[string]string{"code": apiErr.Code, "error": apiErr.Message})
		return
	}
	writeAgentJSON(w, http.StatusBadRequest, map[string]string{"code": "bad_request", "error": err.Error()})
}

func decodeAgentJSON(w http.ResponseWriter, r *http.Request, dst interface{}) error {
	r.Body = http.MaxBytesReader(w, r.Body, 2<<20)
	raw, err := io.ReadAll(r.Body)
	if err != nil {
		return newAgentError(http.StatusBadRequest, "invalid_body", "读取请求体失败: "+err.Error())
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return nil
	}
	if err := json.Unmarshal(raw, dst); err != nil {
		return newAgentError(http.StatusBadRequest, "invalid_json", "JSON 解析失败: "+err.Error())
	}
	return nil
}

func parseQueryInt(r *http.Request, key string, fallback int) int {
	raw := strings.TrimSpace(r.URL.Query().Get(key))
	if raw == "" {
		return fallback
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fallback
	}
	return n
}

func parseQueryBool(r *http.Request, key string) bool {
	v := strings.ToLower(strings.TrimSpace(r.URL.Query().Get(key)))
	return v == "1" || v == "true" || v == "yes"
}

func (s *Server) handleAgentV1(w http.ResponseWriter, r *http.Request) {
	u, err := s.authenticateStrictHeader(r)
	if err != nil {
		code, status := "unauthorized", http.StatusUnauthorized
		if strings.Contains(err.Error(), "URL Query") {
			code, status = "query_token_forbidden", http.StatusBadRequest
		} else if strings.Contains(err.Error(), "禁用") {
			code, status = "forbidden", http.StatusForbidden
		}
		writeAgentJSON(w, status, map[string]string{"code": code, "error": err.Error()})
		return
	}
	if u.Status != "active" || u.Role == "guest" {
		writeAgentJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "error": "无权访问 Agent API"})
		return
	}

	subPath := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/agent/v1/"), "/")
	if subPath == "" {
		if r.Method == http.MethodGet {
			caps, cErr := s.agentGetCapabilities(u)
			if cErr != nil {
				writeAgentError(w, cErr)
				return
			}
			writeAgentJSON(w, http.StatusOK, caps)
			return
		}
		writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
		return
	}
	parts := strings.Split(subPath, "/")

	switch parts[0] {
	case "capabilities":
		if r.Method != http.MethodGet || len(parts) != 1 {
			writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
			return
		}
		res, err := s.agentGetCapabilities(u)
		if err != nil {
			writeAgentError(w, err)
			return
		}
		writeAgentJSON(w, http.StatusOK, res)

	case "health":
		if r.Method != http.MethodGet || len(parts) != 1 {
			writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
			return
		}
		res, err := s.agentGetSystemHealth(u)
		if err != nil {
			writeAgentError(w, err)
			return
		}
		writeAgentJSON(w, http.StatusOK, res)

	case "archives":
		s.handleAgentV1Archives(w, r, u, parts[1:])

	case "logkb":
		if len(parts) == 2 && parts[1] == "search" && r.Method == http.MethodPost {
			var req struct {
				Query     string `json:"query"`
				Component string `json:"component,omitempty"`
				TopK      int    `json:"top_k,omitempty"`
			}
			if err := decodeAgentJSON(w, r, &req); err != nil {
				writeAgentError(w, err)
				return
			}
			res, err := s.agentSearchLogKB(r.Context(), u, req.Query, req.Component, req.TopK)
			if err != nil {
				writeAgentError(w, err)
				return
			}
			writeAgentJSON(w, http.StatusOK, res)
			return
		}
		writeAgentJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "error": "endpoint not found"})

	case "tasks":
		s.handleAgentV1Tasks(w, r, u, parts[1:])

	case "config":
		if len(parts) != 2 || r.Method != http.MethodPost {
			writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
			return
		}
		switch parts[1] {
		case "export":
			var req struct {
				Mode     string `json:"mode,omitempty"`
				Password string `json:"password,omitempty"`
			}
			if err := decodeAgentJSON(w, r, &req); err != nil {
				writeAgentError(w, err)
				return
			}
			if req.Password == "" {
				req.Password = r.Header.Get("X-Backup-Password")
			}
			res, err := s.agentExportSystemConfig(u, req.Mode, req.Password)
			if err != nil {
				writeAgentError(w, err)
				return
			}
			s.RecordAuditLog(r, u, "系统配置", "智能体导出配置备份", "full_system_config",
				fmt.Sprintf("外部智能体导出全量系统配置 v%d (mode=%s)", fullConfigBackupVersion, strings.ToLower(strings.TrimSpace(req.Mode))),
				"", "success", "", 0)
			writeAgentJSON(w, http.StatusOK, res)
		case "import":
			var req agentImportConfigRequest
			if err := decodeAgentJSON(w, r, &req); err != nil {
				writeAgentError(w, err)
				return
			}
			if req.Password == "" {
				req.Password = r.Header.Get("X-Backup-Password")
			}
			res, err := s.agentImportSystemConfig(u, req)
			if err != nil {
				writeAgentError(w, err)
				return
			}
			action := "智能体导入配置备份"
			if req.DryRun {
				action = "智能体预检配置备份"
			}
			s.RecordAuditLog(r, u, "系统配置", action, "full_system_config",
				fmt.Sprintf("%s v%d (dry_run=%v)", action, fullConfigBackupVersion, req.DryRun),
				"", "success", "", 0)
			writeAgentJSON(w, http.StatusOK, res)
		default:
			writeAgentJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "error": "endpoint not found"})
		}

	default:
		writeAgentJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "error": "endpoint not found"})
	}
}

func (s *Server) handleAgentV1Archives(w http.ResponseWriter, r *http.Request, u *model.User, rest []string) {
	if len(rest) == 0 {
		if r.Method != http.MethodGet {
			writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
			return
		}
		q := r.URL.Query()
		res, err := s.agentListArchives(u, q.Get("tag"), q.Get("keyword"), q.Get("status"), parseQueryInt(r, "limit", 30), parseQueryInt(r, "offset", 0))
		if err != nil {
			writeAgentError(w, err)
			return
		}
		writeAgentJSON(w, http.StatusOK, res)
		return
	}

	if len(rest) == 1 && rest[0] == "upload" {
		if r.Method != http.MethodPost {
			writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
			return
		}
		s.handleUploadArchiveForUser(w, r, u, true, true)
		return
	}

	if len(rest) == 1 && rest[0] == "diff" {
		if r.Method != http.MethodPost {
			writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
			return
		}
		var req agentCompareArchivesRequest
		if err := decodeAgentJSON(w, r, &req); err != nil {
			writeAgentError(w, err)
			return
		}
		res, err := s.agentCompareArchives(r.Context(), u, req)
		if err != nil {
			writeAgentError(w, err)
			return
		}
		writeAgentJSON(w, http.StatusOK, res)
		return
	}

	archiveID := rest[0]
	if len(rest) == 1 {
		if r.Method != http.MethodGet {
			writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
			return
		}
		res, err := s.agentGetArchive(u, archiveID)
		if err != nil {
			writeAgentError(w, err)
			return
		}
		writeAgentJSON(w, http.StatusOK, res)
		return
	}

	if len(rest) == 2 {
		switch rest[1] {
		case "files":
			if r.Method != http.MethodGet {
				writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
				return
			}
			res, err := s.agentListArchiveFiles(r.Context(), u, archiveID, r.URL.Query().Get("pattern"), parseQueryInt(r, "limit", 100))
			if err != nil {
				writeAgentError(w, err)
				return
			}
			writeAgentJSON(w, http.StatusOK, res)
			return

		case "report":
			if r.Method != http.MethodGet {
				writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
				return
			}
			res, err := s.agentGetArchiveReport(u, archiveID, r.URL.Query().Get("severity"), parseQueryInt(r, "limit", 50))
			if err != nil {
				writeAgentError(w, err)
				return
			}
			writeAgentJSON(w, http.StatusOK, res)
			return

		case "search":
			if r.Method != http.MethodPost {
				writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
				return
			}
			var req agentSearchLogsRequest
			if err := decodeAgentJSON(w, r, &req); err != nil {
				writeAgentError(w, err)
				return
			}
			req.ArchiveID = archiveID
			res, err := s.agentSearchLogs(r.Context(), u, req)
			if err != nil {
				writeAgentError(w, err)
				return
			}
			writeAgentJSON(w, http.StatusOK, res)
			return

		case "read-lines":
			if r.Method != http.MethodPost {
				writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
				return
			}
			var req struct {
				Path      string `json:"path"`
				StartLine int    `json:"start_line"`
				Limit     int    `json:"limit"`
			}
			if err := decodeAgentJSON(w, r, &req); err != nil {
				writeAgentError(w, err)
				return
			}
			res, err := s.agentReadLogLines(r.Context(), u, archiveID, req.Path, req.StartLine, req.Limit)
			if err != nil {
				writeAgentError(w, err)
				return
			}
			writeAgentJSON(w, http.StatusOK, res)
			return

		case "read-by-time":
			if r.Method != http.MethodPost {
				writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
				return
			}
			var req agentReadLogByTimeRequest
			if err := decodeAgentJSON(w, r, &req); err != nil {
				writeAgentError(w, err)
				return
			}
			req.ArchiveID = archiveID
			res, err := s.agentReadLogByTime(r.Context(), u, req)
			if err != nil {
				writeAgentError(w, err)
				return
			}
			writeAgentJSON(w, http.StatusOK, res)
			return
		}
	}

	writeAgentJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "error": "endpoint not found"})
}

func (s *Server) handleAgentV1Tasks(w http.ResponseWriter, r *http.Request, u *model.User, rest []string) {
	if len(rest) == 0 {
		switch r.Method {
		case http.MethodGet:
			q := r.URL.Query()
			res, err := s.searchDiagnosisTasks(u, taskSearchOptions{
				Query:     q.Get("q"),
				Status:    q.Get("status"),
				Kind:      q.Get("kind"),
				SquadID:   q.Get("squad_id"),
				AgentID:   q.Get("agent_id"),
				ArchiveID: q.Get("archive_id"),
				Compact:   parseQueryBool(r, "compact"),
				Limit:     parseQueryInt(r, "limit", 50),
				Offset:    parseQueryInt(r, "offset", 0),
			})
			if err != nil {
				writeAgentError(w, err)
				return
			}
			writeAgentJSON(w, http.StatusOK, res)
		case http.MethodPost:
			var req agentCreateTaskRequest
			if err := decodeAgentJSON(w, r, &req); err != nil {
				writeAgentError(w, err)
				return
			}
			if req.IdempotencyKey == "" {
				req.IdempotencyKey = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
			}
			job, replay, err := s.agentCreateTask(u, req)
			if err != nil {
				writeAgentError(w, err)
				return
			}
			status := http.StatusCreated
			if replay {
				status = http.StatusOK
			}
			writeAgentJSON(w, status, map[string]interface{}{
				"job":               job,
				"job_id":            job.ID,
				"idempotent_replay": replay,
			})
		default:
			writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
		}
		return
	}

	jobID := rest[0]
	if len(rest) == 1 {
		if r.Method != http.MethodGet {
			writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
			return
		}
		job, err := s.store.GetDiagnosis(jobID)
		if err != nil || job == nil {
			writeAgentJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "error": "任务不存在"})
			return
		}
		if !s.canViewDiagnosis(u, job) {
			writeAgentJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "error": "无任务访问权限"})
			return
		}
		if parseQueryBool(r, "compact") {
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
			writeAgentJSON(w, http.StatusOK, resp)
			return
		}
		writeAgentJSON(w, http.StatusOK, s.agentJobWithShareURLs(job, u.Username))
		return
	}

	if len(rest) == 2 {
		switch rest[1] {
		case "result":
			if r.Method != http.MethodGet {
				writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
				return
			}
			res, err := s.agentGetTaskResult(u, jobID, parseQueryInt(r, "max_report_chars", 16000))
			if err != nil {
				writeAgentError(w, err)
				return
			}
			writeAgentJSON(w, http.StatusOK, res)
			return

		case "wait":
			if r.Method != http.MethodPost {
				writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
				return
			}
			var req struct {
				TimeoutSec int `json:"timeout_sec"`
			}
			if err := decodeAgentJSON(w, r, &req); err != nil {
				writeAgentError(w, err)
				return
			}
			res, err := s.agentWaitForTask(r.Context(), u, jobID, req.TimeoutSec)
			if err != nil {
				writeAgentError(w, err)
				return
			}
			writeAgentJSON(w, http.StatusOK, res)
			return

		case "turns":
			if r.Method != http.MethodPost {
				writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
				return
			}
			var req struct {
				Message      string `json:"message"`
				Guidance     string `json:"guidance"`
				Content      string `json:"content"`
				IssueID      string `json:"issue_id"`
				ResetSession bool   `json:"reset_session"`
				Resume       bool   `json:"resume"`
				Answers      []struct {
					ID     string   `json:"id"`
					Prompt string   `json:"prompt"`
					Values []string `json:"values"`
				} `json:"answers,omitempty"`
			}
			if err := decodeAgentJSON(w, r, &req); err != nil {
				writeAgentError(w, err)
				return
			}
			job, err := s.store.GetDiagnosis(jobID)
			if err != nil || job == nil {
				writeAgentJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "error": "任务不存在"})
				return
			}
			if !s.canViewDiagnosis(u, job) {
				writeAgentJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "error": "无任务访问权限"})
				return
			}
			text := strings.TrimSpace(req.Message)
			if text == "" {
				text = strings.TrimSpace(req.Guidance)
			}
			if text == "" {
				text = strings.TrimSpace(req.Content)
			}
			if job.IsSolo() && !req.Resume && len(req.Answers) == 0 {
				res, sErr := s.agentSendSoloTurn(u, jobID, text, req.ResetSession)
				if sErr != nil {
					writeAgentError(w, sErr)
					return
				}
				writeAgentJSON(w, http.StatusOK, res)
				return
			}
			if req.Resume || len(req.Answers) > 0 {
				lines := []string{}
				if text != "" {
					lines = append(lines, text)
				}
				if len(req.Answers) > 0 {
					lines = append(lines, "【人工澄清回答】")
					for _, a := range req.Answers {
						label := strings.TrimSpace(a.Prompt)
						if label == "" {
							label = strings.TrimSpace(a.ID)
						}
						var vals []string
						for _, v := range a.Values {
							if tv := strings.TrimSpace(v); tv != "" {
								vals = append(vals, tv)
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
				err = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
					if !s.canViewDiagnosis(u, j) {
						return errors.New("无任务访问权限")
					}
					if j.IsSolo() {
						return diagnosis.ResumeSolo(j, guidance, time.Now().UTC(), u.Username)
					}
					return diagnosis.ResumeSquad(j, guidance, time.Now().UTC(), u.Username)
				})
				if err != nil {
					writeAgentError(w, newAgentError(http.StatusConflict, "resume_failed", err.Error()))
					return
				}
				s.notifyTaskAvailable()
				writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "job_id": jobID, "mode": "resume"})
				return
			}
			if text == "" {
				writeAgentJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "error": "message is required"})
				return
			}
			var spawnedMentions int
			err = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
				if !s.canViewDiagnosis(u, j) {
					return errors.New("无任务访问权限")
				}
				if j.Kind == "squad" {
					spawned, e := diagnosis.PostSquadDiscussionWithMentions(j, u.Username, req.IssueID, text, time.Now().UTC())
					spawnedMentions = len(spawned)
					return e
				}
				return diagnosis.PostHumanGuidance(j, u.Username, req.IssueID, text, time.Now().UTC())
			})
			if err != nil {
				writeAgentError(w, err)
				return
			}
			if spawnedMentions > 0 {
				s.notifyTaskAvailable()
			}
			if updated, e := s.store.GetDiagnosis(jobID); e == nil && updated.Kind == "squad" {
				s.notifyMentionsInDiscussion(updated, u.Username, req.IssueID, text)
			}
			writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "job_id": jobID, "mode": "comment"})
			return

		case "answer":
			if r.Method != http.MethodPost {
				writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
				return
			}
			var req struct {
				Guidance string                `json:"guidance"`
				Message  string                `json:"message"`
				Answers  []agentBlockingAnswer `json:"answers,omitempty"`
			}
			if err := decodeAgentJSON(w, r, &req); err != nil {
				writeAgentError(w, err)
				return
			}
			guidance := strings.TrimSpace(req.Guidance)
			if guidance == "" {
				guidance = strings.TrimSpace(req.Message)
			}
			if err := s.agentAnswerBlockingQuestion(u, jobID, guidance, req.Answers, false); err != nil {
				writeAgentError(w, err)
				return
			}
			writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "job_id": jobID, "mode": "answer"})
			return

		case "comments":
			if r.Method != http.MethodPost {
				writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
				return
			}
			var req struct {
				IssueID string `json:"issue_id"`
				Content string `json:"content"`
				Message string `json:"message"`
			}
			if err := decodeAgentJSON(w, r, &req); err != nil {
				writeAgentError(w, err)
				return
			}
			content := strings.TrimSpace(req.Content)
			if content == "" {
				content = strings.TrimSpace(req.Message)
			}
			if err := s.agentPostTaskComment(u, jobID, req.IssueID, content); err != nil {
				writeAgentError(w, err)
				return
			}
			writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "job_id": jobID, "mode": "comment"})
			return

		case "cancel":
			if r.Method != http.MethodPost {
				writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
				return
			}
			job, err := s.store.GetDiagnosis(jobID)
			if err != nil || job == nil {
				writeAgentJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "error": "任务不存在"})
				return
			}
			if u.Role != model.RoleAdmin && job.Owner != u.Username {
				writeAgentJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "error": "仅管理员和任务创建者可以停止任务"})
				return
			}
			if err := s.store.UpdateDiagnosis(jobID, diagnosis.Cancel); err != nil {
				writeAgentError(w, newAgentError(http.StatusConflict, "cancel_failed", err.Error()))
				return
			}
			if updated, e := s.store.GetDiagnosis(jobID); e == nil {
				s.syncAutopilotRunForJob(updated)
				s.dispatchJobCallbackAsync(updated, "cancelled")
				s.publishChatJobEvent(updated, "cancelled", nil)
			}
			writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "job_id": jobID})
			return

		case "rerun":
			if r.Method != http.MethodPost {
				writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
				return
			}
			var req struct {
				Guidance string `json:"guidance"`
			}
			if err := decodeAgentJSON(w, r, &req); err != nil {
				writeAgentError(w, err)
				return
			}
			err := s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
				if !canManageSquadTask(u, job) || !s.canViewDiagnosis(u, job) {
					return errors.New("无权重试此任务")
				}
				if job.IsSolo() {
					return diagnosis.ResumeSolo(job, req.Guidance, time.Now().UTC(), u.Username)
				}
				return diagnosis.RetrySquadJob(job, req.Guidance, time.Now().UTC(), u.Username)
			})
			if err != nil {
				writeAgentError(w, newAgentError(http.StatusConflict, "rerun_failed", err.Error()))
				return
			}
			s.notifyTaskAvailable()
			writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "job_id": jobID})
			return

		case "events":
			if r.Method != http.MethodGet {
				writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
				return
			}
			job, err := s.store.GetDiagnosis(jobID)
			if err != nil || job == nil {
				writeAgentJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "error": "任务不存在"})
				return
			}
			if !s.canViewDiagnosis(u, job) {
				writeAgentJSON(w, http.StatusForbidden, map[string]string{"code": "forbidden", "error": "无任务访问权限"})
				return
			}
			s.streamDiagnosisEvents(w, r, u, jobID)
			return
		}
	}

	writeAgentJSON(w, http.StatusNotFound, map[string]string{"code": "not_found", "error": "endpoint not found"})
}
