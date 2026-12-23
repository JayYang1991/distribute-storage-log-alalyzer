package diagnosisclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"dist-log-analyzer/internal/model"
)

const maxDiscoveredRuntimeSkills = 128

// DefaultLocalSkillRoots returns the standard user-level skill discovery directories.
func DefaultLocalSkillRoots() []string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	return []string{
		filepath.Join(home, ".claude", "skills"),
		filepath.Join(home, ".agents", "skills"),
		filepath.Join(home, ".opencode", "skills"),
		filepath.Join(home, ".gemini", "skills"),
		filepath.Join(home, ".cursor", "skills"),
	}
}

func parseLocalSkillYAMLVal(raw string) string {
	val := strings.TrimSpace(raw)
	if len(val) >= 2 && val[0] == '"' && val[len(val)-1] == '"' {
		var s string
		if json.Unmarshal([]byte(val), &s) == nil {
			return s
		}
		return val[1 : len(val)-1]
	}
	if len(val) >= 2 && val[0] == '\'' && val[len(val)-1] == '\'' {
		return val[1 : len(val)-1]
	}
	return val
}

func parseLocalSkillFrontmatter(raw string) (meta map[string]string, body string) {
	meta = make(map[string]string)
	trimmed := strings.TrimPrefix(raw, "\xef\xbb\xbf")
	rest := ""
	switch {
	case strings.HasPrefix(trimmed, "---\n"):
		rest = trimmed[len("---\n"):]
	case strings.HasPrefix(trimmed, "---\r\n"):
		rest = trimmed[len("---\r\n"):]
	default:
		return meta, raw
	}
	lines := strings.Split(strings.ReplaceAll(rest, "\r\n", "\n"), "\n")
	endIdx := -1
	for i, line := range lines {
		if strings.TrimSpace(line) == "---" {
			endIdx = i
			break
		}
		if colon := strings.IndexByte(line, ':'); colon > 0 {
			k := strings.ToLower(strings.TrimSpace(line[:colon]))
			v := strings.TrimSpace(line[colon+1:])
			meta[k] = v
		}
	}
	if endIdx < 0 {
		return map[string]string{}, raw
	}
	return meta, strings.TrimLeft(strings.Join(lines[endIdx+1:], "\n"), "\r\n")
}

