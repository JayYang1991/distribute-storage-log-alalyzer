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
	"time"
)

type stdioAckResult struct {
	botMessageID string
	err          error
}

// StdioAdapter runs any private local IM adapter script/binary over stdin/stdout NDJSON.
type StdioAdapter struct {
	Command string
	Args    []string

	mu        sync.Mutex
	stdin     io.WriteCloser
	cmd       *exec.Cmd
	closed    bool
	readyCh   chan struct{}
	pendingMu sync.Mutex
	pending   map[string]chan stdioAckResult
}

func NewStdioAdapter(command string, args []string) *StdioAdapter {
	return &StdioAdapter{
		Command: command,
		Args:    append([]string(nil), args...),
		readyCh: make(chan struct{}),
		pending: make(map[string]chan stdioAckResult),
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
	scanner.Buffer(make([]byte, 64*1024), 4<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var env struct {
			Type             string              `json:"type"`
			DeliveryID       string              `json:"delivery_id"`
			BotMessageID     string              `json:"bot_message_id"`
			Error            string              `json:"error"`
			Channel          string              `json:"channel"`
			GroupID          string              `json:"group_id"`
			ThreadID         string              `json:"thread_id"`
			MessageID        string              `json:"message_id"`
			ReplyToMessageID string              `json:"reply_to_message_id"`
			SenderID         string              `json:"sender_id"`
			SenderName       string              `json:"sender_name"`
			Text             string              `json:"text"`
			Mentioned        bool                `json:"mentioned"`
			Attachments      []InboundAttachment `json:"attachments"`
		}
		if err := json.Unmarshal([]byte(line), &env); err != nil {
			fmt.Fprintf(os.Stderr, "[chat-bridge] ignoring malformed stdio adapter line: %v\n", err)
			continue
		}
		switch strings.ToLower(strings.TrimSpace(env.Type)) {
		case "inbound":
			if onInbound != nil {
				go onInbound(InboundMessage{
					Channel:          env.Channel,
					GroupID:          env.GroupID,
					ThreadID:         env.ThreadID,
					MessageID:        env.MessageID,
					ReplyToMessageID: env.ReplyToMessageID,
					SenderID:         env.SenderID,
					SenderName:       env.SenderName,
					Text:             env.Text,
					Mentioned:        env.Mentioned,
					Attachments:      env.Attachments,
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
		}
	}
	waitErr := cmd.Wait()
	if err := scanner.Err(); err != nil {
		return err
	}
	return waitErr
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
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	raw = append(raw, '\n')

	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		a.mu.Lock()
		if a.closed {
			a.mu.Unlock()
			return "", errAdapterClosed
		}
		if a.stdin != nil {
			_, err = a.stdin.Write(raw)
			a.mu.Unlock()
			if err != nil {
				return "", err
			}
			break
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
			return "", errors.New("stdio adapter not running")
		}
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
