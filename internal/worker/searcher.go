package worker

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/indexer"
	"dist-log-analyzer/internal/model"
)

var searchBufPool = sync.Pool{
	New: func() interface{} {
		buf := make([]byte, 256*1024)
		return &buf
	},
}

type searchTask struct {
	fullPath string
	relPath  string
}

const (
	maxCollectedHits            = 5000
	maxPerFileHits              = 1000
	largeFileParallelThreshold = 32 * 1024 * 1024 // 32MB 以上文件开启多核分块并行检索
	defaultChunkSize           = 32 * 1024 * 1024 // 32MB 每个分块
)

// encodeStringSliceUnambiguous 使用长度前缀生成无歧义字符串，彻底杜绝包含分隔符的词组缓存碰撞
func encodeStringSliceUnambiguous(items []string) string {
	if len(items) == 0 {
		return ""
	}
	var sb strings.Builder
	for _, it := range items {
		sb.WriteString(strconv.Itoa(len(it)))
		sb.WriteByte(':')
		sb.WriteString(it)
		sb.WriteByte(';')
	}
	return sb.String()
}

type searchCacheKey struct {
	extractDir    string
	archiveID     string
	filePath      string
	filePathsStr  string
	keyword       string
	termsStr      string
	operator      string
	startTime     string
	endTime       string
	isRegex       bool
	caseSensitive bool
	wholeWord     bool
	level         string
	contextLines  int
}

type searchCacheItem struct {
	allHits         []model.SearchHit
	fileSummaries   []model.SearchFileSummary
	histogram       []model.TimeHistogramBucket
	extractedTraces []string
	facets          map[string]map[string]int64
	expiresAt       time.Time
}

type searchLRUEntry struct {
	key   searchCacheKey
	value *searchCacheItem
}

var (
	queryCacheMu   sync.Mutex
	queryCacheMap  = make(map[searchCacheKey]*list.Element)
	queryCacheList = list.New()
	maxLRUEntries  = 100
)

func getCachedHits(key searchCacheKey) (*searchCacheItem, bool) {
	queryCacheMu.Lock()
	defer queryCacheMu.Unlock()
	elem, found := queryCacheMap[key]
	if !found {
		return nil, false
	}
	entry := elem.Value.(*searchLRUEntry)
	if time.Now().After(entry.value.expiresAt) {
		queryCacheList.Remove(elem)
		delete(queryCacheMap, key)
		return nil, false
	}
	queryCacheList.MoveToFront(elem)
	return entry.value, true
}

func setCachedHits(key searchCacheKey, hits []model.SearchHit, summaries []model.SearchFileSummary, hist []model.TimeHistogramBucket, traces []string, facets map[string]map[string]int64, ttl time.Duration) {
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	queryCacheMu.Lock()
	defer queryCacheMu.Unlock()

	now := time.Now()
	item := &searchCacheItem{
		allHits:         hits,
		fileSummaries:   summaries,
		histogram:       hist,
		extractedTraces: traces,
		facets:          facets,
		expiresAt:       now.Add(ttl),
	}

	if elem, exists := queryCacheMap[key]; exists {
		queryCacheList.MoveToFront(elem)
		elem.Value.(*searchLRUEntry).value = item
		return
	}

	// 达到容量上限时，淘汰最久未使用的尾部条目
	if queryCacheList.Len() >= maxLRUEntries {
		oldest := queryCacheList.Back()
		if oldest != nil {
			queryCacheList.Remove(oldest)
			delete(queryCacheMap, oldest.Value.(*searchLRUEntry).key)
		}
	}

	elem := queryCacheList.PushFront(&searchLRUEntry{
		key:   key,
		value: item,
	})
	queryCacheMap[key] = elem
}

// SearchLogs 保持向后兼容的检索入口
func SearchLogs(extractDir string, q *model.SearchQuery) (*model.SearchResponse, error) {
	return SearchLogsContext(context.Background(), extractDir, q)
}

