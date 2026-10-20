package worker

import (
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestClassifyDeviceMedia(t *testing.T) {
	// Case 1: NVMe prefix
	m1, r1 := ClassifyDeviceMedia("nvme0n1", 0.1, 8000, nil)
	if m1 != model.MediaNVMeSSD {
		t.Errorf("expected MediaNVMeSSD, got %s", m1)
	}
	if !contains(r1, "nvme") {
		t.Errorf("expected reason to contain nvme, got %s", r1)
	}

	// Case 2: sd device with low latency min (< 1.8ms) without explicit metadata -> SATA/SAS SSD
	m2, r2 := ClassifyDeviceMedia("sda", 0.45, 300, nil)
	if m2 != model.MediaSATASASSSD {
		t.Errorf("expected MediaSATASASSSD for low latency without metadata, got %s", m2)
	}
	if formatMediaName(m2) != "SATA/SAS SSD" {
		t.Errorf("expected formatMediaName 'SATA/SAS SSD', got %s", formatMediaName(m2))
	}
	if !contains(r2, "SATA/SAS") {
		t.Errorf("expected reason to contain SATA/SAS, got %s", r2)
	}

	// Case 3: sd device with mechanical latency (>= 4.0ms) -> HDD
	m3, _ := ClassifyDeviceMedia("sdb", 6.8, 120, nil)
	if m3 != model.MediaSATAHDD {
		t.Errorf("expected MediaSATAHDD for mechanical latency, got %s", m3)
	}

	// Case 4: Hardware metadata explicit SAS matching
	metaSAS := map[string]string{"ROTA": "0", "TRAN": "sas"}
	m4, _ := ClassifyDeviceMedia("sdc", 5.0, 50, metaSAS)
	if m4 != model.MediaSASSSD {
		t.Errorf("expected MediaSASSSD with metadata, got %s", m4)
	}

	// Case 5: Hardware metadata explicit SATA matching
	metaSATA := map[string]string{"ROTA": "0", "TRAN": "sata"}
	m5, _ := ClassifyDeviceMedia("sdd", 0.45, 300, metaSATA)
	if m5 != model.MediaSATASSD {
		t.Errorf("expected MediaSATASSD with TRAN=sata, got %s", m5)
	}

	// Case 6: High IOPS (5000+) sd device without metadata -> must be SSD
	m6, r6 := ClassifyDeviceMedia("sda", 2.5, 5500, nil)
	if m6 != model.MediaSATASASSSD {
		t.Errorf("expected MediaSATASASSSD for 5500 IOPS, got %s", m6)
	}
	if !contains(r6, "5500") || !contains(r6, "突破机械盘极限") {
		t.Errorf("expected reason to mention 5500 IOPS, got %s", r6)
	}

	// Case 7: Virtual disk vda with 6000 IOPS -> MediaGeneric with cloud flash description
	m7, r7 := ClassifyDeviceMedia("vda", 0.8, 6000, nil)
	if m7 != model.MediaGeneric {
		t.Errorf("expected MediaGeneric for vda, got %s", m7)
	}
	if !contains(r7, "高吞吐") || !contains(r7, "6000") || !contains(r7, "闪存特征") {
		t.Errorf("expected reason to mention high throughput flash, got %s", r7)
	}

	// Case 8: Device-mapper dm-0 with 8000 IOPS -> MediaGeneric with high throughput reason
	m8, r8 := ClassifyDeviceMedia("dm-0", 1.2, 8000, nil)
	if m8 != model.MediaGeneric {
		t.Errorf("expected MediaGeneric for dm-0, got %s", m8)
	}
	if !contains(r8, "高吞吐") || !contains(r8, "8000") || !contains(r8, "闪存特征") {
		t.Errorf("expected reason to mention high throughput flash for dm-0, got %s", r8)
	}

	// Case 9: 平时有 IO 时延 10ms 左右但因阵列卡/板载缓存命中存在 0.5ms 极小值的机械盘 -> 正确识别为 SATA HDD 而非 SSD
	m9, r9 := ClassifyDeviceMediaWithProfile("sda", 0.5, 10.2, 600, 85, nil)
	if m9 != model.MediaSATAHDD {
		t.Errorf("expected MediaSATAHDD for steady 10.2ms latency despite 0.5ms cache hit, got %s", m9)
	}
	if !contains(r9, "缓存") || !contains(r9, "机械寻道") {
		t.Errorf("expected reason to mention cache hit and mechanical seek, got %s", r9)
	}

	// Case 10: 真实 SATA/SAS SSD (寻道谷值与稳态均值均处于低时延区间，且吞吐充足)
	m10, r10 := ClassifyDeviceMediaWithProfile("sda", 0.45, 1.2, 2500, 1200, nil)
	if m10 != model.MediaSATASASSSD {
		t.Errorf("expected MediaSATASASSSD for true SSD profile, got %s", m10)
	}
	if !contains(r10, "固态闪存") {
		t.Errorf("expected reason to mention SSD, got %s", r10)
	}
}

func TestEvaluateSlowDiskScore_MediaSensitivity(t *testing.T) {
	// 针对相同时延 12.0ms:
	// NVMe SSD (阈值 2ms/10ms): 12.0ms 属于严重慢盘！
	nvmeStats := &DeviceRuntimeStats{
		Device:    "nvme1n1",
		MediaType: model.MediaNVMeSSD,
		AvgAwait:  12.0,
		PeakAwait: 25.0,
		AvgUtil:   45.0,
		AvgIOPS:   20.0,
		AvgQueue:  3.5,
	}
	scoreNVMe, _, causeNVMe, descNVMe := EvaluateSlowDiskScore(nvmeStats, 0.5, 200.0)
	if causeNVMe != "slow_disk" {
		t.Errorf("NVMe with 12ms should be slow_disk, got %s (%s)", causeNVMe, descNVMe)
	}
	if scoreNVMe < 70 {
		t.Errorf("NVMe slow disk score should be >= 70, got %f", scoreNVMe)
	}

	// SATA HDD (阈值 50ms/150ms): 12.0ms 属于正常良好基准！
	hddStats := &DeviceRuntimeStats{
		Device:    "sda",
		MediaType: model.MediaSATAHDD,
		AvgAwait:  12.0,
		PeakAwait: 25.0,
		AvgUtil:   45.0,
		AvgIOPS:   100.0,
		AvgQueue:  1.2,
	}
	scoreHDD, _, causeHDD, descHDD := EvaluateSlowDiskScore(hddStats, 12.0, 100.0)
	if causeHDD != "normal" {
		t.Errorf("SATA HDD with 12ms should be normal, got %s (%s)", causeHDD, descHDD)
	}
	if scoreHDD > 30 {
		t.Errorf("SATA HDD normal score should be low, got %f", scoreHDD)
	}
}

func contains(s, substr string) bool {
	return len(s) >= len(substr) && (s == substr || len(substr) == 0 || (len(s) > 0 && len(substr) > 0 && (s[:len(substr)] == substr || s[len(s)-len(substr):] == substr || indexOf(s, substr) >= 0)))
}

func indexOf(s, substr string) int {
	for i := 0; i+len(substr) <= len(s); i++ {
		if s[i:i+len(substr)] == substr {
			return i
		}
	}
	return -1
}
