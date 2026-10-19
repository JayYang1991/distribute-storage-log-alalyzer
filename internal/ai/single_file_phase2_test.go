package ai

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

// TestPreLLMGuard_ZeroNetworkCall 当上下文预算无法容纳时，在发起任何网络调用前拦截并返回 typed error
func TestPreLLMGuard_ZeroNetworkCall(t *testing.T) {
	var networkCalls int32
	server := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&networkCalls, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hello\"}}]}\n\ndata: [DONE]\n\n")
	}))
	defer server.Close()

	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "test.log")
	_ = os.WriteFile(logPath, []byte("2026-10-17 10:00:00.000 ERROR [osd.0] disk io hung error occurred\n"), 0644)

	// 注册一个超小 ContextWindow 的模型 (如 300 tokens)
	tokenMgr := GetDefaultTokenSpecManager()
	tokenMgr.RegisterOrUpdateSpec(ModelSpec{
		ModelName:       "tiny-model",
		ContextWindow:   300,
		MaxOutputTokens: 100,
	})

	cfg := model.AIConfig{
		Provider: "openai",
		BaseURL:  server.URL,
		Model:    "tiny-model",
	}

	svc := &Service{
		cfg:       cfg,
		client:    NewClient(cfg),
		assembler: NewContextAssembler(AssemblerOptions{}),
		cacheMgr:  NewSingleFileAICacheManager(nil),
	}

	ctx := context.Background()
	opts := model.SingleFileAIScanOptions{
		BypassCache: true,
	}

	_, err := svc.StreamAnalyzeSingleFileWithOptions(ctx, "testuser", logPath, "test.log", []string{"ERROR"}, opts, SingleFileAICallbacks{})
	if err == nil {
		t.Fatalf("expected Pre-LLM Guard error, got nil")
	}

	if !errors.Is(err, ErrModelContextExceeded) {
		t.Errorf("expected ErrModelContextExceeded sentinel match, got %v", err)
	}

	var budgetErr *ModelContextExceededError
	if !errors.As(err, &budgetErr) {
		t.Errorf("expected *ModelContextExceededError typed error, got %T", err)
	} else {
		if budgetErr.ContextWindow != 300 {
			t.Errorf("expected ContextWindow=300, got %d", budgetErr.ContextWindow)
		}
		if budgetErr.TotalEstimated <= budgetErr.ContextWindow {
			t.Errorf("expected TotalEstimated > ContextWindow, got total=%d, win=%d", budgetErr.TotalEstimated, budgetErr.ContextWindow)
		}
	}

	calls := atomic.LoadInt32(&networkCalls)
	if calls != 0 {
		t.Fatalf("expected 0 upstream network calls, but got %d calls made before budget guard", calls)
	}
}

// TestPreCancelledContext_ReturnsPromptly 传入已取消的上下文，扫描与推演立即退出，不得继续执行
func TestPreCancelledContext_ReturnsPromptly(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "test.log")
	_ = os.WriteFile(logPath, []byte("2026-10-17 10:00:00.000 ERROR [osd.0] error event\n"), 0644)

	cfg := model.AIConfig{
		Provider: "openai",
		BaseURL:  "http://127.0.0.1:9999",
		Model:    "deepseek-r1:70b",
	}
	svc := &Service{
		cfg:       cfg,
		client:    NewClient(cfg),
		assembler: NewContextAssembler(AssemblerOptions{}),
		cacheMgr:  NewSingleFileAICacheManager(nil),
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := svc.StreamAnalyzeSingleFileWithOptions(ctx, "testuser", logPath, "test.log", []string{"ERROR"}, model.SingleFileAIScanOptions{BypassCache: true}, SingleFileAICallbacks{})
	if err == nil {
		t.Fatalf("expected context cancellation error, got nil")
	}
	if !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "context canceled") {
		t.Errorf("expected context canceled error, got %v", err)
	}
}

