package worker

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

// =========================================================================
// 0. SHARED PARITY ASSERTION HELPER
// =========================================================================

func assertChartParity(t *testing.T, engID string, single, multi *model.ChartDataResponse) {
	t.Helper()
	if single == nil || multi == nil {
		t.Fatalf("%s: response is nil (single=%v, multi=%v)", engID, single, multi)
	}

	// 1. 验证 XAxis 时间轴与行号强一致
	if len(multi.XAxis.Data) != len(single.XAxis.Data) {
		t.Fatalf("%s: XAxis length mismatch: single=%d, multi=%d", engID, len(single.XAxis.Data), len(multi.XAxis.Data))
	}
	for i := range single.XAxis.Data {
		if multi.XAxis.Data[i] != single.XAxis.Data[i] {
			t.Errorf("%s: XAxis.Data[%d] mismatch: single=%q, multi=%q", engID, i, single.XAxis.Data[i], multi.XAxis.Data[i])
		}
	}
	if len(single.XAxis.LineNumbers) > 0 {
		if len(multi.XAxis.LineNumbers) != len(single.XAxis.LineNumbers) {
			t.Errorf("%s: XAxis.LineNumbers length mismatch: single=%d, multi=%d", engID, len(single.XAxis.LineNumbers), len(multi.XAxis.LineNumbers))
		} else {
			for i := range single.XAxis.LineNumbers {
				if multi.XAxis.LineNumbers[i] != single.XAxis.LineNumbers[i] {
					t.Errorf("%s: XAxis.LineNumbers[%d] mismatch: single=%d, multi=%d", engID, i, single.XAxis.LineNumbers[i], multi.XAxis.LineNumbers[i])
				}
			}
		}
	}

	// 2. 验证所有 Series (按 Target::Metric 组合键检索) 数据点与行号强一致
	singleSeriesMap := make(map[string]model.ChartSeries)
	for _, s := range single.Series {
		key := s.Target + "::" + s.Metric
		singleSeriesMap[key] = s
	}
	multiSeriesMap := make(map[string]model.ChartSeries)
	for _, s := range multi.Series {
		key := s.Target + "::" + s.Metric
		multiSeriesMap[key] = s
	}

	if len(multiSeriesMap) != len(singleSeriesMap) {
		t.Errorf("%s: series count mismatch: single=%d, multi=%d", engID, len(singleSeriesMap), len(multiSeriesMap))
	}

	for key, sSeries := range singleSeriesMap {
		mSeries, ok := multiSeriesMap[key]
		if !ok {
			t.Errorf("%s: series %q found in single-worker but missing in multi-worker", engID, key)
			continue
		}
		if len(mSeries.Data) != len(sSeries.Data) {
			t.Errorf("%s: series %q data length mismatch: single=%d, multi=%d", engID, key, len(sSeries.Data), len(mSeries.Data))
			continue
		}
		for i := range sSeries.Data {
			if math.Abs(mSeries.Data[i]-sSeries.Data[i]) > 1e-4 {
				t.Errorf("%s: series %q data[%d] mismatch: single=%v, multi=%v", engID, key, i, sSeries.Data[i], mSeries.Data[i])
			}
		}
		if len(sSeries.LineNumbers) > 0 {
			if len(mSeries.LineNumbers) != len(sSeries.LineNumbers) {
				t.Errorf("%s: series %q LineNumbers len mismatch: single=%d, multi=%d", engID, key, len(sSeries.LineNumbers), len(mSeries.LineNumbers))
			} else {
				for i := range sSeries.LineNumbers {
					if mSeries.LineNumbers[i] != sSeries.LineNumbers[i] {
						t.Errorf("%s: series %q LineNumbers[%d] mismatch: single=%d, multi=%d", engID, key, i, sSeries.LineNumbers[i], mSeries.LineNumbers[i])
					}
				}
			}
		}
	}
}

// =========================================================================
// 1. MEMINFO REGRESSION TESTS
// =========================================================================

