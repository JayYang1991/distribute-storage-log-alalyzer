package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestChatSessionPersistenceIsolationAndReset(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-session-mem-secret"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled: true,
		Secret:  gwSecret,
	}

	bob := &model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	}
	admin := &model.User{
		Username: "admin", Role: model.RoleAdmin, Status: "active",
	}
	_ = st.SaveUser(bob)

	// Record turns across distinct sessions: Group A, Group B, Direct Chat, and Thread T1 in Group A.
	reqA := model.ChatInboundRequest{Channel: "wecom", GroupID: "grp-a", MessageID: "ma-1", SenderID: "bob", Mentioned: true}
	reqAThr := model.ChatInboundRequest{Channel: "wecom", GroupID: "grp-a", ThreadID: "thr-1", MessageID: "mat-1", SenderID: "bob", Mentioned: true}
	reqB := model.ChatInboundRequest{Channel: "wecom", GroupID: "grp-b", MessageID: "mb-1", SenderID: "bob", Mentioned: true}
	reqDM := model.ChatInboundRequest{Channel: "wecom", GroupID: "dm:bob", ChatType: "direct", MessageID: "mdm-1", SenderID: "bob"}

	srv.recordChatSessionTurn(reqA, "帮我看下 arc-a1 的日志", model.ChatInboundResponse{OK: true, Action: "report", ReplyText: "arc-a1 发现 3 条 FATAL", ArchiveIDs: []string{"arc-a1"}}, nil)
	srv.recordChatSessionTurn(reqAThr, "这个话题排查 job-t1", model.ChatInboundResponse{OK: true, Action: "task_created", ReplyText: "已启动 job-t1", JobID: "job-t1"}, nil)
	srv.recordChatSessionTurn(reqB, "帮我看下 arc-b1", model.ChatInboundResponse{OK: true, Action: "report", ReplyText: "arc-b1 健康分 95", ArchiveIDs: []string{"arc-b1"}}, nil)
	srv.recordChatSessionTurn(reqDM, "私聊查一下 job-dm1", model.ChatInboundResponse{OK: true, Action: "task_created", ReplyText: "已启动 job-dm1", JobID: "job-dm1"}, nil)

	// Even with empty Bridge RecentMessages, Manager store preserves each session independently.
	sessA, err := st.GetChatSession("wecom", "grp-a", "")
	if err != nil || sessA == nil || sessA.ActiveArchiveID != "arc-a1" || len(sessA.Turns) != 1 {
		t.Fatalf("unexpected sessA: %+v err=%v", sessA, err)
	}
	sessAThr, _ := st.GetChatSession("wecom", "grp-a", "thr-1")
	if sessAThr == nil || sessAThr.ActiveJobID != "job-t1" || sessAThr.ActiveArchiveID != "" {
		t.Fatalf("thread session should be isolated from group root: %+v", sessAThr)
	}
	sessB, _ := st.GetChatSession("wecom", "grp-b", "")
	if sessB == nil || sessB.ActiveArchiveID != "arc-b1" || len(sessB.Turns) != 1 {
		t.Fatalf("unexpected sessB: %+v", sessB)
	}
	sessDM, _ := st.GetChatSession("wecom", "dm:bob", "")
	if sessDM == nil || sessDM.ActiveJobID != "job-dm1" || sessDM.ActiveArchiveID != "" {
		t.Fatalf("unexpected sessDM: %+v", sessDM)
	}

	// Verify im_get_context exposes session_memory for the current IM session.
	imSess := &chatEphemeralMCPSession{InboundReq: reqA, User: bob}
	ctxRes, err := srv.mcpIMGetContext(withChatMCPSession(context.Background(), imSess), bob, map[string]interface{}{})
	if err != nil {
		t.Fatalf("mcpIMGetContext failed: %v", err)
	}
	resMap := ctxRes.(map[string]interface{})
	mem, ok := resMap["session_memory"].(map[string]interface{})
	if !ok || mem["active_archive_id"] != "arc-a1" {
		t.Fatalf("expected session_memory with active_archive_id=arc-a1, got %+v", resMap["session_memory"])
	}

	// /new shortcut resets grp-a only, leaving grp-b, thread thr-1, and DM intact.
	newBody, _ := json.Marshal(map[string]interface{}{
		"channel": "wecom", "group_id": "grp-a", "message_id": "ma-new", "sender_id": "bob", "text": "@bot /new", "mentioned": true,
	})
	httpReq := httptest.NewRequest(http.MethodPost, "/api/chat/v1/inbound", bytes.NewReader(newBody))
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Chat-Gateway-Secret", gwSecret)
	w := httptest.NewRecorder()
	srv.Handler().ServeHTTP(w, httpReq)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "session_reset") {
		t.Fatalf("expected /new session_reset response, got %d: %s", w.Code, w.Body.String())
	}
	afterA, _ := st.GetChatSession("wecom", "grp-a", "")
	if afterA == nil || afterA.ActiveArchiveID != "" || len(afterA.Turns) != 0 || afterA.ResetAt.IsZero() {
		t.Fatalf("expected grp-a reset, got %+v", afterA)
	}
	afterB, _ := st.GetChatSession("wecom", "grp-b", "")
	if afterB == nil || afterB.ActiveArchiveID != "arc-b1" || len(afterB.Turns) != 1 {
		t.Fatalf("grp-b should remain untouched after /new in grp-a, got %+v", afterB)
	}

	// Natural language fallbackChatRoute also triggers session reset for grp-b.
	fbResp := srv.fallbackChatRoute(context.Background(), bob, model.ChatInboundRequest{
		Channel: "wecom", GroupID: "grp-b", MessageID: "mb-reset", SenderID: "bob", Mentioned: true,
	}, "请忘掉之前的对话，开启新话题", "", nil, nil, "ai_unavailable", nil)
	if fbResp.Action != "session_reset" {
		t.Fatalf("expected fallbackChatRoute session_reset, got %+v", fbResp)
	}
	afterBReset, _ := st.GetChatSession("wecom", "grp-b", "")
	if afterBReset == nil || afterBReset.ActiveArchiveID != "" || len(afterBReset.Turns) != 0 {
		t.Fatalf("expected grp-b cleared by fallback reset, got %+v", afterBReset)
	}

	// MCP reset_chat_session RBAC: non-admin cannot reset a different group or outside IM session.
	if _, err := srv.executeMCPTool(context.Background(), bob, "reset_chat_session", map[string]interface{}{"group_id": "dm:bob"}); err == nil {
		t.Fatal("expected non-admin outside IM session to be rejected")
	}
	if _, err := srv.executeMCPTool(withChatMCPSession(context.Background(), imSess), bob, "reset_chat_session", map[string]interface{}{"group_id": "dm:bob"}); err == nil {
		t.Fatal("expected non-admin inside grp-a to be rejected when targeting dm:bob")
	}
	// Non-admin can reset own current IM thread, and admin can reset any explicit session.
	if _, err := srv.executeMCPTool(withChatMCPSession(context.Background(), &chatEphemeralMCPSession{InboundReq: reqAThr, User: bob}), bob, "reset_chat_session", map[string]interface{}{}); err != nil {
		t.Fatalf("expected non-admin to reset own thread session: %v", err)
	}
	if _, err := srv.executeMCPTool(context.Background(), admin, "reset_chat_session", map[string]interface{}{"channel": "wecom", "group_id": "dm:bob"}); err != nil {
		t.Fatalf("expected admin to reset dm:bob: %v", err)
	}
	afterDM, _ := st.GetChatSession("wecom", "dm:bob", "")
	if afterDM == nil || afterDM.ActiveJobID != "" || len(afterDM.Turns) != 0 {
		t.Fatalf("expected dm:bob cleared by admin MCP reset, got %+v", afterDM)
	}
}

