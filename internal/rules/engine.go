package rules

import (
	"bufio"
	"bytes"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
)

// CategoryExecutionPlan 某一分类（及其与 Generic 合并后）的专属执行计划
type CategoryExecutionPlan struct {
	Category      string
	CompiledRules []*compiledRule
	AC            *ACAutomaton
	FallbackRules []*compiledRule
	NoiseIndex    *ai.NoiseIndex
}

// Engine 故障规则诊断引擎 (内部按组件分类组织，支持单包隔离与低正则开销匹配)
type Engine struct {
	mu            sync.RWMutex
	allRules      []*model.Rule
	noiseRules    []model.AINoiseRule
	categoryPlans map[string]*CategoryExecutionPlan

	// 全局兼容字段 (Generic 执行计划)
	compiledRules []*compiledRule
	globalAC      *ACAutomaton
	fallbackRules []*compiledRule
	noiseIndex    *ai.NoiseIndex
}

type compiledRule struct {
	rule            *model.Rule
	regex           *regexp.Regexp
	patternLower    string
	patternLowerB   []byte
	orKeywords      []string
	orKeywordsBytes [][]byte
}

var scanBufPool = sync.Pool{
	New: func() interface{} {
		buf := make([]byte, 256*1024)
		return &buf
	},
}

// MatchRuleCategory 判断规则适用组件（支持逗号/分号多选与 ALL）是否匹配当前归档分类
// 1. 若 targetCat 为 ALL 或 *，匹配所有规则
// 2. 规则包含任一 ALL/* 分类，匹配所有归档
// 3. 规则包含任一 Generic 分类，在所有归档中均匹配生效
// 4. 规则包含任一等于 targetCat 的分类，在该归档中匹配生效
func MatchRuleCategory(storageTypes, targetCat string) bool {
	if strings.EqualFold(targetCat, "ALL") || targetCat == "*" {
		return true
	}
	storageTypes = strings.TrimSpace(storageTypes)
	if storageTypes == "" {
		return true // 默认 Generic 规则适用于所有归档
	}
	for _, part := range strings.FieldsFunc(storageTypes, func(r rune) bool {
		return r == ',' || r == ';' || r == '|' || r == '/'
	}) {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		if strings.EqualFold(p, "ALL") || p == "*" || strings.EqualFold(p, "Generic") || strings.EqualFold(p, targetCat) {
			return true
		}
	}
	return false
}

// MatchNoiseCategory 判断误报过滤规则适用组件（支持逗号/分号多选与 ALL）是否适用于当前归档分类
// 1. 若 targetCat 为 ALL 或 *，匹配所有误报规则
// 2. 误报适用的任一分类为 ALL/*，对所有归档生效
// 3. 误报适用的任一分类为 Generic，对所有归档生效
// 4. 误报适用的任一分类等于 targetCat，对 targetCat 归档生效
func MatchNoiseCategory(storageTypes, targetCat string) bool {
	if strings.EqualFold(targetCat, "ALL") || targetCat == "*" {
		return true
	}
	storageTypes = strings.TrimSpace(storageTypes)
	if storageTypes == "" {
		return true // 默认 ALL 全局生效
	}
	for _, part := range strings.FieldsFunc(storageTypes, func(r rune) bool {
		return r == ',' || r == ';' || r == '|' || r == '/'
	}) {
		p := strings.TrimSpace(part)
		if p == "" {
			continue
		}
		if strings.EqualFold(p, "ALL") || p == "*" || strings.EqualFold(p, "Generic") || strings.EqualFold(p, targetCat) {
			return true
		}
	}
	return false
}

