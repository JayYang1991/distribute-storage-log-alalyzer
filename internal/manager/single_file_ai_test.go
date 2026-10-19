package manager

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestAISingleFileStream_Integration(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "single_file_ai_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	extractDir := filepath.Join(tmpDir, "extracted")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatalf("创建解包目录失败: %v", err)
	}

	// 1. 创建测试单日志文件: ceph-osd.0.log
	logFileRel := "ceph-osd.0.log"
	logFileFull := filepath.Join(extractDir, logFileRel)
	logLines := []string{
		"[2026-09-27 01:00:00] INFO: normal cluster heartbeat ok",
		"[2026-09-27 01:00:01] WARN: [PROBE] benign heartbeat ping timeout to 10.0.1.5 after 3s",
		"[2026-09-27 01:00:02] WARN: [PROBE] benign heartbeat ping timeout to 10.0.1.6 after 3s",
		"[2026-09-27 01:00:03] INFO: re-established connection",
		"[2026-09-27 01:00:10] WARN: slow IO detected on disk /dev/sdb1: latency 1250ms exceeds threshold",
		"[2026-09-27 01:00:11] ERROR: PEER_WAL_COMMIT failed on disk /dev/sdb1: input/output error",
		"[2026-09-27 01:00:12] ERROR: PEER_WAL_COMMIT failed on disk /dev/sdb1: input/output error",
		"[2026-09-27 01:00:13] ERROR: PEER_WAL_COMMIT failed on disk /dev/sdb1: input/output error",
		"[2026-09-27 01:00:14] CRITICAL: quorum replica lost on peer osd.0",
	}
	if err := os.WriteFile(logFileFull, []byte(strings.Join(logLines, "\n")), 0644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}

	mockLLMServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"流式推演中: 发现致命IO错误\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLMServer.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "ollama",
		BaseURL:  mockLLMServer.URL,
		Model:    "mock-single-file-model",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	// 创建测试管理员用户与归档包
	adminToken := "test-single-file-ai-token"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})

	archiveID := "arc_single_file_test"
	_ = st.SaveArchive(&model.LogArchive{
		ID:          archiveID,
		Filename:    "ceph_cluster.tar.gz",
		ExtractPath: extractDir,
		Status:      "ready",
	})

	// 2. 添加针对 ceph-osd.0.log 的白名单误报规则
	_ = st.SaveAINoiseRules([]model.AINoiseRule{
		{
			ID:              "noise-probe-1",
			Pattern:         "benign heartbeat ping timeout",
			MatchType:       "contains",
			FilePathPattern: "ceph-osd.0.log",
			Reason:          "探针常规微抖动，已知无害",
			Enabled:         true,
		},
	})
	_ = srv.aiSvc.ReloadKnowledge()

	// 3. 正常测试 GET /api/reports/ai-stream-file
	reqURL := "/api/reports/ai-stream-file?archive_id=" + archiveID + "&file_path=" + logFileRel + "&token=" + adminToken
	req := httptest.NewRequest(http.MethodGet, reqURL, nil)
	w := httptest.NewRecorder()

	srv.handleAISingleFileStream(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("GET /api/reports/ai-stream-file failed: code=%d, body=%s", w.Code, w.Body.String())
	}

	bodyStr := w.Body.String()

	// 验证 SSE 响应头
	if !strings.Contains(w.Header().Get("Content-Type"), "text/event-stream") {
		t.Errorf("Content-Type = %s, expected text/event-stream", w.Header().Get("Content-Type"))
	}

	// 验证 SSE 事件中包含 start, stats, chunk, done
	if !strings.Contains(bodyStr, `"type":"start"`) {
		t.Errorf("SSE 输出缺少 start 帧")
	}
	if !strings.Contains(bodyStr, `"type":"stats"`) {
		t.Errorf("SSE 输出缺少 stats 战报帧")
	}
	if !strings.Contains(bodyStr, `"suppressed_noises":2`) {
		t.Errorf("SSE stats 战报未能正确统计过滤 2 条白名单误报: %s", bodyStr)
	}
	if !strings.Contains(bodyStr, `"type":"chunk"`) {
		t.Errorf("SSE 输出缺少 chunk 流式帧")
	}
	if !strings.Contains(bodyStr, `"type":"done"`) {
		t.Errorf("SSE 输出缺少 done 帧")
	}

	// 4. 测试路径穿越防御：针对非法路径（如 ../../passwd）
	badReqURL := "/api/reports/ai-stream-file?archive_id=" + archiveID + "&file_path=../../etc/passwd&token=" + adminToken
	badReq := httptest.NewRequest(http.MethodGet, badReqURL, nil)
	badW := httptest.NewRecorder()
	srv.handleAISingleFileStream(badW, badReq)
	if badW.Code != http.StatusBadRequest && badW.Code != http.StatusForbidden {
		t.Errorf("路径穿越攻击未被拦截: code=%d", badW.Code)
	}

	// 5. 测试不存在的文件
	nonExistURL := "/api/reports/ai-stream-file?archive_id=" + archiveID + "&file_path=not_exist.log&token=" + adminToken
	neReq := httptest.NewRequest(http.MethodGet, nonExistURL, nil)
	neW := httptest.NewRecorder()
	srv.handleAISingleFileStream(neW, neReq)
	if neW.Code != http.StatusNotFound {
		t.Errorf("不存在的文件未返回 404: code=%d", neW.Code)
	}
}

