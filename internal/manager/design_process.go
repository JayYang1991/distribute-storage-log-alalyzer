package manager

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

// This trace contains the actual configuration-assistant calls, never runtime
// credentials or provider connection settings. It is scoped to one HTTP request.
type designProcessStep struct {
	ID            int       `json:"id"`
	Round         int       `json:"round"`
	AssistantID   string    `json:"assistant_id"`
	AssistantName string    `json:"assistant_name"`
	Model         string    `json:"model,omitempty"`
	Status        string    `json:"status"`
	StartedAt     time.Time `json:"started_at"`
	DurationMS    int64     `json:"duration_ms"`
	SystemPrompt  string    `json:"system_prompt"`
	UserPrompt    string    `json:"user_prompt"`
	Response      string    `json:"response"`
	Error         string    `json:"error,omitempty"`
}

type designProcessProgress struct {
	StepID        int    `json:"step_id"`
	Round         int    `json:"round"`
	AssistantID   string `json:"assistant_id"`
	AssistantName string `json:"assistant_name"`
	Chars         int    `json:"chars"`
	ElapsedMS     int64  `json:"elapsed_ms"`
	Tail          string `json:"tail,omitempty"`
}

type designProcess struct {
	writer http.ResponseWriter
	stream bool
	steps  []designProcessStep
}

func newDesignProcess(w http.ResponseWriter, r *http.Request) *designProcess {
	p := &designProcess{writer: w, stream: r.URL.Query().Get("stream") == "1"}
	if p.stream {
		w.Header().Set("Content-Type", "application/x-ndjson; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Accel-Buffering", "no")
	}
	return p
}

func (p *designProcess) emit(kind string, value interface{}) {
	if !p.stream {
		return
	}
	_ = json.NewEncoder(p.writer).Encode(map[string]interface{}{"type": kind, "data": value})
	if f, ok := p.writer.(http.Flusher); ok {
		f.Flush()
	}
}

func (p *designProcess) emitProgress(stepID, round int, assistant model.DiagnosisAgent, chars int, elapsedMS int64, tail string) {
	if !p.stream {
		return
	}
	p.emit("progress", designProcessProgress{
		StepID:        stepID,
		Round:         round,
		AssistantID:   assistant.ID,
		AssistantName: assistant.Name,
		Chars:         chars,
		ElapsedMS:     elapsedMS,
		Tail:          tail,
	})
}

func (p *designProcess) resolveStepMeta(ctx context.Context, assistants []model.DiagnosisAgent, index int) (int, model.DiagnosisAgent) {
	round := index/len(assistants) + 1
	assistant := assistants[index%len(assistants)]
	if meta, ok := diagnosis.DesignStepMetaFromContext(ctx); ok && meta.AssistantID != "" {
		if meta.Round > 0 {
			round = meta.Round
		}
		assistant = model.DiagnosisAgent{ID: meta.AssistantID, Name: meta.AssistantName}
		if meta.IsRepair {
			assistant.Name += "（格式自愈）"
		}
	}
	return round, assistant
}

func (p *designProcess) completion(assistants []model.DiagnosisAgent, complete diagnosis.AgentDesignCompletion) diagnosis.AgentDesignCompletion {
	return p.streamCompletionWithModel(assistants, func(ctx context.Context, system, prompt string, _ func(string) error) (string, string, error) {
		raw, err := complete(ctx, system, prompt)
		return raw, "", err
	})
}

func (p *designProcess) streamCompletion(assistants []model.DiagnosisAgent, complete func(context.Context, string, string, func(string) error) (string, error)) diagnosis.AgentDesignCompletion {
	return p.streamCompletionWithModel(assistants, func(ctx context.Context, system, prompt string, onChunk func(string) error) (string, string, error) {
		raw, err := complete(ctx, system, prompt, onChunk)
		return raw, "", err
	})
}

