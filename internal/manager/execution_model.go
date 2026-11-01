package manager

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

type modelProxyResponse struct {
	Delta         string        `json:"-"`
	FinalSequence int           `json:"final_sequence,omitempty"`
	Text          string        `json:"text"`
	Error         string        `json:"error"`
	Usage         ai.TokenUsage `json:"usage"`
}

const modelProxyLeaseDuration = 30 * time.Second

type modelProxyRequest struct {
	streamMu           sync.Mutex
	streamText         strings.Builder
	lastSequence       int
	lastChunkHash      [32]byte
	completionHash     [32]byte
	runtimeID          string
	runtimeGroup       string
	cfg                model.AIConfig
	wantStream         bool
	task               diagnosis.Task
	ctx                context.Context
	claimed, completed bool
	claimedAt          time.Time
	leaseUntil         time.Time
	reclaimCount       int
	response           chan modelProxyResponse
}

func runtimeSupportsModelConfig(rt model.DiagnosisRuntime, cfg model.AIConfig, requireOnline bool) (supported bool, canStream bool) {
	if !rt.Approved || !rt.ModelProxy {
		return false, false
	}
	if requireOnline && (rt.LastSeen.IsZero() || time.Since(rt.LastSeen) > 90*time.Second) {
		return false, false
	}
	if cfg.ExecutorID == "" {
		for _, cap := range rt.Agents {
			if cap.Kind == "api" && cap.APIStream {
				return true, true
			}
		}
		return true, false
	}
	for _, cap := range rt.Agents {
		if cap.ID != cfg.ExecutorID {
			continue
		}
		if cfg.APIProxy {
			if cap.Kind == "api" && cap.APIForward {
				return true, cap.APIStream
			}
			return false, false
		}
		if cap.Available {
			return true, cap.Kind == "api" && cap.APIStream
		}
	}
	return false, false
}

func (s *Server) executionRuntime(cfg model.AIConfig, online bool) error {
	if !cfg.UsesExecutionProxy() {
		return nil
	}
	if !cfg.IsConfigured() {
		return errors.New("请选择执行环境和执行器")
	}
	runtimes, err := s.store.ListDiagnosisRuntimes()
	if err != nil {
		return err
	}

	// 如果配置了 RuntimeGroup，检查组内是否有可用的执行客户端
	if cfg.RuntimeGroup != "" {
		hasGroup := false
		for _, rt := range runtimes {
			if rt.Group != cfg.RuntimeGroup {
				continue
			}
			hasGroup = true
			if ok, _ := runtimeSupportsModelConfig(rt, cfg, online); ok {
				return nil
			}
		}
		if !hasGroup {
			return fmt.Errorf("执行环境分组 %q 不存在", cfg.RuntimeGroup)
		}
		return fmt.Errorf("执行环境分组 %q 中当前没有就绪且支持模型代理的在线客户端", cfg.RuntimeGroup)
	}

	for _, rt := range runtimes {
		if rt.ID != cfg.RuntimeID {
			continue
		}
		if !rt.Approved {
			return errors.New("执行环境尚未批准或已停用")
		}
		if !rt.ModelProxy {
			return errors.New("执行环境不支持模型代理，请升级并重新注册客户端")
		}
		if online && (rt.LastSeen.IsZero() || time.Since(rt.LastSeen) > 90*time.Second) {
			return errors.New("执行环境当前离线")
		}
		if ok, _ := runtimeSupportsModelConfig(rt, cfg, false); ok {
			return nil
		}
		if cfg.APIProxy {
			return errors.New("所选执行器不支持 API 转发，请选择升级客户端的 API 执行器")
		}
		return errors.New("所选执行器不存在或当前不可用")
	}
	return errors.New("所选执行环境不存在")
}

