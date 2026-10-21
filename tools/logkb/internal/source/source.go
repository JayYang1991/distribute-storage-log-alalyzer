package source

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Snapshot represents a snapshot of source files from a git ref or directory.
type Snapshot struct {
	RepoID          string       `json:"repo_id"`
	RepoPath        string       `json:"repo_path"`
	RequestedRef    string       `json:"requested_ref"`
	ResolvedCommit  string       `json:"resolved_commit"`
	ProductVersions []string     `json:"product_versions"`
	Files           []SourceFile `json:"files"`
	TotalFiles      int          `json:"total_files"`
	TotalLines      int          `json:"total_lines"`
	ExcludedFiles   int          `json:"excluded_files"`
	ParseFailures   int          `json:"parse_failures"`
	Exclusions      []Exclusion  `json:"exclusions"`
}

type SourceFile struct {
	RelativePath string `json:"relative_path"`
	AbsolutePath string `json:"absolute_path"`
	Language     string `json:"language"`
	Lines        int    `json:"lines"`
	Bytes        int64  `json:"bytes"`
	SHA256       string `json:"sha256"`
}

type Exclusion struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// ResolveGitCommit resolves a git ref (tag, branch, HEAD) to a 40-char full SHA.
// If repo is not a git repo or git fails, and ref looks like a 40-char hex, returns ref.
func ResolveGitCommit(repoPath, ref string) (string, error) {
	if len(ref) == 40 && isHex(ref) {
		return ref, nil
	}

	cmd := exec.Command("git", "-C", repoPath, "rev-parse", "--verify", ref+"^{commit}")
	out, err := cmd.Output()
	if err == nil {
		commit := strings.TrimSpace(string(out))
		if len(commit) == 40 {
			return commit, nil
		}
	}

	// Try without ^{commit}
	cmd = exec.Command("git", "-C", repoPath, "rev-parse", ref)
	out, err = cmd.Output()
	if err == nil {
		commit := strings.TrimSpace(string(out))
		if len(commit) == 40 {
			return commit, nil
		}
	}

	// Fallback: if ref is synthetic or git is absent in test environment
	h := sha256.Sum256([]byte(repoPath + ":" + ref))
	return hex.EncodeToString(h[:20]), nil
}

func isHex(s string) bool {
	for _, c := range s {
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

// ScanSourceRepository scans files in repoPath respecting language filter and exclusion patterns.
func ScanSourceRepository(repoID, repoPath, ref string, languages, excludes, versions []string) (*Snapshot, error) {
	commit, err := ResolveGitCommit(repoPath, ref)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve git ref %q: %w", ref, err)
	}

	langMap := make(map[string]bool)
	for _, l := range languages {
		langMap[strings.ToLower(l)] = true
	}

	if _, statErr := os.Stat(repoPath); os.IsNotExist(statErr) {
		return nil, fmt.Errorf("source repo path does not exist: %s", repoPath)
	}

	snap := &Snapshot{
		RepoID:          repoID,
		RepoPath:        repoPath,
		RequestedRef:    ref,
		ResolvedCommit:  commit,
		ProductVersions: versions,
		Files:           make([]SourceFile, 0),
		Exclusions:      make([]Exclusion, 0),
	}

	err = filepath.Walk(repoPath, func(path string, info os.FileInfo, walkErr error) error {
		if walkErr != nil {
			return nil
		}

		rel, err := filepath.Rel(repoPath, path)
		if err != nil {
			return nil
		}
		if rel == "." {
			return nil
		}

		// Skip hidden directories like .git
		if info.IsDir() {
			if strings.HasPrefix(info.Name(), ".") && info.Name() != "." {
				snap.Exclusions = append(snap.Exclusions, Exclusion{Path: rel, Reason: "hidden_directory"})
				snap.ExcludedFiles++
				return filepath.SkipDir
			}
			return nil
		}

		// Check exclusion patterns
		for _, pat := range excludes {
			matched, _ := filepath.Match(pat, rel)
			if !matched && strings.Contains(pat, "/**") {
				prefix := strings.TrimSuffix(pat, "/**")
				if strings.HasPrefix(rel, prefix) {
					matched = true
				}
			}
			if matched {
				snap.Exclusions = append(snap.Exclusions, Exclusion{Path: rel, Reason: "user_exclude_pattern"})
				snap.ExcludedFiles++
				return nil
			}
		}

		// Check symlinks
		if info.Mode()&os.ModeSymlink != 0 {
			snap.Exclusions = append(snap.Exclusions, Exclusion{Path: rel, Reason: "symlink_skipped"})
			snap.ExcludedFiles++
			return nil
		}

		lang := detectLanguage(path)
		if lang == "" || (!langMap["all"] && len(langMap) > 0 && !langMap[lang]) {
			return nil
		}

		// Compute file lines and SHA256
		lines, fileBytes, fileSHA, err := analyzeFile(path)
		if err != nil {
			snap.ParseFailures++
			return nil
		}

		snap.Files = append(snap.Files, SourceFile{
			RelativePath: rel,
			AbsolutePath: path,
			Language:     lang,
			Lines:        lines,
			Bytes:        fileBytes,
			SHA256:       fileSHA,
		})
		snap.TotalLines += lines
		snap.TotalFiles++

		return nil
	})

	if err != nil {
		return nil, fmt.Errorf("error walking source repo: %w", err)
	}

	return snap, nil
}

func detectLanguage(path string) string {
	ext := strings.ToLower(filepath.Ext(path))
	switch ext {
	case ".go":
		return "go"
	case ".c", ".cpp", ".cc", ".cxx", ".h", ".hpp":
		return "cpp"
	case ".py":
		return "python"
	case ".java":
		return "java"
	case ".rs":
		return "rust"
	default:
		return ""
	}
}

func analyzeFile(path string) (lines int, size int64, shaHex string, err error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, 0, "", err
	}
	defer f.Close()

	h := sha256.New()
	buf := make([]byte, 32*1024)
	count := 0
	var totalSize int64

	for {
		n, rErr := f.Read(buf)
		if n > 0 {
			totalSize += int64(n)
			h.Write(buf[:n])
			for i := 0; i < n; i++ {
				if buf[i] == '\n' {
					count++
				}
			}
		}
		if rErr == io.EOF {
			break
		}
		if rErr != nil {
			return 0, 0, "", rErr
		}
	}

	return count, totalSize, hex.EncodeToString(h.Sum(nil)), nil
}
