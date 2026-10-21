package diagnosis

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

type Collaborator struct {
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
		out = append(out, Collaborator{IssueID: i.ID, Component: i.Component, AgentID: a.ID, Name: a.Name, Role: boundedText(a.Instructions, 800), Executor: a.Executor, Status: i.Status})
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
		if depth >= 3 {
			break
		}
	}
	child := model.DiagnosisIssue{ID: ID("issue-"), ParentID: source.ID, SourceIssueID: source.ID, TargetIssueID: targetID,
		Kind: "verification", Title: "交叉验证：" + component, Question: question, Component: component,
		RequestedEvidenceIDs: unique, RequestKey: follow.RequestID, RequestHash: fingerprint, Status: "todo", Phase: "queued", QueuedAt: now}
	if target != nil {
		child.Stage, child.AgentID = target.Stage, target.AgentID
	}
	sourceID := source.ID
	source.Dependencies = append(source.Dependencies, child.ID)
	j.Issues = append(j.Issues, child)
	source = Issue(j, sourceID) // append may relocate the slice
	created := Issue(j, child.ID)
	appendMessage(j, model.DiagnosisMessage{ThreadID: child.ID, Kind: "request", FromIssueID: source.ID, ToIssueID: child.ID, AgentID: source.AgentID, Body: question, EvidenceIDs: unique}, now)
	Event(j, child.ID, "verification.created", question)
	if target == nil {
		markUnverified(j, created, "verification_target_unmatched", "互证目标不属于当前业务流，无法获得授权日志范围；需要管理员补充组件与专家配置", now)
	} else if source.Attempts >= 3 || depth >= 3 {
		markUnverified(j, created, "verification_rounds_exhausted", "互证续跑轮次或嵌套深度已达上限，需要人工验证", now)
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
	appendMessage(j, model.DiagnosisMessage{ThreadID: i.ID, Kind: kind, FromIssueID: i.ID, ToIssueID: i.SourceIssueID, AgentID: i.AgentID, Body: boundedText(body, 4000), Verdict: verdict, EvidenceIDs: ids}, now)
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