// TestTwoLevelCache_IsolationAndPolicy 验证两级缓存 Key 隔离性、容量控制与仅完成状态入库
func TestTwoLevelCache_IsolationAndPolicy(t *testing.T) {
	cm := NewSingleFileAICacheManager(nil)
	cm.maxItems = 3
	cm.maxBytes = 4096

	k1 := GenerateInferenceCacheKey("scan1", "userA", "openai", "http://api.openai.com", "gpt-4o", "0.35", 4096, "k1", "v2", false, 0)
	k2 := GenerateInferenceCacheKey("scan1", "userB", "openai", "http://api.openai.com", "gpt-4o", "0.35", 4096, "k1", "v2", false, 0)
	k3 := GenerateInferenceCacheKey("scan1", "userA", "deepseek", "http://api.deepseek.com", "deepseek-chat", "0.35", 4096, "k1", "v2", false, 0)
	k4 := GenerateInferenceCacheKey("scan1", "userA", "openai", "http://api.openai.com", "gpt-4o", "0.35", 4096, "k2", "v2", false, 0)

	if k1 == k2 {
		t.Errorf("expected different keys for different users")
	}
	if k1 == k3 {
		t.Errorf("expected different keys for different providers/models")
	}
	if k1 == k4 {
		t.Errorf("expected different keys for different knowledge versions")
	}

	errPartial := cm.Put(&model.SingleFileAICachedRecord{
		CacheKey: "key_partial",
		Status:   "partial",
	})
	if errPartial == nil {
		t.Errorf("expected error caching partial record")
	}
	if _, hit := cm.Get("key_partial"); hit {
		t.Errorf("partial record must not be admitted to cache")
	}

	_ = cm.Put(&model.SingleFileAICachedRecord{
		CacheKey:     "rec1",
		Status:       "completed",
		FinalContent: "result 1",
	})
	_ = cm.Put(&model.SingleFileAICachedRecord{
		CacheKey:     "rec2",
		Status:       "completed",
		FinalContent: "result 2",
	})
	_ = cm.Put(&model.SingleFileAICachedRecord{
		CacheKey:     "rec3",
		Status:       "completed",
		FinalContent: "result 3",
	})
	_ = cm.Put(&model.SingleFileAICachedRecord{
		CacheKey:     "rec4",
		Status:       "completed",
		FinalContent: "result 4",
	})

	if len(cm.l1) > 3 {
		t.Errorf("L1 items exceeded maxItems 3, got %d", len(cm.l1))
	}

	scanKey := GenerateScanCacheKey("arc1", "userA", "osd.log", "v1", []string{"ERROR"}, model.SingleFileAIScanOptions{}, "rule1")
	cm.PutScanArtifact(&SingleFileScanArtifact{
		ScanKey:     scanKey,
		ArchiveID:   "arc1",
		FilePath:    "osd.log",
		FileVersion: "v1",
		RuleVersion: "rule1",
		Stats:       model.SingleFileAIScanStats{TotalClusters: 10},
		Events:      []SingleFileEvent{{LineNumber: 10, Content: "err"}},
	})

	artifact, hit := cm.GetScanArtifact(scanKey)
	if !hit || artifact == nil {
		t.Fatalf("expected scan artifact hit")
	}
	if artifact.Stats.TotalClusters != 10 {
		t.Errorf("expected TotalClusters=10 in cached artifact, got %d", artifact.Stats.TotalClusters)
	}
}

// TestStreamChatOutcome_TruncatedEOF 验证上游数据流无 [DONE] 且异常 EOF 时，标记为 partial 并保留部分输出
func TestStreamChatOutcome_TruncatedEOF(t *testing.T) {
	server := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Chunk 1 \"}}]}\n\n")
		w.(http.Flusher).Flush()
		_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Chunk 2 truncated\"}}]}\n\n")
		w.(http.Flusher).Flush()
	}))
	defer server.Close()

	client := NewClient(model.AIConfig{
		Provider: "openai",
		BaseURL:  server.URL,
		Model:    "deepseek-r1:70b",
	})

	var collected strings.Builder
	outcome, err := client.StreamChatWithOutcome(context.Background(), "test", AssemblyResult{}, func(chunk string) error {
		collected.WriteString(chunk)
		return nil
	})

	if err != nil {
		t.Fatalf("unexpected hard error on truncated EOF: %v", err)
	}
	if outcome == nil {
		t.Fatalf("expected non-nil outcome")
	}
	if outcome.Completed {
		t.Errorf("expected outcome.Completed=false on truncated EOF")
	}
	if outcome.Status != "partial" {
		t.Errorf("expected outcome.Status=partial, got %s", outcome.Status)
	}
	if outcome.FinishReason != "eof_without_done" {
		t.Errorf("expected FinishReason=eof_without_done, got %s", outcome.FinishReason)
	}
	if !strings.Contains(outcome.Output, "Chunk 2 truncated") {
		t.Errorf("expected partial content preserved, got %q", outcome.Output)
	}
}

