package manager

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"golang.org/x/text/encoding/simplifiedchinese"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/fsutil"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestParseSimpleYAMLFlatten(t *testing.T) {
	yamlContent := `
# Cluster configuration
cluster:
  name: ceph-prod
  network:
    public_cidr: "192.168.1.0/24" # cidr
    port: 6789
storage:
  osd_count: 12
`
	flattened := parseSimpleYAMLFlatten(yamlContent)

	if flattened["cluster.name"] != "ceph-prod" {
		t.Errorf("expected cluster.name = ceph-prod, got %s", flattened["cluster.name"])
	}
	if flattened["cluster.network.public_cidr"] != "192.168.1.0/24" {
		t.Errorf("expected cluster.network.public_cidr = 192.168.1.0/24, got %s", flattened["cluster.network.public_cidr"])
	}
	if flattened["cluster.network.port"] != "6789" {
		t.Errorf("expected cluster.network.port = 6789, got %s", flattened["cluster.network.port"])
	}
	if flattened["storage.osd_count"] != "12" {
		t.Errorf("expected storage.osd_count = 12, got %s", flattened["storage.osd_count"])
	}
}

func TestGetOutboundIP(t *testing.T) {
	ip := GetOutboundIP()
	if ip == "" {
		t.Error("expected non-empty IP from GetOutboundIP")
	}
}

func TestManager_MiddlewareAndHandlers(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_extra_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	// 1. corsMiddleware
	handlerCalled := false
	dummyHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handlerCalled = true
		w.WriteHeader(http.StatusOK)
	})
	corsHandler := server.corsMiddleware(dummyHandler)

	// Preflight OPTIONS
	reqOpt := httptest.NewRequest(http.MethodOptions, "/api/test", nil)
	recOpt := httptest.NewRecorder()
	corsHandler.ServeHTTP(recOpt, reqOpt)
	if recOpt.Code != http.StatusOK || recOpt.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("expected CORS headers on OPTIONS: %v", recOpt.Header())
	}

	// Normal GET passes to next
	reqGet := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	recGet := httptest.NewRecorder()
	corsHandler.ServeHTTP(recGet, reqGet)
	if !handlerCalled || recGet.Header().Get("Access-Control-Allow-Origin") != "*" {
		t.Errorf("expected handler called with CORS headers")
	}

	// 2. Login to get token for auth handlers
	loginBody, _ := json.Marshal(map[string]string{
		"username": "admin",
		"password": "admin123",
	})
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody))
	loginRec := httptest.NewRecorder()
	server.handleLogin(loginRec, loginReq)

	var loginResp map[string]interface{}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token, _ := loginResp["token"].(string)
	if token == "" {
		t.Fatalf("failed to login and obtain token")
	}

	// 3. handleAuthMe
	meReq := httptest.NewRequest(http.MethodGet, "/api/auth/me", nil)
	meReq.Header.Set("Authorization", "Bearer "+token)
	meRec := httptest.NewRecorder()
	server.handleAuthMe(meRec, meReq)
	if meRec.Code != http.StatusOK {
		t.Errorf("expected 200 from handleAuthMe, got %d", meRec.Code)
	}
	var meUser model.User
	if err := json.Unmarshal(meRec.Body.Bytes(), &meUser); err != nil || meUser.Username != "admin" {
		t.Errorf("unexpected user from handleAuthMe: %+v", meUser)
	}

	// 4. handleArchivePin
	arc := &model.LogArchive{
		ID:       "arc_pin_test",
		Username: "admin",
		Filename: "test.tar.gz",
	}
	_ = st.SaveArchive(arc)

	pinBody, _ := json.Marshal(map[string]interface{}{
		"archive_id": "arc_pin_test",
		"pinned":     true,
	})
	pinReq := httptest.NewRequest(http.MethodPost, "/api/archives/pin", bytes.NewReader(pinBody))
	pinReq.Header.Set("Authorization", "Bearer "+token)
	pinRec := httptest.NewRecorder()
	server.handleArchivePin(pinRec, pinReq)
	if pinRec.Code != http.StatusOK {
		t.Errorf("expected 200 from handleArchivePin, got %d: %s", pinRec.Code, pinRec.Body.String())
	}

	// 5. handleAlarmSummary
	alarmReq := httptest.NewRequest(http.MethodGet, "/api/alarms/summary", nil)
	alarmReq.Header.Set("Authorization", "Bearer "+token)
	alarmRec := httptest.NewRecorder()
	server.handleAlarmSummary(alarmRec, alarmReq)
	if alarmRec.Code != http.StatusOK {
		t.Errorf("expected 200 from handleAlarmSummary, got %d", alarmRec.Code)
	}

	// 6. handleRetentionSettings
	retReq := httptest.NewRequest(http.MethodGet, "/api/settings/retention", nil)
	retReq.Header.Set("Authorization", "Bearer "+token)
	retRec := httptest.NewRecorder()
	server.handleRetentionSettings(retRec, retReq)
	if retRec.Code != http.StatusOK {
		t.Errorf("expected 200 from handleRetentionSettings GET, got %d", retRec.Code)
	}

	// Update retention settings
	newRetBody, _ := json.Marshal(map[string]interface{}{
		"retention_days":         120,
		"high_watermark_percent": 80,
		"auto_clean_enabled":     true,
	})
	postRetReq := httptest.NewRequest(http.MethodPost, "/api/settings/retention", bytes.NewReader(newRetBody))
	postRetReq.Header.Set("Authorization", "Bearer "+token)
	postRetRec := httptest.NewRecorder()
	server.handleRetentionSettings(postRetRec, postRetReq)
	if postRetRec.Code != http.StatusOK {
		t.Errorf("expected 200 from handleRetentionSettings POST, got %d: %s", postRetRec.Code, postRetRec.Body.String())
	}
}

func TestManager_HAEndpoints(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_ha_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.ClusterToken = "test-cluster-token"
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	// Admin login
	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "admin123"})
	loginRec := httptest.NewRecorder()
	server.handleLogin(loginRec, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody)))
	var loginResp map[string]interface{}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token := loginResp["token"].(string)

	// 1. handleHAStatus
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/ha/status", nil)
	server.handleHAStatus(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("handleHAStatus GET without auth should be 401, got: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/ha/status", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleHAStatus(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleHAStatus GET failed: %d", rec.Code)
	}

	recPost := httptest.NewRecorder()
	reqPost := httptest.NewRequest(http.MethodPost, "/api/ha/status", nil)
	server.handleHAStatus(recPost, reqPost)
	if recPost.Code != http.StatusMethodNotAllowed {
		t.Errorf("handleHAStatus POST should be 405, got %d", recPost.Code)
	}

	// 2. handleHAConfig GET & POST
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/ha/config", nil)
	server.handleHAConfig(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("handleHAConfig GET without auth should be 401, got: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/ha/config", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleHAConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleHAConfig GET failed: %d", rec.Code)
	}

	haCfgBody, _ := json.Marshal(config.HAConfig{
		HAMode: "standalone",
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/ha/config", bytes.NewReader(haCfgBody))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleHAConfig(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleHAConfig POST failed: %d: %s", rec.Code, rec.Body.String())
	}

	// 3. handleHAHeartbeat
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/ha/heartbeat", nil)
	req.Header.Set("X-Cluster-Token", "invalid")
	server.handleHAHeartbeat(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("handleHAHeartbeat expected 401, got %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/ha/heartbeat", nil)
	req.Header.Set("X-Cluster-Token", "test-cluster-token")
	server.handleHAHeartbeat(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleHAHeartbeat expected 200, got %d", rec.Code)
	}

	// 4. handleHAPromote & handleHADemote
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/ha/promote", nil)
	req.Header.Set("X-Cluster-Token", "test-cluster-token")
	server.handleHAPromote(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleHAPromote expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/ha/demote", nil)
	req.Header.Set("X-Cluster-Token", "test-cluster-token")
	server.handleHADemote(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleHADemote expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 5. handleHASnapshot
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/ha/snapshot", nil)
	req.Header.Set("X-Cluster-Token", "test-cluster-token")
	server.handleHASnapshot(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleHASnapshot expected 200, got %d", rec.Code)
	}
	etag := rec.Header().Get("ETag")

	// Conditional If-None-Match
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/api/ha/snapshot", nil)
	req304.Header.Set("X-Cluster-Token", "test-cluster-token")
	req304.Header.Set("If-None-Match", etag)
	server.handleHASnapshot(rec304, req304)
	if rec304.Code != http.StatusNotModified {
		t.Errorf("handleHASnapshot expected 304, got %d", rec304.Code)
	}

	// 6. haStateGuardMiddleware test
	dummyHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	guard := server.haStateGuardMiddleware(dummyHandler)
	// GET allowed
	gRec := httptest.NewRecorder()
	guard.ServeHTTP(gRec, httptest.NewRequest(http.MethodGet, "/api/rules", nil))
	if gRec.Code != http.StatusOK {
		t.Errorf("ha guard expected 200 for GET, got %d", gRec.Code)
	}

	// 7. detectDefaultInterface
	iface := detectDefaultInterface()
	if iface == "" {
		t.Error("detectDefaultInterface returned empty")
	}
}

func TestManager_AlarmsEndpoints(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_alarm_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "admin123"})
	loginRec := httptest.NewRecorder()
	server.handleLogin(loginRec, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody)))
	var loginResp map[string]interface{}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token := loginResp["token"].(string)

	// Create test alarm
	alarm := &model.Alarm{
		NodeID:    "node-1",
		NodeName:  "worker-1",
		NodeIP:    "127.0.0.1",
		Component: "worker",
		AlarmType: model.AlarmTypeDiskFull,
		Severity:  model.SeverityCritical,
		Title:     "Disk Full",
		Message:   "Storage disk is 99% full",
		Status:    model.AlarmStatusActive,
	}
	created, err := st.CreateOrAggregateAlarm(alarm)
	if err != nil {
		t.Fatalf("failed to create alarm: %v", err)
	}

	// 1. handleAlarms
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/alarms", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleAlarms(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleAlarms failed: %d", rec.Code)
	}

	// 2. handleAlarmItem ack
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/alarms/"+created.ID+"/ack", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleAlarmItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleAlarmItem ack failed: %d: %s", rec.Code, rec.Body.String())
	}

	// 3. handleAlarmItem resolve
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/alarms/"+created.ID+"/resolve", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleAlarmItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleAlarmItem resolve failed: %d: %s", rec.Code, rec.Body.String())
	}

	// 4. handleClearResolvedAlarms
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/alarms/clear-resolved", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleClearResolvedAlarms(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleClearResolvedAlarms failed: %d", rec.Code)
	}

	// 5. handleAlarmItem delete
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/alarms/"+created.ID, nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleAlarmItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleAlarmItem delete failed: %d", rec.Code)
	}
}

