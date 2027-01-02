package manager

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/console"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func diagnosisJSON(w http.ResponseWriter, status int, v interface{}) {
	writeJSON(w, status, v)
}
func diagnosisDecode(w http.ResponseWriter, r *http.Request, v interface{}) error {
	return diagnosisDecodeLimit(w, r, v, 256<<10)
}

func diagnosisDecodeLimit(w http.ResponseWriter, r *http.Request, v interface{}, maxBytes int64) error {
	if maxBytes <= 0 {
		maxBytes = 256 << 10
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBytes)
	d := json.NewDecoder(r.Body)
	d.DisallowUnknownFields()
	if err := d.Decode(v); err != nil {
		return err
	}
	if err := d.Decode(&struct{}{}); err != io.EOF {
		return errors.New("expected one JSON object")
	}
	return nil
}
func diagnosisError(w http.ResponseWriter, err error) {
	status := http.StatusBadRequest
	if errors.Is(err, store.ErrDiagnosisNotFound) {
		status = http.StatusNotFound
	}
	if errors.Is(err, diagnosis.ErrConflict) {
		status = http.StatusConflict
	}
	if errors.Is(err, ErrStandbyNode) {
		status = http.StatusServiceUnavailable
	}
	var capErr *store.DiagnosisCapacityError
	if errors.As(err, &capErr) || errors.Is(err, store.ErrDiagnosisCapacityExceeded) {
		retryAfter := 15
		if capErr != nil && capErr.RetryAfterSec > 0 {
			retryAfter = capErr.RetryAfterSec
		}
		w.Header().Set("Retry-After", strconv.Itoa(retryAfter))
		status = http.StatusTooManyRequests
	}
	http.Error(w, err.Error(), status)
}

func (s *Server) handleDiagnosis(w http.ResponseWriter, r *http.Request) {
	if active, _ := s.isSchedulerActive(); !active {
		http.Error(w, "当前为 HA Standby 备节点，多 Agent 调度仅在 Active 主节点开放", http.StatusServiceUnavailable)
		return
	}
	path := strings.Trim(strings.TrimPrefix(r.URL.Path, "/api/diagnosis/"), "/")
	parts := strings.Split(path, "/")
	if parts[0] == "client-packages" {
		s.handleClientPackages(w, r, parts[1:])
		return
	}
	if parts[0] == "client" {
		s.handleDiagnosisClient(w, r, parts[1:])
		return
	}
	if parts[0] == "log-analysis-download" {
		s.handleLogAnalysisDownload(w, r)
		return
	}
	if parts[0] == "autopilot-webhooks" {
		s.handleAutopilotWebhook(w, r, parts[1:])
		return
	}
	u, err := s.authenticateStrictHeader(r)
	if err != nil {
		http.Error(w, "需要有效登录凭据", http.StatusUnauthorized)
		return
	}
	if u.Status != "active" {
		http.Error(w, "用户状态无效", http.StatusForbidden)
		return
	}
	if u.Role == "guest" {
		// 访客模式仅允许只读查询诊断任务 (GET /api/diagnosis/jobs/...)，严禁任何写操作
		if r.Method != http.MethodGet || parts[0] != "jobs" {
			http.Error(w, "无权执行诊断操作", http.StatusForbidden)
			return
		}
	}
	if parts[0] == "operations" {
		s.handleContextOperations(w, r, parts, u)
		return
	}
	if parts[0] == "skills" {
		s.handleSkills(w, r, parts, u)
		return
	}
	if parts[0] == "squad-tasks" {
		s.handleSquadTasks(w, r, parts, u)
		return
	}
	if parts[0] == "squads" {
		s.handleSquadsMeta(w, r, parts, u)
		return
	}
	if parts[0] == "tasks" {
		s.handleDiagnosisTasksAPI(w, r, parts, u)
		return
	}
	if parts[0] == "autopilots" {
		s.handleAutopilots(w, r, parts, u)
		return
	}
	if parts[0] == "inbox" {
		s.handleInbox(w, r, parts, u)
		return
	}
	if parts[0] == "analytics" {
		s.handleAnalytics(w, r, u)
		return
	}
	if parts[0] == "config" || parts[0] == "runtimes" {
		permission := model.PermDiagnosisManage
		if parts[0] == "runtimes" {
			permission = model.PermRuntimeManage
		}
		storageGet := parts[0] == "runtimes" && len(parts) == 3 && parts[2] == "storage" && r.Method == http.MethodGet
		skillsGet := parts[0] == "runtimes" && len(parts) == 3 && parts[2] == "skills" && r.Method == http.MethodGet
		skillsImport := parts[0] == "runtimes" && len(parts) == 4 && parts[2] == "skills" && parts[3] == "import" && r.Method == http.MethodPost
		executorGet := parts[0] == "runtimes" && len(parts) == 4 && parts[2] == "executors" && r.Method == http.MethodGet
		executorTestGet := parts[0] == "runtimes" && len(parts) == 6 && parts[2] == "executors" && parts[4] == "test" && r.Method == http.MethodGet
		upgradeLogsGet := parts[0] == "runtimes" && len(parts) == 3 && parts[2] == "upgrade-logs" && r.Method == http.MethodGet
		readOnly := (len(parts) == 1 || storageGet || skillsGet || executorGet || executorTestGet || upgradeLogsGet) && r.Method == http.MethodGet && (u.Role == model.RoleUser || u.Role == model.RoleAdmin || u.HasPermission(permission))
		if skillsImport && u.HasPermission(model.PermDiagnosisManage) {
			s.handleDiagnosisAdmin(w, r, parts, u)
			return
		}
		upgrade := parts[0] == "runtimes" && len(parts) > 1 && parts[1] == "upgrade"
		if (!readOnly && !u.HasPermission(permission)) || (upgrade && u.Role != "admin") {
			http.Error(w, "无此配置的变更权限", http.StatusForbidden)
			return
		}
		s.handleDiagnosisAdmin(w, r, parts, u)
		return
	}
	if parts[0] == "file-analyses" {
		s.handleFileAnalysis(w, r, u)
		return
	}
	if parts[0] == "preflight" {
		s.handleDiagnosisPreflight(w, r, u)
		return
	}
	if parts[0] != "jobs" {
		http.NotFound(w, r)
		return
	}
	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			archiveFilter := strings.TrimSpace(r.URL.Query().Get("archive_id"))
			jobs, e := s.store.ListDiagnoses()
			if e != nil {
				diagnosisError(w, e)
				return
			}
			archiveMap := make(map[string]*model.LogArchive)
			if allArcs, err := s.store.ListArchives("", true); err == nil {
				for _, a := range allArcs {
					archiveMap[a.ID] = a
				}
			}
			out := []map[string]interface{}{}
			for n := len(jobs) - 1; n >= 0 && len(out) < 100; n-- {
				j := &jobs[n]
				if j.Kind == "squad" || j.Kind == "solo" {
					continue
				}
				if archiveFilter != "" && j.ArchiveID != archiveFilter {
					continue
				}
				if s.canViewDiagnosis(u, j) {
					gaps := 0
					for _, issue := range j.Issues {
						if issue.Unverified && issue.Kind != "root" {
							gaps++
						}
					}
					durationMs := j.ComputeDurationMs()
					archiveTag, archiveName, archiveRemark := j.ArchiveTag, j.ArchiveName, j.ArchiveRemark
					archiveTags := j.ArchiveTags
					if j.ArchiveID != "" {
						if arc, ok := archiveMap[j.ArchiveID]; ok && arc != nil {
							if len(arc.Tags) > 0 {
								archiveTag = arc.Tags[0]
								archiveTags = arc.Tags
							}
							if arc.Filename != "" {
								archiveName = arc.Filename
							}
							if arc.Remark != "" {
								archiveRemark = arc.Remark
							}
						}
					}
					out = append(out, map[string]interface{}{
						"id":               j.ID,
						"archive_id":       j.ArchiveID,
						"archive_tag":      archiveTag,
						"archive_tags":     archiveTags,
						"archive_name":     archiveName,
						"archive_remark":   archiveRemark,
						"title":            j.Symptom,
						"status":           j.Issues[0].Status,
						"created_at":       j.CreatedAt,
						"updated_at":       j.UpdatedAt,
						"duration_ms":      durationMs,
						"issue_count":      len(j.Issues),
						"problem_count":    len(j.Problems),
						"unverified_count": gaps,
						"owner":            j.Owner,
						"can_manage":       u.Role == "admin" || u.Username == j.Owner,
					})
				}
			}
			diagnosisJSON(w, 200, out)
		case http.MethodPost:
			var body struct {
				ArchiveID     string   `json:"archive_id"`
				Symptom       string   `json:"symptom"`
				Priority      int      `json:"priority"`
				WindowStart   string   `json:"window_start,omitempty"`
				WindowEnd     string   `json:"window_end,omitempty"`
				Force         bool     `json:"force,omitempty"`
				ExtraSkillIDs []string `json:"extra_skill_ids,omitempty"`
			}
			if err := diagnosisDecode(w, r, &body); err != nil {
				diagnosisError(w, err)
				return
			}
			body.Symptom = strings.TrimSpace(body.Symptom)
			if body.Symptom == "" {
				http.Error(w, "请提供具体的故障现象描述", 400)
				return
			}
			if !s.canUserAccessArchive(u, body.ArchiveID) {
				http.Error(w, "无归档访问权限", 403)
				return
			}
			archive, e := s.store.GetArchive(body.ArchiveID)
			if e != nil || archive.Status != "ready" || archive.ExtractPath == "" {
				http.Error(w, "归档尚未就绪", 400)
				return
			}
			cfg, e := s.store.GetDiagnosisConfig()
			if e != nil {
				diagnosisError(w, e)
				return
			}
			runtimes, e := s.store.ListDiagnosisRuntimes()
			if e != nil {
				diagnosisError(w, e)
				return
			}
			now := time.Now().UTC()
			triageCtx, cancelTriage := context.WithTimeout(r.Context(), 30*time.Second)
			triage := diagnosis.TriageWithSREAgent(triageCtx, s.sreCompleteFunc(u.Username), body.Symptom, cfg)
			cancelTriage()
			preflight := diagnosis.CheckPreflightWithTriage(cfg, body.Symptom, runtimes, now, triage)
			if !body.Force && !preflight.Ready {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusConflict)
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"error":            "前置存活预检未通过：" + preflight.Summary,
					"preflight_failed": true,
					"preflight":        preflight,
				})
				return
			}
			job, e := diagnosis.NewJobWithTriage(u.Username, body.ArchiveID, body.Symptom, cfg, triage)
			if e != nil {
				diagnosisError(w, e)
				return
			}
			if len(body.ExtraSkillIDs) > 0 {
				job.ExtraSkillIDs = body.ExtraSkillIDs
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
			if len(job.Issues) > 0 {
				verdict := "通过"
				if !preflight.Ready {
					verdict = "未通过"
				} else if preflight.HasWarning {
					verdict = "告警运行"
				}
				diagnosis.Event(job, job.Issues[0].ID, "job.preflight", fmt.Sprintf("前置环境与依赖检查: %s (%s)", verdict, preflight.Summary))
			}
			if preflight.HasOffline {
				for _, reqAgent := range preflight.RequiredAgents {
					if reqAgent.Status == "offline" {
						for idx := range job.Issues {
							iss := &job.Issues[idx]
							if iss.AgentID == reqAgent.AgentID || (iss.Component != "" && iss.Component == reqAgent.Component) {
								diagnosis.ReportProblem(job, iss, "agent_offline", "warning", fmt.Sprintf("专家 [%s] 执行器当前离线：%s", reqAgent.AgentName, reqAgent.Reason), now)
							}
						}
					}
				}
			}
			if body.Priority < 0 || body.Priority > 3 {
				http.Error(w, "priority must be 0..3", 400)
				return
			}
			job.Priority = body.Priority
			var start, end time.Time
			for _, item := range []struct {
				value  string
				target *time.Time
			}{{body.WindowStart, &start}, {body.WindowEnd, &end}} {
				if item.value != "" {
					parsed, e := time.Parse("2006-01-02 15:04:05", item.value)
					if e != nil {
						http.Error(w, "时间格式必须为 YYYY-MM-DD HH:mm:ss（日志时钟）", 400)
						return
					}
					*item.target = parsed
				}
			}
			if !start.IsZero() && !end.IsZero() && start.After(end) {
				http.Error(w, "开始时间不能晚于结束时间", 400)
				return
			}
			job.WindowStart, job.WindowEnd = body.WindowStart, body.WindowEnd
			if job.WindowStart == "" && job.WindowEnd == "" {
				anchorTime := time.Now().UTC()
				if body.ArchiveID != "" {
					if arc, e := s.store.GetArchive(body.ArchiveID); e == nil && arc != nil && !arc.UploadTime.IsZero() {
						anchorTime = arc.UploadTime
					}
				}
				if inferred, ok := diagnosis.InferFaultTimeWindow(body.Symptom, anchorTime); ok {
					job.WindowStart = inferred.StartTime
					job.WindowEnd = inferred.EndTime
					diagnosis.Event(job, job.Issues[0].ID, "job.time_window_inferred", fmt.Sprintf("已从故障描述自动识别时间窗口: %s ~ %s (%s)", job.WindowStart, job.WindowEnd, inferred.Reason))
				}
			}
			key := r.Header.Get("Idempotency-Key")
			if len(key) > 128 {
				http.Error(w, "idempotency key too long", 400)
				return
			}
			canonical, _ := json.Marshal(body)
			digest := sha256.Sum256(canonical)
			job, reused, e := s.store.CreateDiagnosisOnce(job, key, hex.EncodeToString(digest[:]))
			if e != nil {
				diagnosisError(w, e)
				return
			}
			status := 201
			if reused {
				status = 200
			} else {
				logDiagnosisProblems(job.ID, job.Problems)
				s.notifyTaskAvailable()
			}
			diagnosisJSON(w, status, job)
		default:
			w.WriteHeader(405)
		}
		return
	}
	j, err := s.store.GetDiagnosis(parts[1])
	if err != nil {
		diagnosisError(w, err)
		return
	}
	if !s.canViewDiagnosis(u, j) {
		http.Error(w, "无诊断访问权限", 403)
		return
	}
	if len(parts) == 3 && parts[2] == "distill-skill" {
		s.handleDistillSkillFromJob(w, r, j, u)
		return
	}
	if len(parts) == 4 && parts[2] == "report" && parts[3] == "render" {
		s.handleDiagnosisReportRender(w, r, j, u)
		return
	}
	// Global squad visibility grants read access, never control of another user's job.
	if (j.Kind == "squad" || j.Kind == "solo") && r.Method != http.MethodGet && !canManageSquadTask(u, j) {
		http.Error(w, "仅管理员和任务创建者可以操作 AI 任务", http.StatusForbidden)
		return
	}
	if len(parts) == 5 && parts[2] == "log-analyses" && parts[4] == "content" {
		if !s.canUserAccessArchive(u, j.ArchiveID) {
			http.Error(w, "无归档访问权限", http.StatusForbidden)
			return
		}
		s.handleUserLogAnalysis(w, r, j, parts[3], u)
		return
	}
	if len(parts) == 3 && parts[2] == "artifacts" {
		s.handleListDiagnosisArtifacts(w, r, j, u)
		return
	}
	if len(parts) == 5 && parts[2] == "artifacts" && parts[4] == "download" {
		s.handleDownloadDiagnosisArtifact(w, r, j, parts[3], u)
		return
	}
	if len(parts) == 2 {
		switch r.Method {
		case http.MethodGet:
			if j.ArchiveID != "" && (j.ArchiveTag == "" || j.ArchiveName == "" || j.ArchiveRemark == "") {
				if arc, aErr := s.store.GetArchive(j.ArchiveID); aErr == nil && arc != nil {
					j.ArchiveName = arc.Filename
					j.ArchiveRemark = arc.Remark
					j.ArchiveTags = arc.Tags
					if len(arc.Tags) > 0 {
						j.ArchiveTag = arc.Tags[0]
					}
				}
			}
			if j.IsSolo() {
				diagnosis.ReconcileSoloState(j)
			}
			j.CanManage = canManageSquadTask(u, j)
			j.TimingBreakdown = j.ComputeTimingBreakdown()
			s.populateJobArtifactLinks(j, u.Username)
			diagnosisJSON(w, 200, j)
			return
		case http.MethodDelete:
			if u.Role != "admin" && j.Owner != u.Username {
				http.Error(w, "无权删除此诊断任务", http.StatusForbidden)
				return
			}
			if len(j.Issues) > 0 && j.Issues[0].Status == "in_progress" {
				_ = s.store.UpdateDiagnosis(j.ID, diagnosis.Cancel)
			}
			if err := s.store.DeleteDiagnosis(j.ID); err != nil {
				diagnosisError(w, err)
				return
			}
			s.cleanupDiagnosisArtifactFiles(j)
			diagnosisJSON(w, 200, map[string]bool{"ok": true})
			return
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
	}
	if len(parts) == 3 && parts[2] == "events" && r.Method == http.MethodGet {
		s.streamDiagnosisEvents(w, r, u, j.ID)
		return
	}
	if len(parts) == 3 && parts[2] == "cancel" && r.Method == http.MethodPost {
		if u.Role != "admin" && j.Owner != u.Username {
			http.Error(w, "仅管理员和任务创建者可以停止任务", http.StatusForbidden)
			return
		}
		beforeCancel, _ := s.store.GetDiagnosis(j.ID)
		err = s.store.UpdateDiagnosis(j.ID, diagnosis.Cancel)
		if err != nil {
			diagnosisError(w, err)
			return
		}
		if updated, e := s.store.GetDiagnosis(j.ID); e == nil {
			s.pushCancelledRunsDiff(beforeCancel, updated, "job cancelled")
			s.syncAutopilotRunForJob(updated)
		}
		diagnosisJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if len(parts) == 3 && parts[2] == "human-guidance" && r.Method == http.MethodPost {
		var req struct {
			IssueID string `json:"issue_id,omitempty"`
			Content string `json:"content"`
		}
		if err := diagnosisDecode(w, r, &req); err != nil {
			diagnosisError(w, err)
			return
		}
		err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			if job.Kind == "squad" {
				_, e := diagnosis.PostSquadDiscussionWithMentions(job, u.Username, req.IssueID, req.Content, time.Now())
				return e
			}
			if job.Issues[0].Status != "in_progress" {
				return errors.New("任务不在运行中，无法注入指导建议")
			}
			return diagnosis.PostHumanGuidance(job, u.Username, req.IssueID, req.Content, time.Now())
		})
		if err != nil {
			diagnosisError(w, err)
			return
		}
		if updated, e := s.store.GetDiagnosis(j.ID); e == nil && updated.Kind == "squad" {
			s.notifyMentionsInDiscussion(updated, u.Username, req.IssueID, req.Content)
		}
		s.notifyTaskAvailable()
		diagnosisJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if len(parts) == 3 && parts[2] == "retry" && r.Method == http.MethodPost {
		var body struct {
			Guidance string `json:"guidance"`
		}
		_ = diagnosisDecode(w, r, &body)
		err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			if job.IsSolo() {
				return diagnosis.ResumeSolo(job, strings.TrimSpace(body.Guidance), time.Now().UTC(), u.Username)
			}
			if job.Kind == "squad" {
				return diagnosis.RetrySquadJob(job, strings.TrimSpace(body.Guidance), time.Now().UTC(), u.Username)
			}
			if job.Issues[0].Status != "failed" && job.Issues[0].Status != "blocked" {
				return diagnosis.ErrConflict
			}
			job.Issues[0].Status = "in_progress"
			job.Issues[0].Phase = "analysis"
			job.Issues[0].Error = ""
			diagnosis.Event(job, job.Issues[0].ID, "job.retry", "用户请求重试任务")
			return nil
		})
		if err != nil {
			diagnosisError(w, err)
			return
		}
		s.notifyTaskAvailable()
		diagnosisJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if len(parts) == 4 && parts[2] == "retry" && r.Method == http.MethodPost {
		err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			if job.Kind == "squad" {
				return diagnosis.RetrySquadStage(job, parts[3], time.Now().UTC())
			}
			i := diagnosis.Issue(job, parts[3])
			if i == nil {
				return store.ErrDiagnosisNotFound
			}
			if (job.Issues[0].Status != "in_progress" && job.Issues[0].Status != "blocked" && job.Issues[0].Status != "failed") || (i.Status != "blocked" && i.Status != "failed") {
				return diagnosis.ErrConflict
			}
			if job.Issues[0].Status != "in_progress" {
				job.Issues[0].Status = "in_progress"
			}
			i.Status, i.Phase, i.Error = "todo", "retry_queued", ""
			i.Attempts = 0
			diagnosis.Event(job, i.ID, "issue.retry", "用户请求重试")
			return nil
		})
		if err != nil {
			diagnosisError(w, err)
			return
		}
		diagnosisJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	http.NotFound(w, r)
}

