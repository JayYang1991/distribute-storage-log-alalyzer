package worker

import (
	"context"
	"errors"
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

func assertSelectedRawSamples(t *testing.T, reference, actual *model.ChartDataResponse) {
	t.Helper()
	indices := map[string]int{}
	for i, ts := range reference.XAxis.Data {
		indices[ts] = i
	}
	series := map[string]model.ChartSeries{}
	for _, s := range reference.Series {
		series[s.Target+"\x00"+s.Metric] = s
	}
	if actual.TotalPoints != reference.TotalPoints {
		t.Fatalf("raw count: %d, want %d", actual.TotalPoints, reference.TotalPoints)
	}
	if len(actual.Series) != len(reference.Series) {
		t.Fatalf("series count: %d, want %d", len(actual.Series), len(reference.Series))
	}
	for _, s := range actual.Series {
		ref, ok := series[s.Target+"\x00"+s.Metric]
		if !ok {
			t.Fatalf("unknown series %s/%s", s.Target, s.Metric)
		}
		if len(s.Data) != len(actual.XAxis.Data) || len(s.LineNumbers) != len(s.Data) {
			t.Fatalf("unaligned series %s/%s", s.Target, s.Metric)
		}
		for i, ts := range actual.XAxis.Data {
			j, ok := indices[ts]
			if !ok {
				t.Fatalf("invented timestamp %s", ts)
			}
			if math.IsNaN(s.Data[i]) || math.IsInf(s.Data[i], 0) || math.Abs(s.Data[i]-ref.Data[j]) > 1e-4 {
				t.Fatalf("%s/%s at %s = %v, want %v", s.Target, s.Metric, ts, s.Data[i], ref.Data[j])
			}
			if s.LineNumbers[i] > 0 && ref.LineNumbers[j] != s.LineNumbers[i] {
				t.Fatalf("%s/%s at %s line %d, want %d", s.Target, s.Metric, ts, s.LineNumbers[i], ref.LineNumbers[j])
			}
		}
	}
}

func TestStreaming_SelectedOrdinaryValuesBeyond64Samples(t *testing.T) {
	var b strings.Builder
	b.WriteString("Linux host 09/16/2026\nDevice r/s w/s %util\n")
	base := time.Date(2026, 9, 16, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 400; i++ {
		fmt.Fprintf(&b, "Time: %s\nsda %.2f 1 %.2f\nsdb 1 1 %d\n", base.Add(time.Duration(i)*time.Second).Format("15:04:05"), 1+float64(i)/100, 2+float64(i)/100, map[bool]int{true: 100, false: 10}[i == 211])
	}
	file := filepath.Join(t.TempDir(), "iostat.log")
	if err := os.WriteFile(file, []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	parser := GetNativeParser("native:iostat")
	ref, err := parser.ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, MaxPoints: 10000})
	if err != nil {
		t.Fatal(err)
	}
	for _, workers := range []int{1, 4} {
		actual, err := parser.ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, ForceStreaming: true, BucketCount: 1, MaxPoints: 30, ChunkSizeBytes: 128, MaxWorkers: workers})
		if err != nil {
			t.Fatal(err)
		}
		assertSelectedRawSamples(t, ref, actual)
		found := false
		for _, ts := range actual.XAxis.Data {
			if ts == "2026-09-16 10:03:31" {
				found = true
			}
		}
		if !found {
			t.Fatal("other target peak was lost")
		}
		expectedWorkers := min(workers, runtime.NumCPU())
		if !strings.Contains(actual.Resolution, fmt.Sprintf("%d核", expectedWorkers)) {
			t.Fatalf("requested up to %d workers on %d CPUs, expected %d: %s", workers, runtime.NumCPU(), expectedWorkers, actual.Resolution)
		}
	}
}

