package ai

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/react"
	"dist-log-analyzer/internal/store"
)

// Service AI 分析与领域知识管理中枢
type Service struct {
	investigator   ArchiveInvestigator
	executionProxy *executionProxy
	store          *store.Store
	mu             sync.RWMutex
	cfg            model.AIConfig
	limits         model.SingleFileAILimits
	client         *Client
	userClients    sync.Map
	assembler      *ContextAssembler
	copilot        *CopilotManager
	archiveCopilot *CopilotManager
	cacheMgr       *SingleFileAICacheManager
	orchestrator   *CopilotOrchestrator
	modelRouter    *ModelRouter
}

// NewService 初始化 AI Service
func NewService(s *store.Store, defaultCfg model.AIConfig) (*Service, error) {
	defaultCfg = cloneAIConfig(defaultCfg)
	copilotMgr := newScopedCopilotManager("diagnosis", s)

	svc := &Service{
		executionProxy: &executionProxy{},
		store:          s,
		cfg:            defaultCfg,
		copilot:        copilotMgr,
		archiveCopilot: newScopedCopilotManager("archive", s),
		cacheMgr:       NewSingleFileAICacheManager(s),
		modelRouter:    NewModelRouter(),
	}
	svc.orchestrator = NewCopilotOrchestrator(s, svc)

	// 1. 从 store 尝试加载用户自定义配置，若无则初始化默认值
	if savedCfg, err := s.GetAIConfig(); err == nil && savedCfg != nil {
		svc.cfg = *savedCfg
	} else {
		_ = s.SaveAIConfig(&svc.cfg)
	}

	// 2. 检查并初始化专有术语词典
	glossary, err := s.GetAIGlossary()
	if err != nil || len(glossary) == 0 {
		glossary = GetDefaultGlossary()
		_ = s.SaveAIGlossary(glossary)
	}

	// 3. 检查并初始化误报抑制规则
	noiseRules, err := s.GetAINoiseRules()
	if err != nil || len(noiseRules) == 0 {
		noiseRules = GetDefaultNoiseRules()
		_ = s.SaveAINoiseRules(noiseRules)
	}

	// 4. 初始化 Client 与 Assembler
	if strings.TrimSpace(svc.cfg.BaseURL) == "" && len(svc.cfg.Models) > 0 {
		svc.cfg.SyncActiveFields()
	}
	svc.client = svc.newClient(svc.cfg)
	svc.assembler = NewContextAssembler(AssemblerOptions{
		GlossaryTerms: glossary,
		NoiseRules:    noiseRules,
	})

	return svc, nil
}

// GetOrchestrator 获取 Copilot 编排器
func (s *Service) GetOrchestrator() *CopilotOrchestrator {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.orchestrator
}

// GetModelRouter 获取多模型分组路由器
func (s *Service) GetModelRouter() *ModelRouter {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.modelRouter
}

// ReloadKnowledge 重新加载知识库 (术语、流程、误报规则)
func (s *Service) ReloadKnowledge() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	glossary, _ := s.store.GetAIGlossary()
	noiseRules, _ := s.store.GetAINoiseRules()

	s.assembler = NewContextAssembler(AssemblerOptions{
		GlossaryTerms: glossary,
		NoiseRules:    noiseRules,
	})
	return nil
}

// UpdateConfig 更新 AI 配置并重启客户端
func (s *Service) UpdateConfig(cfg model.AIConfig) error {
	cfg = cloneAIConfig(cfg)
	if !cfg.IsConfigured() && len(cfg.Models) > 0 {
		cfg.SyncActiveFields()
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.store != nil {
		if err := s.store.SaveAIConfig(&cfg); err != nil {
			return err
		}
	}
	s.cfg = cfg
	s.client = s.newClient(cfg)
	return nil
}

// GetConfig 获取系统全局默认配置
func (s *Service) GetConfig() model.AIConfig {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneAIConfig(s.cfg)
}

// IsArchiveCopilotBtnVisible 获取系统全局当前是否对普通用户显示归档列表 Copilot 按钮
func (s *Service) IsArchiveCopilotBtnVisible() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.IsArchiveCopilotBtnVisible()
}

// SetLimits 配置单文件 AI 容量限制与安全配额
func (s *Service) SetLimits(limits model.SingleFileAILimits) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limits = limits.Normalize()
}

// GetLimits 获取当前单文件 AI 容量限制与安全配额
func (s *Service) GetLimits() model.SingleFileAILimits {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.limits
}

// GetEffectiveRuleVersion 获取当前系统生效的消噪规则与故障规则的指纹版本
func (s *Service) GetEffectiveRuleVersion() string {
	var activeNoiseRules []model.AINoiseRule
	var faultRules []*model.Rule
	if s.store != nil {
		if freshRules, rErr := s.store.GetAINoiseRules(); rErr == nil {
			activeNoiseRules = freshRules
		}
		if rulesList, rErr := s.store.ListRules(); rErr == nil {
			faultRules = rulesList
		}
	}
	return CalculateRuleVersion(activeNoiseRules, faultRules)
}

