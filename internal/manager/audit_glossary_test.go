package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestAuditGlossaryOperations(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "audit_glossary_test_*")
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

	adminUser := &model.User{
		Username: "admin_audit_tester",
		Role:     model.RoleAdmin,
	}
	_ = st.SaveUser(adminUser)
	adminToken := "tok_admin_audit"
	srv.sessions.Store(adminToken, adminUser.Username)

	// 1. 获取初始词库
	initialTerms, _ := st.GetAIGlossary()

	// ----------------------------------------------------
	// 测试用例 1: 用户新增专有术语并验证变更审计日志
	// ----------------------------------------------------
	t.Run("Audit Log Recorded On Term Addition", func(t *testing.T) {
		newTerm := model.AIGlossaryTerm{
			Term:           "LEASE_RENEW",
			FullName:       "租约主动续订",
			StorageType:    "Generic",
			Module:         "MetaServer",
			Definition:     "主节点在租约半周期时发起的探针保活续租操作",
			FailureImpact:  "续约失败将导致租约提前过期或退位",
			CommonPatterns: []string{"lease renew failed", "lease_renew_timeout"},
		}

		updatedGlossary := append(initialTerms, newTerm)
		payload := map[string]interface{}{
			"glossary": updatedGlossary,
		}
		body, _ := json.Marshal(payload)

		req := httptest.NewRequest(http.MethodPost, "/api/ai/knowledge", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+adminToken)
		w := httptest.NewRecorder()
		srv.handleAIKnowledge(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("保存知识库失败: %d, %s", w.Code, w.Body.String())
		}

		// 查询操作审计日志
		filter := model.AuditLogFilter{
			Module: "AI知识库",
			Action: "新增术语",
		}
		logs, total, err := st.GetAuditLogs(filter)
		if err != nil {
			t.Fatalf("查询审计日志失败: %v", err)
		}
		if total == 0 || len(logs) == 0 {
			t.Fatalf("期望查询到【新增术语】审计记录，实际为空 (total: %d)", total)
		}

		found := false
		for _, log := range logs {
			if log.TargetID == "LEASE_RENEW" && log.Module == "AI知识库" && log.Action == "新增术语" {
				found = true
				if log.Username != adminUser.Username {
					t.Errorf("操作用户期望为 %s, 实际为 %s", adminUser.Username, log.Username)
				}
				break
			}
		}
		if !found {
			t.Fatalf("未找到 TargetID 为 LEASE_RENEW 的新增术语审计记录: %+v", logs)
		}
	})

	// ----------------------------------------------------
	// 测试用例 2: 用户修改专有术语并验证变更审计日志
	// ----------------------------------------------------
	t.Run("Audit Log Recorded On Term Modification", func(t *testing.T) {
		terms, _ := st.GetAIGlossary()
		for i := range terms {
			if terms[i].Term == "LEASE_RENEW" {
				terms[i].Definition = "主节点在租约半周期发起的精细化保活续租机制，保障高可用"
				break
			}
		}
		payload := map[string]interface{}{
			"glossary": terms,
		}
		body, _ := json.Marshal(payload)

		req := httptest.NewRequest(http.MethodPost, "/api/ai/knowledge", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+adminToken)
		w := httptest.NewRecorder()
		srv.handleAIKnowledge(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("修改知识库失败: %d, %s", w.Code, w.Body.String())
		}

		filter := model.AuditLogFilter{
			Module: "AI知识库",
			Action: "修改术语",
		}
		logs, total, err := st.GetAuditLogs(filter)
		if err != nil {
			t.Fatalf("查询修改审计日志失败: %v", err)
		}
		if total == 0 || len(logs) == 0 {
			t.Fatalf("期望查询到【修改术语】审计记录，实际为空")
		}
		if logs[0].TargetID != "LEASE_RENEW" {
			t.Errorf("最新修改术语目标ID期望为 LEASE_RENEW, 实际为 %s", logs[0].TargetID)
		}
	})

	// ----------------------------------------------------
	// 测试用例 3: 用户删除专有术语并验证变更审计日志
	// ----------------------------------------------------
	t.Run("Audit Log Recorded On Term Deletion", func(t *testing.T) {
		terms, _ := st.GetAIGlossary()
		var filtered []model.AIGlossaryTerm
		for _, tItem := range terms {
			if tItem.Term != "LEASE_RENEW" {
				filtered = append(filtered, tItem)
			}
		}
		payload := map[string]interface{}{
			"glossary": filtered,
		}
		body, _ := json.Marshal(payload)

		req := httptest.NewRequest(http.MethodPost, "/api/ai/knowledge", bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+adminToken)
		w := httptest.NewRecorder()
		srv.handleAIKnowledge(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("删除术语后保存失败: %d, %s", w.Code, w.Body.String())
		}

		filter := model.AuditLogFilter{
			Module: "AI知识库",
			Action: "删除术语",
		}
		logs, total, err := st.GetAuditLogs(filter)
		if err != nil {
			t.Fatalf("查询删除审计日志失败: %v", err)
		}
		if total == 0 || len(logs) == 0 {
			t.Fatalf("期望查询到【删除术语】审计记录，实际为空")
		}
		if logs[0].TargetID != "LEASE_RENEW" {
			t.Errorf("删除术语目标ID期望为 LEASE_RENEW, 实际为 %s", logs[0].TargetID)
		}
	})

	// ----------------------------------------------------
	// 测试用例 4: 审计模块中英文双向兼容与 list/logs 兼容返回
	// ----------------------------------------------------
	t.Run("Audit Logs API Query With Module AI知识库 and Compatibility", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/audit/logs?module=AI%E7%9F%A5%E8%AF%86%E5%BA%93", nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		w := httptest.NewRecorder()
		srv.handleAuditLogs(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("查询审计日志 API 失败: %d, %s", w.Code, w.Body.String())
		}

		var resp struct {
			Logs  []model.AuditLog `json:"logs"`
			List  []model.AuditLog `json:"list"`
			Total int              `json:"total"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)

		if resp.Total < 3 {
			t.Fatalf("期望查询到至少 3 条 AI知识库审计日志 (新增、修改、删除), 实际: %d 条", resp.Total)
		}
		if len(resp.Logs) != len(resp.List) || len(resp.List) == 0 {
			t.Fatalf("期望 list 字段与 logs 字段均有值且长度一致, logs: %d, list: %d", len(resp.Logs), len(resp.List))
		}
	})

	// ----------------------------------------------------
	// 测试用例 5: 动作别名匹配 (action=add, action=新增, action=新增术语)
	// ----------------------------------------------------
	t.Run("Audit Logs Query Action Aliases Matching", func(t *testing.T) {
		testActions := []string{"新增术语", "add", "新增", "create", "add_term"}
		for _, act := range testActions {
			req := httptest.NewRequest(http.MethodGet, "/api/audit/logs?module=AI%E7%9F%A5%E8%AF%86%E5%BA%93&action="+act, nil)
			req.Header.Set("Authorization", "Bearer "+adminToken)
			w := httptest.NewRecorder()
			srv.handleAuditLogs(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("查询 action=%s 失败: %d", act, w.Code)
			}
			var resp struct {
				Logs  []model.AuditLog `json:"logs"`
				List  []model.AuditLog `json:"list"`
				Total int              `json:"total"`
			}
			_ = json.Unmarshal(w.Body.Bytes(), &resp)
			if resp.Total == 0 || len(resp.Logs) == 0 {
				t.Errorf("期望通过动作别名 [%s] 检索出新增术语日志，实际为空", act)
			} else {
				if resp.Logs[0].Action != "新增术语" {
					t.Errorf("检索结果首条动作期望为 '新增术语', 实际为 '%s'", resp.Logs[0].Action)
				}
			}
		}
	})
}
