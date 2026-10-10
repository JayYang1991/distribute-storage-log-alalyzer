package manager

import (
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"dist-log-analyzer/internal/worker"
)

func TestReExtractArchive_DispatchesToStorageWorker(t *testing.T) {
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
	adminToken := "tok_admin_reextract"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{ID: "u_admin", Username: "admin", Role: model.RoleAdmin})

	var receivedReq worker.AnalyzeTaskRequest
	mockWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/worker/tasks/analyze" {
			_ = json.NewDecoder(r.Body).Decode(&receivedReq)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status":       "ready",
				"category":     "Ceph",
				"total_lines":  150,
				"extract_path": "/data/worker-storage/data/users/admin/extracted/arc_remote_001",
				"files": []*model.LogFileItem{
					{RelativePath: "ceph.log", LineCount: 150},
				},
				"report": &model.DiagnosisReport{
					ArchiveID:   receivedReq.ArchiveID,
					UserID:      receivedReq.UserID,
					ArchiveName: receivedReq.Filename,
					Category:    "Ceph",
					HealthScore: 90,
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockWorker.Close()

	u := strings.TrimPrefix(mockWorker.URL, "http://")
	host, portStr, _ := net.SplitHostPort(u)
	port, _ := strconv.Atoi(portStr)

	workerNode := &model.Node{
		ID:            "worker_81",
		Name:          "Worker-81",
		IP:            host,
		Port:          port,
		Role:          "worker",
		Status:        "online",
		LastHeartbeat: time.Now(),
		Resource: model.SystemResource{
			DiskUsedMB: 100,
			DiskFreeMB: 50000,
		},
	}
	_ = st.SaveNode(workerNode)

	archiveName := "DataCollect_10.191.1.81_20260604105816.7z"
	arc := &model.LogArchive{
		ID:              "arc_remote_001",
		UserID:          "u_admin",
		Username:        "admin",
		Filename:        archiveName,
		Category:        "Generic",
		Status:          "ready",
		StorageNodeID:   workerNode.ID,
		StorageNodeName: workerNode.Name,
		StorageNodeIP:   workerNode.IP,
		StorageNodePort: workerNode.Port,
		ExtractPath:     "/data/worker-storage/data/users/admin/extracted/arc_remote_001",
	}
	_ = st.SaveArchive(arc)

	// 发起重新解压请求
	req := httptest.NewRequest(http.MethodPost, "/api/archives/arc_remote_001/re-extract", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	srv.handleArchiveItem(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("re-extract 请求预期 200，实际返回 %d: %s", w.Code, w.Body.String())
	}

	// 等待调度器异步执行完成
	var updatedArc *model.LogArchive
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		updatedArc, _ = st.GetArchive("arc_remote_001")
		if updatedArc != nil && updatedArc.Status == "ready" {
			break
		}
	}

	if updatedArc == nil || updatedArc.Status != "ready" {
		t.Fatalf("重新解压后归档状态预期为 ready，实际为 %v, err: %s", updatedArc, updatedArc.ErrorMsg)
	}

	// 校验 Manager 未将自身的本地数据目录作为 archivePath 传给远程 Worker
	if strings.Contains(receivedReq.ArchivePath, managerTmpDir) {
		t.Errorf("Manager 错误地将本地临时数据目录 %s 传给了 Worker: %s", managerTmpDir, receivedReq.ArchivePath)
	}

	// 校验 Worker 真实的 extract_path 被正确回写到归档记录中，而非 Manager 本地路径
	if updatedArc.ExtractPath != "/data/worker-storage/data/users/admin/extracted/arc_remote_001" {
		t.Errorf("预期归档 ExtractPath 为 Worker 存储路径，实际为: %s", updatedArc.ExtractPath)
	}
}

