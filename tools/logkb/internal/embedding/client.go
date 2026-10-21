package embedding

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"
	"time"
)

var (
	ErrDimensionMismatch = errors.New("embedding dimension mismatch")
	ErrNonFiniteVector   = errors.New("embedding contains NaN or Inf values")
	ErrZeroVector        = errors.New("embedding is a zero vector")
)

type EmbeddingRequest struct {
	Model string   `json:"model"`
	Input []string `json:"input"`
}

type EmbeddingResponse struct {
	Data []struct {
		Embedding []float32 `json:"embedding"`
		Index     int       `json:"index"`
	} `json:"data"`
}

// Client defines the interface for text embeddings.
type Client interface {
	EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error)
	EmbedQuery(ctx context.Context, text string) ([]float32, error)
	Dimensions() int
}

type HTTPClient struct {
	BaseURL        string
	APIKey         string
	Model          string
	ExpectedDim    int
	Distance       string
	DocumentPrefix string
	QueryPrefix    string
	BatchSize      int
	HTTPClient     *http.Client
}

func NewHTTPClient(baseURL, apiKey, model string, dim int, distance, docPrefix, queryPrefix string, batchSize int, timeout time.Duration) *HTTPClient {
	if batchSize <= 0 {
		batchSize = 32
	}
	return &HTTPClient{
		BaseURL:        strings.TrimRight(baseURL, "/"),
		APIKey:         apiKey,
		Model:          model,
		ExpectedDim:    dim,
		Distance:       distance,
		DocumentPrefix: docPrefix,
		QueryPrefix:    queryPrefix,
		BatchSize:      batchSize,
		HTTPClient:     &http.Client{Timeout: timeout},
	}
}

func (c *HTTPClient) Dimensions() int {
	return c.ExpectedDim
}

func (c *HTTPClient) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	prefixed := make([]string, len(texts))
	for i, t := range texts {
		prefixed[i] = c.DocumentPrefix + t
	}
	return c.embedBatch(ctx, prefixed)
}

func (c *HTTPClient) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	vecs, err := c.embedBatch(ctx, []string{c.QueryPrefix + text})
	if err != nil {
		return nil, err
	}
	if len(vecs) == 0 {
		return nil, errors.New("empty embedding result")
	}
	return vecs[0], nil
}

func (c *HTTPClient) embedBatch(ctx context.Context, inputs []string) ([][]float32, error) {
	var allVectors [][]float32

	for i := 0; i < len(inputs); i += c.BatchSize {
		end := i + c.BatchSize
		if end > len(inputs) {
			end = len(inputs)
		}
		chunk := inputs[i:end]

		reqBody := EmbeddingRequest{
			Model: c.Model,
			Input: chunk,
		}
		raw, err := json.Marshal(reqBody)
		if err != nil {
			return nil, err
		}

		url := fmt.Sprintf("%s/embeddings", c.BaseURL)
		req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(raw))
		if err != nil {
			return nil, err
		}

		req.Header.Set("Content-Type", "application/json")
		if c.APIKey != "" {
			req.Header.Set("Authorization", "Bearer "+c.APIKey)
		}

		resp, err := c.HTTPClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()

		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			return nil, fmt.Errorf("embedding server error HTTP %d: %s", resp.StatusCode, string(b))
		}

		var embResp EmbeddingResponse
		if err := json.NewDecoder(resp.Body).Decode(&embResp); err != nil {
			return nil, err
		}

		for _, item := range embResp.Data {
			vec := item.Embedding
			if err := ValidateAndNormalize(vec, c.ExpectedDim, c.Distance == "Cosine"); err != nil {
				return nil, err
			}
			allVectors = append(allVectors, vec)
		}
	}

	return allVectors, nil
}

// ValidateAndNormalize checks dimension, non-finiteness, and normalizes vector for Cosine distance.
func ValidateAndNormalize(vec []float32, expectedDim int, normalize bool) error {
	if len(vec) != expectedDim {
		return fmt.Errorf("%w: expected %d, got %d", ErrDimensionMismatch, expectedDim, len(vec))
	}

	var sumSq float64
	for _, val := range vec {
		if math.IsNaN(float64(val)) || math.IsInf(float64(val), 0) {
			return ErrNonFiniteVector
		}
		sumSq += float64(val * val)
	}

	if sumSq == 0 {
		return ErrZeroVector
	}

	if normalize {
		norm := float32(math.Sqrt(sumSq))
		for i := range vec {
			vec[i] /= norm
		}
	}

	return nil
}

// MockClient is an offline deterministic mock for testing embeddings.
type MockClient struct {
	Dim int
}

func (m *MockClient) Dimensions() int {
	if m.Dim <= 0 {
		return 1536
	}
	return m.Dim
}

func (m *MockClient) EmbedDocuments(ctx context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		vec := make([]float32, m.Dimensions())
		vec[0] = 1.0
		out[i] = vec
	}
	return out, nil
}

func (m *MockClient) EmbedQuery(ctx context.Context, text string) ([]float32, error) {
	vec := make([]float32, m.Dimensions())
	vec[0] = 1.0
	return vec, nil
}
