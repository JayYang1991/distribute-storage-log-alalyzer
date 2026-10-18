package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"
	"time"
)

// GeneratorMeta 记录生成数据集的统计元数据与 Manifest 清单
type GeneratorMeta struct {
	EngineID         string           `json:"engine_id"`
	FilePath         string           `json:"file_path"`
	FileSizeBytes    int64            `json:"file_size_bytes"`
	RecordCount      int64            `json:"record_count"`
	SampleCount      int64            `json:"sample_count"`
	TargetCount      int              `json:"target_count"`
	StartTime        string           `json:"start_time"`
	EndTime          string           `json:"end_time"`
	HasSpikes        bool             `json:"has_spikes"`
	HasLateTarget    bool             `json:"has_late_target"`
	GenerationTimeMs float64          `json:"generation_time_ms"`
	Manifest         *FixtureManifest `json:"manifest,omitempty"`
}

// GenerateFixture 为指定引擎生成满足真实结构与尺寸要求的测试数据集并构建校验清单
func GenerateFixture(engineID string, targetFilePath string, targetSizeBytes int64, perfVariant string) (*GeneratorMeta, error) {
	if targetSizeBytes <= 0 {
		return nil, fmt.Errorf("targetSizeBytes %d must be positive", targetSizeBytes)
	}

	startTime := time.Now()

	f, err := os.OpenFile(targetFilePath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0644)
	if err != nil {
		return nil, fmt.Errorf("failed to create fixture file %s: %w", targetFilePath, err)
	}
	defer f.Close()

	w := bufio.NewWriterSize(f, 2*1024*1024)

	normID := NormalizeEngineID(engineID)
	var meta *GeneratorMeta
	switch normID {
	case "iostat":
		meta, err = generateIostatFixture(w, targetSizeBytes)
	case "sar_dev":
		meta, err = generateSarDevFixture(w, targetSizeBytes)
	case "vmstat":
		meta, err = generateVmstatFixture(w, targetSizeBytes)
	case "mpstat":
		meta, err = generateMpstatFixture(w, targetSizeBytes)
	case "meminfo":
		meta, err = generateMeminfoFixture(w, targetSizeBytes)
	case "buddyinfo":
		meta, err = generateBuddyinfoFixture(w, targetSizeBytes)
	case "ipcs":
		meta, err = generateIpcsFixture(w, targetSizeBytes)
	case "interrupts":
		meta, err = generateInterruptsFixture(w, targetSizeBytes)
	case "perf":
		meta, err = generatePerfFixture(w, targetSizeBytes, perfVariant)
	case "pump":
		meta, err = generatePumpFixture(w, targetSizeBytes)
	default:
		return nil, fmt.Errorf("unsupported engine for generation: %s", engineID)
	}

	if err != nil {
		return nil, err
	}

	if err := w.Flush(); err != nil {
		return nil, fmt.Errorf("failed to flush fixture buffer: %w", err)
	}

	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("failed to stat fixture: %w", err)
	}
	if fi.Size() < targetSizeBytes {
		return nil, fmt.Errorf("generated file size %d bytes < required %d bytes", fi.Size(), targetSizeBytes)
	}

	meta.EngineID = normID
	meta.FilePath = targetFilePath
	meta.FileSizeBytes = fi.Size()
	meta.GenerationTimeMs = float64(time.Since(startTime).Microseconds()) / 1000.0
	if meta.Manifest != nil {
		meta.Manifest.FileSizeBytes = fi.Size()
	}

	return meta, nil
}

// 1. iostat: Linux iostat -xz
func generateIostatFixture(w *bufio.Writer, targetBytes int64) (*GeneratorMeta, error) {
	baseDisks := []string{
		"sda", "sdb", "sdc", "sdd", "sde", "sdf", "sdg", "sdh",
		"nvme0n1", "nvme1n1", "nvme2n1", "nvme3n1", "dm-0", "dm-1", "dm-2", "dm-3",
	}
	lateDisk := "nvme4n1"

	header := "Linux 5.15.0-generic (node-1) \t09/16/2026 \t_x86_64_\t(64 CPU)\n\n"
	if _, err := w.WriteString(header); err != nil {
		return nil, err
	}

	var bytesWritten int64 = int64(len(header))
	baseTime := time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC)
	var records int64
	var samples int64
	var physicalLine int64 = 2 // header has 2 newlines

	buf := make([]byte, 0, 4096)
	hasLate := false
	hasSpikes := false
	hasEndSpike := false

	estSamples := targetBytes / 2000
	if estSamples < 10 {
		estSamples = 10
	}

	manifest := &FixtureManifest{
		EngineID:           "iostat",
		ExpectedStartTime:  baseTime.Format("2006-01-02 15:04:05"),
		ExpectedLateTarget: lateDisk,
		Sentinels:          make([]Sentinel, 0, 3),
	}

	for bytesWritten < targetBytes {
		curTime := baseTime.Add(time.Duration(samples) * time.Second)
		timeStr := curTime.Format("15:04:05")
		isoTimeStr := curTime.Format("2006-01-02 15:04:05")
		samples++

		buf = buf[:0]
		buf = append(buf, "Time: "...)
		buf = append(buf, timeStr...)
		buf = append(buf, '\n')
		physicalLine++
		buf = append(buf, "Device            r/s     w/s     rkB/s     wkB/s   rrqm/s   wrqm/s  %rrqm  %wrqm r_await w_await aqu-sz rareq-sz wareq-sz  svctm  %util\n"...)
		physicalLine++

		disks := baseDisks
		if targetBytes < 500000 {
			if samples >= 2 {
				disks = append(baseDisks, lateDisk)
				hasLate = true
			}
		} else {
			if samples > estSamples/2 {
				disks = append(baseDisks, lateDisk)
				hasLate = true
			}
		}

		isStartSpike := false
		isMidSpike := false
		isEndSpike := false
		if targetBytes < 500000 {
			isStartSpike = (samples == 1)
			isMidSpike = (samples == 2)
			isEndSpike = (samples == 3 || bytesWritten+4000 >= targetBytes) && !hasEndSpike
		} else {
			isStartSpike = (samples == 3)
			isMidSpike = (samples == estSamples/2)
			isEndSpike = ((targetBytes > 200000 && bytesWritten > targetBytes-100000) || (samples >= estSamples-1)) && !hasEndSpike
		}

		for dIdx, d := range disks {
			records++
			physicalLine++
			r_s := 120.0 + float64(dIdx*10) + float64(samples%50)
			w_s := 350.0 + float64(dIdx*20) + float64(samples%100)
			rkB := 1024.0 + float64(dIdx*128)
			wkB := 4096.0 + float64(dIdx*256)
			r_await := 0.25 + float64(dIdx%5)*0.1
			w_await := 0.45 + float64(dIdx%5)*0.15
			aqu_sz := 0.12 + float64(dIdx%3)*0.05
			utilVal := float64((samples*13 + int64(dIdx*7)) % 85)

			if isStartSpike && d == "nvme0n1" {
				utilVal = 99.8
				r_await = 75.5
				w_await = 120.0
				aqu_sz = 32.5
				hasSpikes = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "first",
					Target:        "nvme0n1",
					Metric:        "util",
					ExpectedValue: 99.8,
					Timestamp:     isoTimeStr,
					LineNumber:    physicalLine,
				})
			} else if isMidSpike && d == "sda" {
				utilVal = 99.8
				r_await = 75.5
				w_await = 120.0
				aqu_sz = 32.5
				hasSpikes = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "middle",
					Target:        "sda",
					Metric:        "util",
					ExpectedValue: 99.8,
					Timestamp:     isoTimeStr,
					LineNumber:    physicalLine,
				})
			} else if isEndSpike && d == "nvme1n1" {
				utilVal = 99.8
				r_await = 75.5
				w_await = 120.0
				aqu_sz = 32.5
				hasSpikes = true
				hasEndSpike = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "end",
					Target:        "nvme1n1",
					Metric:        "util",
					ExpectedValue: 99.8,
					Timestamp:     isoTimeStr,
					LineNumber:    physicalLine,
				})
			}

			line := fmt.Sprintf("%-12s   %7.2f %7.2f  %8.2f  %8.2f   %6.2f   %6.2f  %5.2f  %5.2f %7.2f %7.2f %6.2f %8.2f %8.2f %6.2f %6.2f\n",
				d, r_s, w_s, rkB, wkB, 0.0, 0.0, 0.0, 0.0, r_await, w_await, aqu_sz, 16.0, 32.0, 0.10, utilVal)
			buf = append(buf, line...)
		}
		buf = append(buf, '\n')
		physicalLine++

		n, err := w.Write(buf)
		if err != nil {
			return nil, err
		}
		bytesWritten += int64(n)
	}

	targets := len(baseDisks)
	if hasLate {
		targets++
	}

	actualEndTime := baseTime.Add(time.Duration(samples-1) * time.Second).Format("2006-01-02 15:04:05")
	manifest.ExpectedEndTime = actualEndTime
	manifest.ExpectedSampleCount = samples

	return &GeneratorMeta{
		RecordCount:   records,
		SampleCount:   samples,
		TargetCount:   targets,
		StartTime:     manifest.ExpectedStartTime,
		EndTime:       actualEndTime,
		HasSpikes:     hasSpikes,
		HasLateTarget: hasLate,
		Manifest:      manifest,
	}, nil
}

