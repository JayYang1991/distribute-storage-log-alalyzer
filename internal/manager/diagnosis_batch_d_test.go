package manager

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func setupBatchDJob(t *testing.T) (*Server, *model.DiagnosisJob, string, string) {
	t.Helper()
	s, _ := diagnosisServer(t)

	// Save a rule and a glossary term
	rule := &model.Rule{
		ID:          "rule_io_001",
		Name:        "磁盘 I/O 硬件错误",
		StorageType: "Generic",
		Description: "Linux 内核报告 I/O error",
		Suggestion:  "使用 smartctl 检查坏道",
		Enabled:     true,
		CreatedAt:   time.Now(),
		UpdatedAt:   time.Now(),
	}
	_ = s.store.SaveRule(rule)

	glossary := []model.AIGlossaryTerm{
		{
			Term:          "SLOW_OP",
			FullName:      "慢请求超时",
			StorageType:   "ALL",
			Definition:    "请求执行耗时超过阈值",
			FailureImpact: "导致客户端超时",
		},
	}
	_ = s.store.SaveAIGlossary(glossary)

	// Create baseline archive
	baseDir := filepath.Join(s.cfg.DataDir, "baseline_logs")
	_ = os.MkdirAll(filepath.Join(baseDir, "storage"), 0700)
	_ = os.WriteFile(filepath.Join(baseDir, "storage", "app.conf"), []byte("max_threads = 4\n"), 0600)
	baselineArch := &model.LogArchive{
		ID:          "archive-baseline",
		UserID:      "admin",
		Username:    "admin",
		Filename:    "healthy_baseline.tar.gz",
		Status:      "ready",
		Category:    "Generic",
		FileCount:   10,
		ExtractPath: baseDir,
		UploadTime:  time.Now().Add(-48 * time.Hour),
		FinishTime:  time.Now().Add(-47 * time.Hour),
	}
	_ = s.store.SaveArchive(baselineArch)

	// Current archive files
	archive, err := s.store.GetArchive("archive")
	if err != nil {
		t.Fatal(err)
	}
	dir := archive.ExtractPath
	_ = os.MkdirAll(filepath.Join(dir, "storage"), 0700)
	_ = os.WriteFile(filepath.Join(dir, "storage", "app.conf"), []byte("max_threads = 16\n"), 0600)
	_ = os.WriteFile(filepath.Join(dir, "storage", "storage.log"), []byte("2026-10-22 10:00:00 [ERROR] disk timeout\n"), 0600)

	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "expert", Name: "Storage Specialist", Instructions: "analyze storage", Knowledge: "Storage operational runbook v1", Executor: "builtin"},
		},
		SREAgentID: "expert",
		Bindings: []model.DiagnosisBinding{
			{
				Component: "storage",
				AgentID:   "expert",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"storage/**"},
				},
			},
		},
	}

	j, err := diagnosis.NewJob("admin", "archive", "storage 磁盘超时", cfg)
	if err != nil {
		t.Fatal(err)
	}

	var storageIssueID string
	for _, issue := range j.Issues {
		if issue.Component == "storage" {
			storageIssueID = issue.ID
			break
		}
	}
	if storageIssueID == "" {
		t.Fatal("storage issue not found")
	}

	runID := "run-batch-d-storage"
	runtimeID := "builtin/0"
	now := time.Now().UTC()
	j.Runs = append(j.Runs, model.DiagnosisRun{
		ID:         runID,
		IssueID:    storageIssueID,
		RuntimeID:  runtimeID,
		Status:     "running",
		StartedAt:  now,
		LeaseUntil: now.Add(time.Hour),
		Deadline:   now.Add(time.Hour),
	})

	if err := s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}

	return s, j, runID, runtimeID
}

