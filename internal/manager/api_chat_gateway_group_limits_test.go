package manager

import (
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func newGroupLimitTestServer(t *testing.T) (*Server, *store.Store) {
	t.Helper()
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	return srv, st
}

func TestChatGatewayGroupLimits_DefaultsAndUnlimited(t *testing.T) {
	var cfg model.ChatGatewayConfig
	if got := cfg.EffectiveMaxActiveUploadsPerGroup(); got != 1 {
		t.Fatalf("default MaxActiveUploadsPerGroup = %d, want 1", got)
	}
	if got := cfg.EffectiveMaxActiveTasksPerGroup(); got != 1 {
		t.Fatalf("default MaxActiveTasksPerGroup = %d, want 1", got)
	}

	zero := 0
	cfg.MaxActiveUploadsPerGroup = &zero
	cfg.MaxActiveTasksPerGroup = &zero
	if got := cfg.EffectiveMaxActiveUploadsPerGroup(); got != 0 {
		t.Fatalf("explicit 0 MaxActiveUploadsPerGroup = %d, want 0 (unlimited)", got)
	}
	if got := cfg.EffectiveMaxActiveTasksPerGroup(); got != 0 {
		t.Fatalf("explicit 0 MaxActiveTasksPerGroup = %d, want 0 (unlimited)", got)
	}
}

func TestChatGatewayGroupLimits_DiagnosisSlotAndBlockedHint(t *testing.T) {
	srv, st := newGroupLimitTestServer(t)
	cfg := model.ChatGatewayConfig{} // defaults: 1 upload, 1 task

	// Empty group allows task.
	if msg, ok := srv.checkGroupDiagnosisSlot("feishu", "grp-1", cfg); !ok || msg != "" {
		t.Fatalf("expected empty group allowed, got ok=%v msg=%q", ok, msg)
	}

	// Save an in_progress task in grp-1.
	inProg := &model.DiagnosisJob{
		ID:              "task-inprog-1",
		Owner:           "alice",
		ExternalChannel: "feishu",
		ExternalGroupID: "grp-1",
		CreatedAt:       time.Now().UTC().Add(-2 * time.Minute),
		Issues:          []model.DiagnosisIssue{{ID: "iss-1", Title: "抓包丢包排查", Status: "in_progress"}},
	}
	if err := st.CreateDiagnosis(inProg); err != nil {
		t.Fatalf("CreateDiagnosis failed: %v", err)
	}

	// Same group blocked with task ID, owner, status, and cancel guidance.
	msg, ok := srv.checkGroupDiagnosisSlot("feishu", "grp-1", cfg)
	if ok {
		t.Fatalf("expected grp-1 blocked when in_progress task exists")
	}
	for _, want := range []string{"task-inprog-1", "alice", "in_progress", "取消任务 task-inprog-1"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("conflict msg missing %q: %s", want, msg)
		}
	}

	// Different group is NOT blocked.
	if msg2, ok2 := srv.checkGroupDiagnosisSlot("feishu", "grp-2", cfg); !ok2 || msg2 != "" {
		t.Fatalf("expected grp-2 allowed, got ok=%v msg=%q", ok2, msg2)
	}

	// Unlimited (0) allows grp-1 even with active task.
	zero := 0
	unlimitedCfg := model.ChatGatewayConfig{MaxActiveTasksPerGroup: &zero}
	if msg3, ok3 := srv.checkGroupDiagnosisSlot("feishu", "grp-1", unlimitedCfg); !ok3 || msg3 != "" {
		t.Fatalf("expected unlimited config to allow grp-1, got ok=%v msg=%q", ok3, msg3)
	}

	// Blocked task ALSO counts as occupying the slot and hints confirm/continue or cancel.
	if err := st.UpdateDiagnosis(inProg.ID, func(j *model.DiagnosisJob) error {
		j.Issues[0].Status = "blocked"
		return nil
	}); err != nil {
		t.Fatalf("UpdateDiagnosis blocked failed: %v", err)
	}
	blockedMsg, blockedOK := srv.checkGroupDiagnosisSlot("feishu", "grp-1", cfg)
	if blockedOK {
		t.Fatalf("expected blocked task to occupy grp-1 slot")
	}
	for _, want := range []string{"等待确认", "确认", "继续", "取消任务 task-inprog-1"} {
		if !strings.Contains(blockedMsg, want) {
			t.Fatalf("blocked conflict msg missing %q: %s", want, blockedMsg)
		}
	}
}