// 2. sar_dev: 网卡流量
func generateSarDevFixture(w *bufio.Writer, targetBytes int64) (*GeneratorMeta, error) {
	baseIfaces := []string{"lo", "eth0", "eth1", "eth2", "eth3", "ib0", "ib1", "bond0"}
	lateIface := "eth4"

	header := "Linux 5.4.0-80-generic (node-1) \t09/16/2026 \t_x86_64_\t(16 CPU)\n\n"
	if _, err := w.WriteString(header); err != nil {
		return nil, err
	}
	var bytesWritten int64 = int64(len(header))

	baseTime := time.Date(2026, 9, 16, 0, 0, 0, 0, time.UTC)
	var records int64
	var samples int64
	var physicalLine int64 = 2 // header has 2 newlines

	buf := make([]byte, 0, 4096)
	hasLate := false
	hasSpikes := false
	hasEndSpike := false
	estSamples := targetBytes / 1200
	if estSamples < 10 {
		estSamples = 10
	}

	manifest := &FixtureManifest{
		EngineID:           "sar_dev",
		ExpectedStartTime:  baseTime.Format("2006-01-02 15:04:05"),
		ExpectedLateTarget: lateIface,
		Sentinels:          make([]Sentinel, 0, 3),
	}

	for bytesWritten < targetBytes {
		curTime := baseTime.Add(time.Duration(samples) * 5 * time.Second)
		timeStr := curTime.Format("03:04:05 PM")
		isoTimeStr := curTime.Format("2006-01-02 15:04:05")
		samples++

		buf = buf[:0]
		buf = append(buf, timeStr...)
		buf = append(buf, "     IFACE   rxpck/s   txpck/s    rxkB/s    txkB/s   rxcmp/s   txcmp/s  rxmcst/s   %ifutil\n"...)
		physicalLine++

		ifaces := baseIfaces
		if targetBytes < 500000 {
			if samples >= 2 {
				ifaces = append(baseIfaces, lateIface)
				hasLate = true
			}
		} else {
			if samples > estSamples/2 {
				ifaces = append(baseIfaces, lateIface)
				hasLate = true
			}
		}

		isStartSpike := false
		isMidSpike := false
		isEndSpike := false
		if targetBytes < 500000 {
			isStartSpike = (samples == 1)
			isMidSpike = (samples == 2)
			isEndSpike = (samples == 3 || bytesWritten+2500 >= targetBytes) && !hasEndSpike
		} else {
			isStartSpike = (samples == 3)
			isMidSpike = (samples == estSamples/2)
			isEndSpike = ((targetBytes > 200000 && bytesWritten > targetBytes-100000) || (samples >= estSamples-1)) && !hasEndSpike
		}

		for iIdx, iface := range ifaces {
			records++
			physicalLine++
			rxpck := 100.0 + float64(iIdx*50) + float64(samples%40)
			txpck := 200.0 + float64(iIdx*80) + float64(samples%60)
			rxkB := 50.0 + float64(iIdx*120)
			txkB := 120.0 + float64(iIdx*240)
			util := float64((samples*7 + int64(iIdx*11)) % 60)

			if isStartSpike && iface == "eth0" {
				rxkB = 125000.0
				txkB = 250000.0
				util = 98.5
				hasSpikes = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "first",
					Target:        "eth0",
					Metric:        "rxkB/s",
					ExpectedValue: 125000.0,
					Timestamp:     isoTimeStr,
					LineNumber:    physicalLine,
				})
			} else if isMidSpike && iface == "ib0" {
				rxkB = 125000.0
				txkB = 250000.0
				util = 98.5
				hasSpikes = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "middle",
					Target:        "ib0",
					Metric:        "rxkB/s",
					ExpectedValue: 125000.0,
					Timestamp:     isoTimeStr,
					LineNumber:    physicalLine,
				})
			} else if isEndSpike && iface == "eth1" {
				rxkB = 125000.0
				txkB = 250000.0
				util = 98.5
				hasSpikes = true
				hasEndSpike = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "end",
					Target:        "eth1",
					Metric:        "rxkB/s",
					ExpectedValue: 125000.0,
					Timestamp:     isoTimeStr,
					LineNumber:    physicalLine,
				})
			}

			line := fmt.Sprintf("%s      %-6s  %8.2f  %8.2f  %8.2f  %8.2f      0.00      0.00      2.00     %5.2f\n",
				timeStr, iface, rxpck, txpck, rxkB, txkB, util)
			buf = append(buf, line...)
		}
		buf = append(buf, '\n')
		physicalLine++

		n, err := w.Write(buf)
		if err != nil {
			return nil, err
		}
		bytesWritten += int64(n)
	}

	targets := len(baseIfaces)
	if hasLate {
		targets++
	}

	actualEndTime := baseTime.Add(time.Duration(samples-1) * 5 * time.Second).Format("2006-01-02 15:04:05")
	manifest.ExpectedEndTime = actualEndTime
	manifest.ExpectedSampleCount = samples

	return &GeneratorMeta{
		RecordCount:   records,
		SampleCount:   samples,
		TargetCount:   targets,
		StartTime:     manifest.ExpectedStartTime,
		EndTime:       actualEndTime,
		HasSpikes:     hasSpikes,
		HasLateTarget: hasLate,
		Manifest:      manifest,
	}, nil
}

