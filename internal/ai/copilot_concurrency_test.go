package ai

import (
	"context"
	"dist-log-analyzer/internal/model"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCopilotSessionSnapshotsDoNotExposeMutableMemory(t *testing.T) {
	cm := NewCopilotManager()
	traces := []string{"original trace"}
	cm.AppendTurn("alice", "archive", "file.log", CopilotTurn{UserMessage: "private question", AssistantAnswer: "answer", ReActTraces: traces})
	sm := &model.TroubleshootingStateMachine{Version: 1, PendingActions: []string{"original action"}}
	cm.SetStateMachine("alice", "archive", "file.log", sm)
	traces[0] = "caller mutation"
	sm.PendingActions[0] = "caller mutation"
	turns := cm.GetFileTurns("alice", "archive", "file.log")
	if turns[0].ReActTraces[0] != "original trace" {
		t.Fatal("AppendTurn retained caller-owned slice")
	}
	snapshot := cm.GetOrCreateFileSession("alice", "archive", "file.log")
	snapshot.Messages[0].Content = "modified"
	snapshot.Turns[0].ReActTraces[0] = "modified"
	snapshot.StateMachine.PendingActions[0] = "modified"
	turns[0].ReActTraces[0] = "modified"
	state := cm.GetStateMachine("alice", "archive", "file.log")
	state.PendingActions[0] = "modified"
	fresh := cm.GetOrCreateFileSession("alice", "archive", "file.log")
	if fresh.Messages[0].Content != "private question" || fresh.Turns[0].ReActTraces[0] != "original trace" || fresh.StateMachine.PendingActions[0] != "original action" {
		t.Fatalf("snapshot mutated stored memory: %+v", fresh)
	}
	if len(cm.GetFileTurns("bob", "archive", "file.log")) != 0 {
		t.Fatal("another user sees private turns")
	}
}

func TestCopilotRejectsStaleStateMachineVersion(t *testing.T) {
	cm := NewCopilotManager()
	cm.SetStateMachine("alice", "archive", "", &model.TroubleshootingStateMachine{Version: 2, PendingActions: []string{"latest"}})
	cm.SetStateMachine("alice", "archive", "", &model.TroubleshootingStateMachine{Version: 1, PendingActions: []string{"stale"}})
	if got := cm.GetStateMachine("alice", "archive", ""); got.Version != 2 || got.PendingActions[0] != "latest" {
		t.Fatalf("out-of-order update replaced latest state: %+v", got)
	}
}

func TestCopilotConcurrentReadersWritersStayIsolated(t *testing.T) {
	cm := NewCopilotManager()
	var wg sync.WaitGroup
	for _, user := range []string{"alice", "bob"} {
		for worker := 0; worker < 4; worker++ {
			wg.Add(1)
			go func(user string, worker int) {
				defer wg.Done()
				for n := 0; n < 100; n++ {
					if worker == 0 {
						cm.AppendTurn(user, "archive", "file.log", CopilotTurn{UserMessage: user, AssistantAnswer: fmt.Sprint(n)})
					} else {
						_ = cm.GetHistoryForUser(user, "archive")
						_ = cm.GetStateMachine(user, "archive", "file.log")
						for _, turn := range cm.GetFileTurns(user, "archive", "file.log") {
							if turn.UserMessage != user {
								t.Errorf("mixed user %s: %+v", user, turn)
							}
						}
					}
				}
			}(user, worker)
		}
	}
	wg.Wait()
}

func TestCopilotDelayedWritesCannotRestoreClearedOrOlderMemory(t *testing.T) {
	cm := NewCopilotManager()
	old, _ := cm.captureSession("alice", "arc", "file")
	cm.ClearFileSession("alice", "arc", "file")
	current, _ := cm.captureSession("alice", "arc", "file")
	if cm.setSummaryIfCurrent(old, "alice", "arc", "file", "old private data") || cm.setStateIfCurrent(old, "alice", "arc", "file", &model.TroubleshootingStateMachine{Version: 5}) || cm.appendTurnIfCurrent(old, "alice", "arc", "file", CopilotTurn{UserMessage: "old"}) {
		t.Fatal("cleared request restored old memory")
	}
	if !cm.appendTurnIfCurrent(current, "alice", "arc", "file", CopilotTurn{TurnID: "new", UserMessage: "new"}) {
		t.Fatal("new generation rejected")
	}
	if cm.setSummaryIfCurrent(current, "alice", "arc", "file", "obsolete turn summary") {
		t.Fatal("older turn summary overwrote new turn")
	}
	if got := cm.GetFileTurns("alice", "arc", "file"); len(got) != 1 || got[0].UserMessage != "new" {
		t.Fatalf("stale turns restored: %+v", got)
	}
}
func TestCopilotConversationGateIsScopedAndCancelable(t *testing.T) {
	cm := NewCopilotManager()
	first, e := cm.acquireConversation(context.Background(), "alice", "arc", "file")
	if e != nil {
		t.Fatal(e)
	}
	other, e := cm.acquireConversation(context.Background(), "bob", "arc", "file")
	if e != nil {
		t.Fatal(e)
	}
	other()
	ctx, cancel := context.WithCancel(context.Background())
	started := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		close(started)
		release, e := cm.acquireConversation(ctx, "alice", "arc", "file")
		if release != nil {
			release()
		}
		finished <- e
	}()
	<-started
	cancel()
	if e := <-finished; e != context.Canceled {
		t.Fatalf("waiting conversation ignored cancellation: %v", e)
	}
	first()
	first() // Releasing twice must not deadlock or corrupt accounting.
	next, e := cm.acquireConversation(context.Background(), "alice", "arc", "file")
	if e != nil {
		t.Fatal(e)
	}
	next()
	cm.requestMu.Lock()
	defer cm.requestMu.Unlock()
	if len(cm.requests) != 0 {
		t.Fatalf("request gates leaked: %d", len(cm.requests))
	}
}

