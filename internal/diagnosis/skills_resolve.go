package diagnosis

import (
	"fmt"
	"sort"
	"strings"

	"dist-log-analyzer/internal/model"
)

func skillMatchesComponent(skill model.DiagnosisSkill, component string) bool {
	comp := strings.ToLower(strings.TrimSpace(component))
	if comp == "" {
		return false
	}
	for _, c := range skill.Components {
		target := strings.ToLower(strings.TrimSpace(c))
		if target == "" {
			continue
		}
		if target == comp || target == "*" {
			return true
		}
		for _, part := range strings.Split(comp, ",") {
			if strings.TrimSpace(part) == target {
				return true
			}
		}
	}
	return false
}

func skillCompatibleWithExecutor(skill model.DiagnosisSkill, executor string) bool {
	compat := model.NormalizeSkillCompatibility(skill.Compatibility)
	exec := strings.ToLower(strings.TrimSpace(executor))
	if compat == "" || compat == "all" || exec == "" {
		return true
	}
	return compat == exec
}

// ResolveTaskSkills deterministically resolves all skills applicable to a job issue and agent.
// Order of precedence: Agent.SkillIDs -> Squad.SkillIDs -> matching Binding.SkillIDs ->
// Job.ExtraSkillIDs -> auto-routed published skills whose Components match the issue component.
func ResolveTaskSkills(j *model.DiagnosisJob, i *model.DiagnosisIssue, agent model.DiagnosisAgent) []model.DiagnosisSkill {
	if j == nil || len(j.Config.Skills) == 0 {
		return nil
	}
	byID := make(map[string]model.DiagnosisSkill, len(j.Config.Skills))
	for _, sk := range j.Config.Skills {
		byID[sk.ID] = sk
	}
	extraSet := make(map[string]bool, len(j.ExtraSkillIDs))
	for _, id := range j.ExtraSkillIDs {
		extraSet[id] = true
	}

	seen := make(map[string]bool)
	out := make([]model.DiagnosisSkill, 0)
	add := func(id string, autoRouted bool) {
		if id == "" || seen[id] {
			return
		}
		sk, ok := byID[id]
		if !ok {
			return
		}
		status := model.NormalizeSkillStatus(sk.Status)
		if status == "draft" && !strings.EqualFold(j.Owner, "admin") && !extraSet[id] {
			return
		}
		if autoRouted && status == "deprecated" {
			return
		}
		if !skillCompatibleWithExecutor(sk, agent.Executor) {
			return
		}
		seen[id] = true
		out = append(out, sk)
	}

	for _, id := range agent.SkillIDs {
		add(id, false)
	}
	if j.Squad != nil {
		for _, id := range j.Squad.SkillIDs {
			add(id, false)
		}
	}
	component := ""
	if i != nil {
		component = i.Component
	}
	if component != "" {
		for _, b := range j.Config.Bindings {
			if strings.EqualFold(strings.TrimSpace(b.Component), strings.TrimSpace(component)) {
				for _, id := range b.SkillIDs {
					add(id, false)
				}
			}
		}
	}
	for _, id := range j.ExtraSkillIDs {
		add(id, false)
	}
	if component != "" {
		autoIDs := make([]string, 0)
		for _, sk := range j.Config.Skills {
			if model.NormalizeSkillStatus(sk.Status) == "published" && skillMatchesComponent(sk, component) {
				autoIDs = append(autoIDs, sk.ID)
			}
		}
		sort.Strings(autoIDs)
		for _, id := range autoIDs {
			add(id, true)
		}
	}
	globalIDs := make([]string, 0)
	for _, sk := range j.Config.Skills {
		if model.NormalizeSkillStatus(sk.Status) == "published" && sk.GlobalShared {
			globalIDs = append(globalIDs, sk.ID)
		}
	}
	sort.Strings(globalIDs)
	for _, id := range globalIDs {
		add(id, true)
	}
	return out
}

