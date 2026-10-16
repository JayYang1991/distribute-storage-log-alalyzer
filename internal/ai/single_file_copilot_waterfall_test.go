package ai

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestSingleFileChat_WaterfallBudgetAndTurnAtomicity(t *testing.T) {
	var receivedPrompt string

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		receivedPrompt = string(body)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"已收到并分析完成\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer ts.Close()

	cfg := model.AIConfig{
		BaseURL:    ts.URL,
		Model:      "deepseek-r1", // 64K context
		MaxTokens:  2048,
		TimeoutSec: 10,
	}

	client := NewClient(cfg)
	copilotMgr := NewCopilotManager()
	svc := &Service{
		cfg:    cfg,
		client: client,
		copilot: copilotMgr,
	}

	// 构造 10 轮较长的问答历史
	history := make([]model.AICopilotMessage, 0)
	for i := 1; i <= 10; i++ {
		history = append(history, model.AICopilotMessage{
			Role:    "user",
			Content: fmt.Sprintf("追问第 %d 轮: 请详述 osd.%d 的写入延迟与锁竞争机理，日志包含了大量细节", i, i),
		})
		history = append(history, model.AICopilotMessage{
			Role:    "assistant",
			Content: fmt.Sprintf("解答第 %d 轮: 经分析 osd.%d 在时间点产生的写悬挂属于 NVMe 控制器队列堆积 (osd.%d#L%d)。", i, i, i, i*100),
		})
	}

	req := model.SingleFileAIChatRequest{
		ArchiveID:      "arc_waterfall_test",
		FilePath:       "ceph-osd.0.log",
		Question:       "基于以上所有排查，给出最终定论与恢复方案",
		History:        history,
		ContextSummary: "单文件初始诊断: 确诊存储节点从副本落盘延迟高，集群处于 WARN 状态。",
	}

	var chunks []string
	err := svc.StreamSingleFileChat(context.Background(), "admin", req, func(chunk string) error {
		chunks = append(chunks, chunk)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamSingleFileChat failed: %v", err)
	}

	if len(chunks) == 0 || chunks[0] != "已收到并分析完成" {
		t.Errorf("unexpected output chunks: %+v", chunks)
	}

	// 验证接收到的 Prompt 中保持了 Turn 原子性 (User 与 Assistant 成对存在)
	userCount := strings.Count(receivedPrompt, "**运维工程师**:")
	aiCount := strings.Count(receivedPrompt, "**AI专家助手**:")
	// userCount 会比 aiCount 多 1，因为包含了"### 运维工程师当前最新追问"中的最新问题
	if userCount < 2 || aiCount < 1 {
		t.Errorf("expected historical turns in prompt, got userCount=%d, aiCount=%d", userCount, aiCount)
	}

	// 验证接收到的 Prompt 包含防幻觉与排查命令四大铁律
	if !strings.Contains(receivedPrompt, "【回答规范与排查命令四大铁律】") {
		t.Errorf("expected Command Defense guidelines in prompt, but not found")
	}
	if !strings.Contains(receivedPrompt, "严禁凭空臆造虚构 CLI") {
		t.Errorf("expected No Imaginary CLI rule in prompt, but not found")
	}
	if !strings.Contains(receivedPrompt, "强制使用标准占位符") {
		t.Errorf("expected Placeholder rule in prompt, but not found")
	}

	// 验证 Session 中记录了最新这一轮 Turn
	turns := copilotMgr.GetFileTurns("admin", "arc_waterfall_test", "ceph-osd.0.log")
	if len(turns) != 1 {
		t.Errorf("expected 1 turn appended to session, got %d", len(turns))
	}
}

func TestSingleFileChat_400SelfHealing(t *testing.T) {
	var callCount int32

	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cnt := atomic.AddInt32(&callCount, 1)
		if cnt == 1 {
			// 第一次调用，模拟外部大模型返回 400 Context Length Exceeded
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":{"message":"This model's maximum context length is 4096 tokens. However, your messages resulted in 5210 tokens."}}`))
			return
		}
		// 第二次自愈重试调用，返回正常 SSE 响应
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"自愈重试分析成功\"}}]}\n\ndata: [DONE]\n\n"))
	}))
	defer ts.Close()

	cfg := model.AIConfig{
		BaseURL:    ts.URL,
		Model:      "test-custom-small-model",
		MaxTokens:  1024,
		TimeoutSec: 10,
	}

	client := NewClient(cfg)
	copilotMgr := NewCopilotManager()
	svc := &Service{
		cfg:    cfg,
		client: client,
		copilot: copilotMgr,
	}

	// 构造 6 轮历史
	history := make([]model.AICopilotMessage, 0)
	for i := 1; i <= 6; i++ {
		history = append(history, model.AICopilotMessage{
			Role:    "user",
			Content: fmt.Sprintf("追问 %d: 请分析超长日志细节", i),
		})
		history = append(history, model.AICopilotMessage{
			Role:    "assistant",
			Content: fmt.Sprintf("解答 %d: 日志异常数据超长细节 (osd.%d#L%d)", i, i, i*50),
		})
	}

	req := model.SingleFileAIChatRequest{
		ArchiveID:      "arc_healing_test",
		FilePath:       "ceph-osd.2.log",
		Question:       "为什么继续超时？",
		History:        history,
		ContextSummary: "单文件初始推演报告内容摘要...",
	}

	var output strings.Builder
	err := svc.StreamSingleFileChat(context.Background(), "admin", req, func(chunk string) error {
		output.WriteString(chunk)
		return nil
	})
	if err != nil {
		t.Fatalf("StreamSingleFileChat expected self-healing success, got error: %v", err)
	}

	finalText := output.String()
	// 验证捕获了自愈前缀提示
	if !strings.Contains(finalText, "上下文自愈提示") {
		t.Errorf("expected self-healing banner in output, got: %s", finalText)
	}
	// 验证第二轮正常回答包含在输出中
	if !strings.Contains(finalText, "自愈重试分析成功") {
		t.Errorf("expected success message in output, got: %s", finalText)
	}

	// 验证一共发生了 2 次 HTTP 调用 (1次失败触发400 + 1次自愈重试成功)
	if atomic.LoadInt32(&callCount) != 2 {
		t.Errorf("expected exactly 2 LLM calls, got %d", atomic.LoadInt32(&callCount))
	}

	// 验证自学习到了 4096 上限
	learnedSpec := GetDefaultTokenSpecManager().GetModelSpec("test-custom-small-model")
	if learnedLimit := learnedSpec.ContextWindow; learnedLimit != 4096 {
		t.Errorf("expected learned limit 4096, got %d", learnedLimit)
	}
}
