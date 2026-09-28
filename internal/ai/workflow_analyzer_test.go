package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func createWorkflowTestLLMServer() (*httptest.Server, *Client) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		resp := "```mermaid\ngraph TD\n  OSD --> Gateway\n```\n\n```json\n{\n  \"confidence\": 0.95,\n  \"suggested_actions\": [\n    {\n      \"title\": \"排查磁盘\",\n      \"command\": \"iostat -xz 1 5\",\n      \"risk_level\": \"low\"\n    }\n  ]\n}\n```"
		data := map[string]interface{}{
			"choices": []map[string]interface{}{
				{"delta": map[string]string{"content": resp}},
			},
		}
		b, _ := json.Marshal(data)
		_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	client := NewClient(model.AIConfig{
		Provider: "ollama",
		BaseURL:  ts.URL,
		Model:    "deepseek-r1:70b",
	})
	return ts, client
}

func TestWorkflowMatchesCategory(t *testing.T) {
	cephWf := model.AIWorkflowDefinition{
		ID:          "wf_ceph",
		Name:        "Ceph Write Flow",
		StorageType: "Ceph",
	}

	if !cephWf.MatchesCategory("Ceph") {
		t.Errorf("Ceph workflow should match Ceph category")
	}
	if !cephWf.MatchesCategory("ceph") {
		t.Errorf("Ceph workflow should match lowercase ceph category")
	}
	if cephWf.MatchesCategory("Kubernetes") {
		t.Errorf("Ceph workflow should NOT match Kubernetes category")
	}

	multiWf := model.AIWorkflowDefinition{
		ID:          "wf_multi",
		StorageType: "Kubernetes, Kafka",
	}
	if !multiWf.MatchesCategory("Kubernetes") {
		t.Errorf("Multi workflow should match Kubernetes")
	}
	if !multiWf.MatchesCategory("Kafka") {
		t.Errorf("Multi workflow should match Kafka")
	}
	if multiWf.MatchesCategory("Ceph") {
		t.Errorf("Multi workflow should NOT match Ceph")
	}

	allWf := model.AIWorkflowDefinition{
		ID:          "wf_all",
		StorageType: "ALL",
	}
	if !allWf.MatchesCategory("Ceph") || !allWf.MatchesCategory("Kubernetes") || !allWf.MatchesCategory("Generic") {
		t.Errorf("ALL workflow should match any category")
	}
}

func TestFindMatchingLogFile(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test_workflow_files_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	subDir := filepath.Join(tempDir, "logs", "gateway")
	_ = os.MkdirAll(subDir, 0755)

	f1 := filepath.Join(subDir, "access_gateway.log")
	_ = os.WriteFile(f1, []byte("gateway line\n"), 0644)

	f2 := filepath.Join(tempDir, "osd.12.log")
	_ = os.WriteFile(f2, []byte("osd line\n"), 0644)

	// 1. 测试直接指定相对路径
	rel, full, err := FindMatchingLogFile(tempDir, "logs/gateway/access_gateway.log", "")
	if err != nil || rel != "logs/gateway/access_gateway.log" || full != f1 {
		t.Errorf("FindMatchingLogFile direct path failed: rel=%s, err=%v", rel, err)
	}

	// 2. 测试通配符匹配
	rel, _, err = FindMatchingLogFile(tempDir, "", "*gateway*.log")
	if err != nil || !strings.Contains(rel, "access_gateway.log") {
		t.Errorf("FindMatchingLogFile pattern failed: rel=%s, err=%v", rel, err)
	}

	rel, _, err = FindMatchingLogFile(tempDir, "", "*osd*.log")
	if err != nil || rel != "osd.12.log" {
		t.Errorf("FindMatchingLogFile pattern osd failed: rel=%s, err=%v", rel, err)
	}

	// 3. 测试未匹配
	_, _, err = FindMatchingLogFile(tempDir, "", "*nonexistent*.log")
	if err == nil {
		t.Errorf("expected error for nonexistent pattern, got nil")
	}
}

