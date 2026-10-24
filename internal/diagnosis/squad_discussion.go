package diagnosis

import (
	"errors"
	"strings"
	"time"

	"dist-log-analyzer/internal/model"
)

func squadMessage(j *model.DiagnosisJob, from, to, thread, agent, author, kind, body string, now time.Time) {
	if len(j.Messages) >= 512 {
		return
	}
	appendMessage(j, model.DiagnosisMessage{FromIssueID: from, ToIssueID: to, ThreadID: thread, AgentID: agent, Author: author, Kind: kind, Body: boundedText(body, 4000)}, now)
}

// Discussion never dispatches work or reopens a delivered task. Actor identity
// comes from the authenticated administrator or active execution lease.
func PostSquadDiscussion(j *model.DiagnosisJob, author, issueID, content string, now time.Time) error {
	content = strings.TrimSpace(content)
	if j.Kind != "squad" || content == "" || len(content) > 4000 || len(j.Messages) >= 256 {
		return errors.New("小队讨论不能为空、超过 4000 字节或超过讨论条数限制")
	}
	if issueID == "" {
		issueID = j.Issues[0].ID
	}
	if Issue(j, issueID) == nil {
		return errors.New("讨论引用的阶段不存在")
	}
	if j.Issues[0].Status == "in_progress" || j.Issues[0].Status == "blocked" {
		if len(j.HumanGuidance) >= 100 {
			return errors.New("小队补充说明已达到上限")
		}
		if err := PostHumanGuidance(j, author, issueID, content, now); err != nil {
			return err
		}
	}
	squadMessage(j, issueID, j.Issues[0].ID, issueID, "", author, "comment", content, now)
	return nil
}

func PostSquadAgentMessage(j *model.DiagnosisJob, runID, runtime, content string, now time.Time) error {
	r, err := ActiveRun(j, runID, runtime, now)
	if err != nil {
		return err
	}
	content = strings.TrimSpace(content)
	if j.Kind != "squad" || content == "" || len(content) > 4000 || len(j.Messages) >= 256 {
		return errors.New("invalid squad discussion message or discussion limit reached")
	}
	issue := Issue(j, r.IssueID)
	squadMessage(j, issue.ID, j.Issues[0].ID, issue.ID, issue.AgentID, "", "comment", content, now)
	return nil
}

func squadDiscussionAll(j *model.DiagnosisJob, issue *model.DiagnosisIssue) []model.DiagnosisMessage {
	out := []model.DiagnosisMessage{}
	for _, m := range j.Messages {
		// The leader sees workflow discussion; members see their stage, shared human
		// guidance and prerequisite discussions, just like prerequisite deliverables.
		if issue.Kind == "squad_leader" || m.FromIssueID == issue.ID || m.ToIssueID == issue.ID || m.ThreadID == issue.ID || containsString(issue.Dependencies, m.ThreadID) || (m.Author != "" && m.ThreadID == j.Issues[0].ID) {
			out = append(out, m)
		}
	}
	return out
}

func SquadDiscussion(j *model.DiagnosisJob, issue *model.DiagnosisIssue) []model.DiagnosisMessage {
	out := squadDiscussionAll(j, issue)
	if len(out) > 20 {
		out = out[len(out)-20:]
	}
	result := append([]model.DiagnosisMessage{}, out...)
	for n := range result {
		if len(result[n].Body) > 1000 {
			result[n].Body = boundedText(result[n].Body, 1000) + "… (use read_squad_discussion for full message)"
		}
	}
	return result
}

func ReadSquadDiscussion(j *model.DiagnosisJob, issue *model.DiagnosisIssue, after int) (CollaborationPage, error) {
	if after < 0 || after > len(j.Messages) {
		return CollaborationPage{}, errors.New("invalid discussion cursor")
	}
	page := CollaborationPage{Messages: []model.DiagnosisMessage{}, NextSequence: after}
	for _, m := range squadDiscussionAll(j, issue) {
		if m.Sequence <= after {
			continue
		}
		if len(page.Messages) >= 12 {
			page.HasMore = true
			break
		}
		page.Messages = append(page.Messages, m)
		page.NextSequence = m.Sequence
	}
	return page, nil
}
