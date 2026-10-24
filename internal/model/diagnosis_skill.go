package model

import (
	"fmt"
	"path"
	"regexp"
	"strings"
)

// DiagnosisSkill is shared configuration; jobs retain an immutable version.
type DiagnosisSkill struct {
	ID          string            `json:"id"`
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Content     string            `json:"content"`
	Files       map[string]string `json:"files,omitempty"`
}

var skillIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
var skillFilePattern = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)

func ValidateDiagnosisSkills(skills []DiagnosisSkill) error {
	seen := map[string]bool{}
	total := 0
	for _, s := range skills {
		if !skillIDPattern.MatchString(s.ID) || windowsSkillName.MatchString(s.ID) || seen[s.ID] {
			return fmt.Errorf("skill ID must be unique, 1..64 lowercase letters, digits or hyphens")
		}
		seen[s.ID] = true
		if strings.TrimSpace(s.Name) == "" || len(s.Name) > 100 || len(s.Description) > 1000 || strings.TrimSpace(s.Content) == "" || len(s.Content) > 32000 {
			return fmt.Errorf("skill %s requires name and SKILL.md content within size limits", s.ID)
		}
		total += len(s.Content) + len(s.Name) + len(s.Description)
		if len(s.Files) > 32 {
			return fmt.Errorf("skill %s has too many supporting files", s.ID)
		}
		paths := map[string]bool{"skill.md": true}
		for name := range s.Files {
			paths[strings.ToLower(name)] = true
		}
		counted := map[string]bool{}
		for name, content := range s.Files {
			lower := strings.ToLower(name)
			if counted[lower] {
				return fmt.Errorf("duplicate supporting file path %q", name)
			}
			counted[lower] = true
			for parent := path.Dir(lower); parent != "." && parent != "/"; parent = path.Dir(parent) {
				if paths[parent] {
					return fmt.Errorf("conflicting supporting file path %q", name)
				}
			}
			if !skillFilePattern.MatchString(name) || path.Clean(name) != name || strings.HasPrefix(name, "/") || strings.Contains(name, "..") || strings.EqualFold(name, "SKILL.md") || len(name) > 160 {
				return fmt.Errorf("invalid supporting file path %q", name)
			}
			for _, part := range strings.Split(name, "/") {
				if strings.HasSuffix(part, ".") || windowsSkillName.MatchString(part) {
					return fmt.Errorf("unsupported supporting file path %q", name)
				}
			}
			if len(content) > 32000 {
				return fmt.Errorf("supporting file exceeds size limit")
			}
			total += len(name) + len(content)
		}
	}
	if len(skills) > 64 || total > 96000 {
		return fmt.Errorf("shared skills exceed configuration budget (64 skills / 96000 bytes)")
	}
	return nil
}

var windowsSkillName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])($|\.)`)
