package manager

import (
	"bytes"
	"fmt"
	"log"
	"net/http"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

var chatArchiveExts = []string{
	".tar.gz", ".tgz", ".tar.bz2", ".tbz2", ".tar.xz", ".txz", ".tar.zst",
	".tar", ".zip", ".7z", ".rar", ".gz", ".bz2", ".xz", ".zst",
}

var chatLogExts = []string{".log", ".txt", ".out", ".err", ".trace", ".dump"}

var chatImageExts = []string{".png", ".jpg", ".jpeg", ".webp", ".gif", ".bmp"}

func classifyChatFileKind(name, mime string) string {
	lowName := strings.ToLower(strings.TrimSpace(name))
	lowMime := strings.ToLower(strings.TrimSpace(mime))
	for _, ext := range chatArchiveExts {
		if strings.HasSuffix(lowName, ext) {
			return "archive"
		}
	}
	for _, ext := range chatLogExts {
		if strings.HasSuffix(lowName, ext) {
			return "log"
		}
	}
	for _, ext := range chatImageExts {
		if strings.HasSuffix(lowName, ext) {
			return "image"
		}
	}
	if strings.HasPrefix(lowMime, "image/") {
		return "image"
	}
	if strings.Contains(lowMime, "zip") || strings.Contains(lowMime, "tar") || strings.Contains(lowMime, "gzip") || strings.Contains(lowMime, "x-7z") || strings.Contains(lowMime, "compressed") {
		return "archive"
	}
	if strings.HasPrefix(lowMime, "text/plain") {
		return "log"
	}
	return "other"
}

func isUploadableChatFile(ref model.ChatFileRef) bool {
	kind := strings.ToLower(strings.TrimSpace(ref.Kind))
	if kind == "" {
		kind = classifyChatFileKind(ref.Name, ref.MimeType)
	}
	return kind == "archive" || kind == "log"
}

func normalizeChatFileRef(ref model.ChatFileRef, defaultSource, defaultMsgID, defaultSender string, idx int) model.ChatFileRef {
	ref.Name = strings.TrimSpace(ref.Name)
	if ref.Name == "" && ref.IMFileKey != "" {
		ref.Name = filepath.Base(ref.IMFileKey)
	}
	if strings.TrimSpace(ref.Kind) == "" {
		ref.Kind = classifyChatFileKind(ref.Name, ref.MimeType)
	}
	if strings.TrimSpace(ref.Source) == "" {
		ref.Source = defaultSource
	}
	if strings.TrimSpace(ref.MessageID) == "" {
		ref.MessageID = defaultMsgID
	}
	if strings.TrimSpace(ref.SenderID) == "" {
		ref.SenderID = defaultSender
	}
	if strings.TrimSpace(ref.RefID) == "" {
		if strings.TrimSpace(ref.IMFileKey) != "" {
			ref.RefID = "f-" + sanitizeTagToken(ref.IMFileKey, 20)
		} else {
			ref.RefID = fmt.Sprintf("f-%s-%d", defaultSource, idx)
		}
	}
	return ref
}

func collectChatFilePool(req model.ChatInboundRequest) []model.ChatFileRef {
	var pool []model.ChatFileRef
	seen := make(map[string]struct{})
	add := func(ref model.ChatFileRef, source, msgID, sender string) {
		ref = normalizeChatFileRef(ref, source, msgID, sender, len(pool)+1)
		key := ref.IMFileKey
		if key == "" {
			key = ref.RefID + "|" + ref.MessageID + "|" + ref.Name
		}
		if _, dup := seen[key]; dup {
			return
		}
		seen[key] = struct{}{}
		pool = append(pool, ref)
	}
	for _, r := range req.FileRefs {
		add(r, "current", req.MessageID, req.SenderID)
	}
	if req.QuotedMessage != nil {
		for _, r := range req.QuotedMessage.FileRefs {
			add(r, "quoted", req.QuotedMessage.MessageID, req.QuotedMessage.SenderID)
		}
		if req.QuotedMessage.ParentQuote != nil {
			for _, r := range req.QuotedMessage.ParentQuote.FileRefs {
				add(r, "quoted", req.QuotedMessage.ParentQuote.MessageID, req.QuotedMessage.ParentQuote.SenderID)
			}
		}
	}
	for _, r := range req.CandidateFiles {
		add(r, "recent", r.MessageID, r.SenderID)
	}
	return pool
}

func filterUploadableRefs(refs []model.ChatFileRef) []model.ChatFileRef {
	var out []model.ChatFileRef
	for _, r := range refs {
		if isUploadableChatFile(r) {
			out = append(out, r)
		}
	}
	return out
}

func quotedFileRefs(req model.ChatInboundRequest) []model.ChatFileRef {
	var out []model.ChatFileRef
	if req.QuotedMessage == nil {
		return out
	}
	for i, r := range req.QuotedMessage.FileRefs {
		out = append(out, normalizeChatFileRef(r, "quoted", req.QuotedMessage.MessageID, req.QuotedMessage.SenderID, i+1))
	}
	if req.QuotedMessage.ParentQuote != nil {
		for i, r := range req.QuotedMessage.ParentQuote.FileRefs {
			out = append(out, normalizeChatFileRef(r, "quoted", req.QuotedMessage.ParentQuote.MessageID, req.QuotedMessage.ParentQuote.SenderID, len(out)+i+1))
		}
	}
	return out
}

func (s *Server) checkChatUploadPreconditions(u *model.User, cfg model.ChatGatewayConfig, refs []model.ChatFileRef) (string, string) {
	if u == nil || !u.HasPermission(model.PermArchiveUpload) {
		return "forbidden", "你缺少日志上传权限 (archive:upload)，请联系管理员开通。"
	}
	if len(refs) == 0 {
		return "missing_attachment", "未检测到可上传的日志包附件。请确认桥接端 Adapter 已将附件（或引用消息中的文件）上报。"
	}
	var uploadable []model.ChatFileRef
	hasImage := false
	var rejected []string
	for _, r := range refs {
		if isUploadableChatFile(r) {
			uploadable = append(uploadable, r)
		} else if classifyChatFileKind(r.Name, r.MimeType) == "image" {
			hasImage = true
			rejected = append(rejected, r.Name)
		} else {
			rejected = append(rejected, r.Name)
		}
	}
	if len(uploadable) == 0 {
		if hasImage {
			return "unsupported_file", fmt.Sprintf("引用/附件中的文件均为图片（%s），当前上传仅支持日志压缩包（.tar.gz/.tgz/.zip/.7z/.rar 等）或日志文件（.log/.txt）。如需分析报错截图，请发送“总结这个报错截图”。", strings.Join(rejected, "、"))
		}
		return "unsupported_file", fmt.Sprintf("检测到不支持的文件类型（%s），仅支持日志压缩包（.tar.gz/.tgz/.zip/.7z/.rar/.gz 等）或日志文件（.log/.txt）。", strings.Join(rejected, "、"))
	}
	maxMB := cfg.MaxUploadSizeMB
	if maxMB <= 0 {
		maxMB = 2048
	}
	maxBytes := int64(maxMB) * 1024 * 1024
	var totalSize int64
	for _, r := range uploadable {
		if r.Size > 0 && r.Size > maxBytes {
			return "file_too_large", fmt.Sprintf("文件 %s 大小（%s）超过单文件上传上限（%d MB）。", r.Name, formatChatBytes(r.Size), maxMB)
		}
		if r.Size > 0 {
			totalSize += r.Size
		}
	}
	if totalSize > 0 && s.store != nil {
		if err := s.store.CheckUserQuota(u.Username, totalSize); err != nil {
			return "quota_exceeded", fmt.Sprintf("存储配额不足，无法上传（需 %s）：%s", formatChatBytes(totalSize), err.Error())
		}
	}
	return "", ""
}

func (s *Server) findExistingUploadedArchive(channel, groupID string, ref model.ChatFileRef) *model.ChatFileUploadRecord {
	if s.store == nil {
		return nil
	}
	var rec *model.ChatFileUploadRecord
	if strings.TrimSpace(ref.IMFileKey) != "" {
		rec, _ = s.store.FindChatFileUploadByKey(channel, groupID, ref.IMFileKey)
	}
	if rec == nil && strings.TrimSpace(ref.SHA256) != "" {
		rec, _ = s.store.FindChatFileUploadBySHA256(channel, groupID, ref.SHA256)
	}
	if rec == nil || rec.ArchiveID == "" {
		return nil
	}
	if arc, err := s.store.GetArchive(rec.ArchiveID); err != nil || arc == nil {
		return nil
	}
	return rec
}

func (s *Server) ensureUniqueChatTag(base string) string {
	clean := sanitizeTagToken(base, 40)
	if clean == "" {
		clean = fmt.Sprintf("chat-%d", time.Now().UnixNano()%100000000)
	}
	candidate := clean
	if dup, _ := s.findDuplicateTag([]string{candidate}, ""); dup == "" {
		return candidate
	}
	for i := 0; i < 5; i++ {
		candidate = fmt.Sprintf("%s-%04d", truncateChatText(clean, 34), (time.Now().UnixNano()+int64(i*97))%10000)
		if dup, _ := s.findDuplicateTag([]string{candidate}, ""); dup == "" {
			return candidate
		}
	}
	return fmt.Sprintf("chat-%d", time.Now().UnixNano()%1000000000)
}

var nonTagCharsRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func sanitizeTagToken(raw string, maxLen int) string {
	s := strings.ToLower(strings.TrimSpace(raw))
	s = nonTagCharsRe.ReplaceAllString(s, "-")
	s = strings.Trim(s, "-_")
	if maxLen > 0 && len(s) > maxLen {
		s = strings.Trim(s[:maxLen], "-_")
	}
	return s
}

func (s *Server) buildUploadTags(req model.ChatInboundRequest, refs []model.ChatFileRef, merge bool, customTagBase string) []string {
	if len(refs) == 0 {
		return nil
	}
	base := strings.TrimSpace(customTagBase)
	stamp := time.Now().Format("01021504")
	if merge || len(refs) == 1 {
		if base == "" {
			nameBase := strings.TrimSuffix(refs[0].Name, filepath.Ext(refs[0].Name))
			nameBase = strings.TrimSuffix(nameBase, ".tar")
			base = fmt.Sprintf("im-%s-%s", sanitizeTagToken(nameBase, 20), stamp)
		}
		return []string{s.ensureUniqueChatTag(base)}
	}
	tags := make([]string, 0, len(refs))
	for i, r := range refs {
		itemBase := base
		if itemBase == "" {
			nameBase := strings.TrimSuffix(r.Name, filepath.Ext(r.Name))
			nameBase = strings.TrimSuffix(nameBase, ".tar")
			itemBase = fmt.Sprintf("im-%s-%s", sanitizeTagToken(nameBase, 18), stamp)
		} else {
			itemBase = fmt.Sprintf("%s-%d", itemBase, i+1)
		}
		tags = append(tags, s.ensureUniqueChatTag(itemBase))
	}
	return tags
}

func (s *Server) planChatFileUpload(
	u *model.User,
	req model.ChatInboundRequest,
	targetRefs []model.ChatFileRef,
	merge bool,
	tagBase string,
	remark string,
	softwareVersion string,
	incidentSummary string,
	followUp *model.ChatBridgeUploadFollowUp,
	prefixNote string,
) model.ChatInboundResponse {
	cfg := s.effectiveChatGatewayConfig()
	if code, msg := s.checkChatUploadPreconditions(u, cfg, targetRefs); code != "" {
		reply := msg
		if prefixNote != "" {
			reply = prefixNote + "\n\n" + msg
		}
		return model.ChatInboundResponse{
			OK:             true,
			Action:         code,
			ReplyText:      reply,
			MentionUserIDs: []string{req.SenderID},
		}
	}
	// Combined upload+diagnose checks diagnosis slot up front; pure upload is allowed while a diagnosis is running.
	if !req.IsDirectChat() && strings.TrimSpace(req.GroupID) != "" && followUp != nil && (followUp.Kind == "solo" || followUp.Kind == "squad") {
		if conflictMsg, ok := s.checkGroupDiagnosisSlot(req.Channel, req.GroupID, cfg); !ok {
			reply := conflictMsg
			if prefixNote != "" {
				reply = prefixNote + "\n\n" + conflictMsg
			}
			return model.ChatInboundResponse{
				OK:             true,
				Action:         "rate_limited",
				ReplyText:      reply,
				MentionUserIDs: []string{req.SenderID},
			}
		}
	}

	uploadable := filterUploadableRefs(targetRefs)
	var existingIDs []string
	var pending []model.ChatFileRef
	seenExisting := make(map[string]struct{})
	for _, r := range uploadable {
		if ex := s.findExistingUploadedArchive(req.Channel, req.GroupID, r); ex != nil {
			if _, ok := seenExisting[ex.ArchiveID]; !ok {
				seenExisting[ex.ArchiveID] = struct{}{}
				existingIDs = append(existingIDs, ex.ArchiveID)
			}
			continue
		}
		pending = append(pending, r)
	}

	// All files already uploaded in this group -> instant dedup ack (and run follow-up if requested).
	if len(pending) == 0 && len(existingIDs) > 0 {
		firstID := existingIDs[0]
		webURL := s.chatWebURL("archive", firstID)
		if followUp != nil {
			return s.runUploadFollowUp(u, req, firstID, followUp, incidentSummary, prefixNote+"（命中去重，已复用现有归档 "+firstID+"）")
		}
		msg := fmt.Sprintf("✅ 检测到该日志包已在平台归档（命中去重，归档 ID：%s），无需重复上传。", strings.Join(existingIDs, "、"))
		if webURL != "" {
			msg += "\n详情：" + webURL
		}
		msg += "\n可直接引用本消息回复“分析”发起排查。"
		if prefixNote != "" {
			msg = prefixNote + "\n\n" + msg
		}
		bindingID := diagnosis.ID("cbind-")
		_ = s.store.SaveChatBinding(&model.ChatBindingRecord{
			ID:              bindingID,
			Channel:         req.Channel,
			GroupID:         req.GroupID,
			ThreadID:        req.ThreadID,
			ArchiveID:       firstID,
			IncidentSummary: incidentSummary,
			Owner:           u.Username,
			CreatedAt:       time.Now().UTC(),
		})
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "upload_ack",
			ReplyText:      msg,
			BindingID:      bindingID,
			WebURL:         webURL,
			ArchiveIDs:     existingIDs,
			MentionUserIDs: []string{req.SenderID},
		}
	}

	// Direct chat mandatory tag flow: never auto-generate tags when DirectRequireTag is enabled.
	if req.IsDirectChat() && cfg.IsDirectRequireTag() {
		rawTag := strings.TrimSpace(tagBase)
		if rawTag == "" {
			rawTag = extractExplicitUploadTag(req.Text)
		}
		if rawTag == "" {
			return s.promptDirectChatUploadTag(u, req, pending, merge, remark, softwareVersion, incidentSummary, followUp, prefixNote, "")
		}
		cleanTag, invalidMsg := validateUserUploadTag(rawTag)
		if invalidMsg != "" {
			return s.promptDirectChatUploadTag(u, req, pending, merge, remark, softwareVersion, incidentSummary, followUp, prefixNote, "⚠️ "+invalidMsg)
		}
		if dupTag, matchedArc := s.findDuplicateTag([]string{cleanTag}, ""); dupTag != "" && matchedArc != nil {
			dupPrompt := fmt.Sprintf("⚠️ 标签 `%s` 已存在于归档 `%s`（%s）。\n请回复一个新的标签名以创建独立归档，或直接回复 **追加** 将本次文件追加合并到该归档中（也可回复“取消”）。",
				dupTag, matchedArc.ID, firstNonEmpty(matchedArc.Filename, matchedArc.ID))
			dupResp := s.promptDirectChatUploadTag(u, req, pending, merge, remark, softwareVersion, incidentSummary, followUp, prefixNote, dupPrompt)
			if dupResp.DraftID != "" {
				if d, dErr := s.store.GetChatDraft(dupResp.DraftID); dErr == nil && d != nil {
					d.ArchiveID = matchedArc.ID
					_ = s.store.SaveChatDraft(d)
				}
			}
			return dupResp
		}
		actionID := diagnosis.ID("cact-")
		act := model.ChatBridgeAction{
			Type:            "upload_files",
			ActionID:        actionID,
			SenderID:        u.Username,
			Mode:            "create",
			FileRefs:        pending,
			ImageRefs:       selectChatImageRefs(req, time.Now().UTC()),
			MergeArchives:   (merge || len(pending) > 1),
			Tags:            []string{cleanTag},
			Remark:          strings.TrimSpace(remark),
			SoftwareVersion: strings.TrimSpace(softwareVersion),
			IncidentSummary: strings.TrimSpace(incidentSummary),
			FollowUp:        followUp,
		}
		var names []string
		for _, r := range pending {
			label := r.Name
			if r.Size > 0 {
				label += fmt.Sprintf(" (%s)", formatChatBytes(r.Size))
			}
			names = append(names, label)
		}
		lines := []string{}
		if prefixNote != "" {
			lines = append(lines, prefixNote, "")
		}
		lines = append(lines, fmt.Sprintf("📥 已使用标签 `%s` 准备上传 %d 个文件：%s", cleanTag, len(pending), strings.Join(names, "、")))
		if len(existingIDs) > 0 {
			lines = append(lines, fmt.Sprintf("ℹ️ 另有 %d 个文件已归档（%s），将自动跳过重复上传。", len(existingIDs), strings.Join(existingIDs, "、")))
		}
		if followUp != nil {
			lines = append(lines, "正在通过桥接层拉取并上传，完成后将自动衔接诊断流程并在此通知。")
		} else {
			lines = append(lines, "正在通过桥接层按需拉取并流式上传，完成后我会在此回传归档链接。")
		}
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "upload_pending",
			ReplyText:      strings.Join(lines, "\n"),
			BridgeActions:  []model.ChatBridgeAction{act},
			ArchiveIDs:     existingIDs,
			MentionUserIDs: []string{req.SenderID},
		}
	}

	// Group chat single-archive append mode (default enabled for all groups).
	var (
		actionMode      string
		targetArchiveID string
		archiveName     string
		tags            []string
		mergeArchives   = merge && len(pending) > 1
		modeNote        string
	)
	if !req.IsDirectChat() && cfg.ShouldAppendGroupArchive(req.GroupID) {
		_, activeArc := s.resolveActiveGroupArchive(req.Channel, req.GroupID, cfg)
		if activeArc != nil {
			actionMode = "append"
			targetArchiveID = activeArc.ID
			archiveName = activeArc.Filename
			mergeArchives = len(pending) > 1
			modeNote = fmt.Sprintf("（将追加到本群归档 `%s`）", firstNonEmpty(activeArc.Filename, activeArc.ID))
		} else {
			actionMode = "create"
			baseName := formatGroupArchiveBaseName(req.GroupName, req.GroupID)
			mergeArchives = len(pending) > 1
			datePrefix := time.Now().Format("20060102")
			datedBaseName := datePrefix + "_" + baseName
			archiveName = formatGroupArchiveFilename(datedBaseName, pending[0].Name, mergeArchives)
			baseTag := s.ensureUniqueUnicodeTag(datedBaseName)
			if strings.TrimSpace(tagBase) != "" {
				// Keep semantic tagBase first (preserving existing contract) and append group name tag.
				primary := s.ensureUniqueChatTag(tagBase)
				if strings.EqualFold(primary, baseTag) {
					tags = []string{primary}
				} else {
					tags = []string{primary, baseTag}
				}
			} else {
				tags = []string{baseTag}
			}
			modeNote = fmt.Sprintf("（将创建本群归档 `%s`，后续附件自动追加）", archiveName)
		}
	} else {
		tags = s.buildUploadTags(req, pending, merge, tagBase)
		if mergeArchives {
			modeNote = "（将合并为单个归档）"
		}
	}

	actionID := diagnosis.ID("cact-")
	if !req.IsDirectChat() && strings.TrimSpace(req.GroupID) != "" {
		if _, conflictMsg, _ := s.reserveGroupUploadSlot(req.Channel, req.GroupID, u.Username, "bridge_action", actionID, cfg, false); conflictMsg != "" {
			reply := conflictMsg
			if prefixNote != "" {
				reply = prefixNote + "\n\n" + conflictMsg
			}
			return model.ChatInboundResponse{
				OK:             true,
				Action:         "rate_limited",
				ReplyText:      reply,
				MentionUserIDs: []string{req.SenderID},
			}
		}
	}
	act := model.ChatBridgeAction{
		Type:            "upload_files",
		ActionID:        actionID,
		SenderID:        u.Username,
		Mode:            actionMode,
		TargetArchiveID: targetArchiveID,
		ArchiveName:     archiveName,
		FileRefs:        pending,
		ImageRefs:       selectChatImageRefs(req, time.Now().UTC()),
		MergeArchives:   mergeArchives,
		Tags:            tags,
		Remark:          strings.TrimSpace(remark),
		SoftwareVersion: strings.TrimSpace(softwareVersion),
		IncidentSummary: strings.TrimSpace(incidentSummary),
		FollowUp:        followUp,
	}

	var names []string
	for _, r := range pending {
		label := r.Name
		if r.Size > 0 {
			label += fmt.Sprintf(" (%s)", formatChatBytes(r.Size))
		}
		names = append(names, label)
	}
	lines := []string{}
	if prefixNote != "" {
		lines = append(lines, prefixNote, "")
	}
	lines = append(lines, fmt.Sprintf("📥 已识别到 %d 个待上传日志包%s：%s", len(pending), modeNote, strings.Join(names, "、")))
	if len(existingIDs) > 0 {
		lines = append(lines, fmt.Sprintf("ℹ️ 另有 %d 个文件已归档（%s），将自动跳过重复上传。", len(existingIDs), strings.Join(existingIDs, "、")))
	}
	if followUp != nil {
		lines = append(lines, "正在通过桥接层拉取并上传，完成后将自动衔接诊断流程并在此通知。")
	} else if actionMode == "append" {
		lines = append(lines, fmt.Sprintf("正在通过桥接层串行追加到归档 `%s`（ID: %s），完成后我会在此回传最新链接。", firstNonEmpty(archiveName, targetArchiveID), targetArchiveID))
	} else {
		lines = append(lines, "正在通过桥接层按需拉取并流式上传，完成后我会在此回传归档链接。")
	}

	return model.ChatInboundResponse{
		OK:             true,
		Action:         "upload_pending",
		ReplyText:      strings.Join(lines, "\n"),
		BridgeActions:  []model.ChatBridgeAction{act},
		ArchiveIDs:     existingIDs,
		MentionUserIDs: []string{req.SenderID},
	}
}