func TestAISingleFileStream_RemoteWorker(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "single_file_ai_worker_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	mockLogContent := "[2026-09-28 01:00:00] ERROR: Disk read fail on /dev/nvme0n1\n[2026-09-28 01:00:01] WARN: Re-trying block sync\n"

	// 启动模拟远程 Worker 服务
	workerServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/worker/storage/download-file" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("X-Cluster-Token") != "test-cluster-token" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		path := r.URL.Query().Get("path")
		if path == "not_found.log" {
			http.Error(w, "file not found", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte(mockLogContent))
	}))
	defer workerServer.Close()

	workerURL, _ := url.Parse(workerServer.URL)
	workerHost := workerURL.Hostname()
	workerPort, _ := strconv.Atoi(workerURL.Port())

	mockLLMServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"流式推演中: 远程日志分析\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLMServer.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.ClusterToken = "test-cluster-token"
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "ollama",
		BaseURL:  mockLLMServer.URL,
		Model:    "mock-single-file-model",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminToken := "test-remote-worker-ai-token"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})

	archiveID := "arc_remote_worker_test"
	_ = st.SaveArchive(&model.LogArchive{
		ID:              archiveID,
		Filename:        "remote_node_logs.tar.gz",
		ExtractPath:     "/remote/worker/extracted/arc_remote_worker_test", // 本地不存在该路径
		StorageNodeID:   "worker-01",
		StorageNodeIP:   workerHost,
		StorageNodePort: workerPort,
		Status:          "ready",
	})

	// 1. 测试成功拉取远程 Worker 日志并完成流式 AI 分析
	reqURL := fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=%s&token=%s", archiveID, url.QueryEscape("ceph/osd.0.log"), adminToken)
	req := httptest.NewRequest(http.MethodGet, reqURL, nil)
	w := httptest.NewRecorder()

	srv.handleAISingleFileStream(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("远程 Worker 单文件 AI 预期 200 OK，实际: %d, body: %s", w.Code, w.Body.String())
	}

	bodyStr := w.Body.String()
	if !strings.Contains(bodyStr, `"type":"start"`) || !strings.Contains(bodyStr, `"type":"done"`) {
		t.Errorf("远程 Worker 单文件 AI 输出不完整: %s", bodyStr)
	}

	// 2. 测试 Worker 上不存在的文件
	reqURL404 := fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=%s&token=%s", archiveID, url.QueryEscape("not_found.log"), adminToken)
	req404 := httptest.NewRequest(http.MethodGet, reqURL404, nil)
	w404 := httptest.NewRecorder()

	srv.handleAISingleFileStream(w404, req404)
	if w404.Code != http.StatusNotFound {
		t.Fatalf("远程 Worker 不存在文件预期 404，实际: %d, body: %s", w404.Code, w404.Body.String())
	}
}