// buildCategoryPlan 根据指定分类构建专属执行计划（仅包含该分类 + Generic 规则，以及该分类 + ALL/Generic 误报规则）
func buildCategoryPlan(category string, allRules []*model.Rule, noiseRules []model.AINoiseRule) *CategoryExecutionPlan {
	targetCat := strings.TrimSpace(category)
	if targetCat == "" {
		targetCat = "Generic"
	}

	var compiled []*compiledRule
	var acKeywords [][]byte
	var acRuleIndices []int
	var fallbackRules []*compiledRule

	for _, r := range allRules {
		if !r.Enabled {
			continue
		}

		// 核心优化 1：支持多产品类型。某个压缩包只匹配包含同类型或 Generic 的规则 (ALL/* 代表匹配全部)
		if !MatchRuleCategory(r.StorageType, targetCat) {
			continue
		}

		if r.Layer <= 0 || r.Role == "" {
			inferredLayer, inferredRole := model.InferRuleLayerAndRole(r.Name, r.Pattern, r.StorageType, r.Description)
			if r.Layer <= 0 {
				r.Layer = inferredLayer
			}
			if r.Role == "" {
				r.Role = inferredRole
			}
		}

		cr := &compiledRule{
			rule:         r,
			patternLower: strings.ToLower(r.Pattern),
		}
		if r.IsRegex {
			if reg, err := regexp.Compile(r.Pattern); err == nil {
				cr.regex = reg
			} else {
				// 降级为字面匹配
				cr.regex = regexp.MustCompile(regexp.QuoteMeta(r.Pattern))
			}
			cr.orKeywords = extractCandidateKeywords(r.Pattern)
		} else {
			cr.orKeywords = []string{strings.ToLower(r.Pattern)}
		}
		cr.patternLowerB = []byte(cr.patternLower)
		for _, kw := range cr.orKeywords {
			cr.orKeywordsBytes = append(cr.orKeywordsBytes, []byte(strings.ToLower(kw)))
		}

		rIdx := len(compiled)
		compiled = append(compiled, cr)

		if len(cr.orKeywordsBytes) > 0 {
			for _, kw := range cr.orKeywordsBytes {
				acKeywords = append(acKeywords, kw)
				acRuleIndices = append(acRuleIndices, rIdx)
			}
		} else {
			fallbackRules = append(fallbackRules, cr)
		}
	}

	var ac *ACAutomaton
	if len(acKeywords) > 0 {
		ac = NewACAutomaton(acKeywords, acRuleIndices)
	}

	// 核心优化 3：过滤日志库规则也支持多产品类型，单包只匹配同类型 + ALL/Generic
	var matchedNoise []model.AINoiseRule
	for _, nr := range noiseRules {
		if !nr.Enabled || strings.TrimSpace(nr.Pattern) == "" {
			continue
		}
		if MatchNoiseCategory(nr.StorageType, targetCat) {
			matchedNoise = append(matchedNoise, nr)
		}
	}

	var noiseIdx *ai.NoiseIndex
	if len(matchedNoise) > 0 {
		noiseIdx = ai.NewNoiseIndex(matchedNoise)
	}

	return &CategoryExecutionPlan{
		Category:      targetCat,
		CompiledRules: compiled,
		AC:            ac,
		FallbackRules: fallbackRules,
		NoiseIndex:    noiseIdx,
	}
}

// GetCategoryPlan 获取或动态生成特定组件分类的高性能诊断执行计划
func (e *Engine) GetCategoryPlan(category string) *CategoryExecutionPlan {
	targetCat := strings.TrimSpace(category)
	if targetCat == "" {
		targetCat = "Generic"
	}

	e.mu.RLock()
	if plan, ok := e.categoryPlans[targetCat]; ok {
		e.mu.RUnlock()
		return plan
	}
	e.mu.RUnlock()

	e.mu.Lock()
	defer e.mu.Unlock()
	if plan, ok := e.categoryPlans[targetCat]; ok {
		return plan
	}
	plan := buildCategoryPlan(targetCat, e.allRules, e.noiseRules)
	e.categoryPlans[targetCat] = plan
	return plan
}

// NewEngine 构造诊断引擎并按组件分类进行分组预编译构建
func NewEngine(rules []*model.Rule) *Engine {
	e := &Engine{
		allRules:      rules,
		categoryPlans: make(map[string]*CategoryExecutionPlan),
	}
	genericPlan := e.GetCategoryPlan("Generic")
	e.compiledRules = genericPlan.CompiledRules
	e.globalAC = genericPlan.AC
	e.fallbackRules = genericPlan.FallbackRules
	return e
}

// SetNoiseRules 为诊断引擎配置误报与假告警过滤规则库并使各分类计划实时生效
func (e *Engine) SetNoiseRules(noiseRules []model.AINoiseRule) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.noiseRules = noiseRules
	e.categoryPlans = make(map[string]*CategoryExecutionPlan)
	genericPlan := buildCategoryPlan("Generic", e.allRules, e.noiseRules)
	e.categoryPlans["Generic"] = genericPlan
	e.compiledRules = genericPlan.CompiledRules
	e.globalAC = genericPlan.AC
	e.fallbackRules = genericPlan.FallbackRules
	e.noiseIndex = genericPlan.NoiseIndex
}

// NewEngineWithNoise 构造附带误报过滤白名单的诊断引擎
func NewEngineWithNoise(rules []*model.Rule, noiseRules []model.AINoiseRule) *Engine {
	eng := NewEngine(rules)
	eng.SetNoiseRules(noiseRules)
	return eng
}

type fileTask struct {
	relPath  string
	fullPath string
}

