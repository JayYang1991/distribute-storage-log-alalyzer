package ai

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"
	"unicode"

	"dist-log-analyzer/internal/model"
)

// ModelSpec 记录大模型上下文窗口与输出配额规格
type ModelSpec struct {
	ModelName       string `json:"model_name"`
	ContextWindow   int    `json:"context_window"`    // 上下文总窗口 (Prompt + Completion)
	MaxOutputTokens int    `json:"max_output_tokens"` // 单次最大输出上限
	Source          string `json:"source,omitempty"`  // api, configured, builtin, fallback, upstream_error
	Learned         bool   `json:"learned,omitempty"` // 是否为运行时自学习捕获的规格
}

// ErrModelContextExceeded 上下文预算超限公共错误哨兵
var ErrModelContextExceeded = errors.New("model context window exceeded by input prompt and output budget")

// ModelContextExceededError 显式结构化描述模型上下文预算超限错误 (Pre-LLM Guard)
type ModelContextExceededError struct {
	ContextSource   string `json:"context_source,omitempty"`
	ContextWindow   int    `json:"context_window"`
	SystemTokens    int    `json:"system_tokens"`
	PromptTokens    int    `json:"prompt_tokens"`
	RequestedOutput int    `json:"requested_output"`
	Reserve         int    `json:"reserve"`
	TotalEstimated  int    `json:"total_estimated"`
	ModelName       string `json:"model_name"`
}

func (e *ModelContextExceededError) Error() string {
	source := ""
	if e.ContextSource != "" {
		source = " (来源: " + contextSourceLabel(e.ContextSource) + ")"
	}
	return fmt.Sprintf("大模型上下文预算超限: 模型 [%s] 采用的上下文上限为 %d tokens%s，但装配总消耗达到 %d tokens (系统提示词: %d, 动态提示词: %d, 请求输出配额: %d, 安全边际: %d)。核心事实无法在当前模型上下文内容纳，已在发起网络请求前终止",
		e.ModelName, e.ContextWindow, source, e.TotalEstimated, e.SystemTokens, e.PromptTokens, e.RequestedOutput, e.Reserve)
}

func (e *ModelContextExceededError) Unwrap() error {
	return ErrModelContextExceeded
}

// CalculateEffectiveOutput 计算大模型请求的有效输出配额 (严格对齐 Pre-LLM Guard 与实际网络请求)
func CalculateEffectiveOutput(cfg model.AIConfig) int {
	return effectiveOutputForSpec(cfg, NewClient(cfg).modelSpec())
}

func effectiveOutputForSpec(cfg model.AIConfig, spec ModelSpec) int {
	effectiveOutput := cfg.MaxTokens
	if effectiveOutput <= 0 {
		effectiveOutput = spec.MaxOutputTokens
		if effectiveOutput <= 0 {
			effectiveOutput = 8192
		}
	}
	if spec.ContextWindow > 0 && effectiveOutput > spec.ContextWindow/2 {
		effectiveOutput = spec.ContextWindow / 2
	}
	return effectiveOutput
}

