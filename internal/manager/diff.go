package manager

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/indexer"
	"dist-log-analyzer/internal/model"
)

// DetectSubArchives 智能探测归档解压目录或指定子目录中包含的内部子压缩包/独立子节点模块 (支持穿透单层顶层包装目录及多层递归逐级钻取)
func DetectSubArchives(extractPath string, subDir ...string) ([]model.SubArchiveItem, error) {
	if extractPath == "" {
		return nil, fmt.Errorf("解压路径为空")
	}
	if _, err := os.Stat(extractPath); os.IsNotExist(err) {
		return nil, fmt.Errorf("归档解压目录不存在: %s", extractPath)
	}

	targetRelDir := ""
	if len(subDir) > 0 && subDir[0] != "" {
		targetRelDir = filepath.Clean(subDir[0])
		if targetRelDir == "." {
			targetRelDir = ""
		}
	}

	targetFullPath := extractPath
	if targetRelDir != "" {
		targetFullPath = filepath.Join(extractPath, targetRelDir)
		if !model.IsSafeSubpath(extractPath, targetFullPath) {
			return nil, fmt.Errorf("非法子目录路径: %s", targetRelDir)
		}
	}

	entries, err := os.ReadDir(targetFullPath)
	if err != nil {
		if os.IsNotExist(err) {
			return []model.SubArchiveItem{}, nil
		}
		return nil, fmt.Errorf("读取解压目录失败: %v", err)
	}

	// 过滤有效目录
	var dirEntries []fs.DirEntry
	for _, e := range entries {
		if e.IsDir() && !model.IsInternalIndexFile(e.Name()) && !strings.HasPrefix(e.Name(), ".") {
			dirEntries = append(dirEntries, e)
		}
	}

	searchBaseDir := targetFullPath
	searchPrefix := targetRelDir

	// 若在根层级且仅有 1 个单一包装目录（如打包时多包了一层 cluster-dir/），智能穿透下钻一层
	if targetRelDir == "" && len(dirEntries) == 1 {
		singleSub := filepath.Join(extractPath, dirEntries[0].Name())
		subEntries, sErr := os.ReadDir(singleSub)
		if sErr == nil {
			var subDirs []fs.DirEntry
			for _, se := range subEntries {
				if se.IsDir() && !model.IsInternalIndexFile(se.Name()) && !strings.HasPrefix(se.Name(), ".") {
					subDirs = append(subDirs, se)
				}
			}
			if len(subDirs) >= 2 {
				// 穿透生效
				searchBaseDir = singleSub
				searchPrefix = dirEntries[0].Name()
				dirEntries = subDirs
			}
		}
	}

	var subArchives []model.SubArchiveItem
	for _, de := range dirEntries {
		subName := de.Name()
		subRelPath := subName
		if searchPrefix != "" {
			subRelPath = filepath.Join(searchPrefix, subName)
		}
		subFullPath := filepath.Join(searchBaseDir, subName)

		var totalFiles int
		var totalSize int64
		var hasNested bool

		_ = filepath.WalkDir(subFullPath, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return nil
			}
			if d.IsDir() {
				if path != subFullPath {
					hasNested = true
				}
				return nil
			}
			rel, _ := filepath.Rel(subFullPath, path)
			if model.IsInternalIndexFile(rel) || model.IsChatContextMedia(rel) {
				return nil
			}
			totalFiles++
			if info, sErr := d.Info(); sErr == nil {
				totalSize += info.Size()
			}
			return nil
		})

		subArchives = append(subArchives, model.SubArchiveItem{
			Name:       subName,
			Path:       subRelPath,
			TotalFiles: totalFiles,
			TotalSize:  totalSize,
			HasNested:  hasNested,
		})
	}

	sort.Slice(subArchives, func(i, j int) bool {
		return subArchives[i].Name < subArchives[j].Name
	})

	return subArchives, nil
}

// DetectAllSubArchives 递归探测归档解压目录下的所有包含文件的子目录/子包模块 (支持穿透单层顶层包装目录，扁平化输出所有候选节点)
func DetectAllSubArchives(extractPath string) ([]model.SubArchiveItem, error) {
	if extractPath == "" {
		return nil, fmt.Errorf("解压路径为空")
	}
	if _, err := os.Stat(extractPath); os.IsNotExist(err) {
		return nil, fmt.Errorf("归档解压目录不存在: %s", extractPath)
	}

	entries, err := os.ReadDir(extractPath)
	if err != nil {
		if os.IsNotExist(err) {
			return []model.SubArchiveItem{}, nil
		}
		return nil, fmt.Errorf("读取解压目录失败: %v", err)
	}

	var dirEntries []fs.DirEntry
	for _, e := range entries {
		if e.IsDir() && !model.IsInternalIndexFile(e.Name()) && !strings.HasPrefix(e.Name(), ".") && e.Name() != model.ChatContextDir {
			dirEntries = append(dirEntries, e)
		}
	}

	searchBaseDir := extractPath
	searchPrefix := ""

	// 若在根层级且仅有 1 个单一包装目录（如打包时多包了一层 cluster-dir/），智能穿透下钻一层
	if len(dirEntries) == 1 {
		singleSub := filepath.Join(extractPath, dirEntries[0].Name())
		subEntries, sErr := os.ReadDir(singleSub)
		if sErr == nil {
			var subDirs []fs.DirEntry
			for _, se := range subEntries {
				if se.IsDir() && !model.IsInternalIndexFile(se.Name()) && !strings.HasPrefix(se.Name(), ".") && se.Name() != model.ChatContextDir {
					subDirs = append(subDirs, se)
				}
			}
			if len(subDirs) >= 2 {
				// 穿透生效
				searchBaseDir = singleSub
				searchPrefix = dirEntries[0].Name()
			}
		}
	}

	var allSubs []model.SubArchiveItem
	err = filepath.WalkDir(searchBaseDir, func(path string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return nil
		}
		if !d.IsDir() {
			return nil
		}
		if path == searchBaseDir {
			return nil
		}
		if model.IsInternalIndexFile(d.Name()) || strings.HasPrefix(d.Name(), ".") || d.Name() == model.ChatContextDir {
			return filepath.SkipDir
		}

		rel, rErr := filepath.Rel(searchBaseDir, path)
		if rErr != nil || rel == "." || rel == "" {
			return nil
		}
		fullRel := rel
		if searchPrefix != "" {
			fullRel = filepath.Join(searchPrefix, rel)
		}

		var totalFiles int
		var totalSize int64
		var hasNested bool

		_ = filepath.WalkDir(path, func(subP string, subD fs.DirEntry, subErr error) error {
			if subErr != nil {
				return nil
			}
			if subD.IsDir() {
				if subP != path {
					hasNested = true
				}
				return nil
			}
			subRel, _ := filepath.Rel(path, subP)
			if model.IsInternalIndexFile(subRel) || model.IsChatContextMedia(subRel) {
				return nil
			}
			totalFiles++
			if info, sErr := subD.Info(); sErr == nil {
				totalSize += info.Size()
			}
			return nil
		})

		// 仅保留包含文件的目录或具备子嵌套的有效目录
		if totalFiles > 0 || hasNested {
			allSubs = append(allSubs, model.SubArchiveItem{
				Name:       d.Name(),
				Path:       filepath.ToSlash(fullRel),
				TotalFiles: totalFiles,
				TotalSize:  totalSize,
				HasNested:  hasNested,
			})
		}
		return nil
	})

	if err != nil {
		return nil, fmt.Errorf("遍历子目录失败: %v", err)
	}

	sort.Slice(allSubs, func(i, j int) bool {
		return allSubs[i].Path < allSubs[j].Path
	})

	return allSubs, nil
}

// DefaultDiffLogLevels 默认差分对比日志级别 (高危级别：WARN, ERR, CRITIC)
var DefaultDiffLogLevels = []string{"WARN", "ERROR", "CRITICAL", "FATAL"}

