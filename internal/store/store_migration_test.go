package store

import (
	"os"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func TestClusterArchiveStatsIncremental(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "store_stats_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	cfg := &config.Config{
		DataDir: tempDir,
	}
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "password123"

	s, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer s.Close()

	// 1. 初始状态归档数为 0，字节数为 0
	c, b, err := s.GetArchiveStats()
	if err != nil {
		t.Fatalf("GetArchiveStats failed: %v", err)
	}
	if c != 0 || b != 0 {
		t.Fatalf("初始状态统计期望 0, 0，实际: %d, %d", c, b)
	}

	// 2. 保存新增归档 1
	arc1 := &model.LogArchive{
		ID:       "arc_001",
		Filename: "node1_log.tar.gz",
		Size:     1024 * 1024, // 1MB
		Username: "user",
	}
	if err := s.SaveArchive(arc1); err != nil {
		t.Fatalf("SaveArchive arc1 failed: %v", err)
	}

	c, b, _ = s.GetArchiveStats()
	if c != 1 || b != 1024*1024 {
		t.Fatalf("新增 arc1 后统计不匹配: 期望 1, %d，实际: %d, %d", 1024*1024, c, b)
	}

	// 3. 保存新增归档 2
	arc2 := &model.LogArchive{
		ID:       "arc_002",
		Filename: "node2_log.tar.gz",
		Size:     2 * 1024 * 1024, // 2MB
		Username: "user",
	}
	if err := s.SaveArchive(arc2); err != nil {
		t.Fatalf("SaveArchive arc2 failed: %v", err)
	}

	c, b, _ = s.GetArchiveStats()
	if c != 2 || b != 3*1024*1024 {
		t.Fatalf("新增 arc2 后统计不匹配: 期望 2, %d，实际: %d, %d", 3*1024*1024, c, b)
	}

	// 4. 更新归档 1（大小由 1MB 变为 1.5MB）
	arc1.Size = 1536 * 1024
	if err := s.SaveArchive(arc1); err != nil {
		t.Fatalf("Update arc1 failed: %v", err)
	}

	c, b, _ = s.GetArchiveStats()
	if c != 2 || b != (1536+2048)*1024 {
		t.Fatalf("更新 arc1 后大小增量不匹配: 期望 2, %d，实际: %d, %d", (1536+2048)*1024, c, b)
	}

	// 5. 删除归档 2
	if err := s.DeleteArchive(arc2.ID, "user", true); err != nil {
		t.Fatalf("DeleteArchive arc2 failed: %v", err)
	}

	c, b, _ = s.GetArchiveStats()
	if c != 1 || b != 1536*1024 {
		t.Fatalf("删除 arc2 后统计不匹配: 期望 1, %d，实际: %d, %d", 1536*1024, c, b)
	}
}

