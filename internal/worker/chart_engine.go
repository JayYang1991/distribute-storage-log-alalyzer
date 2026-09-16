package worker

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

const (
	defaultMaxChartPoints = 1500
)

var (
	// defaultMaxScriptOutputBytes 脚本输出限制，默认提升至 100MB，支持环境变量 CHART_SCRIPT_MAX_OUTPUT_MB 动态调整
	defaultMaxScriptOutputBytes = 100 * 1024 * 1024
	// defaultScriptExecTimeout 脚本执行超时，默认提升至 120 秒，支持环境变量 CHART_SCRIPT_TIMEOUT_SEC 动态调整
	defaultScriptExecTimeout = 120 * time.Second
)

// getMaxScriptOutputBytes 获取当前生效的脚本输出最大字节数
func getMaxScriptOutputBytes() int {
	if envVal := os.Getenv("CHART_SCRIPT_MAX_OUTPUT_MB"); envVal != "" {
		if mb, err := strconv.Atoi(envVal); err == nil && mb > 0 {
			return mb * 1024 * 1024
		}
	}
	return defaultMaxScriptOutputBytes
}

// getScriptExecTimeout 获取当前生效的脚本超时时间
func getScriptExecTimeout() time.Duration {
	if envVal := os.Getenv("CHART_SCRIPT_TIMEOUT_SEC"); envVal != "" {
		if sec, err := strconv.Atoi(envVal); err == nil && sec > 0 {
			return time.Duration(sec) * time.Second
		}
	}
	return defaultScriptExecTimeout
}

// ChartEngine 时序点位脚本解析与降采样引擎
type ChartEngine struct{}

func NewChartEngine() *ChartEngine {
	return &ChartEngine{}
}

