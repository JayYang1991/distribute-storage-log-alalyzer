package manager

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/diagnosisclient"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func diagnosisServer(t *testing.T) (*Server, string) {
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
	symptom := "storage 磁盘写入异常，客户端写超时"
	return s, symptom
}

func diagnosisRequest(s *Server, method, path, token string, body interface{}) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(method, "/api/diagnosis/"+path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	s.handleDiagnosis(w, req)
	return w
}

type legacyRuntimeTestFixture struct {
	Runtime model.DiagnosisRuntime
	Token   string
}

// Existing token-bearing clients remain supported without a provisioning API.
func seedLegacyRuntime(t *testing.T, s *Server, name string) legacyRuntimeTestFixture {
	t.Helper()
	token := diagnosis.ID("rt-key-")
	hash := sha256.Sum256([]byte(token))
	rt := model.DiagnosisRuntime{ID: diagnosis.ID("runtime-"), Name: name, TokenHash: hex.EncodeToString(hash[:])}
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	return legacyRuntimeTestFixture{Runtime: rt, Token: token}
}

func TestDiagnosisRuntimeLegacyCredentials(t *testing.T) {
	s, _ := diagnosisServer(t)
	for n := 0; n < 2; n++ {
		created := seedLegacyRuntime(t, s, "OpenCode host")
		hash := sha256.Sum256([]byte(created.Token))
		runtimes, err := s.store.ListDiagnosisRuntimes()
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, rt := range runtimes {
			if rt.ID == created.Runtime.ID {
				found = rt.TokenHash == hex.EncodeToString(hash[:])
			}
		}
		if !found {
			t.Fatal("runtime credential hash was not stored")
		}
		w := diagnosisRequest(s, "GET", "runtimes", "admin-token", nil)
		if w.Code != 200 || strings.Contains(w.Body.String(), created.Token) || strings.Contains(w.Body.String(), hex.EncodeToString(hash[:])) {
			t.Fatal("runtime list exposed a credential")
		}
		var listResp []model.DiagnosisRuntime
		if err := json.Unmarshal(w.Body.Bytes(), &listResp); err != nil {
			t.Fatalf("failed to decode runtimes list: %v", err)
		}
		for _, item := range listResp {
			if item.ID == created.Runtime.ID && item.Online {
				t.Fatalf("newly created runtime without register/claim should be offline, got online")
			}
		}
		w = diagnosisRequest(s, "POST", "client/register", created.Token, map[string]interface{}{"agents": []model.DiagnosisCapability{{ID: "opencode", Kind: "opencode", Available: true}}})
		if w.Code != 200 {
			t.Fatalf("register pending runtime: %d %s", w.Code, w.Body)
		}
		w = diagnosisRequest(s, "POST", "client/claim", created.Token, struct{}{})
		if w.Code != 403 {
			t.Fatal("unapproved runtime claimed work")
		}
	}

	// Verify DELETE /runtimes/:id behavior
	tempCreated := seedLegacyRuntime(t, s, "Temp Runtime")
	// 1. Delete standalone unreferenced runtime succeeds
	wDelResp := diagnosisRequest(s, "DELETE", "runtimes/"+tempCreated.Runtime.ID, "admin-token", nil)
	if wDelResp.Code != 200 {
		t.Fatalf("expected 200 deleting unused runtime, got %d %s", wDelResp.Code, wDelResp.Body)
	}
	// 2. Deleting nonexistent runtime returns 404
	wDel404 := diagnosisRequest(s, "DELETE", "runtimes/"+tempCreated.Runtime.ID, "admin-token", nil)
	if wDel404.Code != 404 {
		t.Fatalf("expected 404 deleting nonexistent runtime, got %d", wDel404.Code)
	}
	// 3. Deleting referenced runtime is blocked with 400
	refCreated := seedLegacyRuntime(t, s, "Referenced Runtime")
	// Save config that references this runtime
	_ = s.store.SaveDiagnosisConfig(model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "ref-agent", Name: "引用专家", Executor: "remote", RuntimeIDs: []string{refCreated.Runtime.ID}, Instructions: "test"},
		},
		SREAgentID: "ref-agent",
	})
	wBlocked := diagnosisRequest(s, "DELETE", "runtimes/"+refCreated.Runtime.ID, "admin-token", nil)
	if wBlocked.Code != 400 || !strings.Contains(wBlocked.Body.String(), "引用") {
		t.Fatalf("expected 400 blocking deletion of referenced runtime, got %d %s", wBlocked.Code, wBlocked.Body)
	}
}

