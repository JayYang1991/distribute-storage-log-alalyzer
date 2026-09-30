package store

import (
	"os"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func TestStoreAuditAndUpgradeLogs(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "store_audit_upgrade_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	st, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	now := time.Now().Truncate(time.Second)

	// 1. 测试保存审计日志
	log1 := &model.AuditLog{
		ID:         "audit_001",
		Timestamp:  now.Add(-2 * time.Minute),
		Username:   "admin",
		UserRole:   "admin",
		ClientIP:   "192.168.1.100",
		UserAgent:  "Mozilla/5.0",
		Module:     "user",
		Action:     "create",
		TargetID:   "u_123",
		TargetDesc: "alice",
		Detail:     "创建用户并分配配额 10GB",
		Status:     "success",
		DurationMs: 15,
	}

	log2 := &model.AuditLog{
		ID:         "audit_002",
		Timestamp:  now.Add(-1 * time.Minute),
		Username:   "alice",
		UserRole:   "user",
		ClientIP:   "192.168.1.101",
		UserAgent:  "curl/7.68.0",
		Module:     "rule",
		Action:     "delete",
		TargetID:   "rule_ceph_01",
		TargetDesc: "Ceph slow request",
		Detail:     "删除自愈规则",
		Status:     "failed",
		ErrorMsg:   "缺少 rule:delete 权限",
		DurationMs: 5,
	}

	log3 := &model.AuditLog{
		ID:         "audit_003",
		Timestamp:  now,
		Username:   "admin",
		UserRole:   "admin",
		ClientIP:   "192.168.1.100",
		UserAgent:  "Mozilla/5.0",
		Module:     "system",
		Action:     "upgrade",
		TargetID:   "v2.1.0",
		TargetDesc: "dist-log-analyzer-v2.1.0.tar.gz",
		Detail:     "全集群平滑升级，升级 3 台计算节点",
		Status:     "success",
		DurationMs: 3500,
	}

	for _, l := range []*model.AuditLog{log1, log2, log3} {
		if err := st.SaveAuditLog(l); err != nil {
			t.Fatalf("SaveAuditLog 失败: %v", err)
		}
	}

	// 2. 测试倒序查询与分页 (默认逆序按时间排列)
	filter := model.AuditLogFilter{
		Page:     1,
		PageSize: 10,
	}
	logs, total, err := st.GetAuditLogs(filter)
	if err != nil {
		t.Fatalf("GetAuditLogs 失败: %v", err)
	}
	if total != 3 {
		t.Fatalf("期望总日志数 3, 实际: %d", total)
	}
	if len(logs) != 3 {
		t.Fatalf("期望返回 3 条日志, 实际: %d", len(logs))
	}
	// 最新的一条应该是 log3
	if logs[0].ID != "audit_003" {
		t.Fatalf("期望逆序第一条为 audit_003, 实际: %s", logs[0].ID)
	}

	// 3. 测试多维度过滤
	// 3.1 模块过滤
	filterMod := model.AuditLogFilter{
		Module:   "user",
		Page:     1,
		PageSize: 10,
	}
	modLogs, modTotal, err := st.GetAuditLogs(filterMod)
	if err != nil || modTotal != 1 || len(modLogs) != 1 || modLogs[0].ID != "audit_001" {
		t.Fatalf("模块过滤失败: total=%d, err=%v", modTotal, err)
	}

	// 3.2 用户过滤
	filterUser := model.AuditLogFilter{
		Username: "alice",
		Page:     1,
		PageSize: 10,
	}
	userLogs, userTotal, err := st.GetAuditLogs(filterUser)
	if err != nil || userTotal != 1 || len(userLogs) != 1 || userLogs[0].ID != "audit_002" {
		t.Fatalf("用户过滤失败: total=%d, err=%v", userTotal, err)
	}

	// 3.3 状态过滤
	filterStatus := model.AuditLogFilter{
		Status:   "failed",
		Page:     1,
		PageSize: 10,
	}
	statusLogs, statusTotal, err := st.GetAuditLogs(filterStatus)
	if err != nil || statusTotal != 1 || len(statusLogs) != 1 || statusLogs[0].ID != "audit_002" {
		t.Fatalf("状态过滤失败: total=%d, err=%v", statusTotal, err)
	}

	// 3.4 关键字模糊匹配
	filterKw := model.AuditLogFilter{
		Keyword:  "平滑升级",
		Page:     1,
		PageSize: 10,
	}
	kwLogs, kwTotal, err := st.GetAuditLogs(filterKw)
	if err != nil || kwTotal != 1 || len(kwLogs) != 1 || kwLogs[0].ID != "audit_003" {
		t.Fatalf("关键字过滤失败: total=%d, err=%v", kwTotal, err)
	}

	// 4. 测试导出 CSV 表格
	csvBytes, err := st.ExportAuditLogsCSV(model.AuditLogFilter{})
	if err != nil {
		t.Fatalf("ExportAuditLogsCSV 失败: %v", err)
	}
	csvContent := string(csvBytes)
	// 校验 UTF-8 BOM
	if !strings.HasPrefix(csvContent, "\xEF\xBB\xBF") {
		t.Fatalf("导出的 CSV 缺少 UTF-8 BOM 头，可能导致 Excel 打开乱码")
	}
	if !strings.Contains(csvContent, "记录时间") || !strings.Contains(csvContent, "audit_003") {
		t.Fatalf("导出的 CSV 内容缺少表头或数据行: %s", csvContent)
	}

	// 5. 测试升级历史持久化
	upLog := &model.UpgradeLog{
		ID:            "upgrade_001",
		UpgradeTime:   now.Add(-10 * time.Minute),
		Operator:      "admin",
		OperatorRole:  "admin",
		ClientIP:      "192.168.1.100",
		PackageName:   "dist-log-analyzer-linux-amd64.tar.gz",
		PackageSize:   45 * 1024 * 1024,
		PackageMD5:    "5d41402abc4b2a76b9719d911017c592",
		DurationMs:    120000,
		Status:        "success",
		ManagerUpgrade: model.ManagerUpgradeResult{
			Status:     "success",
			TargetBin:  "/opt/dist-log-analyzer/bin/dist-log-analyzer",
			BackupFile: "/opt/dist-log-analyzer/bin/dist-log-analyzer.bak",
		},
		WorkerUpgrades: []model.WorkerUpgradeItem{
			{
				NodeID:   "worker_1",
				NodeName: "worker-01",
				IP:       "192.168.1.102",
				Port:     9002,
				Status:   "success",
				Message:  "升级成功",
			},
		},
	}

	if err := st.SaveUpgradeLog(upLog); err != nil {
		t.Fatalf("SaveUpgradeLog 失败: %v", err)
	}

	upLogs, err := st.GetUpgradeLogs()
	if err != nil {
		t.Fatalf("GetUpgradeLogs 失败: %v", err)
	}
	if len(upLogs) != 1 || upLogs[0].ID != "upgrade_001" {
		t.Fatalf("获取升级日志失败: len=%d", len(upLogs))
	}

	singleUpLog, err := st.GetUpgradeLog("upgrade_001")
	if err != nil || singleUpLog == nil || singleUpLog.PackageName != upLog.PackageName {
		t.Fatalf("GetUpgradeLog 单条查询失败: %v", err)
	}
	if len(singleUpLog.WorkerUpgrades) != 1 || singleUpLog.WorkerUpgrades[0].NodeName != "worker-01" {
		t.Fatalf("单条升级记录中 Worker 详情不匹配")
	}

	// 6. 测试清空审计日志 (传入零值清空所有)
	deletedCount, err := st.ClearAuditLogs(time.Time{})
	if err != nil {
		t.Fatalf("ClearAuditLogs 失败: %v", err)
	}
	if deletedCount != 3 {
		t.Fatalf("期望清空 3 条日志, 实际: %d", deletedCount)
	}
	clearedLogs, clearedTotal, err := st.GetAuditLogs(model.AuditLogFilter{Page: 1, PageSize: 10})
	if err != nil || clearedTotal != 0 || len(clearedLogs) != 0 {
		t.Fatalf("清空后日志总数应为 0, 实际: %d", clearedTotal)
	}
}

func TestMatchAuditAction(t *testing.T) {
	cases := []struct {
		itemAction   string
		filterAction string
		expected     bool
	}{
		{"新增术语", "新增术语", true},
		{"新增术语", "add", true},
		{"新增术语", "create", true},
		{"新增术语", "新增", true},
		{"新增术语", "术语", true},
		{"新增术语", "add_term", true},
		{"修改术语", "update", true},
		{"删除术语", "delete", true},
		{"批量导入术语", "import", true},
		{"新增术语", "login", false},
		{"", "add", false},
		{"新增术语", "", true},
	}

	for _, c := range cases {
		actual := MatchAuditAction(c.itemAction, c.filterAction)
		if actual != c.expected {
			t.Errorf("MatchAuditAction(%q, %q) = %v, expected %v", c.itemAction, c.filterAction, actual, c.expected)
		}
	}
}
