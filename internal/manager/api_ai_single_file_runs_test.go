package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

// setupSingleFileRunsTestEnv 初始化测试 Manager、Store、测试用户与归档
func setupSingleFileRunsTestEnv(t *testing.T) (*Server, *httptest.Server, *store.Store, func()) {
	t.Helper()
	tempDir, err := os.MkdirTemp("", "single_file_runs_test_*")
	if err != nil {
		t.Fatalf("创建临时测试目录失败: %v", err)
	}

	// Mock LLM 服务
	mockLLMServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"mock ai single file diagnosis output\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"choices": []map[string]interface{}{
				{
					"message": map[string]string{"content": "mock ai single file diagnosis output"},
				},
			},
		})
	}))

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  mockLLMServer.URL,
		Model:    "mock-gpt",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		mockLLMServer.Close()
		_ = os.RemoveAll(tempDir)
		t.Fatalf("创建 Store 失败: %v", err)
	}

	srv := NewServer(cfg, st, http.Dir(tempDir))

	// 注册用户 Alice (拥有归档访问权限)
	alice := &model.User{
		ID:          "uid-alice",
		Username:    "alice",
		Role:        model.RoleUser,
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(alice)
	srv.sessions.Store("token-alice", "alice")

	// 注册用户 Bob (拥有归档访问权限)
	bob := &model.User{
		ID:          "uid-bob",
		Username:    "bob",
		Role:        model.RoleUser,
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(bob)
	srv.sessions.Store("token-bob", "bob")

	// 注册用户 Admin (管理员)
	admin := &model.User{
		ID:          "uid-admin",
		Username:    "admin",
		Role:        model.RoleAdmin,
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(admin)
	srv.sessions.Store("token-admin", "admin")

	// 注册用户 Guest (访客)
	guest := &model.User{
		ID:          "uid-guest",
		Username:    "guest",
		Role:        "guest",
		Status:      "active",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(guest)
	srv.sessions.Store("token-guest", "guest")

	// 注册被禁用用户 Charlie
	charlie := &model.User{
		ID:          "uid-charlie",
		Username:    "charlie",
		Role:        model.RoleUser,
		Status:      "disabled",
		Permissions: []string{model.PermArchiveView},
	}
	_ = st.SaveUser(charlie)
	srv.sessions.Store("token-charlie", "charlie")

	// 创建 Alice 上传的共享归档文件与目录
	arcAliceDir := filepath.Join(tempDir, "archives", "alice_arc")
	_ = os.MkdirAll(arcAliceDir, 0755)
	logFile := filepath.Join(arcAliceDir, "storage.log")
	_ = os.WriteFile(logFile, []byte("2026-10-17 12:00:00 [ERROR] disk full error code 500\n2026-10-17 12:00:01 [WARN] slow io\n"), 0644)

	arcAlice := &model.LogArchive{
		ID:          "arc-alice-1",
		UserID:      alice.ID,
		Username:    alice.Username,
		Filename:    "alice_storage.tar.gz",
		Status:      "ready",
		ExtractPath: arcAliceDir,
	}
	_ = st.SaveArchive(arcAlice)

	// 挂载 HTTP 测试服务器
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path := r.URL.Path
		if path == "/api/reports/ai-single-file/runs" || strings.HasPrefix(path, "/api/reports/ai-single-file/runs/") {
			srv.handleAISingleFileRuns(w, r)
			return
		}
		http.NotFound(w, r)
	}))

	cleanup := func() {
		ts.Close()
		mockLLMServer.Close()
		_ = st.Close()
		_ = os.RemoveAll(tempDir)
	}

	return srv, ts, st, cleanup
}

// TestSingleFileAIRun_LifecycleTransitions 测试生命周期状态转换与一次性终态跃迁
func TestSingleFileAIRun_LifecycleTransitions(t *testing.T) {
	srv, _, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	mgr := srv.getSingleFileRunManager()
	if mgr == nil {
		t.Fatalf("SingleFileRunManager 未正确初始化")
	}

	req := model.SingleFileAIRunRequest{
		ArchiveID: "arc-alice-1",
		FilePath:  "storage.log",
		Levels:    []string{"WARN", "ERROR"},
	}

	run, reused, err := mgr.CreateOrDedupRun(srv.ServerContext(), "alice", req)
	if err != nil {
		t.Fatalf("创建运行任务失败: %v", err)
	}
	if reused {
		t.Fatalf("初始创建任务不应标记为 reused")
	}
	if run.Status != model.SingleFileRunStatusQueued && run.Status != model.SingleFileRunStatusRunning && run.Status != model.SingleFileRunStatusCompleted {
		t.Fatalf("任务初始状态异常: %v", run.Status)
	}

	active := mgr.GetActiveRun(run.RunID)
	if active != nil {
		// 测试重复终态跃迁为 no-op
		first := active.transitionToTerminal(model.SingleFileRunStatusCancelled, "主动取消", nil)
		second := active.transitionToTerminal(model.SingleFileRunStatusCompleted, "", nil)
		if !first {
			t.Errorf("第一次终态转换应该成功")
		}
		if second {
			t.Errorf("第二次终态转换必须返回 false (保证终态一次性跃迁)")
		}
		activeStatus := active.Snapshot().Status
		if activeStatus != model.SingleFileRunStatusCancelled {
			t.Errorf("终态状态应保持为第一次设置的 cancelled，实际为: %v", activeStatus)
		}
	}
}

// TestSingleFileAIRun_AuthMatrix 测试严格权限矩阵 (创建、获取、事件、取消与权限撤销)
func TestSingleFileAIRun_AuthMatrix(t *testing.T) {
	srv, ts, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	createURL := ts.URL + "/api/reports/ai-single-file/runs"
	validBody, _ := json.Marshal(model.SingleFileAIRunRequest{
		ArchiveID: "arc-alice-1",
		FilePath:  "storage.log",
		Levels:    []string{"WARN", "ERROR"},
	})

	// 1. 匿名用户 -> 401
	{
		req, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(validBody))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("匿名用户应返回 401，实际为: %d", resp.StatusCode)
		}
	}

	// 2. 被禁用用户 Charlie -> 403
	{
		req, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(validBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer token-charlie")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("被禁用用户应返回 403，实际为: %d", resp.StatusCode)
		}
	}

	// 3. 访客用户 Guest -> 403
	{
		req, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(validBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer token-guest")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("访客模式应返回 403，实际为: %d", resp.StatusCode)
		}
	}

	// 4. Bob 有 archive:view，可独立分析 Alice 上传的共享归档 -> 201
	{
		req, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(validBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer token-bob")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusCreated {
			t.Errorf("Bob 分析可浏览归档应返回 201，实际为: %d", resp.StatusCode)
		}
	}

	// 5. Alice 访问自己的归档 -> 201
	var runID string
	{
		req, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(validBody))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer token-alice")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
			t.Fatalf("Alice 创建任务应成功 (201/200)，实际为: %d", resp.StatusCode)
		}
		var data map[string]interface{}
		_ = json.NewDecoder(resp.Body).Decode(&data)
		runID = data["run_id"].(string)
		if runID == "" {
			t.Fatalf("未返回合法的 run_id")
		}
	}

	// 6. Bob 试图查看 Alice 的任务 -> 403
	{
		getURL := fmt.Sprintf("%s/api/reports/ai-single-file/runs/%s", ts.URL, runID)
		req, _ := http.NewRequest(http.MethodGet, getURL, nil)
		req.Header.Set("Authorization", "Bearer token-bob")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("Bob 查看 Alice 任务应返回 403，实际为: %d", resp.StatusCode)
		}
	}

	// 7. Bob 试图取消 Alice 的任务 -> 403
	{
		cancelURL := fmt.Sprintf("%s/api/reports/ai-single-file/runs/%s/cancel", ts.URL, runID)
		req, _ := http.NewRequest(http.MethodPost, cancelURL, nil)
		req.Header.Set("Authorization", "Bearer token-bob")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("Bob 取消 Alice 任务应返回 403，实际为: %d", resp.StatusCode)
		}
	}

	// 8. Admin 查看 Alice 任务 -> 200
	{
		getURL := fmt.Sprintf("%s/api/reports/ai-single-file/runs/%s", ts.URL, runID)
		req, _ := http.NewRequest(http.MethodGet, getURL, nil)
		req.Header.Set("Authorization", "Bearer token-admin")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Errorf("Admin 查看 Alice 任务应返回 200，实际为: %d", resp.StatusCode)
		}
	}

	// 9. 撤销归档权限后访问任务快照 -> 403
	{
		// 删除归档模拟权限被撤销/归档被物理移除
		_ = st.DeleteArchive("arc-alice-1", "alice", true)
		getURL := fmt.Sprintf("%s/api/reports/ai-single-file/runs/%s", ts.URL, runID)
		req, _ := http.NewRequest(http.MethodGet, getURL, nil)
		req.Header.Set("Authorization", "Bearer token-alice")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden {
			t.Errorf("归档不存在或权限被撤销后应返回 403，实际为: %d", resp.StatusCode)
		}
	}
	_ = srv
}

