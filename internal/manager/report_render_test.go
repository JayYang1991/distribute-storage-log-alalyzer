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
