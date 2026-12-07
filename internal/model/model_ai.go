package model

import (
	"fmt"
	"runtime"
	"strings"
	"time"
)

// SuggestedAction AI 建议的可执行专家处置行动
type SuggestedAction struct {
	Title       string `json:"title"`       // 行动标题，如 "排查从节点磁盘队列"
	Command     string `json:"command"`     // 建议执行的 CLI 命令
	RiskLevel   string `json:"risk_level"`  // low, medium, high, dangerous
	Description string `json:"description"` // 操作目的与安全建议
	DryRun      bool   `json:"dry_run"`     // 是否支持预检/无害化检测
}

// AICopilotMessage 多轮交互问答消息
type AICopilotMessage struct {
	Role      string    `json:"role"`      // user, assistant, system
	Content   string    `json:"content"`   // 消息内容 (Markdown 格式)
	Timestamp time.Time `json:"timestamp"` // 发送时间
}

// AICopilotTurn 描述一整轮具备原子闭环的排障问答
type AICopilotTurn struct {
	TurnID          string    `json:"turn_id"`
	UserMessage     string    `json:"user_message"`
	ReActTraces     []string  `json:"react_traces,omitempty"`
	AssistantAnswer string    `json:"assistant_answer"`
	EstimatedTokens int       `json:"estimated_tokens"`
	Timestamp       time.Time `json:"timestamp"`
}

// CausalAnchor 带物理证据锚点的因果断言
type CausalAnchor struct {
	Claim    string `json:"claim"`    // 结论/假设 (如 "网络连接中断")
	Evidence string `json:"evidence"` // 物理锚点 (如 "osd.0#L120", "/dev/sdb#L45")
}

// TroubleshootingStateMachine 故障排查因果状态机 (严格控制在 100~150 Tokens 预算内)
type TroubleshootingStateMachine struct {
	ConfirmedFacts   []CausalAnchor `json:"confirmed_facts"`   // 已确认事实（硬上限: 3 条）
	RuledOutCauses   []CausalAnchor `json:"ruled_out_causes"`  // 已排除项（硬上限: 3 条）
	ActiveHypotheses []CausalAnchor `json:"active_hypotheses"` // 存疑/待证假设（硬上限: 3 条）
	PendingActions   []string       `json:"pending_actions"`   // 建议下一步行动（硬上限: 2 条）
	Version          int64          `json:"version"`           // 状态自增版本
	UpdatedAt        time.Time      `json:"updated_at"`
}

// AICopilotSessionData 描述持久化会话实体 (支持归档级与单文件级排障会话落盘)
type AICopilotSessionData struct {
	Key            string                       `json:"key"` // username:archiveID or username:archiveID:filePath
	ArchiveID      string                       `json:"archive_id"`
	FilePath       string                       `json:"file_path,omitempty"`
	RollingSummary string                       `json:"rolling_summary,omitempty"`
	StateMachine   *TroubleshootingStateMachine `json:"state_machine,omitempty"` // 因果状态机实体
	Messages       []AICopilotMessage           `json:"messages,omitempty"`
	Turns          []AICopilotTurn              `json:"turns,omitempty"`
	Version        int64                        `json:"version"` // 乐观锁版本号
	UpdatedAt      time.Time                    `json:"updated_at"`
	CreatedAt      time.Time                    `json:"created_at"`
}

// MetricAnomaly 描述特定时段内的底层硬件/系统指标突变区段 (用于多模态时空对齐)
type MetricAnomaly struct {
	SourceFile string  `json:"source_file,omitempty"` // Archive-relative source; same disk name on different nodes is not the same device.
	Timestamp  string  `json:"timestamp"`             // 突变发生时段 (如 "2026-10-02 00:15:30")
	Device     string  `json:"device"`                // 异常设备名 (如 "/dev/sdb")
	MetricType string  `json:"metric_type"`           // "await", "%util", "retrans_rate"
	PeakValue  float64 `json:"peak_value"`            // 突变峰值
	Baseline   float64 `json:"baseline"`              // 正常基线值
	Unit       string  `json:"unit"`                  // 单位 (ms, %)
	Severity   string  `json:"severity"`              // CRITICAL / WARN
}

// AIAnalysisResult 大模型深度根因与传播链推导结果
type AIAnalysisResult struct {
	Status            string            `json:"status"`                       // analyzing, completed, failed
	ModelName         string            `json:"model_name"`                   // 使用的模型名称
	Confidence        float64           `json:"confidence"`                   // 根因推断置信度 (0.0 ~ 1.0)
	RootCause         string            `json:"root_cause"`                   // 推断的根本原因 (RCA)
	PropagationChain  []string          `json:"propagation_chain"`            // 故障传播链条 (如 ["从节点磁盘超时", "主节点等待失败", "客户端EIO"])
	BrokenStage       string            `json:"broken_stage"`                 // 中断的业务流程阶段 (如 "PEER_WAL_COMMIT")
	IgnoredNoises     []string          `json:"ignored_noises"`               // 识别并过滤的误报/良性干扰日志
	ActionPlan        []string          `json:"action_plan"`                  // 建议的专家处置命令与行动方案
	SuggestedActions  []SuggestedAction `json:"suggested_actions,omitempty"`  // 结构化专家处置方案
	RawMarkdown       string            `json:"raw_markdown"`                 // 生成的完整 Markdown 报告
	PromptTokens      int               `json:"prompt_tokens"`                // 消耗的 Prompt Token 数
	CompletionTokens  int               `json:"completion_tokens"`            // 消耗的输出 Token 数
	CacheHitTokens    int               `json:"cache_hit_tokens,omitempty"`   // Prompt Caching 命中的 Token 数量
	UsageEstimated    bool              `json:"usage_estimated,omitempty"`    // 当上游未返回确切 Token Usage 时标记为字符估算值
	ContinuationCount int               `json:"continuation_count,omitempty"` // 多轮或 Agent 下钻延续调用次数
	MetricAnomalies   []MetricAnomaly   `json:"metric_anomalies,omitempty"`   // 对齐抽取的底层指标异动
	AnalyzedAt        time.Time         `json:"analyzed_at"`                  // 分析完成时间
}