// SearchLogsContext 在目标解压目录下执行高并发、支持级联取消、分块并行加速的日志检索
func SearchLogsContext(ctx context.Context, extractDir string, q *model.SearchQuery) (*model.SearchResponse, error) {
	start := time.Now()
	resp := &model.SearchResponse{
		Page:     q.Page,
		PageSize: q.PageSize,
		Hits:     make([]model.SearchHit, 0),
	}
	if resp.Page <= 0 {
		resp.Page = 1
	}
	if resp.PageSize <= 0 {
		resp.PageSize = 50
	}
	if q.ContextLines < 0 {
		q.ContextLines = 2
	} else if q.ContextLines > 10 {
		q.ContextLines = 10
	}

	targetLevel := strings.ToUpper(strings.TrimSpace(q.Level))

	terms := q.NormalizedTerms()
	operator := q.NormalizedOperator()
	filePathsStr := encodeStringSliceUnambiguous(q.FilePaths)
	termsStr := encodeStringSliceUnambiguous(terms)

	// 1. 检查短期结果缓存 (0ms 极速响应翻页与模式切换)
	cacheKey := searchCacheKey{
		extractDir:    extractDir,
		archiveID:     q.ArchiveID,
		filePath:      q.FilePath,
		filePathsStr:  filePathsStr,
		keyword:       q.Keyword,
		termsStr:      termsStr,
		operator:      operator,
		startTime:     q.StartTime,
		endTime:       q.EndTime,
		isRegex:       q.IsRegex,
		caseSensitive: q.CaseSensitive,
		wholeWord:     q.WholeWord,
		level:         targetLevel,
		contextLines:  q.ContextLines,
	}
	if cachedItem, ok := getCachedHits(cacheKey); ok {
		resp.TotalHits = int64(len(cachedItem.allHits))
		resp.FileSummaries = cachedItem.fileSummaries
		resp.Histogram = cachedItem.histogram
		resp.ExtractedTraces = cachedItem.extractedTraces
		resp.Facets = cachedItem.facets
		offset := (resp.Page - 1) * resp.PageSize
		if offset < len(cachedItem.allHits) {
			end := offset + resp.PageSize
			if end > len(cachedItem.allHits) {
				end = len(cachedItem.allHits)
			}
			resp.Hits = cachedItem.allHits[offset:end]
		}
		resp.CostMS = time.Since(start).Milliseconds()
		return resp, nil
	}

	matcher, err := newLineMatcher(q)
	if err != nil {
		return nil, err
	}

	// 2. 流式生产-消费派发与全局并发控制
	searchCtx, cancelSearch := context.WithCancel(ctx)
	defer cancelSearch()

	taskChan := make(chan searchTask, 256)

	// 生产者协程边遍历边投递，遭遇上下文取消或全局熔断时立即终止遍历
	go func() {
		defer close(taskChan)
		_ = filepath.WalkDir(extractDir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if searchCtx.Err() != nil {
				return filepath.SkipAll
			}
			if d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(extractDir, path)
			if model.IsInternalIndexFile(rel) {
				return nil
			}

			// 单文件或多文件限定过滤：若显式提供 FilePaths 列表，则以 FilePaths 为准；否则回退至单个 FilePath
			if len(q.FilePaths) > 0 {
				matchedFile := false
				for _, fp := range q.FilePaths {
					if fp != "" && (strings.EqualFold(rel, fp) || strings.Contains(strings.ToLower(rel), strings.ToLower(fp))) {
						matchedFile = true
						break
					}
				}
				if !matchedFile {
					return nil
				}
			} else if q.FilePath != "" {
				if !strings.Contains(strings.ToLower(rel), strings.ToLower(q.FilePath)) {
					return nil
				}
			}

			select {
			case taskChan <- searchTask{fullPath: path, relPath: rel}:
				return nil
			case <-searchCtx.Done():
				return filepath.SkipAll
			}
		})
	}()

	workerCount := runtime.NumCPU()
	if workerCount > 16 {
		workerCount = 16
	}
	if workerCount < 1 {
		workerCount = 1
	}

	const defaultMaxSearchHitCap = 50000
	var (
		mu             sync.Mutex
		allMatchedHits []model.SearchHit
		fileSummaryMap = make(map[string]*model.SearchFileSummary)
		wg             sync.WaitGroup
		isTruncated    bool
	)

	// 启动 Worker 池并发消费任务
	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range taskChan {
				if searchCtx.Err() != nil {
					return
				}
				allocHits := 0 // 0 代表单文件无硬编码截断，由外层 defaultMaxSearchHitCap 统一熔断保护
				var hits []model.SearchHit
				fi, statErr := os.Stat(t.fullPath)
				if statErr == nil && fi.Size() >= largeFileParallelThreshold {
					hits, _ = searchInSingleFileParallelWithMatcher(searchCtx, t.fullPath, t.relPath, fi.Size(), matcher, targetLevel, q.ContextLines, allocHits)
				} else {
					hits = searchInSingleFileWithMatcher(searchCtx, t.fullPath, t.relPath, matcher, targetLevel, q.ContextLines, allocHits)
				}

				if len(hits) > 0 {
					mu.Lock()
					fileSummaryMap[t.relPath] = &model.SearchFileSummary{
						FilePath:  t.relPath,
						TotalHits: int64(len(hits)),
						MaxLevel:  findMaxLevel(hits),
					}
					if len(allMatchedHits) < defaultMaxSearchHitCap {
						remaining := defaultMaxSearchHitCap - len(allMatchedHits)
						if len(hits) > remaining {
							allMatchedHits = append(allMatchedHits, hits[:remaining]...)
							isTruncated = true
							cancelSearch() // 触发防 DoS 阈值截断，快速释放并发工作协程
						} else {
							allMatchedHits = append(allMatchedHits, hits...)
						}
					} else {
						isTruncated = true
						cancelSearch()
					}
					mu.Unlock()
				}
			}
		}()
	}
	wg.Wait()

	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	// 结果确定性排序：按文件路径升序、行号升序做稳定排序，消除并发乱序抖动
	sort.Slice(allMatchedHits, func(i, j int) bool {
		if allMatchedHits[i].FilePath != allMatchedHits[j].FilePath {
			return allMatchedHits[i].FilePath < allMatchedHits[j].FilePath
		}
		return allMatchedHits[i].LineNumber < allMatchedHits[j].LineNumber
	})

	if len(allMatchedHits) == 0 && len(fileSummaryMap) == 0 {
		resp.CostMS = time.Since(start).Milliseconds()
		return resp, nil
	}

	// 汇总各文件统计并排序 (命中数由高到低)
	var fileSummaries []model.SearchFileSummary
	for _, s := range fileSummaryMap {
		fileSummaries = append(fileSummaries, *s)
	}
	sort.Slice(fileSummaries, func(i, j int) bool {
		if fileSummaries[i].TotalHits != fileSummaries[j].TotalHits {
			return fileSummaries[i].TotalHits > fileSummaries[j].TotalHits
		}
		return fileSummaries[i].FilePath < fileSummaries[j].FilePath
	})

	// 4. 构建时序频次直方图、提取 TraceID 与多维分面
	hist, traces, facets := buildSearchHistogramAndFacets(allMatchedHits)

	// 写入短期缓存 (全包检索缓存 5 分钟，单文件专属搜索缓存 10 分钟，支持用户连续下拉翻页极速响应)
	cacheTTL := 5 * time.Minute
	isSingleFileSearch := (q.FilePath != "" && len(q.FilePaths) <= 1)
	if isSingleFileSearch {
		cacheTTL = 10 * time.Minute
	}
	setCachedHits(cacheKey, allMatchedHits, fileSummaries, hist, traces, facets, cacheTTL)

	resp.TotalHits = int64(len(allMatchedHits))
	resp.FileSummaries = fileSummaries
	resp.Histogram = hist
	resp.ExtractedTraces = traces
	resp.Facets = facets
	resp.Truncated = isTruncated

	// 进行分页切片
	offset := (resp.Page - 1) * resp.PageSize
	if offset < len(allMatchedHits) {
		end := offset + resp.PageSize
		if end > len(allMatchedHits) {
			end = len(allMatchedHits)
		}
		resp.Hits = allMatchedHits[offset:end]
	}

	resp.CostMS = time.Since(start).Milliseconds()
	return resp, nil
}

