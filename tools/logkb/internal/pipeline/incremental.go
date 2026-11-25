package pipeline

import (
	"crypto/sha256"
	"encoding/hex"
	"path/filepath"
	"strings"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/extract"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/source"
)

type FileDiffStatus string

const (
	DiffAdded     FileDiffStatus = "added"
	DiffModified  FileDiffStatus = "modified"
	DiffDeleted   FileDiffStatus = "deleted"
	DiffUnchanged FileDiffStatus = "unchanged"
)

type InvalidationPlan struct {
	InvalidatedSites []string `json:"invalidated_sites"`
	ReusedSites      []string `json:"reused_sites"`
	DeletedSites     []string `json:"deleted_sites,omitempty"`
	TotalSites       int      `json:"total_sites"`
}

// ComputeSiteInvalidationPlan compares base snapshot and base site keys against target snapshot/sites
// using deterministic SiteKey identity (collision-free even for duplicate raw formats in one file).
func ComputeSiteInvalidationPlan(baseFiles, targetFiles map[string]source.SourceFile, baseSiteKeys []string, targetSites []extract.LogSite) *InvalidationPlan {
	changedFiles := make(map[string]FileDiffStatus)
	for path, targetF := range targetFiles {
		baseF, exists := baseFiles[path]
		if !exists {
			changedFiles[path] = DiffAdded
		} else if baseF.SHA256 != targetF.SHA256 {
			changedFiles[path] = DiffModified
		} else {
			changedFiles[path] = DiffUnchanged
		}
	}

	plan := &InvalidationPlan{
		InvalidatedSites: make([]string, 0),
		ReusedSites:      make([]string, 0),
		DeletedSites:     make([]string, 0),
		TotalSites:       len(targetSites),
	}

	changedDirs := make(map[string]bool)
	for path, st := range changedFiles {
		if st == DiffModified || st == DiffAdded {
			ext := strings.ToLower(filepath.Ext(path))
			if ext == ".h" || ext == ".hpp" || ext == ".hh" {
				changedDirs[filepath.ToSlash(filepath.Dir(path))] = true
			}
		}
	}

	targetKeySet := make(map[string]bool, len(targetSites))
	fileSiteCounts := make(map[string]int)
	for _, site := range targetSites {
		fileIdx := fileSiteCounts[site.Path]
		fileSiteCounts[site.Path]++
		siteKey := card.ComputeSiteKey(site.RepoID, site.Path, site.Symbol, site.RawFormat, fileIdx)
		targetKeySet[siteKey] = true

		status := changedFiles[site.Path]
		depChanged := false
		if site.MacroDef != nil && site.MacroDef.File != "" {
			if st := changedFiles[site.MacroDef.File]; st == DiffModified || st == DiffAdded {
				depChanged = true
			}
		}
		if site.WrapperDef != nil && site.WrapperDef.File != "" {
			if st := changedFiles[site.WrapperDef.File]; st == DiffModified || st == DiffAdded {
				depChanged = true
			}
		}
		if !depChanged && site.Language == "cpp" && changedDirs[filepath.ToSlash(filepath.Dir(site.Path))] {
			depChanged = true
		}

		if status == DiffModified || status == DiffAdded || depChanged {
			plan.InvalidatedSites = append(plan.InvalidatedSites, siteKey)
		} else {
			plan.ReusedSites = append(plan.ReusedSites, siteKey)
		}
	}

	for _, baseKey := range baseSiteKeys {
		if !targetKeySet[baseKey] {
			plan.DeletedSites = append(plan.DeletedSites, baseKey)
		}
	}

	return plan
}

// ComputeIncrementalInvalidation compares base snapshot with target snapshot.
func ComputeIncrementalInvalidation(baseFiles, targetFiles map[string]source.SourceFile, targetSites []extract.LogSite) *InvalidationPlan {
	changedFiles := make(map[string]FileDiffStatus)

	// Check modified and added
	for path, targetF := range targetFiles {
		baseF, exists := baseFiles[path]
		if !exists {
			changedFiles[path] = DiffAdded
		} else if baseF.SHA256 != targetF.SHA256 {
			changedFiles[path] = DiffModified
		} else {
			changedFiles[path] = DiffUnchanged
		}
	}

	plan := &InvalidationPlan{
		InvalidatedSites: make([]string, 0),
		ReusedSites:      make([]string, 0),
		TotalSites:       len(targetSites),
	}

	for _, site := range targetSites {
		status := changedFiles[site.Path]
		if status == DiffModified || status == DiffAdded {
			plan.InvalidatedSites = append(plan.InvalidatedSites, site.Path+":"+site.RawFormat)
		} else {
			plan.ReusedSites = append(plan.ReusedSites, site.Path+":"+site.RawFormat)
		}
	}

	return plan
}

// SemanticAnalysisCacheKey returns the immutable cache key for analysis results.
func SemanticAnalysisCacheKey(evidenceHash, promptVersion, modelName string) string {
	raw := evidenceHash + "|" + promptVersion + "|" + modelName
	h := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(h[:])
}

// EmbeddingCacheKey returns the immutable cache key for embedding vectors.
func EmbeddingCacheKey(text, profileFingerprint string) string {
	raw := text + "|" + profileFingerprint
	h := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(h[:])
}
