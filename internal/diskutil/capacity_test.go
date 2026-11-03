package diskutil

import (
	"os"
	"testing"
)

func TestGetDiskCapacity(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "diskutil-capacity-test-*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cap, err := GetDiskCapacity(tempDir)
	if err != nil {
		t.Fatalf("GetDiskCapacity returned error: %v", err)
	}

	if cap.TotalBytes <= 0 {
		t.Errorf("expected positive TotalBytes, got %d", cap.TotalBytes)
	}
	if cap.FreeBytes < 0 || cap.FreeBytes > cap.TotalBytes {
		t.Errorf("unexpected FreeBytes %d (total: %d)", cap.FreeBytes, cap.TotalBytes)
	}
	if cap.UsedBytes < 0 || cap.UsedBytes > cap.TotalBytes {
		t.Errorf("unexpected UsedBytes %d (total: %d)", cap.UsedBytes, cap.TotalBytes)
	}
	if cap.UsedPercent < 0 || cap.UsedPercent > 100 {
		t.Errorf("unexpected UsedPercent %f", cap.UsedPercent)
	}
}
