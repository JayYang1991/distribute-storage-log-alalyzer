package store

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	bolt "go.etcd.io/bbolt"
	"golang.org/x/crypto/bcrypt"
)

// TestLegacyVersionDataSmoothUpgrade 验证从老版本升级上来时：
// 1. 无 Permissions 和 Status 的老用户能够平滑过渡并具备默认权限
// 2. 存量直接存放在 BoltDB 中的历史诊断报告能降级兜底读取
// 3. 老版本数据能够被新版原子级联删除
// 4. 空 cluster_token 旧配置文件能自动平滑兜底
func TestLegacyVersionDataSmoothUpgrade(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "legacy_upgrade_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	dbPath := filepath.Join(tempDir, "analyzer.db")

	// ================= 阶段 1：纯手工模拟老版本初始化与老格式数据写入 =================
	rawDB, err := bolt.Open(dbPath, 0600, &bolt.Options{Timeout: 3 * time.Second})
	if err != nil {
		t.Fatalf("无法创建老版本测试数据库: %v", err)
	}

	pwdHashUser, _ := bcrypt.GenerateFromPassword([]byte("legacy_pass123"), bcrypt.DefaultCost)
	pwdHashAdmin, _ := bcrypt.GenerateFromPassword([]byte("admin_pass123"), bcrypt.DefaultCost)

	err = rawDB.Update(func(tx *bolt.Tx) error {
		// 创建老版本已有的 buckets
		bUsers, _ := tx.CreateBucketIfNotExists([]byte("users"))
		bArchives, _ := tx.CreateBucketIfNotExists([]byte("archives"))
		bReports, _ := tx.CreateBucketIfNotExists([]byte("reports"))
		_, _ = tx.CreateBucketIfNotExists([]byte("shares"))
		_, _ = tx.CreateBucketIfNotExists([]byte("meta_stats"))
		_, _ = tx.CreateBucketIfNotExists([]byte("rules"))
		_, _ = tx.CreateBucketIfNotExists([]byte("categories"))
		_, _ = tx.CreateBucketIfNotExists([]byte("alarms"))
		_, _ = tx.CreateBucketIfNotExists([]byte("nodes"))

		// 1. 写入老版本普通用户 (无 permissions，无 status)
		legacyUserJSON := []byte(`{
			"id": "usr_legacy_001",
			"username": "legacy_user",
			"password_hash": "` + string(pwdHashUser) + `",
			"role": "user",
			"created_at": "2025-01-01T00:00:00Z"
		}`)
		_ = bUsers.Put([]byte("legacy_user"), legacyUserJSON)

		// 2. 写入老版本管理员 (无 permissions，无 status)
		legacyAdminJSON := []byte(`{
			"id": "usr_legacy_admin",
			"username": "legacy_admin",
			"password_hash": "` + string(pwdHashAdmin) + `",
			"role": "admin",
			"created_at": "2025-01-01T00:00:00Z"
		}`)
		_ = bUsers.Put([]byte("legacy_admin"), legacyAdminJSON)

		// 3. 写入老版本归档包
		legacyArcJSON := []byte(`{
			"id": "arc_legacy_001",
			"username": "legacy_user",
			"user_id": "usr_legacy_001",
			"filename": "syslog_legacy.tar.gz",
			"size": 1048576,
			"format": "tar.gz",
			"status": "ready"
		}`)
		_ = bArchives.Put([]byte("arc_legacy_001"), legacyArcJSON)

		// 4. 写入全量存储在 BoltDB 中的老报告 (此时 reports 物理磁盘目录下没有任何文件)
		legacyReportJSON := []byte(`{
			"archive_id": "arc_legacy_001",
			"user_id": "usr_legacy_001",
			"archive_name": "syslog_legacy.tar.gz",
			"total_events": 88,
			"events": [
				{"level": "CRITICAL", "matched_content": "legacy disk sector fail", "timestamp": "2025-01-01 02:00:00"}
			]
		}`)
		_ = bReports.Put([]byte("arc_legacy_001"), legacyReportJSON)

		return nil
	})
	if err != nil {
		t.Fatalf("写入老版本数据失败: %v", err)
	}
	_ = rawDB.Close()

	// 确认 reports 磁盘文件并不存在 (确保测试真正走到 BoltDB 降级兜底路径)
	diskReportPath := filepath.Join(tempDir, "reports", "arc_legacy_001.json")
	if _, err := os.Stat(diskReportPath); !os.IsNotExist(err) {
		t.Fatalf("预期磁盘报告文件不存在")
	}

	// ================= 阶段 2：新版本 Store 加载并验证向前兼容性 =================
	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.ClusterToken = "dist-log-cluster-secret-token"

	newStore, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("新版本 Store 打开老版本数据库失败: %v", err)
	}
	defer newStore.Close()

	// 2.1 验证老用户读取与默认权限兼容性
	u, err := newStore.GetUserByUsername("legacy_user")
	if err != nil || u == nil {
		t.Fatalf("获取老版本用户失败: %v", err)
	}
	if u.Status != "" {
		t.Errorf("老用户原有 Status 应为空字符串，实际: %s", u.Status)
	}
	// 验证密码校验
	if err := bcrypt.CompareHashAndPassword([]byte(u.PasswordHash), []byte("legacy_pass123")); err != nil {
		t.Errorf("老用户密码校验失败: %v", err)
	}
	// 验证权限自动缺省放行
	if !u.HasPermission(model.PermArchiveView) {
		t.Errorf("老版本用户应默认具备查看日志权限")
	}
	if !u.HasPermission(model.PermArchiveUpload) {
		t.Errorf("老版本用户应默认具备上传日志权限")
	}
	if u.HasPermission(model.PermRuleAdd) {
		t.Errorf("老版本普通用户默认不应具备创建规则权限")
	}
	// 验证删除权限
	if !u.CanDeleteArchive("legacy_user") {
		t.Errorf("老版本用户应默认有权删除自己上传的日志包")
	}
	if u.CanDeleteArchive("other_user") {
		t.Errorf("老版本用户不应有权删除他人上传的日志包")
	}

	// 2.2 验证老版本管理员权限
	admin, err := newStore.GetUserByUsername("legacy_admin")
	if err != nil || admin == nil {
		t.Fatalf("获取老版本管理员失败: %v", err)
	}
	if !admin.HasPermission(model.PermRuleAdd) {
		t.Errorf("老版本管理员应具备创建规则权限")
	}
	if !admin.CanDeleteArchive("legacy_user") {
		t.Errorf("老版本管理员应有权删除他人日志包")
	}

	// 2.3 验证历史全量 BoltDB 诊断报告降级读取
	rep, err := newStore.GetReport("arc_legacy_001")
	if err != nil || rep == nil {
		t.Fatalf("新版本读取存量 BoltDB 历史报告失败: %v", err)
	}
	if rep.TotalEvents != 88 {
		t.Errorf("历史报告 TotalEvents 预期 88，实际: %d", rep.TotalEvents)
	}
	if len(rep.Events) != 1 || rep.Events[0].MatchedContent != "legacy disk sector fail" {
		t.Errorf("历史报告 Events 降级反序列化异常: %+v", rep.Events)
	}

	// 2.4 验证老版本归档包读取
	arc, err := newStore.GetArchive("arc_legacy_001")
	if err != nil || arc == nil {
		t.Fatalf("获取老版本归档包失败: %v", err)
	}
	if arc.Filename != "syslog_legacy.tar.gz" {
		t.Errorf("归档包文件名不匹配: %s", arc.Filename)
	}

	// 2.5 验证老版本数据可被新版 DeleteUser 原子级联清理
	if err := newStore.DeleteUser("legacy_user"); err != nil {
		t.Fatalf("新版级联删除老版本用户失败: %v", err)
	}
	if _, err := newStore.GetUserByUsername("legacy_user"); err == nil {
		t.Errorf("老用户已被删除，预期查询失败")
	}
	if _, err := newStore.GetArchive("arc_legacy_001"); err == nil {
		t.Errorf("老归档包已被级联删除，预期查询失败")
	}
	if _, err := newStore.GetReport("arc_legacy_001"); err == nil {
		t.Errorf("老报告已被级联删除，预期查询失败")
	}

	t.Log("✔ 老版本数据向后兼容性验证全部通过！")
}

// TestEmptyClusterTokenConfigFallback 验证旧配置文件缺失或显式留空 cluster_token 时的平滑兜底
func TestEmptyClusterTokenConfigFallback(t *testing.T) {
	tempFile, err := os.CreateTemp("", "legacy_config_*.json")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tempFile.Name())

	// 模拟老版本留空的配置文件
	legacyConfigJSON := []byte(`{
		"role": "worker",
		"port": 8081,
		"cluster_token": ""
	}`)
	_, _ = tempFile.Write(legacyConfigJSON)
	_ = tempFile.Close()

	cfg, err := config.LoadConfig(tempFile.Name())
	if err != nil {
		t.Fatalf("加载旧配置文件失败: %v", err)
	}

	if cfg.ClusterToken != "dist-log-cluster-secret-token" {
		t.Fatalf("旧配置文件 cluster_token 为空时，预期平滑回填默认集群 Token，实际: %q", cfg.ClusterToken)
	}
	t.Log("✔ 旧配置文件空 cluster_token 自动平滑兜底验证通过！")
}
