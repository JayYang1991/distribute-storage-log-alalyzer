package state

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/card"
	"github.com/JayYang1991/distribute-storage-log-alalyzer/tools/logkb/internal/source"
)

type TaskStatus string

const (
	StatusPending     TaskStatus = "pending"
	StatusRunning     TaskStatus = "running"
	StatusSucceeded   TaskStatus = "succeeded"
	StatusFailed      TaskStatus = "failed"
	StatusQuarantined TaskStatus = "quarantined"
)

type TaskItem struct {
	SiteKey       string               `json:"site_key"`
	Status        TaskStatus           `json:"status"`
	Attempts      int                  `json:"attempts"`
	ErrorMessage  string               `json:"error_message,omitempty"`
	Card          *card.KnowledgeCard  `json:"card,omitempty"`
	VectorPointID string               `json:"vector_point_id,omitempty"`
	Vectors       map[string][]float32 `json:"vectors,omitempty"`
	UpdatedAt     string               `json:"updated_at"`
}

type RunMetadata struct {
	RunID                       string                       `json:"run_id"`
	RepoID                      string                       `json:"repo_id"`
	ResolvedCommit              string                       `json:"resolved_commit"`
	ProductVersions             []string                     `json:"product_versions,omitempty"`
	Dimensions                  int                          `json:"dimensions"`
	Distance                    string                       `json:"distance"`
	SelectedSiteCount           int                          `json:"selected_site_count"`
	ExcludedSiteCount           int                          `json:"excluded_site_count"`
	EmbeddingProfileFingerprint string                       `json:"embedding_profile_fingerprint,omitempty"`
	SourceFiles                 map[string]source.SourceFile `json:"source_files,omitempty"`
	CreatedAt                   string                       `json:"created_at"`
	UpdatedAt                   string                       `json:"updated_at"`
}

type Store struct {
	mu       sync.Mutex
	stateDir string
	runID    string
	tasks    map[string]*TaskItem
	metadata *RunMetadata
}

// OpenStore opens or initializes a state store for a run-id in the workspace.
func OpenStore(workspace, runID string) (*Store, error) {
	stateDir := filepath.Join(workspace, "runs", runID)
	if err := os.MkdirAll(stateDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create run state dir %s: %w", stateDir, err)
	}

	s := &Store{
		stateDir: stateDir,
		runID:    runID,
		tasks:    make(map[string]*TaskItem),
	}

	// Load existing tasks if present
	stateFile := filepath.Join(stateDir, "tasks.json")
	if data, err := os.ReadFile(stateFile); err == nil {
		var list []*TaskItem
		if err := json.Unmarshal(data, &list); err == nil {
			for _, item := range list {
				// Recover orphaned "running" states to "pending"
				if item.Status == StatusRunning {
					item.Status = StatusPending
				}
				s.tasks[item.SiteKey] = item
			}
		}
	}

	// Load metadata if present
	metaFile := filepath.Join(stateDir, "metadata.json")
	if mData, err := os.ReadFile(metaFile); err == nil {
		var meta RunMetadata
		if err := json.Unmarshal(mData, &meta); err == nil {
			s.metadata = &meta
		}
	}

	return s, nil
}

// SaveCheckpoint writes the current state and metadata to disk atomically.
func (s *Store) SaveCheckpoint() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	var list []*TaskItem
	for _, item := range s.tasks {
		list = append(list, item)
	}

	data, err := json.MarshalIndent(list, "", "  ")
	if err != nil {
		return err
	}

	tmpFile := filepath.Join(s.stateDir, "tasks.json.tmp")
	if err := os.WriteFile(tmpFile, data, 0644); err != nil {
		return err
	}

	targetFile := filepath.Join(s.stateDir, "tasks.json")
	if err := os.Rename(tmpFile, targetFile); err != nil {
		return err
	}

	if s.metadata != nil {
		s.metadata.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		mBytes, mErr := json.MarshalIndent(s.metadata, "", "  ")
		if mErr == nil {
			tmpMeta := filepath.Join(s.stateDir, "metadata.json.tmp")
			if err := os.WriteFile(tmpMeta, mBytes, 0644); err == nil {
				_ = os.Rename(tmpMeta, filepath.Join(s.stateDir, "metadata.json"))
			}
		}
	}

	return nil
}

// SaveMetadata updates the run metadata and persists it.
func (s *Store) SaveMetadata(meta *RunMetadata) error {
	s.mu.Lock()
	if meta.CreatedAt == "" {
		meta.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	meta.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	s.metadata = meta
	s.mu.Unlock()

	return s.SaveCheckpoint()
}

// GetMetadata returns the associated run metadata if any.
func (s *Store) GetMetadata() *RunMetadata {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.metadata
}

// PutTask records or updates a task status.
func (s *Store) PutTask(item *TaskItem) {
	s.mu.Lock()
	defer s.mu.Unlock()
	item.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	s.tasks[item.SiteKey] = item
}

// GetTask returns a task by its site key.
func (s *Store) GetTask(siteKey string) *TaskItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.tasks[siteKey]
}

// DeleteTask removes a task by its site key.
func (s *Store) DeleteTask(siteKey string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tasks, siteKey)
}

// Tasks returns a snapshot list of all tasks.
func (s *Store) Tasks() []*TaskItem {
	s.mu.Lock()
	defer s.mu.Unlock()
	var list []*TaskItem
	for _, item := range s.tasks {
		list = append(list, item)
	}
	return list
}
