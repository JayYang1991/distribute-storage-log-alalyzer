package qdrant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
)

var (
	ErrCollectionNotFound = errors.New("qdrant collection not found")
	ErrAliasConflict      = errors.New("qdrant alias conflict")
)

type Client interface {
	CreateStagingCollection(ctx context.Context, collectionName string, dim int, distance string) error
	CreatePayloadIndexes(ctx context.Context, collectionName string) error
	UpsertBatch(ctx context.Context, collectionName string, points []PointRecord) error
	ActivateAlias(ctx context.Context, aliasName, targetCollection string) (string, error)
	QueryVectors(ctx context.Context, collectionName, vectorName string, vector []float32, topK int) ([]ScoredPoint, error)
}

// FilteredQueryClient is an optional extension supporting server-side payload filtering and scroll fallback.
type FilteredQueryClient interface {
	QueryVectorsFiltered(ctx context.Context, collectionName, vectorName string, vector []float32, topK int, filters map[string]string) ([]ScoredPoint, error)
	ScrollByPayload(ctx context.Context, collectionName string, filters map[string]string, limit int) ([]ScoredPoint, error)
	ScrollByTextQuery(ctx context.Context, collectionName, textQuery string, filters map[string]string, limit int) ([]ScoredPoint, error)
}

// SparseQueryClient is an optional extension supporting server-side sparse vector recall.
type SparseQueryClient interface {
	QuerySparseVectors(ctx context.Context, collectionName, vectorName string, vec SparseVector, topK int) ([]ScoredPoint, error)
}

type SparseVector struct {
	Indices []uint32  `json:"indices"`
	Values  []float32 `json:"values"`
}

type PointRecord struct {
	ID            string                  `json:"id"`
	Vector        map[string][]float32    `json:"vector"`
	SparseVectors map[string]SparseVector `json:"sparse_vectors,omitempty"`
	Payload       map[string]interface{}  `json:"payload"`
}

type ScoredPoint struct {
	ID      string                 `json:"id"`
	Score   float32                `json:"score"`
	Payload map[string]interface{} `json:"payload"`
}

type HTTPClient struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
}

func NewHTTPClient(baseURL, apiKey string, timeout time.Duration) *HTTPClient {
	return &HTTPClient{
		BaseURL: strings.TrimRight(baseURL, "/"),
		APIKey:  apiKey,
		HTTPClient: &http.Client{
			Timeout: timeout,
		},
	}
}

func (c *HTTPClient) CreateStagingCollection(ctx context.Context, collectionName string, dim int, distance string) error {
	dist := "Cosine"
	if distance != "" {
		dist = distance
	}

	payload := map[string]interface{}{
		"vectors": map[string]interface{}{
			"log_dense": map[string]interface{}{
				"size":     dim,
				"distance": dist,
			},
			"cause_dense": map[string]interface{}{
				"size":     dim,
				"distance": dist,
			},
		},
		"sparse_vectors": map[string]interface{}{
			"sparse_bm25": map[string]interface{}{},
		},
	}
	body, _ := json.Marshal(payload)

	url := fmt.Sprintf("%s/collections/%s", c.BaseURL, collectionName)
	req, err := http.NewRequestWithContext(ctx, "PUT", url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("api-key", c.APIKey)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("create collection failed with status %d: %s", resp.StatusCode, string(b))
	}

	return nil
}

func (c *HTTPClient) CreatePayloadIndexes(ctx context.Context, collectionName string) error {
	fields := []string{"repo_id", "source_commit", "template_id", "module", "level", "parse_quality"}
	for _, field := range fields {
		c.createFieldIndex(ctx, collectionName, field, "keyword")
	}
	c.createFieldIndex(ctx, collectionName, "search_text", "text")
	return nil
}

func (c *HTTPClient) createFieldIndex(ctx context.Context, collectionName, field, schema string) {
	url := fmt.Sprintf("%s/collections/%s/index", c.BaseURL, collectionName)
	body, _ := json.Marshal(map[string]interface{}{
		"field_name":   field,
		"field_schema": schema,
	})
	req, _ := http.NewRequestWithContext(ctx, "PUT", url, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("api-key", c.APIKey)
	}
	resp, err := c.HTTPClient.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}