func parseLocalSkillList(raw string) []string {
	val := strings.TrimSpace(raw)
	if val == "" {
		return nil
	}
	if strings.HasPrefix(val, "[") && strings.HasSuffix(val, "]") {
		var arr []string
		if json.Unmarshal([]byte(val), &arr) == nil {
			return arr
		}
		val = strings.TrimSpace(val[1 : len(val)-1])
	}
	parts := strings.Split(val, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if s := parseLocalSkillYAMLVal(p); s != "" {
			out = append(out, s)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func readLocalSkillDir(sourceRoot, skillID string) (*model.DiagnosisSkill, int, int, error) {
	if !model.IsValidSkillID(skillID) {
		return nil, 0, 0, fmt.Errorf("invalid skill ID %q", skillID)
	}
	cleanRoot := filepath.Clean(sourceRoot)
	skillDir := filepath.Join(cleanRoot, skillID)
	dirInfo, err := os.Lstat(skillDir)
	if err != nil {
		return nil, 0, 0, err
	}
	if dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir() {
		return nil, 0, 0, errors.New("skill directory must be a regular directory (symlinks rejected)")
	}
	skillMDPath := filepath.Join(skillDir, "SKILL.md")
	mdInfo, err := os.Lstat(skillMDPath)
	if err != nil || mdInfo.Mode()&os.ModeSymlink != 0 || !mdInfo.Mode().IsRegular() {
		return nil, 0, 0, errors.New("SKILL.md must exist as a regular file")
	}
	if mdInfo.Size() > model.MaxDiagnosisSkillContentLen {
		return nil, 0, 0, errors.New("SKILL.md exceeds size limit")
	}
	mdBytes, err := os.ReadFile(skillMDPath)
	if err != nil || !utf8.Valid(mdBytes) || bytes.IndexByte(mdBytes, 0) >= 0 {
		return nil, 0, 0, errors.New("SKILL.md must be valid UTF-8 text")
	}

	meta, body := parseLocalSkillFrontmatter(string(mdBytes))
	files := make(map[string]string)
	fileCount := 1
	totalBytes := len(mdBytes)

	walkErr := filepath.WalkDir(skillDir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p == skillDir {
			return nil
		}
		info, lerr := os.Lstat(p)
		if lerr != nil {
			return nil
		}
		if info.Mode()&os.ModeSymlink != 0 {
			if info.IsDir() {
				return filepath.SkipDir
			}
			return errors.New("symlinks are not allowed inside skill directory")
		}
		if info.IsDir() {
			return nil
		}
		rel, rerr := filepath.Rel(skillDir, p)
		if rerr != nil || strings.HasPrefix(rel, "..") {
			return errors.New("skill file path escapes directory")
		}
		slashRel := filepath.ToSlash(rel)
		if strings.EqualFold(slashRel, "SKILL.md") {
			return nil
		}
		if len(files) >= model.MaxDiagnosisSkillFilesCount {
			return nil
		}
		if !info.Mode().IsRegular() || info.Size() > model.MaxDiagnosisSkillFileLen {
			return nil
		}
		data, rerr := os.ReadFile(p)
		if rerr != nil || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
			return nil
		}
		files[slashRel] = string(data)
		fileCount++
		totalBytes += len(data)
		return nil
	})
	if walkErr != nil {
		return nil, 0, 0, walkErr
	}

	name := parseLocalSkillYAMLVal(meta["display_name"])
	if name == "" {
		name = parseLocalSkillYAMLVal(meta["name"])
	}
	if name == "" {
		name = skillID
	}
	if len(name) > 100 {
		name = name[:100]
	}
	desc := parseLocalSkillYAMLVal(meta["description"])
	if len(desc) > 1000 {
		desc = desc[:1000]
	}

	sk := model.DiagnosisSkill{
		ID:            skillID,
		Name:          name,
		Description:   desc,
		Content:       body,
		Files:         files,
		Status:        parseLocalSkillYAMLVal(meta["status"]),
		Compatibility: parseLocalSkillYAMLVal(meta["compatibility"]),
		AlwaysApply:   strings.EqualFold(parseLocalSkillYAMLVal(meta["always_apply"]), "true"),
		GlobalShared:  strings.EqualFold(parseLocalSkillYAMLVal(meta["global_shared"]), "true"),
		Tags:          parseLocalSkillList(meta["tags"]),
		Components:    parseLocalSkillList(meta["components"]),
		Keywords:      parseLocalSkillList(meta["keywords"]),
		RequiresBins:  parseLocalSkillList(meta["requires_bins"]),
		RequiresTools: parseLocalSkillList(meta["requires_tools"]),
	}
	if len(sk.Files) == 0 {
		sk.Files = nil
	}
	sk.ContentSHA256 = model.ComputeSkillSHA256(sk)
	sk.Source = &model.SkillSource{
		Kind:   "runtime",
		Path:   skillDir,
		SHA256: sk.ContentSHA256,
	}
	if err := model.ValidateSingleDiagnosisSkill(sk); err != nil {
		return nil, 0, 0, err
	}
	return &sk, fileCount, totalBytes, nil
}

// ScanLocalRuntimeSkills scans local skill directories and returns metadata only (no full content).
func ScanLocalRuntimeSkills(roots ...string) []model.DiscoveredRuntimeSkill {
	if len(roots) == 0 {
		roots = DefaultLocalSkillRoots()
	}
	out := make([]model.DiscoveredRuntimeSkill, 0)
	seen := make(map[string]bool)
	for _, root := range roots {
		cleanRoot := filepath.Clean(strings.TrimSpace(root))
		if cleanRoot == "" || cleanRoot == "." {
			continue
		}
		entries, err := os.ReadDir(cleanRoot)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if len(out) >= maxDiscoveredRuntimeSkills {
				break
			}
			id := entry.Name()
			if !model.IsValidSkillID(id) {
				continue
			}
			key := cleanRoot + "\x00" + id
			if seen[key] {
				continue
			}
			sk, fileCount, totalBytes, err := readLocalSkillDir(cleanRoot, id)
			if err != nil || sk == nil {
				continue
			}
			info, _ := os.Lstat(filepath.Join(cleanRoot, id, "SKILL.md"))
			item := model.DiscoveredRuntimeSkill{
				ID:            sk.ID,
				Name:          sk.Name,
				Description:   sk.Description,
				SourceRoot:    cleanRoot,
				RelativePath:  id,
				ContentSHA256: sk.ContentSHA256,
				FileCount:     fileCount,
				TotalBytes:    totalBytes,
			}
			if info != nil {
				item.ModTime = info.ModTime().UTC()
			}
			seen[key] = true
			out = append(out, item)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].SourceRoot < out[j].SourceRoot
	})
	return out
}

// LoadLocalRuntimeSkill loads and validates one skill from an explicitly allowed local skill root.
func LoadLocalRuntimeSkill(allowedRoots []string, sourceRoot, skillID string) (*model.DiagnosisSkill, error) {
	if len(allowedRoots) == 0 {
		allowedRoots = DefaultLocalSkillRoots()
	}
	cleanTarget := filepath.Clean(strings.TrimSpace(sourceRoot))
	permitted := false
	for _, r := range allowedRoots {
		if filepath.Clean(strings.TrimSpace(r)) == cleanTarget {
			permitted = true
			break
		}
	}
	if !permitted {
		return nil, fmt.Errorf("source root %q is not in allowed local skill directories", sourceRoot)
	}
	sk, _, _, err := readLocalSkillDir(cleanTarget, skillID)
	return sk, err
}

func (c *Client) processSkillSyncRequest(ctx context.Context, req *model.RuntimeSkillSyncRequest) {
	if req == nil || req.RequestID == "" {
		return
	}
	report := model.RuntimeSkillSyncResult{
		RequestID: req.RequestID,
		SyncedAt:  time.Now().UTC(),
	}
	sk, err := LoadLocalRuntimeSkill(c.LocalSkillRoots, req.SourceRoot, req.SkillID)
	if err != nil {
		report.Error = err.Error()
	} else {
		report.Skill = sk
	}
	reportCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_ = c.call(reportCtx, "skill-sync-report", report, nil)
}
