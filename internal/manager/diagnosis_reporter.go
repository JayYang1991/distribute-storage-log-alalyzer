package manager

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

const reporterStageTimeout = 10 * time.Minute

func (s *Server) maybeStartReporterAsync(job *model.DiagnosisJob) {
	if job == nil || s.store == nil || len(job.Issues) == 0 || job.Issues[0].Status != "done" {
		return
	}
	policy := job.Config.ResolvedReportDelivery
	if policy == nil || !policy.Enabled || strings.TrimSpace(policy.ReporterAgentID) == "" {
		return
	}
	var spawnedIssueID string
	err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		if iss, ok := diagnosis.SpawnReporterIssue(j, time.Now().UTC()); ok && iss != nil {
			spawnedIssueID = iss.ID
		}
		return nil
	})
	if err != nil || spawnedIssueID == "" {
		return
	}
	jobID := job.ID
	issueID := spawnedIssueID
	model.SafeGo("reporter_stage_"+jobID, func() {
		ctx, cancel := context.WithTimeout(context.Background(), reporterStageTimeout)
		defer cancel()
		s.executeReporterIssue(ctx, jobID, issueID)
	})
}

func (s *Server) executeReporterIssue(ctx context.Context, jobID, issueID string) {
	job, err := s.store.GetDiagnosis(jobID)
	if err != nil || job == nil {
		return
	}
	issue := diagnosis.Issue(job, issueID)
	if issue == nil || !diagnosis.IsReporterIssue(issue) {
		return
	}
	policy := job.Config.ResolvedReportDelivery
	if policy == nil || !policy.Enabled {
		return
	}
	agent := diagnosis.Agent(job, issue.AgentID)
	if agent.ID == "" {
		_ = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
			diagnosis.FailReporterIssue(j, issueID, fmt.Sprintf("reporter agent %q not found", issue.AgentID), time.Now().UTC())
			return nil
		})
		return
	}

	startTime := time.Now().UTC()
	runID := diagnosis.ID("run-")
	_ = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
		iss := diagnosis.Issue(j, issueID)
		if iss == nil {
			return nil
		}
		iss.Status = "in_progress"
		iss.StartedAt = startTime
		j.Runs = append(j.Runs, model.DiagnosisRun{
			ID:        runID,
			IssueID:   issueID,
			RuntimeID: "reporter-manager",
			Status:    "running",
			StartedAt: startTime,
			Deadline:  startTime.Add(reporterStageTimeout),
		})
		return nil
	})

	var mediaItems []model.ChatMediaItem
	if job.ArchiveID != "" {
		if arc, aErr := s.store.GetArchive(job.ArchiveID); aErr == nil && arc != nil {
			if m, mErr := s.loadArchiveChatMediaManifest(ctx, arc); mErr == nil && m != nil {
				mediaItems = m.Items
			}
		}
	}

	prompt := diagnosis.BuildReporterPrompt(job, issue, mediaItems, policy)
	systemPrompt := diagnosis.ReporterSystemPrompt

	var skeletonMD string
	var usage model.DiagnosisUsage
	var llmErr error
	if s.reporterCompleter != nil {
		skeletonMD, usage, llmErr = s.reporterCompleter(ctx, job.Owner, &agent, systemPrompt, prompt)
	} else if s.aiSvc != nil {
		selector := ai.ModelSelector{
			ModelGroup: agent.ModelGroup,
			ModelIDs:   append([]string(nil), agent.ModelIDs...),
		}
		var u ai.TokenUsage
		skeletonMD, _, u, llmErr = s.aiSvc.CompleteDiagnosisStreamWithSelector(ctx, job.Owner, selector, systemPrompt, prompt, nil)
		usage = model.DiagnosisUsage{
			PromptTokens:     u.PromptTokens,
			CompletionTokens: u.CompletionTokens,
			TotalTokens:      u.TotalTokens,
		}
	} else {
		llmErr = errors.New("no AI service configured for reporter stage")
	}

	if llmErr != nil || strings.TrimSpace(skeletonMD) == "" {
		reason := "reporter returned empty output"
		if llmErr != nil {
			reason = llmErr.Error()
		}
		log.Printf("[Reporter] job=%s issue=%s degraded to original report: %s", jobID, issueID, reason)
		_ = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
			now := time.Now().UTC()
			for idx := range j.Runs {
				if j.Runs[idx].ID == runID {
					j.Runs[idx].Status = "failed"
					j.Runs[idx].Output = reason
					j.Runs[idx].CompletedAt = now
					j.Runs[idx].Usage = usage
					break
				}
			}
			diagnosis.FailReporterIssue(j, issueID, reason, now)
			return nil
		})
		return
	}

	freshJob, gErr := s.store.GetDiagnosis(jobID)
	if gErr != nil || freshJob == nil {
		return
	}
	created, warnings, refImageIDs, hErr := s.hydrateAndPersistJobReports(ctx, freshJob, issueID, skeletonMD, policy)
	if hErr != nil {
		log.Printf("[Reporter] job=%s issue=%s hydration failed: %v", jobID, issueID, hErr)
		_ = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
			now := time.Now().UTC()
			for idx := range j.Runs {
				if j.Runs[idx].ID == runID {
					j.Runs[idx].Status = "failed"
					j.Runs[idx].Output = hErr.Error()
					j.Runs[idx].CompletedAt = now
					j.Runs[idx].Usage = usage
					break
				}
			}
			diagnosis.FailReporterIssue(j, issueID, hErr.Error(), now)
			return nil
		})
		return
	}

	_ = s.store.UpdateDiagnosis(jobID, func(j *model.DiagnosisJob) error {
		now := time.Now().UTC()
		for idx := range j.Runs {
			if j.Runs[idx].ID == runID {
				j.Runs[idx].Status = "done"
				j.Runs[idx].CompletedAt = now
				j.Runs[idx].Usage = usage
				break
			}
		}
		diagnosis.CompleteReporterIssue(j, issueID, skeletonMD, warnings, len(created), now)
		return nil
	})

	if updatedJob, e := s.store.GetDiagnosis(jobID); e == nil && updatedJob != nil {
		s.notifyChatReportReady(updatedJob, created, warnings, refImageIDs)
	}
}

