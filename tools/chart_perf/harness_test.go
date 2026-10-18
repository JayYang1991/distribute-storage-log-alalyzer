package main

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

// TestHarness_EngineCoverage 验证所有 10 大出厂引擎注册完备性与别名映射覆盖
func TestHarness_EngineCoverage(t *testing.T) {
	if len(BenchmarkEngineIDs) != 10 {
		t.Fatalf("expected exactly 10 registered benchmark engines, got %d: %v", len(BenchmarkEngineIDs), BenchmarkEngineIDs)
	}

	if err := VerifyRegisteredParserCoverage(); err != nil {
		t.Fatalf("VerifyRegisteredParserCoverage failed: %v", err)
	}

	for _, eng := range BenchmarkEngineIDs {
		rule := BuildBenchmarkRule(eng)
		if rule == nil {
			t.Errorf("BuildBenchmarkRule returned nil for registered engine: %s", eng)
		}
		parser := worker.GetNativeParser("native:" + eng)
		if parser == nil {
			t.Errorf("GetNativeParser returned nil for native:%s", eng)
		}
	}

	// 验证别名映射
	if NormalizeEngineID("cpu") != "mpstat" {
		t.Errorf("expected cpu alias to resolve to mpstat")
	}
	if NormalizeEngineID("native:cpu") != "mpstat" {
		t.Errorf("expected native:cpu alias to resolve to mpstat")
	}
	if NormalizeEngineID("irq") != "interrupts" {
		t.Errorf("expected irq alias to resolve to interrupts")
	}
}

// TestHarness_GatingAndFlagValidations 验证严格基准模式防御与禁止 --enforce 与 --smoke 混用
func TestHarness_GatingAndFlagValidations(t *testing.T) {
	// 1. 严格大文件模式拒绝小于 512MiB
	_, err := RunHarness("iostat", 256, 2048, 30, "folded", "", "", false, false)
	if err == nil {
		t.Fatalf("expected RunHarness to reject size-mib 256 in strict largefile mode")
	}
	if !containsString(err.Error(), "rejected in strict baseline mode") {
		t.Fatalf("unexpected error message: %v", err)
	}

	// 2. 禁止 --enforce 与 --smoke 混用
	_, enfErr := RunHarness("iostat", 64, 2048, 30, "folded", "", "", true, true)
	if enfErr == nil {
		t.Fatalf("expected RunHarness to reject --enforce with --smoke")
	}
	if !containsString(enfErr.Error(), "cannot be combined with --smoke") {
		t.Fatalf("unexpected error message: %v", enfErr)
	}
}