func TestDiagnosisRuntimeManualProvisioningRemoved(t *testing.T) {
	s, _ := diagnosisServer(t)
	before, err := s.store.ListDiagnosisRuntimes()
	if err != nil {
		t.Fatal(err)
	}
	w := diagnosisRequest(s, "POST", "runtimes", "admin-token", map[string]string{"name": "Obsolete manual registration"})
	if w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != http.MethodGet {
		t.Fatalf("manual provisioning still available: %d %s", w.Code, w.Body)
	}
	after, err := s.store.ListDiagnosisRuntimes()
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != len(before) {
		t.Fatal("rejected request created a runtime")
	}
}

func TestDiagnosisSessionStatusIsScopedToRuntimeHistory(t *testing.T) {
	s, wf := diagnosisServer(t)
	for _, key := range []string{"session-owner", "other-runtime"} {
		h := sha256.Sum256([]byte(key))
		if err := s.store.SaveDiagnosisRuntime(model.DiagnosisRuntime{ID: key, Approved: true, TokenHash: hex.EncodeToString(h[:])}); err != nil {
			t.Fatal(err)
		}
	}
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "expert", Executor: "remote", RuntimeIDs: []string{"session-owner"}, Instructions: "inspect storage"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "expert"}}, SREAgentID: "expert"}
	j, err := diagnosis.NewJob("admin", "archive", wf, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	task, err := s.claimDiagnosis("session-owner")
	if err != nil || task == nil {
		t.Fatal("no task", err)
	}
	body := map[string]string{"job_id": j.ID, "issue_id": task.Issue.ID}
	w := diagnosisRequest(s, "POST", "client/session-status", "other-runtime", body)
	if w.Code != 403 {
		t.Fatalf("another runtime accessed issue state: %d", w.Code)
	}
	w = diagnosisRequest(s, "POST", "client/session-status", "session-owner", body)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"terminal":false`) {
		t.Fatalf("active session: %d %s", w.Code, w.Body)
	}
	if err = s.store.UpdateDiagnosis(j.ID, func(j *model.DiagnosisJob) error { diagnosis.Issue(j, task.Issue.ID).Status = "in_review"; return nil }); err != nil {
		t.Fatal(err)
	}
	w = diagnosisRequest(s, "POST", "client/session-status", "session-owner", body)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"terminal":false`) {
		t.Fatal("review considered terminal", w.Code, w.Body)
	}
	if err = s.store.UpdateDiagnosis(j.ID, diagnosis.Cancel); err != nil {
		t.Fatal(err)
	}
	w = diagnosisRequest(s, "POST", "client/session-status", "session-owner", body)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"terminal":true`) {
		t.Fatal("cancel did not end session", w.Code, w.Body)
	}
}

func TestDiagnosisRemoteAuthorizationAndEvidence(t *testing.T) {
	s, wf := diagnosisServer(t)
	h := sha256.Sum256([]byte("runtime-secret"))
	rt := model.DiagnosisRuntime{ID: "remote", Approved: true, TokenHash: hex.EncodeToString(h[:]), LastSeen: time.Now().UTC()}
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "storage", Executor: "remote", RuntimeIDs: []string{"remote"}, Instructions: "inspect storage"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "storage"}}, SREAgentID: "storage"}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}
	w := diagnosisRequest(s, "POST", "jobs", "admin-token", map[string]interface{}{"archive_id": "archive", "symptom": wf})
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
	if !j.Evidence[0].Verified || !strings.Contains(w.Body.String(), `"verified":true`) {
		t.Fatal("authoritative server evidence was marked unverified")
	}
	// Re-reading identical content upgrades a legacy record and keeps its ID.
	oldID := j.Evidence[0].ID
	if err = s.store.UpdateDiagnosis(job.ID, func(job *model.DiagnosisJob) error {
		job.Evidence[0].Verified = false
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	w = call(diagnosis.ToolRequest{Name: "read_log_context", File: "storage.log", StartLine: 1})
	j, err = s.store.GetDiagnosis(job.ID)
	if w.Code != 200 || err != nil || len(j.Evidence) != 1 || !j.Evidence[0].Verified || j.Evidence[0].ID != oldID {
		t.Fatalf("legacy evidence was not verified on re-read: %d %v", w.Code, err)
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

// Inspect the current task, not collaborator/report metadata that also contains kinds.
func diagnosisPromptIsSynthesis(prompt string) bool {
	const prefix = "Task and previous memory:\n"
	i := strings.Index(prompt, prefix)
	if i < 0 {
		return false
	}
	var task struct {
		Issue struct {
			Kind string `json:"kind"`
		} `json:"issue"`
	}
	return json.NewDecoder(strings.NewReader(prompt[i+len(prefix):])).Decode(&task) == nil && task.Issue.Kind == "synthesis"
}

func diagnosisPromptIsSynthesisHTTP(body []byte) bool {
	var request struct {
		Messages []struct {
			Content string `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &request) != nil {
		return false
	}
	for _, message := range request.Messages {
		if diagnosisPromptIsSynthesis(message.Content) {
			return true
		}
	}
	return false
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
		if strings.Contains(prompt, "Tool result:") || diagnosisPromptIsSynthesis(prompt) {
			answer = `{"result":{"summary":"证据不足，需进一步核查","verdict":"insufficient","unknowns":["缺少跨组件请求关联"],"memory":"read available storage evidence"}}`
		}
		payload, _ := json.Marshal(map[string]interface{}{"choices": []map[string]interface{}{{"delta": map[string]string{"content": answer}}}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
	}))
	defer mock.Close()
	if err := s.aiSvc.UpdateUserConfig("admin", model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: mock.URL, Model: "mock", ContextWindow: 32768}); err != nil {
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
	// Verify that Manager builtin model execution prints complete prompt and reasoning output to r.Output
	for idx, r := range j.Runs {
		if !strings.Contains(r.Output, "[STEP 1/5 任务认领]") {
			t.Errorf("run %d output missing task claim step: %s", idx, r.Output)
		}
		if !strings.Contains(r.Output, "[MANAGER-BUILTIN CALL]") {
			t.Errorf("run %d output missing builtin call banner: %s", idx, r.Output)
		}
		if !strings.Contains(r.Output, "[DISPATCHED PROMPT / 下发提示词与完整上下文]") {
			t.Errorf("run %d output missing dispatched prompt: %s", idx, r.Output)
		}
		if !strings.Contains(r.Output, "[MODEL OUTPUT START]") {
			t.Errorf("run %d output missing model output start: %s", idx, r.Output)
		}
		if !strings.Contains(r.Output, "[SESSION ID]") {
			t.Errorf("run %d output missing session id: %s", idx, r.Output)
		}
		if !strings.Contains(r.Output, "[MANAGER-BUILTIN RESPONSE]") {
			t.Errorf("run %d output missing builtin response banner: %s", idx, r.Output)
		}
		if !strings.Contains(r.Output, "[TASK CONCLUSION / 阶段任务结论]") {
			t.Errorf("run %d output missing task conclusion: %s", idx, r.Output)
		}
	}
}