func TestManager_PreprocessAndConfigProfiles(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_prep_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "admin123"})
	loginRec := httptest.NewRecorder()
	server.handleLogin(loginRec, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody)))
	var loginResp map[string]interface{}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token := loginResp["token"].(string)

	// 1. Preprocess rule item PUT & DELETE
	pRule := &model.PreprocessRule{
		ID:          "prep_rule_1",
		Name:        "Mask IP",
		Type:        "regex",
		Pattern:     `\b\d{1,3}\.\d{1,3}\.\d{1,3}\.\d{1,3}\b`,
		Replacement: "<IP>",
		Enabled:     true,
	}
	_ = st.SavePreprocessRule(pRule)

	updateBody, _ := json.Marshal(model.PreprocessRule{
		Name:        "Mask IPv4",
		Pattern:     `\d+\.\d+\.\d+\.\d+`,
		Replacement: "<HOST_IP>",
		Enabled:     true,
	})
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/api/preprocess/rules/prep_rule_1", bytes.NewReader(updateBody))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handlePreprocessRuleItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handlePreprocessRuleItem PUT failed: %d: %s", rec.Code, rec.Body.String())
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/preprocess/rules/prep_rule_1", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handlePreprocessRuleItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handlePreprocessRuleItem DELETE failed: %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Config Diff Profiles (GET, POST, Item GET, PUT, DELETE)
	profBody, _ := json.Marshal(model.ConfigDiffProfile{
		ID:      "prof_ceph_conf",
		Name:    "Ceph Conf Profile",
		Enabled: true,
		Targets: []model.ConfigTargetRule{
			{TargetName: "ceph.conf", FilePathPattern: "ceph.conf", Primitive: "generic_kv"},
		},
		NoiseKeys: []string{"mon_host"},
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/diff/config-profiles", bytes.NewReader(profBody))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleConfigDiffProfiles(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleConfigDiffProfiles POST failed: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/diff/config-profiles", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleConfigDiffProfiles(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleConfigDiffProfiles GET failed: %d", rec.Code)
	}

	// Profile item GET, PUT, DELETE
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/diff/config-profiles/prof_ceph_conf", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleConfigDiffProfileItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleConfigDiffProfileItem GET failed: %d", rec.Code)
	}

	upProfBody, _ := json.Marshal(model.ConfigDiffProfile{
		Name:    "Ceph Conf Profile Updated",
		Enabled: true,
		Targets: []model.ConfigTargetRule{
			{TargetName: "ceph.conf", FilePathPattern: "ceph.conf", Primitive: "generic_kv"},
			{TargetName: "ceph_osd.conf", FilePathPattern: "ceph_osd.conf", Primitive: "generic_kv"},
		},
		NoiseKeys: []string{"mon_host", "fsid"},
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/diff/config-profiles/prof_ceph_conf", bytes.NewReader(upProfBody))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleConfigDiffProfileItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleConfigDiffProfileItem PUT failed: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/diff/config-profiles/prof_ceph_conf", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleConfigDiffProfileItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleConfigDiffProfileItem DELETE failed: %d", rec.Code)
	}

	// 3. handleConfigDiffProfileTest
	testReqBody, _ := json.Marshal(map[string]interface{}{
		"sample_content": "osd_pool_default_size = 3\nmon_host = 192.168.1.1\nfsid = abc-123\n",
		"primitive":      "generic_kv",
		"noise_keys":     []string{"fsid"},
		"options":        map[string]string{"delimiter": "="},
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/diff/config-profiles/test", bytes.NewReader(testReqBody))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleConfigDiffProfileTest(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleConfigDiffProfileTest failed: %d: %s", rec.Code, rec.Body.String())
	}
}

func TestManager_SystemMaintenanceAndNodes(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_sys_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "admin123"})
	loginRec := httptest.NewRecorder()
	server.handleLogin(loginRec, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody)))
	var loginResp map[string]interface{}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token := loginResp["token"].(string)

	// 1. handleDownloadBinary & handleAgentInstallScript
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/cluster/binary", nil)
	server.handleDownloadBinary(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("handleDownloadBinary without auth should be 401, got: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/cluster/binary", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleDownloadBinary(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleDownloadBinary failed: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/agent/install.sh", nil)
	server.handleAgentInstallScript(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("handleAgentInstallScript without auth should be 401, got: %d", rec.Code)
	}

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/agent/install.sh", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleAgentInstallScript(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "INSTALL_DIR") {
		t.Errorf("handleAgentInstallScript failed: %d", rec.Code)
	}

	// 2. handleSystemBackup
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/system/backup", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleSystemBackup(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleSystemBackup failed: %d", rec.Code)
	}

	// 3. handleNodeMaintenance
	node := &model.Node{
		ID:     "node_worker_1",
		Name:   "Worker 1",
		IP:     "127.0.0.1",
		Port:   8081,
		Role:   "worker",
		Status: "online",
	}
	_ = st.SaveNode(node)

	mBody, _ := json.Marshal(map[string]interface{}{
		"node_id":     "node_worker_1",
		"maintenance": true,
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/nodes/maintenance", bytes.NewReader(mBody))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleNodeMaintenance(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleNodeMaintenance enable failed: %d: %s", rec.Code, rec.Body.String())
	}

	// Disable maintenance
	mBodyOff, _ := json.Marshal(map[string]interface{}{
		"node_id":     "node_worker_1",
		"maintenance": false,
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/nodes/maintenance", bytes.NewReader(mBodyOff))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleNodeMaintenance(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleNodeMaintenance disable failed: %d", rec.Code)
	}

	// 4. handleLogout
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/auth/logout", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleLogout(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleLogout failed: %d", rec.Code)
	}
}

func TestManager_ArchiveOperationsAndTemplates(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_arc_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "admin123"})
	loginRec := httptest.NewRecorder()
	server.handleLogin(loginRec, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody)))
	var loginResp map[string]interface{}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token := loginResp["token"].(string)

	// 1. handleResetDefaultRules
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/rules/reset_defaults", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleResetDefaultRules(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleResetDefaultRules failed: %d: %s", rec.Code, rec.Body.String())
	}

	// 2. Prepare extractDir with dummy logs for analysis templates & archive item handlers
	extractDir := filepath.Join(tempDir, "extract_arc1")
	subDir := filepath.Join(extractDir, "sub_node1")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(subDir, "osd.log")
	logContent := "2026-10-01 10:00:00.000000 7f8899 osd.1 [INF] heartbeat ping from osd.2\n" +
		"2026-10-01 10:00:01.000000 7f8899 osd.1 [WRN] heartbeat timeout from osd.2\n" +
		"2026-10-01 10:00:02.000000 7f8899 osd.1 [ERR] disk failure on /dev/sdb\n"
	if err := os.WriteFile(logFile, []byte(logContent), 0644); err != nil {
		t.Fatal(err)
	}

	// Archive file
	userArchiveDir := st.GetUserArchiveDir("admin")
	_ = os.MkdirAll(userArchiveDir, 0755)
	rawArchive := filepath.Join(userArchiveDir, "test_arc.tar.gz")
	_ = os.WriteFile(rawArchive, []byte("dummy-compressed-bytes"), 0644)

	arc := &model.LogArchive{
		ID:          "arc_full_test",
		Username:    "admin",
		Filename:    "test_arc.tar.gz",
		ExtractPath: extractDir,
		Status:      "ready",
		Tags:        []string{"tag-prod-1"},
		Remark:      "production log archive",
	}
	_ = st.SaveArchive(arc)

	// handleAnalysisTemplates
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/analysis/templates?archive_id=arc_full_test", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleAnalysisTemplates(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleAnalysisTemplates failed: %d: %s", rec.Code, rec.Body.String())
	}

	// handleArchiveItem - files
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_full_test/files", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleArchiveItem /files failed: %d", rec.Code)
	}

	// handleArchiveItem - tree-nodes
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_full_test/tree-nodes", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleArchiveItem /tree-nodes failed: %d", rec.Code)
	}

	// handleArchiveItem - sub-archives
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_full_test/sub-archives?all=true", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleArchiveItem /sub-archives failed: %d", rec.Code)
	}

	// handleArchiveItem - file-content
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_full_test/file-content?path=sub_node1/osd.log&start_line=1&limit=10", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleArchiveItem /file-content failed: %d", rec.Code)
	}

	// handleArchiveItem - download-file
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_full_test/download-file?path=sub_node1/osd.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleArchiveItem /download-file failed: %d", rec.Code)
	}

	// handleArchiveItem - download
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_full_test/download", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleArchiveItem /download failed: %d", rec.Code)
	}

	// handleArchiveItem - chart-match
	csRule := &model.ChartScriptRule{
		ID:          "cs_1",
		Name:        "OSD log pattern",
		FilePattern: "osd.log",
		Enabled:     true,
	}
	_ = st.SaveChartScript(csRule)

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_full_test/chart-match?file=sub_node1/osd.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleArchiveItem /chart-match failed: %d", rec.Code)
	}

	// handleArchiveItem - PUT (update tags/remark)
	putBody, _ := json.Marshal(map[string]interface{}{
		"tags":   []string{"tag-prod-updated"},
		"remark": "updated remark",
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/archives/arc_full_test", bytes.NewReader(putBody))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleArchiveItem PUT failed: %d: %s", rec.Code, rec.Body.String())
	}

	// handleArchiveItem - DELETE
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/archives/arc_full_test", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleArchiveItem DELETE failed: %d", rec.Code)
	}
}

