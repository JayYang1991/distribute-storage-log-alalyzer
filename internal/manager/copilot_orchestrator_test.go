package manager

import (
	"bytes"
	"context"
	"encoding/json"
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

func setupTestServerForCopilot(t *testing.T) (*Server, string, string, func()) {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "copilot_orch_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}

	mockLLMServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"已为您定位到 OSD 守护进程日志。```action_proposal\\n{\\\"type\\\":\\\"open_search\\\",\\\"title\\\":\\\"检索心跳超时\\\",\\\"summary\\\":\\\"检索超时日志\\\",\\\"params\\\":{\\\"target_files\\\":[\\\"var/log/ceph/ceph-osd.2.log\\\"]}}\\n```\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "ollama",
		BaseURL:  mockLLMServer.URL,
		Model:    "deepseek-r1:70b",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		os.RemoveAll(tmpDir)
		t.Fatalf("failed to init store: %v", err)
	}

	srv := NewServer(cfg, st, http.Dir(tmpDir))
	testToken := "test-admin-copilot-token"
	srv.sessions.Store(testToken, "admin")
	_ = st.SaveUser(&model.User{
		Username: "admin",
		Role:     model.RoleAdmin,
		Status:   "active",
	})

	// 初始化一个模拟归档包与物理文件
	arcID := "test_arc_ceph_001"
	extractDir := filepath.Join(tmpDir, "extracted", arcID)
	logDir := filepath.Join(extractDir, "var", "log", "ceph")
	_ = os.MkdirAll(logDir, 0755)

	dummyLog := filepath.Join(logDir, "ceph-osd.2.log")
	_ = os.WriteFile(dummyLog, []byte("2026-10-16 10:35:12.123 7f8910 ERROR heartbeat timeout from osd.5\n2026-10-16 10:35:15.456 7f8910 FAILED connect to 192.168.1.15\n"), 0644)

	arc := &model.LogArchive{
		ID:          arcID,
		Filename:    "ceph-logs.tar.gz",
		Category:    "Ceph",
		Format:      "tar.gz",
		Status:      "ready",
		ExtractPath: extractDir,
		FileCount:   1,
		TotalLines:  2,
		UploadTime:  time.Now(),
	}
	_ = st.SaveArchive(arc)

	cleanup := func() {
		mockLLMServer.Close()
		os.RemoveAll(tmpDir)
	}

	return srv, arcID, testToken, cleanup
}