func TestSquadLeaderBuiltinModelOutput(t *testing.T) {
	s, _ := diagnosisServer(t)
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer := `{"result":{"summary":"完成验收准则固化","verdict":"planned","workflow_action":"plan","memory":"plan formulated","acceptance_criteria":[{"id":"C1","description":"全量服务指标正常无告警","verification":"验证 Prometheus 告警静默"}]}}`
		payload, _ := json.Marshal(map[string]interface{}{"choices": []map[string]interface{}{{"delta": map[string]string{"content": answer}}}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
	}))
	defer mock.Close()
	if err := s.aiSvc.UpdateUserConfig("admin", model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: mock.URL, Model: "mock", ContextWindow: 32768}); err != nil {
		t.Fatal(err)
	}

	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "squad-leader", Name: "交付小队长", Executor: "builtin", Instructions: "负责任务规划与验收准则固化"},
		},
		Squads: []model.AgentSquad{
			{ID: "delivery-squad", Name: "交付保障小队", LeaderAgentID: "squad-leader", MemberIDs: []string{"squad-leader"}},
		},
		SREAgentID: "squad-leader",
	}
	j, err := diagnosis.NewSquadJob("admin", "部署上线质量验收", "验证生产发布无告警与回滚方案有效", "delivery-squad", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}

	task, err := s.claimDiagnosis("builtin/0")
	if err != nil || task == nil {
		t.Fatalf("claim failed: %v", err)
	}
	if task.Kind != "squad" || task.Issue.Kind != "squad_leader" {
		t.Fatalf("expected squad_leader task, got kind=%s issue.kind=%s", task.Kind, task.Issue.Kind)
	}

	s.executeDiagnosis(context.Background(), *task)

	j, err = s.store.GetDiagnosis(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Runs) == 0 {
		t.Fatal("expected run history")
	}
	output := j.Runs[0].Output
	if !strings.Contains(output, "任务模式: 小队协作阶段 (阶段类型: squad_leader") {
		t.Fatalf("output missing squad phase banner: %s", output)
	}
	if !strings.Contains(output, "[MANAGER-BUILTIN CALL]") {
		t.Fatalf("output missing manager-builtin call banner: %s", output)
	}
	if !strings.Contains(output, "[DISPATCHED PROMPT / 下发提示词与完整上下文]") {
		t.Fatalf("output missing dispatched prompt banner: %s", output)
	}
	if !strings.Contains(output, "(生成时间:") {
		t.Fatalf("output prompt header line missing generation time: %s", output)
	}
	// 验证小队提示词内部各行未被逐行添加时间戳，保持纯净原始排版
	for _, rawLine := range []string{"--- [SYSTEM PROMPT / 角色设定] ---", "--- [TASK PROMPT / 任务提示词] ---", "AUTOMATIC ACCEPTANCE CONTRACT"} {
		for _, line := range strings.Split(output, "\n") {
			if strings.Contains(line, rawLine) && strings.HasPrefix(line, "[202") {
				t.Errorf("prompt body line should NOT have per-line timestamp prefix: %s", line)
			}
		}
	}
	if !strings.Contains(output, "[MODEL OUTPUT START]") {
		t.Fatalf("output missing model output start banner: %s", output)
	}
	if !strings.Contains(output, "AUTOMATIC ACCEPTANCE CONTRACT") {
		t.Fatalf("output missing automatic acceptance contract prompt: %s", output)
	}
	if !strings.Contains(output, "[SESSION ID]") {
		t.Fatalf("output missing session id: %s", output)
	}
	if !strings.Contains(output, "[MANAGER-BUILTIN RESPONSE]") {
		t.Fatalf("output missing manager-builtin response banner: %s", output)
	}
	if !strings.Contains(output, "[TASK CONCLUSION / 阶段任务结论]") {
		t.Fatalf("output missing task conclusion: %s", output)
	}
	if !strings.Contains(output, "固化验收准则项数") {
		t.Fatalf("output missing criteria conclusion: %s", output)
	}
	if strings.Contains(output, "• []") {
		t.Fatalf("output must not contain empty criteria bullet: %s", output)
	}
}

