package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"dist-log-analyzer/internal/worker"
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
	srv, st, token := newVersionTestServer(t)
	_ = st.SaveCategory(&model.ComponentCategory{
		ID:   "cat_ceph",
		Name: "Ceph",
	})

	// 0. Reject undefined service name or empty service name
	badBody := `{
		"name": "Undefined Service Rule",
		"software": "NotDefinedSvc",
		"file_pattern": "**/ceph-*.log",
		"parser_mode": "regex",
		"regex_pattern": "ceph version ([0-9]+\\.[0-9]+\\.[0-9]+)"
	}`
	reqBad := httptest.NewRequest(http.MethodPost, "/api/version-rules", bytes.NewBufferString(badBody))
	reqBad.Header.Set("Authorization", "Bearer "+token)
	reqBad.Header.Set("Content-Type", "application/json")
	wBad := httptest.NewRecorder()
	srv.handleVersionRules(wBad, reqBad)
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for undefined service name, got %d (%s)", wBad.Code, wBad.Body.String())
	}

	// 1. Create rule (case-insensitive service name normalized to canonical "Ceph")
	createBody := `{
		"name": "Ceph Version Rule",
		"software": "ceph",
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
	if created.ID == "" || created.Name != "Ceph Version Rule" || created.Software != "Ceph" {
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
	markerPath := filepath.Join(t.TempDir(), "version_script_ran.flag")
	otherMarkerPath := filepath.Join(t.TempDir(), "other_service_script_ran.flag")

	_ = st.SaveVersionRule(&model.SoftwareVersionRule{
		ID:            "vr_other_svc",
		Name:          "Other Service Script",
		Software:      "OtherSvc",
		FilePattern:   "version.txt",
		ParserMode:    "script",
		Interpreter:   "/bin/bash",
		ScriptContent: fmt.Sprintf("touch %q\necho 9.9.9", otherMarkerPath),
		Priority:      999,
		Enabled:       true,
	})
	_ = st.SaveVersionRule(&model.SoftwareVersionRule{
		ID:            "vr_auto",
		Name:          "Auto Version Script",
		Software:      "StorX",
		FilePattern:   "version.txt",
		ParserMode:    "script",
		Interpreter:   "/bin/bash",
		ScriptContent: fmt.Sprintf("touch %q\nsed -n 's/^version=//p' \"$1\" | head -n 1", markerPath),
		Priority:      100,
		Enabled:       true,
	})

	arc := &model.LogArchive{
		ID:                    "arc_manual_1",
		UserID:                "u_admin",
		Username:              "admin",
		Filename:              "cluster.tar.gz",
		Category:              "StorX",
		Status:                "ready",
		ExtractPath:           extractDir,
		Tags:                  []string{"tag-manual-1"},
		Remark:                "initial remark",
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
			{RuleID: "vr_auto", RuleName: "Auto Version Script", Software: "StorX", Version: "StorX 2.0.0", File: "version.txt", Source: "auto"},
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

	// Partial PUT update (software_version only) preserves tags & remark and keeps manual source.
	reqPartialPut := httptest.NewRequest(http.MethodPut, "/api/archives/"+arc.ID, bytes.NewBufferString(`{"software_version":"StorX 2.1.0-hotfix"}`))
	reqPartialPut.Header.Set("Authorization", "Bearer "+token)
	wPartialPut := httptest.NewRecorder()
	srv.handleArchiveItem(wPartialPut, reqPartialPut)
	if wPartialPut.Code != http.StatusOK {
		t.Fatalf("partial PUT archive status = %d, body = %s", wPartialPut.Code, wPartialPut.Body.String())
	}
	afterPut, _ := st.GetArchive(arc.ID)
	if afterPut.SoftwareVersion != "StorX 2.1.0-hotfix" || afterPut.SoftwareVersionSource != "manual" {
		t.Fatalf("unexpected version after partial PUT: %+v", afterPut)
	}
	if len(afterPut.Tags) != 1 || afterPut.Tags[0] != "tag-manual-1" || afterPut.Remark != "initial remark" {
		t.Fatalf("partial PUT modified tags/remark unexpectedly: %+v", afterPut)
	}

	// Explicit reparse-version MUST skip detection script when manual version is set.
	reqReparseSkipped := httptest.NewRequest(http.MethodPost, "/api/archives/"+arc.ID+"/reparse-version", nil)
	reqReparseSkipped.Header.Set("Authorization", "Bearer "+token)
	wReparseSkipped := httptest.NewRecorder()
	srv.handleArchiveItem(wReparseSkipped, reqReparseSkipped)
	if wReparseSkipped.Code != http.StatusOK {
		t.Fatalf("reparse-version status = %d, body = %s", wReparseSkipped.Code, wReparseSkipped.Body.String())
	}
	var skipRes struct {
		Status  string `json:"status"`
		Skipped bool   `json:"skipped"`
	}
	if err := json.Unmarshal(wReparseSkipped.Body.Bytes(), &skipRes); err != nil {
		t.Fatalf("unmarshal reparse skip response: %v", err)
	}
	if !skipRes.Skipped || skipRes.Status != "skipped" {
		t.Fatalf("expected skipped=true on manual version reparse, got %+v", skipRes)
	}
	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("detection script MUST NOT run when manual version is set, marker stat err=%v", err)
	}
	afterSkip, _ := st.GetArchive(arc.ID)
	if afterSkip.SoftwareVersion != "StorX 2.1.0-hotfix" || afterSkip.SoftwareVersionSource != "manual" {
		t.Fatalf("manual version changed after skipped reparse: %+v", afterSkip)
	}

	// Clearing manual version allows reparse-version to execute detection script again.
	reqClear := httptest.NewRequest(http.MethodPut, "/api/archives/"+arc.ID, bytes.NewBufferString(`{"software_version":""}`))
	reqClear.Header.Set("Authorization", "Bearer "+token)
	wClear := httptest.NewRecorder()
	srv.handleArchiveItem(wClear, reqClear)
	if wClear.Code != http.StatusOK {
		t.Fatalf("clear version status = %d, body = %s", wClear.Code, wClear.Body.String())
	}
	afterClear, _ := st.GetArchive(arc.ID)
	if afterClear.SoftwareVersion != "" || afterClear.SoftwareVersionSource != "" {
		t.Fatalf("expected empty version after clearing, got %+v", afterClear)
	}

	reqReparse := httptest.NewRequest(http.MethodPost, "/api/archives/"+arc.ID+"/reparse-version", nil)
	reqReparse.Header.Set("Authorization", "Bearer "+token)
	wReparse := httptest.NewRecorder()
	srv.handleArchiveItem(wReparse, reqReparse)
	if wReparse.Code != http.StatusOK {
		t.Fatalf("reparse-version status = %d, body = %s", wReparse.Code, wReparse.Body.String())
	}
	if _, err := os.Stat(markerPath); err != nil {
		t.Fatalf("expected detection script marker file after clearing manual version: %v", err)
	}
	if _, err := os.Stat(otherMarkerPath); !os.IsNotExist(err) {
		t.Fatalf("other service detection script MUST NOT run for StorX archive, stat err=%v", err)
	}
	afterReparse, _ := st.GetArchive(arc.ID)
	if afterReparse.SoftwareVersion != "StorX 2.0.0" || afterReparse.SoftwareVersionSource != "auto" {
		t.Fatalf("unexpected version after reparse: %+v", afterReparse)
	}

	// Updating remark via full metadata modal without changing auto version preserves "auto" source.
	reqMetaOnly := httptest.NewRequest(http.MethodPut, "/api/archives/"+arc.ID, bytes.NewBufferString(`{"tags":"tag-manual-1","remark":"new note","software_version":"StorX 2.0.0"}`))
	reqMetaOnly.Header.Set("Authorization", "Bearer "+token)
	wMetaOnly := httptest.NewRecorder()
	srv.handleArchiveItem(wMetaOnly, reqMetaOnly)
	if wMetaOnly.Code != http.StatusOK {
		t.Fatalf("meta PUT status = %d, body = %s", wMetaOnly.Code, wMetaOnly.Body.String())
	}
	afterMetaOnly, _ := st.GetArchive(arc.ID)
	if afterMetaOnly.SoftwareVersionSource != "auto" || afterMetaOnly.Remark != "new note" {
		t.Fatalf("expected auto source preserved when version unchanged in full meta PUT, got %+v", afterMetaOnly)
	}
}

func TestForwardUploadToWorker_ManualVersionSkipsRules(t *testing.T) {
	srv, st, _ := newVersionTestServer(t)

	_ = st.SaveVersionRule(&model.SoftwareVersionRule{
		ID:           "vr_upload_1",
		Name:         "Upload Rule",
		Software:     "Ceph",
		FilePattern:  "version.txt",
		ParserMode:   "regex",
		RegexPattern: `([0-9]+\.[0-9]+\.[0-9]+)`,
		Priority:     100,
		Enabled:      true,
	})

	type capturedForm struct {
		skipFlag     string
		versionRules string
	}
	capturedCh := make(chan capturedForm, 2)

	mockWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/worker/storage/upload" {
			http.NotFound(w, r)
			return
		}
		if err := r.ParseMultipartForm(8 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		capturedCh <- capturedForm{
			skipFlag:     r.FormValue("skip_version_detect"),
			versionRules: r.FormValue("version_rules"),
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(workerUploadResult{Status: "extracting", ArchiveID: r.FormValue("archive_id")})
	}))
	defer mockWorker.Close()

	u, _ := url.Parse(mockWorker.URL)
	host, portStr, _ := net.SplitHostPort(u.Host)
	port, _ := strconv.Atoi(portStr)
	node := &model.Node{ID: "w1", Name: "w1", IP: host, Port: port, Role: "worker", Status: "online"}

	if _, err := srv.forwardUploadToWorker(node, strings.NewReader("payload"), "a.tar.gz", "arc_skip", "admin", "u_admin", nil, nil, nil, true); err != nil {
		t.Fatalf("forwardUploadToWorker skip=true error: %v", err)
	}
	gotSkip := <-capturedCh
	if gotSkip.skipFlag != "true" || gotSkip.versionRules != "" {
		t.Fatalf("expected skip_version_detect=true and empty version_rules, got %+v", gotSkip)
	}

	if _, err := srv.forwardUploadToWorker(node, strings.NewReader("payload"), "b.tar.gz", "arc_auto", "admin", "u_admin", nil, nil, nil, false); err != nil {
		t.Fatalf("forwardUploadToWorker skip=false error: %v", err)
	}
	gotAuto := <-capturedCh
	if gotAuto.skipFlag != "" || !strings.Contains(gotAuto.versionRules, "vr_upload_1") {
		t.Fatalf("expected empty skip flag and version_rules containing vr_upload_1, got %+v", gotAuto)
	}
}

func TestScheduler_ManualVersionSkipsDetectionScript(t *testing.T) {
	_, st, _ := newVersionTestServer(t)
	sc := NewScheduler(st, "cluster-tok")

	markerPath := filepath.Join(t.TempDir(), "scheduler_script_ran.flag")
	_ = st.SaveVersionRule(&model.SoftwareVersionRule{
		ID:            "vr_sched",
		Name:          "Sched Script",
		Software:      "StorX",
		FilePattern:   "version.txt",
		ParserMode:    "script",
		Interpreter:   "/bin/bash",
		ScriptContent: fmt.Sprintf("touch %q\necho 9.9.9", markerPath),
		Priority:      100,
		Enabled:       true,
	})

	// Build a minimal valid tar.gz archive in user archive dir
	archiveDir := st.GetUserArchiveDir("admin")
	if err := os.MkdirAll(archiveDir, 0755); err != nil {
		t.Fatal(err)
	}
	archivePath := filepath.Join(archiveDir, "local-manual.tar.gz")
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	content := []byte("version=9.9.9\n")
	if err := tw.WriteHeader(&tar.Header{Name: "version.txt", Mode: 0644, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	_ = tw.Close()
	_ = gw.Close()
	if err := os.WriteFile(archivePath, buf.Bytes(), 0644); err != nil {
		t.Fatal(err)
	}

	extractDir := st.GetUserExtractDir("admin", "arc_sched_local")
	arcLocal := &model.LogArchive{
		ID:                    "arc_sched_local",
		UserID:                "u_admin",
		Username:              "admin",
		Filename:              "local-manual.tar.gz",
		Tags:                  []string{"tag-sched-local"},
		SoftwareVersion:       "Manual 1.0",
		SoftwareVersionSource: "manual",
	}
	_ = st.SaveArchive(arcLocal)
	sc.runLocalAnalyze(arcLocal, archivePath, extractDir, nil)

	if _, err := os.Stat(markerPath); !os.IsNotExist(err) {
		t.Fatalf("local analyze MUST skip detection script when manual version is set, stat err=%v", err)
	}
	if arcLocal.SoftwareVersion != "Manual 1.0" || arcLocal.SoftwareVersionSource != "manual" {
		t.Fatalf("manual version altered by local analyze: %+v", arcLocal)
	}

	// Remote worker analyze must send skip_version_detect=true and omit version_rules
	var gotReq worker.AnalyzeTaskRequest
	mockWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&gotReq); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"software_version": "Auto 9.9.9",
			"report":           &model.DiagnosisReport{ArchiveID: gotReq.ArchiveID, HealthScore: 100},
		})
	}))
	defer mockWorker.Close()

	u, _ := url.Parse(mockWorker.URL)
	host, portStr, _ := net.SplitHostPort(u.Host)
	port, _ := strconv.Atoi(portStr)
	node := &model.Node{ID: "w_sched", Name: "w_sched", IP: host, Port: port, Role: "worker", Status: "online"}
	arcRemote := &model.LogArchive{
		ID:                    "arc_sched_remote",
		UserID:                "u_admin",
		Username:              "admin",
		Filename:              "remote-manual.tar.gz",
		Tags:                  []string{"tag-sched-remote"},
		SoftwareVersion:       "Manual 1.0",
		SoftwareVersionSource: "manual",
	}
	_ = st.SaveArchive(arcRemote)
	if err := sc.callRemoteWorkerAnalyze(node, arcRemote, "/tmp/a.tar.gz", "/tmp/ext", nil); err != nil {
		t.Fatalf("callRemoteWorkerAnalyze error: %v", err)
	}
	if !gotReq.SkipVersionDetect || len(gotReq.VersionRules) != 0 {
		t.Fatalf("expected SkipVersionDetect=true and empty VersionRules, got %+v", gotReq)
	}
	if arcRemote.SoftwareVersion != "Manual 1.0" || arcRemote.SoftwareVersionSource != "manual" {
		t.Fatalf("manual version altered by remote analyze: %+v", arcRemote)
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