// ParseLogTimeToTime 解析日志常见时间戳格式为 time.Time
func ParseLogTimeToTime(tsStr string) (time.Time, bool) {
	if tsStr == "" {
		return time.Time{}, false
	}
	layouts := []string{
		"2006-01-02 15:04:05.000000",
		"2006-01-02 15:04:05.000",
		"2006-01-02 15:04:05",
		"2006-01-02T15:04:05.000000Z07:00",
		"2006-01-02T15:04:05Z07:00",
		"2006-01-02T15:04:05",
		"2006/01/02 15:04:05",
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, tsStr); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func parseLogTimeToTime(tsStr string) (time.Time, bool) {
	return ParseLogTimeToTime(tsStr)
}

func buildSearchHistogramAndFacets(hits []model.SearchHit) ([]model.TimeHistogramBucket, []string, map[string]map[string]int64) {
	facets := map[string]map[string]int64{
		"level": make(map[string]int64),
		"file":  make(map[string]int64),
	}

	var parsedTimes []time.Time
	type timeHitPair struct {
		t time.Time
		h model.SearchHit
	}
	timeToHitMap := make([]timeHitPair, 0, len(hits))

	traceSet := make(map[string]bool)
	var extractedTraces []string

	for _, h := range hits {
		lvl := strings.ToUpper(h.Level)
		if lvl == "" {
			lvl = "INFO"
		}
		facets["level"][lvl]++
		facets["file"][h.FilePath]++

		if tr := indexer.ExtractTraceID(h.Content); tr != "" && !traceSet[tr] {
			traceSet[tr] = true
			if len(extractedTraces) < 20 {
				extractedTraces = append(extractedTraces, tr)
			}
		}

		if t, ok := parseLogTimeToTime(h.Timestamp); ok {
			parsedTimes = append(parsedTimes, t)
			timeToHitMap = append(timeToHitMap, timeHitPair{t: t, h: h})
		}
	}

	var histogram []model.TimeHistogramBucket
	if len(parsedTimes) > 0 {
		minT := parsedTimes[0]
		maxT := parsedTimes[0]
		for _, t := range parsedTimes {
			if t.Before(minT) {
				minT = t
			}
			if t.After(maxT) {
				maxT = t
			}
		}

		bucketCount := 20
		duration := maxT.Sub(minT)
		if duration <= time.Second {
			b := model.TimeHistogramBucket{
				Timestamp:  minT.Format("2006-01-02 15:04:05"),
				TotalCount: int64(len(parsedTimes)),
			}
			for _, th := range timeToHitMap {
				accumulateBucketLevel(&b, th.h.Level)
			}
			histogram = append(histogram, b)
		} else {
			step := duration / time.Duration(bucketCount)
			if step < time.Second {
				step = time.Second
			}
			buckets := make([]model.TimeHistogramBucket, bucketCount)
			for i := 0; i < bucketCount; i++ {
				bt := minT.Add(time.Duration(i) * step)
				buckets[i] = model.TimeHistogramBucket{
					Timestamp: bt.Format("2006-01-02 15:04:05"),
				}
			}

			for _, th := range timeToHitMap {
				idx := int(th.t.Sub(minT) / step)
				if idx < 0 {
					idx = 0
				} else if idx >= bucketCount {
					idx = bucketCount - 1
				}
				buckets[idx].TotalCount++
				accumulateBucketLevel(&buckets[idx], th.h.Level)
			}
			histogram = buckets
		}
	}

	return histogram, extractedTraces, facets
}

func accumulateBucketLevel(b *model.TimeHistogramBucket, lvl string) {
	switch strings.ToUpper(lvl) {
	case "FATAL", "CRITICAL":
		b.FatalCount++
	case "ERROR":
		b.ErrorCount++
	case "WARN", "WARNING":
		b.WarnCount++
	default:
		b.InfoCount++
	}
}

func findMaxLevel(hits []model.SearchHit) string {
	hasErr := false
	hasWarn := false
	for _, h := range hits {
		lvl := strings.ToUpper(h.Level)
		if lvl == "FATAL" || lvl == "CRITICAL" {
			return "CRITICAL"
		}
		if lvl == "ERROR" {
			hasErr = true
		} else if lvl == "WARN" || lvl == "WARNING" {
			hasWarn = true
		}
	}
	if hasErr {
		return "ERROR"
	}
	if hasWarn {
		return "WARN"
	}
	return "INFO"
}

type pendingSearchHit struct {
	hit       model.SearchHit
	remaining int
}

// lineMatcher 结构化多词与时序行匹配器 (支持 AND/OR、全词匹配、大小写、正则与时间范围)
type lineMatcher struct {
	terms         [][]byte
	regs          []*regexp.Regexp
	operator      string // "AND" or "OR"
	caseSensitive bool
	isRegex       bool
	wholeWord     bool
	startTime     time.Time
	hasStartTime  bool
	endTime       time.Time
	hasEndTime    bool
}

func newLineMatcher(q *model.SearchQuery) (*lineMatcher, error) {
	lm := &lineMatcher{
		operator:      q.NormalizedOperator(),
		caseSensitive: q.CaseSensitive,
		isRegex:       q.IsRegex,
		wholeWord:     q.WholeWord,
	}

	if q.StartTime != "" {
		if t, ok := parseLogTimeToTime(q.StartTime); ok {
			lm.startTime = t
			lm.hasStartTime = true
		}
	}
	if q.EndTime != "" {
		if t, ok := parseLogTimeToTime(q.EndTime); ok {
			lm.endTime = t
			lm.hasEndTime = true
		}
	}

	terms := q.NormalizedTerms()
	for _, term := range terms {
		if lm.isRegex {
			pattern := term
			if lm.wholeWord {
				pattern = `\b(?:` + pattern + `)\b`
			}
			if !lm.caseSensitive {
				pattern = "(?i)" + pattern
			}
			r, err := regexp.Compile(pattern)
			if err != nil {
				return nil, fmt.Errorf("无效正则表达式 [%s]: %w", term, err)
			}
			lm.regs = append(lm.regs, r)
		} else {
			lm.terms = append(lm.terms, []byte(term))
		}
	}

	return lm, nil
}

func (lm *lineMatcher) Match(lineBytes []byte) bool {
	// 1. 时间范围过滤
	if lm.hasStartTime || lm.hasEndTime {
		if tsStr := extractTimestamp(string(lineBytes)); tsStr != "" {
			if t, ok := parseLogTimeToTime(tsStr); ok {
				if lm.hasStartTime && t.Before(lm.startTime) {
					return false
				}
				if lm.hasEndTime && t.After(lm.endTime) {
					return false
				}
			}
		}
	}

	// 2. 空关键词，全部匹配
	if len(lm.terms) == 0 && len(lm.regs) == 0 {
		return true
	}

	// 3. 多词匹配计算
	if lm.operator == "OR" {
		if lm.isRegex {
			for _, r := range lm.regs {
				if r.Match(lineBytes) {
					return true
				}
			}
			return false
		}
		for _, tb := range lm.terms {
			if lm.matchSingleTerm(lineBytes, tb) {
				return true
			}
		}
		return false
	}

	// AND (默认)
	if lm.isRegex {
		for _, r := range lm.regs {
			if !r.Match(lineBytes) {
				return false
			}
		}
		return true
	}
	for _, tb := range lm.terms {
		if !lm.matchSingleTerm(lineBytes, tb) {
			return false
		}
	}
	return true
}

func (lm *lineMatcher) matchSingleTerm(lineBytes, termBytes []byte) bool {
	if len(termBytes) == 0 {
		return true
	}
	if lm.wholeWord {
		return bytesContainsWholeWord(lineBytes, termBytes, lm.caseSensitive)
	}
	if lm.caseSensitive {
		return bytes.Contains(lineBytes, termBytes)
	}
	return bytesContainsFoldASCII(lineBytes, termBytes)
}

func (lm *lineMatcher) canSkipChunk(bc *BloomChunkMeta) bool {
	if bc == nil || len(lm.terms) == 0 {
		return false
	}
	if lm.operator == "OR" {
		allAbsent := true
		for _, tb := range lm.terms {
			if len(tb) < 3 || bc.Filter.MayContainSearchKeyword(tb) {
				allAbsent = false
				break
			}
		}
		return allAbsent
	}
	for _, tb := range lm.terms {
		if len(tb) >= 3 && !bc.Filter.MayContainSearchKeyword(tb) {
			return true
		}
	}
	return false
}

func (lm *lineMatcher) canSkipFile(idx *ChunkBloomIndex) bool {
	if idx == nil || len(idx.Chunks) == 0 || len(lm.terms) == 0 {
		return false
	}
	for _, bc := range idx.Chunks {
		if !lm.canSkipChunk(&bc) {
			return false
		}
	}
	return true
}

// ================= 超大单文件多核分块并行检索 =================

type fileChunk struct {
	index     int
	startOff  int64
	endOff    int64
	startLine int64 // 绝对起始行号 (若 > 0 则可直接计算精准绝对行号)
}

type chunkResult struct {
	index      int
	totalLines int64
	hits       []model.SearchHit
	err        error
}

// calculateFileChunks 将大文件按行边界对齐均匀切分成 N 个数据块，耗时 < 1ms
func calculateFileChunks(fullPath string, fileSize int64, numChunks int) ([]fileChunk, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	approxChunkSize := fileSize / int64(numChunks)
	rawOffsets := make([]int64, numChunks+1)
	rawOffsets[0] = 0
	rawOffsets[numChunks] = fileSize

	buf := make([]byte, 64*1024)
	for i := 1; i < numChunks; i++ {
		targetOff := int64(i) * approxChunkSize
		if targetOff >= fileSize {
			rawOffsets[i] = fileSize
			continue
		}

		// 从 targetOff 开始寻找首个 '\n'，作为严格对齐的行起始偏移
		currOff := targetOff
		found := false
		for currOff < fileSize {
			n, readErr := f.ReadAt(buf, currOff)
			if n > 0 {
				idx := bytes.IndexByte(buf[:n], '\n')
				if idx != -1 {
					rawOffsets[i] = currOff + int64(idx) + 1
					found = true
					break
				}
				currOff += int64(n)
			}
			if readErr != nil {
				break
			}
		}
		if !found {
			rawOffsets[i] = fileSize
		}
	}

	chunks := make([]fileChunk, 0, numChunks)
	for i := 0; i < numChunks; i++ {
		start := rawOffsets[i]
		end := rawOffsets[i+1]
		if start < end {
			chunks = append(chunks, fileChunk{
				index:    len(chunks),
				startOff: start,
				endOff:   end,
			})
		}
	}
	return chunks, nil
}

func searchChunk(ctx context.Context, fullPath, relPath string, chunk fileChunk, reg *regexp.Regexp, literalKw []byte, caseSensitive, isRegex, wholeWord bool, levelFilter string, contextLines int) chunkResult {
	matcher := &lineMatcher{
		operator:      "AND",
		caseSensitive: caseSensitive,
		isRegex:       isRegex,
		wholeWord:     wholeWord,
	}
	if reg != nil {
		matcher.regs = []*regexp.Regexp{reg}
	} else if len(literalKw) > 0 {
		matcher.terms = [][]byte{literalKw}
	}
	return searchChunkWithMatcher(ctx, fullPath, relPath, chunk, matcher, levelFilter, contextLines)
}

func searchChunkWithMatcher(ctx context.Context, fullPath, relPath string, chunk fileChunk, matcher *lineMatcher, levelFilter string, contextLines int) chunkResult {
	res := chunkResult{index: chunk.index}

	f, err := os.Open(fullPath)
	if err != nil {
		res.err = err
		return res
	}
	defer f.Close()
	adviseSequential(f)

	section := io.NewSectionReader(f, chunk.startOff, chunk.endOff-chunk.startOff)
	scanner := bufio.NewScanner(section)
	bufPtr := searchBufPool.Get().(*[]byte)
	defer searchBufPool.Put(bufPtr)
	scanner.Buffer(*bufPtr, 10*1024*1024)

	var lineNum int64 = 0
	ring := newByteRing(contextLines)
	var pending []*pendingSearchHit

	checkCounter := 0
	for scanner.Scan() {
		checkCounter++
		if checkCounter%1024 == 0 {
			if ctx.Err() != nil {
				res.err = ctx.Err()
				return res
			}
		}

		lineNum++
		lineBytes := scanner.Bytes()

		if len(pending) > 0 {
			lineText := string(lineBytes)
			var activePending []*pendingSearchHit
			for _, p := range pending {
				p.hit.ContextAfter = append(p.hit.ContextAfter, lineText)
				p.remaining--
				if p.remaining <= 0 {
					res.hits = append(res.hits, p.hit)
				} else {
					activePending = append(activePending, p)
				}
			}
			pending = activePending
		}

		var lineLevel string
		if levelFilter != "" && levelFilter != "ALL" {
			lineLevel = detectLogLevelBytes(lineBytes)
			if !matchLogLevel(lineLevel, levelFilter) {
				ring.push(lineBytes)
				continue
			}
		}

		matched := true
		if matcher != nil {
			matched = matcher.Match(lineBytes)
		}

		if !matched {
			ring.push(lineBytes)
			continue
		}

		lineText := string(lineBytes)
		contextBefore := ring.toStrings()
		if lineLevel == "" {
			lineLevel = detectLogLevelBytes(lineBytes)
		}

		newHit := model.SearchHit{
			FilePath:      relPath,
			LineNumber:    lineNum, // 相对本分块的局部行号
			Content:       lineText,
			Level:         lineLevel,
			Timestamp:     extractTimestamp(lineText),
			ContextBefore: contextBefore,
			ContextAfter:  make([]string, 0, contextLines),
		}

		if contextLines == 0 {
			res.hits = append(res.hits, newHit)
		} else {
			pending = append(pending, &pendingSearchHit{
				hit:       newHit,
				remaining: contextLines,
			})
		}

		ring.push(lineBytes)
	}

	if sErr := scanner.Err(); sErr != nil {
		res.err = sErr
		log.Printf("[Search] 分块 [%d-%d] 扫描中断/错误: %v", chunk.startOff, chunk.endOff, sErr)
	}

	for _, p := range pending {
		res.hits = append(res.hits, p.hit)
	}

	res.totalLines = lineNum
	return res
}

// searchInSingleFileParallel 对大文件利用多核进行分块并行检索 (兼容旧签名)
func searchInSingleFileParallel(ctx context.Context, fullPath, relPath string, fileSize int64, reg *regexp.Regexp, literalKw []byte, caseSensitive, isRegex, wholeWord bool, levelFilter string, contextLines int, maxHits int) ([]model.SearchHit, error) {
	matcher := &lineMatcher{
		operator:      "AND",
		caseSensitive: caseSensitive,
		isRegex:       isRegex,
		wholeWord:     wholeWord,
	}
	if reg != nil {
		matcher.regs = []*regexp.Regexp{reg}
	} else if len(literalKw) > 0 {
		matcher.terms = [][]byte{literalKw}
	}
	return searchInSingleFileParallelWithMatcher(ctx, fullPath, relPath, fileSize, matcher, levelFilter, contextLines, maxHits)
}

func searchInSingleFileParallelWithMatcher(ctx context.Context, fullPath, relPath string, fileSize int64, matcher *lineMatcher, levelFilter string, contextLines int, maxHits int) ([]model.SearchHit, error) {
	workerCount := runtime.NumCPU()
	if workerCount < 2 {
		workerCount = 2
	}
	if workerCount > 16 {
		workerCount = 16
	}

	var chunks []fileChunk
	var hasPrecomputedStartLines bool

	// 1. 尝试快速获取已有的分块布隆稀疏索引执行 Skip-Scan 优化 (跳过 90%~99% 的无关分块与磁盘 I/O)
	bloomIdx, _ := GetExistingBloomIndex(fullPath)
	if bloomIdx != nil && len(bloomIdx.Chunks) > 0 {
		hasPrecomputedStartLines = true
		chunks = make([]fileChunk, 0, len(bloomIdx.Chunks))
		for _, bc := range bloomIdx.Chunks {
			if matcher != nil && matcher.canSkipChunk(&bc) {
				continue
			}
			chunks = append(chunks, fileChunk{
				index:     int(bc.ChunkIndex),
				startOff:  bc.StartOffset,
				endOff:    bc.EndOffset,
				startLine: bc.StartLine,
			})
		}
	} else {
		// 2. 无布隆索引时，回退至基础等距分块切分
		numChunks := int(fileSize / defaultChunkSize)
		if numChunks < workerCount {
			numChunks = workerCount
		}
		if numChunks > 256 {
			numChunks = 256
		}

		var err error
		chunks, err = calculateFileChunks(fullPath, fileSize, numChunks)
		if err != nil {
			return nil, err
		}
	}

	if len(chunks) == 0 {
		// 整个文件都被布隆过滤器安全跳过，直接返回空结果
		return nil, nil
	}

	activeWorkers := workerCount
	if activeWorkers > len(chunks) {
		activeWorkers = len(chunks)
	}

	type chunkWorkItem struct {
		c    fileChunk
		slot int
	}

	results := make([]chunkResult, len(chunks))
	chunkChan := make(chan chunkWorkItem, len(chunks))
	for slot, c := range chunks {
		chunkChan <- chunkWorkItem{c: c, slot: slot}
	}
	close(chunkChan)

	var wg sync.WaitGroup
	var errOnce sync.Once
	var firstErr error

	for i := 0; i < activeWorkers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range chunkChan {
				if ctx.Err() != nil {
					errOnce.Do(func() { firstErr = ctx.Err() })
					return
				}
				res := searchChunkWithMatcher(ctx, fullPath, relPath, item.c, matcher, levelFilter, contextLines)
				if res.err != nil && res.err != context.Canceled {
					errOnce.Do(func() { firstErr = res.err })
				}
				results[item.slot] = res
			}
		}()
	}
	wg.Wait()

	if firstErr != nil && firstErr != context.Canceled {
		return nil, firstErr
	}
	if ctx.Err() != nil && ctx.Err() != context.Canceled {
		return nil, ctx.Err()
	}

	// 汇总前缀和并计算精准绝对行号
	var allHits []model.SearchHit
	var currentBaseLine int64 = 1

	for slot, res := range results {
		c := chunks[slot]
		var base int64
		if hasPrecomputedStartLines && c.startLine > 0 {
			base = c.startLine
		} else {
			base = currentBaseLine
		}

		for _, hit := range res.hits {
			hit.LineNumber = base + hit.LineNumber - 1
			allHits = append(allHits, hit)
			if maxHits > 0 && len(allHits) >= maxHits {
				return allHits, nil
			}
		}
		currentBaseLine += res.totalLines
	}

	return allHits, nil
}

