package manager

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

type chatActiveUploadEntry struct {
	Token     string
	ActionID  string
	Kind      string // "bridge_action" | "http_upload"
	Owner     string
	StartedAt time.Time
	ExpiresAt time.Time
}

func chatGroupSlotKey(channel, groupID string) string {
	ch := strings.ToLower(strings.TrimSpace(channel))
	if ch == "" {
		ch = "internal"
	}
	return ch + ":" + strings.TrimSpace(groupID)
}

func isActiveGroupDiagnosisStatus(status string) bool {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "todo", "in_progress", "blocked":
		return true
	default:
		return false
	}
}

func chatUploadSlotTTL(cfg model.ChatGatewayConfig) time.Duration {
	sec := cfg.PipelineUploadTimeoutSec
	if sec <= 0 {
		sec = defaultPipelineUploadTimeoutSec
	}
	if sec < 60 {
		sec = 60
	}
	if sec > 7200 {
		sec = 7200
	}
	return time.Duration(sec) * time.Second
}

func formatShortElapsed(d time.Duration) string {
	if d < 0 {
		d = 0
	}
	sec := int(d.Seconds())
	if sec < 60 {
		return fmt.Sprintf("%d 秒", sec)
	}
	min := sec / 60
	rem := sec % 60
	if min < 60 {
		if rem == 0 {
			return fmt.Sprintf("%d 分钟", min)
		}
		return fmt.Sprintf("%d 分 %d 秒", min, rem)
	}
	hr := min / 60
	minRem := min % 60
	return fmt.Sprintf("%d 小时 %d 分钟", hr, minRem)
}

func (s *Server) pruneExpiredGroupUploadsLocked(key string, now time.Time) []chatActiveUploadEntry {
	if s.chatActiveUploads == nil {
		return nil
	}
	cur := s.chatActiveUploads[key]
	if len(cur) == 0 {
		delete(s.chatActiveUploads, key)
		return nil
	}
	kept := cur[:0]
	for _, e := range cur {
		if e.ExpiresAt.After(now) {
			kept = append(kept, e)
		}
	}
	if len(kept) == 0 {
		delete(s.chatActiveUploads, key)
		return nil
	}
	s.chatActiveUploads[key] = kept
	return kept
}

func (s *Server) activeDiagnosisTasksForGroup(channel, groupID string) []*model.DiagnosisJob {
	if s.store == nil || strings.TrimSpace(groupID) == "" {
		return nil
	}
	ch := strings.TrimSpace(channel)
	gid := strings.TrimSpace(groupID)
	jobs, err := s.store.ListDiagnoses()
	if err != nil {
		return nil
	}
	var active []*model.DiagnosisJob
	for _, j := range jobs {
		if len(j.Issues) == 0 {
			continue
		}
		if strings.TrimSpace(j.ExternalGroupID) != gid {
			continue
		}
		if ch != "" && strings.TrimSpace(j.ExternalChannel) != "" && !strings.EqualFold(strings.TrimSpace(j.ExternalChannel), ch) {
			continue
		}
		if isActiveGroupDiagnosisStatus(j.Issues[0].Status) {
			jobCopy := j
			active = append(active, &jobCopy)
		}
	}
	sort.Slice(active, func(i, j int) bool {
		return active[i].CreatedAt.Before(active[j].CreatedAt)
	})
	return active
}

func formatGroupDiagnosisConflict(job *model.DiagnosisJob, activeCount, limit int) string {
	status := "in_progress"
	title := job.ID
	if len(job.Issues) > 0 {
		if st := strings.TrimSpace(job.Issues[0].Status); st != "" {
			status = st
		}
		if t := strings.TrimSpace(job.Issues[0].Title); t != "" {
			title = t
		}
	}
	elapsed := formatShortElapsed(time.Since(job.CreatedAt))
	owner := firstNonEmpty(strings.TrimSpace(job.Owner), "未知")
	head := fmt.Sprintf("当前群聊已有 %d 个诊断任务进行中（群上限 %d），暂不重复启动：", activeCount, limit)
	tip := fmt.Sprintf("- 可直接引用该任务消息追问或查看进度，或回复“取消任务 %s”后重新发起。", job.ID)
	if strings.EqualFold(status, "blocked") {
		head = fmt.Sprintf("当前群聊已有 %d 个诊断任务等待确认/补充（群上限 %d），暂不重复启动：", activeCount, limit)
		tip = fmt.Sprintf("- 可直接引用该任务消息回复“确认”或“继续”推进诊断，或回复“取消任务 %s”后重新发起。", job.ID)
	}
	return strings.Join([]string{
		head,
		fmt.Sprintf("- 任务：`%s`（%s）", job.ID, truncateChatText(title, 60)),
		fmt.Sprintf("- 发起人：`%s` | 状态：`%s`（已耗时 %s）", owner, status, elapsed),
		tip,
	}, "\n")
}

