package llm_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/llm"
)

func TestMockClient_Success(t *testing.T) {
	mock := &llm.MockClient{}
	resp, usage, err := mock.AnalyzeLogSite(context.Background(), "sys prompt", "user ctx")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.DirectTrigger.Text == "" {
		t.Error("expected non-empty direct trigger")
	}
	if len(resp.CandidateCauses) == 0 {
		t.Error("expected at least one candidate cause")
	}
	if usage.TotalTokens <= 0 {
		t.Errorf("expected positive token usage, got %d", usage.TotalTokens)
	}
}

func TestMockClient_AuthFailure(t *testing.T) {
	mock := &llm.MockClient{ShouldFailAuth: true}
	_, _, err := mock.AnalyzeLogSite(context.Background(), "sys", "user")
	if !errors.Is(err, llm.ErrAuthFailed) {
		t.Errorf("expected ErrAuthFailed, got %v", err)
	}
}

func TestMockClient_QuotaExceeded(t *testing.T) {
	mock := &llm.MockClient{ShouldFailQuota: true}
	_, _, err := mock.AnalyzeLogSite(context.Background(), "sys", "user")
	if !errors.Is(err, llm.ErrQuotaExceeded) {
		t.Errorf("expected ErrQuotaExceeded, got %v", err)
	}
}

func TestValidateAnalysisResponse(t *testing.T) {
	validIDs := map[string]bool{"ev-func-1": true, "ev-branch-2": true}

	if err := llm.ValidateAnalysisResponse(&llm.AnalysisResponse{}, validIDs); !errors.Is(err, llm.ErrEmptyAnalysis) {
		t.Errorf("expected ErrEmptyAnalysis for empty response, got %v", err)
	}

	badEvidence := &llm.AnalysisResponse{
		DirectTrigger: card.DirectTrigger{Text: "err != nil", EvidenceIDs: []string{"ev-hallucinated"}},
	}
	if err := llm.ValidateAnalysisResponse(badEvidence, validIDs); err == nil {
		t.Error("expected error for unknown evidence_id")
	}

	good := &llm.AnalysisResponse{
		DirectTrigger: card.DirectTrigger{Text: "err != nil", EvidenceIDs: []string{"ev-func-1"}},
		CandidateCauses: []card.CandidateCause{
			{CauseID: "c1", Description: "disk full", EvidenceLevel: "source_supported", EvidenceIDs: []string{"ev-branch-2"}},
		},
	}
	if err := llm.ValidateAnalysisResponse(good, validIDs); err != nil {
		t.Errorf("expected valid response to pass, got %v", err)
	}
}

func TestHTTPClient_ExplicitStreamFalse(t *testing.T) {
	var capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capturedBody = string(raw)

		var reqMap map[string]interface{}
		if err := json.Unmarshal(raw, &reqMap); err != nil {
			t.Fatalf("failed to unmarshal request: %v", err)
		}
		streamVal, exists := reqMap["stream"]
		if !exists {
			t.Fatalf("expected 'stream' field to be explicitly present in request, got: %s", capturedBody)
		}
		if streamVal != false {
			t.Fatalf("expected 'stream' to be false, got %v", streamVal)
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"choices": [{"message": {"content": "{\"direct_trigger\":{\"text\":\"err != nil\",\"evidence_ids\":[\"ev-1\"]},\"candidate_causes\":[{\"cause_id\":\"c1\",\"description\":\"disk full\",\"evidence_level\":\"source_supported\",\"evidence_ids\":[\"ev-1\"]}]}"}}],
			"usage": {"prompt_tokens": 100, "completion_tokens": 50, "total_tokens": 150}
		}`))
	}))
	defer srv.Close()

	client := llm.NewHTTPClient(srv.URL, "sk-test", "gpt-4o", 5*time.Second)
	client.Stream = false

	resp, usage, err := client.AnalyzeLogSite(context.Background(), "sys", "ctx")
	if err != nil {
		t.Fatalf("AnalyzeLogSite failed: %v", err)
	}
	if !strings.Contains(capturedBody, `"stream":false`) {
		t.Errorf("expected raw JSON to contain explicit \"stream\":false, got: %s", capturedBody)
	}
	if resp.DirectTrigger.Text != "err != nil" || usage.TotalTokens != 150 {
		t.Errorf("unexpected response or usage: resp=%+v usage=%+v", resp, usage)
	}
}

func TestHTTPClient_ExplicitStreamTrue_SSE(t *testing.T) {
	var capturedBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		capturedBody = string(raw)

		var reqMap map[string]interface{}
		if err := json.Unmarshal(raw, &reqMap); err != nil {
			t.Fatalf("failed to unmarshal request: %v", err)
		}
		streamVal, exists := reqMap["stream"]
		if !exists || streamVal != true {
			t.Fatalf("expected explicit 'stream': true in request, got: %s", capturedBody)
		}

		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`{"choices":[{"delta":{"content":"{\"direct_trigger\":{\"text\":\"timeout\","}}]}`,
			`{"choices":[{"delta":{"content":"\"evidence_ids\":[\"ev-1\"]},\"candidate_causes\":[{\"cause_id\":\"c1\","}}]}`,
			`{"choices":[{"delta":{"content":"\"description\":\"peer slow\",\"evidence_level\":\"source_supported\",\"evidence_ids\":[\"ev-1\"]}]}"}}]}`,
			`{"choices":[],"usage":{"prompt_tokens":120,"completion_tokens":60,"total_tokens":180}}`,
		}
		for _, c := range chunks {
			_, _ = fmt.Fprintf(w, "data: %s\n\n", c)
			if flusher != nil {
				flusher.Flush()
			}
		}
		_, _ = fmt.Fprint(w, "data: [DONE]\n\n")
	}))
	defer srv.Close()

	client := llm.NewHTTPClient(srv.URL, "sk-test", "gpt-4o", 5*time.Second)
	client.Stream = true

	resp, usage, err := client.AnalyzeLogSite(context.Background(), "sys", "ctx")
	if err != nil {
		t.Fatalf("AnalyzeLogSite stream failed: %v", err)
	}
	if !strings.Contains(capturedBody, `"stream":true`) {
		t.Errorf("expected raw JSON to contain explicit \"stream\":true, got: %s", capturedBody)
	}
	if resp.DirectTrigger.Text != "timeout" || len(resp.CandidateCauses) != 1 || usage.TotalTokens != 180 {
		t.Errorf("unexpected stream response or usage: resp=%+v usage=%+v", resp, usage)
	}
}

func TestValidateAnalysisResponseWithContext(t *testing.T) {
	validIDs := map[string]bool{"ev-1": true}
	badMacroFn := &llm.AnalysisResponse{
		DirectTrigger: card.DirectTrigger{
			Text:        "Triggered inside function LOG_ERR when rc < 0",
			EvidenceIDs: []string{"ev-1"},
		},
	}
	if err := llm.ValidateAnalysisResponseWithContext(badMacroFn, validIDs, []string{"LOG_ERR"}, "WriteBlock"); err == nil {
		t.Errorf("expected hallucination error when macro LOG_ERR is misidentified as function")
	}

	emptyStep := &llm.AnalysisResponse{
		DirectTrigger: card.DirectTrigger{Text: "rc < 0", EvidenceIDs: []string{"ev-1"}},
		Verification:  []card.VerificationStep{{StepID: "s1", Description: ""}},
	}
	if err := llm.ValidateAnalysisResponseWithContext(emptyStep, validIDs, nil, "WriteBlock"); err == nil {
		t.Errorf("expected error for empty verification step description")
	}
}
