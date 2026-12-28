package manager

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

type agentAPIError struct {
	Status  int    `json:"-"`
	Code    string `json:"code"`
	Message string `json:"error"`
}

func (e *agentAPIError) Error() string {
	return e.Message
}

func newAgentError(status int, code, msg string) *agentAPIError {
	return &agentAPIError{Status: status, Code: code, Message: msg}
}

func (s *Server) agentJobWithShareURLs(job *model.DiagnosisJob, createdBy string) interface{} {
	sanitized := sanitizeJobSecrets(job)
	if sanitized == nil {
		return nil
	}
	s.populateJobArtifactLinks(sanitized, createdBy)
	webURL := s.ensureJobShareURL(sanitized.ID, sanitized.ArchiveID, createdBy)
	if webURL == "" {
		return sanitized
	}
	return struct {
		*model.DiagnosisJob
		WebURL    string `json:"web_url,omitempty"`
		ReportURL string `json:"report_url,omitempty"`
	}{
		DiagnosisJob: sanitized,
		WebURL:       webURL,
		ReportURL:    webURL,
	}
}

func sanitizeJobSecrets(job *model.DiagnosisJob) *model.DiagnosisJob {
	if job == nil {
		return nil
	}
	copyJob := *job
	copyJob.CallbackSecret = ""
	return &copyJob
}

func validateCallbackURL(raw string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	if len(raw) > 1024 {
		return newAgentError(http.StatusBadRequest, "invalid_callback_url", "callback_url 长度不能超过 1024 字节")
	}
	parsed, err := url.Parse(raw)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return newAgentError(http.StatusBadRequest, "invalid_callback_url", "callback_url 必须是合法的 http 或 https URL")
	}
	return nil
}

func truncateRunes(s string, maxChars int) (string, bool) {
	if maxChars <= 0 {
		return s, false
	}
	if utf8.RuneCountInString(s) <= maxChars {
		return s, false
	}
	runes := []rune(s)
	return string(runes[:maxChars]) + "\n...(truncated)", true
}

