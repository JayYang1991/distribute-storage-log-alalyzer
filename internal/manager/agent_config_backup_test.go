package manager

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestAgentV1AndMCPConfigBackupV2(t *testing.T) {
	srv, st, adminTok, userTok, _ := newAgentGatewayTestServer(t)

	// Seed the 4 newly included user-defined configuration categories.
	if err := st.SaveVersionRule(&model.SoftwareVersionRule{
		ID:       "vr-1",
		Name:     "Ceph Version",
		Software: "ceph",
		Enabled:  true,
	}); err != nil {
		t.Fatalf("SaveVersionRule failed: %v", err)
	}
	if err := st.SaveAutopilot(model.Autopilot{
		ID:            "ap-1",
		Name:          "Nightly Check",
		SquadID:       "sq-1",
		WebhookSecret: "ap-secret-9876",
		Enabled:       true,
	}); err != nil {
		t.Fatalf("SaveAutopilot failed: %v", err)
	}
	if err := st.SaveSquadTemplate(model.SquadPlanTemplate{
		Key:     "tpl-1",
		SquadID: "sq-1",
		Criteria: []model.SquadAcceptanceCriterion{
			{ID: "c1", Description: "Root cause verified", Verification: "log evidence"},
		},
	}); err != nil {
		t.Fatalf("SaveSquadTemplate failed: %v", err)
	}
	maxGroupUploads := 2
	maxGroupTasks := 0
	if err := st.SaveChatGatewayConfig(&model.ChatGatewayConfig{
		Enabled:                  true,
		Secret:                   "chat-secret-4321",
		PublicWebURL:             "https://logs.example.com",
		MaxActiveTasksPerUser:    3,
		MaxActiveUploadsPerGroup: &maxGroupUploads,
		MaxActiveTasksPerGroup:   &maxGroupTasks,
		RequireConfirmForSquad:   true,
		DraftTTLMinutes:          25,
	}); err != nil {
		t.Fatalf("SaveChatGatewayConfig failed: %v", err)
	}

	// 1. OpenAPI discovery declares the new endpoints.
	oaReq := httptest.NewRequest(http.MethodGet, "/api/agent/openapi.json", nil)
	oaRec := httptest.NewRecorder()
	srv.handleAgentOpenAPI(oaRec, oaReq)
	if !strings.Contains(oaRec.Body.String(), "/api/agent/v1/config/export") || !strings.Contains(oaRec.Body.String(), "/api/agent/v1/config/import") {
		t.Fatalf("OpenAPI spec missing config export/import endpoints")
	}

	// 2. Non-admin cannot export (without user:export) or import.
	if w := doAgentReq(srv, http.MethodPost, "/api/agent/v1/config/export", userTok, nil, map[string]interface{}{"mode": "masked"}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin export, got %d %s", w.Code, w.Body.String())
	}
	if w := doAgentReq(srv, http.MethodPost, "/api/agent/v1/config/import", userTok, nil, map[string]interface{}{"backup": map[string]interface{}{"version": 2}}); w.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin import, got %d %s", w.Code, w.Body.String())
	}

	// 3. Masked export via REST v1 returns v2 and masks secrets.
	wMasked := doAgentReq(srv, http.MethodPost, "/api/agent/v1/config/export", adminTok, nil, map[string]interface{}{"mode": "masked"})
	if wMasked.Code != http.StatusOK {
		t.Fatalf("expected 200 on masked export, got %d %s", wMasked.Code, wMasked.Body.String())
	}
	bodyMasked := wMasked.Body.String()
	if strings.Contains(bodyMasked, "chat-secret-4321") || strings.Contains(bodyMasked, "ap-secret-9876") {
		t.Fatalf("masked export leaked plaintext secrets: %s", bodyMasked)
	}
	if !strings.Contains(bodyMasked, `"version":2`) || !strings.Contains(bodyMasked, `"vr-1"`) || !strings.Contains(bodyMasked, `"ap-1"`) || !strings.Contains(bodyMasked, `"tpl-1"`) {
		t.Fatalf("masked export missing expected v2 items: %s", bodyMasked)
	}

	// 4. Encrypted export via REST v1 requires password >= 6.
	if w := doAgentReq(srv, http.MethodPost, "/api/agent/v1/config/export", adminTok, nil, map[string]interface{}{"mode": "encrypted", "password": "123"}); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for short password, got %d %s", w.Code, w.Body.String())
	}
	wEnc := doAgentReq(srv, http.MethodPost, "/api/agent/v1/config/export", adminTok, nil, map[string]interface{}{"mode": "encrypted", "password": "backup-pass-123"})
	if wEnc.Code != http.StatusOK {
		t.Fatalf("expected 200 on encrypted export, got %d %s", wEnc.Code, wEnc.Body.String())
	}
	var encResp struct {
		Mode     string                   `json:"mode"`
		Version  int                      `json:"version"`
		Envelope *EncryptedBackupEnvelope `json:"envelope"`
	}
	if err := json.Unmarshal(wEnc.Body.Bytes(), &encResp); err != nil || encResp.Envelope == nil || encResp.Version != 2 {
		t.Fatalf("invalid encrypted export response: err=%v body=%s", err, wEnc.Body.String())
	}

	// 5. Reject legacy v1 backup packages.
	wLegacy := doAgentReq(srv, http.MethodPost, "/api/agent/v1/config/import", adminTok, nil, map[string]interface{}{
		"backup": map[string]interface{}{
			"version":     1,
			"backup_type": "full_system_config",
		},
	})
	if wLegacy.Code != http.StatusBadRequest || !strings.Contains(wLegacy.Body.String(), "unsupported_backup_version") {
		t.Fatalf("expected 400 unsupported_backup_version for v1 backup, got %d %s", wLegacy.Code, wLegacy.Body.String())
	}

	// 6. Verify MCP export_system_config before clearing data for restore.
	mcpCall := func(name string, args map[string]interface{}) *httptest.ResponseRecorder {
		payload, _ := json.Marshal(map[string]interface{}{
			"jsonrpc": "2.0",
			"id":      1,
			"method":  "tools/call",
			"params": map[string]interface{}{
				"name":      name,
				"arguments": args,
			},
		})
		req := httptest.NewRequest(http.MethodPost, "/api/mcp", bytes.NewReader(payload))
		req.Header.Set("Authorization", "Bearer "+adminTok)
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		srv.handleMCP(w, req)
		return w
	}

	wMCPExport := mcpCall("export_system_config", map[string]interface{}{"mode": "masked"})
	if wMCPExport.Code != http.StatusOK || !strings.Contains(wMCPExport.Body.String(), "vr-1") {
		t.Fatalf("MCP export_system_config failed: %d %s", wMCPExport.Code, wMCPExport.Body.String())
	}

	// 7. Dry-run import validates and returns summary without mutating store.
	_ = st.DeleteVersionRule("vr-1")
	_ = st.DeleteAutopilot("ap-1")
	_ = st.DeleteSquadTemplate("tpl-1")
	_ = st.SaveChatGatewayConfig(&model.ChatGatewayConfig{Enabled: false})

	wDry := doAgentReq(srv, http.MethodPost, "/api/agent/v1/config/import", adminTok, map[string]string{
		"X-Backup-Password": "backup-pass-123",
	}, map[string]interface{}{
		"envelope": encResp.Envelope,
		"dry_run":  true,
	})
	if wDry.Code != http.StatusOK || !strings.Contains(wDry.Body.String(), `"dry_run":true`) {
		t.Fatalf("expected 200 dry_run preview, got %d %s", wDry.Code, wDry.Body.String())
	}
	if vrs, _ := st.ListVersionRules(); len(vrs) != 0 {
		t.Fatalf("dry_run must not mutate store")
	}

	// 8. Full encrypted restore via MCP import_system_config tool.
	wMCPImport := mcpCall("import_system_config", map[string]interface{}{
		"envelope": encResp.Envelope,
		"password": "backup-pass-123",
		"dry_run":  false,
	})
	if wMCPImport.Code != http.StatusOK || !strings.Contains(wMCPImport.Body.String(), `dry_run\":false`) {
		t.Fatalf("MCP import_system_config failed: %d %s", wMCPImport.Code, wMCPImport.Body.String())
	}

	// Verify all 4 newly backed up config types were restored faithfully including secrets.
	if vrs, _ := st.ListVersionRules(); len(vrs) != 1 || vrs[0].ID != "vr-1" {
		t.Fatalf("version_rules not restored: %+v", vrs)
	}
	if aps, _ := st.ListAutopilots(); len(aps) != 1 || aps[0].WebhookSecret != "ap-secret-9876" {
		t.Fatalf("autopilots not restored with secret: %+v", aps)
	}
	if tpls, _ := st.ListSquadTemplates(); len(tpls) != 1 || tpls[0].Key != "tpl-1" {
		t.Fatalf("squad_templates not restored: %+v", tpls)
	}
	if gw, _ := st.GetChatGatewayConfig(); gw == nil || !gw.Enabled || gw.Secret != "chat-secret-4321" || gw.MaxActiveTasksPerUser != 3 ||
		gw.EffectiveMaxActiveUploadsPerGroup() != 2 || gw.MaxActiveTasksPerGroup == nil || gw.EffectiveMaxActiveTasksPerGroup() != 0 {
		t.Fatalf("chat_gateway not restored faithfully: %+v", gw)
	}
}
