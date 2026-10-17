package ai

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"dist-log-analyzer/internal/indexer"
	"dist-log-analyzer/internal/model"
)

// ValidateSafePath 检查目标文件是否物理上完全属于归档解压目录，严防软链接逃逸与 .. 越权
func ValidateSafePath(archiveExtractDir, userPath string) (string, error) {
	cleanDir := filepath.Clean(archiveExtractDir)
	if cleanDir == "" || cleanDir == "." {
		return "", fmt.Errorf("归档解压根目录无效")
	}

	target := filepath.Join(cleanDir, filepath.Clean(userPath))

	// 1. 相对路径前缀校验
	rel, err := filepath.Rel(cleanDir, target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("路径越权访问: %s", userPath)
	}

	// 2. 解析真实的物理符号链接，严防软链接逃逸至外部敏感目录
	evalDir, err := filepath.EvalSymlinks(cleanDir)
	if err != nil {
		evalDir = cleanDir
	}

	evalTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		// 如果文件尚未创建或不存在，验证其父目录真实物理路径
		parentEval, pErr := filepath.EvalSymlinks(filepath.Dir(target))
		if pErr != nil || (!strings.HasPrefix(parentEval, evalDir) && parentEval != evalDir) {
			return "", fmt.Errorf("非法软链接逃逸路径: %s", userPath)
		}
		evalTarget = target
	}

	if !strings.HasPrefix(evalTarget, evalDir) && evalTarget != evalDir {
		return "", fmt.Errorf("软链接指向外部未授权区域: %s -> %s", userPath, evalTarget)
	}

	return evalTarget, nil
}

// ReadLogWindow 读取指定日志文件的局部窗口 (最多读取 80 行，防止撑爆上下文)
func ReadLogWindow(archiveExtractDir, relPath string, startLine, endLine int) (string, error) {
	obs, _, _, _, err := ReadLogWindowWithDetails(archiveExtractDir, relPath, startLine, endLine)
	return obs, err
}

