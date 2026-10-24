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
func InstallTaskSkills(ws *TaskWorkspace, skills []model.DiagnosisSkill) error {
	if err := model.ValidateDiagnosisSkills(skills); err != nil {
		return err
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
					return err
				}
				if err := os.WriteFile(dest, []byte(content), 0600); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
