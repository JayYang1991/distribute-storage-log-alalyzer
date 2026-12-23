package model

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"
)

// SkillSource records where a shared skill was imported from or authored by for traceability.
type SkillSource struct {
	Kind       string    `json:"kind"` // manual, zip, url, runtime, distill, agent
	RuntimeID  string    `json:"runtime_id,omitempty"`
	AgentID    string    `json:"agent_id,omitempty"`
	AgentName  string    `json:"agent_name,omitempty"`
	ExecutorID string    `json:"executor_id,omitempty"`
	Path       string    `json:"path,omitempty"`
	URL        string    `json:"url,omitempty"`
	SHA256     string    `json:"sha256,omitempty"`
	SyncedAt   time.Time `json:"synced_at,omitempty"`
}

// DiagnosisSkill is shared configuration; jobs retain an immutable locked snapshot.
type DiagnosisSkill struct {
	ID            string            `json:"id"`
	Name          string            `json:"name"`
	Description   string            `json:"description"`
	Content       string            `json:"content"`
	Files         map[string]string `json:"files,omitempty"`
	Version       int               `json:"version,omitempty"`
	ContentSHA256 string            `json:"content_sha256,omitempty"`
	Status        string            `json:"status,omitempty"`        // "", "published", "draft", "deprecated"
	AlwaysApply   bool              `json:"always_apply,omitempty"`  // true: inline full SKILL.md content in system prompt
	GlobalShared  bool              `json:"global_shared,omitempty"` // true: published skill auto-available to all compatible agents
	Compatibility string            `json:"compatibility,omitempty"` // "", "all", "builtin", "remote"
	Tags          []string          `json:"tags,omitempty"`
	Components    []string          `json:"components,omitempty"`
	Keywords      []string          `json:"keywords,omitempty"`
	RequiresBins  []string          `json:"requires_bins,omitempty"`
	RequiresTools []string          `json:"requires_tools,omitempty"`
	Source        *SkillSource      `json:"source,omitempty"`
	UpdatedAt     time.Time         `json:"updated_at,omitempty"`
	UpdatedBy     string            `json:"updated_by,omitempty"`
}

