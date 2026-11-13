package agentcli

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosisclient"
	"dist-log-analyzer/internal/model"
)

func TestDaemonControlSingleInstanceAndShutdown(t *testing.T) {
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "register") {
			fmt.Fprint(w, `{"id":"test-runtime","approved":true}`)
		} else {
			fmt.Fprint(w, "null")
		}
	}))
	defer manager.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := Config{ManagerURL: manager.URL, Token: "test-token", Executors: []diagnosisclient.Executor{{ID: "api", Kind: "api", Model: model.AIConfig{BaseURL: manager.URL, Model: "unused"}}}}
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- RunDaemon(ctx, path, "test") }()
	ready := false
	for n := 0; n < 200; n++ {
		if _, e := Control(path, "status"); e == nil {
			ready = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ready {
		t.Fatal("daemon did not expose control endpoint")
	}
	tasks, st, err := QueryTasks(path)
	if err != nil {
		t.Fatalf("QueryTasks failed: %v", err)
	}
	if st.PID == 0 {
		t.Fatalf("expected non-zero PID in status, got %d", st.PID)
	}
	if len(tasks) != 0 {
		t.Fatalf("expected 0 active tasks on idle daemon, got %d", len(tasks))
	}
	if err := RunDaemon(ctx, path, "duplicate"); err == nil {
		t.Fatal("duplicate daemon accepted")
	}
	if _, err := Control(path, "stop"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("daemon did not stop")
	}
	if _, err := Control(path, "status"); err == nil {
		t.Fatal("stopped daemon still responds")
	}
}

func TestConfigEnvironmentSecretsAreNotPersisted(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	t.Setenv("TEST_RUNTIME_SECRET", "runtime-secret")
	t.Setenv("TEST_MODEL_SECRET", "model-secret")
	cfg := Config{ManagerURL: "https://example.invalid", TokenEnv: "TEST_RUNTIME_SECRET", Executors: []diagnosisclient.Executor{{ID: "api", Kind: "api", APIKeyEnv: "TEST_MODEL_SECRET", Model: model.AIConfig{BaseURL: "https://example.invalid", Model: "test"}}}}
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	loaded, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	client := loaded.Client(path, "test")
	if client.Token != "runtime-secret" || client.Executors[0].Model.APIKey != "model-secret" {
		t.Fatal("credential references not resolved")
	}
	if err = SaveConfig(path, loaded); err != nil {
		t.Fatal(err)
	}
	loaded, err = LoadConfig(path)
	if err != nil || loaded.Token != "" || loaded.Executors[0].Model.APIKey != "" {
		t.Fatal("resolved credentials persisted")
	}
	// Configured env references take precedence even when empty: no silent
	// fallback to a stale inline credential in a service account's config.
	loaded.Token = "old-runtime"
	loaded.Executors[0].Model.APIKey = "old-model"
	t.Setenv("TEST_RUNTIME_SECRET", "")
	t.Setenv("TEST_MODEL_SECRET", "")
	client = loaded.Client(path, "test")
	if client.Token != "" || client.Executors[0].Model.APIKey != "" {
		t.Fatal("empty environment reference fell back to inline secret")
	}
	loaded.TokenEnv = ""
	loaded.Executors[0].APIKeyEnv = ""
	client = loaded.Client(path, "test")
	if client.Token != "old-runtime" || client.Executors[0].Model.APIKey != "old-model" {
		t.Fatal("inline credentials without env references were ignored")
	}
}

func TestDaemonStatusCapturesAndClearsRegistrationError(t *testing.T) {
	var failReg atomic.Bool
	failReg.Store(true)
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "register") {
			if failReg.Load() {
				http.Error(w, "registration_key required", http.StatusBadRequest)
				return
			}
			fmt.Fprint(w, `{"id":"test-runtime","approved":true}`)
			return
		}
		fmt.Fprint(w, "null")
	}))
	defer manager.Close()
	path := filepath.Join(t.TempDir(), "config.json")
	cfg := Config{ManagerURL: manager.URL, Token: "test-token", Executors: []diagnosisclient.Executor{{ID: "api", Kind: "api", Model: model.AIConfig{BaseURL: manager.URL, Model: "unused"}}}}
	if err := SaveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- RunDaemon(ctx, path, "test") }()

	var gotErrStatus Status
	for n := 0; n < 200; n++ {
		if st, e := Control(path, "status"); e == nil && st.LastError != "" {
			gotErrStatus = st
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if !strings.Contains(gotErrStatus.LastError, "HTTP 400") {
		t.Fatalf("expected Status.LastError to capture HTTP 400 registration failure, got %q", gotErrStatus.LastError)
	}

	failReg.Store(false)
	var cleared bool
	for n := 0; n < 400; n++ {
		if st, e := Control(path, "status"); e == nil && (st.State == "registered" || st.State == "idle") && st.LastError == "" {
			cleared = true
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !cleared {
		st, _ := Control(path, "status")
		t.Fatalf("expected Status.LastError to clear after successful registration, got state=%q last_error=%q", st.State, st.LastError)
	}
	_, _ = Control(path, "stop")
	<-done
}