// GetEffectiveConfig 获取指定用户的生效配置 (优先用户隔离配置，若未设置则回退至系统全局配置)
func (s *Service) GetEffectiveConfig(username string) (model.AIConfig, bool) {
	if s.store != nil && strings.TrimSpace(username) != "" {
		if cfg, isCustom, err := s.store.GetEffectiveAIConfig(username); err == nil && cfg != nil {
			return cloneAIConfig(*cfg), isCustom
		}
	}
	if s.store == nil {
		if value, ok := s.userClients.Load(username); ok {
			if client, ok := value.(*Client); ok && client.cfg.IsConfigured() {
				return cloneAIConfig(client.cfg), true
			}
		}
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	return cloneAIConfig(s.cfg), false
}

// UpdateUserConfig 更新指定用户的个性化 AI 配置并刷新客户端缓存
func (s *Service) UpdateUserConfig(username string, cfg model.AIConfig) error {
	cfg = cloneAIConfig(cfg)
	if strings.TrimSpace(username) == "" {
		return fmt.Errorf("username cannot be empty")
	}
	if !cfg.IsConfigured() && len(cfg.Models) > 0 {
		cfg.SyncActiveFields()
	}
	if !cfg.IsConfigured() {
		return s.DeleteUserConfig(username)
	}
	if s.store != nil {
		if err := s.store.SaveUserAIConfig(username, &cfg); err != nil {
			return err
		}
	}
	s.userClients.Store(username, s.newClient(cfg))
	return nil
}

// DeleteUserConfig 删除指定用户的个性化 AI 配置 (恢复继承系统全局配置)
func (s *Service) DeleteUserConfig(username string) error {
	if strings.TrimSpace(username) == "" {
		return fmt.Errorf("username cannot be empty")
	}
	if s.store != nil {
		if err := s.store.DeleteUserAIConfig(username); err != nil {
			return err
		}
	}
	s.userClients.Delete(username)
	return nil
}

// getClientForUser 获取针对特定用户的专属或兜底 Client 与 Config
func (s *Service) getClientForUser(username string) (*Client, model.AIConfig) {
	cfg, custom := s.GetEffectiveConfig(username)
	if custom {
		if val, ok := s.userClients.Load(username); ok {
			if c, ok := val.(*Client); ok && reflect.DeepEqual(c.cfg, cfg) {
				return c, cloneAIConfig(c.cfg)
			}
		}
		c := s.newClient(cfg)
		s.userClients.Store(username, c)
		return c, cfg
	}

	// 回退至系统全局 Client
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.client == nil || !reflect.DeepEqual(s.client.cfg, cfg) {
		return s.newClient(cfg), cfg
	}
	return s.client, cloneAIConfig(s.cfg)
}

// StreamAnalyzeReport 执行针对特定报告的流式 AI 诊断 (兼容老接口，使用系统全局配置)
func (s *Service) StreamAnalyzeReport(ctx context.Context, rep *model.DiagnosisReport, onChunk StreamCallback) (*model.AIAnalysisResult, error) {
	return s.StreamAnalyzeReportForUser(ctx, "", rep, onChunk)
}

// StreamAnalyzeReportForUser 执行针对特定用户配置与报告的流式 AI 诊断 (多租户配置隔离)
func (s *Service) StreamAnalyzeReportForUser(ctx context.Context, username string, rep *model.DiagnosisReport, onChunk StreamCallback) (*model.AIAnalysisResult, error) {
	var anomalies []model.MetricAnomaly
	if s.store != nil && rep != nil && rep.ArchiveID != "" {
		if arc, err := s.store.GetArchive(rep.ArchiveID); err == nil && arc != nil && arc.ExtractPath != "" {
			anomalies = s.scanMetricAnomalies(arc.ExtractPath)
		}
	}
	return s.StreamAnalyzeReportWithOptions(ctx, username, rep, anomalies, onChunk)
}

// StreamAnalyzeReportWithOptions 结合关联指标毛刺执行流式 AI 诊断
func (s *Service) StreamAnalyzeReportWithOptions(ctx context.Context, username string, rep *model.DiagnosisReport, anomalies []model.MetricAnomaly, onChunk StreamCallback) (*model.AIAnalysisResult, error) {
	client, cfg := s.getClientForUser(username)

	s.mu.RLock()
	assembler := s.assembler
	s.mu.RUnlock()

	// 1. 装配高纯度上下文与 Prompt (集成指标毛刺与缓存友好结构)
	asm := assembler.AssembleWithOptions(rep, anomalies)

	var fullOutput strings.Builder
	streamWrapper := func(chunk string) error {
		fullOutput.WriteString(chunk)
		return onChunk(chunk)
	}

	startTime := time.Now()
	outcome, err := client.StreamChatWithOutcome(ctx, asm.Prompt, asm, streamWrapper)
	if err == nil && outcome != nil && !outcome.Completed && outcome.Status == "failed" {
		err = errors.New("stream chat failed")
	}

	rawMarkdown := fullOutput.String()

	// 读取真实 Token 统计与 Prompt Cache 命中指标
	usage := TokenUsage{}
	if outcome != nil {
		usage = outcome.Usage
	}
	promptTokens := len(asm.Prompt) / 4
	if usage.PromptTokens > 0 {
		promptTokens = usage.PromptTokens
	}
	completionTokens := len(rawMarkdown) / 4
	if usage.CompletionTokens > 0 {
		completionTokens = usage.CompletionTokens
	}

	// 构造持久化分析结果
	result := &model.AIAnalysisResult{
		Status:           "completed",
		ModelName:        outcomeModel(outcome, cfg.Model),
		IgnoredNoises:    asm.IgnoredNoises,
		MetricAnomalies:  anomalies,
		CacheHitTokens:   usage.PromptCacheHitTokens,
		RawMarkdown:      rawMarkdown,
		AnalyzedAt:       time.Now(),
		PromptTokens:     promptTokens,
		CompletionTokens: completionTokens,
	}

	if outcome != nil && !outcome.Completed {
		result.Status = outcome.Status
	}
	if err != nil {
		result.Status = "failed"
		if rawMarkdown == "" {
			return nil, err
		}
	}

	// 解析结构化专家行动建议与根因置信度
	suggestedActions, confidence := ParseStructuredActions(rawMarkdown)
	result.SuggestedActions = suggestedActions
	result.Confidence = confidence
	if len(suggestedActions) > 0 {
		var actionPlan []string
		for _, a := range suggestedActions {
			actionPlan = append(actionPlan, fmt.Sprintf("%s: %s", a.Title, a.Command))
		}
		result.ActionPlan = actionPlan
	}

	// 提取根因推断摘要
	if len(asm.CleanedEvents) > 0 {
		result.RootCause = asm.CleanedEvents[0].RuleName + " (" + asm.CleanedEvents[0].MatchedContent + ")"
		result.PropagationChain = []string{
			"节点告警: " + asm.CleanedEvents[0].RuleName,
			"业务超时",
		}
	} else {
		result.RootCause = "未检出高危分布式系统故障"
	}

	_ = startTime // 预留指标采集
	return result, nil
}

// scanMetricAnomalies 遍历日志归档解压目录扫描潜在的指标时序突变 (如 iostat 瓶颈)
func (s *Service) scanMetricAnomalies(extractPath string) []model.MetricAnomaly {
	var results []model.MetricAnomaly
	if extractPath == "" {
		return results
	}
	_ = filepath.Walk(extractPath, func(path string, info os.FileInfo, err error) error {
		if err != nil || info == nil || info.IsDir() {
			return nil
		}
		name := strings.ToLower(info.Name())
		if strings.Contains(name, "iostat") {
			spikes, err := ExtractCriticalSpikesFromFile(path, 10)
			if err == nil && len(spikes) > 0 {
				for i := range spikes {
					if rel, relErr := filepath.Rel(extractPath, path); relErr == nil {
						spikes[i].SourceFile = filepath.ToSlash(rel)
					}
				}
				results = append(results, spikes...)
			}
			if len(results) >= 20 {
				return io.EOF
			}
		}
		return nil
	})
	return results
}

// StreamCopilotChat 触发交互式多轮排障 Copilot 问答 (兼容老接口)
func (s *Service) StreamCopilotChat(ctx context.Context, archiveID string, userMsg string, onChunk StreamCallback) error {
	return s.StreamCopilotChatForUser(ctx, "", archiveID, userMsg, onChunk)
}

// StreamCopilotChatForUser 针对特定用户身份触发交互式多轮排障 Copilot 问答 (会话与模型配置双重隔离)
func (s *Service) StreamCopilotChatForUser(ctx context.Context, username string, archiveID string, userMsg string, onChunk StreamCallback) error {
	ctx = s.investigationContext(ctx, username, archiveID, "")
	client, _ := s.getClientForUser(username)

	s.mu.RLock()
	assembler := s.assembler
	copilot := s.copilot
	s.mu.RUnlock()

	return copilot.StreamCopilotChatForUser(ctx, client, s.store, assembler, username, archiveID, userMsg, onChunk)
}

// GetCopilotHistory 获取指定归档包的历史问答记录 (兼容老接口)
func (s *Service) GetCopilotHistory(archiveID string) []model.AICopilotMessage {
	return s.GetCopilotHistoryForUser("", archiveID)
}

// GetCopilotHistoryForUser 获取指定用户在指定归档包上的历史问答记录
func (s *Service) GetCopilotHistoryForUser(username string, archiveID string) []model.AICopilotMessage {
	s.mu.RLock()
	copilot := s.copilot
	s.mu.RUnlock()

	return copilot.GetHistoryForUser(username, archiveID)
}

// ClearCopilotHistory 清空指定归档包的历史对话 (兼容老接口)
func (s *Service) ClearCopilotHistory(archiveID string) {
	s.ClearCopilotHistoryForUser("", archiveID)
}

// ClearCopilotHistoryForUser 清空指定用户在指定归档包上的历史对话
func (s *Service) ClearCopilotHistoryForUser(username string, archiveID string) {
	s.mu.RLock()
	copilot := s.copilot
	s.mu.RUnlock()

	copilot.ClearSessionForUser(username, archiveID)
}

// ExportCopilotMarkdownReport 导出指定归档或文件的 Markdown 复盘报告 (带故障排查复盘摘要卡片)
func (s *Service) ExportCopilotMarkdownReport(username, archiveID, filePath string) (string, error) {
	s.mu.RLock()
	copilot := s.copilot
	st := s.store
	s.mu.RUnlock()

	var report *model.DiagnosisReport
	if st != nil && archiveID != "" {
		report, _ = st.GetReport(archiveID)
	}

	if copilot == nil {
		return "", fmt.Errorf("copilot manager is nil")
	}

	return copilot.ExportMarkdownReport(username, archiveID, filePath, report), nil
}

// GetCopilotSessionData 获取指定用户在特定目标上的会话状态数据
func (s *Service) GetCopilotSessionData(username, archiveID, filePath string) *CopilotSession {
	s.mu.RLock()
	copilot := s.copilot
	s.mu.RUnlock()
	if copilot == nil {
		return nil
	}
	return copilot.GetOrCreateFileSession(username, archiveID, filePath)
}

// SingleFileLLMStartInfo 描述单文件分析与外部大模型交互的启动信息
type SingleFileLLMStartInfo struct {
	IsExternal   bool   `json:"is_external"`
	Provider     string `json:"provider"`
	Model        string `json:"model"`
	BaseURL      string `json:"base_url"`
	SystemPrompt string `json:"system_prompt,omitempty"`
	Prompt       string `json:"prompt"`
	FromCache    bool   `json:"from_cache,omitempty"`
}

// SingleFileAICallbacks 单文件 AI 分析全生命周期回调
type SingleFileAICallbacks struct {
	OnScanComplete     func(duration time.Duration, bytesScanned int64) error
	OnStats            func(stats model.SingleFileAIScanStats) error
	OnEvents           func(events []SingleFileEvent) error
	OnLLMStart         func(info SingleFileLLMStartInfo) error
	OnFirstToken       func()
	OnChunk            StreamCallback
	OnAgentThought     func(thought string, hop int) error
	OnAgentAction      func(action, input string, hop int) error
	OnAgentObservation func(observation string, hop int) error
}

// StreamAnalyzeSingleFileForUser 执行针对单个日志文件的误报白名单过滤与全量告警级别 AI 深度推演 (向下兼容)
func (s *Service) StreamAnalyzeSingleFileForUser(
	ctx context.Context,
	username string,
	fullPath string,
	relPath string,
	levels []string,
	onStats func(stats model.SingleFileAIScanStats) error,
	onChunk StreamCallback,
) (*model.SingleFileAIAnalysisResult, error) {
	return s.StreamAnalyzeSingleFileWithCallbacks(ctx, username, fullPath, relPath, levels, SingleFileAICallbacks{
		OnStats: onStats,
		OnChunk: onChunk,
	})
}

// StreamAnalyzeSingleFileWithCallbacks 执行针对单文件的白名单消噪与大模型深度推演 (支持交互事件监听)
func (s *Service) StreamAnalyzeSingleFileWithCallbacks(
	ctx context.Context,
	username string,
	fullPath string,
	relPath string,
	levels []string,
	cbs SingleFileAICallbacks,
) (*model.SingleFileAIAnalysisResult, error) {
	return s.StreamAnalyzeSingleFileWithOptions(ctx, username, fullPath, relPath, levels, model.SingleFileAIScanOptions{}, cbs)
}

// SingleFileExecutionSnapshot 封装单文件推演执行与缓存 Identity 计算所需的全部静态/动态上下文快照
type SingleFileExecutionSnapshot struct {
	Client              *Client
	Cfg                 model.AIConfig
	NoiseIndex          *NoiseIndex
	ActiveNoiseRules    []model.AINoiseRule
	FaultRules          []*model.Rule
	RuleVersion         string
	Terms               []model.AIGlossaryTerm
	KnowledgeVersion    string
	EffectiveTemp       string
	EffectiveOutput     int
	PromptSchemaVersion string
	CacheKey            string
}

func (s *Service) captureExecutionSnapshot(
	username string,
	archiveID string,
	relPath string,
	fileVersion string,
	levels []string,
	opts model.SingleFileAIScanOptions,
) SingleFileExecutionSnapshot {
	client, cfg := s.getClientForUser(username)

	s.mu.RLock()
	noiseIndex := s.assembler.noiseIndex
	terms := s.assembler.terms
	s.mu.RUnlock()

	var activeNoiseRules []model.AINoiseRule
	if s.store != nil {
		if freshRules, rErr := s.store.GetAINoiseRules(); rErr == nil {
			noiseIndex = NewNoiseIndex(freshRules)
			activeNoiseRules = freshRules
		}
	}

	faultRules := opts.FaultRules
	if s.store != nil && len(faultRules) == 0 {
		if rulesList, rErr := s.store.ListRules(); rErr == nil && len(rulesList) > 0 {
			faultRules = rulesList
		}
	}

	ruleVersion := CalculateRuleVersion(activeNoiseRules, faultRules)
	knowledgeVersion := CalculateKnowledgeVersion(terms)
	// Cache identity follows saved configuration, independent of metadata cache warmup.
	effectiveOutput := effectiveOutputForSpec(cfg, ModelSpec{ContextWindow: cfg.ContextWindow, MaxOutputTokens: 8192})
	effectiveTemp := strconv.FormatFloat(cfg.GetEffectiveTemperature(), 'g', -1, 64)

	cacheKey := BuildSingleFileInferenceCacheKey(SingleFileInferenceCacheParams{
		APIProxy:            cfg.APIProxy,
		RuntimeID:           cfg.RuntimeID,
		ExecutorID:          cfg.ExecutorID,
		ArchiveID:           archiveID,
		Username:            username,
		RelPath:             relPath,
		FileVersion:         fileVersion,
		Levels:              levels,
		Options:             opts,
		RuleVersion:         ruleVersion,
		Provider:            client.cfg.Provider,
		BaseURL:             client.cfg.BaseURL,
		ModelName:           cfg.Model,
		EffectiveTemp:       effectiveTemp,
		EffectiveOutput:     effectiveOutput,
		ContextWindow:       cfg.ContextWindow,
		KnowledgeVersion:    knowledgeVersion,
		PromptSchemaVersion: PromptSchemaVersion,
		EnableAgentHops:     opts.EnableAgentHops,
		MaxHops:             opts.MaxHops,
	})

	return SingleFileExecutionSnapshot{
		Client:              client,
		Cfg:                 cfg,
		NoiseIndex:          noiseIndex,
		ActiveNoiseRules:    activeNoiseRules,
		FaultRules:          faultRules,
		RuleVersion:         ruleVersion,
		Terms:               terms,
		KnowledgeVersion:    knowledgeVersion,
		EffectiveTemp:       effectiveTemp,
		EffectiveOutput:     effectiveOutput,
		PromptSchemaVersion: PromptSchemaVersion,
		CacheKey:            cacheKey,
	}
}

// BuildInferenceCacheIdentity 构造与 Service 执行阶段完全一致的单文件 AI 推理缓存 Key
func (s *Service) BuildInferenceCacheIdentity(
	username string,
	archiveID string,
	relPath string,
	fileVersion string,
	levels []string,
	opts model.SingleFileAIScanOptions,
) string {
	return s.captureExecutionSnapshot(username, archiveID, relPath, fileVersion, levels, opts).CacheKey
}

// StreamAnalyzeSingleFileWithOptions 支持时间范围过滤、尾部采样与多行折叠的高级单文件 AI 推演
func (s *Service) StreamAnalyzeSingleFileWithOptions(
	ctx context.Context,
	username string,
	fullPath string,
	relPath string,
	levels []string,
	opts model.SingleFileAIScanOptions,
	cbs SingleFileAICallbacks,
) (*model.SingleFileAIAnalysisResult, error) {
	ctx = s.investigationContext(ctx, username, opts.ArchiveID, relPath)
	var fileSize int64 = 0
	var modTimeNano int64 = 0
	if fi, sErr := os.Stat(fullPath); sErr == nil {
		fileSize = fi.Size()
		modTimeNano = fi.ModTime().UnixNano()
	}

	fileVersion := opts.FileVersion
	if fileVersion == "" {
		fileVersion = fmt.Sprintf("%d_%d", fileSize, modTimeNano)
	}

	// 捕获统一执行与缓存快照 (杜绝重复读取与竞态)
	snap := s.captureExecutionSnapshot(username, opts.ArchiveID, relPath, fileVersion, levels, opts)
	client := snap.Client
	cfg := snap.Cfg
	noiseIndex := snap.NoiseIndex
	terms := snap.Terms
	opts.FaultRules = snap.FaultRules
	currentRuleVersion := snap.RuleVersion
	cacheKey := snap.CacheKey

	// 0. 检索二级缓存 (若未指定 BypassCache 且非强制刷新)
	if !opts.BypassCache && s.cacheMgr != nil && cacheKey != "" {
		if ctx != nil && ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if cachedRec, hit := s.cacheMgr.Get(cacheKey); hit && cachedRec != nil {
			ruleOutdated := cachedRec.RuleVersion != "" && cachedRec.RuleVersion != currentRuleVersion
			cachedStats := cachedRec.Stats
			cachedStats.FromCache = true
			cachedStats.RuleOutdated = ruleOutdated
			// 保留缓存生成时的原始 RuleVersion 元数据，严禁静默覆盖为当前规则版本

			if cbs.OnStats != nil {
				if err := cbs.OnStats(cachedStats); err != nil {
					return nil, err
				}
			}
			if cbs.OnEvents != nil {
				if err := cbs.OnEvents(cachedRec.Events); err != nil {
					return nil, err
				}
			}
			rawResp := cachedRec.RawResponse
			if rawResp == "" {
				if cachedRec.AIAnalysis != nil && cachedRec.AIAnalysis.RawMarkdown != "" {
					rawResp = cachedRec.AIAnalysis.RawMarkdown
				} else {
					rawResp = cachedRec.FinalContent
				}
			}

			if cbs.OnLLMStart != nil {
				if err := cbs.OnLLMStart(SingleFileLLMStartInfo{
					IsExternal:   client.cfg.IsConfigured(),
					Provider:     client.cfg.Provider,
					Model:        cfg.Model,
					BaseURL:      client.cfg.BaseURL,
					SystemPrompt: cachedRec.SystemPrompt,
					Prompt:       cachedRec.Prompt,
					FromCache:    true,
				}); err != nil {
					return nil, err
				}
			}
			if len(cachedRec.AgentTraces) > 0 {
				for _, trace := range cachedRec.AgentTraces {
					if cbs.OnAgentThought != nil && trace.Thought != "" {
						if err := cbs.OnAgentThought(trace.Thought, trace.HopIndex); err != nil {
							return nil, err
						}
					}
					if cbs.OnAgentAction != nil && trace.ToolName != "" {
						if err := cbs.OnAgentAction(trace.ToolName, trace.ActionInput, trace.HopIndex); err != nil {
							return nil, err
						}
					}
					if cbs.OnAgentObservation != nil && trace.Observation != "" {
						if err := cbs.OnAgentObservation(trace.Observation, trace.HopIndex); err != nil {
							return nil, err
						}
					}
				}
			}
			if cbs.OnChunk != nil {
				if err := cbs.OnChunk(cachedRec.FinalContent); err != nil {
					return nil, err
				}
			}

			status := cachedRec.Status
			if status == "" {
				status = "completed"
			}

			return &model.SingleFileAIAnalysisResult{
				Status:           status,
				Stats:            cachedStats,
				Events:           cachedRec.Events,
				IsExternal:       client.cfg.IsConfigured(),
				SystemPrompt:     cachedRec.SystemPrompt,
				Prompt:           cachedRec.Prompt,
				RawResponse:      rawResp,
				FinalContent:     cachedRec.FinalContent,
				FromCache:        true,
				RuleOutdated:     ruleOutdated,
				RuleVersion:      cachedRec.RuleVersion,
				CitationReport:   cachedRec.CitationReport,
				CoverageWarnings: cachedRec.CoverageWarnings,
				AgentTraces:      cachedRec.AgentTraces,
				PeerEvidences:    cachedRec.PeerEvidences,
				AIAnalysis:       cachedRec.AIAnalysis,
			}, nil
		}
	}

	// 继承或分配单次推演整体 Deadline (保证 download -> scan -> agent/synthesis 共享单一生命周期)
	// 关键修复: 总是取 cfg.TimeoutSec 与父 Context 现有 Deadline 的最小值，杜绝长父超时绕过短预算，且绝不延长已有生命周期
	timeout := 300 * time.Second
	if cfg.TimeoutSec > 0 {
		timeout = time.Duration(cfg.TimeoutSec) * time.Second
	}
	targetDeadline := time.Now().Add(timeout)
	if existingDeadline, hasDeadline := ctx.Deadline(); hasDeadline {
		if existingDeadline.Before(targetDeadline) {
			targetDeadline = existingDeadline
		}
	}
	var cancel context.CancelFunc
	ctx, cancel = context.WithDeadline(ctx, targetDeadline)
	defer cancel()

	// 1. 扫描、初筛告警行并联动白名单消噪，随后匹配已知故障与 Drain 聚类分析 (支持 Scan Artifact 缓存)
	scanKey := GenerateScanCacheKey(opts.ArchiveID, username, relPath, fileVersion, levels, opts, currentRuleVersion)
	var stats *model.SingleFileAIScanStats
	var events []model.SingleFileEvent
	if opts.PrecomputedStats != nil {
		// 校验预计算扫描所使用的规则版本是否与当前生效的规则版本一致 (防中途规则变更导致缓存投毒/打错标签)
		if opts.PrecomputedStats.RuleVersion != "" && opts.PrecomputedStats.RuleVersion != currentRuleVersion {
			return nil, fmt.Errorf("规则版本冲突: 预计算结果扫描规则版本 (%s) 与当前规则版本 (%s) 不一致", opts.PrecomputedStats.RuleVersion, currentRuleVersion)
		}
		if opts.RuleVersion != "" && opts.RuleVersion != currentRuleVersion {
			return nil, fmt.Errorf("规则版本冲突: 扫描参数规则版本 (%s) 与当前规则版本 (%s) 不一致", opts.RuleVersion, currentRuleVersion)
		}
		stats = opts.PrecomputedStats
		events = opts.PrecomputedEvents
		if stats.RuleVersion == "" {
			stats.RuleVersion = currentRuleVersion
		}
		if s.cacheMgr != nil && scanKey != "" {
			s.cacheMgr.PutScanArtifact(&SingleFileScanArtifact{
				ScanKey:     scanKey,
				ArchiveID:   opts.ArchiveID,
				FilePath:    relPath,
				FileVersion: fileVersion,
				RuleVersion: stats.RuleVersion,
				Stats:       *stats,
				Events:      events,
			})
		}
	} else if !opts.BypassCache && s.cacheMgr != nil && scanKey != "" {
		if artifact, hit := s.cacheMgr.GetScanArtifact(scanKey); hit && artifact != nil {
			stats = &artifact.Stats
			events = artifact.Events
		}
	}

	if stats == nil {
		// 本地日志扫描前源文件元数据与体积校验 (防解析后文件被截断/轮转/超限)
		fiBefore, statErr := os.Stat(fullPath)
		if statErr != nil || fiBefore.IsDir() {
			return nil, fmt.Errorf("日志文件不存在或为目录: %s", fullPath)
		}
		s.mu.RLock()
		maxInput := s.limits.MaxInputBytes
		s.mu.RUnlock()
		if maxInput <= 0 {
			maxInput = 1 * 1024 * 1024 * 1024
		}
		if fiBefore.Size() > maxInput {
			return nil, fmt.Errorf("日志文件大小 (%d 字节) 超过最大输入限制 (%d 字节)", fiBefore.Size(), maxInput)
		}
		if opts.FileSize > 0 && fiBefore.Size() != opts.FileSize {
			return nil, fmt.Errorf("本地日志文件大小在扫描前发生突变 (期望: %d, 实际: %d)", opts.FileSize, fiBefore.Size())
		}
		curVer := fmt.Sprintf("%d_%d", fiBefore.Size(), fiBefore.ModTime().UnixNano())
		if fileVersion != "" && !strings.HasPrefix(fileVersion, "content_") {
			var expectedSz, expectedNano int64
			n, _ := fmt.Sscanf(strings.TrimPrefix(fileVersion, "v_"), "%d_%d", &expectedSz, &expectedNano)
			if n == 2 {
				if fiBefore.Size() != expectedSz || fiBefore.ModTime().UnixNano() != expectedNano {
					return nil, fmt.Errorf("本地日志文件在扫描前发生版本变更 (期望: %s, 实际: %s)", fileVersion, curVer)
				}
			}
		}

		scanStart := time.Now()
		var scanBytes int64
		scanRecorded := false
		if cbs.OnScanComplete != nil {
			defer func() {
				if !scanRecorded {
					_ = cbs.OnScanComplete(time.Since(scanStart), scanBytes)
				}
			}()
		}
		var sErr error
		stats, events, sErr = ScanAndFilterSingleFileWithOptions(ctx, fullPath, relPath, levels, noiseIndex, 150, opts)
		if sErr != nil {
			return nil, fmt.Errorf("单日志文件扫描消噪失败: %w", sErr)
		}
		scanBytes = fiBefore.Size()
		scanDur := time.Since(scanStart)
		if cbs.OnScanComplete != nil {
			scanRecorded = true
			if scErr := cbs.OnScanComplete(scanDur, scanBytes); scErr != nil {
				return nil, scErr
			}
		}

		// 扫描后源文件一致性校验 (防读取期间文件被截断/轮转变异)
		fiAfter, statErrAfter := os.Stat(fullPath)
		if statErrAfter != nil || fiAfter.Size() != fiBefore.Size() || fiAfter.ModTime().UnixNano() != fiBefore.ModTime().UnixNano() {
			return nil, fmt.Errorf("本地日志文件在扫描期间发生变更或轮转 (前: %d/%d, 后: %d/%d)",
				fiBefore.Size(), fiBefore.ModTime().UnixNano(), fiAfter.Size(), fiAfter.ModTime().UnixNano())
		}

		stats.RuleVersion = currentRuleVersion
		if s.cacheMgr != nil && scanKey != "" {
			s.cacheMgr.PutScanArtifact(&SingleFileScanArtifact{
				ScanKey:     scanKey,
				ArchiveID:   opts.ArchiveID,
				FilePath:    relPath,
				FileVersion: fileVersion,
				RuleVersion: currentRuleVersion,
				Stats:       *stats,
				Events:      events,
			})
		}
	}

	// Compute all non-evidence costs before clipping the evidence prompt.
	tokenMgr := GetDefaultTokenSpecManager()
	spec := client.resolveModelSpec(ctx)
	systemPrompt := RenderSingleFileSystemPromptForBudget(spec.ContextWindow)
	sysTokens := tokenMgr.EstimateTokens(systemPrompt)

	toolsPromptCost := 0
	archivePath := ""
	if opts.EnableAgentHops {
		if opts.ArchiveID != "" && s.store != nil {
			if arc, aErr := s.store.GetArchive(opts.ArchiveID); aErr == nil && arc != nil {
				// 关键修复: 若归档位于远程 Worker 存储节点，ExtractPath 属于远端，Manager 本地严禁读取巧合路径！
				if arc.StorageNodeID == "manager_primary" || (arc.StorageNodeIP == "" && arc.StorageNodePort == 0) {
					archivePath = arc.ExtractPath
					if archivePath == "" {
						archivePath = s.store.GetUserExtractDir(arc.Username, arc.ID)
					}
				}
			}
		} else if opts.ArchiveID == "" && strings.HasSuffix(filepath.Clean(fullPath), filepath.Clean(relPath)) {
			archivePath = strings.TrimSuffix(filepath.Clean(fullPath), filepath.Clean(relPath))
			archivePath = strings.TrimRight(archivePath, string(os.PathSeparator))
		}
		if archivePath != "" {
			if shared := investigationPrompt(ctx); shared != "" {
				toolsPromptCost = client.EstimateTextTokens(shared)
			} else {
				nodeIndex, _ := BuildArchiveNodeIndex(archivePath)
				toolsPromptCost = client.EstimateTextTokens(RenderReActToolsPrompt(archivePath, nodeIndex))
			}
		}
	}

	effectiveOutput := client.effectiveOutput()
	reserve := 512
	prompt := RenderSingleFilePromptWithBudget(relPath, stats, events, terms, cfg.Model, tokenMgr,
		SingleFilePromptBudget{ContextWindow: spec.ContextWindow, OutputTokens: effectiveOutput, OverheadTokens: toolsPromptCost + reserve})
	dynamicTokens := client.EstimateTextTokens(prompt)

	// Publish the final selection statistics only after adaptive clipping.
	if cbs.OnStats != nil {
		if err := cbs.OnStats(*stats); err != nil {
			return nil, err
		}
	}
	if cbs.OnEvents != nil {
		if err := cbs.OnEvents(events); err != nil {
			return nil, err
		}
	}

	// Pre-LLM Guard: keep the physical model limit as the final authority.
	totalRequired := sysTokens + dynamicTokens + toolsPromptCost + effectiveOutput + reserve
	if totalRequired > spec.ContextWindow {
		return nil, &ModelContextExceededError{
			ModelName:       cfg.Model,
			ContextWindow:   spec.ContextWindow,
			ContextSource:   spec.Source,
			SystemTokens:    sysTokens,
			PromptTokens:    dynamicTokens + toolsPromptCost,
			RequestedOutput: effectiveOutput,
			Reserve:         reserve,
			TotalEstimated:  totalRequired,
		}
	}

	var fullOutput strings.Builder
	streamWrapper := func(chunk string) error {
		fullOutput.WriteString(chunk)
		if cbs.OnChunk != nil {
			return cbs.OnChunk(chunk)
		}
		return nil
	}

	isExternal := client.cfg.IsConfigured()
	if !isExternal {
		return nil, fmt.Errorf("未配置外部大模型服务地址 (BaseURL)，请在系统【AI 设置】中配置可用的大模型服务")
	}

	// 5. 触发大模型交互启动事件
	if cbs.OnLLMStart != nil {
		if err := cbs.OnLLMStart(SingleFileLLMStartInfo{
			IsExternal:   isExternal,
			Provider:     client.cfg.Provider,
			Model:        cfg.Model,
			BaseURL:      client.cfg.BaseURL,
			SystemPrompt: systemPrompt,
			Prompt:       prompt,
			FromCache:    false,
		}); err != nil {
			return nil, err
		}
	}

	var rawMarkdown string
	var agentTraces []model.AgentHopTrace
	var peerEvidences []model.PeerLogEvidence
	aiStatus := "completed"
	var terminalWarnings []string
	promptTokens := 0
	completionTokens := 0
	var reactRes *AgentReActResult
	var outcome *StreamChatOutcome

	var rErr error
	var sErr error

	// 6. 执行推理 (Agent 多跳下钻或单次流式推演)
	if opts.EnableAgentHops && archivePath != "" {
		nodeIndex, _ := BuildArchiveNodeIndex(archivePath)
		toolsPrompt := RenderReActToolsPrompt(archivePath, nodeIndex)
		if shared := investigationPrompt(ctx); shared != "" {
			toolsPrompt = shared
		}
		agentPrompt := prompt + "\n\n" + toolsPrompt

		runnerTimeout := 180
		if cfg.TimeoutSec > 0 {
			runnerTimeout = cfg.TimeoutSec * (opts.MaxHops + 1)
			if runnerTimeout < 120 {
				runnerTimeout = 120
			}
		}

		runner := NewAgentReActRunner(AgentReActConfig{
			ArchivePath:    archivePath,
			ArchiveID:      opts.ArchiveID,
			Index:          nodeIndex,
			MaxHops:        opts.MaxHops,
			PrimaryRelPath: relPath,
			TimeoutSec:     runnerTimeout,
		}, client)

		reactRes, rErr = runner.Execute(ctx, agentPrompt, systemPrompt, cbs)
		if reactRes != nil {
			agentTraces = reactRes.Traces
			peerEvidences = reactRes.PeerEvidences
			if reactRes.Usage.PromptTokens > 0 {
				promptTokens = reactRes.Usage.PromptTokens
			}
			if reactRes.Usage.CompletionTokens > 0 {
				completionTokens = reactRes.Usage.CompletionTokens
			}
			if reactRes.FinalMarkdown != "" {
				rawMarkdown = reactRes.FinalMarkdown
			}
			if reactRes.Status != "" {
				aiStatus = reactRes.Status
			}
			terminalWarnings = append(terminalWarnings, reactRes.Warnings...)
		}
		if rErr != nil {
			if errors.Is(rErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
				aiStatus = "cancelled"
			} else if aiStatus == "completed" || aiStatus == "" {
				aiStatus = "partial"
			}
			terminalWarnings = append(terminalWarnings, fmt.Sprintf("Agent 执行因错误中断: %v", rErr))
			if reactRes == nil && !errors.Is(rErr, context.Canceled) && !errors.Is(ctx.Err(), context.Canceled) {
				return nil, fmt.Errorf("Agent ReAct 推理下钻执行失败: %w", rErr)
			}
		} else if reactRes != nil {
			if reactRes.HaltedByBudget {
				aiStatus = "partial"
				terminalWarnings = append(terminalWarnings, "Agent 下钻步数达到上限或预算耗尽")
			}
		}
	} else {
		if opts.EnableAgentHops && archivePath == "" {
			terminalWarnings = append(terminalWarnings, "远程 Worker 存储模式下暂不支持跨节点多跳下钻，已基于单文件分析生成推演结论")
			if aiStatus == "completed" || aiStatus == "" {
				aiStatus = "partial"
			}
		}
		chatOpts := DefaultStreamOptions()
		chatOpts.OnFirstToken = cbs.OnFirstToken
		outcome, sErr = client.StreamChatWithOutcome(ctx, prompt, AssemblyResult{
			Prompt:       prompt,
			SystemPrompt: systemPrompt,
		}, streamWrapper, chatOpts)

		if outcome != nil {
			if outcome.Usage.PromptTokens > 0 {
				promptTokens = outcome.Usage.PromptTokens
			}
			if outcome.Usage.CompletionTokens > 0 {
				completionTokens = outcome.Usage.CompletionTokens
			}
		}

		if sErr != nil {
			if errors.Is(sErr, context.Canceled) || errors.Is(ctx.Err(), context.Canceled) {
				aiStatus = "cancelled"
			} else if aiStatus == "completed" || aiStatus == "" {
				aiStatus = "partial"
			}
			terminalWarnings = append(terminalWarnings, fmt.Sprintf("流式推理中断: %v", sErr))
			if outcome != nil && outcome.Output != "" {
				rawMarkdown = outcome.Output
			}
			if outcome == nil && !errors.Is(sErr, context.Canceled) && !errors.Is(ctx.Err(), context.Canceled) {
				return nil, fmt.Errorf("外部大模型推理失败: %w", sErr)
			}
		} else if outcome != nil {
			rawMarkdown = outcome.Output
			if outcome.Status != "completed" {
				aiStatus = outcome.Status
			}
			terminalWarnings = append(terminalWarnings, outcome.Warnings...)
		} else {
			rawMarkdown = fullOutput.String()
		}
	}

	actions, confidence := ParseStructuredActions(rawMarkdown)
	usageEstimated := false
	if promptTokens <= 0 {
		promptTokens = len(prompt) / 4
		usageEstimated = true
	}
	if completionTokens <= 0 {
		completionTokens = len(rawMarkdown) / 4
		usageEstimated = true
	}

	continuationCount := 0
	if reactRes != nil {
		continuationCount = reactRes.ContinuationRounds
	} else if outcome != nil {
		continuationCount = outcome.ContinuationCount
	}

	aiResult := &model.AIAnalysisResult{
		Status:            aiStatus,
		ModelName:         outcomeModel(outcome, cfg.Model),
		Confidence:        confidence,
		SuggestedActions:  actions,
		RawMarkdown:       rawMarkdown,
		AnalyzedAt:        time.Now(),
		PromptTokens:      promptTokens,
		CompletionTokens:  completionTokens,
		UsageEstimated:    usageEstimated,
		ContinuationCount: continuationCount,
	}
	if len(events) > 0 {
		aiResult.RootCause = fmt.Sprintf("单文件异常特征: %s", events[0].Content)
	} else {
		aiResult.RootCause = "单文件经消噪后未检出异常"
	}

	finalContent := rawMarkdown
	if strings.Contains(finalContent, "</think>") {
		parts := strings.SplitN(finalContent, "</think>", 2)
		if len(parts) == 2 && strings.TrimSpace(parts[1]) != "" {
			finalContent = strings.TrimSpace(parts[1])
		}
	}

	// 7. 执行行号出处防幻觉校验 (静默纠偏 + 跨文件对齐 + 虚构拦截)
	verifiedContent, citationReport := VerifyAndAnnotateCitations(finalContent, stats, events, peerEvidences)
	finalContent = verifiedContent

	coverageWarnings := append([]string(nil), stats.CoverageWarnings...)
	coverageWarnings = append(coverageWarnings, terminalWarnings...)

	res := &model.SingleFileAIAnalysisResult{
		Status:           aiStatus,
		Stats:            *stats,
		Events:           events,
		AIAnalysis:       aiResult,
		IsExternal:       isExternal,
		SystemPrompt:     systemPrompt,
		Prompt:           prompt,
		RawResponse:      rawMarkdown,
		FinalContent:     finalContent,
		RuleVersion:      currentRuleVersion,
		CitationReport:   citationReport,
		CoverageWarnings: coverageWarnings,
		AgentTraces:      agentTraces,
		PeerEvidences:    peerEvidences,
	}

	// 8. 写入二级缓存 (严格限制：仅在推演成功完成 completed 时才允许缓存，严禁缓存 partial/cancelled/failed)
	if s.cacheMgr != nil && cacheKey != "" && aiStatus == "completed" {
		if putErr := s.cacheMgr.Put(&model.SingleFileAICachedRecord{
			CacheKey:         cacheKey,
			ArchiveID:        opts.ArchiveID,
			FilePath:         relPath,
			ModelName:        cfg.Model,
			RuleVersion:      currentRuleVersion,
			AnalyzedAt:       time.Now(),
			Status:           "completed",
			Stats:            *stats,
			Events:           events,
			SystemPrompt:     systemPrompt,
			Prompt:           prompt,
			RawResponse:      rawMarkdown,
			FinalContent:     finalContent,
			CitationReport:   citationReport,
			CoverageWarnings: coverageWarnings,
			AgentTraces:      agentTraces,
			PeerEvidences:    peerEvidences,
			AIAnalysis:       aiResult,
		}); putErr != nil {
			log.Printf("[SingleFileAI] 写入二级持久化缓存失败 (key=%s): %v", cacheKey, putErr)
		}
	}

	if rErr != nil {
		return res, rErr
	}
	if sErr != nil {
		return res, sErr
	}
	return res, nil
}

// ClearFileCopilotHistory 清空指定用户在指定文件上的多轮历史会话
func (s *Service) ClearFileCopilotHistory(username, archiveID, filePath string) {
	s.mu.RLock()
	copilot := s.copilot
	s.mu.RUnlock()
	if copilot != nil {
		copilot.ClearFileSession(username, archiveID, filePath)
	}
}

// StreamSingleFileChat 针对单文件 AI 诊断推演报告进行多轮 Copilot 交互追问 (具备 Token 预算感知、Turn 原子性与 400 自愈保护)
func (s *Service) StreamSingleFileChat(
	ctx context.Context,
	username string,
	req model.SingleFileAIChatRequest,
	onChunk StreamCallback,
) error {
	ctx = s.investigationContext(ctx, username, req.ArchiveID, req.FilePath)
	client, userCfg := s.getClientForUser(username)
	isExternal := client.cfg.IsConfigured()
	if !isExternal {
		return fmt.Errorf("未配置外部大模型服务地址 (BaseURL)，请在系统【AI 设置】中配置可用的大模型服务")
	}

	s.mu.RLock()
	copilotMgr := s.copilot
	s.mu.RUnlock()
	release, acquireErr := copilotMgr.acquireConversation(ctx, username, req.ArchiveID, req.FilePath)
	if acquireErr != nil {
		return acquireErr
	}
	defer release()
	ticket, _ := copilotMgr.captureSession(username, req.ArchiveID, req.FilePath)
	tokenMgr := GetDefaultTokenSpecManager()
	spec := client.resolveModelSpec(ctx)

	// 计算安全输入总预算: (ContextWindow - MaxOutput) * 0.85
	maxOutput := client.effectiveOutput()
	contextWindow := spec.ContextWindow
	safeInputBudget := int(float64(contextWindow-maxOutput) * 0.85)
	if safeInputBudget < 1024 {
		safeInputBudget = 1024
	}

	extractPath := ""
	if req.ArchiveID != "" && s.store != nil {
		if arc, aErr := s.store.GetArchive(req.ArchiveID); aErr == nil && arc != nil {
			extractPath = arc.ExtractPath
		}
	}

	// 1. 获取会话历史 Turns (优先转换前端传入的历史，若无则从后端会话状态机读取)
	var pastTurns []CopilotTurn
	if len(req.History) > 0 {
		pastTurns = copilotMgr.ConvertMessagesToTurns(req.History)
	} else if req.ArchiveID != "" && req.FilePath != "" {
		pastTurns = copilotMgr.GetFileTurns(username, req.ArchiveID, req.FilePath)
	}

	// 获取已沉淀的因果状态机与带物理证据锚点的滚雪球摘要
	rollingSummary := ""
	var stateMachine *model.TroubleshootingStateMachine
	stateMachineText := ""
	if req.ArchiveID != "" && req.FilePath != "" {
		stateMachine = copilotMgr.GetStateMachine(username, req.ArchiveID, req.FilePath)
		stateMachineText = FormatStateMachineCompact(stateMachine)
		rollingSummary = copilotMgr.GetRollingSummary(username, req.ArchiveID, req.FilePath)
	}

	sysHeader := fmt.Sprintf("你是一位分布式系统架构师与系统内核专家级 SRE 运维工程师。\n"+
		"用户正在针对日志文件 `%s` 刚刚生成的单文件 AI 深度推演报告进行多轮排障追问。\n\n"+
		"【回答规范与排查命令四大铁律】\n"+
		"1. 严禁凭空臆造虚构 CLI：仅允许输出真实的 Linux 标准排查命令（如 dmesg, journalctl, systemctl, smartctl, ss, lsof, iostat, perf 等）或官方标准工具（如 ceph, kubectl）；若涉及私有未知组件，必须明确退化为 Linux 通用排查手段或标注为示例伪代码；\n"+
		"2. 强制使用标准占位符：严禁编造具体的虚构 IP、磁盘路径或节点名，未确认的现场参数必须统一使用 <disk_device 如 /dev/sdX>, <target_ip>, <osd_id> 等标准占位符，并在给出命令前先附带一条查看该参数真实值的只读探测命令（如 lsblk, ip addr, ceph osd tree）；\n"+
		"3. 操作风险三级分级：优先推荐只读观测命令；涉及服务重启、磁盘操作、kill 进程等高危操作必须强制附带前置预检与回滚恢复建议；\n"+
		"4. 排障验证三步法：遵循 [环境与变量探测] -> [执行精准排障命令] -> [结果验证与状态检查] 结构。\n\n", req.FilePath)

	// 2. 瀑布流优先级动态水池装配函数 (支持按步注入 SRE 工具与 ReAct 轨迹)
	assemblePrompt := func(turns []CopilotTurn, currentTraces []string, step int) (string, []CopilotTurn) {
		// a. 核心事实区 (System Prompt + 单文件背景事实摘要，设硬上限 2,000 Tokens 防止反客为主)
		coreFacts := ""
		if strings.TrimSpace(req.ContextSummary) != "" {
			rawSummary := strings.TrimSpace(req.ContextSummary)
			if tokenMgr.EstimateTokens(rawSummary) > 2000 {
				rawSummary = tokenMgr.TruncateText(rawSummary, 2000)
			}
			coreFacts = "### 当前单文件诊断推演背景事实摘要\n" + rawSummary + "\n\n"
		}
		coreCost := tokenMgr.EstimateTokens(sysHeader + coreFacts)

		// b. 即时意图区 (当前追问 + 紧邻的上一轮完整闭环 Turn，若存在)
		curQuestion := strings.TrimSpace(req.Question)
		curQuestionCost := tokenMgr.EstimateTokens(curQuestion)

		var immediateTurn *CopilotTurn
		var olderTurns []CopilotTurn
		if len(turns) > 0 {
			immediateTurn = &turns[len(turns)-1]
			olderTurns = turns[:len(turns)-1]
		}
		immediateCost := curQuestionCost
		if immediateTurn != nil {
			if immediateTurn.EstimatedTokens <= 0 {
				immediateTurn.EstimatedTokens = tokenMgr.EstimateTokens(immediateTurn.UserMessage + immediateTurn.AssistantAnswer + strings.Join(immediateTurn.ReActTraces, ""))
			}
			immediateCost += immediateTurn.EstimatedTokens
		}

		// c. 剩余预算 100% 倾斜给历史对话动态水池
		historyBudget := safeInputBudget - coreCost - immediateCost - tokenMgr.EstimateTokens(strings.Join(currentTraces, "\n"))
		historyBudget -= tokenMgr.EstimateTokens(renderSREToolsPrompt(ctx, step < 3))
		if stateMachineText != "" {
			historyBudget -= tokenMgr.EstimateTokens(stateMachineText)
		} else if rollingSummary != "" {
			historyBudget -= tokenMgr.EstimateTokens(rollingSummary)
		}
		if historyBudget < 0 {
			historyBudget = 0
		}

		// d. 以 Turn 为原子单元逆序贪心装入历史 (整轮装入，绝不拆散 User 与 Assistant)
		var packedTurns []CopilotTurn
		truncatedOlder := false
		for i := len(olderTurns) - 1; i >= 0; i-- {
			turn := olderTurns[i]
			cost := turn.EstimatedTokens
			if cost <= 0 {
				cost = tokenMgr.EstimateTokens(turn.UserMessage + turn.AssistantAnswer + strings.Join(turn.ReActTraces, ""))
				turn.EstimatedTokens = cost
			}
			if cost <= historyBudget {
				packedTurns = append([]CopilotTurn{turn}, packedTurns...) // 保持正序
				historyBudget -= cost
			} else {
				truncatedOlder = true
				break
			}
		}

		if immediateTurn != nil {
			packedTurns = append(packedTurns, *immediateTurn)
		}

		// e. 拼装最终结构化 Prompt
		var sb strings.Builder
		if coreFacts != "" {
			sb.WriteString(coreFacts)
		}
		if stateMachineText != "" {
			sb.WriteString(stateMachineText)
		} else if rollingSummary != "" {
			sb.WriteString("### 前期排查已确认事实与物理证据锚点\n")
			sb.WriteString(rollingSummary)
			sb.WriteString("\n\n")
		}

		// 注入 SRE 工具箱协议说明
		if extractPath != "" || investigationPrompt(ctx) != "" {
			if step < 3 {
				sb.WriteString(renderSREToolsPrompt(ctx, true))
			} else {
				sb.WriteString(renderSREToolsPrompt(ctx, false))
				sb.WriteString("\n【系统终局指令】已达到最大连续探针查证步数（3步）。请立即停止调用工具（严禁输出 Action），直接基于上述所有排查上下文与探针证据，输出最终清晰严谨的排查结论与处置方案。\n\n")
			}
		}

		if len(packedTurns) > 0 {
			sb.WriteString("### 此前的追问与解答历史\n")
			if truncatedOlder {
				sb.WriteString("> *[更早之前的历史排障对话因上下文限制已自动平滑收起]*\n\n")
			}
			for _, t := range packedTurns {
				sb.WriteString(fmt.Sprintf("**运维工程师**: %s\n\n", t.UserMessage))
				for _, tr := range t.ReActTraces {
					sb.WriteString(fmt.Sprintf("> *[ReAct 轨迹]*: %s\n\n", tr))
				}
				sb.WriteString(fmt.Sprintf("**AI专家助手**: %s\n\n", t.AssistantAnswer))
			}
		}

		sb.WriteString("### 运维工程师当前最新追问\n")
		sb.WriteString(curQuestion)
		sb.WriteString("\n\n")

		if len(currentTraces) > 0 {
			sb.WriteString("### 本轮排查中已执行的 SRE 探针查证轨迹与事实:\n")
			for _, tr := range currentTraces {
				sb.WriteString(tr + "\n\n")
			}
		}

		sb.WriteString("### 你的回答要求:\n")
		sb.WriteString("1. 紧扣本次日志事实与排障上下文，明确给出严谨的机理解释或 CLI 命令。\n")
		sb.WriteString("2. 若提供 CLI 命令，必须遵守真实性规范与占位符规范（严禁编造私有工具，使用 <disk_device> 等规范占位符），并明确标注安全风险与预检参数。\n")
		sb.WriteString("3. 语气专业、干练、清晰。\n")

		return sb.String(), packedTurns
	}

	// 3. 执行流式推理驱动 ReAct 探针交互循环 (最多 3 步) 与 400 Context Exceeded 熔断自愈机制
	var usedTurns []CopilotTurn
	var currentStep int

	invoker := func(ctx context.Context, system, prompt string) (string, error) {
		var roundOutput strings.Builder
		streamWrapper := func(chunk string) error {
			roundOutput.WriteString(chunk)
			if currentStep == 3 || isDirectAnswerStream(roundOutput.String()) {
				return onChunk(chunk)
			}
			return nil
		}

		callErr := client.StreamChat(ctx, prompt, AssemblyResult{Prompt: prompt, SystemPrompt: sysHeader}, streamWrapper)
		if callErr != nil {
			errStr := callErr.Error()
			isContextExceeded := IsContextExceeded(callErr)

			if isContextExceeded && len(usedTurns) > 0 {
				if learnedLimit, ok := client.learnModelContext(errStr); ok {
					safeInputBudget = int(float64(learnedLimit-maxOutput) * 0.85)
				}
				prunedTurns := copilotMgr.PruneTurns50Percent(usedTurns)
				if len(prunedTurns) < len(usedTurns) {
					roundOutput.Reset()
					retryPrompt, _ := assemblePrompt(prunedTurns, nil, currentStep)
					_ = onChunk("> ⚠️ *[上下文自愈提示] 检测到对话历史超出模型限制，已自动为您优化早期历史并继续分析。*\n\n")
					callErr = client.StreamChat(ctx, retryPrompt, AssemblyResult{Prompt: retryPrompt, SystemPrompt: sysHeader}, streamWrapper)
				} else if len(usedTurns) == 1 {
					safeInputBudget = int(float64(safeInputBudget) * 0.7)
					roundOutput.Reset()
					retryPrompt, _ := assemblePrompt(usedTurns, nil, currentStep)
					callErr = client.StreamChat(ctx, retryPrompt, AssemblyResult{Prompt: retryPrompt, SystemPrompt: sysHeader}, streamWrapper)
				}
			}
		}

		if callErr != nil {
			return "", callErr
		}
		return roundOutput.String(), nil
	}

	toolExec := func(ctx context.Context, call react.ToolCall) react.ToolOutcome {
		if extractPath == "" && investigationPrompt(ctx) == "" {
			return react.ToolOutcome{Name: call.Name, Err: errors.New("tool execution not authorized")}
		}
		_ = onChunk(fmt.Sprintf("> 🔍 *[SRE 探针执行: `%s`]*\n\n", call.Name))
		obs := ExecuteSRETool(ctx, extractPath, nil, call.Name, call.InputRaw)
		return react.ToolOutcome{
			Name:       call.Name,
			InputRaw:   call.InputRaw,
			Output:     []byte(obs),
			OutputText: obs,
		}
	}

	engine := react.NewEngine()
	runRes, err := engine.Run(ctx, react.RunRequest{
		SystemPrompt: sysHeader,
		BasePrompt:   req.Question,
		SliceLimit:   3,
		Policy:       userCfg.EffectiveCopilotReActPolicy(),
		Codec:        &copilotCodec{currentStep: &currentStep, maxSteps: 3},
		GeneratePrompt: func(base string, traces []string, step int) string {
			p, uTurns := assemblePrompt(pastTurns, traces, step)
			usedTurns = uTurns
			return p
		},
		ModelInvoker: invoker,
		ToolExecutor: toolExec,
		EventSink:    copilotStepSink{step: &currentStep},
	})
	if err != nil {
		return err
	}

	var reactTraces []string
	var fullAnswer string
	if runRes != nil {
		reactTraces = runRes.Traces
		if runRes.FinalStep != nil {
			fullAnswer = extractFinalReport(runRes.FinalStep.Raw)
			if !isDirectAnswerStream(runRes.FinalStep.Raw) {
				_ = onChunk(fullAnswer)
			}
		}
	}

	// 4. 将本轮问答作为完整 Turn 写入 Session 状态机，并异步更新因果状态机与滚雪球摘要
	fullAnswer = strings.TrimSpace(fullAnswer)
	if fullAnswer != "" && req.ArchiveID != "" && req.FilePath != "" {
		newTurn := CopilotTurn{
			TurnID:          fmt.Sprintf("turn-%d", time.Now().UnixNano()),
			UserMessage:     strings.TrimSpace(req.Question),
			ReActTraces:     reactTraces,
			AssistantAnswer: fullAnswer,
			EstimatedTokens: tokenMgr.EstimateTokens(req.Question + fullAnswer + strings.Join(reactTraces, "")),
			Timestamp:       time.Now(),
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !copilotMgr.appendTurnIfCurrent(ticket, username, req.ArchiveID, req.FilePath, newTurn) {
			return nil
		}
		allTurns := copilotMgr.GetFileTurns(username, req.ArchiveID, req.FilePath)
		copilotMgr.AsyncUpdateTroubleshootingStateMachine(username, req.ArchiveID, req.FilePath, client, newTurn)
		copilotMgr.AsyncUpdateRollingSummary(username, req.ArchiveID, req.FilePath, allTurns)
	}

	return nil
}

// TestConfig 验证指定的大模型配置是否可用
func (s *Service) TestConfig(ctx context.Context, cfg model.AIConfig) (*TestResult, error) {
	if cfg.UsesExecutionProxy() {
		start := time.Now()
		out, err := s.newClient(cfg).StreamChatWithOutcome(ctx, "请只回复 OK", AssemblyResult{SystemPrompt: "执行客户端代理连通性测试"}, func(string) error { return nil })
		result := &TestResult{Model: cfg.ExecutorID, LatencyMs: time.Since(start).Milliseconds(), Success: err == nil && out != nil && out.Completed, Message: "执行客户端代理响应成功", ContextWindow: cfg.ContextWindow, ContextSource: "configured"}
		if cfg.APIProxy {
			result.Model = cfg.Model
		}
		if err != nil {
			result.Message = "执行客户端代理测试失败"
			result.Details = err.Error()
		}
		return result, nil
	}
	return TestConnection(ctx, cfg)
}

// GetCachedRecord 检索单文件 AI 推理缓存记录
func (s *Service) GetCachedRecord(cacheKey string) (*model.SingleFileAICachedRecord, bool) {
	if s.cacheMgr == nil || cacheKey == "" {
		return nil, false
	}
	return s.cacheMgr.Get(cacheKey)
}

// SetCacheMetricsRecorder 为缓存管理器设置指标记录器
func (s *Service) SetCacheMetricsRecorder(rec CacheMetricsRecorder) {
	if s.cacheMgr != nil {
		s.cacheMgr.SetMetricsRecorder(rec)
	}
}

// GetCacheManager 返回缓存管理器
func (s *Service) GetCacheManager() *SingleFileAICacheManager {
	return s.cacheMgr
}
