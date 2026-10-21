package manager

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestAISharedArchiveReadPolicy(t *testing.T) {
	srv, _, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()
	for _, tc := range []struct {
		name string
		user *model.User
		id   string
		want bool
	}{
		{"other uploader", &model.User{Username: "bob", ID: "uid-bob", Role: model.RoleUser, Status: "active", Permissions: []string{model.PermArchiveView}}, "arc-alice-1", true},
		{"legacy default permissions", &model.User{Username: "bob", Role: model.RoleUser, Status: "active"}, "arc-alice-1", true},
		{"missing read permission", &model.User{Username: "alice", Role: model.RoleUser, Status: "active", Permissions: []string{model.PermSearchQuery}}, "arc-alice-1", false},
		{"disabled reader", &model.User{Username: "bob", Role: model.RoleUser, Status: "disabled", Permissions: []string{model.PermArchiveView}}, "arc-alice-1", false},
		{"guest", &model.User{Role: "guest", Status: "active", Permissions: []string{model.PermArchiveView}}, "arc-alice-1", false},
		{"missing archive", &model.User{Username: "bob", Role: model.RoleUser, Status: "active", Permissions: []string{model.PermArchiveView}}, "missing", false},
		{"anonymous", nil, "arc-alice-1", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := srv.canUserAccessArchive(tc.user, tc.id); got != tc.want {
				t.Fatalf("archive access = %v, want %v", got, tc.want)
			}
		})
	}
	if err := st.DeleteArchive("arc-alice-1", "alice", true); err != nil {
		t.Fatal(err)
	}
	bob, _ := st.GetUserByUsername("bob")
	if srv.canUserAccessArchive(bob, "arc-alice-1") {
		t.Fatal("deleted archive remains accessible")
	}
}

// Exercise the same shared archive through browsing, search, async AI execution,
// and session APIs. The reader has no personal model configuration.
func TestSingleFileSharedArchiveGlobalModel(t *testing.T) {
	srv, _, st, cleanup := setupSingleFileRunsTestEnv(t)
	defer cleanup()
	type modelCall struct{ model, authorization string }
	calls := make(chan modelCall, 16)
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Model  string `json:"model"`
			Stream bool   `json:"stream"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		select {
		case calls <- modelCall{body.Model, r.Header.Get("Authorization")}:
		default:
		}
		if body.Stream {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"shared archive diagnosis\"}}]}\n\ndata: [DONE]\n\n"))
		} else {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"choices":[{"message":{"content":"shared archive diagnosis"}}]}`))
		}
	}))
	defer llm.Close()
	cfg := srv.aiSvc.GetConfig()
	cfg.BaseURL, cfg.Model, cfg.APIKey = llm.URL, "global-shared-model", "test-global-key"
	if err := srv.aiSvc.UpdateConfig(cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetUserAIConfig("bob"); err == nil {
		t.Fatal("reader unexpectedly has a personal model")
	}
	request := func(handler http.HandlerFunc, method, path, body, token string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer "+token)
		r.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	for _, path := range []string{"/api/archives", "/api/archives/arc-alice-1/files"} {
		handler := srv.handleArchiveItem
		if path == "/api/archives" {
			handler = srv.handleArchives
		}
		w := request(handler, http.MethodGet, path, "", "token-bob")
		if w.Code != http.StatusOK {
			t.Fatalf("reader browsing %s: %d %s", path, w.Code, w.Body.String())
		}
	}
	w := request(srv.handleSearch, http.MethodPost, "/api/search", `{"archive_id":"arc-alice-1","keyword":"disk"}`, "token-bob")
	if w.Code != http.StatusOK {
		t.Fatalf("reader search: %d %s", w.Code, w.Body.String())
	}
	w = request(srv.handleAISingleFileRuns, http.MethodPost, "/api/reports/ai-single-file/runs", `{"archive_id":"arc-alice-1","file_path":"storage.log","levels":["ERROR"]}`, "token-bob")
	if w.Code != http.StatusCreated {
		t.Fatalf("reader AI create: %d %s", w.Code, w.Body.String())
	}
	var created struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.RunID == "" {
		t.Fatalf("invalid created run: %s", w.Body.String())
	}
	mgr := srv.getSingleFileRunManager()
	defer mgr.Shutdown()
	deadline := time.Now().Add(5 * time.Second)
	for {
		w = request(srv.handleAISingleFileRuns, http.MethodGet, "/api/reports/ai-single-file/runs/"+created.RunID, "", "token-bob")
		var run model.SingleFileAIRun
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &run) != nil {
			t.Fatalf("reader AI status: %d %s", w.Code, w.Body.String())
		}
		if run.Status.IsTerminal() {
			if run.Status != model.SingleFileRunStatusCompleted || run.Result == nil || run.Model != cfg.Model || run.Username != "bob" {
				t.Fatalf("shared archive analysis did not complete with global model: %+v", run)
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("analysis did not finish: %+v", run)
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case call := <-calls:
		if call.model != cfg.Model || call.authorization != "Bearer "+cfg.APIKey {
			t.Fatal("inference did not use inherited global model and credential")
		}
	default:
		t.Fatal("analysis completed without calling the configured global model")
	}
	// Sharing the input archive does not share another member's AI task.
	for _, action := range []struct{ method, suffix string }{{http.MethodGet, ""}, {http.MethodGet, "/events"}, {http.MethodPost, "/cancel"}} {
		w = request(srv.handleAISingleFileRuns, action.method, "/api/reports/ai-single-file/runs/"+created.RunID+action.suffix, "", "token-alice")
		if w.Code != http.StatusForbidden {
			t.Fatalf("another member accessed AI task %s: %d", action.suffix, w.Code)
		}
	}
	// Bob's analysis session must never become Alice's history or export.
	for _, action := range []struct {
		handler http.HandlerFunc
		path    string
	}{{srv.handleAISingleFileChat, "/api/reports/ai-stream-file/chat?archive_id=arc-alice-1&file_path=storage.log"}, {srv.handleAICopilotExport, "/api/reports/ai-copilot/export?archive_id=arc-alice-1&file_path=storage.log"}} {
		w = request(action.handler, http.MethodGet, action.path, "", "token-alice")
		if w.Code != http.StatusOK || strings.Contains(w.Body.String(), "shared archive diagnosis") {
			t.Fatalf("session isolation failed: %d %s", w.Code, w.Body.String())
		}
	}
	bob, err := st.GetUserByUsername("bob")
	if err != nil {
		t.Fatal(err)
	}
	bob.Permissions = []string{model.PermSearchQuery}
	if err := st.SaveUser(bob); err != nil {
		t.Fatal(err)
	}
	w = request(srv.handleAISingleFileRuns, http.MethodGet, "/api/reports/ai-single-file/runs/"+created.RunID, "", "token-bob")
	if w.Code != http.StatusForbidden {
		t.Fatalf("reader retained task access after archive:view revocation: %d", w.Code)
	}
}