func TestManager_DeployerAndConfigHelpers(t *testing.T) {
	// 1. parseHumanSize
	if parseHumanSize("100G") != 100*1024*1024*1024 {
		t.Errorf("unexpected size for 100G: %d", parseHumanSize("100G"))
	}
	if parseHumanSize("2T") != 2*1024*1024*1024*1024 {
		t.Errorf("unexpected size for 2T: %d", parseHumanSize("2T"))
	}
	if parseHumanSize("500M") != 500*1024*1024 {
		t.Errorf("unexpected size for 500M: %d", parseHumanSize("500M"))
	}
	if parseHumanSize("1024K") != 1024*1024 {
		t.Errorf("unexpected size for 1024K: %d", parseHumanSize("1024K"))
	}
	if parseHumanSize("1P") != 1024*1024*1024*1024*1024 {
		t.Errorf("unexpected size for 1P: %d", parseHumanSize("1P"))
	}
	if parseHumanSize("") != 0 || parseHumanSize("xyz") != 0 {
		t.Error("expected 0 for invalid sizes")
	}

	// 2. isSystemMount & isSystemDeviceName
	if !isSystemMount("/") || !isSystemMount("/boot") || !isSystemMount("/home") || isSystemMount("/data") {
		t.Error("unexpected isSystemMount result")
	}
	sysMap := map[string]bool{"vda": true}
	if !isSystemDeviceName("/dev/vda1", sysMap) || isSystemDeviceName("/dev/sdb", sysMap) {
		t.Error("unexpected isSystemDeviceName result")
	}

	// 3. checkBlockDeviceSafety
	dev := rawBlockDevice{
		Name:       "sda",
		MountPoint: "/",
		FSType:     "ext4",
		Children: []rawBlockDevice{
			{Name: "sda1", MountPoint: "/boot", FSType: "ext4"},
		},
	}
	hasFS, isSys, parts := checkBlockDeviceSafety(dev, sysMap)
	if !hasFS || !isSys || len(parts) == 0 {
		t.Errorf("unexpected checkBlockDeviceSafety result: %v, %v, %v", hasFS, isSys, parts)
	}

	// 4. rawBlockDevice UnmarshalJSON
	rawJSON := `{"name":"nvme0n1","size":"500G","type":"disk"}`
	var rDev rawBlockDevice
	if err := json.Unmarshal([]byte(rawJSON), &rDev); err != nil || rDev.Size != 500*1024*1024*1024 {
		t.Errorf("failed to unmarshal rawBlockDevice: %v, size: %d", err, rDev.Size)
	}

	// 5. SSHDeployOptions GetDiskList
	opts := SSHDeployOptions{
		DiskDevice:  "sdb, sdc",
		DiskDevices: []string{"sdc", "sdd"},
	}
	disks := opts.GetDiskList()
	if len(disks) != 3 { // sdc deduped
		t.Errorf("expected 3 distinct disks, got %v", disks)
	}

	// 6. parseByPrimitive & matchGlobOrRegex
	primJSON := `{"server": {"port": 8080}}`
	kv1 := parseByPrimitive(primJSON, "json", nil)
	if kv1["server.port"] != "8080" {
		t.Errorf("parseByPrimitive json failed: %v", kv1)
	}

	primINI := "key1 = val1\n# comment\nkey2 = val2"
	kv2 := parseByPrimitive(primINI, "ini", map[string]string{"delimiter": "="})
	if kv2["key1"] != "val1" {
		t.Errorf("parseByPrimitive ini failed: %v", kv2)
	}

	if !matchGlobOrRegex("/var/log/ceph.log", "*.log") {
		t.Error("matchGlobOrRegex failed for *.log")
	}
	if !matchGlobOrRegex("ceph.conf", "ceph.*") {
		t.Error("matchGlobOrRegex failed for ceph.*")
	}
	if !matchGlobOrRegex("/path/to/my.ini", "**/*.ini") {
		t.Error("matchGlobOrRegex failed for **/*.ini")
	}

	// 7. copyFile
	srcFile := filepath.Join(os.TempDir(), fmt.Sprintf("test_copy_src_%d.txt", time.Now().UnixNano()))
	dstFile := filepath.Join(os.TempDir(), fmt.Sprintf("test_copy_dst_%d.txt", time.Now().UnixNano()))
	defer os.Remove(srcFile)
	defer os.Remove(dstFile)
	_ = os.WriteFile(srcFile, []byte("copy-payload"), 0644)
	if err := fsutil.CopyFile(srcFile, dstFile, 0755); err != nil {
		t.Errorf("copyFile failed: %v", err)
	}
	content, _ := os.ReadFile(dstFile)
	if string(content) != "copy-payload" {
		t.Errorf("unexpected copied content: %s", string(content))
	}
}

func TestManager_SchedulerAndRetention(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_sched_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	// 1. Scheduler pick worker
	w1 := &model.Node{
		ID:            "w1",
		Name:          "Worker 1",
		Role:          "worker",
		Status:        "online",
		LastHeartbeat: time.Now(),
		Resource: model.SystemResource{
			DiskUsedMB: 500,
			DiskFreeMB: 20000,
		},
	}
	w2 := &model.Node{
		ID:            "w2",
		Name:          "Worker 2",
		Role:          "worker",
		Status:        "online",
		LastHeartbeat: time.Now(),
		Resource: model.SystemResource{
			DiskUsedMB: 100, // lower usage
			DiskFreeMB: 25000,
		},
	}
	_ = st.SaveNode(w1)
	_ = st.SaveNode(w2)

	picked := server.scheduler.PickLowestUsageWorker(100 * 1024 * 1024)
	if picked == nil || picked.ID != "w2" {
		t.Errorf("expected w2 picked, got %v", picked)
	}

	// 2. StartRetentionLoop with cancelled context
	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately
	server.StartRetentionLoop(ctx)

	// 3. startNodeHealthAndAlarmMonitor with cancelled context
	server.startNodeHealthAndAlarmMonitor(ctx)

	// 4. startSessionCleanup with cancelled context
	server.startSessionCleanup(ctx)

	// 5. IsArchiveExemptFromAutoClean
	arc1 := &model.LogArchive{Pinned: true}
	if !IsArchiveExemptFromAutoClean(arc1, nil) {
		t.Error("expected pinned archive to be exempt")
	}

	arc2 := &model.LogArchive{Tags: []string{"keep-forever"}}
	retCfg := &model.RetentionConfig{ExemptTags: []string{"keep-forever"}}
	if !IsArchiveExemptFromAutoClean(arc2, retCfg) {
		t.Error("expected exempt tag archive to be exempt")
	}

	arc3 := &model.LogArchive{Tags: []string{"temp"}}
	if IsArchiveExemptFromAutoClean(arc3, retCfg) {
		t.Error("expected temp tag archive not to be exempt")
	}
}

