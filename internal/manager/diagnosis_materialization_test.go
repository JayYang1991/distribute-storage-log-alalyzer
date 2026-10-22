package manager

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestDiagnosisMaterializationAndLocalEvidence(t *testing.T) {
	s, symptom := diagnosisServer(t)

	// 1. Provision runtime
	w := diagnosisRequest(s, "POST", "runtimes", "admin-token", map[string]string{"name": "Host Native Runtime"})
	var created struct {
		Runtime model.DiagnosisRuntime `json:"runtime"`
		Token   string                 `json:"token"`
	}
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &created) != nil {
		t.Fatalf("provision runtime: %d %s", w.Code, w.Body)
	}

	// Approve runtime
	w = diagnosisRequest(s, "PUT", "runtimes/"+created.Runtime.ID, "admin-token", map[string]bool{"approved": true})
	if w.Code != 200 {
		t.Fatalf("approve runtime: %d %s", w.Code, w.Body)
	}

	// Register with HostCapability
	regPayload := map[string]interface{}{
		"platform":       "linux/amd64",
		"client_version": "v1.0.0",
		"agents": []model.DiagnosisCapability{
			{ID: "cmd-exec", Name: "Host Native", Kind: "command", Available: true},
		},
		"host_capability": &model.HostExecutionCapability{
			ProtocolVersions: []string{"host_native/v1"},
			HostNative:       true,
			OS:               "linux",
			Arch:             "amd64",
			CanCleanup:       true,
			MaxConcurrency:   2,
		},
	}
	w = diagnosisRequest(s, "POST", "client/register", created.Token, regPayload)
	if w.Code != 200 {
		t.Fatalf("register runtime: %d %s", w.Code, w.Body)
	}

	// Bind agent to runtime
	diagCfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "expert", Name: "Storage Expert", Executor: "remote", ExecutorID: "cmd-exec", RuntimeIDs: []string{created.Runtime.ID}, Instructions: "inspect storage"},
		},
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
		SREAgentID: "expert",
	}
	if err := s.store.SaveDiagnosisConfig(diagCfg); err != nil {
		t.Fatal(err)
	}

	// 2. Create diagnosis job
	w = diagnosisRequest(s, "POST", "jobs", "admin-token", map[string]interface{}{
		"archive_id": "archive",
		"symptom":    symptom,
		"priority":   1,
	})
	if w.Code != 201 {
		t.Fatalf("create diagnosis job: %d %s", w.Code, w.Body)
	}
	var jobCreated map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &jobCreated); err != nil {
		t.Fatal(err)
	}
	jobID := jobCreated["id"].(string)

	// Claim task
	w = diagnosisRequest(s, "POST", "client/claim", created.Token, struct{}{})
	if w.Code != 200 {
		t.Fatalf("claim task: %d %s", w.Code, w.Body)
	}
	var task struct {
		JobID string             `json:"job_id"`
		Run   model.DiagnosisRun `json:"run"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	runID := task.Run.ID

	// 3. Test Materialization: Request authorized log file "storage.log"
	matReq := map[string]interface{}{
		"job_id":  jobID,
		"run_id":  runID,
		"file_id": "storage.log",
		"selection": model.MaterializationSelection{
			Kind: "full",
		},
		"idempotency_key": "mat-key-1",
	}
	w = diagnosisRequest(s, "POST", "client/materializations", created.Token, matReq)
	if w.Code != 200 {
		t.Fatalf("request materialization: %d %s", w.Code, w.Body)
	}
	var manifest model.MaterializationManifest
	if err := json.Unmarshal(w.Body.Bytes(), &manifest); err != nil {
		t.Fatal(err)
	}
	if manifest.MaterializationID == "" || manifest.ContentSHA256 == "" || manifest.ContentSize == 0 {
		t.Fatalf("invalid manifest fields: %+v", manifest)
	}
	if !manifest.Complete || manifest.FileID != "storage.log" {
		t.Fatalf("expected complete full file storage.log, got: %+v", manifest)
	}

	// Test idempotency
	w = diagnosisRequest(s, "POST", "client/materializations", created.Token, matReq)
	if w.Code != 200 {
		t.Fatalf("idempotent materialization request: %d", w.Code)
	}
	var manifest2 model.MaterializationManifest
	_ = json.Unmarshal(w.Body.Bytes(), &manifest2)
	if manifest2.MaterializationID != manifest.MaterializationID {
		t.Fatalf("expected identical materialization ID on idempotency")
	}

	// 4. Test Scope Check: Request unauthorized file "private.log"
	unauthReq := map[string]interface{}{
		"job_id":  jobID,
		"run_id":  runID,
		"file_id": "private.log",
		"selection": model.MaterializationSelection{
			Kind: "full",
		},
	}
	w = diagnosisRequest(s, "POST", "client/materializations", created.Token, unauthReq)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for unauthorized file, got %d", w.Code)
	}

	// 5. Test Materialization Status
	w = diagnosisRequest(s, "GET", "client/materializations/"+manifest.MaterializationID, created.Token, nil)
	if w.Code != 200 {
		t.Fatalf("get materialization status: %d %s", w.Code, w.Body)
	}
	var statusResp struct {
		Status   string                        `json:"status"`
		Manifest model.MaterializationManifest `json:"manifest"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &statusResp); err != nil || statusResp.Status != "ready" {
		t.Fatalf("expected ready status, got: %+v", statusResp)
	}

	// 6. Test Content Download: Full download
	w = diagnosisRequest(s, "GET", "client/materializations/"+manifest.MaterializationID+"/content", created.Token, nil)
	if w.Code != 200 {
		t.Fatalf("download content: %d %s", w.Code, w.Body)
	}
	etag := w.Header().Get("ETag")
	if etag == "" || !strings.Contains(w.Body.String(), "ERROR disk write failed") {
		t.Fatalf("content missing or etag absent: %s", w.Body.String())
	}

	// Test Range Request: Download first 10 bytes
	reqRange := httptest.NewRequest("GET", "/api/diagnosis/client/materializations/"+manifest.MaterializationID+"/content", nil)
	reqRange.Header.Set("Authorization", "Bearer "+created.Token)
	reqRange.Header.Set("Range", "bytes=0-9")
	wRange := httptest.NewRecorder()
	s.handleDiagnosis(wRange, reqRange)
	if wRange.Code != http.StatusPartialContent {
		t.Fatalf("expected 206 Partial Content, got %d %s", wRange.Code, wRange.Body)
	}
	if wRange.Body.Len() != 10 {
		t.Fatalf("expected 10 bytes chunk, got %d", wRange.Body.Len())
	}

	// 7. Test Local Evidence Registration
	evReq := model.LocalEvidenceRegisterRequest{
		JobID:             jobID,
		RunID:             runID,
		MaterializationID: manifest.MaterializationID,
		LocalStartLine:    1,
		LocalEndLine:      1,
		Excerpt:           "ERROR disk write failed",
	}
	w = diagnosisRequest(s, "POST", "client/evidence/register-local", created.Token, evReq)
	if w.Code != 200 {
		t.Fatalf("register local evidence: %d %s", w.Code, w.Body)
	}
	var evResp struct {
		EvidenceID string                 `json:"evidence_id"`
		Verified   bool                   `json:"verified"`
		Evidence   model.DiagnosisEvidence `json:"evidence"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &evResp); err != nil || !evResp.Verified || evResp.EvidenceID == "" {
		t.Fatalf("expected verified evidence, got: %+v", evResp)
	}
	if evResp.Evidence.LineStart != 1 || evResp.Evidence.File != "storage.log" {
		t.Fatalf("incorrect line mapping: %+v", evResp.Evidence)
	}

	// Test Evidence Verification Failure on Tampered Excerpt
	tamperedEvReq := model.LocalEvidenceRegisterRequest{
		JobID:             jobID,
		RunID:             runID,
		MaterializationID: manifest.MaterializationID,
		LocalStartLine:    1,
		LocalEndLine:      1,
		Excerpt:           "completely forged content never in log",
	}
	w = diagnosisRequest(s, "POST", "client/evidence/register-local", created.Token, tamperedEvReq)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unverifiable tampered evidence, got %d", w.Code)
	}

	// 8. Test Analysis Artifact Upload Flow
	prepReq := model.AnalysisArtifactPrepareRequest{
		JobID:     jobID,
		RunID:     runID,
		Filename:  "root_cause_analysis.json",
		FileType:  "json",
		SizeBytes: 1024,
	}
	w = diagnosisRequest(s, "POST", "client/artifacts/prepare", created.Token, prepReq)
	if w.Code != 200 {
		t.Fatalf("prepare artifact: %d %s", w.Code, w.Body)
	}
	var prepResp struct {
		ArtifactID string                 `json:"artifact_id"`
		Artifact   model.AnalysisArtifact `json:"artifact"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &prepResp); err != nil || prepResp.ArtifactID == "" {
		t.Fatal(err)
	}

	// Upload content
	putReq := httptest.NewRequest("PUT", "/api/diagnosis/client/artifacts/"+prepResp.ArtifactID+"/content", strings.NewReader(`{"status":"anomaly detected"}`))
	putReq.Header.Set("Authorization", "Bearer "+created.Token)
	wPut := httptest.NewRecorder()
	s.handleDiagnosis(wPut, putReq)
	if wPut.Code != 200 {
		t.Fatalf("upload artifact content: %d %s", wPut.Code, wPut.Body)
	}

	// Finalize artifact
	finReq := map[string]string{
		"job_id": jobID,
		"run_id": runID,
	}
	w = diagnosisRequest(s, "POST", "client/artifacts/"+prepResp.ArtifactID+"/finalize", created.Token, finReq)
	if w.Code != 200 {
		t.Fatalf("finalize artifact: %d %s", w.Code, w.Body)
	}

	// 9. Test Cleanup Status Report
	cleanReq := model.CleanupStatusReport{
		RuntimeID:           created.Runtime.ID,
		JobID:               jobID,
		IssueID:             task.Run.IssueID,
		RunID:               runID,
		ExecutionInstanceID: "exec-inst-1234",
		Status:              "cleaned",
		CleanedAt:           time.Now().UTC(),
	}
	w = diagnosisRequest(s, "POST", "client/cleanup-status", created.Token, cleanReq)
	if w.Code != 200 {
		t.Fatalf("report cleanup status: %d %s", w.Code, w.Body)
	}

	// Verify persistence in Job
	jobLatest, err := s.store.GetDiagnosis(jobID)
	if err != nil {
		t.Fatal(err)
	}
	var runChecked *model.DiagnosisRun
	for _, r := range jobLatest.Runs {
		if r.ID == runID {
			runChecked = &r
			break
		}
	}
	if runChecked == nil || runChecked.CleanupStatus != "cleaned" || runChecked.ExecutionInstanceID != "exec-inst-1234" {
		t.Fatalf("cleanup status not recorded properly: %+v", runChecked)
	}
}

