package ai

import (
	"context"
	"dist-log-analyzer/internal/model"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestContextRecoveryClassification(t *testing.T) {
	for _, e := range []error{&ModelContextExceededError{}, fmt.Errorf("wrapped: %w", ErrModelContextExceeded), errors.New("maximum context length exceeded"), formatHTTPStatusError(400, []byte("context_length_exceeded"), "test")} {
		if !IsContextExceeded(e) {
			t.Fatalf("not classified: %v", e)
		}
	}
	for _, e := range []error{nil, errors.New("connection refused"), errors.New("unauthorized")} {
		if IsContextExceeded(e) {
			t.Fatalf("misclassified %v", e)
		}
	}
}
func TestOutputBudgetUsesDeploymentWindow(t *testing.T) {
	c := NewClient(model.AIConfig{Model: "test", ContextWindow: 4096, MaxTokens: 8192})
	if c.effectiveOutput() != 2048 {
		t.Fatal(c.effectiveOutput())
	}
}

func TestStreamChatDoesNotCompletePartialOutput(t *testing.T) {
	srv := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"unfinished\"},\"finish_reason\":\"length\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	c := NewClient(model.AIConfig{BaseURL: srv.URL, Model: "test", ContextWindow: 2048, MaxTokens: 1024})
	if err := c.StreamChat(context.Background(), strings.Repeat("x", 1500), AssemblyResult{}, func(string) error { return nil }); err == nil {
		t.Fatal("partial output accepted as complete")
	}
}
func TestAdapterBudgetIncludesSystemAndOutput(t *testing.T) {
	c := NewClient(model.AIConfig{ContextWindow: 4096, MaxTokens: 2048})
	if err := c.CheckContext(context.Background(), strings.Repeat("s", 6000), strings.Repeat("p", 6000), 2048); !IsContextExceeded(err) {
		t.Fatal(err)
	}
	if err := c.CheckContext(context.Background(), "system", "question", 2048); err != nil {
		t.Fatal(err)
	}
}

func TestStreamChatMissingFinishSignalIsIncomplete(t *testing.T) {
	srv := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"choices":[{"message":{"content":"possibly incomplete"}}]}`)
	}))
	defer srv.Close()
	c := NewClient(model.AIConfig{BaseURL: srv.URL, Model: "test"})
	if err := c.StreamChat(context.Background(), "question", AssemblyResult{}, func(string) error { return nil }); err == nil {
		t.Fatal("missing finish signal accepted")
	}
}