func (c *HTTPClient) UpsertBatch(ctx context.Context, collectionName string, points []PointRecord) error {
	wirePoints := make([]map[string]interface{}, 0, len(points))
	for _, p := range points {
		vecMap := make(map[string]interface{}, len(p.Vector)+len(p.SparseVectors))
		for k, v := range p.Vector {
			vecMap[k] = v
		}
		for k, sv := range p.SparseVectors {
			if len(sv.Indices) > 0 {
				vecMap[k] = map[string]interface{}{
					"indices": sv.Indices,
					"values":  sv.Values,
				}
			}
		}
		wirePoints = append(wirePoints, map[string]interface{}{
			"id":      p.ID,
			"vector":  vecMap,
			"payload": p.Payload,
		})
	}
	payload := map[string]interface{}{
		"points": wirePoints,
	}
	body, _ := json.Marshal(payload)

	url := fmt.Sprintf("%s/collections/%s/points?wait=true", c.BaseURL, collectionName)
	req, err := http.NewRequestWithContext(ctx, "PUT", url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("api-key", c.APIKey)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("upsert points failed with status %d: %s", resp.StatusCode, string(b))
	}
	return nil
}

func (c *HTTPClient) getExistingAliasTarget(ctx context.Context, aliasName string) string {
	url := fmt.Sprintf("%s/aliases", c.BaseURL)
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return ""
	}
	if c.APIKey != "" {
		req.Header.Set("api-key", c.APIKey)
	}
	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return ""
	}
	var out struct {
		Result struct {
			Aliases []struct {
				AliasName      string `json:"alias_name"`
				CollectionName string `json:"collection_name"`
			} `json:"aliases"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return ""
	}
	for _, a := range out.Result.Aliases {
		if a.AliasName == aliasName {
			return a.CollectionName
		}
	}
	return ""
}

func (c *HTTPClient) ActivateAlias(ctx context.Context, aliasName, targetCollection string) (string, error) {
	prev := c.getExistingAliasTarget(ctx, aliasName)
	actions := make([]map[string]interface{}, 0, 2)
	if prev != "" {
		actions = append(actions, map[string]interface{}{
			"delete_alias": map[string]string{
				"alias_name": aliasName,
			},
		})
	}
	actions = append(actions, map[string]interface{}{
		"create_alias": map[string]string{
			"collection_name": targetCollection,
			"alias_name":      aliasName,
		},
	})
	payload := map[string]interface{}{
		"actions": actions,
	}
	body, _ := json.Marshal(payload)

	url := fmt.Sprintf("%s/collections/aliases", c.BaseURL)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("api-key", c.APIKey)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return "", fmt.Errorf("alias update failed with status %d: %s", resp.StatusCode, string(b))
	}

	return prev, nil
}

func (c *HTTPClient) QueryVectors(ctx context.Context, collectionName, vectorName string, vector []float32, topK int) ([]ScoredPoint, error) {
	return c.QueryVectorsFiltered(ctx, collectionName, vectorName, vector, topK, nil)
}

func buildQdrantFilter(filters map[string]string) map[string]interface{} {
	if len(filters) == 0 {
		return nil
	}
	var must []map[string]interface{}
	for k, v := range filters {
		if v == "" {
			continue
		}
		must = append(must, map[string]interface{}{
			"key":   k,
			"match": map[string]interface{}{"value": v},
		})
	}
	if len(must) == 0 {
		return nil
	}
	return map[string]interface{}{"must": must}
}

func (c *HTTPClient) QueryVectorsFiltered(ctx context.Context, collectionName, vectorName string, vector []float32, topK int, filters map[string]string) ([]ScoredPoint, error) {
	payload := map[string]interface{}{
		"vector": map[string]interface{}{
			"name":   vectorName,
			"vector": vector,
		},
		"limit":        topK,
		"with_payload": true,
	}
	if f := buildQdrantFilter(filters); f != nil {
		payload["filter"] = f
	}
	body, _ := json.Marshal(payload)

	url := fmt.Sprintf("%s/collections/%s/points/search", c.BaseURL, collectionName)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("api-key", c.APIKey)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("vector search failed with status %d: %s", resp.StatusCode, string(b))
	}

	var searchResp struct {
		Result []ScoredPoint `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&searchResp); err != nil {
		return nil, err
	}

	return searchResp.Result, nil
}

