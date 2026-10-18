package worker

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

// Test 1: Parser Common date/time extraction bugs
func TestRegression_FastExtractTimestampBytes_MidnightExplicitDate(t *testing.T) {
	currDate := "2026-09-16"
	lastHour := 23
	var is12Hour bool

	// Line 1: explicit timestamp 2026-09-16 23:59:00
	ts1, ok1 := FastExtractTimestampBytes([]byte("2026-09-16 23:59:00"), &currDate, &lastHour, &is12Hour)
	if !ok1 || ts1 != "2026-09-16 23:59:00" {
		t.Fatalf("expected ts1 '2026-09-16 23:59:00', got '%s', ok=%v", ts1, ok1)
	}

	// Line 2: explicit timestamp 2026-09-17 00:00:00
	// BUG in existing code: it sets currDate to 2026-09-17, then sees 23 -> 00 wrap, and adds a day, becoming 2026-09-18!
	ts2, ok2 := FastExtractTimestampBytes([]byte("2026-09-17 00:00:00"), &currDate, &lastHour, &is12Hour)
	if !ok2 {
		t.Fatalf("expected ts2 ok=true")
	}
	if ts2 != "2026-09-17 00:00:00" {
		t.Errorf("BUG 1 exposed: explicit date 2026-09-17 00:00:00 became '%s' (expected '2026-09-17 00:00:00')", ts2)
	}
}

func TestRegression_ParseHeaderOrCommentTimestamp_MidnightExplicitDate(t *testing.T) {
	currDate := "2026-09-16"
	lastHour := 23
	var is12Hour bool

	// Explicit 2026-09-17 00:00:00
	ts, ok := ParseHeaderOrCommentTimestamp("=== 2026-09-17 00:00:00 ===", &currDate, &lastHour, &is12Hour)
	if !ok {
		t.Fatalf("expected ok=true")
	}
	if ts != "2026-09-17 00:00:00" {
		t.Errorf("BUG 1 exposed in ParseHeaderOrCommentTimestamp: expected '2026-09-17 00:00:00', got '%s'", ts)
	}
}

func TestRegression_FastExtractTimestampBytes_ImplicitMidnightRollover(t *testing.T) {
	currDate := "2026-09-16"
	lastHour := 23
	var is12Hour bool

	// Implicit timestamp without date: 23:59:00 -> 00:00:00 MUST roll over to 2026-09-17
	ts1, ok1 := FastExtractTimestampBytes([]byte("23:59:00"), &currDate, &lastHour, &is12Hour)
	if !ok1 || ts1 != "2026-09-16 23:59:00" {
		t.Fatalf("expected ts1 '2026-09-16 23:59:00', got '%s'", ts1)
	}

	ts2, ok2 := FastExtractTimestampBytes([]byte("00:00:00"), &currDate, &lastHour, &is12Hour)
	if !ok2 || ts2 != "2026-09-17 00:00:00" {
		t.Errorf("implicit rollover expected '2026-09-17 00:00:00', got '%s', ok=%v", ts2, ok2)
	}
}

func TestRegression_FastExtractTimestampBytes_ValidationAndNoMutationOnInvalid(t *testing.T) {
	currDate := "2026-09-16"
	lastHour := 10
	var is12Hour bool

	// Invalid hour in 12-hour: 13:00:00 PM is invalid
	origDate, origHour := currDate, lastHour
	ts, ok := FastExtractTimestampBytes([]byte("13:00:00 PM"), &currDate, &lastHour, &is12Hour)
	if ok {
		t.Errorf("expected 13:00:00 PM to be invalid, got ok=true, ts='%s'", ts)
	}
	if currDate != origDate || lastHour != origHour {
		t.Errorf("invalid line mutated state: currDate=%s, lastHour=%d", currDate, lastHour)
	}

	// Invalid hour in 24-hour: 25:00:00
	ts, ok = FastExtractTimestampBytes([]byte("25:00:00"), &currDate, &lastHour, &is12Hour)
	if ok {
		t.Errorf("expected 25:00:00 to be invalid, got ok=true, ts='%s'", ts)
	}

	// Invalid minute: 12:60:00
	ts, ok = FastExtractTimestampBytes([]byte("12:60:00"), &currDate, &lastHour, &is12Hour)
	if ok {
		t.Errorf("expected 12:60:00 to be invalid, got ok=true, ts='%s'", ts)
	}

	// Invalid second: 12:00:60
	ts, ok = FastExtractTimestampBytes([]byte("12:00:60"), &currDate, &lastHour, &is12Hour)
	if ok {
		t.Errorf("expected 12:00:60 to be invalid, got ok=true, ts='%s'", ts)
	}

	// Invalid date: 2026-02-30
	ts, ok = FastExtractTimestampBytes([]byte("2026-02-30 12:00:00"), &currDate, &lastHour, &is12Hour)
	if ok {
		t.Errorf("expected 2026-02-30 12:00:00 to be invalid date, got ok=true, ts='%s'", ts)
	}
}

func TestRegression_FastExtractLinuxDateBytes_YYYYMMDD(t *testing.T) {
	currDate := ""
	// Linux banner with YYYY/MM/DD
	line := []byte("Linux 5.15.0-76-generic (test-node) 2026/09/17 _x86_64_ (8 CPU)")
	ok := FastExtractLinuxDateBytes(line, &currDate)
	if !ok {
		t.Fatalf("expected ok=true")
	}
	// BUG in existing code: treated parts[0]=2026 as month, yr=17 (+2000 -> 2017), yielding "2017-2026-09"
	if currDate != "2026-09-17" {
		t.Errorf("BUG 1 exposed in FastExtractLinuxDateBytes: expected '2026-09-17', got '%s'", currDate)
	}

	// MM/DD/YYYY legacy format
	currDate2 := ""
	line2 := []byte("Linux 5.15.0-76-generic (test-node) 09/17/2026 _x86_64_ (8 CPU)")
	ok2 := FastExtractLinuxDateBytes(line2, &currDate2)
	if !ok2 || currDate2 != "2026-09-17" {
		t.Errorf("legacy MM/DD/YYYY expected '2026-09-17', got '%s'", currDate2)
	}

	// Invalid date in Linux banner must not set invalid currDate
	currDate3 := "existing"
	line3 := []byte("Linux 5.15.0-76-generic (test-node) 99/99/9999 _x86_64_")
	FastExtractLinuxDateBytes(line3, &currDate3)
	if currDate3 == "9999-99-99" {
		t.Errorf("invalid date was accepted in FastExtractLinuxDateBytes: %s", currDate3)
	}
}

// Test 2: Fast token numeric edge cases
func TestRegression_FastToken_NumericLimits(t *testing.T) {
	// 1. Single dot "." should NOT parse as 0.0
	val, ok := ParseFloatBytes([]byte("."))
	if ok {
		t.Errorf("BUG 2 exposed: ParseFloatBytes('.') returned ok=true, val=%v (expected ok=false)", val)
	}

	val, ok = ParseFloatBytes([]byte("-."))
	if ok {
		t.Errorf("BUG 2 exposed: ParseFloatBytes('-.') returned ok=true, val=%v (expected ok=false)", val)
	}

	// 2. NaN / Inf fallback rejection
	val, ok = ParseFloatBytes([]byte("NaN"))
	if ok {
		t.Errorf("BUG 2 exposed: ParseFloatBytes('NaN') returned ok=true, val=%v", val)
	}

	val, ok = ParseFloatBytes([]byte("Inf"))
	if ok {
		t.Errorf("BUG 2 exposed: ParseFloatBytes('Inf') returned ok=true, val=%v", val)
	}

	val, ok = ParseFloatBytes([]byte("-Inf"))
	if ok {
		t.Errorf("BUG 2 exposed: ParseFloatBytes('-Inf') returned ok=true, val=%v", val)
	}

	// 3. Overflow uint64 in fast path should not produce garbage
	// 18446744073709551615 is MaxUint64; 99999999999999999999.0 overflows uint64
	val, ok = ParseFloatBytes([]byte("99999999999999999999.0"))
	if !ok || val <= 0 {
		t.Errorf("expected 99999999999999999999.0 to parse correctly via fallback, got %v, ok=%v", val, ok)
	}

	// 4. Long fractions must not be silently truncated to 9 digits
	// 0.12345678912345678 should retain IEEE-754 precision
	val, ok = ParseFloatBytes([]byte("0.12345678912345678"))
	if !ok {
		t.Errorf("expected ok=true for long fraction")
	}
	expectedFloat := 0.12345678912345678
	if math.Abs(val-expectedFloat) > 1e-15 {
		t.Errorf("BUG 2 exposed: long fraction precision lost: got %.17f, expected %.17f", val, expectedFloat)
	}

	// 5. ParseIntBytes min/max int64 and overflow rejection
	minInt64Str := fmt.Sprintf("%d", math.MinInt64)
	maxInt64Str := fmt.Sprintf("%d", math.MaxInt64)

	iVal, ok := ParseIntBytes([]byte(minInt64Str))
	if !ok || iVal != math.MinInt64 {
		t.Errorf("BUG 2 exposed: ParseIntBytes(MinInt64) expected %d, got %d, ok=%v", int64(math.MinInt64), iVal, ok)
	}

	iVal, ok = ParseIntBytes([]byte(maxInt64Str))
	if !ok || iVal != math.MaxInt64 {
		t.Errorf("BUG 2 exposed: ParseIntBytes(MaxInt64) expected %d, got %d, ok=%v", int64(math.MaxInt64), iVal, ok)
	}

	// Overflows
	_, ok = ParseIntBytes([]byte("9223372036854775808")) // MaxInt64 + 1
	if ok {
		t.Errorf("BUG 2 exposed: ParseIntBytes(MaxInt64+1) returned ok=true, expected overflow rejection")
	}

	_, ok = ParseIntBytes([]byte("-9223372036854775809")) // MinInt64 - 1
	if ok {
		t.Errorf("BUG 2 exposed: ParseIntBytes(MinInt64-1) returned ok=true, expected overflow rejection")
	}

	_, ok = ParseIntBytes([]byte("9999999999999999999999"))
	if ok {
		t.Errorf("BUG 2 exposed: ParseIntBytes huge number returned ok=true, expected overflow rejection")
	}
}

