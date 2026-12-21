package diagnosisclient

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"dist-log-analyzer/internal/model"
)

var executorSkillRoots = map[string][]string{
	"codex":    {".agents/skills"},
	"claude":   {".claude/skills"},
	"opencode": {".opencode/skills"},
	"gemini":   {".gemini/skills"},
	"cursor":   {".cursor/skills"},
}

func skillRootsForExecutor(executorKind string) (roots []string, primary string) {
	kind := strings.ToLower(strings.TrimSpace(executorKind))
	if kind == "api" || kind == "agy" {
		return nil, ""
	}
	if mapped, ok := executorSkillRoots[kind]; ok {
		return append([]string(nil), mapped...), mapped[0]
	}
	all := []string{".agents/skills", ".claude/skills", ".opencode/skills", ".gemini/skills", ".cursor/skills"}
	return all, all[0]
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

func skillCacheDir(ws *TaskWorkspace, hash string) string {
	if ws == nil || ws.RootDir == "" || hash == "" {
		return ""
	}
	// TaskWorkspace RootDir is typically <workDir>/jobs/<job>/<issue>/<run>; place shared read-only cache under <workDir>/.skill-cache.
	base := ws.RootDir
	for i := 0; i < 4; i++ {
		parent := filepath.Dir(base)
		if parent == base {
			return ""
		}
		if filepath.Base(base) == "jobs" {
			return filepath.Join(parent, ".skill-cache", hash)
		}
		base = parent
	}
	return filepath.Join(filepath.Dir(ws.RootDir), ".skill-cache", hash)
}

func copySkillDir(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(srcDir, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return os.MkdirAll(dstDir, 0700)
		}
		target := filepath.Join(dstDir, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0700)
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		mode := os.FileMode(0600)
		if err == nil {
			mode = info.Mode().Perm()
		}
		return os.WriteFile(target, data, mode)
	})
}

func writeSkillFilesToDir(dir string, skill model.DiagnosisSkill) error {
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
			return fmt.Errorf("skill file path escapes target directory: %q", name)
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
			return err
		}
		if err := os.WriteFile(dest, []byte(content), skillFileMode(name, content)); err != nil {
			return err
		}
	}
	return nil
}

// InstallTaskSkillsForExecutor materializes task skills only into the discovery
// root(s) needed by executorKind, returning the primary relative skill root (or ""
// for prompt-only executors). Reuses a content-addressed cache when available and
// logs preflight warnings for any missing required host binaries.
// InstallTaskSkillsForConfig resolves custom skill discovery directories for
// command executors (or ["none"] for prompt-only inline injection) before
// delegating to the standard content-addressed workspace installer.
func InstallTaskSkillsForConfig(ws *TaskWorkspace, e Executor, skills []model.DiagnosisSkill, logFn ...func(string)) (string, error) {
	if e.Kind == "command" {
		eff := resolveCommandExecutor(e)
		if len(eff.SkillDirs) > 0 {
			return installTaskSkillsWithRoots(ws, e.Kind, eff.SkillDirs, skills, logFn...)
		}
	}
	return InstallTaskSkillsForExecutor(ws, e.Kind, skills, logFn...)
}

func InstallTaskSkillsForExecutor(ws *TaskWorkspace, executorKind string, skills []model.DiagnosisSkill, logFn ...func(string)) (string, error) {
	roots, _ := skillRootsForExecutor(executorKind)
	return installTaskSkillsWithRoots(ws, executorKind, roots, skills, logFn...)
}

func installTaskSkillsWithRoots(ws *TaskWorkspace, executorKind string, roots []string, skills []model.DiagnosisSkill, logFn ...func(string)) (string, error) {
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
	// Preflight check required host binaries (warning only; does not block non-script steps).
	for _, skill := range skills {
		for _, bin := range skill.RequiresBins {
			b := strings.TrimSpace(bin)
			if b == "" {
				continue
			}
			if _, err := exec.LookPath(b); err != nil {
				emit(fmt.Sprintf("  • [WARN] 技能 %s (%s) 依赖的宿主机命令 %q 未在 PATH 中找到\n", skill.Name, skill.ID, b))
			}
		}
	}

	var primary string
	if len(roots) == 1 && strings.EqualFold(strings.TrimSpace(roots[0]), "none") {
		roots = nil
	}
	if len(roots) > 0 {
		primary = roots[0]
	}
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
	for _, skill := range skills {
		hash := skill.ContentSHA256
		if hash == "" {
			hash = model.ComputeSkillSHA256(skill)
		}
		cacheDir := skillCacheDir(ws, hash)
		cacheHit := false
		if cacheDir != "" {
			if _, err := os.Stat(filepath.Join(cacheDir, "SKILL.md")); err == nil {
				cacheHit = true
			} else {
				// Atomic materialize into cache via temp dir.
				parent := filepath.Dir(cacheDir)
				if os.MkdirAll(parent, 0700) == nil {
					if tmp, err := os.MkdirTemp(parent, ".tmp-*"); err == nil {
						if err := writeSkillFilesToDir(tmp, skill); err == nil {
							if err := os.Rename(tmp, cacheDir); err == nil {
								cacheHit = true
							} else if _, statErr := os.Stat(filepath.Join(cacheDir, "SKILL.md")); statErr == nil {
								cacheHit = true
								_ = os.RemoveAll(tmp)
							} else {
								_ = os.RemoveAll(tmp)
							}
						} else {
							_ = os.RemoveAll(tmp)
						}
					}
				}
			}
		}

		for _, root := range roots {
			dir := filepath.Join(ws.WorkspaceDir, filepath.FromSlash(root), skill.ID)
			var err error
			if cacheHit && cacheDir != "" {
				err = copySkillDir(cacheDir, dir)
			} else {
				err = writeSkillFilesToDir(dir, skill)
			}
			if err != nil {
				emit(fmt.Sprintf("  • [FAIL] 写入技能目录失败 [%s]: %v\n", dir, err))
				return "", err
			}
		}

		skillTarget := filepath.Join(ws.WorkspaceDir, filepath.FromSlash(primary), skill.ID, "SKILL.md")
		cacheNote := ""
		if cacheHit {
			cacheNote = ", cache=hit"
		}
		if len(roots) > 1 {
			emit(fmt.Sprintf("  • [OK] 注入共享技能: %s (%s) -> %s (共 %d 个发现目录, 正文 %d 字节, 附加文件 %d 个%s)\n", skill.Name, skill.ID, skillTarget, len(roots), len(skill.Content), len(skill.Files), cacheNote))
		} else {
			emit(fmt.Sprintf("  • [OK] 注入共享技能: %s (%s) -> %s (正文 %d 字节, 附加文件 %d 个%s)\n", skill.Name, skill.ID, skillTarget, len(skill.Content), len(skill.Files), cacheNote))
		}
	}
	return primary, nil
}