func TestReExtractArchive_PollutedExtractPathHealing(t *testing.T) {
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
	adminToken := "tok_admin_healing"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{ID: "u_admin", Username: "admin", Role: model.RoleAdmin})

	var receivedReq worker.AnalyzeTaskRequest
	mockWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/worker/tasks/analyze" {
			_ = json.NewDecoder(r.Body).Decode(&receivedReq)
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]interface{}{
				"status":       "ready",
				"category":     "Ceph",
				"total_lines":  200,
				"extract_path": "/data/dist-log-worker/data/users/admin/extracted/arc_polluted_002",
				"files": []*model.LogFileItem{
					{RelativePath: "ceph.log", LineCount: 200},
				},
				"report": &model.DiagnosisReport{
					ArchiveID:   receivedReq.ArchiveID,
					UserID:      receivedReq.UserID,
					ArchiveName: receivedReq.Filename,
					Category:    "Ceph",
					HealthScore: 95,
				},
			})
			return
		}
		http.NotFound(w, r)
	}))
	defer mockWorker.Close()

	u := strings.TrimPrefix(mockWorker.URL, "http://")
	host, portStr, _ := net.SplitHostPort(u)
	port, _ := strconv.Atoi(portStr)

	workerNode := &model.Node{
		ID:            "worker_healing",
		Name:          "Worker-Healing",
		IP:            host,
		Port:          port,
		Role:          "worker",
		Status:        "online",
		LastHeartbeat: time.Now(),
		Resource: model.SystemResource{
			DiskUsedMB: 50,
			DiskFreeMB: 50000,
		},
	}
	_ = st.SaveNode(workerNode)

	// 模拟由于旧版本 bug 被污染为 Manager 目录的记录
	pollutedPath := "/data/dist-log-manager/data/users/admin/archives/DataCollect_10.191.1.81_20260604105816.7z"
	arc := &model.LogArchive{
		ID:              "arc_polluted_002",
		UserID:          "u_admin",
		Username:        "admin",
		Filename:        "DataCollect_10.191.1.81_20260604105816.7z",
		Category:        "Generic",
		Status:          "failed",
		ErrorMsg:        fmt.Sprintf("解压失败: 解压缩失败: open %s: no such file or directory", pollutedPath),
		StorageNodeID:   workerNode.ID,
		StorageNodeName: workerNode.Name,
		StorageNodeIP:   workerNode.IP,
		StorageNodePort: workerNode.Port,
		ExtractPath:     pollutedPath,
	}
	_ = st.SaveArchive(arc)

	// 触发重新解压
	req := httptest.NewRequest(http.MethodPost, "/api/archives/arc_polluted_002/re-extract", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	srv.handleArchiveItem(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("re-extract 请求预期 200，实际返回 %d: %s", w.Code, w.Body.String())
	}

	// 等待自愈完成
	var updatedArc *model.LogArchive
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		updatedArc, _ = st.GetArchive("arc_polluted_002")
		if updatedArc != nil && updatedArc.Status == "ready" {
			break
		}
	}

	if updatedArc == nil || updatedArc.Status != "ready" {
		t.Fatalf("自愈重新解压后归档状态预期为 ready，实际为 %v, err: %s", updatedArc, updatedArc.ErrorMsg)
	}

	// 校验被污染的 manager 路径已被完全修复为 Worker 真实路径
	if updatedArc.ExtractPath != "/data/dist-log-worker/data/users/admin/extracted/arc_polluted_002" {
		t.Errorf("预期自愈后的 ExtractPath 为 Worker 存储路径，实际为: %s", updatedArc.ExtractPath)
	}
	if updatedArc.ErrorMsg != "" {
		t.Errorf("预期 ErrorMsg 为空，实际为: %s", updatedArc.ErrorMsg)
	}
}

func TestReExtractArchive_RemoteFailureNoBogusManagerDegradation(t *testing.T) {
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
	adminToken := "tok_admin_fail"
	srv.sessions.Store(adminToken, "admin")
	_ = st.SaveUser(&model.User{ID: "u_admin", Username: "admin", Role: model.RoleAdmin})

	// 模拟 Worker 返回解压真实错误
	mockWorker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/worker/tasks/analyze" {
			http.Error(w, "worker decompression error: crc checksum mismatch", http.StatusInternalServerError)
			return
		}
		http.NotFound(w, r)
	}))
	defer mockWorker.Close()

	u := strings.TrimPrefix(mockWorker.URL, "http://")
	host, portStr, _ := net.SplitHostPort(u)
	port, _ := strconv.Atoi(portStr)

	workerNode := &model.Node{
		ID:            "worker_fail_node",
		Name:          "Worker-Fail",
		IP:            host,
		Port:          port,
		Role:          "worker",
		Status:        "online",
		LastHeartbeat: time.Now(),
		Resource: model.SystemResource{
			DiskUsedMB: 50,
			DiskFreeMB: 50000,
		},
	}
	_ = st.SaveNode(workerNode)

	arc := &model.LogArchive{
		ID:              "arc_fail_003",
		UserID:          "u_admin",
		Username:        "admin",
		Filename:        "corrupted.tar.gz",
		Category:        "Generic",
		Status:          "ready",
		StorageNodeID:   workerNode.ID,
		StorageNodeName: workerNode.Name,
		StorageNodeIP:   workerNode.IP,
		StorageNodePort: workerNode.Port,
		ExtractPath:     "/data/worker-storage/data/users/admin/extracted/arc_fail_003",
	}
	_ = st.SaveArchive(arc)

	// 触发重新解压
	req := httptest.NewRequest(http.MethodPost, "/api/archives/arc_fail_003/re-extract", nil)
	req.Header.Set("Authorization", "Bearer "+adminToken)
	w := httptest.NewRecorder()
	srv.handleArchiveItem(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("re-extract 请求预期 200，实际返回 %d: %s", w.Code, w.Body.String())
	}

	// 等待执行完成 (预期失败并保留 Worker 真实错误)
	var updatedArc *model.LogArchive
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
		updatedArc, _ = st.GetArchive("arc_fail_003")
		if updatedArc != nil && updatedArc.Status == "failed" {
			break
		}
	}

	if updatedArc == nil || updatedArc.Status != "failed" {
		t.Fatalf("预期状态为 failed，实际为: %v", updatedArc)
	}

	// 关键断言：禁止出现因为 Manager 本地降级而导致的 "open /data/dist-log-manager/... no such file or directory" 假错误
	if strings.Contains(updatedArc.ErrorMsg, "no such file or directory") {
		t.Errorf("不应报错 Manager 本地找不到文件错误，但实际错误为: %s", updatedArc.ErrorMsg)
	}
	if !strings.Contains(updatedArc.ErrorMsg, "crc checksum mismatch") {
		t.Errorf("预期保留 Worker 真实错误 (crc checksum mismatch)，实际为: %s", updatedArc.ErrorMsg)
	}
}