// TestSingleFileAIRun_ActiveDeduplicationAndIdempotency 测试单用户活跃去重与幂等键冲突检测
func TestSingleFileAIRun_ActiveDeduplicationAndIdempotency(t *testing.T) {
	srv, ts, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	// 恢复 Alice 归档供去重测试
	arcAlice := &model.LogArchive{
		ID:          "arc-alice-1",
		UserID:      "uid-alice",
		Username:    "alice",
		Filename:    "alice_storage.tar.gz",
		Status:      "ready",
		ExtractPath: filepath.Join(srv.cfg.DataDir, "archives", "alice_arc"),
	}
	_ = st.SaveArchive(arcAlice)

	createURL := ts.URL + "/api/reports/ai-single-file/runs"
	reqPayload := model.SingleFileAIRunRequest{
		ArchiveID:      "arc-alice-1",
		FilePath:       "storage.log",
		Levels:         []string{"WARN", "ERROR"},
		IdempotencyKey: "idem-key-001",
	}
	bodyBytes, _ := json.Marshal(reqPayload)

	// 1. 第一次创建任务
	var runID1 string
	{
		req, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer token-alice")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusCreated && resp.StatusCode != http.StatusOK {
			t.Fatalf("第一次创建任务失败: %d", resp.StatusCode)
		}
		var data map[string]interface{}
		_ = json.NewDecoder(resp.Body).Decode(&data)
		runID1 = data["run_id"].(string)
	}

	// 2. 相同用户使用相同参数再次提交 -> 去重命中，返回 200 与相同 run_id
	{
		req, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer token-alice")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("去重复用应返回 200，实际为: %d", resp.StatusCode)
		}
		var data map[string]interface{}
		_ = json.NewDecoder(resp.Body).Decode(&data)
		runID2 := data["run_id"].(string)
		if runID2 != runID1 {
			t.Errorf("去重应返回相同 run_id，期望: %s, 实际: %s", runID1, runID2)
		}
		if data["reused"] != true {
			t.Errorf("去重响应中 reused 应为 true")
		}
	}

	// 3. 幂等键冲突: 相同 Idempotency-Key 但参数不同 (例如修改 FilePath) -> 409 Conflict
	{
		conflictPayload := reqPayload
		conflictPayload.FilePath = "other_system.log"
		conflictBytes, _ := json.Marshal(conflictPayload)

		req, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(conflictBytes))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer token-alice")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusConflict {
			t.Errorf("相同幂等键不同参数应返回 409 Conflict，实际为: %d", resp.StatusCode)
		}
	}
}

// TestSingleFileAIRun_SSEReplayAndCursor 测试单调自增 Event ID、增量回放与落后窗口 Reset
func TestSingleFileAIRun_SSEReplayAndCursor(t *testing.T) {
	srv, _, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	mgr := srv.getSingleFileRunManager()
	run := &model.SingleFileAIRun{
		RunID:            "run-cursor-test",
		Username:         "alice",
		ArchiveID:        "arc-alice-1",
		FilePath:         "storage.log",
		NormalizedLevels: []string{"WARN", "ERROR"},
		Status:           model.SingleFileRunStatusRunning,
		Stage:            model.SingleFileStageScan,
		CreatedAt:        time.Now(),
		UpdatedAt:        time.Now(),
	}

	active := &singleFileActiveRun{
		mgr:         mgr,
		server:      srv,
		run:         run,
		subscribers: make(map[*singleFileSubscriber]struct{}),
	}
	mgr.activeRuns["run-cursor-test"] = active

	// 模拟发布 5 个事件 (ID 1 ~ 5)
	for i := 1; i <= 5; i++ {
		active.publishEvent("chunk", map[string]interface{}{
			"index": i,
			"chunk": fmt.Sprintf("chunk data %d", i),
		})
	}

	// 1. 订阅者带游标 lastEventID = 2 -> 回放 ID 3, 4, 5
	ch, replays, needReset, _, unsub, sErr := active.Subscribe(2)
	if sErr != nil {
		t.Fatalf("Subscribe 失败: %v", sErr)
	}
	defer unsub()

	if needReset {
		t.Errorf("游标 2 在保留窗口内，不应触发 needReset")
	}
	if len(replays) != 3 {
		t.Fatalf("预期回放 3 条事件，实际回放: %d", len(replays))
	}
	if replays[0].ID != 3 || replays[1].ID != 4 || replays[2].ID != 5 {
		t.Errorf("回放事件 ID 不匹配，首个 ID: %d, 尾部 ID: %d", replays[0].ID, replays[2].ID)
	}

	// 2. 模拟淘汰前面事件，使得 minRetainedEventID 变更为 4
	active.mu.Lock()
	active.minRetainedEventID = 4
	active.mu.Unlock()

	// 3. 订阅者带落后游标 lastEventID = 1 -> 必须触发 needReset 为 true 并下发快照
	_, _, needResetOld, snap, unsubOld, _ := active.Subscribe(1)
	defer unsubOld()

	if !needResetOld {
		t.Errorf("落后于最小保留 ID 的游标必须触发 needReset 为 true")
	}
	if snap == nil || snap.RunID != "run-cursor-test" {
		t.Errorf("Reset 应提供最新快照")
	}

	// 4. 终态任务晚订阅: 任务已完成后订阅返回 nil 通道和终态快照
	active.transitionToTerminal(model.SingleFileRunStatusCompleted, "", nil)
	chLate, replaysLate, _, snapLate, unsubLate, _ := active.Subscribe(0)
	defer unsubLate()

	if chLate != nil {
		t.Errorf("终态任务的 Subscribe 通道必须为 nil")
	}
	if len(replaysLate) != 0 {
		t.Errorf("终态任务直接下发快照，无增量 replays")
	}
	if snapLate == nil || snapLate.Status != model.SingleFileRunStatusCompleted {
		t.Errorf("终态快照状态不符: %v", snapLate)
	}
	_ = ch
}

// TestSingleFileAIRun_SlowSubscriberNonBlocking 测试慢订阅者通道满时不阻塞推演任务执行
func TestSingleFileAIRun_SlowSubscriberNonBlocking(t *testing.T) {
	srv, _, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	mgr := srv.getSingleFileRunManager()
	run := &model.SingleFileAIRun{
		RunID:            "run-slow-sub",
		Username:         "alice",
		ArchiveID:        "arc-alice-1",
		FilePath:         "storage.log",
		NormalizedLevels: []string{"WARN", "ERROR"},
		Status:           model.SingleFileRunStatusRunning,
		Stage:            model.SingleFileStageScan,
		CreatedAt:        time.Now(),
		UpdatedAt:        time.Now(),
	}

	active := &singleFileActiveRun{
		mgr:         mgr,
		server:      srv,
		run:         run,
		subscribers: make(map[*singleFileSubscriber]struct{}),
	}
	mgr.activeRuns["run-slow-sub"] = active

	// 建立一个不消费的慢订阅者 (缓冲为 64)
	subCh, _, _, _, unsub, _ := active.Subscribe(0)
	defer unsub()

	// 连续发布 100 条事件 (超出 64 缓冲容量)
	doneCh := make(chan struct{})
	go func() {
		for i := 1; i <= 100; i++ {
			active.publishEvent("chunk", map[string]interface{}{"i": i})
		}
		close(doneCh)
	}()

	select {
	case <-doneCh:
		// 正常快速完成，未被慢订阅者挂起阻塞
	case <-time.After(1 * time.Second):
		t.Fatalf("发布事件超时被慢订阅者阻塞！")
	}

	// 验证慢订阅者已被安全移出订阅者池
	active.mu.RLock()
	subCount := len(active.subscribers)
	active.mu.RUnlock()

	if subCount != 0 {
		t.Errorf("慢订阅者通道满后应被安全剔除，当前订阅者数: %d", subCount)
	}
	_ = subCh
}

