package worker

import (
	"bufio"
	"context"
	"fmt"
	"math"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

func init() {
	RegisterNativeParser(&iostatNativeParser{})
}

type iostatNativeParser struct{}

func (p *iostatNativeParser) ID() string {
	return "native:iostat"
}

func (p *iostatNativeParser) Name() string {
	return "Go 原生 iostat 引擎 (内置)"
}

func (p *iostatNativeParser) Description() string {
	return "内核级原生零拷贝流式解析器，支持全部磁盘在时延、队列、吞吐与饱和度四维分组下微秒级渲染与突变识别"
}

func (p *iostatNativeParser) Match(rule *model.ChartScriptRule, filePath string) bool {
	if rule == nil {
		return false
	}
	// 显式指定原生 iostat 解释器，或者系统默认内置 iostat 规则未指定其他外部解释器
	if rule.Interpreter == "native:iostat" {
		return true
	}
	if rule.ID == "chart_script_iostat_default" && (rule.Interpreter == "" || rule.Interpreter == "native:iostat") {
		return true
	}
	return false
}

var defaultIostatGroups = []model.ChartGroupMeta{
	{ID: "read_iops", Name: "读IOPS", Unit: "IOPS", Description: "每秒读操作请求次数 (r/s)"},
	{ID: "write_iops", Name: "写IOPS", Unit: "IOPS", Description: "每秒写操作请求次数 (w/s)"},
	{ID: "read_latency", Name: "读时延", Unit: "ms", Description: "读请求响应耗时与等待时延 (r_await)"},
	{ID: "write_latency", Name: "写时延", Unit: "ms", Description: "写请求响应耗时与等待时延 (w_await)"},
	{ID: "read_io_size", Name: "读IO大小", Unit: "KB", Description: "读请求平均尺寸 (rareq-sz)"},
	{ID: "write_io_size", Name: "写IO大小", Unit: "KB", Description: "写请求平均尺寸 (wareq-sz)"},
	{ID: "disk_util", Name: "磁盘利用率", Unit: "%", Description: "磁盘设备时间占用比与利用率 (%util)"},
	{ID: "queue_depth", Name: "队列深度", Unit: "ops", Description: "请求队列积压深度 (aqu-sz, avgqu-sz)"},
	{ID: "other_metrics", Name: "其他指标", Unit: "", Description: "带宽、丢弃/刷盘、扇区率、综合耗时及合并率等其他指标"},
}

var defaultIostatMetricOrder = []string{
	"r/s", "w/s",
	"r_await", "w_await",
	"rareq-sz", "wareq-sz",
	"%util",
	"aqu-sz", "avgqu-sz",
	// 其他指标
	"d/s", "f/s",
	"rkB/s", "wkB/s", "dkB/s",
	"rMB/s", "wMB/s", "dMB/s",
	"rsec/s", "wsec/s",
	"d_await", "f_await", "await", "svctm",
	"dareq-sz", "avgrq-sz",
	"rrqm/s", "wrqm/s", "drqm/s",
	"%rrqm", "%wrqm", "%drqm",
}

type iostatMetricInfo struct {
	Group string
	Label string
	Unit  string
}

var defaultIostatMetricMap = map[string]iostatMetricInfo{
	// 1. 读IOPS
	"r/s": {"读IOPS", "读 IOPS (r/s)", "IOPS"},

	// 2. 写IOPS
	"w/s": {"写IOPS", "写 IOPS (w/s)", "IOPS"},

	// 3. 读时延
	"r_await": {"读时延", "读时延 (r_await)", "ms"},

	// 4. 写时延
	"w_await": {"写时延", "写时延 (w_await)", "ms"},

	// 5. 读IO大小
	"rareq-sz": {"读IO大小", "读请求大小 (rareq-sz)", "KB"},

	// 6. 写IO大小
	"wareq-sz": {"写IO大小", "写请求大小 (wareq-sz)", "KB"},

	// 7. 磁盘利用率
	"%util": {"磁盘利用率", "磁盘利用率 (%util)", "%"},

	// 8. 队列深度
	"aqu-sz":   {"队列深度", "队列深度 (aqu-sz)", "ops"},
	"avgqu-sz": {"队列深度", "平均队列深度 (avgqu-sz)", "ops"},

	// 9. 其他指标
	"d/s":     {"其他指标", "丢弃 IOPS (d/s)", "IOPS"},
	"f/s":     {"其他指标", "刷盘 IOPS (f/s)", "IOPS"},
	"rkB/s":   {"其他指标", "读吞吐 (rkB/s)", "KB/s"},
	"rMB/s":   {"其他指标", "读吞吐 (rMB/s)", "MB/s"},
	"wkB/s":   {"其他指标", "写吞吐 (wkB/s)", "KB/s"},
	"wMB/s":   {"其他指标", "写吞吐 (wMB/s)", "MB/s"},
	"rsec/s":  {"其他指标", "读扇区率 (rsec/s)", "sec/s"},
	"wsec/s":  {"其他指标", "写扇区率 (wsec/s)", "sec/s"},
	"dkB/s":   {"其他指标", "丢弃吞吐 (dkB/s)", "KB/s"},
	"dMB/s":   {"其他指标", "丢弃吞吐 (dMB/s)", "MB/s"},
	"d_await": {"其他指标", "丢弃时延 (d_await)", "ms"},
	"f_await": {"其他指标", "刷盘时延 (f_await)", "ms"},
	"await":   {"其他指标", "平均响应时延 (await)", "ms"},
	"svctm":   {"其他指标", "服务耗时 (svctm)", "ms"},
	"dareq-sz": {"其他指标", "丢弃请求大小 (dareq-sz)", "KB"},
	"avgrq-sz": {"其他指标", "平均扇区大小 (avgrq-sz)", "sectors"},
	"rrqm/s":  {"其他指标", "读合并请求数 (rrqm/s)", "reqs/s"},
	"wrqm/s":  {"其他指标", "写合并请求数 (wrqm/s)", "reqs/s"},
	"drqm/s":  {"其他指标", "丢弃合并请求数 (drqm/s)", "reqs/s"},
	"%rrqm":   {"其他指标", "读合并百分比 (%rrqm)", "%"},
	"%wrqm":   {"其他指标", "写合并百分比 (%wrqm)", "%"},
	"%drqm":   {"其他指标", "丢弃合并百分比 (%drqm)", "%"},
}

var (
	reLinuxDateHeader = regexp.MustCompile(`(?i)Linux\s+.*?(\d{1,2}/\d{1,2}/\d{2,4}|\d{4}-\d{2}-\d{2})`)
	reIostatTimestamp = regexp.MustCompile(`(?i)^(?:Time:\s+)?(.*?)(?:^|\s+)(\d{1,2}):(\d{2}):(\d{2})\s*([AP]M)?`)
)

var reservedDeviceNames = map[string]bool{
	"linux":    true,
	"device":   true,
	"device:":  true,
	"avg-cpu":  true,
	"avg-cpu:": true,
	"cpu":      true,
	"time":     true,
	"time:":    true,
	"system":   true,
	"kernel":   true,
	"hostname": true,
	"total":    true,
	"summary":  true,
}

// isValidDeviceName 严格校验磁盘块设备名称合法性，杜绝系统头信息、方括号标签或无效字符被当作设备
func isValidDeviceName(dev string) bool {
	if len(dev) == 0 {
		return false
	}
	c := dev[0]
	// Linux 存储设备名通常以英文字母或 '/' 开头 (如 sda, nvme0n1, dm-0, vda, /dev/sda 等)
	if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '/') {
		return false
	}
	lower := strings.ToLower(dev)
	if reservedDeviceNames[lower] {
		return false
	}
	for i := 0; i < len(dev); i++ {
		ch := dev[i]
		if ch == '[' || ch == ']' || ch == '(' || ch == ')' || ch == ':' || ch == ';' || ch == ',' || ch == '{' || ch == '}' {
			return false
		}
	}
	return true
}

