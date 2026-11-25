package config

import (
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"strings"
)

// Config represents the complete logkb configuration (logkb.config/v1).
type Config struct {
	SchemaVersion string          `json:"schema_version"`
	Source        SourceConfig    `json:"source"`
	Workspace     string          `json:"workspace"`
	Analysis      AnalysisConfig  `json:"analysis"`
	Embedding     EmbeddingConfig `json:"embedding"`
	Limits        LimitsConfig    `json:"limits"`
	Qdrant        QdrantConfig    `json:"qdrant"`
}

type SourceConfig struct {
	RepoPath              string    `json:"repo_path"`
	RepoID                string    `json:"repo_id"`
	Ref                   string    `json:"ref"`
	Languages             []string  `json:"languages"`
	Exclude               []string  `json:"exclude"`
	ProductVersions       []string  `json:"product_versions"`
	LogRuleMode           string    `json:"log_rule_mode,omitempty"`
	LogRules              []LogRule `json:"log_rules,omitempty"`
	EnableClangPreprocess bool      `json:"enable_clang_preprocess,omitempty"`
}

// LogRule defines a user-configurable log function or macro extraction rule.
type LogRule struct {
	ID             string              `json:"id,omitempty"`
	Languages      []string            `json:"languages"`
	Style          string              `json:"style,omitempty"`
	Names          []string            `json:"names,omitempty"`
	NameRegex      string              `json:"name_regex,omitempty"`
	Level          LevelRule           `json:"level,omitempty"`
	Format         FormatRule          `json:"format"`
	ParamsFrom     *int                `json:"params_from,omitempty"`
	MacroExpansion *MacroExpansionRule `json:"macro_expansion,omitempty"`
}

// MacroExpansionRule describes implicit prefix/fields injected by a log macro.
type MacroExpansionRule struct {
	PrefixTemplate string   `json:"prefix_template,omitempty"`
	PrefixRegex    string   `json:"prefix_regex,omitempty"`
	InjectedFields []string `json:"injected_fields,omitempty"`
}

// LevelRule describes how to determine the log level for a matched call.
type LevelRule struct {
	Fixed         string            `json:"fixed,omitempty"`
	FromNameGroup int               `json:"from_name_group,omitempty"`
	ArgIndex      *int              `json:"arg_index,omitempty"`
	Map           map[string]string `json:"map,omitempty"`
	Default       string            `json:"default,omitempty"`
}

// FormatRule describes where the format string is located and how placeholders are parsed.
type FormatRule struct {
	ArgIndex      *int   `json:"arg_index,omitempty"`
	TemplateStyle string `json:"template_style,omitempty"`
}

type AnalysisConfig struct {
	BaseURL         string  `json:"base_url"`
	APIKeyEnv       string  `json:"api_key_env,omitempty"`
	Model           string  `json:"model"`
	Revision        string  `json:"revision,omitempty"`
	ContextWindow   int     `json:"context_window"`
	MaxInputTokens  int     `json:"max_input_tokens"`
	MaxOutputTokens int     `json:"max_output_tokens"`
	Temperature     float64 `json:"temperature"`
	TimeoutSeconds  int     `json:"timeout_seconds"`
	Concurrency     int     `json:"concurrency"`
	Stream          bool    `json:"stream,omitempty"`
}

type EmbeddingConfig struct {
	BaseURL        string `json:"base_url"`
	APIKeyEnv      string `json:"api_key_env,omitempty"`
	Model          string `json:"model"`
	Revision       string `json:"revision,omitempty"`
	Dimensions     int    `json:"dimensions"`
	Distance       string `json:"distance"`
	DocumentPrefix string `json:"document_prefix,omitempty"`
	QueryPrefix    string `json:"query_prefix,omitempty"`
	BatchSize      int    `json:"batch_size"`
}

type LimitsConfig struct {
	ParseWorkers      int `json:"parse_workers"`
	MaxCallDepth      int `json:"max_call_depth"`
	MaxContextSymbols int `json:"max_context_symbols"`
	RequestsPerMinute int `json:"requests_per_minute"`
	TokensPerMinute   int `json:"tokens_per_minute"`
	MaxTotalTokens    int `json:"max_total_tokens"`
	MaxRetries        int `json:"max_retries"`
}

type QdrantConfig struct {
	URL       string `json:"url"`
	APIKeyEnv string `json:"api_key_env,omitempty"`
	Alias     string `json:"alias"`
}

// LoadConfig reads and parses a JSON config file.
func LoadConfig(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file %q: %w", path, err)
	}

	var cfg Config
	dec := json.NewDecoder(strings.NewReader(string(data)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return nil, fmt.Errorf("config JSON decode error: %w", err)
	}

	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("config validation error: %w", err)
	}

	return &cfg, nil
}