// AIGlossaryTerm 企业专有术语与缩写定义
type AIGlossaryTerm struct {
	Term           string   `json:"term"`                   // 缩写或术语名称，如 "CHUNK_SEAL"
	FullName       string   `json:"full_name"`              // 全称，如 "数据分块定稿封装"
	StorageType    string   `json:"storage_type,omitempty"` // 适用服务类型 (如 "Generic", "Ceph, MinIO", 逗号分隔)
	Module         string   `json:"module"`                 // 所属服务内组件/模块，如 "StorageEngine", "MDS", "Raft"
	Definition     string   `json:"definition"`             // 核心业务机理定义
	FailureImpact  string   `json:"failure_impact"`         // 异常时的连锁反应与影响
	CommonPatterns []string `json:"common_patterns"`        // 日志中出现的常见匹配关键词
}

// MatchesCategory 判断专有术语是否适用于目标服务分类 (支持多服务逗号切分)
func (t *AIGlossaryTerm) MatchesCategory(targetCategory string) bool {
	target := strings.TrimSpace(targetCategory)
	if target == "" {
		target = "Generic"
	}
	raw := strings.TrimSpace(t.StorageType)
	if raw == "" || strings.EqualFold(raw, "ALL") || raw == "*" || strings.EqualFold(raw, "Generic") {
		return true
	}
	parts := strings.Split(raw, ",")
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if strings.EqualFold(trimmed, "ALL") || trimmed == "*" || strings.EqualFold(trimmed, "Generic") || strings.EqualFold(trimmed, target) {
			return true
		}
	}
	return false
}

// AINoiseRule 误报与假告警抑制规则
type AINoiseRule struct {
	ID              string    `json:"id"`                // 规则ID
	Pattern         string    `json:"pattern"`           // 匹配模式/特征文本
	MatchType       string    `json:"match_type"`        // exact(精确匹配-O(1)), template(聚类模式通配-支持<*>), normalized(模板指纹-O(1)), contains(子串), prefix(前缀), regex(正则)
	FilePathPattern string    `json:"file_path_pattern"` // 指定限定文件名或文件全路径 (支持通配符与逗号分隔，留空为全部)
	Reason          string    `json:"reason"`            // 排除原因说明
	StorageType     string    `json:"storage_type"`      // 适用服务类型 (ALL, Ceph, HDFS, Generic 等)
	Enabled         bool      `json:"enabled"`           // 是否启用
	CreatedAt       time.Time `json:"created_at"`        // 创建时间
	UpdatedAt       time.Time `json:"updated_at"`        // 更新时间
}

// 误报提案状态常量
const (
	ProposalStatusPending  = "pending"
	ProposalStatusApproved = "approved"
	ProposalStatusRejected = "rejected"
)

// AINoiseProposal 误报抑制规则审核工单/提案
type AINoiseProposal struct {
	ID            string      `json:"id"`
	Rule          AINoiseRule `json:"rule"`
	SubmittedBy   string      `json:"submitted_by"`              // 提交人用户名
	SubmitterRole string      `json:"submitter_role"`            // 提交人角色 (admin | user)
	ArchiveID     string      `json:"archive_id,omitempty"`      // 来源归档日志包ID
	SourceLogFile string      `json:"source_log_file,omitempty"` // 来源具体日志文件
	Status        string      `json:"status"`                    // pending (待审核), approved (已通过), rejected (已驳回)
	ReviewComment string      `json:"review_comment,omitempty"`  // 审核意见/批注
	ReviewedBy    string      `json:"reviewed_by,omitempty"`     // 审核管理员用户名
	ReviewedAt    time.Time   `json:"reviewed_at,omitempty"`     // 审核时间
	CreatedAt     time.Time   `json:"created_at"`                // 提报时间
	UpdatedAt     time.Time   `json:"updated_at"`                // 更新时间
}

