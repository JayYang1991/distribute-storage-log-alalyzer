package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"dist-log-analyzer/internal/agentcli"
	"dist-log-analyzer/internal/diagnosisclient"
	"dist-log-analyzer/internal/model"
)

var Version = "dev"

func main() {
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, "agent-cli:", err)
		os.Exit(1)
	}
}

const help = `agent-cli: persistent multi-agent execution node

Commands:
  init --manager-url URL --config FILE     Create local configuration (no overwrite)
  check --config FILE                     Validate configuration without connecting
  test [--config FILE] [--id ID] [--prompt TEXT] [--json]
                                          Test a configured agent executor locally
  agents list --config FILE               Discover configured local executors
  agents test [--config FILE] [--id ID] [--prompt TEXT] [--json]
                                          Test a configured agent executor locally
  agents add --config FILE --id ID --kind api|codex|claude|opencode|command
             [--command PATH] [--arg VALUE ...] [--model MODEL --base-url URL --key-env NAME]
  agents remove --config FILE --id ID      Remove a local executor
  register --config FILE                   Register runtime and executable agent capabilities once
  run --config FILE                        Run continuously in foreground (for systemd)
  daemon start|stop|restart|status --config FILE
  service run --config FILE                Windows Service Control Manager entry point
  version

Runtime credential: DIAGNOSIS_RUNTIME_TOKEN (or runtime_token_env in config).
Configuration defaults to the per-user dist-log-agent/config.json directory.
The daemon reconnects and re-registers capabilities automatically. Local agents
are explicitly configured; discovered executables are not automatically trusted.
`

type repeatedArgs []string

func (a *repeatedArgs) String() string         { return strings.Join(*a, " ") }
func (a *repeatedArgs) Set(value string) error { *a = append(*a, value); return nil }

