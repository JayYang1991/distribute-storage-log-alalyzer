package worker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"dist-log-analyzer/internal/model"
)

func init() {
	gob.Register(model.ChartDataResponse{})
	gob.Register(model.ChartFlamegraphData{})
	gob.Register(model.FlameGraphNode{})
	gob.Register(model.FlameGraphHotFunc{})
}

const (
	defaultMaxChartPoints = 1500
	chartEngineVersion    = "v3.1.0-chart-perf-parallel-fidelity"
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

// ChartEngineOptions 时序点位解析与降采样高级控制选项
type ChartEngineOptions struct {
	TargetGroup          string // 目标指标分组
	StartTime            string // 起始时间过滤
	EndTime              string // 结束时间过滤
	MaxPoints            int    // 折线图最大采样点数
	BucketCount          int    // 时间分桶数 (用于 128 核热力图等超大日志的高性能分桶下采样，默认 800~1200)
	CoreDrilldown        string // 单核下钻标识 (如 "cpu37")，指定时仅返回该核心详细指标
	ViewMode             string // 视图模式 ("heatmap" | "line")
	MetricDimension      string // 指标透视维度 ("util" | "kernel" | "io" | "user")
	DeviceExcludePattern string // 排除设备模式 (优先于规则配置)
	DeviceIncludePattern string // 包含设备模式 (优先于规则配置)
	TargetPoints         string // 定向点位过滤 (逗号分隔或单个点位名)
}

// ChartEngine 时序点位脚本解析与降采样引擎
type ChartEngine struct{}

func NewChartEngine() *ChartEngine {
	return &ChartEngine{}
}

type memoryChartCacheItem struct {
	data      *model.ChartDataResponse
	fileMod   int64
	fileSize  int64
	ruleMod   int64
	createdAt time.Time
}

var (
	memoryChartCache    sync.Map // key string -> *memoryChartCacheItem
	memoryChartCacheTTL = 30 * time.Minute
)

func getMemoryChartCache(key string, fileInfo os.FileInfo, rule *model.ChartScriptRule) *model.ChartDataResponse {
	val, ok := memoryChartCache.Load(key)
	if !ok {
		return nil
	}
	item, ok := val.(*memoryChartCacheItem)
	if !ok || item == nil {
		return nil
	}
	if time.Since(item.createdAt) > memoryChartCacheTTL {
		memoryChartCache.Delete(key)
		return nil
	}
	if item.fileMod != fileInfo.ModTime().UnixNano() || item.fileSize != fileInfo.Size() || item.ruleMod != rule.UpdatedAt.UnixNano() {
		memoryChartCache.Delete(key)
		return nil
	}
	return item.data
}

func putMemoryChartCache(key string, fileInfo os.FileInfo, rule *model.ChartScriptRule, data *model.ChartDataResponse) {
	if data == nil {
		return
	}
	memoryChartCache.Store(key, &memoryChartCacheItem{
		data:      data,
		fileMod:   fileInfo.ModTime().UnixNano(),
		fileSize:  fileInfo.Size(),
		ruleMod:   rule.UpdatedAt.UnixNano(),
		createdAt: time.Now(),
	})
}

// adaptHeatmapResponse 根据请求的 TargetGroup / MetricDimension 调整返回的热力图主视图维度，确保全维度缓存复用
func adaptHeatmapResponse(baseResp *model.ChartDataResponse, opts ChartEngineOptions) *model.ChartDataResponse {
	if baseResp == nil || baseResp.Heatmap == nil || len(baseResp.Heatmap.Dimensions) == 0 {
		if baseResp != nil && opts.TargetGroup != "" && opts.TargetGroup != "__all__" {
			return filterResponseByGroup(baseResp, opts.TargetGroup)
		}
		return baseResp
	}
	targetDim := strings.ToLower(strings.TrimSpace(opts.MetricDimension))
	if targetDim == "" && opts.TargetGroup != "" {
		targetDim = mapTargetGroupToMetricDim(opts.TargetGroup)
	}
	if targetDim == "" {
		targetDim = "util"
	}
	dimPayload, ok := baseResp.Heatmap.Dimensions[targetDim]
	if !ok {
		if opts.TargetGroup != "" && opts.TargetGroup != "__all__" && baseResp.Heatmap == nil {
			return filterResponseByGroup(baseResp, opts.TargetGroup)
		}
		return baseResp
	}
	// 创建浅拷贝响应，仅替换当前主透视维度与矩阵指针
	respCopy := *baseResp
	if opts.TargetGroup != "" && opts.TargetGroup != "__all__" {
		filtered := filterResponseByGroup(baseResp, opts.TargetGroup)
		respCopy.Series = filtered.Series
		respCopy.Anomalies = filtered.Anomalies
	}
	hmCopy := *baseResp.Heatmap
	hmCopy.Matrix = dimPayload.Matrix
	hmCopy.Quantiles = dimPayload.Quantiles
	hmCopy.Metric = dimPayload.Metric
	hmCopy.MetricDimension = targetDim
	respCopy.Heatmap = &hmCopy
	return &respCopy
}

func mapTargetGroupToMetricDim(tg string) string {
	switch tg {
	case "IOPS（读+写）", "读写IOPS", "iops", "读IOPS", "写IOPS":
		return "iops"
	case "带宽（读+写）", "读写带宽", "吞吐带宽", "throughput":
		return "throughput"
	case "读时延":
		return "read_latency"
	case "写时延":
		return "write_latency"
	case "队列深度":
		return "queue"
	case "用户态与应用负载", "cpu_user":
		return "user"
	case "内核系统态与中断", "cpu_sys":
		return "kernel"
	case "I/O等待与虚拟化窃取", "cpu_wait_steal":
		return "io"
	case "CPU综合利用率", "cpu_util", "磁盘利用率":
		return "util"
	default:
		return "util"
	}
}

// CleanAllChartDiskCaches 清理所有磁盘时序缓存，保障升级后数据 100% 刷新
func CleanAllChartDiskCaches() {
	memoryChartCache = sync.Map{}
	cacheDir := filepath.Join(os.TempDir(), "dist_chart_cache")
	_ = os.RemoveAll(cacheDir)
}

// ExecuteScript 执行客户自定义脚本并进行视口切片、极值降采样和突变识别 (向后兼容经典调用)
func (e *ChartEngine) ExecuteScript(
	ctx context.Context,
	rule *model.ChartScriptRule,
	targetFilePath string,
	targetGroup string,
	startTime, endTime string,
	maxPoints int,
) (*model.ChartDataResponse, error) {
	return e.ExecuteScriptWithOptions(ctx, rule, targetFilePath, ChartEngineOptions{
		TargetGroup: targetGroup,
		StartTime:   startTime,
		EndTime:     endTime,
		MaxPoints:   maxPoints,
	})
}

// ExecuteScriptWithOptions 执行图表解析脚本，支持时间窗口、极值降采样、时间分桶与单核下钻高级参数
func (e *ChartEngine) ExecuteScriptWithOptions(
	ctx context.Context,
	rule *model.ChartScriptRule,
	targetFilePath string,
	opts ChartEngineOptions,
) (*model.ChartDataResponse, error) {
	if rule == nil {
		return nil, errors.New("rule cannot be nil")
	}
	if opts.MaxPoints <= 0 {
		opts.MaxPoints = defaultMaxChartPoints
	}
	targetGroup := opts.TargetGroup
	startTime := opts.StartTime
	endTime := opts.EndTime
	maxPoints := opts.MaxPoints

	// 0. 规则级默认设备过滤继承与匹配器构建
	if opts.DeviceExcludePattern == "" && rule.DeviceExcludePattern != "" {
		opts.DeviceExcludePattern = rule.DeviceExcludePattern
	}
	if opts.DeviceIncludePattern == "" && rule.DeviceIncludePattern != "" {
		opts.DeviceIncludePattern = rule.DeviceIncludePattern
	}
	deviceMatcher, _ := CompileDeviceMatcher(opts.DeviceIncludePattern, opts.DeviceExcludePattern)

	// 1. 安全校验目标日志文件
	fileInfo, err := os.Stat(targetFilePath)
	if err != nil {
		return nil, fmt.Errorf("target log file not accessible: %w", err)
	}
	if fileInfo.IsDir() {
		return nil, errors.New("target path is a directory, not a log file")
	}

	// 2. 检查内存级缓存 (< 0.1ms 瞬时直出) 与 持久化磁盘缓存
	cacheKey := computeChartCacheKeyOpt(targetFilePath, fileInfo, rule, opts)
	if memData := getMemoryChartCache(cacheKey, fileInfo, rule); memData != nil {
		return memData, nil
	}

	cacheDir := filepath.Join(os.TempDir(), "dist_chart_cache")
	cacheFile := filepath.Join(cacheDir, fmt.Sprintf("chart_%s.gob", cacheKey))
	if cachedData, err := loadChartCache(cacheFile); err == nil && cachedData != nil {
		putMemoryChartCache(cacheKey, fileInfo, rule, cachedData)
		return cachedData, nil
	}

	// 2.1 核心加速：检查全维度全量预降采样/多维热力图缓存 (Full-Dimension Cache，命中即实现 0ms 瞬间换组或换维)
	if opts.CoreDrilldown == "" {
		fullOpts := opts
		fullOpts.TargetGroup = "__all__"
		fullOpts.MetricDimension = ""
		if fullOpts.BucketCount <= 0 {
			fullOpts.BucketCount = 1000
		}
		if rule != nil && rule.Interpreter == "native:pump" {
			fullOpts.ViewMode = ""
		}
		fullCacheKey := computeChartCacheKeyOpt(targetFilePath, fileInfo, rule, fullOpts)
		if cachedFullData := getMemoryChartCache(fullCacheKey, fileInfo, rule); cachedFullData != nil {
			adapted := adaptHeatmapResponse(cachedFullData, opts)
			putMemoryChartCache(cacheKey, fileInfo, rule, adapted)
			return adapted, nil
		}
		fullCacheFile := filepath.Join(cacheDir, fmt.Sprintf("chart_%s.gob", fullCacheKey))
		if cachedFullData, err := loadChartCache(fullCacheFile); err == nil && cachedFullData != nil {
			putMemoryChartCache(fullCacheKey, fileInfo, rule, cachedFullData)
			adapted := adaptHeatmapResponse(cachedFullData, opts)
			putMemoryChartCache(cacheKey, fileInfo, rule, adapted)
			saveChartCache(cacheDir, cacheFile, adapted)
			return adapted, nil
		}
	}

	// 3. 检查是否可走 Go 原生微内核插件极速解析旁路 (Fast-Path Native Plugin Engine, 提速 30~50 倍)
	if nativeParser := FindNativeParser(rule, targetFilePath); nativeParser != nil {
		pGroup := targetGroup
		if opts.CoreDrilldown != "" || (opts.CoreDrilldown == "" && opts.BucketCount == 0 && (rule == nil || rule.Interpreter != "native:pump")) {
			pGroup = "__all__"
		}
		nativeResp, nativeErr := nativeParser.ParseStream(ctx, NativeParseContext{
			TargetFilePath:       targetFilePath,
			TargetGroup:          pGroup,
			TargetPoints:         opts.TargetPoints,
			StartTime:            startTime,
			EndTime:              endTime,
			MaxPoints:            maxPoints,
			BucketCount:          opts.BucketCount,
			CoreDrilldown:        opts.CoreDrilldown,
			ViewMode:             opts.ViewMode,
			MetricDimension:      opts.MetricDimension,
			DeviceExcludePattern: opts.DeviceExcludePattern,
			DeviceIncludePattern: opts.DeviceIncludePattern,
			FileInfo:             fileInfo,
			Rule:                 rule,
		})
		if nativeErr != nil {
			return nil, nativeErr
		}
		if nativeResp != nil {
			if deviceMatcher != nil && deviceMatcher.IsActive() {
				nativeResp = FilterChartResponseByDevice(nativeResp, deviceMatcher)
			}
			if nativeResp.Title == "" {
				nativeResp.Title = rule.Name
			}
			nativeResp.MatchedFile = filepath.Base(targetFilePath)
			nativeResp.ScriptRuleID = rule.ID
			if opts.CoreDrilldown != "" {
				nativeResp.SelectedCore = opts.CoreDrilldown
			}
			// 自动突变识别：若原生插件返回的数据未自带突变，使用统计学差分算法补全
			if len(nativeResp.Anomalies) == 0 && len(nativeResp.Series) > 0 && len(nativeResp.XAxis.Data) > 0 {
				if len(nativeResp.Series) <= 150 {
					nativeResp.Anomalies = DetectAnomalies(nativeResp.XAxis.Data, nativeResp.Series)
				} else {
					// 规模超大时 (如 1000+ 点位 6000 系列)，对前 60 个活跃/主要系列进行快速基线突变识别，防止 6000 次排序阻塞
					nativeResp.Anomalies = DetectAnomalies(nativeResp.XAxis.Data, nativeResp.Series[:60])
				}
			}
			// 时间窗口切片兜底保障 (若原生插件返回数据边界未完全卡齐请求窗口，强制执行精密切片)
			if (startTime != "" || endTime != "") && len(nativeResp.XAxis.Data) > 0 {
				if (startTime != "" && nativeResp.XAxis.Data[0] < startTime) || (endTime != "" && nativeResp.XAxis.Data[len(nativeResp.XAxis.Data)-1] > endTime) {
					sliced := sliceByTimeWindow(*nativeResp, startTime, endTime)
					nativeResp = &sliced
				}
			}
			// 将全量预降采样/多维热力图数据持久化至全维度缓存与内存缓存，供后续任意分组与维度 0ms 瞬间秒开！
			// 严格安全守卫：仅当确实以全量维度 (pGroup == "__all__" || pGroup == "") 解析完成时，才允许写入全量缓存 fullCacheKey
			isFullData := (pGroup == "__all__" || pGroup == "")
			if opts.CoreDrilldown == "" && isFullData {
				fullOpts := opts
				fullOpts.TargetGroup = "__all__"
				fullOpts.MetricDimension = ""
				if fullOpts.BucketCount <= 0 {
					fullOpts.BucketCount = 1000
				}
				if rule != nil && rule.Interpreter == "native:pump" {
					fullOpts.ViewMode = ""
				}
				fullCacheKey := computeChartCacheKeyOpt(targetFilePath, fileInfo, rule, fullOpts)
				fullCacheFile := filepath.Join(cacheDir, fmt.Sprintf("chart_%s.gob", fullCacheKey))
				saveChartCache(cacheDir, fullCacheFile, nativeResp)
				putMemoryChartCache(fullCacheKey, fileInfo, rule, nativeResp)
				putMemoryChartCache(cacheKey, fileInfo, rule, nativeResp)

				if (targetGroup != "" && targetGroup != "__all__") || (opts.MetricDimension != "" && opts.MetricDimension != "util") {
					adapted := adaptHeatmapResponse(nativeResp, opts)
					saveChartCache(cacheDir, cacheFile, adapted)
					putMemoryChartCache(cacheKey, fileInfo, rule, adapted)
					return adapted, nil
				}
			}
			saveChartCache(cacheDir, cacheFile, nativeResp)
			putMemoryChartCache(cacheKey, fileInfo, rule, nativeResp)
			return nativeResp, nil
		}
	} else if strings.HasPrefix(strings.ToLower(strings.TrimSpace(rule.Interpreter)), "native:") {
		return nil, fmt.Errorf("unknown native interpreter: %s", rule.Interpreter)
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
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}

	// 环境变量脱敏白名单过滤：严禁向自定义脚本透传宿主机全量敏感环境变量 (如集群通信 Token、密钥与密码)
	var safeEnv []string
	toolsDir := os.Getenv("TOOLS_DIR")
	if toolsDir == "" {
		if fi, err := os.Stat("./data/tools/bin"); err == nil && fi.IsDir() {
			toolsDir, _ = filepath.Abs("./data/tools/bin")
		}
	}

	for _, envKey := range []string{"PATH", "LANG", "LC_ALL", "TMPDIR", "SYSTEMROOT"} {
		if val, ok := os.LookupEnv(envKey); ok {
			if envKey == "PATH" && toolsDir != "" {
				val = fmt.Sprintf("%s:%s", toolsDir, val)
			}
			safeEnv = append(safeEnv, fmt.Sprintf("%s=%s", envKey, val))
		}
	}
	if toolsDir != "" {
		safeEnv = append(safeEnv, fmt.Sprintf("TOOLS_DIR=%s", toolsDir))
	}

	// 计算下推环境变量注入：将目标最大点位、时间区间、目标分组与下钻目标直接下推至脚本层原地过滤/分桶
	cmd.Env = append(safeEnv,
		fmt.Sprintf("CHART_MAX_POINTS=%d", maxPoints),
		fmt.Sprintf("CHART_START_TIME=%s", startTime),
		fmt.Sprintf("CHART_END_TIME=%s", endTime),
		fmt.Sprintf("CHART_TARGET_GROUP=%s", targetGroup),
		fmt.Sprintf("CHART_TARGET=%s", opts.CoreDrilldown),
		fmt.Sprintf("CHART_CORE_DRILLDOWN=%s", opts.CoreDrilldown),
		fmt.Sprintf("CHART_VIEW_MODE=%s", opts.ViewMode),
		fmt.Sprintf("CHART_DEVICE_EXCLUDE_PATTERN=%s", opts.DeviceExcludePattern),
		fmt.Sprintf("CHART_DEVICE_INCLUDE_PATTERN=%s", opts.DeviceIncludePattern),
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

	// 设备/监控对象过滤清洗 (支持规则默认配置与运行时动态覆盖)
	if deviceMatcher != nil && deviceMatcher.IsActive() {
		FilterChartResponseByDevice(&rawResp, deviceMatcher)
	}

	totalPoints := len(rawResp.XAxis.Data)
	rawResp.TotalPoints = totalPoints

	// 5. 局部时间窗口切片 (Zoom-in Slicing)
	if (startTime != "" || endTime != "") && totalPoints > 0 {
		rawResp = sliceByTimeWindow(rawResp, startTime, endTime)
	}

	// 6. 自动突变识别 (若脚本未主动提供，框架在原始高精点位上按分组独立执行检测，确保各组全景突变 100% 完整捕捉)
	if len(rawResp.Anomalies) == 0 && len(rawResp.Series) > 0 && len(rawResp.XAxis.Data) > 0 {
		groupSeriesMap := make(map[string][]model.ChartSeries)
		for _, s := range rawResp.Series {
			groupSeriesMap[s.Group] = append(groupSeriesMap[s.Group], s)
		}
		var allRawAnomalies []model.ChartAnomaly
		for _, gSeries := range groupSeriesMap {
			if len(gSeries) > 0 {
				gAnoms := DetectAnomalies(rawResp.XAxis.Data, gSeries)
				allRawAnomalies = append(allRawAnomalies, gAnoms...)
			}
		}
		rawResp.Anomalies = allRawAnomalies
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

	// 8. 写入持久化缓存：
	// 若脚本返回了多组数据且未限制单核或分桶，沉淀至全维度全量预降采样缓存（后续换组 0ms 瞬间秒开）
	if len(rawResp.Groups) > 1 && opts.CoreDrilldown == "" && opts.BucketCount == 0 {
		fullOpts := opts
		fullOpts.TargetGroup = "__all__"
		fullCacheKey := computeChartCacheKeyOpt(targetFilePath, fileInfo, rule, fullOpts)
		fullCacheFile := filepath.Join(cacheDir, fmt.Sprintf("chart_%s.gob", fullCacheKey))
		saveChartCache(cacheDir, fullCacheFile, &rawResp)
	}

	if opts.CoreDrilldown == "" && targetGroup != "" && targetGroup != "__all__" {
		filtered := filterResponseByGroup(&rawResp, targetGroup)
		saveChartCache(cacheDir, cacheFile, filtered)
		return filtered, nil
	}

	saveChartCache(cacheDir, cacheFile, &rawResp)
	return &rawResp, nil
}

// computeChartCacheKeyOpt 根据高级选项与文件指纹计算唯一缓存指纹
func computeChartCacheKeyOpt(targetFilePath string, fileInfo os.FileInfo, rule *model.ChartScriptRule, opts ChartEngineOptions) string {
	hasher := sha256.New()
	hasher.Write([]byte(chartEngineVersion)) // 引擎版本升级时，旧缓存自动全局失效
	hasher.Write([]byte(targetFilePath))
	hasher.Write([]byte(fmt.Sprintf(":%d:%d", fileInfo.Size(), fileInfo.ModTime().UnixNano())))
	hasher.Write([]byte(fmt.Sprintf(":%s:%d", rule.ID, rule.UpdatedAt.UnixNano())))
	hasher.Write([]byte(fmt.Sprintf(":%s:%s:%s:%d:%d:%s:%s:%s:%s:%s:%s", opts.TargetGroup, opts.StartTime, opts.EndTime, opts.MaxPoints, opts.BucketCount, opts.CoreDrilldown, opts.ViewMode, opts.MetricDimension, opts.DeviceExcludePattern, opts.DeviceIncludePattern, opts.TargetPoints)))
	return hex.EncodeToString(hasher.Sum(nil))
}

// computeChartCacheKey 根据文件指纹、规则修改时间、时间窗口、目标分组、最大点位以及引擎版本号计算唯一缓存指纹 (向后兼容经典调用)
func computeChartCacheKey(targetFilePath string, fileInfo os.FileInfo, rule *model.ChartScriptRule, targetGroup, startTime, endTime string, maxPoints int) string {
	return computeChartCacheKeyOpt(targetFilePath, fileInfo, rule, ChartEngineOptions{
		TargetGroup: targetGroup,
		StartTime:   startTime,
		EndTime:     endTime,
		MaxPoints:   maxPoints,
	})
}

// loadChartCache 从磁盘加载缓存的时序解析数据 (支持高效 Gob 二进制优先与 JSON 向后兼容回退)
func loadChartCache(cacheFile string) (*model.ChartDataResponse, error) {
	// 1. 如果指定的是 .gob 文件，先尝试打开并解码
	gobPath := cacheFile
	if !strings.HasSuffix(gobPath, ".gob") && !strings.HasSuffix(gobPath, ".json") {
		gobPath = cacheFile + ".gob"
	}
	if f, err := os.Open(gobPath); err == nil {
		defer f.Close()
		var cachedResp model.ChartDataResponse
		if err := gob.NewDecoder(f).Decode(&cachedResp); err == nil {
			cachedResp.Resolution += " (命中磁盘Gob二级缓存)"
			return &cachedResp, nil
		}
	}

	// 2. 检查向后兼容的 JSON 缓存文件
	jsonPath := cacheFile
	if strings.HasSuffix(cacheFile, ".gob") {
		jsonPath = strings.TrimSuffix(cacheFile, ".gob") + ".json"
	}
	cacheBytes, err := os.ReadFile(jsonPath)
	if err != nil || len(cacheBytes) == 0 {
		return nil, err
	}
	var cachedResp model.ChartDataResponse
	if err := json.Unmarshal(cacheBytes, &cachedResp); err != nil {
		return nil, err
	}
	cachedResp.Resolution += " (命中磁盘JSON二级缓存)"
	return &cachedResp, nil
}

// saveChartCache 将时序解析与降采样结果安全持久化至缓存目录 (使用高效二进制 Gob 序列化，原子写覆盖与轻量防堆积清理)
func saveChartCache(cacheDir, cacheFile string, data *model.ChartDataResponse) {
	if data == nil {
		return
	}
	if err := os.MkdirAll(cacheDir, 0755); err != nil {
		return
	}

	// 原子写入：先写临时文件，然后通过系统调用原子覆盖，避免并发读到半写入损坏数据
	tmpFile := fmt.Sprintf("%s.tmp.%d", cacheFile, time.Now().UnixNano())
	f, err := os.OpenFile(tmpFile, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0644)
	if err != nil {
		return
	}
	encErr := gob.NewEncoder(f).Encode(data)
	closeErr := f.Close()
	if encErr != nil || closeErr != nil {
		_ = os.Remove(tmpFile)
		return
	}
	_ = os.Rename(tmpFile, cacheFile)

	// 低频静默清理可能残留的孤儿临时文件或超过 7 天的旧缓存
	if time.Now().UnixNano()%100 == 0 {
		go cleanStaleChartCaches(cacheDir, 7*24*time.Hour)
	}
}

// cleanStaleChartCaches 清理指定缓存目录下过期的缓存文件与未完成的临时文件
func cleanStaleChartCaches(dir string, maxAge time.Duration) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now := time.Now()
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue
		}
		// 清理超过 1 小时的孤儿临时文件，或超过 maxAge 的正规缓存
		isTmp := strings.Contains(e.Name(), ".tmp.")
		if (isTmp && now.Sub(info.ModTime()) > time.Hour) || now.Sub(info.ModTime()) > maxAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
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

	// 切片横坐标与物理行号
	slicedX := resp.XAxis.Data[startIdx : endIdx+1]
	var slicedXLines []int
	if len(resp.XAxis.LineNumbers) >= endIdx+1 {
		slicedXLines = resp.XAxis.LineNumbers[startIdx : endIdx+1]
	} else if len(resp.XAxis.LineNumbers) > startIdx {
		slicedXLines = resp.XAxis.LineNumbers[startIdx:]
	}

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
			Color:     s.Color,
			Tags:      s.Tags,
		}
		if len(s.Data) >= endIdx+1 {
			slicedSeries[sIdx].Data = s.Data[startIdx : endIdx+1]
		} else if len(s.Data) > startIdx {
			slicedSeries[sIdx].Data = s.Data[startIdx:]
		}
		if len(s.LineNumbers) >= endIdx+1 {
			slicedSeries[sIdx].LineNumbers = s.LineNumbers[startIdx : endIdx+1]
		} else if len(s.LineNumbers) > startIdx {
			slicedSeries[sIdx].LineNumbers = s.LineNumbers[startIdx:]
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
	resp.XAxis.LineNumbers = slicedXLines
	resp.Series = slicedSeries
	resp.Anomalies = slicedAnomalies
	resp.TotalPoints = len(slicedX)
	if len(slicedX) > 0 {
		resp.StartTime = slicedX[0]
		resp.EndTime = slicedX[len(slicedX)-1]
	}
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

	// 核心保证：将所有突变异常点 100% 全保收录至降采样索引集合中（绝不截断），确保所有关键跳变与峰值点绝对不丢失
	for _, a := range resp.Anomalies {
		if a.Index >= 0 && a.Index < n {
			selectedIndicesMap[a.Index] = struct{}{}
		}
	}

	// 筛选所有长度匹配的有效系列，实施多系列全景包络 (Multi-Series Envelope) 降采样
	var validSeries []*model.ChartSeries
	for i := range resp.Series {
		if len(resp.Series[i].Data) == n {
			validSeries = append(validSeries, &resp.Series[i])
		}
	}

	// 核心保证：每个有效系列的全局极值点 (Global Min / Global Max) 必须 100% 收录，杜绝跨系列摆幅挤压导致关键指标极值丢失
	for _, s := range validSeries {
		sData := s.Data
		if len(sData) == 0 {
			continue
		}
		sMinVal := math.MaxFloat64
		sMaxVal := -math.MaxFloat64
		sMinIdx := -1
		sMaxIdx := -1
		for i, v := range sData {
			if v < sMinVal {
				sMinVal = v
				sMinIdx = i
			}
			if v > sMaxVal {
				sMaxVal = v
				sMaxIdx = i
			}
		}
		if sMinIdx >= 0 {
			selectedIndicesMap[sMinIdx] = struct{}{}
		}
		if sMaxIdx >= 0 {
			selectedIndicesMap[sMaxIdx] = struct{}{}
		}
	}

	if len(validSeries) > 0 {
		for b := 0; b < numBuckets; b++ {
			bStart := int(math.Floor(float64(b) * bucketSize))
			bEnd := int(math.Floor(float64(b+1) * bucketSize))
			if bEnd > n {
				bEnd = n
			}
			if bStart >= bEnd {
				continue
			}

			// 针对当前分组下所有设备/指标提取极值候选点 (O(1) Top2SwingPicker 无堆分配挑选)
			picker := NewTop2SwingPicker()

			for _, s := range validSeries {
				sData := s.Data
				sMinVal := math.MaxFloat64
				sMaxVal := -math.MaxFloat64
				sMinIdx := bStart
				sMaxIdx := bStart

				for i := bStart; i < bEnd; i++ {
					v := sData[i]
					if v < sMinVal {
						sMinVal = v
						sMinIdx = i
					}
					if v > sMaxVal {
						sMaxVal = v
						sMaxIdx = i
					}
				}

				swing := sMaxVal - sMinVal
				picker.Consider(sMaxIdx, swing)
				picker.Consider(sMinIdx, swing)
			}

			// 每个分桶至多精选 Top 2 个极值点（Min/Max），保证总点数严格精确收敛在 targetPoints (numBuckets * 2) 范围内
			picker.Collect(selectedIndicesMap)
		}
	} else {
		// 备用：均匀等步长抽样
		for i := 0; i < targetPoints; i++ {
			idx := int(math.Floor(float64(i) * float64(n-1) / float64(targetPoints-1)))
			if idx < n {
				selectedIndicesMap[idx] = struct{}{}
			}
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
	var newXLines []int
	if len(resp.XAxis.LineNumbers) == len(resp.XAxis.Data) {
		newXLines = make([]int, len(sortedIndices))
	}
	for i, origIdx := range sortedIndices {
		newX[i] = resp.XAxis.Data[origIdx]
		if newXLines != nil {
			newXLines[i] = resp.XAxis.LineNumbers[origIdx]
		}
	}

	// 构造新的各 Series 数据
	newSeries := make([]model.ChartSeries, len(resp.Series))
	for sIdx, s := range resp.Series {
		var sLines []int
		if len(s.LineNumbers) == len(s.Data) {
			sLines = make([]int, len(sortedIndices))
		}
		newSeries[sIdx] = model.ChartSeries{
			Name:        s.Name,
			Metric:      s.Metric,
			Group:       s.Group,
			Target:      s.Target,
			Unit:        s.Unit,
			ChartType:   s.ChartType,
			Color:       s.Color,
			Tags:        s.Tags,
			Data:        make([]float64, len(sortedIndices)),
			LineNumbers: sLines,
		}
		for i, origIdx := range sortedIndices {
			if origIdx < len(s.Data) {
				newSeries[sIdx].Data[i] = s.Data[origIdx]
				if sLines != nil && origIdx < len(s.LineNumbers) {
					newSeries[sIdx].LineNumbers[i] = s.LineNumbers[origIdx]
				}
			}
		}
	}

	// 映射突变点的新索引 (保持真实物理行号 a.LineNumber 不变)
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
	resp.XAxis.LineNumbers = newXLines
	resp.Series = newSeries
	resp.Anomalies = newAnomalies
	return resp
}

// SeriesAnomalyThreshold 针对具体指标系列动态计算的突变判定门限
type SeriesAnomalyThreshold struct {
	WarnThreshold float64 // 突破此异常门限方可认定为突变告警 (val >= WarnThreshold)
	CritThreshold float64 // 严重过载打满硬墙 (val >= CritThreshold)
	MinDiff       float64 // 跃变跳变最小差值起步门槛
	ThresholdDesc string  // 门限来源与依据说明 (如 "NVMe SSD 动态时延门限 5.0ms")
}

// resolveSeriesAnomalyThreshold 依据系列元数据 (介质类型、单位、指标名、时序基线) 动态派发异常门限
func resolveSeriesAnomalyThreshold(s model.ChartSeries, baseline float64) SeriesAnomalyThreshold {
	lowerName := strings.ToLower(s.Name)
	lowerMetric := strings.ToLower(s.Metric)
	lowerUnit := strings.ToLower(s.Unit)
	lowerGroup := strings.ToLower(s.Group)

	// 1. 检查是否为磁盘设备相关系列
	mediaTypeStr := ""
	if s.Tags != nil {
		mediaTypeStr = s.Tags["media_type"]
	}
	// 若无显式 Tag 但属于常规磁盘命名 (如 nvme0n1, sda, vda 等)
	target := strings.ToLower(s.Target)
	if mediaTypeStr == "" && target != "" {
		if strings.HasPrefix(target, "nvme") || strings.HasPrefix(target, "pmem") {
			mediaTypeStr = string(model.MediaNVMeSSD)
		} else if strings.HasPrefix(target, "vd") || strings.HasPrefix(target, "xvd") {
			mediaTypeStr = string(model.MediaGeneric)
		} else if strings.HasPrefix(target, "sd") {
			mediaTypeStr = string(model.MediaSATAHDD) // 默认机械盘宽容模板
		}
	}

	// 1.1 磁盘指标体系
	if mediaTypeStr != "" || strings.Contains(lowerGroup, "磁盘") || strings.Contains(lowerGroup, "iops") || strings.Contains(lowerGroup, "时延") || strings.Contains(lowerGroup, "带宽") {
		mType := model.DiskMediaType(mediaTypeStr)
		if mType == "" {
			mType = model.MediaGeneric
		}
		mTh := GetMediaThresholds(mType)
		mediaLabel := formatMediaName(mType)

		// A. 响应时延指标 (r_await, w_await, await, latency 等)
		if lowerUnit == "ms" || strings.Contains(lowerMetric, "await") || strings.Contains(lowerName, "await") || strings.Contains(lowerName, "时延") || strings.Contains(lowerGroup, "时延") {
			warn := mTh.WarnLatency
			// 自适应微调：若该盘平稳基线较低（如 NVMe 0.2ms），门限不低于 baseline*2.5 与介质预警值之间合理取舍
			if baseline > 0 && baseline*3.0 > warn {
				warn = math.Round(baseline*3.0*10) / 10
			}
			crit := math.Max(mTh.CritLatency, warn*2.0)
			return SeriesAnomalyThreshold{
				WarnThreshold: warn,
				CritThreshold: crit,
				MinDiff:       mTh.MinLatencyDiff,
				ThresholdDesc: fmt.Sprintf("%s 动态时延门限 %.1fms", mediaLabel, warn),
			}
		}

		// B. 读写 IOPS 指标 (r/s, w/s, iops, tps 等)
		if lowerUnit == "iops" || strings.Contains(lowerMetric, "r/s") || strings.Contains(lowerMetric, "w/s") || strings.Contains(lowerMetric, "tps") || strings.Contains(lowerName, "iops") || strings.Contains(lowerGroup, "iops") {
			warn := mTh.WarnIOPS
			if baseline > 0 && baseline*2.5 > warn {
				warn = math.Round(baseline * 2.5)
			}
			crit := math.Max(mTh.CritIOPS, warn*2.5)
			return SeriesAnomalyThreshold{
				WarnThreshold: warn,
				CritThreshold: crit,
				MinDiff:       mTh.MinIOPSDiff,
				ThresholdDesc: fmt.Sprintf("%s 动态 IOPS 门限 %.0f", mediaLabel, warn),
			}
		}

		// C. 队列深度 (aqu-sz, avgqu-sz, queue 等)
		if strings.Contains(lowerMetric, "aqu-sz") || strings.Contains(lowerMetric, "avgqu-sz") || strings.Contains(lowerName, "队列") || strings.Contains(lowerGroup, "队列") {
			warn := mTh.WarnQueue
			crit := math.Max(mTh.CritQueue, warn*2.0)
			return SeriesAnomalyThreshold{
				WarnThreshold: warn,
				CritThreshold: crit,
				MinDiff:       mTh.MinQueueDiff,
				ThresholdDesc: fmt.Sprintf("%s 动态队列深度门限 %.1f", mediaLabel, warn),
			}
		}

		// D. 磁盘利用率 (%util)
		if lowerUnit == "%" || strings.Contains(lowerMetric, "util") || strings.Contains(lowerName, "利用率") || strings.Contains(lowerGroup, "利用率") {
			return SeriesAnomalyThreshold{
				WarnThreshold: mTh.WarnUtil,
				CritThreshold: mTh.CritUtil,
				MinDiff:       mTh.MinUtilDiff,
				ThresholdDesc: fmt.Sprintf("%s 动态利用率门限 %.0f%%", mediaLabel, mTh.WarnUtil),
			}
		}

		// E. 吞吐带宽 (rkB/s, wkB/s, throughput 等)
		if strings.Contains(lowerUnit, "kb/s") || strings.Contains(lowerName, "吞吐") || strings.Contains(lowerName, "带宽") || strings.Contains(lowerGroup, "带宽") {
			// 默认以 30MB/s (30720 KB/s) 作为基础突发预警线
			baseThroughput := 30.0 * 1024.0
			if mType == model.MediaNVMeSSD {
				baseThroughput = 100.0 * 1024.0 // NVMe 100MB/s 预警
			}
			return SeriesAnomalyThreshold{
				WarnThreshold: baseThroughput,
				CritThreshold: baseThroughput * 3.0,
				MinDiff:       baseThroughput * 0.4,
				ThresholdDesc: fmt.Sprintf("%s 动态带宽门限 %.0f KB/s", mediaLabel, baseThroughput),
			}
		}
	}

	// 2. CPU 与系统级指标体系 (mpstat, vmstat, sar 等)
	if lowerUnit == "%" || strings.Contains(lowerName, "cpu") || strings.Contains(lowerGroup, "cpu") || strings.Contains(lowerMetric, "%") {
		return SeriesAnomalyThreshold{
			WarnThreshold: 75.0, // CPU 利用率必须达到 75% 以上方认定为突变告警
			CritThreshold: 90.0, // 90% 以上或突破 95% 极为严重
			MinDiff:       10.0, // 跳变跨度至少 10%
			ThresholdDesc: "CPU 综合利用率预警门限 75.0%",
		}
	}

	// 3. 通用兜底
	return SeriesAnomalyThreshold{
		WarnThreshold: 50.0,
		CritThreshold: 100.0,
		MinDiff:       5.0,
		ThresholdDesc: "通用指标基线门限 50.0",
	}
}

// DetectAnomalies 框架通用突变识别：稳健基线跃变比率 + 高水位阈值突破 (全面支持IOPS、时延、大小、利用率与队列深度)
func DetectAnomalies(xAxis []string, series []model.ChartSeries) []model.ChartAnomaly {
	n := len(xAxis)
	if n < 2 {
		return nil
	}

	var criticalAnomalies []model.ChartAnomaly
	var warningAnomalies []model.ChartAnomaly

	for _, s := range series {
		if len(s.Data) != n {
			continue
		}

		// 1. 寻找非零中位数稳健基线 (FastMedian 快速选择 O(N) 原地分区)
		sortedVals := make([]float64, 0, n)
		for _, v := range s.Data {
			if v > 0 {
				sortedVals = append(sortedVals, v)
			}
		}
		baseline := FastMedian(sortedVals)

		// 2. 动态生成针对当前系列的异常门限配置 (基于磁盘介质与时序健康基线)
		thCfg := resolveSeriesAnomalyThreshold(s, baseline)

		// 3. 状态机：时段事件聚类 (Burst Window Clustering)
		inBurst := false
		burstStartIdx := -1
		burstStartVal := 0.0
		burstStartReason := ""
		burstStartSev := "WARNING"
		burstStartDiff := 0.0

		burstPeakIdx := -1
		burstPeakVal := -1.0
		burstPeakSev := "WARNING"
		burstPeakDiff := 0.0
		burstPointsCount := 0
		lastAnomIdx := -100

		flushBurst := func() {
			if !inBurst || burstStartIdx < 0 {
				return
			}
			// 添加启动跳变点
			startLine := 0
			if len(s.LineNumbers) > burstStartIdx {
				startLine = s.LineNumbers[burstStartIdx]
			}
			startAnom := model.ChartAnomaly{
				Time:       xAxis[burstStartIdx],
				Index:      burstStartIdx,
				Metric:     s.Name,
				Value:      burstStartVal,
				Severity:   burstStartSev,
				Reason:     burstStartReason,
				Diff:       burstStartDiff,
				LineNumber: startLine,
			}
			if burstStartSev == "CRITICAL" {
				criticalAnomalies = append(criticalAnomalies, startAnom)
			} else {
				warningAnomalies = append(warningAnomalies, startAnom)
			}

			// 若突变持续且峰值点不同于启动点，添加峰值极值点
			if burstPointsCount > 1 && burstPeakIdx >= 0 && burstPeakIdx != burstStartIdx {
				peakReason := fmt.Sprintf("%s 突发高峰极值达 %.1f%s (高负荷持续 %d 个周期)",
					s.Name, burstPeakVal, s.Unit, burstPointsCount)
				peakLine := 0
				if len(s.LineNumbers) > burstPeakIdx {
					peakLine = s.LineNumbers[burstPeakIdx]
				}
				peakAnom := model.ChartAnomaly{
					Time:       xAxis[burstPeakIdx],
					Index:      burstPeakIdx,
					Metric:     s.Name,
					Value:      burstPeakVal,
					Severity:   burstPeakSev,
					Reason:     peakReason,
					Diff:       burstPeakDiff,
					LineNumber: peakLine,
				}
				if burstPeakSev == "CRITICAL" {
					criticalAnomalies = append(criticalAnomalies, peakAnom)
				} else {
					warningAnomalies = append(warningAnomalies, peakAnom)
				}
			}

			inBurst = false
			burstStartIdx = -1
			burstPeakIdx = -1
			burstPointsCount = 0
		}

		for i := 1; i < n; i++ {
			val := s.Data[i]
			prev := s.Data[i-1]
			diff := math.Abs(val - prev)

			// 核心准入条件：
			// 1. 高位断崖式掉零 (高负荷下瞬间骤降至 0，典型掉盘宕机)
			isDropToZero := (prev >= thCfg.WarnThreshold && val == 0)

			// 2. 剧烈跃变 (相对变化率超标且达到最小差值跨度)
			refBase := math.Max(baseline, math.Max(prev, 1.0))
			isRatioSpike := diff >= thCfg.MinDiff && (diff/refBase >= 1.5 || val >= refBase*2.0)

			// 3. 数值超越动态异常门限 (避免低水位正常波动被误报为突变)
			isAboveWarnThreshold := (val >= thCfg.WarnThreshold)

			// 4. 突破严重过载硬墙 (即使平稳爬坡，但数值达到临界危险水位)
			isCriticalWall := (val >= thCfg.CritThreshold)

			// 复合判定：突增必须同时满足 (变化率超标 AND 突破动态异常门限)，或突破严重硬墙，或高位断崖式掉零
			isAnomaly := isDropToZero || (isRatioSpike && isAboveWarnThreshold) || isCriticalWall
			if isAnomaly {
				sev := "WARNING"
				if isCriticalWall || isDropToZero || diff >= (thCfg.CritThreshold*1.5) {
					sev = "CRITICAL"
				}

				reason := fmt.Sprintf("%s 突增至 %.1f%s (超动态门限 %.1f, 前值: %.1f%s, 波动: +%.1f)",
					s.Name, val, s.Unit, thCfg.WarnThreshold, prev, s.Unit, diff)
				if val < prev {
					reason = fmt.Sprintf("%s 骤降至 %.1f%s (前值: %.1f%s, 跌落: -%.1f)",
						s.Name, val, s.Unit, prev, s.Unit, diff)
				}

				if !inBurst {
					inBurst = true
					burstStartIdx = i
					burstStartVal = val
					burstStartReason = reason
					burstStartSev = sev
					burstStartDiff = diff

					burstPeakIdx = i
					burstPeakVal = val
					burstPeakSev = sev
					burstPeakDiff = math.Max(diff, math.Abs(val-baseline))
					burstPointsCount = 1
				} else {
					if i-lastAnomIdx <= 2 {
						burstPointsCount++
						if val > burstPeakVal || (sev == "CRITICAL" && burstPeakSev != "CRITICAL") {
							burstPeakIdx = i
							burstPeakVal = val
							burstPeakSev = sev
							burstPeakDiff = math.Max(burstPeakDiff, math.Max(diff, math.Abs(val-baseline)))
						}
					} else {
						flushBurst()
						inBurst = true
						burstStartIdx = i
						burstStartVal = val
						burstStartReason = reason
						burstStartSev = sev
						burstStartDiff = diff

						burstPeakIdx = i
						burstPeakVal = val
						burstPeakSev = sev
						burstPeakDiff = math.Max(diff, math.Abs(val-baseline))
						burstPointsCount = 1
					}
				}
				lastAnomIdx = i
			} else {
				if inBurst && i-lastAnomIdx > 2 {
					flushBurst()
				}
			}
		}
		if inBurst {
			flushBurst()
		}
	}

	// 3. 结果合并与分级保全策略 (CRITICAL 100% 全保零截断)
	var finalAnomalies []model.ChartAnomaly
	finalAnomalies = append(finalAnomalies, criticalAnomalies...)

	// WARNING 告警补充至合理配额（上限 300）
	maxWarning := 300 - len(criticalAnomalies)
	if maxWarning > 0 {
		if len(warningAnomalies) > maxWarning {
			warningAnomalies = warningAnomalies[:maxWarning]
		}
		finalAnomalies = append(finalAnomalies, warningAnomalies...)
	}

	// 按时间升序排序
	sort.Slice(finalAnomalies, func(i, j int) bool {
		return finalAnomalies[i].Index < finalAnomalies[j].Index
	})

	return finalAnomalies
}

func detectAnomalies(xAxis []string, series []model.ChartSeries) []model.ChartAnomaly {
	return DetectAnomalies(xAxis, series)
}

func cleanGroupEmoji(name string) string {
	name = strings.TrimSpace(name)
	for _, p := range []string{"🌟", "🔥", "🚫", "📁", "📦"} {
		name = strings.TrimPrefix(name, p)
		name = strings.TrimSpace(name)
	}
	return name
}

// filterResponseByGroup 从全维度全量预降采样数据中毫秒级切片过滤出目标分组的数据 (实现 0ms 瞬间换组)
func filterResponseByGroup(allResp *model.ChartDataResponse, targetGroup string) *model.ChartDataResponse {
	if allResp == nil || targetGroup == "" || targetGroup == "__all__" {
		return allResp
	}
	cleanTG := cleanGroupEmoji(targetGroup)
	if targetGroup == "all" || strings.Contains(cleanTG, "全部") {
		return allResp
	}

	targetGroupName := targetGroup
	foundGroup := false
	for _, g := range allResp.Groups {
		if g.ID == targetGroup || g.Name == targetGroup || cleanGroupEmoji(g.Name) == cleanGroupEmoji(targetGroup) {
			targetGroupName = g.Name
			foundGroup = true
			break
		}
	}
	// 容错兜底：若指定的目标分组在当前可用分组中不存在，自动回退对齐到第 1 个可用分组
	if !foundGroup && len(allResp.Groups) > 0 {
		targetGroupName = allResp.Groups[0].Name
	}

	cleanTarget := cleanGroupEmoji(targetGroupName)
	cleanRawTarget := cleanGroupEmoji(targetGroup)

	filteredSeries := make([]model.ChartSeries, 0, len(allResp.Series))
	seriesNameMap := make(map[string]struct{})
	for _, s := range allResp.Series {
		cleanSGroup := cleanGroupEmoji(s.Group)
		matched := s.Group == targetGroupName || s.Group == targetGroup ||
			cleanSGroup == cleanTarget || cleanSGroup == cleanRawTarget
		if !matched && len(s.Groups) > 0 {
			for _, g := range s.Groups {
				cleanG := cleanGroupEmoji(g)
				if g == targetGroupName || g == targetGroup || cleanG == cleanTarget || cleanG == cleanRawTarget {
					matched = true
					break
				}
			}
		}
		if matched {
			filteredSeries = append(filteredSeries, s)
			seriesNameMap[s.Name] = struct{}{}
			if s.Metric != "" {
				seriesNameMap[s.Metric] = struct{}{}
			}
		}
	}

	// 核心革新：直接从全量预降采样突变列表中精准提取属于当前目标分组的所有突变事件（100% 原始高精检测成果）
	var filteredAnomalies []model.ChartAnomaly
	for _, a := range allResp.Anomalies {
		if _, ok := seriesNameMap[a.Metric]; ok {
			filteredAnomalies = append(filteredAnomalies, a)
			continue
		}
		// 容错匹配：判断 a.Metric 与组内系列名称的双向包含关系
		matched := false
		for sName := range seriesNameMap {
			if strings.Contains(a.Metric, sName) || strings.Contains(sName, a.Metric) {
				matched = true
				break
			}
		}
		if matched {
			filteredAnomalies = append(filteredAnomalies, a)
		}
	}

	// 若未提取到任何突变（例如全量未预计算或回退兼容），在当前分组系列上动态运行检测兜底
	if len(filteredAnomalies) == 0 && len(filteredSeries) > 0 && len(allResp.XAxis.Data) > 0 {
		filteredAnomalies = DetectAnomalies(allResp.XAxis.Data, filteredSeries)
	}

	// 体验革新：突变列表严格按照突变大小 TOP 降序排序（最大变化排第 1 位，点击上一处/下一处按变化大小导航），单组最多返回 100 条
	filteredAnomalies = SelectTopAnomalies(filteredAnomalies, 100)

	resCopy := *allResp
	resCopy.Series = filteredSeries
	resCopy.Anomalies = filteredAnomalies
	return &resCopy
}

// SelectTopAnomalies 筛选并严格按照突变大小 TOP 降序排序（变化幅度最大排第一位），支持限制最大返回条数
func SelectTopAnomalies(anomalies []model.ChartAnomaly, maxCount int) []model.ChartAnomaly {
	if len(anomalies) == 0 {
		return anomalies
	}

	type scoredAnomaly struct {
		anomaly model.ChartAnomaly
		score   float64
	}

	scored := make([]scoredAnomaly, len(anomalies))
	for i, a := range anomalies {
		score := 0.0
		// 1. CRITICAL 严重级别享有最高优先级
		if a.Severity == "CRITICAL" {
			score += 100000.0
		}
		// 2. 突变跃变量/跳变幅度加权
		if a.Diff > 0 {
			score += a.Diff * 10.0
		} else {
			score += math.Abs(a.Value)
		}
		scored[i] = scoredAnomaly{anomaly: a, score: score}
	}

	// 严格按照突变大小得分降序排序 (Top 1 为最大变化突变)
	sort.Slice(scored, func(i, j int) bool {
		if scored[i].score != scored[j].score {
			return scored[i].score > scored[j].score
		}
		return scored[i].anomaly.Index < scored[j].anomaly.Index
	})

	limit := len(scored)
	if maxCount > 0 && limit > maxCount {
		limit = maxCount
	}

	top := make([]model.ChartAnomaly, limit)
	for i := 0; i < limit; i++ {
		top[i] = scored[i].anomaly
	}

	// 严格保持突变大小 TOP 降序排列 (不按时间重新排序，初始定位变化最大点，上一处/下一处按变化大小导航)
	return top
}
