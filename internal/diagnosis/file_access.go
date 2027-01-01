package diagnosis

import (
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"unicode"

	"dist-log-analyzer/internal/model"
)

var (
	patternCacheMu sync.RWMutex
	patternCache   = make(map[string]*regexp.Regexp)
)

// CommonLogPresets provides explicit relative glob patterns for common system logs and configs.
var CommonLogPresets = []string{
	"**/messages",
	"**/messages.*",
	"**/messages-*",
	"**/syslog",
	"**/syslog.*",
	"**/syslog-*",
	"**/dmesg",
	"**/dmesg.*",
	"**/*.conf",
	"**/*.cfg",
	"**/*.ini",
}

// ValidateFilePattern validates that pattern meets the bounded relative glob grammar.
func ValidateFilePattern(pattern string) error {
	trimmed := strings.TrimSpace(pattern)
	if trimmed == "" {
		return errors.New("pattern cannot be empty")
	}
	if trimmed != pattern {
		return errors.New("pattern must not contain leading or trailing whitespace")
	}
	if len(pattern) > 256 {
		return errors.New("pattern length exceeds 256 bytes")
	}
	if strings.HasPrefix(pattern, "/") {
		return errors.New("pattern must be an archive-relative path; absolute paths are not allowed")
	}
	if strings.HasSuffix(pattern, "/") {
		return errors.New("pattern must not end with a trailing slash; use /** to match subtree")
	}
	if strings.Contains(pattern, "\\") {
		return errors.New("backslashes are not allowed; use forward slash /")
	}
	if strings.Contains(pattern, ":") {
		return errors.New("colons or drive letters are not allowed")
	}

	for _, r := range pattern {
		if unicode.IsControl(r) {
			return errors.New("control characters are not allowed")
		}
		// Allow alphanumeric, standard path and wildcard chars
		switch {
		case (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9'):
		case r == '-' || r == '_' || r == '.' || r == '+' || r == '@' || r == '/' || r == '*' || r == '?':
		default:
			return fmt.Errorf("unsupported character %q in pattern", r)
		}
	}

	segments := strings.Split(pattern, "/")
	starCountTotal := 0
	doubleStarCount := 0

	for i, seg := range segments {
		if seg == "" {
			return errors.New("empty path segment or double slash is not allowed")
		}
		if seg == "." || seg == ".." {
			return errors.New("relative traversal segment . or .. is not allowed")
		}

		starCount := strings.Count(seg, "*")
		qCount := strings.Count(seg, "?")
		if qCount > 5 {
			return errors.New("too many ? wildcards in a single segment (limit 5)")
		}

		if strings.Contains(seg, "**") {
			if seg != "**" {
				return errors.New("invalid wildcard in segment; ** must occupy the entire segment")
			}
			doubleStarCount++
			if i > 0 && segments[i-1] == "**" {
				return errors.New("consecutive ** segments are not allowed")
			}
		} else if starCount > 3 {
			return errors.New("too many * wildcards in a single segment (limit 3)")
		} else if starCount == 1 {
			starCountTotal++
		}
	}

	if doubleStarCount > 3 {
		return errors.New("too many ** segments (maximum 3 allowed)")
	}

	return nil
}

// CompileFilePattern compiles a validated relative glob pattern into an anchored RE2 regular expression.
func CompileFilePattern(pattern string) (*regexp.Regexp, error) {
	if err := ValidateFilePattern(pattern); err != nil {
		return nil, err
	}

	patternCacheMu.RLock()
	re, ok := patternCache[pattern]
	patternCacheMu.RUnlock()
	if ok {
		return re, nil
	}

	segments := strings.Split(pattern, "/")
	var b strings.Builder
	b.WriteString("^")
	n := len(segments)

	if n == 1 && segments[0] == "**" {
		b.WriteString(".*$")
	} else {
		for i, seg := range segments {
			if seg == "**" {
				if i == 0 {
					b.WriteString("(?:.*/)?")
				} else if i == n-1 {
					b.WriteString("(?:/.*)?")
				} else {
					b.WriteString("/(?:.*/)?")
				}
			} else {
				if i > 0 && segments[i-1] != "**" {
					b.WriteString("/")
				}
				for _, r := range seg {
					switch r {
					case '*':
						b.WriteString("[^/]*")
					case '?':
						b.WriteString("[^/]")
					default:
						b.WriteString(regexp.QuoteMeta(string(r)))
					}
				}
			}
		}
		b.WriteString("$")
	}

	compiled, err := regexp.Compile(b.String())
	if err != nil {
		return nil, fmt.Errorf("failed to compile pattern regex: %w", err)
	}

	patternCacheMu.Lock()
	if len(patternCache) < 2000 {
		patternCache[pattern] = compiled
	}
	patternCacheMu.Unlock()

	return compiled, nil
}

// MatchFilePattern returns true if relPath matches pattern.
func MatchFilePattern(pattern, relPath string) bool {
	re, err := CompileFilePattern(pattern)
	if err != nil {
		return false
	}
	clean := filepath.ToSlash(filepath.Clean(relPath))
	clean = strings.TrimPrefix(clean, "./")
	return re.MatchString(clean)
}

// IsBaseSecurityAllowed checks baseline security constraints that no rule may override.
func IsBaseSecurityAllowed(path string) bool {
	if path == "" || filepath.IsAbs(path) || strings.HasPrefix(path, "/") || strings.Contains(path, "\\") || strings.Contains(path, "..") || model.IsInternalIndexFile(path) {
		return false
	}
	p := strings.ToLower(filepath.ToSlash(path))
	ext := filepath.Ext(p)
	for _, part := range strings.Split(p, "/") {
		if strings.HasPrefix(part, ".") {
			return false
		}
	}
	if ext == ".secret" || ext == ".key" || ext == ".pem" || strings.Contains(p, "hidden/") || strings.Contains(p, "private") {
		return false
	}
	return true
}

// MatchLegacyComponentFile matches files under the backward-compatible legacy logic.
func MatchLegacyComponentFile(component, relPath string) bool {
	p := strings.ToLower(filepath.ToSlash(relPath))
	if component == "" || component == "General" {
		return true
	}
	comp := strings.ToLower(component)
	if strings.Contains(filepath.Base(p), comp) || strings.Contains(p, comp) {
		return true
	}
	base := filepath.Base(p)
	ext := filepath.Ext(p)
	return base == "messages" || base == "syslog" || base == "dmesg" ||
		strings.HasPrefix(base, "messages.") || strings.HasPrefix(base, "syslog.") ||
		ext == ".conf" || ext == ".cfg" || ext == ".ini"
}

// MatchComponentFileAccess evaluates file access for a component binding.
func MatchComponentFileAccess(component string, access *model.ComponentFileAccess, relPath string) (bool, string) {
	relPath = filepath.ToSlash(filepath.Clean(relPath))
	relPath = strings.TrimPrefix(relPath, "./")
	if !IsBaseSecurityAllowed(relPath) {
		return false, "base_security_violation"
	}
	if model.IsChatContextPath(relPath) {
		return true, "chat_context_shared"
	}

	if access == nil || access.Mode == "legacy" {
		if MatchLegacyComponentFile(component, relPath) {
			return true, "legacy_match"
		}
		return false, "legacy_unmatched"
	}

	// Mode is custom
	if len(access.Include) == 0 {
		return false, "custom_empty_include"
	}

	// Exclude has priority
	for _, pat := range access.Exclude {
		if MatchFilePattern(pat, relPath) {
			return false, "matched_exclude: " + pat
		}
	}

	// Include must match
	for _, pat := range access.Include {
		if MatchFilePattern(pat, relPath) {
			return true, "matched_include: " + pat
		}
	}

	return false, "no_include_match"
}

// FindComponentBinding finds the DiagnosisBinding for a given component name.
func FindComponentBinding(cfg model.DiagnosisConfig, comp string) *model.DiagnosisBinding {
	for i := range cfg.Bindings {
		if cfg.Bindings[i].Component == comp {
			return &cfg.Bindings[i]
		}
	}
	return nil
}

// ParticipatingComponents returns the names of all components participating in the job.
func ParticipatingComponents(j *model.DiagnosisJob) []string {
	seen := map[string]bool{}
	var list []string
	for _, issue := range j.Issues {
		if issue.Kind == "component" && issue.Component != "" && !seen[issue.Component] {
			seen[issue.Component] = true
			list = append(list, issue.Component)
		}
	}
	return list
}

// IsFileAllowedForIssue determines whether a file path is permitted for a specific issue.
func IsFileAllowedForIssue(j *model.DiagnosisJob, issue *model.DiagnosisIssue, relPath string) bool {
	if j == nil || issue == nil {
		return false
	}
	relPath = filepath.ToSlash(filepath.Clean(relPath))
	relPath = strings.TrimPrefix(relPath, "./")
	if !IsBaseSecurityAllowed(relPath) {
		return false
	}

	if j.Kind == "squad" {
		for _, binding := range SquadArchiveBindings(j, issue) {
			if allowed, _ := MatchComponentFileAccess(binding.Component, binding.FileAccess, relPath); allowed {
				return true
			}
		}
		return false
	}

	if issue.Kind == "synthesis" {
		// SRE uses the union of files allowed by all participating components in the job.
		participating := ParticipatingComponents(j)
		if len(participating) == 0 {
			return false
		}
		for _, comp := range participating {
			binding := FindComponentBinding(j.Config, comp)
			var access *model.ComponentFileAccess
			if binding != nil {
				access = binding.FileAccess
			}
			if ok, _ := MatchComponentFileAccess(comp, access, relPath); ok {
				return true
			}
		}
		return false
	}

	targetComp := issue.Component
	if targetComp == "" {
		participating := ParticipatingComponents(j)
		if len(participating) > 0 {
			for _, comp := range participating {
				binding := FindComponentBinding(j.Config, comp)
				var access *model.ComponentFileAccess
				if binding != nil {
					access = binding.FileAccess
				}
				if ok, _ := MatchComponentFileAccess(comp, access, relPath); ok {
					return true
				}
			}
		}
		ok, _ := MatchComponentFileAccess("General", nil, relPath)
		return ok
	}

	binding := FindComponentBinding(j.Config, targetComp)
	var access *model.ComponentFileAccess
	if binding != nil {
		access = binding.FileAccess
	} else if len(j.Config.Bindings) == 0 {
		ok, _ := MatchComponentFileAccess(targetComp, nil, relPath)
		return ok
	} else {
		return false
	}

	ok, _ := MatchComponentFileAccess(targetComp, access, relPath)
	return ok
}

// ValidateComponentFileAccess validates the ComponentFileAccess configuration.
func ValidateComponentFileAccess(access *model.ComponentFileAccess) error {
	if access == nil {
		return nil
	}
	if access.Mode == "" {
		access.Mode = "custom"
	}
	if access.Mode != "legacy" && access.Mode != "custom" {
		return errors.New("mode must be 'legacy' or 'custom'")
	}
	if access.Mode == "custom" {
		if len(access.Include) > 50 {
			return errors.New("include rules limit 50")
		}
		if len(access.Exclude) > 50 {
			return errors.New("exclude rules limit 50")
		}
		for _, pat := range access.Include {
			if err := ValidateFilePattern(pat); err != nil {
				return fmt.Errorf("invalid include pattern %q: %w", pat, err)
			}
		}
		for _, pat := range access.Exclude {
			if err := ValidateFilePattern(pat); err != nil {
				return fmt.Errorf("invalid exclude pattern %q: %w", pat, err)
			}
		}
	}
	return nil
}