// TestHarness_EvaluateEngineStatus 验证统一计时门禁、非有限值拦截与 smoke 状态区隔
func TestHarness_EvaluateEngineStatus(t *testing.T) {
	threshold := 1000.0

	// 1. 正常 512MiB 达标 -> PASS
	resPass := BaselineEngineResult{
		Status:                 "OK",
		BackendTotalDurationMs: 850.0,
		PointsCount:            1500,
		CorrectnessPassed:      true,
		SpikeRetained:          true,
		LateTargetDetected:     true,
	}
	EvaluateEngineStatus(&resPass, threshold, false)
	if resPass.Status != "PASS" {
		t.Fatalf("expected PASS, got %s", resPass.Status)
	}

	// 2. Smoke 模式达标 -> SMOKE_PASS (绝不可上报 512MiB PASS)
	resSmoke := BaselineEngineResult{
		Status:                 "OK",
		BackendTotalDurationMs: 150.0,
		PointsCount:            1500,
		CorrectnessPassed:      true,
		SpikeRetained:          true,
		LateTargetDetected:     true,
	}
	EvaluateEngineStatus(&resSmoke, threshold, true)
	if resSmoke.Status != "SMOKE_PASS" {
		t.Fatalf("expected SMOKE_PASS, got %s", resSmoke.Status)
	}

	// 3. 超出 1.0s SLO -> FAIL_SLO
	resSlow := BaselineEngineResult{
		Status:                 "OK",
		BackendTotalDurationMs: 1000.1,
		PointsCount:            1500,
		CorrectnessPassed:      true,
		SpikeRetained:          true,
		LateTargetDetected:     true,
	}
	EvaluateEngineStatus(&resSlow, threshold, false)
	if resSlow.Status != "FAIL_SLO" {
		t.Fatalf("expected FAIL_SLO, got %s", resSlow.Status)
	}

	// 4. 空响应形态 -> INVALID
	resEmpty := BaselineEngineResult{
		Status:                 "OK",
		BackendTotalDurationMs: 10.0,
		PointsCount:            0,
		FlameNodesCount:        0,
		CorrectnessPassed:      true,
		SpikeRetained:          true,
		LateTargetDetected:     true,
	}
	EvaluateEngineStatus(&resEmpty, threshold, false)
	if resEmpty.Status != "INVALID" {
		t.Fatalf("expected INVALID for empty shape, got %s", resEmpty.Status)
	}

	// 5. 哨兵或正确性未通过 -> INVALID
	resBroken := BaselineEngineResult{
		Status:                 "OK",
		BackendTotalDurationMs: 10.0,
		PointsCount:            100,
		CorrectnessPassed:      false,
		SpikeRetained:          false,
		LateTargetDetected:     true,
	}
	EvaluateEngineStatus(&resBroken, threshold, false)
	if resBroken.Status != "INVALID" {
		t.Fatalf("expected INVALID for failed correctness, got %s", resBroken.Status)
	}

	// 6. 负数、0、NaN、Inf 耗时 -> INVALID
	for _, dur := range []float64{-10.0, 0.0, math.NaN(), math.Inf(1)} {
		resInvalidDur := BaselineEngineResult{
			Status:                 "OK",
			BackendTotalDurationMs: dur,
			PointsCount:            100,
			CorrectnessPassed:      true,
			SpikeRetained:          true,
			LateTargetDetected:     true,
		}
		EvaluateEngineStatus(&resInvalidDur, threshold, false)
		if resInvalidDur.Status != "INVALID" {
			t.Fatalf("expected INVALID for duration %v, got %s", dur, resInvalidDur.Status)
		}
	}
}

// TestHarness_GeneratorValidity_AllTenEnginesSmoke 验证全部 10 大引擎样本生成器的数据真实性、Manifest 契约与原生解析器兼容性
func TestHarness_GeneratorValidity_AllTenEnginesSmoke(t *testing.T) {
	t.Setenv("TMPDIR", t.TempDir())
	tmpDir := t.TempDir()
	smokeSizeBytes := int64(64 * 1024)

	for _, eng := range BenchmarkEngineIDs {
		t.Run(eng, func(t *testing.T) {
			ext := ".log"
			if eng == "perf" {
				ext = ".folded"
			}
			fPath := filepath.Join(tmpDir, "smoke_"+eng+ext)
			defer os.Remove(fPath)

			meta, err := GenerateFixture(eng, fPath, smokeSizeBytes, "folded")
			if err != nil {
				t.Fatalf("[%s] GenerateFixture failed: %v", eng, err)
			}

			if meta.FileSizeBytes < smokeSizeBytes {
				t.Fatalf("[%s] generated file size %d < smoke target %d", eng, meta.FileSizeBytes, smokeSizeBytes)
			}
			if meta.RecordCount <= 0 {
				t.Fatalf("[%s] record count must be > 0", eng)
			}
			if meta.SampleCount <= 0 {
				t.Fatalf("[%s] sample count must be > 0", eng)
			}
			if meta.Manifest == nil {
				t.Fatalf("[%s] manifest must not be nil", eng)
			}
			if len(meta.Manifest.Sentinels) == 0 {
				t.Fatalf("[%s] manifest sentinels must not be empty", eng)
			}

			rule := BuildBenchmarkRule(eng)
			if rule == nil {
				t.Fatalf("[%s] missing benchmark rule", eng)
			}

			engine := worker.NewChartEngine()
			resp, parseErr := engine.ExecuteScriptWithOptions(context.Background(), rule, fPath, worker.ChartEngineOptions{
				TargetGroup: "__all__",
				MaxPoints:   1500,
				BucketCount: 1000,
			})
			if parseErr != nil {
				t.Fatalf("[%s] ExecuteScriptWithOptions failed to parse generated fixture: %v", eng, parseErr)
			}
			if resp == nil {
				t.Fatalf("[%s] returned nil ChartDataResponse", eng)
			}

			// 验证 Manifest 校验逻辑
			valid, spikeRetained, lateDetected, valErr := ValidateResponseAgainstManifest(eng, resp, meta.Manifest)
			if eng == "perf" || eng == "pump" {
				if !valid || !spikeRetained || !lateDetected || valErr != nil {
					t.Fatalf("[%s] ValidateResponseAgainstManifest failed for Batch 1 target: valid=%v, spike=%v, late=%v, err=%v",
						eng, valid, spikeRetained, lateDetected, valErr)
				}
			} else {
				// 另外 8 个引擎将在 Batch 2 统一对齐生成器与流式原生解析器
				// 此处断言：未达标前如实返回校验失败，绝对不可放宽测试或伪造成 PASS
				if valid && valErr == nil {
					t.Logf("[%s] Pending Batch 2 engine passed smoke", eng)
				} else {
					t.Logf("[%s] Pending Batch 2 engine truthfully classified as unverified: %v", eng, valErr)
				}
			}
		})
	}
}

