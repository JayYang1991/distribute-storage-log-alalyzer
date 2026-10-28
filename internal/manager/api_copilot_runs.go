package manager

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
)

// handleCopilotRuns 处理任务创建与查询 POST /api/copilot/runs
func (s *Server) handleCopilotRuns(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Status != "active" {
		http.Error(w, "用户已被禁用", http.StatusForbidden)
		return
	}

	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持使用 AI Copilot 交互助手", http.StatusForbidden)
		return
	}

	switch r.Method {
	case http.MethodPost:
		var req model.CopilotRunRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}

		// 1. 严格归档访问鉴权
		if !s.canUserAccessArchive(currentUser, req.ArchiveID) {
			http.Error(w, "缺少目标归档访问权限或归档不存在", http.StatusForbidden)
			return
		}

		orchestrator := s.aiSvc.GetOrchestrator()
		if orchestrator == nil {
			http.Error(w, "Copilot 编排服务未就绪", http.StatusServiceUnavailable)
			return
		}

		idempotencyKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))

		// 2. 使用服务生命周期上下文派生后台任务，避免 HTTP 201 写回后连接结束中断任务
		run, isExisting, err := orchestrator.CreateAndStartRunWithOptions(ai.WithInvestigationActor(s.ServerContext(), currentUser), currentUser.Username, req, idempotencyKey)
		if err != nil {
			if errors.Is(err, ai.ErrIdempotencyConflict) {
				http.Error(w, err.Error(), http.StatusConflict)
				return
			}
			if errors.Is(err, ai.ErrSessionBusy) {
				http.Error(w, err.Error(), http.StatusTooManyRequests)
				return
			}
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		snap := run.Snapshot()
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		if isExisting {
			w.WriteHeader(http.StatusOK)
		} else {
			w.WriteHeader(http.StatusCreated)
		}
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"run_id":     snap.RunID,
			"session_id": snap.SessionID,
			"status":     snap.Status,
			"created_at": snap.CreatedAt.Format(time.RFC3339),
			"reused":     isExisting,
		})

	case http.MethodGet:
		runID := strings.TrimSpace(r.URL.Query().Get("run_id"))
		if runID == "" {
			http.Error(w, "缺少 run_id 参数", http.StatusBadRequest)
			return
		}

		orchestrator := s.aiSvc.GetOrchestrator()
		if orchestrator == nil {
			http.Error(w, "Copilot 编排服务未就绪", http.StatusServiceUnavailable)
			return
		}

		run := orchestrator.GetRun(runID)
		if run == nil {
			http.Error(w, "任务不存在: "+runID, http.StatusNotFound)
			return
		}

		snap := run.Snapshot()

		// 归属权限检查 (非管理员禁止越权查看他人任务)
		if currentUser.Role != "admin" && snap.Username != currentUser.Username {
			http.Error(w, "无权访问此任务", http.StatusForbidden)
			return
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		resp := map[string]interface{}{
			"run_id":     snap.RunID,
			"session_id": snap.SessionID,
			"archive_id": snap.ArchiveID,
			"status":     snap.Status,
			"created_at": snap.CreatedAt.Format(time.RFC3339),
		}
		if !snap.CompletedAt.IsZero() {
			resp["completed_at"] = snap.CompletedAt.Format(time.RFC3339)
		}
		_ = json.NewEncoder(w).Encode(resp)

	default:
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
	}
}

