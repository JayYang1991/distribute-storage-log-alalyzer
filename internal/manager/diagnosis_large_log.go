package manager

import (
	"context"
	"crypto/sha256"
	"dist-log-analyzer/internal/logdata"
	"dist-log-analyzer/internal/model"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"sync"
)

type keyedMutex struct {
	mu    sync.Mutex
	locks map[string]*keyedLock
}

type keyedLock struct {
	mu  sync.Mutex
	ref int
}

func (m *keyedMutex) Lock(key string) func() {
	m.mu.Lock()
	if m.locks == nil {
		m.locks = make(map[string]*keyedLock)
	}
	l, ok := m.locks[key]
	if !ok {
		l = &keyedLock{}
		m.locks[key] = l
	}
	l.ref++
	m.mu.Unlock()

	l.mu.Lock()
	return func() {
		l.mu.Unlock()
		m.mu.Lock()
		l.ref--
		if l.ref <= 0 {
			delete(m.locks, key)
		}
		m.mu.Unlock()
	}
}

var largeLogPreparationKeyedMu keyedMutex

type largeLogCache struct {
	Hash        string `json:"hash"`
	Size        int64  `json:"size"`
	ModTimeNano int64  `json:"mod_time_nano,omitempty"`
}

func copyLogFile(ctx context.Context, src, dst string) error {
	f, e := os.Open(src)
	if e != nil {
		return e
	}
	defer f.Close()
	out, e := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if e != nil {
		return e
	}
	_, e = io.Copy(out, logdata.ContextReader{Ctx: ctx, Reader: f})
	ce := out.Close()
	if e != nil {
		_ = os.Remove(dst)
		return e
	}
	return ce
}