func (s *Server) validateExecutionProfiles(cfg *model.AIConfig) error {
	// Native-model proxy profiles clear API credentials; API-forward profiles retain their target.
	for i := range cfg.Models {
		p := &cfg.Models[i]
		if p.APIProxy {
			candidate := model.AIConfig{APIProxy: true, Provider: p.Provider, BaseURL: p.BaseURL, APIKey: p.APIKey, Model: p.Model, RuntimeID: p.RuntimeID, RuntimeGroup: p.RuntimeGroup, ExecutorID: p.ExecutorID}
			if err := candidate.APITarget().Validate(); err != nil {
				return err
			}
			if err := s.executionRuntime(candidate, false); err != nil {
				return err
			}
			continue
		}
		if p.Provider != model.AIProviderExecutionClient {
			continue
		}
		p.BaseURL, p.APIKey, p.Model = "", "", p.ExecutorID
		if err := s.executionRuntime(model.AIConfig{Provider: p.Provider, RuntimeID: p.RuntimeID, RuntimeGroup: p.RuntimeGroup, ExecutorID: p.ExecutorID}, false); err != nil {
			return err
		}
	}
	if cfg.APIProxy {
		if err := cfg.APITarget().Validate(); err != nil {
			return err
		}
		return s.executionRuntime(*cfg, false)
	}
	if cfg.Provider == model.AIProviderExecutionClient {
		cfg.BaseURL, cfg.APIKey, cfg.Model = "", "", cfg.ExecutorID
		return s.executionRuntime(*cfg, false)
	}
	return nil
}

func (s *Server) completeExecutionModel(ctx context.Context, cfg model.AIConfig, request model.ExecutionModelRequest) (string, ai.TokenUsage, error) {
	return s.streamExecutionModel(ctx, cfg, request, nil)
}

