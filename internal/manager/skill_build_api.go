package manager

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

const (
	skillBuildProtocolTag       = "skill_build_v1"
	skillBuildMaxActiveSessions = 32
	skillBuildDefaultTimeoutSec = 300
	skillBuildMinTimeoutSec     = 30
	skillBuildMaxTimeoutSec     = 600
	skillBuildMaxStepsBytes     = 8000
	skillBuildMaxLiveBytes      = 64 * 1024
	skillBuildQueueTimeout      = 25 * time.Second
	skillBuildRunTimeoutMargin  = 30 * time.Second
	skillBuildSessionRetention  = 20 * time.Minute
)

// RuntimeSkillBuildStatus represents live progress and final packaging/ingest outcome for the UI.
type RuntimeSkillBuildStatus struct {
	RequestID      string                      `json:"request_id"`
	AgentID        string                      `json:"agent_id"`
	AgentName      string                      `json:"agent_name,omitempty"`
	RuntimeID      string                      `json:"runtime_id"`
	RuntimeName    string                      `json:"runtime_name,omitempty"`
	ExecutorID     string                      `json:"executor_id"`
	Status         string                      `json:"status"` // queued, generating, packaging, uploading, published, blocked_by_security, failed, timeout, canceled
	Stage          string                      `json:"stage,omitempty"`
	Steps          string                      `json:"steps,omitempty"`
	ShareMode      string                      `json:"share_mode,omitempty"`
	RequestedBy    string                      `json:"requested_by,omitempty"`
	LiveOutput     string                      `json:"live_output,omitempty"`
	Summary        string                      `json:"summary,omitempty"`
	Error          string                      `json:"error,omitempty"`
	Files          []model.SkillBuildFileEntry `json:"files,omitempty"`
	ZipBytes       int                         `json:"zip_bytes,omitempty"`
	ZipSHA256      string                      `json:"zip_sha256,omitempty"`
	StaticCheck    *diagnosis.SkillCheckResult `json:"static_check,omitempty"`
	SavedSkill     *model.DiagnosisSkill       `json:"saved_skill,omitempty"`
	DraftSkill     *model.DiagnosisSkill       `json:"draft_skill,omitempty"`
	SharedAgentIDs []string                    `json:"shared_agent_ids,omitempty"`
	GlobalShared   bool                        `json:"global_shared,omitempty"`
	DurationMs     int64                       `json:"duration_ms"`
	CreatedAt      time.Time                   `json:"created_at,omitempty"`
	StartedAt      time.Time                   `json:"started_at,omitempty"`
	CompletedAt    time.Time                   `json:"completed_at,omitempty"`
}

type runtimeSkillBuildSession struct {
	runtimeID     string
	executorID    string
	username      string
	shareMode     string
	shareAgentIDs []string
	request       model.RuntimeSkillBuildRequest
	status        RuntimeSkillBuildStatus
	liveOutput    strings.Builder
	updatedAt     time.Time
}

func isSkillBuildTerminalStatus(status string) bool {
	switch status {
	case "published", "blocked_by_security", "failed", "timeout", "canceled":
		return true
	default:
		return false
	}
}

func runtimeSupportsSkillBuild(rt model.DiagnosisRuntime) bool {
	if rt.HostCapability == nil || len(rt.HostCapability.ProtocolVersions) == 0 {
		return true
	}
	for _, v := range rt.HostCapability.ProtocolVersions {
		if strings.TrimSpace(v) == skillBuildProtocolTag {
			return true
		}
	}
	return false
}

func cloneSkillBuildStatus(st RuntimeSkillBuildStatus) RuntimeSkillBuildStatus {
	cp := st
	if len(st.Files) > 0 {
		cp.Files = append([]model.SkillBuildFileEntry(nil), st.Files...)
	}
	if len(st.SharedAgentIDs) > 0 {
		cp.SharedAgentIDs = append([]string(nil), st.SharedAgentIDs...)
	}
	return cp
}

