package manager

import (
	"bufio"
	"bytes"
	"encoding/json"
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

func TestAIWorkflow_ComponentActivationAndStreamIntegration(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test_mgr_workflow_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	mockLLMServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		resp := "```mermaid\ngraph TD\n  Gateway --> CephOSD\n```\n\n```json\n{\n  \"confidence\": 0.95,\n  \"suggested_actions\": [\n    {\n      \"title\": \"排查底层\",\n      \"command\": \"iostat -xz 1 5\",\n      \"risk_level\": \"low\"\n    }\n  ]\n}\n```"
		data := map[string]interface{}{
			"choices": []map[string]interface{}{
				{"delta": map[string]string{"content": resp}},
			},
		}
		b, _ := json.Marshal(data)
		_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer mockLLMServer.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "ollama",
		BaseURL:  mockLLMServer.URL,
		Model:    "mock-workflow-model",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer st.Close()

	// 1. 保存现有的系统组件分类字典
	_ = st.SaveCategory(&model.ComponentCategory{
		ID:            "cat_ceph",
		Name:          "Ceph",
		DetectPattern: "*ceph*, osd*.log*, mon*.log*",
	})
	_ = st.SaveCategory(&model.ComponentCategory{
		ID:            "cat_k8s",
		Name:          "Kubernetes",
		DetectPattern: "*k8s*, *kube*, kubelet*.log*",
	})

	// 2. 保存现有的全局日志过滤白名单规则 (全量复用已有规则库)
	_ = st.SaveAINoiseRules([]model.AINoiseRule{
		{
			ID:          "noise_ping_timeout",
			Pattern:     "probe timeout",
			MatchType:   "contains",
			StorageType: "ALL",
			Reason:      "已知探针抖动良性噪音",
			Enabled:     true,
		},
	})

	// 3. 客户创建两组不同组件的业务流模板
	cephWf := model.AIWorkflowDefinition{
		ID:          "wf_ceph_write",
		Name:        "Ceph 分布式多副本写入流程",
		StorageType: "Ceph",
		Stages: []model.AIWorkflowStage{
			{
				Step:           1,
				Name:           "网关层接入",
				ComponentName:  "RGW",
				FilePattern:    "*gateway*.log",
				ExpectedAction: "接收 S3/客户端写入请求",
			},
			{
				Step:           2,
				Name:           "数据副本落盘",
				ComponentName:  "OSD",
				FilePattern:    "*osd*.log",
				ExpectedAction: "多副本落盘并提交日志",
			},
		},
	}

	k8sWf := model.AIWorkflowDefinition{
		ID:          "wf_k8s_deploy",
		Name:        "Kubernetes Pod调度与挂载流程",
		StorageType: "Kubernetes",
		Stages: []model.AIWorkflowStage{
			{
				Step:          1,
				Name:          "调度与绑定",
				ComponentName: "Kubelet",
				FilePattern:   "*kubelet*.log",
			},
		},
	}

	_ = st.SaveAIWorkflows([]model.AIWorkflowDefinition{cephWf, k8sWf})

	// 4. 创建测试归档包，包含 Ceph 组件日志
	archiveExtractDir := filepath.Join(tempDir, "extract_ceph")
	_ = os.MkdirAll(archiveExtractDir, 0755)

	gatewayFile := filepath.Join(archiveExtractDir, "ceph_gateway.log")
	gatewayContent := strings.Join([]string{
		"2026-09-27 12:00:01 [INFO] client connection accepted",
		"2026-09-27 12:00:02 [WARN] probe timeout on link 2", // 应被已有白名单消除
		"2026-09-27 12:00:05 [ERROR] 504 Gateway Timeout: waiting for OSD replica response",
	}, "\n")
	_ = os.WriteFile(gatewayFile, []byte(gatewayContent), 0644)

	osdFile := filepath.Join(archiveExtractDir, "osd.3.log")
	osdContent := strings.Join([]string{
		"2026-09-27 12:00:01 [INFO] osd.3 ready",
		"2026-09-27 12:00:02 [WARN] probe timeout on link 3",                            // 应被已有白名单消除
		"2026-09-27 12:00:04 [ERROR] FATAL disk I/O error on /dev/nvme0n1: device hung", // 真实根因
	}, "\n")
	_ = os.WriteFile(osdFile, []byte(osdContent), 0644)

	archiveID := "arc_ceph_test_01"
	archive := &model.LogArchive{
		ID:          archiveID,
		Filename:    "ceph-cluster-logs.tar.gz",
		ExtractPath: archiveExtractDir,
		Category:    "Ceph", // 已识别为 Ceph
		Status:      "ready",
	}
	_ = st.SaveArchive(archive)

	// 初始化服务
	srv := NewServer(cfg, st, http.Dir(tempDir))
	adminToken := "test-workflow-ai-token"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})

	// 5. 验证 GET /api/ai/workflows?archive_id=xxx
	// 期望：自动基于 archive.Category="Ceph" 生效 Ceph 流程，屏蔽 Kubernetes 流程
	reqGetWf := httptest.NewRequest(http.MethodGet, "/api/ai/workflows?archive_id="+archiveID, nil)
	reqGetWf.Header.Set("Authorization", "Bearer "+adminToken)
	wGetWf := httptest.NewRecorder()
	srv.handleAIWorkflows(wGetWf, reqGetWf)

	if wGetWf.Code != http.StatusOK {
		t.Fatalf("GET /api/ai/workflows failed: code=%d, body=%s", wGetWf.Code, wGetWf.Body.String())
	}

	var getRes struct {
		DetectedCategory string                       `json:"detected_category"`
		Workflows        []model.AIWorkflowDefinition `json:"workflows"`
	}
	_ = json.Unmarshal(wGetWf.Body.Bytes(), &getRes)

	if getRes.DetectedCategory != "Ceph" {
		t.Errorf("DetectedCategory expected Ceph, got %s", getRes.DetectedCategory)
	}
	if len(getRes.Workflows) != 1 || getRes.Workflows[0].ID != "wf_ceph_write" {
		t.Fatalf("Expected only Ceph workflow to activate, got: %d (%+v)", len(getRes.Workflows), getRes.Workflows)
	}
	t.Logf("✔ 组件自动生效业务流测试成功: %s -> %s", getRes.DetectedCategory, getRes.Workflows[0].Name)

	// 6. 验证 POST /api/reports/ai-stream-workflow (SSE 端到端推演)
	streamPayload := map[string]interface{}{
		"archive_id":  archiveID,
		"workflow_id": "wf_ceph_write",
	}
	payloadBytes, _ := json.Marshal(streamPayload)
	reqStream := httptest.NewRequest(http.MethodPost, "/api/reports/ai-stream-workflow", bytes.NewReader(payloadBytes))
	reqStream.Header.Set("Content-Type", "application/json")
	reqStream.Header.Set("Authorization", "Bearer "+adminToken)
	wStream := httptest.NewRecorder()

	srv.handleAIWorkflowStream(wStream, reqStream)

	if wStream.Code != http.StatusOK {
		t.Fatalf("handleAIWorkflowStream status=%d, body=%s", wStream.Code, wStream.Body.String())
	}

	// 校验 SSE 流式帧
	scanner := bufio.NewScanner(wStream.Body)
	var eventsReceived []string
	var finalDoneResult *model.WorkflowAIAnalysisResult

	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") {
			dataJSON := strings.TrimPrefix(line, "data: ")
			var raw map[string]interface{}
			if err := json.Unmarshal([]byte(dataJSON), &raw); err == nil {
				if evType, ok := raw["type"].(string); ok {
					eventsReceived = append(eventsReceived, evType)
					if evType == "done" {
						resBytes, _ := json.Marshal(raw["result"])
						_ = json.Unmarshal(resBytes, &finalDoneResult)
					}
				}
			}
		}
	}

	hasStart := false
	hasStageStart := false
	hasStageStats := false
	hasStageDone := false
	hasChunk := false
	hasDone := false

	for _, ev := range eventsReceived {
		switch ev {
		case "workflow_start":
			hasStart = true
		case "stage_start":
			hasStageStart = true
		case "stage_stats":
			hasStageStats = true
		case "stage_done":
			hasStageDone = true
		case "chunk":
			hasChunk = true
		case "done":
			hasDone = true
		}
	}

	if !hasStart || !hasStageStart || !hasStageStats || !hasStageDone || !hasChunk || !hasDone {
		t.Fatalf("Missing required SSE events in stream: received=%v", eventsReceived)
	}

	if finalDoneResult == nil {
		t.Fatalf("final done result is nil")
	}

	// 验证白名单消噪复用效果
	if len(finalDoneResult.Components) != 2 {
		t.Fatalf("Components count mismatch: %d", len(finalDoneResult.Components))
	}

	gwSub := finalDoneResult.Components[0]
	if gwSub.ScanStats.SuppressedNoises != 1 {
		t.Errorf("Gateway suppressed noises expected 1, got %d", gwSub.ScanStats.SuppressedNoises)
	}

	osdSub := finalDoneResult.Components[1]
	if osdSub.ScanStats.SuppressedNoises != 1 {
		t.Errorf("OSD suppressed noises expected 1, got %d", osdSub.ScanStats.SuppressedNoises)
	}
	if osdSub.Status != "root_cause" {
		t.Errorf("OSD status expected root_cause, got %s", osdSub.Status)
	}

	if finalDoneResult.RootCauseComponent != "OSD" {
		t.Errorf("RootCauseComponent expected OSD, got %s", finalDoneResult.RootCauseComponent)
	}

	t.Logf("✔ 端到端业务流多组件联合 AI 诊断测试全部通过！根因组件: %s", finalDoneResult.RootCauseComponent)
}

