package diagnosisclient

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"dist-log-analyzer/internal/logdata"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

// Downloader manages streaming log materialization downloads with verification and atomic publication.
type Downloader struct {
	client *Client
}

// NewDownloader creates a Downloader instance.
func NewDownloader(client *Client) *Downloader {
	return &Downloader{client: client}
}

// Download downloads the materialized content, validates SHA256 and size, and atomically publishes to localPath.
func (d *Downloader) Download(ctx context.Context, ws *TaskWorkspace, manifest model.MaterializationManifest, logFn ...func(string)) (string, error) {
	emit := func(msg string) {
		if len(logFn) > 0 && logFn[0] != nil {
			logFn[0](msg)
		}
	}
	if ws == nil {
		return "", errors.New("workspace is nil")
	}
	if manifest.MaterializationID == "" || manifest.ContentSHA256 == "" {
		return "", errors.New("invalid manifest: empty materialization id or hash")
	}

	cleanRel := filepath.Clean(manifest.LocalRelativePath)
	if strings.HasPrefix(cleanRel, "..") || filepath.IsAbs(cleanRel) {
		return "", fmt.Errorf("unsafe local relative path: %s", manifest.LocalRelativePath)
	}

	targetPath := filepath.Join(ws.RootDir, cleanRel)
	if err := os.MkdirAll(filepath.Dir(targetPath), 0700); err != nil {
		return "", fmt.Errorf("creating directory for target file: %w", err)
	}

	// Cache keys include the authenticated connection and owner/archive/version.
	keyData, _ := json.Marshal([]any{d.client.ManagerURL, d.client.Token, manifest.Owner, manifest.ArchiveID, manifest.FileID, manifest.SourceVersion, manifest.ContentSHA256, manifest.Selection})
	key := sha256.Sum256(keyData)
	cacheDir := filepath.Join(ws.BaseDir, "log-cache-v2")
	cachePath := filepath.Join(cacheDir, hex.EncodeToString(key[:])+".data")
	unlock := logDownloadKeyedMu.Lock(cachePath)
	defer unlock()
	shaPrefix := manifest.ContentSHA256
	if len(shaPrefix) > 12 {
		shaPrefix = shaPrefix[:12]
	}
	if ok := verifiedLogCache(cachePath, manifest); !ok {
		emit(fmt.Sprintf("    • 本地缓存未命中: 启动 HTTP 流式拉取 (物化ID: %s, 大小: %d 字节)...\n", manifest.MaterializationID, manifest.ContentSize))
		if err := logdata.Reserve(cacheDir, manifest.ContentSize); err != nil {
			return "", err
		}
		partPath := cachePath + ".part"
		var lastErr error
		for attempt := 0; attempt < 3; attempt++ {
			if verifiedLogCache(partPath, manifest) {
				if e := atomicRename(partPath, cachePath); e != nil {
					return "", e
				}
				lastErr = nil
				break
			}
			if err := ctx.Err(); err != nil {
				return "", err
			}
			offset := int64(0)
			if i, e := os.Stat(partPath); e == nil {
				offset = i.Size()
			}
			if offset > manifest.ContentSize {
				_ = os.Remove(partPath)
				offset = 0
			}
			requestURL := fmt.Sprintf("%s/api/diagnosis/client/materializations/%s/content", strings.TrimRight(d.client.ManagerURL, "/"), manifest.MaterializationID)
			req, e := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
			if e != nil {
				return "", e
			}
			req.Header.Set("Authorization", "Bearer "+d.client.Token)
			req.Header.Set("X-Job-ID", manifest.JobID)
			if offset > 0 {
				req.Header.Set("Range", fmt.Sprintf("bytes=%d-", offset))
				req.Header.Set("If-Range", fmt.Sprintf("\"%s\"", manifest.ContentSHA256))
			}
			httpClient := d.client.httpClient()
			downloadClient := *httpClient
			downloadClient.Timeout = 0
			resp, e := downloadClient.Do(req)
			if e != nil {
				lastErr = e
				continue
			}
			if resp.StatusCode != 200 && resp.StatusCode != 206 {
				resp.Body.Close()
				return "", fmt.Errorf("manager download returned HTTP %d", resp.StatusCode)
			}
			flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
			if resp.StatusCode == 200 {
				flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
				offset = 0
			} else if !strings.HasPrefix(resp.Header.Get("Content-Range"), "bytes "+strconv.FormatInt(offset, 10)+"-") {
				resp.Body.Close()
				return "", errors.New("invalid resumed byte range")
			}
			out, e := os.OpenFile(partPath, flags, 0600)
			if e != nil {
				resp.Body.Close()
				return "", e
			}
			progress := &logDownloadProgress{client: d.client, runID: ws.RunID, total: manifest.ContentSize, done: offset}
			n, e := io.Copy(logdata.BudgetWriter(io.MultiWriter(out, progress), cacheDir, manifest.ContentSize-offset+1), logdata.ContextReader{Ctx: ctx, Reader: io.LimitReader(resp.Body, manifest.ContentSize-offset+1)})
			resp.Body.Close()
			ce := out.Close()
			if e == nil {
				e = ce
			}
			if e != nil {
				lastErr = e
				continue
			}
			if offset+n != manifest.ContentSize {
				lastErr = fmt.Errorf("size_mismatch: expected %d, got %d", manifest.ContentSize, offset+n)
				continue
			}
			if !verifiedLogCache(partPath, manifest) {
				_ = os.Remove(partPath)
				lastErr = errors.New("checksum_mismatch")
				continue
			}
			if e = atomicRename(partPath, cachePath); e != nil {
				return "", e
			}
			lastErr = nil
			break
		}
		if lastErr != nil {
			emit(fmt.Sprintf("    • [FAIL] 日志流式下载失败: %v\n", lastErr))
			return "", lastErr
		}
		emit(fmt.Sprintf("    • [OK] 日志流式下载完成并校验 SHA256 成功 (%d 字节)\n", manifest.ContentSize))
	} else {
		logdata.Touch(cachePath)
		d.client.trackTaskUpdate(ws.RunID, func(t *ActiveTask) { t.CurrentAction = "命中已校验日志缓存：" + manifest.SourceRelativePath })
		emit(fmt.Sprintf("    • [OK] 本地日志缓存命中: SHA256=%s... (大小: %d 字节)，直接复用本地缓存\n", shaPrefix, manifest.ContentSize))
	}
	// Independent task copy: native scripts cannot mutate or pin the shared cache.
	if err := cloneOrCopyFile(ctx, cachePath, targetPath+".part", manifest.ContentSize, ws.InputsDir); err != nil {
		_ = os.Remove(targetPath + ".part")
		return "", err
	}
	if e := atomicRename(targetPath+".part", targetPath); e != nil {
		return "", e
	}
	// Preserve immutable source time so per-task copies reuse the sparse index.
	var sourceSize, sourceNanos int64
	if _, parseErr := fmt.Sscanf(manifest.SourceVersion, "%d-%d", &sourceSize, &sourceNanos); parseErr == nil && sourceNanos > 0 {
		stamp := time.Unix(0, sourceNanos)
		_ = os.Chtimes(targetPath, stamp, stamp)
	}
	manifestBytes, _ := json.MarshalIndent(manifest, "", "  ")
	if e := os.WriteFile(filepath.Join(ws.ManifestsDir, manifest.MaterializationID+".json"), manifestBytes, 0600); e != nil {
		return "", e
	}
	// Publish convenience reference at inputs/<filename> if not conflicting, so native agents can inspect inputs/ directly
	flatTarget := filepath.Join(ws.InputsDir, filepath.Base(targetPath))
	if _, statErr := os.Stat(flatTarget); os.IsNotExist(statErr) {
		relLink := filepath.Join(manifest.MaterializationID, filepath.Base(targetPath))
		if lErr := os.Symlink(relLink, flatTarget); lErr != nil {
			if hErr := os.Link(targetPath, flatTarget); hErr != nil {
				if manifest.ContentSize <= 1<<20 {
					copyFlatInput(ctx, targetPath, flatTarget, manifest.ContentSize)
				}
			}
		}
	}
	_ = os.Chmod(targetPath, 0400)
	if _, err := os.Stat(flatTarget); err == nil {
		_ = os.Chmod(flatTarget, 0400)
	}
	emit(fmt.Sprintf("    • [OK] 放置到只读 inputs/ 目录: %s (权限 0400 安全保护)\n", cleanRel))
	// Record job association with cache file for terminal cleanup tracking
	_ = RecordJobCache(ws.BaseDir, ws.JobID, cachePath)
	return targetPath, nil
}

