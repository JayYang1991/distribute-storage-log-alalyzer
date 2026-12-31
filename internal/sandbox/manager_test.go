package sandbox

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

type fakeCall struct {
	name string
	args []string
}

type fakeRunner struct {
	mu         sync.Mutex
	calls      []fakeCall
	loadOut    string
	loadErr    error
	smokeOut   string
	smokeErr   error
	execOut    string
	execErrOut string
	execErr    error
	infoOut    string
	infoErr    error
	inspectOut string
}

func (f *fakeRunner) Run(_ context.Context, name string, args []string, _ io.Reader, stdout, stderr io.Writer) error {
	f.mu.Lock()
	f.calls = append(f.calls, fakeCall{name: name, args: append([]string(nil), args...)})
	f.mu.Unlock()

	if len(args) > 0 {
		switch args[0] {
		case "info":
			if f.infoErr != nil {
				return f.infoErr
			}
			_, _ = io.WriteString(stdout, f.infoOut)
			return nil
		case "load":
			if f.loadErr != nil {
				_, _ = io.WriteString(stderr, f.loadErr.Error())
				return f.loadErr
			}
			_, _ = io.WriteString(stdout, f.loadOut)
			return nil
		case "image":
			_, _ = io.WriteString(stdout, f.inspectOut)
			return nil
		case "run":
			// Smoke test uses "--rm"
			if len(args) > 1 && args[1] == "--rm" {
				if f.smokeErr != nil {
					_, _ = io.WriteString(stderr, f.smokeErr.Error())
					return f.smokeErr
				}
				_, _ = io.WriteString(stdout, f.smokeOut)
				return nil
			}
			_, _ = io.WriteString(stdout, "container-id-123\n")
			return nil
		case "exec":
			_, _ = io.WriteString(stdout, f.execOut)
			_, _ = io.WriteString(stderr, f.execErrOut)
			return f.execErr
		case "rm":
			return nil
		}
	}
	return nil
}