func TestChatGatewayGroupLimits_UploadSlotLifecycleAndDiagnosisAllowsUpload(t *testing.T) {
	srv, st := newGroupLimitTestServer(t)
	cfg := model.ChatGatewayConfig{PipelineUploadTimeoutSec: 300}

	// Active diagnosis in grp-1 must NOT block pure upload reservation (supplemental log upload).
	if err := st.CreateDiagnosis(&model.DiagnosisJob{
		ID:              "task-running-1",
		Owner:           "alice",
		ExternalChannel: "feishu",
		ExternalGroupID: "grp-1",
		CreatedAt:       time.Now().UTC(),
		Issues:          []model.DiagnosisIssue{{ID: "iss-1", Title: "active diag", Status: "in_progress"}},
	}); err != nil {
		t.Fatalf("CreateDiagnosis failed: %v", err)
	}

	tok1, conflict1, reused1 := srv.reserveGroupUploadSlot("feishu", "grp-1", "alice", "bridge_action", "cact-1", cfg, false)
	if conflict1 != "" || tok1 == "" || reused1 {
		t.Fatalf("expected pure upload allowed during active diagnosis, got tok=%q conflict=%q reused=%v", tok1, conflict1, reused1)
	}

	// Second upload in same group by another user is blocked.
	_, conflict2, _ := srv.reserveGroupUploadSlot("feishu", "grp-1", "bob", "bridge_action", "cact-2", cfg, false)
	if conflict2 == "" || !strings.Contains(conflict2, "alice") || !strings.Contains(conflict2, "重复上传") {
		t.Fatalf("expected second upload blocked with owner hint, got %q", conflict2)
	}

	// Same user's bridge HTTP follow-through attaches to its own reservation cleanly.
	tokHTTP, conflictHTTP, reusedHTTP := srv.reserveGroupUploadSlot("feishu", "grp-1", "alice", "http_upload", "", cfg, true)
	if conflictHTTP != "" || !reusedHTTP || tokHTTP != tok1 {
		t.Fatalf("expected HTTP follow-through to reuse slot, got tok=%q conflict=%q reused=%v", tokHTTP, conflictHTTP, reusedHTTP)
	}

	// Different group is NOT blocked.
	tokOther, conflictOther, _ := srv.reserveGroupUploadSlot("feishu", "grp-2", "bob", "bridge_action", "cact-3", cfg, false)
	if conflictOther != "" || tokOther == "" {
		t.Fatalf("expected grp-2 upload allowed, got tok=%q conflict=%q", tokOther, conflictOther)
	}

	// Releasing cact-1 frees grp-1 immediately.
	srv.releaseGroupUploadActionSlot("feishu", "grp-1", "cact-1")
	tokAfter, conflictAfter, _ := srv.reserveGroupUploadSlot("feishu", "grp-1", "bob", "bridge_action", "cact-4", cfg, false)
	if conflictAfter != "" || tokAfter == "" {
		t.Fatalf("expected grp-1 upload allowed after release, got tok=%q conflict=%q", tokAfter, conflictAfter)
	}

	// Expired reservation is automatically pruned.
	key := chatGroupSlotKey("feishu", "grp-1")
	srv.chatGroupSlotMu.Lock()
	for i := range srv.chatActiveUploads[key] {
		srv.chatActiveUploads[key][i].ExpiresAt = time.Now().UTC().Add(-time.Second)
	}
	srv.chatGroupSlotMu.Unlock()

	tokExp, conflictExp, _ := srv.reserveGroupUploadSlot("feishu", "grp-1", "carol", "bridge_action", "cact-5", cfg, false)
	if conflictExp != "" || tokExp == "" {
		t.Fatalf("expected expired upload slot to be pruned, got tok=%q conflict=%q", tokExp, conflictExp)
	}
}

func TestChatGatewayGroupLimits_PlanUploadAllowsPureButBlocksCombinedDuringDiagnosis(t *testing.T) {
	srv, st := newGroupLimitTestServer(t)
	_ = st.SaveChatGatewayConfig(&model.ChatGatewayConfig{Enabled: true, Secret: "s"})
	if err := st.CreateDiagnosis(&model.DiagnosisJob{
		ID:              "task-busy-1",
		Owner:           "alice",
		ExternalChannel: "feishu",
		ExternalGroupID: "grp-1",
		CreatedAt:       time.Now().UTC(),
		Issues:          []model.DiagnosisIssue{{ID: "iss-1", Title: "活跃诊断", Status: "blocked"}},
	}); err != nil {
		t.Fatalf("CreateDiagnosis failed: %v", err)
	}

	u := &model.User{Username: "bob", Role: model.RoleAdmin, Status: "active"}
	if err := st.SaveUser(u); err != nil {
		t.Fatalf("SaveUser failed: %v", err)
	}
	req := model.ChatInboundRequest{
		Channel:   "feishu",
		GroupID:   "grp-1",
		GroupName: "存储排查群",
		SenderID:  "bob",
		MessageID: "msg-1",
	}
	refs := []model.ChatFileRef{{
		RefID: "f-1",
		Name:  "extra.tar.gz",
		Size:  1024,
		Kind:  "archive",
	}}

	// Combined upload+diagnose is blocked up front because a blocked diagnosis occupies the group slot.
	combined := srv.planChatFileUpload(u, req, refs, false, "", "", "", "补充排查", &model.ChatBridgeUploadFollowUp{Kind: "solo", AgentID: "ag-1"}, "")
	if combined.Action != "rate_limited" {
		t.Fatalf("expected combined upload_and_diagnose rate_limited, got %q (%s)", combined.Action, combined.ReplyText)
	}
	if !strings.Contains(combined.ReplyText, "确认") || !strings.Contains(combined.ReplyText, "取消") {
		t.Fatalf("expected blocked hint in combined conflict reply, got %q", combined.ReplyText)
	}

	// Pure supplemental upload IS allowed while diagnosis is active.
	pure := srv.planChatFileUpload(u, req, refs, false, "", "", "", "", nil, "")
	if pure.Action != "upload_pending" || len(pure.BridgeActions) != 1 {
		t.Fatalf("expected pure supplemental upload allowed, got action=%q reply=%q", pure.Action, pure.ReplyText)
	}

	// A second pure upload while the first is pending is rate_limited.
	req2 := req
	req2.MessageID = "msg-2"
	pure2 := srv.planChatFileUpload(u, req2, refs, false, "", "", "", "", nil, "")
	if pure2.Action != "rate_limited" {
		t.Fatalf("expected second concurrent upload rate_limited, got action=%q reply=%q", pure2.Action, pure2.ReplyText)
	}
}