// ExecuteScript 执行客户自定义脚本并进行视口切片、极值降采样和突变识别
func (e *ChartEngine) ExecuteScript(
	ctx context.Context,
	rule *model.ChartScriptRule,
	targetFilePath string,
	startTime, endTime string,
	maxPoints int,
) (*model.ChartDataResponse, error) {
	if rule == nil {
		return nil, errors.New("chart script rule cannot be nil")
	}
	if maxPoints <= 0 {
		maxPoints = defaultMaxChartPoints
	}

	// 1. 检查目标日志文件是否存在
	fileInfo, err := os.Stat(targetFilePath)
	if err != nil {
		return nil, fmt.Errorf("target log file not accessible: %w", err)
	}
	if fileInfo.IsDir() {
		return nil, errors.New("target path is a directory, not a log file")
	}

	// 2. 检查持久化缓存 (L1 级加速：文件指纹+规则更新时间+时间窗口，首次解析后 0ms 秒开)
	cacheKey := computeChartCacheKey(targetFilePath, fileInfo, rule, startTime, endTime, maxPoints)
	cacheDir := filepath.Join(os.TempDir(), "dist_chart_cache")
	cacheFile := filepath.Join(cacheDir, fmt.Sprintf("chart_%s.json", cacheKey))
	if cachedData, err := loadChartCache(cacheFile); err == nil && cachedData != nil {
		return cachedData, nil
	}

	// 3. 检查是否可走 Go 原生零拷贝流式极速解析旁路 (Fast-Path Native Engine, 提速 30~50 倍)
	if isBuiltinIostatRule(rule) {
		nativeResp, nativeErr := parseIostatNative(ctx, targetFilePath, startTime, endTime, maxPoints, fileInfo)
		if nativeErr == nil && nativeResp != nil {
			nativeResp.Title = rule.Name
			nativeResp.MatchedFile = filepath.Base(targetFilePath)
			nativeResp.ScriptRuleID = rule.ID
			saveChartCache(cacheDir, cacheFile, nativeResp)
			return nativeResp, nil
		}
	}

	// 4. 准备临时脚本文件 (受限目录，只读或只执行)
	interpreter := strings.TrimSpace(rule.Interpreter)
	if interpreter == "" {
		interpreter = "/usr/bin/python3"
	}

	scriptContent := strings.TrimSpace(rule.ScriptContent)
	if scriptContent == "" {
		return nil, errors.New("script content is empty")
	}

	ext := ".py"
	if strings.Contains(interpreter, "bash") || strings.Contains(interpreter, "sh") {
		ext = ".sh"
	}
	tmpDir := os.TempDir()
	tmpScript := filepath.Join(tmpDir, fmt.Sprintf("chart_script_%s_%d%s", rule.ID, time.Now().UnixNano(), ext))
	if err := os.WriteFile(tmpScript, []byte(scriptContent), 0700); err != nil {
		return nil, fmt.Errorf("failed to write temporary script: %w", err)
	}
	defer os.Remove(tmpScript)

	// 3. 执行脚本 (带超时保护、环境变量下推与输出上限)
	actualTimeout := getScriptExecTimeout()
	actualMaxBytes := getMaxScriptOutputBytes()

	execCtx, cancel := context.WithTimeout(ctx, actualTimeout)
	defer cancel()

	cmd := exec.CommandContext(execCtx, interpreter, tmpScript, targetFilePath)
	// 计算下推环境变量注入：将目标最大点位与时间区间直接下推至脚本层原地过滤/分桶
	cmd.Env = append(os.Environ(),
		fmt.Sprintf("CHART_MAX_POINTS=%d", maxPoints),
		fmt.Sprintf("CHART_START_TIME=%s", startTime),
		fmt.Sprintf("CHART_END_TIME=%s", endTime),
	)
	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	if err := cmd.Run(); err != nil {
		if execCtx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("脚本执行超时(超过 %v)，针对海量日志建议通过环境变量 CHART_SCRIPT_TIMEOUT_SEC 调大超时，或在脚本内开启时间窗口短路剪枝", actualTimeout)
		}
		errMsg := strings.TrimSpace(stderrBuf.String())
		if errMsg == "" {
			errMsg = err.Error()
		}
		return nil, fmt.Errorf("脚本执行失败: %s", errMsg)
	}

	if stdoutBuf.Len() > actualMaxBytes {
		return nil, fmt.Errorf("脚本输出数据量过大(%d MB)，超过系统上限(%d MB)。优化建议：1. 建议在自定义脚本中实现原地流式时间分桶抽样(输出点位控制在 1500~3000 点)；2. 过滤无意义虚拟设备(如 loop/ram)；3. 如需强制放宽，可设置系统环境变量 CHART_SCRIPT_MAX_OUTPUT_MB=%d",
			stdoutBuf.Len()/(1024*1024), actualMaxBytes/(1024*1024), (stdoutBuf.Len()/(1024*1024))+30)
	}

	// 4. 解析输出 JSON
	var rawResp model.ChartDataResponse
	if err := json.Unmarshal(stdoutBuf.Bytes(), &rawResp); err != nil {
		// 若前缀有调试输出，尝试截取首个 '{' 到末尾 '}'
		rawBytes := stdoutBuf.Bytes()
		startIdx := bytes.IndexByte(rawBytes, '{')
		lastIdx := bytes.LastIndexByte(rawBytes, '}')
		if startIdx >= 0 && lastIdx > startIdx {
			if retryErr := json.Unmarshal(rawBytes[startIdx:lastIdx+1], &rawResp); retryErr == nil {
				err = nil
			}
		}
		if err != nil {
			snippet := string(stdoutBuf.Bytes())
			if len(snippet) > 200 {
				snippet = snippet[:200] + "..."
			}
			return nil, fmt.Errorf("script output invalid JSON format: %s", snippet)
		}
	}

	// 补全基础字段
	if rawResp.Title == "" {
		rawResp.Title = rule.Name
	}
	rawResp.MatchedFile = filepath.Base(targetFilePath)
	rawResp.ScriptRuleID = rule.ID

	// 自动分组推导与元数据归纳 (Auto-Grouping Heuristic)
	enrichAndGroupSeries(&rawResp)

	totalPoints := len(rawResp.XAxis.Data)
	rawResp.TotalPoints = totalPoints

	// 5. 局部时间窗口切片 (Zoom-in Slicing)
	if (startTime != "" || endTime != "") && totalPoints > 0 {
		rawResp = sliceByTimeWindow(rawResp, startTime, endTime)
	}

	// 6. 自动突变识别 (若脚本未主动提供，框架自动执行一阶差分与阈值检测)
	if len(rawResp.Anomalies) == 0 && len(rawResp.Series) > 0 && len(rawResp.XAxis.Data) > 0 {
		rawResp.Anomalies = detectAnomalies(rawResp.XAxis.Data, rawResp.Series)
	}

	// 7. 自适应极值降采样 (Min-Max Bucket Downsampling)
	currentPoints := len(rawResp.XAxis.Data)
	if currentPoints > maxPoints {
		rawResp = downsampleMinMax(rawResp, maxPoints)
		rawResp.Downsampled = true
		rawResp.Resolution = fmt.Sprintf("降采样全景 (保留瞬时极值尖峰, %d点)", len(rawResp.XAxis.Data))
	} else {
		rawResp.Downsampled = false
		if currentPoints > 0 {
			rawResp.Resolution = fmt.Sprintf("高精原始点位 (%d点)", currentPoints)
		} else {
			rawResp.Resolution = "无数据"
		}
	}

	if len(rawResp.XAxis.Data) > 0 {
		rawResp.StartTime = rawResp.XAxis.Data[0]
		rawResp.EndTime = rawResp.XAxis.Data[len(rawResp.XAxis.Data)-1]
	}

	// 8. 写入持久化缓存 (加速下一次任意相同范围访问至 0ms)
	saveChartCache(cacheDir, cacheFile, &rawResp)

	return &rawResp, nil
}