func writeDockerSaveTar(t *testing.T, path string, gzipped bool, entries map[string]string) string {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	var w io.WriteCloser = f
	var gz *gzip.Writer
	if gzipped {
		gz = gzip.NewWriter(f)
		w = gz
	}
	tw := tar.NewWriter(w)
	for name, content := range entries {
		hdr := &tar.Header{
			Name: name,
			Mode: 0644,
			Size: int64(len(content)),
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := io.WriteString(tw, content); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	if gz != nil {
		_ = gz.Close()
	}
	_ = f.Close()

	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

func TestInspectDockerImageArchive(t *testing.T) {
	dir := t.TempDir()
	manifest, _ := json.Marshal([]map[string]any{
		{"Config": "abc123.json", "RepoTags": []string{"dla-log-sandbox:v1-amd64"}},
	})
	cfg, _ := json.Marshal(map[string]any{"architecture": "amd64"})

	tgz := filepath.Join(dir, "ok.tar.gz")
	writeDockerSaveTar(t, tgz, true, map[string]string{
		"manifest.json": string(manifest),
		"abc123.json":   string(cfg),
	})
	meta, err := InspectDockerImageArchive(tgz)
	if err != nil {
		t.Fatalf("expected valid archive, got %v", err)
	}
	if meta.RepoTag != "dla-log-sandbox:v1-amd64" || meta.Arch != "amd64" || !meta.IsGzip {
		t.Fatalf("unexpected meta: %+v", meta)
	}

	missing := filepath.Join(dir, "missing.tar")
	writeDockerSaveTar(t, missing, false, map[string]string{"foo.txt": "bar"})
	if _, err := InspectDockerImageArchive(missing); err == nil {
		t.Fatalf("expected error for archive missing manifest.json")
	}

	traversal := filepath.Join(dir, "traversal.tar")
	writeDockerSaveTar(t, traversal, false, map[string]string{"../evil": "x", "manifest.json": string(manifest)})
	if _, err := InspectDockerImageArchive(traversal); err == nil {
		t.Fatalf("expected error for path traversal archive")
	}
}

func TestBuildDockerRunArgsSecurityFlags(t *testing.T) {
	args := BuildDockerRunArgs("dla-sb-test", "job-1", "run-1", "/inputs/src", "/ws", "/out", "dla-log-sandbox:v1")
	joined := strings.Join(args, " ")
	for _, must := range []string{
		"--network=none",
		"--read-only",
		"--user 65534:65534",
		"--cap-drop=ALL",
		"--security-opt no-new-privileges",
		"--pids-limit 128",
		"--memory 1g",
		"--cpus 2.0",
		"target=/inputs,readonly",
		"target=/workspace",
		"target=/outputs",
	} {
		if !strings.Contains(joined, must) {
			t.Fatalf("missing security flag %q in %s", must, joined)
		}
	}
}

func TestSandboxPushPullExecAndGuards(t *testing.T) {
	root := t.TempDir()
	dataDir := filepath.Join(root, "data")
	extractDir := filepath.Join(dataDir, "users", "alice", "extracted", "arc-1")
	if err := os.MkdirAll(filepath.Join(extractDir, "ceph"), 0755); err != nil {
		t.Fatal(err)
	}
	logContent := "line1 info\nline2 ERROR slow op\nline3 warn\nline4 FATAL crash\n"
	if err := os.WriteFile(filepath.Join(extractDir, "ceph", "osd.log"), []byte(logContent), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(extractDir, "secret.log"), []byte("top secret\n"), 0644); err != nil {
		t.Fatal(err)
	}

	runner := &fakeRunner{
		infoOut: "x86_64\n",
		execOut: strings.Repeat("A", 120),
	}
	mgr := NewManager(Config{
		StateDir:       filepath.Join(root, "sb"),
		DataDir:        dataDir,
		NodeName:       "worker-01",
		DefaultImage:   "dla-log-sandbox:v1",
		MaxOutputBytes: 64,
		MaxPullBytes:   1024,
		MaxPushBytes:   512,
		Runner:         runner,
	})

	ctx := context.Background()

	// Reject .git and .. and oversized push
	if _, err := mgr.Push(ctx, model.SandboxPushRequest{JobID: "j1", RunID: "r1", Dest: ".git/config", Content: []byte("x")}); err == nil {
		t.Fatal("expected .git push rejection")
	}
	if _, err := mgr.Push(ctx, model.SandboxPushRequest{JobID: "j1", RunID: "r1", Dest: "../escape.py", Content: []byte("x")}); err == nil {
		t.Fatal("expected .. push rejection")
	}
	if _, err := mgr.Push(ctx, model.SandboxPushRequest{JobID: "j1", RunID: "r1", Dest: "big.py", Content: bytes.Repeat([]byte("a"), 600)}); err == nil {
		t.Fatal("expected oversized push rejection")
	}

	// Valid push (not yet created container, so ActiveContainers must stay 0)
	pushRes, err := mgr.Push(ctx, model.SandboxPushRequest{
		JobID: "j1", RunID: "r1", Dest: "analyze.py", Content: []byte("print('ok')\n"),
	})
	if err != nil {
		t.Fatalf("push failed: %v", err)
	}
	if pushRes.Path != "analyze.py" || pushRes.SizeBytes == 0 || pushRes.SHA256 == "" {
		t.Fatalf("unexpected push response: %+v", pushRes)
	}
	if st := mgr.Status(ctx); st.ActiveContainers != 0 {
		t.Fatalf("expected 0 created containers after push-only, got %d", st.ActiveContainers)
	}

	// Exec lazily creates container once, reuses on second call, truncates output
	fa := &model.ComponentFileAccess{Include: []string{"ceph/**"}}
	execRes, err := mgr.Exec(ctx, model.SandboxExecRequest{
		JobID: "j1", RunID: "r1", ExtractPath: extractDir, Command: "python3 analyze.py", FileAccess: fa,
	})
	if err != nil {
		t.Fatalf("exec failed: %v", err)
	}
	if !execRes.Truncated || len(execRes.Stdout) != 64 || execRes.TotalOut != 120 {
		t.Fatalf("unexpected truncation metadata: %+v", execRes)
	}
	if st := mgr.Status(ctx); st.ActiveContainers != 1 {
		t.Fatalf("expected 1 running container after exec, got %d", st.ActiveContainers)
	}

	// Verify FileAccess view excluded secret.log
	mgr.mu.Lock()
	rs := mgr.runs["r1"]
	viewDir := rs.ViewDir
	mgr.mu.Unlock()
	if _, err := os.Stat(filepath.Join(viewDir, "ceph", "osd.log")); err != nil {
		t.Fatalf("expected allowed file in view dir: %v", err)
	}
	if _, err := os.Stat(filepath.Join(viewDir, "secret.log")); !os.IsNotExist(err) {
		t.Fatalf("expected disallowed file excluded from view dir")
	}

	// Second exec reuses container (no second docker run)
	if _, err := mgr.Exec(ctx, model.SandboxExecRequest{
		JobID: "j1", RunID: "r1", ExtractPath: extractDir, Command: "echo hi",
	}); err != nil {
		t.Fatalf("second exec failed: %v", err)
	}
	runCount := 0
	for _, c := range runner.calls {
		if len(c.args) > 0 && c.args[0] == "run" {
			runCount++
		}
	}
	if runCount != 1 {
		t.Fatalf("expected 1 lazy container start, got %d", runCount)
	}

	// Pull guards: reject /inputs and symlink escape
	if _, err := mgr.Pull(ctx, model.SandboxPullRequest{JobID: "j1", RunID: "r1", Path: "/inputs/ceph/osd.log"}); err == nil {
		t.Fatal("expected /inputs pull rejection")
	}
	outDir := rs.OutputsDir
	_ = os.WriteFile(filepath.Join(outDir, "summary.json"), []byte(`{"ok":true}`), 0644)
	_ = os.Symlink(filepath.Join(extractDir, "secret.log"), filepath.Join(outDir, "leak.log"))
	if _, err := mgr.Pull(ctx, model.SandboxPullRequest{JobID: "j1", RunID: "r1", Path: "leak.log"}); err == nil {
		t.Fatal("expected symlink escape rejection")
	}
	pulled, err := mgr.Pull(ctx, model.SandboxPullRequest{JobID: "j1", RunID: "r1", Path: "outputs/summary.json"})
	if err != nil || string(pulled.Content) != `{"ok":true}` {
		t.Fatalf("unexpected pull result: %+v err=%v", pulled, err)
	}

	// ReadLines for remote evidence verification
	lines, err := mgr.ReadLines(extractDir, "ceph/osd.log", 2, 3)
	if err != nil {
		t.Fatalf("ReadLines failed: %v", err)
	}
	if lines.Content != "line2 ERROR slow op\nline3 warn" {
		t.Fatalf("unexpected ReadLines content: %q", lines.Content)
	}

	// Image in use check
	if !mgr.IsImageInUse("dla-log-sandbox:v1", "") {
		t.Fatal("expected image to be reported in use")
	}

	// Idle reap + cleanup
	mgr.mu.Lock()
	mgr.runs["r1"].LastUsed = time.Now().Add(-2 * time.Hour)
	mgr.mu.Unlock()
	if n := mgr.ReapIdle(ctx); n != 1 {
		t.Fatalf("expected 1 reaped container, got %d", n)
	}
	if mgr.IsImageInUse("dla-log-sandbox:v1", "") {
		t.Fatal("expected image no longer in use after cleanup")
	}
}

func TestImportImageIdempotencyAndSmokeFailure(t *testing.T) {
	dir := t.TempDir()
	manifest, _ := json.Marshal([]map[string]any{
		{"Config": "cfg.json", "RepoTags": []string{"dla-log-sandbox:v1-amd64"}},
	})
	cfg, _ := json.Marshal(map[string]any{"architecture": "amd64"})
	tarPath := filepath.Join(dir, "img.tar.gz")
	sha := writeDockerSaveTar(t, tarPath, true, map[string]string{
		"manifest.json": string(manifest),
		"cfg.json":      string(cfg),
	})

	runner := &fakeRunner{
		loadOut:    "Loaded image: dla-log-sandbox:v1-amd64\n",
		inspectOut: "sha256:deadbeef\n",
		smokeOut:   "3.11.9\n",
	}
	mgr := NewManager(Config{
		StateDir: filepath.Join(dir, "sb"),
		DataDir:  filepath.Join(dir, "data"),
		Runner:   runner,
	})

	res1, err := mgr.ImportImage(context.Background(), tarPath, sha)
	if err != nil {
		t.Fatalf("import failed: %v", err)
	}
	if res1.Skipped || res1.PythonVersion != "3.11.9" || res1.ImageID != "sha256:deadbeef" {
		t.Fatalf("unexpected import response: %+v", res1)
	}

	res2, err := mgr.ImportImage(context.Background(), tarPath, sha)
	if err != nil {
		t.Fatalf("second import failed: %v", err)
	}
	if !res2.Skipped {
		t.Fatal("expected idempotent skip on matching SHA256")
	}

	// Smoke failure must return error
	runnerFail := &fakeRunner{
		loadOut:  "Loaded image: bad:latest\n",
		smokeErr: errors.New("python3: not found"),
	}
	mgrFail := NewManager(Config{
		StateDir: filepath.Join(dir, "sb2"),
		DataDir:  filepath.Join(dir, "data2"),
		Runner:   runnerFail,
	})
	if _, err := mgrFail.ImportImage(context.Background(), tarPath, ""); err == nil {
		t.Fatal("expected error when python3 smoke test fails")
	}
}

func TestPrepareInputsMountHealsRestrictedPermissions(t *testing.T) {
	root := t.TempDir()
	extractDir := filepath.Join(root, "extract")
	subDir := filepath.Join(extractDir, "10.194.126.145", "collect_log")
	if err := os.MkdirAll(subDir, 0755); err != nil {
		t.Fatal(err)
	}
	logFile := filepath.Join(subDir, "mdc.log")
	if err := os.WriteFile(logFile, []byte("err line\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// Simulate root:0700 directory and root:0600 file produced by legacy extraction.
	if err := os.Chmod(logFile, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(subDir, 0700); err != nil {
		t.Fatal(err)
	}

	// 1. FileAccess != nil path (hard-linked inputs-view).
	runDir1 := filepath.Join(root, "run1")
	fa := &model.ComponentFileAccess{Include: []string{"**/*.log"}}
	mount1, view1, err := prepareInputsMount(extractDir, runDir1, fa)
	if err != nil {
		t.Fatalf("prepareInputsMount (with FileAccess) failed: %v", err)
	}
	if mount1 != view1 || view1 == "" {
		t.Fatalf("expected viewDir mount, got mount=%q view=%q", mount1, view1)
	}
	viewFile := filepath.Join(view1, "10.194.126.145", "collect_log", "mdc.log")
	if fi, err := os.Stat(viewFile); err != nil {
		t.Fatalf("stat view file failed: %v", err)
	} else if fi.Mode().Perm()&0444 != 0444 {
		t.Fatalf("expected view file world-readable (0444), got %#o", fi.Mode().Perm())
	}
	if fi, err := os.Stat(filepath.Dir(viewFile)); err != nil {
		t.Fatalf("stat view dir failed: %v", err)
	} else if fi.Mode().Perm()&0555 != 0555 {
		t.Fatalf("expected view dir world-traversable (0555), got %#o", fi.Mode().Perm())
	}

	// Re-restrict permissions to test full-archive mount path independently.
	if err := os.Chmod(logFile, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(subDir, 0700); err != nil {
		t.Fatal(err)
	}

	// 2. FileAccess == nil path (direct mount of extractDir).
	mount2, view2, err := prepareInputsMount(extractDir, filepath.Join(root, "run2"), nil)
	if err != nil {
		t.Fatalf("prepareInputsMount (nil FileAccess) failed: %v", err)
	}
	if mount2 != extractDir || view2 != "" {
		t.Fatalf("expected direct extractDir mount, got mount=%q view=%q", mount2, view2)
	}
	if fi, err := os.Stat(subDir); err != nil {
		t.Fatalf("stat subDir failed: %v", err)
	} else if fi.Mode().Perm()&0555 != 0555 {
		t.Fatalf("expected subDir world-traversable (0555), got %#o", fi.Mode().Perm())
	}
	if fi, err := os.Stat(logFile); err != nil {
		t.Fatalf("stat logFile failed: %v", err)
	} else if fi.Mode().Perm()&0444 != 0444 {
		t.Fatalf("expected logFile world-readable (0444), got %#o", fi.Mode().Perm())
	}
}