func TestSquadPlanningPhaseValidation_RejectionGuidance(t *testing.T) {
	s, _ := diagnosisServer(t)
	chatCalls := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{}`))
			return
		}
		chatCalls++
		var answer string
		if chatCalls <= 3 {
			// First 3 internal retries in executor lack memory; executor exhausts retries and yields to CompleteSquad validation
			answer = `{"result":{"summary":"制定验收标准","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"检查指标","verification":"Prometheus"}]}}`
		} else {
			// Manager correction loop retries with updated instructions; return valid plan with memory
			answer = `{"result":{"summary":"修复版验收标准","memory":"规划完成","workflow_action":"plan","acceptance_criteria":[{"id":"C1","description":"检查指标","verification":"Prometheus"}]}}`
		}
		payload, _ := json.Marshal(map[string]interface{}{"choices": []map[string]interface{}{{"delta": map[string]string{"content": answer}}}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
	}))
	defer mock.Close()

	if err := s.aiSvc.UpdateUserConfig("admin", model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: mock.URL, Model: "mock", ContextWindow: 32768}); err != nil {
		t.Fatal(err)
	}

	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "squad-leader", Name: "交付小队长", Executor: "builtin", Instructions: "负责任务规划与验收准则固化"},
		},
		Squads: []model.AgentSquad{
			{ID: "delivery-squad", Name: "交付保障小队", LeaderAgentID: "squad-leader", MemberIDs: []string{"squad-leader"}},
		},
		SREAgentID: "squad-leader",
	}
	j, err := diagnosis.NewSquadJob("admin", "部署上线质量验收", "验证生产发布无告警与回滚方案有效", "delivery-squad", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}

	task, err := s.claimDiagnosis("builtin/0")
	if err != nil || task == nil {
		t.Fatalf("claim failed: %v", err)
	}

	s.executeDiagnosis(context.Background(), *task)

	j, err = s.store.GetDiagnosis(j.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(j.Runs) == 0 {
		t.Fatal("expected run history")
	}
	output := j.Runs[0].Output

	// Must contain the planning-phase rejection guidance, NOT the acceptance check rejection guidance
	if !strings.Contains(output, "首轮规划校验驳回") {
		t.Fatalf("output missing planning rejection banner: %s", output)
	}
	if !strings.Contains(output, "[首轮整改引导] 当前阶段处于首轮验收标准制定阶段") {
		t.Fatalf("output missing planning phase guidance: %s", output)
	}
	if strings.Contains(output, "小队验收校验驳回") {
		t.Fatalf("output must NOT contain squad review rejection during planning phase: %s", output)
	}
	if strings.Contains(output, "请使用 workflow_action='dispatch'") {
		t.Fatalf("planning phase guidance must NOT suggest dispatch: %s", output)
	}
	if strings.Contains(output, "• []") {
		t.Fatalf("output must NOT contain empty criteria bullet: %s", output)
	}

	// The run must have succeeded on correction attempt
	if j.Runs[0].Status != "succeeded" {
		t.Fatalf("expected run to succeed after correction, got status: %s", j.Runs[0].Status)
	}
	if j.Issues[0].Phase != "acceptance_planned" {
		t.Fatalf("expected job phase to be acceptance_planned, got %s", j.Issues[0].Phase)
	}
}

