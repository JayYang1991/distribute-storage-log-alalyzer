package manager

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

type logkbBundleManifest struct {
	FormatVersion   string   `json:"format_version"`
	SchemaVersion   string   `json:"schema_version"`
	GenerationID    string   `json:"generation_id"`
	Dimensions      int      `json:"dimensions"`
	Distance        string   `json:"distance"`
	CardCount       int      `json:"card_count"`
	PointCount      int      `json:"point_count"`
	ProductVersions []string `json:"product_versions,omitempty"`
	Sources         []struct {
		RepoID string `json:"repo_id"`
		Commit string `json:"commit"`
	} `json:"sources,omitempty"`
}

type logkbRawCard struct {
	CardID          string   `json:"card_id"`
	RepoID          string   `json:"repo_id"`
	SourceCommit    string   `json:"source_commit"`
	ProductVersions []string `json:"product_versions,omitempty"`
	Module          string   `json:"module"`
	Symbol          string   `json:"symbol"`
	SymbolAliases   []string `json:"symbol_aliases,omitempty"`
	SourceLocation  struct {
		File      string `json:"file"`
		StartLine int    `json:"start_line"`
		EndLine   int    `json:"end_line"`
	} `json:"source_location"`
	Log struct {
		RawFormat     string   `json:"raw_format"`
		Level         string   `json:"level"`
		ErrorCodes    []string `json:"error_codes,omitempty"`
		AnchorPhrases []string `json:"anchor_phrases,omitempty"`
		TemplateParts []struct {
			Type  string `json:"type"`
			Value string `json:"value"`
		} `json:"template_parts"`
	} `json:"log"`
	DirectTrigger struct {
		Text string `json:"text"`
	} `json:"direct_trigger"`
	CandidateCauses []struct {
		Description string `json:"description"`
	} `json:"candidate_causes"`
	VerificationSteps []struct {
		Description string `json:"description"`
	} `json:"verification_steps"`
	RecoverySignals     []string `json:"recovery_signals"`
	RecoverySuggestions []string `json:"recovery_suggestions"`
}

type logkbVectorRecord struct {
	PointID string               `json:"point_id"`
	CardID  string               `json:"card_id"`
	Vectors map[string][]float32 `json:"vectors"`
}

type parsedLogKBCard struct {
	raw         logkbRawCard
	templateRe  *regexp.Regexp
	searchable  string
	logVec      []float32
	causeVec    []float32
	causes      []string
	verifySteps []string
	recovery    []string
}

type cachedLogKBBundle struct {
	modTime time.Time
	cards   []parsedLogKBCard
}

var (
	logkbCacheMu sync.RWMutex
	logkbCache   = make(map[string]cachedLogKBBundle)
)

func (s *Server) logkbBundleDir() string {
	dataDir := "./data"
	if s.cfg != nil && strings.TrimSpace(s.cfg.DataDir) != "" {
		dataDir = s.cfg.DataDir
	}
	return filepath.Join(dataDir, "logkb", "bundles")
}