// 3. vmstat: vmstat -t
func generateVmstatFixture(w *bufio.Writer, targetBytes int64) (*GeneratorMeta, error) {
	header := "[ date: 2026-09-16 10:00:00 ]\n" +
		"procs -----------memory---------- ---swap-- -----io---- -system-- -------cpu------- -----timestamp-----\n" +
		" r  b 交换 空闲 缓冲 缓存   si   so    bi    bo   in   cs us sy id wa st gu                 CST\n"
	if _, err := w.WriteString(header); err != nil {
		return nil, err
	}
	var bytesWritten int64 = int64(len(header))

	baseTime := time.Date(2026, 9, 16, 10, 0, 0, 0, time.UTC)
	var records int64
	var samples int64
	var physicalLine int64 = 3 // 3 header lines

	buf := make([]byte, 0, 4096)
	hasSpikes := false
	hasEndSpike := false
	estSamples := targetBytes / 120
	if estSamples < 10 {
		estSamples = 10
	}

	manifest := &FixtureManifest{
		EngineID:           "vmstat",
		ExpectedStartTime:  baseTime.Format("2006-01-02 15:04:05"),
		ExpectedLateTarget: "system",
		Sentinels:          make([]Sentinel, 0, 3),
	}

	for bytesWritten < targetBytes {
		curTime := baseTime.Add(time.Duration(samples) * time.Second)
		timeStr := curTime.Format("2006-01-02 15:04:05")
		samples++
		records++
		physicalLine++

		r := 1 + (samples % 4)
		b := (samples % 2)
		free := 3400000 + (samples%100)*1024
		buff := 525000
		cache := 5800000 + (samples%50)*2048
		si, so := 0, 0
		bi := 100 + (samples % 200)
		bo := 200 + (samples % 500)
		in := 3000 + (samples % 1000)
		cs := 5000 + (samples % 2000)
		us := 5 + (samples % 15)
		sy := 3 + (samples % 10)
		id := 92 - us - sy
		wa := 0

		isStartSpike := false
		isMidSpike := false
		isEndSpike := false
		if targetBytes < 500000 {
			isStartSpike = (samples == 1)
			isMidSpike = (samples == 2)
			isEndSpike = (samples == 3 || bytesWritten+500 >= targetBytes) && !hasEndSpike
		} else {
			isStartSpike = (samples == 3)
			isMidSpike = (samples == estSamples/2)
			isEndSpike = ((targetBytes > 50000 && bytesWritten > targetBytes-10000) || (samples >= estSamples-1)) && !hasEndSpike
		}

		if isStartSpike {
			us = 75
			sy = 20
			id = 1
			wa = 4
			bi = 20000
			bo = 35000
			hasSpikes = true
			manifest.Sentinels = append(manifest.Sentinels, Sentinel{
				Position:      "first",
				Target:        "system",
				Metric:        "us",
				ExpectedValue: 75.0,
				Timestamp:     timeStr,
				LineNumber:    physicalLine,
			})
		} else if isMidSpike {
			us = 75
			sy = 20
			id = 1
			wa = 4
			bi = 20000
			bo = 35000
			hasSpikes = true
			manifest.Sentinels = append(manifest.Sentinels, Sentinel{
				Position:      "middle",
				Target:        "system",
				Metric:        "us",
				ExpectedValue: 75.0,
				Timestamp:     timeStr,
				LineNumber:    physicalLine,
			})
		} else if isEndSpike {
			us = 75
			sy = 20
			id = 1
			wa = 4
			bi = 20000
			bo = 35000
			hasSpikes = true
			hasEndSpike = true
			manifest.Sentinels = append(manifest.Sentinels, Sentinel{
				Position:      "end",
				Target:        "system",
				Metric:        "us",
				ExpectedValue: 75.0,
				Timestamp:     timeStr,
				LineNumber:    physicalLine,
			})
		}

		line := fmt.Sprintf(" %2d %2d      0 %7d %6d %7d %4d %4d %5d %5d %5d %5d %2d %2d %2d %2d  0  0 %s\n",
			r, b, free, buff, cache, si, so, bi, bo, in, cs, us, sy, id, wa, timeStr)
		buf = append(buf[:0], line...)

		n, err := w.Write(buf)
		if err != nil {
			return nil, err
		}
		bytesWritten += int64(n)
	}

	actualEndTime := baseTime.Add(time.Duration(samples-1) * time.Second).Format("2006-01-02 15:04:05")
	manifest.ExpectedEndTime = actualEndTime
	manifest.ExpectedSampleCount = samples

	return &GeneratorMeta{
		RecordCount:   records,
		SampleCount:   samples,
		TargetCount:   1,
		StartTime:     manifest.ExpectedStartTime,
		EndTime:       actualEndTime,
		HasSpikes:     hasSpikes,
		HasLateTarget: false,
		Manifest:      manifest,
	}, nil
}

// 4. mpstat: mpstat -P ALL
func generateMpstatFixture(w *bufio.Writer, targetBytes int64) (*GeneratorMeta, error) {
	header := "Linux 5.15.0-89-generic (storage-node-01) \t09/17/2026 \t_x86_64_\t(32 CPU)\n\n"
	if _, err := w.WriteString(header); err != nil {
		return nil, err
	}
	var bytesWritten int64 = int64(len(header))

	baseTime := time.Date(2026, 9, 17, 9, 0, 0, 0, time.UTC)
	var records int64
	var samples int64
	var physicalLine int64 = 2 // 2 header lines

	buf := make([]byte, 0, 4096)
	hasLate := false
	hasSpikes := false
	hasEndSpike := false
	numCpus := 16
	lateCpu := 31

	estSamples := targetBytes / 2000
	if estSamples < 10 {
		estSamples = 10
	}

	manifest := &FixtureManifest{
		EngineID:           "mpstat",
		ExpectedStartTime:  baseTime.Format("2006-01-02 15:04:05"),
		ExpectedLateTarget: "cpu31",
		Sentinels:          make([]Sentinel, 0, 3),
	}

	for bytesWritten < targetBytes {
		curTime := baseTime.Add(time.Duration(samples) * time.Second)
		timeStr := curTime.Format("03:04:05 PM")
		isoTimeStr := curTime.Format("2006-01-02 15:04:05")
		samples++

		buf = buf[:0]
		buf = append(buf, timeStr...)
		buf = append(buf, "  CPU    %usr   %nice    %sys %iowait    %irq   %soft  %steal  %guest  %gnice   %idle\n"...)
		physicalLine++

		cpus := make([]int, numCpus)
		for i := 0; i < numCpus; i++ {
			cpus[i] = i
		}
		if targetBytes < 500000 {
			if samples >= 2 {
				cpus = append(cpus, lateCpu)
				hasLate = true
			}
		} else {
			if samples > estSamples/2 {
				cpus = append(cpus, lateCpu)
				hasLate = true
			}
		}

		// all
		records++
		physicalLine++
		buf = append(buf, fmt.Sprintf("%s  all   %5.2f    0.00   %5.2f   %5.2f    0.00    0.80    0.00    0.00    0.00   %5.2f\n",
			timeStr, 15.0+float64(samples%10), 5.0+float64(samples%5), 2.0, 78.0-float64(samples%15))...)

		isStartSpike := false
		isMidSpike := false
		isEndSpike := false
		if targetBytes < 500000 {
			isStartSpike = (samples == 1)
			isMidSpike = (samples == 2)
			isEndSpike = (samples == 3 || bytesWritten+4000 >= targetBytes) && !hasEndSpike
		} else {
			isStartSpike = (samples == 3)
			isMidSpike = (samples == estSamples/2)
			isEndSpike = ((targetBytes > 200000 && bytesWritten > targetBytes-100000) || (samples >= estSamples-1)) && !hasEndSpike
		}

		for _, cpu := range cpus {
			records++
			physicalLine++
			usr := 10.0 + float64(cpu*2) + float64(samples%10)
			sys := 4.0 + float64(cpu%3)
			iowait := 1.0 + float64(cpu%2)
			soft := 0.5
			idle := 100.0 - (usr + sys + iowait + soft)
			if idle < 0 {
				idle = 0
			}

			if isStartSpike && cpu == 0 {
				usr = 85.0
				sys = 12.0
				iowait = 2.0
				idle = 1.0
				hasSpikes = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "first",
					Target:        "cpu0",
					Metric:        "cpu_user",
					ExpectedValue: 85.0,
					Timestamp:     isoTimeStr,
					LineNumber:    physicalLine,
				})
			} else if isMidSpike && cpu == 7 {
				usr = 85.0
				sys = 12.0
				iowait = 2.0
				idle = 1.0
				hasSpikes = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "middle",
					Target:        "cpu7",
					Metric:        "cpu_user",
					ExpectedValue: 85.0,
					Timestamp:     isoTimeStr,
					LineNumber:    physicalLine,
				})
			} else if isEndSpike && cpu == 1 {
				usr = 85.0
				sys = 12.0
				iowait = 2.0
				idle = 1.0
				hasSpikes = true
				hasEndSpike = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "end",
					Target:        "cpu1",
					Metric:        "cpu_user",
					ExpectedValue: 85.0,
					Timestamp:     isoTimeStr,
					LineNumber:    physicalLine,
				})
			}

			line := fmt.Sprintf("%s  %3d   %5.2f    0.00   %5.2f   %5.2f    0.00   %5.2f    0.00    0.00    0.00   %5.2f\n",
				timeStr, cpu, usr, sys, iowait, soft, idle)
			buf = append(buf, line...)
		}
		buf = append(buf, '\n')
		physicalLine++

		n, err := w.Write(buf)
		if err != nil {
			return nil, err
		}
		bytesWritten += int64(n)
	}

	targets := numCpus + 1
	if hasLate {
		targets++
	}

	actualEndTime := baseTime.Add(time.Duration(samples-1) * time.Second).Format("2006-01-02 15:04:05")
	manifest.ExpectedEndTime = actualEndTime
	manifest.ExpectedSampleCount = samples

	return &GeneratorMeta{
		RecordCount:   records,
		SampleCount:   samples,
		TargetCount:   targets,
		StartTime:     manifest.ExpectedStartTime,
		EndTime:       actualEndTime,
		HasSpikes:     hasSpikes,
		HasLateTarget: hasLate,
		Manifest:      manifest,
	}, nil
}

