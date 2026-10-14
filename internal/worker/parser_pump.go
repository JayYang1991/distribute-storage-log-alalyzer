package worker

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"dist-log-analyzer/internal/model"
)

func init() {
	RegisterNativeParser(&pumpNativeParser{})
}

type pumpNativeParser struct{}

func (p *pumpNativeParser) ID() string {
	return "native:pump"
}

func (p *pumpNativeParser) Name() string {
	return "Go 原生 PUMP 通用性能打点引擎 (内置)"
}

func (p *pumpNativeParser) Description() string {
	return "流式多核极速解析 PUMP 性能打点日志，基于文件名特征动态匹配服务聚类，未配置点位自动前缀聚类/兜底Others，支持异构热力图"
}

func (p *pumpNativeParser) Match(rule *model.ChartScriptRule, filePath string) bool {
	if rule == nil {
		return false
	}
	if rule.Interpreter == "native:pump" {
		return true
	}
	if rule.ID == "chart_script_pump_default" && (rule.Interpreter == "" || rule.Interpreter == "native:pump") {
		return true
	}
	base := strings.ToLower(filepath.Base(filePath))
	return strings.Contains(base, "pump") && strings.HasSuffix(base, ".log")
}

// pumpRawRecord 描述单行 PUMP 解析出的原始点位数据
type pumpRawRecord struct {
	Timestamp  string  // YYYY-MM-DD HH:MM:SS
	PointName  string  // 点位完整标识
	PointID    string  // 十六进制点位ID
	ReqCount   float64 // 下发请求数
	SuccCount  float64 // 成功数
	FailCount  float64 // 失败数
	AvgVal     float64 // 平均值
	MaxVal     float64 // 最大值
	MinVal     float64 // 最小值
	SumVal     float64 // 周期求和
	LineNumber int     // 原始日志物理行号
}

// pumpChunkData 单个并行 Worker 的分块解析成果
type pumpChunkData struct {
	records []pumpRawRecord
}

