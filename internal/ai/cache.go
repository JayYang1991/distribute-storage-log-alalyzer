package ai

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

const (
	// PromptSchemaVersion 定义当前单文件推演 Prompt 的协议结构版本
	PromptSchemaVersion = "v4"
)

// SingleFileScanArtifact 单文件扫描初筛与特征聚类制品 (一级/中间缓存)
type SingleFileScanArtifact struct {
	ScanKey     string                      `json:"scan_key"`
	ArchiveID   string                      `json:"archive_id"`
	FilePath    string                      `json:"file_path"`
	FileVersion string                      `json:"file_version"`
	RuleVersion string                      `json:"rule_version"`
	Stats       model.SingleFileAIScanStats `json:"stats"`
	Events      []SingleFileEvent           `json:"events"`
	ByteSize    int64                       `json:"byte_size,omitempty"`
	CreatedAt   time.Time                   `json:"created_at"`
	ExpiresAt   time.Time                   `json:"expires_at"`
}

// l1CacheEntry 内存 L1 推理结果缓存条目
type l1CacheEntry struct {
	record    *model.SingleFileAICachedRecord
	expiresAt time.Time
	byteSize  int64
}

// l1ScanEntry 内存 L1 扫描制品缓存条目
type l1ScanEntry struct {
	artifact  *SingleFileScanArtifact
	expiresAt time.Time
	byteSize  int64
}

// CacheMetricsRecorder 缓存指标记录器接口
type CacheMetricsRecorder interface {
	RecordCacheLookup(tier, status string)
}

// SingleFileAICacheManager 单文件 AI 推演二级缓存管理器 (L1 Memory + L2 BoltDB)
type SingleFileAICacheManager struct {
	mu               sync.RWMutex
	l1               map[string]*l1CacheEntry
	scanL1           map[string]*l1ScanEntry
	store            *store.Store
	l1TTL            time.Duration
	scanTTL          time.Duration
	maxItems         int
	maxBytes         int64
	currentBytes     int64
	maxScanBytes     int64
	currentScanBytes int64
	metrics          CacheMetricsRecorder
}

// SetMetricsRecorder 配置缓存指标记录器
func (cm *SingleFileAICacheManager) SetMetricsRecorder(rec CacheMetricsRecorder) {
	cm.mu.Lock()
	defer cm.mu.Unlock()
	cm.metrics = rec
}

// NewSingleFileAICacheManager 构建二级缓存管理器
func NewSingleFileAICacheManager(st *store.Store) *SingleFileAICacheManager {
	return &SingleFileAICacheManager{
		l1:               make(map[string]*l1CacheEntry),
		scanL1:           make(map[string]*l1ScanEntry),
		store:            st,
		l1TTL:            30 * time.Minute,
		scanTTL:          1 * time.Hour,
		maxItems:         100,
		maxBytes:         32 * 1024 * 1024, // 默认 32MB 推理结果内存上限
		currentBytes:     0,
		maxScanBytes:     16 * 1024 * 1024, // 默认 16MB 扫描制品内存上限
		currentScanBytes: 0,
	}
}

// NormalizeLogLevels 规整日志过滤级别 (全大写、去重、排序)
func NormalizeLogLevels(levels []string) []string {
	set := make(map[string]struct{})
	for _, l := range levels {
		trimmed := strings.ToUpper(strings.TrimSpace(l))
		if trimmed != "" {
			set[trimmed] = struct{}{}
		}
	}
	var res []string
	for k := range set {
		res = append(res, k)
	}
	sort.Strings(res)
	return res
}

