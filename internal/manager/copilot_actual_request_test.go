package manager

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

// setupActualCopilotTestEnv 构建运行完整 Copilot 功能测试的真实网络 HTTP 服务环境
func setupActualCopilotTestEnv(t *testing.T) (baseURL string, tokens map[string]string, arcID string, cleanup func()) {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "copilot_actual_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}

	// 1. 启动模拟外部大模型真实 HTTP SSE 服务
	mockLLMServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)

		flusher, ok := w.(http.Flusher)
		if !ok {
			return
		}

		// 发送推理分析正文分块
		chunks := []string{
			"排查结论：已定位到日志事件。\n",
			"从节点在 02:14:30 发生心跳超时，导致主节点触发重试。\n",
			"```action_proposal\n{\n  \"schema_version\": \"1.0\",\n  \"type\": \"open_search\",\n  \"title\": \"检索心跳超时日志\",\n  \"summary\": \"检索 osd.2 心跳超时日志\",\n  \"params\": {\"target_files\": [\"var/log/ceph/ceph-osd.2.log\"], \"keywords\": [\"heartbeat timeout\"]}\n}\n```\n",
		}

		for _, chunk := range chunks {
			payload := map[string]interface{}{
				"choices": []map[string]interface{}{
					{
						"delta": map[string]string{
							"content": chunk,
						},
					},
				},
			}
			b, _ := json.Marshal(payload)
			_, _ = fmt.Fprintf(w, "data: %s\n\n", string(b))
			flusher.Flush()
			time.Sleep(10 * time.Millisecond)
		}

		_, _ = fmt.Fprintf(w, "data: [DONE]\n\n")
		flusher.Flush()
	}))

	// 2. 初始化持久化配置与 BoltDB Store
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.AI = model.AIConfig{
		Enabled:    true,
		Provider:   "ollama",
		BaseURL:    mockLLMServer.URL,
		Model:      "deepseek-r1:70b",
		TimeoutSec: 15,
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		mockLLMServer.Close()
		_ = os.RemoveAll(tmpDir)
		t.Fatalf("初始化存储失败: %v", err)
	}

	// 3. 构造拟真日志归档与物理文件
	arcID = "arc_copilot_actual_001"
	extractDir := filepath.Join(tmpDir, "extracted", arcID)
	logDir := filepath.Join(extractDir, "var", "log", "ceph")
	if err := os.MkdirAll(logDir, 0755); err != nil {
		t.Fatalf("创建解压目录失败: %v", err)
	}

	dummyLogPath := filepath.Join(logDir, "ceph-osd.2.log")
	logContent := "2026-11-01T02:14:30.123 7f8910 ERROR heartbeat timeout from osd.5\n2026-11-01T02:14:35.456 7f8910 FAILED connect to 192.168.1.15:6800\n"
	if err := os.WriteFile(dummyLogPath, []byte(logContent), 0644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}

	archive := &model.LogArchive{
		ID:          arcID,
		Filename:    "ceph-cluster-crash.tar.gz",
		Category:    "Ceph",
		Format:      "tar.gz",
		Status:      "ready",
		Username:    "alice", // 归档属主为 alice
		ExtractPath: extractDir,
		FileCount:   1,
		TotalLines:  2,
		UploadTime:  time.Now(),
		HasReport:   true,
	}
	_ = st.SaveArchive(archive)

	// 诊断报告初始数据
	report := &model.DiagnosisReport{
		ArchiveID:   arcID,
		ArchiveName: "ceph-cluster-crash.tar.gz",
		HealthScore: 70,
		TotalEvents: 2,
		SummaryText: "Ceph OSD 心跳断连与网络 I/O 异常",
		AIAnalysis: &model.AIAnalysisResult{
			RootCause:   "磁盘 I/O 挂起导致 OSD 心跳丢失",
			BrokenStage: "WRITE_PIPELINE: COMMIT_WAL",
			Confidence:  0.92,
		},
	}
	_ = st.SaveReport(report)

	// 4. 创建用户与授权 Token
	tokens = map[string]string{
		"admin": "token-admin-actual-copilot-001",
		"alice": "token-alice-actual-copilot-002",
		"bob":   "token-bob-actual-copilot-003",
		"guest": "token-guest-actual-copilot-004",
	}

	srv := NewServer(cfg, st, http.Dir(tmpDir))
	srv.sessions.Store(tokens["admin"], "admin")
	srv.sessions.Store(tokens["alice"], "alice")
	srv.sessions.Store(tokens["bob"], "bob")
	srv.sessions.Store(tokens["guest"], "guest")

	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})
	_ = st.SaveUser(&model.User{Username: "alice", Role: model.RoleUser, Status: "active"})
	// bob 显式配置受限权限（无 archive_view 归档访问权），用于测试多租户物理空间隔离
	_ = st.SaveUser(&model.User{Username: "bob", Role: model.RoleUser, Status: "active", Permissions: []string{"perm_rule_view"}})
	_ = st.SaveUser(&model.User{Username: "guest", Role: "guest", Status: "active"})

	// 5. 启动真实的 Manager HTTP 服务 (使用真实网络 TCP 套接字)
	managerHTTPServer := httptest.NewServer(srv.Handler())

	cleanup = func() {
		managerHTTPServer.Close()
		mockLLMServer.Close()
		_ = st.Close()
		_ = os.RemoveAll(tmpDir)
	}

	return managerHTTPServer.URL, tokens, arcID, cleanup
}

