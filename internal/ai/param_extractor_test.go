package ai

import (
	"testing"
)

func TestParamAccumulator_PhysicalEntities(t *testing.T) {
	pa := newParamAccumulator()

	lines := []string{
		"failed writing to disk /dev/nvme0n1p2: timeout took 4500ms",
		"flush journal to /dev/sda1 and dm-0 failed: elapsed 120ms",
		"connect to peer 192.168.10.50:6800 from node osd.12 broken",
		"sync to mount /data1/cephfs/meta took 1500ms",
	}

	for _, line := range lines {
		pa.ExtractParamsFromLine(line)
	}

	entities, metrics := pa.GetSummary()

	// Check entity detection
	hasNVMe := false
	hasSDA := false
	hasDM := false
	hasIP := false
	hasOSD := false
	hasMount := false

	for _, ent := range entities {
		if ent == "/dev/nvme0n1p2" {
			hasNVMe = true
		}
		if ent == "/dev/sda1" {
			hasSDA = true
		}
		if ent == "dm-0" {
			hasDM = true
		}
		if ent == "192.168.10.50:6800" {
			hasIP = true
		}
		if ent == "osd.12" {
			hasOSD = true
		}
		if ent == "/data1" {
			hasMount = true
		}
	}

	if !hasNVMe {
		t.Errorf("expected NVMe device /dev/nvme0n1p2 in entities, got: %v", entities)
	}
	if !hasSDA {
		t.Errorf("expected /dev/sda1 in entities, got: %v", entities)
	}
	if !hasDM {
		t.Errorf("expected dm-0 in entities, got: %v", entities)
	}
	if !hasIP {
		t.Errorf("expected 192.168.10.50:6800 in entities, got: %v", entities)
	}
	if !hasOSD {
		t.Errorf("expected osd.12 in entities, got: %v", entities)
	}
	if !hasMount {
		t.Errorf("expected /data1 in entities, got: %v", entities)
	}

	// Check latency & spike metrics
	if metrics == nil {
		t.Fatalf("expected metrics, got nil")
	}
	if metrics.Count != 3 {
		t.Errorf("expected 3 latency measurements, got %d", metrics.Count)
	}
	if metrics.Min != 120.0 {
		t.Errorf("expected min latency 120.0ms, got %f", metrics.Min)
	}
	if metrics.Max != 4500.0 {
		t.Errorf("expected max latency 4500.0ms, got %f", metrics.Max)
	}
	// 4500ms and 1500ms are both >= 1000ms => 2 spikes
	if metrics.SpikeCount != 2 {
		t.Errorf("expected 2 tail latency spikes, got %d", metrics.SpikeCount)
	}
	// P95 among [120, 1500, 4500] should be 4500
	if metrics.P95 != 4500.0 {
		t.Errorf("expected P95 latency 4500.0ms, got %f", metrics.P95)
	}
}