// Test 3: Native registry dispatch heuristics
func TestRegression_NativeRegistry_DispatchHeuristics(t *testing.T) {
	// 1. Explicit unknown native interpreter: "native:unknown_test_engine"
	// Should return nil, NEVER fall back to another engine even if file name contains "iostat" or "perf"
	unknownRule := &model.ChartScriptRule{
		ID:          "custom_unknown",
		Name:        "Unknown Engine Rule",
		Interpreter: "native:unknown_test_engine",
	}
	p := FindNativeParser(unknownRule, "/var/log/iostat.log")
	if p != nil {
		t.Errorf("BUG 3 exposed: unknown native interpreter '%s' hijacked by parser '%s'", unknownRule.Interpreter, p.ID())
	}

	// 2. Explicit custom python/shell interpreter with matching filename
	pythonRule := &model.ChartScriptRule{
		ID:            "custom_python",
		Name:          "Custom Python Rule",
		Interpreter:   "/usr/bin/python3",
		ScriptContent: "import sys\nprint('{}')",
	}
	p = FindNativeParser(pythonRule, "/var/log/sysstat_perf.log")
	if p != nil {
		t.Errorf("BUG 3 exposed: custom python script was hijacked by native parser '%s'", p.ID())
	}

	bashRule := &model.ChartScriptRule{
		ID:            "custom_bash",
		Name:          "Custom Bash Rule",
		Interpreter:   "/bin/bash",
		ScriptContent: "echo '{}'",
	}
	p = FindNativeParser(bashRule, "/var/log/iostat_output.log")
	if p != nil {
		t.Errorf("BUG 3 exposed: custom bash script was hijacked by native parser '%s'", p.ID())
	}

	// 3. Explicit known native interpreter wins
	iostatRule := &model.ChartScriptRule{
		ID:          "rule_iostat",
		Interpreter: "native:iostat",
	}
	p = FindNativeParser(iostatRule, "/var/log/perf.log")
	if p == nil || p.ID() != "native:iostat" {
		t.Errorf("expected native:iostat, got %v", p)
	}

	// 4. "native:cpu" alias should resolve to native:mpstat
	cpuAliasRule := &model.ChartScriptRule{
		ID:          "rule_cpu",
		Interpreter: "native:cpu",
	}
	p = FindNativeParser(cpuAliasRule, "/var/log/anything.log")
	if p == nil || p.ID() != "native:mpstat" {
		t.Errorf("expected native:cpu alias to resolve to native:mpstat, got %v", p)
	}

	// 5. Prefer builtin rule ID over ambiguous filename
	sarRule := &model.ChartScriptRule{
		ID:   "chart_script_sar_dev_default",
		Name: "SAR DEV",
	}
	// filename has "perf", but rule ID is sar_dev! sar_dev must win
	p = FindNativeParser(sarRule, "/var/log/sar_perf_mixed.log")
	if p == nil || p.ID() != "native:sar_dev" {
		t.Errorf("expected chart_script_sar_dev_default to resolve to native:sar_dev, got %v", p)
	}
}

