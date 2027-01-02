package manager

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/console"
	"dist-log-analyzer/internal/embeddingruntime"
	"dist-log-analyzer/internal/fsutil"
	"dist-log-analyzer/internal/loghub"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/rules"
	"dist-log-analyzer/internal/sandbox"
	"dist-log-analyzer/internal/store"
)

type SessionInfo struct {
	Username  string    `json:"username"`
	Role      string    `json:"role"`
	CreatedAt time.Time `json:"created_at"`
	ExpiresAt time.Time `json:"expires_at"`
}

type Server struct {
	cfg                      *config.Config
	store                    *store.Store
	scheduler                *Scheduler
	ha                       *HAManager
	aiSvc                    *ai.Service
	sessions                 sync.Map // token -> SessionInfo (兼容量化兼容 string)
	apiTokens                sync.Map // tokenHash -> *model.APIToken (自动化脚本独立凭证快速检索缓存)
	server                   *http.Server
	staticFS                 http.FileSystem
	httpClient               *http.Client
	controlClient            *http.Client // 控制面轻量调用客户端 (15秒超时)
	searchRequestsTotal      uint64
	searchLatencySumMs       uint64
	diffSem                  chan struct{} // 差分计算最大并发量控制信号量 (默认 3)
	admissionCtrl            *SingleFileAdmissionController
	singleFileRunMgr         *SingleFileRunManager
	singleFileMetrics        *SingleFileMetrics
	admissionMu              sync.Mutex
	serverCtx                context.Context
	serverCancel             context.CancelFunc
	diagnosisMu              sync.Mutex
	matJobIndex              sync.Map // matID -> jobID
	artifactJobIndex         sync.Map // artifactID -> jobID
	runtimeAuthCache         sync.Map // tokenHash -> runtimeAuthCacheEntry
	userAuthCache            sync.Map // username -> userAuthCacheEntry
	apiTokenLastUsedAt       sync.Map // tokenID -> time.Time
	lastTaskBroadcastNano    atomic.Int64
	taskBroadcastPending     atomic.Bool
	runtimeDiagnosisNext     map[string]bool   // guarded by diagnosisMu
	fairServeSeq             uint64            // guarded by diagnosisMu
	fairServeCursor          map[string]uint64 // guarded by diagnosisMu
	lastMaintainedAt         time.Time         // guarded by diagnosisMu
	runtimeStreamsMu         sync.Mutex
	runtimeStreams           map[string]map[chan runtimeControlEvent]struct{}
	executorTestMu           sync.Mutex
	executorTests            map[string]*runtimeExecutorTestSession
	skillBuildMu             sync.Mutex
	skillBuilds              map[string]*runtimeSkillBuildSession
	modelProxyMu             sync.Mutex
	modelProxyRequests       map[string]*modelProxyRequest
	taskNotifyMu             sync.Mutex
	taskNotifyCh             chan struct{}
	teiMu                    sync.Mutex
	teiMgr                   *embeddingruntime.Manager
	sandboxMu                sync.Mutex
	sandboxMgr               *sandbox.Manager
	listenMu                 sync.RWMutex
	listenAddr               string
	chatOutboundMu           sync.Mutex
	chatOutboundCh           chan struct{}
	chatIntentCompleter      func(ctx context.Context, username, system, prompt string) (string, error)
	chatVisionCompleter      func(ctx context.Context, username, system, prompt string, images []ai.VisionImage) (string, error)
	reporterCompleter        func(ctx context.Context, username string, agent *model.DiagnosisAgent, system, prompt string) (string, model.DiagnosisUsage, error)
	remoteReporterMu         sync.Mutex
	remoteReporterQueue      []*remoteReporterRequest
	remoteReporterByRun      map[string]*remoteReporterRequest
	chatExecutorCompleter    func(ctx context.Context, cfg model.AIConfig, req model.ExecutionModelRequest) (string, error)
	chatGatewayLLMCompleter  func(ctx context.Context, username string, selector ai.ModelSelector, system, prompt string) (string, model.AIConfig, ai.TokenUsage, error)
	chatGatewayToolCompleter func(ctx context.Context, username string, selector ai.ModelSelector, messages []ai.ChatMessage, tools []ai.ChatToolDefinition) (*ai.ChatToolTurnResponse, model.AIConfig, error)
	chatEphemeralMu          sync.RWMutex
	chatEphemeralTokens      map[string]*chatEphemeralMCPSession
	chatAsyncExecMu          sync.Mutex
	chatAsyncExecs           map[string]*chatAsyncExecutorRun
	chatAsyncFastAckWait     time.Duration
	chatRPCMu                sync.Mutex
	chatRPCPending           map[string]chan model.ChatBridgeRPCReply
	chatRPCSubs              map[string]map[chan model.ChatBridgeRPCRequest]struct{}
	chatGroupSlotMu          sync.Mutex
	chatPipelineMu           fsutil.KeyedMutex
	chatSessionMu            fsutil.KeyedMutex
	chatSessionCompactor     func(ctx context.Context, username, prevSummary string, evicted []model.ChatSessionTurn) (string, error)
	chatSessionCompactingMu  sync.Mutex
	chatSessionCompacting    map[string]bool
	chatActiveUploads        map[string][]chatActiveUploadEntry
	clientReleaseCacheMu     sync.RWMutex
	clientReleaseCache       map[string]cachedClientRelease
	logHubMu                 sync.Mutex
	logHub                   *loghub.Hub
	archiveAppendMu          sync.Mutex
	archiveAppendWaiters     map[string]chan struct{}
	archiveSerialLocks       map[string]*sync.Mutex
}