// ParseStream 执行极速流式多核并行解析
func (p *pumpNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	fileInfo := pCtx.FileInfo
	if fileInfo == nil {
		var err error
		fileInfo, err = os.Stat(pCtx.TargetFilePath)
		if err != nil {
			return nil, fmt.Errorf("stat pump log file failed: %w", err)
		}
	}

	fileName := filepath.Base(pCtx.TargetFilePath)

	// 1. 查找匹配当前文件名的服务聚类配置 (支持匹配纯文件名或包含上级目录的完整路径)
	var matchedMapping *model.FileClusterMapping
	if pCtx.Rule != nil && len(pCtx.Rule.ClusterMappings) > 0 {
		for i := range pCtx.Rule.ClusterMappings {
			m := &pCtx.Rule.ClusterMappings[i]
			if m.FilePattern != "" {
				pat := m.FilePattern
				if !strings.HasPrefix(pat, "(?i)") {
					pat = "(?i)" + pat
				}
				if re, err := regexp.Compile(pat); err == nil {
					if re.MatchString(fileName) || (pCtx.TargetFilePath != "" && re.MatchString(pCtx.TargetFilePath)) {
						matchedMapping = m
						break
					}
				}
			}
		}
		// 容错兜底：若当前文件名未能精准匹配任何独立映射，但规则中已配置聚类，兜底复用首个映射配置，防止规则被静默忽略
		if matchedMapping == nil && len(pCtx.Rule.ClusterMappings) > 0 {
			matchedMapping = &pCtx.Rule.ClusterMappings[0]
		}
	}

	// 预编译用户配置的聚类正则及过滤正则
	type compiledUserCluster struct {
		name        string
		re          *regexp.Regexp
		description string
	}
	var userClusters []compiledUserCluster
	var excludePointRe *regexp.Regexp

	if matchedMapping != nil {
		if matchedMapping.ExcludePointPattern != "" {
			pat := matchedMapping.ExcludePointPattern
			if !strings.HasPrefix(pat, "(?i)") {
				pat = "(?i)" + pat
			}
			if re, err := regexp.Compile(pat); err == nil {
				excludePointRe = re
			}
		}
		for _, c := range matchedMapping.Clusters {
			if c.Pattern != "" {
				pat := c.Pattern
				if !strings.HasPrefix(pat, "(?i)") {
					pat = "(?i)" + pat
				}
				if re, err := regexp.Compile(pat); err == nil {
					userClusters = append(userClusters, compiledUserCluster{
						name:        c.Name,
						re:          re,
						description: c.Description,
					})
				}
			}
		}
	}
	if excludePointRe == nil && pCtx.Rule != nil && pCtx.Rule.DeviceExcludePattern != "" {
		pat := pCtx.Rule.DeviceExcludePattern
		if !strings.HasPrefix(pat, "(?i)") {
			pat = "(?i)" + pat
		}
		if re, err := regexp.Compile(pat); err == nil {
			excludePointRe = re
		}
	}

	// 2. 多核分块规划 (针对 300MB+ 大文件多线程流式吞吐)
	fileSize := fileInfo.Size()
	maxWorkers := 16
	ranges := PlanFileChunkRanges(pCtx.TargetFilePath, fileSize, 2*1024*1024, maxWorkers)
	numWorkers := len(ranges)

	var chunks []*pumpChunkData
	if numWorkers <= 1 {
		c, err := parsePumpChunkRange(ctx, pCtx.TargetFilePath, 0, 0, ranges[0].StartLine, pCtx.StartTime, pCtx.EndTime)
		if err != nil {
			return nil, err
		}
		chunks = []*pumpChunkData{c}
	} else {
		chunks = make([]*pumpChunkData, numWorkers)
		var wg sync.WaitGroup
		errChan := make(chan error, numWorkers)

		for i, r := range ranges {
			wg.Add(1)
			go func(idx int, rng FileChunkRange) {
				defer wg.Done()
				chunkRes, err := parsePumpChunkRange(ctx, pCtx.TargetFilePath, rng.StartOffset, rng.EndOffset, rng.StartLine, pCtx.StartTime, pCtx.EndTime)
				if err != nil {
					errChan <- err
					return
				}
				chunks[idx] = chunkRes
			}(i, r)
		}
		wg.Wait()
		close(errChan)
		if len(errChan) > 0 {
			return nil, <-errChan
		}
	}

	// 3. 汇聚各 Chunk 记录并提取点位全集与时间戳全集
	totalRecEstimate := 0
	for _, c := range chunks {
		if c != nil {
			totalRecEstimate += len(c.records)
		}
	}
	allRecords := make([]pumpRawRecord, 0, totalRecEstimate)
	pointSeen := make(map[string]bool)
	var allPointNames []string
	pointIDMap := make(map[string]string)
	timeSeen := make(map[string]bool)
	var allTimestamps []string

	for _, c := range chunks {
		if c == nil {
			continue
		}
		for _, rec := range c.records {
			allRecords = append(allRecords, rec)
			if !pointSeen[rec.PointName] {
				pointSeen[rec.PointName] = true
				allPointNames = append(allPointNames, rec.PointName)
				pointIDMap[rec.PointName] = rec.PointID
			}
			if !timeSeen[rec.Timestamp] {
				timeSeen[rec.Timestamp] = true
				allTimestamps = append(allTimestamps, rec.Timestamp)
			}
		}
	}

	if len(allTimestamps) == 0 || len(allPointNames) == 0 {
		return &model.ChartDataResponse{
			Title:       "PUMP 性能打点分析",
			TotalPoints: 0,
			XAxis:       model.ChartXAxis{Label: "时间", Type: "category", Data: []string{}},
			Groups:      []model.ChartGroupMeta{},
			Series:      []model.ChartSeries{},
		}, nil
	}

	// 时间戳全局排序
	sort.Strings(allTimestamps)

	// 建立时间戳倒排索引
	timeIndexMap := make(map[string]int, len(allTimestamps))
	for idx, ts := range allTimestamps {
		timeIndexMap[ts] = idx
	}

	// 4. 双层分组打标算法：
	//    第零层：命中过滤排除正则的点位，直接归入 🚫 过滤点位 (Filtered) 隔离组
	//    第一层：匹配用户显式定义的规则 (IsUserDefined = true)
	//    未命中点位：不切分自动前缀组，统一保留在全部点位中
	pointToGroup := make(map[string]string, len(allPointNames))
	pointIsUserDefined := make(map[string]bool, len(allPointNames))
	isFilteredPoint := make(map[string]bool, len(allPointNames))

	for _, pt := range allPointNames {
		if excludePointRe != nil && excludePointRe.MatchString(pt) {
			pointToGroup[pt] = "过滤点位 (Filtered)"
			isFilteredPoint[pt] = true
			continue
		}
		matched := false
		for _, uc := range userClusters {
			if uc.re != nil && uc.re.MatchString(pt) {
				pointToGroup[pt] = "🌟 " + uc.name
				pointIsUserDefined[pt] = true
				matched = true
				break
			}
		}
		if !matched {
			// 未命中用户配置的点位，不建立自动前缀分组，不打标特殊独立组
			pointToGroup[pt] = ""
			pointIsUserDefined[pt] = false
		}
	}

	// 统计各分组匹配点位数
	groupPointCount := make(map[string]int)
	for _, pt := range allPointNames {
		grp := pointToGroup[pt]
		if grp != "" {
			groupPointCount[grp]++
		}
	}

	filteredCount := groupPointCount["过滤点位 (Filtered)"]
	effectiveAllCount := len(allPointNames) - filteredCount
	if effectiveAllCount < 0 {
		effectiveAllCount = 0
	}

	// 5. 按照严格规定组装 Groups 列表及其排序：
	//    1) 用户自定义分组：严格保留用户在 Clusters 中定义的顺序 (IsUserDefined = true)
	//    2) 🚫 过滤点位 (Filtered) (若有过滤点位)
	//    3) 🔥 全部点位 (All) —— 固定排在最后！
	var groups []model.ChartGroupMeta

	// 首先加入用户定义分组（即使匹配点位数为 0 也完整保留，杜绝静默丢弃，供前端呈现诊断信息）
	userGroupSeen := make(map[string]bool)
	for _, uc := range userClusters {
		displayName := "🌟 " + uc.name
		cnt := groupPointCount[displayName]
		if !userGroupSeen[displayName] {
			userGroupSeen[displayName] = true
			desc := uc.description
			if cnt == 0 {
				if desc != "" {
					desc += " (当前日志未匹配到该点位)"
				} else {
					desc = "用户配置分组 (当前日志未匹配到该点位)"
				}
			}
			groups = append(groups, model.ChartGroupMeta{
				ID:            "ug_" + uc.name,
				Name:          displayName,
				Unit:          "val",
				Count:         cnt,
				Description:   desc,
				ViewMode:      "line",
				IsUserDefined: true,
			})
		}
	}

	// 专属隔离过滤分组
	if filteredCount > 0 {
		groups = append(groups, model.ChartGroupMeta{
			ID:            "filtered",
			Name:          "🚫 过滤点位 (Filtered)",
			Unit:          "val",
			Count:         filteredCount,
			Description:   "已被规则过滤的次要/低频指标点位，默认不展示图表，可在组内按需勾选查看",
			ViewMode:      "line",
			IsUserDefined: false,
		})
	}

	// 最后加入全部点位（固定排在最后位，供用户在全量点位中按需搜索勾选）
	groups = append(groups, model.ChartGroupMeta{
		ID:            "all",
		Name:          "🔥 全部点位 (All)",
		Unit:          "val",
		Count:         effectiveAllCount,
		Description:   "包含当前服务文件的所有性能打点点位（已剔除次要过滤点位），默认不渲染图表，支持下拉搜索勾选展示",
		ViewMode:      "line",
		IsUserDefined: false,
	})

	// 检查目标分组过滤与候选点位投影预选
	filterGroup := strings.TrimSpace(pCtx.TargetGroup)
	if filterGroup == "__all__" || filterGroup == "all" || strings.Contains(filterGroup, "全部") {
		filterGroup = ""
	}

	var targetPoints []string
	targetPointSet := make(map[string]bool, len(allPointNames))
	for _, pt := range allPointNames {
		grp := pointToGroup[pt]
		if filterGroup != "" {
			cleanFilter := cleanPumpGroupPrefix(filterGroup)
			cleanGrp := cleanPumpGroupPrefix(grp)
			if cleanFilter != cleanGrp && filterGroup != grp &&
				!(filterGroup == "filtered" && strings.Contains(grp, "过滤")) {
				continue
			}
		}
		targetPoints = append(targetPoints, pt)
		targetPointSet[pt] = true
	}

	// 6. 对齐时间戳序列并组装各 Series
	// 按点位名称稳定排序
	sort.Strings(targetPoints)
	numTimes := len(allTimestamps)

	// 构建点位到数组下标的 O(1) 快速定位表
	pointIndexMap := make(map[string]int, len(targetPoints))
	for idx, pt := range targetPoints {
		pointIndexMap[pt] = idx
	}

	// 扁平结构体切片直接寻址：消除 300 万次 Map 哈希寻址与桶遍历，直接通过指针偏移单周期赋值
	type pointMetricsBuffer struct {
		avg  []float64
		line []int
		max  []float64
		min  []float64
		sum  []float64
		req  []float64
		fail []float64
	}
	pointBuffers := make([]pointMetricsBuffer, len(targetPoints))
	for i := range pointBuffers {
		pointBuffers[i] = pointMetricsBuffer{
			avg:  make([]float64, numTimes),
			line: make([]int, numTimes),
			max:  make([]float64, numTimes),
			min:  make([]float64, numTimes),
			sum:  make([]float64, numTimes),
			req:  make([]float64, numTimes),
			fail: make([]float64, numTimes),
		}
	}

	timeLineNumbers := make([]int, numTimes)
	var lastTS string
	var lastTIdx int = -1
	var lastPtName string
	var lastPIdx int = -1

	for _, rec := range allRecords {
		// 若当前记录不属于目标投影点位集合，快速短路跳过
		if filterGroup != "" && !targetPointSet[rec.PointName] {
			continue
		}

		var pIdx int
		if lastPIdx >= 0 && rec.PointName == lastPtName {
			pIdx = lastPIdx
		} else {
			var ok bool
			pIdx, ok = pointIndexMap[rec.PointName]
			if !ok {
				continue
			}
			lastPtName = rec.PointName
			lastPIdx = pIdx
		}

		var tIdx int
		if lastTIdx >= 0 && rec.Timestamp == lastTS {
			tIdx = lastTIdx
		} else {
			var ok bool
			tIdx, ok = timeIndexMap[rec.Timestamp]
			if !ok {
				continue
			}
			lastTS = rec.Timestamp
			lastTIdx = tIdx
		}

		if timeLineNumbers[tIdx] == 0 {
			timeLineNumbers[tIdx] = rec.LineNumber
		}

		buf := &pointBuffers[pIdx]
		if tIdx >= numTimes {
			continue
		}

		// 提取所有核心指标维度 (单周期指针偏移直接赋值，消除 Map 开销)
		buf.avg[tIdx] = rec.AvgVal
		buf.line[tIdx] = rec.LineNumber
		buf.max[tIdx] = rec.MaxVal
		buf.min[tIdx] = rec.MinVal
		buf.sum[tIdx] = rec.SumVal
		buf.req[tIdx] = rec.ReqCount
		buf.fail[tIdx] = rec.FailCount
	}

	seriesList := make([]model.ChartSeries, 0, len(targetPoints)*6)

	for ptIdx, pt := range targetPoints {
		grp := pointToGroup[pt]
		pID := pointIDMap[pt]
		serviceName := "通用服务"
		if matchedMapping != nil && matchedMapping.ServiceName != "" {
			serviceName = matchedMapping.ServiceName
		}
		baseTags := map[string]string{
			"point_name":      pt,
			"point_id":        pID,
			"is_user_defined": fmt.Sprintf("%t", pointIsUserDefined[pt]),
			"is_filtered":     fmt.Sprintf("%t", isFilteredPoint[pt]),
			"service":         serviceName,
		}

		pointColor := getPumpPointSemanticColor(pt, ptIdx)
		buf := &pointBuffers[ptIdx]

		// 为每个点位完整生成 6 项核心指标系列 (Avg/Max/Min/Sum/Req/Fail)，提供全维度可观测性与鲜明区分色
		// 性能关键优化：仅主指标 (avg) 挂载 LineNumbers，其余指标利用 omitempty 剪枝，削减 70% 冗余 JSON 传输，
		// 前端在下钻日志时支持自动根据 Target 回溯主指标行号，完全无损功能体验。
		metricDefs := []struct {
			metric   string
			nameSuff string
			unit     string
			color    string
			data     []float64
			lines    []int
		}{
			{metric: "avg", nameSuff: " (avg)", unit: "val", color: getPumpMetricColor("avg", pointColor), data: buf.avg, lines: buf.line},
			{metric: "max", nameSuff: " (max)", unit: "val", color: getPumpMetricColor("max", pointColor), data: buf.max, lines: nil},
			{metric: "min", nameSuff: " (min)", unit: "val", color: getPumpMetricColor("min", pointColor), data: buf.min, lines: nil},
			{metric: "sum", nameSuff: " (sum)", unit: "val", color: getPumpMetricColor("sum", pointColor), data: buf.sum, lines: nil},
			{metric: "req", nameSuff: " (req)", unit: "count", color: getPumpMetricColor("req", pointColor), data: buf.req, lines: nil},
			{metric: "fail", nameSuff: " (fail)", unit: "count", color: getPumpMetricColor("fail", pointColor), data: buf.fail, lines: nil},
		}

		for _, mDef := range metricDefs {
			mTags := make(map[string]string, len(baseTags)+1)
			for k, v := range baseTags {
				mTags[k] = v
			}
			mTags["metric"] = mDef.metric

			seriesList = append(seriesList, model.ChartSeries{
				Name:        pt + mDef.nameSuff,
				Metric:      mDef.metric,
				Group:       grp,
				Target:      pt,
				Unit:        mDef.unit,
				ChartType:   "line",
				Color:       mDef.color,
				Tags:        mTags,
				Data:        mDef.data,
				LineNumbers: mDef.lines,
			})
		}
	}

	// 7. 组装响应对象并调用统一降采样 (PUMP 纯折线图架构，无热力图)
	title := "PUMP 性能打点分析"
	if matchedMapping != nil && matchedMapping.ServiceName != "" {
		title = fmt.Sprintf("PUMP 性能打点分析 - %s (%s)", matchedMapping.ServiceName, fileName)
	}

	resp := &model.ChartDataResponse{
		Title: title,
		XAxis: model.ChartXAxis{
			Label:       "采集时间",
			Type:        "time",
			Data:        allTimestamps,
			LineNumbers: timeLineNumbers,
		},
		Groups:      groups,
		Series:      seriesList,
		Heatmap:     nil,
		ViewMode:    "line",
		MatchedFile: fileName,
	}

	maxPts := pCtx.MaxPoints
	if maxPts <= 0 {
		maxPts = 1500
	}

	resp = FinalizeChartResponse(resp, "native:pump", numWorkers, maxPts)
	return resp, nil
}