func TestStreaming_ChunkContextAndReorderedHeaders(t *testing.T) {
	for _, engine := range []string{"iostat", "mpstat", "sar_dev", "meminfo"} {
		t.Run(engine, func(t *testing.T) {
			var b strings.Builder
			b.WriteString("Linux host 09/16/2026\n")
			if engine == "meminfo" {
				b.WriteString("timestamp MemTotal MemFree MemAvailable\n")
			}
			// Distinct samples carry date and column changes before the later cuts.
			// Headers are deliberately not repeated in the subsequent chunks.
			for i := 0; i < 24; i++ {
				sampleTime := time.Date(2026, 9, 16, 20, 0, 0, 0, time.UTC).Add(time.Duration(i) * time.Hour)
				if i >= 6 {
					sampleTime = time.Date(2026, 9, 20, 2, 0, 0, 0, time.UTC).Add(time.Duration(i-6) * time.Hour)
				}
				stamp := sampleTime.Format("2006-01-02 15:04:05")
				switch engine {
				case "iostat":
					if i == 0 {
						b.WriteString("Device r/s w/s %util\n")
					}
					if i == 6 {
						b.WriteString("Device %util w/s r/s\n")
					}
					fmt.Fprintf(&b, "Time: %s\n", stamp)
					if i < 6 {
						fmt.Fprintf(&b, "sda %d 2 70\n", i+1)
					} else {
						fmt.Fprintf(&b, "sda 70 2 %d\n", i+1)
					}
				case "mpstat":
					if i == 0 {
						b.WriteString("10:00:00 CPU %usr %sys %idle\n")
					}
					if i == 6 {
						b.WriteString("10:00:00 CPU %idle %sys %usr\n")
					}
					if i < 6 {
						fmt.Fprintf(&b, "%s all %d 2 70\n", stamp, i+1)
					} else {
						fmt.Fprintf(&b, "%s all 70 2 %d\n", stamp, i+1)
					}
				case "sar_dev":
					if i == 0 {
						b.WriteString("10:00:00 IFACE rxpck/s txpck/s rxkB/s txkB/s\n")
					}
					if i == 6 {
						b.WriteString("10:00:00 IFACE txpck/s rxpck/s txkB/s rxkB/s\n")
					}
					// Headers include one clock field, so use the normal time-only data form.
					if i == 6 {
						b.WriteString("Linux host 09/20/2026\n")
					}
					clock := fmt.Sprintf("%02d:00:00", (20+i)%24)
					if i < 6 {
						fmt.Fprintf(&b, "%s eth0 %d 2 3 4\n", clock, i+1)
					} else {
						fmt.Fprintf(&b, "%s eth0 2 %d 4 3\n", clock, i+1)
					}
				case "meminfo":
					if i == 6 {
						b.WriteString("timestamp MemAvailable MemFree MemTotal\n")
					}
					if i < 6 {
						fmt.Fprintf(&b, "%s 1048576 1024 %d\n", stamp, 8192+i*1024)
					} else {
						fmt.Fprintf(&b, "%s %d 1024 1048576\n", stamp, 8192+i*1024)
					}
				}
				b.WriteString(strings.Repeat("# padding\n", 30))
			}
			file := filepath.Join(t.TempDir(), engine+".log")
			if err := os.WriteFile(file, []byte(b.String()), 0600); err != nil {
				t.Fatal(err)
			}
			parser := GetNativeParser("native:" + engine)
			ref, err := parser.ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, MaxPoints: 10000})
			if err != nil {
				t.Fatal(err)
			}
			actual, err := parser.ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, ForceStreaming: true, ChunkSizeBytes: 128, MaxWorkers: 4, MaxPoints: 10000})
			if err != nil {
				t.Fatal(err)
			}
			assertSelectedRawSamples(t, ref, actual)
			// Exercise four actual metadata chunks even on a single-core host.
			// The production planner intentionally caps concurrency by CPU count;
			// explicit ranges keep cross-boundary state coverage independent of it.
			size := int64(b.Len())
			offsets := []int64{0, size / 4, 2 * (size / 4), 3 * (size / 4)}
			startLines := ComputeChunkStartLines(file, offsets)
			ranges := make([]FileChunkRange, 4)
			for i, start := range offsets {
				end := size
				if i+1 < len(offsets) {
					end = offsets[i+1]
				}
				ranges[i] = FileChunkRange{Index: i, StartOffset: start, EndOffset: end, StartLine: startLines[i]}
			}
			states, _, _, err := scanChartChunkStates(context.Background(), file, ranges, engine, "2001-01-01")
			if err != nil {
				t.Fatal(err)
			}
			if len(states) != 4 {
				t.Fatalf("expected four explicit metadata chunks, got %d", len(states))
			}
			wantHeader := map[string]string{
				"iostat":  "Device %util w/s r/s",
				"mpstat":  "10:00:00 CPU %idle %sys %usr",
				"sar_dev": "10:00:00 IFACE txpck/s rxpck/s txkB/s rxkB/s",
				"meminfo": "MemAvailable MemFree MemTotal",
			}[engine]
			for i := 2; i < len(states); i++ {
				if states[i].date != "2026-09-20" || strings.Join(states[i].header, " ") != wantHeader {
					t.Fatalf("chunk %d lost inherited date/columns: %+v, want 2026-09-20 and %q", i, states[i], wantHeader)
				}
			}
		})
	}
}