// DiagnoseDirectory 遍历指定目录并高并发诊断所有日志文件，支持按组件分类隔离执行计划
func (e *Engine) DiagnoseDirectory(archiveID, userID, archiveName, rootDir string, categoryOpt ...string) (*model.DiagnosisReport, error) {
	category := "Generic"
	if len(categoryOpt) > 0 && strings.TrimSpace(categoryOpt[0]) != "" {
		category = strings.TrimSpace(categoryOpt[0])
	}
	plan := e.GetCategoryPlan(category)

	report := &model.DiagnosisReport{
		ArchiveID:       archiveID,
		UserID:          userID,
		ArchiveName:     archiveName,
		Category:        plan.Category,
		Status:          "running",
		SeveritySummary: make(map[string]int),
		StorageSummary:  make(map[string]int),
		Events:          make([]model.DiagnosisEvent, 0),
		AnalyzedAt:      time.Now(),
	}

	// 限制最多记录 2000 条事件以避免极端大日志爆内存，同时保证多规则不被单一规则刷屏挤占
	maxEvents := 2000

	// 依据 CPU 核数启动 Worker Pool 并行流式分析
	workerCount := runtime.NumCPU()
	if workerCount > 16 {
		workerCount = 16
	}
	if workerCount < 1 {
		workerCount = 1
	}

	// 采用容量为 256 的有界通道实现流式生产-消费，消除大规模日志文件一次性装载带来的内存毛刺
	taskChan := make(chan fileTask, 256)
	var (
		mu          sync.Mutex
		allEvents   []model.DiagnosisEvent
		totalEvents int64
		wg          sync.WaitGroup
		arcMinTime  time.Time
		arcMaxTime  time.Time
	)

	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for task := range taskChan {
				// 如果已达到上限，快速跳过后续任务
				currentCount := atomic.LoadInt64(&totalEvents)
				if currentCount >= int64(maxEvents) {
					continue
				}

				remain := maxEvents - int(currentCount)
				if remain <= 0 {
					continue
				}

				events, fMin, fMax, err := e.diagnoseFileWithPlan(archiveID, task.relPath, task.fullPath, remain, plan)
				if err != nil {
					log.Printf("[Diagnose] 文件 %s 诊断扫描异常/中断 (如单行过长或I/O错误): %v", task.relPath, err)
				}
				if len(events) > 0 || !fMin.IsZero() || !fMax.IsZero() {
					mu.Lock()
					if !fMin.IsZero() {
						if arcMinTime.IsZero() || fMin.Before(arcMinTime) {
							arcMinTime = fMin
						}
					}
					if !fMax.IsZero() {
						if arcMaxTime.IsZero() || fMax.After(arcMaxTime) {
							arcMaxTime = fMax
						}
					}
					if len(events) > 0 {
						if len(allEvents) < maxEvents {
							avail := maxEvents - len(allEvents)
							if len(events) > avail {
								events = events[:avail]
							}
							allEvents = append(allEvents, events...)
							atomic.StoreInt64(&totalEvents, int64(len(allEvents)))
						}
					}
					mu.Unlock()
				}
			}
		}()
	}

	// 生产者边遍历目录边投递任务到有界 channel，支持达到事件上限后提前终止 WalkDir
	var totalTasks atomic.Int64
	walkErr := filepath.WalkDir(rootDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		if !isLogFile(d.Name()) {
			return nil
		}
		if atomic.LoadInt64(&totalEvents) >= int64(maxEvents) {
			return filepath.SkipAll // 提前终止目录遍历
		}
		relPath, _ := filepath.Rel(rootDir, path)
		totalTasks.Add(1)
		taskChan <- fileTask{
			relPath:  relPath,
			fullPath: path,
		}
		return nil
	})
	close(taskChan)
	wg.Wait()

	if walkErr != nil {
		report.Status = "failed"
		return report, walkErr
	}

	if totalTasks.Load() == 0 {
		report.Status = "completed"
		report.SummaryText = "归档包中未包含可供分析的文本日志文件。"
		report.HealthScore = 100
		return report, nil
	}
	report.Events = allEvents
	report.TotalEvents = len(report.Events)
	report.Status = "completed"

	// 汇总统计与计算健康分
	score := 100
	for _, ev := range report.Events {
		report.SeveritySummary[ev.Severity]++
		report.StorageSummary[ev.StorageType]++
		switch ev.Severity {
		case model.SeverityFatal:
			score -= 25
		case model.SeverityCritical:
			score -= 10
		case model.SeverityWarning:
			score -= 3
		}
	}
	if score < 0 {
		score = 0
	}
	report.HealthScore = score

	// 自动识别同一压缩包内部日志故障模式突变 (涌现与频次激增)，使用当前分类隔离的白名单
	mutations := detectPatternMutations(allEvents, arcMinTime, arcMaxTime, plan.NoiseIndex)
	report.PatternMutations = mutations

	var mutDesc string
	if len(mutations) > 0 {
		mutDesc = fmt.Sprintf("；同时自动检出 %d 处同包内故障模式突发跃变（含突发涌现与频次阶跃），请重点关注！", len(mutations))
	}

	if report.TotalEvents == 0 && len(mutations) == 0 {
		report.SummaryText = "本次未命中预设高危故障规则或异常突变模式；该结果受规则覆盖与扫描范围限制，不代表没有 ERROR/WARN，也不能据此证明系统健康。"
	} else {
		report.SummaryText = fmt.Sprintf("本次共检出 %d 处系统异常事件 (致命: %d, 严重: %d, 警告: %d)%s。系统健康评估分为 %d 分，请及时查看下方详细排查与自愈建议！",
			report.TotalEvents,
			report.SeveritySummary[model.SeverityFatal],
			report.SeveritySummary[model.SeverityCritical],
			report.SeveritySummary[model.SeverityWarning],
			mutDesc,
			report.HealthScore,
		)
	}

	// 核心优化：执行四级拓扑与时序仲裁收敛流水线，评选 1~2 项核心根因，智能抑制次生上层报错
	var rulesForArbitration []*model.Rule
	if plan != nil {
		for _, cr := range plan.CompiledRules {
			if cr != nil && cr.rule != nil {
				rulesForArbitration = append(rulesForArbitration, cr.rule)
			}
		}
	}
	ArbitrateReportEvents(report, rulesForArbitration)

	return report, nil
}