func (s *Server) runUploadFollowUp(u *model.User, req model.ChatInboundRequest, archiveID string, fu *model.ChatBridgeUploadFollowUp, incidentSummary, note string) model.ChatInboundResponse {
	if fu != nil && strings.EqualFold(fu.Kind, "report") {
		p, err := s.createChatPipeline(u, chatPipelineStartParams{
			SourceMode:       "builtin",
			Preset:           "upload_and_report",
			Channel:          req.Channel,
			GroupID:          req.GroupID,
			ThreadID:         req.ThreadID,
			ReplyToMessageID: req.MessageID,
			ArchiveIDs:       []string{archiveID},
			IncidentSummary:  incidentSummary,
			AlreadyUploaded:  true,
		})
		if err == nil && p != nil {
			msg := fmt.Sprintf("✅ 已启动流水线 [%s]（归档：%s），报告生成后将自动回传。", p.ID, archiveID)
			if p.Status == "succeeded" {
				msg = fmt.Sprintf("✅ 归档 %s 规则初筛报告已生成并推送（流水线：%s）。", archiveID, p.ID)
			}
			if note != "" {
				msg = note + "\n\n" + msg
			}
			return model.ChatInboundResponse{
				OK:             true,
				Action:         "pipeline_started",
				PipelineID:     p.ID,
				ReplyText:      msg,
				WebURL:         s.chatWebURL("archive", archiveID),
				ArchiveIDs:     []string{archiveID},
				MentionUserIDs: []string{req.SenderID},
			}
		}
	}
	rawDesc := firstNonEmpty(fu.Description, incidentSummary)
	if !hasMeaningfulChatSymptom(rawDesc) {
		kind := "squad"
		if !strings.EqualFold(fu.Kind, "squad") || strings.TrimSpace(fu.SquadID) == "" {
			if strings.TrimSpace(fu.AgentID) != "" {
				kind = "solo"
			}
		}
		if kind == "squad" && strings.TrimSpace(fu.SquadID) != "" || kind == "solo" && strings.TrimSpace(fu.AgentID) != "" {
			resp := s.promptCollectChatSymptom(u, req, kind, fu.SquadID, fu.AgentID, archiveID, fu.WorkflowType, "", fu.Title, incidentSummary)
			if note != "" {
				resp.ReplyText = note + "\n\n" + resp.ReplyText
			}
			return resp
		}
	}
	desc := firstNonEmpty(rawDesc, "请分析刚刚上传的日志归档")
	if incidentSummary != "" && fu.Description != "" && !strings.Contains(fu.Description, incidentSummary) {
		desc = fu.Description + "\n\n【群聊故障背景】\n" + incidentSummary
	}
	title := firstNonEmpty(fu.Title, truncateChatText(desc, 60))
	if strings.EqualFold(fu.Kind, "squad") && strings.TrimSpace(fu.SquadID) != "" {
		if resp, handled := s.deferFollowUpIfArchiveNotReady(u, req, archiveID, "upload_and_squad", fu.SquadID, "", fu.WorkflowType, title, desc, incidentSummary, note); handled {
			return resp
		}
		if s.effectiveChatGatewayConfig().RequireConfirmForSquad {
			summary := fmt.Sprintf("准备发起小队诊断任务（需你确认后执行）：\n- 小队：%s\n- 归档：%s\n- 问题：%s\n请引用本消息回复“确认”开始，或回复“取消”。", fu.SquadID, archiveID, title)
			if note != "" {
				summary = note + "\n\n" + summary
			}
			return s.createDraftWithBinding(u, req, &model.ChatPendingDraft{
				Kind:            "confirm_squad",
				Action:          "create_squad_task",
				Title:           title,
				Description:     desc,
				SquadID:         fu.SquadID,
				ArchiveID:       archiveID,
				WorkflowType:    fu.WorkflowType,
				IncidentSummary: incidentSummary,
			}, summary)
		}
		resp := s.createAndBindChatTask(u, req, "squad", fu.SquadID, "", archiveID, title, desc, fu.WorkflowType)
		if note != "" {
			resp.ReplyText = note + "\n\n" + resp.ReplyText
		}
		return resp
	}
	if strings.TrimSpace(fu.AgentID) != "" {
		if resp, handled := s.deferFollowUpIfArchiveNotReady(u, req, archiveID, "upload_and_solo", "", fu.AgentID, "", title, desc, incidentSummary, note); handled {
			return resp
		}
		resp := s.createAndBindChatTask(u, req, "solo", "", fu.AgentID, archiveID, title, desc, "")
		if note != "" {
			resp.ReplyText = note + "\n\n" + resp.ReplyText
		}
		return resp
	}
	return model.ChatInboundResponse{
		OK:             true,
		Action:         "upload_ack",
		ReplyText:      firstNonEmpty(note, fmt.Sprintf("✅ 日志包已就绪（归档 ID：%s）。", archiveID)),
		WebURL:         s.chatWebURL("archive", archiveID),
		ArchiveIDs:     []string{archiveID},
		MentionUserIDs: []string{req.SenderID},
	}
}

