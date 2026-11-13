package config

import (
	"encoding/json"
	"fmt"
	"os"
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
	RepoPath        string   `json:"repo_path"`
	RepoID          string   `json:"repo_id"`
	Ref             string   `json:"ref"`
	Languages       []string `json:"languages"`
	Exclude         []string `json:"exclude"`
	ProductVersions []string `json:"product_versions"`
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
