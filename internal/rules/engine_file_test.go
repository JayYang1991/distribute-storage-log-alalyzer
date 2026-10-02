package rules

import (
	"os"
	"path/filepath"
	"testing"
)

func TestACAutomaton_MatchOneLine(t *testing.T) {
	keywords := [][]byte{[]byte("error"), []byte("timeout"), []byte("fatal")}
	ruleIndices := []int{0, 1, 2}
	ac := NewACAutomaton(keywords, ruleIndices)

	line := []byte("2026-10-01 12:00:00 [error] disk timeout fatal condition")
	hitSet := make([]bool, 3)
	matched := ac.MatchOneLine(line, hitSet)

	if len(matched) != 3 {
		t.Errorf("expected 3 matches from MatchOneLine, got %d", len(matched))
	}

	// Nil automaton or empty line
	var nilAC *ACAutomaton
	if nilAC.MatchOneLine(line, hitSet) != nil {
		t.Error("nil AC should return nil")
	}
	if ac.MatchOneLine(nil, hitSet) != nil {
		t.Error("nil line should return nil")
	}
}

func TestEngine_DiagnoseFile(t *testing.T) {
	tmpDir := t.TempDir()
	logFile := filepath.Join(tmpDir, "syslog.log")
	content := "2026-10-01 10:00:00 [ERROR] blk_update_request: I/O error on dev sda\n" +
		"2026-10-01 10:00:05 [WARN] Remounting filesystem read-only on /data\n"
	if err := os.WriteFile(logFile, []byte(content), 0644); err != nil {
		t.Fatalf("failed to write test log file: %v", err)
	}

	engine := NewEngine(DefaultPresets())

	// 1. DiagnoseFile (defaults to Generic)
	events, _, _, err := engine.DiagnoseFile("arc_01", "syslog.log", logFile, 100)
	if err != nil {
		t.Fatalf("DiagnoseFile failed: %v", err)
	}
	if len(events) == 0 {
		t.Errorf("expected events from DiagnoseFile, got 0")
	}

	// 2. DiagnoseFileWithCategory
	eventsGeneric, _, _, err := engine.DiagnoseFileWithCategory("arc_01", "syslog.log", logFile, 100, "Generic")
	if err != nil {
		t.Fatalf("DiagnoseFileWithCategory failed: %v", err)
	}
	if len(eventsGeneric) == 0 {
		t.Errorf("expected events from DiagnoseFileWithCategory, got 0")
	}

	// Empty engine has no compiled rules -> returns nil events
	emptyEngine := NewEngine(nil)
	emptyEvents, _, _, err := emptyEngine.DiagnoseFile("arc_01", "syslog.log", logFile, 100)
	if err != nil {
		t.Fatalf("expected no error for empty engine, got: %v", err)
	}
	if len(emptyEvents) != 0 {
		t.Errorf("expected 0 events for empty engine, got %d", len(emptyEvents))
	}
}