func TestExecuteWorkflowPipeline_WithExistingNoiseRules(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test_wf_pipeline_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// 创建组件 1 日志: gateway.log (包含良性心跳超时误报 + 上游反压超时)
	gatewayContent := strings.Join([]string{
		"2026-09-27 10:00:01.100 [INFO] Client connection established from 192.168.1.10",
		"2026-09-27 10:00:02.200 [WARN] heartbeat probe timeout, ping node-2 failed",
		"2026-09-27 10:00:03.300 [WARN] heartbeat probe timeout, ping node-3 failed",
		"2026-09-27 10:00:05.500 [ERROR] Request dispatch to storage timed out after 5000ms",
	}, "\n")
	_ = os.WriteFile(filepath.Join(tempDir, "gateway.log"), []byte(gatewayContent), 0644)

	// 创建组件 2 日志: mds.log (运行健康)
	mdsContent := strings.Join([]string{
		"2026-09-27 10:00:01.200 [INFO] MDS initialized",
		"2026-09-27 10:00:01.500 [INFO] Metadata chunk allocated successfully",
	}, "\n")
	_ = os.WriteFile(filepath.Join(tempDir, "mds.log"), []byte(mdsContent), 0644)

	// 创建组件 3 日志: osd.log (包含良性心跳超时误报 + 致命磁盘挂死根因)
	osdContent := strings.Join([]string{
		"2026-09-27 10:00:01.000 [INFO] OSD.5 active and ready",
		"2026-09-27 10:00:02.100 [WARN] heartbeat probe timeout, ping node-2 failed",
		"2026-09-27 10:00:04.100 [ERROR] FATAL disk I/O error on device /dev/sdb: hung_task timeout 120s",
	}, "\n")
	_ = os.WriteFile(filepath.Join(tempDir, "osd.log"), []byte(osdContent), 0644)

	// 现存的全局日志过滤白名单库 (AINoiseRule)
	existingNoiseRules := []model.AINoiseRule{
		{
			ID:          "noise_heartbeat_timeout",
			Pattern:     "heartbeat probe timeout",
			MatchType:   "contains",
			StorageType: "ALL",
			Reason:      "常规周期心跳探针抖动，属于已知良性噪音",
			Enabled:     true,
		},
	}

	// 客户自定义业务流
	workflow := model.AIWorkflowDefinition{
		ID:          "wf_custom_write",
		Name:        "自研分布式存储多副本写链路",
		StorageType: "Ceph, CustomStorage",
		Stages: []model.AIWorkflowStage{
			{
				Step:           1,
				Name:           "网关接入与分发",
				ComponentName:  "Gateway",
				FilePattern:    "*gateway*.log",
				ExpectedAction: "接收客户端写请求并向底层存储转发分块",
			},
			{
				Step:           2,
				Name:           "元数据分配",
				ComponentName:  "MDS",
				FilePattern:    "*mds*.log",
				ExpectedAction: "分配文件元数据与锁",
			},
			{
				Step:           3,
				Name:           "多副本落盘",
				ComponentName:  "OSD",
				FilePattern:    "*osd*.log",
				ExpectedAction: "执行主从副本数据落盘并确认",
			},
		},
	}

	var stageStarts []int
	var stageDones []int

	cbs := WorkflowPipelineCallbacks{
		OnStageStart: func(step int, stage model.AIWorkflowStage, resolvedFile string) error {
			stageStarts = append(stageStarts, step)
			return nil
		},
		OnStageDone: func(step int, sub model.ComponentSubDiagnosis) error {
			stageDones = append(stageDones, step)
			return nil
		},
	}

	ts, llmClient := createWorkflowTestLLMServer()
	defer ts.Close()

	res, err := ExecuteWorkflowPipeline(
		context.Background(),
		tempDir,
		workflow,
		existingNoiseRules,
		llmClient,
		"deepseek-r1:70b",
		"ollama",
		cbs,
	)

	if err != nil {
		t.Fatalf("ExecuteWorkflowPipeline failed: %v", err)
	}

	if len(stageStarts) != 3 || len(stageDones) != 3 {
		t.Errorf("Stages count mismatch: starts=%d, dones=%d", len(stageStarts), len(stageDones))
	}

	if len(res.Components) != 3 {
		t.Fatalf("Components result count mismatch: %d", len(res.Components))
	}

	// 验证白名单消噪效果
	// Gateway: 2 条 heartbeat probe timeout 应被消除，保留 1 条 request timeout
	compGateway := res.Components[0]
	if compGateway.ScanStats.SuppressedNoises != 2 {
		t.Errorf("Gateway suppressed noise mismatch: expected 2, got %d", compGateway.ScanStats.SuppressedNoises)
	}
	if compGateway.Status != "blocked" && compGateway.Status != "warning" {
		t.Errorf("Gateway status expected blocked/warning (victim), got %s", compGateway.Status)
	}

	// MDS: 0 个告警，应为 normal
	compMDS := res.Components[1]
	if compMDS.Status != "normal" {
		t.Errorf("MDS status expected normal, got %s", compMDS.Status)
	}

	// OSD: 1 条 heartbeat probe timeout 消除，1 条 FATAL disk I/O error 保留，应识别为 root_cause
	compOSD := res.Components[2]
	if compOSD.ScanStats.SuppressedNoises != 1 {
		t.Errorf("OSD suppressed noise mismatch: expected 1, got %d", compOSD.ScanStats.SuppressedNoises)
	}
	if compOSD.Status != "root_cause" {
		t.Errorf("OSD status expected root_cause, got %s", compOSD.Status)
	}

	// 验证全局归因定责
	if res.RootCauseComponent != "OSD" {
		t.Errorf("RootCauseComponent expected OSD, got %s", res.RootCauseComponent)
	}

	if !strings.Contains(res.MermaidTrace, "OSD") {
		t.Errorf("MermaidTrace should contain OSD node: %s", res.MermaidTrace)
	}

	if len(res.SuggestedActions) == 0 {
		t.Errorf("SuggestedActions should not be empty")
	}

	t.Logf("✔ 业务流测试全部通过！根因组件: %s (阶段: %s)", res.RootCauseComponent, res.BrokenStage)
}

