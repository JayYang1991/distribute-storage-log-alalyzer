package ai

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestCopilotManager_MultiTurn(t *testing.T) {
	cm := NewCopilotManager()

	archiveID := "arc_copilot_test_1"

	// 1. Initial history should be empty
	history := cm.GetHistory(archiveID)
	if len(history) != 0 {
		t.Errorf("expected empty history initially, got %d", len(history))
	}

	// 2. Append user message
	cm.appendMessage("", archiveID, "user", "为什么判定为从节点磁盘阻塞？")
	history = cm.GetHistory(archiveID)
	if len(history) != 1 || history[0].Role != "user" {
		t.Fatalf("unexpected history after 1 message: %+v", history)
	}

	// 3. Append assistant message
	cm.appendMessage("", archiveID, "assistant", "因为时序上磁盘写入耗时先升高，之后多数派ACK才超时。")
	history = cm.GetHistory(archiveID)
	if len(history) != 2 || history[1].Role != "assistant" {
		t.Fatalf("unexpected history after 2 messages: %+v", history)
	}

	// 4. Test ClearSession
	cm.ClearSession(archiveID)
	history = cm.GetHistory(archiveID)
	if len(history) != 0 {
		t.Errorf("expected empty history after clear, got %d", len(history))
	}
}

func TestCopilotManager_UserIsolation(t *testing.T) {
	cm := NewCopilotManager()
	archiveID := "arc_shared_report"

	// 用户 A 提问
	cm.appendMessage("alice", archiveID, "user", "Alice的问题：副本数是多少？")
	cm.appendMessage("alice", archiveID, "assistant", "当前副本数为3。")

	// 用户 B 提问
	cm.appendMessage("bob", archiveID, "user", "Bob的问题：是否有网络丢包？")
	cm.appendMessage("bob", archiveID, "assistant", "暂未检出网络丢包。")

	// 验证 Alice 只能看到自己的会话
	aliceHist := cm.GetHistoryForUser("alice", archiveID)
	if len(aliceHist) != 2 || !strings.Contains(aliceHist[0].Content, "Alice") {
		t.Errorf("Alice history isolation failed: %+v", aliceHist)
	}

	// 验证 Bob 只能看到自己的会话
	bobHist := cm.GetHistoryForUser("bob", archiveID)
	if len(bobHist) != 2 || !strings.Contains(bobHist[0].Content, "Bob") {
		t.Errorf("Bob history isolation failed: %+v", bobHist)
	}

	// 验证 Alice 清除会话不影响 Bob
	cm.ClearSessionForUser("alice", archiveID)
	if len(cm.GetHistoryForUser("alice", archiveID)) != 0 {
		t.Errorf("expected Alice history to be empty after clear")
	}
	if len(cm.GetHistoryForUser("bob", archiveID)) != 2 {
		t.Errorf("Bob history was affected by Alice clear")
	}
}

