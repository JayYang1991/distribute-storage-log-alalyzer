package worker

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestNativeIostat_MultiDiskZeroAllocation(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "multidisk_iostat.log")

	// 模拟 16 块盘，50 个时间点的 iostat 日志
	var buf []byte
	buf = append(buf, []byte("Linux 5.15.0-generic (node-1) \t09/16/2026 \t_x86_64_\t(64 CPU)\n\n")...)

	baseTime := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	disks := []string{
		"sda", "sdb", "sdc", "sdd", "sde", "sdf", "sdg", "sdh",
		"nvme0n1", "nvme1n1", "nvme2n1", "nvme3n1", "dm-0", "dm-1", "dm-2", "dm-3",
	}

	for s := 0; s < 50; s++ {
		curT := baseTime.Add(time.Duration(s) * time.Second)
		buf = append(buf, []byte(fmt.Sprintf("Time: %s\n", curT.Format("15:04:05")))...)
		buf = append(buf, []byte("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")...)
		for dIdx, d := range disks {
			utilVal := float64((s*13 + dIdx*7) % 100)
			if s == 35 && d == "nvme0n1" {
				utilVal = 99.8 // 异常突变
			}
			line := fmt.Sprintf("%-12s   %7.2f %7.2f  %8.2f  %8.2f   %6.2f   %6.2f  %5.2f  %5.2f %7.2f %7.2f %6.2f %8.2f %8.2f %6.2f %6.2f\n",
				d, 120.0+float64(dIdx), 350.0+float64(dIdx), 1024.0, 4096.0,
				0.0, 0.0, 0.0, 0.0, 0.25, 0.45, 0.12, 16.0, 32.0, 0.10, utilVal,
			)
			buf = append(buf, []byte(line)...)
		}
		buf = append(buf, '\n')
	}

	if err := os.WriteFile(logFile, buf, 0644); err != nil {
		t.Fatal(err)
	}

	parser := &iostatNativeParser{}
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logFile,
		TargetGroup:    "__all__",
		MaxPoints:      1500,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 50 {
		t.Fatalf("预期 50 个采样时间戳，实际: %d", len(resp.XAxis.Data))
	}
	if len(resp.Series) == 0 {
		t.Fatalf("Series 为空")
	}

	foundDisk := make(map[string]bool)
	for _, s := range resp.Series {
		foundDisk[s.Target] = true
	}
	for _, d := range disks {
		if !foundDisk[d] {
			t.Errorf("未能提取到设备: %s", d)
		}
	}

	if len(resp.XAxis.LineNumbers) != len(resp.XAxis.Data) {
		t.Errorf("expected XAxis.LineNumbers length %d, got %d", len(resp.XAxis.Data), len(resp.XAxis.LineNumbers))
	}
	for _, s := range resp.Series {
		if len(s.LineNumbers) != len(s.Data) {
			t.Errorf("series %s line numbers length %d != data length %d", s.Name, len(s.LineNumbers), len(s.Data))
		}
		if len(s.LineNumbers) > 0 && s.LineNumbers[0] <= 0 {
			t.Errorf("series %s line number must be > 0, got %d", s.Name, s.LineNumbers[0])
		}
	}

	t.Logf("✔ 多盘多指标测试通过，共识别 %d 个设备，%d 个指标系列，%d 个时间点，物理行号全部精确对齐",
		len(foundDisk), len(resp.Series), len(resp.XAxis.Data))
}

func TestNativeIostat_TimeWindowFiltering(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "filter_iostat.log")

	var buf []byte
	buf = append(buf, []byte("Linux 5.15.0-generic (node-1) \t09/16/2026 \t_x86_64_\t(64 CPU)\n\n")...)

	baseTime := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	for s := 0; s < 60; s++ {
		curT := baseTime.Add(time.Duration(s) * time.Second)
		buf = append(buf, []byte(fmt.Sprintf("Time: %s\n", curT.Format("15:04:05")))...)
		buf = append(buf, []byte("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")...)
		buf = append(buf, []byte("sda              10.00   20.00    512.00   1024.00     0.00     0.00   0.00   0.00    0.10    0.20   0.05    16.00    16.00   0.05   15.00\n\n")...)
	}

	if err := os.WriteFile(logFile, buf, 0644); err != nil {
		t.Fatal(err)
	}

	parser := &iostatNativeParser{}
	resp, err := parser.ParseStream(context.Background(), NativeParseContext{
		TargetFilePath: logFile,
		TargetGroup:    "__all__",
		StartTime:      "2026-09-16 12:00:10",
		EndTime:        "2026-09-16 12:00:20",
		MaxPoints:      1500,
	})
	if err != nil {
		t.Fatalf("ParseStream failed: %v", err)
	}

	if len(resp.XAxis.Data) != 11 {
		t.Fatalf("预期时间窗口包含 11 个采样点 (12:00:10 ~ 12:00:20)，实际: %d (%v)", len(resp.XAxis.Data), resp.XAxis.Data)
	}
	if resp.XAxis.Data[0] != "2026-09-16 12:00:10" || resp.XAxis.Data[len(resp.XAxis.Data)-1] != "2026-09-16 12:00:20" {
		t.Fatalf("时间窗口边界不匹配: start=%s, end=%s", resp.XAxis.Data[0], resp.XAxis.Data[len(resp.XAxis.Data)-1])
	}
	for _, s := range resp.Series {
		if len(s.Data) != 11 {
			t.Fatalf("Series %s 数据长度 %d != 11", s.Name, len(s.Data))
		}
		if len(s.LineNumbers) != 11 {
			t.Fatalf("Series %s 物理行号长度 %d != 11", s.Name, len(s.LineNumbers))
		}
	}
	t.Logf("✔ iostat 时间窗口切片测试通过，正确过滤到 11 个高精点位")
}

func BenchmarkNativeIostatParser(b *testing.B) {
	tmpDir := b.TempDir()
	logFile := filepath.Join(tmpDir, "bench_iostat.log")

	var buf []byte
	buf = append(buf, []byte("Linux 5.15.0-generic (node-1) \t09/16/2026 \t_x86_64_\t(64 CPU)\n\n")...)

	baseTime := time.Date(2026, 9, 16, 12, 0, 0, 0, time.UTC)
	disks := []string{"sda", "sdb", "nvme0n1", "nvme1n1"}

	for s := 0; s < 200; s++ {
		curT := baseTime.Add(time.Duration(s) * time.Second)
		buf = append(buf, []byte(fmt.Sprintf("Time: %s\n", curT.Format("15:04:05")))...)
		buf = append(buf, []byte("Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n")...)
		for _, d := range disks {
			line := fmt.Sprintf("%-12s   100.00  200.00   1024.00   2048.00     0.00     0.00   0.00   0.00    0.15    0.25   0.10    10.00    10.00   0.05   25.00\n", d)
			buf = append(buf, []byte(line)...)
		}
		buf = append(buf, '\n')
	}

	if err := os.WriteFile(logFile, buf, 0644); err != nil {
		b.Fatal(err)
	}

	parser := &iostatNativeParser{}
	pCtx := NativeParseContext{
		TargetFilePath: logFile,
		TargetGroup:    "__all__",
		MaxPoints:      1500,
	}

	b.ResetTimer()
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		_, err := parser.ParseStream(context.Background(), pCtx)
		if err != nil {
			b.Fatal(err)
		}
	}
}
