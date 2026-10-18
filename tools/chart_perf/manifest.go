package main

import (
	"fmt"
	"math"
	"strings"

	"dist-log-analyzer/internal/model"
)

// Sentinel 代表注入到日志数据集中的确定性尖峰与后半段标记
type Sentinel struct {
	Position      string  `json:"position"`       // "first" | "middle" | "end"
	Target        string  `json:"target"`         // 设备名、CPU核心、所有者或点位名
	Metric        string  `json:"metric"`         // 目标指标代号
	ExpectedValue float64 `json:"expected_value"` // 预期的极值突变数值阈值
	Timestamp     string  `json:"timestamp"`      // 注入的时间戳
	LineNumber    int64   `json:"line_number"`    // 注入的物理行号
}

// FixtureManifest 记录数据集生成的确定性契约清单
type FixtureManifest struct {
	EngineID            string     `json:"engine_id"`
	FileSizeBytes       int64      `json:"file_size_bytes"`
	ExpectedSampleCount int64      `json:"expected_sample_count"` // 期望采样点总数 (中断为 N-1)
	ExpectedStartTime   string     `json:"expected_start_time"`   // 首个有效采样时间戳
	ExpectedEndTime     string     `json:"expected_end_time"`     // 最后一个有效采样时间戳 (非 EOF 后)
	ExpectedLateTarget  string     `json:"expected_late_target"`  // 后半程新出现的动态目标
	Sentinels           []Sentinel `json:"sentinels"`             // 注入的确定性早中晚标记列表
}

// normalizeTimestamp 规范化时间戳精度，移除全零小数后缀 (如 .000000)，杜绝松散前缀匹配
func normalizeTimestamp(ts string) string {
	ts = strings.TrimSpace(ts)
	if dotIdx := strings.LastIndex(ts, "."); dotIdx > 0 {
		frac := ts[dotIdx+1:]
		allZeros := true
		for _, c := range frac {
			if c != '0' {
				allZeros = false
				break
			}
		}
		if allZeros {
			return ts[:dotIdx]
		}
	}
	return ts
}

