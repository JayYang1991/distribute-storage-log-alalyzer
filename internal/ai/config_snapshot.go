package ai

import "dist-log-analyzer/internal/model"

// Client configurations are immutable once published. A value copy alone still
// shares model profiles and optional pointer fields with HTTP callers.
func cloneAIConfig(cfg model.AIConfig) model.AIConfig {
	result := cfg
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
			if cfg.Models[n].Temperature != nil {
				value := *cfg.Models[n].Temperature
				result.Models[n].Temperature = &value
			}
		}
	}
	return result
}