// AIModelProfile 单个大模型服务配置档案
type AIModelProfile struct {
	Capabilities    []string          `json:"capabilities,omitempty"`
	Pricing         *InferencePricing `json:"pricing,omitempty"`
	ContextFallback bool              `json:"context_fallback,omitempty"`
	APIProxy        bool              `json:"api_proxy,omitempty"`
	RuntimeID       string            `json:"runtime_id,omitempty"`
	RuntimeGroup    string            `json:"runtime_group,omitempty"`
	ExecutorID      string            `json:"executor_id,omitempty"`
	Group           string            `json:"group,omitempty"`           // 所属模型分组名称 (如 "fast-pool", "reasoning")
	Weight          int               `json:"weight,omitempty"`          // 调度权重 (默认 1, 1..100)
	MaxConcurrency  int               `json:"max_concurrency,omitempty"` // 单端点最大并发请求上限 (0 表示不限)
	Enabled         *bool             `json:"enabled,omitempty"`         // 是否参与调度 (默认 true)
	ID              string            `json:"id"`                        // 唯一标识 (UUID 或 prof-xxx)
	Name            string            `json:"name"`                      // 展示备注名称 (如 "Ollama 本地私有 R1", "阿里云百炼 Qwen-Plus")
	Provider        string            `json:"provider"`                  // openai, ollama, vllm, mock
	BaseURL         string            `json:"base_url"`                  // 接口端点地址
	APIKey          string            `json:"api_key,omitempty"`         // 访问凭据 (存储脱敏或明文)
	Model           string            `json:"model"`                     // 真实模型名称 (如 deepseek-r1:70b)
	Temperature     *float64          `json:"temperature,omitempty"`     // 采样温度 (0.0 ~ 2.0，默认 0.35)
	TimeoutSec      int               `json:"timeout_sec,omitempty"`     // 单次推演超时秒数 (默认 600)
	ContextWindow   int               `json:"context_window,omitempty"`  // 部署上下文总上限，0 自动探测
	MaxTokens       int               `json:"max_tokens,omitempty"`      // 单次最大输出 Token (默认 8192)
	CreatedAt       string            `json:"created_at,omitempty"`
	UpdatedAt       string            `json:"updated_at,omitempty"`
}

// AIConfig 大模型配置
type AIConfig struct {
	Capabilities          []string           `json:"capabilities,omitempty"`
	Pricing               *InferencePricing  `json:"pricing,omitempty"`
	APIProxy              bool               `json:"api_proxy,omitempty"`
	RuntimeID             string             `json:"runtime_id,omitempty"`
	RuntimeGroup          string             `json:"runtime_group,omitempty"`
	ExecutorID            string             `json:"executor_id,omitempty"`
	Enabled               bool               `json:"enabled"`                            // 是否启用 AI 分析
	Provider              string             `json:"provider"`                           // openai, ollama, vllm, mock
	BaseURL               string             `json:"base_url"`                           // 接口地址，如 http://localhost:11434/v1 或 https://api.deepseek.com/v1
	APIKey                string             `json:"api_key"`                            // API 密钥 (本地 Ollama/vLLM 可为空)
	Model                 string             `json:"model"`                              // 模型名称，如 deepseek-r1:70b, qwen2.5:72b, gpt-4o
	TimeoutSec            int                `json:"timeout_sec"`                        // 请求超时时间 (秒)，默认 600 (10分钟)
	ContextWindow         int                `json:"context_window,omitempty"`           // 部署上下文总上限，0 自动探测
	MaxTokens             int                `json:"max_tokens,omitempty"`               // 单次最大输出 Token 上限，默认 8192
	Temperature           *float64           `json:"temperature,omitempty"`              // 采样温度 (0.0 ~ 2.0，默认 0.35)
	AutoAnalyzeCritical   bool               `json:"auto_analyze_critical"`              // 是否对 CRITICAL/FATAL 级别日志自动执行后台分析
	ActiveModelID         string             `json:"active_model_id,omitempty"`          // 当前生效模型档案 ID
	Models                []AIModelProfile   `json:"models,omitempty"`                   // 用户已配置的模型档案列表
	ShowArchiveCopilotBtn *bool              `json:"show_archive_copilot_btn,omitempty"` // 是否对普通用户在归档列表显示 Copilot 按钮 (默认 true)
	CopilotReActPolicy    *ReActEnginePolicy `json:"copilot_react_policy,omitempty"`     // Copilot 与追问交互专用的 ReAct 引擎治理策略
}

const AIProviderExecutionClient = "execution_client"

func (c AIConfig) UsesExecutionProxy() bool {
	return c.Provider == AIProviderExecutionClient || c.APIProxy
}

func (c AIConfig) IsConfigured() bool {
	if c.APIProxy {
		return c.BaseURL != "" && c.Model != "" && (c.RuntimeID != "" || c.RuntimeGroup != "") && c.ExecutorID != ""
	}
	if c.Provider == AIProviderExecutionClient {
		return (strings.TrimSpace(c.RuntimeID) != "" || strings.TrimSpace(c.RuntimeGroup) != "") && strings.TrimSpace(c.ExecutorID) != ""
	}
	return strings.TrimSpace(c.BaseURL) != ""
}

// IsArchiveCopilotBtnVisible 判断是否对普通用户在归档列表显示 Copilot 按钮 (默认为 true)
func (c *AIConfig) IsArchiveCopilotBtnVisible() bool {
	if c != nil && c.ShowArchiveCopilotBtn != nil {
		return *c.ShowArchiveCopilotBtn
	}
	return true
}

// EffectiveCopilotReActPolicy 获取生效的 Copilot ReAct 策略
func (c *AIConfig) EffectiveCopilotReActPolicy() ReActEnginePolicy {
	if c != nil && c.CopilotReActPolicy != nil {
		return c.CopilotReActPolicy.Effective()
	}
	return DefaultCopilotReActPolicy()
}

// DefaultCopilotReActPolicy 返回 Copilot 的默认 ReAct 引擎治理策略
func DefaultCopilotReActPolicy() ReActEnginePolicy {
	def := DefaultReActEnginePolicy()
	def.LoopGuardMaxDuplicates = 2
	def.LoopGuardMaxZeroHits = 3
	def.MaxParallelTools = 4
	return def
}

// IsEnabled 判断模型档案是否启用参与调度
func (p AIModelProfile) IsEnabled() bool {
	if p.Enabled != nil {
		return *p.Enabled
	}
	return true
}