// dispatchJobCallbackAsync sends a best-effort signed webhook notification when a job
// enters a terminal or human-blocked state. Never blocks the caller or fails state updates.
func (s *Server) dispatchJobCallbackAsync(job *model.DiagnosisJob, newStatus string) {
	if job == nil {
		return
	}
	targetURL := strings.TrimSpace(job.CallbackURL)
	if targetURL == "" {
		return
	}
	switch newStatus {
	case "done", "failed", "blocked", "cancelled":
	default:
		return
	}
	if err := validateCallbackURL(targetURL); err != nil {
		log.Printf("[AgentCallback] skip invalid callback URL for job %s: %v", job.ID, err)
		return
	}

	phase, summary, verdict, rootCause := "", "", "", ""
	if len(job.Issues) > 0 {
		root := job.Issues[0]
		phase = root.Phase
		summary = root.Error
		if root.Result != nil {
			if strings.TrimSpace(root.Result.Summary) != "" {
				summary = root.Result.Summary
			}
			verdict = root.Result.Verdict
			rootCause = root.Result.RootCauseComponent
		}
	}
	if summary != "" {
		summary, _ = truncateRunes(summary, 1000)
	}
	eventName := "job." + newStatus
	payload := map[string]interface{}{
		"event":                eventName,
		"job_id":               job.ID,
		"kind":                 job.Kind,
		"status":               newStatus,
		"phase":                phase,
		"title":                job.Symptom,
		"summary":              summary,
		"verdict":              verdict,
		"root_cause_component": rootCause,
		"archive_id":           job.ArchiveID,
		"duration_ms":          job.ComputeDurationMs(),
		"timestamp":            time.Now().UTC().Format(time.RFC3339),
	}
	if artLinks := s.buildChatArtifactLinks(job); len(artLinks) > 0 {
		payload["artifacts"] = artLinks
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return
	}
	secret := job.CallbackSecret
	jobID := job.ID

	model.SafeGo("agent_job_callback", func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, targetURL, bytes.NewReader(body))
		if err != nil {
			log.Printf("[AgentCallback] build request failed for job %s: %v", jobID, err)
			return
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Analyzer-Event", eventName)
		if secret != "" {
			mac := hmac.New(sha256.New, []byte(secret))
			_, _ = mac.Write(body)
			req.Header.Set("X-Analyzer-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		}
		client := &http.Client{Timeout: 10 * time.Second}
		resp, err := client.Do(req)
		if err != nil {
			log.Printf("[AgentCallback] POST %s failed for job %s: %v", targetURL, jobID, err)
			return
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
		_ = resp.Body.Close()
		if resp.StatusCode >= 400 {
			log.Printf("[AgentCallback] POST %s returned HTTP %d for job %s", targetURL, resp.StatusCode, jobID)
		}
	})
}

func (s *Server) agentGetSystemHealth(u *model.User) (map[string]interface{}, error) {
	if u == nil || u.Status != "active" || u.Role == "guest" {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "无权查看系统健康状态")
	}
	haMode := "standalone"
	haRole := "active"
	if s.cfg != nil && strings.TrimSpace(s.cfg.HAMode) != "" {
		haMode = s.cfg.HAMode
	}
	if s.ha != nil {
		if s.ha.IsActive() {
			haRole = "active"
		} else {
			haRole = "standby"
		}
	}

	nodeTotal, nodeOnline, nodeOffline := 0, 0, 0
	if s.store != nil {
		if nodes, err := s.store.ListNodes(); err == nil {
			nodeTotal = len(nodes)
			for _, n := range nodes {
				if n != nil && n.Status == "online" {
					nodeOnline++
				} else {
					nodeOffline++
				}
			}
		}
	}

	rtTotal, rtOnline, rtApproved := 0, 0, 0
	execSet := map[string]bool{}
	if s.store != nil {
		if rts, err := s.store.ListDiagnosisRuntimes(); err == nil {
			rtTotal = len(rts)
			for _, rt := range rts {
				if rt.Approved {
					rtApproved++
				}
				if rt.Online {
					rtOnline++
				}
				for _, ag := range rt.Agents {
					if ag.Available && ag.ID != "" {
						execSet[ag.ID] = true
					}
				}
			}
		}
	}
	executors := make([]string, 0, len(execSet))
	for id := range execSet {
		executors = append(executors, id)
	}
	sort.Strings(executors)

	jobsActive, jobsBlocked, jobsTotal := 0, 0, 0
	if s.store != nil {
		if jobs, err := s.store.ListDiagnoses(); err == nil {
			jobsTotal = len(jobs)
			for _, j := range jobs {
				if len(j.Issues) == 0 {
					continue
				}
				switch j.Issues[0].Status {
				case "in_progress", "todo":
					jobsActive++
				case "blocked":
					jobsBlocked++
				}
			}
		}
	}

	return map[string]interface{}{
		"status":  "ok",
		"version": config.DisplayVersion(),
		"ha": map[string]interface{}{
			"mode": haMode,
			"role": haRole,
		},
		"nodes": map[string]interface{}{
			"total":   nodeTotal,
			"online":  nodeOnline,
			"offline": nodeOffline,
		},
		"runtimes": map[string]interface{}{
			"total":     rtTotal,
			"online":    rtOnline,
			"approved":  rtApproved,
			"executors": executors,
		},
		"jobs": map[string]interface{}{
			"total":   jobsTotal,
			"active":  jobsActive,
			"blocked": jobsBlocked,
		},
	}, nil
}

func (s *Server) agentGetCapabilities(u *model.User) (map[string]interface{}, error) {
	health, err := s.agentGetSystemHealth(u)
	if err != nil {
		return nil, err
	}
	var agents []map[string]interface{}
	var squads []map[string]interface{}
	var skills []map[string]interface{}
	if s.store != nil {
		if cfg, cErr := s.store.GetDiagnosisConfig(); cErr == nil {
			filtered := diagnosis.FilterDiagnosisConfigForUser(cfg, u)
			for _, ag := range filtered.Agents {
				agents = append(agents, map[string]interface{}{
					"id":          ag.ID,
					"name":        ag.Name,
					"executor":    ag.Executor,
					"executor_id": ag.ExecutorID,
					"a2a_policy":  ag.A2APolicy,
					"skill_ids":   ag.SkillIDs,
				})
			}
			for _, sq := range filtered.Squads {
				squads = append(squads, map[string]interface{}{
					"id":              sq.ID,
					"name":            sq.Name,
					"leader_agent_id": sq.LeaderAgentID,
					"member_ids":      sq.MemberIDs,
					"workflow_type":   sq.EffectiveWorkflowType(),
				})
			}
			for _, sk := range filtered.Skills {
				skills = append(skills, map[string]interface{}{
					"id":          sk.ID,
					"name":        sk.Name,
					"description": sk.Description,
				})
			}
		}
	}
	if agents == nil {
		agents = []map[string]interface{}{}
	}
	if squads == nil {
		squads = []map[string]interface{}{}
	}
	if skills == nil {
		skills = []map[string]interface{}{}
	}
	return map[string]interface{}{
		"version": config.DisplayVersion(),
		"protocols": map[string]interface{}{
			"mcp":            "/api/mcp",
			"mcp_transport":  "streamable-http",
			"openapi":        "/api/agent/openapi.json",
			"rest_v1":        "/api/agent/v1",
			"a2a_agent_card": "/.well-known/agent.json",
		},
		"health": health,
		"agents": agents,
		"squads": squads,
		"skills": skills,
	}, nil
}

func (s *Server) agentListArchives(u *model.User, tag, keyword, status string, limit, offset int) (map[string]interface{}, error) {
	if u == nil || u.Role == "guest" || !u.HasPermission(model.PermArchiveView) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "缺少日志查看权限 (archive:view)")
	}
	if limit <= 0 {
		limit = 30
	}
	if limit > 200 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	archives, err := s.store.ListArchives("", true)
	if err != nil {
		return nil, err
	}
	tagLower := strings.ToLower(strings.TrimSpace(tag))
	kwLower := strings.ToLower(strings.TrimSpace(keyword))
	statusLower := strings.ToLower(strings.TrimSpace(status))

	filtered := make([]*model.LogArchive, 0, len(archives))
	for _, a := range archives {
		if a == nil {
			continue
		}
		if statusLower != "" && strings.ToLower(a.Status) != statusLower {
			continue
		}
		if tagLower != "" {
			matched := false
			for _, t := range a.Tags {
				if strings.Contains(strings.ToLower(t), tagLower) {
					matched = true
					break
				}
			}
			if !matched {
				continue
			}
		}
		if kwLower != "" {
			matched := strings.Contains(strings.ToLower(a.Filename), kwLower) ||
				strings.Contains(strings.ToLower(a.Remark), kwLower) ||
				strings.Contains(strings.ToLower(a.ID), kwLower) ||
				strings.Contains(strings.ToLower(a.Category), kwLower)
			if !matched {
				for _, t := range a.Tags {
					if strings.Contains(strings.ToLower(t), kwLower) {
						matched = true
						break
					}
				}
			}
			if !matched {
				continue
			}
		}
		filtered = append(filtered, a)
	}
	sort.Slice(filtered, func(i, j int) bool {
		return filtered[i].UploadTime.After(filtered[j].UploadTime)
	})
	total := len(filtered)
	if offset >= total {
		return map[string]interface{}{"total": total, "limit": limit, "offset": offset, "items": []map[string]interface{}{}}, nil
	}
	end := offset + limit
	if end > total {
		end = total
	}
	items := make([]map[string]interface{}, 0, end-offset)
	for _, a := range filtered[offset:end] {
		item := map[string]interface{}{
			"id":               a.ID,
			"filename":         a.Filename,
			"status":           a.Status,
			"size":             a.Size,
			"tags":             a.Tags,
			"category":         a.Category,
			"software_version": a.SoftwareVersion,
			"remark":           a.Remark,
			"username":         a.Username,
			"created_at":       a.UploadTime,
			"file_count":       a.FileCount,
			"has_report":       a.HasReport,
		}
		if webURL := s.ensureArchiveShareURL(a.ID, u.Username); webURL != "" {
			item["web_url"] = webURL
			item["share_url"] = webURL
		}
		items = append(items, item)
	}
	return map[string]interface{}{"total": total, "limit": limit, "offset": offset, "items": items}, nil
}

