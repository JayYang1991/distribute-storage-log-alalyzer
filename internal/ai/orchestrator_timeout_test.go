package ai

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

type copilotTimeoutTransport struct {
	contexts chan context.Context
}

func (tr copilotTimeoutTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if !strings.HasSuffix(req.URL.Path, "/chat/completions") {
		return &http.Response{StatusCode: 404, Body: io.NopCloser(strings.NewReader("{}")), Header: make(http.Header)}, nil
	}
	tr.contexts <- req.Context()
	<-req.Context().Done()
	return nil, req.Context().Err()
}

func TestCopilotRunConfiguredTimeout(t *testing.T) {
	for _, tc := range []struct {
		name                 string
		global, user, parent int
		want                 time.Duration
	}{
		{"global", 600, 0, 0, 600 * time.Second},
		{"user_override", 120, 600, 0, 600 * time.Second},
		{"short_user_override", 600, 30, 0, 30 * time.Second},
		{"default", 0, 0, 0, 600 * time.Second},
		{"parent_deadline", 600, 0, 10, 10 * time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := config.DefaultConfig()
			cfg.DataDir = t.TempDir()
			st, err := store.NewStore(cfg)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			if err := st.SaveArchive(&model.LogArchive{ID: "arc", Status: "ready"}); err != nil {
				t.Fatal(err)
			}
			if err := st.SaveUser(&model.User{Username: "alice", Role: model.RoleAdmin, Status: "active"}); err != nil {
				t.Fatal(err)
			}
			aiCfg := model.AIConfig{BaseURL: "http://model.invalid", TimeoutSec: tc.global}
			client := NewClient(aiCfg)
			svc := &Service{store: st, cfg: aiCfg, client: client}
			if tc.user > 0 {
				aiCfg.TimeoutSec = tc.user
				if err := st.SaveUserAIConfig("alice", &aiCfg); err != nil {
					t.Fatal(err)
				}
				client = NewClient(aiCfg)
				svc.userClients.Store("alice", client)
			}
			contexts := make(chan context.Context, 1)
			client.httpClient.Transport = copilotTimeoutTransport{contexts: contexts}
			co := NewCopilotOrchestrator(st, svc)
			defer func() {
				until := time.Now().Add(5 * time.Second)
				for time.Now().Before(until) {
					co.mu.Lock()
					active := len(co.activeSessions)
					co.mu.Unlock()
					if active == 0 {
						return
					}
					time.Sleep(time.Millisecond)
				}
				t.Error("pipeline did not release session after cancellation")
			}()
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.parent > 0 {
				var deadlineCancel context.CancelFunc
				parent, deadlineCancel = context.WithTimeout(parent, time.Duration(tc.parent)*time.Second)
				defer deadlineCancel()
			}
			started := time.Now()
			run, err := co.CreateAndStartRun(parent, "alice", model.CopilotRunRequest{ArchiveID: "arc", Message: "diagnose"})
			if err != nil {
				t.Fatal(err)
			}
			defer run.CancelFunc()
			var requestCtx context.Context
			select {
			case requestCtx = <-contexts:
			case <-time.After(5 * time.Second):
				t.Fatal("model request did not start")
			}
			deadline, ok := requestCtx.Deadline()
			if !ok || deadline.Before(started.Add(tc.want-time.Second)) || deadline.After(time.Now().Add(tc.want)) {
				t.Errorf("model deadline = %v, want budget %v", deadline, tc.want)
			}
			// Both explicit cancellation and server shutdown must still cancel the model request.
			if tc.parent > 0 {
				cancel()
			} else {
				co.CancelRun(run.RunID)
			}
			select {
			case <-requestCtx.Done():
			case <-time.After(time.Second):
				t.Fatal("cancellation did not reach model")
			}
		})
	}
}
