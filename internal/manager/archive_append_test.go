package manager

import (
	"bytes"
	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestAppendArchive_ForwardsToStorageWorkerAndUpdatesState(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	cfg.InitialAdmin.Username = "admin"
	cfg.InitialAdmin.Password = "admin123"

	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer st.Close()

	server := NewServer(cfg, st, nil)

	var capturedArchiveID, capturedFilename string
	var capturedFiles int
	workerSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/worker/storage/append" {
			http.Error(w, "not found", http.StatusNotFound)
			return
		}
		if err := r.ParseMultipartForm(10 << 20); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		capturedArchiveID = r.FormValue("archive_id")
		capturedFilename = r.FormValue("existing_filename")
		capturedFiles = len(r.MultipartForm.File["files"])
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "merging"})
	}))
	defer workerSrv.Close()

	hostPort := strings.TrimPrefix(workerSrv.URL, "http://")
	hp := strings.Split(hostPort, ":")
	port, _ := strconv.Atoi(hp[1])

	node := &model.Node{
		ID:     "worker-append-1",
		Name:   "worker-append-1",
		IP:     hp[0],
		Port:   port,
		Status: "online",
	}
	if err := server.store.SaveNode(node); err != nil {
		t.Fatalf("SaveNode failed: %v", err)
	}

	arc := &model.LogArchive{
		ID:              "arc_append_001",
		UserID:          "u_admin",
		Username:        "admin",
		Filename:        "base.tar.gz",
		Size:            1024,
		Status:          "ready",
		StorageNodeID:   node.ID,
		StorageNodeName: node.Name,
		StorageNodeIP:   node.IP,
		StorageNodePort: node.Port,
		UploadTime:      time.Now(),
	}
	if err := server.store.SaveArchive(arc); err != nil {
		t.Fatalf("SaveArchive failed: %v", err)
	}

	loginBody, _ := json.Marshal(map[string]string{
		"username": "admin",
		"password": "admin123",
	})
	loginReq := httptest.NewRequest(http.MethodPost, "/api/auth/login", bytes.NewReader(loginBody))
	loginReq.Header.Set("Content-Type", "application/json")
	loginRec := httptest.NewRecorder()
	server.handleLogin(loginRec, loginReq)
	if loginRec.Code != http.StatusOK {
		t.Fatalf("login failed: %d %s", loginRec.Code, loginRec.Body.String())
	}
	var loginResp struct {
		Token string `json:"token"`
	}
	_ = json.Unmarshal(loginRec.Body.Bytes(), &loginResp)

	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("files", "extra.tar.gz")
	_, _ = io.WriteString(fw, "fake-tar-gz-bytes")
	_ = mw.Close()

	req := httptest.NewRequest(http.MethodPost, "/api/archives/arc_append_001/append", &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	req.Header.Set("Authorization", "Bearer "+loginResp.Token)
	rec := httptest.NewRecorder()
	server.handleArchiveItem(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}
	if capturedArchiveID != "arc_append_001" || capturedFilename != "base.tar.gz" || capturedFiles != 1 {
		t.Fatalf("unexpected worker forward payload: id=%s file=%s count=%d", capturedArchiveID, capturedFilename, capturedFiles)
	}

	// 并发追加保护：status=merging 时应返回 409 Conflict
	reqDup := httptest.NewRequest(http.MethodPost, "/api/archives/arc_append_001/append", bytes.NewReader([]byte{}))
	reqDup.Header.Set("Authorization", "Bearer "+loginResp.Token)
	recDup := httptest.NewRecorder()
	server.handleArchiveItem(recDup, reqDup)
	if recDup.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict when merging, got %d", recDup.Code)
	}

	// 回调更新 Revision, MergeHistory, RepackStatus 与下载保护
	cb1 := model.ArchiveCallbackReq{
		ArchiveID:    "arc_append_001",
		Status:       "ready",
		FileCount:    5,
		TotalLines:   250,
		RepackStatus: "running",
		AppendRecord: &model.ArchiveAppendRecord{
			AppendID:   "app_1",
			Filename:   "extra.tar.gz",
			AddedSize:  17,
			AddedFiles: 2,
			AddedLines: 50,
			Operator:   "admin",
			AppendTime: time.Now(),
		},
	}
	cbBytes, _ := json.Marshal(cb1)
	for i := 0; i < 2; i++ {
		cbReq := httptest.NewRequest(http.MethodPost, "/api/cluster/archive-callback", bytes.NewReader(cbBytes))
		cbReq.Header.Set("X-Cluster-Token", cfg.ClusterToken)
		cbRec := httptest.NewRecorder()
		server.handleClusterArchiveCallback(cbRec, cbReq)
		if cbRec.Code != http.StatusOK {
			t.Fatalf("callback failed: %d %s", cbRec.Code, cbRec.Body.String())
		}
	}

	updated, _ := server.store.GetArchive("arc_append_001")
	if updated.Revision != 2 || len(updated.MergeHistory) != 1 || updated.RepackStatus != "running" {
		t.Fatalf("unexpected archive state after idempotent callback: rev=%d hist=%d repack=%s",
			updated.Revision, len(updated.MergeHistory), updated.RepackStatus)
	}

	// 原包正在重打包时，下载接口应返回 409 Conflict
	dlReq := httptest.NewRequest(http.MethodGet, "/api/archives/arc_append_001/download", nil)
	dlReq.Header.Set("Authorization", "Bearer "+loginResp.Token)
	dlRec := httptest.NewRecorder()
	server.handleArchiveItem(dlRec, dlReq)
	if dlRec.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict during repack, got %d: %s", dlRec.Code, dlRec.Body.String())
	}
}