func (p *designProcess) streamCompletionWithModel(assistants []model.DiagnosisAgent, complete func(context.Context, string, string, func(string) error) (string, string, error)) diagnosis.AgentDesignCompletion {
	return func(ctx context.Context, system, prompt string) (string, error) {
		index := len(p.steps)
		round, assistant := p.resolveStepMeta(ctx, assistants, index)
		startedAt := time.Now().UTC()
		step := designProcessStep{ID: index + 1, Round: round, AssistantID: assistant.ID, AssistantName: assistant.Name, Status: "running", StartedAt: startedAt, SystemPrompt: system, UserPrompt: prompt}
		p.steps = append(p.steps, step)
		p.emit("step", step) // Flush before waiting for the model, including its full input.

		var receivedChars int
		var lastEmitTime = startedAt
		var lastEmitChars int
		var tailBuf strings.Builder
		onChunk := func(chunk string) error {
			if chunk == "" {
				return nil
			}
			receivedChars += len([]rune(chunk))
			tailBuf.WriteString(chunk)
			if tailBuf.Len() > 240 {
				s := tailBuf.String()
				runes := []rune(s)
				if len(runes) > 80 {
					s = string(runes[len(runes)-80:])
				}
				tailBuf.Reset()
				tailBuf.WriteString(s)
			}
			now := time.Now().UTC()
			if now.Sub(lastEmitTime) >= 350*time.Millisecond || receivedChars-lastEmitChars >= 256 {
				lastEmitTime = now
				lastEmitChars = receivedChars
				p.emitProgress(step.ID, round, assistant, receivedChars, now.Sub(startedAt).Milliseconds(), tailBuf.String())
			}
			return nil
		}

		raw, resolvedModel, err := complete(ctx, system, prompt, onChunk)
		step.DurationMS = time.Since(step.StartedAt).Milliseconds()
		step.Model = resolvedModel
		step.Response, step.Status = raw, "completed"
		if err != nil {
			step.Status, step.Error = "failed", err.Error()
		}
		p.steps[index] = step
		p.emit("step", step)
		return raw, err
	}
}

type designRoutingOptions struct {
	ReviewerModelID     string   `json:"reviewer_model_id"`
	ReviewerModelGroup  string   `json:"reviewer_model_group"`
	DesignerTemperature *float64 `json:"designer_temperature"`
	ReviewerTemperature *float64 `json:"reviewer_temperature"`
	SampleLog           string   `json:"sample_log"`
	ArchiveID           string   `json:"archive_id"`
	EnableDryRun        bool     `json:"enable_dry_run"`
}

func validateDesignTemperatures(designerTemp, reviewerTemp *float64) error {
	for _, temp := range []*float64{designerTemp, reviewerTemp} {
		if temp != nil && (*temp < 0.0 || *temp > 1.5) {
			return errors.New("采样温度必须在 0.0..1.5 范围内")
		}
	}
	return nil
}

func (s *Server) resolveDesignArchiveFiles(ctx context.Context, user *model.User, archiveID string) ([]string, int, error) {
	archiveID = strings.TrimSpace(archiveID)
	if archiveID == "" {
		return nil, http.StatusOK, nil
	}
	items, err := (&serverArchiveCatalog{srv: s}).ListArchiveFiles(ctx, user, archiveID)
	if err != nil {
		if strings.Contains(err.Error(), "无权") {
			return nil, http.StatusForbidden, err
		}
		return nil, http.StatusBadRequest, err
	}
	paths := make([]string, 0, len(items))
	for _, item := range items {
		if item == nil || item.IsDirectory {
			continue
		}
		paths = append(paths, item.RelativePath)
	}
	sort.Strings(paths)
	if len(paths) > 60 {
		paths = paths[:60]
	}
	return paths, http.StatusOK, nil
}

func (s *Server) buildDesignStreamExecutor(user *model.User, routing designRoutingOptions) func(context.Context, string, string, func(string) error) (string, string, error) {
	return s.buildExpertDesignStreamExecutor(user, routing, nil)
}

type expertDesignTarget struct {
	isRemote     bool
	proxyCfg     model.AIConfig
	runtimeID    string
	executorID   string
	modelIDs     []string
	modelGroup   string
	displayModel string
}

func firstAvailableExecutorID(rt model.DiagnosisRuntime, preferred string) (string, bool) {
	pref := strings.TrimSpace(preferred)
	for _, cap := range rt.Agents {
		if pref != "" {
			if cap.ID == pref && cap.Available {
				return cap.ID, true
			}
		} else if cap.Available {
			return cap.ID, true
		}
	}
	return "", false
}

