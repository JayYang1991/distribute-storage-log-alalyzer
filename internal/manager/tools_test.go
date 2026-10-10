package manager

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func setupToolTestServer(t *testing.T) (*Server, *store.Store, func()) {
	t.Helper()
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.ClusterToken = "test-cluster-token-1234"
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to init store: %v", err)
	}

	srv := &Server{
		cfg:   cfg,
		store: s,
	}

	cleanup := func() {
		_ = s.Close()
	}
	return srv, s, cleanup
}

func createMultipartToolRequest(t *testing.T, url string, token string, fields map[string]string, fileFieldName, fileName string, fileContent []byte) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)

	for k, v := range fields {
		if err := writer.WriteField(k, v); err != nil {
			t.Fatalf("failed to write field %s: %v", k, err)
		}
	}

	if fileFieldName != "" {
		part, err := writer.CreateFormFile(fileFieldName, fileName)
		if err != nil {
			t.Fatalf("failed to create form file: %v", err)
		}
		if _, err := part.Write(fileContent); err != nil {
			t.Fatalf("failed to write file content: %v", err)
		}
	}

	if err := writer.Close(); err != nil {
		t.Fatalf("failed to close multipart writer: %v", err)
	}

	req := httptest.NewRequest(http.MethodPost, url, &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	return req
}

