package diagnosis

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

type Collaborator struct {
	Kind      string `json:"kind"`
	CanVerify bool   `json:"can_verify"`
	IssueID   string `json:"issue_id"`
	Component string `json:"component,omitempty"`
	AgentID   string `json:"agent_id"`
	Name      string `json:"name"`
	Role      string `json:"role"`
	Executor  string `json:"executor"`
	Status    string `json:"status"`
}

// The roster describes current assignments, not permission to call an arbitrary
// runtime. Verification always resolves through the job's component bindings.
func Collaborators(j *model.DiagnosisJob) []Collaborator {
	out := []Collaborator{}
	for _, i := range j.Issues {
		if i.Kind != "component" && i.Kind != "synthesis" {
			continue
		}
		a := Agent(j, i.AgentID)
		out = append(out, Collaborator{Kind: i.Kind, CanVerify: i.Kind == "component", IssueID: i.ID, Component: i.Component, AgentID: a.ID, Name: a.Name, Role: boundedText(a.Instructions, 800), Executor: a.Executor, Status: i.Status})
	}
	return out
}

func boundedText(s string, n int) string {
	if len(s) <= n {
		return s
	}
	// Do not split a UTF-8 character in persisted context or UI text.
	return strings.ToValidUTF8(s[:n], "")
}

type CollaborationPage struct {
	Messages        []model.DiagnosisMessage `json:"messages"`
	NextSequence    int                      `json:"next_sequence"`
	HasMore         bool                     `json:"has_more"`
	EarlierMessages bool                     `json:"earlier_messages,omitempty"`
}

// Include requests and replies involving this issue and its children only.
func ReadCollaboration(j *model.DiagnosisJob, issueID string, after int) CollaborationPage {
	p := CollaborationPage{Messages: []model.DiagnosisMessage{}, NextSequence: after}
	for _, m := range j.Messages {
		if m.Sequence <= after || (m.FromIssueID != issueID && m.ToIssueID != issueID) {
			continue
		}
		if len(p.Messages) == 12 {
			p.HasMore = true
			break
		}
		p.Messages = append(p.Messages, m)
		p.NextSequence = m.Sequence
	}
	return p
}

func appendMessage(j *model.DiagnosisJob, m model.DiagnosisMessage, now time.Time) {
	m.Sequence, m.At = len(j.Messages)+1, now.UTC()
	j.Messages = append(j.Messages, m)
	Event(j, m.ThreadID, "collaboration."+m.Kind, m.Body)
}

