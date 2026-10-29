package diagnosisclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestActiveTaskLifecycleTracking(t *testing.T) {
	client := &Client{}

	// Initially empty
	tasks := client.GetActiveTasks()
	if len(tasks) != 0 {
		t.Fatalf("expected 0 active tasks, got %d", len(tasks))
	}

	start1 := time.Now().Add(-10 * time.Second)
	start2 := time.Now().Add(-5 * time.Second)

	task1 := &ActiveTask{
		JobID:         "job-100",
		IssueID:       "issue-200",
		IssueTitle:    "Ceph OSD Latency Spike",
		Component:     "ceph-osd",
		RunID:         "run-301",
		Attempt:       1,
		AgentID:       "ceph-expert",
		AgentName:     "Ceph Storage Expert",
		ExecutorID:    "codex",
		ExecutorKind:  "codex",
		StartedAt:     start1,
		UpdatedAt:     start1,
		Phase:         "initializing",
		Step:          0,
		CurrentAction: "分配隔离工作目录",
	}

	task2 := &ActiveTask{
		JobID:         "job-100",
		IssueID:       "issue-201",
		IssueTitle:    "MON Quorum Election",
		Component:     "ceph-mon",
		RunID:         "run-302",
		Attempt:       2,
		AgentID:       "mon-expert",
		AgentName:     "Ceph Monitor Expert",
		ExecutorID:    "api",
		ExecutorKind:  "api",
		StartedAt:     start2,
		UpdatedAt:     start2,
		Phase:         "initializing",
		Step:          0,
		CurrentAction: "准备会话",
	}

	client.trackTaskStart(task1)
	client.trackTaskStart(task2)

	tasks = client.GetActiveTasks()
	if len(tasks) != 2 {
		t.Fatalf("expected 2 active tasks, got %d", len(tasks))
	}
	// Ordered by StartedAt
	if tasks[0].RunID != "run-301" || tasks[1].RunID != "run-302" {
		t.Fatalf("tasks not sorted by StartedAt: got %v, %v", tasks[0].RunID, tasks[1].RunID)
	}

	// Update task1
	client.trackTaskUpdate("run-301", func(tk *ActiveTask) {
		tk.Phase = "tool"
		tk.Step = 1
		tk.CurrentAction = "执行诊断工具 search_logs (query=timeout)"
		tk.LastOutput = "found 5 timeout occurrences in ceph-osd.3.log"
	})

	tasks = client.GetActiveTasks()
	if tasks[0].Phase != "tool" || tasks[0].Step != 1 || tasks[0].CurrentAction != "执行诊断工具 search_logs (query=timeout)" {
		t.Fatalf("task1 update not reflected: %+v", tasks[0])
	}
	if tasks[0].LastOutput != "found 5 timeout occurrences in ceph-osd.3.log" {
		t.Fatalf("unexpected last output: %s", tasks[0].LastOutput)
	}

	// End task1
	client.trackTaskEnd("run-301")
	tasks = client.GetActiveTasks()
	if len(tasks) != 1 || tasks[0].RunID != "run-302" {
		t.Fatalf("expected only task2 remaining, got: %+v", tasks)
	}

	// End task2
	client.trackTaskEnd("run-302")
	tasks = client.GetActiveTasks()
	if len(tasks) != 0 {
		t.Fatalf("expected 0 active tasks after cleanup, got %d", len(tasks))
	}
}

func TestProxyTaskKeepsDaemonExecuting(t *testing.T) {
	state := ""
	client := &Client{OnState: func(value string) { state = value }}
	client.trackTaskStart(&ActiveTask{RunID: "model-request", IssueTitle: "AI 模型代理请求"})
	tasks := client.GetActiveTasks()
	if len(tasks) != 1 || tasks[0].StartedAt.IsZero() || tasks[0].UpdatedAt.IsZero() || tasks[0].UpdatedAt.Before(tasks[0].StartedAt) {
		t.Fatalf("proxy telemetry lacks valid timestamps: %+v", tasks)
	}
	client.state("idle")
	if state != "executing" {
		t.Fatalf("active proxy incorrectly reported %q", state)
	}
	client.state("disconnected")
	if state != "disconnected" {
		t.Fatalf("connection failures must remain visible: %q", state)
	}
	client.trackTaskEnd("model-request")
	client.state("idle")
	if state != "idle" {
		t.Fatalf("completed proxy did not return to idle: %q", state)
	}
}

