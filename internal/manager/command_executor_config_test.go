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

	// 1. Non-shell command executor accepts all P0/P1/P2 extension fields.
	okW := doPatch("custom-cli", "hash-custom-1", map[string]interface{}{
		"preset":                    "claude",
		"protocol":                  "stdio_rpc_v1",
		"sandbox_mode":              "workspace_ro_inputs",
		"input_mode":                "prompt_stdin",
		"output_format":             "claude_stream",
		"result_field":              "result.text",
		"trace_format":              "claude",
		"session_mode":              "capture",
		"session_id_field":          "session_id",
		"mcp_mode":                  "file_json",
		"stateless_args":            []string{"--ephemeral"},
		"model_args":                []string{"--model", "{model}"},
		"mcp_args":                  []string{"--mcp-config", "{mcp_config_file}"},
		"system_args":               []string{"--system-file", "{system_file}"},
		"live_trace_args":           []string{"--output-format", "stream-json"},
		"quiet_args":                []string{"--output-format", "json"},
		"cleanup_args":              []string{"delete", "{session_id}"},
		"cleanup_ignore_patterns":   []string{"not found"},
		"version_args":              []string{"--version"},
		"min_version":               "2.0.0",
		"health_args":               []string{"auth", "status"},
		"delta_field":               "delta.text",
		"usage_input_field":         "usage.in",
		"usage_output_field":        "usage.out",
		"usage_cache_read_field":    "usage.cache",
		"cost_field":                "cost_usd",
		"trace_type_field":          "evt.type",
		"trace_tool_field":          "tool.name",
		"trace_text_field":          "delta.content",
		"skill_dirs":                []string{".claude/skills"},
		"fatal_error_patterns":      []string{"usage limit"},
		"context_exceeded_patterns": []string{"context too long"},
	})
	if okW.Code != http.StatusOK {
		t.Fatalf("expected 200 for custom command extension patch, got %d (%s)", okW.Code, okW.Body.String())
	}

	// 2. Non-command executor rejects command extension fields (400).
	for _, field := range []string{
		"preset", "protocol", "sandbox_mode", "output_format", "result_field", "delta_field",
		"usage_input_field", "usage_output_field", "usage_cache_read_field", "cost_field",
		"trace_format", "trace_type_field", "trace_tool_field", "trace_text_field",
		"session_mode", "session_id_field", "mcp_mode", "min_version",
		"stateless_args", "model_args", "mcp_args", "system_args", "live_trace_args", "quiet_args",
		"cleanup_args", "cleanup_ignore_patterns", "version_args", "health_args", "skill_dirs", "fatal_error_patterns", "context_exceeded_patterns",
	} {
		var val interface{} = "x"
		if field == "stateless_args" || field == "model_args" || field == "mcp_args" || field == "system_args" || field == "live_trace_args" || field == "quiet_args" || field == "cleanup_args" || field == "cleanup_ignore_patterns" || field == "version_args" || field == "health_args" || field == "skill_dirs" || field == "fatal_error_patterns" || field == "context_exceeded_patterns" {
			val = []string{"x"}
		}
		w := doPatch("codex-main", "hash-codex-1", map[string]interface{}{field: val})
		if w.Code != http.StatusBadRequest {
			t.Errorf("expected 400 rejecting %s on codex, got %d (%s)", field, w.Code, w.Body.String())
		}
	}

	// 3. Generic shell under safe_only rejects arg mutations (403).
	for _, field := range []string{"stateless_args", "model_args", "mcp_args", "system_args", "live_trace_args", "quiet_args", "cleanup_args", "version_args", "health_args"} {
		w := doPatch("shell-cli", "hash-shell-1", map[string]interface{}{field: []string{"-c", "echo hi"}})
		if w.Code != http.StatusForbidden {
			t.Errorf("expected 403 blocking %s on generic shell under safe_only, got %d (%s)", field, w.Code, w.Body.String())
		}
	}

	// 4. safe_only blocks downgrading sandbox_mode (403).
	rt, err := st.GetDiagnosisRuntime(runtimeID)
	if err != nil {
		t.Fatal(err)
	}
	rt.Agents[0].Config.SandboxMode = "workspace_strict"
	if err := st.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	downgradeW := doPatch("custom-cli", "hash-custom-1", map[string]interface{}{"sandbox_mode": "workspace_ro_inputs"})
	if downgradeW.Code != http.StatusForbidden {
		t.Fatalf("expected 403 blocking sandbox_mode downgrade under safe_only, got %d (%s)", downgradeW.Code, downgradeW.Body.String())
	}
}
