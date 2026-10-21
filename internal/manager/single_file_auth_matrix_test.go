package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

// TestSingleFileAuthMatrix_FullCoverage covers shared archive access and rejects
// missing read permission before any LLM call. Session data remains user scoped.
func TestSingleFileAuthMatrix_FullCoverage(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. 启动 Mock LLM 服务，严格监控并统计大模型实际调用次数
	var llmCallCount atomic.Int64
	mockLLMServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCallCount.Add(1)
		w.Header().Set("Content-Type", "application/json")
		// 返回合法的流式或单次响应
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"delta":   map[string]string{"content": "mock ai analysis response"},
					"message": map[string]string{"content": "mock ai analysis response"},
				},
			},
		})
	}))
	defer mockLLMServer.Close()

	// 2. 初始化 Config, Store 和 Server
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  mockLLMServer.URL,
		Model:    "mock-test-model",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建测试 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	// 3. 创建测试用户矩阵
	// User 1: Alice (普通活跃用户，拥有 PermArchiveView 权限)
	aliceToken := "token-alice"
	aliceUser := &model.User{
		ID:          "uid-alice",
		Username:    "alice",
		Role:        model.RoleUser,
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(aliceUser)
	srv.sessions.Store(aliceToken, aliceUser.Username)

	// User 2: Bob (普通活跃用户，拥有 PermArchiveView 权限)
	bobToken := "token-bob"
	bobUser := &model.User{
		ID:          "uid-bob",
		Username:    "bob",
		Role:        model.RoleUser,
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(bobUser)
	srv.sessions.Store(bobToken, bobUser.Username)
	deniedToken := "token-no-archive-view"
	if err := st.SaveUser(&model.User{ID: "uid-no-view", Username: "no-view", Role: model.RoleUser, Status: "active", Permissions: []string{model.PermSearchQuery}}); err != nil {
		t.Fatal(err)
	}
	srv.sessions.Store(deniedToken, "no-view")

	// User 3: Admin (管理员)
	adminToken := "token-admin"
	adminUser := &model.User{
		ID:          "uid-admin",
		Username:    "admin",
		Role:        model.RoleAdmin,
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(adminUser)
	srv.sessions.Store(adminToken, adminUser.Username)

	// User 4: Guest (访客)
	guestToken := "token-guest"
	guestUser := &model.User{
		ID:          "uid-guest",
		Username:    "guest",
		Role:        "guest",
		Status:      "active",
		Permissions: []string{},
	}
	_ = st.SaveUser(guestUser)
	srv.sessions.Store(guestToken, guestUser.Username)

	// 4. 创建测试日志物理文件与归档
	aliceExtract := filepath.Join(tmpDir, "extract_alice")
	_ = os.MkdirAll(aliceExtract, 0755)
	_ = os.WriteFile(filepath.Join(aliceExtract, "service.log"), []byte("2026-03-29 10:00:00 [ERROR] alice service failed\n"), 0644)

	sharedExtract := filepath.Join(tmpDir, "extract_shared")
	_ = os.MkdirAll(sharedExtract, 0755)
	_ = os.WriteFile(filepath.Join(sharedExtract, "shared.log"), []byte("2026-03-29 10:00:00 [ERROR] shared cluster fault\n"), 0644)

	// Archive 1: Alice 上传的共享归档（上传者字段不表示私有）
	arcAliceID := "arc_alice_uploaded"
	_ = st.SaveArchive(&model.LogArchive{
		ID:          arcAliceID,
		Filename:    "alice_logs.tar.gz",
		ExtractPath: aliceExtract,
		Status:      "ready",
		UserID:      aliceUser.ID,
		Username:    aliceUser.Username,
	})

	// Archive 2: 全员共享归档 (Username 为空)
	arcSharedID := "arc_cluster_shared"
	_ = st.SaveArchive(&model.LogArchive{
		ID:          arcSharedID,
		Filename:    "shared_logs.tar.gz",
		ExtractPath: sharedExtract,
		Status:      "ready",
		UserID:      "",
		Username:    "",
	})

	// ==========================================
	// 测试组 1: /api/reports/ai-stream-file
	// ==========================================
	t.Run("Stream_MethodValidation", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, "/api/reports/ai-stream-file?token="+aliceToken, nil)
		w := httptest.NewRecorder()
		srv.handleAISingleFileStream(w, req)
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("PUT expected 405 Method Not Allowed, got %d", w.Code)
		}
	})

	t.Run("Stream_GuestDenied", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=service.log&token=%s", arcAliceID, guestToken), nil)
		w := httptest.NewRecorder()
		srv.handleAISingleFileStream(w, req)
		if w.Code != http.StatusForbidden {
			t.Errorf("guest expected 403 Forbidden, got %d", w.Code)
		}
	})

	t.Run("Stream_MissingReadPermission_ZeroLLMCall", func(t *testing.T) {
		llmCallCount.Store(0)
		// Lacking archive:view must deny access regardless of the uploader.
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=service.log&token=%s", arcAliceID, deniedToken), nil)
		w := httptest.NewRecorder()
		srv.handleAISingleFileStream(w, req)

		if w.Code != http.StatusForbidden {
			t.Fatalf("missing read permission expected 403 Forbidden, got %d (body: %s)", w.Code, w.Body.String())
		}
		// 严密断言：越权拦截必须发生在外部大模型调用之前，LLM 调用次数必须严格为 0
		if calls := llmCallCount.Load(); calls != 0 {
			t.Errorf("mock LLM was called %d times without archive:view", calls)
		}
	})
	t.Run("Stream_OtherUploaderWithGlobalModel", func(t *testing.T) {
		llmCallCount.Store(0)
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=service.log&token=%s", arcAliceID, bobToken), nil)
		w := httptest.NewRecorder()
		srv.handleAISingleFileStream(w, req)
		if w.Code != http.StatusOK || llmCallCount.Load() == 0 {
			t.Fatalf("shared archive must use inherited global model: status=%d calls=%d body=%s", w.Code, llmCallCount.Load(), w.Body.String())
		}
	})

	t.Run("Stream_NonexistentArchiveNoLeak", func(t *testing.T) {
		// 普通用户访问不存在的归档 -> 403 (不泄露归档是否存在)
		reqBob := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-stream-file?archive_id=nonexistent_123&file_path=service.log&token=%s", bobToken), nil)
		wBob := httptest.NewRecorder()
		srv.handleAISingleFileStream(wBob, reqBob)
		if wBob.Code != http.StatusForbidden {
			t.Errorf("nonexistent archive for normal user expected 403, got %d", wBob.Code)
		}

		// 管理员访问不存在的归档 -> 404 Not Found
		reqAdmin := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-stream-file?archive_id=nonexistent_123&file_path=service.log&token=%s", adminToken), nil)
		wAdmin := httptest.NewRecorder()
		srv.handleAISingleFileStream(wAdmin, reqAdmin)
		if wAdmin.Code != http.StatusNotFound {
			t.Errorf("nonexistent archive for admin expected 404, got %d", wAdmin.Code)
		}
	})

	t.Run("Stream_OwnerAndSharedAndAdminSuccess", func(t *testing.T) {
		// Alice 访问自己上传的归档 -> 200 OK
		reqAlice := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=service.log&token=%s", arcAliceID, aliceToken), nil)
		wAlice := httptest.NewRecorder()
		srv.handleAISingleFileStream(wAlice, reqAlice)
		if wAlice.Code != http.StatusOK {
			t.Errorf("owner expected 200 OK, got %d: %s", wAlice.Code, wAlice.Body.String())
		}

		// Bob 访问全员共享归档 -> 200 OK
		reqBob := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=shared.log&token=%s", arcSharedID, bobToken), nil)
		wBob := httptest.NewRecorder()
		srv.handleAISingleFileStream(wBob, reqBob)
		if wBob.Code != http.StatusOK {
			t.Errorf("bob accessing shared archive expected 200 OK, got %d: %s", wBob.Code, wBob.Body.String())
		}

		// Admin 访问 Alice 上传的归档 -> 200 OK
		reqAdmin := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=service.log&token=%s", arcAliceID, adminToken), nil)
		wAdmin := httptest.NewRecorder()
		srv.handleAISingleFileStream(wAdmin, reqAdmin)
		if wAdmin.Code != http.StatusOK {
			t.Errorf("admin accessing uploaded archive expected 200 OK, got %d: %s", wAdmin.Code, wAdmin.Body.String())
		}
	})

	// ==========================================
	// 测试组 2: /api/reports/ai-stream-file/chat (GET/POST/DELETE)
	// ==========================================
	t.Run("Chat_MethodValidation", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPut, "/api/reports/ai-stream-file/chat?token="+aliceToken, nil)
		w := httptest.NewRecorder()
		srv.handleAISingleFileChat(w, req)
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("PUT expected 405, got %d", w.Code)
		}
	})

	t.Run("Chat_MissingReadPermission_ZeroLLMCall", func(t *testing.T) {
		llmCallCount.Store(0)

		// 1. GET 尝试窥探会话 -> 403
		reqGet := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-stream-file/chat?archive_id=%s&file_path=service.log&token=%s", arcAliceID, deniedToken), nil)
		wGet := httptest.NewRecorder()
		srv.handleAISingleFileChat(wGet, reqGet)
		if wGet.Code != http.StatusForbidden {
			t.Errorf("missing archive:view GET chat expected 403, got %d", wGet.Code)
		}

		// 2. DELETE 尝试清空会话 -> 403
		reqDel := httptest.NewRequest(http.MethodDelete, fmt.Sprintf("/api/reports/ai-stream-file/chat?archive_id=%s&file_path=service.log&token=%s", arcAliceID, deniedToken), nil)
		wDel := httptest.NewRecorder()
		srv.handleAISingleFileChat(wDel, reqDel)
		if wDel.Code != http.StatusForbidden {
			t.Errorf("missing archive:view DELETE chat expected 403, got %d", wDel.Code)
		}

		// 3. POST 尝试提问追问 -> 403
		body, _ := json.Marshal(model.SingleFileAIChatRequest{
			ArchiveID: arcAliceID,
			FilePath:  "service.log",
			Question:  "Tell me alice's secret errors",
		})
		reqPost := httptest.NewRequest(http.MethodPost, "/api/reports/ai-stream-file/chat?token="+deniedToken, bytes.NewReader(body))
		wPost := httptest.NewRecorder()
		srv.handleAISingleFileChat(wPost, reqPost)
		if wPost.Code != http.StatusForbidden {
			t.Errorf("missing archive:view POST chat expected 403, got %d", wPost.Code)
		}

		// 断言大模型零调用
		if calls := llmCallCount.Load(); calls != 0 {
			t.Errorf("security breach: mock LLM was called %d times without archive:view", calls)
		}
	})

	// ==========================================
	// 测试组 3: /api/reports/ai-copilot/export (GET)
	// ==========================================
	t.Run("Export_MethodAndAuth", func(t *testing.T) {
		// POST 导出 -> 405 Method Not Allowed
		reqPost := httptest.NewRequest(http.MethodPost, "/api/reports/ai-copilot/export?token="+aliceToken, nil)
		wPost := httptest.NewRecorder()
		srv.handleAICopilotExport(wPost, reqPost)
		if wPost.Code != http.StatusMethodNotAllowed {
			t.Errorf("POST export expected 405, got %d", wPost.Code)
		}

		// 访客导出 -> 403 Forbidden
		reqGuest := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-copilot/export?archive_id=%s&file_path=service.log&token=%s", arcAliceID, guestToken), nil)
		wGuest := httptest.NewRecorder()
		srv.handleAICopilotExport(wGuest, reqGuest)
		if wGuest.Code != http.StatusForbidden {
			t.Errorf("guest export expected 403, got %d", wGuest.Code)
		}

		// 无 archive:view 的用户不能导出任何归档的报告。
		reqBob := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-copilot/export?archive_id=%s&file_path=service.log&token=%s", arcAliceID, deniedToken), nil)
		wBob := httptest.NewRecorder()
		srv.handleAICopilotExport(wBob, reqBob)
		if wBob.Code != http.StatusForbidden {
			t.Errorf("missing archive:view export expected 403, got %d", wBob.Code)
		}

		// Alice 导出自己上传的归档 -> 200 OK
		reqAlice := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-copilot/export?archive_id=%s&file_path=service.log&token=%s", arcAliceID, aliceToken), nil)
		wAlice := httptest.NewRecorder()
		srv.handleAICopilotExport(wAlice, reqAlice)
		if wAlice.Code != http.StatusOK {
			t.Errorf("alice exporting own report expected 200, got %d: %s", wAlice.Code, wAlice.Body.String())
		}

		// Bob 导出共享归档 -> 200 OK
		reqBobShared := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/reports/ai-copilot/export?archive_id=%s&file_path=shared.log&token=%s", arcSharedID, bobToken), nil)
		wBobShared := httptest.NewRecorder()
		srv.handleAICopilotExport(wBobShared, reqBobShared)
		if wBobShared.Code != http.StatusOK {
			t.Errorf("bob exporting shared report expected 200, got %d: %s", wBobShared.Code, wBobShared.Body.String())
		}
	})

	// ==========================================
	// 测试组 4: /api/reports/ai-stream-file 严格参数边界独立校验 (400)
	// ==========================================
	t.Run("Stream_InputValidationEdgeCases", func(t *testing.T) {
		baseParam := fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=service.log&token=%s", arcAliceID, aliceToken)

		// 1. 独立非法 start_time (无 end_time)
		req1 := httptest.NewRequest(http.MethodGet, baseParam+"&start_time=malformed_time_foo", nil)
		w1 := httptest.NewRecorder()
		srv.handleAISingleFileStream(w1, req1)
		if w1.Code != http.StatusBadRequest || !strings.Contains(w1.Body.String(), "start_time 格式无法识别") {
			t.Errorf("independent malformed start_time expected 400, got %d: %s", w1.Code, w1.Body.String())
		}

		// 2. 独立非法 end_time (无 start_time)
		req2 := httptest.NewRequest(http.MethodGet, baseParam+"&end_time=invalid_bar_time", nil)
		w2 := httptest.NewRecorder()
		srv.handleAISingleFileStream(w2, req2)
		if w2.Code != http.StatusBadRequest || !strings.Contains(w2.Body.String(), "end_time 格式无法识别") {
			t.Errorf("independent malformed end_time expected 400, got %d: %s", w2.Code, w2.Body.String())
		}

		// 3. 非法未知 levels
		req3 := httptest.NewRequest(http.MethodGet, baseParam+"&levels=WARN,UNKNOWN_LEVEL", nil)
		w3 := httptest.NewRecorder()
		srv.handleAISingleFileStream(w3, req3)
		if w3.Code != http.StatusBadRequest || !strings.Contains(w3.Body.String(), "未知的日志级别") {
			t.Errorf("unknown levels expected 400, got %d: %s", w3.Code, w3.Body.String())
		}

		// 4. 非法 force_refresh 布尔值
		req4 := httptest.NewRequest(http.MethodGet, baseParam+"&force_refresh=not_a_boolean", nil)
		w4 := httptest.NewRecorder()
		srv.handleAISingleFileStream(w4, req4)
		if w4.Code != http.StatusBadRequest || !strings.Contains(w4.Body.String(), "force_refresh 必须为合法布尔值") {
			t.Errorf("invalid force_refresh expected 400, got %d: %s", w4.Code, w4.Body.String())
		}

		// 5. 非法 enable_agent_hops 布尔值
		req5 := httptest.NewRequest(http.MethodGet, baseParam+"&enable_agent_hops=bad_bool", nil)
		w5 := httptest.NewRecorder()
		srv.handleAISingleFileStream(w5, req5)
		if w5.Code != http.StatusBadRequest || !strings.Contains(w5.Body.String(), "enable_agent_hops 必须为合法布尔值") {
			t.Errorf("invalid enable_agent_hops expected 400, got %d: %s", w5.Code, w5.Body.String())
		}

		// 6. 非法 max_hops
		req6 := httptest.NewRequest(http.MethodGet, baseParam+"&max_hops=-1", nil)
		w6 := httptest.NewRecorder()
		srv.handleAISingleFileStream(w6, req6)
		if w6.Code != http.StatusBadRequest || !strings.Contains(w6.Body.String(), "max_hops 必须为 0 到 10 之间的整数") {
			t.Errorf("negative max_hops expected 400, got %d: %s", w6.Code, w6.Body.String())
		}

		req7 := httptest.NewRequest(http.MethodGet, baseParam+"&max_hops=999", nil)
		w7 := httptest.NewRecorder()
		srv.handleAISingleFileStream(w7, req7)
		if w7.Code != http.StatusBadRequest || !strings.Contains(w7.Body.String(), "max_hops 必须为 0 到 10 之间的整数") {
			t.Errorf("excessive max_hops expected 400, got %d: %s", w7.Code, w7.Body.String())
		}
	})
}