// notifyChatReportReady emits a follow-up IM notification when hydrated report artifacts
// are ready. Full IM file-attachment flagging is completed in Batch 8.
func (s *Server) notifyChatReportReady(job *model.DiagnosisJob, artifacts []model.AnalysisArtifact, warnings []string, refImageIDs []string) {
	if job == nil || len(artifacts) == 0 || s.store == nil {
		return
	}
	if strings.TrimSpace(job.ExternalChannel) == "" || strings.TrimSpace(job.ExternalGroupID) == "" {
		return
	}
	_ = warnings
	_ = refImageIDs
}

func (s *Server) handleDiagnosisReportRender(w http.ResponseWriter, r *http.Request, j *model.DiagnosisJob, u *model.User) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if j == nil || len(j.Issues) == 0 {
		http.Error(w, "任务不存在", http.StatusNotFound)
		return
	}
	var body struct {
		Format        string `json:"format,omitempty"`
		RerunReporter bool   `json:"rerun_reporter,omitempty"`
	}
	if r.Body != nil {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	if qf := strings.TrimSpace(r.URL.Query().Get("format")); qf != "" && body.Format == "" {
		body.Format = qf
	}
	if strings.EqualFold(r.URL.Query().Get("rerun_reporter"), "true") {
		body.RerunReporter = true
	}

	if body.RerunReporter {
		if !canManageSquadTask(u, j) {
			http.Error(w, "仅管理员和任务创建者可以重新运行报告员", http.StatusForbidden)
			return
		}
		if j.Issues[0].Status != "done" {
			http.Error(w, "仅诊断完成的任务支持生成专职报告", http.StatusBadRequest)
			return
		}
		policy := j.Config.ResolvedReportDelivery
		if policy == nil || !policy.Enabled {
			http.Error(w, "该任务未启用专职报告员", http.StatusBadRequest)
			return
		}
		var repIssueID string
		for idx := range j.Issues {
			if j.Issues[idx].Kind == model.IssueKindReporter {
				repIssueID = j.Issues[idx].ID
				break
			}
		}
		if repIssueID == "" {
			_ = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
				if iss, ok := diagnosis.SpawnReporterIssue(job, time.Now().UTC()); ok && iss != nil {
					repIssueID = iss.ID
				}
				return nil
			})
		}
		if repIssueID != "" {
			ctx, cancel := context.WithTimeout(r.Context(), reporterStageTimeout)
			defer cancel()
			s.executeReporterIssue(ctx, j.ID, repIssueID)
			fresh, _ := s.store.GetDiagnosis(j.ID)
			diagnosisJSON(w, http.StatusOK, map[string]interface{}{
				"ok":        true,
				"job_id":    j.ID,
				"artifacts": fresh.Artifacts,
			})
			return
		}
	}

	// Deterministic re-render from existing reporter skeleton (if any), falling back to root report.
	skeleton := ""
	repIssueID := j.Issues[0].ID
	for idx := range j.Issues {
		if j.Issues[idx].Kind == model.IssueKindReporter && j.Issues[idx].Result != nil && strings.TrimSpace(j.Issues[idx].Result.Report) != "" {
			skeleton = j.Issues[idx].Result.Report
			repIssueID = j.Issues[idx].ID
			break
		}
	}
	if skeleton == "" && j.Issues[0].Result != nil {
		skeleton = strings.TrimSpace(j.Issues[0].Result.Report)
		if skeleton == "" {
			skeleton = strings.TrimSpace(j.Issues[0].Result.Summary)
		}
	}
	if skeleton == "" {
		http.Error(w, "任务尚无可用于渲染的报告内容", http.StatusBadRequest)
		return
	}

	policy := j.Config.ResolvedReportDelivery.Clone()
	if policy == nil {
		policy = &model.ReportDeliveryPolicy{}
	}
	if f := strings.ToLower(strings.TrimSpace(body.Format)); f != "" {
		switch f {
		case "docx", "md", "html":
			policy.Formats = []string{f}
		default:
			http.Error(w, "不支持的报告格式，仅支持 docx / md / html", http.StatusBadRequest)
			return
		}
	}
	created, warnings, _, err := s.hydrateAndPersistJobReports(r.Context(), j, repIssueID, skeleton, policy)
	if err != nil {
		http.Error(w, "报告渲染失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	diagnosisJSON(w, http.StatusOK, map[string]interface{}{
		"ok":        true,
		"job_id":    j.ID,
		"artifacts": created,
		"warnings":  warnings,
	})
}
