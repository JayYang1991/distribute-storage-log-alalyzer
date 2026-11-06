package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestDiagnosisMaterializationAndLocalEvidence(t *testing.T) {
	s, symptom := diagnosisServer(t)

	// 1. Provision runtime
	created := seedLegacyRuntime(t, s, "Host Native Runtime")

	// Approve runtime
	w := diagnosisRequest(s, "PUT", "runtimes/"+created.Runtime.ID, "admin-token", map[string]bool{"approved": true})
	if w.Code != 200 {
		t.Fatalf("approve runtime: %d %s", w.Code, w.Body)
	}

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
		EvidenceID string                  `json:"evidence_id"`
		Verified   bool                    `json:"verified"`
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
	created := seedLegacyRuntime(t, s, "LineWindow Test Runtime")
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
	w := diagnosisRequest(s, "POST", "jobs", "admin-token", map[string]interface{}{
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

	// Register evidence using physical line numbers (2..3) directly on partial slice
	physEvReq := model.LocalEvidenceRegisterRequest{
		JobID:             jobID,
		RunID:             task.Run.ID,
		MaterializationID: manifest.MaterializationID,
		LocalStartLine:    2,
		LocalEndLine:      3,
		Excerpt:           "line 2: first error\nline 3: second warning",
	}
	w = diagnosisRequest(s, "POST", "client/evidence/register-local", created.Token, physEvReq)
	if w.Code != 200 {
		t.Fatalf("register local evidence using physical lines on slice failed: %d %s", w.Code, w.Body)
	}
	var physEvResp struct {
		Evidence model.DiagnosisEvidence `json:"evidence"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &physEvResp)
	if physEvResp.Evidence.LineStart != 2 || physEvResp.Evidence.LineEnd != 3 {
		t.Fatalf("expected physical lines 2..3, got %d..%d", physEvResp.Evidence.LineStart, physEvResp.Evidence.LineEnd)
	}

	// Register evidence by file path instead of MaterializationID
	fileEvReq := model.LocalEvidenceRegisterRequest{
		JobID:             jobID,
		RunID:             task.Run.ID,
		MaterializationID: "storage.log",
		LocalStartLine:    1,
		LocalEndLine:      2,
		Excerpt:           "line 2: first error\nline 3: second warning",
	}
	w = diagnosisRequest(s, "POST", "client/evidence/register-local", created.Token, fileEvReq)
	if w.Code != 200 {
		t.Fatalf("register local evidence using file path failed: %d %s", w.Code, w.Body)
	}
}

func TestReviewHostNativeAuthorization(t *testing.T) {
	s, symptom := diagnosisServer(t)

	// 1. Provision and register Runtime A
	createdA := seedLegacyRuntime(t, s, "Runtime A")
	diagnosisRequest(s, "PUT", "runtimes/"+createdA.Runtime.ID, "admin-token", map[string]bool{"approved": true})

	regPayloadA := map[string]interface{}{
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
	diagnosisRequest(s, "POST", "client/register", createdA.Token, regPayloadA)

	// 2. Provision and register Runtime B
	createdB := seedLegacyRuntime(t, s, "Runtime B")
	diagnosisRequest(s, "PUT", "runtimes/"+createdB.Runtime.ID, "admin-token", map[string]bool{"approved": true})
	diagnosisRequest(s, "POST", "client/register", createdB.Token, regPayloadA)

	// 3. Bind agent and create diagnosis job
	diagCfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "expert", Name: "Storage Expert", Executor: "remote", ExecutorID: "cmd-exec", RuntimeIDs: []string{createdA.Runtime.ID}, Instructions: "inspect storage"},
		},
		Bindings: []model.DiagnosisBinding{
			{
				Component: "storage",
				AgentID:   "expert",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"*.log"},
				},
			},
		},
		SREAgentID: "expert",
	}
	_ = s.store.SaveDiagnosisConfig(diagCfg)

	wJob := diagnosisRequest(s, "POST", "jobs", "admin-token", map[string]interface{}{
		"archive_id": "archive",
		"symptom":    symptom,
		"priority":   1,
	})
	if wJob.Code != 201 {
		t.Fatalf("create job: %d %s", wJob.Code, wJob.Body)
	}
	var jobCreated map[string]interface{}
	_ = json.Unmarshal(wJob.Body.Bytes(), &jobCreated)
	jobID := jobCreated["id"].(string)

	// Claim task with Runtime A
	wClaim := diagnosisRequest(s, "POST", "client/claim", createdA.Token, struct{}{})
	if wClaim.Code != 200 {
		t.Fatalf("claim: %d %s", wClaim.Code, wClaim.Body)
	}
	var task struct {
		JobID string             `json:"job_id"`
		Run   model.DiagnosisRun `json:"run"`
	}
	_ = json.Unmarshal(wClaim.Body.Bytes(), &task)
	runID := task.Run.ID

	// Create materialization with Runtime A
	matReq := map[string]interface{}{
		"job_id":          jobID,
		"run_id":          runID,
		"file_id":         "storage.log",
		"selection":       model.MaterializationSelection{Kind: "full"},
		"idempotency_key": "idemp-auth-1",
	}
	wMat := diagnosisRequest(s, "POST", "client/materializations", createdA.Token, matReq)
	if wMat.Code != 200 {
		t.Fatalf("create materialization: %d %s", wMat.Code, wMat.Body)
	}
	var manifest model.MaterializationManifest
	_ = json.Unmarshal(wMat.Body.Bytes(), &manifest)

	// Test Idempotency Conflict: same idempotency key with different selection
	matReqConflict := map[string]interface{}{
		"job_id":          jobID,
		"run_id":          runID,
		"file_id":         "storage.log",
		"selection":       model.MaterializationSelection{Kind: "line_window", StartLine: 1, EndLine: 5},
		"idempotency_key": "idemp-auth-1",
	}
	wConflict := diagnosisRequest(s, "POST", "client/materializations", createdA.Token, matReqConflict)
	if wConflict.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict for different params with same idempotency key, got %d", wConflict.Code)
	}

	// Now simulate Run A failure and expired lease
	_ = s.store.UpdateDiagnosis(jobID, func(job *model.DiagnosisJob) error {
		for idx := range job.Runs {
			if job.Runs[idx].ID == runID {
				job.Runs[idx].Status = "failed"
				job.Runs[idx].LeaseUntil = time.Now().UTC().Add(-10 * time.Minute)
				break
			}
		}
		return nil
	})

	// 4. Test R4: Inactive/failed/expired Run downloading content must be rejected (403)
	wDl := diagnosisRequest(s, "GET", "client/materializations/"+manifest.MaterializationID+"/content", createdA.Token, nil)
	if wDl.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for download on failed/expired run, got %d %s", wDl.Code, wDl.Body)
	}

	// 5. Test R4: Inactive/failed/expired Run registering evidence must be rejected (403)
	evReq := model.LocalEvidenceRegisterRequest{
		JobID:             jobID,
		RunID:             runID,
		MaterializationID: manifest.MaterializationID,
		LocalStartLine:    1,
		LocalEndLine:      1,
		Excerpt:           "storage node online",
	}
	wEv := diagnosisRequest(s, "POST", "client/evidence/register-local", createdA.Token, evReq)
	if wEv.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for evidence registration on failed/expired run, got %d %s", wEv.Code, wEv.Body)
	}

	// 6. Test R5: Runtime B attempting to operate on Runtime A's Run / Artifacts must be rejected (403)
	prepReq := model.AnalysisArtifactPrepareRequest{
		JobID:     jobID,
		RunID:     runID,
		Filename:  "cross_runtime_exploit.json",
		FileType:  "json",
		SizeBytes: 1024,
	}
	wCrossPrep := diagnosisRequest(s, "POST", "client/artifacts/prepare", createdB.Token, prepReq)
	if wCrossPrep.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for cross-runtime artifact prepare, got %d %s", wCrossPrep.Code, wCrossPrep.Body)
	}

	// 7. Test R5: Runtime B attempting to report cleanup-status on Runtime A's Run must be rejected (403)
	cleanReport := model.CleanupStatusReport{
		RuntimeID:           createdB.Runtime.ID,
		JobID:               jobID,
		RunID:               runID,
		ExecutionInstanceID: "inst-b-exploit",
		Status:              "cleaned",
	}
	wCrossClean := diagnosisRequest(s, "POST", "client/cleanup-status", createdB.Token, cleanReport)
	if wCrossClean.Code != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for cross-runtime cleanup status report, got %d %s", wCrossClean.Code, wCrossClean.Body)
	}

	// 8. Test Invalid cleanup status string rejected (400)
	badCleanReport := model.CleanupStatusReport{
		RuntimeID:           createdA.Runtime.ID,
		JobID:               jobID,
		RunID:               runID,
		ExecutionInstanceID: "inst-a",
		Status:              "bogus_status",
	}
	wBadClean := diagnosisRequest(s, "POST", "client/cleanup-status", createdA.Token, badCleanReport)
	if wBadClean.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 Bad Request for invalid cleanup status, got %d %s", wBadClean.Code, wBadClean.Body)
	}
}

func TestRemoteMaterializationLineWindowHonorsRequestedCount(t *testing.T) {
	s, _ := diagnosisServer(t)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("limit") != "1500" || r.URL.Query().Get("start_line") != "200" {
			t.Errorf("wrong worker window: %s", r.URL.RawQuery)
		}
		lines := make([]string, 1500)
		for i := range lines {
			lines[i] = fmt.Sprintf("line %d", 200+i)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"lines": lines, "has_more": true})
	}))
	defer remote.Close()
	host, port, _ := net.SplitHostPort(strings.TrimPrefix(remote.URL, "http://"))
	n, _ := strconv.Atoi(port)
	a := &model.LogArchive{StorageNodeID: "worker", StorageNodeIP: host, StorageNodePort: n}
	lines, more, err := s.readDiagnosisLineWindow(context.Background(), a, "storage.log", 200, 1500)
	if err != nil || !more || len(lines) != 1500 || lines[1499] != "line 1699" {
		t.Fatalf("truncated remote window: %d %t %v", len(lines), more, err)
	}
}

func TestEvidenceWindowClampingAndCRLFAutoSnap(t *testing.T) {
	s, _ := diagnosisServer(t)

	// Set up an archive with CRLF line endings
	arcDir := t.TempDir()
	logPath := filepath.Join(arcDir, "crlf_storage.log")
	var logContent strings.Builder
	for i := 1; i <= 200; i++ {
		logContent.WriteString(fmt.Sprintf("2026-11-05 line %03d: disk sector check ok\r\n", i))
	}
	logContent.WriteString("2026-11-05 line 201: CRITICAL disk failure sector 9999\r\n")
	for i := 202; i <= 300; i++ {
		logContent.WriteString(fmt.Sprintf("2026-11-05 line %03d: recovery ongoing\r\n", i))
	}
	if err := os.WriteFile(logPath, []byte(logContent.String()), 0600); err != nil {
		t.Fatal(err)
	}

	arc := &model.LogArchive{
		ID:          "arc-crlf",
		Filename:    "crlf.tar.gz",
		ExtractPath: arcDir,
		Status:      "ready",
	}
	_ = s.store.SaveArchive(arc)

	created := seedLegacyRuntime(t, s, "CRLF Runtime")
	w := diagnosisRequest(s, "PUT", "runtimes/"+created.Runtime.ID, "admin-token", map[string]bool{"approved": true})
	if w.Code != 200 {
		t.Fatalf("approve: %d", w.Code)
	}
	_ = diagnosisRequest(s, "POST", "client/register", created.Token, map[string]interface{}{
		"platform":       "linux/amd64",
		"client_version": "v1.0.0",
		"agents": []model.DiagnosisCapability{
			{ID: "crlf-exec", Name: "Exec", Kind: "command", Available: true},
		},
		"host_capability": &model.HostExecutionCapability{
			HostNative: true, OS: "linux", Arch: "amd64",
		},
	})
	diagCfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "crlf-agent", Name: "Agent", Executor: "remote", ExecutorID: "crlf-exec", RuntimeIDs: []string{created.Runtime.ID}, Instructions: "inspect crlf logs"},
		},
		Bindings: []model.DiagnosisBinding{
			{
				Component: "General",
				AgentID:   "crlf-agent",
				FileAccess: &model.ComponentFileAccess{
					Mode:    "custom",
					Include: []string{"**"},
				},
			},
		},
		SREAgentID: "crlf-agent",
	}
	_ = s.store.SaveDiagnosisConfig(diagCfg)

	wJob := diagnosisRequest(s, "POST", "jobs", "admin-token", map[string]interface{}{
		"archive_id": "arc-crlf",
		"symptom":    "disk fail",
	})
	if wJob.Code != 201 {
		t.Fatalf("create job: %d %s", wJob.Code, wJob.Body)
	}
	var jobCreated map[string]interface{}
	_ = json.Unmarshal(wJob.Body.Bytes(), &jobCreated)
	jobID := jobCreated["id"].(string)

	wClaim := diagnosisRequest(s, "POST", "client/claim", created.Token, struct{}{})
	if wClaim.Code != 200 {
		t.Fatalf("claim: %d %s", wClaim.Code, wClaim.Body)
	}
	var task struct {
		JobID string             `json:"job_id"`
		Run   model.DiagnosisRun `json:"run"`
	}
	_ = json.Unmarshal(wClaim.Body.Bytes(), &task)

	// Materialize partial line_window (1..50)
	wMat := diagnosisRequest(s, "POST", "client/materializations", created.Token, map[string]interface{}{
		"job_id":          jobID,
		"run_id":          task.Run.ID,
		"file_id":         "crlf_storage.log",
		"selection":       model.MaterializationSelection{Kind: "line_window", StartLine: 1, EndLine: 50},
		"idempotency_key": "crlf-mat-1",
	})
	if wMat.Code != 200 {
		t.Fatalf("mat: %d %s", wMat.Code, wMat.Body)
	}
	var manifest model.MaterializationManifest
	_ = json.Unmarshal(wMat.Body.Bytes(), &manifest)

	// 1. Test window clamping: agent passes start_line=1, end_line=150 (>100 lines)
	wEvClamp := diagnosisRequest(s, "POST", "client/evidence/register-local", created.Token, model.LocalEvidenceRegisterRequest{
		JobID:             jobID,
		RunID:             task.Run.ID,
		MaterializationID: manifest.MaterializationID,
		LocalStartLine:    1,
		LocalEndLine:      150,
	})
	if wEvClamp.Code != 200 {
		t.Fatalf("expected 200 with auto-clamping, got %d %s", wEvClamp.Code, wEvClamp.Body)
	}
	var clampResp struct {
		Evidence model.DiagnosisEvidence `json:"evidence"`
	}
	_ = json.Unmarshal(wEvClamp.Body.Bytes(), &clampResp)
	if clampResp.Evidence.LineEnd-clampResp.Evidence.LineStart+1 > 100 {
		t.Fatalf("evidence window was not clamped: start=%d end=%d", clampResp.Evidence.LineStart, clampResp.Evidence.LineEnd)
	}

	// 2. Test Tier 3 CRLF Auto-Snap on physical source file when slice only covers 1..50 but excerpt is at line 201
	wEvSnap := diagnosisRequest(s, "POST", "client/evidence/register-local", created.Token, model.LocalEvidenceRegisterRequest{
		JobID:             jobID,
		RunID:             task.Run.ID,
		MaterializationID: manifest.MaterializationID,
		LocalStartLine:    999, // Out of bounds for slice (which only has 50 lines)
		LocalEndLine:      1000,
		Excerpt:           "CRITICAL disk failure sector 9999", // Normal \n excerpt against CRLF file
	})
	if wEvSnap.Code != 200 {
		t.Fatalf("expected 200 for Tier 3 physical CRLF auto-snap, got %d %s", wEvSnap.Code, wEvSnap.Body)
	}
	var snapResp struct {
		Evidence model.DiagnosisEvidence `json:"evidence"`
	}
	_ = json.Unmarshal(wEvSnap.Body.Bytes(), &snapResp)
	if snapResp.Evidence.LineStart != 201 {
		t.Fatalf("expected snapped line 201, got %d (content: %s)", snapResp.Evidence.LineStart, snapResp.Evidence.Content)
	}
}

func TestDiagnosisCompleteInlineEvidence(t *testing.T) {
	s, symptomID := diagnosisServer(t)
	created := seedLegacyRuntime(t, s, "Inline Evidence Runtime")

	w := diagnosisRequest(s, "PUT", "runtimes/"+created.Runtime.ID, "admin-token", map[string]bool{"approved": true})
	if w.Code != 200 {
		t.Fatalf("approve runtime: %d %s", w.Code, w.Body)
	}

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

	diagCfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "expert", Name: "Storage Expert", Executor: "remote", ExecutorID: "cmd-exec", RuntimeIDs: []string{created.Runtime.ID}, Instructions: "inspect storage"},
		},
		Bindings: []model.DiagnosisBinding{
			{
				Component: "storage",
				AgentID:   "expert",
			},
		},
		SREAgentID: "expert",
	}
	if err := s.store.SaveDiagnosisConfig(diagCfg); err != nil {
		t.Fatal(err)
	}

	jobResp := diagnosisRequest(s, "POST", "jobs", "admin-token", map[string]interface{}{
		"archive_id": "archive",
		"symptom":    symptomID,
		"priority":   1,
	})
	if jobResp.Code != 201 {
		t.Fatalf("create job: %d %s", jobResp.Code, jobResp.Body)
	}
	var jobCreated map[string]interface{}
	if err := json.Unmarshal(jobResp.Body.Bytes(), &jobCreated); err != nil {
		t.Fatal(err)
	}
	jobID := jobCreated["id"].(string)

	// Claim task
	claimResp := diagnosisRequest(s, "POST", "client/claim", created.Token, struct{}{})
	if claimResp.Code != 200 {
		t.Fatalf("claim: %d %s", claimResp.Code, claimResp.Body)
	}
	var task struct {
		JobID string `json:"job_id"`
		Run   struct {
			ID string `json:"id"`
		} `json:"run"`
	}
	_ = json.Unmarshal(claimResp.Body.Bytes(), &task)

	// 1. Materialize a log file
	matResp := diagnosisRequest(s, "POST", "client/materializations", created.Token, map[string]interface{}{
		"job_id":  jobID,
		"run_id":  task.Run.ID,
		"file_id": "storage.log",
		"selection": map[string]interface{}{
			"kind":       "line_window",
			"start_line": 1,
			"end_line":   50,
		},
	})
	if matResp.Code != 200 {
		t.Fatalf("materialize: %d %s", matResp.Code, matResp.Body)
	}
	var manifest model.MaterializationManifest
	_ = json.Unmarshal(matResp.Body.Bytes(), &manifest)

	// 2. Test Invalid Inline Evidence (line number out of bounds)
	invalidResult := model.DiagnosisFinding{
		Summary:        "Test inline invalid",
		Verdict:        "supported",
		Report:         "analysis report",
		Memory:         "memory record",
		WorkflowAction: "complete",
		RegisterEvidences: []model.LocalEvidenceRegisterItem{
			{
				MaterializationID: manifest.MaterializationID,
				StartLine:         999999,
				EndLine:           999999,
			},
		},
	}
	compErrResp := diagnosisRequest(s, "POST", "client/complete", created.Token, map[string]interface{}{
		"job_id": task.JobID,
		"run_id": task.Run.ID,
		"result": invalidResult,
	})
	if compErrResp.Code != 400 || !strings.Contains(compErrResp.Body.String(), "【证据登记校验未通过】") {
		t.Fatalf("expected 400 with 证据登记校验未通过, got %d: %s", compErrResp.Code, compErrResp.Body.String())
	}

	// 3. Test Valid Inline Evidence
	validResult := model.DiagnosisFinding{
		Summary:        "Test inline valid",
		Verdict:        "supported",
		Report:         "analysis report with evidence",
		Memory:         "memory record",
		WorkflowAction: "complete",
		RegisterEvidences: []model.LocalEvidenceRegisterItem{
			{
				MaterializationID: manifest.MaterializationID,
				StartLine:         1,
				EndLine:           1,
			},
		},
	}
	compOkResp := diagnosisRequest(s, "POST", "client/complete", created.Token, map[string]interface{}{
		"job_id": task.JobID,
		"run_id": task.Run.ID,
		"result": validResult,
	})
	if compOkResp.Code != 200 {
		t.Fatalf("expected 200 for valid inline evidence, got %d: %s", compOkResp.Code, compOkResp.Body.String())
	}

	// Verify job.Evidence in store
	updatedJob, err := s.store.GetDiagnosis(jobID)
	if err != nil {
		t.Fatalf("get diagnosis: %v", err)
	}
	if len(updatedJob.Evidence) == 0 {
		t.Fatalf("expected at least 1 registered evidence in job, got 0")
	}
	lastEv := updatedJob.Evidence[len(updatedJob.Evidence)-1]
	if lastEv.LineStart != 1 || lastEv.LineEnd != 1 {
		t.Fatalf("expected line 1..1, got %d..%d", lastEv.LineStart, lastEv.LineEnd)
	}
}
