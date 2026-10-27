package ai

import (
	"context"
	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"testing"
	"time"
)

func TestCopilotCustomSessionIDsCannotBlockAnotherUserOrArchive(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	st, e := store.NewStore(cfg)
	if e != nil {
		t.Fatal(e)
	}
	defer st.Close()
	for _, id := range []string{"arc-a", "arc-b"} {
		if e = st.SaveArchive(&model.LogArchive{ID: id, Status: "ready"}); e != nil {
			t.Fatal(e)
		}
	}
	for _, user := range []string{"alice", "bob"} {
		if e = st.SaveUser(&model.User{ID: user, Username: user, Role: model.RoleAdmin, Status: "active"}); e != nil {
			t.Fatal(e)
		}
	}
	s := proxyConversationService()
	s.store = st
	s.SetExecutionProxy(func(ctx context.Context, _ model.AIConfig, _ model.ExecutionModelRequest) (string, TokenUsage, error) {
		<-ctx.Done()
		return "", TokenUsage{}, ctx.Err()
	})
	co := NewCopilotOrchestrator(st, s)
	parent, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var runs []*ActiveRun
	defer func() {
		for _, run := range runs {
			co.CancelRun(run.RunID)
		}
		until := time.Now().Add(3 * time.Second)
		for time.Now().Before(until) {
			co.mu.RLock()
			n := len(co.activeSessions)
			co.mu.RUnlock()
			if n == 0 {
				return
			}
			time.Sleep(time.Millisecond)
		}
		t.Error("conversation slots leaked after cancellation")
	}()
	for _, item := range []struct{ user, archive string }{{"alice", "arc-a"}, {"bob", "arc-a"}, {"alice", "arc-b"}} {
		run, _, e := co.CreateAndStartRunWithOptions(parent, item.user, model.CopilotRunRequest{SessionID: "shared-client-id", ArchiveID: item.archive, Message: "diagnose"}, "")
		if e != nil {
			t.Fatalf("%s/%s blocked by another conversation: %v", item.user, item.archive, e)
		}
		runs = append(runs, run)
	}
	if _, _, e := co.CreateAndStartRunWithOptions(parent, "alice", model.CopilotRunRequest{SessionID: "shared-client-id", ArchiveID: "arc-a", Message: "another request"}, ""); e != ErrSessionBusy {
		t.Fatalf("same conversation lost exclusivity: %v", e)
	}
}

func TestCopilotSessionContextIsScopedAndDetached(t *testing.T) {
	co := NewCopilotOrchestrator(nil, nil)
	co.UpdateSessionContextForUser("alice", "shared", model.CopilotClientContext{ActiveFile: "alice-private.log"})
	co.UpdateSessionContextForUser("bob", "shared", model.CopilotClientContext{ActiveFile: "bob-private.log"})
	result := co.GetSessionContextForUser("alice", "shared")
	result.ActiveFile = "caller mutation"
	if co.GetSessionContextForUser("alice", "shared").ActiveFile != "alice-private.log" || co.GetSessionContextForUser("bob", "shared").ActiveFile != "bob-private.log" {
		t.Fatal("session context leaked across users or a caller mutation")
	}
}