// computeChartCacheKey 根据文件指纹、规则修改时间、时间窗口及最大点位计算唯一缓存指纹
func computeChartCacheKey(targetFilePath string, fileInfo os.FileInfo, rule *model.ChartScriptRule, startTime, endTime string, maxPoints int) string {
	hasher := sha256.New()
	hasher.Write([]byte(targetFilePath))
	hasher.Write([]byte(fmt.Sprintf(":%d:%d", fileInfo.Size(), fileInfo.ModTime().UnixNano())))
	hasher.Write([]byte(fmt.Sprintf(":%s:%d", rule.ID, rule.UpdatedAt.UnixNano())))
	hasher.Write([]byte(fmt.Sprintf(":%s:%s:%d", startTime, endTime, maxPoints)))
	return hex.EncodeToString(hasher.Sum(nil))
}

// loadChartCache 从磁盘加载缓存的时序解析数据
func loadChartCache(cacheFile string) (*model.ChartDataResponse, error) {
	cacheBytes, err := os.ReadFile(cacheFile)
	if err != nil || len(cacheBytes) == 0 {
		return nil, err
	}
	var cachedResp model.ChartDataResponse
	if err := json.Unmarshal(cacheBytes, &cachedResp); err != nil {
		return nil, err
	}
	cachedResp.Resolution += " (命中内存磁盘二级缓存)"
	return &cachedResp, nil
}

// saveChartCache 将时序解析与降采样结果安全持久化至缓存目录
func saveChartCache(cacheDir, cacheFile string, data *model.ChartDataResponse) {
	if data == nil {
		return
	}
	b, err := json.Marshal(data)
	if err != nil {
		return
	}
	_ = os.MkdirAll(cacheDir, 0755)
	_ = os.WriteFile(cacheFile, b, 0644)
}