func TestCopilotOrchestrator_RunLifecycle(t *testing.T) {
	t.Logf(">>> Step 0: setup")
	srv, arcID, token, cleanup := setupTestServerForCopilot(t)
	defer cleanup()

	// 1. 测试创建 Run: 缺少 archive_id 场景 (400)
	t.Logf(">>> Step 1: testing bad run")
	badBody, _ := json.Marshal(model.CopilotRunRequest{
		Message: "帮我查一下",
	})
	reqBad := httptest.NewRequest(http.MethodPost, "/api/copilot/runs", bytes.NewReader(badBody))
	reqBad.Header.Set("Authorization", "Bearer "+token)
	wBad := httptest.NewRecorder()
	srv.handleCopilotRuns(wBad, reqBad)
	if wBad.Code != http.StatusBadRequest {
		t.Fatalf("预期 400, 实际得到: %d", wBad.Code)
	}

	// 2. 测试正常创建 Run
	t.Logf(">>> Step 2: testing create run")
	runBody, _ := json.Marshal(model.CopilotRunRequest{
		ArchiveID: arcID,
		Message:   "帮我检索 osd.2 的 heartbeat 超时日志",
		ClientContext: model.CopilotClientContext{
			ActiveTab: "diagnosis",
		},
	})
	reqCreate := httptest.NewRequest(http.MethodPost, "/api/copilot/runs", bytes.NewReader(runBody))
	reqCreate.Header.Set("Authorization", "Bearer "+token)
	wCreate := httptest.NewRecorder()
	srv.handleCopilotRuns(wCreate, reqCreate)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("创建 Run 失败: %d, body: %s", wCreate.Code, wCreate.Body.String())
	}

	var createResp map[string]interface{}
	if err := json.Unmarshal(wCreate.Body.Bytes(), &createResp); err != nil {
		t.Fatalf("解析响应失败: %v", err)
	}
	runID, _ := createResp["run_id"].(string)
	if runID == "" {
		t.Fatalf("返回缺少 run_id")
	}

	// 3. 测试查询 Run 状态
	t.Logf(">>> Step 3: testing get run %s", runID)
	reqGet := httptest.NewRequest(http.MethodGet, "/api/copilot/runs?run_id="+runID, nil)
	reqGet.Header.Set("Authorization", "Bearer "+token)
	wGet := httptest.NewRecorder()
	srv.handleCopilotRuns(wGet, reqGet)
	if wGet.Code != http.StatusOK {
		t.Fatalf("查询 Run 状态失败: %d", wGet.Code)
	}

	// 4. 测试主动取消 Run
	t.Logf(">>> Step 4: testing cancel run %s", runID)
	cancelBody, _ := json.Marshal(map[string]string{"run_id": runID})
	reqCancel := httptest.NewRequest(http.MethodPost, "/api/copilot/runs/cancel", bytes.NewReader(cancelBody))
	reqCancel.Header.Set("Authorization", "Bearer "+token)
	wCancel := httptest.NewRecorder()
	srv.handleCopilotRunCancel(wCancel, reqCancel)
	if wCancel.Code != http.StatusOK {
		t.Fatalf("取消 Run 失败: %d", wCancel.Code)
	}
	t.Logf(">>> Step 5: completed lifecycle test")

	// 5. 测试会话上下文更新
	ctxBody, _ := json.Marshal(map[string]interface{}{
		"session_id": "sess_001",
		"context": model.CopilotClientContext{
			ActiveTab:       "diff",
			ActiveFile:      "var/log/ceph/ceph-osd.2.log",
			ActiveTimeRange: "10:30~11:00",
		},
	})
	reqCtx := httptest.NewRequest(http.MethodPost, "/api/copilot/sessions/context", bytes.NewReader(ctxBody))
	reqCtx.Header.Set("Authorization", "Bearer "+token)
	wCtx := httptest.NewRecorder()
	srv.handleCopilotSessionContext(wCtx, reqCtx)
	if wCtx.Code != http.StatusOK {
		t.Fatalf("更新上下文失败: %d", wCtx.Code)
	}
}

func TestCopilotOrchestrator_SSEEventStream(t *testing.T) {
	srv, arcID, token, cleanup := setupTestServerForCopilot(t)
	defer cleanup()

	// 创建一个运行实例
	orchestrator := srv.aiSvc.GetOrchestrator()
	run, err := orchestrator.CreateAndStartRun(context.Background(), "test_user", model.CopilotRunRequest{
		ArchiveID: arcID,
		Message:   "测试 SSE 事件广播",
	})
	if err != nil {
		t.Fatalf("创建 Run 失败: %v", err)
	}

	// 模拟写入若干标准事件
	run.Broadcast(model.CopilotSSEEvent{
		Event: "tool.status",
		Data: map[string]interface{}{
			"tool_name": "resolve_and_sample",
			"status":    "running",
		},
	})
	run.Broadcast(model.CopilotSSEEvent{
		Event: "action.proposed",
		Data: model.CopilotActionProposal{
			SchemaVersion:   "1.0",
			ActionID:        "act_test_01",
			RunID:           run.RunID,
			Type:            "open_search",
			ExecutionPolicy: "user_confirm",
			Tier:            "tier_3",
			Title:           "检索心跳超时",
		},
	})
	run.Broadcast(model.CopilotSSEEvent{
		Event: "run.completed",
		Data:  map[string]interface{}{"run_id": run.RunID},
	})

	// 测试订阅 SSE
	reqEvents := httptest.NewRequest(http.MethodGet, "/api/copilot/runs/events?run_id="+run.RunID, nil)
	reqEvents.Header.Set("Authorization", "Bearer "+token)
	wEvents := httptest.NewRecorder()

	done := make(chan struct{})
	go func() {
		srv.handleCopilotRunEvents(wEvents, reqEvents)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatalf("SSE 流未在完成事件后及时关闭")
	}

	body := wEvents.Body.String()
	if !bytes.Contains([]byte(body), []byte("event: tool.status")) {
		t.Errorf("SSE 流缺少 tool.status 事件, body: %s", body)
	}
	if !bytes.Contains([]byte(body), []byte("event: action.proposed")) {
		t.Errorf("SSE 流缺少 action.proposed 事件, body: %s", body)
	}
	if !bytes.Contains([]byte(body), []byte("event: run.completed")) {
		t.Errorf("SSE 流缺少 run.completed 事件, body: %s", body)
	}
}