func (s *Server) agentGetArchive(u *model.User, archiveID string) (map[string]interface{}, error) {
	archiveID = strings.TrimSpace(archiveID)
	if archiveID == "" {
		return nil, newAgentError(http.StatusBadRequest, "invalid_request", "archive_id is required")
	}
	if !s.canUserAccessArchive(u, archiveID) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "无归档访问权限或归档不存在")
	}
	archive, err := s.store.GetArchive(archiveID)
	if err != nil || archive == nil {
		return nil, newAgentError(http.StatusNotFound, "not_found", "归档不存在")
	}
	resp := map[string]interface{}{
		"id":                archive.ID,
		"filename":          archive.Filename,
		"status":            archive.Status,
		"size":              archive.Size,
		"format":            archive.Format,
		"tags":              archive.Tags,
		"category":          archive.Category,
		"software_version":  archive.SoftwareVersion,
		"detected_versions": archive.DetectedVersions,
		"remark":            archive.Remark,
		"username":          archive.Username,
		"file_count":        archive.FileCount,
		"total_lines":       archive.TotalLines,
		"diagnose_status":   archive.DiagnoseStatus,
		"has_report":        archive.HasReport,
		"created_at":        archive.UploadTime,
		"finish_time":       archive.FinishTime,
	}
	if webURL := s.ensureArchiveShareURL(archive.ID, u.Username); webURL != "" {
		resp["web_url"] = webURL
		resp["share_url"] = webURL
		if archive.HasReport {
			resp["report_url"] = webURL
		}
	}
	if report, rErr := s.store.GetReport(archiveID); rErr == nil && report != nil {
		critical, high, medium, low := 0, 0, 0, 0
		for sev, cnt := range report.SeveritySummary {
			switch strings.ToUpper(sev) {
			case "CRITICAL", "FATAL":
				critical += cnt
			case "HIGH", "ERROR", "ERR":
				high += cnt
			case "MEDIUM", "WARN", "WARNING":
				medium += cnt
			default:
				low += cnt
			}
		}
		resp["report_summary"] = map[string]interface{}{
			"has_report":   true,
			"total_issues": report.TotalEvents,
			"critical":     critical,
			"high":         high,
			"medium":       medium,
			"low":          low,
			"health_score": report.HealthScore,
			"summary":      report.SummaryText,
			"analyzed_at":  report.AnalyzedAt,
		}
	} else {
		resp["report_summary"] = map[string]interface{}{
			"has_report": false,
		}
	}
	return resp, nil
}

func (s *Server) agentListArchiveFiles(ctx context.Context, u *model.User, archiveID, pattern string, limit int) (map[string]interface{}, error) {
	archiveID = strings.TrimSpace(archiveID)
	if archiveID == "" {
		return nil, newAgentError(http.StatusBadRequest, "invalid_request", "archive_id is required")
	}
	if !s.canUserAccessArchive(u, archiveID) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "无归档访问权限或归档不存在")
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	files, err := (&serverArchiveCatalog{srv: s}).ListArchiveFiles(ctx, u, archiveID)
	if err != nil {
		return nil, newAgentError(http.StatusBadRequest, "archive_unavailable", err.Error())
	}
	pat := strings.TrimSpace(pattern)
	patLower := strings.ToLower(pat)
	matched := make([]map[string]interface{}, 0, len(files))
	totalMatched := 0
	truncated := false
	for _, f := range files {
		if f == nil {
			continue
		}
		if pat != "" {
			relLower := strings.ToLower(f.RelativePath)
			baseLower := strings.ToLower(filepath.Base(f.RelativePath))
			ok := strings.Contains(relLower, patLower)
			if !ok {
				if m, mErr := filepath.Match(patLower, baseLower); mErr == nil && m {
					ok = true
				}
			}
			if !ok {
				if m, mErr := filepath.Match(patLower, relLower); mErr == nil && m {
					ok = true
				}
			}
			if !ok {
				continue
			}
		}
		totalMatched++
		if len(matched) < limit {
			matched = append(matched, map[string]interface{}{
				"path":         f.RelativePath,
				"size":         f.Size,
				"mod_time":     f.ModTime,
				"is_directory": f.IsDirectory,
			})
		} else {
			truncated = true
		}
	}
	resp := map[string]interface{}{
		"archive_id":    archiveID,
		"total_matched": totalMatched,
		"truncated":     truncated,
		"files":         matched,
	}
	if webURL := s.ensureArchiveShareURL(archiveID, u.Username); webURL != "" {
		resp["web_url"] = webURL
		resp["share_url"] = webURL
	}
	return resp, nil
}

func (s *Server) agentGetArchiveReport(u *model.User, archiveID, severity string, limit int) (map[string]interface{}, error) {
	archiveID = strings.TrimSpace(archiveID)
	if archiveID == "" {
		return nil, newAgentError(http.StatusBadRequest, "invalid_request", "archive_id is required")
	}
	if !s.canUserAccessArchive(u, archiveID) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "无归档访问权限或归档不存在")
	}
	report, err := s.store.GetReport(archiveID)
	if err != nil || report == nil {
		return nil, newAgentError(http.StatusNotFound, "not_found", "诊断报告生成中或不存在")
	}
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	sevFilter := strings.ToLower(strings.TrimSpace(severity))
	findings := make([]model.DiagnosisEvent, 0, len(report.Events))
	totalMatched := 0
	truncated := false
	for _, ev := range report.Events {
		if sevFilter != "" && strings.ToLower(ev.Severity) != sevFilter {
			continue
		}
		totalMatched++
		if len(findings) < limit {
			findings = append(findings, ev)
		} else {
			truncated = true
		}
	}
	resp := map[string]interface{}{
		"archive_id":       report.ArchiveID,
		"archive_name":     report.ArchiveName,
		"category":         report.Category,
		"status":           report.Status,
		"health_score":     report.HealthScore,
		"summary_text":     report.SummaryText,
		"total_events":     report.TotalEvents,
		"severity_summary": report.SeveritySummary,
		"suppressed_count": report.SuppressedCount,
		"root_causes":      report.RootCauses,
		"total_matched":    totalMatched,
		"truncated":        truncated,
		"findings":         findings,
		"analyzed_at":      report.AnalyzedAt,
	}
	if webURL := s.ensureArchiveShareURL(archiveID, u.Username); webURL != "" {
		resp["web_url"] = webURL
		resp["report_url"] = webURL
	}
	return resp, nil
}

type agentSearchLogsRequest struct {
	ArchiveID     string   `json:"archive_id"`
	Keyword       string   `json:"keyword"`
	Terms         []string `json:"terms,omitempty"`
	Operator      string   `json:"operator,omitempty"`
	FilePath      string   `json:"file_path,omitempty"`
	FilePaths     []string `json:"file_paths,omitempty"`
	IsRegex       bool     `json:"is_regex,omitempty"`
	CaseSensitive bool     `json:"case_sensitive,omitempty"`
	WholeWord     bool     `json:"whole_word,omitempty"`
	Level         string   `json:"level,omitempty"`
	StartTime     string   `json:"start_time,omitempty"`
	EndTime       string   `json:"end_time,omitempty"`
	Limit         int      `json:"limit,omitempty"`
	Offset        int      `json:"offset,omitempty"`
	ContextLines  int      `json:"context_lines,omitempty"`
	GroupByFile   bool     `json:"group_by_file,omitempty"`
}

