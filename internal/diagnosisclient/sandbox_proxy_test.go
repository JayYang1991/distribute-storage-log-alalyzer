package diagnosisclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestSandboxProxyForwardsWithoutLeakingToken(t *testing.T) {
	var seenAuth string
	var seenPath string
	var seenJobID string

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenPath = r.URL.Path
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if j, ok := body["job_id"].(string); ok {
			seenJobID = j
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(model.SandboxExecResponse{
			Node:     "worker-01",
			ExitCode: 0,
			Stdout:   "ok\n",
		})
	}))
	defer srv.Close()

	c := &Client{
		ManagerURL: srv.URL,
		Token:      "secret-runtime-tok",
	}
	ws, err := NewTaskWorkspace(t.TempDir(), "rt-1", "job-1", "issue-1", "run-1")
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := c.startSandboxProxy(ws, "job-1", "run-1")
	if err != nil {
		t.Fatal(err)
	}
	defer proxy.Close()

	var resp model.SandboxExecResponse
	if err := DoSandboxProxyCall(context.Background(), proxy.Addr(), "/exec", model.SandboxExecRequest{
		Command: "echo ok",
	}, &resp, 5*time.Second); err != nil {
		t.Fatalf("proxy exec failed: %v", err)
	}
	if resp.Stdout != "ok\n" || resp.Node != "worker-01" {
		t.Fatalf("unexpected response: %+v", resp)
	}
	if seenAuth != "Bearer secret-runtime-tok" {
		t.Fatalf("expected daemon to attach runtime token, got %q", seenAuth)
	}
	if !strings.HasSuffix(seenPath, "/sandbox/exec") || seenJobID != "job-1" {
		t.Fatalf("unexpected forwarded request path=%q job_id=%q", seenPath, seenJobID)
	}
}
