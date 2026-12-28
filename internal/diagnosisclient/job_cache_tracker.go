package diagnosisclient

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

const jobCacheFlushInterval = 2 * time.Second

type jobCacheState struct {
	meta      jobCacheMetadata
	loaded    bool
	dirty     bool
	lastFlush time.Time
}

var (
	jobCacheMu     sync.Mutex
	jobCacheStates = make(map[string]*jobCacheState)
)

type jobCacheMetadata struct {
	Jobs      map[string][]string `json:"jobs"`
	UpdatedAt time.Time           `json:"updated_at"`
}

func isJobTerminalCleanupEnabled() bool {
	v := strings.TrimSpace(os.Getenv("DISTLOG_CACHE_CLEANUP_ON_JOB_TERMINAL"))
	if v == "0" || strings.EqualFold(v, "false") || strings.EqualFold(v, "no") {
		return false
	}
	return true
}

func normalizedCacheBaseDir(baseDir string) string {
	if baseDir == "" {
		baseDir = "client-state"
	}
	return filepath.Clean(baseDir)
}

func jobCacheRefsPath(baseDir string) string {
	return filepath.Join(normalizedCacheBaseDir(baseDir), "log-cache-v2", "job_cache_refs.json")
}

func loadJobCacheMeta(baseDir string) (jobCacheMetadata, error) {
	p := jobCacheRefsPath(baseDir)
	data, err := os.ReadFile(p)
	if err != nil {
		if os.IsNotExist(err) {
			return jobCacheMetadata{Jobs: make(map[string][]string)}, nil
		}
		return jobCacheMetadata{Jobs: make(map[string][]string)}, err
	}
	var meta jobCacheMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return jobCacheMetadata{Jobs: make(map[string][]string)}, err
	}
	if meta.Jobs == nil {
		meta.Jobs = make(map[string][]string)
	}
	return meta, nil
}

func getJobCacheStateLocked(baseDir string) *jobCacheState {
	key := normalizedCacheBaseDir(baseDir)
	st, ok := jobCacheStates[key]
	if !ok {
		st = &jobCacheState{}
		jobCacheStates[key] = st
	}
	if !st.loaded {
		meta, err := loadJobCacheMeta(key)
		if err != nil {
			meta = jobCacheMetadata{Jobs: make(map[string][]string)}
		}
		st.meta = meta
		st.loaded = true
	}
	return st
}

func saveJobCacheMeta(baseDir string, meta jobCacheMetadata) error {
	p := jobCacheRefsPath(baseDir)
	if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
		return err
	}
	meta.UpdatedAt = time.Now().UTC()
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	tmp := fmt.Sprintf("%s.%d.tmp", p, time.Now().UnixNano())
	if err := os.WriteFile(tmp, data, 0600); err != nil {
		return err
	}
	return os.Rename(tmp, p)
}

func flushJobCacheStateLocked(baseDir string, st *jobCacheState, force bool) error {
	if !st.dirty {
		return nil
	}
	now := time.Now()
	if !force && !st.lastFlush.IsZero() && now.Sub(st.lastFlush) < jobCacheFlushInterval {
		return nil
	}
	if err := saveJobCacheMeta(baseDir, st.meta); err != nil {
		return err
	}
	st.dirty = false
	st.lastFlush = now
	return nil
}

// FlushJobCacheRefs immediately persists any pending in-memory job_cache_refs changes to disk.
func FlushJobCacheRefs(baseDir string) error {
	jobCacheMu.Lock()
	defer jobCacheMu.Unlock()
	key := normalizedCacheBaseDir(baseDir)
	st, ok := jobCacheStates[key]
	if !ok || !st.loaded {
		return nil
	}
	return flushJobCacheStateLocked(key, st, true)
}

// RecordJobCache registers a cached log file as being referenced by a specific job.
// Writes to disk are coalesced across rapid multi-file downloads; callers can force
// persistence via FlushJobCacheRefs.
func RecordJobCache(baseDir, jobID, cachePath string) error {
	if jobID == "" || cachePath == "" {
		return nil
	}
	jobCacheMu.Lock()
	defer jobCacheMu.Unlock()

	key := normalizedCacheBaseDir(baseDir)
	st := getJobCacheStateLocked(key)

	baseName := filepath.Base(cachePath)
	existing := st.meta.Jobs[jobID]
	for _, f := range existing {
		if f == baseName {
			return flushJobCacheStateLocked(key, st, false)
		}
	}
	st.meta.Jobs[jobID] = append(existing, baseName)
	st.dirty = true
	return flushJobCacheStateLocked(key, st, false)
}