func TestBatch2_Meminfo_ExhaustedMemoryAndRollover(t *testing.T) {
	// MemAvailable == 0 真实内存耗尽，推导 100% 使用率与已用容量
	logContent := `timestamp MemTotal MemFree MemAvailable Buffers Cached
2026-09-17 23:59:58 16384000 10000 0 0 0
2026-09-17 23:59:59 16384000 10000 0 0 0
00:00:00 16384000 8000000 8000000 500000 1000000
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "meminfo_exhausted.log")
	if err := os.WriteFile(logPath, []byte(logContent), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:meminfo")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 3 {
		t.Fatalf("expected 3 timestamps, got %d", len(resp.XAxis.Data))
	}
	// 验证跨午夜 Rollover：23:59:59 -> 00:00:00 翻转为 2026-09-18 00:00:00
	if resp.XAxis.Data[2] != "2026-09-18 00:00:00" {
		t.Errorf("midnight rollover expected '2026-09-18 00:00:00', got '%s'", resp.XAxis.Data[2])
	}

	// 强制要求核心推导指标必须全部存在
	requiredMetrics := map[string]bool{
		"mem_total_mb": false,
		"mem_avail_mb": false,
		"mem_used_mb":  false,
		"mem_free_mb":  false,
		"mem_util_pct": false,
	}

	for _, s := range resp.Series {
		if _, ok := requiredMetrics[s.Metric]; ok {
			requiredMetrics[s.Metric] = true
		}
		if s.Metric == "mem_avail_mb" {
			if s.Data[0] != 0.0 || s.Data[1] != 0.0 {
				t.Errorf("mem_avail_mb expected 0.0 when exhausted, got %v, %v", s.Data[0], s.Data[1])
			}
		}
		if s.Metric == "mem_util_pct" {
			if s.Data[0] != 100.0 || s.Data[1] != 100.0 {
				t.Errorf("mem_util_pct expected 100.0 when exhausted, got %v, %v", s.Data[0], s.Data[1])
			}
		}
	}
	for m, found := range requiredMetrics {
		if !found {
			t.Errorf("expected required derived series %s was missing in response", m)
		}
	}

	// 验证紧凑时间戳 -> time-only 跨午夜 Rollover
	currDate := "2026-09-17"
	lastHour := -1
	is12 := false
	tsCompact := parseMeminfoTimestampExtended("20260917235959", currDate, &currDate, &lastHour, &is12)
	if tsCompact != "2026-09-17 23:59:59" || currDate != "2026-09-17" || lastHour != 23 {
		t.Errorf("compact timestamp state update failed: ts=%s, date=%s, hour=%d", tsCompact, currDate, lastHour)
	}
	tsMidnight := parseMeminfoTimestampExtended("00:00:00", currDate, &currDate, &lastHour, &is12)
	if tsMidnight != "2026-09-18 00:00:00" || currDate != "2026-09-18" || lastHour != 0 {
		t.Errorf("compact to time-only rollover failed: ts=%s, date=%s, hour=%d", tsMidnight, currDate, lastHour)
	}

	// 验证 Epoch 时间戳 -> time-only Rollover
	currDate = ""
	lastHour = -1
	is12 = false
	epochSec := time.Date(2026, 9, 17, 23, 59, 58, 0, time.UTC).Unix()
	tsEpoch := parseMeminfoTimestampExtended(fmt.Sprintf("%d", epochSec), "", &currDate, &lastHour, &is12)
	locTime := time.Unix(epochSec, 0)
	if tsEpoch != locTime.Format("2006-01-02 15:04:05") || currDate != locTime.Format("2006-01-02") || lastHour != locTime.Hour() {
		t.Errorf("epoch timestamp state update failed: ts=%s, date=%s, hour=%d", tsEpoch, currDate, lastHour)
	}

	// 验证非法日历日期的 12小时制 AM/PM 不会误污染 is12Hour 状态
	badDateIs12 := false
	tsBadDate := parseMeminfoTimestampExtended("2026-02-30 09:00:00 AM", "2026-02-28", nil, nil, &badDateIs12)
	if tsBadDate != "" {
		t.Errorf("expected empty string on invalid date 2026-02-30, got %s", tsBadDate)
	}
	if badDateIs12 {
		t.Errorf("is12Hour state was incorrectly mutated to true on invalid date")
	}
}

func TestBatch2_Meminfo_SmallChunksParity(t *testing.T) {
	// 构建大段 meminfo 表格样本日志，包含：
	// 1. 中途表头重排 (列顺序变更)
	// 2. CRLF 换行符与末尾无换行符
	// 3. >1MB 的大段非数据干扰注释行
	var sb strings.Builder
	sb.WriteString("timestamp MemTotal MemFree MemAvailable Buffers Cached\r\n")
	for m := 0; m < 20; m++ {
		sb.WriteString(fmt.Sprintf("2026-09-17 12:%02d:00 16384000 %d %d 500000 1000000\r\n", m, 1000000+m*10000, 2000000+m*10000))
	}

	// 插入 >1MB 的巨大注释噪声
	sb.WriteString("# " + strings.Repeat("M", 1024*1024+500) + "\r\n")

	// 中途重排表头：MemAvailable 与 MemFree 调换顺序
	sb.WriteString("timestamp MemTotal MemAvailable MemFree Buffers Cached\r\n")
	for m := 20; m < 40; m++ {
		sb.WriteString(fmt.Sprintf("2026-09-17 12:%02d:00 16384000 %d %d 500000 1000000\r\n", m, 2000000+m*10000, 1000000+m*10000))
	}
	// 跨午夜点位且末尾无换行符
	sb.WriteString("2026-09-17 23:59:59 16384000 3000000 2000000 500000 1000000\r\n")
	sb.WriteString("00:00:00 16384000 3000000 2000000 500000 1000000")

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "meminfo_chunk_parity.log")
	if err := os.WriteFile(logPath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:meminfo")

	// 1. 单工基线解析
	ResetTestChunkSizeOverride()
	respSingle, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("single chunk ParseStream failed: %v", err)
	}

	// 2. 小分块解析；有足够 CPU 时要求至少三个分块，低核主机仍校验完整数据一致性。
	SetTestChunkSizeOverride(256)
	t.Cleanup(ResetTestChunkSizeOverride)

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("stat failed: %v", err)
	}
	plans, err := planMeminfoChunks(context.Background(), logPath, fi.Size(), getEffectiveChunkSize(16*1024*1024), 16, nil, "2026-09-17")
	if err != nil {
		t.Fatalf("planMeminfoChunks failed: %v", err)
	}
	if len(plans) < min(3, runtime.NumCPU()) {
		t.Fatalf("expected at least %d chunks on %d CPUs, got %d", min(3, runtime.NumCPU()), runtime.NumCPU(), len(plans))
	}

	respMulti, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("multi chunk ParseStream failed: %v", err)
	}

	// 3. 强一致性校验
	assertChartParity(t, "native:meminfo", respSingle, respMulti)

	// 4. 字面量确切值验证
	if len(respMulti.XAxis.Data) != 42 {
		t.Fatalf("expected 42 timestamps, got %d", len(respMulti.XAxis.Data))
	}
	if respMulti.XAxis.Data[41] != "2026-09-18 00:00:00" {
		t.Errorf("expected midnight rollover 2026-09-18 00:00:00, got %s", respMulti.XAxis.Data[41])
	}
}

// =========================================================================
// 2. BUDDYINFO REGRESSION TESTS
// =========================================================================

func TestBatch2_Buddyinfo_LateZoneAndOrdersAbove11(t *testing.T) {
	// 样本 1: 包含 13 阶页数 (Order 0..12)
	// Order 0..10 各 1 页 = 4096 * (2^11 - 1) = 8,384,512 字节
	// Order 11 为 5 页 = 5 * (4096 * 2048) = 41,943,040 字节
	// Order 12 为 10 页 = 10 * (4096 * 4096) = 167,772,160 字节
	// 合计总字节 = 218,099,712 字节 / (1024*1024) = 208.00 MB
	// High Order (Order 8..12):
	// Order 8 (1MB) + Order 9 (2MB) + Order 10 (4MB) + Order 11 (40MB) + Order 12 (160MB) = 207.00 MB
	content := `[ date: 2026-09-17 12:00:00 ]
Node 0, zone Normal 1 1 1 1 1 1 1 1 1 1 1 5 10
[ date: 2026-09-17 12:00:05 ]
Node 0, zone Normal 1 1 1 1 1 1 1 1 1 1 1 5 10
Node 1, zone Normal 1 1 1 1 1 1 1 1 1 1 1 0 0
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "buddy_late.log")
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:buddyinfo")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 points, got %d", len(resp.XAxis.Data))
	}

	// 验证 Order 11 与 12 全量精准计入 free_mb 与 high_order_mb
	var node0Free, node0High *model.ChartSeries
	var node1Free *model.ChartSeries
	for i := range resp.Series {
		s := &resp.Series[i]
		if s.Target == "Node 0 Normal" && s.Metric == "free_mb" {
			node0Free = s
		}
		if s.Target == "Node 0 Normal" && s.Metric == "high_order_mb" {
			node0High = s
		}
		if s.Target == "Node 1 Normal" && s.Metric == "free_mb" {
			node1Free = s
		}
	}

	if node0Free == nil || node0High == nil || node1Free == nil {
		t.Fatalf("required buddyinfo series not found")
	}

	if node0Free.Data[0] != 208.00 {
		t.Errorf("Node 0 Normal free_mb expected exact 208.00 MB for 13 orders, got %v", node0Free.Data[0])
	}
	if node0High.Data[0] != 207.00 {
		t.Errorf("Node 0 Normal high_order_mb expected exact 207.00 MB, got %v", node0High.Data[0])
	}

	// 晚出现的 Node 1 Normal 历史点位补齐为 0.0
	if node1Free.Data[0] != 0.0 {
		t.Errorf("Node 1 Normal at time 0 expected 0.0 padded, got %v", node1Free.Data[0])
	}
	if node1Free.Data[1] <= 0.0 {
		t.Errorf("Node 1 Normal at time 1 expected > 0.0, got %v", node1Free.Data[1])
	}

	// 验证非法行校验与拒绝
	// Case 1: 包含小数 Node ID 或小数页数
	_, _, ok1 := parseBuddyInfoLine([]string{"Node", "0.5,", "zone", "Normal", "1", "2"})
	if ok1 {
		t.Errorf("fractional Node ID should be rejected")
	}
	_, _, ok2 := parseBuddyInfoLine([]string{"Node", "0,", "zone", "Normal", "1.5", "2"})
	if ok2 {
		t.Errorf("fractional page count should be rejected")
	}
	// Case 2: 非法字母页数
	_, _, ok3 := parseBuddyInfoLine([]string{"Node", "0,", "zone", "Normal", "abc", "2"})
	if ok3 {
		t.Errorf("non-numeric page count should be rejected")
	}
	// Case 3: 算术溢出阶数 (超过 256 阶)
	fieldsOverflow := []string{"Node", "0,", "zone", "Normal"}
	for i := 0; i < 300; i++ {
		fieldsOverflow = append(fieldsOverflow, "1")
	}
	_, _, ok4 := parseBuddyInfoLine(fieldsOverflow)
	if ok4 {
		t.Errorf("orders > 256 should be rejected")
	}
}

