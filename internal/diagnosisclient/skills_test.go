package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstallTaskSkills(t *testing.T) {
	ws, err := NewTaskWorkspace(t.TempDir(), "runtime", "job", "issue", "run")
	if err != nil {
		t.Fatal(err)
	}
	skills := []model.DiagnosisSkill{{ID: "review", Name: "Review", Description: "Review logs", Content: "Read references/check.md", Files: map[string]string{"references/check.md": "unique fixture"}}}
	if err := InstallTaskSkills(ws, skills); err != nil {
		t.Fatal(err)
	}
	for _, root := range []string{".agents/skills", ".claude/skills", ".opencode/skills"} {
		b, err := os.ReadFile(filepath.Join(ws.WorkspaceDir, root, "review", "SKILL.md"))
		if err != nil || !strings.Contains(string(b), "name: review") || !strings.Contains(string(b), skills[0].Content) {
			t.Fatalf("missing skill: %s %v", b, err)
		}
		b, err = os.ReadFile(filepath.Join(ws.WorkspaceDir, root, "review", "references/check.md"))
		if err != nil || string(b) != "unique fixture" {
			t.Fatal("supporting file missing", err)
		}
	}
	for _, name := range []string{"../escape", "/absolute", "a/../../escape", "SKILL.md", "skill.md", "a\\escape", "NUL.txt", "a./test"} {
		skills[0].Files = map[string]string{name: "bad"}
		if InstallTaskSkills(ws, skills) == nil {
			t.Fatalf("unsafe path accepted: %s", name)
		}
	}
	skills[0].Files = map[string]string{"a": "file", "a/b": "child"}
	if InstallTaskSkills(ws, skills) == nil {
		t.Fatal("conflicting paths accepted")
	}
}

// Runs a real executor process in the task cwd and checks both discovery files
// and model-visible instructions, without invoking a paid external model.
func TestTaskSkillExecutorProcess(t *testing.T) {
	ws, err := NewTaskWorkspace(t.TempDir(), "runtime", "job", "issue", "run")
	if err != nil {
		t.Fatal(err)
	}
	skills := []model.DiagnosisSkill{{ID: "review", Name: "Review", Content: "SKILL_PROCESS_ACCEPTED", Files: map[string]string{"references/check.md": "reference marker"}}}
	if err := InstallTaskSkills(ws, skills); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	e := Executor{ID: "fixture", Kind: "command", Command: exe, Args: []string{"-test.run=^TestTaskSkillExecutorHelper$"}, Env: map[string]string{"SKILL_EXECUTOR_HELPER": "1"}}
	c := &Client{}
	task := diagnosis.Task{JobID: "job", Issue: model.DiagnosisIssue{ID: "issue"}, Run: model.DiagnosisRun{ID: "run"}}
	session, err := c.runSession(task, e, ws)
	if err != nil {
		t.Fatal(err)
	}
	out, err := session.complete(context.Background(), "SKILL_PROCESS_ACCEPTED", "verify skill loading")
	if err != nil || !strings.Contains(out, "skill-loaded") {
		t.Fatalf("executor failed to load skill: %q %v", out, err)
	}
}

func TestTaskSkillExecutorHelper(t *testing.T) {
	if os.Getenv("SKILL_EXECUTOR_HELPER") != "1" {
		return
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		os.Exit(2)
	}
	var req struct {
		System string `json:"system"`
	}
	if json.Unmarshal(input, &req) != nil || !strings.Contains(req.System, "SKILL_PROCESS_ACCEPTED") {
		os.Exit(3)
	}
	main, err := os.ReadFile(".agents/skills/review/SKILL.md")
	if err != nil || !strings.Contains(string(main), "SKILL_PROCESS_ACCEPTED") {
		os.Exit(4)
	}
	ref, err := os.ReadFile(".agents/skills/review/references/check.md")
	if err != nil || string(ref) != "reference marker" {
		os.Exit(5)
	}
	fmt.Print(`{"result":{"summary":"skill-loaded"}}`)
	os.Exit(0)
}