func (s *Server) deferFollowUpIfArchiveNotReady(
	u *model.User,
	req model.ChatInboundRequest,
	archiveID, preset, squadID, agentID, workflowType, title, desc, incidentSummary, note string,
) (model.ChatInboundResponse, bool) {
	if s.store == nil || strings.TrimSpace(archiveID) == "" {
		return model.ChatInboundResponse{}, false
	}
	arc, err := s.store.GetArchive(archiveID)
	if err != nil || arc == nil {
		return model.ChatInboundResponse{}, false
	}
	if isArchiveTerminalFailure(arc) {
		msg := strings.TrimSpace(arc.ErrorMsg)
		if msg == "" {
			msg = "归档解压或处理失败"
		}
		reply := fmt.Sprintf("❌ 归档 %s 处理失败：%s", archiveID, msg)
		if note != "" {
			reply = note + "\n\n" + reply
		}
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "error",
			ReplyText:      reply,
			WebURL:         s.chatWebURL("archive", archiveID),
			ArchiveIDs:     []string{archiveID},
			MentionUserIDs: []string{req.SenderID},
		}, true
	}
	if !isArchivePendingOrExtracting(arc) {
		return model.ChatInboundResponse{}, false
	}
	p, pErr := s.createChatPipeline(u, chatPipelineStartParams{
		SourceMode:       "builtin",
		Preset:           preset,
		Channel:          req.Channel,
		GroupID:          req.GroupID,
		ThreadID:         req.ThreadID,
		ReplyToMessageID: req.MessageID,
		ArchiveIDs:       []string{archiveID},
		Title:            title,
		Description:      desc,
		IncidentSummary:  incidentSummary,
		SquadID:          squadID,
		AgentID:          agentID,
		WorkflowType:     workflowType,
	})
	if pErr != nil || p == nil {
		return model.ChatInboundResponse{}, false
	}
	msg := fmt.Sprintf("⏳ 日志包正在解压与索引中（归档：%s），已登记流水线 [%s]，就绪后将自动发起 AI 分析并回传结果。", archiveID, p.ID)
	if note != "" {
		msg = note + "\n\n" + msg
	}
	return model.ChatInboundResponse{
		OK:             true,
		Action:         "pipeline_started",
		PipelineID:     p.ID,
		JobID:          p.JobID,
		ReplyText:      msg,
		WebURL:         s.chatWebURL("archive", archiveID),
		ArchiveIDs:     []string{archiveID},
		MentionUserIDs: []string{req.SenderID},
	}, true
}

