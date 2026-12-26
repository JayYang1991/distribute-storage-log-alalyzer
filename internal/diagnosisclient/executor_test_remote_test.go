package diagnosisclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestTestExecutorOnChunkStreamingAndForwardOnly(t *testing.T) {
	// 1. forward_only API executor performs local readiness self-check and emits chunk.
	cFwd := &Client{
		Executors: []Executor{
			{ID: "api-fwd", Name: "Forward API", Kind: "api", ForwardOnly: true},
		},
	}
	var fwdChunks []string
	resFwd, err := cFwd.TestExecutor(context.Background(), TestOptions{
		ExecutorID: "api-fwd",
		AsJSON:     true,
		LiveOutput: true,
		OnChunk: func(chunk string) {
			fwdChunks = append(fwdChunks, chunk)
		},
	})
	if err != nil {
		t.Fatalf("expected forward_only API test to succeed, got err=%v", err)
	}
	if !resFwd.Success {
		t.Fatalf("expected forward_only result.Success=true, got %+v", resFwd)
	}
	if !strings.Contains(resFwd.Response, "forward_only=true") {
		t.Fatalf("expected forward_only readiness message, got %q", resFwd.Response)
	}
	if len(fwdChunks) == 0 || !strings.Contains(strings.Join(fwdChunks, ""), "forward_only=true") {
		t.Fatalf("expected OnChunk to receive forward_only message, got %v", fwdChunks)
	}

	// 2. API executor resolves APIKeyEnv and streams chunks via OnChunk.
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer env-secret-key-999" {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"Hello \"}}]}\n\n"))
		_, _ = w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"world\"}}]}\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer apiServer.Close()

	t.Setenv("TEST_EXEC_API_KEY", "env-secret-key-999")
	cAPI := &Client{
		Executors: []Executor{
			{
				ID:        "api-main",
				Kind:      "api",
				APIKeyEnv: "TEST_EXEC_API_KEY",
				Model: model.AIConfig{
					Provider: "openai",
					BaseURL:  apiServer.URL,
					Model:    "gpt-test",
				},
			},
		},
	}
	var apiChunks strings.Builder
	resAPI, err := cAPI.TestExecutor(context.Background(), TestOptions{
		ExecutorID: "api-main",
		Prompt:     "ping",
		AsJSON:     true,
		LiveOutput: true,
		OnChunk: func(chunk string) {
			apiChunks.WriteString(chunk)
		},
	})
	if err != nil {
		t.Fatalf("expected API executor test to succeed, got err=%v", err)
	}
	if !resAPI.Success || strings.TrimSpace(resAPI.Response) != "Hello world" {
		t.Fatalf("unexpected API test result: %+v", resAPI)
	}
	if apiChunks.String() != "Hello world" {
		t.Fatalf("expected streamed API chunks 'Hello world', got %q", apiChunks.String())
	}

	// 3. Command executor delivers output via OnChunk even when AsJSON=true.
	exe, _ := os.Executable()
	t.Setenv("TEST_EXECUTOR_HELPER", "test-executor-helper")
	cCmd := &Client{
		WorkDir: t.TempDir(),
		Executors: []Executor{
			{ID: "cmd-agent", Kind: "command", Command: exe, InputMode: "prompt_stdin"},
		},
	}
	var cmdChunks strings.Builder
	resCmd, err := cCmd.TestExecutor(context.Background(), TestOptions{
		ExecutorID: "cmd-agent",
		Prompt:     "hello",
		AsJSON:     true,
		LiveOutput: true,
		OnChunk: func(chunk string) {
			cmdChunks.WriteString(chunk)
		},
	})
	if err != nil {
		t.Fatalf("expected command executor test to pass, got err=%v", err)
	}
	if !resCmd.Success {
		t.Fatalf("expected command test success, got %+v", resCmd)
	}
	if cmdChunks.Len() == 0 {
		t.Fatalf("expected command executor OnChunk to capture streaming output")
	}
}

