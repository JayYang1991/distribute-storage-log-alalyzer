package worker

import (
	"bufio"
	"bytes"
	"container/list"
	"context"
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
	"unicode/utf8"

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
	maxCollectedHits           = 5000
	maxPerFileHits             = 1000
	archiveWidePerFileHitCap   = 10000            // 全包检索时单文件公平上限，防止单个刷屏文件饿死其他文件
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
	extractDir     string
	archiveID      string
	filePath       string
	filePathsStr   string
	exactFilePaths bool
	keyword        string
	termsStr       string
	operator       string
	startTime      string
	endTime        string
	isRegex        bool
	caseSensitive  bool
	wholeWord      bool
	level          string
	contextLines   int
}

type searchCacheItem struct {
	truncated           bool
	allHits             []model.SearchHit
	hitsByFile          map[string][]model.SearchHit
	fileSummaries       []model.SearchFileSummary
	histogram           []model.TimeHistogramBucket
	extractedTraces     []string
	facets              map[string]map[string]int64
	excludedNoTimeCount int64
	expiresAt           time.Time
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

func setCachedHits(key searchCacheKey, hits []model.SearchHit, summaries []model.SearchFileSummary, hist []model.TimeHistogramBucket, traces []string, facets map[string]map[string]int64, excludedNoTimeCount int64, truncated bool, ttl time.Duration) {
	if ttl <= 0 {
		ttl = 60 * time.Second
	}
	queryCacheMu.Lock()
	defer queryCacheMu.Unlock()

	now := time.Now()
	item := &searchCacheItem{
		truncated:           truncated,
		allHits:             hits,
		hitsByFile:          buildHitsByFile(hits),
		fileSummaries:       summaries,
		histogram:           hist,
		extractedTraces:     traces,
		facets:              facets,
		excludedNoTimeCount: excludedNoTimeCount,
		expiresAt:           now.Add(ttl),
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
		ExactFilePaths: q.ExactFilePaths,
		Page:           q.Page,
		PageSize:       q.PageSize,
		Hits:           make([]model.SearchHit, 0),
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
		extractDir:     extractDir,
		archiveID:      q.ArchiveID,
		filePath:       q.FilePath,
		filePathsStr:   filePathsStr,
		exactFilePaths: q.ExactFilePaths,
		keyword:        q.Keyword,
		termsStr:       termsStr,
		operator:       operator,
		startTime:      q.StartTime,
		endTime:        q.EndTime,
		isRegex:        q.IsRegex,
		caseSensitive:  q.CaseSensitive,
		wholeWord:      q.WholeWord,
		level:          targetLevel,
		contextLines:   q.ContextLines,
	}
	if cachedItem, ok := getCachedHits(cacheKey); ok {
		populateSearchResponseFromCache(resp, q, cachedItem)
		resp.CostMS = time.Since(start).Milliseconds()
		return resp, nil
	}

	// 若单文件精确翻页未直接命中缓存，尝试复用已缓存的全包或过滤父结果
	if !q.GroupByFile && len(q.FilePaths) == 1 && q.ExactFilePaths {
		var parentCandidates []searchCacheKey
		if q.FilePath != "" {
			pk := cacheKey
			pk.filePathsStr = ""
			pk.exactFilePaths = false
			parentCandidates = append(parentCandidates, pk)
		}
		pkAll := cacheKey
		pkAll.filePath = ""
		pkAll.filePathsStr = ""
		pkAll.exactFilePaths = false
		parentCandidates = append(parentCandidates, pkAll)

		for _, parentKey := range parentCandidates {
			if parentItem, ok := getCachedHits(parentKey); ok {
				if populateSingleFileFromParentCache(resp, q, q.FilePaths[0], parentItem) {
					resp.CostMS = time.Since(start).Milliseconds()
					return resp, nil
				}
			}
		}
	}

	matcher, err := newLineMatcher(q)
	if err != nil {
		return nil, err
	}

	// 2. 流式生产-消费派发与全局并发控制
	searchCtx, cancelSearch := context.WithCancel(ctx)
	defer cancelSearch()

	taskChan := make(chan searchTask, 256)

	// 生产者协程：精确文件路径走 O(1) 直达解析（避免 2w+ 文件目录遍历），否则边遍历边投递
	go func() {
		defer close(taskChan)
		if q.ExactFilePaths && len(q.FilePaths) > 0 {
			seenExact := make(map[string]struct{}, len(q.FilePaths))
			for _, rawFP := range q.FilePaths {
				if searchCtx.Err() != nil {
					return
				}
				cleanFP := filepath.ToSlash(strings.TrimSpace(rawFP))
				if cleanFP == "" || cleanFP == "." || strings.HasPrefix(cleanFP, "/") || strings.Contains(cleanFP, "\\") {
					continue
				}
				hasDotDot := false
				for _, seg := range strings.Split(cleanFP, "/") {
					if seg == ".." || seg == "" {
						hasDotDot = true
						break
					}
				}
				if hasDotDot || model.IsInternalIndexFile(cleanFP) || model.IsChatContextMedia(cleanFP) {
					continue
				}
				fullPath := filepath.Join(extractDir, filepath.FromSlash(cleanFP))
				if !model.IsSafeSubpath(extractDir, fullPath) {
					continue
				}
				// 校验路径每一级均非符号链接且目标为常规可读文件，与 WalkDir 安全语义严格一致
				if !isSafeNonSymlinkRegularFile(extractDir, cleanFP) {
					continue
				}
				rel, relErr := filepath.Rel(extractDir, fullPath)
				if relErr != nil {
					continue
				}
				relSlash := filepath.ToSlash(rel)
				if relSlash != cleanFP {
					continue
				}
				if _, dup := seenExact[rel]; dup {
					continue
				}
				seenExact[rel] = struct{}{}
				select {
				case taskChan <- searchTask{fullPath: fullPath, relPath: rel}:
				case <-searchCtx.Done():
					return
				}
			}
			return
		}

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
			if d.Type()&os.ModeSymlink != 0 {
				return nil
			}
			rel, _ := filepath.Rel(extractDir, path)
			if model.IsInternalIndexFile(rel) || model.IsChatContextMedia(rel) {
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
	isArchiveWide := strings.TrimSpace(q.FilePath) == "" && len(q.FilePaths) == 0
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
				perFileCap := defaultMaxSearchHitCap // 非全包模式上限等于全局上限；全包模式启用公平配额防单文件饿死其他文件
				if isArchiveWide {
					perFileCap = archiveWidePerFileHitCap
				}
				scanLimit := perFileCap + 1 // 多探测 1 条以精确区分“恰好等于上限”与“真实截断”

				var hits []model.SearchHit
				fi, statErr := os.Stat(t.fullPath)
				if statErr == nil && fi.Size() >= largeFileParallelThreshold {
					hits, _ = searchInSingleFileParallelWithMatcher(searchCtx, t.fullPath, t.relPath, fi.Size(), matcher, targetLevel, q.ContextLines, scanLimit)
				} else {
					hits = searchInSingleFileWithMatcher(searchCtx, t.fullPath, t.relPath, matcher, targetLevel, q.ContextLines, scanLimit)
				}

				fileTruncated := false
				if len(hits) > perFileCap {
					fileTruncated = true
					hits = hits[:perFileCap]
				}

				if len(hits) > 0 {
					mu.Lock()
					if len(allMatchedHits) < defaultMaxSearchHitCap {
						remaining := defaultMaxSearchHitCap - len(allMatchedHits)
						keptHits := hits
						keptTruncated := fileTruncated
						if len(hits) > remaining {
							keptHits = hits[:remaining]
							keptTruncated = true
							isTruncated = true
							cancelSearch() // 触发防 DoS 阈值截断，快速释放并发工作协程
						}
						if !isArchiveWide && keptTruncated {
							isTruncated = true
						}
						allMatchedHits = append(allMatchedHits, keptHits...)
						fileSummaryMap[t.relPath] = &model.SearchFileSummary{
							FilePath:  t.relPath,
							TotalHits: int64(len(keptHits)),
							MaxLevel:  findMaxLevel(keptHits),
							Truncated: keptTruncated,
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
	isSingleFileSearch := (q.FilePath != "" && len(q.FilePaths) <= 1) || (q.ExactFilePaths && len(q.FilePaths) == 1)
	if isSingleFileSearch {
		cacheTTL = 10 * time.Minute
	}
	setCachedHits(cacheKey, allMatchedHits, fileSummaries, hist, traces, facets, matcher.ExcludedNoTimeCount, isTruncated, cacheTTL)

	resp.Truncated = isTruncated
	cachedItem := &searchCacheItem{
		truncated:           isTruncated,
		allHits:             allMatchedHits,
		hitsByFile:          buildHitsByFile(allMatchedHits),
		fileSummaries:       fileSummaries,
		histogram:           hist,
		extractedTraces:     traces,
		facets:              facets,
		excludedNoTimeCount: matcher.ExcludedNoTimeCount,
	}
	populateSearchResponseFromCache(resp, q, cachedItem)

	resp.CostMS = time.Since(start).Milliseconds()
	return resp, nil
}

func buildHitsByFile(sortedHits []model.SearchHit) map[string][]model.SearchHit {
	if len(sortedHits) == 0 {
		return nil
	}
	byFile := make(map[string][]model.SearchHit)
	startIdx := 0
	currFile := sortedHits[0].FilePath
	for i := 1; i <= len(sortedHits); i++ {
		if i == len(sortedHits) || sortedHits[i].FilePath != currFile {
			byFile[currFile] = sortedHits[startIdx:i]
			if i < len(sortedHits) {
				startIdx = i
				currFile = sortedHits[i].FilePath
			}
		}
	}
	return byFile
}

func searchLevelPriority(level string) int {
	switch strings.ToUpper(strings.TrimSpace(level)) {
	case "FATAL", "CRITICAL":
		return 5
	case "ERROR":
		return 4
	case "WARN", "WARNING":
		return 3
	case "INFO":
		return 2
	case "DEBUG":
		return 1
	default:
		return 0
	}
}

func normalizeFileSortMode(sortMode string) string {
	switch strings.ToLower(strings.TrimSpace(sortMode)) {
	case "hits":
		return "hits"
	case "path":
		return "path"
	default:
		return "severity"
	}
}

func sortSearchFileSummaries(summaries []model.SearchFileSummary, sortMode string) []model.SearchFileSummary {
	out := make([]model.SearchFileSummary, len(summaries))
	copy(out, summaries)
	mode := normalizeFileSortMode(sortMode)
	sort.Slice(out, func(i, j int) bool {
		switch mode {
		case "path":
			return out[i].FilePath < out[j].FilePath
		case "hits":
			if out[i].TotalHits != out[j].TotalHits {
				return out[i].TotalHits > out[j].TotalHits
			}
			return out[i].FilePath < out[j].FilePath
		default: // severity
			pi := searchLevelPriority(out[i].MaxLevel)
			pj := searchLevelPriority(out[j].MaxLevel)
			if pi != pj {
				return pi > pj
			}
			if out[i].TotalHits != out[j].TotalHits {
				return out[i].TotalHits > out[j].TotalHits
			}
			return out[i].FilePath < out[j].FilePath
		}
	})
	return out
}

func populateSearchResponseFromCache(resp *model.SearchResponse, q *model.SearchQuery, item *searchCacheItem) {
	resp.Truncated = item.truncated
	resp.TotalHits = int64(len(item.allHits))
	resp.ExcludedNoTimeCount = item.excludedNoTimeCount
	resp.Histogram = item.histogram
	resp.ExtractedTraces = item.extractedTraces
	resp.Facets = item.facets

	if !q.GroupByFile {
		resp.FileSummaries = item.fileSummaries
		offset := (resp.Page - 1) * resp.PageSize
		if q.Offset > 0 {
			offset = q.Offset
		}
		if offset < len(item.allHits) {
			end := offset + resp.PageSize
			if end > len(item.allHits) {
				end = len(item.allHits)
			}
			resp.Hits = item.allHits[offset:end]
		}
		return
	}

	sortMode := normalizeFileSortMode(q.FileSort)
	sortedSummaries := sortSearchFileSummaries(item.fileSummaries, sortMode)
	resp.FileSummaries = sortedSummaries
	resp.TotalFiles = len(sortedSummaries)
	resp.FileSort = sortMode

	filePage := q.FilePage
	if filePage <= 0 {
		filePage = resp.Page
	}
	if filePage <= 0 {
		filePage = 1
	}
	filePageSize := q.FilePageSize
	if filePageSize <= 0 {
		filePageSize = 20
	}
	if filePageSize > 100 {
		filePageSize = 100
	}
	perFilePreview := q.PerFilePreview
	if perFilePreview <= 0 {
		perFilePreview = 10
	}
	if perFilePreview > 100 {
		perFilePreview = 100
	}
	if len(sortedSummaries) == 1 && perFilePreview < 50 {
		perFilePreview = 50
	}

	resp.FilePage = filePage
	resp.FilePageSize = filePageSize

	startFile := (filePage - 1) * filePageSize
	if startFile >= len(sortedSummaries) {
		resp.FileGroups = make([]model.SearchFileGroup, 0)
		return
	}
	endFile := startFile + filePageSize
	if endFile > len(sortedSummaries) {
		endFile = len(sortedSummaries)
	}

	groups := make([]model.SearchFileGroup, 0, endFile-startFile)
	previewHits := make([]model.SearchHit, 0)
	for _, sum := range sortedSummaries[startFile:endFile] {
		fileHits := item.hitsByFile[sum.FilePath]
		previewEnd := perFilePreview
		if previewEnd > len(fileHits) {
			previewEnd = len(fileHits)
		}
		var sliceHits []model.SearchHit
		if previewEnd > 0 {
			sliceHits = make([]model.SearchHit, previewEnd)
			copy(sliceHits, fileHits[:previewEnd])
			previewHits = append(previewHits, sliceHits...)
		} else {
			sliceHits = make([]model.SearchHit, 0)
		}
		groups = append(groups, model.SearchFileGroup{
			FilePath:  sum.FilePath,
			TotalHits: sum.TotalHits,
			MaxLevel:  sum.MaxLevel,
			Truncated: sum.Truncated,
			Hits:      sliceHits,
			HasMore:   previewEnd < len(fileHits) || sum.Truncated,
		})
	}
	resp.FileGroups = groups
	resp.Hits = previewHits
}

func populateSingleFileFromParentCache(resp *model.SearchResponse, q *model.SearchQuery, targetFile string, parent *searchCacheItem) bool {
	if parent == nil {
		return false
	}
	targetSlash := filepath.ToSlash(targetFile)
	var matchedSummary *model.SearchFileSummary
	for i := range parent.fileSummaries {
		s := &parent.fileSummaries[i]
		if s.FilePath == targetFile || filepath.ToSlash(s.FilePath) == targetSlash {
			matchedSummary = s
			break
		}
	}
	if matchedSummary == nil {
		if parent.truncated {
			return false
		}
		resp.TotalHits = 0
		resp.ExcludedNoTimeCount = parent.excludedNoTimeCount
		resp.FileSummaries = make([]model.SearchFileSummary, 0)
		return true
	}

	fileHits := parent.hitsByFile[matchedSummary.FilePath]
	offset := (resp.Page - 1) * resp.PageSize
	if q.Offset > 0 {
		offset = q.Offset
	}
	if offset < 0 {
		offset = 0
	}
	needEnd := offset + resp.PageSize

	// 当父缓存对该文件触发过公平配额截断时：
	// - 若为明确的全量单文件深挖 (q.Offset <= 0，如点击“只看此文件”或从第 1 页完整检索) 或翻页超出已缓存窗口，回源读取全量；
	// - 若为分组预览“加载本文件更多”增量翻页 (q.Offset > 0) 且所需窗口仍在已缓存的 10,000 条内，0ms 直接切片返回并保留截断标记。
	if matchedSummary.Truncated && (q.Offset <= 0 || needEnd > len(fileHits)) {
		return false
	}

	resp.Truncated = matchedSummary.Truncated
	resp.TotalHits = int64(len(fileHits))
	resp.ExcludedNoTimeCount = parent.excludedNoTimeCount
	resp.FileSummaries = []model.SearchFileSummary{*matchedSummary}

	// 增量展开 (offset > 0) 只需日志行与总数，跳过全量直方图与分面重算
	if q.Offset <= 0 {
		hist, traces, facets := buildSearchHistogramAndFacets(fileHits)
		resp.Histogram = hist
		resp.ExtractedTraces = traces
		resp.Facets = facets
	}

	if offset < len(fileHits) {
		end := needEnd
		if end > len(fileHits) {
			end = len(fileHits)
		}
		resp.Hits = fileHits[offset:end]
	}
	return true
}

func isSafeNonSymlinkRegularFile(extractDir, relSlash string) bool {
	curr := extractDir
	parts := strings.Split(relSlash, "/")
	for i, seg := range parts {
		curr = filepath.Join(curr, seg)
		info, err := os.Lstat(curr)
		if err != nil {
			return false
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return false
		}
		if i < len(parts)-1 {
			if !info.IsDir() {
				return false
			}
		} else if info.IsDir() {
			return false
		}
	}
	return true
}

// ParseLogTimeToTime 解析日志常见时间戳格式为 time.Time (统一代理至 indexer.ParseLogTimeToTime)
func ParseLogTimeToTime(tsStr string) (time.Time, bool) {
	return indexer.ParseLogTimeToTime(tsStr)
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
				StartTime:  minT.Format("2006-01-02 15:04:05"),
				EndTime:    maxT.Add(time.Second).Format("2006-01-02 15:04:05"),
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
				et := bt.Add(step)
				if i == bucketCount-1 && maxT.Add(time.Second).After(et) {
					et = maxT.Add(time.Second)
				}
				buckets[i] = model.TimeHistogramBucket{
					Timestamp: bt.Format("2006-01-02 15:04:05"),
					StartTime: bt.Format("2006-01-02 15:04:05"),
					EndTime:   et.Format("2006-01-02 15:04:05"),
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

// lineMatcher 结构化多词与时序行匹配器，继承通用 indexer.SearchLineMatcher
type lineMatcher struct {
	indexer.SearchLineMatcher
}

func newLineMatcher(q *model.SearchQuery) (*lineMatcher, error) {
	inner, err := indexer.NewSearchLineMatcher(q)
	if err != nil {
		return nil, err
	}
	return &lineMatcher{SearchLineMatcher: *inner}, nil
}

func (lm *lineMatcher) canSkipChunk(bc *BloomChunkMeta) bool {
	if bc == nil || len(lm.Terms) == 0 {
		return false
	}
	if lm.Operator == "OR" {
		allAbsent := true
		for _, tb := range lm.Terms {
			if len(tb) < 3 || bc.Filter.MayContainSearchKeyword(tb) {
				allAbsent = false
				break
			}
		}
		return allAbsent
	}
	for _, tb := range lm.Terms {
		if len(tb) >= 3 && !bc.Filter.MayContainSearchKeyword(tb) {
			return true
		}
	}
	return false
}

func (lm *lineMatcher) canSkipFile(idx *ChunkBloomIndex) bool {
	if idx == nil || len(idx.Chunks) == 0 || len(lm.Terms) == 0 {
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

func searchChunkWithMatcher(ctx context.Context, fullPath, relPath string, chunk fileChunk, matcher *lineMatcher, levelFilter string, contextLines int) chunkResult {
	return searchChunkWithMatcherWithRef(ctx, fullPath, relPath, chunk, matcher, levelFilter, contextLines, time.Time{}, 0)
}

func searchChunkWithMatcherWithRef(ctx context.Context, fullPath, relPath string, chunk fileChunk, matcher *lineMatcher, levelFilter string, contextLines int, fileModTime time.Time, maxHits int) chunkResult {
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
	hitLimitReached := false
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
			if maxHits > 0 && len(res.hits) >= maxHits {
				hitLimitReached = true
				break
			}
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
			matched = matcher.MatchWithRef(lineBytes, fileModTime)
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
			Timestamp:     extractTimestampWithRef(lineText, fileModTime),
			ContextBefore: contextBefore,
			ContextAfter:  make([]string, 0, contextLines),
		}

		if contextLines == 0 {
			res.hits = append(res.hits, newHit)
			if maxHits > 0 && len(res.hits) >= maxHits {
				hitLimitReached = true
				break
			}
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

	if !hitLimitReached {
		for _, p := range pending {
			res.hits = append(res.hits, p.hit)
			if maxHits > 0 && len(res.hits) >= maxHits {
				break
			}
		}
	}

	res.totalLines = lineNum
	return res
}

// searchInSingleFileParallel 对大文件利用多核进行分块并行检索 (兼容旧签名)
func searchInSingleFileParallel(ctx context.Context, fullPath, relPath string, fileSize int64, reg *regexp.Regexp, literalKw []byte, caseSensitive, isRegex, wholeWord bool, levelFilter string, contextLines int, maxHits int) ([]model.SearchHit, error) {
	matcher := &lineMatcher{
		SearchLineMatcher: indexer.SearchLineMatcher{
			Operator:      "AND",
			CaseSensitive: caseSensitive,
			IsRegex:       isRegex,
			WholeWord:     wholeWord,
		},
	}
	if reg != nil {
		matcher.Regs = []*regexp.Regexp{reg}
	} else if len(literalKw) > 0 {
		matcher.Terms = [][]byte{literalKw}
	}
	return searchInSingleFileParallelWithMatcher(ctx, fullPath, relPath, fileSize, matcher, levelFilter, contextLines, maxHits)
}

func searchInSingleFileParallelWithMatcher(ctx context.Context, fullPath, relPath string, fileSize int64, matcher *lineMatcher, levelFilter string, contextLines int, maxHits int) ([]model.SearchHit, error) {
	var fileModTime time.Time
	if fi, statErr := os.Stat(fullPath); statErr == nil {
		fileModTime = fi.ModTime()
	}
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
				res := searchChunkWithMatcherWithRef(ctx, fullPath, relPath, item.c, matcher, levelFilter, contextLines, fileModTime, maxHits)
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
		SearchLineMatcher: indexer.SearchLineMatcher{
			Operator:      "AND",
			CaseSensitive: caseSensitive,
			IsRegex:       isRegex,
			WholeWord:     wholeWord,
		},
	}
	if reg != nil {
		matcher.Regs = []*regexp.Regexp{reg}
	} else if len(literalKw) > 0 {
		matcher.Terms = [][]byte{literalKw}
	}
	return searchInSingleFileWithMatcher(ctx, fullPath, relPath, matcher, levelFilter, contextLines, maxHits)
}

func searchInSingleFileWithMatcher(ctx context.Context, fullPath, relPath string, matcher *lineMatcher, levelFilter string, contextLines int, maxHits int) []model.SearchHit {
	// 0. 前置检查布隆过滤器：若所有分块均判定绝对不含该关键字，零磁盘 I/O 直接跳过该文件
	if matcher != nil && len(matcher.Terms) > 0 {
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

	var fileModTime time.Time
	if fi, statErr := f.Stat(); statErr == nil {
		fileModTime = fi.ModTime()
	}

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
			if !utf8.ValidString(lineText) {
				lineText = model.NormalizeString(lineText)
			}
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
			matched = matcher.MatchWithRef(lineBytes, fileModTime)
		}

		if !matched {
			ring.push(lineBytes)
			continue
		}

		// 4. 命中：此时才分配 string 构造 SearchHit 实体
		lineText := string(lineBytes)
		if !utf8.ValidString(lineText) {
			lineText = model.NormalizeString(lineText)
		}
		contextBefore := ring.toStrings()
		if lineLevel == "" {
			lineLevel = detectLogLevelBytes(lineBytes)
		}

		newHit := model.SearchHit{
			FilePath:      relPath,
			LineNumber:    lineNum,
			Content:       lineText,
			Level:         lineLevel,
			Timestamp:     extractTimestampWithRef(lineText, fileModTime),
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
		s := string(r.lines[idx])
		if !utf8.ValidString(s) {
			s = model.NormalizeString(s)
		}
		res[i] = s
	}
	return res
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

func extractTimestampWithRef(line string, refTime time.Time) string {
	t, tsStr, ok := indexer.ExtractSearchTimestampWithRef(line, refTime)
	if !ok || tsStr == "" {
		return ""
	}
	if !refTime.IsZero() && t.Year() != 0 {
		if rawT, rawOk := indexer.ParseLogTimeToTime(tsStr); rawOk && rawT.Year() == 0 {
			if t.Nanosecond() > 0 {
				return t.Format("2006-01-02 15:04:05.999999999")
			}
			return t.Format("2006-01-02 15:04:05")
		}
	}
	return tsStr
}