func TestBatch2_Buddyinfo_SmallChunksParity(t *testing.T) {
	var sb strings.Builder
	for h := 0; h < 15; h++ {
		sb.WriteString(fmt.Sprintf("[ date: 2026-09-17 12:%02d:00 ]\r\n", h))
		sb.WriteString(fmt.Sprintf("Node 0, zone Normal %d 0 0 0 0 0 0 0 0 0 0\r\n", h+1))
	}
	// 插入 >1MB 噪声行
	sb.WriteString("# " + strings.Repeat("N", 1024*1024+200) + "\r\n")

	// 后半段上线 Node 1
	for h := 15; h < 30; h++ {
		sb.WriteString(fmt.Sprintf("[ date: 2026-09-17 12:%02d:00 ]\r\n", h))
		sb.WriteString(fmt.Sprintf("Node 0, zone Normal %d 0 0 0 0 0 0 0 0 0 0\r\n", h+1))
		sb.WriteString(fmt.Sprintf("Node 1, zone Normal %d 0 0 0 0 0 0 0 0 0 0\r\n", h))
	}

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "buddy_chunk_parity.log")
	if err := os.WriteFile(logPath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:buddyinfo")

	// 1. 单工基线
	ResetTestChunkSizeOverride()
	respSingle, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("single chunk ParseStream failed: %v", err)
	}

	// 2. 多工并发切片
	SetTestChunkSizeOverride(200)
	t.Cleanup(ResetTestChunkSizeOverride)

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("stat failed: %v", err)
	}
	plans, err := planBuddyInfoChunks(context.Background(), logPath, fi.Size(), getEffectiveChunkSize(16*1024*1024), 16, "2026-09-17")
	if err != nil {
		t.Fatalf("planBuddyInfoChunks failed: %v", err)
	}
	if len(plans) < min(3, runtime.NumCPU()) {
		t.Fatalf("expected at least %d chunks on %d CPUs, got %d", min(3, runtime.NumCPU()), runtime.NumCPU(), len(plans))
	}

	respMulti, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("multi chunk ParseStream failed: %v", err)
	}

	// 3. 强一致性校验
	assertChartParity(t, "native:buddyinfo", respSingle, respMulti)

	if len(respMulti.XAxis.Data) != 30 {
		t.Fatalf("expected 30 points, got %d", len(respMulti.XAxis.Data))
	}
}