func isRuntimeOnlineForDesign(rt model.DiagnosisRuntime) bool {
	return !rt.LastSeen.IsZero() && time.Since(rt.LastSeen) <= 90*time.Second
}

func (s *Server) resolveExpertDesignTarget(agent model.DiagnosisAgent) (*expertDesignTarget, error) {
	if !strings.EqualFold(strings.TrimSpace(agent.Executor), "remote") {
		display := "builtin"
		if grp := strings.TrimSpace(agent.ModelGroup); grp != "" {
			display = "builtin:" + grp
		}
		return &expertDesignTarget{
			isRemote:     false,
			modelIDs:     append([]string(nil), agent.ModelIDs...),
			modelGroup:   strings.TrimSpace(agent.ModelGroup),
			executorID:   "builtin",
			displayModel: display,
		}, nil
	}
	runtimes, err := s.store.ListDiagnosisRuntimes()
	if err != nil {
		return nil, err
	}
	preferredExec := strings.TrimSpace(agent.ExecutorID)
	pickFreshest := func(candidates []model.DiagnosisRuntime) (model.DiagnosisRuntime, string, bool) {
		sort.Slice(candidates, func(i, j int) bool {
			if !candidates[i].LastSeen.Equal(candidates[j].LastSeen) {
				return candidates[i].LastSeen.After(candidates[j].LastSeen)
			}
			return candidates[i].ID < candidates[j].ID
		})
		for _, rt := range candidates {
			if execID, ok := firstAvailableExecutorID(rt, preferredExec); ok {
				return rt, execID, true
			}
		}
		return model.DiagnosisRuntime{}, "", false
	}

	if grp := strings.TrimSpace(agent.RuntimeGroup); grp != "" {
		hasGroup := false
		var eligible []model.DiagnosisRuntime
		for _, rt := range runtimes {
			if !rt.HasGroup(grp) {
				continue
			}
			hasGroup = true
			if rt.Approved && rt.ModelProxy && isRuntimeOnlineForDesign(rt) {
				eligible = append(eligible, rt)
			}
		}
		if !hasGroup {
			return nil, errors.New("专家绑定的执行环境分组不存在：" + grp)
		}
		best, execID, ok := pickFreshest(eligible)
		if !ok {
			return nil, errors.New("专家绑定的执行环境分组中当前没有支持模型代理且执行器可用的在线节点：" + grp)
		}
		proxyCfg := model.AIConfig{
			Provider:   model.AIProviderExecutionClient,
			ExecutorID: execID,
		}
		if preferredExec != "" {
			proxyCfg.RuntimeGroup = grp
		} else {
			proxyCfg.RuntimeID = best.ID
		}
		return &expertDesignTarget{
			isRemote:     true,
			proxyCfg:     proxyCfg,
			runtimeID:    best.ID,
			executorID:   execID,
			displayModel: "remote:" + grp + "/" + execID,
		}, nil
	}

	if len(agent.RuntimeIDs) > 0 {
		allowed := make(map[string]bool, len(agent.RuntimeIDs))
		for _, id := range agent.RuntimeIDs {
			trimmed := strings.TrimSpace(id)
			if trimmed != "" {
				allowed[trimmed] = true
			}
		}
		var eligible []model.DiagnosisRuntime
		var matchedAny, matchedApproved, matchedProxy, matchedOnline bool
		for _, rt := range runtimes {
			if !allowed[rt.ID] {
				continue
			}
			matchedAny = true
			if !rt.Approved {
				continue
			}
			matchedApproved = true
			if !rt.ModelProxy {
				continue
			}
			matchedProxy = true
			if !isRuntimeOnlineForDesign(rt) {
				continue
			}
			matchedOnline = true
			eligible = append(eligible, rt)
		}
		if !matchedAny {
			return nil, errors.New("专家绑定的执行环境不存在")
		}
		if !matchedApproved {
			return nil, errors.New("专家绑定的执行环境尚未批准或已停用")
		}
		if !matchedProxy {
			return nil, errors.New("专家绑定的执行环境不支持模型代理，请升级并重新注册客户端")
		}
		if !matchedOnline {
			return nil, errors.New("专家绑定的执行环境当前离线")
		}
		best, execID, ok := pickFreshest(eligible)
		if !ok {
			return nil, errors.New("专家绑定的执行器在在线执行环境中不可用")
		}
		label := best.Name
		if strings.TrimSpace(label) == "" {
			label = best.ID
		}
		return &expertDesignTarget{
			isRemote: true,
			proxyCfg: model.AIConfig{
				Provider:   model.AIProviderExecutionClient,
				RuntimeID:  best.ID,
				ExecutorID: execID,
			},
			runtimeID:    best.ID,
			executorID:   execID,
			displayModel: "remote:" + label + "/" + execID,
		}, nil
	}

	var eligible []model.DiagnosisRuntime
	for _, rt := range runtimes {
		if rt.Approved && rt.ModelProxy && isRuntimeOnlineForDesign(rt) {
			eligible = append(eligible, rt)
		}
	}
	best, execID, ok := pickFreshest(eligible)
	if !ok {
		return nil, errors.New("当前没有支持模型代理且执行器可用的在线远程执行环境")
	}
	label := best.Name
	if strings.TrimSpace(label) == "" {
		label = best.ID
	}
	return &expertDesignTarget{
		isRemote: true,
		proxyCfg: model.AIConfig{
			Provider:   model.AIProviderExecutionClient,
			RuntimeID:  best.ID,
			ExecutorID: execID,
		},
		runtimeID:    best.ID,
		executorID:   execID,
		displayModel: "remote:" + label + "/" + execID,
	}, nil
}