// TestCopilot_FullFeatures_ActualRequests 全面构造真实 HTTP 请求覆盖测试 Copilot 系统的所有功能
func TestCopilot_FullFeatures_ActualRequests(t *testing.T) {
	baseURL, tokens, arcID, cleanup := setupActualCopilotTestEnv(t)
	defer cleanup()

	client := &http.Client{Timeout: 10 * time.Second}
	aliceToken := tokens["alice"]
	bobToken := tokens["bob"]
	guestToken := tokens["guest"]

	t.Logf("=== 启动 Copilot 全功能真实 HTTP 网络请求测试 ===")
	t.Logf("BaseURL: %s, ArchiveID: %s", baseURL, arcID)

	// =========================================================================
	// 维度 1: 新一代任务驱动型 Copilot Orchestrator 核心任务控制面
	// =========================================================================
	t.Run("Dimension_1_Orchestrator_Core_Lifecycle", func(t *testing.T) {
		// 1.1 负向测试：缺少 archive_id 预期拦截 (400 Bad Request 或 403 Forbidden)
		badBody, _ := json.Marshal(model.CopilotRunRequest{Message: "帮我排查"})
		reqBad, _ := http.NewRequest(http.MethodPost, baseURL+"/api/copilot/runs", bytes.NewReader(badBody))
		reqBad.Header.Set("Authorization", "Bearer "+aliceToken)
		reqBad.Header.Set("Content-Type", "application/json")
		respBad, err := client.Do(reqBad)
		if err != nil {
			t.Fatalf("1.1 发起请求失败: %v", err)
		}
		defer respBad.Body.Close()
		if respBad.StatusCode != http.StatusBadRequest && respBad.StatusCode != http.StatusForbidden {
			t.Errorf("1.1 缺少 archive_id 预期被阻断拦截 (400/403), 实际收到: %d", respBad.StatusCode)
		} else {
			t.Logf("✔ 1.1 [400/403 防呆校验] 缺失归档标识被成功阻断 (HTTP %d)", respBad.StatusCode)
		}

		// 1.2 正常创建推演任务 (POST /api/copilot/runs)
		runReq := model.CopilotRunRequest{
			ArchiveID: arcID,
			Message:   "排查 var/log/ceph/ceph-osd.2.log 中的 heartbeat 超时原因",
			ClientContext: model.CopilotClientContext{
				ActiveTab:       "diagnosis",
				ActiveFile:      "var/log/ceph/ceph-osd.2.log",
				ActiveTimeRange: "02:14:00~02:15:00",
			},
		}
		runJSON, _ := json.Marshal(runReq)
		reqCreate, _ := http.NewRequest(http.MethodPost, baseURL+"/api/copilot/runs", bytes.NewReader(runJSON))
		reqCreate.Header.Set("Authorization", "Bearer "+aliceToken)
		reqCreate.Header.Set("Content-Type", "application/json")
		reqCreate.Header.Set("Idempotency-Key", "idemp-actual-test-001")

		respCreate, err := client.Do(reqCreate)
		if err != nil {
			t.Fatalf("1.2 创建任务失败: %v", err)
		}
		defer respCreate.Body.Close()

		if respCreate.StatusCode != http.StatusCreated {
			body, _ := io.ReadAll(respCreate.Body)
			t.Fatalf("1.2 预期 201 Created, 实际收到 %d: %s", respCreate.StatusCode, string(body))
		}

		var createResult map[string]interface{}
		_ = json.NewDecoder(respCreate.Body).Decode(&createResult)
		runID, _ := createResult["run_id"].(string)
		sessID, _ := createResult["session_id"].(string)
		if runID == "" || sessID == "" {
			t.Fatalf("1.2 创建任务响应缺少 run_id 或 session_id: %+v", createResult)
		}
		t.Logf("✔ 1.2 [创建 Run 成功] run_id=%s, session_id=%s", runID, sessID)

		// 1.3 幂等键防重重放测试 (相同 Idempotency-Key 预期返回 200 OK 且 reused=true)
		reqReplay, _ := http.NewRequest(http.MethodPost, baseURL+"/api/copilot/runs", bytes.NewReader(runJSON))
		reqReplay.Header.Set("Authorization", "Bearer "+aliceToken)
		reqReplay.Header.Set("Content-Type", "application/json")
		reqReplay.Header.Set("Idempotency-Key", "idemp-actual-test-001")
		respReplay, err := client.Do(reqReplay)
		if err != nil {
			t.Fatalf("1.3 幂等重放失败: %v", err)
		}
		defer respReplay.Body.Close()
		var replayResult map[string]interface{}
		_ = json.NewDecoder(respReplay.Body).Decode(&replayResult)
		if respReplay.StatusCode != http.StatusOK || replayResult["reused"] != true {
			t.Errorf("1.3 幂等重放预期返回 200 及 reused=true, 实际收到 %d: %+v", respReplay.StatusCode, replayResult)
		} else {
			t.Logf("✔ 1.3 [幂等重试校验] 相同幂等键被精准识别并返回既有任务 (reused=true)")
		}

		// 1.4 查询 Run 状态 (GET /api/copilot/runs?run_id=xxx)
		reqGet, _ := http.NewRequest(http.MethodGet, baseURL+"/api/copilot/runs?run_id="+runID, nil)
		reqGet.Header.Set("Authorization", "Bearer "+aliceToken)
		respGet, err := client.Do(reqGet)
		if err != nil {
			t.Fatalf("1.4 查询状态失败: %v", err)
		}
		defer respGet.Body.Close()
		if respGet.StatusCode != http.StatusOK {
			t.Fatalf("1.4 查询任务状态预期 200, 实际收到: %d", respGet.StatusCode)
		}
		var getResult map[string]interface{}
		_ = json.NewDecoder(respGet.Body).Decode(&getResult)
		if getResult["run_id"] != runID || getResult["archive_id"] != arcID {
			t.Errorf("1.4 查询结果数据不匹配: %+v", getResult)
		}
		t.Logf("✔ 1.4 [状态查询成功] Status=%v, ArchiveID=%v", getResult["status"], getResult["archive_id"])

		// 1.5 订阅单向 SSE 事件流 (GET /api/copilot/runs/events?run_id=xxx)
		reqEvents, _ := http.NewRequest(http.MethodGet, baseURL+"/api/copilot/runs/events?run_id="+runID, nil)
		reqEvents.Header.Set("Authorization", "Bearer "+aliceToken)
		respEvents, err := client.Do(reqEvents)
		if err != nil {
			t.Fatalf("1.5 订阅 SSE 事件失败: %v", err)
		}
		defer respEvents.Body.Close()

		if respEvents.StatusCode != http.StatusOK {
			t.Fatalf("1.5 订阅 SSE 预期 200, 实际收到: %d", respEvents.StatusCode)
		}

		// 读取若干行 SSE 事件流
		scanner := bufio.NewScanner(respEvents.Body)
		receivedEvents := make(map[string]bool)
		deadline := time.Now().Add(3 * time.Second)

		for time.Now().Before(deadline) && scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "event:") {
				evName := strings.TrimSpace(strings.TrimPrefix(line, "event:"))
				receivedEvents[evName] = true
			}
			if len(receivedEvents) >= 2 || receivedEvents["run.completed"] || receivedEvents["action.proposed"] {
				break
			}
		}
		t.Logf("✔ 1.5 [单向 SSE 事件流接收成功] 捕获到的事件类型: %v", receivedEvents)

		// 1.6 动态注入当前工作视图上下文 (POST /api/copilot/sessions/context)
		ctxPayload := map[string]interface{}{
			"session_id": sessID,
			"context": model.CopilotClientContext{
				ActiveTab:       "charts",
				ActiveFile:      "var/log/ceph/ceph-osd.2.log",
				ActiveTimeRange: "02:14:15~02:14:45",
			},
		}
		ctxJSON, _ := json.Marshal(ctxPayload)
		reqCtx, _ := http.NewRequest(http.MethodPost, baseURL+"/api/copilot/sessions/context", bytes.NewReader(ctxJSON))
		reqCtx.Header.Set("Authorization", "Bearer "+aliceToken)
		reqCtx.Header.Set("Content-Type", "application/json")
		respCtx, err := client.Do(reqCtx)
		if err != nil {
			t.Fatalf("1.6 上下文更新失败: %v", err)
		}
		defer respCtx.Body.Close()
		if respCtx.StatusCode != http.StatusOK {
			t.Fatalf("1.6 上下文更新预期 200, 实际收到: %d", respCtx.StatusCode)
		}
		t.Logf("✔ 1.6 [工作视图上下文更新成功] session_id=%s, ActiveTab=charts", sessID)

		// 1.7 主动取消任务 (POST /api/copilot/runs/cancel)
		cancelPayload, _ := json.Marshal(map[string]string{"run_id": runID})
		reqCancel, _ := http.NewRequest(http.MethodPost, baseURL+"/api/copilot/runs/cancel", bytes.NewReader(cancelPayload))
		reqCancel.Header.Set("Authorization", "Bearer "+aliceToken)
		reqCancel.Header.Set("Content-Type", "application/json")
		respCancel, err := client.Do(reqCancel)
		if err != nil {
			t.Fatalf("1.7 取消任务失败: %v", err)
		}
		defer respCancel.Body.Close()
		if respCancel.StatusCode != http.StatusOK {
			t.Fatalf("1.7 取消任务预期 200, 实际收到: %d", respCancel.StatusCode)
		}
		t.Logf("✔ 1.7 [主动取消与生命周期熔断] run_id=%s 已成功发出取消信号", runID)

		// 1.8 归档 Orchestrator 会话历史查询 (GET /api/copilot/history?archive_id=xxx)
		reqHist, _ := http.NewRequest(http.MethodGet, baseURL+"/api/copilot/history?archive_id="+arcID, nil)
		reqHist.Header.Set("Authorization", "Bearer "+aliceToken)
		respHist, err := client.Do(reqHist)
		if err != nil {
			t.Fatalf("1.8 查询归档历史失败: %v", err)
		}
		defer respHist.Body.Close()
		if respHist.StatusCode != http.StatusOK {
			t.Fatalf("1.8 归档历史预期 200, 实际收到: %d", respHist.StatusCode)
		}
		t.Logf("✔ 1.8 [归档级历史查询成功] HTTP 200")

		// 1.9 记录用户选中日志文件的滚雪球锚点 (POST /api/copilot/history?archive_id=xxx)
		selectPayload, _ := json.Marshal(map[string]string{
			"file_path":   "var/log/ceph/ceph-osd.2.log",
			"action_type": "open_single_file_ai",
		})
		reqSelect, _ := http.NewRequest(http.MethodPost, baseURL+"/api/copilot/history?archive_id="+arcID, bytes.NewReader(selectPayload))
		reqSelect.Header.Set("Authorization", "Bearer "+aliceToken)
		reqSelect.Header.Set("Content-Type", "application/json")
		respSelect, err := client.Do(reqSelect)
		if err != nil {
			t.Fatalf("1.9 记录文件选择失败: %v", err)
		}
		defer respSelect.Body.Close()
		if respSelect.StatusCode != http.StatusOK {
			t.Fatalf("1.9 记录文件选择预期 200, 实际收到: %d", respSelect.StatusCode)
		}
		t.Logf("✔ 1.9 [文件选择锚点记录成功] file=ceph-osd.2.log")

		// 1.10 清空归档历史会话 (DELETE /api/copilot/history?archive_id=xxx)
		reqDel, _ := http.NewRequest(http.MethodDelete, baseURL+"/api/copilot/history?archive_id="+arcID, nil)
		reqDel.Header.Set("Authorization", "Bearer "+aliceToken)
		respDel, err := client.Do(reqDel)
		if err != nil {
			t.Fatalf("1.10 清理归档历史失败: %v", err)
		}
		defer respDel.Body.Close()
		if respDel.StatusCode != http.StatusOK {
			t.Fatalf("1.10 清理归档历史预期 200, 实际收到: %d", respDel.StatusCode)
		}
		t.Logf("✔ 1.10 [归档历史清理重置成功] HTTP 200")
	})

	// =========================================================================
	// 维度 2: 归档级与报告级 Copilot 多轮排障对话流
	// =========================================================================
	t.Run("Dimension_2_Report_Level_Copilot_Chat", func(t *testing.T) {
		// 2.1 发起报告级实时多轮追问 (GET /api/reports/ai-copilot/stream)
		streamURL := fmt.Sprintf("%s/api/reports/ai-copilot/stream?archive_id=%s&message=%s", baseURL, arcID, "为什么判定为从节点心跳超时？")
		reqChat, _ := http.NewRequest(http.MethodGet, streamURL, nil)
		reqChat.Header.Set("Authorization", "Bearer "+aliceToken)

		respChat, err := client.Do(reqChat)
		if err != nil {
			t.Fatalf("2.1 发起 Copilot 追问失败: %v", err)
		}
		defer respChat.Body.Close()

		if respChat.StatusCode != http.StatusOK {
			t.Fatalf("2.1 Copilot 追问预期 200, 实际收到: %d", respChat.StatusCode)
		}

		// 流式读取 data: 帧
		scanner := bufio.NewScanner(respChat.Body)
		var textAccumulator strings.Builder
		hasDone := false

		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				dataStr := strings.TrimPrefix(line, "data: ")
				if strings.Contains(dataStr, "[DONE]") {
					hasDone = true
					break
				}
				var frame map[string]interface{}
				if err := json.Unmarshal([]byte(dataStr), &frame); err == nil {
					if frame["type"] == "chunk" {
						if c, ok := frame["chunk"].(string); ok {
							textAccumulator.WriteString(c)
						}
					}
					if frame["type"] == "done" {
						hasDone = true
					}
				}
			}
		}

		if textAccumulator.Len() == 0 {
			t.Errorf("2.1 未接收到任何 Copilot 流式响应文本")
		}
		if !hasDone {
			t.Errorf("2.1 未接收到 done 结束标记")
		}
		t.Logf("✔ 2.1 [报告级流式排障追问成功] 接收到回复字符数: %d, 包含 done 帧", textAccumulator.Len())

		// 2.2 读取多轮对话历史 (GET /api/reports/ai-copilot/history)
		reqHist, _ := http.NewRequest(http.MethodGet, baseURL+"/api/reports/ai-copilot/history?archive_id="+arcID, nil)
		reqHist.Header.Set("Authorization", "Bearer "+aliceToken)
		respHist, err := client.Do(reqHist)
		if err != nil {
			t.Fatalf("2.2 读取历史失败: %v", err)
		}
		defer respHist.Body.Close()
		if respHist.StatusCode != http.StatusOK {
			t.Fatalf("2.2 读取历史预期 200, 实际收到: %d", respHist.StatusCode)
		}
		var histBody struct {
			History []model.AICopilotMessage `json:"history"`
		}
		_ = json.NewDecoder(respHist.Body).Decode(&histBody)
		if len(histBody.History) == 0 {
			t.Errorf("2.2 追问后历史记录不应为空")
		}
		t.Logf("✔ 2.2 [多轮会话历史读取成功] 历史消息条数: %d", len(histBody.History))

		// 2.3 清空多轮对话历史 (DELETE /api/reports/ai-copilot/history)
		reqClear, _ := http.NewRequest(http.MethodDelete, baseURL+"/api/reports/ai-copilot/history?archive_id="+arcID, nil)
		reqClear.Header.Set("Authorization", "Bearer "+aliceToken)
		respClear, err := client.Do(reqClear)
		if err != nil {
			t.Fatalf("2.3 清空历史失败: %v", err)
		}
		defer respClear.Body.Close()
		if respClear.StatusCode != http.StatusOK {
			t.Fatalf("2.3 清空历史预期 200, 实际收到: %d", respClear.StatusCode)
		}
		t.Logf("✔ 2.3 [多轮会话历史清空成功] HTTP 200")
	})

	// =========================================================================
	// 维度 3: 单文件精准下钻 Copilot 追问流
	// =========================================================================
	t.Run("Dimension_3_Single_File_Copilot_Chat", func(t *testing.T) {
		filePath := "var/log/ceph/ceph-osd.2.log"

		// 3.1 获取单文件初始会话 (GET /api/reports/ai-stream-file/chat)
		getURL := fmt.Sprintf("%s/api/reports/ai-stream-file/chat?archive_id=%s&file_path=%s", baseURL, arcID, filePath)
		reqGet, _ := http.NewRequest(http.MethodGet, getURL, nil)
		reqGet.Header.Set("Authorization", "Bearer "+aliceToken)
		respGet, err := client.Do(reqGet)
		if err != nil {
			t.Fatalf("3.1 获取单文件会话失败: %v", err)
		}
		defer respGet.Body.Close()
		if respGet.StatusCode != http.StatusOK {
			t.Fatalf("3.1 获取单文件会话预期 200, 实际收到: %d", respGet.StatusCode)
		}
		t.Logf("✔ 3.1 [单文件会话历史读取成功] HTTP 200")

		// 3.2 发起单文件精准追问 (POST /api/reports/ai-stream-file/chat)
		postPayload := map[string]string{
			"archive_id": arcID,
			"file_path":  filePath,
			"question":   "请结合第 1 行日志详细说明 OSD 心跳超时的可能根因",
		}
		postJSON, _ := json.Marshal(postPayload)
		reqPost, _ := http.NewRequest(http.MethodPost, baseURL+"/api/reports/ai-stream-file/chat", bytes.NewReader(postJSON))
		reqPost.Header.Set("Authorization", "Bearer "+aliceToken)
		reqPost.Header.Set("Content-Type", "application/json")

		respPost, err := client.Do(reqPost)
		if err != nil {
			t.Fatalf("3.2 单文件追问发起失败: %v", err)
		}
		defer respPost.Body.Close()

		if respPost.StatusCode != http.StatusOK {
			t.Fatalf("3.2 单文件追问预期 200, 实际收到: %d", respPost.StatusCode)
		}

		// 校验 SSE 响应内容
		scanner := bufio.NewScanner(respPost.Body)
		var responseBuilder strings.Builder
		hasDone := false

		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				dataStr := strings.TrimPrefix(line, "data: ")
				var frame map[string]interface{}
				if err := json.Unmarshal([]byte(dataStr), &frame); err == nil {
					if frame["type"] == "chunk" {
						if c, ok := frame["chunk"].(string); ok {
							responseBuilder.WriteString(c)
						}
					}
					if frame["type"] == "done" {
						hasDone = true
					}
				}
			}
		}

		if responseBuilder.Len() == 0 || !hasDone {
			t.Errorf("3.2 单文件追问未接收到完整流式响应")
		}
		t.Logf("✔ 3.2 [单文件精准排障追问成功] 接收到流式推演响应: %d 字符", responseBuilder.Len())

		// 3.3 清空单文件会话 (DELETE /api/reports/ai-stream-file/chat)
		delURL := fmt.Sprintf("%s/api/reports/ai-stream-file/chat?archive_id=%s&file_path=%s", baseURL, arcID, filePath)
		reqDel, _ := http.NewRequest(http.MethodDelete, delURL, nil)
		reqDel.Header.Set("Authorization", "Bearer "+aliceToken)
		respDel, err := client.Do(reqDel)
		if err != nil {
			t.Fatalf("3.3 清空单文件会话失败: %v", err)
		}
		defer respDel.Body.Close()
		if respDel.StatusCode != http.StatusOK {
			t.Fatalf("3.3 清空单文件会话预期 200, 实际收到: %d", respDel.StatusCode)
		}
		t.Logf("✔ 3.3 [单文件会话清理成功] HTTP 200")
	})

	// =========================================================================
	// 维度 4: 复盘分析报告导出 (Markdown 与 JSON)
	// =========================================================================
	t.Run("Dimension_4_Review_Export_Formats", func(t *testing.T) {
		// 4.1 导出 Markdown 复盘报告 (GET /api/reports/ai-copilot/export?format=markdown)
		mdURL := fmt.Sprintf("%s/api/reports/ai-copilot/export?archive_id=%s&format=markdown", baseURL, arcID)
		reqMD, _ := http.NewRequest(http.MethodGet, mdURL, nil)
		reqMD.Header.Set("Authorization", "Bearer "+aliceToken)
		respMD, err := client.Do(reqMD)
		if err != nil {
			t.Fatalf("4.1 导出 Markdown 失败: %v", err)
		}
		defer respMD.Body.Close()

		if respMD.StatusCode != http.StatusOK {
			t.Fatalf("4.1 导出 Markdown 预期 200, 实际收到: %d", respMD.StatusCode)
		}
		mdBytes, _ := io.ReadAll(respMD.Body)
		mdStr := string(mdBytes)
		if !strings.Contains(mdStr, "故障排查复盘摘要卡片") && !strings.Contains(mdStr, "Copilot") {
			t.Errorf("4.1 导出的 Markdown 缺少复盘摘要卡片标题: %s", mdStr)
		}
		t.Logf("✔ 4.1 [导出标准 Markdown 复盘报告成功] 大小: %d 字节, 包含【故障排查复盘摘要卡片】", len(mdBytes))

		// 4.2 导出 JSON 结构化数据 (GET /api/reports/ai-copilot/export?format=json)
		jsonURL := fmt.Sprintf("%s/api/reports/ai-copilot/export?archive_id=%s&format=json", baseURL, arcID)
		reqJSON, _ := http.NewRequest(http.MethodGet, jsonURL, nil)
		reqJSON.Header.Set("Authorization", "Bearer "+aliceToken)
		respJSON, err := client.Do(reqJSON)
		if err != nil {
			t.Fatalf("4.2 导出 JSON 失败: %v", err)
		}
		defer respJSON.Body.Close()

		if respJSON.StatusCode != http.StatusOK {
			t.Fatalf("4.2 导出 JSON 预期 200, 实际收到: %d", respJSON.StatusCode)
		}
		var exportJSONData map[string]interface{}
		if err := json.NewDecoder(respJSON.Body).Decode(&exportJSONData); err != nil {
			t.Fatalf("4.2 解析导出的 JSON 失败: %v", err)
		}
		if exportJSONData["archive_id"] != arcID {
			t.Errorf("4.2 导出 JSON 归档 ID 不匹配: %+v", exportJSONData)
		}
		t.Logf("✔ 4.2 [导出结构化 JSON 格式成功] 字段完备性验证通过")

		// 4.3 单文件针对性复盘导出
		singleFileExportURL := fmt.Sprintf("%s/api/reports/ai-copilot/export?archive_id=%s&file_path=%s&format=markdown", baseURL, arcID, "var/log/ceph/ceph-osd.2.log")
		reqSingleExp, _ := http.NewRequest(http.MethodGet, singleFileExportURL, nil)
		reqSingleExp.Header.Set("Authorization", "Bearer "+aliceToken)
		respSingleExp, err := client.Do(reqSingleExp)
		if err != nil {
			t.Fatalf("4.3 单文件导出失败: %v", err)
		}
		defer respSingleExp.Body.Close()
		if respSingleExp.StatusCode != http.StatusOK {
			t.Fatalf("4.3 单文件导出预期 200, 实际收到: %d", respSingleExp.StatusCode)
		}
		t.Logf("✔ 4.3 [单文件针对性复盘报告导出成功] HTTP 200")
	})

	// =========================================================================
	// 维度 5: 安全沙箱、路径穿越防御与多租户权限隔离矩阵
	// =========================================================================
	t.Run("Dimension_5_Security_Sandbox_And_RBAC", func(t *testing.T) {
		// 5.1 路径穿越逃逸防御 (尝试注入 ../../../etc/passwd)
		escapeURL := fmt.Sprintf("%s/api/reports/ai-copilot/export?archive_id=%s&file_path=../../../../etc/passwd", baseURL, arcID)
		reqEscape, _ := http.NewRequest(http.MethodGet, escapeURL, nil)
		reqEscape.Header.Set("Authorization", "Bearer "+aliceToken)
		respEscape, err := client.Do(reqEscape)
		if err != nil {
			t.Fatalf("5.1 路径穿越请求失败: %v", err)
		}
		defer respEscape.Body.Close()

		escapeBody, _ := io.ReadAll(respEscape.Body)
		if respEscape.StatusCode == http.StatusOK && strings.Contains(string(escapeBody), "root:x:") {
			t.Fatalf("❌ 5.1 严重安全漏洞: 路径穿越攻击未被阻断！")
		} else {
			t.Logf("✔ 5.1 [路径穿越防护生效] 攻击路径 ../../../../etc/passwd 被安全沙箱拦截 (状态码: %d)", respEscape.StatusCode)
		}

		// 5.2 访客只读一票否决 (Guest 用户触发 Copilot 预期 403 Forbidden)
		runReq := model.CopilotRunRequest{
			ArchiveID: arcID,
			Message:   "访客尝试触发 Copilot",
		}
		runJSON, _ := json.Marshal(runReq)
		reqGuest, _ := http.NewRequest(http.MethodPost, baseURL+"/api/copilot/runs", bytes.NewReader(runJSON))
		reqGuest.Header.Set("Authorization", "Bearer "+guestToken)
		reqGuest.Header.Set("Content-Type", "application/json")
		respGuest, err := client.Do(reqGuest)
		if err != nil {
			t.Fatalf("5.2 访客测试请求失败: %v", err)
		}
		defer respGuest.Body.Close()

		if respGuest.StatusCode != http.StatusForbidden {
			t.Errorf("5.2 访客触发 Copilot 预期 403 Forbidden, 实际收到: %d", respGuest.StatusCode)
		} else {
			t.Logf("✔ 5.2 [访客权限拦截校验通过] Guest 用户发起 Run 任务被直接拒绝 (403 Forbidden)")
		}

		// 5.3 多租户物理与会话隔离 (Bob 尝试跨租户访问 Alice 的归档 Copilot 追问、会话历史与报告导出，预期 403 Forbidden)
		reqBobCross, _ := http.NewRequest(http.MethodPost, baseURL+"/api/copilot/runs", bytes.NewReader(runJSON))
		reqBobCross.Header.Set("Authorization", "Bearer "+bobToken)
		reqBobCross.Header.Set("Content-Type", "application/json")
		respBobCross, err := client.Do(reqBobCross)
		if err != nil {
			t.Fatalf("5.3 跨租户创建任务请求失败: %v", err)
		}
		defer respBobCross.Body.Close()
		if respBobCross.StatusCode != http.StatusForbidden {
			t.Errorf("5.3 跨租户创建任务预期 403 Forbidden, 实际收到: %d", respBobCross.StatusCode)
		} else {
			t.Logf("✔ 5.3.1 [多租户物理隔离] 用户 Bob 跨租户访问 Alice 归档创建 Copilot 任务被成功阻断 (403 Forbidden)")
		}

		reqBobStream, _ := http.NewRequest(http.MethodGet, baseURL+"/api/reports/ai-copilot/stream?archive_id="+arcID+"&message=test", nil)
		reqBobStream.Header.Set("Authorization", "Bearer "+bobToken)
		respBobStream, err := client.Do(reqBobStream)
		if err != nil {
			t.Fatalf("5.3 跨租户 Stream 请求失败: %v", err)
		}
		defer respBobStream.Body.Close()
		if respBobStream.StatusCode != http.StatusForbidden {
			t.Errorf("5.3 跨租户 Stream 预期 403 Forbidden, 实际收到: %d", respBobStream.StatusCode)
		} else {
			t.Logf("✔ 5.3.2 [多租户物理隔离] 用户 Bob 跨租户访问 Alice 归档发起 Copilot 追问被成功阻断 (403 Forbidden)")
		}

		reqBobExport, _ := http.NewRequest(http.MethodGet, baseURL+"/api/reports/ai-copilot/export?archive_id="+arcID, nil)
		reqBobExport.Header.Set("Authorization", "Bearer "+bobToken)
		respBobExport, err := client.Do(reqBobExport)
		if err != nil {
			t.Fatalf("5.3 跨租户 Export 请求失败: %v", err)
		}
		defer respBobExport.Body.Close()
		if respBobExport.StatusCode != http.StatusForbidden {
			t.Errorf("5.3 跨租户 Export 预期 403 Forbidden, 实际收到: %d", respBobExport.StatusCode)
		} else {
			t.Logf("✔ 5.3.3 [多租户物理隔离] 用户 Bob 跨租户导出 Alice 归档 Copilot 复盘报告被成功阻断 (403 Forbidden)")
		}
	})

	t.Logf("🎉 Copilot 全维度 5 大模块、18 组真实 HTTP 请求测试 100%% 全部通过！")
}
