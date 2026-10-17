package manager

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestAIAPIsAndStreaming(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "ai_api_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	mockLLMServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"### 故障时序传播链路\\n- 节点1异常\\n### 根本原因分析\\n磁盘受损\"}}]}\n\n"))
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
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	// 创建测试管理员会话
	testToken := "test-admin-ai-token"
	srv.sessions.Store(testToken, "admin")
	_ = st.SaveUser(&model.User{
		Username: "admin",
		Role:     model.RoleAdmin,
		Status:   "active",
	})

	// 1. 测试 GET /api/ai/config
	reqConfig := httptest.NewRequest(http.MethodGet, "/api/ai/config", nil)
	reqConfig.Header.Set("Authorization", "Bearer "+testToken)
	wConfig := httptest.NewRecorder()
	srv.handleAIConfig(wConfig, reqConfig)

	if wConfig.Code != http.StatusOK {
		t.Fatalf("GET /api/ai/config failed: code=%d, body=%s", wConfig.Code, wConfig.Body.String())
	}
	var curCfg model.AIConfig
	if err := json.Unmarshal(wConfig.Body.Bytes(), &curCfg); err != nil {
		t.Fatalf("Unmarshal AIConfig failed: %v", err)
	}
	if curCfg.Provider != "ollama" {
		t.Errorf("Provider = %s, expected ollama", curCfg.Provider)
	}

	// 2. 测试 POST /api/ai/config (更新为本地 ollama)
	updatePayload := model.AIConfig{
		Enabled:    true,
		Provider:   "ollama",
		BaseURL:    mockLLMServer.URL,
		Model:      "qwen2.5:72b",
		TimeoutSec: 60,
	}
	upData, _ := json.Marshal(updatePayload)
	reqUpdate := httptest.NewRequest(http.MethodPost, "/api/ai/config", bytes.NewReader(upData))
	reqUpdate.Header.Set("Authorization", "Bearer "+testToken)
	wUpdate := httptest.NewRecorder()
	srv.handleAIConfig(wUpdate, reqUpdate)

	if wUpdate.Code != http.StatusOK {
		t.Fatalf("POST /api/ai/config failed: code=%d, body=%s", wUpdate.Code, wUpdate.Body.String())
	}

	// 3. 测试 GET /api/ai/knowledge
	reqKnow := httptest.NewRequest(http.MethodGet, "/api/ai/knowledge", nil)
	reqKnow.Header.Set("Authorization", "Bearer "+testToken)
	wKnow := httptest.NewRecorder()
	srv.handleAIKnowledge(wKnow, reqKnow)

	if wKnow.Code != http.StatusOK {
		t.Fatalf("GET /api/ai/knowledge failed: code=%d, body=%s", wKnow.Code, wKnow.Body.String())
	}
	var knowRes struct {
		Glossary   []model.AIGlossaryTerm       `json:"glossary"`
		Workflows  []model.AIWorkflowDefinition `json:"workflows"`
		NoiseRules []model.AINoiseRule          `json:"noise_rules"`
	}
	if err := json.Unmarshal(wKnow.Body.Bytes(), &knowRes); err != nil {
		t.Fatalf("Unmarshal knowledge failed: %v", err)
	}
	if len(knowRes.Glossary) == 0 || len(knowRes.Workflows) == 0 || len(knowRes.NoiseRules) == 0 {
		t.Errorf("默认知识库未能正确初始化: glossary=%d, workflows=%d, noise=%d",
			len(knowRes.Glossary), len(knowRes.Workflows), len(knowRes.NoiseRules))
	}
	// 验证默认术语的 storage_type 均为 Generic
	for _, term := range knowRes.Glossary {
		if term.StorageType != "Generic" {
			t.Errorf("期望默认术语 storage_type 为 Generic, 实际得到: %s", term.StorageType)
		}
	}

	// 3.1 测试 POST /api/ai/knowledge: 术语缺少 storage_type 应被 400 拦截
	badGlossaryPayload := map[string]interface{}{
		"glossary": []model.AIGlossaryTerm{
			{Term: "TEST_BAD", FullName: "测试无服务术语", StorageType: "", Definition: "机理描述"},
		},
	}
	bgData, _ := json.Marshal(badGlossaryPayload)
	reqBadG := httptest.NewRequest(http.MethodPost, "/api/ai/knowledge", bytes.NewReader(bgData))
	reqBadG.Header.Set("Authorization", "Bearer "+testToken)
	wBadG := httptest.NewRecorder()
	srv.handleAIKnowledge(wBadG, reqBadG)
	if wBadG.Code != http.StatusBadRequest {
		t.Fatalf("期望缺少 storage_type 的术语返回 400, 实际得到: %d", wBadG.Code)
	}

	// 3.2 测试 POST /api/ai/knowledge: 术语包含未配置服务应被 400 拦截
	unknownCatPayload := map[string]interface{}{
		"glossary": []model.AIGlossaryTerm{
			{Term: "TEST_UNKNOWN", FullName: "测试未知服务术语", StorageType: "UnknownService123", Definition: "机理描述"},
		},
	}
	ukData, _ := json.Marshal(unknownCatPayload)
	reqUk := httptest.NewRequest(http.MethodPost, "/api/ai/knowledge", bytes.NewReader(ukData))
	reqUk.Header.Set("Authorization", "Bearer "+testToken)
	wUk := httptest.NewRecorder()
	srv.handleAIKnowledge(wUk, reqUk)
	if wUk.Code != http.StatusBadRequest {
		t.Fatalf("期望未配置服务的术语返回 400, 实际得到: %d", wUk.Code)
	}

	// 3.3 测试 POST /api/ai/knowledge: 业务流程缺少 storage_type 应被 400 拦截
	badWfPayload := map[string]interface{}{
		"workflows": []model.AIWorkflowDefinition{
			{ID: "wf_bad", Name: "测试无服务流程", StorageType: ""},
		},
	}
	bwData, _ := json.Marshal(badWfPayload)
	reqBadWf := httptest.NewRequest(http.MethodPost, "/api/ai/knowledge", bytes.NewReader(bwData))
	reqBadWf.Header.Set("Authorization", "Bearer "+testToken)
	wBadWf := httptest.NewRecorder()
	srv.handleAIKnowledge(wBadWf, reqBadWf)
	if wBadWf.Code != http.StatusBadRequest {
		t.Fatalf("期望缺少 storage_type 的流程返回 400, 实际得到: %d", wBadWf.Code)
	}

	// 3.4 保存一个测试服务分类
	_ = st.SaveCategory(&model.ComponentCategory{ID: "cat-ceph", Name: "Ceph"})

	// 3.5 测试 POST /api/ai/knowledge: 合法多选服务保存成功
	validPayload := map[string]interface{}{
		"glossary": []model.AIGlossaryTerm{
			{
				Term:        "TEST_TERM_MULTI",
				FullName:    "测试多选服务术语",
				StorageType: "Generic, Ceph",
				Module:      "StorageEngine",
				Definition:  "测试定义说明",
			},
		},
		"workflows": []model.AIWorkflowDefinition{
			{
				ID:          "wf_test_multi",
				Name:        "测试多选服务流程",
				StorageType: "Generic, Ceph",
				Stages: []model.AIWorkflowStage{
					{Step: 1, Name: "STAGE_1"},
				},
			},
		},
	}
	vpData, _ := json.Marshal(validPayload)
	reqVp := httptest.NewRequest(http.MethodPost, "/api/ai/knowledge", bytes.NewReader(vpData))
	reqVp.Header.Set("Authorization", "Bearer "+testToken)
	wVp := httptest.NewRecorder()
	srv.handleAIKnowledge(wVp, reqVp)
	if wVp.Code != http.StatusOK {
		t.Fatalf("期望合法多选服务保存返回 200, 实际得到: %d, body: %s", wVp.Code, wVp.Body.String())
	}

	// 4. 测试 POST /api/ai/noise (添加误报规则)
	noisePayload := map[string]string{
		"pattern": "ERR: test noise message",
		"reason":  "测试添加的已知误报",
	}
	npData, _ := json.Marshal(noisePayload)
	reqNoise := httptest.NewRequest(http.MethodPost, "/api/ai/noise", bytes.NewReader(npData))
	reqNoise.Header.Set("Authorization", "Bearer "+testToken)
	wNoise := httptest.NewRecorder()
	srv.handleAINoise(wNoise, reqNoise)

	if wNoise.Code != http.StatusOK {
		t.Fatalf("POST /api/ai/noise failed: code=%d, body=%s", wNoise.Code, wNoise.Body.String())
	}

	// 5. 测试 SSE 流式推理接口 handleAIDiagnosisStream
	archID := "arch-ai-test-99"
	_ = st.SaveArchive(&model.LogArchive{
		ID:       archID,
		Filename: "storage-cluster-crash.tar.gz",
		Username: "admin",
	})
	_ = st.SaveReport(&model.DiagnosisReport{
		ArchiveID:   archID,
		ArchiveName: "storage-cluster-crash.tar.gz",
		HealthScore: 50,
		SummaryText: "多副本写入超时与分块封装异常",
		Events: []model.DiagnosisEvent{
			{
				ID:             "ev-1",
				RuleName:       "PeerWalTimeout",
				Severity:       "CRITICAL",
				FilePath:       "chunkserver.log",
				LineNumber:     100,
				MatchedContent: "peer wal commit timeout on target replica node",
				Suggestion:     "排查底层磁盘队列与延迟",
			},
		},
		AnalyzedAt: time.Now(),
	})

	reqStream := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream/?archive_id="+archID+"&token="+testToken, nil)
	wStream := httptest.NewRecorder()
	srv.handleAIDiagnosisStream(wStream, reqStream)

	if wStream.Code != http.StatusOK {
		t.Fatalf("SSE Stream failed: code=%d, body=%s", wStream.Code, wStream.Body.String())
	}
	bodyStr := wStream.Body.String()
	if !strings.Contains(bodyStr, "data: ") {
		t.Errorf("SSE 输出未包含 data: 前缀")
	}
	if !strings.Contains(bodyStr, "故障时序传播链路") {
		t.Errorf("SSE 输出未包含传播链路报告内容: %s", bodyStr)
	}

	// 验证分析结果是否已持久化回 bbolt 数据库
	savedReport, err := st.GetReport(archID)
	if err != nil || savedReport.AIAnalysis == nil {
		t.Fatalf("AI 分析结果未成功持久化到 DiagnosisReport: %v", err)
	}
	if savedReport.AIAnalysis.Status != "completed" {
		t.Errorf("AI 分析状态非 completed: %s", savedReport.AIAnalysis.Status)
	}
	if !strings.Contains(savedReport.AIAnalysis.RawMarkdown, "根本原因分析") {
		t.Errorf("持久化 Markdown 报告不完整: %s", savedReport.AIAnalysis.RawMarkdown)
	}

	// 6. 测试 GET /api/ai/noise/template (模板下载)
	reqTpl := httptest.NewRequest(http.MethodGet, "/api/ai/noise/template", nil)
	reqTpl.Header.Set("Authorization", "Bearer "+testToken)
	wTpl := httptest.NewRecorder()
	srv.handleAINoiseTemplate(wTpl, reqTpl)
	if wTpl.Code != http.StatusOK {
		t.Fatalf("GET /api/ai/noise/template failed: code=%d", wTpl.Code)
	}
	tplBody := wTpl.Body.String()
	if !strings.Contains(tplBody, "pattern,match_type,file_path_pattern") {
		t.Errorf("模板文件缺少核心表头: %s", tplBody)
	}

	// 7. 测试 POST /api/ai/noise/import (CSV 批量导入)
	csvContent := "pattern,match_type,file_path_pattern,storage_type,reason,enabled\n" +
		"\"batch test noise 1\",exact,client.log,ALL,\"测试导入\",true\n" +
		"\"batch test noise 2\",contains,,ALL,\"测试包含导入\",true\n"

	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	fw, _ := mw.CreateFormFile("file", "batch_rules.csv")
	_, _ = fw.Write([]byte(csvContent))
	_ = mw.Close()

	reqImport := httptest.NewRequest(http.MethodPost, "/api/ai/noise/import", &b)
	reqImport.Header.Set("Authorization", "Bearer "+testToken)
	reqImport.Header.Set("Content-Type", mw.FormDataContentType())
	wImport := httptest.NewRecorder()
	srv.handleAINoiseImport(wImport, reqImport)

	if wImport.Code != http.StatusOK {
		t.Fatalf("POST /api/ai/noise/import failed: code=%d, body=%s", wImport.Code, wImport.Body.String())
	}
	var importRes map[string]interface{}
	_ = json.Unmarshal(wImport.Body.Bytes(), &importRes)
	if added, ok := importRes["added_count"].(float64); !ok || int(added) < 2 {
		t.Errorf("导入新增条数不正确: %v", importRes)
	}

	// 8. 测试 AI Copilot 交互接口: handleAICopilotStream 与 handleAICopilotHistory
	reqCopilot := httptest.NewRequest(http.MethodGet, "/api/reports/ai-copilot/stream?archive_id="+archID+"&message=为什么判定为从节点故障？&token="+testToken, nil)
	wCopilot := httptest.NewRecorder()
	srv.handleAICopilotStream(wCopilot, reqCopilot)

	if wCopilot.Code != http.StatusOK {
		t.Fatalf("handleAICopilotStream failed: code=%d, body=%s", wCopilot.Code, wCopilot.Body.String())
	}
	copilotBody := wCopilot.Body.String()
	if !strings.Contains(copilotBody, "data: ") {
		t.Errorf("Copilot SSE 输出未包含 data: 前缀")
	}

	// 测试 GET /api/reports/ai-copilot/history
	reqHist := httptest.NewRequest(http.MethodGet, "/api/reports/ai-copilot/history?archive_id="+archID+"&token="+testToken, nil)
	wHist := httptest.NewRecorder()
	srv.handleAICopilotHistory(wHist, reqHist)

	if wHist.Code != http.StatusOK {
		t.Fatalf("handleAICopilotHistory GET failed: code=%d, body=%s", wHist.Code, wHist.Body.String())
	}
	var histRes struct {
		History []model.AICopilotMessage `json:"history"`
	}
	if err := json.Unmarshal(wHist.Body.Bytes(), &histRes); err != nil || len(histRes.History) == 0 {
		t.Errorf("Copilot history 为空或解析失败: %v", err)
	}

	// 测试 DELETE /api/reports/ai-copilot/history (重置对话)
	reqDelHist := httptest.NewRequest(http.MethodDelete, "/api/reports/ai-copilot/history?archive_id="+archID+"&token="+testToken, nil)
	wDelHist := httptest.NewRecorder()
	srv.handleAICopilotHistory(wDelHist, reqDelHist)

	if wDelHist.Code != http.StatusOK {
		t.Fatalf("handleAICopilotHistory DELETE failed: code=%d", wDelHist.Code)
	}
}