// DiagnoseFile 诊断单个文件 (兼容默认 Generic 分类)
func (e *Engine) DiagnoseFile(archiveID, relPath, filePath string, limit int) ([]model.DiagnosisEvent, time.Time, time.Time, error) {
	return e.diagnoseFileWithPlan(archiveID, relPath, filePath, limit, e.GetCategoryPlan("Generic"))
}

// DiagnoseFileWithCategory 指定组件分类诊断单个文件
func (e *Engine) DiagnoseFileWithCategory(archiveID, relPath, filePath string, limit int, category string) ([]model.DiagnosisEvent, time.Time, time.Time, error) {
	return e.diagnoseFileWithPlan(archiveID, relPath, filePath, limit, e.GetCategoryPlan(category))
}

// diagnoseFileWithPlan 基于特定分类的执行计划极速诊断单个日志文件
func (e *Engine) diagnoseFileWithPlan(archiveID, relPath, filePath string, limit int, plan *CategoryExecutionPlan) ([]model.DiagnosisEvent, time.Time, time.Time, error) {
	if plan == nil || len(plan.CompiledRules) == 0 {
		return nil, time.Time{}, time.Time{}, nil
	}

	// 1. 快速位图标记适用于当前相对路径/文件名的规则列表
	activeMask := make([]bool, len(plan.CompiledRules))
	hasAnyActive := false
	var fileFallbackRules []*compiledRule

	for rIdx, cr := range plan.CompiledRules {
		if MatchFilePath(cr.rule.FilePathPattern, relPath) {
			activeMask[rIdx] = true
			hasAnyActive = true
			if len(cr.orKeywordsBytes) == 0 {
				fileFallbackRules = append(fileFallbackRules, cr)
			}
		}
	}
	if !hasAnyActive {
		return nil, time.Time{}, time.Time{}, nil // 当前文件不符合任何已启用规则的作用文件范围，跳过扫描
	}

	file, err := os.Open(filePath)
	if err != nil {
		return nil, time.Time{}, time.Time{}, err
	}
	defer file.Close()

	var events []model.DiagnosisEvent
	var fileMin, fileMax time.Time
	scanner := bufio.NewScanner(file)

	// 从缓冲池复用 256KB 初始切片，规避高频堆内存申请
	bufPtr := scanBufPool.Get().(*[]byte)
	defer scanBufPool.Put(bufPtr)
	scanner.Buffer(*bufPtr, 10*1024*1024)

	var lineNum int64 = 0
	lineLowerBuf := make([]byte, 0, 1024)
	hitGen := make([]uint32, len(plan.CompiledRules))
	var curGen uint32 = 0
	matchedIndicesBuf := make([]int, 0, 32)
	candidateBuf := make([]*compiledRule, 0, 32)
	ruleHitPerFile := make(map[string]int)

	var lastTrimmedLine []byte

	for scanner.Scan() {
		lineNum++
		raw := scanner.Bytes()
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			continue
		}

		// 记录文件末行，供循环退出后更新 fileMax 采样使用
		lastTrimmedLine = append(lastTrimmedLine[:0], trimmed...)

		// 优化1：仅在前 50 行内探测首时间，日志文件首部通常在前几十行即可提取起始时间
		if fileMin.IsZero() && lineNum <= 50 {
			lineStr := string(trimmed)
			if ts := extractTimestamp(lineStr); ts != "" {
				if t, ok := parseLogTimeToTime(ts); ok {
					fileMin = t
					if fileMax.IsZero() || t.After(fileMax) {
						fileMax = t
					}
				}
			}
		}

		lineLowerBuf = toLowerBytes(trimmed, lineLowerBuf)

		// 零逃逸复用：清空候选规则切片无需重新 make
		candidateBuf = candidateBuf[:0]

		if plan.AC != nil {
			curGen++
			if curGen == 0 {
				// 42 亿行溢出保护，罕见重置
				for i := range hitGen {
					hitGen[i] = 0
				}
				curGen = 1
			}
			matchedIndices := plan.AC.MatchOneLineWithGen(lineLowerBuf, hitGen, curGen, matchedIndicesBuf)
			matchedIndicesBuf = matchedIndices
			for _, idx := range matchedIndices {
				if activeMask[idx] {
					candidateBuf = append(candidateBuf, plan.CompiledRules[idx])
				}
			}
		}

		if len(fileFallbackRules) > 0 {
			candidateBuf = append(candidateBuf, fileFallbackRules...)
		}

		if len(candidateBuf) == 0 {
			continue
		}

		var lineStr string // 按需延迟转换为 string
		var lineTimeChecked bool
		var lineTs string

		for _, cr := range candidateBuf {
			matched := false
			if cr.regex != nil {
				matched = cr.regex.Match(trimmed)
			} else {
				matched = bytes.Contains(lineLowerBuf, cr.patternLowerB)
			}

			if matched {
				if ruleHitPerFile[cr.rule.ID] >= 50 {
					// 单个文件内同一规则采样 50 条已足够定位首末事件，避免单规则刷屏耗尽全包配额
					continue
				}

				if lineStr == "" {
					lineStr = string(trimmed)
				}

				// 误报过滤：若命中该分类对应的误报过滤白名单，自动抑制告警
				if plan.NoiseIndex != nil {
					if hit, _ := plan.NoiseIndex.Match(relPath, lineStr); hit {
						continue
					}
				}

				ruleHitPerFile[cr.rule.ID]++

				if !lineTimeChecked {
					lineTs = extractTimestamp(lineStr)
					lineTimeChecked = true
					if lineTs != "" {
						if t, ok := parseLogTimeToTime(lineTs); ok {
							if fileMin.IsZero() || t.Before(fileMin) {
								fileMin = t
							}
							if fileMax.IsZero() || t.After(fileMax) {
								fileMax = t
							}
						}
					}
				}

				desc := cr.rule.Description
				if cr.regex != nil {
					desc = RenderRuleDescription(cr.rule.Description, trimmed, cr.regex, cr.rule.ValueMapping)
				}

				events = append(events, model.DiagnosisEvent{
					ID:             fmt.Sprintf("evt_%s_%d_%s", archiveID, lineNum, cr.rule.ID),
					ArchiveID:      archiveID,
					RuleID:         cr.rule.ID,
					RuleName:       cr.rule.Name,
					Severity:       cr.rule.Severity,
					StorageType:    cr.rule.StorageType,
					FilePath:       relPath,
					LineNumber:     lineNum,
					MatchedContent: truncateString(lineStr, 500),
					Description:    desc,
					Suggestion:     cr.rule.Suggestion,
					Timestamp:      lineTs,
					Layer:          cr.rule.Layer,
					Role:           cr.rule.Role,
				})
				if len(events) >= limit {
					return events, fileMin, fileMax, nil
				}
			}
		}
	}

	// 扫描结束：若末尾行存在，尝试提取最后一行的时间戳更新 fileMax
	if len(lastTrimmedLine) > 0 {
		if ts := extractTimestamp(string(lastTrimmedLine)); ts != "" {
			if t, ok := parseLogTimeToTime(ts); ok {
				if fileMax.IsZero() || t.After(fileMax) {
					fileMax = t
				}
				if fileMin.IsZero() || t.Before(fileMin) {
					fileMin = t
				}
			}
		}
	}

	return events, fileMin, fileMax, scanner.Err()
}

