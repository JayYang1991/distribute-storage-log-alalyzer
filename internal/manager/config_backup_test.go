package manager

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"golang.org/x/crypto/bcrypt"
)

func setupFullConfigTestServer(t *testing.T) (*Server, *store.Store, string, func()) {
	t.Helper()
	tmpDir, err := os.MkdirTemp("", "full_config_test_*")
	if err != nil {
		t.Fatalf("Failed to create temp dir: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		os.RemoveAll(tmpDir)
		t.Fatalf("Failed to init store: %v", err)
	}

	server := NewServer(cfg, st, nil)

	// 1. 初始化管理员与 Session
	adminHash, _ := bcrypt.GenerateFromPassword([]byte("admin123"), bcrypt.DefaultCost)
	_ = st.SaveUser(&model.User{
		ID:           "usr_admin",
		Username:     "admin",
		PasswordHash: string(adminHash),
		Role:         model.RoleAdmin,
		Status:       "active",
	})
	adminToken := "tok_admin_full_config"
	server.sessions.Store(adminToken, "admin")

	// 2. 初始化普通用户及私有 AI 配置
	devHash, _ := bcrypt.GenerateFromPassword([]byte("developer123"), bcrypt.DefaultCost)
	_ = st.SaveUser(&model.User{
		ID:              "usr_dev_01",
		Username:        "storage_dev",
		PasswordHash:    string(devHash),
		Role:            model.RoleUser,
		SpaceQuotaBytes: 20 * 1024 * 1024 * 1024,
		DisplayName:     "存储研发李工",
		Email:           "li@storage.org",
		Status:          "active",
		Permissions:     []string{"archive:view", "archive:upload", "search:query"},
	})
	_ = st.SaveUserAIConfig("storage_dev", &model.AIConfig{
		Enabled:    true,
		Provider:   "vllm",
		BaseURL:    "http://192.168.10.88:8000/v1",
		Model:      "deepseek-r1:70b",
		APIKey:     "sk-dev-private-secret-8899",
		TimeoutSec: 120,
	})

	// 3. 初始化自动化 API Token
	_ = st.SaveAPIToken(&model.APIToken{
		ID:          "tok_ci_001",
		Name:        "ci_backup_worker",
		TokenHash:   "dummy_hash_for_test",
		TokenPrefix: "dlat_cibak...",
		Permissions: []string{model.PermUserExport, model.PermArchiveUpload},
		Status:      "active",
		CreatedAt:   time.Now(),
	})

	// 4. 初始化自定义故障规则
	_ = st.SaveRule(&model.Rule{
		ID:              "rule_custom_osd_down",
		Name:            "Ceph OSD 异常下线 (Custom Heartbeat Timeout)",
		StorageType:     "Ceph",
		Severity:        model.SeverityCritical,
		Pattern:         `(?i)osd\.\d+ marked down by mon`,
		IsRegex:         true,
		FilePathPattern: "*ceph*.log",
		Description:     "OSD 心跳汇报超时被 MON 剔除",
		Suggestion:      "检查网络隔离与磁盘负载",
		Enabled:         true,
	})

	// 5. 初始化工具程序并写入物理文件
	toolsDir := model.GetToolsBinDir(tmpDir)
	_ = os.MkdirAll(toolsDir, 0755)
	toolScriptContent := []byte("#!/bin/bash\necho 'Diagnosing storage disks...'\nexit 0\n")
	toolFileName := "storage-diag.sh"
	toolFilePath := filepath.Join(toolsDir, toolFileName)
	_ = os.WriteFile(toolFilePath, toolScriptContent, 0755)

	_ = st.SaveTool(&model.ToolProgram{
		ID:          "tool_disk_diag",
		Name:        "磁盘一键体检工具",
		FileName:    toolFileName,
		FileSize:    int64(len(toolScriptContent)),
		Version:     "v1.2.0",
		TargetScope: model.ToolTargetAll,
		Enabled:     true,
		CreatedBy:   "admin",
	})

	// 6. 初始化文本清洗规则
	_ = st.SavePreprocessRule(&model.PreprocessRule{
		ID:          "prep_mask_secret",
		Name:        "生产秘钥敏感词掩码",
		Type:        "mask",
		Pattern:     `password=[^\s]+`,
		Replacement: "password=******",
		Enabled:     true,
	})

	// 7. 初始化定制解压脚本
	_ = st.SaveExtractScript(&model.ExtractScriptRule{
		ID:             "ext_nested_tar",
		Name:           "嵌套 Tar 解包处理器",
		ArchivePattern: "*.nested.tar.gz",
		ScriptContent:  "#!/bin/bash\ntar -zxvf $1\n",
		Enabled:        true,
	})

	// 8. 初始化图表聚类规则
	_ = st.SaveChartScript(&model.ChartScriptRule{
		ID:          "chart_ceph_lat",
		Name:        "Ceph 时延聚类映射",
		FilePattern: `(?i).*iostat.*\.log$`,
		Enabled:     true,
	})

	// 9. 初始化配置对比模版
	_ = st.SaveConfigProfile(&model.ConfigDiffProfile{
		ID:          "prof_ceph_conf",
		Name:        "Ceph 主流配置基线",
		Description: "Ceph 配置基准",
		Enabled:     true,
	})

	// 10. 初始化组件分类
	_ = st.SaveCategory(&model.ComponentCategory{
		ID:            "cat_oceanstor",
		Name:          "OceanStor",
		Remark:        "华为 OceanStor 存储",
		DetectPattern: "*oceanstor*",
	})

	// 11. 初始化误报白名单规则
	_ = st.SaveAINoiseRules([]model.AINoiseRule{
		{
			ID:          "noise_benign_heartbeat",
			Pattern:     "heartbeat ping timeout harmless",
			MatchType:   "contains",
			Reason:      "已知非致命周期性心跳探测丢包",
			StorageType: "Ceph",
			Enabled:     true,
		},
	})

	// 12. 初始化领域术语词库
	_ = st.SaveAIGlossary([]model.AIGlossaryTerm{
		{
			Term:        "OSD",
			FullName:    "Object Storage Daemon",
			StorageType: "Ceph",
			Definition:  "Ceph 对象存储守护进程",
		},
	})

	// 13. 初始化系统全局大模型配置
	_ = server.aiSvc.UpdateConfig(model.AIConfig{
		Enabled:    true,
		Provider:   "ollama",
		BaseURL:    "http://10.0.0.10:11434/v1",
		Model:      "qwen2.5:72b",
		APIKey:     "sk-system-global-token-999",
		TimeoutSec: 180,
	})

	cleanup := func() {
		st.Close()
		os.RemoveAll(tmpDir)
	}

	return server, st, adminToken, cleanup
}

// TestFullConfigBackup_ExportAndDataIntegrity 测试全量非默认配置的导出完整性 (13 项模块全部覆盖)
func TestFullConfigBackup_ExportAndDataIntegrity(t *testing.T) {
	server, _, adminToken, cleanup := setupFullConfigTestServer(t)
	defer cleanup()

	password := "MasterBackup@2026"

	// 1. 发起全量配置导出请求 (POST /api/system/config/export?mode=encrypted)
	postBody, _ := json.Marshal(map[string]string{
		"mode":     "encrypted",
		"scope":    "full",
		"password": password,
	})
	req := httptest.NewRequest(http.MethodPost, "/api/system/config/export", bytes.NewReader(postBody))
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	server.handleExportUsers(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("export full config failed: %d, body: %s", w.Code, w.Body.String())
	}

	disp := w.Header().Get("Content-Disposition")
	if !strings.Contains(disp, "config-backup-encrypted-") {
		t.Errorf("unexpected Content-Disposition: %s", disp)
	}

	var envelope EncryptedBackupEnvelope
	if err := json.NewDecoder(w.Body).Decode(&envelope); err != nil {
		t.Fatalf("failed to decode encrypted backup envelope: %v", err)
	}

	if envelope.Magic != BackupMagicConfig {
		t.Errorf("envelope magic mismatch: got %s, want %s", envelope.Magic, BackupMagicConfig)
	}

	// 2. 解密信封
	plainBytes, err := DecryptBackupPayload(&envelope, password)
	if err != nil {
		t.Fatalf("failed to decrypt full config envelope: %v", err)
	}

	var pkg model.FullConfigBackupPackage
	if err := json.Unmarshal(plainBytes, &pkg); err != nil {
		t.Fatalf("failed to unmarshal FullConfigBackupPackage: %v", err)
	}

	// 3. 校验各项模块数据完整性
	if pkg.Summary.Users < 2 {
		t.Errorf("expected at least 2 users, got %d", pkg.Summary.Users)
	}
	if pkg.Summary.APITokens < 1 {
		t.Errorf("expected at least 1 api token, got %d", pkg.Summary.APITokens)
	}
	if pkg.Summary.Rules < 1 {
		t.Errorf("expected at least 1 rule, got %d", pkg.Summary.Rules)
	}
	if pkg.Summary.Tools < 1 {
		t.Errorf("expected at least 1 tool, got %d", pkg.Summary.Tools)
	}
	if pkg.Summary.PreprocessRules < 1 {
		t.Errorf("expected at least 1 preprocess rule, got %d", pkg.Summary.PreprocessRules)
	}
	if pkg.Summary.ExtractScripts < 1 {
		t.Errorf("expected at least 1 extract script, got %d", pkg.Summary.ExtractScripts)
	}
	if pkg.Summary.ChartScripts < 1 {
		t.Errorf("expected at least 1 chart script, got %d", pkg.Summary.ChartScripts)
	}
	if pkg.Summary.ConfigProfiles < 1 {
		t.Errorf("expected at least 1 config profile, got %d", pkg.Summary.ConfigProfiles)
	}
	if pkg.Summary.Categories < 1 {
		t.Errorf("expected at least 1 category, got %d", pkg.Summary.Categories)
	}
	if pkg.Summary.NoiseRules < 1 {
		t.Errorf("expected at least 1 noise rule, got %d", pkg.Summary.NoiseRules)
	}
	if pkg.Summary.GlossaryTerms < 1 {
		t.Errorf("expected at least 1 glossary term, got %d", pkg.Summary.GlossaryTerms)
	}
	if !pkg.Summary.SystemAI {
		t.Errorf("expected SystemAI=true")
	}

	// 4. 核心工具程序自包含文件校验
	foundTool := false
	for _, tItem := range pkg.Configurations.Tools {
		if tItem.Metadata.ID == "tool_disk_diag" {
			foundTool = true
			if tItem.FileData == "" {
				t.Errorf("tool_disk_diag FileData should not be empty")
			}
		}
	}
	if !foundTool {
		t.Errorf("tool_disk_diag not found in backup tools")
	}
}

// TestFullConfigBackup_RoundTripDisasterRecovery 端到端灾难恢复闭环测试 (全量导出 -> 数据与工具实体清空 -> 导入还原验证)
func TestFullConfigBackup_RoundTripDisasterRecovery(t *testing.T) {
	server, st, adminToken, cleanup := setupFullConfigTestServer(t)
	defer cleanup()

	password := "DisasterRecovery@888"

	// 1. 导出全量加密备份
	postBody, _ := json.Marshal(map[string]string{
		"mode":     "encrypted",
		"scope":    "full",
		"password": password,
	})
	reqExp := httptest.NewRequest(http.MethodPost, "/api/system/config/export", bytes.NewReader(postBody))
	reqExp.Header.Set("Authorization", "Bearer "+adminToken)
	wExp := httptest.NewRecorder()
	server.handleExportUsers(wExp, reqExp)
	if wExp.Code != http.StatusOK {
		t.Fatalf("export failed: %d", wExp.Code)
	}
	backupRaw := wExp.Body.Bytes()

	// 2. 模拟灾难清空或人为误删
	_ = st.DeleteUser("storage_dev")
	_ = st.DeleteUserAIConfig("storage_dev")
	_ = st.DeleteRule("rule_custom_osd_down")
	_ = st.DeleteTool("tool_disk_diag")
	_ = st.DeletePreprocessRule("prep_mask_secret")
	_ = st.DeleteExtractScript("ext_nested_tar")
	_ = st.DeleteConfigProfile("prof_ceph_conf")
	_ = st.DeleteCategory("cat_oceanstor")
	_ = st.SaveAINoiseRules(nil)
	_ = st.SaveAIGlossary(nil)

	// 删除磁盘上的工具程序文件
	toolsDir := model.GetToolsBinDir(server.cfg.DataDir)
	toolPath := filepath.Join(toolsDir, "storage-diag.sh")
	_ = os.Remove(toolPath)
	if _, err := os.Stat(toolPath); !os.IsNotExist(err) {
		t.Fatalf("tool file should be deleted")
	}

	// 3. 执行导入还原 (/api/system/config/import)
	bodyBuf := &bytes.Buffer{}
	mw := multipart.NewWriter(bodyBuf)
	part, _ := mw.CreateFormFile("file", "config-backup.json")
	_, _ = part.Write(backupRaw)
	_ = mw.WriteField("password", password)
	_ = mw.Close()

	reqImp := httptest.NewRequest(http.MethodPost, "/api/system/config/import", bodyBuf)
	reqImp.Header.Set("Content-Type", mw.FormDataContentType())
	reqImp.Header.Set("Authorization", "Bearer "+adminToken)
	wImp := httptest.NewRecorder()
	server.handleImportUsers(wImp, reqImp)

	if wImp.Code != http.StatusOK {
		t.Fatalf("import failed: %d: %s", wImp.Code, wImp.Body.String())
	}

	var res map[string]interface{}
	if err := json.Unmarshal(wImp.Body.Bytes(), &res); err != nil {
		t.Fatalf("failed to decode import response: %v", err)
	}
	if res["status"] != "ok" {
		t.Fatalf("expected status=ok, got: %v", res)
	}

	// 4. 验证用户及密码登录
	restoredUser, err := st.GetUserByUsername("storage_dev")
	if err != nil {
		t.Fatalf("failed to restore user storage_dev: %v", err)
	}
	if err := bcrypt.CompareHashAndPassword([]byte(restoredUser.PasswordHash), []byte("developer123")); err != nil {
		t.Errorf("restored user password hash mismatch: %v", err)
	}

	// 5. 验证工具程序元数据及磁盘实体文件重建与权限
	restoredTool, err := st.GetTool("tool_disk_diag")
	if err != nil || restoredTool == nil {
		t.Fatalf("failed to restore tool metadata: %v", err)
	}
	fileInfo, err := os.Stat(toolPath)
	if err != nil {
		t.Fatalf("tool binary file not restored on disk: %v", err)
	}
	// 验证可执行权限
	if fileInfo.Mode().Perm()&0111 == 0 {
		t.Errorf("restored tool file is not executable: %v", fileInfo.Mode().Perm())
	}
	toolContent, _ := os.ReadFile(toolPath)
	if !strings.Contains(string(toolContent), "Diagnosing storage disks") {
		t.Errorf("restored tool file content corrupted: %s", string(toolContent))
	}

	// 6. 验证规则库已复原
	restoredRule, err := st.GetRule("rule_custom_osd_down")
	if err != nil || restoredRule == nil {
		t.Errorf("failed to restore custom rule: %v", err)
	}

	// 7. 验证预处理规则已复原
	restoredPrep, err := st.GetPreprocessRule("prep_mask_secret")
	if err != nil || restoredPrep == nil {
		t.Errorf("failed to restore preprocess rule: %v", err)
	}

	// 8. 验证解压脚本已复原
	restoredExt, err := st.GetExtractScript("ext_nested_tar")
	if err != nil || restoredExt == nil {
		t.Errorf("failed to restore extract script: %v", err)
	}

	// 9. 验证误报白名单与 AI 词库已复原
	noises, _ := st.GetAINoiseRules()
	if len(noises) == 0 || noises[0].ID != "noise_benign_heartbeat" {
		t.Errorf("noise rules not restored: %+v", noises)
	}
	glossary, _ := st.GetAIGlossary()
	if len(glossary) == 0 || glossary[0].Term != "OSD" {
		t.Errorf("glossary not restored: %+v", glossary)
	}
}

// TestFullConfigBackup_MaskedMode 测试全量脱敏导出下密码哈希与 API Key 得到彻底防护
func TestFullConfigBackup_MaskedMode(t *testing.T) {
	server, _, adminToken, cleanup := setupFullConfigTestServer(t)
	defer cleanup()

	req := httptest.NewRequest(http.MethodGet, "/api/system/config/export?mode=masked&scope=full", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	server.handleExportUsers(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("masked full export failed: %d, body: %s", w.Code, w.Body.String())
	}

	disp := w.Header().Get("Content-Disposition")
	if !strings.Contains(disp, "config-backup-masked-") {
		t.Errorf("unexpected Content-Disposition: %s", disp)
	}

	var pkg model.FullConfigBackupPackage
	if err := json.Unmarshal(w.Body.Bytes(), &pkg); err != nil {
		t.Fatalf("failed to decode masked full config JSON: %v", err)
	}

	// 1. 验证所有用户 password_hash 为空
	for _, u := range pkg.Configurations.Users {
		if u.PasswordHash != "" {
			t.Errorf("user %s password_hash should be empty in masked export, got: %s", u.Username, u.PasswordHash)
		}
		if u.Username == "storage_dev" && u.AIConfig != nil {
			if !strings.Contains(u.AIConfig.APIKey, "****") {
				t.Errorf("user storage_dev AIConfig APIKey must be masked, got: %s", u.AIConfig.APIKey)
			}
		}
	}

	// 2. 验证系统全局 AI 配置 APIKey 同样掩码
	if pkg.Configurations.SystemAI != nil {
		if !strings.Contains(pkg.Configurations.SystemAI.APIKey, "****") {
			t.Errorf("SystemAI APIKey must be masked in masked export, got: %s", pkg.Configurations.SystemAI.APIKey)
		}
	}
}

func TestFullConfigBackup_CompleteCoverageAndSafetyGuards(t *testing.T) {
	server, st, _, cleanup := setupFullConfigTestServer(t)
	defer cleanup()

	// Seed P0/P1 configs and secrets on source server.
	if err := st.SaveRetentionConfig(&model.RetentionConfig{
		RetentionDays:             90,
		HighWatermarkPercent:      80,
		EmergencyWatermarkPercent: 90,
		TargetWatermarkPercent:    70,
		AutoCleanEnabled:          true,
		ExemptTags:                []string{"keep-forever", "sev1"},
		DefaultMergePrefixes:      []string{"node-a"},
	}); err != nil {
		t.Fatalf("SaveRetentionConfig failed: %v", err)
	}
	if err := st.SaveClientConfigTemplate(json.RawMessage(`{"heartbeat_sec":15,"max_tasks":4}`)); err != nil {
		t.Fatalf("SaveClientConfigTemplate failed: %v", err)
	}
	if err := st.SaveInboxPreferences(model.InboxPreferences{
		Username:             "storage_dev",
		IncludeStageHandoffs: true,
	}); err != nil {
		t.Fatalf("SaveInboxPreferences failed: %v", err)
	}
	if err := st.SaveAPIToken(&model.APIToken{
		ID:        "tok_backup_1",
		Name:      "ci-token",
		TokenHash: "sha256_real_token_hash_value",
		Status:    "active",
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveAPIToken failed: %v", err)
	}
	if err := st.SaveAutopilot(model.Autopilot{
		ID:            "ap_backup_1",
		Name:          "nightly",
		Enabled:       true,
		WebhookSecret: "whsec_real_secret_value",
	}); err != nil {
		t.Fatalf("SaveAutopilot failed: %v", err)
	}
	if err := st.SaveChatGatewayConfig(&model.ChatGatewayConfig{
		Enabled:      true,
		Secret:       "gw_real_shared_secret_value",
		PublicWebURL: "https://log.example.com",
	}); err != nil {
		t.Fatalf("SaveChatGatewayConfig failed: %v", err)
	}
	if err := st.SaveLogKBBundle(&model.LogKBBundleAsset{
		ID:        "kb_1",
		Name:      "ceph-kb",
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveLogKBBundle failed: %v", err)
	}
	if err := st.SaveSandboxImage(&model.SandboxImageRecord{
		ID:         "img_1",
		Filename:   "diag-sandbox.tar",
		RepoTag:    "diag-sandbox:v1",
		IsDefault:  true,
		UploadedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveSandboxImage failed: %v", err)
	}
	if err := st.SaveEmbeddingModel(&model.EmbeddingModelAsset{
		ID:        "emb_1",
		Name:      "bge-m3",
		CreatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveEmbeddingModel failed: %v", err)
	}
	if err := st.SaveTEIDeployment(&model.TEIDeployment{
		ID:        "tei_1",
		Status:    "ready",
		UpdatedAt: time.Now().UTC(),
	}); err != nil {
		t.Fatalf("SaveTEIDeployment failed: %v", err)
	}
	if err := st.SaveDiagnosisRuntime(model.DiagnosisRuntime{
		ID:                  "rt_1",
		Name:                "host-agent-1",
		Group:               "default",
		Approved:            true,
		Online:              true,
		TokenHash:           "rt_real_token_hash",
		ApprovedToken:       "rt_real_approved_token",
		RegistrationKeyHash: "rt_real_reg_key_hash",
	}); err != nil {
		t.Fatalf("SaveDiagnosisRuntime failed: %v", err)
	}
	if err := st.SaveHAConfig(&config.HAConfig{
		HAMode:    "active-standby",
		PeerURL:   "http://10.0.0.2:8080",
		GatewayIP: "10.0.0.1",
	}); err != nil {
		t.Fatalf("SaveHAConfig failed: %v", err)
	}
	if err := st.SaveAINoiseProposals([]model.AINoiseProposal{{
		ID: "prop_1",
	}}); err != nil {
		t.Fatalf("SaveAINoiseProposals failed: %v", err)
	}
	diagCfg, err := st.GetDiagnosisConfig()
	if err != nil {
		t.Fatalf("GetDiagnosisConfig failed: %v", err)
	}
	diagCfg.GlobalMaxRunningJobs = 12
	soloReporterID := ""
	if len(diagCfg.Agents) > 0 {
		soloReporterID = diagCfg.Agents[0].ID
	}
	diagCfg.ReportPolicy = &model.ReportOutputPolicy{
		StyleInstructions:   "简洁直接、先结论后证据",
		SoloReportTemplate:  "## 结论摘要\n## 关键证据",
		SquadLeaderTemplate: "## 根因与因果链",
		SummaryGuidance:     "150~300 字",
		SummaryMaxChars:     360,
		SoloDelivery: &model.ReportDeliveryPolicy{
			Enabled:         soloReporterID != "",
			ReporterAgentID: soloReporterID,
			Formats:         []string{"docx", "md"},
			IMDeliveryMode:  model.IMDeliveryFileAttachment,
			MaxIMFileSizeMB: 15,
		},
		SquadDelivery: &model.ReportDeliveryPolicy{
			Enabled:         true,
			ReporterAgentID: "missing-reporter-agent",
			Formats:         []string{"html"},
		},
	}
	if len(diagCfg.Agents) > 0 {
		diagCfg.Agents[0].ReportTemplate = "## 专家定制模板"
		diagCfg.Squads = append(diagCfg.Squads, model.AgentSquad{
			ID:                 "sq-backup-rep",
			Name:               "Backup Reporter Squad",
			MemberIDs:          []string{diagCfg.Agents[0].ID},
			LeaderAgentID:      diagCfg.Agents[0].ID,
			ReportDeliveryMode: model.SquadReportDeliveryCustom,
			ReportDelivery: &model.ReportDeliveryPolicy{
				Enabled:         true,
				ReporterAgentID: diagCfg.Agents[0].ID,
				Formats:         []string{"docx", "html"},
			},
		})
	}
	diagCfg.Skills = []model.DiagnosisSkill{{
		ID:          "skill-net-drop",
		Name:        "net-drop",
		Description: "check packet drops",
		Content:     "run ethtool -S",
		Status:      "published",
	}}
	if err := st.SaveDiagnosisConfig(diagCfg); err != nil {
		t.Fatalf("SaveDiagnosisConfig failed: %v", err)
	}
	// Create a second revision for the skill.
	diagCfg2, _ := st.GetDiagnosisConfig()
	diagCfg2.Skills[0].Content = "run ethtool -S and tc -s qdisc"
	if err := st.SaveDiagnosisConfig(diagCfg2); err != nil {
		t.Fatalf("SaveDiagnosisConfig v2 failed: %v", err)
	}

	// 1. Masked export must omit runtime credentials and still include all P0/P1 configs.
	maskedPkg, err := server.collectFullConfigurations("masked", "admin")
	if err != nil {
		t.Fatalf("collectFullConfigurations(masked) failed: %v", err)
	}
	if !maskedPkg.Summary.RetentionConfig || !maskedPkg.Summary.ClientConfigTemplate || !maskedPkg.Summary.HAConfig {
		t.Fatalf("expected P0/P1 flags set in summary: %+v", maskedPkg.Summary)
	}
	if maskedPkg.Summary.InboxPrefs != 1 || maskedPkg.Summary.SkillRevisions < 2 ||
		maskedPkg.Summary.LogKBBundles != 1 || maskedPkg.Summary.SandboxImages != 1 ||
		maskedPkg.Summary.EmbeddingModels != 1 || maskedPkg.Summary.TEIDeployments != 1 ||
		maskedPkg.Summary.DiagnosisRuntimes != 1 {
		t.Fatalf("unexpected P0/P1 counts in summary: %+v", maskedPkg.Summary)
	}
	if maskedPkg.Configurations.DiagnosisRuntimes[0].ApprovedToken != "" ||
		maskedPkg.Configurations.DiagnosisRuntimes[0].TokenHash != "" {
		t.Fatalf("masked export must omit runtime credentials: %+v", maskedPkg.Configurations.DiagnosisRuntimes[0])
	}

	// 2. Re-importing masked export onto the same server must NOT clobber real secrets.
	origSysAI := server.aiSvc.GetConfig()
	origUserAI, _ := st.GetUserAIConfig("storage_dev")
	resMasked, err := server.applyFullConfigurations(maskedPkg)
	if err != nil {
		t.Fatalf("applyFullConfigurations(masked) failed: %v", err)
	}
	if got := server.aiSvc.GetConfig().APIKey; got != origSysAI.APIKey {
		t.Fatalf("masked import overwrote SystemAI APIKey: got %q want %q", got, origSysAI.APIKey)
	}
	if gotUserAI, _ := st.GetUserAIConfig("storage_dev"); gotUserAI == nil || gotUserAI.APIKey != origUserAI.APIKey {
		t.Fatalf("masked import overwrote user AIConfig APIKey: got %+v want %q", gotUserAI, origUserAI.APIKey)
	}
	if gotToks, _ := st.ListAPITokens(); len(gotToks) == 0 || gotToks[0].TokenHash != "sha256_real_token_hash_value" {
		t.Fatalf("masked import overwrote APIToken hash: %+v", gotToks)
	}
	if gotGW, _ := st.GetChatGatewayConfig(); gotGW == nil || gotGW.Secret != "gw_real_shared_secret_value" {
		t.Fatalf("masked import overwrote ChatGateway secret: %+v", gotGW)
	}
	if gotAPs, _ := st.ListAutopilots(); len(gotAPs) == 0 || gotAPs[0].WebhookSecret != "whsec_real_secret_value" {
		t.Fatalf("masked import overwrote Autopilot webhook secret: %+v", gotAPs)
	}
	if gotRT, _ := st.GetDiagnosisRuntime("rt_1"); gotRT.TokenHash != "rt_real_token_hash" || gotRT.ApprovedToken != "rt_real_approved_token" {
		t.Fatalf("masked import overwrote runtime credentials: %+v", gotRT)
	}
	summaryMap := resMasked["summary"].(map[string]int)
	if summaryMap["system_ai"] != 1 || summaryMap["diagnosis_config"] != 1 || summaryMap["noise_proposals"] != 1 ||
		summaryMap["retention_config"] != 1 || summaryMap["client_config_template"] != 1 || summaryMap["inbox_prefs"] != 1 {
		t.Fatalf("missing expected keys in restored summary: %+v", summaryMap)
	}

	// 3. Encrypted export restores cleanly onto a fresh server even with mismatched DiagnosisConfig.Revision.
	encPkg, err := server.collectFullConfigurations("encrypted", "admin")
	if err != nil {
		t.Fatalf("collectFullConfigurations(encrypted) failed: %v", err)
	}
	targetServer, targetStore, _, targetCleanup := setupFullConfigTestServer(t)
	defer targetCleanup()

	// Bump target Revision so it differs from encPkg.Configurations.DiagnosisConfig.Revision.
	targetDiag, _ := targetStore.GetDiagnosisConfig()
	targetDiag.GlobalMaxRunningJobs = 1
	for i := 0; i < 4; i++ {
		if err := targetStore.SaveDiagnosisConfig(targetDiag); err != nil {
			t.Fatalf("bump target revision %d failed: %v", i, err)
		}
		targetDiag, _ = targetStore.GetDiagnosisConfig()
	}

	// Default restore skips HAConfig.
	resDefault, err := targetServer.applyFullConfigurations(encPkg)
	if err != nil {
		t.Fatalf("applyFullConfigurations(encrypted) failed: %v", err)
	}
	if warns, _ := resDefault["warnings"].([]string); len(warns) == 0 {
		t.Fatalf("expected warning explaining ha_config was skipped by default")
	}
	if gotHA, _ := targetStore.GetHAConfig(); gotHA != nil {
		t.Fatalf("expected ha_config skipped by default on restore, got %+v", gotHA)
	}

	// Verify DiagnosisConfig restored despite Revision mismatch.
	restoredDiag, err := targetStore.GetDiagnosisConfig()
	if err != nil || restoredDiag.GlobalMaxRunningJobs != 12 {
		t.Fatalf("DiagnosisConfig failed to restore across revision mismatch: err=%v got=%+v", err, restoredDiag)
	}
	if restoredDiag.ReportPolicy == nil || restoredDiag.ReportPolicy.SummaryMaxChars != 360 || restoredDiag.ReportPolicy.SoloReportTemplate != "## 结论摘要\n## 关键证据" {
		t.Fatalf("ReportPolicy failed to restore: %+v", restoredDiag.ReportPolicy)
	}
	if restoredDiag.ReportPolicy.SquadDelivery == nil || restoredDiag.ReportPolicy.SquadDelivery.Enabled {
		t.Fatalf("expected dangling SquadDelivery.ReporterAgentID to be auto-disabled on restore, got %+v", restoredDiag.ReportPolicy.SquadDelivery)
	}
	if len(diagCfg.Agents) > 0 {
		if restoredDiag.ReportPolicy.SoloDelivery == nil || !restoredDiag.ReportPolicy.SoloDelivery.Enabled || restoredDiag.ReportPolicy.SoloDelivery.IMDeliveryMode != model.IMDeliveryFileAttachment {
			t.Fatalf("SoloDelivery failed to restore: %+v", restoredDiag.ReportPolicy.SoloDelivery)
		}
		foundSq := false
		for _, sq := range restoredDiag.Squads {
			if sq.ID == "sq-backup-rep" && sq.ReportDeliveryMode == model.SquadReportDeliveryCustom && sq.ReportDelivery != nil && sq.ReportDelivery.Enabled {
				foundSq = true
			}
		}
		if !foundSq {
			t.Fatalf("AgentSquad ReportDelivery failed to restore: %+v", restoredDiag.Squads)
		}
	}
	if len(restoredDiag.Agents) > 0 && len(diagCfg.Agents) > 0 && restoredDiag.Agents[0].ReportTemplate != "## 专家定制模板" {
		t.Fatalf("Agent ReportTemplate failed to restore: %+v", restoredDiag.Agents[0])
	}
	if revs, err := targetStore.ListAllSkillRevisions(); err != nil || len(revs) < 2 {
		t.Fatalf("SkillRevisions failed to restore: err=%v count=%d", err, len(revs))
	}
	if ret, err := targetStore.GetRetentionConfig(); err != nil || ret.RetentionDays != 90 || len(ret.ExemptTags) != 2 {
		t.Fatalf("RetentionConfig failed to restore: err=%v got=%+v", err, ret)
	}
	if tpl, err := targetStore.GetClientConfigTemplate(); err != nil || !strings.Contains(string(tpl), "heartbeat_sec") {
		t.Fatalf("ClientConfigTemplate failed to restore: err=%v got=%s", err, string(tpl))
	}
	if prefs, err := targetStore.GetInboxPreferences("storage_dev"); err != nil || !prefs.IncludeStageHandoffs {
		t.Fatalf("InboxPreferences failed to restore: err=%v got=%+v", err, prefs)
	}
	if gotKB, err := targetStore.GetLogKBBundle("kb_1"); err != nil || gotKB == nil {
		t.Fatalf("LogKBBundle failed to restore: err=%v got=%+v", err, gotKB)
	}
	if gotImg, err := targetStore.GetSandboxImage("img_1"); err != nil || !gotImg.IsDefault {
		t.Fatalf("SandboxImage failed to restore: err=%v got=%+v", err, gotImg)
	}
	if gotEmb, err := targetStore.GetEmbeddingModel("emb_1"); err != nil || gotEmb == nil {
		t.Fatalf("EmbeddingModel failed to restore: err=%v got=%+v", err, gotEmb)
	}
	if gotTEI, err := targetStore.GetTEIDeployment("tei_1"); err != nil || gotTEI == nil {
		t.Fatalf("TEIDeployment failed to restore: err=%v got=%+v", err, gotTEI)
	}
	if gotRT, err := targetStore.GetDiagnosisRuntime("rt_1"); err != nil || gotRT.Online || gotRT.TokenHash != "rt_real_token_hash" || gotRT.ApprovedToken != "rt_real_approved_token" {
		t.Fatalf("DiagnosisRuntime failed to restore with credentials and Online=false: err=%v got=%+v", err, gotRT)
	}

	// Explicit ApplyHAConfig: true restores ha_config.
	if _, err := targetServer.applyFullConfigurations(encPkg, configRestoreOptions{ApplyHAConfig: true}); err != nil {
		t.Fatalf("applyFullConfigurations(ApplyHAConfig=true) failed: %v", err)
	}
	if gotHA, err := targetStore.GetHAConfig(); err != nil || gotHA == nil || gotHA.PeerURL != "http://10.0.0.2:8080" {
		t.Fatalf("expected ha_config restored when ApplyHAConfig=true, err=%v got=%+v", err, gotHA)
	}
}