func TestManager_Start(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_start_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.ListenHost = "127.0.0.1"
	cfg.Port = 0
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- server.Start(ctx)
	}()

	// Wait for server to bind ephemeral TCP port and start listening
	var resp *http.Response
	for i := 0; i < 50; i++ {
		select {
		case startErr := <-errCh:
			t.Fatalf("Start returned unexpected error: %v", startErr)
		default:
		}
		if addr := server.ListenAddr(); addr != "" {
			resp, err = http.Get(fmt.Sprintf("http://%s/healthz", addr))
			if err == nil {
				resp.Body.Close()
				break
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	if server.ListenAddr() == "" {
		cancel()
		t.Fatal("server did not bind a TCP listener address in time")
	}

	cancel()

	select {
	case err := <-errCh:
		if err != nil {
			t.Errorf("Start returned unexpected error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Error("Start failed to shutdown within timeout")
	}
}

func TestManager_MoreAPIs(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_more_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "admin123"})
	loginRec := httptest.NewRecorder()
	server.handleLogin(loginRec, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody)))
	var loginResp map[string]interface{}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token := loginResp["token"].(string)

	// 1. handleCategoryItem (GET, PUT, DELETE)
	cat := &model.ComponentCategory{
		ID:        "cat_custom",
		Name:      "CustomStorage",
		IsBuiltin: false,
	}
	_ = st.SaveCategory(cat)

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/categories/cat_custom", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleCategoryItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleCategoryItem GET failed: %d", rec.Code)
	}

	upCatBody, _ := json.Marshal(model.ComponentCategory{
		Name: "CustomStorageUpdated",
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPut, "/api/categories/cat_custom", bytes.NewReader(upCatBody))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleCategoryItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleCategoryItem PUT failed: %d: %s", rec.Code, rec.Body.String())
	}

	// 2. handleChartScripts POST JSON
	csBody, _ := json.Marshal(model.ChartScriptRule{
		Name:          "IOPS Chart Script",
		FilePattern:   `.*iostat.*`,
		ScriptContent: "print('[]')",
		Interpreter:   "/bin/sh",
		Enabled:       true,
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/chart-scripts", bytes.NewReader(csBody))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleChartScripts(rec, req)
	if rec.Code != http.StatusOK && rec.Code != http.StatusCreated {
		t.Errorf("handleChartScripts POST failed: %d: %s", rec.Code, rec.Body.String())
	}

	// 3. handleSearch
	extractDir := filepath.Join(tempDir, "search_extract")
	_ = os.MkdirAll(extractDir, 0755)
	_ = os.WriteFile(filepath.Join(extractDir, "syslog.log"), []byte("2026-10-01 10:00:00 [ERR] connection timeout\n"), 0644)
	arc := &model.LogArchive{
		ID:          "arc_search_test",
		Username:    "admin",
		Filename:    "syslog.tar.gz",
		ExtractPath: extractDir,
		Status:      "ready",
	}
	_ = st.SaveArchive(arc)

	searchQueryBody, _ := json.Marshal(model.SearchQuery{
		ArchiveID: "arc_search_test",
		Keyword:   "timeout",
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/search", bytes.NewReader(searchQueryBody))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleSearch(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleSearch failed: %d: %s", rec.Code, rec.Body.String())
	}

	// 4. handleAINoiseProposals (GET, POST) & handleAINoiseProposalReview (POST)
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/ai/noise/proposals", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleAINoiseProposals(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleAINoiseProposals GET failed: %d", rec.Code)
	}

	propBody, _ := json.Marshal(model.AINoiseProposal{
		Rule: model.AINoiseRule{
			Pattern:     `connection timeout`,
			StorageType: "ALL",
			Reason:      "transient network glitch",
		},
		ArchiveID: "arc_search_test",
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/ai/noise/proposals", bytes.NewReader(propBody))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleAINoiseProposals(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleAINoiseProposals POST failed: %d: %s", rec.Code, rec.Body.String())
	}
	var createdProp model.AINoiseProposal
	_ = json.Unmarshal(rec.Body.Bytes(), &createdProp)

	if createdProp.ID != "" {
		revBody, _ := json.Marshal(map[string]string{
			"id":      createdProp.ID,
			"action":  "approve",
			"comment": "approved by admin",
		})
		rec = httptest.NewRecorder()
		req = httptest.NewRequest(http.MethodPost, "/api/ai/noise/proposals/review", bytes.NewReader(revBody))
		req.Header.Set("Authorization", "Bearer "+token)
		server.handleAINoiseProposalReview(rec, req)
		if rec.Code != http.StatusOK {
			t.Errorf("handleAINoiseProposalReview failed: %d: %s", rec.Code, rec.Body.String())
		}
	}

	// 5. handleNodeItem DELETE
	node := &model.Node{
		ID:     "node_del_test",
		Name:   "Worker To Del",
		IP:     "127.0.0.1",
		Port:   8082,
		Role:   "worker",
		Status: "offline",
	}
	_ = st.SaveNode(node)

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodDelete, "/api/nodes/node_del_test", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleNodeItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleNodeItem DELETE failed: %d", rec.Code)
	}

	// 6. handleUserChangePassword
	pwdBody, _ := json.Marshal(map[string]string{
		"current_password": "admin123",
		"target_username":  "admin",
		"new_password":     "adminNewPass123",
	})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/users/change-password", bytes.NewReader(pwdBody))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleUserChangePassword(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleUserChangePassword failed: %d: %s", rec.Code, rec.Body.String())
	}

	// 7. handleDetectDisks missing params
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/nodes/detect-disks", bytes.NewReader([]byte("{}")))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleDetectDisks(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("handleDetectDisks expected 400, got %d", rec.Code)
	}
}

func TestScheduler_RunLocalAnalyze(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_sched_analyze_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	sc := NewScheduler(st, "initial-token")
	sc.SetClusterToken("updated-token")

	// Error branch: archive file does not exist
	arc := &model.LogArchive{
		ID:       "arc_err",
		Username: "admin",
		Filename: "nonexistent.tar.gz",
	}
	_ = st.SaveArchive(arc)
	sc.runLocalAnalyze(arc, filepath.Join(tempDir, "nonexistent.tar.gz"), filepath.Join(tempDir, "extract"), nil)
	updated, _ := st.GetArchive("arc_err")
	if updated.Status != "failed" {
		t.Errorf("expected status failed, got %s", updated.Status)
	}
}

func TestManager_SystemUpgrade(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_upg_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "admin123"})
	loginRec := httptest.NewRecorder()
	server.handleLogin(loginRec, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody)))
	var loginResp map[string]interface{}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token := loginResp["token"].(string)

	// 1. Unauthorized
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/system/upgrade", nil)
	server.handleSystemUpgrade(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("handleSystemUpgrade expected 403, got %d", rec.Code)
	}

	// 2. Missing form
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/system/upgrade", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleSystemUpgrade(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("handleSystemUpgrade expected 400 for empty form, got %d", rec.Code)
	}

	// 3. Valid binary script upload
	var b bytes.Buffer
	w := multipart.NewWriter(&b)
	fw, err := w.CreateFormFile("package", "dist-log-analyzer")
	if err != nil {
		t.Fatal(err)
	}
	script := "#!/bin/sh\nexit 0\n"
	_, _ = fw.Write([]byte(script))
	_ = w.Close()

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/system/upgrade", &b)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", w.FormDataContentType())
	server.handleSystemUpgrade(rec, req)
}

func TestManager_ReDiagnoseAndReports(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_redia_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "admin123"})
	loginRec := httptest.NewRecorder()
	server.handleLogin(loginRec, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody)))
	var loginResp map[string]interface{}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token := loginResp["token"].(string)

	extractDir := filepath.Join(tempDir, "extract")
	_ = os.MkdirAll(extractDir, 0755)
	_ = os.WriteFile(filepath.Join(extractDir, "syslog.log"), []byte("2026-10-01 10:00:00 [ERR] I/O error occurred on /dev/sda\n"), 0644)

	arc := &model.LogArchive{
		ID:          "arc_redia",
		Username:    "admin",
		Filename:    "syslog.tar.gz",
		ExtractPath: extractDir,
		Status:      "ready",
	}
	_ = st.SaveArchive(arc)

	// Nil archive error check
	_, err = server.ReDiagnoseArchive(nil)
	if err == nil {
		t.Error("expected error for nil archive in ReDiagnoseArchive")
	}

	// Trigger rediagnose via POST /api/reports/:id/rediagnose
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/reports/arc_redia/rediagnose", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleReports(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleReports rediagnose failed: %d: %s", rec.Code, rec.Body.String())
	}

	// GET report
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/reports/arc_redia", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleReports(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleReports GET failed: %d", rec.Code)
	}
}

func TestManager_SchedulerRemoteWorker(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_sched_worker_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	// Mock worker HTTP server
	mockWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/worker/tasks/analyze" {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status":      "ready",
				"category":    "Generic",
				"total_lines": 100,
				"files":       []map[string]interface{}{{"path": "test.log"}},
				"report": &model.DiagnosisReport{
					Category: "Generic",
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockWorker.Close()

	// Parse host & port from mockWorker URL
	u := strings.TrimPrefix(mockWorker.URL, "http://")
	host, portStr, _ := net.SplitHostPort(u)
	port := 80
	fmt.Sscanf(portStr, "%d", &port)

	workerNode := &model.Node{
		ID:            "worker_node_remote",
		Name:          "Remote Worker",
		IP:            host,
		Port:          port,
		Role:          "worker",
		Status:        "online",
		LastHeartbeat: time.Now(),
		Resource: model.SystemResource{
			DiskUsedMB: 50,
			DiskFreeMB: 50000,
		},
	}
	_ = st.SaveNode(workerNode)

	sc := NewScheduler(st, "cluster-token")
	arc := &model.LogArchive{
		ID:       "arc_remote_test",
		Username: "admin",
		Filename: "remote.tar.gz",
	}
	_ = st.SaveArchive(arc)

	err = sc.callRemoteWorkerAnalyze(workerNode, arc, "dummy.tar.gz", filepath.Join(tempDir, "extract"), nil)
	if err != nil {
		t.Errorf("callRemoteWorkerAnalyze failed: %v", err)
	}

	// Also test pickAvailableWorker
	best := sc.pickAvailableWorker()
	if best == nil || best.ID != "worker_node_remote" {
		t.Errorf("expected worker_node_remote picked, got %v", best)
	}
}

func TestHASync_StartAndTrigger(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_hasync_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // cancel immediately
	server.ha.syncEngine.Start(ctx)

	// TriggerSyncNow when Standby but peerURL is empty -> early return
	server.ha.syncEngine.TriggerSyncNow()
}

func TestManager_AdditionalEndpoints(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_additional_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to init store: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	loginBody, _ := json.Marshal(map[string]string{"username": "admin", "password": "admin123"})
	loginRec := httptest.NewRecorder()
	server.handleLogin(loginRec, httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody)))
	var loginResp map[string]interface{}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)
	token := loginResp["token"].(string)

	// 1. handlePermissions
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/permissions", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handlePermissions(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handlePermissions failed: %d", rec.Code)
	}

	// 2. handleCheckArchiveTag
	arc := &model.LogArchive{
		ID:       "arc_tag_chk",
		Username: "admin",
		Filename: "syslog.tar.gz",
		Tags:     []string{"cluster-a", "production"},
	}
	_ = st.SaveArchive(arc)

	// Empty tag
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/archives/check-tag", nil)
	server.handleCheckArchiveTag(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleCheckArchiveTag empty tag failed: %d", rec.Code)
	}

	// Conflicting tag
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/archives/check-tag?tag=cluster-a", nil)
	server.handleCheckArchiveTag(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "true") {
		t.Errorf("handleCheckArchiveTag conflict failed: %d: %s", rec.Code, rec.Body.String())
	}

	// Unique tag
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/archives/check-tag?tag=unique-cluster-b", nil)
	server.handleCheckArchiveTag(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "false") {
		t.Errorf("handleCheckArchiveTag unique tag failed: %d: %s", rec.Code, rec.Body.String())
	}

	// 3. handleRedetectArchiveCategories
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/archives/redetect-categories", bytes.NewReader([]byte("{}")))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleRedetectArchiveCategories(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleRedetectArchiveCategories failed: %d", rec.Code)
	}

	// 4. handleAuditExport & handleAuditClear
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/audit/export?module=auth", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleAuditExport(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleAuditExport failed: %d", rec.Code)
	}

	clearReqBody, _ := json.Marshal(map[string]interface{}{"days": 90})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/audit/clear", bytes.NewReader(clearReqBody))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleAuditClear(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleAuditClear failed: %d", rec.Code)
	}

	// 5. handleRemoveNode (action = retain and action = delete)
	nodeRet := &model.Node{
		ID:     "node_to_retain",
		Name:   "Worker Retain",
		Role:   "worker",
		Status: "offline",
	}
	_ = st.SaveNode(nodeRet)

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/nodes/node_to_retain/remove", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleRemoveNode(rec, req, "node_to_retain", RemoveNodeRequest{Action: "retain"})
	if rec.Code != http.StatusOK {
		t.Errorf("handleRemoveNode retain failed: %d: %s", rec.Code, rec.Body.String())
	}

	nodeDel := &model.Node{
		ID:     "node_to_del",
		Name:   "Worker Del",
		Role:   "worker",
		Status: "offline",
	}
	_ = st.SaveNode(nodeDel)

	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/nodes/node_to_del/remove", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleRemoveNode(rec, req, "node_to_del", RemoveNodeRequest{Action: "delete"})
	if rec.Code != http.StatusOK {
		t.Errorf("handleRemoveNode delete failed: %d: %s", rec.Code, rec.Body.String())
	}

	// 6. handleDeployWorker validation checks
	// Empty host
	deployEmptyHost, _ := json.Marshal(SSHDeployOptions{})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/nodes/deploy", bytes.NewReader(deployEmptyHost))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleDeployWorker(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("handleDeployWorker empty host expected 400, got %d", rec.Code)
	}

	// Empty disks
	deployNoDisks, _ := json.Marshal(SSHDeployOptions{Host: "192.168.1.100", Username: "root"})
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodPost, "/api/nodes/deploy", bytes.NewReader(deployNoDisks))
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleDeployWorker(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("handleDeployWorker no disks expected 400, got %d", rec.Code)
	}

	// 7. handleArchives list with query params
	rec = httptest.NewRecorder()
	req = httptest.NewRequest(http.MethodGet, "/api/archives?scope=mine&tag=production&keyword=syslog", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	server.handleArchives(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleArchives failed: %d", rec.Code)
	}
}

