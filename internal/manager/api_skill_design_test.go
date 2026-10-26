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

func TestSkillDesignAPI(t *testing.T) {
	s, _ := diagnosisServer(t)
	if w := diagnosisRequest(s, "GET", "config/skill-design", "", nil); w.Code != 401 {
		t.Fatal(w.Code)
	}
	w := diagnosisRequest(s, "GET", "config/skill-design", "admin-token", nil)
	var assistants []model.DiagnosisAgent
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &assistants) != nil || len(assistants) != 2 || assistants[0].ID != "skill-creator" || assistants[1].ID != "skill-reviewer" {
		t.Fatalf("presets: %d %s", w.Code, w.Body)
	}
	if w := diagnosisRequest(s, "DELETE", "config/skill-design", "admin-token", nil); w.Code != 405 {
		t.Fatal(w.Code)
	}
	calls := 0
	mock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		calls++
		answer := `{"id":"disk-check","name":"检查技能","description":"检查磁盘","content":"初稿","files":{"references/check.md":"检查清单"}}`
		if calls == 2 {
			answer = `{"approved":false,"summary":"缺少引用","issues":["引用检查清单"]}`
		}
		if calls == 3 {
			answer = `{"id":"disk-check","name":"检查技能","description":"检查磁盘","content":"修订稿：使用 references/check.md","files":{"references/check.md":"检查清单"}}`
		}
		if calls == 4 {
			answer = `{"approved":true,"summary":"符合要求","issues":[]}`
		}
		payload, _ := json.Marshal(map[string]interface{}{"choices": []map[string]interface{}{{"delta": map[string]string{"content": answer}, "finish_reason": "stop"}}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
	}))
	defer mock.Close()
	if err := s.store.SaveUserAIConfig("admin", &model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: mock.URL, Model: "mock", ContextWindow: 32768}); err != nil {
		t.Fatal(err)
	}
	w = diagnosisRequest(s, "POST", "config/skill-design", "admin-token", map[string]interface{}{"description": "生成磁盘检查技能"})
	var result diagnosis.SkillDesignResult
	if w.Code != 200 || json.Unmarshal(w.Body.Bytes(), &result) != nil || !result.Review.Approved || calls != 4 || len(result.Rounds) != 2 || result.Draft.Files["references/check.md"] != "检查清单" {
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
	if err != nil || cfg.Revision != 0 || len(cfg.Skills) != 0 {
		t.Fatalf("generation persisted skill: %+v %v", cfg, err)
	}
}