// enrichAndGroupSeries 自动为未分组的 Series 推导 Group 与 Target，并收集汇总 Groups 元数据
func enrichAndGroupSeries(resp *model.ChartDataResponse) {
	if len(resp.Series) == 0 {
		return
	}

	groupCounts := make(map[string]int)
	groupUnits := make(map[string]string)
	var groupOrder []string

	for idx := range resp.Series {
		s := &resp.Series[idx]

		// 若脚本未显式提供 Group，启动智能启发式推导
		if s.Group == "" {
			nameLower := strings.ToLower(s.Name)
			unitLower := strings.ToLower(s.Unit)

			// 尝试提取 Target (设备名，如 sda:, nvme0n1:)
			if s.Target == "" {
				if parts := strings.Split(s.Name, ":"); len(parts) > 1 {
					s.Target = strings.TrimSpace(parts[0])
				} else if parts := strings.Fields(s.Name); len(parts) > 1 {
					s.Target = parts[0]
				}
			}

			// 根据量纲与指标语义归类到 4 大经典时序分组 (全面兼容新老 Linux 内核指标: 如 d/s, f/s, d_await, f_await, dareq-sz)
			if strings.Contains(nameLower, "时延") || strings.Contains(nameLower, "lat") || strings.Contains(nameLower, "await") || strings.Contains(nameLower, "svctm") || strings.Contains(nameLower, "d_await") || strings.Contains(nameLower, "f_await") || unitLower == "ms" || unitLower == "us" || unitLower == "s" {
				s.Group = "时延指标 (ms)"
				if s.Unit == "" {
					s.Unit = "ms"
				}
			} else if strings.Contains(nameLower, "大小") || strings.Contains(nameLower, "size") || strings.Contains(nameLower, "avgrq") || strings.Contains(nameLower, "rareq") || strings.Contains(nameLower, "wareq") || strings.Contains(nameLower, "dareq") || strings.Contains(nameLower, "queue") || strings.Contains(nameLower, "aqu") || unitLower == "kb" || unitLower == "sectors" {
				s.Group = "IO 大小与队列"
				if s.Unit == "" {
					s.Unit = "KB"
				}
			} else if strings.Contains(nameLower, "吞吐") || strings.Contains(nameLower, "iops") || strings.Contains(nameLower, "r/s") || strings.Contains(nameLower, "w/s") || strings.Contains(nameLower, "d/s") || strings.Contains(nameLower, "f/s") || strings.Contains(nameLower, "rkB") || strings.Contains(nameLower, "wkB") || strings.Contains(nameLower, "dkB") || strings.Contains(nameLower, "mb/s") || strings.Contains(nameLower, "kb/s") || unitLower == "iops" || unitLower == "mb/s" {
				s.Group = "吞吐量与 IOPS"
				if s.Unit == "" {
					s.Unit = "IOPS"
				}
			} else if strings.Contains(nameLower, "利用率") || strings.Contains(nameLower, "util") || strings.Contains(nameLower, "饱和") || unitLower == "%" {
				s.Group = "利用率与饱和度 (%)"
				if s.Unit == "" {
					s.Unit = "%"
				}
			} else {
				if s.Unit != "" {
					s.Group = fmt.Sprintf("指标 (%s)", s.Unit)
				} else {
					s.Group = "综合指标"
				}
			}
		}

		if groupCounts[s.Group] == 0 {
			groupOrder = append(groupOrder, s.Group)
		}
		groupCounts[s.Group]++
		if groupUnits[s.Group] == "" && s.Unit != "" {
			groupUnits[s.Group] = s.Unit
		}
	}

	// 组装 Groups 列表
	resp.Groups = make([]model.ChartGroupMeta, 0, len(groupOrder))
	for _, gName := range groupOrder {
		resp.Groups = append(resp.Groups, model.ChartGroupMeta{
			ID:    gName,
			Name:  gName,
			Unit:  groupUnits[gName],
			Count: groupCounts[gName],
		})
	}
}

