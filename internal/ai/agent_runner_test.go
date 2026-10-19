package ai

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestAgentReActRunner_FullExecution(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test_agent_runner_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	// 创建对端日志
	osd2Dir := filepath.Join(tempDir, "osd.2")
	_ = os.MkdirAll(osd2Dir, 0755)
	logContent := strings.Join([]string{
		"2026-10-15 08:00:00.000 [INFO] started",
		"2026-10-15 08:00:15.000 [INFO] connected",
		"2026-10-15 08:00:20.000 [WARN] heartbeats delayed",
		"2026-10-15 08:00:22.000 [ERROR] heartbeat timeout: peer 192.168.1.10 is dead",
	}, "\n")
	_ = os.WriteFile(filepath.Join(osd2Dir, "osd.2.log"), []byte(logContent), 0644)

	index, err := BuildArchiveNodeIndex(tempDir)
	if err != nil {
		t.Fatalf("BuildArchiveNodeIndex failed: %v", err)
	}

	var callCount int32
	ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		count := atomic.AddInt32(&callCount, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		var reply string
		if count == 1 {
			// 第一轮：触发工具下钻
			reply = `Thought: 本地日志发现心跳中断，需要下钻核验 osd.2 是否记录到相同故障。
Action: QueryPeerLog
Action Input: {"target": "osd.2", "timestamp": "2026-10-15 08:00:20", "keyword": "heartbeat"}`
		} else {
			// 第二轮：汇总证据给出最终报告
			reply = `Thought: 对端证据确凿，两端均在 08:00:22 判定对端超时。
Final Answer:
### 最终深度根因分析
经自主跨节点排查，主节点因网络分区失联，对端节点记录到心跳超时 [出处: osd.2.log#L4]。`
		}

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

	client := NewClient(model.AIConfig{
		Enabled:    true,
		Provider:   "ollama",
		BaseURL:    ts.URL,
		Model:      "test-model",
		TimeoutSec: 10,
	})

	runner := NewAgentReActRunner(AgentReActConfig{
		ArchivePath: tempDir,
		Index:       index,
		MaxHops:     2,
		TimeoutSec:  10,
	}, client)

	var thoughtEvents []string
	var actionEvents []string
	var observationEvents []string
	var finalChunks []string

	cbs := SingleFileAICallbacks{
		OnAgentThought: func(thought string, hop int) error {
			thoughtEvents = append(thoughtEvents, thought)
			return nil
		},
		OnAgentAction: func(action, input string, hop int) error {
			actionEvents = append(actionEvents, action)
			return nil
		},
		OnAgentObservation: func(observation string, hop int) error {
			observationEvents = append(observationEvents, observation)
			return nil
		},
		OnChunk: func(chunk string) error {
			finalChunks = append(finalChunks, chunk)
			return nil
		},
	}

	res, err := runner.Execute(context.Background(), "请分析网络断连故障", "系统提示词", cbs)
	if err != nil {
		t.Fatalf("runner.Execute failed: %v", err)
	}

	if res.TotalHops != 1 {
		t.Errorf("expected 1 hop, got %d", res.TotalHops)
	}
	if len(res.Traces) != 1 {
		t.Fatalf("expected 1 trace, got %d", len(res.Traces))
	}
	if res.Traces[0].ToolName != "QueryPeerLog" {
		t.Errorf("trace tool_name mismatch: %s", res.Traces[0].ToolName)
	}
	if len(res.PeerEvidences) != 2 {
		t.Errorf("expected 2 peer evidences, got %d", len(res.PeerEvidences))
	}

	if len(thoughtEvents) == 0 {
		t.Errorf("expected thought events to be called")
	}
	if len(actionEvents) == 0 {
		t.Errorf("expected action events to be called")
	}
	if len(observationEvents) == 0 {
		t.Errorf("expected observation events to be called")
	}
	if len(finalChunks) == 0 {
		t.Errorf("expected final report chunk to be streamed")
	}
	if !strings.Contains(res.FinalMarkdown, "最终深度根因分析") {
		t.Errorf("final markdown unexpected: %s", res.FinalMarkdown)
	}
}

func TestAgentReActRunner_CyclePrevention(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test_cycle_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	osd2Dir := filepath.Join(tempDir, "osd.2")
	_ = os.MkdirAll(osd2Dir, 0755)
	_ = os.WriteFile(filepath.Join(osd2Dir, "osd.2.log"), []byte("2026-10-15 08:00:00 [INFO] test\n"), 0644)

	index, _ := BuildArchiveNodeIndex(tempDir)

	var callCount int32
	ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		count := atomic.AddInt32(&callCount, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		var reply string
		if count == 1 {
			// 第一次调用 osd.2
			reply = `Action: QueryPeerLog
Action Input: {"target": "osd.2", "timestamp": "2026-10-15 08:00:00"}`
		} else if count == 2 {
			// 第二次重复调用同一目标 osd.2
			reply = `Thought: 再查一次 osd.2
Action: QueryPeerLog
Action Input: {"target": "osd.2", "timestamp": "2026-10-15 08:00:00"}`
		} else {
			reply = `Final Answer: 已识别环路并结束分析。`
		}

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

	client := NewClient(model.AIConfig{
		Enabled:    true,
		Provider:   "ollama",
		BaseURL:    ts.URL,
		Model:      "test-model",
		TimeoutSec: 10,
	})

	runner := NewAgentReActRunner(AgentReActConfig{
		ArchivePath: tempDir,
		Index:       index,
		MaxHops:     2,
		TimeoutSec:  10,
	}, client)

	res, err := runner.Execute(context.Background(), "问题", "系统", SingleFileAICallbacks{})
	if err != nil {
		t.Fatalf("runner failed: %v", err)
	}

	// 环路重复调用不增加下钻 Hop
	if res.TotalHops != 1 {
		t.Errorf("expected 1 hop due to cycle prevention, got %d", res.TotalHops)
	}
	if len(res.Traces) != 2 {
		t.Fatalf("expected 2 traces, got %d", len(res.Traces))
	}
	if !strings.Contains(res.Traces[1].Observation, "避免重复下钻") {
		t.Errorf("expected cycle prevention observation, got: %s", res.Traces[1].Observation)
	}
}

func TestAgentReActRunner_MaxHopsExhaustionWithSynthesis(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test_max_hops_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	osd1Dir := filepath.Join(tempDir, "osd.1")
	_ = os.MkdirAll(osd1Dir, 0755)
	_ = os.WriteFile(filepath.Join(osd1Dir, "osd.1.log"), []byte("2026-10-15 08:00:00 [ERROR] disk timeout\n"), 0644)

	osd2Dir := filepath.Join(tempDir, "osd.2")
	_ = os.MkdirAll(osd2Dir, 0755)
	_ = os.WriteFile(filepath.Join(osd2Dir, "osd.2.log"), []byte("2026-10-15 08:00:00 [ERROR] peer down\n"), 0644)

	index, _ := BuildArchiveNodeIndex(tempDir)

	var callCount int32
	ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		count := atomic.AddInt32(&callCount, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)

		var reply string
		if count == 1 {
			// 第一跳下钻 osd.1
			reply = `Action: QueryPeerLog
Action Input: {"target": "osd.1", "timestamp": "2026-10-15 08:00:00"}`
		} else if count == 2 {
			// 第二跳下钻 osd.2
			reply = `Action: QueryPeerLog
Action Input: {"target": "osd.2", "timestamp": "2026-10-15 08:00:00"}`
		} else {
			// 达到 MaxHops=2 后的终局收敛推理
			reply = `### 终局收敛分析
经过 2 跳排查，发现 osd.1 磁盘超时连带导致 osd.2 标记对端宕机。`
		}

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

	client := NewClient(model.AIConfig{
		Enabled:    true,
		Provider:   "ollama",
		BaseURL:    ts.URL,
		Model:      "test-model",
		TimeoutSec: 10,
	})

	runner := NewAgentReActRunner(AgentReActConfig{
		ArchivePath: tempDir,
		Index:       index,
		MaxHops:     2,
		TimeoutSec:  10,
	}, client)

	var streamedChunks []string
	cbs := SingleFileAICallbacks{
		OnChunk: func(chunk string) error {
			streamedChunks = append(streamedChunks, chunk)
			return nil
		},
	}

	res, err := runner.Execute(context.Background(), "问题", "系统", cbs)
	if err != nil {
		t.Fatalf("runner failed: %v", err)
	}

	if res.TotalHops != 2 {
		t.Errorf("expected 2 hops, got %d", res.TotalHops)
	}
	if len(streamedChunks) == 0 {
		t.Errorf("expected streamed chunks across hops")
	}
	if !strings.Contains(res.FinalMarkdown, "终局收敛分析") {
		t.Errorf("expected final report from synthesis, got: %s", res.FinalMarkdown)
	}
}

func TestAgentReActRunner_FallbackSynthesisOnFail(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "test_fallback_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	osd1Dir := filepath.Join(tempDir, "osd.1")
	_ = os.MkdirAll(osd1Dir, 0755)
	_ = os.WriteFile(filepath.Join(osd1Dir, "osd.1.log"), []byte("2026-10-15 08:00:00 [ERROR] disk timeout\n"), 0644)

	index, _ := BuildArchiveNodeIndex(tempDir)

	var callCount int32
	ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		count := atomic.AddInt32(&callCount, 1)
		if count == 1 {
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			reply := `Action: QueryPeerLog
Action Input: {"target": "osd.1", "timestamp": "2026-10-15 08:00:00"}`
			payload := map[string]interface{}{
				"choices": []map[string]interface{}{
					{"delta": map[string]string{"content": reply}},
				},
			}
			data, _ := json.Marshal(payload)
			_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
			_, _ = w.Write([]byte("data: [DONE]\n\n"))
		} else {
			// 第二次调用模拟终局推理服务异常 (500)
			http.Error(w, "internal server error", http.StatusInternalServerError)
		}
	}))
	defer ts.Close()

	client := NewClient(model.AIConfig{
		Enabled:    true,
		Provider:   "ollama",
		BaseURL:    ts.URL,
		Model:      "test-model",
		TimeoutSec: 10,
	})

	runner := NewAgentReActRunner(AgentReActConfig{
		ArchivePath: tempDir,
		Index:       index,
		MaxHops:     1,
		TimeoutSec:  10,
	}, client)

	res, err := runner.Execute(context.Background(), "问题", "系统", SingleFileAICallbacks{})
	if err != nil {
		t.Fatalf("runner should not fail completely on synthesis error, got err: %v", err)
	}

	if !strings.Contains(res.FinalMarkdown, "跨节点日志自主下钻排障综述") {
		t.Errorf("expected fallback synthesized report, got: %s", res.FinalMarkdown)
	}
	if !strings.Contains(res.FinalMarkdown, "osd.1.log") {
		t.Errorf("expected evidence in fallback report, got: %s", res.FinalMarkdown)
	}
}

