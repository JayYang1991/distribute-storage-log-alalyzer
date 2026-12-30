package manager

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
)

type imChatEvalCase struct {
	ID                      string                   `json:"id"`
	Description             string                   `json:"description"`
	ExpectNoLLM             bool                     `json:"expect_no_llm"`
	MockLLMResponses        []string                 `json:"mock_llm_responses"`
	MockVisionResponse      string                   `json:"mock_vision_response"`
	MockVisionError         string                   `json:"mock_vision_error"`
	ExpectAction            string                   `json:"expect_action"`
	ExpectBridgeActionCount int                      `json:"expect_bridge_action_count"`
	ExpectHasFollowUp       bool                     `json:"expect_has_follow_up"`
	ExpectReplyContains     []string                 `json:"expect_reply_contains"`
	ExpectReplyExcludes     []string                 `json:"expect_reply_excludes"`
	Request                 model.ChatInboundRequest `json:"request"`
}

func TestChatGatewayGoldenEvalSuite(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", "evals", "im_chat_intent_cases.json"))
	if err != nil {
		t.Fatalf("read eval cases: %v", err)
	}
	var cases []imChatEvalCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		t.Fatalf("parse eval cases: %v", err)
	}
	if len(cases) == 0 {
		t.Fatal("eval suite is empty")
	}

	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	gwSecret := "gw-eval-secret"
	zero := 0
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:                  true,
		Secret:                   gwSecret,
		PublicWebURL:             "https://eval.test",
		MaxActiveUploadsPerGroup: &zero,
		MaxActiveTasksPerGroup:   &zero,
	}
	_ = st.SaveUser(&model.User{
		Username: "alice", Role: model.RoleUser, Status: "active",
		Permissions: []string{model.PermArchiveView, model.PermArchiveUpload, model.PermSearchQuery},
	})

	for _, tc := range cases {
		t.Run(tc.ID, func(t *testing.T) {
			idx := 0
			srv.chatIntentCompleter = func(_ context.Context, _, _, prompt string) (string, error) {
				if tc.ExpectNoLLM {
					t.Fatalf("%s: unexpected LLM call", tc.ID)
				}
				if strings.Contains(prompt, "secretValue99") {
					t.Fatalf("%s: PII leaked into LLM prompt", tc.ID)
				}
				if idx >= len(tc.MockLLMResponses) {
					return "", errors.New("unexpected extra LLM call")
				}
				resp := tc.MockLLMResponses[idx]
				idx++
				return resp, nil
			}
			if tc.MockVisionResponse != "" || tc.MockVisionError != "" {
				srv.chatVisionCompleter = func(_ context.Context, _, _, _ string, _ []ai.VisionImage) (string, error) {
					if tc.MockVisionError != "" {
						return "", errors.New(tc.MockVisionError)
					}
					return tc.MockVisionResponse, nil
				}
			} else {
				srv.chatVisionCompleter = nil
			}

			w := doChatReq(srv, http.MethodPost, "/api/chat/v1/inbound", gwSecret, nil, tc.Request)
			if w.Code != http.StatusOK {
				t.Fatalf("HTTP %d: %s", w.Code, w.Body.String())
			}
			var resp model.ChatInboundResponse
			if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
				t.Fatalf("decode response: %v", err)
			}
			if resp.Action != tc.ExpectAction {
				t.Fatalf("expected action %q, got %q (reply=%q)", tc.ExpectAction, resp.Action, resp.ReplyText)
			}
			if tc.ExpectBridgeActionCount > 0 && len(resp.BridgeActions) != tc.ExpectBridgeActionCount {
				t.Fatalf("expected %d bridge actions, got %d", tc.ExpectBridgeActionCount, len(resp.BridgeActions))
			}
			if tc.ExpectHasFollowUp && (len(resp.BridgeActions) == 0 || resp.BridgeActions[0].FollowUp == nil) {
				t.Fatalf("expected follow_up on bridge action, got %+v", resp.BridgeActions)
			}
			for _, sub := range tc.ExpectReplyContains {
				if !strings.Contains(resp.ReplyText, sub) {
					t.Fatalf("expected reply to contain %q, got:\n%s", sub, resp.ReplyText)
				}
			}
			for _, sub := range tc.ExpectReplyExcludes {
				if strings.Contains(resp.ReplyText, sub) {
					t.Fatalf("expected reply NOT to contain %q, got:\n%s", sub, resp.ReplyText)
				}
			}
		})
	}
}

func TestChatGatewayPrecheckAlertLifecycle(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	srv.cfg.ChatGateway = model.ChatGatewayConfig{
		Enabled:      true,
		Secret:       "gw-precheck-sec",
		PublicWebURL: "https://analyzer.test",
	}

	// 1. Low-severity report stays silent.
	_ = st.SaveArchive(&model.LogArchive{ID: "arc-ok", Filename: "ok.tar.gz", Status: "ready", Username: "admin"})
	_ = st.SaveChatFileUpload(&model.ChatFileUploadRecord{
		Channel: "im", GroupID: "grp-1", Owner: "admin", IMFileKey: "k-ok", ArchiveID: "arc-ok",
	})
	srv.maybePublishChatArchivePrecheckAlert(&model.LogArchive{ID: "arc-ok", Filename: "ok.tar.gz"}, &model.DiagnosisReport{
		ArchiveID: "arc-ok", HealthScore: 95, SeveritySummary: map[string]int{"INFO": 3},
	})
	evs, _ := st.ListChatOutboundEventsAfter(0, "im", 50)
	if len(evs) != 0 {
		t.Fatalf("expected low-severity archive to emit no alert, got %+v", evs)
	}

	// 2. High-severity report emits exactly one precheck_alert (at-most-once idempotent).
	_ = st.SaveArchive(&model.LogArchive{ID: "arc-crit", Filename: "crit.tar.gz", Status: "ready", Username: "admin"})
	_ = st.SaveChatFileUpload(&model.ChatFileUploadRecord{
		Channel: "im", GroupID: "grp-1", ReplyToMessageID: "msg-orig", Owner: "admin", IMFileKey: "k-crit", ArchiveID: "arc-crit",
	})
	critRep := &model.DiagnosisReport{
		ArchiveID:       "arc-crit",
		HealthScore:     42,
		SeveritySummary: map[string]int{"FATAL": 1, "CRITICAL": 2},
		RootCauses:      []model.DiagnosisEvent{{RuleName: "OSD_SLOW_HEARTBEAT"}},
	}
	srv.maybePublishChatArchivePrecheckAlert(&model.LogArchive{ID: "arc-crit", Filename: "crit.tar.gz"}, critRep)
	srv.maybePublishChatArchivePrecheckAlert(&model.LogArchive{ID: "arc-crit", Filename: "crit.tar.gz"}, critRep)

	evs, _ = st.ListChatOutboundEventsAfter(0, "im", 50)
	if len(evs) != 1 || evs[0].Status != "precheck_alert" {
		t.Fatalf("expected exactly 1 precheck_alert event, got %+v", evs)
	}
	if !strings.Contains(evs[0].Text, "OSD_SLOW_HEARTBEAT") || !strings.Contains(evs[0].Text, "FATAL 1 / CRITICAL 2") {
		t.Fatalf("unexpected alert text: %s", evs[0].Text)
	}
}