func inspectLogKBBundleFile(bundlePath string) (*logkbBundleManifest, int, int, error) {
	lower := strings.ToLower(bundlePath)
	if strings.HasSuffix(lower, ".jsonl") || strings.HasSuffix(lower, ".json") {
		f, err := os.Open(bundlePath)
		if err != nil {
			return nil, 0, 0, err
		}
		defer f.Close()
		cards := parseCardsFromJSONLReader(f)
		if len(cards) == 0 {
			return nil, 0, 0, errors.New("未在文件中解析到有效 LogKB 知识卡 (card_id)")
		}
		m := &logkbBundleManifest{
			FormatVersion: "logkb.cards/v1",
			GenerationID:  "jsonl-" + time.Now().Format("20060102150405"),
			CardCount:     len(cards),
		}
		if len(cards) > 0 {
			m.Sources = []struct {
				RepoID string `json:"repo_id"`
				Commit string `json:"commit"`
			}{{RepoID: cards[0].RepoID, Commit: cards[0].SourceCommit}}
			m.ProductVersions = cards[0].ProductVersions
		}
		return m, len(cards), 0, nil
	}

	f, err := os.Open(bundlePath)
	if err != nil {
		return nil, 0, 0, err
	}
	defer f.Close()

	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil, 0, 0, fmt.Errorf("无效的 gzip 压缩包: %w", err)
	}
	defer gz.Close()

	tr := tar.NewReader(gz)
	var manifest *logkbBundleManifest
	var checksumText string
	fileHashes := make(map[string]string)
	cardCount := 0
	pointCount := 0

	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, 0, 0, fmt.Errorf("解析 tar 归档失败: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		cleanName := filepath.ToSlash(strings.TrimPrefix(hdr.Name, "./"))
		data, rErr := io.ReadAll(io.LimitReader(tr, 64*1024*1024))
		if rErr != nil {
			return nil, 0, 0, rErr
		}
		sum := sha256.Sum256(data)
		fileHashes[cleanName] = hex.EncodeToString(sum[:])

		switch {
		case cleanName == "manifest.json":
			var m logkbBundleManifest
			if err := json.Unmarshal(data, &m); err != nil {
				return nil, 0, 0, fmt.Errorf("manifest.json 解析失败: %w", err)
			}
			manifest = &m
		case cleanName == "checksums.sha256":
			checksumText = string(data)
		case strings.HasPrefix(cleanName, "cards/") && strings.HasSuffix(cleanName, ".jsonl"):
			cardCount += len(parseCardsFromJSONLReader(bytes.NewReader(data)))
		case strings.HasPrefix(cleanName, "vectors/") && strings.HasSuffix(cleanName, ".jsonl"):
			pointCount += len(parseVectorsFromJSONLReader(bytes.NewReader(data)))
		}
	}

	if manifest == nil {
		return nil, 0, 0, errors.New("归档包缺少 manifest.json，不是合法的 LogKB Bundle")
	}
	if checksumText != "" {
		for _, line := range strings.Split(checksumText, "\n") {
			fields := strings.Fields(strings.TrimSpace(line))
			if len(fields) >= 2 {
				expectedHash := fields[0]
				targetFile := strings.TrimPrefix(fields[1], "./")
				if actual, ok := fileHashes[targetFile]; ok && actual != expectedHash {
					return nil, 0, 0, fmt.Errorf("文件 %s SHA256 校验不匹配", targetFile)
				}
			}
		}
	}
	if cardCount == 0 {
		return nil, 0, 0, errors.New("LogKB Bundle 中不包含任何有效的知识卡")
	}
	return manifest, cardCount, pointCount, nil
}

func parseCardsFromJSONLReader(r io.Reader) []logkbRawCard {
	var out []logkbRawCard
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var c logkbRawCard
		if json.Unmarshal(line, &c) == nil && c.CardID != "" {
			out = append(out, c)
		}
	}
	return out
}

func parseVectorsFromJSONLReader(r io.Reader) []logkbVectorRecord {
	var out []logkbVectorRecord
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var v logkbVectorRecord
		if json.Unmarshal(line, &v) == nil && v.CardID != "" {
			out = append(out, v)
		}
	}
	return out
}

func buildTemplateRegex(c logkbRawCard) *regexp.Regexp {
	if len(c.Log.TemplateParts) == 0 {
		return nil
	}
	var b strings.Builder
	literalLen := 0
	for _, part := range c.Log.TemplateParts {
		if part.Type == "literal" {
			b.WriteString(regexp.QuoteMeta(part.Value))
			literalLen += len(strings.TrimSpace(part.Value))
		} else {
			b.WriteString(".*?")
		}
	}
	if literalLen < 6 {
		return nil
	}
	re, err := regexp.Compile("(?is)" + b.String())
	if err != nil {
		return nil
	}
	return re
}

type logkbFlight struct {
	done  chan struct{}
	cards []parsedLogKBCard
	err   error
}

var (
	logkbFlightMu sync.Mutex
	logkbFlights  = make(map[string]*logkbFlight)
)

func normalizeVectorFloat32(v []float32) []float32 {
	if len(v) == 0 {
		return v
	}
	var sum float64
	for _, x := range v {
		sum += float64(x) * float64(x)
	}
	if sum == 0 {
		return v
	}
	inv := float32(1.0 / math.Sqrt(sum))
	out := make([]float32, len(v))
	for i, x := range v {
		out[i] = x * inv
	}
	return out
}