func TestAISingleFileStream_PathResolution(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "single_file_ai_path_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	extractDir := filepath.Join(tmpDir, "extracted")
	wrapperDir := filepath.Join(extractDir, "nested-bundle")
	if err := os.MkdirAll(wrapperDir, 0755); err != nil {
		t.Fatalf("创建解包目录失败: %v", err)
	}

	// 在 wrapperDir 下放置日志文件
	logFileFull := filepath.Join(wrapperDir, "service.log")
	if err := os.WriteFile(logFileFull, []byte("[2026-09-28 01:00:00] ERROR: DB pool exhausted\n"), 0644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "mock",
		Model:    "mock-single-file-model",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminToken := "test-path-res-token"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})

	archiveID := "arc_path_res_test"
	_ = st.SaveArchive(&model.LogArchive{
		ID:          archiveID,
		Filename:    "service_bundle.tar.gz",
		ExtractPath: extractDir,
		Status:      "ready",
	})

	// 1. 测试前导斜杠 `/nested-bundle/service.log`
	req1 := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id="+archiveID+"&file_path=/nested-bundle/service.log&token="+adminToken, nil)
	w1 := httptest.NewRecorder()
	srv.handleAISingleFileStream(w1, req1)
	if w1.Code != http.StatusOK {
		t.Errorf("前导斜杠路径预期 200 OK，实际: %d, body: %s", w1.Code, w1.Body.String())
	}

	// 2. 测试单层 wrapper 穿透：请求 `service.log` 自动穿透到 `nested-bundle/service.log`
	req2 := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id="+archiveID+"&file_path=service.log&token="+adminToken, nil)
	w2 := httptest.NewRecorder()
	srv.handleAISingleFileStream(w2, req2)
	if w2.Code != http.StatusOK {
		t.Errorf("单层包裹目录穿透预期 200 OK，实际: %d, body: %s", w2.Code, w2.Body.String())
	}
}

// TestAISingleFileStream_ExternalLLMInteraction 验证配置外部大模型时完整打印交互过程与完成后折叠数据结构
func TestAISingleFileStream_ExternalLLMInteraction(t *testing.T) {
	tmpDir := t.TempDir()

	// 1. 模拟外部大模型服务端 (OpenAI 兼容 SSE 流式输出)
	mockLLMServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)

		// 模拟返回 thinking reasoning_content
		chunk1 := `{"choices":[{"delta":{"reasoning_content":"正在分析存储副本超时机理..."}}]}`
		fmt.Fprintf(w, "data: %s\n\n", chunk1)
		flusher.Flush()

		// 模拟返回正式 content
		chunk2 := "{\"choices\":[{\"delta\":{\"content\":\"### 1. 【单组件时序状态恶化推演】\\n副本超时导致心跳丢失。\\n\\n### 2. 【根本原因深入剖析 (RCA)】\\n磁盘写入死锁。\\n\\n### 5. 【结构化行动清单 JSON】\\n```json\\n{\\\"confidence\\\":0.95,\\\"suggested_actions\\\":[{\\\"title\\\":\\\"重启服务\\\",\\\"command\\\":\\\"systemctl restart ceph\\\",\\\"risk_level\\\":\\\"medium\\\"}]}\\n```\"}}]}"
		fmt.Fprintf(w, "data: %s\n\n", chunk2)
		flusher.Flush()

		fmt.Fprintf(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))
	defer mockLLMServer.Close()

	// 2. 初始化环境
	extractDir := filepath.Join(tmpDir, "extract")
	_ = os.MkdirAll(extractDir, 0755)
	logFileRel := "osd.log"
	logFilePath := filepath.Join(extractDir, logFileRel)
	_ = os.WriteFile(logFilePath, []byte("[2026-09-28 10:00:00] [ERROR] storage write hang\n"), 0644)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, _ := store.NewStore(cfg)
	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminToken := "test-llm-token"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})

	// 配置外部大模型
	_ = srv.aiSvc.UpdateUserConfig("admin", model.AIConfig{
		Provider:   "openai",
		BaseURL:    mockLLMServer.URL,
		APIKey:     "mock-key",
		Model:      "deepseek-r1",
		TimeoutSec: 10,
	})

	archiveID := "arc_llm_test"
	_ = st.SaveArchive(&model.LogArchive{
		ID:          archiveID,
		Filename:    "test.tar.gz",
		ExtractPath: extractDir,
		Status:      "ready",
	})

	// 3. 发起请求
	req := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id="+archiveID+"&file_path="+logFileRel+"&token="+adminToken, nil)
	w := httptest.NewRecorder()
	srv.handleAISingleFileStream(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("请求失败: code=%d, body=%s", w.Code, w.Body.String())
	}

	bodyStr := w.Body.String()

	// 验证 llm_start 事件
	if !strings.Contains(bodyStr, `"type":"llm_start"`) {
		t.Errorf("缺少 llm_start 事件帧: %s", bodyStr)
	}
	if !strings.Contains(bodyStr, `"is_external":true`) {
		t.Errorf("llm_start 未标记 is_external: true")
	}
	if !strings.Contains(bodyStr, `"model":"deepseek-r1"`) {
		t.Errorf("llm_start 未正确传递 model")
	}
	if !strings.Contains(bodyStr, `"prompt"`) {
		t.Errorf("llm_start 未包含 prompt 上下文")
	}

	// 验证流式 chunk
	if !strings.Contains(bodyStr, "正在分析存储副本超时机理") {
		t.Errorf("未流式接收到 reasoning_content: %s", bodyStr)
	}
	if !strings.Contains(bodyStr, "单组件时序状态恶化推演") {
		t.Errorf("未流式接收到 content: %s", bodyStr)
	}

	// 验证 done 事件包含 is_external 与 final_content
	if !strings.Contains(bodyStr, `"type":"done"`) {
		t.Errorf("缺少 done 帧")
	}
	if !strings.Contains(bodyStr, `"is_external":true`) {
		t.Errorf("done 帧缺少 is_external: true")
	}
	if !strings.Contains(bodyStr, `"suggested_actions"`) {
		t.Errorf("done 帧未能正确解析 suggested_actions")
	}
}

