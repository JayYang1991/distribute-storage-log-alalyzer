package main

import (
	"bytes"
	"dist-log-analyzer/internal/console"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// BaselineEngineResult 单引擎基准测试最终产出
type BaselineEngineResult struct {
	EngineID               string  `json:"engine_id"`
	Status                 string  `json:"status"` // PASS | SMOKE_PASS | FAIL_SLO | TIMEOUT | SafetyBudgetExceeded | OOM | INVALID | ERROR
	FileSizeBytes          int64   `json:"file_size_bytes"`
	FileSizeMB             float64 `json:"file_size_mb"`
	RecordCount            int64   `json:"record_count"`
	SampleCount            int64   `json:"sample_count"`
	TargetCount            int     `json:"target_count"`
	ColdParseDurationMs    float64 `json:"cold_parse_duration_ms"`    // 冷解析耗时 (含 gob 缓存落盘)
	WarmDiskDurationMs     float64 `json:"warm_disk_duration_ms"`     // 读磁盘 gob 缓存耗时
	WarmMemoryDurationMs   float64 `json:"warm_memory_duration_ms"`   // 内存缓存耗时
	JSONEncodingDurationMs float64 `json:"json_encoding_duration_ms"` // JSON 序列化耗时
	BackendTotalDurationMs float64 `json:"backend_total_duration_ms"` // 后端总耗时 = 冷解析 + 序列化 (SLO 门禁对象)
	JSONSizeBytes          int64   `json:"json_size_bytes"`           // JSON 体积
	SeriesCount            int     `json:"series_count"`              // 系列数
	PointsCount            int     `json:"points_count"`              // 时间点数
	FlameNodesCount        int     `json:"flame_nodes_count"`         // 火焰图节点数
	AnomaliesCount         int     `json:"anomalies_count"`           // 突变数
	PeakRSSMB              float64 `json:"peak_rss_mb"`               // 宿主采样观测到的峰值物理内存
	ChildAllocMB           float64 `json:"child_alloc_mb"`            // 子进程内部堆内存
	Downsampled            bool    `json:"downsampled"`
	SpikeRetained          bool    `json:"spike_retained"`
	LateTargetDetected     bool    `json:"late_target_detected"`
	CorrectnessPassed      bool    `json:"correctness_passed"`
	GenerationTimeMs       float64 `json:"generation_time_ms"`
	ProcessDurationMs      float64 `json:"process_duration_ms"`    // 子进程全生命周期耗时
	ProcessOverheadMs      float64 `json:"process_overhead_ms"`    // 进程启动与运行时开销
	APIPendingStatus       string  `json:"api_pending_status"`     // API 传输度量标记
	BrowserPendingStatus   string  `json:"browser_pending_status"` // 浏览器 DOM 与重绘度量标记
	ValidationError        string  `json:"validation_error,omitempty"`
	Error                  string  `json:"error,omitempty"`
}

// BaselineReport 全量十引擎基准报告
type BaselineReport struct {
	Timestamp      string                 `json:"timestamp"`
	GoVersion      string                 `json:"go_version"`
	CPUs           int                    `json:"cpus"`
	GOMAXPROCS     int                    `json:"gomaxprocs"`
	TargetSizeMB   int                    `json:"target_size_mb"`
	SLOThresholdMs float64                `json:"slo_threshold_ms"`
	MemBudgetMB    int                    `json:"mem_budget_mb"`
	TimeoutSec     int                    `json:"timeout_sec"`
	IsSmoke        bool                   `json:"is_smoke"`
	TotalEngines   int                    `json:"total_engines"`
	PassCount      int                    `json:"pass_count"`
	FailCount      int                    `json:"fail_count"`
	Results        []BaselineEngineResult `json:"results"`
}

// EvaluateEngineStatus 统一评估引擎状态，确保 Supervisor 与单元测试共享严格判定逻辑
var consoleOut = console.NewWriter(os.Stdout)

func EvaluateEngineStatus(res *BaselineEngineResult, sloThresholdMs float64, isSmoke bool) {
	if res.Status != "OK" {
		// 已被判定为 TIMEOUT, SafetyBudgetExceeded, OOM, INVALID, ERROR 等
		return
	}

	// 1. 严格正确性与哨兵断言
	if !res.CorrectnessPassed || !res.SpikeRetained || !res.LateTargetDetected || res.ValidationError != "" {
		res.Status = "INVALID"
		if res.Error == "" && res.ValidationError != "" {
			res.Error = res.ValidationError
		}
		return
	}

	// 2. 非空形状断言
	if res.PointsCount == 0 && res.FlameNodesCount == 0 {
		res.Status = "INVALID"
		res.Error = "empty response shape: 0 points and 0 flame nodes"
		return
	}

	// 3. 有效有限耗时断言：负数、NaN、Inf 或未度量归为 INVALID
	if math.IsNaN(res.BackendTotalDurationMs) || math.IsInf(res.BackendTotalDurationMs, 0) || res.BackendTotalDurationMs <= 0 {
		res.Status = "INVALID"
		res.Error = fmt.Sprintf("invalid or non-finite backend duration: %v ms", res.BackendTotalDurationMs)
		return
	}

	// 4. 1.0 秒 SLO 门禁判定：以 BackendTotal = 冷解析 + 序列化 为准
	if res.BackendTotalDurationMs <= sloThresholdMs {
		if isSmoke {
			// Smoke 测试无论耗时多短，绝不能伪称 512MiB PASS
			res.Status = "SMOKE_PASS"
		} else {
			res.Status = "PASS"
		}
	} else {
		res.Status = "FAIL_SLO"
	}
}

// RunHarness 协调执行十引擎压测基准与资源看护
func RunHarness(
	engineFilter string,
	sizeMiB int,
	memBudgetMB int,
	timeoutSec int,
	perfVariant string,
	profileEngine string,
	reportPath string,
	enforce bool,
	smoke bool,
) (*BaselineReport, error) {
	if enforce && smoke {
		return nil, fmt.Errorf("--enforce cannot be combined with --smoke: smoke runs must never report 512MiB SLO pass")
	}

	if !smoke && sizeMiB < 512 {
		return nil, fmt.Errorf("size-mib %d < 512 is rejected in strict baseline mode (use --smoke for smaller smoke sizes)", sizeMiB)
	}
	if sizeMiB <= 0 || sizeMiB > 16384 {
		return nil, fmt.Errorf("invalid size-mib: %d (must be between 1 and 16384)", sizeMiB)
	}
	if memBudgetMB <= 0 {
		return nil, fmt.Errorf("mem-budget-mb %d must be positive", memBudgetMB)
	}
	if timeoutSec <= 0 {
		return nil, fmt.Errorf("timeout-sec %d must be positive", timeoutSec)
	}
	if perfVariant != "folded" && perfVariant != "script" {
		return nil, fmt.Errorf("invalid perf-variant: %s (must be 'folded' or 'script')", perfVariant)
	}

	// 校验注册的原生解析器完备性
	if err := VerifyRegisteredParserCoverage(); err != nil {
		return nil, fmt.Errorf("parser registration coverage mismatch: %w", err)
	}

	targetBytes := int64(sizeMiB) * 1024 * 1024
	selfExe, err := os.Executable()
	if err != nil {
		selfExe = os.Args[0]
	}

	enginesToRun := BenchmarkEngineIDs
	if engineFilter != "" {
		norm := NormalizeEngineID(engineFilter)
		found := false
		for _, e := range BenchmarkEngineIDs {
			if e == norm {
				found = true
				break
			}
		}
		if !found {
			return nil, fmt.Errorf("unknown engine filter: %s", engineFilter)
		}
		enginesToRun = []string{norm}
	}

	report := &BaselineReport{
		Timestamp: time.Now().Format(time.RFC3339),
		GoVersion: runtime.Version(), CPUs: runtime.NumCPU(), GOMAXPROCS: runtime.GOMAXPROCS(0),
		TargetSizeMB:   sizeMiB,
		SLOThresholdMs: 1000.0,
		MemBudgetMB:    memBudgetMB,
		TimeoutSec:     timeoutSec,
		IsSmoke:        smoke,
		TotalEngines:   len(enginesToRun),
		Results:        make([]BaselineEngineResult, 0, len(enginesToRun)),
	}

	modeLabel := fmt.Sprintf("%dMiB 大文件性能与资源基准测试", sizeMiB)
	if smoke {
		modeLabel = fmt.Sprintf("SMOKE 验证模式 (%dMiB, 非 512MiB 认证)", sizeMiB)
	}

	fmt.Fprintf(consoleOut, "\n====================================================================================================\n")
	fmt.Fprintf(consoleOut, "🚀 启动时序图表引擎 %s (SLO: <= 1.0s, RSS Budget: %dMB, Timeout: %ds)\n", modeLabel, memBudgetMB, timeoutSec)
	fmt.Fprintf(consoleOut, "====================================================================================================\n")

	for _, eng := range enginesToRun {
		fmt.Fprintf(consoleOut, "\n▶ [%s] 开始生成代表性压测样本与契约 Manifest (目标 >= %d MiB)...\n", eng, sizeMiB)
		ext := ".log"
		if eng == "perf" {
			if perfVariant == "script" {
				ext = ".script"
			} else {
				ext = ".folded"
			}
		}

		tmpDir := os.TempDir()
		tmpFile := filepath.Join(tmpDir, fmt.Sprintf("chart_perf_%s_%d%s", eng, time.Now().UnixNano(), ext))
		manifestFile := filepath.Join(tmpDir, fmt.Sprintf("chart_perf_%s_%d_manifest.json", eng, time.Now().UnixNano()))

		// 1. 生成样本文件与 Manifest
		genMeta, genErr := GenerateFixture(eng, tmpFile, targetBytes, perfVariant)
		if genErr != nil {
			_ = os.Remove(tmpFile)
			_ = os.Remove(manifestFile)
			fmt.Fprintf(consoleOut, "❌ [%s] 数据集生成失败: %v\n", eng, genErr)
			report.FailCount++
			report.Results = append(report.Results, BaselineEngineResult{
				EngineID: eng,
				Status:   "ERROR",
				Error:    fmt.Sprintf("fixture generation failed: %v", genErr),
			})
			continue
		}

		// 持久化临时 Manifest 文件供子进程校验
		if genMeta.Manifest != nil {
			mData, _ := json.Marshal(genMeta.Manifest)
			_ = os.WriteFile(manifestFile, mData, 0600)
		}

		fmt.Fprintf(consoleOut, "✔ [%s] 生成完成: 大小 %.2f MB, 样本 %d, 记录 %d, 哨兵 %d 个, 耗时 %.1f ms\n",
			eng, float64(genMeta.FileSizeBytes)/(1024*1024), genMeta.SampleCount, genMeta.RecordCount, len(genMeta.Manifest.Sentinels), genMeta.GenerationTimeMs)

		// 2. 隔离执行子进程，并进行 RSS 与超时监控
		cpuProf := ""
		memProf := ""
		if profileEngine == eng || profileEngine == "all" {
			cpuProf = filepath.Join(tmpDir, fmt.Sprintf("chart_perf_%s_cpu.pprof", eng))
			memProf = filepath.Join(tmpDir, fmt.Sprintf("chart_perf_%s_mem.pprof", eng))
			fmt.Fprintf(consoleOut, "🔍 [%s] 已开启 CPU/Mem 采样剖析: %s\n", eng, cpuProf)
		}

		res := executeSupervisedChild(selfExe, eng, tmpFile, manifestFile, genMeta, memBudgetMB, timeoutSec, cpuProf, memProf)

		// 3. 立即清理临时文件与 Manifest，确保磁盘顺序释放
		_ = os.Remove(tmpFile)
		_ = os.Remove(manifestFile)

		// 4. 判定门禁与正确性断言
		EvaluateEngineStatus(&res, report.SLOThresholdMs, smoke)
		if res.Status == "PASS" {
			report.PassCount++
		} else {
			report.FailCount++
		}

		report.Results = append(report.Results, res)
		fmt.Fprintf(consoleOut, "🏁 [%s] 状态: %-8s | 后端总耗时: %7.1fms (冷解析: %7.1fms, JSON: %5.1fms) | 磁盘缓存: %5.1fms | 内存缓存: %4.2fms | 峰值RSS: %6.1fMB\n",
			eng, res.Status, res.BackendTotalDurationMs, res.ColdParseDurationMs, res.JSONEncodingDurationMs, res.WarmDiskDurationMs, res.WarmMemoryDurationMs, res.PeakRSSMB)
	}

	// 输出格式化总结表
	printSummaryTable(report)

	// 导出报告
	if reportPath != "" {
		data, err := json.MarshalIndent(report, "", "  ")
		if err != nil {
			return report, fmt.Errorf("failed to marshal baseline report: %w", err)
		}
		if writeErr := os.WriteFile(reportPath, data, 0644); writeErr != nil {
			return report, fmt.Errorf("failed to persist report to %s: %w", reportPath, writeErr)
		}
		fmt.Fprintf(consoleOut, "\n📄 完整基准报告已持久化写入: %s\n", reportPath)
	}

	if enforce && report.FailCount > 0 {
		return report, fmt.Errorf("baseline enforcement failed: %d/%d engines failed against 1.0s SLO or exceeded limits", report.FailCount, report.TotalEngines)
	}

	return report, nil
}

// boundedWriter 有界写入器，防止子进程异常巨量输出撑爆 Supervisor 内存
type boundedWriter struct {
	buf   bytes.Buffer
	limit int
}

func (b *boundedWriter) Write(p []byte) (n int, err error) {
	if b.buf.Len() >= b.limit {
		return len(p), nil
	}
	rem := b.limit - b.buf.Len()
	if len(p) > rem {
		n, err = b.buf.Write(p[:rem])
		return len(p), err
	}
	return b.buf.Write(p)
}

func (b *boundedWriter) Bytes() []byte {
	return b.buf.Bytes()
}

func (b *boundedWriter) String() string {
	return b.buf.String()
}

// executeSupervisedChild 在受限与完全隔离环境下启动子进程，监控真实 RSS 与死限
func executeSupervisedChild(
	selfExe, engineID, filePath, manifestPath string,
	genMeta *GeneratorMeta,
	memBudgetMB, timeoutSec int,
	cpuProf, memProf string,
) BaselineEngineResult {
	startProc := time.Now()
	res := BaselineEngineResult{
		EngineID:             engineID,
		FileSizeBytes:        genMeta.FileSizeBytes,
		FileSizeMB:           float64(genMeta.FileSizeBytes) / (1024 * 1024),
		RecordCount:          genMeta.RecordCount,
		SampleCount:          genMeta.SampleCount,
		TargetCount:          genMeta.TargetCount,
		GenerationTimeMs:     genMeta.GenerationTimeMs,
		APIPendingStatus:     "backend_measured",
		BrowserPendingStatus: "pending_browser_metric",
	}

	// 1. 为子进程建立完全隔离的专属 TMPDIR，杜绝污染运行中应用的全局缓存
	childTmpDir, err := os.MkdirTemp("", "chart_perf_child_*")
	if err != nil {
		res.Status = "ERROR"
		res.Error = fmt.Sprintf("create isolated child TMPDIR failed: %v", err)
		return res
	}
	defer func() {
		_ = os.RemoveAll(childTmpDir)
	}()

	args := []string{
		"--internal-worker-engine", engineID,
		"--internal-worker-file", filePath,
	}
	if manifestPath != "" {
		args = append(args, "--internal-worker-manifest", manifestPath)
	}
	if cpuProf != "" {
		args = append(args, "--internal-worker-cpuprof", cpuProf)
	}
	if memProf != "" {
		args = append(args, "--internal-worker-memprof", memProf)
	}

	cmd := exec.Command(selfExe, args...)
	setChildProcessGroup(cmd)
	cmd.Env = append(os.Environ(), "TMPDIR="+childTmpDir)

	stdoutBuf := &boundedWriter{limit: 4 * 1024 * 1024} // 4MB 上限
	stderrBuf := &boundedWriter{limit: 1 * 1024 * 1024} // 1MB 上限
	cmd.Stdout = stdoutBuf
	cmd.Stderr = stderrBuf

	if err := cmd.Start(); err != nil {
		res.Status = "ERROR"
		res.Error = fmt.Sprintf("start child process failed: %v", err)
		return res
	}

	pid := cmd.Process.Pid
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	var timeoutChan <-chan time.Time
	if timeoutSec > 0 {
		timeoutChan = time.After(time.Duration(timeoutSec) * time.Second)
	} else {
		// 0 秒死限立即超时
		ch := make(chan time.Time, 1)
		ch <- time.Now()
		timeoutChan = ch
	}

	var peakRSSMB float64
	killedReason := ""

	for {
		select {
		case err := <-done:
			res.ProcessDurationMs = float64(time.Since(startProc).Microseconds()) / 1000.0
			res.PeakRSSMB = peakRSSMB

			if killedReason != "" {
				res.Status = killedReason
				return res
			}

			if err != nil {
				// 检查子进程是否因内核 OOM Killer 强行 SIGKILL (非 supervisor 看护主动终止)
				if isOOMKilled(err) {
					res.Status = "OOM"
					res.Error = fmt.Sprintf("child killed by kernel OOM killer (signal 9), stderr: %s", strings.TrimSpace(stderrBuf.String()))
					return res
				}
				res.Status = "ERROR"
				res.Error = fmt.Sprintf("child process exited with error: %v, stderr: %s", err, strings.TrimSpace(stderrBuf.String()))
				return res
			}

			// 解析子进程输出 JSON
			var wRes WorkerResult
			outBytes := stdoutBuf.Bytes()
			lines := strings.Split(strings.TrimSpace(string(outBytes)), "\n")
			jsonFound := false
			for i := len(lines) - 1; i >= 0; i-- {
				trimmed := strings.TrimSpace(lines[i])
				if strings.HasPrefix(trimmed, "{") && strings.HasSuffix(trimmed, "}") {
					if uErr := json.Unmarshal([]byte(trimmed), &wRes); uErr == nil {
						jsonFound = true
						break
					}
				}
			}

			if !jsonFound {
				res.Status = "INVALID"
				res.Error = fmt.Sprintf("failed to parse worker JSON response, stdout: %s", string(outBytes))
				return res
			}

			if wRes.Error != "" {
				res.Status = "ERROR"
				res.Error = wRes.Error
				return res
			}

			// 防篡改校验：子进程回传文件大小必须与原始生成大小绝对一致
			if wRes.FileSizeBytes != genMeta.FileSizeBytes {
				res.Status = "INVALID"
				res.Error = fmt.Sprintf("forged child file size: expected %d bytes, got %d bytes", genMeta.FileSizeBytes, wRes.FileSizeBytes)
				return res
			}

			res.Status = "OK"
			res.ColdParseDurationMs = wRes.ColdParseDurationMs
			res.WarmDiskDurationMs = wRes.WarmDiskDurationMs
			res.WarmMemoryDurationMs = wRes.WarmMemoryDurationMs
			res.JSONEncodingDurationMs = wRes.JSONEncodingDurationMs
			res.BackendTotalDurationMs = wRes.BackendTotalDurationMs
			if res.BackendTotalDurationMs == 0 && (res.ColdParseDurationMs > 0 || res.JSONEncodingDurationMs > 0) {
				res.BackendTotalDurationMs = res.ColdParseDurationMs + res.JSONEncodingDurationMs
			}
			res.ProcessOverheadMs = res.ProcessDurationMs - res.BackendTotalDurationMs
			if res.ProcessOverheadMs < 0 {
				res.ProcessOverheadMs = 0
			}
			res.JSONSizeBytes = wRes.JSONSizeBytes
			res.SeriesCount = wRes.SeriesCount
			res.PointsCount = wRes.PointsCount
			res.FlameNodesCount = wRes.FlameNodesCount
			res.AnomaliesCount = wRes.AnomaliesCount
			res.Downsampled = wRes.Downsampled
			res.SpikeRetained = wRes.SpikeRetained
			res.LateTargetDetected = wRes.LateTargetDetected
			res.CorrectnessPassed = wRes.CorrectnessPassed
			res.ValidationError = wRes.ValidationError
			res.ChildAllocMB = wRes.InternalAllocMB
			return res

		case <-timeoutChan:
			killedReason = "TIMEOUT"
			res.Error = fmt.Sprintf("execution exceeded timeout deadline of %ds", timeoutSec)
			killProcessGroup(pid)

		case <-ticker.C:
			curRSS, rssErr := readProcRSSMB(pid)
			if rssErr == nil {
				if curRSS > peakRSSMB {
					peakRSSMB = curRSS
				}
				if curRSS > float64(memBudgetMB) {
					killedReason = "SafetyBudgetExceeded"
					res.Error = fmt.Sprintf("RSS %.1fMB exceeded supervisor safety budget of %dMB", curRSS, memBudgetMB)
					killProcessGroup(pid)
				}
			}
		}
	}
}

// readProcRSSMB 读取 /proc/<pid>/statm 中的物理内存页数折算为 MB，非 Linux 或不可用时明确返回错误
func readProcRSSMB(pid int) (float64, error) {
	if runtime.GOOS != "linux" {
		return 0, fmt.Errorf("readProcRSSMB is only supported on linux")
	}

	statmPath := fmt.Sprintf("/proc/%d/statm", pid)
	data, err := os.ReadFile(statmPath)
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(data))
	if len(fields) >= 2 {
		pages, err := strconv.ParseInt(fields[1], 10, 64)
		if err == nil {
			pageSize := int64(os.Getpagesize())
			return float64(pages*pageSize) / (1024 * 1024), nil
		}
		return 0, err
	}
	return 0, fmt.Errorf("malformed statm content")
}