func TestToolBriefFormatting(t *testing.T) {
	req := diagnosis.ToolRequest{
		Name:      "request_log_materialization",
		File:      "/var/log/ceph/ceph-osd.3.log",
		StartLine: 120,
	}
	brief := formatToolBrief(req)
	if brief != "file=ceph-osd.3.log, line=120" {
		t.Fatalf("unexpected tool brief: %s", brief)
	}

	req2 := diagnosis.ToolRequest{
		Name:  "search_logs",
		Query: "heartbeat check failed on peer",
	}
	brief2 := formatToolBrief(req2)
	if brief2 != "query=heartbeat check failed..." {
		t.Fatalf("unexpected tool brief: %s", brief2)
	}
}

func TestTailSnippet(t *testing.T) {
	res := tailSnippet("hello", "world", 20)
	if res != "hello world" {
		t.Fatalf("expected 'hello world', got %q", res)
	}

	resLong := tailSnippet("1234567890", "abcdefghijklmnopqrstuvwxyz", 10)
	if len(resLong) > 13 || resLong[:3] != "..." {
		t.Fatalf("expected truncated snippet, got %q", resLong)
	}
}

func TestPreMaterializeConfiguredInputs(t *testing.T) {
	logContent := "2026-10-23T09:00:00 osd.3 slow request observed\n"
	h := sha256.Sum256([]byte(logContent))
	expectedSHA256 := hex.EncodeToString(h[:])

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/diagnosis/client/tool":
			_ = json.NewEncoder(w).Encode(map[string]any{"entries": []map[string]any{{"file": "ceph-osd.3.log", "size_bytes": len(logContent)}}})
		case r.URL.Path == "/api/diagnosis/client/materializations" && r.Method == "POST":
			var req map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&req)
			fileID := req["file_id"].(string)
			manifest := model.MaterializationManifest{
				MaterializationID: "mat-osd-3",
				JobID:             "job-100",
				FileID:            fileID,
				LocalRelativePath: "inputs/" + filepath.Base(fileID),
				ContentSHA256:     expectedSHA256,
				ContentSize:       int64(len(logContent)),
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(manifest)
		case r.URL.Path == "/api/diagnosis/client/materializations/mat-osd-3/content" && r.Method == "GET":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(logContent))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	tempDir := t.TempDir()
	ws, err := NewTaskWorkspace(tempDir, "rt-1", "job-100", "issue-200", "run-300")
	if err != nil {
		t.Fatal(err)
	}

	client := &Client{
		ManagerURL: server.URL,
		Token:      "test-token",
		WorkDir:    tempDir,
	}
	broker := NewTaskBroker(client, ws)

	task := diagnosis.Task{
		JobID:           "job-100",
		Run:             model.DiagnosisRun{ID: "run-300"},
		Issue:           model.DiagnosisIssue{ID: "issue-200", Component: "ceph-osd"},
		ConfiguredFiles: []string{"ceph-osd.3.log"},
	}

	ctx := context.Background()
	client.preMaterializeConfiguredInputs(ctx, task, broker)

	// Verify file was downloaded to inputs/
	targetFile := filepath.Join(ws.InputsDir, "ceph-osd.3.log")
	data, err := os.ReadFile(targetFile)
	if err != nil {
		t.Fatalf("failed to read materialized file: %v", err)
	}
	if string(data) != logContent {
		t.Fatalf("materialized content mismatch: got %q, expected %q", string(data), logContent)
	}

	// Verify ListLocalInputs sees it
	inputs, err := broker.ListLocalInputs()
	if err != nil {
		t.Fatalf("ListLocalInputs failed: %v", err)
	}
	if len(inputs) != 1 || inputs[0].MaterializationID != "mat-osd-3" {
		t.Fatalf("unexpected local inputs: %+v", inputs)
	}
}