func (s *Server) promptConfirmUpload(
	u *model.User,
	req model.ChatInboundRequest,
	candidates []model.ChatFileRef,
	merge bool,
	incidentSummary string,
	softwareVersion string,
	followUp *model.ChatBridgeUploadFollowUp,
	header string,
) model.ChatInboundResponse {
	uploadable := filterUploadableRefs(candidates)
	if len(uploadable) == 0 {
		return model.ChatInboundResponse{
			OK:             true,
			Action:         "missing_attachment",
			ReplyText:      "未检测到可上传的日志包附件。请引用包含日志压缩包/日志文件的消息，或直接随消息发送附件。",
			MentionUserIDs: []string{req.SenderID},
		}
	}
	if len(uploadable) > 8 {
		uploadable = uploadable[len(uploadable)-8:]
	}
	opts := make([]model.ChatClarifyOption, 0, len(uploadable))
	lines := []string{firstNonEmpty(header, fmt.Sprintf("检测到群聊中有 %d 个候选日志包，请回复编号选择要上传的文件（支持多选如 `1,2`、回复 `全部`，或加“合并”打包为一个归档）：", len(uploadable)))}
	for i, r := range uploadable {
		idx := i + 1
		meta := []string{}
		if r.Size > 0 {
			meta = append(meta, formatChatBytes(r.Size))
		}
		if who := firstNonEmpty(r.SenderName, r.SenderID); who != "" {
			meta = append(meta, who)
		}
		if !r.Timestamp.IsZero() {
			meta = append(meta, r.Timestamp.Local().Format("15:04"))
		}
		label := r.Name
		if len(meta) > 0 {
			label += " (" + strings.Join(meta, " · ") + ")"
		}
		opts = append(opts, model.ChatClarifyOption{
			Index:     idx,
			Label:     label,
			Kind:      "file",
			Value:     r.RefID,
			FileRefID: r.RefID,
		})
		lines = append(lines, fmt.Sprintf("%d. %s", idx, label))
	}
	lines = append(lines, "请引用本消息回复编号（如 1、1,2 或 全部），或回复“取消”。")
	return s.createDraftWithBinding(u, req, &model.ChatPendingDraft{
		Kind:            "confirm_upload",
		Title:           truncateChatText(req.Text, 60),
		Description:     req.Text,
		Options:         opts,
		FileRefs:        uploadable,
		MergeArchives:   merge,
		IncidentSummary: incidentSummary,
		SoftwareVersion: softwareVersion,
		FollowUp:        followUp,
	}, strings.Join(lines, "\n"))
}