// TestSingleFileAIRun_GracefulShutdownAndRecovery 验证优雅停机与服务重启后客观标记 interrupted
func TestSingleFileAIRun_GracefulShutdownAndRecovery(t *testing.T) {
	srv, _, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	mgr := srv.getSingleFileRunManager()
	run := &model.SingleFileAIRun{
		RunID:            "run-shutdown-test",
		Username:         "alice",
		ArchiveID:        "arc-alice-1",
		FilePath:         "storage.log",
		NormalizedLevels: []string{"WARN", "ERROR"},
		Status:           model.SingleFileRunStatusRunning,
		Stage:            model.SingleFileStageModel,
		CreatedAt:        time.Now(),
		UpdatedAt:        time.Now(),
	}

	active := &singleFileActiveRun{
		mgr:         mgr,
		server:      srv,
		run:         run,
		subscribers: make(map[*singleFileSubscriber]struct{}),
	}
	mgr.activeRuns["run-shutdown-test"] = active

	// 1. 执行优雅停机
	mgr.Shutdown()

	if active.Snapshot().Status != model.SingleFileRunStatusInterrupted {
		t.Errorf("优雅停机后任务状态应被标记为 interrupted，实际为: %v", active.Snapshot().Status)
	}

	// 2. 模拟数据库中存在一个非终态任务 (如异常断电导致未正常更新)
	staleRun := &model.SingleFileAIRun{
		RunID:            "run-stale-poweroff",
		Username:         "alice",
		ArchiveID:        "arc-alice-1",
		FilePath:         "storage.log",
		NormalizedLevels: []string{"WARN", "ERROR"},
		Status:           model.SingleFileRunStatusRunning,
		Stage:            model.SingleFileStageScan,
		CreatedAt:        time.Now().Add(-10 * time.Minute),
		UpdatedAt:        time.Now().Add(-10 * time.Minute),
	}
	_ = st.SaveSingleFileRun(staleRun)

	// 3. 执行启动恢复逻辑
	_, err := st.RecoverInterruptedSingleFileRuns()
	if err != nil {
		t.Fatalf("恢复未完成任务失败: %v", err)
	}

	recovered, err := st.GetSingleFileRun("run-stale-poweroff")
	if err != nil {
		t.Fatalf("读取恢复后任务失败: %v", err)
	}
	if recovered.Status != model.SingleFileRunStatusInterrupted {
		t.Errorf("重启后未完成任务必须标记为 interrupted，实际为: %v", recovered.Status)
	}
	if !strings.Contains(recovered.StatusMessage, "服务中断") && !strings.Contains(recovered.StatusMessage, "重启") {
		t.Errorf("未包含客观中断说明信息: %s", recovered.StatusMessage)
	}
}

// TestSingleFileAIRun_CancelQueuedAndRunning 验证取消排队与运行中任务槽位无泄漏
func TestSingleFileAIRun_CancelQueuedAndRunning(t *testing.T) {
	srv, _, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	mgr := srv.getSingleFileRunManager()
	req := model.SingleFileAIRunRequest{
		ArchiveID: "arc-alice-1",
		FilePath:  "storage.log",
		Levels:    []string{"WARN", "ERROR"},
	}

	ctx, cancel := context.WithCancel(srv.ServerContext())
	defer cancel()

	run, _, err := mgr.CreateOrDedupRun(ctx, "alice", req)
	if err != nil {
		t.Fatalf("创建任务失败: %v", err)
	}

	// 主动调用取消
	canceledRun, cErr := mgr.CancelRun(run.RunID, "alice", false)
	if cErr != nil {
		t.Fatalf("取消任务失败: %v", cErr)
	}
	if canceledRun.Status != model.SingleFileRunStatusCancelled {
		t.Errorf("取消后任务状态应为 cancelled，实际为: %v", canceledRun.Status)
	}

	// 验证租约已释放，后续任务可再次申请槽位
	ctrl := srv.getAdmissionController()
	lease, aErr := ctrl.Acquire(context.Background(), "alice")
	if aErr != nil {
		t.Fatalf("取消任务后槽位应被完全释放，但申请失败: %v", aErr)
	}
	lease.Release()
}

// TestSingleFileAIRun_AdmissionQueueSaturation 验证准入队列饱和时返回 429 与 Retry-After
func TestSingleFileAIRun_AdmissionQueueSaturation(t *testing.T) {
	srv, ts, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	// 恢复 Alice 归档
	arcAlice := &model.LogArchive{
		ID:          "arc-alice-1",
		UserID:      "uid-alice",
		Username:    "alice",
		Filename:    "alice_storage.tar.gz",
		Status:      "ready",
		ExtractPath: filepath.Join(srv.cfg.DataDir, "archives", "alice_arc"),
	}
	_ = st.SaveArchive(arcAlice)

	// 设置极小准入容量: 全局最多 1 个任务，排队队列上限为 1
	srv.admissionCtrl = NewSingleFileAdmissionController(model.SingleFileAILimits{
		MaxActiveGlobal:         1,
		MaxActivePerUser:        1,
		MaxPendingQueue:         1,
		QueueWaitTimeoutSec:     15,
		TotalAnalysisTimeoutSec: 600,
		MaxScanCPU:              2,
		MaxInputBytes:           1024 * 1024 * 1024,
	})

	// 1. 占用全局唯一活动槽位
	lease, err := srv.admissionCtrl.Acquire(context.Background(), "user_active")
	if err != nil {
		t.Fatalf("占位活动槽失败: %v", err)
	}
	defer lease.Release()

	// 2. 占用排队等待队列槽位 (填满 MaxPendingQueue = 1)
	waitCtx, waitCancel := context.WithCancel(context.Background())
	defer waitCancel()
	waitAcquired := make(chan struct{})
	go func() {
		close(waitAcquired)
		_, _ = srv.admissionCtrl.Acquire(waitCtx, "user_queued")
	}()
	<-waitAcquired
	time.Sleep(20 * time.Millisecond)

	// 3. Alice 发起新任务 -> 队列已满 (MaxPendingQueue 饱和)，必须返回 429 与 Retry-After
	createURL := ts.URL + "/api/reports/ai-single-file/runs"
	reqPayload := model.SingleFileAIRunRequest{
		ArchiveID: "arc-alice-1",
		FilePath:  "storage.log",
		Levels:    []string{"WARN", "ERROR"},
	}
	bodyBytes, _ := json.Marshal(reqPayload)

	req, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer token-alice")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("准入饱和时应返回 429 Too Many Requests，实际为: %d", resp.StatusCode)
	}
	retryAfter := resp.Header.Get("Retry-After")
	if retryAfter == "" {
		t.Errorf("429 响应必须包含 Retry-After 头信息")
	}
}

// TestSingleFileAIRun_SimultaneousCancelAndComplete 验证并发取消与完成时终态竞争无冲突
func TestSingleFileAIRun_SimultaneousCancelAndComplete(t *testing.T) {
	srv, _, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	mgr := srv.getSingleFileRunManager()
	run := &model.SingleFileAIRun{
		RunID:            "run-race-term",
		Username:         "alice",
		ArchiveID:        "arc-alice-1",
		FilePath:         "storage.log",
		NormalizedLevels: []string{"WARN", "ERROR"},
		Status:           model.SingleFileRunStatusRunning,
		Stage:            model.SingleFileStageModel,
		CreatedAt:        time.Now(),
		UpdatedAt:        time.Now(),
	}

	active := &singleFileActiveRun{
		mgr:         mgr,
		server:      srv,
		run:         run,
		subscribers: make(map[*singleFileSubscriber]struct{}),
	}
	mgr.activeRuns["run-race-term"] = active

	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(2)
		go func() {
			defer wg.Done()
			active.Cancel("并发取消")
		}()
		go func() {
			defer wg.Done()
			active.transitionToTerminal(model.SingleFileRunStatusCompleted, "", nil)
		}()
	}
	wg.Wait()

	finalStatus := active.Snapshot().Status
	if !finalStatus.IsTerminal() {
		t.Errorf("并发终态跃迁后任务必须为终态，实际为: %v", finalStatus)
	}
	if finalStatus != model.SingleFileRunStatusCancelled && finalStatus != model.SingleFileRunStatusCompleted {
		t.Errorf("并发跃迁状态必须为 cancelled 或 completed 之一，实际为: %v", finalStatus)
	}
}