// EffectiveWeight 获取有效调度权重 (1..100，默认 1)
func (p AIModelProfile) EffectiveWeight() int {
	if p.Weight <= 0 {
		return 1
	}
	if p.Weight > 100 {
		return 100
	}
	return p.Weight
}

const (
	MinTokenLimit    = 1024
	MaxContextWindow = 1048576 // 1M (1024 * 1024) Tokens
	MaxOutputTokens  = 1048576 // 1M (1024 * 1024) Tokens
)

// ValidateContextWindows rejects invalid limits before persisting/probing profiles.
func (c *AIConfig) ValidateContextWindows() error {
	validateMetadata := func(caps []string, price *InferencePricing) error {
		if len(caps) > 16 {
			return fmt.Errorf("too many model capabilities")
		}
		seen := map[string]bool{}
		for _, cap := range caps {
			if cap != "platform_json" && cap != "vision" && cap != "native_tools" {
				return fmt.Errorf("unsupported model capability %q", cap)
			}
			if seen[cap] {
				return fmt.Errorf("duplicate model capability")
			}
			seen[cap] = true
		}
		if price != nil && (price.InputMicrousdPerMillion < 0 || price.OutputMicrousdPerMillion < 0 || price.InputMicrousdPerMillion > 1000000000 || price.OutputMicrousdPerMillion > 1000000000) {
			return fmt.Errorf("invalid configured inference prices")
		}
		return nil
	}
	if err := validateMetadata(c.Capabilities, c.Pricing); err != nil {
		return err
	}
	for _, p := range c.Models {
		if err := validateMetadata(p.Capabilities, p.Pricing); err != nil {
			return err
		}
	}

	validContext := func(n int) bool { return n == 0 || (n >= MinTokenLimit && n <= MaxContextWindow) }
	validMaxTokens := func(n int) bool { return n == 0 || (n >= MinTokenLimit && n <= MaxOutputTokens) }
	if !validContext(c.ContextWindow) {
		return fmt.Errorf("上下文总上限必须为 0 (自动获取) 或 1024~1048576 (1M) Token")
	}
	if !validMaxTokens(c.MaxTokens) {
		return fmt.Errorf("最大输出 Token 上限必须为 0 或 1024~1048576 (1M) Token")
	}
	if c.ContextWindow > 0 && c.MaxTokens > c.ContextWindow {
		return fmt.Errorf("最大输出 Token 上限 (%d) 不能大于上下文总上限 (%d)", c.MaxTokens, c.ContextWindow)
	}
	for _, profile := range c.Models {
		if !validContext(profile.ContextWindow) {
			return fmt.Errorf("模型档案的上下文总上限必须为 0 (自动获取) 或 1024~1048576 (1M) Token")
		}
		if !validMaxTokens(profile.MaxTokens) {
			return fmt.Errorf("模型档案的最大输出 Token 上限必须为 0 或 1024~1048576 (1M) Token")
		}
		if profile.ContextWindow > 0 && profile.MaxTokens > profile.ContextWindow {
			return fmt.Errorf("模型档案的最大输出 Token 上限 (%d) 不能大于上下文总上限 (%d)", profile.MaxTokens, profile.ContextWindow)
		}
	}
	return nil
}

// GetEffectiveTemperature 获取有效采样温度 (若未设置返回 0.35 默认值)
func (c *AIConfig) GetEffectiveTemperature() float64 {
	if c.Temperature != nil {
		if *c.Temperature < 0.0 {
			return 0.0
		}
		if *c.Temperature > 2.0 {
			return 2.0
		}
		return *c.Temperature
	}
	return 0.35
}

// EnsureModelProfiles 确保 Models 列表中至少包含一个有效 Profile 并保证 ActiveModelID 有效
func (c *AIConfig) EnsureModelProfiles() {
	if len(c.Models) == 0 {
		if c.IsConfigured() || strings.TrimSpace(c.Model) != "" {
			name := c.Model
			if name == "" {
				name = "默认模型"
			}
			defaultProfile := AIModelProfile{
				Capabilities:  append([]string{}, c.Capabilities...),
				Pricing:       c.Pricing,
				APIProxy:      c.APIProxy,
				RuntimeID:     c.RuntimeID,
				RuntimeGroup:  c.RuntimeGroup,
				ExecutorID:    c.ExecutorID,
				ID:            "default",
				Name:          name,
				Provider:      c.Provider,
				BaseURL:       c.BaseURL,
				APIKey:        c.APIKey,
				Model:         c.Model,
				Temperature:   c.Temperature,
				TimeoutSec:    c.TimeoutSec,
				MaxTokens:     c.MaxTokens,
				ContextWindow: c.ContextWindow,
			}
			c.Models = []AIModelProfile{defaultProfile}
			c.ActiveModelID = "default"
		}
		return
	}
	found := false
	for _, m := range c.Models {
		if m.ID == c.ActiveModelID {
			found = true
			break
		}
	}
	if !found && len(c.Models) > 0 {
		c.ActiveModelID = c.Models[0].ID
	}
}

