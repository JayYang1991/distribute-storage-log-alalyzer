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
	{ID: "latency", Name: "时延指标 (ms)", Unit: "ms", Description: "读写/丢弃/刷盘响应耗时与服务时延 (r_await, w_await, d_await, f_await, await, svctm)"},
	{ID: "queue_size", Name: "IO 大小与队列", Unit: "KB", Description: "请求平均尺寸与队列深度积压 (rareq-sz, wareq-sz, dareq-sz, avgrq-sz, aqu-sz, avgqu-sz)"},
	{ID: "throughput", Name: "吞吐量与 IOPS", Unit: "IOPS / KB/s", Description: "每秒读写/丢弃/刷盘操作数与带宽 (r/s, w/s, d/s, f/s, rkB/s, wkB/s, dkB/s)"},
	{ID: "saturation", Name: "利用率与饱和度 (%)", Unit: "%", Description: "磁盘设备时间占用比与饱和度 (%util)"},
}

type iostatMetricInfo struct {
	Group string
	Label string
	Unit  string
}

var defaultIostatMetricMap = map[string]iostatMetricInfo{
	"r_await":  {"时延指标 (ms)", "读时延 (r_await)", "ms"},
	"w_await":  {"时延指标 (ms)", "写时延 (w_await)", "ms"},
	"d_await":  {"时延指标 (ms)", "丢弃时延 (d_await)", "ms"},
	"f_await":  {"时延指标 (ms)", "刷盘时延 (f_await)", "ms"},
	"await":    {"时延指标 (ms)", "平均响应时延 (await)", "ms"},
	"svctm":    {"时延指标 (ms)", "服务耗时 (svctm)", "ms"},
	"rareq-sz": {"IO 大小与队列", "读请求大小 (rareq-sz)", "KB"},
	"wareq-sz": {"IO 大小与队列", "写请求大小 (wareq-sz)", "KB"},
	"dareq-sz": {"IO 大小与队列", "丢弃请求大小 (dareq-sz)", "KB"},
	"avgrq-sz": {"IO 大小与队列", "平均扇区大小 (avgrq-sz)", "sectors"},
	"aqu-sz":   {"IO 大小与队列", "队列深度 (aqu-sz)", "ops"},
	"avgqu-sz": {"IO 大小与队列", "平均队列深度 (avgqu-sz)", "ops"},
	"r/s":      {"吞吐量与 IOPS", "读 IOPS (r/s)", "IOPS"},
	"w/s":      {"吞吐量与 IOPS", "写 IOPS (w/s)", "IOPS"},
	"d/s":      {"吞吐量与 IOPS", "丢弃 IOPS (d/s)", "IOPS"},
	"f/s":      {"吞吐量与 IOPS", "刷盘 IOPS (f/s)", "IOPS"},
	"rkB/s":    {"吞吐量与 IOPS", "读吞吐 (rkB/s)", "KB/s"},
	"wkB/s":    {"吞吐量与 IOPS", "写吞吐 (wkB/s)", "KB/s"},
	"dkB/s":    {"吞吐量与 IOPS", "丢弃吞吐 (dkB/s)", "KB/s"},
	"rMB/s":    {"吞吐量与 IOPS", "读吞吐 (rMB/s)", "MB/s"},
	"wMB/s":    {"吞吐量与 IOPS", "写吞吐 (wMB/s)", "MB/s"},
	"dMB/s":    {"吞吐量与 IOPS", "丢弃吞吐 (dMB/s)", "MB/s"},
	"rsec/s":   {"吞吐量与 IOPS", "读扇区率 (rsec/s)", "sec/s"},
	"wsec/s":   {"吞吐量与 IOPS", "写扇区率 (wsec/s)", "sec/s"},
	"%util":    {"利用率与饱和度 (%)", "磁盘利用率 (%util)", "%"},
}

var (
	reLinuxDateHeader = regexp.MustCompile(`Linux\s+.*?(\d{1,2}/\d{1,2}/\d{2,4}|\d{4}-\d{2}-\d{2})`)
	reIostatTimestamp = regexp.MustCompile(`(?i)^(?:Time:\s+)?(.*?)(?:^|\s+)(\d{1,2}):(\d{2}):(\d{2})\s*([AP]M)?`)
)