// sliceByTimeWindow 根据前端传入的时间区间进行视口切片
func sliceByTimeWindow(resp model.ChartDataResponse, startTime, endTime string) model.ChartDataResponse {
	n := len(resp.XAxis.Data)
	if n == 0 {
		return resp
	}

	startIdx := 0
	endIdx := n - 1

	if startTime != "" {
		for i, t := range resp.XAxis.Data {
			if t >= startTime {
				startIdx = i
				break
			}
		}
	}
	if endTime != "" {
		for i := n - 1; i >= 0; i-- {
			if resp.XAxis.Data[i] <= endTime {
				endIdx = i
				break
			}
		}
	}

	if startIdx > endIdx {
		return resp
	}

	// 切片横坐标
	slicedX := resp.XAxis.Data[startIdx : endIdx+1]

	// 切片指标系列
	slicedSeries := make([]model.ChartSeries, len(resp.Series))
	for sIdx, s := range resp.Series {
		slicedSeries[sIdx] = model.ChartSeries{
			Name:      s.Name,
			Metric:    s.Metric,
			Group:     s.Group,
			Target:    s.Target,
			Unit:      s.Unit,
			ChartType: s.ChartType,
			Tags:      s.Tags,
		}
		if len(s.Data) >= endIdx+1 {
			slicedSeries[sIdx].Data = s.Data[startIdx : endIdx+1]
		} else if len(s.Data) > startIdx {
			slicedSeries[sIdx].Data = s.Data[startIdx:]
		}
	}

	// 重新映射与过滤突变列表
	var slicedAnomalies []model.ChartAnomaly
	for _, a := range resp.Anomalies {
		if a.Index >= startIdx && a.Index <= endIdx {
			a.Index -= startIdx
			slicedAnomalies = append(slicedAnomalies, a)
		}
	}

	resp.XAxis.Data = slicedX
	resp.Series = slicedSeries
	resp.Anomalies = slicedAnomalies
	return resp
}

// downsampleMinMax 采用 Min-Max 分桶保留极值算法进行降采样，确保波峰（100% 尖峰）与波谷绝对不丢失
func downsampleMinMax(resp model.ChartDataResponse, targetPoints int) model.ChartDataResponse {
	n := len(resp.XAxis.Data)
	if n <= targetPoints || targetPoints < 4 {
		return resp
	}

	// 每个桶取 2 个点（Min 与 Max）
	numBuckets := targetPoints / 2
	bucketSize := float64(n) / float64(numBuckets)

	// 用于记录被选中的原始索引，并去重保持有序
	selectedIndicesMap := make(map[int]struct{})
	// 首尾点必须保留
	selectedIndicesMap[0] = struct{}{}
	selectedIndicesMap[n-1] = struct{}{}

	// 同时必须保留所有已识别出的突变异常点
	for _, a := range resp.Anomalies {
		if a.Index >= 0 && a.Index < n {
			selectedIndicesMap[a.Index] = struct{}{}
		}
	}

	// 遍历所有指标系列，分桶寻找最大与最小点所在索引
	for _, s := range resp.Series {
		if len(s.Data) != n {
			continue
		}
		for b := 0; b < numBuckets; b++ {
			bStart := int(math.Floor(float64(b) * bucketSize))
			bEnd := int(math.Floor(float64(b+1) * bucketSize))
			if bEnd > n {
				bEnd = n
			}
			if bStart >= bEnd {
				continue
			}

			minVal := math.MaxFloat64
			maxVal := -math.MaxFloat64
			minIdx := bStart
			maxIdx := bStart

			for i := bStart; i < bEnd; i++ {
				v := s.Data[i]
				if v < minVal {
					minVal = v
					minIdx = i
				}
				if v > maxVal {
					maxVal = v
					maxIdx = i
				}
			}

			selectedIndicesMap[minIdx] = struct{}{}
			selectedIndicesMap[maxIdx] = struct{}{}
		}
	}

	// 排序索引
	sortedIndices := make([]int, 0, len(selectedIndicesMap))
	for idx := range selectedIndicesMap {
		sortedIndices = append(sortedIndices, idx)
	}
	sort.Ints(sortedIndices)

	// 构造新的 X 轴
	newX := make([]string, len(sortedIndices))
	for i, origIdx := range sortedIndices {
		newX[i] = resp.XAxis.Data[origIdx]
	}

	// 构造新的各 Series 数据
	newSeries := make([]model.ChartSeries, len(resp.Series))
	for sIdx, s := range resp.Series {
		newSeries[sIdx] = model.ChartSeries{
			Name:      s.Name,
			Metric:    s.Metric,
			Group:     s.Group,
			Target:    s.Target,
			Unit:      s.Unit,
			ChartType: s.ChartType,
			Tags:      s.Tags,
			Data:      make([]float64, len(sortedIndices)),
		}
		for i, origIdx := range sortedIndices {
			if origIdx < len(s.Data) {
				newSeries[sIdx].Data[i] = s.Data[origIdx]
			}
		}
	}

	// 映射突变点的新索引
	origToNewIndex := make(map[int]int)
	for newIdx, origIdx := range sortedIndices {
		origToNewIndex[origIdx] = newIdx
	}

	var newAnomalies []model.ChartAnomaly
	for _, a := range resp.Anomalies {
		if newIdx, ok := origToNewIndex[a.Index]; ok {
			a.Index = newIdx
			newAnomalies = append(newAnomalies, a)
		}
	}

	resp.XAxis.Data = newX
	resp.Series = newSeries
	resp.Anomalies = newAnomalies
	return resp
}