func TestRemoteExecutorTestClaimStreamReportAndCancel(t *testing.T) {
	secretAPIKey := "sk-super-secret-token-123456"
	secretEnv := "env-secret-value-abcdef"
	runtimeToken := "rt-client-secret-987654"
	t.Setenv("EXEC_REMOTE_SECRET", secretAPIKey)

	var mu sync.Mutex
	var queuedReq *model.RuntimeExecutorTestRequest
	var chunkBuf strings.Builder
	var reported *model.RuntimeExecutorTestResult
	reportCh := make(chan model.RuntimeExecutorTestResult, 2)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/diagnosis/client/executor-test-claim", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		req := queuedReq
		queuedReq = nil
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(req)
	})
	mux.HandleFunc("/api/diagnosis/client/executor-test-chunk", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			RequestID string `json:"request_id"`
			Chunk     string `json:"chunk"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		chunkBuf.WriteString(body.Chunk)
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})
	mux.HandleFunc("/api/diagnosis/client/executor-test-report", func(w http.ResponseWriter, r *http.Request) {
		var res model.RuntimeExecutorTestResult
		if err := json.NewDecoder(r.Body).Decode(&res); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		mu.Lock()
		cp := res
		reported = &cp
		mu.Unlock()
		select {
		case reportCh <- res:
		default:
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})

	apiMock := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		// Echo sensitive values to ensure client redacts before uploading.
		msg := "ok api=" + secretAPIKey + " env=" + secretEnv + " tok=" + runtimeToken
		b, _ := json.Marshal(map[string]interface{}{
			"choices": []map[string]interface{}{
				{"delta": map[string]string{"content": msg}},
			},
		})
		_, _ = w.Write([]byte("data: " + string(b) + "\n\n"))
		_, _ = w.Write([]byte("data: [DONE]\n\n"))
	}))
	defer apiMock.Close()

	mgrMock := httptest.NewServer(mux)
	defer mgrMock.Close()

	c := &Client{
		ManagerURL: mgrMock.URL,
		Token:      runtimeToken,
		WorkDir:    t.TempDir(),
		Executors: []Executor{
			{
				ID:        "api-redact",
				Name:      "API Redact Test",
				Kind:      "api",
				APIKeyEnv: "EXEC_REMOTE_SECRET",
				Env:       map[string]string{"CUSTOM_API_TOKEN": secretEnv},
				Model: model.AIConfig{
					Provider: "openai",
					BaseURL:  apiMock.URL,
					Model:    "gpt-test",
				},
			},
		},
	}

	mu.Lock()
	queuedReq = &model.RuntimeExecutorTestRequest{
		RequestID:   "exectest-1",
		ExecutorID:  "api-redact",
		Prompt:      "ping",
		TimeoutSec:  15,
		RequestedBy: "admin",
		CreatedAt:   time.Now().UTC(),
	}
	mu.Unlock()

	c.triggerExecutorTestPoll(context.Background())

	select {
	case got := <-reportCh:
		if got.Status != "passed" || !got.Success {
			t.Fatalf("expected passed report, got %+v", got)
		}
		for _, leaked := range []string{secretAPIKey, secretEnv, runtimeToken} {
			if strings.Contains(got.Response, leaked) || strings.Contains(got.LiveOutput, leaked) {
				t.Fatalf("secret leaked in report: %+v", got)
			}
		}
		mu.Lock()
		uploaded := chunkBuf.String()
		mu.Unlock()
		for _, leaked := range []string{secretAPIKey, secretEnv, runtimeToken} {
			if strings.Contains(uploaded, leaked) {
				t.Fatalf("secret leaked in streamed chunk: %q", uploaded)
			}
		}
		if !strings.Contains(got.Response, "[REDACTED]") {
			t.Fatalf("expected [REDACTED] placeholder in response, got %q", got.Response)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for remote executor test report")
	}

	// Verify cancelExecutorTest aborts a hanging API stream and reports canceled status.
	cancelStarted := make(chan struct{})
	hangingAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(cancelStarted)
		<-r.Context().Done()
	}))
	defer hangingAPI.Close()

	c.Executors = []Executor{
		{
			ID:   "api-hang",
			Kind: "api",
			Model: model.AIConfig{
				Provider: "openai",
				BaseURL:  hangingAPI.URL,
				Model:    "gpt-hang",
			},
		},
	}

	mu.Lock()
	reported = nil
	queuedReq = &model.RuntimeExecutorTestRequest{
		RequestID:   "exectest-cancel-1",
		ExecutorID:  "api-hang",
		Prompt:      "hang",
		TimeoutSec:  30,
		RequestedBy: "admin",
		CreatedAt:   time.Now().UTC(),
	}
	mu.Unlock()

	c.triggerExecutorTestPoll(context.Background())

	select {
	case <-cancelStarted:
	case <-time.After(5 * time.Second):
		t.Fatal("hanging API request was never initiated")
	}

	if ok := c.cancelExecutorTest("exectest-cancel-1"); !ok {
		t.Fatal("expected cancelExecutorTest to find and cancel active test")
	}

	select {
	case got := <-reportCh:
		if got.Status != "canceled" || got.Success {
			t.Fatalf("expected canceled status after remote cancel, got %+v", got)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for canceled executor test report")
	}

	mu.Lock()
	_ = reported
	mu.Unlock()
}

func TestTriggerExecutorTestPollDoesNotLoseWakeupDuringInFlightClaim(t *testing.T) {
	firstClaimStarted := make(chan struct{})
	releaseFirstClaim := make(chan struct{})
	secondClaimed := make(chan struct{}, 1)

	var mu sync.Mutex
	claimCount := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/api/diagnosis/client/executor-test-claim", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		claimCount++
		n := claimCount
		mu.Unlock()
		if n == 1 {
			close(firstClaimStarted)
			<-releaseFirstClaim
			_, _ = w.Write([]byte("null"))
			return
		}
		if n == 2 {
			select {
			case secondClaimed <- struct{}{}:
			default:
			}
		}
		_, _ = w.Write([]byte("null"))
	})

	mgr := httptest.NewServer(mux)
	defer mgr.Close()

	c := &Client{
		ManagerURL: mgr.URL,
		Token:      "tok-wakeup",
	}

	c.triggerExecutorTestPoll(context.Background())

	select {
	case <-firstClaimStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first executor-test-claim was never initiated")
	}

	// Second wakeup arrives while the first empty claim is still in-flight.
	c.triggerExecutorTestPoll(context.Background())
	close(releaseFirstClaim)

	select {
	case <-secondClaimed:
	case <-time.After(3 * time.Second):
		t.Fatal("wakeup during in-flight executor-test-claim was lost")
	}
}

func TestTriggerSkillBuildPollDoesNotLoseWakeupDuringInFlightClaim(t *testing.T) {
	firstClaimStarted := make(chan struct{})
	releaseFirstClaim := make(chan struct{})
	secondClaimed := make(chan struct{}, 1)

	var mu sync.Mutex
	claimCount := 0
	mux := http.NewServeMux()
	mux.HandleFunc("/api/diagnosis/client/skill-build-claim", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		claimCount++
		n := claimCount
		mu.Unlock()
		if n == 1 {
			close(firstClaimStarted)
			<-releaseFirstClaim
			_, _ = w.Write([]byte("null"))
			return
		}
		if n == 2 {
			select {
			case secondClaimed <- struct{}{}:
			default:
			}
		}
		_, _ = w.Write([]byte("null"))
	})

	mgr := httptest.NewServer(mux)
	defer mgr.Close()

	c := &Client{
		ManagerURL: mgr.URL,
		Token:      "tok-wakeup",
	}

	c.triggerSkillBuildPoll(context.Background())

	select {
	case <-firstClaimStarted:
	case <-time.After(3 * time.Second):
		t.Fatal("first skill-build-claim was never initiated")
	}

	// Second wakeup arrives while the first empty claim is still in-flight.
	c.triggerSkillBuildPoll(context.Background())
	close(releaseFirstClaim)

	select {
	case <-secondClaimed:
	case <-time.After(3 * time.Second):
		t.Fatal("wakeup during in-flight skill-build-claim was lost")
	}
}