func TestDiagnosisRemoteClientEndToEnd(t *testing.T) {
	s, wf := diagnosisServer(t)
	h := sha256.Sum256([]byte("remote-key"))
	if err := s.store.SaveDiagnosisRuntime(model.DiagnosisRuntime{ID: "remote", Approved: true, TokenHash: hex.EncodeToString(h[:])}); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "expert", Executor: "remote", RuntimeIDs: []string{"remote"}, Instructions: "inspect"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "expert"}}, SREAgentID: "expert"}
	j, err := diagnosis.NewJob("admin", "archive", wf, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	manager := httptest.NewServer(http.HandlerFunc(s.handleDiagnosis))
	defer manager.Close()
	modelServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			fmt.Fprint(w, "{}")
			return
		}
		body, _ := io.ReadAll(r.Body)
		answer := `{"tool":{"name":"global_search","terms":["disk","failed"],"operator":"AND","level":"ERROR"},"memory":"checking archive content through advanced search"}`
		if bytes.Contains(body, []byte("Tool result:")) || diagnosisPromptIsSynthesisHTTP(body) {
			answer = `{"result":{"summary":"缺少关联证据","verdict":"insufficient","unknowns":["request ID missing"],"memory":"reviewed component evidence"}}`
		}
		payload, _ := json.Marshal(map[string]interface{}{"choices": []map[string]interface{}{{"delta": map[string]string{"content": answer}}}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
	}))
	defer modelServer.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()
	client := diagnosisclient.Client{ManagerURL: manager.URL, Token: "remote-key", WorkDir: t.TempDir(), Model: model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: modelServer.URL, Model: "mock", ContextWindow: 32768}}
	done := make(chan error, 1)
	go func() { done <- client.Run(ctx) }()
	for ctx.Err() == nil {
		got, e := s.store.GetDiagnosis(j.ID)
		if e != nil {
			t.Fatal(e)
		}
		if got.Issues[0].Status == "done" {
			if len(got.Evidence) == 0 || got.Issues[1].MemoryRevision == 0 || got.Evidence[0].FileVersion == "" {
				t.Fatal("remote evidence/checkpoint missing")
			}
			cancel()
			if e := <-done; e != nil {
				t.Fatal(e)
			}
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	got, _ := s.store.GetDiagnosis(j.ID)
	t.Fatalf("remote client did not finish: %+v", got.Issues)
}

func TestDiagnosisNoiseStatisticsAndSymlinkBoundary(t *testing.T) {
	s, wf := diagnosisServer(t)
	if err := s.store.SaveAINoiseRules([]model.AINoiseRule{{ID: "noise", Enabled: true, MatchType: "contains", Pattern: "disk write failed", StorageType: "ALL"}}); err != nil {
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
	task, err := s.claimDiagnosis("builtin/0")
	if err != nil || task == nil {
		t.Fatal(err)
	}
	out, err := s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{Name: "get_log_statistics", File: "storage.log"})
	if err != nil {
		t.Fatal(err)
	}
	var stats struct {
		Stats model.SingleFileAIScanStats `json:"stats"`
	}
	if err = json.Unmarshal(out, &stats); err != nil {
		t.Fatal(err)
	}
	if stats.Stats.SuppressedNoises != 1 {
		t.Fatalf("noise rules not applied: %s", out)
	}
	a, _ := s.store.GetArchive("archive")
	outside := filepath.Join(t.TempDir(), "secret.log")
	os.WriteFile(outside, []byte("private material"), 0600)
	if err = os.Symlink(outside, filepath.Join(a.ExtractPath, "storage-link.log")); err != nil {
		t.Skip("symlinks unavailable")
	}
	out, err = s.diagnosisTool(context.Background(), j.ID, task.Run.ID, "builtin/0", diagnosis.ToolRequest{Name: "list_component_logs"})
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(out, []byte("storage-link.log")) {
		t.Fatal("out-of-archive symlink exposed")
	}
}

func TestDiagnosisExecutableRegistrationControlsRouting(t *testing.T) {
	s, wf := diagnosisServer(t)
	h := sha256.Sum256([]byte("exec-key"))
	if err := s.store.SaveDiagnosisRuntime(model.DiagnosisRuntime{ID: "runtime", Approved: true, TokenHash: hex.EncodeToString(h[:])}); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "expert", Executor: "remote", ExecutorID: "storage-cli", RuntimeIDs: []string{"runtime"}, Instructions: "inspect storage"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "expert"}}, SREAgentID: "expert"}
	j, err := diagnosis.NewJob("admin", "archive", wf, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.store.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	if task, err := s.claimDiagnosis("runtime"); err != nil || task != nil {
		t.Fatal("unregistered executor received work", err)
	}
	w := diagnosisRequest(s, "POST", "client/register", "exec-key", map[string]interface{}{"platform": "linux/amd64", "client_version": "test", "agents": []model.DiagnosisCapability{{ID: "storage-cli", Kind: "opencode", Available: true}}})
	if w.Code != 200 {
		t.Fatalf("register: %d %s", w.Code, w.Body)
	}
	task, err := s.claimDiagnosis("runtime")
	if err != nil || task == nil || task.Agent.ExecutorID != "storage-cli" {
		t.Fatal("registered capability was not routed", err)
	}
	w = diagnosisRequest(s, "POST", "client/register", "exec-key", map[string]interface{}{"approved": true})
	if w.Code != 400 {
		t.Fatal("client supplied approval in manifest")
	}
}

