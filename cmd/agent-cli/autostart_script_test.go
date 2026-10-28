package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func repoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("could not find repository root")
		}
		dir = parent
	}
}

func TestAutostartShellScriptHelpAndStatus(t *testing.T) {
	root := repoRoot(t)
	startSh := filepath.Join(root, "scripts", "agent-cli", "start.sh")
	statusSh := filepath.Join(root, "scripts", "agent-cli", "status.sh")

	// 1. start.sh --help
	cmd := exec.Command("bash", startSh, "--help")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("start.sh --help failed: %v, output: %s", err, string(out))
	}
	if !strings.Contains(string(out), "使用方法") || !strings.Contains(string(out), "--disable-autostart") {
		t.Fatalf("start.sh --help output unexpected: %s", string(out))
	}

	// 2. status.sh
	cmd = exec.Command("bash", statusSh)
	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("status.sh failed: %v, output: %s", err, string(out))
	}
	if !strings.Contains(string(out), "开机自启状态") {
		t.Fatalf("status.sh output missing autostart status: %s", string(out))
	}

	// 3. start.sh --disable-autostart
	cmd = exec.Command("bash", startSh, "--disable-autostart")
	out, err = cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("start.sh --disable-autostart failed: %v, output: %s", err, string(out))
	}
	if !strings.Contains(string(out), "正在清理开机自启动配置") {
		t.Fatalf("start.sh --disable-autostart output unexpected: %s", string(out))
	}
}

func TestWindowsAutostartScriptsIntegrity(t *testing.T) {
	root := repoRoot(t)

	// 1. start.bat
	startBatPath := filepath.Join(root, "scripts", "agent-cli", "start.bat")
	content, err := os.ReadFile(startBatPath)
	if err != nil {
		t.Fatalf("reading start.bat: %v", err)
	}
	strContent := string(content)
	if !strings.Contains(strContent, "HKCU\\Software\\Microsoft\\Windows\\CurrentVersion\\Run") {
		t.Fatal("start.bat does not contain HKCU Run registry autostart key")
	}
	if !strings.Contains(strContent, "DistLogAgentCLI") {
		t.Fatal("start.bat does not contain DistLogAgentCLI identifier")
	}
	if !strings.Contains(strContent, "--disable-autostart") {
		t.Fatal("start.bat does not contain --disable-autostart argument handling")
	}

	// 2. status.bat
	statusBatPath := filepath.Join(root, "scripts", "agent-cli", "status.bat")
	content, err = os.ReadFile(statusBatPath)
	if err != nil {
		t.Fatalf("reading status.bat: %v", err)
	}
	strContent = string(content)
	if !strings.Contains(strContent, "DistLogAgentCLI") || !strings.Contains(strContent, "Autostart status") {
		t.Fatal("status.bat does not query autostart status")
	}

	// 3. uninstall-windows-service.ps1
	uninstallPsPath := filepath.Join(root, "scripts", "agent-cli", "uninstall-windows-service.ps1")
	content, err = os.ReadFile(uninstallPsPath)
	if err != nil {
		t.Fatalf("reading uninstall-windows-service.ps1: %v", err)
	}
	strContent = string(content)
	if !strings.Contains(strContent, "DistLogAgentCLI") || !strings.Contains(strContent, "sc.exe delete") {
		t.Fatal("uninstall-windows-service.ps1 does not delete DistLogAgentCLI service")
	}

	// 4. build_agent_cli.sh packaging
	buildScriptPath := filepath.Join(root, "tools", "build_agent_cli.sh")
	content, err = os.ReadFile(buildScriptPath)
	if err != nil {
		t.Fatalf("reading build_agent_cli.sh: %v", err)
	}
	strContent = string(content)
	if !strings.Contains(strContent, "uninstall-windows-service.ps1") {
		t.Fatal("build_agent_cli.sh does not package uninstall-windows-service.ps1")
	}

	// 5. Ensure batch scripts avoid multi-line parenthesized blocks and use CRLF
	batFiles := []string{"start.bat", "run.bat", "status.bat", "stop.bat"}
	for _, bf := range batFiles {
		p := filepath.Join(root, "scripts", "agent-cli", bf)
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatalf("reading %s: %v", bf, err)
		}
		if !strings.Contains(string(raw), "\r\n") {
			t.Errorf("%s does not have CRLF line terminators", bf)
		}
		// Multi-line parenthesized blocks in cmd.exe break if line endings change or byte-seek is off
		if strings.Contains(string(raw), "(\r\n") || strings.Contains(string(raw), "(\n") {
			t.Errorf("%s contains multi-line parenthesized block '(' which causes byte offset parsing failure in cmd.exe", bf)
		}
	}
}