// NormalizeLogLevelSet 将用户传入的日志级别数组规范化为大写匹配集合
func NormalizeLogLevelSet(levels []string) (map[string]bool, []string) {
	if len(levels) == 0 {
		levels = DefaultDiffLogLevels
	}
	set := make(map[string]bool)
	var activeCanonical []string
	seenCanonical := make(map[string]bool)

	for _, l := range levels {
		u := strings.ToUpper(strings.TrimSpace(l))
		if u == "" {
			continue
		}
		switch {
		case strings.HasPrefix(u, "CRIT") || u == "FATAL" || u == "FTL":
			set["FATAL"] = true
			set["CRITICAL"] = true
			set["CRIT"] = true
			set["FTL"] = true
			if !seenCanonical["CRITIC"] {
				seenCanonical["CRITIC"] = true
				activeCanonical = append(activeCanonical, "CRITIC")
			}
		case strings.HasPrefix(u, "ERR"):
			set["ERROR"] = true
			set["ERR"] = true
			if !seenCanonical["ERR"] {
				seenCanonical["ERR"] = true
				activeCanonical = append(activeCanonical, "ERR")
			}
		case strings.HasPrefix(u, "WARN") || u == "WRN":
			set["WARN"] = true
			set["WARNING"] = true
			set["WRN"] = true
			if !seenCanonical["WARN"] {
				seenCanonical["WARN"] = true
				activeCanonical = append(activeCanonical, "WARN")
			}
		case strings.HasPrefix(u, "INF"):
			set["INFO"] = true
			set["INF"] = true
			if !seenCanonical["INFO"] {
				seenCanonical["INFO"] = true
				activeCanonical = append(activeCanonical, "INFO")
			}
		case strings.HasPrefix(u, "DBG") || u == "DEBUG" || strings.HasPrefix(u, "TRC") || u == "TRACE":
			set["DEBUG"] = true
			set["DBG"] = true
			set["TRACE"] = true
			set["TRC"] = true
			if !seenCanonical["DEBUG"] {
				seenCanonical["DEBUG"] = true
				activeCanonical = append(activeCanonical, "DEBUG")
			}
		default:
			set[u] = true
			if !seenCanonical[u] {
				seenCanonical[u] = true
				activeCanonical = append(activeCanonical, u)
			}
		}
	}
	return set, activeCanonical
}

// CompareArchives 向前兼容的归档全包差分比对入口
func (s *Server) CompareArchives(archiveIDA, archiveIDB string) (*model.DiffReport, error) {
	return s.CompareArchiveScopes(archiveIDA, "", archiveIDB, "")
}

func (s *Server) CompareArchiveScopes(archiveIDA, subPathA, archiveIDB, subPathB string, customProfile ...*model.ConfigDiffProfile) (*model.DiffReport, error) {
	return s.CompareArchiveScopesWithOptions(archiveIDA, subPathA, archiveIDB, subPathB, nil, customProfile...)
}

func (s *Server) CompareArchiveScopesWithOptions(archiveIDA, subPathA, archiveIDB, subPathB string, logLevels []string, customProfile ...*model.ConfigDiffProfile) (*model.DiffReport, error) {
	return s.CompareArchiveScopesWithOptionsContext(context.Background(), archiveIDA, subPathA, archiveIDB, subPathB, logLevels, customProfile...)
}

func (s *Server) CompareArchiveScopesWithOptionsContext(ctx context.Context, archiveIDA, subPathA, archiveIDB, subPathB string, logLevels []string, customProfile ...*model.ConfigDiffProfile) (*model.DiffReport, error) {
	return s.compareArchiveScopesWithConfigRoots(ctx, archiveIDA, subPathA, archiveIDB, subPathB, logLevels, "", "", nil, customProfile...)
}