func (c *HTTPClient) ScrollByPayload(ctx context.Context, collectionName string, filters map[string]string, limit int) ([]ScoredPoint, error) {
	if limit <= 0 {
		limit = 50
	}
	payload := map[string]interface{}{
		"limit":        limit,
		"with_payload": true,
	}
	if f := buildQdrantFilter(filters); f != nil {
		payload["filter"] = f
	}
	body, _ := json.Marshal(payload)

	url := fmt.Sprintf("%s/collections/%s/points/scroll", c.BaseURL, collectionName)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("api-key", c.APIKey)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("scroll failed with status %d: %s", resp.StatusCode, string(b))
	}

	var scrollResp struct {
		Result struct {
			Points []ScoredPoint `json:"points"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&scrollResp); err != nil {
		return nil, err
	}
	return scrollResp.Result.Points, nil
}

func (c *HTTPClient) ScrollByTextQuery(ctx context.Context, collectionName, textQuery string, filters map[string]string, limit int) ([]ScoredPoint, error) {
	if limit <= 0 {
		limit = 200
	}
	var must []map[string]interface{}
	for k, v := range filters {
		if v == "" {
			continue
		}
		must = append(must, map[string]interface{}{
			"key":   k,
			"match": map[string]interface{}{"value": v},
		})
	}
	if strings.TrimSpace(textQuery) != "" {
		must = append(must, map[string]interface{}{
			"key":   "search_text",
			"match": map[string]interface{}{"text": strings.TrimSpace(textQuery)},
		})
	}
	var allPoints []ScoredPoint
	var offset interface{}
	url := fmt.Sprintf("%s/collections/%s/points/scroll", c.BaseURL, collectionName)

	for page := 0; page < 5 && len(allPoints) < limit; page++ {
		remaining := limit - len(allPoints)
		payload := map[string]interface{}{
			"limit":        remaining,
			"with_payload": true,
		}
		if len(must) > 0 {
			payload["filter"] = map[string]interface{}{"must": must}
		}
		if offset != nil {
			payload["offset"] = offset
		}
		body, _ := json.Marshal(payload)

		req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
		if err != nil {
			return nil, err
		}
		req.Header.Set("Content-Type", "application/json")
		if c.APIKey != "" {
			req.Header.Set("api-key", c.APIKey)
		}

		resp, err := c.HTTPClient.Do(req)
		if err != nil {
			return nil, err
		}

		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(resp.Body)
			resp.Body.Close()
			return nil, fmt.Errorf("text scroll failed with status %d: %s", resp.StatusCode, string(b))
		}

		var scrollResp struct {
			Result struct {
				Points         []ScoredPoint `json:"points"`
				NextPageOffset interface{}   `json:"next_page_offset"`
			} `json:"result"`
		}
		decErr := json.NewDecoder(resp.Body).Decode(&scrollResp)
		resp.Body.Close()
		if decErr != nil {
			return nil, decErr
		}
		allPoints = append(allPoints, scrollResp.Result.Points...)
		if scrollResp.Result.NextPageOffset == nil || len(scrollResp.Result.Points) == 0 {
			break
		}
		offset = scrollResp.Result.NextPageOffset
	}
	return allPoints, nil
}

func (c *HTTPClient) QuerySparseVectors(ctx context.Context, collectionName, vectorName string, vec SparseVector, topK int) ([]ScoredPoint, error) {
	if len(vec.Indices) == 0 {
		return nil, nil
	}
	payload := map[string]interface{}{
		"vector": map[string]interface{}{
			"name": vectorName,
			"vector": map[string]interface{}{
				"indices": vec.Indices,
				"values":  vec.Values,
			},
		},
		"limit":        topK,
		"with_payload": true,
	}
	body, _ := json.Marshal(payload)

	url := fmt.Sprintf("%s/collections/%s/points/search", c.BaseURL, collectionName)
	req, err := http.NewRequestWithContext(ctx, "POST", url, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	if c.APIKey != "" {
		req.Header.Set("api-key", c.APIKey)
	}

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("sparse search failed with status %d: %s", resp.StatusCode, string(b))
	}

	var searchResp struct {
		Result []ScoredPoint `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&searchResp); err != nil {
		return nil, err
	}
	return searchResp.Result, nil
}