func loadParsedLogKBBundle(bundlePath string) ([]parsedLogKBCard, error) {
	info, err := os.Stat(bundlePath)
	if err != nil {
		return nil, err
	}
	logkbCacheMu.RLock()
	if cached, ok := logkbCache[bundlePath]; ok && cached.modTime.Equal(info.ModTime()) {
		logkbCacheMu.RUnlock()
		return cached.cards, nil
	}
	logkbCacheMu.RUnlock()

	flightKey := fmt.Sprintf("%s\x00%d", bundlePath, info.ModTime().UnixNano())
	logkbFlightMu.Lock()
	if fl, ok := logkbFlights[flightKey]; ok {
		logkbFlightMu.Unlock()
		<-fl.done
		return fl.cards, fl.err
	}
	fl := &logkbFlight{done: make(chan struct{})}
	logkbFlights[flightKey] = fl
	logkbFlightMu.Unlock()

	cards, loadErr := loadParsedLogKBBundleUncached(bundlePath, info.ModTime())
	fl.cards = cards
	fl.err = loadErr
	close(fl.done)

	logkbFlightMu.Lock()
	delete(logkbFlights, flightKey)
	logkbFlightMu.Unlock()
	return cards, loadErr
}

func loadParsedLogKBBundleUncached(bundlePath string, modTime time.Time) ([]parsedLogKBCard, error) {
	var rawCards []logkbRawCard
	vecMap := make(map[string]logkbVectorRecord)

	lower := strings.ToLower(bundlePath)
	if strings.HasSuffix(lower, ".jsonl") || strings.HasSuffix(lower, ".json") {
		f, err := os.Open(bundlePath)
		if err != nil {
			return nil, err
		}
		rawCards = parseCardsFromJSONLReader(f)
		_ = f.Close()
	} else {
		f, err := os.Open(bundlePath)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		gz, err := gzip.NewReader(f)
		if err != nil {
			return nil, err
		}
		defer gz.Close()
		tr := tar.NewReader(gz)
		for {
			hdr, err := tr.Next()
			if err != nil {
				break
			}
			if hdr.Typeflag != tar.TypeReg {
				continue
			}
			cleanName := filepath.ToSlash(strings.TrimPrefix(hdr.Name, "./"))
			switch {
			case strings.HasPrefix(cleanName, "cards/") && strings.HasSuffix(cleanName, ".jsonl"):
				rawCards = append(rawCards, parseCardsFromJSONLReader(tr)...)
			case strings.HasPrefix(cleanName, "vectors/") && strings.HasSuffix(cleanName, ".jsonl"):
				for _, v := range parseVectorsFromJSONLReader(tr) {
					vecMap[v.CardID] = v
				}
			}
		}
	}

	parsed := make([]parsedLogKBCard, 0, len(rawCards))
	for _, rc := range rawCards {
		var causes []string
		for _, cc := range rc.CandidateCauses {
			if strings.TrimSpace(cc.Description) != "" {
				causes = append(causes, cc.Description)
			}
		}
		var steps []string
		for _, vs := range rc.VerificationSteps {
			if strings.TrimSpace(vs.Description) != "" {
				steps = append(steps, vs.Description)
			}
		}
		rec := rc.RecoverySignals
		if len(rec) == 0 {
			rec = rc.RecoverySuggestions
		}
		searchable := strings.ToLower(strings.Join([]string{
			rc.RepoID, rc.Module, rc.Symbol, rc.SourceLocation.File,
			rc.Log.RawFormat, rc.DirectTrigger.Text,
			strings.Join(causes, " "), strings.Join(steps, " "),
		}, " "))

		p := parsedLogKBCard{
			raw:         rc,
			templateRe:  buildTemplateRegex(rc),
			searchable:  searchable,
			causes:      causes,
			verifySteps: steps,
			recovery:    rec,
		}
		if vecRec, ok := vecMap[rc.CardID]; ok {
			p.logVec = normalizeVectorFloat32(vecRec.Vectors["log_dense"])
			p.causeVec = normalizeVectorFloat32(vecRec.Vectors["cause_dense"])
		}
		parsed = append(parsed, p)
	}

	logkbCacheMu.Lock()
	logkbCache[bundlePath] = cachedLogKBBundle{modTime: modTime, cards: parsed}
	logkbCacheMu.Unlock()
	return parsed, nil
}

