package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestReporterExecution_HydrateFallbackAndRenderAPI(t *testing.T) {
	srv, _, _ := newGroupArchiveTestServer(t, "rep-secret")
	extractDir := filepath.Join(srv.cfg.DataDir, "users", "alice", "extracted", "arc-rep-1")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SaveArchive(&model.LogArchive{
		ID:            "arc-rep-1",
		Username:      "alice",
		Filename:      "rep.tar.gz",
		ExtractPath:   extractDir,
		StorageNodeID: "manager_primary",
		Status:        "ready",
	}); err != nil {
		t.Fatal(err)
	}

	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "ag-lead", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			{ID: "ag-rep", Name: "Reporter", Instructions: "write report", Executor: "builtin"},
		},
		ReportPolicy: &model.ReportOutputPolicy{
			SoloDelivery: &model.ReportDeliveryPolicy{
				Enabled:         true,
				ReporterAgentID: "ag-rep",
				Formats:         []string{"docx", "md", "html"},
			},
		},
	}

	job, err := diagnosis.NewSoloJob("alice", "Disk stall", "disk stall test", "ag-lead", "arc-rep-1", cfg)
	if err != nil {
		t.Fatal(err)
	}
	job.Issues[0].Status = "done"
	job.Issues[0].Result = &model.DiagnosisFinding{Summary: "disk stall", Report: "## 原报告\n原始结论"}
	job.Evidence = []model.DiagnosisEvidence{
		{ID: "ev-1", File: "osd.log", LineStart: 10, LineEnd: 10, SHA256: "deadbeef12345678", Content: "ERROR disk timeout", Verified: true},
	}
	if err := srv.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}

	// 1. Successful reporter execution hydrates docx/md/html artifacts.
	srv.reporterCompleter = func(ctx context.Context, username string, agent *model.DiagnosisAgent, system, prompt string) (string, model.DiagnosisUsage, error) {
		return "# 正式报告\n\n{{evidence:ev-1}}\n", model.DiagnosisUsage{TotalTokens: 42}, nil
	}
	var repIssueID string
	_ = srv.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		if iss, ok := diagnosis.SpawnReporterIssue(j, time.Now().UTC()); ok && iss != nil {
			repIssueID = iss.ID
		}
		return nil
	})
	srv.executeReporterIssue(context.Background(), job.ID, repIssueID)

	after, err := srv.store.GetDiagnosis(job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Issues[0].Status != "done" || diagnosis.Issue(after, repIssueID).Status != "done" {
		t.Fatalf("expected both root and reporter done, root=%s rep=%s", after.Issues[0].Status, diagnosis.Issue(after, repIssueID).Status)
	}
	if len(after.Artifacts) != 3 {
		t.Fatalf("expected 3 hydrated report artifacts (docx/md/html), got %d: %+v", len(after.Artifacts), after.Artifacts)
	}

	// 2. Re-render API works for single format without re-running reporter.
	u, _ := srv.store.GetUserByUsername("alice")
	body, _ := json.Marshal(map[string]interface{}{"format": "html"})
	req := httptest.NewRequest(http.MethodPost, "/api/diagnosis/"+job.ID+"/report/render", bytes.NewReader(body))
	rec := httptest.NewRecorder()
	srv.handleDiagnosisReportRender(rec, req, after, u)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 from report render API, got %d: %s", rec.Code, rec.Body.String())
	}

	// 3. Failing reporter degrades gracefully, keeping root job done & original report intact.
	srv.reporterCompleter = func(ctx context.Context, username string, agent *model.DiagnosisAgent, system, prompt string) (string, model.DiagnosisUsage, error) {
		return "", model.DiagnosisUsage{}, errors.New("upstream LLM timeout")
	}
	job2, _ := diagnosis.NewSoloJob("alice", "Fail test", "desc", "ag-lead", "arc-rep-1", cfg)
	job2.Issues[0].Status = "done"
	job2.Issues[0].Result = &model.DiagnosisFinding{Summary: "orig summary", Report: "orig report"}
	if err := srv.store.CreateDiagnosis(job2); err != nil {
		t.Fatal(err)
	}
	var repIssue2 string
	_ = srv.store.UpdateDiagnosis(job2.ID, func(j *model.DiagnosisJob) error {
		if iss, ok := diagnosis.SpawnReporterIssue(j, time.Now().UTC()); ok && iss != nil {
			repIssue2 = iss.ID
		}
		return nil
	})
	srv.executeReporterIssue(context.Background(), job2.ID, repIssue2)

	after2, _ := srv.store.GetDiagnosis(job2.ID)
	if after2.Issues[0].Status != "done" || after2.Issues[0].Result.Report != "orig report" {
		t.Fatalf("expected root job intact as done after reporter failure")
	}
	if diagnosis.Issue(after2, repIssue2).Status != "failed" {
		t.Fatalf("expected reporter issue status=failed")
	}
}

