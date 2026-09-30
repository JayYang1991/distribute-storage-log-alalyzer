package ai

import (
	"strings"
	"testing"
)

func TestStreamLoopDetector_NormalText(t *testing.T) {
	d := NewStreamLoopDetector()

	chunks := []string{
		"根据系统日志分析，该节点的网络接口在 17:35:18 出现了短暂抖动。\n",
		"经对比核心业务指标，发现上游客户端超时主要是因为消息重试导致的连接池耗尽。\n",
		"建议执行以下排查命令检查 TCP 连接状态：netstat -s | grep -i listen\n",
	}

	for _, c := range chunks {
		isLoop, _ := d.Feed(c)
		if isLoop {
			t.Fatalf("预期正常文本不应触发熔断，但触发了熔断: chunk=%s", c)
		}
	}
}

func TestStreamLoopDetector_MarkdownDividers(t *testing.T) {
	d := NewStreamLoopDetector()

	chunks := []string{
		"----------------------------------------------------------------------\n",
		"======================================================================\n",
		"**********************************************************************\n",
	}

	for _, c := range chunks {
		isLoop, _ := d.Feed(c)
		if isLoop {
			t.Fatalf("纯标点分割线不应触发死循环熔断，但触发了: %s", c)
		}
	}
}

func TestStreamLoopDetector_DegenerationLoopDetection(t *testing.T) {
	d := NewStreamLoopDetector()

	repeatedParagraph := "网络连接在17:35:18开始出现keepAlive失败，消息处理函数为空，链路状态异常，消息发送耗时从正常水平飙升到4.7秒，消息确认失败，Ping测试100%丢包，连接超时。这表明网络连接在17:35:18开始出现严重问题，导致消息无法正常处理和确认，最终造成连接超时。\n"

	// 模拟流式分片推送第 1 次
	for _, chunk := range splitIntoChunks(repeatedParagraph, 10) {
		isLoop, _ := d.Feed(chunk)
		if isLoop {
			t.Fatalf("第 1 次重复不应触发")
		}
	}

	// 模拟流式分片推送第 2 次
	for _, chunk := range splitIntoChunks(repeatedParagraph, 10) {
		isLoop, _ := d.Feed(chunk)
		if isLoop {
			t.Fatalf("第 2 次重复不应触发")
		}
	}

	// 模拟流式分片推送第 3 次
	triggered := false
	var alert string
	for _, chunk := range splitIntoChunks(repeatedParagraph, 10) {
		isLoop, msg := d.Feed(chunk)
		if isLoop {
			triggered = true
			alert = msg
			break
		}
	}

	if !triggered {
		t.Fatalf("第 3 次重复应该触发熔断，但未触发")
	}

	if !strings.Contains(alert, "检测到大模型输出陷入自回归解码退化死循环") {
		t.Fatalf("提示信息不符合预期: %s", alert)
	}

	if !d.IsTriggered() {
		t.Fatalf("IsTriggered 应为 true")
	}
}

func splitIntoChunks(s string, chunkSize int) []string {
	var chunks []string
	runes := []rune(s)
	for i := 0; i < len(runes); i += chunkSize {
		end := i + chunkSize
		if end > len(runes) {
			end = len(runes)
		}
		chunks = append(chunks, string(runes[i:end]))
	}
	return chunks
}
