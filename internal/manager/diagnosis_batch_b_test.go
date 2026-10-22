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

func setupBatchBJob(t *testing.T) (*Server, *model.DiagnosisJob, string, string) {
	t.Helper()
	s, _ := diagnosisServer(t)

	archive, err := s.store.GetArchive("archive")
	if err != nil {
		t.Fatal(err)
	}
	dir := archive.ExtractPath

	files := map[string]string{
		"storage/osd.1.log": "2026-10-22 10:00:00 [ERROR] disk timeout on sdb dev=osd.1\n2026-10-22 10:01:00 [INFO] retry op seq=100\n",
		"network/nic.log":   "2026-10-22 10:05:00 [WARN] packet drop eth0 dev=nic-1\n",
		"secret/admin.key":  "secret key data\n",
	}
	for rel, content := range files {
		full := filepath.Join(dir, rel)
		_ = os.MkdirAll(filepath.Dir(full), 0700)
		_ = os.WriteFile(full, []byte(content), 0600)
	}

	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "expert", Name: "Storage Specialist", Instructions: "analyze storage", Executor: "builtin"},
			{ID: "net-agent", Name: "Network Specialist", Instructions: "analyze network", Executor: "builtin"},
			{ID: "sre-agent", Name: "SRE Lead", Instructions: "synthesis", Executor: "builtin"},
		},
		SREAgentID: "sre-agent",
		Bindings: []model.DiagnosisBinding{
			{
				Component: "storage",
				AgentID:   "expert",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"storage/**"},
				},
			},
			{
				Component: "network",
				AgentID:   "net-agent",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"network/**"},
				},
			},
		},
	}

	j, err := diagnosis.NewJob("admin", "archive", "storage 写入持久化异常，磁盘写入超时", cfg)
	if err != nil {
		t.Fatal(err)
	}

	// Find the storage issue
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

	runID := "run-batch-b-storage"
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