// 5. meminfo: /proc/meminfo
func generateMeminfoFixture(w *bufio.Writer, targetBytes int64) (*GeneratorMeta, error) {
	header := "timestamp MemTotal MemFree MemAvailable Buffers Cached SwapTotal SwapFree Dirty Writeback AnonPages Shmem Slab SReclaimable SUnreclaim PageTables\n"
	if _, err := w.WriteString(header); err != nil {
		return nil, err
	}
	var bytesWritten int64 = int64(len(header))

	baseTime := time.Date(2026, 9, 16, 10, 0, 0, 0, time.UTC)
	var records int64
	var samples int64
	var physicalLine int64 = 1 // 1 header line

	buf := make([]byte, 0, 4096)
	hasSpikes := false
	hasEndSpike := false
	estSamples := targetBytes / 160
	if estSamples < 10 {
		estSamples = 10
	}

	manifest := &FixtureManifest{
		EngineID:           "meminfo",
		ExpectedStartTime:  baseTime.Format("2006-01-02 15:04:05"),
		ExpectedLateTarget: "system",
		Sentinels:          make([]Sentinel, 0, 3),
	}

	for bytesWritten < targetBytes {
		curTime := baseTime.Add(time.Duration(samples) * 5 * time.Second)
		timeStr := curTime.Format("2006-01-02 15:04:05")
		samples++
		records++
		physicalLine++

		memTotal := 32768000
		memFree := 16384000 - (samples%500)*1024
		memAvail := 24576000 - (samples%500)*1024
		buffers := 1024000
		cached := 8192000 + (samples%200)*2048
		swapTotal := 8192000
		swapFree := 8192000
		dirty := 102400 + (samples%50)*4096
		wb := 20480
		anon := 6144000 + (samples%300)*4096
		shmem := 2048000
		slab := 2048000
		srec := 1024000
		sunrec := 1024000
		pt := 163840

		isStartSpike := false
		isMidSpike := false
		isEndSpike := false
		if targetBytes < 500000 {
			isStartSpike = (samples == 1)
			isMidSpike = (samples == 2)
			isEndSpike = (samples == 3 || bytesWritten+500 >= targetBytes) && !hasEndSpike
		} else {
			isStartSpike = (samples == 3)
			isMidSpike = (samples == estSamples/2)
			isEndSpike = ((targetBytes > 50000 && bytesWritten > targetBytes-10000) || (samples >= estSamples-1)) && !hasEndSpike
		}

		if isStartSpike {
			dirty = 5120000 // 5000 MB
			wb = 2048000
			memFree = 1024000
			anon = 18000000
			hasSpikes = true
			manifest.Sentinels = append(manifest.Sentinels, Sentinel{
				Position:      "first",
				Target:        "system",
				Metric:        "dirty_mb",
				ExpectedValue: 5000.0,
				Timestamp:     timeStr,
				LineNumber:    physicalLine,
			})
		} else if isMidSpike {
			dirty = 5120000
			wb = 2048000
			memFree = 1024000
			anon = 18000000
			hasSpikes = true
			manifest.Sentinels = append(manifest.Sentinels, Sentinel{
				Position:      "middle",
				Target:        "system",
				Metric:        "dirty_mb",
				ExpectedValue: 5000.0,
				Timestamp:     timeStr,
				LineNumber:    physicalLine,
			})
		} else if isEndSpike {
			dirty = 5120000
			wb = 2048000
			memFree = 1024000
			anon = 18000000
			hasSpikes = true
			hasEndSpike = true
			manifest.Sentinels = append(manifest.Sentinels, Sentinel{
				Position:      "end",
				Target:        "system",
				Metric:        "dirty_mb",
				ExpectedValue: 5000.0,
				Timestamp:     timeStr,
				LineNumber:    physicalLine,
			})
		}

		line := fmt.Sprintf("%s %d %d %d %d %d %d %d %d %d %d %d %d %d %d %d\n",
			timeStr, memTotal, memFree, memAvail, buffers, cached, swapTotal, swapFree, dirty, wb, anon, shmem, slab, srec, sunrec, pt)
		buf = append(buf[:0], line...)

		n, err := w.Write(buf)
		if err != nil {
			return nil, err
		}
		bytesWritten += int64(n)
	}

	actualEndTime := baseTime.Add(time.Duration(samples-1) * 5 * time.Second).Format("2006-01-02 15:04:05")
	manifest.ExpectedEndTime = actualEndTime
	manifest.ExpectedSampleCount = samples

	return &GeneratorMeta{
		RecordCount:   records,
		SampleCount:   samples,
		TargetCount:   1,
		StartTime:     manifest.ExpectedStartTime,
		EndTime:       actualEndTime,
		HasSpikes:     hasSpikes,
		HasLateTarget: false,
		Manifest:      manifest,
	}, nil
}

