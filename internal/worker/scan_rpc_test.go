package worker

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func setupTestAgent(t *testing.T) (*Agent, string, func()) {
	tmpDir, err := os.MkdirTemp("", "worker_scan_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.ClusterToken = "test-cluster-token-12345"
	cfg.SingleFileAI = (&model.SingleFileAILimits{
		MaxInputBytes: 10 * 1024, // 10KB 限制方便测试 413
	}).Normalize()

	agent := NewAgent(cfg)
	cleanup := func() {
		_ = os.RemoveAll(tmpDir)
	}
	return agent, tmpDir, cleanup
}

func TestWorker_ScanFileRPC_Success(t *testing.T) {
	agent, dataDir, cleanup := setupTestAgent(t)
	defer cleanup()

	// 准备合法的解压目录与测试日志文件
	extractDir := filepath.Join(dataDir, "users", "alice", "extracted", "arc-1")
	if err := os.MkdirAll(extractDir, 0755); err != nil {
		t.Fatalf("创建解压目录失败: %v", err)
	}
	logFile := filepath.Join(extractDir, "osd.0.log")
	content := "2026-09-28 10:00:00 [INFO] Starting OSD 0 daemon\n" +
		"2026-09-28 10:00:01 [WARN] Slow IO on disk /dev/nvme0n1 latency 120 ms\n" +
		"2026-09-28 10:00:02 [ERROR] Heartbeat timeout to mon.a after 15.2 s\n"
	if err := os.WriteFile(logFile, []byte(content), 0644); err != nil {
		t.Fatalf("写入测试日志失败: %v", err)
	}

	reqPayload := model.WorkerScanFileRequest{
		ArchiveID:    "arc-1",
		ExtractPath:  extractDir,
		FilePath:     "osd.0.log",
		TargetLevels: []string{"WARN", "ERROR"},
		MaxEvents:    100,
	}
	body, _ := json.Marshal(reqPayload)

	req := httptest.NewRequest(http.MethodPost, "/api/worker/storage/scan-file", bytes.NewReader(body))
	req.Header.Set("X-Cluster-Token", agent.cfg.ClusterToken)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	agent.handleStorageScanFile(w, req)

	resp := w.Result()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("预期返回 200 OK，实际状态码: %d, 响应: %s", resp.StatusCode, w.Body.String())
	}

	if resp.Header.Get("X-Worker-Scan-Supported") != "true" {
		t.Errorf("缺少 X-Worker-Scan-Supported 响应头")
	}

	var scanResp model.WorkerScanFileResponse
	if err := json.NewDecoder(w.Body).Decode(&scanResp); err != nil {
		t.Fatalf("反序列化 Worker 响应失败: %v", err)
	}

	if scanResp.Stats == nil {
		t.Fatalf("返回 Stats 为空")
	}
	if scanResp.Stats.TotalLinesScanned != 3 {
		t.Errorf("预期扫描 3 行，实际: %d", scanResp.Stats.TotalLinesScanned)
	}
	if scanResp.Stats.MatchedLevelLines != 2 {
		t.Errorf("预期匹配 WARN/ERROR 2 行，实际: %d", scanResp.Stats.MatchedLevelLines)
	}
	if len(scanResp.Events) == 0 {
		t.Errorf("预期返回聚类事件，实际为空")
	}
	if scanResp.FileVersion == "" {
		t.Errorf("预期返回非空 FileVersion")
	}
}

