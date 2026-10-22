package diagnosisclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

// Executor configuration is local and never accepted from a Manager task.
// command protocol: JSON {system,prompt} on stdin, one expert envelope on stdout.
type Executor struct {
	ID        string            `json:"id"`
	Name      string            `json:"name"`
	Kind      string            `json:"kind"` // api, command, codex, claude, opencode
	Command   string            `json:"command,omitempty"`
	InputMode string            `json:"input_mode,omitempty"` // stdin (default JSON), prompt_stdin (raw text), arg ({prompt} in args)
	Args      []string          `json:"args,omitempty"`
	Env       map[string]string `json:"env,omitempty"`
	Model     model.AIConfig    `json:"model,omitempty"`
	APIKeyEnv string            `json:"api_key_env,omitempty"`
}

func (c *Client) localExecutors() []Executor {
	if len(c.Executors) > 0 {
		return c.Executors
	}
	return []Executor{{ID: "api", Name: "Model API", Kind: "api", Model: c.Model}}
}

func (c *Client) Discover(ctx context.Context) []model.DiagnosisCapability {
	items := []model.DiagnosisCapability{}
	for _, e := range c.localExecutors() {
		cap := model.DiagnosisCapability{ID: e.ID, Name: e.Name, Kind: e.Kind}
		if e.Kind == "api" {
			cap.Available = e.Model.BaseURL != "" && e.Model.Model != ""
		} else {
			command := e.Command
			if command == "" {
				command = e.Kind
			}
			path, err := resolveExecutable(command)
			cap.Available = err == nil
			if err == nil && (e.Kind == "codex" || e.Kind == "claude" || e.Kind == "opencode") {
				probe, cancel := context.WithTimeout(ctx, 2*time.Second)
				cmd := executorCommand(probe, path, "--version")
				cmd.Env = executorEnvironment(c.Token)
				hideExecutor(cmd)
				var output limitedBuffer
				output.limit = 512
				cmd.Stdout = &output
				cmd.Stderr = &output
				if cmd.Run() == nil {
					cap.Version = strings.TrimSpace(output.String())
				}
				cancel()
			}
		}
		items = append(items, cap)
	}
	return items
}

type limitedBuffer struct {
	bytes.Buffer
	limit int
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > b.limit {
		return 0, fmt.Errorf("executor output budget exceeded")
	}
	return b.Buffer.Write(p)
}

func executorEnvironment(secrets ...string) []string {
	env := []string{}
	for _, entry := range os.Environ() {
		key, value, _ := strings.Cut(entry, "=")
		upper := strings.ToUpper(key)
		if strings.HasPrefix(upper, "DIAGNOSIS_") || strings.HasPrefix(upper, "AGENT_CLI_") {
			continue
		}
		secret := false
		for _, token := range secrets {
			if token != "" && value == token {
				secret = true
			}
		}
		if secret {
			continue
		}
		env = append(env, entry)
	}
	return env
}

