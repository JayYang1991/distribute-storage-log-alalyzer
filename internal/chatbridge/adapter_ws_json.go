package chatbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"
)

// WSJSONAdapter declaratively bridges any plain JSON WebSocket IM server without writing code.
type WSJSONAdapter struct {
	cfg        WSJSONConfig
	httpClient *http.Client

	mu      sync.Mutex
	conn    *WSConn
	closed  bool
	readyCh chan struct{}
}

func NewWSJSONAdapter(cfg WSJSONConfig) *WSJSONAdapter {
	return &WSJSONAdapter{
		cfg:        cfg,
		httpClient: &http.Client{Timeout: 30 * time.Second},
		readyCh:    make(chan struct{}),
	}
}

func (a *WSJSONAdapter) Start(ctx context.Context, onInbound func(InboundMessage)) error {
	if strings.TrimSpace(a.cfg.WSURL) == "" {
		return errors.New("ws_json.ws_url is required")
	}
	delay := time.Duration(a.cfg.ReconnectDelaySec) * time.Second
	if delay <= 0 {
		delay = 3 * time.Second
	}
	for {
		if ctx.Err() != nil || a.isClosed() {
			return ctx.Err()
		}
		err := a.runOnce(ctx, onInbound)
		if ctx.Err() != nil || a.isClosed() {
			return nil
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "[chat-bridge] ws-json disconnected: %v; reconnecting in %s\n", err, delay)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
	}
}

func (a *WSJSONAdapter) runOnce(ctx context.Context, onInbound func(InboundMessage)) error {
	conn, err := DialWS(ctx, a.cfg.WSURL, a.cfg.Headers)
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.conn = conn
	if a.readyCh != nil {
		close(a.readyCh)
		a.readyCh = nil
	}
	a.mu.Unlock()
	defer func() {
		a.mu.Lock()
		if a.conn == conn {
			a.conn = nil
			if !a.closed && a.readyCh == nil {
				a.readyCh = make(chan struct{})
			}
		}
		a.mu.Unlock()
		_ = conn.Close()
	}()

	for _, frame := range a.cfg.InitFrames {
		if strings.TrimSpace(frame) == "" {
			continue
		}
		if err := conn.WriteText(frame); err != nil {
			return fmt.Errorf("init frame failed: %w", err)
		}
	}

	hbStop := make(chan struct{})
	defer close(hbStop)
	if a.cfg.HeartbeatIntervalSec > 0 && strings.TrimSpace(a.cfg.HeartbeatFrame) != "" {
		go func() {
			ticker := time.NewTicker(time.Duration(a.cfg.HeartbeatIntervalSec) * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-hbStop:
					return
				case <-ticker.C:
					_ = conn.WriteText(a.cfg.HeartbeatFrame)
				}
			}
		}()
	}

	for {
		op, payload, err := conn.ReadMessage(ctx)
		if err != nil {
			return err
		}
		if op != 0x1 {
			continue
		}
		var doc interface{}
		if err := json.Unmarshal(payload, &doc); err != nil {
			continue
		}
		if a.cfg.EventTypePath != "" && a.cfg.EventTypeValue != "" {
			if jsonPathString(doc, a.cfg.EventTypePath) != a.cfg.EventTypeValue {
				continue
			}
		}
		text := jsonPathString(doc, a.cfg.TextPath)
		mentioned := false
		if a.cfg.MentionedPath != "" {
			mentioned = jsonPathBool(doc, a.cfg.MentionedPath)
		}
		if !mentioned && a.cfg.MentionContains != "" && strings.Contains(text, a.cfg.MentionContains) {
			mentioned = true
		}
		replyTo := jsonPathString(doc, a.cfg.ReplyToPath)
		if replyTo == "" && a.cfg.QuotedMessageIDPath != "" {
			replyTo = jsonPathString(doc, a.cfg.QuotedMessageIDPath)
		}
		msg := InboundMessage{
			GroupID:          jsonPathString(doc, a.cfg.GroupIDPath),
			GroupName:        jsonPathString(doc, a.cfg.GroupNamePath),
			ChatType:         jsonPathString(doc, a.cfg.ChatTypePath),
			ThreadID:         jsonPathString(doc, a.cfg.ThreadIDPath),
			MessageID:        jsonPathString(doc, a.cfg.MessageIDPath),
			ReplyToMessageID: replyTo,
			SenderID:         jsonPathString(doc, a.cfg.SenderIDPath),
			SenderName:       jsonPathString(doc, a.cfg.SenderNamePath),
			Text:             text,
			Mentioned:        mentioned,
		}
		if a.cfg.AttachmentsPath != "" {
			if rawAtts, ok := extractJSONPath(doc, a.cfg.AttachmentsPath).([]interface{}); ok {
				for idx, item := range rawAtts {
					m, ok := item.(map[string]interface{})
					if !ok {
						continue
					}
					name := jsonPathString(m, "name")
					if name == "" {
						name = jsonPathString(m, "filename")
					}
					key := jsonPathString(m, "im_file_key")
					if key == "" {
						key = jsonPathString(m, "file_key")
					}
					if key == "" {
						key = jsonPathString(m, "id")
					}
					dlURL := jsonPathString(m, "download_url")
					if dlURL == "" {
						dlURL = jsonPathString(m, "url")
					}
					if dlURL == "" && a.cfg.FileDownloadURLTemplate != "" && key != "" {
						dlURL = strings.ReplaceAll(a.cfg.FileDownloadURLTemplate, "{{file_key}}", key)
						dlURL = strings.ReplaceAll(dlURL, "{{name}}", name)
					}
					var sz int64
					if v, ok := m["size"].(float64); ok {
						sz = int64(v)
					}
					if name == "" && key == "" {
						continue
					}
					msg.FileRefs = append(msg.FileRefs, FileRef{
						RefID:       fmt.Sprintf("f-%s-%d", sanitizeRefToken(msg.MessageID), idx+1),
						IMFileKey:   key,
						DownloadURL: dlURL,
						MessageID:   msg.MessageID,
						Name:        name,
						Size:        sz,
						MimeType:    jsonPathString(m, "mime_type"),
						SenderID:    msg.SenderID,
						SenderName:  msg.SenderName,
					})
				}
			}
		}
		if msg.GroupID == "" || msg.MessageID == "" || msg.SenderID == "" {
			continue
		}
		if onInbound != nil {
			go onInbound(msg)
		}
	}
}

