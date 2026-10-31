package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestBuiltinAgent_ModelGroupRoutingAndRunMetadata(t *testing.T) {
	s, _ := diagnosisServer(t)

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fmt.Fprint(w, "{}")
			return
		}
		answer := `{"result":{"summary":"检查完成","verdict":"insufficient","unknowns":["未发现核心异常"],"memory":"check done"}}`
		payload, _ := json.Marshal(map[string]interface{}{
			"choices": []map[string]interface{}{{"delta": map[string]string{"content": answer}}},
			"usage": map[string]interface{}{
				"prompt_tokens":     15,
				"completion_tokens": 15,
				"total_tokens":      30,
			},
		})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
	}))
	defer mockServer.Close()

	enabledTrue := true
	aiCfg := model.AIConfig{
		Enabled:       true,
		ActiveModelID: "default-model",
		Models: []model.AIModelProfile{
			{ID: "default-model", Name: "Default Global Model", Provider: "openai", BaseURL: mockServer.URL, Model: "m-global", Enabled: &enabledTrue},
			{ID: "group-model-1", Name: "Fast Model 1", Group: "fast-tier", Provider: "openai", BaseURL: mockServer.URL, Model: "m-fast-1", Enabled: &enabledTrue},
			{ID: "group-model-2", Name: "Fast Model 2", Group: "fast-tier", Provider: "openai", BaseURL: mockServer.URL, Model: "m-fast-2", Enabled: &enabledTrue},
		},
	}
	aiCfg.SyncActiveFields()
	if err := s.store.SaveAIConfig(&aiCfg); err != nil {
		t.Fatalf("failed saving AI config: %v", err)
	}

	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{
				ID:           "sre-lead",
				Name:         "SRE Leader",
				Instructions: "synthesis",
				Executor:     "builtin",
			},
			{
				ID:           "fast-worker",
				Name:         "Fast Worker Agent",
				Instructions: "quick check",
				Executor:     "builtin",
				ModelGroup:   "fast-tier",
			},
		},
		SREAgentID: "sre-lead",
		Bindings: []model.DiagnosisBinding{
			{Component: "storage", AgentID: "fast-worker"},
		},
	}

	job, err := diagnosis.NewJob("admin", "archive", "storage latency spike", cfg)
	if err != nil {
		t.Fatalf("failed creating diagnosis job: %v", err)
	}
	if err := s.store.CreateDiagnosis(job); err != nil {
		t.Fatalf("failed saving job: %v", err)
	}

	// 认领任务并执行
	task, err := s.claimDiagnosis("builtin/0")
	if err != nil {
		t.Fatalf("claim error: %v", err)
	}
	if task == nil {
		t.Fatalf("expected claimable task")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	s.executeDiagnosis(ctx, *task)

	updatedJob, err := s.store.GetDiagnosis(job.ID)
	if err != nil {
		t.Fatalf("failed retrieving updated job: %v", err)
	}

	var targetRun *model.DiagnosisRun
	for idx := range updatedJob.Runs {
		if updatedJob.Runs[idx].ID == task.Run.ID {
			targetRun = &updatedJob.Runs[idx]
			break
		}
	}

	if targetRun == nil {
		t.Fatalf("target run not found in updated job")
	}

	if task.Agent.ID == "fast-worker" {
		if targetRun.ResolvedModelID != "group-model-1" && targetRun.ResolvedModelID != "group-model-2" {
			t.Fatalf("expected run resolved model to be from fast-tier (group-model-1 or group-model-2), got %q", targetRun.ResolvedModelID)
		}
	}
}