// Validate ensures all required configuration invariants are met.
func (c *Config) Validate() error {
	if c.SchemaVersion != "logkb.config/v1" {
		return fmt.Errorf("unsupported schema_version %q, expected 'logkb.config/v1'", c.SchemaVersion)
	}
	if c.Source.RepoPath == "" {
		return fmt.Errorf("source.repo_path must not be empty")
	}
	if c.Source.RepoID == "" {
		return fmt.Errorf("source.repo_id must not be empty")
	}
	if c.Source.Ref == "" {
		return fmt.Errorf("source.ref must not be empty")
	}
	if len(c.Source.Languages) == 0 {
		return fmt.Errorf("source.languages must contain at least one language")
	}
	if err := c.validateLogRules(); err != nil {
		return err
	}
	if c.Workspace == "" {
		return fmt.Errorf("workspace must not be empty")
	}
	if c.Analysis.BaseURL == "" || c.Analysis.Model == "" {
		return fmt.Errorf("analysis.base_url and analysis.model must not be empty")
	}
	if c.Analysis.Concurrency <= 0 {
		c.Analysis.Concurrency = 1
	}
	if c.Embedding.BaseURL == "" || c.Embedding.Model == "" {
		return fmt.Errorf("embedding.base_url and embedding.model must not be empty")
	}
	if c.Embedding.Dimensions <= 0 {
		return fmt.Errorf("embedding.dimensions must be positive")
	}
	if c.Embedding.Distance == "" {
		c.Embedding.Distance = "Cosine"
	}
	if c.Qdrant.URL == "" {
		return fmt.Errorf("qdrant.url must not be empty")
	}
	if c.Qdrant.Alias == "" {
		return fmt.Errorf("qdrant.alias must not be empty")
	}
	return nil
}

// Redacted returns a safe-to-log copy of the config without secrets.
func (c *Config) Redacted() *Config {
	cp := *c
	return &cp
}

func (c *Config) validateLogRules() error {
	switch c.Source.LogRuleMode {
	case "", "merge", "override":
	default:
		return fmt.Errorf("unsupported source.log_rule_mode %q, expected 'merge' or 'override'", c.Source.LogRuleMode)
	}

	for i := range c.Source.LogRules {
		r := &c.Source.LogRules[i]
		if len(r.Languages) == 0 {
			return fmt.Errorf("source.log_rules[%d].languages must contain at least one language", i)
		}
		switch r.Style {
		case "", "call", "stream":
		default:
			return fmt.Errorf("source.log_rules[%d].style %q must be 'call' or 'stream'", i, r.Style)
		}
		if len(r.Names) == 0 && r.NameRegex == "" {
			return fmt.Errorf("source.log_rules[%d] must specify 'names' or 'name_regex'", i)
		}
		if r.NameRegex != "" {
			if _, err := regexp.Compile(r.NameRegex); err != nil {
				return fmt.Errorf("source.log_rules[%d].name_regex invalid: %w", i, err)
			}
		}
		if r.Level.ArgIndex != nil && *r.Level.ArgIndex < 0 {
			return fmt.Errorf("source.log_rules[%d].level.arg_index must be >= 0", i)
		}
		if r.Level.FromNameGroup < 0 {
			return fmt.Errorf("source.log_rules[%d].level.from_name_group must be >= 0", i)
		}
		if r.Level.FromNameGroup > 0 && r.NameRegex == "" {
			return fmt.Errorf("source.log_rules[%d].level.from_name_group requires name_regex", i)
		}
		if r.Format.ArgIndex != nil && *r.Format.ArgIndex < -1 {
			return fmt.Errorf("source.log_rules[%d].format.arg_index must be >= -1", i)
		}
		switch r.Format.TemplateStyle {
		case "", "auto", "printf", "brace", "literal":
		default:
			return fmt.Errorf("source.log_rules[%d].format.template_style %q must be 'auto', 'printf', 'brace', or 'literal'", i, r.Format.TemplateStyle)
		}
		if r.ParamsFrom != nil && *r.ParamsFrom < 0 {
			return fmt.Errorf("source.log_rules[%d].params_from must be >= 0", i)
		}
		if r.MacroExpansion != nil && r.MacroExpansion.PrefixRegex != "" {
			if _, err := regexp.Compile(r.MacroExpansion.PrefixRegex); err != nil {
				return fmt.Errorf("source.log_rules[%d].macro_expansion.prefix_regex invalid: %w", i, err)
			}
		}
	}
	return nil
}
