package manager

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/rules"
)

// sseStreamer 企业级并发安全 SSE 流式通信管理器
// 1. 自动清除底层连接写超时 (SetWriteDeadline)，防止长流被服务端或网关硬断 (杜绝 60s network error)
// 2. 注入标准防代理缓冲头 (X-Accel-Buffering: no, Cache-Control: no-cache, no-transform)
// 3. 并发安全 Flush 保护，支持后台周期性发送 : keepalive 心跳帧，杜绝反代与中间网关静默超时断开
type sseStreamer struct {
	w       http.ResponseWriter
	flusher http.Flusher
	rc      *http.ResponseController
	mu      sync.Mutex
}

func newSSEStreamer(w http.ResponseWriter) (*sseStreamer, error) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return nil, fmt.Errorf("当前连接不支持流式输出 (Streaming unsupported)")
	}

	rc := http.NewResponseController(w)
	_ = rc.SetWriteDeadline(time.Time{}) // 抹除连接级写超时，支持长时间深度推演

	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache, no-transform")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")

	return &sseStreamer{
		w:       w,
		flusher: flusher,
		rc:      rc,
	}, nil
}

func (s *sseStreamer) WriteData(payload interface{}) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.rc != nil {
		_ = s.rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
	}

	dataBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.w, "data: %s\n\n", dataBytes); err != nil {
		return err
	}
	s.flusher.Flush()
	return nil
}

func (s *sseStreamer) WriteHeartbeat() error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.rc != nil {
		_ = s.rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
	}

	if _, err := fmt.Fprintf(s.w, ": keepalive\n\n"); err != nil {
		return err
	}
	s.flusher.Flush()
	return nil
}

// WriteNamedEvent 按照标准 SSE 协议规范发送带有命名 event 的数据帧
func (s *sseStreamer) WriteNamedEvent(event string, payload interface{}) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.rc != nil {
		_ = s.rc.SetWriteDeadline(time.Now().Add(15 * time.Second))
	}

	dataBytes, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(s.w, "event: %s\ndata: %s\n\n", event, dataBytes); err != nil {
		return err
	}
	s.flusher.Flush()
	return nil
}

// StartHeartbeat 开启后台心跳发送协程 (默认每 15 秒发送一次 SSE 保持注释帧)，返回停止清理闭包
func (s *sseStreamer) StartHeartbeat(ctx context.Context, interval time.Duration) func() {
	if interval <= 0 {
		interval = 15 * time.Second
	}
	done := make(chan struct{})
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-done:
				return
			case <-ticker.C:
				_ = s.WriteHeartbeat()
			}
		}
	}()
	return func() {
		select {
		case <-done:
		default:
			close(done)
		}
	}
}

func (s *Server) handleAIDiagnosisStream(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	archiveID := r.URL.Query().Get("archive_id")
	if archiveID == "" {
		archiveID = strings.TrimPrefix(r.URL.Path, "/api/reports/ai-stream/")
	}
	archiveID = strings.TrimSpace(archiveID)

	archive, err := s.store.GetArchive(archiveID)
	if err != nil {
		http.Error(w, "归档日志不存在", http.StatusNotFound)
		return
	}
	_ = archive

	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持触发 AI 分析", http.StatusForbidden)
		return
	}

	report, err := s.store.GetReport(archiveID)
	if err != nil || report == nil {
		http.Error(w, "该日志尚未完成基础规则诊断，请等待解包与规则初筛完成", http.StatusBadRequest)
		return
	}

	streamer, err := newSSEStreamer(w)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	stopHeartbeat := streamer.StartHeartbeat(r.Context(), 15*time.Second)
	defer stopHeartbeat()

	cfg, _ := s.aiSvc.GetEffectiveConfig(currentUser.Username)
	_ = streamer.WriteData(map[string]interface{}{
		"type":       "start",
		"archive_id": archiveID,
		"model":      cfg.Model,
		"provider":   cfg.Provider,
	})

	result, err := s.aiSvc.StreamAnalyzeReportForUser(r.Context(), currentUser.Username, report, func(chunk string) error {
		return streamer.WriteData(map[string]interface{}{
			"type":  "chunk",
			"chunk": chunk,
		})
	})

	if err != nil && result == nil {
		_ = streamer.WriteData(map[string]interface{}{
			"type":  "error",
			"error": err.Error(),
		})
		return
	}

	// 将 AI 分析结果持久化到诊断报告中
	report.AIAnalysis = result
	_ = s.store.SaveReport(report)

	_ = streamer.WriteData(map[string]interface{}{
		"type":   "done",
		"result": result,
	})
}

// resolveSingleLogFile 为单文件 AI 分析解析并准备本地可读取的日志文件全路径
// 支持：
// 1. 路径规范化 (自动去除 leading slashes/dots，防止 filepath.IsAbs 误判)
// 2. 路径穿越与安全防护 (model.IsSafeSubpath)
// 3. 远程 Worker 节点存储感知：若归档包分配在远程节点，自动通过 Worker Storage 接口下载到本地临时文件
// 4. 本地 ExtractPath 容错与回退：若 ExtractPath 不存在或被清除，自动尝试使用 GetUserExtractDir 或解压原归档包
// 5. 单层包裹目录或路径前缀自适应纠偏：若直接拼接不存在，在 ExtractPath 下匹配单层目录或文件相对路径
func (s *Server) resolveSingleLogFile(ctx context.Context, archive *model.LogArchive, rawFilePath string) (string, string, func(), error) {
	localPath, cleanRelPath, _, _, cleanup, err := s.resolveSingleLogFileWithMeta(ctx, archive, rawFilePath, "", 0)
	return localPath, cleanRelPath, cleanup, err
}

func (s *Server) resolveSingleLogFileWithMeta(
	ctx context.Context,
	archive *model.LogArchive,
	rawFilePath string,
	expectedVersion string,
	expectedSize int64,
) (string, string, string, int64, func(), error) {
	if archive == nil {
		return "", "", "", 0, nil, fmt.Errorf("归档日志不存在")
	}

	cleanRelPath := filepath.Clean(rawFilePath)
	for strings.HasPrefix(cleanRelPath, "/") || strings.HasPrefix(cleanRelPath, "\\") || strings.HasPrefix(cleanRelPath, "./") {
		cleanRelPath = strings.TrimPrefix(cleanRelPath, "/")
		cleanRelPath = strings.TrimPrefix(cleanRelPath, "\\")
		cleanRelPath = strings.TrimPrefix(cleanRelPath, "./")
		cleanRelPath = filepath.Clean(cleanRelPath)
	}

	if cleanRelPath == "" || cleanRelPath == "." || strings.HasPrefix(cleanRelPath, "..") || filepath.IsAbs(cleanRelPath) {
		return "", "", "", 0, nil, fmt.Errorf("非法的文件路径参数")
	}

	// 1. 远程 Worker 存储感知
	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		remoteURL := fmt.Sprintf("http://%s:%d/api/worker/storage/download-file?path=%s&extract_path=%s",
			archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(cleanRelPath), url.QueryEscape(archive.ExtractPath))
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, remoteURL, nil)
		if err != nil {
			return "", "", "", 0, nil, fmt.Errorf("创建远程日志拉取请求失败: %w", err)
		}
		req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		client := s.httpClient
		if client == nil {
			client = s.controlClient
		}
		if client == nil {
			client = &http.Client{Timeout: 30 * time.Second}
		}
		resp, err := client.Do(req)
		if err != nil {
			return "", "", "", 0, nil, fmt.Errorf("无法连接远程存储节点拉取日志: %w", err)
		}
		defer resp.Body.Close()

		if resp.StatusCode == http.StatusNotFound {
			return "", "", "", 0, nil, fmt.Errorf("日志文件不存在或为目录: %s", cleanRelPath)
		}
		if resp.StatusCode != http.StatusOK {
			b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			return "", "", "", 0, nil, fmt.Errorf("从存储节点获取日志失败 (HTTP %d): %s", resp.StatusCode, string(b))
		}

		// 检查远程节点 GET 返回的元数据，防范 TOCTOU 变更与缓存投毒
		remoteNanoStr := resp.Header.Get("X-File-ModTime-Nano")
		remoteSizeStr := resp.Header.Get("X-File-Size")
		if expectedVersion != "" && remoteNanoStr != "" && remoteSizeStr != "" {
			actualVersion := fmt.Sprintf("%s_%s", remoteSizeStr, remoteNanoStr)
			if actualVersion != expectedVersion {
				return "", "", "", 0, nil, fmt.Errorf("远程日志在下载期间发生变更 (HEAD 预期版本 %s, GET 实际版本 %s)，已拒绝以防缓存投毒", expectedVersion, actualVersion)
			}
		}
		if expectedSize > 0 && remoteSizeStr != "" {
			if parsedSize, pErr := strconv.ParseInt(remoteSizeStr, 10, 64); pErr == nil && parsedSize > 0 {
				if parsedSize != expectedSize {
					return "", "", "", 0, nil, fmt.Errorf("远程日志在下载期间文件大小发生突变 (HEAD 预期 %d 字节, GET 实际 %d 字节)，已拒绝", expectedSize, parsedSize)
				}
			}
		}

		ctrl := s.getAdmissionController()
		if expectedSize > ctrl.limits.MaxInputBytes {
			return "", "", "", 0, nil, fmt.Errorf("%w: 日志文件大小 (%d 字节) 超过最大输入限制 (%d 字节)", ErrInputTooLarge, expectedSize, ctrl.limits.MaxInputBytes)
		}

		tracker := ctrl.AcquireTempTracker()
		baseName := filepath.Base(cleanRelPath)
		if baseName == "" || baseName == "." {
			baseName = "single_log.log"
		}
		tmpFile, err := os.CreateTemp("", "single_file_ai_*_"+baseName)
		if err != nil {
			tracker.Release()
			return "", "", "", 0, nil, fmt.Errorf("创建本地临时文件失败: %w", err)
		}
		tmpPath := tmpFile.Name()
		var cleanupOnce sync.Once
		cleanup := func() {
			cleanupOnce.Do(func() {
				tracker.Release()
				_ = os.Remove(tmpPath)
			})
		}

		// 计算内容哈希作为旧 Worker 回退指纹
		hasher := sha256.New()
		multiWriter := io.MultiWriter(tmpFile, hasher)

		buf := make([]byte, 64*1024)
		var written int64
		var copyErr error
		for {
			nr, rErr := resp.Body.Read(buf)
			if nr > 0 {
				if written+int64(nr) > ctrl.limits.MaxInputBytes {
					copyErr = fmt.Errorf("%w: 日志文件传输大小已超过最大输入限制 (%d 字节)", ErrInputTooLarge, ctrl.limits.MaxInputBytes)
					break
				}
				if tErr := tracker.AddBytes(int64(nr)); tErr != nil {
					copyErr = fmt.Errorf("%w: 本地临时空间配额超限 (%v)", ErrTempExhausted, tErr)
					break
				}
				nw, wErr := multiWriter.Write(buf[:nr])
				if nw > 0 {
					written += int64(nw)
				}
				if wErr != nil {
					copyErr = wErr
					break
				}
			}
			if rErr != nil {
				if rErr != io.EOF {
					copyErr = rErr
				}
				break
			}
		}
		_ = tmpFile.Close()
		if copyErr != nil {
			cleanup()
			return "", "", "", 0, nil, fmt.Errorf("缓存远程日志内容失败: %w", copyErr)
		}

		if expectedSize > 0 && written != expectedSize {
			cleanup()
			return "", "", "", 0, nil, fmt.Errorf("远程日志实际传输字节数与元数据不一致 (预期 %d, 实际 %d)", expectedSize, written)
		}

		var targetModNano int64
		if remoteNanoStr != "" {
			if n, pErr := strconv.ParseInt(remoteNanoStr, 10, 64); pErr == nil && n > 0 {
				targetModNano = n
			}
		}

		fileSize := written
		var fileVersion string
		if targetModNano > 0 && remoteSizeStr != "" {
			fileVersion = fmt.Sprintf("%s_%s", remoteSizeStr, remoteNanoStr)
			t := time.Unix(0, targetModNano)
			_ = os.Chtimes(tmpPath, t, t)
		} else {
			// 旧 Worker 回退：以内容 SHA-256 前 16 字符作为稳定的内容指纹
			sum := hasher.Sum(nil)
			fileVersion = "content_" + hex.EncodeToString(sum[:8])
		}

		return tmpPath, cleanRelPath, fileVersion, fileSize, cleanup, nil
	}

	// 2. 本地解包目录解析与只读定位
	extractDir := archive.ExtractPath
	if extractDir == "" && s.store != nil {
		extractDir = s.store.GetUserExtractDir(archive.Username, archive.ID)
	}

	if extractDir == "" {
		return "", "", "", 0, nil, fmt.Errorf("该日志尚未解包或解包目录不存在，请在归档列表重新触发解压")
	}

	cleanBaseDir := filepath.Clean(extractDir)
	if fi, err := os.Stat(cleanBaseDir); err != nil || !fi.IsDir() {
		return "", "", "", 0, nil, fmt.Errorf("归档日志解包目录不存在或已被清理，请在归档列表点击【重新解压】后重试")
	}

	candidatePath := filepath.Join(cleanBaseDir, cleanRelPath)
	if !model.IsSafeSubpath(cleanBaseDir, candidatePath) {
		return "", "", "", 0, nil, fmt.Errorf("跨目录越权访问被阻止")
	}

	checkLocalFileSize := func(fi os.FileInfo) error {
		ctrl := s.getAdmissionController()
		if fi.Size() > ctrl.limits.MaxInputBytes {
			return fmt.Errorf("%w: 日志文件大小 (%d 字节) 超过最大输入限制 (%d 字节)", ErrInputTooLarge, fi.Size(), ctrl.limits.MaxInputBytes)
		}
		return nil
	}

	if fi, err := os.Stat(candidatePath); err == nil && !fi.IsDir() {
		if err := checkLocalFileSize(fi); err != nil {
			return "", "", "", 0, nil, err
		}
		fVer := fmt.Sprintf("%d_%d", fi.Size(), fi.ModTime().UnixNano())
		return candidatePath, cleanRelPath, fVer, fi.Size(), nil, nil
	}

	// 尝试多级容错定位
	// 2.1 单层包裹目录穿透
	entries, err := os.ReadDir(cleanBaseDir)
	if err == nil {
		var dirList []string
		for _, e := range entries {
			if e.IsDir() {
				dirList = append(dirList, e.Name())
			}
		}
		if len(dirList) == 1 {
			wrapperPath := filepath.Join(cleanBaseDir, dirList[0], cleanRelPath)
			if model.IsSafeSubpath(cleanBaseDir, wrapperPath) {
				if fi, err := os.Stat(wrapperPath); err == nil && !fi.IsDir() {
					if err := checkLocalFileSize(fi); err != nil {
						return "", "", "", 0, nil, err
					}
					fVer := fmt.Sprintf("%d_%d", fi.Size(), fi.ModTime().UnixNano())
					return wrapperPath, cleanRelPath, fVer, fi.Size(), nil, nil
				}
			}
		}
	}

	// 2.2 剥离第一层冗余目录名探测
	parts := strings.Split(filepath.ToSlash(cleanRelPath), "/")
	if len(parts) > 1 {
		strippedRelPath := filepath.FromSlash(strings.Join(parts[1:], "/"))
		strippedPath := filepath.Join(cleanBaseDir, strippedRelPath)
		if model.IsSafeSubpath(cleanBaseDir, strippedPath) {
			if fi, err := os.Stat(strippedPath); err == nil && !fi.IsDir() {
				if err := checkLocalFileSize(fi); err != nil {
					return "", "", "", 0, nil, err
				}
				fVer := fmt.Sprintf("%d_%d", fi.Size(), fi.ModTime().UnixNano())
				return strippedPath, cleanRelPath, fVer, fi.Size(), nil, nil
			}
		}
	}

	// 2.3 遍历目录下匹配唯一同名文件
	var matchedPath string
	matchCount := 0
	targetBase := filepath.Base(cleanRelPath)
	_ = filepath.Walk(cleanBaseDir, func(p string, fi os.FileInfo, err error) error {
		if err != nil || fi.IsDir() {
			return nil
		}
		rel, _ := filepath.Rel(cleanBaseDir, p)
		slashRel := filepath.ToSlash(rel)
		slashClean := filepath.ToSlash(cleanRelPath)
		if slashRel == slashClean || strings.HasSuffix(slashRel, "/"+slashClean) || filepath.Base(p) == targetBase {
			matchedPath = p
			matchCount++
			if matchCount > 1 {
				return filepath.SkipAll
			}
		}
		return nil
	})
	if matchCount == 1 && matchedPath != "" && model.IsSafeSubpath(cleanBaseDir, matchedPath) {
		if fi, err := os.Stat(matchedPath); err == nil && !fi.IsDir() {
			if err := checkLocalFileSize(fi); err != nil {
				return "", "", "", 0, nil, err
			}
			fVer := fmt.Sprintf("%d_%d", fi.Size(), fi.ModTime().UnixNano())
			return matchedPath, cleanRelPath, fVer, fi.Size(), nil, nil
		}
	}

	return "", "", "", 0, nil, fmt.Errorf("日志文件不存在或为目录: %s", cleanRelPath)
}