// ListenAddr returns the actual bound TCP address after Start binds the listener.
func (s *Server) ListenAddr() string {
	s.listenMu.RLock()
	defer s.listenMu.RUnlock()
	return s.listenAddr
}

func (s *Server) getTEIManager() *embeddingruntime.Manager {
	s.teiMu.Lock()
	defer s.teiMu.Unlock()
	if s.teiMgr == nil {
		s.teiMgr = embeddingruntime.NewManager(func(dep *model.TEIDeployment) {
			if s.store != nil && dep != nil {
				_ = s.store.SaveTEIDeployment(dep)
			}
		})
	}
	return s.teiMgr
}

func (s *Server) notifyTaskAvailable() {
	s.taskNotifyMu.Lock()
	if s.taskNotifyCh != nil {
		close(s.taskNotifyCh)
		s.taskNotifyCh = nil
	}
	s.taskNotifyMu.Unlock()
	s.broadcastTaskAvailableToRuntimes(nil)
}

func (s *Server) waitTaskNotify() <-chan struct{} {
	s.taskNotifyMu.Lock()
	defer s.taskNotifyMu.Unlock()
	if s.taskNotifyCh == nil {
		s.taskNotifyCh = make(chan struct{})
	}
	return s.taskNotifyCh
}

func (s *Server) ServerContext() context.Context {
	if s.serverCtx != nil {
		return s.serverCtx
	}
	return context.Background()
}

func (s *Server) getAdmissionController() *SingleFileAdmissionController {
	s.admissionMu.Lock()
	defer s.admissionMu.Unlock()
	if s.admissionCtrl != nil {
		return s.admissionCtrl
	}
	var limits model.SingleFileAILimits
	if s.cfg != nil {
		limits = s.cfg.SingleFileAI
	}
	s.admissionCtrl = NewSingleFileAdmissionController(limits)
	if s.singleFileMetrics != nil {
		s.admissionCtrl.SetMetricsRecorder(s.singleFileMetrics)
	}
	return s.admissionCtrl
}

func (s *Server) getSingleFileMetrics() *SingleFileMetrics {
	s.admissionMu.Lock()
	defer s.admissionMu.Unlock()
	if s.singleFileMetrics != nil {
		return s.singleFileMetrics
	}
	ctrl := s.admissionCtrl
	if ctrl == nil {
		var limits model.SingleFileAILimits
		if s.cfg != nil {
			limits = s.cfg.SingleFileAI
		}
		ctrl = NewSingleFileAdmissionController(limits)
		s.admissionCtrl = ctrl
	}
	s.singleFileMetrics = NewSingleFileMetrics(ctrl)
	ctrl.SetMetricsRecorder(s.singleFileMetrics)
	if s.aiSvc != nil {
		s.aiSvc.SetCacheMetricsRecorder(s.singleFileMetrics)
	}
	return s.singleFileMetrics
}