var multiIndexRe = regexp.MustCompile(`\d+`)

func parseUploadSelection(text string, maxIdx int) (indices []int, mergeHint bool, matched bool) {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" {
		return nil, false, false
	}
	if strings.Contains(t, "合并") || strings.Contains(t, "merge") {
		mergeHint = true
	}
	if t == "全部" || t == "全选" || t == "all" || strings.Contains(t, "都要") || strings.Contains(t, "全部合并") || strings.Contains(t, "全部上传") {
		for i := 1; i <= maxIdx; i++ {
			indices = append(indices, i)
		}
		return indices, mergeHint, len(indices) > 0
	}
	rawNums := multiIndexRe.FindAllString(t, -1)
	if len(rawNums) == 0 {
		return nil, mergeHint, false
	}
	seen := make(map[int]struct{})
	for _, s := range rawNums {
		n, err := strconv.Atoi(s)
		if err != nil || n < 1 || n > maxIdx {
			continue
		}
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		indices = append(indices, n)
	}
	return indices, mergeHint, len(indices) > 0
}

func (s *Server) handleChatUploadComplete(w http.ResponseWriter, r *http.Request) {
	if err := s.authenticateChatGateway(r); err != nil {
		writeAgentError(w, err)
		return
	}
	if r.Method != http.MethodPost {
		writeAgentJSON(w, http.StatusMethodNotAllowed, map[string]string{"code": "method_not_allowed", "error": "Method not allowed"})
		return
	}
	var req model.ChatUploadCompleteRequest
	if err := decodeAgentJSON(w, r, &req); err != nil {
		writeAgentError(w, err)
		return
	}
	req.Channel = strings.TrimSpace(req.Channel)
	if req.Channel == "" {
		req.Channel = "internal"
	}
	req.GroupID = strings.TrimSpace(req.GroupID)
	req.SenderID = strings.TrimSpace(req.SenderID)
	if req.GroupID == "" || req.SenderID == "" {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"code": "invalid_request", "error": "group_id and sender_id are required"})
		return
	}
	u, err := s.resolveChatUser(req.SenderID)
	if err != nil {
		writeAgentError(w, err)
		return
	}

	if strings.TrimSpace(req.Error) != "" {
		if req.ActionID != "" {
			s.releaseGroupUploadActionSlot(req.Channel, req.GroupID, req.ActionID)
		}
		s.onChatPipelineUploadComplete(req.ActionID, nil, strings.TrimSpace(req.Error))
		ev := &model.ChatOutboundEvent{
			EventID:          diagnosis.ID("cev-"),
			Channel:          req.Channel,
			GroupID:          req.GroupID,
			ThreadID:         req.ThreadID,
			ReplyToMessageID: req.ReplyToMessageID,
			MentionUserIDs:   []string{u.Username},
			Status:           "upload_failed",
			Title:            "日志包上传失败",
			Text:             fmt.Sprintf("❌ 日志包上传失败：%s", strings.TrimSpace(req.Error)),
			CreatedAt:        time.Now().UTC(),
		}
		if _, err := s.store.AppendChatOutboundEvent(ev); err == nil {
			s.notifyChatOutbound()
		}
		writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "status": "upload_failed"})
		return
	}

	archiveIDs := make([]string, 0, len(req.ArchiveIDs))
	seenArc := make(map[string]struct{})
	addArc := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, ok := seenArc[id]; ok {
			return
		}
		seenArc[id] = struct{}{}
		archiveIDs = append(archiveIDs, id)
	}
	for _, id := range req.ArchiveIDs {
		addArc(id)
	}
	for _, uf := range req.UploadedFiles {
		addArc(uf.ArchiveID)
		if s.store != nil && strings.TrimSpace(uf.ArchiveID) != "" {
			_ = s.store.SaveChatFileUpload(&model.ChatFileUploadRecord{
				Channel:          req.Channel,
				GroupID:          req.GroupID,
				ThreadID:         req.ThreadID,
				ReplyToMessageID: req.ReplyToMessageID,
				Owner:            u.Username,
				IMFileKey:        uf.IMFileKey,
				SHA256:           uf.SHA256,
				Filename:         uf.Name,
				ArchiveID:        uf.ArchiveID,
				CreatedAt:        time.Now().UTC(),
			})
		}
	}
	if len(archiveIDs) == 0 {
		writeAgentJSON(w, http.StatusBadRequest, map[string]string{"code": "missing_archive_id", "error": "archive_ids or uploaded_files required"})
		return
	}

	firstArcID := archiveIDs[0]
	webURL := s.chatWebURL("archive", firstArcID)
	isAppendMode := strings.EqualFold(strings.TrimSpace(req.Mode), "append")
	var firstArc *model.LogArchive

	// Check if a report already finished synchronously before callback arrived.
	if s.store != nil {
		for _, aid := range archiveIDs {
			if arc, aErr := s.store.GetArchive(aid); aErr == nil && arc != nil {
				if firstArc == nil {
					firstArc = arc
				}
				if arc.HasReport {
					if rep, rErr := s.store.GetReport(aid); rErr == nil && rep != nil {
						s.maybePublishChatArchivePrecheckAlert(arc, rep)
					}
				}
			}
		}
		if firstArc != nil && !model.IsDirectChatTarget(req.ChatType, req.GroupID) && s.effectiveChatGatewayConfig().ShouldAppendGroupArchive(req.GroupID) {
			// handleChatArchiveAppend already increments AppendCount on HTTP append; keep appended=false here to avoid double-counting.
			s.recordGroupArchiveBinding(req.Channel, req.GroupID, req.GroupName, firstArc, false)
		}
	}

	// Advance any chat pipeline waiting on this upload action_id.
	if req.ActionID != "" {
		s.releaseGroupUploadActionSlot(req.Channel, req.GroupID, req.ActionID)
		s.onChatPipelineUploadComplete(req.ActionID, archiveIDs, "")
	}
	auditSummary := fmt.Sprintf("上传完成，归档 ID：%s", strings.Join(archiveIDs, "、"))
	if isAppendMode {
		auditSummary = fmt.Sprintf("追加合并完成（%d 个文件），归档 ID：%s", len(req.UploadedFiles), firstArcID)
	}
	s.recordIMActionAudit(model.IMActionAuditLog{
		Channel:     firstNonEmpty(req.Channel, "im"),
		GroupID:     req.GroupID,
		ThreadID:    req.ThreadID,
		MessageID:   req.ReplyToMessageID,
		SenderID:    req.SenderID,
		Username:    u.Username,
		UserRole:    u.Role,
		RoutingMode: "callback",
		Category:    "upload",
		Action:      "upload_complete",
		TargetID:    firstArcID,
		ArchiveID:   firstArcID,
		Summary:     auditSummary,
		Status:      "success",
	})

	if req.FollowUp != nil {
		if strings.EqualFold(req.FollowUp.Kind, "pipeline") || strings.TrimSpace(req.FollowUp.PipelineID) != "" {
			writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "status": "upload_done", "archive_ids": archiveIDs, "pipeline_id": req.FollowUp.PipelineID})
			return
		}
		if strings.EqualFold(req.FollowUp.Kind, "report") {
			p, pErr := s.createChatPipeline(u, chatPipelineStartParams{
				SourceMode:       "builtin",
				Preset:           "upload_and_report",
				Channel:          req.Channel,
				GroupID:          req.GroupID,
				ThreadID:         req.ThreadID,
				ReplyToMessageID: req.ReplyToMessageID,
				ArchiveIDs:       archiveIDs,
				IncidentSummary:  req.IncidentSummary,
				AlreadyUploaded:  true,
			})
			pipID := ""
			replyText := fmt.Sprintf("✅ 日志包上传完成（归档 ID：%s），正在等待规则初筛报告生成，完成后将自动回传。", strings.Join(archiveIDs, "、"))
			if pErr == nil && p != nil {
				pipID = p.ID
				if p.Status == "succeeded" {
					replyText = fmt.Sprintf("✅ 日志包上传完成（归档 ID：%s），规则初筛报告已生成并推送。", strings.Join(archiveIDs, "、"))
				}
			}
			ev := &model.ChatOutboundEvent{
				EventID:          diagnosis.ID("cev-"),
				Channel:          req.Channel,
				GroupID:          req.GroupID,
				ThreadID:         req.ThreadID,
				ReplyToMessageID: req.ReplyToMessageID,
				MentionUserIDs:   []string{u.Username},
				PipelineID:       pipID,
				Status:           "upload_done",
				Title:            "日志包上传完成",
				Text:             replyText,
				WebURL:           webURL,
				CreatedAt:        time.Now().UTC(),
			}
			if _, err := s.store.AppendChatOutboundEvent(ev); err == nil {
				s.notifyChatOutbound()
			}
			writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "status": "upload_done", "archive_ids": archiveIDs, "pipeline_id": pipID})
			return
		}
		inReq := model.ChatInboundRequest{
			Channel:   req.Channel,
			GroupID:   req.GroupID,
			ThreadID:  req.ThreadID,
			MessageID: firstNonEmpty(req.ActionID, diagnosis.ID("cu-")),
			SenderID:  u.Username,
		}
		note := fmt.Sprintf("✅ 日志包上传完成（归档 ID：%s）。", strings.Join(archiveIDs, "、"))
		if webURL != "" {
			note += "\n详情：" + webURL
		}
		followResp := s.runUploadFollowUp(u, inReq, firstArcID, req.FollowUp, req.IncidentSummary, note)
		ev := &model.ChatOutboundEvent{
			EventID:          diagnosis.ID("cev-"),
			Channel:          req.Channel,
			GroupID:          req.GroupID,
			ThreadID:         req.ThreadID,
			ReplyToMessageID: req.ReplyToMessageID,
			MentionUserIDs:   []string{u.Username},
			PipelineID:       followResp.PipelineID,
			JobID:            followResp.JobID,
			BindingID:        followResp.BindingID,
			Status:           "upload_done",
			Title:            "日志包上传完成",
			Text:             followResp.ReplyText,
			WebURL:           firstNonEmpty(followResp.WebURL, webURL),
			CreatedAt:        time.Now().UTC(),
		}
		if _, err := s.store.AppendChatOutboundEvent(ev); err == nil {
			s.notifyChatOutbound()
		}
		writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "status": "upload_done", "archive_ids": archiveIDs, "pipeline_id": followResp.PipelineID, "job_id": followResp.JobID, "draft_id": followResp.DraftID})
		return
	}

	bindingID := diagnosis.ID("cbind-")
	_ = s.store.SaveChatBinding(&model.ChatBindingRecord{
		ID:              bindingID,
		Channel:         req.Channel,
		GroupID:         req.GroupID,
		ThreadID:        req.ThreadID,
		ArchiveID:       firstArcID,
		IncidentSummary: req.IncidentSummary,
		Owner:           u.Username,
		CreatedAt:       time.Now().UTC(),
	})
	var text string
	if isAppendMode {
		arcLabel := firstArcID
		revNote := ""
		if firstArc != nil {
			arcLabel = firstNonEmpty(firstArc.Filename, firstArc.ID)
			if firstArc.Revision > 0 {
				revNote = fmt.Sprintf("，当前版本 v%d", firstArc.Revision)
			}
		}
		fileCnt := len(req.UploadedFiles)
		if fileCnt == 0 {
			fileCnt = len(archiveIDs)
		}
		text = fmt.Sprintf("✅ 已将 %d 个新文件追加合并到本群归档 `%s`（ID: %s%s）。\n可直接引用本消息回复“分析”，或回复正在进行的诊断任务补充新线索（如需开启新归档包请发送 `/archive rotate`）。", fileCnt, arcLabel, firstArcID, revNote)
	} else {
		text = fmt.Sprintf("✅ 日志包上传成功（归档 ID：%s）。\n可直接引用本消息回复“分析”拉起排查，或发送“查看报告 %s”。", strings.Join(archiveIDs, "、"), firstArcID)
	}
	if webURL != "" {
		text += "\n详情：" + webURL
	}
	title := "日志包上传成功"
	if isAppendMode {
		title = "群归档追加成功"
	}
	ev := &model.ChatOutboundEvent{
		EventID:          diagnosis.ID("cev-"),
		Channel:          req.Channel,
		GroupID:          req.GroupID,
		ThreadID:         req.ThreadID,
		ReplyToMessageID: req.ReplyToMessageID,
		MentionUserIDs:   []string{u.Username},
		BindingID:        bindingID,
		Status:           "upload_done",
		Title:            title,
		Text:             text,
		WebURL:           webURL,
		CreatedAt:        time.Now().UTC(),
	}
	if _, err := s.store.AppendChatOutboundEvent(ev); err == nil {
		s.notifyChatOutbound()
	}
	writeAgentJSON(w, http.StatusOK, map[string]interface{}{"ok": true, "status": "upload_done", "archive_ids": archiveIDs, "binding_id": bindingID})
}