func parseStrictBoolParam(val string) (bool, bool) {
	if val == "" {
		return false, true
	}
	lower := strings.ToLower(strings.TrimSpace(val))
	if lower == "true" || lower == "1" {
		return true, true
	}
	if lower == "false" || lower == "0" {
		return false, true
	}
	return false, false
}

func isAllowedSingleFileLogLevel(lvl string) bool {
	switch strings.ToUpper(strings.TrimSpace(lvl)) {
	case "FATAL", "CRITICAL", "CRIT", "ERROR", "ERR", "WARN", "WARNING", "WRN", "INFO", "DEBUG", "TRACE", "EMERG", "PANIC":
		return true
	default:
		return false
	}
}

// replaySingleFileCache 将命中缓存的单文件推演结果以 SSE 流式完整重放
// 检查每次 streamer.WriteData 错误，如实输出真实 terminal 终态与警告
func (s *Server) replaySingleFileCache(
	ctx context.Context,
	streamer *sseStreamer,
	archiveID string,
	relPath string,
	cfg model.AIConfig,
	cachedRec *model.SingleFileAICachedRecord,
) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}

	if err := streamer.WriteData(map[string]interface{}{
		"type":       "start",
		"archive_id": archiveID,
		"file_path":  relPath,
		"model":      cfg.Model,
		"provider":   cfg.Provider,
	}); err != nil {
		return err
	}

	cachedStats := cachedRec.Stats
	cachedStats.FromCache = true
	cachedStats.ArchiveID = archiveID
	if err := streamer.WriteData(map[string]interface{}{
		"type":  "stats",
		"stats": cachedStats,
	}); err != nil {
		return err
	}

	if err := streamer.WriteData(map[string]interface{}{
		"type":   "events",
		"events": cachedRec.Events,
	}); err != nil {
		return err
	}

	if err := streamer.WriteData(map[string]interface{}{
		"type":        "llm_start",
		"is_external": strings.TrimSpace(cfg.BaseURL) != "",
		"provider":    cfg.Provider,
		"model":       cfg.Model,
		"base_url":    cfg.BaseURL,
		"prompt":      cachedRec.Prompt,
		"start_time":  time.Now().Format("15:04:05.000"),
		"from_cache":  true,
	}); err != nil {
		return err
	}

	for _, trace := range cachedRec.AgentTraces {
		if trace.Thought != "" {
			if err := streamer.WriteData(map[string]interface{}{
				"type":      "agent_thought",
				"thought":   trace.Thought,
				"hop_index": trace.HopIndex,
			}); err != nil {
				return err
			}
		}
		if trace.ToolName != "" {
			if err := streamer.WriteData(map[string]interface{}{
				"type":         "agent_action",
				"action":       trace.ToolName,
				"action_input": trace.ActionInput,
				"hop_index":    trace.HopIndex,
			}); err != nil {
				return err
			}
		}
		if trace.Observation != "" {
			if err := streamer.WriteData(map[string]interface{}{
				"type":        "agent_observation",
				"observation": trace.Observation,
				"hop_index":   trace.HopIndex,
			}); err != nil {
				return err
			}
		}
	}

	if err := streamer.WriteData(map[string]interface{}{
		"type":  "chunk",
		"chunk": cachedRec.FinalContent,
	}); err != nil {
		return err
	}

	status := cachedRec.Status
	if status == "" {
		status = "completed"
	}

	donePayload := map[string]interface{}{
		"type":              "done",
		"status":            status,
		"final_content":     cachedRec.FinalContent,
		"citation_report":   cachedRec.CitationReport,
		"coverage_warnings": cachedRec.CoverageWarnings,
		"from_cache":        true,
	}
	if cachedRec.AIAnalysis != nil {
		donePayload["analysis"] = cachedRec.AIAnalysis
	}

	return streamer.WriteData(donePayload)
}