func (s *Server) getSingleFileRunManager() *SingleFileRunManager {
	s.admissionMu.Lock()
	defer s.admissionMu.Unlock()
	if s.singleFileRunMgr != nil {
		return s.singleFileRunMgr
	}
	s.singleFileRunMgr = NewSingleFileRunManager(s)
	return s.singleFileRunMgr
}

// canUserAccessArchive follows the shared archive read policy: archive:view includes
// archives uploaded by other members. Upload ownership controls deletion, not reading.
// AI sessions and runs enforce their own user ownership separately.
func (s *Server) canUserAccessArchive(user *model.User, archiveID string) bool {
	if user == nil || user.Status != "active" || user.Role == "guest" {
		return false
	}
	if user.Role == "admin" {
		return true
	}
	if !user.HasPermission(model.PermArchiveView) {
		return false
	}
	archive, err := s.store.GetArchive(archiveID)
	if err != nil || archive == nil {
		return false
	}
	return true
}

func NewServer(cfg *config.Config, s *store.Store, staticFS http.FileSystem) *Server {
	transport := &http.Transport{
		MaxIdleConns:        256,
		MaxIdleConnsPerHost: 128,
		IdleConnTimeout:     90 * time.Second,
	}

	controlTransport := &http.Transport{
		MaxIdleConns:        200,
		MaxIdleConnsPerHost: 100,
		IdleConnTimeout:     60 * time.Second,
	}

	aiService, err := ai.NewService(s, cfg.AI)
	if err != nil {
		log.Printf("⚠️ 初始化 AI 智能服务失败: %v", err)
	}
	if aiService != nil && cfg != nil {
		aiService.SetLimits(cfg.SingleFileAI)
	}

	srv := &Server{
		cfg:       cfg,
		store:     s,
		scheduler: NewScheduler(s, cfg.ClusterToken),
		ha:        NewHAManager(cfg, s),
		aiSvc:     aiService,
		staticFS:  staticFS,
		httpClient: &http.Client{
			Transport: transport,
			Timeout:   30 * time.Minute,
		},
		controlClient: &http.Client{
			Transport: controlTransport,
			Timeout:   15 * time.Second,
		},
		diffSem: make(chan struct{}, 3),
	}
	var limits model.SingleFileAILimits
	if cfg != nil {
		limits = cfg.SingleFileAI
	}
	srv.admissionCtrl = NewSingleFileAdmissionController(limits)
	srv.singleFileMetrics = NewSingleFileMetrics(srv.admissionCtrl)
	srv.admissionCtrl.SetMetricsRecorder(srv.singleFileMetrics)
	if aiService != nil {
		aiService.SetCacheMetricsRecorder(srv.singleFileMetrics)
	}
	srv.scheduler.SetOnArchiveStateChange(srv.onChatPipelineArchiveReady)
	srv.serverCtx, srv.serverCancel = context.WithCancel(context.Background())
	if aiService != nil {
		aiService.SetExecutionProxy(srv.completeExecutionModel)
		aiService.SetExecutionProxyStream(srv.streamExecutionModel)
	}
	if s != nil {
		if recCount, recErr := s.RecoverInterruptedSingleFileRuns(); recErr != nil {
			log.Printf("[SingleFileAI] 恢复未完成中断任务失败: %v", recErr)
		} else if recCount > 0 {
			log.Printf("[SingleFileAI] 成功恢复并标记 %d 条未完成中断任务", recCount)
		}
	}
	srv.singleFileRunMgr = NewSingleFileRunManager(srv)
	// 预加载所有有效 API Token 到内存缓存
	if s != nil {
		if tokens, err := s.ListAPITokens(); err == nil {
			for _, tok := range tokens {
				if tok.Status == "active" {
					srv.apiTokens.Store(tok.TokenHash, tok)
				}
			}
		}
	}
	if aiService != nil {
		aiService.SetArchiveInvestigator(&serverArchiveInvestigator{srv: srv})
	}
	// 清理已废弃的旧预置规则 (Ceph, HDFS, MinIO 以及原 DistributedSystem 专用规则，仅保留 Generic 通用规则)
	if existingRules, err := s.ListRules(); err == nil {
		for _, er := range existingRules {
			if strings.EqualFold(er.StorageType, "DistributedSystem") ||
				strings.EqualFold(er.StorageType, "Ceph") ||
				strings.EqualFold(er.StorageType, "HDFS") ||
				strings.EqualFold(er.StorageType, "MinIO") ||
				strings.EqualFold(er.StorageType, "GlusterFS") ||
				strings.HasPrefix(er.ID, "rule_dist_") ||
				strings.HasPrefix(er.ID, "rule_ceph_") ||
				strings.HasPrefix(er.ID, "rule_hdfs_") ||
				strings.HasPrefix(er.ID, "rule_minio_") {
				_ = s.DeleteRule(er.ID)
			}
		}
	}

	// 初始化或增量补充内置通用分布式系统预设规则 (自动平滑迁移已有规则的限定范围、5层架构分层与因果角色)
	for _, r := range rules.DefaultPresets() {
		existing, _ := s.GetRule(r.ID)
		if existing == nil {
			_ = s.SaveRule(r)
		} else {
			updated := false
			if existing.FilePathPattern == "" && r.FilePathPattern != "" {
				existing.FilePathPattern = r.FilePathPattern
				updated = true
			}
			if existing.Layer <= 0 && r.Layer > 0 {
				existing.Layer = r.Layer
				updated = true
			}
			if existing.Role == "" && r.Role != "" {
				existing.Role = r.Role
				updated = true
			}
			if updated {
				_ = s.SaveRule(existing)
			}
		}
	}

	// 启动时自动巡检同步附带的 Agent 客户端安装包至数据目录
	srv.syncBundledClientPackages()

	return srv
}