type chatUploadResponseCapture struct {
	header http.Header
	buf    bytes.Buffer
	status int
}

func newChatUploadResponseCapture() *chatUploadResponseCapture {
	return &chatUploadResponseCapture{
		header: make(http.Header),
		status: http.StatusOK,
	}
}

func (c *chatUploadResponseCapture) Header() http.Header         { return c.header }
func (c *chatUploadResponseCapture) WriteHeader(code int)        { c.status = code }
func (c *chatUploadResponseCapture) Write(p []byte) (int, error) { return c.buf.Write(p) }

var negatedAnalysisRe = regexp.MustCompile(`(?:不用|不需要|无需|先别|别|不要|不)\s*(?:分析|排查|诊断|看报告|查报错)`)

// isShortQuotedUploadIntent matches concise upload requests (including colloquial synonyms and
// negated-analysis upload phrases like "不用分析，只上传这个报错包").
func isShortQuotedUploadIntent(text string) bool {
	low := strings.ToLower(strings.TrimSpace(text))
	if low == "" {
		return false
	}
	// Strip negated analysis clauses before checking for analysis keywords.
	stripped := negatedAnalysisRe.ReplaceAllString(low, "")

	hasUpload := false
	for _, kw := range []string{"上传", "传一下", "传上去", "传平台", "传到平台", "入库", "归档", "收一下", "存一下", "存平台", "保存", "upload"} {
		if strings.Contains(stripped, kw) {
			hasUpload = true
			break
		}
	}
	if !hasUpload {
		return false
	}
	for _, kw := range []string{"分析", "排查", "诊断", "原因", "报告", "总结", "摘要", "概括", "analyze", "diagnose", "report", "summary", "summarize", "triage"} {
		if strings.Contains(stripped, kw) {
			return false
		}
	}
	return len([]rune(low)) <= 40
}

