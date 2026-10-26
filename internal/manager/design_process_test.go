package manager

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"

	"dist-log-analyzer/internal/diagnosis"
)

func TestDesignProcessStreamsActualCallsBeforeCompletion(t *testing.T) {
	for _, assistants := range [][]string{{"agent-designer", "agent-reviewer"}, {"skill-creator", "skill-reviewer"}} {
		t.Run(assistants[0], func(t *testing.T) {
			w := httptest.NewRecorder()
			p := newDesignProcess(w, httptest.NewRequest("POST", "/?stream=1", nil))
			roles := diagnosis.AgentDesignAssistants()
			if assistants[0] == "skill-creator" {
				roles = diagnosis.SkillDesignAssistants()
			}
			call := p.completion(roles, func(ctx context.Context, system, prompt string) (string, error) {
				if !w.Flushed || !strings.Contains(w.Body.String(), `"status":"running"`) || !strings.Contains(w.Body.String(), system) {
					t.Fatal("input was not flushed before inference")
				}
				if prompt == "fail" {
					return "partial response", errors.New("provider unavailable")
				}
				return "真实正文", nil
			})
			for _, prompt := range []string{"draft", "review", "fail"} {
				_, _ = call(context.Background(), "exact system", prompt)
			}
			p.finish(nil, errors.New("provider unavailable"))
			if p.steps[2].Round != 2 || p.steps[2].AssistantID != assistants[0] || p.steps[1].AssistantID != assistants[1] {
				t.Fatal("wrong role/round attribution")
			}
			if p.steps[2].Response != "partial response" || p.steps[2].Error != "provider unavailable" {
				t.Fatal("failed call lost its output")
			}
			decoder := json.NewDecoder(strings.NewReader(w.Body.String()))
			count := 0
			for decoder.More() {
				var event struct {
					Type string `json:"type"`
				}
				if err := decoder.Decode(&event); err != nil {
					t.Fatal(err)
				}
				count++
			}
			if count != 7 {
				t.Fatalf("expected six updates and terminal error, got %d", count)
			}
		})
	}
}

func TestDesignProcessJSONCompatibilityAndRequestIsolation(t *testing.T) {
	w := httptest.NewRecorder()
	p := newDesignProcess(w, httptest.NewRequest("POST", "/", nil))
	call := p.completion(diagnosis.AgentDesignAssistants(), func(context.Context, string, string) (string, error) { return "draft", nil })
	_, _ = call(context.Background(), "system", "context")
	p.finish(diagnosis.AgentDesignResult{StopReason: "approved"}, nil)
	var payload struct {
		StopReason string              `json:"stop_reason"`
		Process    []designProcessStep `json:"process"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.StopReason != "approved" || len(payload.Process) != 1 || payload.Process[0].UserPrompt != "context" {
		t.Fatal("JSON result/trace lost")
	}
	next := newDesignProcess(httptest.NewRecorder(), httptest.NewRequest("POST", "/", nil))
	if len(next.steps) != 0 {
		t.Fatal("trace leaked between requests")
	}
}
