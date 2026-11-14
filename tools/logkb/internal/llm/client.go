package llm

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
)

var (
	ErrQuotaExceeded = errors.New("rate limit or quota exceeded (429)")
	ErrAuthFailed    = errors.New("authentication failed (401/403)")
	ErrInvalidJSON   = errors.New("model returned invalid JSON")
	ErrEmptyAnalysis = errors.New("model returned empty analysis (missing direct_trigger and candidate_causes)")
)

// ValidateAnalysisResponse verifies structural completeness and optional evidence_id grounding.
func ValidateAnalysisResponse(resp *AnalysisResponse, validEvidenceIDs map[string]bool) error {
	if resp == nil {
		return ErrEmptyAnalysis
	}
	if strings.TrimSpace(resp.DirectTrigger.Text) == "" && len(resp.CandidateCauses) == 0 {
		return ErrEmptyAnalysis
	}
	for _, cause := range resp.CandidateCauses {
		if cause.EvidenceLevel == "human_verified" {
			return fmt.Errorf("model illegally produced 'human_verified' cause %s", cause.CauseID)
		}
	}
	if len(validEvidenceIDs) > 0 {
		for _, id := range resp.DirectTrigger.EvidenceIDs {
			if id != "" && !validEvidenceIDs[id] {
				return fmt.Errorf("direct_trigger references unknown evidence_id %q", id)
			}
		}
		for _, cause := range resp.CandidateCauses {
			for _, id := range cause.EvidenceIDs {
				if id != "" && !validEvidenceIDs[id] {
					return fmt.Errorf("candidate_cause %q references unknown evidence_id %q", cause.CauseID, id)
				}
			}
		}
		for _, edge := range resp.Propagation {
			if edge.FromEvidenceID != "" && !validEvidenceIDs[edge.FromEvidenceID] {
				return fmt.Errorf("propagation from_evidence_id %q not found in bundle", edge.FromEvidenceID)
			}
			if edge.ToEvidenceID != "" && !validEvidenceIDs[edge.ToEvidenceID] {
				return fmt.Errorf("propagation to_evidence_id %q not found in bundle", edge.ToEvidenceID)
			}
		}
	}
	return nil
}

// AnalysisRequest represents the payload for the LLM analysis call.
type AnalysisRequest struct {
	Model       string    `json:"model"`
	Temperature float64   `json:"temperature"`
	Messages    []Message `json:"messages"`
}

type Message struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

type AnalysisResponse struct {
	DirectTrigger   card.DirectTrigger      `json:"direct_trigger"`
	Propagation     []card.PropagationEdge  `json:"propagation"`
	CandidateCauses []card.CandidateCause   `json:"candidate_causes"`
	Verification    []card.VerificationStep `json:"verification_steps"`
	RecoverySignals []string                `json:"recovery_signals"`
	Limitations     []string                `json:"limitations"`
}

type UsageInfo struct {
	PromptTokens     int `json:"prompt_tokens"`
	CompletionTokens int `json:"completion_tokens"`
	TotalTokens      int `json:"total_tokens"`
}

// Client defines the interface for interacting with the analysis model.
type Client interface {
	AnalyzeLogSite(ctx context.Context, systemPrompt, userContext string) (*AnalysisResponse, *UsageInfo, error)
}

// HTTPClient is an OpenAI-compatible REST client.
type HTTPClient struct {
	BaseURL    string
	APIKey     string
	Model      string
	HTTPClient *http.Client
}

func NewHTTPClient(baseURL, apiKey, model string, timeout time.Duration) *HTTPClient {
	return &HTTPClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		Model:   model,
		HTTPClient: &http.Client{
			Timeout: timeout,
		},
	}
}