func (p *iostatNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	file, err := os.Open(pCtx.TargetFilePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	targetGroup := strings.TrimSpace(pCtx.TargetGroup)
	isGroupFiltered := targetGroup != "" && targetGroup != "__all__"

	// 解析目标分组所关注的列白名单 (Column Projection Pruning)
	activeMetricCols := make(map[string]bool)
	targetGroupFound := false
	if isGroupFiltered {
		for metricKey, meta := range defaultIostatMetricMap {
			if meta.Group == targetGroup {
				activeMetricCols[metricKey] = true
				targetGroupFound = true
			}
		}
		if !targetGroupFound {
			for _, g := range defaultIostatGroups {
				if g.ID == targetGroup {
					for metricKey, meta := range defaultIostatMetricMap {
						if meta.Group == g.Name {
							activeMetricCols[metricKey] = true
							targetGroupFound = true
						}
					}
					break
				}
			}
		}
	}

	maxPoints := pCtx.MaxPoints
	if maxPoints <= 0 {
		maxPoints = defaultMaxChartPoints
	}

	// 初始基准日期
	currDate := time.Now().Format("2006-01-02")
	if pCtx.FileInfo != nil {
		currDate = pCtx.FileInfo.ModTime().Format("2006-01-02")
	}

	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64*1024), 2*1024*1024)

	headerSeenCols := make(map[string]bool)
	var (
		lastHour       = -1
		currentTime    = ""
		inWindow       = true
		headers        []string
		timestamps     []string
		anomalies      []model.ChartAnomaly
		lineIdx        int64

		devMetrics     = make(map[string]map[string][]float64)
		deviceOrder    []string
		deviceSeen     = make(map[string]bool)
		currentBlock   = make(map[string]map[string]float64)
		lastMetricVals = make(map[string]map[string]float64)
	)

	flushBlock := func() {
		if currentTime == "" || !inWindow {
			currentBlock = make(map[string]map[string]float64)
			return
		}

		timestamps = append(timestamps, currentTime)
		curTsIdx := len(timestamps) - 1

		for _, dev := range deviceOrder {
			devData := devMetrics[dev]
			blockVals := currentBlock[dev]
			if lastMetricVals[dev] == nil {
				lastMetricVals[dev] = make(map[string]float64)
			}

			for metricKey := range defaultIostatMetricMap {
				// 若开启列剪枝，非目标指标跳过内存追加
				if targetGroupFound && !activeMetricCols[metricKey] {
					continue
				}

				var val float64
				if blockVals != nil {
					val = blockVals[metricKey]
				}
				devData[metricKey] = append(devData[metricKey], val)

				prevVal := lastMetricVals[dev][metricKey]
				lastMetricVals[dev][metricKey] = val

				// 智能突变点检测（仅在发生高水位跳变上升沿或显著阶跃时记录，全局最多保留 100 处，避免海量日志导致 DOM 崩溃）
				if len(anomalies) < 100 {
					if metricKey == "%util" && val >= 85.0 {
						isStepUp := prevVal < 85.0 || (val >= 95.0 && prevVal < 95.0) || (val-prevVal >= 25.0)
						if isStepUp || curTsIdx == 0 {
							severity := "WARNING"
							if val >= 95.0 {
								severity = "CRITICAL"
							}
							anomalies = append(anomalies, model.ChartAnomaly{
								Time:       currentTime,
								Index:      curTsIdx,
								Metric:     fmt.Sprintf("%s 磁盘利用率 (%%util)", dev),
								Value:      val,
								Severity:   severity,
								Reason:     fmt.Sprintf("设备 %s 磁盘利用率骤增达到高水位 %.1f%%", dev, val),
								LineNumber: int(lineIdx),
							})
						}
					} else if (metricKey == "r_await" || metricKey == "w_await" || metricKey == "await") && val >= 100.0 {
						isStepUp := prevVal < 100.0 || (val-prevVal >= 50.0)
						if isStepUp || curTsIdx == 0 {
							anomalies = append(anomalies, model.ChartAnomaly{
								Time:       currentTime,
								Index:      curTsIdx,
								Metric:     fmt.Sprintf("%s 响应时延 (%s)", dev, metricKey),
								Value:      val,
								Severity:   "CRITICAL",
								Reason:     fmt.Sprintf("设备 %s 响应时延过高告警 %.1fms", dev, val),
								LineNumber: int(lineIdx),
							})
						}
					}
				}
			}
		}

		currentBlock = make(map[string]map[string]float64)
	}

	for scanner.Scan() {
		lineIdx++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		firstC := line[0]

		// 1. 无条件过滤 Linux 内核与发行版系统头信息行（无论出现多少次均跳过，防止定时轮转日志追加将 Linux 识别为设备）
		lowerLine := strings.ToLower(line)
		if strings.HasPrefix(lowerLine, "linux") {
			if m := reLinuxDateHeader.FindStringSubmatch(line); len(m) > 1 {
				dPart := m[1]
				if strings.Contains(dPart, "/") {
					parts := strings.Split(dPart, "/")
					if len(parts) == 3 {
						mo, _ := strconv.Atoi(parts[0])
						da, _ := strconv.Atoi(parts[1])
						yr, _ := strconv.Atoi(parts[2])
						if yr < 100 {
							yr += 2000
						}
						currDate = fmt.Sprintf("%04d-%02d-%02d", yr, mo, da)
					}
				} else if strings.Contains(dPart, "-") {
					currDate = dPart
				}
			}
			continue
		}

		// 2. 时间戳行识别（支持标准格式以及带有方括号包装的格式，如 "[ 2026-09-16 10:00:00 ]" 或 "[10:00:00]"）
		cleanLine := strings.Trim(line, "[] \t")
		if cleanLine != "" {
			cFirst := cleanLine[0]
			if (cFirst == 'T' || cFirst == 't' || (cFirst >= '0' && cFirst <= '9')) &&
				(strings.HasPrefix(cleanLine, "Time:") || (len(cleanLine) >= 8 && (cleanLine[2] == ':' || cleanLine[4] == '-' || cleanLine[2] == '/'))) {
				m := reIostatTimestamp.FindStringSubmatch(cleanLine)
				if len(m) >= 4 {
					flushBlock()

					prefix := strings.TrimSpace(m[1])
					hh, _ := strconv.Atoi(m[2])
					mm, _ := strconv.Atoi(m[3])
					ss, _ := strconv.Atoi(m[4])
					ampm := ""
					if len(m) >= 6 && m[5] != "" {
						ampm = strings.ToUpper(strings.TrimSpace(m[5]))
					}

					if ampm == "PM" && hh < 12 {
						hh += 12
					} else if ampm == "AM" && hh == 12 {
						hh = 0
					}

					if lastHour >= 0 && hh < lastHour && (lastHour-hh) >= 12 {
						if d, err := time.Parse("2006-01-02", currDate); err == nil {
							currDate = d.AddDate(0, 0, 1).Format("2006-01-02")
						}
					}
					lastHour = hh

					if prefix != "" {
						if strings.Contains(prefix, "/") {
							parts := strings.Split(prefix, "/")
							if len(parts) == 3 {
								mo, _ := strconv.Atoi(parts[0])
								da, _ := strconv.Atoi(parts[1])
								yr, _ := strconv.Atoi(parts[2])
								if yr < 100 {
									yr += 2000
								}
								currDate = fmt.Sprintf("%04d-%02d-%02d", yr, mo, da)
							}
						} else if len(prefix) == 10 && prefix[4] == '-' {
							currDate = prefix
						}
					}

					currentTime = fmt.Sprintf("%s %02d:%02d:%02d", currDate, hh, mm, ss)

					if pCtx.EndTime != "" && currentTime > pCtx.EndTime {
						break
					}
					if pCtx.StartTime != "" && currentTime < pCtx.StartTime {
						inWindow = false
					} else {
						inWindow = true
					}
					continue
				}
			}
		}

		// 若行首为方括号、括号、井号等特殊前缀且未被识别为时间戳，直接跳过，杜绝任何方括号标签被当成设备
		if firstC == '[' || firstC == ']' || firstC == '(' || firstC == ')' || firstC == '#' || firstC == ';' {
			continue
		}

		if !inWindow {
			continue
		}

		if firstC == 'a' && strings.HasPrefix(line, "avg-cpu:") {
			continue
		}

		if (firstC == 'D' || firstC == 'd') && strings.HasPrefix(strings.ToLower(line), "device") {
			parts := strings.Fields(line)
			headers = make([]string, len(parts))
			for i, p := range parts {
				col := strings.ToLower(strings.TrimSuffix(p, ":"))
				headers[i] = col
				headerSeenCols[col] = true
			}
			continue
		}

		// 3. 必须在已探测到 Device 表头的前提下，才解析设备行
		if len(headers) == 0 {
			continue
		}

		parts := strings.Fields(line)
		if len(parts) != len(headers) {
			continue
		}

		dev := parts[0]
		// 必须是合法块设备名
		if !isValidDeviceName(dev) {
			continue
		}

		// 必须保证数据列包含至少一个合法浮点数值，杜绝文字行伪装
		hasValidNum := false
		for i := 1; i < len(parts); i++ {
			if _, err := strconv.ParseFloat(parts[i], 64); err == nil {
				hasValidNum = true
				break
			}
		}
		if !hasValidNum {
			continue
		}

		if !deviceSeen[dev] {
			deviceSeen[dev] = true
			deviceOrder = append(deviceOrder, dev)
			devMetrics[dev] = make(map[string][]float64)
			for metricKey := range defaultIostatMetricMap {
				// 仅对目标列分配内存，大幅削减堆开销
				if targetGroupFound && !activeMetricCols[metricKey] {
					continue
				}
				if len(timestamps) > 0 {
					devMetrics[dev][metricKey] = make([]float64, len(timestamps))
				} else {
					devMetrics[dev][metricKey] = make([]float64, 0, 1024)
				}
			}
		}

		if currentBlock[dev] == nil {
			currentBlock[dev] = make(map[string]float64)
		}

		for i := 1; i < len(parts); i++ {
			col := headers[i]
			if _, ok := defaultIostatMetricMap[col]; !ok {
				continue
			}
			// 核心优化：列投影剪枝！若当前只请求某单一分组，非目标指标直接跳过浮点解析
			if targetGroupFound && !activeMetricCols[col] {
				continue
			}
			if fv, err := strconv.ParseFloat(parts[i], 64); err == nil {
				currentBlock[dev][col] = math.Round(fv*100) / 100
			}
		}
	}

	flushBlock()

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading log file error: %w", err)
	}

	var series []model.ChartSeries
	sort.Strings(deviceOrder)

	for _, dev := range deviceOrder {
		devData := devMetrics[dev]
		for _, metricKey := range defaultIostatMetricOrder {
			meta, ok := defaultIostatMetricMap[metricKey]
			if !ok {
				continue
			}

			// 核心优化：对于“其他指标”分组，若该指标在日志表头中压根未打印出现过，直接跳过不生成系列
			if meta.Group == "其他指标" && !headerSeenCols[metricKey] {
				continue
			}

			vals := devData[metricKey]
			if len(vals) == 0 {
				continue
			}

			if len(vals) < len(timestamps) {
				pad := make([]float64, len(timestamps)-len(vals))
				vals = append(vals, pad...)
			} else if len(vals) > len(timestamps) {
				vals = vals[:len(timestamps)]
			}

			series = append(series, model.ChartSeries{
				Name:      fmt.Sprintf("%s %s", dev, meta.Label),
				Group:     meta.Group,
				Target:    dev,
				Metric:    metricKey,
				Unit:      meta.Unit,
				ChartType: "line",
				Tags:      map[string]string{"device": dev},
				Data:      vals,
			})
		}
	}

	// 无论当前是否下推过滤单组，Groups 元数据清单始终返回严格的 9 大性能维度体系，
	// 供前端渲染对应 Tab 标签；而 Series 仅包含当前目标分组的列数据。
	activeGroups := defaultIostatGroups

	rawTotal := len(timestamps)
	resp := &model.ChartDataResponse{
		Title:       "iostat 磁盘多维性能时序分析 (9 核心性能维度)",
		Description: "内核级原生零拷贝流式解析器，支持读写IOPS、读写时延、读写IO大小、磁盘利用率、队列深度及其他指标按需惰性下推与毫秒级渲染",
		XAxis: model.ChartXAxis{
			Label: "采样时间",
			Type:  "time",
			Data:  timestamps,
		},
		Groups:      activeGroups,
		Series:      series,
		Anomalies:   anomalies,
		TotalPoints: rawTotal,
	}

	if rawTotal > maxPoints {
		downsampledResp := downsampleMinMax(*resp, maxPoints)
		downsampledResp.Downsampled = true
		downsampledResp.Resolution = fmt.Sprintf("Go原生极速引擎 (降采样全景 %d点)", len(downsampledResp.XAxis.Data))
		resp = &downsampledResp
	} else {
		resp.Downsampled = false
		if rawTotal > 0 {
			resp.Resolution = fmt.Sprintf("Go原生极速引擎 (%d点)", rawTotal)
		} else {
			resp.Resolution = "无数据"
		}
	}

	if len(resp.XAxis.Data) > 0 {
		resp.StartTime = resp.XAxis.Data[0]
		resp.EndTime = resp.XAxis.Data[len(resp.XAxis.Data)-1]
	}

	// 针对各性能分组(读写IOPS/时延/利用率/队列深度等)启用自适应统计学一阶差分突变检测
	if len(resp.Anomalies) == 0 && len(resp.Series) > 0 && len(resp.XAxis.Data) > 0 {
		resp.Anomalies = DetectAnomalies(resp.XAxis.Data, resp.Series)
	}

	return resp, nil
}