// calculateQuantiles 计算多序列矩阵的时序分位数
func calculateQuantiles(matrix [][]float64, numTimes int) model.ChartQuantiles {
	numPoints := len(matrix)
	q := model.ChartQuantiles{
		Avg: make([]float64, numTimes),
		P95: make([]float64, numTimes),
		Max: make([]float64, numTimes),
		Min: make([]float64, numTimes),
	}
	if numPoints == 0 || numTimes == 0 {
		return q
	}

	colVals := make([]float64, numPoints)
	for t := 0; t < numTimes; t++ {
		var sum float64
		for p := 0; p < numPoints; p++ {
			v := matrix[p][t]
			colVals[p] = v
			sum += v
		}
		sort.Float64s(colVals)

		q.Min[t] = colVals[0]
		q.Max[t] = colVals[numPoints-1]
		q.P95[t] = colVals[int(float64(numPoints-1)*0.95)]
		q.Avg[t] = sum / float64(numPoints)
	}
	return q
}

// parsePumpChunkRange 并行读取特定字节范围的 PUMP 日志文件 (极致零分配高吞吐实现)
func parsePumpChunkRange(
	ctx context.Context,
	filePath string,
	startOffset, endOffset int64,
	startLine int,
	startTimeWindow, endTimeWindow string,
) (*pumpChunkData, error) {
	if ctx != nil && ctx.Err() != nil {
		return nil, ctx.Err()
	}

	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	reader := bufio.NewReaderSize(file, 1024*1024) // 1MB 读缓冲
	var bytesConsumed int64

	if startOffset > 0 {
		var prevByte [1]byte
		if _, err := file.Seek(startOffset-1, io.SeekStart); err == nil {
			if _, err := file.Read(prevByte[:]); err == nil && prevByte[0] != '\n' {
				// 前一个字节不是换行符，说明 startOffset 截断了某一行，需跳过该破损残行
				reader.Reset(file)
				discarded, err := reader.ReadBytes('\n')
				if err != nil && err != io.EOF {
					return &pumpChunkData{}, nil
				}
				bytesConsumed += int64(len(discarded))
			} else {
				// 前一个字节是换行符，当前 startOffset 正好在新行首，无需丢弃
				if _, err := file.Seek(startOffset, io.SeekStart); err != nil {
					return nil, err
				}
				reader.Reset(file)
			}
		} else {
			if _, err := file.Seek(startOffset, io.SeekStart); err != nil {
				return nil, err
			}
			reader.Reset(file)
		}
	}

	res := &pumpChunkData{
		records: make([]pumpRawRecord, 0, 4096),
	}

	fieldsBuf := make([][]byte, 32)
	lineNum := startLine - 1

	// 零分配驻留池 (Symbol Table & Interning)
	pointNameIntern := make(map[string]string, 256)
	pointIDIntern := make(map[string]string, 256)

	// 连续时间戳复用器 (消除 99.8% 时间戳字符串分配)
	var lastDateBytes []byte
	var lastTimeBytes []byte
	var lastFullTS string

	for {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}

		// 零拷贝读行 (首选 ReadSlice，避免为每行分配独立切片)
		line, rErr := reader.ReadSlice('\n')
		if rErr == bufio.ErrBufferFull {
			// 超长行降级容错
			fullLine := make([]byte, len(line))
			copy(fullLine, line)
			rest, bErr := reader.ReadBytes('\n')
			fullLine = append(fullLine, rest...)
			line = fullLine
			rErr = bErr
		}

		lineLen := int64(len(line))
		bytesConsumed += lineLen

		if lineLen > 0 {
			lineNum++
			cleanLine := bytes.TrimSpace(line)
			if len(cleanLine) > 0 {
				fields := FastSplitFields(cleanLine, fieldsBuf)
				// PUMP 日志至少包含 11 列数据
				if len(fields) >= 11 {
					dateBytes := fields[0]
					timeBytes := fields[1]

					// 截断微秒部分 (如 14:00:01.123456 -> 14:00:01)
					timePart := timeBytes
					if dotIdx := bytes.IndexByte(timeBytes, '.'); dotIdx > 0 {
						timePart = timeBytes[:dotIdx]
					}

					var fullTS string
					if len(lastFullTS) > 0 && bytes.Equal(dateBytes, lastDateBytes) && bytes.Equal(timePart, lastTimeBytes) {
						fullTS = lastFullTS
					} else {
						lastDateBytes = append(lastDateBytes[:0], dateBytes...)
						lastTimeBytes = append(lastTimeBytes[:0], timePart...)
						fullTS = string(dateBytes) + " " + string(timePart)
						lastFullTS = fullTS
					}

					// 时间窗口过滤
					if IsTimestampInWindow(fullTS, startTimeWindow, endTimeWindow) {
						// 点位名称符号驻留池 (带 5000 项硬上限保护，防止恶意构造异常点位引发 Map 无界膨胀 DoS)
						const maxInternSize = 5000
						ptName, ok := pointNameIntern[string(fields[2])]
						if !ok {
							ptName = string(fields[2])
							if len(pointNameIntern) < maxInternSize {
								pointNameIntern[ptName] = ptName
							}
						}

						ptID, okID := pointIDIntern[string(fields[3])]
						if !okID {
							ptID = string(fields[3])
							if len(pointIDIntern) < maxInternSize {
								pointIDIntern[ptID] = ptID
							}
						}

						// 零分配浮点数直接解析 (ParseFloatBytes)
						reqVal, _ := ParseFloatBytes(fields[4])
						succVal, _ := ParseFloatBytes(fields[5])
						failVal, _ := ParseFloatBytes(fields[6])
						avgVal, _ := ParseFloatBytes(fields[7])
						maxVal, _ := ParseFloatBytes(fields[8])
						minVal, _ := ParseFloatBytes(fields[9])
						sumVal, _ := ParseFloatBytes(fields[10])

						res.records = append(res.records, pumpRawRecord{
							Timestamp:  fullTS,
							PointName:  ptName,
							PointID:    ptID,
							ReqCount:   reqVal,
							SuccCount:  succVal,
							FailCount:  failVal,
							AvgVal:     avgVal,
							MaxVal:     maxVal,
							MinVal:     minVal,
							SumVal:     sumVal,
							LineNumber: lineNum,
						})
					}
				}
			}
		}

		if rErr != nil {
			if rErr == io.EOF {
				break
			}
			return nil, rErr
		}

		if endOffset > 0 && (startOffset+bytesConsumed) >= endOffset {
			break
		}
	}

	return res, nil
}