func copyFlatInput(ctx context.Context, src, dst string, size int64) {
	_ = cloneOrCopyFile(ctx, src, dst, size, "")
	_ = os.Chmod(dst, 0400)
}

// DownloadBundle downloads a streaming tar.gz bundle from the manager,
// extracts files to ws.InputsDir/matID/..., computes hashes, and writes individual manifests.
func (d *Downloader) DownloadBundle(ctx context.Context, ws *TaskWorkspace, req model.MaterializationBundleRequest, logFn ...func(string)) (*model.MaterializationBundleManifest, error) {
	emit := func(msg string) {
		if len(logFn) > 0 && logFn[0] != nil {
			logFn[0](msg)
		}
	}
	if ws == nil {
		return nil, errors.New("workspace is nil")
	}

	requestURL := fmt.Sprintf("%s/api/diagnosis/client/materializations/bundle", strings.TrimRight(d.client.ManagerURL, "/"))
	bodyBytes, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, requestURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Authorization", "Bearer "+d.client.Token)
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Job-ID", req.JobID)
	if d.client.TargetManagerURL != "" {
		httpReq.Header.Set("X-Target-Manager", d.client.TargetManagerURL)
	}

	httpClient := d.client.httpClient()
	downloadClient := *httpClient
	downloadClient.Timeout = 0

	emit(fmt.Sprintf("  • 向管理端发起组件整包流式打包请求 (文件数: %d 项, 最大预算: %d 字节)...\n", len(req.Files), req.MaxTotalBytes))
	resp, err := downloadClient.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("bundle request failed: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusMethodNotAllowed {
		return nil, errors.New("bundle_not_supported")
	}
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return nil, fmt.Errorf("bundle download returned HTTP %d: %s", resp.StatusCode, string(body))
	}

	gzReader, err := gzip.NewReader(resp.Body)
	if err != nil {
		return nil, fmt.Errorf("gzip reader error: %w", err)
	}
	defer gzReader.Close()
	tarReader := tar.NewReader(gzReader)

	// Pre-reserve total quota in cache / workspace
	if req.MaxTotalBytes > 0 {
		_ = logdata.ReserveBatch(ws.InputsDir, req.MaxTotalBytes)
	}

	var bundleManifest *model.MaterializationBundleManifest
	fileCount := 0

	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		hdr, err := tarReader.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("corrupted bundle tar stream: %w", err)
		}

		cleanName := filepath.Clean(hdr.Name)
		if strings.HasPrefix(cleanName, "..") || filepath.IsAbs(cleanName) {
			continue
		}

		if cleanName == "bundle-manifest.json" {
			data, rErr := io.ReadAll(io.LimitReader(tarReader, 4<<20))
			if rErr != nil {
				return nil, fmt.Errorf("reading bundle manifest failed: %w", rErr)
			}
			var bm model.MaterializationBundleManifest
			if uErr := json.Unmarshal(data, &bm); uErr != nil {
				return nil, fmt.Errorf("parsing bundle manifest failed: %w", uErr)
			}
			bundleManifest = &bm
			_ = os.WriteFile(filepath.Join(ws.ManifestsDir, "bundle-manifest.json"), data, 0600)
			continue
		}

		if hdr.Typeflag == tar.TypeDir {
			_ = os.MkdirAll(filepath.Join(ws.RootDir, cleanName), 0700)
			continue
		}

		targetPath := filepath.Join(ws.RootDir, cleanName)
		if err := os.MkdirAll(filepath.Dir(targetPath), 0700); err != nil {
			return nil, fmt.Errorf("creating directory for bundle entry: %w", err)
		}

		out, err := os.OpenFile(targetPath, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
		if err != nil {
			return nil, fmt.Errorf("opening bundle entry file: %w", err)
		}

		h := sha256.New()
		progress := &logDownloadProgress{client: d.client, runID: ws.RunID, total: hdr.Size}
		writer := io.MultiWriter(out, h, progress)
		copied, copyErr := io.Copy(writer, tarReader)
		out.Close()
		if copyErr != nil {
			return nil, fmt.Errorf("writing bundle entry %s failed: %w", cleanName, copyErr)
		}

		// Hardlink or symlink convenience reference in inputs/
		flatTarget := filepath.Join(ws.InputsDir, filepath.Base(targetPath))
		if _, statErr := os.Stat(flatTarget); os.IsNotExist(statErr) {
			relLink := filepath.Join(filepath.Base(filepath.Dir(targetPath)), filepath.Base(targetPath))
			if lErr := os.Symlink(relLink, flatTarget); lErr != nil {
				if hErr := os.Link(targetPath, flatTarget); hErr != nil {
					if copied <= 1<<20 {
						copyFlatInput(ctx, targetPath, flatTarget, copied)
					}
				}
			}
		}

		_ = os.Chmod(targetPath, 0400)
		if _, err := os.Stat(flatTarget); err == nil {
			_ = os.Chmod(flatTarget, 0400)
		}
		fileCount++
	}

	if bundleManifest != nil {
		for _, entry := range bundleManifest.Entries {
			mBytes, _ := json.MarshalIndent(entry, "", "  ")
			_ = os.WriteFile(filepath.Join(ws.ManifestsDir, entry.MaterializationID+".json"), mBytes, 0600)
		}
	}

	emit(fmt.Sprintf("  • [OK] 组件整包流式接收并解包完成: 提取 %d 项文件至 inputs/\n", fileCount))
	return bundleManifest, nil
}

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