func (c *Client) commandComplete(ctx context.Context, e Executor, system, prompt string) (string, error) {
	dir, err := os.MkdirTemp(c.WorkDir, "diagnosis-exec-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(dir)
	return c.commandCompleteIn(ctx, e, system, prompt, dir, nil)
}

func (c *Client) commandCompleteIn(ctx context.Context, e Executor, system, prompt, dir string, session *nativeSession) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 3*time.Minute)
	defer cancel()
	command := e.Command
	if command == "" {
		command = e.Kind
	}
	path, err := resolveExecutable(command)
	if err != nil {
		return "", fmt.Errorf("configured executor is unavailable")
	}
	if session != nil && e.Kind == "claude" {
		if err = session.checkClaudeVersion(ctx, path); err != nil {
			return "", err
		}
	}
	args := append([]string{}, e.Args...)
	input := ""
	switch e.Kind {
	case "command":
		inputMode := strings.ToLower(strings.TrimSpace(e.InputMode))
		hasPromptArg := false
		for i, arg := range args {
			if strings.Contains(arg, "{prompt}") {
				hasPromptArg = true
			}
			r := strings.NewReplacer(
				"{prompt}", prompt,
				"{system}", system,
				"{model}", e.Model.Model,
			)
			args[i] = r.Replace(arg)
		}
		if inputMode == "prompt_stdin" {
			input = system + "\n\nTask:\n" + prompt
		} else if inputMode == "arg" || hasPromptArg {
			input = ""
		} else {
			data, _ := json.Marshal(map[string]string{"system": system, "prompt": prompt})
			input = string(data)
		}
	case "codex":
		if len(e.Args) > 0 {
			return "", fmt.Errorf("codex adapter does not accept arbitrary arguments")
		}
		args = []string{"exec", "--sandbox", "read-only", "--skip-git-repo-check", "--ignore-user-config", "--json"}
		if session == nil {
			args = append(args, "--ephemeral")
		}
		if e.Model.Model != "" {
			args = append(args, "--model", e.Model.Model)
		}
		if session != nil && session.ID != "" {
			args = append(args, "resume", session.ID)
		}
		args = append(args, "-")
		input = system + "\n\nTask:\n" + prompt
	case "claude":
		if len(e.Args) > 0 {
			return "", fmt.Errorf("claude adapter does not accept arbitrary arguments")
		}
		args = []string{"-p", "--output-format", "json", "--tools", "", "--strict-mcp-config", "--mcp-config", `{"mcpServers":{}}`}
		if session == nil {
			args = append(args, "--no-session-persistence")
		} else if session.ID != "" {
			args = append(args, "--resume", session.ID)
		}
		if e.Model.Model != "" {
			args = append(args, "--model", e.Model.Model)
		}
		input = system + "\n\nTask:\n" + prompt
	case "opencode":
		if len(e.Args) > 0 {
			return "", fmt.Errorf("opencode adapter does not accept arbitrary arguments")
		}
		args = []string{"run", "--format", "json", "--agent", "dist-log-diagnosis"}
		if session != nil && session.ID != "" {
			args = append(args, "--session", session.ID)
		}
		if e.Model.Model != "" {
			args = append(args, "--model", e.Model.Model)
		}
		input = system + "\n\nTask:\n" + prompt
	default:
		return "", fmt.Errorf("unsupported command adapter")
	}
	if session != nil && session.ID != "" {
		input = prompt
	}
	cmd := executorCommand(ctx, path, args...)
	cmd.Dir = dir
	cmd.Env = executorEnvironment(c.Token)
	for k, v := range e.Env {
		r := strings.NewReplacer(
			"{prompt}", prompt,
			"{system}", system,
			"{model}", e.Model.Model,
		)
		cmd.Env = replaceEnvironment(cmd.Env, k, r.Replace(v))
	}
	if e.Kind == "opencode" {
		cmd.Env = openCodeEnvironment(cmd.Env)
	}
	if session != nil && e.Kind == "claude" {
		cmd.Env = replaceEnvironment(cmd.Env, "CLAUDE_CONFIG_DIR", session.Home)
		cmd.Env = replaceEnvironment(cmd.Env, "CLAUDE_CODE_PROJECT_DIR_NAME", session.Project)
	}
	if session != nil && e.Kind == "codex" {
		cmd.Env = replaceEnvironment(cmd.Env, "CODEX_HOME", session.Home)
	}
	cmd.Stdin = strings.NewReader(input)
	hideExecutor(cmd)
	var stdout, stderr limitedBuffer
	stdout.limit = 2 << 20
	stderr.limit = 32 << 10
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err = cmd.Run()
	if session != nil {
		if captureErr := session.capture(stdout.Bytes()); captureErr != nil && err == nil {
			return "", captureErr
		}
	}
	if err != nil {
		errOutput := strings.TrimSpace(stderr.String())
		if errOutput == "" {
			errOutput = strings.TrimSpace(stdout.String())
		}
		if len(errOutput) > 500 {
			errOutput = errOutput[:500] + "..."
		}
		if errOutput != "" {
			return "", fmt.Errorf("agent executable %q failed (%v): %s", command, err, errOutput)
		}
		return "", fmt.Errorf("agent executable %q failed (%v); inspect local executor installation/login", command, err)
	}
	switch e.Kind {
	case "opencode":
		return parseOpenCodeOutput(stdout.String())
	case "codex":
		answer := ""
		for _, line := range strings.Split(stdout.String(), "\n") {
			var event struct {
				Type string `json:"type"`
				Item struct {
					Type string `json:"type"`
					Text string `json:"text"`
				} `json:"item"`
			}
			if json.Unmarshal([]byte(line), &event) == nil && event.Type == "item.completed" && event.Item.Type == "agent_message" {
				answer = event.Item.Text
			}
		}
		if answer == "" {
			return "", fmt.Errorf("codex produced no final agent message")
		}
		return answer, nil
	case "claude":
		var result struct {
			Result  string `json:"result"`
			IsError bool   `json:"is_error"`
		}
		if json.Unmarshal(stdout.Bytes(), &result) != nil || result.IsError || result.Result == "" {
			return "", fmt.Errorf("claude produced no final result")
		}
		return result.Result, nil
	default:
		out := strings.TrimSpace(stdout.String())
		// If command output contains leading/trailing logs, attempt to extract the inner JSON object
		if start := strings.Index(out, "{"); start >= 0 {
			if end := strings.LastIndex(out, "}"); end > start {
				candidate := out[start : end+1]
				var check map[string]interface{}
				if json.Unmarshal([]byte(candidate), &check) == nil {
					return candidate, nil
				}
			}
		}
		return out, nil
	}
}