func TestStreaming_MeminfoCompactClockAndWindow(t *testing.T) {
	file := filepath.Join(t.TempDir(), "meminfo.log")
	content := "timestamp MemTotal MemAvailable MemFree\n20260916235959 1048576 524288 1024\n00:00:00 1048576 262144 1024\n00:00:01 1048576 131072 1024\n00:00:02 1048576 65536 1024\n"
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	parser := GetNativeParser("native:meminfo")
	actual, err := parser.ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, ForceStreaming: true, ChunkSizeBytes: 16, MaxWorkers: 4, StartTime: "2026-09-17 00:00:00", EndTime: "2026-09-17 00:00:01"})
	if err != nil {
		t.Fatal(err)
	}
	if actual.TotalPoints != 2 || actual.StartTime != "2026-09-17 00:00:00" || actual.EndTime != "2026-09-17 00:00:01" {
		t.Fatalf("window/date inheritance: count=%d %s .. %s", actual.TotalPoints, actual.StartTime, actual.EndTime)
	}
}

func TestStreaming_IostatRawMeansAndLateDeviceDenominator(t *testing.T) {
	file := filepath.Join(t.TempDir(), "iostat.log")
	content := "Linux host 09/16/2026\nDevice r_await w_await %util\nTime: 10:00:00\nsda 100 0 0\nTime: 10:00:01\nsda 0 100 100\nsdb 3 5 90\nTime: 10:00:02\nsda 0 0 0\n"
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	parser := GetNativeParser("native:iostat")
	ref, err := parser.ParseStream(context.Background(), NativeParseContext{TargetFilePath: file})
	if err != nil {
		t.Fatal(err)
	}
	actual, err := parser.ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, ForceStreaming: true, BucketCount: 1, ChunkSizeBytes: 32, MaxWorkers: 4})
	if err != nil {
		t.Fatal(err)
	}
	assertSelectedRawSamples(t, ref, actual)
	for _, want := range ref.Heatmap.DeviceSummaries {
		for _, got := range actual.Heatmap.DeviceSummaries {
			if got.Device == want.Device && (math.Abs(got.AvgUtil-want.AvgUtil) > 1e-4 || math.Abs(got.AvgReadAwait-want.AvgReadAwait) > 1e-4 || math.Abs(got.AvgWriteAwait-want.AvgWriteAwait) > 1e-4) {
				t.Fatalf("device mean mismatch: got %+v want %+v", got, want)
			}
		}
	}
}