// ValidateResponseAgainstManifest 针对输出报文与生成清单进行端到端严格真实性断言
func ValidateResponseAgainstManifest(engineID string, resp *model.ChartDataResponse, manifest *FixtureManifest) (bool, bool, bool, error) {
	if resp == nil {
		return false, false, false, fmt.Errorf("response is nil")
	}

	normID := NormalizeEngineID(engineID)

	// 1. 严格模式下必须提供 Manifest 契约，缺失直接判为 INVALID
	if manifest == nil {
		return false, false, false, fmt.Errorf("manifest is required and must not be nil in strict mode")
	}

	// 2. 契约中必须包含非零期望采样总数
	if manifest.ExpectedSampleCount <= 0 {
		return false, false, false, fmt.Errorf("manifest ExpectedSampleCount must be > 0, got %d", manifest.ExpectedSampleCount)
	}

	// 3. 必须恰好包含 3 个早中晚哨兵标记 (first, middle, end)
	if len(manifest.Sentinels) != 3 {
		return false, false, false, fmt.Errorf("manifest requires exactly 3 sentinels (first, middle, end), got %d", len(manifest.Sentinels))
	}
	hasFirst := false
	hasMid := false
	hasEnd := false
	for _, s := range manifest.Sentinels {
		switch s.Position {
		case "first":
			hasFirst = true
		case "middle":
			hasMid = true
		case "end":
			hasEnd = true
		}
	}
	if !hasFirst || !hasMid || !hasEnd {
		return false, false, false, fmt.Errorf("manifest sentinels must contain positions 'first', 'middle', and 'end'")
	}

	// 4. 结构与非空形状断言 (防止空报文被误判为极速 PASS)
	if normID == "perf" {
		if resp.Flamegraph == nil || resp.Flamegraph.Root == nil {
			return false, false, false, fmt.Errorf("perf flamegraph root is missing")
		}
		if resp.Flamegraph.TotalSamples <= 0 {
			return false, false, false, fmt.Errorf("perf total samples must be > 0")
		}
		if countFlameNodes(resp.Flamegraph.Root) <= 1 {
			return false, false, false, fmt.Errorf("perf flamegraph has insufficient nodes")
		}

		// 断言 perf 采样总权重与 ExpectedSampleCount 绝对一致
		if resp.Flamegraph.TotalSamples != manifest.ExpectedSampleCount {
			return false, false, false, fmt.Errorf("perf total weighted samples mismatch: expected %d, got %d",
				manifest.ExpectedSampleCount, resp.Flamegraph.TotalSamples)
		}
	} else {
		if len(resp.Series) == 0 && resp.Heatmap == nil {
			return false, false, false, fmt.Errorf("series list is empty")
		}
		if len(resp.XAxis.Data) == 0 && (resp.Heatmap == nil || len(resp.Heatmap.Timestamps) == 0) {
			return false, false, false, fmt.Errorf("xAxis timestamps are empty")
		}

		// 验证所有系列数据点数组与 X 轴严格等长
		xLen := len(resp.XAxis.Data)
		for _, s := range resp.Series {
			if len(s.Data) != xLen {
				return false, false, false, fmt.Errorf("series %s data length %d != xAxis length %d", s.Name, len(s.Data), xLen)
			}
		}

		if resp.Heatmap != nil {
			if len(resp.Heatmap.Cores) > 0 && len(resp.Heatmap.Matrix) < len(resp.Heatmap.Cores) {
				return false, false, false, fmt.Errorf("heatmap core index out of bounds for matrix: rows %d < cores %d",
					len(resp.Heatmap.Matrix), len(resp.Heatmap.Cores))
			}
			for rIdx, row := range resp.Heatmap.Matrix {
				for cIdx, val := range row {
					if math.IsNaN(val) || math.IsInf(val, 0) {
						return false, false, false, fmt.Errorf("heatmap matrix cell [%d][%d] is non-finite: %v", rIdx, cIdx, val)
					}
				}
			}
			if resp.Heatmap.Dimensions != nil {
				for dimName, dim := range resp.Heatmap.Dimensions {
					if len(resp.Heatmap.Cores) > 0 && len(dim.Matrix) < len(resp.Heatmap.Cores) {
						return false, false, false, fmt.Errorf("heatmap dimension %s core index out of bounds: rows %d < cores %d",
							dimName, len(dim.Matrix), len(resp.Heatmap.Cores))
					}
					for rIdx, row := range dim.Matrix {
						for cIdx, val := range row {
							if math.IsNaN(val) || math.IsInf(val, 0) {
								return false, false, false, fmt.Errorf("heatmap dimension %s matrix cell [%d][%d] is non-finite: %v", dimName, rIdx, cIdx, val)
							}
						}
					}
				}
			}
		}

		// 断言原始全量采样总数 TotalPoints 与 ExpectedSampleCount 严格一致 (验证整文件完全消费)
		if int64(resp.TotalPoints) != manifest.ExpectedSampleCount {
			return false, false, false, fmt.Errorf("total raw points mismatch: expected %d, got %d",
				manifest.ExpectedSampleCount, resp.TotalPoints)
		}

		// 时间覆盖边界校验 (即使 Downsampled=true 也必须证明首尾时间跨度完整覆盖)
		firstTS := resp.XAxis.Data[0]
		lastTS := resp.XAxis.Data[len(resp.XAxis.Data)-1]
		if firstTS == "" || lastTS == "" {
			return false, false, false, fmt.Errorf("empty XAxis start or end timestamp")
		}

		if manifest.ExpectedStartTime != "" {
			normExpectedStart := normalizeTimestamp(manifest.ExpectedStartTime)
			normActualStart := normalizeTimestamp(firstTS)
			if normExpectedStart != normActualStart {
				return false, false, false, fmt.Errorf("start time mismatch: expected %s, got %s", normExpectedStart, normActualStart)
			}
		}
		if manifest.ExpectedEndTime != "" {
			normExpectedEnd := normalizeTimestamp(manifest.ExpectedEndTime)
			normActualEnd := normalizeTimestamp(lastTS)
			if normExpectedEnd != normActualEnd {
				return false, false, false, fmt.Errorf("end time mismatch: expected %s, got %s", normExpectedEnd, normActualEnd)
			}
		}
	}

	// 5. 动态后半段目标检出校验 (LateTargetDetected)
	lateDetected := false
	if manifest.ExpectedLateTarget == "" {
		lateDetected = true
	} else {
		switch normID {
		case "perf":
			if resp.Flamegraph != nil {
				for _, p := range resp.Flamegraph.Processes {
					if p == manifest.ExpectedLateTarget {
						lateDetected = true
						break
					}
				}
				if !lateDetected {
					for _, f := range resp.Flamegraph.TopFunctions {
						if f.Name == manifest.ExpectedLateTarget || strings.Contains(f.Name, manifest.ExpectedLateTarget) {
							lateDetected = true
							break
						}
					}
				}
				if !lateDetected && resp.Flamegraph.Root != nil {
					lateDetected = findFlameNodeName(resp.Flamegraph.Root, manifest.ExpectedLateTarget)
				}
			}
		case "mpstat":
			if resp.Heatmap != nil {
				for _, c := range resp.Heatmap.Cores {
					if c == manifest.ExpectedLateTarget || strings.Contains(c, manifest.ExpectedLateTarget) {
						lateDetected = true
						break
					}
				}
			}
			if !lateDetected {
				for _, s := range resp.Series {
					if s.Target == manifest.ExpectedLateTarget || strings.Contains(s.Name, manifest.ExpectedLateTarget) {
						lateDetected = true
						break
					}
				}
			}
		case "interrupts":
			for _, s := range resp.Series {
				if s.Target == manifest.ExpectedLateTarget || s.Tags["device"] == manifest.ExpectedLateTarget || s.Tags["irq"] == manifest.ExpectedLateTarget {
					lateDetected = true
					break
				}
			}
		case "ipcs":
			for _, s := range resp.Series {
				if s.Target == manifest.ExpectedLateTarget || s.Tags["owner"] == manifest.ExpectedLateTarget {
					lateDetected = true
					break
				}
			}
		case "pump":
			for _, s := range resp.Series {
				if s.Target == manifest.ExpectedLateTarget || s.Name == manifest.ExpectedLateTarget || strings.Contains(s.Name, manifest.ExpectedLateTarget) {
					lateDetected = true
					break
				}
			}
		default:
			for _, s := range resp.Series {
				if s.Target == manifest.ExpectedLateTarget || strings.Contains(s.Name, manifest.ExpectedLateTarget) {
					lateDetected = true
					break
				}
			}
		}
	}

	if !lateDetected {
		return false, false, false, fmt.Errorf("late target %q was not detected in output series or heatmap", manifest.ExpectedLateTarget)
	}

	// 6. 确定性注入哨兵保真精确校验 (SpikeRetained)
	// 严格断言 exact target + metric + value (允许 0.05 浮点舍入) + corresponding timestamp + physical line number
	for _, sent := range manifest.Sentinels {
		if normID == "perf" {
			nodeVal := findFlameNodeExactWeight(resp.Flamegraph.Root, sent.Target)
			if nodeVal < 0 {
				return false, false, lateDetected, fmt.Errorf("perf sentinel target %s not found in flamegraph", sent.Target)
			}
			expectedWeight := int64(sent.ExpectedValue)
			if nodeVal != expectedWeight {
				return false, false, lateDetected, fmt.Errorf("perf sentinel target %s weight mismatch: expected %d, got %d",
					sent.Target, expectedWeight, nodeVal)
			}
		} else {
			normSentTS := normalizeTimestamp(sent.Timestamp)

			// 优先在 Series 中进行严格字面校验 (literal series proof)
			var matchedSeries *model.ChartSeries
			var seriesTSIdx int = -1

			// 寻找时间戳索引
			tsIdx := -1
			for idx, ts := range resp.XAxis.Data {
				if normalizeTimestamp(ts) == normSentTS {
					tsIdx = idx
					break
				}
			}

			if tsIdx >= 0 {
				for i := range resp.Series {
					s := &resp.Series[i]
					targetMatch := (s.Target == sent.Target || s.Tags["device"] == sent.Target ||
						s.Tags["owner"] == sent.Target || s.Tags["zone"] == sent.Target || s.Tags["irq"] == sent.Target ||
						s.Name == sent.Target || matchSeriesExactTarget(s.Name, sent.Target))
					if !targetMatch {
						continue
					}
					if sent.Metric != "" && s.Metric != "" && s.Metric != sent.Metric {
						// 允许指标别名映射 (如 rx_kb -> rxkB/s 或 irq -> irq_158)
						if !isMetricCompatible(sent.Metric, s.Metric) {
							continue
						}
					}
					matchedSeries = s
					seriesTSIdx = tsIdx
					break
				}
			}

			if resp.Heatmap != nil {
				// 热力图严格契约验证 (fail-closed, 杜绝无条件全局 PeakSummary 穿透)
				foundCore := false
				var coreIdx int = -1
				for idx, c := range resp.Heatmap.Cores {
					if c == sent.Target || c == "cpu"+sent.Target {
						foundCore = true
						coreIdx = idx
						break
					}
				}
				if !foundCore {
					return false, false, lateDetected, fmt.Errorf("sentinel [%s] target core %s not found in heatmap cores",
						sent.Position, sent.Target)
				}

				// 匹配指标维度矩阵
				dimName := mapMetricToHeatmapDim(sent.Metric)
				var matrix [][]float64
				if resp.Heatmap.Dimensions != nil {
					if dim, ok := resp.Heatmap.Dimensions[dimName]; ok && len(dim.Matrix) > 0 {
						matrix = dim.Matrix
					}
				}
				if len(matrix) == 0 && (resp.Heatmap.MetricDimension == dimName || resp.Heatmap.Metric == dimName || resp.Heatmap.Metric == sent.Metric) {
					matrix = resp.Heatmap.Matrix
				}
				if len(matrix) == 0 {
					return false, false, lateDetected, fmt.Errorf("sentinel [%s] metric dimension %q not found in heatmap dimensions or active matrix",
						sent.Position, dimName)
				}
				if coreIdx >= len(matrix) {
					return false, false, lateDetected, fmt.Errorf("sentinel [%s] core index %d out of bounds for heatmap matrix (len %d)",
						sent.Position, coreIdx, len(matrix))
				}

				// 定位包含目标时间戳的确切时间分桶
				matchedBucketIdx := -1
				if len(resp.Heatmap.Timestamps) > 0 {
					firstTS := normalizeTimestamp(resp.Heatmap.Timestamps[0])
					if normSentTS < firstTS || (len(resp.Heatmap.Timestamps) == 1 && normSentTS != firstTS) {
						// 明显在时间范围外
					} else {
						for tIdx, ts := range resp.Heatmap.Timestamps {
							normTS := normalizeTimestamp(ts)
							if normTS == normSentTS {
								matchedBucketIdx = tIdx
								break
							}
							if tIdx+1 < len(resp.Heatmap.Timestamps) {
								nextTS := normalizeTimestamp(resp.Heatmap.Timestamps[tIdx+1])
								if normTS <= normSentTS && normSentTS < nextTS {
									matchedBucketIdx = tIdx
									break
								}
							} else if normTS <= normSentTS {
								matchedBucketIdx = tIdx
								break
							}
						}
					}
				}

				if matchedBucketIdx < 0 || matchedBucketIdx >= len(matrix[coreIdx]) {
					return false, false, lateDetected, fmt.Errorf("sentinel [%s] (core=%s, ts=%s) time bucket not found in heatmap timestamps",
						sent.Position, sent.Target, sent.Timestamp)
				}

				actualVal := matrix[coreIdx][matchedBucketIdx]
				if math.IsNaN(actualVal) || math.IsInf(actualVal, 0) {
					return false, false, lateDetected, fmt.Errorf("sentinel [%s] (core=%s, ts=%s, bucket=%d) heatmap cell is non-finite: %v",
						sent.Position, sent.Target, sent.Timestamp, matchedBucketIdx, actualVal)
				}
				if math.Abs(actualVal-sent.ExpectedValue) > 0.05 {
					return false, false, lateDetected, fmt.Errorf("sentinel [%s] (core=%s, ts=%s, bucket=%d) heatmap value mismatch: expected %.2f, got %.2f",
						sent.Position, sent.Target, sent.Timestamp, matchedBucketIdx, sent.ExpectedValue, actualVal)
				}

				// 热力图哨兵行号溯源性校验 (严格闭环: 当哨兵指定 LineNumber 时，必须有证据链证实关联物理行号，严禁 len(Series)==0 静默跳过)
				if sent.LineNumber > 0 {
					foundLineProvenance := false
					for _, s := range resp.Series {
						if (s.Target == sent.Target || s.Target == "cpu"+sent.Target) && len(s.LineNumbers) > 0 {
							for lIdx, lNum := range s.LineNumbers {
								if lIdx < len(resp.XAxis.Data) && normalizeTimestamp(resp.XAxis.Data[lIdx]) == normSentTS {
									if lNum > 0 && lNum == int(sent.LineNumber) {
										foundLineProvenance = true
										break
									}
								}
							}
						}
					}
					if !foundLineProvenance && len(resp.XAxis.LineNumbers) > 0 {
						for lIdx, lNum := range resp.XAxis.LineNumbers {
							if lIdx < len(resp.XAxis.Data) && normalizeTimestamp(resp.XAxis.Data[lIdx]) == normSentTS {
								if lNum > 0 && lNum == int(sent.LineNumber) {
									foundLineProvenance = true
									break
								}
							}
						}
					}
					if !foundLineProvenance && resp.Heatmap != nil {
						// 检查主矩阵或维度矩阵中的单元格行号溯源 (LineMatrix)
						if coreIdx >= 0 && len(resp.Heatmap.LineMatrix) > coreIdx && len(resp.Heatmap.LineMatrix[coreIdx]) > matchedBucketIdx {
							if resp.Heatmap.LineMatrix[coreIdx][matchedBucketIdx] == int(sent.LineNumber) {
								foundLineProvenance = true
							}
						}
						if !foundLineProvenance && resp.Heatmap.Dimensions != nil {
							if dim, ok := resp.Heatmap.Dimensions[dimName]; ok && coreIdx >= 0 && len(dim.LineMatrix) > coreIdx && len(dim.LineMatrix[coreIdx]) > matchedBucketIdx {
								if dim.LineMatrix[coreIdx][matchedBucketIdx] == int(sent.LineNumber) {
									foundLineProvenance = true
								}
							}
						}
						// 检查单核/单盘全局统计汇总中的峰值行号溯源 (PeakLine)
						if !foundLineProvenance {
							for _, cs := range resp.Heatmap.CoreSummaries {
								if (cs.Core == sent.Target || cs.Core == "cpu"+sent.Target) && cs.PeakLine == int(sent.LineNumber) {
									foundLineProvenance = true
									break
								}
							}
						}
						if !foundLineProvenance {
							for _, ds := range resp.Heatmap.DeviceSummaries {
								if (ds.Device == sent.Target || ds.Device == "cpu"+sent.Target) && ds.PeakLine == int(sent.LineNumber) {
									foundLineProvenance = true
									break
								}
							}
						}
					}
					if !foundLineProvenance {
						return false, false, lateDetected, fmt.Errorf("sentinel [%s] (core=%s, ts=%s) missing required line provenance for heatmap: expected line %d",
							sent.Position, sent.Target, sent.Timestamp, sent.LineNumber)
					}
				}
			}

			if matchedSeries != nil {
				// 精确断言数值保真度
				actualVal := matchedSeries.Data[seriesTSIdx]
				if math.Abs(actualVal-sent.ExpectedValue) > 0.05 {
					return false, false, lateDetected, fmt.Errorf("sentinel [%s] (target=%s, metric=%s, ts=%s) value mismatch: expected %.2f, got %.2f",
						sent.Position, sent.Target, sent.Metric, sent.Timestamp, sent.ExpectedValue, actualVal)
				}

				// 精确断言物理行号溯源 (若契约中要求行号，缺失或不符直接一票否决)
				if sent.LineNumber > 0 {
					var actualLine int
					if len(matchedSeries.LineNumbers) > seriesTSIdx && matchedSeries.LineNumbers[seriesTSIdx] > 0 {
						actualLine = matchedSeries.LineNumbers[seriesTSIdx]
					} else {
						for j := range resp.Series {
							sOther := &resp.Series[j]
							if (sOther.Target == sent.Target || sOther.Name == sent.Target || matchSeriesExactTarget(sOther.Name, sent.Target)) &&
								len(sOther.LineNumbers) > seriesTSIdx && sOther.LineNumbers[seriesTSIdx] > 0 {
								actualLine = sOther.LineNumbers[seriesTSIdx]
								break
							}
						}
						if actualLine == 0 && len(resp.XAxis.LineNumbers) > seriesTSIdx && resp.XAxis.LineNumbers[seriesTSIdx] > 0 {
							actualLine = resp.XAxis.LineNumbers[seriesTSIdx]
						}
					}
					if actualLine <= 0 {
						return false, false, lateDetected, fmt.Errorf("sentinel [%s] (target=%s, metric=%s, ts=%s) missing required line provenance: expected line %d, got 0",
							sent.Position, sent.Target, sent.Metric, sent.Timestamp, sent.LineNumber)
					}
					if actualLine != int(sent.LineNumber) {
						return false, false, lateDetected, fmt.Errorf("sentinel [%s] (target=%s, metric=%s, ts=%s) line number mismatch: expected %d, got %d",
							sent.Position, sent.Target, sent.Metric, sent.Timestamp, sent.LineNumber, actualLine)
					}
				}
			} else if resp.Heatmap == nil {
				if tsIdx < 0 {
					return false, false, lateDetected, fmt.Errorf("sentinel [%s] (target=%s, metric=%s) timestamp %s not found in response",
						sent.Position, sent.Target, sent.Metric, sent.Timestamp)
				}
				return false, false, lateDetected, fmt.Errorf("sentinel [%s] series (target=%s, metric=%s) not found in response",
					sent.Position, sent.Target, sent.Metric)
			}
		}
	}

	return true, true, lateDetected, nil
}