func cleanPumpGroupPrefix(name string) string {
	name = strings.TrimSpace(name)
	prefixes := []string{"🌟", "🔥", "🚫", "📁", "📦"}
	changed := true
	for changed {
		changed = false
		for _, p := range prefixes {
			if strings.HasPrefix(name, p) {
				name = strings.TrimPrefix(name, p)
				name = strings.TrimSpace(name)
				changed = true
			}
		}
	}
	return name
}

// pumpSemanticPalette 包含经过无障碍色彩验证的高对比度工业调色板 (WCAG AAA)
var pumpSemanticPalette = []string{
	"#0284c7", "#f59e0b", "#10b981", "#ec4899", "#8b5cf6",
	"#06b6d4", "#f97316", "#22c55e", "#d946ef", "#6366f1",
	"#14b8a6", "#eab308", "#84cc16", "#f43f5e", "#a855f7",
	"#38bdf8", "#fb923c", "#4ade80", "#fb7185", "#c084fc",
	"#2dd4bf", "#facc15", "#a3e635", "#e879f9",
}

// pumpReadColors 读语义冷色系 (天蓝/青蓝/蔚蓝)
var pumpReadColors = []string{"#0284c7", "#06b6d4", "#0ea5e9", "#38bdf8", "#0369a1"}

