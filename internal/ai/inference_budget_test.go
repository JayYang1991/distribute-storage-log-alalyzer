package ai

import (
	"context"
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestEveryHTTPRetryRequiresReservation(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		w.WriteHeader(503)
		fmt.Fprint(w, "temporarily unavailable")
	}))
	defer srv.Close()
	j := &model.DiagnosisJob{Config: model.DiagnosisConfig{InferenceBudget: &model.InferenceBudgetPolicy{MaxCalls: 1}}}
	ctx := aicontext.WithInferenceLedger(context.Background(), aicontext.InferenceLedger{Reserve: func(ctx context.Context, req model.InferenceReservation) error {
		return model.ReserveInference(j, req, time.Now())
	}})
	_, err := NewClient(model.AIConfig{Provider: "openai", BaseURL: srv.URL, Model: "budget", ContextWindow: 8192, MaxTokens: 1024}).StreamChatWithOutcome(ctx, "hello", AssemblyResult{}, func(string) error { return nil })
	if !errors.Is(err, model.ErrInferenceBudget) || posts.Load() != 1 || j.InferenceBudget.Calls != 1 {
		t.Fatalf("retry escaped reservation: posts=%d state=%+v err=%v", posts.Load(), j.InferenceBudget, err)
	}
}
func TestFallbackMatchesRequiredCapabilitiesAndPersistsCapacityFailure(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		posts.Add(1)
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	cfg := model.AIConfig{ActiveModelID: "small", Models: []model.AIModelProfile{{ID: "small", Provider: "openai", BaseURL: srv.URL, Model: "small", ContextWindow: 4096, MaxTokens: 1024}, {ID: "missing", Provider: "openai", BaseURL: srv.URL, Model: "missing", ContextWindow: 32768, MaxTokens: 1024, ContextFallback: true}, {ID: "compatible", Provider: "openai", BaseURL: srv.URL, Model: "compatible", ContextWindow: 32768, MaxTokens: 1024, ContextFallback: true, Capabilities: []string{"platform_json"}}}}
	cfg.SyncActiveFields()
	failed := map[string]bool{}
	checks := 0
	ctx := aicontext.WithRequiredCapabilities(aicontext.WithInferenceLedger(context.Background(), aicontext.InferenceLedger{Failed: func(ctx context.Context, id string) error { failed[id] = true; return nil }, Allowed: func(ctx context.Context, id string) (bool, error) { checks++; return !failed[id], nil }}), "platform_json")
	for n := 0; n < 2; n++ {
		out, err := NewClient(cfg).StreamChatWithOutcome(ctx, strings.Repeat("x", 16000), AssemblyResult{}, func(string) error { return nil })
		if err != nil || out.ModelID != "compatible" {
			t.Fatal(out, err)
		}
	}
	if posts.Load() != 2 || len(failed) != 1 || checks != 4 {
		t.Fatal(posts.Load(), len(failed), checks)
	}
	// A compacted input has a different failure key and can reuse the small model.
	out, err := NewClient(cfg).StreamChatWithOutcome(ctx, "small request", AssemblyResult{}, func(string) error { return nil })
	if err != nil || out.ModelID != "small" {
		t.Fatal(out, err)
	}
}
func TestHardCostCapStopsEstimatedRequestBeforeDispatch(t *testing.T) {
	var posts atomic.Int32
	srv := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) { posts.Add(1) }))
	defer srv.Close()
	j := &model.DiagnosisJob{Config: model.DiagnosisConfig{InferenceBudget: &model.InferenceBudgetPolicy{MaxCostMicrousd: 100}}}
	ctx := aicontext.WithInferenceLedger(context.Background(), aicontext.InferenceLedger{Reserve: func(ctx context.Context, req model.InferenceReservation) error {
		return model.ReserveInference(j, req, time.Now())
	}})
	_, err := NewClient(model.AIConfig{Provider: "openai", BaseURL: srv.URL, Model: "estimated", ContextWindow: 8192, MaxTokens: 1024, Pricing: &model.InferencePricing{}}).StreamChatWithOutcome(ctx, "hello", AssemblyResult{}, func(string) error { return nil })
	if !errors.Is(err, model.ErrInferenceBudget) || posts.Load() != 0 {
		t.Fatal(posts.Load(), err)
	}
}
