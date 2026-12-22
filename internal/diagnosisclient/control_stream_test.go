package diagnosisclient

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestControlStreamWakeAndInstantCancel(t *testing.T) {
	var streamReady atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/diagnosis/client/control-stream" {
			http.NotFound(w, r)
			return
		}
		flusher, _ := w.(http.Flusher)
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(": connected\n\n"))
		flusher.Flush()
		streamReady.Store(true)
		_, _ = w.Write([]byte("event: task.available\ndata: {\"type\":\"task.available\"}\n\n"))
		_, _ = w.Write([]byte("event: run.cancel\ndata: {\"type\":\"run.cancel\",\"run_id\":\"run-abc\",\"reason\":\"early_stop\"}\n\n"))
		flusher.Flush()
		<-r.Context().Done()
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	c := &Client{ManagerURL: srv.URL, Token: "tok", clientID: "rt-1"}
	runCtx, runCancel := context.WithCancel(context.Background())
	defer runCancel()
	c.registerRunCancel("run-abc", runCancel)
	defer c.unregisterRunCancel("run-abc")

	wakeCh := make(chan struct{}, 1)
	go c.startControlStream(ctx, wakeCh)

	select {
	case <-wakeCh:
	case <-time.After(3 * time.Second):
		t.Fatalf("expected task.available wakeup from SSE control stream")
	}
	select {
	case <-runCtx.Done():
	case <-time.After(3 * time.Second):
		t.Fatalf("expected run.cancel to immediately cancel active run context")
	}
}
