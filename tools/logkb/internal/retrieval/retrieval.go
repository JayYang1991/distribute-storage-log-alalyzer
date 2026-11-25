package retrieval

import (
	"context"
	"encoding/json"
	"fmt"
	"hash/fnv"
	"math"
	"regexp"
	"sort"
	"strings"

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
	ContextLines []string
	Module       string
	TopK         int
	PrefixRegex  string
}

// ParsedRuntimeLog holds structured fields stripped from a macro-assembled runtime log line.
type ParsedRuntimeLog struct {
	RawText   string
	CleanBody string
	FuncName  string
	TID       string
	Line      string
	Level     string
}

var (
	reLeadingTimestamp = regexp.MustCompile(`^\d{4}[-/]\d{2}[-/]\d{2}[T\s]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?\s+`)
	reBracketToken     = regexp.MustCompile(`^\[([^\]]+)\]\s*`)
	reLevelToken       = regexp.MustCompile(`^(?:ERROR|ERR|WARN|WARNING|INFO|DEBUG|DBG|FATAL|CRIT|TRACE)\b[:\s]*`)
	reTidValue         = regexp.MustCompile(`(?i)^(?:tid|thread|thr)[:=]\s*([A-Za-z0-9_-]+)$`)
	reFuncLineValue    = regexp.MustCompile(`^([A-Za-z_~][A-Za-z0-9_~]*(?:::[A-Za-z_~][A-Za-z0-9_~]*)*)(?::(\d+))?$`)
	reFuncParenColon   = regexp.MustCompile(`^([A-Za-z_~][A-Za-z0-9_:~]*)\((?:tid[:=]?)?([0-9]+)\):\s*(.+)$`)
)