func (s *Server) canViewDiagnosis(u *model.User, j *model.DiagnosisJob) bool {
	if u == nil || u.Status != "active" {
		return false
	}
	if u.Role == "guest" {
		return s.canGuestAccessDiagnosis(u, j)
	}
	if j.Kind == "squad" || j.Kind == "solo" {
		return true
	}
	if u.Role == "admin" || u.Username == j.Owner {
		return s.canUserAccessArchive(u, j.ArchiveID)
	}
	return s.canUserAccessArchive(u, j.ArchiveID)
}

func (s *Server) canGuestAccessDiagnosis(u *model.User, j *model.DiagnosisJob) bool {
	if u == nil || !strings.HasPrefix(u.ID, "guest_") {
		return false
	}
	shareID := strings.TrimPrefix(u.ID, "guest_")
	share, err := s.store.GetShareLink(shareID)
	if err != nil || share == nil {
		return false
	}
	if share.JobID != "" && share.JobID == j.ID {
		return true
	}
	if share.ArchiveID != "" && share.ArchiveID == j.ArchiveID {
		return true
	}
	return false
}

func canManageSquadTask(u *model.User, j *model.DiagnosisJob) bool {
	return u != nil && u.Status == "active" && (u.Role == "admin" || u.Username == j.Owner)
}

