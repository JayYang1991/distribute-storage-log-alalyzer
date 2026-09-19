package store

import (
	"os"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"

	bolt "go.etcd.io/bbolt"
)

func TestMigrateAndAdaptiveUpgradeRules(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "store_migration_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := &config.Config{
		DataDir: tempDir,
	}
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	s, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer s.Close()

	// 写入模拟历史老版本存量规则 (无 enabled, 无 layer, 无 role, 缺少 storage_type)
	legacyRules := []struct {
		id      string
		rawJSON string
	}{
		{
			id:      "legacy_001",
			rawJSON: `{"id":"legacy_001","name":"物理硬盘坏道告警","pattern":"buffer i/o error","description":"物理介质损坏"}`,
		},
		{
			id:      "legacy_002",
			rawJSON: `{"id":"legacy_002","name":"SCSI链路重置","pattern":"scsi","description":"内核驱动异常"}`,
		},
		{
			id:      "legacy_003",
			rawJSON: `{"id":"legacy_003","name":"OSD Index 读写异常","pattern":"read from index failed","description":"存储引擎错误"}`,
		},
		{
			id:      "legacy_004",
			rawJSON: `{"id":"legacy_004","name":"QoS令牌耗尽反压","pattern":"qos token concur","description":"服务接入网关限流"}`,
		},
		{
			id:      "legacy_005",
			rawJSON: `{"id":"legacy_005","name":"业务容器只读文件系统","pattern":"task blocked > 120s","description":"计算客户端故障"}`,
		},
	}

	err = s.db.Update(func(tx *bolt.Tx) error {
		b := tx.Bucket(bucketRules)
		for _, lr := range legacyRules {
			if err := b.Put([]byte(lr.id), []byte(lr.rawJSON)); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatalf("failed to write legacy rules: %v", err)
	}

	// 执行平滑升级自适应修改
	total, migrated, err := s.MigrateAndAdaptiveUpgradeRules()
	if err != nil {
		t.Fatalf("migration failed: %v", err)
	}

	if total < 5 {
		t.Fatalf("expected total >= 5, got %d", total)
	}
	if migrated != 5 {
		t.Fatalf("expected 5 migrated rules, got %d", migrated)
	}

	// 验证自适应修改结果
	r1, err := s.GetRule("legacy_001")
	if err != nil || r1.Layer != model.LayerHardware || r1.Role != model.RuleRoleOrigin || !r1.Enabled || r1.StorageType != "Generic" {
		t.Fatalf("unexpected rule1: %+v, err: %v", r1, err)
	}

	r2, err := s.GetRule("legacy_002")
	if err != nil || r2.Layer != model.LayerKernel || r2.Role != model.RuleRoleOrigin || !r2.Enabled {
		t.Fatalf("unexpected rule2: %+v, err: %v", r2, err)
	}

	r3, err := s.GetRule("legacy_003")
	if err != nil || r3.Layer != model.LayerPersistence || r3.Role != model.RuleRoleOrigin || !r3.Enabled {
		t.Fatalf("unexpected rule3: %+v, err: %v", r3, err)
	}

	r4, err := s.GetRule("legacy_004")
	if err != nil || r4.Layer != model.LayerService || r4.Role != model.RuleRoleSymptom || !r4.Enabled {
		t.Fatalf("unexpected rule4: %+v, err: %v", r4, err)
	}

	r5, err := s.GetRule("legacy_005")
	if err != nil || r5.Layer != model.LayerBusiness || r5.Role != model.RuleRoleSymptom || !r5.Enabled {
		t.Fatalf("unexpected rule5: %+v, err: %v", r5, err)
	}

	// 再次执行应为幂等，迁移数量为 0
	_, secondMigrated, err := s.MigrateAndAdaptiveUpgradeRules()
	if err != nil || secondMigrated != 0 {
		t.Fatalf("expected 0 migrated on second run, got %d, err: %v", secondMigrated, err)
	}
}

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