// Scoped diagnosis callers supply explicit allowed files and materialized remote
// configuration roots. Browser callers retain their existing path compatibility.
func (s *Server) compareArchiveScopesWithConfigRoots(ctx context.Context, archiveIDA, subPathA, archiveIDB, subPathB string, logLevels []string, configRootA, configRootB string, allowedFiles map[string]bool, customProfile ...*model.ConfigDiffProfile) (*model.DiffReport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	var activeProfile *model.ConfigDiffProfile
	if len(customProfile) > 0 && customProfile[0] != nil {
		activeProfile = customProfile[0]
	}
	arcA, err := s.store.GetArchive(archiveIDA)
	if err != nil || arcA == nil {
		return nil, fmt.Errorf("基准日志包不存在: %s", archiveIDA)
	}
	if isArchiveNonReadyStatus(arcA) || strings.TrimSpace(arcA.ExtractPath) == "" {
		return nil, fmt.Errorf("基准日志包尚未就绪: %s", archiveIDA)
	}
	arcB, err := s.store.GetArchive(archiveIDB)
	if err != nil || arcB == nil {
		return nil, fmt.Errorf("对比目标日志包不存在: %s", archiveIDB)
	}
	if isArchiveNonReadyStatus(arcB) || strings.TrimSpace(arcB.ExtractPath) == "" {
		return nil, fmt.Errorf("对比目标日志包尚未就绪: %s", archiveIDB)
	}

	// 校验同包同子路径
	isIntraArchive := archiveIDA == archiveIDB
	if isIntraArchive && subPathA == subPathB {
		return nil, fmt.Errorf("同包内差分比对必须选择两个不同的子压缩包/模块路径")
	}

	scopeType := "inter_archive"
	if isIntraArchive {
		scopeType = "intra_archive"
	}

	nameA := arcA.Filename
	if subPathA != "" {
		nameA = fmt.Sprintf("%s [%s]", arcA.Filename, subPathA)
	}
	nameB := arcB.Filename
	if subPathB != "" {
		nameB = fmt.Sprintf("%s [%s]", arcB.Filename, subPathB)
	}

	levelSet, canonicalLevels := NormalizeLogLevelSet(logLevels)

	report := &model.DiffReport{
		ArchiveIDA:     archiveIDA,
		ArchiveNameA:   nameA,
		SubPathA:       subPathA,
		ArchiveIDB:     archiveIDB,
		ArchiveNameB:   nameB,
		SubPathB:       subPathB,
		ScopeType:      scopeType,
		FilteredLevels: canonicalLevels,
		SeverityA:      make(map[string]int),
		SeverityB:      make(map[string]int),
		AnalyzedAt:     time.Now(),
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 1. 递归收集并归一化对齐两作用域内的所有解压文件 (自动穿透多层嵌套压缩包和深层目录，支持远程 Worker 节点)
	normFilesA, rawFilesA := s.collectScopedFilesContext(ctx, arcA, subPathA)
	normFilesB, rawFilesB := s.collectScopedFilesContext(ctx, arcB, subPathB)

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	report.TotalFilesA = len(normFilesA)
	report.TotalFilesB = len(normFilesB)

	for normB := range normFilesB {
		if _, exists := normFilesA[normB]; !exists {
			report.AddedFiles = append(report.AddedFiles, normB)
		}
	}
	for normA := range normFilesA {
		if _, exists := normFilesB[normA]; !exists {
			report.RemovedFiles = append(report.RemovedFiles, normA)
		}
	}
	sort.Strings(report.AddedFiles)
	sort.Strings(report.RemovedFiles)

	// 2. 对比作用域内的诊断告警与严重事件 (仅统计符合日志级别过滤条件的事件)
	diagA, _ := s.store.GetReport(archiveIDA)
	diagB, _ := s.store.GetReport(archiveIDB)

	eventsAKeys := make(map[string]bool)
	if diagA != nil {
		for _, ev := range diagA.Events {
			if allowedFiles != nil && !allowedFiles[ev.FilePath] {
				continue
			}
			if isEventInScope(ev.FilePath, subPathA, rawFilesA) {
				sevStr := string(ev.Severity)
				if len(levelSet) > 0 && !levelSet[strings.ToUpper(sevStr)] {
					continue
				}
				report.TotalEventsA++
				report.SeverityA[sevStr]++
				// 归一化 key: RuleName + 归一化路径
				normPath := normalizeEventPath(ev.FilePath, subPathA)
				eventsAKeys[fmt.Sprintf("%s:%s", ev.RuleName, normPath)] = true
			}
		}
	}

	// 加载系统当前生效的误报过滤规则库
	var noiseIdx *ai.NoiseIndex
	if noiseRules, nErr := s.store.GetAINoiseRules(); nErr == nil && len(noiseRules) > 0 {
		noiseIdx = ai.NewNoiseIndex(noiseRules)
	}

	if diagB != nil {
		for _, ev := range diagB.Events {
			if allowedFiles != nil && !allowedFiles[ev.FilePath] {
				continue
			}
			if isEventInScope(ev.FilePath, subPathB, rawFilesB) {
				sevStr := string(ev.Severity)
				if len(levelSet) > 0 && !levelSet[strings.ToUpper(sevStr)] {
					continue
				}
				report.TotalEventsB++
				report.SeverityB[sevStr]++
				normPath := normalizeEventPath(ev.FilePath, subPathB)
				key := fmt.Sprintf("%s:%s", ev.RuleName, normPath)
				if !eventsAKeys[key] {
					if ev.Severity == model.SeverityFatal || ev.Severity == model.SeverityCritical {
						if noiseIdx != nil {
							if hit, _ := noiseIdx.Match(normPath, ev.MatchedContent); hit {
								report.SuppressedNoises++
								continue
							}
						}
						scopedEv := ev
						scopedEv.FilePath = normPath // 呈现归一化相对路径，更易辨识
						report.NewFatalEvents = append(report.NewFatalEvents, scopedEv)
					}
				}
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 3. 基于 Drain 算法挖掘 B 相对 A 全新突发异质日志模式 (Zero-Shot Patterns)
	minerA := indexer.NewDrainMiner(0.55, 4)
	minerB := indexer.NewDrainMiner(0.55, 4)
	if len(levelSet) > 0 {
		minerA.SetAllowedLevels(levelSet)
		minerB.SetAllowedLevels(levelSet)
	}

	// 注入管理员启用的定制文本预处理与变量掩码规则
	if prepRules, pErr := s.store.ListPreprocessRules(); pErr == nil {
		var activeRules []*model.PreprocessRule
		for _, pr := range prepRules {
			if pr.Enabled {
				activeRules = append(activeRules, pr)
			}
		}
		if len(activeRules) > 0 {
			minerA.SetPreprocessRules(activeRules)
			minerB.SetPreprocessRules(activeRules)
		}
	}

	s.mineScopedArchiveSamplesContext(ctx, arcA, subPathA, minerA, 5000)
	s.mineScopedArchiveSamplesContext(ctx, arcB, subPathB, minerB, 5000)

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	tplsA := minerA.GetTemplates()
	tplsB := minerB.GetTemplates()
	var suppressedTemplates int
	report.NewTemplates, report.SurgingTemplates, suppressedTemplates = compareTemplates(tplsA, tplsB, arcB.ID, "", arcB.ExtractPath, noiseIdx)
	report.SuppressedNoises += suppressedTemplates

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 4. 配置与系统参数差分比对 (零代码自研扩展 / 智能自嗅探，支持实时感知 context 取消)
	if configRootA == "" {
		configRootA = arcA.ExtractPath
	}
	if configRootB == "" {
		configRootB = arcB.ExtractPath
	}
	cfgReport, cfgErr := s.CompareScopedConfigsContext(ctx, configRootA, subPathA, configRootB, subPathB, activeProfile)
	if cfgErr != nil {
		return nil, cfgErr
	}
	report.ConfigDiff = cfgReport

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 5. 自动生成专家级智能差分诊断结论
	diffFatal := report.SeverityB["FATAL"] - report.SeverityA["FATAL"]
	diffCritical := report.SeverityB["CRITICAL"] - report.SeverityA["CRITICAL"]
	var summary strings.Builder

	if isIntraArchive {
		summary.WriteString(fmt.Sprintf("对比完成：在归档包 [%s] 内部对子模块/子包 [%s] 与 [%s] 执行控制变量差分诊断。\n",
			arcA.Filename, subPathA, subPathB))
		summary.WriteString(fmt.Sprintf("• 基准子包 [%s] 共有 %d 个文件、%d 起检出事件；\n• 待测子包 [%s] 共有 %d 个文件、%d 起检出事件。\n",
			subPathA, report.TotalFilesA, report.TotalEventsA,
			subPathB, report.TotalFilesB, report.TotalEventsB))
	} else {
		summary.WriteString(fmt.Sprintf("对比完成：基准包 [%s] 共有 %d 个文件、%d 起检出事件；待测包 [%s] 共有 %d 个文件、%d 起检出事件。\n",
			report.ArchiveNameA, report.TotalFilesA, report.TotalEventsA,
			report.ArchiveNameB, report.TotalFilesB, report.TotalEventsB))
	}

	if diffFatal > 0 || diffCritical > 0 {
		summary.WriteString(fmt.Sprintf("⚠️ 告警变化：待测目标较基准新增 %d 起致命故障 (FATAL) 与 %d 起严重事件 (CRITICAL)！\n", diffFatal, diffCritical))
	} else {
		summary.WriteString("✔ 告警变化：待测目标未检出新增致命级别故障。\n")
	}

	if len(report.SurgingTemplates) > 0 {
		topSurge := report.SurgingTemplates[0]
		summary.WriteString(fmt.Sprintf("💥 频次暴增：检出 %d 个已有日志模式在待测端异常爆发（最高突增 %.1fx，如 [%s] 从 %d 次激增至 %d 次）！\n",
			len(report.SurgingTemplates), topSurge.SurgeRatio, topSurge.Pattern, topSurge.CountA, topSurge.CountB))
	}

	if len(report.NewTemplates) > 0 {
		summary.WriteString(fmt.Sprintf("🔍 突增模式：检出 %d 个仅在待测目标中突发涌现的异质日志模式（疑似导致异常或版本漂移的关键特征）。\n", len(report.NewTemplates)))
	}

	if report.SuppressedNoises > 0 {
		summary.WriteString(fmt.Sprintf("🛡️ 误报免疫：误报规则库已自动过滤 %d 个已知良性干扰/假告警模式。\n", report.SuppressedNoises))
	}

	if report.ConfigDiff != nil && report.ConfigDiff.TotalDriftCount > 0 {
		if report.ConfigDiff.CriticalCount > 0 {
			summary.WriteString(fmt.Sprintf("🚨 配置高危漂移：检出 %d 项配置参数漂移，其中包含 %d 项 CRITICAL 高危风险！",
				report.ConfigDiff.TotalDriftCount, report.ConfigDiff.CriticalCount))
		} else {
			summary.WriteString(fmt.Sprintf("⚙️ 配置参数漂移：检出 %d 项配置参数发生变更。", report.ConfigDiff.TotalDriftCount))
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	report.SummaryText = summary.String()
	return report, nil
}

// resolveScopedLocalDir 智能解析解压目录下子路径的物理真实路径 (支持单层包装目录穿透与冗余前缀容错)
func resolveScopedLocalDir(extractDir, subPath string) string {
	if extractDir == "" {
		return ""
	}
	cleanSub := filepath.Clean(filepath.FromSlash(subPath))
	if cleanSub == "." || cleanSub == "/" || cleanSub == "\\" {
		cleanSub = ""
	}

	targetDir := extractDir
	if cleanSub != "" {
		targetDir = filepath.Join(extractDir, cleanSub)
	}

	if fi, err := os.Stat(targetDir); err == nil && fi.IsDir() {
		return targetDir
	}

	// 容错 1：若 extractDir 下有单层包裹目录，尝试在其内部拼接 cleanSub
	entries, err := os.ReadDir(extractDir)
	if err == nil {
		var dirList []string
		for _, e := range entries {
			if e.IsDir() && !model.IsInternalIndexFile(e.Name()) && !strings.HasPrefix(e.Name(), ".") {
				dirList = append(dirList, e.Name())
			}
		}
		if len(dirList) == 1 {
			wrapperTarget := filepath.Join(extractDir, dirList[0], cleanSub)
			if fi, err := os.Stat(wrapperTarget); err == nil && fi.IsDir() {
				return wrapperTarget
			}
		}
	}

	// 容错 2：若 cleanSub 本身带有第一层前缀但与实际目录脱节，尝试剥离首层目录名
	parts := strings.Split(filepath.ToSlash(cleanSub), "/")
	if len(parts) > 1 {
		strippedSub := filepath.FromSlash(strings.Join(parts[1:], "/"))
		strippedTarget := filepath.Join(extractDir, strippedSub)
		if fi, err := os.Stat(strippedTarget); err == nil && fi.IsDir() {
			return strippedTarget
		}
		// 若有包装目录，结合剥离后的路径再探测一次
		if len(entries) == 1 && len(parts) > 1 {
			wrapperStripped := filepath.Join(extractDir, entries[0].Name(), strippedSub)
			if fi, err := os.Stat(wrapperStripped); err == nil && fi.IsDir() {
				return wrapperStripped
			}
		}
	}

	return targetDir
}

// collectScopedFiles 收集指定子路径范围内的所有解压文件 (默认 context.Background)
func (s *Server) collectScopedFiles(arc *model.LogArchive, subPath string) (map[string]int64, map[string]int64) {
	return s.collectScopedFilesContext(context.Background(), arc, subPath)
}

// collectScopedFilesContext 收集指定子路径范围内的所有解压文件，支持实时感知 context 取消
func (s *Server) collectScopedFilesContext(ctx context.Context, arc *model.LogArchive, subPath string) (map[string]int64, map[string]int64) {
	normMap := make(map[string]int64)
	rawMap := make(map[string]int64)
	if arc == nil || arc.ExtractPath == "" || ctx.Err() != nil {
		return normMap, rawMap
	}

	cleanSub := filepath.Clean(filepath.ToSlash(subPath))
	if cleanSub == "." || cleanSub == "/" {
		cleanSub = ""
	}

	// 1. 远程 Worker 存储感知支持：通过 s.getArchiveFilesContext 代理获取文件列表
	if arc.StorageNodeIP != "" && arc.StorageNodePort > 0 && arc.StorageNodeID != "manager_primary" {
		allFiles := s.getArchiveFilesContext(ctx, arc)
		for _, f := range allFiles {
			if ctx.Err() != nil {
				return normMap, rawMap
			}
			if f.IsDirectory || model.IsInternalIndexFile(f.RelativePath) || model.IsChatContextMedia(f.RelativePath) {
				continue
			}
			fRel := filepath.Clean(filepath.ToSlash(f.RelativePath))
			if cleanSub == "" {
				normMap[fRel] = f.Size
				rawMap[fRel] = f.Size
				continue
			}

			// 检查文件是否处于 cleanSub 目录下 (支持直接匹配或穿透包裹目录匹配)
			prefix := cleanSub + "/"
			if strings.HasPrefix(fRel, prefix) {
				normRel := strings.TrimPrefix(fRel, prefix)
				normMap[normRel] = f.Size
				rawMap[fRel] = f.Size
			} else if fRel == cleanSub {
				normMap[filepath.Base(fRel)] = f.Size
				rawMap[fRel] = f.Size
			} else {
				// 容错：若 fRel 包含了单层顶层包装目录如 "wrapper/subPath/..."
				parts := strings.Split(fRel, "/")
				if len(parts) > 1 {
					strippedFRel := strings.Join(parts[1:], "/")
					if strings.HasPrefix(strippedFRel, prefix) {
						normRel := strings.TrimPrefix(strippedFRel, prefix)
						normMap[normRel] = f.Size
						rawMap[fRel] = f.Size
					}
				}
			}
		}
		return normMap, rawMap
	}

	// 2. 本地存储：智能解析有效物理目录
	targetDir := resolveScopedLocalDir(arc.ExtractPath, subPath)
	if _, err := os.Stat(targetDir); os.IsNotExist(err) || ctx.Err() != nil {
		return normMap, rawMap
	}

	_ = filepath.WalkDir(targetDir, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return filepath.SkipAll
		}
		if err != nil || d.IsDir() {
			return nil
		}
		// 相对 targetDir 的归一化路径
		normRel, nErr := filepath.Rel(targetDir, path)
		if nErr != nil || model.IsInternalIndexFile(normRel) || model.IsChatContextMedia(normRel) {
			return nil
		}
		// 相对 arc.ExtractPath 的全包相对路径
		fullRel, fErr := filepath.Rel(arc.ExtractPath, path)
		if fErr != nil || model.IsInternalIndexFile(fullRel) || model.IsChatContextMedia(fullRel) {
			return nil
		}

		fi, sErr := os.Stat(path)
		if sErr == nil {
			normMap[filepath.ToSlash(normRel)] = fi.Size()
			rawMap[filepath.ToSlash(fullRel)] = fi.Size()
		}
		return nil
	})

	return normMap, rawMap
}

func mineArchiveSamples(extractDir string, miner *indexer.DrainMiner, maxLinesPerFile int) {
	if extractDir == "" {
		return
	}
	targetDir := resolveScopedLocalDir(extractDir, "")
	if _, err := os.Stat(targetDir); os.IsNotExist(err) {
		return
	}
	var fileList []string
	_ = filepath.WalkDir(targetDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(targetDir, path)
		if model.IsInternalIndexFile(rel) || model.IsChatContextMedia(rel) {
			return nil
		}
		fileList = append(fileList, path)
		return nil
	})
	parallelMineFileList(fileList, miner, maxLinesPerFile)
}

func mineScopedArchiveSamples(extractDir, subPath string, miner *indexer.DrainMiner, maxLinesPerFile int) {
	if extractDir == "" {
		return
	}
	targetDir := resolveScopedLocalDir(extractDir, subPath)
	if _, err := os.Stat(targetDir); os.IsNotExist(err) {
		return
	}
	var fileList []string
	_ = filepath.WalkDir(targetDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(targetDir, path)
		if model.IsInternalIndexFile(rel) || model.IsChatContextMedia(rel) {
			return nil
		}
		fileList = append(fileList, path)
		return nil
	})
	parallelMineFileList(fileList, miner, maxLinesPerFile)
}

type diffMineTask struct {
	filePath    string
	startOffset int64
	endOffset   int64
	startLine   int64
}

// parallelMineFileList 使用 48+ 核心 Map-Reduce 无锁并发架构挖掘文件样本，支持单大文件自适应分块
func parallelMineFileList(fileList []string, miner *indexer.DrainMiner, maxLinesPerFile int) {
	parallelMineFileListContext(context.Background(), fileList, miner, maxLinesPerFile)
}

func parallelMineFileListContext(ctx context.Context, fileList []string, miner *indexer.DrainMiner, maxLinesPerFile int) {
	if len(fileList) == 0 || miner == nil || ctx.Err() != nil {
		return
	}

	maxWorkers := runtime.NumCPU()
	if maxWorkers < 1 {
		maxWorkers = 1
	}

	tasks := make([]diffMineTask, 0, len(fileList)*2)
	for _, fp := range fileList {
		if ctx.Err() != nil {
			return
		}
		fi, err := os.Stat(fp)
		if err != nil || fi.IsDir() {
			continue
		}
		// 若文件 >= 4MB 且当前待处理任务总数小于核心数，进行分块切分以打满生产环境多核性能
		if fi.Size() >= 4*1024*1024 && len(fileList) < maxWorkers {
			chunks, pErr := indexer.PlanChunkRangesWithHeaderAlignment(fp, fi.Size(), 2*1024*1024, maxWorkers, nil)
			if pErr == nil && len(chunks) > 1 {
				for _, c := range chunks {
					tasks = append(tasks, diffMineTask{
						filePath:    fp,
						startOffset: c.StartOffset,
						endOffset:   c.EndOffset,
						startLine:   c.StartLine,
					})
				}
				continue
			}
		}
		tasks = append(tasks, diffMineTask{
			filePath:    fp,
			startOffset: 0,
			endOffset:   fi.Size(),
			startLine:   1,
		})
	}

	if len(tasks) == 0 || ctx.Err() != nil {
		return
	}

	workerCount := maxWorkers
	if workerCount > len(tasks) {
		workerCount = len(tasks)
	}

	taskChan := make(chan diffMineTask, len(tasks))
	for _, t := range tasks {
		taskChan <- t
	}
	close(taskChan)

	customRules := miner.GetCustomRules()
	allowedLevels := miner.GetAllowedLevels()
	localMiners := make([]*indexer.DrainMiner, workerCount)
	var wg sync.WaitGroup

	for i := 0; i < workerCount; i++ {
		lm := indexer.NewDrainMiner(0.55, 4)
		if len(customRules) > 0 {
			lm.SetPreprocessRules(customRules)
		}
		if len(allowedLevels) > 0 {
			lm.SetAllowedLevels(allowedLevels)
		}
		localMiners[i] = lm

		wg.Add(1)
		go func(local *indexer.DrainMiner) {
			defer wg.Done()
			for task := range taskChan {
				if ctx.Err() != nil {
					return
				}
				if task.endOffset > 0 {
					_ = local.MineFileChunkRangeContext(ctx, task.filePath, task.startOffset, task.endOffset, task.startLine, maxLinesPerFile)
				} else {
					_ = local.MineFileContext(ctx, task.filePath, maxLinesPerFile)
				}
			}
		}(lm)
	}
	wg.Wait()

	if ctx.Err() != nil {
		return
	}

	// 主协程快速批量归并各 worker 的独立聚类结果
	for _, lm := range localMiners {
		miner.Merge(lm)
	}
}

func (s *Server) mineScopedArchiveSamples(arc *model.LogArchive, subPath string, miner *indexer.DrainMiner, maxLinesPerFile int) {
	s.mineScopedArchiveSamplesContext(context.Background(), arc, subPath, miner, maxLinesPerFile)
}

func (s *Server) mineScopedArchiveSamplesContext(ctx context.Context, arc *model.LogArchive, subPath string, miner *indexer.DrainMiner, maxLinesPerFile int) {
	if arc == nil || arc.ExtractPath == "" || ctx.Err() != nil {
		return
	}

	var fileList []string
	var cleanups []func()

	defer func() {
		for _, cleanup := range cleanups {
			if cleanup != nil {
				cleanup()
			}
		}
	}()

	// 远程存储节点：若为远程节点，按需拉取至多 20 个具有代表性的日志文件作为 Drain 样本
	if arc.StorageNodeIP != "" && arc.StorageNodePort > 0 && arc.StorageNodeID != "manager_primary" {
		allFiles := s.getArchiveFilesContext(ctx, arc)
		cleanSub := filepath.Clean(filepath.ToSlash(subPath))
		if cleanSub == "." || cleanSub == "/" {
			cleanSub = ""
		}
		prefix := cleanSub + "/"

		var targetRemoteFiles []string
		for _, f := range allFiles {
			if f.IsDirectory || model.IsInternalIndexFile(f.RelativePath) || model.IsChatContextMedia(f.RelativePath) {
				continue
			}
			fRel := filepath.Clean(filepath.ToSlash(f.RelativePath))
			if cleanSub == "" || strings.HasPrefix(fRel, prefix) || fRel == cleanSub {
				targetRemoteFiles = append(targetRemoteFiles, f.RelativePath)
			}
			if len(targetRemoteFiles) >= 20 {
				break
			}
		}

		for _, rf := range targetRemoteFiles {
			if ctx.Err() != nil {
				return
			}
			tmpPath, _, cleanup, err := s.resolveSingleLogFile(ctx, arc, rf)
			if err == nil && tmpPath != "" {
				fileList = append(fileList, tmpPath)
				if cleanup != nil {
					cleanups = append(cleanups, cleanup)
				}
			}
		}
	} else {
		targetDir := resolveScopedLocalDir(arc.ExtractPath, subPath)
		if _, err := os.Stat(targetDir); os.IsNotExist(err) {
			return
		}

		_ = filepath.WalkDir(targetDir, func(path string, d fs.DirEntry, err error) error {
			if ctx.Err() != nil {
				return filepath.SkipAll
			}
			if err != nil || d.IsDir() {
				return nil
			}
			rel, _ := filepath.Rel(targetDir, path)
			if model.IsInternalIndexFile(rel) || model.IsChatContextMedia(rel) {
				return nil
			}
			fileList = append(fileList, path)
			return nil
		})
	}

	parallelMineFileListContext(ctx, fileList, miner, maxLinesPerFile)
}

func isEventInScope(eventFilePath, subPath string, rawFiles map[string]int64) bool {
	if subPath == "" {
		return true
	}
	slashEvent := filepath.ToSlash(eventFilePath)
	slashSub := filepath.ToSlash(subPath)

	if _, exists := rawFiles[slashEvent]; exists {
		return true
	}
	if _, exists := rawFiles[filepath.FromSlash(eventFilePath)]; exists {
		return true
	}

	cleanSub := filepath.Clean(slashSub)
	cleanEvent := filepath.Clean(slashEvent)
	if cleanEvent == cleanSub || strings.HasPrefix(cleanEvent, cleanSub+"/") {
		return true
	}

	// 容错：事件路径包含外层包裹目录
	parts := strings.Split(cleanEvent, "/")
	if len(parts) > 1 {
		strippedEvent := strings.Join(parts[1:], "/")
		if strippedEvent == cleanSub || strings.HasPrefix(strippedEvent, cleanSub+"/") {
			return true
		}
	}
	return false
}

func normalizeEventPath(eventFilePath, subPath string) string {
	if subPath == "" {
		return filepath.ToSlash(eventFilePath)
	}
	slashEvent := filepath.ToSlash(eventFilePath)
	slashSub := filepath.ToSlash(subPath)

	cleanSub := filepath.Clean(slashSub)
	cleanEvent := filepath.Clean(slashEvent)

	if strings.HasPrefix(cleanEvent, cleanSub+"/") {
		return strings.TrimPrefix(cleanEvent, cleanSub+"/")
	}

	parts := strings.Split(cleanEvent, "/")
	if len(parts) > 1 {
		strippedEvent := strings.Join(parts[1:], "/")
		if strings.HasPrefix(strippedEvent, cleanSub+"/") {
			return strings.TrimPrefix(strippedEvent, cleanSub+"/")
		}
	}

	return filepath.Base(eventFilePath)
}

var (
	reLogTimePrefix        = regexp.MustCompile(`(?i)^\[?(\d{4}[-/]\d{2}[-/]\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:[+-]\d{2}:?\d{2}|Z)?|(?:\d{2}[-/]\d{2}[ T]\d{2}:\d{2}:\d{2}(?:\.\d+)?)|(?:[A-Z][a-z]{2}\s+\d{1,2}\s+\d{2}:\d{2}:\d{2}))\]?`)
	reEmbeddedTimeISO      = regexp.MustCompile(`(?i)(\d{4}[-/]\d{2}[-/]\d{2}[ T]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:[+-]\d{2}:?\d{2}|Z)?)`)
	reEmbeddedTimeCLF      = regexp.MustCompile(`(\d{2}/[A-Za-z]{3}/\d{4}:\d{2}:\d{2}:\d{2}(?:\s+[+-]\d{4})?)`)
	reEmbeddedTimeGlog     = regexp.MustCompile(`\b[IWEF](\d{4}\s+\d{2}:\d{2}:\d{2}(?:\.\d+)?)`)
	reEmbeddedTimeSyslog   = regexp.MustCompile(`\b((?:Jan|Feb|Mar|Apr|May|Jun|Jul|Aug|Sep|Oct|Nov|Dec)\s+\d{1,2}\s+\d{2}:\d{2}:\d{2})\b`)
	reEmbeddedTimeMonthDay = regexp.MustCompile(`(\d{2}[-/]\d{2}[ T]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?)`)
)

func parseRawTimestamp(raw string) (time.Time, bool) {
	rawTS := strings.Trim(strings.TrimSpace(raw), "[]\"'()<>,;")
	rawTS = strings.Replace(rawTS, "T", " ", -1)
	rawTS = strings.Replace(rawTS, "/", "-", -1)
	if idx := strings.Index(rawTS, ","); idx > 0 && idx+1 < len(rawTS) {
		rawTS = rawTS[:idx] + "." + rawTS[idx+1:]
	}

	layouts := []string{
		"2006-01-02 15:04:05.999999999 -07:00",
		"2006-01-02 15:04:05.999999999-07:00",
		"2006-01-02 15:04:05.999999999Z07:00",
		"2006-01-02 15:04:05.999999999Z",
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05.999",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
	}
	for _, l := range layouts {
		if t, err := time.ParseInLocation(l, rawTS, time.Local); err == nil {
			return t, true
		}
	}

	clfLayouts := []string{
		"02-Jan-2006:15:04:05 -0700",
		"02-Jan-2006:15:04:05",
	}
	for _, l := range clfLayouts {
		if t, err := time.ParseInLocation(l, rawTS, time.Local); err == nil {
			return t, true
		}
	}

	monthDayLayouts := []string{
		"01-02 15:04:05.999999999",
		"01-02 15:04:05",
		"01-02 15:04",
	}
	for _, l := range monthDayLayouts {
		if t, err := time.ParseInLocation(l, rawTS, time.Local); err == nil {
			now := time.Now()
			fullT := time.Date(now.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.Local)
			return fullT, true
		}
	}

	if t, err := time.ParseInLocation("Jan _2 15:04:05", rawTS, time.Local); err == nil {
		now := time.Now()
		fullT := time.Date(now.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.Local)
		return fullT, true
	}

	glogLayouts := []string{
		"0102 15:04:05.999999",
		"0102 15:04:05",
	}
	for _, l := range glogLayouts {
		if t, err := time.ParseInLocation(l, rawTS, time.Local); err == nil {
			now := time.Now()
			fullT := time.Date(now.Year(), t.Month(), t.Day(), t.Hour(), t.Minute(), t.Second(), t.Nanosecond(), time.Local)
			return fullT, true
		}
	}

	return time.Time{}, false
}

// parseUserTimeString 解析用户前端传入的时间字符串
func parseUserTimeString(s string, isEnd bool) (time.Time, error) {
	clean := strings.TrimSpace(s)
	if clean == "" {
		return time.Time{}, nil
	}
	clean = strings.Replace(clean, "T", " ", -1)
	clean = strings.Replace(clean, "/", "-", -1)

	layouts := []string{
		"2006-01-02 15:04:05.999999999",
		"2006-01-02 15:04:05.999",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
		"2006-01-02",
	}
	for _, l := range layouts {
		if t, err := time.ParseInLocation(l, clean, time.Local); err == nil {
			if l == "2006-01-02" && isEnd {
				return t.Add(24*time.Hour - time.Nanosecond), nil
			}
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("无法识别的时间格式: %s (支持 YYYY-MM-DD HH:mm:ss)", s)
}

// extractAndParseLineTime 提取并解析单行日志中的时间戳 (支持行首及行内任意位置嵌入时间戳)
func extractAndParseLineTime(line string) (time.Time, bool) {
	s := strings.TrimSpace(line)
	if s == "" {
		return time.Time{}, false
	}
	// 1. 尝试行首前缀时间戳 (Fast Path)
	if m := reLogTimePrefix.FindStringSubmatch(s); len(m) >= 2 {
		if t, ok := parseRawTimestamp(m[1]); ok {
			return t, true
		}
	}
	// 2. 尝试行内任意标准 ISO / 年月日时间戳 (涵盖 [INFO] 2026-09-29..., JSON time 等)
	if m := reEmbeddedTimeISO.FindStringSubmatch(s); len(m) >= 2 {
		if t, ok := parseRawTimestamp(m[1]); ok {
			return t, true
		}
	}
	// 3. 尝试 Common Log Format (Nginx / Apache: 29/Sep/2026:10:00:00)
	if m := reEmbeddedTimeCLF.FindStringSubmatch(s); len(m) >= 2 {
		if t, ok := parseRawTimestamp(m[1]); ok {
			return t, true
		}
	}
	// 4. 尝试 Glog/K8s 格式 (I0929 10:00:00.123456)
	if m := reEmbeddedTimeGlog.FindStringSubmatch(s); len(m) >= 2 {
		if t, ok := parseRawTimestamp(m[1]); ok {
			return t, true
		}
	}
	// 5. 尝试标准 Syslog (Sep 29 10:00:00)
	if m := reEmbeddedTimeSyslog.FindStringSubmatch(s); len(m) >= 2 {
		if t, ok := parseRawTimestamp(m[1]); ok {
			return t, true
		}
	}
	// 6. 尝试月日格式 (09-29 10:00:00)
	if m := reEmbeddedTimeMonthDay.FindStringSubmatch(s); len(m) >= 2 {
		if t, ok := parseRawTimestamp(m[1]); ok {
			return t, true
		}
	}
	return time.Time{}, false
}

// DetectFileTimeRange 快速探测日志文件的起始时间和结束时间
func DetectFileTimeRange(fullPath string) (string, string, error) {
	f, err := os.Open(fullPath)
	if err != nil {
		return "", "", err
	}
	defer f.Close()

	var firstTime time.Time
	scanner := bufio.NewScanner(f)
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 10*1024*1024)

	scanLineLimit := 5000
	scannedLines := 0
	for scanner.Scan() {
		scannedLines++
		if t, ok := extractAndParseLineTime(scanner.Text()); ok {
			firstTime = t
			break
		}
		if scannedLines >= scanLineLimit {
			break
		}
	}

	var lastTime time.Time
	fi, _ := f.Stat()
	if fi != nil && fi.Size() > 0 {
		scanTail := func(readSize int64) bool {
			var offset int64 = 0
			if fi.Size() > readSize {
				offset = fi.Size() - readSize
			}
			_, _ = f.Seek(offset, io.SeekStart)
			tailScanner := bufio.NewScanner(f)
			tailScanner.Buffer(make([]byte, 64*1024), 10*1024*1024)
			if offset > 0 {
				tailScanner.Scan() // 跳过可能的半行
			}
			found := false
			for tailScanner.Scan() {
				if t, ok := extractAndParseLineTime(tailScanner.Text()); ok {
					lastTime = t
					found = true
				}
			}
			return found
		}

		// 默认读取末尾 512KB，若未捕获时间戳且文件较大，向前拓展到 2MB 重试
		if !scanTail(512*1024) && fi.Size() > 512*1024 {
			scanTail(2 * 1024 * 1024)
		}
	}

	if lastTime.IsZero() && !firstTime.IsZero() {
		lastTime = firstTime
	}

	firstStr := ""
	lastStr := ""
	if !firstTime.IsZero() {
		firstStr = firstTime.Format("2006-01-02 15:04:05")
	}
	if !lastTime.IsZero() {
		lastStr = lastTime.Format("2006-01-02 15:04:05")
	}
	return firstStr, lastStr, nil
}

// CompareFileTimeRanges 针对同一日志文件在两个不同时间窗口执行基准差分对比
func (s *Server) CompareFileTimeRanges(archiveID, filePath, startTimeA, endTimeA, startTimeB, endTimeB string, customProfile ...*model.ConfigDiffProfile) (*model.DiffReport, error) {
	return s.CompareFileTimeRangesWithOptions(archiveID, filePath, startTimeA, endTimeA, startTimeB, endTimeB, nil, customProfile...)
}

func (s *Server) CompareFileTimeRangesWithOptions(archiveID, filePath, startTimeA, endTimeA, startTimeB, endTimeB string, logLevels []string, customProfile ...*model.ConfigDiffProfile) (*model.DiffReport, error) {
	return s.CompareFileTimeRangesWithOptionsContext(context.Background(), archiveID, filePath, startTimeA, endTimeA, startTimeB, endTimeB, logLevels, customProfile...)
}

func (s *Server) CompareFileTimeRangesWithOptionsContext(ctx context.Context, archiveID, filePath, startTimeA, endTimeA, startTimeB, endTimeB string, logLevels []string, customProfile ...*model.ConfigDiffProfile) (*model.DiffReport, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var activeProfile *model.ConfigDiffProfile
	if len(customProfile) > 0 && customProfile[0] != nil {
		activeProfile = customProfile[0]
	}
	arc, err := s.store.GetArchive(archiveID)
	if err != nil || arc == nil {
		return nil, fmt.Errorf("日志归档包不存在: %s", archiveID)
	}
	if filePath == "" {
		return nil, fmt.Errorf("必须指定要对比的目标日志文件")
	}

	// 通过 resolveSingleLogFile 全面兼容：
	// 1. 远程 Worker 存储节点感知与按需同步
	// 2. 多层解压目录/单层包裹目录自适应穿透
	// 3. 本地解压目录生命周期自动回退与自愈
	localPath, cleanRelPath, cleanup, resolveErr := s.resolveSingleLogFile(ctx, arc, filePath)
	if resolveErr != nil {
		return nil, fmt.Errorf("目标日志文件不存在或为目录: %s (%v)", filePath, resolveErr)
	}
	if cleanup != nil {
		defer cleanup()
	}
	fullPath := localPath
	filePath = cleanRelPath

	startA, err := parseUserTimeString(startTimeA, false)
	if err != nil {
		return nil, fmt.Errorf("基准时间段 A 起始时间格式错误: %v", err)
	}
	endA, err := parseUserTimeString(endTimeA, true)
	if err != nil {
		return nil, fmt.Errorf("基准时间段 A 结束时间格式错误: %v", err)
	}
	if !startA.IsZero() && !endA.IsZero() && startA.After(endA) {
		return nil, fmt.Errorf("基准时间段 A 的起始时间不能晚于结束时间")
	}

	startB, err := parseUserTimeString(startTimeB, false)
	if err != nil {
		return nil, fmt.Errorf("待测时间段 B 起始时间格式错误: %v", err)
	}
	endB, err := parseUserTimeString(endTimeB, true)
	if err != nil {
		return nil, fmt.Errorf("待测时间段 B 结束时间格式错误: %v", err)
	}
	if !startB.IsZero() && !endB.IsZero() && startB.After(endB) {
		return nil, fmt.Errorf("待测时间段 B 的起始时间不能晚于结束时间")
	}

	if startA.IsZero() && endA.IsZero() {
		return nil, fmt.Errorf("请至少指定基准时间段 A 的起始时间或结束时间")
	}
	if startB.IsZero() && endB.IsZero() {
		return nil, fmt.Errorf("请至少指定待测时间段 B 的起始时间或结束时间")
	}

	fileName := filepath.Base(filePath)
	nameA := fmt.Sprintf("%s [%s (%s ~ %s)]", arc.Filename, fileName, startTimeA, endTimeA)
	nameB := fmt.Sprintf("%s [%s (%s ~ %s)]", arc.Filename, fileName, startTimeB, endTimeB)

	levelSet, canonicalLevels := NormalizeLogLevelSet(logLevels)

	report := &model.DiffReport{
		ArchiveIDA:     archiveID,
		ArchiveNameA:   nameA,
		ArchiveIDB:     archiveID,
		ArchiveNameB:   nameB,
		ScopeType:      "time_range",
		FilePath:       filePath,
		StartTimeA:     startTimeA,
		EndTimeA:       endTimeA,
		StartTimeB:     startTimeB,
		EndTimeB:       endTimeB,
		TotalFilesA:    1,
		TotalFilesB:    1,
		FilteredLevels: canonicalLevels,
		SeverityA:      make(map[string]int),
		SeverityB:      make(map[string]int),
		AnalyzedAt:     time.Now(),
	}

	minerA := indexer.NewDrainMiner(0.55, 4)
	minerB := indexer.NewDrainMiner(0.55, 4)
	if len(levelSet) > 0 {
		minerA.SetAllowedLevels(levelSet)
		minerB.SetAllowedLevels(levelSet)
	}

	if prepRules, pErr := s.store.ListPreprocessRules(); pErr == nil {
		var activeRules []*model.PreprocessRule
		for _, pr := range prepRules {
			if pr.Enabled {
				activeRules = append(activeRules, pr)
			}
		}
		if len(activeRules) > 0 {
			minerA.SetPreprocessRules(activeRules)
			minerB.SetPreprocessRules(activeRules)
		}
	}

	f, err := os.Open(fullPath)
	if err != nil {
		return nil, fmt.Errorf("打开日志文件失败: %v", err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	buf := make([]byte, 64*1024)
	scanner.Buffer(buf, 10*1024*1024)

	var lastTime time.Time
	var lineNum int64 = 0

	inRange := func(t, start, end time.Time) bool {
		if t.IsZero() {
			return false
		}
		if !start.IsZero() && t.Before(start) {
			return false
		}
		if !end.IsZero() && t.After(end) {
			return false
		}
		return true
	}

	// 计算两个时间窗口的最大结束时间，用于单调日志流的提前短路退出
	var maxEnd time.Time
	if !endA.IsZero() && !endB.IsZero() {
		if endA.After(endB) {
			maxEnd = endA
		} else {
			maxEnd = endB
		}
	}

	var sampleLinesA, sampleLinesB []string
	overMaxEndCount := 0
	for scanner.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		lineNum++
		line := scanner.Text()
		if t, ok := extractAndParseLineTime(line); ok {
			lastTime = t
		}

		// 单调递增时间短路：若当前时间已超过两个窗口的最大结束时间，且连续确认多行或大幅超时，直接退出
		if !maxEnd.IsZero() && !lastTime.IsZero() {
			if lastTime.After(maxEnd) {
				overMaxEndCount++
				// 若当前行时间已超出 maxEnd 达 5 分钟，或连续 50 行均超出 maxEnd，安全短路退出
				if lastTime.Sub(maxEnd) > 5*time.Minute || overMaxEndCount > 50 {
					break
				}
			} else {
				overMaxEndCount = 0
			}
		}

		if inRange(lastTime, startA, endA) {
			report.TotalLinesA++
			minerA.AddLogWithLine(line, filePath, lineNum)
			if len(sampleLinesA) < 1000 {
				sampleLinesA = append(sampleLinesA, line)
			}
		}
		if inRange(lastTime, startB, endB) {
			report.TotalLinesB++
			minerB.AddLogWithLine(line, filePath, lineNum)
			if len(sampleLinesB) < 1000 {
				sampleLinesB = append(sampleLinesB, line)
			}
		}
	}

	// 告警事件比对
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// 加载系统当前生效的误报过滤规则库
	var noiseIdx *ai.NoiseIndex
	if noiseRules, nErr := s.store.GetAINoiseRules(); nErr == nil && len(noiseRules) > 0 {
		noiseIdx = ai.NewNoiseIndex(noiseRules)
	}

	diag, _ := s.store.GetReport(archiveID)
	eventsAKeys := make(map[string]bool)
	if diag != nil {
		for _, ev := range diag.Events {
			if filepath.ToSlash(ev.FilePath) != filepath.ToSlash(filePath) {
				continue
			}
			evTime, _ := extractAndParseLineTime(ev.Timestamp)
			if evTime.IsZero() {
				evTime, _ = extractAndParseLineTime(ev.MatchedContent)
			}

			sevStr := string(ev.Severity)
			if len(levelSet) > 0 && !levelSet[strings.ToUpper(sevStr)] {
				continue
			}

			if inRange(evTime, startA, endA) {
				report.TotalEventsA++
				report.SeverityA[sevStr]++
				eventsAKeys[ev.RuleName] = true
			}
			if inRange(evTime, startB, endB) {
				report.TotalEventsB++
				report.SeverityB[sevStr]++
				if !eventsAKeys[ev.RuleName] {
					if ev.Severity == model.SeverityFatal || ev.Severity == model.SeverityCritical {
						if noiseIdx != nil {
							if hit, _ := noiseIdx.Match(filePath, ev.MatchedContent); hit {
								report.SuppressedNoises++
								continue
							}
						}
						report.NewFatalEvents = append(report.NewFatalEvents, ev)
					}
				}
			}
		}
	}

	// Drain 异质突增模式与频次暴增比对
	tplsA := minerA.GetTemplates()
	tplsB := minerB.GetTemplates()
	var suppressedTemplates int
	report.NewTemplates, report.SurgingTemplates, suppressedTemplates = compareTemplates(tplsA, tplsB, archiveID, filePath, "", noiseIdx)
	report.SuppressedNoises += suppressedTemplates

	// 时间段内运行配置推导差分比对
	report.ConfigDiff = CompareTimeRangeConfigs(sampleLinesA, sampleLinesB, activeProfile, filePath)

	diffFatal := report.SeverityB["FATAL"] - report.SeverityA["FATAL"]
	diffCritical := report.SeverityB["CRITICAL"] - report.SeverityA["CRITICAL"]
	var summary strings.Builder
	summary.WriteString(fmt.Sprintf("对比完成：在归档包 [%s] 的日志文件 [%s] 中对基准时间段 [%s ~ %s] 与待测时间段 [%s ~ %s] 执行时间段差分诊断。\n",
		arc.Filename, filePath, startTimeA, endTimeA, startTimeB, endTimeB))
	summary.WriteString(fmt.Sprintf("• 基准时间段共有 %d 行日志、%d 起检出事件；\n• 待测时间段共有 %d 行日志、%d 起检出事件。\n",
		report.TotalLinesA, report.TotalEventsA,
		report.TotalLinesB, report.TotalEventsB))

	if diffFatal > 0 || diffCritical > 0 {
		summary.WriteString(fmt.Sprintf("⚠️ 告警变化：待测时间段较基准时间段新增 %d 起致命故障 (FATAL) 与 %d 起严重事件 (CRITICAL)！\n", diffFatal, diffCritical))
	} else {
		summary.WriteString("✔ 告警变化：待测时间段未检出新增致命级别故障。\n")
	}

	if len(report.SurgingTemplates) > 0 {
		topSurge := report.SurgingTemplates[0]
		summary.WriteString(fmt.Sprintf("💥 频次暴增：检出 %d 个已有日志模式在待测时间段异常爆发（最高突增 %.1fx，如 [%s] 从 %d 次激增至 %d 次）！\n",
			len(report.SurgingTemplates), topSurge.SurgeRatio, topSurge.Pattern, topSurge.CountA, topSurge.CountB))
	}

	if len(report.NewTemplates) > 0 {
		summary.WriteString(fmt.Sprintf("🔍 突增模式：检出 %d 个仅在待测时间段中突发涌现的异质日志模式（疑似导致异常的关键特征）。\n", len(report.NewTemplates)))
	}

	if report.SuppressedNoises > 0 {
		summary.WriteString(fmt.Sprintf("🛡️ 误报免疫：误报规则库已自动过滤 %d 个已知良性干扰/假告警模式。\n", report.SuppressedNoises))
	}

	if report.ConfigDiff != nil && report.ConfigDiff.TotalDriftCount > 0 {
		if report.ConfigDiff.CriticalCount > 0 {
			summary.WriteString(fmt.Sprintf("🚨 配置高危漂移：在两时间段内逆向检出 %d 项配置参数漂移，其中包含 %d 项 CRITICAL 高危风险！",
				report.ConfigDiff.TotalDriftCount, report.ConfigDiff.CriticalCount))
		} else {
			summary.WriteString(fmt.Sprintf("⚙️ 配置参数漂移：在两时间段内逆向检出 %d 项配置参数发生变更。", report.ConfigDiff.TotalDriftCount))
		}
	}

	report.SummaryText = summary.String()
	return report, nil
}

// compareTemplates 对比两组 Drain 日志挖掘模板，提取独有新增模式 (NewTemplates) 与频次暴增模式 (SurgingTemplates)
// 支持根据已生效的误报白名单规则 (noiseIdx) 自动免疫假告警模式并累加消噪统计计数
func compareTemplates(tplsA, tplsB []model.LogTemplate, defaultArchiveID, defaultSampleFile string, extractPathB string, noiseIdx ...*ai.NoiseIndex) ([]model.LogTemplate, []model.DiffTemplateItem, int) {
	var activeNoiseIdx *ai.NoiseIndex
	if len(noiseIdx) > 0 && noiseIdx[0] != nil {
		activeNoiseIdx = noiseIdx[0]
	}

	mapA := make(map[string]model.LogTemplate, len(tplsA))
	for _, tpl := range tplsA {
		mapA[tpl.Pattern] = tpl
	}

	var newTpls []model.LogTemplate
	var surgingTpls []model.DiffTemplateItem
	var suppressedCount int

	for _, tplB := range tplsB {
		sampleFile := tplB.SampleFile
		if sampleFile == "" {
			sampleFile = defaultSampleFile
		} else if extractPathB != "" {
			if rel, err := filepath.Rel(extractPathB, sampleFile); err == nil {
				sampleFile = rel
			}
		}
		archID := tplB.ArchiveID
		if archID == "" {
			archID = defaultArchiveID
		}
		tplB.SampleFile = sampleFile
		tplB.ArchiveID = archID

		// 若配置了误报规则库索引，对假告警模式执行免疫过滤
		if activeNoiseIdx != nil {
			hitPattern, _ := activeNoiseIdx.Match(sampleFile, tplB.Pattern)
			hitSample, _ := activeNoiseIdx.Match(sampleFile, tplB.Sample)
			if hitPattern || hitSample {
				suppressedCount++
				continue
			}
		}

		tplA, existsInA := mapA[tplB.Pattern]

		if !existsInA {
			// 全新独有模式 (Zero-Shot): 若为异常级别 (WARN, ERROR, FATAL) 或频次 >= 2
			if tplB.Level == "ERROR" || tplB.Level == "FATAL" || tplB.Level == "WARN" || tplB.Count >= 2 {
				newTpls = append(newTpls, tplB)
			}
		} else {
			// 已在基准 A 中存在，检测频次暴涨
			countA := tplA.Count
			countB := tplB.Count
			if countA <= 0 {
				countA = 1
			}
			ratio := float64(countB) / float64(countA)
			diffCount := countB - countA

			isImportantLevel := tplB.Level == "ERROR" || tplB.Level == "FATAL" || tplB.Level == "WARN"
			// 判定暴增条件:
			// 1. (重要级别 或 countB >= 5) 且
			// 2. (ratio >= 2.0 且 diffCount >= 3) 或 (diffCount >= 10)
			if (isImportantLevel || countB >= 5) && ((ratio >= 2.0 && diffCount >= 3) || diffCount >= 10) {
				var badge string
				if ratio >= 10.0 || diffCount >= 100 {
					badge = fmt.Sprintf("🔴 %.1fx 极端暴增", ratio)
				} else if ratio >= 3.0 || diffCount >= 20 {
					badge = fmt.Sprintf("🟠 %.1fx 严重暴增", ratio)
				} else {
					badge = fmt.Sprintf("🟡 %.1fx 显著激增", ratio)
				}

				surgingTpls = append(surgingTpls, model.DiffTemplateItem{
					LogTemplate: tplB,
					CountA:      countA,
					CountB:      countB,
					SurgeRatio:  ratio,
					SurgeBadge:  badge,
					DiffType:    "SURGE",
				})
			}
		}
	}

	// 排序: newTpls 按频次降序
	sort.Slice(newTpls, func(i, j int) bool {
		return newTpls[i].Count > newTpls[j].Count
	})
	if len(newTpls) > 15 {
		newTpls = newTpls[:15]
	}

	// 排序: surgingTpls 优先按倍率降序，倍率相同按绝对增量降序
	sort.Slice(surgingTpls, func(i, j int) bool {
		if surgingTpls[i].SurgeRatio != surgingTpls[j].SurgeRatio {
			return surgingTpls[i].SurgeRatio > surgingTpls[j].SurgeRatio
		}
		return (surgingTpls[i].CountB - surgingTpls[i].CountA) > (surgingTpls[j].CountB - surgingTpls[j].CountA)
	})
	if len(surgingTpls) > 15 {
		surgingTpls = surgingTpls[:15]
	}

	return newTpls, surgingTpls, suppressedCount
}