// =========================================================================
// 3. IPCS REGRESSION TESTS
// =========================================================================

func TestBatch2_Ipcs_AccumulateSmallSegmentsAndSummaryDedup(t *testing.T) {
	// 同时包含 Summary 统计与 500 个 1024 字节共享内存段 (0.49 MB)
	// 验证：
	// 1. 杜绝小段四舍五入为 0，准确累加字节输出 0.49 MB
	// 2. 当 Summary 与 Segments 表格并存时，杜绝重复累加
	var sb strings.Builder
	sb.WriteString("[ 2026-09-17 12:00:00 ]\n")
	sb.WriteString("------ Shared Memory Summary --------\n")
	sb.WriteString("segments allocated 500\n")
	sb.WriteString("pages allocated 125\n")
	sb.WriteString("------ Shared Memory Segments --------\n")
	sb.WriteString("key        shmid      owner      perms      bytes      nattch     status\n")
	for i := 0; i < 500; i++ {
		sb.WriteString(fmt.Sprintf("0x00000000 %d       user1      600        1024       2\n", i+1))
	}
	sb.WriteString("[ 2026-09-17 12:00:05 ]\n")
	sb.WriteString("------ Shared Memory Summary --------\n")
	sb.WriteString("segments allocated 500\n")
	sb.WriteString("pages allocated 125\n")
	sb.WriteString("------ Shared Memory Segments --------\n")
	sb.WriteString("key        shmid      owner      perms      bytes      nattch     status\n")
	for i := 0; i < 500; i++ {
		sb.WriteString(fmt.Sprintf("0x00000000 %d       user1      600        1024       2\n", i+1))
	}

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "ipcs_small_segs.log")
	if err := os.WriteFile(logPath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:ipcs")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 points, got %d", len(resp.XAxis.Data))
	}

	var totalShmSeries *model.ChartSeries
	for i := range resp.Series {
		if (resp.Series[i].Target == "system" || resp.Series[i].Target == "total") &&
			(resp.Series[i].Metric == "shm_total_mb" || resp.Series[i].Metric == "shm_mb") {
			totalShmSeries = &resp.Series[i]
			break
		}
	}
	if totalShmSeries == nil {
		t.Fatalf("total shm series not found")
	}
	if totalShmSeries.Data[0] == 0.0 {
		t.Errorf("500 small 1KB segments was incorrectly truncated to 0 MB")
	}
	if totalShmSeries.Data[0] < 0.45 || totalShmSeries.Data[0] > 0.55 {
		t.Errorf("expected ~0.49 MB without double counting, got %v", totalShmSeries.Data[0])
	}
}

