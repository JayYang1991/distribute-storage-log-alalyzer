package state

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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

	defaultFlushThresholdBytes = 512 * 1024 // 512 KiB
	jsonlReaderBufferBytes     = 256 * 1024 // 256 KiB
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

type taskIndexEntry struct {
	Status  TaskStatus
	HasCard bool
	Offset  int64
	Length  int
}

type taskLogRecord struct {
	*TaskItem
	Deleted bool `json:"deleted,omitempty"`
}

type taskLineMeta struct {
	SiteKey string     `json:"site_key"`
	Status  TaskStatus `json:"status"`
	Deleted bool       `json:"deleted"`
	Card    *struct{}  `json:"card"`
}

type Store struct {
	mu            sync.Mutex
	stateDir      string
	runID         string
	logPath       string
	cachePath     string
	index         map[string]taskIndexEntry
	analysisCache map[string]json.RawMessage
	fileSize      int64
	pendingBuf    bytes.Buffer
	metadata      *RunMetadata
	metadataDirty bool
}

// OpenStore opens or initializes an append-only state store for a run-id in the workspace.
func OpenStore(workspace, runID string) (*Store, error) {
	stateDir := filepath.Join(workspace, "runs", runID)
	if err := os.MkdirAll(stateDir, 0755); err != nil {
		return nil, fmt.Errorf("failed to create run state dir %s: %w", stateDir, err)
	}

	s := &Store{
		stateDir:      stateDir,
		runID:         runID,
		logPath:       filepath.Join(stateDir, "tasks.jsonl"),
		cachePath:     filepath.Join(stateDir, "analysis_cache.jsonl"),
		index:         make(map[string]taskIndexEntry),
		analysisCache: make(map[string]json.RawMessage),
	}
	_ = s.loadAnalysisCache()

	if _, err := os.Stat(s.logPath); err == nil {
		if err := s.loadJSONLIndex(); err != nil {
			return nil, fmt.Errorf("failed to load state log %s: %w", s.logPath, err)
		}
	} else {
		legacyPath := filepath.Join(stateDir, "tasks.json")
		if _, legErr := os.Stat(legacyPath); legErr == nil {
			if err := s.migrateLegacyJSON(legacyPath); err != nil {
				return nil, fmt.Errorf("failed to migrate legacy state %s: %w", legacyPath, err)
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

func (s *Store) loadJSONLIndex() error {
	f, err := os.Open(s.logPath)
	if err != nil {
		return err
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, jsonlReaderBufferBytes)
	var offset int64

	for {
		line, readErr := reader.ReadBytes('\n')
		lineLen := len(line)
		if lineLen > 0 {
			trimmed := bytes.TrimSpace(line)
			if len(trimmed) > 0 {
				var meta taskLineMeta
				if uErr := json.Unmarshal(trimmed, &meta); uErr == nil {
					if meta.Deleted {
						delete(s.index, meta.SiteKey)
					} else if meta.SiteKey != "" {
						st := meta.Status
						if st == StatusRunning {
							st = StatusPending
						}
						s.index[meta.SiteKey] = taskIndexEntry{
							Status:  st,
							HasCard: meta.Card != nil,
							Offset:  offset,
							Length:  lineLen,
						}
					}
				}
			}
			offset += int64(lineLen)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}

	s.fileSize = offset
	return nil
}

func (s *Store) migrateLegacyJSON(legacyPath string) error {
	f, err := os.Open(legacyPath)
	if err != nil {
		return err
	}
	defer f.Close()

	dec := json.NewDecoder(f)
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if delim, ok := tok.(json.Delim); !ok || delim != '[' {
		return fmt.Errorf("expected JSON array in %s", legacyPath)
	}

	for dec.More() {
		var item TaskItem
		if err := dec.Decode(&item); err != nil {
			return err
		}
		if item.Status == StatusRunning {
			item.Status = StatusPending
		}
		if err := s.appendRecordLocked(&taskLogRecord{TaskItem: &item}); err != nil {
			return err
		}
	}
	return s.flushLocked()
}

func (s *Store) appendRecordLocked(rec *taskLogRecord) error {
	raw, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	offset := s.fileSize + int64(s.pendingBuf.Len())
	s.pendingBuf.Write(raw)
	if rec.Deleted {
		delete(s.index, rec.SiteKey)
	} else if rec.TaskItem != nil {
		s.index[rec.SiteKey] = taskIndexEntry{
			Status:  rec.Status,
			HasCard: rec.Card != nil,
			Offset:  offset,
			Length:  len(raw),
		}
	}
	if s.pendingBuf.Len() >= defaultFlushThresholdBytes {
		return s.flushLocked()
	}
	return nil
}

func (s *Store) flushLocked() error {
	if s.pendingBuf.Len() == 0 {
		return nil
	}
	f, err := os.OpenFile(s.logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return err
	}
	data := s.pendingBuf.Bytes()
	n, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		return writeErr
	}
	if closeErr != nil {
		return closeErr
	}
	s.fileSize += int64(n)
	s.pendingBuf.Reset()
	return nil
}

func (s *Store) loadAnalysisCache() error {
	f, err := os.Open(s.cachePath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var rec struct {
			Key   string          `json:"key"`
			Value json.RawMessage `json:"value"`
		}
		if err := json.Unmarshal(sc.Bytes(), &rec); err == nil && rec.Key != "" && len(rec.Value) > 0 {
			s.analysisCache[rec.Key] = rec.Value
		}
	}
	return sc.Err()
}

// GetAnalysisCache retrieves a cached LLM analysis JSON payload by SemanticAnalysisCacheKey.
func (s *Store) GetAnalysisCache(cacheKey string) (json.RawMessage, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.analysisCache[cacheKey]
	return v, ok
}

// PutAnalysisCache persists a validated LLM analysis JSON payload keyed by SemanticAnalysisCacheKey.
func (s *Store) PutAnalysisCache(cacheKey string, val json.RawMessage) error {
	if cacheKey == "" || len(val) == 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.analysisCache[cacheKey] = val
	f, err := os.OpenFile(s.cachePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err != nil {
		return err
	}
	defer f.Close()
	rec := struct {
		Key   string          `json:"key"`
		Value json.RawMessage `json:"value"`
	}{Key: cacheKey, Value: val}
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	_, err = f.Write(append(b, '\n'))
	return err
}

// SaveCheckpoint flushes buffered task records and metadata to disk.
func (s *Store) SaveCheckpoint() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.flushLocked(); err != nil {
		return err
	}

	if s.metadata != nil && s.metadataDirty {
		s.metadata.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
		mBytes, mErr := json.MarshalIndent(s.metadata, "", "  ")
		if mErr != nil {
			return mErr
		}
		tmpMeta := filepath.Join(s.stateDir, "metadata.json.tmp")
		if err := os.WriteFile(tmpMeta, mBytes, 0644); err != nil {
			return err
		}
		if err := os.Rename(tmpMeta, filepath.Join(s.stateDir, "metadata.json")); err != nil {
			return err
		}
		s.metadataDirty = false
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
	s.metadataDirty = true
	s.mu.Unlock()

	return s.SaveCheckpoint()
}

// GetMetadata returns the associated run metadata if any.
func (s *Store) GetMetadata() *RunMetadata {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.metadata
}

// PutTask appends a task update to the JSONL log without retaining heavy payloads in memory.
func (s *Store) PutTask(item *TaskItem) {
	if item == nil {
		return
	}
	item.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	raw, err := json.Marshal(item)
	if err != nil {
		return
	}
	raw = append(raw, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()

	offset := s.fileSize + int64(s.pendingBuf.Len())
	s.pendingBuf.Write(raw)
	s.index[item.SiteKey] = taskIndexEntry{
		Status:  item.Status,
		HasCard: item.Card != nil,
		Offset:  offset,
		Length:  len(raw),
	}
	if s.pendingBuf.Len() >= defaultFlushThresholdBytes {
		_ = s.flushLocked()
	}
}

// DeleteTask appends a tombstone record and removes the task from the in-memory index.
func (s *Store) DeleteTask(siteKey string) {
	tombstone := struct {
		SiteKey string `json:"site_key"`
		Deleted bool   `json:"deleted"`
	}{
		SiteKey: siteKey,
		Deleted: true,
	}
	raw, err := json.Marshal(tombstone)
	if err != nil {
		return
	}
	raw = append(raw, '\n')

	s.mu.Lock()
	defer s.mu.Unlock()

	s.pendingBuf.Write(raw)
	delete(s.index, siteKey)
	if s.pendingBuf.Len() >= defaultFlushThresholdBytes {
		_ = s.flushLocked()
	}
}

// GetTaskStatus returns the lightweight task status from the in-memory index without disk I/O.
func (s *Store) GetTaskStatus(siteKey string) (TaskStatus, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.index[siteKey]
	if !ok {
		return "", false
	}
	return entry.Status, true
}

// TaskSummary computes task counts directly from the lightweight in-memory index without disk I/O.
func (s *Store) TaskSummary() (total, succeeded, failed, pending, quarantined int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	total = len(s.index)
	for _, entry := range s.index {
		switch entry.Status {
		case StatusSucceeded:
			succeeded++
		case StatusFailed:
			failed++
		case StatusPending:
			pending++
		case StatusQuarantined:
			quarantined++
		}
	}
	return total, succeeded, failed, pending, quarantined
}

// SucceededSiteKeys returns all site keys whose latest status is succeeded with a card, without disk I/O.
func (s *Store) SucceededSiteKeys() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	keys := make([]string, 0, len(s.index))
	for siteKey, entry := range s.index {
		if entry.Status == StatusSucceeded && entry.HasCard {
			keys = append(keys, siteKey)
		}
	}
	return keys
}

// GetTask loads and returns a single task by its site key from the JSONL log.
func (s *Store) GetTask(siteKey string) *TaskItem {
	s.mu.Lock()
	entry, ok := s.index[siteKey]
	if !ok {
		s.mu.Unlock()
		return nil
	}
	if s.pendingBuf.Len() > 0 {
		if err := s.flushLocked(); err != nil {
			s.mu.Unlock()
			return nil
		}
	}
	s.mu.Unlock()

	f, err := os.Open(s.logPath)
	if err != nil {
		return nil
	}
	defer f.Close()

	buf := make([]byte, entry.Length)
	if _, err := f.ReadAt(buf, entry.Offset); err != nil {
		return nil
	}

	var item TaskItem
	if err := json.Unmarshal(bytes.TrimSpace(buf), &item); err != nil {
		return nil
	}
	item.Status = entry.Status
	return &item
}

// ForEachTask streams all active tasks in the store without loading them all into memory at once.
func (s *Store) ForEachTask(fn func(*TaskItem) error) error {
	s.mu.Lock()
	if err := s.flushLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	validOffsets := make(map[int64]taskIndexEntry, len(s.index))
	for _, entry := range s.index {
		validOffsets[entry.Offset] = entry
	}
	s.mu.Unlock()

	if len(validOffsets) == 0 {
		return nil
	}

	f, err := os.Open(s.logPath)
	if err != nil {
		return err
	}
	defer f.Close()

	reader := bufio.NewReaderSize(f, jsonlReaderBufferBytes)
	var offset int64

	for {
		line, readErr := reader.ReadBytes('\n')
		lineLen := len(line)
		if lineLen > 0 {
			if entry, ok := validOffsets[offset]; ok {
				trimmed := bytes.TrimSpace(line)
				var item TaskItem
				if uErr := json.Unmarshal(trimmed, &item); uErr != nil {
					return uErr
				}
				item.Status = entry.Status
				if fErr := fn(&item); fErr != nil {
					return fErr
				}
			}
			offset += int64(lineLen)
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			return readErr
		}
	}

	return nil
}

// Tasks returns a snapshot list of all active tasks.
func (s *Store) Tasks() []*TaskItem {
	var list []*TaskItem
	_ = s.ForEachTask(func(item *TaskItem) error {
		list = append(list, item)
		return nil
	})
	return list
}
