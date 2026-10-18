package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

// WorkerResult 是子进程执行单引擎解析后输出的结构化度量指标与正确性断言
type WorkerResult struct {
	EngineID               string  `json:"engine_id"`
	FilePath               string  `json:"file_path"`
	FileSizeBytes          int64   `json:"file_size_bytes"`
	ColdParseDurationMs    float64 `json:"cold_parse_duration_ms"`     // 冷解析耗时
	WarmDiskDurationMs     float64 `json:"warm_disk_duration_ms"`      // 磁盘持久化 gob 缓存命中耗时
	WarmMemoryDurationMs   float64 `json:"warm_memory_duration_ms"`    // 内存级缓存瞬时命中耗时
	JSONEncodingDurationMs float64 `json:"json_encoding_duration_ms"`  // 报文 JSON 序列化耗时
	BackendTotalDurationMs float64 `json:"backend_total_duration_ms"`  // 后端全链路总耗时 = 冷解析 + 序列化
	JSONSizeBytes          int64   `json:"json_size_bytes"`            // 响应报文 JSON 体积
	SeriesCount            int     `json:"series_count"`               // 产出折线/系列数量
	PointsCount            int     `json:"points_count"`               // X 轴时间戳点数
	FlameNodesCount        int     `json:"flame_nodes_count"`          // 火焰图节点数 (perf 专属)
	AnomaliesCount         int     `json:"anomalies_count"`            // 识别突变异常数
	Downsampled            bool    `json:"downsampled"`                // 是否触发降采样
	SpikeRetained          bool    `json:"spike_retained"`             // 极值尖峰是否完整保留
	LateTargetDetected     bool    `json:"late_target_detected"`       // 是否检出后半段出现的动态目标
	CorrectnessPassed      bool    `json:"correctness_passed"`         // 数据形状、数组长度与哨兵验证是否全量通过
	ValidationError        string  `json:"validation_error,omitempty"` // 校验失败详情
	InternalAllocMB        float64 `json:"internal_alloc_mb"`          // 进程内当前堆内存
	InternalTotalAllocMB   float64 `json:"internal_total_alloc_mb"`    // 进程累计总分配
	Error                  string  `json:"error,omitempty"`            // 异常信息
}

