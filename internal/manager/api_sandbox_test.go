package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func buildTestDockerImageTarGz(t *testing.T, repoTag, arch string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	manifest, _ := json.Marshal([]map[string]any{
		{"Config": "cfg.json", "RepoTags": []string{repoTag}},
	})
	cfg, _ := json.Marshal(map[string]any{"architecture": arch})
	for name, content := range map[string][]byte{"manifest.json": manifest, "cfg.json": cfg} {
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(content))}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write(content); err != nil {
			t.Fatal(err)
		}
	}
	_ = tw.Close()
	_ = gz.Close()
	return buf.Bytes()
}

func TestSandboxImagesAdminCRUDAndArchGuard(t *testing.T) {
	cfg := &config.Config{
		DataDir:      t.TempDir(),
		ClusterToken: "cluster-tok",
	}
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "secret"
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	srv := NewServer(cfg, st, nil)

	adminTok := "tok-admin"
	userTok := "tok-user"
	srv.sessions.Store(adminTok, SessionInfo{Username: "admin", Role: model.RoleAdmin, ExpiresAt: time.Now().Add(time.Hour)})
	srv.sessions.Store(userTok, SessionInfo{Username: "user", Role: model.RoleUser, ExpiresAt: time.Now().Add(time.Hour)})

	// Seed an arm64 worker node to test arch mismatch rejection
	if err := st.SaveNode(&model.Node{
		ID:            "worker-arm",
		Name:          "arm-node",
		IP:            "127.0.0.1",
		Port:          9999,
		Role:          "worker",
		Status:        "online",
		LastHeartbeat: time.Now(),
		SandboxStatus: &model.SandboxStatus{DockerAvailable: true, Arch: "arm64"},
	}); err != nil {
		t.Fatal(err)
	}

	// Non-admin must receive 403
	req := httptest.NewRequest(http.MethodGet, "/api/sandbox/images", nil)
	req.Header.Set("Authorization", "Bearer "+userTok)
	rec := httptest.NewRecorder()
	srv.handleSandboxImages(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-admin, got %d", rec.Code)
	}

	// Admin upload valid amd64 docker save tarball
	imgBytes := buildTestDockerImageTarGz(t, "dla-log-sandbox:v1.1.7-amd64", "amd64")
	var mpBuf bytes.Buffer
	mw := multipart.NewWriter(&mpBuf)
	fw, err := mw.CreateFormFile("file", "dla-log-sandbox-v1.1.7-amd64.tar.gz")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(fw, bytes.NewReader(imgBytes))
	_ = mw.Close()

	req = httptest.NewRequest(http.MethodPost, "/api/sandbox/images", &mpBuf)
	req.Header.Set("Authorization", "Bearer "+adminTok)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	rec = httptest.NewRecorder()
	srv.handleSandboxImages(rec, req)
	if rec.Code != http.StatusCreated {
		t.Fatalf("expected 201 upload, got %d body=%s", rec.Code, rec.Body.String())
	}
	var uploaded model.SandboxImageRecord
	if err := json.Unmarshal(rec.Body.Bytes(), &uploaded); err != nil {
		t.Fatal(err)
	}
	if !uploaded.IsDefault || uploaded.Arch != "amd64" || uploaded.RepoTag != "dla-log-sandbox:v1.1.7-amd64" {
		t.Fatalf("unexpected uploaded record: %+v", uploaded)
	}

	// Deploying amd64 image to arm64 worker must be rejected synchronously
	deployBody, _ := json.Marshal(map[string]any{"node_ids": []string{"worker-arm"}})
	req = httptest.NewRequest(http.MethodPost, "/api/sandbox/images/"+uploaded.ID+"/deploy", bytes.NewReader(deployBody))
	req.Header.Set("Authorization", "Bearer "+adminTok)
	rec = httptest.NewRecorder()
	srv.handleSandboxImageItem(rec, req)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 deploy response, got %d body=%s", rec.Code, rec.Body.String())
	}
	var deployResp struct {
		Accepted []string          `json:"accepted"`
		Rejected map[string]string `json:"rejected"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &deployResp); err != nil {
		t.Fatal(err)
	}
	if len(deployResp.Accepted) != 0 || deployResp.Rejected["worker-arm"] == "" {
		t.Fatalf("expected arch mismatch rejection for worker-arm, got %+v", deployResp)
	}

	// Delete succeeds when unused
	req = httptest.NewRequest(http.MethodDelete, "/api/sandbox/images/"+uploaded.ID, nil)
	req.Header.Set("Authorization", "Bearer "+adminTok)
	rec = httptest.NewRecorder()
	srv.handleSandboxImageItem(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 delete, got %d body=%s", rec.Code, rec.Body.String())
	}
}