func (s *Server) handleDiagnosisAdmin(w http.ResponseWriter, r *http.Request, parts []string, u *model.User) {
	if len(parts) == 2 && parts[0] == "runtimes" && parts[1] == "upgrade" {
		s.handleClientUpgradeDispatch(w, r, u)
		return
	}
	if len(parts) == 3 && parts[0] == "runtimes" && parts[2] == "storage" && r.Method == http.MethodGet {
		s.handleRuntimeStorageGet(w, r, parts[1], u)
		return
	}
	if len(parts) == 3 && parts[0] == "runtimes" && parts[2] == "skills" && r.Method == http.MethodGet {
		s.handleRuntimeSkillsGet(w, r, parts[1])
		return
	}
	if len(parts) == 4 && parts[0] == "runtimes" && parts[2] == "skills" && parts[3] == "import" && r.Method == http.MethodPost {
		s.handleRuntimeSkillsImport(w, r, parts[1], u)
		return
	}
	if len(parts) == 3 && parts[0] == "runtimes" && parts[2] == "clean" && r.Method == http.MethodPost {
		s.handleRuntimeStorageClean(w, r, parts[1], u)
		return
	}
	if len(parts) == 3 && parts[0] == "runtimes" && parts[2] == "upgrade-logs" && r.Method == http.MethodGet {
		s.handleRuntimeUpgradeLogsGet(w, r, parts[1], u)
		return
	}
	if len(parts) == 4 && parts[0] == "runtimes" && parts[2] == "executors" {
		s.handleRuntimeExecutorConfig(w, r, parts[1], parts[3], u)
		return
	}
	if len(parts) >= 5 && parts[0] == "runtimes" && parts[2] == "executors" && parts[4] == "test" {
		s.handleRuntimeExecutorTest(w, r, parts[1], parts[3], parts[5:], u)
		return
	}

	if parts[0] == "config" && len(parts) == 2 && parts[1] == "skill-design" {
		s.handleSkillDesign(w, r, u)
		return
	}
	if parts[0] == "config" && len(parts) == 2 && parts[1] == "agent-design" {
		s.handleAgentDesign(w, r, u)
		return
	}
	if parts[0] == "config" && len(parts) == 2 && parts[1] == "preview-file-access" {
		s.handleDiagnosisFileAccessPreview(w, r, u)
		return
	}
	if parts[0] == "config" && len(parts) == 1 {
		if r.Method == http.MethodGet {
			cfg, err := s.store.GetDiagnosisConfig()
			if err != nil {
				diagnosisError(w, err)
				return
			}
			cfg = diagnosis.FilterDiagnosisConfigForUser(cfg, u)
			diagnosisJSON(w, 200, cfg)
			return
		}
		if r.Method != http.MethodPut {
			w.WriteHeader(405)
			return
		}
		var cfg model.DiagnosisConfig
		if err := diagnosisDecodeLimit(w, r, &cfg, 4<<20); err != nil {
			diagnosisError(w, err)
			return
		}
		if err := diagnosis.ValidateConfig(cfg); err != nil {
			diagnosisError(w, err)
			return
		}
		for i := range cfg.Agents {
			if v, _ := diagnosis.NormalizeVisibility(cfg.Agents[i].Visibility); v != "workspace" && strings.TrimSpace(cfg.Agents[i].Owner) == "" {
				cfg.Agents[i].Owner = u.Username
			}
		}
		for i := range cfg.Squads {
			if v, _ := diagnosis.NormalizeVisibility(cfg.Squads[i].Visibility); v != "workspace" && strings.TrimSpace(cfg.Squads[i].Owner) == "" {
				cfg.Squads[i].Owner = u.Username
			}
		}
		s.diagnosisMu.Lock()
		defer s.diagnosisMu.Unlock()
		runtimes, err := s.store.ListDiagnosisRuntimes()
		if err != nil {
			diagnosisError(w, err)
			return
		}
		for _, agent := range cfg.Agents {
			for _, id := range agent.RuntimeIDs {
				found := false
				for _, rt := range runtimes {
					if rt.ID == id && rt.Approved {
						found = true
						if agent.ExecutorID != "" {
							found = false
							for _, capability := range rt.Agents {
								if capability.ID == agent.ExecutorID && capability.Available {
									found = true
								}
							}
						}
					}
				}
				if !found {
					http.Error(w, "运行环境未批准或没有注册所选执行器："+id, 400)
					return
				}
			}
		}
		if err = s.store.SaveDiagnosisConfig(cfg); err != nil {
			diagnosisError(w, err)
			return
		}
		s.notifyTaskAvailable()
		cfg, err = s.store.GetDiagnosisConfig()
		if err != nil {
			diagnosisError(w, err)
			return
		}
		s.RecordAuditLog(r, u, "diagnosis", "update_config", fmt.Sprintf("rev-%d", cfg.Revision), "Agent 专家配置", fmt.Sprintf("更新多 Agent 诊断配置：版本 %d，%d 个 Agent，%d 项组件分工", cfg.Revision, len(cfg.Agents), len(cfg.Bindings)), "success", "", 0)
		diagnosisJSON(w, 200, cfg)
		return
	}
	if len(parts) == 1 {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		s.diagnosisMu.Lock()
		runtimes, err := s.store.ListDiagnosisRuntimes()
		s.diagnosisMu.Unlock()
		if err != nil {
			diagnosisError(w, err)
			return
		}
		now := time.Now().UTC()
		for i := range runtimes {
			runtimes[i].Online = !runtimes[i].LastSeen.IsZero() && now.Sub(runtimes[i].LastSeen) <= 90*time.Second
			runtimes[i] = sanitizeRuntimeForAdmin(runtimes[i])
		}
		s.decorateClientVersions(runtimes)
		diagnosisJSON(w, 200, runtimes)
		return
	}
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()
	runtimes, err := s.store.ListDiagnosisRuntimes()
	if err != nil {
		diagnosisError(w, err)
		return
	}
	if len(parts) == 2 && r.Method == http.MethodPut {
		var body struct {
			Approved *bool    `json:"approved,omitempty"`
			Group    *string  `json:"group,omitempty"`
			Groups   []string `json:"groups,omitempty"`
			Tags     []string `json:"tags,omitempty"`
			Name     *string  `json:"name,omitempty"`
		}
		if err := diagnosisDecode(w, r, &body); err != nil {
			diagnosisError(w, err)
			return
		}
		for _, rt := range runtimes {
			if rt.ID == parts[1] {
				if body.Approved != nil {
					rt.Approved = *body.Approved
					if *body.Approved && rt.TokenHash == "" {
						token := diagnosis.ID("rt-key-")
						h := sha256.Sum256([]byte(token))
						rt.TokenHash = hex.EncodeToString(h[:])
						rt.ApprovedToken = token
					}
				}
				if body.Groups != nil || body.Group != nil {
					var rawList []string
					if body.Groups != nil {
						rawList = body.Groups
					} else if body.Group != nil {
						rawList = strings.FieldsFunc(*body.Group, func(c rune) bool {
							return c == ',' || c == '，' || c == ' '
						})
					}
					cleanedGroups := make([]string, 0, len(rawList))
					seenGroup := make(map[string]bool)
					for _, g := range rawList {
						g = strings.TrimSpace(g)
						if g == "" {
							continue
						}
						if len(g) > 64 {
							g = g[:64]
						}
						lower := strings.ToLower(g)
						if seenGroup[lower] {
							continue
						}
						seenGroup[lower] = true
						cleanedGroups = append(cleanedGroups, g)
						if len(cleanedGroups) >= 20 {
							break
						}
					}
					rt.Groups = cleanedGroups
					if len(cleanedGroups) > 0 {
						rt.Group = cleanedGroups[0]
					} else {
						rt.Group = ""
					}
				}
				if body.Tags != nil {
					cleanedTags := make([]string, 0, len(body.Tags))
					seenTag := make(map[string]bool)
					for _, t := range body.Tags {
						t = strings.TrimSpace(t)
						if t == "" {
							continue
						}
						if len(t) > 32 {
							t = t[:32]
						}
						lower := strings.ToLower(t)
						if seenTag[lower] {
							continue
						}
						seenTag[lower] = true
						cleanedTags = append(cleanedTags, t)
						if len(cleanedTags) >= 20 {
							break
						}
					}
					rt.Tags = cleanedTags
				}
				if body.Name != nil {
					trimmedName := strings.TrimSpace(*body.Name)
					if trimmedName != "" {
						if len(trimmedName) > 64 {
							trimmedName = trimmedName[:64]
						}
						rt.Name = trimmedName
					}
				}
				if err = s.store.SaveDiagnosisRuntime(rt); err != nil {
					diagnosisError(w, err)
					return
				}
				s.invalidateRuntimeAuthCache()
				s.notifyTaskAvailable()
				rt.Online = !rt.LastSeen.IsZero() && time.Now().UTC().Sub(rt.LastSeen) <= 90*time.Second
				rt = sanitizeRuntimeForAdmin(rt)
				s.decorateClientVersions([]model.DiagnosisRuntime{rt})
				diagnosisJSON(w, 200, rt)
				return
			}
		}
		http.NotFound(w, r)
		return
	}
	if len(parts) == 2 && r.Method == http.MethodDelete {
		runtimeID := parts[1]
		found := false
		for _, rt := range runtimes {
			if rt.ID == runtimeID {
				found = true
				break
			}
		}
		if !found {
			http.NotFound(w, r)
			return
		}
		cfg, err := s.store.GetDiagnosisConfig()
		if err == nil {
			for _, a := range cfg.Agents {
				for _, rid := range a.RuntimeIDs {
					if rid == runtimeID {
						http.Error(w, fmt.Sprintf("运行环境已被 Agent 专家「%s」引用，请先在配置中解除引用", a.Name), http.StatusBadRequest)
						return
					}
				}
			}
		}
		if err = s.store.DeleteDiagnosisRuntime(runtimeID); err != nil {
			diagnosisError(w, err)
			return
		}
		s.invalidateRuntimeAuthCache()
		diagnosisJSON(w, 200, map[string]interface{}{"status": "deleted", "id": runtimeID})
		return
	}
	w.WriteHeader(405)
}

func (s *Server) handleRuntimeStorageGet(w http.ResponseWriter, r *http.Request, runtimeID string, u *model.User) {
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	rt, err := s.store.GetDiagnosisRuntime(runtimeID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	now := time.Now().UTC()
	rt.Online = !rt.LastSeen.IsZero() && now.Sub(rt.LastSeen) <= 90*time.Second

	res := map[string]interface{}{
		"id":            rt.ID,
		"name":          rt.Name,
		"online":        rt.Online,
		"storage":       rt.Storage,
		"clean_request": rt.CleanRequest,
		"clean_result":  rt.CleanResult,
	}
	diagnosisJSON(w, 200, res)
}

func (s *Server) handleRuntimeStorageClean(w http.ResponseWriter, r *http.Request, runtimeID string, u *model.User) {
	var req struct {
		OlderThan string `json:"older_than"`
		JobKey    string `json:"job_key"`
		DryRun    bool   `json:"dry_run"`
	}
	if err := diagnosisDecode(w, r, &req); err != nil {
		diagnosisError(w, err)
		return
	}
	req.OlderThan = strings.TrimSpace(req.OlderThan)
	if req.OlderThan != "" {
		if _, err := time.ParseDuration(req.OlderThan); err != nil {
			http.Error(w, "无效的时间格式（如 24h, 72h, 168h）: "+err.Error(), http.StatusBadRequest)
			return
		}
	}

	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	rt, err := s.store.GetDiagnosisRuntime(runtimeID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	now := time.Now().UTC()
	rt.Online = !rt.LastSeen.IsZero() && now.Sub(rt.LastSeen) <= 90*time.Second
	if !rt.Online {
		http.Error(w, "运行环境离线，无法下发清理指令", http.StatusBadRequest)
		return
	}

	cleanReq := model.RuntimeCleanRequest{
		RequestID: diagnosis.ID("clean-"),
		CreatedAt: now,
		OlderThan: req.OlderThan,
		JobKey:    strings.TrimSpace(req.JobKey),
		DryRun:    req.DryRun,
	}
	rt.CleanRequest = &cleanReq
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		diagnosisError(w, err)
		return
	}
	s.RecordAuditLog(r, u, "diagnosis", "clean_storage", rt.ID, "运行环境任务存储", fmt.Sprintf("下发清理指令: runtime=%s, dry_run=%v, older_than=%s, job=%s", rt.Name, req.DryRun, req.OlderThan, req.JobKey), "success", "", 0)

	diagnosisJSON(w, 200, map[string]interface{}{
		"status":        "queued",
		"request_id":    cleanReq.RequestID,
		"clean_request": cleanReq,
	})
}

func (s *Server) handleCleanReport(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	var report model.RuntimeCleanResult
	if err := diagnosisDecode(w, r, &report); err != nil {
		diagnosisError(w, err)
		return
	}
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	latest, err := s.store.GetDiagnosisRuntime(rt.ID)
	if err != nil {
		latest = rt
	}
	latest.CleanResult = &report
	latest.CleanRequest = nil
	if report.Storage != nil {
		latest.Storage = report.Storage
	}
	latest.LastSeen = time.Now().UTC()
	if err := s.store.SaveDiagnosisRuntime(latest); err != nil {
		diagnosisError(w, err)
		return
	}
	diagnosisJSON(w, 200, map[string]interface{}{"status": "ok"})
}

func isSensitiveManagerEnvKey(key string) bool {
	upper := strings.ToUpper(strings.TrimSpace(key))
	for _, marker := range []string{"KEY", "TOKEN", "SECRET", "PASS", "PWD", "AUTH", "CRED", "COOKIE", "PRIVATE"} {
		if strings.Contains(upper, marker) {
			return true
		}
	}
	return false
}

func isDangerousManagerEnvKey(key string) bool {
	switch strings.ToUpper(strings.TrimSpace(key)) {
	case "PATH", "LD_PRELOAD", "LD_LIBRARY_PATH", "DYLD_INSERT_LIBRARIES", "DYLD_LIBRARY_PATH",
		"BASH_ENV", "ENV", "NODE_OPTIONS", "PYTHONSTARTUP", "PYTHONPATH", "PERL5OPT", "RUBYOPT", "GCONV_PATH", "IFS":
		return true
	default:
		return false
	}
}

func isGenericShellExecutableName(cmd string) bool {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return false
	}
	normalized := strings.ReplaceAll(trimmed, "\\", "/")
	if idx := strings.LastIndexByte(normalized, '/'); idx >= 0 {
		normalized = normalized[idx+1:]
	}
	switch strings.ToLower(normalized) {
	case "sh", "bash", "zsh", "dash", "ash", "fish", "ksh", "csh", "cmd", "cmd.exe", "powershell", "powershell.exe", "pwsh", "pwsh.exe":
		return true
	default:
		return false
	}
}

