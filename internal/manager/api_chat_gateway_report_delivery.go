package manager

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

var (
	sendReportWordRe       = regexp.MustCompile(`(?i)(?:发|发送|传|推送|把)[^\n]{0,24}(?:报告|docx|html|md)|(?:报告|docx|html|md)[^\n]{0,8}(?:发给我|发群里|发出来|发一下)|send\s+report`)
	regenerateReportWordRe = regexp.MustCompile(`(?i)(?:重新生成|重生成|重写|重新撰写|重新编写|重跑)[^\n]{0,64}(?:报告|报告员|报告专家)|调用报告(?:专家|员)|(?:生成|撰写|编写|制作|出一份|出份|出一篇)[^\n]{0,16}(?:正式|完整|诊断|分析|docx|word|html|md|markdown)?[^\n]{0,8}报告|regenerate\s+(?:the\s+)?(?:[^\n]{0,48}\s+)?report|generate\s+(?:a\s+|the\s+)?(?:formal\s+|docx\s+|html\s+|md\s+)?report|rerun\s+reporter|rewrite\s+(?:the\s+)?(?:[^\n]{0,48}\s+)?report`)
	reportFormatMDWordRe   = regexp.MustCompile(`(?i)(?:^|[^a-z])md(?:[^a-z]|$)`)
)

func extractRequestedReportFormat(t string) string {
	low := strings.ToLower(t)
	switch {
	case strings.Contains(low, "docx") || strings.Contains(low, "word"):
		return "docx"
	case strings.Contains(low, "html"):
		return "html"
	case strings.Contains(low, "markdown") || reportFormatMDWordRe.MatchString(low):
		return "md"
	default:
		return ""
	}
}

func parseSendReportCommand(text string) (format string, ok bool) {
	t := strings.TrimSpace(text)
	if t == "" {
		return "", false
	}
	if !sendReportWordRe.MatchString(t) {
		return "", false
	}
	return extractRequestedReportFormat(t), true
}

func parseRegenerateReportCommand(text string) (format string, ok bool) {
	t := strings.TrimSpace(text)
	if t == "" {
		return "", false
	}
	if !regenerateReportWordRe.MatchString(t) {
		return "", false
	}
	return extractRequestedReportFormat(t), true
}

// isUnboundHistoricalTaskReportRequest guards unbound natural-language report shortcuts so
// messages referring to uploads, archives, or new analysis/diagnosis tasks are never hijacked.
func isUnboundHistoricalTaskReportRequest(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" || hasQuestionOrNegationCue(t) {
		return false
	}
	low := strings.ToLower(t)
	for _, block := range []string{"arc_", "arc-", "上传", "排查", "分析日志", "归档", "upload", "diagnose", "analyze", "triage", "/squad", "/solo"} {
		if strings.Contains(low, block) {
			return false
		}
	}
	if strings.Contains(low, "分析") && !strings.Contains(low, "分析报告") && !strings.Contains(low, "历史任务") && !strings.Contains(low, "最近任务") {
		return false
	}
	for _, hint := range []string{"历史", "最近", "最新", "上次", "刚才", "已完成", "任务", "recent", "latest", "last"} {
		if strings.Contains(low, hint) {
			return true
		}
	}
	return len([]rune(t)) <= 36
}

func (s *Server) handleChatJobSubroute(w http.ResponseWriter, r *http.Request) {
	if err := s.authenticateChatGateway(r); err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/api/chat/v1/jobs/")
	parts := strings.Split(rest, "/")
	if len(parts) != 3 {
		http.Error(w, "Not found", http.StatusNotFound)
		return
	}
	jobID, err1 := url.PathUnescape(parts[0])
	kind := parts[1]
	itemID, err2 := url.PathUnescape(parts[2])
	if err1 != nil || err2 != nil || strings.TrimSpace(jobID) == "" || strings.TrimSpace(itemID) == "" {
		http.Error(w, "Invalid path", http.StatusBadRequest)
		return
	}

	job, err := s.store.GetDiagnosis(jobID)
	if err != nil || job == nil {
		http.Error(w, "Job not found", http.StatusNotFound)
		return
	}
	reqCh := strings.TrimSpace(r.Header.Get("X-Chat-Channel"))
	reqGroup := strings.TrimSpace(r.Header.Get("X-Chat-Group-ID"))
	originMatch := strings.TrimSpace(job.ExternalGroupID) != "" &&
		reqCh != "" && reqGroup != "" &&
		strings.EqualFold(reqCh, strings.TrimSpace(job.ExternalChannel)) &&
		reqGroup == strings.TrimSpace(job.ExternalGroupID)
	bindingMatch := reqCh != "" && reqGroup != "" && s.store.HasChatBindingForJob(reqCh, reqGroup, job.ID)
	if !originMatch && !bindingMatch {
		http.Error(w, "Forbidden: channel or group mismatch", http.StatusForbidden)
		return
	}

	switch kind {
	case "artifacts":
		s.serveChatJobArtifact(w, r, job, itemID)
	case "media":
		s.serveChatJobMedia(w, r, job, itemID)
	default:
		http.Error(w, "Not found", http.StatusNotFound)
	}
}