func TestPreMaterializationDefersLargeAmbiguousAndWildcardFiles(t *testing.T) {
	for _, name := range []string{"large.log", "storage.log", "*.log"} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/diagnosis/client/tool" {
					t.Errorf("unexpected eager download %s", r.URL.Path)
					http.Error(w, "unexpected", 500)
					return
				}
				entries := []map[string]any{}
				if name == "large.log" {
					entries = append(entries, map[string]any{"file": name, "size_bytes": int64(10) << 30})
				}
				_ = json.NewEncoder(w).Encode(map[string]any{"entries": entries})
			}))
			defer server.Close()
			root := t.TempDir()
			ws, e := NewTaskWorkspace(root, "runtime", "job", "issue", "run")
			if e != nil {
				t.Fatal(e)
			}
			c := &Client{ManagerURL: server.URL, Token: "token", WorkDir: root}
			c.preMaterializeConfiguredInputs(context.Background(), diagnosis.Task{JobID: "job", Run: model.DiagnosisRun{ID: "run"}, ConfiguredFiles: []string{name}}, NewTaskBroker(c, ws))
			entries, e := os.ReadDir(ws.InputsDir)
			if e != nil || len(entries) != 0 {
				t.Fatalf("unexpected inputs: %v %v", entries, e)
			}
		})
	}
}

func TestPreMaterializeConfiguredInputs_AutoDiscoverLegacy(t *testing.T) {
	logContent := "2026-10-23T09:00:00 osd.3 slow request observed\n"
	h := sha256.Sum256([]byte(logContent))
	expectedSHA256 := hex.EncodeToString(h[:])

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/diagnosis/client/tool" && r.Method == "POST":
			var req map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&req)
			toolReq := req["tool"].(map[string]interface{})
			if toolReq["name"] == "find_files" {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"entries": []map[string]interface{}{
						{"path": "var/log/ceph/ceph-osd.3.log", "name": "ceph-osd.3.log"},
					},
					"total": 1,
				})
			} else {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"entries": []map[string]interface{}{
						{"file": "var/log/ceph/ceph-osd.3.log", "size_bytes": int64(len(logContent))},
					},
					"total": 1,
				})
			}
		case r.URL.Path == "/api/diagnosis/client/materializations" && r.Method == "POST":
			var req map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&req)
			fileID := req["file_id"].(string)
			manifest := model.MaterializationManifest{
				MaterializationID: "mat-legacy-3",
				JobID:             "job-100",
				FileID:            fileID,
				LocalRelativePath: "inputs/mat-legacy-3/" + filepath.Base(fileID),
				ContentSHA256:     expectedSHA256,
				ContentSize:       int64(len(logContent)),
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(manifest)
		case r.URL.Path == "/api/diagnosis/client/materializations/mat-legacy-3/content" && r.Method == "GET":
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(logContent))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	tempDir := t.TempDir()
	ws, err := NewTaskWorkspace(tempDir, "rt-1", "job-100", "issue-200", "run-300")
	if err != nil {
		t.Fatal(err)
	}

	client := &Client{
		ManagerURL: server.URL,
		Token:      "test-token",
		WorkDir:    tempDir,
	}
	broker := NewTaskBroker(client, ws)

	task := diagnosis.Task{
		JobID:           "job-100",
		Run:             model.DiagnosisRun{ID: "run-300"},
		Issue:           model.DiagnosisIssue{ID: "issue-200", Component: "ceph-osd"},
		ConfiguredFiles: nil,
	}

	ctx := context.Background()
	client.preMaterializeConfiguredInputs(ctx, task, broker)

	flatFile := filepath.Join(ws.InputsDir, "ceph-osd.3.log")
	data, err := os.ReadFile(flatFile)
	if err != nil {
		t.Fatalf("failed to read flat materialized file: %v", err)
	}
	if string(data) != logContent {
		t.Fatalf("materialized content mismatch: got %q, expected %q", string(data), logContent)
	}

	nestedFile := filepath.Join(ws.InputsDir, "mat-legacy-3", "ceph-osd.3.log")
	if _, err := os.Stat(nestedFile); err != nil {
		t.Fatalf("nested file does not exist: %v", err)
	}
}