func printSummaryTable(r *BaselineReport) {
	fmt.Fprintf(consoleOut, "\n===================================================================================================================================\n")
	fmt.Fprintf(consoleOut, " 📊 原生引擎 %dMiB 基准测试性能汇总表 (SLO 门禁: 后端总耗时 <= 1000.0ms, 内存上限: %dMB)\n", r.TargetSizeMB, r.MemBudgetMB)
	fmt.Fprintf(consoleOut, "===================================================================================================================================\n")
	fmt.Fprintf(consoleOut, "%-12s | %-16s | %8s | %10s | %8s | %9s | %8s | %8s | %7s | %6s | %5s\n",
		"引擎 ID", "最终状态", "大小(MB)", "后端总耗时", "JSON(ms)", "磁盘缓存", "内存缓存", "峰值RSS", "系列/点", "突变", "保真")
	fmt.Fprintf(consoleOut, "-------------+------------------+----------+------------+----------+-----------+----------+----------+---------+--------+-------\n")

	for _, item := range r.Results {
		seriesPt := fmt.Sprintf("%d/%d", item.SeriesCount, item.PointsCount)
		if item.FlameNodesCount > 0 {
			seriesPt = fmt.Sprintf("flame:%d", item.FlameNodesCount)
		}
		retained := "✔"
		if !item.SpikeRetained || !item.LateTargetDetected || !item.CorrectnessPassed {
			retained = "❌"
		}

		backendStr := fmt.Sprintf("%8.1fms", item.BackendTotalDurationMs)
		if item.Status != "PASS" && item.Status != "SMOKE_PASS" && item.Status != "FAIL_SLO" {
			backendStr = "-"
		}

		fmt.Fprintf(consoleOut, "%-12s | %-16s | %8.1f | %10s | %6.1fms | %7.1fms | %6.2fms | %6.1fMB | %7s | %6d | %5s\n",
			item.EngineID, item.Status, item.FileSizeMB, backendStr, item.JSONEncodingDurationMs,
			item.WarmDiskDurationMs, item.WarmMemoryDurationMs, item.PeakRSSMB, seriesPt, item.AnomaliesCount, retained)
	}
	fmt.Fprintf(consoleOut, "===================================================================================================================================\n")
	fmt.Fprintf(consoleOut, " 测试概览: 总计 %d 引擎, 通过 %d, 未达标/失败 %d (SLO: <= %.0fms, Smoke: %v)\n\n",
		r.TotalEngines, r.PassCount, r.FailCount, r.SLOThresholdMs, r.IsSmoke)
}
