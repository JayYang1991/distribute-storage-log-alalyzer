package ai

import (
	"context"
	"encoding/json"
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

// TestService_AgentMode_BlockerRegressions 验证 Service Agent 模式下 Blocker 1 & Blocker 5 的行为回归
func TestService_AgentMode_BlockerRegressions(t *testing.T) {
	// 创建测试归档目录结构与日志
	tmpDir := t.TempDir()
	osd0Dir := filepath.Join(tmpDir, "osd.0")
	_ = os.MkdirAll(osd0Dir, 0755)
	logFile := filepath.Join(osd0Dir, "osd.0.log")
	_ = os.WriteFile(logFile, []byte("2026-10-17 10:00:00.000 [ERROR] disk I/O timeout on /dev/sdb\n2026-10-17 10:00:05.000 [WARN] slow request detected\n"), 0644)

	osd1Dir := filepath.Join(tmpDir, "osd.1")
	_ = os.MkdirAll(osd1Dir, 0755)
	_ = os.WriteFile(filepath.Join(osd1Dir, "osd.1.log"), []byte("2026-10-17 10:00:02.000 [ERROR] peer osd.0 heartbeat dead\n"), 0644)

	t.Run("Cancel_PreservesUsageAndStatus_NoCache", func(t *testing.T) {
		var reqCount int32
		ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&reqCount, 1)
			w.Header().Set("Content-Type", "text/event-stream")
			payload1 := map[string]interface{}{
				"choices": []map[string]interface{}{
					{"delta": map[string]string{"content": "Thought: analyzing root cause\n### 根因诊断初稿\n发现核心死锁异常 [出处: osd.0.log#L1]\n"}},
				},
				"usage": map[string]interface{}{
					"prompt_tokens":     180,
					"completion_tokens": 45,
					"total_tokens":      225,
				},
			}
			data1, _ := json.Marshal(payload1)
			_, _ = w.Write([]byte("data: " + string(data1) + "\n\n"))
			w.(http.Flusher).Flush()

			// 稍作停顿等待调用方 cancel
			time.Sleep(50 * time.Millisecond)

			payload2 := map[string]interface{}{
				"choices": []map[string]interface{}{
					{"delta": map[string]string{"content": "后续分析文本..."}},
				},
			}
			data2, _ := json.Marshal(payload2)
			_, _ = w.Write([]byte("data: " + string(data2) + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer ts.Close()

		cfg := model.AIConfig{
			Provider:   "openai",
			BaseURL:    ts.URL,
			Model:      "gpt-4o",
			TimeoutSec: 10,
		}
		cacheMgr := NewSingleFileAICacheManager(nil)
		svc := &Service{
			cfg:       cfg,
			client:    NewClient(cfg),
			assembler: NewContextAssembler(AssemblerOptions{}),
			cacheMgr:  cacheMgr,
		}

		ctx, cancel := context.WithCancel(context.Background())
		cbs := SingleFileAICallbacks{
			OnChunk: func(chunk string) error {
				if strings.Contains(chunk, "发现核心死锁异常") {
					cancel()
				}
				return nil
			},
		}

		opts := model.SingleFileAIScanOptions{
			EnableAgentHops: true,
			MaxHops:         2,
			FileVersion:     "v1",
		}

		res, err := svc.StreamAnalyzeSingleFileWithOptions(ctx, "testuser", logFile, "osd.0/osd.0.log", []string{"ERROR"}, opts, cbs)
		if err == nil {
			t.Fatalf("expected error on context cancellation, got nil")
		}
		if !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "context canceled") {
			t.Errorf("expected context.Canceled, got: %v", err)
		}
		if res == nil {
			t.Fatalf("expected non-nil res returning accumulated traces/usage on cancel")
		}
		if res.Status != "cancelled" {
			t.Errorf("expected res.Status=cancelled, got %s", res.Status)
		}
		if res.AIAnalysis == nil || res.AIAnalysis.Status != "cancelled" {
			t.Fatalf("expected res.AIAnalysis.Status=cancelled")
		}

		// 断言精确保留的中断文本与标记
		if !strings.Contains(res.FinalContent, "发现核心死锁异常") {
			t.Errorf("expected preserved streamed text in FinalContent, got: %s", res.FinalContent)
		}
		if !strings.Contains(res.AIAnalysis.RawMarkdown, "发现核心死锁异常") {
			t.Errorf("expected preserved streamed text in RawMarkdown, got: %s", res.AIAnalysis.RawMarkdown)
		}

		// 断言精确 usage (非估算)
		if res.AIAnalysis.PromptTokens != 180 {
			t.Errorf("expected exact PromptTokens=180, got %d", res.AIAnalysis.PromptTokens)
		}
		if res.AIAnalysis.CompletionTokens != 45 {
			t.Errorf("expected exact CompletionTokens=45, got %d", res.AIAnalysis.CompletionTokens)
		}
		if res.AIAnalysis.UsageEstimated {
			t.Errorf("expected UsageEstimated=false for real upstream usage")
		}

		// 严格验证未写入缓存 (包括检查真实缓存 Key 与实际 map 为空)
		cacheKey := svc.BuildInferenceCacheIdentity("testuser", "", "osd.0/osd.0.log", "v1", []string{"ERROR"}, opts)
		if rec, hit := cacheMgr.Get(cacheKey); hit || rec != nil {
			t.Errorf("cancelled execution must NOT be admitted to cache")
		}
		if len(cacheMgr.l1) != 0 {
			t.Errorf("expected empty L1 cache map on cancel, got %d entries", len(cacheMgr.l1))
		}
	})

	t.Run("MidSynthesisCancel_PreservesText", func(t *testing.T) {
		var round int32
		ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
			curRound := atomic.AddInt32(&round, 1)
			w.Header().Set("Content-Type", "text/event-stream")
			if curRound == 1 {
				// 第一轮：触发工具下钻
				reply := "Thought: need drill down\nAction: QueryPeerLog\nAction Input: {\"target\": \"osd.1\"}\n"
				payload := map[string]interface{}{
					"choices": []map[string]interface{}{
						{"delta": map[string]string{"content": reply}},
					},
					"usage": map[string]interface{}{"prompt_tokens": 80, "completion_tokens": 30, "total_tokens": 110},
				}
				data, _ := json.Marshal(payload)
				_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
			} else {
				// 第二轮 (终局综合推演)：流式输出部分诊断报告后被取消
				chunk1 := "### 🎯 深度推演最终结论报告\n经跨节点核验，确诊为内存页死锁故障。\n"
				payload := map[string]interface{}{
					"choices": []map[string]interface{}{
						{"delta": map[string]string{"content": chunk1}},
					},
					"usage": map[string]interface{}{"prompt_tokens": 150, "completion_tokens": 50, "total_tokens": 200},
				}
				data, _ := json.Marshal(payload)
				_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
				w.(http.Flusher).Flush()
				time.Sleep(50 * time.Millisecond)
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
			}
		}))
		defer ts.Close()

		cfg := model.AIConfig{
			Provider:   "openai",
			BaseURL:    ts.URL,
			Model:      "gpt-4o",
			TimeoutSec: 10,
		}
		cacheMgr := NewSingleFileAICacheManager(nil)
		svc := &Service{
			cfg:       cfg,
			client:    NewClient(cfg),
			assembler: NewContextAssembler(AssemblerOptions{}),
			cacheMgr:  cacheMgr,
		}

		ctx, cancel := context.WithCancel(context.Background())
		cbs := SingleFileAICallbacks{
			OnChunk: func(chunk string) error {
				if strings.Contains(chunk, "确诊为内存页死锁故障") {
					cancel()
				}
				return nil
			},
		}

		opts := model.SingleFileAIScanOptions{
			EnableAgentHops: true,
			MaxHops:         1,
			FileVersion:     "v1",
		}

		res, err := svc.StreamAnalyzeSingleFileWithOptions(ctx, "testuser", logFile, "osd.0/osd.0.log", []string{"ERROR"}, opts, cbs)
		if err == nil {
			t.Fatalf("expected error on mid-synthesis cancel, got nil")
		}
		if !errors.Is(err, context.Canceled) && !strings.Contains(err.Error(), "context canceled") {
			t.Errorf("expected context.Canceled, got: %v", err)
		}
		if res == nil {
			t.Fatalf("expected non-nil res")
		}
		if res.Status != "cancelled" {
			t.Errorf("expected res.Status=cancelled, got %s", res.Status)
		}
		if !strings.Contains(res.FinalContent, "确诊为内存页死锁故障") {
			t.Errorf("expected synthesis text preserved on cancel, got: %s", res.FinalContent)
		}
		if len(res.AgentTraces) == 0 {
			t.Errorf("expected hop 1 traces preserved on synthesis cancel")
		}
		if len(cacheMgr.l1) != 0 {
			t.Errorf("cancelled execution must not be in cache")
		}
	})

	t.Run("IncompleteRoundWithCompleteJSON_NeverExecutesTools", func(t *testing.T) {
		ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			// 模拟流异常截断 (无 [DONE]，导致 roundOutcome.Completed=false)，但此时 Action Input JSON 是完整的
			reply := "Thought: check peer node\nAction: QueryPeerLog\nAction Input: {\"target\": \"osd.1\"}\n"
			payload := map[string]interface{}{
				"choices": []map[string]interface{}{
					{"delta": map[string]string{"content": reply}},
				},
			}
			data, _ := json.Marshal(payload)
			_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
			// 故意不写 [DONE]，直接关闭连接触发 EOF 异常截断
		}))
		defer ts.Close()

		cfg := model.AIConfig{
			Provider:   "openai",
			BaseURL:    ts.URL,
			Model:      "gpt-4o",
			TimeoutSec: 10,
		}
		cacheMgr := NewSingleFileAICacheManager(nil)
		svc := &Service{
			cfg:       cfg,
			client:    NewClient(cfg),
			assembler: NewContextAssembler(AssemblerOptions{}),
			cacheMgr:  cacheMgr,
		}

		opts := model.SingleFileAIScanOptions{
			EnableAgentHops: true,
			MaxHops:         2,
			FileVersion:     "v1",
		}

		res, err := svc.StreamAnalyzeSingleFileWithOptions(context.Background(), "testuser", logFile, "osd.0/osd.0.log", []string{"ERROR"}, opts, SingleFileAICallbacks{})
		if err != nil {
			t.Fatalf("unexpected hard error: %v", err)
		}
		if res == nil {
			t.Fatalf("expected non-nil res")
		}
		// 严禁在未完整闭合的数据流中触发工具下钻！
		if len(res.AgentTraces) != 0 {
			t.Fatalf("tools must NEVER execute when round is incomplete (Completed=false), but executed %d traces", len(res.AgentTraces))
		}
		if len(res.PeerEvidences) != 0 {
			t.Fatalf("peer evidences must be empty since tool was not executed, got %d", len(res.PeerEvidences))
		}
		if res.Status != "partial" {
			t.Errorf("expected res.Status=partial, got %s", res.Status)
		}
		if !strings.Contains(res.FinalContent, "check peer node") {
			t.Errorf("expected accumulated text retained, got: %s", res.FinalContent)
		}
		if len(cacheMgr.l1) != 0 {
			t.Errorf("partial uncompleted round must NOT be cached")
		}
	})

	t.Run("IncompleteToolJSON_StopsDrilling_MarkedPartial_NoCache", func(t *testing.T) {
		ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			// 模拟大模型输出被 EOF 截断的残缺 JSON
			reply := "Thought: 本地日志发现心跳中断，尝试下钻对端\nAction: QueryPeerLog\nAction Input: {\"target\": \"osd.1\""
			payload := map[string]interface{}{
				"choices": []map[string]interface{}{
					{"delta": map[string]string{"content": reply}},
				},
				"usage": map[string]interface{}{
					"prompt_tokens":     80,
					"completion_tokens": 25,
					"total_tokens":      105,
				},
			}
			data, _ := json.Marshal(payload)
			_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer ts.Close()

		cfg := model.AIConfig{
			Provider:   "openai",
			BaseURL:    ts.URL,
			Model:      "gpt-4o",
			TimeoutSec: 10,
		}
		cacheMgr := NewSingleFileAICacheManager(nil)
		svc := &Service{
			cfg:       cfg,
			client:    NewClient(cfg),
			assembler: NewContextAssembler(AssemblerOptions{}),
			cacheMgr:  cacheMgr,
		}

		opts := model.SingleFileAIScanOptions{
			EnableAgentHops: true,
			MaxHops:         2,
		}

		res, err := svc.StreamAnalyzeSingleFileWithOptions(context.Background(), "testuser", logFile, "osd.0/osd.0.log", []string{"ERROR"}, opts, SingleFileAICallbacks{})
		if err != nil {
			t.Fatalf("unexpected hard error on incomplete tool JSON: %v", err)
		}
		if res == nil {
			t.Fatalf("expected non-nil res")
		}
		if res.Status != "partial" {
			t.Errorf("expected res.Status=partial on incomplete tool JSON, got: %s", res.Status)
		}
		if res.AIAnalysis == nil || res.AIAnalysis.Status != "partial" {
			t.Errorf("expected res.AIAnalysis.Status=partial")
		}

		foundWarning := false
		for _, w := range res.CoverageWarnings {
			if strings.Contains(w, "JSON 不完整") || strings.Contains(w, "截断") {
				foundWarning = true
				break
			}
		}
		if !foundWarning {
			t.Errorf("expected warning about incomplete tool JSON in CoverageWarnings, got: %v", res.CoverageWarnings)
		}

		// 严格验证未写入缓存
		cacheKey := svc.BuildInferenceCacheIdentity("testuser", "", "osd.0/osd.0.log", "", []string{"ERROR"}, opts)
		if rec, hit := cacheMgr.Get(cacheKey); hit || rec != nil {
			t.Errorf("partial execution must NOT be admitted to cache")
		}
	})

	t.Run("WriterFailure_StopsDrillingImmediately", func(t *testing.T) {
		var calls int32
		ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&calls, 1)
			w.Header().Set("Content-Type", "text/event-stream")
			reply := "Thought: analyzing step\nAction: QueryPeerLog\nAction Input: {}\n"
			payload := map[string]interface{}{
				"choices": []map[string]interface{}{
					{"delta": map[string]string{"content": reply}},
				},
			}
			data, _ := json.Marshal(payload)
			_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer ts.Close()

		cfg := model.AIConfig{
			Provider:   "openai",
			BaseURL:    ts.URL,
			Model:      "gpt-4o",
			TimeoutSec: 10,
		}
		svc := &Service{
			cfg:       cfg,
			client:    NewClient(cfg),
			assembler: NewContextAssembler(AssemblerOptions{}),
		}

		expectedErr := errors.New("client connection broken pipe")
		cbs := SingleFileAICallbacks{
			OnChunk: func(chunk string) error {
				return expectedErr
			},
		}

		opts := model.SingleFileAIScanOptions{
			EnableAgentHops: true,
			MaxHops:         3,
		}

		_, err := svc.StreamAnalyzeSingleFileWithOptions(context.Background(), "testuser", logFile, "osd.0/osd.0.log", []string{"ERROR"}, opts, cbs)
		if err == nil {
			t.Fatalf("expected writer failure propagated, got nil")
		}
		if !errors.Is(err, expectedErr) {
			t.Errorf("expected error wrapping %v, got %v", expectedErr, err)
		}
	})

	t.Run("EmptyModelOutput_DeterministicFallback_MarkedPartial_NoCache", func(t *testing.T) {
		var stepCount int32
		ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
			step := atomic.AddInt32(&stepCount, 1)
			w.Header().Set("Content-Type", "text/event-stream")
			var reply string
			if step == 1 {
				reply = "Thought: check osd.1\nAction: QueryPeerLog\nAction Input: {\"target\": \"osd.1\"}\n"
			} else {
				// 模拟最终结论合成阶段模型返回空白内容
				reply = " "
			}
			payload := map[string]interface{}{
				"choices": []map[string]interface{}{
					{"delta": map[string]string{"content": reply}, "finish_reason": "stop"},
				},
				"usage": map[string]interface{}{
					"prompt_tokens":     100,
					"completion_tokens": 10,
					"total_tokens":      110,
				},
			}
			data, _ := json.Marshal(payload)
			_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer ts.Close()

		cfg := model.AIConfig{
			Provider:   "openai",
			BaseURL:    ts.URL,
			Model:      "gpt-4o",
			TimeoutSec: 10,
		}
		cacheMgr := NewSingleFileAICacheManager(nil)
		svc := &Service{
			cfg:       cfg,
			client:    NewClient(cfg),
			assembler: NewContextAssembler(AssemblerOptions{}),
			cacheMgr:  cacheMgr,
		}

		opts := model.SingleFileAIScanOptions{
			EnableAgentHops: true,
			MaxHops:         1,
		}

		res, err := svc.StreamAnalyzeSingleFileWithOptions(context.Background(), "testuser", logFile, "osd.0/osd.0.log", []string{"ERROR"}, opts, SingleFileAICallbacks{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res == nil {
			t.Fatalf("expected non-nil res")
		}
		// 模型未输出内容，即使 provider 正常 stop，降级保底综述必须显式为 partial
		if res.Status != "partial" {
			t.Errorf("expected res.Status=partial for empty model fallback, got: %s", res.Status)
		}
		if !strings.Contains(res.FinalContent, "跨节点日志自主下钻排障综述") {
			t.Errorf("expected fallback content, got: %s", res.FinalContent)
		}

		// 严格验证未写入缓存
		cacheKey := svc.BuildInferenceCacheIdentity("testuser", "", "osd.0/osd.0.log", "", []string{"ERROR"}, opts)
		if rec, hit := cacheMgr.Get(cacheKey); hit || rec != nil {
			t.Errorf("partial fallback execution must NOT be admitted to cache")
		}
	})

	t.Run("TimeoutTakesMinimum", func(t *testing.T) {
		// 1. 父 Context 仅 100ms，cfg.TimeoutSec = 10s: 取最小值 100ms
		parentCtx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
		defer cancel()

		tsSlow := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
			time.Sleep(500 * time.Millisecond)
		}))
		defer tsSlow.Close()

		cfg := model.AIConfig{
			Provider:   "openai",
			BaseURL:    tsSlow.URL,
			Model:      "gpt-4o",
			TimeoutSec: 10,
		}
		svc := &Service{
			cfg:       cfg,
			client:    NewClient(cfg),
			assembler: NewContextAssembler(AssemblerOptions{}),
		}

		start := time.Now()
		_, err := svc.StreamAnalyzeSingleFileWithOptions(parentCtx, "testuser", logFile, "osd.0/osd.0.log", []string{"ERROR"}, model.SingleFileAIScanOptions{}, SingleFileAICallbacks{})
		duration := time.Since(start)

		if err == nil {
			t.Fatalf("expected timeout error")
		}
		if duration > 400*time.Millisecond {
			t.Errorf("expected prompt timeout bounded by parent deadline (~100ms), took: %v", duration)
		}
	})

	t.Run("UsageEstimated_Flag", func(t *testing.T) {
		// 当 Provider 未返回真实 token usage 时，UsageEstimated 标志显式置为 true
		tsNoUsage := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			payload := map[string]interface{}{
				"choices": []map[string]interface{}{
					{"delta": map[string]string{"content": "### 诊断报告\n磁盘故障 [出处: L1]"}, "finish_reason": "stop"},
				},
			}
			data, _ := json.Marshal(payload)
			_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer tsNoUsage.Close()

		cfg := model.AIConfig{
			Provider: "openai",
			BaseURL:  tsNoUsage.URL,
			Model:    "gpt-4o",
		}
		svc := &Service{
			cfg:       cfg,
			client:    NewClient(cfg),
			assembler: NewContextAssembler(AssemblerOptions{}),
		}

		res, err := svc.StreamAnalyzeSingleFileWithOptions(context.Background(), "testuser", logFile, "osd.0/osd.0.log", []string{"ERROR"}, model.SingleFileAIScanOptions{}, SingleFileAICallbacks{})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if res.AIAnalysis == nil {
			t.Fatalf("expected AIAnalysis")
		}
		if !res.AIAnalysis.UsageEstimated {
			t.Errorf("expected UsageEstimated=true when provider returns no usage")
		}
	})
}