func (s *Server) agentSearchLogs(ctx context.Context, u *model.User, req agentSearchLogsRequest) (*model.SearchResponse, error) {
	req.ArchiveID = strings.TrimSpace(req.ArchiveID)
	if req.ArchiveID == "" {
		return nil, newAgentError(http.StatusBadRequest, "invalid_request", "archive_id is required")
	}
	if !s.canUserAccessArchive(u, req.ArchiveID) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "无归档访问权限或归档不存在")
	}
	if !u.HasPermission(model.PermSearchQuery) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "缺少日志检索权限 (search:query)")
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}
	ctxLines := req.ContextLines
	if ctxLines < 0 {
		ctxLines = 0
	}
	if ctxLines > 10 {
		ctxLines = 10
	}
	offset := req.Offset
	if offset < 0 {
		offset = 0
	}
	q := model.SearchQuery{
		ArchiveID:     req.ArchiveID,
		Keyword:       req.Keyword,
		Terms:         req.Terms,
		Operator:      req.Operator,
		FilePath:      req.FilePath,
		FilePaths:     req.FilePaths,
		IsRegex:       req.IsRegex,
		CaseSensitive: req.CaseSensitive,
		WholeWord:     req.WholeWord,
		Level:         req.Level,
		StartTime:     req.StartTime,
		EndTime:       req.EndTime,
		Limit:         limit,
		PageSize:      limit,
		Offset:        offset,
		ContextLines:  ctxLines,
		GroupByFile:   req.GroupByFile,
	}
	resp, err := (&serverArchiveSearch{srv: s}).SearchArchive(ctx, u, req.ArchiveID, q)
	if err != nil {
		return nil, newAgentError(http.StatusBadRequest, "search_failed", err.Error())
	}
	return resp, nil
}

func (s *Server) agentReadLogLines(ctx context.Context, u *model.User, archiveID, relPath string, startLine, limit int) (map[string]interface{}, error) {
	archiveID = strings.TrimSpace(archiveID)
	relPath = strings.TrimSpace(relPath)
	if archiveID == "" || relPath == "" {
		return nil, newAgentError(http.StatusBadRequest, "invalid_request", "archive_id and path are required")
	}
	if !s.canUserAccessArchive(u, archiveID) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "无归档访问权限或归档不存在")
	}
	if model.IsInternalIndexFile(relPath) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "系统内部索引文件禁止直接读取")
	}
	cleanRel := filepath.Clean(relPath)
	if filepath.IsAbs(cleanRel) || cleanRel == "." || strings.HasPrefix(cleanRel, "..") {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "非法文件路径")
	}
	archive, err := s.store.GetArchive(archiveID)
	if err != nil || archive == nil {
		return nil, newAgentError(http.StatusNotFound, "not_found", "归档不存在")
	}
	if archive.Status != "ready" || archive.ExtractPath == "" {
		return nil, newAgentError(http.StatusBadRequest, "archive_unavailable", "日志归档尚未就绪")
	}
	if startLine <= 0 {
		startLine = 1
	}
	if limit <= 0 {
		limit = 100
	}
	if limit > 400 {
		limit = 400
	}

	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		targetURL := fmt.Sprintf("http://%s:%d/api/worker/storage/file-content?path=%s&extract_path=%s&start_line=%d&limit=%d",
			archive.StorageNodeIP, archive.StorageNodePort,
			url.QueryEscape(relPath), url.QueryEscape(archive.ExtractPath), startLine, limit)
		proxyCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		defer cancel()
		req, err := http.NewRequestWithContext(proxyCtx, http.MethodGet, targetURL, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		client := s.httpClient
		if client == nil {
			client = &http.Client{Timeout: 60 * time.Second}
		}
		resp, err := client.Do(req)
		if err != nil {
			return nil, newAgentError(http.StatusBadGateway, "worker_error", "读取存储节点文件失败: "+err.Error())
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		if resp.StatusCode != http.StatusOK {
			return nil, newAgentError(resp.StatusCode, "worker_error", strings.TrimSpace(string(body)))
		}
		var out map[string]interface{}
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, newAgentError(http.StatusBadGateway, "worker_invalid_response", err.Error())
		}
		return out, nil
	}

	fullPath := filepath.Join(archive.ExtractPath, cleanRel)
	if !model.IsSafeSubpath(archive.ExtractPath, fullPath) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "非法文件路径")
	}
	lines, hasMore, actualStart, totalLines, err := worker.ReadFileLinesWithIndexAndStart(fullPath, startLine, limit)
	if err != nil {
		return nil, newAgentError(http.StatusBadRequest, "read_failed", "无法读取文件: "+err.Error())
	}
	out := map[string]interface{}{
		"archive_id": archiveID,
		"file_path":  relPath,
		"start_line": actualStart,
		"line_count": len(lines),
		"lines":      lines,
		"has_more":   hasMore,
	}
	if totalLines > 0 {
		out["total_lines"] = totalLines
	}
	return out, nil
}

type agentReadLogByTimeRequest struct {
	ArchiveID string `json:"archive_id"`
	Path      string `json:"path"`
	Timestamp string `json:"timestamp"`
	Query     string `json:"query,omitempty"`
	WindowSec int    `json:"window_sec,omitempty"`
	Limit     int    `json:"limit,omitempty"`
}

func (s *Server) agentReadLogByTime(ctx context.Context, u *model.User, req agentReadLogByTimeRequest) (interface{}, error) {
	req.ArchiveID = strings.TrimSpace(req.ArchiveID)
	req.Path = strings.TrimSpace(req.Path)
	req.Timestamp = strings.TrimSpace(req.Timestamp)
	if req.ArchiveID == "" || req.Path == "" || req.Timestamp == "" {
		return nil, newAgentError(http.StatusBadRequest, "invalid_request", "archive_id, path, and timestamp are required")
	}
	if !s.canUserAccessArchive(u, req.ArchiveID) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "无归档访问权限或归档不存在")
	}
	if model.IsInternalIndexFile(req.Path) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "系统内部索引文件禁止直接读取")
	}
	archive, err := s.store.GetArchive(req.ArchiveID)
	if err != nil || archive == nil {
		return nil, newAgentError(http.StatusNotFound, "not_found", "归档不存在")
	}
	if archive.Status != "ready" || archive.ExtractPath == "" {
		return nil, newAgentError(http.StatusBadRequest, "archive_unavailable", "日志归档尚未就绪")
	}
	winSec := req.WindowSec
	if winSec <= 0 {
		winSec = 60
	}
	if winSec > 3600 {
		winSec = 3600
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > 300 {
		limit = 300
	}
	res, err := s.readLogByTime(ctx, archive, req.Path, req.Timestamp, req.Query, winSec, limit, "")
	if err != nil {
		return nil, newAgentError(http.StatusBadRequest, "read_by_time_failed", err.Error())
	}
	return res, nil
}

