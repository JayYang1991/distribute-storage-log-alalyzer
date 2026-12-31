package diagnosis

import (
	"fmt"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

func QueueTimeout(cfg model.DiagnosisConfig) time.Duration {
	if cfg.QueueTimeoutSec <= 0 {
		return 600 * time.Second
	}
	return time.Duration(cfg.QueueTimeoutSec) * time.Second
}

// EffectiveAgentConcurrencyLimit returns the effective cross-job concurrency limit
// for an agent. Returning 0 means pool-bounded (multiple runtimes/models without an
// explicit max_concurrent_runs cap).
func EffectiveAgentConcurrencyLimit(a model.DiagnosisAgent) int {
	if a.ID == "" {
		return 0
	}
	if a.MaxConcurrentRuns > 0 {
		return a.MaxConcurrentRuns
	}
	if a.RuntimeGroup != "" || a.ModelGroup != "" || len(a.ModelIDs) > 1 {
		return 0
	}
	if a.Executor == "remote" && len(a.RuntimeIDs) > 1 {
		return len(a.RuntimeIDs)
	}
	return 1
}

// CountActiveAgentRuns counts all non-expired running runs per agent across all jobs.
func CountActiveAgentRuns(jobs []model.DiagnosisJob, now time.Time) map[string]int {
	counts := make(map[string]int)
	for i := range jobs {
		j := &jobs[i]
		for _, r := range j.Runs {
			if r.Status != "running" {
				continue
			}
			if !now.Before(r.LeaseUntil) || !now.Before(r.Deadline) {
				continue
			}
			iss := Issue(j, r.IssueID)
			if iss != nil && iss.AgentID != "" {
				counts[iss.AgentID]++
			}
		}
	}
	return counts
}

// CountActiveSquadJobs counts distinct jobs per squad that currently hold at least
// one non-expired running run.
func CountActiveSquadJobs(jobs []model.DiagnosisJob, now time.Time) map[string]int {
	counts := make(map[string]int)
	for i := range jobs {
		j := &jobs[i]
		if j.Squad == nil || j.Squad.ID == "" {
			continue
		}
		for _, r := range j.Runs {
			if r.Status == "running" && now.Before(r.LeaseUntil) && now.Before(r.Deadline) {
				counts[j.Squad.ID]++
				break
			}
		}
	}
	return counts
}

// CountActiveSquadMembersInJob returns the number of non-expired running squad_member
// runs within a single job.
func CountActiveSquadMembersInJob(j *model.DiagnosisJob, now time.Time) int {
	if j == nil {
		return 0
	}
	n := 0
	for _, r := range j.Runs {
		if r.Status != "running" || !now.Before(r.LeaseUntil) || !now.Before(r.Deadline) {
			continue
		}
		if iss := Issue(j, r.IssueID); iss != nil && iss.Kind == "squad_member" {
			n++
		}
	}
	return n
}

// IsSquadThrottled reports whether admitting issue would violate squad-level
// MaxConcurrentMembers (per job) or MaxConcurrentJobs (across active squad jobs).
func IsSquadThrottled(j *model.DiagnosisJob, issue *model.DiagnosisIssue, now time.Time, activeSquadJobs map[string]int) bool {
	if j == nil || j.Squad == nil || issue == nil {
		return false
	}
	if j.Squad.MaxConcurrentMembers > 0 && issue.Kind == "squad_member" {
		if CountActiveSquadMembersInJob(j, now) >= j.Squad.MaxConcurrentMembers {
			return true
		}
	}
	if j.Squad.MaxConcurrentJobs > 0 && activeSquadJobs != nil {
		hasOwnRunning := false
		for _, r := range j.Runs {
			if r.Status == "running" && now.Before(r.LeaseUntil) && now.Before(r.Deadline) {
				hasOwnRunning = true
				break
			}
		}
		if !hasOwnRunning && activeSquadJobs[j.Squad.ID] >= j.Squad.MaxConcurrentJobs {
			return true
		}
	}
	return false
}

// IsAgentGloballyBusy reports whether an agent with an explicit MaxConcurrentRuns cap
// has reached its cross-job concurrency limit in the supplied active run ledger.
// Agents without an explicit MaxConcurrentRuns remain bounded by runtime slot capacity.
func IsAgentGloballyBusy(a model.DiagnosisAgent, activeByAgent map[string]int) bool {
	if activeByAgent == nil || a.ID == "" || a.MaxConcurrentRuns <= 0 {
		return false
	}
	return activeByAgent[a.ID] >= a.MaxConcurrentRuns
}

func isAgentBusyInJob(j *model.DiagnosisJob, issue *model.DiagnosisIssue, now time.Time) bool {
	a := Agent(j, issue.AgentID)
	if a.ID == "" {
		return false
	}
	runningRunsForAgent := 0
	for _, r := range j.Runs {
		if r.Status != "running" || r.IssueID == issue.ID {
			continue
		}
		if !now.Before(r.LeaseUntil) || !now.Before(r.Deadline) {
			continue
		}
		otherIssue := Issue(j, r.IssueID)
		if otherIssue != nil && otherIssue.AgentID == issue.AgentID {
			runningRunsForAgent++
		}
	}

	limit := EffectiveAgentConcurrencyLimit(a)
	if limit <= 0 {
		return false
	}
	return runningRunsForAgent >= limit
}

func containsString(items []string, value string) bool {
	for _, item := range items {
		if item == value {
			return true
		}
	}
	return false
}

func ReportProblem(j *model.DiagnosisJob, i *model.DiagnosisIssue, code, severity, message string, now time.Time) {
	for _, old := range j.Problems {
		if old.IssueID == i.ID && old.AgentID == i.AgentID && old.Code == code {
			return
		}
	}
	if len(j.Problems) >= 512 {
		return
	}
	if len(message) > 2000 {
		message = message[:2000]
	}
	j.Problems = append(j.Problems, model.DiagnosisProblem{ID: ID("problem-"), IssueID: i.ID, AgentID: i.AgentID, Code: code, Severity: severity, Message: message, At: now.UTC()})
	Event(j, i.ID, "problem.reported", code+"："+message)
}

func routeCandidates(j *model.DiagnosisJob, i *model.DiagnosisIssue) []string {
	if j.IsSolo() {
		return []string{i.AgentID}
	}
	if j.Kind == "squad" {
		if i.Kind != "squad_member" || j.Squad == nil {
			return []string{i.AgentID}
		}
		candidates := []string{i.AgentID}
		leader := Agent(j, j.Squad.LeaderAgentID)
		addFallback := func(fbID string) {
			if fbID == "" || containsString(candidates, fbID) {
				return
			}
			if !containsString(j.Squad.MemberIDs, fbID) {
				return
			}
			fb := Agent(j, fbID)
			if fb.ID == "" {
				return
			}
			if ok, _ := CanAgentInvokeAgent(leader, fb, true); !ok {
				return
			}
			candidates = append(candidates, fbID)
		}
		// Prefer squad-scoped MemberProfile fallback first, then exact component match, then any binding owned by the same agent.
		if p := j.Squad.MemberProfile(i.AgentID); p != nil && p.FallbackAgentID != "" {
			addFallback(p.FallbackAgentID)
		}
		for _, triedID := range i.RoutingTried {
			if p := j.Squad.MemberProfile(triedID); p != nil && p.FallbackAgentID != "" {
				addFallback(p.FallbackAgentID)
			}
		}
		if strings.TrimSpace(i.Component) != "" {
			for _, b := range j.Config.Bindings {
				if b.Component == i.Component && (b.AgentID == i.AgentID || containsString(i.RoutingTried, b.AgentID)) && b.FallbackAgentID != "" {
					addFallback(b.FallbackAgentID)
				}
			}
		}
		for _, b := range j.Config.Bindings {
			if (b.AgentID == i.AgentID || containsString(i.RoutingTried, b.AgentID)) && b.FallbackAgentID != "" {
				addFallback(b.FallbackAgentID)
			}
		}
		return candidates
	}
	candidates := []string{}
	add := func(id string) {
		if id != "" && !containsString(candidates, id) {
			candidates = append(candidates, id)
		}
	}
	if i.Kind == "synthesis" {
		add(j.Config.SREAgentID)
	} else {
		for _, binding := range j.Config.Bindings {
			if binding.Component == i.Component {
				add(binding.AgentID)
				add(binding.FallbackAgentID)
				break
			}
		}
	}
	if len(candidates) == 0 {
		add(i.AgentID)
	}
	add(j.Config.GeneralAgentID)
	return candidates
}

// Move only forward through administrator-authorized candidates. Persist the
// attempted routes so polling/restarts cannot bounce between primary/backup.
func advanceRoute(j *model.DiagnosisJob, i *model.DiagnosisIssue, now time.Time) bool {
	candidates := routeCandidates(j, i)
	if i.AgentID != "" {
		for _, id := range candidates {
			if !containsString(i.RoutingTried, id) {
				i.RoutingTried = append(i.RoutingTried, id)
			}
			if id == i.AgentID {
				break
			}
		}
	}
	if i.Attempts >= 3 {
		return false
	}
	for _, id := range candidates {
		if containsString(i.RoutingTried, id) || Agent(j, id).ID == "" {
			continue
		}
		i.AgentID, i.Status, i.Phase, i.QueuedAt = id, "todo", "fallback_queued", now
		ReportProblem(j, i, "fallback_assigned", "warning", "按管理员策略转交专家 "+id, now)
		Event(j, i.ID, "issue.fallback", "按管理员配置切换备用/通用专家 "+id)
		return true
	}
	return false
}

func markUnverified(j *model.DiagnosisJob, i *model.DiagnosisIssue, code, reason string, now time.Time) {
	closeOutstandingVerifications(j, i.ID, now)
	i.Unverified, i.Error, i.Phase = true, reason, "unverified"
	ReportProblem(j, i, code, "error", reason, now)
	memory := i.Memory
	if memory == "" {
		memory = "平台记录：未能完成分析，需补充执行能力或人工验证。"
	}
	f := model.DiagnosisFinding{Summary: "未完成验证：" + i.Title, Verdict: "insufficient", Unknowns: []string{reason}, Memory: memory}
	i.Result, i.Memory, i.Status = &f, memory, "in_review"
	i.MemoryRevision++
	publishVerificationReply(j, i, now)
	if i.Kind == "synthesis" {
		f.Summary = "诊断未完成：SRE 汇总专家不可执行，需要管理员处理。"
		f.SchedulingProblems = append([]model.DiagnosisProblem{}, j.Problems...)
		f.Report = f.Summary + "\n\n缺失信息：" + reason
		for _, problem := range j.Problems {
			f.Report += "\n[" + problem.Code + "] " + problem.Message
		}
		i.Status = "failed"
		root := &j.Issues[0]
		root.Status, root.Phase, root.Error, root.Result, root.Unverified = "failed", "needs_attention", reason, &f, true
		for n := range j.Issues {
			other := &j.Issues[n]
			if other.Kind != "root" && other.ID != i.ID && (other.Status == "todo" || other.Status == "in_progress" || other.Status == "blocked") {
				other.Status, other.Phase = "cancelled", "job_failed"
			}
		}
		for n := range j.Runs {
			if j.Runs[n].Status == "running" {
				j.Runs[n].Status = "cancelled"
				j.Runs[n].CompletedAt = now
			}
		}
		Event(j, root.ID, "job.failed", reason)
	}
}

func followupTarget(j *model.DiagnosisJob, follow model.DiagnosisFollowup) *model.DiagnosisIssue {
	if follow.TargetIssueID != "" {
		if target := Issue(j, follow.TargetIssueID); target != nil && target.Kind == "component" {
			return target
		}
		return nil
	}
	for n := range j.Issues {
		if j.Issues[n].Kind == "component" && j.Issues[n].Component == follow.TargetComponent {
			return &j.Issues[n]
		}
	}
	return nil
}

// Gaps are platform facts. A model cannot erase them or promote an incomplete
// investigation to a confirmed root cause by omitting them in its answer.
func applySchedulingGaps(j *model.DiagnosisJob, f *model.DiagnosisFinding) {
	f.SchedulingProblems = append([]model.DiagnosisProblem{}, j.Problems...)
	gap := false
	for _, i := range j.Issues {
		if !i.Unverified || i.Kind == "root" {
			continue
		}
		gap = true
		message := fmt.Sprintf("[%s] %s：%s", i.ID, i.Title, i.Error)
		if !containsString(f.Unknowns, message) {
			f.Unknowns = append(f.Unknowns, message)
		}
	}
	if gap {
		f.Verdict, f.RootCauseComponent, f.CausalLinks, f.Report = "insufficient", "", nil, ""
		f.Summary = "诊断未闭环：存在未完成的组件分析或交叉验证，请查看缺失信息与调度异常。"
	}
}

// MaintainQueues runs even when no remote client polls and builtin slots are
// busy. A waiting dependency does not spend the downstream issue's queue time.
func MaintainQueues(j *model.DiagnosisJob, now time.Time, unavailable func(model.DiagnosisAgent) string) bool {
	return MaintainQueuesWithGlobalUsage(j, now, unavailable, nil)
}

// MaintainQueuesWithGlobalUsage behaves like MaintainQueues while also honoring
// a cross-job active run ledger so waiting for a busy agent slot does not burn queue timeout.
func MaintainQueuesWithGlobalUsage(j *model.DiagnosisJob, now time.Time, unavailable func(model.DiagnosisAgent) string, globalAgentUsage map[string]int) bool {
	if j.IsSolo() {
		return MaintainSoloQueues(j, now, unavailable)
	}
	if j.Kind == "squad" {
		return MaintainSquadQueuesWithGlobalUsage(j, now, unavailable, globalAgentUsage)
	}
	if len(j.Issues) == 0 || j.Issues[0].Status != "in_progress" {
		return false
	}
	if !j.CreatedAt.IsZero() && now.Sub(j.CreatedAt) >= j.Config.GetJobTimeout() {
		timeoutMsg := fmt.Sprintf("诊断任务执行超过最大总时限 (%v)，已超时终止", j.Config.GetJobTimeout())
		root := &j.Issues[0]
		f := model.DiagnosisFinding{
			Summary:            timeoutMsg,
			Verdict:            "insufficient",
			Unknowns:           []string{timeoutMsg},
			SchedulingProblems: append([]model.DiagnosisProblem{}, j.Problems...),
			Report:             timeoutMsg,
		}
		root.Status, root.Phase, root.Error, root.Result, root.Unverified = "failed", "timeout", timeoutMsg, &f, true
		for n := range j.Issues {
			other := &j.Issues[n]
			if other.Kind != "root" && (other.Status == "todo" || other.Status == "in_progress" || other.Status == "blocked") {
				other.Status, other.Phase = "cancelled", "job_timeout"
			}
		}
		for n := range j.Runs {
			if j.Runs[n].Status == "running" {
				j.Runs[n].Status = "cancelled"
				j.Runs[n].CompletedAt = now
			}
		}
		Event(j, root.ID, "job.timeout", timeoutMsg)
		return true
	}
	changed := false
	for n := range j.Issues {
		i := &j.Issues[n]
		if i.Kind == "root" {
			continue
		}
		if i.Status == "blocked" {
			reason := "专家执行失败且兜底路径已耗尽：" + i.Error
			markUnverified(j, i, "execution_unresolved", reason, now)
			changed = true
		} else if Ready(j, i) {
			if i.QueuedAt.IsZero() {
				i.QueuedAt = now
				changed = true
				continue
			}
			if isAgentBusyInJob(j, i, now) || IsAgentGloballyBusy(Agent(j, i.AgentID), globalAgentUsage) {
				if now.Sub(i.QueuedAt) > 30*time.Second {
					i.QueuedAt = now
					changed = true
				}
				continue
			}
			reason := unavailable(Agent(j, i.AgentID))
			timeout := effectiveUnavailableQueueTimeout(QueueTimeout(j.Config), reason)
			if now.Sub(i.QueuedAt) < timeout {
				continue
			}
			if reason == "" {
				reason = "执行环境繁忙或未领取任务"
			}
			reason = "排队超过 " + timeout.String() + "：" + reason
			ReportProblem(j, i, "queue_timeout", "warning", reason, now)
			if !advanceRoute(j, i, now) {
				markUnverified(j, i, "routing_exhausted", reason+"；备用与通用专家均不可继续，需人工核查", now)
			}
			changed = true
		}
		if j.Issues[0].Status != "in_progress" {
			break
		}
	}
	return changed
}

func RuntimeUnavailable(agent model.DiagnosisAgent, runtimes []model.DiagnosisRuntime, now time.Time) string {
	if agent.ID == "" {
		return "没有匹配的专家配置"
	}
	if agent.Executor == "builtin" {
		return ""
	}

	// 若配置了客户端分组，只要组内存在 1 个健康可用节点，即视为整体可用
	if agent.RuntimeGroup != "" {
		groupFound := false
		var groupReasons []string
		for _, rt := range runtimes {
			if !rt.HasGroup(agent.RuntimeGroup) {
				continue
			}
			groupFound = true
			if !rt.Approved {
				groupReasons = append(groupReasons, fmt.Sprintf("环境 %s 未批准或已停用", rt.ID))
				continue
			}
			if rt.LastSeen.IsZero() || now.Sub(rt.LastSeen) > 90*time.Second {
				groupReasons = append(groupReasons, fmt.Sprintf("环境 %s 离线", rt.ID))
				continue
			}
			if agent.ExecutorID != "" {
				available := false
				for _, capability := range rt.Agents {
					if capability.ID == agent.ExecutorID && capability.Available {
						available = true
						break
					}
				}
				if !available {
					groupReasons = append(groupReasons, fmt.Sprintf("环境 %s 缺少执行器", rt.ID))
					continue
				}
			}
			return ""
		}
		if !groupFound && len(agent.RuntimeIDs) == 0 {
			return fmt.Sprintf("分组 %q 中不存在注册的执行环境", agent.RuntimeGroup)
		}
		if len(agent.RuntimeIDs) == 0 {
			if len(groupReasons) > 0 {
				return fmt.Sprintf("分组 %q 节点均不可用：%s", agent.RuntimeGroup, strings.Join(groupReasons, "；"))
			}
			return fmt.Sprintf("分组 %q 中没有可用节点", agent.RuntimeGroup)
		}
	}

	reasons := []string{}
	for _, id := range agent.RuntimeIDs {
		found := false
		for _, rt := range runtimes {
			if rt.ID != id {
				continue
			}
			found = true
			if !rt.Approved {
				reasons = append(reasons, "运行环境未批准或已停用")
				continue
			}
			if rt.LastSeen.IsZero() || now.Sub(rt.LastSeen) > 90*time.Second {
				reasons = append(reasons, "运行环境离线")
				continue
			}
			if agent.ExecutorID != "" {
				available := false
				for _, capability := range rt.Agents {
					if capability.ID == agent.ExecutorID && capability.Available {
						available = true
					}
				}
				if !available {
					reasons = append(reasons, "指定执行器未注册或不可用")
					continue
				}
			}
			return ""
		}
		if !found {
			reasons = append(reasons, "运行环境不存在")
		}
	}
	if len(reasons) == 0 {
		return "没有允许的运行环境"
	}
	return strings.Join(reasons, "；")
}

// Configured hard budgets cannot silently disappear on an older client.
func RuntimeUnavailableForConfig(cfg model.DiagnosisConfig, agent model.DiagnosisAgent, runtimes []model.DiagnosisRuntime, now time.Time) string {
	baseReason := RuntimeUnavailable(agent, runtimes, now)
	if cfg.InferenceBudget == nil || agent.Executor == "builtin" {
		return baseReason
	}
	if baseReason != "" {
		return baseReason
	}
	filtered := append([]model.DiagnosisRuntime{}, runtimes...)
	for n := range filtered {
		caps := []model.DiagnosisCapability{}
		for _, cap := range filtered[n].Agents {
			if cap.ContextProtocolVersion >= InferenceBudgetVersion && cap.Available {
				caps = append(caps, cap)
			}
		}
		filtered[n].Agents = caps
		if len(caps) == 0 || !RuntimeSupportsBudget(runtimes[n], agent.ExecutorID) {
			filtered[n].Approved = false
		}
	}
	if reason := RuntimeUnavailable(agent, filtered, now); reason != "" {
		return "任务预算要求客户端协议 v3；请升级已授权执行器：" + reason
	}
	return ""
}

func RuntimeSupportsBudget(rt model.DiagnosisRuntime, executor string) bool {
	found := false
	for _, cap := range rt.Agents {
		if !cap.Available || (executor != "" && cap.ID != executor) {
			continue
		}
		if cap.ContextProtocolVersion < InferenceBudgetVersion {
			return false
		}
		found = true
	}
	return found
}

const (
	permanentUnavailableQueueTimeout = 30 * time.Second
	transientOfflineQueueTimeout     = 120 * time.Second
)

// effectiveUnavailableQueueTimeout keeps a 30s fast-fail for permanent issues
// (unapproved, missing, incompatible protocol) while giving transiently offline
// runtimes a longer grace window to reconnect during upgrades or restarts.
func effectiveUnavailableQueueTimeout(base time.Duration, reason string) time.Duration {
	if reason == "" {
		return base
	}
	isTransientOffline := strings.Contains(reason, "运行环境离线") &&
		!strings.Contains(reason, "未批准") &&
		!strings.Contains(reason, "不存在") &&
		!strings.Contains(reason, "协议 v3")
	limit := permanentUnavailableQueueTimeout
	if isTransientOffline {
		limit = transientOfflineQueueTimeout
	}
	if base > limit {
		return limit
	}
	return base
}