// ParseRuntimeLogPrefix strips macro-injected prefixes (e.g. [func:line][tid:123]) from runtime logs.
func ParseRuntimeLogPrefix(raw string, customPrefixRegex string) ParsedRuntimeLog {
	res := ParsedRuntimeLog{
		RawText:   raw,
		CleanBody: strings.TrimSpace(raw),
	}
	if res.CleanBody == "" {
		return res
	}

	if customPrefixRegex != "" {
		if re, err := regexp.Compile(customPrefixRegex); err == nil {
			if m := re.FindStringSubmatch(res.CleanBody); len(m) > 0 {
				for i, name := range re.SubexpNames() {
					if i >= len(m) {
						continue
					}
					switch strings.ToLower(name) {
					case "func", "function", "symbol":
						res.FuncName = m[i]
					case "tid", "thread":
						res.TID = m[i]
					case "line":
						res.Line = m[i]
					case "level":
						res.Level = strings.ToUpper(m[i])
					case "body", "msg", "message":
						res.CleanBody = strings.TrimSpace(m[i])
					}
				}
				if res.CleanBody == strings.TrimSpace(raw) {
					loc := re.FindStringIndex(res.CleanBody)
					if loc != nil && loc[0] == 0 && loc[1] < len(res.CleanBody) {
						res.CleanBody = strings.TrimSpace(res.CleanBody[loc[1]:])
					}
				}
				return res
			}
		}
	}

	s := res.CleanBody
	s = reLeadingTimestamp.ReplaceAllString(s, "")
	if m := reLevelToken.FindString(s); m != "" {
		res.Level = strings.ToUpper(strings.TrimRight(strings.TrimSpace(m), ":"))
		s = strings.TrimSpace(s[len(m):])
	}

	// Consume leading [token] blocks such as [ERR], [WriteBlock:142], [tid:10293]
	for i := 0; i < 6; i++ {
		m := reBracketToken.FindStringSubmatchIndex(s)
		if len(m) < 4 {
			break
		}
		tok := strings.TrimSpace(s[m[2]:m[3]])
		upperTok := strings.ToUpper(tok)
		consumed := false

		switch {
		case upperTok == "ERR" || upperTok == "ERROR" || upperTok == "WARN" || upperTok == "WARNING" ||
			upperTok == "INFO" || upperTok == "DEBUG" || upperTok == "DBG" || upperTok == "FATAL" || upperTok == "TRACE":
			if res.Level == "" {
				res.Level = upperTok
			}
			consumed = true
		case reTidValue.MatchString(tok):
			if tm := reTidValue.FindStringSubmatch(tok); len(tm) > 1 {
				res.TID = tm[1]
				consumed = true
			}
		case res.FuncName == "" && reFuncLineValue.MatchString(tok):
			if fm := reFuncLineValue.FindStringSubmatch(tok); len(fm) > 1 {
				// Avoid treating pure numeric tokens like [12345] as function names unless FuncName is already known
				if fm[1] != "" {
					res.FuncName = fm[1]
					if len(fm) > 2 {
						res.Line = fm[2]
					}
					consumed = true
				}
			}
		}

		if !consumed {
			// If we already saw a function name, a trailing numeric bracket [10293] is likely tid
			if res.FuncName != "" && isAllDigits(tok) && res.TID == "" {
				res.TID = tok
				consumed = true
			} else {
				break
			}
		}
		s = strings.TrimSpace(s[m[1]:])
	}

	// Also handle "WriteBlock(10293): message" style
	if res.FuncName == "" {
		if m := reFuncParenColon.FindStringSubmatch(s); len(m) == 4 {
			res.FuncName = m[1]
			res.TID = m[2]
			s = strings.TrimSpace(m[3])
		}
	}

	if s != "" {
		res.CleanBody = s
	}
	return res
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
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

	parsed := ParseRuntimeLogPrefix(input.LogText, input.PrefixRegex)
	queryText := parsed.CleanBody
	if queryText == "" {
		queryText = input.LogText
	}

	// 1. Generate query embedding using denoised body
	var queryVec []float32
	var embErr error
	if e.embeddingClient != nil {
		queryVec, embErr = e.embeddingClient.EmbedQuery(ctx, queryText)
	}

	if embErr != nil || queryVec == nil {
		result.Degraded = true
		result.Warnings = append(result.Warnings, "Embedding service unavailable; downgraded to keyword/template only")
		// Fallback to lexical/scroll search for both real Qdrant HTTPClient and MockClient
		var points []qdrant.ScoredPoint
		filters := buildSearchFilters(input)
		if fq, ok := e.qdrantClient.(qdrant.FilteredQueryClient); ok {
			if pts, sErr := fq.ScrollByTextQuery(ctx, collectionName, queryText, filters, 200); sErr == nil {
				points = pts
			}
			if len(points) == 0 {
				if pts, sErr := fq.ScrollByPayload(ctx, collectionName, filters, 500); sErr == nil {
					points = pts
				}
			}
			if len(points) == 0 && len(filters) > 0 {
				if pts, sErr := fq.ScrollByPayload(ctx, collectionName, nil, 500); sErr == nil {
					points = pts
				}
			}
		}
		if len(points) > 0 {
			lowerLog := strings.ToLower(queryText)
			for _, pt := range points {
				match := false
				matchedBy := "lexical_fallback"
				score := 0.85
				if sText, ok := pt.Payload["search_text"].(string); ok && sText != "" {
					lowerST := strings.ToLower(sText)
					if strings.Contains(lowerLog, lowerST) || (len(lowerLog) >= 6 && strings.Contains(lowerST, lowerLog)) {
						match = true
					}
				}
				cardObj := toCardMap(pt.Payload["card"])
				if !match && cardObj != nil {
					if logInfo, ok := cardObj["log"].(map[string]interface{}); ok {
						if rawFmt, ok := logInfo["raw_format"].(string); ok && rawFmt != "" {
							lowerRF := strings.ToLower(rawFmt)
							if strings.Contains(lowerLog, lowerRF) || (len(lowerLog) >= 6 && strings.Contains(lowerRF, lowerLog)) {
								match = true
							}
						}
					}
					if !match {
						if _, ok := matchCardTemplate(cardObj, queryText); ok {
							match = true
						} else if pScore, _, ok := partialTemplateOrAnchorMatch(cardObj, queryText); ok {
							match = true
							matchedBy = "partial_lexical_fallback"
							score = 0.65 + pScore*10.0
						}
					}
				}
				if match {
					cardID, _ := pt.Payload["card_id"].(string)
					matchedParams := make(map[string]string)
					if parsed.FuncName != "" {
						matchedParams["func"] = parsed.FuncName
					}
					if parsed.TID != "" {
						matchedParams["tid"] = parsed.TID
					}
					result.Matches = append(result.Matches, QueryMatch{
						CardID:            cardID,
						MatchedBy:         []string{matchedBy},
						MatchedParameters: matchedParams,
						MatchConfidence:   "medium",
						Score:             score,
						Card:              cardObj,
					})
					if len(result.Matches) >= input.TopK {
						break
					}
				}
			}
			if len(result.Matches) > 0 {
				result.Status = "matched"
			}
		}
		return result, nil
	}

	// 2. Query log_dense and cause_dense (with server-side payload filter when supported, fallback to unfiltered if empty)
	filters := buildSearchFilters(input)
	var logPoints, causePoints []qdrant.ScoredPoint
	var err error
	if fq, ok := e.qdrantClient.(qdrant.FilteredQueryClient); ok && len(filters) > 0 {
		logPoints, err = fq.QueryVectorsFiltered(ctx, collectionName, "log_dense", queryVec, 20, filters)
		if err != nil {
			return nil, err
		}
		causePoints, err = fq.QueryVectorsFiltered(ctx, collectionName, "cause_dense", queryVec, 20, filters)
		if err != nil {
			return nil, err
		}
	}
	if len(logPoints) == 0 && len(causePoints) == 0 {
		logPoints, err = e.qdrantClient.QueryVectors(ctx, collectionName, "log_dense", queryVec, 20)
		if err != nil {
			return nil, err
		}
		causePoints, err = e.qdrantClient.QueryVectors(ctx, collectionName, "cause_dense", queryVec, 20)
		if err != nil {
			return nil, err
		}
	}

	// 2b. Optional server-side Sparse BM25 recall channel
	var sparsePoints []qdrant.ScoredPoint
	qSparse := BuildSparseBM25Vector(queryText)
	if sq, ok := e.qdrantClient.(qdrant.SparseQueryClient); ok && len(qSparse) > 0 {
		if sPts, sErr := sq.QuerySparseVectors(ctx, collectionName, "sparse_bm25", toQdrantSparseVector(qSparse), 20); sErr == nil {
			sparsePoints = sPts
		}
	}

	// 3. Reciprocal Rank Fusion (RRF) + Symbol/Template/Partial/Semantic Reranking
	type fusionCandidate struct {
		point         qdrant.ScoredPoint
		cardObj       map[string]interface{}
		rrfScore      float64
		maxDenseScore float32
		matchedBy     []string
		params        map[string]string
		confidence    string
	}
	candMap := make(map[string]*fusionCandidate)

	for rank, pt := range logPoints {
		c, ok := candMap[pt.ID]
		if !ok {
			c = &fusionCandidate{point: pt, maxDenseScore: pt.Score, matchedBy: []string{"log_dense"}, confidence: "uncalibrated"}
			candMap[pt.ID] = c
		} else {
			c.matchedBy = append(c.matchedBy, "log_dense")
			if pt.Score > c.maxDenseScore {
				c.maxDenseScore = pt.Score
			}
		}
		c.rrfScore += 1.0 / float64(DefaultRRFK+rank+1)
	}

	for rank, pt := range causePoints {
		c, ok := candMap[pt.ID]
		if !ok {
			c = &fusionCandidate{point: pt, maxDenseScore: pt.Score, matchedBy: []string{"cause_dense"}, confidence: "uncalibrated"}
			candMap[pt.ID] = c
		} else {
			c.matchedBy = append(c.matchedBy, "cause_dense")
			if pt.Score > c.maxDenseScore {
				c.maxDenseScore = pt.Score
			}
		}
		c.rrfScore += 1.0 / float64(DefaultRRFK+rank+1)
	}

	for rank, pt := range sparsePoints {
		c, ok := candMap[pt.ID]
		if !ok {
			c = &fusionCandidate{point: pt, maxDenseScore: pt.Score, matchedBy: []string{"server_sparse_bm25"}, confidence: "uncalibrated"}
			candMap[pt.ID] = c
		} else {
			c.matchedBy = append(c.matchedBy, "server_sparse_bm25")
		}
		c.rrfScore += 1.0 / float64(DefaultRRFK+rank+1)
	}

	// Collect same-TID context lines and stack-trace frames if provided
	var tidContextText string
	if parsed.TID != "" && len(input.ContextLines) > 0 {
		var sb strings.Builder
		for _, cl := range input.ContextLines {
			cp := ParseRuntimeLogPrefix(cl, input.PrefixRegex)
			if cp.TID == parsed.TID && cp.CleanBody != "" {
				sb.WriteByte(' ')
				sb.WriteString(cp.CleanBody)
			}
		}
		tidContextText = strings.TrimSpace(sb.String())
	}
	stackFrames := ExtractStackTraceFrames(append(strings.Split(input.LogText, "\n"), input.ContextLines...))

	var candidates []*fusionCandidate
	for _, c := range candMap {
		c.cardObj = toCardMap(c.point.Payload["card"])
		c.params = make(map[string]string)
		if parsed.FuncName != "" {
			c.params["func"] = parsed.FuncName
		}
		if parsed.TID != "" {
			c.params["tid"] = parsed.TID
		}
		if c.cardObj != nil {
			if input.RepoID != "" {
				if rID, ok := c.point.Payload["repo_id"].(string); ok && rID != "" {
					if rID == input.RepoID {
						c.rrfScore += 0.005
					} else {
						c.rrfScore -= 0.010
					}
				}
			}
			if input.Module != "" {
				if mod, ok := c.point.Payload["module"].(string); ok && mod == input.Module {
					c.rrfScore += 0.005
				}
			}
			if parsed.FuncName != "" && cardMatchesSymbol(c.cardObj, parsed.FuncName) {
				c.rrfScore += 0.025
				c.matchedBy = append(c.matchedBy, "symbol_match")
				c.confidence = "medium"
			}
			if len(stackFrames) > 0 {
				for _, sf := range stackFrames {
					if cardMatchesSymbol(c.cardObj, sf) {
						c.rrfScore += 0.020
						c.matchedBy = append(c.matchedBy, "stack_frame_match")
						if c.confidence == "uncalibrated" {
							c.confidence = "medium"
						}
						break
					}
				}
			}
			if sim := SparseBM25Similarity(qSparse, BuildSparseBM25Vector(buildCardSparseText(c.cardObj))); sim > 0.15 {
				c.rrfScore += 0.020 * sim
				c.matchedBy = append(c.matchedBy, "sparse_bm25")
			}
			if rev, ok := c.cardObj["review"].(map[string]interface{}); ok {
				if st, _ := rev["status"].(string); st == "accepted" {
					c.rrfScore += 0.012
					c.matchedBy = append(c.matchedBy, "human_accepted")
				} else if st == "rejected" {
					c.rrfScore -= 0.050
				}
			}
			if cardMatchesErrorCode(c.cardObj, queryText) {
				c.rrfScore += 0.020
				c.matchedBy = append(c.matchedBy, "error_code_match")
				if c.confidence == "uncalibrated" {
					c.confidence = "medium"
				}
			}
			if tidContextText != "" && (cardMatchesErrorCode(c.cardObj, tidContextText) || cardMatchesAnchors(c.cardObj, tidContextText)) {
				c.rrfScore += 0.015
				c.matchedBy = append(c.matchedBy, "tid_context_match")
			}
			if tplParams, ok := matchCardTemplate(c.cardObj, queryText); ok {
				c.rrfScore += 0.030
				c.matchedBy = append(c.matchedBy, "template_match")
				c.confidence = "high"
				for k, v := range tplParams {
					c.params[k] = v
				}
			} else if pBoost, upgradeConf, ok := partialTemplateOrAnchorMatch(c.cardObj, queryText); ok {
				c.rrfScore += pBoost
				c.matchedBy = append(c.matchedBy, "partial_match")
				if upgradeConf && c.confidence == "uncalibrated" {
					c.confidence = "medium"
				}
			}
		}
		candidates = append(candidates, c)
	}

	sort.Slice(candidates, func(i, j int) bool {
		return candidates[i].rrfScore > candidates[j].rrfScore
	})

	// 4. Build top-K matches
	for i := 0; i < len(candidates) && i < input.TopK; i++ {
		cand := candidates[i]
		cardID, _ := cand.point.Payload["card_id"].(string)

		result.Matches = append(result.Matches, QueryMatch{
			CardID:            cardID,
			MatchedBy:         cand.matchedBy,
			MatchedParameters: cand.params,
			MatchConfidence:   cand.confidence,
			Score:             cand.rrfScore,
			Card:              cand.cardObj,
		})
	}

	if len(result.Matches) > 0 {
		result.Status = "matched"
	}

	return result, nil
}

