package worker

import (
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	"dist-log-analyzer/internal/model"
)

// DeviceMatcher 提供高性能多模式设备与监控对象匹配与过滤
type DeviceMatcher struct {
	includeRegex *regexp.Regexp
	excludeRegex *regexp.Regexp
	IncludeRaw   string
	ExcludeRaw   string
}

// CompileDeviceMatcher 编译包含与排除规则 (支持正则与逗号分隔通配符)
func CompileDeviceMatcher(includePat, excludePat string) (*DeviceMatcher, error) {
	includePat = strings.TrimSpace(includePat)
	excludePat = strings.TrimSpace(excludePat)

	var incRe, excRe *regexp.Regexp
	var err error

	if includePat != "" {
		incRe, err = compilePattern(includePat)
		if err != nil {
			return nil, fmt.Errorf("invalid include pattern '%s': %w", includePat, err)
		}
	}

	if excludePat != "" {
		excRe, err = compilePattern(excludePat)
		if err != nil {
			return nil, fmt.Errorf("invalid exclude pattern '%s': %w", excludePat, err)
		}
	}

	return &DeviceMatcher{
		includeRegex: incRe,
		excludeRegex: excRe,
		IncludeRaw:   includePat,
		ExcludeRaw:   excludePat,
	}, nil
}

// compilePattern 将用户输入的字符串智能编译为正则表达式
// 支持：
// 1. 标准正则，如 ^(loop|dm-|ram|sr).*$ 或 (?i)^(sd|nvme)
// 2. 逗号分隔的通配符/设备名列表，如 "loop*, dm-*, ram*, sr*" 或 "lo, docker*, veth*"
func compilePattern(pat string) (*regexp.Regexp, error) {
	pat = strings.TrimSpace(pat)
	if pat == "" {
		return nil, nil
	}

	// 若包含逗号，则一定是列表格式
	if strings.Contains(pat, ",") {
		parts := strings.Split(pat, ",")
		var reParts []string
		for _, part := range parts {
			trimmed := strings.TrimSpace(part)
			if trimmed == "" {
				continue
			}
			reParts = append(reParts, tokenToRegex(trimmed))
		}
		if len(reParts) == 0 {
			return nil, nil
		}
		expr := fmt.Sprintf("(?i)^(?:%s)$", strings.Join(reParts, "|"))
		return regexp.Compile(expr)
	}

	// 不包含逗号：检查是否为直接合法的正则
	if strings.HasPrefix(pat, "^") || strings.HasPrefix(pat, "(?") || strings.Contains(pat, "|") || strings.HasSuffix(pat, "$") {
		if re, err := regexp.Compile("(?i)" + pat); err == nil {
			return re, nil
		}
	}

	// 否则作为单 token (含 * 通配符或精确名称)
	expr := fmt.Sprintf("(?i)^%s$", tokenToRegex(pat))
	return regexp.Compile(expr)
}

// tokenToRegex 将单个通配符表达 (如 loop* 或 eth?) 转换为正则片段
func tokenToRegex(token string) string {
	// 如果本身已经是完整的正则子表达式，直接返回
	if strings.HasPrefix(token, "^") && strings.HasSuffix(token, "$") {
		return token[1 : len(token)-1]
	}

	var sb strings.Builder
	for i := 0; i < len(token); i++ {
		c := token[i]
		switch c {
		case '*':
			sb.WriteString(".*")
		case '?':
			sb.WriteString(".")
		case '.', '+', '(', ')', '[', ']', '{', '}', '^', '$', '|', '\\':
			sb.WriteByte('\\')
			sb.WriteByte(c)
		default:
			sb.WriteByte(c)
		}
	}
	return sb.String()
}

// IsActive 判断当前匹配器是否设置了有效过滤条件
func (m *DeviceMatcher) IsActive() bool {
	if m == nil {
		return false
	}
	return m.includeRegex != nil || m.excludeRegex != nil
}

// Matches 判定指定设备/对象是否允许通过 (true: 保留; false: 过滤丢弃)
func (m *DeviceMatcher) Matches(device string) bool {
	if m == nil || !m.IsActive() {
		return true
	}
	device = strings.TrimSpace(device)
	if device == "" {
		return true
	}

	// 1. 若命中排除模式，直接丢弃
	if m.excludeRegex != nil && m.excludeRegex.MatchString(device) {
		return false
	}

	// 2. 若设置了包含模式且未命中包含，直接丢弃
	if m.includeRegex != nil && !m.includeRegex.MatchString(device) {
		return false
	}

	return true
}

