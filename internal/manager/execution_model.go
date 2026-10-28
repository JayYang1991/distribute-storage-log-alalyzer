package manager

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

type modelProxyResponse struct {
	Text  string        `json:"text"`
	Error string        `json:"error"`
	Usage ai.TokenUsage `json:"usage"`
}

type modelProxyRequest struct {
	runtimeID          string
	task               diagnosis.Task
	ctx                context.Context
	claimed, completed bool
	response           chan modelProxyResponse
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
		for _, cap := range rt.Agents {
			if cap.ID == cfg.ExecutorID && cfg.APIProxy {
				if cap.Kind == "api" && cap.APIForward {
					return nil
				}
				return errors.New("所选执行器不支持 API 转发，请选择升级客户端的 API 执行器")
			}
			if cap.ID == cfg.ExecutorID && cap.Available {
				return nil
			}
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
			candidate := model.AIConfig{APIProxy: true, Provider: p.Provider, BaseURL: p.BaseURL, APIKey: p.APIKey, Model: p.Model, RuntimeID: p.RuntimeID, ExecutorID: p.ExecutorID}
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
		if err := s.executionRuntime(model.AIConfig{Provider: p.Provider, RuntimeID: p.RuntimeID, ExecutorID: p.ExecutorID}, false); err != nil {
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
	deadline, ok := ctx.Deadline()
	if !ok {
		deadline = time.Now().Add(2 * time.Hour)
	}
	ctx, cancel := context.WithDeadline(ctx, deadline)
	defer cancel()
	id := diagnosis.ID("model-")
	pending := &modelProxyRequest{runtimeID: cfg.RuntimeID, ctx: ctx, response: make(chan modelProxyResponse, 1), task: diagnosis.Task{Kind: "model_proxy", JobID: id, ModelRequest: &request, Run: model.DiagnosisRun{ID: id, StartedAt: time.Now().UTC(), Deadline: deadline}, Agent: model.DiagnosisAgent{ExecutorID: cfg.ExecutorID}}}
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
	defer func() { s.modelProxyMu.Lock(); delete(s.modelProxyRequests, id); s.modelProxyMu.Unlock() }()
	select {
	case <-ctx.Done():
		return "", ai.TokenUsage{}, ctx.Err()
	case <-s.ServerContext().Done():
		return "", ai.TokenUsage{}, errors.New("Manager 已停止")
	case response := <-pending.response:
		if response.Error != "" {
			return "", response.Usage, fmt.Errorf("客户端执行失败：%s", response.Error)
		}
		return response.Text, response.Usage, nil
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
	for _, request := range s.modelProxyRequests {
		if request.runtimeID != rt.ID || request.completed || request.ctx.Err() != nil {
			continue
		}
		if request.claimed {
			active++
			continue
		}
		if next == nil || request.task.Run.StartedAt.Before(next.task.Run.StartedAt) || (request.task.Run.StartedAt.Equal(next.task.Run.StartedAt) && request.task.JobID < next.task.JobID) {
			next = request
		}
	}
	if active >= capacity || next == nil {
		return nil, nil
	}
	next.claimed = true
	task := next.task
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
	if err := diagnosisDecode(w, r, &body); err != nil {
		diagnosisError(w, err)
		return
	}
	if len(body.Text) > 512<<10 || len(body.Error) > 2000 || body.Usage.PromptTokens < 0 || body.Usage.CompletionTokens < 0 || body.Usage.TotalTokens < 0 || (strings.TrimSpace(body.Text) == "" && body.Error == "") {
		http.Error(w, "无效的模型代理响应", 400)
		return
	}
	s.modelProxyMu.Lock()
	defer s.modelProxyMu.Unlock()
	request := s.modelProxyRequests[body.RequestID]
	if request == nil || request.runtimeID != rt.ID || !request.claimed || request.completed || request.ctx.Err() != nil {
		http.Error(w, "请求不存在、已结束或不属于此客户端", 409)
		return
	}
	request.completed = true
	request.response <- body.modelProxyResponse
	diagnosisJSON(w, 200, map[string]bool{"ok": true})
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
