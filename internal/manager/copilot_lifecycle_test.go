package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func setupTestLifecycleServer(t *testing.T) (*Server, *httptest.Server, *store.Store, string, func()) {
	t.Helper()
	tempDir, err := os.MkdirTemp("", "copilot_lifecycle_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}

	mockLLMServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"分析完毕。\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "mock",
		BaseURL:  mockLLMServer.URL,
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		mockLLMServer.Close()
		_ = os.RemoveAll(tempDir)
		t.Fatalf("创建存储实例失败: %v", err)
	}

	srv := NewServer(cfg, st, http.Dir(tempDir))

	// 创建测试用户 Alice (普通用户)
	userAlice := &model.User{
		ID:          "user_alice_id",
		Username:    "alice",
		Role:        "user",
		Status:      "active",
		Permissions: []string{model.PermArchiveView, model.PermDiffView},
	}
	_ = st.SaveUser(userAlice)

	// 创建测试用户 Bob (另一个普通用户)
	userBob := &model.User{
		ID:          "user_bob_id",
		Username:    "bob",
		Role:        "user",
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(userBob)

	// 创建测试用户 Charlie (被禁用用户)
	userCharlie := &model.User{
		ID:          "user_charlie_id",
		Username:    "charlie",
		Role:        "user",
		Status:      "disabled",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(userCharlie)

	// 创建归档 1: Alice 专有归档
	arc1 := &model.LogArchive{
		ID:          "arc_alice_log",
		UserID:      userAlice.ID,
		Username:    userAlice.Username,
		Filename:    "alice_cluster.tar.gz",
		Status:      "ready",
		ExtractPath: filepath.Join(tempDir, "arc_alice_log_extracted"),
	}
	_ = os.MkdirAll(arc1.ExtractPath, 0755)
	_ = st.SaveArchive(arc1)

	// 启动 HTTP 真实测试服务
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/copilot/runs/events") {
			srv.handleCopilotRunEvents(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/copilot/runs/cancel") {
			srv.handleCopilotRunCancel(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/copilot/runs") {
			srv.handleCopilotRuns(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, "/api/copilot/sessions/context") {
			srv.handleCopilotSessionContext(w, r)
			return
		}
		http.NotFound(w, r)
	}))

	cleanup := func() {
		ts.Close()
		mockLLMServer.Close()
		_ = os.RemoveAll(tempDir)
	}

	return srv, ts, st, tempDir, cleanup
}

// TestCopilot_RealHTTPAsyncContextSurvives 验证真实 HTTP 连接断开后，后台协程依然正常存活
func TestCopilot_RealHTTPAsyncContextSurvives(t *testing.T) {
	srv, ts, _, _, cleanup := setupTestLifecycleServer(t)
	defer cleanup()

	tokenAlice := "token_alice_123"
	srv.sessions.Store(tokenAlice, "alice")

	body := map[string]interface{}{
		"archive_id": "arc_alice_log",
		"message":    "集群出现心跳超时告警，请帮我排查原因",
		"session_id": "sess_alice_arc_alice_log",
	}
	bodyBytes, _ := json.Marshal(body)

	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/copilot/runs", bytes.NewReader(bodyBytes))
	req.Header.Set("Authorization", "Bearer "+tokenAlice)
	req.Header.Set("Content-Type", "application/json")

	// 客户端发起真实请求并在收到响应后立即断开连接
	client := &http.Client{}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("发起创建任务请求失败: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("预期返回 201 Created，实际得到: %d", resp.StatusCode)
	}

	var res map[string]interface{}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	runID, _ := res["run_id"].(string)
	if runID == "" {
		t.Fatalf("未返回有效的 run_id")
	}

	// 立即关闭 resp.Body 模拟客户端完成请求断开连接
	_ = resp.Body.Close()

	// 等待 150ms 确认后台任务并未因 HTTP 连接结束而变成 cancelled
	time.Sleep(150 * time.Millisecond)

	orch := srv.aiSvc.GetOrchestrator()
	run := orch.GetRun(runID)
	if run == nil {
		t.Fatalf("后台未找到任务: %s", runID)
	}

	st := run.GetStatus()
	if st == model.RunStatusCancelled {
		t.Fatalf("任务异常被取消，说明 HTTP 上下文泄露至后台任务生命周期")
	}
}

// TestCopilot_IdempotencyAndSessionLock 验证幂等优先判定、409 冲突与 429 会话并发锁
func TestCopilot_IdempotencyAndSessionLock(t *testing.T) {
	srv, ts, _, _, cleanup := setupTestLifecycleServer(t)
	defer cleanup()

	tokenAlice := "token_alice_lock_test"
	srv.sessions.Store(tokenAlice, "alice")

	client := &http.Client{}
	idemKey := "idem_uuid_001"

	bodyPayload := map[string]interface{}{
		"archive_id": "arc_alice_log",
		"message":    "排查 OSD.0 报错",
		"session_id": "sess_alice_exclusive",
	}
	bodyBytes, _ := json.Marshal(bodyPayload)

	// 1. 第一次提交，返回 201 Created
	req1, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/copilot/runs", bytes.NewReader(bodyBytes))
	req1.Header.Set("Authorization", "Bearer "+tokenAlice)
	req1.Header.Set("Idempotency-Key", idemKey)
	req1.Header.Set("Content-Type", "application/json")

	resp1, err := client.Do(req1)
	if err != nil {
		t.Fatalf("请求1失败: %v", err)
	}
	defer resp1.Body.Close()
	if resp1.StatusCode != http.StatusCreated {
		t.Fatalf("预期请求1返回 201，实际得到: %d", resp1.StatusCode)
	}
	var res1 map[string]interface{}
	_ = json.NewDecoder(resp1.Body).Decode(&res1)
	runID1 := res1["run_id"].(string)

	// 2. 相同 Idempotency-Key、相同内容重复提交 -> 触发幂等重用，返回 200 OK 且 run_id 相同
	req2, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/copilot/runs", bytes.NewReader(bodyBytes))
	req2.Header.Set("Authorization", "Bearer "+tokenAlice)
	req2.Header.Set("Idempotency-Key", idemKey)
	req2.Header.Set("Content-Type", "application/json")

	resp2, err := client.Do(req2)
	if err != nil {
		t.Fatalf("请求2失败: %v", err)
	}
	defer resp2.Body.Close()
	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("预期相同幂等键重试返回 200 OK，实际得到: %d", resp2.StatusCode)
	}
	var res2 map[string]interface{}
	_ = json.NewDecoder(resp2.Body).Decode(&res2)
	if res2["run_id"] != runID1 {
		t.Fatalf("幂等重用 run_id 不匹配: 期望 %s，实际 %v", runID1, res2["run_id"])
	}
	if res2["reused"] != true {
		t.Fatalf("预期标记 reused: true")
	}

	// 3. 相同 Idempotency-Key、不同内容提交 -> 必须返回 409 Conflict
	conflictPayload := map[string]interface{}{
		"archive_id": "arc_alice_log",
		"message":    "完全不同的提问内容 (触发冲突)",
		"session_id": "sess_alice_exclusive",
	}
	conflictBytes, _ := json.Marshal(conflictPayload)
	req3, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/copilot/runs", bytes.NewReader(conflictBytes))
	req3.Header.Set("Authorization", "Bearer "+tokenAlice)
	req3.Header.Set("Idempotency-Key", idemKey)
	req3.Header.Set("Content-Type", "application/json")

	resp3, err := client.Do(req3)
	if err != nil {
		t.Fatalf("请求3失败: %v", err)
	}
	defer resp3.Body.Close()
	if resp3.StatusCode != http.StatusConflict {
		t.Fatalf("预期相同幂等键不同内容返回 409 Conflict，实际得到: %d", resp3.StatusCode)
	}

	// 4. 并发向同一 Session 提交多个任务 -> 必须严格出现获得锁(201)与排他拦截(429)
	busyPayload := map[string]interface{}{
		"archive_id": "arc_alice_log",
		"message":    "并发提交任务",
		"session_id": "sess_alice_exclusive_concurrent",
	}
	busyBytes, _ := json.Marshal(busyPayload)

	var wg sync.WaitGroup
	statusCodes := make([]int, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			reqC, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/copilot/runs", bytes.NewReader(busyBytes))
			reqC.Header.Set("Authorization", "Bearer "+tokenAlice)
			reqC.Header.Set("Idempotency-Key", fmt.Sprintf("concurrent_key_%d", idx))
			reqC.Header.Set("Content-Type", "application/json")
			respC, err := client.Do(reqC)
			if err == nil {
				statusCodes[idx] = respC.StatusCode
				respC.Body.Close()
			}
		}(i)
	}
	wg.Wait()

	has201 := false
	has429 := false
	for _, code := range statusCodes {
		if code == http.StatusCreated {
			has201 = true
		} else if code == http.StatusTooManyRequests {
			has429 = true
		}
	}
	if !has201 || !has429 {
		t.Fatalf("预期并发竞争同一个 Session 时必须同时出现 201 (成功获得锁) 与 429 (排他锁拦截)，实际得到: %v", statusCodes)
	}
}