// FilterChartResponseByDevice 对已解析生成的时序图表响应载荷进行设备过滤
func FilterChartResponseByDevice(resp *model.ChartDataResponse, matcher *DeviceMatcher) *model.ChartDataResponse {
	if resp == nil || matcher == nil || !matcher.IsActive() {
		return resp
	}

	originalDevices := make(map[string]bool)
	remainingDevices := make(map[string]bool)

	// 1. 过滤 Series 系列
	var newSeries []model.ChartSeries
	for _, s := range resp.Series {
		target := extractDeviceFromSeries(&s)
		if target != "" {
			originalDevices[target] = true
			if !matcher.Matches(target) {
				continue
			}
			remainingDevices[target] = true
		}
		newSeries = append(newSeries, s)
	}
	resp.Series = newSeries

	// 2. 过滤 Heatmap 热力图 (多核 CPU 或多磁盘全景)
	if resp.Heatmap != nil {
		hm := resp.Heatmap

		// hm.Cores 对应矩阵每行的设备/核心名，hm.Matrix[i] 对应行数据
		var newCores []string
		var newMatrix [][]float64
		for i, c := range hm.Cores {
			originalDevices[c] = true
			if !matcher.Matches(c) {
				continue
			}
			remainingDevices[c] = true
			newCores = append(newCores, c)
			if i < len(hm.Matrix) {
				newMatrix = append(newMatrix, hm.Matrix[i])
			}
		}
		hm.Cores = newCores
		hm.Matrix = newMatrix

		// 过滤 Summaries (单盘/单核诊断汇总)
		if len(hm.DeviceSummaries) > 0 {
			var newSums []model.ChartDeviceSummary
			for _, s := range hm.DeviceSummaries {
				if matcher.Matches(s.Device) {
					newSums = append(newSums, s)
				}
			}
			hm.DeviceSummaries = newSums
		}
		if len(hm.CoreSummaries) > 0 {
			var newCoreSums []model.ChartCoreSummary
			for _, s := range hm.CoreSummaries {
				if matcher.Matches(s.Core) {
					newCoreSums = append(newCoreSums, s)
				}
			}
			hm.CoreSummaries = newCoreSums
		}

		// 若过滤后行发生了变化，重新计算热力图分位数概览带 (Quantiles)
		if len(hm.Matrix) > 0 && len(hm.Timestamps) > 0 {
			timeCount := len(hm.Timestamps)
			maxSeries := make([]float64, timeCount)
			p95Series := make([]float64, timeCount)
			avgSeries := make([]float64, timeCount)
			minSeries := make([]float64, timeCount)

			rowCount := len(hm.Matrix)
			for t := 0; t < timeCount; t++ {
				var vals []float64
				var sum float64
				minVal := math.MaxFloat64
				maxVal := -math.MaxFloat64

				for r := 0; r < rowCount; r++ {
					if t < len(hm.Matrix[r]) {
						v := hm.Matrix[r][t]
						vals = append(vals, v)
						sum += v
						if v > maxVal {
							maxVal = v
						}
						if v < minVal {
							minVal = v
						}
					}
				}

				if len(vals) > 0 {
					sort.Float64s(vals)
					p95Idx := int(float64(len(vals)-1) * 0.95)
					p95Series[t] = vals[p95Idx]
					maxSeries[t] = maxVal
					minSeries[t] = minVal
					avgSeries[t] = sum / float64(len(vals))
				}
			}
			hm.Quantiles = model.ChartQuantiles{
				Max: maxSeries,
				P95: p95Series,
				Avg: avgSeries,
				Min: minSeries,
			}
		} else if len(hm.Matrix) == 0 {
			hm.Quantiles = model.ChartQuantiles{}
		}
	}

	// 3. 过滤突变事件 (Anomalies)
	if len(resp.Anomalies) > 0 {
		var newAnoms []model.ChartAnomaly
		for _, a := range resp.Anomalies {
			// 如果突变指标关联到了已排除的设备，则剔除
			matchedTarget := extractTargetFromMetricName(a.Metric)
			if matchedTarget != "" && !matcher.Matches(matchedTarget) {
				continue
			}
			newAnoms = append(newAnoms, a)
		}
		resp.Anomalies = newAnoms
	}

	// 4. 重新同步分组系列数量 (Groups Count)
	if len(resp.Groups) > 0 {
		groupCounts := make(map[string]int)
		for _, s := range resp.Series {
			groupCounts[s.Group]++
		}
		for i := range resp.Groups {
			resp.Groups[i].Count = groupCounts[resp.Groups[i].Name]
		}
	}

	// 5. 记录过滤元数据
	filteredCount := len(originalDevices) - len(remainingDevices)
	if filteredCount < 0 {
		filteredCount = 0
	}
	resp.FilteredDeviceCount = filteredCount
	resp.DeviceExcludePattern = matcher.ExcludeRaw
	resp.DeviceIncludePattern = matcher.IncludeRaw

	return resp
}

// extractDeviceFromSeries 从指标系列中提取设备或目标名
func extractDeviceFromSeries(s *model.ChartSeries) string {
	if s == nil {
		return ""
	}
	if s.Target != "" {
		return s.Target
	}
	if s.Tags != nil {
		if dev, ok := s.Tags["device"]; ok && dev != "" {
			return dev
		}
		if iface, ok := s.Tags["interface"]; ok && iface != "" {
			return iface
		}
		if core, ok := s.Tags["core"]; ok && core != "" {
			return core
		}
	}
	return extractTargetFromMetricName(s.Name)
}

// extractTargetFromMetricName 从 "sda: %util" 或 "eth0 (rxkB/s)" 等名称中提取目标名称
func extractTargetFromMetricName(name string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	if idx := strings.Index(name, ":"); idx > 0 {
		return strings.TrimSpace(name[:idx])
	}
	if idx := strings.Index(name, " "); idx > 0 {
		return strings.TrimSpace(name[:idx])
	}
	if idx := strings.Index(name, "("); idx > 0 {
		return strings.TrimSpace(name[:idx])
	}
	return ""
}
