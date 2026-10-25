package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestCopilotNavigationFiles(t *testing.T) {
	co := NewCopilotOrchestrator(nil, nil)
	archive := &model.LogArchive{ID: "a", ExtractPath: "/worker/archive", StorageNodeID: "worker", StorageNodeIP: "127.0.0.1", StorageNodePort: 19081}
	idx := BuildArchiveNodeIndexFromFiles([]*model.LogFileItem{
		{RelativePath: "node-b/var/log/messages"}, {RelativePath: "node-a/var/log/messages"},
		{RelativePath: "node-a/perf.data"}, {RelativePath: "node-a/directory", IsDirectory: true},
	})
	for _, tc := range []struct {
		name       string
		params     string
		want       []string
		candidates bool
	}{
		{"ambiguous", `{"file_name":"messages"}`, []string{"node-a/var/log/messages", "node-b/var/log/messages"}, true},
		{"partial", `{"file_name":"node-b/var/log/mess"}`, []string{"node-b/var/log/messages"}, false},
		{"exact", `{"target_files":["node-a/var/log/messages"]}`, []string{"node-a/var/log/messages"}, false},
		{"missing", `{"file_name":"absent"}`, nil, false},
		{"traversal", `{"target_files":["../../etc/passwd"]}`, nil, false},
		{"directory", `{"file_name":"directory"}`, nil, false},
		{"empty", `{}`, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			raw := "```action_proposal\n{\"type\":\"open_single_file_ai\",\"params\":" + tc.params + "}\n```"
			p := co.ExtractAndValidateAction("run", archive, idx, raw, "分析文件")
			if tc.want == nil {
				if p != nil {
					t.Fatalf("unexpected proposal: %+v", p)
				}
				return
			}
			if p == nil {
				t.Fatal("missing proposal")
			}
			got := p.Params.TargetFiles
			if tc.candidates {
				got = p.Params.FileCandidates
				if len(p.Params.TargetFiles) != 0 {
					t.Fatal("ambiguous action has a default target")
				}
			}
			if !reflect.DeepEqual(got, tc.want) || p.ExecutionPolicy != "user_confirm" {
				t.Fatalf("proposal: %+v", p)
			}
		})
	}
}

func TestCopilotNavigationCatalog(t *testing.T) {
	co := NewCopilotOrchestrator(nil, nil)
	a := &model.LogArchive{ID: "a"}
	prompt := co.buildSystemPrompt(a, nil, model.CopilotRunRequest{})
	for name := range copilotPages {
		if !strings.Contains(prompt, name) {
			t.Errorf("missing prompt entry %s", name)
		}
		if name == "open_single_file_ai" {
			continue
		}
		p := co.ExtractAndValidateAction("r", a, nil, "```action_proposal\n{\"type\":\""+name+"\",\"params\":{}}\n```", "打开")
		if p == nil {
			t.Fatalf("catalog action rejected: %s", name)
		}
		if !strings.HasPrefix(name, "open_") && p.ExecutionPolicy != "user_confirm" {
			t.Fatalf("mutation auto executes: %s", name)
		}
	}
}

func TestCopilotNavigationRememberedSelection(t *testing.T) {
	cm := NewCopilotManager()
	co := NewCopilotOrchestrator(nil, &Service{archiveCopilot: cm})
	co.aiSvc.RecordCopilotFileSelection("alice", "a", "node-b/messages", "open_single_file_ai")
	idx := BuildArchiveNodeIndexFromFiles([]*model.LogFileItem{{RelativePath: "node-a/messages"}, {RelativePath: "node-b/messages"}})
	for _, params := range []string{`{"file_name":"messages"}`, `{"target_files":["node-b/messages"]}`} {
		raw := "```action_proposal\n{\"type\":\"open_file_viewer\",\"params\":" + params + "}\n```"
		p := co.ExtractAndValidateAction("r", &model.LogArchive{ID: "a"}, idx, raw, co.navigationMessage("alice", "a", "打开我之前选择的messages文件"))
		if p == nil || len(p.Params.FileCandidates) != 0 || len(p.Params.TargetFiles) != 1 || p.Params.TargetFiles[0] != "node-b/messages" {
			t.Fatalf("remembered selection lost: %+v", p)
		}
	}
	if strings.Contains(co.navigationMessage("bob", "a", "之前选择的messages"), "node-b") {
		t.Fatal("selection crossed user boundary")
	}
	if strings.Contains(co.navigationMessage("alice", "b", "之前选择的messages"), "node-b") {
		t.Fatal("selection crossed archive boundary")
	}
}

func TestCopilotRunMemoryPersistsAndIsolates(t *testing.T) {
	requests := make(chan string, 8)
	llm := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		var body struct {
			Messages []struct {
				Role    string
				Content string
			}
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		var b strings.Builder
		for _, m := range body.Messages {
			if m.Role != "system" {
				b.WriteString(m.Content)
			}
		}
		requests <- b.String()
		w.Header().Set("Content-Type", "text/event-stream")
		payload, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": "已记住节点 node-a"}}}})
		fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", payload)
	}))
	defer llm.Close()
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.SaveArchive(&model.LogArchive{ID: "a", Status: "ready"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SaveUser(&model.User{Username: "alice", Role: model.RoleAdmin, Status: "active"}); err != nil {
		t.Fatal(err)
	}
	newOrchestrator := func() *CopilotOrchestrator {
		aiCfg := model.AIConfig{Enabled: true, BaseURL: llm.URL}
		cm := NewCopilotManager()
		cm.AttachStore(st)
		return NewCopilotOrchestrator(st, &Service{store: st, cfg: aiCfg, client: NewClient(aiCfg), archiveCopilot: cm})
	}
	co := newOrchestrator()
	run := func(co *CopilotOrchestrator, text string) string {
		r, err := co.CreateAndStartRun(context.Background(), "alice", model.CopilotRunRequest{ArchiveID: "a", Message: text})
		if err != nil {
			t.Fatal(err)
		}
		deadline := time.Now().Add(5 * time.Second)
		for r.GetStatus() != model.RunStatusCompleted && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if r.GetStatus() != model.RunStatusCompleted {
			t.Fatalf("status: %s", r.GetStatus())
		}
		return <-requests
	}
	first := run(co, "记住关注 node-a")
	if strings.Contains(first, "此前对话记录") {
		t.Fatal("unexpected history")
	}
	// A fresh orchestrator and memory manager must recover from the store.
	co = newOrchestrator()
	next := run(co, "刚才哪个节点？")
	if !strings.Contains(next, "记住关注 node-a") || !strings.Contains(next, "已记住节点 node-a") {
		t.Fatalf("history not replayed: %s", next)
	}
	if strings.Contains(co.conversationWithMemory("bob", "a", "hi"), "node-a") || strings.Contains(co.conversationWithMemory("alice", "b", "hi"), "node-a") {
		t.Fatal("history crossed user/archive boundary")
	}
	co.aiSvc.archiveCopilot.ClearSessionForUser("alice", "a")
	if got := run(co, "新的话题"); strings.Contains(got, "node-a") {
		t.Fatalf("cleared history replayed: %s", got)
	}
}
