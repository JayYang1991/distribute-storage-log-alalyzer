package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func (s *Server) handleSquadTasks(w http.ResponseWriter, r *http.Request, parts []string, u *model.User) {
	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			archiveFilter := strings.TrimSpace(r.URL.Query().Get("archive_id"))
			limitParam, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("limit")))
			offsetParam, _ := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("offset")))
			if offsetParam < 0 {
				offsetParam = 0
			}
			if limitParam > 500 {
				limitParam = 500
			}
			if txID, tErr := s.store.CurrentTxID(); tErr == nil && txID > 0 {
				etag := fmt.Sprintf(`W/"sq-%d-%d-%s-%s-%s-%d-%d"`, txID, s.store.UserCacheEpoch(), u.Username, u.Role, archiveFilter, offsetParam, limitParam)
				w.Header().Set("ETag", etag)
				if r.Header.Get("If-None-Match") == etag {
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
			jobs, err := s.store.ListDiagnosesMeta()
			if err != nil {
				diagnosisError(w, err)
				return
			}
			archiveMap := make(map[string]*model.LogArchive)
			if allArcs, err := s.store.ListArchives("", true); err == nil {
				for _, a := range allArcs {
					archiveMap[a.ID] = a
				}
			}
			out := []map[string]interface{}{}
			for n := len(jobs) - 1; n >= 0; n-- {
				j := jobs[n]
				if (j.Kind != "squad" && j.Kind != "solo") || !s.canViewDiagnosis(u, &j) {
					continue
				}
				if archiveFilter != "" && j.ArchiveID != archiveFilter {
					continue
				}
				status, phase := "unknown", ""
				if len(j.Issues) > 0 {
					status, phase = j.Issues[0].Status, j.Issues[0].Phase
				}
				agentNames := make(map[string]string, len(j.Config.Agents))
				for _, ag := range j.Config.Agents {
					if ag.ID != "" {
						agentNames[ag.ID] = ag.Name
					}
				}
				stageTotal, stageDone, stageRunning, stageFailed, stageBlocked := 0, 0, 0, 0, 0
				var activeRunning, activeProblem *model.DiagnosisIssue
				for idx := range j.Issues {
					iss := &j.Issues[idx]
					if iss.Kind == "root" {
						continue
					}
					stageTotal++
					switch iss.Status {
					case "done":
						stageDone++
					case "in_progress":
						stageRunning++
						activeRunning = iss
					case "failed":
						stageFailed++
						activeProblem = iss
					case "blocked":
						stageBlocked++
						activeProblem = iss
					}
				}
				activeStageTitle := ""
				activeIssue := activeRunning
				if activeIssue == nil {
					activeIssue = activeProblem
				}
				if activeIssue != nil {
					agentLabel := agentNames[activeIssue.AgentID]
					if agentLabel == "" {
						agentLabel = activeIssue.AgentID
					}
					if agentLabel != "" && activeIssue.Title != "" {
						activeStageTitle = agentLabel + " · " + activeIssue.Title
					} else if activeIssue.Title != "" {
						activeStageTitle = activeIssue.Title
					} else {
						activeStageTitle = agentLabel
					}
				}
				stageProgress := map[string]int{
					"total":   stageTotal,
					"done":    stageDone,
					"running": stageRunning,
					"failed":  stageFailed,
					"blocked": stageBlocked,
				}
				var acceptanceSummary map[string]interface{}
				if j.Acceptance != nil {
					accPassed, accFailed := 0, 0
					for _, chk := range j.Acceptance.Checks {
						switch chk.Status {
						case "passed":
							accPassed++
						case "failed":
							accFailed++
						}
					}
					acceptanceSummary = map[string]interface{}{
						"status": j.Acceptance.Status,
						"passed": accPassed,
						"failed": accFailed,
						"total":  len(j.Acceptance.Criteria),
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
				item := map[string]interface{}{
					"id":                      j.ID,
					"kind":                    j.Kind,
					"archive_id":              j.ArchiveID,
					"archive_tag":             archiveTag,
					"archive_tags":            archiveTags,
					"archive_name":            archiveName,
					"archive_remark":          archiveRemark,
					"title":                   j.Symptom,
					"description":             j.TaskDescription,
					"execution_mode":          j.EffectiveExecutionMode(),
					"direct_agent_id":         j.DirectAgentID,
					"direct_component":        j.DirectComponent,
					"escalated_from_job_id":   j.EscalatedFromJobID,
					"window_start":            j.WindowStart,
					"window_end":              j.WindowEnd,
					"enable_logkb_pre_triage": j.EnableLogKBPreTriage,
					"squad":                   j.Squad,
					"status":                  status,
					"phase":                   phase,
					"stage_progress":          stageProgress,
					"active_stage_title":      activeStageTitle,
					"created_at":              j.CreatedAt,
					"updated_at":              j.UpdatedAt,
					"duration_ms":             durationMs,
					"timing_breakdown":        j.ComputeTimingBreakdown(),
					"owner":                   j.Owner,
					"can_manage":              canManageSquadTask(u, &j),
					"autopilot_id":            j.AutopilotID,
					"trigger_source":          j.TriggerSource,
				}
				if acceptanceSummary != nil {
					item["acceptance_summary"] = acceptanceSummary
				}
				if j.IsSolo() {
					turnCount := len(j.SoloTurns)
					if turnCount == 0 {
						turnCount = stageTotal
					}
					item["solo_turn_count"] = turnCount
					item["solo_session_gen"] = j.SoloSessionGen
				}
				out = append(out, item)
			}
			if offsetParam > 0 || limitParam > 0 {
				if offsetParam >= len(out) {
					out = []map[string]interface{}{}
				} else {
					out = out[offsetParam:]
					if limitParam > 0 && limitParam < len(out) {
						out = out[:limitParam]
					}
				}
			}
			diagnosisJSON(w, 200, out)
		case http.MethodPost:
			var body struct {
				Kind                 string   `json:"kind,omitempty"`
				SquadID              string   `json:"squad_id"`
				ArchiveID            string   `json:"archive_id,omitempty"`
				Title                string   `json:"title"`
				Description          string   `json:"description"`
				WorkflowType         string   `json:"workflow_type,omitempty"`
				ExecutionMode        string   `json:"execution_mode,omitempty"`
				DirectAgentID        string   `json:"direct_agent_id,omitempty"`
				DirectComponent      string   `json:"direct_component,omitempty"`
				Priority             int      `json:"priority"`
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
			}
			if err := diagnosisDecode(w, r, &body); err != nil {
				diagnosisError(w, err)
				return
			}
			if body.Priority < 0 || body.Priority > 3 {
				http.Error(w, "priority must be 0..3", 400)
				return
			}
			body.WorkflowType = strings.TrimSpace(body.WorkflowType)
			if body.WorkflowType != "" && body.WorkflowType != "generic" && body.WorkflowType != "diagnostic" {
				http.Error(w, "workflow_type 只能为 generic 或 diagnostic", 400)
				return
			}
			body.ArchiveID = strings.TrimSpace(body.ArchiveID)
			var archiveTags []string
			if body.ArchiveID != "" {
				if !s.canUserAccessArchive(u, body.ArchiveID) {
					http.Error(w, "无归档访问权限", 403)
					return
				}
				archive, e := s.store.GetArchive(body.ArchiveID)
				if e != nil || archive.Status != "ready" || archive.ExtractPath == "" {
					http.Error(w, "归档尚未就绪", 400)
					return
				}
				archiveTags = append([]string(nil), archive.Tags...)
			}
			var dispatchOverrides *model.SquadDispatchOverrides
			if strings.TrimSpace(body.DispatchMode) != "" || strings.TrimSpace(body.StagePresetID) != "" || len(body.RequireAgents) > 0 || len(body.ExcludeAgents) > 0 || len(body.TargetComponents) > 0 {
				dispatchOverrides = &model.SquadDispatchOverrides{
					DispatchMode:     strings.TrimSpace(body.DispatchMode),
					StagePresetID:    strings.TrimSpace(body.StagePresetID),
					RequireAgents:    body.RequireAgents,
					ExcludeAgents:    body.ExcludeAgents,
					TargetComponents: body.TargetComponents,
				}
			}

			cfg, err := s.store.GetDiagnosisConfig()
			if err != nil {
				diagnosisError(w, err)
				return
			}
			isSoloRequest := strings.TrimSpace(body.Kind) == "solo" || strings.TrimSpace(body.ExecutionMode) == "direct" || (strings.TrimSpace(body.SquadID) == "" && strings.TrimSpace(body.DirectAgentID) != "")
			if isSoloRequest {
				for _, ag := range cfg.Agents {
					if ag.ID == strings.TrimSpace(body.DirectAgentID) && !diagnosis.CanUserUseAgent(u, ag) {
						http.Error(w, "无权使用所选独立专家 Agent", http.StatusForbidden)
						return
					}
				}
			} else {
				for _, sq := range cfg.Squads {
					if sq.ID == strings.TrimSpace(body.SquadID) && !diagnosis.CanUserUseSquad(u, sq) {
						http.Error(w, "无权使用所选小队", http.StatusForbidden)
						return
					}
				}
			}
			var job *model.DiagnosisJob
			if isSoloRequest {
				job, err = diagnosis.NewSoloJob(u.Username, body.Title, body.Description, body.DirectAgentID, body.ArchiveID, cfg)
			} else {
				var targetSquad *model.AgentSquad
				for i := range cfg.Squads {
					if cfg.Squads[i].ID == strings.TrimSpace(body.SquadID) {
						sqCopy := cfg.Squads[i]
						targetSquad = &sqCopy
						break
					}
				}
				var fastPathDone bool
				if targetSquad != nil {
					if fpAgentID, fpComp, fpReason, ok := diagnosis.EvaluateSquadFastPathWithTags(body.Title, body.Description, archiveTags, targetSquad, cfg, dispatchOverrides); ok {
						var fpAgent model.DiagnosisAgent
						for _, ag := range cfg.Agents {
							if ag.ID == fpAgentID {
								fpAgent = ag
								break
							}
						}
						if fpAgent.ID != "" && diagnosis.CanUserUseAgent(u, fpAgent) {
							job, err = diagnosis.NewSoloJob(u.Username, body.Title, body.Description, fpAgentID, body.ArchiveID, cfg)
							if err == nil {
								job.DirectComponent = fpComp
								detail := fmt.Sprintf("任务命中快速通道，直接由专家 %s", fpAgentID)
								if fpComp != "" {
									detail += fmt.Sprintf(" (%s)", fpComp)
								}
								if fpReason != "" {
									detail += "：" + fpReason
								}
								diagnosis.Event(job, job.Issues[0].ID, "squad.fast_path_solo", detail)
								fastPathDone = true
							}
						}
					}
				}
				if !fastPathDone {
					opts := diagnosis.SquadJobOptions{
						ArchiveTags:       archiveTags,
						DispatchOverrides: dispatchOverrides,
					}
					if targetSquad != nil && targetSquad.SchedulingPolicy != nil && targetSquad.SchedulingPolicy.EnableTemplateReuse {
						wfType := body.WorkflowType
						if wfType == "" {
							wfType = targetSquad.EffectiveWorkflowType()
						}
						arcTag := ""
						if len(archiveTags) > 0 {
							arcTag = archiveTags[0]
						}
						tplKey := diagnosis.SquadTemplateKey(targetSquad.ID, wfType, arcTag)
						if tpl, tErr := s.store.GetSquadTemplate(tplKey); tErr == nil && tpl != nil && len(tpl.Criteria) > 0 {
							opts.TemplateCriteria = tpl.Criteria
							opts.TemplateKey = tplKey
							tpl.UseCount++
							_ = s.store.SaveSquadTemplate(*tpl)
						}
					}
					job, err = diagnosis.NewSquadJobWithOptions(u.Username, body.Title, body.Description, body.SquadID, body.ArchiveID, cfg, opts)
				}
			}
			if err != nil {
				diagnosisError(w, err)
				return
			}
			if len(body.ExtraSkillIDs) > 0 {
				job.ExtraSkillIDs = body.ExtraSkillIDs
				job.Config.Skills = cfg.Skills
				diagnosis.PrepareJobSkillSnapshot(job)
			}
			if body.ArchiveID != "" {
				if arc, e := s.store.GetArchive(body.ArchiveID); e == nil && arc != nil {
					job.ArchiveName = arc.Filename
					job.ArchiveRemark = arc.Remark
					job.ArchiveTags = arc.Tags
					if len(arc.Tags) > 0 {
						job.ArchiveTag = arc.Tags[0]
					}
				}
			}
			if body.WorkflowType != "" && job.Squad != nil {
				job.Squad.WorkflowType = body.WorkflowType
				if job.EffectiveWorkflowType() == "diagnostic" && job.ArchiveID == "" {
					http.Error(w, "专业日志诊断流程小队必须关联具体的日志归档", 400)
					return
				}
			}
			job.Priority = body.Priority
			job.WindowStart = strings.TrimSpace(body.WindowStart)
			job.WindowEnd = strings.TrimSpace(body.WindowEnd)
			enablePreTriage := job.Squad != nil && job.Squad.EffectiveDiagnosticConfig().EnableLogKBPreTriage
			if body.EnableLogKBPreTriage != nil {
				enablePreTriage = *body.EnableLogKBPreTriage
			}
			job.EnableLogKBPreTriage = enablePreTriage
			if enablePreTriage {
				topK := body.LogKBTopK
				if topK <= 0 && job.Squad != nil {
					topK = job.Squad.EffectiveDiagnosticConfig().LogKBTopK
				}
				if topK <= 0 {
					topK = 8
				}
				s.runSquadLogKBPreTriage(r.Context(), job, body.ArchiveID, body.Title, body.Description, topK)
			}
			if job.WindowStart == "" && job.WindowEnd == "" {
				anchorTime := time.Now().UTC()
				if body.ArchiveID != "" {
					if arc, e := s.store.GetArchive(body.ArchiveID); e == nil && arc != nil && !arc.UploadTime.IsZero() {
						anchorTime = arc.UploadTime
					}
				}
				if inferred, ok := diagnosis.InferFaultTimeWindow(body.Title+" "+body.Description, anchorTime); ok {
					job.WindowStart = inferred.StartTime
					job.WindowEnd = inferred.EndTime
					diagnosis.Event(job, job.Issues[0].ID, "job.time_window_inferred", fmt.Sprintf("已从任务描述自动识别故障时间窗口: %s ~ %s (%s)", job.WindowStart, job.WindowEnd, inferred.Reason))
				}
			}
			key := r.Header.Get("Idempotency-Key")
			if len(key) > 128 {
				http.Error(w, "idempotency key too long", 400)
				return
			}
			payload, _ := json.Marshal(body)
			created, reused, err := s.store.CreateDiagnosisOnce(job, key, string(payload))
			if err != nil {
				diagnosisError(w, err)
				return
			}
			status := 201
			if reused {
				status = 200
			} else {
				s.notifyTaskAvailable()
			}
			diagnosisJSON(w, status, created)
		default:
			w.WriteHeader(405)
		}
		return
	}
	job, err := s.store.GetDiagnosis(parts[1])
	if err != nil {
		diagnosisError(w, err)
		return
	}
	if (job.Kind != "squad" && job.Kind != "solo") || !canManageSquadTask(u, job) {
		http.Error(w, "仅管理员和任务创建者可以操作 AI 任务", http.StatusForbidden)
		return
	}
	if len(parts) == 3 && parts[2] == "solo-turn" && r.Method == http.MethodPost {
		var body struct {
			Message      string `json:"message"`
			Guidance     string `json:"guidance"`
			ResetSession bool   `json:"reset_session"`
		}
		if err := diagnosisDecode(w, r, &body); err != nil {
			diagnosisError(w, err)
			return
		}
		msg := strings.TrimSpace(body.Message)
		if msg == "" {
			msg = strings.TrimSpace(body.Guidance)
		}
		var createdTurn *model.SoloTurn
		err := s.store.UpdateDiagnosis(parts[1], func(job *model.DiagnosisJob) error {
			if !s.canViewDiagnosis(u, job) {
				return errors.New("无任务访问权限")
			}
			t, e := diagnosis.SendSoloTurn(job, msg, time.Now().UTC(), u.Username, body.ResetSession)
			if e != nil {
				return e
			}
			createdTurn = t
			return nil
		})
		if err != nil {
			diagnosisError(w, err)
			return
		}
		updated, _ := s.store.GetDiagnosis(parts[1])
		s.notifyTaskAvailable()
		diagnosisJSON(w, 200, map[string]interface{}{"ok": true, "turn": createdTurn, "job": updated})
		return
	}
	if len(parts) == 3 && parts[2] == "solo-cancel-turn" && r.Method == http.MethodPost {
		beforeCancel, _ := s.store.GetDiagnosis(parts[1])
		err := s.store.UpdateDiagnosis(parts[1], func(job *model.DiagnosisJob) error {
			if !s.canViewDiagnosis(u, job) {
				return errors.New("无任务访问权限")
			}
			return diagnosis.CancelSoloTurn(job, time.Now().UTC(), u.Username)
		})
		if err != nil {
			diagnosisError(w, err)
			return
		}
		updated, _ := s.store.GetDiagnosis(parts[1])
		s.pushCancelledRunsDiff(beforeCancel, updated, "solo turn cancelled")
		diagnosisJSON(w, 200, map[string]interface{}{"ok": true, "job": updated})
		return
	}
	if len(parts) == 3 && parts[2] == "resume" && r.Method == http.MethodPost {
		var body struct {
			Guidance string `json:"guidance"`
			Answers  []struct {
				ID     string   `json:"id"`
				Prompt string   `json:"prompt"`
				Values []string `json:"values"`
			} `json:"answers,omitempty"`
		}
		if err := diagnosisDecode(w, r, &body); err != nil {
			diagnosisError(w, err)
			return
		}
		guidance := strings.TrimSpace(body.Guidance)
		if len(body.Answers) > 0 {
			var lines []string
			if guidance != "" {
				lines = append(lines, guidance)
			}
			lines = append(lines, "【人工澄清回答】")
			for _, ans := range body.Answers {
				vals := make([]string, 0, len(ans.Values))
				for _, v := range ans.Values {
					if tv := strings.TrimSpace(v); tv != "" {
						vals = append(vals, tv)
					}
				}
				if len(vals) == 0 {
					continue
				}
				label := strings.TrimSpace(ans.Prompt)
				if label == "" {
					label = strings.TrimSpace(ans.ID)
				}
				if label != "" {
					lines = append(lines, fmt.Sprintf("- %s：%s", label, strings.Join(vals, "、")))
				} else {
					lines = append(lines, "- "+strings.Join(vals, "、"))
				}
			}
			guidance = strings.Join(lines, "\n")
		}
		err := s.store.UpdateDiagnosis(parts[1], func(job *model.DiagnosisJob) error {
			if !s.canViewDiagnosis(u, job) {
				return errors.New("无任务访问权限")
			}
			if job.IsSolo() {
				return diagnosis.ResumeSolo(job, guidance, time.Now().UTC(), u.Username)
			}
			return diagnosis.ResumeSquad(job, guidance, time.Now().UTC(), u.Username)
		})
		if err != nil {
			diagnosisError(w, err)
			return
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
		err := s.store.UpdateDiagnosis(parts[1], func(job *model.DiagnosisJob) error {
			if !s.canViewDiagnosis(u, job) {
				return errors.New("无任务访问权限")
			}
			if job.IsSolo() {
				return diagnosis.ResumeSolo(job, strings.TrimSpace(body.Guidance), time.Now().UTC(), u.Username)
			}
			return diagnosis.RetrySquadJob(job, strings.TrimSpace(body.Guidance), time.Now().UTC(), u.Username)
		})
		if err != nil {
			diagnosisError(w, err)
			return
		}
		s.notifyTaskAvailable()
		diagnosisJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if len(parts) == 3 && parts[2] == "escalate" && r.Method == http.MethodPost {
		if !s.canViewDiagnosis(u, job) {
			http.Error(w, "无任务访问权限", http.StatusForbidden)
			return
		}
		var body struct {
			SquadID  string `json:"squad_id"`
			Guidance string `json:"guidance"`
		}
		_ = diagnosisDecode(w, r, &body)
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			diagnosisError(w, err)
			return
		}
		escalated, err := diagnosis.EscalateSoloToSquadJob(job, u.Username, body.SquadID, body.Guidance, cfg, time.Now().UTC())
		if err != nil {
			diagnosisError(w, err)
			return
		}
		if err := s.store.CreateDiagnosis(escalated); err != nil {
			diagnosisError(w, err)
			return
		}
		s.notifyTaskAvailable()
		diagnosisJSON(w, 201, escalated)
		return
	}
	if len(parts) == 3 && parts[2] == "leader-directive" && r.Method == http.MethodPost {
		var body struct {
			Directive         string   `json:"directive"`
			RequireAgents     []string `json:"require_agents"`
			ExcludeAgents     []string `json:"exclude_agents"`
			RequireComponents []string `json:"require_components"`
		}
		if err := diagnosisDecode(w, r, &body); err != nil {
			diagnosisError(w, err)
			return
		}
		var created *model.SquadLeaderDirective
		err := s.store.UpdateDiagnosis(parts[1], func(job *model.DiagnosisJob) error {
			if !s.canViewDiagnosis(u, job) {
				return errors.New("无小队任务访问权限")
			}
			d, e := diagnosis.AddSquadLeaderDirective(job, body.Directive, body.RequireAgents, body.ExcludeAgents, body.RequireComponents, u.Username, time.Now().UTC())
			if e != nil {
				return e
			}
			created = d
			return nil
		})
		if err != nil {
			diagnosisError(w, err)
			return
		}
		diagnosisJSON(w, 200, map[string]interface{}{"ok": true, "directive": created})
		return
	}
	if len(parts) == 3 && parts[2] == "inject-stage" && r.Method == http.MethodPost {
		var body model.SquadInjectStageRequest
		if err := diagnosisDecode(w, r, &body); err != nil {
			diagnosisError(w, err)
			return
		}
		body.Author = u.Username
		var created *model.DiagnosisIssue
		err := s.store.UpdateDiagnosis(parts[1], func(job *model.DiagnosisJob) error {
			if !s.canViewDiagnosis(u, job) {
				return errors.New("无小队任务访问权限")
			}
			st, e := diagnosis.InjectSquadStage(job, body, time.Now().UTC())
			if e != nil {
				return e
			}
			created = st
			return nil
		})
		if err != nil {
			diagnosisError(w, err)
			return
		}
		s.notifyTaskAvailable()
		diagnosisJSON(w, 201, map[string]interface{}{"ok": true, "stage": created})
		return
	}
	if len(parts) == 3 && parts[2] == "invite-specialist" && r.Method == http.MethodPost {
		if !s.canViewDiagnosis(u, job) {
			http.Error(w, "无小队任务访问权限", http.StatusForbidden)
			return
		}
		if job.Kind != "squad" || job.Squad == nil {
			http.Error(w, "仅协同小队任务支持动态邀请专家", http.StatusBadRequest)
			return
		}
		var body struct {
			AgentID string `json:"agent_id"`
			Reason  string `json:"reason"`
		}
		if err := diagnosisDecode(w, r, &body); err != nil {
			diagnosisError(w, err)
			return
		}
		targetID := strings.TrimSpace(body.AgentID)
		if targetID == "" {
			http.Error(w, "agent_id 必填", http.StatusBadRequest)
			return
		}
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			diagnosisError(w, err)
			return
		}
		var target model.DiagnosisAgent
		found := false
		for _, ag := range cfg.Agents {
			if ag.ID == targetID {
				target = ag
				found = true
				break
			}
		}
		if !found {
			http.Error(w, "目标专家 Agent 不存在", http.StatusNotFound)
			return
		}
		if !diagnosis.CanUserUseAgent(u, target) {
			http.Error(w, "无权邀请该专家 Agent", http.StatusForbidden)
			return
		}
		var leader model.DiagnosisAgent
		for _, ag := range job.Config.Agents {
			if ag.ID == job.Squad.LeaderAgentID {
				leader = ag
				break
			}
		}
		var targetBindings []model.DiagnosisBinding
		for _, b := range cfg.Bindings {
			if b.AgentID == targetID {
				targetBindings = append(targetBindings, b)
			}
		}
		var memberIDs []string
		err = s.store.UpdateDiagnosis(parts[1], func(j *model.DiagnosisJob) error {
			if !s.canViewDiagnosis(u, j) {
				return errors.New("无小队任务访问权限")
			}
			if e := diagnosis.InviteSquadSpecialist(j, target, targetBindings, u.Username, true, leader, time.Now().UTC()); e != nil {
				return e
			}
			if reason := strings.TrimSpace(body.Reason); reason != "" && len(j.Issues) > 0 {
				diagnosis.Event(j, j.Issues[0].ID, "squad.specialist_invite_reason", fmt.Sprintf("邀请说明 (%s -> %s): %s", u.Username, targetID, reason))
			}
			memberIDs = append([]string(nil), j.Squad.MemberIDs...)
			return nil
		})
		if err != nil {
			if strings.Contains(err.Error(), "A2A 策略拒绝") {
				http.Error(w, err.Error(), http.StatusForbidden)
				return
			}
			diagnosisError(w, err)
			return
		}
		s.notifyTaskAvailable()
		diagnosisJSON(w, 200, map[string]interface{}{"ok": true, "agent_id": targetID, "member_ids": memberIDs})
		return
	}
	if len(parts) == 5 && parts[2] == "stages" && parts[4] == "steer" && r.Method == http.MethodPost {
		var body struct {
			Guidance string `json:"guidance"`
			Preempt  bool   `json:"preempt"`
		}
		if err := diagnosisDecode(w, r, &body); err != nil {
			diagnosisError(w, err)
			return
		}
		beforeSteer, _ := s.store.GetDiagnosis(parts[1])
		err := s.store.UpdateDiagnosis(parts[1], func(job *model.DiagnosisJob) error {
			if !s.canViewDiagnosis(u, job) {
				return errors.New("无小队任务访问权限")
			}
			return diagnosis.SteerSquadStage(job, parts[3], body.Guidance, body.Preempt, time.Now().UTC(), u.Username)
		})
		if err != nil {
			diagnosisError(w, err)
			return
		}
		if body.Preempt {
			if updated, e := s.store.GetDiagnosis(parts[1]); e == nil {
				s.pushCancelledRunsDiff(beforeSteer, updated, "stage preempted")
			}
		}
		s.notifyTaskAvailable()
		diagnosisJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if len(parts) == 5 && parts[2] == "stages" && parts[4] == "retry" && r.Method == http.MethodPost {
		err := s.store.UpdateDiagnosis(parts[1], func(job *model.DiagnosisJob) error {
			if !s.canViewDiagnosis(u, job) {
				return errors.New("无小队任务访问权限")
			}
			return diagnosis.RetrySquadStage(job, parts[3], time.Now().UTC())
		})
		if err != nil {
			diagnosisError(w, err)
			return
		}
		s.notifyTaskAvailable()
		diagnosisJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	http.NotFound(w, r)
}

func (s *Server) squadTool(j *model.DiagnosisJob, runID, runtime string, req diagnosis.ToolRequest) (json.RawMessage, error) {
	run, err := diagnosis.ActiveRun(j, runID, runtime, time.Now())
	if err != nil {
		return nil, err
	}
	// No diagnostic/file APIs are exposed merely by joining a squad.
	catalog := diagnosis.SquadTaskToolCatalog(j, diagnosis.Issue(j, run.IssueID))
	switch req.Name {
	case "read_skill", "read_skill_file":
		return s.diagnosisSkillTool(j, diagnosis.Issue(j, run.IssueID), req)
	case "append_memory":
		if req.MemoryRecord == nil {
			return nil, errors.New("memory_record required")
		}
		err := s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			return diagnosis.AppendMemory(job, runID, runtime, *req.MemoryRecord, time.Now().UTC())
		})
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]bool{"ok": true})
	case "read_memory":
		target := run.IssueID
		if req.ID != "" && req.ID != target {
			allowed := false
			for _, stage := range diagnosis.MakeTask(j, *run).Squad.Tasks {
				if stage.ID == req.ID {
					allowed = true
					break
				}
			}
			if !allowed {
				return nil, errors.New("memory stage unavailable or unauthorized")
			}
			target = req.ID
		}
		if req.Query != "" && req.Query != "current" && req.Query != "history" {
			return nil, errors.New("memory query must be current or history")
		}
		records := []model.DiagnosisMemoryRecord{}
		for _, record := range diagnosis.Issue(j, target).MemoryRecords {
			view := diagnosis.MemoryRecordView(j, record)
			if req.Query == "history" || view.Status == "valid" {
				records = append(records, view)
			}
		}
		viewData, err := json.Marshal(records)
		if err != nil {
			return nil, err
		}
		viewHash := diagnosis.ContentHash(string(viewData))
		if req.SourceHash != "" && req.SourceHash != viewHash {
			return nil, errors.New("memory view changed; restart pagination")
		}
		if req.Offset < 0 || req.Offset > len(records) {
			return nil, errors.New("invalid memory offset")
		}
		end := req.Offset + 1
		if end > len(records) {
			end = len(records)
		}
		return json.Marshal(map[string]interface{}{"records": records[req.Offset:end], "source_hash": viewHash, "next_offset": end, "has_more": end < len(records)})

	case "list_tools":
		if req.Query != "" {
			if help := diagnosis.FindTool(catalog, req.Query); help != nil {
				return json.Marshal(help)
			}
			return nil, errors.New("unknown squad tool")
		}
		return json.Marshal(catalog)
	case "read_squad_discussion":
		page, err := diagnosis.ReadSquadDiscussion(j, diagnosis.Issue(j, run.IssueID), req.AfterSequence)
		if err != nil {
			return nil, err
		}
		return json.Marshal(page)
	case "post_squad_message":
		err := s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			return diagnosis.PostSquadAgentMessage(job, runID, runtime, req.Summary, time.Now().UTC())
		})
		if err != nil {
			return nil, err
		}
		return json.Marshal(map[string]bool{"ok": true})
	case "list_squad_members":
		task := diagnosis.MakeTask(j, *run)
		roster := make([]map[string]interface{}, 0, len(task.Squad.Members))
		for _, m := range task.Squad.Members {
			entry := map[string]interface{}{
				"id":           m.ID,
				"name":         m.Name,
				"instructions": m.Instructions,
				"skill_ids":    m.SkillIDs,
			}
			if p := j.Squad.MemberProfile(m.ID); p != nil {
				if p.Role != "" {
					entry["role"] = p.Role
				}
				if p.Responsibility != "" {
					entry["responsibility"] = p.Responsibility
				}
				if len(p.Capabilities) > 0 {
					entry["capabilities"] = p.Capabilities
				}
				if p.DispatchMode != "" {
					entry["dispatch_mode"] = p.DispatchMode
				}
				if p.Priority > 0 {
					entry["priority"] = p.Priority
				}
				if p.FallbackAgentID != "" {
					entry["fallback_agent_id"] = p.FallbackAgentID
				}
				if p.MaxTasksPerJob > 0 {
					entry["max_tasks_per_job"] = p.MaxTasksPerJob
				}
			}
			var comps []string
			for _, b := range j.Config.Bindings {
				if b.AgentID == m.ID && strings.TrimSpace(b.Component) != "" {
					dup := false
					for _, c := range comps {
						if c == b.Component {
							dup = true
							break
						}
					}
					if !dup {
						comps = append(comps, b.Component)
					}
				}
			}
			if len(comps) > 0 {
				entry["components"] = comps
			}
			roster = append(roster, entry)
		}
		return json.Marshal(roster)
	case "invite_specialist":
		callerIssue := diagnosis.Issue(j, run.IssueID)
		if callerIssue == nil || callerIssue.Kind != "squad_leader" {
			return nil, errors.New("仅小队队长可调用 invite_specialist")
		}
		targetID := strings.TrimSpace(req.ID)
		if targetID == "" {
			return nil, errors.New("id (目标专家 Agent ID) 必填")
		}
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			return nil, err
		}
		var target model.DiagnosisAgent
		found := false
		for _, ag := range cfg.Agents {
			if ag.ID == targetID {
				target = ag
				found = true
				break
			}
		}
		if !found {
			return nil, errors.New("目标专家 Agent 不存在")
		}
		owner, err := s.store.GetUserByUsername(j.Owner)
		if err != nil || owner == nil || !diagnosis.CanUserUseAgent(owner, target) {
			return nil, errors.New("任务所有者无权使用目标专家 Agent")
		}
		var caller model.DiagnosisAgent
		for _, ag := range j.Config.Agents {
			if ag.ID == callerIssue.AgentID {
				caller = ag
				break
			}
		}
		if caller.ID == "" {
			caller = model.DiagnosisAgent{ID: callerIssue.AgentID}
		}
		var targetBindings []model.DiagnosisBinding
		for _, b := range cfg.Bindings {
			if b.AgentID == targetID {
				targetBindings = append(targetBindings, b)
			}
		}
		memberCount := 0
		err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			if e := diagnosis.InviteSquadSpecialist(job, target, targetBindings, caller.ID, true, caller, time.Now().UTC()); e != nil {
				return e
			}
			if reason := strings.TrimSpace(req.Summary); reason != "" && len(job.Issues) > 0 {
				diagnosis.Event(job, job.Issues[0].ID, "squad.specialist_invite_reason", fmt.Sprintf("队长邀请说明 (%s -> %s): %s", caller.ID, targetID, reason))
			}
			memberCount = len(job.Squad.MemberIDs)
			return nil
		})
		if err != nil {
			return nil, err
		}
		s.notifyTaskAvailable()
		return json.Marshal(map[string]interface{}{"ok": true, "agent_id": targetID, "member_count": memberCount})
	case "read_squad_report_group":
		group, err := diagnosis.ReadSquadReportGroup(j, diagnosis.Issue(j, run.IssueID), req.ID, req.Query)
		if err != nil {
			return nil, err
		}
		return json.Marshal(group)
	case "read_squad_tasks":
		task := diagnosis.MakeTask(j, *run)
		// One stage per page; full deliverables remain available without unbounded context.
		offset := req.Offset
		if offset < 0 || offset > len(task.Squad.Tasks) {
			return nil, errors.New("invalid task offset")
		}
		items := []diagnosis.SquadTaskView{}
		if offset < len(task.Squad.Tasks) {
			view := task.Squad.Tasks[offset]
			source := diagnosis.Issue(j, view.ID)
			view.Truncated = false
			view.Instructions = source.Question
			if source.Result != nil || req.Query == "memory" {
				report := ""
				if source.Result != nil {
					report = source.Result.Report
				}
				if req.Query == "memory" {
					report = source.Memory
				} else if req.Query != "" && req.Query != "report" {
					return nil, errors.New("query must be report or memory")
				}
				view.SourceHash = diagnosis.ContentHash(report)
				view.OriginalBytes = len(report)
				if req.SourceHash != "" && req.SourceHash != view.SourceHash {
					return nil, errors.New("content version changed; restart pagination")
				}
				start := req.FileOffset
				if start < 0 || start > len(report) {
					return nil, errors.New("invalid report byte offset")
				}
				limit := req.Limit
				if limit <= 0 || limit > 16000 {
					limit = 16000
				}
				end := start + limit
				if end > len(report) {
					end = len(report)
				}
				for end < len(report) && end > start && (report[end]&0xc0) == 0x80 {
					end--
				}
				if start < len(report) && (report[start]&0xc0) == 0x80 {
					return nil, errors.New("report offset splits UTF-8 rune")
				}
				if end == start && start < len(report) {
					return nil, errors.New("limit too small for next UTF-8 character")
				}
				view.Report = report[start:end]
				if req.Query == "memory" {
					view.Memory = view.Report
					view.MemoryTruncated = start > 0 || end < len(report)
					view.MemoryOriginalBytes = len(report)
					view.Report = ""
				}
				view.ReportNextOffset = end
				view.ReportHasMore = end < len(report)
				view.Truncated = start > 0 || end < len(report)
				if source.Result != nil {
					view.Summary = source.Result.Summary
				}
			}
			items = append(items, view)
		}
		return json.Marshal(map[string]interface{}{"tasks": items, "total": len(task.Squad.Tasks), "next_offset": offset + len(items), "has_more": offset+len(items) < len(task.Squad.Tasks)})
	default:
		return nil, errors.New("通用小队不支持此平台工具；仅允许查询成员和任务状态")
	}
}