// 6. buddyinfo: /proc/buddyinfo
func generateBuddyinfoFixture(w *bufio.Writer, targetBytes int64) (*GeneratorMeta, error) {
	baseTime := time.Date(2026, 9, 16, 10, 0, 0, 0, time.UTC)
	var records int64
	var samples int64
	var physicalLine int64 = 0
	var bytesWritten int64

	buf := make([]byte, 0, 4096)
	hasLate := false
	hasSpikes := false
	hasEndSpike := false
	estSamples := targetBytes / 350
	if estSamples < 10 {
		estSamples = 10
	}

	manifest := &FixtureManifest{
		EngineID:           "buddyinfo",
		ExpectedStartTime:  baseTime.Format("2006-01-02 15:04:05"),
		ExpectedLateTarget: "Node 2 Normal",
		Sentinels:          make([]Sentinel, 0, 3),
	}

	for bytesWritten < targetBytes {
		curTime := baseTime.Add(time.Duration(samples) * 10 * time.Second)
		timeStr := curTime.Format("2006-01-02 15:04:05")
		samples++

		buf = buf[:0]
		buf = append(buf, fmt.Sprintf("[ date: %s ]\n", timeStr)...)
		physicalLine++

		zones := []string{
			"Node 0, zone      DMA",
			"Node 0, zone    DMA32",
			"Node 0, zone   Normal",
			"Node 1, zone   Normal",
		}
		if targetBytes < 500000 {
			if samples >= 2 {
				zones = append(zones, "Node 2, zone   Normal")
				hasLate = true
			}
		} else {
			if samples > estSamples/2 {
				zones = append(zones, "Node 2, zone   Normal")
				hasLate = true
			}
		}

		isStartSpike := false
		isMidSpike := false
		isEndSpike := false
		if targetBytes < 500000 {
			isStartSpike = (samples == 1)
			isMidSpike = (samples == 2)
			isEndSpike = (samples == 3 || bytesWritten+2000 >= targetBytes) && !hasEndSpike
		} else {
			isStartSpike = (samples == 3)
			isMidSpike = (samples == estSamples/2)
			isEndSpike = ((targetBytes > 200000 && bytesWritten > targetBytes-100000) || (samples >= estSamples-1)) && !hasEndSpike
		}

		for zIdx, z := range zones {
			records++
			physicalLine++
			o0 := 1000 + (samples+int64(zIdx*50))%500
			o1 := 500 + (samples+int64(zIdx*20))%300
			o2 := 200 + (samples+int64(zIdx*10))%100
			o3 := 100 + (samples)%50
			o4 := 50 + (samples)%30
			o5 := 20 + (samples)%15
			o6 := 10 + (samples)%8
			o7 := 5 + (samples)%4
			o8 := 3
			o9 := 2
			o10 := 10 + (samples)%5

			if isStartSpike && zIdx == 2 {
				o10 = 0
				o9 = 0
				o8 = 0
				o0 = 45000
				hasSpikes = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "first",
					Target:        "Node 0 Normal",
					Metric:        "order_0",
					ExpectedValue: 45000.0,
					Timestamp:     timeStr,
					LineNumber:    physicalLine,
				})
			} else if isMidSpike && zIdx == 3 {
				o10 = 0
				o9 = 0
				o8 = 0
				o0 = 45000
				hasSpikes = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "middle",
					Target:        "Node 1 Normal",
					Metric:        "order_0",
					ExpectedValue: 45000.0,
					Timestamp:     timeStr,
					LineNumber:    physicalLine,
				})
			} else if isEndSpike && zIdx == 1 {
				o10 = 0
				o9 = 0
				o8 = 0
				o0 = 45000
				hasSpikes = true
				hasEndSpike = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "end",
					Target:        "Node 0 DMA32",
					Metric:        "order_0",
					ExpectedValue: 45000.0,
					Timestamp:     timeStr,
					LineNumber:    physicalLine,
				})
			}

			line := fmt.Sprintf("%-22s %6d %6d %6d %6d %6d %6d %6d %6d %6d %6d %6d\n",
				z, o0, o1, o2, o3, o4, o5, o6, o7, o8, o9, o10)
			buf = append(buf, line...)
		}
		buf = append(buf, '\n')
		physicalLine++

		n, err := w.Write(buf)
		if err != nil {
			return nil, err
		}
		bytesWritten += int64(n)
	}

	targets := 4
	if hasLate {
		targets++
	}

	actualEndTime := baseTime.Add(time.Duration(samples-1) * 10 * time.Second).Format("2006-01-02 15:04:05")
	manifest.ExpectedEndTime = actualEndTime
	manifest.ExpectedSampleCount = samples

	return &GeneratorMeta{
		RecordCount:   records,
		SampleCount:   samples,
		TargetCount:   targets,
		StartTime:     manifest.ExpectedStartTime,
		EndTime:       actualEndTime,
		HasSpikes:     hasSpikes,
		HasLateTarget: hasLate,
		Manifest:      manifest,
	}, nil
}

// 7. ipcs: 进程间通信
func generateIpcsFixture(w *bufio.Writer, targetBytes int64) (*GeneratorMeta, error) {
	baseTime := time.Date(2026, 9, 16, 17, 0, 0, 0, time.UTC)
	var records int64
	var samples int64
	var physicalLine int64 = 0
	var bytesWritten int64

	buf := make([]byte, 0, 4096)
	hasLate := false
	hasSpikes := false
	hasEndSpike := false
	estSamples := targetBytes / 650
	if estSamples < 10 {
		estSamples = 10
	}

	manifest := &FixtureManifest{
		EngineID:           "ipcs",
		ExpectedStartTime:  baseTime.Format("2006-01-02 15:04:05"),
		ExpectedLateTarget: "backup",
		Sentinels:          make([]Sentinel, 0, 3),
	}

	for bytesWritten < targetBytes {
		curTime := baseTime.Add(time.Duration(samples) * 10 * time.Second)
		timeStr := curTime.Format("2006-01-02 15:04:05")
		samples++

		sampleStartLine := physicalLine + 1
		buf = buf[:0]
		buf = append(buf, fmt.Sprintf("[ date: %s ]\n\n", timeStr)...)
		physicalLine += 2
		buf = append(buf, "------ Message Queues --------\nkey        msqid      owner      perms      used-bytes   messages    \n"...)
		physicalLine += 2
		records += 2
		q1Bytes := 2048 + (samples%50)*128
		q1Msgs := 12 + (samples % 20)

		isStartSpike := false
		isMidSpike := false
		isEndSpike := false
		if targetBytes < 500000 {
			isStartSpike = (samples == 1)
			isMidSpike = (samples == 2)
			isEndSpike = (samples == 3 || bytesWritten+2000 >= targetBytes) && !hasEndSpike
		} else {
			isStartSpike = (samples == 3)
			isMidSpike = (samples == estSamples/2)
			isEndSpike = ((targetBytes > 50000 && bytesWritten > targetBytes-10000) || (samples >= estSamples-1)) && !hasEndSpike
		}

		if isStartSpike {
			q1Bytes = 524288
			q1Msgs = 5000
			hasSpikes = true
			manifest.Sentinels = append(manifest.Sentinels, Sentinel{
				Position:      "first",
				Target:        "total",
				Metric:        "used_kb",
				ExpectedValue: 513.0,
				Timestamp:     timeStr,
				LineNumber:    sampleStartLine,
			})
		} else if isMidSpike {
			q1Bytes = 524288
			q1Msgs = 5000
			hasSpikes = true
			manifest.Sentinels = append(manifest.Sentinels, Sentinel{
				Position:      "middle",
				Target:        "total",
				Metric:        "used_kb",
				ExpectedValue: 513.0,
				Timestamp:     timeStr,
				LineNumber:    sampleStartLine,
			})
		} else if isEndSpike {
			q1Bytes = 524288
			q1Msgs = 5000
			hasSpikes = true
			hasEndSpike = true
			manifest.Sentinels = append(manifest.Sentinels, Sentinel{
				Position:      "end",
				Target:        "total",
				Metric:        "used_kb",
				ExpectedValue: 513.0,
				Timestamp:     timeStr,
				LineNumber:    sampleStartLine,
			})
		}

		buf = append(buf, fmt.Sprintf("0x00000000 0          root       660        %-12d %-12d\n", q1Bytes, q1Msgs)...)
		physicalLine++
		buf = append(buf, "0x00000000 1          appuser    660        1024         5           \n\n"...)
		physicalLine += 2

		buf = append(buf, "------ Shared Memory Segments --------\nkey        shmid      owner      perms      bytes      nattch     status      \n"...)
		physicalLine += 2
		records += 3
		buf = append(buf, "0x00000000 1001       postgres   600        104857600  12         \n"...)
		physicalLine++
		buf = append(buf, "0x00000000 1002       root       644        5242880    1          dest\n"...)
		physicalLine++
		buf = append(buf, "0x00000000 1003       appuser    600        20971520   4          \n"...)
		physicalLine++
		if targetBytes < 500000 {
			if samples >= 2 {
				records++
				buf = append(buf, "0x00000000 1004       backup     600        52428800   2          \n"...)
				physicalLine++
				hasLate = true
			}
		} else {
			if samples > estSamples/2 {
				records++
				buf = append(buf, "0x00000000 1004       backup     600        52428800   2          \n"...)
				physicalLine++
				hasLate = true
			}
		}
		buf = append(buf, '\n')
		physicalLine++

		buf = append(buf, "------ Semaphore Arrays --------\nkey        semid      owner      perms      nsems     \n"...)
		physicalLine += 2
		records += 2
		buf = append(buf, "0x00000000 2001       postgres   600        250       \n"...)
		physicalLine++
		buf = append(buf, "0x00000000 2002       root       666        1         \n\n"...)
		physicalLine += 2

		n, err := w.Write(buf)
		if err != nil {
			return nil, err
		}
		bytesWritten += int64(n)
	}

	targets := 7
	if hasLate {
		targets++
	}

	actualEndTime := baseTime.Add(time.Duration(samples-1) * 10 * time.Second).Format("2006-01-02 15:04:05")
	manifest.ExpectedEndTime = actualEndTime
	manifest.ExpectedSampleCount = samples

	return &GeneratorMeta{
		RecordCount:   records,
		SampleCount:   samples,
		TargetCount:   targets,
		StartTime:     manifest.ExpectedStartTime,
		EndTime:       actualEndTime,
		HasSpikes:     hasSpikes,
		HasLateTarget: hasLate,
		Manifest:      manifest,
	}, nil
}

