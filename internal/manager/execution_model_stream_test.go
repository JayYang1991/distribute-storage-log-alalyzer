package manager

import (
	"context"
	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/diagnosisclient"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestExecutionModelIncrementalEndToEnd(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(fmt.Sprint("failure=", fail), func(t *testing.T) {
			s, _ := diagnosisServer(t)
			rt := executionTestRuntime(t, s)
			rt.Agents[0].APIForward = true
			rt.Agents[0].APIStream = true
			if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			defer cancel()
			gate := make(chan struct{})
			target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
					http.NotFound(w, r)
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"你"}}]}`+"\n\n")
				w.(http.Flusher).Flush()
				select {
				case <-gate:
				case <-r.Context().Done():
					return
				}
				if fail {
					return
				}
				fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"好"},"finish_reason":"stop"}],"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`+"\n\ndata: [DONE]\n\n")
			}))
			defer target.Close()
			manager := httptest.NewServer(http.HandlerFunc(s.handleDiagnosis))
			defer manager.Close()
			client := diagnosisclient.Client{ManagerURL: manager.URL, Token: "proxy-token", WorkDir: t.TempDir(), Executors: []diagnosisclient.Executor{{ID: "api", Kind: "api", ForwardOnly: true}}, MaxConcurrency: 1}
			clientDone := make(chan error, 1)
			go func() { clientDone <- client.Run(ctx) }()
			defer func() { cancel(); <-clientDone }()
			cfg := model.AIConfig{APIProxy: true, Provider: "openai", BaseURL: target.URL, Model: "target", RuntimeID: rt.ID, ExecutorID: "api", ContextWindow: 32768}
			chunks := make(chan string, 8)
			type result struct {
				text  string
				usage ai.TokenUsage
				err   error
			}
			done := make(chan result, 1)
			go func() {
				text, usage, err := s.streamExecutionModel(ctx, cfg, model.ExecutionModelRequest{Prompt: "test"}, func(text string) error { chunks <- text; return nil })
				done <- result{text, usage, err}
			}()
			select {
			case text := <-chunks:
				if text != "你" {
					t.Fatal("wrong first delta", text)
				}
			case <-ctx.Done():
				t.Fatal("first delta was buffered until completion")
			}
			select {
			case <-done:
				t.Fatal("model completed before target was released")
			default:
			}
			close(gate)
			select {
			case result := <-done:
				if fail {
					if result.err == nil || result.text != "你" {
						t.Fatalf("broken stream accepted: %+v", result)
					}
				} else if result.err != nil || result.text != "你好" || result.usage.TotalTokens != 5 {
					t.Fatalf("wrong final stream: %+v", result)
				}
			case <-ctx.Done():
				t.Fatal("stream did not terminate")
			}
		})
	}
}