// SkillRevision stores an immutable historical snapshot of a DiagnosisSkill.
type SkillRevision struct {
	SkillID       string         `json:"skill_id"`
	Version       int            `json:"version"`
	ContentSHA256 string         `json:"content_sha256"`
	Skill         DiagnosisSkill `json:"skill"`
	ChangedBy     string         `json:"changed_by,omitempty"`
	ChangeNote    string         `json:"change_note,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
}

// SkillLockEntry pins a job to an exact skill version and content hash.
type SkillLockEntry struct {
	ID            string `json:"id"`
	Version       int    `json:"version"`
	ContentSHA256 string `json:"content_sha256"`
}

// SkillTelemetry tracks usage and effectiveness metrics for a shared skill.
type SkillTelemetry struct {
	SkillID        string    `json:"skill_id"`
	InjectedCount  int64     `json:"injected_count"`
	ActivatedCount int64     `json:"activated_count"`
	SuccessCount   int64     `json:"success_count"`
	FailureCount   int64     `json:"failure_count"`
	LastUsedAt     time.Time `json:"last_used_at,omitempty"`
}

// DiscoveredRuntimeSkill contains metadata only (no full content) reported by an agent-cli runtime.
type DiscoveredRuntimeSkill struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Description   string    `json:"description,omitempty"`
	SourceRoot    string    `json:"source_root"`
	RelativePath  string    `json:"relative_path,omitempty"`
	ContentSHA256 string    `json:"content_sha256"`
	FileCount     int       `json:"file_count"`
	TotalBytes    int       `json:"total_bytes"`
	ModTime       time.Time `json:"mod_time,omitempty"`
}

// RuntimeSkillSyncRequest asks an online agent-cli node to upload one discovered local skill.
type RuntimeSkillSyncRequest struct {
	RequestID  string    `json:"request_id"`
	SkillID    string    `json:"skill_id"`
	SourceRoot string    `json:"source_root"`
	CreatedAt  time.Time `json:"created_at"`
}

// RuntimeSkillSyncResult reports the outcome of a RuntimeSkillSyncRequest.
type RuntimeSkillSyncResult struct {
	RequestID string          `json:"request_id"`
	Skill     *DiagnosisSkill `json:"skill,omitempty"`
	Error     string          `json:"error,omitempty"`
	SyncedAt  time.Time       `json:"synced_at"`
}

const (
	MaxDiagnosisSkillsCount     = 512
	MaxDiagnosisSkillTotalBytes = 8 * 1024 * 1024
	MaxDiagnosisSkillContentLen = 65536
	MaxDiagnosisSkillFileLen    = 65536
	MaxDiagnosisSkillFilesCount = 64
)

var (
	skillIDPattern   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)
	skillFilePattern = regexp.MustCompile(`^[a-zA-Z0-9_./-]+$`)
	windowsSkillName = regexp.MustCompile(`(?i)^(con|prn|aux|nul|com[0-9]|lpt[0-9])($|\.)`)
)

// NormalizeSkillStatus returns a canonical status value ("published" when empty).
func NormalizeSkillStatus(status string) string {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "", "published":
		return "published"
	case "draft":
		return "draft"
	case "deprecated":
		return "deprecated"
	default:
		return strings.ToLower(strings.TrimSpace(status))
	}
}

// NormalizeSkillCompatibility returns a canonical compatibility value ("all" when empty).
func NormalizeSkillCompatibility(compat string) string {
	switch strings.ToLower(strings.TrimSpace(compat)) {
	case "", "all":
		return "all"
	case "builtin":
		return "builtin"
	case "remote":
		return "remote"
	default:
		return strings.ToLower(strings.TrimSpace(compat))
	}
}

// IsValidSkillID reports whether id satisfies skill ID rules and Windows reserved name checks.
func IsValidSkillID(id string) bool {
	return skillIDPattern.MatchString(id) && !windowsSkillName.MatchString(id)
}

func normalizedSkillStringSlice(in []string) []string {
	if len(in) == 0 {
		return nil
	}
	out := make([]string, 0, len(in))
	seen := make(map[string]bool, len(in))
	for _, item := range in {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		out = append(out, trimmed)
	}
	sort.Strings(out)
	if len(out) == 0 {
		return nil
	}
	return out
}

// ComputeSkillSHA256 computes a deterministic SHA-256 hex digest over a skill's canonical content and metadata.
func ComputeSkillSHA256(s DiagnosisSkill) string {
	type fileEntry struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	files := make([]fileEntry, 0, len(s.Files))
	for k, v := range s.Files {
		files = append(files, fileEntry{Path: k, Content: v})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Path < files[j].Path })

	canonical := struct {
		ID            string      `json:"id"`
		Name          string      `json:"name"`
		Description   string      `json:"description"`
		Content       string      `json:"content"`
		Files         []fileEntry `json:"files,omitempty"`
		Status        string      `json:"status"`
		AlwaysApply   bool        `json:"always_apply"`
		GlobalShared  bool        `json:"global_shared,omitempty"`
		Compatibility string      `json:"compatibility"`
		Tags          []string    `json:"tags,omitempty"`
		Components    []string    `json:"components,omitempty"`
		Keywords      []string    `json:"keywords,omitempty"`
		RequiresBins  []string    `json:"requires_bins,omitempty"`
		RequiresTools []string    `json:"requires_tools,omitempty"`
	}{
		ID:            s.ID,
		Name:          s.Name,
		Description:   s.Description,
		Content:       s.Content,
		Files:         files,
		Status:        NormalizeSkillStatus(s.Status),
		AlwaysApply:   s.AlwaysApply,
		GlobalShared:  s.GlobalShared,
		Compatibility: NormalizeSkillCompatibility(s.Compatibility),
		Tags:          normalizedSkillStringSlice(s.Tags),
		Components:    normalizedSkillStringSlice(s.Components),
		Keywords:      normalizedSkillStringSlice(s.Keywords),
		RequiresBins:  normalizedSkillStringSlice(s.RequiresBins),
		RequiresTools: normalizedSkillStringSlice(s.RequiresTools),
	}
	data, _ := json.Marshal(canonical)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func validateSkillStringList(skillID, field string, items []string, maxCount, maxItemLen int) error {
	if len(items) > maxCount {
		return fmt.Errorf("skill %s field %s exceeds max count %d", skillID, field, maxCount)
	}
	for _, item := range items {
		t := strings.TrimSpace(item)
		if t == "" || len(t) > maxItemLen {
			return fmt.Errorf("skill %s field %s contains empty or oversized entry", skillID, field)
		}
	}
	return nil
}

// ValidateSingleDiagnosisSkill validates one DiagnosisSkill's identity, content, metadata, and file safety.
func ValidateSingleDiagnosisSkill(s DiagnosisSkill) error {
	if !IsValidSkillID(s.ID) {
		return fmt.Errorf("skill ID must be unique, 1..64 lowercase letters, digits or hyphens")
	}
	if strings.TrimSpace(s.Name) == "" || len(s.Name) > 100 || len(s.Description) > 1000 || strings.TrimSpace(s.Content) == "" || len(s.Content) > MaxDiagnosisSkillContentLen {
		return fmt.Errorf("skill %s requires name and SKILL.md content within size limits", s.ID)
	}
	status := NormalizeSkillStatus(s.Status)
	if status != "published" && status != "draft" && status != "deprecated" {
		return fmt.Errorf("skill %s has invalid status %q", s.ID, s.Status)
	}
	compat := NormalizeSkillCompatibility(s.Compatibility)
	if compat != "all" && compat != "builtin" && compat != "remote" {
		return fmt.Errorf("skill %s has invalid compatibility %q", s.ID, s.Compatibility)
	}
	if err := validateSkillStringList(s.ID, "tags", s.Tags, 32, 64); err != nil {
		return err
	}
	if err := validateSkillStringList(s.ID, "components", s.Components, 32, 80); err != nil {
		return err
	}
	if err := validateSkillStringList(s.ID, "keywords", s.Keywords, 64, 80); err != nil {
		return err
	}
	if err := validateSkillStringList(s.ID, "requires_bins", s.RequiresBins, 32, 64); err != nil {
		return err
	}
	if err := validateSkillStringList(s.ID, "requires_tools", s.RequiresTools, 32, 80); err != nil {
		return err
	}
	if len(s.Files) > MaxDiagnosisSkillFilesCount {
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
		if len(content) > MaxDiagnosisSkillFileLen {
			return fmt.Errorf("supporting file exceeds size limit")
		}
	}
	return nil
}

// SkillSizeBytes returns the approximate serialized payload size of a skill.
func SkillSizeBytes(s DiagnosisSkill) int {
	total := len(s.Content) + len(s.Name) + len(s.Description)
	for name, content := range s.Files {
		total += len(name) + len(content)
	}
	return total
}

func ValidateDiagnosisSkills(skills []DiagnosisSkill) error {
	seen := map[string]bool{}
	total := 0
	for _, s := range skills {
		if seen[s.ID] {
			return fmt.Errorf("skill ID must be unique, 1..64 lowercase letters, digits or hyphens")
		}
		if err := ValidateSingleDiagnosisSkill(s); err != nil {
			return err
		}
		seen[s.ID] = true
		total += SkillSizeBytes(s)
	}
	if len(skills) > MaxDiagnosisSkillsCount || total > MaxDiagnosisSkillTotalBytes {
		return fmt.Errorf("shared skills exceed configuration budget (%d skills / %d bytes)", MaxDiagnosisSkillsCount, MaxDiagnosisSkillTotalBytes)
	}
	return nil
}