// TestStreamChatOutcome_WriterCallbackError 验证客户端流写入中断时，立即停止读取并标记 client_abort
func TestStreamChatOutcome_WriterCallbackError(t *testing.T) {
	server := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		for i := 0; i < 10; i++ {
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"data %d \"}}]}\n\n", i)
			w.(http.Flusher).Flush()
			time.Sleep(10 * time.Millisecond)
		}
		_, _ = fmt.Fprintf(w, "data: [DONE]\n\n")
	}))
	defer server.Close()

	client := NewClient(model.AIConfig{
		Provider: "openai",
		BaseURL:  server.URL,
		Model:    "deepseek-r1:70b",
	})

	callCount := 0
	expectedErr := errors.New("client connection closed")
	outcome, err := client.StreamChatWithOutcome(context.Background(), "test", AssemblyResult{}, func(chunk string) error {
		callCount++
		if callCount >= 2 {
			return expectedErr
		}
		return nil
	})

	if !errors.Is(err, expectedErr) {
		t.Errorf("expected writer callback error propagated, got %v", err)
	}
	if outcome == nil {
		t.Fatalf("expected non-nil outcome")
	}
	if outcome.Completed {
		t.Errorf("expected outcome.Completed=false on client abort")
	}
	if outcome.FinishReason != "client_abort" {
		t.Errorf("expected FinishReason=client_abort, got %s", outcome.FinishReason)
	}
}

// TestStreamChatOutcome_UsageAccumulation 验证跨轮断点续写时 Usage 正确 request-local 累加
func TestStreamChatOutcome_UsageAccumulation(t *testing.T) {
	rounds := 0
	server := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		rounds++
		if rounds == 1 {
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"first part...\"},\"finish_reason\":\"length\"}],\"usage\":{\"prompt_tokens\":100,\"completion_tokens\":50,\"total_tokens\":150}}\n\n")
			_, _ = fmt.Fprintf(w, "data: [DONE]\n\n")
		} else {
			_, _ = fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"second part completed.\"},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":160,\"completion_tokens\":40,\"total_tokens\":200}}\n\n")
			_, _ = fmt.Fprintf(w, "data: [DONE]\n\n")
		}
	}))
	defer server.Close()

	client := NewClient(model.AIConfig{
		Provider: "openai",
		BaseURL:  server.URL,
		Model:    "deepseek-r1:70b",
	})

	outcome, err := client.StreamChatWithOutcome(context.Background(), "test", AssemblyResult{}, func(chunk string) error {
		return nil
	})

	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if outcome.ContinuationCount != 1 {
		t.Errorf("expected 1 continuation, got %d", outcome.ContinuationCount)
	}
	if outcome.Usage.CompletionTokens != 90 {
		t.Errorf("expected accumulated completion tokens 90, got %d", outcome.Usage.CompletionTokens)
	}
	if outcome.Usage.TotalTokens != 350 {
		t.Errorf("expected accumulated total tokens 350, got %d", outcome.Usage.TotalTokens)
	}
}

