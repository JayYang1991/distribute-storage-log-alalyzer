package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestChatBridgeCLIConsoleMode(t *testing.T) {
	var mu sync.Mutex
	var seenSender, seenText string

	mgr := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/chat/v1/inbound":
			var req map[string]interface{}
			_ = json.NewDecoder(r.Body).Decode(&req)
			mu.Lock()
			seenSender, _ = req["sender_id"].(string)
			seenText, _ = req["text"].(string)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true,"action":"quick_query","reply_text":"health ok"}`))
		case "/api/chat/v1/outbound/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			<-r.Context().Done()
		default:
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer mgr.Close()

	in := strings.NewReader("alice: @bot /health\nexit\n")
	var out bytes.Buffer
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	err := runChatBridgeWithIO(ctx, []string{
		"--manager-url", mgr.URL,
		"--gateway-secret", "cli-sec",
		"--adapter-mode", "console",
		"--channel", "console-test",
	}, in, &out)
	if err != nil {
		t.Fatalf("runChatBridgeWithIO failed: %v", err)
	}

	mu.Lock()
	defer mu.Unlock()
	if seenSender != "alice" || seenText != "@bot /health" {
		t.Fatalf("unexpected inbound forwarded from console mode: sender=%q text=%q", seenSender, seenText)
	}
	if !strings.Contains(out.String(), "health ok") {
		t.Fatalf("expected bot reply in console output, got:\n%s", out.String())
	}
}

func TestChatBridgeCLIMissingWSConfigRejected(t *testing.T) {
	err := runChatBridgeWithIO(context.Background(), []string{
		"--manager-url", "http://127.0.0.1:8080",
		"--gateway-secret", "cli-sec",
		"--adapter-mode", "ws-json",
	}, strings.NewReader(""), &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "ws_json") {
		t.Fatalf("expected ws_json config error, got %v", err)
	}
}