func startMockSSHServer(t *testing.T) (string, int, func()) {
	return startMockSSHServerWithHandler(t, nil)
}

func startMockSSHServerWithHandler(t *testing.T, handler func(string) (string, string, uint32)) (string, int, func()) {
	t.Helper()
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("failed to generate ed25519 key: %v", err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatalf("failed to create signer: %v", err)
	}

	sshConfig := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pass []byte) (*ssh.Permissions, error) {
			return nil, nil
		},
	}
	sshConfig.AddHostKey(signer)

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen for mock ssh: %v", err)
	}

	host, portStr, _ := net.SplitHostPort(listener.Addr().String())
	var port int
	fmt.Sscanf(portStr, "%d", &port)

	stopCh := make(chan struct{})
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(c net.Conn) {
				defer c.Close()
				sConn, chans, reqs, err := ssh.NewServerConn(c, sshConfig)
				if err != nil {
					return
				}
				defer sConn.Close()
				go ssh.DiscardRequests(reqs)

				for newChannel := range chans {
					if newChannel.ChannelType() != "session" {
						newChannel.Reject(ssh.UnknownChannelType, "unknown channel type")
						continue
					}
					ch, inRequests, err := newChannel.Accept()
					if err != nil {
						return
					}
					go func(channel ssh.Channel, in <-chan *ssh.Request) {
						defer channel.Close()
						for req := range in {
							switch req.Type {
							case "exec":
								cmd := ""
								if len(req.Payload) >= 4 {
									cmd = string(req.Payload[4:])
								}
								_ = req.Reply(true, nil)
								if handler != nil {
									stdout, stderr, status := handler(cmd)
									_, _ = channel.Write([]byte(stdout))
									_, _ = channel.Stderr().Write([]byte(stderr))
									_, _ = channel.SendRequest("exit-status", false, ssh.Marshal(struct{ Status uint32 }{status}))
									_ = channel.CloseWrite()
									return
								}
								if strings.Contains(cmd, "cat >") {
									_, _ = io.Copy(io.Discard, channel)
								}
								if strings.Contains(cmd, "is-active") {
									_, _ = channel.Write([]byte("active\n"))
								} else if strings.Contains(cmd, "systemctl") {
									_, _ = channel.Write([]byte("systemctl\n"))
								} else if strings.Contains(cmd, "findmnt") {
									_, _ = channel.Write([]byte("vda\nvda1\nvda2\n"))
								} else if strings.Contains(cmd, "lsblk -b -J") {
									lsblkJSON := `{"blockdevices":[{"name":"vda","size":50000000000,"type":"disk","children":[{"name":"vda1","size":1000000000,"mountpoint":"/boot","fstype":"ext4"},{"name":"vda2","size":49000000000,"mountpoint":"/","fstype":"ext4"}]},{"name":"vdb","size":100000000000,"type":"disk"}]}`
									_, _ = channel.Write([]byte(lsblkJSON))
								} else if strings.Contains(cmd, "lsblk -n -o") {
									if strings.Contains(cmd, "vdb") {
										_, _ = channel.Write([]byte("vdb  \n"))
									} else {
										_, _ = channel.Write([]byte("vda1 /boot ext4\nvda2 / ext4\n"))
									}
								} else {
									_, _ = channel.Write([]byte("ok\n"))
								}
								_, _ = channel.SendRequest("exit-status", false, []byte{0, 0, 0, 0})
								_ = channel.CloseWrite()
								time.Sleep(10 * time.Millisecond)
								return
							default:
								_ = req.Reply(false, nil)
							}
						}
					}(ch, inRequests)
				}
			}(conn)
		}
	}()

	cleanup := func() {
		close(stopCh)
		_ = listener.Close()
	}
	return host, port, cleanup
}

func TestDeployer_DetectRemoteDisksAndDeploySafety(t *testing.T) {
	host, port, cleanup := startMockSSHServer(t)
	defer cleanup()

	// 1. DetectRemoteDisks with mock SSH server
	opts := SSHDeployOptions{
		Host:     host,
		Port:     port,
		Username: "root",
		Password: "password",
	}
	disks, err := DetectRemoteDisks(opts)
	if err != nil {
		t.Fatalf("DetectRemoteDisks failed with mock SSH: %v", err)
	}
	if len(disks) == 0 {
		t.Fatal("expected detected disks, got 0")
	}

	// 2. DeployWorkerViaSSH with empty disks
	var buf bytes.Buffer
	err = DeployWorkerViaSSH(SSHDeployOptions{}, &buf)
	if err == nil {
		t.Error("expected error for empty disks in DeployWorkerViaSSH")
	}

	// 3. DeployWorkerViaSSH with invalid host
	buf.Reset()
	err = DeployWorkerViaSSH(SSHDeployOptions{
		Host:        "127.0.0.1",
		Port:        9999, // unopened port
		DiskDevices: []string{"/dev/sdb"},
	}, &buf)
	if err == nil {
		t.Error("expected error for unreachable SSH in DeployWorkerViaSSH")
	}

	// 4. DeployWorkerViaSSH with system disk against mock SSH -> safety intercept
	buf.Reset()
	err = DeployWorkerViaSSH(SSHDeployOptions{
		Host:        host,
		Port:        port,
		Username:    "root",
		Password:    "password",
		DiskDevices: []string{"/dev/vda"}, // vda is system disk returned by mock findmnt
	}, &buf)
	if err == nil || !strings.Contains(err.Error(), "安全防呆拦截") {
		t.Errorf("expected safety intercept for system disk, got: %v", err)
	}

	// 5. DeployWorkerViaSSH with system mount intercept
	time.Sleep(20 * time.Millisecond)
	buf.Reset()
	err = DeployWorkerViaSSH(SSHDeployOptions{
		Host:        host,
		Port:        port,
		Username:    "root",
		Password:    "password",
		DiskDevices: []string{"/dev/vda1"},
	}, &buf)
	if err == nil || !strings.Contains(err.Error(), "安全防呆拦截") {
		t.Errorf("expected safety intercept for system mount, got: %v", err)
	}
}

