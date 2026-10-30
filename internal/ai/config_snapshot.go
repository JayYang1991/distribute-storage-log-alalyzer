package ai

import "dist-log-analyzer/internal/model"

// Client configurations are immutable once published. A value copy alone still
// shares model profiles and optional pointer fields with HTTP callers.
func cloneAIConfig(cfg model.AIConfig) model.AIConfig {
	result := cfg
	result.Capabilities = append([]string{}, cfg.Capabilities...)
	if cfg.Pricing != nil {
		value := *cfg.Pricing
		result.Pricing = &value
	}
	if cfg.Temperature != nil {
		value := *cfg.Temperature
		result.Temperature = &value
	}
	if cfg.ShowArchiveCopilotBtn != nil {
		value := *cfg.ShowArchiveCopilotBtn
		result.ShowArchiveCopilotBtn = &value
	}
	if cfg.Models != nil {
		result.Models = append([]model.AIModelProfile{}, cfg.Models...)
		for n := range result.Models {
			result.Models[n].Capabilities = append([]string{}, cfg.Models[n].Capabilities...)
			if cfg.Models[n].Pricing != nil {
				value := *cfg.Models[n].Pricing
				result.Models[n].Pricing = &value
			}
			if cfg.Models[n].Temperature != nil {
				value := *cfg.Models[n].Temperature
				result.Models[n].Temperature = &value
			}
		}
	}
	return result
}
