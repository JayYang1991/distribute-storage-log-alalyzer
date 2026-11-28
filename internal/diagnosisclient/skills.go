package diagnosisclient

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"dist-log-analyzer/internal/model"
)

func skillRootsForExecutor(executorKind string) (roots []string, primary string) {
	switch strings.ToLower(strings.TrimSpace(executorKind)) {
	case "codex":
		return []string{".agents/skills"}, ".agents/skills"
	case "claude":
		return []string{".claude/skills"}, ".claude/skills"
	case "opencode":
		return []string{".opencode/skills"}, ".opencode/skills"
	case "api", "agy":
		return nil, ""
	default:
		return []string{".agents/skills", ".claude/skills", ".opencode/skills"}, ".agents/skills"
	}
}

func stripLeadingYAMLFrontmatter(content string) string {
	trimmed := strings.TrimPrefix(content, "\xef\xbb\xbf")
	rest := ""
	switch {
	case strings.HasPrefix(trimmed, "---\n"):
		rest = trimmed[len("---\n"):]
	case strings.HasPrefix(trimmed, "---\r\n"):
		rest = trimmed[len("---\r\n"):]
	default:
		return content
	}
	pos := 0
	for pos <= len(rest) {
		nl := strings.IndexByte(rest[pos:], '\n')
		var line, after string
		if nl < 0 {
			line = rest[pos:]
			after = ""
		} else {
			line = rest[pos : pos+nl]
			after = rest[pos+nl+1:]
		}
		if strings.TrimSuffix(line, "\r") == "---" {
			return strings.TrimLeft(after, "\r\n")
		}
		if nl < 0 {
			break
		}
		pos += nl + 1
	}
	return content
}

func formatSkillMarkdown(skill model.DiagnosisSkill) string {
	description := skill.Description
	if strings.TrimSpace(description) == "" {
		description = skill.Name
	}
	description = strings.ReplaceAll(description, "\r\n", " ")
	description = strings.ReplaceAll(description, "\r", " ")
	description = strings.ReplaceAll(description, "\n", " ")
	description = strings.TrimSpace(description)
	descJSON, err := json.Marshal(description)
	if err != nil {
		descJSON = []byte(`""`)
	}
	body := stripLeadingYAMLFrontmatter(skill.Content)
	return fmt.Sprintf("---\nname: %s\ndescription: %s\n---\n\n%s", skill.ID, string(descJSON), body)
}

func skillFileMode(name, content string) os.FileMode {
	if strings.HasPrefix(strings.ToLower(name), "scripts/") || strings.HasPrefix(content, "#!") {
		return 0700
	}
	return 0600
}

// InstallTaskSkills runs only in a newly allocated, private task workspace.
// All supported native runtimes discover project skills here; other executors
// also receive the complete skill snapshot in their task prompt.
func InstallTaskSkills(ws *TaskWorkspace, skills []model.DiagnosisSkill, logFn ...func(string)) error {
	_, err := InstallTaskSkillsForExecutor(ws, "", skills, logFn...)
	return err
}

// InstallTaskSkillsForExecutor materializes task skills only into the discovery
// root(s) needed by executorKind, returning the primary relative skill root (or ""
// for prompt-only executors).
func InstallTaskSkillsForExecutor(ws *TaskWorkspace, executorKind string, skills []model.DiagnosisSkill, logFn ...func(string)) (string, error) {
	emit := func(msg string) {
		if len(logFn) > 0 && logFn[0] != nil {
			logFn[0](msg)
		}
	}
	if err := model.ValidateDiagnosisSkills(skills); err != nil {
		emit(fmt.Sprintf("  • 技能参数校验失败: %v\n", err))
		return "", err
	}
	if len(skills) == 0 {
		emit("  • 任务未指定专有诊断技能，跳过技能注入。\n")
		return "", nil
	}
	roots, primary := skillRootsForExecutor(executorKind)
	if len(roots) == 0 {
		emit(fmt.Sprintf("  • 执行器 (%s) 为提示词直传模式，跳过本地技能目录落盘，通过系统提示词直接注入。\n", executorKind))
		for _, skill := range skills {
			emit(fmt.Sprintf("  • [OK] 注入共享技能: %s (%s) -> 系统提示词内联 (正文 %d 字节, 附加文件 %d 个)\n", skill.Name, skill.ID, len(skill.Content), len(skill.Files)))
		}
		return "", nil
	}
	if ws == nil || ws.WorkspaceDir == "" {
		return "", fmt.Errorf("task workspace is required for local skill installation")
	}
	for _, root := range roots {
		for _, skill := range skills {
			dir := filepath.Join(ws.WorkspaceDir, filepath.FromSlash(root), skill.ID)
			files := map[string]string{"SKILL.md": formatSkillMarkdown(skill)}
			for name, content := range skill.Files {
				files[name] = content
			}
			names := make([]string, 0, len(files))
			for name := range files {
				names = append(names, name)
			}
			sort.Strings(names)
			for _, name := range names {
				content := files[name]
				dest := filepath.Join(dir, filepath.FromSlash(name))
				rel, relErr := filepath.Rel(dir, dest)
				if relErr != nil || rel == "." || strings.HasPrefix(rel, "..") {
					err := fmt.Errorf("skill file path escapes target directory: %q", name)
					emit(fmt.Sprintf("  • [FAIL] 非法技能文件路径 [%s]: %v\n", name, err))
					return "", err
				}
				if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
					emit(fmt.Sprintf("  • [FAIL] 创建技能目录失败 [%s]: %v\n", dest, err))
					return "", err
				}
				if err := os.WriteFile(dest, []byte(content), skillFileMode(name, content)); err != nil {
					emit(fmt.Sprintf("  • [FAIL] 写入技能文件失败 [%s]: %v\n", dest, err))
					return "", err
				}
			}
		}
	}
	for _, skill := range skills {
		skillTarget := filepath.Join(ws.WorkspaceDir, filepath.FromSlash(primary), skill.ID, "SKILL.md")
		if len(roots) > 1 {
			emit(fmt.Sprintf("  • [OK] 注入共享技能: %s (%s) -> %s (共 %d 个发现目录, 正文 %d 字节, 附加文件 %d 个)\n", skill.Name, skill.ID, skillTarget, len(roots), len(skill.Content), len(skill.Files)))
		} else {
			emit(fmt.Sprintf("  • [OK] 注入共享技能: %s (%s) -> %s (正文 %d 字节, 附加文件 %d 个)\n", skill.Name, skill.ID, skillTarget, len(skill.Content), len(skill.Files)))
		}
	}
	return primary, nil
}
