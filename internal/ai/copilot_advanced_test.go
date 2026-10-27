package ai

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestCopilot_LRU_And_TTL(t *testing.T) {
	cm := NewCopilotManager()
	cm.maxSessions = 3 // 设置为极小值方便测试 LRU 驱逐

	// 插入 3 个 session
	cm.GetOrCreateFileSession("user1", "arc1", "file1.log")
	cm.GetOrCreateFileSession("user1", "arc1", "file2.log")
	cm.GetOrCreateFileSession("user1", "arc1", "file3.log")

	if len(cm.sessions) != 3 {
		t.Fatalf("expected 3 sessions, got %d", len(cm.sessions))
	}

	// 访问 file1，使其成为最新访问
	cm.GetOrCreateFileSession("user1", "arc1", "file1.log")

	// 插入第 4 个 session，应该驱逐最旧未访问的 file2.log
	cm.GetOrCreateFileSession("user1", "arc1", "file4.log")

	if len(cm.sessions) != 3 {
		t.Fatalf("expected 3 sessions after eviction, got %d", len(cm.sessions))
	}

	keyFile2 := cm.SessionKey("user1", "arc1", "file2.log")
	if _, ok := cm.sessions[keyFile2]; ok {
		t.Errorf("expected file2.log to be evicted by LRU")
	}

	keyFile1 := cm.SessionKey("user1", "arc1", "file1.log")
	if _, ok := cm.sessions[keyFile1]; !ok {
		t.Errorf("expected file1.log to still exist")
	}

	// 测试 TTL 淘汰
	// 手动将 file1.log 的 LastAccessedAt 修改为 25 小时前
	sessFile1 := cm.sessions[keyFile1]
	sessFile1.LastAccessedAt = time.Now().Add(-25 * time.Hour)

	evicted := cm.SweepExpired(24 * time.Hour)
	if evicted != 1 {
		t.Errorf("expected 1 session evicted by TTL, got %d", evicted)
	}
	if _, ok := cm.sessions[keyFile1]; ok {
		t.Errorf("expected file1.log to be evicted by TTL")
	}
}

func TestCopilot_TurnAtomicity(t *testing.T) {
	cm := NewCopilotManager()

	msgs := []model.AICopilotMessage{
		{Role: "user", Content: "Q1: 为什么osd.0离线？"},
		{Role: "observation", Content: "tool check ping osd.0 failed"},
		{Role: "assistant", Content: "A1: 因为心跳超时。"},
		{Role: "user", Content: "Q2: 磁盘/dev/sda状态如何？"},
		{Role: "assistant", Content: "A2: 磁盘IO正常。"},
		{Role: "user", Content: "Q3: 那么是网卡问题吗？"},
		{Role: "assistant", Content: "A3: 确认网卡存在丢包。"},
	}

	turns := cm.ConvertMessagesToTurns(msgs)
	if len(turns) != 3 {
		t.Fatalf("expected 3 turns, got %d", len(turns))
	}

	// 检查第一轮 Turn 是否完整包含了 User + Observation + Assistant
	if turns[0].UserMessage != "Q1: 为什么osd.0离线？" {
		t.Errorf("unexpected turn 0 user msg: %s", turns[0].UserMessage)
	}
	if len(turns[0].ReActTraces) != 1 || turns[0].ReActTraces[0] != "tool check ping osd.0 failed" {
		t.Errorf("unexpected react traces: %+v", turns[0].ReActTraces)
	}
	if turns[0].AssistantAnswer != "A1: 因为心跳超时。" {
		t.Errorf("unexpected assistant answer: %s", turns[0].AssistantAnswer)
	}

	// 测试 50% 半折裁剪 (Turn 粒度)
	pruned := cm.PruneTurns50Percent(turns)
	if len(pruned) != 2 {
		t.Fatalf("expected 2 turns kept, got %d", len(pruned))
	}
	// 验证裁剪掉的是最旧的 Q1，保留了 Q2 和 Q3
	if pruned[0].UserMessage != "Q2: 磁盘/dev/sda状态如何？" {
		t.Errorf("expected Q2 kept as oldest in pruned, got %s", pruned[0].UserMessage)
	}
	if pruned[1].UserMessage != "Q3: 那么是网卡问题吗？" {
		t.Errorf("expected Q3 kept, got %s", pruned[1].UserMessage)
	}
}

func TestCopilot_AsyncRollingSummary(t *testing.T) {
	cm := NewCopilotManager()

	turns := []CopilotTurn{
		{
			UserMessage:     "检查网络",
			AssistantAnswer: "已排除网络问题，心跳正常 (osd.0#L120)。",
		},
		{
			UserMessage:     "检查物理磁盘",
			AssistantAnswer: "排查发现 /dev/nvme0n1 写入延迟严重超时达到 1500ms (osd.2#L58)。",
		},
		{
			UserMessage:     "下一步排查什么？",
			AssistantAnswer: "建议排查 NVMe 控制器锁竞争异常。",
		},
	}

	for _, turn := range turns {
		cm.AppendTurn("user1", "arc1", "ceph.log", turn)
	}
	cm.AsyncUpdateRollingSummary("user1", "arc1", "ceph.log", turns)

	// 等待后台异步提取
	var summary string
	for i := 0; i < 20; i++ {
		time.Sleep(20 * time.Millisecond)
		summary = cm.GetRollingSummary("user1", "arc1", "ceph.log")
		if summary != "" {
			break
		}
	}

	if summary == "" {
		t.Fatalf("expected rolling summary to be generated")
	}

	if !strings.Contains(summary, "osd.0#L120") {
		t.Errorf("expected summary to contain physical anchor osd.0#L120: %s", summary)
	}
	if !strings.Contains(summary, "osd.2#L58") {
		t.Errorf("expected summary to contain physical anchor osd.2#L58: %s", summary)
	}
	fmt.Printf("Generated Rolling Summary:\n%s\n", summary)
}
