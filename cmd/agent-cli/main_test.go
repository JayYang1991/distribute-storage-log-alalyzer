package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/agentcli"
	"dist-log-analyzer/internal/diagnosisclient"
	"dist-log-analyzer/internal/model"
)

func TestCLIConfigurationLifecycle(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent.json")
	ctx := context.Background()
	var out bytes.Buffer
	if err := run(ctx, []string{"init", "--manager-url", "https://example.invalid", "--config", path}, &out); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"init", "--config", path}, &out); err == nil {
		t.Fatal("init overwrote existing config")
	}
	if err := run(ctx, []string{"agents", "add", "--config", path, "--id", "api", "--kind", "api", "--base-url", "https://model.invalid", "--model", "test"}, &out); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx, []string{"agents", "remove", "--config", path, "--id", "codex"}, &out); err != nil {
		t.Fatal(err)
	}
	cfg, err := agentcli.LoadConfig(path)
	if err != nil || cfg.DefaultExecutor != "api" || len(cfg.Executors) != 1 {
		t.Fatalf("bad configuration: %+v %v", cfg, err)
	}
	t.Setenv("DIAGNOSIS_RUNTIME_TOKEN", "test-token")
	if err = run(ctx, []string{"check", "--config", path}, &out); err != nil {
		t.Fatal(err)
	}
	if err = run(ctx, []string{"agents", "list", "--config", path}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), `"available":true`) {
		t.Fatal("API executor not discoverable")
	}
	if err = run(ctx, []string{"agents", "add", "--config", path, "--id", "opencode", "--kind", "opencode", "--command", "opencode", "--model", "provider/test"}, &out); err != nil {
		t.Fatal(err)
	}
	cfg, err = agentcli.LoadConfig(path)
	if err != nil || len(cfg.Executors) != 2 || cfg.Executors[1].Model.Model != "provider/test" {
		t.Fatalf("OpenCode config not saved: %+v %v", cfg, err)
	}
}

func TestRemoteHTTPManagerCLI(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent-remote-http.json")
	ctx := context.Background()
	var out bytes.Buffer

	// Verify init succeeds with a remote HTTP URL
	if err := run(ctx, []string{"init", "--manager-url", "http://192.168.1.100:8080", "--config", path}, &out); err != nil {
		t.Fatalf("expected remote HTTP manager URL to succeed, got: %v", err)
	}

	t.Setenv("DIAGNOSIS_RUNTIME_TOKEN", "test-token")
	// Verify check succeeds with remote HTTP URL
	if err := run(ctx, []string{"check", "--config", path}, &out); err != nil {
		t.Fatalf("expected check to succeed with remote HTTP manager URL, got: %v", err)
	}
}