func TestAIConfig_MultiUserIsolation(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "ai_multiuser_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.AI = model.AIConfig{
		Enabled:  true,
		Provider: "mock",
		Model:    "global-system-default-model",
		BaseURL:  "http://system-ai:8000/v1",
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("创建 Store 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	// 创建用户: admin, alice, bob
	adminToken := "token-admin"
	aliceToken := "token-alice"
	bobToken := "token-bob"

	srv.sessions.Store(adminToken, "admin")
	srv.sessions.Store(aliceToken, "alice")
	srv.sessions.Store(bobToken, "bob")

	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin})
	_ = st.SaveUser(&model.User{Username: "alice", Role: model.RoleUser})
	_ = st.SaveUser(&model.User{Username: "bob", Role: model.RoleUser})

	// 1. Alice 初始读取配置：继承系统全局默认，is_custom=false，且敏感信息(BaseURL, APIKey, Model)安全置空防泄露
	reqAliceGet1 := httptest.NewRequest(http.MethodGet, "/api/ai/config", nil)
	reqAliceGet1.Header.Set("Authorization", "Bearer "+aliceToken)
	wAliceGet1 := httptest.NewRecorder()
	srv.handleAIConfig(wAliceGet1, reqAliceGet1)
	if wAliceGet1.Code != http.StatusOK {
		t.Fatalf("Alice GET /api/ai/config failed: %d", wAliceGet1.Code)
	}
	var aliceCfg1 map[string]interface{}
	_ = json.Unmarshal(wAliceGet1.Body.Bytes(), &aliceCfg1)
	if aliceCfg1["is_custom"] != false {
		t.Errorf("Alice 初始配置预期 is_custom=false, 实际: %+v", aliceCfg1)
	}
	if aliceCfg1["base_url"] != "" || aliceCfg1["api_key"] != "" || aliceCfg1["model"] != "" {
		t.Errorf("Alice 初始继承状态下敏感字段必须置空防泄露, 实际: base_url=%v, api_key=%v, model=%v",
			aliceCfg1["base_url"], aliceCfg1["api_key"], aliceCfg1["model"])
	}

	// 2. Alice 尝试修改系统全局配置 (?scope=system)，非管理员应被 403 拦截
	aliceSystemPayload, _ := json.Marshal(model.AIConfig{Model: "hacked-model"})
	reqAliceSysPost := httptest.NewRequest(http.MethodPost, "/api/ai/config?scope=system", bytes.NewReader(aliceSystemPayload))
	reqAliceSysPost.Header.Set("Authorization", "Bearer "+aliceToken)
	wAliceSysPost := httptest.NewRecorder()
	srv.handleAIConfig(wAliceSysPost, reqAliceSysPost)
	if wAliceSysPost.Code != http.StatusForbidden {
		t.Errorf("Alice 修改系统全局配置应返回 403 Forbidden, 实际: %d", wAliceSysPost.Code)
	}

	// 3. Alice 配置自己的专属大模型 (Ollama)
	alicePayload, _ := json.Marshal(model.AIConfig{
		Enabled:    true,
		Provider:   "ollama",
		BaseURL:    "http://10.0.1.10:11434/v1",
		Model:      "deepseek-r1:70b",
		APIKey:     "alice-secret-token",
		TimeoutSec: 150,
	})
	reqAlicePost := httptest.NewRequest(http.MethodPost, "/api/ai/config", bytes.NewReader(alicePayload))
	reqAlicePost.Header.Set("Authorization", "Bearer "+aliceToken)
	wAlicePost := httptest.NewRecorder()
	srv.handleAIConfig(wAlicePost, reqAlicePost)
	if wAlicePost.Code != http.StatusOK {
		t.Fatalf("Alice POST /api/ai/config failed: %d, body: %s", wAlicePost.Code, wAlicePost.Body.String())
	}

	// 4. Alice 再次读取配置：确认是专属配置且 APIKey 已脱敏
	reqAliceGet2 := httptest.NewRequest(http.MethodGet, "/api/ai/config", nil)
	reqAliceGet2.Header.Set("Authorization", "Bearer "+aliceToken)
	wAliceGet2 := httptest.NewRecorder()
	srv.handleAIConfig(wAliceGet2, reqAliceGet2)
	var aliceCfg2 map[string]interface{}
	_ = json.Unmarshal(wAliceGet2.Body.Bytes(), &aliceCfg2)
	if aliceCfg2["is_custom"] != true || aliceCfg2["base_url"] != "http://10.0.1.10:11434/v1" {
		t.Errorf("Alice 专属配置不匹配: %+v", aliceCfg2)
	}
	if !strings.Contains(aliceCfg2["api_key"].(string), "****") {
		t.Errorf("Alice APIKey 未正确脱敏: %v", aliceCfg2["api_key"])
	}

	// 5. Bob 读取配置：验证强隔离，Bob 绝对不能看到 Alice 的专属配置与密钥，且敏感字段置空
	reqBobGet := httptest.NewRequest(http.MethodGet, "/api/ai/config", nil)
	reqBobGet.Header.Set("Authorization", "Bearer "+bobToken)
	wBobGet := httptest.NewRecorder()
	srv.handleAIConfig(wBobGet, reqBobGet)
	var bobCfg map[string]interface{}
	_ = json.Unmarshal(wBobGet.Body.Bytes(), &bobCfg)
	if bobCfg["is_custom"] != false {
		t.Errorf("Bob 预期为继承系统配置, 实际: %+v", bobCfg)
	}
	if bobCfg["base_url"] != "" || bobCfg["api_key"] != "" || bobCfg["model"] != "" {
		t.Errorf("Bob 继承状态下敏感字段必须置空防泄露: %+v", bobCfg)
	}

	// 6. Admin 通过 ?scope=system 更新系统全局基准配置
	adminSysPayload, _ := json.Marshal(model.AIConfig{
		Enabled:  true,
		Provider: "vllm",
		BaseURL:  "http://system-ai-v2:8000/v1",
		Model:    "system-model-v2",
	})
	reqAdminSysPost := httptest.NewRequest(http.MethodPost, "/api/ai/config?scope=system", bytes.NewReader(adminSysPayload))
	reqAdminSysPost.Header.Set("Authorization", "Bearer "+adminToken)
	wAdminSysPost := httptest.NewRecorder()
	srv.handleAIConfig(wAdminSysPost, reqAdminSysPost)
	if wAdminSysPost.Code != http.StatusOK {
		t.Fatalf("Admin POST /api/ai/config?scope=system failed: %d", wAdminSysPost.Code)
	}

	// 验证 Bob 读取个人配置依然安全脱敏 (is_custom=false)
	reqBobGet2 := httptest.NewRequest(http.MethodGet, "/api/ai/config", nil)
	reqBobGet2.Header.Set("Authorization", "Bearer "+bobToken)
	wBobGet2 := httptest.NewRecorder()
	srv.handleAIConfig(wBobGet2, reqBobGet2)
	var bobCfg2 map[string]interface{}
	_ = json.Unmarshal(wBobGet2.Body.Bytes(), &bobCfg2)
	if bobCfg2["is_custom"] != false || bobCfg2["base_url"] != "" {
		t.Errorf("Bob 依然处于脱敏继承状态: %+v", bobCfg2)
	}

	// 验证 Alice 的专属配置依然独立存在，不受系统全局更新影响
	reqAliceGet3 := httptest.NewRequest(http.MethodGet, "/api/ai/config", nil)
	reqAliceGet3.Header.Set("Authorization", "Bearer "+aliceToken)
	wAliceGet3 := httptest.NewRecorder()
	srv.handleAIConfig(wAliceGet3, reqAliceGet3)
	var aliceCfg3 map[string]interface{}
	_ = json.Unmarshal(wAliceGet3.Body.Bytes(), &aliceCfg3)
	if aliceCfg3["model"] != "deepseek-r1:70b" {
		t.Errorf("Alice 专属配置被系统全局更新破坏: %+v", aliceCfg3)
	}

	// 7. Alice 调用 DELETE /api/ai/config，重置个人配置，恢复继承系统全局配置
	reqAliceDel := httptest.NewRequest(http.MethodDelete, "/api/ai/config", nil)
	reqAliceDel.Header.Set("Authorization", "Bearer "+aliceToken)
	wAliceDel := httptest.NewRecorder()
	srv.handleAIConfig(wAliceDel, reqAliceDel)
	if wAliceDel.Code != http.StatusOK {
		t.Fatalf("Alice DELETE /api/ai/config failed: %d", wAliceDel.Code)
	}

	reqAliceGet4 := httptest.NewRequest(http.MethodGet, "/api/ai/config", nil)
	reqAliceGet4.Header.Set("Authorization", "Bearer "+aliceToken)
	wAliceGet4 := httptest.NewRecorder()
	srv.handleAIConfig(wAliceGet4, reqAliceGet4)
	var aliceCfg4 map[string]interface{}
	_ = json.Unmarshal(wAliceGet4.Body.Bytes(), &aliceCfg4)
	if aliceCfg4["is_custom"] != false || aliceCfg4["base_url"] != "" || aliceCfg4["api_key"] != "" {
		t.Errorf("Alice 删除专属配置后未成功恢复脱敏系统默认: %+v", aliceCfg4)
	}
}

