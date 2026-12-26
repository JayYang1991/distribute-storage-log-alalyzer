package diagnosisclient

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func readZipEntriesMap(t *testing.T, data []byte) (map[string]string, map[string]os.FileMode) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		t.Fatalf("invalid zip: %v", err)
	}
	contents := make(map[string]string)
	modes := make(map[string]os.FileMode)
	for _, f := range zr.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		b, _ := io.ReadAll(rc)
		_ = rc.Close()
		contents[f.Name] = string(b)
		modes[f.Name] = f.Mode()
	}
	return contents, modes
}

func TestCollectAndPackageSkillWorkspace_NativeFiles(t *testing.T) {
	ws := t.TempDir()
	skillDir := filepath.Join(ws, ".claude", "skills", "osd-slow-check")
	if err := os.MkdirAll(filepath.Join(skillDir, "scripts"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(skillDir, "references"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(skillDir, "__pycache__"), 0755); err != nil {
		t.Fatal(err)
	}
	skillMD := "---\nname: osd-slow-check\ndisplay_name: \"OSD 慢盘排查\"\ndescription: \"检查慢请求并统计延迟\"\n---\n\n请执行 scripts/analyze.py 并核对 references/checklist.md。\n"
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte(skillMD), 0644); err != nil {
		t.Fatal(err)
	}
	scriptContent := "#!/usr/bin/env python3\nprint('ok')\n"
	if err := os.WriteFile(filepath.Join(skillDir, "scripts", "analyze.py"), []byte(scriptContent), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "references", "checklist.md"), []byte("- check iostat\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// Ignored cache artifact must not be packaged.
	if err := os.WriteFile(filepath.Join(skillDir, "__pycache__", "analyze.pyc"), []byte("junk"), 0644); err != nil {
		t.Fatal(err)
	}

	bundle, err := collectAndPackageSkillWorkspace(ws, "done", "")
	if err != nil {
		t.Fatalf("collectAndPackageSkillWorkspace failed: %v", err)
	}
	if bundle.Slug != "osd-slow-check" || bundle.Source != "workspace" {
		t.Fatalf("unexpected bundle meta: slug=%q source=%q", bundle.Slug, bundle.Source)
	}
	if len(bundle.ZipSHA256) != 64 || len(bundle.Files) != 3 {
		t.Fatalf("unexpected bundle stats: sha=%q files=%+v", bundle.ZipSHA256, bundle.Files)
	}
	contents, modes := readZipEntriesMap(t, bundle.ZipBytes)
	if _, ok := contents["osd-slow-check/SKILL.md"]; !ok {
		t.Fatalf("missing SKILL.md in zip: %v", contents)
	}
	if _, ok := contents["osd-slow-check/scripts/analyze.py"]; !ok {
		t.Fatalf("missing scripts/analyze.py in zip: %v", contents)
	}
	if _, ok := contents["osd-slow-check/references/checklist.md"]; !ok {
		t.Fatalf("missing references/checklist.md in zip: %v", contents)
	}
	for k := range contents {
		if strings.Contains(k, "__pycache__") || strings.HasSuffix(k, ".pyc") {
			t.Fatalf("ignored cache file leaked into zip: %s", k)
		}
	}
	if modes["osd-slow-check/scripts/analyze.py"].Perm()&0111 == 0 {
		t.Fatalf("expected executable permission bit on script in zip, got %v", modes["osd-slow-check/scripts/analyze.py"])
	}
}

func TestCollectAndPackageSkillWorkspace_JSONFallback(t *testing.T) {
	ws := t.TempDir()
	raw := "说明文本\n```json\n" + `{
  "id": "mon-quorum-check",
  "name": "MON 仲裁检查",
  "description": "核查仲裁抖动",
  "content": "执行 scripts/check.sh 分析选举记录。",
  "files": {
    "scripts/check.sh": "#!/bin/sh\necho ok\n"
  }
}` + "\n```"

	bundle, err := collectAndPackageSkillWorkspace(ws, raw, "")
	if err != nil {
		t.Fatalf("fallback packaging failed: %v", err)
	}
	if bundle.Slug != "mon-quorum-check" || bundle.Source != "fallback" {
		t.Fatalf("unexpected fallback bundle: %+v", bundle)
	}
	contents, _ := readZipEntriesMap(t, bundle.ZipBytes)
	if !strings.Contains(contents["mon-quorum-check/SKILL.md"], "display_name: \"MON 仲裁检查\"") {
		t.Fatalf("expected frontmatter in fallback SKILL.md, got:\n%s", contents["mon-quorum-check/SKILL.md"])
	}
	if _, ok := contents["mon-quorum-check/scripts/check.sh"]; !ok {
		t.Fatalf("missing fallback script in zip: %v", contents)
	}
}

func TestRemoteSkillBuildClaimPackageUploadAndCancel(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script helper test runs on Unix")
	}

	// Create a local command executor script that writes SKILL.md and scripts/calc.py in cwd.
	helperDir := t.TempDir()
	helperPath := filepath.Join(helperDir, "fake-coder.sh")
	helperScript := `#!/bin/sh
cat >/dev/null
mkdir -p scripts references
cat > SKILL.md <<'EOF'
---
name: auto-disk-probe
display_name: "自动磁盘探针"
description: "分析磁盘慢盘步骤"
---

请先运行 scripts/calc.py 统计延迟。
EOF
cat > scripts/calc.py <<'EOF'
#!/usr/bin/env python3
print("latency ok")
EOF
cat > references/notes.md <<'EOF'
- check queue depth
EOF
echo "generated SKILL.md and scripts/calc.py"
`
	if err := os.WriteFile(helperPath, []byte(helperScript), 0755); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	var queued *model.RuntimeSkillBuildRequest
	var stages []string
	reportCh := make(chan model.RuntimeSkillBuildReport, 2)

	mux := http.NewServeMux()
	mux.HandleFunc("/api/diagnosis/client/skill-build-claim", func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		req := queued
		queued = nil
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(req)
	})
	mux.HandleFunc("/api/diagnosis/client/skill-build-chunk", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			RequestID string `json:"request_id"`
			Chunk     string `json:"chunk"`
			Stage     string `json:"stage"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		mu.Lock()
		if body.Stage != "" {
			stages = append(stages, body.Stage)
		}
		mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})
	mux.HandleFunc("/api/diagnosis/client/skill-build-report", func(w http.ResponseWriter, r *http.Request) {
		var rep model.RuntimeSkillBuildReport
		if err := json.NewDecoder(r.Body).Decode(&rep); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		select {
		case reportCh <- rep:
		default:
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})
	})

	mgr := httptest.NewServer(mux)
	defer mgr.Close()

	c := &Client{
		ManagerURL: mgr.URL,
		Token:      "rt-build-secret-token",
		WorkDir:    t.TempDir(),
		Executors: []Executor{
			{
				ID:        "fake-coder",
				Name:      "Fake Coder",
				Kind:      "command",
				Command:   helperPath,
				InputMode: "prompt_stdin",
			},
		},
	}

	mu.Lock()
	queued = &model.RuntimeSkillBuildRequest{
		RequestID:   "skbuild-1",
		ExecutorID:  "fake-coder",
		AgentID:     "osd-expert",
		AgentName:   "OSD 专家",
		Steps:       "1. 扫描慢请求 2. 生成统计脚本",
		TimeoutSec:  30,
		RequestedBy: "admin",
		CreatedAt:   time.Now().UTC(),
	}
	mu.Unlock()

	c.triggerSkillBuildPoll(context.Background())

	select {
	case rep := <-reportCh:
		if rep.Status != "packaged" {
			t.Fatalf("expected status=packaged, got %+v", rep)
		}
		zipData, err := base64.StdEncoding.DecodeString(rep.ZipBase64)
		if err != nil {
			t.Fatalf("decode zip_base64: %v", err)
		}
		contents, _ := readZipEntriesMap(t, zipData)
		if _, ok := contents["auto-disk-probe/SKILL.md"]; !ok {
			t.Fatalf("missing SKILL.md in uploaded zip: %v", contents)
		}
		if _, ok := contents["auto-disk-probe/scripts/calc.py"]; !ok {
			t.Fatalf("missing scripts/calc.py in uploaded zip: %v", contents)
		}
		mu.Lock()
		gotStages := strings.Join(stages, ",")
		mu.Unlock()
		if !strings.Contains(gotStages, "generating") || !strings.Contains(gotStages, "packaging") || !strings.Contains(gotStages, "uploading") {
			t.Fatalf("expected generating/packaging/uploading stages, got %q", gotStages)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for skill build report")
	}

	// Verify cancellation stops a hanging API skill build cleanly.
	startedCh := make(chan struct{})
	hangingAPI := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(startedCh)
		<-r.Context().Done()
	}))
	defer hangingAPI.Close()

	c.Executors = []Executor{
		{
			ID:    "api-hang",
			Kind:  "api",
			Model: model.AIConfig{Provider: "openai", BaseURL: hangingAPI.URL, Model: "gpt-hang"},
		},
	}
	mu.Lock()
	queued = &model.RuntimeSkillBuildRequest{
		RequestID:  "skbuild-cancel-1",
		ExecutorID: "api-hang",
		AgentID:    "osd-expert",
		Steps:      "hang",
		TimeoutSec: 60,
		CreatedAt:  time.Now().UTC(),
	}
	mu.Unlock()

	c.triggerSkillBuildPoll(context.Background())

	select {
	case <-startedCh:
	case <-time.After(5 * time.Second):
		t.Fatal("hanging API skill build never started")
	}
	if !c.cancelSkillBuild("skbuild-cancel-1") {
		t.Fatal("expected cancelSkillBuild to return true")
	}
	select {
	case rep := <-reportCh:
		if rep.Status != "canceled" {
			t.Fatalf("expected canceled report, got %+v", rep)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("timed out waiting for canceled skill build report")
	}
}
