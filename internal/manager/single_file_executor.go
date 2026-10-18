package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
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
)

var (
	ErrArchiveNotFound       = errors.New("归档日志不存在")
	ErrInvalidFilePath       = errors.New("非法的文件路径参数")
	ErrLogFileNotFound       = errors.New("日志文件不存在或为目录")
	ErrWorkerBadGateway      = errors.New("远程 Worker 节点扫描接口通信失败")
	ErrWorkerConflict        = errors.New("日志源文件在 Worker 节点上发生冲突")
	ErrWorkerUnauthorized    = errors.New("Worker 节点集群通信凭证无效或未授权")
	ErrWorkerForbidden       = errors.New("Worker 节点拒绝访问路径 (越权或路径不合法)")
	ErrWorkerTooManyRequests = errors.New("Worker 节点扫描任务并发已达上限")
	ErrResultTooLarge        = errors.New("推演结果超出最大允许大小")
)

// SingleFileStartInfo 启动元数据
type SingleFileStartInfo struct {
	ArchiveID string `json:"archive_id"`
	FilePath  string `json:"file_path"`
	Model     string `json:"model"`
	Provider  string `json:"provider"`
}

// SingleFileExecutionCallbacks 执行流水线回调集合
type SingleFileExecutionCallbacks struct {
	OnStart            func(info SingleFileStartInfo) error
	OnStageChange      func(stage model.SingleFileAIRunStage, message string) error
	OnStats            func(stats model.SingleFileAIScanStats) error
	OnEvents           func(events []ai.SingleFileEvent) error
	OnLLMStart         func(info ai.SingleFileLLMStartInfo) error
	OnAgentThought     func(thought string, hop int) error
	OnAgentAction      func(action, input string, hop int) error
	OnAgentObservation func(observation string, hop int) error
	OnChunk            func(chunk string) error
	OnCoverageWarning  func(warning string) error
}