func streamFixture(t *testing.T) (*Server, model.DiagnosisRuntime, *modelProxyRequest) {
	s, _ := diagnosisServer(t)
	rt := executionTestRuntime(t, s)
	p := &modelProxyRequest{runtimeID: rt.ID, ctx: context.Background(), claimed: true, response: make(chan modelProxyResponse, 256), task: diagnosis.Task{ModelRequest: &model.ExecutionModelRequest{Stream: true}}}
	s.modelProxyRequests = map[string]*modelProxyRequest{"stream": p}
	return s, rt, p
}
func streamChunk(t *testing.T, s *Server, rt model.DiagnosisRuntime, seq int, text string) int {
	raw, _ := json.Marshal(model.ExecutionModelChunk{RequestID: "stream", Sequence: seq, Delta: text})
	r := httptest.NewRequest("POST", "/", strings.NewReader(string(raw)))
	w := httptest.NewRecorder()
	s.handleExecutionModelChunk(w, r, rt)
	return w.Code
}
func streamFinish(t *testing.T, s *Server, rt model.DiagnosisRuntime, seq int, text, errText string) int {
	raw, _ := json.Marshal(map[string]any{"request_id": "stream", "final_sequence": seq, "text": text, "error": errText, "usage": ai.TokenUsage{TotalTokens: 5}})
	w := httptest.NewRecorder()
	s.handleExecutionModelComplete(w, httptest.NewRequest("POST", "/", strings.NewReader(string(raw))), rt)
	return w.Code
}
func TestModelStreamSequenceAndFinalization(t *testing.T) {
	s, rt, p := streamFixture(t)
	wrong := rt
	wrong.ID = "other"
	if streamChunk(t, s, wrong, 1, "你") != 409 {
		t.Fatal("foreign runtime wrote a delta")
	}
	if streamChunk(t, s, rt, 1, "你") != 200 || streamChunk(t, s, rt, 1, "你") != 200 {
		t.Fatal("delta retry rejected")
	}
	if len(p.response) != 1 {
		t.Fatal("duplicate delta emitted")
	}
	if streamChunk(t, s, rt, 1, "different") != 409 || streamChunk(t, s, rt, 3, "gap") != 409 {
		t.Fatal("conflicting or unordered delta accepted")
	}
	if streamFinish(t, s, rt, 0, "", "") != 409 || streamFinish(t, s, rt, 1, "wrong", "") != 409 {
		t.Fatal("inconsistent final accepted")
	}
	if streamChunk(t, s, rt, 2, "好") != 200 {
		t.Fatal("second delta rejected")
	}
	if streamFinish(t, s, rt, 2, "", "") != 200 || streamFinish(t, s, rt, 2, "", "") != 200 {
		t.Fatal("final retry rejected")
	}
	if len(p.response) != 3 {
		t.Fatal("final emitted more than once")
	}
	<-p.response
	<-p.response
	final := <-p.response
	if final.Text != "你好" || final.Usage.TotalTokens != 5 {
		t.Fatal("final text or usage lost")
	}
	if streamChunk(t, s, rt, 3, "late") != 409 {
		t.Fatal("late delta accepted")
	}
}
func TestModelStreamFailureAfterLostAckAndBounds(t *testing.T) {
	s, rt, p := streamFixture(t)
	if streamChunk(t, s, rt, 1, "partial") != 200 || streamFinish(t, s, rt, 0, "", "upload failed") != 200 {
		t.Fatal("cannot close failed stream after ambiguous ACK")
	}
	<-p.response
	final := <-p.response
	if final.Error == "" {
		t.Fatal("partial stream treated as success")
	}
	s, rt, p = streamFixture(t)
	if streamChunk(t, s, rt, 1, strings.Repeat("x", (16<<10)+1)) != 400 {
		t.Fatal("oversized batch accepted")
	}
	chunks := model.MaxExecutionModelOutputBytes / (16 << 10)
	for seq := 1; seq <= chunks; seq++ {
		if streamChunk(t, s, rt, seq, strings.Repeat("x", 16<<10)) != 200 {
			t.Fatal("valid output rejected")
		}
	}
	nextSeq := chunks + 1
	if rem := model.MaxExecutionModelOutputBytes % (16 << 10); rem > 0 {
		if streamChunk(t, s, rt, nextSeq, strings.Repeat("x", rem)) != 200 {
			t.Fatal("valid remainder output rejected")
		}
		nextSeq++
	}
	if streamChunk(t, s, rt, nextSeq, "x") != 400 {
		t.Fatal("output budget not enforced")
	}
	p.task.ModelRequest.Stream = false
	if streamChunk(t, s, rt, nextSeq, "x") != 409 {
		t.Fatal("unnegotiated stream accepted")
	}
}

func TestExecutionModelStreamConsumerCancellationStopsUpstream(t *testing.T) {
	s, _ := diagnosisServer(t)
	rt := executionTestRuntime(t, s)
	rt.Agents[0].APIForward = true
	rt.Agents[0].APIStream = true
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	upstreamCanceled := make(chan struct{})
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, `data: {"choices":[{"delta":{"content":"first"}}]}`+"\n\n")
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(upstreamCanceled)
	}))
	defer target.Close()
	manager := httptest.NewServer(http.HandlerFunc(s.handleDiagnosis))
	defer manager.Close()
	client := diagnosisclient.Client{ManagerURL: manager.URL, Token: "proxy-token", WorkDir: t.TempDir(), Executors: []diagnosisclient.Executor{{ID: "api", Kind: "api", ForwardOnly: true}}}
	clientDone := make(chan error, 1)
	go func() { clientDone <- client.Run(ctx) }()
	defer func() { cancel(); <-clientDone }()
	cfg := model.AIConfig{APIProxy: true, Provider: "openai", BaseURL: target.URL, Model: "target", RuntimeID: rt.ID, ExecutorID: "api", ContextWindow: 32768}
	stopped := errors.New("consumer stopped")
	_, _, err := s.streamExecutionModel(ctx, cfg, model.ExecutionModelRequest{Prompt: "test"}, func(string) error { return stopped })
	if !errors.Is(err, stopped) {
		t.Fatal("consumer cancellation lost", err)
	}
	if s.activeModelClaims(rt.ID) != 0 {
		t.Fatal("cancelled request retained runtime capacity")
	}
	select {
	case <-upstreamCanceled:
	case <-time.After(4 * time.Second):
		t.Fatal("upstream generation continued after consumer cancellation")
	}
}

