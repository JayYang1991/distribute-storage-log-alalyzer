package ai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
)

func TestClientRetrySucceedsWithPooledTransport(t *testing.T) {
	tr := sharedHTTPTransport(0)
	if tr.MaxIdleConnsPerHost < 128 || tr.MaxIdleConns < 256 {
		t.Fatalf("expected pooled transport >= 256/128, got %d/%d", tr.MaxIdleConns, tr.MaxIdleConnsPerHost)
	}

	var attempts atomic.Int32
	srv := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		n := attempts.Add(1)
		if n <= 2 {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":"rate limited"}`))
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer srv.Close()

	var reserveCalls atomic.Int32
	ctx := aicontext.WithInferenceLedger(context.Background(), aicontext.InferenceLedger{
		Reserve: func(ctx context.Context, req model.InferenceReservation) error {
			reserveCalls.Add(1)
			return nil
		},
	})

	client := NewClient(model.AIConfig{
		Provider:      "openai",
		BaseURL:       srv.URL,
		APIKey:        "test-key",
		Model:         "test-model",
		TimeoutSec:    30,
		ContextWindow: 8192,
		MaxTokens:     1024,
	})
	var out strings.Builder
	outcome, err := client.StreamChatWithOutcome(ctx, "hello", AssemblyResult{}, func(chunk string) error {
		out.WriteString(chunk)
		return nil
	})
	if err != nil {
		t.Fatalf("expected StreamChatWithOutcome success after 2 retries, got err=%v", err)
	}
	if outcome.Status != "completed" || out.String() != "ok" {
		t.Fatalf("unexpected outcome=%+v output=%q", outcome, out.String())
	}
	if got := attempts.Load(); got != 3 {
		t.Fatalf("expected 3 HTTP attempts (2 retries + 1 success), got %d", got)
	}
	if got := reserveCalls.Load(); got != 3 {
		t.Fatalf("expected ReserveInference called once per HTTP attempt (3), got %d", got)
	}
}