func isLogFile(name string) bool {
	if model.IsInternalIndexFile(name) || model.IsChatContextMedia(name) {
		return false
	}
	ext := strings.ToLower(filepath.Ext(name))
	switch ext {
	case ".log", ".txt", ".out", ".err", ".trace", ".json", ".csv", "":
		return true
	default:
		// 很多无后缀或者带有日期如 .log.2026-09-08
		return strings.Contains(name, "log") || strings.Contains(name, "trace")
	}
}

func truncateString(s string, maxLen int) string {
	if len(s) <= maxLen {
		return s
	}
	return s[:maxLen] + "..."
}

func toLowerBytes(src, buf []byte) []byte {
	if cap(buf) < len(src) {
		buf = make([]byte, len(src))
	} else {
		buf = buf[:len(src)]
	}
	for i := 0; i < len(src); i++ {
		c := src[i]
		if c >= 'A' && c <= 'Z' {
			buf[i] = c + 32
		} else {
			buf[i] = c
		}
	}
	return buf
}

var timeRegs = []*regexp.Regexp{
	regexp.MustCompile(`\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}:\d{2}(\.\d+)?`),
	regexp.MustCompile(`\w{3}\s+\d{1,2}\s+\d{2}:\d{2}:\d{2}`),
}

func isDigit(b byte) bool {
	return b >= '0' && b <= '9'
}

func extractTimestamp(line string) string {
	// Fast Path: 常见 ISO 8601 或 YYYY-MM-DD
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
	for _, reg := range timeRegs {
		if match := reg.FindString(line); match != "" {
			return match
		}
	}
	return ""
}