func TestModelChunkHeartbeatDoesNotWritePerDelta(t *testing.T) {
	s, rt, _ := streamFixture(t)
	send := func(seq int) {
		raw, _ := json.Marshal(model.ExecutionModelChunk{RequestID: "stream", Sequence: seq, Delta: "x"})
		req := httptest.NewRequest("POST", "/api/diagnosis/client/model-chunk", strings.NewReader(string(raw)))
		req.Header.Set("Authorization", "Bearer proxy-token")
		w := httptest.NewRecorder()
		s.handleDiagnosis(w, req)
		if w.Code != 200 {
			t.Fatalf("chunk status %d %s", w.Code, w.Body)
		}
	}
	before, err := s.store.ListDiagnosisRuntimes()
	if err != nil || len(before) != 1 {
		t.Fatal(err)
	}
	send(1)
	after, _ := s.store.ListDiagnosisRuntimes()
	if !after[0].LastSeen.Equal(before[0].LastSeen) {
		t.Fatal("fresh runtime heartbeat persisted for every delta")
	}
	rt.LastSeen = time.Now().Add(-10 * time.Second)
	if err = s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	send(2)
	after, _ = s.store.ListDiagnosisRuntimes()
	if !after[0].LastSeen.After(rt.LastSeen) {
		t.Fatal("streaming runtime heartbeat never refreshed")
	}
}

func TestExecutionModelStreamEndpointSingleConnection(t *testing.T) {
	s, _, pending := streamFixture(t)
	ndjson := strings.Join([]string{
		`{"request_id":"stream","delta":"hello "}`,
		`{"request_id":"stream","delta":"world"}`,
		`{"request_id":"stream","done":true,"usage":{"prompt_tokens":3,"completion_tokens":2,"total_tokens":5}}`,
		"",
	}, "\n")
	req := httptest.NewRequest(http.MethodPost, "/api/diagnosis/client/model-stream", strings.NewReader(ndjson))
	req.Header.Set("Authorization", "Bearer proxy-token")
	req.Header.Set("Content-Type", "application/x-ndjson")
	w := httptest.NewRecorder()
	s.handleDiagnosis(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("model-stream status %d: %s", w.Code, w.Body.String())
	}

	var got strings.Builder
	var final modelProxyResponse
	for i := 0; i < 3; i++ {
		select {
		case resp := <-pending.response:
			if resp.Delta != "" {
				got.WriteString(resp.Delta)
			} else {
				final = resp
			}
		case <-time.After(time.Second):
			t.Fatalf("timed out waiting for frame %d", i)
		}
	}
	if got.String() != "hello world" {
		t.Fatalf("expected deltas %q, got %q", "hello world", got.String())
	}
	if final.Text != "hello world" || final.Usage.TotalTokens != 5 {
		t.Fatalf("unexpected final response: %+v", final)
	}
	if pending.streamVia != "stream" || pending.getFirstChunkAt().IsZero() || !pending.completed {
		t.Fatalf("expected stream metadata recorded, got via=%q firstChunkAt=%v completed=%v", pending.streamVia, pending.getFirstChunkAt(), pending.completed)
	}
}

func TestClaimExecutionModelShortCircuitsWhenEmpty(t *testing.T) {
	s, rt, _ := streamFixture(t)
	s.modelProxyMu.Lock()
	delete(s.modelProxyRequests, "stream")
	s.modelProxyMu.Unlock()
	if task := s.claimExecutionModel(rt); task != nil {
		t.Fatalf("expected nil task when no pending model proxy requests exist, got %+v", task)
	}
}