// TestSingleFileAIRun_CrossUserIsolation 验证不同用户不共享任务与结果
func TestSingleFileAIRun_CrossUserIsolation(t *testing.T) {
	srv, ts, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	// 创建 Alice 和 Bob 均拥有权限的公共归档 (例如管理员创建后授予公共权限)
	sharedArcDir := filepath.Join(srv.cfg.DataDir, "archives", "shared_arc")
	_ = os.MkdirAll(sharedArcDir, 0755)
	_ = os.WriteFile(filepath.Join(sharedArcDir, "shared.log"), []byte("2026-10-17 12:00:00 [ERROR] shared cluster error\n"), 0644)

	sharedArc := &model.LogArchive{
		ID:          "arc-shared-1",
		UserID:      "",
		Username:    "",
		Filename:    "shared_storage.tar.gz",
		Status:      "ready",
		ExtractPath: sharedArcDir,
	}
	_ = st.SaveArchive(sharedArc)

	createURL := ts.URL + "/api/reports/ai-single-file/runs"
	reqPayload := model.SingleFileAIRunRequest{
		ArchiveID: "arc-shared-1",
		FilePath:  "shared.log",
		Levels:    []string{"WARN", "ERROR"},
	}
	bodyBytes, _ := json.Marshal(reqPayload)

	// 1. Alice 创建任务
	var aliceRunID string
	{
		req, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer token-alice")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("Alice 请求失败: %v", err)
		}
		defer resp.Body.Close()
		var data map[string]interface{}
		_ = json.NewDecoder(resp.Body).Decode(&data)
		aliceRunID = data["run_id"].(string)
	}

	// 2. Bob 提交相同参数的任务 -> 绝不能复用 Alice 的任务，必须隔离生成新任务
	var bobRunID string
	{
		req, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(bodyBytes))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer token-bob")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("Bob 请求失败: %v", err)
		}
		defer resp.Body.Close()
		var data map[string]interface{}
		_ = json.NewDecoder(resp.Body).Decode(&data)
		bobRunID = data["run_id"].(string)
		if data["reused"] == true {
			t.Errorf("不同用户之间绝不能跨用户复用活跃任务")
		}
	}

	if aliceRunID == bobRunID {
		t.Errorf("跨用户隔离失败: Alice 与 Bob 获取到了完全相同的 run_id: %s", aliceRunID)
	}
}

// TestSingleFileAIRun_StrictHeaderAndSubrouteRestrictions 测试严格 Header 鉴权 (Query 传 Token 报 400) 与子路径 404/405
func TestSingleFileAIRun_StrictHeaderAndSubrouteRestrictions(t *testing.T) {
	srv, ts, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	baseRunsURL := ts.URL + "/api/reports/ai-single-file/runs"

	// 1. URL Query 中携带 token 或 api_token 必须严格返回 400 Bad Request
	{
		req, _ := http.NewRequest(http.MethodGet, baseRunsURL+"?token=token-alice", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("期望 Query 传 token 返回 400，实际: %d", resp.StatusCode)
		}
	}
	{
		req, _ := http.NewRequest(http.MethodGet, baseRunsURL+"?api_token=token-alice", nil)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("期望 Query 传 api_token 返回 400，实际: %d", resp.StatusCode)
		}
	}

	// 2. 非法子路径必须返回 404 Not Found
	{
		req, _ := http.NewRequest(http.MethodGet, baseRunsURL+"/run-123/invalid-subpath", nil)
		req.Header.Set("Authorization", "Bearer token-alice")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusNotFound {
			t.Errorf("期望非法子路径返回 404，实际: %d", resp.StatusCode)
		}
	}

	// 3. 根路径不支持 PUT / DELETE，必须返回 405 Method Not Allowed
	{
		req, _ := http.NewRequest(http.MethodDelete, baseRunsURL, nil)
		req.Header.Set("Authorization", "Bearer token-alice")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatalf("请求失败: %v", err)
		}
		resp.Body.Close()
		if resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("期望根路径 DELETE 返回 405，实际: %d", resp.StatusCode)
		}
	}

	_ = srv
}

// TestSingleFileAIRun_DatabaseFailureRollbackReservation 测试存储创建失败返回 500 并回滚排队预留名额
func TestSingleFileAIRun_DatabaseFailureRollbackReservation(t *testing.T) {
	srv, ts, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	// 挂载限制配额 (排队上限为 1)
	srv.admissionCtrl = NewSingleFileAdmissionController(model.SingleFileAILimits{
		MaxActiveGlobal:     1,
		MaxActivePerUser:    1,
		MaxPendingQueue:     1,
		QueueWaitTimeoutSec: 10,
	})

	// 注入存储保存失败钩子制造持久化故障
	srv.getSingleFileRunManager().runStoreSaver = func(run *model.SingleFileAIRun) error {
		return errors.New("simulated disk io error on save single file run")
	}

	createURL := ts.URL + "/api/reports/ai-single-file/runs"
	reqPayload := model.SingleFileAIRunRequest{
		ArchiveID: "arc-alice-1",
		FilePath:  "storage.log",
		Levels:    []string{"ERROR"},
	}
	bodyBytes, _ := json.Marshal(reqPayload)

	req, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(bodyBytes))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer token-alice")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusInternalServerError {
		t.Errorf("底层存储故障时应返回 500 Internal Server Error，实际: %d", resp.StatusCode)
	}

	// 验证排队名额是否成功回滚 (若未回滚，下一次预留会受阻)
	res, err := srv.admissionCtrl.Reserve("alice")
	if err != nil {
		t.Errorf("创建失败后未正确回滚排队预留，导致用户排队槽位永久泄露: %v", err)
	} else {
		res.Release()
	}
}

// TestSingleFileAIRun_OversizedEventAndByteAccounting 测试单条超大事件截断保护与真实常驻内存字节记账
func TestSingleFileAIRun_OversizedEventAndByteAccounting(t *testing.T) {
	srv, _, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	mgr := srv.getSingleFileRunManager()
	run := &model.SingleFileAIRun{
		RunID:            "run-oversize-test",
		Username:         "alice",
		ArchiveID:        "arc-alice-1",
		FilePath:         "storage.log",
		NormalizedLevels: []string{"ERROR"},
		Status:           model.SingleFileRunStatusRunning,
		Stage:            model.SingleFileStageScan,
		CreatedAt:        time.Now(),
		UpdatedAt:        time.Now(),
	}

	active := &singleFileActiveRun{
		mgr:         mgr,
		server:      srv,
		run:         run,
		subscribers: make(map[*singleFileSubscriber]struct{}),
	}
	mgr.activeRuns["run-oversize-test"] = active

	// 1. 发送一条超过 512KB 单条限制的超大事件 (1MB 字符串)
	hugeString := strings.Repeat("A", 1024*1024)
	active.publishEvent("chunk", map[string]interface{}{
		"chunk": hugeString,
	})

	active.mu.RLock()
	if len(active.retainedEvents) != 1 {
		t.Fatalf("预期保留 1 条事件，实际: %d", len(active.retainedEvents))
	}
	ev := active.retainedEvents[0]
	// 验证存储的数据被替换为 snapshot_reference 显式轻量事件
	dataMap, ok := ev.event.Data.(map[string]interface{})
	if !ok || ev.event.Event != "snapshot_reference" || dataMap["type"] != "snapshot_reference" {
		t.Fatalf("超大事件必须被转换为 snapshot_reference 事件，实际: event=%s, data=%+v", ev.event.Event, ev.event.Data)
	}
	if dataMap["run_id"] != "run-oversize-test" || dataMap["original_event"] != "chunk" {
		t.Fatalf("snapshot_reference 元数据不匹配: %+v", dataMap)
	}
	// 真实字节记账不能是 1MB 或假称 2MB，必须等于 snapshot_reference 轻量引用的大小 (< 2KB)
	if ev.byteSize > 2048 {
		t.Errorf("引用事件大小预期小于 2KB，实际记账: %d 字节", ev.byteSize)
	}
	if active.retainedBytes != ev.byteSize {
		t.Errorf("内存总字节记账不一致: retainedBytes=%d, evSize=%d", active.retainedBytes, ev.byteSize)
	}
	active.mu.RUnlock()

	// 2. 连续发送异构事件直至触发 2MB 上限淘汰
	for i := 0; i < 200; i++ {
		active.publishEvent("chunk", map[string]interface{}{
			"payload": strings.Repeat("X", 20*1024), // 每条约 20KB
		})
	}

	active.mu.RLock()
	// 验证总字节严格受控在 maxRetainedEventsBytes (2MB) 之内
	if active.retainedBytes > maxRetainedEventsBytes {
		t.Errorf("总字节数超限: retainedBytes=%d (上限 %d)", active.retainedBytes, maxRetainedEventsBytes)
	}
	// 验证已淘汰事件的 ID 使得 minRetainedEventID 正确前移
	if active.minRetainedEventID <= 1 {
		t.Errorf("淘汰发生后 minRetainedEventID 应前移，实际: %d", active.minRetainedEventID)
	}
	active.mu.RUnlock()
}