// Test 4: mpstat context cancellation and error propagation
func TestRegression_Mpstat_ContextCancellationAndErrors(t *testing.T) {
	parser := GetNativeParser("native:mpstat")
	if parser == nil {
		t.Fatalf("native:mpstat parser not registered")
	}

	// Pre-canceled context
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // canceled before call

	tmpFile, err := os.CreateTemp("", "mpstat_cancel_test_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString("Linux 5.15.0 (node) 09/16/2026 _x86_64_ (2 CPU)\n12:00:00 AM CPU %usr %sys %idle\n12:00:00 AM all 10.0 5.0 85.0\n")
	tmpFile.Close()

	_, pErr := parser.ParseStream(ctx, NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	// BUG in existing code: mpstat skips chunks with c.err rather than returning error, so canceled context returned (resp, nil)!
	if pErr == nil {
		t.Errorf("BUG 4 exposed: mpstat ParseStream with canceled context returned nil error (expected context.Canceled)")
	}
}

// Test 7: vmstat AM/PM, date refresh, NaN rejection
func TestRegression_Vmstat_TimeHandlingAndNaN(t *testing.T) {
	// 1. External timestamp with AM/PM: 01:00:00 PM should be 13:00:00
	currDate := "2026-09-16"
	ts, ok := extractVmstatTimestamp("[ date: 2026-09-16 01:15:30 PM ]", &currDate)
	if !ok {
		t.Fatalf("extractVmstatTimestamp expected ok=true")
	}
	if ts != "2026-09-16 13:15:30" {
		t.Errorf("BUG 7 exposed: vmstat external timestamp ignored PM: got '%s', expected '2026-09-16 13:15:30'", ts)
	}

	// 12:00:00 AM should be 00:00:00
	currDate = "2026-09-16"
	ts, ok = extractVmstatTimestamp("[ date: 2026-09-16 12:05:00 AM ]", &currDate)
	if !ok || ts != "2026-09-16 00:05:00" {
		t.Errorf("BUG 7 exposed: vmstat 12 AM expected '2026-09-16 00:05:00', got '%s'", ts)
	}

	// 2. Trailing -t date/time with AM/PM
	dataLine := " 1  0      0 100000  50000 200000    0    0     1     2  100  200  5  2 93  0  0    2026-09-16 02:30:00 PM"
	pTime, _, isData := parseVmstatLine(dataLine, currDate, "")
	if !isData {
		t.Fatalf("parseVmstatLine expected isData=true")
	}
	if pTime != "2026-09-16 14:30:00" {
		t.Errorf("BUG 7 exposed: parseVmstatLine ignored PM in trailing timestamp: got '%s', expected '2026-09-16 14:30:00'", pTime)
	}

	// 3. Reject NaN / Inf in vmstat data lines
	nanLine := " 1  0    NaN 100000  50000 200000    0    0     1     2  100  200  5  2 93  0  0"
	_, _, isData = parseVmstatLine(nanLine, currDate, "")
	if isData {
		t.Errorf("BUG 7 exposed: parseVmstatLine accepted NaN field as valid data line")
	}

	infLine := " 1  0    Inf 100000  50000 200000    0    0     1     2  100  200  5  2 93  0  0"
	_, _, isData = parseVmstatLine(infLine, currDate, "")
	if isData {
		t.Errorf("BUG 7 exposed: parseVmstatLine accepted Inf field as valid data line")
	}
}

// Test 5: mpstat late appearing CPU array padding
func TestRegression_Mpstat_LateCPUPadding(t *testing.T) {
	// Log has 2 timestamps:
	// Timestamp 1 has only 'all' and '0'
	// Timestamp 2 has 'all', '0', and '1'
	logContent := `Linux 5.15.0 (node) 09/16/2026 _x86_64_ (2 CPU)

12:00:01 AM CPU %usr %sys %idle
12:00:01 AM all 10.0 5.0 85.0
12:00:01 AM 0 10.0 5.0 85.0

12:00:02 AM CPU %usr %sys %idle
12:00:02 AM all 20.0 10.0 70.0
12:00:02 AM 0 20.0 10.0 70.0
12:00:02 AM 1 15.0 8.0 77.0
`
	tmpFile, err := os.CreateTemp("", "mpstat_late_cpu_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString(logContent)
	tmpFile.Close()

	parser := GetNativeParser("native:mpstat")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
		TargetGroup:    "cpu_util",
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 timestamps, got %d", len(resp.XAxis.Data))
	}

	// Find series for cpu1
	var cpu1Series *model.ChartSeries
	for i := range resp.Series {
		if strings.Contains(resp.Series[i].Name, "cpu1") {
			cpu1Series = &resp.Series[i]
			break
		}
	}
	if cpu1Series == nil {
		t.Fatalf("expected cpu1 series in response")
	}

	// BUG in existing code: cpu1 series has length 1 or values shifted!
	// Timestamp 1 (12:00:01) cpu1 did NOT exist -> must be 0.0
	// Timestamp 2 (12:00:02) cpu1 has util 100 - 77 = 23.0 -> must be > 0.0
	if len(cpu1Series.Data) != 2 {
		t.Fatalf("BUG 5 exposed: cpu1 series has length %d, expected %d", len(cpu1Series.Data), len(resp.XAxis.Data))
	}
	if cpu1Series.Data[0] != 0.0 {
		t.Errorf("BUG 5 exposed: cpu1 at timestamp 1 expected 0.0, got %v (data was shifted!)", cpu1Series.Data[0])
	}
	if cpu1Series.Data[1] == 0.0 {
		t.Errorf("BUG 5 exposed: cpu1 at timestamp 2 expected > 0.0, got %v", cpu1Series.Data[1])
	}
}

// Test 6: sar_dev late appearing interface array padding
func TestRegression_SarDev_LateIfacePadding(t *testing.T) {
	logContent := `Linux 5.15.0 (node) 09/16/2026 _x86_64_ (2 CPU)

10:00:01 AM IFACE rxpck/s txpck/s rxkB/s txkB/s rxcmp/s txcmp/s rxmcst/s %ifutil
10:00:01 AM lo 10.0 10.0 5.0 5.0 0.0 0.0 0.0 0.0

10:00:02 AM IFACE rxpck/s txpck/s rxkB/s txkB/s rxcmp/s txcmp/s rxmcst/s %ifutil
10:00:02 AM lo 20.0 20.0 10.0 10.0 0.0 0.0 0.0 0.0
10:00:02 AM eth0 100.0 150.0 50.0 75.0 0.0 0.0 0.0 0.05
`
	tmpFile, err := os.CreateTemp("", "sar_late_iface_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString(logContent)
	tmpFile.Close()

	parser := GetNativeParser("native:sar_dev")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}
	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 timestamps, got %d", len(resp.XAxis.Data))
	}

	var eth0Series *model.ChartSeries
	for i := range resp.Series {
		if strings.Contains(resp.Series[i].Name, "eth0") && resp.Series[i].Metric == "rxpck/s" {
			eth0Series = &resp.Series[i]
			break
		}
	}
	if eth0Series == nil {
		t.Fatalf("expected eth0 rxpck/s series in response")
	}
	if len(eth0Series.Data) != 2 {
		t.Fatalf("expected eth0 series len=2, got %d", len(eth0Series.Data))
	}
	if eth0Series.Data[0] != 0.0 {
		t.Errorf("expected eth0 at timestamp 1 to be 0.0 (padding), got %v", eth0Series.Data[0])
	}
	if eth0Series.Data[1] != 100.0 {
		t.Errorf("expected eth0 at timestamp 2 to be 100.0, got %v", eth0Series.Data[1])
	}
}

// Test 8: Multi-chunk parity, missing repeated headers, midnight rollover, and line numbers
func TestRegression_MultiChunk_ParityAndRollover(t *testing.T) {
	// 1. iostat multi-chunk test with midnight rollover
	t.Run("iostat_multichunk_rollover", func(t *testing.T) {
		iostatContent := `Linux 5.15.0-76-generic (test-node) 	2026/09/16 	_x86_64_	(8 CPU)

09/16/2026 11:59:58 PM
avg-cpu:  %user   %nice %system %iowait  %steal   %idle
           2.00    0.00    1.00    0.50    0.00   96.50

Device             r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda               1.00    2.00     10.00     20.00     0.00     0.00   0.00   0.00    0.50    0.50   0.01     8.00     8.00   0.10   1.50

09/16/2026 11:59:59 PM
avg-cpu:  %user   %nice %system %iowait  %steal   %idle
           3.00    0.00    1.50    0.50    0.00   95.00

Device             r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda               2.00    4.00     20.00     40.00     0.00     0.00   0.00   0.00    0.50    0.50   0.01     8.00     8.00   0.10   2.50

09/17/2026 12:00:00 AM
avg-cpu:  %user   %nice %system %iowait  %steal   %idle
           4.00    0.00    2.00    0.50    0.00   93.50

Device             r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda               3.00    6.00     30.00     60.00     0.00     0.00   0.00   0.00    0.50    0.50   0.01     8.00     8.00   0.10   3.50

09/17/2026 12:00:01 AM
avg-cpu:  %user   %nice %system %iowait  %steal   %idle
           5.00    0.00    2.50    0.50    0.00   92.00

Device             r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util
sda               4.00    8.00     40.00     80.00     0.00     0.00   0.00   0.00    0.50    0.50   0.01     8.00     8.00   0.10   4.50
`
		tmpFile, err := os.CreateTemp("", "iostat_multi_*.log")
		if err != nil {
			t.Fatalf("create temp failed: %v", err)
		}
		defer os.Remove(tmpFile.Name())
		tmpFile.WriteString(iostatContent)
		tmpFile.Close()

		parser := GetNativeParser("native:iostat")

		// 1. Single chunk (baseline)
		ResetTestChunkSizeOverride()
		respSingle, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: tmpFile.Name(),
		})
		if err != nil {
			t.Fatalf("single chunk ParseStream failed: %v", err)
		}

		// 2. Multi chunk (small chunk size forces 5+ chunks)
		SetTestChunkSizeOverride(180)
		defer ResetTestChunkSizeOverride()
		respMulti, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: tmpFile.Name(),
		})
		if err != nil {
			t.Fatalf("multi chunk ParseStream failed: %v", err)
		}

		// Verify timestamp parity
		if len(respMulti.XAxis.Data) != len(respSingle.XAxis.Data) {
			t.Fatalf("timestamp count mismatch: multi=%d, single=%d", len(respMulti.XAxis.Data), len(respSingle.XAxis.Data))
		}
		for i := range respSingle.XAxis.Data {
			if respMulti.XAxis.Data[i] != respSingle.XAxis.Data[i] {
				t.Errorf("timestamp [%d] mismatch: multi='%s', single='%s'", i, respMulti.XAxis.Data[i], respSingle.XAxis.Data[i])
			}
		}

		// Verify midnight rollover
		expectedTS := []string{
			"2026-09-16 23:59:58",
			"2026-09-16 23:59:59",
			"2026-09-17 00:00:00",
			"2026-09-17 00:00:01",
		}
		for i, exp := range expectedTS {
			if respMulti.XAxis.Data[i] != exp {
				t.Errorf("expected ts[%d]='%s', got '%s'", i, exp, respMulti.XAxis.Data[i])
			}
		}

		// Verify series parity
		if len(respMulti.Series) != len(respSingle.Series) {
			t.Fatalf("series count mismatch: multi=%d, single=%d", len(respMulti.Series), len(respSingle.Series))
		}
		for sIdx := range respSingle.Series {
			sSingle := respSingle.Series[sIdx]
			sMulti := respMulti.Series[sIdx]
			if sSingle.Name != sMulti.Name {
				t.Errorf("series [%d] name mismatch: '%s' vs '%s'", sIdx, sMulti.Name, sSingle.Name)
			}
			if len(sMulti.Data) != len(sSingle.Data) {
				t.Errorf("series [%s] data len mismatch: multi=%d, single=%d", sSingle.Name, len(sMulti.Data), len(sSingle.Data))
			}
			for dIdx := range sSingle.Data {
				if math.Abs(sMulti.Data[dIdx]-sSingle.Data[dIdx]) > 1e-6 {
					t.Errorf("series [%s] point [%d] mismatch: multi=%v, single=%v", sSingle.Name, dIdx, sMulti.Data[dIdx], sSingle.Data[dIdx])
				}
			}
		}
	})

	// 2. mpstat multi-chunk test with missing repeated header & midnight rollover
	t.Run("mpstat_multichunk_rollover", func(t *testing.T) {
		mpstatContent := `Linux 5.15.0-76-generic (test-node) 	2026/09/16 	_x86_64_	(2 CPU)

11:59:58 PM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
11:59:58 PM  all    2.00    0.00    1.00    0.50    0.00    0.00    0.00    0.00    0.00   96.50
11:59:58 PM    0    1.50    0.00    0.80    0.40    0.00    0.00    0.00    0.00    0.00   97.30
11:59:58 PM    1    2.50    0.00    1.20    0.60    0.00    0.00    0.00    0.00    0.00   95.70

11:59:59 PM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
11:59:59 PM  all    3.00    0.00    1.50    0.50    0.00    0.00    0.00    0.00    0.00   95.00
11:59:59 PM    0    2.50    0.00    1.00    0.50    0.00    0.00    0.00    0.00    0.00   96.00
11:59:59 PM    1    3.50    0.00    2.00    0.50    0.00    0.00    0.00    0.00    0.00   94.00

12:00:00 AM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
12:00:00 AM  all    4.00    0.00    2.00    0.50    0.00    0.00    0.00    0.00    0.00   93.50
12:00:00 AM    0    3.00    0.00    1.50    0.50    0.00    0.00    0.00    0.00    0.00   95.00
12:00:00 AM    1    5.00    0.00    2.50    0.50    0.00    0.00    0.00    0.00    0.00   92.00

12:00:01 AM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
12:00:01 AM  all    5.00    0.00    2.50    0.50    0.00    0.00    0.00    0.00    0.00   92.00
12:00:01 AM    0    4.00    0.00    2.00    0.50    0.00    0.00    0.00    0.00    0.00   94.00
12:00:01 AM    1    6.00    0.00    3.00    0.50    0.00    0.00    0.00    0.00    0.00   90.50
`
		tmpFile, err := os.CreateTemp("", "mpstat_multi_*.log")
		if err != nil {
			t.Fatalf("create temp failed: %v", err)
		}
		defer os.Remove(tmpFile.Name())
		tmpFile.WriteString(mpstatContent)
		tmpFile.Close()

		parser := GetNativeParser("native:mpstat")

		// Single chunk
		ResetTestChunkSizeOverride()
		respSingle, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: tmpFile.Name(),
		})
		if err != nil {
			t.Fatalf("single chunk failed: %v", err)
		}

		// Multi chunk
		SetTestChunkSizeOverride(200)
		defer ResetTestChunkSizeOverride()
		respMulti, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: tmpFile.Name(),
		})
		if err != nil {
			t.Fatalf("multi chunk failed: %v", err)
		}

		if len(respMulti.XAxis.Data) != len(respSingle.XAxis.Data) {
			t.Fatalf("timestamp len mismatch: multi=%d, single=%d", len(respMulti.XAxis.Data), len(respSingle.XAxis.Data))
		}
		for i := range respSingle.XAxis.Data {
			if respMulti.XAxis.Data[i] != respSingle.XAxis.Data[i] {
				t.Errorf("ts[%d] mismatch: multi='%s', single='%s'", i, respMulti.XAxis.Data[i], respSingle.XAxis.Data[i])
			}
		}

		expectedTS := []string{
			"2026-09-16 23:59:58",
			"2026-09-16 23:59:59",
			"2026-09-17 00:00:00",
			"2026-09-17 00:00:01",
		}
		for i, exp := range expectedTS {
			if respMulti.XAxis.Data[i] != exp {
				t.Errorf("expected ts[%d]='%s', got '%s'", i, exp, respMulti.XAxis.Data[i])
			}
		}

		for sIdx := range respSingle.Series {
			sSingle := respSingle.Series[sIdx]
			sMulti := respMulti.Series[sIdx]
			for dIdx := range sSingle.Data {
				if math.Abs(sMulti.Data[dIdx]-sSingle.Data[dIdx]) > 1e-6 {
					t.Errorf("series [%s] point [%d] mismatch: multi=%v, single=%v", sSingle.Name, dIdx, sMulti.Data[dIdx], sSingle.Data[dIdx])
				}
			}
		}
	})

	// 3. sar_dev multi-chunk test with missing repeated header & midnight rollover
	t.Run("sar_dev_multichunk_rollover", func(t *testing.T) {
		sarDevContent := `Linux 5.15.0-76-generic (test-node) 	2026/09/16 	_x86_64_	(2 CPU)

11:59:58 PM     IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil
11:59:58 PM        lo      0.00      0.00      0.00      0.00      0.00      0.00      0.00      0.00
11:59:58 PM      eth0    100.00    150.00     50.00     75.00      0.00      0.00      0.00      0.01

11:59:59 PM        lo      0.00      0.00      0.00      0.00      0.00      0.00      0.00      0.00
11:59:59 PM      eth0    110.00    160.00     55.00     80.00      0.00      0.00      0.00      0.02

12:00:00 AM        lo      0.00      0.00      0.00      0.00      0.00      0.00      0.00      0.00
12:00:00 AM      eth0    120.00    170.00     60.00     85.00      0.00      0.00      0.00      0.03

12:00:01 AM        lo      0.00      0.00      0.00      0.00      0.00      0.00      0.00      0.00
12:00:01 AM      eth0    130.00    180.00     65.00     90.00      0.00      0.00      0.00      0.04
`
		tmpFile, err := os.CreateTemp("", "sar_dev_multi_*.log")
		if err != nil {
			t.Fatalf("create temp failed: %v", err)
		}
		defer os.Remove(tmpFile.Name())
		tmpFile.WriteString(sarDevContent)
		tmpFile.Close()

		parser := GetNativeParser("native:sar_dev")

		// Single chunk
		ResetTestChunkSizeOverride()
		respSingle, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: tmpFile.Name(),
		})
		if err != nil {
			t.Fatalf("single chunk failed: %v", err)
		}

		// Multi chunk (notice only the first sample has IFACE header; others omit repeated headers)
		SetTestChunkSizeOverride(150)
		defer ResetTestChunkSizeOverride()
		respMulti, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: tmpFile.Name(),
		})
		if err != nil {
			t.Fatalf("multi chunk failed: %v", err)
		}

		if len(respMulti.XAxis.Data) != len(respSingle.XAxis.Data) {
			t.Fatalf("timestamp len mismatch: multi=%d, single=%d", len(respMulti.XAxis.Data), len(respSingle.XAxis.Data))
		}
		for i := range respSingle.XAxis.Data {
			if respMulti.XAxis.Data[i] != respSingle.XAxis.Data[i] {
				t.Errorf("ts[%d] mismatch: multi='%s', single='%s'", i, respMulti.XAxis.Data[i], respSingle.XAxis.Data[i])
			}
		}

		expectedTS := []string{
			"2026-09-16 23:59:58",
			"2026-09-16 23:59:59",
			"2026-09-17 00:00:00",
			"2026-09-17 00:00:01",
		}
		for i, exp := range expectedTS {
			if respMulti.XAxis.Data[i] != exp {
				t.Errorf("expected ts[%d]='%s', got '%s'", i, exp, respMulti.XAxis.Data[i])
			}
		}

		for sIdx := range respSingle.Series {
			sSingle := respSingle.Series[sIdx]
			sMulti := respMulti.Series[sIdx]
			for dIdx := range sSingle.Data {
				if math.Abs(sMulti.Data[dIdx]-sSingle.Data[dIdx]) > 1e-6 {
					t.Errorf("series [%s] point [%d] mismatch: multi=%v, single=%v", sSingle.Name, dIdx, sMulti.Data[dIdx], sSingle.Data[dIdx])
				}
			}
		}
	})

	// 4. vmstat timestamped multi-chunk test
	t.Run("vmstat_multichunk_timestamped", func(t *testing.T) {
		vmstatContent := `procs -----------memory---------- ---swap-- -----io---- -system-- ------cpu----- -----timestamp-----
 r  b   swpd   free   buff  cache   si   so    bi    bo   in   cs us sy id wa st
 1  0      0 100000  50000 200000    0    0     1     2  100  200  5  2 93  0  0 2026-09-16 23:59:58
 2  0      0 100100  50000 200000    0    0     1     2  105  205  6  2 92  0  0 2026-09-16 23:59:59
 1  1      0 100200  50000 200000    0    0     1     2  110  210  7  3 90  0  0 2026-09-17 00:00:00
 0  0      0 100300  50000 200000    0    0     1     2  115  215  8  2 90  0  0 2026-09-17 00:00:01
`
		tmpFile, err := os.CreateTemp("", "vmstat_multi_*.log")
		if err != nil {
			t.Fatalf("create temp failed: %v", err)
		}
		defer os.Remove(tmpFile.Name())
		tmpFile.WriteString(vmstatContent)
		tmpFile.Close()

		parser := GetNativeParser("native:vmstat")

		// Single chunk
		ResetTestChunkSizeOverride()
		respSingle, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: tmpFile.Name(),
		})
		if err != nil {
			t.Fatalf("single chunk failed: %v", err)
		}

		// Multi chunk
		SetTestChunkSizeOverride(120)
		defer ResetTestChunkSizeOverride()
		respMulti, err := parser.ParseStream(context.Background(), NativeParseContext{
			TargetFilePath: tmpFile.Name(),
		})
		if err != nil {
			t.Fatalf("multi chunk failed: %v", err)
		}

		if len(respMulti.XAxis.Data) != len(respSingle.XAxis.Data) {
			t.Fatalf("timestamp len mismatch: multi=%d, single=%d", len(respMulti.XAxis.Data), len(respSingle.XAxis.Data))
		}
		for i := range respSingle.XAxis.Data {
			if respMulti.XAxis.Data[i] != respSingle.XAxis.Data[i] {
				t.Errorf("ts[%d] mismatch: multi='%s', single='%s'", i, respMulti.XAxis.Data[i], respSingle.XAxis.Data[i])
			}
		}

		expectedTS := []string{
			"2026-09-16 23:59:58",
			"2026-09-16 23:59:59",
			"2026-09-17 00:00:00",
			"2026-09-17 00:00:01",
		}
		for i, exp := range expectedTS {
			if respMulti.XAxis.Data[i] != exp {
				t.Errorf("expected ts[%d]='%s', got '%s'", i, exp, respMulti.XAxis.Data[i])
			}
		}
	})
}

