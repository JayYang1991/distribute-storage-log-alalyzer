package manager

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
)

// authenticateStrictHeader 针对单文件后台作业路由的严格鉴权 (严禁在 URL Query 中携带 Token)
func (s *Server) authenticateStrictHeader(r *http.Request) (*model.User, error) {
	if r.URL.Query().Get("token") != "" || r.URL.Query().Get("api_token") != "" {
		return nil, errors.New("禁止在 URL Query 中传递 Token，必须使用 Authorization: Bearer <token> 请求头")
	}
	return s.authenticate(r)
}

// handleAISingleFileRuns 处理 /api/reports/ai-single-file/runs 及其规范子路径
func (s *Server) handleAISingleFileRuns(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticateStrictHeader(r)
	if err != nil {
		if strings.Contains(err.Error(), "禁用") {
			http.Error(w, err.Error(), http.StatusForbidden)
			return
		}
		if strings.Contains(err.Error(), "URL Query") {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Status != "active" {
		http.Error(w, "用户已被禁用", http.StatusForbidden)
		return
	}

	// 精确解析相对子路径
	subPath := strings.TrimPrefix(r.URL.Path, "/api/reports/ai-single-file/runs")
	subPath = strings.Trim(subPath, "/")

	if subPath == "" {
		// 根路径: POST 创建任务, GET 查询列表
		switch r.Method {
		case http.MethodPost:
			if currentUser.Role == "guest" {
				http.Error(w, "访客模式不支持使用 AI 单文件深度推演后台任务", http.StatusForbidden)
				return
			}
			s.handleAISingleFileRunCreate(w, r, currentUser)
		case http.MethodGet:
			s.handleAISingleFileRunList(w, r, currentUser)
		default:
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		}
		return
	}

	parts := strings.Split(subPath, "/")
	if len(parts) == 1 {
		// /api/reports/ai-single-file/runs/{id}
		runID := parts[0]
		if r.Method == http.MethodGet {
			s.handleAISingleFileRunGet(w, r, currentUser, runID)
		} else {
			http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		}
		return
	}

	if len(parts) == 2 {
		runID := parts[0]
		action := parts[1]
		if action == "events" {
			if r.Method == http.MethodGet {
				s.handleAISingleFileRunEventsByID(w, r, currentUser, runID)
			} else {
				http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			}
			return
		}
		if action == "cancel" {
			if r.Method == http.MethodPost {
				s.handleAISingleFileRunCancelByID(w, r, currentUser, runID)
			} else {
				http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
			}
			return
		}
	}

	http.Error(w, "Not Found", http.StatusNotFound)
}

func (s *Server) handleAISingleFileRunCreate(w http.ResponseWriter, r *http.Request, currentUser *model.User) {
	if err := s.ServerContext().Err(); err != nil {
		http.Error(w, "服务器正在关闭中", http.StatusServiceUnavailable)
		return
	}

	// 限制请求体大小上限 (1MB)，防止超大请求消耗内存
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req model.SingleFileAIRunRequest
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		http.Error(w, "请求格式错误或包含未知字段: "+err.Error(), http.StatusBadRequest)
		return
	}
	// 拒绝有多余闭合尾部的畸形 JSON
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		http.Error(w, "请求包含多余的 JSON 内容", http.StatusBadRequest)
		return
	}

	// 严格归档权限检测
	if !s.canUserAccessArchive(currentUser, req.ArchiveID) {
		http.Error(w, "缺少目标归档访问权限或归档不存在", http.StatusForbidden)
		return
	}

	mgr := s.getSingleFileRunManager()
	if mgr == nil {
		http.Error(w, "单文件分析任务管理器未就绪", http.StatusServiceUnavailable)
		return
	}

	// 从 Header 提取 Idempotency-Key
	if headerIdem := strings.TrimSpace(r.Header.Get("Idempotency-Key")); headerIdem != "" {
		req.IdempotencyKey = headerIdem
	}

	run, isExisting, cErr := mgr.CreateOrDedupRun(ai.WithInvestigationActor(s.ServerContext(), currentUser), currentUser.Username, req)
	if cErr != nil {
		if errors.Is(cErr, ErrIdempotencyConflict) {
			http.Error(w, cErr.Error(), http.StatusConflict)
			return
		}
		if errors.Is(cErr, ErrQueueFull) || errors.Is(cErr, ErrQueueTimeout) {
			ctrl := s.getAdmissionController()
			w.Header().Set("Retry-After", strconv.Itoa(ctrl.Limits().QueueWaitTimeoutSec))
			http.Error(w, fmt.Sprintf("单文件推演排队已满或等待超时: %v", cErr), http.StatusTooManyRequests)
			return
		}
		if errors.Is(cErr, ErrInvalidFilePath) {
			http.Error(w, cErr.Error(), http.StatusBadRequest)
			return
		}
		if errors.Is(cErr, ErrInputTooLarge) {
			http.Error(w, cErr.Error(), http.StatusRequestEntityTooLarge)
			return
		}
		if strings.Contains(cErr.Error(), "不能晚于") || strings.Contains(cErr.Error(), "格式非法") || strings.Contains(cErr.Error(), "不支持的日志级别") || strings.Contains(cErr.Error(), "tail_lines") || strings.Contains(cErr.Error(), "max_hops") {
			http.Error(w, cErr.Error(), http.StatusBadRequest)
			return
		}
		http.Error(w, cErr.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	if isExisting {
		if sfm := s.getSingleFileMetrics(); sfm != nil {
			sfm.RecordAPIRequest("create_reused")
		}
		w.Header().Set("X-Run-Reused", "true")
		w.WriteHeader(http.StatusOK)
	} else {
		if sfm := s.getSingleFileMetrics(); sfm != nil {
			sfm.RecordAPIRequest("create_new")
		}
		w.WriteHeader(http.StatusCreated)
	}

	resp := map[string]interface{}{
		"run_id":     run.RunID,
		"archive_id": run.ArchiveID,
		"file_path":  run.FilePath,
		"status":     run.Status,
		"stage":      run.Stage,
		"created_at": run.CreatedAt.Format(time.RFC3339),
		"reused":     isExisting,
	}
	_ = json.NewEncoder(w).Encode(resp)
}

func (s *Server) handleAISingleFileRunList(w http.ResponseWriter, r *http.Request, currentUser *model.User) {
	limitStr := strings.TrimSpace(r.URL.Query().Get("limit"))
	limit := 50
	if limitStr != "" {
		if l, pErr := strconv.Atoi(limitStr); pErr == nil && l > 0 {
			limit = l
		}
	}

	userFilter := currentUser.Username
	if currentUser.Role == "admin" && r.URL.Query().Get("all") == "true" {
		userFilter = ""
	}

	mgr := s.getSingleFileRunManager()
	if mgr == nil {
		http.Error(w, "任务管理器未就绪", http.StatusServiceUnavailable)
		return
	}

	runs, lErr := mgr.ListRuns(userFilter, limit)
	if lErr != nil {
		http.Error(w, "查询任务列表失败: "+lErr.Error(), http.StatusInternalServerError)
		return
	}

	// 严格复核每个任务归属归档的访问权限 (过滤已被撤销权限的归档任务)
	var accessibleRuns []*model.SingleFileAIRun
	for _, runItem := range runs {
		if s.canUserAccessArchive(currentUser, runItem.ArchiveID) {
			accessibleRuns = append(accessibleRuns, runItem)
		}
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(accessibleRuns)
}

func (s *Server) handleAISingleFileRunGet(w http.ResponseWriter, r *http.Request, currentUser *model.User, runID string) {
	mgr := s.getSingleFileRunManager()
	if mgr == nil {
		http.Error(w, "任务管理器未就绪", http.StatusServiceUnavailable)
		return
	}

	run, err := mgr.GetRun(runID)
	if err != nil {
		http.Error(w, "未找到指定的分析任务: "+runID, http.StatusNotFound)
		return
	}

	// 归属权限检查与归档权限再校验
	if currentUser.Role != "admin" && run.Username != currentUser.Username {
		http.Error(w, "无权访问此任务", http.StatusForbidden)
		return
	}
	if !s.canUserAccessArchive(currentUser, run.ArchiveID) {
		http.Error(w, "缺少目标归档访问权限或归档不存在", http.StatusForbidden)
		return
	}

	if sfm := s.getSingleFileMetrics(); sfm != nil {
		sfm.RecordAPIRequest("get")
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(run.Snapshot())
}

func (s *Server) handleAISingleFileRunEventsByID(w http.ResponseWriter, r *http.Request, currentUser *model.User, runID string) {
	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持订阅 AI 事件流", http.StatusForbidden)
		return
	}

	if sfm := s.getSingleFileMetrics(); sfm != nil {
		sfm.RecordAPIRequest("events")
	}

	mgr := s.getSingleFileRunManager()
	if mgr == nil {
		http.Error(w, "任务管理器未就绪", http.StatusServiceUnavailable)
		return
	}

	run, gErr := mgr.GetRun(runID)
	if gErr != nil {
		http.Error(w, "未找到指定的分析任务: "+runID, http.StatusNotFound)
		return
	}

	// 归属权限检查与归档权限校验
	if currentUser.Role != "admin" && run.Username != currentUser.Username {
		http.Error(w, "无权订阅此任务事件", http.StatusForbidden)
		return
	}
	if !s.canUserAccessArchive(currentUser, run.ArchiveID) {
		http.Error(w, "缺少目标归档访问权限或归档不存在", http.StatusForbidden)
		return
	}

	// 解析 Last-Event-ID 游标 (严格仅支持请求头，杜绝 Query 穿透)
	var lastEventID int64
	if lastHeader := strings.TrimSpace(r.Header.Get("Last-Event-ID")); lastHeader != "" {
		lastEventID, _ = strconv.ParseInt(lastHeader, 10, 64)
	}

	activeRun := mgr.GetActiveRun(runID)
	if activeRun == nil {
		streamer, err := newSSEStreamer(w)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		stopHeartbeat := streamer.StartHeartbeat(r.Context(), 15*time.Second)
		defer stopHeartbeat()

		// 任务已不在活跃内存中 (已完成或已持久化)
		// 下发终态 snapshot 事件并正常关闭流
		snap := run.Snapshot()
		_ = streamer.WriteEventWithID(snap.CurrentEventID, "snapshot", map[string]interface{}{
			"snapshot": snap,
			"terminal": true,
		})
		_ = streamer.WriteEventWithID(snap.CurrentEventID, "done", map[string]interface{}{
			"status": string(snap.Status),
			"result": snap.Result,
			"error":  snap.Error,
		})
		return
	}

	ch, replays, needReset, snapshot, unsubscribe, subErr := activeRun.Subscribe(lastEventID)
	if subErr != nil {
		if errors.Is(subErr, ErrTooManySubscribers) {
			http.Error(w, "任务订阅通道数已达上限", http.StatusTooManyRequests)
			return
		}
		http.Error(w, subErr.Error(), http.StatusInternalServerError)
		return
	}
	defer unsubscribe()

	streamer, err := newSSEStreamer(w)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	stopHeartbeat := streamer.StartHeartbeat(r.Context(), 15*time.Second)
	defer stopHeartbeat()

	// 1. 若客户端游标落后于滑动窗口，显式下发 reset 事件与完整快照
	if needReset {
		if err := streamer.WriteEventWithID(snapshot.CurrentEventID, "reset", map[string]interface{}{
			"snapshot": snapshot,
			"message":  "游标已落后于保留事件窗口，已重置为最新状态快照",
		}); err != nil {
			return
		}
	} else if lastEventID <= 0 {
		// 初始订阅连接，先同步当前快照
		if err := streamer.WriteEventWithID(snapshot.CurrentEventID, "snapshot", map[string]interface{}{
			"snapshot": snapshot,
		}); err != nil {
			return
		}
	}

	// 2. 回放增量事件
	for _, ev := range replays {
		if err := streamer.WriteEventWithID(ev.ID, ev.Event, ev.Data); err != nil {
			return
		}
	}

	// 若在订阅瞬间任务已终态结束且无 live 通道，确保稳定下发终态 snapshot 与 done
	if ch == nil {
		if snapshot.Status.IsTerminal() {
			_ = streamer.WriteEventWithID(snapshot.CurrentEventID, "done", map[string]interface{}{
				"status": string(snapshot.Status),
				"result": snapshot.Result,
				"error":  snapshot.Error,
			})
		}
		return
	}

	// 3. 实时消费新到达事件
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				// 通道关闭 (正常结束或因慢订阅者丢弃)
				return
			}
			// 敏感操作前定期复核归档访问权限
			if !s.canUserAccessArchive(currentUser, run.ArchiveID) {
				_ = streamer.WriteNamedEvent("error", map[string]interface{}{
					"error": "归档访问权限已被撤销",
				})
				return
			}
			if err := streamer.WriteEventWithID(ev.ID, ev.Event, ev.Data); err != nil {
				return
			}
			if ev.Event == "done" {
				return
			}
		}
	}
}