func TestReporterRerun_HistoricalDoneJobFallbackAndNoRediagnosis(t *testing.T) {
	srv, _, _ := newGroupArchiveTestServer(t, "hist-secret")
	extractDir := filepath.Join(srv.cfg.DataDir, "users", "alice", "extracted", "arc-hist-1")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SaveArchive(&model.LogArchive{
		ID:            "arc-hist-1",
		Username:      "alice",
		Filename:      "hist.tar.gz",
		ExtractPath:   extractDir,
		StorageNodeID: "manager_primary",
		Status:        "ready",
	}); err != nil {
		t.Fatal(err)
	}

	// Global config defines the reporter agent & squad delivery policy AFTER the historical job ran.
	latestCfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "ag-lead", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			{ID: "ag-rep", Name: "Report Specialist", Instructions: "write concise report", Executor: "builtin"},
		},
		Squads: []model.AgentSquad{
			{
				ID:                 "sq-hist",
				Name:               "Storage Squad",
				LeaderAgentID:      "ag-lead",
				ReportDeliveryMode: "custom",
				ReportDelivery: &model.ReportDeliveryPolicy{
					Enabled:         true,
					ReporterAgentID: "ag-rep",
					Formats:         []string{"docx", "md"},
				},
			},
		},
	}
	existingCfg, err := srv.store.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	latestCfg.Revision = existingCfg.Revision
	if err := srv.store.SaveDiagnosisConfig(latestCfg); err != nil {
		t.Fatal(err)
	}

	// Historical done squad job: NO ResolvedReportDelivery and NO reporter agent in snapshot.
	job := &model.DiagnosisJob{
		ID:        "task-hist-1",
		Owner:     "alice",
		Kind:      "squad",
		ArchiveID: "arc-hist-1",
		Symptom:   "Historical OSD stall",
		Squad: &model.AgentSquad{
			ID:            "sq-hist",
			Name:          "Storage Squad",
			LeaderAgentID: "ag-lead",
		},
		Config: model.DiagnosisConfig{
			Agents: []model.DiagnosisAgent{
				{ID: "ag-lead", Name: "Leader", Instructions: "lead", Executor: "builtin"},
			},
		},
		Issues: []model.DiagnosisIssue{
			{
				ID:     "i-root",
				Kind:   "squad_leader",
				Status: "done",
				Result: &model.DiagnosisFinding{Summary: "orig summary", Report: "## 原诊断结论\n磁盘延迟飙升"},
			},
		},
		Evidence: []model.DiagnosisEvidence{
			{ID: "ev-h1", File: "osd.log", LineStart: 12, LineEnd: 12, SHA256: "12345678abcdef00", Content: "ERROR slow request", Verified: true},
		},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if err := srv.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}

	srv.reporterCompleter = func(ctx context.Context, username string, agent *model.DiagnosisAgent, system, prompt string) (string, model.DiagnosisUsage, error) {
		return "# 历史任务正式报告\n\n{{evidence:ev-h1}}\n", model.DiagnosisUsage{TotalTokens: 21}, nil
	}

	// 1. Unauthorized non-owner non-admin receives 403.
	bob := &model.User{Username: "bob", Role: model.RoleUser, Status: "active"}
	body, _ := json.Marshal(map[string]interface{}{"rerun_reporter": true, "format": "docx"})
	reqForbid := httptest.NewRequest(http.MethodPost, "/api/diagnosis/"+job.ID+"/report/render", bytes.NewReader(body))
	recForbid := httptest.NewRecorder()
	srv.handleDiagnosisReportRender(recForbid, reqForbid, job, bob)
	if recForbid.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for unauthorized user, got %d: %s", recForbid.Code, recForbid.Body.String())
	}

	// 2. Owner reruns reporter -> falls back to latest squad config, creates 1 docx, never re-diagnoses.
	alice, _ := srv.store.GetUserByUsername("alice")
	reqOK := httptest.NewRequest(http.MethodPost, "/api/diagnosis/"+job.ID+"/report/render", bytes.NewReader(body))
	recOK := httptest.NewRecorder()
	srv.handleDiagnosisReportRender(recOK, reqOK, job, alice)
	if recOK.Code != http.StatusOK {
		t.Fatalf("expected 200 from rerun_reporter, got %d: %s", recOK.Code, recOK.Body.String())
	}
	var respPayload map[string]interface{}
	if err := json.Unmarshal(recOK.Body.Bytes(), &respPayload); err != nil {
		t.Fatalf("invalid json response: %v", err)
	}
	if respPayload["reporter_agent_id"] != "ag-rep" || respPayload["reporter_agent_name"] != "Report Specialist" {
		t.Fatalf("unexpected reporter metadata: %+v", respPayload)
	}
	fresh, _ := srv.store.GetDiagnosis(job.ID)
	if fresh.Issues[0].Status != "done" || fresh.Issues[0].Result.Report != "## 原诊断结论\n磁盘延迟飙升" {
		t.Fatalf("root diagnosis mutated during report regeneration: %+v", fresh.Issues[0])
	}
	reporterCount := 0
	for _, iss := range fresh.Issues {
		if iss.Kind == model.IssueKindReporter {
			reporterCount++
			if iss.Status != "done" {
				t.Fatalf("expected reporter issue done, got %s", iss.Status)
			}
		} else if iss.ID != "i-root" {
			t.Fatalf("unexpected non-reporter issue spawned: %+v", iss)
		}
	}
	if reporterCount != 1 {
		t.Fatalf("expected exactly 1 reporter issue, got %d", reporterCount)
	}
	if len(fresh.Artifacts) != 1 || filepath.Ext(fresh.Artifacts[0].Filename) != ".docx" {
		t.Fatalf("expected 1 docx artifact, got %+v", fresh.Artifacts)
	}

	// 3. Non-done job is rejected with 400.
	nonDone := *job
	nonDone.ID = "task-hist-running"
	nonDone.Issues = []model.DiagnosisIssue{{ID: "i-run", Kind: "squad_leader", Status: "in_progress"}}
	if err := srv.store.CreateDiagnosis(&nonDone); err != nil {
		t.Fatal(err)
	}
	reqND := httptest.NewRequest(http.MethodPost, "/api/diagnosis/"+nonDone.ID+"/report/render", bytes.NewReader(body))
	recND := httptest.NewRecorder()
	srv.handleDiagnosisReportRender(recND, reqND, &nonDone, alice)
	if recND.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-done job, got %d: %s", recND.Code, recND.Body.String())
	}

	// 4. LLM failure returns 502 while keeping root job done & original report intact.
	srv.reporterCompleter = func(ctx context.Context, username string, agent *model.DiagnosisAgent, system, prompt string) (string, model.DiagnosisUsage, error) {
		return "", model.DiagnosisUsage{}, errors.New("model unavailable")
	}
	reqFail := httptest.NewRequest(http.MethodPost, "/api/diagnosis/"+job.ID+"/report/render", bytes.NewReader(body))
	recFail := httptest.NewRecorder()
	srv.handleDiagnosisReportRender(recFail, reqFail, fresh, alice)
	if recFail.Code != http.StatusBadGateway {
		t.Fatalf("expected 502 on reporter LLM failure, got %d: %s", recFail.Code, recFail.Body.String())
	}
	afterFail, _ := srv.store.GetDiagnosis(job.ID)
	if afterFail.Issues[0].Status != "done" || afterFail.Issues[0].Result.Report != "## 原诊断结论\n磁盘延迟飙升" {
		t.Fatalf("root job altered after failed rerun")
	}
}

