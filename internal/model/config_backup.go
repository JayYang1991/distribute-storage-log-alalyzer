package model

import "time"

// UserExportItem 用户配置导出条目模型 (支持密码哈希与个人专属 AI 配置)
type UserExportItem struct {
	Username        string    `json:"username"`
	PasswordHash    string    `json:"password_hash,omitempty"`
	Role            string    `json:"role"`
	SpaceQuotaBytes int64     `json:"space_quota_bytes"`
	Status          string    `json:"status"`
	DisplayName     string    `json:"display_name"`
	Email           string    `json:"email"`
	Remark          string    `json:"remark"`
	Permissions     []string  `json:"permissions"`
	AIConfig        *AIConfig `json:"ai_config,omitempty"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

// ToolBackupItem 自包含工具程序备份条目模型 (包含元数据与内嵌二进制文件)
type ToolBackupItem struct {
	Metadata ToolProgram `json:"metadata"`
	FileData string      `json:"file_data,omitempty"` // Base64 编码的工具可执行文件或脚本数据
}

// ConfigBackupSummary 全量配置备份条目统计摘要
type ConfigBackupSummary struct {
	Users           int  `json:"users"`
	APITokens       int  `json:"api_tokens"`
	Rules           int  `json:"rules"`
	Tools           int  `json:"tools"`
	PreprocessRules int  `json:"preprocess_rules"`
	ExtractScripts  int  `json:"extract_scripts"`
	ChartScripts    int  `json:"chart_scripts"`
	VersionRules    int  `json:"version_rules"`
	ConfigProfiles  int  `json:"config_profiles"`
	Categories      int  `json:"categories"`
	NoiseRules      int  `json:"noise_rules"`
	NoiseProposals  int  `json:"noise_proposals"`
	GlossaryTerms   int  `json:"glossary_terms"`
	Autopilots      int  `json:"autopilots"`
	SquadTemplates  int  `json:"squad_templates"`
	SystemAI        bool `json:"system_ai"`
	DiagnosisConfig bool `json:"diagnosis_config"`
	ChatGateway     bool `json:"chat_gateway"`
}

// FullConfigurationsPayload 全量非默认配置载荷核心模型 (v2)
type FullConfigurationsPayload struct {
	Users           []UserExportItem       `json:"users,omitempty"`
	APITokens       []*APIToken            `json:"api_tokens,omitempty"`
	Rules           []*Rule                `json:"rules,omitempty"`
	Tools           []ToolBackupItem       `json:"tools,omitempty"`
	PreprocessRules []*PreprocessRule      `json:"preprocess_rules,omitempty"`
	ExtractScripts  []*ExtractScriptRule   `json:"extract_scripts,omitempty"`
	ChartScripts    []*ChartScriptRule     `json:"chart_scripts,omitempty"`
	VersionRules    []*SoftwareVersionRule `json:"version_rules,omitempty"`
	ConfigProfiles  []*ConfigDiffProfile   `json:"config_profiles,omitempty"`
	Categories      []*ComponentCategory   `json:"categories,omitempty"`
	NoiseRules      []AINoiseRule          `json:"noise_rules,omitempty"`
	NoiseProposals  []AINoiseProposal      `json:"noise_proposals,omitempty"`
	Glossary        []AIGlossaryTerm       `json:"glossary,omitempty"`
	Autopilots      []Autopilot            `json:"autopilots,omitempty"`
	SquadTemplates  []SquadPlanTemplate    `json:"squad_templates,omitempty"`
	SystemAI        *AIConfig              `json:"system_ai,omitempty"`
	DiagnosisConfig *DiagnosisConfig       `json:"diagnosis_config,omitempty"`
	ChatGateway     *ChatGatewayConfig     `json:"chat_gateway,omitempty"`
}

// FullConfigBackupPackage 系统全量配置备份包顶层结构 (当前版本固定为 v2，不兼容旧版)
type FullConfigBackupPackage struct {
	Version        int                       `json:"version"`
	AppVersion     string                    `json:"app_version,omitempty"` // 导出该备份的系统版本号 (例如 v1.1.8)
	BackupType     string                    `json:"backup_type"`           // "full_system_config"
	Scope          string                    `json:"scope"`                 // "full"
	ExportedAt     time.Time                 `json:"exported_at"`
	ExportedBy     string                    `json:"exported_by"`
	Summary        ConfigBackupSummary       `json:"summary"`
	Configurations FullConfigurationsPayload `json:"configurations"`
}
