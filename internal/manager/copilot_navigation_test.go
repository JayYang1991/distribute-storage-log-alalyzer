package manager

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCopilotFileSelectionMemory(t *testing.T) {
	srv, archiveID, token, cleanup := setupTestServerForCopilot(t)
	defer cleanup()
	for _, tc := range []struct {
		body   string
		status int
	}{
		{`{"action_type":"open_single_file_ai","file_path":"../../etc/passwd"}`, http.StatusBadRequest},
		{`{"action_type":"delete_archive","file_path":"var/log/ceph/ceph-osd.2.log"}`, http.StatusBadRequest},
		{`{"action_type":"open_single_file_ai","file_path":"var/log/ceph/ceph-osd.2.log"}`, http.StatusOK},
	} {
		r := httptest.NewRequest(http.MethodPost, "/api/reports/ai-copilot/history?archive_id="+archiveID, bytes.NewBufferString(tc.body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.handleAICopilotHistory(w, r)
		if w.Code != tc.status {
			t.Fatalf("status %d, expected %d: %s", w.Code, tc.status, w.Body.String())
		}
	}
	history := srv.aiSvc.GetCopilotHistoryForUser("admin", archiveID)
	if len(history) != 2 || !strings.Contains(history[0].Content, "var/log/ceph/ceph-osd.2.log") {
		t.Fatalf("selection missing from memory: %+v", history)
	}
	if len(srv.aiSvc.GetCopilotHistoryForUser("another-user", archiveID)) != 0 {
		t.Fatal("selection crossed user boundary")
	}
}