func TestPreMaterializeConfiguredInputs_EmptyLogsMessage(t *testing.T) {
	tempDir := t.TempDir()
	ws, err := NewTaskWorkspace(tempDir, "rt-empty", "job-empty", "issue-empty", "run-empty")
	if err != nil {
		t.Fatal(err)
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"entries": []map[string]interface{}{},
			"total":   0,
		})
	}))
	defer server.Close()

	client := &Client{
		ManagerURL: server.URL,
		Token:      "test-token",
		WorkDir:    tempDir,
	}
	broker := NewTaskBroker(client, ws)

	t.Run("squad or unassigned component emits empty logs notice", func(t *testing.T) {
		var output strings.Builder
		task := diagnosis.Task{
			JobID:           "task-123",
			Run:             model.DiagnosisRun{ID: "run-123"},
			Issue:           model.DiagnosisIssue{ID: "issue-123", Kind: "squad_leader", Component: ""},
			ConfiguredFiles: nil,
		}
		client.preMaterializeConfiguredInputs(context.Background(), task, broker, func(s string) {
			output.WriteString(s)
		})
		logs := output.String()
		if !strings.Contains(logs, "未匹配到需要下载的日志") {
			t.Fatalf("expected '未匹配到需要下载的日志' in output, got: %q", logs)
		}
		if !strings.Contains(logs, "未指定目标组件") {
			t.Fatalf("expected reason regarding unassigned component, got: %q", logs)
		}
	})

	t.Run("component with no files found in platform emits notice", func(t *testing.T) {
		var output strings.Builder
		task := diagnosis.Task{
			JobID:           "job-456",
			Run:             model.DiagnosisRun{ID: "run-456"},
			Issue:           model.DiagnosisIssue{ID: "issue-456", Component: "storage-missing"},
			ConfiguredFiles: nil,
		}
		client.preMaterializeConfiguredInputs(context.Background(), task, broker, func(s string) {
			output.WriteString(s)
		})
		logs := output.String()
		if !strings.Contains(logs, "未匹配到需要下载的日志") {
			t.Fatalf("expected '未匹配到需要下载的日志' in output, got: %q", logs)
		}
		if !strings.Contains(logs, "storage-missing") {
			t.Fatalf("expected component name in output, got: %q", logs)
		}
	})

	t.Run("nil broker emits notice", func(t *testing.T) {
		var output strings.Builder
		task := diagnosis.Task{
			JobID: "job-789",
			Run:   model.DiagnosisRun{ID: "run-789"},
			Issue: model.DiagnosisIssue{ID: "issue-789", Component: ""},
		}
		client.preMaterializeConfiguredInputs(context.Background(), task, nil, func(s string) {
			output.WriteString(s)
		})
		logs := output.String()
		if !strings.Contains(logs, "未匹配到需要下载的日志") {
			t.Fatalf("expected '未匹配到需要下载的日志' when broker is nil, got: %q", logs)
		}
	})
}

