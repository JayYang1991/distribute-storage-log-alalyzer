package diagnosisclient

import (
	"fmt"
	"os"
	"path/filepath"

	"dist-log-analyzer/internal/model"
)

// InstallTaskSkills runs only in a newly allocated, private task workspace.
// All supported native runtimes discover project skills here; other executors
// also receive the complete skill snapshot in their task prompt.
func InstallTaskSkills(ws *TaskWorkspace, skills []model.DiagnosisSkill, logFn ...func(string)) error {
	emit := func(msg string) {
		if len(logFn) > 0 && logFn[0] != nil {
			logFn[0](msg)
		}
	}
	if err := model.ValidateDiagnosisSkills(skills); err != nil {
		emit(fmt.Sprintf("  • 技能参数校验失败: %v\n", err))
		return err
	}
	if len(skills) == 0 {
		emit("  • 任务未指定专有诊断技能，跳过技能注入。\n")
		return nil
	}
	for _, root := range []string{".agents/skills", ".claude/skills", ".opencode/skills"} {
		for _, skill := range skills {
			dir := filepath.Join(ws.WorkspaceDir, filepath.FromSlash(root), skill.ID)
			description := skill.Description
			if description == "" {
				description = skill.Name
			}
			files := map[string]string{"SKILL.md": fmt.Sprintf("---\nname: %s\ndescription: %q\n---\n\n%s", skill.ID, description, skill.Content)}
			for name, content := range skill.Files {
				files[name] = content
			}
			for name, content := range files {
				dest := filepath.Join(dir, filepath.FromSlash(name))
				if err := os.MkdirAll(filepath.Dir(dest), 0700); err != nil {
					emit(fmt.Sprintf("  • [FAIL] 创建技能目录失败 [%s]: %v\n", dest, err))
					return err
				}
				if err := os.WriteFile(dest, []byte(content), 0600); err != nil {
					emit(fmt.Sprintf("  • [FAIL] 写入技能文件失败 [%s]: %v\n", dest, err))
					return err
				}
			}
		}
	}
	for _, skill := range skills {
		skillTarget := filepath.Join(ws.WorkspaceDir, ".agents", "skills", skill.ID, "SKILL.md")
		emit(fmt.Sprintf("  • [OK] 注入共享技能: %s (%s) -> %s (正文 %d 字节, 附加文件 %d 个)\n", skill.Name, skill.ID, skillTarget, len(skill.Content), len(skill.Files)))
	}
	return nil
}