func sanitizeRuntimeForAdmin(rt model.DiagnosisRuntime) model.DiagnosisRuntime {
	if rt.ConfigUpdateRequest == nil {
		return rt
	}
	reqCopy := *rt.ConfigUpdateRequest
	reqCopy.Patch.APIKey = nil
	if reqCopy.Patch.Env != nil {
		envCopy := model.ExecutorEnvPatch{}
		if len(reqCopy.Patch.Env.Delete) > 0 {
			envCopy.Delete = append([]string(nil), reqCopy.Patch.Env.Delete...)
		}
		if len(reqCopy.Patch.Env.Set) > 0 {
			envCopy.Set = make(map[string]string, len(reqCopy.Patch.Env.Set))
			for k, v := range reqCopy.Patch.Env.Set {
				if isSensitiveManagerEnvKey(k) {
					envCopy.Set[k] = "[REDACTED]"
				} else {
					envCopy.Set[k] = v
				}
			}
		}
		reqCopy.Patch.Env = &envCopy
	}
	rt.ConfigUpdateRequest = &reqCopy
	return rt
}

func managerSandboxModeRank(mode string) int {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "workspace_strict":
		return 2
	case "workspace_ro_inputs":
		return 1
	default:
		return 0
	}
}

func changedPatchFields(p model.RuntimeExecutorConfigPatch) []string {
	var fields []string
	if p.Name != nil {
		fields = append(fields, "name")
	}
	if p.Command != nil {
		fields = append(fields, "command")
	}
	if p.InputMode != nil {
		fields = append(fields, "input_mode")
	}
	if p.Args != nil {
		fields = append(fields, "args")
	}
	if p.ResumeArgs != nil {
		fields = append(fields, "resume_args")
	}
	if p.Preset != nil {
		fields = append(fields, "preset")
	}
	if p.Protocol != nil {
		fields = append(fields, "protocol")
	}
	if p.SandboxMode != nil {
		fields = append(fields, "sandbox_mode")
	}
	if p.OutputFormat != nil {
		fields = append(fields, "output_format")
	}
	if p.ResultField != nil {
		fields = append(fields, "result_field")
	}
	if p.DeltaField != nil {
		fields = append(fields, "delta_field")
	}
	if p.UsageInputField != nil {
		fields = append(fields, "usage_input_field")
	}
	if p.UsageOutputField != nil {
		fields = append(fields, "usage_output_field")
	}
	if p.UsageCacheReadField != nil {
		fields = append(fields, "usage_cache_read_field")
	}
	if p.CostField != nil {
		fields = append(fields, "cost_field")
	}
	if p.TraceFormat != nil {
		fields = append(fields, "trace_format")
	}
	if p.TraceTypeField != nil {
		fields = append(fields, "trace_type_field")
	}
	if p.TraceToolField != nil {
		fields = append(fields, "trace_tool_field")
	}
	if p.TraceTextField != nil {
		fields = append(fields, "trace_text_field")
	}
	if p.SessionMode != nil {
		fields = append(fields, "session_mode")
	}
	if p.SessionIDField != nil {
		fields = append(fields, "session_id_field")
	}
	if p.MCPMode != nil {
		fields = append(fields, "mcp_mode")
	}
	if p.StatelessArgs != nil {
		fields = append(fields, "stateless_args")
	}
	if p.ModelArgs != nil {
		fields = append(fields, "model_args")
	}
	if p.MCPArgs != nil {
		fields = append(fields, "mcp_args")
	}
	if p.SystemArgs != nil {
		fields = append(fields, "system_args")
	}
	if p.LiveTraceArgs != nil {
		fields = append(fields, "live_trace_args")
	}
	if p.QuietArgs != nil {
		fields = append(fields, "quiet_args")
	}
	if p.CleanupArgs != nil {
		fields = append(fields, "cleanup_args")
	}
	if p.CleanupIgnorePatterns != nil {
		fields = append(fields, "cleanup_ignore_patterns")
	}
	if p.VersionArgs != nil {
		fields = append(fields, "version_args")
	}
	if p.MinVersion != nil {
		fields = append(fields, "min_version")
	}
	if p.HealthArgs != nil {
		fields = append(fields, "health_args")
	}
	if p.Capabilities != nil {
		fields = append(fields, "capabilities")
	}
	if p.SkillDirs != nil {
		fields = append(fields, "skill_dirs")
	}
	if p.FatalErrorPatterns != nil {
		fields = append(fields, "fatal_error_patterns")
	}
	if p.ContextExceededPatterns != nil {
		fields = append(fields, "context_exceeded_patterns")
	}
	if p.Env != nil {
		fields = append(fields, "env")
	}
	if p.Model != nil {
		fields = append(fields, "model")
	}
	if p.BaseURL != nil {
		fields = append(fields, "base_url")
	}
	if p.MaxTokens != nil {
		fields = append(fields, "max_tokens")
	}
	if p.APIKey != nil {
		fields = append(fields, "api_key")
	}
	if p.ClearAPIKey != nil && *p.ClearAPIKey {
		fields = append(fields, "clear_api_key")
	}
	if p.APIKeyEnv != nil {
		fields = append(fields, "api_key_env")
	}
	if p.ForwardOnly != nil {
		fields = append(fields, "forward_only")
	}
	if p.DisableLiveTrace != nil {
		fields = append(fields, "disable_live_trace")
	}
	return fields
}

func (s *Server) handleRuntimeExecutorConfig(w http.ResponseWriter, r *http.Request, runtimeID, executorID string, u *model.User) {
	if r.Method != http.MethodGet && r.Method != http.MethodPatch {
		w.Header().Set("Allow", http.MethodGet+", "+http.MethodPatch)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}

	if r.Method == http.MethodGet {
		s.diagnosisMu.Lock()
		defer s.diagnosisMu.Unlock()

		rt, err := s.store.GetDiagnosisRuntime(runtimeID)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		now := time.Now().UTC()
		rt.Online = !rt.LastSeen.IsZero() && now.Sub(rt.LastSeen) <= 90*time.Second
		rt = sanitizeRuntimeForAdmin(rt)

		var target *model.DiagnosisCapability
		for i := range rt.Agents {
			if rt.Agents[i].ID == executorID {
				capCopy := rt.Agents[i]
				target = &capCopy
				break
			}
		}
		if target == nil {
			http.Error(w, "未找到指定执行器: "+executorID, http.StatusNotFound)
			return
		}
		policy := strings.TrimSpace(rt.RemoteConfigPolicy)
		if policy == "" && target.Config != nil {
			policy = target.Config.RemoteConfigPolicy
		}
		if policy == "" {
			policy = "safe_only"
		}
		var lastTest *model.RuntimeExecutorTestResult
		if rt.ExecutorTestResults != nil {
			if saved := rt.ExecutorTestResults[executorID]; saved != nil {
				cp := cloneExecutorTestResult(*saved)
				lastTest = &cp
			}
		}
		diagnosisJSON(w, 200, map[string]interface{}{
			"id":                     rt.ID,
			"name":                   rt.Name,
			"online":                 rt.Online,
			"remote_config_policy":   policy,
			"executor":               target,
			"config_update_request":  rt.ConfigUpdateRequest,
			"config_update_result":   rt.ConfigUpdateResult,
			"supports_executor_test": runtimeSupportsExecutorTest(rt),
			"active_test":            s.activeExecutorTestFor(rt.ID, executorID),
			"last_test_result":       lastTest,
		})
		return
	}

	var body struct {
		BaseConfigHash string                           `json:"base_config_hash"`
		Patch          model.RuntimeExecutorConfigPatch `json:"patch"`
	}
	if err := diagnosisDecode(w, r, &body); err != nil {
		diagnosisError(w, err)
		return
	}

	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	rt, err := s.store.GetDiagnosisRuntime(runtimeID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	now := time.Now().UTC()
	rt.Online = !rt.LastSeen.IsZero() && now.Sub(rt.LastSeen) <= 90*time.Second
	if !rt.Online {
		http.Error(w, "运行环境离线，无法下发配置更新指令", http.StatusBadRequest)
		return
	}

	var target *model.DiagnosisCapability
	for i := range rt.Agents {
		if rt.Agents[i].ID == executorID {
			capCopy := rt.Agents[i]
			target = &capCopy
			break
		}
	}
	if target == nil {
		http.Error(w, "未找到指定执行器: "+executorID, http.StatusNotFound)
		return
	}

	policy := strings.ToLower(strings.TrimSpace(rt.RemoteConfigPolicy))
	if policy == "" && target.Config != nil {
		policy = strings.ToLower(strings.TrimSpace(target.Config.RemoteConfigPolicy))
	}
	if policy == "" {
		policy = "safe_only"
	}
	if policy == "disabled" {
		http.Error(w, "该节点已禁用远程配置修改 (remote_config_policy=disabled)", http.StatusForbidden)
		return
	}

	if body.BaseConfigHash != "" && target.Config != nil && target.Config.ConfigHash != "" && body.BaseConfigHash != target.Config.ConfigHash {
		http.Error(w, "执行器配置已被修改 (config_hash 冲突)，请刷新最新配置后重试", http.StatusConflict)
		return
	}

	hasCmdOnlyPatch := body.Patch.Args != nil || body.Patch.ResumeArgs != nil || body.Patch.Preset != nil ||
		body.Patch.Protocol != nil || body.Patch.SandboxMode != nil ||
		body.Patch.StatelessArgs != nil || body.Patch.ModelArgs != nil || body.Patch.MCPArgs != nil ||
		body.Patch.SystemArgs != nil || body.Patch.LiveTraceArgs != nil || body.Patch.QuietArgs != nil ||
		body.Patch.CleanupArgs != nil || body.Patch.CleanupIgnorePatterns != nil || body.Patch.VersionArgs != nil ||
		body.Patch.MinVersion != nil || body.Patch.HealthArgs != nil || body.Patch.Capabilities != nil ||
		body.Patch.OutputFormat != nil || body.Patch.ResultField != nil || body.Patch.DeltaField != nil ||
		body.Patch.UsageInputField != nil || body.Patch.UsageOutputField != nil || body.Patch.UsageCacheReadField != nil ||
		body.Patch.CostField != nil || body.Patch.TraceFormat != nil || body.Patch.TraceTypeField != nil ||
		body.Patch.TraceToolField != nil || body.Patch.TraceTextField != nil ||
		body.Patch.SessionMode != nil || body.Patch.SessionIDField != nil || body.Patch.MCPMode != nil ||
		body.Patch.SkillDirs != nil || body.Patch.FatalErrorPatterns != nil || body.Patch.ContextExceededPatterns != nil
	if hasCmdOnlyPatch && target.Kind != "command" {
		http.Error(w, fmt.Sprintf("执行器类型 %q 使用内置固定协议参数，不支持自定义 command 扩展参数", target.Kind), http.StatusBadRequest)
		return
	}
	if body.Patch.Name != nil && strings.TrimSpace(*body.Patch.Name) == "" {
		http.Error(w, "执行器名称不能为空", http.StatusBadRequest)
		return
	}
	if body.Patch.MaxTokens != nil && *body.Patch.MaxTokens < 0 {
		http.Error(w, "max_tokens 不能为负数", http.StatusBadRequest)
		return
	}

	if policy == "safe_only" {
		currentCmd := ""
		currentSandbox := ""
		if target.Config != nil {
			currentCmd = strings.TrimSpace(target.Config.Command)
			currentSandbox = strings.TrimSpace(target.Config.SandboxMode)
		}
		if body.Patch.SandboxMode != nil && managerSandboxModeRank(*body.Patch.SandboxMode) < managerSandboxModeRank(currentSandbox) {
			http.Error(w, "安全策略 safe_only 不允许远程降级 sandbox_mode 沙箱隔离级别", http.StatusForbidden)
			return
		}
		if body.Patch.Command != nil && strings.TrimSpace(*body.Patch.Command) != currentCmd {
			http.Error(w, "安全策略 safe_only 不允许远程修改 command 可执行文件路径", http.StatusForbidden)
			return
		}
		hasShellArgPatch := body.Patch.Args != nil || body.Patch.ResumeArgs != nil || body.Patch.StatelessArgs != nil ||
			body.Patch.ModelArgs != nil || body.Patch.MCPArgs != nil || body.Patch.SystemArgs != nil ||
			body.Patch.LiveTraceArgs != nil || body.Patch.QuietArgs != nil ||
			body.Patch.CleanupArgs != nil || body.Patch.VersionArgs != nil || body.Patch.HealthArgs != nil
		if hasShellArgPatch && target.Kind == "command" {
			effCmd := currentCmd
			if effCmd == "" {
				effCmd = target.Kind
			}
			if isGenericShellExecutableName(effCmd) {
				http.Error(w, fmt.Sprintf("安全策略 safe_only 禁止远程修改通用 Shell (%s) 执行器的启动参数", effCmd), http.StatusForbidden)
				return
			}
		}
		if body.Patch.Env != nil {
			for k := range body.Patch.Env.Set {
				if isDangerousManagerEnvKey(k) {
					http.Error(w, "安全策略 safe_only 禁止修改受保护的环境变量: "+k, http.StatusForbidden)
					return
				}
			}
			for _, k := range body.Patch.Env.Delete {
				if isDangerousManagerEnvKey(k) {
					http.Error(w, "安全策略 safe_only 禁止删除受保护的环境变量: "+k, http.StatusForbidden)
					return
				}
			}
		}
	}

	updateReq := model.RuntimeConfigUpdateRequest{
		RequestID:      diagnosis.ID("cfg-"),
		ExecutorID:     executorID,
		BaseConfigHash: strings.TrimSpace(body.BaseConfigHash),
		Patch:          body.Patch,
		RequestedBy:    u.Username,
		CreatedAt:      now,
	}
	rt.ConfigUpdateRequest = &updateReq
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		diagnosisError(w, err)
		return
	}

	changedFields := strings.Join(changedPatchFields(body.Patch), ",")
	if changedFields == "" {
		changedFields = "none"
	}
	s.RecordAuditLog(r, u, "diagnosis", "update_runtime_executor", rt.ID+"/"+executorID, "运行环境执行器配置", fmt.Sprintf("下发执行器配置更新: runtime=%s, executor=%s, fields=[%s]", rt.Name, executorID, changedFields), "success", "", 0)

	sanitized := sanitizeRuntimeForAdmin(rt)
	diagnosisJSON(w, 200, map[string]interface{}{
		"status":                "queued",
		"request_id":            updateReq.RequestID,
		"config_update_request": sanitized.ConfigUpdateRequest,
	})
}

