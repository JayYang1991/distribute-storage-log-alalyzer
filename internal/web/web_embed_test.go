package web

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestGetFileSystem_Integrity(t *testing.T) {
	fsys := GetFileSystem()
	if fsys == nil {
		t.Fatalf("GetFileSystem returned nil")
	}

	// 1. 验证 index.html
	f, err := fsys.Open("index.html")
	if err != nil {
		t.Fatalf("failed to open embedded index.html: %v", err)
	}
	defer f.Close()

	content, err := io.ReadAll(f)
	if err != nil {
		t.Fatalf("failed to read index.html: %v", err)
	}
	if len(content) == 0 {
		t.Errorf("index.html content is empty")
	}
	if !strings.Contains(string(content), "html") {
		t.Errorf("index.html does not contain valid html markup")
	}

	// 2. 验证核心 CSS 与 JS 资源
	requiredFiles := []string{
		"css/style.css",
		"js/app.js",
		"js/modules/core.js",
		"js/modules/charts.js",
		"js/modules/search.js",
		"js/modules/diagnosis.js",
	}

	for _, file := range requiredFiles {
		rf, err := fsys.Open(file)
		if err != nil {
			t.Errorf("embedded file missing: %s, err: %v", file, err)
			continue
		}
		stat, sErr := rf.Stat()
		if sErr != nil || stat.Size() == 0 {
			t.Errorf("embedded file %s has invalid stat or 0 size", file)
		}
		rf.Close()
	}

	// 3. 验证不存在文件报错
	_, err = fsys.Open("non_existent_file.xyz")
	if err == nil {
		t.Errorf("expected error when opening non-existent file, got nil")
	}
}

func TestGetFileSystem_HTTPServing(t *testing.T) {
	fsys := GetFileSystem()
	server := httptest.NewServer(http.FileServer(fsys))
	defer server.Close()

	resp, err := http.Get(server.URL + "/index.html")
	if err != nil {
		t.Fatalf("GET /index.html failed: %v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		t.Errorf("expected status 200, got %d", resp.StatusCode)
	}

	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), "html") {
		t.Errorf("HTTP response did not contain expected html body")
	}
}
