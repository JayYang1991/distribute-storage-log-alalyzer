package retrieval

import (
	"context"
	"sort"
	"strings"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/embedding"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/qdrant"
)

const DefaultRRFK = 60

type Engine struct {
	qdrantClient    qdrant.Client
	embeddingClient embedding.Client
	profileID       string
	generationID    string
}

func NewEngine(qClient qdrant.Client, embClient embedding.Client, profileID, genID string) *Engine {
	return &Engine{
		qdrantClient:    qClient,
		embeddingClient: embClient,
		profileID:       profileID,
		generationID:    genID,
	}
}

type QueryInput struct {
	RepoID       string
	SourceCommit string
	LogText      string
	Module       string
	TopK         int
}

type QueryMatch struct {
	CardID            string                 `json:"card_id"`
	MatchedBy         []string               `json:"matched_by"`
	MatchedParameters map[string]string      `json:"matched_parameters"`
	MatchConfidence   string                 `json:"match_confidence"`
	Score             float64                `json:"score"`
	Card              map[string]interface{} `json:"card"`
}

type QueryResult struct {
	GenerationID       string       `json:"generation_id"`
	EmbeddingProfileID string       `json:"embedding_profile_id"`
	Status             string       `json:"status"` // matched, no_match, ambiguous, degraded
	Degraded           bool         `json:"degraded"`
	VersionMatch       string       `json:"version_match"` // exact, relaxed, none
	Matches            []QueryMatch `json:"matches"`
	Warnings           []string     `json:"warnings"`
}

// Search performs dual-vector querying and Reciprocal Rank Fusion (RRF).
func (e *Engine) Search(ctx context.Context, collectionName string, input QueryInput) (*QueryResult, error) {
	if input.TopK <= 0 {
		input.TopK = 5
	}

	result := &QueryResult{
		GenerationID:       e.generationID,
		EmbeddingProfileID: e.profileID,
		Status:             "no_match",
		Degraded:           false,
		VersionMatch:       "exact",
		Matches:            make([]QueryMatch, 0),
		Warnings:           make([]string, 0),
	}

	// 1. Generate query embedding
	var queryVec []float32
	var embErr error
	if e.embeddingClient != nil {
		queryVec, embErr = e.embeddingClient.EmbedQuery(ctx, input.LogText)
	}

	if embErr != nil || queryVec == nil {
		result.Degraded = true
		result.Warnings = append(result.Warnings, "Embedding service unavailable; downgraded to keyword/template only")
		return result, nil
	}

	// 2. Query log_dense and cause_dense
	logPoints, err := e.qdrantClient.QueryVectors(ctx, collectionName, "log_dense", queryVec, 20)
	if err != nil {
		return nil, err
	}
	causePoints, err := e.qdrantClient.QueryVectors(ctx, collectionName, "cause_dense", queryVec, 20)
	if err != nil {
		return nil, err
	}

	// 3. Reciprocal Rank Fusion (RRF)
	type fusionCandidate struct {
		point     qdrant.ScoredPoint
		rrfScore  float64
		matchedBy []string
	}
	candMap := make(map[string]*fusionCandidate)

	for rank, pt := range logPoints {
		c, ok := candMap[pt.ID]
		if !ok {
			c = &fusionCandidate{point: pt, matchedBy: []string{"log_dense"}}
			candMap[pt.ID] = c
		} else {
			c.matchedBy = append(c.matchedBy, "log_dense")
		}
		c.rrfScore += 1.0 / float64(DefaultRRFK+rank+1)
	}

	for rank, pt := range causePoints {
		c, ok := candMap[pt.ID]
		if !ok {
			c = &fusionCandidate{point: pt, matchedBy: []string{"cause_dense"}}
			candMap[pt.ID] = c
		} else {
			c.matchedBy = append(c.matchedBy, "cause_dense")
		}
		c.rrfScore += 1.0 / float64(DefaultRRFK+rank+1)
	}

	var candidates []*fusionCandidate
	for _, c := range candMap {
		candidates = append(candidates, c)
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].rrfScore > candidates[j].rrfScore
	})

	// 4. Build top-K matches
	for i := 0; i < len(candidates) && i < input.TopK; i++ {
		cand := candidates[i]
		cardObj, _ := cand.point.Payload["card"].(map[string]interface{})
		cardID, _ := cand.point.Payload["card_id"].(string)

		result.Matches = append(result.Matches, QueryMatch{
			CardID:            cardID,
			MatchedBy:         cand.matchedBy,
			MatchedParameters: make(map[string]string),
			MatchConfidence:   "uncalibrated",
			Score:             cand.rrfScore,
			Card:              cardObj,
		})
	}

	if len(result.Matches) > 0 {
		result.Status = "matched"
	}

	return result, nil
}