// MockClient is an in-memory mock implementation of Qdrant client for offline testing.
type MockClient struct {
	Collections map[string][]PointRecord
	Aliases     map[string]string
}

func NewMockClient() *MockClient {
	return &MockClient{
		Collections: make(map[string][]PointRecord),
		Aliases:     make(map[string]string),
	}
}

func (m *MockClient) CreateStagingCollection(ctx context.Context, collectionName string, dim int, distance string) error {
	m.Collections[collectionName] = make([]PointRecord, 0)
	return nil
}

func (m *MockClient) CreatePayloadIndexes(ctx context.Context, collectionName string) error {
	return nil
}

func (m *MockClient) UpsertBatch(ctx context.Context, collectionName string, points []PointRecord) error {
	m.Collections[collectionName] = append(m.Collections[collectionName], points...)
	return nil
}

func (m *MockClient) ActivateAlias(ctx context.Context, aliasName, targetCollection string) (string, error) {
	prev := m.Aliases[aliasName]
	m.Aliases[aliasName] = targetCollection
	return prev, nil
}

func (m *MockClient) QueryVectors(ctx context.Context, collectionName, vectorName string, vector []float32, topK int) ([]ScoredPoint, error) {
	return m.QueryVectorsFiltered(ctx, collectionName, vectorName, vector, topK, nil)
}

func matchesMockFilters(payload map[string]interface{}, filters map[string]string) bool {
	for k, v := range filters {
		if v == "" {
			continue
		}
		pv, _ := payload[k].(string)
		if pv != v {
			return false
		}
	}
	return true
}

func (m *MockClient) QueryVectorsFiltered(ctx context.Context, collectionName, vectorName string, vector []float32, topK int, filters map[string]string) ([]ScoredPoint, error) {
	points, ok := m.Collections[collectionName]
	if !ok {
		return nil, ErrCollectionNotFound
	}

	if topK <= 0 {
		topK = 5
	}

	type scoredItem struct {
		pt    PointRecord
		score float32
	}
	var ranked []scoredItem

	for _, p := range points {
		if !matchesMockFilters(p.Payload, filters) {
			continue
		}
		vec, exists := p.Vector[vectorName]
		if !exists || len(vec) == 0 {
			continue
		}
		sim := CosineSimilarity(vector, vec)
		ranked = append(ranked, scoredItem{pt: p, score: sim})
	}

	sort.Slice(ranked, func(i, j int) bool {
		return ranked[i].score > ranked[j].score
	})

	var scored []ScoredPoint
	for i := 0; i < len(ranked) && i < topK; i++ {
		scored = append(scored, ScoredPoint{
			ID:      ranked[i].pt.ID,
			Score:   ranked[i].score,
			Payload: ranked[i].pt.Payload,
		})
	}
	return scored, nil
}

