package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/worker"
)

func TestCopilotSearchWorkerArchive(t *testing.T) {
	srv, archiveID, token, cleanup := setupTestServerForCopilot(t)
	defer cleanup()
	defer srv.getSingleFileRunManager().Shutdown()
	srv.cfg.ClusterToken = "copilot-search-test-cluster-token"
	workerDir := t.TempDir()
	line := "2026-10-19 10:00:00 [ERR] disk read failure"
	if err := os.WriteFile(filepath.Join(workerDir, "storage.log"), []byte(line+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// The persisted path exists only on the Worker, never on this Manager.
	remotePath := filepath.Join(t.TempDir(), "worker-only", "extracted")
	var calls atomic.Int32
	var fail atomic.Bool
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/worker/storage/files" && r.Method == http.MethodGet {
			if r.Header.Get("X-Cluster-Token") != srv.cfg.ClusterToken {
				t.Error("missing catalog cluster authentication")
				http.Error(w, "denied", 403)
				return
			}
			_ = json.NewEncoder(w).Encode([]*model.LogFileItem{{RelativePath: "storage.log", Size: int64(len(line) + 1)}})
			return
		}
		calls.Add(1)
		if r.URL.Path != "/api/worker/tasks/search" || r.Method != http.MethodPost || r.Header.Get("X-Cluster-Token") != srv.cfg.ClusterToken {
			t.Error("unexpected Worker request or missing cluster authentication")
			http.Error(w, "invalid request", http.StatusBadRequest)
			return
		}
		if fail.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			ExtractDir string            `json:"extract_dir"`
			Query      model.SearchQuery `json:"query"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Error(err)
			return
		}
		if req.ExtractDir != remotePath || req.Query.ArchiveID != archiveID {
			t.Error("archive source was not preserved")
		}
		result, err := worker.SearchLogsContext(r.Context(), workerDir, &req.Query)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		_ = json.NewEncoder(w).Encode(result)
	}))
	defer remote.Close()
	u, _ := url.Parse(remote.URL)
	port, _ := strconv.Atoi(u.Port())
	archive, err := srv.store.GetArchive(archiveID)
	if err != nil {
		t.Fatal(err)
	}
	admin, err := srv.store.GetUserByUsername("admin")
	if err != nil {
		t.Fatal(err)
	}
	adapter := &serverArchiveSearch{srv: srv}
	local, err := adapter.SearchArchive(context.Background(), admin, archiveID, model.SearchQuery{Keyword: "heartbeat"})
	if err != nil || local.TotalHits != 1 {
		t.Fatalf("local Copilot search: %+v, %v", local, err)
	}
	archive.ExtractPath = remotePath
	archive.Username, archive.UserID = "admin", "admin-id"
	archive.StorageNodeIP, archive.StorageNodePort, archive.StorageNodeID = u.Hostname(), port, "remote-worker"
	if err := srv.store.SaveArchive(archive); err != nil {
		t.Fatal(err)
	}
	// Compare with the browser's real search route.
	body, _ := json.Marshal(model.SearchQuery{ArchiveID: archiveID, Keyword: "err"})
	request := httptest.NewRequest(http.MethodPost, "/api/search", bytes.NewReader(body))
	request.Header.Set("Authorization", "Bearer "+token)
	response := httptest.NewRecorder()
	srv.handleSearch(response, request)
	var browser model.SearchResponse
	if response.Code != http.StatusOK {
		t.Fatalf("browser search: %d %s", response.Code, response.Body.String())
	}
	if err := json.Unmarshal(response.Body.Bytes(), &browser); err != nil {
		t.Fatal(err)
	}
	if browser.TotalHits != 1 {
		t.Fatalf("browser hits = %d", browser.TotalHits)
	}

	var modelCalls atomic.Int32
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		text := "Thought: 查询归档中的 err 日志\nAction: search_archive_logs\nAction Input: {\"keyword\":\"err\"}"
		if modelCalls.Add(1) > 1 {
			var payload struct {
				Messages []struct {
					Content string `json:"content"`
				} `json:"messages"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
			}
			if len(payload.Messages) == 0 || !strings.Contains(payload.Messages[len(payload.Messages)-1].Content, line) {
				t.Error("model did not receive verified Worker search observation")
			}
			text = "Final Answer: 找到 err 日志 [出处: storage.log#L1]"
		}
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": text}}}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
	}))
	defer llm.Close()
	cfg := srv.aiSvc.GetConfig()
	cfg.BaseURL = llm.URL
	if err := srv.aiSvc.UpdateUserConfig("admin", cfg); err != nil {
		t.Fatal(err)
	}
	createBody, _ := json.Marshal(model.CopilotRunRequest{ArchiveID: archiveID, Message: "查询err日志", ClientContext: model.CopilotClientContext{ActiveTab: "archives"}})
	create := httptest.NewRequest(http.MethodPost, "/api/copilot/runs", bytes.NewReader(createBody))
	create.Header.Set("Authorization", "Bearer "+token)
	created := httptest.NewRecorder()
	srv.handleCopilotRuns(created, create)
	if created.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	var runResponse struct {
		RunID string `json:"run_id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &runResponse); err != nil {
		t.Fatal(err)
	}
	run := srv.aiSvc.GetOrchestrator().GetRun(runResponse.RunID)
	defer run.CancelFunc()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
		snapshot := run.Snapshot()
		if snapshot.Status == model.RunStatusCompleted {
			break
		}
		if snapshot.Status == model.RunStatusFailed {
			t.Fatalf("Copilot failed: %+v", snapshot)
		}
		time.Sleep(time.Millisecond)
	}
	if run.GetStatus() != model.RunStatusCompleted {
		t.Fatalf("Copilot status = %s", run.GetStatus())
	}
	_, history, unsubscribe := run.Subscribe()
	defer unsubscribe()
	found := false
	for _, event := range history {
		if event.Event == "evidence.added" {
			data, _ := json.Marshal(event.Data)
			if strings.Contains(string(data), "storage.log") && strings.Contains(string(data), "disk read failure") {
				found = true
			}
		}
	}
	if !found {
		t.Fatal("missing verified Worker evidence")
	}
	if calls.Load() != 2 {
		t.Fatalf("Worker search calls = %d, want browser + Copilot", calls.Load())
	}
	// Worker failures must be reported as such, with no misleading local path fallback.
	pattern := ai.NewDefaultToolRegistry().Execute(context.Background(), &ai.ToolEnvironment{
		ArchiveID: archiveID, ExtractDir: remotePath, CurrentUser: admin, SearchService: adapter,
	}, "search_log_pattern", `{"file_path":"storage.log","pattern":"ERR|ERROR"}`)
	if pattern.Status != "success" || !strings.Contains(pattern.RawText, line) {
		t.Fatalf("remote pattern search failed: %+v", pattern)
	}
	if _, err := adapter.SearchArchive(context.Background(), &model.User{ID: "reader", Username: "reader", Status: "active", Role: model.RoleUser, Permissions: []string{model.PermArchiveView}}, archiveID, model.SearchQuery{Keyword: "err"}); err != nil {
		t.Fatalf("shared archive reader could not search Worker: %v", err)
	}
	fail.Store(true)
	if _, err := adapter.SearchArchive(context.Background(), admin, archiveID, model.SearchQuery{Keyword: "err"}); err == nil || !strings.Contains(err.Error(), "HTTP 503") {
		t.Fatalf("expected Worker failure, got %v", err)
	}
	before := calls.Load()
	if _, err := adapter.SearchArchive(context.Background(), &model.User{ID: "stranger-id", Username: "stranger", Status: "active", Role: model.RoleUser, Permissions: []string{model.PermSearchQuery}}, archiveID, model.SearchQuery{Keyword: "err"}); err == nil {
		t.Fatal("unauthorized archive search succeeded")
	}
	if calls.Load() != before {
		t.Fatal("unauthorized search reached Worker")
	}
}