func toCardMap(v interface{}) map[string]interface{} {
	if v == nil {
		return nil
	}
	if m, ok := v.(map[string]interface{}); ok {
		return m
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var res map[string]interface{}
	_ = json.Unmarshal(b, &res)
	return res
}

func cardMatchesSymbol(cardObj map[string]interface{}, fn string) bool {
	fnLower := strings.ToLower(strings.TrimSpace(fn))
	if fnLower == "" {
		return false
	}
	if sym, ok := cardObj["symbol"].(string); ok {
		symLower := strings.ToLower(sym)
		if symLower == fnLower || strings.HasSuffix(symLower, "::"+fnLower) || strings.HasSuffix(symLower, "."+fnLower) {
			return true
		}
	}
	switch aliases := cardObj["symbol_aliases"].(type) {
	case []interface{}:
		for _, a := range aliases {
			if as, ok := a.(string); ok && strings.ToLower(as) == fnLower {
				return true
			}
		}
	case []string:
		for _, as := range aliases {
			if strings.ToLower(as) == fnLower {
				return true
			}
		}
	}
	return false
}

func toTemplatePartMaps(v interface{}) []map[string]interface{} {
	switch parts := v.(type) {
	case []interface{}:
		out := make([]map[string]interface{}, 0, len(parts))
		for _, rp := range parts {
			if pm, ok := rp.(map[string]interface{}); ok {
				out = append(out, pm)
			}
		}
		return out
	case []map[string]interface{}:
		return parts
	}
	return nil
}

func toStringSlice(v interface{}) []string {
	switch ss := v.(type) {
	case []interface{}:
		out := make([]string, 0, len(ss))
		for _, item := range ss {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	case []string:
		return ss
	}
	return nil
}

func matchCardTemplate(cardObj map[string]interface{}, logBody string) (map[string]string, bool) {
	logInfo, ok := cardObj["log"].(map[string]interface{})
	if !ok {
		return nil, false
	}
	rawParts := toTemplatePartMaps(logInfo["template_parts"])
	if len(rawParts) == 0 {
		return nil, false
	}

	var pat strings.Builder
	pat.WriteByte('^')
	placeholderCount := 0
	hasLiteral := false
	for _, pm := range rawParts {
		pType, _ := pm["type"].(string)
		pVal, _ := pm["value"].(string)
		if pType == "literal" {
			if strings.TrimSpace(pVal) != "" {
				hasLiteral = true
			}
			pat.WriteString(regexp.QuoteMeta(pVal))
		} else if pType == "placeholder" {
			placeholderCount++
			pat.WriteString(`(.*?)`)
		}
	}
	pat.WriteByte('$')
	if !hasLiteral {
		return nil, false
	}

	re, err := regexp.Compile(pat.String())
	if err != nil {
		return nil, false
	}
	m := re.FindStringSubmatch(strings.TrimSpace(logBody))
	if len(m) == 0 {
		return nil, false
	}

	params := make(map[string]string)
	paramNames := toStringSlice(logInfo["parameters"])
	for i := 1; i < len(m); i++ {
		key := fmt.Sprintf("param_%d", i-1)
		if i-1 < len(paramNames) && paramNames[i-1] != "" {
			key = paramNames[i-1]
		}
		params[key] = m[i]
	}
	_ = placeholderCount
	return params, true
}

func cardMatchesErrorCode(cardObj map[string]interface{}, text string) bool {
	logInfo, ok := cardObj["log"].(map[string]interface{})
	if !ok {
		return false
	}
	codes := toStringSlice(logInfo["error_codes"])
	if len(codes) == 0 {
		return false
	}
	lowerText := strings.ToLower(text)
	for _, code := range codes {
		if code != "" && strings.Contains(lowerText, strings.ToLower(code)) {
			return true
		}
	}
	return false
}

func cardMatchesAnchors(cardObj map[string]interface{}, text string) bool {
	logInfo, ok := cardObj["log"].(map[string]interface{})
	if !ok {
		return false
	}
	anchors := toStringSlice(logInfo["anchor_phrases"])
	if len(anchors) == 0 {
		return false
	}
	lowerText := strings.ToLower(text)
	for _, a := range anchors {
		if len(a) >= 4 && strings.Contains(lowerText, strings.ToLower(a)) {
			return true
		}
	}
	return false
}

func buildSearchFilters(input QueryInput) map[string]string {
	filters := make(map[string]string)
	if input.RepoID != "" {
		filters["repo_id"] = input.RepoID
	}
	if input.Module != "" {
		filters["module"] = input.Module
	}
	return filters
}

// BuildSparseBM25Vector builds a normalized BM25-saturated sparse TF vector over alphanumeric tokens.
func BuildSparseBM25Vector(text string) map[uint32]float32 {
	tokens := reAlphaNumTok.FindAllString(strings.ToLower(text), -1)
	if len(tokens) == 0 {
		return nil
	}
	tf := make(map[uint32]float32, len(tokens))
	for _, tok := range tokens {
		if len(tok) < 2 {
			continue
		}
		h := fnv.New32a()
		_, _ = h.Write([]byte(tok))
		tf[h.Sum32()] += 1.0
	}
	if len(tf) == 0 {
		return nil
	}
	const k1 = 1.2
	var normSq float64
	out := make(map[uint32]float32, len(tf))
	for id, freq := range tf {
		w := (freq * (k1 + 1.0)) / (freq + k1)
		out[id] = w
		normSq += float64(w * w)
	}
	norm := float32(math.Sqrt(normSq))
	if norm > 0 {
		for id, w := range out {
			out[id] = w / norm
		}
	}
	return out
}

func toQdrantSparseVector(m map[uint32]float32) qdrant.SparseVector {
	sv := qdrant.SparseVector{
		Indices: make([]uint32, 0, len(m)),
		Values:  make([]float32, 0, len(m)),
	}
	for idx, val := range m {
		sv.Indices = append(sv.Indices, idx)
		sv.Values = append(sv.Values, val)
	}
	return sv
}

// SparseBM25Similarity computes cosine dot product between two normalized sparse vectors.
func SparseBM25Similarity(a, b map[uint32]float32) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	var sum float64
	for id, wa := range a {
		if wb, ok := b[id]; ok {
			sum += float64(wa * wb)
		}
	}
	return sum
}

func buildCardSparseText(cardObj map[string]interface{}) string {
	var sb strings.Builder
	if sym, ok := cardObj["symbol"].(string); ok {
		sb.WriteString(sym)
		sb.WriteByte(' ')
	}
	if logInfo, ok := cardObj["log"].(map[string]interface{}); ok {
		if rf, ok := logInfo["raw_format"].(string); ok {
			sb.WriteString(rf)
			sb.WriteByte(' ')
		}
		for _, a := range toStringSlice(logInfo["anchor_phrases"]) {
			sb.WriteString(a)
			sb.WriteByte(' ')
		}
		for _, ec := range toStringSlice(logInfo["error_codes"]) {
			sb.WriteString(ec)
			sb.WriteByte(' ')
		}
	}
	if dt, ok := cardObj["direct_trigger"].(map[string]interface{}); ok {
		if txt, ok := dt["text"].(string); ok {
			sb.WriteString(txt)
		}
	}
	return sb.String()
}

var (
	reJavaStackFrame   = regexp.MustCompile(`^\s*at\s+([A-Za-z0-9_.$]+)\([^)]*\)\s*$`)
	rePythonStackFrame = regexp.MustCompile(`^\s*File\s+"[^"]+",\s+line\s+\d+,\s+in\s+([A-Za-z_][A-Za-z0-9_]*)\s*$`)
	reCppStackFrame    = regexp.MustCompile(`^\s*#\d+\s+(?:0x[0-9a-fA-F]+\s+in\s+)?([A-Za-z_~][A-Za-z0-9_:~<>]*)\s*\(`)
	reGoStackFrame     = regexp.MustCompile(`^([A-Za-z0-9_./*-]+\.[A-Za-z_][A-Za-z0-9_]*)\([^)]*\)\s*$`)
)

// ExtractStackTraceFrames extracts normalized symbol names from Go, Java, Python, and C++ stack traces.
func ExtractStackTraceFrames(lines []string) []string {
	seen := make(map[string]bool)
	var frames []string
	add := func(sym string) {
		sym = strings.TrimSpace(sym)
		if sym != "" && !seen[sym] {
			seen[sym] = true
			frames = append(frames, sym)
		}
	}
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if m := reJavaStackFrame.FindStringSubmatch(trimmed); len(m) > 1 {
			parts := strings.Split(m[1], ".")
			if len(parts) >= 2 {
				add(parts[len(parts)-2] + "." + parts[len(parts)-1])
			}
			add(parts[len(parts)-1])
			continue
		}
		if m := rePythonStackFrame.FindStringSubmatch(trimmed); len(m) > 1 {
			add(m[1])
			continue
		}
		if m := reCppStackFrame.FindStringSubmatch(trimmed); len(m) > 1 {
			add(m[1])
			if idx := strings.LastIndex(m[1], "::"); idx >= 0 {
				add(m[1][idx+2:])
			}
			continue
		}
		if m := reGoStackFrame.FindStringSubmatch(trimmed); len(m) > 1 {
			sym := m[1]
			if idx := strings.LastIndex(sym, "/"); idx >= 0 {
				sym = sym[idx+1:]
			}
			// strip package prefix before type/func
			if dot := strings.IndexByte(sym, '.'); dot >= 0 {
				sym = sym[dot+1:]
			}
			sym = strings.ReplaceAll(strings.ReplaceAll(sym, "(", ""), ")", "")
			add(sym)
			if dot := strings.LastIndexByte(sym, '.'); dot >= 0 {
				add(sym[dot+1:])
			}
		}
	}
	return frames
}