func (s *Server) handleConfigUpdateReport(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	var report model.RuntimeConfigUpdateResult
	if err := diagnosisDecode(w, r, &report); err != nil {
		diagnosisError(w, err)
		return
	}
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	latest, err := s.store.GetDiagnosisRuntime(rt.ID)
	if err != nil {
		latest = rt
	}
	latest.ConfigUpdateResult = &report
	latest.ConfigUpdateRequest = nil
	if len(report.Agents) > 0 {
		latest.Agents = report.Agents
	}
	latest.LastSeen = time.Now().UTC()
	if err := s.store.SaveDiagnosisRuntime(latest); err != nil {
		diagnosisError(w, err)
		return
	}
	diagnosisJSON(w, 200, map[string]interface{}{"status": "ok"})
}

type runtimeAuthCacheEntry struct {
	rt        model.DiagnosisRuntime
	epoch     uint64
	expiresAt time.Time
}

func (s *Server) invalidateRuntimeAuthCache() {
	s.runtimeAuthCache.Range(func(k, _ interface{}) bool {
		s.runtimeAuthCache.Delete(k)
		return true
	})
}

func (s *Server) authenticateDiagnosisRuntime(r *http.Request) (model.DiagnosisRuntime, error) {
	if r.URL.RawQuery != "" {
		return model.DiagnosisRuntime{}, errors.New("runtime query parameters prohibited")
	}
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	h := sha256.Sum256([]byte(token))
	hash := hex.EncodeToString(h[:])
	now := time.Now()
	epoch := s.store.RuntimeCacheEpoch()
	if v, ok := s.runtimeAuthCache.Load(hash); ok {
		if entry, ok := v.(runtimeAuthCacheEntry); ok && entry.epoch == epoch && now.Before(entry.expiresAt) {
			if subtle.ConstantTimeCompare([]byte(hash), []byte(entry.rt.TokenHash)) == 1 {
				return entry.rt, nil
			}
		}
	}
	runtimes, err := s.store.ListDiagnosisRuntimes()
	if err != nil {
		return model.DiagnosisRuntime{}, err
	}
	exp := now.Add(authCacheTTL)
	var matched *model.DiagnosisRuntime
	for _, rt := range runtimes {
		if rt.TokenHash != "" {
			s.runtimeAuthCache.Store(rt.TokenHash, runtimeAuthCacheEntry{
				rt:        rt,
				epoch:     epoch,
				expiresAt: exp,
			})
		}
		if matched == nil && subtle.ConstantTimeCompare([]byte(hash), []byte(rt.TokenHash)) == 1 {
			cp := rt
			matched = &cp
		}
	}
	if matched != nil {
		return *matched, nil
	}
	return model.DiagnosisRuntime{}, errors.New("invalid runtime credential")
}

