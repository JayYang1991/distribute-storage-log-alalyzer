package pipeline

import (
	"crypto/sha256"
	"encoding/hex"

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
	TotalSites       int      `json:"total_sites"`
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