// SyncActiveFields 将当前生效的模型档案字段同步到根属性 (保障存量下游透明调用)
func (c *AIConfig) SyncActiveFields() {
	c.EnsureModelProfiles()
	for _, m := range c.Models {
		if m.ID == c.ActiveModelID {
			c.Capabilities = append([]string{}, m.Capabilities...)
			c.Pricing = m.Pricing
			c.APIProxy = m.APIProxy
			c.RuntimeID = m.RuntimeID
			c.RuntimeGroup = m.RuntimeGroup
			c.ExecutorID = m.ExecutorID
			c.Provider = m.Provider
			c.BaseURL = m.BaseURL
			c.APIKey = m.APIKey
			c.Model = m.Model
			c.Temperature = m.Temperature
			c.ContextWindow = m.ContextWindow
			if m.TimeoutSec > 0 {
				c.TimeoutSec = m.TimeoutSec
			}
			c.MaxTokens = m.MaxTokens
			return
		}
	}
}

// SetActiveModel 切换当前生效模型并同步字段
func (c *AIConfig) SetActiveModel(modelID string) bool {
	c.EnsureModelProfiles()
	for _, m := range c.Models {
		if m.ID == modelID {
			c.ActiveModelID = modelID
			c.SyncActiveFields()
			return true
		}
	}
	return false
}

// SingleFileAIScanStats 单日志文件扫描与消噪统计战报
type SingleFileAIScanStats struct {
	ArchiveID            string                     `json:"archive_id"`
	FilePath             string                     `json:"file_path"`
	TotalLinesScanned    int64                      `json:"total_lines_scanned"`
	FileTotalLines       int64                      `json:"file_total_lines,omitempty"`   // 文件真实物理总行数
	ScannedStartLine     int64                      `json:"scanned_start_line,omitempty"` // 扫描子集的物理起始行
	ScannedEndLine       int64                      `json:"scanned_end_line,omitempty"`   // 扫描子集的物理结束行
	FileVersion          string                     `json:"file_version,omitempty"`       // 物理日志文件版本指纹
	MatchedLevelLines    int                        `json:"matched_level_lines"`
	SuppressedNoises     int                        `json:"suppressed_noises"`
	MatchedKnownFaults   int                        `json:"matched_known_faults"` // 已识别已知故障总行数/频次
	FilteredCoreLines    int                        `json:"filtered_core_lines"`
	NoiseSuppressionRate float64                    `json:"noise_suppression_rate"` // 消噪率百分比 (0.0 ~ 100.0)
	DurationMs           int64                      `json:"duration_ms"`
	FromCache            bool                       `json:"from_cache,omitempty"`           // 是否命中二级缓存
	RuleOutdated         bool                       `json:"rule_outdated,omitempty"`        // 规则库是否已更新（提示用户可重新推演）
	RuleVersion          string                     `json:"rule_version,omitempty"`         // 规则库版本指纹
	SaliencyInfoEvents   []PreIncidentSaliencyEvent `json:"saliency_info_events,omitempty"` // 逆向抓取的前序高熵 INFO 诱因

	// 聚类筛选与 Token 预算截断指示
	TotalClusters    int  `json:"total_clusters,omitempty"`    // 检出的聚类总数
	SelectedClusters int  `json:"selected_clusters,omitempty"` // 最终精选注入 Prompt 的事件聚类数
	OmittedClusters  int  `json:"omitted_clusters,omitempty"`  // 因预算或上限折叠省略的聚类数
	IsTruncated      bool `json:"is_truncated,omitempty"`      // 是否因预算保护对聚类或单样本执行了截断

	// 前端驼峰兼容字段
	TotalLines        int64 `json:"totalLines,omitempty"`
	MatchedWarnError  int   `json:"matchedWarnError,omitempty"`
	SuppressedNoise   int   `json:"suppressedNoise,omitempty"`
	MatchedKnownFault int   `json:"matchedKnownFault,omitempty"`
	ClusterCount      int   `json:"clusterCount,omitempty"`
	ScanDurationMs    int64 `json:"scanDurationMs,omitempty"`

	// 覆盖范围警告 (如反向扫描追溯上限截断)
	CoverageWarnings []string `json:"coverage_warnings,omitempty"`
}

// PreIncidentSaliencyEvent 逆向抓取的故障前序关键诱因 INFO 事件
type PreIncidentSaliencyEvent struct {
	EvidenceID string `json:"evidence_id,omitempty"` // 稳定证据溯源 ID (格式: ev_<file>_L<line>)
	LineNumber int64  `json:"line_number"`
	Timestamp  string `json:"timestamp"`
	Category   string `json:"category"` // "CONFIG_LIFECYCLE", "TOPOLOGY", "RESOURCE", "STORAGE", "NETWORK"
	Content    string `json:"content"`
}

// ParamMetricStats 聚类内数值变元的分布与长尾毛刺统计
type ParamMetricStats struct {
	MetricName  string  `json:"metric_name"` // 如 "latency(ms)", "timeout(s)"
	Min         float64 `json:"min"`
	Max         float64 `json:"max"`
	Avg         float64 `json:"avg"`
	Sum         float64 `json:"sum,omitempty"`
	P95         float64 `json:"p95"`                     // 95分位长尾数值 (蓄水池近似估计)
	IsP95Approx bool    `json:"is_p95_approx,omitempty"` // 显式标识 P95 是否为蓄水池采样分位数估计值
	SpikeCount  int     `json:"spike_count,omitempty"`   // 超过判定阈值(如 >1000ms)的尖峰毛刺频次
	Count       int     `json:"count"`                   // 全局精确统计样本总数
	SampleCount int     `json:"sample_count,omitempty"`  // 蓄水池采样样本数 (用于区分真实精确统计与P95近似样本数)
}