func TestBatchB_FindEvidenceAndScopeIsolation(t *testing.T) {
	s, j, runID, runtime := setupBatchBJob(t)

	// Seed evidence
	err := s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		job.Evidence = []model.DiagnosisEvidence{
			{
				ID:        "ev-osd-1",
				IssueID:   "issue-storage",
				File:      "storage/osd.1.log",
				LineStart: 1,
				LineEnd:   2,
				Content:   "disk timeout on sdb dev=osd.1 entity=osd.1",
				SHA256:    "hash1",
			},
			{
				ID:        "ev-nic-1",
				IssueID:   "issue-network",
				File:      "network/nic.log",
				LineStart: 1,
				LineEnd:   1,
				Content:   "packet drop eth0 dev=nic-1 entity=nic-1",
				SHA256:    "hash2",
			},
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()

	// 1. Find evidence without filter: storage agent sees only storage/osd.1.log evidence, NOT network/nic.log
	resRaw, err := s.diagnosisTool(ctx, j.ID, runID, runtime, diagnosis.ToolRequest{
		Name: "find_evidence",
	})
	if err != nil {
		t.Fatalf("find_evidence failed: %v", err)
	}
	var res map[string]any
	if err := json.Unmarshal(resRaw, &res); err != nil {
		t.Fatal(err)
	}
	total := int(res["total"].(float64))
	if total != 1 {
		t.Fatalf("expected 1 authorized evidence item, got %d", total)
	}
	evList := res["evidence"].([]any)
	firstEv := evList[0].(map[string]any)
	if firstEv["id"] != "ev-osd-1" {
		t.Fatalf("expected ev-osd-1, got %v", firstEv["id"])
	}

	// 2. Query filter on content
	resQueryRaw, err := s.diagnosisTool(ctx, j.ID, runID, runtime, diagnosis.ToolRequest{
		Name:  "find_evidence",
		Query: "timeout",
	})
	if err != nil {
		t.Fatal(err)
	}
	var resQuery map[string]any
	_ = json.Unmarshal(resQueryRaw, &resQuery)
	if int(resQuery["total"].(float64)) != 1 {
		t.Fatalf("expected query 'timeout' to match 1 item, got %v", resQuery["total"])
	}

	// 3. Entity filter
	resEntityRaw, err := s.diagnosisTool(ctx, j.ID, runID, runtime, diagnosis.ToolRequest{
		Name:   "find_evidence",
		Entity: "osd.1",
	})
	if err != nil {
		t.Fatal(err)
	}
	var resEntity map[string]any
	_ = json.Unmarshal(resEntityRaw, &resEntity)
	if int(resEntity["total"].(float64)) != 1 {
		t.Fatalf("expected entity 'osd.1' to match 1 item, got %v", resEntity["total"])
	}

	// 4. Searching for out-of-scope entity "nic-1" returns 0 matches
	resNicRaw, err := s.diagnosisTool(ctx, j.ID, runID, runtime, diagnosis.ToolRequest{
		Name:   "find_evidence",
		Entity: "nic-1",
	})
	if err != nil {
		t.Fatal(err)
	}
	var resNic map[string]any
	_ = json.Unmarshal(resNicRaw, &resNic)
	if int(resNic["total"].(float64)) != 0 {
		t.Fatalf("expected 0 items for out-of-scope entity 'nic-1', got %v", resNic["total"])
	}
}

func TestBatchB_GetAnalysisCoverage(t *testing.T) {
	s, j, runID, runtime := setupBatchBJob(t)
	ctx := context.Background()

	// 1. Initial coverage check: storage/osd.1.log is uncovered
	covRaw, err := s.diagnosisTool(ctx, j.ID, runID, runtime, diagnosis.ToolRequest{
		Name: "get_analysis_coverage",
	})
	if err != nil {
		t.Fatalf("get_analysis_coverage failed: %v", err)
	}
	var covRes map[string]any
	_ = json.Unmarshal(covRaw, &covRes)
	if int(covRes["uncovered_count"].(float64)) != 1 {
		t.Fatalf("expected 1 uncovered file, got %v", covRes["uncovered_count"])
	}
	warning, _ := covRes["summary_health_warning"].(string)
	if !strings.Contains(warning, "不代表系统健康") {
		t.Fatalf("expected health warning in coverage response, got: %q", warning)
	}

	// 2. Perform search_logs on storage/osd.1.log
	_, err = s.diagnosisTool(ctx, j.ID, runID, runtime, diagnosis.ToolRequest{
		Name:  "search_logs",
		File:  "storage/osd.1.log",
		Query: "timeout",
	})
	if err != nil {
		t.Fatalf("search_logs failed: %v", err)
	}

	// 3. Re-check coverage: now storage/osd.1.log is covered
	covRaw2, err := s.diagnosisTool(ctx, j.ID, runID, runtime, diagnosis.ToolRequest{
		Name: "get_analysis_coverage",
	})
	if err != nil {
		t.Fatalf("get_analysis_coverage failed: %v", err)
	}
	var covRes2 map[string]any
	_ = json.Unmarshal(covRaw2, &covRes2)
	if int(covRes2["covered_count"].(float64)) != 1 {
		t.Fatalf("expected 1 covered file after search, got %v", covRes2["covered_count"])
	}
	if int(covRes2["uncovered_count"].(float64)) != 0 {
		t.Fatalf("expected 0 uncovered files after search, got %v", covRes2["uncovered_count"])
	}
}

func TestBatchB_ListSpecialistsTool(t *testing.T) {
	s, j, runID, runtime := setupBatchBJob(t)
	ctx := context.Background()

	resRaw, err := s.diagnosisTool(ctx, j.ID, runID, runtime, diagnosis.ToolRequest{
		Name: "list_specialists",
	})
	if err != nil {
		t.Fatalf("list_specialists failed: %v", err)
	}
	var specialists []map[string]any
	if err := json.Unmarshal(resRaw, &specialists); err != nil {
		t.Fatal(err)
	}
	if len(specialists) != 3 {
		t.Fatalf("expected 3 specialists in config, got %d", len(specialists))
	}
	first := specialists[0]
	if first["agent_id"] == "" || first["available"] == nil {
		t.Fatalf("invalid specialist response format: %+v", first)
	}
}

func TestBatchB_BlackboardEvidenceScopeEnforcement(t *testing.T) {
	s, j, runID, runtime := setupBatchBJob(t)

	// Register one in-scope evidence and one out-of-scope evidence
	_ = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		job.Evidence = []model.DiagnosisEvidence{
			{
				ID:      "ev-scope-ok",
				IssueID: "issue-1",
				File:    "storage/osd.1.log",
				Content: "timeout",
			},
			{
				ID:      "ev-scope-deny",
				IssueID: "issue-2",
				File:    "secret/admin.key",
				Content: "private",
			},
		}
		return nil
	})

	ctx := context.Background()

	// 1. Posting blackboard event citing out-of-scope evidence fails
	_, err := s.diagnosisTool(ctx, j.ID, runID, runtime, diagnosis.ToolRequest{
		Name:        "post_blackboard_event",
		Summary:     "Leaked secret",
		EvidenceIDs: []string{"ev-scope-deny"},
	})
	if err == nil || !strings.Contains(err.Error(), "outside assigned scope") {
		t.Fatalf("expected scope denial when posting blackboard event with out-of-scope evidence, got: %v", err)
	}

	// 2. Posting blackboard event with in-scope evidence succeeds
	resRaw, err := s.diagnosisTool(ctx, j.ID, runID, runtime, diagnosis.ToolRequest{
		Name:        "post_blackboard_event",
		Summary:     "Valid timeout",
		EvidenceIDs: []string{"ev-scope-ok"},
	})
	if err != nil {
		t.Fatalf("expected success posting event with in-scope evidence, got: %v", err)
	}
	var res map[string]any
	_ = json.Unmarshal(resRaw, &res)
	if res["ok"] != true || res["event_id"] == "" {
		t.Fatalf("unexpected event response: %+v", res)
	}
}
