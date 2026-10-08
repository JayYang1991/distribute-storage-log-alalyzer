package worker

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

type mockAlarmServer struct {
	mu      sync.Mutex
	reports []model.AlarmReportReq
}

func (m *mockAlarmServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/api/alarms/report" {
		var req model.AlarmReportReq
		if err := json.NewDecoder(r.Body).Decode(&req); err == nil {
			m.mu.Lock()
			m.reports = append(m.reports, req)
			m.mu.Unlock()
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"status":"ok"}`))
			return
		}
	}
	w.WriteHeader(http.StatusBadRequest)
}

func (m *mockAlarmServer) getReports() []model.AlarmReportReq {
	m.mu.Lock()
	defer m.mu.Unlock()
	res := make([]model.AlarmReportReq, len(m.reports))
	copy(res, m.reports)
	return res
}

func (m *mockAlarmServer) clearReports() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.reports = nil
}

func TestAgent_CheckSelfHealth_DiskFullAndResolve(t *testing.T) {
	mockServer := &mockAlarmServer{}
	ts := httptest.NewServer(mockServer)
	defer ts.Close()

	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.NodeName = "test-node-1"
	cfg.DataDir = tmpDir
	cfg.ManagerURL = ts.URL
	cfg.ClusterToken = "test-token"

	agent := NewAgent(cfg)

	// 1. Simulate DiskFree < 1024MB -> DISK_FULL alarm reported
	resDiskFull := model.SystemResource{
		DiskTotalMB: 100000,
		DiskUsedMB:  99500,
		DiskFreeMB:  500, // < 1024 MB
	}
	agent.checkSelfHealth(resDiskFull)

	reports := mockServer.getReports()
	foundDiskFull := false
	for _, r := range reports {
		if r.AlarmType == model.AlarmTypeDiskFull && r.Action != "resolve" {
			foundDiskFull = true
			if r.Severity != model.SeverityCritical {
				t.Errorf("expected severity CRITICAL, got %s", r.Severity)
			}
		}
	}
	if !foundDiskFull {
		t.Fatalf("expected DISK_FULL alarm report, got %+v", reports)
	}

	mockServer.clearReports()

	// 2. Simulate DiskFree recovered to > 2048MB -> resolve alarm reported
	resDiskRecovered := model.SystemResource{
		DiskTotalMB: 100000,
		DiskUsedMB:  90000,
		DiskFreeMB:  10000, // > 2048 MB
	}
	agent.checkSelfHealth(resDiskRecovered)

	reports = mockServer.getReports()
	foundResolve := false
	for _, r := range reports {
		if r.AlarmType == model.AlarmTypeDiskFull && r.Action == "resolve" {
			foundResolve = true
		}
	}
	if !foundResolve {
		t.Fatalf("expected DISK_FULL resolve action, got %+v", reports)
	}
}

func TestAgent_CheckSelfHealth_MemoryHighAndResolve(t *testing.T) {
	mockServer := &mockAlarmServer{}
	ts := httptest.NewServer(mockServer)
	defer ts.Close()

	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.NodeName = "test-node-mem"
	cfg.DataDir = tmpDir
	cfg.ManagerURL = ts.URL

	agent := NewAgent(cfg)

	// 1. Simulate MemUsage > 92% -> HIGH_MEMORY alarm reported
	resMemHigh := model.SystemResource{
		MemTotalMB: 10000,
		MemUsedMB:  9500, // 95% > 92%
		DiskFreeMB: 5000, // Healthy disk
	}
	agent.checkSelfHealth(resMemHigh)

	reports := mockServer.getReports()
	foundMemHigh := false
	for _, r := range reports {
		if r.AlarmType == model.AlarmTypeHighMemory && r.Action != "resolve" {
			foundMemHigh = true
			if r.Severity != model.SeverityWarning {
				t.Errorf("expected severity WARNING, got %s", r.Severity)
			}
		}
	}
	if !foundMemHigh {
		t.Fatalf("expected HIGH_MEMORY alarm report, got %+v", reports)
	}

	mockServer.clearReports()

	// 2. Simulate MemUsage back down to < 80% -> resolve alarm reported
	resMemRecovered := model.SystemResource{
		MemTotalMB: 10000,
		MemUsedMB:  7000, // 70% < 80%
		DiskFreeMB: 5000,
	}
	agent.checkSelfHealth(resMemRecovered)

	reports = mockServer.getReports()
	foundResolve := false
	for _, r := range reports {
		if r.AlarmType == model.AlarmTypeHighMemory && r.Action == "resolve" {
			foundResolve = true
		}
	}
	if !foundResolve {
		t.Fatalf("expected HIGH_MEMORY resolve action, got %+v", reports)
	}
}

func TestAgent_CheckSelfHealth_ReadOnlyDisk(t *testing.T) {
	mockServer := &mockAlarmServer{}
	ts := httptest.NewServer(mockServer)
	defer ts.Close()

	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.NodeName = "test-node-disk"
	cfg.DataDir = tmpDir
	cfg.ManagerURL = ts.URL

	agent := NewAgent(cfg)

	// 1. Normal writable disk -> verify .write_health.marker created and resolve triggered
	agent.checkSelfHealth(model.SystemResource{DiskFreeMB: 5000, MemTotalMB: 1000, MemUsedMB: 500})
	markerPath := filepath.Join(tmpDir, ".write_health.marker")
	if data, err := os.ReadFile(markerPath); err != nil || string(data) != "ok\n" {
		t.Errorf("expected marker file with 'ok\\n', got %s, err: %v", string(data), err)
	}

	reports := mockServer.getReports()
	foundResolve := false
	for _, r := range reports {
		if r.AlarmType == model.AlarmTypeDiskReadOnly && r.Action == "resolve" {
			foundResolve = true
		}
	}
	if !foundResolve {
		t.Errorf("expected DISK_READONLY resolve action for normal disk, got %+v", reports)
	}

	mockServer.clearReports()

	// 2. Make directory read-only (or point DataDir to non-existent uncreatable path)
	readOnlyDir := filepath.Join(tmpDir, "readonly_dir")
	if err := os.Mkdir(readOnlyDir, 0555); err != nil {
		t.Fatalf("failed to create dir: %v", err)
	}
	defer os.Chmod(readOnlyDir, 0755)

	agent.cfg.DataDir = readOnlyDir
	// Reset lastDiskCheck so check runs immediately
	agent.lastDiskCheck = time.Time{}

	// If root, 0555 might still allow writing, so check if we can write; if root, use an invalid path
	testFile := filepath.Join(readOnlyDir, "test.tmp")
	if err := os.WriteFile(testFile, []byte("x"), 0644); err == nil {
		// running as root, make DataDir a regular file so OpenFile fails
		fakeFileDir := filepath.Join(tmpDir, "fake_dir_file")
		_ = os.WriteFile(fakeFileDir, []byte("i am a file"), 0644)
		agent.cfg.DataDir = fakeFileDir
	}

	agent.checkSelfHealth(model.SystemResource{DiskFreeMB: 5000, MemTotalMB: 1000, MemUsedMB: 500})

	reports = mockServer.getReports()
	foundDiskReadOnly := false
	for _, r := range reports {
		if r.AlarmType == model.AlarmTypeDiskReadOnly && r.Action != "resolve" {
			foundDiskReadOnly = true
			if r.Severity != model.SeverityCritical {
				t.Errorf("expected severity CRITICAL for readonly disk, got %s", r.Severity)
			}
		}
	}
	if !foundDiskReadOnly {
		t.Fatalf("expected DISK_READONLY alarm report, got %+v", reports)
	}
}

func TestAgent_DiskNotReady_CapacityAndAlarm(t *testing.T) {
	mockServer := &mockAlarmServer{}
	ts := httptest.NewServer(mockServer)
	defer ts.Close()

	tmpDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.NodeName = "test-worker-disk"
	cfg.DataDir = tmpDir
	cfg.DiskDev = "/dev/sdz"
	cfg.MountPoint = "/data/dist-log-storage/disk-sdz"
	cfg.ManagerURL = ts.URL
	cfg.ClusterToken = "test-token"

	agent := NewAgent(cfg)
	// 初始状态下物理盘未就绪 (未挂载)
	agent.setDiskReady(false)

	// 1. 验证容量采集防穿透：必须返回 0，禁止读取系统盘
	total, used, free := agent.getDiskCapacity()
	if total != 0 || used != 0 || free != 0 {
		t.Fatalf("expected 0 capacity when disk is not ready, got total=%d used=%d free=%d", total, used, free)
	}

	sysRes := agent.collectSystemResource()
	if sysRes.DiskTotalMB != 0 || sysRes.DiskFreeMB != 0 {
		t.Fatalf("expected 0 MB in collectSystemResource when disk not ready, got total=%d free=%d", sysRes.DiskTotalMB, sysRes.DiskFreeMB)
	}

	// 2. 验证健康检查上报未就绪告警
	agent.checkSelfHealth(sysRes)
	reports := mockServer.getReports()
	foundAlarm := false
	for _, r := range reports {
		if r.AlarmType == model.AlarmTypeDiskReadOnly && r.Action != "resolve" {
			foundAlarm = true
		}
	}
	if !foundAlarm {
		t.Fatalf("expected alarm for unmounted disk, got %+v", reports)
	}

	mockServer.clearReports()

	// 3. 模拟磁盘挂载就绪后，恢复正常采集并自愈消警
	agent.setDiskReady(true)
	total, _, _ = agent.getDiskCapacity()
	if total <= 0 {
		t.Fatalf("expected positive capacity when disk is ready on tmpDir, got %d", total)
	}

	agent.checkSelfHealth(model.SystemResource{DiskFreeMB: 10000, MemTotalMB: 1000, MemUsedMB: 500})
	reports = mockServer.getReports()
	foundResolve := false
	for _, r := range reports {
		if r.AlarmType == model.AlarmTypeDiskReadOnly && r.Action == "resolve" {
			foundResolve = true
		}
	}
	if !foundResolve {
		t.Fatalf("expected resolve alarm when disk becomes ready, got %+v", reports)
	}
}