type agentCompareArchivesRequest struct {
	ArchiveIDA string   `json:"archive_id_a"`
	SubPathA   string   `json:"sub_path_a,omitempty"`
	ArchiveIDB string   `json:"archive_id_b"`
	SubPathB   string   `json:"sub_path_b,omitempty"`
	LogLevels  []string `json:"log_levels,omitempty"`
}

func (s *Server) agentCompareArchives(ctx context.Context, u *model.User, req agentCompareArchivesRequest) (map[string]interface{}, error) {
	req.ArchiveIDA = strings.TrimSpace(req.ArchiveIDA)
	req.ArchiveIDB = strings.TrimSpace(req.ArchiveIDB)
	if req.ArchiveIDA == "" || req.ArchiveIDB == "" {
		return nil, newAgentError(http.StatusBadRequest, "invalid_request", "archive_id_a and archive_id_b are required")
	}
	if !u.HasPermission(model.PermDiffView) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "缺少差分对比权限 (diff:view)")
	}
	if !s.canUserAccessArchive(u, req.ArchiveIDA) || !s.canUserAccessArchive(u, req.ArchiveIDB) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "无权访问指定的基准或目标归档")
	}
	if s.diffSem != nil {
		select {
		case s.diffSem <- struct{}{}:
			defer func() { <-s.diffSem }()
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	report, err := s.CompareArchiveScopesWithOptionsContext(ctx, req.ArchiveIDA, req.SubPathA, req.ArchiveIDB, req.SubPathB, req.LogLevels)
	if err != nil {
		return nil, newAgentError(http.StatusBadRequest, "diff_failed", err.Error())
	}
	addedFiles := report.AddedFiles
	if len(addedFiles) > 50 {
		addedFiles = addedFiles[:50]
	}
	removedFiles := report.RemovedFiles
	if len(removedFiles) > 50 {
		removedFiles = removedFiles[:50]
	}
	newFatal := report.NewFatalEvents
	if len(newFatal) > 50 {
		newFatal = newFatal[:50]
	}
	newTpls := report.NewTemplates
	if len(newTpls) > 30 {
		newTpls = newTpls[:30]
	}
	surging := report.SurgingTemplates
	if len(surging) > 30 {
		surging = surging[:30]
	}
	return map[string]interface{}{
		"archive_id_a":      report.ArchiveIDA,
		"archive_name_a":    report.ArchiveNameA,
		"archive_id_b":      report.ArchiveIDB,
		"archive_name_b":    report.ArchiveNameB,
		"total_files_a":     report.TotalFilesA,
		"total_files_b":     report.TotalFilesB,
		"total_events_a":    report.TotalEventsA,
		"total_events_b":    report.TotalEventsB,
		"severity_a":        report.SeverityA,
		"severity_b":        report.SeverityB,
		"added_files":       addedFiles,
		"removed_files":     removedFiles,
		"new_fatal_events":  newFatal,
		"new_templates":     newTpls,
		"surging_templates": surging,
		"suppressed_noises": report.SuppressedNoises,
		"summary_text":      report.SummaryText,
		"analyzed_at":       report.AnalyzedAt,
		"truncated":         len(report.AddedFiles) > 50 || len(report.RemovedFiles) > 50 || len(report.NewFatalEvents) > 50 || len(report.NewTemplates) > 30 || len(report.SurgingTemplates) > 30,
	}, nil
}

func (s *Server) agentSearchLogKB(ctx context.Context, u *model.User, query, component string, topK int) (map[string]interface{}, error) {
	if u == nil || u.Status != "active" || u.Role == "guest" {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "无权检索 LogKB 知识库")
	}
	query = strings.TrimSpace(query)
	if query == "" {
		return nil, newAgentError(http.StatusBadRequest, "invalid_request", "query is required")
	}
	if topK <= 0 {
		topK = 5
	}
	if topK > 20 {
		topK = 20
	}
	hits := s.searchLogKBBundles(ctx, query, strings.TrimSpace(component), nil, topK)
	if hits == nil {
		hits = []model.LogKBSearchHit{}
	}
	return map[string]interface{}{
		"query":     query,
		"component": strings.TrimSpace(component),
		"total":     len(hits),
		"hits":      hits,
	}, nil
}

type agentCreateTaskRequest struct {
	Kind                 string   `json:"kind,omitempty"` // squad | solo
	SquadID              string   `json:"squad_id,omitempty"`
	AgentID              string   `json:"agent_id,omitempty"` // alias for direct_agent_id
	DirectAgentID        string   `json:"direct_agent_id,omitempty"`
	ArchiveID            string   `json:"archive_id,omitempty"`
	Title                string   `json:"title"`
	Description          string   `json:"description,omitempty"`
	WorkflowType         string   `json:"workflow_type,omitempty"`
	Priority             int      `json:"priority,omitempty"`
	WindowStart          string   `json:"window_start,omitempty"`
	WindowEnd            string   `json:"window_end,omitempty"`
	EnableLogKBPreTriage *bool    `json:"enable_logkb_pre_triage,omitempty"`
	LogKBTopK            int      `json:"logkb_top_k,omitempty"`
	ExtraSkillIDs        []string `json:"extra_skill_ids,omitempty"`
	DispatchMode         string   `json:"dispatch_mode,omitempty"`
	StagePresetID        string   `json:"stage_preset_id,omitempty"`
	RequireAgents        []string `json:"require_agents,omitempty"`
	ExcludeAgents        []string `json:"exclude_agents,omitempty"`
	TargetComponents     []string `json:"target_components,omitempty"`
	IdempotencyKey       string   `json:"idempotency_key,omitempty"`
	CallbackURL          string   `json:"callback_url,omitempty"`
	CallbackSecret       string   `json:"callback_secret,omitempty"`
	TriggerSource        string   `json:"trigger_source,omitempty"`
	ExternalChannel      string   `json:"external_channel,omitempty"`
	ExternalGroupID      string   `json:"external_group_id,omitempty"`
	ExternalThreadID     string   `json:"external_thread_id,omitempty"`
	ExternalMessageID    string   `json:"external_message_id,omitempty"`
}

