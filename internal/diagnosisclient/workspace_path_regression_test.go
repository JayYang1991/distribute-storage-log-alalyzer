package diagnosisclient

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestWindowsTaskKeysBoundProcessDirectoryLength(t *testing.T) {
	rt, job, issue, run := compactWindowsTaskKeys("runtime-"+strings.Repeat("a", 32), "task-"+strings.Repeat("b", 32), "issue-"+strings.Repeat("c", 32), "run-"+strings.Repeat("d", 32))
	base := strings.Repeat("x", 100)
	dir := filepath.Join(base, "tasks", rt, job, issue, run+"-"+strings.Repeat("e", 16), "workspace")
	if len(dir) > 240 {
		t.Fatalf("process directory remains too long: %d", len(dir))
	}
	for _, key := range []string{rt, job, issue, run} {
		if len(key) != 20 || strings.ContainsAny(key, "/\\") {
			t.Fatal(key)
		}
	}
	same, _, _, _ := compactWindowsTaskKeys("runtime-"+strings.Repeat("a", 32), "other", "other", "other")
	different, _, _, _ := compactWindowsTaskKeys("different-runtime", "other", "other", "other")
	if same != rt || different == rt {
		t.Fatal("identity mapping is unstable or aliases runtimes")
	}
}

func TestWindowsWorkspaceCanLaunchProcess(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows CreateProcess regression")
	}
	base, err := os.MkdirTemp("", "cw-")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(base)
	ws, err := NewTaskWorkspace(base, "runtime-"+strings.Repeat("a", 32), "task-"+strings.Repeat("b", 32), "issue-"+strings.Repeat("c", 32), "run-"+strings.Repeat("d", 32))
	if err != nil {
		t.Fatal(err)
	}
	defer ws.Cleanup()
	command := exec.Command(os.Getenv("ComSpec"), "/d", "/c", "cd")
	command.Dir = ws.WorkspaceDir
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("workspace process failed: %v %s", err, out)
	}
}
