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

func TestArchiveCopilotBtnConfig(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "archive_copilot_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "ollama",
		BaseURL:  "http://127.0.0.1:11434/v1",
		Model:    "deepseek-r1:70b",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to init store: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminToken := "test-token-admin"
	aliceToken := "test-token-alice"
	bobToken := "test-token-bob"

	srv.sessions.Store(adminToken, "admin")
	srv.sessions.Store(aliceToken, "alice")
	srv.sessions.Store(bobToken, "bob")

	// 1. 创建管理员 admin 与拥有默认权限的普通用户 alice
	_ = st.SaveUser(&model.User{
		Username:    "admin",
		Role:        model.RoleAdmin,
		Status:      "active",
		Permissions: nil,
	})
	_ = st.SaveUser(&model.User{
		Username:    "alice",
		Role:        model.RoleUser,
		Status:      "active",
		Permissions: model.DefaultUserPermissions,
	})

	// 2. 初始状态下（默认）：alice 与 admin 的 archive_copilot_visible 均应为 true
	reqAliceMe := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	reqAliceMe.Header.Set("Authorization", "Bearer "+aliceToken)
	wAliceMe := httptest.NewRecorder()
	srv.handleAuthMe(wAliceMe, reqAliceMe)
	if wAliceMe.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", wAliceMe.Code)
	}
	var aliceUser model.User
	_ = json.Unmarshal(wAliceMe.Body.Bytes(), &aliceUser)
	if !aliceUser.ArchiveCopilotVisible {
		t.Errorf("expected alice ArchiveCopilotVisible to be true by default")
	}

	// 3. 管理员查询全局 AI 配置，show_archive_copilot_btn 应为 true
	reqGetCfg := httptest.NewRequest(http.MethodGet, "/api/ai/config?scope=system", nil)
	reqGetCfg.Header.Set("Authorization", "Bearer "+adminToken)
	wGetCfg := httptest.NewRecorder()
	srv.handleAIConfig(wGetCfg, reqGetCfg)
	if wGetCfg.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", wGetCfg.Code)
	}
	var getCfgResp map[string]interface{}
	_ = json.Unmarshal(wGetCfg.Body.Bytes(), &getCfgResp)
	if getCfgResp["show_archive_copilot_btn"] != true {
		t.Errorf("expected show_archive_copilot_btn to be true, got %v", getCfgResp["show_archive_copilot_btn"])
	}

	// 4. 管理员关闭全局配置：设置 show_archive_copilot_btn = false
	f := false
	updatePayload := model.AIConfig{
		Enabled:               true,
		Provider:              "ollama",
		BaseURL:               "http://127.0.0.1:11434/v1",
		Model:                 "deepseek-r1:70b",
		ShowArchiveCopilotBtn: &f,
	}
	bodyBytes, _ := json.Marshal(updatePayload)
	reqPostCfg := httptest.NewRequest(http.MethodPost, "/api/ai/config?scope=system", bytes.NewReader(bodyBytes))
	reqPostCfg.Header.Set("Authorization", "Bearer "+adminToken)
	wPostCfg := httptest.NewRecorder()
	srv.handleAIConfig(wPostCfg, reqPostCfg)
	if wPostCfg.Code != http.StatusOK {
		t.Fatalf("failed to update ai config: %d %s", wPostCfg.Code, wPostCfg.Body.String())
	}

	// 5. 再次检查 alice 的 /api/auth/me -> 此时 ArchiveCopilotVisible 必须为 false
	reqAliceMe2 := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	reqAliceMe2.Header.Set("Authorization", "Bearer "+aliceToken)
	wAliceMe2 := httptest.NewRecorder()
	srv.handleAuthMe(wAliceMe2, reqAliceMe2)
	var aliceUser2 model.User
	_ = json.Unmarshal(wAliceMe2.Body.Bytes(), &aliceUser2)
	if aliceUser2.ArchiveCopilotVisible {
		t.Errorf("expected alice ArchiveCopilotVisible to be false after admin disables it globally")
	}

	// 6. 检查 admin 的 /api/auth/me -> 管理员角色始终拥有特权，不受全局开关影响，保持 true
	reqAdminMe := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	reqAdminMe.Header.Set("Authorization", "Bearer "+adminToken)
	wAdminMe := httptest.NewRecorder()
	srv.handleAuthMe(wAdminMe, reqAdminMe)
	var adminUser model.User
	_ = json.Unmarshal(wAdminMe.Body.Bytes(), &adminUser)
	if !adminUser.ArchiveCopilotVisible {
		t.Errorf("expected admin ArchiveCopilotVisible to remain true even when globally disabled for users")
	}

	// 7. 管理员重新打开全局开关
	tr := true
	updatePayload.ShowArchiveCopilotBtn = &tr
	bodyBytes2, _ := json.Marshal(updatePayload)
	reqPostCfg2 := httptest.NewRequest(http.MethodPost, "/api/ai/config?scope=system", bytes.NewReader(bodyBytes2))
	reqPostCfg2.Header.Set("Authorization", "Bearer "+adminToken)
	wPostCfg2 := httptest.NewRecorder()
	srv.handleAIConfig(wPostCfg2, reqPostCfg2)
	if wPostCfg2.Code != http.StatusOK {
		t.Fatalf("failed to re-enable: %d", wPostCfg2.Code)
	}

	// 8. 创建未分配 PermArchiveCopilot 权限的普通用户 bob
	_ = st.SaveUser(&model.User{
		Username:    "bob",
		Role:        model.RoleUser,
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	})
	reqBobMe := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	reqBobMe.Header.Set("Authorization", "Bearer "+bobToken)
	wBobMe := httptest.NewRecorder()
	srv.handleAuthMe(wBobMe, reqBobMe)
	var bobUser model.User
	_ = json.Unmarshal(wBobMe.Body.Bytes(), &bobUser)
	// 9. 验证其他 Copilot 功能（如单文件 Copilot 查询）不受归档列表按钮显隐影响，普通用户照常可用
	_ = st.SaveArchive(&model.LogArchive{
		ID:       "arc_test_copilot",
		Filename: "test.tar.gz",
		UserID:   "alice",
		Status:   "ready",
	})
	reqSingleChat := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file/chat?archive_id=arc_test_copilot&file_path=osd.log", nil)
	reqSingleChat.Header.Set("Authorization", "Bearer "+aliceToken)
	wSingleChat := httptest.NewRecorder()
	srv.handleAISingleFileChat(wSingleChat, reqSingleChat)
	if wSingleChat.Code != http.StatusOK {
		t.Errorf("expected single-file copilot chat to remain accessible for normal user, got %d", wSingleChat.Code)
	}
}