// Test 9: ReadPhysicalLine buffer boundary, long lines, and EOF handling
func TestRegression_ReadPhysicalLine_BufferBoundaryAndEOF(t *testing.T) {
	// 1. Line length exactly buffer size (16 bytes) without trailing newline
	data16 := "0123456789abcdef"
	reader16 := bufio.NewReaderSize(strings.NewReader(data16), 16)
	buf := make([]byte, 0, 64)
	line, n, err := ReadPhysicalLine(reader16, buf)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if string(line) != data16 || n != 16 {
		t.Errorf("expected '%s', got '%s', n=%d", data16, string(line), n)
	}
	_, _, err = ReadPhysicalLine(reader16, buf)
	if err != io.EOF {
		t.Errorf("expected EOF on next read, got: %v", err)
	}

	// 2. Line length 2x buffer size without trailing newline
	data32 := "0123456789abcdef0123456789abcdef"
	reader32 := bufio.NewReaderSize(strings.NewReader(data32), 16)
	line, n, err = ReadPhysicalLine(reader32, buf)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	if string(line) != data32 || n != 32 {
		t.Errorf("expected '%s', got '%s', n=%d", data32, string(line), n)
	}
	_, _, err = ReadPhysicalLine(reader32, buf)
	if err != io.EOF {
		t.Errorf("expected EOF on next read, got: %v", err)
	}

	// 3. Multi-line with no final newline on second line
	multi := "first line\nsecond line without lf"
	readerMulti := bufio.NewReaderSize(strings.NewReader(multi), 16)
	line1, n1, err1 := ReadPhysicalLine(readerMulti, buf)
	if err1 != nil || string(line1) != "first line\n" || n1 != 11 {
		t.Errorf("line1 failed: '%s', n=%d, err=%v", string(line1), n1, err1)
	}
	line2, n2, err2 := ReadPhysicalLine(readerMulti, buf)
	if err2 != nil || string(line2) != "second line without lf" || n2 != 22 {
		t.Errorf("line2 failed: '%s', n=%d, err=%v", string(line2), n2, err2)
	}
	_, _, err = ReadPhysicalLine(readerMulti, buf)
	if err != io.EOF {
		t.Errorf("expected EOF, got: %v", err)
	}
}

