package main

import (
	"context"
	"encoding/json"
	"errors"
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
	"dist-log-analyzer/internal/console"
	"dist-log-analyzer/internal/diagnosisclient"
	"dist-log-analyzer/internal/model"
)

var Version = "dev"

func main() {
	console.ConfigureLog()
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := run(ctx, os.Args[1:], os.Stdout); err != nil {
		if errors.Is(err, agentcli.ErrDaemonStopped) {
			os.Exit(76)
		}
		if errors.Is(err, agentcli.ErrUpgradeRequested) {
			os.Exit(75)
		}
		fmt.Fprintln(console.NewWriter(os.Stderr), "agent-cli:", err)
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
  agents add --config FILE --id ID --kind api|codex|claude|opencode|agy|command
             [--command PATH] [--arg VALUE ...] [--model MODEL --base-url URL --key-env NAME]
  agents remove --config FILE --id ID      Remove a local executor
  register --config FILE                   Register runtime and executable agent capabilities once
  run --config FILE                        Run continuously in foreground (for systemd)
  tasks [--config FILE] [--json]           Show currently running diagnosis tasks, agent actions and steps
  daemon start|stop|restart|status --config FILE
  service run --config FILE                Windows Service Control Manager entry point
  analyze-log --input FILE --output-dir DIR [--query TEXT] [--level LEVEL]
                                          Complete local scan with cached JSONL results
  read-log-context --input FILE --index-dir DIR --line N [--count 20]
                                          Reuse a physical-line index for bounded context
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
	rawOut := out
	out = console.NewWriter(out)
	if len(args) == 0 || args[0] == "help" || args[0] == "--help" || args[0] == "-h" {
		_, err := io.WriteString(out, help)
		return err
	}
	if args[0] == "version" || args[0] == "--version" {
		_, err := fmt.Fprintln(out, "agent-cli", Version)
		return err
	}
	command := args[0]
	if command == "read-log-context" {
		return readLogContext(ctx, args[1:], rawOut)
	}
	if command == "analyze-log" {
		return analyzeLog(ctx, args[1:], rawOut)
	}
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
	kind := fs.String("kind", "", "api, codex, claude, opencode, agy or command")
	name := fs.String("name", "", "executor display name")
	executable := fs.String("command", "", "native executable path")
	modelName := fs.String("model", "", "model name")
	baseURL := fs.String("base-url", "", "model API URL")
	keyEnv := fs.String("key-env", "DIAGNOSIS_AI_API_KEY", "model credential environment variable")
	prompt := fs.String("prompt", "", "test probe prompt to send to agent")
	probeTimeout := fs.Duration("timeout", 90*time.Second, "executor probe deadline, e.g. 90s")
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
				return json.NewEncoder(rawOut).Encode(status)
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
	if command == "tasks" || command == "task" {
		tasks, st, err := agentcli.QueryTasks(path)
		if err != nil {
			return err
		}
		if *asJSON {
			if tasks == nil {
				tasks = []diagnosisclient.ActiveTask{}
			}
			return json.NewEncoder(rawOut).Encode(tasks)
		}
		printActiveTasks(out, st, tasks)
		return nil
	}
	if command == "run-worker" {
		if os.Getenv("DISTLOG_AGENT_SUPERVISED") != "1" {
			return fmt.Errorf("run-worker is an internal supervisor command")
		}
		return agentcli.RunUpgradeWorker(ctx, path, Version)
	}
	if command == "run" {
		return agentcli.RunSupervised(ctx, path, Version)
	}
	cfg, err := agentcli.LoadConfig(path)
	if err != nil {
		return err
	}
	if command == "agents" {
		switch action {
		case "list":
			return json.NewEncoder(rawOut).Encode(cfg.Client(path, Version).Discover(ctx))
		case "test":
			client := cfg.Client(path, Version)
			opts := diagnosisclient.TestOptions{
				ExecutorID: *id,
				Timeout:    *probeTimeout,
				Prompt:     *prompt,
				Out:        out,
				LiveOutput: !*asJSON,
				AsJSON:     *asJSON,
			}
			res, testErr := client.TestExecutor(ctx, opts)
			if *asJSON && res != nil {
				_ = json.NewEncoder(rawOut).Encode(res)
			}
			return testErr
		case "add":
			if *id == "" || *kind == "" {
				return fmt.Errorf("--id and --kind required")
			}
			e := diagnosisclient.Executor{ID: *id, Name: *name, Kind: *kind, Command: *executable, Args: extra, APIKeyEnv: *keyEnv}
			e.Model.Model = *modelName
			if *kind == "api" {
				e.Model = model.AIConfig{Enabled: true, Provider: "openai", BaseURL: *baseURL, Model: *modelName, TimeoutSec: 7200}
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
			Timeout:    *probeTimeout,
			Prompt:     probePrompt,
			Out:        out,
			LiveOutput: !*asJSON,
			AsJSON:     *asJSON,
		}
		res, testErr := client.TestExecutor(ctx, opts)
		if *asJSON && res != nil {
			_ = json.NewEncoder(rawOut).Encode(res)
		}
		return testErr
	case "check":
		if err = client.Validate(); err != nil {
			return err
		}
		if client.Token == "" {
			fmt.Fprintln(out, "Configuration valid (未配置 Token：直接连接 Manager，界面批准后将自动写入 Token)")
		} else {
			fmt.Fprintln(out, "Configuration valid")
		}
		return nil
	case "register":
		ctx, cancel := context.WithTimeout(ctx, 45*time.Second)
		defer cancel()
		rt, e := client.Register(ctx)
		if e != nil {
			return e
		}
		if client.Token == "" && !rt.Approved {
			fmt.Fprintln(out, "已成功连接 Manager 并提交执行器注册申请 (Runtime ID: "+rt.ID+")。")
			fmt.Fprintln(out, "正在等待管理员在 Manager 界面批准 (按 Ctrl+C 可退出，审批后启动 daemon 亦可自动同步获取 Token)...")
			ticker := time.NewTicker(2 * time.Second)
			defer ticker.Stop()
			for !rt.Approved && client.Token == "" {
				select {
				case <-ctx.Done():
					fmt.Fprintln(out, "等待审批超时。可在 Manager 界面批准后直接启动 daemon，将自动完成 Token 同步。")
					return json.NewEncoder(rawOut).Encode(rt)
				case <-ticker.C:
					updatedRt, err := client.Register(ctx)
					if err == nil {
						rt = updatedRt
					}
				}
			}
			if client.Token != "" {
				fmt.Fprintln(out, "✅ 管理员已在界面批准！Token 已自动生成并写入配置文件。")
			}
		}
		return json.NewEncoder(rawOut).Encode(rt)
	default:
		return fmt.Errorf("unknown command %q", command)
	}
}

func printActiveTasks(out io.Writer, st agentcli.Status, tasks []diagnosisclient.ActiveTask) {
	uptime := time.Since(st.Started).Round(time.Second)
	fmt.Fprintf(out, "Agent Daemon: 运行中 (PID: %d, 状态: %s, 运行时间: %v, 版本: %s)\n", st.PID, st.State, uptime, st.Version)
	if len(tasks) == 0 {
		fmt.Fprintln(out, "当前无正在执行的诊断任务 (空闲待命)。")
		return
	}
	fmt.Fprintf(out, "当前正在执行的任务 (%d 个):\n", len(tasks))
	fmt.Fprintln(out, strings.Repeat("-", 80))
	for i, t := range tasks {
		issueTitle := t.IssueTitle
		if issueTitle == "" {
			issueTitle = t.IssueID
		}
		comp := t.Component
		if comp == "" {
			comp = "未指定组件"
		}
		agentDesc := t.AgentName
		if agentDesc == "" {
			agentDesc = t.AgentID
		}
		if t.ExecutorID != "" || t.ExecutorKind != "" {
			agentDesc += fmt.Sprintf(" (执行器: %s [%s])", t.ExecutorID, t.ExecutorKind)
		}
		elapsed := time.Since(t.StartedAt).Round(time.Second)
		startedStr := t.StartedAt.Local().Format("15:04:05")

		fmt.Fprintf(out, "[任务 %d] Job: %s | Issue: %s\n", i+1, t.JobID, issueTitle)
		fmt.Fprintf(out, "  • 关联 RunID:    %s (第 %d 次尝试)\n", t.RunID, t.Attempt)
		if t.SessionID != "" {
			fmt.Fprintf(out, "  • 会话 SessionID: %s\n", t.SessionID)
		}
		fmt.Fprintf(out, "  • 故障组件:      %s\n", comp)
		fmt.Fprintf(out, "  • 诊断专家:      %s\n", agentDesc)
		fmt.Fprintf(out, "  • 阶段/步骤:     %s (步骤: %d)\n", t.Phase, t.Step)
		fmt.Fprintf(out, "  • 当前动作:      %s\n", t.CurrentAction)
		fmt.Fprintf(out, "  • 耗时:          %v (开始于 %s)\n", elapsed, startedStr)
		if strings.TrimSpace(t.LastOutput) != "" {
			cleanOut := strings.TrimSpace(t.LastOutput)
			if len(cleanOut) > 200 {
				cleanOut = "..." + cleanOut[len(cleanOut)-200:]
			}
			fmt.Fprintf(out, "  • 最新输出摘要:  %s\n", cleanOut)
		}
		if i < len(tasks)-1 {
			fmt.Fprintln(out, strings.Repeat("-", 80))
		}
	}
	fmt.Fprintln(out, strings.Repeat("-", 80))
}