// MatchFilePath 检查目标相对路径或文件名是否符合规则定义的路径匹配模式
// pattern 为空时匹配所有文件
// 支持：
// 1. 单纯文件名匹配：如 "dmesg.log", "ceph-osd.0.log"
// 2. 通配符文件名匹配：如 "*.log", "ceph-osd.*", "hadoop-*"
// 3. 相对全路径精确匹配：如 "sys/dmesg.log", "ceph/ceph-osd.0.log"
// 4. 路径级通配符：如 "ceph/*.log", "sys/*", "*/dmesg.log"
// 5. 多模式支持：逗号或分号分隔多个候选，如 "dmesg.log, syslog, kern.log"
func MatchFilePath(pattern string, relPath string) bool {
	pattern = strings.TrimSpace(pattern)
	if pattern == "" {
		return true
	}

	normRel := strings.ToLower(filepath.ToSlash(relPath))
	baseName := strings.ToLower(filepath.Base(relPath))

	var subPatterns []string
	if strings.ContainsAny(pattern, ",;") {
		for _, p := range strings.FieldsFunc(pattern, func(r rune) bool { return r == ',' || r == ';' }) {
			p = strings.TrimSpace(p)
			if p != "" {
				subPatterns = append(subPatterns, p)
			}
		}
	} else {
		subPatterns = []string{pattern}
	}

	for _, p := range subPatterns {
		p = strings.ToLower(filepath.ToSlash(strings.TrimSpace(p)))
		p = strings.TrimPrefix(p, "./")
		p = strings.TrimPrefix(p, "/")

		// 1. 若不包含路径分隔符 '/'，作为纯文件名匹配
		if !strings.Contains(p, "/") {
			if p == baseName {
				return true
			}
			if matched, _ := path.Match(p, baseName); matched {
				return true
			}
		}

		// 2. 包含 '/' 或作为路径匹配
		if p == normRel {
			return true
		}
		if matched, _ := path.Match(p, normRel); matched {
			return true
		}
		// 支持相对路径后缀匹配，如 "sys/dmesg.log" 匹配 "foo/sys/dmesg.log"
		if strings.HasSuffix(normRel, "/"+p) {
			return true
		}
		if matched, _ := path.Match("*/"+p, normRel); matched {
			return true
		}
	}
	return false
}

// extractCandidateKeywords 从正则表达式中提取所有顶级分支的字面量候选词（长度>=2），用于极速过滤跳过绝大多数非目标行
func extractCandidateKeywords(pattern string) []string {
	p := strings.TrimSpace(pattern)
	for {
		lower := strings.ToLower(p)
		if strings.HasPrefix(lower, "(?i)") || strings.HasPrefix(lower, "(?-i)") || strings.HasPrefix(lower, "(?m)") {
			p = strings.TrimSpace(p[4:])
		} else {
			break
		}
	}
	for strings.HasPrefix(p, "(") && strings.HasSuffix(p, ")") {
		depth := 0
		matched := true
		for i, c := range p {
			if c == '(' {
				depth++
			} else if c == ')' {
				depth--
				if depth == 0 && i < len(p)-1 {
					matched = false
					break
				}
			}
		}
		if matched && depth == 0 {
			p = strings.TrimSpace(p[1 : len(p)-1])
		} else {
			break
		}
	}

	var branches []string
	start := 0
	depth := 0
	for i, c := range p {
		if c == '(' || c == '[' {
			depth++
		} else if c == ')' || c == ']' {
			if depth > 0 {
				depth--
			}
		} else if c == '|' && depth == 0 {
			branches = append(branches, p[start:i])
			start = i + 1
		}
	}
	branches = append(branches, p[start:])

	var allKeywords []string
	for _, b := range branches {
		b = strings.TrimSpace(b)
		if b == "" {
			return nil
		}
		token := extractLongestLiteralToken(b)
		if len(token) < 2 {
			return nil
		}
		allKeywords = append(allKeywords, strings.ToLower(token))
	}

	var unique []string
	seen := make(map[string]bool)
	for _, kw := range allKeywords {
		if !seen[kw] {
			seen[kw] = true
			unique = append(unique, kw)
		}
	}
	return unique
}

func extractLongestLiteralToken(branch string) string {
	isMeta := func(r rune) bool {
		switch r {
		case '.', '*', '+', '?', '^', '$', '[', ']', '(', ')', '{', '}', '\\', '|':
			return true
		}
		return false
	}

	var current strings.Builder
	var longest string
	for _, r := range branch {
		if isMeta(r) {
			if current.Len() > len(longest) {
				longest = current.String()
			}
			current.Reset()
		} else {
			current.WriteRune(r)
		}
	}
	if current.Len() > len(longest) {
		longest = current.String()
	}
	return strings.TrimSpace(longest)
}