// Test 10: FastExtractTimestampBytes validation & space-less AMPM
func TestRegression_FastExtractTimestampBytes_RejectMalformedHoursAndNonDatePrefix(t *testing.T) {
	currDate := "2026-09-16"
	lastHour := 10
	var is12Hour bool

	// 1. Malformed hour with 3 digits
	ts, ok := FastExtractTimestampBytes([]byte("123:00:00"), &currDate, &lastHour, &is12Hour)
	if ok {
		t.Errorf("expected 123:00:00 to be rejected, got ok=true, ts='%s'", ts)
	}
	if currDate != "2026-09-16" || lastHour != 10 {
		t.Errorf("malformed hour mutated state: date=%s, hour=%d", currDate, lastHour)
	}

	// 2. Extra digits after second
	ts, ok = FastExtractTimestampBytes([]byte("12:00:009"), &currDate, &lastHour, &is12Hour)
	if ok {
		t.Errorf("expected 12:00:009 to be rejected, got ok=true, ts='%s'", ts)
	}

	// 3. Non-date prefix
	ts, ok = FastExtractTimestampBytes([]byte("abc 12:00:00"), &currDate, &lastHour, &is12Hour)
	if ok {
		t.Errorf("expected 'abc 12:00:00' to be rejected, got ok=true, ts='%s'", ts)
	}

	// 4. Space-less AMPM (legacy compatibility)
	ts, ok = FastExtractTimestampBytes([]byte("12:00:00PM"), &currDate, &lastHour, &is12Hour)
	if !ok || ts != "2026-09-16 12:00:00" {
		t.Errorf("expected 12:00:00PM to parse as '2026-09-16 12:00:00', got ok=%v, ts='%s'", ok, ts)
	}

	currDate = "2026-09-16"
	lastHour = -1
	ts, ok = FastExtractTimestampBytes([]byte("12:00:00AM"), &currDate, &lastHour, &is12Hour)
	if !ok || ts != "2026-09-16 00:00:00" {
		t.Errorf("expected 12:00:00AM to parse as '2026-09-16 00:00:00', got ok=%v, ts='%s'", ok, ts)
	}
}

// Test 11: ParseHeaderOrCommentTimestamp invalid English date no mutation & year past 2100
func TestRegression_ParseHeaderOrCommentTimestamp_InvalidEnglishDate_NoMutation(t *testing.T) {
	currDate := "2026-09-16"
	lastHour := 10
	var is12Hour bool

	// Recognized invalid explicit English date (Sep 35) must NOT mutate state
	ts, ok := ParseHeaderOrCommentTimestamp("=== Sep 35 2026 12:00:00 ===", &currDate, &lastHour, &is12Hour)
	if ok {
		t.Errorf("expected invalid English date to be rejected, got ok=true, ts='%s'", ts)
	}
	if currDate != "2026-09-16" || lastHour != 10 {
		t.Errorf("invalid English date mutated state: currDate=%s, lastHour=%d", currDate, lastHour)
	}

	// Malformed hour in header timestamp
	ts, ok = ParseHeaderOrCommentTimestamp("=== 2026-09-16 123:00:00 ===", &currDate, &lastHour, &is12Hour)
	if ok {
		t.Errorf("expected 123:00:00 in comment to be rejected, got ok=true, ts='%s'", ts)
	}

	// Year past 2100 is valid
	if !isValidDate(2150, 5, 20) {
		t.Errorf("expected year 2150 to be valid in isValidDate")
	}
}

