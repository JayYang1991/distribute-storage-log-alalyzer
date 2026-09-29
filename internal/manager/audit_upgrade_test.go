package manager

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestAuditAndUpgradeAPIs(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "audit_upgrade_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	// 1. 设置不同角色和权限的测试用户
	adminUser := &model.User{
		Username: "admin_user",
		Role:     model.RoleAdmin,
		Status:   "active",
	}
	_ = st.SaveUser(adminUser)
	adminToken := "tok_admin"
	srv.sessions.Store(adminToken, adminUser.Username)

	auditViewerUser := &model.User{
		Username:    "audit_viewer",
		Role:        model.RoleUser,
		Status:      "active",
		Permissions: []string{model.PermAuditView, model.PermUpgradeView},
	}
	_ = st.SaveUser(auditViewerUser)
	auditViewerToken := "tok_audit_viewer"
	srv.sessions.Store(auditViewerToken, auditViewerUser.Username)

	auditExporterUser := &model.User{
		Username:    "audit_exporter",
		Role:        model.RoleUser,
		Status:      "active",
		Permissions: []string{model.PermAuditView, model.PermAuditExport},
	}
	_ = st.SaveUser(auditExporterUser)
	auditExporterToken := "tok_audit_exporter"
	srv.sessions.Store(auditExporterToken, auditExporterUser.Username)

	plainUser := &model.User{
		Username:    "plain_user",
		Role:        model.RoleUser,
		Status:      "active",
		Permissions: []string{model.PermRuleView},
	}
	_ = st.SaveUser(plainUser)
	plainToken := "tok_plain"
	srv.sessions.Store(plainToken, plainUser.Username)

	// ----------------------------------------------------
	// 2. 测试 /api/audit/modules
	// ----------------------------------------------------
	t.Run("GET /api/audit/modules", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/audit/modules", nil)
		req.Header.Set("Authorization", "Bearer "+auditViewerToken)
		w := httptest.NewRecorder()
		srv.handleAuditModules(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("期望状态码 200，实际: %d", w.Code)
		}

		var modules []struct {
			Name    string   `json:"name"`
			Actions []string `json:"actions"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &modules); err != nil {
			t.Fatalf("反序列化模块元数据失败: %v", err)
		}
		if len(modules) == 0 {
			t.Errorf("模块元数据列表不能为空")
		}
	})

	// ----------------------------------------------------
	// 3. 测试权限控制：/api/audit/logs & /api/audit/export & /api/audit/clear
	// ----------------------------------------------------
	t.Run("Audit Permission Check", func(t *testing.T) {
		// 无 audit:view 权限的用户访问 /api/audit/logs 应该被拒绝 403
		req := httptest.NewRequest(http.MethodGet, "/api/audit/logs", nil)
		req.Header.Set("Authorization", "Bearer "+plainToken)
		w := httptest.NewRecorder()
		srv.handleAuditLogs(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("普通用户无 audit:view 权限期望 403，实际: %d", w.Code)
		}

		// 有 audit:view 权限的用户访问 /api/audit/logs 应该成功 200
		req = httptest.NewRequest(http.MethodGet, "/api/audit/logs", nil)
		req.Header.Set("Authorization", "Bearer "+auditViewerToken)
		w = httptest.NewRecorder()
		srv.handleAuditLogs(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("具有 audit:view 用户期望 200，实际: %d", w.Code)
		}

		// audit_viewer 无 audit:export 权限导出审计日志应该返回 403
		req = httptest.NewRequest(http.MethodGet, "/api/audit/export", nil)
		req.Header.Set("Authorization", "Bearer "+auditViewerToken)
		w = httptest.NewRecorder()
		srv.handleAuditExport(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("无 audit:export 权限用户期望 403，实际: %d", w.Code)
		}

		// audit_exporter 有 audit:export 权限导出审计日志应该返回 200
		req = httptest.NewRequest(http.MethodGet, "/api/audit/export", nil)
		req.Header.Set("Authorization", "Bearer "+auditExporterToken)
		w = httptest.NewRecorder()
		srv.handleAuditExport(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("具有 audit:export 权限用户期望 200，实际: %d", w.Code)
		}

		// 非管理员尝试清除日志应该返回 403
		clearPayload := []byte(`{"days": 30}`)
		req = httptest.NewRequest(http.MethodPost, "/api/audit/clear", bytes.NewReader(clearPayload))
		req.Header.Set("Authorization", "Bearer "+auditViewerToken)
		w = httptest.NewRecorder()
		srv.handleAuditClear(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("非管理员尝试清除审计日志期望 403，实际: %d", w.Code)
		}
	})

	// ----------------------------------------------------
	// 4. 测试变更操作自动记录审计日志
	// ----------------------------------------------------
	t.Run("Mutating Actions Trigger Audit Logs", func(t *testing.T) {
		// (1) 创建规则
		rulePayload := []byte(`{
			"name": "OSD下线故障",
			"storage_type": "Generic",
			"pattern": "osd\\.\\d+ marked down",
			"severity": "CRITICAL",
			"description": "测试审计-OSD下线",
			"suggestion": "排查网络或硬件"
		}`)
		req := httptest.NewRequest(http.MethodPost, "/api/rules", bytes.NewReader(rulePayload))
		req.Header.Set("Authorization", "Bearer "+adminToken)
		w := httptest.NewRecorder()
		srv.handleRules(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("创建规则失败: %d %s", w.Code, w.Body.String())
		}

		var createdRule model.Rule
		if err := json.Unmarshal(w.Body.Bytes(), &createdRule); err != nil {
			t.Fatalf("解析创建规则响应失败: %v", err)
		}

		// (2) 修改规则
		createdRule.Description = "测试审计-修改规则描述"
		updatePayload, _ := json.Marshal(createdRule)
		req = httptest.NewRequest(http.MethodPut, "/api/rules/"+createdRule.ID, bytes.NewReader(updatePayload))
		req.Header.Set("Authorization", "Bearer "+adminToken)
		w = httptest.NewRecorder()
		srv.handleRuleItem(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("修改规则失败: %d %s", w.Code, w.Body.String())
		}

		// (3) 删除规则
		req = httptest.NewRequest(http.MethodDelete, "/api/rules/"+createdRule.ID, nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		w = httptest.NewRecorder()
		srv.handleRuleItem(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("删除规则失败: %d %s", w.Code, w.Body.String())
		}

		// (4) 检查审计日志是否完整拦截并记录
		auditResp, total, err := st.GetAuditLogs(model.AuditLogFilter{
			Module:   "故障规则",
			Page:     1,
			PageSize: 10,
		})
		if err != nil {
			t.Fatalf("获取审计日志失败: %v", err)
		}
		if total < 3 {
			t.Fatalf("期望至少记录 3 条规则变更审计日志，实际 total=%d", total)
		}

		// 验证最新日志是 删除规则
		if auditResp[0].Action != "删除规则" {
			t.Errorf("最新操作期望为 删除规则，实际: %s", auditResp[0].Action)
		}
		if auditResp[0].Username != "admin_user" {
			t.Errorf("操作人期望为 admin_user，实际: %s", auditResp[0].Username)
		}
	})

	// ----------------------------------------------------
	// 5. 测试审计日志 CSV 导出 (UTF-8 BOM)
	// ----------------------------------------------------
	t.Run("Audit Logs CSV Export with UTF-8 BOM", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/audit/export", nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		w := httptest.NewRecorder()
		srv.handleAuditExport(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("导出审计日志期望 200，实际: %d", w.Code)
		}

		bodyBytes := w.Body.Bytes()
		// 校验 UTF-8 BOM
		if len(bodyBytes) < 3 || bodyBytes[0] != 0xEF || bodyBytes[1] != 0xBB || bodyBytes[2] != 0xBF {
			t.Fatalf("CSV 导出必须携带 UTF-8 BOM (0xEF, 0xBB, 0xBF)")
		}

		// 解析 CSV 内容
		csvReader := csv.NewReader(bytes.NewReader(bodyBytes[3:]))
		records, err := csvReader.ReadAll()
		if err != nil {
			t.Fatalf("解析导出的 CSV 失败: %v", err)
		}
		if len(records) < 2 {
			t.Fatalf("CSV 记录应包含表头和至少一条数据，实际行数: %d", len(records))
		}

		header := records[0]
		expectedHeader := "操作流水号,记录时间,操作用户,用户角色,客户端IP,功能模块,操作动作,目标资源ID,变更说明摘要,详细参数/报文,执行状态,错误信息,耗时(ms)"
		if strings.Join(header, ",") != expectedHeader {
			t.Errorf("CSV 表头不匹配:\n期望: %s\n实际: %s", expectedHeader, strings.Join(header, ","))
		}
	})

	// ----------------------------------------------------
	// 6. 测试系统升级日志 API
	// ----------------------------------------------------
	t.Run("System Upgrade Logs APIs", func(t *testing.T) {
		// 模拟写入升级日志
		upgradeLog := &model.UpgradeLog{
			ID:          "upg-test-001",
			UpgradeTime: time.Now(),
			Operator:    "admin_user",
			ClientIP:    "127.0.0.1",
			PackageName: "dist-analyzer-v2.0.0.tar.gz",
			PackageSize: 10485760,
			PackageMD5:  "d41d8cd98f00b204e9800998ecf8427e",
			Status:      "success",
			Message:     "升级完成",
			DurationMs:  15500,
			ManagerUpgrade: model.ManagerUpgradeResult{
				TargetBin:  "/usr/local/bin/dist-analyzer",
				BackupFile: "/usr/local/bin/dist-analyzer.bak",
				Status:     "success",
			},
			WorkerUpgrades: []model.WorkerUpgradeItem{
				{
					NodeID:  "worker-1",
					IP:      "192.168.1.101",
					Port:    9001,
					Status:  "success",
					Message: "升级成功",
				},
			},
		}
		if err := st.SaveUpgradeLog(upgradeLog); err != nil {
			t.Fatalf("保存升级日志失败: %v", err)
		}

		// (a) 普通用户无 upgrade:view 权限获取升级日志
		req := httptest.NewRequest(http.MethodGet, "/api/system/upgrade/logs", nil)
		req.Header.Set("Authorization", "Bearer "+plainToken)
		w := httptest.NewRecorder()
		srv.handleSystemUpgradeLogs(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("无 upgrade:view 权限期望 403，实际: %d", w.Code)
		}

		// (b) 具有 upgrade:view 权限获取列表
		req = httptest.NewRequest(http.MethodGet, "/api/system/upgrade/logs", nil)
		req.Header.Set("Authorization", "Bearer "+auditViewerToken)
		w = httptest.NewRecorder()
		srv.handleSystemUpgradeLogs(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("具有 upgrade:view 获取升级日志期望 200，实际: %d", w.Code)
		}

		var logs []model.UpgradeLog
		if err := json.Unmarshal(w.Body.Bytes(), &logs); err != nil {
			t.Fatalf("反序列化升级日志列表失败: %v", err)
		}
		if len(logs) == 0 {
			t.Errorf("升级日志列表不能为空")
		}

		// (c) 获取单条详情
		req = httptest.NewRequest(http.MethodGet, "/api/system/upgrade/logs/detail?id=upg-test-001", nil)
		req.Header.Set("Authorization", "Bearer "+auditViewerToken)
		w = httptest.NewRecorder()
		srv.handleSystemUpgradeLogDetail(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("获取升级日志详情期望 200，实际: %d", w.Code)
		}

		var detailLog model.UpgradeLog
		if err := json.Unmarshal(w.Body.Bytes(), &detailLog); err != nil {
			t.Fatalf("反序列化升级日志详情失败: %v", err)
		}
		if detailLog.ID != "upg-test-001" {
			t.Errorf("升级日志 ID 不匹配，期望 upg-test-001，实际: %s", detailLog.ID)
		}
		if len(detailLog.WorkerUpgrades) != 1 || detailLog.WorkerUpgrades[0].NodeID != "worker-1" {
			t.Errorf("Worker 升级明细不符合预期: %+v", detailLog.WorkerUpgrades)
		}
	})

	// ----------------------------------------------------
	// 7. 测试清除审计日志 API
	// ----------------------------------------------------
	t.Run("POST /api/audit/clear", func(t *testing.T) {
		futureTime := time.Now().Add(24 * time.Hour).Format("2006-01-02 15:04:05")
		clearPayload := []byte(`{"before": "` + futureTime + `"}`)
		req := httptest.NewRequest(http.MethodPost, "/api/audit/clear", bytes.NewReader(clearPayload))
		req.Header.Set("Authorization", "Bearer "+adminToken)
		w := httptest.NewRecorder()
		srv.handleAuditClear(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("管理员清除审计日志期望 200，实际: %d %s", w.Code, w.Body.String())
		}

		// 清理后，应该只剩下 1 条审计日志（即刚才执行“清除审计日志”动作本身的审计记录）
		logs, total, err := st.GetAuditLogs(model.AuditLogFilter{
			Page:     1,
			PageSize: 100,
		})
		if err != nil {
			t.Fatalf("查询清理后审计日志失败: %v", err)
		}
		if total != 1 || len(logs) != 1 {
			t.Errorf("清理全部后期望仅保留当前清除操作的 1 条审计日志，实际 total=%d, len=%d", total, len(logs))
		}
		if logs[0].Action != "清理审计日志" {
			t.Errorf("最新操作期望为 清理审计日志，实际: %s", logs[0].Action)
		}
	})
}