func TestWorkflow_MissingLogFileGracefulHandling(t *testing.T) {
	tempDir := t.TempDir()

	// 仅创建 OSD 日志，故意不创建 Mon 日志
	osdLog := filepath.Join(tempDir, "ceph-osd.0.log")
	_ = os.WriteFile(osdLog, []byte("[2026-09-27 01:00:10] FATAL: corrupt disk header"), 0644)

	workflow := model.AIWorkflowDefinition{
		ID:          "wf-missing-test",
		Name:        "测试缺失文件容错业务流",
		StorageType: "Ceph",
		Stages: []model.AIWorkflowStage{
			{
				Step:          1,
				Name:          "Mon协调阶段",
				ComponentName: "Mon",
				FilePath:      "nonexistent-ceph-mon.log", // 不存在
				FilePattern:   "*mon*.log",
			},
			{
				Step:          2,
				Name:          "OSD存储阶段",
				ComponentName: "OSD",
				FilePath:      "ceph-osd.0.log",
				FilePattern:   "*osd*.log",
			},
		},
	}

	var dones []string
	cbs := WorkflowPipelineCallbacks{
		OnStageDone: func(step int, sub model.ComponentSubDiagnosis) error {
			dones = append(dones, sub.Status)
			return nil
		},
	}

	ts, llmClient := createWorkflowTestLLMServer()
	defer ts.Close()

	res, err := ExecuteWorkflowPipeline(
		context.Background(),
		tempDir,
		workflow,
		nil,
		llmClient,
		"deepseek-r1:70b",
		"ollama",
		cbs,
	)

	if err != nil {
		t.Fatalf("ExecuteWorkflowPipeline with missing file failed: %v", err)
	}

	if len(res.Components) != 2 {
		t.Fatalf("expected 2 components, got %d", len(res.Components))
	}

	// 阶段 1 缺失文件应优雅标记为 skipped
	if res.Components[0].Status != "skipped" {
		t.Errorf("expected Stage 1 status to be skipped, got %s", res.Components[0].Status)
	}

	// 阶段 2 正常被定位为 root_cause
	if res.Components[1].Status != "root_cause" {
		t.Errorf("expected Stage 2 status to be root_cause, got %s", res.Components[1].Status)
	}

	if res.RootCauseComponent != "OSD" {
		t.Errorf("expected RootCauseComponent to be OSD, got %s", res.RootCauseComponent)
	}
}

func TestWorkflow_AllStagesHealthyConclusion(t *testing.T) {
	tempDir := t.TempDir()

	// 创建全部为健康日志的文件
	cLog := filepath.Join(tempDir, "client.log")
	mLog := filepath.Join(tempDir, "mon.log")
	_ = os.WriteFile(cLog, []byte("[2026-09-27 01:00:00] INFO: client request 1000 ok"), 0644)
	_ = os.WriteFile(mLog, []byte("[2026-09-27 01:00:01] INFO: mon quorum healthy"), 0644)

	workflow := model.AIWorkflowDefinition{
		ID:          "wf-clean-test",
		Name:        "健康业务流",
		StorageType: "ALL",
		Stages: []model.AIWorkflowStage{
			{
				Step:          1,
				Name:          "客户端",
				ComponentName: "Client",
				FilePattern:   "*client*.log",
			},
			{
				Step:          2,
				Name:          "监控器",
				ComponentName: "Mon",
				FilePattern:   "*mon*.log",
			},
		},
	}

	ts, llmClient := createWorkflowTestLLMServer()
	defer ts.Close()

	res, err := ExecuteWorkflowPipeline(
		context.Background(),
		tempDir,
		workflow,
		nil,
		llmClient,
		"deepseek-r1:70b",
		"ollama",
		WorkflowPipelineCallbacks{},
	)

	if err != nil {
		t.Fatalf("ExecuteWorkflowPipeline failed: %v", err)
	}

	if res.RootCauseComponent != "无明显故障" {
		t.Errorf("expected RootCauseComponent '无明显故障', got %s", res.RootCauseComponent)
	}
	if res.BrokenStage != "正常流转" {
		t.Errorf("expected BrokenStage '正常流转', got %s", res.BrokenStage)
	}
}

func TestExecuteWorkflowPipeline_NoLLMReturnsError(t *testing.T) {
	tempDir := t.TempDir()
	workflow := model.AIWorkflowDefinition{
		ID:          "wf-err",
		Name:        "测试流程",
		StorageType: "ALL",
	}

	// 验证未传 llmClient 时直接报错，绝不兜底
	_, err := ExecuteWorkflowPipeline(
		context.Background(),
		tempDir,
		workflow,
		nil,
		nil,
		"deepseek-r1:70b",
		"ollama",
		WorkflowPipelineCallbacks{},
	)
	if err == nil {
		t.Fatalf("expected error when llmClient is nil, got nil")
	}
	if !strings.Contains(err.Error(), "未配置外部大模型服务") {
		t.Errorf("unexpected error message: %v", err)
	}
}

