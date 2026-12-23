package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestContextRecoveryRetiresOnlyOwnedSession(t *testing.T) {
	dir := t.TempDir()
	s := nativeSession{Kind: "command", IssueID: "issue", ID: issueSessionID("issue", nil), RanOnce: true, Broken: true, dir: dir}
	old := s.ID
	if err := s.restartForContext(); err != nil {
		t.Fatal(err)
	}
	if s.ID == old || s.RanOnce || s.Broken || len(s.Retired) != 1 || s.Retired[0] != old {
		t.Fatalf("bad recovery state: %+v", s)
	}
	if _, err := os.Stat(filepath.Join(dir, "session.json")); err != nil {
		t.Fatal(err)
	}
	prompt := nativeRecoveryPrompt("permission contract", "evidence #L42", "latest result")
	for _, required := range []string{"permission contract", "evidence #L42", "latest result", "do not repeat"} {
		if !strings.Contains(prompt, required) {
			t.Fatal(prompt)
		}
	}
}

func TestContextRecoveryCaptureModeClearsSessionID(t *testing.T) {
	dir := t.TempDir()
	s := nativeSession{
		Kind:    "command",
		IssueID: "issue-capture",
		ID:      "sess_real_1234",
		RanOnce: true,
		Broken:  true,
		dir:     dir,
		e:       Executor{Kind: "command", SessionMode: "capture"},
	}
	if err := s.restartForContext(); err != nil {
		t.Fatal(err)
	}
	if s.ID != "" {
		t.Fatalf("capture mode restartForContext must leave ID empty, got %q", s.ID)
	}
	if len(s.Retired) != 1 || s.Retired[0] != "sess_real_1234" {
		t.Fatalf("expected previous captured ID retired, got %v", s.Retired)
	}
	if s.RanOnce || s.Broken {
		t.Fatalf("expected RanOnce/Broken cleared, got %+v", s)
	}
}

func TestNativeContextRecoveryResumesFromPersistedCheckpoint(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX synthetic executor")
	}
	dir := t.TempDir()
	script := filepath.Join(dir, "executor.sh")
	code := fmt.Sprintf(`#!/bin/sh
n=0
if [ -f '%s/count' ]; then n=$(cat '%s/count'); fi
n=$((n+1))
echo "$n" > '%s/count'
cat > '%s/input-'"$n"
if [ "$n" = 1 ]; then
 echo '{"tool":{"name":"global_search","terms":["error"]},"memory":"evidence anchor #L42"}'
 exit 0
fi
if [ "$n" = 2 ]; then
 echo 'maximum context length exceeded' >&2
 exit 1
fi
echo '{"result":{"summary":"recovered","verdict":"insufficient","unknowns":["missing logs"],"memory":"resumed"}}'
`, dir, dir, dir, dir)
	if err := os.WriteFile(script, []byte(code), 0700); err != nil {
		t.Fatal(err)
	}
	var completed, failed, tools atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch filepath.Base(r.URL.Path) {
		case "complete":
			completed.Add(1)
		case "fail":
			failed.Add(1)
		case "tool":
			tools.Add(1)
		}
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
	c := Client{ManagerURL: srv.URL, Token: "runtime", WorkDir: dir, Executors: []Executor{{ID: "native", Kind: "command", Command: script}}}
	task := diagnosis.Task{JobID: "job", Issue: model.DiagnosisIssue{ID: "issue", Title: "immutable contract"}, Run: model.DiagnosisRun{ID: "run", Deadline: time.Now().Add(time.Minute)}, Agent: model.DiagnosisAgent{ID: "agent", Executor: "remote", ExecutorID: "native"}}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	c.execute(ctx, task)
	data, err := os.ReadFile(filepath.Join(dir, "input-3"))
	if err != nil || !strings.Contains(string(data), "SESSION RECOVERY") || !strings.Contains(string(data), "immutable contract") || !strings.Contains(string(data), "evidence anchor #L42") || completed.Load() != 1 || failed.Load() != 0 || tools.Load() != 1 {
		t.Fatalf("completed=%d failed=%d tools=%d read=%v input=%s", completed.Load(), failed.Load(), tools.Load(), err, data)
	}
}