func tokenizeLogKBQuery(q string) []string {
	sep := func(r rune) bool {
		return !(r >= 'a' && r <= 'z') && !(r >= 'A' && r <= 'Z') && !(r >= '0' && r <= '9') && r != '_' && r != '-' && r < 0x80
	}
	raw := strings.FieldsFunc(strings.ToLower(q), sep)
	seen := make(map[string]bool, len(raw))
	var tokens []string
	for _, t := range raw {
		if len(t) < 2 || seen[t] {
			continue
		}
		seen[t] = true
		tokens = append(tokens, t)
	}
	return tokens
}

func cosineSimFloat32(a, b []float32) float64 {
	if len(a) == 0 || len(a) != len(b) {
		return 0
	}
	var dot, normA, normB float64
	for i := range a {
		ai := float64(a[i])
		bi := float64(b[i])
		dot += ai * bi
		normA += ai * ai
		normB += bi * bi
	}
	if normA == 0 || normB == 0 {
		return 0
	}
	if math.Abs(normA-1.0) < 1e-3 && math.Abs(normB-1.0) < 1e-3 {
		return dot
	}
	return dot / (math.Sqrt(normA) * math.Sqrt(normB))
}

var teiHTTPClient = &http.Client{
	Timeout: 3 * time.Second,
	Transport: &http.Transport{
		MaxIdleConns:        128,
		MaxIdleConnsPerHost: 64,
		IdleConnTimeout:     90 * time.Second,
	},
}

const (
	teiEmbedCacheMaxEntries = 512
	teiEmbedCacheTTL        = 5 * time.Minute
)

type teiEmbedCacheEntry struct {
	vec       []float32
	expiresAt time.Time
	lastUsed  time.Time
}

var (
	teiEmbedCacheMu sync.Mutex
	teiEmbedCache   = make(map[string]*teiEmbedCacheEntry)
)

func getTEIEmbedCache(key string, now time.Time) []float32 {
	teiEmbedCacheMu.Lock()
	defer teiEmbedCacheMu.Unlock()
	entry, ok := teiEmbedCache[key]
	if !ok {
		return nil
	}
	if now.After(entry.expiresAt) {
		delete(teiEmbedCache, key)
		return nil
	}
	entry.lastUsed = now
	return entry.vec
}

func putTEIEmbedCache(key string, vec []float32, now time.Time) {
	if len(vec) == 0 {
		return
	}
	teiEmbedCacheMu.Lock()
	defer teiEmbedCacheMu.Unlock()
	if len(teiEmbedCache) >= teiEmbedCacheMaxEntries {
		var oldestKey string
		var oldestTime time.Time
		for k, e := range teiEmbedCache {
			if now.After(e.expiresAt) {
				delete(teiEmbedCache, k)
				continue
			}
			if oldestKey == "" || e.lastUsed.Before(oldestTime) {
				oldestKey = k
				oldestTime = e.lastUsed
			}
		}
		if len(teiEmbedCache) >= teiEmbedCacheMaxEntries && oldestKey != "" {
			delete(teiEmbedCache, oldestKey)
		}
	}
	teiEmbedCache[key] = &teiEmbedCacheEntry{
		vec:       vec,
		expiresAt: now.Add(teiEmbedCacheTTL),
		lastUsed:  now,
	}
}

func (s *Server) embedQueryWithRunningTEI(ctx context.Context, dim int, query string) []float32 {
	if s.store == nil || dim <= 0 || strings.TrimSpace(query) == "" {
		return nil
	}
	deps, err := s.store.ListTEIDeployments()
	if err != nil {
		return nil
	}
	now := time.Now()
	for _, dep := range deps {
		if dep == nil || dep.Status != "running" || dep.EndpointURL == "" || dep.Dimensions != dim {
			continue
		}
		qText := query
		if asset, err := s.store.GetEmbeddingModel(dep.ModelID); err == nil && asset != nil && asset.RecommendedQueryPrefix != "" {
			qText = asset.RecommendedQueryPrefix + qText
		}
		cacheKey := fmt.Sprintf("%d\x00%s", dim, qText)
		if cached := getTEIEmbedCache(cacheKey, now); cached != nil {
			return cached
		}
		body, _ := json.Marshal(map[string]any{
			"input": []string{qText},
			"model": dep.ModelName,
		})
		url := strings.TrimRight(dep.EndpointURL, "/") + "/v1/embeddings"
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		resp, err := teiHTTPClient.Do(req)
		if err != nil {
			continue
		}
		var out struct {
			Data []struct {
				Embedding []float32 `json:"embedding"`
			} `json:"data"`
		}
		err = json.NewDecoder(resp.Body).Decode(&out)
		_ = resp.Body.Close()
		if err == nil && len(out.Data) > 0 && len(out.Data[0].Embedding) == dim {
			normed := normalizeVectorFloat32(out.Data[0].Embedding)
			putTEIEmbedCache(cacheKey, normed, now)
			return normed
		}
	}
	return nil
}