// RenderRuleDescription 根据正则表达式子匹配与 ValueMapping 字典渲染易懂的故障描述结论
func RenderRuleDescription(descTemplate string, line []byte, reg *regexp.Regexp, mapping map[string]string) string {
	if descTemplate == "" {
		return ""
	}
	if reg == nil {
		return descTemplate
	}

	submatches := reg.FindSubmatch(line)
	if len(submatches) == 0 {
		return descTemplate
	}

	result := descTemplate
	names := reg.SubexpNames()

	// 1. 替换命名捕获分组，如 ${disk} 与 ${map:disk}，以及 {disk}、{disk_raw} 与 {map:disk}
	for i, name := range names {
		if i > 0 && i < len(submatches) && name != "" {
			rawVal := string(submatches[i])
			mappedVal, hasMap := model.LookupValueMapping(mapping, name, i, rawVal)
			result = strings.ReplaceAll(result, fmt.Sprintf("${map:%s}", name), mappedVal)
			result = strings.ReplaceAll(result, fmt.Sprintf("$map_%s", name), mappedVal)
			result = strings.ReplaceAll(result, fmt.Sprintf("{map:%s}", name), mappedVal)
			result = strings.ReplaceAll(result, fmt.Sprintf("{%s_raw}", name), rawVal)
			result = strings.ReplaceAll(result, fmt.Sprintf("${%s}", name), rawVal)
			result = strings.ReplaceAll(result, fmt.Sprintf("$%s", name), rawVal)
			if hasMap {
				result = strings.ReplaceAll(result, fmt.Sprintf("{%s}", name), mappedVal)
			} else {
				result = strings.ReplaceAll(result, fmt.Sprintf("{%s}", name), rawVal)
			}
		}
	}

	// 2. 替换数字编号捕获分组，如 $map1, ${map:1} 与 $1, ${1}
	hasExplicitMapRef := strings.Contains(result, "$map") || strings.Contains(result, "${map:")

	for i := len(submatches) - 1; i >= 0; i-- {
		rawVal := string(submatches[i])
		var grpName string
		if i < len(names) {
			grpName = names[i]
		}
		mappedVal, hasMap := model.LookupValueMapping(mapping, grpName, i, rawVal)

		// 替换显式映射宏
		result = strings.ReplaceAll(result, fmt.Sprintf("${map:%d}", i), mappedVal)
		result = strings.ReplaceAll(result, fmt.Sprintf("$map%d", i), mappedVal)

		// 若未显式写 $map，但配置了映射字典且命中，自动将 $i 替换为转换后的文本，使结论直接面向运维人员易读
		targetVal := rawVal
		if !hasExplicitMapRef && hasMap && i > 0 {
			targetVal = mappedVal
		}

		result = strings.ReplaceAll(result, fmt.Sprintf("${%d}", i), targetVal)
		result = strings.ReplaceAll(result, fmt.Sprintf("$%d", i), targetVal)
	}

	return result
}

