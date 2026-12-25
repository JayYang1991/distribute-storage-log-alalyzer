package manager

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func generateWebhookSecret() (string, error) {
	buf := make([]byte, 24)
	if _, err := rand.Read(buf); err != nil {
		return "", err
	}
	return "apsec_" + hex.EncodeToString(buf), nil
}

type autopilotResponse struct {
	model.Autopilot
	WebhookSecretConfigured bool   `json:"webhook_secret_configured"`
	WebhookPath             string `json:"webhook_path,omitempty"`
}

func maskAutopilot(ap model.Autopilot, includePlainSecret bool) autopilotResponse {
	configured := ap.WebhookSecret != ""
	out := autopilotResponse{
		Autopilot:               ap,
		WebhookSecretConfigured: configured,
		WebhookPath:             "/api/diagnosis/autopilot-webhooks/" + ap.ID,
	}
	if !includePlainSecret {
		out.Autopilot.WebhookSecret = ""
	}
	return out
}

func canManageAutopilot(u *model.User, ap model.Autopilot) bool {
	if u == nil {
		return false
	}
	return u.Role == model.RoleAdmin || u.HasPermission(model.PermDiagnosisManage) || (ap.Owner != "" && u.Username == ap.Owner)
}

func validateAutopilot(ap *model.Autopilot, cfg model.DiagnosisConfig, u *model.User) error {
	ap.Name = strings.TrimSpace(ap.Name)
	ap.Description = strings.TrimSpace(ap.Description)
	ap.TargetKind = strings.ToLower(strings.TrimSpace(ap.TargetKind))
	ap.SquadID = strings.TrimSpace(ap.SquadID)
	ap.AgentID = strings.TrimSpace(ap.AgentID)
	ap.ArchiveMode = strings.ToLower(strings.TrimSpace(ap.ArchiveMode))
	ap.ArchiveID = strings.TrimSpace(ap.ArchiveID)
	ap.TitleTemplate = strings.TrimSpace(ap.TitleTemplate)
	ap.Runbook = strings.TrimSpace(ap.Runbook)
	ap.ScheduleCron = strings.TrimSpace(ap.ScheduleCron)
	ap.Timezone = strings.TrimSpace(ap.Timezone)
	if ap.Timezone == "" {
		ap.Timezone = "UTC"
	}
	if ap.Name == "" || len(ap.Name) > 120 {
		return errors.New("自动化巡检名称必填且不超过 120 字符")
	}
	if len(ap.Description) > 1000 {
		return errors.New("描述不能超过 1000 字符")
	}
	if ap.Runbook == "" || len(ap.Runbook) > 16000 {
		return errors.New("执行手册 (Runbook) 必填且不超过 16000 字符")
	}
	if len(ap.TitleTemplate) > 200 {
		return errors.New("标题模板不能超过 200 字符")
	}
	if ap.Priority < 0 || ap.Priority > 3 {
		return errors.New("priority 必须在 0..3 之间")
	}
	if ap.TargetKind == "" {
		if ap.SquadID != "" {
			ap.TargetKind = "squad"
		} else {
			ap.TargetKind = "solo"
		}
	}
	if ap.TargetKind != "squad" && ap.TargetKind != "solo" {
		return errors.New("target_kind 只能为 squad 或 solo")
	}
	if ap.TargetKind == "squad" {
		if ap.SquadID == "" {
			return errors.New("请选择目标小队")
		}
		found := false
		for _, sq := range cfg.Squads {
			if sq.ID == ap.SquadID {
				found = true
				if u != nil && !diagnosis.CanUserUseSquad(u, sq) {
					return errors.New("无权使用所选小队")
				}
				break
			}
		}
		if !found {
			return errors.New("目标小队不存在")
		}
		ap.AgentID = ""
	} else {
		if ap.AgentID == "" {
			return errors.New("请选择目标独立专家 Agent")
		}
		found := false
		for _, ag := range cfg.Agents {
			if ag.ID == ap.AgentID {
				found = true
				if u != nil && !diagnosis.CanUserUseAgent(u, ag) {
					return errors.New("无权使用所选 Agent")
				}
				break
			}
		}
		if !found {
			return errors.New("目标 Agent 不存在")
		}
		ap.SquadID = ""
	}
	if ap.ArchiveMode != "" && ap.ArchiveMode != "fixed" && ap.ArchiveMode != "latest" {
		return errors.New("archive_mode 仅支持空值、fixed 或 latest")
	}
	if ap.ArchiveMode == "fixed" && ap.ArchiveID == "" {
		return errors.New("固定归档模式必须指定 archive_id")
	}
	if ap.ArchiveMode != "fixed" {
		ap.ArchiveID = ""
	}
	if ap.ExecutionMode != "" && ap.ExecutionMode != "create_task" && ap.ExecutionMode != "run_only" {
		return errors.New("execution_mode 仅支持 create_task 或 run_only")
	}
	ap.ExecutionMode = ap.EffectiveExecutionMode()
	ap.MaxConcurrentRuns = ap.EffectiveMaxConcurrentRuns()
	loc, err := time.LoadLocation(ap.Timezone)
	if err != nil {
		return fmt.Errorf("无效的时区 %q: %w", ap.Timezone, err)
	}
	if ap.ScheduleCron != "" {
		if err := diagnosis.ValidateCron(ap.ScheduleCron); err != nil {
			return err
		}
		if ap.Enabled {
			next, err := diagnosis.NextCronTime(ap.ScheduleCron, time.Now().UTC(), loc)
			if err != nil {
				return err
			}
			ap.NextRunAt = next
		} else {
			ap.NextRunAt = time.Time{}
		}
	} else {
		ap.NextRunAt = time.Time{}
	}
	if !ap.WebhookEnabled && ap.ScheduleCron == "" {
		return errors.New("请至少配置 Cron 定时计划或启用 Webhook 触发")
	}
	return nil
}

