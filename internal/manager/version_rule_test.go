package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func newVersionTestServer(t *testing.T) (*Server, *store.Store, string) {
	t.Helper()
	tempDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	srv := NewServer(cfg, st, http.Dir(tempDir))
	token := "test-version-admin-token"
	srv.sessions.Store(token, "admin")
	_ = st.SaveUser(&model.User{
		ID:       "u_admin",
		Username: "admin",
		Role:     model.RoleAdmin,
		Status:   "active",
	})
	return srv, st, token
}

func TestVersionRules_CRUDAndOnlineTest(t *testing.T) {
	srv, _, token := newVersionTestServer(t)

	// 1. Create rule
	createBody := `{
		"name": "Ceph Version Rule",
		"software": "Ceph",
		"file_pattern": "**/ceph-*.log",
		"parser_mode": "regex",
		"regex_pattern": "ceph version ([0-9]+\\.[0-9]+\\.[0-9]+)",
		"priority": 150,
		"enabled": true
	}`
	req := httptest.NewRequest(http.MethodPost, "/api/version-rules", bytes.NewBufferString(createBody))
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.handleVersionRules(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create version rule status = %d, body = %s", w.Code, w.Body.String())
	}
	var created model.SoftwareVersionRule
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created rule: %v", err)
	}
	if created.ID == "" || created.Name != "Ceph Version Rule" {
		t.Fatalf("unexpected created rule: %+v", created)
	}

	// 2. List rules
	reqList := httptest.NewRequest(http.MethodGet, "/api/version-rules", nil)
	reqList.Header.Set("Authorization", "Bearer "+token)
	wList := httptest.NewRecorder()
	srv.handleVersionRules(wList, reqList)
	if wList.Code != http.StatusOK {
		t.Fatalf("list version rules status = %d", wList.Code)
	}
	var listed []model.SoftwareVersionRule
	if err := json.Unmarshal(wList.Body.Bytes(), &listed); err != nil || len(listed) != 1 {
		t.Fatalf("expected 1 rule, got %d (%v)", len(listed), err)
	}

	// 3. Online test endpoint
	testPayload, _ := json.Marshal(map[string]any{
		"rule":           created,
		"sample_path":    "var/log/ceph/ceph-osd.0.log",
		"sample_content": "2026-10-12 ceph version 18.2.2 (reef)",
	})
	reqTest := httptest.NewRequest(http.MethodPost, "/api/version-rules/test", bytes.NewBuffer(testPayload))
	reqTest.Header.Set("Authorization", "Bearer "+token)
	wTest := httptest.NewRecorder()
	srv.handleVersionRuleTest(wTest, reqTest)
	if wTest.Code != http.StatusOK {
		t.Fatalf("test version rule status = %d, body = %s", wTest.Code, wTest.Body.String())
	}
	var testRes struct {
		Matched bool   `json:"matched"`
		Version string `json:"version"`
	}
	if err := json.Unmarshal(wTest.Body.Bytes(), &testRes); err != nil {
		t.Fatalf("unmarshal test response: %v", err)
	}
	if !testRes.Matched || testRes.Version != "Ceph 18.2.2" {
		t.Fatalf("unexpected test result: %+v", testRes)
	}

	// 4. Delete rule
	reqDel := httptest.NewRequest(http.MethodDelete, "/api/version-rules/"+created.ID, nil)
	reqDel.Header.Set("Authorization", "Bearer "+token)
	wDel := httptest.NewRecorder()
	srv.handleVersionRuleItem(wDel, reqDel)
	if wDel.Code != http.StatusOK {
		t.Fatalf("delete version rule status = %d", wDel.Code)
	}
}

