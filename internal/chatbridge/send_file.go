package chatbridge

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultMaxOutboundFileBytes int64 = 100 << 20 // 100 MiB hard safety cap in chat-bridge
)

type outboundDeliveryMeta struct {
	Seq              uint64
	Channel          string
	GroupID          string
	ThreadID         string
	ReplyToMessageID string
	MentionUserIDs   []string
	JobID            string
	BindingID        string
	DraftID          string
	Owner            string
	Title            string
	Artifacts        []OutboundArtifact
}

func sanitizeTempReportSuffix(name string) string {
	base := filepath.Base(strings.TrimSpace(strings.ReplaceAll(name, "\\", "/")))
	if base == "" || base == "." || base == ".." {
		return "report.bin"
	}
	var b strings.Builder
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	res := b.String()
	if res == "" {
		return "report.bin"
	}
	return res
}

func (b *Bridge) downloadGatewayArtifact(ctx context.Context, ev outboundDeliveryMeta, art OutboundArtifact) (string, int64, error) {
	gp := strings.TrimSpace(art.GatewayPath)
	if gp == "" || !strings.HasPrefix(gp, "/api/chat/v1/") {
		return "", 0, fmt.Errorf("invalid gateway_path %q", gp)
	}
	if art.SizeBytes > defaultMaxOutboundFileBytes {
		return "", 0, fmt.Errorf("artifact exceeds bridge safety limit (%d bytes)", art.SizeBytes)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.ManagerURL+gp, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("X-Chat-Gateway-Secret", b.GatewaySecret)
	req.Header.Set("X-Chat-Channel", ev.Channel)
	req.Header.Set("X-Chat-Group-ID", ev.GroupID)

	client := b.uploadClient
	if client == nil {
		client = b.httpClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return "", 0, fmt.Errorf("download HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	tmpFile, err := os.CreateTemp("", "chat-report-*-"+sanitizeTempReportSuffix(art.Filename))
	if err != nil {
		return "", 0, err
	}
	tmpPath := tmpFile.Name()
	cleanup := func() {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
	}

	h := sha256.New()
	limited := io.LimitReader(resp.Body, defaultMaxOutboundFileBytes+1)
	n, err := io.Copy(io.MultiWriter(tmpFile, h), limited)
	if err != nil {
		cleanup()
		return "", 0, err
	}
	if n > defaultMaxOutboundFileBytes {
		cleanup()
		return "", 0, fmt.Errorf("downloaded artifact exceeds bridge safety limit")
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", 0, err
	}
	if expect := strings.ToLower(strings.TrimSpace(art.SHA256)); expect != "" {
		got := hex.EncodeToString(h.Sum(nil))
		if got != expect {
			_ = os.Remove(tmpPath)
			return "", 0, fmt.Errorf("sha256 mismatch: expected %s got %s", expect, got)
		}
	}
	return tmpPath, n, nil
}

func (b *Bridge) sendFallbackLinkNotice(ctx context.Context, ev outboundDeliveryMeta, items []OutboundArtifact, reason string) {
	if len(items) == 0 || b.Adapter == nil || ctx.Err() != nil {
		return
	}
	var lines []string
	if strings.TrimSpace(reason) != "" {
		lines = append(lines, reason)
	}
	for _, it := range items {
		dl := strings.TrimSpace(it.DownloadURL)
		if dl != "" {
			lines = append(lines, fmt.Sprintf("- %s：%s", it.Filename, dl))
		} else {
			lines = append(lines, fmt.Sprintf("- %s（请在任务详情中下载）", it.Filename))
		}
	}
	fbCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_, _ = b.Adapter.Send(fbCtx, OutboundMessage{
		DeliveryID:       fmt.Sprintf("ev-%d-fb-%d", ev.Seq, b.delSeq.Add(1)),
		Channel:          ev.Channel,
		GroupID:          ev.GroupID,
		ThreadID:         ev.ThreadID,
		ReplyToMessageID: ev.ReplyToMessageID,
		MentionUserIDs:   ev.MentionUserIDs,
		JobID:            ev.JobID,
		BindingID:        ev.BindingID,
		DraftID:          ev.DraftID,
		Status:           "report_fallback",
		Title:            ev.Title,
		Text:             strings.Join(lines, "\n"),
	})
}

// deliverOutboundArtifacts fetches flagged report/image artifacts from Manager
// and sends them via FileSender when supported. It NEVER returns an error so SSE
// seq advancement is never blocked.
func (b *Bridge) deliverOutboundArtifacts(ctx context.Context, ev outboundDeliveryMeta) {
	var targets []OutboundArtifact
	for _, a := range ev.Artifacts {
		if a.DeliverToIM {
			targets = append(targets, a)
		}
	}
	if len(targets) == 0 || ctx.Err() != nil {
		return
	}
	sender, ok := b.Adapter.(FileSender)
	if !ok {
		b.sendFallbackLinkNotice(ctx, ev, targets, "当前 IM 适配器暂不支持直发文件，请通过链接下载：")
		return
	}

	var failed []OutboundArtifact
	unsupported := false
	for i, art := range targets {
		if unsupported {
			failed = append(failed, art)
			continue
		}
		tmpPath, sizeBytes, err := b.downloadGatewayArtifact(ctx, ev, art)
		if err != nil {
			fmt.Fprintf(os.Stderr, "[chat-bridge] artifact download seq=%d id=%s failed: %v\n", ev.Seq, art.ArtifactID, err)
			failed = append(failed, art)
			continue
		}
		mediaKind := strings.TrimSpace(art.MediaKind)
		if mediaKind == "" {
			mediaKind = "file"
		}
		outFile := OutboundFile{
			DeliveryID:       fmt.Sprintf("ev-%d-file-%d-%d", ev.Seq, i, b.delSeq.Add(1)),
			Channel:          ev.Channel,
			GroupID:          ev.GroupID,
			ThreadID:         ev.ThreadID,
			ReplyToMessageID: ev.ReplyToMessageID,
			MediaKind:        mediaKind,
			Filename:         art.Filename,
			LocalPath:        tmpPath,
			SizeBytes:        sizeBytes,
			Caption:          art.Description,
		}
		var botMsgID string
		var sendErr error
		for attempt := 0; attempt < 2; attempt++ {
			if attempt > 0 {
				outFile.DeliveryID = fmt.Sprintf("ev-%d-file-%d-%d", ev.Seq, i, b.delSeq.Add(1))
			}
			botMsgID, sendErr = sender.SendFile(ctx, outFile)
			if sendErr == nil || errors.Is(sendErr, ErrFileSendUnsupported) || errors.Is(sendErr, errAdapterClosed) {
				break
			}
		}
		_ = os.Remove(tmpPath)

		if sendErr != nil {
			if errors.Is(sendErr, ErrFileSendUnsupported) {
				unsupported = true
			}
			fmt.Fprintf(os.Stderr, "[chat-bridge] send_file seq=%d id=%s failed: %v\n", ev.Seq, art.ArtifactID, sendErr)
			failed = append(failed, art)
			continue
		}
		if botMsgID != "" && (ev.BindingID != "" || ev.JobID != "" || ev.DraftID != "") {
			b.sendAck(ctx, ev.Channel, ev.GroupID, ev.ThreadID, botMsgID, ev.BindingID, ev.JobID, ev.DraftID, ev.Owner)
		}
	}
	if len(failed) > 0 {
		reason := "以下报告文件直发失败，请通过链接下载："
		if unsupported {
			reason = "当前 IM 适配器不支持直发文件，请通过链接下载："
		}
		b.sendFallbackLinkNotice(ctx, ev, failed, reason)
	}
}
