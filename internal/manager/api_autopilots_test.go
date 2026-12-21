package manager

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestAutopilotsCRUDWebhookConcurrencyAndScheduler(t *testing.T) {
	s, _ := diagnosisServer(t)

	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "sre", Name: "SRE", Executor: "builtin", Instructions: "coord"},
			{ID: "worker1", Name: "Worker1", Executor: "builtin", Instructions: "check"},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Ops Squad", MemberIDs: []string{"sre", "worker1"}, LeaderAgentID: "sre"},
		},
		SREAgentID: "sre",
	}
	if w := skillAPIRequest(s, "PUT", "config", "admin-token", cfg); w.Code != 200 {
		t.Fatalf("seed config: %d %s", w.Code, w.Body)
	}

	// Create autopilot with cron + webhook enabled.
	w := skillAPIRequest(s, "POST", "autopilots", "admin-token", map[string]interface{}{
		"name":                "Daily Health",
		"target_kind":         "squad",
		"squad_id":            "sq1",
		"title_template":      "[巡检] {{autopilot}} {{source}}",
		"runbook":             "Inspect cluster errors",
		"schedule_cron":       "0 9 * * *",
		"timezone":            "UTC",
		"webhook_enabled":     true,
		"max_concurrent_runs": 1,
	})
	if w.Code != http.StatusCreated {
		t.Fatalf("create autopilot: %d %s", w.Code, w.Body)
	}
	var created autopilotResponse
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil {
		t.Fatalf("decode created: %v", err)
	}
	if created.ID == "" || created.WebhookSecret == "" || !created.WebhookSecretConfigured {
		t.Fatalf("expected secret revealed on create: %+v", created)
	}
	plainSecret := created.WebhookSecret

	// GET must mask the webhook secret.
	wGet := skillAPIRequest(s, "GET", "autopilots/"+created.ID, "admin-token", nil)
	if wGet.Code != http.StatusOK {
		t.Fatalf("get autopilot: %d %s", wGet.Code, wGet.Body)
	}
	var masked autopilotResponse
	_ = json.Unmarshal(wGet.Body.Bytes(), &masked)
	if masked.WebhookSecret != "" || !masked.WebhookSecretConfigured {
		t.Fatalf("expected secret masked on GET: %+v", masked)
	}

	// Webhook with wrong secret must return 401.
	badReq := httptest.NewRequest(http.MethodPost, "/api/diagnosis/autopilot-webhooks/"+created.ID, bytes.NewBufferString(`{"alert":"disk"}`))
	badReq.Header.Set("X-Autopilot-Secret", "wrong-secret")
	badW := httptest.NewRecorder()
	s.handleDiagnosis(badW, badReq)
	if badW.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad secret, got %d", badW.Code)
	}

	// Webhook with valid HMAC signature triggers a job.
	payload := []byte(`{"alert":"slow osd"}`)
	mac := hmac.New(sha256.New, []byte(plainSecret))
	mac.Write(payload)
	sig := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	whReq := httptest.NewRequest(http.MethodPost, "/api/diagnosis/autopilot-webhooks/"+created.ID, bytes.NewReader(payload))
	whReq.Header.Set("X-Hub-Signature-256", sig)
	whW := httptest.NewRecorder()
	s.handleDiagnosis(whW, whReq)
	if whW.Code != http.StatusAccepted {
		t.Fatalf("expected 202 for valid HMAC webhook, got %d %s", whW.Code, whW.Body)
	}
	var whResp struct {
		OK    bool               `json:"ok"`
		JobID string             `json:"job_id"`
		Run   model.AutopilotRun `json:"run"`
	}
	_ = json.Unmarshal(whW.Body.Bytes(), &whResp)
	if whResp.JobID == "" || whResp.Run.TriggerSource != "webhook" {
		t.Fatalf("unexpected webhook resp: %+v", whResp)
	}

	// Concurrency cap (max_concurrent_runs=1) must skip a second trigger while active.
	wSkip := skillAPIRequest(s, "POST", "autopilots/"+created.ID+"/trigger", "admin-token", nil)
	if wSkip.Code != http.StatusConflict {
		t.Fatalf("expected 409 skip when at concurrency limit, got %d %s", wSkip.Code, wSkip.Body)
	}

	// Verify job sync marks autopilot run done when job completes.
	job, err := s.store.GetDiagnosis(whResp.JobID)
	if err != nil {
		t.Fatalf("GetDiagnosis: %v", err)
	}
	job.Issues[0].Status = "done"
	s.syncAutopilotRunForJob(job)
	runs, err := s.store.ListAutopilotRuns(created.ID, 10)
	if err != nil || len(runs) != 2 {
		t.Fatalf("expected 2 runs, got len=%d err=%v", len(runs), err)
	}
	foundDone, foundSkipped := false, false
	for _, r := range runs {
		if r.Status == "done" {
			foundDone = true
		}
		if r.Status == "skipped" {
			foundSkipped = true
		}
	}
	if !foundDone || !foundSkipped {
		t.Fatalf("expected done and skipped runs, got %+v", runs)
	}

	// Force NextRunAt into the past and verify scheduler triggers once.
	past := time.Now().UTC().Add(-2 * time.Minute)
	if err := s.store.UpdateAutopilot(created.ID, func(ap *model.Autopilot) error {
		ap.NextRunAt = past
		return nil
	}); err != nil {
		t.Fatalf("UpdateAutopilot: %v", err)
	}
	// Mark first job done in store so concurrency cap allows the cron run.
	_ = s.store.UpdateDiagnosis(whResp.JobID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "done"
		return nil
	})
	s.runDueAutopilots(context.Background(), time.Now().UTC())
	runsAfter, _ := s.store.ListAutopilotRuns(created.ID, 10)
	if len(runsAfter) != 3 {
		t.Fatalf("expected scheduler to create 3rd run, got %d", len(runsAfter))
	}

	// Rotate secret returns new secret.
	wRot := skillAPIRequest(s, "POST", "autopilots/"+created.ID+"/rotate-secret", "admin-token", nil)
	if wRot.Code != http.StatusOK {
		t.Fatalf("rotate secret: %d %s", wRot.Code, wRot.Body)
	}
	var rotated autopilotResponse
	_ = json.Unmarshal(wRot.Body.Bytes(), &rotated)
	if rotated.WebhookSecret == "" || rotated.WebhookSecret == plainSecret {
		t.Fatalf("expected new rotated secret")
	}

	// Toggle off.
	wTog := skillAPIRequest(s, "POST", "autopilots/"+created.ID+"/toggle", "admin-token", map[string]bool{"enabled": false})
	if wTog.Code != http.StatusOK {
		t.Fatalf("toggle off: %d %s", wTog.Code, wTog.Body)
	}

	// Delete.
	wDel := skillAPIRequest(s, "DELETE", "autopilots/"+created.ID, "admin-token", nil)
	if wDel.Code != http.StatusOK {
		t.Fatalf("delete autopilot: %d %s", wDel.Code, wDel.Body)
	}
}
