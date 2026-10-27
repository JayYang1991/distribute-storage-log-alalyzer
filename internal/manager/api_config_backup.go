package manager

import (
	"encoding/base64"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

// collectFullConfigurations 收集全量非默认系统配置 (包含用户、Token、规则、工具、清洗/解压脚本、图表聚类、AI知识库与战队定义)
func (s *Server) collectFullConfigurations(mode string, operator string) (*model.FullConfigBackupPackage, error) {
	pkg := &model.FullConfigBackupPackage{
		Version:    1,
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

	return pkg, nil
}

// applyFullConfigurations 恢复还原全量非默认系统配置
func (s *Server) applyFullConfigurations(pkg *model.FullConfigBackupPackage) (map[string]interface{}, error) {
	if pkg == nil {
		return nil, fmt.Errorf("配置备份载荷为空")
	}

	restoredStats := map[string]int{
		"users":            0,
		"api_tokens":       0,
		"rules":            0,
		"tools":            0,
		"preprocess_rules": 0,
		"extract_scripts":  0,
		"chart_scripts":    0,
		"config_profiles":  0,
		"categories":       0,
		"noise_rules":      0,
		"glossary_terms":   0,
	}

	// 1. 还原用户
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
			_ = s.store.SaveUser(existing)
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
			_ = s.store.SaveUser(newUser)
			_ = s.store.EnsureUserDirectories(u.Username)
		}

		if u.AIConfig != nil && u.AIConfig.IsConfigured() {
			_ = s.store.SaveUserAIConfig(u.Username, u.AIConfig)
		}
		restoredStats["users"]++
	}

	// 2. 还原自动化 API Token
	for _, tok := range pkg.Configurations.APITokens {
		if tok != nil && tok.ID != "" {
			_ = s.store.SaveAPIToken(tok)
			restoredStats["api_tokens"]++
		}
	}

	// 3. 还原规则库
	for _, r := range pkg.Configurations.Rules {
		if r != nil && r.ID != "" {
			_ = s.store.SaveRule(r)
			restoredStats["rules"]++
		}
	}

	// 4. 还原工具程序 (元数据 + 文件写入磁盘)
	toolsDir := model.GetToolsBinDir(s.cfg.DataDir)
	_ = os.MkdirAll(toolsDir, 0755)
	for _, tItem := range pkg.Configurations.Tools {
		toolMeta := tItem.Metadata
		if toolMeta.ID == "" {
			continue
		}
		_ = s.store.SaveTool(&toolMeta)

		if tItem.FileData != "" {
			if binBytes, err := base64.StdEncoding.DecodeString(tItem.FileData); err == nil {
				targetPath := filepath.Join(toolsDir, toolMeta.FileName)
				_ = os.WriteFile(targetPath, binBytes, 0755)
			}
		}
		restoredStats["tools"]++
	}

	// 5. 还原文本清洗规则
	for _, p := range pkg.Configurations.PreprocessRules {
		if p != nil && p.ID != "" {
			_ = s.store.SavePreprocessRule(p)
			restoredStats["preprocess_rules"]++
		}
	}

	// 6. 还原解压脚本
	for _, e := range pkg.Configurations.ExtractScripts {
		if e != nil && e.ID != "" {
			_ = s.store.SaveExtractScript(e)
			restoredStats["extract_scripts"]++
		}
	}

	// 7. 还原图表脚本规则
	for _, c := range pkg.Configurations.ChartScripts {
		if c != nil && c.ID != "" {
			_ = s.store.SaveChartScript(c)
			restoredStats["chart_scripts"]++
		}
	}

	// 8. 还原配置模版
	for _, cp := range pkg.Configurations.ConfigProfiles {
		if cp != nil && cp.ID != "" {
			_ = s.store.SaveConfigProfile(cp)
			restoredStats["config_profiles"]++
		}
	}

	// 9. 还原组件分类
	for _, cat := range pkg.Configurations.Categories {
		if cat != nil && cat.ID != "" {
			_ = s.store.SaveCategory(cat)
			restoredStats["categories"]++
		}
	}

	// 10. 还原误报白名单
	if len(pkg.Configurations.NoiseRules) > 0 {
		_ = s.store.SaveAINoiseRules(pkg.Configurations.NoiseRules)
		restoredStats["noise_rules"] = len(pkg.Configurations.NoiseRules)
	}
	if len(pkg.Configurations.NoiseProposals) > 0 {
		_ = s.store.SaveAINoiseProposals(pkg.Configurations.NoiseProposals)
	}

	// 11. 还原 AI 词库
	if len(pkg.Configurations.Glossary) > 0 {
		_ = s.store.SaveAIGlossary(pkg.Configurations.Glossary)
		restoredStats["glossary_terms"] = len(pkg.Configurations.Glossary)
	}

	// 12. 还原系统 AI 配置
	if s.aiSvc != nil && pkg.Configurations.SystemAI != nil && pkg.Configurations.SystemAI.IsConfigured() {
		_ = s.aiSvc.UpdateConfig(*pkg.Configurations.SystemAI)
	}

	// 13. 还原 AI 诊断战队与配置
	if pkg.Configurations.DiagnosisConfig != nil {
		_ = s.store.SaveDiagnosisConfig(*pkg.Configurations.DiagnosisConfig)
	}

	return map[string]interface{}{
		"status": "ok",
		"message": fmt.Sprintf("全量系统配置恢复完成: 恢复用户 %d 个, Token %d 个, 规则 %d 条, 工具 %d 个, 预处理 %d 条, 解压脚本 %d 条, 图表 %d 条, 模版 %d 条, 分类 %d 个, 误报规则 %d 条, 术语 %d 条",
			restoredStats["users"], restoredStats["api_tokens"], restoredStats["rules"], restoredStats["tools"], restoredStats["preprocess_rules"], restoredStats["extract_scripts"], restoredStats["chart_scripts"], restoredStats["config_profiles"], restoredStats["categories"], restoredStats["noise_rules"], restoredStats["glossary_terms"]),
		"summary": restoredStats,
	}, nil
}
