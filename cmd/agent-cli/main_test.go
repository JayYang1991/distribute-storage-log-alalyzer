package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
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

