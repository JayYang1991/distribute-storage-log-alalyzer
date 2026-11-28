package manager

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestRuntimeExecutorConfigAPIEndToEnd(t *testing.T) {
	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(tmpDir))

	adminToken := "test-admin-cfg-token"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{
		Username: "admin",
		Role:     model.RoleAdmin,
		Status:   "active",
	})
	adminHeader := "Bearer " + adminToken

	viewerToken := "test-viewer-cfg-token"
	srv.sessions.Store(viewerToken, "viewer")
	_ = st.SaveUser(&model.User{
		Username: "viewer",
		Role:     model.RoleUser,
		Status:   "active",
	})
	viewerHeader := "Bearer " + viewerToken

	rawToken := "rt-exec-cfg-token-1"
	tokHash := sha256.Sum256([]byte(rawToken))
	runtimeID := "rt-cfg-node-1"

	initialAgents := []model.DiagnosisCapability{
		{
			ID:        "py-correlate",
			Name:      "Python Correlator",
			Kind:      "command",
			Available: true,
			Config: &model.ExecutorConfigSnapshot{
				Command:            "/opt/tools/correlate.py",
				InputMode:          "stdin",
				Args:               []string{"--fast"},
				ResumeArgs:         []string{"--resume", "{session_id}"},
				ConfigHash:         "hash-v1",
				RemoteConfigPolicy: "safe_only",
				Model: &model.ExecutorModelSnapshot{
					Model:     "gpt-5-mini",
					HasAPIKey: true,
				},
				Env: []model.ExecutorEnvEntry{
					{Key: "LOG_LEVEL", Value: "info"},
					{Key: "OPENAI_API_KEY", Redacted: true},
				},
			},
		},
		{
			ID:        "claude-main",
			Name:      "Claude Main",
			Kind:      "claude",
			Available: true,
			Config: &model.ExecutorConfigSnapshot{
				Command:            "claude",
				ConfigHash:         "hash-claude-1",
				RemoteConfigPolicy: "safe_only",
			},
		},
	}

	if err := st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID:                 runtimeID,
		Name:               "storage-node-01",
		Approved:           true,
		TokenHash:          hex.EncodeToString(tokHash[:]),
		RemoteConfigPolicy: "safe_only",
		LastSeen:           time.Now().UTC(),
		Agents:             initialAgents,
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Viewer can GET executor details, but cannot PATCH (403).
	getReq := httptest.NewRequest(http.MethodGet, "/api/diagnosis/runtimes/"+runtimeID+"/executors/py-correlate", nil)
	getReq.Header.Set("Authorization", viewerHeader)
	getW := httptest.NewRecorder()
	srv.Handler().ServeHTTP(getW, getReq)
	if getW.Code != http.StatusOK {
		t.Fatalf("viewer GET executor failed: code=%d body=%s", getW.Code, getW.Body.String())
	}

	patchPayload, _ := json.Marshal(map[string]interface{}{
		"base_config_hash": "hash-v1",
		"patch": map[string]interface{}{
			"args": []string{"--deep"},
		},
	})
	viewerPatchReq := httptest.NewRequest(http.MethodPatch, "/api/diagnosis/runtimes/"+runtimeID+"/executors/py-correlate", bytes.NewReader(patchPayload))
	viewerPatchReq.Header.Set("Authorization", viewerHeader)
	viewerPatchW := httptest.NewRecorder()
	srv.Handler().ServeHTTP(viewerPatchW, viewerPatchReq)
	if viewerPatchW.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for viewer PATCH, got %d", viewerPatchW.Code)
	}

	// 2. safe_only rejects changing command path (403) and rejects args on claude (400).
	cmdChangePayload, _ := json.Marshal(map[string]interface{}{
		"base_config_hash": "hash-v1",
		"patch":            map[string]interface{}{"command": "/bin/sh"},
	})
	cmdReq := httptest.NewRequest(http.MethodPatch, "/api/diagnosis/runtimes/"+runtimeID+"/executors/py-correlate", bytes.NewReader(cmdChangePayload))
	cmdReq.Header.Set("Authorization", adminHeader)
	cmdW := httptest.NewRecorder()
	srv.Handler().ServeHTTP(cmdW, cmdReq)
	if cmdW.Code != http.StatusForbidden {
		t.Fatalf("expected 403 when changing command under safe_only, got %d (%s)", cmdW.Code, cmdW.Body.String())
	}

	claudeArgsPayload, _ := json.Marshal(map[string]interface{}{
		"base_config_hash": "hash-claude-1",
		"patch":            map[string]interface{}{"args": []string{"--bad"}},
	})
	claudeReq := httptest.NewRequest(http.MethodPatch, "/api/diagnosis/runtimes/"+runtimeID+"/executors/claude-main", bytes.NewReader(claudeArgsPayload))
	claudeReq.Header.Set("Authorization", adminHeader)
	claudeW := httptest.NewRecorder()
	srv.Handler().ServeHTTP(claudeW, claudeReq)
	if claudeW.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when setting args on claude, got %d (%s)", claudeW.Code, claudeW.Body.String())
	}

	// 3. Stale base_config_hash triggers 409 Conflict.
	stalePayload, _ := json.Marshal(map[string]interface{}{
		"base_config_hash": "stale-hash",
		"patch":            map[string]interface{}{"name": "Updated"},
	})
	staleReq := httptest.NewRequest(http.MethodPatch, "/api/diagnosis/runtimes/"+runtimeID+"/executors/py-correlate", bytes.NewReader(stalePayload))
	staleReq.Header.Set("Authorization", adminHeader)
	staleW := httptest.NewRecorder()
	srv.Handler().ServeHTTP(staleW, staleReq)
	if staleW.Code != http.StatusConflict {
		t.Fatalf("expected 409 conflict on stale hash, got %d (%s)", staleW.Code, staleW.Body.String())
	}

	// 4. Valid PATCH with sensitive APIKey & env token queues request AND redacts secrets in admin responses.
	validPayload, _ := json.Marshal(map[string]interface{}{
		"base_config_hash": "hash-v1",
		"patch": map[string]interface{}{
			"name":               "Python Correlator v2",
			"args":               []string{"--fast", "--json"},
			"resume_args":        []string{"--resume", "{session_id}", "--compact"},
			"disable_live_trace": true,
			"api_key":            "sk-brand-new-secret-key",
			"env": map[string]interface{}{
				"set": map[string]string{
					"LOG_LEVEL":  "debug",
					"API_SECRET": "secret-token-xyz",
				},
			},
		},
	})
	patchReq := httptest.NewRequest(http.MethodPatch, "/api/diagnosis/runtimes/"+runtimeID+"/executors/py-correlate", bytes.NewReader(validPayload))
	patchReq.Header.Set("Authorization", adminHeader)
	patchW := httptest.NewRecorder()
	srv.Handler().ServeHTTP(patchW, patchReq)
	if patchW.Code != http.StatusOK {
		t.Fatalf("expected 200 on valid PATCH, got %d (%s)", patchW.Code, patchW.Body.String())
	}
	if strings.Contains(patchW.Body.String(), "sk-brand-new-secret-key") || strings.Contains(patchW.Body.String(), "secret-token-xyz") {
		t.Fatalf("secret leaked in PATCH response: %s", patchW.Body.String())
	}
	var patchResp struct {
		Status    string `json:"status"`
		RequestID string `json:"request_id"`
	}
	if err := json.Unmarshal(patchW.Body.Bytes(), &patchResp); err != nil || patchResp.RequestID == "" {
		t.Fatalf("unexpected PATCH response: %s (%v)", patchW.Body.String(), err)
	}

	// Verify GET /runtimes redacts secrets too.
	listReq := httptest.NewRequest(http.MethodGet, "/api/diagnosis/runtimes", nil)
	listReq.Header.Set("Authorization", adminHeader)
	listW := httptest.NewRecorder()
	srv.Handler().ServeHTTP(listW, listReq)
	if listW.Code != http.StatusOK {
		t.Fatalf("GET /runtimes failed: %d", listW.Code)
	}
	if strings.Contains(listW.Body.String(), "sk-brand-new-secret-key") || strings.Contains(listW.Body.String(), "secret-token-xyz") {
		t.Fatalf("secret leaked in GET /runtimes response: %s", listW.Body.String())
	}

	// 5. Client claim receives X-Has-Config-Update header, then client reports config-report.
	claimReq := httptest.NewRequest(http.MethodPost, "/api/diagnosis/client/claim", bytes.NewReader([]byte(`{}`)))
	claimReq.Header.Set("Authorization", "Bearer "+rawToken)
	claimW := httptest.NewRecorder()
	srv.Handler().ServeHTTP(claimW, claimReq)
	if claimW.Code != http.StatusOK || claimW.Header().Get("X-Has-Config-Update") != "true" {
		t.Fatalf("expected X-Has-Config-Update=true on claim, got code=%d header=%q", claimW.Code, claimW.Header().Get("X-Has-Config-Update"))
	}

	updatedAgents := append([]model.DiagnosisCapability(nil), initialAgents...)
	updatedAgents[0].Name = "Python Correlator v2"
	updatedAgents[0].Config = &model.ExecutorConfigSnapshot{
		Command:            "/opt/tools/correlate.py",
		Args:               []string{"--fast", "--json"},
		ResumeArgs:         []string{"--resume", "{session_id}", "--compact"},
		DisableLiveTrace:   true,
		ConfigHash:         "hash-v2",
		RemoteConfigPolicy: "safe_only",
	}
	reportPayload, _ := json.Marshal(model.RuntimeConfigUpdateResult{
		RequestID:  patchResp.RequestID,
		ExecutorID: "py-correlate",
		Status:     "applied",
		Message:    "热更新成功",
		AppliedAt:  time.Now().UTC(),
		Agents:     updatedAgents,
	})
	reportReq := httptest.NewRequest(http.MethodPost, "/api/diagnosis/client/config-report", bytes.NewReader(reportPayload))
	reportReq.Header.Set("Authorization", "Bearer "+rawToken)
	reportW := httptest.NewRecorder()
	srv.Handler().ServeHTTP(reportW, reportReq)
	if reportW.Code != http.StatusOK {
		t.Fatalf("config-report failed: code=%d body=%s", reportW.Code, reportW.Body.String())
	}

	// Latest runtime should have ConfigUpdateRequest cleared and updated snapshot visible.
	latestRt, err := st.GetDiagnosisRuntime(runtimeID)
	if err != nil {
		t.Fatal(err)
	}
	if latestRt.ConfigUpdateRequest != nil || latestRt.ConfigUpdateResult == nil || latestRt.ConfigUpdateResult.Status != "applied" {
		t.Fatalf("unexpected runtime config update state: req=%+v res=%+v", latestRt.ConfigUpdateRequest, latestRt.ConfigUpdateResult)
	}
	if latestRt.Agents[0].Config.ConfigHash != "hash-v2" {
		t.Fatalf("expected updated config hash hash-v2, got %q", latestRt.Agents[0].Config.ConfigHash)
	}
}
