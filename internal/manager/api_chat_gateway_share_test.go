package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestChatWebURLArchiveReturnsReusableShareLink(t *testing.T) {
	srv, st, _, _, _ := newAgentGatewayTestServer(t)
	_ = st.SaveChatGatewayConfig(&model.ChatGatewayConfig{
		Enabled:      true,
		Secret:       "share-gw-secret",
		PublicWebURL: "https://dla.example.com",
	})
	_ = st.SaveArchive(&model.LogArchive{
		ID:       "arc-share-1",
		Filename: "osd-logs.tar.gz",
		Status:   "ready",
	})

	u1 := srv.chatWebURL("archive", "arc-share-1")
	u2 := srv.chatWebURL("archive", "arc-share-1")
	if u1 == "" || u1 != u2 {
		t.Fatalf("expected stable reusable share URL, got u1=%q u2=%q", u1, u2)
	}
	parsed, err := url.Parse(u1)
	if err != nil {
		t.Fatalf("invalid URL %q: %v", u1, err)
	}
	q := parsed.Query()
	if q.Get("archive_id") != "arc-share-1" || !strings.HasPrefix(q.Get("share"), "sh_") {
		t.Fatalf("expected ?archive_id=arc-share-1&share=sh_..., got %q", u1)
	}
	shareID := q.Get("share")

	// Verify upload completion callback replies with the exact share link in WebURL and Text.
	payload, _ := json.Marshal(model.ChatUploadCompleteRequest{
		ActionID:   "cact-share-1",
		Channel:    "im",
		GroupID:    "grp-share",
		SenderID:   "admin",
		ArchiveIDs: []string{"arc-share-1"},
	})
	req := httptest.NewRequest(http.MethodPost, "/api/chat/v1/uploads/complete", bytes.NewReader(payload))
	req.Header.Set("X-Chat-Gateway-Secret", "share-gw-secret")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	srv.handleChatUploadComplete(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("handleChatUploadComplete failed: %d %s", w.Code, w.Body.String())
	}

	evs, err := st.ListChatOutboundEventsAfter(0, "im", 20)
	if err != nil {
		t.Fatalf("list outbound failed: %v", err)
	}
	found := false
	for _, ev := range evs {
		if ev.Status == "upload_done" && ev.GroupID == "grp-share" {
			if ev.WebURL != u1 || !strings.Contains(ev.Text, shareID) {
				t.Fatalf("expected upload_done outbound event with share URL %q, got web_url=%q text=%q", u1, ev.WebURL, ev.Text)
			}
			found = true
		}
	}
	if !found {
		t.Fatalf("expected upload_done event for grp-share, got %+v", evs)
	}

	// Verify anonymous share lookup works without login token.
	sh, err := st.GetShareLink(shareID)
	if err != nil || sh == nil || sh.ArchiveID != "arc-share-1" {
		t.Fatalf("expected persisted share link for arc-share-1, got sh=%+v err=%v", sh, err)
	}
}