// searchInSingleFile 单协程流式搜索单个文件 (兼容旧签名)
func searchInSingleFile(ctx context.Context, fullPath, relPath string, reg *regexp.Regexp, literalKw []byte, caseSensitive, isRegex, wholeWord bool, levelFilter string, contextLines int, maxHits int) []model.SearchHit {
	matcher := &lineMatcher{
		operator:      "AND",
		caseSensitive: caseSensitive,
		isRegex:       isRegex,
		wholeWord:     wholeWord,
	}
	if reg != nil {
		matcher.regs = []*regexp.Regexp{reg}
	} else if len(literalKw) > 0 {
		matcher.terms = [][]byte{literalKw}
	}
	return searchInSingleFileWithMatcher(ctx, fullPath, relPath, matcher, levelFilter, contextLines, maxHits)
}

func searchInSingleFileWithMatcher(ctx context.Context, fullPath, relPath string, matcher *lineMatcher, levelFilter string, contextLines int, maxHits int) []model.SearchHit {
	// 0. 前置检查布隆过滤器：若所有分块均判定绝对不含该关键字，零磁盘 I/O 直接跳过该文件
	if matcher != nil && len(matcher.terms) > 0 {
		if bloomIdx, _ := GetExistingBloomIndex(fullPath); bloomIdx != nil && len(bloomIdx.Chunks) > 0 {
			if matcher.canSkipFile(bloomIdx) {
				return nil
			}
		}
	}

	f, err := os.Open(fullPath)
	if err != nil {
		return nil
	}
	defer f.Close()
	adviseSequential(f)

	scanner := bufio.NewScanner(f)
	bufPtr := searchBufPool.Get().(*[]byte)
	defer searchBufPool.Put(bufPtr)
	scanner.Buffer(*bufPtr, 10*1024*1024)

	var hits []model.SearchHit
	ring := newByteRing(contextLines)
	var pending []*pendingSearchHit

	var lineNum int64 = 0
	checkCounter := 0

	for scanner.Scan() {
		checkCounter++
		if checkCounter%1024 == 0 {
			if ctx.Err() != nil {
				return hits
			}
		}

		lineNum++
		lineBytes := scanner.Bytes()

		// 1. 先为等待后续上下文的 pending hit 追加当前行
		if len(pending) > 0 {
			lineText := string(lineBytes)
			var activePending []*pendingSearchHit
			for _, p := range pending {
				p.hit.ContextAfter = append(p.hit.ContextAfter, lineText)
				p.remaining--
				if p.remaining <= 0 {
					hits = append(hits, p.hit)
				} else {
					activePending = append(activePending, p)
				}
			}
			pending = activePending

			if maxHits > 0 && len(hits) >= maxHits {
				break
			}
		}

		// 2. 判断当前行是否匹配日志级别
		var lineLevel string
		if levelFilter != "" && levelFilter != "ALL" {
			lineLevel = detectLogLevelBytes(lineBytes)
			if !matchLogLevel(lineLevel, levelFilter) {
				ring.push(lineBytes)
				continue
			}
		}

		// 3. 检查关键词与多词条件匹配
		matched := true
		if matcher != nil {
			matched = matcher.Match(lineBytes)
		}

		if !matched {
			ring.push(lineBytes)
			continue
		}

		// 4. 命中：此时才分配 string 构造 SearchHit 实体
		lineText := string(lineBytes)
		contextBefore := ring.toStrings()
		if lineLevel == "" {
			lineLevel = detectLogLevelBytes(lineBytes)
		}

		newHit := model.SearchHit{
			FilePath:      relPath,
			LineNumber:    lineNum,
			Content:       lineText,
			Level:         lineLevel,
			Timestamp:     extractTimestamp(lineText),
			ContextBefore: contextBefore,
			ContextAfter:  make([]string, 0, contextLines),
		}

		if contextLines == 0 {
			hits = append(hits, newHit)
			if maxHits > 0 && len(hits) >= maxHits {
				break
			}
		} else {
			pending = append(pending, &pendingSearchHit{
				hit:       newHit,
				remaining: contextLines,
			})
		}

		// 5. 将当前行推入前序环形缓冲区
		ring.push(lineBytes)
	}

	if sErr := scanner.Err(); sErr != nil {
		log.Printf("[Search] 文件 %s 扫描中断/错误: %v", relPath, sErr)
	}

	// 处理尾部未填满的 pending hits
	for _, p := range pending {
		hits = append(hits, p.hit)
	}

	return hits
}

