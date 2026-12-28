package manager

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func setupChatInteractTestServer(t *testing.T) (*Server, string) {
	t.Helper()
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	const gwSecret = "test-gw-secret-interact"
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:      true,
		Secret:       gwSecret,
		PublicWebURL: "https://analyzer.test",
	}
	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})
	_ = st.SaveUser(&model.User{
		Username: "bob", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermSearchQuery},
	})
	return srv, gwSecret
}

func makeInteractSquadJob(id, owner, channel, groupID, threadID, rootStatus string) *model.DiagnosisJob {
	now := time.Now().UTC()
	return &model.DiagnosisJob{
		ID:                id,
		Kind:              "squad",
		Owner:             owner,
		Symptom:           "OSD slow write on rack-2",
		ArchiveID:         "arc-b",
		ExternalChannel:   channel,
		ExternalGroupID:   groupID,
		ExternalThreadID:  threadID,
		ExternalMessageID: "orig-" + id,
		Config: model.DiagnosisConfig{
			Agents: []model.DiagnosisAgent{
				{ID: "lead", Name: "Lead"},
				{ID: "worker", Name: "Worker"},
			},
		},
		Squad: &model.AgentSquad{
			ID:            "sq-1",
			Name:          "Storage Squad",
			LeaderAgentID: "lead",
			MemberIDs:     []string{"lead", "worker"},
		},
		Issues: []model.DiagnosisIssue{
			{
				ID:      "iss-root",
				Kind:    "root",
				AgentID: "lead",
				Title:   "Root",
				Status:  rootStatus,
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func makeInteractSoloJob(id, owner, channel, groupID, threadID, rootStatus string) *model.DiagnosisJob {
	now := time.Now().UTC()
	return &model.DiagnosisJob{
		ID:                id,
		Kind:              "solo",
		Owner:             owner,
		Symptom:           "Analyze timeout logs",
		ArchiveID:         "arc-b",
		DirectAgentID:     "lead",
		ExternalChannel:   channel,
		ExternalGroupID:   groupID,
		ExternalThreadID:  threadID,
		ExternalMessageID: "orig-" + id,
		SoloSessionGen:    1,
		Config: model.DiagnosisConfig{
			Agents: []model.DiagnosisAgent{
				{ID: "lead", Name: "Lead"},
			},
		},
		Issues: []model.DiagnosisIssue{
			{
				ID:      "iss-root",
				Kind:    "root",
				AgentID: "lead",
				Title:   "Solo Root",
				Status:  rootStatus,
			},
		},
		CreatedAt: now,
		UpdatedAt: now,
	}
}

func decodeChatResp(t *testing.T, body []byte) model.ChatInboundResponse {
	t.Helper()
	var resp model.ChatInboundResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		t.Fatalf("decode chat response failed: %v, body=%s", err, string(body))
	}
	return resp
}

func TestChatGatewayParseBlockingAnswers(t *testing.T) {
	singleJob := makeInteractSquadJob("task-parse-single", "alice", "im", "g1", "", "blocked")
	singleJob.Issues[0].Result = &model.DiagnosisFinding{
		BlockingQuestions: []model.DiagnosisBlockingQuestion{
			{
				ID:          "q1",
				Prompt:      "选择要优先排查的组件",
				Options:     []string{"OSD", "MON", "Network"},
				MultiSelect: true,
				AllowCustom: true,
			},
		},
	}

	// Single number.
	_, answers, echo := parseChatBlockingAnswers(singleJob, "2")
	if len(answers) != 1 || answers[0].ID != "q1" || !slices.Equal(answers[0].Values, []string{"MON"}) {
		t.Fatalf("single option parse mismatch: %+v", answers)
	}
	if !strings.Contains(echo, "MON") {
		t.Fatalf("expected echo to contain MON, got %q", echo)
	}

	// Multi-select comma separated.
	_, answers, _ = parseChatBlockingAnswers(singleJob, "1,2")
	if len(answers) != 1 || !slices.Equal(answers[0].Values, []string{"OSD", "MON"}) {
		t.Fatalf("multi-select parse mismatch: %+v", answers)
	}

	// Hybrid option + extra clue.
	guidance, answers, _ := parseChatBlockingAnswers(singleJob, "1，重点查 14:20 OSD 日志")
	if len(answers) != 1 || !slices.Equal(answers[0].Values, []string{"OSD"}) {
		t.Fatalf("hybrid option parse mismatch: %+v", answers)
	}
	if !strings.Contains(guidance, "重点查 14:20 OSD 日志") {
		t.Fatalf("expected hybrid guidance clue, got %q", guidance)
	}

	// Multi-question line-by-line reply.
	multiJob := makeInteractSquadJob("task-parse-multi", "alice", "im", "g1", "", "blocked")
	multiJob.Issues[0].Result = &model.DiagnosisFinding{
		BlockingQuestions: []model.DiagnosisBlockingQuestion{
			{
				ID:          "q1",
				Prompt:      "选择要优先排查的组件",
				Options:     []string{"OSD", "MON", "Network"},
				MultiSelect: true,
				AllowCustom: true,
			},
			{
				ID:      "q2",
				Prompt:  "故障是否仍在持续",
				Options: []string{"是", "否"},
			},
		},
	}
	_, answers, _ = parseChatBlockingAnswers(multiJob, "1: 1,3\n2: 是")
	if len(answers) != 2 {
		t.Fatalf("expected 2 answers for multi-Q reply, got %+v", answers)
	}
	if !slices.Equal(answers[0].Values, []string{"OSD", "Network"}) || !slices.Equal(answers[1].Values, []string{"是"}) {
		t.Fatalf("multi-Q answers mismatch: %+v", answers)
	}
}

func TestChatGatewayPublishEventsRichFormatting(t *testing.T) {
	srv, _ := setupChatInteractTestServer(t)

	// 1. Blocked with BlockingReason, BlockingResource, numbered options & [可多选].
	blockedJob := makeInteractSquadJob("task-ev-blocked", "alice", "im", "g-ev", "th-1", "blocked")
	blockedJob.Issues[0].Result = &model.DiagnosisFinding{
		BlockingReason:   "missing_time_window",
		BlockingResource: "arc-b/osd.log",
		BlockingQuestions: []model.DiagnosisBlockingQuestion{
			{ID: "q1", Prompt: "请选择排查方向", Options: []string{"OSD IO", "MON 选主"}, MultiSelect: true, AllowCustom: true},
		},
	}
	srv.publishChatJobEvent(blockedJob, "blocked", nil)

	// 2. Blocked without questions falls back to root.Error.
	blockedErrJob := makeInteractSquadJob("task-ev-blocked-err", "alice", "im", "g-ev", "", "blocked")
	blockedErrJob.Issues[0].Error = "archive credential expired"
	srv.publishChatJobEvent(blockedErrJob, "blocked", nil)

	// 3. Done Squad & Solo follow-up hints.
	doneSquad := makeInteractSquadJob("task-ev-done-sq", "alice", "im", "g-ev", "", "done")
	doneSquad.Issues[0].Result = &model.DiagnosisFinding{Summary: "OSD 2 IO stall"}
	srv.publishChatJobEvent(doneSquad, "done", nil)

	doneSolo := makeInteractSoloJob("task-ev-done-solo", "alice", "im", "g-ev", "", "done")
	doneSolo.Issues[0].Result = &model.DiagnosisFinding{Summary: "timeout root cause"}
	srv.publishChatJobEvent(doneSolo, "done", nil)

	// 4. Failed job retry hint.
	failedJob := makeInteractSquadJob("task-ev-failed", "alice", "im", "g-ev", "", "failed")
	failedJob.Issues[0].Error = "worker disconnected"
	srv.publishChatJobEvent(failedJob, "failed", nil)

	events, err := srv.store.ListChatOutboundEventsAfter(0, "", 20)
	if err != nil {
		t.Fatalf("ListChatOutboundEventsAfter failed: %v", err)
	}
	byJob := map[string]model.ChatOutboundEvent{}
	for _, ev := range events {
		byJob[ev.JobID] = ev
	}

	evB := byJob["task-ev-blocked"]
	for _, want := range []string{"missing_time_window", "arc-b/osd.log", "[可多选/可自定义]", "(1) OSD IO", "(2) MON 选主", "1,2", "重试", "取消"} {
		if !strings.Contains(evB.Text, want) {
			t.Fatalf("blocked event missing %q:\n%s", want, evB.Text)
		}
	}
	if !strings.Contains(byJob["task-ev-blocked-err"].Text, "archive credential expired") {
		t.Fatalf("expected root.Error fallback in blocked event:\n%s", byJob["task-ev-blocked-err"].Text)
	}
	if !strings.Contains(byJob["task-ev-done-sq"].Text, "@成员ID") {
		t.Fatalf("expected squad follow-up hint in done event:\n%s", byJob["task-ev-done-sq"].Text)
	}
	if !strings.Contains(byJob["task-ev-done-solo"].Text, "重置会话") {
		t.Fatalf("expected solo reset hint in done event:\n%s", byJob["task-ev-done-solo"].Text)
	}
	if !strings.Contains(byJob["task-ev-failed"].Text, "重试") {
		t.Fatalf("expected retry hint in failed event:\n%s", byJob["task-ev-failed"].Text)
	}
}

func TestChatGatewayMaintainActiveDiagnosesEmitsBlockedEvent(t *testing.T) {
	srv, _ := setupChatInteractTestServer(t)
	now := time.Now().UTC()
	// Squad root is in_progress while all non-root child stages are terminal (failed).
	// MaintainSquadQueues (squad.go:1832) deterministically transitions root to "blocked".
	job := makeInteractSquadJob("task-maint-blk", "alice", "im", "g-maint", "th-maint", "in_progress")
	job.Issues = append(job.Issues, model.DiagnosisIssue{
		ID:       "iss-stage-1",
		ParentID: "iss-root",
		Kind:     "squad_member",
		AgentID:  "worker",
		Title:    "Investigate",
		Status:   "failed",
		Error:    "worker crashed",
	})
	if err := srv.store.CreateDiagnosis(job); err != nil {
		t.Fatalf("CreateDiagnosis failed: %v", err)
	}

	srv.diagnosisMu.Lock()
	jobs, err := srv.store.ListDiagnoses()
	if err == nil {
		err = srv.maintainActiveDiagnosesLocked(jobs, nil, now, map[string]int{})
	}
	srv.diagnosisMu.Unlock()
	if err != nil {
		t.Fatalf("maintainActiveDiagnosesLocked failed: %v", err)
	}

	fresh, err := srv.store.GetDiagnosis(job.ID)
	if err != nil {
		t.Fatalf("GetDiagnosis failed: %v", err)
	}
	if len(fresh.Issues) == 0 || fresh.Issues[0].Status != "blocked" {
		t.Fatalf("expected root status transitioned to blocked, got issues=%+v", fresh.Issues)
	}
	events, err := srv.store.ListChatOutboundEventsAfter(0, "", 20)
	if err != nil {
		t.Fatalf("ListChatOutboundEventsAfter failed: %v", err)
	}
	var matched *model.ChatOutboundEvent
	for i := range events {
		if events[i].JobID == job.ID && events[i].Status == "blocked" {
			matched = &events[i]
			break
		}
	}
	if matched == nil {
		t.Fatalf("expected outbound IM blocked event for %s, got %+v", job.ID, events)
	}
	if !strings.Contains(matched.Text, "无可继续执行的阶段") {
		t.Fatalf("expected stalled error fallback text in blocked event, got:\n%s", matched.Text)
	}
}

func TestChatGatewayMultiTierBindingResolution(t *testing.T) {
	srv, gwSecret := setupChatInteractTestServer(t)

	// 1. ThreadID binding resolves reply without ReplyToMessageID.
	threadJob := makeInteractSquadJob("task-thread-1", "alice", "im", "g-thread", "th-abc", "blocked")
	threadJob.Issues[0].Result = &model.DiagnosisFinding{
		BlockingQuestions: []model.DiagnosisBlockingQuestion{{ID: "q1", Prompt: "选哪个？", Options: []string{"A", "B"}}},
	}
	if err := srv.store.CreateDiagnosis(threadJob); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SaveChatBinding(&model.ChatBindingRecord{
		ID:        "cbind-thread-1",
		Channel:   "im",
		GroupID:   "g-thread",
		ThreadID:  "th-abc",
		JobID:     threadJob.ID,
		Owner:     "alice",
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatal(err)
	}
	w := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-thread", ThreadID: "th-abc", MessageID: "m-th-1", SenderID: "alice", Text: "@bot 1", Mentioned: true,
	})
	resp := decodeChatResp(t, w.Body.Bytes())
	if resp.Action != "task_resumed" || resp.JobID != threadJob.ID {
		t.Fatalf("expected thread binding resume %s, got %+v", threadJob.ID, resp)
	}

	// 2. Quoted-text [task-xxx] fallback when ReplyToMessageID has no binding record.
	quoteJob := makeInteractSquadJob("task-quote-1", "alice", "im", "g-quote", "", "blocked")
	quoteJob.Issues[0].Result = &model.DiagnosisFinding{
		BlockingQuestions: []model.DiagnosisBlockingQuestion{{ID: "q1", Prompt: "继续吗？", Options: []string{"继续", "停止"}}},
	}
	if err := srv.store.CreateDiagnosis(quoteJob); err != nil {
		t.Fatal(err)
	}
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-quote", MessageID: "m-q-1", ReplyToMessageID: "unknown-bot-msg", QuotedMessage: &model.ChatQuotedMessage{Text: "[task-quote-1] 需要确认"}, SenderID: "alice", Text: "1", Mentioned: true,
	})
	resp = decodeChatResp(t, w.Body.Bytes())
	if resp.Action != "task_resumed" || resp.JobID != quoteJob.ID {
		t.Fatalf("expected quoted [task-...] fallback resume %s, got %+v", quoteJob.ID, resp)
	}

	// 3. Direct @bot auto-match single blocked task in same group (and do NOT hijack /health).
	autoJob := makeInteractSquadJob("task-auto-1", "alice", "im", "g-auto", "", "blocked")
	autoJob.Issues[0].Result = &model.DiagnosisFinding{
		BlockingQuestions: []model.DiagnosisBlockingQuestion{{ID: "q1", Prompt: "选节点", Options: []string{"node-1", "node-2"}}},
	}
	if err := srv.store.CreateDiagnosis(autoJob); err != nil {
		t.Fatal(err)
	}
	// /health must NOT be hijacked by blocked task auto-match.
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-auto", MessageID: "m-auto-health", SenderID: "alice", Text: "@bot /health", Mentioned: true,
	})
	resp = decodeChatResp(t, w.Body.Bytes())
	if resp.Action != "quick_query" {
		t.Fatalf("expected /health not hijacked by auto-match, got %+v", resp)
	}
	// Natural reply auto-matches the single blocked task.
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-auto", MessageID: "m-auto-2", SenderID: "alice", Text: "@bot 2", Mentioned: true,
	})
	resp = decodeChatResp(t, w.Body.Bytes())
	if resp.Action != "task_resumed" || resp.JobID != autoJob.ID || !strings.Contains(resp.ReplyText, "已自动关联任务") {
		t.Fatalf("expected auto-match resume for %s, got %+v", autoJob.ID, resp)
	}

	// 4. Two blocked tasks in same group -> disambiguation clarify.
	b1 := makeInteractSquadJob("task-amb-1", "alice", "im", "g-amb", "", "blocked")
	b2 := makeInteractSquadJob("task-amb-2", "alice", "im", "g-amb", "", "blocked")
	_ = srv.store.CreateDiagnosis(b1)
	_ = srv.store.CreateDiagnosis(b2)
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-amb", MessageID: "m-amb-1", SenderID: "alice", Text: "@bot 确认继续", Mentioned: true,
	})
	resp = decodeChatResp(t, w.Body.Bytes())
	if resp.Action != "clarify" || !strings.Contains(resp.ReplyText, "task-amb-1") || !strings.Contains(resp.ReplyText, "task-amb-2") {
		t.Fatalf("expected clarify disambiguation for 2 blocked tasks, got %+v", resp)
	}
}