func (s *Server) agentCreateTask(u *model.User, req agentCreateTaskRequest) (*model.DiagnosisJob, bool, error) {
	if s.cfg != nil && s.cfg.HAMode != "" && s.cfg.HAMode != "standalone" {
		return nil, false, newAgentError(http.StatusBadRequest, "unsupported_ha_mode", "多 Agent 诊断当前仅支持 standalone Manager")
	}
	if req.Priority < 0 || req.Priority > 3 {
		return nil, false, newAgentError(http.StatusBadRequest, "invalid_request", "priority must be 0..3")
	}
	req.WorkflowType = strings.TrimSpace(req.WorkflowType)
	if req.WorkflowType != "" && req.WorkflowType != "generic" && req.WorkflowType != "diagnostic" {
		return nil, false, newAgentError(http.StatusBadRequest, "invalid_request", "workflow_type 只能为 generic 或 diagnostic")
	}
	req.CallbackURL = strings.TrimSpace(req.CallbackURL)
	if err := validateCallbackURL(req.CallbackURL); err != nil {
		return nil, false, err
	}
	req.IdempotencyKey = strings.TrimSpace(req.IdempotencyKey)
	if len(req.IdempotencyKey) > 128 {
		return nil, false, newAgentError(http.StatusBadRequest, "invalid_request", "idempotency_key 长度不能超过 128 字节")
	}
	if req.IdempotencyKey != "" {
		if jobs, err := s.store.ListDiagnoses(); err == nil {
			for i := len(jobs) - 1; i >= 0; i-- {
				j := jobs[i]
				if j.Owner == u.Username && j.IdempotencyKey == req.IdempotencyKey {
					return sanitizeJobSecrets(&j), true, nil
				}
			}
		}
	}

	req.ArchiveID = strings.TrimSpace(req.ArchiveID)
	var archive *model.LogArchive
	if req.ArchiveID != "" {
		if !s.canUserAccessArchive(u, req.ArchiveID) {
			return nil, false, newAgentError(http.StatusForbidden, "forbidden", "无归档访问权限")
		}
		var e error
		archive, e = s.store.GetArchive(req.ArchiveID)
		if e != nil || archive == nil || archive.Status != "ready" || archive.ExtractPath == "" {
			return nil, false, newAgentError(http.StatusBadRequest, "archive_unavailable", "归档尚未就绪")
		}
	}

	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		return nil, false, err
	}

	agentID := strings.TrimSpace(req.DirectAgentID)
	if agentID == "" {
		agentID = strings.TrimSpace(req.AgentID)
	}
	squadID := strings.TrimSpace(req.SquadID)
	isSolo := strings.EqualFold(strings.TrimSpace(req.Kind), "solo") || (squadID == "" && agentID != "")

	var job *model.DiagnosisJob
	if isSolo {
		if agentID == "" {
			return nil, false, newAgentError(http.StatusBadRequest, "invalid_request", "agent_id is required for solo task")
		}
		for _, ag := range cfg.Agents {
			if ag.ID == agentID && !diagnosis.CanUserUseAgent(u, ag) {
				return nil, false, newAgentError(http.StatusForbidden, "forbidden", "无权使用所选专家 Agent")
			}
		}
		job, err = diagnosis.NewSoloJob(u.Username, strings.TrimSpace(req.Title), strings.TrimSpace(req.Description), agentID, req.ArchiveID, cfg)
	} else {
		if squadID == "" {
			return nil, false, newAgentError(http.StatusBadRequest, "invalid_request", "squad_id is required for squad task")
		}
		for _, sq := range cfg.Squads {
			if sq.ID == squadID && !diagnosis.CanUserUseSquad(u, sq) {
				return nil, false, newAgentError(http.StatusForbidden, "forbidden", "无权使用所选小队")
			}
		}
		var overrides *model.SquadDispatchOverrides
		if strings.TrimSpace(req.DispatchMode) != "" || strings.TrimSpace(req.StagePresetID) != "" || len(req.RequireAgents) > 0 || len(req.ExcludeAgents) > 0 || len(req.TargetComponents) > 0 {
			overrides = &model.SquadDispatchOverrides{
				DispatchMode:     strings.TrimSpace(req.DispatchMode),
				StagePresetID:    strings.TrimSpace(req.StagePresetID),
				RequireAgents:    req.RequireAgents,
				ExcludeAgents:    req.ExcludeAgents,
				TargetComponents: req.TargetComponents,
			}
		}
		var arcTags []string
		if archive != nil {
			arcTags = archive.Tags
		}
		job, err = diagnosis.NewSquadJobWithOptions(u.Username, strings.TrimSpace(req.Title), strings.TrimSpace(req.Description), squadID, req.ArchiveID, cfg, diagnosis.SquadJobOptions{
			ArchiveTags:       arcTags,
			DispatchOverrides: overrides,
		})
	}
	if err != nil {
		return nil, false, newAgentError(http.StatusBadRequest, "invalid_request", err.Error())
	}

	if len(req.ExtraSkillIDs) > 0 {
		job.ExtraSkillIDs = req.ExtraSkillIDs
		job.Config.Skills = cfg.Skills
		diagnosis.PrepareJobSkillSnapshot(job)
	}
	if archive != nil {
		job.ArchiveName = archive.Filename
		job.ArchiveRemark = archive.Remark
		job.ArchiveTags = archive.Tags
		if len(archive.Tags) > 0 {
			job.ArchiveTag = archive.Tags[0]
		}
	}
	if req.WorkflowType != "" && job.Squad != nil {
		job.Squad.WorkflowType = req.WorkflowType
		if job.EffectiveWorkflowType() == "diagnostic" && job.ArchiveID == "" {
			return nil, false, newAgentError(http.StatusBadRequest, "invalid_request", "专业日志诊断流程小队必须关联具体的日志归档")
		}
	}
	job.Priority = req.Priority
	job.WindowStart = strings.TrimSpace(req.WindowStart)
	job.WindowEnd = strings.TrimSpace(req.WindowEnd)
	if req.EnableLogKBPreTriage != nil {
		job.EnableLogKBPreTriage = *req.EnableLogKBPreTriage
	}
	if job.EnableLogKBPreTriage && job.Kind == "squad" {
		topK := req.LogKBTopK
		if topK <= 0 && job.Squad != nil {
			topK = job.Squad.EffectiveDiagnosticConfig().LogKBTopK
		}
		if topK <= 0 {
			topK = 8
		}
		s.runSquadLogKBPreTriage(context.Background(), job, req.ArchiveID, req.Title, req.Description, topK)
	}
	job.IdempotencyKey = req.IdempotencyKey
	job.CallbackURL = req.CallbackURL
	job.CallbackSecret = req.CallbackSecret
	job.ExternalChannel = strings.TrimSpace(req.ExternalChannel)
	job.ExternalGroupID = strings.TrimSpace(req.ExternalGroupID)
	job.ExternalThreadID = strings.TrimSpace(req.ExternalThreadID)
	job.ExternalMessageID = strings.TrimSpace(req.ExternalMessageID)
	if strings.TrimSpace(req.TriggerSource) != "" {
		job.TriggerSource = strings.TrimSpace(req.TriggerSource)
	} else {
		job.TriggerSource = "agent_api"
	}
	job.TriggerActor = u.Username

	if err := s.store.CreateDiagnosis(job); err != nil {
		return nil, false, err
	}
	s.notifyTaskAvailable()
	return sanitizeJobSecrets(job), false, nil
}