func (s *Server) buildExpertDesignStreamExecutor(user *model.User, routing designRoutingOptions, target *expertDesignTarget) func(context.Context, string, string, func(string) error) (string, string, error) {
	return func(ctx context.Context, system, prompt string, onChunk func(string) error) (string, string, error) {
		var selector ai.ModelSelector
		isReviewer := false
		if meta, ok := diagnosis.DesignStepMetaFromContext(ctx); ok {
			isReviewer = meta.AssistantID == "agent-reviewer" || meta.AssistantID == "skill-reviewer"
		}
		reviewerOverride := isReviewer && (strings.TrimSpace(routing.ReviewerModelID) != "" || strings.TrimSpace(routing.ReviewerModelGroup) != "")
		if !reviewerOverride && target != nil && target.isRemote {
			answer, _, err := s.streamExecutionModel(ctx, target.proxyCfg, model.ExecutionModelRequest{
				System: system,
				Prompt: prompt,
			}, onChunk)
			return answer, target.displayModel, err
		}
		if s.aiSvc == nil {
			return "", "", errors.New("请先配置并启用 AI 模型")
		}
		if isReviewer {
			if id := strings.TrimSpace(routing.ReviewerModelID); id != "" {
				selector.ModelIDs = []string{id}
			}
			if grp := strings.TrimSpace(routing.ReviewerModelGroup); grp != "" {
				selector.ModelGroup = grp
			}
			selector.Temperature = routing.ReviewerTemperature
		} else {
			if target != nil {
				if len(target.modelIDs) > 0 {
					selector.ModelIDs = append([]string(nil), target.modelIDs...)
				}
				if target.modelGroup != "" {
					selector.ModelGroup = target.modelGroup
				}
			}
			selector.Temperature = routing.DesignerTemperature
		}
		answer, resolvedCfg, _, err := s.aiSvc.CompleteDiagnosisStreamWithSelector(ctx, user.Username, selector, system, prompt, onChunk)
		return answer, resolvedCfg.Model, err
	}
}

func (p *designProcess) finish(result interface{}, err error) {
	if err != nil {
		if p.stream {
			p.emit("error", err.Error())
		} else {
			diagnosisError(p.writer, err)
		}
		return
	}
	if p.stream {
		p.emit("result", result)
		return
	}
	// Additive JSON field keeps existing API consumers compatible.
	encoded, _ := json.Marshal(result)
	var payload map[string]interface{}
	_ = json.Unmarshal(encoded, &payload)
	payload["process"] = p.steps
	diagnosisJSON(p.writer, http.StatusOK, payload)
}
