package llm_test

import (
	"context"
	"errors"
	"testing"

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