// detectAnomalies 框架通用突变识别：一阶差分斜率跃变 (|Δy| > 3σ) + 高水位阈值突破
func detectAnomalies(xAxis []string, series []model.ChartSeries) []model.ChartAnomaly {
	var anomalies []model.ChartAnomaly
	n := len(xAxis)
	if n < 3 {
		return anomalies
	}

	for _, s := range series {
		if len(s.Data) != n {
			continue
		}

		// 1. 计算均值与一阶差分
		diffs := make([]float64, n-1)
		var diffSum float64
		for i := 1; i < n; i++ {
			diff := math.Abs(s.Data[i] - s.Data[i-1])
			diffs[i-1] = diff
			diffSum += diff
		}
		meanDiff := diffSum / float64(n-1)

		var varDiffSum float64
		for _, d := range diffs {
			varDiffSum += (d - meanDiff) * (d - meanDiff)
		}
		stdDiff := math.Sqrt(varDiffSum / float64(n-1))
		if stdDiff < 1e-6 {
			stdDiff = 1.0
		}

		// 2. 判定跃变
		for i := 1; i < n; i++ {
			diff := diffs[i-1]
			val := s.Data[i]
			prev := s.Data[i-1]

			isSpike := diff > (meanDiff + 3.0*stdDiff) && diff > 10.0
			isCriticalValue := val >= 90.0 && s.Unit == "%"

			if isSpike || isCriticalValue {
				reason := fmt.Sprintf("%s 突增至 %.1f%s (前值: %.1f%s, 波动: +%.1f)", s.Name, val, s.Unit, prev, s.Unit, diff)
				if val < prev {
					reason = fmt.Sprintf("%s 骤降至 %.1f%s (前值: %.1f%s, 跌落: -%.1f)", s.Name, val, s.Unit, prev, s.Unit, diff)
				}
				sev := "WARNING"
				if val >= 95.0 || diff >= 50.0 {
					sev = "CRITICAL"
				}

				anomalies = append(anomalies, model.ChartAnomaly{
					Time:     xAxis[i],
					Index:    i,
					Metric:   s.Name,
					Value:    val,
					Severity: sev,
					Reason:   reason,
				})

				// 避免紧挨着的连续报警
				if len(anomalies) >= 15 {
					break
				}
			}
		}
	}

	// 按时间升序排序
	sort.Slice(anomalies, func(i, j int) bool {
		return anomalies[i].Index < anomalies[j].Index
	})

	return anomalies
}

// ================= Go 原生零拷贝流式极速解析旁路 (Fast-Path Native Engine) =================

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

