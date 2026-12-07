package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

const (
	maxVersionScanBytes       = 256 * 1024
	versionScanOverlapBytes   = 1024
	maxVersionStringBytes     = 160
	defaultVersionTimeoutSecs = 15
	maxVersionTimeoutSecs     = 60
)

// MatchVersionFilePattern checks if a relative archive file path matches a comma-separated
// list of globs or regex patterns.
func MatchVersionFilePattern(relPath, pattern string) bool {
	relSlash := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(relPath)), "./")
	base := filepath.Base(relSlash)
	for _, raw := range strings.Split(pattern, ",") {
		p := strings.TrimSpace(raw)
		if p == "" {
			continue
		}
		// Treat explicit regex patterns (regex: prefix, anchored, or with regex flags/escapes) as regex.
		if strings.HasPrefix(p, "regex:") {
			expr := strings.TrimSpace(strings.TrimPrefix(p, "regex:"))
			if re, err := regexp.Compile(expr); err == nil {
				if re.MatchString(relSlash) || re.MatchString(base) {
					return true
				}
			}
			continue
		}
		if strings.HasPrefix(p, "(?") || strings.HasPrefix(p, "^") || strings.Contains(p, ".*") || strings.Contains(p, `\`) {
			if re, err := regexp.Compile(p); err == nil {
				if re.MatchString(relSlash) || re.MatchString(base) {
					return true
				}
			}
			continue
		}
		pSlash := strings.TrimPrefix(filepath.ToSlash(p), "./")
		if strings.HasPrefix(pSlash, "**/") {
			sub := strings.TrimPrefix(pSlash, "**/")
			if ok, _ := filepath.Match(sub, base); ok {
				return true
			}
			if ok, _ := filepath.Match(sub, relSlash); ok {
				return true
			}
			if strings.HasSuffix(relSlash, "/"+sub) || relSlash == sub {
				return true
			}
			continue
		}
		if strings.Contains(pSlash, "/") {
			if ok, _ := filepath.Match(pSlash, relSlash); ok {
				return true
			}
		} else {
			if ok, _ := filepath.Match(pSlash, base); ok {
				return true
			}
			if ok, _ := filepath.Match(pSlash, relSlash); ok {
				return true
			}
		}
	}
	return false
}

// ValidateVersionRule validates a software version rule's configuration and script safety.
func ValidateVersionRule(rule *model.SoftwareVersionRule) error {
	if rule == nil {
		return errors.New("版本识别规则不能为空")
	}
	rule.Name = strings.TrimSpace(rule.Name)
	rule.Software = strings.TrimSpace(rule.Software)
	rule.FilePattern = strings.TrimSpace(rule.FilePattern)
	rule.ParserMode = strings.ToLower(strings.TrimSpace(rule.ParserMode))
	if rule.ParserMode == "" {
		if strings.TrimSpace(rule.ScriptContent) != "" {
			rule.ParserMode = "script"
		} else {
			rule.ParserMode = "regex"
		}
	}
	if rule.Name == "" {
		return errors.New("规则名称不能为空")
	}
	if rule.Software == "" {
		return errors.New("服务名称不能为空")
	}
	if rule.FilePattern == "" {
		return errors.New("需要解析的日志匹配模式不能为空")
	}
	switch rule.ParserMode {
	case "regex":
		rule.RegexPattern = strings.TrimSpace(rule.RegexPattern)
		if rule.RegexPattern == "" {
			return errors.New("正则提取模式必须填写正则表达式")
		}
		if _, err := regexp.Compile(rule.RegexPattern); err != nil {
			return fmt.Errorf("正则表达式语法无效: %w", err)
		}
	case "script":
		if strings.TrimSpace(rule.ScriptContent) == "" {
			return errors.New("自定义脚本模式必须填写脚本内容")
		}
		if err := ValidateExtractScriptContent(rule.ScriptContent); err != nil {
			return err
		}
		if strings.TrimSpace(rule.Interpreter) == "" {
			rule.Interpreter = "/bin/bash"
		}
	default:
		return fmt.Errorf("不支持的解析方式 %q (仅支持 regex 或 script)", rule.ParserMode)
	}
	return nil
}

func formatDetectedVersion(software, rawVer string) string {
	v := strings.TrimSpace(rawVer)
	v = strings.Trim(v, "\r\n\t\"'")
	if idx := strings.IndexAny(v, "\r\n"); idx >= 0 {
		v = strings.TrimSpace(v[:idx])
	}
	if len(v) > maxVersionStringBytes {
		v = v[:maxVersionStringBytes]
	}
	if v == "" {
		return ""
	}
	if software != "" && !strings.HasPrefix(strings.ToLower(v), strings.ToLower(software)) {
		return software + " " + v
	}
	return v
}

func extractVersionWithRegex(re *regexp.Regexp, content string) string {
	matches := re.FindAllStringSubmatch(content, -1)
	if len(matches) == 0 {
		return ""
	}
	m := matches[len(matches)-1]
	if len(m) > 1 && strings.TrimSpace(m[1]) != "" {
		return strings.TrimSpace(m[1])
	}
	return strings.TrimSpace(m[0])
}

func extractVersionWithRegexBackwards(ctx context.Context, re *regexp.Regexp, filePath string, fileSize int64) string {
	if fileSize <= 0 {
		return ""
	}
	fh, err := os.Open(filePath)
	if err != nil {
		return ""
	}
	defer fh.Close()

	if fileSize <= maxVersionScanBytes {
		buf, rErr := io.ReadAll(io.LimitReader(fh, maxVersionScanBytes))
		if rErr != nil {
			return ""
		}
		return extractVersionWithRegex(re, string(buf))
	}

	buf := make([]byte, maxVersionScanBytes)
	end := fileSize
	for end > 0 {
		if ctx != nil && ctx.Err() != nil {
			break
		}
		start := end - maxVersionScanBytes
		if start < 0 {
			start = 0
		}
		chunkLen := int(end - start)
		n, rErr := fh.ReadAt(buf[:chunkLen], start)
		if rErr != nil && rErr != io.EOF {
			return ""
		}
		if n > 0 {
			if ver := extractVersionWithRegex(re, string(buf[:n])); ver != "" {
				return ver
			}
		}
		if start == 0 {
			break
		}
		end = start + versionScanOverlapBytes
	}
	return ""
}

func runVersionParserScript(ctx context.Context, rule *model.SoftwareVersionRule, targetFile, extractDir string) (string, error) {
	if err := ValidateExtractScriptContent(rule.ScriptContent); err != nil {
		return "", err
	}
	interp := strings.TrimSpace(rule.Interpreter)
	if interp == "" {
		interp = "/bin/bash"
	}
	timeoutSec := rule.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = defaultVersionTimeoutSecs
	}
	if timeoutSec > maxVersionTimeoutSecs {
		timeoutSec = maxVersionTimeoutSecs
	}
	runCtx, cancel := context.WithTimeout(ctx, time.Duration(timeoutSec)*time.Second)
	defer cancel()

	tmpFile, err := os.CreateTemp("", "version-parser-*")
	if err != nil {
		return "", err
	}
	scriptPath := tmpFile.Name()
	defer os.Remove(scriptPath)

	normalized := strings.ReplaceAll(rule.ScriptContent, "\r\n", "\n")
	if _, err := tmpFile.WriteString(normalized); err != nil {
		tmpFile.Close()
		return "", err
	}
	if err := tmpFile.Chmod(0700); err != nil {
		tmpFile.Close()
		return "", err
	}
	tmpFile.Close()

	cmd := exec.CommandContext(runCtx, interp, scriptPath, targetFile)
	if extractDir != "" {
		cmd.Dir = extractDir
	}
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"LANG=C.UTF-8",
		"TARGET_FILE=" + targetFile,
		"EXTRACT_DIR=" + extractDir,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("script failed: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}
	for _, line := range strings.Split(stdout.String(), "\n") {
		line = strings.TrimSpace(line)
		if line != "" {
			return line, nil
		}
	}
	return "", nil
}

// FilterVersionRulesByService returns only rules bound to the given service name (case-insensitive).
func FilterVersionRulesByService(rules []*model.SoftwareVersionRule, serviceName string) []*model.SoftwareVersionRule {
	target := strings.TrimSpace(serviceName)
	if target == "" || len(rules) == 0 {
		return nil
	}
	filtered := make([]*model.SoftwareVersionRule, 0, len(rules))
	for _, r := range rules {
		if r == nil {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(r.Software), target) {
			filtered = append(filtered, r)
		}
	}
	return filtered
}

// IdentifyArchiveVersionsForService scans extracted files using enabled SoftwareVersionRules
// that match the archive's detected service name, ordered by priority descending.
func IdentifyArchiveVersionsForService(ctx context.Context, extractDir string, files []*model.LogFileItem, rules []*model.SoftwareVersionRule, serviceName string) (string, []model.DetectedSoftwareVersion) {
	return IdentifyArchiveVersions(ctx, extractDir, files, FilterVersionRulesByService(rules, serviceName))
}

// IdentifyArchiveVersions scans extracted files using enabled SoftwareVersionRules
// ordered by priority descending and returns the primary version plus detailed matches.
func IdentifyArchiveVersions(ctx context.Context, extractDir string, files []*model.LogFileItem, rules []*model.SoftwareVersionRule) (string, []model.DetectedSoftwareVersion) {
	if extractDir == "" || len(files) == 0 || len(rules) == 0 {
		return "", nil
	}
	enabled := make([]*model.SoftwareVersionRule, 0, len(rules))
	for _, r := range rules {
		if r != nil && r.Enabled {
			enabled = append(enabled, r)
		}
	}
	if len(enabled) == 0 {
		return "", nil
	}
	sort.Slice(enabled, func(i, j int) bool {
		if enabled[i].Priority != enabled[j].Priority {
			return enabled[i].Priority > enabled[j].Priority
		}
		return enabled[i].CreatedAt.Before(enabled[j].CreatedAt)
	})

	var (
		primary  string
		detected []model.DetectedSoftwareVersion
		seenKey  = map[string]bool{}
	)

	for _, rule := range enabled {
		if ctx.Err() != nil {
			break
		}
		var re *regexp.Regexp
		if rule.ParserMode == "" || rule.ParserMode == "regex" {
			var err error
			re, err = regexp.Compile(rule.RegexPattern)
			if err != nil {
				continue
			}
		}
		for _, f := range files {
			if ctx.Err() != nil {
				break
			}
			if f == nil || f.IsDirectory || f.RelativePath == "" {
				continue
			}
			if !MatchVersionFilePattern(f.RelativePath, rule.FilePattern) {
				continue
			}
			fullPath := filepath.Join(extractDir, filepath.FromSlash(f.RelativePath))
			info, err := os.Stat(fullPath)
			if err != nil || info.IsDir() {
				continue
			}

			var rawVer string
			if rule.ParserMode == "script" {
				v, sErr := runVersionParserScript(ctx, rule, fullPath, extractDir)
				if sErr != nil {
					continue
				}
				rawVer = v
			} else {
				rawVer = extractVersionWithRegexBackwards(ctx, re, fullPath, info.Size())
			}

			formatted := formatDetectedVersion(rule.Software, rawVer)
			if formatted == "" {
				continue
			}
			dedupKey := rule.ID + "::" + formatted
			if seenKey[dedupKey] {
				continue
			}
			seenKey[dedupKey] = true
			if primary == "" {
				primary = formatted
			}
			detected = append(detected, model.DetectedSoftwareVersion{
				RuleID:   rule.ID,
				RuleName: rule.Name,
				Software: rule.Software,
				Version:  formatted,
				File:     f.RelativePath,
				Source:   "auto",
			})
			break
		}
	}
	return primary, detected
}

// TestVersionRule tests a version rule against a sample relative path and sample log content.
func TestVersionRule(ctx context.Context, rule *model.SoftwareVersionRule, samplePath, sampleContent string) (bool, string, error) {
	if err := ValidateVersionRule(rule); err != nil {
		return false, "", err
	}
	if samplePath != "" && !MatchVersionFilePattern(samplePath, rule.FilePattern) {
		return false, "", nil
	}
	if rule.ParserMode == "script" {
		tmpDir, err := os.MkdirTemp("", "version-rule-test-*")
		if err != nil {
			return false, "", err
		}
		defer os.RemoveAll(tmpDir)
		target := filepath.Join(tmpDir, "sample.log")
		if samplePath != "" {
			target = filepath.Join(tmpDir, filepath.Base(samplePath))
		}
		if err := os.WriteFile(target, []byte(sampleContent), 0600); err != nil {
			return false, "", err
		}
		rawVer, err := runVersionParserScript(ctx, rule, target, tmpDir)
		if err != nil {
			return true, "", err
		}
		return true, formatDetectedVersion(rule.Software, rawVer), nil
	}
	re, err := regexp.Compile(rule.RegexPattern)
	if err != nil {
		return false, "", err
	}
	rawVer := extractVersionWithRegex(re, sampleContent)
	return true, formatDetectedVersion(rule.Software, rawVer), nil
}