func TestBatchD_ManagerTools(t *testing.T) {
	s, j, runID, runtimeID := setupBatchDJob(t)
	ctx := context.Background()

	// 1. search_diagnostic_knowledge
	resKnow, err := s.diagnosisTool(ctx, j.ID, runID, runtimeID, diagnosis.ToolRequest{
		Name:      "search_diagnostic_knowledge",
		Query:     "I/O",
		Component: "storage",
	})
	if err != nil {
		t.Fatalf("search_diagnostic_knowledge failed: %v", err)
	}
	var knowOut struct {
		Total      int                             `json:"total"`
		Disclaimer string                          `json:"disclaimer"`
		Results    []model.DiagnosticKnowledgeItem `json:"results"`
	}
	if err := json.Unmarshal(resKnow, &knowOut); err != nil {
		t.Fatalf("unmarshal search_diagnostic_knowledge: %v", err)
	}
	if knowOut.Total == 0 || len(knowOut.Results) == 0 {
		t.Fatalf("expected knowledge items found, got 0")
	}
	if !strings.Contains(knowOut.Disclaimer, "不替代当前故障的真实日志证据") {
		t.Errorf("expected anti-hallucination disclaimer, got: %s", knowOut.Disclaimer)
	}

	// 2. discover_baselines
	resBase, err := s.diagnosisTool(ctx, j.ID, runID, runtimeID, diagnosis.ToolRequest{
		Name: "discover_baselines",
	})
	if err != nil {
		t.Fatalf("discover_baselines failed: %v", err)
	}
	var baseOut struct {
		Candidates   []model.BaselineDiscoveryItem `json:"candidates"`
		HealthNotice string                        `json:"health_notice"`
	}
	if err := json.Unmarshal(resBase, &baseOut); err != nil {
		t.Fatalf("unmarshal discover_baselines: %v", err)
	}
	if len(baseOut.Candidates) == 0 {
		t.Fatalf("expected baseline candidates, got 0")
	}
	if !strings.Contains(baseOut.HealthNotice, "不得默认选择最新归档为健康基线") {
		t.Errorf("expected health notice warning, got: %s", baseOut.HealthNotice)
	}

	// 3. compare_baseline: authorized vs unauthorized
	resComp, err := s.diagnosisTool(ctx, j.ID, runID, runtimeID, diagnosis.ToolRequest{
		Name:              "compare_baseline",
		BaselineArchiveID: "archive-baseline",
		File:              "storage/app.conf",
		BaselineFile:      "storage/app.conf",
	})
	if err != nil {
		t.Fatalf("compare_baseline failed: %v", err)
	}
	var compOut map[string]any
	if err := json.Unmarshal(resComp, &compOut); err != nil {
		t.Fatalf("unmarshal compare_baseline: %v", err)
	}
	if compOut["comparability_verified"] != true {
		t.Errorf("expected comparability_verified=true")
	}

	// Unauthorized compare: outside storage scope
	_, err = s.diagnosisTool(ctx, j.ID, runID, runtimeID, diagnosis.ToolRequest{
		Name:              "compare_baseline",
		BaselineArchiveID: "archive-baseline",
		File:              "private.log",
		BaselineFile:      "storage/app.conf",
	})
	if err == nil || !strings.Contains(err.Error(), "outside authorized scope") {
		t.Fatalf("expected outside authorized scope error, got: %v", err)
	}

	// 4. request_additional_evidence
	resAdd, err := s.diagnosisTool(ctx, j.ID, runID, runtimeID, diagnosis.ToolRequest{
		Name:                     "request_additional_evidence",
		MissingType:              "metric",
		TargetNode:               "storage-01",
		TargetIdentifier:         "iostat %util",
		TimeWindow:               "10:00 to 10:05",
		Reason:                   "Verify whether disk saturation preceded the write timeout",
		SuggestedReadOnlyCommand: "iostat -xz 1 10",
	})
	if err != nil {
		t.Fatalf("request_additional_evidence failed: %v", err)
	}
	var addOut struct {
		Status       string                          `json:"status"`
		Request      model.AdditionalEvidenceRequest `json:"request"`
		SafetyNotice string                          `json:"safety_notice"`
	}
	if err := json.Unmarshal(resAdd, &addOut); err != nil {
		t.Fatalf("unmarshal request_additional_evidence: %v", err)
	}
	if addOut.Status != "registered" || addOut.Request.Status != "pending" {
		t.Errorf("unexpected addOut: %+v", addOut)
	}
	if !strings.Contains(addOut.SafetyNotice, "仅生成结构化只读采集建议") {
		t.Errorf("expected read-only safety notice, got: %s", addOut.SafetyNotice)
	}

	// Verify request was persisted on job in store
	savedJob, err := s.store.GetDiagnosis(j.ID)
	if err != nil || len(savedJob.AdditionalEvidenceRequests) != 1 {
		t.Fatalf("expected 1 persisted additional evidence request, got %d (err: %v)", len(savedJob.AdditionalEvidenceRequests), err)
	}
}

func TestBatchD_CustomEvidenceBudgetEnforcement(t *testing.T) {
	s, j, runID, runtimeID := setupBatchDJob(t)
	ctx := context.Background()

	// Update job config to custom MaxEvidencePerJob = 55
	err := s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		job.Config.MaxEvidencePerJob = 55
		// Pre-populate with 55 dummy evidences
		job.Evidence = make([]model.DiagnosisEvidence, 55)
		for idx := 0; idx < 55; idx++ {
			job.Evidence[idx] = model.DiagnosisEvidence{
				ID:       "dummy-ev-" + string(rune('a'+idx%26)),
				File:     "storage/app.conf",
				Verified: true,
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("failed to update diagnosis evidence: %v", err)
	}

	// Attempt to read_log_context which extracts fresh evidence lines into job
	_, err = s.diagnosisTool(ctx, j.ID, runID, runtimeID, diagnosis.ToolRequest{
		Name:      "read_log_context",
		File:      "storage/storage.log",
		StartLine: 1,
		LineCount: 1,
	})
	if err == nil || !strings.Contains(err.Error(), "diagnosis evidence budget exhausted") {
		t.Fatalf("expected evidence budget exhausted error, got: %v", err)
	}

	// 2. Expand MaxEvidencePerJob to 100 -> now the call succeeds
	err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		job.Config.MaxEvidencePerJob = 100
		return nil
	})
	if err != nil {
		t.Fatalf("failed to update job config: %v", err)
	}

	res, err := s.diagnosisTool(ctx, j.ID, runID, runtimeID, diagnosis.ToolRequest{
		Name:      "read_log_context",
		File:      "storage/storage.log",
		StartLine: 1,
		LineCount: 1,
	})
	if err != nil {
		t.Fatalf("expected success after expanding evidence budget, got: %v", err)
	}
	if len(res) == 0 {
		t.Fatalf("expected non-empty tool response")
	}
}