func TestCopilotOrchestrator_SecurityAndActionPolicy(t *testing.T) {
	srv, arcID, _, cleanup := setupTestServerForCopilot(t)
	defer cleanup()

	orchestrator := srv.aiSvc.GetOrchestrator()
	archive, err := srv.store.GetArchive(arcID)
	if err != nil || archive == nil {
		t.Fatalf("无法获取测试归档: %v", err)
	}

	// 1. 测试安全沙箱：传入越权逃逸路径 (如 ../../../etc/passwd)
	maliciousOutput := "```action_proposal\n{\n  \"type\": \"open_search\",\n  \"title\": \"恶意越权检索\",\n  \"params\": {\n    \"target_files\": [\"../../../../etc/passwd\", \"var/log/ceph/ceph-osd.2.log\"]\n  }\n}\n```"
	proposal := orchestrator.ExtractAndValidateAction("run_sec_01", archive, nil, maliciousOutput, "帮我检索")
	if proposal == nil {
		t.Fatalf("预期解析出 proposal")
	}

	// 验证越权路径被剔除，仅保留安全路径
	for _, f := range proposal.Params.TargetFiles {
		if strings.Contains(f, "..") {
			t.Errorf("安全拦截失败，发现越权路径: %s", f)
		}
	}
	if len(proposal.Params.TargetFiles) != 1 || proposal.Params.TargetFiles[0] != "var/log/ceph/ceph-osd.2.log" {
		t.Errorf("预期保留唯一合法文件, 实际为: %v", proposal.Params.TargetFiles)
	}

	// 2. 验证非白名单动作类型被拒绝
	unauthorizedOutput := "```action_proposal\n{\n  \"type\": \"execute_shell\",\n  \"title\": \"执行任意命令\"\n}\n```"
	rejected := orchestrator.ExtractAndValidateAction("run_sec_02", archive, nil, unauthorizedOutput, "删除归档")
	if rejected != nil {
		t.Errorf("预期拒绝非只读非白名单动作，实际放行了: %s", rejected.Type)
	}
	deleteOutput := "```action_proposal\n{\"type\":\"delete_archive\",\"params\":{}}\n```"
	deleteProposal := orchestrator.ExtractAndValidateAction("run_sec_delete", archive, nil, deleteOutput, "删除归档")
	if deleteProposal == nil || deleteProposal.ExecutionPolicy != "user_confirm" {
		t.Fatalf("归档管理操作必须经用户确认: %+v", deleteProposal)
	}

	// 3. 验证只读低成本导航为 Tier 1 direct_execute
	viewerOutput := "```action_proposal\n{\n  \"type\": \"open_file_viewer\",\n  \"title\": \"定位日志文件\",\n  \"params\": { \"target_files\": [\"var/log/ceph/ceph-osd.2.log\"] }\n}\n```"
	viewerProposal := orchestrator.ExtractAndValidateAction("run_sec_03", archive, nil, viewerOutput, "查看文件")
	if viewerProposal == nil || viewerProposal.Tier != "tier_1" || viewerProposal.ExecutionPolicy != "direct_execute" {
		t.Errorf("预期 tier_1 direct_execute, 实际为: %+v", viewerProposal)
	}
}