// Test 12: ExecuteScriptWithOptions custom script execution on iostat/perf named files
func TestRegression_ExecuteScriptWithOptions_CustomScriptAndUnknownNative(t *testing.T) {
	engine := NewChartEngine()

	// 1. Custom script on iostat/perf named file should execute custom script, NOT native parser
	tmpFile, err := os.CreateTemp("", "test_iostat_perf_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString("dummy log content\n")
	tmpFile.Close()

	customRule := &model.ChartScriptRule{
		ID:            "custom_sh_rule",
		Name:          "Custom Shell Rule",
		Interpreter:   "/bin/sh",
		ScriptContent: `echo '{"title":"Custom Shell Executed","xAxis":{"data":["2026-09-16 10:00:00"]},"series":[{"name":"custom","metric":"v","data":[99.0]}]}'`,
	}

	resp, err := engine.ExecuteScriptWithOptions(context.Background(), customRule, tmpFile.Name(), ChartEngineOptions{})
	if err != nil {
		t.Fatalf("ExecuteScriptWithOptions failed: %v", err)
	}
	if resp.Title != "Custom Shell Executed" {
		t.Errorf("expected custom script title 'Custom Shell Executed', got '%s'", resp.Title)
	}
	if len(resp.Series) == 0 || resp.Series[0].Data[0] != 99.0 {
		t.Errorf("expected series value 99.0 from custom shell script, got: %v", resp.Series)
	}

	// 2. Explicit unknown native interpreter returns clean error
	unknownRule := &model.ChartScriptRule{
		ID:          "unknown_native_rule",
		Name:        "Unknown Native Rule",
		Interpreter: "native:unknown_test_xyz",
	}
	_, err = engine.ExecuteScriptWithOptions(context.Background(), unknownRule, tmpFile.Name(), ChartEngineOptions{})
	if err == nil || !strings.Contains(err.Error(), "unknown native interpreter") {
		t.Errorf("expected unknown native interpreter error, got: %v", err)
	}
}

// Test 13: mpstat multi-chunk without 'all', without repeated headers, >=3 chunks, CRLF, >1MiB noise line, no final LF, literal line verification
func TestRegression_Mpstat_MultiChunk_NoAll_NoRepeatedHeader_3Chunks(t *testing.T) {
	// Build content with CRLF (\r\n), no 'all' (only '0' and '1'), long noise line > 1MiB, and no final LF
	var sb strings.Builder
	sb.WriteString("Linux 5.15.0 (node) 09/16/2026 _x86_64_ (2 CPU)\r\n\r\n") // Line 1, 2
	sb.WriteString("10:00:01 AM  CPU    %usr   %sys   %idle\r\n")             // Line 3
	sb.WriteString("10:00:01 AM    0   10.00   5.00   85.00\r\n")             // Line 4
	sb.WriteString("10:00:01 AM    1   15.00   8.00   77.00\r\n")             // Line 5
	sb.WriteString("\r\n")                                                    // Line 6
	// Line 7: > 1MiB noise line
	sb.WriteString("# ")
	sb.WriteString(strings.Repeat("X", 1024*1024+100))
	sb.WriteString("\r\n") // Line 7
	// Sample 2 (no repeated header!)
	sb.WriteString("10:00:02 AM    0   20.00  10.00   70.00\r\n") // Line 8
	sb.WriteString("10:00:02 AM    1   25.00  12.00   63.00\r\n") // Line 9
	sb.WriteString("\r\n")                                        // Line 10
	// Sample 3 (no repeated header! and no final newline!)
	sb.WriteString("10:00:03 AM    0   30.00  15.00   55.00\r\n") // Line 11
	sb.WriteString("10:00:03 AM    1   35.00  18.00   47.00")     // Line 12 (no trailing newline!)

	tmpFile, err := os.CreateTemp("", "mpstat_no_all_3chunks_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString(sb.String())
	tmpFile.Close()

	fileInfo, err := os.Stat(tmpFile.Name())
	if err != nil {
		t.Fatalf("stat failed: %v", err)
	}

	// 1. Single chunk baseline
	ResetTestChunkSizeOverride()
	parser := GetNativeParser("native:mpstat")
	respSingle, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("single chunk failed: %v", err)
	}

	// 2. Require at least three chunks when the host has enough CPUs.
	SetTestChunkSizeOverride(200)
	t.Cleanup(ResetTestChunkSizeOverride)

	plans := planMpstatChunks(context.Background(), tmpFile.Name(), fileInfo.Size(), 200, 16, "2026-09-16", nil)
	if len(plans) < min(3, runtime.NumCPU()) {
		t.Fatalf("expected at least %d chunks on %d CPUs, got %d", min(3, runtime.NumCPU()), runtime.NumCPU(), len(plans))
	}

	// 3. Multi-chunk parse
	respMulti, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("multi chunk failed: %v", err)
	}

	// 4. Assert exact timestamp parity
	expectedTS := []string{
		"2026-09-16 10:00:01",
		"2026-09-16 10:00:02",
		"2026-09-16 10:00:03",
	}
	if len(respMulti.XAxis.Data) != len(expectedTS) {
		t.Fatalf("expected %d timestamps, got %d", len(expectedTS), len(respMulti.XAxis.Data))
	}
	for i, exp := range expectedTS {
		if respMulti.XAxis.Data[i] != exp {
			t.Errorf("ts[%d] expected '%s', got '%s'", i, exp, respMulti.XAxis.Data[i])
		}
		if respSingle.XAxis.Data[i] != exp {
			t.Errorf("single ts[%d] expected '%s', got '%s'", i, exp, respSingle.XAxis.Data[i])
		}
	}

	// 5. Verify literal expected physical line numbers
	// Lines:
	// Sample 1: 10:00:01 AM -> Line 4 (cpu0) and Line 5 (cpu1)
	// Sample 2: 10:00:02 AM -> Line 8 (cpu0) and Line 9 (cpu1)
	// Sample 3: 10:00:03 AM -> Line 11 (cpu0) and Line 12 (cpu1)
	expectedXAxisLines := []int{4, 8, 11}
	for i, expLine := range expectedXAxisLines {
		if i < len(respMulti.XAxis.LineNumbers) && respMulti.XAxis.LineNumbers[i] != expLine {
			t.Errorf("XAxis line[%d] expected %d, got %d", i, expLine, respMulti.XAxis.LineNumbers[i])
		}
	}

	// 6. Verify series values and physical line numbers against sequential baseline and literal expectations
	if len(respMulti.Series) != len(respSingle.Series) {
		t.Fatalf("series count mismatch: multi=%d, single=%d", len(respMulti.Series), len(respSingle.Series))
	}
	for sIdx := range respSingle.Series {
		sSingle := respSingle.Series[sIdx]
		sMulti := respMulti.Series[sIdx]
		if sMulti.Name != sSingle.Name {
			t.Errorf("series [%d] name mismatch: '%s' vs '%s'", sIdx, sMulti.Name, sSingle.Name)
		}
		if len(sMulti.Data) != len(sSingle.Data) {
			t.Fatalf("series [%s] len mismatch: multi=%d, single=%d", sSingle.Name, len(sMulti.Data), len(sSingle.Data))
		}
		for dIdx := range sSingle.Data {
			if math.Abs(sMulti.Data[dIdx]-sSingle.Data[dIdx]) > 1e-6 {
				t.Errorf("series [%s] val[%d] mismatch: multi=%v, single=%v", sSingle.Name, dIdx, sMulti.Data[dIdx], sSingle.Data[dIdx])
			}
		}
	}

	// Find cpu0 %usr series and check exact values [10.0, 20.0, 30.0] and lines [4, 8, 11]
	for _, s := range respMulti.Series {
		if strings.Contains(s.Name, "cpu0") && s.Metric == "%usr" {
			expectedVals := []float64{10.0, 20.0, 30.0}
			for i, v := range expectedVals {
				if math.Abs(s.Data[i]-v) > 1e-6 {
					t.Errorf("cpu0 %%usr val[%d] expected %v, got %v", i, v, s.Data[i])
				}
			}
			expectedLines := []int{4, 8, 11}
			for i, l := range expectedLines {
				if i < len(s.LineNumbers) && s.LineNumbers[i] != l {
					t.Errorf("cpu0 %%usr line[%d] expected %d, got %d", i, l, s.LineNumbers[i])
				}
			}
		}
	}
}

// Test 14: sar_dev multi-chunk without 'lo', without repeated headers, >=3 chunks, CRLF, >1MiB noise line, no final LF, literal line verification
func TestRegression_SarDev_MultiChunk_NoLo_NoRepeatedHeader_3Chunks(t *testing.T) {
	var sb strings.Builder
	sb.WriteString("Linux 5.15.0 (node) 09/16/2026 _x86_64_ (2 CPU)\r\n\r\n")                                                   // Line 1, 2
	sb.WriteString("10:00:01 AM     IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil\r\n") // Line 3
	sb.WriteString("10:00:01 AM      eth0    100.00    150.00     50.00     75.00      0.00      0.00      0.00      0.01\r\n") // Line 4
	sb.WriteString("10:00:01 AM      eth1    200.00    250.00     60.00     85.00      0.00      0.00      0.00      0.02\r\n") // Line 5
	sb.WriteString("\r\n")                                                                                                      // Line 6
	// Line 7: > 1MiB noise line
	sb.WriteString("# ")
	sb.WriteString(strings.Repeat("Y", 1024*1024+150))
	sb.WriteString("\r\n") // Line 7
	// Sample 2 (no repeated header!)
	sb.WriteString("10:00:02 AM      eth0    110.00    160.00     55.00     80.00      0.00      0.00      0.00      0.03\r\n") // Line 8
	sb.WriteString("10:00:02 AM      eth1    210.00    260.00     65.00     90.00      0.00      0.00      0.00      0.04\r\n") // Line 9
	sb.WriteString("\r\n")                                                                                                      // Line 10
	// Sample 3 (no repeated header! and no final newline!)
	sb.WriteString("10:00:03 AM      eth0    120.00    170.00     60.00     85.00      0.00      0.00      0.00      0.05\r\n") // Line 11
	sb.WriteString("10:00:03 AM      eth1    220.00    270.00     70.00     95.00      0.00      0.00      0.00      0.06")     // Line 12 (no trailing newline!)

	tmpFile, err := os.CreateTemp("", "sar_no_lo_3chunks_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString(sb.String())
	tmpFile.Close()

	fileInfo, err := os.Stat(tmpFile.Name())
	if err != nil {
		t.Fatalf("stat failed: %v", err)
	}

	// 1. Single chunk baseline
	ResetTestChunkSizeOverride()
	parser := GetNativeParser("native:sar_dev")
	respSingle, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("single chunk failed: %v", err)
	}

	// 2. Require at least three chunks when the host has enough CPUs.
	SetTestChunkSizeOverride(150)
	t.Cleanup(ResetTestChunkSizeOverride)

	plans := planSarDevChunks(context.Background(), tmpFile.Name(), fileInfo.Size(), 150, 16, "2026-09-16", nil)
	if len(plans) < min(3, runtime.NumCPU()) {
		t.Fatalf("expected at least %d chunks on %d CPUs, got %d", min(3, runtime.NumCPU()), runtime.NumCPU(), len(plans))
	}

	// 3. Multi-chunk parse
	respMulti, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("multi chunk failed: %v", err)
	}

	// 4. Parity with single chunk
	expectedTS := []string{
		"2026-09-16 10:00:01",
		"2026-09-16 10:00:02",
		"2026-09-16 10:00:03",
	}
	if len(respMulti.XAxis.Data) != len(expectedTS) {
		t.Fatalf("expected %d timestamps, got %d", len(expectedTS), len(respMulti.XAxis.Data))
	}
	for i, exp := range expectedTS {
		if respMulti.XAxis.Data[i] != exp {
			t.Errorf("ts[%d] expected '%s', got '%s'", i, exp, respMulti.XAxis.Data[i])
		}
	}

	// Expected lines: Sample 1 -> 4, Sample 2 -> 8, Sample 3 -> 11
	expectedXAxisLines := []int{4, 8, 11}
	for i, expLine := range expectedXAxisLines {
		if i < len(respMulti.XAxis.LineNumbers) && respMulti.XAxis.LineNumbers[i] != expLine {
			t.Errorf("XAxis line[%d] expected %d, got %d", i, expLine, respMulti.XAxis.LineNumbers[i])
		}
	}

	for sIdx := range respSingle.Series {
		sSingle := respSingle.Series[sIdx]
		sMulti := respMulti.Series[sIdx]
		for dIdx := range sSingle.Data {
			if math.Abs(sMulti.Data[dIdx]-sSingle.Data[dIdx]) > 1e-6 {
				t.Errorf("series [%s] val[%d] mismatch: multi=%v, single=%v", sSingle.Name, dIdx, sMulti.Data[dIdx], sSingle.Data[dIdx])
			}
		}
	}
}