// CanonicalizeBaseURL 规范化服务端 BaseURL (小写协议与主机、保留区分大小写的路径、去除尾部斜杠、去除敏感凭证参数)
func CanonicalizeBaseURL(rawURL string) string {
	raw := strings.TrimSpace(rawURL)
	if raw == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil {
		return strings.TrimRight(raw, "/")
	}
	u.Scheme = strings.ToLower(u.Scheme)
	u.Host = strings.ToLower(u.Host)
	u.User = nil // 坚决去除任何账号密码凭证
	u.Fragment = ""

	if u.RawQuery != "" {
		q := u.Query()
		sensitiveKeys := []string{"key", "api_key", "apikey", "token", "access_token", "secret", "password", "auth"}
		for _, sk := range sensitiveKeys {
			for k := range q {
				if strings.EqualFold(k, sk) {
					q.Del(k)
				}
			}
		}
		u.RawQuery = q.Encode()
	}
	// 保留大小写敏感的路径并剔除末尾斜杠
	u.Path = strings.TrimRight(u.Path, "/")
	res := u.String()
	return strings.TrimRight(res, "/")
}

// CalculateKnowledgeVersion 计算专有领域词典与核心流程的指纹版本 (包含完整阶段定义)
func CalculateKnowledgeVersion(terms interface{}, workflows []model.AIWorkflowDefinition) string {
	h := sha256.New()
	var termStrs []string
	switch t := terms.(type) {
	case map[string]string:
		var termKeys []string
		for k := range t {
			termKeys = append(termKeys, k)
		}
		sort.Strings(termKeys)
		for _, k := range termKeys {
			termStrs = append(termStrs, fmt.Sprintf("%s=%s", k, t[k]))
		}
	case []model.AIGlossaryTerm:
		for _, gt := range t {
			pats := make([]string, len(gt.CommonPatterns))
			copy(pats, gt.CommonPatterns)
			sort.Strings(pats)
			termStrs = append(termStrs, fmt.Sprintf("%s:%s:%s:%s:%s:%s:[%s]",
				gt.Term, gt.FullName, gt.StorageType, gt.Module, gt.Definition, gt.FailureImpact, strings.Join(pats, ",")))
		}
	}
	sort.Strings(termStrs)
	for _, s := range termStrs {
		h.Write([]byte(s))
		h.Write([]byte(";"))
	}
	h.Write([]byte("||"))

	var wfDefs []string
	for _, wf := range workflows {
		var stageStrs []string
		for _, st := range wf.Stages {
			stageStrs = append(stageStrs, fmt.Sprintf("%d:%s:%s:%s:%s:%s:%s:%s:%s:%d",
				st.Step, st.Name, st.Description, st.SourceModule, st.TargetModule,
				st.ComponentName, st.FilePath, st.FilePattern, st.ExpectedAction, st.TimeoutMs))
		}
		wfDefs = append(wfDefs, fmt.Sprintf("%s:%s:%s:%s:[%s]",
			wf.ID, wf.Name, wf.StorageType, wf.Description, strings.Join(stageStrs, ",")))
	}
	sort.Strings(wfDefs)
	for _, w := range wfDefs {
		h.Write([]byte(w))
		h.Write([]byte(";"))
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// CalculateRuleVersion 计算当前生效规则库的指纹哈希 (用于版本过期弱提示，包含所有输出影响字段)
func CalculateRuleVersion(noiseRules []model.AINoiseRule, faultRules []*model.Rule) string {
	h := sha256.New()

	// 1. 纳入启用的白名单消噪规则 (所有影响输出判定的字段)
	var noiseList []string
	for _, nr := range noiseRules {
		if nr.Enabled {
			noiseList = append(noiseList, fmt.Sprintf("%s:%s:%s:%s:%s:%s",
				nr.ID, nr.Pattern, nr.MatchType, nr.FilePathPattern, nr.StorageType, nr.Reason))
		}
	}
	sort.Strings(noiseList)
	for _, s := range noiseList {
		h.Write([]byte(s))
		h.Write([]byte(";"))
	}

	h.Write([]byte("||"))

	// 2. 纳入启用的系统故障诊断规则 (所有影响 Prompt 与输出判定的字段)
	var faultList []string
	for _, fr := range faultRules {
		if fr != nil && fr.Enabled {
			var vmKeys []string
			for k := range fr.ValueMapping {
				vmKeys = append(vmKeys, k)
			}
			sort.Strings(vmKeys)
			var vmStrs []string
			for _, k := range vmKeys {
				vmStrs = append(vmStrs, fmt.Sprintf("%s=%s", k, fr.ValueMapping[k]))
			}
			suppresses := make([]string, len(fr.Suppresses))
			copy(suppresses, fr.Suppresses)
			sort.Strings(suppresses)

			faultList = append(faultList, fmt.Sprintf("%s:%s:%t:%s:%s:%s:%s:%s:%s:%d:%s:%s:%s",
				fr.ID, fr.Pattern, fr.IsRegex, fr.FilePathPattern, fr.Name, fr.Description,
				fr.Suggestion, fr.StorageType, fr.Severity, fr.Layer, fr.Role,
				strings.Join(suppresses, ","), strings.Join(vmStrs, ",")))
		}
	}
	sort.Strings(faultList)
	for _, s := range faultList {
		h.Write([]byte(s))
		h.Write([]byte(";"))
	}

	return hex.EncodeToString(h.Sum(nil))[:16]
}

const ScanParserSchemaVersion = "v1"

// CanonicalizeLogTime 规范化日志时间戳，将等价时间表示统一转换为 UTC RFC3339Nano 字符串
func CanonicalizeLogTime(tsStr string) string {
	tsStr = strings.TrimSpace(tsStr)
	if tsStr == "" {
		return ""
	}
	if t, ok := ParseLogTimeToTime(tsStr); ok {
		return t.UTC().Format(time.RFC3339Nano)
	}
	return tsStr
}

// GenerateScanCacheKey 生成单文件扫描制品缓存的唯一 Key (解耦于大模型提供商)
func GenerateScanCacheKey(
	archiveID string,
	accessDomain string,
	relPath string,
	fileVersion string,
	levels []string,
	opts model.SingleFileAIScanOptions,
	ruleVersion string,
) string {
	normLevels := NormalizeLogLevels(levels)
	h := sha256.New()
	h.Write([]byte("scan_artifact|"))
	h.Write([]byte(ScanParserSchemaVersion))
	h.Write([]byte("|"))
	h.Write([]byte(archiveID))
	h.Write([]byte("|"))
	h.Write([]byte(accessDomain))
	h.Write([]byte("|"))
	h.Write([]byte(relPath))
	h.Write([]byte("|"))
	h.Write([]byte(fileVersion))
	h.Write([]byte("|"))
	h.Write([]byte(strings.Join(normLevels, ",")))
	h.Write([]byte("|"))
	h.Write([]byte(CanonicalizeLogTime(opts.StartTime)))
	h.Write([]byte("|"))
	h.Write([]byte(CanonicalizeLogTime(opts.EndTime)))
	h.Write([]byte("|"))
	h.Write([]byte(strconv.Itoa(opts.TailLines)))
	h.Write([]byte("|"))
	h.Write([]byte(ruleVersion))

	return hex.EncodeToString(h.Sum(nil))
}

// SingleFileInferenceCacheParams 构造单文件 AI 推理缓存 Key 的入参
type SingleFileInferenceCacheParams struct {
	ArchiveID           string
	Username            string
	RelPath             string
	FileVersion         string
	Levels              []string
	Options             model.SingleFileAIScanOptions
	RuleVersion         string
	Provider            string
	BaseURL             string
	ModelName           string
	EffectiveTemp       string
	EffectiveOutput     int
	ContextWindow       int
	KnowledgeVersion    string
	PromptSchemaVersion string
	EnableAgentHops     bool
	MaxHops             int
}

// BuildSingleFileInferenceCacheKey 构造统一步调的单文件 AI 推理终态结果缓存 Key
func BuildSingleFileInferenceCacheKey(params SingleFileInferenceCacheParams) string {
	schemaVer := params.PromptSchemaVersion
	if schemaVer == "" {
		schemaVer = PromptSchemaVersion
	}
	effTemp := params.EffectiveTemp
	if effTemp == "" {
		effTemp = "0.35"
	}
	effOutput := params.EffectiveOutput
	if effOutput <= 0 {
		effOutput = 4096
	}

	scanDigest := GenerateScanCacheKey(
		params.ArchiveID,
		params.Username,
		params.RelPath,
		params.FileVersion,
		params.Levels,
		params.Options,
		params.RuleVersion,
	)

	return GenerateInferenceCacheKey(
		scanDigest,
		params.Username,
		params.Provider,
		CanonicalizeBaseURL(params.BaseURL),
		params.ModelName,
		effTemp,
		effOutput,
		params.KnowledgeVersion,
		fmt.Sprintf("%s:context=%d", schemaVer, params.ContextWindow),
		params.EnableAgentHops,
		params.MaxHops,
	)
}

// GenerateInferenceCacheKey 生成单文件 AI 推理终态结果缓存 Key
func GenerateInferenceCacheKey(
	scanDigest string,
	username string,
	provider string,
	canonicalBaseURL string,
	modelName string,
	effectiveTemp string,
	maxTokens int,
	knowledgeVersion string,
	promptSchemaVersion string,
	enableHops bool,
	maxHops int,
) string {
	h := sha256.New()
	h.Write([]byte("inference_result|"))
	h.Write([]byte(scanDigest))
	h.Write([]byte("|"))
	h.Write([]byte(strings.TrimSpace(username)))
	h.Write([]byte("|"))
	h.Write([]byte(strings.ToLower(strings.TrimSpace(provider))))
	h.Write([]byte("|"))
	h.Write([]byte(canonicalBaseURL))
	h.Write([]byte("|"))
	h.Write([]byte(strings.TrimSpace(modelName)))
	h.Write([]byte("|"))
	h.Write([]byte(effectiveTemp))
	h.Write([]byte("|"))
	h.Write([]byte(strconv.Itoa(maxTokens)))
	h.Write([]byte("|"))
	h.Write([]byte(knowledgeVersion))
	h.Write([]byte("|"))
	h.Write([]byte(promptSchemaVersion))
	h.Write([]byte("|"))
	h.Write([]byte(strconv.FormatBool(enableHops)))
	h.Write([]byte("|"))
	h.Write([]byte(strconv.Itoa(maxHops)))

	return hex.EncodeToString(h.Sum(nil))
}

// GenerateCacheKey 生成基于归档、文件指纹、时序选项与模型配置的唯一确定性缓存 Key (兼容包装)
func GenerateCacheKey(
	archiveID string,
	relPath string,
	fileSize int64,
	modTimeNano int64,
	levels []string,
	opts model.SingleFileAIScanOptions,
	modelName string,
) string {
	fileVersion := fmt.Sprintf("%d-%d", fileSize, modTimeNano)
	return BuildSingleFileInferenceCacheKey(SingleFileInferenceCacheParams{
		ArchiveID:           archiveID,
		Username:            "",
		RelPath:             relPath,
		FileVersion:         fileVersion,
		Levels:              levels,
		Options:             opts,
		RuleVersion:         "",
		Provider:            "",
		BaseURL:             "",
		ModelName:           modelName,
		EffectiveTemp:       "0.35",
		EffectiveOutput:     8192,
		KnowledgeVersion:    "v1",
		PromptSchemaVersion: PromptSchemaVersion,
		EnableAgentHops:     opts.EnableAgentHops,
		MaxHops:             opts.MaxHops,
	})
}

func cloneScanArtifact(src *SingleFileScanArtifact) *SingleFileScanArtifact {
	if src == nil {
		return nil
	}
	dst := *src
	if src.Events != nil {
		dst.Events = make([]SingleFileEvent, len(src.Events))
		copy(dst.Events, src.Events)
	}
	if src.Stats.CoverageWarnings != nil {
		dst.Stats.CoverageWarnings = make([]string, len(src.Stats.CoverageWarnings))
		copy(dst.Stats.CoverageWarnings, src.Stats.CoverageWarnings)
	}
	if src.Stats.SaliencyInfoEvents != nil {
		dst.Stats.SaliencyInfoEvents = make([]model.PreIncidentSaliencyEvent, len(src.Stats.SaliencyInfoEvents))
		copy(dst.Stats.SaliencyInfoEvents, src.Stats.SaliencyInfoEvents)
	}
	return &dst
}

func cloneCachedRecord(src *model.SingleFileAICachedRecord) *model.SingleFileAICachedRecord {
	if src == nil {
		return nil
	}
	dst := *src
	if src.Events != nil {
		dst.Events = make([]SingleFileEvent, len(src.Events))
		copy(dst.Events, src.Events)
	}
	if src.Stats.CoverageWarnings != nil {
		dst.Stats.CoverageWarnings = make([]string, len(src.Stats.CoverageWarnings))
		copy(dst.Stats.CoverageWarnings, src.Stats.CoverageWarnings)
	}
	if src.Stats.SaliencyInfoEvents != nil {
		dst.Stats.SaliencyInfoEvents = make([]model.PreIncidentSaliencyEvent, len(src.Stats.SaliencyInfoEvents))
		copy(dst.Stats.SaliencyInfoEvents, src.Stats.SaliencyInfoEvents)
	}
	if src.SaliencyInfoEvents != nil {
		dst.SaliencyInfoEvents = make([]model.PreIncidentSaliencyEvent, len(src.SaliencyInfoEvents))
		copy(dst.SaliencyInfoEvents, src.SaliencyInfoEvents)
	}
	if src.AgentTraces != nil {
		dst.AgentTraces = make([]model.AgentHopTrace, len(src.AgentTraces))
		copy(dst.AgentTraces, src.AgentTraces)
	}
	if src.PeerEvidences != nil {
		dst.PeerEvidences = make([]model.PeerLogEvidence, len(src.PeerEvidences))
		copy(dst.PeerEvidences, src.PeerEvidences)
	}
	if src.CoverageWarnings != nil {
		dst.CoverageWarnings = make([]string, len(src.CoverageWarnings))
		copy(dst.CoverageWarnings, src.CoverageWarnings)
	}
	if src.CitationReport != nil {
		cr := *src.CitationReport
		if src.CitationReport.Details != nil {
			cr.Details = make([]model.CitationVerificationDetail, len(src.CitationReport.Details))
			copy(cr.Details, src.CitationReport.Details)
		}
		if src.CitationReport.Warnings != nil {
			cr.Warnings = make([]string, len(src.CitationReport.Warnings))
			copy(cr.Warnings, src.CitationReport.Warnings)
		}
		dst.CitationReport = &cr
	}
	if src.AIAnalysis != nil {
		aia := *src.AIAnalysis
		if src.AIAnalysis.PropagationChain != nil {
			aia.PropagationChain = make([]string, len(src.AIAnalysis.PropagationChain))
			copy(aia.PropagationChain, src.AIAnalysis.PropagationChain)
		}
		if src.AIAnalysis.IgnoredNoises != nil {
			aia.IgnoredNoises = make([]string, len(src.AIAnalysis.IgnoredNoises))
			copy(aia.IgnoredNoises, src.AIAnalysis.IgnoredNoises)
		}
		if src.AIAnalysis.ActionPlan != nil {
			aia.ActionPlan = make([]string, len(src.AIAnalysis.ActionPlan))
			copy(aia.ActionPlan, src.AIAnalysis.ActionPlan)
		}
		if src.AIAnalysis.SuggestedActions != nil {
			aia.SuggestedActions = make([]model.SuggestedAction, len(src.AIAnalysis.SuggestedActions))
			copy(aia.SuggestedActions, src.AIAnalysis.SuggestedActions)
		}
		if src.AIAnalysis.MetricAnomalies != nil {
			aia.MetricAnomalies = make([]model.MetricAnomaly, len(src.AIAnalysis.MetricAnomalies))
			copy(aia.MetricAnomalies, src.AIAnalysis.MetricAnomalies)
		}
		dst.AIAnalysis = &aia
	}
	return &dst
}

func (cm *SingleFileAICacheManager) currentBytesSumLocked() int64 {
	var sum int64
	for _, v := range cm.l1 {
		sum += v.byteSize
	}
	return sum
}

func (cm *SingleFileAICacheManager) currentScanBytesSumLocked() int64 {
	var sum int64
	for _, v := range cm.scanL1 {
		sum += v.byteSize
	}
	return sum
}

func (cm *SingleFileAICacheManager) evictUnderLimitsLocked(incomingBytes int64) {
	now := time.Now()
	// 1. 驱逐过期条目
	for k, v := range cm.l1 {
		if now.After(v.expiresAt) {
			delete(cm.l1, k)
		}
	}

	// 2. 检查容量上限 (maxItems 与 maxBytes)
	for len(cm.l1) >= cm.maxItems || (cm.currentBytesSumLocked()+incomingBytes > cm.maxBytes && len(cm.l1) > 0) {
		for k := range cm.l1 {
			delete(cm.l1, k)
			break
		}
	}

	cm.currentBytes = cm.currentBytesSumLocked()
}

// Get 读取推理缓存 (先查 L1 内存，未命中查 L2 BoltDB，若 L2 命中则受控回填 L1)
func (cm *SingleFileAICacheManager) Get(cacheKey string) (*model.SingleFileAICachedRecord, bool) {
	if cacheKey == "" {
		return nil, false
	}

	var (
		l1Record *model.SingleFileAICachedRecord
		l1Hit    bool
		metrics  CacheMetricsRecorder
	)

	// 1. 检索 L1 内存
	cm.mu.RLock()
	metrics = cm.metrics
	entry, ok := cm.l1[cacheKey]
	if ok && time.Now().Before(entry.expiresAt) {
		l1Record = cloneCachedRecord(entry.record)
		l1Hit = true
	}
	cm.mu.RUnlock()

	if metrics != nil {
		if l1Hit {
			metrics.RecordCacheLookup("inference_l1", "hit")
		} else {
			metrics.RecordCacheLookup("inference_l1", "miss")
		}
	}
	if l1Hit {
		return l1Record, true
	}

	// 2. 检索 L2 BoltDB
	if cm.store != nil {
		record, err := cm.store.GetSingleFileAICache(cacheKey)
		if err == nil && record != nil {
			if record.Status != "" && record.Status != "completed" {
				if metrics != nil {
					metrics.RecordCacheLookup("inference_l2", "miss")
				}
				// 严禁复活未完成的推演记录
				return nil, false
			}
			recSize := record.ByteSize
			if recSize <= 0 {
				recSize = int64(len(record.Prompt) + len(record.FinalContent) + 1024)
			}

			// 回填 L1 (若单体未超限，且遵循 L1 准入上限与持久化过期时间)
			cm.mu.Lock()
			if recSize <= cm.maxBytes {
				// 关键修复: 在淘汰前必须先从 map 彻底移除旧条目，杜绝重复扣减与驱逐紊乱
				if _, exists := cm.l1[cacheKey]; exists {
					delete(cm.l1, cacheKey)
				}
				cm.evictUnderLimitsLocked(recSize)

				fillExpiresAt := time.Now().Add(cm.l1TTL)
				if !record.ExpiresAt.IsZero() && record.ExpiresAt.Before(fillExpiresAt) {
					fillExpiresAt = record.ExpiresAt
				}

				cm.l1[cacheKey] = &l1CacheEntry{
					record:    cloneCachedRecord(record),
					expiresAt: fillExpiresAt,
					byteSize:  recSize,
				}
				cm.currentBytes = cm.currentBytesSumLocked()
			}
			cm.mu.Unlock()
			if metrics != nil {
				metrics.RecordCacheLookup("inference_l2", "hit")
			}
			return cloneCachedRecord(record), true
		}
	}

	if metrics != nil {
		metrics.RecordCacheLookup("inference_l2", "miss")
	}
	return nil, false
}

// Put 写入推理缓存 (仅允许缓存 completed 状态；写入 L1 与 L2 BoltDB)
func (cm *SingleFileAICacheManager) Put(record *model.SingleFileAICachedRecord) error {
	if record == nil || record.CacheKey == "" {
		return nil
	}

	// 严禁将 partial / cancelled / failed 缓存为 completed
	if record.Status != "" && record.Status != "completed" {
		return fmt.Errorf("cannot cache non-completed analysis outcome (status: %s)", record.Status)
	}

	recCopy := cloneCachedRecord(record)
	recCopy.Status = "completed"

	recBytes, jErr := json.Marshal(recCopy)
	recSize := int64(len(recBytes))
	if jErr != nil || recSize <= 0 {
		recSize = int64(len(recCopy.Prompt) + len(recCopy.FinalContent) + 1024)
	}
	recCopy.ByteSize = recSize

	// 1. 写入 L1 (若单条超限则拒绝准入 L1，即使 L1 为空)
	cm.mu.Lock()
	if recSize <= cm.maxBytes {
		// 关键修复: 覆写时先从 map 移除旧条目，防止容量淘汰阶段双重扣减或误删其他有效条目
		if _, exists := cm.l1[recCopy.CacheKey]; exists {
			delete(cm.l1, recCopy.CacheKey)
		}
		cm.evictUnderLimitsLocked(recSize)

		fillExpiresAt := time.Now().Add(cm.l1TTL)
		if !recCopy.ExpiresAt.IsZero() && recCopy.ExpiresAt.Before(fillExpiresAt) {
			fillExpiresAt = recCopy.ExpiresAt
		}

		cm.l1[recCopy.CacheKey] = &l1CacheEntry{
			record:    cloneCachedRecord(recCopy),
			expiresAt: fillExpiresAt,
			byteSize:  recSize,
		}
		cm.currentBytes = cm.currentBytesSumLocked()
	}
	cm.mu.Unlock()

	// 2. 写入 L2 BoltDB (若单条记录超过 64MB 则拒绝持久化)
	if cm.store != nil {
		if recSize > 64*1024*1024 {
			return fmt.Errorf("cache record size %d exceeds L2 limit 64MB", recSize)
		}
		if err := cm.store.SaveSingleFileAICache(recCopy); err != nil {
			log.Printf("[SingleFileAICache] 写入 L2 持久化缓存失败 (key=%s): %v", recCopy.CacheKey, err)
			return err
		}
	}

	return nil
}

// GetScanArtifact 检索单文件扫描初筛中间制品缓存
func (cm *SingleFileAICacheManager) GetScanArtifact(scanKey string) (*SingleFileScanArtifact, bool) {
	if scanKey == "" {
		return nil, false
	}
	var (
		res     *SingleFileScanArtifact
		hit     bool
		metrics CacheMetricsRecorder
	)
	cm.mu.RLock()
	metrics = cm.metrics
	entry, ok := cm.scanL1[scanKey]
	if ok && time.Now().Before(entry.expiresAt) {
		res = cloneScanArtifact(entry.artifact)
		hit = true
	}
	cm.mu.RUnlock()

	if metrics != nil {
		if hit {
			metrics.RecordCacheLookup("scan_l1", "hit")
		} else {
			metrics.RecordCacheLookup("scan_l1", "miss")
		}
	}
	return res, hit
}

// PutScanArtifact 写入单文件扫描初筛中间制品缓存 (实施 maxItems 与 maxScanBytes 淘汰)
func (cm *SingleFileAICacheManager) PutScanArtifact(artifact *SingleFileScanArtifact) {
	if artifact == nil || artifact.ScanKey == "" {
		return
	}
	// 关键防护: 不得修改调用方传入的 artifact.ByteSize 原值，在克隆副本上计算并设置
	cloned := cloneScanArtifact(artifact)
	artBytes, jErr := json.Marshal(cloned)
	artSize := int64(len(artBytes))
	if jErr != nil || artSize <= 0 {
		artSize = int64(len(cloned.ScanKey) + len(cloned.FilePath) + len(cloned.Events)*256 + 1024)
	}
	cloned.ByteSize = artSize

	cm.mu.Lock()
	defer cm.mu.Unlock()

	// 若单体超过扫描缓存上限，直接拒绝准入
	if artSize > cm.maxScanBytes {
		return
	}

	// 覆写时先从 map 彻底移除已有同 key 条目
	if _, exists := cm.scanL1[cloned.ScanKey]; exists {
		delete(cm.scanL1, cloned.ScanKey)
	}

	// 1. 驱逐过期
	now := time.Now()
	for k, v := range cm.scanL1 {
		if now.After(v.expiresAt) {
			delete(cm.scanL1, k)
		}
	}

	// 2. 驱逐直到满足容量限制
	for len(cm.scanL1) >= cm.maxItems || (cm.currentScanBytesSumLocked()+artSize > cm.maxScanBytes && len(cm.scanL1) > 0) {
		for k := range cm.scanL1 {
			delete(cm.scanL1, k)
			break
		}
	}

	cloned.CreatedAt = now
	cloned.ExpiresAt = now.Add(cm.scanTTL)
	cm.scanL1[cloned.ScanKey] = &l1ScanEntry{
		artifact:  cloned,
		expiresAt: cloned.ExpiresAt,
		byteSize:  artSize,
	}

	// 精确重新统计所有常驻条目的字节总和
	cm.currentScanBytes = cm.currentScanBytesSumLocked()
}

// Invalidate 失效指定缓存
func (cm *SingleFileAICacheManager) Invalidate(cacheKey string) {
	if cacheKey == "" {
		return
	}
	cm.mu.Lock()
	if entry, ok := cm.l1[cacheKey]; ok {
		cm.currentBytes -= entry.byteSize
		delete(cm.l1, cacheKey)
	}
	cm.mu.Unlock()

	if cm.store != nil {
		if err := cm.store.DeleteSingleFileAICache(cacheKey); err != nil {
			log.Printf("[SingleFileAICache] 删除 L2 持久化缓存失败 (key=%s): %v", cacheKey, err)
		}
	}
}

// ClearArchive 清理指定归档包下的所有缓存
func (cm *SingleFileAICacheManager) ClearArchive(archiveID string) {
	cm.mu.Lock()
	for k, v := range cm.l1 {
		if v.record != nil && (archiveID == "" || v.record.ArchiveID == archiveID) {
			cm.currentBytes -= v.byteSize
			delete(cm.l1, k)
		}
	}
	for k, v := range cm.scanL1 {
		if v.artifact != nil && (archiveID == "" || v.artifact.ArchiveID == archiveID) {
			cm.currentScanBytes -= v.byteSize
			delete(cm.scanL1, k)
		}
	}
	if cm.currentBytes < 0 {
		cm.currentBytes = 0
	}
	if cm.currentScanBytes < 0 {
		cm.currentScanBytes = 0
	}
	cm.mu.Unlock()

	if cm.store != nil {
		if err := cm.store.ClearSingleFileAICache(archiveID); err != nil {
			log.Printf("[SingleFileAICache] 清理归档 L2 缓存失败 (archive=%s): %v", archiveID, err)
		}
	}
}
