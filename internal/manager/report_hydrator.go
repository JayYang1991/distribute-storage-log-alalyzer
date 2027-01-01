package manager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/report"
)

// hydrateAndPersistJobReports deterministically hydrates a Reporter Markdown skeleton
// with verified job evidences and archived group chat images, renders all configured
// formats (docx/md/html), and persists them as finalized AnalysisArtifact entries.
func (s *Server) hydrateAndPersistJobReports(
	ctx context.Context,
	job *model.DiagnosisJob,
	reporterIssueID string,
	skeletonMD string,
	policy *model.ReportDeliveryPolicy,
) ([]model.AnalysisArtifact, []string, []string, error) {
	if job == nil {
		return nil, nil, nil, fmt.Errorf("job is nil")
	}
	var archive *model.LogArchive
	var mediaItems []model.ChatMediaItem
	if job.ArchiveID != "" && s.store != nil {
		if a, err := s.store.GetArchive(job.ArchiveID); err == nil && a != nil {
			archive = a
			if m, mErr := s.loadArchiveChatMediaManifest(ctx, a); mErr == nil && m != nil {
				mediaItems = m.Items
			}
		}
	}

	title := strings.TrimSpace(job.Symptom)
	if title == "" {
		title = "诊断报告 " + job.ID
	}

	doc := report.Hydrate(report.HydrateInput{
		Title:      title,
		JobID:      job.ID,
		SkeletonMD: skeletonMD,
		Policy:     policy,
		Evidence:   job.Evidence,
		MediaItems: mediaItems,
		LoadImage: func(item model.ChatMediaItem) ([]byte, error) {
			if archive == nil {
				return nil, fmt.Errorf("archive unavailable")
			}
			return s.loadArchiveRelativeBytes(ctx, archive, item.RelPath, model.MaxChatMediaBytes)
		},
		ImageURL: func(item model.ChatMediaItem) string {
			if archive == nil {
				return item.ImageID
			}
			return fmt.Sprintf("/api/archives/%s/download-file?path=%s",
				url.PathEscape(archive.ID), url.QueryEscape(item.RelPath))
		},
	})

	formats := policy.EffectiveFormats()
	if err := os.MkdirAll(filepath.Dir(s.artifactDataPath("probe")), 0755); err != nil {
		return nil, doc.Warnings, doc.ReferencedImageIDs, err
	}

	now := time.Now().UTC()
	var created []model.AnalysisArtifact
	baseName := "diagnosis_report_" + sanitizeReportFilenameToken(job.ID)

	for _, format := range formats {
		var payload []byte
		var filename, contentType, desc string
		switch format {
		case "md":
			payload = []byte(report.RenderMarkdown(doc))
			filename = baseName + ".md"
			contentType = "text/markdown; charset=utf-8"
			desc = "结构化完整诊断报告（Markdown，含原始证据日志）"
		case "html":
			payload = []byte(report.RenderHTML(doc))
			filename = baseName + ".html"
			contentType = "text/html; charset=utf-8"
			desc = "离线单文件诊断报告（HTML，含内嵌截图与可折叠证据日志）"
		case "docx":
			data, err := report.RenderDOCX(doc)
			if err != nil {
				doc.Warnings = append(doc.Warnings, fmt.Sprintf("生成 DOCX 报告失败: %v", err))
				continue
			}
			payload = data
			filename = baseName + ".docx"
			contentType = "application/vnd.openxmlformats-officedocument.wordprocessingml.document"
			desc = "完整诊断报告（Word .docx，含内嵌截图与原始证据日志，支持 IM 群内预览）"
		default:
			continue
		}

		artID := diagnosis.ID("art-")
		diskPath := s.artifactDataPath(artID)
		if err := os.WriteFile(diskPath, payload, 0644); err != nil {
			return created, doc.Warnings, doc.ReferencedImageIDs, err
		}
		sum := sha256.Sum256(payload)
		art := model.AnalysisArtifact{
			ID:                artID,
			JobID:             job.ID,
			IssueID:           reporterIssueID,
			RunID:             "report-hydrator",
			Filename:          filename,
			FileType:          "report",
			Description:       desc,
			ContentType:       contentType,
			SizeBytes:         int64(len(payload)),
			SHA256:            hex.EncodeToString(sum[:]),
			ExpectedSizeBytes: int64(len(payload)),
			ExpectedSHA256:    hex.EncodeToString(sum[:]),
			Status:            "finalized",
			DownloadURL:       s.artifactRelativeDownloadURL(job.ID, artID),
			StoragePath:       diskPath,
			CreatedAt:         now,
		}
		s.artifactJobIndex.Store(artID, job.ID)
		created = append(created, art)
	}

	if len(created) > 0 && s.store != nil {
		if err := s.store.UpdateDiagnosis(job.ID, func(j *model.DiagnosisJob) error {
			// Replace prior hydrated report artifacts of the same filename so re-renders stay tidy.
			newNames := make(map[string]bool, len(created))
			for _, a := range created {
				newNames[a.Filename] = true
			}
			kept := make([]model.AnalysisArtifact, 0, len(j.Artifacts)+len(created))
			for _, existing := range j.Artifacts {
				if existing.RunID == "report-hydrator" && newNames[existing.Filename] {
					_ = os.Remove(s.artifactDataPath(existing.ID))
					s.artifactJobIndex.Delete(existing.ID)
					continue
				}
				kept = append(kept, existing)
			}
			kept = append(kept, created...)
			j.Artifacts = kept
			return nil
		}); err != nil {
			return created, doc.Warnings, doc.ReferencedImageIDs, err
		}
	}

	return created, doc.Warnings, doc.ReferencedImageIDs, nil
}

func sanitizeReportFilenameToken(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "report"
	}
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "report"
	}
	return b.String()
}
