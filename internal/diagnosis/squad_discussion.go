package diagnosis

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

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

func isMentionBoundaryBefore(r rune) bool {
	return unicode.IsSpace(r) || r == '(' || r == '[' || r == '{' || r == ',' || r == ';' || r == ':' || r == '，' || r == '。' || r == '、' || r == '：' || r == '（'
}

func isMentionBoundaryAfter(r rune) bool {
	return unicode.IsSpace(r) || r == ')' || r == ']' || r == '}' || r == ',' || r == ';' || r == ':' || r == '.' || r == '!' || r == '?' || r == '，' || r == '。' || r == '、' || r == '；' || r == '：' || r == '）'
}

func matchesMentionToken(lowerContent, token string) bool {
	token = strings.ToLower(strings.TrimSpace(token))
	if token == "" {
		return false
	}
	needle := "@" + token
	search := lowerContent
	offset := 0
	for {
		idx := strings.Index(search, needle)
		if idx < 0 {
			return false
		}
		absStart := offset + idx
		absEnd := absStart + len(needle)
		beforeOK := absStart == 0
		if !beforeOK {
			runesBefore := []rune(lowerContent[:absStart])
			beforeOK = isMentionBoundaryBefore(runesBefore[len(runesBefore)-1])
		}
		afterOK := absEnd >= len(lowerContent)
		if !afterOK {
			for _, r := range lowerContent[absEnd:] {
				afterOK = isMentionBoundaryAfter(r)
				break
			}
		}
		if beforeOK && afterOK {
			return true
		}
		offset = absStart + len(needle)
		if offset >= len(lowerContent) {
			return false
		}
		search = lowerContent[offset:]
	}
}

// ExtractMentionedAgents resolves @agent_id or @agent_name mentions against members of the job's squad.
// Email-like strings (e.g. user@example.com) are ignored. Returns at most 3 deduplicated agents.
func ExtractMentionedAgents(j *model.DiagnosisJob, content string) []model.DiagnosisAgent {
	if j == nil || j.Squad == nil || strings.TrimSpace(content) == "" {
		return nil
	}
	lower := strings.ToLower(content)
	seen := map[string]bool{}
	var out []model.DiagnosisAgent
	for _, ag := range j.Config.Agents {
		if !containsString(j.Squad.MemberIDs, ag.ID) || seen[ag.ID] {
			continue
		}
		if matchesMentionToken(lower, ag.ID) || (ag.Name != "" && matchesMentionToken(lower, ag.Name)) {
			seen[ag.ID] = true
			out = append(out, ag)
			if len(out) >= 3 {
				break
			}
		}
	}
	return out
}

func spawnMentionInquiry(j *model.DiagnosisJob, author, sourceIssueID, content string, target model.DiagnosisAgent, now time.Time) *model.DiagnosisIssue {
	if j == nil || len(j.Issues) == 0 || j.Issues[0].Status != "in_progress" || len(j.Issues) >= maxSquadIssues {
		return nil
	}
	for idx := range j.Issues {
		s := &j.Issues[idx]
		if s.Phase == "mention_inquiry" && s.AgentID == target.ID && s.Question == content && (s.Status == "todo" || s.Status == "in_progress") {
			return nil
		}
	}
	displayName := strings.TrimSpace(target.Name)
	if displayName == "" {
		displayName = target.ID
	}
	inquiry := model.DiagnosisIssue{
		ID:         ID("issue-"),
		ParentID:   sourceIssueID,
		Kind:       "squad_member",
		Title:      "@提及定向核查 · " + displayName,
		Question:   content,
		AgentID:    target.ID,
		Status:     "todo",
		Phase:      "mention_inquiry",
		QueuedAt:   now,
		InjectedBy: author,
	}
	j.Issues = append(j.Issues, inquiry)
	// Wire mention_inquiry into any waiting leader review barrier so the leader does not close early.
	for idx := range j.Issues {
		s := &j.Issues[idx]
		if s.Kind == "squad_leader" && s.Status == "todo" && s.Phase == "waiting_members" && !containsString(s.Dependencies, inquiry.ID) {
			s.Dependencies = append(s.Dependencies, inquiry.ID)
		}
	}
	Event(j, inquiry.ID, "squad.mention_dispatched", fmt.Sprintf("%s 通过 @%s 触发定向核查", author, target.ID))
	return &j.Issues[len(j.Issues)-1]
}

// PostSquadDiscussionWithMentions posts a discussion comment and, while the job is running,
// spawns lightweight mention_inquiry stages for @mentioned squad members.
func PostSquadDiscussionWithMentions(j *model.DiagnosisJob, author, issueID, content string, now time.Time) ([]model.DiagnosisIssue, error) {
	if err := PostSquadDiscussion(j, author, issueID, content, now); err != nil {
		return nil, err
	}
	if len(j.Issues) == 0 || j.Issues[0].Status != "in_progress" {
		return nil, nil
	}
	srcID := issueID
	if srcID == "" {
		srcID = j.Issues[0].ID
	}
	targets := ExtractMentionedAgents(j, content)
	var spawned []model.DiagnosisIssue
	for _, ag := range targets {
		if iss := spawnMentionInquiry(j, author, srcID, strings.TrimSpace(content), ag, now); iss != nil {
			spawned = append(spawned, *iss)
		}
	}
	return spawned, nil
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
	if len(j.Issues) > 0 && j.Issues[0].Status == "in_progress" && j.Squad != nil {
		caller := Agent(j, issue.AgentID)
		callerIsLeader := issue.Kind == "squad_leader" || issue.AgentID == j.Squad.LeaderAgentID
		for _, target := range ExtractMentionedAgents(j, content) {
			if target.ID == caller.ID {
				continue
			}
			if ok, _ := CanAgentInvokeAgent(caller, target, callerIsLeader); !ok {
				continue
			}
			spawnMentionInquiry(j, caller.ID, issue.ID, content, target, now)
		}
	}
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