// handleAISingleFileStream 针对单日志文件执行误报白名单过滤与全量 WARN/ERROR AI 深度推演 (SSE 流式)
func (s *Server) handleAISingleFileStream(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持触发 AI 单文件深度分析", http.StatusForbidden)
		return
	}

	// 服务器关闭检测：若 ServerContext 已取消，直接拒绝服务 (503 Service Unavailable)
	if err := s.ServerContext().Err(); err != nil {
		http.Error(w, "服务器正在关闭中", http.StatusServiceUnavailable)
		return
	}

	archiveID := strings.TrimSpace(r.URL.Query().Get("archive_id"))
	if archiveID == "" && r.Method == http.MethodPost {
		_ = r.ParseForm()
		archiveID = strings.TrimSpace(r.FormValue("archive_id"))
	}
	if archiveID == "" {
		http.Error(w, "缺少 archive_id 参数", http.StatusBadRequest)
		return
	}

	filePath := strings.TrimSpace(r.URL.Query().Get("file_path"))
	if filePath == "" && r.Method == http.MethodPost {
		filePath = strings.TrimSpace(r.FormValue("file_path"))
	}
	if filePath == "" {
		http.Error(w, "缺少 file_path 参数", http.StatusBadRequest)
		return
	}

	levelsParam := strings.TrimSpace(r.URL.Query().Get("levels"))
	if levelsParam == "" && r.Method == http.MethodPost {
		levelsParam = strings.TrimSpace(r.FormValue("levels"))
	}
	var targetLevels []string
	if levelsParam != "" {
		for _, part := range strings.Split(levelsParam, ",") {
			trimmed := strings.TrimSpace(part)
			if trimmed != "" {
				if !isAllowedSingleFileLogLevel(trimmed) {
					http.Error(w, fmt.Sprintf("未知的日志级别: %s", trimmed), http.StatusBadRequest)
					return
				}
				targetLevels = append(targetLevels, trimmed)
			}
		}
	}
	if len(targetLevels) == 0 {
		targetLevels = []string{"WARN", "WARNING", "ERROR", "CRITICAL", "FATAL"}
	}

	startTime := strings.TrimSpace(r.URL.Query().Get("start_time"))
	if startTime == "" && r.Method == http.MethodPost {
		startTime = strings.TrimSpace(r.FormValue("start_time"))
	}
	endTime := strings.TrimSpace(r.URL.Query().Get("end_time"))
	if endTime == "" && r.Method == http.MethodPost {
		endTime = strings.TrimSpace(r.FormValue("end_time"))
	}
	var st, et time.Time
	hasStart, hasEnd := false, false
	if startTime != "" {
		var ok bool
		st, ok = ai.ParseLogTimeToTime(startTime)
		if !ok {
			http.Error(w, "start_time 格式无法识别", http.StatusBadRequest)
			return
		}
		hasStart = true
	}
	if endTime != "" {
		var ok bool
		et, ok = ai.ParseLogTimeToTime(endTime)
		if !ok {
			http.Error(w, "end_time 格式无法识别", http.StatusBadRequest)
			return
		}
		hasEnd = true
	}
	if hasStart && hasEnd && et.Before(st) {
		http.Error(w, "时间范围无效: end_time 早于 start_time", http.StatusBadRequest)
		return
	}

	tailLinesStr := strings.TrimSpace(r.URL.Query().Get("tail_lines"))
	if tailLinesStr == "" && r.Method == http.MethodPost {
		tailLinesStr = strings.TrimSpace(r.FormValue("tail_lines"))
	}
	tailLines := 0
	if tailLinesStr != "" {
		var parseErr error
		tailLines, parseErr = strconv.Atoi(tailLinesStr)
		if parseErr != nil || tailLines < 0 {
			http.Error(w, "tail_lines 必须为非负整数", http.StatusBadRequest)
			return
		}
	}

	forceRefreshStr := strings.TrimSpace(r.URL.Query().Get("force_refresh"))
	if forceRefreshStr == "" && r.Method == http.MethodPost {
		forceRefreshStr = strings.TrimSpace(r.FormValue("force_refresh"))
	}
	bypassCache, okBR := parseStrictBoolParam(forceRefreshStr)
	if !okBR {
		http.Error(w, "force_refresh 必须为合法布尔值 (true/false/1/0)", http.StatusBadRequest)
		return
	}

	enableAgentHopsStr := strings.TrimSpace(r.URL.Query().Get("enable_agent_hops"))
	if enableAgentHopsStr == "" && r.Method == http.MethodPost {
		enableAgentHopsStr = strings.TrimSpace(r.FormValue("enable_agent_hops"))
	}
	enableAgentHops, okAH := parseStrictBoolParam(enableAgentHopsStr)
	if !okAH {
		http.Error(w, "enable_agent_hops 必须为合法布尔值 (true/false/1/0)", http.StatusBadRequest)
		return
	}

	maxHopsStr := strings.TrimSpace(r.URL.Query().Get("max_hops"))
	if maxHopsStr == "" && r.Method == http.MethodPost {
		maxHopsStr = strings.TrimSpace(r.FormValue("max_hops"))
	}
	maxHops := 2
	if maxHopsStr != "" {
		var parseErr error
		maxHops, parseErr = strconv.Atoi(maxHopsStr)
		if parseErr != nil || maxHops < 0 || maxHops > 10 {
			http.Error(w, "max_hops 必须为 0 到 10 之间的整数", http.StatusBadRequest)
			return
		}
	}

	// 权威归档访问鉴权：在任何文件解析、缓存读取、大模型交互之前执行
	if !s.canUserAccessArchive(currentUser, archiveID) {
		http.Error(w, "缺少目标归档访问权限或归档不存在", http.StatusForbidden)
		return
	}

	options := model.SingleFileAIScanOptions{
		ArchiveID:       archiveID,
		StartTime:       startTime,
		EndTime:         endTime,
		TailLines:       tailLines,
		BypassCache:     bypassCache,
		EnableAgentHops: enableAgentHops,
		MaxHops:         maxHops,
	}

	archive, err := s.store.GetArchive(archiveID)
	if err != nil || archive == nil {
		http.Error(w, "归档日志不存在", http.StatusNotFound)
		return
	}

	cleanRelPath := filepath.Clean(filePath)
	for strings.HasPrefix(cleanRelPath, "/") || strings.HasPrefix(cleanRelPath, "\\") || strings.HasPrefix(cleanRelPath, "./") {
		cleanRelPath = strings.TrimPrefix(cleanRelPath, "/")
		cleanRelPath = strings.TrimPrefix(cleanRelPath, "\\")
		cleanRelPath = strings.TrimPrefix(cleanRelPath, "./")
		cleanRelPath = filepath.Clean(cleanRelPath)
	}
	if cleanRelPath == "" || cleanRelPath == "." || strings.HasPrefix(cleanRelPath, "..") || filepath.IsAbs(cleanRelPath) {
		http.Error(w, "非法的文件路径参数", http.StatusBadRequest)
		return
	}

	// Phase 3a: 容量准入保护与单用户并发排队控制
	ctrl := s.getAdmissionController()
	limits := ctrl.Limits()

	// 服务器关闭检测：若 ServerContext 已取消，直接拒绝服务
	srvCtx := s.ServerContext()
	if err := srvCtx.Err(); err != nil {
		http.Error(w, "服务器正在关闭中", http.StatusServiceUnavailable)
		return
	}

	// 请求级 Overall Deadline 由准入租约严格保证，统一涵盖 queue, transfer, scan 与多轮 inference
	analysisTimeout := time.Duration(limits.TotalAnalysisTimeoutSec) * time.Second
	if analysisTimeout <= 0 {
		analysisTimeout = 600 * time.Second
	}
	streamCtx, cancelStream := context.WithTimeout(r.Context(), analysisTimeout)
	defer cancelStream()

	// 联动服务停机 Context：若服务关闭，立即中止推演任务并释放所有槽位与资源 (无 Goroutine 泄漏)
	stopAfter := context.AfterFunc(srvCtx, func() {
		cancelStream()
	})
	defer stopAfter()

	lease, aErr := ctrl.Acquire(streamCtx, currentUser.Username)
	if aErr != nil {
		if errors.Is(aErr, ErrQueueFull) || errors.Is(aErr, ErrQueueTimeout) {
			w.Header().Set("Retry-After", strconv.Itoa(limits.QueueWaitTimeoutSec))
			http.Error(w, fmt.Sprintf("单文件推演排队已满或等待超时: %v", aErr), http.StatusTooManyRequests)
			return
		}
		if srvCtx.Err() != nil {
			http.Error(w, "服务器正在关闭中", http.StatusServiceUnavailable)
			return
		}
		if errors.Is(aErr, context.Canceled) || streamCtx.Err() != nil {
			http.Error(w, "推演任务排队已被取消或超时", http.StatusRequestTimeout)
			return
		}
		http.Error(w, fmt.Sprintf("任务准入失败: %v", aErr), http.StatusInternalServerError)
		return
	}
	defer lease.Release()

	// 统一配置扫描 CPU 约束
	options.MaxScanCPU = limits.MaxScanCPU

	cfg, _ := s.aiSvc.GetEffectiveConfig(currentUser.Username)

	var expectedVersion string
	var expectedSize int64
	var fullPath string
	var fileVersion string
	var fileSize int64
	var cleanup func()

	// 远程 Worker 存储感知
	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		remoteURL := fmt.Sprintf("http://%s:%d/api/worker/storage/download-file?path=%s&extract_path=%s",
			archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(cleanRelPath), url.QueryEscape(archive.ExtractPath))
		headReq, hErr := http.NewRequestWithContext(streamCtx, http.MethodHead, remoteURL, nil)
		if hErr == nil {
			headReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
			client := s.httpClient
			if client == nil {
				client = s.controlClient
			}
			if client == nil {
				client = &http.Client{Timeout: 30 * time.Second}
			}
			headResp, headErr := client.Do(headReq)
			if headErr == nil {
				defer headResp.Body.Close()
				if headResp.StatusCode == http.StatusNotFound {
					http.Error(w, fmt.Sprintf("日志文件不存在或为目录: %s", cleanRelPath), http.StatusNotFound)
					return
				}
				if headResp.StatusCode == http.StatusOK {
					sizeStr := headResp.Header.Get("X-File-Size")
					modNanoStr := headResp.Header.Get("X-File-ModTime-Nano")
					if sizeStr != "" && modNanoStr != "" {
						rSize, _ := strconv.ParseInt(sizeStr, 10, 64)
						expectedSize = rSize
						expectedVersion = fmt.Sprintf("%s_%s", sizeStr, modNanoStr)
						options.FileVersion = expectedVersion
						options.FileSize = expectedSize

						if expectedSize > limits.MaxInputBytes {
							http.Error(w, fmt.Sprintf("远程日志文件大小 (%d 字节) 超过最大输入限制 (%d 字节)", expectedSize, limits.MaxInputBytes), http.StatusRequestEntityTooLarge)
							return
						}

						if !bypassCache && s.aiSvc != nil {
							cacheKey := s.aiSvc.BuildInferenceCacheIdentity(currentUser.Username, archiveID, cleanRelPath, expectedVersion, targetLevels, options)
							if cachedRec, hit := s.aiSvc.GetCachedRecord(cacheKey); hit && cachedRec != nil {
								if streamCtx.Err() != nil {
									return
								}
								streamer, sErr := newSSEStreamer(w)
								if sErr != nil {
									http.Error(w, sErr.Error(), http.StatusInternalServerError)
									return
								}
								stopHb := streamer.StartHeartbeat(streamCtx, 15*time.Second)
								defer stopHb()

								_ = s.replaySingleFileCache(streamCtx, streamer, archiveID, cleanRelPath, cfg, cachedRec)
								return
							}
						}
					}
				}
			}
		}

		// Phase 3a: 优先调用 Worker 节点就地结构化扫描 RPC，完全免去大文件 GET 下载与本地临时文件创建
		var ruleVer string
		if s.aiSvc != nil {
			ruleVer = s.aiSvc.GetEffectiveRuleVersion()
		}
		options.RuleVersion = ruleVer

		scanReqBody := model.WorkerScanFileRequest{
			ArchiveID:       archiveID,
			ExtractPath:     archive.ExtractPath,
			FilePath:        cleanRelPath,
			TargetLevels:    targetLevels,
			MaxEvents:       150,
			ExpectedVersion: expectedVersion,
			ExpectedSize:    expectedSize,
			RuleVersion:     ruleVer,
			Options:         options,
		}
		if s.store != nil {
			if nRules, _ := s.store.GetAINoiseRules(); nRules != nil {
				scanReqBody.NoiseRules = nRules
			}
			if fRules, _ := s.store.ListRules(); fRules != nil {
				scanReqBody.FaultRules = fRules
			}
		}
		scanBodyBytes, _ := json.Marshal(scanReqBody)
		scanURL := fmt.Sprintf("http://%s:%d/api/worker/storage/scan-file", archive.StorageNodeIP, archive.StorageNodePort)
		scanReq, sReqErr := http.NewRequestWithContext(streamCtx, http.MethodPost, scanURL, bytes.NewReader(scanBodyBytes))
		if sReqErr != nil {
			http.Error(w, fmt.Sprintf("构造扫描请求失败: %v", sReqErr), http.StatusInternalServerError)
			return
		}
		scanReq.Header.Set("Content-Type", "application/json")
		scanReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		client := s.httpClient
		if client == nil {
			client = s.controlClient
		}
		if client == nil {
			client = &http.Client{Timeout: 30 * time.Second}
		}
		scanResp, scanErr := client.Do(scanReq)
		if scanErr != nil {
			// 网络通信或传输错误坚决不静默回退全量下载！
			http.Error(w, fmt.Sprintf("无法连接远程 Worker 节点扫描接口: %v", scanErr), http.StatusBadGateway)
			return
		}
		defer scanResp.Body.Close()

		workerScanSucceeded := false
		if scanResp.StatusCode == http.StatusOK {
			maxResultBytes := limits.MaxResultSizeBytes
			if maxResultBytes <= 0 {
				maxResultBytes = 10 * 1024 * 1024
			}
			bodyBytes, readErr := io.ReadAll(io.LimitReader(scanResp.Body, maxResultBytes+1))
			if readErr != nil {
				http.Error(w, fmt.Sprintf("读取 Worker 扫描响应失败: %v", readErr), http.StatusBadGateway)
				return
			}
			if int64(len(bodyBytes)) > maxResultBytes {
				http.Error(w, fmt.Sprintf("Worker 节点扫描响应体积超出最大限制 (%d 字节)", maxResultBytes), http.StatusBadGateway)
				return
			}
			var scanData model.WorkerScanFileResponse
			dec := json.NewDecoder(bytes.NewReader(bodyBytes))
			if decErr := dec.Decode(&scanData); decErr != nil || scanData.Stats == nil {
				http.Error(w, "Worker 节点返回的扫描响应格式损坏或缺少 Stats", http.StatusBadGateway)
				return
			}
			var trailing interface{}
			if err := dec.Decode(&trailing); err != io.EOF {
				http.Error(w, "Worker 节点返回的扫描响应包含非法额外尾部数据", http.StatusBadGateway)
				return
			}
			if strings.TrimSpace(scanData.FileVersion) == "" {
				http.Error(w, "Worker 节点返回的文件版本指纹为空", http.StatusBadGateway)
				return
			}
			if scanData.FileSize < 0 || scanData.FileSize > limits.MaxInputBytes {
				http.Error(w, fmt.Sprintf("Worker 节点返回的文件大小 (%d 字节) 非法或超出最大输入限制 (%d 字节)", scanData.FileSize, limits.MaxInputBytes), http.StatusRequestEntityTooLarge)
				return
			}
			if expectedVersion != "" && scanData.FileSize != expectedSize {
				http.Error(w, fmt.Sprintf("Worker 返回的文件大小与元数据不一致 (期望: %d, 实际: %d)", expectedSize, scanData.FileSize), http.StatusConflict)
				return
			}
			if expectedVersion != "" && scanData.FileVersion != expectedVersion {
				http.Error(w, fmt.Sprintf("Worker 返回的文件版本与元数据不一致 (期望: %s, 实际: %s)", expectedVersion, scanData.FileVersion), http.StatusConflict)
				return
			}
			if cleanRelPath == "" || cleanRelPath != filepath.Clean(cleanRelPath) {
				http.Error(w, "非法的日志相对路径", http.StatusBadRequest)
				return
			}
			if len(scanData.Events) > 300 {
				http.Error(w, "Worker 节点返回的事件数量超出安全上限", http.StatusBadGateway)
				return
			}
			if scanReqBody.RuleVersion != "" && scanData.RuleVersion != "" && scanData.RuleVersion != scanReqBody.RuleVersion {
				http.Error(w, fmt.Sprintf("Worker 节点扫描规则版本 (%s) 与请求版本 (%s) 不一致", scanData.RuleVersion, scanReqBody.RuleVersion), http.StatusConflict)
				return
			}
			if scanData.RuleVersion != "" && scanData.Stats.RuleVersion == "" {
				scanData.Stats.RuleVersion = scanData.RuleVersion
			}
			options.PrecomputedStats = scanData.Stats
			options.PrecomputedEvents = scanData.Events
			options.FileVersion = scanData.FileVersion
			options.FileSize = scanData.FileSize
			options.RuleVersion = scanData.RuleVersion
			fileVersion = scanData.FileVersion
			fileSize = scanData.FileSize
			workerScanSucceeded = true
		} else if scanResp.StatusCode == http.StatusNotFound {
			if scanResp.Header.Get("X-Worker-Scan-Supported") == "true" {
				http.Error(w, fmt.Sprintf("远程 Worker 节点未找到日志文件: %s", cleanRelPath), http.StatusNotFound)
				return
			}
			// 仅当老版本 Worker 未实现 /scan-file 接口 (无 X-Worker-Scan-Supported 响应头且返回 404) 时，才安全回退至下载
			workerScanSucceeded = false
		} else if scanResp.StatusCode == http.StatusUnauthorized {
			http.Error(w, "Worker 节点集群通信凭证无效或未授权", http.StatusUnauthorized)
			return
		} else if scanResp.StatusCode == http.StatusForbidden {
			http.Error(w, "Worker 节点拒绝访问路径 (越权或路径不合法)", http.StatusForbidden)
			return
		} else if scanResp.StatusCode == http.StatusRequestEntityTooLarge {
			http.Error(w, "日志文件大小超出 Worker 处理限制", http.StatusRequestEntityTooLarge)
			return
		} else if scanResp.StatusCode == http.StatusConflict {
			b, _ := io.ReadAll(io.LimitReader(scanResp.Body, 1024))
			http.Error(w, fmt.Sprintf("日志源文件在 Worker 节点上发生冲突: %s", string(b)), http.StatusConflict)
			return
		} else if scanResp.StatusCode == http.StatusTooManyRequests {
			http.Error(w, "Worker 节点扫描任务并发已达上限", http.StatusTooManyRequests)
			return
		} else {
			b, _ := io.ReadAll(io.LimitReader(scanResp.Body, 4096))
			http.Error(w, fmt.Sprintf("Worker 节点扫描执行失败 (HTTP %d): %s", scanResp.StatusCode, string(b)), http.StatusInternalServerError)
			return
		}

		if !workerScanSucceeded {
			// 老版本 Worker 安全回退：执行有界下载
			var resolveErr error
			fullPath, cleanRelPath, fileVersion, fileSize, cleanup, resolveErr = s.resolveSingleLogFileWithMeta(streamCtx, archive, filePath, expectedVersion, expectedSize)
			if resolveErr != nil {
				if errors.Is(resolveErr, ErrInputTooLarge) || errors.Is(resolveErr, ErrTempExhausted) ||
					strings.Contains(resolveErr.Error(), "超过最大输入限制") || strings.Contains(resolveErr.Error(), "配额已耗尽") {
					http.Error(w, resolveErr.Error(), http.StatusRequestEntityTooLarge)
					return
				}
				if strings.Contains(resolveErr.Error(), "非法") || strings.Contains(resolveErr.Error(), "越权") {
					http.Error(w, resolveErr.Error(), http.StatusBadRequest)
					return
				}
				if strings.Contains(resolveErr.Error(), "不存在") || strings.Contains(resolveErr.Error(), "目录") {
					http.Error(w, resolveErr.Error(), http.StatusNotFound)
					return
				}
				http.Error(w, resolveErr.Error(), http.StatusInternalServerError)
				return
			}
			if cleanup != nil {
				defer cleanup()
			}
		}
	} else {
		// 本地解压路径解析
		var resolveErr error
		fullPath, cleanRelPath, fileVersion, fileSize, cleanup, resolveErr = s.resolveSingleLogFileWithMeta(streamCtx, archive, filePath, expectedVersion, expectedSize)
		if resolveErr != nil {
			if errors.Is(resolveErr, ErrInputTooLarge) || errors.Is(resolveErr, ErrTempExhausted) ||
				strings.Contains(resolveErr.Error(), "超过最大输入限制") || strings.Contains(resolveErr.Error(), "配额已耗尽") {
				http.Error(w, resolveErr.Error(), http.StatusRequestEntityTooLarge)
				return
			}
			if strings.Contains(resolveErr.Error(), "非法") || strings.Contains(resolveErr.Error(), "越权") {
				http.Error(w, resolveErr.Error(), http.StatusBadRequest)
				return
			}
			if strings.Contains(resolveErr.Error(), "不存在") || strings.Contains(resolveErr.Error(), "目录") {
				http.Error(w, resolveErr.Error(), http.StatusNotFound)
				return
			}
			http.Error(w, resolveErr.Error(), http.StatusInternalServerError)
			return
		}
		if cleanup != nil {
			defer cleanup()
		}
	}

	options.FileVersion = fileVersion
	options.FileSize = fileSize

	// 若本地解压定位或旧 Worker 回退计算出指纹，再次执行推理缓存预检
	if !bypassCache && s.aiSvc != nil && fileVersion != "" {
		cacheKey := s.aiSvc.BuildInferenceCacheIdentity(currentUser.Username, archiveID, cleanRelPath, fileVersion, targetLevels, options)
		if cachedRec, hit := s.aiSvc.GetCachedRecord(cacheKey); hit && cachedRec != nil {
			if streamCtx.Err() != nil {
				return
			}
			streamer, sErr := newSSEStreamer(w)
			if sErr != nil {
				http.Error(w, sErr.Error(), http.StatusInternalServerError)
				return
			}
			stopHb := streamer.StartHeartbeat(streamCtx, 15*time.Second)
			defer stopHb()

			_ = s.replaySingleFileCache(streamCtx, streamer, archiveID, cleanRelPath, cfg, cachedRec)
			return
		}
	}

	streamer, err := newSSEStreamer(w)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	stopHeartbeat := streamer.StartHeartbeat(streamCtx, 15*time.Second)
	defer stopHeartbeat()

	cfg, _ = s.aiSvc.GetEffectiveConfig(currentUser.Username)
	startPayload := map[string]interface{}{
		"type":       "start",
		"archive_id": archiveID,
		"file_path":  cleanRelPath,
		"model":      cfg.Model,
		"provider":   cfg.Provider,
	}
	_ = streamer.WriteData(startPayload)

	onStats := func(stats model.SingleFileAIScanStats) error {
		stats.ArchiveID = archiveID
		payload := map[string]interface{}{
			"type":  "stats",
			"stats": stats,
		}
		return streamer.WriteData(payload)
	}

	onEvents := func(events []ai.SingleFileEvent) error {
		payload := map[string]interface{}{
			"type":   "events",
			"events": events,
		}
		return streamer.WriteData(payload)
	}

	onLLMStart := func(info ai.SingleFileLLMStartInfo) error {
		payload := map[string]interface{}{
			"type":        "llm_start",
			"is_external": info.IsExternal,
			"provider":    info.Provider,
			"model":       info.Model,
			"base_url":    info.BaseURL,
			"prompt":      info.Prompt,
			"start_time":  time.Now().Format("15:04:05.000"),
			"from_cache":  info.FromCache,
		}
		return streamer.WriteData(payload)
	}

	onAgentThought := func(thought string, hop int) error {
		payload := map[string]interface{}{
			"type":    "agent_thought",
			"thought": thought,
			"hop":     hop,
		}
		return streamer.WriteData(payload)
	}

	onAgentAction := func(action, input string, hop int) error {
		payload := map[string]interface{}{
			"type":   "agent_action",
			"action": action,
			"input":  input,
			"hop":    hop,
		}
		return streamer.WriteData(payload)
	}

	onAgentObservation := func(observation string, hop int) error {
		payload := map[string]interface{}{
			"type":        "agent_observation",
			"observation": observation,
			"hop":         hop,
		}
		return streamer.WriteData(payload)
	}

	var accumulatedResultBytes int64
	maxResultBytes := limits.MaxResultSizeBytes
	if maxResultBytes <= 0 {
		maxResultBytes = 10 * 1024 * 1024
	}

	onChunk := func(chunk string) error {
		accumulatedResultBytes += int64(len(chunk))
		if accumulatedResultBytes > maxResultBytes {
			warnPayload := map[string]interface{}{
				"type":    "coverage_warning",
				"warning": "推演结果生成体积已达最大上限 (10MB)，已自动截断",
			}
			_ = streamer.WriteData(warnPayload)
			return errors.New("推演结果超出最大允许大小")
		}
		payload := map[string]interface{}{
			"type":  "chunk",
			"chunk": chunk,
		}
		return streamer.WriteData(payload)
	}

	result, err := s.aiSvc.StreamAnalyzeSingleFileWithOptions(
		streamCtx,
		currentUser.Username,
		fullPath,
		cleanRelPath,
		targetLevels,
		options,
		ai.SingleFileAICallbacks{
			OnStats:            onStats,
			OnEvents:           onEvents,
			OnLLMStart:         onLLMStart,
			OnChunk:            onChunk,
			OnAgentThought:     onAgentThought,
			OnAgentAction:      onAgentAction,
			OnAgentObservation: onAgentObservation,
		},
	)

	if err != nil && result == nil {
		errPayload := map[string]interface{}{
			"type":  "error",
			"error": err.Error(),
		}
		_ = streamer.WriteData(errPayload)
		return
	}

	status := "completed"
	if result != nil && result.Status != "" {
		status = result.Status
	}

	donePayload := map[string]interface{}{
		"type":   "done",
		"status": status,
		"result": result,
	}
	if result != nil {
		donePayload["is_external"] = result.IsExternal
		donePayload["prompt"] = result.Prompt
		donePayload["final_content"] = result.FinalContent
		donePayload["events"] = result.Events
		donePayload["from_cache"] = result.FromCache
		donePayload["rule_outdated"] = result.RuleOutdated
		donePayload["rule_version"] = result.RuleVersion
		donePayload["citation_report"] = result.CitationReport
		donePayload["agent_traces"] = result.AgentTraces
		donePayload["peer_evidences"] = result.PeerEvidences
		donePayload["coverage_warnings"] = result.CoverageWarnings
		donePayload["analysis"] = result.AIAnalysis
	}
	_ = streamer.WriteData(donePayload)
}