func (m *MockClient) ScrollByPayload(ctx context.Context, collectionName string, filters map[string]string, limit int) ([]ScoredPoint, error) {
	points, ok := m.Collections[collectionName]
	if !ok {
		return nil, ErrCollectionNotFound
	}
	if limit <= 0 {
		limit = 50
	}
	var out []ScoredPoint
	for _, p := range points {
		if !matchesMockFilters(p.Payload, filters) {
			continue
		}
		out = append(out, ScoredPoint{
			ID:      p.ID,
			Score:   0.5,
			Payload: p.Payload,
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (m *MockClient) ScrollByTextQuery(ctx context.Context, collectionName, textQuery string, filters map[string]string, limit int) ([]ScoredPoint, error) {
	points, ok := m.Collections[collectionName]
	if !ok {
		return nil, ErrCollectionNotFound
	}
	if limit <= 0 {
		limit = 200
	}
	qLower := strings.ToLower(strings.TrimSpace(textQuery))
	var out []ScoredPoint
	for _, p := range points {
		if !matchesMockFilters(p.Payload, filters) {
			continue
		}
		if qLower != "" {
			sText, _ := p.Payload["search_text"].(string)
			sLower := strings.ToLower(sText)
			if sLower != "" && !strings.Contains(sLower, qLower) && !strings.Contains(qLower, sLower) {
				continue
			}
		}
		out = append(out, ScoredPoint{
			ID:      p.ID,
			Score:   0.6,
			Payload: p.Payload,
		})
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (m *MockClient) QuerySparseVectors(ctx context.Context, collectionName, vectorName string, vec SparseVector, topK int) ([]ScoredPoint, error) {
	points, ok := m.Collections[collectionName]
	if !ok {
		return nil, ErrCollectionNotFound
	}
	if topK <= 0 {
		topK = 5
	}
	qMap := make(map[uint32]float32, len(vec.Indices))
	for i, idx := range vec.Indices {
		if i < len(vec.Values) {
			qMap[idx] = vec.Values[i]
		}
	}
	type scoredItem struct {
		pt    PointRecord
		score float32
	}
	var ranked []scoredItem
	for _, p := range points {
		sv, exists := p.SparseVectors[vectorName]
		if !exists || len(sv.Indices) == 0 {
			continue
		}
		var dot float32
		for i, idx := range sv.Indices {
			if i < len(sv.Values) {
				if qw, ok := qMap[idx]; ok {
					dot += qw * sv.Values[i]
				}
			}
		}
		if dot > 0 {
			ranked = append(ranked, scoredItem{pt: p, score: dot})
		}
	}
	sort.Slice(ranked, func(i, j int) bool {
		return ranked[i].score > ranked[j].score
	})
	var scored []ScoredPoint
	for i := 0; i < len(ranked) && i < topK; i++ {
		scored = append(scored, ScoredPoint{
			ID:      ranked[i].pt.ID,
			Score:   ranked[i].score,
			Payload: ranked[i].pt.Payload,
		})
	}
	return scored, nil
}

// CosineSimilarity computes cosine similarity between two float32 slices.
func CosineSimilarity(a, b []float32) float32 {
	if len(a) == 0 || len(b) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float32
	for i := 0; i < len(a); i++ {
		dot += a[i] * b[i]
		normA += a[i] * a[i]
		normB += b[i] * b[i]
	}
	if normA <= 0 || normB <= 0 {
		return 0
	}
	return dot / (float32(math.Sqrt(float64(normA))) * float32(math.Sqrt(float64(normB))))
}

// BuildPointPayload builds the standard KnowledgeCard projection payload.
func BuildPointPayload(c *card.KnowledgeCard, generationID, profileFingerprint string) map[string]interface{} {
	return map[string]interface{}{
		"card_id":              c.CardID,
		"generation_id":        generationID,
		"repo_id":              c.RepoID,
		"source_commit":        c.SourceCommit,
		"product_versions":     c.ProductVersions,
		"module":               c.Module,
		"language":             c.Language,
		"level":                c.Log.Level,
		"template_id":          c.TemplateID,
		"error_codes":          c.Log.ErrorCodes,
		"review_status":        c.Review.Status,
		"parse_quality":        c.ParseQuality,
		"embedding_profile_id": profileFingerprint,
		"search_text":          c.TemplateLiterals(),
		"template_literals":    c.TemplateLiterals(),
		"card":                 c,
	}
}
