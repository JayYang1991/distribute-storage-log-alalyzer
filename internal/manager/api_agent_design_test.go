package manager

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestAgentDesignAPI(t *testing.T) {
	s, _ := diagnosisServer(t)
	if w := diagnosisRequest(s, "GET", "config/agent-design", "", nil); w.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated: %d", w.Code)
	}
	w := diagnosisRequest(s, "GET", "config/agent-design", "admin-token", nil)
	var assistants []model.DiagnosisAgent
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &assistants) != nil || len(assistants) != 2 || assistants[0].ID == assistants[1].ID {
		t.Fatalf("presets: %d %s", w.Code, w.Body)
	}
	if w := diagnosisRequest(s, "DELETE", "config/agent-design", "admin-token", nil); w.Code != 405 {
		t.Fatalf("method: %d", w.Code)
	}
	calls := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		calls++
		answer := `{"name":"磁盘专家","instructions":"检查证据与反证","knowledge":"","skill_ids":[]}`
		if calls == 2 {
			answer = `{"approved":false,"summary":"缺少具体反证步骤","issues":["补充排除网络原因的方法"]}`
		}
		if calls == 3 {
			answer = `{"name":"磁盘专家","instructions":"检查证据与反证，排除网络原因","knowledge":"","skill_ids":[]}`
		}
		if calls == 4 {
			answer = `{"approved":true,"summary":"职责明确，可检查证据","issues":[]}`
		}
		payload, _ := json.Marshal(map[string]interface{}{"choices": []map[string]interface{}{{"delta": map[string]string{"content": answer}, "finish_reason": "stop"}}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
	}))
	defer mock.Close()
	if err := s.store.SaveUserAIConfig("admin", &model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: mock.URL, Model: "mock", ContextWindow: 32768}); err != nil {
		t.Fatal(err)
	}
	w = diagnosisRequest(s, "POST", "config/agent-design", "admin-token", map[string]interface{}{"description": "分析磁盘慢"})
	var result diagnosis.AgentDesignResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || !result.Review.Approved || calls != 4 || len(result.Rounds) != 2 || result.StopReason != "approved" || !strings.Contains(result.Draft.Instructions, "排除网络原因") {
		t.Fatalf("generate: %d %s calls=%d", w.Code, w.Body, calls)
	}
	var trace struct {
		Process []designProcessStep `json:"process"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &trace); err != nil || len(trace.Process) != calls {
		t.Fatalf("missing actual call trace: %v %+v", err, trace.Process)
	}
	for i, step := range trace.Process {
		if step.Round != i/2+1 || step.SystemPrompt == "" || step.UserPrompt == "" || step.Response == "" || step.Status != "completed" {
			t.Fatalf("incomplete call trace: %+v", step)
		}
	}
	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil || cfg.Revision != 0 || len(cfg.Agents) != 0 {
		t.Fatalf("generation persisted configuration: %+v %v", cfg, err)
	}
	w = diagnosisRequest(s, "POST", "config/agent-design", "admin-token", map[string]string{"description": strings.Repeat("a", 8001)})
	if w.Code != 400 || calls != 4 {
		t.Fatalf("oversized input: %d, calls=%d", w.Code, calls)
	}

	// Verify executor="remote" and token_estimate are forwarded
	remoteCalls := 0
	mockRemote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		remoteCalls++
		answer := `{"name":"远程存储专家","instructions":"使用 $TASK_LOG_ANALYZER 排查","knowledge":"","skill_ids":[]}`
		if remoteCalls == 2 {
			answer = `{"approved":true,"summary":"远程模式通过","issues":[]}`
		}
		payload, _ := json.Marshal(map[string]interface{}{"choices": []map[string]interface{}{{"delta": map[string]string{"content": answer}, "finish_reason": "stop"}}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
	}))
	defer mockRemote.Close()
	if err := s.store.SaveUserAIConfig("admin", &model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: mockRemote.URL, Model: "mock", ContextWindow: 32768}); err != nil {
		t.Fatal(err)
	}
	w = diagnosisRequest(s, "POST", "config/agent-design", "admin-token", map[string]interface{}{"description": "远程分析", "executor": "remote"})
	var remoteRes struct {
		diagnosis.AgentDesignResult
		Process []designProcessStep `json:"process"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &remoteRes) != nil || !remoteRes.Review.Approved || remoteRes.TokenEstimate == nil {
		t.Fatalf("remote design failed: %d %s", w.Code, w.Body)
	}
	if len(remoteRes.Process) == 0 || !strings.Contains(remoteRes.Process[0].UserPrompt, `"executor":"remote"`) {
		t.Fatalf("expected executor=remote forwarded to prompt, got: %+v", remoteRes.Process)
	}

	// Verify heterogeneous reviewer model routing, temperature override, dry_run_checks, and archive authorization
	var seenModels []string
	var seenTemps []float64
	mockMulti := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var reqBody struct {
			Model       string  `json:"model"`
			Temperature float64 `json:"temperature"`
		}
		_ = json.NewDecoder(r.Body).Decode(&reqBody)
		seenModels = append(seenModels, reqBody.Model)
		seenTemps = append(seenTemps, reqBody.Temperature)
		answer := `{"name":"存储专家","instructions":"检查证据","knowledge":"","skill_ids":[]}`
		if len(seenModels) == 2 {
			answer = `{"approved":true,"summary":"异构审核通过","issues":[],"dry_run_checks":[{"scenario":"全量零命中","verdict":"pass","note":"输出 insufficient"}]}`
		}
		payload, _ := json.Marshal(map[string]interface{}{"choices": []map[string]interface{}{{"delta": map[string]string{"content": answer}, "finish_reason": "stop"}}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
	}))
	defer mockMulti.Close()
	enabled := true
	if err := s.store.SaveUserAIConfig("admin", &model.AIConfig{
		Enabled:       true,
		ActiveModelID: "designer-m",
		Models: []model.AIModelProfile{
			{ID: "designer-m", Name: "Designer", Provider: "ollama", BaseURL: mockMulti.URL, Model: "designer-model", Enabled: &enabled},
			{ID: "reviewer-m", Name: "Reviewer", Provider: "ollama", BaseURL: mockMulti.URL, Model: "reviewer-model", Enabled: &enabled},
		},
	}); err != nil {
		t.Fatal(err)
	}
	// Invalid temperature rejected
	if w := diagnosisRequest(s, "POST", "config/agent-design", "admin-token", map[string]interface{}{
		"description":          "测试温度校验",
		"reviewer_temperature": 2.5,
	}); w.Code != 400 {
		t.Fatalf("expected 400 for out-of-range temperature, got %d", w.Code)
	}
	w = diagnosisRequest(s, "POST", "config/agent-design", "admin-token", map[string]interface{}{
		"description":          "测试异构审核与干跑",
		"reviewer_model_id":    "reviewer-m",
		"designer_temperature": 0.45,
		"reviewer_temperature": 0.1,
		"sample_log":           "osd.1 slow ops",
		"enable_dry_run":       true,
	})
	var heteroRes struct {
		diagnosis.AgentDesignResult
		Process []designProcessStep `json:"process"`
	}
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &heteroRes) != nil || !heteroRes.Review.Approved || len(heteroRes.Review.DryRunChecks) != 1 {
		t.Fatalf("hetero design failed: %d %s", w.Code, w.Body)
	}
	if len(seenModels) != 2 || seenModels[0] != "designer-model" || seenModels[1] != "reviewer-model" {
		t.Fatalf("expected designer/reviewer model routing [designer-model, reviewer-model], got %v", seenModels)
	}
	if len(seenTemps) != 2 || seenTemps[0] != 0.45 || seenTemps[1] != 0.1 {
		t.Fatalf("expected temps [0.45, 0.1], got %v", seenTemps)
	}
	if len(heteroRes.Process) != 2 || heteroRes.Process[1].Model != "reviewer-model" {
		t.Fatalf("expected step model recorded in process trace, got %+v", heteroRes.Process)
	}
}
