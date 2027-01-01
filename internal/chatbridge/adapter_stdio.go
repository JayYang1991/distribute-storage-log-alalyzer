package chatbridge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type stdioAckResult struct {
	botMessageID string
	err          error
}

type stdioFetchFileResult struct {
	res FetchFileResult
	err error
}

type stdioFetchMessageResult struct {
	msg *QuotedMessage
	err error
}

type stdioFetchHistoryResult struct {
	msgs  []ContextMessage
	files []FileRef
	err   error
}

type stdioSendFileResult struct {
	botMessageID string
	err          error
}

// StdioAdapter runs any private local IM adapter script/binary over stdin/stdout NDJSON.
type StdioAdapter struct {
	Command string
	Args    []string

	mu                  sync.Mutex
	stdin               io.WriteCloser
	cmd                 *exec.Cmd
	closed              bool
	readyCh             chan struct{}
	reqSeq              atomic.Int64
	fileSendUnsupported atomic.Bool
	pendingMu           sync.Mutex
	pending             map[string]chan stdioAckResult
	pendingFiles        map[string]chan stdioFetchFileResult
	pendingMsgs         map[string]chan stdioFetchMessageResult
	pendingHist         map[string]chan stdioFetchHistoryResult
	pendingSendFiles    map[string]chan stdioSendFileResult
}

func NewStdioAdapter(command string, args []string) *StdioAdapter {
	return &StdioAdapter{
		Command:          command,
		Args:             append([]string(nil), args...),
		readyCh:          make(chan struct{}),
		pending:          make(map[string]chan stdioAckResult),
		pendingFiles:     make(map[string]chan stdioFetchFileResult),
		pendingMsgs:      make(map[string]chan stdioFetchMessageResult),
		pendingHist:      make(map[string]chan stdioFetchHistoryResult),
		pendingSendFiles: make(map[string]chan stdioSendFileResult),
	}
}

func (a *StdioAdapter) Start(ctx context.Context, onInbound func(InboundMessage)) error {
	if strings.TrimSpace(a.Command) == "" {
		return errors.New("stdio adapter requires adapter_cmd")
	}
	for {
		if ctx.Err() != nil || a.isClosed() {
			return ctx.Err()
		}
		err := a.runOnce(ctx, onInbound)
		a.failAllPending(errAdapterClosed)
		if ctx.Err() != nil || a.isClosed() {
			return nil
		}
		if err != nil {
			fmt.Fprintf(os.Stderr, "[chat-bridge] stdio adapter exited: %v; restarting in 2s\n", err)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(2 * time.Second):
		}
	}
}