func TestStreaming_InterruptsWideTopologyAndIRQReordering(t *testing.T) {
	var b strings.Builder
	for sample := 0; sample < 6; sample++ {
		fmt.Fprintf(&b, "[2026-09-16 10:00:0%d]\n", sample)
		if sample == 0 {
			for cpu := 0; cpu < 80; cpu++ {
				fmt.Fprintf(&b, " CPU%d", cpu*2)
			}
			b.WriteByte('\n')
		}
		for row := 0; row < 2; row++ {
			irq := row
			if sample%2 == 1 {
				irq = 1 - row
			}
			fmt.Fprintf(&b, "%d:", irq)
			for cpu := 0; cpu < 80; cpu++ {
				fmt.Fprintf(&b, " %d", 1000+sample*(cpu+1)*(irq+1))
			}
			b.WriteString(" PCI-MSI eth0\n")
		}
	}
	file := filepath.Join(t.TempDir(), "interrupts.log")
	if err := os.WriteFile(file, []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	parser := GetNativeParser("native:interrupts")
	ref, err := parser.ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, MaxPoints: 10000})
	if err != nil {
		t.Fatal(err)
	}
	actual, err := parser.ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, ForceStreaming: true, ChunkSizeBytes: 256, MaxWorkers: 4, MaxPoints: 10000})
	if err != nil {
		t.Fatal(err)
	}
	assertSelectedRawSamples(t, ref, actual)
}

func TestStreaming_InterruptsPredecessorLargerThanOneMiB(t *testing.T) {
	var b strings.Builder
	b.WriteString("[2026-09-16 10:00:00]\n CPU0 CPU4\n0: 10 20 PCI-MSI eth0\n")
	b.WriteString(strings.Repeat("# snapshot padding\n", 70000))
	offset := int64(b.Len())
	b.WriteString("[2026-09-16 10:00:01]\n0: 15 30 PCI-MSI eth0\n")
	file := filepath.Join(t.TempDir(), "interrupts.log")
	if err := os.WriteFile(file, []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	items, _, ts, ids, err := probePrecedingSnapshot(context.Background(), file, offset, "2026-09-16", []int{0, 4})
	if err != nil {
		t.Fatal(err)
	}
	if ts != "2026-09-16 10:00:00" || len(items) != 1 || len(ids) != 2 || items[0].getCPUCount(1) != 20 {
		t.Fatalf("incomplete predecessor: ts=%s items=%+v ids=%v", ts, items, ids)
	}
}

func TestStreaming_VmstatLateStatefulClockFallsBack(t *testing.T) {
	var b strings.Builder
	row := "1 0 0 1024 2048 4096 0 0 1 2 3 4 10 5 80 5 0"
	for i := 0; i < 40; i++ {
		if i == 30 {
			b.WriteString(row + " 10:00:30\n")
		} else {
			fmt.Fprintf(&b, "%s 2026-09-16 10:00:%02d\n", row, i)
		}
	}
	file := filepath.Join(t.TempDir(), "vmstat.log")
	if err := os.WriteFile(file, []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	parser := GetNativeParser("native:vmstat")
	ref, err := parser.ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, ForceStreaming: true, MaxWorkers: 1})
	if err != nil {
		t.Fatal(err)
	}
	actual, err := parser.ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, ForceStreaming: true, MaxWorkers: 4, ChunkSizeBytes: 128})
	if err != nil {
		t.Fatal(err)
	}
	assertSelectedRawSamples(t, ref, actual)
	if !strings.Contains(actual.Resolution, "1核") {
		t.Fatalf("stateful clock was parsed in independent chunks: %s", actual.Resolution)
	}
}

