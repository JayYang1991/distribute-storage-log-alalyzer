package manager

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

const fullConfigBackupVersion = 2

type configRestoreOptions struct {
	ApplyHAConfig bool
}

func isMaskedBackupSecret(val string) bool {
	s := strings.TrimSpace(val)
	return s == "" || strings.Contains(s, "****") || strings.Contains(s, "••••")
}

func mergeAIConfigSecrets(incoming, existing *model.AIConfig) *model.AIConfig {
	if incoming == nil {
		return nil
	}
	merged := *incoming
	if len(incoming.Models) > 0 {
		merged.Models = make([]model.AIModelProfile, len(incoming.Models))
		copy(merged.Models, incoming.Models)
	}
	if existing != nil {
		if isMaskedBackupSecret(merged.APIKey) && existing.APIKey != "" {
			merged.APIKey = existing.APIKey
		}
		if len(merged.Models) > 0 {
			merged.Models = unmaskProfiles(merged.Models, existing.Models, existing.APIKey)
		}
	}
	return &merged
}

func countBackupSummaryItems(s model.ConfigBackupSummary) int {
	total := s.Users + s.APITokens + s.Rules + s.Tools +
		s.PreprocessRules + s.ExtractScripts + s.ChartScripts +
		s.VersionRules + s.ConfigProfiles + s.Categories +
		s.NoiseRules + s.NoiseProposals + s.GlossaryTerms +
		s.Autopilots + s.SquadTemplates + s.InboxPrefs +
		s.SkillRevisions + s.LogKBBundles + s.SandboxImages +
		s.EmbeddingModels + s.TEIDeployments + s.DiagnosisRuntimes
	if s.SystemAI {
		total++
	}
	if s.DiagnosisConfig {
		total++
	}
	if s.ChatGateway {
		total++
	}
	if s.RetentionConfig {
		total++
	}
	if s.ClientConfigTemplate {
		total++
	}
	if s.HAConfig {
		total++
	}
	return total
}