func TestCLITasksFormatting(t *testing.T) {
	st := agentcli.Status{
		PID:     12345,
		Started: time.Now().Add(-10 * time.Minute),
		State:   "executing",
		Version: "1.0.0",
	}

	tasks := []diagnosisclient.ActiveTask{
		{
			JobID:         "job-test-01",
			IssueID:       "issue-01",
			IssueTitle:    "OSD Slow Requests on ceph-osd.3",
			Component:     "ceph-osd",
			RunID:         "run-abc-123",
			Attempt:       2,
			AgentID:       "ceph-expert",
			AgentName:     "Ceph 诊断专家",
			ExecutorID:    "codex",
			ExecutorKind:  "codex",
			StartedAt:     time.Now().Add(-2 * time.Minute),
			Phase:         "calling_tool",
			Step:          3,
			CurrentAction: "执行诊断工具 search_logs (query=heartbeat_check, file=ceph-osd.3.log)",
			LastOutput:    "[TOOL CALL] search_logs {\"query\":\"heartbeat_check\"}",
			SessionID:     "sess-uuid-9999",
		},
	}

	var out bytes.Buffer
	printActiveTasks(&out, st, tasks)
	output := out.String()

	if !strings.Contains(output, "sess-uuid-9999") {
		t.Fatalf("missing session_id in output: %s", output)
	}

	if !strings.Contains(output, "job-test-01") {
		t.Fatalf("missing job_id in output: %s", output)
	}
	if !strings.Contains(output, "OSD Slow Requests on ceph-osd.3") {
		t.Fatalf("missing issue title in output: %s", output)
	}
	if !strings.Contains(output, "Ceph 诊断专家") {
		t.Fatalf("missing agent name in output: %s", output)
	}
	if !strings.Contains(output, "calling_tool") || !strings.Contains(output, "步骤: 3") {
		t.Fatalf("missing phase or step in output: %s", output)
	}
	if !strings.Contains(output, "执行诊断工具 search_logs") {
		t.Fatalf("missing current action in output: %s", output)
	}
	if !strings.Contains(output, "[TOOL CALL] search_logs") {
		t.Fatalf("missing last output snippet in output: %s", output)
	}

	// Test empty tasks
	out.Reset()
	printActiveTasks(&out, st, nil)
	if !strings.Contains(out.String(), "当前无正在执行的诊断任务 (空闲待命)") {
		t.Fatalf("expected idle message on empty tasks: %s", out.String())
	}

	// Test LastError surfaced in daemon status output
	out.Reset()
	errSt := st
	errSt.State = "disconnected"
	errSt.LastError = "manager register returned HTTP 400: registration_key required"
	printActiveTasks(&out, errSt, nil)
	if !strings.Contains(out.String(), "最近注册/连接异常: manager register returned HTTP 400") {
		t.Fatalf("expected LastError in daemon status output: %s", out.String())
	}
}

func TestCLITasksCommandWithDaemon(t *testing.T) {
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "register") {
			fmt.Fprint(w, `{"id":"test-runtime","approved":true}`)
		} else {
			fmt.Fprint(w, "null")
		}
	}))
	defer manager.Close()

	path := filepath.Join(t.TempDir(), "config.json")
	cfg := agentcli.Config{
		ManagerURL: manager.URL,
		Token:      "test-token",
		Executors: []diagnosisclient.Executor{{
			ID:    "api",
			Kind:  "api",
			Model: model.AIConfig{BaseURL: manager.URL, Model: "unused"},
		}},
	}
	if err := agentcli.SaveConfig(path, cfg); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		_ = agentcli.RunDaemon(ctx, path, "test")
	}()

	ready := false
	for n := 0; n < 200; n++ {
		if _, e := agentcli.Control(path, "status"); e == nil {
			ready = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ready {
		t.Fatal("daemon did not become ready")
	}

	var out bytes.Buffer
	// Test tasks command (text mode)
	if err := run(ctx, []string{"tasks", "--config", path}, &out); err != nil {
		t.Fatalf("run tasks failed: %v", err)
	}
	if !strings.Contains(out.String(), "Agent Daemon: 运行中") || !strings.Contains(out.String(), "当前无正在执行的诊断任务") {
		t.Fatalf("unexpected tasks output: %s", out.String())
	}

	// Test tasks command (--json mode)
	out.Reset()
	if err := run(ctx, []string{"tasks", "--config", path, "--json"}, &out); err != nil {
		t.Fatalf("run tasks --json failed: %v", err)
	}
	if strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("expected '[]', got: %q", out.String())
	}

	// Stop daemon
	_ = agentcli.Stop(path)
}