// Test 15: Column order changed halfway across chunks without repeated header
func TestRegression_ColumnOrderChangedHalfway_MultiChunk(t *testing.T) {
	// mpstat: order 1 has %usr before %sys. Order 2 has %sys before %usr.
	// Sample 3 has NO header!
	content := `Linux 5.15.0 (node) 09/16/2026 _x86_64_ (2 CPU)

10:00:01 AM  CPU    %usr   %sys   %idle
10:00:01 AM    0   10.00   5.00   85.00

10:00:02 AM  CPU    %sys   %usr   %idle
10:00:02 AM    0   20.00  30.00   50.00

10:00:03 AM    0   25.00  35.00   40.00
`
	tmpFile, err := os.CreateTemp("", "mpstat_reorder_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString(content)
	tmpFile.Close()

	parser := GetNativeParser("native:mpstat")

	// Force cut right before 10:00:03 AM (so Chunk 1 starts at 10:00:03 without repeated header)
	SetTestChunkSizeOverride(100)
	t.Cleanup(ResetTestChunkSizeOverride)

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 3 {
		t.Fatalf("expected 3 timestamps, got %d", len(resp.XAxis.Data))
	}

	// At 10:00:03 AM, columns are %sys=25.00, %usr=35.00
	var usrSeries, sysSeries *model.ChartSeries
	for i := range resp.Series {
		if strings.Contains(resp.Series[i].Name, "cpu0") && resp.Series[i].Metric == "%usr" {
			usrSeries = &resp.Series[i]
		}
		if strings.Contains(resp.Series[i].Name, "cpu0") && resp.Series[i].Metric == "%sys" {
			sysSeries = &resp.Series[i]
		}
	}
	if usrSeries == nil || sysSeries == nil {
		t.Fatalf("usr/sys series not found")
	}

	// Timestamp 3: %usr must be 35.00, %sys must be 25.00
	if math.Abs(usrSeries.Data[2]-35.00) > 1e-6 {
		t.Errorf("expected usr[2] == 35.00, got %v", usrSeries.Data[2])
	}
	if math.Abs(sysSeries.Data[2]-25.00) > 1e-6 {
		t.Errorf("expected sys[2] == 25.00, got %v", sysSeries.Data[2])
	}
}

// Test 16: Mid-file Linux banner date change with multi-day gap
func TestRegression_MidFileBannerDateChange_DayGap(t *testing.T) {
	content := `Linux 5.15.0 (node) 09/16/2026 _x86_64_ (2 CPU)

10:00:01 AM  CPU    %usr   %sys   %idle
10:00:01 AM  all   10.00   5.00   85.00

Linux 5.15.0 (node) 09/20/2026 _x86_64_ (2 CPU)

10:00:01 AM  all   20.00  10.00   70.00
`
	tmpFile, err := os.CreateTemp("", "mpstat_banner_daygap_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString(content)
	tmpFile.Close()

	parser := GetNativeParser("native:mpstat")

	SetTestChunkSizeOverride(100)
	t.Cleanup(ResetTestChunkSizeOverride)

	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 timestamps, got %d", len(resp.XAxis.Data))
	}
	if resp.XAxis.Data[0] != "2026-09-16 10:00:01" {
		t.Errorf("expected timestamp 0 '2026-09-16 10:00:01', got '%s'", resp.XAxis.Data[0])
	}
	if resp.XAxis.Data[1] != "2026-09-20 10:00:01" {
		t.Errorf("expected timestamp 1 '2026-09-20 10:00:01', got '%s'", resp.XAxis.Data[1])
	}
}

// Test 17: vmstat external dated + gu + no -t (18 columns), size > 3 chunks, single worker fallback parity
func TestRegression_Vmstat_ExternalDated_Gu_NoT_SingleWorkerParity(t *testing.T) {
	// Construct 18-column vmstat with [ date: ... ] header
	var sb strings.Builder
	sb.WriteString("[ date: 2026-09-16 10:00:00 ]\n")
	sb.WriteString("procs -----------memory---------- ---swap-- -----io---- -system-- ------cpu-----\n")
	sb.WriteString(" r  b   swpd   free   buff  cache   si   so    bi    bo   in   cs us sy id wa st gu\n")
	for i := 0; i < 50; i++ {
		sb.WriteString(fmt.Sprintf(" %2d  0      0 100000  50000 200000    0    0     1     2  100  200  %d  2 93  0  1  2\n", i%10, i%5))
	}

	tmpFile, err := os.CreateTemp("", "vmstat_gu_no_t_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString(sb.String())
	tmpFile.Close()

	// Set test chunk size small enough that it would attempt multichunk if probe didn't safeguard it
	SetTestChunkSizeOverride(200)
	t.Cleanup(ResetTestChunkSizeOverride)

	parser := GetNativeParser("native:vmstat")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// All 50 rows must survive
	if len(resp.XAxis.Data) != 50 {
		t.Fatalf("expected all 50 rows to survive, got %d", len(resp.XAxis.Data))
	}
	if resp.XAxis.Data[0] != "2026-09-16 10:00:00" {
		t.Errorf("expected first timestamp '2026-09-16 10:00:00', got '%s'", resp.XAxis.Data[0])
	}
	if resp.XAxis.Data[49] != "2026-09-16 10:00:49" {
		t.Errorf("expected 50th timestamp '2026-09-16 10:00:49', got '%s'", resp.XAxis.Data[49])
	}
}

// Test 18: vmstat invalid data row does not corrupt tracker time
func TestRegression_Vmstat_InvalidDataRow_DoesNotCorruptTime(t *testing.T) {
	content := `[ date: 2026-09-16 10:00:00 ]
procs -----------memory---------- ---swap-- -----io---- -system-- ------cpu-----
 r  b   swpd   free   buff  cache   si   so    bi    bo   in   cs us sy id wa st
 1  0      0 100000  50000 200000    0    0     1     2  100  200  5  2 93  0  0
 1  0    NaN 100000  50000 200000    0    0     1     2  100  200  5  2 93  0  0 2026-09-16 12:00:00
 2  0      0 100000  50000 200000    0    0     1     2  100  200  6  2 92  0  0
`
	tmpFile, err := os.CreateTemp("", "vmstat_corrupt_row_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString(content)
	tmpFile.Close()

	parser := GetNativeParser("native:vmstat")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// 2 valid rows
	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 valid points, got %d", len(resp.XAxis.Data))
	}
	if resp.XAxis.Data[0] != "2026-09-16 10:00:00" {
		t.Errorf("expected point 0 '2026-09-16 10:00:00', got '%s'", resp.XAxis.Data[0])
	}
	// Row 3 should be 10:00:01, NOT 12:00:00!
	if resp.XAxis.Data[1] != "2026-09-16 10:00:01" {
		t.Errorf("BUG: invalid row corrupted tracker time! expected '2026-09-16 10:00:01', got '%s'", resp.XAxis.Data[1])
	}
}

// Test 19: vmstat authoritative date prioritized over filesystem mod time
func TestRegression_Vmstat_AuthoritativeDate_PrioritizedOverModTime(t *testing.T) {
	content := `[ date: 2026-09-16 10:00:00 ]
procs -----------memory---------- ---swap-- -----io---- -system-- ------cpu-----
 r  b   swpd   free   buff  cache   si   so    bi    bo   in   cs us sy id wa st
 1  0      0 100000  50000 200000    0    0     1     2  100  200  5  2 93  0  0
`
	tmpFile, err := os.CreateTemp("", "vmstat_modtime_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString(content)
	tmpFile.Close()

	// Set file ModTime to year 2020
	oldTime := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	os.Chtimes(tmpFile.Name(), oldTime, oldTime)

	parser := GetNativeParser("native:vmstat")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 1 {
		t.Fatalf("expected 1 point, got %d", len(resp.XAxis.Data))
	}
	if resp.XAxis.Data[0] != "2026-09-16 10:00:00" {
		t.Errorf("expected date from file '2026-09-16 10:00:00', got '%s'", resp.XAxis.Data[0])
	}
}

// Test 20: vmstat >512KiB mixed fixture with -t rows first then external marker + non-t rows later
func TestRegression_Vmstat_Mixed_Over512KiB_SequentialFallback(t *testing.T) {
	tmpFile, err := os.CreateTemp("", "vmstat_mixed_512k_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())

	writer := bufio.NewWriterSize(tmpFile, 64*1024)
	writer.WriteString("procs -----------memory---------- ---swap-- -----io---- -system-- ------cpu----- -----timestamp-----\n")

	// First 520 KiB: data rows with full inline timestamps
	lineFormat := " 1  0      0 100000  50000 200000    0    0     1     2  100  200  5  2 93  0  0 2026-09-16 10:00:%02d\n"
	bytesWritten := 0
	sec := 0
	for bytesWritten < 525*1024 {
		line := fmt.Sprintf(lineFormat, sec%60)
		writer.WriteString(line)
		bytesWritten += len(line)
		sec++
	}

	// Later section (>512KiB): external marker + non-t rows (without inline timestamp)
	writer.WriteString("[ date: 2026-09-16 11:00:00 ]\n")
	writer.WriteString(" 2  0      0 100000  50000 200000    0    0     1     2  100  200  5  2 93  0  0 1\n")
	writer.WriteString(" 3  0      0 100000  50000 200000    0    0     1     2  100  200  5  2 93  0  0 2\n")
	writer.Flush()
	tmpFile.Close()

	// Set small chunk threshold so that if parallelized, it would chunk at 64KB
	SetTestChunkSizeOverride(64 * 1024)
	t.Cleanup(ResetTestChunkSizeOverride)

	parser := GetNativeParser("native:vmstat")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// Must have parsed all lines including the trailing non-t lines without panic or dropping samples
	if len(resp.XAxis.Data) < 2 {
		t.Fatalf("expected at least 2 points, got %d", len(resp.XAxis.Data))
	}
	lastIdx := len(resp.XAxis.Data) - 1
	if !strings.HasPrefix(resp.XAxis.Data[lastIdx], "2026-09-16 11:00:") {
		t.Errorf("expected last sample time under 2026-09-16 11:00:xx, got '%s'", resp.XAxis.Data[lastIdx])
	}
}

// Test 21: vmstat time-only-after-dated block and invalid date rejection
func TestRegression_Vmstat_TimeOnlyAfterDatedBlock_SequentialFallback(t *testing.T) {
	content := `procs -----------memory---------- ---swap-- -----io---- -system-- ------cpu----- -----timestamp-----
 1  0      0 100000  50000 200000    0    0     1     2  100  200  5  2 93  0  0 2026-09-16 10:00:00
 2  0      0 100000  50000 200000    0    0     1     2  100  200  5  2 93  0  0 10:00:01
 3  0      0 100000  50000 200000    0    0     1     2  100  200  5  2 93  0  0 2026-02-30 10:00:02
 4  0      0 100000  50000 200000    0    0     1     2  100  200  5  2 93  0  0 10:00:03
`
	tmpFile, err := os.CreateTemp("", "vmstat_timeonly_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString(content)
	tmpFile.Close()

	parser := GetNativeParser("native:vmstat")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	// First row 2026-09-16 is authoritative; invalid 2026-02-30 must not become authoritative date
	if len(resp.XAxis.Data) == 0 {
		t.Fatalf("expected points, got 0")
	}
	for i, ts := range resp.XAxis.Data {
		if !strings.HasPrefix(ts, "2026-09-16") {
			t.Errorf("point [%d] expected date 2026-09-16, got '%s'", i, ts)
		}
	}
}

// Test 22: End-to-end iostat date gap + midnight wrap
func TestRegression_Iostat_DateGap_MidnightWrap(t *testing.T) {
	content := `Linux 5.15.0 (node-1) 	09/16/2026 	_x86_64_	(4 CPU)

09/16/2026 11:59:00 PM
avg-cpu:  %user   %nice %system %iowait  %steal   %idle
           1.00    0.00    1.00    0.50    0.00   97.50

Device             tps    kB_read/s    kB_wrtn/s    kB_read    kB_wrtn
sda               1.00         0.00         4.00          0          4

09/20/2026 12:00:00 AM
avg-cpu:  %user   %nice %system %iowait  %steal   %idle
           2.00    0.00    2.00    1.00    0.00   95.00

Device             tps    kB_read/s    kB_wrtn/s    kB_read    kB_wrtn
sda               2.00         0.00         8.00          0          8
`
	tmpFile, err := os.CreateTemp("", "iostat_gap_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString(content)
	tmpFile.Close()

	parser := GetNativeParser("native:iostat")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 points, got %d", len(resp.XAxis.Data))
	}
	if resp.XAxis.Data[0] != "2026-09-16 23:59:00" {
		t.Errorf("point 0 expected '2026-09-16 23:59:00', got '%s'", resp.XAxis.Data[0])
	}
	if resp.XAxis.Data[1] != "2026-09-20 00:00:00" {
		t.Errorf("point 1 expected '2026-09-20 00:00:00', got '%s'", resp.XAxis.Data[1])
	}
}

// Test 23: End-to-end mpstat date gap + midnight wrap
func TestRegression_Mpstat_DateGap_MidnightWrap(t *testing.T) {
	content := `Linux 5.15.0 (node-1) 	09/16/2026 	_x86_64_	(4 CPU)

11:59:00 PM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
11:59:00 PM  all    2.00    0.00    1.00    0.50    0.00    0.00    0.00    0.00    0.00   96.50

Linux 5.15.0 (node-1) 	09/20/2026 	_x86_64_	(4 CPU)

12:00:00 AM  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle
12:00:00 AM  all    3.00    0.00    2.00    1.00    0.00    0.00    0.00    0.00    0.00   94.00
`
	tmpFile, err := os.CreateTemp("", "mpstat_gap_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString(content)
	tmpFile.Close()

	parser := GetNativeParser("native:mpstat")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 points, got %d", len(resp.XAxis.Data))
	}
	if resp.XAxis.Data[0] != "2026-09-16 23:59:00" {
		t.Errorf("point 0 expected '2026-09-16 23:59:00', got '%s'", resp.XAxis.Data[0])
	}
	if resp.XAxis.Data[1] != "2026-09-20 00:00:00" {
		t.Errorf("point 1 expected '2026-09-20 00:00:00', got '%s'", resp.XAxis.Data[1])
	}
}

// Test 24: End-to-end sar dev date gap + midnight wrap
func TestRegression_SarDev_DateGap_MidnightWrap(t *testing.T) {
	content := `Linux 5.15.0 (node-1) 	09/16/2026 	_x86_64_	(4 CPU)

11:59:00 PM     IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil
11:59:00 PM      eth0     10.00     10.00      1.00      1.00      0.00      0.00      0.00      0.01

Linux 5.15.0 (node-1) 	09/20/2026 	_x86_64_	(4 CPU)

12:00:00 AM     IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil
12:00:00 AM      eth0     20.00     20.00      2.00      2.00      0.00      0.00      0.00      0.02
`
	tmpFile, err := os.CreateTemp("", "sardev_gap_*.log")
	if err != nil {
		t.Fatalf("create temp failed: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.WriteString(content)
	tmpFile.Close()

	parser := GetNativeParser("native:sar_dev")
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: tmpFile.Name(),
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 2 {
		t.Fatalf("expected 2 points, got %d", len(resp.XAxis.Data))
	}
	if resp.XAxis.Data[0] != "2026-09-16 23:59:00" {
		t.Errorf("point 0 expected '2026-09-16 23:59:00', got '%s'", resp.XAxis.Data[0])
	}
	if resp.XAxis.Data[1] != "2026-09-20 00:00:00" {
		t.Errorf("point 1 expected '2026-09-20 00:00:00', got '%s'", resp.XAxis.Data[1])
	}
}