func (c *HTTPClient) AnalyzeLogSite(ctx context.Context, systemPrompt, userContext string) (*AnalysisResponse, *UsageInfo, error) {
	reqBody := AnalysisRequest{
		Model:       c.Model,
		Temperature: 0,
		Messages: []Message{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: userContext},
		},
	}

	rawBody, err := json.Marshal(reqBody)
	if err != nil {
		return nil, nil, err
	}

	url := fmt.Sprintf("%s/chat/completions", c.BaseURL)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(rawBody))
	if err != nil {
		return nil, nil, err
	}

	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIKey)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("llm request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, nil, ErrAuthFailed
	}
	if resp.StatusCode == 429 {
		return nil, nil, ErrQuotaExceeded
	}
	if resp.StatusCode != http.StatusOK {
		respBytes, _ := io.ReadAll(resp.Body)
		return nil, nil, fmt.Errorf("llm server returned HTTP %d: %s", resp.StatusCode, string(respBytes))
	}

	var chatResp struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
		Usage UsageInfo `json:"usage"`
	}

	if err := json.NewDecoder(resp.Body).Decode(&chatResp); err != nil {
		return nil, nil, fmt.Errorf("failed to decode completion response: %w", err)
	}

	if len(chatResp.Choices) == 0 {
		return nil, nil, errors.New("empty choices from llm response")
	}

	content := strings.TrimSpace(chatResp.Choices[0].Message.Content)
	// Strip markdown code fences if present
	if strings.HasPrefix(content, "```") {
		lines := strings.Split(content, "\n")
		if len(lines) >= 2 {
			content = strings.Join(lines[1:len(lines)-1], "\n")
		}
	}

	var parsed AnalysisResponse
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		return nil, &chatResp.Usage, fmt.Errorf("%w: %v", ErrInvalidJSON, err)
	}

	// Validate semantics: no human_verified allowed from model
	for _, cause := range parsed.CandidateCauses {
		if cause.EvidenceLevel == "human_verified" {
			return nil, &chatResp.Usage, fmt.Errorf("model illegally produced 'human_verified' cause %s", cause.CauseID)
		}
	}

	return &parsed, &chatResp.Usage, nil
}

// MockClient is a deterministic mock for unit and integration tests.
type MockClient struct {
	ShouldFailAuth  bool
	ShouldFailQuota bool
	InvalidJSON     bool
	IllegalCause    bool
	FixedResponse   *AnalysisResponse
	TokenUsage      UsageInfo
}

func (m *MockClient) AnalyzeLogSite(ctx context.Context, systemPrompt, userContext string) (*AnalysisResponse, *UsageInfo, error) {
	if m.ShouldFailAuth {
		return nil, nil, ErrAuthFailed
	}
	if m.ShouldFailQuota {
		return nil, nil, ErrQuotaExceeded
	}
	if m.InvalidJSON {
		return nil, &m.TokenUsage, ErrInvalidJSON
	}
	if m.IllegalCause {
		return nil, &m.TokenUsage, errors.New("model illegally produced 'human_verified' cause")
	}
	if m.FixedResponse != nil {
		return m.FixedResponse, &m.TokenUsage, nil
	}

	return &AnalysisResponse{
		DirectTrigger: card.DirectTrigger{
			Text:        "Source condition triggered log call",
			EvidenceIDs: []string{"ev-1"},
		},
		Propagation: []card.PropagationEdge{
			{
				FromEvidenceID: "ev-1",
				ToEvidenceID:   "ev-2",
				RelationType:   "returns_error_from",
				Description:    "error returned to caller",
			},
		},
		CandidateCauses: []card.CandidateCause{
			{
				CauseID:       "cause-1",
				Description:   "Resource exhaustion on storage peer",
				EvidenceLevel: "source_supported",
				EvidenceIDs:   []string{"ev-1"},
			},
		},
		Verification: []card.VerificationStep{
			{
				StepID:      "step-1",
				Description: "Inspect node metrics",
			},
		},
		Limitations: []string{},
	}, &UsageInfo{PromptTokens: 250, CompletionTokens: 120, TotalTokens: 370}, nil
}