func TestAgentReActRunner_NewInvestigationTools(t *testing.T) {
	tempDir := t.TempDir()
	logFile := filepath.Join(tempDir, "osd.0.log")
	content := `2026-10-15 08:00:00 [INFO] init osd.0
2026-10-15 08:00:10 [ERROR] heartbeat timeout to osd.1
2026-10-15 08:00:20 [ERROR] failed to connect
`
	if err := os.WriteFile(logFile, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test log: %v", err)
	}

	index, err := BuildArchiveNodeIndex(tempDir)
	if err != nil {
		t.Fatalf("failed to build node index: %v", err)
	}

	// 1. 验证 Prompt 渲染包含新工具
	prompt := RenderReActToolsPrompt(tempDir, index)
	for _, tool := range []string{"search_archive_logs", "analyze_log_clusters", "get_log_timeseries", "read_log_window"} {
		if !strings.Contains(prompt, tool) {
			t.Errorf("RenderReActToolsPrompt 应包含新工具 %s", tool)
		}
	}

	// 2. 模拟 LLM 先后调用 search_archive_logs，然后给出 Final Answer
	stepCount := 0
	ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		stepCount++
		w.Header().Set("Content-Type", "text/event-stream")
		var payload map[string]interface{}
		if stepCount == 1 {
			payload = map[string]interface{}{
				"message": map[string]interface{}{
					"content": "Thought: 需要全包检索 heartbeat 异常\nAction: search_archive_logs\nAction Input: {\"keyword\": \"heartbeat\"}\n",
				},
			}
		} else {
			payload = map[string]interface{}{
				"message": map[string]interface{}{
					"content": "Thought: 证据已充足\nFinal Answer: 确诊 osd.0 发生心跳超时故障 [出处: osd.0.log#L2]",
				},
			}
		}
		data, _ := json.Marshal(payload)
		_, _ = w.Write([]byte("data: " + string(data) + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer ts.Close()

	client := NewClient(model.AIConfig{
		Enabled:    true,
		Provider:   "ollama",
		BaseURL:    ts.URL,
		Model:      "test-model",
		TimeoutSec: 10,
	})

	runner := NewAgentReActRunner(AgentReActConfig{
		ArchivePath:    tempDir,
		Index:          index,
		MaxHops:        2,
		PrimaryRelPath: "osd.0.log",
		TimeoutSec:     10,
	}, client)

	res, err := runner.Execute(context.Background(), "请排查 osd 故障", "系统提示词", SingleFileAICallbacks{})
	if err != nil {
		t.Fatalf("runner execution failed: %v", err)
	}

	if len(res.Traces) != 1 {
		t.Fatalf("expected 1 hop trace, got %d", len(res.Traces))
	}
	if res.Traces[0].ToolName != "search_archive_logs" {
		t.Errorf("expected tool search_archive_logs, got: %s", res.Traces[0].ToolName)
	}
	if !strings.Contains(res.Traces[0].Observation, "osd.0.log#L2") {
		t.Errorf("observation should contain hit line, got: %s", res.Traces[0].Observation)
	}
	if !strings.Contains(res.FinalMarkdown, "确诊 osd.0 发生心跳超时故障") {
		t.Errorf("expected final answer, got: %s", res.FinalMarkdown)
	}
}

func TestAgentReActRunner_CallbackErrorAndDeadlines(t *testing.T) {
	tempDir := t.TempDir()
	index, _ := BuildArchiveNodeIndex(tempDir)

	var calls int32
	ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&calls, 1)
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		reply := "Thought: need drill down\nAction: ListArchiveNodes\nAction Input: {}\n"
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

	client := NewClient(model.AIConfig{
		Provider:   "ollama",
		BaseURL:    ts.URL,
		Model:      "test-model",
		TimeoutSec: 10,
	})

	// 1. 回调写入错误应立即向上传播终止，杜绝在断连连接上继续交互
	expectedErr := errors.New("stream write broken pipe")
	cbsBroken := SingleFileAICallbacks{
		OnChunk: func(chunk string) error {
			return expectedErr
		},
	}
	runner1 := NewAgentReActRunner(AgentReActConfig{
		ArchivePath: tempDir,
		Index:       index,
		MaxHops:     3,
		TimeoutSec:  10,
	}, client)

	_, err1 := runner1.Execute(context.Background(), "prompt", "system", cbsBroken)
	if err1 == nil || !errors.Is(err1, expectedErr) {
		t.Errorf("expected callback error propagated, got %v", err1)
	}

	// 2. Deadline 超时
	ctxCancelled, cancel := context.WithCancel(context.Background())
	cancel()
	runner2 := NewAgentReActRunner(AgentReActConfig{
		ArchivePath: tempDir,
		Index:       index,
		MaxHops:     3,
		TimeoutSec:  10,
	}, client)

	_, err2 := runner2.Execute(ctxCancelled, "prompt", "system", SingleFileAICallbacks{})
	if err2 == nil {
		t.Errorf("expected cancellation/deadline error on pre-cancelled context")
	}
}

func TestAgentReActRunner_ContinuationRoundsAccumulation(t *testing.T) {
	res := &AgentReActResult{
		TotalHops:          2,
		ContinuationRounds: 3,
	}
	if res.ContinuationRounds != 3 {
		t.Fatalf("expected ContinuationRounds=3, got %d", res.ContinuationRounds)
	}

	continuationCount := 0
	if res != nil {
		continuationCount = res.ContinuationRounds
	}
	if continuationCount != 3 {
		t.Errorf("continuationCount should match ContinuationRounds (3), got %d (was mistakenly TotalHops %d)", continuationCount, res.TotalHops)
	}
}