func (s *Server) Start(ctx context.Context) error {
	// 将标准库 log 输出实时镜像到统一系统日志中心 (退出时解绑避免测试串扰)
	console.SetLogSink(func(line string) {
		s.getLogHub().PublishRawLine("manager", line)
	})

	// 启动 HA 状态机与数据同步
	s.ha.Start(ctx)

	// 启动业务计算节点心跳存活与自动故障告警监控协程
	model.SafeGo("NodeHealthAndAlarmMonitor", func() { s.startNodeHealthAndAlarmMonitor(ctx) })

	// 启动登录会话后台过期清理协程 (24h 过期)
	model.SafeGo("SessionCleanup", func() { s.startSessionCleanup(ctx) })

	model.SafeGo("DiagnosisScheduler", func() { s.startDiagnosisScheduler(ctx) })
	model.SafeGo("AutopilotScheduler", func() { s.startAutopilotScheduler(ctx) })
	model.SafeGo("ChatPipelineSweeper", func() { s.startChatPipelineSweeper(ctx) })

	addr := fmt.Sprintf("%s:%d", s.cfg.ListenHost, s.cfg.Port)
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		console.SetLogSink(nil)
		s.recordSystemLog("ERROR", "manager", "manager", fmt.Sprintf("管理节点监听端口失败 addr=%s: %v", addr, err), "")
		return err
	}
	boundAddr := ln.Addr().String()
	s.listenMu.Lock()
	s.listenAddr = boundAddr
	s.listenMu.Unlock()

	s.server = &http.Server{
		Addr:              boundAddr,
		Handler:           s.Handler(),
		ReadHeaderTimeout: 15 * time.Second,  // 严格限制读取 HTTP 请求头时长，防范 Slowloris 慢速 DoS 攻击
		IdleTimeout:       120 * time.Second, // 空闲 keep-alive 连接回收
		MaxHeaderBytes:    1 << 20,
		// 注：针对支持 SSE 流式推演 (AI 根因分析可达数分钟) 与大日志包上传的服务器，
		// WriteTimeout 与 ReadTimeout 默认为 0 (无全局强制硬断)，由业务连接控制器与探针控制生命周期。
	}

	log.Printf("[Manager] 管理组件控制台已启动: http://%s (广播地址: %s)", boundAddr, s.cfg.AdvertiseIP)

	// 启动后台日志生命周期与磁盘容量自愈巡检协程
	model.SafeGo("RetentionLoop", func() { s.StartRetentionLoop(ctx) })

	go func() {
		<-ctx.Done()
		console.SetLogSink(nil)
		if s.serverCancel != nil {
			s.serverCancel()
		}
		if s.singleFileRunMgr != nil {
			s.singleFileRunMgr.Shutdown()
		}
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.server.Shutdown(shutdownCtx); err != nil {
			s.recordSystemLog("ERROR", "manager", "manager", fmt.Sprintf("HTTP 服务优雅关闭失败: %v", err), "")
		}
	}()

	if err := s.server.Serve(ln); err != nil && err != http.ErrServerClosed {
		s.recordSystemLog("ERROR", "manager", "manager", fmt.Sprintf("HTTP 服务异常退出: %v", err), "")
		return err
	}
	return nil
}

