package manager

import (
	"encoding/json"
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

func TestCopilot_UnificationAndExport(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "copilot_unification_test_*")
	if err != nil {
		t.Fatalf("创建临时目录失败: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	// 模拟外部大模型 Server
	mockLLM := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"排查结论：经时序推演，确认为磁盘 I/O 阻塞导致心跳租约丢失 (osd.0#L120)。\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer mockLLM.Close()

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	cfg.AI = model.AIConfig{
		Enabled:    true,
		Provider:   "mock",
		BaseURL:    mockLLM.URL,
		Model:      "deepseek-r1",
		MaxTokens:  2048,
		TimeoutSec: 10,
	}

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore 失败: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	testToken := "test-admin-token-export-123"
	srv.sessions.Store(testToken, "admin")
	_ = st.SaveUser(&model.User{
		Username: "admin",
		Role:     model.RoleAdmin,
		Status:   "active",
	})

	archID := "arc_unification_test_1"
	report := &model.DiagnosisReport{
		ArchiveID:   archID,
		ArchiveName: "ceph-cluster-crash-202610.tar.gz",
		HealthScore: 68,
		TotalEvents: 15,
		SummaryText: "集群核心节点出现多数派仲裁丢失与读写挂起",
		AIAnalysis: &model.AIAnalysisResult{
			RootCause:   "磁盘 I/O 严重堆积导致从节点写入悬挂",
			BrokenStage: "WRITE_DATA_FLOW: PEER_WAL_COMMIT",
			Confidence:  0.88,
			SuggestedActions: []model.SuggestedAction{
				{
					Title:       "检查 NVMe 盘队列深度",
					Command:     "iostat -xz 1 10",
					RiskLevel:   "low",
					Description: "观测 await 与 util 是否持续 100%",
				},
			},
		},
	}
	if err := st.SaveReport(report); err != nil {
		t.Fatalf("保存诊断报告失败: %v", err)
	}

	// 1. 测试全量归档 Copilot 追问: /api/reports/ai-copilot/stream (验证瀑布流水池与统一架构)
	reqCopilot := httptest.NewRequest(http.MethodGet, "/api/reports/ai-copilot/stream?archive_id="+archID+"&message=为什么判定为从节点故障？&token="+testToken, nil)
	wCopilot := httptest.NewRecorder()
	srv.handleAICopilotStream(wCopilot, reqCopilot)

	if wCopilot.Code != http.StatusOK {
		t.Fatalf("handleAICopilotStream 失败: code=%d, body=%s", wCopilot.Code, wCopilot.Body.String())
	}
	if !strings.Contains(wCopilot.Body.String(), "data: ") {
		t.Errorf("Copilot SSE 未返回有效 data: 流式输出")
	}

	// 等待后台异步提取滚雪球物理锚点
	time.Sleep(50 * time.Millisecond)

	// 2. 测试单文件 Copilot GET 读取会话接口: /api/reports/ai-stream-file/chat
	reqGetChat := httptest.NewRequest(http.MethodGet, "/api/reports/ai-stream-file/chat?archive_id="+archID+"&file_path=osd.0.log&token="+testToken, nil)
	wGetChat := httptest.NewRecorder()
	srv.handleAISingleFileChat(wGetChat, reqGetChat)
	if wGetChat.Code != http.StatusOK {
		t.Fatalf("handleAISingleFileChat GET 失败: code=%d", wGetChat.Code)
	}

	var chatGetRes struct {
		Success        bool                  `json:"success"`
		Turns          []model.AICopilotTurn `json:"turns"`
		RollingSummary string                `json:"rolling_summary"`
	}
	if err := json.Unmarshal(wGetChat.Body.Bytes(), &chatGetRes); err != nil {
		t.Fatalf("解析 chat GET 响应失败: %v", err)
	}
	if !chatGetRes.Success {
		t.Errorf("expected success true in chat GET")
	}

	// 3. 测试复盘报告导出: /api/reports/ai-copilot/export (验证包含【故障排查复盘摘要卡片】)
	reqExportMD := httptest.NewRequest(http.MethodGet, "/api/reports/ai-copilot/export?archive_id="+archID+"&token="+testToken, nil)
	wExportMD := httptest.NewRecorder()
	srv.handleAICopilotExport(wExportMD, reqExportMD)

	if wExportMD.Code != http.StatusOK {
		t.Fatalf("handleAICopilotExport 失败: code=%d, body=%s", wExportMD.Code, wExportMD.Body.String())
	}

	mdBody := wExportMD.Body.String()
	// 验证开头必须包含【故障排查复盘摘要卡片】
	if !strings.Contains(mdBody, "【故障排查复盘摘要卡片】") {
		t.Errorf("导出的 Markdown 缺少【故障排查复盘摘要卡片】: %s", mdBody)
	}
	if !strings.Contains(mdBody, "历史 AI 根因推测 (RCA，需核验)") {
		t.Errorf("导出的 Markdown 缺少根因字段: %s", mdBody)
	}
	if !strings.Contains(mdBody, "受阻核心业务流程") {
		t.Errorf("导出的 Markdown 缺少受阻流程阶段: %s", mdBody)
	}
	if !strings.Contains(mdBody, "【详细排障交互与推演流 (Turn-by-Turn)】") {
		t.Errorf("导出的 Markdown 缺少 Turn-by-Turn 问答流: %s", mdBody)
	}
	if !strings.Contains(mdBody, "【推荐执行的 CLI 处置与恢复建议】") {
		t.Errorf("导出的 Markdown 缺少建议命令章节: %s", mdBody)
	}

	// 4. 测试以 JSON 格式导出复盘报告
	reqExportJSON := httptest.NewRequest(http.MethodGet, "/api/reports/ai-copilot/export?archive_id="+archID+"&format=json&token="+testToken, nil)
	wExportJSON := httptest.NewRecorder()
	srv.handleAICopilotExport(wExportJSON, reqExportJSON)

	if wExportJSON.Code != http.StatusOK {
		t.Fatalf("handleAICopilotExport JSON 格式失败: code=%d", wExportJSON.Code)
	}
	var jsonExportRes struct {
		Success  bool   `json:"success"`
		Markdown string `json:"markdown"`
	}
	if err := json.Unmarshal(wExportJSON.Body.Bytes(), &jsonExportRes); err != nil || !jsonExportRes.Success || jsonExportRes.Markdown == "" {
		t.Errorf("JSON 格式导出解析失败: %v, body: %s", err, wExportJSON.Body.String())
	}
}