// ReadLogWindowWithDetails 读取指定日志文件的局部窗口并返回真实扫描行号与纯净日志内容
func ReadLogWindowWithDetails(
	archiveExtractDir, relPath string,
	startLine, endLine int,
) (displayObs string, actualStart, actualEnd int64, rawLines []string, err error) {
	if startLine <= 0 {
		startLine = 1
	}
	if endLine < startLine {
		endLine = startLine + 40
	}
	// 硬上限 80 行
	if endLine-startLine > 80 {
		endLine = startLine + 80
	}

	realPath, err := ValidateSafePath(archiveExtractDir, relPath)
	if err != nil {
		return "", 0, 0, nil, err
	}

	f, err := os.Open(realPath)
	if err != nil {
		return "", 0, 0, nil, fmt.Errorf("无法打开日志文件: %w", err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	currentLine := 0
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("=== 文件: %s (行号: L%d - L%d) ===\n", filepath.Base(relPath), startLine, endLine))

	captured := 0
	for scanner.Scan() {
		currentLine++
		if currentLine < startLine {
			continue
		}
		if currentLine > endLine {
			break
		}

		line := scanner.Text()
		if actualStart == 0 {
			actualStart = int64(currentLine)
		}
		actualEnd = int64(currentLine)
		rawLines = append(rawLines, line)

		clipped := line
		if len([]rune(clipped)) > 200 {
			clipped = string([]rune(clipped)[:200]) + "..."
		}
		sb.WriteString(fmt.Sprintf("L%d: %s\n", currentLine, clipped))
		captured++
	}

	if err := scanner.Err(); err != nil {
		return "", 0, 0, nil, fmt.Errorf("读取日志流发生错误: %w", err)
	}

	if captured == 0 {
		return fmt.Sprintf("=== 文件: %s (未检索到指定行号 L%d-L%d 范围内的日志) ===", filepath.Base(relPath), startLine, endLine), 0, 0, nil, nil
	}

	return strings.TrimSpace(sb.String()), actualStart, actualEnd, rawLines, nil
}

// SearchLogPattern 在日志文件中检索指定关键字或正则表达式
// 严格具备：1500ms 超时限制、每 1000 行主动检查 ctx.Err()、最大匹配 20 条、单行 200 字符截断、总字符 3000 限制
func SearchLogPattern(ctx context.Context, archiveExtractDir, relPath, pattern string, maxMatches int) (string, error) {
	if strings.TrimSpace(pattern) == "" {
		return "", fmt.Errorf("检索 pattern 不能为空")
	}
	if maxMatches <= 0 {
		maxMatches = 10
	} else if maxMatches > 20 {
		maxMatches = 20
	}

	realPath, err := ValidateSafePath(archiveExtractDir, relPath)
	if err != nil {
		return "", err
	}

	// 1.5 秒硬超时控制
	searchCtx, cancel := context.WithTimeout(ctx, 1500*time.Millisecond)
	defer cancel()

	reg, regErr := regexp.Compile("(?i)" + pattern)

	f, err := os.Open(realPath)
	if err != nil {
		return "", fmt.Errorf("无法打开日志文件: %w", err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	lineNum := 0
	matchedCount := 0

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("=== 日志检索结果: %s (匹配规则: %s, 上限: %d 条) ===\n", filepath.Base(relPath), pattern, maxMatches))

	for scanner.Scan() {
		lineNum++

		// 每 1000 行显式检查一次 context 是否已超时或取消，立刻退出循环释放句柄
		if lineNum%1000 == 0 {
			if err := searchCtx.Err(); err != nil {
				sb.WriteString(fmt.Sprintf("> ⚠️ [探针提示] 文件扫描耗时达 1500ms 上限，已提前截断保护。共检索至 L%d 行。\n", lineNum))
				break
			}
		}

		line := scanner.Text()
		matched := false
		if regErr == nil {
			matched = reg.MatchString(line)
		} else {
			matched = strings.Contains(strings.ToLower(line), strings.ToLower(pattern))
		}

		if matched {
			matchedCount++
			if len([]rune(line)) > 200 {
				line = string([]rune(line)[:200]) + "..."
			}
			sb.WriteString(fmt.Sprintf("L%d: %s\n", lineNum, line))

			// 防撑爆：若结果文本已超过 3000 字符或达到上限条数，立刻退出
			if matchedCount >= maxMatches || sb.Len() >= 3000 {
				if matchedCount >= maxMatches {
					sb.WriteString(fmt.Sprintf("> *[已达到最大匹配数 %d 条，后续匹配已自动截断]*\n", maxMatches))
				}
				break
			}
		}
	}

	if matchedCount == 0 {
		return fmt.Sprintf("=== 日志检索结果: %s ===\n未检索到包含 '%s' 的日志行 (已扫描 %d 行)", filepath.Base(relPath), pattern, lineNum), nil
	}

	return strings.TrimSpace(sb.String()), nil
}

// InspectDeviceMetric 查询指定设备在诊断报告或指标中的历史异常详情
func InspectDeviceMetric(report *model.DiagnosisReport, deviceName string) (string, error) {
	if report == nil {
		return "未找到对应归档的诊断报告元数据", nil
	}
	target := strings.ToLower(strings.TrimSpace(deviceName))
	if target == "" {
		return "未指定有效的设备名", nil
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("=== 设备指标与异常排查: %s ===\n", deviceName))

	foundCount := 0

	// 1. 检索模式突变异常
	for _, mut := range report.PatternMutations {
		mutText := strings.ToLower(mut.Pattern + " " + mut.SampleFile + " " + mut.SampleLog)
		if strings.Contains(mutText, target) {
			foundCount++
			sb.WriteString(fmt.Sprintf("- [模式突变 %s] 样本: `%s` (文件: `%s#L%d`), 频次激增: `%.1fx` (首次: %s, 峰值: %s)\n",
				mut.Level, mut.SampleLog, mut.SampleFile, mut.SampleLine, mut.SurgeRatio, mut.FirstSeen, mut.PeakTime))
			if foundCount >= 5 {
				break
			}
		}
	}

	// 2. 检索日志诊断事件中的设备关联
	for _, ev := range report.Events {
		evLower := strings.ToLower(ev.MatchedContent + " " + ev.Description + " " + ev.FilePath + " " + ev.RuleName)
		if strings.Contains(evLower, target) {
			foundCount++
			lineInfo := ""
			if ev.LineNumber > 0 {
				lineInfo = fmt.Sprintf(" (%s#L%d)", filepath.Base(ev.FilePath), ev.LineNumber)
			}
			desc := ev.Description
			if desc == "" {
				desc = ev.MatchedContent
			}
			if len([]rune(desc)) > 100 {
				desc = string([]rune(desc)[:100]) + "..."
			}
			ruleInfo := ""
			if ev.RuleName != "" {
				ruleInfo = fmt.Sprintf(" %s", ev.RuleName)
			}
			sb.WriteString(fmt.Sprintf("- [事件 %s%s]%s: %s\n", ev.Severity, ruleInfo, lineInfo, desc))
			if foundCount >= 10 {
				break
			}
		}
	}

	if foundCount == 0 {
		return fmt.Sprintf("=== 设备指标与异常排查: %s ===\n诊断报告中未发现该设备的直接严重指标突变或异常事件。", deviceName), nil
	}

	return strings.TrimSpace(sb.String()), nil
}

// SearchArchiveLogs 全包/跨文件日志综合检索 (支持关键字、正则表达式、日志级别、时间范围与文件过滤)
// 具备 2500ms 超时限制、单行 200 字符截断、总字符 3500 限制与命中直方图时序分布提炼
func SearchArchiveLogs(
	ctx context.Context,
	archiveExtractDir string,
	keyword, level, filePath, startTime, endTime string,
	isRegex bool,
	maxResults int,
) (string, error) {
	text, _, err := SearchArchiveLogsWithEvidences(ctx, archiveExtractDir, keyword, level, filePath, startTime, endTime, isRegex, maxResults)
	return text, err
}

func SearchArchiveLogsWithEvidences(
	ctx context.Context,
	archiveExtractDir string,
	keyword, level, filePath, startTime, endTime string,
	isRegex bool,
	maxResults int,
) (string, []model.CopilotEvidenceItem, error) {
	return SearchArchiveLogsWithQuery(ctx, archiveExtractDir, model.SearchQuery{
		Keyword:   keyword,
		Level:     level,
		FilePath:  filePath,
		StartTime: startTime,
		EndTime:   endTime,
		IsRegex:   isRegex,
		Limit:     maxResults,
	})
}

// SearchArchiveLogsWithQuery 全包/跨节点日志全局检索 (支持多关键词 AND/OR 结构化匹配、正则表达式、级别、多路径与时间范围过滤)
func SearchArchiveLogsWithQuery(
	ctx context.Context,
	archiveExtractDir string,
	query model.SearchQuery,
) (string, []model.CopilotEvidenceItem, error) {
	terms := query.NormalizedTerms()
	operator := query.NormalizedOperator()

	if len(terms) == 0 && strings.TrimSpace(query.Level) == "" {
		return "", nil, fmt.Errorf("全包日志检索必须至少指定 keyword/terms 或 level 参数")
	}

	cleanDir, err := ValidateSafePath(archiveExtractDir, ".")
	if err != nil {
		return "", nil, fmt.Errorf("无效的归档解压根目录: %w", err)
	}

	maxResults := query.Limit
	if maxResults <= 0 {
		maxResults = 10
	} else if maxResults > 20 {
		maxResults = 20
	}

	searchCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	type regexMatcher struct {
		term string
		reg  *regexp.Regexp
	}
	var regexList []regexMatcher
	var termsLower []string

	if query.IsRegex {
		for _, t := range terms {
			r, rErr := regexp.Compile("(?i)" + t)
			if rErr != nil {
				return "", nil, fmt.Errorf("无效的正则表达式 %q: %w", t, rErr)
			}
			regexList = append(regexList, regexMatcher{term: t, reg: r})
		}
	} else {
		for _, t := range terms {
			termsLower = append(termsLower, strings.ToLower(t))
		}
	}

	targetLevel := strings.ToUpper(strings.TrimSpace(query.Level))

	var startT, endT time.Time
	hasStart := false
	hasEnd := false
	if query.StartTime != "" {
		if t, ok := parseLogTimeToTime(query.StartTime); ok {
			startT = t
			hasStart = true
		}
	}
	if query.EndTime != "" {
		if t, ok := parseLogTimeToTime(query.EndTime); ok {
			endT = t
			hasEnd = true
		}
	}

	// 路径过滤集: 若显式提供 FilePaths 集合，则以 FilePaths 为准；否则回退至 FilePath
	var targetPaths []string
	if len(query.FilePaths) > 0 {
		for _, fp := range query.FilePaths {
			fpTrim := strings.ToLower(strings.TrimSpace(fp))
			if fpTrim != "" {
				targetPaths = append(targetPaths, fpTrim)
			}
		}
	} else if strings.TrimSpace(query.FilePath) != "" {
		targetPaths = append(targetPaths, strings.ToLower(strings.TrimSpace(query.FilePath)))
	}

	type searchHitItem struct {
		filePath   string
		lineNumber int64
		level      string
		timestamp  string
		content    string
		t          time.Time
		hasTime    bool
	}

	var hits []searchHitItem
	var totalMatches int64
	startTimeCount := time.Now()

	walkErr := filepath.WalkDir(cleanDir, func(path string, d os.DirEntry, wErr error) error {
		if wErr != nil {
			return nil
		}
		if searchCtx.Err() != nil {
			return filepath.SkipAll
		}
		if d.IsDir() {
			return nil
		}

		rel, relErr := filepath.Rel(cleanDir, path)
		if relErr != nil || model.IsInternalIndexFile(rel) {
			return nil
		}

		relLower := strings.ToLower(rel)
		// 文件路径多目标匹配过滤
		if len(targetPaths) > 0 {
			matchedPath := false
			for _, tp := range targetPaths {
				if strings.Contains(relLower, tp) {
					matchedPath = true
					break
				}
			}
			if !matchedPath {
				return nil
			}
		}

		// 仅扫描常见文本与日志文件
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".log" && ext != ".txt" && ext != "" && !strings.Contains(path, "log") {
			return nil
		}

		f, openErr := os.Open(path)
		if openErr != nil {
			return nil
		}
		defer f.Close()

		scanner := bufio.NewScanner(f)
		var lineNo int64

		for scanner.Scan() {
			lineNo++
			if lineNo%1000 == 0 {
				if err := searchCtx.Err(); err != nil {
					return filepath.SkipAll
				}
			}

			line := scanner.Text()
			_, extractedLevel, tsStr := indexer.PreprocessLog(line)
			uLevel := strings.ToUpper(extractedLevel)

			// 级别过滤
			if targetLevel != "" && targetLevel != "ALL" {
				if uLevel != targetLevel {
					// 容错: ERR vs ERROR, WARN vs WARNING
					if targetLevel == "ERROR" && uLevel != "ERR" {
						continue
					} else if targetLevel == "WARN" && uLevel != "WARNING" && uLevel != "WRN" {
						continue
					} else if targetLevel != "ERROR" && targetLevel != "WARN" {
						continue
					}
				}
			}

			// 时间过滤
			var lineT time.Time
			hasLineT := false
			if tsStr != "" {
				if t, ok := parseLogTimeToTime(tsStr); ok {
					lineT = t
					hasLineT = true
					if hasStart && lineT.Before(startT) {
						continue
					}
					if hasEnd && lineT.After(endT) {
						continue
					}
				}
			}

			// 结构化关键词与布尔逻辑匹配
			matched := false
			if len(terms) == 0 {
				matched = true
			} else if query.IsRegex {
				if operator == "AND" {
					allMatched := true
					for _, rm := range regexList {
						if !rm.reg.MatchString(line) {
							allMatched = false
							break
						}
					}
					matched = allMatched
				} else {
					// OR 模式
					for _, rm := range regexList {
						if rm.reg.MatchString(line) {
							matched = true
							break
						}
					}
				}
			} else {
				lineLower := strings.ToLower(line)
				if operator == "AND" {
					allMatched := true
					for _, t := range termsLower {
						if !strings.Contains(lineLower, t) {
							allMatched = false
							break
						}
					}
					matched = allMatched
				} else {
					// OR 模式
					for _, t := range termsLower {
						if strings.Contains(lineLower, t) {
							matched = true
							break
						}
					}
				}
			}

			if matched {
				totalMatches++
				if len(hits) < maxResults {
					hits = append(hits, searchHitItem{
						filePath:   rel,
						lineNumber: lineNo,
						level:      uLevel,
						timestamp:  tsStr,
						content:    line,
						t:          lineT,
						hasTime:    hasLineT,
					})
				}
				// 若已收集满且达防 DoS 阈值 2000，快速释放
				if totalMatches >= 2000 {
					return filepath.SkipAll
				}
			}
		}

		return nil
	})

	_ = walkErr
	costMS := time.Since(startTimeCount).Milliseconds()

	displayQuery := strings.Join(terms, fmt.Sprintf(" %s ", operator))
	if displayQuery == "" {
		displayQuery = query.Keyword
	}

	if totalMatches == 0 {
		return fmt.Sprintf("=== 全包日志检索 ===\n未检索到符合条件的日志 (检索词: %q, 操作符: %s, 级别: %s, 路径过滤: %v)", displayQuery, operator, query.Level, targetPaths), nil, nil
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("=== 全包日志检索 (条件: %s [%s], 命中总数: %d 条, 检索耗时: %dms, 展示前 %d 条) ===\n", displayQuery, operator, totalMatches, costMS, len(hits)))

	evidences := make([]model.CopilotEvidenceItem, 0, len(hits))
	for i, hit := range hits {
		cleanContent := hit.content
		if len([]rune(cleanContent)) > 200 {
			cleanContent = string([]rune(cleanContent)[:200]) + "..."
		}
		sb.WriteString(fmt.Sprintf("[出处: %s#L%d] [%s] %s: %s\n", hit.filePath, hit.lineNumber, hit.level, hit.timestamp, cleanContent))
		evidences = append(evidences, model.CopilotEvidenceItem{
			EvidenceID: fmt.Sprintf("ev_search_%d_%d", time.Now().UnixNano(), i),
			FilePath:   hit.filePath,
			LineStart:  hit.lineNumber,
			LineEnd:    hit.lineNumber,
			RawText:    []string{hit.content},
			Timestamp:  hit.timestamp,
			Confidence: "verified_fact",
		})
		if sb.Len() >= 3500 {
			sb.WriteString("> *[检索结果文本已达到 3500 字符限制，后续条目已自动截断]*\n")
			break
		}
	}

	return strings.TrimSpace(sb.String()), evidences, nil
}

// AnalyzeLogClusters 对指定日志文件进行在线 Drain 模式聚类与统计归纳
// 提取 Top K 核心模式模板、通配变量、占比频次与代表性样本行
func AnalyzeLogClusters(
	ctx context.Context,
	archiveExtractDir, relPath, levelFilter string,
	topK, maxLines int,
) (string, error) {
	if relPath == "" {
		return "", fmt.Errorf("必须指定要聚类分析的目标日志相对路径 file_path")
	}
	if topK <= 0 {
		topK = 5
	} else if topK > 10 {
		topK = 10
	}
	if maxLines <= 0 {
		maxLines = 5000
	} else if maxLines > 10000 {
		maxLines = 10000
	}

	realPath, err := ValidateSafePath(archiveExtractDir, relPath)
	if err != nil {
		return "", err
	}

	f, err := os.Open(realPath)
	if err != nil {
		return "", fmt.Errorf("无法打开日志文件: %w", err)
	}
	defer f.Close()

	clusterCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	miner := indexer.NewDrainMiner(0.55, 4)
	if strings.TrimSpace(levelFilter) != "" && strings.ToUpper(strings.TrimSpace(levelFilter)) != "ALL" {
		allowed := make(map[string]bool)
		for _, part := range strings.Split(levelFilter, ",") {
			p := strings.ToUpper(strings.TrimSpace(part))
			if p != "" {
				allowed[p] = true
			}
		}
		miner.SetAllowedLevels(allowed)
	}

	scanner := bufio.NewScanner(f)
	var scannedLines int64
	var matchedLines int64

	for scanner.Scan() {
		scannedLines++
		if scannedLines%1000 == 0 {
			if err := clusterCtx.Err(); err != nil {
				break
			}
		}
		if scannedLines > int64(maxLines) {
			break
		}

		line := scanner.Text()
		c := miner.AddLogWithLineSpan(line, filepath.Base(relPath), scannedLines, scannedLines)
		if c != nil {
			matchedLines++
		}
	}

	if err := scanner.Err(); err != nil && scannedLines == 0 {
		return "", fmt.Errorf("读取日志流失败: %w", err)
	}

	templates := miner.GetTemplates()
	if len(templates) == 0 {
		return fmt.Sprintf("=== 聚类模式分析: %s ===\n在扫描的 %d 行日志中未提取到有效模式 (可能未匹配指定级别过滤: %s)",
			filepath.Base(relPath), scannedLines, levelFilter), nil
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("=== 聚类模式分析: %s (扫描 %d 行, 匹配 %d 行, 提取 %d 个模板模式, 展示 Top %d) ===\n",
		filepath.Base(relPath), scannedLines, matchedLines, len(templates), minInt(topK, len(templates))))

	denom := matchedLines
	if denom == 0 {
		denom = scannedLines
	}

	displayCount := minInt(topK, len(templates))
	for i := 0; i < displayCount; i++ {
		t := templates[i]
		ratio := 0.0
		if denom > 0 {
			ratio = float64(t.Count) * 100.0 / float64(denom)
		}
		sample := t.Sample
		if len([]rune(sample)) > 150 {
			sample = string([]rune(sample)[:150]) + "..."
		}
		sb.WriteString(fmt.Sprintf("#%d [占比: %.1f%% | 频次: %d 次] [%s]\n", i+1, ratio, t.Count, t.Level))
		sb.WriteString(fmt.Sprintf("   模式模板: %s\n", t.Pattern))
		if t.FirstSeen != "" || t.LastSeen != "" {
			sb.WriteString(fmt.Sprintf("   时间跨度: %s ~ %s\n", t.FirstSeen, t.LastSeen))
		}
		sb.WriteString(fmt.Sprintf("   代表样本 [L%d]: %s\n\n", t.SampleLine, sample))
	}

	return strings.TrimSpace(sb.String()), nil
}

// GetLogTimeSeries 统计指定日志在各时间分桶内的频次与异常级别分布 (突变高峰检测)
func GetLogTimeSeries(
	ctx context.Context,
	archiveExtractDir, relPath, levelFilter, startTime, endTime string,
	bucketCount int,
) (string, error) {
	if relPath == "" {
		return "", fmt.Errorf("必须指定要统计时序的目标日志相对路径 file_path")
	}
	if bucketCount <= 0 {
		bucketCount = 10
	} else if bucketCount > 20 {
		bucketCount = 20
	}

	realPath, err := ValidateSafePath(archiveExtractDir, relPath)
	if err != nil {
		return "", err
	}

	f, err := os.Open(realPath)
	if err != nil {
		return "", fmt.Errorf("无法打开日志文件: %w", err)
	}
	defer f.Close()

	tsCtx, cancel := context.WithTimeout(ctx, 2500*time.Millisecond)
	defer cancel()

	allowedLevels := make(map[string]bool)
	if strings.TrimSpace(levelFilter) != "" && strings.ToUpper(strings.TrimSpace(levelFilter)) != "ALL" {
		for _, part := range strings.Split(levelFilter, ",") {
			p := strings.ToUpper(strings.TrimSpace(part))
			if p != "" {
				allowedLevels[p] = true
			}
		}
	}

	type timeEntry struct {
		t     time.Time
		level string
	}
	var entries []timeEntry

	scanner := bufio.NewScanner(f)
	lineCount := 0

	for scanner.Scan() {
		lineCount++
		if lineCount%1000 == 0 {
			if err := tsCtx.Err(); err != nil {
				break
			}
		}
		if lineCount > 20000 {
			// 硬上限防 DoS
			break
		}

		line := scanner.Text()
		_, level, tsStr := indexer.PreprocessLog(line)
		if tsStr == "" {
			continue
		}
		uLevel := strings.ToUpper(level)
		if len(allowedLevels) > 0 && !allowedLevels[uLevel] {
			continue
		}

		if t, ok := parseLogTimeToTime(tsStr); ok {
			entries = append(entries, timeEntry{t: t, level: uLevel})
		}
	}

	if len(entries) == 0 {
		return fmt.Sprintf("=== 日志时序波动统计: %s ===\n未在指定日志中解析到符合条件的时间戳日志行 (已扫描 %d 行)",
			filepath.Base(relPath), lineCount), nil
	}

	minT := entries[0].t
	maxT := entries[0].t
	for _, e := range entries {
		if e.t.Before(minT) {
			minT = e.t
		}
		if e.t.After(maxT) {
			maxT = e.t
		}
	}

	duration := maxT.Sub(minT)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("=== 日志时序波动分布: %s ===\n", filepath.Base(relPath)))
	sb.WriteString(fmt.Sprintf("时序区间: %s ~ %s | 扫描日志: %d 行 | 有效时间序列条目: %d\n\n",
		minT.Format("2006-01-02 15:04:05"), maxT.Format("2006-01-02 15:04:05"), lineCount, len(entries)))

	if duration <= time.Second {
		sb.WriteString(fmt.Sprintf("- %s: %d 条 [均为同 1 秒内事件]\n", minT.Format("15:04:05"), len(entries)))
		return strings.TrimSpace(sb.String()), nil
	}

	step := duration / time.Duration(bucketCount)
	if step < time.Second {
		step = time.Second
	}

	buckets := make([]model.TimeHistogramBucket, bucketCount)
	for i := 0; i < bucketCount; i++ {
		bt := minT.Add(time.Duration(i) * step)
		buckets[i] = model.TimeHistogramBucket{
			Timestamp: bt.Format("15:04:05"),
		}
	}

	for _, e := range entries {
		idx := int(e.t.Sub(minT) / step)
		if idx < 0 {
			idx = 0
		} else if idx >= bucketCount {
			idx = bucketCount - 1
		}
		buckets[idx].TotalCount++
		switch e.level {
		case "FATAL", "CRITICAL":
			buckets[idx].FatalCount++
		case "ERROR", "ERR":
			buckets[idx].ErrorCount++
		case "WARN", "WARNING", "WRN":
			buckets[idx].WarnCount++
		default:
			buckets[idx].InfoCount++
		}
	}

	avgCount := float64(len(entries)) / float64(bucketCount)
	for _, b := range buckets {
		spikeMarker := ""
		if float64(b.TotalCount) > avgCount*2.0 && b.TotalCount > 10 {
			spikeMarker = " ⚠️ [突增高峰]"
		} else if b.ErrorCount+b.FatalCount > 0 && float64(b.ErrorCount+b.FatalCount) > float64(b.TotalCount)*0.3 {
			spikeMarker = " 🚨 [异常高发]"
		}

		sb.WriteString(fmt.Sprintf("- %s: %5d 条 (ERROR: %3d, WARN: %3d, INFO: %5d)%s\n",
			b.Timestamp, b.TotalCount, b.ErrorCount+b.FatalCount, b.WarnCount, b.InfoCount, spikeMarker))
	}

	return strings.TrimSpace(sb.String()), nil
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}

// RenderSREToolsPrompt 构建注入给大模型的 SRE 工具箱说明
func RenderSREToolsPrompt(enabled bool) string {
	if !enabled {
		return "### 【工具探针状态】\n当前探针调用已达到最大轮次上限或已关闭，请直接综合已知证据输出最终诊断结论与操作指导，请勿再次调用 Action。\n\n"
	}

	var sb strings.Builder
	sb.WriteString("### 【按需只读 SRE 探针与全局排障工具箱 (ReAct Tools)】\n")
	sb.WriteString("如需进一步查证日志上下文、全包日志搜索、聚类模板分布或设备状态，你可在回答中按 ReAct 协议调用以下工具：\n\n")

	sb.WriteString("1. `read_log_window`：查看目标日志指定行号范围的上下文窗口 (单次最多 80 行)\n")
	sb.WriteString("   参数：`{\"file_path\": \"相对路径\", \"start_line\": 100, \"end_line\": 140}`\n\n")

	sb.WriteString("2. `search_log_pattern`：在指定日志中检索关键字或正则表达式 (自动限速限流)\n")
	sb.WriteString("   参数：`{\"file_path\": \"相对路径\", \"pattern\": \"heartbeat|timeout\", \"max_matches\": 10}`\n\n")

	sb.WriteString("3. `inspect_device_metric`：查询特定磁盘或 OSD 节点的指标突变与异常事件\n")
	sb.WriteString("   参数：`{\"device_name\": \"osd.0\" 或 \"/dev/sdb\"}`\n\n")

	sb.WriteString("4. `search_archive_logs`：全包/跨节点日志全局检索 (支持关键字/正则、级别、时间范围与路径过滤，带时序直方图分布)\n")
	sb.WriteString("   参数：`{\"keyword\": \"connection refused\", \"level\": \"ERROR\", \"file_path\": \"osd\", \"is_regex\": false, \"max_results\": 10}`\n\n")

	sb.WriteString("5. `analyze_log_clusters`：对指定日志进行在线 Drain 模式聚类，提取模式模板、通配变量与频次占比\n")
	sb.WriteString("   参数：`{\"file_path\": \"相对路径\", \"level\": \"ERROR\", \"top_k\": 5}`\n\n")

	sb.WriteString("6. `get_log_timeseries`：统计指定日志的时间分桶频次直方图 (用于快速定位突发激增峰值与异常集中拐点)\n")
	sb.WriteString("   参数：`{\"file_path\": \"相对路径\", \"buckets\": 10}`\n\n")

	sb.WriteString("#### 交互协议规范：\n")
	sb.WriteString("Thought: 思考是否需要查证底层日志、检索全包、聚类或设备指标\n")
	sb.WriteString("Action: 工具名 (read_log_window, search_log_pattern, inspect_device_metric, search_archive_logs, analyze_log_clusters, get_log_timeseries)\n")
	sb.WriteString("Action Input: JSON 格式参数\n")
	sb.WriteString("Observation: [系统将回传客观排查事实]\n")
	sb.WriteString("... (最多连续调用 3 次)\n")
	sb.WriteString("Thought: 证据已充分\n")
	sb.WriteString("Final Answer: [输出最终完整的诊断结论与排查命令]\n\n")

	return sb.String()
}

// ExecuteSRETool 执行指定工具并返回 Observation 结果
func ExecuteSRETool(
	ctx context.Context,
	archiveExtractDir string,
	report *model.DiagnosisReport,
	action string,
	actionInput string,
) string {
	cleanAction := strings.ToLower(strings.TrimSpace(action))

	switch cleanAction {
	case "read_log_window":
		var p struct {
			FilePath  string `json:"file_path"`
			StartLine int    `json:"start_line"`
			EndLine   int    `json:"end_line"`
		}
		if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
			return fmt.Sprintf("[Observation Error: 参数 JSON 解析失败: %v]", err)
		}
		res, err := ReadLogWindow(archiveExtractDir, p.FilePath, p.StartLine, p.EndLine)
		if err != nil {
			return fmt.Sprintf("[Observation Error: %v]", err)
		}
		return res

	case "search_log_pattern":
		var p struct {
			FilePath   string `json:"file_path"`
			Pattern    string `json:"pattern"`
			MaxMatches int    `json:"max_matches"`
		}
		if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
			return fmt.Sprintf("[Observation Error: 参数 JSON 解析失败: %v]", err)
		}
		res, err := SearchLogPattern(ctx, archiveExtractDir, p.FilePath, p.Pattern, p.MaxMatches)
		if err != nil {
			return fmt.Sprintf("[Observation Error: %v]", err)
		}
		return res

	case "inspect_device_metric":
		var p struct {
			DeviceName string `json:"device_name"`
		}
		if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
			return fmt.Sprintf("[Observation Error: 参数 JSON 解析失败: %v]", err)
		}
		res, err := InspectDeviceMetric(report, p.DeviceName)
		if err != nil {
			return fmt.Sprintf("[Observation Error: %v]", err)
		}
		return res

	case "search_archive_logs":
		var p struct {
			Keyword    string `json:"keyword"`
			Level      string `json:"level"`
			FilePath   string `json:"file_path"`
			StartTime  string `json:"start_time"`
			EndTime    string `json:"end_time"`
			IsRegex    bool   `json:"is_regex"`
			MaxResults int    `json:"max_results"`
		}
		if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
			return fmt.Sprintf("[Observation Error: 参数 JSON 解析失败: %v]", err)
		}
		res, err := SearchArchiveLogs(ctx, archiveExtractDir, p.Keyword, p.Level, p.FilePath, p.StartTime, p.EndTime, p.IsRegex, p.MaxResults)
		if err != nil {
			return fmt.Sprintf("[Observation Error: %v]", err)
		}
		return res

	case "analyze_log_clusters":
		var p struct {
			FilePath string `json:"file_path"`
			Level    string `json:"level"`
			TopK     int    `json:"top_k"`
			MaxLines int    `json:"max_lines"`
		}
		if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
			return fmt.Sprintf("[Observation Error: 参数 JSON 解析失败: %v]", err)
		}
		res, err := AnalyzeLogClusters(ctx, archiveExtractDir, p.FilePath, p.Level, p.TopK, p.MaxLines)
		if err != nil {
			return fmt.Sprintf("[Observation Error: %v]", err)
		}
		return res

	case "get_log_timeseries":
		var p struct {
			FilePath  string `json:"file_path"`
			Level     string `json:"level"`
			StartTime string `json:"start_time"`
			EndTime   string `json:"end_time"`
			Buckets   int    `json:"buckets"`
		}
		if err := json.Unmarshal([]byte(actionInput), &p); err != nil {
			return fmt.Sprintf("[Observation Error: 参数 JSON 解析失败: %v]", err)
		}
		res, err := GetLogTimeSeries(ctx, archiveExtractDir, p.FilePath, p.Level, p.StartTime, p.EndTime, p.Buckets)
		if err != nil {
			return fmt.Sprintf("[Observation Error: %v]", err)
		}
		return res

	default:
		return fmt.Sprintf("[Observation Error: 未知工具 '%s']", action)
	}
}