type agentBlockingAnswer struct {
	ID     string   `json:"id,omitempty"`
	Prompt string   `json:"prompt,omitempty"`
	Values []string `json:"values,omitempty"`
}

func (s *Server) agentAnswerBlockingQuestion(u *model.User, jobID, guidance string, answers []agentBlockingAnswer, requireManage bool) error {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return newAgentError(http.StatusBadRequest, "invalid_request", "job_id is required")
	}
	existing, err := s.store.GetDiagnosis(jobID)
	if err != nil || existing == nil {
		return newAgentError(http.StatusNotFound, "not_found", "任务不存在")
	}
	if !s.canViewDiagnosis(u, existing) {
		return newAgentError(http.StatusForbidden, "forbidden", "无任务访问权限")
	}
	if requireManage && !canManageSquadTask(u, existing) {
		return newAgentError(http.StatusForbidden, "forbidden", fmt.Sprintf("该任务由 %s 发起，仅发起人或管理员可以答复恢复", existing.Owner))
	}

	lines := []string{}
	if g := strings.TrimSpace(guidance); g != "" {
		lines = append(lines, g)
	}
	if len(answers) > 0 {
		lines = append(lines, "【人工澄清回答】")
		for _, a := range answers {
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
	combined := strings.Join(lines, "\n")
	if strings.TrimSpace(combined) == "" {
		return newAgentError(http.StatusBadRequest, "invalid_request", "guidance or answers is required")
	}
	err = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
		if !s.canViewDiagnosis(u, j) {
			return errors.New("无任务访问权限")
		}
		if requireManage && !canManageSquadTask(u, j) {
			return errors.New("仅发起人或管理员可以答复恢复此任务")
		}
		if j.IsSolo() {
			return diagnosis.ResumeSolo(j, combined, time.Now().UTC(), u.Username)
		}
		return diagnosis.ResumeSquad(j, combined, time.Now().UTC(), u.Username)
	})
	if err != nil {
		return newAgentError(http.StatusConflict, "resume_failed", err.Error())
	}
	s.notifyTaskAvailable()
	return nil
}

func (s *Server) agentPostTaskComment(u *model.User, jobID, issueID, content string) error {
	jobID = strings.TrimSpace(jobID)
	content = strings.TrimSpace(content)
	if jobID == "" || content == "" {
		return newAgentError(http.StatusBadRequest, "invalid_request", "job_id and content are required")
	}
	existing, err := s.store.GetDiagnosis(jobID)
	if err != nil || existing == nil {
		return newAgentError(http.StatusNotFound, "not_found", "任务不存在")
	}
	if !s.canViewDiagnosis(u, existing) {
		return newAgentError(http.StatusForbidden, "forbidden", "无任务访问权限")
	}
	var spawnedMentions int
	err = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
		if !s.canViewDiagnosis(u, j) {
			return errors.New("无任务访问权限")
		}
		if j.Kind == "squad" {
			spawned, e := diagnosis.PostSquadDiscussionWithMentions(j, u.Username, issueID, content, time.Now().UTC())
			spawnedMentions = len(spawned)
			return e
		}
		return diagnosis.PostHumanGuidance(j, u.Username, issueID, content, time.Now().UTC())
	})
	if err != nil {
		return newAgentError(http.StatusConflict, "comment_failed", err.Error())
	}
	if spawnedMentions > 0 {
		s.notifyTaskAvailable()
	}
	if updated, e := s.store.GetDiagnosis(jobID); e == nil && updated.Kind == "squad" {
		s.notifyMentionsInDiscussion(updated, u.Username, issueID, content)
	}
	return nil
}

func (s *Server) agentSendSoloTurn(u *model.User, jobID, message string, resetSession bool) (map[string]interface{}, error) {
	jobID = strings.TrimSpace(jobID)
	message = strings.TrimSpace(message)
	if jobID == "" || message == "" {
		return nil, newAgentError(http.StatusBadRequest, "invalid_request", "job_id and message are required")
	}
	existing, err := s.store.GetDiagnosis(jobID)
	if err != nil || existing == nil {
		return nil, newAgentError(http.StatusNotFound, "not_found", "任务不存在")
	}
	if !s.canViewDiagnosis(u, existing) || !canManageSquadTask(u, existing) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "无权操作此任务")
	}
	var createdTurn *model.SoloTurn
	err = s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
		if !s.canViewDiagnosis(u, job) {
			return errors.New("无任务访问权限")
		}
		t, e := diagnosis.SendSoloTurn(job, message, time.Now().UTC(), u.Username, resetSession)
		if e != nil {
			return e
		}
		createdTurn = t
		return nil
	})
	if err != nil {
		return nil, newAgentError(http.StatusConflict, "turn_rejected", err.Error())
	}
	s.notifyTaskAvailable()
	st := "in_progress"
	if updated, gErr := s.store.GetDiagnosis(jobID); gErr == nil && updated != nil && len(updated.Issues) > 0 {
		st = updated.Issues[0].Status
	}
	return map[string]interface{}{
		"ok":     true,
		"job_id": jobID,
		"status": st,
		"turn":   createdTurn,
	}, nil
}

