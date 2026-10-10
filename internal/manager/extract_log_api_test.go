package manager

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"dist-log-analyzer/internal/worker"
)

func TestExtractLogAPI_LocalAndDistributed(t *testing.T) {
	managerTmpDir := t.TempDir()

	cfg := config.DefaultConfig()
	cfg.ClusterToken = "test-cluster-token"
	cfg.DataDir = managerTmpDir
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatalf("Failed to create store: %v", err)
	}
	defer st.Close()

	srv := NewServer(cfg, st, http.Dir(managerTmpDir))
	adminToken := "tok_admin_extractlog"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{ID: "u_admin", Username: "admin", Role: model.RoleAdmin})

	// 1. 本地模式测试：Manager 本地生成解压日志
	localArchiveID := "arc_local_test_log"
	localArchive := &model.LogArchive{
		ID:            localArchiveID,
		UserID:        "admin",
		Username:      "admin",
		Filename:      "local_sample.tar.gz",
		Status:        "ready",
		StorageNodeID: "manager_primary",
		UploadTime:    time.Now(),
	}
	_ = st.SaveArchive(localArchive)

	// 使用 worker.NewExtractProcessLogger 在 manager 数据目录写入日志
	logger := worker.NewExtractProcessLogger(managerTmpDir, "admin", localArchiveID)
	logger.StartSection("本地模式解包流水线")
	logger.Info("正在解析 local_sample.tar.gz")
	logger.Success("解包成功完成")
	logger.RecordScriptRun(&model.ExtractScriptExecRecord{
		ScriptID:    "scr_local_01",
		ScriptName:  "本地解包工具",
		Interpreter: "bash",
		Command:     "bash unpack.sh",
		ExitCode:    0,
		Stdout:      "local script success output",
	})

	// 请求 GET /api/archives/{id}/extract-logs
	reqLocal := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/archives/%s/extract-logs", localArchiveID), nil)
	reqLocal.Header.Set("Authorization", "Bearer "+adminToken)
	wLocal := httptest.NewRecorder()
	srv.handleArchiveItem(wLocal, reqLocal)

	if wLocal.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for local extract logs, got: %d, body: %s", wLocal.Code, wLocal.Body.String())
	}

	var localResp model.ArchiveExtractLogResponse
	if err := json.NewDecoder(wLocal.Body).Decode(&localResp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if !strings.Contains(localResp.ExtractLog, "本地模式解包流水线") {
		t.Errorf("expected banner in local ExtractLog, got: %s", localResp.ExtractLog)
	}
	if len(localResp.ScriptRecords) != 1 {
		t.Fatalf("expected 1 script record, got %d", len(localResp.ScriptRecords))
	}
	if localResp.ScriptRecords[0].ScriptName != "本地解包工具" {
		t.Errorf("unexpected script name: %s", localResp.ScriptRecords[0].ScriptName)
	}

	// 2. 分布式模式测试：日志位于远端 Worker，Manager 透明代理拉取
	mockWorkerCalled := false
	mockWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/worker/storage/extract-logs" {
			mockWorkerCalled = true
			token := r.Header.Get("X-Cluster-Token")
			if token != cfg.ClusterToken {
				http.Error(w, "invalid token", http.StatusUnauthorized)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(model.ArchiveExtractLogResponse{
				ArchiveID:  r.URL.Query().Get("archive_id"),
				ExtractLog: "[2026-10-10 12:00:00] [INFO] Worker 远端解压日志流水线",
				ScriptRecords: []*model.ExtractScriptExecRecord{
					{
						ScriptID:   "scr_remote_99",
						ScriptName: "远端集群解压脚本",
						Command:    "python3 unpack.py",
						ExitCode:   0,
						Stdout:     "remote worker script finished",
					},
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockWorker.Close()

	workerHost, workerPortStr, _ := net.SplitHostPort(strings.TrimPrefix(mockWorker.URL, "http://"))
	workerPort, _ := strconv.Atoi(workerPortStr)

	remoteArchiveID := "arc_remote_test_log"
	remoteArchive := &model.LogArchive{
		ID:              remoteArchiveID,
		UserID:          "admin",
		Username:        "admin",
		Filename:        "remote_sample.tar.gz",
		Status:          "ready",
		StorageNodeID:   "worker_node_01",
		StorageNodeName: "存储Worker节点1",
		StorageNodeIP:   workerHost,
		StorageNodePort: workerPort,
		UploadTime:      time.Now(),
	}
	_ = st.SaveArchive(remoteArchive)

	reqRemote := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/archives/%s/extract-logs", remoteArchiveID), nil)
	reqRemote.Header.Set("Authorization", "Bearer "+adminToken)
	wRemote := httptest.NewRecorder()
	srv.handleArchiveItem(wRemote, reqRemote)

	if wRemote.Code != http.StatusOK {
		t.Fatalf("expected 200 OK for remote extract logs, got: %d, body: %s", wRemote.Code, wRemote.Body.String())
	}
	if !mockWorkerCalled {
		t.Errorf("expected mockWorker to be called for remote extract logs")
	}

	var remoteResp model.ArchiveExtractLogResponse
	if err := json.NewDecoder(wRemote.Body).Decode(&remoteResp); err != nil {
		t.Fatalf("failed to decode remote response: %v", err)
	}
	if !strings.Contains(remoteResp.ExtractLog, "Worker 远端解压日志流水线") {
		t.Errorf("expected remote ExtractLog, got: %s", remoteResp.ExtractLog)
	}
	if len(remoteResp.ScriptRecords) != 1 || remoteResp.ScriptRecords[0].ScriptName != "远端集群解压脚本" {
		t.Errorf("unexpected remote script record: %+v", remoteResp.ScriptRecords)
	}

	// 3. 删除归档包联动清理测试
	localLogDir := filepath.Join(managerTmpDir, "users", "admin", "logs", localArchiveID)
	if _, err := os.Stat(localLogDir); err != nil {
		t.Fatalf("expected localLogDir to exist before delete: %v", err)
	}

	err = st.DeleteArchive(localArchiveID, "admin", true)
	if err != nil {
		t.Fatalf("DeleteArchive failed: %v", err)
	}

	if _, err := os.Stat(localLogDir); !os.IsNotExist(err) {
		t.Errorf("expected localLogDir to be deleted after DeleteArchive, but still exists")
	}
}