func TestCLITokenlessRegisterAndApprove(t *testing.T) {
	callCount := 0
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "register") {
			callCount++
			if callCount == 1 {
				// 首次注册：待批准
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"status":  "pending_approval",
					"runtime": map[string]interface{}{"id": "runtime-cli-test", "approved": false},
				})
				return
			}
			// 轮询：已批准，下发自动签发的 Token
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status":  "approved",
				"runtime": map[string]interface{}{"id": "runtime-cli-test", "approved": true},
				"token":   "rt-key-cli-test-token-777",
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer manager.Close()

	path := filepath.Join(t.TempDir(), "config.json")
	ctx := context.Background()
	var out bytes.Buffer

	// 1. 初始化配置，不设置任何 Token
	if err := run(ctx, []string{"init", "--manager-url", manager.URL, "--config", path}, &out); err != nil {
		t.Fatalf("init failed: %v", err)
	}

	// 确保无环境变量 Token
	t.Setenv("DIAGNOSIS_RUNTIME_TOKEN", "")

	// 2. 检查 check 命令：无 Token 亦可通过校验
	out.Reset()
	if err := run(ctx, []string{"check", "--config", path}, &out); err != nil {
		t.Fatalf("expected check to succeed without token, got: %v", err)
	}
	if !strings.Contains(out.String(), "Configuration valid") {
		t.Fatalf("expected Configuration valid, got: %s", out.String())
	}

	// 3. 运行 register 命令：直连申请，自动轮询并写入 Token
	out.Reset()
	if err := run(ctx, []string{"register", "--config", path}, &out); err != nil {
		t.Fatalf("register failed: %v", err)
	}

	outputStr := out.String()
	if !strings.Contains(outputStr, "已成功连接 Manager 并提交执行器注册申请") {
		t.Fatalf("expected registration submission output, got: %s", outputStr)
	}
	if !strings.Contains(outputStr, "管理员已在界面批准！Token 已自动生成并写入配置文件") {
		t.Fatalf("expected token generated and written output, got: %s", outputStr)
	}

	// 4. 验证配置文件内容已写入 Token
	savedCfg, err := agentcli.LoadConfig(path)
	if err != nil {
		t.Fatalf("failed to load saved config: %v", err)
	}
	if savedCfg.Token != "rt-key-cli-test-token-777" {
		t.Fatalf("expected saved token %q, got %q", "rt-key-cli-test-token-777", savedCfg.Token)
	}
}

