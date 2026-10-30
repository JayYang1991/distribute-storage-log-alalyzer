package diskutil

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

// ResolveDiskDevice 解析并探测绑定的磁盘设备，支持 UUID=、/dev/disk/by-id/、/dev/disk/by-uuid/ 与普通绝对路径
// 返回对应的底层物理设备路径及当前是否已就绪 (ready)
func ResolveDiskDevice(target string) (string, bool) {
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

	// 2. 若配置为 /dev/disk/by-id/... 或 /dev/disk/by-uuid/... 硬件唯一标识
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

// IsMountPointMounted 检查指定挂载点是否已挂载
func IsMountPointMounted(mountPoint string) bool {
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
		// 标准 /proc/mounts 格式: <spec> <file> <vfstype> <mntops> <freq> <passno>
		// 在部分容器化沙箱环境下，spec 字段可能为空字符串或前置空格（如 " / tmpfs ..."），需兼容按空格直接切分与字段切分
		parts := strings.Split(line, " ")
		if len(parts) >= 2 && filepath.Clean(parts[1]) == cleanMP {
			return true
		}
		fields := strings.Fields(line)
		if len(fields) >= 1 && filepath.Clean(fields[0]) == cleanMP {
			return true
		}
		if len(fields) >= 2 && filepath.Clean(fields[1]) == cleanMP {
			return true
		}
	}
	return false
}

// ExecuteMount 执行安全挂载操作
func ExecuteMount(targetDev, realDev, mountPoint, fsType string) error {
	if err := os.MkdirAll(mountPoint, 0755); err != nil {
		return fmt.Errorf("创建挂载目录失败: %w", err)
	}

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

	if !IsMountPointMounted(mountPoint) {
		return fmt.Errorf("执行挂载命令后 /proc/mounts 中仍未检测到挂载点 %s", mountPoint)
	}

	return nil
}

// EnsureDiskReadyAndMounted 同步等待磁盘设备出现并完成挂载（Manager 在初始化存储前调用）
func EnsureDiskReadyAndMounted(ctx context.Context, targetDev, mountPoint, fsType string, timeout time.Duration) error {
	if targetDev == "" || mountPoint == "" {
		return nil
	}

	if IsMountPointMounted(mountPoint) {
		log.Printf("[DiskUtil] 专用挂载点已处于挂载状态: %s", mountPoint)
		return nil
	}

	if fsType == "" {
		fsType = "ext4"
	}

	log.Printf("[DiskUtil] 正在探测目标存储盘设备: %s (挂载点: %s, 超时限制: %v)...", targetDev, mountPoint, timeout)

	ctxTimeout, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()

	// 立即试探一次
	if realDev, ready := ResolveDiskDevice(targetDev); ready {
		log.Printf("[DiskUtil] 目标磁盘设备已就绪 (%s -> %s)，正在执行挂载至 %s...", targetDev, realDev, mountPoint)
		if err := ExecuteMount(targetDev, realDev, mountPoint, fsType); err == nil {
			log.Printf("[DiskUtil] ✔ 目标磁盘挂载成功: %s -> %s", realDev, mountPoint)
			return nil
		} else {
			log.Printf("[DiskUtil] 初次挂载失败: %v，将继续重试...", err)
		}
	}

	for {
		select {
		case <-ctxTimeout.Done():
			return fmt.Errorf("等待磁盘设备 %s 就绪并挂载至 %s 超时 (%v): %w", targetDev, mountPoint, timeout, ctxTimeout.Err())
		case <-ticker.C:
			if IsMountPointMounted(mountPoint) {
				log.Printf("[DiskUtil] ✔ 专用挂载点已检测到挂载: %s", mountPoint)
				return nil
			}

			realDev, ready := ResolveDiskDevice(targetDev)
			if !ready {
				continue
			}

			if err := ExecuteMount(targetDev, realDev, mountPoint, fsType); err != nil {
				log.Printf("[DiskUtil] 尝试挂载磁盘 %s 失败: %v, 稍后重试...", realDev, err)
			} else {
				log.Printf("[DiskUtil] ✔ 目标磁盘自动挂载成功: %s -> %s", realDev, mountPoint)
				return nil
			}
		}
	}
}
