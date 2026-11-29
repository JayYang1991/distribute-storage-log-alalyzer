package ai

import (
	"context"
	"fmt"
	"strings"

	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
)

// CompleteDiagnosisStream uses the owner's effective model configuration and streams tokens
// to onChunk in real time as they arrive.
func (s *Service) CompleteDiagnosisStream(ctx context.Context, username, system, prompt string, onChunk func(string) error) (string, model.AIConfig, TokenUsage, error) {
	return s.CompleteDiagnosisStreamWithSelector(ctx, username, ModelSelector{}, system, prompt, onChunk)
}

// CompleteDiagnosisStreamWithSelector 使用指定选择器在模型分组与档案池中负载均衡选路并执行流式推演
func (s *Service) CompleteDiagnosisStreamWithSelector(ctx context.Context, username string, selector ModelSelector, system, prompt string, onChunk func(string) error) (string, model.AIConfig, TokenUsage, error) {
	_, baseCfg := s.getClientForUser(username)
	if !baseCfg.Enabled {
		return "", baseCfg, TokenUsage{}, fmt.Errorf("未启用 AI 模型")
	}

	if selector.EstimatedTokens <= 0 {
		selector.EstimatedTokens = (len(system) + len(prompt)) / 3
	}

	maxAttempts := 1
	if s.modelRouter != nil && (selector.ModelGroup != "" || len(selector.ModelIDs) > 1) {
		candidates := s.modelRouter.FilterCandidates(baseCfg, selector)
		if len(candidates) > 1 {
			maxAttempts = 2
		}
	}

	var lastErr error
	var finalAnswer string
	var finalCfg model.AIConfig
	var finalUsage TokenUsage

	for attempt := 0; attempt < maxAttempts; attempt++ {
		cfg := cloneAIConfig(baseCfg)
		var doneFunc func(outcome *StreamChatOutcome, err error) = func(*StreamChatOutcome, error) {}

		if s.modelRouter != nil && (selector.ModelGroup != "" || len(selector.ModelIDs) > 0 || len(cfg.Models) > 1) {
			profile, done, err := s.modelRouter.SelectModelProfile(cfg, selector)
			if err == nil {
				cfg.SetActiveModel(profile.ID)
				doneFunc = done
			} else if selector.ModelGroup != "" || len(selector.ModelIDs) > 0 {
				return "", cfg, TokenUsage{}, err
			}
		}

		if !cfg.IsConfigured() {
			return "", cfg, TokenUsage{}, fmt.Errorf("未配置有效的 AI 模型")
		}

		client := s.newClient(cfg)
		client.resolveModelSpec(ctx)

		var answer strings.Builder
		var streamOpts []StreamOptions
		if selector.Temperature != nil || cfg.MaxTokens > 0 {
			opt := DefaultStreamOptions()
			opt.Temperature = client.cfg.GetEffectiveTemperature()
			if selector.Temperature != nil {
				opt.Temperature = *selector.Temperature
			}
			if cfg.MaxTokens > 0 {
				opt.MaxTokens = client.effectiveOutput()
			}
			streamOpts = append(streamOpts, opt)
		}

		outcome, err := client.StreamChatWithOutcome(ctx, prompt, AssemblyResult{Prompt: prompt, SystemPrompt: system}, func(chunk string) error {
			if answer.Len()+len(chunk) > 1280000 {
				return fmt.Errorf("diagnosis response exceeds limit")
			}
			answer.WriteString(chunk)
			if onChunk != nil {
				return onChunk(chunk)
			}
			return nil
		}, streamOpts...)

		doneFunc(outcome, err)

		usage := TokenUsage{}
		if outcome != nil {
			usage = outcome.Usage
			if outcome.ModelID != "" {
				cfg.SetActiveModel(outcome.ModelID)
			}
		}

		if err == nil && (outcome == nil || !outcome.Completed) {
			err = fmt.Errorf("diagnosis model stream did not complete")
		}

		// 若无错误，成功交付
		if err == nil {
			return answer.String(), cfg, usage, nil
		}

		lastErr = err
		finalAnswer = answer.String()
		finalCfg = cfg
		finalUsage = usage

		// 若已经向外部输出了部分 Token，或者 context 已经取消，则不触发组内无感切换
		if answer.Len() > 0 || ctx.Err() != nil {
			break
		}
	}

	return finalAnswer, finalCfg, finalUsage, lastErr
}

// CompleteDiagnosis uses the owner's effective model configuration. Output and
// tool loops are bounded by the diagnosis executor independently of HTTP clients.
func (s *Service) CompleteDiagnosis(ctx context.Context, username, system, prompt string) (string, TokenUsage, error) {
	ans, _, usage, err := s.CompleteDiagnosisStream(ctx, username, system, prompt, nil)
	return ans, usage, err
}

// DiagnosisBudgetContext shares the selected deployment's budget with the engine.
func (s *Service) DiagnosisBudgetContext(ctx context.Context, username string) context.Context {
	client, _ := s.getClientForUser(username)
	return aicontext.WithPlanner(ctx, func(ctx context.Context, system, prompt string) aicontext.Budget {
		return client.RequestBudget(ctx, []map[string]string{{"role": "system", "content": system}, {"role": "user", "content": prompt}}, 0)
	})
}
