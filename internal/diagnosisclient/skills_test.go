package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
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

func TestInstallTaskSkillsForExecutorRoots(t *testing.T) {
	skills := []model.DiagnosisSkill{{
		ID:          "review",
		Name:        "Review",
		Description: "Review logs",
		Content:     "Read references/check.md",
		Files:       map[string]string{"references/check.md": "unique fixture"},
	}}
	allRoots := []string{".agents/skills", ".claude/skills", ".opencode/skills", ".gemini/skills", ".cursor/skills"}

	cases := []struct {
		kind     string
		wantRoot string
		wantDirs []string
		wantLog  string
	}{
		{kind: "codex", wantRoot: ".agents/skills", wantDirs: []string{".agents/skills"}},
		{kind: "claude", wantRoot: ".claude/skills", wantDirs: []string{".claude/skills"}},
		{kind: "opencode", wantRoot: ".opencode/skills", wantDirs: []string{".opencode/skills"}},
		{kind: "gemini", wantRoot: ".gemini/skills", wantDirs: []string{".gemini/skills"}},
		{kind: "cursor", wantRoot: ".cursor/skills", wantDirs: []string{".cursor/skills"}},
		{kind: "command", wantRoot: ".agents/skills", wantDirs: allRoots},
		{kind: "api", wantRoot: "", wantDirs: nil, wantLog: "跳过本地技能目录落盘"},
		{kind: "agy", wantRoot: "", wantDirs: nil, wantLog: "跳过本地技能目录落盘"},
	}

	for _, tc := range cases {
		t.Run(tc.kind, func(t *testing.T) {
			ws, err := NewTaskWorkspace(t.TempDir(), "runtime", "job", "issue", "run")
			if err != nil {
				t.Fatal(err)
			}
			var logs strings.Builder
			gotRoot, err := InstallTaskSkillsForExecutor(ws, tc.kind, skills, func(msg string) {
				logs.WriteString(msg)
			})
			if err != nil {
				t.Fatalf("InstallTaskSkillsForExecutor(%q) error: %v", tc.kind, err)
			}
			if gotRoot != tc.wantRoot {
				t.Fatalf("got root %q, want %q", gotRoot, tc.wantRoot)
			}
			wantSet := map[string]bool{}
			for _, d := range tc.wantDirs {
				wantSet[d] = true
			}
			for _, root := range allRoots {
				skillMD := filepath.Join(ws.WorkspaceDir, filepath.FromSlash(root), "review", "SKILL.md")
				_, statErr := os.Stat(skillMD)
				if wantSet[root] && statErr != nil {
					t.Fatalf("expected %s to exist for kind=%q, got %v", skillMD, tc.kind, statErr)
				}
				if !wantSet[root] && !os.IsNotExist(statErr) {
					t.Fatalf("expected %s NOT to exist for kind=%q, got %v", skillMD, tc.kind, statErr)
				}
			}
			if tc.wantLog != "" && !strings.Contains(logs.String(), tc.wantLog) {
				t.Fatalf("expected log %q, got:\n%s", tc.wantLog, logs.String())
			}
			if !strings.Contains(logs.String(), "Review") || !strings.Contains(logs.String(), "review") {
				t.Fatalf("expected skill name/ID in logs, got:\n%s", logs.String())
			}
		})
	}
}