func TestChatSessionCompactionAndConcurrentResetGuard(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)

	compStarted := make(chan struct{}, 1)
	compRelease := make(chan struct{})
	var mu sync.Mutex
	var compCalls int
	srv.chatSessionCompactor = func(_ context.Context, _ string, _ string, evicted []model.ChatSessionTurn) (string, error) {
		mu.Lock()
		compCalls++
		call := compCalls
		mu.Unlock()
		if call == 1 {
			return "LLM摘要：已排查归档 arc-100 与任务 job-100，根因为磁盘队列打满。", nil
		}
		select {
		case compStarted <- struct{}{}:
		default:
		}
		<-compRelease
		return "STALE_SUMMARY_SHOULD_BE_DROPPED", nil
	}

	// Fill 9 turns (> chatSessionMaxHotTurns=8) to trigger deterministic + async LLM compaction.
	for i := 1; i <= chatSessionMaxHotTurns+1; i++ {
		arc := ""
		job := ""
		if i == 1 {
			arc = "arc-100"
			job = "job-100"
		}
		srv.recordChatSessionTurn(
			model.ChatInboundRequest{Channel: "im", GroupID: "grp-cmp", MessageID: "m-" + string(rune('a'+i)), SenderID: "bob"},
			"第 "+string(rune('0'+i))+" 轮提问",
			model.ChatInboundResponse{OK: true, Action: "report", ReplyText: "第 " + string(rune('0'+i)) + " 轮回复", ArchiveIDs: filterNonEmpty(arc), JobID: job},
			nil,
		)
	}

	// Wait briefly for async LLM compaction #1 to complete.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		sess, _ := st.GetChatSession("im", "grp-cmp", "")
		if sess != nil && strings.Contains(sess.RollingSummary, "LLM摘要") {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	sess, _ := st.GetChatSession("im", "grp-cmp", "")
	if sess == nil || len(sess.Turns) != chatSessionMaxHotTurns || sess.CompactedTurns != 1 {
		t.Fatalf("expected %d hot turns and CompactedTurns=1, got %+v", chatSessionMaxHotTurns, sess)
	}
	if !strings.Contains(sess.RollingSummary, "arc-100") || !strings.Contains(sess.RollingSummary, "job-100") {
		t.Fatalf("expected compacted summary to preserve arc-100 and job-100, got %q", sess.RollingSummary)
	}

	// Trigger compaction #2 and concurrently issue /new reset; stale summary must NOT overwrite reset session.
	srv.recordChatSessionTurn(
		model.ChatInboundRequest{Channel: "im", GroupID: "grp-cmp", MessageID: "m-over2", SenderID: "bob"},
		"触发第二次压缩",
		model.ChatInboundResponse{OK: true, Action: "report", ReplyText: "回复"},
		nil,
	)
	select {
	case <-compStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for second compaction to start")
	}
	_ = srv.handleChatSessionReset(nil, model.ChatInboundRequest{Channel: "im", GroupID: "grp-cmp", SenderID: "bob"})
	close(compRelease)
	time.Sleep(50 * time.Millisecond)

	afterReset, _ := st.GetChatSession("im", "grp-cmp", "")
	if afterReset == nil || afterReset.RollingSummary != "" || len(afterReset.Turns) != 0 {
		t.Fatalf("stale async compaction overwrote reset session: %+v", afterReset)
	}
}

func filterNonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}