func TestStreaming_SarDevFullDateUsesRelativeColumns(t *testing.T) {
	file := filepath.Join(t.TempDir(), "sar_dev.log")
	content := "Linux host 09/16/2026\n10:00:00 IFACE rxpck/s txpck/s rxkB/s txkB/s\n2026-09-16 10:00:00 eth0 1 2 3 4\n2026-09-16 10:00:01 eth0 5 6 7 8\n"
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	actual, err := GetNativeParser("native:sar_dev").ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, ForceStreaming: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(actual.XAxis.Data) != 2 {
		t.Fatalf("wrong times: %v", actual.XAxis.Data)
	}
	found := false
	for _, series := range actual.Series {
		if series.Target == "eth0" && series.Metric == "rxkB/s" {
			found = true
			if series.Data[0] != 3 || series.Data[1] != 7 {
				t.Fatalf("wrong data: %v", series.Data)
			}
		}
	}
	if !found {
		t.Fatal("missing interface metric")
	}
}

func TestStreaming_MpstatSummaryUsesSystemColumn(t *testing.T) {
	content := "Linux host 09/16/2026\n10:00:00 CPU %usr %nice %sys %iowait %irq %soft %steal %guest %gnice %idle\n10:00:00 0 10 1 30 0 0 0 0 0 0 59\n10:00:00 1 8 2 10 0 0 0 0 0 0 80\n10:00:01 0 20 2 40 0 0 0 0 0 0 38\n10:00:01 1 8 2 10 0 0 0 0 0 0 80\n"
	file := filepath.Join(t.TempDir(), "mpstat.log")
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	actual, err := GetNativeParser("native:mpstat").ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, ForceStreaming: true})
	if err != nil {
		t.Fatal(err)
	}
	if actual.Heatmap == nil {
		t.Fatal("missing heatmap")
	}
	for _, core := range actual.Heatmap.CoreSummaries {
		if core.Core == "cpu0" {
			if core.AvgSys != 35 || core.PeakSys != 40 || core.AvgUsr != 15 {
				t.Fatalf("system stats mapped to another column: %+v", core)
			}
			return
		}
	}
	t.Fatal("missing cpu0 summary")
}

func TestStreaming_EmptySnapshotsDoNotInflateRawCount(t *testing.T) {
	for _, engine := range []string{"iostat", "mpstat", "sar_dev", "buddyinfo"} {
		t.Run(engine, func(t *testing.T) {
			var content string
			switch engine {
			case "iostat":
				content = "Linux host 09/16/2026\nDevice r/s w/s %util\nTime: 10:00:00\nsda 1 2 3\nTime: 10:00:01\nsda bad bad bad\nTime: 10:00:02\nsda 4 5 6\n"
			case "mpstat":
				content = "Linux host 09/16/2026\n10:00:00 CPU %usr %sys %idle\n10:00:00 0 1 2 97\n10:00:01 0 bad bad bad\n10:00:02 0 2 3 95\n"
			case "sar_dev":
				content = "Linux host 09/16/2026\n10:00:00 IFACE rxpck/s txpck/s rxkB/s txkB/s\n10:00:00 eth0 1 2 3 4\n10:00:01 eth0 bad bad bad bad\n10:00:02 eth0 2 3 4 5\n"
			case "buddyinfo":
				content = "[2026-09-16 10:00:00]\nNode 0, zone Normal 1 2 3\n[2026-09-16 10:00:01]\nNode 0, zone Normal bad bad bad\n[2026-09-16 10:00:02]\nNode 0, zone Normal 2 3 4\n"
			}
			file := filepath.Join(t.TempDir(), engine+".log")
			if err := os.WriteFile(file, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			actual, err := GetNativeParser("native:"+engine).ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, ForceStreaming: true})
			if err != nil {
				t.Fatal(err)
			}
			if actual.TotalPoints != 2 {
				t.Fatalf("counted rejected sample: %d", actual.TotalPoints)
			}
		})
	}
}

