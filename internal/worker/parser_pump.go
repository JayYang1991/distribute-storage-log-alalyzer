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
	"strconv"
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
	var allRecords []pumpRawRecord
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

	// 4. 三层聚类打标算法：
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

	// 6. 对齐时间戳序列并组装各 Series
	numTimes := len(allTimestamps)
	pointDataMap := make(map[string][]float64, len(allPointNames))
	pointLineMap := make(map[string][]int, len(allPointNames))
	pointMaxMap := make(map[string][]float64, len(allPointNames))
	pointMinMap := make(map[string][]float64, len(allPointNames))
	pointSumMap := make(map[string][]float64, len(allPointNames))
	pointReqMap := make(map[string][]float64, len(allPointNames))
	pointFailMap := make(map[string][]float64, len(allPointNames))

	for _, pt := range allPointNames {
		pointDataMap[pt] = make([]float64, numTimes)
		pointLineMap[pt] = make([]int, numTimes)
		pointMaxMap[pt] = make([]float64, numTimes)
		pointMinMap[pt] = make([]float64, numTimes)
		pointSumMap[pt] = make([]float64, numTimes)
		pointReqMap[pt] = make([]float64, numTimes)
		pointFailMap[pt] = make([]float64, numTimes)
	}

	timeLineNumbers := make([]int, numTimes)

	for _, rec := range allRecords {
		tIdx, ok := timeIndexMap[rec.Timestamp]
		if !ok {
			continue
		}
		if timeLineNumbers[tIdx] == 0 {
			timeLineNumbers[tIdx] = rec.LineNumber
		}
		// 提取所有核心指标维度
		pointDataMap[rec.PointName][tIdx] = rec.AvgVal
		pointLineMap[rec.PointName][tIdx] = rec.LineNumber
		pointMaxMap[rec.PointName][tIdx] = rec.MaxVal
		pointMinMap[rec.PointName][tIdx] = rec.MinVal
		pointSumMap[rec.PointName][tIdx] = rec.SumVal
		pointReqMap[rec.PointName][tIdx] = rec.ReqCount
		pointFailMap[rec.PointName][tIdx] = rec.FailCount
	}

	// 按点位名称稳定排序构建 Series
	sort.Strings(allPointNames)
	seriesList := make([]model.ChartSeries, 0, len(allPointNames)*6)

	// 检查目标分组过滤
	filterGroup := strings.TrimSpace(pCtx.TargetGroup)
	if filterGroup == "__all__" || filterGroup == "all" || strings.Contains(filterGroup, "全部") {
		filterGroup = ""
	}

	for _, pt := range allPointNames {
		grp := pointToGroup[pt]
		// 如果前端请求下钻指定了分组，且不是全量组，则进行流式列投影过滤
		if filterGroup != "" {
			cleanFilter := cleanPumpGroupPrefix(filterGroup)
			cleanGrp := cleanPumpGroupPrefix(grp)
			if cleanFilter != cleanGrp && filterGroup != grp &&
				!(filterGroup == "filtered" && strings.Contains(grp, "过滤")) {
				continue
			}
		}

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

		// 为每个点位完整生成 6 项核心指标系列 (Avg/Max/Min/Sum/Req/Fail)，提供全维度可观测性与鲜明区分色
		metricDefs := []struct {
			metric   string
			nameSuff string
			unit     string
			color    string
			data     []float64
		}{
			{metric: "avg", nameSuff: " (avg)", unit: "val", color: "#38bdf8", data: pointDataMap[pt]},
			{metric: "max", nameSuff: " (max)", unit: "val", color: "#f43f5e", data: pointMaxMap[pt]},
			{metric: "min", nameSuff: " (min)", unit: "val", color: "#34d399", data: pointMinMap[pt]},
			{metric: "sum", nameSuff: " (sum)", unit: "val", color: "#a78bfa", data: pointSumMap[pt]},
			{metric: "req", nameSuff: " (req)", unit: "count", color: "#f59e0b", data: pointReqMap[pt]},
			{metric: "fail", nameSuff: " (fail)", unit: "count", color: "#ef4444", data: pointFailMap[pt]},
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
				LineNumbers: pointLineMap[pt],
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

// parsePumpChunkRange 并行读取特定字节范围的 PUMP 日志文件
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
		records: make([]pumpRawRecord, 0, 1024),
	}

	fieldsBuf := make([][]byte, 32)
	lineNum := startLine - 1

	for {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}

		line, err := reader.ReadBytes('\n')
		lineLen := int64(len(line))
		bytesConsumed += lineLen

		if lineLen > 0 {
			lineNum++
			cleanLine := bytes.TrimSpace(line)
			if len(cleanLine) > 0 {
				fields := FastSplitFields(cleanLine, fieldsBuf)
				// PUMP 日志至少包含 11 列数据
				if len(fields) >= 11 {
					// 提取日期与时间
					dateStr := string(fields[0])
					timeStr := string(fields[1])
					// 截断微秒部分 (如 14:00:01.123456 -> 14:00:01)
					if dotIdx := strings.IndexByte(timeStr, '.'); dotIdx > 0 {
						timeStr = timeStr[:dotIdx]
					}
					fullTS := dateStr + " " + timeStr

					// 时间窗口过滤
					if IsTimestampInWindow(fullTS, startTimeWindow, endTimeWindow) {
						ptName := string(fields[2])
						ptID := string(fields[3])

						reqVal, _ := strconv.ParseFloat(string(fields[4]), 64)
						succVal, _ := strconv.ParseFloat(string(fields[5]), 64)
						failVal, _ := strconv.ParseFloat(string(fields[6]), 64)
						avgVal, _ := strconv.ParseFloat(string(fields[7]), 64)
						maxVal, _ := strconv.ParseFloat(string(fields[8]), 64)
						minVal, _ := strconv.ParseFloat(string(fields[9]), 64)
						sumVal, _ := strconv.ParseFloat(string(fields[10]), 64)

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

		if err != nil {
			if err == io.EOF {
				break
			}
			return nil, err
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