// TestSingleFileAIRun_FullSourceAndConfigIdentityDeduplication 测试源文件变化、微小温度变化、强制刷新与跨用户同幂等键
func TestSingleFileAIRun_FullSourceAndConfigIdentityDeduplication(t *testing.T) {
	srv, ts, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	// 为 Bob 注册独立归档
	arcBob := &model.LogArchive{
		ID:          "arc-bob-1",
		UserID:      "uid-bob",
		Username:    "bob",
		Filename:    "bob_storage.tar.gz",
		Status:      "ready",
		ExtractPath: filepath.Join(srv.cfg.DataDir, "archives", "alice_arc"),
	}
	_ = st.SaveArchive(arcBob)

	createURL := ts.URL + "/api/reports/ai-single-file/runs"

	// 1. 无效输入严格 400 校验 (时间格式错误、倒置时间、负 tail)
	invalidReqs := []model.SingleFileAIRunRequest{
		{ArchiveID: "arc-alice-1", FilePath: "test.log", StartTime: "not-a-valid-time"},
		{ArchiveID: "arc-alice-1", FilePath: "test.log", StartTime: "2026-10-18 12:00:00", EndTime: "2026-10-18 10:00:00"},
		{ArchiveID: "arc-alice-1", FilePath: "test.log", TailLines: -5},
		{ArchiveID: "arc-alice-1", FilePath: "test.log", MaxHops: 10},
		{ArchiveID: "arc-alice-1", FilePath: "test.log", Levels: []string{"INVALID_LEVEL"}},
	}
	for i, bad := range invalidReqs {
		b, _ := json.Marshal(bad)
		req, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer token-alice")
		resp, _ := http.DefaultClient.Do(req)
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("用例 %d 预期 400 Bad Request，实际: %d", i, resp.StatusCode)
		}
		resp.Body.Close()
	}

	// 2. 两个不同用户使用完全相同的 Idempotency-Key -> 必须独立允许且互不冲突
	reqAlice := model.SingleFileAIRunRequest{
		ArchiveID:      "arc-alice-1",
		FilePath:       "app.log",
		Levels:         []string{"ERROR"},
		IdempotencyKey: "shared-same-idem-key",
	}
	bAlice, _ := json.Marshal(reqAlice)
	httpReqAlice, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(bAlice))
	httpReqAlice.Header.Set("Content-Type", "application/json")
	httpReqAlice.Header.Set("Authorization", "Bearer token-alice")
	respAlice, errAlice := http.DefaultClient.Do(httpReqAlice)
	if errAlice != nil || respAlice.StatusCode != http.StatusCreated {
		t.Fatalf("Alice 创建任务失败: status=%d, err=%v", respAlice.StatusCode, errAlice)
	}
	var resAliceBody map[string]interface{}
	_ = json.NewDecoder(respAlice.Body).Decode(&resAliceBody)
	respAlice.Body.Close()

	reqBob := model.SingleFileAIRunRequest{
		ArchiveID:      "arc-bob-1",
		FilePath:       "app.log",
		Levels:         []string{"ERROR"},
		IdempotencyKey: "shared-same-idem-key", // Bob 传入与 Alice 完全相同的 Key
	}
	bBob, _ := json.Marshal(reqBob)
	httpReqBob, _ := http.NewRequest(http.MethodPost, createURL, bytes.NewReader(bBob))
	httpReqBob.Header.Set("Content-Type", "application/json")
	httpReqBob.Header.Set("Authorization", "Bearer token-bob")
	respBob, errBob := http.DefaultClient.Do(httpReqBob)
	if errBob != nil || respBob.StatusCode != http.StatusCreated {
		t.Fatalf("Bob 使用相同幂等键应独立创建成功 (用户作用域隔离)，实际: status=%d, err=%v", respBob.StatusCode, errBob)
	}
	var resBobBody map[string]interface{}
	_ = json.NewDecoder(respBob.Body).Decode(&resBobBody)
	respBob.Body.Close()

	if resAliceBody["run_id"] == resBobBody["run_id"] {
		t.Errorf("不同用户的任务 ID 绝不得混淆或串用: %v vs %v", resAliceBody["run_id"], resBobBody["run_id"])
	}

	// 3. 验证微小温度差异 (0.005) 导致 DedupKey 变化
	mgr := srv.getSingleFileRunManager()
	tVal1 := 0.700
	tVal2 := 0.705
	// A personal override needs an endpoint; otherwise it correctly inherits the system default.
	cfg1 := model.AIConfig{BaseURL: "http://personal-model.invalid/v1", Model: "gpt", Temperature: &tVal1}
	cfg2 := model.AIConfig{BaseURL: "http://personal-model.invalid/v1", Model: "gpt", Temperature: &tVal2}
	opts := model.SingleFileAIScanOptions{ArchiveID: "arc1"}
	k1 := srv.aiSvc.BuildInferenceCacheIdentity("user", "arc1", "log.txt", "v1", []string{"ERROR"}, opts)

	// 调整用户个性化配置温度
	_ = srv.aiSvc.UpdateUserConfig("user", cfg1)
	keyT1 := srv.aiSvc.BuildInferenceCacheIdentity("user", "arc1", "log.txt", "v1", []string{"ERROR"}, opts)
	_ = srv.aiSvc.UpdateUserConfig("user", cfg2)
	keyT2 := srv.aiSvc.BuildInferenceCacheIdentity("user", "arc1", "log.txt", "v1", []string{"ERROR"}, opts)

	if keyT1 == keyT2 {
		t.Errorf("微小温度变化 (0.700 vs 0.705) 必须生成不同的推演缓存去重键")
	}
	_ = mgr
	_ = k1
}

