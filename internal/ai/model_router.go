package ai

import (
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"dist-log-analyzer/internal/model"
)

// ModelSelector 描述模型路由选择的条件与会话粘性上下文
type ModelSelector struct {
	ModelGroup           string   `json:"model_group,omitempty"`
	ModelIDs             []string `json:"model_ids,omitempty"`
	SessionKey           string   `json:"session_key,omitempty"`
	EstimatedTokens      int      `json:"estimated_tokens,omitempty"`
	RequiredCapabilities []string `json:"required_capabilities,omitempty"`
	Temperature          *float64 `json:"temperature,omitempty"`
}

type endpointRuntimeState struct {
	inFlight            int64
	rrCounter           uint64
	consecutiveFailures int
	cooldownUntil       time.Time
}

// ModelRouter 管理多模型档案的分组聚合、健康度检测、会话粘性与负载均衡
type ModelRouter struct {
	mu           sync.RWMutex
	states       map[string]*endpointRuntimeState
	sessionStick map[string]string // SessionKey -> Profile.ID
	baseCooldown time.Duration
}

// NewModelRouter 实例化模型路由器
func NewModelRouter() *ModelRouter {
	return &ModelRouter{
		states:       make(map[string]*endpointRuntimeState),
		sessionStick: make(map[string]string),
		baseCooldown: 5 * time.Second,
	}
}

func (r *ModelRouter) getOrCreateState(profileID string) *endpointRuntimeState {
	r.mu.Lock()
	defer r.mu.Unlock()
	st, exists := r.states[profileID]
	if !exists {
		st = &endpointRuntimeState{}
		r.states[profileID] = st
	}
	return st
}

// FilterCandidates 根据选择器规则筛选候选模型档案列表
func (r *ModelRouter) FilterCandidates(cfg model.AIConfig, selector ModelSelector) []model.AIModelProfile {
	all := cfg.Models
	if len(all) == 0 {
		if cfg.IsConfigured() || strings.TrimSpace(cfg.Model) != "" {
			cfg.EnsureModelProfiles()
			all = cfg.Models
		}
	}
	if len(all) == 0 {
		return nil
	}

	var matched []model.AIModelProfile
	filterIDs := make(map[string]bool)
	for _, id := range selector.ModelIDs {
		trimmed := strings.TrimSpace(id)
		if trimmed != "" {
			filterIDs[trimmed] = true
		}
	}

	for _, p := range all {
		if !p.IsEnabled() {
			continue
		}
		if len(filterIDs) > 0 {
			if filterIDs[p.ID] {
				matched = append(matched, p)
			}
			continue
		}
		if selector.ModelGroup != "" {
			if strings.EqualFold(strings.TrimSpace(p.Group), strings.TrimSpace(selector.ModelGroup)) {
				matched = append(matched, p)
			}
			continue
		}
	}

	// 如果没有显式指定分组或 ID，或未匹配到，则回退到当前全局激活模型或全部已启用的模型
	if len(matched) == 0 {
		if selector.ModelGroup == "" && len(selector.ModelIDs) == 0 {
			for _, p := range all {
				if p.ID == cfg.ActiveModelID && p.IsEnabled() {
					matched = append(matched, p)
					break
				}
			}
			if len(matched) == 0 {
				for _, p := range all {
					if p.IsEnabled() {
						matched = append(matched, p)
						break
					}
				}
			}
		}
	}

	// 针对所需能力执行软过滤（若存在具备能力的候选则保留，若都不满足则不强杀）
	if len(selector.RequiredCapabilities) > 0 && len(matched) > 1 {
		var capMatched []model.AIModelProfile
		for _, p := range matched {
			hasAll := true
			hasCap := func(c string) bool {
				for _, exist := range p.Capabilities {
					if exist == c {
						return true
					}
				}
				return false
			}
			for _, req := range selector.RequiredCapabilities {
				if !hasCap(req) {
					hasAll = false
					break
				}
			}
			if hasAll {
				capMatched = append(capMatched, p)
			}
		}
		if len(capMatched) > 0 {
			matched = capMatched
		}
	}

	// 针对上下文窗口进行容量检查过滤（若存在窗口足够者则优先保留）
	if selector.EstimatedTokens > 0 && len(matched) > 1 {
		var contextMatched []model.AIModelProfile
		for _, p := range matched {
			if p.ContextWindow <= 0 || p.ContextWindow >= selector.EstimatedTokens {
				contextMatched = append(contextMatched, p)
			}
		}
		if len(contextMatched) > 0 {
			matched = contextMatched
		}
	}

	return matched
}