// RequestVerification is shared by result.followups and the live tool. Call it
// inside the same store transaction as lease validation. Identity is derived
// from the run; all log scope comes from the target component, never the model.
func RequestVerification(j *model.DiagnosisJob, runID, runtime string, follow model.DiagnosisFollowup, now time.Time) (string, error) {
	r, err := ActiveRun(j, runID, runtime, now)
	if err != nil {
		return "", err
	}
	source := Issue(j, r.IssueID)
	if len(follow.RequestID) > 100 {
		return "", errors.New("request_id exceeds limit")
	}
	validation := model.DiagnosisFinding{Summary: "verification", Verdict: "insufficient", Unknowns: []string{"pending verification"}, Memory: "verification", Followups: []model.DiagnosisFollowup{follow}}
	if err := ValidateFinding(j, source, validation); err != nil {
		return "", err
	}
	target := followupTarget(j, follow)
	if target != nil && target.AgentID != "" && source.AgentID != "" {
		sourceAgent := Agent(j, source.AgentID)
		targetAgent := Agent(j, target.AgentID)
		if ok, reason := CanAgentInvokeAgent(sourceAgent, targetAgent, source.Kind == "squad_leader"); !ok {
			msg := fmt.Sprintf("A2A 策略拒绝 %s 调用 %s (%s)", sourceAgent.ID, targetAgent.ID, reason)
			ReportProblem(j, source, "invocation_not_allowed", "warning", msg, now)
			return "", fmt.Errorf("invocation_not_allowed: %s cannot invoke %s (%s)", sourceAgent.ID, targetAgent.ID, reason)
		}
	}
	targetID, component := follow.TargetIssueID, strings.TrimSpace(follow.TargetComponent)
	if target != nil {
		targetID, component = target.ID, target.Component
	}
	ids := append([]string{}, follow.EvidenceIDs...)
	sort.Strings(ids)
	unique := []string{}
	for _, id := range ids {
		if len(unique) == 0 || unique[len(unique)-1] != id {
			unique = append(unique, id)
		}
	}
	question := strings.TrimSpace(follow.Question)
	data, _ := json.Marshal([]any{targetID, component, question, unique})
	hash := sha256.Sum256(data)
	fingerprint := hex.EncodeToString(hash[:])
	// Check keys before content dedup: a matching earlier payload must not hide
	// a conflicting key attached to a later child.
	if follow.RequestID != "" {
		for _, old := range j.Issues {
			if old.SourceIssueID == source.ID && (old.RequestKey == follow.RequestID || containsString(old.RequestAliases, follow.RequestID)) && old.RequestHash != fingerprint {
				return "", ErrConflict
			}
		}
	}
	count := 0
	for n := range j.Issues {
		old := &j.Issues[n]
		if old.Kind != "verification" || old.SourceIssueID != source.ID {
			continue
		}
		count++
		keyMatch := follow.RequestID != "" && (old.RequestKey == follow.RequestID || containsString(old.RequestAliases, follow.RequestID))
		if old.RequestHash == fingerprint {
			if follow.RequestID != "" && !keyMatch {
				if len(old.RequestAliases) >= 16 {
					return "", errors.New("verification retry key budget exhausted")
				}
				old.RequestAliases = append(old.RequestAliases, follow.RequestID)
			}
			return old.ID, nil
		}
	}
	// Bound live tool dispatch as well as completion-based dispatch.
	if count >= 8 || len(j.Issues) >= 64 {
		source.Unverified, source.Error = true, "互证任务预算耗尽，需要人工核查"
		ReportProblem(j, source, "verification_budget_exhausted", "error", source.Error+"；目标："+targetID+component+"；问题："+question, now)
		return "", nil
	}
	depth := 0
	for ancestor := source; ancestor != nil && ancestor.Kind == "verification"; ancestor = Issue(j, ancestor.SourceIssueID) {
		depth++
		if depth >= 5 {
			break
		}
	}
	roundsLimit := j.Config.GetDebateRoundsLimit()
	currentRound := depth + 1
	child := model.DiagnosisIssue{ID: ID("issue-"), ParentID: source.ID, SourceIssueID: source.ID, TargetIssueID: targetID,
		Kind: "verification", Title: "交叉验证：" + component, Question: question, Component: component,
		RequestedEvidenceIDs: unique, RequestKey: follow.RequestID, RequestHash: fingerprint, Status: "todo", Phase: "queued", QueuedAt: now}
	if target != nil {
		child.AgentID = target.AgentID
	}
	sourceID := source.ID
	source.Dependencies = append(source.Dependencies, child.ID)
	j.Issues = append(j.Issues, child)
	source = Issue(j, sourceID) // append may relocate the slice
	created := Issue(j, child.ID)
	appendMessage(j, model.DiagnosisMessage{
		ThreadID:    child.ID,
		Kind:        "request",
		FromIssueID: source.ID,
		ToIssueID:   child.ID,
		AgentID:     source.AgentID,
		Body:        question,
		EvidenceIDs: unique,
		Round:       currentRound,
		Status:      "pending",
	}, now)
	Event(j, child.ID, "verification.created", question)
	if target == nil {
		markUnverified(j, created, "verification_target_unmatched", "互证目标不属于当前业务流，无法获得授权日志范围；需要管理员补充组件与专家配置", now)
	} else if source.Attempts >= 3 || currentRound > roundsLimit {
		markUnverified(j, created, "verification_rounds_exhausted", fmt.Sprintf("互证辩论轮次已达上限（%d 轮），系统强制收敛，需要人工验证", roundsLimit), now)
	} else if created.AgentID == "" && !advanceRoute(j, created, now) {
		markUnverified(j, created, "no_matching_agent", "互证目标没有专用、备用或已授权的通用专家", now)
	}
	return child.ID, nil
}

