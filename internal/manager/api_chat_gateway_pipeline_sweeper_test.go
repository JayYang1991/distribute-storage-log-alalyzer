package manager

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"
)

func TestChatPipelineSweeperStopsOnCancelAndIsWiredInServerStart(t *testing.T) {
	srv := &Server{}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		srv.startChatPipelineSweeper(ctx)
	}()
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("startChatPipelineSweeper did not exit on canceled context")
	}

	// Ensure nil context returns immediately without panic.
	srv.startChatPipelineSweeper(nil)

	// Guard against accidentally dropping the sweeper launch from Server.Start.
	src, err := os.ReadFile("server.go")
	if err != nil {
		t.Fatalf("read server.go: %v", err)
	}
	if !strings.Contains(string(src), "startChatPipelineSweeper(ctx)") {
		t.Fatal("server.go must launch startChatPipelineSweeper(ctx)")
	}
}