func (a *StdioAdapter) runOnce(ctx context.Context, onInbound func(InboundMessage)) error {
	cmd := exec.CommandContext(ctx, a.Command, a.Args...)
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return err
	}
	cmd.Stderr = os.Stderr
	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return err
	}

	a.mu.Lock()
	a.cmd = cmd
	a.stdin = stdin
	if a.readyCh != nil {
		close(a.readyCh)
		a.readyCh = nil
	}
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		if a.stdin == stdin {
			a.stdin = nil
			if !a.closed && a.readyCh == nil {
				a.readyCh = make(chan struct{})
			}
		}
		if a.cmd == cmd {
			a.cmd = nil
		}
		a.mu.Unlock()
		_ = stdin.Close()
		_ = stdout.Close()
	}()

	scanner := bufio.NewScanner(stdout)
	scanner.Buffer(make([]byte, 64*1024), 8<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var env struct {
			Type             string              `json:"type"`
			ReqID            string              `json:"req_id"`
			DeliveryID       string              `json:"delivery_id"`
			BotMessageID     string              `json:"bot_message_id"`
			Error            string              `json:"error"`
			Channel          string              `json:"channel"`
			GroupID          string              `json:"group_id"`
			GroupName        string              `json:"group_name"`
			ChatType         string              `json:"chat_type"`
			ThreadID         string              `json:"thread_id"`
			MessageID        string              `json:"message_id"`
			ReplyToMessageID string              `json:"reply_to_message_id"`
			SenderID         string              `json:"sender_id"`
			SenderName       string              `json:"sender_name"`
			Text             string              `json:"text"`
			Timestamp        time.Time           `json:"timestamp"`
			Mentioned        bool                `json:"mentioned"`
			Attachments      []InboundAttachment `json:"attachments"`
			FileRefs         []FileRef           `json:"file_refs"`
			QuotedMessage    *QuotedMessage      `json:"quoted_message"`
			Images           []ImageAttachment   `json:"images"`
			// fetch_file_result fields
			LocalPath       string            `json:"local_path"`
			DownloadURL     string            `json:"download_url"`
			DownloadHeaders map[string]string `json:"download_headers"`
			StreamURL       string            `json:"stream_url"`
			StreamHeaders   map[string]string `json:"stream_headers"`
			Name            string            `json:"name"`
			Size            int64             `json:"size"`
			SHA256          string            `json:"sha256"`
			Cleanup         bool              `json:"cleanup"`
			// fetch_message_result field
			Message *QuotedMessage `json:"message"`
			// fetch_history_result fields
			Messages []ContextMessage `json:"messages"`
			Files    []FileRef        `json:"files"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			fmt.Fprintf(os.Stderr, "[chat-bridge] ignoring malformed stdio adapter line: %v\n", err)
			continue
		}
		switch strings.ToLower(strings.TrimSpace(env.Type)) {
		case "inbound", "context_event":
			if onInbound != nil {
				isContextOnly := strings.EqualFold(strings.TrimSpace(env.Type), "context_event")
				go onInbound(InboundMessage{
					Channel:          env.Channel,
					GroupID:          env.GroupID,
					GroupName:        env.GroupName,
					ChatType:         env.ChatType,
					ThreadID:         env.ThreadID,
					MessageID:        env.MessageID,
					ReplyToMessageID: env.ReplyToMessageID,
					SenderID:         env.SenderID,
					SenderName:       env.SenderName,
					Text:             env.Text,
					Timestamp:        env.Timestamp,
					Mentioned:        env.Mentioned && !isContextOnly,
					Attachments:      env.Attachments,
					FileRefs:         env.FileRefs,
					QuotedMessage:    env.QuotedMessage,
					Images:           env.Images,
					IsContextOnly:    isContextOnly,
				})
			}
		case "sent_ack":
			a.pendingMu.Lock()
			ch, ok := a.pending[env.DeliveryID]
			if ok {
				delete(a.pending, env.DeliveryID)
			}
			a.pendingMu.Unlock()
			if ok {
				var ackErr error
				if strings.TrimSpace(env.Error) != "" {
					ackErr = errors.New(env.Error)
				}
				ch <- stdioAckResult{botMessageID: strings.TrimSpace(env.BotMessageID), err: ackErr}
			}
		case "fetch_file_result":
			a.pendingMu.Lock()
			ch, ok := a.pendingFiles[env.ReqID]
			if ok {
				delete(a.pendingFiles, env.ReqID)
			}
			a.pendingMu.Unlock()
			if ok {
				var fetchErr error
				if strings.TrimSpace(env.Error) != "" {
					fetchErr = errors.New(env.Error)
				}
				ch <- stdioFetchFileResult{
					res: FetchFileResult{
						LocalPath:       strings.TrimSpace(env.LocalPath),
						DownloadURL:     strings.TrimSpace(env.DownloadURL),
						DownloadHeaders: cloneHeaderMap(env.DownloadHeaders),
						StreamURL:       strings.TrimSpace(env.StreamURL),
						StreamHeaders:   cloneHeaderMap(env.StreamHeaders),
						Name:            strings.TrimSpace(env.Name),
						Size:            env.Size,
						SHA256:          strings.TrimSpace(env.SHA256),
						Cleanup:         env.Cleanup,
						Error:           strings.TrimSpace(env.Error),
					},
					err: fetchErr,
				}
			}
		case "fetch_message_result":
			a.pendingMu.Lock()
			ch, ok := a.pendingMsgs[env.ReqID]
			if ok {
				delete(a.pendingMsgs, env.ReqID)
			}
			a.pendingMu.Unlock()
			if ok {
				var fetchErr error
				if strings.TrimSpace(env.Error) != "" {
					fetchErr = errors.New(env.Error)
				}
				ch <- stdioFetchMessageResult{
					msg: env.Message,
					err: fetchErr,
				}
			}
		case "fetch_history_result":
			a.pendingMu.Lock()
			ch, ok := a.pendingHist[env.ReqID]
			if ok {
				delete(a.pendingHist, env.ReqID)
			}
			a.pendingMu.Unlock()
			if ok {
				var fetchErr error
				if strings.TrimSpace(env.Error) != "" {
					fetchErr = errors.New(env.Error)
				}
				ch <- stdioFetchHistoryResult{
					msgs:  env.Messages,
					files: env.Files,
					err:   fetchErr,
				}
			}
		case "send_file_result":
			a.pendingMu.Lock()
			ch, ok := a.pendingSendFiles[env.ReqID]
			if ok {
				delete(a.pendingSendFiles, env.ReqID)
			}
			a.pendingMu.Unlock()
			if ok {
				var sfErr error
				if rawErr := strings.TrimSpace(env.Error); rawErr != "" {
					if strings.EqualFold(rawErr, "unsupported") {
						sfErr = ErrFileSendUnsupported
					} else {
						sfErr = errors.New(rawErr)
					}
				}
				ch <- stdioSendFileResult{
					botMessageID: strings.TrimSpace(env.BotMessageID),
					err:          sfErr,
				}
			}
		}
	}
	waitErr := cmd.Wait()
	if err := scanner.Err(); err != nil {
		return err
	}
	return waitErr
}

func (a *StdioAdapter) writeFrame(ctx context.Context, payload interface{}) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	raw = append(raw, '\n')

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			return errAdapterClosed
		}
		if a.stdin != nil {
			_, err = a.stdin.Write(raw)
			a.mu.Unlock()
			return err
		}
		if a.readyCh == nil {
			a.readyCh = make(chan struct{})
		}
		waitCh := a.readyCh
		a.mu.Unlock()

		select {
		case <-waitCh:
		case <-ctx.Done():
			return ctx.Err()
		case <-timer.C:
			return errors.New("stdio adapter not running")
		}
	}
}

func (a *StdioAdapter) Send(ctx context.Context, msg OutboundMessage) (string, error) {
	ch := make(chan stdioAckResult, 1)
	a.pendingMu.Lock()
	a.pending[msg.DeliveryID] = ch
	a.pendingMu.Unlock()
	defer func() {
		a.pendingMu.Lock()
		delete(a.pending, msg.DeliveryID)
		a.pendingMu.Unlock()
	}()

	payload := struct {
		Type string `json:"type"`
		OutboundMessage
	}{
		Type:            "outbound",
		OutboundMessage: msg,
	}
	if err := a.writeFrame(ctx, payload); err != nil {
		return "", err
	}

	timeout := 15 * time.Second
	select {
	case res := <-ch:
		return res.botMessageID, res.err
	case <-ctx.Done():
		return "", ctx.Err()
	case <-time.After(timeout):
		// Tolerate adapters that don't emit sent_ack.
		return "", nil
	}
}

// FetchFile requests the external stdio adapter to lazily download a remote IM file to a local temp path.
func (a *StdioAdapter) FetchFile(ctx context.Context, req FetchFileRequest) (FetchFileResult, error) {
	if strings.TrimSpace(req.ReqID) == "" {
		req.ReqID = fmt.Sprintf("ff-%d", a.reqSeq.Add(1))
	}
	ch := make(chan stdioFetchFileResult, 1)
	a.pendingMu.Lock()
	a.pendingFiles[req.ReqID] = ch
	a.pendingMu.Unlock()
	defer func() {
		a.pendingMu.Lock()
		delete(a.pendingFiles, req.ReqID)
		a.pendingMu.Unlock()
	}()

	payload := struct {
		Type string `json:"type"`
		FetchFileRequest
	}{
		Type:             "fetch_file",
		FetchFileRequest: req,
	}
	if err := a.writeFrame(ctx, payload); err != nil {
		return FetchFileResult{}, err
	}

	timer := time.NewTimer(5 * time.Minute)
	defer timer.Stop()
	select {
	case out := <-ch:
		return out.res, out.err
	case <-ctx.Done():
		return FetchFileResult{}, ctx.Err()
	case <-timer.C:
		return FetchFileResult{}, fmt.Errorf("fetch_file timed out for %s", req.FileRef.Name)
	}
}

// FetchMessage requests the external stdio adapter to look up an uncached quoted message by ID.
func (a *StdioAdapter) FetchMessage(ctx context.Context, groupID, messageID string) (*QuotedMessage, error) {
	reqID := fmt.Sprintf("fm-%d", a.reqSeq.Add(1))
	ch := make(chan stdioFetchMessageResult, 1)
	a.pendingMu.Lock()
	a.pendingMsgs[reqID] = ch
	a.pendingMu.Unlock()
	defer func() {
		a.pendingMu.Lock()
		delete(a.pendingMsgs, reqID)
		a.pendingMu.Unlock()
	}()

	payload := map[string]string{
		"type":       "fetch_message",
		"req_id":     reqID,
		"group_id":   groupID,
		"message_id": messageID,
	}
	if err := a.writeFrame(ctx, payload); err != nil {
		return nil, err
	}

	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	select {
	case out := <-ch:
		return out.msg, out.err
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-timer.C:
		return nil, fmt.Errorf("fetch_message timed out for %s", messageID)
	}
}

// FetchHistory requests the external stdio adapter to fetch recent group chat history and file references.
func (a *StdioAdapter) FetchHistory(ctx context.Context, groupID string, windowMinutes, limit int) ([]ContextMessage, []FileRef, error) {
	reqID := fmt.Sprintf("fh-%d", a.reqSeq.Add(1))
	ch := make(chan stdioFetchHistoryResult, 1)
	a.pendingMu.Lock()
	a.pendingHist[reqID] = ch
	a.pendingMu.Unlock()
	defer func() {
		a.pendingMu.Lock()
		delete(a.pendingHist, reqID)
		a.pendingMu.Unlock()
	}()

	payload := map[string]interface{}{
		"type":           "fetch_history",
		"req_id":         reqID,
		"group_id":       groupID,
		"window_minutes": windowMinutes,
		"limit":          limit,
	}
	if err := a.writeFrame(ctx, payload); err != nil {
		return nil, nil, err
	}

	timer := time.NewTimer(15 * time.Second)
	defer timer.Stop()
	select {
	case out := <-ch:
		return out.msgs, out.files, out.err
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	case <-timer.C:
		return nil, nil, fmt.Errorf("fetch_history timed out for group %s", groupID)
	}
}

// SendFile implements FileSender over stdin/stdout NDJSON.
// When the adapter reports "unsupported" or times out after 10s, the unsupported
// capability is cached so subsequent sends degrade immediately to download links.
func (a *StdioAdapter) SendFile(ctx context.Context, file OutboundFile) (string, error) {
	if a.fileSendUnsupported.Load() {
		return "", ErrFileSendUnsupported
	}
	reqID := fmt.Sprintf("sf-%d", a.reqSeq.Add(1))
	ch := make(chan stdioSendFileResult, 1)
	a.pendingMu.Lock()
	if a.pendingSendFiles == nil {
		a.pendingSendFiles = make(map[string]chan stdioSendFileResult)
	}
	a.pendingSendFiles[reqID] = ch
	a.pendingMu.Unlock()
	defer func() {
		a.pendingMu.Lock()
		delete(a.pendingSendFiles, reqID)
		a.pendingMu.Unlock()
	}()

	payload := map[string]interface{}{
		"type":                "send_file",
		"req_id":              reqID,
		"delivery_id":         file.DeliveryID,
		"group_id":            file.GroupID,
		"thread_id":           file.ThreadID,
		"reply_to_message_id": file.ReplyToMessageID,
		"media_kind":          file.MediaKind,
		"filename":            file.Filename,
		"local_path":          file.LocalPath,
		"size_bytes":          file.SizeBytes,
		"caption":             file.Caption,
	}
	if err := a.writeFrame(ctx, payload); err != nil {
		return "", err
	}

	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case out := <-ch:
		if errors.Is(out.err, ErrFileSendUnsupported) {
			a.fileSendUnsupported.Store(true)
			return "", ErrFileSendUnsupported
		}
		return out.botMessageID, out.err
	case <-ctx.Done():
		return "", ctx.Err()
	case <-timer.C:
		a.fileSendUnsupported.Store(true)
		return "", ErrFileSendUnsupported
	}
}

func (a *StdioAdapter) failAllPending(err error) {
	a.pendingMu.Lock()
	defer a.pendingMu.Unlock()
	for id, ch := range a.pending {
		select {
		case ch <- stdioAckResult{err: err}:
		default:
		}
		delete(a.pending, id)
	}
	for id, ch := range a.pendingFiles {
		select {
		case ch <- stdioFetchFileResult{err: err}:
		default:
		}
		delete(a.pendingFiles, id)
	}
	for id, ch := range a.pendingMsgs {
		select {
		case ch <- stdioFetchMessageResult{err: err}:
		default:
		}
		delete(a.pendingMsgs, id)
	}
	for id, ch := range a.pendingHist {
		select {
		case ch <- stdioFetchHistoryResult{err: err}:
		default:
		}
		delete(a.pendingHist, id)
	}
	for id, ch := range a.pendingSendFiles {
		select {
		case ch <- stdioSendFileResult{err: err}:
		default:
		}
		delete(a.pendingSendFiles, id)
	}
}

func (a *StdioAdapter) isClosed() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.closed
}

func (a *StdioAdapter) Close() error {
	a.mu.Lock()
	a.closed = true
	cmd := a.cmd
	stdin := a.stdin
	a.stdin = nil
	if a.readyCh != nil {
		close(a.readyCh)
		a.readyCh = nil
	}
	a.mu.Unlock()
	if stdin != nil {
		_ = stdin.Close()
	}
	if cmd != nil && cmd.Process != nil {
		_ = cmd.Process.Kill()
	}
	a.failAllPending(errAdapterClosed)
	return nil
}