// handleAISingleFileChat 针对已生成的单文件分析推演报告提供多轮智能排障 Copilot 追问 (GET: 读取会话, POST: SSE 流式输出, DELETE: 清空会话)
func (s *Server) handleAISingleFileChat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost && r.Method != http.MethodDelete && r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持触发 AI 单文件 Copilot", http.StatusForbidden)
		return
	}

	if r.Method == http.MethodGet || r.Method == http.MethodDelete {
		archiveID := strings.TrimSpace(r.URL.Query().Get("archive_id"))
		filePath := strings.TrimSpace(r.URL.Query().Get("file_path"))
		if archiveID == "" {
			http.Error(w, "缺少 archive_id 参数", http.StatusBadRequest)
			return
		}
		if filePath == "" {
			http.Error(w, "缺少 file_path 参数", http.StatusBadRequest)
			return
		}

		// 权威归档访问鉴权：在读取或删除历史会话前执行
		if !s.canUserAccessArchive(currentUser, archiveID) {
			http.Error(w, "缺少目标归档访问权限或归档不存在", http.StatusForbidden)
			return
		}

		if r.Method == http.MethodGet {
			sess := s.aiSvc.GetCopilotSessionData(currentUser.Username, archiveID, filePath)
			w.Header().Set("Content-Type", "application/json")
			if sess == nil {
				_ = json.NewEncoder(w).Encode(map[string]interface{}{
					"success":         true,
					"turns":           []interface{}{},
					"rolling_summary": "",
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"success":         true,
				"turns":           sess.Turns,
				"rolling_summary": sess.RollingSummary,
				"updated_at":      sess.UpdatedAt,
			})
			return
		}

		s.aiSvc.ClearFileCopilotHistory(currentUser.Username, archiveID, filePath)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"success": true,
			"message": "已清空单文件 Copilot 历史会话",
		})
		return
	}

	var req model.SingleFileAIChatRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "无效的 JSON 请求体: "+err.Error(), http.StatusBadRequest)
		return
	}
	req.ArchiveID = strings.TrimSpace(req.ArchiveID)
	req.FilePath = strings.TrimSpace(req.FilePath)
	req.Question = strings.TrimSpace(req.Question)

	if req.ArchiveID == "" {
		http.Error(w, "缺少 archive_id 参数", http.StatusBadRequest)
		return
	}
	if req.FilePath == "" {
		http.Error(w, "缺少 file_path 参数", http.StatusBadRequest)
		return
	}
	if req.Question == "" {
		http.Error(w, "提问内容 question 不能为空", http.StatusBadRequest)
		return
	}

	// 权威归档访问鉴权：在大模型交互前执行
	if !s.canUserAccessArchive(currentUser, req.ArchiveID) {
		http.Error(w, "缺少目标归档访问权限或归档不存在", http.StatusForbidden)
		return
	}

	streamer, err := newSSEStreamer(w)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	stopHeartbeat := streamer.StartHeartbeat(r.Context(), 15*time.Second)
	defer stopHeartbeat()

	onChunk := func(chunk string) error {
		return streamer.WriteData(map[string]interface{}{
			"type":  "chunk",
			"chunk": chunk,
		})
	}

	err = s.aiSvc.StreamSingleFileChat(r.Context(), currentUser.Username, req, onChunk)
	if err != nil {
		_ = streamer.WriteData(map[string]interface{}{
			"type":  "error",
			"error": err.Error(),
		})
		return
	}

	_ = streamer.WriteData(map[string]interface{}{
		"type": "done",
	})
}