// stageLargeLog snapshots an authorized source with bounded memory. Its lock is
// separate from diagnosis scheduling; even slow GB downloads cannot hold diagnosisMu.
func (s *Server) stageLargeLog(ctx context.Context, a *model.LogArchive, file, owner string) (string, string, int64, string, error) {
	remote := a.StorageNodeIP != "" && a.StorageNodePort > 0 && a.StorageNodeID != "manager_primary"
	var sourcePath, endpoint, version string
	var size int64
	client := &http.Client{Transport: http.DefaultTransport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	if s.controlClient != nil {
		*client = *s.controlClient
		client.Timeout = 0
	}
	request := func(method string) (*http.Response, error) {
		req, e := http.NewRequestWithContext(ctx, method, endpoint, nil)
		if e != nil {
			return nil, e
		}
		req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		return client.Do(req)
	}
	if remote {
		endpoint = fmt.Sprintf("http://%s:%d/api/worker/storage/download-file?path=%s&extract_path=%s", a.StorageNodeIP, a.StorageNodePort, url.QueryEscape(file), url.QueryEscape(a.ExtractPath))
		resp, e := request("HEAD")
		if e != nil {
			return "", "", 0, "", e
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			return "", "", 0, "", fmt.Errorf("worker metadata: HTTP %d", resp.StatusCode)
		}
		size, _ = strconv.ParseInt(resp.Header.Get("X-File-Size"), 10, 64)
		version = resp.Header.Get("X-File-Version")
		if version == "" {
			version = resp.Header.Get("X-File-Size") + "-" + resp.Header.Get("X-File-ModTime-Nano")
		}
	} else {
		base, e := filepath.EvalSymlinks(a.ExtractPath)
		if e != nil {
			return "", "", 0, "", e
		}
		sourcePath, e = filepath.EvalSymlinks(filepath.Join(base, file))
		if e != nil || !model.IsSafeSubpath(base, sourcePath) {
			return "", "", 0, "", fmt.Errorf("unsafe log path")
		}
		i, e := os.Stat(sourcePath)
		if e != nil || !i.Mode().IsRegular() {
			return "", "", 0, "", fmt.Errorf("invalid log source")
		}
		size = i.Size()
		version = fmt.Sprintf("%d-%d", size, i.ModTime().UnixNano())
	}
	key := sha256.Sum256([]byte(owner + "\x00" + a.ID + "\x00" + file + "\x00" + version))
	dir := filepath.Join(filepath.Dir(s.materializationDataPath("cache")), "cache-v2")
	cachePath := filepath.Join(dir, hex.EncodeToString(key[:])+".data")
	unlock := largeLogPreparationKeyedMu.Lock(cachePath)
	defer unlock()
	var cached largeLogCache
	if data, e := os.ReadFile(cachePath + ".json"); e == nil && json.Unmarshal(data, &cached) == nil && cached.Size == size && cached.Hash != "" {
		fastHit := false
		if cached.ModTimeNano != 0 {
			if st, se := os.Stat(cachePath); se == nil && st.Mode().IsRegular() && st.Size() == size && st.ModTime().UnixNano() == cached.ModTimeNano {
				fastHit = true
			}
		}
		if fastHit || logdata.VerifyFile(ctx, cachePath, cached.Hash, size) {
			if !fastHit {
				if st, se := os.Stat(cachePath); se == nil {
					cached.ModTimeNano = st.ModTime().UnixNano()
					if upd, me := json.Marshal(cached); me == nil {
						_ = os.WriteFile(cachePath+".json", upd, 0600)
					}
				}
			}
			logdata.Touch(cachePath)
			logdata.Touch(cachePath + ".json")
			return cachePath, cached.Hash, size, version, nil
		}
	}
	if e := logdata.Reserve(dir, size); e != nil {
		return "", "", 0, "", e
	}
	tmp, e := os.CreateTemp(dir, "download-*.part")
	if e != nil {
		return "", "", 0, "", e
	}
	defer os.Remove(tmp.Name())
	var input io.ReadCloser
	if remote {
		resp, e := request("GET")
		if e != nil {
			tmp.Close()
			return "", "", 0, "", e
		}
		if resp.StatusCode != 200 {
			resp.Body.Close()
			tmp.Close()
			return "", "", 0, "", fmt.Errorf("worker download: HTTP %d", resp.StatusCode)
		}
		if v := resp.Header.Get("X-File-Version"); v != "" && v != version {
			resp.Body.Close()
			tmp.Close()
			return "", "", 0, "", fmt.Errorf("source_changed")
		}
		input = resp.Body
	} else {
		input, e = os.Open(sourcePath)
		if e != nil {
			tmp.Close()
			return "", "", 0, "", e
		}
	}
	h := sha256.New()
	n, e := io.CopyBuffer(logdata.BudgetWriter(io.MultiWriter(tmp, h), dir, size+1), logdata.ContextReader{Ctx: ctx, Reader: io.LimitReader(input, size+1)}, make([]byte, 1<<20))
	input.Close()
	ce := tmp.Close()
	if e == nil {
		e = ce
	}
	if e != nil {
		return "", "", 0, "", e
	}
	if n != size {
		return "", "", 0, "", fmt.Errorf("source_changed: expected %d bytes, got %d", size, n)
	}
	if remote {
		resp, e := request("HEAD")
		if e != nil {
			return "", "", 0, "", e
		}
		resp.Body.Close()
		if resp.StatusCode != 200 || resp.Header.Get("X-File-Version") != "" && resp.Header.Get("X-File-Version") != version {
			return "", "", 0, "", fmt.Errorf("source_changed during download")
		}
	} else {
		i, e := os.Stat(sourcePath)
		if e != nil || fmt.Sprintf("%d-%d", i.Size(), i.ModTime().UnixNano()) != version {
			return "", "", 0, "", fmt.Errorf("source_changed during download")
		}
	}
	hash := hex.EncodeToString(h.Sum(nil))
	if e = os.Rename(tmp.Name(), cachePath); e != nil {
		return "", "", 0, "", e
	}
	var modNano int64
	if st, se := os.Stat(cachePath); se == nil {
		modNano = st.ModTime().UnixNano()
	}
	data, _ := json.Marshal(largeLogCache{Hash: hash, Size: n, ModTimeNano: modNano})
	if e = os.WriteFile(cachePath+".json", data, 0600); e != nil {
		return "", "", 0, "", e
	}
	return cachePath, hash, n, version, nil
}

func (s *Server) ensureMaterializationSnapshot(ctx context.Context, j *model.DiagnosisJob, rec *model.MaterializationRecord) (string, error) {
	dst := s.materializationDataPath(rec.Manifest.MaterializationID)
	if i, e := os.Stat(dst); e == nil && i.Size() == rec.Manifest.ContentSize {
		if rec.Manifest.Selection.Kind != "time_window" {
			return dst, nil
		}
		if _, mapErr := os.Stat(dst + ".map"); mapErr == nil {
			return dst, nil
		}
	}
	if rec.Manifest.Selection.Kind == "time_window" {
		a, e := s.store.GetArchive(j.ArchiveID)
		if e != nil {
			return "", e
		}
		src, sourceHash, _, version, e := s.stageLargeLog(ctx, a, rec.Manifest.SourceRelativePath, j.Owner)
		if e != nil {
			return "", e
		}
		if version != rec.Manifest.SourceVersion {
			return "", fmt.Errorf("source_changed: time window source version")
		}
		sel := rec.Manifest.Selection
		result, hash, size, e := logdata.MaterializeTimeWindow(ctx, src, dst+".matches", dst, logdata.ScanOptions{StartTime: sel.StartTime, EndTime: sel.EndTime, Timezone: sel.Timezone, ExpectedSourceSHA256: sourceHash})
		if e != nil {
			return "", e
		}
		if result.SourceSHA256 != sourceHash || hash != rec.Manifest.ContentSHA256 || size != rec.Manifest.ContentSize {
			os.Remove(dst)
			os.Remove(dst + ".map")
			return "", fmt.Errorf("source_changed: restored slice mismatch")
		}
		return dst, nil
	}
	if rec.Manifest.Selection.Kind == "full" {
		a, e := s.store.GetArchive(j.ArchiveID)
		if e != nil {
			return "", e
		}
		src, hash, _, _, e := s.stageLargeLog(ctx, a, rec.Manifest.SourceRelativePath, j.Owner)
		if e != nil {
			return "", e
		}
		if hash != rec.Manifest.ContentSHA256 {
			return "", fmt.Errorf("source_changed: snapshot hash mismatch")
		}
		_ = os.Remove(dst)
		if e = os.Link(src, dst); e != nil {
			e = copyLogFile(ctx, src, dst)
		}
		return dst, e
	}
	data, e := s.resolveMaterializationData(j, rec)
	if e != nil {
		return "", e
	}
	return dst, os.WriteFile(dst, data, 0600)
}

func (s *Server) remoteLogVersion(ctx context.Context, a *model.LogArchive, file string) (string, error) {
	endpoint := fmt.Sprintf("http://%s:%d/api/worker/storage/download-file?path=%s&extract_path=%s", a.StorageNodeIP, a.StorageNodePort, url.QueryEscape(file), url.QueryEscape(a.ExtractPath))
	req, e := http.NewRequestWithContext(ctx, "HEAD", endpoint, nil)
	if e != nil {
		return "", e
	}
	req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
	client := s.controlClient
	if client == nil {
		client = http.DefaultClient
	}
	resp, e := client.Do(req)
	if e != nil {
		return "", e
	}
	defer resp.Body.Close()
	version := resp.Header.Get("X-File-Version")
	if resp.StatusCode != 200 || version == "" {
		return "", fmt.Errorf("worker source version unavailable: HTTP %d", resp.StatusCode)
	}
	return version, nil
}