// Handler 返回完整装配好的 HTTP 路由处理器（包含 CORS、异常日志与 Panic 捕获、HA 状态守卫与 gzip 压缩，供生产运行与测试挂载使用）
func (s *Server) Handler() http.Handler {
	return s.corsMiddleware(s.httpLogMiddleware(s.haStateGuardMiddleware(s.gzipMiddleware(s.buildMux()))))
}

// buildMux 构建系统全量 HTTP 路由分发器
func (s *Server) buildMux() *http.ServeMux {
	mux := http.NewServeMux()
	mux.HandleFunc("/api/diagnosis/", s.handleDiagnosis)
	mux.HandleFunc("/api/logs/entries", s.handleSystemLogEntries)
	mux.HandleFunc("/api/logs/stream", s.handleSystemLogStream)
	mux.HandleFunc("/api/logs/sources", s.handleSystemLogSources)
	mux.HandleFunc("/api/logs/executors/stream", s.handleExecutorLogStream)
	mux.HandleFunc("/api/logs/executors/tail", s.handleExecutorLogTail)
	mux.HandleFunc("/api/logs/export", s.handleSystemLogExport)
	mux.HandleFunc("/api/logs/clear", s.handleSystemLogClear)
	mux.HandleFunc("/api/mcp", s.handleMCP)
	mux.HandleFunc("/.well-known/agent.json", s.handleAgentCard)
	mux.HandleFunc("/.well-known/agent-card.json", s.handleAgentCard)
	mux.HandleFunc("/api/agent/openapi.json", s.handleAgentOpenAPI)
	mux.HandleFunc("/api/agent/v1/", s.handleAgentV1)
	mux.HandleFunc("/api/chat/config", s.handleChatGatewayConfig)
	mux.HandleFunc("/api/chat/simulate", s.handleChatGatewaySimulate)
	mux.HandleFunc("/api/chat/pipelines", s.handleChatPipelines)
	mux.HandleFunc("/api/chat/pipelines/", s.handleChatPipelineByID)
	mux.HandleFunc("/api/audit/im-actions", s.handleIMActionAuditLogs)
	mux.HandleFunc("/api/audit/im-actions/export", s.handleIMActionAuditExport)
	mux.HandleFunc("/api/audit/im-actions/clear", s.handleIMActionAuditClear)
	mux.HandleFunc("/api/chat/v1/inbound", s.handleChatInbound)
	mux.HandleFunc("/api/chat/v1/outbound/stream", s.handleChatOutboundStream)
	mux.HandleFunc("/api/chat/v1/ack", s.handleChatAck)
	mux.HandleFunc("/api/chat/v1/archives/upload", s.handleChatArchiveUpload)
	mux.HandleFunc("/api/chat/v1/archives/", s.handleChatArchiveSubroute)
	mux.HandleFunc("/api/chat/v1/jobs/", s.handleChatJobSubroute)
	mux.HandleFunc("/api/chat/v1/uploads/complete", s.handleChatUploadComplete)
	mux.HandleFunc("/api/chat/v1/rpc/reply", s.handleChatBridgeRPCReply)

	// 静态前端文件托管
	if s.staticFS != nil {
		fileServer := http.FileServer(s.staticFS)
		mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
			p := r.URL.Path
			if strings.HasSuffix(p, ".js") || strings.HasSuffix(p, ".css") || strings.HasSuffix(p, ".html") || p == "/" {
				w.Header().Set("Cache-Control", "no-cache, no-store, must-revalidate")
			} else if strings.HasSuffix(p, ".svg") || strings.HasSuffix(p, ".png") || strings.HasSuffix(p, ".woff2") {
				w.Header().Set("Cache-Control", "public, max-age=86400")
			}
			fileServer.ServeHTTP(w, r)
		})
	}

	// 高可用 HA 路由
	mux.HandleFunc("/api/ha/status", s.handleHAStatus)
	mux.HandleFunc("/api/ha/config", s.handleHAConfig)
	mux.HandleFunc("/api/ha/heartbeat", s.handleHAHeartbeat)
	mux.HandleFunc("/api/ha/snapshot", s.handleHASnapshot)
	mux.HandleFunc("/api/ha/switchover", s.handleHASwitchover)
	mux.HandleFunc("/api/ha/promote", s.handleHAPromote)
	mux.HandleFunc("/api/ha/demote", s.handleHADemote)

	// 告警管理路由
	mux.HandleFunc("/api/alarms", s.handleAlarms)
	mux.HandleFunc("/api/alarms/report", s.handleAlarmReport)
	mux.HandleFunc("/api/alarms/summary", s.handleAlarmSummary)
	mux.HandleFunc("/api/alarms/clear-resolved", s.handleClearResolvedAlarms)
	mux.HandleFunc("/api/alarms/", s.handleAlarmItem)

	// 认证与用户管理
	mux.HandleFunc("/api/auth/login", s.handleLogin)
	mux.HandleFunc("/api/auth/logout", s.handleLogout)
	mux.HandleFunc("/api/auth/me", s.handleAuthMe)
	mux.HandleFunc("/api/users", s.handleUsers)
	mux.HandleFunc("/api/users/import", s.handleImportUsers)
	mux.HandleFunc("/api/users/export", s.handleExportUsers)
	mux.HandleFunc("/api/users/change-password", s.handleUserChangePassword)
	mux.HandleFunc("/api/users/", s.handleUserItem)
	mux.HandleFunc("/api/permissions", s.handlePermissions)
	mux.HandleFunc("/api/tokens", s.handleAPITokens)
	mux.HandleFunc("/api/tokens/", s.handleAPITokenItem)

	// 集群与节点管理
	mux.HandleFunc("/api/nodes", s.handleNodes)
	mux.HandleFunc("/api/nodes/maintenance", s.handleNodeMaintenance)
	mux.HandleFunc("/api/nodes/", s.handleNodeItem)
	mux.HandleFunc("/api/nodes/deploy", s.handleDeployWorker)
	mux.HandleFunc("/api/nodes/detect-disks", s.handleDetectDisks)
	mux.HandleFunc("/api/nodes/check-ports", s.handleCheckPorts)
	mux.HandleFunc("/api/cluster/heartbeat", s.handleClusterHeartbeat)
	mux.HandleFunc("/api/cluster/archive-callback", s.handleClusterArchiveCallback)
	mux.HandleFunc("/api/cluster/binary", s.handleDownloadBinary)
	mux.HandleFunc("/api/agent/install.sh", s.handleAgentInstallScript)
	mux.HandleFunc("/api/system/backup", s.handleSystemBackup)
	mux.HandleFunc("/api/system/version", s.handleSystemVersion)
	mux.HandleFunc("/api/system/config/export", s.handleExportUsers)
	mux.HandleFunc("/api/system/config/import", s.handleImportUsers)
	mux.HandleFunc("/api/system/upgrade", s.handleSystemUpgrade)
	mux.HandleFunc("/api/system/upgrade/logs", s.handleSystemUpgradeLogs)
	mux.HandleFunc("/api/system/upgrade/logs/detail", s.handleSystemUpgradeLogDetail)

	// 操作审计日志
	mux.HandleFunc("/api/audit/logs", s.handleAuditLogs)
	mux.HandleFunc("/api/audit/modules", s.handleAuditModules)
	mux.HandleFunc("/api/audit/export", s.handleAuditExport)
	mux.HandleFunc("/api/audit/clear", s.handleAuditClear)

	// 日志归档管理
	mux.HandleFunc("/api/archives", s.handleArchives)
	mux.HandleFunc("/api/archives/check-tag", s.handleCheckArchiveTag)
	mux.HandleFunc("/api/archives/upload", s.handleUploadArchive)
	mux.HandleFunc("/api/archives/pin", s.handleArchivePin)
	mux.HandleFunc("/api/archives/redetect-categories", s.handleRedetectArchiveCategories)
	mux.HandleFunc("/api/archives/", s.handleArchiveItem)
	mux.HandleFunc("/api/settings/retention", s.handleRetentionSettings)

	// 日志快速分享
	mux.HandleFunc("/api/shares", s.handleShares)
	mux.HandleFunc("/api/shares/", s.handleShareItem)

	// 检索
	mux.HandleFunc("/api/search", s.handleSearch)

	// 规则与诊断报告
	mux.HandleFunc("/api/rules", s.handleRules)
	mux.HandleFunc("/api/rules/export", s.handleExportRules)
	mux.HandleFunc("/api/rules/import", s.handleImportRules)
	mux.HandleFunc("/api/rules/reset", s.handleResetDefaultRules)
	mux.HandleFunc("/api/rules/reset-defaults", s.handleResetDefaultRules)
	mux.HandleFunc("/api/rules/", s.handleRuleItem)
	mux.HandleFunc("/api/reports/", s.handleReports)

	// 服务分类管理 (Generic 与自定义类型)
	mux.HandleFunc("/api/categories", s.handleCategories)
	mux.HandleFunc("/api/categories/", s.handleCategoryItem)

	// AI 大模型智能根因诊断与专有知识库
	mux.HandleFunc("/api/reports/ai-stream/", s.handleAIDiagnosisStream)
	mux.HandleFunc("/api/reports/ai-stream-file", s.handleAISingleFileStream)
	// Phase 3b: 单文件 AI 异步推演任务控制层 (持久化任务 + 单用户去重/幂等 + 单向有界 SSE)
	mux.HandleFunc("/api/reports/ai-single-file/runs", s.handleAISingleFileRuns)
	mux.HandleFunc("/api/reports/ai-single-file/runs/", s.handleAISingleFileRuns)
	mux.HandleFunc("/api/ai/config", s.handleAIConfig)
	mux.HandleFunc("/api/ai/config/switch", s.handleAIConfigSwitch)
	mux.HandleFunc("/api/ai/config/test", s.handleAIConfigTest)
	mux.HandleFunc("/api/ai/execution-runtimes", s.handleAIExecutionRuntimes)
	mux.HandleFunc("/api/ai/knowledge", s.handleAIKnowledge)
	mux.HandleFunc("/api/ai/glossary/export", s.handleAIGlossaryExport)
	mux.HandleFunc("/api/ai/glossary/template", s.handleAIGlossaryExport)
	mux.HandleFunc("/api/ai/glossary/import", s.handleAIGlossaryImport)
	mux.HandleFunc("/api/ai/noise", s.handleAINoise)
	mux.HandleFunc("/api/ai/noise/toggle-all", s.handleAINoiseToggleAll)
	mux.HandleFunc("/api/ai/noise/proposals", s.handleAINoiseProposals)
	mux.HandleFunc("/api/ai/noise/proposals/review", s.handleAINoiseProposalReview)
	mux.HandleFunc("/api/ai/noise/template", s.handleAINoiseTemplate)
	mux.HandleFunc("/api/ai/noise/export", s.handleAINoiseTemplate)
	mux.HandleFunc("/api/ai/noise/import", s.handleAINoiseImport)

	// 通用分布式日志分析增强：基准差分对比与模板聚类
	mux.HandleFunc("/api/analysis/diff", s.handleAnalysisDiff)
	mux.HandleFunc("/api/analysis/templates", s.handleAnalysisTemplates)
	mux.HandleFunc("/api/diff/config-profiles", s.handleConfigDiffProfiles)
	mux.HandleFunc("/api/diff/config-profiles/", s.handleConfigDiffProfileItem)
	mux.HandleFunc("/api/diff/config-profiles/test", s.handleConfigDiffProfileTest)

	// Embedding 模型管理与 HuggingFace TEI CPU 分布式部署
	s.registerEmbeddingTEIRoutes(mux)
	s.registerLogKBRoutes(mux)

	// 管理员文本预处理与变量掩码定制扩展
	mux.HandleFunc("/api/preprocess/rules", s.handlePreprocessRules)
	mux.HandleFunc("/api/preprocess/rules/", s.handlePreprocessRuleItem)
	mux.HandleFunc("/api/preprocess/test", s.handlePreprocessTest)

	// 自定义时序图表解析脚本管理与执行
	mux.HandleFunc("/api/chart-scripts", s.handleChartScripts)
	mux.HandleFunc("/api/chart-scripts/", s.handleChartScriptItem)

	// 定制解压脚本规则管理 (仅管理员可配置)
	mux.HandleFunc("/api/extract-scripts", s.handleExtractScripts)
	mux.HandleFunc("/api/extract-scripts/", s.handleExtractScriptItem)
	mux.HandleFunc("/api/extract-scripts/test", s.handleExtractScriptTest)

	// 软件版本识别规则管理与在线测试
	mux.HandleFunc("/api/version-rules", s.handleVersionRules)
	mux.HandleFunc("/api/version-rules/", s.handleVersionRuleItem)
	mux.HandleFunc("/api/version-rules/test", s.handleVersionRuleTest)

	// 集群工具程序管理与多节点分发 (仅管理员可配置)
	mux.HandleFunc("/api/tools", s.handleTools)
	mux.HandleFunc("/api/tools/", s.handleToolItem)
	mux.HandleFunc("/api/tools/sync-all", s.handleToolsSyncAll)

	// 兼容处理单机一体化模式或发往管理节点本地的 Worker 工具接口 (杜绝 404)
	mux.HandleFunc("/api/worker/tools/sync", s.handleWorkerToolSyncProxy)
	mux.HandleFunc("/api/worker/tools/", s.handleWorkerToolItemProxy)
	mux.HandleFunc("/api/worker/tools", s.handleWorkerToolsProxy)

	// 独立离线沙箱镜像管理与节点分发 (仅管理员可操作)
	mux.HandleFunc("/api/sandbox/images", s.handleSandboxImages)
	mux.HandleFunc("/api/sandbox/images/", s.handleSandboxImageItem)

	// 运维监控度量与微服务标准探针
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/readyz", s.handleReadyz)
	mux.HandleFunc("/metrics", s.handleMetrics)

	return mux
}