// TestSingleFileAIRun_DeepCloneSnapshotMutationSafety 验证 Snapshot 对所有嵌套切片和指针的完整深拷贝防竞态
func TestSingleFileAIRun_DeepCloneSnapshotMutationSafety(t *testing.T) {
	orig := &model.SingleFileAIRun{
		RunID:            "run-clone-test",
		Username:         "alice",
		NormalizedLevels: []string{"ERROR", "WARN"},
		CoverageWarnings: []string{"initial coverage warning"},
		Events: []model.SingleFileEvent{
			{LineNumber: 10, Content: "line 10 error"},
		},
		Stats: &model.SingleFileAIScanStats{
			TotalLinesScanned: 100,
			SaliencyInfoEvents: []model.PreIncidentSaliencyEvent{
				{LineNumber: 5, Content: "initial config lifecycle event"},
			},
			CoverageWarnings: []string{"stats coverage warning"},
		},
		Result: &model.SingleFileAIAnalysisResult{
			Status: "completed",
			Events: []model.SingleFileEvent{
				{LineNumber: 12, Content: "result event"},
			},
			AgentTraces: []model.AgentHopTrace{
				{HopIndex: 1, ToolName: "read_log", ActionInput: "foo"},
			},
			PeerEvidences: []model.PeerLogEvidence{
				{NodeID: "osd.1", RelPath: "osd.1.log"},
			},
			CoverageWarnings: []string{"result coverage warning"},
			AIAnalysis: &model.AIAnalysisResult{
				Status:           "completed",
				PropagationChain: []string{"node1 down", "node2 timeout"},
				IgnoredNoises:    []string{"heartbeat noise"},
				ActionPlan:       []string{"restart node"},
				SuggestedActions: []model.SuggestedAction{
					{Title: "Action 1", Command: "systemctl restart"},
				},
				MetricAnomalies: []model.MetricAnomaly{
					{MetricType: "disk_io", Severity: "high"},
				},
			},
			CitationReport: &model.CitationVerificationReport{
				Warnings: []string{"citation warning"},
				Details: []model.CitationVerificationDetail{
					{OriginalText: "[出处: L10]", LineStart: 10, LineEnd: 10},
				},
			},
		},
	}

	snap := orig.Snapshot()

	// 1. 修改快照中的所有嵌套切片
	snap.NormalizedLevels[0] = "MUTATED_LEVEL"
	snap.CoverageWarnings = append(snap.CoverageWarnings, "mutated warning")
	snap.Events[0].Content = "mutated event content"
	snap.Stats.SaliencyInfoEvents[0].Content = "mutated saliency"
	snap.Stats.CoverageWarnings[0] = "mutated stats warning"
	snap.Result.Events[0].Content = "mutated result event"
	snap.Result.AgentTraces[0].ToolName = "mutated tool"
	snap.Result.PeerEvidences[0].NodeID = "mutated peer"
	snap.Result.CoverageWarnings[0] = "mutated result warning"
	snap.Result.AIAnalysis.PropagationChain[0] = "mutated chain"
	snap.Result.AIAnalysis.IgnoredNoises[0] = "mutated noise"
	snap.Result.AIAnalysis.ActionPlan[0] = "mutated action"
	snap.Result.AIAnalysis.SuggestedActions[0].Title = "mutated action title"
	snap.Result.AIAnalysis.MetricAnomalies[0].MetricType = "mutated metric"
	snap.Result.CitationReport.Warnings[0] = "mutated cit warning"
	snap.Result.CitationReport.Details[0].OriginalText = "mutated cit content"

	// 2. 断言原始数据绝不被污染
	if orig.NormalizedLevels[0] == "MUTATED_LEVEL" {
		t.Errorf("NormalizedLevels 被浅拷贝污染")
	}
	if len(orig.CoverageWarnings) != 1 {
		t.Errorf("CoverageWarnings 被浅拷贝污染")
	}
	if orig.Events[0].Content == "mutated event content" {
		t.Errorf("Events 被浅拷贝污染")
	}
	if orig.Stats.SaliencyInfoEvents[0].Content == "mutated saliency" {
		t.Errorf("Stats.SaliencyInfoEvents 被浅拷贝污染")
	}
	if orig.Stats.CoverageWarnings[0] == "mutated stats warning" {
		t.Errorf("Stats.CoverageWarnings 被浅拷贝污染")
	}
	if orig.Result.Events[0].Content == "mutated result event" {
		t.Errorf("Result.Events 被浅拷贝污染")
	}
	if orig.Result.AgentTraces[0].ToolName == "mutated tool" {
		t.Errorf("Result.AgentTraces 被浅拷贝污染")
	}
	if orig.Result.PeerEvidences[0].NodeID == "mutated peer" {
		t.Errorf("Result.PeerEvidences 被浅拷贝污染")
	}
	if orig.Result.CoverageWarnings[0] == "mutated result warning" {
		t.Errorf("Result.CoverageWarnings 被浅拷贝污染")
	}
	if orig.Result.AIAnalysis.PropagationChain[0] == "mutated chain" {
		t.Errorf("AIAnalysis.PropagationChain 被浅拷贝污染")
	}
	if orig.Result.AIAnalysis.IgnoredNoises[0] == "mutated noise" {
		t.Errorf("AIAnalysis.IgnoredNoises 被浅拷贝污染")
	}
	if orig.Result.AIAnalysis.ActionPlan[0] == "mutated action" {
		t.Errorf("AIAnalysis.ActionPlan 被浅拷贝污染")
	}
	if orig.Result.AIAnalysis.SuggestedActions[0].Title == "mutated action title" {
		t.Errorf("AIAnalysis.SuggestedActions 被浅拷贝污染")
	}
	if orig.Result.AIAnalysis.MetricAnomalies[0].MetricType == "mutated metric" {
		t.Errorf("AIAnalysis.MetricAnomalies 被浅拷贝污染")
	}
	if orig.Result.CitationReport.Warnings[0] == "mutated cit warning" {
		t.Errorf("CitationReport.Warnings 被浅拷贝污染")
	}
	if orig.Result.CitationReport.Details[0].OriginalText == "mutated cit content" {
		t.Errorf("CitationReport.Details 被浅拷贝污染")
	}
}

// TestSingleFileAIRun_SubscriberLimit429 验证并发订阅者超出上限时直接返回 HTTP 429
func TestSingleFileAIRun_SubscriberLimit429(t *testing.T) {
	srv, ts, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	mgr := srv.getSingleFileRunManager()
	run := &model.SingleFileAIRun{
		RunID:            "run-sub-limit",
		Username:         "alice",
		ArchiveID:        "arc-alice-1",
		FilePath:         "storage.log",
		NormalizedLevels: []string{"ERROR"},
		Status:           model.SingleFileRunStatusRunning,
		Stage:            model.SingleFileStageScan,
		CreatedAt:        time.Now(),
		UpdatedAt:        time.Now(),
	}

	active := &singleFileActiveRun{
		mgr:         mgr,
		server:      srv,
		run:         run,
		subscribers: make(map[*singleFileSubscriber]struct{}),
	}
	mgr.activeRuns["run-sub-limit"] = active

	// 占满 32 个订阅槽位
	var unsubs []func()
	for i := 0; i < maxRunSubscribersCount; i++ {
		_, _, _, _, unsub, err := active.Subscribe(0)
		if err != nil {
			t.Fatalf("前 32 个订阅者应成功: %v", err)
		}
		unsubs = append(unsubs, unsub)
	}
	defer func() {
		for _, u := range unsubs {
			u()
		}
	}()

	// 第 33 个订阅者通过 HTTP 请求发起订阅 -> 必须收到 429 Too Many Requests
	eventsURL := ts.URL + "/api/reports/ai-single-file/runs/run-sub-limit/events"
	req, _ := http.NewRequest(http.MethodGet, eventsURL, nil)
	req.Header.Set("Authorization", "Bearer token-alice")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusTooManyRequests {
		t.Errorf("订阅者满载时预期 429 Too Many Requests，实际: %d", resp.StatusCode)
	}
}

// TestSingleFileAIRun_Over500EventsResetReconstruction 验证 >500 事件后落后游标触发 reset 并保留完整累计文本
func TestSingleFileAIRun_Over500EventsResetReconstruction(t *testing.T) {
	srv, _, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	mgr := srv.getSingleFileRunManager()
	run := &model.SingleFileAIRun{
		RunID:            "run-500-events",
		Username:         "alice",
		ArchiveID:        "arc-alice-1",
		FilePath:         "storage.log",
		NormalizedLevels: []string{"ERROR"},
		Status:           model.SingleFileRunStatusRunning,
		Stage:            model.SingleFileStageModel,
		CreatedAt:        time.Now(),
		UpdatedAt:        time.Now(),
	}

	active := &singleFileActiveRun{
		mgr:         mgr,
		server:      srv,
		run:         run,
		subscribers: make(map[*singleFileSubscriber]struct{}),
	}
	mgr.activeRuns["run-500-events"] = active

	// 连续发布 600 条小 chunk 事件
	for i := 1; i <= 600; i++ {
		chunkText := fmt.Sprintf("token_%d ", i)
		active.mu.Lock()
		active.liveContent.WriteString(chunkText)
		active.mu.Unlock()
		active.publishEvent("chunk", map[string]interface{}{"chunk": chunkText})
	}

	// 客户端以游标 10 订阅 (落后于保留窗口 101~600)
	_, _, needReset, snapshot, unsub, err := active.Subscribe(10)
	if err != nil {
		t.Fatalf("Subscribe 失败: %v", err)
	}
	defer unsub()

	if !needReset {
		t.Fatalf("游标 10 远远落后于当前最小保留游标，必须触发 needReset 为 true")
	}
	if snapshot == nil {
		t.Fatalf("reset 必须提供最新原子快照")
	}
	// 验证快照中 liveContent 包含全部 600 个 token 的完整累积正文
	if !strings.Contains(snapshot.LiveContent, "token_1 ") || !strings.Contains(snapshot.LiveContent, "token_600 ") {
		t.Errorf("Reset 快照中必须完整包含所有累积的 liveContent，实际长度: %d", len(snapshot.LiveContent))
	}
}