func TestArchiveVersion_ManualOverridePreservedOnCallbackAndReparse(t *testing.T) {
	srv, st, token := newVersionTestServer(t)

	extractDir := filepath.Join(t.TempDir(), "extracted")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extractDir, "version.txt"), []byte("version=2.0.0\n"), 0644); err != nil {
		t.Fatal(err)
	}

	_ = st.SaveVersionRule(&model.SoftwareVersionRule{
		ID:           "vr_auto",
		Name:         "Auto Version",
		Software:     "StorX",
		FilePattern:  "version.txt",
		ParserMode:   "regex",
		RegexPattern: `version=([0-9]+\.[0-9]+\.[0-9]+)`,
		Priority:     100,
		Enabled:      true,
	})

	arc := &model.LogArchive{
		ID:                    "arc_manual_1",
		UserID:                "u_admin",
		Username:              "admin",
		Filename:              "cluster.tar.gz",
		Status:                "ready",
		ExtractPath:           extractDir,
		Tags:                  []string{"tag-manual-1"},
		SoftwareVersion:       "StorX 1.9.9-custom",
		SoftwareVersionSource: "manual",
	}
	if err := st.SaveArchive(arc); err != nil {
		t.Fatal(err)
	}

	// Worker callback with auto-detected version must NOT overwrite manual version.
	cbBody, _ := json.Marshal(model.ArchiveCallbackReq{
		ArchiveID:       arc.ID,
		Status:          "ready",
		SoftwareVersion: "StorX 2.0.0",
		DetectedVersions: []model.DetectedSoftwareVersion{
			{RuleID: "vr_auto", RuleName: "Auto Version", Software: "StorX", Version: "StorX 2.0.0", File: "version.txt", Source: "auto"},
		},
	})
	reqCB := httptest.NewRequest(http.MethodPost, "/api/cluster/archive/callback", bytes.NewBuffer(cbBody))
	reqCB.Header.Set("X-Cluster-Token", srv.cfg.ClusterToken)
	wCB := httptest.NewRecorder()
	srv.handleClusterArchiveCallback(wCB, reqCB)
	if wCB.Code != http.StatusOK {
		t.Fatalf("callback status = %d, body = %s", wCB.Code, wCB.Body.String())
	}

	afterCB, err := st.GetArchive(arc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if afterCB.SoftwareVersion != "StorX 1.9.9-custom" || afterCB.SoftwareVersionSource != "manual" {
		t.Fatalf("manual version was overwritten by callback: %+v", afterCB)
	}
	if len(afterCB.DetectedVersions) != 1 {
		t.Fatalf("expected detected_versions preserved, got %+v", afterCB.DetectedVersions)
	}

	// Explicit PUT update changes manual version
	reqPut := httptest.NewRequest(http.MethodPut, "/api/archives/"+arc.ID, bytes.NewBufferString(`{"tags":"tag-manual-1","remark":"updated","software_version":"StorX 2.1.0-hotfix"}`))
	reqPut.Header.Set("Authorization", "Bearer "+token)
	wPut := httptest.NewRecorder()
	srv.handleArchiveItem(wPut, reqPut)
	if wPut.Code != http.StatusOK {
		t.Fatalf("PUT archive status = %d, body = %s", wPut.Code, wPut.Body.String())
	}
	afterPut, _ := st.GetArchive(arc.ID)
	if afterPut.SoftwareVersion != "StorX 2.1.0-hotfix" || afterPut.SoftwareVersionSource != "manual" {
		t.Fatalf("unexpected version after PUT: %+v", afterPut)
	}

	// Explicit reparse-version endpoint re-runs rule detection
	reqReparse := httptest.NewRequest(http.MethodPost, "/api/archives/"+arc.ID+"/reparse-version", nil)
	reqReparse.Header.Set("Authorization", "Bearer "+token)
	wReparse := httptest.NewRecorder()
	srv.handleArchiveItem(wReparse, reqReparse)
	if wReparse.Code != http.StatusOK {
		t.Fatalf("reparse-version status = %d, body = %s", wReparse.Code, wReparse.Body.String())
	}
	afterReparse, _ := st.GetArchive(arc.ID)
	if afterReparse.SoftwareVersion != "StorX 2.0.0" || afterReparse.SoftwareVersionSource != "auto" {
		t.Fatalf("unexpected version after reparse: %+v", afterReparse)
	}
}

func TestDiagnosisTool_GetArchiveVersion(t *testing.T) {
	srv, st, _ := newVersionTestServer(t)

	arc := &model.LogArchive{
		ID:                    "arc_tool_ver",
		UserID:                "u_admin",
		Username:              "admin",
		Filename:              "ceph-logs.tar.gz",
		Category:              "Ceph",
		Status:                "ready",
		ExtractPath:           t.TempDir(),
		Tags:                  []string{"tag-tool-ver"},
		SoftwareVersion:       "Ceph 18.2.2",
		SoftwareVersionSource: "auto",
		DetectedVersions: []model.DetectedSoftwareVersion{
			{RuleID: "vr1", RuleName: "Ceph OSD", Software: "Ceph", Version: "Ceph 18.2.2", File: "ceph-osd.0.log", Source: "auto"},
		},
	}
	if err := st.SaveArchive(arc); err != nil {
		t.Fatal(err)
	}

	job := &model.DiagnosisJob{
		ID:        "job_ver_1",
		ArchiveID: arc.ID,
		Owner:     "admin",
		Kind:      "solo",
		Issues: []model.DiagnosisIssue{
			{ID: "iss_1", AgentID: "agent_1", Status: "in_progress"},
		},
		Runs: []model.DiagnosisRun{
			{ID: "run_1", IssueID: "iss_1", RuntimeID: "builtin", Status: "running", LeaseUntil: time.Now().Add(5 * time.Minute), Deadline: time.Now().Add(10 * time.Minute)},
		},
	}
	if err := st.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}

	raw, err := srv.diagnosisTool(context.Background(), job.ID, "run_1", "builtin", diagnosis.ToolRequest{Name: "get_archive_version"})
	if err != nil {
		t.Fatalf("diagnosisTool get_archive_version error: %v", err)
	}
	var out struct {
		ArchiveID             string                          `json:"archive_id"`
		SoftwareVersion       string                          `json:"software_version"`
		SoftwareVersionSource string                          `json:"software_version_source"`
		DetectedVersions      []model.DetectedSoftwareVersion `json:"detected_versions"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal get_archive_version output: %v", err)
	}
	if out.ArchiveID != arc.ID || out.SoftwareVersion != "Ceph 18.2.2" || out.SoftwareVersionSource != "auto" || len(out.DetectedVersions) != 1 {
		t.Fatalf("unexpected get_archive_version output: %+v", out)
	}
}
