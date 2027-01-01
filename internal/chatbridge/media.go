package chatbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

const (
	maxAttachMediaCount = 10
	maxAttachMediaBytes = 5 << 20 // 5 MiB per image
)

type chatMediaMeta struct {
	RefID         string    `json:"ref_id,omitempty"`
	MessageID     string    `json:"message_id,omitempty"`
	OriginalName  string    `json:"original_name,omitempty"`
	SenderID      string    `json:"sender_id,omitempty"`
	SenderName    string    `json:"sender_name,omitempty"`
	SentAt        time.Time `json:"sent_at,omitempty"`
	ContextText   string    `json:"context_text,omitempty"`
	VisionSummary string    `json:"vision_summary,omitempty"`
	Source        string    `json:"source,omitempty"`
}

func (b *Bridge) executeAttachMediaAction(ctx context.Context, msg InboundMessage, act BridgeAction) {
	targetID := strings.TrimSpace(act.TargetArchiveID)
	if targetID == "" || len(act.ImageRefs) == 0 {
		return
	}
	senderID := strings.TrimSpace(act.SenderID)
	if senderID == "" {
		senderID = msg.SenderID
	}
	mCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	if err := b.uploadChatMedia(mCtx, targetID, msg, senderID, act.ImageRefs, act.ImageVisionSummaries); err != nil {
		fmt.Fprintf(os.Stderr, "[chat-bridge] attach_media archive=%s warning: %v\n", targetID, err)
	}
}

// uploadChatMedia streams up to maxAttachMediaCount group chat images to Manager
// POST /api/chat/v1/archives/{archive_id}/media without re-compressing log archives.
func (b *Bridge) uploadChatMedia(ctx context.Context, archiveID string, msg InboundMessage, senderID string, refs []FileRef, visionSummaries map[string]string) error {
	archiveID = strings.TrimSpace(archiveID)
	if archiveID == "" || len(refs) == 0 {
		return nil
	}
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)

	var metas []chatMediaMeta
	added := 0
	for _, r := range refs {
		if added >= maxAttachMediaCount {
			break
		}
		if r.Size > maxAttachMediaBytes {
			continue
		}
		fCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		rc, openedName, err := b.openFileStream(fCtx, msg.GroupID, r.MessageID, r)
		if err != nil {
			cancel()
			fmt.Fprintf(os.Stderr, "[chat-bridge] skip chat image %q: %v\n", r.Name, err)
			continue
		}
		data, rErr := io.ReadAll(io.LimitReader(rc, maxAttachMediaBytes+1))
		_ = rc.Close()
		cancel()
		if rErr != nil || len(data) == 0 || len(data) > maxAttachMediaBytes {
			continue
		}
		fname := strings.TrimSpace(r.Name)
		if fname == "" {
			fname = strings.TrimSpace(openedName)
		}
		if fname == "" {
			fname = fmt.Sprintf("image_%d.png", added+1)
		}
		part, pErr := mw.CreateFormFile("files", fname)
		if pErr != nil {
			return pErr
		}
		if _, wErr := part.Write(data); wErr != nil {
			return wErr
		}
		vs := ""
		if visionSummaries != nil {
			if v := strings.TrimSpace(visionSummaries[r.RefID]); v != "" {
				vs = v
			} else if v := strings.TrimSpace(visionSummaries[r.MessageID]); v != "" {
				vs = v
			}
		}
		metas = append(metas, chatMediaMeta{
			RefID:         r.RefID,
			MessageID:     r.MessageID,
			OriginalName:  fname,
			SenderID:      r.SenderID,
			SenderName:    r.SenderName,
			SentAt:        r.Timestamp,
			ContextText:   r.Snippet,
			VisionSummary: vs,
			Source:        r.Source,
		})
		added++
	}
	if added == 0 {
		return nil
	}
	metaJSON, _ := json.Marshal(metas)
	_ = mw.WriteField("meta", string(metaJSON))
	if err := mw.Close(); err != nil {
		return err
	}

	endpoint := b.ManagerURL + "/api/chat/v1/archives/" + url.PathEscape(archiveID) + "/media"
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &body)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Chat-Gateway-Secret", b.GatewaySecret)
	req.Header.Set("X-Chat-Sender-ID", senderID)
	if strings.TrimSpace(msg.Channel) != "" {
		req.Header.Set("X-Chat-Channel", msg.Channel)
	}
	if strings.TrimSpace(msg.GroupID) != "" {
		req.Header.Set("X-Chat-Group-ID", msg.GroupID)
	}
	if strings.TrimSpace(msg.ChatType) != "" {
		req.Header.Set("X-Chat-Type", msg.ChatType)
	}

	resp, err := b.uploadClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		snippet, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(snippet)))
	}
	return nil
}