func (s *Server) snapshotSkillBuildLocked(sess *runtimeSkillBuildSession) RuntimeSkillBuildStatus {
	st := cloneSkillBuildStatus(sess.status)
	if sess.liveOutput.Len() > 0 {
		st.LiveOutput = sess.liveOutput.String()
	}
	if !isSkillBuildTerminalStatus(st.Status) && !st.StartedAt.IsZero() {
		st.DurationMs = time.Since(st.StartedAt).Milliseconds()
	}
	return st
}

func (s *Server) settleExpiredSkillBuildLocked(sess *runtimeSkillBuildSession, now time.Time) {
	if sess == nil || isSkillBuildTerminalStatus(sess.status.Status) {
		return
	}
	if sess.status.Status == "queued" && !sess.request.CreatedAt.IsZero() && now.Sub(sess.request.CreatedAt) > skillBuildQueueTimeout {
		sess.status.Status = "timeout"
		sess.status.Stage = "timeout"
		sess.status.Error = "等待宿主机节点认领 Skill 构建任务超时（节点可能离线、正忙或未升级控制通道）"
		sess.status.CompletedAt = now
		sess.status.DurationMs = now.Sub(sess.request.CreatedAt).Milliseconds()
		sess.updatedAt = now
		return
	}
	if !sess.status.StartedAt.IsZero() {
		timeoutSec := sess.request.TimeoutSec
		if timeoutSec <= 0 {
			timeoutSec = skillBuildDefaultTimeoutSec
		}
		if now.Sub(sess.status.StartedAt) > time.Duration(timeoutSec)*time.Second+skillBuildRunTimeoutMargin {
			sess.status.Status = "timeout"
			sess.status.Stage = "timeout"
			sess.status.Error = fmt.Sprintf("等待执行器生成并上传 Skill 包超时（上限 %ds）", timeoutSec)
			sess.status.CompletedAt = now
			sess.status.DurationMs = now.Sub(sess.status.StartedAt).Milliseconds()
			sess.updatedAt = now
		}
	}
}

func (s *Server) pruneExpiredSkillBuildsLocked(now time.Time) {
	for id, sess := range s.skillBuilds {
		s.settleExpiredSkillBuildLocked(sess, now)
		if isSkillBuildTerminalStatus(sess.status.Status) && now.Sub(sess.updatedAt) > skillBuildSessionRetention {
			delete(s.skillBuilds, id)
		}
	}
}

func (s *Server) hasPendingSkillBuild(runtimeID string) bool {
	if runtimeID == "" {
		return false
	}
	now := time.Now().UTC()
	s.skillBuildMu.Lock()
	defer s.skillBuildMu.Unlock()
	for _, sess := range s.skillBuilds {
		if sess.runtimeID != runtimeID {
			continue
		}
		s.settleExpiredSkillBuildLocked(sess, now)
		if sess.status.Status == "queued" {
			return true
		}
	}
	return false
}