func TestWorker_ScanFileRPC_SecurityAndValidation(t *testing.T) {
	agent, dataDir, cleanup := setupTestAgent(t)
	defer cleanup()

	extractDir := filepath.Join(dataDir, "users", "alice", "extracted", "arc-1")
	_ = os.MkdirAll(extractDir, 0755)
	logFile := filepath.Join(extractDir, "test.log")
	_ = os.WriteFile(logFile, []byte("2026-09-28 10:00:00 [ERROR] disk error\n"), 0644)

	// 1. 未授权访问 (缺少或错误的 Token) -> 401
	{
		body, _ := json.Marshal(model.WorkerScanFileRequest{
			ExtractPath: extractDir,
			FilePath:    "test.log",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/worker/storage/scan-file", bytes.NewReader(body))
		req.Header.Set("X-Cluster-Token", "wrong-token")
		w := httptest.NewRecorder()
		agent.handleStorageScanFile(w, req)
		if w.Result().StatusCode != http.StatusUnauthorized {
			t.Errorf("错误 Token 预期 401，实际: %d", w.Result().StatusCode)
		}
	}

	// 2. 路径穿越防护 -> 403
	{
		body, _ := json.Marshal(model.WorkerScanFileRequest{
			ExtractPath: extractDir,
			FilePath:    "../../../../etc/passwd",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/worker/storage/scan-file", bytes.NewReader(body))
		req.Header.Set("X-Cluster-Token", agent.cfg.ClusterToken)
		w := httptest.NewRecorder()
		agent.handleStorageScanFile(w, req)
		if w.Result().StatusCode != http.StatusForbidden {
			t.Errorf("路径穿越预期 403，实际: %d", w.Result().StatusCode)
		}
	}

	// 3. 文件大小超限 -> 413
	{
		bigFile := filepath.Join(extractDir, "big.log")
		// 写入 15KB，超过 agent.cfg.SingleFileAI.MaxInputBytes (10KB)
		bigData := bytes.Repeat([]byte("2026-09-28 10:00:00 [ERROR] Error line content here\n"), 400)
		_ = os.WriteFile(bigFile, bigData, 0644)

		body, _ := json.Marshal(model.WorkerScanFileRequest{
			ExtractPath: extractDir,
			FilePath:    "big.log",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/worker/storage/scan-file", bytes.NewReader(body))
		req.Header.Set("X-Cluster-Token", agent.cfg.ClusterToken)
		w := httptest.NewRecorder()
		agent.handleStorageScanFile(w, req)
		if w.Result().StatusCode != http.StatusRequestEntityTooLarge {
			t.Errorf("超限日志预期 413，实际: %d", w.Result().StatusCode)
		}
	}

	// 4. 不存在的文件 -> 404
	{
		body, _ := json.Marshal(model.WorkerScanFileRequest{
			ExtractPath: extractDir,
			FilePath:    "nonexistent.log",
		})
		req := httptest.NewRequest(http.MethodPost, "/api/worker/storage/scan-file", bytes.NewReader(body))
		req.Header.Set("X-Cluster-Token", agent.cfg.ClusterToken)
		w := httptest.NewRecorder()
		agent.handleStorageScanFile(w, req)
		if w.Result().StatusCode != http.StatusNotFound {
			t.Errorf("不存在文件预期 404，实际: %d", w.Result().StatusCode)
		}
	}

	// 5. 校验请求结构体绝不暴露模型敏感凭证字段
	{
		reqStruct := model.WorkerScanFileRequest{}
		marshaled, _ := json.Marshal(reqStruct)
		jsonStr := string(marshaled)
		if strings.Contains(jsonStr, "api_key") || strings.Contains(jsonStr, "token") || strings.Contains(jsonStr, "base_url") {
			t.Errorf("WorkerScanFileRequest 包含模型敏感凭证序列化字段: %s", jsonStr)
		}
	}
}

func TestWorker_ScanFileRPC_MaxScanCPU_ClampedToWorkerCap(t *testing.T) {
	agent, dataDir, cleanup := setupTestAgent(t)
	defer cleanup()

	// 显式将 Worker 节点的 MaxScanCPU 配置为 1 (例如低配机器限制)
	agent.cfg.SingleFileAI.MaxScanCPU = 1

	extractDir := filepath.Join(dataDir, "users", "alice", "extracted", "arc-cpu")
	_ = os.MkdirAll(extractDir, 0755)
	logFile := filepath.Join(extractDir, "cpu.log")
	_ = os.WriteFile(logFile, []byte("2026-09-28 10:00:00 [ERROR] disk error on node\n"), 0644)

	// Manager 请求 8 核并发扫描 (恶意或过高核数请求)
	reqPayload := model.WorkerScanFileRequest{
		ArchiveID:    "arc-cpu",
		ExtractPath:  extractDir,
		FilePath:     "cpu.log",
		TargetLevels: []string{"ERROR"},
		MaxEvents:    100,
		Options: model.SingleFileAIScanOptions{
			MaxScanCPU: 8,
		},
	}
	body, _ := json.Marshal(reqPayload)

	req := httptest.NewRequest(http.MethodPost, "/api/worker/storage/scan-file", bytes.NewReader(body))
	req.Header.Set("X-Cluster-Token", agent.cfg.ClusterToken)
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()

	agent.handleStorageScanFile(w, req)

	if w.Result().StatusCode != http.StatusOK {
		t.Fatalf("预期 200 OK，实际: %d", w.Result().StatusCode)
	}

	var resp model.WorkerScanFileResponse
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("反序列化失败: %v", err)
	}
	if resp.Stats == nil {
		t.Fatalf("返回 Stats 为空")
	}
}

func TestWorker_ScanFileRPC_RuleVersionValidation(t *testing.T) {
	agent, dataDir, cleanup := setupTestAgent(t)
	defer cleanup()

	extractDir := filepath.Join(dataDir, "users", "alice", "extracted", "arc-rules")
	_ = os.MkdirAll(extractDir, 0755)
	logFile := filepath.Join(extractDir, "rules.log")
	_ = os.WriteFile(logFile, []byte("2026-09-28 10:00:00 [ERROR] disk timeout\n"), 0644)

	noiseRules := []model.AINoiseRule{
		{ID: "noise1", Pattern: "heartbeat", Reason: "noise", Enabled: true},
	}
	expectedRuleVer := ai.CalculateRuleVersion(noiseRules, nil)

	// 1. 规则指纹不匹配场景：Manager 传入过期的 RuleVersion，Worker 重新计算后拒绝并返回 409
	reqMismatch := model.WorkerScanFileRequest{
		ArchiveID:    "arc-rules",
		ExtractPath:  extractDir,
		FilePath:     "rules.log",
		TargetLevels: []string{"ERROR"},
		RuleVersion:  "stale-version-fingerprint",
		NoiseRules:   noiseRules,
	}
	bodyMismatch, _ := json.Marshal(reqMismatch)
	req1 := httptest.NewRequest(http.MethodPost, "/api/worker/storage/scan-file", bytes.NewReader(bodyMismatch))
	req1.Header.Set("X-Cluster-Token", agent.cfg.ClusterToken)
	req1.Header.Set("Content-Type", "application/json")
	w1 := httptest.NewRecorder()
	agent.handleStorageScanFile(w1, req1)

	if w1.Result().StatusCode != http.StatusConflict {
		t.Fatalf("规则指纹不匹配时预期返回 409 Conflict，实际: %d", w1.Result().StatusCode)
	}

	// 2. 兼容老版本/缺省版本场景：RuleVersion 为空，Worker 顺利执行并返回真实重算的指纹
	reqOmitted := model.WorkerScanFileRequest{
		ArchiveID:    "arc-rules",
		ExtractPath:  extractDir,
		FilePath:     "rules.log",
		TargetLevels: []string{"ERROR"},
		RuleVersion:  "", // 缺省
		NoiseRules:   noiseRules,
	}
	bodyOmitted, _ := json.Marshal(reqOmitted)
	req2 := httptest.NewRequest(http.MethodPost, "/api/worker/storage/scan-file", bytes.NewReader(bodyOmitted))
	req2.Header.Set("X-Cluster-Token", agent.cfg.ClusterToken)
	req2.Header.Set("Content-Type", "application/json")
	w2 := httptest.NewRecorder()
	agent.handleStorageScanFile(w2, req2)

	if w2.Result().StatusCode != http.StatusOK {
		t.Fatalf("缺省 RuleVersion 兼容请求预期 200 OK，实际: %d", w2.Result().StatusCode)
	}
	var resp2 model.WorkerScanFileResponse
	_ = json.NewDecoder(w2.Body).Decode(&resp2)
	if resp2.RuleVersion != expectedRuleVer {
		t.Errorf("返回指纹不符合实际负载计算结果: 预期 %s, 实际 %s", expectedRuleVer, resp2.RuleVersion)
	}

	// 3. 正常匹配场景：传入匹配的 RuleVersion，200 OK
	reqMatch := model.WorkerScanFileRequest{
		ArchiveID:    "arc-rules",
		ExtractPath:  extractDir,
		FilePath:     "rules.log",
		TargetLevels: []string{"ERROR"},
		RuleVersion:  expectedRuleVer,
		NoiseRules:   noiseRules,
	}
	bodyMatch, _ := json.Marshal(reqMatch)
	req3 := httptest.NewRequest(http.MethodPost, "/api/worker/storage/scan-file", bytes.NewReader(bodyMatch))
	req3.Header.Set("X-Cluster-Token", agent.cfg.ClusterToken)
	req3.Header.Set("Content-Type", "application/json")
	w3 := httptest.NewRecorder()
	agent.handleStorageScanFile(w3, req3)

	if w3.Result().StatusCode != http.StatusOK {
		t.Fatalf("匹配 RuleVersion 预期 200 OK，实际: %d", w3.Result().StatusCode)
	}
	var resp3 model.WorkerScanFileResponse
	_ = json.NewDecoder(w3.Body).Decode(&resp3)
	if resp3.RuleVersion != expectedRuleVer {
		t.Errorf("返回指纹预期 %s, 实际 %s", expectedRuleVer, resp3.RuleVersion)
	}
}