func bundleMatchesComponents(asset *model.LogKBBundleAsset, targetComp string, allowedComps []string) bool {
	if asset == nil || !asset.Enabled {
		return false
	}
	hasWildcard := false
	for _, c := range asset.Components {
		cl := strings.ToLower(strings.TrimSpace(c))
		if cl == "*" || cl == "all" || cl == "general" {
			hasWildcard = true
			break
		}
	}
	if strings.TrimSpace(targetComp) != "" {
		if hasWildcard {
			return true
		}
		for _, c := range asset.Components {
			if strings.EqualFold(strings.TrimSpace(c), strings.TrimSpace(targetComp)) {
				return true
			}
		}
		return false
	}
	if len(allowedComps) > 0 {
		if hasWildcard || len(asset.Components) == 0 {
			return true
		}
		for _, ac := range allowedComps {
			for _, c := range asset.Components {
				if strings.EqualFold(strings.TrimSpace(c), strings.TrimSpace(ac)) {
					return true
				}
			}
		}
		return false
	}
	return true
}

// searchLogKBBundles 执行按组件过滤的 LogKB 混合检索（模板正则 + 词法 + TEI 向量 RRF）。
func (s *Server) searchLogKBBundles(ctx context.Context, query, component string, allowedComponents []string, topK int) []model.LogKBSearchHit {
	if s.store == nil {
		return nil
	}
	if topK <= 0 {
		topK = 5
	}
	if topK > 50 {
		topK = 50
	}
	bundles, err := s.store.ListLogKBBundles()
	if err != nil || len(bundles) == 0 {
		return nil
	}

	qTrim, extractedFunc, _ := stripLogKBRuntimePrefix(query)
	qLower := strings.ToLower(qTrim)
	tokens := tokenizeLogKBQuery(qTrim)
	dimVecCache := make(map[int][]float32)

	type scoredItem struct {
		bundle   *model.LogKBBundleAsset
		card     parsedLogKBCard
		lexScore float64
		vecScore float64
		matched  map[string]bool
	}
	var candidates []scoredItem

	for _, b := range bundles {
		if !bundleMatchesComponents(b, component, allowedComponents) {
			continue
		}
		cards, err := loadParsedLogKBBundle(b.BundlePath)
		if err != nil || len(cards) == 0 {
			continue
		}

		var qVec []float32
		if b.Dimensions > 0 && qTrim != "" {
			if cachedVec, ok := dimVecCache[b.Dimensions]; ok {
				qVec = cachedVec
			} else {
				qVec = s.embedQueryWithRunningTEI(ctx, b.Dimensions, qTrim)
				dimVecCache[b.Dimensions] = qVec
			}
		}

		for _, c := range cards {
			matched := make(map[string]bool)
			var lexScore float64
			if qLower == "" {
				lexScore = 0.1
				matched["all"] = true
			} else {
				if c.templateRe != nil && c.templateRe.MatchString(qTrim) {
					lexScore += 5.0
					matched["template"] = true
				}
				if strings.Contains(c.searchable, qLower) {
					lexScore += 3.0
					matched["exact_substring"] = true
				} else if rfLower := strings.ToLower(strings.TrimSpace(c.raw.Log.RawFormat)); rfLower != "" && len(qLower) >= 6 && strings.Contains(rfLower, qLower) {
					lexScore += 2.5
					matched["partial_substring"] = true
				}
				if extractedFunc != "" && managerCardMatchesSymbol(c.raw, extractedFunc) {
					lexScore += 2.5
					matched["symbol"] = true
				}
				for _, ec := range c.raw.Log.ErrorCodes {
					if ec != "" && strings.Contains(qLower, strings.ToLower(ec)) {
						lexScore += 2.0
						matched["error_code"] = true
						break
					}
				}
				if len(tokens) > 0 {
					hits := 0
					for _, tok := range tokens {
						if strings.Contains(c.searchable, tok) {
							hits++
						}
					}
					if hits > 0 {
						lexScore += float64(hits) / float64(len(tokens)) * 2.0
						matched["lexical"] = true
					}
				}
			}

			var vecScore float64
			if len(qVec) > 0 {
				simLog := cosineSimFloat32(qVec, c.logVec)
				simCause := cosineSimFloat32(qVec, c.causeVec)
				bestSim := math.Max(simLog, simCause)
				if bestSim > 0.25 {
					vecScore = bestSim
					if simLog > 0.25 {
						matched["log_dense"] = true
					}
					if simCause > 0.25 {
						matched["cause_dense"] = true
					}
				}
			}

			if lexScore > 0 || vecScore > 0 {
				candidates = append(candidates, scoredItem{
					bundle:   b,
					card:     c,
					lexScore: lexScore,
					vecScore: vecScore,
					matched:  matched,
				})
			}
		}
	}

	if len(candidates) == 0 {
		return nil
	}

	// RRF fusion over lexical rank and vector rank
	rrf := make([]float64, len(candidates))
	lexIdx := make([]int, 0, len(candidates))
	vecIdx := make([]int, 0, len(candidates))
	for i := range candidates {
		if candidates[i].lexScore > 0 {
			lexIdx = append(lexIdx, i)
		}
		if candidates[i].vecScore > 0 {
			vecIdx = append(vecIdx, i)
		}
	}
	sort.Slice(lexIdx, func(i, j int) bool {
		return candidates[lexIdx[i]].lexScore > candidates[lexIdx[j]].lexScore
	})
	sort.Slice(vecIdx, func(i, j int) bool {
		return candidates[vecIdx[i]].vecScore > candidates[vecIdx[j]].vecScore
	})
	for rank, idx := range lexIdx {
		weight := 1.0
		if candidates[idx].matched["template"] {
			weight = 1.5
		}
		rrf[idx] += weight / float64(60+rank+1)
	}
	for rank, idx := range vecIdx {
		rrf[idx] += 1.2 / float64(60+rank+1)
	}

	order := make([]int, len(candidates))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(i, j int) bool {
		if rrf[order[i]] != rrf[order[j]] {
			return rrf[order[i]] > rrf[order[j]]
		}
		return candidates[order[i]].lexScore > candidates[order[j]].lexScore
	})

	if len(order) > topK {
		order = order[:topK]
	}

	results := make([]model.LogKBSearchHit, 0, len(order))
	for _, idx := range order {
		cand := candidates[idx]
		var matchedBy []string
		for k := range cand.matched {
			matchedBy = append(matchedBy, k)
		}
		sort.Strings(matchedBy)
		results = append(results, model.LogKBSearchHit{
			CardID:          cand.card.raw.CardID,
			BundleID:        cand.bundle.ID,
			BundleName:      cand.bundle.Name,
			Components:      cand.bundle.Components,
			RepoID:          cand.card.raw.RepoID,
			Module:          cand.card.raw.Module,
			Symbol:          cand.card.raw.Symbol,
			SourceFile:      cand.card.raw.SourceLocation.File,
			StartLine:       cand.card.raw.SourceLocation.StartLine,
			EndLine:         cand.card.raw.SourceLocation.EndLine,
			RawFormat:       cand.card.raw.Log.RawFormat,
			Level:           cand.card.raw.Log.Level,
			DirectTrigger:   cand.card.raw.DirectTrigger.Text,
			CandidateCauses: cand.card.causes,
			VerifySteps:     cand.card.verifySteps,
			RecoverySignals: cand.card.recovery,
			Score:           math.Round(rrf[idx]*10000) / 10000,
			MatchedBy:       matchedBy,
		})
	}
	return results
}