func TestDeployer_FullAndHandleDeployWorker(t *testing.T) {
	host, port, cleanup := startMockSSHServer(t)
	defer cleanup()

	// 1. Full DeployWorkerViaSSH on /dev/vdb
	var buf bytes.Buffer
	err := DeployWorkerViaSSH(SSHDeployOptions{
		Host:        host,
		Port:        port,
		Username:    "root",
		Password:    "password",
		DiskDevices: []string{"/dev/vdb"},
		FormatDisk:  true,
		FSType:      "xfs",
	}, &buf)
	if err != nil {
		t.Logf("DeployWorkerViaSSH on vdb log: %v", err)
	}

	// 2. runRemoteCmdSeparate
	client, err := createSSHClient(SSHDeployOptions{
		Host:     host,
		Port:     port,
		Username: "root",
		Password: "password",
	})
	if err == nil && client != nil {
		var outBuf, errBuf bytes.Buffer
		_ = runRemoteCmdSeparate(client, "echo test", &outBuf, &errBuf)
		client.Close()
	}

	// 3. formatBytes
	_ = formatBytes(100)
	_ = formatBytes(2048)
	_ = formatBytes(10 * 1024 * 1024)
	_ = formatBytes(5 * 1024 * 1024 * 1024)

	// 4. HTTP handleDeployWorker
	tempDir, err := os.MkdirTemp("", "mgr_deploy_test_*")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	// 4.1 Non-admin unauthorized
	req := httptest.NewRequest(http.MethodPost, "/api/nodes/deploy", strings.NewReader("{}"))
	rec := httptest.NewRecorder()
	server.handleDeployWorker(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("expected 403 for non-admin, got %d", rec.Code)
	}

	// Admin user auth
	adminUser := &model.User{Username: "admin", Role: model.RoleAdmin}
	_ = st.SaveUser(adminUser)
	sessionToken := "admin_deploy_session"
	server.sessions.Store(sessionToken, adminUser.Username)

	// 4.2 Non-POST method
	req = httptest.NewRequest(http.MethodGet, "/api/nodes/deploy", nil)
	req.Header.Set("Authorization", "Bearer "+sessionToken)
	rec = httptest.NewRecorder()
	server.handleDeployWorker(rec, req)
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("expected 405 for GET, got %d", rec.Code)
	}

	// 4.3 Invalid JSON
	req = httptest.NewRequest(http.MethodPost, "/api/nodes/deploy", strings.NewReader("bad-json"))
	req.Header.Set("Authorization", "Bearer "+sessionToken)
	rec = httptest.NewRecorder()
	server.handleDeployWorker(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for bad JSON, got %d", rec.Code)
	}

	// 4.4 Empty host
	req = httptest.NewRequest(http.MethodPost, "/api/nodes/deploy", strings.NewReader(`{"username":"root"}`))
	req.Header.Set("Authorization", "Bearer "+sessionToken)
	rec = httptest.NewRecorder()
	server.handleDeployWorker(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for empty host, got %d", rec.Code)
	}

	// 4.5 Empty disks
	req = httptest.NewRequest(http.MethodPost, "/api/nodes/deploy", strings.NewReader(fmt.Sprintf(`{"host":"%s","username":"root","disk_devices":[]}`, host)))
	req.Header.Set("Authorization", "Bearer "+sessionToken)
	rec = httptest.NewRecorder()
	server.handleDeployWorker(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for empty disks, got %d", rec.Code)
	}

	// 4.6 Existing duplicate node
	existingNode := &model.Node{
		ID:     "node_dup",
		Name:   "worker-dup",
		IP:     host,
		Port:   port,
		Role:   "worker",
		Status: "online",
	}
	_ = st.SaveNode(existingNode)
	req = httptest.NewRequest(http.MethodPost, "/api/nodes/deploy", strings.NewReader(fmt.Sprintf(`{"host":"%s","username":"root","worker_port":%d,"disk_devices":["/dev/vdb"]}`, host, port)))
	req.Header.Set("Authorization", "Bearer "+sessionToken)
	rec = httptest.NewRecorder()
	server.handleDeployWorker(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for duplicate node, got %d", rec.Code)
	}

	// Clean up dup node and test successful dispatch
	_ = st.DeleteNode(existingNode.ID)
	_ = st.DeleteNodeByAddr(host, port)
	_ = st.DeleteNodeByAddr(host, port+100)
	req = httptest.NewRequest(http.MethodPost, "/api/nodes/deploy", strings.NewReader(fmt.Sprintf(`{"host":"%s","username":"root","password":"password","worker_port":%d,"disk_devices":["/dev/vdb"]}`, host, port+100)))
	req.Header.Set("Authorization", "Bearer "+sessionToken)
	rec = httptest.NewRecorder()
	server.handleDeployWorker(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("expected 200 for valid deploy, got %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestManager_ArchiveItemComprehensive(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_arc_item_*")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	adminUser := &model.User{Username: "admin", Role: model.RoleAdmin, Permissions: []string{model.PermArchiveView, model.PermArchiveDelete}}
	_ = st.SaveUser(adminUser)
	token := "admin_arc_session"
	server.sessions.Store(token, adminUser.Username)

	archiveID := "arc_item_test"
	extractDir := filepath.Join(tempDir, "extract", archiveID)
	_ = os.MkdirAll(filepath.Join(extractDir, "sub_node1"), 0755)
	sampleLog := filepath.Join(extractDir, "sub_node1", "service.log")
	_ = os.WriteFile(sampleLog, []byte("2026-10-02 10:00:00 [ERROR] something failed\n2026-10-02 10:01:00 [INFO] ok\n"), 0644)
	archiveDir := st.GetUserArchiveDir("admin")
	_ = os.MkdirAll(archiveDir, 0755)
	_ = os.WriteFile(filepath.Join(archiveDir, "arc_item_test.tar.gz"), []byte("dummy-archive-content"), 0644)

	arc := &model.LogArchive{
		ID:          archiveID,
		Filename:    "arc_item_test.tar.gz",
		Username:    "admin",
		ExtractPath: extractDir,
		Status:      "ready",
	}
	_ = st.SaveArchive(arc)

	chartRule := &model.ChartScriptRule{
		ID:            "cs_test_rule",
		Name:          "Test Chart Rule",
		FilePattern:   ".*service\\.log$",
		Interpreter:   "sh",
		ScriptContent: "#!/bin/sh\necho '[{\"timestamp\":\"2026-10-02 10:00:00\",\"value\":42}]'",
		Enabled:       true,
	}
	_ = st.SaveChartScript(chartRule)

	// Mock worker for proxy testing
	mockWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "tree-nodes") {
			_ = json.NewEncoder(w).Encode([]*model.TreeNodeItem{
				{Name: "sub1", RelativePath: "sub1", IsDirectory: true, ChildCount: 2},
			})
			return
		}
		if strings.Contains(r.URL.Path, "chart/execute") {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"status": "ok", "series": []interface{}{}})
			return
		}
		if strings.Contains(r.URL.Path, "file-content") {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"lines": []string{"line1", "line2"}})
			return
		}
		if strings.Contains(r.URL.Path, "download-file") || strings.Contains(r.URL.Path, "download-archive") {
			w.Header().Set("Content-Disposition", `attachment; filename="test.log"`)
			_, _ = w.Write([]byte("mock-download-data"))
			return
		}
		if strings.Contains(r.URL.Path, "tasks/search") {
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"total_matches": 1, "matches": []interface{}{}})
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer mockWorker.Close()

	u, _ := url.Parse(mockWorker.URL)
	mockHost, mockPortStr, _ := net.SplitHostPort(u.Host)
	var mockPort int
	fmt.Sscanf(mockPortStr, "%d", &mockPort)

	// Test 1: sub-archives local
	req := httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/sub-archives", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("sub-archives local failed: %d", rec.Code)
	}

	// Test 2: sub-archives recursive / all=true
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/sub-archives?all=true", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("sub-archives all failed: %d", rec.Code)
	}

	// Test 3: files
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/files", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("files failed: %d", rec.Code)
	}

	// Test 4: tree-nodes local
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/tree-nodes?dir=sub_node1", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("tree-nodes dir failed: %d", rec.Code)
	}

	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/tree-nodes", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("tree-nodes root failed: %d", rec.Code)
	}

	// Test 5: file-timerange
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/file-timerange?file=sub_node1/service.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("file-timerange failed: %d", rec.Code)
	}

	// Test 6: chart-match
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/chart-match?file=sub_node1/service.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("chart-match failed: %d", rec.Code)
	}

	// Test 7: chart-execute local
	execPayload := `{"file_path":"sub_node1/service.log","script_rule_id":"cs_test_rule"}`
	req = httptest.NewRequest(http.MethodPost, "/api/archives/arc_item_test/chart-execute", strings.NewReader(execPayload))
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("chart-execute local failed: %d (%s)", rec.Code, rec.Body.String())
	}

	// Test 8: file-content local
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/file-content?path=sub_node1/service.log&start_line=1&limit=5", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("file-content local failed: %d", rec.Code)
	}

	// Test 9: download-file local
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/download-file?path=sub_node1/service.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("download-file local failed: %d", rec.Code)
	}

	// Test 10: download local
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/download", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("download local failed: %d", rec.Code)
	}

	// Test 11: update tags & note
	updatePayload := `{"tags":["ceph","osd"],"note":"updated note"}`
	req = httptest.NewRequest(http.MethodPut, "/api/archives/arc_item_test", strings.NewReader(updatePayload))
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("update tags failed: %d", rec.Code)
	}

	// Test 12: GET archive details
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("get archive failed: %d", rec.Code)
	}

	// Test 13: Remote storage proxy branches
	arc.StorageNodeIP = mockHost
	arc.StorageNodePort = mockPort
	arc.StorageNodeID = "worker_node_1"
	_ = st.SaveArchive(arc)

	// Proxied tree-nodes
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/tree-nodes", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)

	// Proxied chart-execute
	req = httptest.NewRequest(http.MethodPost, "/api/archives/arc_item_test/chart-execute", strings.NewReader(execPayload))
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)

	// Proxied file-content
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/file-content?path=sub_node1/service.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)

	// Proxied download-file
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/download-file?path=sub_node1/service.log", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)

	// Proxied download
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/download", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)

	// Proxied sub-archives
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/sub-archives", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)

	// Test 14: Guest access with share token
	shareToken := "guest_share_token_123"
	_ = st.SaveShareLink(&model.ShareLink{
		ID:        shareToken,
		ArchiveID: arc.ID,
		ExpiresAt: time.Now().Add(1 * time.Hour),
	})
	guestUser := &model.User{Username: "guest", Role: "guest"}
	_ = st.SaveUser(guestUser)
	guestSession := "guest_session_token"
	server.sessions.Store(guestSession, guestUser.Username)

	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/files", nil)
	req.Header.Set("Authorization", "Bearer "+guestSession)
	req.Header.Set("X-Share-Token", shareToken)
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("guest files access failed: %d", rec.Code)
	}

	// Guest with invalid share token
	req = httptest.NewRequest(http.MethodGet, "/api/archives/arc_item_test/files", nil)
	req.Header.Set("Authorization", "Bearer "+guestSession)
	req.Header.Set("X-Share-Token", "wrong_token")
	rec = httptest.NewRecorder()
	server.handleArchiveItem(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Errorf("expected 403 for wrong share token, got %d", rec.Code)
	}
}