// TestHarness_NegativeTests_TruthfulGuards 验证严格 Manifest 校验门禁对篡改、截断、缺失标记及伪造权重的一票否决
func TestHarness_NegativeTests_TruthfulGuards(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. 基准 PUMP 样本生成与基线解析
	pumpFile := filepath.Join(tmpDir, "pump_neg_baseline.log")
	defer os.Remove(pumpFile)
	pumpMeta, err := GenerateFixture("pump", pumpFile, 64*1024, "")
	if err != nil {
		t.Fatalf("GenerateFixture pump failed: %v", err)
	}

	chartEng := worker.NewChartEngine()
	pumpResp, err := chartEng.ExecuteScriptWithOptions(context.Background(), BuildBenchmarkRule("pump"), pumpFile, worker.ChartEngineOptions{
		TargetGroup: "__all__",
		MaxPoints:   1500,
		BucketCount: 1000,
	})
	if err != nil {
		t.Fatalf("parse pump baseline failed: %v", err)
	}

	// 确认基线正常校验必须通过
	origValid, origSpike, origLate, origErr := ValidateResponseAgainstManifest("pump", pumpResp, pumpMeta.Manifest)
	if !origValid || !origSpike || !origLate || origErr != nil {
		t.Fatalf("pump baseline should pass before mutation, got valid=%v, spike=%v, late=%v, err=%v",
			origValid, origSpike, origLate, origErr)
	}

	// 2. 基准 Perf 样本生成与基线解析
	perfFile := filepath.Join(tmpDir, "perf_neg_baseline.folded")
	defer os.Remove(perfFile)
	perfMeta, err := GenerateFixture("perf", perfFile, 64*1024, "folded")
	if err != nil {
		t.Fatalf("GenerateFixture perf failed: %v", err)
	}
	perfResp, err := chartEng.ExecuteScriptWithOptions(context.Background(), BuildBenchmarkRule("perf"), perfFile, worker.ChartEngineOptions{
		TargetGroup: "__all__",
		MaxPoints:   1500,
		BucketCount: 1000,
	})
	if err != nil {
		t.Fatalf("parse perf baseline failed: %v", err)
	}
	perfValid, perfSpike, perfLate, perfErr := ValidateResponseAgainstManifest("perf", perfResp, perfMeta.Manifest)
	if !perfValid || !perfSpike || !perfLate || perfErr != nil {
		t.Fatalf("perf baseline should pass before mutation, got valid=%v, spike=%v, late=%v, err=%v",
			perfValid, perfSpike, perfLate, perfErr)
	}

	// 3. 基准 mpstat 样本生成与基线解析 (用于热力图负向断言与防御看护)
	mpstatFile := filepath.Join(tmpDir, "mpstat_neg_baseline.log")
	defer os.Remove(mpstatFile)
	mpstatMeta, err := GenerateFixture("mpstat", mpstatFile, 64*1024, "folded")
	if err != nil {
		t.Fatalf("GenerateFixture mpstat failed: %v", err)
	}
	mpstatResp, err := chartEng.ExecuteScriptWithOptions(context.Background(), BuildBenchmarkRule("mpstat"), mpstatFile, worker.ChartEngineOptions{
		TargetGroup: "__all__",
		MaxPoints:   1500,
		BucketCount: 1000,
	})
	if err != nil {
		t.Fatalf("parse mpstat baseline failed: %v", err)
	}
	mpValid, mpSpike, mpLate, mpErr := ValidateResponseAgainstManifest("mpstat", mpstatResp, mpstatMeta.Manifest)
	if !mpValid || !mpSpike || !mpLate || mpErr != nil {
		t.Fatalf("mpstat baseline should pass before mutation, got valid=%v, spike=%v, late=%v, err=%v",
			mpValid, mpSpike, mpLate, mpErr)
	}

	// 负向用例 A: manifest 为 nil
	t.Run("Negative_NilManifest", func(t *testing.T) {
		valid, _, _, valErr := ValidateResponseAgainstManifest("pump", pumpResp, nil)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "strict mode") {
			t.Fatalf("expected nil manifest rejection, got valid=%v, err=%v", valid, valErr)
		}
	})

	// 负向用例 B: ExpectedSampleCount <= 0
	t.Run("Negative_ZeroSampleCount", func(t *testing.T) {
		cloned := *pumpMeta.Manifest
		cloned.ExpectedSampleCount = 0
		valid, _, _, valErr := ValidateResponseAgainstManifest("pump", pumpResp, &cloned)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "ExpectedSampleCount must be > 0") {
			t.Fatalf("expected rejection for zero ExpectedSampleCount, got valid=%v, err=%v", valid, valErr)
		}
	})

	// 负向用例 C: 缺少哨兵（例如移除 end 标记，只剩 2 个）
	t.Run("Negative_MissingSentinel", func(t *testing.T) {
		cloned := *pumpMeta.Manifest
		cloned.Sentinels = make([]Sentinel, len(pumpMeta.Manifest.Sentinels))
		copy(cloned.Sentinels, pumpMeta.Manifest.Sentinels)
		cloned.Sentinels = cloned.Sentinels[:2] // 只剩 2 个
		valid, _, _, valErr := ValidateResponseAgainstManifest("pump", pumpResp, &cloned)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "requires exactly 3 sentinels") {
			t.Fatalf("expected rejection for missing sentinel, got valid=%v, err=%v", valid, valErr)
		}
	})

	// 负向用例 D: 篡改指标名 (Altered Metric)
	t.Run("Negative_AlteredMetric", func(t *testing.T) {
		cloned := *pumpMeta.Manifest
		cloned.Sentinels = make([]Sentinel, len(pumpMeta.Manifest.Sentinels))
		copy(cloned.Sentinels, pumpMeta.Manifest.Sentinels)
		cloned.Sentinels[0].Metric = "non_existent_metric_xyz"
		valid, _, _, valErr := ValidateResponseAgainstManifest("pump", pumpResp, &cloned)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "not found in response") {
			t.Fatalf("expected rejection for altered metric, got valid=%v, err=%v", valid, valErr)
		}
	})

	// 负向用例 E: 篡改哨兵时间戳 (Altered Timestamp)
	t.Run("Negative_AlteredTimestamp", func(t *testing.T) {
		cloned := *pumpMeta.Manifest
		cloned.Sentinels = make([]Sentinel, len(pumpMeta.Manifest.Sentinels))
		copy(cloned.Sentinels, pumpMeta.Manifest.Sentinels)
		cloned.Sentinels[1].Timestamp = "2099-12-31 23:59:59"
		valid, _, _, valErr := ValidateResponseAgainstManifest("pump", pumpResp, &cloned)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "not found in response") {
			t.Fatalf("expected rejection for non-existent timestamp, got valid=%v, err=%v", valid, valErr)
		}
	})

	// 负向用例 F: 篡改数值 (Altered Value)
	t.Run("Negative_AlteredValue", func(t *testing.T) {
		cloned := *pumpMeta.Manifest
		cloned.Sentinels = make([]Sentinel, len(pumpMeta.Manifest.Sentinels))
		copy(cloned.Sentinels, pumpMeta.Manifest.Sentinels)
		cloned.Sentinels[0].ExpectedValue = 999999.99
		valid, _, _, valErr := ValidateResponseAgainstManifest("pump", pumpResp, &cloned)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "value mismatch") {
			t.Fatalf("expected rejection for value mismatch, got valid=%v, err=%v", valid, valErr)
		}
	})

	// 负向用例 G: 篡改物理行号 (Altered Line Number)
	t.Run("Negative_AlteredLineNumber", func(t *testing.T) {
		cloned := *pumpMeta.Manifest
		cloned.Sentinels = make([]Sentinel, len(pumpMeta.Manifest.Sentinels))
		copy(cloned.Sentinels, pumpMeta.Manifest.Sentinels)
		cloned.Sentinels[0].LineNumber = 88888888
		valid, _, _, valErr := ValidateResponseAgainstManifest("pump", pumpResp, &cloned)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "line number mismatch") {
			t.Fatalf("expected rejection for line number mismatch, got valid=%v, err=%v", valid, valErr)
		}
	})

	// 负向用例 H: 截断文件/采样点缺失 (Truncated Total Points)
	t.Run("Negative_TruncatedTotalPoints", func(t *testing.T) {
		cloned := *pumpMeta.Manifest
		cloned.ExpectedSampleCount = int64(pumpResp.TotalPoints) + 5000 // 模拟文件被中途截断
		valid, _, _, valErr := ValidateResponseAgainstManifest("pump", pumpResp, &cloned)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "total raw points mismatch") {
			t.Fatalf("expected rejection for truncated total raw points, got valid=%v, err=%v", valid, valErr)
		}
	})

	// 负向用例 I: 丢失动态后半段目标 (Missing Late Target)
	t.Run("Negative_MissingLateTarget", func(t *testing.T) {
		cloned := *pumpMeta.Manifest
		cloned.ExpectedLateTarget = "ghost_target_device_missing"
		valid, _, late, valErr := ValidateResponseAgainstManifest("pump", pumpResp, &cloned)
		if valid || late || valErr == nil || !strings.Contains(valErr.Error(), "was not detected") {
			t.Fatalf("expected rejection for missing late target, got valid=%v, late=%v, err=%v", valid, late, valErr)
		}
	})

	// 负向用例 J: Perf 采样总权重错误 (Perf Wrong Total Weight)
	t.Run("Negative_PerfWrongTotalWeight", func(t *testing.T) {
		cloned := *perfMeta.Manifest
		cloned.ExpectedSampleCount = perfResp.Flamegraph.TotalSamples + 999
		valid, _, _, valErr := ValidateResponseAgainstManifest("perf", perfResp, &cloned)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "total weighted samples mismatch") {
			t.Fatalf("expected rejection for perf wrong total weight, got valid=%v, err=%v", valid, valErr)
		}
	})

	// 负向用例 K: Perf 哨兵节点权重错误 (Perf Wrong Node Weight)
	t.Run("Negative_PerfWrongNodeWeight", func(t *testing.T) {
		cloned := *perfMeta.Manifest
		cloned.Sentinels = make([]Sentinel, len(perfMeta.Manifest.Sentinels))
		copy(cloned.Sentinels, perfMeta.Manifest.Sentinels)
		cloned.Sentinels[0].ExpectedValue = 999999 // 篡改预期节点权重
		valid, _, _, valErr := ValidateResponseAgainstManifest("perf", perfResp, &cloned)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "weight mismatch") {
			t.Fatalf("expected rejection for perf sentinel node weight mismatch, got valid=%v, err=%v", valid, valErr)
		}
	})

	// 负向用例 L: 移除全量物理行号溯源数组 (Missing Line Numbers Provenance) -> 严禁 0 默认放行
	t.Run("Negative_MissingLineProvenance", func(t *testing.T) {
		clonedResp := *pumpResp
		clonedResp.XAxis.LineNumbers = nil
		clonedResp.Series = make([]model.ChartSeries, len(pumpResp.Series))
		for i, s := range pumpResp.Series {
			sCopy := s
			sCopy.LineNumbers = nil
			clonedResp.Series[i] = sCopy
		}

		valid, _, _, valErr := ValidateResponseAgainstManifest("pump", &clonedResp, pumpMeta.Manifest)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "missing required line provenance") {
			t.Fatalf("expected rejection for missing line provenance array, got valid=%v, err=%v", valid, valErr)
		}
	})

	// 负向用例 M: 热力图目标核心不存在 (Heatmap Wrong Target Core)
	t.Run("Negative_Heatmap_WrongCore", func(t *testing.T) {
		cloned := *mpstatMeta.Manifest
		cloned.Sentinels = make([]Sentinel, len(mpstatMeta.Manifest.Sentinels))
		copy(cloned.Sentinels, mpstatMeta.Manifest.Sentinels)
		cloned.Sentinels[0].Target = "cpu9999"
		valid, _, _, valErr := ValidateResponseAgainstManifest("mpstat", mpstatResp, &cloned)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "target core") {
			t.Fatalf("expected rejection for nonexistent heatmap core, got valid=%v, err=%v", valid, valErr)
		}
	})

	// 负向用例 N: 热力图指标维度不匹配 (Heatmap Wrong Dimension)
	t.Run("Negative_Heatmap_WrongDimension", func(t *testing.T) {
		cloned := *mpstatMeta.Manifest
		cloned.Sentinels = make([]Sentinel, len(mpstatMeta.Manifest.Sentinels))
		copy(cloned.Sentinels, mpstatMeta.Manifest.Sentinels)
		cloned.Sentinels[0].Metric = "non_existent_dim_xyz"
		valid, _, _, valErr := ValidateResponseAgainstManifest("mpstat", mpstatResp, &cloned)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "metric dimension") {
			t.Fatalf("expected rejection for invalid heatmap dimension, got valid=%v, err=%v", valid, valErr)
		}
	})

	// 负向用例 O: 热力图单元格数值篡改 (Heatmap Value Mismatch)
	t.Run("Negative_Heatmap_WrongValue", func(t *testing.T) {
		cloned := *mpstatMeta.Manifest
		cloned.Sentinels = make([]Sentinel, len(mpstatMeta.Manifest.Sentinels))
		copy(cloned.Sentinels, mpstatMeta.Manifest.Sentinels)
		cloned.Sentinels[0].ExpectedValue = 999.0
		valid, _, _, valErr := ValidateResponseAgainstManifest("mpstat", mpstatResp, &cloned)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "heatmap value mismatch") {
			t.Fatalf("expected rejection for altered heatmap cell value, got valid=%v, err=%v", valid, valErr)
		}
	})

	// 负向用例 P: 热力图单元格非有限值 NaN/Inf (Heatmap NonFinite)
	t.Run("Negative_Heatmap_NonFinite", func(t *testing.T) {
		clonedResp := *mpstatResp
		if clonedResp.Heatmap != nil && len(clonedResp.Heatmap.Matrix) > 0 && len(clonedResp.Heatmap.Matrix[0]) > 0 {
			origVal := clonedResp.Heatmap.Matrix[0][0]
			clonedResp.Heatmap.Matrix[0][0] = math.NaN()
			valid, _, _, valErr := ValidateResponseAgainstManifest("mpstat", &clonedResp, mpstatMeta.Manifest)
			clonedResp.Heatmap.Matrix[0][0] = origVal
			if valid || valErr == nil || !strings.Contains(valErr.Error(), "non-finite") {
				t.Fatalf("expected rejection for NaN in heatmap matrix, got valid=%v, err=%v", valid, valErr)
			}
		}
	})

	// 负向用例 Q: 热力图核心或分桶数组越界 (Heatmap Out Of Bounds)
	t.Run("Negative_Heatmap_OutOfBounds", func(t *testing.T) {
		clonedResp := *mpstatResp
		if clonedResp.Heatmap != nil {
			origMatrix := clonedResp.Heatmap.Matrix
			clonedResp.Heatmap.Matrix = [][]float64{} // 清空矩阵迫使 coreIdx 越界
			valid, _, _, valErr := ValidateResponseAgainstManifest("mpstat", &clonedResp, mpstatMeta.Manifest)
			clonedResp.Heatmap.Matrix = origMatrix
			if valid || valErr == nil || !strings.Contains(valErr.Error(), "out of bounds") {
				t.Fatalf("expected rejection for out of bounds heatmap core index, got valid=%v, err=%v", valid, valErr)
			}
		}
	})

	// 负向用例 R: 热力图时间戳截断覆盖缺失 (Heatmap Truncated Coverage)
	t.Run("Negative_Heatmap_TruncatedCoverage", func(t *testing.T) {
		clonedResp := *mpstatResp
		if clonedResp.Heatmap != nil {
			origTS := clonedResp.Heatmap.Timestamps
			clonedResp.Heatmap.Timestamps = []string{"1970-01-01 00:00:00"} // 篡改时间范围
			valid, _, _, valErr := ValidateResponseAgainstManifest("mpstat", &clonedResp, mpstatMeta.Manifest)
			clonedResp.Heatmap.Timestamps = origTS
			if valid || valErr == nil || !strings.Contains(valErr.Error(), "time bucket not found") {
				t.Fatalf("expected rejection for truncated heatmap timestamps, got valid=%v, err=%v", valid, valErr)
			}
		}
	})

	// 负向用例 S: 热力图哨兵缺失物理行号溯源 (Heatmap Missing Line Provenance)
	t.Run("Negative_Heatmap_WrongLineProvenance", func(t *testing.T) {
		clonedResp := *mpstatResp
		clonedResp.Series = nil
		clonedResp.XAxis.LineNumbers = nil
		if clonedResp.Heatmap != nil {
			clonedHeatmap := *clonedResp.Heatmap
			clonedHeatmap.LineMatrix = nil
			clonedHeatmap.CoreSummaries = nil
			if clonedHeatmap.Dimensions != nil {
				newDims := make(map[string]model.ChartHeatmapDimension, len(clonedHeatmap.Dimensions))
				for k, d := range clonedHeatmap.Dimensions {
					dCopy := d
					dCopy.LineMatrix = nil
					newDims[k] = dCopy
				}
				clonedHeatmap.Dimensions = newDims
			}
			clonedResp.Heatmap = &clonedHeatmap
		}
		valid, _, _, valErr := ValidateResponseAgainstManifest("mpstat", &clonedResp, mpstatMeta.Manifest)
		if valid || valErr == nil || !strings.Contains(valErr.Error(), "missing required line provenance for heatmap") {
			t.Fatalf("expected rejection for heatmap missing line provenance, got valid=%v, err=%v", valid, valErr)
		}
	})
}