// collectFullConfigurations 收集全量非默认系统配置 (v2)
func (s *Server) collectFullConfigurations(mode string, operator string) (*model.FullConfigBackupPackage, error) {
	pkg := &model.FullConfigBackupPackage{
		Version:    fullConfigBackupVersion,
		AppVersion: config.DisplayVersion(),
		BackupType: "full_system_config",
		Scope:      "full",
		ExportedAt: time.Now().UTC(),
		ExportedBy: operator,
	}

	// 1. 用户与专属 AI 配置
	if users, err := s.store.ListUsers(); err == nil {
		for _, u := range users {
			item := model.UserExportItem{
				Username:        u.Username,
				Role:            u.Role,
				SpaceQuotaBytes: u.SpaceQuotaBytes,
				Status:          u.Status,
				DisplayName:     u.DisplayName,
				Email:           u.Email,
				Remark:          u.Remark,
				Permissions:     u.Permissions,
				CreatedAt:       u.CreatedAt,
				UpdatedAt:       u.UpdatedAt,
			}
			if aiCfg, err := s.store.GetUserAIConfig(u.Username); err == nil && aiCfg != nil {
				cloned := *aiCfg
				if len(aiCfg.Models) > 0 {
					cloned.Models = make([]model.AIModelProfile, len(aiCfg.Models))
					copy(cloned.Models, aiCfg.Models)
				}
				item.AIConfig = &cloned
			}

			if mode == "encrypted" {
				item.PasswordHash = u.PasswordHash
			} else {
				item.PasswordHash = ""
				if item.AIConfig != nil {
					item.AIConfig.APIKey = maskAPIKey(item.AIConfig.APIKey)
					for i := range item.AIConfig.Models {
						item.AIConfig.Models[i].APIKey = maskAPIKey(item.AIConfig.Models[i].APIKey)
					}
				}
			}
			pkg.Configurations.Users = append(pkg.Configurations.Users, item)
		}
		pkg.Summary.Users = len(pkg.Configurations.Users)
	}

	// 2. 自动化 API Token 凭证
	if tokens, err := s.store.ListAPITokens(); err == nil {
		for _, tok := range tokens {
			cloned := *tok
			if mode == "masked" {
				cloned.TokenHash = ""
			}
			pkg.Configurations.APITokens = append(pkg.Configurations.APITokens, &cloned)
		}
		pkg.Summary.APITokens = len(pkg.Configurations.APITokens)
	}

	// 3. 故障规则
	if rulesList, err := s.store.ListRules(); err == nil {
		pkg.Configurations.Rules = rulesList
		pkg.Summary.Rules = len(rulesList)
	}

	// 4. 工具程序 (元数据 + 自包含二进制/脚本文件)
	if toolsList, err := s.store.ListTools(); err == nil {
		toolsDir := model.GetToolsBinDir(s.cfg.DataDir)
		for _, t := range toolsList {
			item := model.ToolBackupItem{Metadata: *t}
			toolPath := filepath.Join(toolsDir, t.FileName)
			if info, err := os.Stat(toolPath); err == nil && !info.IsDir() {
				if b, err := os.ReadFile(toolPath); err == nil {
					item.FileData = base64.StdEncoding.EncodeToString(b)
				}
			}
			pkg.Configurations.Tools = append(pkg.Configurations.Tools, item)
		}
		pkg.Summary.Tools = len(pkg.Configurations.Tools)
	}

	// 5. 文本清洗预处理规则
	if prepList, err := s.store.ListPreprocessRules(); err == nil {
		pkg.Configurations.PreprocessRules = prepList
		pkg.Summary.PreprocessRules = len(prepList)
	}

	// 6. 定制解压脚本
	if extList, err := s.store.ListExtractScripts(); err == nil {
		pkg.Configurations.ExtractScripts = extList
		pkg.Summary.ExtractScripts = len(extList)
	}

	// 7. 图表聚类与量纲规则
	if chartList, err := s.store.ListChartScripts(); err == nil {
		pkg.Configurations.ChartScripts = chartList
		pkg.Summary.ChartScripts = len(chartList)
	}

	// 8. 配置文件对比基线模版
	if profList, err := s.store.ListConfigProfiles(); err == nil {
		pkg.Configurations.ConfigProfiles = profList
		pkg.Summary.ConfigProfiles = len(profList)
	}

	// 9. 组件分类
	if catList, err := s.store.ListCategories(); err == nil {
		pkg.Configurations.Categories = catList
		pkg.Summary.Categories = len(catList)
	}

	// 10. 误报白名单规则与提案
	if noiseRules, err := s.store.GetAINoiseRules(); err == nil {
		pkg.Configurations.NoiseRules = noiseRules
		pkg.Summary.NoiseRules = len(noiseRules)
	}
	if noiseProps, err := s.store.GetAINoiseProposals(); err == nil {
		pkg.Configurations.NoiseProposals = noiseProps
		pkg.Summary.NoiseProposals = len(noiseProps)
	}

	// 11. 领域术语词库 (Glossary)
	if glossary, err := s.store.GetAIGlossary(); err == nil && len(glossary) > 0 {
		pkg.Configurations.Glossary = glossary
		pkg.Summary.GlossaryTerms = len(glossary)
	}

	// 12. 系统全局大模型配置
	if s.aiSvc != nil {
		cfg := s.aiSvc.GetConfig()
		if cfg.IsConfigured() {
			cloned := cfg
			if mode == "masked" {
				cloned.APIKey = maskAPIKey(cloned.APIKey)
				for i := range cloned.Models {
					cloned.Models[i].APIKey = maskAPIKey(cloned.Models[i].APIKey)
				}
			}
			pkg.Configurations.SystemAI = &cloned
			pkg.Summary.SystemAI = true
		}
	}

	// 13. AI 专家协同诊断战队与智能体/技能配置
	if diagCfg, err := s.store.GetDiagnosisConfig(); err == nil {
		pkg.Configurations.DiagnosisConfig = &diagCfg
		pkg.Summary.DiagnosisConfig = true
	}

	// 14. 软件版本识别规则
	if verRules, err := s.store.ListVersionRules(); err == nil {
		pkg.Configurations.VersionRules = verRules
		pkg.Summary.VersionRules = len(verRules)
	}

	// 15. 自动化巡检策略 (Autopilots)
	if autopilots, err := s.store.ListAutopilots(); err == nil {
		for _, ap := range autopilots {
			cloned := ap
			if mode == "masked" && cloned.WebhookSecret != "" {
				cloned.WebhookSecret = maskChatGatewaySecret(cloned.WebhookSecret)
			}
			pkg.Configurations.Autopilots = append(pkg.Configurations.Autopilots, cloned)
		}
		pkg.Summary.Autopilots = len(pkg.Configurations.Autopilots)
	}

	// 16. 小队规划模板
	if templates, err := s.store.ListSquadTemplates(); err == nil {
		pkg.Configurations.SquadTemplates = templates
		pkg.Summary.SquadTemplates = len(templates)
	}

	// 17. IM 聊天网关配置
	if gwCfg, err := s.store.GetChatGatewayConfig(); err == nil && gwCfg != nil {
		cloned := *gwCfg
		if mode == "masked" && cloned.Secret != "" {
			cloned.Secret = maskChatGatewaySecret(cloned.Secret)
		}
		pkg.Configurations.ChatGateway = &cloned
		pkg.Summary.ChatGateway = true
	}

	// 18. 日志生命周期与磁盘水位策略 (retention_config)
	if retCfg, err := s.store.GetRetentionConfig(); err == nil && retCfg != nil {
		cloned := *retCfg
		pkg.Configurations.RetentionConfig = &cloned
		pkg.Summary.RetentionConfig = true
	}

	// 19. 客户端默认配置模板 (client_config_template)
	if tpl, err := s.store.GetClientConfigTemplate(); err == nil && len(strings.TrimSpace(string(tpl))) > 0 {
		pkg.Configurations.ClientConfigTemplate = tpl
		pkg.Summary.ClientConfigTemplate = true
	}

	// 20. 用户收件箱偏好 (diagnosis_inbox_prefs_v1)
	if prefs, err := s.store.ListInboxPreferences(); err == nil && len(prefs) > 0 {
		pkg.Configurations.InboxPrefs = prefs
		pkg.Summary.InboxPrefs = len(prefs)
	}

	// 21. 诊断技能历史修订 (diagnosis_skill_revisions_v1)
	if revs, err := s.store.ListAllSkillRevisions(); err == nil && len(revs) > 0 {
		pkg.Configurations.SkillRevisions = revs
		pkg.Summary.SkillRevisions = len(revs)
	}

	// 22. LogKB 知识库包元数据 (logkb_bundles)
	if bundles, err := s.store.ListLogKBBundles(); err == nil && len(bundles) > 0 {
		pkg.Configurations.LogKBBundles = bundles
		pkg.Summary.LogKBBundles = len(bundles)
	}

	// 23. 沙箱镜像元数据 (sandbox_images)
	if images, err := s.store.ListSandboxImages(); err == nil && len(images) > 0 {
		pkg.Configurations.SandboxImages = images
		pkg.Summary.SandboxImages = len(images)
	}

	// 24. Embedding 模型资产与 TEI 部署配置
	if models, err := s.store.ListEmbeddingModels(); err == nil && len(models) > 0 {
		pkg.Configurations.EmbeddingModels = models
		pkg.Summary.EmbeddingModels = len(models)
	}
	if deps, err := s.store.ListTEIDeployments(); err == nil && len(deps) > 0 {
		pkg.Configurations.TEIDeployments = deps
		pkg.Summary.TEIDeployments = len(deps)
	}

	// 25. 已注册 Agent 客户端 (runtime:*)
	if runtimes, err := s.store.ListDiagnosisRuntimes(); err == nil && len(runtimes) > 0 {
		for _, rt := range runtimes {
			item := model.DiagnosisRuntimeBackupItem{Runtime: rt}
			if mode == "encrypted" {
				item.TokenHash = rt.TokenHash
				item.ApprovedToken = rt.ApprovedToken
				item.RegistrationKeyHash = rt.RegistrationKeyHash
			}
			pkg.Configurations.DiagnosisRuntimes = append(pkg.Configurations.DiagnosisRuntimes, item)
		}
		pkg.Summary.DiagnosisRuntimes = len(pkg.Configurations.DiagnosisRuntimes)
	}

	// 26. 高可用网络配置 (ha_config，导出时保留；跨机还原时默认跳过，需显式 apply_ha_config=true)
	if haCfg, err := s.store.GetHAConfig(); err == nil && haCfg != nil {
		if raw, mErr := json.Marshal(haCfg); mErr == nil && len(raw) > 0 {
			pkg.Configurations.HAConfig = raw
			pkg.Summary.HAConfig = true
		}
	}

	return pkg, nil
}