var logDownloadKeyedMu keyedMutex

type verifiedCacheEntry struct {
	size    int64
	modTime int64
	sha256  string
}

var (
	verifiedCacheMu sync.RWMutex
	verifiedCache   = make(map[string]verifiedCacheEntry)
)

func verifiedLogCacheFullSHA(path string, m model.MaterializationManifest) (bool, int64, int64) {
	f, e := os.Open(path)
	if e != nil {
		return false, 0, 0
	}
	defer f.Close()
	i, e := f.Stat()
	if e != nil || i.Size() != m.ContentSize {
		return false, 0, 0
	}
	h := sha256.New()
	if _, e = io.Copy(h, f); e != nil {
		return false, 0, 0
	}
	if !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), m.ContentSHA256) {
		return false, 0, 0
	}
	return true, i.Size(), i.ModTime().UnixNano()
}

func verifiedLogCache(path string, m model.MaterializationManifest) bool {
	if m.ContentSHA256 == "" || m.ContentSize < 0 {
		return false
	}
	i, e := os.Stat(path)
	if e != nil || i.Size() != m.ContentSize {
		verifiedCacheMu.Lock()
		delete(verifiedCache, path)
		verifiedCacheMu.Unlock()
		return false
	}
	modNano := i.ModTime().UnixNano()
	verifiedCacheMu.RLock()
	entry, ok := verifiedCache[path]
	verifiedCacheMu.RUnlock()
	if ok && entry.size == i.Size() && entry.modTime == modNano && strings.EqualFold(entry.sha256, m.ContentSHA256) {
		return true
	}
	valid, size, mt := verifiedLogCacheFullSHA(path, m)
	if valid {
		verifiedCacheMu.Lock()
		verifiedCache[path] = verifiedCacheEntry{size: size, modTime: mt, sha256: m.ContentSHA256}
		verifiedCacheMu.Unlock()
		return true
	}
	verifiedCacheMu.Lock()
	delete(verifiedCache, path)
	verifiedCacheMu.Unlock()
	return false
}

type logDownloadProgress struct {
	client      *Client
	runID       string
	total, done int64
	last        time.Time
}

func (p *logDownloadProgress) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if time.Since(p.last) > time.Second {
		p.last = time.Now()
		p.client.trackTaskUpdate(p.runID, func(t *ActiveTask) {
			t.CurrentAction = fmt.Sprintf("日志下载与续传：%d / %d bytes", p.done, p.total)
		})
	}
	return len(b), nil
}