// executeSingleFileAnalysisSeam 可复用的单文件 AI 深度分析执行 Seam (解耦核心推演与 HTTP 路由)
func (s *Server) executeSingleFileAnalysisSeam(
	ctx context.Context,
	username string,
	archiveID string,
	cleanRelPath string,
	targetLevels []string,
	options model.SingleFileAIScanOptions,
	cb SingleFileExecutionCallbacks,
) (*model.SingleFileAIAnalysisResult, error) {
	if s.aiSvc == nil {
		return nil, errors.New("AI 诊断服务未初始化")
	}

	archive, err := s.store.GetArchive(archiveID)
	if err != nil || archive == nil {
		return nil, ErrArchiveNotFound
	}

	ctrl := s.getAdmissionController()
	limits := ctrl.Limits()

	// 统一配置扫描 CPU 约束
	options.MaxScanCPU = limits.MaxScanCPU
	options.ArchiveID = archiveID

	cfg, _ := s.aiSvc.GetEffectiveConfig(username)

	var expectedVersion string
	var expectedSize int64
	var fullPath string
	var fileVersion string
	var fileSize int64
	var cleanup func()
	defer func() {
		if cleanup != nil {
			cleanup()
		}
	}()

	bypassCache := options.BypassCache

	// 1. 远程 Worker 存储感知与元数据预检
	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		if cb.OnStageChange != nil {
			if err := cb.OnStageChange(model.SingleFileStageTransfer, "正在探测远程 Worker 节点日志元数据..."); err != nil {
				return nil, err
			}
		}

		transferStart := time.Now()
		remoteURL := fmt.Sprintf("http://%s:%d/api/worker/storage/download-file?path=%s&extract_path=%s",
			archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(cleanRelPath), url.QueryEscape(archive.ExtractPath))
		headReq, hErr := http.NewRequestWithContext(ctx, http.MethodHead, remoteURL, nil)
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
				if sfm := s.getSingleFileMetrics(); sfm != nil {
					sfm.RecordStageDuration("transfer", time.Since(transferStart).Seconds())
				}
				if headResp.StatusCode == http.StatusNotFound {
					return nil, fmt.Errorf("%w: %s", ErrLogFileNotFound, cleanRelPath)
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
							return nil, fmt.Errorf("%w: 远程日志文件大小 (%d 字节) 超过最大限制 (%d 字节)", ErrInputTooLarge, expectedSize, limits.MaxInputBytes)
						}

						// 缓存预检
						if !bypassCache {
							cacheKey := s.aiSvc.BuildInferenceCacheIdentity(username, archiveID, cleanRelPath, expectedVersion, targetLevels, options)
							if cachedRec, hit := s.aiSvc.GetCachedRecord(cacheKey); hit && cachedRec != nil {
								return s.replayCachedRecordThroughCallbacks(ctx, username, cachedRec, cb)
							}
						}
					}
				}
			}
		}

		// 2. 尝试 Worker 节点就地结构化扫描 RPC (免全量下载)
		if cb.OnStageChange != nil {
			_ = cb.OnStageChange(model.SingleFileStageScan, "正在发起 Worker 节点就地结构化特征扫描...")
		}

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

		scanStart := time.Now()
		scanBodyBytes, _ := json.Marshal(scanReqBody)
		scanURL := fmt.Sprintf("http://%s:%d/api/worker/storage/scan-file", archive.StorageNodeIP, archive.StorageNodePort)
		scanReq, sReqErr := http.NewRequestWithContext(ctx, http.MethodPost, scanURL, bytes.NewReader(scanBodyBytes))
		if sReqErr != nil {
			return nil, fmt.Errorf("构造扫描请求失败: %w", sReqErr)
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
			return nil, fmt.Errorf("%w: %v", ErrWorkerBadGateway, scanErr)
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
				return nil, fmt.Errorf("%w: 读取扫描响应失败: %v", ErrWorkerBadGateway, readErr)
			}
			if int64(len(bodyBytes)) > maxResultBytes {
				return nil, fmt.Errorf("%w: Worker 节点扫描响应体积超出最大限制 (%d 字节)", ErrWorkerBadGateway, maxResultBytes)
			}

			var scanData model.WorkerScanFileResponse
			dec := json.NewDecoder(bytes.NewReader(bodyBytes))
			if decErr := dec.Decode(&scanData); decErr != nil || scanData.Stats == nil {
				return nil, fmt.Errorf("%w: Worker 节点返回的扫描响应格式损坏或缺少 Stats", ErrWorkerBadGateway)
			}
			var trailing interface{}
			if err := dec.Decode(&trailing); err != io.EOF {
				return nil, fmt.Errorf("%w: Worker 节点返回的扫描响应包含非法额外尾部数据", ErrWorkerBadGateway)
			}
			if strings.TrimSpace(scanData.FileVersion) == "" {
				return nil, fmt.Errorf("%w: Worker 节点返回的文件版本指纹为空", ErrWorkerBadGateway)
			}
			if scanData.FileSize < 0 || scanData.FileSize > limits.MaxInputBytes {
				return nil, fmt.Errorf("%w: Worker 节点返回的文件大小 (%d 字节) 非法或超出最大输入限制", ErrInputTooLarge, scanData.FileSize)
			}
			if expectedVersion != "" && scanData.FileSize != expectedSize {
				return nil, fmt.Errorf("%w: 文件大小不一致 (期望: %d, 实际: %d)", ErrWorkerConflict, expectedSize, scanData.FileSize)
			}
			if expectedVersion != "" && scanData.FileVersion != expectedVersion {
				return nil, fmt.Errorf("%w: 文件版本不一致 (期望: %s, 实际: %s)", ErrWorkerConflict, expectedVersion, scanData.FileVersion)
			}
			if cleanRelPath == "" || cleanRelPath != filepath.Clean(cleanRelPath) {
				return nil, ErrInvalidFilePath
			}
			if len(scanData.Events) > 300 {
				return nil, fmt.Errorf("%w: Worker 节点返回的事件数量超出安全上限", ErrWorkerBadGateway)
			}
			if scanReqBody.RuleVersion != "" && scanData.RuleVersion != "" && scanData.RuleVersion != scanReqBody.RuleVersion {
				return nil, fmt.Errorf("%w: 扫描规则版本不一致 (期望: %s, 实际: %s)", ErrWorkerConflict, scanReqBody.RuleVersion, scanData.RuleVersion)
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

			if sfm := s.getSingleFileMetrics(); sfm != nil {
				sfm.RecordStageDuration("scan", time.Since(scanStart).Seconds())
				sfm.RecordInputBytes("transfer", int64(len(bodyBytes)))
				sfm.RecordInputBytes("scanned", scanData.FileSize)
			}
		} else if scanResp.StatusCode == http.StatusNotFound {
			if scanResp.Header.Get("X-Worker-Scan-Supported") == "true" {
				return nil, fmt.Errorf("%w: %s", ErrLogFileNotFound, cleanRelPath)
			}
			// 仅老 Worker 降级回退
			workerScanSucceeded = false
		} else if scanResp.StatusCode == http.StatusUnauthorized {
			return nil, ErrWorkerUnauthorized
		} else if scanResp.StatusCode == http.StatusForbidden {
			return nil, ErrWorkerForbidden
		} else if scanResp.StatusCode == http.StatusRequestEntityTooLarge {
			return nil, ErrInputTooLarge
		} else if scanResp.StatusCode == http.StatusConflict {
			b, _ := io.ReadAll(io.LimitReader(scanResp.Body, 1024))
			return nil, fmt.Errorf("%w: %s", ErrWorkerConflict, string(b))
		} else if scanResp.StatusCode == http.StatusTooManyRequests {
			return nil, ErrWorkerTooManyRequests
		} else {
			b, _ := io.ReadAll(io.LimitReader(scanResp.Body, 4096))
			return nil, fmt.Errorf("Worker 节点扫描执行失败 (HTTP %d): %s", scanResp.StatusCode, string(b))
		}

		if !workerScanSucceeded {
			if cb.OnStageChange != nil {
				_ = cb.OnStageChange(model.SingleFileStageTransfer, "检测到旧版 Worker，正在安全回退至流式分块下载...")
			}
			fallbackTransferStart := time.Now()
			var resolveErr error
			fullPath, cleanRelPath, fileVersion, fileSize, cleanup, resolveErr = s.resolveSingleLogFileWithMeta(ctx, archive, cleanRelPath, expectedVersion, expectedSize)
			if resolveErr != nil {
				return nil, resolveErr
			}
			if sfm := s.getSingleFileMetrics(); sfm != nil {
				sfm.RecordStageDuration("transfer", time.Since(fallbackTransferStart).Seconds())
				sfm.RecordInputBytes("transfer", fileSize)
				sfm.RecordInputBytes("scanned", fileSize)
			}
		}
	} else {
		// 本地日志解析
		if cb.OnStageChange != nil {
			if err := cb.OnStageChange(model.SingleFileStageScan, "正在定位并扫描本地归档日志..."); err != nil {
				return nil, err
			}
		}
		var resolveErr error
		fullPath, cleanRelPath, fileVersion, fileSize, cleanup, resolveErr = s.resolveSingleLogFileWithMeta(ctx, archive, cleanRelPath, expectedVersion, expectedSize)
		if resolveErr != nil {
			return nil, resolveErr
		}
	}

	options.FileVersion = fileVersion
	options.FileSize = fileSize

	// 本地/降级完成后的第二重缓存预检
	if !bypassCache && fileVersion != "" {
		cacheKey := s.aiSvc.BuildInferenceCacheIdentity(username, archiveID, cleanRelPath, fileVersion, targetLevels, options)
		if cachedRec, hit := s.aiSvc.GetCachedRecord(cacheKey); hit && cachedRec != nil {
			return s.replayCachedRecordThroughCallbacks(ctx, username, cachedRec, cb)
		}
	}

	if cb.OnStart != nil {
		if err := cb.OnStart(SingleFileStartInfo{
			ArchiveID: archiveID,
			FilePath:  cleanRelPath,
			Model:     cfg.Model,
			Provider:  cfg.Provider,
		}); err != nil {
			return nil, err
		}
	}

	if cb.OnStageChange != nil {
		if err := cb.OnStageChange(model.SingleFileStageModel, "正在向大模型提交结构化特征并深度推演..."); err != nil {
			return nil, err
		}
	}

	var accumulatedResultBytes int64
	maxResultBytes := limits.MaxResultSizeBytes
	if maxResultBytes <= 0 {
		maxResultBytes = 10 * 1024 * 1024
	}

	llmStartTime := time.Now()
	var firstTokenOnce sync.Once

	seamCallbacks := ai.SingleFileAICallbacks{
		OnScanComplete: func(duration time.Duration, bytesScanned int64) error {
			if sfm := s.getSingleFileMetrics(); sfm != nil {
				sfm.RecordStageDuration("scan", duration.Seconds())
				sfm.RecordInputBytes("scanned", bytesScanned)
			}
			return nil
		},
		OnStats: func(stats model.SingleFileAIScanStats) error {
			stats.ArchiveID = archiveID
			if cb.OnStats != nil {
				return cb.OnStats(stats)
			}
			return nil
		},
		OnEvents: func(events []ai.SingleFileEvent) error {
			if cb.OnEvents != nil {
				return cb.OnEvents(events)
			}
			return nil
		},
		OnLLMStart: func(info ai.SingleFileLLMStartInfo) error {
			if !info.FromCache {
				llmStartTime = time.Now()
			}
			if cb.OnLLMStart != nil {
				return cb.OnLLMStart(info)
			}
			return nil
		},
		OnFirstToken: func() {
			firstTokenOnce.Do(func() {
				if sfm := s.getSingleFileMetrics(); sfm != nil {
					sfm.RecordStageDuration("first_token", time.Since(llmStartTime).Seconds())
				}
			})
		},
		OnAgentThought: func(thought string, hop int) error {
			if cb.OnAgentThought != nil {
				return cb.OnAgentThought(thought, hop)
			}
			return nil
		},
		OnAgentAction: func(action, input string, hop int) error {
			if cb.OnAgentAction != nil {
				return cb.OnAgentAction(action, input, hop)
			}
			return nil
		},
		OnAgentObservation: func(observation string, hop int) error {
			if cb.OnAgentObservation != nil {
				return cb.OnAgentObservation(observation, hop)
			}
			return nil
		},
		OnChunk: func(chunk string) error {
			accumulatedResultBytes += int64(len(chunk))
			if accumulatedResultBytes > maxResultBytes {
				if cb.OnCoverageWarning != nil {
					_ = cb.OnCoverageWarning("推演结果生成体积已达最大上限 (10MB)，已自动截断")
				}
				return ErrResultTooLarge
			}
			if cb.OnChunk != nil {
				return cb.OnChunk(chunk)
			}
			return nil
		},
	}

	result, analyzeErr := s.aiSvc.StreamAnalyzeSingleFileWithOptions(
		ctx,
		username,
		fullPath,
		cleanRelPath,
		targetLevels,
		options,
		seamCallbacks,
	)

	if cb.OnStageChange != nil {
		if err := cb.OnStageChange(model.SingleFileStageVerify, "正在汇总推演诊断结论与证据链..."); err != nil {
			return nil, err
		}
	}

	return result, analyzeErr
}