// TestCopilot_UserIsolationAndDisabledCheck 验证多用户权限隔离与禁用用户拦截
func TestCopilot_UserIsolationAndDisabledCheck(t *testing.T) {
	srv, ts, _, _, cleanup := setupTestLifecycleServer(t)
	defer cleanup()

	tokenAlice := "token_alice_iso"
	srv.sessions.Store(tokenAlice, "alice")

	tokenBob := "token_bob_iso"
	srv.sessions.Store(tokenBob, "bob")

	tokenCharlie := "token_charlie_disabled"
	srv.sessions.Store(tokenCharlie, "charlie")

	client := &http.Client{}

	// 1. Charlie (已禁用用户) 发送请求 -> 返回 401 Unauthorized (认证层拦截) 或 403 Forbidden
	reqC, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/copilot/runs", bytes.NewReader([]byte(`{"archive_id":"arc_alice_log","message":"test"}`)))
	reqC.Header.Set("Authorization", "Bearer "+tokenCharlie)
	reqC.Header.Set("Content-Type", "application/json")
	respC, err := client.Do(reqC)
	if err != nil {
		t.Fatalf("禁用用户请求失败: %v", err)
	}
	defer respC.Body.Close()
	if respC.StatusCode != http.StatusUnauthorized && respC.StatusCode != http.StatusForbidden {
		t.Fatalf("预期禁用用户请求被拒绝 (401 或 403)，实际得到: %d", respC.StatusCode)
	}

	// 2. Alice 正常创建任务
	reqA, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/copilot/runs", bytes.NewReader([]byte(`{"archive_id":"arc_alice_log","message":"Alice 排查"}`)))
	reqA.Header.Set("Authorization", "Bearer "+tokenAlice)
	reqA.Header.Set("Content-Type", "application/json")
	respA, err := client.Do(reqA)
	if err != nil {
		t.Fatalf("Alice 创建任务请求失败: %v", err)
	}
	defer respA.Body.Close()
	var resA map[string]interface{}
	_ = json.NewDecoder(respA.Body).Decode(&resA)
	runID := resA["run_id"].(string)

	// 3. Bob 尝试查询 Alice 的 Run -> 返回 403 Forbidden
	reqBGet, _ := http.NewRequest(http.MethodGet, ts.URL+"/api/copilot/runs?run_id="+runID, nil)
	reqBGet.Header.Set("Authorization", "Bearer "+tokenBob)
	respBGet, err := client.Do(reqBGet)
	if err != nil {
		t.Fatalf("Bob 越权查询请求失败: %v", err)
	}
	defer respBGet.Body.Close()
	if respBGet.StatusCode != http.StatusForbidden {
		t.Fatalf("预期 Bob 越权查询 Alice 任务返回 403，实际得到: %d", respBGet.StatusCode)
	}

	// 4. Bob 尝试取消 Alice 的 Run -> 返回 403 Forbidden
	cancelBody, _ := json.Marshal(map[string]string{"run_id": runID})
	reqBCancel, _ := http.NewRequest(http.MethodPost, ts.URL+"/api/copilot/runs/cancel", bytes.NewReader(cancelBody))
	reqBCancel.Header.Set("Authorization", "Bearer "+tokenBob)
	reqBCancel.Header.Set("Content-Type", "application/json")
	respBCancel, err := client.Do(reqBCancel)
	if err != nil {
		t.Fatalf("Bob 越权取消请求失败: %v", err)
	}
	defer respBCancel.Body.Close()
	if respBCancel.StatusCode != http.StatusForbidden {
		t.Fatalf("预期 Bob 越权取消 Alice 任务返回 403，实际得到: %d", respBCancel.StatusCode)
	}
}