// 8. interrupts: /proc/interrupts 中断采集数据 (计算差值速率，点数为 N-1)
func generateInterruptsFixture(w *bufio.Writer, targetBytes int64) (*GeneratorMeta, error) {
	baseTime := time.Date(2026, 9, 17, 10, 0, 0, 0, time.UTC)
	var records int64
	var samples int64
	var physicalLine int64 = 0
	var bytesWritten int64

	buf := make([]byte, 0, 4096)
	hasLate := false
	hasSpikes := false
	hasEndSpike := false
	estSamples := targetBytes / 550
	if estSamples < 10 {
		estSamples = 10
	}

	var irq158_cpu0 int64 = 1000
	var irq158_cpu1 int64 = 2000
	var irq159_cpu0 int64 = 500
	var irq159_cpu1 int64 = 600
	var late_irq160 int64 = 0

	manifest := &FixtureManifest{
		EngineID:           "interrupts",
		ExpectedStartTime:  baseTime.Add(1 * 5 * time.Second).Format("2006-01-02 15:04:05"),
		ExpectedLateTarget: "nvme1q1",
		Sentinels:          make([]Sentinel, 0, 3),
	}

	for bytesWritten < targetBytes {
		curTime := baseTime.Add(time.Duration(samples) * 5 * time.Second)
		timeStr := curTime.Format("2006-01-02 15:04:05")
		samples++

		buf = buf[:0]
		buf = append(buf, fmt.Sprintf("[ date: %s ]\n", timeStr)...)
		physicalLine++
		buf = append(buf, "            CPU0       CPU1\n"...)
		physicalLine++

		records += 4
		inc158 := int64(200 + (samples % 50))
		inc159 := int64(100 + (samples % 30))

		isStartSpike := false
		isMidSpike := false
		isEndSpike := false
		if targetBytes < 500000 {
			isStartSpike = (samples == 2)
			isMidSpike = (samples == 3)
			isEndSpike = (samples == 4 || bytesWritten+2000 >= targetBytes) && !hasEndSpike
		} else {
			isStartSpike = (samples == 3)
			isMidSpike = (samples == estSamples/2)
			isEndSpike = ((targetBytes > 50000 && bytesWritten > targetBytes-10000) || (samples >= estSamples-1)) && !hasEndSpike
		}

		if isStartSpike {
			inc158 = 5000 // 5000 on CPU0 + 2500 on CPU1 = 7500 / 5s = 1500 IRQs/s
			hasSpikes = true
			manifest.Sentinels = append(manifest.Sentinels, Sentinel{
				Position:      "first",
				Target:        "nvme0q1",
				Metric:        "irq",
				ExpectedValue: 1500.0,
				Timestamp:     timeStr,
				LineNumber:    physicalLine + 2, // line for IRQ 158
			})
		} else if isMidSpike {
			inc158 = 5000
			hasSpikes = true
			manifest.Sentinels = append(manifest.Sentinels, Sentinel{
				Position:      "middle",
				Target:        "nvme0q1",
				Metric:        "irq",
				ExpectedValue: 1500.0,
				Timestamp:     timeStr,
				LineNumber:    physicalLine + 2,
			})
		} else if isEndSpike {
			inc158 = 5000
			hasSpikes = true
			hasEndSpike = true
			manifest.Sentinels = append(manifest.Sentinels, Sentinel{
				Position:      "end",
				Target:        "nvme0q1",
				Metric:        "irq",
				ExpectedValue: 1500.0,
				Timestamp:     timeStr,
				LineNumber:    physicalLine + 2,
			})
		}

		irq158_cpu0 += inc158
		irq158_cpu1 += inc158 / 2
		irq159_cpu0 += inc159
		irq159_cpu1 += inc159

		buf = append(buf, fmt.Sprintf("   1:          0          0   IR-IO-APIC    1-edge      i8042\n")...)
		physicalLine++
		buf = append(buf, fmt.Sprintf(" 158: %10d %10d   IR-PCI-MSIX-0000:01:00.0    1-edge      nvme0q1\n", irq158_cpu0, irq158_cpu1)...)
		physicalLine++
		buf = append(buf, fmt.Sprintf(" 159: %10d %10d   IR-PCI-MSIX-0000:01:00.0    1-edge      nvme0q2\n", irq159_cpu0, irq159_cpu1)...)
		physicalLine++
		buf = append(buf, fmt.Sprintf(" LOC: %10d %10d   Local timer interrupts\n", samples*5000, samples*5000)...)
		physicalLine++

		if targetBytes < 500000 {
			if samples >= 2 {
				records++
				late_irq160 += 300
				buf = append(buf, fmt.Sprintf(" 160: %10d %10d   IR-PCI-MSIX-0000:02:00.0    1-edge      nvme1q1\n", late_irq160, late_irq160)...)
				physicalLine++
				hasLate = true
			}
		} else {
			if samples > estSamples/2 {
				records++
				late_irq160 += 300
				buf = append(buf, fmt.Sprintf(" 160: %10d %10d   IR-PCI-MSIX-0000:02:00.0    1-edge      nvme1q1\n", late_irq160, late_irq160)...)
				physicalLine++
				hasLate = true
			}
		}
		buf = append(buf, '\n')
		physicalLine++

		n, err := w.Write(buf)
		if err != nil {
			return nil, err
		}
		bytesWritten += int64(n)
	}

	targets := 4
	if hasLate {
		targets++
	}

	actualEndTime := baseTime.Add(time.Duration(samples-1) * 5 * time.Second).Format("2006-01-02 15:04:05")
	manifest.ExpectedEndTime = actualEndTime
	manifest.ExpectedSampleCount = samples - 1

	return &GeneratorMeta{
		RecordCount:   records,
		SampleCount:   samples,
		TargetCount:   targets,
		StartTime:     manifest.ExpectedStartTime,
		EndTime:       actualEndTime,
		HasSpikes:     hasSpikes,
		HasLateTarget: hasLate,
		Manifest:      manifest,
	}, nil
}