func summarizeFullConfigurations(pkg *model.FullConfigBackupPackage) map[string]int {
	if pkg == nil {
		return map[string]int{}
	}
	c := pkg.Configurations
	boolInt := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	return map[string]int{
		"users":                  len(c.Users),
		"api_tokens":             len(c.APITokens),
		"rules":                  len(c.Rules),
		"tools":                  len(c.Tools),
		"preprocess_rules":       len(c.PreprocessRules),
		"extract_scripts":        len(c.ExtractScripts),
		"chart_scripts":          len(c.ChartScripts),
		"version_rules":          len(c.VersionRules),
		"config_profiles":        len(c.ConfigProfiles),
		"categories":             len(c.Categories),
		"noise_rules":            len(c.NoiseRules),
		"noise_proposals":        len(c.NoiseProposals),
		"glossary_terms":         len(c.Glossary),
		"autopilots":             len(c.Autopilots),
		"squad_templates":        len(c.SquadTemplates),
		"inbox_prefs":            len(c.InboxPrefs),
		"skill_revisions":        len(c.SkillRevisions),
		"logkb_bundles":          len(c.LogKBBundles),
		"sandbox_images":         len(c.SandboxImages),
		"embedding_models":       len(c.EmbeddingModels),
		"tei_deployments":        len(c.TEIDeployments),
		"diagnosis_runtimes":     len(c.DiagnosisRuntimes),
		"system_ai":              boolInt(c.SystemAI != nil && c.SystemAI.IsConfigured()),
		"diagnosis_config":       boolInt(c.DiagnosisConfig != nil),
		"chat_gateway":           boolInt(c.ChatGateway != nil),
		"retention_config":       boolInt(c.RetentionConfig != nil),
		"client_config_template": boolInt(len(strings.TrimSpace(string(c.ClientConfigTemplate))) > 0),
		"ha_config":              boolInt(c.HAConfig != nil),
	}
}

