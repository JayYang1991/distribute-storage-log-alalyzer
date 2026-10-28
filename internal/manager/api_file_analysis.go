package manager

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"fmt"
	"net/http"
	"time"
)

// Full file analysis is a deterministic task, independent of model availability.
// Persist and claim before responding so the scheduler cannot steal this task.
func (s *Server) handleFileAnalysis(w http.ResponseWriter, r *http.Request, u *model.User) {
	if r.Method != "POST" {
		w.WriteHeader(405)
		return
	}
	var body struct {
		ArchiveID string `json:"archive_id"`
		File      string `json:"file"`
		Start     string `json:"start_time"`
		End       string `json:"end_time"`
	}
	if e := diagnosisDecode(w, r, &body); e != nil {
		diagnosisError(w, e)
		return
	}
	if body.File == "" || !s.canUserAccessArchive(u, body.ArchiveID) {
		http.Error(w, "archive/file access denied", 403)
		return
	}
	archive, e := s.store.GetArchive(body.ArchiveID)
	if e != nil || archive.Status != "ready" {
		http.Error(w, "archive not ready", 400)
		return
	}
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "file-analysis", Executor: "builtin", Instructions: "deterministic complete file analysis"}}, Bindings: []model.DiagnosisBinding{{Component: "file-analysis", AgentID: "file-analysis", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{body.File}}}}, SREAgentID: "file-analysis", AgentTimeoutSec: 7200, JobTimeoutHours: 12}
	j, e := diagnosis.NewJob(u.Username, body.ArchiveID, "单文件完整扫描："+body.File, cfg)
	if e != nil {
		diagnosisError(w, e)
		return
	}
	j.Kind = "file_analysis"
	j.WindowStart, j.WindowEnd = body.Start, body.End
	run, e := diagnosis.Claim(j, "builtin/file-analysis", time.Now().UTC())
	if e != nil || run == nil {
		http.Error(w, "cannot claim complete scan", 500)
		return
	}
	run.LeaseUntil = run.Deadline
	if e = s.store.CreateDiagnosis(j); e != nil {
		diagnosisError(w, e)
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		defer cancel()
		done := make(chan struct{})
		defer close(done)
		go func() {
			ticker := time.NewTicker(time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-done:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					current, e := s.store.GetDiagnosis(j.ID)
					_, ownerErr := s.diagnosisOwner(j)
					if e != nil || ownerErr != nil || current.Issues[0].Status != "in_progress" {
						cancel()
						return
					}
				}
			}
		}()
		issue := diagnosis.Issue(j, run.IssueID)
		_, scanErr := s.runFullLogTool(ctx, j, *issue, run.ID, "builtin/file-analysis", diagnosis.ToolRequest{Name: "run_log_analysis", File: body.File, StartTime: body.Start, EndTime: body.End})
		_ = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
			if job.Issues[0].Status != "in_progress" {
				return nil
			}
			status, runStatus := "done", "succeeded"
			summary := "完整扫描完成；统计与覆盖记录见数据过程。此操作未作根因诊断。"
			if scanErr != nil {
				status, runStatus = "failed", "failed"
				summary = scanErr.Error()
			}
			for i := range job.Issues {
				job.Issues[i].Status = status
				job.Issues[i].Result = &model.DiagnosisFinding{Summary: summary, Verdict: "insufficient", Unknowns: []string{"仅执行确定性扫描，尚未分析因果关系"}}
			}
			for i := range job.Runs {
				job.Runs[i].Status = runStatus
				job.Runs[i].CleanupStatus = "cleaned"
			}
			diagnosis.Event(job, run.IssueID, "file.analysis.completed", summary)
			return nil
		})
	}()
	diagnosisJSON(w, 201, map[string]string{"job_id": j.ID, "status": "running", "scope": fmt.Sprintf("%s:%s", body.ArchiveID, body.File)})
}
