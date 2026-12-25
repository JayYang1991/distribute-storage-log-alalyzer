package chatbridge

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type bridgeState struct {
	LastSeq uint64 `json:"last_seq"`
}

// Bridge connects an IM Adapter to Manager /api/chat/v1/* endpoints with durable SSE cursor persistence.
type Bridge struct {
	ManagerURL    string
	GatewaySecret string
	Channel       string
	StateFile     string
	Adapter       Adapter

	httpClient     *http.Client
	sseClient      *http.Client
	reconnectDelay time.Duration

	stateMu sync.Mutex
	lastSeq uint64
	delSeq  atomic.Int64
}

func NewBridge(managerURL, gatewaySecret, channel, stateFile string, adapter Adapter) (*Bridge, error) {
	base := strings.TrimRight(strings.TrimSpace(managerURL), "/")
	if base == "" {
		return nil, errors.New("manager_url is required")
	}
	secret := strings.TrimSpace(gatewaySecret)
	if secret == "" {
		return nil, errors.New("gateway_secret is required (or CHAT_GATEWAY_SECRET env)")
	}
	if strings.TrimSpace(channel) == "" {
		channel = "internal"
	}
	if adapter == nil {
		return nil, errors.New("adapter is required")
	}
	b := &Bridge{
		ManagerURL:     base,
		GatewaySecret:  secret,
		Channel:        strings.TrimSpace(channel),
		StateFile:      strings.TrimSpace(stateFile),
		Adapter:        adapter,
		httpClient:     &http.Client{Timeout: 60 * time.Second},
		sseClient:      &http.Client{Timeout: 0},
		reconnectDelay: 3 * time.Second,
	}
	b.loadState()
	return b, nil
}

func (b *Bridge) loadState() {
	if b.StateFile == "" {
		return
	}
	raw, err := os.ReadFile(b.StateFile)
	if err != nil {
		return
	}
	var st bridgeState
	if json.Unmarshal(raw, &st) == nil {
		b.stateMu.Lock()
		b.lastSeq = st.LastSeq
		b.stateMu.Unlock()
	}
}

func (b *Bridge) getLastSeq() uint64 {
	b.stateMu.Lock()
	defer b.stateMu.Unlock()
	return b.lastSeq
}

func (b *Bridge) saveLastSeq(seq uint64) {
	b.stateMu.Lock()
	if seq <= b.lastSeq {
		b.stateMu.Unlock()
		return
	}
	b.lastSeq = seq
	path := b.StateFile
	b.stateMu.Unlock()
	if path == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(path), 0755)
	data, _ := json.Marshal(bridgeState{LastSeq: seq})
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0600); err == nil {
		_ = os.Rename(tmp, path)
	}
}

// Run starts both the outbound SSE subscriber and the IM adapter loop until ctx is cancelled or adapter exits.
func (b *Bridge) Run(ctx context.Context) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer func() { _ = b.Adapter.Close() }()

	go b.consumeOutboundLoop(runCtx)

	return b.Adapter.Start(runCtx, func(msg InboundMessage) {
		b.handleInbound(runCtx, msg)
	})
}