// replayCachedRecordThroughCallbacks 将二级持久化缓存记录通过回调统一回放
func (s *Server) replayCachedRecordThroughCallbacks(
	ctx context.Context,
	username string,
	cachedRec *model.SingleFileAICachedRecord,
	cb SingleFileExecutionCallbacks,
) (*model.SingleFileAIAnalysisResult, error) {
	if cachedRec == nil {
		return nil, errors.New("cached record is nil")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	ctrl := s.getAdmissionController()
	limits := ctrl.Limits()
	maxResultBytes := limits.MaxResultSizeBytes
	if maxResultBytes <= 0 {
		maxResultBytes = 10 * 1024 * 1024
	}

	finalContent := cachedRec.FinalContent
	if int64(len(finalContent)) > maxResultBytes {
		finalContent = finalContent[:maxResultBytes]
		if cb.OnCoverageWarning != nil {
			_ = cb.OnCoverageWarning("缓存推演结果生成体积已达最大上限 (10MB)，已自动截断")
		}
	}

	if cb.OnStageChange != nil {
		if err := cb.OnStageChange(model.SingleFileStageDone, "⚡ 命中持久化缓存，极速回放推演报告..."); err != nil {
			return nil, err
		}
	}

	cfg, _ := s.aiSvc.GetEffectiveConfig(username)

	if cb.OnStart != nil {
		if err := cb.OnStart(SingleFileStartInfo{
			ArchiveID: cachedRec.ArchiveID,
			FilePath:  cachedRec.FilePath,
			Model:     cfg.Model,
			Provider:  cfg.Provider,
		}); err != nil {
			return nil, err
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	stats := cachedRec.Stats
	stats.FromCache = true
	if cb.OnStats != nil {
		if err := cb.OnStats(stats); err != nil {
			return nil, err
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if cb.OnEvents != nil && len(cachedRec.Events) > 0 {
		if err := cb.OnEvents(cachedRec.Events); err != nil {
			return nil, err
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if cb.OnLLMStart != nil {
		if err := cb.OnLLMStart(ai.SingleFileLLMStartInfo{
			IsExternal: strings.TrimSpace(cfg.BaseURL) != "",
			Model:      cfg.Model,
			Provider:   cfg.Provider,
			BaseURL:    cfg.BaseURL,
			Prompt:     cachedRec.Prompt,
			FromCache:  true,
		}); err != nil {
			return nil, err
		}
	}

	for _, trace := range cachedRec.AgentTraces {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if trace.Thought != "" && cb.OnAgentThought != nil {
			if err := cb.OnAgentThought(trace.Thought, trace.HopIndex); err != nil {
				return nil, err
			}
		}
		if trace.ToolName != "" && cb.OnAgentAction != nil {
			if err := cb.OnAgentAction(trace.ToolName, trace.ActionInput, trace.HopIndex); err != nil {
				return nil, err
			}
		}
		if trace.Observation != "" && cb.OnAgentObservation != nil {
			if err := cb.OnAgentObservation(trace.Observation, trace.HopIndex); err != nil {
				return nil, err
			}
		}
	}

	if err := ctx.Err(); err != nil {
		return nil, err
	}

	if cb.OnChunk != nil && finalContent != "" {
		if err := cb.OnChunk(finalContent); err != nil {
			return nil, err
		}
	}

	res := &model.SingleFileAIAnalysisResult{
		Status:           cachedRec.Status,
		Stats:            stats,
		Events:           cachedRec.Events,
		FinalContent:     finalContent,
		FromCache:        true,
		CitationReport:   cachedRec.CitationReport,
		CoverageWarnings: cachedRec.CoverageWarnings,
		AIAnalysis:       cachedRec.AIAnalysis,
		RuleVersion:      cachedRec.RuleVersion,
		AgentTraces:      cachedRec.AgentTraces,
		PeerEvidences:    cachedRec.PeerEvidences,
		Prompt:           cachedRec.Prompt,
		IsExternal:       strings.TrimSpace(cfg.BaseURL) != "",
	}
	if res.Status == "" {
		res.Status = "completed"
	}
	return res, nil
}

// probeSourceIdentity 探测并返回稳定的日志数据源版本与文件大小 (支持远程 Worker 与本地解压文件)
func (s *Server) probeSourceIdentity(ctx context.Context, archiveID, cleanRelPath string) (fileVersion string, fileSize int64, err error) {
	if s.store == nil {
		return "", 0, errors.New("store not available")
	}
	archive, aErr := s.store.GetArchive(archiveID)
	if aErr != nil {
		return "", 0, fmt.Errorf("%w: %s", ErrArchiveNotFound, archiveID)
	}

	if archive.StorageNodeIP != "" && archive.StorageNodePort > 0 && archive.StorageNodeID != "manager_primary" {
		remoteURL := fmt.Sprintf("http://%s:%d/api/worker/storage/download-file?path=%s&extract_path=%s",
			archive.StorageNodeIP, archive.StorageNodePort, url.QueryEscape(cleanRelPath), url.QueryEscape(archive.ExtractPath))
		headReq, hErr := http.NewRequestWithContext(ctx, http.MethodHead, remoteURL, nil)
		if hErr != nil {
			return "", 0, hErr
		}
		headReq.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
		client := s.httpClient
		if client == nil {
			client = s.controlClient
		}
		if client == nil {
			client = &http.Client{Timeout: 10 * time.Second}
		}
		headResp, headErr := client.Do(headReq)
		if headErr != nil {
			return "", 0, headErr
		}
		defer headResp.Body.Close()
		if headResp.StatusCode == http.StatusNotFound {
			return "", 0, fmt.Errorf("%w: %s", ErrLogFileNotFound, cleanRelPath)
		}
		if headResp.StatusCode == http.StatusOK {
			sizeStr := headResp.Header.Get("X-File-Size")
			modNanoStr := headResp.Header.Get("X-File-ModTime-Nano")
			if sizeStr != "" && modNanoStr != "" {
				rSize, _ := strconv.ParseInt(sizeStr, 10, 64)
				return fmt.Sprintf("%s_%s", sizeStr, modNanoStr), rSize, nil
			}
		}
		return "", 0, nil
	}

	// 本地候选解压或存储路径
	candidates := []string{
		filepath.Join(archive.ExtractPath, cleanRelPath),
		filepath.Join(s.cfg.DataDir, "extracted", archiveID, cleanRelPath),
	}
	for _, cand := range candidates {
		if fi, sErr := os.Stat(cand); sErr == nil && !fi.IsDir() {
			return fmt.Sprintf("%d_%d", fi.Size(), fi.ModTime().UnixNano()), fi.Size(), nil
		}
	}
	return "", 0, nil
}
