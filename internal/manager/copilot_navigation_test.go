package manager

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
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
		r := httptest.NewRequest(http.MethodPost, "/api/copilot/history?archive_id="+archiveID, bytes.NewBufferString(tc.body))
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		srv.handleArchiveCopilotHistory(w, r)
		if w.Code != tc.status {
			t.Fatalf("status %d, expected %d: %s", w.Code, tc.status, w.Body.String())
		}
	}
	history := srv.aiSvc.GetArchiveCopilotHistoryForUser("admin", archiveID)
	if len(history) != 2 || !strings.Contains(history[0].Content, "var/log/ceph/ceph-osd.2.log") {
		t.Fatalf("selection missing from memory: %+v", history)
	}
	if len(srv.aiSvc.GetArchiveCopilotHistoryForUser("another-user", archiveID)) != 0 {
		t.Fatal("selection crossed user boundary")
	}
}

func TestCopilotHistoryAPIScopeIsolation(t *testing.T) {
	srv, archiveA, token, cleanup := setupTestServerForCopilot(t)
	defer cleanup()
	archiveB := "second-archive"
	if err := srv.store.SaveArchive(&model.LogArchive{ID: archiveB, Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	srv.aiSvc.RecordCopilotFileSelection("admin", archiveA, "node-a/messages", "open_file_viewer")
	srv.aiSvc.RecordCopilotFileSelection("admin", archiveB, "node-b/messages", "open_file_viewer")
	call := func(method, scope, archive string) *httptest.ResponseRecorder {
		path := "/api/copilot/history"
		if scope == "diagnosis" {
			path = "/api/reports/ai-copilot/history"
		}
		r := httptest.NewRequest(method, path+"?archive_id="+archive, nil)
		r.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		if scope == "diagnosis" {
			srv.handleAICopilotHistory(w, r)
		} else {
			srv.handleArchiveCopilotHistory(w, r)
		}
		if w.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body.String())
		}
		return w
	}
	for _, archive := range []string{archiveA, archiveB} {
		body := call(http.MethodGet, "diagnosis", archive).Body.String()
		if strings.Contains(body, "messages") {
			t.Fatal("archive navigation leaked into diagnosis")
		}
	}
	for _, tc := range []struct{ archive, want, exclude string }{{archiveA, "node-a", "node-b"}, {archiveB, "node-b", "node-a"}} {
		body := call(http.MethodGet, "archive", tc.archive).Body.String()
		if !strings.Contains(body, tc.want) || strings.Contains(body, tc.exclude) {
			t.Fatalf("archive history crossed: %s", body)
		}
	}
	call(http.MethodDelete, "diagnosis", archiveA)
	if !strings.Contains(call(http.MethodGet, "archive", archiveA).Body.String(), "node-a") {
		t.Fatal("diagnosis clear erased archive history")
	}
	call(http.MethodDelete, "archive", archiveA)
	if strings.Contains(call(http.MethodGet, "archive", archiveA).Body.String(), "messages") || !strings.Contains(call(http.MethodGet, "archive", archiveB).Body.String(), "node-b") {
		t.Fatal("archive clear crossed archive boundary")
	}
}