func run(ctx context.Context, args []string, out io.Writer) error {
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := io.WriteString(out, help)
		return err
	}
	if args[0] == "version" || args[0] == "--version" {
		_, err := fmt.Fprintln(out, "agent-cli", Version)
		return err
	}
	command := args[0]
	rest := args[1:]
	action := ""
	if command == "daemon" || command == "agents" || command == "service" {
		if len(rest) == 0 {
			return fmt.Errorf("%s requires an action", command)
		}
		action = rest[0]
		rest = rest[1:]
	}
	fs := flag.NewFlagSet("agent-cli "+command, flag.ContinueOnError)
	fs.SetOutput(out)
	configPath := fs.String("config", agentcli.DefaultConfigPath(), "local configuration file")
	manager := fs.String("manager-url", "", "Manager HTTP/HTTPS URL")
	id := fs.String("id", "", "executor ID")
	kind := fs.String("kind", "", "api, codex, claude, opencode or command")
	name := fs.String("name", "", "executor display name")
	executable := fs.String("command", "", "native executable path")
	modelName := fs.String("model", "", "model name")
	baseURL := fs.String("base-url", "", "model API URL")
	keyEnv := fs.String("key-env", "DIAGNOSIS_AI_API_KEY", "model credential environment variable")
	prompt := fs.String("prompt", "", "test probe prompt to send to agent")
	promptFile := fs.String("prompt-file", "", "read test probe prompt from file")
	asJSON := fs.Bool("json", false, "output test result in JSON format")
	var extra repeatedArgs
	fs.Var(&extra, "arg", "argument for command protocol (repeatable)")
	if err := fs.Parse(rest); err != nil {
		if err == flag.ErrHelp {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected positional arguments")
	}
	path, err := filepath.Abs(*configPath)
	if err != nil {
		return err
	}
	if command == "init" {
		if _, e := os.Stat(path); e == nil {
			return fmt.Errorf("configuration already exists")
		} else if !os.IsNotExist(e) {
			return e
		}
		cfg := agentcli.Config{ManagerURL: *manager, TokenEnv: "DIAGNOSIS_RUNTIME_TOKEN", DefaultExecutor: "codex", Executors: []diagnosisclient.Executor{{ID: "codex", Name: "Codex CLI", Kind: "codex", Command: "codex"}}}
		if err = agentcli.SaveConfig(path, cfg); err != nil {
			return err
		}
		fmt.Fprintln(out, "Configuration created:", path)
		return nil
	}
	if command == "daemon" {
		switch action {
		case "start":
			err = agentcli.Start(path)
		case "stop":
			err = agentcli.Stop(path)
		case "restart":
			if _, e := agentcli.Control(path, "status"); e == nil {
				if err = agentcli.Stop(path); err != nil {
					return err
				}
			}
			err = agentcli.Start(path)
		case "status":
			var status agentcli.Status
			status, err = agentcli.Control(path, "status")
			if err == nil {
				return json.NewEncoder(out).Encode(status)
			}
		default:
			return fmt.Errorf("unknown daemon action")
		}
		if err == nil {
			fmt.Fprintln(out, "daemon", action, "completed")
		}
		return err
	}
	if command == "service" {
		if action != "run" {
			return fmt.Errorf("use packaged service installation scripts")
		}
		return agentcli.RunService(path, Version)
	}
	if command == "run" {
		return agentcli.RunDaemon(ctx, path, Version)
	}
	cfg, err := agentcli.LoadConfig(path)
	if err != nil {
		return err
	}
	if command == "agents" {
		switch action {
		case "list":
			return json.NewEncoder(out).Encode(cfg.Client(path, Version).Discover(ctx))
		case "test":
			client := cfg.Client(path, Version)
			opts := diagnosisclient.TestOptions{
				ExecutorID: *id,
				Prompt:     *prompt,
				Out:        out,
				LiveOutput: !*asJSON,
				AsJSON:     *asJSON,
			}
			res, testErr := client.TestExecutor(ctx, opts)
			if *asJSON && res != nil {
				_ = json.NewEncoder(out).Encode(res)
			}
			return testErr
		case "add":
			if *id == "" || *kind == "" {
				return fmt.Errorf("--id and --kind required")
			}
			e := diagnosisclient.Executor{ID: *id, Name: *name, Kind: *kind, Command: *executable, Args: extra, APIKeyEnv: *keyEnv}
			e.Model.Model = *modelName
			if *kind == "api" {
				e.Model = model.AIConfig{Enabled: true, Provider: "openai", BaseURL: *baseURL, Model: *modelName, TimeoutSec: 300}
			}
			items := []diagnosisclient.Executor{}
			for _, old := range cfg.Executors {
				if old.ID != e.ID {
					items = append(items, old)
				}
			}
			items = append(items, e)
			if err = diagnosisclient.ValidateExecutors(items); err != nil {
				return err
			}
			cfg.Executors = items
			if cfg.DefaultExecutor == "" {
				cfg.DefaultExecutor = e.ID
			}
		case "remove":
			if *id == "" {
				return fmt.Errorf("--id required")
			}
			items := []diagnosisclient.Executor{}
			for _, old := range cfg.Executors {
				if old.ID != *id {
					items = append(items, old)
				}
			}
			cfg.Executors = items
			if cfg.DefaultExecutor == *id {
				cfg.DefaultExecutor = ""
				if len(items) > 0 {
					cfg.DefaultExecutor = items[0].ID
				}
			}
		default:
			return fmt.Errorf("unknown agents action")
		}
		if err = agentcli.SaveConfig(path, cfg); err != nil {
			return err
		}
		fmt.Fprintln(out, "Local executors updated; run register or restart the daemon to apply.")
		return nil
	}
	client := cfg.Client(path, Version)
	switch command {
	case "test":
		probePrompt := *prompt
		if *promptFile != "" {
			data, err := os.ReadFile(*promptFile)
			if err != nil {
				return fmt.Errorf("read prompt file: %w", err)
			}
			probePrompt = string(data)
		}
		opts := diagnosisclient.TestOptions{
			ExecutorID: *id,
			Prompt:     probePrompt,
			Out:        out,
			LiveOutput: !*asJSON,
			AsJSON:     *asJSON,
		}
		res, testErr := client.TestExecutor(ctx, opts)
		if *asJSON && res != nil {
			_ = json.NewEncoder(out).Encode(res)
		}
		return testErr
	case "check":
		if err = client.Validate(); err != nil {
			return err
		}
		fmt.Fprintln(out, "Configuration valid")
		return nil
	case "register":
		ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		rt, e := client.Register(ctx)
		if e != nil {
			return e
		}
		return json.NewEncoder(out).Encode(rt)
	default:
		return fmt.Errorf("unknown command %q", command)
	}
}