func (s *Server) serveChatJobArtifact(w http.ResponseWriter, r *http.Request, job *model.DiagnosisJob, artifactID string) {
	var target *model.AnalysisArtifact
	for i := range job.Artifacts {
		if job.Artifacts[i].ID == artifactID && (job.Artifacts[i].Status == "finalized" || job.Artifacts[i].Status == "verified") {
			target = &job.Artifacts[i]
			break
		}
	}
	if target == nil {
		http.Error(w, "Artifact not found", http.StatusNotFound)
		return
	}
	diskPath := s.artifactDataPath(target.ID)
	data, err := os.ReadFile(diskPath)
	if err != nil {
		http.Error(w, "Artifact file unavailable", http.StatusNotFound)
		return
	}
	ct := safeArtifactDownloadContentType(target.Filename, target.ContentType)
	fallback := asciiFallbackFilename(target.Filename)
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, fallback, url.PathEscape(target.Filename)))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) serveChatJobMedia(w http.ResponseWriter, r *http.Request, job *model.DiagnosisJob, imageID string) {
	if strings.TrimSpace(job.ArchiveID) == "" {
		http.Error(w, "Archive unavailable", http.StatusNotFound)
		return
	}
	arc, err := s.store.GetArchive(job.ArchiveID)
	if err != nil || arc == nil {
		http.Error(w, "Archive not found", http.StatusNotFound)
		return
	}
	manifest, err := s.loadArchiveChatMediaManifest(r.Context(), arc)
	if err != nil || manifest == nil {
		http.Error(w, "Media manifest not found", http.StatusNotFound)
		return
	}
	var item *model.ChatMediaItem
	for i := range manifest.Items {
		if manifest.Items[i].ImageID == imageID {
			item = &manifest.Items[i]
			break
		}
	}
	if item == nil {
		http.Error(w, "Image not found", http.StatusNotFound)
		return
	}
	data, err := s.loadArchiveRelativeBytes(r.Context(), arc, item.RelPath, model.MaxChatMediaBytes)
	if err != nil {
		http.Error(w, "Image file unavailable", http.StatusNotFound)
		return
	}
	ct := strings.TrimSpace(item.MimeType)
	if ct == "" {
		ct = "application/octet-stream"
	}
	name := filepath.Base(item.RelPath)
	fallback := asciiFallbackFilename(name)
	w.Header().Set("Content-Type", ct)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"; filename*=UTF-8''%s`, fallback, url.PathEscape(name)))
	w.Header().Set("Content-Length", fmt.Sprintf("%d", len(data)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) selectPreferredReportLink(job *model.DiagnosisJob, requestedFormat string) *model.ChatArtifactLink {
	links := s.buildChatArtifactLinks(job)
	if len(links) == 0 {
		return nil
	}
	bestIdx := -1
	bestRank := 100
	for i := range links {
		if !strings.EqualFold(links[i].FileType, "report") {
			continue
		}
		ext := strings.TrimPrefix(strings.ToLower(filepath.Ext(links[i].Filename)), ".")
		if requestedFormat != "" && ext != requestedFormat {
			continue
		}
		rank := reportFormatPreferenceRank(links[i].Filename)
		if rank < bestRank {
			bestRank = rank
			bestIdx = i
		}
	}
	if bestIdx < 0 {
		return nil
	}
	cp := links[bestIdx]
	return &cp
}

func (s *Server) handleSendReportReply(ctx context.Context, req model.ChatInboundRequest, job *model.DiagnosisJob, binding *model.ChatBindingRecord, rootStatus, format, prefix, webURL string) model.ChatInboundResponse {
	if rootStatus != "done" {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "send_report_not_ready",
			ReplyText:      prefix + fmt.Sprintf("[%s] 任务当前状态为 %s，仅诊断完成（done）后支持生成并发送正式报告。", job.ID, rootStatus),
			JobID:          job.ID,
			BindingID:      binding.ID,
			WebURL:         webURL,
			MentionUserIDs: []string{req.SenderID},
		}
	}
	chosen := s.selectPreferredReportLink(job, format)
	if chosen == nil {
		// On-demand deterministic hydration from reporter skeleton (if any) or root report/summary.
		skeleton := ""
		repIssueID := job.Issues[0].ID
		for idx := range job.Issues {
			if job.Issues[idx].Kind == model.IssueKindReporter && job.Issues[idx].Result != nil && strings.TrimSpace(job.Issues[idx].Result.Report) != "" {
				skeleton = job.Issues[idx].Result.Report
				repIssueID = job.Issues[idx].ID
				break
			}
		}
		if skeleton == "" && job.Issues[0].Result != nil {
			skeleton = strings.TrimSpace(job.Issues[0].Result.Report)
			if skeleton == "" {
				skeleton = strings.TrimSpace(job.Issues[0].Result.Summary)
			}
		}
		if skeleton == "" {
			return model.ChatInboundResponse{
				OK:             true,
				Action:         "send_report_empty",
				ReplyText:      prefix + fmt.Sprintf("[%s] 暂无可用于导出发送的报告内容。", job.ID),
				JobID:          job.ID,
				BindingID:      binding.ID,
				WebURL:         webURL,
				MentionUserIDs: []string{req.SenderID},
			}
		}
		pol := job.Config.ResolvedReportDelivery.Clone()
		if pol == nil {
			pol = &model.ReportDeliveryPolicy{}
		}
		if format != "" {
			pol.Formats = []string{format}
		} else {
			pol.Formats = []string{"docx", "md"}
		}
		hCtx, cancel := context.WithTimeout(ctx, 60*time.Second)
		_, _, _, err := s.hydrateAndPersistJobReports(hCtx, job, repIssueID, skeleton, pol)
		cancel()
		if err != nil {
			return model.ChatInboundResponse{
				OK:             true,
				Action:         "error",
				ReplyText:      prefix + fmt.Sprintf("[%s] 生成报告失败：%v", job.ID, err),
				JobID:          job.ID,
				BindingID:      binding.ID,
				WebURL:         webURL,
				MentionUserIDs: []string{req.SenderID},
			}
		}
		if fresh, e := s.store.GetDiagnosis(job.ID); e == nil && fresh != nil {
			job = fresh
		}
		chosen = s.selectPreferredReportLink(job, format)
	}
	if chosen == nil {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "send_report_missing",
			ReplyText:      prefix + fmt.Sprintf("[%s] 未找到可发送的报告文件。", job.ID),
			JobID:          job.ID,
			BindingID:      binding.ID,
			WebURL:         webURL,
			MentionUserIDs: []string{req.SenderID},
		}
	}

	maxMB := 20
	if job.Config.ResolvedReportDelivery != nil {
		maxMB = job.Config.ResolvedReportDelivery.EffectiveMaxIMFileSizeMB()
	}
	maxBytes := int64(maxMB) * 1024 * 1024
	if maxBytes > 0 && chosen.SizeBytes > maxBytes {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "send_report_too_large",
			ReplyText:      prefix + fmt.Sprintf("[%s] 报告 %s（%s）超过 IM 直发上限 %d MB，请通过链接下载：%s", job.ID, chosen.Filename, formatArtifactSizeHuman(chosen.SizeBytes), maxMB, chosen.DownloadURL),
			JobID:          job.ID,
			BindingID:      binding.ID,
			WebURL:         webURL,
			MentionUserIDs: []string{req.SenderID},
		}
	}

	chosen.DeliverToIM = true
	chosen.MediaKind = "file"
	if chosen.GatewayPath == "" {
		chosen.GatewayPath = fmt.Sprintf("/api/chat/v1/jobs/%s/artifacts/%s", url.PathEscape(job.ID), url.PathEscape(chosen.ArtifactID))
	}

	ch := firstNonEmpty(req.Channel, job.ExternalChannel)
	gid := firstNonEmpty(req.GroupID, job.ExternalGroupID)
	ev := &model.ChatOutboundEvent{
		EventID:          diagnosis.ID("cev-"),
		Channel:          ch,
		GroupID:          gid,
		ThreadID:         firstNonEmpty(req.ThreadID, job.ExternalThreadID),
		ReplyToMessageID: req.MessageID,
		MentionUserIDs:   []string{req.SenderID},
		JobID:            job.ID,
		BindingID:        binding.ID,
		Status:           "report_ready",
		Title:            chosen.Filename,
		Text:             fmt.Sprintf("📝 [%s] 正在发送诊断报告：%s（%s）", job.ID, chosen.Filename, formatArtifactSizeHuman(chosen.SizeBytes)),
		WebURL:           webURL,
		Artifacts:        []model.ChatArtifactLink{*chosen},
		CreatedAt:        time.Now().UTC(),
	}
	if _, err := s.store.AppendChatOutboundEvent(ev); err == nil {
		s.notifyChatOutbound()
	} else {
		log.Printf("[ChatGateway] append send_report outbound event failed job=%s: %v", job.ID, err)
	}
	newBind := s.saveChatJobReplyBinding(req, job)
	return model.ChatInboundResponse{
		OK:             true,
		Action:         "send_report",
		ReplyText:      prefix + fmt.Sprintf("[%s] 已提交报告文件 %s 发送至群聊。", job.ID, chosen.Filename),
		JobID:          job.ID,
		BindingID:      firstNonEmpty(newBind, binding.ID),
		WebURL:         webURL,
		MentionUserIDs: []string{req.SenderID},
	}
}