// SingleFileAILimits 单文件 AI 智能分析容量限制与安全配额 (Phase 3a)
type SingleFileAILimits struct {
	MaxActiveGlobal         int   `json:"max_active_global"`          // 全局最大并发推演任务数 (默认 3)
	MaxActivePerUser        int   `json:"max_active_per_user"`        // 单用户最大并发推演任务数 (默认 1)
	MaxPendingQueue         int   `json:"max_pending_queue"`          // 排队等待队列容量上限 (默认 16)
	QueueWaitTimeoutSec     int   `json:"queue_wait_timeout_sec"`     // 排队等待最大超时秒数 (默认 15s)
	TotalAnalysisTimeoutSec int   `json:"total_analysis_timeout_sec"` // 单次分析全局端到端总超时 (默认 600s)
	MaxScanCPU              int   `json:"max_scan_cpu"`               // 单次扫描最大核数限制 (默认 min(4, GOMAXPROCS))
	MaxInputBytes           int64 `json:"max_input_bytes"`            // 待扫描单日志文件最大输入字节数 (默认 1GiB)
	MaxTempBytes            int64 `json:"max_temp_bytes"`             // Manager 本地临时存储最大配额 (默认 2GiB)
	MaxResultSizeBytes      int64 `json:"max_result_size_bytes"`      // 单次推演结果最大存储字节数 (默认 10MB)
	CompletedJobTTLSec      int   `json:"completed_job_ttl_sec"`      // 已完成任务保留 TTL (默认 24h = 86400s)
	MaxCompletedJobs        int   `json:"max_completed_jobs"`         // 已完成任务元数据保留总数上限 (默认 1000)
}

// Normalize 对零值或非法配置执行平滑保底归一化
func (l SingleFileAILimits) Normalize() SingleFileAILimits {
	norm := l
	if norm.MaxActiveGlobal <= 0 {
		norm.MaxActiveGlobal = 3
	}
	if norm.MaxActivePerUser <= 0 {
		norm.MaxActivePerUser = 1
	}
	if norm.MaxPendingQueue <= 0 {
		norm.MaxPendingQueue = 16
	}
	if norm.QueueWaitTimeoutSec <= 0 {
		norm.QueueWaitTimeoutSec = 15
	}
	if norm.TotalAnalysisTimeoutSec <= 0 {
		norm.TotalAnalysisTimeoutSec = 600
	}
	gomax := runtime.GOMAXPROCS(0)
	if norm.MaxScanCPU <= 0 || norm.MaxScanCPU > gomax || norm.MaxScanCPU > 4 {
		target := gomax
		if target > 4 {
			target = 4
		}
		if target < 1 {
			target = 1
		}
		norm.MaxScanCPU = target
	}
	if norm.MaxInputBytes <= 0 {
		norm.MaxInputBytes = 1 * 1024 * 1024 * 1024 // 1GiB
	}
	if norm.MaxTempBytes <= 0 {
		norm.MaxTempBytes = 2 * 1024 * 1024 * 1024 // 2GiB
	}
	if norm.MaxResultSizeBytes <= 0 {
		norm.MaxResultSizeBytes = 10 * 1024 * 1024 // 10MB
	}
	if norm.CompletedJobTTLSec <= 0 {
		norm.CompletedJobTTLSec = 86400 // 24h
	}
	if norm.MaxCompletedJobs <= 0 {
		norm.MaxCompletedJobs = 1000
	}
	return norm
}

// SingleFileEvent 表示经清洗、消噪、规则匹配与聚类后的单文件核心异常事件
type SingleFileEvent struct {
	EvidenceID        string  `json:"evidence_id,omitempty"`     // 稳定证据唯一 ID (格式: ev_<file>_L<line>)
	LineNumber        int64   `json:"line_number"`               // 样本捕获首行
	LastLine          int64   `json:"last_line"`                 // 聚类模式在全局末次出现的物理行号 (聚合指标)
	SampleEndLine     int64   `json:"sample_end_line,omitempty"` // 样本本身连续物理行结束号 (多行堆栈折叠)
	StartByte         int64   `json:"start_byte,omitempty"`      // 物理文件起始字节偏移
	EndByte           int64   `json:"end_byte,omitempty"`        // 物理文件结束字节偏移
	FileVersion       string  `json:"file_version,omitempty"`    // 稳定的文件版本指纹
	Level             string  `json:"level"`
	Timestamp         string  `json:"timestamp"`
	EndTimestamp      string  `json:"end_timestamp,omitempty"`
	Content           string  `json:"content"`
	Template          string  `json:"template"`
	Count             int     `json:"count"`
	BurstVelocity     float64 `json:"burst_velocity,omitempty"`      // 突发速率 (次/分)
	AnomalyType       string  `json:"anomaly_type,omitempty"`        // SURGE (突发雪崩), EMERGING (首发涌现), PERIODIC (常态分布)
	IsStackTruncated  bool    `json:"is_stack_truncated,omitempty"`  // 多行堆栈是否超过最大捕获行(25行)而发生了尾部省略
	CapturedLineCount int     `json:"captured_line_count,omitempty"` // 样本实际捕获的物理连续行数

	// 已知故障规则识别关联字段
	RuleID       string `json:"rule_id,omitempty"`
	RuleName     string `json:"rule_name,omitempty"`
	Description  string `json:"description,omitempty"`
	Suggestion   string `json:"suggestion,omitempty"`
	Layer        int    `json:"layer,omitempty"`
	Role         string `json:"role,omitempty"` // origin / symptom
	IsKnownFault bool   `json:"is_known_fault,omitempty"`

	// Phase 2: 参数感知特征
	AffectedEntities []string          `json:"affected_entities,omitempty"` // 提取的关键物理实体 (如 ["/dev/nvme0n1", "10.0.1.5"])
	ParamMetrics     *ParamMetricStats `json:"param_metrics,omitempty"`     // 关键数值变元的分布与长尾毛刺统计
}