// TestService_CacheInvalidationAndReuseIntegration 验证 Service 层推演缓存精确失效与扫描制品跨模型复用集成
func TestService_CacheInvalidationAndReuseIntegration(t *testing.T) {
	tmpDir := t.TempDir()
	logPath := filepath.Join(tmpDir, "node.log")
	_ = os.WriteFile(logPath, []byte("2026-10-17 10:00:00.000 [ERROR] disk timeout error\n2026-10-17 10:05:00.000 [WARN] node degraded\n"), 0644)

	var serverHits int32
	server := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&serverHits, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		payload := map[string]interface{}{
			"choices": []map[string]interface{}{
				{"delta": map[string]string{"content": "### 根因分析\n存储节点磁盘超时故障 [出处: L1]"}, "finish_reason": "stop"},
			},
			"usage": map[string]interface{}{
				"prompt_tokens":     100,
				"completion_tokens": 50,
				"total_tokens":      150,
			},
		}
		data, _ := json.Marshal(payload)
		_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer server.Close()

	temp35 := 0.35
	cfg := model.AIConfig{
		Provider:    "openai",
		BaseURL:     server.URL,
		Model:       "gpt-4o",
		Temperature: &temp35,
		MaxTokens:   2048,
	}

	cacheMgr := NewSingleFileAICacheManager(nil)
	svc := &Service{
		cfg:       cfg,
		client:    NewClient(cfg),
		assembler: NewContextAssembler(AssemblerOptions{}),
		cacheMgr:  cacheMgr,
	}

	ctx := context.Background()
	levels := []string{"ERROR", "WARN"}
	opts := model.SingleFileAIScanOptions{
		StartTime:   "2026-10-17 09:00:00",
		EndTime:     "2026-10-17 11:00:00",
		FileVersion: "v1",
	}

	// 1. 基线运行：首次推演，未命中缓存
	res1, err := svc.StreamAnalyzeSingleFileWithOptions(ctx, "userA", logPath, "node.log", levels, opts, SingleFileAICallbacks{})
	if err != nil {
		t.Fatalf("run 1 failed: %v", err)
	}
	if res1.Stats.FromCache {
		t.Errorf("run 1 should not be from cache")
	}
	if atomic.LoadInt32(&serverHits) != 1 {
		t.Fatalf("expected 1 server hit for run 1")
	}

	// 2. 相同参数再次运行：直接命中推演缓存 (FromCache=true, 无上游请求)
	res2, err := svc.StreamAnalyzeSingleFileWithOptions(ctx, "userA", logPath, "node.log", levels, opts, SingleFileAICallbacks{})
	if err != nil {
		t.Fatalf("run 2 failed: %v", err)
	}
	if !res2.Stats.FromCache {
		t.Errorf("run 2 must hit inference cache")
	}
	if atomic.LoadInt32(&serverHits) != 1 {
		t.Errorf("run 2 should not make upstream server calls")
	}

	// 3. 用户维度隔离 (userB != userA)：推演缓存失效
	res3, err := svc.StreamAnalyzeSingleFileWithOptions(ctx, "userB", logPath, "node.log", levels, opts, SingleFileAICallbacks{})
	if err != nil {
		t.Fatalf("run 3 failed: %v", err)
	}
	if res3.Stats.FromCache {
		t.Errorf("run 3 for different user must not hit userA's inference cache")
	}
	if atomic.LoadInt32(&serverHits) != 2 {
		t.Errorf("expected 2 server hits after userB query")
	}

	// 4. Provider 变更：推演缓存失效，但复用 Scan Artifact
	cfgProv := cfg
	cfgProv.Provider = "deepseek"
	_ = svc.UpdateConfig(cfgProv)
	scanKeyBefore := GenerateScanCacheKey("", "userA", "node.log", "v1", levels, opts, res1.RuleVersion)
	res4, err := svc.StreamAnalyzeSingleFileWithOptions(ctx, "userA", logPath, "node.log", levels, opts, SingleFileAICallbacks{})
	if err != nil {
		t.Fatalf("run 4 failed: %v", err)
	}
	if res4.Stats.FromCache {
		t.Errorf("run 4 provider change must invalidate inference cache")
	}
	// 验证 scan artifact 在缓存中命中复用
	if _, hit := cacheMgr.GetScanArtifact(scanKeyBefore); !hit {
		t.Errorf("scan artifact should be retained and hit in cacheMgr")
	}

	// 5. BaseURL 变更：推演缓存失效
	cfgURL := cfg
	cfgURL.BaseURL = server.URL + "/v1"
	_ = svc.UpdateConfig(cfgURL)
	res5, _ := svc.StreamAnalyzeSingleFileWithOptions(ctx, "userA", logPath, "node.log", levels, opts, SingleFileAICallbacks{})
	if res5.Stats.FromCache {
		t.Errorf("BaseURL change must invalidate inference cache")
	}

	// 6. MaxTokens 变更：推演缓存失效
	cfgTokens := cfg
	cfgTokens.MaxTokens = 4096
	_ = svc.UpdateConfig(cfgTokens)
	res6, _ := svc.StreamAnalyzeSingleFileWithOptions(ctx, "userA", logPath, "node.log", levels, opts, SingleFileAICallbacks{})
	if res6.Stats.FromCache {
		t.Errorf("MaxTokens change must invalidate inference cache")
	}

	// 7. Temperature 微调 (0.005 变化)：无损格式保证推演缓存失效
	cfgTemp := cfg
	temp355 := 0.355
	cfgTemp.Temperature = &temp355
	_ = svc.UpdateConfig(cfgTemp)
	res7, _ := svc.StreamAnalyzeSingleFileWithOptions(ctx, "userA", logPath, "node.log", levels, opts, SingleFileAICallbacks{})
	if res7.Stats.FromCache {
		t.Errorf("Temperature change by 0.005 must invalidate inference cache")
	}

	// 8. Agent Hops 开启/跳数变更：推演缓存失效
	_ = svc.UpdateConfig(cfg)
	optsAgent := opts
	optsAgent.EnableAgentHops = true
	optsAgent.MaxHops = 2
	res8, _ := svc.StreamAnalyzeSingleFileWithOptions(ctx, "userA", logPath, "node.log", levels, optsAgent, SingleFileAICallbacks{})
	if res8.Stats.FromCache {
		t.Errorf("EnableAgentHops change must invalidate inference cache")
	}

	// 9. 仅 Model 变更 (gpt-4o -> deepseek-r1:70b)：推演缓存失效，但 Scan 制品跨模型直接复用！
	cfgModel := cfg
	cfgModel.Model = "deepseek-r1:70b"
	_ = svc.UpdateConfig(cfgModel)
	res9, err := svc.StreamAnalyzeSingleFileWithOptions(ctx, "userA", logPath, "node.log", levels, opts, SingleFileAICallbacks{})
	if err != nil {
		t.Fatalf("run 9 failed: %v", err)
	}
	if res9.Stats.FromCache {
		t.Errorf("model change must invalidate inference cache")
	}
	// 验证 scan key 与基线相同，scan artifact 被完整复用
	scanKeyRun9 := GenerateScanCacheKey("", "userA", "node.log", "v1", levels, opts, res1.RuleVersion)
	if _, hit := cacheMgr.GetScanArtifact(scanKeyRun9); !hit {
		t.Errorf("scan artifact must be reused across different models")
	}

	// 10. 等价时间戳表示 ("2026-10-17 09:00:00" vs "2026-10-17T09:00:00Z")：推演缓存直接命中
	_ = svc.UpdateConfig(cfg) // 恢复至基线配置
	optsEquivTime := opts
	optsEquivTime.StartTime = "2026-10-17T09:00:00Z"
	optsEquivTime.EndTime = "2026-10-17T11:00:00Z"
	res10, err := svc.StreamAnalyzeSingleFileWithOptions(ctx, "userA", logPath, "node.log", levels, optsEquivTime, SingleFileAICallbacks{})
	if err != nil {
		t.Fatalf("run 10 failed: %v", err)
	}
	if !res10.Stats.FromCache {
		t.Errorf("equivalent ISO-8601 vs space RFC3339 timestamps must hit inference cache")
	}

	// 11. 等价级别乱序 (["WARN", "ERROR"] vs ["ERROR", "WARN"])：推演缓存直接命中
	levelsReordered := []string{"WARN", "ERROR"}
	res11, err := svc.StreamAnalyzeSingleFileWithOptions(ctx, "userA", logPath, "node.log", levelsReordered, opts, SingleFileAICallbacks{})
	if err != nil {
		t.Fatalf("run 11 failed: %v", err)
	}
	if !res11.Stats.FromCache {
		t.Errorf("reordered levels must hit inference cache")
	}
}