func TestBatch2_Ipcs_SmallChunksParity(t *testing.T) {
	// 构建多快照 IPCS 日志，包含后续出现的 owner、CRLF 与 >1MB 噪声行
	var sb strings.Builder
	for h := 0; h < 12; h++ {
		sb.WriteString(fmt.Sprintf("[ 2026-09-17 %02d:00:00 ]\r\n", h))
		sb.WriteString("------ Shared Memory Segments --------\r\n")
		sb.WriteString("key        shmid      owner      perms      bytes      nattch     status\r\n")
		sb.WriteString(fmt.Sprintf("0x00000000 100        user1      600        %d    1\r\n", (h+1)*1048576))
	}

	sb.WriteString("# " + strings.Repeat("I", 1024*1024+300) + "\r\n")

	for h := 12; h < 24; h++ {
		sb.WriteString(fmt.Sprintf("[ 2026-09-17 %02d:00:00 ]\r\n", h))
		sb.WriteString("------ Shared Memory Segments --------\r\n")
		sb.WriteString("key        shmid      owner      perms      bytes      nattch     status\r\n")
		sb.WriteString(fmt.Sprintf("0x00000000 100        user1      600        %d    1\r\n", (h+1)*1048576))
		sb.WriteString(fmt.Sprintf("0x00000001 200        user2      600        %d    2\r\n", h*1048576))
	}

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "ipcs_chunk_parity.log")
	if err := os.WriteFile(logPath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:ipcs")

	// 1. 单工基线
	ResetTestChunkSizeOverride()
	respSingle, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("single chunk ParseStream failed: %v", err)
	}

	// 2. 多工并发切片
	SetTestChunkSizeOverride(200)
	t.Cleanup(ResetTestChunkSizeOverride)

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("stat failed: %v", err)
	}
	plans, err := planIpcsChunks(context.Background(), logPath, fi.Size(), getEffectiveChunkSize(16*1024*1024), 8, "2026-09-17")
	if err != nil {
		t.Fatalf("planIpcsChunks failed: %v", err)
	}
	if len(plans) < min(3, runtime.NumCPU()) {
		t.Fatalf("expected at least %d chunks on %d CPUs, got %d", min(3, runtime.NumCPU()), runtime.NumCPU(), len(plans))
	}

	respMulti, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("multi chunk ParseStream failed: %v", err)
	}

	// 3. 强一致性校验
	assertChartParity(t, "native:ipcs", respSingle, respMulti)

	if len(respMulti.XAxis.Data) != 24 {
		t.Fatalf("expected 24 timestamps, got %d", len(respMulti.XAxis.Data))
	}
}

// =========================================================================
// 4. INTERRUPTS REGRESSION TESTS
// =========================================================================

func TestBatch2_Interrupts_SmallChunksParity(t *testing.T) {
	var sb strings.Builder
	for h := 0; h < 12; h++ {
		sb.WriteString(fmt.Sprintf("[ date: 2026-09-17 12:%02d:00 ]\r\n", h))
		sb.WriteString("           CPU0       CPU1\r\n")
		sb.WriteString(fmt.Sprintf("  158:     %d       %d  IR-PCI-MSIX nvme0q1\r\n", h*100, h*200))
		sb.WriteString(fmt.Sprintf("  LOC:     %d       %d  Local timer interrupts\r\n", h*1000, h*1000))
	}

	// 插入 >1MB 噪声行
	sb.WriteString("# " + strings.Repeat("K", 1024*1024+100) + "\r\n")

	for h := 12; h < 24; h++ {
		sb.WriteString(fmt.Sprintf("[ date: 2026-09-17 12:%02d:00 ]\r\n", h))
		sb.WriteString("           CPU0       CPU1\r\n")
		sb.WriteString(fmt.Sprintf("  158:     %d       %d  IR-PCI-MSIX nvme0q1\r\n", h*100, h*200))
		sb.WriteString(fmt.Sprintf("  LOC:     %d       %d  Local timer interrupts\r\n", h*1000, h*1000))
	}

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "irq_chunk_parity.log")
	if err := os.WriteFile(logPath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:interrupts")

	// 1. 单工基线
	ResetTestChunkSizeOverride()
	respSingle, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("single chunk ParseStream failed: %v", err)
	}

	// 2. 多工并发切片
	SetTestChunkSizeOverride(250)
	t.Cleanup(ResetTestChunkSizeOverride)

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("stat failed: %v", err)
	}
	plans, err := planInterruptsChunks(context.Background(), logPath, fi.Size(), getEffectiveChunkSize(16*1024*1024), 4, "2026-09-17")
	if err != nil {
		t.Fatalf("planInterruptsChunks failed: %v", err)
	}
	if len(plans) < min(3, runtime.NumCPU()) {
		t.Fatalf("expected at least %d chunks on %d CPUs, got %d", min(3, runtime.NumCPU()), runtime.NumCPU(), len(plans))
	}

	respMulti, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 3. 强一致性校验
	assertChartParity(t, "native:interrupts", respSingle, respMulti)

	// 24 个快照，产生 23 个速率点
	if len(respMulti.XAxis.Data) != 23 {
		t.Fatalf("expected 23 rate points, got %d", len(respMulti.XAxis.Data))
	}
}