func TestChatGatewayFullLifecycleInteractionsAndSlashCommands(t *testing.T) {
	srv, gwSecret := setupChatInteractTestServer(t)

	// helper to bind bot message ID to a job
	bindMsg := func(msgID string, job *model.DiagnosisJob) {
		t.Helper()
		if err := srv.store.CreateDiagnosis(job); err != nil {
			t.Fatal(err)
		}
		if err := srv.store.SaveChatBinding(&model.ChatBindingRecord{
			ID:           "cbind-" + msgID,
			Channel:      job.ExternalChannel,
			GroupID:      job.ExternalGroupID,
			ThreadID:     job.ExternalThreadID,
			BotMessageID: msgID,
			JobID:        job.ID,
			Owner:        job.Owner,
			CreatedAt:    time.Now().UTC(),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Done Squad follow-up: non-owner gets forbidden; owner reopens root; @worker injects stage.
	doneSq := makeInteractSquadJob("task-done-sq", "alice", "im", "g-life", "", "done")
	doneSq.Issues[0].Result = &model.DiagnosisFinding{Summary: "done summary"}
	bindMsg("bot-done-sq", doneSq)

	w := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-life", MessageID: "m-bob-forbid", ReplyToMessageID: "bot-done-sq", SenderID: "bob", Text: "请再查一下网络", Mentioned: true,
	})
	if resp := decodeChatResp(t, w.Body.Bytes()); resp.Action != "forbidden" {
		t.Fatalf("expected forbidden for non-owner bob, got %+v", resp)
	}

	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-life", MessageID: "m-sq-fu", ReplyToMessageID: "bot-done-sq", SenderID: "alice", Text: "继续排查昨天 23 点左右的丢包", Mentioned: true,
	})
	if resp := decodeChatResp(t, w.Body.Bytes()); resp.Action != "squad_followup_sent" {
		t.Fatalf("expected squad_followup_sent, got %+v", resp)
	}
	reloaded, _ := srv.store.GetDiagnosis(doneSq.ID)
	if len(reloaded.Issues) == 0 || reloaded.Issues[0].Status == "done" {
		t.Fatalf("expected done squad root reopened, got status=%v", reloaded.Issues[0].Status)
	}

	doneSq2 := makeInteractSquadJob("task-done-sq2", "alice", "im", "g-life", "", "done")
	bindMsg("bot-done-sq2", doneSq2)
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-life", MessageID: "m-sq-inj", ReplyToMessageID: "bot-done-sq2", SenderID: "alice", Text: "@worker 检查 nvme0n1 io_hang", Mentioned: true,
	})
	if resp := decodeChatResp(t, w.Body.Bytes()); resp.Action != "stage_injected" {
		t.Fatalf("expected stage_injected on done squad @worker, got %+v", resp)
	}

	// 2. Failed Squad & Solo retry (plain and with clues).
	failedSq := makeInteractSquadJob("task-fail-sq", "alice", "im", "g-life", "", "failed")
	failedSq.Issues[0].Error = "timeout"
	bindMsg("bot-fail-sq", failedSq)
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-life", MessageID: "m-fail-sq", ReplyToMessageID: "bot-fail-sq", SenderID: "alice", Text: "重试", Mentioned: true,
	})
	if resp := decodeChatResp(t, w.Body.Bytes()); resp.Action != "task_retried" {
		t.Fatalf("expected task_retried for failed squad, got %+v", resp)
	}

	failedSolo := makeInteractSoloJob("task-fail-solo", "alice", "im", "g-life", "", "failed")
	bindMsg("bot-fail-solo", failedSolo)
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-life", MessageID: "m-fail-solo", ReplyToMessageID: "bot-fail-solo", SenderID: "alice", Text: "重点看 mon 选举抖动", Mentioned: true,
	})
	if resp := decodeChatResp(t, w.Body.Bytes()); resp.Action != "solo_turn_sent" {
		t.Fatalf("expected solo_turn_sent for failed solo with clue, got %+v", resp)
	}

	// 3. In-progress Squad: status, steer, preempt, directive, @worker inject.
	runSq := makeInteractSquadJob("task-run-sq", "alice", "im", "g-life", "", "in_progress")
	runSq.Issues = append(runSq.Issues, model.DiagnosisIssue{
		ID:       "iss-active",
		ParentID: "iss-root",
		Kind:     "squad_member",
		AgentID:  "worker",
		Title:    "Active stage",
		Status:   "in_progress",
	})
	bindMsg("bot-run-sq", runSq)

	for _, tc := range []struct {
		msgID  string
		text   string
		action string
	}{
		{"m-st", "状态", "task_status"},
		{"m-steer", "新线索：OSD.12 磁盘 SMART 报错", "task_steered"},
		{"m-dir", "强指令：必须让 worker 检查心跳延迟", "directive_added"},
		{"m-inj", "@worker 补充排查 TCP 重传", "stage_injected"},
		{"m-bot-inj", "@bot @worker 补充排查 RPC 超时", "stage_injected"},
		{"m-preempt", "抢占：改查主备切换时间线", "task_steered"},
	} {
		w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
			Channel: "im", GroupID: "g-life", MessageID: tc.msgID, ReplyToMessageID: "bot-run-sq", SenderID: "alice", Text: tc.text, Mentioned: true,
		})
		if resp := decodeChatResp(t, w.Body.Bytes()); resp.Action != tc.action {
			t.Fatalf("case %s (%q): expected action=%s, got %+v", tc.msgID, tc.text, tc.action, resp)
		}
	}

	// 4. Solo reset session & cancel active turn.
	doneSolo := makeInteractSoloJob("task-solo-reset", "alice", "im", "g-life", "", "done")
	bindMsg("bot-solo-reset", doneSolo)
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-life", MessageID: "m-solo-reset", ReplyToMessageID: "bot-solo-reset", SenderID: "alice", Text: "重置会话：从头检查网络抖动", Mentioned: true,
	})
	if resp := decodeChatResp(t, w.Body.Bytes()); resp.Action != "solo_turn_sent" {
		t.Fatalf("expected solo_turn_sent on reset, got %+v", resp)
	}
	reloadedSolo, _ := srv.store.GetDiagnosis(doneSolo.ID)
	if reloadedSolo.SoloSessionGen <= doneSolo.SoloSessionGen {
		t.Fatalf("expected SoloSessionGen incremented from %d, got %d", doneSolo.SoloSessionGen, reloadedSolo.SoloSessionGen)
	}

	runSolo := makeInteractSoloJob("task-solo-active", "alice", "im", "g-life", "", "in_progress")
	runSolo.Issues = append(runSolo.Issues, model.DiagnosisIssue{
		ID:       "iss-solo-turn",
		ParentID: "iss-root",
		Kind:     "solo_expert",
		AgentID:  "lead",
		Title:    "Running turn",
		Status:   "in_progress",
	})
	bindMsg("bot-solo-active", runSolo)
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-life", MessageID: "m-solo-cancel", ReplyToMessageID: "bot-solo-active", SenderID: "alice", Text: "取消本轮", Mentioned: true,
	})
	if resp := decodeChatResp(t, w.Body.Bytes()); resp.Action != "solo_turn_cancelled" {
		t.Fatalf("expected solo_turn_cancelled, got %+v", resp)
	}

	// 5. Explicit slash commands /reply, /steer, /retry.
	slashBlk := makeInteractSquadJob("task-slash-blk", "alice", "im", "g-slash", "", "blocked")
	slashBlk.Issues[0].Result = &model.DiagnosisFinding{
		BlockingQuestions: []model.DiagnosisBlockingQuestion{{ID: "q1", Prompt: "选一个", Options: []string{"optA", "optB"}}},
	}
	_ = srv.store.CreateDiagnosis(slashBlk)
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-slash", MessageID: "m-slash-reply", SenderID: "alice", Text: "/reply task-slash-blk 1", Mentioned: true,
	})
	if resp := decodeChatResp(t, w.Body.Bytes()); resp.Action != "task_resumed" || resp.JobID != slashBlk.ID {
		t.Fatalf("expected /reply task_resumed, got %+v", resp)
	}

	slashRun := makeInteractSquadJob("task-slash-run", "alice", "im", "g-slash", "", "in_progress")
	_ = srv.store.CreateDiagnosis(slashRun)
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-slash", MessageID: "m-slash-steer", SenderID: "alice", Text: "/steer task-slash-run 补充查看网卡丢包", Mentioned: true,
	})
	if resp := decodeChatResp(t, w.Body.Bytes()); resp.Action != "task_steered" || resp.JobID != slashRun.ID {
		t.Fatalf("expected /steer task_steered, got %+v", resp)
	}

	slashFail := makeInteractSquadJob("task-slash-fail", "alice", "im", "g-slash", "", "failed")
	_ = srv.store.CreateDiagnosis(slashFail)
	w = doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, model.ChatInboundRequest{
		Channel: "im", GroupID: "g-slash", MessageID: "m-slash-retry", SenderID: "alice", Text: "/retry task-slash-fail", Mentioned: true,
	})
	if resp := decodeChatResp(t, w.Body.Bytes()); resp.Action != "task_retried" || resp.JobID != slashFail.ID {
		t.Fatalf("expected /retry task_retried, got %+v", resp)
	}
}