func (b *Bridge) handleInbound(ctx context.Context, msg InboundMessage) {
	if strings.TrimSpace(msg.Channel) == "" {
		msg.Channel = b.Channel
	}
	// Upload any local attachments using the sender's identity before forwarding the chat message.
	atts := make([]map[string]string, 0, len(msg.Attachments))
	for _, att := range msg.Attachments {
		archiveID := strings.TrimSpace(att.ArchiveID)
		if archiveID == "" && strings.TrimSpace(att.LocalPath) != "" {
			uploadedID, err := b.uploadAttachment(ctx, msg.SenderID, att.Name, att.LocalPath)
			if err != nil {
				_, _ = b.Adapter.Send(ctx, OutboundMessage{
					DeliveryID:       fmt.Sprintf("del-%d", b.delSeq.Add(1)),
					Channel:          msg.Channel,
					GroupID:          msg.GroupID,
					ThreadID:         msg.ThreadID,
					ReplyToMessageID: msg.MessageID,
					MentionUserIDs:   []string{msg.SenderID},
					Text:             fmt.Sprintf("上传日志附件 %s 失败：%v", filepath.Base(att.LocalPath), err),
				})
				return
			}
			archiveID = uploadedID
		}
		if archiveID != "" {
			atts = append(atts, map[string]string{
				"name":       att.Name,
				"archive_id": archiveID,
			})
		}
	}

	reqBody := map[string]interface{}{
		"channel":             msg.Channel,
		"group_id":            msg.GroupID,
		"thread_id":           msg.ThreadID,
		"message_id":          msg.MessageID,
		"reply_to_message_id": msg.ReplyToMessageID,
		"sender_id":           msg.SenderID,
		"sender_name":         msg.SenderName,
		"text":                msg.Text,
		"mentioned":           msg.Mentioned,
		"attachments":         atts,
	}
	raw, _ := json.Marshal(reqBody)
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, b.ManagerURL+"/api/chat/v1/inbound", bytes.NewReader(raw))
	if err != nil {
		return
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("X-Chat-Gateway-Secret", b.GatewaySecret)

	resp, err := b.httpClient.Do(httpReq)
	if err != nil {
		fmt.Fprintf(os.Stderr, "[chat-bridge] inbound forward failed: %v\n", err)
		return
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		fmt.Fprintf(os.Stderr, "[chat-bridge] inbound HTTP %d: %s\n", resp.StatusCode, strings.TrimSpace(string(body)))
		return
	}

	var inResp struct {
		OK             bool     `json:"ok"`
		Ignored        bool     `json:"ignored"`
		ReplyText      string   `json:"reply_text"`
		JobID          string   `json:"job_id"`
		DraftID        string   `json:"draft_id"`
		BindingID      string   `json:"binding_id"`
		WebURL         string   `json:"web_url"`
		MentionUserIDs []string `json:"mention_user_ids"`
	}
	if err := json.Unmarshal(body, &inResp); err != nil || inResp.Ignored || strings.TrimSpace(inResp.ReplyText) == "" {
		return
	}

	botMsgID, err := b.Adapter.Send(ctx, OutboundMessage{
		DeliveryID:       fmt.Sprintf("del-%d", b.delSeq.Add(1)),
		Channel:          msg.Channel,
		GroupID:          msg.GroupID,
		ThreadID:         msg.ThreadID,
		ReplyToMessageID: msg.MessageID,
		MentionUserIDs:   inResp.MentionUserIDs,
		JobID:            inResp.JobID,
		BindingID:        inResp.BindingID,
		DraftID:          inResp.DraftID,
		Text:             inResp.ReplyText,
		WebURL:           inResp.WebURL,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[chat-bridge] reply send failed: %v\n", err)
		return
	}
	if botMsgID != "" && (inResp.BindingID != "" || inResp.JobID != "" || inResp.DraftID != "") {
		b.sendAck(ctx, msg.Channel, msg.GroupID, msg.ThreadID, botMsgID, inResp.BindingID, inResp.JobID, inResp.DraftID, msg.SenderID)
	}
}

func (b *Bridge) uploadAttachment(ctx context.Context, senderID, name, localPath string) (string, error) {
	f, err := os.Open(localPath)
	if err != nil {
		return "", err
	}
	defer f.Close()
	if strings.TrimSpace(name) == "" {
		name = filepath.Base(localPath)
	}
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("sender_id", senderID)
	part, err := mw.CreateFormFile("file", name)
	if err != nil {
		return "", err
	}
	if _, err := io.Copy(part, f); err != nil {
		return "", err
	}
	if err := mw.Close(); err != nil {
		return "", err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.ManagerURL+"/api/chat/v1/archives/upload", &buf)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("X-Chat-Gateway-Secret", b.GatewaySecret)
	req.Header.Set("X-Chat-Sender-ID", senderID)

	resp, err := b.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var arc struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &arc); err != nil || arc.ID == "" {
		return "", fmt.Errorf("unexpected upload response: %s", strings.TrimSpace(string(body)))
	}
	return arc.ID, nil
}

func (b *Bridge) sendAck(ctx context.Context, channel, groupID, threadID, botMsgID, bindingID, jobID, draftID, owner string) {
	raw, _ := json.Marshal(map[string]string{
		"channel":        channel,
		"group_id":       groupID,
		"thread_id":      threadID,
		"bot_message_id": botMsgID,
		"binding_id":     bindingID,
		"job_id":         jobID,
		"draft_id":       draftID,
		"owner":          owner,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, b.ManagerURL+"/api/chat/v1/ack", bytes.NewReader(raw))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Chat-Gateway-Secret", b.GatewaySecret)
	resp, err := b.httpClient.Do(req)
	if err != nil {
		return
	}
	_ = resp.Body.Close()
}

func (b *Bridge) consumeOutboundLoop(ctx context.Context) {
	delay := b.reconnectDelay
	if delay <= 0 {
		delay = 3 * time.Second
	}
	for {
		if ctx.Err() != nil {
			return
		}
		err := b.consumeOutboundOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "[chat-bridge] outbound stream error: %v; reconnecting in %s\n", err, delay)
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
	}
}