func TestInstallTaskSkillsFrontmatterAndPermissions(t *testing.T) {
	ws, err := NewTaskWorkspace(t.TempDir(), "runtime", "job", "issue", "run")
	if err != nil {
		t.Fatal(err)
	}
	skills := []model.DiagnosisSkill{{
		ID:          "review",
		Name:        "Review",
		Description: "Line 1\nLine \"2\"\\ok",
		Content:     "\xef\xbb\xbf---\r\nname: old-name\r\ndescription: stale\r\n---\r\n\r\n# Body\nUse scripts/run.sh",
		Files: map[string]string{
			"scripts/run.sh":     "echo ok",
			"tools/check.py":     "#!/usr/bin/env python3\nprint(1)",
			"references/note.md": "plain text",
		},
	}}
	if _, err := InstallTaskSkillsForExecutor(ws, "claude", skills); err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(ws.WorkspaceDir, ".claude", "skills", "review")
	raw, err := os.ReadFile(filepath.Join(skillDir, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Count(text, "---") != 2 {
		t.Fatalf("expected single YAML frontmatter block, got:\n%s", text)
	}
	if strings.Contains(text, "old-name") || strings.Contains(text, "stale") {
		t.Fatalf("old frontmatter was not stripped:\n%s", text)
	}
	if !strings.Contains(text, `description: "Line 1 Line \"2\"\\ok"`) {
		t.Fatalf("expected sanitized single-line JSON/YAML description, got:\n%s", text)
	}
	if !strings.Contains(text, "# Body\nUse scripts/run.sh") {
		t.Fatalf("missing body:\n%s", text)
	}
	if runtime.GOOS != "windows" {
		for _, execRel := range []string{"scripts/run.sh", "tools/check.py"} {
			info, err := os.Stat(filepath.Join(skillDir, filepath.FromSlash(execRel)))
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm()&0100 == 0 {
				t.Fatalf("expected %s to have owner execute bit, got mode %o", execRel, info.Mode().Perm())
			}
		}
		noteInfo, err := os.Stat(filepath.Join(skillDir, "references", "note.md"))
		if err != nil {
			t.Fatal(err)
		}
		if noteInfo.Mode().Perm()&0111 != 0 {
			t.Fatalf("expected reference doc not to have execute bits, got mode %o", noteInfo.Mode().Perm())
		}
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

func TestTaskSkillCommandExecuteWiring(t *testing.T) {
	var completedSummary string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/complete") {
			body, _ := io.ReadAll(r.Body)
			var payload struct {
				Result model.DiagnosisFinding `json:"result"`
			}
			_ = json.Unmarshal(body, &payload)
			completedSummary = payload.Result.Summary
		}
		w.WriteHeader(http.StatusOK)
		fmt.Fprint(w, `{"ok":true,"terminal":true}`)
	}))
	defer srv.Close()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	c := &Client{
		ManagerURL: srv.URL,
		Token:      "test-token",
		WorkDir:    t.TempDir(),
		Executors: []Executor{{
			ID:      "fixture-cmd",
			Kind:    "command",
			Command: exe,
			Args:    []string{"-test.run=^TestTaskSkillCommandExecHelper$"},
			Env:     map[string]string{"SKILL_CMD_EXEC_HELPER": "1"},
		}},
	}
	task := diagnosis.Task{
		JobID: "job-skill-wire",
		Issue: model.DiagnosisIssue{ID: "issue-1", Kind: "squad_member", Title: "Check skill wiring"},
		Run:   model.DiagnosisRun{ID: "run-1", RuntimeID: "rt-1", Deadline: time.Now().Add(2 * time.Hour)},
		Agent: model.DiagnosisAgent{ID: "storage", Name: "Storage", Executor: "remote", ExecutorID: "fixture-cmd", Instructions: "diagnose"},
		Skills: []model.DiagnosisSkill{{
			ID:          "review",
			Name:        "Review",
			Description: "Review logs",
			Content:     "Follow references/check.md",
			Files:       map[string]string{"references/check.md": "UNIQUE_REF_CONTENT"},
		}},
	}
	c.execute(context.Background(), task)
	if completedSummary != "env-and-readme-verified" {
		t.Fatalf("expected command executor helper to complete with verified summary, got %q", completedSummary)
	}
}

func TestTaskSkillCommandExecHelper(t *testing.T) {
	if os.Getenv("SKILL_CMD_EXEC_HELPER") != "1" {
		return
	}
	input, err := io.ReadAll(os.Stdin)
	if err != nil {
		os.Exit(2)
	}
	var req struct {
		System string `json:"system"`
		Prompt string `json:"prompt"`
	}
	if json.Unmarshal(input, &req) != nil {
		os.Exit(3)
	}
	if !strings.Contains(req.System, ".agents/skills/review/") || !strings.Contains(req.System, "$TASK_SKILLS/review/") || !strings.Contains(req.System, ".agents/skills/review/references/check.md") {
		os.Exit(4)
	}
	if strings.Contains(req.Prompt, "UNIQUE_REF_CONTENT") {
		os.Exit(5)
	}
	taskSkills := os.Getenv("TASK_SKILLS")
	if taskSkills == "" {
		os.Exit(6)
	}
	ref, err := os.ReadFile(filepath.Join(taskSkills, "review", "references", "check.md"))
	if err != nil || string(ref) != "UNIQUE_REF_CONTENT" {
		os.Exit(7)
	}
	readme, err := os.ReadFile("README.txt")
	if err != nil || !strings.Contains(string(readme), "[INSTALLED SKILLS]") || !strings.Contains(string(readme), "$TASK_SKILLS/<skill_id>/") {
		os.Exit(8)
	}
	fmt.Print(`{"result":{"summary":"env-and-readme-verified","memory":"ok","report":"verified","workflow_action":"complete"}}`)
	os.Exit(0)
}

func TestInstallTaskSkillsCacheAndMissingBinWarning(t *testing.T) {
	base := t.TempDir()
	ws1, err := NewTaskWorkspace(base, "runtime", "job1", "issue1", "run1")
	if err != nil {
		t.Fatal(err)
	}
	ws2, err := NewTaskWorkspace(base, "runtime", "job2", "issue2", "run2")
	if err != nil {
		t.Fatal(err)
	}
	skills := []model.DiagnosisSkill{{
		ID:           "cached-skill",
		Name:         "Cached",
		Description:  "Cache test",
		Content:      "body text",
		Files:        map[string]string{"references/a.md": "hello cache"},
		RequiresBins: []string{"definitely-nonexistent-bin-xyz-9999"},
	}}
	var log1, log2 strings.Builder
	if _, err := InstallTaskSkillsForExecutor(ws1, "claude", skills, func(s string) { log1.WriteString(s) }); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallTaskSkillsForExecutor(ws2, "claude", skills, func(s string) { log2.WriteString(s) }); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log1.String(), "[WARN]") || !strings.Contains(log1.String(), "definitely-nonexistent-bin-xyz-9999") {
		t.Fatalf("expected missing requires_bins warning, got:\n%s", log1.String())
	}
	if !strings.Contains(log2.String(), "cache=hit") {
		t.Fatalf("expected content-addressed cache hit, got:\n%s", log2.String())
	}
	got, err := os.ReadFile(filepath.Join(ws2.WorkspaceDir, ".claude", "skills", "cached-skill", "references", "a.md"))
	if err != nil || string(got) != "hello cache" {
		t.Fatalf("cached copy mismatch: %q %v", got, err)
	}
}