var reAlphaNumTok = regexp.MustCompile(`[a-z0-9_]+`)

// partialTemplateOrAnchorMatch evaluates truncated/partial log queries against a card's
// raw_format, anchor_phrases, and literal tokens, returning a rerank boost and whether
// the match is deterministic enough to upgrade confidence to medium.
func partialTemplateOrAnchorMatch(cardObj map[string]interface{}, queryText string) (float64, bool, bool) {
	qLower := strings.ToLower(strings.TrimSpace(queryText))
	if len(qLower) < 4 {
		return 0, false, false
	}
	logInfo, ok := cardObj["log"].(map[string]interface{})
	if !ok {
		return 0, false, false
	}

	// 1. Bidirectional substring check against raw_format or template literals
	rawFmt, _ := logInfo["raw_format"].(string)
	rfLower := strings.ToLower(strings.TrimSpace(rawFmt))
	if rfLower != "" {
		if (len(qLower) >= 6 && strings.Contains(rfLower, qLower)) || (len(rfLower) >= 6 && strings.Contains(qLower, rfLower)) {
			return 0.022, true, true
		}
	}

	// 2. Anchor phrases coverage
	anchors := toStringSlice(logInfo["anchor_phrases"])
	if len(anchors) > 0 {
		hits := 0
		for _, a := range anchors {
			al := strings.ToLower(strings.TrimSpace(a))
			if len(al) >= 3 && (strings.Contains(qLower, al) || (len(qLower) >= 5 && strings.Contains(al, qLower))) {
				hits++
			}
		}
		if hits > 0 {
			ratio := float64(hits) / float64(len(anchors))
			return 0.012 + 0.013*ratio, true, true
		}
	}

	// 3. Token overlap (handles reordered/partial phrases like "write block failed" vs "write block %lu failed")
	qTokens := reAlphaNumTok.FindAllString(qLower, -1)
	if len(qTokens) < 2 {
		return 0, false, false
	}
	var tplCorpus strings.Builder
	tplCorpus.WriteString(rfLower)
	for _, a := range anchors {
		tplCorpus.WriteByte(' ')
		tplCorpus.WriteString(strings.ToLower(a))
	}
	tplSet := make(map[string]bool)
	for _, tk := range reAlphaNumTok.FindAllString(tplCorpus.String(), -1) {
		if len(tk) >= 3 {
			tplSet[tk] = true
		}
	}
	if len(tplSet) == 0 {
		return 0, false, false
	}
	overlap := 0
	validQ := 0
	for _, qt := range qTokens {
		if len(qt) < 3 {
			continue
		}
		validQ++
		if tplSet[qt] {
			overlap++
		}
	}
	if validQ >= 2 && overlap >= 2 && float64(overlap)/float64(validQ) >= 0.5 {
		return 0.016, false, true
	}
	return 0, false, false
}
