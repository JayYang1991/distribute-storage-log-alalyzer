package ai

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestQueryPeerLog_NormalAndClockSkew(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test_agent_tools_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// 创建模拟对端日志文件
	osd2Dir := filepath.Join(tempDir, "osd.2")
	if err := os.MkdirAll(osd2Dir, 0755); err != nil {
		t.Fatalf("failed to mkdir: %v", err)
	}

	logContent := strings.Join([]string{
		"2026-10-15 08:00:00.000 [INFO] daemon started successfully",
		"2026-10-15 08:00:15.100 [INFO] peer connection established to osd.1",
		"2026-10-15 08:00:20.500 [WARN] heartbeats delayed 2000ms from 192.168.1.10",
		"2026-10-15 08:00:22.800 [ERROR] heartbeat timeout: peer 192.168.1.10 is dead",
		"2026-10-15 08:00:50.000 [INFO] pg scrub completed",
		"2026-10-15 08:01:45.000 [WARN] clock skew detected with mon.0",
		"2026-10-15 08:05:00.000 [ERROR] disk slow write on /dev/nvme0n1",
	}, "\n")

	if err := os.WriteFile(filepath.Join(osd2Dir, "osd.2.log"), []byte(logContent), 0644); err != nil {
		t.Fatalf("failed to write log: %v", err)
	}

	index, err := BuildArchiveNodeIndex(tempDir)
	if err != nil {
		t.Fatalf("BuildArchiveNodeIndex failed: %v", err)
	}

	// 1. 正常微时间窗口查询 (±30s)
	res, err := QueryPeerLog(tempDir, index, "osd.2", "2026-10-15 08:00:20", 30, "heartbeat", "osd")
	if err != nil {
		t.Fatalf("QueryPeerLog failed: %v", err)
	}
	if len(res.MatchedLines) != 2 {
		t.Fatalf("expected 2 matches, got %d", len(res.MatchedLines))
	}
	if res.StartLine != 3 || res.EndLine != 4 {
		t.Errorf("expected lines L3-L4, got L%d-L%d", res.StartLine, res.EndLine)
	}
	if !strings.Contains(res.Observation, "heartbeat timeout") {
		t.Errorf("observation missing content: %s", res.Observation)
	}
	if len(res.Evidences) != 2 {
		t.Errorf("expected 2 evidences, got %d", len(res.Evidences))
	}

	// 2. 时钟偏移 (Clock Skew) 扩窗验证: 目标设在 08:01:00，默认 ±30s (08:00:30 ~ 08:01:30) 内没有包含 "clock skew" 的日志
	// 但 ±60s (08:00:00 ~ 08:02:00) 包含了 08:01:45 的日志
	resSkew, err := QueryPeerLog(tempDir, index, "osd.2", "2026-10-15 08:01:00", 30, "clock skew", "osd")
	if err != nil {
		t.Fatalf("QueryPeerLog clock skew failed: %v", err)
	}
	if len(resSkew.MatchedLines) == 0 {
		t.Fatalf("expected clock skew expansion to find line, got 0")
	}
	if !strings.Contains(resSkew.Notice, "时钟偏移") {
		t.Errorf("expected notice to mention 时钟偏移, got: %s", resSkew.Notice)
	}

	// 3. 超大时钟偏移 / 远距离兜底: 目标设在 08:30:00 (相差数十分钟)，自动兜底取最近的关键错误
	resFallback, err := QueryPeerLog(tempDir, index, "osd.2", "2026-10-15 08:30:00", 15, "", "osd")
	if err != nil {
		t.Fatalf("QueryPeerLog fallback failed: %v", err)
	}
	if len(resFallback.MatchedLines) == 0 {
		t.Fatalf("expected fallback to find key lines, got 0")
	}
	if !strings.Contains(resFallback.Notice, "时钟偏移较大") {
		t.Errorf("expected notice to mention 较大时钟偏移兜底, got: %s", resFallback.Notice)
	}

	// 4. 沙箱安全边界测试: 阻止相对路径逃逸
	_, errSafe := QueryPeerLog(tempDir, index, "../../etc/passwd", "2026-10-15 08:00:00", 30, "", "")
	if errSafe == nil {
		t.Fatalf("expected error for escaping path, got nil")
	}

	// 5. ListArchiveNodes 测试
	listObs, err := ListArchiveNodes(tempDir, index)
	if err != nil {
		t.Fatalf("ListArchiveNodes failed: %v", err)
	}
	if !strings.Contains(listObs, "osd.2") {
		t.Errorf("expected ListArchiveNodes to contain osd.2, got: %s", listObs)
	}
}
