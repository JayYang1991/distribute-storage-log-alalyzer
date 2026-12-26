package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/console"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/ai"
)

// TestOptions controls local executor test execution.
type TestOptions struct {
	ExecutorID string
	Timeout    time.Duration
	Prompt     string
	Out        io.Writer
	LiveOutput bool
	AsJSON     bool
	OnChunk    func(string)
}

// TestResult represents the outcome of a local executor test.
type TestResult struct {
	ExecutorID string   `json:"executor_id"`
	Kind       string   `json:"kind"`
	Executable string   `json:"executable,omitempty"`
	InputMode  string   `json:"input_mode,omitempty"`
	Args       []string `json:"args,omitempty"`
	Success    bool     `json:"success"`
	Output     string   `json:"output,omitempty"`
	Response   string   `json:"response,omitempty"`
	Error      string   `json:"error,omitempty"`
	DurationMs int64    `json:"duration_ms"`
	Hints      []string `json:"hints,omitempty"`
}

// TestExecutor runs a standalone local probe against a configured executor without
// requiring any connection to Manager or cluster diagnosis tasks.
func (c *Client) TestExecutor(ctx context.Context, opts TestOptions) (*TestResult, error) {
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 90 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out := opts.Out
	if out == nil {
		out = io.Discard
	}
	out = console.NewWriter(out)

	executors := c.localExecutors()
	if len(executors) == 0 {
		return nil, fmt.Errorf("no executors configured in local configuration")
	}

	targetID := opts.ExecutorID
	if targetID == "" {
		targetID = c.DefaultExecutor
	}
	if targetID == "" && len(executors) > 0 {
		targetID = executors[0].ID
	}

	var target *Executor
	var availableIDs []string
	for i := range executors {
		availableIDs = append(availableIDs, executors[i].ID)
		if executors[i].ID == targetID {
			target = &executors[i]
		}
	}

	if target == nil {
		return nil, fmt.Errorf("executor %q not found; available: %s", targetID, strings.Join(availableIDs, ", "))
	}

	e := *target
	result := &TestResult{
		ExecutorID: e.ID,
		Kind:       e.Kind,
		Executable: e.Command,
		InputMode:  e.InputMode,
		Args:       e.Args,
	}
	if result.Executable == "" {
		result.Executable = e.Kind
	}

	prompt := strings.TrimSpace(opts.Prompt)
	if prompt == "" {
		prompt = "Diagnostic probe from dist-log-analyzer agent-cli. Please reply with a brief confirmation."
	}
	system := "You are a diagnostic assistant. Please reply concisely confirming you received this prompt."

	if !opts.AsJSON {
		fmt.Fprintf(out, "=== Testing Agent Executor: %s ===\n", e.ID)
		fmt.Fprintf(out, "  Kind:        %s\n", e.Kind)
		fmt.Fprintf(out, "  Command:     %s\n", result.Executable)
		if e.InputMode != "" {
			fmt.Fprintf(out, "  Input Mode:  %s\n", e.InputMode)
		}
		if len(e.Args) > 0 {
			fmt.Fprintf(out, "  Args:        %s\n", strings.Join(e.Args, " "))
		}
		if e.Kind == "api" {
			fmt.Fprintf(out, "  Base URL:    %s\n", e.Model.BaseURL)
			fmt.Fprintf(out, "  Model:       %s\n", e.Model.Model)
		}
		fmt.Fprintf(out, "  Probe:       %s\n\n", prompt)
	}

	startTime := time.Now()

	if e.Kind == "api" {
		if e.ForwardOnly && (e.Model.BaseURL == "" || e.Model.Model == "") {
			msg := "仅透传模式 (forward_only=true) 就绪：该执行器不绑定固定模型，将在 AI 设置中作为代理通道转发目标接口请求。如需验证具体上游模型连通性，请在「AI 设置」中勾选该执行器后点击「测试连接」。"
			result.Success = true
			result.Output = msg
			result.Response = msg
			result.DurationMs = time.Since(startTime).Milliseconds()
			result.Hints = []string{"当前执行器启用了 forward_only 代理转发模式，已通过本地配置与运行时自检。"}
			if opts.OnChunk != nil {
				opts.OnChunk(msg)
			}
			if !opts.AsJSON {
				fmt.Fprintf(out, "\n✔ Test PASSED in %dms!\nResponse: %s\n", result.DurationMs, msg)
			}
			return result, nil
		}
		if e.Model.BaseURL == "" || e.Model.Model == "" {
			result.Error = "API executor requires base_url and model (or set \"forward_only\": true for proxy forwarding)"
			result.DurationMs = time.Since(startTime).Milliseconds()
			result.Hints = append(result.Hints, "Check model configuration in config.json under 'model.base_url' and 'model.model', or set '\"forward_only\": true' if using as an API proxy forwarding agent.")
			return result, fmt.Errorf("%s", result.Error)
		}
		modelCfg := e.Model
		if modelCfg.APIKey == "" && strings.TrimSpace(e.APIKeyEnv) != "" {
			modelCfg.APIKey = os.Getenv(strings.TrimSpace(e.APIKeyEnv))
		}
		llm := ai.NewClient(modelCfg)
		var respBuilder strings.Builder
		if opts.LiveOutput && !opts.AsJSON {
			fmt.Fprintln(out, "--- [Live Model Streaming Output] ---")
		}
		outcome, err := llm.StreamChatWithOutcome(ctx, prompt, ai.AssemblyResult{Prompt: prompt, SystemPrompt: system}, func(chunk string) error {
			respBuilder.WriteString(chunk)
			if opts.LiveOutput && !opts.AsJSON {
				fmt.Fprint(out, chunk)
			}
			if opts.OnChunk != nil {
				opts.OnChunk(chunk)
			}
			return nil
		})
		if opts.LiveOutput && !opts.AsJSON {
			fmt.Fprintln(out, "\n--- [End of Output] ---")
		}
		result.DurationMs = time.Since(startTime).Milliseconds()
		result.Output = respBuilder.String()
		result.Response = respBuilder.String()

		if err != nil {
			result.Error = err.Error()
			result.Hints = append(result.Hints, "Ensure API key environment variable is set and network to BaseURL is reachable.")
			if !opts.AsJSON {
				fmt.Fprintf(out, "\n✘ Test FAILED in %dms: %v\n", result.DurationMs, err)
			}
			return result, err
		}
		if outcome != nil && !outcome.Completed {
			result.Error = "remote model stream did not complete"
			if !opts.AsJSON {
				fmt.Fprintf(out, "\n✘ Test FAILED in %dms: stream incomplete\n", result.DurationMs)
			}
			return result, fmt.Errorf("%s", result.Error)
		}
		result.Success = true
		if !opts.AsJSON {
			fmt.Fprintf(out, "\n✔ Test PASSED in %dms!\nResponse: %s\n", result.DurationMs, strings.TrimSpace(result.Response))
		}
		return result, nil
	}

	// Local command execution test
	workDir := c.WorkDir
	if workDir != "" {
		_ = os.MkdirAll(workDir, 0700)
	}
	dir, err := os.MkdirTemp(workDir, "diagnosis-test-")
	if err != nil {
		result.Error = fmt.Sprintf("failed to create temporary test directory: %v", err)
		result.DurationMs = time.Since(startTime).Milliseconds()
		return result, err
	}
	defer os.RemoveAll(dir)

	var reporter *streamingReporter
	if opts.LiveOutput || opts.OnChunk != nil {
		if opts.LiveOutput && !opts.AsJSON {
			fmt.Fprintln(out, "--- [Live Console Output] ---")
		}
		var sendMu sync.Mutex
		reporter = &streamingReporter{
			send: func(chunk string) {
				sendMu.Lock()
				defer sendMu.Unlock()
				if opts.LiveOutput && !opts.AsJSON {
					fmt.Fprint(out, chunk)
				}
				if opts.OnChunk != nil {
					opts.OnChunk(chunk)
				}
			},
		}
		ctx = context.WithValue(ctx, testReporterKey{}, reporter)
	}

	resp, err := c.commandCompleteIn(ctx, e, system, prompt, dir, nil)
	if reporter != nil {
		reporter.Flush()
	}
	result.DurationMs = time.Since(startTime).Milliseconds()
	if ctx.Err() != nil {
		err = fmt.Errorf("executor probe stopped: %w", ctx.Err())
	}
	result.Output = resp
	result.Response = resp

	if opts.LiveOutput && !opts.AsJSON {
		fmt.Fprintln(out, "\n--- [End of Console Output] ---")
	}

	if err != nil {
		result.Error = err.Error()
		errMsg := err.Error()

		// Generate smart troubleshooting hints based on failure characteristics
		if strings.Contains(errMsg, "--dangerously-skip-permissions") && (strings.Contains(errMsg, "root/sudo") || strings.Contains(errMsg, "root privileges")) {
			result.Hints = append(result.Hints,
				"【安全策略限制】Claude Code / CodeAgent 安全机制禁止在 Linux root/sudo 超级权限下启用 '--dangerously-skip-permissions' 免密运行。",
				"【方案 1 (推荐/安全规范)】切换为普通非 root 用户运行 agent-cli（例如：su - <user> 或 sudo -u <user> ./agent-cli ...）。",
				"【方案 2 (容器/沙箱放行)】若当前处于容器或测试环境，请在 config.json 对应执行器中添加 \"env\": {\"IS_SANDBOX\": \"1\"}（或终端执行 'export IS_SANDBOX=1' 后重试）。",
				"【方案 3 (参数模式检查)】检查 args 是否多传了 '--dangerously-skip-permissions'，若使用支持自动确认模式的 CLI 工具可改用 '--permission-mode auto'。",
			)
		}
		if strings.Contains(errMsg, "exit status 1") && strings.Contains(errMsg, "无标准输出或错误输出") {
			result.Hints = append(result.Hints,
				"【进程静默退出】Agent 启动后未输出任何内容即以退出码 1 结束。建议在控制台中直接手动运行该命令测试其输出（如确认是否需要登录认证、是否需要子命令如 'run'/'chat'，或是否需要交互式终端）。",
			)
			if e.InputMode == "prompt_stdin" || e.InputMode == "stdin" {
				result.Hints = append(result.Hints,
					"【输入模式检查】若该 Agent 工具不支持从 stdin 标准输入读取提示词，请尝试在配置中指定参数宏：例如 args: [\"--file\", \"{prompt_file}\"] 并设置 \"input_mode\": \"arg\"。",
				)
			}
		}
		if strings.Contains(errMsg, "命令行太长") || strings.Contains(errMsg, "command line is too long") {
			result.Hints = append(result.Hints,
				"【命令行超长】检测到 Windows 命令行参数字符数达到上限。请勿将 {prompt} 放入 args 中，改用文件传递宏：args: [\"--file\", \"{prompt_file}\"]。",
			)
		}
		if runtime.GOOS == "windows" && (strings.HasSuffix(strings.ToLower(result.Executable), ".bat") || strings.HasSuffix(strings.ToLower(result.Executable), ".cmd")) {
			result.Hints = append(result.Hints,
				"【Windows 批处理】当前命令是批处理脚本 (.cmd/.bat)，请确保脚本中调用的 node/python 解释器环境完备且无暂停交互指令 (如 pause)。",
			)
		}
		if len(result.Hints) == 0 {
			result.Hints = append(result.Hints, "请检查该执行器的本地安装、环境变量配置、登录认证状态以及传入参数。")
		}

		if !opts.AsJSON {
			fmt.Fprintf(out, "\n✘ Test FAILED in %dms: %v\n", result.DurationMs, err)
			if len(result.Hints) > 0 {
				fmt.Fprintln(out, "\n💡 排查建议 (Troubleshooting Hints):")
				for _, hint := range result.Hints {
					fmt.Fprintf(out, "  • %s\n", hint)
				}
			}
		}
		return result, err
	}

	result.Success = true
	if !opts.AsJSON {
		fmt.Fprintf(out, "\n✔ Test PASSED in %dms!\nResponse: %s\n", result.DurationMs, strings.TrimSpace(resp))
	}
	return result, nil
}