func (s *Server) handleDiagnosisClient(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) == 1 && parts[0] == "capabilities" && r.Method == http.MethodGet {
		diagnosisJSON(w, 200, map[string]int{"context_protocol_version": diagnosis.ContextProtocolVersion})
		return
	}

	if len(parts) == 0 {
		w.WriteHeader(405)
		return
	}
	var registration struct {
		AutoUpgrade   bool                       `json:"auto_upgrade"`
		UpgradeReport *model.ClientUpgradeReport `json:"upgrade_report,omitempty"`

		ModelProxy         bool                           `json:"model_proxy"`
		RemoteConfigPolicy string                         `json:"remote_config_policy,omitempty"`
		ClientID           string                         `json:"client_id,omitempty"`
		Name               string                         `json:"name,omitempty"`
		RegistrationKey    string                         `json:"registration_key,omitempty"`
		Platform           string                         `json:"platform"`
		Version            string                         `json:"client_version"`
		Agents             []model.DiagnosisCapability    `json:"agents"`
		HostCapability     *model.HostExecutionCapability `json:"host_capability,omitempty"`
		Storage            *model.DiagnosisRuntimeStorage `json:"storage,omitempty"`
		LocalSkills        []model.DiscoveredRuntimeSkill `json:"local_skills,omitempty"`
	}
	if parts[0] == "register" && r.Method == http.MethodPost {
		if e := diagnosisDecode(w, r, &registration); e != nil {
			diagnosisError(w, e)
			return
		}
		if len(registration.Agents) > 32 || len(registration.Platform) > 80 || len(registration.Version) > 80 {
			http.Error(w, "runtime manifest too large", 400)
			return
		}
		seen := map[string]bool{}
		for _, a := range registration.Agents {
			if a.ID == "" || len(a.ID) > 80 || seen[a.ID] || len(a.Name) > 100 || len(a.Version) > 512 {
				http.Error(w, "invalid executor manifest", 400)
				return
			}
			seen[a.ID] = true
			switch a.Kind {
			case "api", "command", "codex", "claude", "opencode", "gemini", "cursor", "agy":
			default:
				http.Error(w, "unsupported executor kind", 400)
				return
			}
		}

		s.diagnosisMu.Lock()
		authHeader := r.Header.Get("Authorization")
		token := strings.TrimSpace(strings.TrimPrefix(authHeader, "Bearer "))
		if token != "" {
			// 携带有效 Token 的注册请求（向前兼容旧版与已持有 Token 的客户端）
			rt, err := s.authenticateDiagnosisRuntime(r)
			if err != nil {
				s.diagnosisMu.Unlock()
				http.Error(w, "运行环境认证失败", 401)
				return
			}
			rt.Platform, rt.ClientVersion, rt.Agents = registration.Platform, registration.Version, registration.Agents
			rt.ModelProxy = registration.ModelProxy
			rt.RemoteConfigPolicy = strings.TrimSpace(registration.RemoteConfigPolicy)
			rt.AutoUpgrade = registration.AutoUpgrade
			applyClientUpgradeReport(&rt, registration.UpgradeReport)
			if registration.HostCapability != nil {
				rt.HostCapability = registration.HostCapability
			}
			if registration.Storage != nil {
				rt.Storage = registration.Storage
			}
			if len(registration.LocalSkills) <= 128 {
				rt.LocalSkills = registration.LocalSkills
			}
			rt.LastSeen = time.Now().UTC()
			err = s.store.SaveDiagnosisRuntime(rt)
			s.diagnosisMu.Unlock()
			if err != nil {
				diagnosisError(w, err)
				return
			}
			rt.Online = !rt.LastSeen.IsZero() && time.Now().UTC().Sub(rt.LastSeen) <= 90*time.Second
			if s.hasPendingExecutorTest(rt.ID) {
				w.Header().Set("X-Has-Executor-Test", "true")
			}
			if s.hasPendingSkillBuild(rt.ID) {
				w.Header().Set("X-Has-Skill-Build", "true")
			}
			diagnosisJSON(w, 200, rt)
			return
		}

		// 未携带 Token 的直连注册请求：直接连接 Manager，界面批准后自动签发 Token
		clientID := strings.TrimSpace(registration.ClientID)
		if clientID == "" {
			clientID = diagnosis.ID("runtime-")
		}
		name := strings.TrimSpace(registration.Name)
		if name == "" {
			name = "node-" + clientID
		}
		regKey := strings.TrimSpace(registration.RegistrationKey)
		if regKey == "" {
			s.diagnosisMu.Unlock()
			http.Error(w, "未携带 Token 的执行器必须提供 registration_key（若为旧版客户端，请升级到最新版 agent-cli 或在配置中填写有效的 runtime_token）", 400)
			return
		}

		runtimes, err := s.store.ListDiagnosisRuntimes()
		if err != nil {
			s.diagnosisMu.Unlock()
			diagnosisError(w, err)
			return
		}

		var existing *model.DiagnosisRuntime
		for i := range runtimes {
			if runtimes[i].ID == clientID {
				existing = &runtimes[i]
				break
			}
		}

		regHash := sha256.Sum256([]byte(regKey))
		regHashStr := hex.EncodeToString(regHash[:])

		if existing == nil {
			// 新执行器初次申请接入，创建待批准记录
			rt := model.DiagnosisRuntime{
				ID:                  clientID,
				AutoUpgrade:         registration.AutoUpgrade,
				RemoteConfigPolicy:  strings.TrimSpace(registration.RemoteConfigPolicy),
				Name:                name,
				Approved:            false,
				RegistrationKeyHash: regHashStr,
				Platform:            registration.Platform,
				ClientVersion:       registration.Version,
				Agents:              registration.Agents,
				HostCapability:      registration.HostCapability,
				Storage:             registration.Storage,
				LastSeen:            time.Now().UTC(),
			}
			if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
				s.diagnosisMu.Unlock()
				diagnosisError(w, err)
				return
			}
			s.diagnosisMu.Unlock()
			rt.Online = true
			diagnosisJSON(w, 200, map[string]interface{}{
				"id":              rt.ID,
				"name":            rt.Name,
				"approved":        rt.Approved,
				"online":          rt.Online,
				"platform":        rt.Platform,
				"client_version":  rt.ClientVersion,
				"agents":          rt.Agents,
				"host_capability": rt.HostCapability,
				"last_seen":       rt.LastSeen,
				"status":          "pending_approval",
				"runtime":         rt,
				"message":         "执行器已连接并成功提交注册申请，等待管理员在界面批准",
			})
			return
		}

		// 已存在该执行器记录：校验 registration_key
		if existing.RegistrationKeyHash != "" && subtle.ConstantTimeCompare([]byte(existing.RegistrationKeyHash), []byte(regHashStr)) != 1 {
			s.diagnosisMu.Unlock()
			http.Error(w, "执行器身份校验失败：Registration key 不匹配", 403)
			return
		}
		if existing.RegistrationKeyHash == "" {
			existing.RegistrationKeyHash = regHashStr
		}
		if existing.Name == "" && name != "" {
			existing.Name = name
		}
		existing.Platform = registration.Platform
		existing.ClientVersion = registration.Version
		existing.Agents = registration.Agents
		existing.ModelProxy = registration.ModelProxy
		existing.RemoteConfigPolicy = strings.TrimSpace(registration.RemoteConfigPolicy)
		existing.AutoUpgrade = registration.AutoUpgrade
		applyClientUpgradeReport(existing, registration.UpgradeReport)
		if registration.HostCapability != nil {
			existing.HostCapability = registration.HostCapability
		}
		if registration.Storage != nil {
			existing.Storage = registration.Storage
		}
		existing.LastSeen = time.Now().UTC()

		if !existing.Approved {
			if err := s.store.SaveDiagnosisRuntime(*existing); err != nil {
				s.diagnosisMu.Unlock()
				diagnosisError(w, err)
				return
			}
			s.diagnosisMu.Unlock()
			existing.Online = true
			diagnosisJSON(w, 200, map[string]interface{}{
				"id":              existing.ID,
				"name":            existing.Name,
				"approved":        existing.Approved,
				"online":          existing.Online,
				"platform":        existing.Platform,
				"client_version":  existing.ClientVersion,
				"agents":          existing.Agents,
				"host_capability": existing.HostCapability,
				"last_seen":       existing.LastSeen,
				"status":          "pending_approval",
				"runtime":         *existing,
				"message":         "执行器已提交注册，等待管理员在界面批准",
			})
			return
		}

		// 执行环境已由管理员在界面批准：自动签发 Token
		if existing.TokenHash == "" {
			token := diagnosis.ID("rt-key-")
			h := sha256.Sum256([]byte(token))
			existing.TokenHash = hex.EncodeToString(h[:])
			existing.ApprovedToken = token
		}
		tokenToReturn := existing.ApprovedToken
		if err := s.store.SaveDiagnosisRuntime(*existing); err != nil {
			s.diagnosisMu.Unlock()
			diagnosisError(w, err)
			return
		}
		s.invalidateRuntimeAuthCache()
		s.diagnosisMu.Unlock()
		existing.Online = true
		diagnosisJSON(w, 200, map[string]interface{}{
			"id":              existing.ID,
			"name":            existing.Name,
			"approved":        existing.Approved,
			"online":          existing.Online,
			"platform":        existing.Platform,
			"client_version":  existing.ClientVersion,
			"agents":          existing.Agents,
			"host_capability": existing.HostCapability,
			"last_seen":       existing.LastSeen,
			"status":          "approved",
			"runtime":         *existing,
			"token":           tokenToReturn,
			"message":         "执行环境已获批准，Token 自动签发",
		})
		return
	}
	s.diagnosisMu.Lock()
	rt, err := s.authenticateDiagnosisRuntime(r)
	if err != nil {
		s.diagnosisMu.Unlock()
		s.recordSystemLog("WARN", "executor", "manager", fmt.Sprintf("执行端认证失败 path=%s ip=%s: %v", r.URL.Path, getClientIP(r), err), "")
		http.Error(w, "运行环境认证失败", 401)
		return
	}
	if !rt.Approved {
		s.diagnosisMu.Unlock()
		s.recordSystemLog("WARN", "executor", "runtime:"+rt.ID, fmt.Sprintf("未批准或已停用的运行端尝试接入: %s (%s)", rt.Name, rt.ID), "")
		http.Error(w, "运行环境尚未批准或已被停用", 403)
		return
	}
	// Streaming batches can arrive every 25ms; avoid a bbolt write per delta.
	if (parts[0] != "model-chunk" && parts[0] != "model-stream") || time.Since(rt.LastSeen) >= 5*time.Second {
		rt.LastSeen = time.Now().UTC()
		err = s.store.SaveDiagnosisRuntime(rt)
	}
	s.diagnosisMu.Unlock()
	if err != nil {
		s.recordSystemLog("ERROR", "executor", "runtime:"+rt.ID, fmt.Sprintf("更新运行端心跳时间失败: %v", err), "")
		diagnosisError(w, err)
		return
	}

	if parts[0] == "control-stream" && r.Method == http.MethodGet {
		s.handleDiagnosisControlStream(w, r, rt)
		return
	}
	if parts[0] == "logs" {
		s.handleDiagnosisClientLogs(w, r, &rt)
		return
	}
	if parts[0] == "upgrade-report" {
		s.handleClientUpgradeReport(w, r)
		return
	}
	if parts[0] == "upgrade-package" {
		s.handleClientUpgradePackage(w, r, rt, parts)
		return
	}
	// Dispatch new multi-part endpoints
	if parts[0] == "model-chunk" {
		s.handleExecutionModelChunk(w, r, rt)
		return
	}
	if parts[0] == "model-stream" {
		s.handleExecutionModelStream(w, r, rt)
		return
	}
	if parts[0] == "model-complete" {
		s.handleExecutionModelComplete(w, r, rt)
		return
	}
	if parts[0] == "model-status" {
		if r.Method != http.MethodPost {
			w.WriteHeader(405)
			return
		}
		var body struct {
			RequestID string `json:"request_id"`
		}
		if err := diagnosisDecode(w, r, &body); err != nil {
			diagnosisError(w, err)
			return
		}
		s.modelProxyMu.Lock()
		pending := s.modelProxyRequests[body.RequestID]
		active := pending != nil && pending.runtimeID == rt.ID && pending.claimed && !pending.completed && pending.ctx.Err() == nil
		if active {
			pending.setLeaseUntil(time.Now().Add(modelProxyLeaseDuration))
		}
		s.modelProxyMu.Unlock()
		diagnosisJSON(w, 200, map[string]bool{"active": active})
		return
	}
	if parts[0] == "log-analyses" {
		s.handleClientLogAnalyses(w, r, parts[1:], rt)
		return
	}
	if parts[0] == "materializations" {
		s.handleDiagnosisMaterializations(w, r, parts[1:], rt)
		return
	}
	if parts[0] == "sandbox" {
		s.handleDiagnosisClientSandbox(w, r, parts[1:], rt)
		return
	}
	if parts[0] == "evidence" && len(parts) >= 2 && parts[1] == "register-local" {
		s.handleRegisterLocalEvidence(w, r, rt)
		return
	}
	if parts[0] == "evidence" && len(parts) >= 2 && parts[1] == "register-remote" {
		s.handleRegisterRemoteEvidence(w, r, rt)
		return
	}
	if parts[0] == "artifacts" {
		s.handleDiagnosisArtifacts(w, r, parts[1:], rt)
		return
	}
	if parts[0] == "cleanup-status" {
		s.handleCleanupStatus(w, r, rt)
		return
	}
	if parts[0] == "clean-report" && r.Method == http.MethodPost {
		s.handleCleanReport(w, r, rt)
		return
	}
	if parts[0] == "skill-sync-report" && r.Method == http.MethodPost {
		s.handleClientSkillSyncReport(w, r, rt)
		return
	}
	if parts[0] == "config-report" && r.Method == http.MethodPost {
		s.handleConfigUpdateReport(w, r, rt)
		return
	}
	if parts[0] == "executor-test-claim" && r.Method == http.MethodPost {
		s.handleClientExecutorTestClaim(w, r, rt)
		return
	}
	if parts[0] == "executor-test-chunk" && r.Method == http.MethodPost {
		s.handleClientExecutorTestChunk(w, r, rt)
		return
	}
	if parts[0] == "executor-test-report" && r.Method == http.MethodPost {
		s.handleClientExecutorTestReport(w, r, rt)
		return
	}
	if parts[0] == "skill-build-claim" && r.Method == http.MethodPost {
		s.handleClientSkillBuildClaim(w, r, rt)
		return
	}
	if parts[0] == "skill-build-chunk" && r.Method == http.MethodPost {
		s.handleClientSkillBuildChunk(w, r, rt)
		return
	}
	if parts[0] == "skill-build-report" && r.Method == http.MethodPost {
		s.handleClientSkillBuildReport(w, r, rt)
		return
	}

	if parts[0] == "claim" && r.Method == http.MethodPost {
		if rt.CleanRequest != nil {
			w.Header().Set("X-Has-Clean-Request", "true")
		}
		if rt.ConfigUpdateRequest != nil {
			w.Header().Set("X-Has-Config-Update", "true")
		}
		if s.hasPendingExecutorTest(rt.ID) {
			w.Header().Set("X-Has-Executor-Test", "true")
		}
		if s.hasPendingSkillBuild(rt.ID) {
			w.Header().Set("X-Has-Skill-Build", "true")
		}
		waitMs := 0
		if v := r.Header.Get("X-Wait-MS"); v != "" {
			if parsed, err := strconv.Atoi(v); err == nil && parsed > 0 {
				if parsed > 15000 {
					parsed = 15000
				}
				waitMs = parsed
			}
		}

		deadline := time.Now().Add(time.Duration(waitMs) * time.Millisecond)
		for {
			notifyCh := s.waitTaskNotify()
			task, e := s.claimRuntimeTask(rt)
			if e != nil {
				diagnosisError(w, e)
				return
			}
			if task != nil || waitMs <= 0 || time.Now().After(deadline) {
				if task == nil {
					diagnosisJSON(w, 200, nil)
					return
				}
				// Legacy runtimes retain v1 result persistence but are never assumed to
				// implement intent-before-dispatch for host operations.
				protocol := diagnosis.ContextProtocolVersion
				matchedCapability := false
				for _, capability := range rt.Agents {
					if capability.Available && (task.Agent.ExecutorID == "" || task.Agent.ExecutorID == capability.ID) {
						matchedCapability = true
						if capability.ContextProtocolVersion < protocol {
							protocol = capability.ContextProtocolVersion
						}
					}
				}
				if protocol < 1 || !matchedCapability {
					protocol = 1
				}
				task.ExecutionCapabilities.ContextProtocolVersion = protocol
				s.recordTaskSkillsInjected(task)
				diagnosisJSON(w, 200, task)
				return
			}

			timer := time.NewTimer(time.Until(deadline))
			select {
			case <-notifyCh:
				timer.Stop()
			case <-timer.C:
			case <-r.Context().Done():
				timer.Stop()
				return
			case <-s.ServerContext().Done():
				timer.Stop()
				return
			}
		}
	}
	var body struct {
		JobID        string                      `json:"job_id"`
		IssueID      string                      `json:"issue_id"`
		RunID        string                      `json:"run_id"`
		Revision     int                         `json:"revision"`
		Memory       string                      `json:"memory"`
		Phase        string                      `json:"phase"`
		Error        string                      `json:"error"`
		LogChunk     string                      `json:"log_chunk,omitempty"`
		Tool         diagnosis.ToolRequest       `json:"tool"`
		ToolOutput   json.RawMessage             `json:"tool_output,omitempty"`
		NotExecuted  bool                        `json:"not_executed,omitempty"`
		Inference    *model.InferenceReservation `json:"inference,omitempty"`
		BudgetAction string                      `json:"budget_action,omitempty"`
		ModelID      string                      `json:"model_id,omitempty"`
		SessionID    string                      `json:"session_id,omitempty"`
		ExecutorKind string                      `json:"executor_kind,omitempty"`
		OperationKey string                      `json:"operation_key,omitempty"`
		Result       model.DiagnosisFinding      `json:"result"`
		Usage        model.DiagnosisUsage        `json:"usage"`
		Timing       *model.RunTimingBreakdown   `json:"timing,omitempty"`
	}
	if err = diagnosisDecode(w, r, &body); err != nil {
		diagnosisError(w, err)
		return
	}
	j, err := s.store.GetDiagnosis(body.JobID)
	if err != nil {
		diagnosisError(w, err)
		return
	}
	if _, err = s.diagnosisOwner(j); err != nil {
		http.Error(w, err.Error(), 403)
		return
	}
	if parts[0] == "session-status" {
		issue := diagnosis.Issue(j, body.IssueID)
		owned := false
		for _, run := range j.Runs {
			if run.IssueID == body.IssueID && run.RuntimeID == rt.ID {
				owned = true
			}
		}
		if issue == nil || !owned {
			http.Error(w, "runtime has no execution history for this issue", 403)
			return
		}
		terminal := issue.Status == "done" || issue.Status == "cancelled" || issue.Status == "failed" || j.Issues[0].Status == "done" || j.Issues[0].Status == "cancelled" || j.Issues[0].Status == "failed"
		if j.IsSolo() {
			terminal = soloSessionTerminal(j, issue, time.Now().UTC())
		} else if j.Kind == "squad" && issue.Kind == "squad_leader" {
			terminal = len(j.Issues) == 0 || j.Issues[0].Status == "done" || j.Issues[0].Status == "cancelled" || j.Issues[0].Status == "failed"
		}
		diagnosisJSON(w, 200, map[string]interface{}{"status": issue.Status, "terminal": terminal})
		return
	}
	if parts[0] == "job-status" {
		owned := false
		for _, run := range j.Runs {
			if run.RuntimeID == rt.ID {
				owned = true
				break
			}
		}
		if !owned {
			http.Error(w, "runtime has no execution history for this job", 403)
			return
		}
		terminal := len(j.Issues) > 0 && (j.Issues[0].Status == "done" || j.Issues[0].Status == "cancelled" || j.Issues[0].Status == "failed")
		if j.IsSolo() {
			terminal = soloSessionTerminal(j, nil, time.Now().UTC())
		}
		diagnosisJSON(w, 200, map[string]interface{}{"status": j.Issues[0].Status, "terminal": terminal})
		return
	}
	if parts[0] == "inference-budget" {
		ctx := s.inferenceContext(r.Context(), body.JobID, body.RunID, rt.ID)
		var e error
		allowed := true
		switch body.BudgetAction {
		case "reserve":
			if body.Inference == nil {
				e = fmt.Errorf("missing inference reservation")
			} else {
				e = aicontext.ReserveInference(ctx, *body.Inference)
			}
		case "failed":
			e = aicontext.ContextModelFailed(ctx, body.ModelID)
		case "allowed":
			allowed, e = aicontext.ContextModelAllowed(ctx, body.ModelID)
		default:
			e = fmt.Errorf("invalid budget action")
		}
		if e != nil {
			diagnosisError(w, e)
			return
		}
		diagnosisJSON(w, 200, map[string]bool{"allowed": allowed})
		return
	}
	if parts[0] == "begin-operation" {
		operation, acquired, e := s.beginClientOperation(body.JobID, body.RunID, rt.ID, body.Tool)
		if e != nil {
			diagnosisError(w, e)
			return
		}
		var cached json.RawMessage
		if !acquired {
			cached, e = s.replayManagedOperation(body.JobID, operation.IssueID, operation.ResultRef)
			if e != nil {
				diagnosisError(w, e)
				return
			}
		}
		diagnosisJSON(w, 200, map[string]any{"key": operation.Key, "state": operation.State, "output": cached})
		return
	}
	if parts[0] == "context-result" {
		ref, e := s.persistClientToolResult(body.JobID, body.RunID, rt.ID, body.Tool, body.ToolOutput, body.NotExecuted, body.Error, body.OperationKey)
		if e != nil {
			diagnosisError(w, e)
			return
		}
		diagnosisJSON(w, 200, map[string]string{"result_ref": ref})
		return
	}
	if parts[0] == "tool" {
		out, e := s.diagnosisTool(r.Context(), body.JobID, body.RunID, rt.ID, body.Tool)
		if e != nil {
			log.Printf("[Diagnosis Tool Error] job=%s run=%s runtime=%s tool=%s: %v", body.JobID, body.RunID, rt.ID, body.Tool.Name, e)
			diagnosisError(w, e)
			return
		}
		diagnosisJSON(w, 200, out)
		return
	}
	var prevRootStatus string
	var completedIssueID string
	var beforeRunsSnapshot *model.DiagnosisJob
	if parts[0] == "complete" {
		beforeRunsSnapshot, _ = s.store.GetDiagnosis(body.JobID)
		if beforeRunsSnapshot != nil && len(body.Result.OutputFiles) > 0 {
			runIssueID := ""
			for _, run := range beforeRunsSnapshot.Runs {
				if run.ID == body.RunID {
					runIssueID = run.IssueID
					break
				}
			}
			s.materializeFindingOutputFiles(beforeRunsSnapshot, body.RunID, runIssueID, rt.ID, &body.Result)
		}
	}
	updateFn := s.updateDiagnosisWithProblems
	if parts[0] == "heartbeat" {
		updateFn = s.updateDiagnosisBatchedWithProblems
	}
	isReporterRun := s.hasRemoteReporterRun(body.RunID)
	err = updateFn(body.JobID, func(j *model.DiagnosisJob) error {
		if len(j.Issues) > 0 {
			prevRootStatus = j.Issues[0].Status
		}
		for _, run := range j.Runs {
			if run.ID == body.RunID {
				completedIssueID = run.IssueID
				if !isReporterRun && diagnosis.IsReporterIssue(diagnosis.Issue(j, run.IssueID)) {
					isReporterRun = true
				}
				break
			}
		}
		switch parts[0] {
		case "heartbeat", "complete", "fail":
			active, curEpoch := s.isSchedulerActive()
			if !active {
				return ErrStandbyNode
			}
			if curEpoch > 0 {
				for _, run := range j.Runs {
					if run.ID == body.RunID && run.RuntimeID == rt.ID && run.Status == "running" {
						if run.FencingEpoch > 0 && run.FencingEpoch < curEpoch {
							return diagnosis.ErrConflict
						}
						break
					}
				}
			}
		}
		switch parts[0] {
		case "heartbeat":
			if body.SessionID != "" {
				diagnosis.RecordRunSession(j, body.RunID, rt.ID, body.SessionID, body.ExecutorKind)
			}
			return diagnosis.Checkpoint(j, body.RunID, rt.ID, body.Memory, body.Phase, body.LogChunk, body.Revision, time.Now())
		case "complete":
			if body.SessionID != "" {
				diagnosis.RecordRunSession(j, body.RunID, rt.ID, body.SessionID, body.ExecutorKind)
			}
			if isReporterRun {
				if body.Usage.PromptTokens < 0 || body.Usage.CompletionTokens < 0 || body.Usage.TotalTokens < 0 || body.Usage.TotalTokens > 100000000 {
					return errors.New("invalid token usage")
				}
				for n := range j.Runs {
					if j.Runs[n].ID == body.RunID {
						if j.Runs[n].RuntimeID != rt.ID {
							return diagnosis.ErrConflict
						}
						if j.Runs[n].Usage.TotalTokens == 0 {
							j.Runs[n].Usage = body.Usage
						}
						if body.Timing != nil {
							j.Runs[n].Timing = sanitizeRunTiming(body.Timing, j.Runs[n].QueueWaitMs)
						}
						break
					}
				}
				return nil
			}
			if j.Kind != "squad" && !j.IsSolo() {
				body.Result.Report = diagnosisReport(&body.Result)
			}
			if body.Usage.PromptTokens < 0 || body.Usage.CompletionTokens < 0 || body.Usage.TotalTokens < 0 || body.Usage.TotalTokens > 100000000 {
				return errors.New("invalid token usage")
			}
			if len(body.Result.RegisterEvidences) > 0 {
				targetRun, rErr := s.validateActiveRun(j, body.RunID, rt)
				if rErr != nil {
					return rErr
				}
				var registeredIDs []string
				for _, item := range body.Result.RegisterEvidences {
					req := model.LocalEvidenceRegisterRequest{
						JobID:             body.JobID,
						RunID:             body.RunID,
						MaterializationID: item.MaterializationID,
						LocalStartLine:    item.StartLine,
						LocalEndLine:      item.EndLine,
						Excerpt:           item.Excerpt,
						Statement:         item.Statement,
					}
					if req.MaterializationID == "" {
						req.MaterializationID = item.File
					}
					targetLabel := item.File
					if targetLabel == "" {
						targetLabel = item.MaterializationID
					}
					ev, regErr := s.registerLocalEvidenceCore(r.Context(), j, targetRun, rt, req)
					if regErr != nil {
						return fmt.Errorf("【证据登记校验未通过】：登记证据文件 %q (行号 %d..%d) 失败: %w", targetLabel, item.StartLine, item.EndLine, regErr)
					}
					if dup := findDuplicateEvidence(j.Evidence, *ev); dup != nil {
						registeredIDs = append(registeredIDs, dup.ID)
						continue
					}
					if len(j.Evidence) >= j.Config.GetMaxEvidencePerJob() {
						return evidenceQuotaExhaustedErr(len(j.Evidence), j.Config.GetMaxEvidencePerJob())
					}
					j.Evidence = append(j.Evidence, *ev)
					registeredIDs = append(registeredIDs, ev.ID)
				}
				if len(registeredIDs) > 0 {
					hasEvidenceClaim := false
					for idx := range body.Result.Observations {
						if strings.Contains(body.Result.Observations[idx].Statement, "证据") || len(body.Result.Observations[idx].EvidenceIDs) == 0 {
							body.Result.Observations[idx].EvidenceIDs = append(body.Result.Observations[idx].EvidenceIDs, registeredIDs...)
							hasEvidenceClaim = true
							break
						}
					}
					if !hasEvidenceClaim {
						body.Result.Observations = append(body.Result.Observations, model.DiagnosisClaim{
							Statement:   "已登记物理日志权威证据",
							EvidenceIDs: registeredIDs,
						})
					}
				}
			}
			if e := diagnosis.Complete(j, body.RunID, rt.ID, body.Result, body.Revision, time.Now()); e != nil {
				log.Printf("[Diagnosis Complete Rejection] job=%s run=%s runtime=%s action=%s: %v", body.JobID, body.RunID, rt.ID, body.Result.WorkflowAction, e)
				s.recordJobLog("WARN", "diagnosis", rt.ID, body.JobID, body.RunID, fmt.Sprintf("执行器结果校验驳回 action=%s: %v", body.Result.WorkflowAction, e), "")
				return e
			}
			for _, run := range j.Runs {
				if run.ID == body.RunID {
					if issue := diagnosis.Issue(j, run.IssueID); issue != nil && issue.Result != nil {
						if j.Kind != "squad" && !j.IsSolo() {
							issue.Result.Report = diagnosisReport(issue.Result)
						}
					}
					break
				}
			}
			for n := range j.Runs {
				if j.Runs[n].ID == body.RunID {
					if j.Runs[n].Usage.TotalTokens == 0 {
						j.Runs[n].Usage = body.Usage
					}
					if body.Timing != nil {
						j.Runs[n].Timing = sanitizeRunTiming(body.Timing, j.Runs[n].QueueWaitMs)
					}
				}
			}
			return nil
		case "fail":
			if body.SessionID != "" {
				diagnosis.RecordRunSession(j, body.RunID, rt.ID, body.SessionID, body.ExecutorKind)
			}
			if len(body.Error) > 1000 {
				return errors.New("error too long")
			}
			now := time.Now()
			if isReporterRun {
				for n := range j.Runs {
					if j.Runs[n].ID == body.RunID {
						if j.Runs[n].RuntimeID != rt.ID {
							return diagnosis.ErrConflict
						}
						if body.Error != "" {
							if j.Runs[n].Output != "" && !strings.HasSuffix(j.Runs[n].Output, "\n") {
								j.Runs[n].Output += "\n"
							}
							j.Runs[n].Output += console.TimestampText("[ERROR] "+body.Error+"\n", now, true)
						}
						if body.Timing != nil {
							j.Runs[n].Timing = sanitizeRunTiming(body.Timing, j.Runs[n].QueueWaitMs)
						}
						break
					}
				}
				return nil
			}
			s.recordJobLog("ERROR", "executor", rt.ID, body.JobID, body.RunID, fmt.Sprintf("远程执行器任务失败 (%s): %s", firstNonEmpty(body.ExecutorKind, "agent-cli"), body.Error), "")
			for n := range j.Runs {
				if j.Runs[n].ID == body.RunID {
					if body.Error != "" {
						if j.Runs[n].Output != "" && !strings.HasSuffix(j.Runs[n].Output, "\n") {
							j.Runs[n].Output += "\n"
						}
						j.Runs[n].Output += console.TimestampText("[ERROR] "+body.Error+"\n", now, true)
					}
					if body.Timing != nil {
						j.Runs[n].Timing = sanitizeRunTiming(body.Timing, j.Runs[n].QueueWaitMs)
					}
				}
			}
			return diagnosis.Fail(j, body.RunID, rt.ID, body.Error, now)
		default:
			return errors.New("unknown client operation")
		}
	})
	if err != nil {
		diagnosisError(w, err)
		return
	}
	if isReporterRun && (parts[0] == "complete" || parts[0] == "fail") {
		outcome := remoteReporterOutcome{
			Result:    body.Result,
			Usage:     body.Usage,
			RuntimeID: rt.ID,
		}
		if parts[0] == "fail" {
			outcome.Error = body.Error
		}
		s.finishRemoteReporterRun(body.RunID, outcome)
		s.notifyTaskAvailable()
		diagnosisJSON(w, 200, map[string]interface{}{"ok": true, "terminal": true})
		return
	}
	if parts[0] == "complete" || parts[0] == "fail" {
		if updatedJob, e := s.store.GetDiagnosis(body.JobID); e == nil {
			if beforeRunsSnapshot != nil {
				s.pushCancelledRunsDiff(beforeRunsSnapshot, updatedJob, "stage cancelled or early-stopped")
			}
			s.recordJobRunSkillsOutcome(updatedJob, body.RunID, parts[0] == "complete")
			archID, jID, rID := updatedJob.ArchiveID, body.JobID, body.RunID
			model.SafeGo("sandbox_run_cleanup", func() {
				s.cleanupRunSandbox(context.Background(), archID, jID, rID)
			})
			var compIssue *model.DiagnosisIssue
			if completedIssueID != "" {
				compIssue = diagnosis.Issue(updatedJob, completedIssueID)
			}
			s.onDiagnosisJobStateUpdated(prevRootStatus, updatedJob, compIssue)
		}
		s.notifyTaskAvailable()
	}
	terminal := false
	if updatedJob, e := s.store.GetDiagnosis(body.JobID); e == nil && len(updatedJob.Issues) > 0 {
		if updatedJob.IsSolo() {
			terminal = updatedJob.Issues[0].Status == "cancelled"
		} else {
			terminal = updatedJob.Issues[0].Status == "done" || updatedJob.Issues[0].Status == "cancelled" || updatedJob.Issues[0].Status == "failed"
		}
	}
	diagnosisJSON(w, 200, map[string]interface{}{"ok": true, "terminal": terminal})
}