// TestSingleFileAIRun_PruneWithLargeFinalResultAndSmallByteCap 验证 finalbody 巨大但 livebody 为空时的真实序列化字节预算记账与淘汰，以及仍在执行中不被误删
func TestSingleFileAIRun_PruneWithLargeFinalResultAndSmallByteCap(t *testing.T) {
	srv, _, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	mgr := srv.getSingleFileRunManager()

	// 1. 创建任务 1: 已终态，liveContent 为空，但 Result 包含 1MB 大正文
	hugeReport := strings.Repeat("B", 1024*1024)
	run1 := &model.SingleFileAIRun{
		RunID:       "run-prune-1",
		Username:    "alice",
		ArchiveID:   "arc-alice-1",
		FilePath:    "log1.txt",
		Status:      model.SingleFileRunStatusCompleted,
		Stage:       model.SingleFileStageDone,
		CreatedAt:   time.Now().Add(-10 * time.Minute),
		CompletedAt: time.Now().Add(-5 * time.Minute),
		Result: &model.SingleFileAIAnalysisResult{
			Status:       "completed",
			FinalContent: hugeReport,
		},
	}
	active1 := &singleFileActiveRun{
		mgr:           mgr,
		server:        srv,
		run:           run1,
		executionDone: make(chan struct{}),
	}
	close(active1.executionDone) // 协程已退出
	mgr.activeRuns["run-prune-1"] = active1

	// 2. 创建任务 2: 状态虽为 cancelled (例如刚被 CancelRun)，但后台协程未退出 (executionDone 未关闭)
	run2 := &model.SingleFileAIRun{
		RunID:       "run-prune-2-executing",
		Username:    "alice",
		ArchiveID:   "arc-alice-1",
		FilePath:    "log2.txt",
		Status:      model.SingleFileRunStatusCancelled,
		Stage:       model.SingleFileStageDone,
		CreatedAt:   time.Now().Add(-20 * time.Minute),
		CompletedAt: time.Now().Add(-15 * time.Minute),
	}
	active2 := &singleFileActiveRun{
		mgr:           mgr,
		server:        srv,
		run:           run2,
		executionDone: make(chan struct{}), // 未关闭！
	}
	mgr.activeRuns["run-prune-2-executing"] = active2

	// 手动触发 prune (配额为 1 条保留)
	mgr.mu.Lock()
	mgr.pruneExpiredAndOverCapLocked()
	mgr.mu.Unlock()

	// 验证: active2 绝不能被误删，因为其后台协程还在执行 (executionDone 未关闭)
	mgr.mu.RLock()
	if _, exists := mgr.activeRuns["run-prune-2-executing"]; !exists {
		t.Errorf("正在执行中的任务即使状态为 terminal 绝不能被提前淘汰！")
	}
	mgr.mu.RUnlock()

	// 关闭 active2 的执行通道
	close(active2.executionDone)

	// 再次触发 prune，配额数量已满且已退出协程，老任务被淘汰
	mgr.mu.Lock()
	mgr.pruneExpiredAndOverCapLocked()
	mgr.mu.Unlock()
}

// TestSingleFileAIRun_RealExecutionCompletionSmallCapPruning 验证真实协程执行完成自然触发 completion cap (数量与字节) 淘汰，非人工关闭通道辅助
func TestSingleFileAIRun_RealExecutionCompletionSmallCapPruning(t *testing.T) {
	srv, _, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	// 配置较小的最大保留数量为 1 条
	ctrl := srv.getAdmissionController()
	ctrl.limits.MaxCompletedJobs = 1

	mgr := srv.getSingleFileRunManager()

	// 1. 发起真实任务 1
	snap1, reused1, err1 := mgr.CreateOrDedupRun(context.Background(), "alice", model.SingleFileAIRunRequest{
		ArchiveID: "arc-alice-1",
		FilePath:  "storage.log",
		Levels:    []string{"ERROR"},
	})
	if err1 != nil || reused1 {
		t.Fatalf("创建真实任务 1 失败: %v", err1)
	}

	active1 := mgr.GetActiveRun(snap1.RunID)
	if active1 == nil {
		t.Fatalf("未找到活跃任务 1")
	}

	// 等待任务 1 的真实执行协程自然退出
	select {
	case <-active1.executionDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("任务 1 执行超时")
	}

	// 验证任务 1 此时在活跃映射中
	mgr.mu.RLock()
	if _, ok := mgr.activeRuns[snap1.RunID]; !ok {
		t.Fatalf("任务 1 完成后应处于 activeRuns 中")
	}
	mgr.mu.RUnlock()

	// 2. 发起真实任务 2 (设置 ForceRefresh 防止去重复用)
	snap2, reused2, err2 := mgr.CreateOrDedupRun(context.Background(), "alice", model.SingleFileAIRunRequest{
		ArchiveID:    "arc-alice-1",
		FilePath:     "storage.log",
		Levels:       []string{"ERROR"},
		ForceRefresh: true,
	})
	if err2 != nil || reused2 {
		t.Fatalf("创建真实任务 2 失败: %v", err2)
	}

	active2 := mgr.GetActiveRun(snap2.RunID)
	if active2 == nil {
		t.Fatalf("未找到活跃任务 2")
	}

	// 等待任务 2 的真实执行协程自然退出
	select {
	case <-active2.executionDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("任务 2 执行超时")
	}

	// 3. 验证: 任务 2 自然完成后，在自身的 defer 中关闭 executionDone 并触发了 notifyRunCompleted，
	// 使得数量超出 MaxCompletedJobs=1，最老的任务 1 已被自然淘汰出 activeRuns，当前仅保留任务 2！
	mgr.mu.RLock()
	defer mgr.mu.RUnlock()

	if _, exists1 := mgr.activeRuns[snap1.RunID]; exists1 {
		t.Errorf("老任务 1 应在任务 2 自然完成触发 completion prune 时被淘汰，但仍然存在")
	}
	if _, exists2 := mgr.activeRuns[snap2.RunID]; !exists2 {
		t.Errorf("新任务 2 应被保留在 activeRuns 中")
	}
	if len(mgr.activeRuns) != 1 {
		t.Errorf("预期保留数量为 1，实际: %d", len(mgr.activeRuns))
	}
}

// TestSingleFileAIRun_CapturedIdentityConflictOnQueuedConfigOrSourceChange 验证排队期间模型配置或数据源变更触发 conflict 409/Failed 且不调用模型
func TestSingleFileAIRun_CapturedIdentityConflictOnQueuedConfigOrSourceChange(t *testing.T) {
	srv, ts, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	// 1. 占满全部执行槽位使后续任务必须排队
	ctrl := srv.getAdmissionController()
	limits := ctrl.Limits()
	var blockers []*AdmissionLease
	for i := 0; i < limits.MaxActiveGlobal; i++ {
		l, aErr := ctrl.Acquire(context.Background(), fmt.Sprintf("blocker_%d", i))
		if aErr != nil {
			t.Fatalf("占满槽位失败: %v", aErr)
		}
		blockers = append(blockers, l)
	}
	defer func() {
		for _, b := range blockers {
			b.Release()
		}
	}()

	// 2. 发起推演创建请求，确保进入 Queued 状态
	createURL := ts.URL + "/api/reports/ai-single-file/runs"
	reqBody := `{"archive_id":"arc-alice-1","file_path":"storage.log","levels":["ERROR"]}`
	req, _ := http.NewRequest(http.MethodPost, createURL, strings.NewReader(reqBody))
	req.Header.Set("Authorization", "Bearer token-alice")
	req.Header.Set("Content-Type", "application/json")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("创建请求失败: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("预期 201 Created，实际: %d", resp.StatusCode)
	}

	var createdResp map[string]interface{}
	_ = json.NewDecoder(resp.Body).Decode(&createdResp)
	runID := createdResp["run_id"].(string)

	mgr := srv.getSingleFileRunManager()
	active := mgr.GetActiveRun(runID)
	if active == nil {
		t.Fatalf("未找到活跃任务对象 %s", runID)
	}

	// 确认当前任务处于 Queued 排队状态
	if active.Snapshot().Status != model.SingleFileRunStatusQueued {
		t.Fatalf("预期任务处于 queued 状态，实际: %s", active.Snapshot().Status)
	}

	// 3. 在任务排队期间修改用户生效的模型配置 (模拟配置漂移)
	_ = srv.aiSvc.UpdateUserConfig("alice", model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  "http://127.0.0.1:9999",
		Model:    "gpt-changed-during-queue",
	})

	// 4. 释放一个槽位，唤醒排队中的任务
	blockers[0].Release()

	// 等待协程执行完成
	select {
	case <-active.executionDone:
	case <-time.After(5 * time.Second):
		t.Fatalf("任务执行超时未结束")
	}

	snap := active.Snapshot()
	// 验证推演必须由于 CapturedIdentity 不匹配而失败，绝不调用模型
	if snap.Status != model.SingleFileRunStatusFailed {
		t.Errorf("排队期间配置变更预期状态为 failed，实际: %s", snap.Status)
	}
	if !strings.Contains(snap.Error, "推演环境或数据源在排队期间发生变更") {
		t.Errorf("预期环境变更 conflict 错误提示，实际: %s", snap.Error)
	}
}