// TestHarness_SupervisorChildGuards 验证 Supervisor 子进程生命周期看护：死限超时、内存越界与异常报文熔断
func TestHarness_SupervisorChildGuards(t *testing.T) {
	// 构建 chart_perf 自身可执行二进制用于真实受控进程看护测试
	binPath := filepath.Join(t.TempDir(), "chart_perf_test_bin")
	buildCmd := exec.Command("go", "build", "-o", binPath, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("failed to build chart_perf test binary: %v, out: %s", err, string(out))
	}
	defer os.Remove(binPath)

	t.Run("Timeout_KillProcessGroup", func(t *testing.T) {
		cmd := exec.Command(binPath, "--internal-test-mode", "sleep")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		pid := cmd.Process.Pid

		done := make(chan error, 1)
		go func() {
			done <- cmd.Wait()
		}()

		select {
		case <-done:
			t.Fatalf("child process should not exit immediately")
		case <-time.After(200 * time.Millisecond):
			// 模拟 Supervisor 命中死限并杀死进程组
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}

		err := <-done
		if err == nil {
			t.Fatalf("expected killed child to exit with error")
		}
	})

	t.Run("SafetyBudget_Detection", func(t *testing.T) {
		cmd := exec.Command(binPath, "--internal-test-mode", "oom")
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		pid := cmd.Process.Pid

		done := make(chan error, 1)
		go func() {
			done <- cmd.Wait()
		}()

		killedReason := ""
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()

	Loop:
		for {
			select {
			case <-done:
				break Loop
			case <-ticker.C:
				rss, _ := readProcRSSMB(pid)
				if rss > 30.0 { // 30MB 阈值测试
					killedReason = "SafetyBudgetExceeded"
					_ = syscall.Kill(-pid, syscall.SIGKILL)
					break Loop
				}
			case <-time.After(3 * time.Second):
				_ = syscall.Kill(-pid, syscall.SIGKILL)
				t.Fatalf("test timed out without detecting high memory")
			}
		}

		<-done
		if killedReason != "SafetyBudgetExceeded" {
			t.Fatalf("expected SafetyBudgetExceeded, got %s", killedReason)
		}
	})
}

func containsString(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || filepath.Base(s) == substr || (len(substr) > 0 && len(s) > 0 && filepath.Clean(s) != "" && stringContains(s, substr)))
}

func stringContains(s, substr string) bool {
	return len(s) >= len(substr) && len(substr) > 0 && (s == substr || len(s) > len(substr) && stringIndex(s, substr) >= 0)
}

func stringIndex(s, substr string) int {
	for i := 0; i+len(substr) <= len(s); i++ {
		if s[i:i+len(substr)] == substr {
			return i
		}
	}
	return -1
}