// mockFlushRecorder 实现了 http.ResponseWriter 和 http.Flusher
type mockFlushRecorder struct {
	*httptest.ResponseRecorder
	flushed bool
}

func (m *mockFlushRecorder) Flush() {
	m.flushed = true
}

func TestSSEStreamer_HeartbeatAndWriteDeadline(t *testing.T) {
	// 1. 验证 mock 模式下的 header 注入与流式写入
	rec := &mockFlushRecorder{
		ResponseRecorder: httptest.NewRecorder(),
	}

	streamer, err := newSSEStreamer(rec)
	if err != nil {
		t.Fatalf("newSSEStreamer failed: %v", err)
	}

	// 验证 HTTP 头与防反代缓冲配置
	if rec.Header().Get("Content-Type") != "text/event-stream; charset=utf-8" {
		t.Errorf("Content-Type 异常: %s", rec.Header().Get("Content-Type"))
	}
	if rec.Header().Get("X-Accel-Buffering") != "no" {
		t.Errorf("X-Accel-Buffering 应为 no, 实际: %s", rec.Header().Get("X-Accel-Buffering"))
	}
	if rec.Header().Get("Cache-Control") != "no-cache, no-transform" {
		t.Errorf("Cache-Control 应为 no-cache, no-transform, 实际: %s", rec.Header().Get("Cache-Control"))
	}

	// 验证数据帧写入
	err = streamer.WriteData(map[string]string{"type": "chunk", "text": "hello-sse"})
	if err != nil {
		t.Fatalf("WriteData failed: %v", err)
	}
	if !strings.Contains(rec.Body.String(), "data: {\"text\":\"hello-sse\",\"type\":\"chunk\"}\n\n") {
		t.Errorf("数据帧输出格式不符合 SSE 规范: %s", rec.Body.String())
	}

	// 验证心跳帧写入
	err = streamer.WriteHeartbeat()
	if err != nil {
		t.Fatalf("WriteHeartbeat failed: %v", err)
	}
	if !strings.Contains(rec.Body.String(), ": keepalive\n\n") {
		t.Errorf("心跳注释帧未写入: %s", rec.Body.String())
	}

	// 2. 验证真实的 httptest.Server 环境中，ResponseController 抹除 WriteDeadline 正常运作并执行周期心跳
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s, err := newSSEStreamer(w)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		// 开启 20ms 快速心跳测试
		stop := s.StartHeartbeat(r.Context(), 25*time.Millisecond)
		defer stop()

		_ = s.WriteData(map[string]string{"type": "start"})
		time.Sleep(60 * time.Millisecond)
		_ = s.WriteData(map[string]string{"type": "done"})
	}))
	defer ts.Close()

	resp, err := http.Get(ts.URL)
	if err != nil {
		t.Fatalf("HTTP GET failed: %v", err)
	}
	defer resp.Body.Close()

	buf := new(bytes.Buffer)
	_, _ = buf.ReadFrom(resp.Body)
	respStr := buf.String()

	if !strings.Contains(respStr, "start") || !strings.Contains(respStr, "done") {
		t.Errorf("未捕获到完整的 SSE 数据流: %s", respStr)
	}
	if !strings.Contains(respStr, ": keepalive\n\n") {
		t.Errorf("心跳未能成功自动触发并输出到客户端流中: %s", respStr)
	}
}