// aggregateLogKBScopeCandidates 将命中的知识卡按映射组件聚合排序，得出初步定界的疑似故障组件。
func aggregateLogKBScopeCandidates(hits []model.LogKBSearchHit) []model.LogKBScopeCandidate {
	type acc struct {
		cand        model.LogKBScopeCandidate
		seenCards   map[string]bool
		seenTrigger map[string]bool
		seenCause   map[string]bool
		seenStep    map[string]bool
	}
	byComp := make(map[string]*acc)
	for _, h := range hits {
		comps := h.Components
		if len(comps) == 0 && h.Module != "" {
			comps = []string{h.Module}
		}
		if len(comps) == 0 {
			comps = []string{"General"}
		}
		for _, comp := range comps {
			cName := strings.TrimSpace(comp)
			if cName == "" {
				continue
			}
			a, ok := byComp[cName]
			if !ok {
				a = &acc{
					cand: model.LogKBScopeCandidate{
						Component:  cName,
						BundleID:   h.BundleID,
						BundleName: h.BundleName,
					},
					seenCards:   make(map[string]bool),
					seenTrigger: make(map[string]bool),
					seenCause:   make(map[string]bool),
					seenStep:    make(map[string]bool),
				}
				byComp[cName] = a
			}
			a.cand.ConfidenceScore += h.Score
			if !a.seenCards[h.CardID] {
				a.seenCards[h.CardID] = true
				a.cand.MatchedCards = append(a.cand.MatchedCards, h.CardID)
			}
			if h.DirectTrigger != "" && !a.seenTrigger[h.DirectTrigger] && len(a.cand.TopTriggers) < 3 {
				a.seenTrigger[h.DirectTrigger] = true
				a.cand.TopTriggers = append(a.cand.TopTriggers, h.DirectTrigger)
			}
			for _, cc := range h.CandidateCauses {
				if cc != "" && !a.seenCause[cc] && len(a.cand.CandidateCauses) < 4 {
					a.seenCause[cc] = true
					a.cand.CandidateCauses = append(a.cand.CandidateCauses, cc)
				}
			}
			for _, st := range h.VerifySteps {
				if st != "" && !a.seenStep[st] && len(a.cand.VerifySteps) < 4 {
					a.seenStep[st] = true
					a.cand.VerifySteps = append(a.cand.VerifySteps, st)
				}
			}
		}
	}
	out := make([]model.LogKBScopeCandidate, 0, len(byComp))
	for _, a := range byComp {
		a.cand.ConfidenceScore = math.Round(a.cand.ConfidenceScore*10000) / 10000
		out = append(out, a.cand)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ConfidenceScore != out[j].ConfidenceScore {
			return out[i].ConfidenceScore > out[j].ConfidenceScore
		}
		return out[i].Component < out[j].Component
	})
	return out
}