// applyFullConfigurations 恢复还原全量非默认系统配置 (严格要求 v2 格式，兼容新增可选字段)
func (s *Server) applyFullConfigurations(pkg *model.FullConfigBackupPackage, optsList ...configRestoreOptions) (map[string]interface{}, error) {
	if pkg == nil {
		return nil, fmt.Errorf("配置备份载荷为空")
	}
	if pkg.Version != fullConfigBackupVersion || pkg.BackupType != "full_system_config" {
		return nil, fmt.Errorf("不支持的备份包格式或版本 (当前仅支持 full_system_config v%d，实际 version=%d, backup_type=%q)", fullConfigBackupVersion, pkg.Version, pkg.BackupType)
	}

	var opts configRestoreOptions
	if len(optsList) > 0 {
		opts = optsList[0]
	}

	restoredStats := map[string]int{
		"users":                  0,
		"api_tokens":             0,
		"rules":                  0,
		"tools":                  0,
		"preprocess_rules":       0,
		"extract_scripts":        0,
		"chart_scripts":          0,
		"version_rules":          0,
		"config_profiles":        0,
		"categories":             0,
		"noise_rules":            0,
		"noise_proposals":        0,
		"glossary_terms":         0,
		"autopilots":             0,
		"squad_templates":        0,
		"inbox_prefs":            0,
		"skill_revisions":        0,
		"logkb_bundles":          0,
		"sandbox_images":         0,
		"embedding_models":       0,
		"tei_deployments":        0,
		"diagnosis_runtimes":     0,
		"system_ai":              0,
		"diagnosis_config":       0,
		"chat_gateway":           0,
		"retention_config":       0,
		"client_config_template": 0,
		"ha_config":              0,
	}

	var saveErrors []string
	var warnings []string
	recordErr := func(scope string, err error) {
		if err != nil {
			saveErrors = append(saveErrors, fmt.Sprintf("%s: %v", scope, err))
		}
	}

	// 1. 还原用户与专属 AI 配置 (脱敏回导时保留已有 APIKey / PasswordHash)
	for _, u := range pkg.Configurations.Users {
		existing, err := s.store.GetUserByUsername(u.Username)
		if err == nil && existing != nil {
			if u.Username == "admin" {
				existing.Role = model.RoleAdmin
				existing.Status = "active"
			} else {
				existing.Role = u.Role
				existing.Status = u.Status
				existing.Permissions = u.Permissions
			}
			if u.PasswordHash != "" {
				existing.PasswordHash = u.PasswordHash
			}
			existing.SpaceQuotaBytes = u.SpaceQuotaBytes
			if u.DisplayName != "" {
				existing.DisplayName = u.DisplayName
			}
			if u.Email != "" {
				existing.Email = u.Email
			}
			if u.Remark != "" {
				existing.Remark = u.Remark
			}
			if err := s.store.SaveUser(existing); err != nil {
				recordErr("user:"+u.Username, err)
				continue
			}
		} else {
			newUser := &model.User{
				ID:              fmt.Sprintf("usr_%d", time.Now().UnixNano()),
				Username:        u.Username,
				PasswordHash:    u.PasswordHash,
				Role:            u.Role,
				SpaceQuotaBytes: u.SpaceQuotaBytes,
				Permissions:     u.Permissions,
				Status:          u.Status,
				DisplayName:     u.DisplayName,
				Email:           u.Email,
				Remark:          u.Remark,
				CreatedAt:       u.CreatedAt,
				UpdatedAt:       time.Now(),
			}
			if newUser.PasswordHash == "" {
				// 若脱敏导出无密码哈希，赋予默认随机保护
				newUser.PasswordHash = "$2a$10$abcdefghijklmnopqrstuvwxyz12345678901234567890123456"
			}
			if err := s.store.SaveUser(newUser); err != nil {
				recordErr("user:"+u.Username, err)
				continue
			}
			if err := s.store.EnsureUserDirectories(u.Username); err != nil {
				warnings = append(warnings, fmt.Sprintf("创建用户目录失败 (%s): %v", u.Username, err))
			}
		}

		if u.AIConfig != nil && u.AIConfig.IsConfigured() {
			existingAI, _ := s.store.GetUserAIConfig(u.Username)
			mergedAI := mergeAIConfigSecrets(u.AIConfig, existingAI)
			if err := s.store.SaveUserAIConfig(u.Username, mergedAI); err != nil {
				recordErr("user_ai_config:"+u.Username, err)
			}
		}
		restoredStats["users"]++
	}

	// 2. 还原自动化 API Token (脱敏回导时保留已有 TokenHash)
	existingTokens := make(map[string]*model.APIToken)
	if curTokens, err := s.store.ListAPITokens(); err == nil {
		for _, ct := range curTokens {
			if ct != nil && ct.ID != "" {
				existingTokens[ct.ID] = ct
			}
		}
	}
	for _, tok := range pkg.Configurations.APITokens {
		if tok == nil || tok.ID == "" {
			continue
		}
		cloned := *tok
		if cloned.TokenHash == "" {
			if existing, ok := existingTokens[cloned.ID]; ok && existing.TokenHash != "" {
				cloned.TokenHash = existing.TokenHash
			} else {
				warnings = append(warnings, fmt.Sprintf("跳过 API Token %s: 备份未包含 TokenHash 且当前环境不存在同名 Token", cloned.ID))
				continue
			}
		}
		if err := s.store.SaveAPIToken(&cloned); err != nil {
			recordErr("api_token:"+cloned.ID, err)
			continue
		}
		restoredStats["api_tokens"]++
	}

	// 3. 还原规则库
	for _, r := range pkg.Configurations.Rules {
		if r == nil || r.ID == "" {
			continue
		}
		if err := s.store.SaveRule(r); err != nil {
			recordErr("rule:"+r.ID, err)
			continue
		}
		restoredStats["rules"]++
	}

	// 4. 还原工具程序 (元数据 + 文件写入磁盘)
	toolsDir := model.GetToolsBinDir(s.cfg.DataDir)
	if err := os.MkdirAll(toolsDir, 0755); err != nil {
		recordErr("tools_dir", err)
	}
	for _, tItem := range pkg.Configurations.Tools {
		toolMeta := tItem.Metadata
		if toolMeta.ID == "" {
			continue
		}
		if err := s.store.SaveTool(&toolMeta); err != nil {
			recordErr("tool:"+toolMeta.ID, err)
			continue
		}

		if tItem.FileData != "" {
			binBytes, err := base64.StdEncoding.DecodeString(tItem.FileData)
			if err != nil {
				recordErr("tool_decode:"+toolMeta.ID, err)
				continue
			}
			targetPath := filepath.Join(toolsDir, toolMeta.FileName)
			if err := os.WriteFile(targetPath, binBytes, 0755); err != nil {
				recordErr("tool_file:"+toolMeta.ID, err)
				continue
			}
		}
		restoredStats["tools"]++
	}

	// 5. 还原文本清洗规则
	for _, p := range pkg.Configurations.PreprocessRules {
		if p == nil || p.ID == "" {
			continue
		}
		if err := s.store.SavePreprocessRule(p); err != nil {
			recordErr("preprocess_rule:"+p.ID, err)
			continue
		}
		restoredStats["preprocess_rules"]++
	}

	// 6. 还原解压脚本
	for _, e := range pkg.Configurations.ExtractScripts {
		if e == nil || e.ID == "" {
			continue
		}
		if err := s.store.SaveExtractScript(e); err != nil {
			recordErr("extract_script:"+e.ID, err)
			continue
		}
		restoredStats["extract_scripts"]++
	}

	// 7. 还原图表脚本规则
	for _, c := range pkg.Configurations.ChartScripts {
		if c == nil || c.ID == "" {
			continue
		}
		if err := s.store.SaveChartScript(c); err != nil {
			recordErr("chart_script:"+c.ID, err)
			continue
		}
		restoredStats["chart_scripts"]++
	}

	// 8. 还原配置模版
	for _, cp := range pkg.Configurations.ConfigProfiles {
		if cp == nil || cp.ID == "" {
			continue
		}
		if err := s.store.SaveConfigProfile(cp); err != nil {
			recordErr("config_profile:"+cp.ID, err)
			continue
		}
		restoredStats["config_profiles"]++
	}

	// 9. 还原组件分类
	for _, cat := range pkg.Configurations.Categories {
		if cat == nil || cat.ID == "" {
			continue
		}
		if err := s.store.SaveCategory(cat); err != nil {
			recordErr("category:"+cat.ID, err)
			continue
		}
		restoredStats["categories"]++
	}

	// 10. 还原误报白名单与提案
	if len(pkg.Configurations.NoiseRules) > 0 {
		if err := s.store.SaveAINoiseRules(pkg.Configurations.NoiseRules); err != nil {
			recordErr("noise_rules", err)
		} else {
			restoredStats["noise_rules"] = len(pkg.Configurations.NoiseRules)
		}
	}
	if len(pkg.Configurations.NoiseProposals) > 0 {
		if err := s.store.SaveAINoiseProposals(pkg.Configurations.NoiseProposals); err != nil {
			recordErr("noise_proposals", err)
		} else {
			restoredStats["noise_proposals"] = len(pkg.Configurations.NoiseProposals)
		}
	}

	// 11. 还原 AI 词库
	if len(pkg.Configurations.Glossary) > 0 {
		if err := s.store.SaveAIGlossary(pkg.Configurations.Glossary); err != nil {
			recordErr("glossary", err)
		} else {
			restoredStats["glossary_terms"] = len(pkg.Configurations.Glossary)
		}
	}

	// 12. 还原系统 AI 配置 (脱敏回导时保留已有 APIKey)
	if s.aiSvc != nil && pkg.Configurations.SystemAI != nil && pkg.Configurations.SystemAI.IsConfigured() {
		existingSys := s.aiSvc.GetConfig()
		mergedSys := mergeAIConfigSecrets(pkg.Configurations.SystemAI, &existingSys)
		if err := s.aiSvc.UpdateConfig(*mergedSys); err != nil {
			recordErr("system_ai", err)
		} else {
			restoredStats["system_ai"] = 1
		}
	}

	// 13. 还原 AI 诊断战队与配置 (对齐当前环境 Revision，避免 ErrDiagnosisConflict 静默失败)
	if pkg.Configurations.DiagnosisConfig != nil {
		toSave := *pkg.Configurations.DiagnosisConfig
		if cur, err := s.store.GetDiagnosisConfig(); err == nil {
			toSave.Revision = cur.Revision
		} else {
			toSave.Revision = 0
		}
		agentSet := make(map[string]bool, len(toSave.Agents))
		for _, a := range toSave.Agents {
			agentSet[a.ID] = true
		}
		sanitizeDelivery := func(p *model.ReportDeliveryPolicy, label string) *model.ReportDeliveryPolicy {
			if p == nil {
				return nil
			}
			cp := p.Clone()
			if cp.Enabled && !agentSet[strings.TrimSpace(cp.ReporterAgentID)] {
				warnings = append(warnings, fmt.Sprintf("报告投递配置 %s 引用的报告员智能体 %q 不存在，已自动置为未启用", label, cp.ReporterAgentID))
				cp.Enabled = false
			}
			return cp
		}
		if toSave.ReportPolicy != nil {
			rp := *toSave.ReportPolicy
			rp.SoloDelivery = sanitizeDelivery(rp.SoloDelivery, "report_policy.solo_delivery")
			rp.SquadDelivery = sanitizeDelivery(rp.SquadDelivery, "report_policy.squad_delivery")
			toSave.ReportPolicy = &rp
		}
		if len(toSave.Squads) > 0 {
			squads := make([]model.AgentSquad, len(toSave.Squads))
			copy(squads, toSave.Squads)
			for idx := range squads {
				squads[idx].ReportDelivery = sanitizeDelivery(squads[idx].ReportDelivery, fmt.Sprintf("squad.%s.report_delivery", squads[idx].ID))
			}
			toSave.Squads = squads
		}
		if err := s.store.SaveDiagnosisConfig(toSave); err != nil {
			recordErr("diagnosis_config", err)
		} else {
			restoredStats["diagnosis_config"] = 1
		}
	}

	// 14. 还原软件版本识别规则
	for _, vr := range pkg.Configurations.VersionRules {
		if vr == nil || vr.ID == "" {
			continue
		}
		if err := s.store.SaveVersionRule(vr); err != nil {
			recordErr("version_rule:"+vr.ID, err)
			continue
		}
		restoredStats["version_rules"]++
	}

	// 15. 还原自动化巡检策略 (脱敏回导时保留已有 WebhookSecret)
	existingAutopilots := make(map[string]model.Autopilot)
	if curAPs, err := s.store.ListAutopilots(); err == nil {
		for _, ap := range curAPs {
			if ap.ID != "" {
				existingAutopilots[ap.ID] = ap
			}
		}
	}
	for _, ap := range pkg.Configurations.Autopilots {
		if ap.ID == "" {
			continue
		}
		cloned := ap
		if isMaskedBackupSecret(cloned.WebhookSecret) {
			if existing, ok := existingAutopilots[cloned.ID]; ok && existing.WebhookSecret != "" {
				cloned.WebhookSecret = existing.WebhookSecret
			} else if cloned.WebhookSecret != "" && isMaskedBackupSecret(cloned.WebhookSecret) {
				cloned.WebhookSecret = ""
			}
		}
		if err := s.store.SaveAutopilot(cloned); err != nil {
			recordErr("autopilot:"+cloned.ID, err)
			continue
		}
		restoredStats["autopilots"]++
	}

	// 16. 还原小队规划模板
	for _, tpl := range pkg.Configurations.SquadTemplates {
		if tpl.Key == "" {
			continue
		}
		if err := s.store.SaveSquadTemplate(tpl); err != nil {
			recordErr("squad_template:"+tpl.Key, err)
			continue
		}
		restoredStats["squad_templates"]++
	}

	// 17. 还原 IM 聊天网关配置 (脱敏回导时保留已有 Secret)
	if pkg.Configurations.ChatGateway != nil {
		cloned := *pkg.Configurations.ChatGateway
		if isMaskedBackupSecret(cloned.Secret) {
			if existingGW, err := s.store.GetChatGatewayConfig(); err == nil && existingGW != nil && existingGW.Secret != "" {
				cloned.Secret = existingGW.Secret
			} else if cloned.Secret != "" && isMaskedBackupSecret(cloned.Secret) {
				cloned.Secret = ""
			}
		}
		if err := s.store.SaveChatGatewayConfig(&cloned); err != nil {
			recordErr("chat_gateway", err)
		} else {
			restoredStats["chat_gateway"] = 1
		}
	}

	// 18. 还原日志生命周期与磁盘水位策略 (retention_config)
	if pkg.Configurations.RetentionConfig != nil {
		cloned := *pkg.Configurations.RetentionConfig
		if err := s.store.SaveRetentionConfig(&cloned); err != nil {
			recordErr("retention_config", err)
		} else {
			restoredStats["retention_config"] = 1
		}
	}

	// 19. 还原客户端默认配置模板 (client_config_template)
	if len(strings.TrimSpace(string(pkg.Configurations.ClientConfigTemplate))) > 0 {
		if err := s.store.SaveClientConfigTemplate(pkg.Configurations.ClientConfigTemplate); err != nil {
			recordErr("client_config_template", err)
		} else {
			restoredStats["client_config_template"] = 1
		}
	}

	// 20. 还原用户收件箱偏好 (diagnosis_inbox_prefs_v1)
	for _, prefs := range pkg.Configurations.InboxPrefs {
		if strings.TrimSpace(prefs.Username) == "" {
			continue
		}
		if err := s.store.SaveInboxPreferences(prefs); err != nil {
			recordErr("inbox_prefs:"+prefs.Username, err)
			continue
		}
		restoredStats["inbox_prefs"]++
	}

	// 21. 还原诊断技能历史修订 (在 SaveDiagnosisConfig 之后写入，保留历史版本记录)
	if len(pkg.Configurations.SkillRevisions) > 0 {
		if err := s.store.RestoreSkillRevisions(pkg.Configurations.SkillRevisions); err != nil {
			recordErr("skill_revisions", err)
		} else {
			restoredStats["skill_revisions"] = len(pkg.Configurations.SkillRevisions)
		}
	}

	// 22. 还原 LogKB 知识库包元数据
	for _, bundle := range pkg.Configurations.LogKBBundles {
		if bundle == nil || bundle.ID == "" {
			continue
		}
		if err := s.store.SaveLogKBBundle(bundle); err != nil {
			recordErr("logkb_bundle:"+bundle.ID, err)
			continue
		}
		restoredStats["logkb_bundles"]++
	}

	// 23. 还原沙箱镜像元数据
	for _, img := range pkg.Configurations.SandboxImages {
		if img == nil || img.ID == "" {
			continue
		}
		if err := s.store.SaveSandboxImage(img); err != nil {
			recordErr("sandbox_image:"+img.ID, err)
			continue
		}
		restoredStats["sandbox_images"]++
	}

	// 24. 还原 Embedding 模型资产与 TEI 部署配置
	for _, m := range pkg.Configurations.EmbeddingModels {
		if m == nil || m.ID == "" {
			continue
		}
		if err := s.store.SaveEmbeddingModel(m); err != nil {
			recordErr("embedding_model:"+m.ID, err)
			continue
		}
		restoredStats["embedding_models"]++
	}
	for _, dep := range pkg.Configurations.TEIDeployments {
		if dep == nil || dep.ID == "" {
			continue
		}
		if err := s.store.SaveTEIDeployment(dep); err != nil {
			recordErr("tei_deployment:"+dep.ID, err)
			continue
		}
		restoredStats["tei_deployments"]++
	}

	// 25. 还原已注册 Agent 客户端 (保留在线实时状态与未导出的已有凭证)
	for _, item := range pkg.Configurations.DiagnosisRuntimes {
		rt := item.Runtime
		if rt.ID == "" {
			continue
		}
		if existing, err := s.store.GetDiagnosisRuntime(rt.ID); err == nil && existing.ID != "" {
			existing.Name = rt.Name
			existing.Group = rt.Group
			existing.Groups = rt.Groups
			existing.Tags = rt.Tags
			existing.Approved = rt.Approved
			existing.AutoUpgrade = rt.AutoUpgrade
			existing.ModelProxy = rt.ModelProxy
			existing.RemoteConfigPolicy = rt.RemoteConfigPolicy
			if item.TokenHash != "" {
				existing.TokenHash = item.TokenHash
			}
			if item.ApprovedToken != "" {
				existing.ApprovedToken = item.ApprovedToken
			}
			if item.RegistrationKeyHash != "" {
				existing.RegistrationKeyHash = item.RegistrationKeyHash
			}
			rt = existing
		} else {
			rt.Online = false
			rt.TokenHash = item.TokenHash
			rt.ApprovedToken = item.ApprovedToken
			rt.RegistrationKeyHash = item.RegistrationKeyHash
		}
		if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
			recordErr("diagnosis_runtime:"+rt.ID, err)
			continue
		}
		restoredStats["diagnosis_runtimes"]++
	}

	// 26. 高可用网络配置 (默认跳过以防跨机恢复覆盖节点拓扑，显式 apply_ha_config=true 时才应用)
	if len(strings.TrimSpace(string(pkg.Configurations.HAConfig))) > 0 {
		if opts.ApplyHAConfig {
			var haCfg config.HAConfig
			if err := json.Unmarshal(pkg.Configurations.HAConfig, &haCfg); err != nil {
				recordErr("ha_config", err)
			} else if err := s.store.SaveHAConfig(&haCfg); err != nil {
				recordErr("ha_config", err)
			} else {
				restoredStats["ha_config"] = 1
			}
		} else {
			warnings = append(warnings, "已跳过 ha_config（如需恢复高可用网络拓扑，请显式指定 apply_ha_config=true）")
		}
	}

	if len(saveErrors) > 0 {
		return nil, fmt.Errorf("部分配置还原失败 (%d 项): %s", len(saveErrors), strings.Join(saveErrors, "; "))
	}

	res := map[string]interface{}{
		"status": "ok",
		"message": fmt.Sprintf("全量系统配置恢复完成: 用户 %d, Token %d, 规则 %d, 工具 %d, 预处理 %d, 解压脚本 %d, 图表 %d, 版本规则 %d, 模版 %d, 分类 %d, 误报规则 %d, 误报提案 %d, 术语 %d, 巡检 %d, 小队模板 %d, 收件箱偏好 %d, 技能修订 %d, 系统AI %d, 诊断配置 %d, 聊天网关 %d, 生命周期 %d, 客户端模板 %d, LogKB %d, 沙箱镜像 %d, Embedding模型 %d, TEI部署 %d, 客户端 %d, HA配置 %d",
			restoredStats["users"], restoredStats["api_tokens"], restoredStats["rules"], restoredStats["tools"],
			restoredStats["preprocess_rules"], restoredStats["extract_scripts"], restoredStats["chart_scripts"],
			restoredStats["version_rules"], restoredStats["config_profiles"], restoredStats["categories"],
			restoredStats["noise_rules"], restoredStats["noise_proposals"], restoredStats["glossary_terms"],
			restoredStats["autopilots"], restoredStats["squad_templates"], restoredStats["inbox_prefs"],
			restoredStats["skill_revisions"], restoredStats["system_ai"], restoredStats["diagnosis_config"],
			restoredStats["chat_gateway"], restoredStats["retention_config"], restoredStats["client_config_template"],
			restoredStats["logkb_bundles"], restoredStats["sandbox_images"], restoredStats["embedding_models"],
			restoredStats["tei_deployments"], restoredStats["diagnosis_runtimes"], restoredStats["ha_config"]),
		"summary": restoredStats,
	}
	if len(warnings) > 0 {
		res["warnings"] = warnings
	}
	return res, nil
}