func (s *Server) handleAutopilots(w http.ResponseWriter, r *http.Request, parts []string, u *model.User) {
	if len(parts) == 1 {
		switch r.Method {
		case http.MethodGet:
			list, err := s.store.ListAutopilots()
			if err != nil {
				diagnosisError(w, err)
				return
			}
			out := make([]autopilotResponse, 0, len(list))
			for _, ap := range list {
				if canManageAutopilot(u, ap) {
					out = append(out, maskAutopilot(ap, false))
				}
			}
			diagnosisJSON(w, http.StatusOK, out)
		case http.MethodPost:
			var body struct {
				Name              string   `json:"name"`
				Description       string   `json:"description"`
				Enabled           *bool    `json:"enabled"`
				TargetKind        string   `json:"target_kind"`
				SquadID           string   `json:"squad_id"`
				AgentID           string   `json:"agent_id"`
				ArchiveMode       string   `json:"archive_mode"`
				ArchiveID         string   `json:"archive_id"`
				TitleTemplate     string   `json:"title_template"`
				Runbook           string   `json:"runbook"`
				Priority          int      `json:"priority"`
				ExtraSkillIDs     []string `json:"extra_skill_ids"`
				ScheduleCron      string   `json:"schedule_cron"`
				Timezone          string   `json:"timezone"`
				WebhookEnabled    bool     `json:"webhook_enabled"`
				ExecutionMode     string   `json:"execution_mode"`
				MaxConcurrentRuns int      `json:"max_concurrent_runs"`
			}
			if err := diagnosisDecode(w, r, &body); err != nil {
				diagnosisError(w, err)
				return
			}
			cfg, err := s.store.GetDiagnosisConfig()
			if err != nil {
				diagnosisError(w, err)
				return
			}
			enabled := true
			if body.Enabled != nil {
				enabled = *body.Enabled
			}
			ap := model.Autopilot{
				ID:                diagnosis.ID("ap-"),
				Name:              body.Name,
				Description:       body.Description,
				Enabled:           enabled,
				Owner:             u.Username,
				TargetKind:        body.TargetKind,
				SquadID:           body.SquadID,
				AgentID:           body.AgentID,
				ArchiveMode:       body.ArchiveMode,
				ArchiveID:         body.ArchiveID,
				TitleTemplate:     body.TitleTemplate,
				Runbook:           body.Runbook,
				Priority:          body.Priority,
				ExtraSkillIDs:     body.ExtraSkillIDs,
				ScheduleCron:      body.ScheduleCron,
				Timezone:          body.Timezone,
				WebhookEnabled:    body.WebhookEnabled,
				ExecutionMode:     body.ExecutionMode,
				MaxConcurrentRuns: body.MaxConcurrentRuns,
				CreatedAt:         time.Now().UTC(),
			}
			if err := validateAutopilot(&ap, cfg, u); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if ap.ArchiveMode == "fixed" && !s.canUserAccessArchive(u, ap.ArchiveID) {
				http.Error(w, "无权访问所选归档", http.StatusForbidden)
				return
			}
			if ap.WebhookEnabled {
				secret, err := generateWebhookSecret()
				if err != nil {
					http.Error(w, "生成 Webhook 密钥失败", http.StatusInternalServerError)
					return
				}
				ap.WebhookSecret = secret
			}
			if err := s.store.SaveAutopilot(ap); err != nil {
				diagnosisError(w, err)
				return
			}
			// Return plaintext webhook secret ONCE on creation.
			diagnosisJSON(w, http.StatusCreated, maskAutopilot(ap, ap.WebhookEnabled))
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return
	}

	apID := parts[1]
	existing, err := s.store.GetAutopilot(apID)
	if err != nil {
		if errors.Is(err, store.ErrAutopilotNotFound) {
			http.Error(w, "自动化巡检不存在", http.StatusNotFound)
			return
		}
		diagnosisError(w, err)
		return
	}
	if !canManageAutopilot(u, *existing) {
		http.Error(w, "无权操作此自动化巡检", http.StatusForbidden)
		return
	}

	if len(parts) == 2 {
		switch r.Method {
		case http.MethodGet:
			diagnosisJSON(w, http.StatusOK, maskAutopilot(*existing, false))
		case http.MethodPut:
			var body struct {
				Name              string   `json:"name"`
				Description       string   `json:"description"`
				Enabled           *bool    `json:"enabled"`
				TargetKind        string   `json:"target_kind"`
				SquadID           string   `json:"squad_id"`
				AgentID           string   `json:"agent_id"`
				ArchiveMode       string   `json:"archive_mode"`
				ArchiveID         string   `json:"archive_id"`
				TitleTemplate     string   `json:"title_template"`
				Runbook           string   `json:"runbook"`
				Priority          int      `json:"priority"`
				ExtraSkillIDs     []string `json:"extra_skill_ids"`
				ScheduleCron      string   `json:"schedule_cron"`
				Timezone          string   `json:"timezone"`
				WebhookEnabled    bool     `json:"webhook_enabled"`
				ExecutionMode     string   `json:"execution_mode"`
				MaxConcurrentRuns int      `json:"max_concurrent_runs"`
			}
			if err := diagnosisDecode(w, r, &body); err != nil {
				diagnosisError(w, err)
				return
			}
			cfg, err := s.store.GetDiagnosisConfig()
			if err != nil {
				diagnosisError(w, err)
				return
			}
			updated := *existing
			updated.Name = body.Name
			updated.Description = body.Description
			if body.Enabled != nil {
				updated.Enabled = *body.Enabled
			}
			updated.TargetKind = body.TargetKind
			updated.SquadID = body.SquadID
			updated.AgentID = body.AgentID
			updated.ArchiveMode = body.ArchiveMode
			updated.ArchiveID = body.ArchiveID
			updated.TitleTemplate = body.TitleTemplate
			updated.Runbook = body.Runbook
			updated.Priority = body.Priority
			updated.ExtraSkillIDs = body.ExtraSkillIDs
			updated.ScheduleCron = body.ScheduleCron
			updated.Timezone = body.Timezone
			updated.WebhookEnabled = body.WebhookEnabled
			updated.ExecutionMode = body.ExecutionMode
			updated.MaxConcurrentRuns = body.MaxConcurrentRuns
			if err := validateAutopilot(&updated, cfg, u); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			if updated.ArchiveMode == "fixed" && !s.canUserAccessArchive(u, updated.ArchiveID) {
				http.Error(w, "无权访问所选归档", http.StatusForbidden)
				return
			}
			revealSecret := false
			if updated.WebhookEnabled && updated.WebhookSecret == "" {
				secret, err := generateWebhookSecret()
				if err != nil {
					http.Error(w, "生成 Webhook 密钥失败", http.StatusInternalServerError)
					return
				}
				updated.WebhookSecret = secret
				revealSecret = true
			}
			if err := s.store.SaveAutopilot(updated); err != nil {
				diagnosisError(w, err)
				return
			}
			diagnosisJSON(w, http.StatusOK, maskAutopilot(updated, revealSecret))
		case http.MethodDelete:
			if err := s.store.DeleteAutopilot(apID); err != nil {
				diagnosisError(w, err)
				return
			}
			diagnosisJSON(w, http.StatusOK, map[string]bool{"ok": true})
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
		return
	}

	if len(parts) == 3 {
		switch parts[2] {
		case "toggle":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			var body struct {
				Enabled bool `json:"enabled"`
			}
			if err := diagnosisDecode(w, r, &body); err != nil {
				diagnosisError(w, err)
				return
			}
			err := s.store.UpdateAutopilot(apID, func(ap *model.Autopilot) error {
				ap.Enabled = body.Enabled
				if body.Enabled && ap.ScheduleCron != "" {
					loc, err := time.LoadLocation(ap.EffectiveTimezone())
					if err != nil {
						loc = time.UTC
					}
					next, err := diagnosis.NextCronTime(ap.ScheduleCron, time.Now().UTC(), loc)
					if err != nil {
						return err
					}
					ap.NextRunAt = next
				} else {
					ap.NextRunAt = time.Time{}
				}
				return nil
			})
			if err != nil {
				diagnosisError(w, err)
				return
			}
			fresh, _ := s.store.GetAutopilot(apID)
			diagnosisJSON(w, http.StatusOK, maskAutopilot(*fresh, false))
		case "rotate-secret":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			secret, err := generateWebhookSecret()
			if err != nil {
				http.Error(w, "生成 Webhook 密钥失败", http.StatusInternalServerError)
				return
			}
			err = s.store.UpdateAutopilot(apID, func(ap *model.Autopilot) error {
				ap.WebhookEnabled = true
				ap.WebhookSecret = secret
				return nil
			})
			if err != nil {
				diagnosisError(w, err)
				return
			}
			fresh, _ := s.store.GetAutopilot(apID)
			diagnosisJSON(w, http.StatusOK, maskAutopilot(*fresh, true))
		case "trigger":
			if r.Method != http.MethodPost {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			var body struct {
				Payload string `json:"payload"`
			}
			if r.ContentLength > 0 {
				_ = diagnosisDecode(w, r, &body)
			}
			run, job, err := s.triggerAutopilot(r.Context(), *existing, "manual", u.Username, body.Payload)
			if err != nil {
				status := http.StatusBadRequest
				if run != nil && run.Status == "skipped" {
					status = http.StatusConflict
				}
				diagnosisJSON(w, status, map[string]interface{}{"error": err.Error(), "run": run})
				return
			}
			diagnosisJSON(w, http.StatusCreated, map[string]interface{}{"ok": true, "run": run, "job": job})
		case "runs":
			if r.Method != http.MethodGet {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
			runs, err := s.store.ListAutopilotRuns(apID, limit)
			if err != nil {
				diagnosisError(w, err)
				return
			}
			diagnosisJSON(w, http.StatusOK, runs)
		default:
			http.NotFound(w, r)
		}
		return
	}
	http.NotFound(w, r)
}

func (s *Server) handleAutopilotWebhook(w http.ResponseWriter, r *http.Request, parts []string) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	if len(parts) != 1 || parts[0] == "" {
		http.NotFound(w, r)
		return
	}
	ap, err := s.store.GetAutopilot(parts[0])
	if err != nil {
		http.Error(w, "autopilot not found", http.StatusNotFound)
		return
	}
	if !ap.Enabled || !ap.WebhookEnabled || ap.WebhookSecret == "" {
		http.Error(w, "webhook disabled", http.StatusForbidden)
		return
	}
	bodyBytes, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 64<<10))
	if err != nil {
		http.Error(w, "payload too large or unreadable", http.StatusBadRequest)
		return
	}
	if !verifyWebhookAuth(r, ap.WebhookSecret, bodyBytes) {
		http.Error(w, "invalid webhook secret", http.StatusUnauthorized)
		return
	}
	payloadSummary := strings.TrimSpace(string(bodyBytes))
	if len(payloadSummary) > 4000 {
		payloadSummary = payloadSummary[:4000]
	}
	run, job, err := s.triggerAutopilot(r.Context(), *ap, "webhook", "webhook", payloadSummary)
	if err != nil {
		status := http.StatusBadRequest
		if run != nil && run.Status == "skipped" {
			status = http.StatusConflict
		}
		diagnosisJSON(w, status, map[string]interface{}{"error": err.Error(), "run": run})
		return
	}
	var jobID string
	if job != nil {
		jobID = job.ID
	}
	diagnosisJSON(w, http.StatusAccepted, map[string]interface{}{"ok": true, "run": run, "job_id": jobID})
}

func verifyWebhookAuth(r *http.Request, secret string, body []byte) bool {
	if secret == "" {
		return false
	}
	if provided := strings.TrimSpace(r.Header.Get("X-Autopilot-Secret")); provided != "" {
		if subtle.ConstantTimeCompare([]byte(provided), []byte(secret)) == 1 {
			return true
		}
	}
	if auth := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(auth), "bearer ") {
		token := strings.TrimSpace(auth[7:])
		if subtle.ConstantTimeCompare([]byte(token), []byte(secret)) == 1 {
			return true
		}
	}
	if sig := strings.TrimSpace(r.Header.Get("X-Hub-Signature-256")); strings.HasPrefix(strings.ToLower(sig), "sha256=") {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		expected := hex.EncodeToString(mac.Sum(nil))
		provided := strings.ToLower(strings.TrimSpace(sig[7:]))
		if subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1 {
			return true
		}
	}
	return false
}

