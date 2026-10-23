package manager

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestDiagnosisFileAccess_PreviewAPI(t *testing.T) {
	s, _ := diagnosisServer(t)

	// Create test files in archive extract dir
	archive, err := s.store.GetArchive("archive")
	if err != nil {
		t.Fatal(err)
	}
	dir := archive.ExtractPath

	testFiles := map[string]string{
		"ceph/osd.1.log":      "osd log 1",
		"ceph/osd.2.log":      "osd log 2",
		"ceph/mon.a.log":      "mon log a",
		"ceph/old/osd.99.log": "old osd log",
		"var/log/messages":    "syslog messages",
		"var/log/nginx.log":   "nginx log",
		"etc/ceph/ceph.conf":  "[global]",
	}
	for rel, content := range testFiles {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Non-admin user gets 403 Forbidden
	s.sessions.Store("guest-token", "guest-user")
	_ = s.store.SaveUser(&model.User{Username: "guest-user", Role: "guest", Status: "active"})
	rec := diagnosisRequest(s, http.MethodPost, "config/preview-file-access", "guest-token", map[string]any{
		"archive_id": "archive",
		"component":  "OSD",
	})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for guest, got %d", rec.Code)
	}

	// 2. Admin preview custom rules with migration comparison
	previewBody := map[string]any{
		"archive_id": "archive",
		"component":  "存储 OSD",
		"file_access": &model.ComponentFileAccess{
			Mode: "custom",
			Include: []string{
				"**/ceph/osd.*.log",
				"**/ceph.conf",
			},
			Exclude: []string{
				"**/old/**",
			},
		},
		"compare_legacy": true,
		"filter":         "all",
		"page":           1,
		"page_size":      50,
	}
	rec = diagnosisRequest(s, http.MethodPost, "config/preview-file-access", "admin-token", previewBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	var resp struct {
		TotalFiles         int      `json:"total_files"`
		AllowedCount       int      `json:"allowed_count"`
		DeniedCount        int      `json:"denied_count"`
		LegacyAllowedCount int      `json:"legacy_allowed_count"`
		AddedCount         int      `json:"added_count"`
		RemovedCount       int      `json:"removed_count"`
		AddedFiles         []string `json:"added_files"`
		RemovedFiles       []string `json:"removed_files"`
		Entries            []struct {
			Path          string `json:"path"`
			Allowed       bool   `json:"allowed"`
			Reason        string `json:"reason"`
			LegacyAllowed bool   `json:"legacy_allowed"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatalf("unmarshal error: %v", err)
	}

	if resp.AllowedCount != 3 { // ceph/osd.1.log, ceph/osd.2.log, etc/ceph/ceph.conf
		t.Errorf("expected 3 allowed files, got %d", resp.AllowedCount)
	}

	// Verify ceph/old/osd.99.log is denied by exclude
	foundOld := false
	for _, e := range resp.Entries {
		if e.Path == "ceph/old/osd.99.log" {
			foundOld = true
			if e.Allowed {
				t.Errorf("ceph/old/osd.99.log should be denied by exclude rule")
			}
		}
	}
	if !foundOld {
		t.Errorf("expected ceph/old/osd.99.log in preview entries")
	}

	// 3. Filter "allowed" only returns allowed files
	previewBody["filter"] = "allowed"
	rec = diagnosisRequest(s, http.MethodPost, "config/preview-file-access", "admin-token", previewBody)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
	var respAllowed struct {
		Entries []struct {
			Allowed bool `json:"allowed"`
		} `json:"entries"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &respAllowed)
	for _, e := range respAllowed.Entries {
		if !e.Allowed {
			t.Errorf("filter 'allowed' returned a denied entry")
		}
	}

	// 4. Invalid pattern returns 400 Bad Request
	previewBody["file_access"] = &model.ComponentFileAccess{
		Mode:    "custom",
		Include: []string{"/absolute/path"},
	}
	rec = diagnosisRequest(s, http.MethodPost, "config/preview-file-access", "admin-token", previewBody)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid pattern, got %d", rec.Code)
	}
}

func TestDiagnosisFileAccess_ToolExecutionEnforcement(t *testing.T) {
	s, wf := diagnosisServer(t)

	archive, err := s.store.GetArchive("archive")
	if err != nil {
		t.Fatal(err)
	}
	dir := archive.ExtractPath

	// Write files
	_ = os.WriteFile(filepath.Join(dir, "osd.log"), []byte("2026-10-20 10:00:00 osd healthy\n"), 0600)
	_ = os.WriteFile(filepath.Join(dir, "mon.log"), []byte("2026-10-20 10:00:00 mon election\n"), 0600)

	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "osd-expert", Executor: "builtin", Instructions: "analyze osd"},
			{ID: "mon-expert", Executor: "builtin", Instructions: "analyze mon"},
			{ID: "sre-expert", Executor: "builtin", Instructions: "analyze all"},
		},
		SREAgentID: "sre-expert",
		Bindings: []model.DiagnosisBinding{
			{
				Component: "OSD",
				AgentID:   "osd-expert",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"osd.log"},
				},
			},
			{
				Component: "MON",
				AgentID:   "mon-expert",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"mon.log"},
				},
			},
		},
	}

	j, err := diagnosis.NewJob("admin", "archive", wf, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}

	// Find the OSD issue
	var osdIssueID string
	for _, issue := range j.Issues {
		if issue.Component == "OSD" {
			osdIssueID = issue.ID
			break
		}
	}
	if osdIssueID == "" {
		t.Fatal("OSD issue not found")
	}

	// Create a run for OSD
	runID := "run-test-osd"
	now := time.Now().UTC()
	err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		job.Runs = append(job.Runs, model.DiagnosisRun{
			ID:         runID,
			IssueID:    osdIssueID,
			RuntimeID:  "builtin/0",
			Status:     "running",
			StartedAt:  now,
			LeaseUntil: now.Add(time.Hour),
			Deadline:   now.Add(time.Hour),
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. OSD reads authorized file osd.log -> Success
	reqAuth := diagnosis.ToolRequest{
		Name:      "read_log_context",
		File:      "osd.log",
		StartLine: 1,
		LineCount: 10,
	}
	raw, err := s.diagnosisTool(context.Background(), j.ID, runID, "builtin/0", reqAuth)
	if err != nil {
		t.Fatalf("expected read_log_context on osd.log to succeed, got %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("expected non-empty tool output")
	}

	// 2. OSD attempts to read unauthorized file mon.log -> Must fail with scope error
	reqUnauth := diagnosis.ToolRequest{
		Name:      "read_log_context",
		File:      "mon.log",
		StartLine: 1,
		LineCount: 10,
	}
	_, err = s.diagnosisTool(context.Background(), j.ID, runID, "builtin/0", reqUnauth)
	if err == nil || !strings.Contains(err.Error(), "outside assigned component scope") {
		t.Fatalf("expected scope error on mon.log, got %v", err)
	}

	// 3. OSD attempts to get statistics on mon.log -> Must fail
	reqStats := diagnosis.ToolRequest{
		Name: "get_log_statistics",
		File: "mon.log",
	}
	_, err = s.diagnosisTool(context.Background(), j.ID, runID, "builtin/0", reqStats)
	if err == nil || !strings.Contains(err.Error(), "outside assigned component scope") {
		t.Fatalf("expected scope error on get_log_statistics for mon.log, got %v", err)
	}

	// 4. OSD attempts compare_files with unauthorized file -> Must fail
	reqCompare := diagnosis.ToolRequest{
		Name:  "compare_files",
		File:  "osd.log",
		FileB: "mon.log",
	}
	_, err = s.diagnosisTool(context.Background(), j.ID, runID, "builtin/0", reqCompare)
	if err == nil || !strings.Contains(err.Error(), "assigned component scope") {
		t.Fatalf("expected scope error on compare_files, got %v", err)
	}

	// 5. OSD calls read_evidence for evidence referencing mon.log -> Must fail
	evMonID := "ev-mon-unauth"
	err = s.store.UpdateDiagnosis(j.ID, func(job *model.DiagnosisJob) error {
		job.Evidence = append(job.Evidence, model.DiagnosisEvidence{
			ID:      evMonID,
			IssueID: "some-mon-issue",
			File:    "mon.log",
			Content: "secret mon line",
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	reqEv := diagnosis.ToolRequest{
		Name:       "read_evidence",
		EvidenceID: evMonID,
	}
	_, err = s.diagnosisTool(context.Background(), j.ID, runID, "builtin/0", reqEv)
	if err == nil || !strings.Contains(err.Error(), "outside assigned component scope") {
		t.Fatalf("expected scope error on read_evidence for mon.log, got %v", err)
	}

	// 6. list_directory concealment: mon.log must NOT appear in directory listing for OSD
	reqListDir := diagnosis.ToolRequest{
		Name: "list_directory",
		Path: "",
	}
	raw, err = s.diagnosisTool(context.Background(), j.ID, runID, "builtin/0", reqListDir)
	if err != nil {
		t.Fatalf("list_directory error: %v", err)
	}
	var catalog struct {
		Entries []map[string]any `json:"entries"`
		Total   int              `json:"total"`
	}
	_ = json.Unmarshal(raw, &catalog)
	for _, entry := range catalog.Entries {
		if entry["path"] == "mon.log" {
			t.Fatalf("unauthorized file mon.log leaked in list_directory!")
		}
	}
}

func TestDiagnosisConfig_AuditAndJobSnapshot(t *testing.T) {
	s, wf := diagnosisServer(t)

	// Save initial config (Revision 1)
	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "expert", Executor: "builtin", Instructions: "initial"},
		},
		SREAgentID: "expert",
		Bindings: []model.DiagnosisBinding{
			{
				Component: "storage",
				AgentID:   "expert",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"storage.log"},
				},
			},
		},
	}
	rec := diagnosisRequest(s, http.MethodPut, "config", "admin-token", cfg)
	if rec.Code != http.StatusOK {
		t.Fatalf("save config failed: %s", rec.Body.String())
	}

	// Create job under Revision 1
	j, err := diagnosis.NewJob("admin", "archive", wf, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}

	// Check audit log recorded for config update
	filter := model.AuditLogFilter{Module: "diagnosis", Page: 1, PageSize: 10}
	logs, _, err := s.store.GetAuditLogs(filter)
	if err != nil {
		t.Fatal(err)
	}
	foundAudit := false
	for _, log := range logs {
		if log.Action == "update_config" {
			foundAudit = true
		}
	}
	if !foundAudit {
		t.Errorf("expected audit log for diagnosis update_config")
	}

	// Now update admin config to Revision 2 with a different rule
	cfgRev2, err := s.store.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfgRev2.Bindings[0].FileAccess = &model.ComponentFileAccess{
		Mode:    "custom",
		Include: []string{"storage.log", "extra.log"},
	}
	rec = diagnosisRequest(s, http.MethodPut, "config", "admin-token", cfgRev2)
	if rec.Code != http.StatusOK {
		t.Fatalf("save config rev2 failed: %s", rec.Body.String())
	}

	// Verify the existing job retained its original snapshot (Revision 1 rules: only storage.log, not extra.log)
	loadedJob, err := s.store.GetDiagnosis(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loadedJob.Config.Bindings[0].FileAccess.Include) != 1 {
		t.Fatalf("job config snapshot was mutated by admin update; expected 1 include rule, got %d", len(loadedJob.Config.Bindings[0].FileAccess.Include))
	}
	if loadedJob.Config.Bindings[0].FileAccess.Include[0] != "storage.log" {
		t.Fatalf("job config snapshot content altered")
	}
}