// handleAIWorkflows 业务流程模板管理与基于日志组件匹配自动生效 (GET/POST/DELETE)
func (s *Server) handleAIWorkflows(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		archiveID := strings.TrimSpace(r.URL.Query().Get("archive_id"))
		if archiveID != "" {
			archive, err := s.store.GetArchive(archiveID)
			if err != nil || archive == nil {
				http.Error(w, "归档日志不存在", http.StatusNotFound)
				return
			}
			category := archive.Category
			if category == "" {
				categories, _ := s.store.ListCategories()
				files := s.getArchiveFiles(archive)
				category = rules.IdentifyArchiveCategory(archive.Filename, files, categories)
				archive.Category = category
				_ = s.store.SaveArchive(archive)
			}

			matchedWorkflows, err := s.store.GetAIWorkflowsByCategory(category)
			if err != nil || matchedWorkflows == nil {
				matchedWorkflows = []model.AIWorkflowDefinition{}
			}

			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"archive_id":        archiveID,
				"detected_category": category,
				"workflows":         matchedWorkflows,
			})
			return
		}

		// 若未提供 archive_id，返回所有客户维护的流程定义
		allWorkflows, err := s.store.GetAIWorkflows()
		if err != nil || allWorkflows == nil {
			allWorkflows = []model.AIWorkflowDefinition{}
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"workflows": allWorkflows,
		})

	case http.MethodPost:
		if currentUser.Role == "guest" {
			http.Error(w, "访客模式不支持修改业务流程", http.StatusForbidden)
			return
		}

		var req model.AIWorkflowDefinition
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "请求解析失败: "+err.Error(), http.StatusBadRequest)
			return
		}

		req.Name = strings.TrimSpace(req.Name)
		if req.Name == "" {
			http.Error(w, "业务流程名称不能为空", http.StatusBadRequest)
			return
		}

		if req.ID == "" {
			req.ID = fmt.Sprintf("wf_%d", time.Now().UnixNano())
			req.CreatedAt = time.Now()
		}
		req.UpdatedAt = time.Now()
		req.CreatedBy = currentUser.Username

		// 适用服务类型合法性校验 (必须存在于分类字典中或为 ALL，与诊断规则 100% 对齐)
		rawStorage := strings.TrimSpace(req.StorageType)
		if rawStorage == "" {
			rawStorage = "ALL"
		}
		normStorage, err := s.validateAndNormalizeRuleCategories(rawStorage, false)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req.StorageType = normStorage

		// 格式化步骤次序
		for i := range req.Stages {
			req.Stages[i].Step = i + 1
		}

		existing, _ := s.store.GetAIWorkflows()
		updated := false
		for i, item := range existing {
			if item.ID == req.ID {
				existing[i] = req
				updated = true
				break
			}
		}
		if !updated {
			existing = append(existing, req)
		}

		if err := s.store.SaveAIWorkflows(existing); err != nil {
			http.Error(w, "保存业务流程失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		_ = s.aiSvc.ReloadKnowledge()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":   "ok",
			"workflow": req,
		})

	case http.MethodDelete:
		if currentUser.Role == "guest" {
			http.Error(w, "访客模式不支持删除业务流程", http.StatusForbidden)
			return
		}
		id := strings.TrimSpace(r.URL.Query().Get("id"))
		if id == "" {
			http.Error(w, "缺少业务流程 id 参数", http.StatusBadRequest)
			return
		}

		existing, _ := s.store.GetAIWorkflows()
		var filtered []model.AIWorkflowDefinition
		found := false
		for _, item := range existing {
			if item.ID == id {
				found = true
				continue
			}
			filtered = append(filtered, item)
		}
		if !found {
			http.Error(w, "未找到目标业务流程", http.StatusNotFound)
			return
		}

		if err := s.store.SaveAIWorkflows(filtered); err != nil {
			http.Error(w, "删除业务流程失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		_ = s.aiSvc.ReloadKnowledge()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAIWorkflowExamples 提供行业参考示例业务流程模板
func (s *Server) handleAIWorkflowExamples(w http.ResponseWriter, r *http.Request) {
	examples := ai.GetDefaultWorkflows()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"examples": examples,
	})
}