func (a *WSJSONAdapter) Send(ctx context.Context, msg OutboundMessage) (string, error) {
	if strings.TrimSpace(a.cfg.OutboundHTTPURL) != "" {
		tpl := a.cfg.OutboundHTTPTemplate
		if strings.TrimSpace(tpl) == "" {
			raw, _ := json.Marshal(msg)
			tpl = string(raw)
		} else {
			tpl = renderJSONTemplate(tpl, msg)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.OutboundHTTPURL, bytes.NewBufferString(tpl))
		if err != nil {
			return "", err
		}
		req.Header.Set("Content-Type", "application/json")
		for k, v := range a.cfg.OutboundHTTPHeaders {
			if strings.TrimSpace(k) != "" {
				req.Header.Set(k, v)
			}
		}
		resp, err := a.httpClient.Do(req)
		if err != nil {
			return "", err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return "", fmt.Errorf("outbound HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
		}
		if a.cfg.ResponseMessageIDPath != "" && len(bytes.TrimSpace(body)) > 0 {
			var doc interface{}
			if json.Unmarshal(body, &doc) == nil {
				return jsonPathString(doc, a.cfg.ResponseMessageIDPath), nil
			}
		}
		return "", nil
	}

	var out string
	if strings.TrimSpace(a.cfg.OutboundWSTemplate) != "" {
		out = renderJSONTemplate(a.cfg.OutboundWSTemplate, msg)
	} else {
		raw, _ := json.Marshal(msg)
		out = string(raw)
	}

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			return "", errAdapterClosed
		}
		conn := a.conn
		if conn != nil {
			a.mu.Unlock()
			return "", conn.WriteText(out)
		}
		if a.readyCh == nil {
			a.readyCh = make(chan struct{})
		}
		waitCh := a.readyCh
		a.mu.Unlock()

		select {
		case <-waitCh:
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timer.C:
			return "", errors.New("ws-json adapter is not connected")
		}
	}
}

func renderFileJSONTemplate(tpl string, file OutboundFile) string {
	esc := func(s string) string {
		b, _ := json.Marshal(s)
		if len(b) >= 2 && b[0] == '"' && b[len(b)-1] == '"' {
			return string(b[1 : len(b)-1])
		}
		return s
	}
	return strings.NewReplacer(
		"{{delivery_id}}", esc(file.DeliveryID),
		"{{channel}}", esc(file.Channel),
		"{{group_id}}", esc(file.GroupID),
		"{{thread_id}}", esc(file.ThreadID),
		"{{reply_to_message_id}}", esc(file.ReplyToMessageID),
		"{{media_kind}}", esc(file.MediaKind),
		"{{filename}}", esc(file.Filename),
		"{{local_path}}", esc(file.LocalPath),
		"{{caption}}", esc(file.Caption),
	).Replace(tpl)
}

// SendFile implements FileSender optionally via WSJSONConfig.SendFileFrame.
func (a *WSJSONAdapter) SendFile(ctx context.Context, file OutboundFile) (string, error) {
	if strings.TrimSpace(a.cfg.SendFileFrame) == "" {
		return "", ErrFileSendUnsupported
	}
	out := renderFileJSONTemplate(a.cfg.SendFileFrame, file)
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			return "", errAdapterClosed
		}
		conn := a.conn
		if conn != nil {
			a.mu.Unlock()
			return "", conn.WriteText(out)
		}
		if a.readyCh == nil {
			a.readyCh = make(chan struct{})
		}
		waitCh := a.readyCh
		a.mu.Unlock()

		select {
		case <-waitCh:
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timer.C:
			return "", errors.New("ws-json adapter is not connected")
		}
	}
}

func (a *WSJSONAdapter) isClosed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closed
}

func (a *WSJSONAdapter) Close() error {
	a.mu.Lock()
	a.closed = true
	conn := a.conn
	a.conn = nil
	if a.readyCh != nil {
		close(a.readyCh)
		a.readyCh = nil
	}
	a.mu.Unlock()
	if conn != nil {
		return conn.Close()
	}
	return nil
}