func TestLineWindowMaterializationAndLineMapping(t *testing.T) {
	s, symptom := diagnosisServer(t)

	// Overwrite storage.log with 5 distinct lines
	archive, err := s.store.GetArchive("archive")
	if err != nil {
		t.Fatal(err)
	}
	multiLines := "line 1: header\nline 2: first error\nline 3: second warning\nline 4: critical failure\nline 5: footer\n"
	_ = os.WriteFile(filepath.Join(archive.ExtractPath, "storage.log"), []byte(multiLines), 0600)

	// Provision runtime
	w := diagnosisRequest(s, "POST", "runtimes", "admin-token", map[string]string{"name": "LineWindow Test Runtime"})
	var created struct {
		Runtime model.DiagnosisRuntime `json:"runtime"`
		Token   string                 `json:"token"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	// Approve runtime
	_ = diagnosisRequest(s, "PUT", "runtimes/"+created.Runtime.ID, "admin-token", map[string]bool{"approved": true})

	// Register runtime capability
	regPayload := map[string]interface{}{
		"platform":       "linux/amd64",
		"client_version": "v1.0.0",
		"agents": []model.DiagnosisCapability{
			{ID: "cmd", Name: "Command", Kind: "command", Available: true},
		},
	}
	_ = diagnosisRequest(s, "POST", "client/register", created.Token, regPayload)

	// Configure
	diagCfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "expert", Name: "Expert", Executor: "remote", ExecutorID: "cmd", RuntimeIDs: []string{created.Runtime.ID}, Instructions: "inspect storage"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "storage", AgentID: "expert"},
		},
		SREAgentID: "expert",
	}
	_ = s.store.SaveDiagnosisConfig(diagCfg)

	// Create job & claim
	w = diagnosisRequest(s, "POST", "jobs", "admin-token", map[string]interface{}{
		"archive_id": "archive",
		"symptom":    symptom,
		"priority":   1,
	})
	if w.Code != 201 {
		t.Fatalf("create job failed: %d %s", w.Code, w.Body)
	}
	var jobCreated map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &jobCreated)
	jobID := jobCreated["id"].(string)

	w = diagnosisRequest(s, "POST", "client/claim", created.Token, struct{}{})
	if w.Code != 200 {
		t.Fatalf("claim failed: %d %s", w.Code, w.Body)
	}
	var task diagnosis.Task
	if err := json.Unmarshal(w.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	if task.Run.ID == "" {
		t.Fatalf("empty task run ID: %s", w.Body)
	}

	// Request line window: lines 2 to 4
	matReq := map[string]interface{}{
		"job_id":  jobID,
		"run_id":  task.Run.ID,
		"file_id": "storage.log",
		"selection": model.MaterializationSelection{
			Kind:      "line_window",
			StartLine: 2,
			EndLine:   4,
		},
	}
	w = diagnosisRequest(s, "POST", "client/materializations", created.Token, matReq)
	if w.Code != 200 {
		t.Fatalf("request line window: %d %s", w.Code, w.Body)
	}
	var manifest model.MaterializationManifest
	_ = json.Unmarshal(w.Body.Bytes(), &manifest)

	if manifest.Complete {
		t.Fatalf("expected partial window, got complete=true")
	}
	if manifest.Selection.StartLine != 2 || manifest.Selection.EndLine != 4 {
		t.Fatalf("selection range mismatch: %+v", manifest.Selection)
	}

	// Download slice
	w = diagnosisRequest(s, "GET", "client/materializations/"+manifest.MaterializationID+"/content", created.Token, nil)
	if w.Code != 200 {
		t.Fatalf("download slice: %d %s", w.Code, w.Body)
	}
	expectedSlice := "line 2: first error\nline 3: second warning\nline 4: critical failure"
	if strings.TrimSpace(w.Body.String()) != expectedSlice {
		t.Fatalf("slice content mismatch, expected %q, got %q", expectedSlice, w.Body.String())
	}

	// Register evidence referencing local lines 1 to 2 of the slice (which corresponds to physical lines 2 to 3)
	evReq := model.LocalEvidenceRegisterRequest{
		JobID:             jobID,
		RunID:             task.Run.ID,
		MaterializationID: manifest.MaterializationID,
		LocalStartLine:    1,
		LocalEndLine:      2,
		Excerpt:           "line 2: first error\nline 3: second warning",
	}
	w = diagnosisRequest(s, "POST", "client/evidence/register-local", created.Token, evReq)
	if w.Code != 200 {
		t.Fatalf("register local slice evidence: %d %s", w.Code, w.Body)
	}
	var evResp struct {
		Evidence model.DiagnosisEvidence `json:"evidence"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &evResp)

	if evResp.Evidence.LineStart != 2 || evResp.Evidence.LineEnd != 3 {
		t.Fatalf("expected remapped physical lines 2..3, got %d..%d", evResp.Evidence.LineStart, evResp.Evidence.LineEnd)
	}
}