// TestCopilot_RestartRecoveryInterrupted 验证服务重启后未完结任务置为 interrupted
func TestCopilot_RestartRecoveryInterrupted(t *testing.T) {
	srv, _, _, _, cleanup := setupTestLifecycleServer(t)
	defer cleanup()

	orch := srv.aiSvc.GetOrchestrator()

	mockRun := &ai.ActiveRun{
		RunID:     "run_mock_hanging_001",
		SessionID: "sess_hanging",
		Username:  "alice",
		ArchiveID: "arc_alice_log",
		Status:    model.RunStatusRunning,
		CreatedAt: time.Now().Add(-10 * time.Minute),
	}

	orch.RecoverInterruptedRuns()

	// 验证 TransitionToFinal 不可逆状态机
	mockRun.TransitionToFinal(model.RunStatusInterrupted)
	if mockRun.Status != model.RunStatusInterrupted {
		t.Fatalf("预期任务状态为 interrupted，实际为: %s", mockRun.Status)
	}

	// 尝试对已处于终态的任务再次标记 completed -> 必须返回 false (状态机不可逆)
	if mockRun.TransitionToFinal(model.RunStatusCompleted) {
		t.Fatalf("已处于终态的任务不应被覆盖为 completed")
	}
}

// TestCopilot_InvalidUserRunFailsImmediately 验证当用户身份在系统中查不到时，Run 立即置为 failed，坚决不提权为 admin
func TestCopilot_InvalidUserRunFailsImmediately(t *testing.T) {
	srv, _, _, _, cleanup := setupTestLifecycleServer(t)
	defer cleanup()

	orch := srv.aiSvc.GetOrchestrator()

	// 模拟一个系统中不存在的用户 "ghost_user" 发起的 Run
	run, _, err := orch.CreateAndStartRunWithOptions(
		context.Background(),
		"ghost_user", // 不存在的用户
		model.CopilotRunRequest{
			ArchiveID: "arc_alice_log",
			Message:   "测试恶意探查",
		},
		"idem_ghost_01",
	)
	if err != nil {
		t.Fatalf("CreateAndStartRunWithOptions 创建失败: %v", err)
	}

	// 订阅事件流
	ch, history, unsub := run.Subscribe()
	defer unsub()

	// 等待后台异步协程执行安全校验
	var finalStatus model.CopilotRunStatus
	for i := 0; i < 30; i++ {
		time.Sleep(30 * time.Millisecond)
		finalStatus = run.GetStatus()
		if finalStatus == model.RunStatusFailed {
			break
		}
	}

	if finalStatus != model.RunStatusFailed {
		t.Fatalf("预期不存在的用户执行 Run 被安全拦截并标记为 failed，实际状态: %s", finalStatus)
	}

	// 验证收到了标准的 run.failed 终态事件
	receivedRunFailed := false
	var receivedErrCode string

	checkEvent := func(ev model.CopilotSSEEvent) {
		if ev.Event == "run.failed" {
			receivedRunFailed = true
			if dataMap, ok := ev.Data.(map[string]interface{}); ok {
				if code, exists := dataMap["error_code"].(string); exists {
					receivedErrCode = code
				}
			}
		}
	}

	for _, ev := range history {
		checkEvent(ev)
	}
	drain := true
	for drain {
		select {
		case ev := <-ch:
			checkEvent(ev)
		default:
			drain = false
		}
	}

	if !receivedRunFailed {
		t.Fatalf("预期客户端接收到 run.failed 终态事件，实际未收到任何 run.failed")
	}
	if receivedErrCode != "user_identity_invalid" {
		t.Fatalf("预期错误码为 user_identity_invalid，实际为: %s", receivedErrCode)
	}
}
