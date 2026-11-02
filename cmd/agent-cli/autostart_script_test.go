package main

import (
	"archive/zip"
	"io"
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
		validateBatchScript(t, root, p)
	}
}

// validateBatchScript performs strict static linting on Windows batch files to ensure:
// 1. CRLF line endings without bare LF.
// 2. Absence of multi-line parenthesized blocks '(' and ')' that cause cmd.exe seek-offset parsing failures.
// 3. Every 'goto <label>' references an existing defined ':<label>' or built-in 'eof'.
// 4. No duplicate labels.
// 5. Balanced double-quotes on executable command lines.
func validateBatchScript(t *testing.T, root, path string) {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("reading %s: %v", path, err)
	}
	content := string(raw)
	relPath, err := filepath.Rel(root, path)
	if err != nil {
		relPath = path
	}

	// 1. CRLF line endings
	if !strings.Contains(content, "\r\n") {
		t.Errorf("%s: missing CRLF line terminators", relPath)
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] == '\n' && (i == 0 || raw[i-1] != '\r') {
			t.Errorf("%s: contains bare LF (Unix line ending) at byte offset %d", relPath, i)
			break
		}
	}

	// 2. Line-by-line linting
	lines := strings.Split(content, "\r\n")
	labels := make(map[string]int)
	type gotoRef struct {
		target string
		line   int
	}
	var gotoRefs []gotoRef

	for lineNum, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}

		// Check for multi-line parenthesized blocks '(' at end of line or ')' at start of line
		if strings.HasSuffix(trimmed, "(") {
			t.Errorf("%s:%d: forbidden multi-line block opening '(' at end of line: %s", relPath, lineNum+1, line)
		}
		if trimmed == ")" || strings.HasPrefix(trimmed, ")") {
			t.Errorf("%s:%d: forbidden block closing ')' at start of line: %s", relPath, lineNum+1, line)
		}

		// Skip comments for quote balancing
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "rem ") || strings.HasPrefix(trimmed, "::") {
			continue
		}

		// Balanced quotes check
		if strings.Count(line, "\"")%2 != 0 {
			t.Errorf("%s:%d: unbalanced double quotes in command: %s", relPath, lineNum+1, line)
		}

		// Collect label definition
		if strings.HasPrefix(trimmed, ":") && !strings.HasPrefix(trimmed, "::") {
			labelName := strings.ToLower(strings.Fields(trimmed[1:])[0])
			if prevLine, exists := labels[labelName]; exists {
				t.Errorf("%s:%d: duplicate label ':%s' (previously defined at line %d)", relPath, lineNum+1, labelName, prevLine)
			} else {
				labels[labelName] = lineNum + 1
			}
		}

		// Collect goto references
		if strings.HasPrefix(lower, "goto ") || strings.Contains(lower, " goto ") {
			fields := strings.Fields(trimmed)
			for i, field := range fields {
				if strings.EqualFold(field, "goto") && i+1 < len(fields) {
					target := strings.ToLower(strings.TrimPrefix(fields[i+1], ":"))
					gotoRefs = append(gotoRefs, gotoRef{target: target, line: lineNum + 1})
				}
			}
		}
	}

	// 3. Verify all goto targets exist
	for _, ref := range gotoRefs {
		if ref.target == "eof" {
			continue // :eof is built-in in cmd.exe
		}
		if _, exists := labels[ref.target]; !exists {
			t.Errorf("%s:%d: goto references non-existent label ':%s'", relPath, ref.line, ref.target)
		}
	}
}

func TestGitAttributesProtection(t *testing.T) {
	root := repoRoot(t)
	gitAttrPath := filepath.Join(root, ".gitattributes")
	data, err := os.ReadFile(gitAttrPath)
	if err != nil {
		t.Fatalf("missing .gitattributes file: %v", err)
	}
	content := string(data)
	if !strings.Contains(content, "*.bat text eol=crlf") {
		t.Errorf(".gitattributes missing rule for '*.bat text eol=crlf'")
	}
	if !strings.Contains(content, "*.ps1 text eol=crlf") {
		t.Errorf(".gitattributes missing rule for '*.ps1 text eol=crlf'")
	}
}

func TestShellScriptsSyntaxGuard(t *testing.T) {
	root := repoRoot(t)
	shellScripts := []string{"start.sh", "stop.sh", "status.sh", "run.sh"}
	for _, sh := range shellScripts {
		p := filepath.Join(root, "scripts", "agent-cli", sh)
		cmd := exec.Command("bash", "-n", p)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Errorf("bash -n syntax check failed on %s: %v, output: %s", sh, err, string(out))
		}
	}
}

func TestStartScriptContainerGuard(t *testing.T) {
	root := repoRoot(t)
	scripts := []string{"start.sh", "stop.sh", "status.sh"}
	for _, sh := range scripts {
		content, err := os.ReadFile(filepath.Join(root, "scripts", "agent-cli", sh))
		if err != nil {
			t.Fatalf("reading %s: %v", sh, err)
		}
		str := string(content)
		if !strings.Contains(str, `[ -d "/run/systemd/system" ]`) {
			t.Errorf("%s missing container guard [ -d \"/run/systemd/system\" ] when checking systemctl", sh)
		}
	}
}

func TestWindowsZipPackageIntegrityGuard(t *testing.T) {
	root := repoRoot(t)
	zipPaths := []string{
		filepath.Join(root, "dist", "agent-cli", "agent-cli-windows-amd64.zip"),
		filepath.Join(root, "dist", "agent-cli", "agent-cli-windows-arm64.zip"),
	}

	for _, zipPath := range zipPaths {
		if _, err := os.Stat(zipPath); os.IsNotExist(err) {
			t.Logf("skipping zip check (file not generated yet): %s", zipPath)
			continue
		}

		r, err := zip.OpenReader(zipPath)
		if err != nil {
			t.Fatalf("reading zip archive %s: %v", zipPath, err)
		}
		defer r.Close()

		requiredFiles := map[string]bool{
			"start.bat":                     false,
			"stop.bat":                      false,
			"status.bat":                    false,
			"run.bat":                       false,
			"install-windows-service.ps1":   false,
			"uninstall-windows-service.ps1": false,
		}

		for _, f := range r.File {
			baseName := filepath.Base(f.Name)
			if _, ok := requiredFiles[baseName]; ok {
				requiredFiles[baseName] = true
			}

			if strings.HasSuffix(f.Name, ".bat") {
				rc, err := f.Open()
				if err != nil {
					t.Fatalf("reading %s in zip %s: %v", f.Name, zipPath, err)
				}
				data, err := io.ReadAll(rc)
				rc.Close()
				if err != nil {
					t.Fatalf("reading %s content: %v", f.Name, err)
				}
				content := string(data)
				if !strings.Contains(content, "\r\n") {
					t.Errorf("%s in %s missing CRLF line endings", f.Name, filepath.Base(zipPath))
				}
				if strings.Contains(content, "(\r\n") || strings.Contains(content, "(\n") {
					t.Errorf("%s in %s contains multi-line parenthesized block '('", f.Name, filepath.Base(zipPath))
				}
			}
		}

		for reqFile, found := range requiredFiles {
			if !found {
				t.Errorf("zip archive %s is missing required file %s", filepath.Base(zipPath), reqFile)
			}
		}
	}
}