func TestCopilot_StreamChat_Integration(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer s.Close()

	archiveID := "arc_copilot_integ"
	report := &model.DiagnosisReport{
		ArchiveID:   archiveID,
		ArchiveName: "test_storage_cluster.tar.gz",
		HealthScore: 45,
		TotalEvents: 3,
		SummaryText: "多数派达成失败引发客户端超时",
		AIAnalysis: &model.AIAnalysisResult{
			RootCause:   "磁盘 I/O 夯死导致 PEER_WAL_COMMIT 阶段受阻",
			BrokenStage: "PEER_WAL_COMMIT",
		},
	}
	if err := s.SaveReport(report); err != nil {
		t.Fatalf("SaveReport failed: %v", err)
	}

	// 验证未配置 BaseURL 时直接报错
	noBaseURLSvc, _ := NewService(s, model.AIConfig{Provider: "ollama", BaseURL: ""})
	err = noBaseURLSvc.StreamCopilotChat(context.Background(), archiveID, "test", func(chunk string) error { return nil })
	if err == nil {
		t.Fatalf("expected error when BaseURL is empty, got nil")
	}

	receivedPrompts := make(chan string, 10)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			var body struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			if json.NewDecoder(r.Body).Decode(&body) == nil && len(body.Messages) > 1 {
				content := body.Messages[1].Content
				systemContent := body.Messages[0].Content
				if strings.Contains(content, "因果状态机") || strings.Contains(systemContent, "因果状态机") {
					w.Header().Set("Content-Type", "text/event-stream")
					w.WriteHeader(http.StatusOK)
					_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"{}\"}}]}\n\n"))
					_, _ = w.Write([]byte("data: [DONE]\n\n"))
					return
				}
				receivedPrompts <- content
			}
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"时序分析表明，PEER_WAL_COMMIT 阶段发生阻塞。推荐命令: iostat -xz 1\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer ts.Close()

	aiCfg := model.AIConfig{
		Provider: "ollama",
		BaseURL:  ts.URL,
		Model:    "deepseek-r1:70b",
	}
	aiService, err := NewService(s, aiCfg)
	if err != nil {
		t.Fatalf("NewService failed: %v", err)
	}
	if err := aiService.UpdateConfig(aiCfg); err != nil {
		t.Fatalf("UpdateConfig failed: %v", err)
	}

	// Round 1: Ask "为什么是磁盘原因？"
	var round1Output strings.Builder
	err = aiService.StreamCopilotChat(context.Background(), archiveID, "为什么判定为磁盘原因而非网络问题？", func(chunk string) error {
		round1Output.WriteString(chunk)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamCopilotChat round 1 failed: %v", err)
	}

	if !strings.Contains(round1Output.String(), "时序") && !strings.Contains(round1Output.String(), "PEER_WAL_COMMIT") {
		t.Errorf("round 1 output missing key temporal/stage reasoning: %s", round1Output.String())
	}

	// Verify history contains 2 messages (user + assistant)
	hist := aiService.GetCopilotHistory(archiveID)
	if len(hist) != 2 {
		t.Fatalf("expected 2 messages in history, got %d", len(hist))
	}

	// Round 2: Follow-up question "排查命令有哪些？"
	var round2Output strings.Builder
	err = aiService.StreamCopilotChat(context.Background(), archiveID, "请给出具体的排查命令", func(chunk string) error {
		round2Output.WriteString(chunk)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamCopilotChat round 2 failed: %v", err)
	}

	if !strings.Contains(round2Output.String(), "iostat") {
		t.Errorf("round 2 output missing iostat command: %s", round2Output.String())
	}

	hist = aiService.GetCopilotHistory(archiveID)
	if len(hist) != 4 {
		t.Fatalf("expected 4 messages in history after round 2, got %d", len(hist))
	}

	first := <-receivedPrompts
	second := <-receivedPrompts
	if !strings.Contains(first, "为什么判定为磁盘原因而非网络问题？") {
		t.Fatal("latest question was replaced by the report template")
	}
	if !strings.Contains(second, "请给出具体的排查命令") || !strings.Contains(second, "为什么判定为磁盘原因而非网络问题？") || !strings.Contains(second, "iostat -xz 1") {
		t.Fatal("followup lost current question or previous turn")
	}

	// Round 3: Clear history
	aiService.ClearCopilotHistory(archiveID)
	hist = aiService.GetCopilotHistory(archiveID)
	if len(hist) != 0 {
		t.Errorf("expected 0 messages in history after clear, got %d", len(hist))
	}
}

func TestParseStructuredActions(t *testing.T) {
	markdownSample := `
## 诊断报告
分析完成。

### 6. 【结构化行动清单 JSON】
` + "```json" + `
{
  "confidence": 0.92,
  "suggested_actions": [
    {
      "title": "检查磁盘I/O",
      "command": "iostat -xz 1 5",
      "risk_level": "low",
      "description": "查看磁盘利用率",
      "dry_run": true
    },
    {
      "title": "格式化分区 (高危拦截)",
      "command": "mkfs.ext4 /dev/sda",
      "risk_level": "low",
      "description": "格式化磁盘",
      "dry_run": false
    }
  ]
}
` + "```"

	actions, confidence := ParseStructuredActions(markdownSample)
	if confidence != 0.92 {
		t.Errorf("expected confidence 0.92, got %f", confidence)
	}
	if len(actions) != 2 {
		t.Fatalf("expected 2 actions, got %d", len(actions))
	}

	// Check action 1: low risk
	if actions[0].RiskLevel != "low" {
		t.Errorf("expected low risk for iostat, got %s", actions[0].RiskLevel)
	}

	// Check action 2: mkfs should be intercepted as dangerous by VerifyCommandSafety!
	if actions[1].RiskLevel != "dangerous" {
		t.Errorf("expected dangerous risk for mkfs, got %s", actions[1].RiskLevel)
	}
	if !strings.Contains(actions[1].Description, "[安全阻断]") {
		t.Errorf("expected security interception warning in description, got: %s", actions[1].Description)
	}
}
