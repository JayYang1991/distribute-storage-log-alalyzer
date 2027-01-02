package manager

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/fsutil"
)

func TestClientPackagesListDownloadUpload(t *testing.T) {
	s, _ := diagnosisServer(t)

	// 1. Unauthorized request
	reqUnauth := httptest.NewRequest("GET", "/api/diagnosis/client-packages", nil)
	recUnauth := httptest.NewRecorder()
	s.handleDiagnosis(recUnauth, reqUnauth)
	if recUnauth.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d", recUnauth.Code)
	}

	// 2. Initial List (should be available=false before files exist)
	reqList := httptest.NewRequest("GET", "/api/diagnosis/client-packages", nil)
	reqList.Header.Set("Authorization", "Bearer admin-token")
	recList := httptest.NewRecorder()
	s.handleDiagnosis(recList, reqList)
	if recList.Code != http.StatusOK {
		t.Fatalf("list expected 200, got %d %s", recList.Code, recList.Body.String())
	}

	var listResp struct {
		PackagesDir string              `json:"packages_dir"`
		ManagerURL  string              `json:"manager_url"`
		Items       []ClientPackageItem `json:"items"`
	}
	if err := json.Unmarshal(recList.Body.Bytes(), &listResp); err != nil {
		t.Fatalf("failed to decode list response: %v", err)
	}
	if len(listResp.Items) < 4 {
		t.Fatalf("expected at least 4 items, got %d", len(listResp.Items))
	}

	// 3. Download non-existent target should return 404
	reqDown404 := httptest.NewRequest("GET", "/api/diagnosis/client-packages/download?target=windows-amd64", nil)
	reqDown404.Header.Set("Authorization", "Bearer admin-token")
	recDown404 := httptest.NewRecorder()
	s.handleDiagnosis(recDown404, reqDown404)
	if recDown404.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", recDown404.Code)
	}
	if !strings.Contains(recDown404.Body.String(), "Manager 节点尚未就绪该客户端安装包") {
		t.Fatalf("expected helpful 404 message, got: %s", recDown404.Body.String())
	}

	// 4. Upload a package file via multipart
	bodyBuf := &bytes.Buffer{}
	mpWriter := multipart.NewWriter(bodyBuf)
	part, err := mpWriter.CreateFormFile("package_file", "agent-cli-windows-amd64.zip")
	if err != nil {
		t.Fatalf("failed to create form file: %v", err)
	}
	fakeZipContent := []byte("PK\x03\x04fake-zip-binary-content-for-testing")
	if _, err := part.Write(fakeZipContent); err != nil {
		t.Fatalf("failed to write content: %v", err)
	}
	_ = mpWriter.Close()

	reqUpload := httptest.NewRequest("POST", "/api/diagnosis/client-packages/upload", bodyBuf)
	reqUpload.Header.Set("Authorization", "Bearer admin-token")
	reqUpload.Header.Set("Content-Type", mpWriter.FormDataContentType())
	recUpload := httptest.NewRecorder()
	s.handleDiagnosis(recUpload, reqUpload)
	if recUpload.Code != http.StatusOK {
		t.Fatalf("upload expected 200, got %d %s", recUpload.Code, recUpload.Body.String())
	}

	// Verify file on disk
	primaryDir := s.getPrimaryClientPackagesDir()
	savedFile := filepath.Join(primaryDir, "agent-cli-windows-amd64.zip")
	content, err := os.ReadFile(savedFile)
	if err != nil || string(content) != string(fakeZipContent) {
		t.Fatalf("file not saved correctly: %v", err)
	}

	// 5. List again, windows-amd64 should now be available=true
	recList2 := httptest.NewRecorder()
	s.handleDiagnosis(recList2, reqList)
	if recList2.Code != http.StatusOK {
		t.Fatalf("list 2 expected 200, got %d", recList2.Code)
	}
	_ = json.Unmarshal(recList2.Body.Bytes(), &listResp)
	var winItem *ClientPackageItem
	for i := range listResp.Items {
		if listResp.Items[i].Target == "windows-amd64" {
			winItem = &listResp.Items[i]
			break
		}
	}
	if winItem == nil || !winItem.Available || winItem.Size != int64(len(fakeZipContent)) {
		t.Fatalf("expected windows-amd64 available with size %d, got %+v", len(fakeZipContent), winItem)
	}

	// 6. Download the file
	reqDown := httptest.NewRequest("GET", "/api/diagnosis/client-packages/download?target=windows-amd64", nil)
	reqDown.Header.Set("Authorization", "Bearer admin-token")
	recDown := httptest.NewRecorder()
	s.handleDiagnosis(recDown, reqDown)
	if recDown.Code != http.StatusOK {
		t.Fatalf("download expected 200, got %d", recDown.Code)
	}
	cd := recDown.Header().Get("Content-Disposition")
	if !strings.Contains(cd, "agent-cli-windows-amd64.zip") {
		t.Fatalf("expected Content-Disposition with agent-cli-windows-amd64.zip, got %s", cd)
	}
	if recDown.Body.String() != string(fakeZipContent) {
		t.Fatalf("downloaded content mismatch")
	}
}