func TestManager_SearchAndFormatUtils(t *testing.T) {
	// 1. detectArchiveFormat
	formats := map[string]string{
		"test.tar.gz":  "tar.gz",
		"test.tgz":     "tgz",
		"test.zip":     "zip",
		"test.7z":      "7z",
		"test.rar":     "rar",
		"test.tar.xz":  "tar.xz",
		"test.txz":     "txz",
		"test.xz":      "xz",
		"test.tar.zst": "tar.zst",
		"test.tzst":    "tzst",
		"test.zst":     "zst",
		"test.tar.lz4": "tar.lz4",
		"test.tlz4":    "tlz4",
		"test.lz4":     "lz4",
		"test.tar.bz2": "tar.bz2",
		"test.tbz2":    "tbz2",
		"test.tar":     "tar",
		"test.gz":      "gz",
		"test.bz2":     "bz2",
		"test.log":     "log",
		"other.txt":    "log",
	}
	for name, expected := range formats {
		if got := detectArchiveFormat(name); got != expected {
			t.Errorf("detectArchiveFormat(%s) = %s, expected %s", name, got, expected)
		}
	}

	// 2. decodeToUTF8
	if len(decodeToUTF8(nil)) != 0 {
		t.Error("expected empty result for nil")
	}
	// UTF-16 LE BOM
	leBOM := []byte{0xFF, 0xFE, 'h', 0, 'i', 0}
	if string(decodeToUTF8(leBOM)) != "hi" {
		t.Errorf("decodeToUTF8 LE BOM failed")
	}
	// UTF-16 BE BOM
	beBOM := []byte{0xFE, 0xFF, 0, 'h', 0, 'i'}
	if string(decodeToUTF8(beBOM)) != "hi" {
		t.Errorf("decodeToUTF8 BE BOM failed")
	}
	// UTF-16 LE without BOM
	leNoBOM := []byte{'h', 0, 'i', 0}
	if string(decodeToUTF8(leNoBOM)) != "hi" {
		t.Errorf("decodeToUTF8 LE without BOM failed")
	}
	// UTF-8 BOM
	utf8BOM := []byte{0xEF, 0xBB, 0xBF, 'o', 'k'}
	if string(decodeToUTF8(utf8BOM)) != "ok" {
		t.Errorf("decodeToUTF8 UTF-8 BOM failed")
	}
	// Valid UTF-8
	if string(decodeToUTF8([]byte("test"))) != "test" {
		t.Errorf("decodeToUTF8 valid UTF-8 failed")
	}
	// GBK
	gbkBytes, _ := simplifiedchinese.GBK.NewEncoder().Bytes([]byte("中文测试"))
	if string(decodeToUTF8(gbkBytes)) != "中文测试" {
		t.Errorf("decodeToUTF8 GBK failed")
	}

	// 3. parseRulesFromBytes
	if _, err := parseRulesFromBytes([]byte(""), "rule.json"); err == nil {
		t.Error("expected error for empty raw bytes")
	}
	jsonRules := `[{"rule_id":"r1","pattern":"error","severity":"CRITICAL"}]`
	rules, err := parseRulesFromBytes([]byte(jsonRules), "rules.json")
	if err != nil || len(rules) != 1 {
		t.Errorf("parseRulesFromBytes JSON array failed: %v", err)
	}
	singleJSON := `{"rules":[{"rule_id":"r2","pattern":"warn","severity":"WARN"}]}`
	rules, err = parseRulesFromBytes([]byte(singleJSON), "rules.json")
	if err != nil || len(rules) != 1 {
		t.Errorf("parseRulesFromBytes single JSON failed: %v", err)
	}
	csvContent := "RuleID,Pattern,Severity\nr3,fatal,CRITICAL\n"
	rules, err = parseRulesFromBytes([]byte(csvContent), "rules.csv")
	if err != nil || len(rules) != 1 {
		t.Errorf("parseRulesFromBytes CSV failed: %v", err)
	}
	tsvContent := "RuleID\tPattern\tSeverity\nr4\tinfo\tINFO\n"
	rules, err = parseRulesFromBytes([]byte(tsvContent), "rules.tsv")
	if err != nil || len(rules) != 1 {
		t.Errorf("parseRulesFromBytes TSV failed: %v", err)
	}

	// 4. handleSearch
	tempDir, err := os.MkdirTemp("", "mgr_search_test_*")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)
	adminUser := &model.User{Username: "admin", Role: model.RoleAdmin}
	_ = st.SaveUser(adminUser)
	token := "search_session_token"
	server.sessions.Store(token, adminUser.Username)

	// 4.1 Missing archive_id
	req := httptest.NewRequest(http.MethodPost, "/api/search", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	server.handleSearch(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Errorf("expected 400 for missing archive_id, got %d", rec.Code)
	}

	// 4.2 Non-existent archive
	req = httptest.NewRequest(http.MethodPost, "/api/search", strings.NewReader(`{"archive_id":"nonexistent"}`))
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleSearch(rec, req)
	if rec.Code != http.StatusNotFound {
		t.Errorf("expected 404 for nonexistent archive, got %d", rec.Code)
	}

	// Create archive
	extractDir := filepath.Join(tempDir, "extract_search")
	_ = os.MkdirAll(extractDir, 0755)
	_ = os.WriteFile(filepath.Join(extractDir, "test.log"), []byte("2026-10-02 12:00:00 [ERROR] disk failure\n"), 0644)
	arc := &model.LogArchive{
		ID:          "arc_search",
		Username:    "admin",
		ExtractPath: extractDir,
		Status:      "ready",
	}
	_ = st.SaveArchive(arc)

	// 4.3 Search local
	searchBody := `{"archive_id":"arc_search","keyword":"ERROR"}`
	req = httptest.NewRequest(http.MethodPost, "/api/search", strings.NewReader(searchBody))
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleSearch(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleSearch local failed: %d (%s)", rec.Code, rec.Body.String())
	}

	// 4.4 Search remote worker proxy
	mockWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"total_matches": 1, "matches": []interface{}{}})
	}))
	defer mockWorker.Close()
	u, _ := url.Parse(mockWorker.URL)
	wHost, wPortStr, _ := net.SplitHostPort(u.Host)
	var wPort int
	fmt.Sscanf(wPortStr, "%d", &wPort)

	arc.StorageNodeIP = wHost
	arc.StorageNodePort = wPort
	arc.StorageNodeID = "worker_search"
	_ = st.SaveArchive(arc)

	req = httptest.NewRequest(http.MethodPost, "/api/search", strings.NewReader(searchBody))
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleSearch(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleSearch remote failed: %d", rec.Code)
	}
}

func TestManager_HAComprehensive(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "mgr_ha_test_*")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	defer os.RemoveAll(tempDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	cfg.ClusterToken = "test_cluster_token"
	cfg.HAMode = "primary"
	cfg.VIP = "127.0.0.99/32"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	// 1. haStateGuardMiddleware
	dummyHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	guard := server.haStateGuardMiddleware(dummyHandler)

	// GET passes
	req := httptest.NewRequest(http.MethodGet, "/api/test", nil)
	rec := httptest.NewRecorder()
	guard.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("ha guard GET expected 200, got %d", rec.Code)
	}

	// HA path passes even on POST
	req = httptest.NewRequest(http.MethodPost, "/api/ha/status", nil)
	rec = httptest.NewRecorder()
	guard.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("ha guard /api/ha expected 200, got %d", rec.Code)
	}

	// Standby role blocks POST
	_ = server.ha.DemoteToStandby("testing standby")
	req = httptest.NewRequest(http.MethodPost, "/api/archives/create", nil)
	rec = httptest.NewRecorder()
	guard.ServeHTTP(rec, req)
	if rec.Code != http.StatusMisdirectedRequest {
		t.Errorf("ha guard standby expected 421, got %d", rec.Code)
	}

	// Active role passes POST
	_ = server.ha.PromoteToActive("testing active")
	req = httptest.NewRequest(http.MethodPost, "/api/archives/create", nil)
	rec = httptest.NewRecorder()
	guard.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("ha guard active expected 200, got %d", rec.Code)
	}

	// 2. probePeer
	mockPeer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "promote") || strings.Contains(r.URL.Path, "demote") {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("OK"))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"role": "standby", "node_name": "mock-peer"})
	}))
	defer mockPeer.Close()

	server.ha.peerURL = mockPeer.URL
	server.ha.probePeer(3)
	if !server.ha.peerOnline {
		t.Errorf("expected peerOnline true after successful probePeer")
	}

	// Probe peer failure
	server.ha.peerURL = "http://127.0.0.1:59999" // unreachable
	server.ha.probePeer(1)

	// 3. Switchover
	server.ha.peerURL = mockPeer.URL
	server.ha.peerOnline = true
	_ = server.ha.Switchover()

	// 4. bindVIP and releaseVIP
	server.ha.bindVIP()
	server.ha.releaseVIP()

	// 5. heartbeatLoop with cancelled context
	cancelCtx, cancel := context.WithCancel(context.Background())
	cancel()
	server.ha.heartbeatLoop(cancelCtx)

	// 6. handleHASwitchover, handleHAPromote, handleHADemote
	adminUser := &model.User{Username: "admin", Role: model.RoleAdmin}
	_ = st.SaveUser(adminUser)
	token := "ha_session_token"
	server.sessions.Store(token, adminUser.Username)

	// handleHAPromote
	req = httptest.NewRequest(http.MethodPost, "/api/ha/promote", nil)
	req.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	rec = httptest.NewRecorder()
	server.handleHAPromote(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleHAPromote expected 200, got %d", rec.Code)
	}

	// handleHADemote
	req = httptest.NewRequest(http.MethodPost, "/api/ha/demote", nil)
	req.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	rec = httptest.NewRecorder()
	server.handleHADemote(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleHADemote expected 200, got %d", rec.Code)
	}

	// handleHASwitchover with mock peer
	_ = server.ha.PromoteToActive("restore active")
	server.ha.peerOnline = true
	server.ha.peerURL = mockPeer.URL
	req = httptest.NewRequest(http.MethodPost, "/api/ha/switchover", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec = httptest.NewRecorder()
	server.handleHASwitchover(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleHASwitchover expected 200, got %d: %s", rec.Code, rec.Body.String())
	}

	// 7. Node health check and alarm generation
	deadNode := &model.Node{
		ID:            "worker_dead_1",
		Name:          "worker-dead-1",
		IP:            "192.168.1.100",
		Port:          8081,
		Role:          "worker",
		Status:        "online",
		LastHeartbeat: time.Now().Add(-30 * time.Second),
	}
	_ = st.SaveNode(deadNode)

	// Test alarm report resolve
	resolvePayload := `{"node_id":"worker_dead_1","alarm_type":"node_offline","action":"resolve"}`
	req = httptest.NewRequest(http.MethodPost, "/api/alarms/report", strings.NewReader(resolvePayload))
	req.Header.Set("X-Cluster-Token", cfg.ClusterToken)
	rec = httptest.NewRecorder()
	server.handleAlarmReport(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handleAlarmReport resolve expected 200, got %d", rec.Code)
	}
}