func proxyConversationService() *Service {
	cfg := model.AIConfig{Provider: model.AIProviderExecutionClient, RuntimeID: "runtime", ExecutorID: "model", ContextWindow: 32768, MaxTokens: 1024}
	s := &Service{cfg: cfg, copilot: NewCopilotManager(), executionProxy: &executionProxy{}}
	s.client = s.newClient(cfg)
	return s
}
func TestSingleFileCopilotClearDuringResponseCannotRestoreHistory(t *testing.T) {
	s := proxyConversationService()
	started := make(chan struct{})
	release := make(chan struct{})
	s.SetExecutionProxy(func(context.Context, model.AIConfig, model.ExecutionModelRequest) (string, TokenUsage, error) {
		close(started)
		<-release
		return "old answer", TokenUsage{}, nil
	})
	done := make(chan error, 1)
	go func() {
		done <- s.StreamSingleFileChat(context.Background(), "alice", model.SingleFileAIChatRequest{ArchiveID: "arc", FilePath: "file.log", Question: "question"}, func(string) error { return nil })
	}()
	<-started
	s.copilot.ClearFileSession("alice", "arc", "file.log")
	close(release)
	if e := <-done; e != nil {
		t.Fatal(e)
	}
	if turns := s.copilot.GetFileTurns("alice", "arc", "file.log"); len(turns) != 0 {
		t.Fatalf("cleared response restored history: %+v", turns)
	}
}
func TestSingleFileCopilotUsersRunConcurrentlyWithoutSharingReplies(t *testing.T) {
	s := proxyConversationService()
	started := make(chan string, 2)
	release := make(chan struct{})
	s.SetExecutionProxy(func(ctx context.Context, cfg model.AIConfig, req model.ExecutionModelRequest) (string, TokenUsage, error) {
		if strings.Contains(req.Prompt, "因果状态机") {
			return "{}", TokenUsage{}, nil
		}
		user := "bob"
		if strings.Contains(req.Prompt, "alice-question") {
			user = "alice"
		}
		started <- user
		select {
		case <-release:
		case <-ctx.Done():
			return "", TokenUsage{}, ctx.Err()
		}
		return user + "-answer", TokenUsage{}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var wg sync.WaitGroup
	for _, user := range []string{"alice", "bob"} {
		wg.Add(1)
		go func(user string) {
			defer wg.Done()
			e := s.StreamSingleFileChat(ctx, user, model.SingleFileAIChatRequest{ArchiveID: "arc", FilePath: "file.log", Question: user + "-question"}, func(string) error { return nil })
			if e != nil {
				t.Error(e)
			}
		}(user)
	}
	seen := map[string]bool{}
	for n := 0; n < 2; n++ {
		select {
		case user := <-started:
			seen[user] = true
		case <-ctx.Done():
			t.Fatal("different users were serialized behind another model request")
		}
	}
	close(release)
	wg.Wait()
	if !seen["alice"] || !seen["bob"] {
		t.Fatal("wrong model requests", seen)
	}
	for _, user := range []string{"alice", "bob"} {
		turns := s.copilot.GetFileTurns(user, "arc", "file.log")
		if len(turns) != 1 || turns[0].AssistantAnswer != user+"-answer" {
			t.Fatalf("mixed replies for %s: %+v", user, turns)
		}
	}
}