func TestBatch2_Interrupts_HotplugAndBackwardTimestamps(t *testing.T) {
	// 场景 1: CPU0 -> CPU0/CPU2 热插拔
	// 样本 1 (12:00:00): 仅 CPU0，计数值 100
	// 样本 2 (12:00:01): CPU0 (200), CPU2 上线 (5,000,000)
	// 预期：CPU0 delta=100 (rate=100/s), CPU2 首次上线 delta=0 (rate=0/s), Grand Total rate=100/s (杜绝 500 万虚假尖峰)
	// 样本 3 (12:00:02): CPU0 (300), CPU2 (5,001,000)
	// 预期：CPU0 rate=100/s, CPU2 rate=1000/s, Grand Total rate=1100/s
	contentHotplug := `[ date: 2026-09-17 12:00:00 ]
           CPU0
  158:     100  IR-PCI-MSIX nvme0q1
[ date: 2026-09-17 12:00:01 ]
           CPU0       CPU2
  158:     200    5000000  IR-PCI-MSIX nvme0q1
[ date: 2026-09-17 12:00:02 ]
           CPU0       CPU2
  158:     300    5001000  IR-PCI-MSIX nvme0q1
`
	tmpDir := t.TempDir()
	p1 := filepath.Join(tmpDir, "irq_hotplug.log")
	if err := os.WriteFile(p1, []byte(contentHotplug), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:interrupts")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: p1,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 rate points, got %d", len(resp.XAxis.Data))
	}

	var totalSeries, cpu0Series, cpu2Series, irq158Series *model.ChartSeries
	for i := range resp.Series {
		s := &resp.Series[i]
		if s.Target == "total" && s.Metric == "irq_total_rate" {
			totalSeries = s
		}
		if s.Target == "cpu0" && s.Metric == "irq_cpu0" {
			cpu0Series = s
		}
		if s.Target == "cpu2" && s.Metric == "irq_cpu2" {
			cpu2Series = s
		}
		if s.Tags["irq"] == "158" {
			irq158Series = s
		}
	}

	if totalSeries == nil || cpu0Series == nil || cpu2Series == nil || irq158Series == nil {
		t.Fatalf("required series missing in hotplug response")
	}

	// 点位 0 (12:00:01):
	if cpu0Series.Data[0] != 100.0 {
		t.Errorf("cpu0 rate at t0 expected 100, got %v", cpu0Series.Data[0])
	}
	if cpu2Series.Data[0] != 0.0 {
		t.Errorf("cpu2 rate at hotplug t0 expected 0.0 (no spike), got %v", cpu2Series.Data[0])
	}
	if totalSeries.Data[0] != 100.0 {
		t.Errorf("total rate at t0 expected 100, got %v", totalSeries.Data[0])
	}
	if irq158Series.Data[0] != 100.0 {
		t.Errorf("irq 158 rate at t0 expected 100, got %v", irq158Series.Data[0])
	}

	// 点位 1 (12:00:02):
	if cpu0Series.Data[1] != 100.0 {
		t.Errorf("cpu0 rate at t1 expected 100, got %v", cpu0Series.Data[1])
	}
	if cpu2Series.Data[1] != 1000.0 {
		t.Errorf("cpu2 rate at t1 expected 1000, got %v", cpu2Series.Data[1])
	}
	if totalSeries.Data[1] != 1100.0 {
		t.Errorf("total rate at t1 expected 1100, got %v", totalSeries.Data[1])
	}
	if irq158Series.Data[1] != 1100.0 {
		t.Errorf("irq 158 rate at t1 expected 1100, got %v", irq158Series.Data[1])
	}

	// 场景 2: 时间戳乱序与倒退 [12:00:10, 12:00:05, 12:00:10 (重复), 12:00:11]
	// 验证：12:00:11 必须以前序最后合法递增点 12:00:10 为基准，间隔为 1s，绝不倒退或除以 6s
	contentBackward := `[ date: 2026-09-17 12:00:10 ]
           CPU0
  LOC:     1000  Local timer
[ date: 2026-09-17 12:00:05 ]
           CPU0
  LOC:     500   Local timer
[ date: 2026-09-17 12:00:10 ]
           CPU0
  LOC:     1000  Local timer
[ date: 2026-09-17 12:00:11 ]
           CPU0
  LOC:     1100  Local timer
`
	p2 := filepath.Join(tmpDir, "irq_backward.log")
	if err := os.WriteFile(p2, []byte(contentBackward), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	respBack, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: p2,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(respBack.XAxis.Data) != 1 {
		t.Fatalf("expected exactly 1 rate point for backward/duplicate sequence, got %d", len(respBack.XAxis.Data))
	}
	if respBack.XAxis.Data[0] != "2026-09-17 12:00:11" {
		t.Errorf("expected timestamp 12:00:11, got %s", respBack.XAxis.Data[0])
	}

	for _, s := range respBack.Series {
		if s.Target == "LOC" && s.Metric == "irq_rate_per_sec" {
			// (1100 - 1000) / 1s = 100.0
			if s.Data[0] != 100.0 {
				t.Errorf("LOC rate expected 100.0 against 12:00:10 baseline, got %v", s.Data[0])
			}
		}
	}

	// 场景 3: 严格拒绝重复 CPU ID 表头
	okDup, _ := parseInterruptsHeaderLine([]string{"CPU0", "CPU0"})
	if okDup {
		t.Errorf("duplicate CPU IDs in header should be rejected")
	}
}