// handleAIWorkflowStream 针对业务流程执行多组件日志分治扫描、白名单消噪与全局因果汇总推演 (SSE 流式)
func (s *Server) handleAIWorkflowStream(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持触发业务流联合 AI 分析", http.StatusForbidden)
		return
	}

	var archiveID string
	var workflow model.AIWorkflowDefinition

	// 支持 POST JSON 载入完整自定义/即席业务流
	if r.Method == http.MethodPost {
		contentType := r.Header.Get("Content-Type")
		if strings.Contains(contentType, "application/json") {
			var payload struct {
				ArchiveID  string                      `json:"archive_id"`
				WorkflowID string                      `json:"workflow_id"`
				Workflow   *model.AIWorkflowDefinition `json:"workflow"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err == nil {
				archiveID = strings.TrimSpace(payload.ArchiveID)
				if payload.Workflow != nil && len(payload.Workflow.Stages) > 0 {
					workflow = *payload.Workflow
				} else if payload.WorkflowID != "" {
					all, _ := s.store.GetAIWorkflows()
					for _, item := range all {
						if item.ID == payload.WorkflowID {
							workflow = item
							break
						}
					}
				}
			}
		} else {
			_ = r.ParseForm()
			archiveID = strings.TrimSpace(r.FormValue("archive_id"))
			wfID := strings.TrimSpace(r.FormValue("workflow_id"))
			if wfID != "" {
				all, _ := s.store.GetAIWorkflows()
				for _, item := range all {
					if item.ID == wfID {
						workflow = item
						break
					}
				}
			}
		}
	} else if r.Method == http.MethodGet {
		archiveID = strings.TrimSpace(r.URL.Query().Get("archive_id"))
		wfID := strings.TrimSpace(r.URL.Query().Get("workflow_id"))
		if wfID != "" {
			all, _ := s.store.GetAIWorkflows()
			for _, item := range all {
				if item.ID == wfID {
					workflow = item
					break
				}
			}
		}
	}

	if archiveID == "" {
		http.Error(w, "缺少 archive_id 参数", http.StatusBadRequest)
		return
	}

	if len(workflow.Stages) == 0 {
		http.Error(w, "业务流阶段定义为空或未找到目标业务流程", http.StatusBadRequest)
		return
	}

	// 权威归档访问鉴权：在解包路径校验与大模型流式推理前执行
	if !s.canUserAccessArchive(currentUser, archiveID) {
		http.Error(w, "缺少目标归档访问权限或归档不存在", http.StatusForbidden)
		return
	}

	archive, err := s.store.GetArchive(archiveID)
	if err != nil || archive == nil {
		http.Error(w, "归档日志不存在", http.StatusNotFound)
		return
	}

	if archive.ExtractPath == "" {
		http.Error(w, "该日志包尚未解包或解包目录不存在", http.StatusBadRequest)
		return
	}

	cleanBaseDir := filepath.Clean(archive.ExtractPath)
	if fi, err := os.Stat(cleanBaseDir); err != nil || !fi.IsDir() {
		http.Error(w, "解包目录无法访问", http.StatusNotFound)
		return
	}

	streamer, err := newSSEStreamer(w)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	stopHeartbeat := streamer.StartHeartbeat(r.Context(), 15*time.Second)
	defer stopHeartbeat()

	cfg, _ := s.aiSvc.GetEffectiveConfig(currentUser.Username)
	_ = streamer.WriteData(map[string]interface{}{
		"type":          "workflow_start",
		"archive_id":    archiveID,
		"workflow_id":   workflow.ID,
		"workflow_name": workflow.Name,
		"total_stages":  len(workflow.Stages),
		"model":         cfg.Model,
		"provider":      cfg.Provider,
	})

	cbs := ai.WorkflowPipelineCallbacks{
		OnStageStart: func(step int, stage model.AIWorkflowStage, resolvedFile string) error {
			return streamer.WriteData(map[string]interface{}{
				"type":           "stage_start",
				"step":           step,
				"stage_name":     stage.Name,
				"component_name": stage.ComponentName,
				"file_path":      resolvedFile,
			})
		},
		OnStageStats: func(step int, stats model.SingleFileAIScanStats) error {
			return streamer.WriteData(map[string]interface{}{
				"type":  "stage_stats",
				"step":  step,
				"stats": stats,
			})
		},
		OnStageDone: func(step int, sub model.ComponentSubDiagnosis) error {
			return streamer.WriteData(map[string]interface{}{
				"type":       "stage_done",
				"step":       step,
				"sub_result": sub,
			})
		},
		OnChunk: func(chunk string) error {
			return streamer.WriteData(map[string]interface{}{
				"type":  "chunk",
				"chunk": chunk,
			})
		},
	}

	result, err := s.aiSvc.StreamAnalyzeWorkflowForUser(
		r.Context(),
		currentUser.Username,
		archive.ExtractPath,
		workflow,
		cbs,
	)

	if err != nil && result == nil {
		_ = streamer.WriteData(map[string]interface{}{
			"type":  "error",
			"error": err.Error(),
		})
		return
	}

	if result != nil {
		result.DetectedCategory = archive.Category
	}

	_ = streamer.WriteData(map[string]interface{}{
		"type":   "done",
		"result": result,
	})
}

// handleAICopilotStream SSE 流式交互多轮排障 Copilot 问答
func (s *Server) handleAICopilotStream(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持使用 AI Copilot 交互助手", http.StatusForbidden)
		return
	}

	archiveID := strings.TrimSpace(r.URL.Query().Get("archive_id"))
	if archiveID == "" {
		http.Error(w, "缺少 archive_id 参数", http.StatusBadRequest)
		return
	}

	message := strings.TrimSpace(r.URL.Query().Get("message"))
	if message == "" {
		http.Error(w, "缺少 message 参数", http.StatusBadRequest)
		return
	}

	streamer, err := newSSEStreamer(w)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	stopHeartbeat := streamer.StartHeartbeat(r.Context(), 15*time.Second)
	defer stopHeartbeat()

	_ = streamer.WriteData(map[string]interface{}{
		"type":       "start",
		"archive_id": archiveID,
	})

	err = s.aiSvc.StreamCopilotChatForUser(r.Context(), currentUser.Username, archiveID, message, func(chunk string) error {
		return streamer.WriteData(map[string]interface{}{
			"type":  "chunk",
			"chunk": chunk,
		})
	})

	if err != nil {
		_ = streamer.WriteData(map[string]interface{}{
			"type":  "error",
			"error": err.Error(),
		})
		return
	}

	_ = streamer.WriteData(map[string]interface{}{
		"type":    "done",
		"history": s.aiSvc.GetCopilotHistoryForUser(currentUser.Username, archiveID),
	})
}

// handleAICopilotHistory 获取或清理多轮排障历史会话 (用户级隔离)
func (s *Server) handleAICopilotHistory(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持访问 Copilot 会话历史", http.StatusForbidden)
		return
	}

	archiveID := strings.TrimSpace(r.URL.Query().Get("archive_id"))
	if archiveID == "" {
		http.Error(w, "缺少 archive_id 参数", http.StatusBadRequest)
		return
	}

	// 权威归档访问鉴权：在读取或清理历史会话前执行
	if !s.canUserAccessArchive(currentUser, archiveID) {
		http.Error(w, "缺少目标归档访问权限或归档不存在", http.StatusForbidden)
		return
	}

	switch r.Method {
	case http.MethodGet:
		history := s.aiSvc.GetCopilotHistoryForUser(currentUser.Username, archiveID)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"archive_id": archiveID,
			"history":    history,
		})

	case http.MethodDelete:
		s.aiSvc.ClearCopilotHistoryForUser(currentUser.Username, archiveID)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":     "ok",
			"archive_id": archiveID,
			"message":    "已重置当前排障会话",
		})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAICopilotExport 将指定会话导出为标准 Markdown 复盘分析报告 (含故障排查复盘摘要卡片)
func (s *Server) handleAICopilotExport(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持导出 Copilot 报告", http.StatusForbidden)
		return
	}

	archiveID := strings.TrimSpace(r.URL.Query().Get("archive_id"))
	filePath := strings.TrimSpace(r.URL.Query().Get("file_path"))
	if archiveID == "" {
		http.Error(w, "缺少 archive_id 参数", http.StatusBadRequest)
		return
	}

	// 权威归档访问鉴权：在导出报告前执行
	if !s.canUserAccessArchive(currentUser, archiveID) {
		http.Error(w, "缺少目标归档访问权限或归档不存在", http.StatusForbidden)
		return
	}

	markdown, err := s.aiSvc.ExportCopilotMarkdownReport(currentUser.Username, archiveID, filePath)
	if err != nil {
		http.Error(w, "导出复盘报告失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	format := strings.ToLower(r.URL.Query().Get("format"))
	if format == "json" {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"success":    true,
			"markdown":   markdown,
			"archive_id": archiveID,
			"file_path":  filePath,
		})
		return
	}

	fileName := fmt.Sprintf("copilot-report-%s.md", archiveID)
	if filePath != "" {
		cleanName := strings.ReplaceAll(filePath, "/", "_")
		fileName = fmt.Sprintf("copilot-report-%s-%s.md", archiveID, cleanName)
	}

	w.Header().Set("Content-Type", "text/markdown; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", fileName))
	_, _ = w.Write([]byte(markdown))
}

// handleAIConfig 管理大模型配置 (支持用户隔离专属配置与系统全局默认配置)
func (s *Server) handleAIConfig(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	scope := strings.TrimSpace(r.URL.Query().Get("scope"))

	switch r.Method {
	case http.MethodGet:
		var cfg model.AIConfig
		var isCustom bool
		if scope == "system" {
			if currentUser.Role != model.RoleAdmin {
				http.Error(w, "仅管理员可查看系统全局默认 AI 配置", http.StatusForbidden)
				return
			}
			cfg = s.aiSvc.GetConfig()
			isCustom = false
		} else {
			cfg, isCustom = s.aiSvc.GetEffectiveConfig(currentUser.Username)
			// 强安全隔离：若为个人继承系统默认配置，绝不向前端暴露系统全局的真实 BaseURL、APIKey 和 Model 敏感信息！
			if !isCustom {
				cfg.BaseURL = ""
				cfg.APIKey = ""
				cfg.Model = ""
				cfg.Models = nil
				cfg.ActiveModelID = ""
			}
		}

		// 确保多模型配置列表健全
		if isCustom || scope == "system" {
			cfg.EnsureModelProfiles()
		}

		// 安全脱敏 API Key (用户专属配置或系统配置时进行掩码脱敏)
		cfg.APIKey = maskAPIKey(cfg.APIKey)

		// 脱敏多模型配置列表中的所有 API Key
		var maskedProfiles []model.AIModelProfile
		if isCustom || scope == "system" {
			maskedProfiles = make([]model.AIModelProfile, len(cfg.Models))
			for i, p := range cfg.Models {
				maskedProfiles[i] = p
				maskedProfiles[i].APIKey = maskAPIKey(p.APIKey)
			}
		}

		resp := map[string]interface{}{
			"enabled":               cfg.Enabled,
			"provider":              cfg.Provider,
			"base_url":              cfg.BaseURL,
			"model":                 cfg.Model,
			"api_key":               cfg.APIKey,
			"temperature":           cfg.GetEffectiveTemperature(),
			"active_model_id":       cfg.ActiveModelID,
			"models":                maskedProfiles,
			"timeout_sec":           cfg.TimeoutSec,
			"auto_analyze_critical": cfg.AutoAnalyzeCritical,
			"is_custom":             isCustom,
			"scope":                 "user",
		}
		if scope == "system" {
			resp["scope"] = "system"
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(resp)

	case http.MethodPost:
		var newCfg model.AIConfig
		if err := json.NewDecoder(r.Body).Decode(&newCfg); err != nil {
			http.Error(w, "参数解析失败: "+err.Error(), http.StatusBadRequest)
			return
		}

		if scope == "system" {
			if currentUser.Role != model.RoleAdmin {
				http.Error(w, "仅管理员可修改系统全局默认 AI 配置", http.StatusForbidden)
				return
			}
			oldCfg := s.aiSvc.GetConfig()
			if strings.Contains(newCfg.APIKey, "****") {
				newCfg.APIKey = oldCfg.APIKey
			}
			newCfg.Models = unmaskProfiles(newCfg.Models, oldCfg.Models, oldCfg.APIKey)
			newCfg.EnsureModelProfiles()
			newCfg.SyncActiveFields()

			if err := s.aiSvc.UpdateConfig(newCfg); err != nil {
				http.Error(w, "更新系统全局配置失败: "+err.Error(), http.StatusInternalServerError)
				return
			}
			s.RecordAuditLog(r, currentUser, "AI知识库", "更新模型配置", "system", "系统全局AI模型配置",
				fmt.Sprintf("Provider: %s, 模型: %s, BaseURL: %s, ActiveModel: %s", newCfg.Provider, newCfg.Model, newCfg.BaseURL, newCfg.ActiveModelID),
				"success", "", 0)
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status":    "ok",
				"scope":     "system",
				"is_custom": false,
				"message":   "系统全局默认 AI 模型配置更新成功",
			})
			return
		}

		// 用户个人专属隔离配置
		oldCfg, _ := s.aiSvc.GetEffectiveConfig(currentUser.Username)
		if strings.Contains(newCfg.APIKey, "****") {
			newCfg.APIKey = oldCfg.APIKey
		}
		newCfg.Models = unmaskProfiles(newCfg.Models, oldCfg.Models, oldCfg.APIKey)
		newCfg.EnsureModelProfiles()
		newCfg.SyncActiveFields()

		if err := s.aiSvc.UpdateUserConfig(currentUser.Username, newCfg); err != nil {
			http.Error(w, "更新用户专属配置失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "AI知识库", "更新模型配置", currentUser.Username, "个人专属AI模型配置",
			fmt.Sprintf("Provider: %s, 模型: %s, BaseURL: %s, ActiveModel: %s", newCfg.Provider, newCfg.Model, newCfg.BaseURL, newCfg.ActiveModelID),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":    "ok",
			"scope":     "user",
			"is_custom": true,
			"message":   "个人专属 AI 模型配置保存成功",
		})

	case http.MethodDelete:
		// 重置配置：删除当前用户的个性化配置，恢复继承系统全局默认配置
		if scope == "system" {
			http.Error(w, "系统默认配置不支持直接删除", http.StatusBadRequest)
			return
		}

		if err := s.aiSvc.DeleteUserConfig(currentUser.Username); err != nil {
			http.Error(w, "重置配置失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "AI知识库", "更新模型配置", currentUser.Username, "恢复继承全局AI配置",
			"重置个人配置并继承全局默认", "success", "", 0)

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":    "ok",
			"scope":     "user",
			"is_custom": false,
			"message":   "已恢复继承系统全局默认 AI 配置",
		})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// maskAPIKey 安全脱敏 API Key
func maskAPIKey(rawKey string) string {
	if rawKey != "" && len(rawKey) > 8 {
		return rawKey[:4] + "****" + rawKey[len(rawKey)-4:]
	} else if rawKey != "" {
		return "********"
	}
	return ""
}

// unmaskProfiles 智能回填模型配置列表中被掩码的 APIKey
func unmaskProfiles(newModels []model.AIModelProfile, oldModels []model.AIModelProfile, fallbackKey string) []model.AIModelProfile {
	oldKeyMap := make(map[string]string)
	for _, p := range oldModels {
		if p.ID != "" && p.APIKey != "" {
			oldKeyMap[p.ID] = p.APIKey
		}
		if p.Name != "" && p.APIKey != "" {
			oldKeyMap[p.Name] = p.APIKey
		}
	}
	res := make([]model.AIModelProfile, len(newModels))
	for i, p := range newModels {
		res[i] = p
		if strings.Contains(p.APIKey, "****") || p.APIKey == "" {
			if oldKey, ok := oldKeyMap[p.ID]; ok && oldKey != "" {
				res[i].APIKey = oldKey
			} else if oldKey, ok := oldKeyMap[p.Name]; ok && oldKey != "" {
				res[i].APIKey = oldKey
			} else if fallbackKey != "" && !strings.Contains(fallbackKey, "****") {
				res[i].APIKey = fallbackKey
			}
		}
	}
	return res
}

// handleAIConfigSwitch 快速切换当前生效的大模型配置
func (s *Server) handleAIConfigSwitch(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "仅支持 POST 请求", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		ModelID string `json:"model_id"`
		Scope   string `json:"scope"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, "参数解析失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	req.ModelID = strings.TrimSpace(req.ModelID)
	if req.ModelID == "" {
		http.Error(w, "model_id 不能为空", http.StatusBadRequest)
		return
	}

	if req.Scope == "system" {
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "仅管理员可切换系统全局默认模型", http.StatusForbidden)
			return
		}
		sysCfg := s.aiSvc.GetConfig()
		if !sysCfg.SetActiveModel(req.ModelID) {
			http.Error(w, "未找到指定的模型配置", http.StatusNotFound)
			return
		}
		if err := s.aiSvc.UpdateConfig(sysCfg); err != nil {
			http.Error(w, "更新全局配置失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		s.RecordAuditLog(r, currentUser, "AI知识库", "切换生效模型", "system", "系统全局AI模型配置",
			fmt.Sprintf("切换全局激活模型为 ID: %s, 模型: %s", req.ModelID, sysCfg.Model), "success", "", 0)
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":          "ok",
			"active_model_id": sysCfg.ActiveModelID,
			"model":           sysCfg.Model,
			"provider":        sysCfg.Provider,
			"temperature":     sysCfg.GetEffectiveTemperature(),
			"message":         "系统全局生效模型切换成功",
		})
		return
	}

	// 个人用户配置
	userCfg, _ := s.aiSvc.GetEffectiveConfig(currentUser.Username)
	if !userCfg.SetActiveModel(req.ModelID) {
		http.Error(w, "未找到指定的模型配置", http.StatusNotFound)
		return
	}
	if err := s.aiSvc.UpdateUserConfig(currentUser.Username, userCfg); err != nil {
		http.Error(w, "切换生效模型失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.RecordAuditLog(r, currentUser, "AI知识库", "切换生效模型", currentUser.Username, "个人专属AI模型配置",
		fmt.Sprintf("切换激活模型为 ID: %s, 模型: %s", req.ModelID, userCfg.Model), "success", "", 0)

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":          "ok",
		"active_model_id": userCfg.ActiveModelID,
		"model":           userCfg.Model,
		"provider":        userCfg.Provider,
		"temperature":     userCfg.GetEffectiveTemperature(),
		"message":         "生效模型切换成功",
	})
}

