package diagnosis

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

// SkillCheckFinding describes one static security, syntax, or compatibility issue.
type SkillCheckFinding struct {
	Severity string `json:"severity"` // "blocker" or "warning"
	Category string `json:"category"` // "security", "syntax", "compatibility", "tools"
	Path     string `json:"path,omitempty"`
	Message  string `json:"message"`
}

// SkillCheckResult summarizes static verification of a DiagnosisSkill.
type SkillCheckResult struct {
	Passed         bool                `json:"passed"`
	Findings       []SkillCheckFinding `json:"findings"`
	CheckedScripts []string            `json:"checked_scripts,omitempty"`
}

type skillSecurityRule struct {
	severity string
	pattern  *regexp.Regexp
	message  string
}

var skillSecurityRules = []skillSecurityRule{
	{
		severity: "blocker",
		pattern:  regexp.MustCompile(`(?i)/dev/(tcp|udp)/`),
		message:  "检测到疑似反弹 Shell 网络重定向 (/dev/tcp 或 /dev/udp)",
	},
	{
		severity: "blocker",
		pattern:  regexp.MustCompile(`(?i)\b(nc|ncat|netcat)\b[^\n]{0,80}(-e|--exec)\b`),
		message:  "检测到疑似反弹 Shell 命令 (nc/ncat -e)",
	},
	{
		severity: "blocker",
		pattern:  regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*f[a-z]*\s+/(?:\s|$|\*)`),
		message:  "检测到危险的根目录递归删除命令 (rm -rf /)",
	},
	{
		severity: "blocker",
		pattern:  regexp.MustCompile(`(?i)\bmkfs(\.[a-z0-9]+)?\b`),
		message:  "检测到磁盘格式化命令 (mkfs)",
	},
	{
		severity: "blocker",
		pattern:  regexp.MustCompile(`(?i)\bdd\b[^\n]{0,80}\bof=/dev/`),
		message:  "检测到直接写块设备命令 (dd of=/dev/...)",
	},
	{
		severity: "blocker",
		pattern:  regexp.MustCompile(`(?i)(/etc/shadow|~/.ssh|\$HOME/\.ssh|id_rsa)`),
		message:  "检测到敏感凭据文件访问 (/etc/shadow 或 SSH 私钥)",
	},
	{
		severity: "blocker",
		pattern:  regexp.MustCompile(`(?is)(DIAGNOSIS_RUNTIME_TOKEN|DIAGNOSIS_AI_API_KEY).{0,120}\b(curl|wget)\b|\b(curl|wget)\b.{0,120}(DIAGNOSIS_RUNTIME_TOKEN|DIAGNOSIS_AI_API_KEY)`),
		message:  "检测到疑似令牌外传行为（同时引用平台凭据环境变量与 curl/wget）",
	},
	{
		severity: "warning",
		pattern:  regexp.MustCompile(`(?i)\bmkfifo\b`),
		message:  "脚本使用 mkfifo 命名管道，请人工核验是否存在非预期进程通信",
	},
	{
		severity: "warning",
		pattern:  regexp.MustCompile(`(?i)\b(curl|wget)\b`),
		message:  "脚本包含外部网络请求命令 (curl/wget)，内网离线环境可能无法执行",
	},
}

func isScriptLikeFile(name, content string) bool {
	lower := strings.ToLower(name)
	if strings.HasPrefix(lower, "scripts/") {
		return true
	}
	if strings.HasSuffix(lower, ".sh") || strings.HasSuffix(lower, ".bash") || strings.HasSuffix(lower, ".py") {
		return true
	}
	return strings.HasPrefix(content, "#!")
}

// CheckSkillSecurityAndSyntax performs zero-execution security scanning, script syntax checks,
// compatibility validation against bound agents, and required tool verification.
func CheckSkillSecurityAndSyntax(skill model.DiagnosisSkill, boundAgents []model.DiagnosisAgent) SkillCheckResult {
	res := SkillCheckResult{
		Passed:   true,
		Findings: make([]SkillCheckFinding, 0),
	}

	knownTools := make(map[string]bool)
	for _, def := range ToolCatalog() {
		knownTools[def.Name] = true
	}
	for _, def := range SquadToolCatalog() {
		knownTools[def.Name] = true
	}
	for _, toolName := range skill.RequiresTools {
		trimmed := strings.TrimSpace(toolName)
		if trimmed != "" && !knownTools[trimmed] {
			res.Findings = append(res.Findings, SkillCheckFinding{
				Severity: "warning",
				Category: "tools",
				Message:  fmt.Sprintf("声明依赖的工具 %q 不在平台标准工具目录中", trimmed),
			})
		}
	}

	hasScripts := false
	names := make([]string, 0, len(skill.Files))
	for name := range skill.Files {
		names = append(names, name)
	}
	sort.Strings(names)

	var tmpDir string
	ensureTmp := func() string {
		if tmpDir == "" {
			if d, err := os.MkdirTemp("", "skill-lint-*"); err == nil {
				tmpDir = d
			}
		}
		return tmpDir
	}
	defer func() {
		if tmpDir != "" {
			_ = os.RemoveAll(tmpDir)
		}
	}()

	for _, name := range names {
		content := skill.Files[name]
		lower := strings.ToLower(name)
		if strings.HasSuffix(lower, ".json") {
			res.CheckedScripts = append(res.CheckedScripts, name)
			if !json.Valid([]byte(content)) {
				res.Findings = append(res.Findings, SkillCheckFinding{
					Severity: "warning",
					Category: "syntax",
					Path:     name,
					Message:  "JSON 附属文件语法无效",
				})
			}
			continue
		}

		if !isScriptLikeFile(name, content) {
			continue
		}
		hasScripts = true
		res.CheckedScripts = append(res.CheckedScripts, name)

		// Security pattern scan.
		for _, rule := range skillSecurityRules {
			if rule.pattern.MatchString(content) {
				res.Findings = append(res.Findings, SkillCheckFinding{
					Severity: rule.severity,
					Category: "security",
					Path:     name,
					Message:  rule.message,
				})
			}
		}

		// Zero-execution syntax checks (only when interpreter exists in PATH).
		if strings.HasSuffix(lower, ".sh") || strings.HasSuffix(lower, ".bash") || strings.HasPrefix(content, "#!/bin/sh") || strings.HasPrefix(content, "#!/bin/bash") || strings.HasPrefix(content, "#!/usr/bin/env bash") || strings.HasPrefix(content, "#!/usr/bin/env sh") {
			checker := "sh"
			if strings.HasSuffix(lower, ".bash") || strings.Contains(strings.SplitN(content, "\n", 2)[0], "bash") {
				if _, err := exec.LookPath("bash"); err == nil {
					checker = "bash"
				}
			}
			if bin, err := exec.LookPath(checker); err == nil {
				if dir := ensureTmp(); dir != "" {
					p := filepath.Join(dir, "check.sh")
					if os.WriteFile(p, []byte(content), 0600) == nil {
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						cmd := exec.CommandContext(ctx, bin, "-n", p)
						var stderr bytes.Buffer
						cmd.Stderr = &stderr
						err := cmd.Run()
						cancel()
						if err != nil {
							msg := strings.TrimSpace(stderr.String())
							if msg == "" {
								msg = err.Error()
							}
							res.Findings = append(res.Findings, SkillCheckFinding{
								Severity: "warning",
								Category: "syntax",
								Path:     name,
								Message:  fmt.Sprintf("Shell 脚本静态语法检查未通过: %s", boundedText(msg, 240)),
							})
						}
					}
				}
			}
		} else if strings.HasSuffix(lower, ".py") || strings.Contains(strings.SplitN(content, "\n", 2)[0], "python") {
			if pyBin, err := exec.LookPath("python3"); err == nil {
				if dir := ensureTmp(); dir != "" {
					p := filepath.Join(dir, "check.py")
					if os.WriteFile(p, []byte(content), 0600) == nil {
						ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
						cmd := exec.CommandContext(ctx, pyBin, "-m", "py_compile", p)
						cmd.Env = append(os.Environ(), "PYTHONDONTWRITEBYTECODE=1", "PYTHONPYCACHEPREFIX="+filepath.Join(dir, "pycache"))
						var stderr bytes.Buffer
						cmd.Stderr = &stderr
						err := cmd.Run()
						cancel()
						if err != nil {
							msg := strings.TrimSpace(stderr.String())
							if msg == "" {
								msg = err.Error()
							}
							res.Findings = append(res.Findings, SkillCheckFinding{
								Severity: "warning",
								Category: "syntax",
								Path:     name,
								Message:  fmt.Sprintf("Python 脚本静态语法检查未通过: %s", boundedText(msg, 240)),
							})
						}
					}
				}
			}
		}
	}

	compat := model.NormalizeSkillCompatibility(skill.Compatibility)
	for _, agent := range boundAgents {
		if compat == "remote" && agent.Executor == "builtin" {
			res.Findings = append(res.Findings, SkillCheckFinding{
				Severity: "warning",
				Category: "compatibility",
				Message:  fmt.Sprintf("技能声明仅适用于 remote 宿主机执行器，但当前已绑定到 builtin Agent (%s)，运行时将被自动跳过", agent.ID),
			})
		} else if compat == "builtin" && agent.Executor == "remote" {
			res.Findings = append(res.Findings, SkillCheckFinding{
				Severity: "warning",
				Category: "compatibility",
				Message:  fmt.Sprintf("技能声明仅适用于 builtin 内置执行器，但当前已绑定到 remote Agent (%s)，运行时将被自动跳过", agent.ID),
			})
		} else if hasScripts && compat == "all" && agent.Executor == "builtin" {
			res.Findings = append(res.Findings, SkillCheckFinding{
				Severity: "warning",
				Category: "compatibility",
				Message:  fmt.Sprintf("技能包含可执行脚本文件，但绑定到了 builtin Agent (%s)；builtin 模式无法直接执行宿主机脚本", agent.ID),
			})
		}
	}

	for _, f := range res.Findings {
		if f.Severity == "blocker" {
			res.Passed = false
			break
		}
	}
	return res
}