func TestDiagnosisJobsFilterByArchiveAndDelete(t *testing.T) {
	s, _ := diagnosisServer(t)

	cfg := model.DiagnosisConfig{
		Agents:     []model.DiagnosisAgent{{ID: "sre", Executor: "builtin", Instructions: "sre role"}},
		Bindings:   []model.DiagnosisBinding{{Component: "storage", AgentID: "sre"}},
		SREAgentID: "sre",
	}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}

	// Save another archive
	_ = s.store.SaveArchive(&model.LogArchive{ID: "archive-2", Status: "ready", ExtractPath: t.TempDir()})

	// Create job 1 for "archive"
	w1 := diagnosisRequest(s, "POST", "jobs", "admin-token", map[string]interface{}{
		"archive_id": "archive",
		"symptom":    "symptom for archive 1",
	})
	if w1.Code != 201 {
		t.Fatalf("create job 1: %d %s", w1.Code, w1.Body)
	}
	var job1 model.DiagnosisJob
	_ = json.Unmarshal(w1.Body.Bytes(), &job1)

	// Create job 2 for "archive-2"
	w2 := diagnosisRequest(s, "POST", "jobs", "admin-token", map[string]interface{}{
		"archive_id": "archive-2",
		"symptom":    "symptom for archive 2",
	})
	if w2.Code != 201 {
		t.Fatalf("create job 2: %d %s", w2.Code, w2.Body)
	}
	var job2 model.DiagnosisJob
	_ = json.Unmarshal(w2.Body.Bytes(), &job2)

	// Query without filter -> returns both
	reqAll := httptest.NewRequest("GET", "/api/diagnosis/jobs", nil)
	reqAll.Header.Set("Authorization", "Bearer admin-token")
	recAll := httptest.NewRecorder()
	s.handleDiagnosis(recAll, reqAll)
	if recAll.Code != 200 {
		t.Fatalf("list all: %d %s", recAll.Code, recAll.Body)
	}
	var listAll []map[string]interface{}
	_ = json.Unmarshal(recAll.Body.Bytes(), &listAll)
	if len(listAll) != 2 {
		t.Fatalf("expected 2 jobs, got %d", len(listAll))
	}

	// Query with archive_id=archive -> returns only job1
	reqFiltered := httptest.NewRequest("GET", "/api/diagnosis/jobs?archive_id=archive", nil)
	reqFiltered.Header.Set("Authorization", "Bearer admin-token")
	recFiltered := httptest.NewRecorder()
	s.handleDiagnosis(recFiltered, reqFiltered)
	if recFiltered.Code != 200 {
		t.Fatalf("list filtered: %d %s", recFiltered.Code, recFiltered.Body)
	}
	var listFiltered []map[string]interface{}
	_ = json.Unmarshal(recFiltered.Body.Bytes(), &listFiltered)
	if len(listFiltered) != 1 || listFiltered[0]["id"] != job1.ID {
		t.Fatalf("expected 1 job for archive, got %v", listFiltered)
	}

	// Delete job 1
	reqDel := httptest.NewRequest("DELETE", "/api/diagnosis/jobs/"+job1.ID, nil)
	reqDel.Header.Set("Authorization", "Bearer admin-token")
	recDel := httptest.NewRecorder()
	s.handleDiagnosis(recDel, reqDel)
	if recDel.Code != 200 {
		t.Fatalf("delete job: %d %s", recDel.Code, recDel.Body)
	}

	// Verify job 1 is deleted
	reqGet := httptest.NewRequest("GET", "/api/diagnosis/jobs/"+job1.ID, nil)
	reqGet.Header.Set("Authorization", "Bearer admin-token")
	recGet := httptest.NewRecorder()
	s.handleDiagnosis(recGet, reqGet)
	if recGet.Code != 404 {
		t.Fatalf("expected 404 for deleted job, got %d", recGet.Code)
	}
}