func (p *iostatNativeParser) ParseStream(ctx context.Context, pCtx NativeParseContext) (*model.ChartDataResponse, error) {
	file, err := os.Open(pCtx.TargetFilePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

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

	var (
		lastHour       = -1
		currentTime    = ""
		inWindow       = true
		headers        []string
		timestamps     []string
		anomalies      []model.ChartAnomaly
		lineIdx        int64
		hasCheckedDate = false

		devMetrics   = make(map[string]map[string][]float64)
		deviceOrder  []string
		deviceSeen   = make(map[string]bool)
		currentBlock = make(map[string]map[string]float64)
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

			for metricKey := range defaultIostatMetricMap {
				var val float64
				if blockVals != nil {
					val = blockVals[metricKey]
				}
				devData[metricKey] = append(devData[metricKey], val)

				if metricKey == "%util" && val >= 85.0 {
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

		if !hasCheckedDate && firstC == 'L' && strings.HasPrefix(line, "Linux ") {
			if lm := reLinuxDateHeader.FindStringSubmatch(line); len(lm) >= 2 {
				rawD := lm[1]
				if strings.Contains(rawD, "/") {
					parts := strings.Split(rawD, "/")
					if len(parts) == 3 {
						mo, _ := strconv.Atoi(parts[0])
						da, _ := strconv.Atoi(parts[1])
						yr, _ := strconv.Atoi(parts[2])
						if yr < 100 {
							yr += 2000
						}
						currDate = fmt.Sprintf("%04d-%02d-%02d", yr, mo, da)
					}
				} else if strings.Contains(rawD, "-") {
					currDate = rawD
				}
			}
			hasCheckedDate = true
			continue
		}

		if (firstC == 'T' && strings.HasPrefix(line, "Time:")) || (firstC >= '0' && firstC <= '9') {
			if tm := reIostatTimestamp.FindStringSubmatch(line); len(tm) >= 5 {
				flushBlock()

				prefix := strings.TrimSpace(tm[1])
				hh, _ := strconv.Atoi(tm[2])
				mm, _ := strconv.Atoi(tm[3])
				ss, _ := strconv.Atoi(tm[4])
				ampm := strings.ToUpper(tm[5])

				if ampm == "PM" && hh < 12 {
					hh += 12
				} else if ampm == "AM" && hh == 12 {
					hh = 0
				}

				if lastHour >= 22 && hh <= 3 {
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
				headers[i] = strings.ToLower(strings.TrimSuffix(p, ":"))
			}
			continue
		}

		parts := strings.Fields(line)
		if len(parts) < 2 {
			continue
		}

		dev := parts[0]
		if dev[0] >= '0' && dev[0] <= '9' {
			continue
		}

		if !deviceSeen[dev] {
			deviceSeen[dev] = true
			deviceOrder = append(deviceOrder, dev)
			devMetrics[dev] = make(map[string][]float64)
			for metricKey := range defaultIostatMetricMap {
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

		if len(headers) > 0 && len(headers) == len(parts) {
			for i := 1; i < len(parts); i++ {
				col := headers[i]
				if _, ok := defaultIostatMetricMap[col]; ok {
					if fv, err := strconv.ParseFloat(parts[i], 64); err == nil {
						currentBlock[dev][col] = math.Round(fv*100) / 100
					}
				}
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
		for metricKey, meta := range defaultIostatMetricMap {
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

	rawTotal := len(timestamps)
	resp := &model.ChartDataResponse{
		Title:       "iostat 磁盘多维性能时序分析 (IOPS/时延/吞吐/利用率)",
		Description: "全面解析 iostat 输出，支持全部磁盘在时延、队列、吞吐量与饱和度四维分组隔离下监控",
		XAxis: model.ChartXAxis{
			Label: "采样时间",
			Type:  "time",
			Data:  timestamps,
		},
		Groups:      defaultIostatGroups,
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

	return resp, nil
}