// DefaultModelSpecs 内置常见大模型系列的开箱即用规格知识库
var DefaultModelSpecs = map[string]ModelSpec{
	// DeepSeek 系列
	"deepseek-r1":    {ModelName: "deepseek-r1", ContextWindow: 65536, MaxOutputTokens: 8192},
	"deepseek-v3":    {ModelName: "deepseek-v3", ContextWindow: 65536, MaxOutputTokens: 8192},
	"deepseek-coder": {ModelName: "deepseek-coder", ContextWindow: 65536, MaxOutputTokens: 8192},
	// Qwen 2.5 系列
	"qwen2.5":       {ModelName: "qwen2.5", ContextWindow: 32768, MaxOutputTokens: 8192},
	"qwen2.5-coder": {ModelName: "qwen2.5-coder", ContextWindow: 131072, MaxOutputTokens: 8192},
	"qwen2":         {ModelName: "qwen2", ContextWindow: 32768, MaxOutputTokens: 8192},
	// LLaMA 系列
	"llama-3.3": {ModelName: "llama-3.3", ContextWindow: 131072, MaxOutputTokens: 8192},
	"llama-3.2": {ModelName: "llama-3.2", ContextWindow: 131072, MaxOutputTokens: 8192},
	"llama-3.1": {ModelName: "llama-3.1", ContextWindow: 131072, MaxOutputTokens: 8192},
	"llama-3":   {ModelName: "llama-3", ContextWindow: 8192, MaxOutputTokens: 4096},
	"llama-2":   {ModelName: "llama-2", ContextWindow: 4096, MaxOutputTokens: 2048},
	// OpenAI 系列
	"gpt-4o":        {ModelName: "gpt-4o", ContextWindow: 128000, MaxOutputTokens: 16384},
	"gpt-4o-mini":   {ModelName: "gpt-4o-mini", ContextWindow: 128000, MaxOutputTokens: 16384},
	"gpt-4-turbo":   {ModelName: "gpt-4-turbo", ContextWindow: 128000, MaxOutputTokens: 4096},
	"gpt-3.5-turbo": {ModelName: "gpt-3.5-turbo", ContextWindow: 16385, MaxOutputTokens: 4096},
	"o1":            {ModelName: "o1", ContextWindow: 128000, MaxOutputTokens: 32768},
	"o3-mini":       {ModelName: "o3-mini", ContextWindow: 128000, MaxOutputTokens: 32768},
	// Claude 系列
	"claude-3-5-sonnet": {ModelName: "claude-3-5-sonnet", ContextWindow: 200000, MaxOutputTokens: 8192},
	"claude-3-haiku":    {ModelName: "claude-3-haiku", ContextWindow: 200000, MaxOutputTokens: 4096},
	// 兜底规格 (安全保守默认)
	"default_fallback": {ModelName: "default_fallback", ContextWindow: 8192, MaxOutputTokens: 4096},
}

var (
	// contextLimitRegexes 用于从上游模型报错中自学习准确的物理上下文窗口
	ollamaNumCtxRegex   = regexp.MustCompile(`num_ctx\s+(\d+)`)
	contextLimitRegexes = []*regexp.Regexp{
		regexp.MustCompile(`(?i)maximum context length is (\d+) tokens`),
		regexp.MustCompile(`(?i)exceeds the maximum.*?context.*?(\d+)`),
		regexp.MustCompile(`(?i)context length of (\d+)`),
		regexp.MustCompile(`(?i)max.*?limit.*?(\d+)\s*tokens`),
		regexp.MustCompile(`(?i)maximum of (\d+) tokens`),
	}
)

// TokenSpecManager 负责模型 Token 规格感知、自学习与本地 Token 预估
type TokenSpecManager struct {
	mu    sync.RWMutex
	specs map[string]ModelSpec
}

var (
	defaultTokenSpecManager *TokenSpecManager
	tokenSpecManagerOnce    sync.Once
)

// GetDefaultTokenSpecManager 获取单例 Token 规格管理器
func GetDefaultTokenSpecManager() *TokenSpecManager {
	tokenSpecManagerOnce.Do(func() {
		defaultTokenSpecManager = NewTokenSpecManager()
	})
	return defaultTokenSpecManager
}

// NewTokenSpecManager 实例化 Token 规格管理器
func NewTokenSpecManager() *TokenSpecManager {
	m := &TokenSpecManager{
		specs: make(map[string]ModelSpec),
	}
	// 加载内置字典
	for k, v := range DefaultModelSpecs {
		v.Source = "builtin"
		if k == "default_fallback" {
			v.Source = "fallback"
		}
		m.specs[k] = v
	}
	return m
}

// GetModelSpec 获取指定模型的 Token 规格 (优先精确匹配，其次前缀匹配，最后兜底)
func (tm *TokenSpecManager) GetModelSpec(modelName string) ModelSpec {
	tm.mu.RLock()
	defer tm.mu.RUnlock()

	cleanName := strings.ToLower(strings.TrimSpace(modelName))
	if cleanName == "" {
		return tm.specs["default_fallback"]
	}

	// 1. 精确匹配
	if spec, ok := tm.specs[cleanName]; ok {
		return spec
	}

	// 2. Prefer the most specific family; map iteration order must not select
	// llama-3's 8k window for llama-3.3, or qwen2 for qwen2.5-coder.
	bestPrefix := ""
	var bestSpec ModelSpec
	for prefix, spec := range tm.specs {
		if prefix == "default_fallback" {
			continue
		}
		if strings.Contains(cleanName, prefix) && (len(prefix) > len(bestPrefix) || (len(prefix) == len(bestPrefix) && prefix < bestPrefix)) {
			bestPrefix, bestSpec = prefix, spec
		}
	}
	if bestPrefix != "" {
		bestSpec.ModelName = modelName
		return bestSpec
	}

	// 3. 兜底安全值
	fallback := tm.specs["default_fallback"]
	fallback.ModelName = modelName
	return fallback
}