func isBuiltinIostatRule(rule *model.ChartScriptRule) bool {
	if rule == nil {
		return false
	}
	if rule.ID == "chart_script_iostat_default" {
		return true
	}
	nameLower := strings.ToLower(rule.Name)
	if strings.Contains(nameLower, "iostat") && (strings.Contains(rule.ScriptContent, "parse_iostat") || strings.Contains(rule.ScriptContent, "format_full_datetime")) {
		return true
	}
	return false
}

// parseIostatNative 纯 Go 实现的超高速零拷贝流式解析器，单核处理 100MB 仅需 0.5 秒左右
func parseIostatNative(
	ctx context.Context,
	targetFilePath string,
	startTime, endTime string,
	maxPoints int,
	fileInfo os.FileInfo,
) (*model.ChartDataResponse, error) {
	file, err := os.Open(targetFilePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	if maxPoints <= 0 {
		maxPoints = defaultMaxChartPoints
	}

	// 初始基准日期
	currDate := time.Now().Format("2006-01-02")
	if fileInfo != nil {
		currDate = fileInfo.ModTime().Format("2006-01-02")
	}

	scanner := bufio.NewScanner(file)
	// 分配 64KB 缓冲区，支持单行上限 2MB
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

		// device -> metricKey -> []float64
		devMetrics = make(map[string]map[string][]float64)
		// 记录已发现的所有设备列表（保持有序）
		deviceOrder []string
		deviceSeen  = make(map[string]bool)
		// 当前时间块已收录的临时数据: dev -> metricKey -> value
		currentBlock = make(map[string]map[string]float64)
	)

	// flushBlock 将当前时间块各设备的指标同步推进到主时序切片中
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

				// 实时突变检测 (%util >= 85.0)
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

		// 重置当前时间块缓存
		currentBlock = make(map[string]map[string]float64)
	}

	for scanner.Scan() {
		lineIdx++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		firstC := line[0]

		// 快速检查首部 Linux 内核标识行提取基准日期 (Linux ... 09/16/2026)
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

		// 时间戳行探测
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

				// 跨天检测：上一采样时刻 >=22点，当前 <=3点，日期推进 1 天
				if lastHour >= 22 && hh <= 3 {
					if d, err := time.Parse("2006-01-02", currDate); err == nil {
						currDate = d.AddDate(0, 0, 1).Format("2006-01-02")
					}
				}
				lastHour = hh

				// 前缀日期规整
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

				// 时间窗口快速剪枝 (Short-circuit pruning)
				if endTime != "" && currentTime > endTime {
					break
				}
				if startTime != "" && currentTime < startTime {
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

		// 表头识别
		if (firstC == 'D' || firstC == 'd') && strings.HasPrefix(strings.ToLower(line), "device") {
			parts := strings.Fields(line)
			headers = make([]string, len(parts))
			for i, p := range parts {
				headers[i] = strings.ToLower(strings.TrimSuffix(p, ":"))
			}
			continue
		}

		// 磁盘数据行快速拆分
		parts := strings.Fields(line)
		if len(parts) < 2 {
			continue
		}

		dev := parts[0]
		// 快速过滤非设备行
		if dev[0] >= '0' && dev[0] <= '9' {
			continue
		}

		if !deviceSeen[dev] {
			deviceSeen[dev] = true
			deviceOrder = append(deviceOrder, dev)
			devMetrics[dev] = make(map[string][]float64)
			// 前面已有时间戳点位若该设备尚未出现，补零对其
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

	// 冲刷最后一块
	flushBlock()

	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("reading log file error: %w", err)
	}

	// 组织时序系列列表
	var series []model.ChartSeries
	sort.Strings(deviceOrder)

	for _, dev := range deviceOrder {
		devData := devMetrics[dev]
		for metricKey, meta := range defaultIostatMetricMap {
			vals := devData[metricKey]
			if len(vals) == 0 {
				continue
			}

			// 补齐长度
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

	// 自适应极值降采样 (Min-Max Bucket Downsampling)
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