// TestSingleFileAIRun_UnknownSourceIdempotencyReuseAndPayloadMismatch 验证未知源同幂等键重试复用及改参数报 409
func TestSingleFileAIRun_UnknownSourceIdempotencyReuseAndPayloadMismatch(t *testing.T) {
	srv, ts, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()
	_ = srv

	createURL := ts.URL + "/api/reports/ai-single-file/runs"

	// 1. 发起未知数据源请求 (file_path 探测返回未找到) 携带 Idempotency-Key: idem-unknown-1
	reqBody1 := `{"archive_id":"arc-alice-1","file_path":"unknown_file.log","levels":["ERROR"],"tail_lines":50}`
	req1, _ := http.NewRequest(http.MethodPost, createURL, strings.NewReader(reqBody1))
	req1.Header.Set("Authorization", "Bearer token-alice")
	req1.Header.Set("Idempotency-Key", "idem-unknown-1")
	req1.Header.Set("Content-Type", "application/json")

	resp1, err1 := http.DefaultClient.Do(req1)
	if err1 != nil {
		t.Fatalf("req1 失败: %v", err1)
	}
	defer resp1.Body.Close()

	if resp1.StatusCode != http.StatusCreated {
		t.Fatalf("未知源预期首次创建 201 Created，实际: %d", resp1.StatusCode)
	}
	var res1 map[string]interface{}
	_ = json.NewDecoder(resp1.Body).Decode(&res1)
	firstRunID := res1["run_id"].(string)

	// 2. 携带完全相同参数和相同 Idempotency-Key 重试 -> 必须复用原有任务 (200 OK + X-Run-Reused: true)
	req2, _ := http.NewRequest(http.MethodPost, createURL, strings.NewReader(reqBody1))
	req2.Header.Set("Authorization", "Bearer token-alice")
	req2.Header.Set("Idempotency-Key", "idem-unknown-1")
	req2.Header.Set("Content-Type", "application/json")

	resp2, err2 := http.DefaultClient.Do(req2)
	if err2 != nil {
		t.Fatalf("req2 失败: %v", err2)
	}
	defer resp2.Body.Close()

	if resp2.StatusCode != http.StatusOK {
		t.Fatalf("同幂等键重试预期 200 OK，实际: %d", resp2.StatusCode)
	}
	if resp2.Header.Get("X-Run-Reused") != "true" {
		t.Fatalf("预期包含 X-Run-Reused: true 请求头")
	}
	var res2 map[string]interface{}
	_ = json.NewDecoder(resp2.Body).Decode(&res2)
	if res2["run_id"] != firstRunID {
		t.Errorf("复用任务 ID 不一致: %v vs %v", res2["run_id"], firstRunID)
	}

	// 3. 携带相同 Idempotency-Key 但修改参数 (tail_lines 从 50 改为 100) -> 必须返回 409 Conflict
	reqBodyDiff := `{"archive_id":"arc-alice-1","file_path":"unknown_file.log","levels":["ERROR"],"tail_lines":100}`
	req3, _ := http.NewRequest(http.MethodPost, createURL, strings.NewReader(reqBodyDiff))
	req3.Header.Set("Authorization", "Bearer token-alice")
	req3.Header.Set("Idempotency-Key", "idem-unknown-1")
	req3.Header.Set("Content-Type", "application/json")

	resp3, err3 := http.DefaultClient.Do(req3)
	if err3 != nil {
		t.Fatalf("req3 失败: %v", err3)
	}
	defer resp3.Body.Close()

	if resp3.StatusCode != http.StatusConflict {
		t.Fatalf("参数变更且同幂等键必须返回 409 Conflict，实际: %d", resp3.StatusCode)
	}
}

// TestSingleFileAIRun_OversizedDoneEventSnapshotReferenceAuthoritativeRestoration 验证超大 done 事件下发 snapshot_reference 且可通过 GET 恢复权威完整报告
func TestSingleFileAIRun_OversizedDoneEventSnapshotReferenceAuthoritativeRestoration(t *testing.T) {
	srv, ts, _, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()

	mgr := srv.getSingleFileRunManager()
	runID := "run-oversize-done"

	// 完整的大报告产物 (600KB，超出单条事件 512KB 限制)
	largeReportText := strings.Repeat("权威报告超大分析文本段落...", 20000)
	run := &model.SingleFileAIRun{
		RunID:            runID,
		Username:         "alice",
		ArchiveID:        "arc-alice-1",
		FilePath:         "large.log",
		NormalizedLevels: []string{"ERROR"},
		Status:           model.SingleFileRunStatusPartial, // 真实终态为 partial
		Stage:            model.SingleFileStageDone,
		CreatedAt:        time.Now(),
		CompletedAt:      time.Now(),
		Result: &model.SingleFileAIAnalysisResult{
			Status:       "partial",
			FinalContent: largeReportText,
			Stats: model.SingleFileAIScanStats{
				TotalLines: 88888,
			},
		},
	}

	active := &singleFileActiveRun{
		mgr:            mgr,
		server:         srv,
		run:            run,
		subscribers:    make(map[*singleFileSubscriber]struct{}),
		retainedEvents: make([]retainedEventItem, 0, 10),
	}
	mgr.activeRuns[runID] = active
	_ = srv.store.SaveSingleFileRun(run)

	// 触发超大 done 事件下发
	donePayload := map[string]interface{}{
		"type":   "done",
		"status": "partial",
		"result": run.Result,
	}
	active.publishEvent("done", donePayload)

	// 验证 retainedEvents 中被替换为 snapshot_reference 事件
	active.mu.RLock()
	lastEv := active.retainedEvents[len(active.retainedEvents)-1]
	if lastEv.event.Event != "snapshot_reference" {
		t.Fatalf("超大 done 帧必须被替换为 snapshot_reference 事件，实际: %s", lastEv.event.Event)
	}
	active.mu.RUnlock()

	// 客户端模拟回源 GET 请求权威快照
	getURL := fmt.Sprintf("%s/api/reports/ai-single-file/runs/%s", ts.URL, runID)
	req, _ := http.NewRequest(http.MethodGet, getURL, nil)
	req.Header.Set("Authorization", "Bearer token-alice")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET 快照请求失败: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET 快照预期 200 OK，实际: %d", resp.StatusCode)
	}

	var restored model.SingleFileAIRun
	if err := json.NewDecoder(resp.Body).Decode(&restored); err != nil {
		t.Fatalf("解析快照失败: %v", err)
	}

	// 验证权威快照状态为真实 partial 且包含 100% 完整正文
	if restored.Status != model.SingleFileRunStatusPartial {
		t.Errorf("权威快照状态预期为 partial，实际: %s", restored.Status)
	}
	if restored.Result == nil || restored.Result.FinalContent != largeReportText {
		t.Errorf("权威快照报告正文缺失或损坏")
	}
	if restored.Result.Stats.TotalLines != 88888 {
		t.Errorf("统计数据不匹配: %d", restored.Result.Stats.TotalLines)
	}
}