// =========================================================================
// 5. PERF REGRESSION TESTS
// =========================================================================

func TestBatch2_Perf_LargeDepthAndScannerLimits(t *testing.T) {
	// 构建超长调用栈 (150 层深，单行长度超过 80KB，验证 Scanner 突破 64KB 限制)
	var frames []string
	for i := 0; i < 150; i++ {
		// 每个符号名携带 600 字节前缀，150 层深合计 > 90KB 单行
		frames = append(frames, fmt.Sprintf("namespace_%d_deep_stack_call_symbol_%s", i, strings.Repeat("x", 550)))
	}
	stackLine := strings.Join(frames, ";") + " 100\n"

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "perf_deep.folded")
	if err := os.WriteFile(logPath, []byte(stackLine), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:perf")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if resp.Flamegraph == nil {
		t.Fatalf("flamegraph is nil")
	}
	if resp.Flamegraph.MaxDepth != 150 {
		t.Errorf("expected MaxDepth 150, got %d", resp.Flamegraph.MaxDepth)
	}
	if resp.Flamegraph.TotalSamples != 100 {
		t.Errorf("expected TotalSamples 100, got %d", resp.Flamegraph.TotalSamples)
	}
}

// =========================================================================
// 6. PUMP REGRESSION TESTS
// =========================================================================

func TestBatch2_Pump_FullCycle(t *testing.T) {
	content := `2026-10-12 14:00:01.000000 OSD_read 0x101 100 100 0 1.25 15.0 0.5 125.0
2026-10-12 14:00:02.000000 OSD_read 0x101 120 120 0 2.50 20.0 0.8 300.0
2026-10-12 14:00:03.000000 OSD_read 0x101 130 130 0 3.50 25.0 1.0 455.0
`
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "pump_cycle.log")
	if err := os.WriteFile(logPath, []byte(content), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	parser := GetNativeParser("native:pump")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 3 {
		t.Fatalf("expected 3 timestamps, got %d", len(resp.XAxis.Data))
	}
}