func (s *Server) handleAISingleFileRunCancelByID(w http.ResponseWriter, r *http.Request, currentUser *model.User, runID string) {
	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持取消 AI 推演任务", http.StatusForbidden)
		return
	}

	mgr := s.getSingleFileRunManager()
	if mgr == nil {
		http.Error(w, "任务管理器未就绪", http.StatusServiceUnavailable)
		return
	}

	run, gErr := mgr.GetRun(runID)
	if gErr != nil {
		http.Error(w, "未找到指定的分析任务: "+runID, http.StatusNotFound)
		return
	}

	// 权限检查
	if currentUser.Role != "admin" && run.Username != currentUser.Username {
		http.Error(w, "无权取消他人任务", http.StatusForbidden)
		return
	}
	if !s.canUserAccessArchive(currentUser, run.ArchiveID) {
		http.Error(w, "缺少目标归档访问权限或归档不存在", http.StatusForbidden)
		return
	}

	canceledRun, cErr := mgr.CancelRun(runID, currentUser.Username, currentUser.Role == "admin")
	if cErr != nil {
		http.Error(w, "取消任务失败: "+cErr.Error(), http.StatusInternalServerError)
		return
	}

	if sfm := s.getSingleFileMetrics(); sfm != nil {
		sfm.RecordAPIRequest("cancel")
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"run_id":     canceledRun.RunID,
		"status":     canceledRun.Status,
		"stage":      canceledRun.Stage,
		"message":    "任务已成功取消",
		"updated_at": canceledRun.UpdatedAt.Format(time.RFC3339),
	})
}