// PurgeJobCache removes all cache files belonging to jobID, provided no other tracked job or active job references them.
func PurgeJobCache(baseDir, jobID string, activeJobIDs []string) (int64, error) {
	if jobID == "" {
		return 0, nil
	}
	jobCacheMu.Lock()
	defer jobCacheMu.Unlock()

	// Safety check: do not purge cache if jobID currently has active executing tasks
	for _, act := range activeJobIDs {
		if act == jobID {
			return 0, nil
		}
	}

	key := normalizedCacheBaseDir(baseDir)
	st := getJobCacheStateLocked(key)
	if len(st.meta.Jobs) == 0 {
		return 0, nil
	}

	jobFiles, exists := st.meta.Jobs[jobID]
	if !exists {
		return 0, nil
	}
	delete(st.meta.Jobs, jobID)
	st.dirty = true

	// Collect remaining references held by other jobs
	otherRefs := make(map[string]bool)
	for _, files := range st.meta.Jobs {
		for _, f := range files {
			otherRefs[f] = true
		}
	}

	var freedBytes int64
	cacheDir := filepath.Join(key, "log-cache-v2")
	for _, f := range jobFiles {
		if otherRefs[f] {
			continue
		}
		target := filepath.Join(cacheDir, f)
		if info, err := os.Stat(target); err == nil && info.Mode().IsRegular() {
			freedBytes += info.Size()
			_ = os.Remove(target)
		}
		_ = os.Remove(target + ".part")
	}

	_ = flushJobCacheStateLocked(key, st, true)
	return freedBytes, nil
}

// TrackedJobIDs returns all job IDs currently recorded in job_cache_refs.json.
func TrackedJobIDs(baseDir string) []string {
	jobCacheMu.Lock()
	defer jobCacheMu.Unlock()

	st := getJobCacheStateLocked(baseDir)
	if len(st.meta.Jobs) == 0 {
		return nil
	}
	res := make([]string, 0, len(st.meta.Jobs))
	for id := range st.meta.Jobs {
		res = append(res, id)
	}
	return res
}

func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.2f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

func (c *Client) activeJobIDs() []string {
	if c == nil {
		return nil
	}
	c.tasksMu.RLock()
	defer c.tasksMu.RUnlock()
	jobs := make(map[string]bool)
	for _, t := range c.activeTasks {
		if t != nil && t.JobID != "" {
			jobs[t.JobID] = true
		}
	}
	res := make([]string, 0, len(jobs))
	for j := range jobs {
		res = append(res, j)
	}
	return res
}

func (c *Client) checkAndPurgeJobCache(jobID string) {
	if c == nil || !isJobTerminalCleanupEnabled() || jobID == "" {
		return
	}
	freed, err := PurgeJobCache(c.WorkDir, jobID, c.activeJobIDs())
	if err != nil {
		c.logf("[AgentClient] failed cleaning cache for terminal job %s: %v", jobID, err)
		return
	}
	if freed > 0 {
		c.logf("[AgentClient] job %s reached terminal state; cleaned cached logs (freed: %s)", jobID, formatBytes(freed))
	}
}

func (c *Client) reapJobCaches(ctx context.Context) {
	if c == nil || !isJobTerminalCleanupEnabled() {
		return
	}
	tracked := TrackedJobIDs(c.WorkDir)
	if len(tracked) == 0 {
		return
	}
	active := make(map[string]bool)
	for _, j := range c.activeJobIDs() {
		active[j] = true
	}
	for _, jobID := range tracked {
		if ctx.Err() != nil {
			return
		}
		if active[jobID] {
			continue
		}
		var status struct {
			Status   string `json:"status"`
			Terminal bool   `json:"terminal"`
		}
		if err := c.call(ctx, "job-status", map[string]string{"job_id": jobID}, &status); err == nil && status.Terminal {
			c.checkAndPurgeJobCache(jobID)
		}
	}
}