// RegisterOrUpdateSpec 注册或更新模型规格
func (tm *TokenSpecManager) RegisterOrUpdateSpec(spec ModelSpec) {
	tm.mu.Lock()
	defer tm.mu.Unlock()
	cleanName := strings.ToLower(strings.TrimSpace(spec.ModelName))
	if cleanName != "" {
		tm.specs[cleanName] = spec
	}
}

// LearnFromError 从上游 400/422 报错文本中反向学习并持久化真实上下文上限
func (tm *TokenSpecManager) LearnFromError(modelName string, errMsg string) (int, bool) {
	if strings.TrimSpace(errMsg) == "" {
		return 0, false
	}

	for _, re := range contextLimitRegexes {
		matches := re.FindStringSubmatch(errMsg)
		if len(matches) >= 2 {
			var limit int
			if n, err := fmt.Sscanf(matches[1], "%d", &limit); err == nil && n == 1 && limit > 512 {
				tm.mu.Lock()
				cleanName := strings.ToLower(strings.TrimSpace(modelName))
				curSpec := tm.specs["default_fallback"]
				if s, ok := tm.specs[cleanName]; ok {
					curSpec = s
				}
				curSpec.ModelName = modelName
				curSpec.ContextWindow = limit
				if curSpec.MaxOutputTokens >= limit/2 {
					curSpec.MaxOutputTokens = limit / 4
					if curSpec.MaxOutputTokens < 1024 {
						curSpec.MaxOutputTokens = 1024
					}
				}
				curSpec.Learned = true
				tm.specs[cleanName] = curSpec
				tm.mu.Unlock()
				return limit, true
			}
		}
	}
	return 0, false
}

// EstimateTokens 启发式快速估算字符串的 Token 数量 (兼顾中文、英文与排障日志代码特征)
func (tm *TokenSpecManager) EstimateTokens(text string) int {
	if text == "" {
		return 0
	}

	chineseRunes := 0
	otherRunes := 0

	for _, r := range text {
		if unicode.Is(unicode.Han, r) {
			chineseRunes++
		} else {
			otherRunes++
		}
	}

	// 中文约 1 Token ≈ 1.5 ~ 1.8 字符 (按 0.65 Token/字符 估算)
	// 英文及代码约 1 Token ≈ 3.5 ~ 4 字符 (按 0.3 Token/字符 估算)
	est := int(float64(chineseRunes)*0.68 + float64(otherRunes)*0.28)
	if est < 1 && len(text) > 0 {
		est = 1
	}
	return est
}

// TruncateText 按 Token 预算安全截断文本 (保留头部)
func (tm *TokenSpecManager) TruncateText(text string, maxTokens int) string {
	if maxTokens <= 0 || text == "" {
		return ""
	}
	curTokens := tm.EstimateTokens(text)
	if curTokens <= maxTokens {
		return text
	}

	suffix := "\n...[因 Token 预算限制已截断]"
	suffixTokens := tm.EstimateTokens(suffix)
	contentBudget := maxTokens - suffixTokens
	if contentBudget < 5 {
		contentBudget = 5
	}

	ratio := float64(contentBudget) / float64(curTokens)
	targetRuneCount := int(float64(len([]rune(text))) * ratio)
	if targetRuneCount <= 0 {
		targetRuneCount = 5
	}
	runes := []rune(text)
	if targetRuneCount > len(runes) {
		targetRuneCount = len(runes)
	}

	return string(runes[:targetRuneCount]) + suffix
}

// ProbeOllamaContextLength 尝试向 Ollama /api/show 嗅探实际配置的 num_ctx 上下文长度
func ProbeOllamaContextLength(baseURL, modelName string, timeout time.Duration) (int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	client := NewClient(model.AIConfig{BaseURL: baseURL, Model: modelName, Provider: "ollama"})
	if spec, ok := client.discoverModelSpec(ctx); ok {
		return spec.ContextWindow, nil
	}
	return 0, fmt.Errorf("serving context limit not available")
}
