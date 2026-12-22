package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCLIIssueCommands(t *testing.T) {
	var seen []string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen = append(seen, r.Method+" "+r.URL.Path)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/diagnosis/tasks/search":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"total": 1,
				"items": []map[string]interface{}{
					{"id": "job-1", "kind": "squad", "status": "blocked", "title": "Disk check", "waiting_human": true},
				},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/diagnosis/jobs/job-1":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"id": "job-1", "events": []string{"e1"}, "messages": []string{"m1"}, "config": map[string]string{},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/diagnosis/tasks/job-1/runs":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"job_id": "job-1", "total": 1, "runs": []interface{}{}})
		case r.Method == http.MethodGet && r.URL.Path == "/api/diagnosis/tasks/job-1/run-messages":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"job_id": "job-1", "total": 1, "messages": []interface{}{}})
		default:
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
		}
	}))
	defer ts.Close()

	base := []string{"--manager-url", ts.URL, "--api-token", "tok"}
	cases := [][]string{
		append([]string{"issue", "search", "--q", "Disk", "--compact"}, base...),
		append([]string{"issue", "get", "--id", "job-1", "--compact"}, base...),
		append([]string{"issue", "runs", "--id", "job-1"}, base...),
		append([]string{"issue", "run-messages", "--id", "job-1", "--limit", "10"}, base...),
		append([]string{"issue", "create", "--title", "New", "--squad", "sq-1"}, base...),
		append([]string{"issue", "comment", "--id", "job-1", "--body", "hi @bob"}, base...),
		append([]string{"issue", "cancel", "--id", "job-1"}, base...),
		append([]string{"issue", "rerun", "--id", "job-1", "--guidance", "retry"}, base...),
	}
	for _, args := range cases {
		var out bytes.Buffer
		if err := run(context.Background(), args, &out); err != nil {
			t.Fatalf("args %v failed: %v", args, err)
		}
		if args[1] == "search" && !strings.Contains(out.String(), "[WAITING_HUMAN]") {
			t.Fatalf("expected WAITING_HUMAN marker in search output: %s", out.String())
		}
		if args[1] == "get" && strings.Contains(out.String(), `"events"`) {
			t.Fatalf("expected compact get to strip events: %s", out.String())
		}
	}
	if len(seen) != len(cases) {
		t.Fatalf("expected %d requests, saw %v", len(cases), seen)
	}
}

func TestCLIMCPStdioBridge(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/mcp" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.Header.Get("Authorization") != "Bearer secret-tok" {
			t.Errorf("missing bearer header: %q", r.Header.Get("Authorization"))
		}
		var req map[string]interface{}
		_ = json.NewDecoder(r.Body).Decode(&req)
		if req["method"] == "notifications/initialized" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      req["id"],
			"result":  map[string]interface{}{"ok": true},
		})
	}))
	defer ts.Close()

	in := strings.NewReader("{\"jsonrpc\":\"2.0\",\"id\":1,\"method\":\"ping\"}\n{\"jsonrpc\":\"2.0\",\"method\":\"notifications/initialized\"}\n")
	var out bytes.Buffer
	if err := runMCPStdio(context.Background(), []string{"--manager-url", ts.URL, "--api-token", "secret-tok"}, in, &out); err != nil {
		t.Fatalf("runMCPStdio failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], `"id":1`) {
		t.Fatalf("expected exactly 1 response line (notification suppressed), got %v", lines)
	}
}