// TestAISingleFileStream_OptionsAndChat 验证选项过滤与 Copilot 对话追问接口
func TestAISingleFileStream_OptionsAndChat(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "single_file_ai_chat_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"建议立即检查数据库连接池配置与网络延迟。\"}}]}\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
		if flusher != nil {
			flusher.Flush()
		}
	}))
	defer mockServer.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  mockServer.URL,
		APIKey:   "sk-mock",
		Model:    "deepseek-chat",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建存储失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminToken := "test-admin-chat-token"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})

	// 准备日志
	archiveID := "arc-tail-chat"
	extractDir := filepath.Join(tmpDir, "extracted", archiveID)
	_ = os.MkdirAll(extractDir, 0755)

	logRel := "test-app.log"
	logFull := filepath.Join(extractDir, logRel)
	logLines := []string{
		"2026-09-28 10:00:00 INFO: app start",
		"2026-09-28 10:00:01 ERROR: initial setup error 1",
		"2026-09-28 10:00:02 ERROR: database timeout error 2",
		"2026-09-28 10:00:03 ERROR: database timeout error 3",
	}
	_ = os.WriteFile(logFull, []byte(strings.Join(logLines, "\n")+"\n"), 0644)

	_ = st.SaveArchive(&model.LogArchive{
		ID:          archiveID,
		Filename:    "test-app.tar.gz",
		ExtractPath: extractDir,
		Status:      "ready",
	})

	// 1. 测试带 tail_lines 的流式分析，验证 events 帧推送
	streamURL := fmt.Sprintf("/api/reports/ai-stream-file?archive_id=%s&file_path=%s&tail_lines=2&token=%s", archiveID, logRel, adminToken)
	streamReq := httptest.NewRequest(http.MethodGet, streamURL, nil)
	streamW := httptest.NewRecorder()
	srv.handleAISingleFileStream(streamW, streamReq)

	if streamW.Code != http.StatusOK {
		t.Fatalf("handleAISingleFileStream failed: code=%d, body=%s", streamW.Code, streamW.Body.String())
	}
	streamResp := streamW.Body.String()
	if !strings.Contains(streamResp, `"type":"events"`) {
		t.Errorf("缺少 type:events 帧: %s", streamResp)
	}
	if !strings.Contains(streamResp, `"type":"done"`) {
		t.Errorf("缺少 type:done 帧: %s", streamResp)
	}

	// 2. 测试 Copilot Chat 对话追问
	chatReqBody := model.SingleFileAIChatRequest{
		ArchiveID:      archiveID,
		FilePath:       logRel,
		Question:       "为什么会出现 database timeout 报错？",
		ContextSummary: "日志末尾存在多次 database timeout 异常",
	}
	jsonBytes, _ := json.Marshal(chatReqBody)

	chatReq := httptest.NewRequest(http.MethodPost, "/api/reports/ai-stream-file/chat?token="+adminToken, bytes.NewReader(jsonBytes))
	chatW := httptest.NewRecorder()
	srv.handleAISingleFileChat(chatW, chatReq)

	if chatW.Code != http.StatusOK {
		t.Fatalf("handleAISingleFileChat failed: code=%d, body=%s", chatW.Code, chatW.Body.String())
	}

	chatResp := chatW.Body.String()
	if !strings.Contains(chatResp, "建议立即检查数据库连接池配置与网络延迟") {
		t.Errorf("Copilot 追问回复未包含预期内容: %s", chatResp)
	}
	if !strings.Contains(chatResp, `"type":"done"`) {
		t.Errorf("Copilot 追问回复缺少 done 帧: %s", chatResp)
	}
}

