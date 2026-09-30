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