// SingleFileAIScanOptions 单文件流式扫描与聚类配置选项
type SingleFileAIScanOptions struct {
	ArchiveID       string  `json:"archive_id,omitempty"`        // 归档包 ID
	StartTime       string  `json:"start_time,omitempty"`        // 起始时间过滤 (如 "2026-09-28 10:00:00")
	EndTime         string  `json:"end_time,omitempty"`          // 结束时间过滤 (如 "2026-09-28 10:30:00")
	TailLines       int     `json:"tail_lines,omitempty"`        // 仅采样末尾最新 N 行 (0 为全量扫描)
	BypassCache     bool    `json:"bypass_cache,omitempty"`      // 是否绕过缓存强制重新扫描与推演
	EnableAgentHops bool    `json:"enable_agent_hops,omitempty"` // 是否允许 Agent 跨文件自主下钻 (Phase 3)
	MaxHops         int     `json:"max_hops,omitempty"`          // 最大跳数限制 (默认 2，上限 3)
	MaxScanCPU      int     `json:"max_scan_cpu,omitempty"`      // 单次扫描最大 CPU 核数限制 (默认 min(4, GOMAXPROCS))
	FaultRules      []*Rule `json:"-"`                           // 可选：传入系统故障规则库进行已知故障匹配
	FileVersion     string  `json:"file_version,omitempty"`      // 远程/上游文件的稳定版本标识 (如 worker 返回的 nanosecond 或内容哈希)
	FileSize        int64   `json:"file_size,omitempty"`         // 远程/上游文件大小
	RuleVersion     string  `json:"rule_version,omitempty"`      // 扫描所使用的规则库指纹/版本

	// Phase 3a: 显式 Artifact 输入 Seam，允许上游/Worker本地扫描成果直接注入，规避向后兼容虚拟文件创建与二次开销
	PrecomputedStats  *SingleFileAIScanStats `json:"-"`
	PrecomputedEvents []SingleFileEvent      `json:"-"`
}

// WorkerScanFileRequest 请求 Worker 节点就地执行结构化日志扫描 (Phase 3a)
type WorkerScanFileRequest struct {
	ArchiveID       string                  `json:"archive_id"`
	ExtractPath     string                  `json:"extract_path"`
	FilePath        string                  `json:"file_path"`
	TargetLevels    []string                `json:"target_levels,omitempty"`
	MaxEvents       int                     `json:"max_events,omitempty"`
	ExpectedVersion string                  `json:"expected_version,omitempty"` // 期望的文件版本指纹 (Size_ModNano)
	ExpectedSize    int64                   `json:"expected_size,omitempty"`    // 期望的文件大小
	RuleVersion     string                  `json:"rule_version,omitempty"`     // 扫描规则库指纹/版本
	Options         SingleFileAIScanOptions `json:"options"`
	NoiseRules      []AINoiseRule           `json:"noise_rules,omitempty"`
	FaultRules      []*Rule                 `json:"fault_rules,omitempty"`
}

// WorkerScanFileResponse Worker 节点就地结构化扫描返回的结果 (Phase 3a)
type WorkerScanFileResponse struct {
	Stats       *SingleFileAIScanStats `json:"stats"`
	Events      []SingleFileEvent      `json:"events"`
	FileVersion string                 `json:"file_version"`
	FileSize    int64                  `json:"file_size"`
	RuleVersion string                 `json:"rule_version,omitempty"`
}

// AgentHopTrace 记录 Agent 自主下钻单跳轨迹 (Phase 3)
type AgentHopTrace struct {
	HopIndex     int    `json:"hop_index"`               // 跳数序号 (1, 2, 3)
	Target       string `json:"target"`                  // 探查目标 (如 osd.2, 192.168.1.10)
	ToolName     string `json:"tool_name"`               // 工具名称 (query_peer_log, list_archive_nodes)
	ResolvedFile string `json:"resolved_file,omitempty"` // 命中的物理日志文件相对路径
	Thought      string `json:"thought"`                 // 模型当步思考动因
	ActionInput  string `json:"action_input"`            // 工具入参 JSON
	Observation  string `json:"observation"`             // 工具返回观测摘要
	LinesMatched int    `json:"lines_matched"`           // 命中的日志行数
	DurationMs   int64  `json:"duration_ms"`             // 该步工具执行耗时
}

// PeerLogEvidence 记录跨文件探查获取到的对端日志物理证据 (用于跨文件出处校验防幻觉)
type PeerLogEvidence struct {
	EvidenceID  string `json:"evidence_id,omitempty"`  // 稳定证据唯一 ID
	StartByte   int64  `json:"start_byte,omitempty"`   // 物理文件起始字节偏移
	EndByte     int64  `json:"end_byte,omitempty"`     // 物理文件结束字节偏移
	FileVersion string `json:"file_version,omitempty"` // 稳定文件版本指纹
	NodeID      string `json:"node_id,omitempty"`      // 节点标识 (如 "192.168.1.10" 或 "osd.2")
	RelPath     string `json:"rel_path"`               // 对端相对路径 (如 "osd.2.log")
	LineNumber  int64  `json:"line_number"`            // 对端物理行号
	Timestamp   string `json:"timestamp"`              // 日志时间戳
	Level       string `json:"level"`                  // 日志级别
	Content     string `json:"content"`                // 日志原始文本
}