func TestMCPRegenerateTaskReport(t *testing.T) {
	srv, _, _ := newGroupArchiveTestServer(t, "mcp-rep-secret")
	extractDir := filepath.Join(srv.cfg.DataDir, "users", "alice", "extracted", "arc-mcp-rep")
	_ = os.MkdirAll(extractDir, 0755)
	_ = srv.store.SaveArchive(&model.LogArchive{
		ID:            "arc-mcp-rep",
		Username:      "alice",
		Filename:      "mcp-rep.tar.gz",
		ExtractPath:   extractDir,
		StorageNodeID: "manager_primary",
		Status:        "ready",
	})
	existingCfg, err := srv.store.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SaveDiagnosisConfig(model.DiagnosisConfig{
		Revision: existingCfg.Revision,
		Agents: []model.DiagnosisAgent{
			{ID: "ag-lead", Name: "Lead", Executor: "builtin"},
			{ID: "ag-rep", Name: "Reporter", Executor: "builtin"},
		},
		ReportPolicy: &model.ReportOutputPolicy{
			SoloDelivery: &model.ReportDeliveryPolicy{
				Enabled:         true,
				ReporterAgentID: "ag-rep",
				Formats:         []string{"md"},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}
	job := &model.DiagnosisJob{
		ID:        "task-mcp-rep-1",
		Owner:     "alice",
		Kind:      "solo",
		ArchiveID: "arc-mcp-rep",
		Symptom:   "MCP report test",
		Issues: []model.DiagnosisIssue{{
			ID:     "i-solo",
			Status: "done",
			Result: &model.DiagnosisFinding{Summary: "ok", Report: "## 原报告\n内容"},
		}},
		CreatedAt: time.Now().UTC(),
		UpdatedAt: time.Now().UTC(),
	}
	if err := srv.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}
	srv.reporterCompleter = func(ctx context.Context, username string, agent *model.DiagnosisAgent, system, prompt string) (string, model.DiagnosisUsage, error) {
		return "# MCP 报告\n\n完成。", model.DiagnosisUsage{TotalTokens: 10}, nil
	}
	alice, _ := srv.store.GetUserByUsername("alice")
	res, err := srv.executeMCPTool(context.Background(), alice, "regenerate_task_report", map[string]interface{}{
		"job_id": job.ID,
		"format": "md",
	})
	if err != nil {
		t.Fatalf("executeMCPTool regenerate_task_report failed: %v", err)
	}
	m, ok := res.(map[string]interface{})
	if !ok || m["ok"] != true || m["reporter_agent_id"] != "ag-rep" {
		t.Fatalf("unexpected MCP result: %+v", res)
	}
	fresh, _ := srv.store.GetDiagnosis(job.ID)
	if fresh.Issues[0].Status != "done" || fresh.Issues[0].Result.Report != "## 原报告\n内容" {
		t.Fatalf("expected root diagnosis untouched after MCP regenerate_task_report")
	}
	if len(fresh.Artifacts) != 1 || filepath.Ext(fresh.Artifacts[0].Filename) != ".md" {
		t.Fatalf("expected 1 md artifact, got %+v", fresh.Artifacts)
	}
}
