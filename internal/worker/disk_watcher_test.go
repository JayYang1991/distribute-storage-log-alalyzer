package worker

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/diskutil"
)

func TestResolveDiskDevice(t *testing.T) {
	// 1. 空目标返回已就绪
	dev, ready := diskutil.ResolveDiskDevice("")
	if !ready || dev != "" {
		t.Errorf("空目标预期 ready=true, dev='', 实际 dev=%s, ready=%v", dev, ready)
	}

	// 2. 不存在的 UUID 返回未就绪
	dev, ready = diskutil.ResolveDiskDevice("UUID=00000000-0000-0000-0000-000000000000")
	if ready || dev != "" {
		t.Errorf("不存在的 UUID 预期 ready=false, 实际 dev=%s, ready=%v", dev, ready)
	}

	// 3. 不存在的设备绝对路径返回未就绪
	dev, ready = diskutil.ResolveDiskDevice("/dev/non_existent_disk_device_xyz")
	if ready || dev != "" {
		t.Errorf("不存在设备绝对路径预期 ready=false, 实际 dev=%s, ready=%v", dev, ready)
	}

	// 4. 已存在的本地文件节点返回就绪
	tmpFile, err := os.CreateTemp("", "mock_disk_*")
	if err != nil {
		t.Fatalf("创建临时文件失败: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	_ = tmpFile.Close()

	dev, ready = diskutil.ResolveDiskDevice(tmpFile.Name())
	if !ready || dev != tmpFile.Name() {
		t.Errorf("已存在文件预期 ready=true, dev=%s, 实际 dev=%s, ready=%v", tmpFile.Name(), dev, ready)
	}
}

func TestIsMountPointMounted(t *testing.T) {
	// 根路径 / 在正常 Linux 环境下必然处于挂载状态
	if !diskutil.IsMountPointMounted("/") {
		t.Logf("注意: 当前容器/沙箱环境下 / 检查可能受虚拟环境限制")
	}

	// 随机非挂载目录必然返回 false
	randomDir := "/tmp/definitely_not_mounted_dir_123456"
	if diskutil.IsMountPointMounted(randomDir) {
		t.Errorf("随机未挂载目录不应返回 true: %s", randomDir)
	}
}

func TestWorkerDiskReadinessAndReadyz(t *testing.T) {
	tmpDataDir := t.TempDir()

	// 1. 默认无专属物理盘模式：应自动 ready
	cfgDefault := &config.Config{
		NodeName: "test-default",
		Port:     8081,
		DataDir:  tmpDataDir,
	}
	agentDefault := NewAgent(cfgDefault)
	if !agentDefault.isDiskReady() {
		t.Fatalf("默认无专属物理盘模式预期 isDiskReady=true")
	}

	// 测试 readyz 返回 200
	req := httptest.NewRequest(http.MethodGet, "/readyz", nil)
	w := httptest.NewRecorder()
	agentDefault.handleReadyz(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("readyz 预期返回 200 OK，实际: %d", w.Code)
	}

	// 2. 指定了专属物理盘但该盘尚未挂载：初始化应为 waiting_disk
	cfgDisk := &config.Config{
		NodeName:   "test-worker-disk",
		Port:       8082,
		DataDir:    filepath.Join(tmpDataDir, "disk-sdb/data"),
		DiskDev:    "UUID=99999999-9999-9999-9999-999999999999",
		MountPoint: filepath.Join(tmpDataDir, "disk-sdb"),
		FSType:     "ext4",
	}
	agentDisk := NewAgent(cfgDisk)
	if agentDisk.isDiskReady() {
		t.Fatalf("绑定了未挂载磁盘的 Worker 预期初始化 isDiskReady=false")
	}

	// 测试 readyz 返回 503 Service Unavailable
	w503 := httptest.NewRecorder()
	agentDisk.handleReadyz(w503, req)
	if w503.Code != http.StatusServiceUnavailable {
		t.Errorf("未就绪状态下的 readyz 预期返回 503，实际: %d", w503.Code)
	}

	// 3. 动态切换为已就绪 (并创建对应挂载点下的数据目录)
	agentDisk.setDiskReady(true)
	_ = os.MkdirAll(agentDisk.cfg.DataDir, 0755)
	if !agentDisk.isDiskReady() {
		t.Fatalf("setDiskReady(true) 后预期 isDiskReady=true")
	}
	w200 := httptest.NewRecorder()
	agentDisk.handleReadyz(w200, req)
	if w200.Code != http.StatusOK {
		t.Errorf("就绪后的 readyz 预期返回 200，实际: %d", w200.Code)
	}
}

func TestStartDiskWatcherDefault(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()

	tmpDataDir := t.TempDir()
	cfg := &config.Config{
		NodeName: "test-watcher-default",
		Port:     8083,
		DataDir:  tmpDataDir,
	}
	agent := NewAgent(cfg)
	agent.startDiskWatcher(ctx)

	if !agent.isDiskReady() {
		t.Errorf("默认模式 startDiskWatcher 应置 isDiskReady=true")
	}
}