func (s *Server) streamExecutionModel(ctx context.Context, cfg model.AIConfig, request model.ExecutionModelRequest, onChunk ai.StreamCallback) (string, ai.TokenUsage, error) {
	if s.cfg != nil && s.cfg.HAMode != "" && s.cfg.HAMode != "standalone" {
		return "", ai.TokenUsage{}, errors.New("执行客户端代理当前仅支持 standalone Manager")
	}
	if err := s.executionRuntime(cfg, true); err != nil {
		return "", ai.TokenUsage{}, err
	}
	if cfg.APIProxy {
		target := cfg.APITarget()
		if err := target.Validate(); err != nil {
			return "", ai.TokenUsage{}, err
		}
		request.Target = &target
	} else if request.Target != nil {
		return "", ai.TokenUsage{}, errors.New("unexpected API forwarding target")
	}
	if len(request.System)+len(request.Prompt) > 2<<20 {
		return "", ai.TokenUsage{}, errors.New("模型代理请求超过 2 MiB 限制")
	}
	wantStream := onChunk != nil
	request.Stream = false
	if wantStream && cfg.RuntimeID != "" {
		runtimes, err := s.store.ListDiagnosisRuntimes()
		if err == nil {
			for _, runtime := range runtimes {
				if runtime.ID == cfg.RuntimeID {
					if _, canStream := runtimeSupportsModelConfig(runtime, cfg, false); canStream {
						request.Stream = true
					}
				}
			}
		}
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(2 * time.Hour)
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	id := diagnosis.ID("model-")
	pending := &modelProxyRequest{
		runtimeID:    cfg.RuntimeID,
		runtimeGroup: cfg.RuntimeGroup,
		cfg:          cfg,
		wantStream:   wantStream,
		ctx:          ctx,
		response:     make(chan modelProxyResponse, 16),
		task: diagnosis.Task{
			Kind:         "model_proxy",
			JobID:        id,
			ModelRequest: &request,
			Run: model.DiagnosisRun{
				ID:        id,
				StartedAt: time.Now().UTC(),
				Deadline:  deadline,
			},
			Agent: model.DiagnosisAgent{ExecutorID: cfg.ExecutorID},
		},
	}
	s.modelProxyMu.Lock()
	if s.modelProxyRequests == nil {
		s.modelProxyRequests = make(map[string]*modelProxyRequest)
	}
	if len(s.modelProxyRequests) >= 128 {
		s.modelProxyMu.Unlock()
		return "", ai.TokenUsage{}, errors.New("模型代理请求队列已满")
	}
	s.modelProxyRequests[id] = pending
	s.modelProxyMu.Unlock()
	s.notifyTaskAvailable()

	defer func() { s.modelProxyMu.Lock(); delete(s.modelProxyRequests, id); s.modelProxyMu.Unlock() }()
	var emitted strings.Builder
	leaseTicker := time.NewTicker(2 * time.Second)
	defer leaseTicker.Stop()

	for {
		select {
		case <-ctx.Done():
			return emitted.String(), ai.TokenUsage{}, ctx.Err()
		case <-s.ServerContext().Done():
			return emitted.String(), ai.TokenUsage{}, errors.New("Manager 已停止")
		case <-leaseTicker.C:
			s.modelProxyMu.Lock()
			if pending.claimed && !pending.completed && !pending.leaseUntil.IsZero() && time.Now().After(pending.leaseUntil) {
				if pending.runtimeGroup != "" && pending.reclaimCount < 2 && pending.lastSequence == 0 {
					// 租约超时且尚未输出流式，在 RuntimeGroup 内触发故障漂移
					pending.claimed = false
					pending.runtimeID = ""
					pending.leaseUntil = time.Time{}
					pending.reclaimCount++
					s.modelProxyMu.Unlock()
					s.notifyTaskAvailable()
					continue
				}
				pending.completed = true
				s.modelProxyMu.Unlock()
				return emitted.String(), ai.TokenUsage{}, errors.New("客户端模型代理执行租约超时（节点失联或心跳中断）")
			}
			s.modelProxyMu.Unlock()
		case response := <-pending.response:
			if response.Delta != "" {
				emitted.WriteString(response.Delta)
				if onChunk != nil {
					if err := onChunk(response.Delta); err != nil {
						return emitted.String(), ai.TokenUsage{}, err
					}
				}
				continue
			}
			if response.Error != "" {
				return emitted.String(), response.Usage, fmt.Errorf("客户端执行失败：%s", response.Error)
			}
			if !request.Stream && onChunk != nil {
				if err := onChunk(response.Text); err != nil {
					return response.Text, response.Usage, err
				}
			}
			return response.Text, response.Usage, nil
		}
	}

}

// Admission always locks diagnosisMu before modelProxyMu so both kinds of
// work consume the same runtime budget atomically.
func (s *Server) activeModelClaims(runtime string) int {
	s.modelProxyMu.Lock()
	defer s.modelProxyMu.Unlock()
	count := 0
	for _, request := range s.modelProxyRequests {
		if request.runtimeID == runtime && request.claimed && !request.completed && request.ctx.Err() == nil {
			count++
		}
	}
	return count
}

func (s *Server) claimExecutionModel(rt model.DiagnosisRuntime) *diagnosis.Task {
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()
	task, _ := s.claimExecutionModelLocked(rt)
	return task
}

func (s *Server) claimExecutionModelLocked(rt model.DiagnosisRuntime) (*diagnosis.Task, error) {
	if !rt.ModelProxy || !rt.Approved {
		return nil, nil
	}
	jobs, err := s.store.ListDiagnoses()
	if err != nil {
		return nil, err
	}
	capacity := 1
	if rt.HostCapability != nil && rt.HostCapability.MaxConcurrency > 0 {
		capacity = rt.HostCapability.MaxConcurrency
	}
	active := 0
	now := time.Now()
	for _, job := range jobs {
		if len(job.Issues) == 0 || job.Issues[0].Status != "in_progress" {
			continue
		}
		for _, run := range job.Runs {
			if run.RuntimeID == rt.ID && run.Status == "running" && now.Before(run.LeaseUntil) && now.Before(run.Deadline) {
				active++
			}
		}
	}
	s.modelProxyMu.Lock()
	defer s.modelProxyMu.Unlock()
	var next *modelProxyRequest
	var nextCanStream bool
	for _, request := range s.modelProxyRequests {
		matchRuntime := false
		var canStream bool
		if request.runtimeID != "" && request.runtimeID == rt.ID {
			ok, cs := runtimeSupportsModelConfig(rt, request.cfg, true)
			if ok {
				matchRuntime = true
				canStream = cs
			}
		} else if request.runtimeID == "" && request.runtimeGroup != "" && rt.Group != "" && request.runtimeGroup == rt.Group {
			ok, cs := runtimeSupportsModelConfig(rt, request.cfg, true)
			if ok {
				matchRuntime = true
				canStream = cs
			}
		}
		if !matchRuntime || request.completed || request.ctx.Err() != nil {
			continue
		}
		if request.claimed {
			active++
			continue
		}
		if next == nil || request.task.Run.StartedAt.Before(next.task.Run.StartedAt) || (request.task.Run.StartedAt.Equal(next.task.Run.StartedAt) && request.task.JobID < next.task.JobID) {
			next = request
			nextCanStream = canStream
		}
	}
	if active >= capacity || next == nil {
		return nil, nil
	}
	now = time.Now()
	next.claimed = true
	next.runtimeID = rt.ID
	next.claimedAt = now
	next.leaseUntil = now.Add(modelProxyLeaseDuration)
	if next.task.ModelRequest != nil {
		next.task.ModelRequest.Stream = next.wantStream && nextCanStream
	}
	task := next.task
	task.Run.RuntimeID = rt.ID
	return &task, nil
}

// Alternate successful claims so a continuous proxy queue cannot starve
// diagnosis jobs (and vice versa). Empty queues never reserve capacity.
func (s *Server) claimRuntimeTask(rt model.DiagnosisRuntime) (*diagnosis.Task, error) {
	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()
	if s.runtimeDiagnosisNext == nil {
		s.runtimeDiagnosisNext = make(map[string]bool)
	}
	claimModel := func() (*diagnosis.Task, error) { return s.claimExecutionModelLocked(rt) }
	claimDiagnosis := func() (*diagnosis.Task, error) { return s.claimDiagnosisLocked(rt.ID) }
	first, second := claimModel, claimDiagnosis
	diagnosisFirst := s.runtimeDiagnosisNext[rt.ID]
	if diagnosisFirst {
		first, second = claimDiagnosis, claimModel
	}
	task, err := first()
	if err != nil {
		return nil, err
	}
	if task == nil {
		task, err = second()
	}
	if task != nil {
		s.runtimeDiagnosisNext[rt.ID] = task.Kind == "model_proxy"
	}
	return task, err
}

func (s *Server) handleExecutionModelComplete(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	var body struct {
		RequestID string `json:"request_id"`
		modelProxyResponse
	}
	if err := diagnosisDecodeLimit(w, r, &body, model.MaxExecutionModelOutputBytes+64<<10); err != nil {
		diagnosisError(w, err)
		return
	}
	if len(body.Text) > model.MaxExecutionModelOutputBytes || len(body.Error) > 2000 || body.Usage.PromptTokens < 0 || body.Usage.CompletionTokens < 0 || body.Usage.TotalTokens < 0 {
		http.Error(w, "无效的模型代理响应", 400)
		return
	}
	request := s.pendingModelRequest(body.RequestID)
	if request == nil {
		http.Error(w, "模型请求已结束", 409)
		return
	}
	request.streamMu.Lock()
	defer request.streamMu.Unlock()
	encoded, _ := json.Marshal(body.modelProxyResponse)
	hash := sha256.Sum256(encoded)
	s.modelProxyMu.Lock()
	active := s.modelProxyRequests[body.RequestID] == request && request.runtimeID == rt.ID && request.claimed && request.ctx.Err() == nil
	completed := request.completed
	s.modelProxyMu.Unlock()
	if !active {
		http.Error(w, "模型请求不可用", 409)
		return
	}
	if completed {
		if request.completionHash == hash {
			diagnosisJSON(w, 200, map[string]bool{"ok": true})
			return
		}
		http.Error(w, "模型请求已结束或终态冲突", 409)
		return
	}
	if request.task.ModelRequest != nil && request.task.ModelRequest.Stream {
		sequenceMismatch := body.FinalSequence != request.lastSequence
		// A failed sender may not have received the ACK for the last accepted batch.
		if body.Error != "" && body.FinalSequence >= 0 && body.FinalSequence <= request.lastSequence {
			sequenceMismatch = false
		}
		if sequenceMismatch || body.Text != "" && body.Text != request.streamText.String() {
			http.Error(w, "模型流序号或终态文本不一致", 409)
			return
		}
		if strings.TrimSpace(request.streamText.String()) == "" && body.Error == "" {
			http.Error(w, "空模型流", 400)
			return
		}
		body.Text = request.streamText.String()
	} else if strings.TrimSpace(body.Text) == "" && body.Error == "" {
		http.Error(w, "无效的空模型响应", 400)
		return
	} else if body.FinalSequence != 0 {
		http.Error(w, "此请求未协商增量协议", 409)
		return
	}
	request.completionHash = hash
	s.modelProxyMu.Lock()
	request.completed = true
	s.modelProxyMu.Unlock()
	select {
	case request.response <- body.modelProxyResponse:
		diagnosisJSON(w, 200, map[string]bool{"ok": true})
	case <-request.ctx.Done():
		http.Error(w, "模型请求已取消", 409)
	case <-r.Context().Done():
		// Once accepted, completion belongs to the model request, not the HTTP connection.
		select {
		case request.response <- body.modelProxyResponse:
		case <-request.ctx.Done():
		}
	}

}

func (s *Server) pendingModelRequest(id string) *modelProxyRequest {
	s.modelProxyMu.Lock()
	defer s.modelProxyMu.Unlock()
	return s.modelProxyRequests[id]
}

func (s *Server) handleExecutionModelChunk(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	if r.Method != http.MethodPost {
		w.WriteHeader(405)
		return
	}
	var body model.ExecutionModelChunk
	if err := diagnosisDecode(w, r, &body); err != nil {
		diagnosisError(w, err)
		return
	}
	if body.Sequence < 1 || body.Delta == "" || len(body.Delta) > 16<<10 || !utf8.ValidString(body.Delta) {
		http.Error(w, "无效的模型增量", 400)
		return
	}
	request := s.pendingModelRequest(body.RequestID)
	if request == nil {
		http.Error(w, "模型请求已结束", 409)
		return
	}
	request.streamMu.Lock()
	defer request.streamMu.Unlock()
	s.modelProxyMu.Lock()
	active := s.modelProxyRequests[body.RequestID] == request && request.runtimeID == rt.ID && request.claimed && !request.completed && request.ctx.Err() == nil
	if active {
		request.leaseUntil = time.Now().Add(modelProxyLeaseDuration)
	}
	s.modelProxyMu.Unlock()
	if !active || request.task.ModelRequest == nil || !request.task.ModelRequest.Stream {
		http.Error(w, "模型流不可用", 409)
		return
	}
	hash := sha256.Sum256([]byte(body.Delta))
	if body.Sequence == request.lastSequence && hash == request.lastChunkHash {
		diagnosisJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if body.Sequence != request.lastSequence+1 {
		http.Error(w, "模型增量乱序或重试内容冲突", 409)
		return
	}
	if request.streamText.Len()+len(body.Delta) > model.MaxExecutionModelOutputBytes {
		http.Error(w, "模型输出超出预算", 400)
		return
	}
	select {
	case request.response <- modelProxyResponse{Delta: body.Delta}:
		request.streamText.WriteString(body.Delta)
		request.lastSequence = body.Sequence
		request.lastChunkHash = hash
		diagnosisJSON(w, 200, map[string]bool{"ok": true})
	case <-request.ctx.Done():
		http.Error(w, "模型流已取消", 409)
	case <-r.Context().Done():
		http.Error(w, "模型增量提交已取消", 409)
	}
}

func (s *Server) handleAIExecutionRuntimes(w http.ResponseWriter, r *http.Request) {
	u, err := s.authenticate(r)
	if err != nil {
		http.Error(w, "需要有效登录凭据", 401)
		return
	}
	if u.Status != "active" || u.Role == "guest" {
		http.Error(w, "无权访问执行环境", 403)
		return
	}
	if r.Method != http.MethodGet {
		w.WriteHeader(405)
		return
	}
	runtimes, err := s.store.ListDiagnosisRuntimes()
	if err != nil {
		diagnosisError(w, err)
		return
	}
	out := []map[string]interface{}{}
	for _, rt := range runtimes {
		if !rt.Approved {
			continue
		}
		out = append(out, map[string]interface{}{"id": rt.ID, "name": rt.Name, "model_proxy": rt.ModelProxy, "online": !rt.LastSeen.IsZero() && time.Since(rt.LastSeen) <= 90*time.Second, "agents": rt.Agents})
	}
	diagnosisJSON(w, 200, out)
}