// handleAIConfigTest 针对指定的大模型配置实时探测连通性与模型推理可用性
func (s *Server) handleAIConfigTest(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "仅支持 POST 请求", http.StatusMethodNotAllowed)
		return
	}

	var testCfg model.AIConfig
	if err := json.NewDecoder(r.Body).Decode(&testCfg); err != nil {
		http.Error(w, "参数解析失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	// SSRF 防护：非管理员用户禁止任意探测未授权私有内网地址 (仅允许系统配置的端点或用户已保存的配置端点)
	if currentUser.Role != model.RoleAdmin && currentUser.Role != "admin" {
		sysCfg := s.aiSvc.GetConfig()
		effCfg, _ := s.aiSvc.GetEffectiveConfig(currentUser.Username)
		if testCfg.BaseURL != "" && testCfg.BaseURL != sysCfg.BaseURL && testCfg.BaseURL != effCfg.BaseURL {
			if u, err := url.Parse(testCfg.BaseURL); err == nil {
				host := u.Hostname()
				ip := net.ParseIP(host)
				if host == "localhost" || host == "127.0.0.1" || (ip != nil && (ip.IsLoopback() || ip.IsPrivate())) {
					http.Error(w, "权限不足：普通用户禁止探测自定义私有内网大模型服务，请使用系统默认地址或联系管理员", http.StatusForbidden)
					return
				}
			}
		}
	}

	// 智能回填脱敏密钥: 若用户前端传过来的 APIKey 包含掩码 **** 或为空, 自动使用库中保存的真实未脱敏密钥
	if strings.Contains(testCfg.APIKey, "****") || testCfg.APIKey == "" {
		scope := strings.TrimSpace(r.URL.Query().Get("scope"))
		if scope == "system" && currentUser.Role == model.RoleAdmin {
			sysCfg := s.aiSvc.GetConfig()
			testCfg.APIKey = sysCfg.APIKey
			for _, p := range sysCfg.Models {
				if (testCfg.ActiveModelID != "" && p.ID == testCfg.ActiveModelID) || (testCfg.Model != "" && p.Model == testCfg.Model) {
					if p.APIKey != "" {
						testCfg.APIKey = p.APIKey
						break
					}
				}
			}
		} else {
			effCfg, _ := s.aiSvc.GetEffectiveConfig(currentUser.Username)
			testCfg.APIKey = effCfg.APIKey
			for _, p := range effCfg.Models {
				if (testCfg.ActiveModelID != "" && p.ID == testCfg.ActiveModelID) || (testCfg.Model != "" && p.Model == testCfg.Model) {
					if p.APIKey != "" {
						testCfg.APIKey = p.APIKey
						break
					}
				}
			}
		}
	}

	result, err := s.aiSvc.TestConfig(r.Context(), testCfg)
	if err != nil {
		http.Error(w, "探测执行失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(result)
}

// handleAIKnowledge 统一管理领域知识库 (专有术语词典、业务流程、误报白名单)
func (s *Server) handleAIKnowledge(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		glossary, _ := s.store.GetAIGlossary()
		workflows, _ := s.store.GetAIWorkflows()
		noiseRules, _ := s.store.GetAINoiseRules()

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"glossary":    glossary,
			"workflows":   workflows,
			"noise_rules": noiseRules,
		})

	case http.MethodPost:
		if currentUser.Role != model.RoleAdmin {
			http.Error(w, "仅管理员可修改专有知识库与业务流程", http.StatusForbidden)
			return
		}
		var payload struct {
			Glossary   []model.AIGlossaryTerm       `json:"glossary"`
			Workflows  []model.AIWorkflowDefinition `json:"workflows"`
			NoiseRules []model.AINoiseRule          `json:"noise_rules"`
		}
		if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
			http.Error(w, "参数解析失败: "+err.Error(), http.StatusBadRequest)
			return
		}

		var specificAuditCount int

		if payload.Glossary != nil {
			oldGlossary, _ := s.store.GetAIGlossary()
			oldGlossaryMap := make(map[string]model.AIGlossaryTerm, len(oldGlossary))
			for _, t := range oldGlossary {
				key := strings.ToUpper(strings.TrimSpace(t.Term))
				if key != "" {
					oldGlossaryMap[key] = t
				}
			}

			newGlossaryMap := make(map[string]model.AIGlossaryTerm, len(payload.Glossary))
			for i := range payload.Glossary {
				term := &payload.Glossary[i]
				term.StorageType = strings.TrimSpace(term.StorageType)
				if term.StorageType == "" {
					http.Error(w, fmt.Sprintf("专有术语 [%s] 必须选择适用服务类型", term.Term), http.StatusBadRequest)
					return
				}
				cats := strings.Split(term.StorageType, ",")
				for _, c := range cats {
					cTrim := strings.TrimSpace(c)
					if cTrim == "" {
						continue
					}
					if strings.EqualFold(cTrim, "ALL") || strings.EqualFold(cTrim, "Generic") || cTrim == "*" {
						continue
					}
					catObj, _ := s.store.GetCategoryByName(cTrim)
					if catObj == nil {
						http.Error(w, fmt.Sprintf("专有术语 [%s] 所选适用服务类型 [%s] 不在已配置服务列表中", term.Term, cTrim), http.StatusBadRequest)
						return
					}
				}
				key := strings.ToUpper(strings.TrimSpace(term.Term))
				if key != "" {
					newGlossaryMap[key] = *term
				}
			}

			_ = s.store.SaveAIGlossary(payload.Glossary)

			// 智能比对新旧专有术语记录细粒度变更审计日志
			for key, newTerm := range newGlossaryMap {
				oldTerm, exists := oldGlossaryMap[key]
				if !exists {
					specificAuditCount++
					s.RecordAuditLog(r, currentUser, "AI知识库", "新增术语", newTerm.Term,
						fmt.Sprintf("新增专有术语 [%s] (%s)", newTerm.Term, newTerm.FullName),
						fmt.Sprintf("适用服务: %s, 所属模块: %s, 业务机理: %s, 连锁影响: %s", newTerm.StorageType, newTerm.Module, newTerm.Definition, newTerm.FailureImpact),
						"success", "", 0)
				} else {
					patternsEqual := func(a, b []string) bool {
						if len(a) != len(b) {
							return false
						}
						m := make(map[string]bool, len(a))
						for _, v := range a {
							m[v] = true
						}
						for _, v := range b {
							if !m[v] {
								return false
							}
						}
						return true
					}
					if strings.TrimSpace(oldTerm.FullName) != strings.TrimSpace(newTerm.FullName) ||
						strings.TrimSpace(oldTerm.StorageType) != strings.TrimSpace(newTerm.StorageType) ||
						strings.TrimSpace(oldTerm.Module) != strings.TrimSpace(newTerm.Module) ||
						strings.TrimSpace(oldTerm.Definition) != strings.TrimSpace(newTerm.Definition) ||
						strings.TrimSpace(oldTerm.FailureImpact) != strings.TrimSpace(newTerm.FailureImpact) ||
						!patternsEqual(oldTerm.CommonPatterns, newTerm.CommonPatterns) {
						specificAuditCount++
						s.RecordAuditLog(r, currentUser, "AI知识库", "修改术语", newTerm.Term,
							fmt.Sprintf("修改专有术语 [%s] (%s)", newTerm.Term, newTerm.FullName),
							fmt.Sprintf("适用服务: %s, 所属模块: %s, 业务机理: %s, 连锁影响: %s", newTerm.StorageType, newTerm.Module, newTerm.Definition, newTerm.FailureImpact),
							"success", "", 0)
					}
				}
			}
			for key, oldTerm := range oldGlossaryMap {
				if _, exists := newGlossaryMap[key]; !exists {
					specificAuditCount++
					s.RecordAuditLog(r, currentUser, "AI知识库", "删除术语", oldTerm.Term,
						fmt.Sprintf("删除专有术语 [%s] (%s)", oldTerm.Term, oldTerm.FullName),
						fmt.Sprintf("已从专有知识库中移除该术语定义 (所属模块: %s)", oldTerm.Module),
						"success", "", 0)
				}
			}
		}

		if payload.Workflows != nil {
			oldWorkflows, _ := s.store.GetAIWorkflows()
			oldWfMap := make(map[string]model.AIWorkflowDefinition, len(oldWorkflows))
			for _, wf := range oldWorkflows {
				key := strings.ToLower(strings.TrimSpace(wf.ID))
				if key != "" {
					oldWfMap[key] = wf
				}
			}

			newWfMap := make(map[string]model.AIWorkflowDefinition, len(payload.Workflows))
			for i := range payload.Workflows {
				wf := &payload.Workflows[i]
				wf.StorageType = strings.TrimSpace(wf.StorageType)
				if wf.StorageType == "" {
					http.Error(w, fmt.Sprintf("业务流程 [%s] 必须选择适用服务类型", wf.Name), http.StatusBadRequest)
					return
				}
				cats := strings.Split(wf.StorageType, ",")
				for _, c := range cats {
					cTrim := strings.TrimSpace(c)
					if cTrim == "" {
						continue
					}
					if strings.EqualFold(cTrim, "ALL") || strings.EqualFold(cTrim, "Generic") || cTrim == "*" {
						continue
					}
					catObj, _ := s.store.GetCategoryByName(cTrim)
					if catObj == nil {
						http.Error(w, fmt.Sprintf("业务流程 [%s] 所选适用服务类型 [%s] 不在已配置服务列表中", wf.Name, cTrim), http.StatusBadRequest)
						return
					}
				}
				key := strings.ToLower(strings.TrimSpace(wf.ID))
				if key != "" {
					newWfMap[key] = *wf
				}
			}

			_ = s.store.SaveAIWorkflows(payload.Workflows)

			// 智能比对新旧流程状态机记录变更审计日志
			for key, newWf := range newWfMap {
				oldWf, exists := oldWfMap[key]
				if !exists {
					specificAuditCount++
					s.RecordAuditLog(r, currentUser, "AI知识库", "新增业务流程", newWf.ID,
						fmt.Sprintf("新增业务流程状态机 [%s] (%s)", newWf.Name, newWf.ID),
						fmt.Sprintf("适用服务: %s, 阶段数: %d, 描述: %s", newWf.StorageType, len(newWf.Stages), newWf.Description),
						"success", "", 0)
				} else {
					if oldWf.Name != newWf.Name || oldWf.StorageType != newWf.StorageType || oldWf.Description != newWf.Description || len(oldWf.Stages) != len(newWf.Stages) {
						specificAuditCount++
						s.RecordAuditLog(r, currentUser, "AI知识库", "修改业务流程", newWf.ID,
							fmt.Sprintf("修改业务流程状态机 [%s] (%s)", newWf.Name, newWf.ID),
							fmt.Sprintf("适用服务: %s, 阶段数: %d, 描述: %s", newWf.StorageType, len(newWf.Stages), newWf.Description),
							"success", "", 0)
					}
				}
			}
			for key, oldWf := range oldWfMap {
				if _, exists := newWfMap[key]; !exists {
					specificAuditCount++
					s.RecordAuditLog(r, currentUser, "AI知识库", "删除业务流程", oldWf.ID,
						fmt.Sprintf("删除业务流程状态机 [%s] (%s)", oldWf.Name, oldWf.ID),
						"已从知识库中移除该业务流程状态机定义",
						"success", "", 0)
				}
			}
		}

		if payload.NoiseRules != nil {
			_ = s.store.SaveAINoiseRules(payload.NoiseRules)
		}

		_ = s.aiSvc.ReloadKnowledge()

		// 若未发生单个术语或流程的具体增删改，记录通用兜底日志
		if specificAuditCount == 0 {
			s.RecordAuditLog(r, currentUser, "AI知识库", "更新AI知识库", "knowledge_base", "领域知识库",
				fmt.Sprintf("术语数: %d, 流程数: %d, 误报白名单数: %d", len(payload.Glossary), len(payload.Workflows), len(payload.NoiseRules)),
				"success", "", 0)
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok", "message": "知识库已保存并生效"})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleAIGlossaryExport 导出专业术语词典为 CSV (带 UTF-8 BOM，Excel 打开无乱码；词库为空时导出默认示例)
func (s *Server) handleAIGlossaryExport(w http.ResponseWriter, r *http.Request) {
	_, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", "attachment; filename=\"ai_glossary.csv\"")

	// 写入 UTF-8 BOM 避免 Excel/WPS 打开中文乱码
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})

	writer := csv.NewWriter(w)
	defer writer.Flush()

	// 表头
	_ = writer.Write([]string{"term", "full_name", "module", "definition", "failure_impact", "common_patterns"})

	var terms []model.AIGlossaryTerm
	if s.store != nil {
		terms, _ = s.store.GetAIGlossary()
	}

	// 若当前词典为空，导出默认领域词典作为模板与示例
	if len(terms) == 0 {
		terms = ai.GetDefaultGlossary()
	}

	for _, t := range terms {
		pats := strings.Join(t.CommonPatterns, "; ")
		_ = writer.Write([]string{
			t.Term,
			t.FullName,
			t.Module,
			t.Definition,
			t.FailureImpact,
			pats,
		})
	}
}

