package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func TestToolDistribution_Worker404AndSelfCheck(t *testing.T) {
	srv, s, cleanup := setupToolTestServer(t)
	defer cleanup()

	srv.cfg.Port = 18080
	srv.cfg.AdvertiseIP = "127.0.0.1"

	// 1. 模拟旧版本 Worker 节点：未注册 /api/worker/tools/sync，请求直接返回 404
	oldWorkerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	}))
	defer oldWorkerSrv.Close()

	// 2. 模拟新版本 Worker 节点：正常接收 /api/worker/tools/sync
	var receivedSync bool
	newWorkerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/worker/tools/sync" && r.Method == http.MethodPost {
			receivedSync = true
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer newWorkerSrv.Close()

	// 提取端口
	var oldPort, newPort int
	_, _ = fmt.Sscanf(oldWorkerSrv.URL, "http://127.0.0.1:%d", &oldPort)
	_, _ = fmt.Sscanf(newWorkerSrv.URL, "http://127.0.0.1:%d", &newPort)

	// 保存三个节点到 store：
	// - old_worker: 运行旧二进制返回 404
	// - new_worker: 运行新二进制返回 200
	// - manager_self: 登记为 Manager 本身的 IP 和端口
	_ = s.SaveNode(&model.Node{
		ID:     "node_old_worker",
		Name:   "old-worker",
		IP:     "127.0.0.1",
		Port:   oldPort,
		Role:   "worker",
		Status: "online",
	})
	_ = s.SaveNode(&model.Node{
		ID:     "node_new_worker",
		Name:   "new-worker",
		IP:     "127.0.0.1",
		Port:   newPort,
		Role:   "worker",
		Status: "online",
	})
	_ = s.SaveNode(&model.Node{
		ID:     "node_manager_self",
		Name:   "manager-self",
		IP:     "127.0.0.1",
		Port:   18080,
		Role:   "worker",
		Status: "online",
	})

	testTool := &model.ToolProgram{
		ID:          "tool_dist_test_1",
		Name:        "测试分发工具",
		FileName:    "test-dist-tool",
		TargetScope: model.ToolTargetAll,
		Enabled:     true,
		SyncStatus:  make(map[string]model.ToolSyncNodeStatus),
	}
	_ = s.SaveTool(testTool)

	payload := []byte("#!/bin/sh\necho dist\n")
	srv.distributeToolToWorkers(testTool, payload)

	// 检查数据库中更新的节点同步状态
	toolInDB, err := s.GetTool("tool_dist_test_1")
	if err != nil || toolInDB == nil {
		t.Fatalf("查询工具失败: %v", err)
	}

	// 验证 old_worker 节点返回了友好的 404 升级引导信息
	oldStatus, ok := toolInDB.SyncStatus["node_old_worker"]
	if !ok {
		t.Fatalf("未找到 old_worker 的同步状态")
	}
	if oldStatus.Status != "failed" || !strings.Contains(oldStatus.Message, "Worker 接口未找到 (HTTP 404)") {
		t.Errorf("old_worker 状态预期 failed 且包含 404 升级引导，实际: %+v", oldStatus)
	}

	// 验证 new_worker 成功同步
	newStatus, ok := toolInDB.SyncStatus["node_new_worker"]
	if !ok {
		t.Fatalf("未找到 new_worker 的同步状态")
	}
	if !receivedSync || newStatus.Status != "synced" {
		t.Errorf("new_worker 状态预期 synced，实际: %+v", newStatus)
	}

	// 验证 manager_self 本地自动就绪，不发 HTTP 请求
	mgrSelfStatus, ok := toolInDB.SyncStatus["node_manager_self"]
	if !ok {
		t.Fatalf("未找到 manager_self 的同步状态")
	}
	if mgrSelfStatus.Status != "synced" || !strings.Contains(mgrSelfStatus.Message, "管理节点本地已同步就绪") {
		t.Errorf("manager_self 状态预期 synced 且为本地就绪，实际: %+v", mgrSelfStatus)
	}

	// 3. 测试 Manager 自身的 Worker 工具代理端点
	{
		body := new(bytes.Buffer)
		mw := multipart.NewWriter(body)
		_ = mw.WriteField("filename", "manager-proxy-tool")
		part, _ := mw.CreateFormFile("tool_file", "manager-proxy-tool")
		_, _ = part.Write(payload)
		_ = mw.Close()

		reqProxy := httptest.NewRequest(http.MethodPost, "/api/worker/tools/sync", body)
		reqProxy.Header.Set("Content-Type", mw.FormDataContentType())
		reqProxy.Header.Set("X-Cluster-Token", srv.cfg.ClusterToken)

		wProxy := httptest.NewRecorder()
		srv.handleWorkerToolSyncProxy(wProxy, reqProxy)
		if wProxy.Code != http.StatusOK {
			t.Fatalf("发往 Manager 的工具同步代理端点应返回 200，实际: %d (响应: %s)", wProxy.Code, wProxy.Body.String())
		}

		// 验证文件在 Manager 本地成功保存
		proxyFilePath := filepath.Join(model.GetToolsBinDir(srv.cfg.DataDir), "manager-proxy-tool")
		if _, err := os.Stat(proxyFilePath); err != nil {
			t.Fatalf("Manager 代理保存工具文件失败: %v", err)
		}
	}

	// 4. 测试防止误将 Manager 自身添加为 Worker 节点
	{
		addSelfReq := httptest.NewRequest(http.MethodPost, "/api/nodes", bytes.NewBufferString(`{"ip":"127.0.0.1","port":18080,"name":"bad-self-node"}`))
		addSelfReq.Header.Set("Authorization", "Bearer test_admin_token")
		srv.sessions.Store("test_admin_token", "admin_user_2")
		_ = s.SaveUser(&model.User{
			ID:       "user_admin_2",
			Username: "admin_user_2",
			Role:     model.RoleAdmin,
			Status:   "active",
		})
		wAddSelf := httptest.NewRecorder()
		srv.handleNodes(wAddSelf, addSelfReq)
		if wAddSelf.Code != http.StatusBadRequest || !strings.Contains(wAddSelf.Body.String(), "为当前管理节点 Manager 自身监听服务") {
			t.Fatalf("添加 Manager 自身端口为 Worker 节点应被 400 拦截，实际: %d, %s", wAddSelf.Code, wAddSelf.Body.String())
		}
	}
}

