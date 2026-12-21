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

func TestAutopilotCLICommands(t *testing.T) {
	var seenAuth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/api/diagnosis/autopilots":
			_ = json.NewEncoder(w).Encode([]map[string]interface{}{
				{"id": "ap-1", "name": "Nightly", "enabled": true, "target_kind": "squad", "schedule_cron": "@daily", "run_count": 3, "last_status": "done"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/diagnosis/autopilots/ap-1":
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"id": "ap-1", "name": "Nightly"})
		case r.Method == http.MethodPost && r.URL.Path == "/api/diagnosis/autopilots/ap-1/trigger":
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"ok":  true,
				"run": map[string]interface{}{"id": "aprun-1", "job_id": "job-1", "status": "running"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/api/diagnosis/autopilots/ap-1/runs":
			_ = json.NewEncoder(w).Encode([]map[string]interface{}{
				{"id": "aprun-1", "trigger_source": "manual", "status": "done", "job_id": "job-1", "started_at": "2026-12-21T00:00:00Z"},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	baseArgs := []string{"--manager-url", srv.URL, "--api-token", "tok-123"}

	var out bytes.Buffer
	if err := run(context.Background(), append([]string{"autopilot", "list"}, baseArgs...), &out); err != nil {
		t.Fatalf("autopilot list: %v", err)
	}
	if !strings.Contains(out.String(), "ap-1") || !strings.Contains(out.String(), "Nightly") {
		t.Fatalf("unexpected list output: %s", out.String())
	}
	if seenAuth != "Bearer tok-123" {
		t.Fatalf("expected bearer token header, got %q", seenAuth)
	}

	out.Reset()
	if err := run(context.Background(), append([]string{"autopilot", "get", "--id", "ap-1"}, baseArgs...), &out); err != nil {
		t.Fatalf("autopilot get: %v", err)
	}
	if !strings.Contains(out.String(), `"Nightly"`) {
		t.Fatalf("unexpected get output: %s", out.String())
	}

	out.Reset()
	if err := run(context.Background(), append([]string{"autopilot", "trigger", "--id", "ap-1", "--payload", "manual test"}, baseArgs...), &out); err != nil {
		t.Fatalf("autopilot trigger: %v", err)
	}
	if !strings.Contains(out.String(), "job=job-1") {
		t.Fatalf("unexpected trigger output: %s", out.String())
	}

	out.Reset()
	if err := run(context.Background(), append([]string{"autopilot", "runs", "--id", "ap-1", "--limit", "5"}, baseArgs...), &out); err != nil {
		t.Fatalf("autopilot runs: %v", err)
	}
	if !strings.Contains(out.String(), "aprun-1") {
		t.Fatalf("unexpected runs output: %s", out.String())
	}
}
