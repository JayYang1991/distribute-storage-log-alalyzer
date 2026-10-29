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

func TestConfigurationReadDefaultsAndExplicitWrites(t *testing.T) {
	s, cfg := squadServer(t)
	currentConfig, err := s.store.GetDiagnosisConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg = currentConfig
	u := &model.User{ID: "reader", Username: "reader", Role: model.RoleUser, Status: "active", Permissions: []string{model.PermArchiveView}}
	s.sessions.Store("reader-token", u.Username)
	request := func(handler http.HandlerFunc, method, path, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set("Authorization", "Bearer reader-token")
		w := httptest.NewRecorder()
		handler(w, r)
		return w
	}
	config, _ := json.Marshal(cfg)
	for _, tc := range []struct {
		name, path, permission, body string
		handler                      http.HandlerFunc
		method                       string
	}{
		{"categories", "/api/categories", model.PermCategoryManage, `{"name":"TestCategory","remark":"read-only default"}`, s.handleCategories, "POST"},
		{"preprocess", "/api/preprocess/rules", model.PermPreprocessManage, `{"name":"mask","pattern":"secret","replacement":"***"}`, s.handlePreprocessRules, "POST"},
		{"chart", "/api/chart-scripts", model.PermChartScriptManage, `{"name":"PermissionChart","file_pattern":".*test.*","interpreter":"python3","script_content":"print('{}')","enabled":true}`, s.handleChartScripts, "POST"},
		{"extract", "/api/extract-scripts", model.PermExtractScriptManage, `{"name":"PermissionExtract","archive_pattern":".*test.*","interpreter":"bash","script_content":"echo test","enabled":false}`, s.handleExtractScripts, "POST"},
		{"diff", "/api/diff/config-profiles", model.PermDiffManage, `{"name":"TestProfile"}`, s.handleConfigDiffProfiles, "POST"},
		{"knowledge", "/api/ai/knowledge", model.PermAIManage, `{"glossary":[]}`, s.handleAIKnowledge, "POST"},
		{"retention", "/api/settings/retention", model.PermRetentionManage, `{"retention_days":30}`, s.handleRetentionSettings, "POST"},
		{"diagnosis", "/api/diagnosis/config", model.PermDiagnosisManage, string(config), s.handleDiagnosis, "PUT"},
		{"runtime", "/api/diagnosis/runtimes/squad-runtime", model.PermRuntimeManage, `{"approved":true}`, s.handleDiagnosis, "PUT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			u.Permissions = []string{model.PermArchiveView}
			if err := s.store.SaveUser(u); err != nil {
				t.Fatal(err)
			}
			readPath := tc.path
			if tc.name == "runtime" {
				readPath = "/api/diagnosis/runtimes"
			}
			if w := request(tc.handler, "GET", readPath, ""); w.Code != 200 {
				t.Fatalf("default read: %d %s", w.Code, w.Body)
			}
			if w := request(tc.handler, tc.method, tc.path, tc.body); w.Code != 403 {
				t.Fatalf("ungranted write: %d %s", w.Code, w.Body)
			}
			u.Permissions = append(u.Permissions, tc.permission)
			if err := s.store.SaveUser(u); err != nil {
				t.Fatal(err)
			}
			if w := request(tc.handler, tc.method, tc.path, tc.body); w.Code < 200 || w.Code >= 300 {
				t.Fatalf("granted write: %d %s", w.Code, w.Body)
			}
		})
	}
	if err := s.store.SaveTool(&model.ToolProgram{ID: "permission-tool", Name: "Permission tool", FileName: "permission-fixture"}); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		path, permission, method, body string
		handler                        http.HandlerFunc
		want                           int
	}{
		{"/api/tools/permission-tool", model.PermToolManage, "PUT", `{"description":"updated","enabled":false}`, s.handleToolItem, 200},
		{"/api/alarms/clear-resolved", model.PermAlarmManage, "POST", `{}`, s.handleClearResolvedAlarms, 200},
		{"/api/audit/clear", model.PermAuditClear, "POST", `{"days":90}`, s.handleAuditClear, 200},
	} {
		u.Permissions = []string{model.PermArchiveView}
		if err := s.store.SaveUser(u); err != nil {
			t.Fatal(err)
		}
		if w := request(tc.handler, tc.method, tc.path, tc.body); w.Code != 403 {
			t.Fatalf("ungranted %s: %d %s", tc.path, w.Code, w.Body)
		}
		u.Permissions = append(u.Permissions, tc.permission)
		if err := s.store.SaveUser(u); err != nil {
			t.Fatal(err)
		}
		if w := request(tc.handler, tc.method, tc.path, tc.body); w.Code != tc.want {
			t.Fatalf("granted %s: %d %s", tc.path, w.Code, w.Body)
		}
	}
	// No configuration grant confers the excluded administrative capabilities.
	u.Permissions = []string{model.PermDiagnosisManage, model.PermRuntimeManage, model.PermAIManage}
	if err := s.store.SaveUser(u); err != nil {
		t.Fatal(err)
	}
	if w := request(s.handleAIKnowledge, "POST", "/api/ai/knowledge", `{"noise_rules":[]}`); w.Code != 403 {
		t.Fatalf("AI grant bypassed noise permissions: %d %s", w.Code, w.Body)
	}
	if w := request(s.handleDiagnosis, "POST", "/api/diagnosis/runtimes/upgrade", `{}`); w.Code != 403 {
		t.Fatalf("configuration grant enabled upgrades: %d", w.Code)
	}
	if w := request(s.handleUsers, "GET", "/api/users", ""); w.Code != 403 {
		t.Fatalf("configuration grant enabled user management: %d", w.Code)
	}
	if w := request(s.handleNodeMaintenance, "POST", "/api/nodes/maintenance", `{}`); w.Code != 403 {
		t.Fatalf("configuration grant enabled node management: %d", w.Code)
	}
	if err := s.aiSvc.UpdateConfig(model.AIConfig{Enabled: true, Provider: "openai", BaseURL: "https://example.invalid/v1", Model: "test", APIKey: "secret-system-key"}); err != nil {
		t.Fatal(err)
	}
	u.Permissions = []string{model.PermArchiveView}
	if err := s.store.SaveUser(u); err != nil {
		t.Fatal(err)
	}
	w := request(s.handleAIConfig, "GET", "/api/ai/config?scope=system", "")
	if w.Code != 200 || bytes.Contains(w.Body.Bytes(), []byte("secret-system-key")) {
		t.Fatalf("read-only AI config leaked credentials: %d %s", w.Code, w.Body)
	}
	var aiConfig map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &aiConfig); err != nil || aiConfig["api_key"] != "" {
		t.Fatalf("read-only AI credential must be empty: %s", w.Body)
	}
	if w := request(s.handleAIConfig, "POST", "/api/ai/config?scope=system", `{"provider":"openai"}`); w.Code != 403 {
		t.Fatalf("ungranted AI config write: %d %s", w.Code, w.Body)
	}
}