func soloSessionTerminal(j *model.DiagnosisJob, issue *model.DiagnosisIssue, now time.Time) bool {
	if j == nil || len(j.Issues) == 0 {
		return true
	}
	if j.Issues[0].Status == "cancelled" {
		return true
	}
	if issue != nil && issue.SoloSessionGen < j.SoloSessionGen {
		return true
	}
	st := j.Issues[0].Status
	if (st == "done" || st == "failed") && !j.UpdatedAt.IsZero() && now.Sub(j.UpdatedAt) > 24*time.Hour {
		return true
	}
	return false
}

func (s *Server) streamDiagnosisEvents(w http.ResponseWriter, r *http.Request, u *model.User, id string) {
	after, _ := strconv.Atoi(r.URL.Query().Get("after"))
	if after < 0 {
		after = 0
	}
	if h, e := strconv.Atoi(r.Header.Get("Last-Event-ID")); e == nil && h > after {
		after = h
	}
	f, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", 500)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()
	for {
		j, err := s.store.GetDiagnosis(id)
		if err != nil {
			return
		}
		current, err := s.store.GetUserByUsername(u.Username)
		if err != nil || !s.canViewDiagnosis(current, j) {
			return
		}
		for _, event := range j.Events {
			if event.Sequence > after {
				data, _ := json.Marshal(event)
				if _, err = fmt.Fprintf(w, "id: %d\ndata: %s\n\n", event.Sequence, data); err != nil {
					return
				}
				after = event.Sequence
			}
		}
		if _, err = fmt.Fprint(w, ": heartbeat\n\n"); err != nil {
			return
		}
		f.Flush()
		if j.Issues[0].Status != "in_progress" {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-s.ServerContext().Done():
			return
		case <-ticker.C:
		}
	}
}