func TestAIWorkflow_DeleteAndExamplesAPI(t *testing.T) {
	tempDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tempDir))
	token := "test-admin-token"
	srv.sessions.Store(token, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})
	_ = st.SaveCategory(&model.ComponentCategory{
		ID:            "cat_ceph",
		Name:          "Ceph",
		DetectPattern: "*ceph*",
	})

	// 1. 测试 GET /api/ai/workflows/examples
	reqExamples := httptest.NewRequest("GET", "/api/ai/workflows/examples", nil)
	reqExamples.Header.Set("Authorization", "Bearer "+token)
	wExamples := httptest.NewRecorder()
	srv.handleAIWorkflowExamples(wExamples, reqExamples)
	if wExamples.Code != http.StatusOK {
		t.Errorf("handleAIWorkflowExamples code = %d, expected 200", wExamples.Code)
	}
	var respExamples struct {
		Examples []model.AIWorkflowDefinition `json:"examples"`
	}
	if err := json.Unmarshal(wExamples.Body.Bytes(), &respExamples); err != nil {
		t.Fatalf("unmarshal examples failed: %v", err)
	}
	if len(respExamples.Examples) == 0 {
		t.Errorf("expected non-empty examples array")
	}

	// 2. 测试 POST /api/ai/workflows 提交空名称或非法 payload
	reqEmptyName := httptest.NewRequest("POST", "/api/ai/workflows", bytes.NewBufferString(`{"name":""}`))
	reqEmptyName.Header.Set("Authorization", "Bearer "+token)
	wEmptyName := httptest.NewRecorder()
	srv.handleAIWorkflows(wEmptyName, reqEmptyName)
	if wEmptyName.Code != http.StatusBadRequest {
		t.Errorf("expected 400 Bad Request for empty workflow name, got %d", wEmptyName.Code)
	}

	// 3. 测试创建自定义业务流并保存
	customWF := model.AIWorkflowDefinition{
		ID:          "wf-to-be-deleted",
		Name:        "待删除测试工作流",
		StorageType: "Ceph",
		Stages: []model.AIWorkflowStage{
			{Step: 1, Name: "第一阶段", ComponentName: "CompA"},
		},
	}
	data, _ := json.Marshal(customWF)
	reqCreate := httptest.NewRequest("POST", "/api/ai/workflows", bytes.NewBuffer(data))
	reqCreate.Header.Set("Authorization", "Bearer "+token)
	wCreate := httptest.NewRecorder()
	srv.handleAIWorkflows(wCreate, reqCreate)
	if wCreate.Code != http.StatusOK {
		t.Fatalf("create workflow failed: code=%d, body=%s", wCreate.Code, wCreate.Body.String())
	}

	// 4. 验证通过 GET 查询已存在
	reqGet := httptest.NewRequest("GET", "/api/ai/workflows", nil)
	reqGet.Header.Set("Authorization", "Bearer "+token)
	wGet := httptest.NewRecorder()
	srv.handleAIWorkflows(wGet, reqGet)
	var listResp struct {
		Workflows []model.AIWorkflowDefinition `json:"workflows"`
	}
	_ = json.Unmarshal(wGet.Body.Bytes(), &listResp)
	var found bool
	for _, w := range listResp.Workflows {
		if w.ID == "wf-to-be-deleted" {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected workflow with id wf-to-be-deleted in list, got %+v", listResp.Workflows)
	}

	// 5. 测试 DELETE /api/ai/workflows?id=wf-to-be-deleted
	reqDelete := httptest.NewRequest("DELETE", "/api/ai/workflows?id=wf-to-be-deleted", nil)
	reqDelete.Header.Set("Authorization", "Bearer "+token)
	wDelete := httptest.NewRecorder()
	srv.handleAIWorkflows(wDelete, reqDelete)
	if wDelete.Code != http.StatusOK {
		t.Errorf("delete workflow failed: code=%d, body=%s", wDelete.Code, wDelete.Body.String())
	}

	// 再次查询应不再包含该流程
	wGetAfter := httptest.NewRecorder()
	reqGetAfter := httptest.NewRequest("GET", "/api/ai/workflows", nil)
	reqGetAfter.Header.Set("Authorization", "Bearer "+token)
	srv.handleAIWorkflows(wGetAfter, reqGetAfter)
	var listRespAfter struct {
		Workflows []model.AIWorkflowDefinition `json:"workflows"`
	}
	_ = json.Unmarshal(wGetAfter.Body.Bytes(), &listRespAfter)
	for _, wf := range listRespAfter.Workflows {
		if wf.ID == "wf-to-be-deleted" {
			t.Errorf("deleted workflow wf-to-be-deleted should not be in list")
		}
	}
}