// 9. perf: 折叠调用栈与 script
func generatePerfFixture(w *bufio.Writer, targetBytes int64, variant string) (*GeneratorMeta, error) {
	if variant == "script" {
		return generatePerfScriptFixture(w, targetBytes)
	}
	return generatePerfFoldedFixture(w, targetBytes)
}

func generatePerfFoldedFixture(w *bufio.Writer, targetBytes int64) (*GeneratorMeta, error) {
	stacks := []string{
		"swapper;do_idle;native_safe_halt",
		"systemd;epoll_wait;handle_event",
		"fio;sys_write;vfs_write;ext4_file_write_iter;ext4_buffered_write_iter",
		"fio;sys_read;vfs_read;ext4_file_read_iter;generic_file_buffered_read",
		"storage-engine;worker_thread;process_queue;handle_io;blk_finish_plug",
		"storage-engine;rpc_dispatch;net_rx;tcp_recvmsg;__tcp_cleanup_rbuf",
		"storage-engine;cache_flush;sync_dirty_buffer;writeback_inodes_wb",
		"ceph-osd;osd_dispatch;queue_op;prepare_transaction;journal_commit",
		"postgres;exec_simple_query;portal_run;standard_executor_run;hash_join",
		"node_exporter;collect_metrics;proc_diskstats_read;seq_read",
	}
	lateStack := "backup-daemon;snapshot_create;copy_chunks;lz4_compress"

	var bytesWritten int64
	var records int64
	var samples int64
	var totalWeight int64
	processWeights := make(map[string]int64)

	buf := make([]byte, 0, 4096)
	hasLate := false
	hasSpikes := false
	hasEndSpike := false
	estSamples := targetBytes / (int64(len(stacks)) * 80)
	if estSamples < 10 {
		estSamples = 10
	}

	manifest := &FixtureManifest{
		EngineID:           "perf",
		ExpectedStartTime:  "N/A (folded)",
		ExpectedEndTime:    "N/A (folded)",
		ExpectedLateTarget: "backup-daemon",
		Sentinels:          make([]Sentinel, 0, 3),
	}

	for bytesWritten < targetBytes {
		samples++
		stList := stacks
		if targetBytes < 500000 {
			if samples >= 2 {
				stList = append(stacks, lateStack)
				hasLate = true
			}
		} else {
			if samples > estSamples/2 {
				stList = append(stacks, lateStack)
				hasLate = true
			}
		}

		isStartSpike := false
		isMidSpike := false
		isEndSpike := false

		if targetBytes < 500000 {
			isStartSpike = (samples == 1)
			isMidSpike = (samples == 2)
			isEndSpike = (samples == 3 || bytesWritten+2000 >= targetBytes) && !hasEndSpike
		} else {
			isStartSpike = (samples == 3)
			isMidSpike = (samples == estSamples/2)
			isEndSpike = ((targetBytes > 100000 && bytesWritten > targetBytes-50000) || (samples >= estSamples-1)) && !hasEndSpike
		}

		for sIdx, st := range stList {
			records++
			cnt := int64(10 + (samples+int64(sIdx)*7)%200)

			proc := st
			if sc := strings.Index(st, ";"); sc > 0 {
				proc = st[:sc]
			}

			if isStartSpike && proc == "storage-engine" {
				cnt = 50000
				hasSpikes = true
			} else if isMidSpike && proc == "ceph-osd" {
				cnt = 50000
				hasSpikes = true
			} else if isEndSpike && proc == "fio" {
				cnt = 50000
				hasSpikes = true
				hasEndSpike = true
			}

			processWeights[proc] += cnt
			totalWeight += cnt

			line := fmt.Sprintf("%s %d\n", st, cnt)
			buf = append(buf[:0], line...)
			n, err := w.Write(buf)
			if err != nil {
				return nil, err
			}
			bytesWritten += int64(n)
			if bytesWritten >= targetBytes {
				break
			}
		}
	}

	manifest.Sentinels = append(manifest.Sentinels,
		Sentinel{
			Position:      "first",
			Target:        "storage-engine",
			Metric:        "samples",
			ExpectedValue: float64(processWeights["storage-engine"]),
			LineNumber:    1,
		},
		Sentinel{
			Position:      "middle",
			Target:        "ceph-osd",
			Metric:        "samples",
			ExpectedValue: float64(processWeights["ceph-osd"]),
			LineNumber:    2,
		},
		Sentinel{
			Position:      "end",
			Target:        "fio",
			Metric:        "samples",
			ExpectedValue: float64(processWeights["fio"]),
			LineNumber:    3,
		},
	)

	targets := len(stacks)
	if hasLate {
		targets++
	}

	manifest.ExpectedSampleCount = totalWeight

	return &GeneratorMeta{
		RecordCount:   records,
		SampleCount:   samples,
		TargetCount:   targets,
		StartTime:     "N/A (folded)",
		EndTime:       "N/A (folded)",
		HasSpikes:     hasSpikes,
		HasLateTarget: hasLate,
		Manifest:      manifest,
	}, nil
}