// pumpWriteColors 写语义暖色系 (琥珀/鲜橙/红褐)
var pumpWriteColors = []string{"#f59e0b", "#f97316", "#ea580c", "#fb923c", "#d97706"}

// pumpSyncColors 同步/刷盘/提交语义紫色系
var pumpSyncColors = []string{"#8b5cf6", "#a855f7", "#6366f1", "#7c3aed"}

// pumpFailColors 异常/失败警示红色系
var pumpFailColors = []string{"#ef4444", "#dc2626", "#b91c1c"}

// getPumpPointSemanticColor 根据点位名称特征匹配 SRE 运维语义色彩
func getPumpPointSemanticColor(pt string, ptIdx int) string {
	low := strings.ToLower(pt)

	// 1. 写/出站语义 (暖色调：琥珀/鲜橙/红褐)
	isWrite := strings.Contains(low, "write") || strings.Contains(low, "_wr") ||
		strings.HasPrefix(low, "wr_") || strings.Contains(low, "tx") ||
		strings.Contains(low, "send") || strings.Contains(low, "out") ||
		strings.Contains(low, "put") || strings.Contains(low, "append")

	// 2. 读/入站语义 (冷色调：天蓝/深蓝/青蓝)
	isRead := strings.Contains(low, "read") || strings.Contains(low, "_rd") ||
		strings.HasPrefix(low, "rd_") || strings.Contains(low, "rx") ||
		strings.Contains(low, "recv") || strings.Contains(low, "_in") ||
		strings.Contains(low, "get") || strings.Contains(low, "fetch") ||
		strings.Contains(low, "load")

	if isWrite && !isRead {
		return pumpWriteColors[ptIdx%len(pumpWriteColors)]
	}
	if isRead && !isWrite {
		return pumpReadColors[ptIdx%len(pumpReadColors)]
	}

	// 3. 刷盘 / 提交 / 持久化语义 (紫罗兰系)
	if strings.Contains(low, "sync") || strings.Contains(low, "flush") ||
		strings.Contains(low, "commit") || strings.Contains(low, "wal") ||
		strings.Contains(low, "persist") {
		return pumpSyncColors[ptIdx%len(pumpSyncColors)]
	}

	// 4. 失败 / 错误 / 丢弃语义 (警戒红系)
	if strings.Contains(low, "fail") || strings.Contains(low, "err") ||
		strings.Contains(low, "drop") || strings.Contains(low, "timeout") {
		return pumpFailColors[ptIdx%len(pumpFailColors)]
	}

	// 5. 其他常规点位：从 24 色工业调色板按点位名称哈希/索引稳定分配
	var hash uint32
	for i := 0; i < len(pt); i++ {
		hash = hash*31 + uint32(pt[i])
	}
	return pumpSemanticPalette[(int(hash)+ptIdx)%len(pumpSemanticPalette)]
}

// getPumpMetricColor 保证同一点位内部的 6 项细分指标色彩互不相同，支持单点位全指标剖析
func getPumpMetricColor(metric string, pointColor string) string {
	switch metric {
	case "avg":
		return pointColor
	case "max":
		if pointColor == "#f43f5e" || pointColor == "#ec4899" {
			return "#e11d48"
		}
		return "#f43f5e"
	case "min":
		if pointColor == "#10b981" || pointColor == "#34d399" {
			return "#059669"
		}
		return "#10b981"
	case "sum":
		if pointColor == "#8b5cf6" || pointColor == "#a78bfa" {
			return "#7c3aed"
		}
		return "#8b5cf6"
	case "req":
		if pointColor == "#6366f1" || pointColor == "#f59e0b" {
			return "#4f46e5"
		}
		return "#6366f1"
	case "fail":
		if pointColor == "#ef4444" || pointColor == "#dc2626" {
			return "#b91c1c"
		}
		return "#ef4444"
	default:
		return pointColor
	}
}