func publishVerificationReply(j *model.DiagnosisJob, i *model.DiagnosisIssue, now time.Time) {
	if i.Kind != "verification" || i.SourceIssueID == "" || i.Result == nil || (i.Status != "in_review" && i.Status != "done") {
		return
	}
	for _, m := range j.Messages {
		if m.ThreadID == i.ID && m.Kind != "request" {
			return
		}
	}
	kind := "reply"
	if i.Unverified {
		kind = "unavailable"
	}
	ids := []string{}
	for _, c := range append(append([]model.DiagnosisClaim{}, i.Result.Observations...), i.Result.Hypotheses...) {
		for _, id := range append(append([]string{}, c.EvidenceIDs...), c.CounterEvidenceIDs...) {
			if len(ids) < 100 && !containsString(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	body := i.Result.Summary
	verdict := i.Result.Verdict
	if i.Unverified {
		body += "\n" + i.Error
		verdict = "insufficient"
	}
	replyRound := 1
	var parentSeq int
	for _, m := range j.Messages {
		if m.ThreadID == i.ID && m.Kind == "request" {
			replyRound = m.Round
			parentSeq = m.Sequence
			break
		}
	}
	replyStatus := "pending"
	roundsLimit := j.Config.GetDebateRoundsLimit()
	if verdict == "supported" {
		replyStatus = "agreed"
	} else if verdict == "refuted" {
		if replyRound >= roundsLimit {
			replyStatus = "diverged"
		} else {
			replyStatus = "pending"
		}
	}
	appendMessage(j, model.DiagnosisMessage{
		ThreadID:        i.ID,
		Kind:            kind,
		FromIssueID:     i.ID,
		ToIssueID:       i.SourceIssueID,
		AgentID:         i.AgentID,
		Body:            boundedText(body, 4000),
		Verdict:         verdict,
		EvidenceIDs:     ids,
		Round:           replyRound,
		ParentMessageID: parentSeq,
		Status:          replyStatus,
	}, now)
	// Legacy jobs may have left the requester in_review rather than yielding.
	if source := Issue(j, i.SourceIssueID); source != nil && source.Status == "in_review" && source.Attempts < 3 && j.Issues[0].Status == "in_progress" {
		source.Status, source.Phase, source.QueuedAt = "todo", "waiting_verification", time.Time{}
	}
}

func needsVerificationContinuation(j *model.DiagnosisJob, i *model.DiagnosisIssue, r *model.DiagnosisRun) bool {
	for _, id := range i.Dependencies {
		if child := Issue(j, id); child != nil && child.SourceIssueID == i.ID && child.Status != "in_review" && child.Status != "done" {
			return true
		}
	}
	for _, m := range j.Messages {
		if m.ToIssueID == i.ID && m.Kind != "request" && m.Sequence > r.MessageSequence {
			return true
		}
	}
	return false
}

// Never leave descendants running after their requester is abandoned. This
// also fences late replies using the existing ActiveRun contract.
func closeOutstandingVerifications(j *model.DiagnosisJob, sourceID string, now time.Time) {
	for n := range j.Issues {
		child := &j.Issues[n]
		if child.SourceIssueID != sourceID || child.Status == "in_review" || child.Status == "done" || child.Status == "cancelled" {
			continue
		}
		for k := range j.Runs {
			if j.Runs[k].IssueID == child.ID && j.Runs[k].Status == "running" {
				j.Runs[k].Status, j.Runs[k].CompletedAt = "cancelled", now
			}
		}
		markUnverified(j, child, "verification_requester_exhausted", "发起者执行预算耗尽或已降级，本次互证不能继续，需要人工核查", now)
	}
}

// PostHumanGuidance adds non-blocking expert guidance into the job context.
func PostHumanGuidance(j *model.DiagnosisJob, author, issueID, content string, now time.Time) error {
	trimmed := strings.TrimSpace(content)
	if trimmed == "" {
		return errors.New("guidance content cannot be empty")
	}
	if len(trimmed) > 4000 {
		return errors.New("guidance content exceeds 4000 characters")
	}
	guidance := model.DiagnosisHumanGuidance{
		ID:        ID("guide-"),
		Author:    author,
		IssueID:   issueID,
		Content:   trimmed,
		CreatedAt: now.UTC(),
	}
	j.HumanGuidance = append(j.HumanGuidance, guidance)
	Event(j, issueID, "human.guidance", fmt.Sprintf("专家 %s 注入非阻塞建议：%s", author, boundedText(trimmed, 120)))
	return nil
}

// ListSpecialists lists configured specialist agents and runtime availability.
func ListSpecialists(j *model.DiagnosisJob, runtimes []model.DiagnosisRuntime) []SpecialistInfo {
	out := []SpecialistInfo{}
	for _, a := range j.Config.Agents {
		comps := []string{}
		for _, b := range j.Config.Bindings {
			if b.AgentID == a.ID || b.FallbackAgentID == a.ID {
				comps = append(comps, b.Component)
			}
		}
		if j.Config.SREAgentID == a.ID {
			comps = append(comps, "SRE Synthesis")
		}
		if j.Config.GeneralAgentID == a.ID {
			comps = append(comps, "General Fallback")
		}
		sort.Strings(comps)

		available := true
		if a.Executor == "remote" {
			available = false
			for _, r := range runtimes {
				if r.Approved && r.Online {
					if len(a.RuntimeIDs) == 0 {
						available = true
						break
					}
					for _, rid := range a.RuntimeIDs {
						if r.ID == rid {
							available = true
							break
						}
					}
				}
			}
		}

		active := false
		for _, i := range j.Issues {
			if i.AgentID == a.ID && i.Status != "done" && i.Status != "failed" && i.Status != "cancelled" {
				active = true
				break
			}
		}

		exp := a.Instructions
		if len(exp) > 300 {
			exp = boundedText(exp, 300)
		}

		out = append(out, SpecialistInfo{
			AgentID:            a.ID,
			Name:               a.Name,
			Expertise:          exp,
			AssignedComponents: comps,
			Executor:           a.Executor,
			Available:          available,
			ActiveInJob:        active,
		})
	}
	return out
}

type SpecialistInfo struct {
	AgentID            string   `json:"agent_id"`
	Name               string   `json:"name"`
	Expertise          string   `json:"expertise"`
	AssignedComponents []string `json:"assigned_components"`
	Executor           string   `json:"executor"`
	Available          bool     `json:"available"`
	ActiveInJob        bool     `json:"active_in_job"`
}

// PostBlackboardEvent adds a chronological factual event to the incident blackboard with anti-hallucination evidence validation.
func PostBlackboardEvent(j *model.DiagnosisJob, event model.BlackboardEvent, now time.Time) (string, error) {
	summary := strings.TrimSpace(event.Summary)
	if summary == "" {
		return "", errors.New("blackboard event summary is required")
	}
	if len(summary) > 2000 {
		return "", errors.New("blackboard event summary exceeds 2000 characters")
	}
	if len(event.EvidenceIDs) == 0 {
		return "", errors.New("blackboard factual events require at least one registered platform evidence ID; unverified observations must be proposed as hypotheses instead")
	}
	// Verify evidence IDs against real registered platform evidence (anti-hallucination)
	knownEvidence := map[string]bool{}
	for _, e := range j.Evidence {
		knownEvidence[e.ID] = true
	}
	for _, id := range event.EvidenceIDs {
		if !knownEvidence[id] {
			return "", fmt.Errorf("blackboard event references unknown evidence %q", id)
		}
	}
	event.ID = ID("bbev-")
	event.Summary = summary
	if event.EventTime == "" && event.Timestamp != "" {
		event.EventTime = event.Timestamp
	}
	event.Timestamp = event.EventTime // Compatibility alias; unknown stays empty!
	event.RecordedAt = now.UTC()
	event.CreatedAt = now.UTC()
	j.Blackboard.Events = append(j.Blackboard.Events, event)
	timeLabel := event.EventTime
	if timeLabel == "" {
		timeLabel = "unknown-time"
	}
	Event(j, "", "blackboard.event", fmt.Sprintf("[%s] %s: %s", timeLabel, event.Source, boundedText(summary, 120)))
	return event.ID, nil
}

// PostBlackboardHypothesis posts or updates a hypothesis in the real-time hypothesis tree with version conflict checking.
func PostBlackboardHypothesis(j *model.DiagnosisJob, hyp model.BlackboardHypothesis, now time.Time) (string, error) {
	stmt := strings.TrimSpace(hyp.Statement)
	if stmt == "" {
		return "", errors.New("blackboard hypothesis statement is required")
	}
	if len(stmt) > 2000 {
		return "", errors.New("blackboard hypothesis statement exceeds 2000 characters")
	}
	if strings.TrimSpace(hyp.Component) == "" {
		return "", errors.New("blackboard hypothesis component is required")
	}
	if hyp.Confidence < 0.0 || hyp.Confidence > 1.0 {
		return "", errors.New("blackboard hypothesis confidence must be between 0.0 and 1.0")
	}
	switch hyp.Status {
	case "proposed", "verified", "refuted", "insufficient":
	default:
		return "", fmt.Errorf("invalid hypothesis status %q", hyp.Status)
	}
	// Anti-hallucination check: evidence IDs must be real registered platform evidence
	knownEvidence := map[string]bool{}
	for _, e := range j.Evidence {
		knownEvidence[e.ID] = true
	}
	for _, id := range append(append([]string{}, hyp.EvidenceIDs...), hyp.CounterEvidenceIDs...) {
		if !knownEvidence[id] {
			return "", fmt.Errorf("blackboard hypothesis references unknown evidence %q", id)
		}
	}
	if hyp.Status == "verified" {
		if len(hyp.EvidenceIDs) == 0 {
			return "", errors.New("verified hypothesis requires at least one platform evidence ID")
		}
		if len(hyp.CounterEvidenceIDs) > 0 && strings.TrimSpace(hyp.UnexcludedAlternative) == "" {
			return "", errors.New("verified hypothesis with counter-evidence must document unexcluded alternatives or counter-evidence analysis")
		}
		if strings.TrimSpace(hyp.VerifiedBy) == "" {
			hyp.VerifiedBy = hyp.ProposedBy
		}
	}
	if hyp.ParentID != "" {
		parentExists := false
		for _, h := range j.Blackboard.Hypotheses {
			if h.ID == hyp.ParentID {
				parentExists = true
				break
			}
		}
		if !parentExists {
			return "", fmt.Errorf("parent hypothesis %q not found", hyp.ParentID)
		}
	}
	// Update in-place if ID is provided
	if hyp.ID != "" {
		for idx := range j.Blackboard.Hypotheses {
			target := &j.Blackboard.Hypotheses[idx]
			if target.ID == hyp.ID {
				// Optimistic locking version check
				if hyp.Version > 0 && target.Version > 0 && hyp.Version != target.Version {
					return "", fmt.Errorf("hypothesis version conflict: expected version %d, but current version is %d", hyp.Version, target.Version)
				}
				// Record historical version
				hist := model.BlackboardHypothesisVersion{
					Version:               target.Version,
					Statement:             target.Statement,
					Status:                target.Status,
					Confidence:            target.Confidence,
					EvidenceIDs:           append([]string{}, target.EvidenceIDs...),
					CounterEvidenceIDs:    append([]string{}, target.CounterEvidenceIDs...),
					VerifiedBy:            target.VerifiedBy,
					UnexcludedAlternative: target.UnexcludedAlternative,
					UpdatedBy:             hyp.ProposedBy,
					UpdatedAt:             target.UpdatedAt,
				}
				target.History = append(target.History, hist)
				target.Version++
				target.Statement = stmt
				target.Status = hyp.Status
				target.Confidence = hyp.Confidence
				target.EvidenceIDs = hyp.EvidenceIDs
				target.CounterEvidenceIDs = hyp.CounterEvidenceIDs
				if hyp.VerifiedBy != "" {
					target.VerifiedBy = hyp.VerifiedBy
				}
				if hyp.UnexcludedAlternative != "" {
					target.UnexcludedAlternative = hyp.UnexcludedAlternative
				}
				target.UpdatedAt = now.UTC()
				Event(j, "", "blackboard.hypothesis_updated", fmt.Sprintf("假设 %s 状态更新为 %s (v%d)", hyp.ID, hyp.Status, target.Version))
				return hyp.ID, nil
			}
		}
		return "", fmt.Errorf("hypothesis %q not found", hyp.ID)
	}
	hyp.ID = ID("hyp-")
	hyp.Statement = stmt
	hyp.Version = 1
	hyp.CreatedAt = now.UTC()
	hyp.UpdatedAt = now.UTC()
	j.Blackboard.Hypotheses = append(j.Blackboard.Hypotheses, hyp)
	Event(j, "", "blackboard.hypothesis_added", fmt.Sprintf("新假设 [%s] %s (v1): %s", hyp.Component, hyp.Status, boundedText(stmt, 120)))
	return hyp.ID, nil
}

type BlackboardPage struct {
	Events            []model.BlackboardEvent      `json:"events"`
	TotalEvents       int                          `json:"total_events"`
	HasMoreEvents     bool                         `json:"has_more_events"`
	Hypotheses        []model.BlackboardHypothesis `json:"hypotheses"`
	TotalHypotheses   int                          `json:"total_hypotheses"`
	HasMoreHypotheses bool                         `json:"has_more_hypotheses"`
}

// ReadBlackboardPaged reads blackboard events and hypotheses with scope isolation, pagination and cursors.
func ReadBlackboardPaged(j *model.DiagnosisJob, issue *model.DiagnosisIssue, req ToolRequest) BlackboardPage {
	// 1. Filter events: sanitize out-of-scope evidence IDs and omit foreign events with only out-of-scope evidence
	allowedEvIDs := map[string]bool{}
	for _, e := range j.Evidence {
		if IsFileAllowedForIssue(j, issue, e.File) {
			allowedEvIDs[e.ID] = true
		}
	}

	var visibleEvents []model.BlackboardEvent
	sincePassed := req.SinceEventID == ""
	for _, ev := range j.Blackboard.Events {
		if !sincePassed {
			if ev.ID == req.SinceEventID {
				sincePassed = true
			}
			continue
		}
		// Sanitize evidence IDs
		var sanitizedEvIDs []string
		for _, id := range ev.EvidenceIDs {
			if allowedEvIDs[id] {
				sanitizedEvIDs = append(sanitizedEvIDs, id)
			}
		}
		if len(ev.EvidenceIDs) > 0 && len(sanitizedEvIDs) == 0 && issue != nil && issue.Kind == "component" && ev.Source != issue.Component && ev.Source != issue.ID {
			continue // foreign event with only out-of-scope evidence
		}
		cloned := ev
		cloned.EvidenceIDs = sanitizedEvIDs
		visibleEvents = append(visibleEvents, cloned)
	}

	// 2. Filter hypotheses
	var visibleHypotheses []model.BlackboardHypothesis
	for _, hyp := range j.Blackboard.Hypotheses {
		if req.SinceVersion > 0 && hyp.Version <= req.SinceVersion {
			continue
		}
		if req.Component != "" && !strings.EqualFold(hyp.Component, req.Component) {
			continue
		}
		if req.Status != "" && !strings.EqualFold(hyp.Status, req.Status) {
			continue
		}
		cloned := hyp
		var sanitizedEvIDs []string
		for _, id := range hyp.EvidenceIDs {
			if allowedEvIDs[id] {
				sanitizedEvIDs = append(sanitizedEvIDs, id)
			}
		}
		var sanitizedCounterIDs []string
		for _, id := range hyp.CounterEvidenceIDs {
			if allowedEvIDs[id] {
				sanitizedCounterIDs = append(sanitizedCounterIDs, id)
			}
		}
		cloned.EvidenceIDs = sanitizedEvIDs
		cloned.CounterEvidenceIDs = sanitizedCounterIDs
		visibleHypotheses = append(visibleHypotheses, cloned)
	}

	offset := req.Offset
	if offset < 0 {
		offset = 0
	}
	limit := req.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	page := BlackboardPage{
		Events:          []model.BlackboardEvent{},
		TotalEvents:     len(visibleEvents),
		Hypotheses:      []model.BlackboardHypothesis{},
		TotalHypotheses: len(visibleHypotheses),
	}

	if offset < len(visibleEvents) {
		end := offset + limit
		if end >= len(visibleEvents) {
			end = len(visibleEvents)
		} else {
			page.HasMoreEvents = true
		}
		page.Events = visibleEvents[offset:end]
	}

	if offset < len(visibleHypotheses) {
		end := offset + limit
		if end >= len(visibleHypotheses) {
			end = len(visibleHypotheses)
		} else {
			page.HasMoreHypotheses = true
		}
		page.Hypotheses = visibleHypotheses[offset:end]
	}

	return page
}

// SpawnSpecialistInquiry dynamically spawns an inquiry child issue dispatched to a specialist.
func SpawnSpecialistInquiry(j *model.DiagnosisJob, runID, runtime, agentID, component, question string, evidenceIDs []string, now time.Time) (string, error) {
	r, err := ActiveRun(j, runID, runtime, now)
	if err != nil {
		return "", err
	}
	source := Issue(j, r.IssueID)
	// Validate agentID exists in config agents
	agentFound := false
	for _, a := range j.Config.Agents {
		if a.ID == agentID {
			agentFound = true
			break
		}
	}
	if !agentFound {
		return "", fmt.Errorf("specialist agent %q is not registered in configuration", agentID)
	}
	followup := model.DiagnosisFollowup{
		TargetComponent: component,
		Question:        question,
		EvidenceIDs:     evidenceIDs,
	}
	childID, err := RequestVerification(j, runID, runtime, followup, now)
	if err != nil {
		return "", err
	}
	if childID != "" {
		if child := Issue(j, childID); child != nil {
			child.AgentID = agentID
			child.Title = fmt.Sprintf("专员咨询 [%s]：%s", agentID, boundedText(question, 40))
		}
	}
	Event(j, source.ID, "specialist.spawned", fmt.Sprintf("动态调派专员 %s 排查组件 %s: %s", agentID, component, boundedText(question, 80)))
	return childID, nil
}