func TestPreMaterializationProgressAndHeartbeat(t *testing.T) {
	origInterval := materializationProgressInterval
	materializationProgressInterval = 20 * time.Millisecond
	defer func() { materializationProgressInterval = origInterval }()

	logContent := "2026-10-25 10:00:00 [INFO] delayed slice line\n"
	h := sha256.Sum256([]byte(logContent))
	expectedSHA256 := hex.EncodeToString(h[:])

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/api/diagnosis/client/tool":
			entries := []map[string]any{
				{"file": "slow.log", "size_bytes": int64(len(logContent))},
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"entries": entries})
		case r.URL.Path == "/api/diagnosis/client/materializations":
			// Simulate slow materialization slice on Manager
			time.Sleep(80 * time.Millisecond)
			manifest := model.MaterializationManifest{
				MaterializationID:  "mat-slow",
				SourceRelativePath: "slow.log",
				ContentSHA256:      expectedSHA256,
				ContentSize:        int64(len(logContent)),
				LocalRelativePath:  "slow.log",
			}
			_ = json.NewEncoder(w).Encode(manifest)
		case strings.HasPrefix(r.URL.Path, "/api/diagnosis/client/materializations/"):
			w.Header().Set("Content-Type", "application/octet-stream")
			_, _ = w.Write([]byte(logContent))
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	tempDir := t.TempDir()
	ws, err := NewTaskWorkspace(tempDir, "rt-progress", "job-p", "issue-p", "run-p")
	if err != nil {
		t.Fatal(err)
	}

	client := &Client{
		ManagerURL: server.URL,
		Token:      "token-p",
		WorkDir:    tempDir,
	}
	broker := NewTaskBroker(client, ws)

	task := diagnosis.Task{
		JobID:           "job-p",
		Run:             model.DiagnosisRun{ID: "run-p"},
		Issue:           model.DiagnosisIssue{ID: "issue-p", Component: "slow-comp"},
		ConfiguredFiles: []string{"slow.log"},
		WindowStart:     "2026-10-25 10:00:00",
		WindowEnd:       "2026-10-25 10:05:00",
	}

	var mu sync.Mutex
	var logOutput strings.Builder
	client.preMaterializeConfiguredInputs(context.Background(), task, broker, func(s string) {
		mu.Lock()
		defer mu.Unlock()
		logOutput.WriteString(s)
	})

	mu.Lock()
	output := logOutput.String()
	mu.Unlock()
	if !strings.Contains(output, "管理端正在执行日志物化与时间窗口扫描") {
		t.Fatalf("expected progress notification in log, got: %q", output)
	}
	if !strings.Contains(output, "向管理端请求日志物化切片") {
		t.Fatalf("expected request announcement, got: %q", output)
	}
	if !strings.Contains(output, "管理端物化切片就绪") {
		t.Fatalf("expected slice readiness confirmation, got: %q", output)
	}
}

func TestDiagnosisClient_InheritsConfiguredMaxTokens(t *testing.T) {
	tempDir := t.TempDir()
	var receivedMaxTokens int
	mockServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			var body struct {
				MaxTokens int `json:"max_tokens"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			receivedMaxTokens = body.MaxTokens
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"{\\\"result\\\":{\\\"summary\\\":\\\"done\\\",\\\"memory\\\":\\\"ok\\\"}}\"}}]}\n\ndata: [DONE]\n\n"))
			return
		}
		// heartbeat or other rpc calls
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"status":"ok"}`))
	}))
	defer mockServer.Close()

	client := &Client{
		ManagerURL: mockServer.URL,
		Token:      "test-token",
		WorkDir:    tempDir,
		Executors: []Executor{
			{
				ID:   "api-custom",
				Kind: "api",
				Model: model.AIConfig{
					Provider:      "openai",
					BaseURL:       mockServer.URL,
					Model:         "gpt-test",
					ContextWindow: 65536,
					MaxTokens:     16384,
				},
			},
		},
	}

	task := diagnosis.Task{
		JobID: "job-mt",
		Run:   model.DiagnosisRun{ID: "run-mt", StartedAt: time.Now(), Deadline: time.Now().Add(time.Minute)},
		Issue: model.DiagnosisIssue{ID: "issue-mt", Title: "MaxTokens Test"},
		Agent: model.DiagnosisAgent{ID: "agent-mt", ExecutorID: "api-custom", Instructions: "test"},
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	client.execute(ctx, task)

	if receivedMaxTokens != 16384 {
		t.Fatalf("expected model to receive configured MaxTokens 16384, got %d", receivedMaxTokens)
	}
}