// TestCitationVerifier_TruncatedMultilineStack 验证大于 25 行堆栈折叠截断后，引用被省略区间坚决判定为未验证
func TestCitationVerifier_TruncatedMultilineStack(t *testing.T) {
	events := []SingleFileEvent{
		{
			EvidenceID:        "ev_stack_1",
			LineNumber:        50,
			LastLine:          170, // 跨越 120 行
			Level:             "ERROR",
			Content:           "kernel panic: fatal exception in interrupt\n[<ffffffff81001234>] func_01+0x10\n[<ffffffff81001235>] func_02+0x20",
			Template:          "kernel panic: fatal exception in interrupt",
			IsStackTruncated:  true,
			CapturedLineCount: 25,
			SampleEndLine:     75, // 仅实际认证 L50 到 L75
		},
	}

	stats := &model.SingleFileAIScanStats{
		TotalLinesScanned: 500,
		TotalClusters:     1,
	}

	// 1. 模型引用捕获范围内的行号 L52：有效
	textValid := "在 [出处: L52] 处发生了内核严重异常 func_01"
	_, repValid := VerifyAndAnnotateCitations(textValid, stats, events, nil)
	if repValid == nil || len(repValid.Details) == 0 {
		t.Fatalf("expected citation parsed")
	}
	if !repValid.Details[0].IsValid {
		t.Errorf("expected citation in captured prefix L52 to be valid, reason: %s", repValid.Details[0].Reason)
	}

	// 2. 模型引用被截断省略的中间行号 L100：坚决判定为未验证，并给出堆栈截断警示
	textTrunc := "在 [出处: L100] 处堆栈展开到深层驱动模块"
	_, repTrunc := VerifyAndAnnotateCitations(textTrunc, stats, events, nil)
	if repTrunc == nil || len(repTrunc.Details) == 0 {
		t.Fatalf("expected citation parsed")
	}
	if repTrunc.Details[0].IsValid {
		t.Errorf("citation in truncated omitted stack portion (L100) must NOT be valid!")
	}
	foundTruncWarning := false
	for _, w := range repTrunc.Warnings {
		if strings.Contains(w, "省略区间") || strings.Contains(w, "折叠省略") || strings.Contains(w, "截断省略") || strings.Contains(w, "未捕获") {
			foundTruncWarning = true
			break
		}
	}
	if !foundTruncWarning {
		t.Errorf("expected stack truncation warning for L100 citation, got warnings: %v", repTrunc.Warnings)
	}

	// 3. 验证 [证据: ev_stack_1] 形式确定性映射
	textEvidenceID := "诊断依据为 [证据: ev_stack_1] 所示的硬件中断异常"
	annotated, repEvID := VerifyAndAnnotateCitations(textEvidenceID, stats, events, nil)
	if repEvID == nil || len(repEvID.Details) == 0 {
		t.Fatalf("expected evidence ID citation parsed")
	}
	if !repEvID.Details[0].IsValid {
		t.Errorf("expected evidence ID citation valid, reason: %s", repEvID.Details[0].Reason)
	}
	if !strings.Contains(annotated, "L50-L75") {
		t.Errorf("expected annotated evidence ID to map deterministically to captured span L50-L75, got: %s", annotated)
	}
}

// TestCitationVerifier_ZeroCitationsNotAssessed 验证零引用时判定为 not_assessed 而非百分百确诊真实
func TestCitationVerifier_ZeroCitationsNotAssessed(t *testing.T) {
	events := []SingleFileEvent{
		{
			EvidenceID: "ev_1",
			LineNumber: 10,
			Level:      "ERROR",
			Content:    "disk timeout error",
		},
	}
	stats := &model.SingleFileAIScanStats{TotalLinesScanned: 100, TotalClusters: 1}

	textNoCitation := "这是一个没有任何证据引用的主观推测推演报告。"
	_, rep := VerifyAndAnnotateCitations(textNoCitation, stats, events, nil)
	if rep == nil {
		t.Fatalf("expected non-nil report")
	}
	if rep.TotalCitations != 0 {
		t.Errorf("expected 0 citations, got %d", rep.TotalCitations)
	}
	if rep.AssessmentStatus != "not_assessed" {
		t.Errorf("expected AssessmentStatus=not_assessed for zero citations, got %s", rep.AssessmentStatus)
	}
	if rep.AccuracyRate > 0 {
		t.Errorf("accuracy rate should be 0 for zero citations, got %f", rep.AccuracyRate)
	}
}