// detectPatternMutations 从检出的故障事件中，自动识别同一压缩包内部的故障模式突发跃变 (突发涌现与频次阶跃)
func detectPatternMutations(events []model.DiagnosisEvent, arcMin, arcMax time.Time, noiseIndex *ai.NoiseIndex) []model.LogPatternMutation {
	if len(events) == 0 {
		return nil
	}

	type patternTracker struct {
		ruleID     string
		ruleName   string
		severity   string
		sampleLog  string
		sampleFile string
		sampleLine int64
		desc       string
		timestamps []time.Time
		eventIdxs  []int
	}

	groups := make(map[string]*patternTracker)
	var globalMinTime, globalMaxTime time.Time
	hasValidTime := false

	if !arcMin.IsZero() && !arcMax.IsZero() && arcMax.After(arcMin) {
		globalMinTime = arcMin
		globalMaxTime = arcMax
		hasValidTime = true
	}

	for idx, ev := range events {
		// 若事件内容命中了误报白名单，则直接排除
		if noiseIndex != nil {
			if hit, _ := noiseIndex.Match(ev.FilePath, ev.MatchedContent); hit {
				continue
			}
		}

		key := ev.RuleID
		if key == "" {
			key = ev.RuleName
		}
		if key == "" {
			key = ev.MatchedContent
		}

		tr, ok := groups[key]
		if !ok {
			tr = &patternTracker{
				ruleID:     ev.RuleID,
				ruleName:   ev.RuleName,
				severity:   ev.Severity,
				sampleLog:  ev.MatchedContent,
				sampleFile: ev.FilePath,
				sampleLine: ev.LineNumber,
				desc:       ev.Description,
			}
			groups[key] = tr
		}

		tr.eventIdxs = append(tr.eventIdxs, idx)

		if t, ok := parseLogTimeToTime(ev.Timestamp); ok {
			tr.timestamps = append(tr.timestamps, t)
			if !hasValidTime {
				globalMinTime = t
				globalMaxTime = t
				hasValidTime = true
			} else {
				if t.Before(globalMinTime) {
					globalMinTime = t
				}
				if t.After(globalMaxTime) {
					globalMaxTime = t
				}
			}
		}
	}

	var mutations []model.LogPatternMutation

	// 模式 1：时间跨度有效 (>= 5秒)
	if hasValidTime && globalMaxTime.Sub(globalMinTime) >= 5*time.Second {
		timeSpan := globalMaxTime.Sub(globalMinTime)
		splitTime := globalMinTime.Add(time.Duration(float64(timeSpan) * 0.4))

		for _, tr := range groups {
			if len(tr.timestamps) < 2 {
				continue
			}
			var c1, c2 int
			var firstSeen string
			var peakTime string

			for _, t := range tr.timestamps {
				if t.Before(splitTime) {
					c1++
				} else {
					c2++
				}
				formatted := t.Format("2006-01-02 15:04:05")
				if firstSeen == "" || formatted < firstSeen {
					firstSeen = formatted
				}
				if peakTime == "" || formatted > peakTime {
					peakTime = formatted
				}
			}

			dur1Min := splitTime.Sub(globalMinTime).Minutes()
			if dur1Min < 0.1 {
				dur1Min = 0.1
			}
			dur2Min := globalMaxTime.Sub(splitTime).Minutes()
			if dur2Min < 0.1 {
				dur2Min = 0.1
			}

			freq1 := float64(c1) / dur1Min
			freq2 := float64(c2) / dur2Min

			if c1 == 0 && c2 >= 2 {
				mutations = append(mutations, model.LogPatternMutation{
					Pattern:      tr.ruleName,
					Level:        tr.severity,
					SampleLog:    tr.sampleLog,
					SampleFile:   tr.sampleFile,
					SampleLine:   tr.sampleLine,
					FirstSeen:    firstSeen,
					PeakTime:     peakTime,
					BaselineFreq: 0,
					SurgeFreq:    freq2,
					SurgeRatio:   float64(c2),
					MutationType: "EMERGING",
					Description:  fmt.Sprintf("前期正常基线阶段未曾发生该异常（频次为 0），在故障期突发涌现 %d 次，为首发突发故障模式", c2),
				})
			} else if c1 > 0 && freq2/freq1 >= 3.0 && c2 >= 3 {
				ratio := freq2 / freq1
				mutations = append(mutations, model.LogPatternMutation{
					Pattern:      tr.ruleName,
					Level:        tr.severity,
					SampleLog:    tr.sampleLog,
					SampleFile:   tr.sampleFile,
					SampleLine:   tr.sampleLine,
					FirstSeen:    firstSeen,
					PeakTime:     peakTime,
					BaselineFreq: freq1,
					SurgeFreq:    freq2,
					SurgeRatio:   ratio,
					MutationType: "SURGING",
					Description:  fmt.Sprintf("故障期频次较前期基线暴增 %.1f 倍（前程基线 %.1f 次/分 -> 故障期突增至 %.1f 次/分）", ratio, freq1, freq2),
				})
			}
		}
	} else {
		// 模式 2：时间跨度短或无统一绝对时间，按事件序列前 40% 与后 60% 切分
		totalEv := len(events)
		splitIdx := int(float64(totalEv) * 0.4)

		for _, tr := range groups {
			if len(tr.eventIdxs) < 2 {
				continue
			}
			var c1, c2 int
			for _, eIdx := range tr.eventIdxs {
				if eIdx < splitIdx {
					c1++
				} else {
					c2++
				}
			}

			if c1 == 0 && c2 >= 2 {
				mutations = append(mutations, model.LogPatternMutation{
					Pattern:      tr.ruleName,
					Level:        tr.severity,
					SampleLog:    tr.sampleLog,
					SampleFile:   tr.sampleFile,
					SampleLine:   tr.sampleLine,
					FirstSeen:    "后半程突发",
					PeakTime:     "故障期",
					BaselineFreq: 0,
					SurgeFreq:    float64(c2),
					SurgeRatio:   float64(c2),
					MutationType: "EMERGING",
					Description:  fmt.Sprintf("前程日志序列中该模式频次为 0，后程突发涌现 %d 次，为后程突增故障", c2),
				})
			} else if c1 > 0 && float64(c2)/float64(c1) >= 3.0 && c2 >= 3 {
				ratio := float64(c2) / float64(c1)
				mutations = append(mutations, model.LogPatternMutation{
					Pattern:      tr.ruleName,
					Level:        tr.severity,
					SampleLog:    tr.sampleLog,
					SampleFile:   tr.sampleFile,
					SampleLine:   tr.sampleLine,
					FirstSeen:    "中后程突增",
					PeakTime:     "故障期",
					BaselineFreq: float64(c1),
					SurgeFreq:    float64(c2),
					SurgeRatio:   ratio,
					MutationType: "SURGING",
					Description:  fmt.Sprintf("后程日志序列中该模式出现频次剧烈阶跃（前半程 %d 次，后半程突增至 %d 次，倍率 %.1f 倍）", c1, c2, ratio),
				})
			}
		}
	}

	return mutations
}

// parseLogTimeToTime 解析日志行中的时间戳字符串
func parseLogTimeToTime(tsStr string) (time.Time, bool) {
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
		time.RFC3339,
		time.RFC3339Nano,
	}
	for _, layout := range layouts {
		if t, err := time.Parse(layout, tsStr); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