func (s *Server) agentGetTaskResult(u *model.User, jobID string, maxReportChars int) (map[string]interface{}, error) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return nil, newAgentError(http.StatusBadRequest, "invalid_request", "job_id is required")
	}
	job, err := s.store.GetDiagnosis(jobID)
	if err != nil || job == nil {
		return nil, newAgentError(http.StatusNotFound, "not_found", "任务不存在")
	}
	if !s.canViewDiagnosis(u, job) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "无任务访问权限")
	}
	if maxReportChars <= 0 {
		maxReportChars = 16000
	}
	if maxReportChars > 64000 {
		maxReportChars = 64000
	}

	st, phase := jobRootStatusPhase(job)
	waiting, _ := jobWaitingHumanInfo(job)

	summary, verdict, rootCause, finalReport := "", "", "", ""
	var blockingQs []model.DiagnosisBlockingQuestion
	if len(job.Issues) > 0 {
		root := job.Issues[0]
		summary = root.Error
		if root.Result != nil {
			if root.Result.Summary != "" {
				summary = root.Result.Summary
			}
			verdict = root.Result.Verdict
			rootCause = root.Result.RootCauseComponent
			finalReport = root.Result.Report
			if len(root.Result.BlockingQuestions) > 0 {
				blockingQs = root.Result.BlockingQuestions
			}
		}
	}
	// Fallback to the latest completed stage result if root summary/report is empty.
	if finalReport == "" || len(blockingQs) == 0 {
		for i := len(job.Issues) - 1; i >= 1; i-- {
			iss := job.Issues[i]
			if iss.Result == nil {
				continue
			}
			if finalReport == "" && iss.Result.Report != "" && (iss.Status == "done" || iss.Status == "in_review") {
				finalReport = iss.Result.Report
				if summary == "" {
					summary = iss.Result.Summary
				}
				if verdict == "" {
					verdict = iss.Result.Verdict
				}
				if rootCause == "" {
					rootCause = iss.Result.RootCauseComponent
				}
			}
			if len(blockingQs) == 0 && len(iss.Result.BlockingQuestions) > 0 && (iss.Status == "blocked" || st == "blocked") {
				blockingQs = iss.Result.BlockingQuestions
			}
		}
	}
	finalReport, reportTruncated := truncateRunes(finalReport, maxReportChars)

	var acceptance map[string]interface{}
	if job.Acceptance != nil {
		passed, failed := 0, 0
		for _, chk := range job.Acceptance.Checks {
			switch chk.Status {
			case "passed":
				passed++
			case "failed":
				failed++
			}
		}
		acceptance = map[string]interface{}{
			"status":         job.Acceptance.Status,
			"criteria_total": len(job.Acceptance.Criteria),
			"passed":         passed,
			"failed":         failed,
			"checks":         job.Acceptance.Checks,
		}
	}

	evLimit := len(job.Evidence)
	if evLimit > 24 {
		evLimit = 24
	}
	evidence := make([]map[string]interface{}, 0, evLimit)
	for i := 0; i < evLimit; i++ {
		ev := job.Evidence[i]
		excerpt, _ := truncateRunes(ev.Content, 500)
		evidence = append(evidence, map[string]interface{}{
			"id":         ev.ID,
			"issue_id":   ev.IssueID,
			"file":       ev.File,
			"line_start": ev.LineStart,
			"line_end":   ev.LineEnd,
			"excerpt":    excerpt,
		})
	}

	stages := make([]map[string]interface{}, 0, len(job.Issues))
	for _, iss := range job.Issues {
		if iss.Kind == "root" {
			continue
		}
		issSummary := ""
		if iss.Result != nil {
			issSummary, _ = truncateRunes(iss.Result.Summary, 400)
		}
		stages = append(stages, map[string]interface{}{
			"id":       iss.ID,
			"kind":     iss.Kind,
			"agent_id": iss.AgentID,
			"title":    iss.Title,
			"status":   iss.Status,
			"phase":    iss.Phase,
			"summary":  issSummary,
			"error":    iss.Error,
		})
	}

	resp := map[string]interface{}{
		"job_id":               job.ID,
		"kind":                 job.Kind,
		"title":                job.Symptom,
		"status":               st,
		"phase":                phase,
		"owner":                job.Owner,
		"archive_id":           job.ArchiveID,
		"duration_ms":          job.ComputeDurationMs(),
		"created_at":           job.CreatedAt,
		"updated_at":           job.UpdatedAt,
		"waiting_human":        waiting,
		"summary":              summary,
		"verdict":              verdict,
		"root_cause_component": rootCause,
		"final_report":         finalReport,
		"report_truncated":     reportTruncated,
		"evidence_count":       len(job.Evidence),
		"evidence":             evidence,
		"stages":               stages,
	}
	if webURL := s.ensureJobShareURL(job.ID, job.ArchiveID, u.Username); webURL != "" {
		resp["web_url"] = webURL
		resp["report_url"] = webURL
	}
	if len(job.Artifacts) > 0 {
		s.populateJobArtifactLinks(job, u.Username)
		arts := make([]map[string]interface{}, 0, len(job.Artifacts))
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
	if acceptance != nil {
		resp["acceptance"] = acceptance
	}
	if len(blockingQs) > 0 {
		resp["blocking_questions"] = blockingQs
	}
	if job.IsSolo() && len(job.SoloTurns) > 0 {
		turns := make([]map[string]interface{}, 0, len(job.SoloTurns))
		for _, tr := range job.SoloTurns {
			trReport, _ := truncateRunes(tr.Report, 2000)
			turns = append(turns, map[string]interface{}{
				"turn":         tr.Turn,
				"issue_id":     tr.IssueID,
				"status":       tr.Status,
				"prompt":       tr.Prompt,
				"summary":      tr.Summary,
				"report":       trReport,
				"error":        tr.Error,
				"created_at":   tr.CreatedAt,
				"completed_at": tr.CompletedAt,
			})
		}
		resp["solo_turns"] = turns
	}
	return resp, nil
}

func isAgentWaitCompleteStatus(status string) bool {
	switch status {
	case "done", "failed", "cancelled", "blocked":
		return true
	default:
		return false
	}
}

func (s *Server) agentWaitForTask(ctx context.Context, u *model.User, jobID string, timeoutSec int) (map[string]interface{}, error) {
	jobID = strings.TrimSpace(jobID)
	if jobID == "" {
		return nil, newAgentError(http.StatusBadRequest, "invalid_request", "job_id is required")
	}
	job, err := s.store.GetDiagnosis(jobID)
	if err != nil || job == nil {
		return nil, newAgentError(http.StatusNotFound, "not_found", "任务不存在")
	}
	if !s.canViewDiagnosis(u, job) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "无任务访问权限")
	}
	if timeoutSec <= 0 {
		timeoutSec = 20
	}
	if timeoutSec > 55 {
		timeoutSec = 55
	}
	started := time.Now()
	deadline := started.Add(time.Duration(timeoutSec) * time.Second)
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	for {
		cur, gErr := s.store.GetDiagnosis(jobID)
		if gErr != nil || cur == nil {
			return nil, newAgentError(http.StatusNotFound, "not_found", "任务不存在")
		}
		st, _ := jobRootStatusPhase(cur)
		if isAgentWaitCompleteStatus(st) {
			res, err := s.agentGetTaskResult(u, jobID, 16000)
			if err != nil {
				return nil, err
			}
			return map[string]interface{}{
				"completed": true,
				"timed_out": false,
				"waited_ms": time.Since(started).Milliseconds(),
				"result":    res,
			}, nil
		}
		if time.Now().After(deadline) {
			res, err := s.agentGetTaskResult(u, jobID, 16000)
			if err != nil {
				return nil, err
			}
			return map[string]interface{}{
				"completed": false,
				"timed_out": true,
				"waited_ms": time.Since(started).Milliseconds(),
				"result":    res,
			}, nil
		}
		select {
		case <-ctx.Done():
			res, _ := s.agentGetTaskResult(u, jobID, 16000)
			return map[string]interface{}{
				"completed": false,
				"timed_out": true,
				"waited_ms": time.Since(started).Milliseconds(),
				"result":    res,
			}, nil
		case <-ticker.C:
		}
	}
}