func TestChatGatewayMCPRerunReopensDoneSquadAndCoreTools(t *testing.T) {
	srv, _ := setupChatInteractTestServer(t)
	alice, err := srv.store.GetUserByUsername("alice")
	if err != nil {
		t.Fatal(err)
	}

	// Core tools include interactive control tools.
	for _, want := range []string{"answer_blocking_question", "send_solo_turn", "rerun_task"} {
		if !slices.Contains(chatGatewayCoreTools, want) {
			t.Fatalf("expected %s in chatGatewayCoreTools", want)
		}
	}

	// Friendly IM formatting for interactive MCP tools.
	for _, tc := range []struct {
		tool string
		want string
	}{
		{"answer_blocking_question", "task-fmt-1"},
		{"send_solo_turn", "task-fmt-1"},
		{"rerun_task", "task-fmt-1"},
		{"post_task_comment", "task-fmt-1"},
	} {
		reply, link := srv.formatChatMCPToolResult(tc.tool, map[string]interface{}{"ok": true, "job_id": "task-fmt-1"})
		if !strings.Contains(reply, tc.want) || !strings.Contains(link, "task-fmt-1") {
			t.Fatalf("tool %s format mismatch: reply=%q link=%q", tc.tool, reply, link)
		}
	}

	// MCP rerun_task reopens a done Squad task when guidance is provided.
	doneSq := makeInteractSquadJob("task-mcp-reopen", "alice", "im", "g-mcp", "", "done")
	doneSq.Issues[0].Result = &model.DiagnosisFinding{Summary: "initial conclusion"}
	if err := srv.store.CreateDiagnosis(doneSq); err != nil {
		t.Fatal(err)
	}
	res, err := srv.executeMCPTool(context.Background(), alice, "rerun_task", map[string]interface{}{
		"job_id":   doneSq.ID,
		"guidance": "补充查一下 MDS 元数据锁竞争",
	})
	if err != nil {
		t.Fatalf("executeMCPTool rerun_task failed: %v", err)
	}
	rm, ok := res.(map[string]interface{})
	if !ok || rm["job_id"] != doneSq.ID {
		t.Fatalf("expected job_id in rerun_task response, got %#v", res)
	}
	reloaded, err := srv.store.GetDiagnosis(doneSq.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.Issues) == 0 || reloaded.Issues[0].Status == "done" {
		t.Fatalf("expected done squad task reopened by MCP rerun_task, got status=%v", reloaded.Issues[0].Status)
	}
}
