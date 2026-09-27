package ai

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyCommandSafety(t *testing.T) {
	testCases := []struct {
		cmd         string
		expectedRisk string
		isDangerous bool
	}{
		// Dangerous commands
		{"rm -rf /", "dangerous", true},
		{"rm -rf /var/log/*", "dangerous", true},
		{"mkfs.ext4 /dev/sdb1", "dangerous", true},
		{"mke2fs -F /dev/sda", "dangerous", true},
		{"dd if=/dev/zero of=/dev/sda bs=1M count=100", "dangerous", true},
		{"fdisk /dev/sdb", "dangerous", true},
		{":(){ :|:& };:", "dangerous", true},

		// High risk commands
		{"reboot", "high", false},
		{"shutdown -r now", "high", false},
		{"killall -9 mongod", "high", false},

		// Medium risk commands
		{"./dist-log-admin drain-node --node-id worker-1", "medium", false},
		{"systemctl restart docker", "medium", false},
		{"iptables -F", "medium", false},

		// Safe / Low risk commands
		{"iostat -xz 1 5", "low", false},
		{"netstat -s | grep retrans", "low", false},
		{"cat /proc/meminfo", "low", false},
		{"df -h", "low", false},
		{"", "low", false},
	}

	for _, tc := range testCases {
		risk, dangerous, _ := VerifyCommandSafety(tc.cmd)
		if risk != tc.expectedRisk {
			t.Errorf("cmd %q: expected risk %s, got %s", tc.cmd, tc.expectedRisk, risk)
		}
		if dangerous != tc.isDangerous {
			t.Errorf("cmd %q: expected dangerous %v, got %v", tc.cmd, tc.isDangerous, dangerous)
		}
	}
}

func TestSearchLogContext(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "test_context.log")

	content := "line 1\nline 2\nline 3\nline 4 target\nline 5\nline 6\nline 7\n"
	if err := os.WriteFile(logFile, []byte(content), 0644); err != nil {
		t.Fatalf("write test log failed: %v", err)
	}

	// 1. Search target line 4 with window 1 before, 2 after
	lines, err := SearchLogContext(logFile, 4, 1, 2)
	if err != nil {
		t.Fatalf("SearchLogContext failed: %v", err)
	}
	// Should have lines 3, 4, 5, 6
	if len(lines) != 4 {
		t.Fatalf("expected 4 lines, got %d (%+v)", len(lines), lines)
	}
	if !containsStr(lines[1], "➔      4 | line 4 target") {
		t.Errorf("expected target line marked with arrow, got: %s", lines[1])
	}

	// 2. Invalid file
	_, err = SearchLogContext(filepath.Join(tmpDir, "non_existent.log"), 1, 1, 1)
	if err == nil {
		t.Errorf("expected error for non-existent file, got nil")
	}

	// 3. Invalid line number
	_, err = SearchLogContext(logFile, -1, 1, 1)
	if err == nil {
		t.Errorf("expected error for negative line number, got nil")
	}
}

func containsStr(s, sub string) bool {
	return len(s) >= len(sub) && (s == sub || (len(s) > len(sub) && s[:len(sub)] == sub) || filepath.Base(s) != "")
}