func (s *Server) runSquadLogKBPreTriage(ctx context.Context, job *model.DiagnosisJob, archiveID, title, desc string, topK int) {
	if job == nil {
		return
	}
	var seedParts []string
	if t := strings.TrimSpace(title); t != "" {
		seedParts = append(seedParts, t)
	}
	if d := strings.TrimSpace(desc); d != "" {
		seedParts = append(seedParts, d)
	}
	if archiveID != "" {
		if rep, err := s.store.GetReport(archiveID); err == nil && rep != nil {
			if strings.TrimSpace(rep.SummaryText) != "" {
				seedParts = append(seedParts, rep.SummaryText)
			}
			for i, pat := range rep.ObservedPatterns {
				if i >= 5 {
					break
				}
				if strings.TrimSpace(pat.Pattern) != "" {
					seedParts = append(seedParts, pat.Pattern)
				}
			}
		}
	}
	querySeeds := strings.Join(seedParts, "\n")
	if strings.TrimSpace(querySeeds) == "" {
		return
	}
	var allowedComps []string
	if job.Squad != nil && len(job.Squad.EffectiveDiagnosticConfig().TargetComponents) > 0 {
		allowedComps = append(allowedComps, job.Squad.EffectiveDiagnosticConfig().TargetComponents...)
	} else {
		for _, b := range job.Config.Bindings {
			if strings.TrimSpace(b.Component) != "" {
				allowedComps = append(allowedComps, strings.TrimSpace(b.Component))
			}
		}
	}
	hits := s.searchLogKBBundles(ctx, querySeeds, "", allowedComps, topK)
	candidates := aggregateLogKBScopeCandidates(hits)
	job.LogKBPreTriage = candidates
	if len(job.Issues) > 0 {
		diagnosis.Event(job, job.Issues[0].ID, "squad.logkb_pretriage", fmt.Sprintf("LogKB 预检索定界完成：命中 %d 条知识卡，定位 %d 个疑似组件", len(hits), len(candidates)))
	}
}