// SelectModelProfile 从候选模型档案中依据会话粘性、最小活跃负载与故障熔断机制选优
func (r *ModelRouter) SelectModelProfile(cfg model.AIConfig, selector ModelSelector) (model.AIModelProfile, func(outcome *StreamChatOutcome, err error), error) {
	candidates := r.FilterCandidates(cfg, selector)
	if len(candidates) == 0 {
		return model.AIModelProfile{}, func(*StreamChatOutcome, error) {}, fmt.Errorf("没有找到匹配的模型档案 (Group=%q, IDs=%v)", selector.ModelGroup, selector.ModelIDs)
	}

	now := time.Now()
	// 1. 尝试检查会话粘性（Sticky Session）
	if selector.SessionKey != "" {
		r.mu.RLock()
		stickyID := r.sessionStick[selector.SessionKey]
		r.mu.RUnlock()
		if stickyID != "" {
			for _, p := range candidates {
				if p.ID == stickyID {
					st := r.getOrCreateState(p.ID)
					r.mu.RLock()
					inCooldown := now.Before(st.cooldownUntil)
					r.mu.RUnlock()
					curInFlight := atomic.LoadInt64(&st.inFlight)
					if !inCooldown && (p.MaxConcurrency <= 0 || int(curInFlight) < p.MaxConcurrency) {
						atomic.AddInt64(&st.inFlight, 1)
						done := r.makeDoneFunc(p.ID, selector.SessionKey)
						return p, done, nil
					}
					break
				}
			}
		}
	}

	// 2. 区分处于冷却中与健康状态的节点
	type candidateScore struct {
		profile    model.AIModelProfile
		st         *endpointRuntimeState
		inFlight   int64
		loadRatio  float64
		inCooldown bool
		overLimit  bool
	}

	scores := make([]candidateScore, 0, len(candidates))
	for _, p := range candidates {
		st := r.getOrCreateState(p.ID)
		r.mu.RLock()
		inCooldown := now.Before(st.cooldownUntil)
		r.mu.RUnlock()
		inflight := atomic.LoadInt64(&st.inFlight)
		weight := p.EffectiveWeight()
		loadRatio := float64(inflight) / float64(weight)
		overLimit := p.MaxConcurrency > 0 && int(inflight) >= p.MaxConcurrency

		scores = append(scores, candidateScore{
			profile:    p,
			st:         st,
			inFlight:   inflight,
			loadRatio:  loadRatio,
			inCooldown: inCooldown,
			overLimit:  overLimit,
		})
	}

	// 优先级排序：
	// 级别 1: 未处于 Cooldown 且未超过 MaxConcurrency 的节点，优先按 loadRatio 最小，相同按轮询计数器轮转
	// 级别 2: 未处于 Cooldown 但超过 MaxConcurrency 的节点
	// 级别 3: 处于 Cooldown 中的节点（保底，按剩余冷却时间最小尝试）
	var best *candidateScore
	for i := range scores {
		curr := &scores[i]
		if best == nil {
			best = curr
			continue
		}
		// 优先非 cooldown
		if curr.inCooldown != best.inCooldown {
			if !curr.inCooldown {
				best = curr
			}
			continue
		}
		// 优先未超 MaxConcurrency
		if curr.overLimit != best.overLimit {
			if !curr.overLimit {
				best = curr
			}
			continue
		}
		// 比较 loadRatio
		if curr.loadRatio < best.loadRatio-0.0001 {
			best = curr
		} else if curr.loadRatio <= best.loadRatio+0.0001 {
			// 平局打破，根据各自状态计数器
			countCurr := atomic.AddUint64(&curr.st.rrCounter, 1)
			countBest := atomic.LoadUint64(&best.st.rrCounter)
			if countCurr%2 == 1 && countCurr > countBest {
				best = curr
			}
		}
	}

	atomic.AddInt64(&best.st.inFlight, 1)
	done := r.makeDoneFunc(best.profile.ID, selector.SessionKey)
	return best.profile, done, nil
}

func (r *ModelRouter) makeDoneFunc(profileID, sessionKey string) func(outcome *StreamChatOutcome, err error) {
	var once sync.Once
	return func(outcome *StreamChatOutcome, err error) {
		once.Do(func() {
			st := r.getOrCreateState(profileID)
			atomic.AddInt64(&st.inFlight, -1)

			isFailure := false
			if err != nil {
				isFailure = true
			} else if outcome != nil && !outcome.Completed {
				isFailure = true
			}

			if isFailure {
				// 判定是否是网络中断、限流(429)或服务端错误(5xx)
				isRecoverableOutage := false
				errText := ""
				if err != nil {
					errText = err.Error()
				}
				if outcome != nil && outcome.FinishReason == "error" {
					isRecoverableOutage = true
				}
				if strings.Contains(errText, "429") ||
					strings.Contains(errText, "Rate limit") ||
					strings.Contains(errText, "502") ||
					strings.Contains(errText, "503") ||
					strings.Contains(errText, "504") ||
					strings.Contains(errText, "connection refused") ||
					strings.Contains(errText, "timeout") {
					isRecoverableOutage = true
				}

				if isRecoverableOutage {
					r.mu.Lock()
					st.consecutiveFailures++
					cooldown := r.baseCooldown * time.Duration(1<<uint(routerMinInt(st.consecutiveFailures-1, 5)))
					if cooldown > 60*time.Second {
						cooldown = 60 * time.Second
					}
					st.cooldownUntil = time.Now().Add(cooldown)
					r.mu.Unlock()
				}
			} else {
				// 调用成功，清除错误状态并持久化会话粘性
				r.mu.Lock()
				st.consecutiveFailures = 0
				st.cooldownUntil = time.Time{}
				if sessionKey != "" {
					r.sessionStick[sessionKey] = profileID
					// 限制会话粘性哈希表大小防止内存泄漏
					if len(r.sessionStick) > 4096 {
						r.sessionStick = make(map[string]string)
					}
				}
				r.mu.Unlock()
			}
		})
	}
}

func routerMinInt(a, b int) int {
	if a < b {
		return a
	}
	return b
}