// bytesContainsFoldASCII 零内存分配的 ASCII 大小写不敏感快速子串匹配
func bytesContainsFoldASCII(s, substr []byte) bool {
	if len(substr) == 0 {
		return true
	}
	if len(s) < len(substr) {
		return false
	}
	c0 := substr[0]
	c0Alt := c0
	if c0 >= 'a' && c0 <= 'z' {
		c0Alt = c0 - 32
	} else if c0 >= 'A' && c0 <= 'Z' {
		c0Alt = c0 + 32
	}

	maxI := len(s) - len(substr)
	for i := 0; i <= maxI; i++ {
		b := s[i]
		if b == c0 || b == c0Alt {
			matched := true
			for j := 1; j < len(substr); j++ {
				sb := s[i+j]
				tb := substr[j]
				if sb != tb {
					if sb >= 'A' && sb <= 'Z' {
						sb += 32
					}
					if tb >= 'A' && tb <= 'Z' {
						tb += 32
					}
					if sb != tb {
						matched = false
						break
					}
				}
			}
			if matched {
				return true
			}
		}
	}
	return false
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_'
}

// bytesContainsWholeWord 零内存分配检查 s 中是否包含全词匹配的 substr (支持大小写敏感控制与单词边界 \b)
func bytesContainsWholeWord(s, substr []byte, caseSensitive bool) bool {
	n := len(substr)
	if n == 0 {
		return true
	}
	m := len(s)
	if m < n {
		return false
	}

	c0 := substr[0]
	c0Alt := c0
	if !caseSensitive {
		if c0 >= 'a' && c0 <= 'z' {
			c0Alt = c0 - 32
		} else if c0 >= 'A' && c0 <= 'Z' {
			c0Alt = c0 + 32
		}
	}

	maxI := m - n
	for i := 0; i <= maxI; i++ {
		b := s[i]
		var hitFirst bool
		if caseSensitive {
			hitFirst = (b == c0)
		} else {
			hitFirst = (b == c0 || b == c0Alt)
		}

		if hitFirst {
			// 前边界检查：i == 0 或者前一个字符不是单词字符
			if i > 0 && isWordByte(s[i-1]) {
				continue
			}

			matched := true
			for j := 1; j < n; j++ {
				sb := s[i+j]
				tb := substr[j]
				if caseSensitive {
					if sb != tb {
						matched = false
						break
					}
				} else {
					if sb != tb {
						if sb >= 'A' && sb <= 'Z' {
							sb += 32
						}
						if tb >= 'A' && tb <= 'Z' {
							tb += 32
						}
						if sb != tb {
							matched = false
							break
						}
					}
				}
			}

			if matched {
				// 后边界检查：i+n == m 或者后一个字符不是单词字符
				if i+n < m && isWordByte(s[i+n]) {
					continue
				}
				return true
			}
		}
	}
	return false
}