// TestClient_TokenBudgetGuard 验证 Client 边界在单轮调用与终局合成前的 Token 窗口硬防护与零网络请求
func TestClient_TokenBudgetGuard(t *testing.T) {
	tokenMgr := GetDefaultTokenSpecManager()
	tokenMgr.RegisterOrUpdateSpec(ModelSpec{
		ModelName:       "tiny-client-model",
		ContextWindow:   400,
		MaxOutputTokens: 100,
	})

	t.Run("FirstCallOversized_ZeroNetwork", func(t *testing.T) {
		var networkCalls int32
		ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&networkCalls, 1)
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer ts.Close()

		client := NewClient(model.AIConfig{
			Provider: "openai",
			BaseURL:  ts.URL,
			Model:    "tiny-client-model",
		})

		// 400 window, output 100, reserve 512 => 100 + 512 = 612 > 400 立即拦截
		outcome, err := client.StreamChatWithOutcome(context.Background(), "hello world test prompt", AssemblyResult{}, func(chunk string) error {
			return nil
		})

		if err == nil {
			t.Fatalf("expected ErrModelContextExceeded typed error, got nil")
		}
		if !errors.Is(err, ErrModelContextExceeded) {
			t.Errorf("expected errors.Is match with ErrModelContextExceeded, got: %v", err)
		}
		var budgetErr *ModelContextExceededError
		if !errors.As(err, &budgetErr) {
			t.Errorf("expected *ModelContextExceededError type, got %T", err)
		} else {
			if budgetErr.ContextWindow != 400 {
				t.Errorf("expected ContextWindow=400, got %d", budgetErr.ContextWindow)
			}
		}

		calls := atomic.LoadInt32(&networkCalls)
		if calls != 0 {
			t.Errorf("expected 0 upstream network calls, got %d", calls)
		}
		if outcome == nil {
			t.Fatalf("expected non-nil outcome")
		}
		if outcome.Completed {
			t.Errorf("expected outcome.Completed=false on budget exceeded")
		}
		if outcome.FinishReason != "budget_exceeded" {
			t.Errorf("expected finish_reason=budget_exceeded, got: %s", outcome.FinishReason)
		}
		if outcome.Status != "failed" {
			t.Errorf("expected status=failed for first call error, got: %s", outcome.Status)
		}
	})

	t.Run("MaxTokensOverride_EnforcesBudget", func(t *testing.T) {
		var networkCalls int32
		ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&networkCalls, 1)
		}))
		defer ts.Close()

		tokenMgr.RegisterOrUpdateSpec(ModelSpec{
			ModelName:       "budget-override-model",
			ContextWindow:   2000,
			MaxOutputTokens: 500,
		})

		client := NewClient(model.AIConfig{
			Provider: "openai",
			BaseURL:  ts.URL,
			Model:    "budget-override-model",
		})

		// 用户显式 override MaxTokens=1800 => 1800 + 512 + prompt > 2000 => 拦截
		_, err := client.StreamChatWithOutcome(context.Background(), "short prompt", AssemblyResult{}, func(chunk string) error {
			return nil
		}, StreamOptions{MaxTokens: 1800})

		if err == nil {
			t.Fatalf("expected ErrModelContextExceeded on MaxTokens override")
		}
		if !errors.Is(err, ErrModelContextExceeded) {
			t.Errorf("expected ErrModelContextExceeded, got %v", err)
		}
		if atomic.LoadInt32(&networkCalls) != 0 {
			t.Errorf("expected 0 network calls on MaxTokens override budget breach")
		}
	})

	t.Run("ValidRequest_SucceedsNormally", func(t *testing.T) {
		var networkCalls int32
		ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
			atomic.AddInt32(&networkCalls, 1)
			w.Header().Set("Content-Type", "text/event-stream")
			payload := map[string]interface{}{
				"choices": []map[string]interface{}{
					{"delta": map[string]string{"content": "normal response"}},
				},
			}
			data, _ := json.Marshal(payload)
			_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		}))
		defer ts.Close()

		tokenMgr.RegisterOrUpdateSpec(ModelSpec{
			ModelName:       "normal-model",
			ContextWindow:   4096,
			MaxOutputTokens: 1024,
		})

		client := NewClient(model.AIConfig{
			Provider: "openai",
			BaseURL:  ts.URL,
			Model:    "normal-model",
		})

		var collected strings.Builder
		outcome, err := client.StreamChatWithOutcome(context.Background(), "normal prompt", AssemblyResult{}, func(chunk string) error {
			collected.WriteString(chunk)
			return nil
		})

		if err != nil {
			t.Fatalf("unexpected error on valid request: %v", err)
		}
		if atomic.LoadInt32(&networkCalls) != 1 {
			t.Errorf("expected 1 network call, got %d", networkCalls)
		}
		if outcome == nil || !outcome.Completed {
			t.Errorf("expected completed outcome")
		}
		if !strings.Contains(collected.String(), "normal response") {
			t.Errorf("expected delivered chunk content, got: %s", collected.String())
		}
	})

	t.Run("AgentSynthesisOversized_ZeroSynthesisNetwork_TruthfulPartialFallback", func(t *testing.T) {
		// 注册一个模型：窗口刚好容纳第一跳探索 (2794 tokens)，但在组装终局综合推演长 prompt 时超限 (~3123 tokens)
		tokenMgr.RegisterOrUpdateSpec(ModelSpec{
			ModelName:       "synthesis-limit-model",
			ContextWindow:   2850,
			MaxOutputTokens: 200,
		})

		tmpDir := t.TempDir()
		osdDir := filepath.Join(tmpDir, "osd.0")
		_ = os.MkdirAll(osdDir, 0755)
		logFile := filepath.Join(osdDir, "osd.0.log")
		_ = os.WriteFile(logFile, []byte("2026-10-17 10:00:00.000 [ERROR] disk timeout error\n"), 0644)

		osd1Dir := filepath.Join(tmpDir, "osd.1")
		_ = os.MkdirAll(osd1Dir, 0755)
		_ = os.WriteFile(filepath.Join(osd1Dir, "osd.1.log"), []byte("2026-10-17 10:00:01.000 [ERROR] peer dead\n"), 0644)

		var synthesisCalls int32
		var hopCalls int32
		ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "text/event-stream")
			var reqBody struct {
				Messages []map[string]string `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&reqBody)
			isSynthesis := false
			for _, m := range reqBody.Messages {
				if strings.Contains(m["content"], "系统终局指令") || strings.Contains(m["content"], "跨节点工具调用阶段已完成") {
					isSynthesis = true
					break
				}
			}

			if isSynthesis {
				atomic.AddInt32(&synthesisCalls, 1)
				// 不应到达此处
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
			} else {
				atomic.AddInt32(&hopCalls, 1)
				// 第一轮：触发工具下钻
				reply := "Thought: need drill down\nAction: QueryPeerLog\nAction Input: {\"target\": \"osd.1\"}\n"
				payload := map[string]interface{}{
					"choices": []map[string]interface{}{
						{"delta": map[string]string{"content": reply}},
					},
					"usage": map[string]interface{}{"prompt_tokens": 100, "completion_tokens": 30, "total_tokens": 130},
				}
				data, _ := json.Marshal(payload)
				_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
				_, _ = w.Write([]byte("data: [DONE]\n\n"))
			}
		}))
		defer ts.Close()

		cfg := model.AIConfig{
			Provider: "openai",
			BaseURL:  ts.URL,
			Model:    "synthesis-limit-model",
		}
		cacheMgr := NewSingleFileAICacheManager(nil)
		svc := &Service{
			cfg:       cfg,
			client:    NewClient(cfg),
			assembler: NewContextAssembler(AssemblerOptions{}),
			cacheMgr:  cacheMgr,
		}

		opts := model.SingleFileAIScanOptions{
			EnableAgentHops: true,
			MaxHops:         1,
			FileVersion:     "v1",
		}

		res, err := svc.StreamAnalyzeSingleFileWithOptions(context.Background(), "testuser", logFile, "osd.0/osd.0.log", []string{"ERROR"}, opts, SingleFileAICallbacks{})
		if err != nil {
			t.Fatalf("unexpected hard failure: %v", err)
		}
		if res == nil {
			t.Fatalf("expected non-nil res")
		}

		// 验证第一跳实际发起了网络请求，但超限的终局合成发起前被 Client 拦截，0 次网络调用！
		if atomic.LoadInt32(&hopCalls) != 1 {
			t.Errorf("expected 1 hop call, got %d", hopCalls)
		}
		if calls := atomic.LoadInt32(&synthesisCalls); calls != 0 {
			t.Errorf("expected 0 synthesis network calls due to Client token guard, got %d", calls)
		}

		// 验证生成了真实的降级保底综述，状态为 partial
		if res.Status != "partial" {
			t.Errorf("expected res.Status=partial on synthesis budget exceeded, got: %s", res.Status)
		}
		if !strings.Contains(res.FinalContent, "跨节点日志自主下钻排障综述") {
			t.Errorf("expected fallback report content, got: %s", res.FinalContent)
		}
		if len(res.AgentTraces) == 0 {
			t.Errorf("expected hop traces preserved")
		}
		if len(res.PeerEvidences) == 0 {
			t.Errorf("expected peer evidences preserved")
		}
		if len(cacheMgr.l1) != 0 {
			t.Errorf("partial fallback must NOT be admitted to cache")
		}
	})
}

// TestService_MidScanRuleChange_RejectsAndNotCached 验证 Worker 扫描与 Service 推演中途规则变更时的一致性防范 (Contract 3)
func TestService_MidScanRuleChange_RejectsAndNotCached(t *testing.T) {
	ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"诊断结果: 正常\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer ts.Close()

	s, cleanup := setupTestStoreForAI(t)
	defer cleanup()

	// 1. 初始化包含初始规则的 Service
	initialNoise := []model.AINoiseRule{
		{ID: "rule1", Pattern: "heartbeat", Reason: "noise 1", Enabled: true},
	}
	_ = s.SaveAINoiseRules(initialNoise)

	cfg := model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  ts.URL,
		Model:    "test-model",
	}
	svc, err := NewService(s, cfg)
	if err != nil {
		t.Fatalf("failed to init service: %v", err)
	}

	initialRuleVer := svc.GetEffectiveRuleVersion()
	if initialRuleVer == "" {
		t.Fatalf("expected non-empty initialRuleVer")
	}

	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "test.log")
	_ = os.WriteFile(logFile, []byte("2026-10-17 10:00:00.000 [ERROR] disk failure\n"), 0644)

	// 2. 模拟中途规则变更：Store 中的消噪规则发生变更，产生新的 ruleVersion
	updatedNoise := []model.AINoiseRule{
		{ID: "rule1", Pattern: "heartbeat", Reason: "noise 1", Enabled: true},
		{ID: "rule2", Pattern: "connection reset", Reason: "noise 2", Enabled: true},
	}
	_ = s.SaveAINoiseRules(updatedNoise)
	newRuleVer := svc.GetEffectiveRuleVersion()
	if newRuleVer == initialRuleVer {
		t.Fatalf("expected rule version to change after saving new noise rules")
	}

	// 3. Worker 扫描是在旧规则 initialRuleVer 下完成的，带着旧规则的 PrecomputedStats 传入
	precomputedStats := &model.SingleFileAIScanStats{
		FilePath:    "test.log",
		RuleVersion: initialRuleVer,
		TotalLines:  1,
	}
	precomputedEvents := []SingleFileEvent{
		{LineNumber: 1, Level: "ERROR", Content: "disk failure"},
	}

	optsMismatch := model.SingleFileAIScanOptions{
		RuleVersion:       initialRuleVer,
		PrecomputedStats:  precomputedStats,
		PrecomputedEvents: precomputedEvents,
	}

	// 4. 调用推演：必须明确拒绝中途规则变更，禁止使用新规则覆盖旧指纹
	_, errMismatch := svc.StreamAnalyzeSingleFileWithOptions(context.Background(), "user1", logFile, "test.log", []string{"ERROR"}, optsMismatch, SingleFileAICallbacks{})
	if errMismatch == nil || !strings.Contains(errMismatch.Error(), "规则版本冲突") {
		t.Fatalf("expected rule version mismatch rejection, got: %v", errMismatch)
	}

	// 5. 验证：由于规则冲突被拒绝，绝不能在新 ruleVersion 下写入缓存
	scanKeyNew := GenerateScanCacheKey("", "user1", "test.log", "", []string{"ERROR"}, optsMismatch, newRuleVer)
	if _, hit := svc.cacheMgr.GetScanArtifact(scanKeyNew); hit {
		t.Errorf("scan artifact must NOT be cached under fresh rules on version conflict")
	}
}

// TestService_LocalFile_StatMutationAndRotation_Rejected 验证本地源文件扫描前后的 re-stat 校验与变更拒绝 (Contract 4)
func TestService_LocalFile_StatMutationAndRotation_Rejected(t *testing.T) {
	ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"诊断结果: 正常\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer ts.Close()

	s, cleanup := setupTestStoreForAI(t)
	defer cleanup()

	cfg := model.AIConfig{
		Enabled:  true,
		Provider: "openai",
		BaseURL:  ts.URL,
		Model:    "test-model",
	}
	svc, err := NewService(s, cfg)
	if err != nil {
		t.Fatalf("failed to init service: %v", err)
	}

	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "node.log")
	initialContent := []byte("2026-10-17 10:00:00.000 [ERROR] disk timeout\n")
	if err := os.WriteFile(logFile, initialContent, 0644); err != nil {
		t.Fatalf("write file failed: %v", err)
	}
	fi, _ := os.Stat(logFile)

	t.Run("MutationBeforeScan_SizeMismatch_Rejects", func(t *testing.T) {
		opts := model.SingleFileAIScanOptions{
			FileSize: fi.Size() + 100, // 期望大小与实际大小不一致
		}
		_, err := svc.StreamAnalyzeSingleFileWithOptions(context.Background(), "user1", logFile, "node.log", []string{"ERROR"}, opts, SingleFileAICallbacks{})
		if err == nil || !strings.Contains(err.Error(), "本地日志文件大小在扫描前发生突变") {
			t.Fatalf("expected mutation rejection on size mismatch, got: %v", err)
		}
	})

	t.Run("MutationBeforeScan_VersionMismatch_Rejects", func(t *testing.T) {
		// 构造一个不匹配的时间戳版本
		staleVer := fmt.Sprintf("%d_%d", fi.Size(), fi.ModTime().UnixNano()-1000)
		opts := model.SingleFileAIScanOptions{
			FileVersion: staleVer,
		}
		_, err := svc.StreamAnalyzeSingleFileWithOptions(context.Background(), "user1", logFile, "node.log", []string{"ERROR"}, opts, SingleFileAICallbacks{})
		if err == nil || !strings.Contains(err.Error(), "本地日志文件在扫描前发生版本变更") {
			t.Fatalf("expected mutation rejection on version mismatch, got: %v", err)
		}
	})

	t.Run("OversizedFile_ExceedsMaxInput_Rejects", func(t *testing.T) {
		svc.SetLimits(model.SingleFileAILimits{
			MaxInputBytes: int64(len(initialContent) - 5),
		})
		opts := model.SingleFileAIScanOptions{}
		_, err := svc.StreamAnalyzeSingleFileWithOptions(context.Background(), "user1", logFile, "node.log", []string{"ERROR"}, opts, SingleFileAICallbacks{})
		if err == nil || !strings.Contains(err.Error(), "超过最大输入限制") {
			t.Fatalf("expected input too large rejection, got: %v", err)
		}
		// 恢复 limits
		svc.SetLimits(model.SingleFileAILimits{MaxInputBytes: 1024 * 1024})
	})
}

// TestExtractPreIncidentWindowFromFile_BoundedReads 验证故障突变前序反向扫描的有界限制 (Contract 4)
func TestExtractPreIncidentWindowFromFile_BoundedReads(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "bounded.log")

	var sb strings.Builder
	for i := 1; i <= 2000; i++ {
		sb.WriteString(fmt.Sprintf("2026-10-17 10:29:%02d.000 [INFO] memory pressure detected on node-%d\n", i%60, i))
	}
	sb.WriteString("2026-10-17 10:30:00.000 [ERROR] critical failure\n")
	if err := os.WriteFile(logFile, []byte(sb.String()), 0644); err != nil {
		t.Fatalf("write file: %v", err)
	}

	targetTime, _ := parseLogTimeToTime("2026-10-17 10:30:00.000")
	events, err := ExtractPreIncidentWindowFromFile(context.Background(), logFile, 2001, targetTime, 60.0, 15)
	if err != nil {
		t.Fatalf("ExtractPreIncidentWindowFromFile failed: %v", err)
	}
	if len(events) == 0 {
		t.Fatalf("expected saliency events, got 0")
	}
	if len(events) > 15 {
		t.Errorf("expected at most 15 saliency events, got %d", len(events))
	}
	for _, ev := range events {
		if ev.LineNumber >= 2001 {
			t.Errorf("pre-incident line %d must be strictly before targetLine 2001", ev.LineNumber)
		}
		if ev.LineNumber < 2001-1000 {
			t.Errorf("pre-incident line %d must be within 1000 lines window", ev.LineNumber)
		}
	}
}