func (s *Server) handleSquadsMeta(w http.ResponseWriter, r *http.Request, parts []string, u *model.User) {
	if len(parts) == 3 && parts[2] == "preview-dispatch" {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			Title            string            `json:"title"`
			Description      string            `json:"description"`
			ArchiveID        string            `json:"archive_id"`
			ArchiveTags      []string          `json:"archive_tags"`
			DispatchMode     string            `json:"dispatch_mode"`
			StagePresetID    string            `json:"stage_preset_id"`
			RequireAgents    []string          `json:"require_agents"`
			ExcludeAgents    []string          `json:"exclude_agents"`
			TargetComponents []string          `json:"target_components"`
			SquadDraft       *model.AgentSquad `json:"squad_draft"`
		}
		if err := diagnosisDecode(w, r, &body); err != nil {
			diagnosisError(w, err)
			return
		}
		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			diagnosisError(w, err)
			return
		}
		var targetSquad *model.AgentSquad
		if body.SquadDraft != nil {
			if !u.HasPermission(model.PermDiagnosisManage) {
				http.Error(w, "缺少小队配置预览权限 (diagnosis:manage)", http.StatusForbidden)
				return
			}
			draftCopy := *body.SquadDraft
			if strings.TrimSpace(draftCopy.ID) == "" {
				draftCopy.ID = "draft"
			}
			if strings.TrimSpace(draftCopy.Name) == "" {
				draftCopy.Name = "草稿预览小队"
			}
			tmpCfg := cfg
			tmpCfg.Squads = []model.AgentSquad{draftCopy}
			if err := diagnosis.ValidateSquads(tmpCfg); err != nil {
				diagnosisJSON(w, http.StatusOK, map[string]interface{}{
					"ok":    false,
					"valid": false,
					"error": err.Error(),
				})
				return
			}
			targetSquad = &draftCopy
		} else {
			squadID := strings.TrimSpace(parts[1])
			for i := range cfg.Squads {
				if cfg.Squads[i].ID == squadID {
					if !diagnosis.CanUserUseSquad(u, cfg.Squads[i]) {
						http.Error(w, "无权使用所选小队", http.StatusForbidden)
						return
					}
					sqCopy := cfg.Squads[i]
					targetSquad = &sqCopy
					break
				}
			}
			if targetSquad == nil {
				http.Error(w, "小队不存在", http.StatusNotFound)
				return
			}
		}

		archiveTags := append([]string(nil), body.ArchiveTags...)
		if len(archiveTags) == 0 && strings.TrimSpace(body.ArchiveID) != "" {
			arcID := strings.TrimSpace(body.ArchiveID)
			if !s.canUserAccessArchive(u, arcID) {
				http.Error(w, "无归档访问权限", http.StatusForbidden)
				return
			}
			if arc, e := s.store.GetArchive(arcID); e == nil && arc != nil {
				archiveTags = append(archiveTags, arc.Tags...)
			}
		}

		var overrides *model.SquadDispatchOverrides
		if strings.TrimSpace(body.DispatchMode) != "" || strings.TrimSpace(body.StagePresetID) != "" || len(body.RequireAgents) > 0 || len(body.ExcludeAgents) > 0 || len(body.TargetComponents) > 0 {
			overrides = &model.SquadDispatchOverrides{
				DispatchMode:     strings.TrimSpace(body.DispatchMode),
				StagePresetID:    strings.TrimSpace(body.StagePresetID),
				RequireAgents:    body.RequireAgents,
				ExcludeAgents:    body.ExcludeAgents,
				TargetComponents: body.TargetComponents,
			}
			if err := diagnosis.ValidateSquadDispatchOverrides(targetSquad, overrides); err != nil {
				diagnosisJSON(w, http.StatusOK, map[string]interface{}{
					"ok":    false,
					"valid": false,
					"error": err.Error(),
				})
				return
			}
		}

		decision := diagnosis.EvaluateSquadRouting(body.Title, body.Description, archiveTags, targetSquad, cfg, overrides)
		var fastPath map[string]interface{}
		if decision.FastPathSolo {
			fastPath = map[string]interface{}{
				"enabled":   true,
				"agent_id":  decision.FastPathAgentID,
				"component": decision.FastPathComponent,
				"reason":    decision.FastPathReason,
			}
		}
		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"ok":        true,
			"valid":     true,
			"decision":  decision,
			"fast_path": fastPath,
		})
		return
	}
	http.NotFound(w, r)
}