// extractLongestSearchLiteral 从正则表达式中提取最长连续字面量字符串用于预过滤
func extractLongestSearchLiteral(pattern string) string {
	metaChars := `.*+?^${}()|[]\`
	parts := strings.FieldsFunc(pattern, func(r rune) bool {
		return strings.ContainsRune(metaChars, r)
	})
	longest := ""
	for _, p := range parts {
		clean := strings.TrimSpace(p)
		if len(clean) > len(longest) {
			longest = clean
		}
	}
	return longest
}

// detectLogLevelBytes 零内存分配快速检测日志级别，优先检测行首结构化标准标签 [INFO]/[WARN]/[ERR]
func detectLogLevelBytes(b []byte) string {
	header := b
	if len(header) > 160 {
		header = header[:160]
	}

	// 1. 优先检测行首结构化括号标签 (如 [INFO], [WARN], [ERR], [ERROR], [FATAL], <WARN>, |INFO| 等)
	if bytes.Contains(header, []byte("[FATAL]")) || bytes.Contains(header, []byte("[fatal]")) ||
		bytes.Contains(header, []byte("[CRIT]")) || bytes.Contains(header, []byte("[CRITICAL]")) ||
		bytes.Contains(header, []byte("[PANIC]")) || bytes.Contains(header, []byte("[EMERG]")) {
		return "FATAL"
	}
	if bytes.Contains(header, []byte("[ERROR]")) || bytes.Contains(header, []byte("[error]")) ||
		bytes.Contains(header, []byte("[ERR]")) || bytes.Contains(header, []byte("[err]")) {
		return "ERROR"
	}
	if bytes.Contains(header, []byte("[WARN]")) || bytes.Contains(header, []byte("[warn]")) ||
		bytes.Contains(header, []byte("[WARNING]")) || bytes.Contains(header, []byte("[warning]")) {
		return "WARN"
	}
	if bytes.Contains(header, []byte("[INFO]")) || bytes.Contains(header, []byte("[info]")) ||
		bytes.Contains(header, []byte("[NOTICE]")) || bytes.Contains(header, []byte("[notice]")) {
		return "INFO"
	}
	if bytes.Contains(header, []byte("[DEBUG]")) || bytes.Contains(header, []byte("[debug]")) ||
		bytes.Contains(header, []byte("[TRACE]")) || bytes.Contains(header, []byte("[trace]")) {
		return "DEBUG"
	}

	// 2. 优先检测冒号分隔的标准标签 (如 FATAL:, ERROR:, ERR:, WARN:, INFO:, DEBUG:)
	if bytes.Contains(header, []byte("FATAL:")) || bytes.Contains(header, []byte("CRIT:")) || bytes.Contains(header, []byte("CRITICAL:")) {
		return "FATAL"
	}
	if bytes.Contains(header, []byte("ERROR:")) || bytes.Contains(header, []byte("ERR:")) || bytes.Contains(header, []byte("error:")) {
		return "ERROR"
	}
	if bytes.Contains(header, []byte("WARN:")) || bytes.Contains(header, []byte("WARNING:")) || bytes.Contains(header, []byte("warning:")) {
		return "WARN"
	}
	if bytes.Contains(header, []byte("INFO:")) || bytes.Contains(header, []byte("info:")) || bytes.Contains(header, []byte("NOTICE:")) {
		return "INFO"
	}
	if bytes.Contains(header, []byte("DEBUG:")) || bytes.Contains(header, []byte("debug:")) || bytes.Contains(header, []byte("TRACE:")) {
		return "DEBUG"
	}

	// 3. 通用关键字检测 (避免匹配到非独立子串)
	if bytes.Contains(b, []byte("FATAL")) || bytes.Contains(b, []byte("fatal")) || bytes.Contains(b, []byte("EMERG")) || bytes.Contains(b, []byte("PANIC")) {
		return "FATAL"
	}
	if bytes.Contains(b, []byte("CRIT")) || bytes.Contains(b, []byte("critical")) || bytes.Contains(b, []byte("CRITICAL")) {
		return "CRITICAL"
	}
	if bytes.Contains(b, []byte("ERROR")) || bytes.Contains(b, []byte("Error")) || bytes.Contains(b, []byte("error")) {
		return "ERROR"
	}
	if bytes.Contains(b, []byte("WARN")) || bytes.Contains(b, []byte("warning")) || bytes.Contains(b, []byte("WARNING")) || bytes.Contains(b, []byte("Warn")) {
		return "WARN"
	}
	if bytes.Contains(b, []byte("INFO")) || bytes.Contains(b, []byte("info")) {
		return "INFO"
	}
	if bytes.Contains(b, []byte("DEBUG")) || bytes.Contains(b, []byte("debug")) || bytes.Contains(b, []byte("Debug")) {
		return "DEBUG"
	}
	if bytes.Contains(b, []byte("TRACE")) || bytes.Contains(b, []byte("trace")) {
		return "TRACE"
	}
	return "INFO"
}

type byteRing struct {
	lines  [][]byte
	head   int
	count  int
	maxCap int
}

func newByteRing(maxCap int) *byteRing {
	if maxCap <= 0 {
		return nil
	}
	r := &byteRing{
		lines:  make([][]byte, maxCap),
		maxCap: maxCap,
	}
	for i := range r.lines {
		r.lines[i] = make([]byte, 0, 256)
	}
	return r
}

func (r *byteRing) push(b []byte) {
	if r == nil || r.maxCap <= 0 {
		return
	}
	var slot int
	if r.count < r.maxCap {
		slot = (r.head + r.count) % r.maxCap
		r.count++
	} else {
		slot = r.head
		r.head = (r.head + 1) % r.maxCap
	}
	r.lines[slot] = append(r.lines[slot][:0], b...)
}

func (r *byteRing) toStrings() []string {
	if r == nil || r.count == 0 {
		return nil
	}
	res := make([]string, r.count)
	for i := 0; i < r.count; i++ {
		idx := (r.head + i) % r.maxCap
		res[i] = string(r.lines[idx])
	}
	return res
}

func pushToRing(ring *[]string, line string, maxCap int) {
	if maxCap <= 0 {
		return
	}
	if len(*ring) < maxCap {
		*ring = append(*ring, line)
	} else {
		copy((*ring)[0:], (*ring)[1:])
		(*ring)[maxCap-1] = line
	}
}

// detectLogLevel 零内存分配快速检测日志级别，避免 strings.ToUpper 全量字符串堆分配
func detectLogLevel(line string) string {
	header := line
	if len(header) > 160 {
		header = header[:160]
	}

	if strings.Contains(header, "[FATAL]") || strings.Contains(header, "[fatal]") ||
		strings.Contains(header, "[CRIT]") || strings.Contains(header, "[CRITICAL]") ||
		strings.Contains(header, "[PANIC]") || strings.Contains(header, "[EMERG]") {
		return "FATAL"
	}
	if strings.Contains(header, "[ERROR]") || strings.Contains(header, "[error]") ||
		strings.Contains(header, "[ERR]") || strings.Contains(header, "[err]") {
		return "ERROR"
	}
	if strings.Contains(header, "[WARN]") || strings.Contains(header, "[warn]") ||
		strings.Contains(header, "[WARNING]") || strings.Contains(header, "[warning]") {
		return "WARN"
	}
	if strings.Contains(header, "[INFO]") || strings.Contains(header, "[info]") ||
		strings.Contains(header, "[NOTICE]") || strings.Contains(header, "[notice]") {
		return "INFO"
	}
	if strings.Contains(header, "[DEBUG]") || strings.Contains(header, "[debug]") ||
		strings.Contains(header, "[TRACE]") || strings.Contains(header, "[trace]") {
		return "DEBUG"
	}

	if strings.Contains(header, "FATAL:") || strings.Contains(header, "CRIT:") || strings.Contains(header, "CRITICAL:") {
		return "FATAL"
	}
	if strings.Contains(header, "ERROR:") || strings.Contains(header, "ERR:") || strings.Contains(header, "error:") {
		return "ERROR"
	}
	if strings.Contains(header, "WARN:") || strings.Contains(header, "WARNING:") || strings.Contains(header, "warning:") {
		return "WARN"
	}
	if strings.Contains(header, "INFO:") || strings.Contains(header, "info:") || strings.Contains(header, "NOTICE:") {
		return "INFO"
	}
	if strings.Contains(header, "DEBUG:") || strings.Contains(header, "debug:") || strings.Contains(header, "TRACE:") {
		return "DEBUG"
	}

	if strings.Contains(line, "FATAL") || strings.Contains(line, "fatal") || strings.Contains(line, "EMERG") || strings.Contains(line, "PANIC") {
		return "FATAL"
	}
	if strings.Contains(line, "CRIT") || strings.Contains(line, "critical") || strings.Contains(line, "CRITICAL") {
		return "CRITICAL"
	}
	if strings.Contains(line, "ERROR") || strings.Contains(line, "Error") || strings.Contains(line, "error") {
		return "ERROR"
	}
	if strings.Contains(line, "WARN") || strings.Contains(line, "warning") || strings.Contains(line, "WARNING") || strings.Contains(line, "Warn") {
		return "WARN"
	}
	if strings.Contains(line, "INFO") || strings.Contains(line, "info") {
		return "INFO"
	}
	if strings.Contains(line, "DEBUG") || strings.Contains(line, "debug") || strings.Contains(line, "Debug") {
		return "DEBUG"
	}
	if strings.Contains(line, "TRACE") || strings.Contains(line, "trace") {
		return "TRACE"
	}
	return "INFO"
}

func matchLogLevel(detected, filter string) bool {
	if filter == "ERROR" {
		return detected == "ERROR" || detected == "CRITICAL" || detected == "FATAL"
	}
	if filter == "WARN" {
		return detected == "WARN" || detected == "ERROR" || detected == "CRITICAL" || detected == "FATAL"
	}
	return detected == filter
}

var timeRegexList = []*regexp.Regexp{
	regexp.MustCompile(`\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(\.\d+)?`),
	regexp.MustCompile(`\w{3}\s+\d{1,2}\s+\d{2}:\d{2}:\d{2}`),
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func extractTimestamp(line string) string {
	// Fast Path: 绝大多数分布式系统与服务日志（分布式组件/应用中间件/syslog）以 ISO 8601 或 YYYY-MM-DD 开头
	if len(line) >= 19 {
		b := line[:19]
		if (b[4] == '-' || b[4] == '/') && (b[7] == '-' || b[7] == '/') &&
			(b[10] == ' ' || b[10] == 'T') && b[13] == ':' && b[16] == ':' &&
			isDigit(b[0]) && isDigit(b[1]) && isDigit(b[2]) && isDigit(b[3]) &&
			isDigit(b[5]) && isDigit(b[6]) && isDigit(b[8]) && isDigit(b[9]) &&
			isDigit(b[11]) && isDigit(b[12]) && isDigit(b[14]) && isDigit(b[15]) &&
			isDigit(b[17]) && isDigit(b[18]) {
			end := 19
			if len(line) > 20 && line[19] == '.' {
				end = 20
				for end < len(line) && isDigit(line[end]) {
					end++
				}
			}
			return line[:end]
		}
	}
	for _, reg := range timeRegexList {
		if match := reg.FindString(line); match != "" {
			return match
		}
	}
	return ""
}