func renderAutopilotTitle(ap model.Autopilot, source string, now time.Time) string {
	loc, err := time.LoadLocation(ap.EffectiveTimezone())
	if err != nil {
		loc = time.UTC
	}
	localNow := now.In(loc)
	tmpl := strings.TrimSpace(ap.TitleTemplate)
	if tmpl == "" {
		tmpl = "[巡检] {{autopilot}} ({{datetime}})"
	}
	replacer := strings.NewReplacer(
		"{{autopilot}}", ap.Name,
		"{{date}}", localNow.Format("2006-01-02"),
		"{{datetime}}", localNow.Format("2006-01-02 15:04"),
		"{{source}}", source,
	)
	out := strings.TrimSpace(replacer.Replace(tmpl))
	if len(out) > 200 {
		out = out[:200]
	}
	return out
}

func (s *Server) resolveAutopilotArchive(owner *model.User, ap model.Autopilot) (string, error) {
	switch ap.ArchiveMode {
	case "":
		return "", nil
	case "fixed":
		if !s.canUserAccessArchive(owner, ap.ArchiveID) {
			return "", errors.New("巡检所有者已无权访问目标归档")
		}
		arc, err := s.store.GetArchive(ap.ArchiveID)
		if err != nil || arc.Status != "ready" || arc.ExtractPath == "" {
			return "", errors.New("目标归档尚未就绪")
		}
		return arc.ID, nil
	case "latest":
		arcs, err := s.store.ListArchives(owner.Username, owner.Role == model.RoleAdmin)
		if err != nil {
			return "", err
		}
		sort.Slice(arcs, func(i, j int) bool {
			return arcs[i].UploadTime.After(arcs[j].UploadTime)
		})
		for _, a := range arcs {
			if a.Status == "ready" && a.ExtractPath != "" && s.canUserAccessArchive(owner, a.ID) {
				return a.ID, nil
			}
		}
		return "", errors.New("未找到可用的最新就绪归档")
	default:
		return "", errors.New("不支持的 archive_mode")
	}
}

