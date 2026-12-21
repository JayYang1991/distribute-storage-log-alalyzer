package manager

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestRuntimeCommandExecutorExtensionPatchPolicies(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminToken := "cmd-ext-admin-tok"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{Username: "admin", Role: model.RoleAdmin, Status: "active"})
	adminHeader := "Bearer " + adminToken

	rtTok := "rt-cmd-ext-tok"
	sum := sha256.Sum256([]byte(rtTok))
	runtimeID := "rt-cmd-ext-1"

	if err := st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID:                 runtimeID,
		Name:               "cmd-ext-node",
		Approved:           true,
		TokenHash:          hex.EncodeToString(sum[:]),
		RemoteConfigPolicy: "safe_only",
		LastSeen:           time.Now().UTC(),
		Agents: []model.DiagnosisCapability{
			{
				ID:        "custom-cli",
				Name:      "Custom CLI",
				Kind:      "command",
				Available: true,
				Config: &model.ExecutorConfigSnapshot{
					Command:            "/opt/tools/custom-cli",
					ConfigHash:         "hash-custom-1",
					RemoteConfigPolicy: "safe_only",
				},
			},
			{
				ID:        "shell-cli",
				Name:      "Shell CLI",
				Kind:      "command",
				Available: true,
				Config: &model.ExecutorConfigSnapshot{
					Command:            "/bin/bash",
					ConfigHash:         "hash-shell-1",
					RemoteConfigPolicy: "safe_only",
				},
			},
			{
				ID:        "codex-main",
				Name:      "Codex Main",
				Kind:      "codex",
				Available: true,
				Config: &model.ExecutorConfigSnapshot{
					Command:            "codex",
					ConfigHash:         "hash-codex-1",
					RemoteConfigPolicy: "safe_only",
				},
			},
		},
	}); err != nil {
		t.Fatal(err)
	}

	doPatch := func(execID, baseHash string, patch map[string]interface{}) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]interface{}{
			"base_config_hash": baseHash,
			"patch":            patch,
		})
		req := httptest.NewRequest(http.MethodPatch, "/api/diagnosis/runtimes/"+runtimeID+"/executors/"+execID, bytes.NewReader(body))
		req.Header.Set("Authorization", adminHeader)
		w := httptest.NewRecorder()
		srv.Handler().ServeHTTP(w, req)
		return w
	}

	// 1. Non-shell command executor accepts all 11 extension fields.
	okW := doPatch("custom-cli", "hash-custom-1", map[string]interface{}{
		"preset":               "claude",
		"input_mode":           "prompt_stdin",
		"output_format":        "claude_stream",
		"result_field":         "result.text",
		"trace_format":         "claude",
		"session_mode":         "capture",
		"session_id_field":     "session_id",
		"stateless_args":       []string{"--ephemeral"},
		"cleanup_args":         []string{"delete", "{session_id}"},
		"version_args":         []string{"--version"},
		"skill_dirs":           []string{".claude/skills"},
		"fatal_error_patterns": []string{"usage limit"},
	})
	if okW.Code != http.StatusOK {
		t.Fatalf("expected 200 for custom command extension patch, got %d (%s)", okW.Code, okW.Body.String())
	}

	// 2. Non-command executor rejects command extension fields (400).
	for _, field := range []string{"preset", "output_format", "result_field", "trace_format", "session_mode", "session_id_field", "stateless_args", "cleanup_args", "version_args", "skill_dirs", "fatal_error_patterns"} {
		var val interface{} = "x"
		if field == "stateless_args" || field == "cleanup_args" || field == "version_args" || field == "skill_dirs" || field == "fatal_error_patterns" {
			val = []string{"x"}
		}
		w := doPatch("codex-main", "hash-codex-1", map[string]interface{}{field: val})
		if w.Code != http.StatusBadRequest {
			t.Errorf("expected 400 rejecting %s on codex, got %d (%s)", field, w.Code, w.Body.String())
		}
	}

	// 3. Generic shell under safe_only rejects stateless_args / cleanup_args / version_args (403).
	for _, field := range []string{"stateless_args", "cleanup_args", "version_args"} {
		w := doPatch("shell-cli", "hash-shell-1", map[string]interface{}{field: []string{"-c", "echo hi"}})
		if w.Code != http.StatusForbidden {
			t.Errorf("expected 403 blocking %s on generic shell under safe_only, got %d (%s)", field, w.Code, w.Body.String())
		}
	}
}