// CitationVerificationDetail 单处引用校验明细 (后台留痕)
type CitationVerificationDetail struct {
	OriginalText string `json:"original_text"`         // 原始引文字符串，如 "[出处: L105]" 或 "[证据: ev_xxx]"
	FileTarget   string `json:"file_target,omitempty"` // 引用的目标文件 (主文件或对端文件)
	LineStart    int64  `json:"line_start"`
	LineEnd      int64  `json:"line_end"`
	IsValid      bool   `json:"is_valid"`     // 是否有效
	IsCorrected  bool   `json:"is_corrected"` // 是否静默纠偏
	CorrectedTo  int64  `json:"corrected_to"` // 纠偏后的真实行号 (如 L102)
	Reason       string `json:"reason"`       // 校验留痕说明
}

// CitationVerificationReport 行号真实性防幻觉校验战报
type CitationVerificationReport struct {
	TotalCitations        int                          `json:"total_citations"`
	ValidCitations        int                          `json:"valid_citations"`
	HallucinatedCitations int                          `json:"hallucinated_citations"`
	CorrectedCitations    int                          `json:"corrected_citations"`
	AccuracyRate          float64                      `json:"accuracy_rate"`              // 真实度比率 (0.0% ~ 100.0%)
	LocationQuality       string                       `json:"location_quality"`           // verified, partially_verified, unverified, not_assessed
	AssessmentStatus      string                       `json:"assessment_status"`          // assessed, not_assessed, unknown
	SemanticSupport       string                       `json:"semantic_support,omitempty"` // not_assessed (与位置核验正交，不背书业务推演事实真实性)
	Warnings              []string                     `json:"warnings,omitempty"`         // 引用与范围相关的明确告警
	Details               []CitationVerificationDetail `json:"details,omitempty"`
}

// SingleFileAICachedRecord BoltDB 与内存持久化缓存载荷
type SingleFileAICachedRecord struct {
	CacheKey           string                      `json:"cache_key"`
	ArchiveID          string                      `json:"archive_id"`
	FilePath           string                      `json:"file_path"`
	ModelName          string                      `json:"model_name"`
	RuleVersion        string                      `json:"rule_version"` // 生成推演时的规则库指纹
	AnalyzedAt         time.Time                   `json:"analyzed_at"`
	ExpiresAt          time.Time                   `json:"expires_at,omitempty"`
	ByteSize           int64                       `json:"byte_size,omitempty"`
	Status             string                      `json:"status,omitempty"` // completed
	Stats              SingleFileAIScanStats       `json:"stats"`
	Events             []SingleFileEvent           `json:"events"`
	SaliencyInfoEvents []PreIncidentSaliencyEvent  `json:"saliency_info_events,omitempty"`
	AgentTraces        []AgentHopTrace             `json:"agent_traces,omitempty"`
	PeerEvidences      []PeerLogEvidence           `json:"peer_evidences,omitempty"`
	SystemPrompt       string                      `json:"system_prompt,omitempty"`
	Prompt             string                      `json:"prompt"`
	RawResponse        string                      `json:"raw_response,omitempty"`
	FinalContent       string                      `json:"final_content"`
	CitationReport     *CitationVerificationReport `json:"citation_report,omitempty"`
	CoverageWarnings   []string                    `json:"coverage_warnings,omitempty"`
	AIAnalysis         *AIAnalysisResult           `json:"ai_analysis,omitempty"`
}

// SingleFileAIAnalysisResult 单日志文件 AI 深度分析推演结果
type SingleFileAIAnalysisResult struct {
	Status             string                      `json:"status,omitempty"` // completed, partial, failed
	Stats              SingleFileAIScanStats       `json:"stats"`
	Events             []SingleFileEvent           `json:"events,omitempty"`
	SaliencyInfoEvents []PreIncidentSaliencyEvent  `json:"saliency_info_events,omitempty"`
	AgentTraces        []AgentHopTrace             `json:"agent_traces,omitempty"`
	PeerEvidences      []PeerLogEvidence           `json:"peer_evidences,omitempty"`
	AIAnalysis         *AIAnalysisResult           `json:"ai_analysis"`
	IsExternal         bool                        `json:"is_external"`
	SystemPrompt       string                      `json:"system_prompt,omitempty"`
	Prompt             string                      `json:"prompt,omitempty"`
	RawResponse        string                      `json:"raw_response,omitempty"`
	FinalContent       string                      `json:"final_content,omitempty"`
	FromCache          bool                        `json:"from_cache,omitempty"`
	RuleOutdated       bool                        `json:"rule_outdated,omitempty"`
	RuleVersion        string                      `json:"rule_version,omitempty"`
	CitationReport     *CitationVerificationReport `json:"citation_report,omitempty"`
	CoverageWarnings   []string                    `json:"coverage_warnings,omitempty"`
}

// SingleFileAIChatRequest 单文件推演报告对话追问请求
type SingleFileAIChatRequest struct {
	ArchiveID      string             `json:"archive_id"`
	FilePath       string             `json:"file_path"`
	Question       string             `json:"question"`
	History        []AICopilotMessage `json:"history,omitempty"`
	ContextSummary string             `json:"context_summary,omitempty"`
}