func (s *Server) handleSkillAutoBuild(w http.ResponseWriter, r *http.Request, subParts []string, u *model.User) {
	// POST /api/diagnosis/skills/auto-build
	if len(subParts) == 0 {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		var body struct {
			CreatorAgentID string   `json:"creator_agent_id"`
			Steps          string   `json:"steps"`
			SkillID        string   `json:"skill_id,omitempty"`
			ShareMode      string   `json:"share_mode,omitempty"`
			ShareAgentIDs  []string `json:"share_agent_ids,omitempty"`
			TimeoutSec     int      `json:"timeout_sec,omitempty"`
		}
		if err := diagnosisDecode(w, r, &body); err != nil {
			diagnosisError(w, err)
			return
		}
		steps := strings.TrimSpace(body.Steps)
		if steps == "" || len(steps) > skillBuildMaxStepsBytes {
			http.Error(w, fmt.Sprintf("请填写 1..%d 字节的 Skill 主要步骤描述", skillBuildMaxStepsBytes), http.StatusBadRequest)
			return
		}
		suggestedID := strings.TrimSpace(body.SkillID)
		if suggestedID != "" && !model.IsValidSkillID(suggestedID) {
			http.Error(w, "建议技能 ID 格式非法（仅限小写字母、数字与连字符，1..64 位）", http.StatusBadRequest)
			return
		}
		shareMode, err := normalizeSkillDesignShareMode(body.ShareMode)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		timeoutSec := body.TimeoutSec
		if timeoutSec <= 0 {
			timeoutSec = skillBuildDefaultTimeoutSec
		}
		if timeoutSec < skillBuildMinTimeoutSec || timeoutSec > skillBuildMaxTimeoutSec {
			http.Error(w, fmt.Sprintf("超时时间需在 %d-%d 秒之间", skillBuildMinTimeoutSec, skillBuildMaxTimeoutSec), http.StatusBadRequest)
			return
		}

		cfg, err := s.store.GetDiagnosisConfig()
		if err != nil {
			diagnosisError(w, err)
			return
		}
		creatorAgent, target, code, err := s.resolveRemoteSkillCreator(u, cfg, body.CreatorAgentID)
		if err != nil {
			http.Error(w, err.Error(), code)
			return
		}
		s.diagnosisMu.Lock()
		rt, rtErr := s.store.GetDiagnosisRuntime(target.runtimeID)
		s.diagnosisMu.Unlock()
		if rtErr != nil {
			http.Error(w, "未找到专家绑定的执行环境", http.StatusBadRequest)
			return
		}
		if !runtimeSupportsSkillBuild(rt) {
			http.Error(w, "专家绑定的 agent-cli 版本暂不支持工作区自动打包构建 Skill (skill_build_v1)，请先升级客户端", http.StatusBadRequest)
			return
		}

		now := time.Now().UTC()
		reqID := diagnosis.ID("skbuild-")
		req := model.RuntimeSkillBuildRequest{
			RequestID:         reqID,
			ExecutorID:        target.executorID,
			AgentID:           creatorAgent.ID,
			AgentName:         creatorAgent.Name,
			AgentInstructions: creatorAgent.Instructions,
			AgentKnowledge:    creatorAgent.Knowledge,
			Steps:             steps,
			SuggestedSkillID:  suggestedID,
			ShareMode:         shareMode,
			TimeoutSec:        timeoutSec,
			RequestedBy:       u.Username,
			CreatedAt:         now,
		}
		status := RuntimeSkillBuildStatus{
			RequestID:   reqID,
			AgentID:     creatorAgent.ID,
			AgentName:   creatorAgent.Name,
			RuntimeID:   rt.ID,
			RuntimeName: rt.Name,
			ExecutorID:  target.executorID,
			Status:      "queued",
			Stage:       "queued",
			Steps:       steps,
			ShareMode:   shareMode,
			RequestedBy: u.Username,
			CreatedAt:   now,
		}

		s.skillBuildMu.Lock()
		if s.skillBuilds == nil {
			s.skillBuilds = make(map[string]*runtimeSkillBuildSession)
		}
		s.pruneExpiredSkillBuildsLocked(now)
		activeCount := 0
		for _, sess := range s.skillBuilds {
			if !isSkillBuildTerminalStatus(sess.status.Status) {
				activeCount++
			}
		}
		if activeCount >= skillBuildMaxActiveSessions {
			s.skillBuildMu.Unlock()
			http.Error(w, "当前并发 Skill 自动构建任务过多，请稍后重试", http.StatusTooManyRequests)
			return
		}
		s.skillBuilds[reqID] = &runtimeSkillBuildSession{
			runtimeID:     rt.ID,
			executorID:    target.executorID,
			username:      u.Username,
			shareMode:     shareMode,
			shareAgentIDs: append([]string(nil), body.ShareAgentIDs...),
			request:       req,
			status:        status,
			updatedAt:     now,
		}
		s.skillBuildMu.Unlock()

		s.pushSkillBuild(rt.ID, reqID, target.executorID)
		s.notifyTaskAvailable()

		s.RecordAuditLog(r, u, "diagnosis", "auto_build_skill_start", reqID, "自动生成并打包 Skill", fmt.Sprintf("expert=%s, runtime=%s, executor=%s", creatorAgent.ID, rt.Name, target.executorID), "success", "", 0)
		diagnosisJSON(w, http.StatusOK, map[string]interface{}{
			"request_id": reqID,
			"build":      cloneSkillBuildStatus(status),
		})
		return
	}

	// GET /api/diagnosis/skills/auto-build/:request_id
	if len(subParts) == 1 {
		if r.Method != http.MethodGet {
			w.Header().Set("Allow", http.MethodGet)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		reqID := subParts[0]
		now := time.Now().UTC()
		s.skillBuildMu.Lock()
		sess := s.skillBuilds[reqID]
		if sess == nil {
			s.skillBuildMu.Unlock()
			http.Error(w, "未找到对应的 Skill 自动构建任务", http.StatusNotFound)
			return
		}
		s.settleExpiredSkillBuildLocked(sess, now)
		snap := s.snapshotSkillBuildLocked(sess)
		s.skillBuildMu.Unlock()
		diagnosisJSON(w, http.StatusOK, map[string]interface{}{"build": snap})
		return
	}

	// POST /api/diagnosis/skills/auto-build/:request_id/cancel
	if len(subParts) == 2 && subParts[1] == "cancel" {
		if r.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		reqID := subParts[0]
		now := time.Now().UTC()
		s.skillBuildMu.Lock()
		sess := s.skillBuilds[reqID]
		if sess == nil {
			s.skillBuildMu.Unlock()
			http.Error(w, "未找到对应的 Skill 自动构建任务", http.StatusNotFound)
			return
		}
		var didCancel bool
		var runtimeID, executorID string
		if !isSkillBuildTerminalStatus(sess.status.Status) {
			sess.status.Status = "canceled"
			sess.status.Stage = "canceled"
			sess.status.Error = "构建任务已被用户手动取消"
			sess.status.CompletedAt = now
			if !sess.status.StartedAt.IsZero() {
				sess.status.DurationMs = now.Sub(sess.status.StartedAt).Milliseconds()
			} else {
				sess.status.DurationMs = now.Sub(sess.request.CreatedAt).Milliseconds()
			}
			sess.updatedAt = now
			didCancel = true
			runtimeID = sess.runtimeID
			executorID = sess.executorID
		}
		snap := s.snapshotSkillBuildLocked(sess)
		s.skillBuildMu.Unlock()

		if didCancel {
			s.pushSkillBuildCancel(runtimeID, reqID, executorID)
			s.RecordAuditLog(r, u, "diagnosis", "auto_build_skill_cancel", reqID, "取消 Skill 自动构建", fmt.Sprintf("runtime=%s, executor=%s", runtimeID, executorID), "success", "", 0)
		}
		diagnosisJSON(w, http.StatusOK, map[string]interface{}{"status": snap.Status, "build": snap})
		return
	}

	http.NotFound(w, r)
}

func (s *Server) handleClientSkillBuildClaim(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	now := time.Now().UTC()
	s.skillBuildMu.Lock()
	var chosen *runtimeSkillBuildSession
	for _, sess := range s.skillBuilds {
		if sess.runtimeID != rt.ID {
			continue
		}
		s.settleExpiredSkillBuildLocked(sess, now)
		if sess.status.Status == "queued" {
			if chosen == nil || sess.request.CreatedAt.Before(chosen.request.CreatedAt) {
				chosen = sess
			}
		}
	}
	var req *model.RuntimeSkillBuildRequest
	if chosen != nil {
		chosen.status.Status = "generating"
		chosen.status.Stage = "generating"
		chosen.status.StartedAt = now
		chosen.updatedAt = now
		cp := chosen.request
		req = &cp
	}
	s.skillBuildMu.Unlock()
	diagnosisJSON(w, http.StatusOK, req)
}

func (s *Server) handleClientSkillBuildChunk(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var body struct {
		RequestID string `json:"request_id"`
		Chunk     string `json:"chunk"`
		Stage     string `json:"stage,omitempty"`
	}
	if err := diagnosisDecode(w, r, &body); err != nil {
		diagnosisError(w, err)
		return
	}
	if body.RequestID == "" {
		http.Error(w, "missing request_id", http.StatusBadRequest)
		return
	}
	now := time.Now().UTC()
	s.skillBuildMu.Lock()
	sess := s.skillBuilds[body.RequestID]
	if sess == nil || sess.runtimeID != rt.ID {
		s.skillBuildMu.Unlock()
		http.Error(w, "skill build session not found", http.StatusGone)
		return
	}
	if sess.status.Status == "canceled" {
		s.skillBuildMu.Unlock()
		http.Error(w, "skill build canceled", http.StatusConflict)
		return
	}
	if isSkillBuildTerminalStatus(sess.status.Status) {
		s.skillBuildMu.Unlock()
		http.Error(w, "skill build already finished", http.StatusConflict)
		return
	}
	if body.Stage == "generating" || body.Stage == "packaging" || body.Stage == "uploading" {
		sess.status.Status = body.Stage
		sess.status.Stage = body.Stage
	}
	if body.Chunk != "" {
		remaining := skillBuildMaxLiveBytes - sess.liveOutput.Len()
		if remaining > 0 {
			sess.liveOutput.WriteString(truncateManagerTestUTF8(body.Chunk, remaining))
		}
	}
	sess.updatedAt = now
	s.skillBuildMu.Unlock()
	diagnosisJSON(w, http.StatusOK, map[string]string{"status": "ok"})
}

func (s *Server) handleClientSkillBuildReport(w http.ResponseWriter, r *http.Request, rt model.DiagnosisRuntime) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var report model.RuntimeSkillBuildReport
	if err := diagnosisDecodeLimit(w, r, &report, 4<<20); err != nil {
		diagnosisError(w, err)
		return
	}
	if report.RequestID == "" {
		http.Error(w, "missing request_id", http.StatusBadRequest)
		return
	}
	now := time.Now().UTC()
	if report.CompletedAt.IsZero() {
		report.CompletedAt = now
	}

	s.skillBuildMu.Lock()
	sess := s.skillBuilds[report.RequestID]
	if sess == nil || sess.runtimeID != rt.ID {
		s.skillBuildMu.Unlock()
		http.Error(w, "skill build session not found", http.StatusGone)
		return
	}
	if sess.status.Status == "canceled" {
		// Preserve explicit user cancellation.
		sess.updatedAt = now
		s.skillBuildMu.Unlock()
		diagnosisJSON(w, http.StatusOK, map[string]string{"status": "canceled"})
		return
	}
	if report.LiveOutput != "" {
		sess.liveOutput.Reset()
		sess.liveOutput.WriteString(truncateManagerTestUTF8(report.LiveOutput, skillBuildMaxLiveBytes))
	}
	sess.status.DurationMs = report.DurationMs
	sess.status.CompletedAt = report.CompletedAt
	sess.status.Files = append([]model.SkillBuildFileEntry(nil), report.Files...)
	sess.status.ZipBytes = report.ZipBytes
	sess.status.ZipSHA256 = report.ZipSHA256
	sess.status.Summary = report.Summary
	sess.updatedAt = now

	if report.Status != "packaged" || strings.TrimSpace(report.ZipBase64) == "" {
		st := report.Status
		if st != "timeout" && st != "canceled" {
			st = "failed"
		}
		sess.status.Status = st
		sess.status.Stage = st
		if strings.TrimSpace(report.Error) != "" {
			sess.status.Error = truncateManagerTestUTF8(report.Error, 2000)
		} else {
			sess.status.Error = "执行器未返回有效的 Skill 打包文件"
		}
		s.skillBuildMu.Unlock()
		diagnosisJSON(w, http.StatusOK, map[string]string{"status": st})
		return
	}
	reqCopy := sess.request
	shareMode := sess.shareMode
	shareAgentIDs := append([]string(nil), sess.shareAgentIDs...)
	username := sess.username
	s.skillBuildMu.Unlock()

	zipData, err := base64.StdEncoding.DecodeString(report.ZipBase64)
	if err != nil || len(zipData) == 0 || len(zipData) > maxSkillZipBytes {
		s.finishSkillBuildFailure(report.RequestID, "解析上传的 Skill Zip 包失败或超过 2 MiB 上限")
		diagnosisJSON(w, http.StatusOK, map[string]string{"status": "failed"})
		return
	}
	sk, err := parseSkillZipBytes(zipData, reqCopy.SuggestedSkillID)
	if err != nil {
		s.finishSkillBuildFailure(report.RequestID, "解包 Skill 失败："+err.Error())
		diagnosisJSON(w, http.StatusOK, map[string]string{"status": "failed"})
		return
	}

	hasScripts := false
	for name, content := range sk.Files {
		if strings.HasPrefix(strings.ToLower(name), "scripts/") || strings.HasPrefix(content, "#!") {
			hasScripts = true
			break
		}
	}
	if strings.TrimSpace(sk.Compatibility) == "" {
		if hasScripts {
			sk.Compatibility = "remote"
		} else {
			sk.Compatibility = "all"
		}
	} else {
		sk.Compatibility = model.NormalizeSkillCompatibility(sk.Compatibility)
	}
	if strings.TrimSpace(sk.Status) == "" {
		sk.Status = "published"
	} else {
		sk.Status = model.NormalizeSkillStatus(sk.Status)
	}
	if shareMode == "global" {
		sk.GlobalShared = true
	}

	s.diagnosisMu.Lock()
	defer s.diagnosisMu.Unlock()

	// Auto-rename if a skill with the same ID already exists so auto-build never collides.
	if existing, getErr := s.store.GetDiagnosisSkill(sk.ID); getErr == nil && existing != nil {
		base := sk.ID
		for n := 2; n < 1000; n++ {
			suffix := fmt.Sprintf("-%d", n)
			cand := base
			if len(cand)+len(suffix) > 64 {
				cand = strings.Trim(cand[:64-len(suffix)], "-")
			}
			cand += suffix
			if _, e := s.store.GetDiagnosisSkill(cand); errors.Is(e, store.ErrDiagnosisNotFound) {
				sk.ID = cand
				break
			}
		}
	}

	if err := model.ValidateSingleDiagnosisSkill(sk); err != nil {
		s.finishSkillBuildFailure(report.RequestID, "技能包字段校验失败："+err.Error())
		diagnosisJSON(w, http.StatusOK, map[string]string{"status": "failed"})
		return
	}

	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		s.finishSkillBuildFailure(report.RequestID, "读取诊断配置失败："+err.Error())
		diagnosisJSON(w, http.StatusOK, map[string]string{"status": "failed"})
		return
	}
	agentByID := make(map[string]model.DiagnosisAgent, len(cfg.Agents))
	for _, ag := range cfg.Agents {
		agentByID[ag.ID] = ag
	}
	targetSet := make(map[string]bool)
	switch shareMode {
	case "all":
		for _, ag := range cfg.Agents {
			if isAgentCompatibleWithSkill(sk, ag) {
				targetSet[ag.ID] = true
			}
		}
	case "recommended":
		if ag, ok := agentByID[reqCopy.AgentID]; ok && isAgentCompatibleWithSkill(sk, ag) {
			targetSet[ag.ID] = true
		}
	case "selected":
		for _, id := range shareAgentIDs {
			trimmed := strings.TrimSpace(id)
			if trimmed != "" {
				if _, ok := agentByID[trimmed]; ok {
					targetSet[trimmed] = true
				}
			}
		}
	case "global":
		for _, id := range shareAgentIDs {
			trimmed := strings.TrimSpace(id)
			if trimmed != "" {
				if _, ok := agentByID[trimmed]; ok {
					targetSet[trimmed] = true
				}
			}
		}
	}
	targetAgentIDs := make([]string, 0, len(targetSet))
	for id := range targetSet {
		targetAgentIDs = append(targetAgentIDs, id)
	}
	sort.Strings(targetAgentIDs)
	var previewAgents []model.DiagnosisAgent
	for _, id := range targetAgentIDs {
		previewAgents = append(previewAgents, agentByID[id])
	}

	check := diagnosis.CheckSkillSecurityAndSyntax(sk, previewAgents)
	if !check.Passed {
		s.skillBuildMu.Lock()
		if sess, ok := s.skillBuilds[report.RequestID]; ok {
			sess.status.Status = "blocked_by_security"
			sess.status.Stage = "blocked_by_security"
			sess.status.Error = "自动生成的技能包未通过静态安全检查，已保留文件草稿供人工修订"
			sess.status.StaticCheck = &check
			skCopy := sk
			sess.status.DraftSkill = &skCopy
			sess.updatedAt = now
		}
		s.skillBuildMu.Unlock()
		diagnosisJSON(w, http.StatusOK, map[string]string{"status": "blocked_by_security"})
		return
	}

	sk.Source = &model.SkillSource{
		Kind:       "agent",
		AgentID:    reqCopy.AgentID,
		AgentName:  reqCopy.AgentName,
		RuntimeID:  rt.ID,
		ExecutorID: reqCopy.ExecutorID,
		Path:       sk.ID + ".zip",
		SHA256:     model.ComputeSkillSHA256(sk),
		SyncedAt:   now,
	}
	label := strings.TrimSpace(reqCopy.AgentName)
	if label == "" {
		label = reqCopy.AgentID
	}
	note := fmt.Sprintf("由专家「%s」通过 %s 自动生成并打包上传 (%s.zip)", label, reqCopy.ExecutorID, sk.ID)
	saved, err := s.store.UpsertDiagnosisSkill(sk, username, note)
	if err != nil {
		s.finishSkillBuildFailure(report.RequestID, "入库共享技能失败："+err.Error())
		diagnosisJSON(w, http.StatusOK, map[string]string{"status": "failed"})
		return
	}

	var boundIDs []string
	if len(targetAgentIDs) > 0 {
		if latestCfg, cfgErr := s.store.GetDiagnosisConfig(); cfgErr == nil {
			if err := applySkillAgentBindings(&latestCfg, saved.ID, targetAgentIDs); err == nil {
				if err := s.store.SaveDiagnosisConfig(latestCfg); err == nil {
					boundIDs = targetAgentIDs
				}
			}
		}
	}

	s.skillBuildMu.Lock()
	if sess, ok := s.skillBuilds[report.RequestID]; ok {
		sess.status.Status = "published"
		sess.status.Stage = "published"
		sess.status.StaticCheck = &check
		sess.status.SavedSkill = saved
		sess.status.SharedAgentIDs = boundIDs
		sess.status.GlobalShared = saved.GlobalShared
		sess.status.Summary = fmt.Sprintf("已成功打包 %d 个文件并入库：%s (v%d)", len(saved.Files)+1, saved.ID, saved.Version)
		sess.updatedAt = now
	}
	s.skillBuildMu.Unlock()

	s.RecordAuditLog(r, &model.User{Username: username, Role: model.RoleAdmin, Status: "active"}, "diagnosis", "auto_build_skill", saved.ID, saved.Name, note, "success", "", 0)
	diagnosisJSON(w, http.StatusOK, map[string]interface{}{"status": "published", "skill_id": saved.ID})
}

func (s *Server) finishSkillBuildFailure(requestID, msg string) {
	now := time.Now().UTC()
	s.skillBuildMu.Lock()
	if sess, ok := s.skillBuilds[requestID]; ok && !isSkillBuildTerminalStatus(sess.status.Status) {
		sess.status.Status = "failed"
		sess.status.Stage = "failed"
		sess.status.Error = truncateManagerTestUTF8(msg, 2000)
		sess.status.CompletedAt = now
		sess.updatedAt = now
	}
	s.skillBuildMu.Unlock()
}