type agentImportConfigRequest struct {
	Backup        *model.FullConfigBackupPackage `json:"backup,omitempty"`
	Envelope      *EncryptedBackupEnvelope       `json:"envelope,omitempty"`
	Password      string                         `json:"password,omitempty"`
	DryRun        bool                           `json:"dry_run,omitempty"`
	ApplyHAConfig bool                           `json:"apply_ha_config,omitempty"`
}

func (s *Server) agentExportSystemConfig(u *model.User, mode, password string) (interface{}, error) {
	if u == nil {
		return nil, newAgentError(http.StatusUnauthorized, "unauthorized", "未登录")
	}
	if u.Role != model.RoleAdmin && !u.HasPermission(model.PermUserExport) {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "缺少导出系统配置权限 (user:export 或管理员)")
	}
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		mode = "masked"
	}
	if mode != "masked" && mode != "encrypted" {
		return nil, newAgentError(http.StatusBadRequest, "invalid_mode", "mode 仅支持 masked 或 encrypted")
	}
	password = strings.TrimSpace(password)
	if mode == "encrypted" && len(password) < 6 {
		return nil, newAgentError(http.StatusBadRequest, "weak_password", "encrypted 模式下口令长度不得少于 6 位")
	}

	operator := u.Username
	if u.IsAPIToken {
		operator += " (token)"
	}
	pkg, err := s.collectFullConfigurations(mode, operator)
	if err != nil {
		return nil, newAgentError(http.StatusInternalServerError, "export_failed", "收集全量配置失败: "+err.Error())
	}
	if mode == "encrypted" {
		rawPlain, err := json.MarshalIndent(pkg, "", "  ")
		if err != nil {
			return nil, newAgentError(http.StatusInternalServerError, "export_failed", "序列化配置失败: "+err.Error())
		}
		envelope, err := EncryptBackupPayloadWithMagic(rawPlain, password, countBackupSummaryItems(pkg.Summary), BackupMagicConfig)
		if err != nil {
			return nil, newAgentError(http.StatusInternalServerError, "export_failed", "加密配置备份失败: "+err.Error())
		}
		return map[string]interface{}{
			"mode":     "encrypted",
			"version":  fullConfigBackupVersion,
			"envelope": envelope,
			"summary":  pkg.Summary,
		}, nil
	}
	return map[string]interface{}{
		"mode":    "masked",
		"version": fullConfigBackupVersion,
		"backup":  pkg,
		"summary": pkg.Summary,
	}, nil
}