// handleAIGlossaryImport 批量导入专业术语词典 (支持 CSV、JSON 文件及 JSON Body 上传，基于 Term 不区分大小写原子去重与更新)
func (s *Server) handleAIGlossaryImport(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅管理员可批量导入专业术语词典", http.StatusForbidden)
		return
	}

	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var importedTerms []model.AIGlossaryTerm
	contentType := r.Header.Get("Content-Type")

	if strings.HasPrefix(contentType, "multipart/form-data") {
		err := r.ParseMultipartForm(10 << 20) // 最大 10MB
		if err != nil {
			http.Error(w, "文件解析失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		defer func() {
			if r.MultipartForm != nil {
				_ = r.MultipartForm.RemoveAll()
			}
		}()
		file, header, err := r.FormFile("file")
		if err != nil {
			http.Error(w, "未找到上传的文件(表单字段名需为 file): "+err.Error(), http.StatusBadRequest)
			return
		}
		defer file.Close()

		rawBytes, err := io.ReadAll(file)
		if err != nil {
			http.Error(w, "读取文件失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		rawBytes = decodeToUTF8(rawBytes)

		filename := strings.ToLower(header.Filename)
		if strings.HasSuffix(filename, ".json") || bytes.HasPrefix(bytes.TrimSpace(rawBytes), []byte("[")) || bytes.HasPrefix(bytes.TrimSpace(rawBytes), []byte("{")) {
			var errParse error
			importedTerms, errParse = parseAIGlossaryFromJSON(rawBytes)
			if errParse != nil {
				http.Error(w, "JSON 格式解析失败: "+errParse.Error(), http.StatusBadRequest)
				return
			}
		} else {
			var errParse error
			importedTerms, errParse = parseAIGlossaryFromCSV(rawBytes)
			if errParse != nil {
				http.Error(w, errParse.Error(), http.StatusBadRequest)
				return
			}
		}
	} else {
		// application/json 格式
		bodyBytes, err := io.ReadAll(r.Body)
		if err != nil {
			http.Error(w, "读取请求体失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		var errParse error
		importedTerms, errParse = parseAIGlossaryFromJSON(bodyBytes)
		if errParse != nil {
			http.Error(w, "JSON 请求体解析失败: "+errParse.Error(), http.StatusBadRequest)
			return
		}
	}

	if len(importedTerms) == 0 {
		http.Error(w, "未能从导入内容中解析出有效的术语记录 (请检查 term 列是否为空)", http.StatusBadRequest)
		return
	}

	added, updated, skipped, err := s.store.ImportBatchAIGlossary(importedTerms)
	if err != nil {
		http.Error(w, "批量导入入库失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// 重新加载 AI 知识库
	if s.aiSvc != nil {
		_ = s.aiSvc.ReloadKnowledge()
	}

	s.RecordAuditLog(r, currentUser, "AI知识库", "批量导入术语", "batch", "专业术语词典",
		fmt.Sprintf("批量导入专业术语词典完成: 新增 %d 条, 更新 %d 条, 跳过 %d 条", added, updated, skipped),
		"success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":         "ok",
		"added_count":    added,
		"updated_count":  updated,
		"skipped_count":  skipped,
		"total_imported": added + updated,
		"message":        fmt.Sprintf("批量导入完成：新增 %d 条，更新 %d 条，去重跳过 %d 条术语，AI 知识库已实时生效！", added, updated, skipped),
	})
}

// parseAIGlossaryFromCSV 从 CSV 字节流解析专业术语列表 (智能容错表头中英文别名、多模式分隔符)
func parseAIGlossaryFromCSV(rawBytes []byte) ([]model.AIGlossaryTerm, error) {
	reader := csv.NewReader(bytes.NewReader(rawBytes))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true

	records, err := reader.ReadAll()
	if err != nil {
		return nil, fmt.Errorf("CSV 格式读取失败: %w", err)
	}
	if len(records) < 2 {
		return nil, fmt.Errorf("CSV 文件内容为空或仅包含表头")
	}

	cleanStr := func(s string) string {
		s = strings.TrimPrefix(s, "\ufeff")
		return strings.Trim(strings.ToLower(strings.TrimSpace(s)), "\ufeff \t\r\n\"'")
	}

	headerRow := records[0]
	colMap := make(map[string]int)
	for i, h := range headerRow {
		colMap[cleanStr(h)] = i
	}

	findCol := func(names ...string) int {
		for _, name := range names {
			if idx, ok := colMap[cleanStr(name)]; ok {
				return idx
			}
		}
		return -1
	}

	termIdx := findCol("term", "术语", "缩写", "专有名词", "名称", "name")
	fullNameIdx := findCol("full_name", "fullname", "全称", "英文全称")
	moduleIdx := findCol("module", "所属模块", "模块", "组件")
	defIdx := findCol("definition", "定义", "机理定义", "核心业务机理定义", "解释", "说明", "desc", "description")
	impactIdx := findCol("failure_impact", "failureimpact", "impact", "故障影响", "影响", "异常影响", "连锁反应与影响", "异常连锁反应与影响")
	patternIdx := findCol("common_patterns", "commonpatterns", "patterns", "常见特征模式", "特征模式", "特征词", "日志常见匹配词", "匹配词", "匹配模式")

	var terms []model.AIGlossaryTerm
	for _, row := range records[1:] {
		getVal := func(idx int) string {
			if idx >= 0 && idx < len(row) {
				return strings.TrimSpace(row[idx])
			}
			return ""
		}

		term := getVal(termIdx)
		if term == "" {
			continue
		}

		patStr := getVal(patternIdx)
		var patterns []string
		if patStr != "" {
			splitFn := func(c rune) bool {
				return c == ';' || c == '；' || c == ',' || c == '，' || c == '|' || c == '\n' || c == '\r'
			}
			for _, part := range strings.FieldsFunc(patStr, splitFn) {
				p := strings.TrimSpace(part)
				if p != "" {
					patterns = append(patterns, p)
				}
			}
		}

		terms = append(terms, model.AIGlossaryTerm{
			Term:           term,
			FullName:       getVal(fullNameIdx),
			Module:         getVal(moduleIdx),
			Definition:     getVal(defIdx),
			FailureImpact:  getVal(impactIdx),
			CommonPatterns: patterns,
		})
	}

	return terms, nil
}

// parseAIGlossaryFromJSON 从 JSON 字节流解析专业术语列表 (支持纯数组或带 glossary/terms/data/items 包装的对象)
func parseAIGlossaryFromJSON(rawBytes []byte) ([]model.AIGlossaryTerm, error) {
	var directList []model.AIGlossaryTerm
	if err := json.Unmarshal(rawBytes, &directList); err == nil && len(directList) > 0 {
		var valid []model.AIGlossaryTerm
		for _, t := range directList {
			if strings.TrimSpace(t.Term) != "" {
				valid = append(valid, t)
			}
		}
		if len(valid) > 0 {
			return valid, nil
		}
	}

	var wrapper struct {
		Glossary []model.AIGlossaryTerm `json:"glossary"`
		Terms    []model.AIGlossaryTerm `json:"terms"`
		Data     []model.AIGlossaryTerm `json:"data"`
		Items    []model.AIGlossaryTerm `json:"items"`
	}
	if err := json.Unmarshal(rawBytes, &wrapper); err != nil {
		return nil, err
	}

	var candidate []model.AIGlossaryTerm
	if len(wrapper.Glossary) > 0 {
		candidate = wrapper.Glossary
	} else if len(wrapper.Terms) > 0 {
		candidate = wrapper.Terms
	} else if len(wrapper.Data) > 0 {
		candidate = wrapper.Data
	} else if len(wrapper.Items) > 0 {
		candidate = wrapper.Items
	}

	var valid []model.AIGlossaryTerm
	for _, t := range candidate {
		if strings.TrimSpace(t.Term) != "" {
			valid = append(valid, t)
		}
	}
	if len(valid) == 0 {
		return nil, fmt.Errorf("未能从 JSON 中解析出包含有效 term 字段的术语列表")
	}
	return valid, nil
}

// handleAINoise 误报规则增删改查与标记接口