func (s *Server) triggerAutopilot(ctx context.Context, ap model.Autopilot, source, actor, payloadSummary string) (*model.AutopilotRun, *model.DiagnosisJob, error) {
	now := time.Now().UTC()
	run := model.AutopilotRun{
		ID:             diagnosis.ID("aprun-"),
		AutopilotID:    ap.ID,
		AutopilotName:  ap.Name,
		TriggerSource:  source,
		TriggerActor:   actor,
		PayloadSummary: payloadSummary,
		Status:         "running",
		StartedAt:      now,
	}
	if len(run.PayloadSummary) > 1000 {
		run.PayloadSummary = run.PayloadSummary[:1000]
	}

	owner, err := s.store.GetUserByUsername(ap.Owner)
	if err != nil || owner == nil || owner.Status != "active" || owner.Role == "guest" {
		run.Status = "failed"
		run.Error = "自动化巡检所有者账号无效或已禁用"
		run.CompletedAt = time.Now().UTC()
		_ = s.store.SaveAutopilotRun(run)
		return &run, nil, errors.New(run.Error)
	}

	// Enforce per-autopilot concurrency limit.
	jobs, err := s.store.ListDiagnoses()
	if err != nil {
		return nil, nil, err
	}
	active := 0
	for _, j := range jobs {
		if j.AutopilotID == ap.ID && len(j.Issues) > 0 && j.Issues[0].Status == "in_progress" {
			active++
		}
	}
	if active >= ap.EffectiveMaxConcurrentRuns() {
		run.Status = "skipped"
		run.Error = fmt.Sprintf("并发数已达上限 (%d/%d)，跳过本次触发", active, ap.EffectiveMaxConcurrentRuns())
		run.CompletedAt = time.Now().UTC()
		_ = s.store.SaveAutopilotRun(run)
		_ = s.updateAutopilotStatsOnTrigger(ap.ID, now, "skipped", false)
		return &run, nil, errors.New(run.Error)
	}

	cfg, err := s.store.GetDiagnosisConfig()
	if err != nil {
		return nil, nil, err
	}

	// Validate visibility on target before dispatching.
	execCfg := cfg
	var filteredMembers []string
	if ap.TargetKind == "squad" {
		found := false
		for i := range cfg.Squads {
			sq := cfg.Squads[i]
			if sq.ID == ap.SquadID {
				found = true
				if !diagnosis.CanUserUseSquad(owner, sq) {
					run.Status = "failed"
					run.Error = "巡检所有者无权使用目标小队"
					run.CompletedAt = time.Now().UTC()
					_ = s.store.SaveAutopilotRun(run)
					_ = s.updateAutopilotStatsOnTrigger(ap.ID, now, "failed", true)
					return &run, nil, errors.New(run.Error)
				}
				agentByID := make(map[string]model.DiagnosisAgent, len(cfg.Agents))
				for _, ag := range cfg.Agents {
					agentByID[ag.ID] = ag
				}
				if leader, ok := agentByID[sq.LeaderAgentID]; ok && !diagnosis.CanUserUseAgent(owner, leader) {
					run.Status = "failed"
					run.Error = "巡检所有者无权使用小队队长 Agent"
					run.CompletedAt = time.Now().UTC()
					_ = s.store.SaveAutopilotRun(run)
					_ = s.updateAutopilotStatsOnTrigger(ap.ID, now, "failed", true)
					return &run, nil, errors.New(run.Error)
				}
				allowedMembers := make([]string, 0, len(sq.MemberIDs))
				allowedSet := make(map[string]bool, len(sq.MemberIDs))
				for _, mid := range sq.MemberIDs {
					if mid == sq.LeaderAgentID {
						allowedMembers = append(allowedMembers, mid)
						allowedSet[mid] = true
						continue
					}
					ag, ok := agentByID[mid]
					if !ok || !diagnosis.CanUserUseAgent(owner, ag) {
						filteredMembers = append(filteredMembers, mid)
						continue
					}
					allowedMembers = append(allowedMembers, mid)
					allowedSet[mid] = true
				}
				if len(filteredMembers) > 0 {
					sqCopy := sq
					sqCopy.MemberIDs = allowedMembers
					squadsCopy := make([]model.AgentSquad, len(cfg.Squads))
					copy(squadsCopy, cfg.Squads)
					squadsCopy[i] = sqCopy
					execCfg.Squads = squadsCopy
					filteredBindings := make([]model.DiagnosisBinding, 0, len(cfg.Bindings))
					for _, b := range cfg.Bindings {
						if !allowedSet[b.AgentID] {
							continue
						}
						bCopy := b
						if bCopy.FallbackAgentID != "" && !allowedSet[bCopy.FallbackAgentID] {
							bCopy.FallbackAgentID = ""
						}
						filteredBindings = append(filteredBindings, bCopy)
					}
					execCfg.Bindings = filteredBindings
				}
				break
			}
		}
		if !found {
			run.Status = "failed"
			run.Error = "目标小队不存在或已被删除"
			run.CompletedAt = time.Now().UTC()
			_ = s.store.SaveAutopilotRun(run)
			_ = s.updateAutopilotStatsOnTrigger(ap.ID, now, "failed", true)
			return &run, nil, errors.New(run.Error)
		}
	} else {
		found := false
		for _, ag := range cfg.Agents {
			if ag.ID == ap.AgentID {
				found = true
				if !diagnosis.CanUserUseAgent(owner, ag) {
					run.Status = "failed"
					run.Error = "巡检所有者无权使用目标 Agent"
					run.CompletedAt = time.Now().UTC()
					_ = s.store.SaveAutopilotRun(run)
					_ = s.updateAutopilotStatsOnTrigger(ap.ID, now, "failed", true)
					return &run, nil, errors.New(run.Error)
				}
				break
			}
		}
		if !found {
			run.Status = "failed"
			run.Error = "目标 Agent 不存在或已被删除"
			run.CompletedAt = time.Now().UTC()
			_ = s.store.SaveAutopilotRun(run)
			_ = s.updateAutopilotStatsOnTrigger(ap.ID, now, "failed", true)
			return &run, nil, errors.New(run.Error)
		}
	}

	archiveID, err := s.resolveAutopilotArchive(owner, ap)
	if err != nil {
		run.Status = "failed"
		run.Error = err.Error()
		run.CompletedAt = time.Now().UTC()
		_ = s.store.SaveAutopilotRun(run)
		_ = s.updateAutopilotStatsOnTrigger(ap.ID, now, "failed", true)
		return &run, nil, err
	}

	title := renderAutopilotTitle(ap, source, now)
	desc := ap.Runbook
	if payloadSummary != "" {
		desc += "\n\n---\n【触发载荷 / Trigger Payload (" + source + ")】:\n" + payloadSummary
	}

	var job *model.DiagnosisJob
	if ap.TargetKind == "solo" {
		job, err = diagnosis.NewSoloJob(owner.Username, title, desc, ap.AgentID, archiveID, execCfg)
	} else {
		job, err = diagnosis.NewSquadJobWithOptions(owner.Username, title, desc, ap.SquadID, archiveID, execCfg, diagnosis.SquadJobOptions{})
	}
	if err != nil {
		run.Status = "failed"
		run.Error = err.Error()
		run.CompletedAt = time.Now().UTC()
		_ = s.store.SaveAutopilotRun(run)
		_ = s.updateAutopilotStatsOnTrigger(ap.ID, now, "failed", true)
		return &run, nil, err
	}
	if len(ap.ExtraSkillIDs) > 0 {
		job.ExtraSkillIDs = append([]string{}, ap.ExtraSkillIDs...)
		job.Config.Skills = cfg.Skills
		diagnosis.PrepareJobSkillSnapshot(job)
	}
	if archiveID != "" {
		if arc, e := s.store.GetArchive(archiveID); e == nil && arc != nil {
			job.ArchiveName = arc.Filename
			job.ArchiveRemark = arc.Remark
			job.ArchiveTags = arc.Tags
			if len(arc.Tags) > 0 {
				job.ArchiveTag = arc.Tags[0]
			}
		}
	}
	job.Priority = ap.Priority
	job.AutopilotID = ap.ID
	job.AutopilotRunID = run.ID
	job.TriggerSource = source
	job.TriggerActor = actor
	if len(filteredMembers) > 0 {
		diagnosis.Event(job, job.Issues[0].ID, "autopilot.originator_filtered", fmt.Sprintf("基于发起者 %s 权限过滤了 %d 名无权访问的非队长成员: %s", owner.Username, len(filteredMembers), strings.Join(filteredMembers, ", ")))
	}
	diagnosis.Event(job, job.Issues[0].ID, "autopilot.triggered", fmt.Sprintf("自动化巡检 %s 触发 (%s)", ap.Name, source))

	payloadBytes, _ := json.Marshal(map[string]interface{}{"autopilot_id": ap.ID, "run_id": run.ID, "source": source})
	created, _, err := s.store.CreateDiagnosisOnce(job, "ap:"+run.ID, string(payloadBytes))
	if err != nil {
		run.Status = "failed"
		run.Error = err.Error()
		run.CompletedAt = time.Now().UTC()
		_ = s.store.SaveAutopilotRun(run)
		_ = s.updateAutopilotStatsOnTrigger(ap.ID, now, "failed", true)
		return &run, nil, err
	}

	run.JobID = created.ID
	run.Status = "running"
	_ = s.store.SaveAutopilotRun(run)
	_ = s.updateAutopilotStatsOnTrigger(ap.ID, now, "running", false)
	s.notifyTaskAvailable()
	return &run, created, nil
}