func (s *Server) handleRegenerateReportReply(ctx context.Context, u *model.User, req model.ChatInboundRequest, job *model.DiagnosisJob, binding *model.ChatBindingRecord, rootStatus, format, prefix, webURL string) model.ChatInboundResponse {
	_ = ctx
	if !canManageSquadTask(u, job) {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "forbidden",
			ReplyText:      prefix + fmt.Sprintf("该任务由 @%s 发起，仅管理员或任务创建者可重新生成报告。", job.Owner),
			JobID:          job.ID,
			BindingID:      binding.ID,
			WebURL:         webURL,
			MentionUserIDs: []string{req.SenderID},
		}
	}
	if rootStatus != "done" {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "regenerate_report_not_ready",
			ReplyText:      prefix + fmt.Sprintf("[%s] 任务当前状态为 %s，仅诊断完成（done）后支持调用报告专家重新生成报告（不会触发重新诊断）。", job.ID, rootStatus),
			JobID:          job.ID,
			BindingID:      binding.ID,
			WebURL:         webURL,
			MentionUserIDs: []string{req.SenderID},
		}
	}
	agent, err := s.startReporterRerunAsync(job.ID, "", format, &req)
	if err != nil {
		if errors.Is(err, errReporterAlreadyRunning) {
			newBind := s.saveChatJobReplyBinding(req, job)
			return model.ChatInboundResponse{
				OK:             true,
				Action:         "report_regenerating",
				ReplyText:      prefix + fmt.Sprintf("[%s] 报告专家正在生成中，请稍候完成后自动推送至群聊。", job.ID),
				JobID:          job.ID,
				BindingID:      firstNonEmpty(newBind, binding.ID),
				WebURL:         webURL,
				MentionUserIDs: []string{req.SenderID},
			}
		}
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "error",
			ReplyText:      prefix + fmt.Sprintf("[%s] 重新生成报告失败：%v", job.ID, err),
			JobID:          job.ID,
			BindingID:      binding.ID,
			WebURL:         webURL,
			MentionUserIDs: []string{req.SenderID},
		}
	}
	newBind := s.saveChatJobReplyBinding(req, job)
	agentLabel := "专职报告员"
	if agent != nil && strings.TrimSpace(agent.Name) != "" {
		agentLabel = fmt.Sprintf("专职报告员【%s】", strings.TrimSpace(agent.Name))
	}
	fmtLabel := ""
	if format != "" {
		fmtLabel = fmt.Sprintf("（格式：%s）", strings.ToUpper(format))
	}
	return model.ChatInboundResponse{
		OK:             true,
		Action:         "report_regenerating",
		ReplyText:      prefix + fmt.Sprintf("📝 [%s] 已开始调用%s基于既有诊断结论重新生成报告%s，不会触发重新诊断，完成后将自动推送至群聊。", job.ID, agentLabel, fmtLabel),
		JobID:          job.ID,
		BindingID:      firstNonEmpty(newBind, binding.ID),
		WebURL:         webURL,
		MentionUserIDs: []string{req.SenderID},
	}
}