func TestManager_SchedulerAndDiffDetails(t *testing.T) {
	// 1. isWorkerCapacityLower
	n1 := &model.Node{ID: "n1", Resource: model.SystemResource{DiskUsedMB: 100, DiskUsedPercent: 10, DiskFreeMB: 900}, StorageUsedBytes: 1000, ActiveTasks: 1}
	n2 := &model.Node{ID: "n2", Resource: model.SystemResource{DiskUsedMB: 200, DiskUsedPercent: 20, DiskFreeMB: 800}, StorageUsedBytes: 2000, ActiveTasks: 2}

	if !isWorkerCapacityLower(n1, n2) {
		t.Error("expected n1 lower than n2 based on DiskUsedMB")
	}

	// Equal DiskUsedMB, compare percent
	n1.Resource.DiskUsedMB = 200
	n1.Resource.DiskUsedPercent = 10
	n2.Resource.DiskUsedPercent = 20
	if !isWorkerCapacityLower(n1, n2) {
		t.Error("expected n1 lower based on DiskUsedPercent")
	}

	// Zero DiskUsedMB, compare StorageUsedBytes
	n1.Resource.DiskUsedMB = 0
	n2.Resource.DiskUsedMB = 0
	n1.StorageUsedBytes = 500
	n2.StorageUsedBytes = 1000
	if !isWorkerCapacityLower(n1, n2) {
		t.Error("expected n1 lower based on StorageUsedBytes")
	}

	// Equal StorageUsedBytes, compare DiskFreeMB
	n1.StorageUsedBytes = 1000
	n1.Resource.DiskFreeMB = 900
	n2.Resource.DiskFreeMB = 800
	if !isWorkerCapacityLower(n1, n2) {
		t.Error("expected n1 lower based on DiskFreeMB")
	}

	// Compare ActiveTasks
	n1.Resource.DiskFreeMB = 800
	n1.ActiveTasks = 1
	n2.ActiveTasks = 3
	if !isWorkerCapacityLower(n1, n2) {
		t.Error("expected n1 lower based on ActiveTasks")
	}

	// 2. isEventInScope & normalizeEventPath
	if !isEventInScope("a/b/c.log", "", nil) {
		t.Error("empty subPath should be in scope")
	}
	if !isEventInScope("a/b/c.log", "a/b", nil) {
		t.Error("matching subPath should be in scope")
	}
	if isEventInScope("x/y/z.log", "a/b", nil) {
		t.Error("non-matching subPath should not be in scope")
	}
	if normalizeEventPath("a/b/c.log", "") != "a/b/c.log" {
		t.Error("normalizeEventPath empty subPath failed")
	}
	if normalizeEventPath("a/b/c.log", "a/b") != "c.log" {
		t.Error("normalizeEventPath prefix strip failed")
	}

	// 3. parseRawTimestamp
	validTimes := []string{
		"2026-10-02 12:00:00.123456789 -07:00",
		"2026-10-02 12:00:00",
		"02-Jan-2026:15:04:05",
		"10-02 15:04:05",
		"Jan  2 15:04:05",
		"1002 15:04:05",
	}
	for _, raw := range validTimes {
		if _, ok := parseRawTimestamp(raw); !ok {
			t.Errorf("parseRawTimestamp failed for %s", raw)
		}
	}
	if _, ok := parseRawTimestamp("not a timestamp"); ok {
		t.Error("expected parseRawTimestamp false for invalid string")
	}

	// 4. ZeroConfigSniff
	if _, ok := ZeroConfigSniff("app.json", `{"port": 8080}`); !ok {
		t.Error("ZeroConfigSniff json failed")
	}
	if _, ok := ZeroConfigSniff("core-site.xml", `<configuration><property><name>k</name><value>v</value></property></configuration>`); !ok {
		t.Error("ZeroConfigSniff xml failed")
	}
	if _, ok := ZeroConfigSniff("conf.yaml", "cluster:\n  name: prod\n"); !ok {
		t.Error("ZeroConfigSniff yaml failed")
	}
	if _, ok := ZeroConfigSniff("server.ini", "port = 8080\n"); !ok {
		t.Error("ZeroConfigSniff ini failed")
	}
	if _, ok := ZeroConfigSniff("sysctl.conf", "net.ipv4 = 1\n"); !ok {
		t.Error("ZeroConfigSniff sysctl failed")
	}
	if _, ok := ZeroConfigSniff("custom.txt", "k1 = 1\nk2 = 2\nk3 = 3\n"); !ok {
		t.Error("ZeroConfigSniff generic failed")
	}
	if _, ok := ZeroConfigSniff("noise.log", "random text here"); ok {
		t.Error("ZeroConfigSniff should return false for random text")
	}

	// 5. evaluateCondition
	tests := []struct {
		actual, op, thresh string
		expected           bool
	}{
		{"true", "==", "1", true},
		{"1024M", "==", "1G", true},
		{"hello", "==", "hello", true},
		{"a", "!=", "b", true},
		{"10G", ">", "5G", true},
		{"5G", ">=", "5G", true},
		{"2G", "<", "5G", true},
		{"5G", "<=", "5G", true},
		{"val", "in", "v1, val, v2", true},
		{"val", "not_in", "v1, v2", true},
		{"hello world", "contains", "lo wo", true},
		{"job-123", "regex", `^job-\d+$`, true},
	}
	for _, tc := range tests {
		if got := evaluateCondition(tc.actual, tc.op, tc.thresh); got != tc.expected {
			t.Errorf("evaluateCondition(%s, %s, %s) = %v, expected %v", tc.actual, tc.op, tc.thresh, got, tc.expected)
		}
	}

	// 6. inferNoiseStorageTypeFromFilter & parseAINoiseRulesFromJSON
	if inferNoiseStorageTypeFromFilter("[OSD_ERR] failed") != "OSD_ERR" {
		t.Error("infer tag failed")
	}
	if inferNoiseStorageTypeFromFilter("index cache lookup") != "INDEX" {
		t.Error("infer INDEX failed")
	}
	if inferNoiseStorageTypeFromFilter("ceph block storage") != "BLOCK" {
		t.Error("infer BLOCK failed")
	}
	if inferNoiseStorageTypeFromFilter("cache tier") != "CACHE" {
		t.Error("infer CACHE failed")
	}
	if inferNoiseStorageTypeFromFilter("ceph cluster") != "Ceph" {
		t.Error("infer Ceph failed")
	}
	if inferNoiseStorageTypeFromFilter("hdfs namenode") != "HDFS" {
		t.Error("infer HDFS failed")
	}
	if inferNoiseStorageTypeFromFilter("minio s3") != "MinIO" {
		t.Error("infer MinIO failed")
	}
	if inferNoiseStorageTypeFromFilter("gluster volume") != "GlusterFS" {
		t.Error("infer GlusterFS failed")
	}
	if inferNoiseStorageTypeFromFilter("") != "ALL" {
		t.Error("infer ALL failed")
	}

	noiseJSON := `{"settings":{"unmatched_log_filter_pattern":"ceph","unmatched_log_exclude_patterns":["filestore_write"]}}`
	parsedRules, err := parseAINoiseRulesFromJSON([]byte(noiseJSON))
	if err != nil || len(parsedRules) != 1 {
		t.Errorf("parseAINoiseRulesFromJSON settings failed: %v", err)
	}

	// 7. getClientIP & parseFlexTime
	r1 := httptest.NewRequest(http.MethodGet, "/", nil)
	r1.Header.Set("X-Forwarded-For", "1.2.3.4, 5.6.7.8")
	if getClientIP(r1) != "1.2.3.4" {
		t.Errorf("getClientIP XFF failed: %s", getClientIP(r1))
	}
	r2 := httptest.NewRequest(http.MethodGet, "/", nil)
	r2.Header.Set("X-Real-IP", "2.3.4.5")
	if getClientIP(r2) != "2.3.4.5" {
		t.Errorf("getClientIP X-Real-IP failed: %s", getClientIP(r2))
	}
	r3 := httptest.NewRequest(http.MethodGet, "/", nil)
	r3.RemoteAddr = "3.4.5.6:8080"
	if getClientIP(r3) != "3.4.5.6" {
		t.Errorf("getClientIP RemoteAddr failed: %s", getClientIP(r3))
	}

	_, _ = parseFlexTime("2026-10-02 12:00:00")
	_, _ = parseFlexTime("2026/10/02")
	_, _ = parseFlexTime("2026-10-02T12:00:00Z")

	// 8. handlePermissions
	tempDir, err := os.MkdirTemp("", "mgr_perm_test_*")
	if err != nil {
		t.Fatalf("MkdirTemp failed: %v", err)
	}
	defer os.RemoveAll(tempDir)
	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir
	st, _ := store.NewStore(cfg)
	defer st.Close()
	server := NewServer(cfg, st, nil)

	adminUser := &model.User{Username: "admin", Role: model.RoleAdmin}
	_ = st.SaveUser(adminUser)
	token := "perm_session_token"
	server.sessions.Store(token, adminUser.Username)

	req := httptest.NewRequest(http.MethodGet, "/api/permissions", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	server.handlePermissions(rec, req)
	if rec.Code != http.StatusOK {
		t.Errorf("handlePermissions expected 200, got %d", rec.Code)
	}
}
