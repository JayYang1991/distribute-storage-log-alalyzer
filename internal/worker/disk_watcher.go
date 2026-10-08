package worker

import (
	"context"
	"log"
	"os"
	"time"

	"dist-log-analyzer/internal/diskutil"
)


// isDiskReady 判断 Worker 绑定的物理磁盘当前是否就绪
func (a *Agent) isDiskReady() bool {
	a.diskMu.RLock()
	defer a.diskMu.RUnlock()
	return a.diskReady
}

// setDiskReady 设置磁盘就绪状态
func (a *Agent) setDiskReady(ready bool) {
	a.diskMu.Lock()
	defer a.diskMu.Unlock()
	a.diskReady = ready
}

// startDiskWatcher 启动磁盘就绪探测与动态自动挂载管理协程
func (a *Agent) startDiskWatcher(ctx context.Context) {
	// 若未指定物理盘或挂载点，说明工作在默认普通目录模式，默认磁盘永远就绪
	if a.cfg.DiskDev == "" && a.cfg.MountPoint == "" {
		a.setDiskReady(true)
		_ = os.MkdirAll(a.cfg.DataDir, 0755)
		return
	}

	targetDev := a.cfg.DiskDev
	mountPoint := a.cfg.MountPoint
	fsType := a.cfg.FSType
	if fsType == "" {
		fsType = "ext4"
	}

	// 立即执行一次初始检查
	if diskutil.IsMountPointMounted(mountPoint) {
		a.setDiskReady(true)
		_ = os.MkdirAll(a.cfg.DataDir, 0755)
		log.Printf("[Worker Disk Watcher] 目标挂载点已处于挂载状态: %s (数据目录: %s)", mountPoint, a.cfg.DataDir)
	} else {
		log.Printf("[Worker Disk Watcher] 启动磁盘就绪守护: 监控设备 %s -> 挂载点 %s", targetDev, mountPoint)
	}

	ticker := time.NewTicker(2 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			// 1. 检查挂载点是否已经挂载
			if diskutil.IsMountPointMounted(mountPoint) {
				if !a.isDiskReady() {
					a.setDiskReady(true)
					_ = os.MkdirAll(a.cfg.DataDir, 0755)
					log.Printf("[Worker Disk Watcher] ✔ 目标磁盘挂载点已就绪: %s -> 业务节点恢复正常状态", mountPoint)
				}
				continue
			}

			// 2. 未挂载状态：探测目标设备是否已就绪
			realDev, ready := diskutil.ResolveDiskDevice(targetDev)
			if !ready {
				if a.isDiskReady() {
					a.setDiskReady(false)
					log.Printf("[Worker Disk Watcher] ⚠️ 目标磁盘设备 %s 离线或尚未就绪，挂载点 %s 未就绪 (等待设备出现...)", targetDev, mountPoint)
				}
				continue
			}

			// 3. 设备已就绪但未挂载：执行动态挂载
			log.Printf("[Worker Disk Watcher] ⚡ 探测到目标磁盘已就绪 (%s -> 实际设备: %s)，正在执行自动挂载至 %s...", targetDev, realDev, mountPoint)
			if err := diskutil.ExecuteMount(targetDev, realDev, mountPoint, fsType); err != nil {
				log.Printf("[Worker Disk Watcher] ❌ 自动挂载失败: %v, 将在下次轮询重试", err)
				a.setDiskReady(false)
			} else {
				a.setDiskReady(true)
				_ = os.MkdirAll(a.cfg.DataDir, 0755)
				log.Printf("[Worker Disk Watcher] 🎉 磁盘自动挂载成功: %s -> %s (数据目录: %s)", realDev, mountPoint, a.cfg.DataDir)
			}
		}
	}
}