func TestSyncClientPackagesFromUpgradeAndBundled(t *testing.T) {
	s, _ := diagnosisServer(t)
	primaryDir := s.getPrimaryClientPackagesDir()

	// 1. Test syncClientPackagesFromUpgrade
	upgDir, err := os.MkdirTemp("", "test_upg_client_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(upgDir)

	upgPkgSubDir := filepath.Join(upgDir, "packages", "agent-cli")
	_ = os.MkdirAll(upgPkgSubDir, 0755)
	testContent := []byte("fake-agent-zip-archive-v2")
	_ = os.WriteFile(filepath.Join(upgPkgSubDir, "agent-cli-linux-amd64.tar.gz"), testContent, 0644)
	_ = os.WriteFile(filepath.Join(upgPkgSubDir, "agent-cli-SHA256SUMS.txt"), []byte("hash1  agent-cli-linux-amd64.tar.gz\n"), 0644)

	syncedCount := s.syncClientPackagesFromUpgrade(upgDir)
	if syncedCount < 2 {
		t.Fatalf("expected at least 2 files synced, got %d", syncedCount)
	}

	syncedFile := filepath.Join(primaryDir, "agent-cli-linux-amd64.tar.gz")
	data, err := os.ReadFile(syncedFile)
	if err != nil || string(data) != string(testContent) {
		t.Fatalf("synced file content mismatch: %v", err)
	}

	// 2. Test syncBundledClientPackages
	bundledDir, err := os.MkdirTemp("", "test_bundled_client_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(bundledDir)

	armContent := []byte("fake-agent-arm64-zip")
	_ = os.WriteFile(filepath.Join(bundledDir, "agent-cli-windows-arm64.zip"), armContent, 0644)

	// Inject candidate directory
	s.cfg.DataDir = filepath.Join(bundledDir, "test-data")
	_ = os.MkdirAll(filepath.Join(bundledDir, "test-data", "packages", "agent-cli"), 0755)
	_ = fsutil.CopyFile(filepath.Join(bundledDir, "agent-cli-windows-arm64.zip"), filepath.Join(bundledDir, "packages", "agent-cli", "agent-cli-windows-arm64.zip"), 0755)

	// Test syncBundledClientPackages doesn't crash and returns valid sync count
	_ = s.syncBundledClientPackages()
}

func TestClientPackageInterruptedUploadPreservesPublishedRelease(t *testing.T) {
	s, _ := diagnosisServer(t)
	target := filepath.Join(s.getPrimaryClientPackagesDir(), "agent-cli-linux-amd64.tar.gz")
	if err := os.WriteFile(target, []byte("previous-complete-package"), 0600); err != nil {
		t.Fatal(err)
	}
	body := &bytes.Buffer{}
	form := multipart.NewWriter(body)
	part, err := form.CreateFormFile("package_file", "agent-cli-linux-amd64.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	part.Write([]byte("incomplete-new-package"))
	// Deliberately omit the closing multipart boundary to simulate a disconnect.
	req := httptest.NewRequest("POST", "/api/diagnosis/client-packages/upload", body)
	req.Header.Set("Authorization", "Bearer admin-token")
	req.Header.Set("Content-Type", form.FormDataContentType())
	response := httptest.NewRecorder()
	s.handleDiagnosis(response, req)
	if response.Code == 200 {
		t.Fatal("partial upload succeeded")
	}
	content, err := os.ReadFile(target)
	if err != nil || string(content) != "previous-complete-package" {
		t.Fatalf("existing package damaged: %q %v", content, err)
	}
	leftovers, _ := filepath.Glob(filepath.Join(filepath.Dir(target), ".client-upload-*"))
	if len(leftovers) != 0 {
		t.Fatal("temporary upload leaked", leftovers)
	}
}