// handleCopilotRunEvents 订阅指定任务的单向 SSE 事件流 GET /api/copilot/runs/events?run_id=xxx
func (s *Server) handleCopilotRunEvents(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Status != "active" {
		http.Error(w, "用户已被禁用", http.StatusForbidden)
		return
	}

	if currentUser.Role == "guest" {
		http.Error(w, "访客模式不支持使用 AI Copilot 交互助手", http.StatusForbidden)
		return
	}

	runID := strings.TrimSpace(r.URL.Query().Get("run_id"))
	if runID == "" {
		// 兼顾路径模式 /api/copilot/runs/{run_id}/events
		parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
		if len(parts) >= 4 && parts[1] == "copilot" && parts[2] == "runs" {
			runID = parts[3]
		}
	}

	if runID == "" {
		http.Error(w, "缺少 run_id 参数", http.StatusBadRequest)
		return
	}

	orchestrator := s.aiSvc.GetOrchestrator()
	if orchestrator == nil {
		http.Error(w, "Copilot 编排服务未就绪", http.StatusServiceUnavailable)
		return
	}

	run := orchestrator.GetRun(runID)
	if run == nil {
		http.Error(w, "未找到指定的 Copilot 任务: "+runID, http.StatusNotFound)
		return
	}

	// 归属权限检查 (非管理员禁止越权订阅他人任务)
	if currentUser.Role != "admin" && run.Username != currentUser.Username {
		http.Error(w, "无权订阅此任务事件", http.StatusForbidden)
		return
	}

	streamer, err := newSSEStreamer(w)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	stopHeartbeat := streamer.StartHeartbeat(r.Context(), 15*time.Second)
	defer stopHeartbeat()

	// 订阅事件流并获取历史事件 (实现断线重连或晚订阅时的历史回放)
	ch, history, unsubscribe := run.Subscribe()
	defer unsubscribe()

	// 1. 回放已有历史事件
	for _, ev := range history {
		if err := streamer.WriteNamedEvent(ev.Event, ev.Data); err != nil {
			return
		}
	}

	// 如果历史事件中已有完成或失败，则直接结束流
	for _, ev := range history {
		if ev.Event == "run.completed" || ev.Event == "run.failed" {
			return
		}
	}

	// 2. 实时消费新到达事件
	for {
		select {
		case <-r.Context().Done():
			return
		case ev, ok := <-ch:
			if !ok {
				return
			}
			if err := streamer.WriteNamedEvent(ev.Event, ev.Data); err != nil {
				return
			}
			if ev.Event == "run.completed" || ev.Event == "run.failed" {
				return
			}
		}
	}
}

// handleCopilotRunCancel 取消正在执行的排障任务 POST /api/copilot/runs/cancel
func (s *Server) handleCopilotRunCancel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Status != "active" {
		http.Error(w, "用户已被禁用", http.StatusForbidden)
		return
	}

	runID := strings.TrimSpace(r.URL.Query().Get("run_id"))
	if runID == "" {
		var body struct {
			RunID string `json:"run_id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err == nil {
			runID = strings.TrimSpace(body.RunID)
		}
	}

	if runID == "" {
		http.Error(w, "缺少 run_id 参数", http.StatusBadRequest)
		return
	}

	orchestrator := s.aiSvc.GetOrchestrator()
	if orchestrator == nil {
		http.Error(w, "Copilot 编排服务未就绪", http.StatusServiceUnavailable)
		return
	}

	run := orchestrator.GetRun(runID)
	if run == nil {
		http.Error(w, "任务不存在: "+runID, http.StatusNotFound)
		return
	}

	// 归属权限检查 (非管理员禁止越权取消他人任务)
	if currentUser.Role != "admin" && run.Username != currentUser.Username {
		http.Error(w, "无权取消此任务", http.StatusForbidden)
		return
	}

	success := orchestrator.CancelRun(runID)
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"success": success,
		"run_id":  runID,
		"message": "已成功发送取消信号",
	})
}

// handleCopilotSessionContext 更新客户端非权威会话驻留状态 POST /api/copilot/sessions/context
func (s *Server) handleCopilotSessionContext(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method Not Allowed", http.StatusMethodNotAllowed)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if currentUser.Status != "active" {
		http.Error(w, "用户已被禁用", http.StatusForbidden)
		return
	}

	var payload struct {
		SessionID string                     `json:"session_id"`
		Context   model.CopilotClientContext `json:"context"`
	}
	if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
		http.Error(w, "参数解析错误: "+err.Error(), http.StatusBadRequest)
		return
	}

	if payload.SessionID == "" {
		http.Error(w, "缺少 session_id", http.StatusBadRequest)
		return
	}

	// 会话归属防越权：如果 sessionID 包含明确用户前缀，校验是否匹配
	if strings.HasPrefix(payload.SessionID, "sess_") && currentUser.Role != "admin" {
		expectedPrefix := "sess_" + currentUser.Username + "_"
		if !strings.HasPrefix(payload.SessionID, expectedPrefix) {
			http.Error(w, "无权更新此会话上下文", http.StatusForbidden)
			return
		}
	}

	orchestrator := s.aiSvc.GetOrchestrator()
	if orchestrator != nil {
		orchestrator.UpdateSessionContextForUser(currentUser.Username, payload.SessionID, payload.Context)
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"success":    true,
		"session_id": payload.SessionID,
	})
}