func TestAISingleFileStream_CacheAndCitation(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "single_file_ai_cache_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	extractDir := filepath.Join(tmpDir, "extracted")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatalf("创建解包目录失败: %v", err)
	}

	logRel := "service.log"
	logFull := filepath.Join(extractDir, logRel)
	logLines := []string{
		"[2026-09-28 10:00:00] INFO: server starting up",
		"[2026-09-28 10:00:01] INFO: listening on port 8080",
		"[2026-09-28 10:00:02] WARN: slow query detected: 250ms",
		"[2026-09-28 10:00:03] ERROR: database connection pool exhausted [出处: L4]",
		"[2026-09-28 10:00:04] CRITICAL: transaction aborted",
	}
	if err := os.WriteFile(logFull, []byte(strings.Join(logLines, "\n")), 0644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}

	llmCalls := 0
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		llmCalls++
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"检测到连接池耗尽 [出处: L4]，引发后续致命事务中断。\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "ollama",
		BaseURL:  mockLLM.URL,
		Model:    "mock-cache-model",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("初始化 store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))
	adminToken := "test-cache-token"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})

	archiveID := "arc_cache_test"
	_ = st.SaveArchive(&model.LogArchive{
		ID:          archiveID,
		Filename:    "service.tar.gz",
		ExtractPath: extractDir,
		Status:      "ready",
	})

	// 1. 首次推演：应当未命中缓存，调用大模型
	req1 := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id="+archiveID+"&file_path="+logRel+"&token="+adminToken, nil)
	w1 := httptest.NewRecorder()
	srv.handleAISingleFileStream(w1, req1)

	if w1.Code != http.StatusOK {
		t.Fatalf("首次调用失败: %d %s", w1.Code, w1.Body.String())
	}
	resp1 := w1.Body.String()
	if !strings.Contains(resp1, `"citation_report"`) {
		t.Errorf("首次推演未包含 citation_report: %s", resp1)
	}
	if strings.Contains(resp1, `"from_cache":true`) {
		t.Errorf("首次推演不应命中缓存: %s", resp1)
	}
	if llmCalls != 1 {
		t.Errorf("首次推演期望调用大模型 1 次，实际调用 %d 次", llmCalls)
	}

	// 2. 第二次推演：参数完全一致，应当命中缓存，不调用大模型
	req2 := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id="+archiveID+"&file_path="+logRel+"&token="+adminToken, nil)
	w2 := httptest.NewRecorder()
	srv.handleAISingleFileStream(w2, req2)

	if w2.Code != http.StatusOK {
		t.Fatalf("二次调用失败: %d %s", w2.Code, w2.Body.String())
	}
	resp2 := w2.Body.String()
	if !strings.Contains(resp2, `"from_cache":true`) {
		t.Errorf("二次推演应当命中缓存: %s", resp2)
	}
	if llmCalls != 1 {
		t.Errorf("二次推演命中缓存后不应触发外部大模型，期望依然为 1 次，实际调用 %d 次", llmCalls)
	}

	// 3. 底层新增白名单消噪规则后，再次推演：根据 Phase 2 规范，规则变更自动使缓存失效，重新触发推演
	_ = st.SaveAINoiseRules([]model.AINoiseRule{
		{
			ID:        "new-noise-rule",
			Pattern:   "server starting up",
			MatchType: "contains",
			Enabled:   true,
		},
	})

	req3 := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id="+archiveID+"&file_path="+logRel+"&token="+adminToken, nil)
	w3 := httptest.NewRecorder()
	srv.handleAISingleFileStream(w3, req3)

	resp3 := w3.Body.String()
	if strings.Contains(resp3, `"from_cache":true`) {
		t.Errorf("规则变更后应自动失效，不应命中旧缓存: %s", resp3)
	}
	if llmCalls != 2 {
		t.Errorf("规则变更后应当触发大模型重新推理，期望调用 2 次，实际调用 %d 次", llmCalls)
	}

	// 4. 携带 force_refresh=true 触发强制重新推演：跳过缓存，触发大模型重新推理
	req4 := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file?archive_id="+archiveID+"&file_path="+logRel+"&force_refresh=true&token="+adminToken, nil)
	w4 := httptest.NewRecorder()
	srv.handleAISingleFileStream(w4, req4)

	resp4 := w4.Body.String()
	if strings.Contains(resp4, `"from_cache":true`) {
		t.Errorf("force_refresh 不应命中缓存: %s", resp4)
	}
	if llmCalls != 3 {
		t.Errorf("force_refresh 应当重新触发大模型推理，期望调用 3 次，实际调用 %d 次", llmCalls)
	}
}