type diagnosisFileAccessPreviewRequest struct {
	ArchiveID     string                     `json:"archive_id"`
	Component     string                     `json:"component"`
	FileAccess    *model.ComponentFileAccess `json:"file_access"`
	CompareLegacy bool                       `json:"compare_legacy"`
	Filter        string                     `json:"filter"` // "all", "allowed", "denied"
	Page          int                        `json:"page"`
	PageSize      int                        `json:"page_size"`
}

func (s *Server) handleDiagnosisFileAccessPreview(w http.ResponseWriter, r *http.Request, u *model.User) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req diagnosisFileAccessPreviewRequest
	if err := diagnosisDecode(w, r, &req); err != nil {
		diagnosisError(w, err)
		return
	}
	req.ArchiveID = strings.TrimSpace(req.ArchiveID)
	if req.ArchiveID == "" {
		http.Error(w, "归档 ID 不能为空", http.StatusBadRequest)
		return
	}
	if !s.canUserAccessArchive(u, req.ArchiveID) {
		http.Error(w, "无归档访问权限", http.StatusForbidden)
		return
	}
	archive, err := s.store.GetArchive(req.ArchiveID)
	if err != nil || archive.Status != "ready" || archive.ExtractPath == "" {
		http.Error(w, "归档尚未就绪或不存在", http.StatusBadRequest)
		return
	}
	if err := diagnosis.ValidateComponentFileAccess(req.FileAccess); err != nil {
		http.Error(w, "文件访问规则格式错误: "+err.Error(), http.StatusBadRequest)
		return
	}

	files, err := (&serverArchiveCatalog{srv: s}).ListArchiveFiles(r.Context(), u, req.ArchiveID)
	if err != nil {
		diagnosisError(w, err)
		return
	}

	type previewEntry struct {
		Path          string `json:"path"`
		Size          int64  `json:"size"`
		Allowed       bool   `json:"allowed"`
		Reason        string `json:"reason"`
		LegacyAllowed bool   `json:"legacy_allowed"`
	}

	var allEntries []previewEntry
	totalFiles := 0
	allowedCount := 0
	deniedCount := 0
	legacyAllowedCount := 0
	addedCount := 0
	removedCount := 0
	var addedFiles []string
	var removedFiles []string

	for _, f := range files {
		if f.IsDirectory {
			continue
		}
		totalFiles++
		relPath := f.RelativePath
		allowed, reason := diagnosis.MatchComponentFileAccess(req.Component, req.FileAccess, relPath)
		legacyAllowed := diagnosis.MatchLegacyComponentFile(req.Component, relPath) && diagnosis.IsBaseSecurityAllowed(relPath)

		if allowed {
			allowedCount++
		} else {
			deniedCount++
		}
		if legacyAllowed {
			legacyAllowedCount++
		}

		if allowed && !legacyAllowed {
			addedCount++
			if len(addedFiles) < 100 {
				addedFiles = append(addedFiles, relPath)
			}
		} else if !allowed && legacyAllowed {
			removedCount++
			if len(removedFiles) < 100 {
				removedFiles = append(removedFiles, relPath)
			}
		}

		includeEntry := true
		switch req.Filter {
		case "allowed":
			includeEntry = allowed
		case "denied":
			includeEntry = !allowed
		}

		if includeEntry {
			allEntries = append(allEntries, previewEntry{
				Path:          relPath,
				Size:          f.Size,
				Allowed:       allowed,
				Reason:        reason,
				LegacyAllowed: legacyAllowed,
			})
		}
	}

	page := req.Page
	if page < 1 {
		page = 1
	}
	pageSize := req.PageSize
	if pageSize <= 0 {
		pageSize = 50
	}
	if pageSize > 200 {
		pageSize = 200
	}

	totalFiltered := len(allEntries)
	start := (page - 1) * pageSize
	if start > totalFiltered {
		start = totalFiltered
	}
	end := start + pageSize
	if end > totalFiltered {
		end = totalFiltered
	}

	pagedList := allEntries[start:end]

	resp := map[string]interface{}{
		"total_files":          totalFiles,
		"allowed_count":        allowedCount,
		"denied_count":         deniedCount,
		"legacy_allowed_count": legacyAllowedCount,
		"added_count":          addedCount,
		"removed_count":        removedCount,
		"added_files":          addedFiles,
		"removed_files":        removedFiles,
		"page":                 page,
		"page_size":            pageSize,
		"total_matched":        totalFiltered,
		"has_more":             end < totalFiltered,
		"entries":              pagedList,
	}
	diagnosisJSON(w, http.StatusOK, resp)
}

func (s *Server) sreCompleteFunc(username string) diagnosis.CompleteFunc {
	if s.aiSvc == nil {
		return nil
	}
	return func(ctx context.Context, system, prompt string) (string, error) {
		answer, _, err := s.aiSvc.CompleteDiagnosis(ctx, username, system, prompt)
		return answer, err
	}
}

func (s *Server) handleDiagnosisPreflight(w http.ResponseWriter, r *http.Request, u *model.User) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		ArchiveID string `json:"archive_id"`
		Symptom   string `json:"symptom"`
	}
	if err := diagnosisDecode(w, r, &body); err != nil {
		diagnosisError(w, err)
		return
	}
	body.Symptom = strings.TrimSpace(body.Symptom)
	if body.Symptom == "" {
		http.Error(w, "请提供具体的故障现象描述", 400)
		return
	}
	if body.ArchiveID != "" && !s.canUserAccessArchive(u, body.ArchiveID) {
		http.Error(w, "无归档访问权限", 403)
		return
	}
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		diagnosisError(w, err)
		return
	}
	runtimes, err := s.store.ListDiagnosisRuntimes()
	if err != nil {
		diagnosisError(w, err)
		return
	}
	now := time.Now().UTC()
	// Liveness is a local readiness check, not an inference request. Model
	// triage runs once during actual job creation; preflight must not consume
	// quota or wait minutes when the provider is unavailable.
	result := diagnosis.CheckPreflight(cfg, body.Symptom, runtimes, now)
	diagnosisJSON(w, 200, result)
}

func sanitizeRunTiming(in *model.RunTimingBreakdown, existingQueueWait int64) *model.RunTimingBreakdown {
	if in == nil {
		return nil
	}
	const maxTimingMs = int64(7 * 24 * time.Hour / time.Millisecond)
	const maxCalls = 1000000
	clampMs := func(v int64) int64 {
		if v < 0 {
			return 0
		}
		if v > maxTimingMs {
			return maxTimingMs
		}
		return v
	}
	clampCalls := func(v int) int {
		if v < 0 {
			return 0
		}
		if v > maxCalls {
			return maxCalls
		}
		return v
	}
	out := &model.RunTimingBreakdown{
		QueueWaitMs:     clampMs(in.QueueWaitMs),
		PrepMs:          clampMs(in.PrepMs),
		SkillMs:         clampMs(in.SkillMs),
		MCPMs:           clampMs(in.MCPMs),
		EnvCheckMs:      clampMs(in.EnvCheckMs),
		MaterializeMs:   clampMs(in.MaterializeMs),
		SessionMs:       clampMs(in.SessionMs),
		InferenceMs:     clampMs(in.InferenceMs),
		FirstChunkMs:    clampMs(in.FirstChunkMs),
		InferenceCalls:  clampCalls(in.InferenceCalls),
		ToolMs:          clampMs(in.ToolMs),
		ToolCalls:       clampCalls(in.ToolCalls),
		RetryOverheadMs: clampMs(in.RetryOverheadMs),
	}
	if existingQueueWait > 0 {
		out.QueueWaitMs = existingQueueWait
	}
	if out.QueueWaitMs == 0 && out.PrepMs == 0 && out.SkillMs == 0 && out.MCPMs == 0 &&
		out.EnvCheckMs == 0 && out.MaterializeMs == 0 && out.SessionMs == 0 &&
		out.InferenceMs == 0 && out.FirstChunkMs == 0 && out.InferenceCalls == 0 &&
		out.ToolMs == 0 && out.ToolCalls == 0 && out.RetryOverheadMs == 0 {
		return nil
	}
	return out
}
