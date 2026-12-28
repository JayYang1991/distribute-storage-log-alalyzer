package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// A bounded queue decouples SSE decoding from small HTTP batches. The first
// delta is immediate; subsequent small deltas wait at most one 25ms tick.
type modelChunkRelay struct {
	ctx       context.Context
	client    *Client
	requestID string
	chunks    chan string
	done      chan struct{}
	err       error // written before closing done, read only after done
	sequence  int
}

func newModelChunkRelay(ctx context.Context, c *Client, id string) *modelChunkRelay {
	relay := &modelChunkRelay{ctx: ctx, client: c, requestID: id, chunks: make(chan string, 16), done: make(chan struct{})}
	go relay.run()
	return relay
}

func (r *modelChunkRelay) Add(text string) error {
	if !utf8.ValidString(text) {
		return errors.New("invalid UTF-8 model delta")
	}
	for text != "" {
		end := len(text)
		if end > 4096 {
			end = 4096
			for !utf8.RuneStart(text[end]) {
				end--
			}
		}
		chunk := text[:end]
		text = text[end:]
		select {
		case r.chunks <- chunk:
		case <-r.ctx.Done():
			return r.ctx.Err()
		case <-r.done:
			return r.err
		}
	}
	return nil
}

func (r *modelChunkRelay) Finish() error {
	close(r.chunks)
	<-r.done
	return r.err
}

func (r *modelChunkRelay) run() {
	defer close(r.done)
	ticker := time.NewTicker(25 * time.Millisecond)
	defer ticker.Stop()
	pending := ""
	flush := func() error {
		if pending == "" {
			return nil
		}
		request := model.ExecutionModelChunk{RequestID: r.requestID, Sequence: r.sequence + 1, Delta: pending}
		if err := r.client.retryModelProxyCall(r.ctx, "model-chunk", request); err != nil {
			return err
		}
		r.sequence++
		pending = ""
		return nil
	}
	for {
		select {
		case <-r.ctx.Done():
			r.err = r.ctx.Err()
			return
		case chunk, ok := <-r.chunks:
			if !ok {
				r.err = flush()
				return
			}
			pending += chunk
			if r.sequence == 0 || len(pending) >= 4096 {
				if err := flush(); err != nil {
					r.err = err
					return
				}
			}
		case <-ticker.C:
			if err := flush(); err != nil {
				r.err = err
				return
			}
		}
	}
}

func (c *Client) retryModelProxyCall(ctx context.Context, op string, body interface{}) error {
	var err error
	for attempt := 0; attempt < 3; attempt++ {
		err = c.call(ctx, op, body, nil)
		if err == nil {
			return nil
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if attempt == 2 {
			break
		}
		timer := time.NewTimer(time.Duration(attempt+1) * 50 * time.Millisecond)
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		}
	}
	return err
}

// modelStreamSender sends SSE deltas immediately over a single persistent
// NDJSON POST /api/diagnosis/client/model-stream connection (zero 25ms batching,
// zero per-chunk HTTP RTT). If an older Manager replies 404/405, callers can
// fall back transparently to model-chunk + model-complete.
type modelStreamSender struct {
	ctx       context.Context
	client    *Client
	requestID string
	pw        *io.PipeWriter
	mu        sync.Mutex
	closed    bool
	sentAny   bool
	done      chan struct{}
	status    int
	httpErr   error
}

type modelStreamFrame struct {
	RequestID string        `json:"request_id"`
	Delta     string        `json:"delta,omitempty"`
	Done      bool          `json:"done,omitempty"`
	Text      string        `json:"text,omitempty"`
	Error     string        `json:"error,omitempty"`
	Usage     ai.TokenUsage `json:"usage,omitempty"`
}

func newModelStreamSender(ctx context.Context, c *Client, requestID string) *modelStreamSender {
	pr, pw := io.Pipe()
	s := &modelStreamSender{
		ctx:       ctx,
		client:    c,
		requestID: requestID,
		pw:        pw,
		done:      make(chan struct{}),
	}
	go s.runHTTP(pr)
	return s
}

func (s *modelStreamSender) runHTTP(pr *io.PipeReader) {
	defer close(s.done)
	defer pr.Close()
	endpoint := strings.TrimRight(s.client.ManagerURL, "/") + "/api/diagnosis/client/model-stream"
	req, err := http.NewRequestWithContext(s.ctx, http.MethodPost, endpoint, pr)
	if err != nil {
		s.httpErr = err
		return
	}
	req.Header.Set("Authorization", "Bearer "+s.client.Token)
	req.Header.Set("Content-Type", "application/x-ndjson")
	if s.client.TargetManagerURL != "" {
		req.Header.Set("X-Target-Manager", s.client.TargetManagerURL)
	}
	if s.client.RelayIP != "" {
		req.Header.Set("X-Relay-Client", s.client.RelayIP)
	}
	if s.client.clientID != "" {
		req.Header.Set("X-Client-ID", s.client.clientID)
	}
	hc := *s.client.httpClient()
	hc.Timeout = 0
	resp, err := hc.Do(req)
	if err != nil {
		s.httpErr = err
		return
	}
	defer resp.Body.Close()
	s.status = resp.StatusCode
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		s.httpErr = fmt.Errorf("model-stream HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
}

func (s *modelStreamSender) Add(text string) error {
	if text == "" {
		return nil
	}
	if !utf8.ValidString(text) {
		return errors.New("invalid UTF-8 model delta")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("model stream already closed")
	}
	for text != "" {
		end := len(text)
		if end > 32768 {
			end = 32768
			for !utf8.RuneStart(text[end]) {
				end--
			}
		}
		chunk := text[:end]
		text = text[end:]
		frame := modelStreamFrame{RequestID: s.requestID, Delta: chunk}
		data, err := json.Marshal(frame)
		if err != nil {
			return err
		}
		data = append(data, '\n')
		if _, err := s.pw.Write(data); err != nil {
			<-s.done
			if s.status == http.StatusNotFound || s.status == http.StatusMethodNotAllowed {
				return nil
			}
			if s.httpErr != nil {
				return s.httpErr
			}
			return err
		}
		s.sentAny = true
	}
	return nil
}

// Finish writes the terminal frame and waits for Manager confirmation.
// Returns unsupported=true when Manager returned 404/405 (older Manager).
func (s *modelStreamSender) Finish(usage ai.TokenUsage, errMsg string) (unsupported bool, err error) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		<-s.done
		return s.status == http.StatusNotFound || s.status == http.StatusMethodNotAllowed, s.httpErr
	}
	s.closed = true
	frame := modelStreamFrame{
		RequestID: s.requestID,
		Done:      true,
		Usage:     usage,
		Error:     errMsg,
	}
	data, mErr := json.Marshal(frame)
	if mErr == nil {
		data = append(data, '\n')
		_, _ = s.pw.Write(data)
	}
	_ = s.pw.Close()
	s.mu.Unlock()
	<-s.done
	if s.status == http.StatusNotFound || s.status == http.StatusMethodNotAllowed {
		return true, nil
	}
	return false, s.httpErr
}

// Abort closes the pipe without sending a terminal frame (used when falling back).
func (s *modelStreamSender) Abort() {
	s.mu.Lock()
	if !s.closed {
		s.closed = true
		_ = s.pw.CloseWithError(errors.New("aborted"))
	}
	s.mu.Unlock()
	<-s.done
}
