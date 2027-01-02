package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

const (
	defaultPipelineUploadTimeoutSec   = 900
	defaultPipelineReportTimeoutSec   = 600
	defaultPipelineDiagnoseTimeoutSec = 43200 // 12h, aligned with DiagnosisConfig job_timeout_hours default
	// defaultPipelineSilentTimeoutGrace is the maximum overdue duration past a step's
	// timeout deadline for which a group-chat timeout notification is still emitted.
	// Pipelines overdue beyond this window are expired silently to avoid spamming old
	// group chats after an upgrade or prolonged downtime.
	defaultPipelineSilentTimeoutGrace = 6 * time.Hour
	maxPipelineWebhookBodyBytes       = 4096
)

type chatPipelineStartParams struct {
	SourceMode       string
	Preset           string
	Channel          string
	GroupID          string
	ThreadID         string
	ReplyToMessageID string
	IdempotencyKey   string
	UploadActionID   string
	ArchiveIDs       []string
	Title            string
	Description      string
	IncidentSummary  string
	SquadID          string
	AgentID          string
	WorkflowType     string
	ReportTemplate   string
	Steps            []model.ChatPipelineStep
	AlreadyUploaded  bool
}

func (s *Server) pipelineStepTimeout(cfg model.ChatGatewayConfig, stepType string, custom int) int {
	if custom > 0 {
		if custom < 10 {
			return 10
		}
		if custom > 86400 {
			return 86400
		}
		return custom
	}
	switch stepType {
	case "upload_files":
		if cfg.PipelineUploadTimeoutSec >= 10 {
			return cfg.PipelineUploadTimeoutSec
		}
		return defaultPipelineUploadTimeoutSec
	case "wait_archive_report":
		if cfg.PipelineReportTimeoutSec >= 10 {
			return cfg.PipelineReportTimeoutSec
		}
		return defaultPipelineReportTimeoutSec
	case "run_solo", "run_squad":
		if cfg.PipelineDiagnoseTimeoutSec >= 30 {
			return cfg.PipelineDiagnoseTimeoutSec
		}
		return defaultPipelineDiagnoseTimeoutSec
	case "webhook":
		return 15
	default:
		return 60
	}
}

func buildPresetPipelineSteps(preset string, cfg model.ChatGatewayConfig, p chatPipelineStartParams) ([]model.ChatPipelineStep, string, error) {
	preset = strings.ToLower(strings.TrimSpace(preset))
	if len(p.Steps) > 0 {
		steps := make([]model.ChatPipelineStep, 0, len(p.Steps))
		for i, st := range p.Steps {
			stType := strings.ToLower(strings.TrimSpace(st.Type))
			switch stType {
			case "upload_files", "wait_archive_report", "run_solo", "run_squad", "post_report", "webhook":
			default:
				return nil, "", fmt.Errorf("不支持的流水线步骤类型: %q", st.Type)
			}
			if stType == "webhook" {
				if err := validateChatPipelineWebhookURL(st.WebhookURL, cfg.PipelineWebhookAllowedHosts); err != nil {
					return nil, "", err
				}
			}
			if strings.TrimSpace(st.ID) == "" {
				st.ID = fmt.Sprintf("step-%d", i+1)
			}
			st.Type = stType
			st.Status = "pending"
			steps = append(steps, st)
		}
		if preset == "" {
			preset = "custom"
		}
		return steps, preset, nil
	}

	squadID := firstNonEmpty(strings.TrimSpace(p.SquadID), strings.TrimSpace(cfg.DefaultPipelineSquadID))
	agentID := firstNonEmpty(strings.TrimSpace(p.AgentID), strings.TrimSpace(cfg.DefaultPipelineAgentID))

	switch preset {
	case "", "upload_and_report", "auto_report", "report":
		return []model.ChatPipelineStep{
			{ID: "upload", Type: "upload_files", Status: "pending", Label: "上传日志包"},
			{ID: "wait_report", Type: "wait_archive_report", Status: "pending", Label: "等待规则初筛报告"},
			{ID: "post_report", Type: "post_report", Status: "pending", Label: "回传报告摘要", ReportFormat: "summary"},
		}, "upload_and_report", nil
	case "upload_and_solo", "auto_solo", "solo":
		if agentID == "" {
			return nil, "", errors.New("upload_and_solo 预设需要指定 agent_id（或在 IM 网关配置中设置 default_pipeline_agent_id）")
		}
		return []model.ChatPipelineStep{
			{ID: "upload", Type: "upload_files", Status: "pending", Label: "上传日志包"},
			{ID: "diagnose", Type: "run_solo", Status: "pending", Label: "单 Agent 深度诊断", AgentID: agentID},
			{ID: "post_report", Type: "post_report", Status: "pending", Label: "回传诊断报告", ReportFormat: "summary"},
		}, "upload_and_solo", nil
	case "upload_and_squad", "auto_squad", "squad":
		if squadID == "" {
			return nil, "", errors.New("upload_and_squad 预设需要指定 squad_id（或在 IM 网关配置中设置 default_pipeline_squad_id）")
		}
		return []model.ChatPipelineStep{
			{ID: "upload", Type: "upload_files", Status: "pending", Label: "上传日志包"},
			{ID: "diagnose", Type: "run_squad", Status: "pending", Label: "专家小队深度诊断", SquadID: squadID, WorkflowType: p.WorkflowType},
			{ID: "post_report", Type: "post_report", Status: "pending", Label: "回传诊断报告", ReportFormat: "summary"},
		}, "upload_and_squad", nil
	case "upload_report_and_escalate":
		if squadID == "" && agentID == "" {
			return nil, "", errors.New("upload_report_and_escalate 预设需要指定 squad_id 或 agent_id")
		}
		escStep := model.ChatPipelineStep{
			ID:        "escalate_diagnose",
			Type:      "run_squad",
			Status:    "pending",
			Label:     "高危自动升级排查",
			Condition: "health_score < 80 || fatal > 0 || critical > 0",
			SquadID:   squadID,
			AgentID:   agentID,
		}
		if squadID == "" {
			escStep.Type = "run_solo"
		}
		return []model.ChatPipelineStep{
			{ID: "upload", Type: "upload_files", Status: "pending", Label: "上传日志包"},
			{ID: "wait_report", Type: "wait_archive_report", Status: "pending", Label: "等待规则初筛报告"},
			escStep,
			{ID: "post_report", Type: "post_report", Status: "pending", Label: "回传报告结论", ReportFormat: "summary"},
		}, "upload_report_and_escalate", nil
	default:
		return nil, "", fmt.Errorf("未知的流水线预设: %q（支持 upload_and_report / upload_and_solo / upload_and_squad / upload_report_and_escalate）", preset)
	}
}

