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

var Version = "v1.1.4-657345b"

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
             [--preset claude|codex|opencode|agy|gemini|cursor] [--input-mode MODE]
             [--output-format FMT] [--result-field PATH] [--trace-format FMT]
             [--session-mode MODE] [--session-id-field PATH]
             [--resume-arg V ...] [--stateless-arg V ...] [--cleanup-arg V ...]
             [--version-arg V ...] [--skill-dir DIR ...] [--fatal-pattern TEXT ...]
  agents remove --config FILE --id ID      Remove a local executor
  register --config FILE                   Register runtime and executable agent capabilities once
  run --config FILE                        Run continuously in foreground (for systemd)
  tasks [--config FILE] [--json]           Show currently running diagnosis tasks, agent actions and steps
  routes [--config FILE] [--json]          Show downstream clients routing through this relay node
  storage [--config FILE] [--json]         Inspect task workspace disk usage and system free space
  clean [--config FILE] [--older-than DURATION] [--job ID] [--dry-run] [--force] [--json]
                                          Clean completed/stale task workspace directories
  daemon start|stop|restart|status --config FILE
  service run --config FILE                Windows Service Control Manager entry point
  analyze-log --input FILE --output-dir DIR [--query TEXT] [--level LEVEL]
                                          Complete local scan with cached JSONL results
  read-log-context --input FILE --index-dir DIR --line N [--count 20]
                                          Reuse a physical-line index for bounded context
  sandbox-push --file FILE [--dest REL]   Upload a small analysis script to remote Worker Docker sandbox
  sandbox-exec --cmd CMD [--timeout SEC]  Run a command inside remote Worker Docker sandbox
  sandbox-pull --path REL --dest FILE     Pull a small artifact from remote sandbox /outputs
  skill scan [--dir ROOT] [--json]        Scan local runtime skill directories (metadata only)
  skill list [--config FILE] [--manager-url URL] [--api-token TOKEN] [--json]
                                          List shared skills from Manager
  skill push --dir PATH [--config FILE] [--manager-url URL] [--api-token TOKEN] [--id ID] [--on-conflict skip|overwrite|rename]
                                          Validate, zip and upload a local skill directory
  skill pull --id ID --out DIR [--config FILE] [--manager-url URL] [--api-token TOKEN]
                                          Download and safely extract a shared skill zip
  autopilot list|get|trigger|runs [--id ID] [--payload TEXT] [--limit N] [--config FILE] [--manager-url URL] [--api-token TOKEN] [--json]
                                          Inspect or manually trigger scheduled/webhook autopilots
  issue search|get|runs|run-messages|create|comment|cancel|rerun [flags] [--config FILE] [--manager-url URL] [--api-token TOKEN] [--json]
                                          Search, inspect, create, comment, cancel, or rerun tasks
  mcp [--config FILE] [--manager-url URL] [--api-token TOKEN]
                                          Run stdio JSON-RPC 2.0 MCP bridge forwarding to Manager /api/mcp
  chat-bridge [--bridge-config FILE] [--adapter-mode stdio|ws-json|console] [--adapter-cmd CMD] [--adapter-arg ARG ...] [--manager-url URL] [--gateway-secret SECRET] [--channel NAME] [--state-file FILE]
                                          Bridge an internal IM adapter to Manager /api/chat/v1/* gateway
  proc list|start|stop|restart|reload [NAME] [--config FILE] [--json]
                                          Inspect or control local managed_processes sidecars (hot-reload supported)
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
	if command == "sandbox-push" || command == "sandbox-exec" || command == "sandbox-pull" {
		return runSandboxSubcommand(ctx, command, args[1:], rawOut)
	}
	if command == "skill" {
		return runSkillCommand(ctx, args[1:], rawOut)
	}
	if command == "autopilot" {
		return runAutopilotCommand(ctx, args[1:], rawOut)
	}
	if command == "issue" {
		return runIssueCommand(ctx, args[1:], rawOut)
	}
	if command == "mcp" {
		return runMCPCommand(ctx, args[1:], rawOut)
	}
	if command == "chat-bridge" {
		return runChatBridgeCommand(ctx, args[1:], rawOut)
	}
	if command == "proc" || command == "procs" {
		return runProcCommand(args[1:], rawOut)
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
	olderThan := fs.Duration("older-than", 0, "filter task directories older than duration, e.g. 24h")
	jobFilter := fs.String("job", "", "filter task directories by job ID")
	dryRun := fs.Bool("dry-run", false, "simulate cleanup without deleting files")
	force := fs.Bool("force", false, "skip confirmation prompt when deleting")
	fs.BoolVar(force, "f", false, "alias for --force")
	var extra repeatedArgs
	fs.Var(&extra, "arg", "argument for command protocol (repeatable)")
	preset := fs.String("preset", "", "command preset: claude|codex|opencode|agy|gemini|cursor")
	inputMode := fs.String("input-mode", "", "command input mode: stdin|prompt_stdin|stdin_prompt_only|arg|agy_stream")
	outputFormat := fs.String("output-format", "", "command output format: auto|text|json|claude_stream|codex_jsonl|opencode_json|agy_stream")
	resultField := fs.String("result-field", "", "dot-separated JSON field path to extract final output")
	traceFormat := fs.String("trace-format", "", "command live trace format: auto|raw|claude|codex|opencode|agy|json_lines")
	sessionMode := fs.String("session-mode", "", "command session mode: auto|always|capture|disabled")
	sessionIDField := fs.String("session-id-field", "", "dot-separated JSON field path to capture session ID")
	var resumeArgs, statelessArgs, cleanupArgs, versionArgs, skillDirs, fatalPatterns repeatedArgs
	fs.Var(&resumeArgs, "resume-arg", "argument used when resuming a command session (repeatable)")
	fs.Var(&statelessArgs, "stateless-arg", "argument used for stateless command runs (repeatable)")
	fs.Var(&cleanupArgs, "cleanup-arg", "argument used on command session cleanup (repeatable)")
	fs.Var(&versionArgs, "version-arg", "argument used to probe command version (repeatable)")
	fs.Var(&skillDirs, "skill-dir", "workspace-relative skill dir for command executor, or 'none' (repeatable)")
	fs.Var(&fatalPatterns, "fatal-pattern", "case-insensitive stderr substring triggering early abort (repeatable)")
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
	if command == "routes" || command == "route" {
		routes, st, err := agentcli.QueryRoutes(path)
		if err != nil {
			return err
		}
		if *asJSON {
			if routes == nil {
				routes = []agentcli.ClientRoute{}
			}
			return json.NewEncoder(rawOut).Encode(routes)
		}
		printForwardRoutes(out, st, routes)
		return nil
	}
	if command == "storage" || command == "disk" {
		rep, err := agentcli.QueryStorage(path)
		if err != nil {
			return err
		}
		if *asJSON {
			return json.NewEncoder(rawOut).Encode(rep)
		}
		printStorageReport(out, rep)
		return nil
	}
	if command == "clean" || (command == "storage" && action == "clean") {
		opts := diagnosisclient.CleanOptions{
			JobKey:    *jobFilter,
			OlderThan: *olderThan,
			DryRun:    *dryRun,
		}
		res, err := agentcli.CleanStorage(path, opts)
		if err != nil {
			return err
		}
		if *asJSON {
			return json.NewEncoder(rawOut).Encode(res)
		}
		printCleanResult(out, res)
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
			e := diagnosisclient.Executor{
				ID:                 *id,
				Name:               *name,
				Kind:               *kind,
				Preset:             *preset,
				Command:            *executable,
				InputMode:          *inputMode,
				OutputFormat:       *outputFormat,
				ResultField:        *resultField,
				TraceFormat:        *traceFormat,
				SessionMode:        *sessionMode,
				SessionIDField:     *sessionIDField,
				Args:               extra,
				ResumeArgs:         resumeArgs,
				StatelessArgs:      statelessArgs,
				CleanupArgs:        cleanupArgs,
				VersionArgs:        versionArgs,
				SkillDirs:          skillDirs,
				FatalErrorPatterns: fatalPatterns,
				APIKeyEnv:          *keyEnv,
			}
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
		var msgs []string
		if cfg.EnableForwarding {
			msgs = append(msgs, fmt.Sprintf("转发能力已开启 (监听 %s:%d)", cfg.GetForwardListen(), cfg.GetForwardPort()))
		}
		if cfg.RelayIP != "" {
			msgs = append(msgs, fmt.Sprintf("已配置中转客户端 (%s -> %s)", cfg.RelayIP, client.ManagerURL))
		}
		if client.Token == "" {
			msgs = append(msgs, "未配置 Token：直接连接 Manager，界面批准后将自动写入 Token")
		}
		if len(msgs) > 0 {
			fmt.Fprintf(out, "Configuration valid (%s)\n", strings.Join(msgs, "; "))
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
	if st.LastError != "" {
		fmt.Fprintf(out, "最近注册/连接异常: %s\n", st.LastError)
	}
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

func printForwardRoutes(out io.Writer, st agentcli.Status, routes []agentcli.ClientRoute) {
	if !st.ForwardingActive {
		fmt.Fprintln(out, "Relay forwarding is not active on this node (check 'enable_forwarding' in config).")
		return
	}
	fmt.Fprintf(out, "Relay Server: 监听中 (%s:%d), 活跃下游客户端: %d 个\n", st.ForwardListen, st.ForwardPort, len(routes))
	if len(routes) == 0 {
		fmt.Fprintln(out, "当前暂无下游客户端经由本节点转发。")
		return
	}
	fmt.Fprintln(out, strings.Repeat("-", 80))
	for i, r := range routes {
		taskInfo := fmt.Sprintf("%d 个活跃任务", len(r.ActiveTasks))
		if len(r.ActiveTasks) > 0 {
			taskInfo += fmt.Sprintf(" (%s)", strings.Join(r.ActiveTasks, ", "))
		}
		statusDesc := "活跃中"
		if r.Status == "idle" {
			statusDesc = "空闲"
		}
		nameDesc := r.Name
		if nameDesc == "" || nameDesc == r.ClientID {
			nameDesc = r.ClientID
		} else {
			nameDesc = fmt.Sprintf("%s (%s)", r.Name, r.ClientID)
		}
		lastSeenAgo := time.Since(r.LastSeen).Round(time.Second)
		fmt.Fprintf(out, "[客户端 %d] %s [%s]\n", i+1, nameDesc, statusDesc)
		fmt.Fprintf(out, "  • 来源地址:   %s\n", r.RemoteAddr)
		fmt.Fprintf(out, "  • 最近活跃:   %v 前 (%s)\n", lastSeenAgo, r.LastSeen.Local().Format("15:04:05"))
		fmt.Fprintf(out, "  • 转发统计:   %d 次请求 | 发往 Manager: %s | 发往客户端: %s\n",
			r.RequestCount, formatByteSize(r.BytesSentToManager), formatByteSize(r.BytesSentToClient))
		fmt.Fprintf(out, "  • 任务状态:   %s\n", taskInfo)
		if r.LastEndpoint != "" {
			fmt.Fprintf(out, "  • 最近端点:   %s\n", r.LastEndpoint)
		}
		if r.LastError != "" {
			fmt.Fprintf(out, "  • 最近异常:   %s\n", r.LastError)
		}
		if i < len(routes)-1 {
			fmt.Fprintln(out, strings.Repeat("-", 80))
		}
	}
	fmt.Fprintln(out, strings.Repeat("-", 80))
}

func formatByteSize(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}

func printStorageReport(out io.Writer, rep *diagnosisclient.ClientStorageReport) {
	fmt.Fprintln(out, "==================== 宿主机系统磁盘状态 ====================")
	fmt.Fprintf(out, "挂载路径/盘符:  %s\n", rep.Disk.Path)
	fmt.Fprintf(out, "文件系统总容量:  %s\n", formatByteSize(rep.Disk.TotalBytes))
	fmt.Fprintf(out, "文件系统已用:    %s (%.1f%%)\n", formatByteSize(rep.Disk.UsedBytes), rep.Disk.UsedPercent)
	fmt.Fprintf(out, "文件系统剩余:    %s\n", formatByteSize(rep.Disk.FreeBytes))
	fmt.Fprintln(out)
	fmt.Fprintln(out, "==================== 客户端任务空间占用 ====================")
	fmt.Fprintf(out, "任务状态根路径:  %s\n", rep.TasksRoot)
	fmt.Fprintf(out, "当前任务总占用:  %s (包含 %d 个任务实例, %d 个文件)\n", formatByteSize(rep.TotalTaskBytes), rep.TotalTaskCount, rep.TotalTaskFiles)
	if rep.OtherStateBytes > 0 {
		fmt.Fprintf(out, "其他状态缓存:    %s\n", formatByteSize(rep.OtherStateBytes))
	}
	if len(rep.Tasks) == 0 {
		fmt.Fprintln(out, "当前无历史或活跃任务目录。")
		return
	}
	fmt.Fprintln(out)
	fmt.Fprintln(out, "任务目录明细 (按时间倒序):")
	fmt.Fprintln(out, strings.Repeat("-", 80))
	for i, t := range rep.Tasks {
		statusStr := "○ 已完成 (历史任务，可清理)"
		if t.IsActive {
			statusStr = "● 运行中 (活跃任务，保护中)"
		} else if t.Residual {
			statusStr = "⚠ 残留 (孤儿/异常残留目录，可清理)"
		}
		modTimeStr := t.ModTime.Local().Format("2006-01-02 15:04:05")
		fmt.Fprintf(out, "[%d] Job: %s | Issue: %s\n", i+1, t.JobKey, t.IssueKey)
		fmt.Fprintf(out, "  • 实例 ID:    %s\n", t.InstanceID)
		if t.Path != "" {
			fmt.Fprintf(out, "  • 物理路径:   %s\n", t.Path)
		}
		fmt.Fprintf(out, "  • 占用空间:   %s (%d 个文件)\n", formatByteSize(t.SizeBytes), t.FileCount)
		fmt.Fprintf(out, "  • 修改时间:   %s\n", modTimeStr)
		fmt.Fprintf(out, "  • 运行状态:   %s\n", statusStr)
		if i < len(rep.Tasks)-1 {
			fmt.Fprintln(out, strings.Repeat("-", 80))
		}
	}
	fmt.Fprintln(out, strings.Repeat("-", 80))
}

func printCleanResult(out io.Writer, res *diagnosisclient.CleanResult) {
	prefix := ""
	if res.DryRun {
		prefix = "[DRY-RUN 试运行] "
	}
	fmt.Fprintf(out, "%s清理完成：已释放空间 %s，清理任务目录 %d 个", prefix, formatByteSize(res.BytesFreed), res.RemovedCount)
	if res.SkippedActiveCount > 0 {
		fmt.Fprintf(out, " (跳过运行中的活跃任务 %d 个)", res.SkippedActiveCount)
	}
	fmt.Fprintln(out)
	if len(res.RemovedPaths) > 0 {
		fmt.Fprintln(out, "已清除的目录清单:")
		for _, p := range res.RemovedPaths {
			fmt.Fprintf(out, "  - %s\n", p)
		}
	}
}