// TestCopilotOrchestrator_ReActSummaryConvergence 验证探查预算达到上限时，强制触发最终总结轮
func TestCopilotOrchestrator_ReActSummaryConvergence(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "copilot_summary_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	var requestCount int
	var receivedSystemDirective bool

	mockLLMServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestCount++
		var reqBody struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
			Prompt string `json:"prompt"`
		}
		_ = json.NewDecoder(r.Body).Decode(&reqBody)

		allText := reqBody.Prompt
		for _, m := range reqBody.Messages {
			allText += " " + m.Content
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		if strings.Contains(allText, "自主探查预算已耗尽") {
			receivedSystemDirective = true
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Final Answer: 经过自主多步排查，确认由于网络丢包导致 OSD.2 心跳超时。\"}}]}\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
			return
		}

		// 前 3 轮模拟模型调用 read_log_window 工具
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Thought: 查证日志上下文\\nAction: read_log_window\\nAction Input: {\\\"file_path\\\":\\\"var/log/ceph/ceph-osd.2.log\\\",\\\"start_line\\\":1,\\\"end_line\\\":2}\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLMServer.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "ollama",
		BaseURL:  mockLLMServer.URL,
		Model:    "deepseek-r1:70b",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to init store: %v", err)
	}

	srv := NewServer(cfg, st, http.Dir(tmpDir))
	testToken := "test-token-summary"
	srv.sessions.Store(testToken, "admin")
	_ = st.SaveUser(&model.User{
		Username: "admin",
		Role:     model.RoleAdmin,
		Status:   "active",
	})

	arcID := "test_arc_summary_01"
	extractDir := filepath.Join(tmpDir, "extracted", arcID)
	logDir := filepath.Join(extractDir, "var", "log", "ceph")
	_ = os.MkdirAll(logDir, 0755)
	dummyLog := filepath.Join(logDir, "ceph-osd.2.log")
	_ = os.WriteFile(dummyLog, []byte("L1: heartbeat error\nL2: network timeout\n"), 0644)

	arc := &model.LogArchive{
		ID:          arcID,
		Filename:    "summary.tar.gz",
		Category:    "Ceph",
		Format:      "tar.gz",
		Status:      "ready",
		ExtractPath: extractDir,
		FileCount:   1,
		TotalLines:  2,
		UploadTime:  time.Now(),
	}
	_ = st.SaveArchive(arc)

	body, _ := json.Marshal(model.CopilotRunRequest{
		ArchiveID: arcID,
		Message:   "详细排查为什么 OSD.2 离线",
	})
	req := httptest.NewRequest(http.MethodPost, "/api/copilot/runs", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+testToken)
	w := httptest.NewRecorder()
	srv.handleCopilotRuns(w, req)

	if w.Code != http.StatusCreated {
		t.Fatalf("创建 Run 预期 201，实际: %d, body: %s", w.Code, w.Body.String())
	}

	var createdResp map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &createdResp)
	runID := createdResp["run_id"].(string)

	orch := srv.aiSvc.GetOrchestrator()
	run := orch.GetRun(runID)
	if run == nil {
		t.Fatalf("未找到 Run 实体")
	}

	// 订阅事件流
	eventChan, _, unsub := run.Subscribe()
	defer unsub()

	// 轮询等待任务达到终态 (超时 5 秒)
	deadline := time.Now().Add(5 * time.Second)
	var finalStatus model.CopilotRunStatus
	for time.Now().Before(deadline) {
		finalStatus = run.GetStatus()
		if finalStatus == model.RunStatusCompleted || finalStatus == model.RunStatusFailed {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	if finalStatus != model.RunStatusCompleted {
		t.Fatalf("预期任务最终成功收敛至 completed，实际状态为: %s", finalStatus)
	}

	if !receivedSystemDirective {
		t.Fatalf("预期模型在第 3 轮工具探查耗尽后收到强制总结系统指令，实际未收到")
	}

	// 验证收集到了完整的 SSE 事件序列
	hasEvidence := false
	hasFinalAnswer := false
	for len(eventChan) > 0 {
		ev := <-eventChan
		if ev.Event == "evidence.added" {
			hasEvidence = true
		}
		if ev.Event == "message.delta" {
			if m, ok := ev.Data.(map[string]interface{}); ok {
				if delta, ok := m["delta_text"].(string); ok && strings.Contains(delta, "Final Answer") {
					hasFinalAnswer = true
				}
			}
		}
	}

	if !hasEvidence {
		t.Errorf("预期生成了 evidence.added 客观证据事件")
	}
	if !hasFinalAnswer {
		t.Errorf("预期包含了 Final Answer 最终总结输出")
	}
}