func TestBatch2_Pump_StrictCalendar_InvalidFractions_And_Year2101(t *testing.T) {
	// 构建混合日志：
	// 1. 非法小数后缀: ".junk", ".", ".Z", ".12a"
	// 2. 非法公历日期: 2100-02-29 (世纪平年), 2026-04-31 (小月31日), 2023-02-29 (平年2月29日)
	// 3. 合法闰年: 2024-02-29 12:00:00.123456
	// 4. 合法普通日及微秒带Z: 2026-09-17 12:00:00.654321Z
	// 5. 合法年份 2101: 2101-05-20 12:00:00.000000
	var sb strings.Builder
	// 前置非法行 (探测和解析阶段都必须严格拒绝)
	sb.WriteString("2026-09-17 12:00:00.junk OSD_read_lat 0x101 100 100 0 1.0 1.0 1.0 1.0\n")
	sb.WriteString("2026-09-17 12:00:00. OSD_read_lat 0x101 100 100 0 1.0 1.0 1.0 1.0\n")
	sb.WriteString("2026-09-17 12:00:00.Z OSD_read_lat 0x101 100 100 0 1.0 1.0 1.0 1.0\n")
	sb.WriteString("2100-02-29 12:00:00.100 OSD_read_lat 0x101 100 100 0 1.0 1.0 1.0 1.0\n")
	sb.WriteString("2026-04-31 12:00:00.100 OSD_read_lat 0x101 100 100 0 1.0 1.0 1.0 1.0\n")

	// 第 1 个合法点位: 2024 闰年
	sb.WriteString("2024-02-29 12:00:00.123456 OSD_read_lat 0x101 100 100 0 1.0 1.0 1.0 1.0\n")
	// 第 2 个合法点位: 带 Z 后缀
	sb.WriteString("2026-09-17 12:00:00.654321Z OSD_read_lat 0x101 100 100 0 2.0 2.0 2.0 2.0\n")

	// 中间穿插非法行 (测试连续时间戳复用器中途不被污染)
	sb.WriteString("2026-09-17 12:00:00.bad OSD_read_lat 0x101 100 100 0 2.5 2.5 2.5 2.5\n")
	sb.WriteString("2023-02-29 12:00:00.000 OSD_read_lat 0x101 100 100 0 2.5 2.5 2.5 2.5\n")

	// 第 3 个合法点位: 2101 年
	sb.WriteString("2101-05-20 12:00:00.000000 OSD_read_lat 0x101 100 100 0 3.0 3.0 3.0 3.0\n")

	// 尾部穿插非法行
	sb.WriteString("2026-09-17 12:00:00.999junk OSD_read_lat 0x101 100 100 0 4.0 4.0 4.0 4.0\n")

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "pump_strict_calendar.log")
	if err := os.WriteFile(logPath, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("write failed: %v", err)
	}

	fi, err := os.Stat(logPath)
	if err != nil {
		t.Fatalf("stat failed: %v", err)
	}

	// 1. 验证 probePumpLogTimeRange 准确跳过首尾非法行
	startTS, endTS, startU, endU, err := probePumpLogTimeRange(context.Background(), logPath, fi.Size())
	if err != nil {
		t.Fatalf("probe failed: %v", err)
	}
	if startTS != "2024-02-29 12:00:00" || startU == 0 {
		t.Errorf("expected startTS '2024-02-29 12:00:00', got '%s'", startTS)
	}
	if endTS != "2101-05-20 12:00:00" || endU == 0 {
		t.Errorf("expected endTS '2101-05-20 12:00:00', got '%s'", endTS)
	}

	// 2. 验证 ParseStream 严格忽略所有非法行，仅输出 3 个合法点位
	parser := GetNativeParser("native:pump")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logPath,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 3 {
		t.Fatalf("expected 3 valid points, got %d: %v", len(resp.XAxis.Data), resp.XAxis.Data)
	}
	expectedTS := []string{
		"2024-02-29 12:00:00",
		"2026-09-17 12:00:00",
		"2101-05-20 12:00:00",
	}
	for i, exp := range expectedTS {
		if resp.XAxis.Data[i] != exp {
			t.Errorf("XAxis.Data[%d] = %q, expected %q", i, resp.XAxis.Data[i], exp)
		}
	}
}

// =========================================================================
// 7. COMMON CANCELLATION AND EMPTY FILE TESTS FOR ALL 6 ENGINES
// =========================================================================

func TestBatch2_AllSixEngines_PrecanceledAndEmptyFile(t *testing.T) {
	engines := []string{
		"native:meminfo",
		"native:buddyinfo",
		"native:ipcs",
		"native:interrupts",
		"native:perf",
		"native:pump",
	}

	tmpDir := t.TempDir()
	emptyPath := filepath.Join(tmpDir, "empty.log")
	if err := os.WriteFile(emptyPath, []byte{}, 0644); err != nil {
		t.Fatalf("write empty file failed: %v", err)
	}

	for _, engID := range engines {
		t.Run(engID, func(t *testing.T) {
			parser := GetNativeParser(engID)
			if parser == nil {
				t.Fatalf("parser %s not found", engID)
			}

			// Case A: 预取消 context 传入空文件，必须立即返回 context.Canceled
			ctxCanceled, cancel := context.WithCancel(context.Background())
			cancel()

			_, err := parser.ParseStream(ctxCanceled, NativeParseContext{
				TargetFilePath: emptyPath,
			})
			if err == nil {
				t.Errorf("%s on canceled context expected error, got nil", engID)
			} else if err != context.Canceled {
				// 有的 parser 包装了错误，但应包含 context canceled
				if !strings.Contains(err.Error(), "canceled") {
					t.Errorf("%s expected context canceled, got: %v", engID, err)
				}
			}

			// Case B: 正常 context 传入空文件，绝不 panic
			resp, errEmpty := parser.ParseStream(context.Background(), NativeParseContext{
				TargetFilePath: emptyPath,
			})
			if engID == "native:perf" {
				// perf 对空文件返回未解析到采样数据是合法的
				if errEmpty == nil {
					t.Errorf("perf expected error on empty file")
				}
			} else {
				if errEmpty != nil {
					t.Errorf("%s unexpected error on empty file: %v", engID, errEmpty)
				}
				if resp == nil {
					t.Errorf("%s expected non-nil response for empty file", engID)
				}
			}
		})
	}
}
