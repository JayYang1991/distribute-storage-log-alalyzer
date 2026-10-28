package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/model"
	"errors"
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
