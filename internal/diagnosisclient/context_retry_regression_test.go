package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestContextExceededDoesNotRetryIdenticalRequest(t *testing.T) {
	var models, failures atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			models.Add(1)
			http.Error(w, `{"error":{"message":"maximum context length exceeded"}}`, 400)
			return
		}
		if strings.HasSuffix(r.URL.Path, "/fail") {
			failures.Add(1)
		}
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(), MaxRetries: 3, Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Enabled: true, Provider: "ollama", BaseURL: srv.URL, Model: "mock"}}}}
	task := diagnosis.Task{JobID: "job", Issue: model.DiagnosisIssue{ID: "issue", Kind: "component"}, Run: model.DiagnosisRun{ID: "run", Deadline: time.Now().Add(time.Minute)}, Agent: model.DiagnosisAgent{ID: "agent", Executor: "remote", ExecutorID: "api"}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c.execute(ctx, task)
	if models.Load() != 1 || failures.Load() != 1 {
		t.Fatalf("models=%d failures=%d", models.Load(), failures.Load())
	}
}

func TestContextPlannerPreservesCancellation(t *testing.T) {
	invoked := make(chan struct{}, 1)
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/chat/completions") {
			invoked <- struct{}{}
			select {
			case <-r.Context().Done():
			case <-release:
			}
			return
		}
		fmt.Fprint(w, `{}`)
	}))
	defer func() { close(release); srv.Close() }()
	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(), MaxRetries: 1, Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Enabled: true, Provider: "openai", BaseURL: srv.URL, Model: "mock", ContextWindow: 65536}}}}
	task := diagnosis.Task{JobID: "job", Issue: model.DiagnosisIssue{ID: "issue", Kind: "component"}, Run: model.DiagnosisRun{ID: "run", Deadline: time.Now().Add(time.Minute)}, Agent: model.DiagnosisAgent{ID: "agent", Executor: "remote", ExecutorID: "api"}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { defer close(done); c.execute(ctx, task) }()
	select {
	case <-invoked:
	case <-time.After(5 * time.Second):
		t.Fatal("model invocation did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("planner lost parent cancellation")
	}
}

func TestJournalReplayDoesNotExecuteLocalToolAgain(t *testing.T) {
	var modelCalls, grants, resultWrites, completed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/begin-operation"):
			grants.Add(1)
			fmt.Fprint(w, `{"key":"existing-operation","state":"completed","output":{"_result_ref":"cached-result","materialized":true}}`)
		case strings.HasSuffix(r.URL.Path, "/context-result"):
			resultWrites.Add(1)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			completed.Add(1)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			answer := `{"tool":{"name":"request_log_materialization","file":"fixture.log"},"memory":"continue"}`
			if modelCalls.Add(1) > 1 {
				answer = `{"result":{"summary":"reused result","memory":"cached materialization","verdict":"insufficient","unknowns":["synthetic"]}}`
			}
			data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": answer}, "finish_reason": "stop"}}})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()
	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(), MaxRetries: 1, Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Provider: "openai", BaseURL: srv.URL, Model: "mock", ContextWindow: 65536}}}}
	task := diagnosis.Task{JobID: "job", Issue: model.DiagnosisIssue{ID: "stage", Kind: "component"}, Run: model.DiagnosisRun{ID: "run", Deadline: time.Now().Add(time.Minute)}, Agent: model.DiagnosisAgent{ID: "agent", Executor: "remote", ExecutorID: "api"}, ExecutionCapabilities: diagnosis.TaskExecutionCapabilities{ContextProtocolVersion: diagnosis.OperationJournalVersion}, Tools: []diagnosis.ToolDefinition{{Name: "request_log_materialization", Description: "Synthetic materialization"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c.execute(ctx, task)
	if grants.Load() != 1 || modelCalls.Load() != 2 || resultWrites.Load() != 0 || completed.Load() != 1 {
		t.Fatalf("cached operation was replayed: grants=%d models=%d writes=%d completed=%d", grants.Load(), modelCalls.Load(), resultWrites.Load(), completed.Load())
	}
}

func TestDeterministicLocalToolRejectionUnwindsAndAllowsLLMSelfHealing(t *testing.T) {
	var modelCalls, grants, unwinds, completed atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/begin-operation"):
			grants.Add(1)
			fmt.Fprint(w, `{"key":"op-123","state":"executing"}`)
		case strings.HasSuffix(r.URL.Path, "/evidence/register-local"):
			// First call fails deterministically with HTTP 400
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprint(w, `local line range exceeds materialized content`)
		case strings.HasSuffix(r.URL.Path, "/context-result"):
			var body struct {
				NotExecuted bool   `json:"not_executed"`
				Error       string `json:"error"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.NotExecuted {
				unwinds.Add(1)
			}
			fmt.Fprint(w, `{"result_ref":"unwound"}`)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			completed.Add(1)
			fmt.Fprint(w, `{}`)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			// Turn 1: Emit invalid tool call
			answer := `{"tool":{"name":"register_local_evidence","materialization_id":"mat-fail","start_line":50000,"end_line":50000},"memory":"trying line 50000"}`
			if modelCalls.Add(1) > 1 {
				// Turn 2: LLM received tool_help error and self-healed to complete the task!
				answer = `{"result":{"summary":"self healed after tool error feedback","memory":"completed","verdict":"insufficient","unknowns":["synthetic"]}}`
			}
			data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": answer}, "finish_reason": "stop"}}})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()
	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: t.TempDir(), MaxRetries: 1, Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Provider: "openai", BaseURL: srv.URL, Model: "mock", ContextWindow: 65536}}}}
	task := diagnosis.Task{
		JobID:                 "job",
		Issue:                 model.DiagnosisIssue{ID: "stage", Kind: "component"},
		Run:                   model.DiagnosisRun{ID: "run", Deadline: time.Now().Add(time.Minute)},
		Agent:                 model.DiagnosisAgent{ID: "agent", Executor: "remote", ExecutorID: "api"},
		ExecutionCapabilities: diagnosis.TaskExecutionCapabilities{ContextProtocolVersion: diagnosis.OperationJournalVersion},
		Tools:                 []diagnosis.ToolDefinition{{Name: "register_local_evidence", Description: "Register evidence"}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	c.execute(ctx, task)

	if grants.Load() != 1 {
		t.Fatalf("expected 1 grant, got %d", grants.Load())
	}
	if unwinds.Load() != 1 {
		t.Fatalf("expected 1 unwind to rollback UnverifiedOperations, got %d", unwinds.Load())
	}
	if modelCalls.Load() != 2 {
		t.Fatalf("expected 2 model calls (self-healing after tool error feedback), got %d", modelCalls.Load())
	}
	if completed.Load() != 1 {
		t.Fatalf("expected stage to complete successfully via self-healing, got %d", completed.Load())
	}
}

func TestEvidenceRegistrationRejectedInRunCorrection(t *testing.T) {
	var completeCalls, modelCalls atomic.Int32
	var injectedCorrection atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/complete"):
			count := completeCalls.Add(1)
			if count == 1 {
				// First complete attempt fails with registration rejection
				http.Error(w, "【证据登记校验未通过】：登记证据文件 storage/engine.log (行号 99999..99999) 失败: local line range exceeds materialized content", http.StatusBadRequest)
				return
			}
			// Second complete attempt succeeds
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"ok":true,"terminal":true}`)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			turn := modelCalls.Add(1)
			// Read the prompt to verify instruction injection
			var body struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, m := range body.Messages {
				if strings.Contains(m.Content, "证据登记原地纠偏引导") {
					injectedCorrection.Store(true)
				}
			}

			answer := `{"result":{"summary":"analysis done","report":"found log","memory":"notes","workflow_action":"complete","register_evidences":[{"file":"storage/engine.log","start_line":99999,"end_line":99999}]}}`
			if turn > 1 {
				// Turn 2: corrected lines
				answer = `{"result":{"summary":"analysis done corrected","report":"found log","memory":"notes","workflow_action":"complete","register_evidences":[{"file":"storage/engine.log","start_line":10,"end_line":15}]}}`
			}
			data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": answer}, "finish_reason": "stop"}}})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()

	c := Client{
		ManagerURL: srv.URL,
		Token:      "runtime",
		WorkDir:    t.TempDir(),
		MaxRetries: 1,
		Executors: []Executor{
			{ID: "api", Kind: "api", Model: model.AIConfig{Provider: "openai", BaseURL: srv.URL, Model: "mock", ContextWindow: 65536}},
		},
	}
	task := diagnosis.Task{
		JobID: "job",
		Kind:  "squad",
		Issue: model.DiagnosisIssue{ID: "stage1", Kind: "squad_member"},
		Run:   model.DiagnosisRun{ID: "run1", Deadline: time.Now().Add(time.Minute)},
		Agent: model.DiagnosisAgent{ID: "member", Executor: "remote", ExecutorID: "api"},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c.execute(ctx, task)

	if completeCalls.Load() != 2 {
		t.Fatalf("expected 2 complete calls (1 rejection + 1 correction), got %d", completeCalls.Load())
	}
	if !injectedCorrection.Load() {
		t.Fatalf("expected 证据登记原地纠偏引导 to be injected into Agent instructions on correction retry")
	}
}

func TestEvidenceQuotaExhaustedGuidanceDoesNotSuggestFixingLineNumbers(t *testing.T) {
	var completeCalls, modelCalls atomic.Int32
	var sawQuotaGuidance, sawLineFixGuidance atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/complete"):
			if completeCalls.Add(1) == 1 {
				http.Error(w, "【证据登记校验未通过】[evidence_quota_exhausted]：小队证据配额已达上限（1000/1000），请停止登记新证据并直接复用已登记 evidence_ids 提交结果", http.StatusBadRequest)
				return
			}
			w.WriteHeader(http.StatusOK)
			fmt.Fprint(w, `{"ok":true,"terminal":true}`)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			turn := modelCalls.Add(1)
			var body struct {
				Messages []struct {
					Role    string `json:"role"`
					Content string `json:"content"`
				} `json:"messages"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			for _, m := range body.Messages {
				if strings.Contains(m.Content, "证据配额已满纠偏引导") {
					sawQuotaGuidance.Store(true)
				}
				if strings.Contains(m.Content, "请修正行号后重新提交") || strings.Contains(m.Content, "证据登记原地纠偏引导") {
					sawLineFixGuidance.Store(true)
				}
			}
			answer := `{"result":{"summary":"done","report":"report","memory":"notes","workflow_action":"complete","register_evidences":[{"file":"os/sys.log","start_line":10,"end_line":20}]}}`
			if turn > 1 {
				answer = `{"result":{"summary":"done reused","report":"report","memory":"notes","workflow_action":"complete"}}`
			}
			data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": answer}, "finish_reason": "stop"}}})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()

	c := Client{
		ManagerURL: srv.URL,
		Token:      "runtime",
		WorkDir:    t.TempDir(),
		MaxRetries: 1,
		Executors: []Executor{
			{ID: "api", Kind: "api", Model: model.AIConfig{Provider: "openai", BaseURL: srv.URL, Model: "mock", ContextWindow: 65536}},
		},
	}
	task := diagnosis.Task{
		JobID: "job-quota",
		Kind:  "squad",
		Issue: model.DiagnosisIssue{ID: "stage-os", Kind: "squad_member"},
		Run:   model.DiagnosisRun{ID: "run-os", Deadline: time.Now().Add(time.Minute)},
		Agent: model.DiagnosisAgent{ID: "os", Executor: "remote", ExecutorID: "api"},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c.execute(ctx, task)

	if completeCalls.Load() != 2 {
		t.Fatalf("expected 2 complete calls, got %d", completeCalls.Load())
	}
	if !sawQuotaGuidance.Load() {
		t.Fatal("expected quota exhausted guidance to be injected on retry")
	}
	if sawLineFixGuidance.Load() {
		t.Fatal("quota exhausted error must not inject line-number-fixing guidance")
	}
}

func TestRegisterRemoteEvidenceCommitsContextResultJournal(t *testing.T) {
	var modelCalls, grants, regCalls, resultWrites, completed atomic.Int32
	var gotOpKey, gotToolName atomic.Value

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/inference-budget"):
			fmt.Fprint(w, `{"allowed":true}`)
		case strings.HasSuffix(r.URL.Path, "/begin-operation"):
			grants.Add(1)
			fmt.Fprint(w, `{"key":"op-remote-ev-1","state":"executing"}`)
		case strings.HasSuffix(r.URL.Path, "/evidence/register-remote"):
			regCalls.Add(1)
			fmt.Fprint(w, `{"id":"ev-remote-1","verified":true}`)
		case strings.HasSuffix(r.URL.Path, "/context-result"):
			var body struct {
				OperationKey string `json:"operation_key"`
				NotExecuted  bool   `json:"not_executed"`
				Tool         struct {
					Name string `json:"name"`
				} `json:"tool"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			if !body.NotExecuted {
				resultWrites.Add(1)
				gotOpKey.Store(body.OperationKey)
				gotToolName.Store(body.Tool.Name)
			}
			fmt.Fprint(w, `{"result_ref":"ref-remote-ev-1"}`)
		case strings.HasSuffix(r.URL.Path, "/complete"):
			completed.Add(1)
			fmt.Fprint(w, `{"ok":true,"terminal":true}`)
		case strings.HasSuffix(r.URL.Path, "/chat/completions"):
			answer := `{"tool":{"name":"register_remote_evidence","file":"logs/osd.log","start_line":10,"end_line":12,"excerpt":"err","statement":"observed error"},"memory":"registered remote evidence"}`
			if modelCalls.Add(1) > 1 {
				answer = `{"result":{"summary":"done","memory":"verified","verdict":"insufficient","unknowns":["synthetic"]}}`
			}
			data, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{"delta": map[string]string{"content": answer}, "finish_reason": "stop"}}})
			w.Header().Set("Content-Type", "text/event-stream")
			fmt.Fprintf(w, "data: %s\n\ndata: [DONE]\n\n", data)
		default:
			fmt.Fprint(w, `{}`)
		}
	}))
	defer srv.Close()

	c := Client{
		ManagerURL: srv.URL,
		Token:      "runtime",
		WorkDir:    t.TempDir(),
		MaxRetries: 1,
		Executors: []Executor{
			{ID: "api", Kind: "api", Model: model.AIConfig{Provider: "openai", BaseURL: srv.URL, Model: "mock", ContextWindow: 65536}},
		},
	}
	task := diagnosis.Task{
		JobID:                 "job-remote-ev",
		Issue:                 model.DiagnosisIssue{ID: "stage", Kind: "component"},
		Run:                   model.DiagnosisRun{ID: "run", Deadline: time.Now().Add(time.Minute)},
		Agent:                 model.DiagnosisAgent{ID: "agent", Executor: "remote", ExecutorID: "api"},
		ExecutionCapabilities: diagnosis.TaskExecutionCapabilities{ContextProtocolVersion: diagnosis.ContextProtocolVersion},
		Tools:                 []diagnosis.ToolDefinition{{Name: "register_remote_evidence", Description: "Register remote evidence"}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c.execute(ctx, task)

	if grants.Load() != 1 {
		t.Fatalf("expected 1 begin-operation call, got %d", grants.Load())
	}
	if regCalls.Load() != 1 {
		t.Fatalf("expected 1 evidence/register-remote call, got %d", regCalls.Load())
	}
	if resultWrites.Load() != 1 {
		t.Fatalf("expected 1 context-result commit, got %d", resultWrites.Load())
	}
	if got, _ := gotOpKey.Load().(string); got != "op-remote-ev-1" {
		t.Fatalf("expected operation_key=op-remote-ev-1, got %q", got)
	}
	if got, _ := gotToolName.Load().(string); got != "register_remote_evidence" {
		t.Fatalf("expected tool.name=register_remote_evidence, got %q", got)
	}
	if completed.Load() != 1 {
		t.Fatalf("expected 1 complete call, got %d", completed.Load())
	}
}
