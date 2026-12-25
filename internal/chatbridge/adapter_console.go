package chatbridge

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"strings"
	"sync"
	"sync/atomic"
)

// ConsoleAdapter simulates a multi-user group chat on stdin/stdout for local verification.
// Input syntax:
//
//	alice: @bot 帮我看下系统状态
//	reply:bot-1 alice: 确认
//	group=g2 alice: @bot /health
type ConsoleAdapter struct {
	In      io.Reader
	Out     io.Writer
	GroupID string

	mu    sync.Mutex
	inSeq atomic.Int64
	btSeq atomic.Int64
}

func NewConsoleAdapter(in io.Reader, out io.Writer, groupID string) *ConsoleAdapter {
	if strings.TrimSpace(groupID) == "" {
		groupID = "console-group"
	}
	return &ConsoleAdapter{In: in, Out: out, GroupID: groupID}
}

func (a *ConsoleAdapter) Start(ctx context.Context, onInbound func(InboundMessage)) error {
	fmt.Fprintln(a.Out, "[chat-bridge:console] Ready. Examples: 'alice: @bot /health' or 'reply:bot-1 alice: 确认'")
	scanner := bufio.NewScanner(a.In)
	scanner.Buffer(make([]byte, 16*1024), 1<<20)
	for scanner.Scan() {
		if ctx.Err() != nil {
			return nil
		}
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		if line == "exit" || line == "quit" {
			return nil
		}
		groupID := a.GroupID
		replyTo := ""
		rest := line
		for strings.Contains(rest, " ") {
			idx := strings.IndexByte(rest, ' ')
			tok := rest[:idx]
			if strings.HasPrefix(tok, "group=") {
				groupID = strings.TrimPrefix(tok, "group=")
				rest = strings.TrimSpace(rest[idx+1:])
				continue
			}
			if strings.HasPrefix(tok, "reply:") {
				replyTo = strings.TrimPrefix(tok, "reply:")
				rest = strings.TrimSpace(rest[idx+1:])
				continue
			}
			break
		}
		sender := "admin"
		text := rest
		if colon := strings.IndexByte(rest, ':'); colon > 0 && colon < 40 {
			sender = strings.TrimSpace(rest[:colon])
			text = strings.TrimSpace(rest[colon+1:])
		}
		mentioned := replyTo != "" || strings.Contains(text, "@bot") || strings.Contains(text, "@机器人")
		msgID := fmt.Sprintf("cmsg-%d", a.inSeq.Add(1))
		if onInbound != nil {
			onInbound(InboundMessage{
				GroupID:          groupID,
				MessageID:        msgID,
				ReplyToMessageID: replyTo,
				SenderID:         sender,
				Text:             text,
				Mentioned:        mentioned,
			})
		}
	}
	return scanner.Err()
}

func (a *ConsoleAdapter) Send(_ context.Context, msg OutboundMessage) (string, error) {
	botID := fmt.Sprintf("bot-%d", a.btSeq.Add(1))
	a.mu.Lock()
	defer a.mu.Unlock()
	fmt.Fprintf(a.Out, "\n[BOT %s | group=%s]\n%s\n", botID, msg.GroupID, msg.Text)
	if msg.ReplyToMessageID != "" {
		fmt.Fprintf(a.Out, "(reply_to=%s)\n", msg.ReplyToMessageID)
	}
	return botID, nil
}

func (a *ConsoleAdapter) Close() error {
	return nil
}
