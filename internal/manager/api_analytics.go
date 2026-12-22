package manager

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

const (
	// Default estimated cost rates in USD per 1M tokens (clearly flagged as estimated).
	defaultPromptCostPer1M     = 3.0
	defaultCompletionCostPer1M = 15.0
)

type analyticsSummary struct {
	TotalJobs        int     `json:"total_jobs"`
	DoneJobs         int     `json:"done_jobs"`
	FailedJobs       int     `json:"failed_jobs"`
	BlockedJobs      int     `json:"blocked_jobs"`
	RunningJobs      int     `json:"running_jobs"`
	CancelledJobs    int     `json:"cancelled_jobs"`
	SuccessRate      float64 `json:"success_rate"`
	TotalRuns        int     `json:"total_runs"`
	CompletedRuns    int     `json:"completed_runs"`
	FailedRuns       int     `json:"failed_runs"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	AvgJobDurationMs int64   `json:"avg_job_duration_ms"`
	P95JobDurationMs int64   `json:"p95_job_duration_ms"`
	AvgRunDurationMs int64   `json:"avg_run_duration_ms"`
	ManualJobs       int     `json:"manual_jobs"`
	AutopilotJobs    int     `json:"autopilot_jobs"`
	EstimatedCostUSD float64 `json:"estimated_cost_usd"`
	CostBasis        string  `json:"cost_basis"`
}

type schedulingQueueItem struct {
	JobID      string `json:"job_id"`
	JobTitle   string `json:"job_title"`
	IssueID    string `json:"issue_id"`
	IssueTitle string `json:"issue_title"`
	AgentID    string `json:"agent_id"`
	AgentName  string `json:"agent_name"`
	RuntimeID  string `json:"runtime_id,omitempty"`
	WaitMs     int64  `json:"wait_ms"`
	Reason     string `json:"reason"`
}

type schedulingAnalytics struct {
	LiveQueueDepth      int                   `json:"live_queue_depth"`
	QueueDepthByAgent   map[string]int        `json:"queue_depth_by_agent"`
	QueueDepthByRuntime map[string]int        `json:"queue_depth_by_runtime"`
	QueueWaitAvgMs      int64                 `json:"queue_wait_avg_ms"`
	QueueWaitP50Ms      int64                 `json:"queue_wait_p50_ms"`
	QueueWaitP95Ms      int64                 `json:"queue_wait_p95_ms"`
	LeaseExpirations    int                   `json:"lease_expirations"`
	BarrierWaitAvgMs    int64                 `json:"barrier_wait_avg_ms"`
	BarrierWaitP95Ms    int64                 `json:"barrier_wait_p95_ms"`
	SessionResumedRuns  int                   `json:"session_resumed_runs"`
	QueuedItems         []schedulingQueueItem `json:"queued_items,omitempty"`
}

func percentileMs(sorted []int64, p float64) int64 {
	if len(sorted) == 0 {
		return 0
	}
	idx := int(math.Ceil(p*float64(len(sorted)))) - 1
	if idx < 0 {
		idx = 0
	}
	if idx >= len(sorted) {
		idx = len(sorted) - 1
	}
	return sorted[idx]
}

type analyticsBucket struct {
	Key              string  `json:"key"`
	Label            string  `json:"label"`
	Jobs             int     `json:"jobs"`
	Runs             int     `json:"runs"`
	FailedRuns       int     `json:"failed_runs"`
	PromptTokens     int64   `json:"prompt_tokens"`
	CompletionTokens int64   `json:"completion_tokens"`
	TotalTokens      int64   `json:"total_tokens"`
	AvgDurationMs    int64   `json:"avg_duration_ms"`
	EstimatedCostUSD float64 `json:"estimated_cost_usd"`
	totalDurationMs  int64
	durationCount    int
}

type analyticsDailyPoint struct {
	Date             string  `json:"date"`
	Jobs             int     `json:"jobs"`
	Done             int     `json:"done"`
	Failed           int     `json:"failed"`
	Runs             int     `json:"runs"`
	TotalTokens      int64   `json:"total_tokens"`
	EstimatedCostUSD float64 `json:"estimated_cost_usd"`
	promptTokens     int64
	completionTokens int64
}

func estimateTokenCostUSD(promptTokens, completionTokens int64) float64 {
	cost := (float64(promptTokens)/1_000_000.0)*defaultPromptCostPer1M +
		(float64(completionTokens)/1_000_000.0)*defaultCompletionCostPer1M
	return math.Round(cost*10000) / 10000
}

func parseAnalyticsRange(r string) (string, int) {
	switch strings.ToLower(strings.TrimSpace(r)) {
	case "1d":
		return "1d", 1
	case "7d":
		return "7d", 7
	case "90d":
		return "90d", 90
	case "365d":
		return "365d", 365
	default:
		return "30d", 30
	}
}

func (s *Server) handleAnalytics(w http.ResponseWriter, r *http.Request, u *model.User) {
	if r.Method != http.MethodGet {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	rangeKey, rangeDays := parseAnalyticsRange(r.URL.Query().Get("range"))
	scope := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("scope")))
	if scope == "" {
		scope = "all"
	}
	squadFilter := strings.TrimSpace(r.URL.Query().Get("squad_id"))
	agentFilter := strings.TrimSpace(r.URL.Query().Get("agent_id"))
	triggerFilter := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("trigger")))
	if triggerFilter == "" {
		triggerFilter = "all"
	}
	format := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("format")))

	now := time.Now().UTC()
	since := now.Add(-time.Duration(rangeDays) * 24 * time.Hour)

	jobs, err := s.store.ListDiagnoses()
	if err != nil {
		diagnosisError(w, err)
		return
	}
	cfg, _ := s.store.GetDiagnosisConfig()
	agentCapByID := make(map[string]int, len(cfg.Agents))
	for _, ag := range cfg.Agents {
		if ag.ID != "" {
			agentCapByID[ag.ID] = ag.MaxConcurrentRuns
		}
	}
	globalAgentRunning := make(map[string]int)
	globalSquadActiveJobs := make(map[string]int)
	globalAutopilotActive := 0
	for i := range jobs {
		j := &jobs[i]
		if len(j.Issues) == 0 || j.Issues[0].Status != "in_progress" {
			continue
		}
		if j.AutopilotID != "" {
			globalAutopilotActive++
		}
		if j.Squad != nil && j.Squad.ID != "" {
			globalSquadActiveJobs[j.Squad.ID]++
		}
		issAgent := make(map[string]string, len(j.Issues))
		for _, iss := range j.Issues {
			issAgent[iss.ID] = iss.AgentID
		}
		for _, run := range j.Runs {
			if run.Status == "running" && run.LeaseUntil.After(now) {
				if aid := issAgent[run.IssueID]; aid != "" {
					globalAgentRunning[aid]++
				}
			}
		}
	}
	maxAutopilotCap := cfg.GetMaxConcurrentAutopilotRuns()

	summary := analyticsSummary{CostBasis: "estimated"}
	sched := schedulingAnalytics{
		QueueDepthByAgent:   make(map[string]int),
		QueueDepthByRuntime: make(map[string]int),
	}
	var queueWaits []int64
	var queueWaitSum int64
	var barrierWaits []int64
	var barrierWaitSum int64
	dailyMap := make(map[string]*analyticsDailyPoint)
	agentMap := make(map[string]*analyticsBucket)
	squadMap := make(map[string]*analyticsBucket)
	runtimeMap := make(map[string]*analyticsBucket)
	triggerMap := make(map[string]*analyticsBucket)
	var jobDurations []int64
	var totalJobDurMs int64
	var totalRunDurMs int64
	var runDurCount int

	ensureBucket := func(m map[string]*analyticsBucket, key, label string) *analyticsBucket {
		if key == "" {
			key = "unknown"
		}
		if label == "" {
			label = key
		}
		b, ok := m[key]
		if !ok {
			b = &analyticsBucket{Key: key, Label: label}
			m[key] = b
		}
		return b
	}
	ensureDaily := func(ts time.Time) *analyticsDailyPoint {
		day := ts.UTC().Format("2006-01-02")
		p, ok := dailyMap[day]
		if !ok {
			p = &analyticsDailyPoint{Date: day}
			dailyMap[day] = p
		}
		return p
	}

	for i := range jobs {
		j := &jobs[i]
		if !s.canViewDiagnosis(u, j) {
			continue
		}
		if !j.CreatedAt.IsZero() && j.CreatedAt.Before(since) {
			continue
		}
		jobScope := j.Kind
		if jobScope == "" {
			jobScope = "diagnosis"
		}
		if scope != "all" && jobScope != scope {
			continue
		}
		if squadFilter != "" && (j.Squad == nil || j.Squad.ID != squadFilter) {
			continue
		}
		triggerKey := "manual"
		triggerLabel := "手动发起"
		if j.AutopilotID != "" {
			triggerKey = "autopilot"
			if j.TriggerSource == "cron" {
				triggerLabel = "自动巡检 (Cron)"
			} else if j.TriggerSource == "webhook" {
				triggerLabel = "自动巡检 (Webhook)"
			} else {
				triggerLabel = "自动巡检"
			}
		}
		if triggerFilter != "all" && triggerKey != triggerFilter {
			continue
		}

		// Build issue -> agent map and agent name map for this job.
		issueAgent := make(map[string]string, len(j.Issues))
		for _, iss := range j.Issues {
			issueAgent[iss.ID] = iss.AgentID
		}
		agentNames := make(map[string]string, len(j.Config.Agents))
		for _, ag := range j.Config.Agents {
			if ag.ID != "" && ag.Name != "" {
				agentNames[ag.ID] = ag.Name
			}
		}
		if agentFilter != "" {
			matched := j.DirectAgentID == agentFilter
			if !matched {
				for _, iss := range j.Issues {
					if iss.AgentID == agentFilter {
						matched = true
						break
					}
				}
			}
			if !matched {
				continue
			}
		}

		summary.TotalJobs++
		if j.AutopilotID != "" {
			summary.AutopilotJobs++
		} else {
			summary.ManualJobs++
		}
		rootStatus := ""
		if len(j.Issues) > 0 {
			rootStatus = j.Issues[0].Status
		}
		daily := ensureDaily(j.CreatedAt)
		daily.Jobs++
		switch rootStatus {
		case "done":
			summary.DoneJobs++
			daily.Done++
		case "failed":
			summary.FailedJobs++
			daily.Failed++
		case "blocked":
			summary.BlockedJobs++
		case "in_progress", "todo":
			summary.RunningJobs++
		case "cancelled":
			summary.CancelledJobs++
		}

		durMs := j.ComputeDurationMs()
		if durMs > 0 && (rootStatus == "done" || rootStatus == "failed" || rootStatus == "cancelled" || rootStatus == "blocked") {
			jobDurations = append(jobDurations, durMs)
			totalJobDurMs += durMs
		}

		var jobPrompt, jobCompletion, jobTotal int64
		var jobRuns, jobFailedRuns int

		// Compute live queue depth and squad wave barrier wait times.
		issueParent := make(map[string]string, len(j.Issues))
		activeMembersInJob := 0
		if rootStatus == "in_progress" && j.Squad != nil && j.Squad.MaxConcurrentMembers > 0 {
			for _, run := range j.Runs {
				if run.Status == "running" && run.LeaseUntil.After(now) {
					activeMembersInJob++
				}
			}
		}
		for _, iss := range j.Issues {
			issueParent[iss.ID] = iss.ParentID
			if rootStatus == "in_progress" && iss.Kind != "root" && iss.Status == "todo" {
				sched.LiveQueueDepth++
				if iss.AgentID != "" {
					sched.QueueDepthByAgent[iss.AgentID]++
				}
				if iss.LastRuntimeID != "" {
					sched.QueueDepthByRuntime[iss.LastRuntimeID]++
				}
				qTime := iss.QueuedAt
				if qTime.IsZero() {
					qTime = j.CreatedAt
				}
				var waitMs int64
				if !qTime.IsZero() && now.After(qTime) {
					waitMs = now.Sub(qTime).Milliseconds()
				}
				agCap := agentCapByID[iss.AgentID]
				if agCap <= 0 {
					for _, ag := range j.Config.Agents {
						if ag.ID == iss.AgentID && ag.MaxConcurrentRuns > 0 {
							agCap = ag.MaxConcurrentRuns
							break
						}
					}
				}
				reason := "waiting_claim"
				if agCap > 0 && globalAgentRunning[iss.AgentID] >= agCap {
					reason = "agent_cap"
				} else if j.Squad != nil && j.Squad.MaxConcurrentJobs > 0 && globalSquadActiveJobs[j.Squad.ID] >= j.Squad.MaxConcurrentJobs {
					reason = "squad_cap"
				} else if j.Squad != nil && j.Squad.MaxConcurrentMembers > 0 && activeMembersInJob >= j.Squad.MaxConcurrentMembers {
					reason = "squad_cap"
				} else if j.AutopilotID != "" && globalAutopilotActive >= maxAutopilotCap {
					reason = "autopilot_cap"
				}
				agLabel := agentNames[iss.AgentID]
				if agLabel == "" {
					agLabel = iss.AgentID
				}
				sched.QueuedItems = append(sched.QueuedItems, schedulingQueueItem{
					JobID:      j.ID,
					JobTitle:   j.Symptom,
					IssueID:    iss.ID,
					IssueTitle: iss.Title,
					AgentID:    iss.AgentID,
					AgentName:  agLabel,
					RuntimeID:  iss.LastRuntimeID,
					WaitMs:     waitMs,
					Reason:     reason,
				})
			}
		}
		seenIssueSessions := make(map[string]string)
		waveMin := make(map[string]time.Time)
		waveMax := make(map[string]time.Time)
		waveCount := make(map[string]int)

		for _, run := range j.Runs {
			agID := issueAgent[run.IssueID]
			if agentFilter != "" && agID != agentFilter {
				continue
			}
			if run.QueueWaitMs > 0 {
				queueWaits = append(queueWaits, run.QueueWaitMs)
				queueWaitSum += run.QueueWaitMs
			}
			if run.Status == "timed_out" {
				sched.LeaseExpirations++
			}
			if run.ExecutorSessionID != "" {
				if prev, ok := seenIssueSessions[run.IssueID]; ok && prev == run.ExecutorSessionID {
					sched.SessionResumedRuns++
				} else {
					seenIssueSessions[run.IssueID] = run.ExecutorSessionID
				}
			}
			if j.Kind == "squad" && !run.CompletedAt.IsZero() && (run.Status == "succeeded" || run.Status == "failed") {
				if pid := issueParent[run.IssueID]; pid != "" {
					waveCount[pid]++
					if cur, ok := waveMin[pid]; !ok || run.CompletedAt.Before(cur) {
						waveMin[pid] = run.CompletedAt
					}
					if cur, ok := waveMax[pid]; !ok || run.CompletedAt.After(cur) {
						waveMax[pid] = run.CompletedAt
					}
				}
			}
			pt := int64(run.Usage.PromptTokens)
			ct := int64(run.Usage.CompletionTokens)
			tt := int64(run.Usage.TotalTokens)
			if tt == 0 && (pt > 0 || ct > 0) {
				tt = pt + ct
			}
			summary.TotalRuns++
			jobRuns++
			daily.Runs++
			if run.Status == "succeeded" {
				summary.CompletedRuns++
			} else if run.Status == "failed" {
				summary.FailedRuns++
				jobFailedRuns++
			}
			summary.PromptTokens += pt
			summary.CompletionTokens += ct
			summary.TotalTokens += tt
			jobPrompt += pt
			jobCompletion += ct
			jobTotal += tt
			daily.promptTokens += pt
			daily.completionTokens += ct
			daily.TotalTokens += tt

			var runDur int64
			if !run.CompletedAt.IsZero() && !run.StartedAt.IsZero() && run.CompletedAt.After(run.StartedAt) {
				runDur = run.CompletedAt.Sub(run.StartedAt).Milliseconds()
				totalRunDurMs += runDur
				runDurCount++
			}

			agLabel := agentNames[agID]
			if agLabel == "" {
				agLabel = agID
			}
			ab := ensureBucket(agentMap, agID, agLabel)
			ab.Runs++
			if run.Status == "failed" {
				ab.FailedRuns++
			}
			ab.PromptTokens += pt
			ab.CompletionTokens += ct
			ab.TotalTokens += tt
			if runDur > 0 {
				ab.totalDurationMs += runDur
				ab.durationCount++
			}

			rtID := run.RuntimeID
			if rtID == "" {
				rtID = "builtin"
			}
			rb := ensureBucket(runtimeMap, rtID, rtID)
			rb.Runs++
			if run.Status == "failed" {
				rb.FailedRuns++
			}
			rb.PromptTokens += pt
			rb.CompletionTokens += ct
			rb.TotalTokens += tt
			if runDur > 0 {
				rb.totalDurationMs += runDur
				rb.durationCount++
			}
		}

		// Record job counts in breakdown buckets.
		tb := ensureBucket(triggerMap, triggerKey, triggerLabel)
		tb.Jobs++
		tb.Runs += jobRuns
		tb.FailedRuns += jobFailedRuns
		tb.PromptTokens += jobPrompt
		tb.CompletionTokens += jobCompletion
		tb.TotalTokens += jobTotal
		if durMs > 0 {
			tb.totalDurationMs += durMs
			tb.durationCount++
		}

		if j.Squad != nil && j.Squad.ID != "" {
			sb := ensureBucket(squadMap, j.Squad.ID, j.Squad.Name)
			sb.Jobs++
			sb.Runs += jobRuns
			sb.FailedRuns += jobFailedRuns
			sb.PromptTokens += jobPrompt
			sb.CompletionTokens += jobCompletion
			sb.TotalTokens += jobTotal
			if durMs > 0 {
				sb.totalDurationMs += durMs
				sb.durationCount++
			}
		} else if j.IsSolo() && j.DirectAgentID != "" {
			agLabel := agentNames[j.DirectAgentID]
			if agLabel == "" {
				agLabel = j.DirectAgentID
			}
			ab := ensureBucket(agentMap, j.DirectAgentID, agLabel)
			ab.Jobs++
		}
		daily.EstimatedCostUSD = estimateTokenCostUSD(
			daily.promptTokens, daily.completionTokens,
		)
		for pid, cnt := range waveCount {
			if cnt >= 2 {
				waitMs := waveMax[pid].Sub(waveMin[pid]).Milliseconds()
				if waitMs > 0 {
					barrierWaits = append(barrierWaits, waitMs)
					barrierWaitSum += waitMs
				}
			}
		}
	}

	if len(sched.QueuedItems) > 0 {
		sort.Slice(sched.QueuedItems, func(i, j int) bool {
			if sched.QueuedItems[i].WaitMs != sched.QueuedItems[j].WaitMs {
				return sched.QueuedItems[i].WaitMs > sched.QueuedItems[j].WaitMs
			}
			return sched.QueuedItems[i].IssueID < sched.QueuedItems[j].IssueID
		})
		if len(sched.QueuedItems) > 50 {
			sched.QueuedItems = sched.QueuedItems[:50]
		}
	}
	if len(queueWaits) > 0 {
		sort.Slice(queueWaits, func(i, j int) bool { return queueWaits[i] < queueWaits[j] })
		sched.QueueWaitAvgMs = queueWaitSum / int64(len(queueWaits))
		sched.QueueWaitP50Ms = percentileMs(queueWaits, 0.50)
		sched.QueueWaitP95Ms = percentileMs(queueWaits, 0.95)
	}
	if len(barrierWaits) > 0 {
		sort.Slice(barrierWaits, func(i, j int) bool { return barrierWaits[i] < barrierWaits[j] })
		sched.BarrierWaitAvgMs = barrierWaitSum / int64(len(barrierWaits))
		sched.BarrierWaitP95Ms = percentileMs(barrierWaits, 0.95)
	}

	terminalCount := summary.DoneJobs + summary.FailedJobs
	if terminalCount > 0 {
		summary.SuccessRate = math.Round((float64(summary.DoneJobs)/float64(terminalCount))*1000) / 10
	}
	if len(jobDurations) > 0 {
		sort.Slice(jobDurations, func(i, j int) bool { return jobDurations[i] < jobDurations[j] })
		summary.AvgJobDurationMs = totalJobDurMs / int64(len(jobDurations))
		p95Idx := int(math.Ceil(0.95*float64(len(jobDurations)))) - 1
		if p95Idx < 0 {
			p95Idx = 0
		}
		if p95Idx >= len(jobDurations) {
			p95Idx = len(jobDurations) - 1
		}
		summary.P95JobDurationMs = jobDurations[p95Idx]
	}
	if runDurCount > 0 {
		summary.AvgRunDurationMs = totalRunDurMs / int64(runDurCount)
	}
	summary.EstimatedCostUSD = estimateTokenCostUSD(summary.PromptTokens, summary.CompletionTokens)

	finalizeBuckets := func(m map[string]*analyticsBucket) []analyticsBucket {
		out := make([]analyticsBucket, 0, len(m))
		for _, b := range m {
			if b.durationCount > 0 {
				b.AvgDurationMs = b.totalDurationMs / int64(b.durationCount)
			}
			b.EstimatedCostUSD = estimateTokenCostUSD(b.PromptTokens, b.CompletionTokens)
			out = append(out, *b)
		}
		sort.Slice(out, func(i, j int) bool {
			if out[i].TotalTokens != out[j].TotalTokens {
				return out[i].TotalTokens > out[j].TotalTokens
			}
			return out[i].Runs > out[j].Runs
		})
		return out
	}

	byAgent := finalizeBuckets(agentMap)
	bySquad := finalizeBuckets(squadMap)
	byRuntime := finalizeBuckets(runtimeMap)
	byTrigger := finalizeBuckets(triggerMap)

	dailySeries := make([]analyticsDailyPoint, 0, len(dailyMap))
	for _, p := range dailyMap {
		dailySeries = append(dailySeries, *p)
	}
	sort.Slice(dailySeries, func(i, j int) bool { return dailySeries[i].Date < dailySeries[j].Date })

	if format == "csv" {
		var buf bytes.Buffer
		cw := csv.NewWriter(&buf)
		_ = cw.Write([]string{"section", "key", "label", "jobs", "runs", "failed_runs", "prompt_tokens", "completion_tokens", "total_tokens", "avg_duration_ms", "estimated_cost_usd"})
		_ = cw.Write([]string{
			"summary", "total", "汇总 (" + rangeKey + ")",
			strconv.Itoa(summary.TotalJobs),
			strconv.Itoa(summary.TotalRuns),
			strconv.Itoa(summary.FailedRuns),
			strconv.FormatInt(summary.PromptTokens, 10),
			strconv.FormatInt(summary.CompletionTokens, 10),
			strconv.FormatInt(summary.TotalTokens, 10),
			strconv.FormatInt(summary.AvgJobDurationMs, 10),
			fmt.Sprintf("%.4f", summary.EstimatedCostUSD),
		})
		for _, b := range byAgent {
			_ = cw.Write([]string{
				"agent", b.Key, b.Label,
				strconv.Itoa(b.Jobs),
				strconv.Itoa(b.Runs),
				strconv.Itoa(b.FailedRuns),
				strconv.FormatInt(b.PromptTokens, 10),
				strconv.FormatInt(b.CompletionTokens, 10),
				strconv.FormatInt(b.TotalTokens, 10),
				strconv.FormatInt(b.AvgDurationMs, 10),
				fmt.Sprintf("%.4f", b.EstimatedCostUSD),
			})
		}
		for _, b := range bySquad {
			_ = cw.Write([]string{
				"squad", b.Key, b.Label,
				strconv.Itoa(b.Jobs),
				strconv.Itoa(b.Runs),
				strconv.Itoa(b.FailedRuns),
				strconv.FormatInt(b.PromptTokens, 10),
				strconv.FormatInt(b.CompletionTokens, 10),
				strconv.FormatInt(b.TotalTokens, 10),
				strconv.FormatInt(b.AvgDurationMs, 10),
				fmt.Sprintf("%.4f", b.EstimatedCostUSD),
			})
		}
		cw.Flush()
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="ai-usage-analytics-%s.csv"`, rangeKey))
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(buf.Bytes())
		return
	}

	diagnosisJSON(w, http.StatusOK, map[string]interface{}{
		"range":        rangeKey,
		"scope":        scope,
		"generated_at": now,
		"pricing_note": "估算成本基于默认单价（输入 $3.0/1M，输出 $15.0/1M tokens），仅供参考",
		"summary":      summary,
		"scheduling":   sched,
		"daily_series": dailySeries,
		"by_agent":     byAgent,
		"by_squad":     bySquad,
		"by_runtime":   byRuntime,
		"by_trigger":   byTrigger,
	})
}
