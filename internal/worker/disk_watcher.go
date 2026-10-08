package worker

import (
	"context"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

// resolveDiskDevice 解析并探测绑定的磁盘设备，支持 UUID=、/dev/disk/by-id/ 与普通路径
// 返回对应的底层物理设备路径及当前是否已就绪 (ready)
func resolveDiskDevice(target string) (string, bool) {
	if target == "" {
		return "", true
	}

	// 1. 若配置为 UUID=xxxx 唯一标识格式
	if strings.HasPrefix(target, "UUID=") {
		uuidVal := strings.TrimPrefix(target, "UUID=")

		// 途径 A: 优先检查 /dev/disk/by-uuid/<uuid> 软链接
		byUUIDPath := filepath.Join("/dev/disk/by-uuid", uuidVal)
		if realDev, err := filepath.EvalSymlinks(byUUIDPath); err == nil && realDev != "" {
			return realDev, true
		}
		if _, err := os.Stat(byUUIDPath); err == nil {
			return byUUIDPath, true
		}

		// 途径 B: 通过 blkid 反查设备
		if out, err := exec.Command("blkid", "-t", target, "-o", "device").Output(); err == nil {
			dev := strings.TrimSpace(string(out))
			if dev != "" {
				return dev, true
			}
		}

		// 途径 C: 通过 findfs 反查设备
		if out, err := exec.Command("findfs", target).Output(); err == nil {
			dev := strings.TrimSpace(string(out))
			if dev != "" {
				return dev, true
			}
		}

		return "", false
	}

	// 2. 若配置为 /dev/disk/by-id/... 硬件唯一标识
	if strings.HasPrefix(target, "/dev/disk/") {
		if realDev, err := filepath.EvalSymlinks(target); err == nil && realDev != "" {
			return realDev, true
		}
		if _, err := os.Stat(target); err == nil {
			return target, true
		}
		return "", false
	}

	// 3. 兜底传统绝对路径，例如 /dev/sdb
	if _, err := os.Stat(target); err == nil {
		return target, true
	}

	return "", false
}

// isMountPointMounted 检查指定挂载点是否已挂载
func isMountPointMounted(mountPoint string) bool {
	if mountPoint == "" {
		return false
	}
	cleanMP := filepath.Clean(mountPoint)

	// 查询 /proc/mounts
	content, err := os.ReadFile("/proc/mounts")
	if err != nil {
		// 回退使用 findmnt 命令
		if out, err := exec.Command("findmnt", "-n", "-o", "TARGET", cleanMP).Output(); err == nil {
			return strings.TrimSpace(string(out)) == cleanMP
		}
		return false
	}

	for _, line := range strings.Split(string(content), "\n") {
		fields := strings.Fields(line)
		if len(fields) >= 2 && filepath.Clean(fields[1]) == cleanMP {
			return true
		}
	}
	return false
}

// executeMount 执行安全挂载操作
func executeMount(targetDev, realDev, mountPoint, fsType string) error {
	_ = os.MkdirAll(mountPoint, 0755)

	mountOpts := "defaults,noatime"
	if strings.ToLower(fsType) == "xfs" {
		mountOpts = "defaults,noatime,allocsize=64M"
	}

	// 优先使用真实设备路径挂载，若真实路径为空则使用 targetDev
	devToMount := realDev
	if devToMount == "" {
		devToMount = targetDev
	}

	// 尝试带参数挂载
	cmd := exec.Command("mount", "-o", mountOpts, devToMount, mountPoint)
	if out, err := cmd.CombinedOutput(); err != nil {
		// 回退尝试不带特殊参数的通用挂载
		fallbackCmd := exec.Command("mount", devToMount, mountPoint)
		if fbOut, fbErr := fallbackCmd.CombinedOutput(); fbErr != nil {
			return fmt.Errorf("挂载失败: %s (原错误: %s)", strings.TrimSpace(string(fbOut)), strings.TrimSpace(string(out)))
		}
	}

	if !isMountPointMounted(mountPoint) {
		return fmt.Errorf("执行挂载命令后 /proc/mounts 中仍未检测到挂载点 %s", mountPoint)
	}

	return nil
}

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
	if isMountPointMounted(mountPoint) {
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
			if isMountPointMounted(mountPoint) {
				if !a.isDiskReady() {
					a.setDiskReady(true)
					_ = os.MkdirAll(a.cfg.DataDir, 0755)
					log.Printf("[Worker Disk Watcher] ✔ 目标磁盘挂载点已就绪: %s -> 业务节点恢复正常状态", mountPoint)
				}
				continue
			}

			// 2. 未挂载状态：探测目标设备是否已就绪
			realDev, ready := resolveDiskDevice(targetDev)
			if !ready {
				if a.isDiskReady() {
					a.setDiskReady(false)
					log.Printf("[Worker Disk Watcher] ⚠️ 目标磁盘设备 %s 离线或尚未就绪，挂载点 %s 未就绪 (等待设备出现...)", targetDev, mountPoint)
				}
				continue
			}

			// 3. 设备已就绪但未挂载：执行动态挂载
			log.Printf("[Worker Disk Watcher] ⚡ 探测到目标磁盘已就绪 (%s -> 实际设备: %s)，正在执行自动挂载至 %s...", targetDev, realDev, mountPoint)
			if err := executeMount(targetDev, realDev, mountPoint, fsType); err != nil {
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
