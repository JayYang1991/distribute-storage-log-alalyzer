package store

import (
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestStore_CopilotSessionPersistence(t *testing.T) {
	st, cleanup := setupTestStore(t)
	defer cleanup()

	sessKey := "admin:arc_1001:ceph.log"
	sess := &model.AICopilotSessionData{
		Key:            sessKey,
		ArchiveID:      "arc_1001",
		FilePath:       "ceph.log",
		RollingSummary: "【已排除】: 网络正常(osd.0#L120)",
		Turns: []model.AICopilotTurn{
			{
				TurnID:          "turn-1",
				UserMessage:     "为什么 OSD 离线？",
				AssistantAnswer: "排查发现磁盘 I/O 阻塞超时。",
				EstimatedTokens: 50,
				Timestamp:       time.Now(),
			},
		},
	}

	// 1. 保存会话
	if err := st.SaveCopilotSession(sess); err != nil {
		t.Fatalf("SaveCopilotSession failed: %v", err)
	}
	if sess.Version != 1 {
		t.Errorf("expected version 1, got %d", sess.Version)
	}

	// 2. 读取会话
	loaded, err := st.GetCopilotSession(sessKey)
	if err != nil {
		t.Fatalf("GetCopilotSession failed: %v", err)
	}
	if loaded.Key != sessKey || len(loaded.Turns) != 1 {
		t.Errorf("unexpected loaded session: %+v", loaded)
	}
	if loaded.RollingSummary != sess.RollingSummary {
		t.Errorf("expected rolling summary %s, got %s", sess.RollingSummary, loaded.RollingSummary)
	}

	// 3. 乐观锁测试
	staleSess := &model.AICopilotSessionData{
		Key:       sessKey,
		Version:   0, // version 0 表示不带版本写入
		ArchiveID: "arc_1001",
	}
	if err := st.SaveCopilotSession(staleSess); err != nil {
		t.Fatalf("version 0 save should pass: %v", err)
	}

	// 4. 按 Archive 查询
	list, err := st.ListCopilotSessionsByArchive("arc_1001")
	if err != nil || len(list) != 1 {
		t.Errorf("expected 1 session for arc_1001, got %d, err: %v", len(list), err)
	}

	// 5. 删除会话
	if err := st.DeleteCopilotSession(sessKey); err != nil {
		t.Fatalf("DeleteCopilotSession failed: %v", err)
	}
	_, err = st.GetCopilotSession(sessKey)
	if err == nil {
		t.Errorf("expected error after delete, got nil")
	}
}
