package main

import (
	"archive/zip"
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestSkillCLIScanPushPullList(t *testing.T) {
	// Prepare a local skill directory.
	root := t.TempDir()
	skillDir := filepath.Join(root, "disk-check")
	if err := os.MkdirAll(filepath.Join(skillDir, "references"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: disk-check\ndescription: \"Check disks\"\n---\n\n# Disk\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "references", "a.md"), []byte("ref content"), 0644); err != nil {
		t.Fatal(err)
	}

	// 1. scan
	var scanOut bytes.Buffer
	if err := runSkillCommand(context.Background(), []string{"scan", "--dir", root}, &scanOut); err != nil {
		t.Fatalf("scan failed: %v", err)
	}
	if !strings.Contains(scanOut.String(), "disk-check") {
		t.Fatalf("expected disk-check in scan output, got %q", scanOut.String())
	}

	// Prepare fake Manager API server.
	var lastConflict string
	var gotAuth string
	var exportZip bytes.Buffer
	zw := zip.NewWriter(&exportZip)
	f, _ := zw.Create("disk-check/SKILL.md")
	_, _ = io.WriteString(f, "# Exported Disk Check")
	_ = zw.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		switch {
		case r.Method == "GET" && r.URL.Path == "/api/diagnosis/skills":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"skills":[{"id":"disk-check","name":"Disk Check","version":2,"status":"published"}]}`)
		case r.Method == "POST" && r.URL.Path == "/api/diagnosis/skills/import-zip":
			_ = r.ParseMultipartForm(4 << 20)
			lastConflict = r.FormValue("on_conflict")
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status":"imported","skill":{"id":"disk-check"}}`)
		case r.Method == "GET" && r.URL.Path == "/api/diagnosis/skills/disk-check/export":
			w.Header().Set("Content-Type", "application/zip")
			_, _ = w.Write(exportZip.Bytes())
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	// 2. list
	var listOut bytes.Buffer
	if err := runSkillCommand(context.Background(), []string{"list", "--manager-url", srv.URL, "--api-token", "tok123"}, &listOut); err != nil {
		t.Fatalf("list failed: %v", err)
	}
	if gotAuth != "Bearer tok123" || !strings.Contains(listOut.String(), "disk-check\tv2\tpublished") {
		t.Fatalf("unexpected list result auth=%q out=%q", gotAuth, listOut.String())
	}

	// 3. push
	var pushOut bytes.Buffer
	if err := runSkillCommand(context.Background(), []string{"push", "--dir", skillDir, "--manager-url", srv.URL, "--api-token", "tok123", "--on-conflict", "overwrite"}, &pushOut); err != nil {
		t.Fatalf("push failed: %v", err)
	}
	if lastConflict != "overwrite" || !strings.Contains(pushOut.String(), `"status":"imported"`) {
		t.Fatalf("unexpected push result conflict=%q out=%q", lastConflict, pushOut.String())
	}

	// 4. pull
	pullDest := filepath.Join(t.TempDir(), "pulled")
	var pullOut bytes.Buffer
	if err := runSkillCommand(context.Background(), []string{"pull", "--id", "disk-check", "--out", pullDest, "--manager-url", srv.URL, "--api-token", "tok123"}, &pullOut); err != nil {
		t.Fatalf("pull failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(pullDest, "disk-check", "SKILL.md"))
	if err != nil || string(data) != "# Exported Disk Check" {
		t.Fatalf("pulled file mismatch: %q %v", data, err)
	}

	// 5. zip-slip rejection
	var evil bytes.Buffer
	ezw := zip.NewWriter(&evil)
	ef, _ := ezw.Create("../escape.txt")
	_, _ = io.WriteString(ef, "pwned")
	_ = ezw.Close()
	if err := extractSkillZipSafely(evil.Bytes(), t.TempDir()); err == nil {
		t.Fatal("expected zip-slip entry rejected")
	}

	// 6. symlink rejection in packSkillDirZip
	if runtime.GOOS != "windows" {
		outside := filepath.Join(t.TempDir(), "secret.txt")
		_ = os.WriteFile(outside, []byte("secret"), 0600)
		_ = os.Symlink(outside, filepath.Join(skillDir, "leak.txt"))
		if _, err := packSkillDirZip(skillDir); err == nil {
			t.Fatal("expected symlink rejected during packSkillDirZip")
		}
	}
}
