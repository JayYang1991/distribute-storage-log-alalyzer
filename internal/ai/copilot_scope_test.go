package ai

import (
	"strings"
	"testing"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestCopilotScopePersistenceAndReset(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	legacy := NewCopilotManager()
	legacy.AttachStore(st)
	legacy.AppendTurn("alice", "A", "", CopilotTurn{UserMessage: "legacy mixed content", AssistantAnswer: "legacy"})
	svc, err := NewService(st, model.AIConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if len(svc.GetCopilotHistoryForUser("alice", "A")) != 0 || len(svc.GetArchiveCopilotHistoryForUser("alice", "A")) != 0 {
		t.Fatal("mixed legacy history entered an isolated scope")
	}
	for _, scope := range []string{"diagnosis", "archive"} {
		cm := svc.copilot
		if scope == "archive" {
			cm = svc.archiveCopilot
		}
		for _, archive := range []string{"A", "B"} {
			for _, user := range []string{"alice", "bob"} {
				marker := scope + "/" + archive + "/" + user
				cm.AppendTurn(user, archive, "", CopilotTurn{UserMessage: marker, AssistantAnswer: marker})
			}
		}
		if cm.SessionKey("a:b", "c") == cm.SessionKey("a", "b:c") {
			t.Fatal("session key delimiter collision")
		}
	}
	// New memory managers read from storage, as after a service restart.
	svc, err = NewService(st, model.AIConfig{})
	if err != nil {
		t.Fatal(err)
	}
	for _, scope := range []string{"diagnosis", "archive"} {
		for _, archive := range []string{"A", "B"} {
			for _, user := range []string{"alice", "bob"} {
				history := svc.GetCopilotHistoryForUser(user, archive)
				if scope == "archive" {
					history = svc.GetArchiveCopilotHistoryForUser(user, archive)
				}
				marker := scope + "/" + archive + "/" + user
				if len(history) != 2 || history[0].Content != marker {
					t.Fatalf("history crossed scope: %s %+v", marker, history)
				}
			}
		}
	}
	svc.ClearArchiveCopilotHistoryForUser("alice", "A")
	if len(svc.GetArchiveCopilotHistoryForUser("alice", "A")) != 0 || len(svc.GetCopilotHistoryForUser("alice", "A")) != 2 || len(svc.GetArchiveCopilotHistoryForUser("alice", "B")) != 2 {
		t.Fatal("archive reset crossed scope or archive")
	}
	svc.ClearCopilotHistoryForUser("alice", "B")
	if len(svc.GetArchiveCopilotHistoryForUser("alice", "B")) != 2 {
		t.Fatal("diagnosis reset erased archive history")
	}
	preserved, err := st.GetCopilotSession(legacy.SessionKey("alice", "A"))
	if err != nil || !strings.Contains(preserved.Messages[0].Content, "legacy mixed") {
		t.Fatal("legacy history was destroyed")
	}
}
