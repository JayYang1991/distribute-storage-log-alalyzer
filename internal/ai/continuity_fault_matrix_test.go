package ai

import (
	"context"
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestContinuityHTTPFaultMatrix(t *testing.T) {
	cases := []struct {
		name     string
		status   int
		body     string
		success  bool
		fallback bool
		deadline bool
	}{
		{name: "context-overflow", status: 400, body: `{"error":{"message":"maximum context length exceeded"}}`, success: true, fallback: true},
		{name: "invalid-key", status: 401, body: `{"error":{"message":"invalid api key"}}`},
		{name: "forbidden", status: 403, body: `{"error":{"message":"access denied"}}`},
		{name: "quota", status: 429, body: `{"error":{"message":"insufficient_quota"}}`},
		{name: "upstream-unavailable", status: 503, body: `{"error":{"message":"temporarily unavailable"}}`},
		{name: "broken-after-delta", body: "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\ndata: {\"error\":{\"message\":\"maximum context length exceeded\"}}\n\n"},
		{name: "missing-finish", body: "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"}}]}\n\n"},
		{name: "truncated-json", body: "data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"result\\\":{\"}}]}\n\n"},
		{name: "output-length", body: "data: {\"choices\":[{\"delta\":{\"content\":\"partial\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n"},
		{name: "deadline", deadline: true},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			var posts, backup atomic.Int32
			srv := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
				posts.Add(1)
				var req struct {
					Model string `json:"model"`
				}
				json.NewDecoder(r.Body).Decode(&req)
				if req.Model == "backup" {
					backup.Add(1)
					fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"recovered\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
					return
				}
				if tt.deadline {
					<-r.Context().Done()
					return
				}
				if tt.status > 0 {
					w.WriteHeader(tt.status)
				}
				fmt.Fprint(w, tt.body)
			}))
			defer srv.Close()
			cfg := model.AIConfig{ActiveModelID: "primary", Models: []model.AIModelProfile{{ID: "primary", Provider: "openai", BaseURL: srv.URL, Model: "primary", ContextWindow: 8192, MaxTokens: 1024}, {ID: "backup", Provider: "openai", BaseURL: srv.URL, Model: "backup", ContextWindow: 32768, MaxTokens: 1024, ContextFallback: true, Capabilities: []string{"platform_json"}}}}
			cfg.SyncActiveFields()
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			if tt.deadline {
				ctx, cancel = context.WithTimeout(ctx, 80*time.Millisecond)
				defer cancel()
			}
			j := &model.DiagnosisJob{Config: model.DiagnosisConfig{InferenceBudget: &model.InferenceBudgetPolicy{MaxCalls: 2}}}
			ctx = aicontext.WithRequiredCapabilities(aicontext.WithInferenceLedger(ctx, aicontext.InferenceLedger{Reserve: func(ctx context.Context, req model.InferenceReservation) error {
				return model.ReserveInference(j, req, time.Now())
			}}), "platform_json")
			var visible strings.Builder
			out, err := NewClient(cfg).StreamChatWithOutcome(ctx, "synthetic fault acceptance", AssemblyResult{}, func(chunk string) error { visible.WriteString(chunk); return nil })
			if tt.success {
				if err != nil || out == nil || !out.Completed || out.ModelID != "backup" {
					t.Fatal(out, err)
				}
			} else if (out != nil && out.Completed) || (err == nil && (out == nil || out.Status != "partial")) {
				t.Fatal("fault promoted to success", out, err)
			}
			if (backup.Load() > 0) != tt.fallback || posts.Load() > 2 {
				t.Fatal("unbounded or unauthorized fallback", posts.Load(), backup.Load(), err)
			}
			if j.InferenceBudget != nil && j.InferenceBudget.Calls < int64(posts.Load()) {
				t.Fatal("actual POST escaped ledger")
			}
			if strings.Contains(tt.name, "delta") && visible.String() != "partial" {
				t.Fatal("visible stream replaced", visible.String())
			}
		})
	}
}