// VerifyClusterToken 常数时间比对集群凭证，防时序侧信道攻击
func (s *Server) VerifyClusterToken(token string) bool {
	if s.cfg == nil || s.cfg.ClusterToken == "" || token == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.cfg.ClusterToken)) == 1
}

// ================= 中间件与认证辅助 =================

func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
		} else {
			w.Header().Set("Access-Control-Allow-Origin", "*")
		}
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, DELETE, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Cluster-Token, X-Share-Token, Mcp-Session-Id, Idempotency-Key, X-Chat-Gateway-Secret, X-Chat-Sender-ID, Last-Event-ID")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusOK)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// haStateGuardMiddleware 高可用状态守卫中间件：当本节点为 Standby 备机时，严禁就地写入任何业务数据，防止下次同步被主节点快照冲刷覆盖
func (s *Server) haStateGuardMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// 放行只读方法 (GET, HEAD, OPTIONS)
		if r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}

		// 放行内部集群通信、探针、HA 同步控制接口与用户认证接口 (登录/退出)
		path := r.URL.Path
		if strings.HasPrefix(path, "/api/ha/") ||
			strings.HasPrefix(path, "/api/cluster/") ||
			strings.HasPrefix(path, "/api/alarms/report") ||
			path == "/api/auth/login" ||
			path == "/api/auth/logout" ||
			path == "/healthz" || path == "/readyz" {
			next.ServeHTTP(w, r)
			return
		}

		// 检查当前节点是否为 Active 活跃主节点
		if s.ha != nil && !s.ha.IsActive() {
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("X-HA-Role", "standby")
			w.WriteHeader(http.StatusMisdirectedRequest)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"error":   "当前节点为高可用备用节点 (Standby)，处于只读锁定保护状态，严禁写入数据。请连接活跃管理节点执行操作。",
				"ha_role": "standby",
			})
			return
		}

		next.ServeHTTP(w, r)
	})
}