func TestFormatTaskConclusionBanner_TruncationDetection(t *testing.T) {
	// Case 1: Normal finding with complete criteria
	findingNormal := model.DiagnosisFinding{
		Summary:        "分析完成",
		Verdict:        "root_cause_found",
		WorkflowAction: "plan",
		AcceptanceCriteria: []model.SquadAcceptanceCriterion{
			{ID: "C1", Description: "目标1", Verification: "验证1"},
			{ID: "C2", Description: "目标2", Verification: "验证2"},
		},
	}
	bannerNormal := formatTaskConclusionBanner(findingNormal)
	if strings.Contains(bannerNormal, "TRUNCATION DETECTED") {
		t.Fatalf("expected no truncation warning for normal finding, got:\n%s", bannerNormal)
	}
	if !strings.Contains(bannerNormal, "固化验收准则项数: 2 项") {
		t.Fatalf("expected 2 valid criteria displayed, got:\n%s", bannerNormal)
	}
	if !strings.Contains(bannerNormal, "• [C1] 目标1 (验证: 验证1)") || !strings.Contains(bannerNormal, "• [C2] 目标2 (验证: 验证2)") {
		t.Fatalf("expected criteria lines rendered, got:\n%s", bannerNormal)
	}

	// Case 2: Finding with empty / truncated criteria items
	findingTruncated := model.DiagnosisFinding{
		Summary:        "制定规划中途中断",
		Verdict:        "in_progress",
		WorkflowAction: "plan",
		AcceptanceCriteria: []model.SquadAcceptanceCriterion{
			{ID: "C1", Description: "提出可验证假设", Verification: "日志行号证据"},
			{ID: "", Description: "", Verification: ""}, // 截断导致的空项
		},
	}
	bannerTruncated := formatTaskConclusionBanner(findingTruncated)
	if !strings.Contains(bannerTruncated, "TRUNCATION DETECTED") {
		t.Fatalf("expected truncation alert for empty criteria item, got:\n%s", bannerTruncated)
	}
	if !strings.Contains(bannerTruncated, "检测到 1 个残缺/空验收准则项") {
		t.Fatalf("expected count 1 reported, got:\n%s", bannerTruncated)
	}
	// Defensively ensure that the ugly `• []  (验证: )` is NOT printed
	if strings.Contains(bannerTruncated, "• []") {
		t.Fatalf("empty criterion should not be rendered as bullet, got:\n%s", bannerTruncated)
	}
}