func TestCLIRelayRoutesAndCheck(t *testing.T) {
	manager := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "register") {
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"id":       "test-downstream",
				"approved": true,
				"token":    "tok-downstream-123",
				"runtime":  map[string]interface{}{"id": "test-downstream", "name": "Node-Downstream", "platform": "linux/amd64"},
			})
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{}`))
	}))
	defer manager.Close()

	// 1. Test check command with relay_ip
	pathClient := filepath.Join(t.TempDir(), "client-config.json")
	cfgClient := agentcli.Config{
		RelayIP:         "192.168.10.50:8090",
		ManagerURL:      manager.URL,
		Token:           "tok-xyz",
		DefaultExecutor: "codex",
		Executors: []diagnosisclient.Executor{{
			ID:      "codex",
			Kind:    "codex",
			Command: "codex",
		}},
	}
	if err := agentcli.SaveConfig(pathClient, cfgClient); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := run(context.Background(), []string{"check", "--config", pathClient}, &out); err != nil {
		t.Fatalf("check with relay_ip failed: %v", err)
	}
	if !strings.Contains(out.String(), "已配置中转客户端") {
		t.Fatalf("expected check to mention relay client, got: %s", out.String())
	}

	// 2. Test relay daemon and routes command
	pathRelay := filepath.Join(t.TempDir(), "relay-config.json")
	cfgRelay := agentcli.Config{
		ManagerURL:       manager.URL,
		EnableForwarding: true,
		ForwardListen:    "127.0.0.1:0",
		Token:            "test-token",
		Executors: []diagnosisclient.Executor{{
			ID:    "api",
			Kind:  "api",
			Model: model.AIConfig{BaseURL: manager.URL, Model: "unused"},
		}},
	}
	if err := agentcli.SaveConfig(pathRelay, cfgRelay); err != nil {
		t.Fatal(err)
	}

	out.Reset()
	if err := run(context.Background(), []string{"check", "--config", pathRelay}, &out); err != nil {
		t.Fatalf("check with enable_forwarding failed: %v", err)
	}
	if !strings.Contains(out.String(), "转发能力已开启") {
		t.Fatalf("expected check to mention forwarding enabled, got: %s", out.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		_ = agentcli.RunDaemon(ctx, pathRelay, "test-v1")
	}()

	var st agentcli.Status
	ready := false
	for n := 0; n < 200; n++ {
		if s, e := agentcli.Control(pathRelay, "status"); e == nil {
			st = s
			ready = true
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !ready {
		t.Fatal("relay daemon did not become ready")
	}
	if !st.ForwardingActive {
		t.Fatal("expected ForwardingActive to be true")
	}

	// 3. Test empty routes
	out.Reset()
	if err := run(ctx, []string{"routes", "--config", pathRelay}, &out); err != nil {
		t.Fatalf("routes command failed: %v", err)
	}
	if !strings.Contains(out.String(), "Relay Server: 监听中") || !strings.Contains(out.String(), "当前暂无下游客户端") {
		t.Fatalf("unexpected empty routes output: %s", out.String())
	}

	out.Reset()
	if err := run(ctx, []string{"routes", "--config", pathRelay, "--json"}, &out); err != nil {
		t.Fatalf("routes --json failed: %v", err)
	}
	if strings.TrimSpace(out.String()) != "[]" {
		t.Fatalf("expected empty json '[]', got: %s", out.String())
	}

	// 4. Send a simulated downstream registration request to relay server
	relayURL := fmt.Sprintf("http://127.0.0.1:%d/api/diagnosis/client/register", st.ForwardPort)
	regBody := `{"client_id":"test-downstream","name":"Node-Downstream"}`
	resp, err := http.Post(relayURL, "application/json", strings.NewReader(regBody))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("failed to post to relay: status %v, err %v", resp, err)
	}
	resp.Body.Close()

	// 5. Test routes with 1 client
	out.Reset()
	if err := run(ctx, []string{"routes", "--config", pathRelay}, &out); err != nil {
		t.Fatalf("routes after registration failed: %v", err)
	}
	if !strings.Contains(out.String(), "test-downstream") {
		t.Fatalf("expected route output to include test-downstream: %s", out.String())
	}

	out.Reset()
	if err := run(ctx, []string{"routes", "--config", pathRelay, "--json"}, &out); err != nil {
		t.Fatalf("routes --json after registration failed: %v", err)
	}
	var routes []agentcli.ClientRoute
	if err := json.Unmarshal(out.Bytes(), &routes); err != nil {
		t.Fatalf("failed to unmarshal routes json: %v", err)
	}
	if len(routes) != 1 || routes[0].ClientID != "test-downstream" {
		t.Fatalf("expected 1 route for test-downstream, got: %+v", routes)
	}

	// Stop daemon
	_ = agentcli.Stop(pathRelay)
}

func TestCLI_StorageCommand_HumanAndJSON(t *testing.T) {
	tempDir := t.TempDir()
	configPath := filepath.Join(tempDir, "config.json")
	stateDir := filepath.Join(tempDir, "state")
	cfg := agentcli.Config{
		ManagerURL: "http://127.0.0.1:8080",
		StateDir:   stateDir,
	}
	if err := agentcli.SaveConfig(configPath, cfg); err != nil {
		t.Fatal(err)
	}

	// Create a dummy task directory
	taskDir := filepath.Join(stateDir, "tasks", "rt1", "job-101", "issue-202", "inst-303")
	if err := os.MkdirAll(filepath.Join(taskDir, "inputs"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(taskDir, "inputs", "log.txt"), []byte("sample log text"), 0600); err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	var out bytes.Buffer

	// 1. Test storage command human-readable output
	if err := run(ctx, []string{"storage", "--config", configPath}, &out); err != nil {
		t.Fatalf("storage command failed: %v", err)
	}
	outStr := out.String()
	if !strings.Contains(outStr, "宿主机系统磁盘状态") || !strings.Contains(outStr, "客户端任务空间占用") {
		t.Fatalf("unexpected storage output: %s", outStr)
	}
	if !strings.Contains(outStr, "job-101") || !strings.Contains(outStr, "inst-303") {
		t.Fatalf("task details missing in storage output: %s", outStr)
	}

	// 2. Test storage command with --json
	out.Reset()
	if err := run(ctx, []string{"storage", "--config", configPath, "--json"}, &out); err != nil {
		t.Fatalf("storage --json failed: %v", err)
	}
	var rep diagnosisclient.ClientStorageReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal storage json failed: %v", err)
	}
	if rep.TotalTaskCount != 1 || rep.TotalTaskFiles != 1 || len(rep.Tasks) != 1 {
		t.Fatalf("unexpected report json: %+v", rep)
	}

	// 3. Test clean with --dry-run
	out.Reset()
	if err := run(ctx, []string{"clean", "--config", configPath, "--dry-run"}, &out); err != nil {
		t.Fatalf("clean --dry-run failed: %v", err)
	}
	if !strings.Contains(out.String(), "DRY-RUN") {
		t.Fatalf("expected dry-run marker in output: %s", out.String())
	}
	if _, err := os.Stat(taskDir); err != nil {
		t.Fatalf("dry-run deleted taskDir unexpectedly: %v", err)
	}

	// 4. Test actual clean with --force
	out.Reset()
	if err := run(ctx, []string{"clean", "--config", configPath, "--force"}, &out); err != nil {
		t.Fatalf("clean --force failed: %v", err)
	}
	if !strings.Contains(out.String(), "清理完成") {
		t.Fatalf("unexpected clean output: %s", out.String())
	}
	if _, err := os.Stat(taskDir); !os.IsNotExist(err) {
		t.Fatalf("taskDir was not removed by clean: %v", err)
	}
}

func TestCLICommandExecutorExtensionFlags(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cmd-ext.json")
	ctx := context.Background()
	var out bytes.Buffer
	if err := run(ctx, []string{"init", "--manager-url", "https://example.invalid", "--config", path}, &out); err != nil {
		t.Fatal(err)
	}
	err := run(ctx, []string{
		"agents", "add",
		"--config", path,
		"--id", "custom-claude",
		"--kind", "command",
		"--command", "/opt/bin/claude-wrap",
		"--preset", "claude",
		"--input-mode", "prompt_stdin",
		"--output-format", "claude_stream",
		"--result-field", "data.reply",
		"--trace-format", "json_lines",
		"--session-mode", "capture",
		"--session-id-field", "meta.sid",
		"--arg", "-p",
		"--resume-arg", "--resume",
		"--resume-arg", "{session_id}",
		"--stateless-arg", "--no-session-persistence",
		"--cleanup-arg", "delete",
		"--cleanup-arg", "{session_id}",
		"--version-arg", "--version",
		"--skill-dir", ".claude/skills",
		"--fatal-pattern", "usage limit reached",
	}, &out)
	if err != nil {
		t.Fatalf("agents add with command extension flags failed: %v", err)
	}
	cfg, err := agentcli.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	var got *diagnosisclient.Executor
	for i := range cfg.Executors {
		if cfg.Executors[i].ID == "custom-claude" {
			got = &cfg.Executors[i]
			break
		}
	}
	if got == nil {
		t.Fatalf("custom-claude executor not saved: %+v", cfg.Executors)
	}
	if got.Preset != "claude" || got.InputMode != "prompt_stdin" || got.OutputFormat != "claude_stream" ||
		got.ResultField != "data.reply" || got.TraceFormat != "json_lines" ||
		got.SessionMode != "capture" || got.SessionIDField != "meta.sid" {
		t.Fatalf("unexpected scalar command extension fields: %+v", got)
	}
	if len(got.StatelessArgs) != 1 || got.StatelessArgs[0] != "--no-session-persistence" ||
		len(got.CleanupArgs) != 2 || got.CleanupArgs[0] != "delete" ||
		len(got.VersionArgs) != 1 || got.VersionArgs[0] != "--version" ||
		len(got.SkillDirs) != 1 || got.SkillDirs[0] != ".claude/skills" ||
		len(got.FatalErrorPatterns) != 1 || got.FatalErrorPatterns[0] != "usage limit reached" {
		t.Fatalf("unexpected slice command extension fields: %+v", got)
	}
}
