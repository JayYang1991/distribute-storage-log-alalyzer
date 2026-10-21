package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
)

func TestCopilotWorkerChartsAndTopology(t *testing.T) {
	srv, id, token, cleanup := setupTestServerForCopilot(t)
	defer cleanup()
	defer srv.store.Close()
	srv.cfg.ClusterToken = "catalog-test-cluster-token"
	root := filepath.Join(t.TempDir(), "worker-only", "extract")
	chartPath := "storage-node-01/var/log/iostat.log"
	files := []*model.LogFileItem{{ArchiveID: id, RelativePath: chartPath, Size: 1024}, {ArchiveID: id, RelativePath: "storage-node-02/var/log/iostat.log", Size: 2048}}
	var requests atomic.Int32
	var unavailable atomic.Bool
	storage := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/api/worker/storage/files" || r.Header.Get("X-Cluster-Token") != srv.cfg.ClusterToken || r.URL.Query().Get("extract_path") != root || r.URL.Query().Get("archive_id") != id {
			t.Error("invalid storage catalog request")
			http.Error(w, "invalid", http.StatusBadRequest)
			return
		}
		if unavailable.Load() {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(files)
	}))
	defer storage.Close()
	u, _ := url.Parse(storage.URL)
	port, _ := strconv.Atoi(u.Port())
	archive, err := srv.store.GetArchive(id)
	if err != nil {
		t.Fatal(err)
	}
	archive.ExtractPath, archive.StorageNodeID, archive.StorageNodeIP, archive.StorageNodePort = root, "worker-catalog", u.Hostname(), port
	archive.Username, archive.UserID = "admin", "catalog-admin"
	if err := srv.store.SaveArchive(archive); err != nil {
		t.Fatal(err)
	}
	if err := srv.store.SaveChartScript(&model.ChartScriptRule{ID: "catalog-iostat", Name: "Catalog I/O", Enabled: true, FilePattern: `^iostat\.log$`, Interpreter: "native:iostat"}); err != nil {
		t.Fatal(err)
	}

	// The gallery and the Copilot must discover the same Worker files.
	gallery := httptest.NewRequest(http.MethodGet, "/api/archives/"+id+"/available-charts", nil)
	gallery.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	srv.handleArchiveItem(w, gallery)
	if w.Code != http.StatusOK {
		t.Fatalf("gallery: %d %s", w.Code, w.Body.String())
	}
	var available model.AvailableChartsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &available); err != nil {
		t.Fatal(err)
	}
	if available.TotalCharts < 2 {
		t.Fatalf("Worker charts missing: %+v", available)
	}

	var rounds, metadata atomic.Int32
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			metadata.Add(1)
			fmt.Fprint(w, `{"data":[{"id":"deployed-alias","max_model_len":65536}]}`)
			return
		}
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}

		var payload struct {
			Messages []struct {
				Content string `json:"content"`
			} `json:"messages"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			t.Error(err)
			return
		}
		conversation := payload.Messages[len(payload.Messages)-1].Content
		var output string
		switch rounds.Add(1) {
		case 1:
			output = "Thought: 检查节点\nAction: list_archive_nodes\nAction Input: {}"
		case 2:
			if !strings.Contains(conversation, "storage-node-01") {
				t.Error("remote topology not delivered to model")
			}
			output = "Thought: 获取图表\nAction: list_archive_charts\nAction Input: {}"
		default:
			if !strings.Contains(conversation, chartPath) || !strings.Contains(conversation, "Catalog I/O") {
				t.Error("remote chart catalog not delivered to model")
			}
			output = "Final Answer: 查看图表\n```action_proposal\n" + fmt.Sprintf(`{"type":"open_charts","title":"查看 I/O 图表","params":{"target_files":[%q,"missing.log","../escape.log"]}}`, chartPath) + "\n```"
		}
		chunk, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": output}}}})
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", chunk)
	}))
	defer llm.Close()
	cfg := srv.aiSvc.GetConfig()
	cfg.BaseURL = llm.URL
	cfg.Model, cfg.Provider, cfg.MaxTokens = "deployed-alias", "vllm", 65536
	if err := srv.aiSvc.UpdateUserConfig("admin", cfg); err != nil {
		t.Fatal(err)
	}
	body, _ := json.Marshal(model.CopilotRunRequest{ArchiveID: id, Message: strings.Repeat("查看图表", 5000), ClientContext: model.CopilotClientContext{ActiveTab: "archives"}})
	req := httptest.NewRequest(http.MethodPost, "/api/copilot/runs", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer "+token)
	created := httptest.NewRecorder()
	srv.handleCopilotRuns(created, req)
	if created.Code != http.StatusCreated {
		t.Fatalf("create: %d %s", created.Code, created.Body.String())
	}
	var identity struct {
		RunID string `json:"run_id"`
	}
	_ = json.Unmarshal(created.Body.Bytes(), &identity)
	run := srv.aiSvc.GetOrchestrator().GetRun(identity.RunID)
	if run == nil {
		t.Fatal("missing Copilot run")
	}
	defer run.CancelFunc()
	deadline := time.Now().Add(5 * time.Second)
	for run.GetStatus() != model.RunStatusCompleted && time.Now().Before(deadline) {
		if run.GetStatus() == model.RunStatusFailed {
			t.Fatal("Copilot chart run failed")
		}
		time.Sleep(time.Millisecond)
	}
	if run.GetStatus() != model.RunStatusCompleted {
		t.Fatalf("run status: %s", run.GetStatus())
	}
	if metadata.Load() != 1 {
		t.Fatalf("metadata reads = %d, want 1", metadata.Load())
	}
	_, events, unsubscribe := run.Subscribe()
	defer unsubscribe()
	found := false
	for _, event := range events {
		if event.Event != "action.proposed" {
			continue
		}
		data, _ := json.Marshal(event.Data)
		var action model.CopilotActionProposal
		if err := json.Unmarshal(data, &action); err != nil {
			t.Fatal(err)
		}
		if action.Type != "open_charts" || action.Params.ArchiveID != id || action.ExecutionPolicy != "direct_execute" || len(action.Params.TargetFiles) != 1 || action.Params.TargetFiles[0] != chartPath {
			t.Fatalf("invalid chart action: %+v", action)
		}
		found = true
	}
	if !found {
		t.Fatal("missing chart action")
	}
	// Worker errors and permission failures must not turn into local directory errors.
	admin, _ := srv.store.GetUserByUsername("admin")
	catalog := &serverArchiveCatalog{srv: srv}
	unavailable.Store(true)
	failed := ai.NewDefaultToolRegistry().Execute(context.Background(), &ai.ToolEnvironment{ArchiveID: id, CurrentUser: admin, CatalogService: catalog}, "list_archive_charts", "{}")
	if failed.Status != "failed" || !strings.Contains(failed.RawText, "HTTP 503") {
		t.Fatalf("lost Worker error: %+v", failed)
	}
	unavailable.Store(false)
	if _, err := catalog.ListArchiveFiles(context.Background(), &model.User{ID: "reader", Username: "reader", Status: "active", Role: model.RoleUser, Permissions: []string{model.PermArchiveView}}, id); err != nil {
		t.Fatalf("shared archive reader could not list Worker files: %v", err)
	}
	before := requests.Load()
	_, err = catalog.ListArchiveFiles(context.Background(), &model.User{ID: "other", Username: "other", Status: "active", Role: model.RoleUser, Permissions: []string{model.PermSearchQuery}}, id)
	if err == nil || requests.Load() != before {
		t.Fatal("unauthorized catalog request reached Worker")
	}
}