// TestToolReupload_WithMultipartPUT_AndScriptValidation 验证 PUT 重新上传新脚本文件与语法预检功能
func TestToolReupload_WithMultipartPUT_AndScriptValidation(t *testing.T) {
	srv, s, cleanup := setupToolTestServer(t)
	defer cleanup()

	adminToken := "test_admin_token_reupload"
	srv.sessions.Store(adminToken, "admin_reupload")
	_ = s.SaveUser(&model.User{
		ID:       "user_admin_reupload",
		Username: "admin_reupload",
		Role:     model.RoleAdmin,
		Status:   "active",
	})

	// 1. 初始上传合法的 bash 脚本 v1
	v1Payload := []byte("#!/bin/bash\necho 'v1 initial script'\n")
	reqInit := createMultipartToolRequest(t, "/api/tools", adminToken, map[string]string{
		"name":         "集群巡检审计工具",
		"filename":     "audit-tool.sh",
		"target_scope": "all",
		"description":  "初版审计工具",
		"version":      "v1.0.0",
		"enabled":      "true",
	}, "file", "audit-tool.sh", v1Payload)
	wInit := httptest.NewRecorder()
	srv.handleTools(wInit, reqInit)
	if wInit.Code != http.StatusCreated && wInit.Code != http.StatusOK {
		t.Fatalf("初始上传工具失败，状态码: %d, 响应: %s", wInit.Code, wInit.Body.String())
	}

	var tool model.ToolProgram
	if err := json.Unmarshal(wInit.Body.Bytes(), &tool); err != nil {
		t.Fatalf("解析初始工具失败: %v", err)
	}
	initialHash := tool.FileHash

	// 2. 尝试使用 PUT multipart 重新上传包含语法错误的 Bash 脚本 (缺少 fi) -> 预期 400 Bad Request
	brokenBash := []byte("#!/bin/bash\nif true; then\n  echo 'missing fi'\n")
	reqBroken := createMultipartToolRequest(t, "/api/tools/"+tool.ID, adminToken, map[string]string{
		"name":        "集群巡检审计工具 (更新报错尝试)",
		"description": "试图上传语法错误的脚本",
	}, "file", "audit-tool.sh", brokenBash)
	reqBroken.Method = http.MethodPut
	wBroken := httptest.NewRecorder()
	srv.handleToolItem(wBroken, reqBroken)
	if wBroken.Code != http.StatusBadRequest {
		t.Fatalf("上传语法错误的 Bash 脚本预期返回 400 Bad Request，实际返回: %d (响应: %s)", wBroken.Code, wBroken.Body.String())
	}
	if !strings.Contains(wBroken.Body.String(), "SCRIPT_VALIDATION_ERROR") || !strings.Contains(wBroken.Body.String(), "Bash 脚本语法错误") {
		t.Fatalf("错误响应缺少结构化错误代码或描述: %s", wBroken.Body.String())
	}

	// 3. 尝试上传包含语法错误的 Python 脚本 -> 预期 400 Bad Request
	brokenPython := []byte("def broken():\n  print('unclosed quote\n")
	reqBrokenPy := createMultipartToolRequest(t, "/api/tools", adminToken, map[string]string{
		"name":     "Python 巡检脚本",
		"filename": "audit-py.py",
	}, "file", "audit-py.py", brokenPython)
	wBrokenPy := httptest.NewRecorder()
	srv.handleTools(wBrokenPy, reqBrokenPy)
	if wBrokenPy.Code != http.StatusBadRequest {
		t.Fatalf("上传语法错误的 Python 脚本预期返回 400，实际: %d (响应: %s)", wBrokenPy.Code, wBrokenPy.Body.String())
	}
	if !strings.Contains(wBrokenPy.Body.String(), "Python 脚本语法错误") {
		t.Fatalf("错误响应未包含 Python 语法错误提示: %s", wBrokenPy.Body.String())
	}

	// 4. 使用 PUT multipart 重新上传合法的 v2 脚本 (带 Windows CRLF \r\n 换行符) -> 预期 200 OK 且 CRLF 被清洗
	v2CRLF := []byte("#!/bin/bash\r\necho 'v2 updated script'\r\nexit 0\r\n")
	reqValid := createMultipartToolRequest(t, "/api/tools/"+tool.ID, adminToken, map[string]string{
		"name":        "集群巡检审计工具 (已更新 v2)",
		"description": "成功重新上传升级后的脚本",
		"version":     "v2.0.0",
	}, "file", "audit-tool.sh", v2CRLF)
	reqValid.Method = http.MethodPut
	wValid := httptest.NewRecorder()
	srv.handleToolItem(wValid, reqValid)
	if wValid.Code != http.StatusOK {
		t.Fatalf("合法重新上传预期返回 200 OK，实际: %d (响应: %s)", wValid.Code, wValid.Body.String())
	}

	var updatedTool model.ToolProgram
	if err := json.Unmarshal(wValid.Body.Bytes(), &updatedTool); err != nil {
		t.Fatalf("解析更新后的工具失败: %v", err)
	}

	if updatedTool.FileHash == initialHash {
		t.Fatalf("重新上传后工具文件哈希未发生变化: %s", updatedTool.FileHash)
	}
	if updatedTool.Version != "v2.0.0" || updatedTool.Name != "集群巡检审计工具 (已更新 v2)" {
		t.Fatalf("元数据更新不正确: %+v", updatedTool)
	}

	// 验证本地 Manager 磁盘上的文件已更新且无 \r\n
	mgrFilePath := filepath.Join(model.GetToolsBinDir(srv.cfg.DataDir), "audit-tool.sh")
	onDiskBytes, err := os.ReadFile(mgrFilePath)
	if err != nil {
		t.Fatalf("读取磁盘更新后工具文件失败: %v", err)
	}
	if bytes.Contains(onDiskBytes, []byte("\r\n")) {
		t.Fatalf("磁盘文件仍残留 Windows CRLF 换行符，未执行自愈清洗！")
	}
	if !strings.Contains(string(onDiskBytes), "v2 updated script") {
		t.Fatalf("磁盘文件内容未更新为 v2: %s", string(onDiskBytes))
	}
}