// PrepareJobSkillSnapshot builds the job's SkillLocks map and prunes unrelated skills
// from j.Config.Skills to prevent bbolt bloat while keeping locked snapshots immutable.
func PrepareJobSkillSnapshot(j *model.DiagnosisJob) {
	if j == nil {
		return
	}
	if len(j.Config.Skills) == 0 {
		j.SkillLocks = nil
		return
	}
	byID := make(map[string]model.DiagnosisSkill, len(j.Config.Skills))
	for _, sk := range j.Config.Skills {
		if sk.Version <= 0 {
			sk.Version = 1
		}
		if sk.ContentSHA256 == "" {
			sk.ContentSHA256 = model.ComputeSkillSHA256(sk)
		}
		byID[sk.ID] = sk
	}

	referenced := make(map[string]bool)
	for _, sk := range j.Config.Skills {
		if model.NormalizeSkillStatus(sk.Status) == "published" && sk.GlobalShared {
			referenced[sk.ID] = true
		}
	}
	for _, a := range j.Config.Agents {
		for _, id := range a.SkillIDs {
			if _, ok := byID[id]; ok {
				referenced[id] = true
			}
		}
	}
	if j.Squad != nil {
		for _, id := range j.Squad.SkillIDs {
			if _, ok := byID[id]; ok {
				referenced[id] = true
			}
		}
	}
	for _, b := range j.Config.Bindings {
		for _, id := range b.SkillIDs {
			if _, ok := byID[id]; ok {
				referenced[id] = true
			}
		}
		for _, sk := range j.Config.Skills {
			if model.NormalizeSkillStatus(sk.Status) == "published" && skillMatchesComponent(sk, b.Component) {
				referenced[sk.ID] = true
			}
		}
	}
	for _, id := range j.ExtraSkillIDs {
		if _, ok := byID[id]; ok {
			referenced[id] = true
		}
	}
	for _, iss := range j.Issues {
		if iss.Component == "" {
			continue
		}
		for _, sk := range j.Config.Skills {
			if model.NormalizeSkillStatus(sk.Status) == "published" && skillMatchesComponent(sk, iss.Component) {
				referenced[sk.ID] = true
			}
		}
	}

	if len(referenced) == 0 {
		j.Config.Skills = nil
		j.SkillLocks = nil
		return
	}

	ids := make([]string, 0, len(referenced))
	for id := range referenced {
		ids = append(ids, id)
	}
	sort.Strings(ids)

	pruned := make([]model.DiagnosisSkill, 0, len(ids))
	locks := make(map[string]model.SkillLockEntry, len(ids))
	for _, id := range ids {
		sk := byID[id]
		pruned = append(pruned, sk)
		locks[id] = model.SkillLockEntry{
			ID:            sk.ID,
			Version:       sk.Version,
			ContentSHA256: sk.ContentSHA256,
		}
	}
	j.Config.Skills = pruned
	j.SkillLocks = locks
}

// ValidateSkillReferences verifies that skill IDs referenced by agents, squads, and bindings exist and are unique.
func ValidateSkillReferences(cfg model.DiagnosisConfig) error {
	skills := make(map[string]bool, len(cfg.Skills))
	for _, s := range cfg.Skills {
		skills[s.ID] = true
	}
	for _, a := range cfg.Agents {
		seen := map[string]bool{}
		for _, id := range a.SkillIDs {
			if !skills[id] || seen[id] {
				return fmt.Errorf("agent %s references missing or duplicate skill %s", a.ID, id)
			}
			seen[id] = true
		}
	}
	for _, sq := range cfg.Squads {
		seen := map[string]bool{}
		for _, id := range sq.SkillIDs {
			if !skills[id] || seen[id] {
				return fmt.Errorf("squad %s references missing or duplicate skill %s", sq.ID, id)
			}
			seen[id] = true
		}
	}
	for _, b := range cfg.Bindings {
		seen := map[string]bool{}
		for _, id := range b.SkillIDs {
			if !skills[id] || seen[id] {
				return fmt.Errorf("binding %s references missing or duplicate skill %s", b.Component, id)
			}
			seen[id] = true
		}
	}
	return nil
}
