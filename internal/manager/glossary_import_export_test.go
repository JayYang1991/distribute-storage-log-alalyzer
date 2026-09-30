package manager

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestAIGlossaryExportAndImportWithDeduplication(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "glossary_test_*")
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

	// 1. 设置测试用户与会话
	adminUser := &model.User{
		Username: "admin_tester",
		Role:     model.RoleAdmin,
	}
	_ = st.SaveUser(adminUser)
	adminToken := "tok_admin_glossary"
	srv.sessions.Store(adminToken, adminUser.Username)

	normalUser := &model.User{
		Username: "normal_tester",
		Role:     model.RoleUser,
	}
	_ = st.SaveUser(normalUser)
	normalToken := "tok_normal_glossary"
	srv.sessions.Store(normalToken, normalUser.Username)

	// ----------------------------------------------------
	// 2. 测试导出：未登录拒绝 (401)，登录后成功导出 CSV (带 UTF-8 BOM)
	// ----------------------------------------------------
	t.Run("Export Without Auth", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, "/api/ai/glossary/export", nil)
		w := httptest.NewRecorder()
		srv.handleAIGlossaryExport(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("未登录导出期望返回 401, 实际返回: %d", w.Code)
		}
	})

	t.Run("Export Default Glossary When Empty", func(t *testing.T) {
		// 清空词库以测试空词库默认模板导出
		_ = st.SaveAIGlossary([]model.AIGlossaryTerm{})

		req := httptest.NewRequest(http.MethodGet, "/api/ai/glossary/export", nil)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		w := httptest.NewRecorder()
		srv.handleAIGlossaryExport(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("导出期望 200, 实际: %d, 响应: %s", w.Code, w.Body.String())
		}

		body := w.Body.Bytes()
		// 校验 UTF-8 BOM (0xEF, 0xBB, 0xBF)
		if len(body) < 3 || body[0] != 0xEF || body[1] != 0xBB || body[2] != 0xBF {
			t.Fatalf("CSV 导出必须携带 UTF-8 BOM 前缀")
		}

		content := string(body)
		if !strings.Contains(content, "term,full_name,module,definition,failure_impact,common_patterns") {
			t.Fatalf("CSV 缺少标准列头: %s", content)
		}
		// 空库时导出内置默认词典示例
		if !strings.Contains(content, "CHUNK_SEAL") && !strings.Contains(content, "分块定稿") {
			t.Fatalf("空词典时应导出默认领域词条示例")
		}
	})

	// ----------------------------------------------------
	// 3. 测试导入权限：非 Admin 用户应返回 403 Forbidden
	// ----------------------------------------------------
	t.Run("Import Forbidden for Normal User", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/ai/glossary/import", strings.NewReader("[]"))
		req.Header.Set("Authorization", "Bearer "+normalToken)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.handleAIGlossaryImport(w, req)

		if w.Code != http.StatusForbidden {
			t.Fatalf("普通用户导入应返回 403, 实际: %d", w.Code)
		}
	})

	// ----------------------------------------------------
	// 4. 测试 CSV 批量导入 (中英文别名表头、多分隔符特征词、UTF-8 BOM)
	// ----------------------------------------------------
	t.Run("Import From CSV With Aliased Headers", func(t *testing.T) {
		csvContent := "\xef\xbb\xbf" + `术语,全称,所属模块,机理定义,故障影响,常见特征模式
LEASE_EXPIRE,租约到期,MetaServer,元数据租约超时自动失效,导致写操作被拒或触发选主,"lease expired; lease timeout"
IO_BARRIER,IO屏障,StorageEngine,磁盘写屏障控制刷盘顺序,屏障写入超时将阻断后续写队列,"io_barrier_timeout; barrier wait error"
`
		bodyBuf := &bytes.Buffer{}
		writer := multipart.NewWriter(bodyBuf)
		part, err := writer.CreateFormFile("file", "test_glossary.csv")
		if err != nil {
			t.Fatalf("创建 FormFile 失败: %v", err)
		}
		_, _ = part.Write([]byte(csvContent))
		_ = writer.Close()

		req := httptest.NewRequest(http.MethodPost, "/api/ai/glossary/import", bodyBuf)
		req.Header.Set("Authorization", "Bearer "+adminToken)
		req.Header.Set("Content-Type", writer.FormDataContentType())
		w := httptest.NewRecorder()
		srv.handleAIGlossaryImport(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("CSV 导入失败: %d, %s", w.Code, w.Body.String())
		}

		var resp map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)

		if added := int(resp["added_count"].(float64)); added != 2 {
			t.Fatalf("首次导入期望新增 2 条, 实际: %d", added)
		}

		// 检查数据库持久化
		terms, _ := st.GetAIGlossary()
		if len(terms) != 2 {
			t.Fatalf("数据库词典条目期望 2 条, 实际: %d", len(terms))
		}
		if terms[0].Term != "LEASE_EXPIRE" || len(terms[0].CommonPatterns) != 2 {
			t.Fatalf("词条字段解析不正确: %+v", terms[0])
		}
	})

	// ----------------------------------------------------
	// 5. 测试导入去重与更新策略 (不区分大小写 Term 匹配)
	// ----------------------------------------------------
	t.Run("Import Deduplication And Update", func(t *testing.T) {
		// 再次导入：
		// 1) LEASE_EXPIRE：内容完全相同 -> 期望 skipped
		// 2) lease_expire (大小写不敏感匹配)：但修改了机理定义 -> 期望 updated
		// 3) NEW_TERM：全新术语 -> 期望 added
		jsonBody := `[
			{
				"term": "LEASE_EXPIRE",
				"full_name": "租约到期",
				"module": "MetaServer",
				"definition": "元数据租约超时自动失效并触发租约回收",
				"failure_impact": "导致写操作被拒或触发选主",
				"common_patterns": ["lease expired", "lease timeout"]
			},
			{
				"term": "io_barrier",
				"full_name": "IO屏障",
				"module": "StorageEngine",
				"definition": "磁盘写屏障控制刷盘顺序",
				"failure_impact": "屏障写入超时将阻断后续写队列",
				"common_patterns": ["io_barrier_timeout", "barrier wait error"]
			},
			{
				"term": "HEARTBEAT_LOST",
				"full_name": "节点心跳丢失",
				"module": "ClusterManager",
				"definition": "连续多次探测周期未能收到节点存活保活包",
				"failure_impact": "触发节点失联剔除与副本迁移重建",
				"common_patterns": ["heartbeat lost", "node disconnected"]
			}
		]`

		req := httptest.NewRequest(http.MethodPost, "/api/ai/glossary/import", strings.NewReader(jsonBody))
		req.Header.Set("Authorization", "Bearer "+adminToken)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.handleAIGlossaryImport(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("JSON 导入失败: %d, %s", w.Code, w.Body.String())
		}

		var resp map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)

		added := int(resp["added_count"].(float64))
		updated := int(resp["updated_count"].(float64))
		skipped := int(resp["skipped_count"].(float64))

		if added != 1 {
			t.Errorf("新增期望 1 条(HEARTBEAT_LOST), 实际: %d", added)
		}
		if updated != 1 {
			t.Errorf("更新期望 1 条(LEASE_EXPIRE机理定义修改), 实际: %d", updated)
		}
		if skipped != 1 {
			t.Errorf("跳过期望 1 条(io_barrier不区分大小写且无变更), 实际: %d", skipped)
		}

		// 检查最终条目数
		terms, _ := st.GetAIGlossary()
		if len(terms) != 3 {
			t.Fatalf("去重后总词条数期望 3 条, 实际: %d", len(terms))
		}

		// 验证更新的内容生效
		for _, tItem := range terms {
			if strings.EqualFold(tItem.Term, "LEASE_EXPIRE") {
				if tItem.Definition != "元数据租约超时自动失效并触发租约回收" {
					t.Fatalf("更新字段未生效: %s", tItem.Definition)
				}
			}
		}
	})

	// ----------------------------------------------------
	// 6. 测试完全重复导入全部跳过
	// ----------------------------------------------------
	t.Run("Reimport Exact Same Terms All Skipped", func(t *testing.T) {
		terms, _ := st.GetAIGlossary()
		jsonData, _ := json.Marshal(map[string]interface{}{
			"glossary": terms,
		})

		req := httptest.NewRequest(http.MethodPost, "/api/ai/glossary/import", bytes.NewReader(jsonData))
		req.Header.Set("Authorization", "Bearer "+adminToken)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.handleAIGlossaryImport(w, req)

		if w.Code != http.StatusOK {
			t.Fatalf("完全重复导入失败: %d, %s", w.Code, w.Body.String())
		}

		var resp map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)

		added := int(resp["added_count"].(float64))
		updated := int(resp["updated_count"].(float64))
		skipped := int(resp["skipped_count"].(float64))

		if added != 0 || updated != 0 || skipped != 3 {
			t.Fatalf("完全重复导入期望 0 新增, 0 更新, 3 跳过, 实际: added=%d, updated=%d, skipped=%d", added, updated, skipped)
		}
	})
}