func (s *Server) agentImportSystemConfig(u *model.User, req agentImportConfigRequest) (map[string]interface{}, error) {
	if u == nil {
		return nil, newAgentError(http.StatusUnauthorized, "unauthorized", "未登录")
	}
	if u.Role != model.RoleAdmin {
		return nil, newAgentError(http.StatusForbidden, "forbidden", "仅系统管理员可执行全量配置导入")
	}

	var pkg *model.FullConfigBackupPackage
	if req.Envelope != nil {
		pwd := strings.TrimSpace(req.Password)
		if pwd == "" {
			return nil, newAgentError(http.StatusBadRequest, "missing_password", "导入加密备份信封时必须提供 password")
		}
		decrypted, err := DecryptBackupPayload(req.Envelope, pwd)
		if err != nil {
			return nil, newAgentError(http.StatusBadRequest, "decrypt_failed", err.Error())
		}
		var parsed model.FullConfigBackupPackage
		if err := json.Unmarshal(decrypted, &parsed); err != nil {
			return nil, newAgentError(http.StatusBadRequest, "invalid_backup", "解密后的配置备份格式无效: "+err.Error())
		}
		pkg = &parsed
	} else if req.Backup != nil {
		pkg = req.Backup
	} else {
		return nil, newAgentError(http.StatusBadRequest, "missing_payload", "请提供 backup 或 envelope 字段")
	}

	if pkg.Version != fullConfigBackupVersion || pkg.BackupType != "full_system_config" {
		return nil, newAgentError(
			http.StatusBadRequest,
			"unsupported_backup_version",
			fmt.Sprintf("不支持的备份包格式或版本 (仅支持 full_system_config v%d，实际 version=%d, backup_type=%q)", fullConfigBackupVersion, pkg.Version, pkg.BackupType),
		)
	}

	if req.DryRun {
		return map[string]interface{}{
			"status":  "dry_run",
			"dry_run": true,
			"version": pkg.Version,
			"summary": summarizeFullConfigurations(pkg),
			"message": "预检通过，未修改任何配置",
		}, nil
	}

	res, err := s.applyFullConfigurations(pkg, configRestoreOptions{ApplyHAConfig: req.ApplyHAConfig})
	if err != nil {
		return nil, newAgentError(http.StatusBadRequest, "import_failed", err.Error())
	}
	res["dry_run"] = false
	res["version"] = pkg.Version
	return res, nil
}
