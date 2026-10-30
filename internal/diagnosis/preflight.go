package diagnosis

import (
	"time"

	"dist-log-analyzer/internal/model"
)

// PreflightAgentStatus records the liveness and execution readiness of a required agent.
type PreflightAgentStatus struct {
	Component       string `json:"component"`
	AgentID         string `json:"agent_id"`
	AgentName       string `json:"agent_name"`
	Executor        string `json:"executor"` // "builtin" or "remote"
	Status          string `json:"status"`   // "online", "offline", "missing", "unapproved"
	Reason          string `json:"reason,omitempty"`
	FallbackAgentID string `json:"fallback_agent_id,omitempty"`
	CanFallback     bool   `json:"can_fallback"`
}

// PreflightResult provides the comprehensive pre-flight readiness verdict for a diagnosis symptom.
type PreflightResult struct {
	Ready          bool                   `json:"ready"`
	HasWarning     bool                   `json:"has_warning"`
	HasOffline     bool                   `json:"has_offline"`
	OfflineCount   int                    `json:"offline_count"`
	RequiredAgents []PreflightAgentStatus `json:"required_agents"`
	Summary        string                 `json:"summary"`
	TriagePlan     *SRETriageResult       `json:"triage_plan,omitempty"`
}

// CheckPreflight evaluates whether all required agents for the given symptom have active and
// responsive execution environments before launching a multi-agent diagnosis job.
func CheckPreflight(cfg model.DiagnosisConfig, symptom string, runtimes []model.DiagnosisRuntime, now time.Time) PreflightResult {
	return CheckPreflightWithTriage(cfg, symptom, runtimes, now, nil)
}

// CheckPreflightWithTriage evaluates preflight readiness specifically for the components
// dynamically triaged and orchestrated by the SRE Leader Agent.
func CheckPreflightWithTriage(cfg model.DiagnosisConfig, symptom string, runtimes []model.DiagnosisRuntime, now time.Time, triage *SRETriageResult) PreflightResult {
	if triage == nil || len(triage.DispatchedTasks) == 0 {
		triage = fallbackSRETriage(symptom, cfg)
	}

	res := PreflightResult{
		Ready:          true,
		RequiredAgents: []PreflightAgentStatus{},
		TriagePlan:     triage,
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	findAgent := func(id string) (model.DiagnosisAgent, bool) {
		for _, a := range cfg.Agents {
			if a.ID == id {
				return a, true
			}
		}
		return model.DiagnosisAgent{}, false
	}

	// 1. Check SRE Leader Agent (Synthesis & Triage)
	sreAgent, hasSRE := findAgent(cfg.SREAgentID)
	sreStatus := PreflightAgentStatus{
		Component: "SRE 根因综合推演",
		AgentID:   cfg.SREAgentID,
	}
	if !hasSRE {
		sreStatus.Status = "missing"
		sreStatus.Reason = "未找到配置的 SRE 专家"
		res.Ready = false
		res.HasOffline = true
		res.OfflineCount++
	} else {
		sreStatus.AgentName = sreAgent.Name
		sreStatus.Executor = sreAgent.Executor
		if sreAgent.Executor == "builtin" {
			sreStatus.Status = "online"
		} else {
			reason := RuntimeUnavailableForConfig(cfg, sreAgent, runtimes, now)
			if reason != "" {
				sreStatus.Status = "offline"
				sreStatus.Reason = reason
				res.Ready = false
				res.HasOffline = true
				res.OfflineCount++
			} else {
				sreStatus.Status = "online"
			}
		}
	}
	res.RequiredAgents = append(res.RequiredAgents, sreStatus)

	// 2. Check Dispatched Component Agents from SRE Triage
	var targetComponents []string
	for _, t := range triage.DispatchedTasks {
		targetComponents = append(targetComponents, t.Component)
	}
	for _, comp := range targetComponents {
		agentID := ""
		fallbackAgentID := ""
		for _, b := range cfg.Bindings {
			if b.Component == comp {
				agentID = b.AgentID
				fallbackAgentID = b.FallbackAgentID
				break
			}
		}
		agentStatus := PreflightAgentStatus{
			Component: comp,
			AgentID:   agentID,
		}
		if agentID == "" {
			agentStatus.Status = "missing"
			agentStatus.Reason = "组件未绑定专用专家，将使用通用兜底专家"
			res.HasWarning = true
			res.RequiredAgents = append(res.RequiredAgents, agentStatus)
			continue
		}

		agent, exists := findAgent(agentID)
		if !exists {
			agentStatus.Status = "missing"
			agentStatus.Reason = "绑定的专家不存在"
			res.HasOffline = true
			res.OfflineCount++
			res.Ready = false
			res.RequiredAgents = append(res.RequiredAgents, agentStatus)
			continue
		}

		agentStatus.AgentName = agent.Name
		agentStatus.Executor = agent.Executor
		agentStatus.FallbackAgentID = fallbackAgentID

		// Check if fallback agent is available
		if fallbackAgentID != "" {
			if fb, fbExists := findAgent(fallbackAgentID); fbExists {
				if fb.Executor == "builtin" || RuntimeUnavailableForConfig(cfg, fb, runtimes, now) == "" {
					agentStatus.CanFallback = true
				}
			}
		}

		if agent.Executor == "builtin" {
			agentStatus.Status = "online"
		} else {
			reason := RuntimeUnavailableForConfig(cfg, agent, runtimes, now)
			if reason != "" {
				agentStatus.Status = "offline"
				agentStatus.Reason = reason
				res.HasOffline = true
				res.OfflineCount++
				if !agentStatus.CanFallback {
					res.Ready = false
				} else {
					res.HasWarning = true
				}
			} else {
				agentStatus.Status = "online"
			}
		}
		res.RequiredAgents = append(res.RequiredAgents, agentStatus)
	}

	if res.OfflineCount > 0 {
		if !res.Ready {
			res.Summary = "检测到必需的专家执行环境离线且无可用兜底，任务无法执行"
		} else {
			res.Summary = "检测到部分专职专家离线，但存在可用兜底路径"
		}
	} else {
		res.Summary = "所有必需专家执行环境均在线就绪"
	}

	return res
}
