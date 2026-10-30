package ai

import (
	"context"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestDeploymentTokenCountControlsBudget(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tokenize" {
			calls.Add(1)
			fmt.Fprint(w, `{"count":128}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c := NewClient(model.AIConfig{Provider: "vllm", BaseURL: srv.URL + "/v1", Model: "counted", ContextWindow: 4096, MaxTokens: 1024})
	b := c.RequestBudget(context.Background(), []map[string]string{{"role": "user", "content": strings.Repeat("x", 20000)}}, 1024)
	if b.Estimated || b.Input != 128 || !b.Fits() || calls.Load() != 1 {
		t.Fatalf("wrong deployment accounting: %+v", b)
	}
}
func TestFallbackRequiresExplicitApproval(t *testing.T) {
	for _, approved := range []bool{false, true} {
		t.Run(fmt.Sprint(approved), func(t *testing.T) {
			var calls atomic.Int32
			srv := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			}))
			defer srv.Close()
			cfg := model.AIConfig{Enabled: true, ActiveModelID: "small", Models: []model.AIModelProfile{{ID: "small", Provider: "openai", BaseURL: srv.URL, Model: "small", ContextWindow: 4096, MaxTokens: 1024}, {ID: "large", Provider: "openai", BaseURL: srv.URL, Model: "large", ContextWindow: 16384, MaxTokens: 1024, ContextFallback: approved}}}
			cfg.SyncActiveFields()
			out, err := NewClient(cfg).StreamChatWithOutcome(context.Background(), strings.Repeat("x", 16000), AssemblyResult{}, func(string) error { return nil })
			if approved {
				if err != nil || out == nil || !out.Completed || out.ModelID != "large" || calls.Load() != 1 {
					t.Fatalf("fallback failed: %+v %v calls=%d", out, err, calls.Load())
				}
			} else if !IsContextExceeded(err) || calls.Load() != 0 {
				t.Fatal("unapproved fallback executed")
			}
		})
	}
}

func TestTokenizeFailureFallsBackAndIsCached(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/tokenize" {
			calls.Add(1)
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	c := NewClient(model.AIConfig{Provider: "vllm", BaseURL: srv.URL + "/v1", Model: "unsupported", ContextWindow: 4096})
	for n := 0; n < 2; n++ {
		if b := c.RequestBudget(context.Background(), []map[string]string{{"role": "user", "content": "test"}}, 1024); !b.Estimated {
			t.Fatal("failed counter declared exact")
		}
	}
	if calls.Load() != 1 {
		t.Fatal("unsupported token counter repeatedly probed", calls.Load())
	}
}
func TestFallbackNeverSplicesVisibleOutput(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\ndata: {\"error\":{\"message\":\"maximum context length exceeded\"}}\n\n")
	}))
	defer srv.Close()
	cfg := model.AIConfig{ActiveModelID: "a", Models: []model.AIModelProfile{{ID: "a", BaseURL: srv.URL, Model: "a", ContextWindow: 8192, MaxTokens: 1024}, {ID: "b", BaseURL: srv.URL, Model: "b", ContextWindow: 16384, MaxTokens: 1024, ContextFallback: true}}}
	cfg.SyncActiveFields()
	var visible strings.Builder
	_, err := NewClient(cfg).StreamChatWithOutcome(context.Background(), "test", AssemblyResult{}, func(s string) error { visible.WriteString(s); return nil })
	if err == nil || calls.Load() != 1 || visible.String() != "partial" {
		t.Fatalf("spliced output calls=%d err=%v output=%s", calls.Load(), err, visible.String())
	}
}

func TestArchiveAnalysisDoesNotPromotePartialToCompleted(t *testing.T) {
	srv := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"partial archive analysis\"}}]}\n\n")
	}))
	defer srv.Close()
	st, cleanup := setupTestStoreForAI(t)
	defer cleanup()
	svc, err := NewService(st, model.AIConfig{Enabled: true, Provider: "openai", BaseURL: srv.URL, Model: "test", ContextWindow: 65536, MaxTokens: 1024})
	if err != nil {
		t.Fatal(err)
	}
	result, err := svc.StreamAnalyzeReportForUser(context.Background(), "", &model.DiagnosisReport{}, func(string) error { return nil })
	if err != nil || result == nil || result.Status != "partial" {
		t.Fatalf("partial report promoted: %+v %v", result, err)
	}
}

func TestUsageCalibrationIsDeploymentScoped(t *testing.T) {
	cfg := model.AIConfig{Provider: "mock", BaseURL: "http://calibration.invalid", Model: t.Name(), ContextWindow: 65536, MaxTokens: 1024, APIKey: "first"}
	c := NewClient(cfg)
	messages := []map[string]string{{"role": "user", "content": strings.Repeat("x", 100)}}
	before := c.RequestBudget(context.Background(), messages, 1024)
	c.observePromptTokens(messages, 112)
	after := c.RequestBudget(context.Background(), messages, 1024)
	if !after.Estimated || after.Input <= before.Input {
		t.Fatal("calibration not applied", before, after)
	}
	cfg.APIKey = "second"
	isolated := NewClient(cfg).RequestBudget(context.Background(), messages, 1024)
	if isolated.Input != before.Input {
		t.Fatal("calibration leaked across credentials")
	}
}

func TestQuotaErrorsNeverTriggerContextFallback(t *testing.T) {
	var calls, backups atomic.Int32
	srv := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		var payload struct {
			Model string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		if payload.Model == "b" {
			backups.Add(1)
		}
		http.Error(w, "token quota exceeded", 429)
	}))
	defer srv.Close()
	cfg := model.AIConfig{ActiveModelID: "a", Models: []model.AIModelProfile{{ID: "a", BaseURL: srv.URL, Model: "a", ContextWindow: 8192, MaxTokens: 1024}, {ID: "b", BaseURL: srv.URL, Model: "b", ContextWindow: 16384, MaxTokens: 1024, ContextFallback: true}}}
	cfg.SyncActiveFields()
	_, err := NewClient(cfg).StreamChatWithOutcome(context.Background(), "test", AssemblyResult{}, func(string) error { return nil })
	if err == nil || IsContextExceeded(err) || calls.Load() < 1 || backups.Load() != 0 {
		t.Fatalf("quota misrouted: calls=%d err=%v", calls.Load(), err)
	}
}
