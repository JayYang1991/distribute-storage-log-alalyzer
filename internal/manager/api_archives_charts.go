package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

// executeChartForFile 统一执行单个日志文件的时序图表解析 (自动兼容远程 Worker 存储代理与本地执行)
func (s *Server) executeChartForFile(ctx context.Context, archive *model.LogArchive, rule *model.ChartScriptRule, filePath string, opts worker.ChartEngineOptions) (*model.ChartDataResponse, error) {
	if archive == nil || rule == nil || filePath == "" {
		return nil, errors.New("缺少必要的归档、规则或文件路径参数")
	}

	// 远程存储节点代理转发
	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		execPayload := worker.ChartExecReq{
			ExtractPath:          archive.ExtractPath,
			FilePath:             filePath,
			Rule:                 rule,
			TargetGroup:          opts.TargetGroup,
			StartTime:            opts.StartTime,
			EndTime:              opts.EndTime,
			MaxPoints:            opts.MaxPoints,
			BucketCount:          opts.BucketCount,
			CoreDrilldown:        opts.CoreDrilldown,
			ViewMode:             opts.ViewMode,
			MetricDimension:      opts.MetricDimension,
			DeviceExcludePattern: opts.DeviceExcludePattern,
			DeviceIncludePattern: opts.DeviceIncludePattern,
		}
		payloadBytes, err := json.Marshal(execPayload)
		if err != nil {
			return nil, err
		}
		url := fmt.Sprintf("http://%s:%d/api/worker/chart/execute", archive.StorageNodeIP, archive.StorageNodePort)
		postReq, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(payloadBytes))
		if err != nil {
			return nil, err
		}
		postReq.Header.Set("Content-Type", "application/json")
		postReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		postResp, err := s.httpClient.Do(postReq)
		if err != nil {
			return nil, fmt.Errorf("业务节点连接失败: %w", err)
		}
		defer postResp.Body.Close()
		if postResp.StatusCode != http.StatusOK {
			body, _ := io.ReadAll(postResp.Body)
			return nil, fmt.Errorf("worker 状态码 %d: %s", postResp.StatusCode, string(body))
		}
		var remoteResp model.ChartDataResponse
		if err := json.NewDecoder(postResp.Body).Decode(&remoteResp); err != nil {
			return nil, err
		}
		return &remoteResp, nil
	}

	// 本地执行 (单节点或本地存储模式)
	fullPath := filepath.Join(archive.ExtractPath, filePath)
	if !model.IsSafeSubpath(archive.ExtractPath, fullPath) {
		return nil, errors.New("非法文件路径")
	}

	engine := worker.NewChartEngine()
	return engine.ExecuteScriptWithOptions(ctx, rule, fullPath, opts)
}

var meaningfulNodeNameRe = regexp.MustCompile(`(?i)(?:^|/)(node[-_]?\d+|host[-_]?\d+|osd[._]?\d+|server[-_]?\d+|\d{1,3}(?:\.\d{1,3}){3}[^/]*)`)

// extractMeaningfulNodeName 从单个相对路径中推断有意义的节点名称
func extractMeaningfulNodeName(relPath string) string {
	norm := filepath.ToSlash(relPath)
	if m := meaningfulNodeNameRe.FindStringSubmatch(norm); len(m) > 1 {
		return m[1]
	}
	dir := filepath.Dir(norm)
	if dir != "." && dir != "/" && dir != "" {
		parts := strings.Split(dir, "/")
		for i := len(parts) - 1; i >= 0; i-- {
			p := parts[i]
			if p == "" || p == "." {
				continue
			}
			lower := strings.ToLower(p)
			if lower != "var" && lower != "etc" && lower != "usr" && lower != "tmp" && lower != "log" && lower != "logs" {
				return p
			}
		}
	}
	base := filepath.Base(norm)
	if base != "" && base != "." {
		return strings.TrimSuffix(base, filepath.Ext(base))
	}
	return "单机/默认节点"
}

