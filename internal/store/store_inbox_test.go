package store

import (
	"fmt"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func TestStoreInboxCRUDFiltersAndPrefs(t *testing.T) {
	cfg := &config.Config{DataDir: t.TempDir()}
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"
	s, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore: %v", err)
	}
	defer s.Close()

	now := time.Now().UTC()
	items := []model.InboxItem{
		{ID: "i1", Recipient: "alice", Kind: "task_done", Severity: "success", Title: "Done 1", CreatedAt: now.Add(-3 * time.Minute)},
		{ID: "i2", Recipient: "alice", Kind: "task_blocked", Severity: "warning", Title: "Blocked 1", CreatedAt: now.Add(-2 * time.Minute)},
		{ID: "i3", Recipient: "alice", Kind: "mention", Severity: "info", Title: "Mention 1", CreatedAt: now.Add(-1 * time.Minute)},
		{ID: "b1", Recipient: "bob", Kind: "task_failed", Severity: "danger", Title: "Bob Fail", CreatedAt: now},
	}
	for _, it := range items {
		if err := s.AddInboxItem(it); err != nil {
			t.Fatalf("AddInboxItem: %v", err)
		}
	}

	unread, attention, err := s.GetInboxSummary("alice")
	if err != nil || unread != 3 || attention != 2 {
		t.Fatalf("alice summary: unread=%d attention=%d err=%v", unread, attention, err)
	}

	attList, _ := s.ListInboxItems("alice", "attention", 50)
	if len(attList) != 2 || attList[0].ID != "i3" {
		t.Fatalf("unexpected attention list: %+v", attList)
	}

	if err := s.MarkInboxRead("alice", "i3", true); err != nil {
		t.Fatalf("MarkInboxRead: %v", err)
	}
	if unread, attention, _ = s.GetInboxSummary("alice"); unread != 2 || attention != 1 {
		t.Fatalf("after read i3: unread=%d attention=%d", unread, attention)
	}

	if err := s.ArchiveInboxItem("alice", "i2", true); err != nil {
		t.Fatalf("ArchiveInboxItem: %v", err)
	}
	arch, _ := s.ListInboxItems("alice", "archived", 50)
	if len(arch) != 1 || arch[0].ID != "i2" {
		t.Fatalf("unexpected archived list: %+v", arch)
	}

	if err := s.MarkAllInboxRead("alice"); err != nil {
		t.Fatalf("MarkAllInboxRead: %v", err)
	}
	if unread, _, _ = s.GetInboxSummary("alice"); unread != 0 {
		t.Fatalf("expected 0 unread after mark all, got %d", unread)
	}

	// Ensure recipient isolation (alice cannot delete bob's item).
	if err := s.DeleteInboxItem("alice", "b1"); err != ErrInboxNotFound {
		t.Fatalf("expected ErrInboxNotFound for cross-user delete, got %v", err)
	}

	// Preferences roundtrip.
	prefs := model.InboxPreferences{Username: "alice", IncludeStageHandoffs: true}
	if err := s.SaveInboxPreferences(prefs); err != nil {
		t.Fatalf("SaveInboxPreferences: %v", err)
	}
	gotPrefs, err := s.GetInboxPreferences("alice")
	if err != nil || !gotPrefs.IncludeStageHandoffs {
		t.Fatalf("GetInboxPreferences: %+v err=%v", gotPrefs, err)
	}

	// Cap pruning test (>500 items keeps unread over read).
	for i := 0; i < 510; i++ {
		_ = s.AddInboxItem(model.InboxItem{
			ID:        fmt.Sprintf("cap-%03d", i),
			Recipient: "capuser",
			Kind:      "task_done",
			Title:     "msg",
			Read:      i < 20,
			CreatedAt: now.Add(time.Duration(i) * time.Second),
		})
	}
	capItems, _ := s.ListInboxItems("capuser", "all", 600)
	if len(capItems) != maxInboxItemsPerUser {
		t.Fatalf("expected %d items after pruning, got %d", maxInboxItemsPerUser, len(capItems))
	}
}