// checkGroupDiagnosisSlot checks whether the group has capacity for a new diagnosis task.
// Direct chats and unlimited configs (limit == 0) always pass.
func (s *Server) checkGroupDiagnosisSlot(channel, groupID string, cfg model.ChatGatewayConfig) (string, bool) {
	if strings.TrimSpace(groupID) == "" {
		return "", true
	}
	limit := cfg.EffectiveMaxActiveTasksPerGroup()
	if limit <= 0 {
		return "", true
	}
	active := s.activeDiagnosisTasksForGroup(channel, groupID)
	if len(active) < limit {
		return "", true
	}
	return formatGroupDiagnosisConflict(active[0], len(active), limit), false
}

func formatGroupUploadConflict(entry chatActiveUploadEntry, activeCount, limit int) string {
	owner := firstNonEmpty(strings.TrimSpace(entry.Owner), "未知")
	elapsed := formatShortElapsed(time.Since(entry.StartedAt))
	return fmt.Sprintf("当前群聊已有 %d 个日志上传任务进行中（群上限 %d，发起人：`%s`，已开始 %s），请等待当前上传完成后再试，避免重复上传。",
		activeCount, limit, owner, elapsed)
}

// reserveGroupUploadSlot atomically checks and reserves a per-group upload slot.
// For HTTP uploads triggered by a bridge completing a previously reserved bridge_action
// (same actionID, or same owner with no active http_upload yet), it reuses the existing reservation.
func (s *Server) reserveGroupUploadSlot(
	channel, groupID, owner, kind, actionID string,
	cfg model.ChatGatewayConfig,
	isHTTPFollowThrough bool,
) (token string, conflictMsg string, reused bool) {
	if strings.TrimSpace(groupID) == "" {
		return "", "", false
	}
	limit := cfg.EffectiveMaxActiveUploadsPerGroup()
	if limit <= 0 {
		return "", "", false
	}
	key := chatGroupSlotKey(channel, groupID)
	now := time.Now().UTC()
	ttl := chatUploadSlotTTL(cfg)

	s.chatGroupSlotMu.Lock()
	defer s.chatGroupSlotMu.Unlock()

	if s.chatActiveUploads == nil {
		s.chatActiveUploads = make(map[string][]chatActiveUploadEntry)
	}
	entries := s.pruneExpiredGroupUploadsLocked(key, now)

	// Allow bridge HTTP upload to attach to its own reserved bridge_action slot.
	if isHTTPFollowThrough && kind == "http_upload" {
		for i := range entries {
			if entries[i].Kind != "bridge_action" {
				continue
			}
			if (actionID != "" && entries[i].ActionID == actionID) ||
				(actionID == "" && strings.EqualFold(entries[i].Owner, owner)) {
				entries[i].Kind = "http_upload"
				entries[i].ExpiresAt = now.Add(ttl)
				s.chatActiveUploads[key] = entries
				return entries[i].Token, "", true
			}
		}
	}

	if len(entries) >= limit {
		return "", formatGroupUploadConflict(entries[0], len(entries), limit), false
	}

	tok := diagnosis.ID("cupl-")
	entries = append(entries, chatActiveUploadEntry{
		Token:     tok,
		ActionID:  strings.TrimSpace(actionID),
		Kind:      kind,
		Owner:     strings.TrimSpace(owner),
		StartedAt: now,
		ExpiresAt: now.Add(ttl),
	})
	s.chatActiveUploads[key] = entries
	return tok, "", false
}

func (s *Server) releaseGroupUploadSlot(channel, groupID, token string) {
	if strings.TrimSpace(groupID) == "" || strings.TrimSpace(token) == "" {
		return
	}
	key := chatGroupSlotKey(channel, groupID)
	s.chatGroupSlotMu.Lock()
	defer s.chatGroupSlotMu.Unlock()
	if s.chatActiveUploads == nil {
		return
	}
	entries := s.chatActiveUploads[key]
	kept := entries[:0]
	for _, e := range entries {
		if e.Token != token {
			kept = append(kept, e)
		}
	}
	if len(kept) == 0 {
		delete(s.chatActiveUploads, key)
	} else {
		s.chatActiveUploads[key] = kept
	}
}

func (s *Server) releaseGroupUploadActionSlot(channel, groupID, actionID string) {
	if strings.TrimSpace(groupID) == "" || strings.TrimSpace(actionID) == "" {
		return
	}
	key := chatGroupSlotKey(channel, groupID)
	s.chatGroupSlotMu.Lock()
	defer s.chatGroupSlotMu.Unlock()
	if s.chatActiveUploads == nil {
		return
	}
	entries := s.chatActiveUploads[key]
	kept := entries[:0]
	for _, e := range entries {
		if e.ActionID != actionID {
			kept = append(kept, e)
		}
	}
	if len(kept) == 0 {
		delete(s.chatActiveUploads, key)
	} else {
		s.chatActiveUploads[key] = kept
	}
}
