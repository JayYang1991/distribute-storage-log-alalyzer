package manager

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func diagnosisServer(t *testing.T) (*Server, model.AIWorkflowDefinition) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	s := NewServer(cfg, st, nil)
	t.Cleanup(s.serverCancel)
	s.sessions.Store("admin-token", "admin")
	dir := filepath.Join(cfg.DataDir, "logs")
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "storage.log"), []byte("2026-10-20 10:00:00 ERROR disk write failed\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(dir, "private.log"), []byte("secret\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = st.SaveArchive(&model.LogArchive{ID: "archive", Status: "ready", ExtractPath: dir}); err != nil {
		t.Fatal(err)
	}
	wf := model.AIWorkflowDefinition{Name: "write", Stages: []model.AIWorkflowStage{{Name: "persist", ComponentName: "storage", FilePattern: "storage*.log"}}}
	return s, wf
}

func diagnosisRequest(s *Server, method, path, token string, body interface{}) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(method, "/api/diagnosis/"+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.handleDiagnosis(w, req)
	return w
}

func TestDiagnosisRemoteAuthorizationAndEvidence(t *testing.T) {
	s, wf := diagnosisServer(t)
	h := sha256.Sum256([]byte("runtime-secret"))
	rt := model.DiagnosisRuntime{ID: "remote", Approved: true, TokenHash: hex.EncodeToString(h[:])}
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "storage", Executor: "remote", RuntimeIDs: []string{"remote"}, Instructions: "inspect storage"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "storage"}}, SREAgentID: "storage"}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}
	w := diagnosisRequest(s, "POST", "jobs", "admin-token", map[string]interface{}{"archive_id": "archive", "workflow": wf})
	if w.Code != 201 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var job model.DiagnosisJob
	if err := json.Unmarshal(w.Body.Bytes(), &job); err != nil {
		t.Fatal(err)
	}
	w = diagnosisRequest(s, "POST", "client/claim", "runtime-secret", struct{}{})
	if w.Code != 200 {
		t.Fatalf("claim: %d %s", w.Code, w.Body)
	}
	var task diagnosis.Task
	if err := json.Unmarshal(w.Body.Bytes(), &task); err != nil {
		t.Fatal(err)
	}
	call := func(tool diagnosis.ToolRequest) *httptest.ResponseRecorder {
		return diagnosisRequest(s, "POST", "client/tool", "runtime-secret", map[string]interface{}{"job_id": job.ID, "run_id": task.Run.ID, "tool": tool})
	}
	w = call(diagnosis.ToolRequest{Name: "read_log_context", File: "private.log", StartLine: 1})
	if w.Code == 200 {
		t.Fatal("cross-component file access accepted")
	}
	w = call(diagnosis.ToolRequest{Name: "read_log_context", File: "storage.log", StartLine: 1})
	if w.Code != 200 || !strings.Contains(w.Body.String(), "disk write failed") {
		t.Fatalf("read: %d %s", w.Code, w.Body)
	}
	j, err := s.store.GetDiagnosis(job.ID)
	if err != nil || len(j.Evidence) != 1 {
		t.Fatalf("evidence not persisted: %v", err)
	}
	f := model.DiagnosisFinding{Summary: "disk error observed", Verdict: "partial", Memory: "next: check propagation", Observations: []model.DiagnosisClaim{{Statement: "disk error", EvidenceIDs: []string{j.Evidence[0].ID}}}}
	w = diagnosisRequest(s, "POST", "client/complete", "runtime-secret", map[string]interface{}{"job_id": job.ID, "run_id": task.Run.ID, "result": f, "revision": 0})
	if w.Code != 200 {
		t.Fatalf("complete: %d %s", w.Code, w.Body)
	}
	w = call(diagnosis.ToolRequest{Name: "list_component_logs"})
	if w.Code != 409 {
		t.Fatalf("terminal run tool call accepted: %d", w.Code)
	}
	rt.Approved = false
	if err = s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	w = diagnosisRequest(s, "POST", "client/claim", "runtime-secret", struct{}{})
	if w.Code != 403 {
		t.Fatalf("revoked runtime accepted: %d", w.Code)
	}
	w = diagnosisRequest(s, "GET", "jobs", "runtime-secret", nil)
	if w.Code != 401 {
		t.Fatal("runtime can access user API")
	}
}

func TestDiagnosisRuntimeCapacityAcrossJobs(t *testing.T) {
	s, wf := diagnosisServer(t)
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "expert", Executor: "builtin", Instructions: "inspect"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "expert"}}, SREAgentID: "expert"}
	for n := 0; n < 2; n++ {
		j, err := diagnosis.NewJob("admin", "archive", wf, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if err = s.store.CreateDiagnosis(j); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	var mu sync.Mutex
	claimed := 0
	for n := 0; n < 8; n++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			task, err := s.claimDiagnosis("builtin/0")
			if err != nil {
				t.Error(err)
			}
			if task != nil {
				mu.Lock()
				claimed++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if claimed != 1 {
		t.Fatalf("capacity violated: %d", claimed)
	}
}

func TestDiagnosisBuiltinToolLoopAndSynthesis(t *testing.T) {
	s, wf := diagnosisServer(t)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			fmt.Fprint(w, "{}")
			return
		}
		var body struct {
			Messages []struct {
				Role    string `json:"role"`
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		prompt := ""
		for _, msg := range body.Messages {
			prompt += msg.Content
		}
		answer := `{"tool":{"name":"read_log_context","file":"storage.log","start_line":1},"memory":"reading storage context"}`
		// Evidence IDs are generated by the gateway and must come from tool results.
		if strings.Contains(prompt, "Tool result:") || strings.Contains(prompt, `"kind":"synthesis"`) {
			answer = `{"result":{"summary":"证据不足，需进一步核查","verdict":"insufficient","unknowns":["缺少跨组件请求关联"],"memory":"read available storage evidence"}}`
		}
		payload, _ := json.Marshal(map[string]interface{}{"choices": []map[string]interface{}{{"delta": map[string]string{"content": answer}}}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
	}))
	defer mock.Close()
	if err := s.store.SaveUserAIConfig("admin", &model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: mock.URL, Model: "mock"}); err != nil {
		t.Fatal(err)
	}
	if err := s.aiSvc.ReloadKnowledge(); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "expert", Executor: "builtin", Instructions: "inspect"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "expert"}}, SREAgentID: "expert"}
	j, err := diagnosis.NewJob("admin", "archive", wf, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	for n := 0; n < 2; n++ {
		task, e := s.claimDiagnosis("builtin/0")
		if e != nil || task == nil {
			t.Fatalf("claim %d: %v", n, e)
		}
		s.executeDiagnosis(context.Background(), *task)
	}
	j, err = s.store.GetDiagnosis(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if j.Issues[0].Status != "done" || len(j.Evidence) == 0 {
		t.Fatalf("diagnosis failed: %+v", j.Issues)
	}
	if len(j.Runs) != 2 || j.Runs[0].Status != "succeeded" {
		t.Fatal("missing execution history")
	}
}