// maybePublishChatArchivePrecheckAlert pushes a single high-severity precheck card to the IM group
// after Worker finishes initial rule-based report analysis for an IM-uploaded archive.
func (s *Server) maybePublishChatArchivePrecheckAlert(archive *model.LogArchive, report *model.DiagnosisReport) {
	if s.store == nil || archive == nil || report == nil {
		return
	}
	// Always wake up any pipeline waiting for this archive's report, even if precheck alerts are disabled.
	s.onChatPipelineArchiveReportReady(archive, report)
	cfg := s.effectiveChatGatewayConfig()
	if !cfg.Enabled || !cfg.IsPrecheckAlertsEnabled() {
		return
	}
	rec, err := s.store.GetChatFileUploadByArchive(archive.ID)
	if err != nil || rec == nil || rec.PrecheckNotified || strings.TrimSpace(rec.GroupID) == "" {
		return
	}
	fatalCount := report.SeveritySummary["FATAL"]
	criticalCount := report.SeveritySummary["CRITICAL"]
	if fatalCount == 0 && criticalCount == 0 && report.HealthScore >= 80 && len(report.RootCauses) == 0 {
		return
	}
	transitioned, err := s.store.MarkChatFilePrecheckNotified(archive.ID)
	if err != nil || !transitioned {
		return
	}
	webURL := s.chatWebURL("archive", archive.ID)
	lines := []string{
		fmt.Sprintf("🚨 日志初筛高危告警：%s (%s)", firstNonEmpty(archive.Filename, archive.ID), archive.ID),
		fmt.Sprintf("- 健康分：%d", report.HealthScore),
	}
	if fatalCount > 0 || criticalCount > 0 {
		lines = append(lines, fmt.Sprintf("- 严重事件：FATAL %d / CRITICAL %d", fatalCount, criticalCount))
	}
	if len(report.RootCauses) > 0 {
		var rcParts []string
		for i, rc := range report.RootCauses {
			if i >= 3 {
				break
			}
			label := firstNonEmpty(rc.RuleName, rc.Description, rc.RuleID)
			if label != "" {
				rcParts = append(rcParts, label)
			}
		}
		if len(rcParts) > 0 {
			lines = append(lines, "- 疑似根因："+truncateChatText(strings.Join(rcParts, "；"), 240))
		}
	}
	lines = append(lines, "直接引用本消息回复“分析”即可拉起专家小队深度排查。")
	if webURL != "" {
		lines = append(lines, "详情："+webURL)
	}

	bindingID := diagnosis.ID("cbind-")
	_ = s.store.SaveChatBinding(&model.ChatBindingRecord{
		ID:        bindingID,
		Channel:   rec.Channel,
		GroupID:   rec.GroupID,
		ThreadID:  rec.ThreadID,
		ArchiveID: archive.ID,
		Owner:     rec.Owner,
		CreatedAt: time.Now().UTC(),
	})
	ev := &model.ChatOutboundEvent{
		EventID:          diagnosis.ID("cev-"),
		Channel:          rec.Channel,
		GroupID:          rec.GroupID,
		ThreadID:         rec.ThreadID,
		ReplyToMessageID: rec.ReplyToMessageID,
		MentionUserIDs:   []string{rec.Owner},
		BindingID:        bindingID,
		Status:           "precheck_alert",
		Title:            "日志初筛高危告警",
		Text:             strings.Join(lines, "\n"),
		WebURL:           webURL,
		CreatedAt:        time.Now().UTC(),
	}
	if _, err := s.store.AppendChatOutboundEvent(ev); err == nil {
		s.notifyChatOutbound()
		log.Printf("[ChatGateway] pushed precheck_alert archive=%s group=%s", archive.ID, rec.GroupID)
	}
}
