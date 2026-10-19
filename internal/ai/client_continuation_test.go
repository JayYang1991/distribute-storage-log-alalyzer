package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"dist-log-analyzer/internal/model"
)

// TestStreamChat_AutoContinuationOnLength 测试大模型遇到 finish_reason == "length" 时自动发起无缝断点续写
func TestStreamChat_AutoContinuationOnLength(t *testing.T) {
	var requestCount int32
	var receivedPayloads []map[string]interface{}

	ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		count := atomic.AddInt32(&requestCount, 1)

		var payload map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		receivedPayloads = append(receivedPayloads, payload)

		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatalf("ResponseWriter does not implement Flusher")
		}

		if count == 1 {
			// 第 1 轮：大模型在 | # | 处因达到 max_tokens 截断
			part1 := "#### 1. 【单组件时序状态恶化推演】\n日志显示组件在 10:00 突发雪崩。\n\n【时序突变转折点总结】\n| # |"
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"%s\"},\"finish_reason\":\"length\"}]}\n\n", strings.ReplaceAll(part1, "\n", "\\n"))
			flusher.Flush()
			fmt.Fprintf(w, "data: [DONE]\n\n")
			flusher.Flush()
		} else if count == 2 {
			// 第 2 轮续写：大模型紧承上一轮继续输出剩余表格与第 2 节 RCA、第 3 节集群评估，正常结束
			part2 := " 时间 | 级别 | 突变标签 |\n| 1 | 10:00:00 | 💥 突发雪崩 |\n\n#### 2. 【根本原因深入剖析 (RCA)】\n底层因 Socket 超时断开。\n\n#### 3. 【对分布式集群系统的波及风险评估】\n引发局部选主震荡。"
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"%s\"},\"finish_reason\":\"stop\"}]}\n\n", strings.ReplaceAll(part2, "\n", "\\n"))
			flusher.Flush()
			fmt.Fprintf(w, "data: [DONE]\n\n")
			flusher.Flush()
		}
	}))
	defer ts.Close()

	client := NewClient(model.AIConfig{
		Provider:   "openai",
		BaseURL:    ts.URL,
		Model:      "deepseek-r1:70b",
		MaxTokens:  8192,
		TimeoutSec: 10,
	})

	var fullStreamOutput strings.Builder
	err := client.StreamChat(context.Background(), "请分析单文件异常", AssemblyResult{}, func(chunk string) error {
		fullStreamOutput.WriteString(chunk)
		return nil
	})

	if err != nil {
		t.Fatalf("StreamChat 执行失败: %v", err)
	}

	// 1. 验证发起了 2 次请求 (第 1 次被截断，第 2 次自动断点续写)
	if atomic.LoadInt32(&requestCount) != 2 {
		t.Fatalf("预期发起 2 次请求 (自动续写)，实际发起次数: %d", requestCount)
	}

	// 2. 验证 payload 中包含 max_tokens 且为 8192
	if len(receivedPayloads) > 0 {
		mt, ok := receivedPayloads[0]["max_tokens"].(float64)
		if !ok || int(mt) != 8192 {
			t.Errorf("预期 payload.max_tokens 为 8192, 实际: %v", receivedPayloads[0]["max_tokens"])
		}
	}

	// 3. 验证外部接收到的流式输出完整无缝连接，既有第 1 部分，又有第 2 部分
	combined := fullStreamOutput.String()
	if !strings.Contains(combined, "【时序突变转折点总结】\n| # |") {
		t.Errorf("缺失第 1 轮输出内容: %s", combined)
	}
	if !strings.Contains(combined, "#### 2. 【根本原因深入剖析 (RCA)】") {
		t.Errorf("缺失第 2 轮续写输出内容: %s", combined)
	}
	if !strings.Contains(combined, "#### 3. 【对分布式集群系统的波及风险评估】") {
		t.Errorf("缺失第 3 章节内容: %s", combined)
	}
}