func TestToolManagement_PermissionsAndUpload(t *testing.T) {
	srv, s, cleanup := setupToolTestServer(t)
	defer cleanup()

	// 准备用户：普通用户与管理员
	normalToken := "normal_token_xyz"
	adminToken := "admin_token_xyz"
	srv.sessions.Store(normalToken, "normal_user")
	srv.sessions.Store(adminToken, "admin_user")

	_ = s.SaveUser(&model.User{
		ID:       "user_normal",
		Username: "normal_user",
		Role:     model.RoleUser,
		Status:   "active",
	})
	_ = s.SaveUser(&model.User{
		ID:       "user_admin",
		Username: "admin_user",
		Role:     model.RoleAdmin,
		Status:   "active",
	})

	toolPayload := []byte("#!/bin/sh\necho 'custom tool v1'\n")

	// 1. 普通用户试图上传工具 -> 403 Forbidden
	{
		req := createMultipartToolRequest(t, "/api/tools", normalToken, map[string]string{
			"name":         "普通用户尝试上传",
			"filename":     "custom-tool-1",
			"target_scope": "all",
		}, "file", "custom-tool-1", toolPayload)
		w := httptest.NewRecorder()
		srv.handleTools(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("普通用户上传工具应返回 403 Forbidden，实际返回: %d", w.Code)
		}
	}

	// 2. 非法文件名校验 (路径穿越、高危系统命令)
	invalidFileNames := []string{
		"../../evil",
		"sudo",
		"bash",
		"rm",
		"sh",
		"tool/slash",
		"tool\\backslash",
		"",
	}
	for _, badName := range invalidFileNames {
		req := createMultipartToolRequest(t, "/api/tools", adminToken, map[string]string{
			"name":         "高危工具测试",
			"filename":     badName,
			"target_scope": "all",
		}, "file", badName, toolPayload)
		w := httptest.NewRecorder()
		srv.handleTools(w, req)
		if w.Code != http.StatusBadRequest {
			t.Errorf("针对非法文件名 %q 上传应返回 400 Bad Request，实际返回: %d (响应: %s)", badName, w.Code, w.Body.String())
		}
	}

	// 3. 管理员成功上传工具 (target_scope: all)
	var createdTool model.ToolProgram
	{
		req := createMultipartToolRequest(t, "/api/tools", adminToken, map[string]string{
			"name":         "Zstandard 实用工具",
			"filename":     "custom-zstd",
			"target_scope": "all",
			"description":  "用于加速各类日志分析的高性能解压工具",
			"version":      "v1.5.6",
			"enabled":      "true",
		}, "file", "custom-zstd", toolPayload)
		w := httptest.NewRecorder()
		srv.handleTools(w, req)
		if w.Code != http.StatusCreated && w.Code != http.StatusOK {
			t.Fatalf("管理员上传工具失败，状态码: %d, 响应: %s", w.Code, w.Body.String())
		}

		if err := json.Unmarshal(w.Body.Bytes(), &createdTool); err != nil {
			t.Fatalf("解析创建工具返回失败: %v", err)
		}
		if createdTool.ID == "" || createdTool.FileName != "custom-zstd" {
			t.Fatalf("创建的工具字段不正确: %+v", createdTool)
		}
		if createdTool.FileSize != int64(len(toolPayload)) {
			t.Fatalf("工具文件大小不匹配: 期望 %d, 实际 %d", len(toolPayload), createdTool.FileSize)
		}

		// 验证 Manager 本地落地文件
		localPath := filepath.Join(model.GetToolsBinDir(srv.cfg.DataDir), "custom-zstd")
		fi, err := os.Stat(localPath)
		if err != nil {
			t.Fatalf("Manager 本地未落地工具文件 (%s): %v", localPath, err)
		}
		if fi.Mode().Perm()&0111 == 0 {
			t.Fatalf("落地文件权限应为可执行 0755，实际权限: %v", fi.Mode().Perm())
		}
		savedBytes, _ := os.ReadFile(localPath)
		if !bytes.Equal(savedBytes, toolPayload) {
			t.Fatalf("落地文件内容不一致")
		}

		// 验证 manager 同步状态
		mgrStatus, ok := createdTool.SyncStatus["manager"]
		if !ok || mgrStatus.Status != "synced" {
			t.Fatalf("Manager 本地节点同步状态应为 synced: %+v", createdTool.SyncStatus)
		}
	}

	// 4. GET /api/tools 列表查询
	{
		req := httptest.NewRequest(http.MethodGet, "/api/tools", nil)
		req.Header.Set("Authorization", "Bearer "+normalToken)
		w := httptest.NewRecorder()
		srv.handleTools(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("获取工具列表失败: %d", w.Code)
		}
		var list []model.ToolProgram
		if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list) == 0 {
			t.Fatalf("未能正确获取工具列表: %v", err)
		}
	}

	// 5. GET /api/tools/{id} 详情查询
	{
		req := httptest.NewRequest(http.MethodGet, "/api/tools/"+createdTool.ID, nil)
		req.Header.Set("Authorization", "Bearer "+normalToken)
		w := httptest.NewRecorder()
		srv.handleToolItem(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("获取单个工具详情失败: %d", w.Code)
		}
	}

	// 6. PUT /api/tools/{id} 更新工具元数据 (非管理员 403，管理员成功)
	{
		updatePayload := map[string]interface{}{
			"name":         "Zstandard 实用工具 (已更新)",
			"description":  "更新后的说明",
			"target_scope": "manager",
			"enabled":      false,
		}
		bodyBytes, _ := json.Marshal(updatePayload)

		// 普通用户 PUT -> 403
		reqUser := httptest.NewRequest(http.MethodPut, "/api/tools/"+createdTool.ID, bytes.NewReader(bodyBytes))
		reqUser.Header.Set("Content-Type", "application/json")
		reqUser.Header.Set("Authorization", "Bearer "+normalToken)
		wUser := httptest.NewRecorder()
		srv.handleToolItem(wUser, reqUser)
		if wUser.Code != http.StatusForbidden {
			t.Fatalf("普通用户更新工具应返回 403，实际返回: %d", wUser.Code)
		}

		// 管理员 PUT -> 200
		reqAdmin := httptest.NewRequest(http.MethodPut, "/api/tools/"+createdTool.ID, bytes.NewReader(bodyBytes))
		reqAdmin.Header.Set("Content-Type", "application/json")
		reqAdmin.Header.Set("Authorization", "Bearer "+adminToken)
		wAdmin := httptest.NewRecorder()
		srv.handleToolItem(wAdmin, reqAdmin)
		if wAdmin.Code != http.StatusOK {
			t.Fatalf("管理员更新工具应返回 200，实际返回: %d", wAdmin.Code)
		}

		// 检查更新是否持久化
		tUpdated, err := s.GetTool(createdTool.ID)
		if err != nil || tUpdated.Name != "Zstandard 实用工具 (已更新)" || tUpdated.Enabled != false || tUpdated.TargetScope != "manager" {
			t.Fatalf("工具更新持久化失败: %+v", tUpdated)
		}
	}

	// 7. POST /api/tools/{id}/sync 触发单工具同步
	{
		reqSync := httptest.NewRequest(http.MethodPost, "/api/tools/"+createdTool.ID+"/sync", nil)
		reqSync.Header.Set("Authorization", "Bearer "+adminToken)
		wSync := httptest.NewRecorder()
		srv.handleToolItem(wSync, reqSync)
		if wSync.Code != http.StatusOK {
			t.Fatalf("触发单工具同步失败: %d, %s", wSync.Code, wSync.Body.String())
		}
	}

	// 8. POST /api/tools/sync-all 触发全量同步 (非管理员 403，管理员 200)
	{
		reqAllUser := httptest.NewRequest(http.MethodPost, "/api/tools/sync-all", nil)
		reqAllUser.Header.Set("Authorization", "Bearer "+normalToken)
		wAllUser := httptest.NewRecorder()
		srv.handleToolsSyncAll(wAllUser, reqAllUser)
		if wAllUser.Code != http.StatusForbidden {
			t.Fatalf("普通用户触发全量同步应返回 403，实际: %d", wAllUser.Code)
		}

		reqAllAdmin := httptest.NewRequest(http.MethodPost, "/api/tools/sync-all", nil)
		reqAllAdmin.Header.Set("Authorization", "Bearer "+adminToken)
		wAllAdmin := httptest.NewRecorder()
		srv.handleToolsSyncAll(wAllAdmin, reqAllAdmin)
		if wAllAdmin.Code != http.StatusOK {
			t.Fatalf("管理员触发全量同步应返回 200，实际: %d", wAllAdmin.Code)
		}
	}

	// 9. DELETE /api/tools/{id} 删除工具 (非管理员 403，管理员 200，本地文件被移除)
	{
		reqDelUser := httptest.NewRequest(http.MethodDelete, "/api/tools/"+createdTool.ID, nil)
		reqDelUser.Header.Set("Authorization", "Bearer "+normalToken)
		wDelUser := httptest.NewRecorder()
		srv.handleToolItem(wDelUser, reqDelUser)
		if wDelUser.Code != http.StatusForbidden {
			t.Fatalf("普通用户删除工具应返回 403，实际: %d", wDelUser.Code)
		}

		reqDelAdmin := httptest.NewRequest(http.MethodDelete, "/api/tools/"+createdTool.ID, nil)
		reqDelAdmin.Header.Set("Authorization", "Bearer "+adminToken)
		wDelAdmin := httptest.NewRecorder()
		srv.handleToolItem(wDelAdmin, reqDelAdmin)
		if wDelAdmin.Code != http.StatusOK {
			t.Fatalf("管理员删除工具应返回 200，实际: %d", wDelAdmin.Code)
		}

		// 验证数据库中不存在
		deletedTool, _ := s.GetTool(createdTool.ID)
		if deletedTool != nil {
			t.Fatalf("工具应已从数据库中删除")
		}

		// 验证本地文件已删除
		localPath := filepath.Join(model.GetToolsBinDir(srv.cfg.DataDir), "custom-zstd")
		if _, err := os.Stat(localPath); !os.IsNotExist(err) {
			t.Fatalf("本地工具文件应已被删除: %s", localPath)
		}
	}
}