// InferDivergentNodeNames 计算一组文件路径中最开始不一样的那一级目录作为节点名称
func InferDivergentNodeNames(paths []string) map[string]string {
	result := make(map[string]string, len(paths))
	if len(paths) == 0 {
		return result
	}
	if len(paths) == 1 {
		result[paths[0]] = extractMeaningfulNodeName(paths[0])
		return result
	}

	type pathDirs struct {
		raw  string
		dirs []string
	}
	parsed := make([]pathDirs, len(paths))
	maxDepth := 0
	for i, p := range paths {
		norm := filepath.ToSlash(p)
		dir := filepath.Dir(norm)
		var dirs []string
		if dir != "." && dir != "/" && dir != "" {
			dirs = strings.Split(dir, "/")
		}
		parsed[i] = pathDirs{raw: p, dirs: dirs}
		if len(dirs) > maxDepth {
			maxDepth = len(dirs)
		}
	}

	// 逐层扫描，寻找最开始出现不同目录名的层级
	divergentLevel := -1
	for lvl := 0; lvl < maxDepth; lvl++ {
		seen := make(map[string]bool)
		hasMissing := false
		for _, pd := range parsed {
			if lvl < len(pd.dirs) {
				seen[pd.dirs[lvl]] = true
			} else {
				hasMissing = true
			}
		}
		// 若当前层级出现了多个不同目录名，或者有些路径在此层已终止而有些还有更深目录 -> 当前层级为最开始不一样的目录层级
		if len(seen) > 1 || (len(seen) == 1 && hasMissing) {
			divergentLevel = lvl
			break
		}
	}

	for _, pd := range parsed {
		if divergentLevel >= 0 && divergentLevel < len(pd.dirs) {
			result[pd.raw] = pd.dirs[divergentLevel]
		} else {
			result[pd.raw] = extractMeaningfulNodeName(pd.raw)
		}
	}
	return result
}

// detectArchiveAvailableCharts 嗅探归档包内所有匹配的时序/火焰图表文件，按图表类型聚类并提取多节点分布
func (s *Server) detectArchiveAvailableCharts(archive *model.LogArchive) (*model.AvailableChartsResponse, error) {
	if archive == nil {
		return nil, errors.New("archive is nil")
	}

	files := s.getArchiveFiles(archive)
	return s.detectArchiveChartsFromFiles(archive, files)
}