func TestStreaming_MpstatLateCoreMeanIncludesMissingSlots(t *testing.T) {
	content := "Linux host 09/16/2026\n10:00:00 CPU %usr %sys %idle\n10:00:00 0 10 20 70\n10:00:01 0 10 20 70\n10:00:01 1 5 10 85\n"
	file := filepath.Join(t.TempDir(), "mpstat.log")
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	actual, err := GetNativeParser("native:mpstat").ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, ForceStreaming: true})
	if err != nil {
		t.Fatal(err)
	}
	for _, core := range actual.Heatmap.CoreSummaries {
		if core.Core == "cpu1" {
			if core.AvgSys != 5 || core.AvgUtil != 7.5 {
				t.Fatalf("late core changed full-window means: %+v", core)
			}
			return
		}
	}
	t.Fatal("missing late CPU")
}

func TestStreaming_IpcsWindowResetsExcludedSampleTotals(t *testing.T) {
	content := "[2026-09-16 10:00:00]\n------ Shared Memory Segments --------\nkey shmid owner perms bytes nattch status\n0x1 1 alice 600 1048576 1\n[2026-09-16 10:00:01]\n------ Shared Memory Segments --------\nkey shmid owner perms bytes nattch status\n0x2 2 alice 600 2097152 2\n[2026-09-16 10:00:02]\n------ Shared Memory Segments --------\nkey shmid owner perms bytes nattch status\n0x3 3 alice 600 4194304 4\n"
	file := filepath.Join(t.TempDir(), "ipcs.log")
	if err := os.WriteFile(file, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	parser := GetNativeParser("native:ipcs")
	options := NativeParseContext{TargetFilePath: file, StartTime: "2026-09-16 10:00:01", EndTime: "2026-09-16 10:00:01"}
	ref, err := parser.ParseStream(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	options.ForceStreaming = true
	actual, err := parser.ParseStream(context.Background(), options)
	if err != nil {
		t.Fatal(err)
	}
	assertSelectedRawSamples(t, ref, actual)
	if actual.TotalPoints != 1 {
		t.Fatalf("wrong window sample count %d", actual.TotalPoints)
	}
}

func TestStreaming_SnapshotCardinalityBudgetBeforeFlush(t *testing.T) {
	fixtures := map[string]string{
		"ipcs":       "[2026-09-16 10:00:00]\n------ Shared Memory Segments --------\nkey shmid owner perms bytes nattch status\n0x1 1 alice 600 1048576 1\n0x2 2 bob 600 1048576 1\n",
		"interrupts": "[2026-09-16 10:00:00]\n CPU0 CPU1\n0: 1 2 PCI-MSI eth0\n1: 3 4 PCI-MSI eth1\n2: 5 6 PCI-MSI eth2\n",
	}
	for engine, content := range fixtures {
		t.Run(engine, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), engine+".log")
			if err := os.WriteFile(file, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
			_, err := GetNativeParser("native:"+engine).ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, ForceStreaming: true, MaxTargets: 3})
			if !errors.Is(err, ErrResourceBudgetExceeded) {
				t.Fatalf("unbounded first snapshot: %v", err)
			}
		})
	}
}

func TestStreaming_IpcsOwnerBudgetTracksRetainedStorage(t *testing.T) {
	var b strings.Builder
	start := time.Date(2026, 9, 16, 10, 0, 0, 0, time.UTC)
	for i := 0; i < 10000; i++ {
		fmt.Fprintf(&b, "[%s]\n------ Shared Memory Segments --------\n0x1 1 alice 600 1048576 1\n", start.Add(time.Duration(i)*time.Second).Format("2006-01-02 15:04:05"))
	}
	file := filepath.Join(t.TempDir(), "ipcs.log")
	if err := os.WriteFile(file, []byte(b.String()), 0600); err != nil {
		t.Fatal(err)
	}
	result, err := GetNativeParser("native:ipcs").ParseStream(context.Background(), NativeParseContext{TargetFilePath: file, ForceStreaming: true, MaxPoints: 500, MaxMemoryBudget: 5 * 1024 * 1024})
	if err != nil {
		t.Fatalf("reused snapshot storage was charged repeatedly: %v", err)
	}
	if result.TotalPoints != 10000 {
		t.Fatalf("lost samples: %d", result.TotalPoints)
	}
}