func matchSeriesExactTarget(seriesName, sentTarget string) bool {
	if seriesName == sentTarget {
		return true
	}
	if strings.HasPrefix(seriesName, sentTarget) {
		rem := seriesName[len(sentTarget):]
		if len(rem) > 0 && (rem[0] == ' ' || rem[0] == '(' || rem[0] == '-' || rem[0] == ':' || rem[0] == '_') {
			return true
		}
	}
	return false
}

func isMetricCompatible(sentMetric, seriesMetric string) bool {
	if sentMetric == seriesMetric {
		return true
	}
	sLow := strings.ToLower(sentMetric)
	serLow := strings.ToLower(seriesMetric)
	if sLow == serLow {
		return true
	}
	if (sLow == "rx_kb" && strings.HasPrefix(serLow, "rxkb")) ||
		(sLow == "tx_kb" && strings.HasPrefix(serLow, "txkb")) ||
		(sLow == "irq" && strings.HasPrefix(serLow, "irq_")) ||
		(sLow == "used_kb" && serLow == "used_kb") {
		return true
	}
	return false
}

func mapMetricToHeatmapDim(metric string) string {
	m := strings.ToLower(metric)
	switch m {
	case "cpu_user", "usr", "user", "%usr":
		return "user"
	case "cpu_sys", "sys", "kernel", "%sys":
		return "kernel"
	case "cpu_wait_steal", "iowait", "io", "%iowait":
		return "io"
	case "cpu_util", "util", "%util":
		return "util"
	case "read_latency", "r_await":
		return "read_latency"
	case "write_latency", "w_await":
		return "write_latency"
	case "read_iops", "r/s":
		return "read_iops"
	case "write_iops", "w/s":
		return "write_iops"
	default:
		return m
	}
}

func findFlameNodeName(node *model.FlameGraphNode, name string) bool {
	if node == nil {
		return false
	}
	if node.Name == name || strings.Contains(node.Name, name) {
		return true
	}
	for _, ch := range node.Children {
		if findFlameNodeName(ch, name) {
			return true
		}
	}
	return false
}

func findFlameNodeExactWeight(node *model.FlameGraphNode, target string) int64 {
	if node == nil {
		return -1
	}
	if node.Name == target {
		return node.Value
	}
	for _, ch := range node.Children {
		if val := findFlameNodeExactWeight(ch, target); val >= 0 {
			return val
		}
	}
	return -1
}