func (s *Server) updateAutopilotStatsOnTrigger(apID string, now time.Time, status string, isFailure bool) error {
	return s.store.UpdateAutopilot(apID, func(ap *model.Autopilot) error {
		ap.LastTriggeredAt = now
		ap.LastStatus = status
		ap.RunCount++
		if isFailure {
			ap.FailureCount++
		}
		if ap.Enabled && ap.ScheduleCron != "" {
			loc, err := time.LoadLocation(ap.EffectiveTimezone())
			if err != nil {
				loc = time.UTC
			}
			if next, err := diagnosis.NextCronTime(ap.ScheduleCron, now, loc); err == nil {
				ap.NextRunAt = next
			}
		}
		return nil
	})
}

// syncAutopilotRunForJob mirrors terminal/blocked task state back to AutopilotRun and Autopilot.
func (s *Server) syncAutopilotRunForJob(job *model.DiagnosisJob) {
	if job == nil || job.AutopilotID == "" || len(job.Issues) == 0 {
		return
	}
	rootStatus := job.Issues[0].Status
	switch rootStatus {
	case "done", "failed", "blocked", "cancelled":
	default:
		return
	}
	now := time.Now().UTC()
	var runErr string
	if rootStatus == "failed" || rootStatus == "blocked" {
		runErr = job.Issues[0].Error
	}
	_, _ = s.store.UpdateAutopilotRunByJobID(job.ID, func(r *model.AutopilotRun) {
		r.Status = rootStatus
		r.Error = runErr
		r.CompletedAt = now
		if !r.StartedAt.IsZero() && now.After(r.StartedAt) {
			r.DurationMs = now.Sub(r.StartedAt).Milliseconds()
		}
	})
	_ = s.store.UpdateAutopilot(job.AutopilotID, func(ap *model.Autopilot) error {
		ap.LastStatus = rootStatus
		if rootStatus == "failed" {
			ap.FailureCount++
		}
		return nil
	})
}