func isSupportedWindowsExecutable(ext string) bool {
	ext = strings.ToLower(ext)
	return ext == ".exe" || ext == ".com" || ext == ".bat" || ext == ".cmd"
}

func isWindowsBatch(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	return ext == ".bat" || ext == ".cmd"
}

func resolveExecutable(command string) (string, error) {
	path, err := exec.LookPath(command)
	if err != nil {
		return "", err
	}
	if runtime.GOOS == "windows" {
		if !isSupportedWindowsExecutable(filepath.Ext(path)) {
			return "", fmt.Errorf("native executable (.exe/.com) or batch script (.bat/.cmd) required on Windows")
		}
	}
	return path, nil
}

func executorCommand(ctx context.Context, path string, args ...string) *exec.Cmd {
	if runtime.GOOS == "windows" && isWindowsBatch(path) {
		comspec := os.Getenv("COMSPEC")
		if comspec == "" {
			comspec = filepath.Join(os.Getenv("SystemRoot"), "System32", "cmd.exe")
		}
		cmdArgs := append([]string{"/c", path}, args...)
		return exec.CommandContext(ctx, comspec, cmdArgs...)
	}
	return exec.CommandContext(ctx, path, args...)
}

func (c *Client) selectedExecutor(id string) (Executor, error) {
	if id == "" {
		id = c.DefaultExecutor
	}
	items := c.localExecutors()
	if id == "" && len(items) > 0 {
		id = items[0].ID
	}
	for _, e := range items {
		if e.ID == id {
			return e, nil
		}
	}
	return Executor{}, fmt.Errorf("requested executor is not registered locally")
}

func ValidateExecutors(items []Executor) error {
	ids := map[string]bool{}
	for _, e := range items {
		if e.ID == "" || len(e.ID) > 80 || ids[e.ID] {
			return fmt.Errorf("executor IDs must be unique and 1..80 bytes")
		}
		ids[e.ID] = true
		switch e.Kind {
		case "api":
			if e.Model.BaseURL == "" || e.Model.Model == "" {
				return fmt.Errorf("API executor requires base_url and model")
			}
		case "command":
			if e.Command == "" {
				return fmt.Errorf("command executor requires a command")
			}
		case "codex", "claude", "opencode":
			if len(e.Args) > 0 {
				return fmt.Errorf("built-in CLI adapters do not accept custom args")
			}
		default:
			return fmt.Errorf("unknown executor kind %q", e.Kind)
		}
		if e.Command != "" && filepath.Ext(e.Command) == ".ps1" {
			return fmt.Errorf("use a native executable or an explicitly configured JSON wrapper")
		}
	}
	return nil
}