func (b *Bridge) consumeOutboundOnce(ctx context.Context) error {
	after := b.getLastSeq()
	q := url.Values{}
	q.Set("after_seq", strconv.FormatUint(after, 10))
	if b.Channel != "" {
		q.Set("channel", b.Channel)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, b.ManagerURL+"/api/chat/v1/outbound/stream?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "text/event-stream")
	req.Header.Set("X-Chat-Gateway-Secret", b.GatewaySecret)
	req.Header.Set("Last-Event-ID", strconv.FormatUint(after, 10))

	resp, err := b.sseClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 32*1024), 4<<20)
	var curID string
	var curData strings.Builder
	flushEvent := func() error {
		raw := strings.TrimSpace(curData.String())
		curData.Reset()
		idStr := strings.TrimSpace(curID)
		curID = ""
		if raw == "" {
			return nil
		}
		var ev struct {
			Seq              uint64   `json:"seq"`
			Channel          string   `json:"channel"`
			GroupID          string   `json:"group_id"`
			ThreadID         string   `json:"thread_id"`
			ReplyToMessageID string   `json:"reply_to_message_id"`
			MentionUserIDs   []string `json:"mention_user_ids"`
			JobID            string   `json:"job_id"`
			BindingID        string   `json:"binding_id"`
			Status           string   `json:"status"`
			Title            string   `json:"title"`
			Text             string   `json:"text"`
			WebURL           string   `json:"web_url"`
		}
		if err := json.Unmarshal([]byte(raw), &ev); err != nil {
			return nil
		}
		seq := ev.Seq
		if seq == 0 && idStr != "" {
			seq, _ = strconv.ParseUint(idStr, 10, 64)
		}
		outMsg := OutboundMessage{
			DeliveryID:       fmt.Sprintf("ev-%d-%d", seq, b.delSeq.Add(1)),
			Channel:          ev.Channel,
			GroupID:          ev.GroupID,
			ThreadID:         ev.ThreadID,
			ReplyToMessageID: ev.ReplyToMessageID,
			MentionUserIDs:   ev.MentionUserIDs,
			JobID:            ev.JobID,
			BindingID:        ev.BindingID,
			Status:           ev.Status,
			Title:            ev.Title,
			Text:             ev.Text,
			WebURL:           ev.WebURL,
		}
		var botMsgID string
		var sendErr error
		backoffs := []time.Duration{0, 150 * time.Millisecond, 300 * time.Millisecond}
		for attempt, wait := range backoffs {
			if wait > 0 {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-time.After(wait):
				}
			}
			botMsgID, sendErr = b.Adapter.Send(ctx, outMsg)
			if sendErr == nil || errors.Is(sendErr, errAdapterClosed) {
				break
			}
			if attempt < len(backoffs)-1 {
				outMsg.DeliveryID = fmt.Sprintf("ev-%d-%d", seq, b.delSeq.Add(1))
			}
		}
		if sendErr != nil {
			fmt.Fprintf(os.Stderr, "[chat-bridge] outbound send seq=%d failed: %v\n", seq, sendErr)
			return sendErr
		}
		if botMsgID != "" && (ev.BindingID != "" || ev.JobID != "") {
			b.sendAck(ctx, ev.Channel, ev.GroupID, ev.ThreadID, botMsgID, ev.BindingID, ev.JobID, "", "")
		}
		if seq > 0 {
			b.saveLastSeq(seq)
		}
		return nil
	}

	for scanner.Scan() {
		line := scanner.Text()
		if line == "" {
			if err := flushEvent(); err != nil {
				return err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "id:") {
			curID = strings.TrimPrefix(line, "id:")
		} else if strings.HasPrefix(line, "data:") {
			if curData.Len() > 0 {
				curData.WriteByte('\n')
			}
			curData.WriteString(strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := flushEvent(); err != nil {
		return err
	}
	return scanner.Err()
}