func validateChatPipelineWebhookURL(raw string, allowedHosts []string) error {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return errors.New("webhook 步骤缺少 webhook_url")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("webhook_url 格式无效: %w", err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return errors.New("webhook_url 仅支持 http/https 协议")
	}
	host := strings.ToLower(strings.TrimSpace(u.Hostname()))
	if host == "" {
		return errors.New("webhook_url 缺少主机名")
	}
	// Block cloud metadata SSRF endpoint explicitly.
	if host == "169.254.169.254" || host == "metadata.google.internal" {
		return errors.New("webhook_url 禁止访问云元数据地址")
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLinkLocalUnicast() {
		return errors.New("webhook_url 禁止访问链路本地地址")
	}
	if len(allowedHosts) > 0 {
		matched := false
		for _, h := range allowedHosts {
			h = strings.ToLower(strings.TrimSpace(h))
			if h == "" {
				continue
			}
			if h == "*" || h == host || (strings.HasPrefix(h, "*.") && strings.HasSuffix(host, h[1:])) {
				matched = true
				break
			}
		}
		if !matched {
			return fmt.Errorf("webhook_url 主机 %q 不在允许列表 (pipeline_webhook_allowed_hosts) 中", host)
		}
	}
	return nil
}

func (s *Server) createChatPipeline(u *model.User, params chatPipelineStartParams) (*model.ChatPipelineRun, error) {
	if s.store == nil {
		return nil, errors.New("store unavailable")
	}
	if u == nil || strings.TrimSpace(u.Username) == "" {
		return nil, errors.New("user required")
	}
	if strings.TrimSpace(params.IdempotencyKey) != "" {
		if existing, err := s.store.FindChatPipelineByIdempotencyKey(u.Username, params.IdempotencyKey); err == nil && existing != nil {
			return existing, nil
		}
	}
	cfg := s.effectiveChatGatewayConfig()
	steps, preset, err := buildPresetPipelineSteps(params.Preset, cfg, params)
	if err != nil {
		return nil, err
	}
	for i := range steps {
		steps[i].TimeoutSec = s.pipelineStepTimeout(cfg, steps[i].Type, steps[i].TimeoutSec)
	}
	now := time.Now().UTC()
	p := &model.ChatPipelineRun{
		ID:               diagnosis.ID("cpip-"),
		Owner:            u.Username,
		SourceMode:       firstNonEmpty(strings.TrimSpace(params.SourceMode), "builtin"),
		Preset:           preset,
		Channel:          firstNonEmpty(strings.TrimSpace(params.Channel), "im"),
		GroupID:          strings.TrimSpace(params.GroupID),
		ThreadID:         strings.TrimSpace(params.ThreadID),
		ReplyToMessageID: strings.TrimSpace(params.ReplyToMessageID),
		IdempotencyKey:   strings.TrimSpace(params.IdempotencyKey),
		Status:           "running",
		CurrentStepIndex: 0,
		Steps:            steps,
		UploadActionID:   strings.TrimSpace(params.UploadActionID),
		ArchiveIDs:       dedupNonEmptyStrings(params.ArchiveIDs),
		Title:            strings.TrimSpace(params.Title),
		Description:      strings.TrimSpace(params.Description),
		IncidentSummary:  strings.TrimSpace(params.IncidentSummary),
		SquadID:          firstNonEmpty(strings.TrimSpace(params.SquadID), strings.TrimSpace(cfg.DefaultPipelineSquadID)),
		AgentID:          firstNonEmpty(strings.TrimSpace(params.AgentID), strings.TrimSpace(cfg.DefaultPipelineAgentID)),
		WorkflowType:     strings.TrimSpace(params.WorkflowType),
		ReportTemplate:   strings.TrimSpace(params.ReportTemplate),
		CreatedAt:        now,
		UpdatedAt:        now,
	}
	if err := s.store.SaveChatPipeline(p); err != nil {
		return nil, err
	}
	// If upload already completed (or archive IDs already provided and no upload action pending), advance right away.
	if params.AlreadyUploaded || (p.UploadActionID == "" && len(p.ArchiveIDs) > 0) {
		s.advanceChatPipeline(p, nil)
	} else {
		// Put first step into waiting_event if it's upload_files.
		s.advanceChatPipeline(p, nil)
	}
	return s.store.GetChatPipeline(p.ID)
}

func dedupNonEmptyStrings(in []string) []string {
	out := make([]string, 0, len(in))
	seen := make(map[string]struct{}, len(in))
	for _, s := range in {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	return out
}

func (s *Server) savePipelineAndReturn(p *model.ChatPipelineRun) {
	if s.store == nil || p == nil {
		return
	}
	_ = s.store.SaveChatPipeline(p)
}

func (s *Server) advanceChatPipeline(p *model.ChatPipelineRun, latestReport *model.DiagnosisReport) {
	if s.store == nil || p == nil || store.IsChatPipelineTerminal(p.Status) {
		return
	}
	cfg := s.effectiveChatGatewayConfig()
	now := time.Now().UTC()

	for p.CurrentStepIndex < len(p.Steps) {
		step := &p.Steps[p.CurrentStepIndex]
		if step.Status == "succeeded" || step.Status == "skipped" {
			p.CurrentStepIndex++
			continue
		}

		// Evaluate optional condition against latest archive report.
		if strings.TrimSpace(step.Condition) != "" && (step.Type == "run_solo" || step.Type == "run_squad" || step.Type == "webhook") {
			rep := latestReport
			if rep == nil && len(p.ArchiveIDs) > 0 {
				rep, _ = s.store.GetReport(p.ArchiveIDs[0])
			}
			if !evalChatPipelineCondition(step.Condition, rep) {
				step.Status = "skipped"
				step.StartedAt = now
				step.FinishedAt = now
				step.OutputSummary = "未命中条件 (" + step.Condition + ")，已跳过"
				p.CurrentStepIndex++
				continue
			}
		}

		switch step.Type {
		case "upload_files":
			if len(p.ArchiveIDs) > 0 && (step.Status == "waiting_event" || p.UploadActionID == "") {
				ready, waiting, failMsg := s.checkPipelineArchivesReady(p.ArchiveIDs)
				if failMsg != "" {
					s.failChatPipelineStep(p, step, failMsg)
					return
				}
				if waiting && !ready {
					if step.Status == "pending" {
						step.Status = "waiting_event"
						step.StartedAt = now
					}
					step.OutputSummary = "日志包已上传，等待解压与索引就绪: " + strings.Join(p.ArchiveIDs, ", ")
					p.Status = "waiting_event"
					s.savePipelineAndReturn(p)
					return
				}
				step.Status = "succeeded"
				if step.StartedAt.IsZero() {
					step.StartedAt = now
				}
				step.FinishedAt = now
				step.OutputSummary = "归档就绪: " + strings.Join(p.ArchiveIDs, ", ")
				p.CurrentStepIndex++
				continue
			}
			if step.Status == "pending" {
				step.Status = "waiting_event"
				step.StartedAt = now
			}
			p.Status = "waiting_event"
			s.savePipelineAndReturn(p)
			return

		case "wait_archive_report":
			if len(p.ArchiveIDs) == 0 {
				s.failChatPipelineStep(p, step, "缺少归档 ID，无法等待规则初筛报告")
				return
			}
			if step.StartedAt.IsZero() {
				step.StartedAt = now
			}
			rep := latestReport
			if rep == nil {
				if arc, err := s.store.GetArchive(p.ArchiveIDs[0]); err == nil && arc != nil {
					if isArchiveTerminalFailure(arc) {
						msg := strings.TrimSpace(arc.ErrorMsg)
						if msg == "" {
							msg = "归档解压或规则诊断失败"
						}
						s.failChatPipelineStep(p, step, fmt.Sprintf("归档 %s 处理失败：%s", arc.ID, msg))
						return
					}
					if arc.HasReport {
						rep, _ = s.store.GetReport(p.ArchiveIDs[0])
					}
				}
			}
			if rep != nil {
				latestReport = rep
				step.Status = "succeeded"
				step.FinishedAt = now
				step.OutputSummary = fmt.Sprintf("健康分 %d / FATAL %d / CRITICAL %d", rep.HealthScore, rep.SeveritySummary["FATAL"], rep.SeveritySummary["CRITICAL"])
				p.CurrentStepIndex++
				continue
			}
			step.Status = "waiting_event"
			p.Status = "waiting_event"
			s.savePipelineAndReturn(p)
			return

		case "run_solo", "run_squad":
			if step.Status == "waiting_event" && p.JobID != "" {
				p.Status = "waiting_event"
				s.savePipelineAndReturn(p)
				return
			}
			if step.Status == "waiting_confirm" && p.DraftID != "" {
				p.Status = "waiting_confirm"
				s.savePipelineAndReturn(p)
				return
			}
			u, err := s.resolveChatUser(p.Owner)
			if err != nil {
				s.failChatPipelineStep(p, step, "无法解析发起用户: "+err.Error())
				return
			}
			arcID := ""
			if len(p.ArchiveIDs) > 0 {
				arcID = p.ArchiveIDs[0]
			}
			inReq := model.ChatInboundRequest{
				Channel:   p.Channel,
				GroupID:   p.GroupID,
				ThreadID:  p.ThreadID,
				MessageID: firstNonEmpty(p.ReplyToMessageID, p.ID),
				SenderID:  u.Username,
			}
			rawDesc := firstNonEmpty(p.Description, p.IncidentSummary)
			if !hasMeaningfulChatSymptom(rawDesc) {
				kind := "solo"
				sqID := ""
				agID := firstNonEmpty(step.AgentID, p.AgentID)
				if step.Type == "run_squad" {
					kind = "squad"
					sqID = firstNonEmpty(step.SquadID, p.SquadID)
					agID = ""
				}
				promptResp := s.promptCollectChatSymptom(u, inReq, kind, sqID, agID, arcID, firstNonEmpty(step.WorkflowType, p.WorkflowType), p.ID, p.Title, p.IncidentSummary)
				p.DraftID = promptResp.DraftID
				step.Status = "waiting_confirm"
				step.StartedAt = now
				p.Status = "waiting_confirm"
				s.savePipelineAndReturn(p)
				s.emitChatPipelineEvent(p, "pipeline_confirm_required", "流水线等待补充故障现象", promptResp.ReplyText, "")
				return
			}
			desc := firstNonEmpty(rawDesc, "请分析上传的日志归档并输出根因结论")
			if p.IncidentSummary != "" && !strings.Contains(desc, p.IncidentSummary) {
				desc += "\n\n【群聊故障背景】\n" + p.IncidentSummary
			}
			title := firstNonEmpty(p.Title, truncateChatText(desc, 60))
			if step.Type == "run_squad" && cfg.RequireConfirmForSquad {
				sqID := firstNonEmpty(step.SquadID, p.SquadID)
				summary := fmt.Sprintf("⏳ 流水线 [%s] 准备发起小队诊断任务（需确认后执行）：\n- 小队：%s\n- 归档：%s\n- 问题：%s\n请引用本消息回复“确认”开始，或回复“取消”。", p.ID, sqID, arcID, title)
				draftResp := s.createDraftWithBinding(u, inReq, &model.ChatPendingDraft{
					Kind:            "confirm_squad",
					Action:          "create_squad_task",
					Title:           title,
					Description:     desc,
					SquadID:         sqID,
					ArchiveID:       arcID,
					WorkflowType:    firstNonEmpty(step.WorkflowType, p.WorkflowType),
					IncidentSummary: p.IncidentSummary,
				}, summary)
				p.DraftID = draftResp.DraftID
				step.Status = "waiting_confirm"
				step.StartedAt = now
				p.Status = "waiting_confirm"
				s.savePipelineAndReturn(p)
				s.emitChatPipelineEvent(p, "pipeline_confirm_required", "流水线等待确认", summary, "")
				return
			}
			kind := "solo"
			sqID := ""
			agID := firstNonEmpty(step.AgentID, p.AgentID)
			if step.Type == "run_squad" {
				kind = "squad"
				sqID = firstNonEmpty(step.SquadID, p.SquadID)
				agID = ""
			}
			resp := s.createAndBindChatTask(u, inReq, kind, sqID, agID, arcID, title, desc, firstNonEmpty(step.WorkflowType, p.WorkflowType))
			if resp.JobID == "" {
				if arcID != "" && s.store != nil {
					if arc, aErr := s.store.GetArchive(arcID); aErr == nil && arc != nil && !isArchiveTerminalFailure(arc) && strings.Contains(resp.ReplyText, "归档尚未就绪") {
						if step.StartedAt.IsZero() {
							step.StartedAt = now
						}
						step.Status = "waiting_event"
						step.OutputSummary = "归档尚未就绪，等待解压完成后自动启动诊断: " + arcID
						p.Status = "waiting_event"
						s.savePipelineAndReturn(p)
						return
					}
				}
				s.failChatPipelineStep(p, step, firstNonEmpty(resp.ReplyText, "创建诊断任务失败"))
				return
			}
			p.JobID = resp.JobID
			step.Status = "waiting_event"
			step.StartedAt = now
			step.OutputSummary = "已创建诊断任务: " + resp.JobID
			p.Status = "waiting_event"
			s.savePipelineAndReturn(p)
			s.emitChatPipelineEvent(p, "pipeline_progress", "流水线已启动分析", fmt.Sprintf("⏳ 流水线 [%s] 已启动诊断任务 `%s`（归档 `%s`），完成后将自动回传结果。", p.ID, resp.JobID, arcID), resp.WebURL)
			return

		case "post_report":
			step.StartedAt = now
			text, webURL, artifacts := s.renderChatPipelineReportText(p, latestReport)
			step.Status = "succeeded"
			step.FinishedAt = now
			step.OutputSummary = "已推送报告至群聊"
			p.NotifiedDone = true
			p.CurrentStepIndex++
			s.emitChatPipelineEventWithArtifacts(p, "pipeline_done", "流水线分析完成", text, webURL, artifacts)
			continue

		case "webhook":
			step.StartedAt = now
			if err := s.executeChatPipelineWebhook(p, step, latestReport); err != nil {
				s.failChatPipelineStep(p, step, "Webhook 回调失败: "+err.Error())
				return
			}
			step.Status = "succeeded"
			step.FinishedAt = now
			step.OutputSummary = "Webhook 回调成功"
			p.CurrentStepIndex++
			continue

		default:
			s.failChatPipelineStep(p, step, "未知步骤类型: "+step.Type)
			return
		}
	}

	p.Status = "succeeded"
	p.FinishedAt = time.Now().UTC()
	s.savePipelineAndReturn(p)
}

func (s *Server) failChatPipelineStep(p *model.ChatPipelineRun, step *model.ChatPipelineStep, reason string) {
	now := time.Now().UTC()
	step.Status = "failed"
	step.Error = reason
	step.FinishedAt = now
	p.Status = "failed"
	p.LastError = reason
	p.FinishedAt = now
	s.savePipelineAndReturn(p)
	if !p.NotifiedDone {
		p.NotifiedDone = true
		s.savePipelineAndReturn(p)
		s.emitChatPipelineEvent(p, "pipeline_failed", "流水线执行失败", fmt.Sprintf("❌ 流水线 [%s] 在步骤「%s」失败：%s", p.ID, firstNonEmpty(step.Label, step.Type), reason), "")
	}
}

func (s *Server) emitChatPipelineEvent(p *model.ChatPipelineRun, status, title, text, webURL string) {
	s.emitChatPipelineEventWithArtifacts(p, status, title, text, webURL, nil)
}

func (s *Server) emitChatPipelineEventWithArtifacts(p *model.ChatPipelineRun, status, title, text, webURL string, artifacts []model.ChatArtifactLink) {
	if s.store == nil || p == nil || strings.TrimSpace(p.GroupID) == "" {
		return
	}
	bindingID := diagnosis.ID("cbind-")
	arcID := ""
	if len(p.ArchiveIDs) > 0 {
		arcID = p.ArchiveIDs[0]
	}
	_ = s.store.SaveChatBinding(&model.ChatBindingRecord{
		ID:         bindingID,
		Channel:    p.Channel,
		GroupID:    p.GroupID,
		ThreadID:   p.ThreadID,
		PipelineID: p.ID,
		JobID:      p.JobID,
		ArchiveID:  arcID,
		Owner:      p.Owner,
		CreatedAt:  time.Now().UTC(),
	})
	maxText := 1800
	if status == "pipeline_done" {
		maxText = 3200
	}
	ev := &model.ChatOutboundEvent{
		EventID:          diagnosis.ID("cev-"),
		Channel:          p.Channel,
		GroupID:          p.GroupID,
		ThreadID:         p.ThreadID,
		ReplyToMessageID: p.ReplyToMessageID,
		MentionUserIDs:   []string{p.Owner},
		PipelineID:       p.ID,
		JobID:            p.JobID,
		BindingID:        bindingID,
		Owner:            p.Owner,
		Status:           status,
		Title:            title,
		Text:             truncateChatText(text, maxText),
		WebURL:           webURL,
		Artifacts:        artifacts,
		CreatedAt:        time.Now().UTC(),
	}
	if _, err := s.store.AppendChatOutboundEvent(ev); err == nil {
		s.notifyChatOutbound()
	}
	if status == "pipeline_done" || status == "pipeline_failed" {
		s.recordChatSessionOutbound(p.Channel, p.GroupID, p.ThreadID, title, text, p.JobID, p.ID, arcID)
	}
}

func (s *Server) renderChatPipelineReportText(p *model.ChatPipelineRun, rep *model.DiagnosisReport) (string, string, []model.ChatArtifactLink) {
	arcID := ""
	if len(p.ArchiveIDs) > 0 {
		arcID = p.ArchiveIDs[0]
	}
	// If a diagnosis job finished, reuse the shared rich job-done renderer and include pipeline/archive metadata.
	if p.JobID != "" && s.store != nil {
		if job, err := s.store.GetDiagnosis(p.JobID); err == nil && job != nil {
			title := strings.TrimSpace(job.Symptom)
			if title == "" {
				title = job.ID
			}
			webURL := s.chatWebURL("job", job.ID)
			artLinks := s.buildChatArtifactLinks(job)
			doneLines := s.buildChatJobDoneLines(job, title, artLinks)
			meta := fmt.Sprintf("流水线：%s", p.ID)
			if arcID != "" {
				meta += " · 归档：" + arcID
			}
			lines := make([]string, 0, len(doneLines)+3)
			lines = append(lines, doneLines[0], meta)
			if len(doneLines) > 1 {
				lines = append(lines, doneLines[1:]...)
			}
			if artSection := formatChatArtifactSection(artLinks); artSection != "" {
				lines = append(lines, artSection)
			}
			if webURL != "" {
				lines = append(lines, "详情："+webURL)
			}
			return strings.Join(lines, "\n"), webURL, artLinks
		}
	}
	// Otherwise render archive rule-based precheck report.
	if rep == nil && arcID != "" && s.store != nil {
		rep, _ = s.store.GetReport(arcID)
	}
	webURL := ""
	if arcID != "" {
		webURL = s.chatWebURL("archive", arcID)
	}
	if rep != nil {
		lines := []string{
			fmt.Sprintf("📊 流水线 [%s] 报告已生成（归档：%s）", p.ID, arcID),
			fmt.Sprintf("- 健康分：%d", rep.HealthScore),
			fmt.Sprintf("- 严重事件：FATAL %d / CRITICAL %d", rep.SeveritySummary["FATAL"], rep.SeveritySummary["CRITICAL"]),
		}
		if len(rep.RootCauses) > 0 {
			var rcs []string
			for i, rc := range rep.RootCauses {
				if i >= 3 {
					break
				}
				label := firstNonEmpty(rc.RuleName, rc.Description, rc.RuleID)
				if label != "" {
					rcs = append(rcs, label)
				}
			}
			if len(rcs) > 0 {
				lines = append(lines, "- 疑似根因："+truncateChatText(strings.Join(rcs, "；"), 300))
			}
		}
		if webURL != "" {
			lines = append(lines, "详情："+webURL)
		}
		return strings.Join(lines, "\n"), webURL, nil
	}
	text := fmt.Sprintf("✅ 流水线 [%s] 已完成。", p.ID)
	if webURL != "" {
		text += "\n详情：" + webURL
	}
	return text, webURL, nil
}

func (s *Server) executeChatPipelineWebhook(p *model.ChatPipelineRun, step *model.ChatPipelineStep, rep *model.DiagnosisReport) error {
	cfg := s.effectiveChatGatewayConfig()
	if err := validateChatPipelineWebhookURL(step.WebhookURL, cfg.PipelineWebhookAllowedHosts); err != nil {
		return err
	}
	payload := map[string]interface{}{
		"event":       "chat_pipeline_step",
		"pipeline_id": p.ID,
		"preset":      p.Preset,
		"owner":       p.Owner,
		"channel":     p.Channel,
		"group_id":    p.GroupID,
		"archive_ids": p.ArchiveIDs,
		"job_id":      p.JobID,
		"timestamp":   time.Now().UTC().Format(time.RFC3339),
	}
	if rep != nil {
		payload["health_score"] = rep.HealthScore
		payload["fatal"] = rep.SeveritySummary["FATAL"]
		payload["critical"] = rep.SeveritySummary["CRITICAL"]
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	timeout := time.Duration(s.pipelineStepTimeout(cfg, "webhook", step.TimeoutSec)) * time.Second
	ctx, cancel := context.WithTimeout(s.ServerContext(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, step.WebhookURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Pipeline-ID", p.ID)
	resp, err := (&http.Client{Timeout: timeout}).Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		respBody, _ := io.ReadAll(io.LimitReader(resp.Body, maxPipelineWebhookBodyBytes))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	return nil
}

// evalChatPipelineCondition evaluates lightweight boolean expressions against a DiagnosisReport.
// Supported fields: health_score, fatal, critical, root_causes.
// Supported ops: <, <=, >, >=, ==, !=, &&, ||.
func evalChatPipelineCondition(expr string, rep *model.DiagnosisReport) bool {
	expr = strings.TrimSpace(expr)
	if expr == "" {
		return true
	}
	if rep == nil {
		return false
	}
	orParts := strings.Split(expr, "||")
	for _, orPart := range orParts {
		andParts := strings.Split(orPart, "&&")
		allOK := true
		for _, clause := range andParts {
			if !evalSingleConditionClause(clause, rep) {
				allOK = false
				break
			}
		}
		if allOK {
			return true
		}
	}
	return false
}

func evalSingleConditionClause(clause string, rep *model.DiagnosisReport) bool {
	clause = strings.TrimSpace(clause)
	if clause == "" {
		return false
	}
	ops := []string{"<=", ">=", "==", "!=", "<", ">"}
	for _, op := range ops {
		idx := strings.Index(clause, op)
		if idx <= 0 {
			continue
		}
		field := strings.ToLower(strings.TrimSpace(clause[:idx]))
		valStr := strings.TrimSpace(clause[idx+len(op):])
		rhs, err := strconv.Atoi(valStr)
		if err != nil {
			return false
		}
		var lhs int
		switch field {
		case "health_score":
			lhs = rep.HealthScore
		case "fatal":
			lhs = rep.SeveritySummary["FATAL"]
		case "critical":
			lhs = rep.SeveritySummary["CRITICAL"]
		case "root_causes", "root_cause_count":
			lhs = len(rep.RootCauses)
		default:
			return false
		}
		switch op {
		case "<":
			return lhs < rhs
		case "<=":
			return lhs <= rhs
		case ">":
			return lhs > rhs
		case ">=":
			return lhs >= rhs
		case "==":
			return lhs == rhs
		case "!=":
			return lhs != rhs
		}
	}
	return false
}

// --- Event Hooks ---

func isArchiveTerminalFailure(arc *model.LogArchive) bool {
	if arc == nil {
		return false
	}
	st := strings.ToLower(strings.TrimSpace(arc.Status))
	return st == "failed" || st == "error"
}

func isArchivePendingOrExtracting(arc *model.LogArchive) bool {
	if arc == nil {
		return false
	}
	st := strings.ToLower(strings.TrimSpace(arc.Status))
	return st != "ready" && st != "failed" && st != "error"
}

// isArchiveNonReadyStatus reports whether an archive has an explicit non-ready status
// (e.g. pending/uploading/extracting/analyzing/merging/failed/error).
// Empty status is ignored so legacy unit test fixtures that only populate ExtractPath continue to work.
func isArchiveNonReadyStatus(arc *model.LogArchive) bool {
	if arc == nil {
		return true
	}
	st := strings.ToLower(strings.TrimSpace(arc.Status))
	return st != "" && st != "ready"
}

func (s *Server) checkPipelineArchivesReady(archiveIDs []string) (ready bool, waiting bool, failMsg string) {
	if s.store == nil || len(archiveIDs) == 0 {
		return false, true, ""
	}
	for _, aid := range archiveIDs {
		arc, err := s.store.GetArchive(aid)
		if err != nil || arc == nil {
			continue
		}
		if isArchiveTerminalFailure(arc) {
			msg := strings.TrimSpace(arc.ErrorMsg)
			if msg == "" {
				msg = "归档解压或处理失败"
			}
			return false, false, fmt.Sprintf("归档 %s 处理失败：%s", aid, msg)
		}
		if isArchivePendingOrExtracting(arc) {
			return false, true, ""
		}
	}
	return true, false, ""
}

// withLockedChatPipeline serializes mutations on a single pipeline ID and reloads the latest
// persisted state under the lock so concurrent sweeper ticks and event handlers never overwrite
// terminal states (such as cancellation) or emit duplicate completion notifications.
func (s *Server) withLockedChatPipeline(pipelineID string, fn func(p *model.ChatPipelineRun)) {
	if s.store == nil || strings.TrimSpace(pipelineID) == "" || fn == nil {
		return
	}
	unlock := s.chatPipelineMu.Lock(pipelineID)
	defer unlock()
	p, err := s.store.GetChatPipeline(pipelineID)
	if err != nil || p == nil || store.IsChatPipelineTerminal(p.Status) {
		return
	}
	fn(p)
}

func (s *Server) onChatPipelineArchiveReady(archive *model.LogArchive) {
	if s.store == nil || archive == nil {
		return
	}
	pipelines, err := s.store.FindChatPipelinesByArchive(archive.ID)
	if err != nil || len(pipelines) == 0 {
		return
	}
	for i := range pipelines {
		s.withLockedChatPipeline(pipelines[i].ID, func(p *model.ChatPipelineRun) {
			if p.CurrentStepIndex >= len(p.Steps) {
				return
			}
			step := &p.Steps[p.CurrentStepIndex]
			if step.Type == "upload_files" || ((step.Type == "run_solo" || step.Type == "run_squad") && p.JobID == "" && step.Status == "waiting_event") {
				if isArchiveTerminalFailure(archive) {
					msg := strings.TrimSpace(archive.ErrorMsg)
					if msg == "" {
						msg = "归档解压或处理失败"
					}
					s.failChatPipelineStep(p, step, fmt.Sprintf("归档 %s 处理失败：%s", archive.ID, msg))
					return
				}
				s.advanceChatPipeline(p, nil)
				return
			}
			if step.Type == "wait_archive_report" && isArchiveTerminalFailure(archive) {
				msg := strings.TrimSpace(archive.ErrorMsg)
				if msg == "" {
					msg = "归档解压或规则诊断失败"
				}
				s.failChatPipelineStep(p, step, fmt.Sprintf("归档 %s 处理失败：%s", archive.ID, msg))
			}
		})
	}
}

func (s *Server) onChatPipelineUploadComplete(actionID string, archiveIDs []string, errMsg string) {
	if s.store == nil || strings.TrimSpace(actionID) == "" {
		return
	}
	initial, err := s.store.FindChatPipelineByUploadAction(actionID)
	if err != nil || initial == nil {
		return
	}
	s.withLockedChatPipeline(initial.ID, func(p *model.ChatPipelineRun) {
		if strings.TrimSpace(errMsg) != "" {
			if p.CurrentStepIndex < len(p.Steps) {
				s.failChatPipelineStep(p, &p.Steps[p.CurrentStepIndex], errMsg)
			}
			return
		}
		p.ArchiveIDs = dedupNonEmptyStrings(append(p.ArchiveIDs, archiveIDs...))
		s.advanceChatPipeline(p, nil)
	})
}

func (s *Server) onChatPipelineArchiveReportReady(archive *model.LogArchive, report *model.DiagnosisReport) {
	if s.store == nil || archive == nil || report == nil {
		return
	}
	pipelines, err := s.store.FindChatPipelinesByArchive(archive.ID)
	if err != nil || len(pipelines) == 0 {
		return
	}
	for i := range pipelines {
		s.withLockedChatPipeline(pipelines[i].ID, func(p *model.ChatPipelineRun) {
			if p.CurrentStepIndex < len(p.Steps) && p.Steps[p.CurrentStepIndex].Type == "wait_archive_report" {
				s.advanceChatPipeline(p, report)
			}
		})
	}
}

func (s *Server) onChatPipelineJobEvent(job *model.DiagnosisJob, status string, _ *model.DiagnosisIssue) bool {
	if s.store == nil || job == nil {
		return false
	}
	pipelines, err := s.store.FindChatPipelinesByJob(job.ID)
	if err != nil || len(pipelines) == 0 {
		return false
	}
	status = strings.ToLower(strings.TrimSpace(status))
	notifiedByPipeline := false
	for i := range pipelines {
		s.withLockedChatPipeline(pipelines[i].ID, func(p *model.ChatPipelineRun) {
			if p.CurrentStepIndex >= len(p.Steps) {
				return
			}
			step := &p.Steps[p.CurrentStepIndex]
			if step.Type != "run_solo" && step.Type != "run_squad" {
				return
			}
			now := time.Now().UTC()
			switch status {
			case "done", "succeeded":
				step.Status = "succeeded"
				step.FinishedAt = now
				step.OutputSummary = "诊断任务已完成: " + job.ID
				p.CurrentStepIndex++
				s.advanceChatPipeline(p, nil)
				if p.NotifiedDone && strings.TrimSpace(p.GroupID) != "" {
					notifiedByPipeline = true
				}
			case "failed":
				reason := "诊断任务失败"
				if len(job.Issues) > 0 && strings.TrimSpace(job.Issues[0].Error) != "" {
					reason = truncateChatText(job.Issues[0].Error, 300)
				}
				s.failChatPipelineStep(p, step, reason)
				if p.NotifiedDone && strings.TrimSpace(p.GroupID) != "" {
					notifiedByPipeline = true
				}
			case "cancelled":
				step.Status = "cancelled"
				step.FinishedAt = now
				p.Status = "cancelled"
				p.FinishedAt = now
				s.savePipelineAndReturn(p)
			}
		})
	}
	return notifiedByPipeline
}

func (s *Server) cancelChatPipeline(u *model.User, pipelineID string) (*model.ChatPipelineRun, error) {
	if s.store == nil {
		return nil, errors.New("store unavailable")
	}
	unlock := s.chatPipelineMu.Lock(pipelineID)
	p, err := s.store.GetChatPipeline(pipelineID)
	if err != nil || p == nil {
		unlock()
		return nil, errors.New("未找到指定的流水线")
	}
	if u != nil && u.Role != "admin" && p.Owner != u.Username {
		unlock()
		return nil, errors.New("无权取消他人的流水线")
	}
	if store.IsChatPipelineTerminal(p.Status) {
		unlock()
		return p, nil
	}
	now := time.Now().UTC()
	p.Status = "cancelled"
	p.FinishedAt = now
	if p.CurrentStepIndex < len(p.Steps) {
		p.Steps[p.CurrentStepIndex].Status = "cancelled"
		p.Steps[p.CurrentStepIndex].FinishedAt = now
	}
	if p.DraftID != "" {
		_ = s.store.DeleteChatDraft(p.DraftID)
	}
	_ = s.store.SaveChatPipeline(p)
	jobID := p.JobID
	unlock()
	// Release chatPipelineMu before cancelling the linked job because publishChatJobEvent
	// re-enters onChatPipelineJobEvent.
	if jobID != "" {
		if job, jErr := s.store.GetDiagnosis(jobID); jErr == nil && job != nil {
			s.cancelDiagnosisJobBestEffort(job)
		}
	}
	return p, nil
}

func (s *Server) cancelDiagnosisJobBestEffort(job *model.DiagnosisJob) {
	if job == nil || s.store == nil {
		return
	}
	rootStatus := ""
	if len(job.Issues) > 0 {
		rootStatus = job.Issues[0].Status
	}
	if rootStatus == "done" || rootStatus == "failed" || rootStatus == "cancelled" {
		return
	}
	if err := s.store.UpdateDiagnosis(job.ID, diagnosis.Cancel); err != nil {
		log.Printf("[ChatPipeline] cancel linked job %s failed: %v", job.ID, err)
		return
	}
	if updated, err := s.store.GetDiagnosis(job.ID); err == nil && updated != nil {
		s.syncAutopilotRunForJob(updated)
		s.dispatchJobCallbackAsync(updated, "cancelled")
		s.publishChatJobEvent(updated, "cancelled", nil)
	}
}

func formatChatPipelineStatus(p *model.ChatPipelineRun) string {
	if p == nil {
		return "流水线不存在"
	}
	lines := []string{fmt.Sprintf("流水线 [%s] 状态：%s（预设：%s）", p.ID, p.Status, firstNonEmpty(p.Preset, "custom"))}
	for i, st := range p.Steps {
		icon := "⬜"
		switch st.Status {
		case "succeeded":
			icon = "✅"
		case "skipped":
			icon = "⏭️"
		case "waiting_event", "waiting_confirm", "running":
			icon = "⏳"
		case "failed", "timed_out":
			icon = "❌"
		case "cancelled":
			icon = "🚫"
		}
		line := fmt.Sprintf("%d. %s %s (%s)", i+1, icon, firstNonEmpty(st.Label, st.Type), st.Status)
		if st.OutputSummary != "" {
			line += " — " + st.OutputSummary
		} else if st.Error != "" {
			line += " — " + st.Error
		}
		lines = append(lines, line)
	}
	if len(p.ArchiveIDs) > 0 {
		lines = append(lines, "归档："+strings.Join(p.ArchiveIDs, "、"))
	}
	if p.JobID != "" {
		lines = append(lines, "任务："+p.JobID)
	}
	if p.LastError != "" {
		lines = append(lines, "错误："+p.LastError)
	}
	return strings.Join(lines, "\n")
}

// shouldSuppressChatPipelineTimeoutNotify reports whether a timed-out pipeline should
// expire silently without posting a notification to the original group chat.
func shouldSuppressChatPipelineTimeoutNotify(p *model.ChatPipelineRun, step *model.ChatPipelineStep, now time.Time) (bool, string) {
	if p == nil || step == nil {
		return true, "nil_pipeline_or_step"
	}
	if strings.EqualFold(strings.TrimSpace(step.Status), "waiting_confirm") || strings.EqualFold(strings.TrimSpace(p.Status), "waiting_confirm") {
		return true, "waiting_confirm_abandoned"
	}
	if !step.StartedAt.IsZero() && step.TimeoutSec > 0 {
		deadline := step.StartedAt.Add(time.Duration(step.TimeoutSec) * time.Second)
		overdue := now.Sub(deadline)
		if overdue > defaultPipelineSilentTimeoutGrace {
			return true, fmt.Sprintf("stale_overdue_%s", overdue.Truncate(time.Second))
		}
	}
	return false, ""
}

// sweepChatPipelines recovers missed events after restarts/HA failovers and enforces per-step timeouts.
func (s *Server) sweepChatPipelines() {
	if s.store == nil {
		return
	}
	active, err := s.store.ListActiveChatPipelines()
	if err != nil || len(active) == 0 {
		return
	}
	now := time.Now().UTC()
	for i := range active {
		id := active[i].ID
		// Self-heal missed job terminal event outside chatPipelineMu because onChatPipelineJobEvent acquires it.
		initial := &active[i]
		if initial.CurrentStepIndex < len(initial.Steps) {
			initStep := &initial.Steps[initial.CurrentStepIndex]
			if (initStep.Type == "run_solo" || initStep.Type == "run_squad") && initial.JobID != "" {
				if job, jErr := s.store.GetDiagnosis(initial.JobID); jErr == nil && job != nil && len(job.Issues) > 0 {
					st := strings.ToLower(strings.TrimSpace(job.Issues[0].Status))
					if st == "done" || st == "failed" || st == "cancelled" {
						s.onChatPipelineJobEvent(job, st, nil)
						continue
					}
				}
			}
		}

		s.withLockedChatPipeline(id, func(p *model.ChatPipelineRun) {
			if p.CurrentStepIndex >= len(p.Steps) {
				s.advanceChatPipeline(p, nil)
				return
			}
			step := &p.Steps[p.CurrentStepIndex]
			// Self-heal missed archive ready/failed event for upload_files waiting on extraction.
			if step.Type == "upload_files" && len(p.ArchiveIDs) > 0 {
				ready, waiting, failMsg := s.checkPipelineArchivesReady(p.ArchiveIDs)
				if failMsg != "" {
					s.failChatPipelineStep(p, step, failMsg)
					return
				}
				if ready && !waiting {
					s.advanceChatPipeline(p, nil)
					return
				}
			}
			// Self-heal missed archive report event (or terminal archive failure).
			if step.Type == "wait_archive_report" && len(p.ArchiveIDs) > 0 {
				if arc, aErr := s.store.GetArchive(p.ArchiveIDs[0]); aErr == nil && arc != nil {
					if isArchiveTerminalFailure(arc) {
						msg := strings.TrimSpace(arc.ErrorMsg)
						if msg == "" {
							msg = "归档解压或规则诊断失败"
						}
						s.failChatPipelineStep(p, step, fmt.Sprintf("归档 %s 处理失败：%s", arc.ID, msg))
						return
					}
					if arc.HasReport {
						if rep, rErr := s.store.GetReport(p.ArchiveIDs[0]); rErr == nil && rep != nil {
							s.advanceChatPipeline(p, rep)
							return
						}
					}
				}
			}
			// Self-heal diagnose step waiting for archive readiness (JobID not created yet).
			if (step.Type == "run_solo" || step.Type == "run_squad") && p.JobID == "" && step.Status == "waiting_event" && len(p.ArchiveIDs) > 0 {
				ready, waiting, failMsg := s.checkPipelineArchivesReady(p.ArchiveIDs)
				if failMsg != "" {
					s.failChatPipelineStep(p, step, failMsg)
					return
				}
				if ready && !waiting {
					s.advanceChatPipeline(p, nil)
					return
				}
			}
			// Enforce step timeout.
			if !step.StartedAt.IsZero() && step.TimeoutSec > 0 && now.Sub(step.StartedAt) > time.Duration(step.TimeoutSec)*time.Second {
				suppressNotify, suppressReason := shouldSuppressChatPipelineTimeoutNotify(p, step, now)
				step.Status = "timed_out"
				step.Error = fmt.Sprintf("步骤超时（>%ds）", step.TimeoutSec)
				step.FinishedAt = now
				p.Status = "timed_out"
				p.LastError = step.Error
				p.FinishedAt = now
				if suppressNotify {
					p.NotifiedDone = true
					s.savePipelineAndReturn(p)
					log.Printf("[ChatPipeline] silently timed out pipeline %s (step=%s reason=%s)", p.ID, firstNonEmpty(step.Label, step.Type), suppressReason)
				} else if !p.NotifiedDone {
					p.NotifiedDone = true
					s.savePipelineAndReturn(p)
					s.emitChatPipelineEvent(p, "pipeline_failed", "流水线超时", fmt.Sprintf("⏱️ 流水线 [%s] 在步骤「%s」超时（>%ds）。", p.ID, firstNonEmpty(step.Label, step.Type), step.TimeoutSec), "")
				} else {
					s.savePipelineAndReturn(p)
				}
			}
		})
	}
}

func (s *Server) startChatPipelineSweeper(ctx context.Context) {
	if ctx == nil {
		return
	}
	ticker := time.NewTicker(20 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if active, _ := s.isSchedulerActive(); !active {
				continue
			}
			s.sweepChatPipelines()
		}
	}
}

// --- MCP Tools ---

func (s *Server) mcpSubmitChatPipeline(ctx context.Context, u *model.User, args map[string]interface{}) (interface{}, error) {
	sess := chatMCPSessionFromContext(ctx)
	preset := mcpArgString(args, "preset")
	archiveIDs := mcpArgStringSlice(args, "archive_ids")
	actionID := mcpArgString(args, "upload_action_id")
	squadID := mcpArgString(args, "squad_id")
	agentID := mcpArgString(args, "agent_id")
	title := mcpArgString(args, "title")
	desc := mcpArgString(args, "description")
	workflowType := mcpArgString(args, "workflow_type")
	idempKey := mcpArgString(args, "idempotency_key")
	webhookURL := mcpArgString(args, "webhook_url")

	channel := "im"
	groupID := mcpArgString(args, "group_id")
	threadID := mcpArgString(args, "thread_id")
	replyMsgID := ""
	incidentSummary := ""
	sourceMode := "mcp"
	if sess != nil {
		channel = firstNonEmpty(sess.InboundReq.Channel, "im")
		groupID = firstNonEmpty(groupID, sess.InboundReq.GroupID)
		threadID = firstNonEmpty(threadID, sess.InboundReq.ThreadID)
		replyMsgID = sess.InboundReq.MessageID
		if idempKey == "" && replyMsgID != "" {
			idempKey = channel + ":" + groupID + ":" + replyMsgID + ":" + firstNonEmpty(preset, "pipeline")
		}
		if len(archiveIDs) == 0 && actionID == "" {
			sess.mu.Lock()
			if len(sess.ArchiveIDs) > 0 {
				archiveIDs = append([]string(nil), sess.ArchiveIDs...)
			}
			if len(sess.BridgeActions) > 0 {
				actionID = sess.BridgeActions[len(sess.BridgeActions)-1].ActionID
			}
			sess.mu.Unlock()
		}
		sourceMode = "executor_mcp"
	}

	if actionID != "" && !strings.HasPrefix(actionID, "cact-") {
		return nil, fmt.Errorf("upload_action_id=%q 无效：该值应为 im_trigger_upload 返回的 cact- 动作 ID，禁止传入 im_list_files 的 ref_id（如 f-...）。请先调用 im_trigger_upload(target_ref_ids=[...]) 触发桥接上传后再提交流水线。", actionID)
	}
	if sess != nil && actionID != "" {
		foundAction := false
		sess.mu.Lock()
		for _, ba := range sess.BridgeActions {
			if ba.ActionID == actionID {
				foundAction = true
				break
			}
		}
		sess.mu.Unlock()
		if !foundAction {
			return nil, fmt.Errorf("当前会话中未找到 upload_action_id=%q 对应的桥接上传动作，请先调用 im_trigger_upload 下发上传任务。", actionID)
		}
	}
	if sess != nil && actionID == "" && len(archiveIDs) == 0 {
		return nil, errors.New("未找到可关联的归档 ID 或上传动作（cact-...）：请先调用 im_trigger_upload 触发日志包上传，或传入已有 archive_ids。")
	}

	allowBlankSymptom := mcpArgBool(args, "allow_blank_symptom")
	normPresetCheck := strings.ToLower(strings.TrimSpace(preset))
	if (normPresetCheck == "upload_and_squad" || normPresetCheck == "auto_squad" || normPresetCheck == "squad" ||
		normPresetCheck == "upload_and_solo" || normPresetCheck == "auto_solo" || normPresetCheck == "solo") &&
		!allowBlankSymptom && !hasMeaningfulChatSymptom(firstNonEmpty(desc, incidentSummary)) {
		return nil, errors.New("缺少明确的故障现象描述：请先调用 im_get_context 和 get_archive_report 提取故障线索；若仍无明确现象，请向用户追问（现象/时间窗/节点）或提示其回复「全局体检」；仅在用户明确选择无目标全量巡检时才允许传入 allow_blank_symptom=true。")
	}
	if allowBlankSymptom && !hasMeaningfulChatSymptom(firstNonEmpty(desc, incidentSummary)) {
		arcHint := ""
		if len(archiveIDs) > 0 {
			arcHint = archiveIDs[0]
		}
		desc = buildExploratoryTriagePrompt(arcHint)
	}

	var customSteps []model.ChatPipelineStep
	if webhookURL != "" {
		cfg := s.effectiveChatGatewayConfig()
		baseSteps, normPreset, err := buildPresetPipelineSteps(preset, cfg, chatPipelineStartParams{
			SquadID:      squadID,
			AgentID:      agentID,
			WorkflowType: workflowType,
		})
		if err != nil {
			return nil, err
		}
		baseSteps = append(baseSteps, model.ChatPipelineStep{
			ID:         "webhook",
			Type:       "webhook",
			Status:     "pending",
			Label:      "Webhook 回调",
			WebhookURL: webhookURL,
		})
		customSteps = baseSteps
		preset = normPreset
	}

	// Verify archive access when caller explicitly passes archive_ids.
	for _, aid := range archiveIDs {
		if !s.canUserAccessArchive(u, aid) {
			return nil, fmt.Errorf("无权访问归档 %s", aid)
		}
	}

	p, err := s.createChatPipeline(u, chatPipelineStartParams{
		SourceMode:       sourceMode,
		Preset:           preset,
		Channel:          channel,
		GroupID:          groupID,
		ThreadID:         threadID,
		ReplyToMessageID: replyMsgID,
		IdempotencyKey:   idempKey,
		UploadActionID:   actionID,
		ArchiveIDs:       archiveIDs,
		Title:            title,
		Description:      desc,
		IncidentSummary:  incidentSummary,
		SquadID:          squadID,
		AgentID:          agentID,
		WorkflowType:     workflowType,
		Steps:            customSteps,
	})
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"ok":          true,
		"pipeline_id": p.ID,
		"preset":      p.Preset,
		"status":      p.Status,
		"archive_ids": p.ArchiveIDs,
		"job_id":      p.JobID,
		"summary":     formatChatPipelineStatus(p),
		"hint":        "流水线已持久化托管执行，完成后将自动推送结果回原群聊，无需继续等待或轮询。",
	}, nil
}

func (s *Server) mcpGetChatPipeline(_ context.Context, u *model.User, args map[string]interface{}) (interface{}, error) {
	id := mcpArgString(args, "pipeline_id")
	if id == "" {
		return nil, errors.New("pipeline_id is required")
	}
	p, err := s.store.GetChatPipeline(id)
	if err != nil || p == nil {
		return nil, errors.New("未找到指定的流水线")
	}
	if u.Role != "admin" && p.Owner != u.Username {
		return nil, errors.New("无权查看他人的流水线")
	}
	return p, nil
}

func (s *Server) mcpListChatPipelines(_ context.Context, u *model.User, args map[string]interface{}) (interface{}, error) {
	owner := u.Username
	if u.Role == "admin" {
		owner = mcpArgString(args, "owner")
	}
	status := mcpArgString(args, "status")
	limit := mcpArgInt(args, "limit", 20)
	list, err := s.store.ListChatPipelines(owner, status, limit)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"pipelines": list,
		"count":     len(list),
	}, nil
}

func (s *Server) mcpCancelChatPipeline(_ context.Context, u *model.User, args map[string]interface{}) (interface{}, error) {
	id := mcpArgString(args, "pipeline_id")
	if id == "" {
		return nil, errors.New("pipeline_id is required")
	}
	p, err := s.cancelChatPipeline(u, id)
	if err != nil {
		return nil, err
	}
	return map[string]interface{}{
		"ok":          true,
		"pipeline_id": p.ID,
		"status":      p.Status,
		"summary":     formatChatPipelineStatus(p),
	}, nil
}

// --- HTTP Admin/User Management API ---

func (s *Server) handleChatPipelines(w http.ResponseWriter, r *http.Request) {
	u, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	owner := u.Username
	if u.Role == "admin" {
		owner = strings.TrimSpace(r.URL.Query().Get("owner"))
	}
	status := strings.TrimSpace(r.URL.Query().Get("status"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
	if limit <= 0 {
		limit = 50
	}
	list, err := s.store.ListChatPipelines(owner, status, limit)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	if list == nil {
		list = []model.ChatPipelineRun{}
	}
	writeJSON(w, http.StatusOK, map[string]interface{}{"pipelines": list})
}

func (s *Server) handleChatPipelineByID(w http.ResponseWriter, r *http.Request) {
	u, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/chat/pipelines/")
	rest = strings.Trim(rest, "/")
	if rest == "" {
		http.NotFound(w, r)
		return
	}
	parts := strings.Split(rest, "/")
	id := parts[0]
	if len(parts) == 2 && parts[1] == "cancel" {
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		p, err := s.cancelChatPipeline(u, id)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "pipeline": p})
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	p, err := s.store.GetChatPipeline(id)
	if err != nil || p == nil {
		http.NotFound(w, r)
		return
	}
	if u.Role != "admin" && p.Owner != u.Username {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	writeJSON(w, http.StatusOK, p)
}