func (s *Server) detectArchiveChartsFromFiles(archive *model.LogArchive, files []*model.LogFileItem) (*model.AvailableChartsResponse, error) {
	if files == nil {
		files = []*model.LogFileItem{}
	}

	rules, err := s.store.ListChartScripts()
	if err != nil {
		rules = []*model.ChartScriptRule{}
	}

	// 缓存预编译正则
	type compiledRule struct {
		rule  *model.ChartScriptRule
		regex *regexp.Regexp
	}
	var cRules []compiledRule
	for _, r := range rules {
		if !r.Enabled {
			continue
		}
		pat := strings.TrimSpace(r.FilePattern)
		if pat == "" {
			continue
		}
		cr := compiledRule{rule: r}
		if reg, err := regexp.Compile(pat); err == nil {
			cr.regex = reg
		}
		cRules = append(cRules, cr)
	}

	formatSize := func(b int64) string {
		if b < 1024 {
			return fmt.Sprintf("%d B", b)
		} else if b < 1024*1024 {
			return fmt.Sprintf("%.1f KB", float64(b)/1024)
		} else if b < 1024*1024*1024 {
			return fmt.Sprintf("%.1f MB", float64(b)/(1024*1024))
		}
		return fmt.Sprintf("%.2f GB", float64(b)/(1024*1024*1024))
	}

	enrichCategoryAndMeta := func(rule *model.ChartScriptRule) (cat, label, icon, viewMode string, tags, options []string) {
		idLower := strings.ToLower(rule.ID)
		nameLower := strings.ToLower(rule.Name)
		inter := strings.ToLower(rule.Interpreter)

		if strings.Contains(idLower, "iostat") || strings.Contains(nameLower, "iostat") || strings.Contains(inter, "iostat") {
			return "disk", "磁盘 I/O", "💽", "line",
				[]string{"%util", "r_await", "w_await", "IOPS", "aqu-sz"},
				[]string{"%util", "w_await", "r_await", "r/s", "w/s", "rkB/s", "wkB/s"}
		}
		if strings.Contains(idLower, "vmstat") || strings.Contains(nameLower, "vmstat") || strings.Contains(inter, "vmstat") {
			return "cpu", "CPU 与负载", "⚡", "line",
				[]string{"cpu_util", "run_queue", "free_mem", "context_switch", "iowait"},
				[]string{"cpu_util", "us", "sy", "wa", "r", "free_mb", "cs", "in"}
		}
		if strings.Contains(idLower, "mpstat") || strings.Contains(nameLower, "mpstat") || strings.Contains(inter, "mpstat") {
			return "cpu", "CPU 与负载", "⚡", "heatmap",
				[]string{"%usr", "%sys", "%iowait", "多核时序热力图"},
				[]string{"%usr", "%sys", "%iowait", "%soft", "%util"}
		}
		if strings.Contains(idLower, "sar_dev") || strings.Contains(nameLower, "sar") || strings.Contains(inter, "sar_dev") {
			return "network", "网络流量", "🌐", "line",
				[]string{"rxkB/s", "txkB/s", "rxpck/s", "txpck/s", "drop/err"},
				[]string{"rxkB/s", "txkB/s", "rxpck/s", "txpck/s", "%ifutil"}
		}
		if strings.Contains(idLower, "meminfo") || strings.Contains(nameLower, "meminfo") || strings.Contains(inter, "meminfo") {
			return "memory", "内存全景", "🧠", "line",
				[]string{"MemAvailable", "MemFree", "Dirty", "Slab", "AnonPages"},
				[]string{"MemAvailable", "MemFree", "Dirty", "Slab"}
		}
		if strings.Contains(idLower, "buddyinfo") || strings.Contains(nameLower, "buddyinfo") || strings.Contains(inter, "buddyinfo") {
			return "memory", "内存全景", "🧠", "line",
				[]string{"碎片化比率", "Order 0~10", "高阶空闲"},
				[]string{"碎片化比率", "Order 0", "Order 10"}
		}
		if strings.Contains(idLower, "interrupt") || strings.Contains(nameLower, "interrupt") || strings.Contains(inter, "interrupt") {
			return "interrupts", "中断调度", "🔀", "line",
				[]string{"IRQs/s", "IPI核间", "LOC时钟", "网卡中断"},
				[]string{"总中断速率", "LOC", "RES"}
		}
		if strings.Contains(idLower, "perf") || strings.Contains(nameLower, "perf") || strings.Contains(inter, "perf") {
			return "perf", "性能火焰图", "🔥", "flamegraph",
				[]string{"调用栈火焰图", "热点函数", "内核符号"},
				[]string{"总采样占比"}
		}
		if strings.Contains(idLower, "pump") || strings.Contains(nameLower, "pump") || strings.Contains(inter, "pump") {
			return "pump", "业务打点", "📊", "line",
				[]string{"时延打点", "QPS吞吐", "聚类分组"},
				[]string{"延时均值", "打点QPS"}
		}
		if strings.Contains(idLower, "ipcs") || strings.Contains(nameLower, "ipcs") || strings.Contains(inter, "ipcs") {
			return "system", "进程间通信", "📦", "line",
				[]string{"共享内存", "信号量", "消息队列"},
				[]string{"共享内存字节", "信号量集"}
		}
		return "custom", "自定义分析", "📈", "line",
			[]string{"自定义指标"},
			[]string{"默认指标"}
	}

	var matchedItems []model.AvailableChartItem
	categoryCounts := make(map[string]int)

	for _, f := range files {
		if f.IsDirectory || f.Size == 0 || model.IsInternalIndexFile(f.RelativePath) || model.IsChatContextMedia(f.RelativePath) {
			continue
		}
		fileName := filepath.Base(f.RelativePath)

		for _, cr := range cRules {
			isMatched := false
			if cr.regex != nil {
				if cr.regex.MatchString(f.RelativePath) || cr.regex.MatchString(fileName) {
					isMatched = true
				}
			}
			if !isMatched {
				if m, _ := filepath.Match(cr.rule.FilePattern, fileName); m {
					isMatched = true
				}
			}

			if isMatched {
				host := extractMeaningfulNodeName(f.RelativePath)

				cat, label, icon, viewMode, tags, _ := enrichCategoryAndMeta(cr.rule)
				categoryCounts[cat]++

				matchedItems = append(matchedItems, model.AvailableChartItem{
					FileRelativePath:  f.RelativePath,
					FileName:          fileName,
					FileSize:          f.Size,
					FileSizeFormatted: formatSize(f.Size),
					HostOrNode:        host,
					RuleID:            cr.rule.ID,
					RuleName:          cr.rule.Name,
					Category:          cat,
					CategoryLabel:     label,
					CategoryIcon:      icon,
					Interpreter:       cr.rule.Interpreter,
					ViewMode:          viewMode,
					Description:       cr.rule.Description,
					MetricTags:        tags,
				})
			}
		}
	}

	// 聚类为 ChartFamily
	familyMap := make(map[string]*model.ChartFamily)
	for _, item := range matchedItems {
		fam, ok := familyMap[item.RuleID]
		if !ok {
			var targetRule *model.ChartScriptRule
			for _, cr := range cRules {
				if cr.rule.ID == item.RuleID {
					targetRule = cr.rule
					break
				}
			}
			_, _, _, _, _, options := enrichCategoryAndMeta(targetRule)
			fam = &model.ChartFamily{
				FamilyID:       "family_" + item.RuleID,
				RuleID:         item.RuleID,
				RuleName:       item.RuleName,
				Category:       item.Category,
				CategoryLabel:  item.CategoryLabel,
				CategoryIcon:   item.CategoryIcon,
				ViewMode:       item.ViewMode,
				SupportedModes: []string{"overlay", "delta"},
				MetricOptions:  options,
				CompareEnabled: targetRule != nil && targetRule.EnableCompare,
				NodeItems:      []model.AvailableChartItem{},
			}
			familyMap[item.RuleID] = fam
		}
		fam.NodeItems = append(fam.NodeItems, item)
	}

	var families []model.ChartFamily
	nodeSet := make(map[string]bool)
	chartNodeMap := make(map[string]string)

	for _, fam := range familyMap {
		var famPaths []string
		for _, ni := range fam.NodeItems {
			famPaths = append(famPaths, ni.FileRelativePath)
		}
		divergentNames := InferDivergentNodeNames(famPaths)
		nodeDedup := make(map[string]bool)
		for idx := range fam.NodeItems {
			path := fam.NodeItems[idx].FileRelativePath
			if name, ok := divergentNames[path]; ok && name != "" {
				fam.NodeItems[idx].HostOrNode = name
			}
			chartNodeMap[fam.RuleID+"#"+path] = fam.NodeItems[idx].HostOrNode
			nodeDedup[fam.NodeItems[idx].HostOrNode] = true
			nodeSet[fam.NodeItems[idx].HostOrNode] = true
		}
		fam.NodeCount = len(nodeDedup)
		families = append(families, *fam)
	}

	// 同步更新 matchedItems 里的 HostOrNode
	for i := range matchedItems {
		key := matchedItems[i].RuleID + "#" + matchedItems[i].FileRelativePath
		if n, ok := chartNodeMap[key]; ok {
			matchedItems[i].HostOrNode = n
		}
	}

	// 排序 families：覆盖节点数降序，相同按规则名称升序
	sort.Slice(families, func(i, j int) bool {
		if families[i].NodeCount != families[j].NodeCount {
			return families[i].NodeCount > families[j].NodeCount
		}
		return families[i].RuleName < families[j].RuleName
	})

	var nodes []string
	for n := range nodeSet {
		nodes = append(nodes, n)
	}
	sort.Strings(nodes)

	catLabelMap := map[string]struct{ label, icon string }{
		"disk":       {"磁盘 I/O", "💽"},
		"cpu":        {"CPU 与负载", "⚡"},
		"memory":     {"内存全景", "🧠"},
		"network":    {"网络流量", "🌐"},
		"interrupts": {"中断调度", "🔀"},
		"perf":       {"性能火焰图", "🔥"},
		"pump":       {"业务打点", "📊"},
		"system":     {"进程间通信", "📦"},
		"custom":     {"自定义分析", "📈"},
	}

	var categories []model.ChartCategoryCount
	for k, count := range categoryCounts {
		meta := catLabelMap[k]
		if meta.label == "" {
			meta.label = k
			meta.icon = "📈"
		}
		categories = append(categories, model.ChartCategoryCount{
			Key:   k,
			Label: meta.label,
			Icon:  meta.icon,
			Count: count,
		})
	}
	sort.Slice(categories, func(i, j int) bool {
		return categories[i].Count > categories[j].Count
	})

	resp := &model.AvailableChartsResponse{
		ArchiveID:   archive.ID,
		ArchiveName: archive.Filename,
		TotalCharts: len(matchedItems),
		Categories:  categories,
		Nodes:       nodes,
		Families:    families,
		Charts:      matchedItems,
	}

	return resp, nil
}