// RunWorkerInChildProcess 在独立子进程中执行单引擎冷热缓存解析、JSON 序列化与数据完整性校验
func RunWorkerInChildProcess(engineID string, filePath string, manifestPath string, cpuProfilePath, memProfilePath string) error {
	normID := NormalizeEngineID(engineID)
	rule := BuildBenchmarkRule(normID)
	if rule == nil {
		out := WorkerResult{
			EngineID: normID,
			FilePath: filePath,
			Error:    fmt.Sprintf("unknown engine rule: %s", normID),
		}
		return printJSON(out)
	}

	fi, err := os.Stat(filePath)
	if err != nil {
		out := WorkerResult{
			EngineID: normID,
			FilePath: filePath,
			Error:    fmt.Sprintf("stat file failed: %v", err),
		}
		return printJSON(out)
	}

	res := WorkerResult{
		EngineID:      normID,
		FilePath:      filePath,
		FileSizeBytes: fi.Size(),
	}

	// 读取 Manifest 契约文件 (若存在)
	var manifest *FixtureManifest
	if manifestPath != "" {
		mData, mErr := os.ReadFile(manifestPath)
		if mErr == nil {
			var m FixtureManifest
			if err := json.Unmarshal(mData, &m); err == nil {
				manifest = &m
			}
		}
	}

	// 1. 启动 CPU Profile (若指定)
	if cpuProfilePath != "" {
		fCPU, err := os.Create(cpuProfilePath)
		if err == nil {
			defer fCPU.Close()
			_ = pprof.StartCPUProfile(fCPU)
			defer pprof.StopCPUProfile()
		}
	}

	// 2. 清理子进程隔离环境中的缓存，确保冷启动解析
	worker.CleanAllChartDiskCaches()

	engine := worker.NewChartEngine()
	opts := worker.ChartEngineOptions{
		TargetGroup: "__all__",
		MaxPoints:   1500,
		BucketCount: 1000,
	}

	// 3. 执行冷应用缓存解析 (Cold Application Cache)
	coldStart := time.Now()
	resp, err := engine.ExecuteScriptWithOptions(context.Background(), rule, filePath, opts)
	coldDur := time.Since(coldStart)
	res.ColdParseDurationMs = float64(coldDur.Microseconds()) / 1000.0

	// 导出 Mem Profile (若指定)
	if memProfilePath != "" {
		fMem, err := os.Create(memProfilePath)
		if err == nil {
			defer fMem.Close()
			runtime.GC()
			_ = pprof.WriteHeapProfile(fMem)
		}
	}

	if err != nil {
		res.Error = fmt.Sprintf("cold parse failed: %v", err)
		return printJSON(res)
	}
	if resp == nil {
		res.Error = "response is nil after cold parse"
		return printJSON(res)
	}

	// 4. 提取输出形态与完备性
	res.Downsampled = resp.Downsampled
	res.PointsCount = len(resp.XAxis.Data)
	res.SeriesCount = len(resp.Series)
	res.AnomaliesCount = len(resp.Anomalies)
	if resp.Flamegraph != nil {
		res.FlameNodesCount = countFlameNodes(resp.Flamegraph.Root)
	}

	// 5. 测量 JSON 序列化开销与报文大小
	jsonStart := time.Now()
	jsonBytes, err := json.Marshal(resp)
	jsonDur := time.Since(jsonStart)
	res.JSONEncodingDurationMs = float64(jsonDur.Microseconds()) / 1000.0
	res.BackendTotalDurationMs = res.ColdParseDurationMs + res.JSONEncodingDurationMs
	if err != nil {
		res.Error = fmt.Sprintf("json.Marshal failed: %v", err)
		return printJSON(res)
	}
	res.JSONSizeBytes = int64(len(jsonBytes))

	// 6. 执行严格 Manifest 契约校验 (断言非空形状、等长数组、时间跨度覆盖、注入尖峰与动态后半程目标)
	correctnessPassed, spikeRetained, lateDetected, valErr := ValidateResponseAgainstManifest(normID, resp, manifest)
	res.CorrectnessPassed = correctnessPassed
	res.SpikeRetained = spikeRetained
	res.LateTargetDetected = lateDetected
	if valErr != nil {
		res.ValidationError = valErr.Error()
	}

	// 7. 测量内存缓存命中耗时 (Warm Memory Cache)
	memStart := time.Now()
	_, memErr := engine.ExecuteScriptWithOptions(context.Background(), rule, filePath, opts)
	memDur := time.Since(memStart)
	res.WarmMemoryDurationMs = float64(memDur.Microseconds()) / 1000.0
	if memErr != nil {
		res.Error = fmt.Sprintf("warm memory parse failed: %v", memErr)
		return printJSON(res)
	}

	// 8. 测量磁盘持久化 gob 缓存命中耗时 (Warm Disk Cache)
	worker.ClearMemoryChartCacheOnly()
	diskStart := time.Now()
	_, diskErr := engine.ExecuteScriptWithOptions(context.Background(), rule, filePath, opts)
	diskDur := time.Since(diskStart)
	res.WarmDiskDurationMs = float64(diskDur.Microseconds()) / 1000.0
	if diskErr != nil {
		res.Error = fmt.Sprintf("warm disk parse failed: %v", diskErr)
		return printJSON(res)
	}

	// 9. 采集子进程内部堆内存指标
	var m runtime.MemStats
	runtime.ReadMemStats(&m)
	res.InternalAllocMB = float64(m.Alloc) / (1024 * 1024)
	res.InternalTotalAllocMB = float64(m.TotalAlloc) / (1024 * 1024)

	return printJSON(res)
}

func countFlameNodes(node *model.FlameGraphNode) int {
	if node == nil {
		return 0
	}
	c := 1
	for _, child := range node.Children {
		c += countFlameNodes(child)
	}
	return c
}

func printJSON(val interface{}) error {
	data, err := json.Marshal(val)
	if err != nil {
		return err
	}
	fmt.Println(string(data))
	return nil
}
