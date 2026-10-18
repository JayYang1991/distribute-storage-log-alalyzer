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
		if len(resp.Series) == 0 {
			return false, false, false, fmt.Errorf("series list is empty")
		}
		if len(resp.XAxis.Data) == 0 {
			return false, false, false, fmt.Errorf("xAxis timestamps are empty")
		}

		// 验证所有系列数据点数组与 X 轴严格等长
		xLen := len(resp.XAxis.Data)
		for _, s := range resp.Series {
			if len(s.Data) != xLen {
				return false, false, false, fmt.Errorf("series %s data length %d != xAxis length %d", s.Name, len(s.Data), xLen)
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
			// 在时序系列中精确匹配
			normSentTS := normalizeTimestamp(sent.Timestamp)
			tsIdx := -1
			for idx, ts := range resp.XAxis.Data {
				if normalizeTimestamp(ts) == normSentTS {
					tsIdx = idx
					break
				}
			}
			if tsIdx < 0 {
				return false, false, lateDetected, fmt.Errorf("sentinel [%s] (target=%s, metric=%s) timestamp %s not found in response",
					sent.Position, sent.Target, sent.Metric, sent.Timestamp)
			}

			// 匹配对应 target 与 metric 的系列
			var matchedSeries *model.ChartSeries
			for i := range resp.Series {
				s := &resp.Series[i]
				targetMatch := (s.Target == sent.Target || s.Tags["device"] == sent.Target ||
					s.Tags["owner"] == sent.Target || s.Tags["zone"] == sent.Target || s.Name == sent.Target || strings.HasPrefix(s.Name, sent.Target))
				if !targetMatch {
					continue
				}
				if sent.Metric != "" && s.Metric != "" && s.Metric != sent.Metric {
					continue
				}
				matchedSeries = s
				break
			}

			if matchedSeries == nil {
				// 若为热力图模式 (如 mpstat) 检查热力图核极值
				if resp.Heatmap != nil {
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

					// 校验确切时间桶与指标峰值保真度 (杜绝无条件 threshold mask)
					matchedTimeBucket := false
					for tIdx, ts := range resp.Heatmap.Timestamps {
						if normalizeTimestamp(ts) == normSentTS {
							matchedTimeBucket = true
							if coreIdx < len(resp.Heatmap.Matrix) && tIdx < len(resp.Heatmap.Matrix[coreIdx]) {
								actualVal := resp.Heatmap.Matrix[coreIdx][tIdx]
								if math.Abs(actualVal-sent.ExpectedValue) > 0.05 {
									return false, false, lateDetected, fmt.Errorf("sentinel [%s] (core=%s, ts=%s) heatmap value mismatch: expected %.2f, got %.2f",
										sent.Position, sent.Target, sent.Timestamp, sent.ExpectedValue, actualVal)
								}
							}
							break
						}
					}
					if !matchedTimeBucket {
						matchedSummary := false
						for _, cs := range resp.Heatmap.CoreSummaries {
							if cs.Core == sent.Target || cs.Core == "cpu"+sent.Target {
								if math.Abs(cs.PeakUtil-sent.ExpectedValue) <= 0.05 || math.Abs(cs.PeakUsr-sent.ExpectedValue) <= 0.05 {
									matchedSummary = true
									break
								}
							}
						}
						if !matchedSummary {
							return false, false, lateDetected, fmt.Errorf("sentinel [%s] (core=%s, ts=%s) time bucket or peak value %.2f not found in heatmap",
								sent.Position, sent.Target, sent.Timestamp, sent.ExpectedValue)
						}
					}
					continue
				}
				return false, false, lateDetected, fmt.Errorf("sentinel [%s] series (target=%s, metric=%s) not found in response",
					sent.Position, sent.Target, sent.Metric)
			}

			// 精确断言数值保真度
			actualVal := matchedSeries.Data[tsIdx]
			if math.Abs(actualVal-sent.ExpectedValue) > 0.05 {
				return false, false, lateDetected, fmt.Errorf("sentinel [%s] (target=%s, metric=%s, ts=%s) value mismatch: expected %.2f, got %.2f",
					sent.Position, sent.Target, sent.Metric, sent.Timestamp, sent.ExpectedValue, actualVal)
			}

			// 精确断言物理行号溯源 (若契约中要求行号，缺失或不符直接一票否决)
			if sent.LineNumber > 0 {
				var actualLine int
				if len(matchedSeries.LineNumbers) > tsIdx && matchedSeries.LineNumbers[tsIdx] > 0 {
					actualLine = matchedSeries.LineNumbers[tsIdx]
				} else {
					for j := range resp.Series {
						sOther := &resp.Series[j]
						if (sOther.Target == sent.Target || sOther.Name == sent.Target || strings.HasPrefix(sOther.Name, sent.Target)) &&
							len(sOther.LineNumbers) > tsIdx && sOther.LineNumbers[tsIdx] > 0 {
							actualLine = sOther.LineNumbers[tsIdx]
							break
						}
					}
					if actualLine == 0 && len(resp.XAxis.LineNumbers) > tsIdx && resp.XAxis.LineNumbers[tsIdx] > 0 {
						actualLine = resp.XAxis.LineNumbers[tsIdx]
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
		}
	}

	return true, true, lateDetected, nil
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