var (
	reMgrBracketTok = regexp.MustCompile(`^\[([^\]]+)\]\s*`)
	reMgrFuncLine   = regexp.MustCompile(`^([A-Za-z_~][A-Za-z0-9_~]*(?:::[A-Za-z_~][A-Za-z0-9_~]*)*)(?::\d+)?$`)
	reMgrTidTok     = regexp.MustCompile(`(?i)^(?:tid|thread|thr)[:=]\s*([A-Za-z0-9_-]+)$`)
)

func stripLogKBRuntimePrefix(raw string) (cleanBody, funcName, tid string) {
	s := strings.TrimSpace(raw)
	for i := 0; i < 6; i++ {
		m := reMgrBracketTok.FindStringSubmatchIndex(s)
		if len(m) < 4 {
			break
		}
		tok := strings.TrimSpace(s[m[2]:m[3]])
		u := strings.ToUpper(tok)
		consumed := false
		switch {
		case u == "ERR" || u == "ERROR" || u == "WARN" || u == "WARNING" || u == "INFO" || u == "DEBUG" || u == "FATAL":
			consumed = true
		case reMgrTidTok.MatchString(tok):
			if tm := reMgrTidTok.FindStringSubmatch(tok); len(tm) > 1 {
				tid = tm[1]
				consumed = true
			}
		case funcName == "" && reMgrFuncLine.MatchString(tok):
			if fm := reMgrFuncLine.FindStringSubmatch(tok); len(fm) > 1 {
				funcName = fm[1]
				consumed = true
			}
		}
		if !consumed {
			break
		}
		s = strings.TrimSpace(s[m[1]:])
	}
	if s == "" {
		s = strings.TrimSpace(raw)
	}
	return s, funcName, tid
}

func managerCardMatchesSymbol(c logkbRawCard, fn string) bool {
	fl := strings.ToLower(strings.TrimSpace(fn))
	if fl == "" {
		return false
	}
	sl := strings.ToLower(c.Symbol)
	if sl == fl || strings.HasSuffix(sl, "::"+fl) || strings.HasSuffix(sl, "."+fl) {
		return true
	}
	for _, a := range c.SymbolAliases {
		if strings.ToLower(a) == fl {
			return true
		}
	}
	return false
}
