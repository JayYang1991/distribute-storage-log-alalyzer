package agentcli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"dist-log-analyzer/internal/diagnosisclient"
)

type Config struct {
	ManagerURL             string                     `json:"manager_url"`
	RelayIP                string                     `json:"relay_ip,omitempty"`
	EnableForwarding       bool                       `json:"enable_forwarding,omitempty"`
	ForwardPort            int                        `json:"forward_port,omitempty"`
	ForwardListen          string                     `json:"forward_listen,omitempty"`
	Token                  string                     `json:"runtime_token,omitempty"`
	TokenEnv               string                     `json:"runtime_token_env,omitempty"`
	StateDir               string                     `json:"state_dir,omitempty"`
	DefaultExecutor        string                     `json:"default_executor,omitempty"`
	MaxRetries             int                        `json:"max_retries,omitempty"`
	MaxConcurrency         int                        `json:"max_concurrency,omitempty"`
	MaxDownloadConcurrency int                        `json:"max_download_concurrency,omitempty"`
	SessionIdleTTLSec      int                        `json:"session_idle_ttl_sec,omitempty"`
	RemoteConfigPolicy     string                     `json:"remote_config_policy,omitempty"`
	Executors              []diagnosisclient.Executor `json:"executors"`
	ManagedProcesses       []ManagedProcessConfig     `json:"managed_processes,omitempty"`
}

// ManagedProcessConfig declares a local sidecar process (such as an IM adapter
// or exporter) supervised by agent-cli daemon. Strictly local-only: never synced
// from Manager remote configuration updates.
type ManagedProcessConfig struct {
	Name          string            `json:"name"`
	Enabled       *bool             `json:"enabled,omitempty"`
	Command       string            `json:"command"`
	Args          []string          `json:"args,omitempty"`
	WorkDir       string            `json:"work_dir,omitempty"`
	Env           map[string]string `json:"env,omitempty"`
	EnvFrom       []string          `json:"env_from,omitempty"`
	RestartPolicy string            `json:"restart_policy,omitempty"` // always | on_failure | never
	MaxRestarts   int               `json:"max_restarts,omitempty"`   // 0 = unlimited
	StopGraceSec  int               `json:"stop_grace_sec,omitempty"` // default 10
	LogFile       string            `json:"log_file,omitempty"`       // default {state_dir}/logs/{name}.log
}

// IsEnabled returns true unless explicitly set to false.
func (c ManagedProcessConfig) IsEnabled() bool {
	if c.Enabled == nil {
		return true
	}
	return *c.Enabled
}

func DefaultConfigPath() string {
	if exe, err := os.Executable(); err == nil {
		colocated := filepath.Join(filepath.Dir(exe), "config.json")
		if _, err := os.Stat(colocated); err == nil {
			return colocated
		}
	}
	if _, err := os.Stat("config.json"); err == nil {
		return "config.json"
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "agent-cli.json"
	}
	return filepath.Join(dir, "dist-log-agent", "config.json")
}

func LoadConfig(path string) (Config, error) {
	var cfg Config
	f, err := os.Open(path)
	if err != nil {
		return cfg, err
	}
	defer f.Close()
	d := json.NewDecoder(io.LimitReader(f, 1<<20))
	d.DisallowUnknownFields()
	if err = d.Decode(&cfg); err != nil {
		return cfg, err
	}
	if d.Decode(&struct{}{}) != io.EOF {
		return cfg, fmt.Errorf("configuration must contain one JSON object")
	}
	return cfg, nil
}

func SaveConfig(path string, cfg Config) error {
	path, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	if err = os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	// Configuration edits are explicit local administrative operations. Keep
	// secrets out of stdout, restrict Unix permissions, and avoid partial writes.
	f, err := os.CreateTemp(filepath.Dir(path), ".agent-cli-config-")
	if err != nil {
		return err
	}
	temp := f.Name()
	defer os.Remove(temp)
	if err = f.Chmod(0600); err == nil {
		_, err = f.Write(append(data, '\n'))
	}
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(temp, path)
}

func (cfg Config) StatePath(configPath string) string {
	dir := cfg.StateDir
	if dir == "" {
		dir = "state"
	}
	if !filepath.IsAbs(dir) {
		dir = filepath.Join(filepath.Dir(configPath), dir)
	}
	return dir
}

func (cfg Config) GetForwardPort() int {
	if cfg.ForwardPort > 0 {
		return cfg.ForwardPort
	}
	return diagnosisclient.DefaultForwardPort
}

func (cfg Config) GetForwardListen() string {
	if cfg.ForwardListen != "" {
		return cfg.ForwardListen
	}
	return "0.0.0.0"
}

func (cfg Config) Client(configPath, version string) *diagnosisclient.Client {
	token := cfg.Token
	if cfg.TokenEnv != "" {
		token = os.Getenv(cfg.TokenEnv)
	}
	items := append([]diagnosisclient.Executor{}, cfg.Executors...)
	for n := range items {
		if items[n].APIKeyEnv != "" {
			items[n].Model.APIKey = os.Getenv(items[n].APIKeyEnv)
		}
	}
	managerURL := cfg.ManagerURL
	targetManagerURL := ""
	if cfg.RelayIP != "" {
		endpoint, err := diagnosisclient.ResolveRelayEndpoint(cfg.RelayIP, diagnosisclient.DefaultForwardPort)
		if err == nil {
			targetManagerURL = cfg.ManagerURL
			managerURL = endpoint
		}
	}
	return &diagnosisclient.Client{
		ManagerURL:             managerURL,
		TargetManagerURL:       targetManagerURL,
		RelayIP:                cfg.RelayIP,
		Token:                  token,
		HTTP:                   diagnosisclient.NewOptimizedHTTPClient(),
		Executors:              items,
		DefaultExecutor:        cfg.DefaultExecutor,
		MaxRetries:             cfg.MaxRetries,
		MaxConcurrency:         cfg.MaxConcurrency,
		MaxDownloadConcurrency: cfg.MaxDownloadConcurrency,
		SessionIdleTTL:         time.Duration(cfg.SessionIdleTTLSec) * time.Second,
		RemoteConfigPolicy:     cfg.RemoteConfigPolicy,
		WorkDir:                cfg.StatePath(configPath),
		ConfigPath:             configPath,
		Version:                version,
		OnExecutorsUpdated: func(updated []diagnosisclient.Executor) error {
			loaded, err := LoadConfig(configPath)
			if err != nil {
				loaded = cfg
			}
			prevByID := make(map[string]diagnosisclient.Executor, len(loaded.Executors))
			for _, ex := range loaded.Executors {
				prevByID[ex.ID] = ex
			}
			for i := range updated {
				if updated[i].APIKeyEnv != "" {
					if prev, ok := prevByID[updated[i].ID]; ok && prev.Model.APIKey == "" && updated[i].Model.APIKey == os.Getenv(updated[i].APIKeyEnv) {
						// Do not serialize env-resolved secrets back onto config.json.
						updated[i].Model.APIKey = ""
					}
				}
			}
			loaded.Executors = updated
			return SaveConfig(configPath, loaded)
		},
		OnTokenReceived: func(tok string) error {
			loaded, err := LoadConfig(configPath)
			if err != nil {
				loaded = cfg
			}
			loaded.Token = tok
			if loaded.TokenEnv == "DIAGNOSIS_RUNTIME_TOKEN" && os.Getenv("DIAGNOSIS_RUNTIME_TOKEN") == "" {
				loaded.TokenEnv = ""
			}
			return SaveConfig(configPath, loaded)
		},
	}
}