// TestStreamChat_AutoRecoveryOnLoop 测试大模型陷入自回归死循环时自动触发自愈重试与扰动续写
func TestStreamChat_AutoRecoveryOnLoop(t *testing.T) {
	var requestCount int32
	var receivedPayloads []map[string]interface{}

	repeatedPattern := "节点心跳超时未响应，正在尝试重新连接网络套接字，状态机处于等待重试队列中。\n"

	ts := httptest.NewServer(completionOnlyHandler(func(w http.ResponseWriter, r *http.Request) {
		count := atomic.AddInt32(&requestCount, 1)

		var payload map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&payload)
		receivedPayloads = append(receivedPayloads, payload)

		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Fatalf("ResponseWriter does not implement Flusher")
		}

		if count == 1 {
			// 第 1 轮：先输出一段正常报告，然后连续复读 repeatedPattern 3 次触发熔断
			normalPrefix := "#### 1. 【单组件时序状态恶化推演】\n日志在 10:00:00 记录到首个异常。\n"
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"%s\"}}]}\n\n", strings.ReplaceAll(normalPrefix, "\n", "\\n"))
			flusher.Flush()

			for i := 0; i < 3; i++ {
				fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"%s\"}}]}\n\n", strings.ReplaceAll(repeatedPattern, "\n", "\\n"))
				flusher.Flush()
			}
			fmt.Fprintf(w, "data: [DONE]\n\n")
			flusher.Flush()
		} else if count == 2 {
			// 第 2 轮自愈重试：大模型接收到扰动与推进指令，输出后文并正常结束
			recoveredSuffix := "#### 2. 【根本原因深入剖析 (RCA)】\n网卡驱动由于物理链路抖动导致丢包。\n\n#### 3. 【对分布式集群系统的波及风险评估】\n对等节点触发备份路由，业务无中断。"
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{\"content\":\"%s\"},\"finish_reason\":\"stop\"}]}\n\n", strings.ReplaceAll(recoveredSuffix, "\n", "\\n"))
			flusher.Flush()
			fmt.Fprintf(w, "data: [DONE]\n\n")
			flusher.Flush()
		}
	}))
	defer ts.Close()

	client := NewClient(model.AIConfig{
		Provider:   "openai",
		BaseURL:    ts.URL,
		Model:      "deepseek-r1:70b",
		MaxTokens:  4096,
		TimeoutSec: 10,
	})

	var fullStreamOutput strings.Builder
	err := client.StreamChat(context.Background(), "请分析单文件异常", AssemblyResult{}, func(chunk string) error {
		fullStreamOutput.WriteString(chunk)
		return nil
	})

	if err != nil {
		t.Fatalf("StreamChat 执行失败: %v", err)
	}

	// 1. 验证发起了 2 次请求 (第 1 次检测到 loop，第 2 次触发自愈重试)
	if atomic.LoadInt32(&requestCount) != 2 {
		t.Fatalf("预期发起 2 次请求 (自愈重试)，实际发起次数: %d", requestCount)
	}

	// 2. 验证第 2 次请求的 Temperature 提升至 0.65，存在惩罚提升至 0.6
	if len(receivedPayloads) >= 2 {
		temp, _ := receivedPayloads[1]["temperature"].(float64)
		if temp < 0.6 {
			t.Errorf("预期第 2 轮重试温度提升至 >= 0.6, 实际: %v", temp)
		}
		pres, _ := receivedPayloads[1]["presence_penalty"].(float64)
		if pres < 0.5 {
			t.Errorf("预期第 2 轮重试 presence_penalty 提升至 >= 0.5, 实际: %v", pres)
		}
	}

	// 3. 验证最终交付的流式输出中包含自愈感知提示和完整的第 2、第 3 章节
	combined := fullStreamOutput.String()
	if !strings.Contains(combined, "系统自愈感知") {
		t.Errorf("缺失系统自愈感知提示: %s", combined)
	}
	if !strings.Contains(combined, "#### 2. 【根本原因深入剖析 (RCA)】") {
		t.Errorf("缺失第 2 章节自愈内容: %s", combined)
	}
	if !strings.Contains(combined, "#### 3. 【对分布式集群系统的波及风险评估】") {
		t.Errorf("缺失第 3 章节自愈内容: %s", combined)
	}
}