// asyncPrewarmAvailableCharts 在用户浏览图表大厅时，后台无感预热高频/PUMP时序解析缓存
func (s *Server) asyncPrewarmAvailableCharts(archive *model.LogArchive, charts []model.AvailableChartItem) {
	if archive == nil || len(charts) == 0 {
		return
	}
	// 针对 pump 业务打点等高开销时序文件进行 JIT 预热
	var targetCharts []model.AvailableChartItem
	for _, c := range charts {
		if c.Category == "pump" || strings.Contains(strings.ToLower(c.RuleID), "pump") || strings.Contains(strings.ToLower(c.Interpreter), "pump") {
			targetCharts = append(targetCharts, c)
		}
	}
	if len(targetCharts) == 0 {
		return
	}

	engine := worker.NewChartEngine()
	for _, item := range targetCharts {
		rule, err := s.store.GetChartScript(item.RuleID)
		if err != nil || rule == nil || !rule.Enabled {
			continue
		}
		fullPath := filepath.Join(archive.ExtractPath, item.FileRelativePath)
		if !model.IsSafeSubpath(archive.ExtractPath, fullPath) {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		_, _ = engine.ExecuteScriptWithOptions(ctx, rule, fullPath, worker.ChartEngineOptions{
			TargetGroup: "__all__",
			MaxPoints:   1500,
			BucketCount: 1000,
			ViewMode:    "",
		})
		cancel()
	}
}

// handleChartCompare 多节点跨机时序性能共图对比与基线偏差分析
func (s *Server) handleChartCompare(w http.ResponseWriter, r *http.Request, archive *model.LogArchive) {
	if r.Method != http.MethodPost {
		http.Error(w, "仅支持 POST 方法", http.StatusMethodNotAllowed)
		return
	}

	var req model.ChartCompareRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "请求解析失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	if req.RuleID == "" || len(req.FilePaths) == 0 {
		http.Error(w, "缺少必要的 rule_id 或 file_paths", http.StatusBadRequest)
		return
	}

	rule, err := s.store.GetChartScript(req.RuleID)
	if err != nil || rule == nil {
		http.Error(w, "未找到指定的图表解析规则", http.StatusNotFound)
		return
	}
	if !rule.Enabled {
		http.Error(w, "图表解析规则已被禁用", http.StatusBadRequest)
		return
	}
	if !rule.EnableCompare {
		http.Error(w, fmt.Sprintf("图表规则「%s」未开启跨节点共图对比功能", rule.Name), http.StatusBadRequest)
		return
	}

	type nodeParseResult struct {
		filePath string
		nodeName string
		chart    *model.ChartDataResponse
		err      error
	}

	results := make([]nodeParseResult, len(req.FilePaths))
	var wg sync.WaitGroup

	divergentMap := InferDivergentNodeNames(req.FilePaths)
	inferNodeFromPath := func(idx int, p string) string {
		if idx < len(req.Nodes) && req.Nodes[idx] != "" {
			return req.Nodes[idx]
		}
		if name, ok := divergentMap[p]; ok && name != "" {
			return name
		}
		return fmt.Sprintf("节点 %d", idx+1)
	}

	maxPoints := req.MaxPoints
	if maxPoints <= 0 {
		maxPoints = 1200
	}

	targetMetrics := []string{}
	if len(req.Metrics) > 0 {
		for _, m := range req.Metrics {
			m = strings.TrimSpace(m)
			if m != "" {
				targetMetrics = append(targetMetrics, m)
			}
		}
	} else if strings.TrimSpace(req.Metric) != "" {
		targetMetrics = append(targetMetrics, strings.TrimSpace(req.Metric))
	}

	for i, fp := range req.FilePaths {
		wg.Add(1)
		go func(idx int, path string) {
			defer wg.Done()
			nodeName := inferNodeFromPath(idx, path)
			opts := worker.ChartEngineOptions{
				StartTime:   req.StartTime,
				EndTime:     req.EndTime,
				MaxPoints:   maxPoints,
				TargetGroup: "__all__",
				ViewMode:    "line",
			}
			chartData, err := s.executeChartForFile(r.Context(), archive, rule, path, opts)
			results[idx] = nodeParseResult{
				filePath: path,
				nodeName: nodeName,
				chart:    chartData,
				err:      err,
			}
		}(i, fp)
	}
	wg.Wait()

	var validResults []nodeParseResult
	var orderedGroups []model.ChartGroupMeta
	groupSeen := make(map[string]bool)
	groupMetricsMap := make(map[string][]string)
	metricLabelsMap := make(map[string]string)
	groupMetricSeen := make(map[string]map[string]bool)
	availableMetricsMap := make(map[string]bool)
	availableDevicesMap := make(map[string]bool)

	for _, res := range results {
		if res.err == nil && res.chart != nil {
			validResults = append(validResults, res)
			for _, grp := range res.chart.Groups {
				if grp.Name != "" && !groupSeen[grp.Name] {
					groupSeen[grp.Name] = true
					orderedGroups = append(orderedGroups, grp)
				}
			}
			for _, s := range res.chart.Series {
				grpName := s.Group
				if grpName == "" && len(res.chart.Groups) > 0 {
					grpName = res.chart.Groups[0].Name
				}
				mKey := s.Metric
				if mKey == "" {
					mKey = s.Name
				}
				if mKey != "" {
					availableMetricsMap[mKey] = true
					if _, exists := metricLabelsMap[mKey]; !exists && s.Name != "" {
						metricLabelsMap[mKey] = s.Name
					}
					if grpName != "" {
						if groupMetricSeen[grpName] == nil {
							groupMetricSeen[grpName] = make(map[string]bool)
						}
						if !groupMetricSeen[grpName][mKey] {
							groupMetricSeen[grpName][mKey] = true
							groupMetricsMap[grpName] = append(groupMetricsMap[grpName], mKey)
						}
					}
				}
				if s.Target != "" && !strings.EqualFold(s.Target, "baseline") && !strings.EqualFold(s.Target, "all") && !strings.Contains(s.Target, " ") {
					availableDevicesMap[s.Target] = true
				}
			}
		}
	}

	if len(validResults) == 0 {
		var firstErr string
		for _, res := range results {
			if res.err != nil {
				firstErr = res.err.Error()
				break
			}
		}
		http.Error(w, "多节点解析全部失败: "+firstErr, http.StatusInternalServerError)
		return
	}

	// 确定当前生效的指标分组 (优先使用请求指定的 TargetGroup，默认取第 1 个分组)
	effectiveGroup := strings.TrimSpace(req.TargetGroup)
	if effectiveGroup == "" || !groupSeen[effectiveGroup] {
		if len(orderedGroups) > 0 {
			effectiveGroup = orderedGroups[0].Name
		}
	}

	// 若未显式传入 metrics，优先选取当前分组下的前 1~4 个指标
	if len(targetMetrics) == 0 {
		if effectiveGroup != "" && len(groupMetricsMap[effectiveGroup]) > 0 {
			for idx, m := range groupMetricsMap[effectiveGroup] {
				if idx >= 4 {
					break
				}
				targetMetrics = append(targetMetrics, m)
			}
		} else if len(validResults[0].chart.Series) > 0 {
			m := validResults[0].chart.Series[0].Metric
			if m == "" {
				m = validResults[0].chart.Series[0].Name
			}
			targetMetrics = append(targetMetrics, m)
		} else {
			targetMetrics = append(targetMetrics, "default")
		}
	}

	// 1. 构建时间轴对齐网格与分桶 (Peak-Preserving Bucketing)
	timeSet := make(map[string]bool)
	for _, res := range validResults {
		if res.chart.XAxis.Data != nil {
			for _, t := range res.chart.XAxis.Data {
				timeSet[t] = true
			}
		}
	}

	var allTimestamps []string
	for t := range timeSet {
		allTimestamps = append(allTimestamps, t)
	}
	sort.Strings(allTimestamps)

	var unifiedTimestamps []string
	type bucketRange struct {
		startIdx int
		endIdx   int
	}
	var buckets []bucketRange

	if len(allTimestamps) > maxPoints {
		step := float64(len(allTimestamps)) / float64(maxPoints)
		buckets = make([]bucketRange, maxPoints)
		unifiedTimestamps = make([]string, maxPoints)
		for i := 0; i < maxPoints; i++ {
			s := int(float64(i) * step)
			e := int(float64(i+1) * step)
			if e > len(allTimestamps) {
				e = len(allTimestamps)
			}
			if s >= len(allTimestamps) {
				s = len(allTimestamps) - 1
			}
			buckets[i] = bucketRange{startIdx: s, endIdx: e}
			unifiedTimestamps[i] = allTimestamps[s]
		}
	} else {
		unifiedTimestamps = allTimestamps
		buckets = make([]bucketRange, len(allTimestamps))
		for i := range allTimestamps {
			buckets[i] = bucketRange{startIdx: i, endIdx: i + 1}
		}
	}

	timeToBucket := make(map[string]int, len(allTimestamps))
	for bIdx, b := range buckets {
		for i := b.startIdx; i < b.endIdx; i++ {
			timeToBucket[allTimestamps[i]] = bIdx
		}
	}

	// 2. 针对勾选的每个指标，分别构建多节点折线图组 (MetricCompareGroup)
	var metricCharts []model.MetricCompareGroup

	for _, curMetric := range targetMetrics {
		var curSeries []model.ChartSeries
		curUnit := ""

		for _, res := range validResults {
			var matchedSeries *model.ChartSeries

			// 筛选候选系列：若指定了 TargetDevice，优先筛选对应设备的系列
			candidateSeries := res.chart.Series
			if req.TargetDevice != "" {
				var devSeries []model.ChartSeries
				for _, s := range res.chart.Series {
					if strings.EqualFold(s.Target, req.TargetDevice) {
						devSeries = append(devSeries, s)
					}
				}
				if len(devSeries) > 0 {
					candidateSeries = devSeries
				}
			}

			// 第 1 轮：优先在 effectiveGroup 下严格匹配 Metric 或 Name
			if effectiveGroup != "" {
				for _, s := range candidateSeries {
					if strings.EqualFold(s.Group, effectiveGroup) {
						if strings.EqualFold(s.Metric, curMetric) || strings.EqualFold(s.Name, curMetric) {
							matchedSeries = &s
							break
						}
					}
				}
			}

			// 第 2 轮：跨分组严格匹配 Metric 或 Name
			if matchedSeries == nil {
				for _, s := range candidateSeries {
					if strings.EqualFold(s.Metric, curMetric) || strings.EqualFold(s.Name, curMetric) {
						matchedSeries = &s
						break
					}
				}
			}

			// 第 3 轮：在 effectiveGroup 下包含匹配
			if matchedSeries == nil && effectiveGroup != "" {
				for _, s := range candidateSeries {
					if strings.EqualFold(s.Group, effectiveGroup) {
						if strings.Contains(strings.ToLower(s.Name), strings.ToLower(curMetric)) ||
							(s.Metric != "" && strings.Contains(strings.ToLower(curMetric), strings.ToLower(s.Metric))) {
							matchedSeries = &s
							break
						}
					}
				}
			}

			// 第 4 轮：全局包含匹配
			if matchedSeries == nil {
				for _, s := range candidateSeries {
					if strings.Contains(strings.ToLower(s.Name), strings.ToLower(curMetric)) ||
						(s.Metric != "" && strings.Contains(strings.ToLower(curMetric), strings.ToLower(s.Metric))) {
						matchedSeries = &s
						break
					}
				}
			}

			// 第 5 轮：兜底匹配
			if matchedSeries == nil && len(candidateSeries) > 0 && len(targetMetrics) == 1 {
				matchedSeries = &candidateSeries[0]
			}

			if matchedSeries == nil {
				continue
			}

			if curUnit == "" && matchedSeries.Unit != "" {
				curUnit = matchedSeries.Unit
			}

			alignedVals := make([]float64, len(unifiedTimestamps))
			alignedLines := make([]int, len(unifiedTimestamps))
			hasBucketVal := make([]bool, len(unifiedTimestamps))
			srcTimes := res.chart.XAxis.Data
			srcLines := matchedSeries.LineNumbers
			if len(srcLines) == 0 {
				srcLines = res.chart.XAxis.LineNumbers
			}

			for srcIdx, t := range srcTimes {
				if bIdx, ok := timeToBucket[t]; ok {
					if srcIdx < len(matchedSeries.Data) {
						v := matchedSeries.Data[srcIdx]
						// 桶内保留峰值 (Peak-preserving: 最大值)
						if !hasBucketVal[bIdx] || v > alignedVals[bIdx] {
							alignedVals[bIdx] = v
							if srcIdx < len(srcLines) {
								alignedLines[bIdx] = srcLines[srcIdx]
							}
							hasBucketVal[bIdx] = true
						}
					}
				}
			}

			var lastVal float64
			var lastLine int
			for i := 0; i < len(unifiedTimestamps); i++ {
				if hasBucketVal[i] {
					lastVal = alignedVals[i]
					lastLine = alignedLines[i]
				} else {
					alignedVals[i] = lastVal
					alignedLines[i] = lastLine
				}
			}

			seriesName := fmt.Sprintf("[%s] %s", res.nodeName, matchedSeries.Name)
			curSeries = append(curSeries, model.ChartSeries{
				Name:        seriesName,
				Metric:      curMetric,
				Group:       "多节点对比",
				Target:      res.nodeName,
				Unit:        matchedSeries.Unit,
				ChartType:   "line",
				Tags:        map[string]string{"node": res.nodeName, "file": res.filePath, "metric": curMetric},
				Data:        alignedVals,
				LineNumbers: alignedLines,
			})
		}

		if len(curSeries) > 0 {
			metricCharts = append(metricCharts, model.MetricCompareGroup{
				Metric: curMetric,
				Unit:   curUnit,
				Series: curSeries,
			})
		}
	}

	// 兼容原单系列输出 (使用首个指标的系列)
	var alignedSeries []model.ChartSeries
	var primaryUnit string
	primaryMetric := targetMetrics[0]
	if len(metricCharts) > 0 {
		alignedSeries = metricCharts[0].Series
		primaryUnit = metricCharts[0].Unit
		primaryMetric = metricCharts[0].Metric
	}

	// 3. 计算首指标集群基线与偏斜度 (兼容保留)
	baselineVals := make([]float64, len(unifiedTimestamps))
	for tIdx := range unifiedTimestamps {
		var slotVals []float64
		for _, s := range alignedSeries {
			if tIdx < len(s.Data) {
				slotVals = append(slotVals, s.Data[tIdx])
			}
		}
		if len(slotVals) > 0 {
			sort.Float64s(slotVals)
			mid := len(slotVals) / 2
			if len(slotVals)%2 == 0 {
				baselineVals[tIdx] = (slotVals[mid-1] + slotVals[mid]) / 2.0
			} else {
				baselineVals[tIdx] = slotVals[mid]
			}
		}
	}

	baselineSeries := &model.ChartSeries{
		Name:      fmt.Sprintf("[集群基线中位数] %s", primaryMetric),
		Metric:    primaryMetric,
		Group:     "集群基线",
		Target:    "baseline",
		Unit:      primaryUnit,
		ChartType: "line",
		Data:      baselineVals,
	}

	var nodeSkews []model.NodeComparisonSkew
	for _, s := range alignedSeries {
		nodeName := s.Tags["node"]
		var sumVal, peakVal float64
		for _, v := range s.Data {
			sumVal += v
			if v > peakVal {
				peakVal = v
			}
		}
		avgVal := 0.0
		if len(s.Data) > 0 {
			avgVal = sumVal / float64(len(s.Data))
		}
		nodeSkews = append(nodeSkews, model.NodeComparisonSkew{
			Node:      nodeName,
			PeakValue: math.Round(peakVal*100) / 100,
			AvgValue:  math.Round(avgVal*100) / 100,
		})
	}

	var deltaSeries []model.ChartSeries
	for _, s := range alignedSeries {
		nodeName := s.Tags["node"]
		deltaVals := make([]float64, len(unifiedTimestamps))
		for idx, v := range s.Data {
			deltaVals[idx] = math.Round((v-baselineVals[idx])*100) / 100
		}
		deltaSeries = append(deltaSeries, model.ChartSeries{
			Name:        fmt.Sprintf("[%s] 相对基线偏差 Δ", nodeName),
			Metric:      primaryMetric,
			Group:       "相对偏差",
			Target:      nodeName,
			Unit:        primaryUnit,
			ChartType:   "line",
			Tags:        s.Tags,
			Data:        deltaVals,
			LineNumbers: s.LineNumbers,
		})
	}

	var availableMetrics []string
	for m := range availableMetricsMap {
		availableMetrics = append(availableMetrics, m)
	}
	sort.Strings(availableMetrics)

	var availableDevices []string
	for d := range availableDevicesMap {
		availableDevices = append(availableDevices, d)
	}
	sort.Strings(availableDevices)

	response := &model.MultiNodeChartResponse{
		Title:            fmt.Sprintf("多节点 %s 性能共图对比 (%d 节点)", primaryMetric, len(validResults)),
		Metric:           primaryMetric,
		Metrics:          targetMetrics,
		Unit:             primaryUnit,
		XAxis:            model.ChartXAxis{Label: "采集时间", Type: "time", Data: unifiedTimestamps},
		Series:           alignedSeries,
		MetricCharts:     metricCharts,
		BaselineSeries:   baselineSeries,
		DeltaSeries:      deltaSeries,
		NodeSkews:        nodeSkews,
		Groups:           orderedGroups,
		TargetGroup:      effectiveGroup,
		GroupMetrics:     groupMetricsMap,
		MetricLabels:     metricLabelsMap,
		AvailableMetrics: availableMetrics,
		AvailableDevices: availableDevices,
		Downsampled:      len(unifiedTimestamps) < len(timeSet),
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(response)
}

// detectArchiveGlobalTimeRange 探测全量日志包的时间跨度，优先提取规则匹配报告事件的最早/最晚时间，并融合日志文件物理时间
func (s *Server) detectArchiveGlobalTimeRange(ctx context.Context, archive *model.LogArchive) (string, string, error) {
	if archive == nil {
		return "", "", errors.New("归档不存在")
	}

	var minTime, maxTime string

	// 1. 尝试从已扫描生成的诊断报告中提取所有异常事件的时间跨度
	if rep, err := s.store.GetReport(archive.ID); err == nil && rep != nil && len(rep.Events) > 0 {
		for _, ev := range rep.Events {
			ts := strings.TrimSpace(ev.Timestamp)
			if ts == "" {
				continue
			}
			if minTime == "" || ts < minTime {
				minTime = ts
			}
			if maxTime == "" || ts > maxTime {
				maxTime = ts
			}
		}
	}

	// 2. 尝试从解压物理文件快速探测日志首末时间
	files := s.getArchiveFiles(archive)
	if len(files) > 0 {
		count := 0
		for _, f := range files {
			if f.IsDirectory {
				continue
			}
			lower := strings.ToLower(f.RelativePath)
			if strings.HasSuffix(lower, ".log") || strings.HasSuffix(lower, ".txt") || strings.Contains(lower, "log") {
				localPath, _, cleanup, rErr := s.resolveSingleLogFile(ctx, archive, f.RelativePath)
				if rErr == nil {
					sTime, eTime, dErr := DetectFileTimeRange(localPath)
					if cleanup != nil {
						cleanup()
					}
					if dErr == nil {
						if sTime != "" && (minTime == "" || sTime < minTime) {
							minTime = sTime
						}
						if eTime != "" && (maxTime == "" || eTime > maxTime) {
							maxTime = eTime
						}
					}
				}
				count++
				if count >= 15 {
					break
				}
			}
		}
	}

	return minTime, maxTime, nil
}
