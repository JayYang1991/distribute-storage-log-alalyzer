package manager

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/diagnosisclient"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSquadArchiveToolsAndMaterialization(t *testing.T) {
	s, _ := squadServer(t)
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Bindings = []model.DiagnosisBinding{{Component: "storage", AgentID: "worker", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"storage.log"}}}, {Component: "leader", AgentID: "leader", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"private.log"}}}}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{"squad_id": "delivery", "title": "inspect logs", "archive_id": "archive"})
	var job model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &job) != nil || job.ArchiveID != "archive" {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	// Bypass the acceptance-planning turn to exercise one real dispatched member.
	if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error { j.Acceptance = nil; return nil }); err != nil {
		t.Fatal(err)
	}
	lead, err := s.claimDiagnosis("squad-runtime")
	if err != nil || lead == nil {
		t.Fatal("no leader task", err)
	}
	if diagnosis.FindTool(lead.Tools, "plan_log_analysis") == nil {
		t.Fatal("leader missing archive tools")
	}
	if err = s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
		return diagnosis.Complete(j, lead.Run.ID, "squad-runtime", model.DiagnosisFinding{Summary: "dispatch", Memory: "inspect", WorkflowAction: "dispatch", Assignments: []model.SquadAssignment{{RequestID: "inspect", AgentID: "worker", Title: "inspect", Instructions: "read storage"}}}, 0, lead.Run.StartedAt)
	}); err != nil {
		t.Fatal(err)
	}
	member, err := s.claimDiagnosis("squad-runtime")
	if err != nil || member == nil || member.Agent.ID != "worker" {
		t.Fatal("no member task", err)
	}
	plan, err := s.diagnosisTool(context.Background(), job.ID, member.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "plan_log_analysis", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	var result struct {
		Entries []struct {
			File string `json:"file"`
		} `json:"entries"`
	}
	if err = json.Unmarshal(plan, &result); err != nil || len(result.Entries) != 1 || result.Entries[0].File != "storage.log" {
		t.Fatalf("member catalog leaked scope: %s %v", plan, err)
	}
	for _, test := range []struct {
		file string
		want int
	}{{"private.log", 403}, {"storage.log", 200}} {
		w = diagnosisRequest(s, "POST", "client/materializations", "squad-runtime-token", map[string]any{"job_id": job.ID, "run_id": member.Run.ID, "file_id": test.file, "selection": map[string]string{"kind": "full"}})
		if w.Code != test.want {
			t.Fatalf("materialize %s: %d %s", test.file, w.Code, w.Body)
		}
	}
	if _, err = s.diagnosisTool(context.Background(), job.ID, member.Run.ID, "squad-runtime", diagnosis.ToolRequest{Name: "spawn_specialist_inquiry"}); err == nil {
		t.Fatal("squad gained diagnosis dispatch permissions")
	}
	w = diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{"squad_id": "delivery", "title": "invalid", "archive_id": "missing"})
	if w.Code == 201 {
		t.Fatal("missing archive accepted")
	}
}

// Exercise the actual authenticated client/Manager HTTP contract: the agent
// callback must see a verified input before it is asked to reason.
func TestSquadArchiveRealClientPrefetchBeforeAgent(t *testing.T) {
	s, _ := squadServer(t)
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Bindings = []model.DiagnosisBinding{{Component: "storage", AgentID: "leader", FileAccess: &model.ComponentFileAccess{Mode: "custom", Include: []string{"*.log"}, Exclude: []string{"private.log"}}}}
	if err = s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}
	w := diagnosisRequest(s, "POST", "squad-tasks", "admin-token", map[string]string{"squad_id": "delivery", "title": "inspect storage", "archive_id": "archive"})
	var job model.DiagnosisJob
	if w.Code != 201 || json.Unmarshal(w.Body.Bytes(), &job) != nil {
		t.Fatalf("create: %s", w.Body)
	}
	root := t.TempDir()
	observed := make(chan error, 1)
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			json.NewEncoder(w).Encode(map[string]any{"data": []any{}, "models": []any{}})
			return
		}
		var files []string
		walkErr := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if !entry.IsDir() && strings.Contains(filepath.ToSlash(path), "/inputs/") {
				files = append(files, path)
			}
			return nil
		})
		if walkErr == nil && len(files) == 0 {
			walkErr = fmt.Errorf("wrong local input scope: %v", files)
		}
		for _, file := range files {
			if filepath.Base(file) != "storage.log" {
				walkErr = fmt.Errorf("unauthorized local input: %s", file)
			}
		}
		if walkErr == nil {
			data, e := os.ReadFile(files[0])
			if e != nil {
				walkErr = e
			} else if !strings.Contains(string(data), "disk write failed") {
				walkErr = fmt.Errorf("source content lost")
			}
		}
		select {
		case observed <- walkErr:
		default:
		}
		answer := `{"result":{"summary":"input verified","memory":"ready","workflow_action":"blocked"}}`
		payload, _ := json.Marshal(map[string]any{"choices": []map[string]any{{"delta": map[string]string{"content": answer}, "finish_reason": "stop"}}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
	}))
	defer agent.Close()
	endpoint := httptest.NewServer(http.HandlerFunc(s.handleDiagnosis))
	defer endpoint.Close()
	client := diagnosisclient.Client{ManagerURL: endpoint.URL, Token: "squad-runtime-token", WorkDir: root, MaxConcurrency: 1, Executors: []diagnosisclient.Executor{{ID: "fixture", Kind: "api", Model: model.AIConfig{Provider: "ollama", BaseURL: agent.URL, Model: "mock"}}}}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- client.Run(ctx) }()
	select {
	case err = <-observed:
		if err != nil {
			t.Error(err)
		}
	case <-ctx.Done():
		t.Error("agent never reached verified local inputs")
	}
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for len(client.GetActiveTasks()) > 0 && ctx.Err() == nil {
		<-ticker.C
	}
	cancel()
	if err = <-done; err != nil {
		t.Fatal(err)
	}
	saved, err := s.store.GetDiagnosis(job.ID)
	if err != nil || len(saved.Materializations) != 1 {
		t.Fatalf("missing persisted download: %v", err)
	}
}