func generatePerfScriptFixture(w *bufio.Writer, targetBytes int64) (*GeneratorMeta, error) {
	var bytesWritten int64
	var records int64
	var samples int64
	var totalWeight int64
	processWeights := make(map[string]int64)

	buf := make([]byte, 0, 4096)
	hasLate := false
	hasSpikes := false
	hasEndSpike := false
	estSamples := targetBytes / 300
	if estSamples < 10 {
		estSamples = 10
	}

	manifest := &FixtureManifest{
		EngineID:           "perf",
		ExpectedStartTime:  "0.001000",
		ExpectedLateTarget: "storage-engine",
		Sentinels:          make([]Sentinel, 0, 3),
	}

	for bytesWritten < targetBytes {
		samples++
		records++
		comm := "fio"
		pid := 1234
		if targetBytes < 500000 {
			if samples >= 2 {
				comm = "storage-engine"
				pid = 5678
				hasLate = true
			}
		} else {
			if samples > estSamples/2 {
				comm = "storage-engine"
				pid = 5678
				hasLate = true
			}
		}

		weight := int64(1000000)
		isStartSpike := false
		isMidSpike := false
		isEndSpike := false

		if targetBytes < 500000 {
			isStartSpike = (samples == 1)
			isMidSpike = (samples == 2)
			isEndSpike = (samples == 3 || bytesWritten+2000 >= targetBytes) && !hasEndSpike
		} else {
			isStartSpike = (samples == 3)
			isMidSpike = (samples == estSamples/2)
			isEndSpike = ((targetBytes > 50000 && bytesWritten > targetBytes-20000) || (samples >= estSamples-1)) && !hasEndSpike
		}

		if isStartSpike {
			weight = 100000000
			hasSpikes = true
		} else if isMidSpike {
			weight = 100000000
			hasSpikes = true
		} else if isEndSpike {
			weight = 100000000
			hasSpikes = true
			hasEndSpike = true
		}

		processWeights[comm]++
		totalWeight++

		ts := float64(samples) * 0.001
		buf = buf[:0]
		buf = append(buf, fmt.Sprintf("%s %d [001] %10.6f: %d cpu-clock:\n", comm, pid, ts, weight)...)
		buf = append(buf, "\tffffffff81001234 sys_write ([kernel.kallsyms])\n"...)
		buf = append(buf, "\tffffffff81005678 vfs_write ([kernel.kallsyms])\n"...)
		buf = append(buf, "\tffffffff81009abc ext4_file_write_iter ([kernel.kallsyms])\n\n"...)
		records += 3

		n, err := w.Write(buf)
		if err != nil {
			return nil, err
		}
		bytesWritten += int64(n)
	}

	manifest.Sentinels = append(manifest.Sentinels,
		Sentinel{
			Position:      "first",
			Target:        "fio",
			Metric:        "samples",
			ExpectedValue: float64(processWeights["fio"]),
			LineNumber:    1,
		},
		Sentinel{
			Position:      "middle",
			Target:        "storage-engine",
			Metric:        "samples",
			ExpectedValue: float64(processWeights["storage-engine"]),
			LineNumber:    2,
		},
		Sentinel{
			Position:      "end",
			Target:        "storage-engine",
			Metric:        "samples",
			ExpectedValue: float64(processWeights["storage-engine"]),
			LineNumber:    3,
		},
	)

	actualEndTime := fmt.Sprintf("%.6f", float64(samples)*0.001)
	manifest.ExpectedEndTime = actualEndTime
	manifest.ExpectedSampleCount = samples

	return &GeneratorMeta{
		RecordCount:   records,
		SampleCount:   samples,
		TargetCount:   2,
		StartTime:     "0.001000",
		EndTime:       actualEndTime,
		HasSpikes:     hasSpikes,
		HasLateTarget: hasLate,
		Manifest:      manifest,
	}, nil
}

// 10. pump: PUMP 日志
func generatePumpFixture(w *bufio.Writer, targetBytes int64) (*GeneratorMeta, error) {
	basePoints := []struct {
		name string
		hex  int
	}{
		{"OSD_read_lat", 0x101},
		{"OSD_write_lat", 0x102},
		{"XNET_msg_in", 0x201},
		{"XNET_msg_out", 0x202},
		{"COMMON_qdepth", 0x301},
		{"COMMON_disk_util", 0x302},
		{"COMMON_mem_avail", 0x303},
		{"COMMON_cache_hit", 0x304},
	}
	latePoint := struct {
		name string
		hex  int
	}{"OSD_commit_lat", 0x103}

	baseTime := time.Date(2026, 10, 18, 10, 0, 0, 0, time.UTC)
	var records int64
	var samples int64
	var bytesWritten int64

	buf := make([]byte, 0, 4096)
	hasLate := false
	hasSpikes := false
	hasEndSpike := false
	estSamples := targetBytes / 600
	if estSamples < 10 {
		estSamples = 10
	}

	manifest := &FixtureManifest{
		EngineID:           "pump",
		ExpectedStartTime:  baseTime.Format("2006-01-02 15:04:05"),
		ExpectedLateTarget: "OSD_commit_lat",
		Sentinels:          make([]Sentinel, 0, 3),
	}

	for bytesWritten < targetBytes {
		curTime := baseTime.Add(time.Duration(samples) * time.Second)
		timeStr := curTime.Format("2006-01-02 15:04:05.000000")
		cleanTimeStr := curTime.Format("2006-01-02 15:04:05")
		samples++

		buf = buf[:0]
		points := basePoints
		if targetBytes < 500000 {
			if samples >= 2 {
				points = append(basePoints, latePoint)
				hasLate = true
			}
		} else {
			if samples > estSamples/2 {
				points = append(basePoints, latePoint)
				hasLate = true
			}
		}

		isStartSpike := false
		isMidSpike := false
		isEndSpike := false

		if targetBytes < 500000 {
			isStartSpike = (samples == 1)
			isMidSpike = (samples == 2)
			isEndSpike = (samples == 3 || bytesWritten+3000 >= targetBytes) && !hasEndSpike
		} else {
			isStartSpike = (samples == 3)
			isMidSpike = (samples == estSamples/2)
			isEndSpike = ((targetBytes > 100000 && bytesWritten > targetBytes-50000) || (samples >= estSamples-1)) && !hasEndSpike
		}

		for pIdx, p := range points {
			records++
			cnt := int64(100 + (samples+int64(pIdx)*10)%200)
			avg := 1.25 + float64(pIdx)*0.5 + float64(samples%10)*0.1
			max := avg * 4.0
			min := avg * 0.2
			sum := avg * float64(cnt)

			if isStartSpike && p.name == "OSD_read_lat" {
				max = 250.0
				avg = 1.25 // constant avg!
				sum = avg * float64(cnt)
				hasSpikes = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "first",
					Target:        "OSD_read_lat",
					Metric:        "max",
					ExpectedValue: 250.0,
					Timestamp:     cleanTimeStr,
					LineNumber:    records,
				})
			} else if isMidSpike && p.name == "OSD_write_lat" {
				max = 350.0
				avg = 1.75 // constant avg!
				sum = avg * float64(cnt)
				hasSpikes = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "middle",
					Target:        "OSD_write_lat",
					Metric:        "max",
					ExpectedValue: 350.0,
					Timestamp:     cleanTimeStr,
					LineNumber:    records,
				})
			} else if isEndSpike && p.name == "COMMON_qdepth" {
				max = 450.0
				avg = 3.25 // constant avg!
				sum = avg * float64(cnt)
				hasSpikes = true
				hasEndSpike = true
				manifest.Sentinels = append(manifest.Sentinels, Sentinel{
					Position:      "end",
					Target:        "COMMON_qdepth",
					Metric:        "max",
					ExpectedValue: 450.0,
					Timestamp:     cleanTimeStr,
					LineNumber:    records,
				})
			}

			line := fmt.Sprintf("%s %s 0x%x %d %d 0 %.2f %.2f %.2f %.2f\n",
				timeStr, p.name, p.hex, cnt, cnt, avg, max, min, sum)
			buf = append(buf, line...)
		}

		n, err := w.Write(buf)
		if err != nil {
			return nil, err
		}
		bytesWritten += int64(n)
	}

	targets := len(basePoints)
	if hasLate {
		targets++
	}

	actualEndTime := baseTime.Add(time.Duration(samples-1) * time.Second).Format("2006-01-02 15:04:05")
	manifest.ExpectedEndTime = actualEndTime
	manifest.ExpectedSampleCount = samples

	return &GeneratorMeta{
		RecordCount:   records,
		SampleCount:   samples,
		TargetCount:   targets,
		StartTime:     manifest.ExpectedStartTime,
		EndTime:       actualEndTime,
		HasSpikes:     hasSpikes,
		HasLateTarget: hasLate,
		Manifest:      manifest,
	}, nil
}
