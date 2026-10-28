package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestModelChunkRelayRetriesSameSequenceAndFlushesSmallDeltas(t *testing.T) {
	frames := make(chan model.ExecutionModelChunk, 16)
	requests := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer token" {
			t.Error("missing auth")
		}
		var frame model.ExecutionModelChunk
		if err := json.NewDecoder(r.Body).Decode(&frame); err != nil {
			t.Error(err)
		}
		frames <- frame
		requests++
		if requests == 1 {
			http.Error(w, "ambiguous failure", 503)
			return
		}
		fmt.Fprint(w, `{"ok":true}`)
	}))
	defer server.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	relay := newModelChunkRelay(ctx, &Client{ManagerURL: server.URL, Token: "token"}, "req")
	if err := relay.Add("你"); err != nil {
		t.Fatal(err)
	}
	first, second := <-frames, <-frames
	if first.Sequence != 1 || second.Sequence != 1 || first.Delta != second.Delta {
		t.Fatal("retry changed delta identity")
	}
	// No new tokens or Finish call should be needed to flush this small delta.
	if err := relay.Add("好"); err != nil {
		t.Fatal(err)
	}
	select {
	case frame := <-frames:
		if frame.Sequence != 2 || frame.Delta != "好" {
			t.Fatal("wrong batch", frame)
		}
	case <-ctx.Done():
		t.Fatal("small delta never flushed")
	}
	large := strings.Repeat("汉", 3000)
	if err := relay.Add(large); err != nil {
		t.Fatal(err)
	}
	if err := relay.Finish(); err != nil {
		t.Fatal(err)
	}
	joined := ""
	for len(frames) > 0 {
		joined += (<-frames).Delta
	}
	if joined != large {
		t.Fatal("UTF-8 batch slicing changed content")
	}
}
