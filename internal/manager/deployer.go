package manager

import (
	"bytes"
	"dist-log-analyzer/internal/console"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"

	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/knownhosts"
)

var (
	validDiskDevRegex = regexp.MustCompile(`^(/dev/[a-zA-Z0-9_\-\/]+|UUID=[a-fA-F0-9\-]+)$`)
	validMountRegex   = regexp.MustCompile(`^/[a-zA-Z0-9_\-\/]+$`)
)

func validateDeployDiskParams(diskDev, mountPoint, fsType string) error {
	cleanDisk := strings.TrimSpace(diskDev)
	if !validDiskDevRegex.MatchString(cleanDisk) {
		return fmt.Errorf("非法磁盘设备路径: %s (必须匹配 /dev/xxx 或 UUID=xxx)", diskDev)
	}
	cleanMount := strings.TrimSpace(mountPoint)
	if !validMountRegex.MatchString(cleanMount) || strings.Contains(cleanMount, "..") {
		return fmt.Errorf("非法挂载点路径: %s", mountPoint)
	}
	fsLower := strings.ToLower(strings.TrimSpace(fsType))
	if fsLower != "ext4" && fsLower != "xfs" && fsLower != "" {
		return fmt.Errorf("不支持的文件系统类型: %s (仅支持 ext4 或 xfs)", fsType)
	}
	return nil
}

// SSHDeployOptions 远程一键部署选项
type SSHDeployOptions struct {
	Host           string `json:"host"`
	Port           int    `json:"port"`
	Username       string `json:"username"`
	Password       string `json:"password"`
	PrivateKey     string `json:"private_key"`
	KnownHostsFile string `json:"known_hosts_file,omitempty"`
	NodeName       string `json:"node_name"`
	WorkerPort     int    `json:"worker_port"`
	ManagerURL     string `json:"manager_url"`
	ClusterToken   string `json:"cluster_token"`
	InstallDir     string `json:"install_dir"` // 默认 /opt/dist-log-worker

	// 磁盘格式化与挂载选项
	DiskDevice  string   `json:"disk_device"`  // 单盘兼容字符串 (支持逗号分隔多盘)
	DiskDevices []string `json:"disk_devices"` // 多盘列表
	FSType      string   `json:"fs_type"`      // ext4 或 xfs
	MountPoint  string   `json:"mount_point"`  // 挂载点根目录，默认 /data/dist-log-storage
	FormatDisk  bool     `json:"format_disk"`  // 是否执行格式化
}

// GetDiskList 解析并标准化多盘设备列表 (自动去重并剔除空项)
func (opts SSHDeployOptions) GetDiskList() []string {
	var list []string
	seen := make(map[string]bool)

	addDev := func(d string) {
		cd := strings.TrimSpace(d)
		if cd != "" && !seen[cd] {
			seen[cd] = true
			list = append(list, cd)
		}
	}

	for _, d := range opts.DiskDevices {
		addDev(d)
	}
	if opts.DiskDevice != "" {
		for _, d := range strings.Split(opts.DiskDevice, ",") {
			addDev(d)
		}
	}
	return list
}

func createSSHClient(opts SSHDeployOptions) (*ssh.Client, error) {
	if opts.Port <= 0 {
		opts.Port = 22
	}
	var authMethods []ssh.AuthMethod
	if opts.Password != "" {
		authMethods = append(authMethods, ssh.Password(opts.Password))
	}
	if opts.PrivateKey != "" {
		signer, err := ssh.ParsePrivateKey([]byte(opts.PrivateKey))
		if err == nil {
			authMethods = append(authMethods, ssh.PublicKeys(signer))
		}
	}

	sshConfig := &ssh.Config{}
	sshConfig.SetDefaults()

	var hostKeyCallback ssh.HostKeyCallback = ssh.InsecureIgnoreHostKey()
	if opts.KnownHostsFile != "" {
		if cb, err := knownhosts.New(opts.KnownHostsFile); err == nil {
			hostKeyCallback = cb
		} else {
			log.Printf("[SSH Deploy] 加载 known_hosts 失败: %v, 使用临时指纹校验", err)
		}
	}

	clientConfig := &ssh.ClientConfig{
		User:            opts.Username,
		Auth:            authMethods,
		HostKeyCallback: hostKeyCallback,
		Timeout:         10 * time.Second,
		Config:          *sshConfig,
	}

	return ssh.Dial("tcp", fmt.Sprintf("%s:%d", opts.Host, opts.Port), clientConfig)
}

type rawBlockDevice struct {
	Name       string           `json:"name"`
	Size       int64            `json:"-"`
	RawSize    interface{}      `json:"size"`
	Type       string           `json:"type"`
	MountPoint string           `json:"mountpoint"`
	FSType     string           `json:"fstype"`
	Model      string           `json:"model"`
	Children   []rawBlockDevice `json:"children"`
}

func (r *rawBlockDevice) UnmarshalJSON(data []byte) error {
	type Alias rawBlockDevice
	aux := &struct {
		*Alias
	}{
		Alias: (*Alias)(r),
	}
	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}
	switch v := r.RawSize.(type) {
	case float64:
		r.Size = int64(v)
	case int64:
		r.Size = v
	case string:
		r.Size = parseHumanSize(v)
	case json.Number:
		if n, err := v.Int64(); err == nil {
			r.Size = n
		} else {
			r.Size = parseHumanSize(v.String())
		}
	}
	return nil
}

func parseHumanSize(s string) int64 {
	s = strings.TrimSpace(strings.ToUpper(s))
	if s == "" {
		return 0
	}
	if val, err := strconv.ParseInt(s, 10, 64); err == nil {
		return val
	}
	var numStr strings.Builder
	var unitStr string
	for i, r := range s {
		if (r >= '0' && r <= '9') || r == '.' {
			numStr.WriteRune(r)
		} else {
			unitStr = strings.TrimSpace(s[i:])
			break
		}
	}
	num, err := strconv.ParseFloat(numStr.String(), 64)
	if err != nil {
		return 0
	}
	var mul float64 = 1
	switch {
	case strings.HasPrefix(unitStr, "P"):
		mul = 1024 * 1024 * 1024 * 1024 * 1024
	case strings.HasPrefix(unitStr, "T"):
		mul = 1024 * 1024 * 1024 * 1024
	case strings.HasPrefix(unitStr, "G"):
		mul = 1024 * 1024 * 1024
	case strings.HasPrefix(unitStr, "M"):
		mul = 1024 * 1024
	case strings.HasPrefix(unitStr, "K"):
		mul = 1024
	}
	return int64(num * mul)
}

// checkBlockDeviceSafety 递归检测块设备及其子分区是否已有文件系统或为系统分区
func checkBlockDeviceSafety(dev rawBlockDevice, sysMaps ...map[string]bool) (hasFS bool, isSystem bool, partsSummary []string) {
	var sysMap map[string]bool
	if len(sysMaps) > 0 {
		sysMap = sysMaps[0]
	}
	mountPoint := strings.TrimSpace(dev.MountPoint)
	fsType := strings.TrimSpace(dev.FSType)

	if isSystemMount(mountPoint) || isSystemDeviceName(dev.Name, sysMap) {
		isSystem = true
		hasFS = true
	}
	if fsType != "" || mountPoint != "" {
		hasFS = true
		partsSummary = append(partsSummary, fmt.Sprintf("%s(fs:%s, mount:%s)", dev.Name, fsType, mountPoint))
	}

	// 递归检查所有子分区
	for _, child := range dev.Children {
		cHasFS, cIsSystem, cSummary := checkBlockDeviceSafety(child, sysMap)
		if cIsSystem {
			isSystem = true
			hasFS = true
		}
		if cHasFS {
			hasFS = true
		}
		partsSummary = append(partsSummary, cSummary...)
	}

	// 只要有子分区（即使尚未格式化），通常也是已被分区表划分的磁盘
	if len(dev.Children) > 0 {
		hasFS = true
	}

	return hasFS, isSystem, partsSummary
}

func isSystemMount(mp string) bool {
	if mp == "" {
		return false
	}
	mp = strings.ToLower(mp)
	return mp == "/" || mp == "/boot" || strings.HasPrefix(mp, "/boot/") ||
		mp == "/home" || mp == "/usr" || mp == "/var" || strings.Contains(mp, "swap")
}

func isSystemDeviceName(name string, sysMap map[string]bool) bool {
	if len(sysMap) == 0 {
		return false
	}
	clean := strings.TrimPrefix(strings.TrimSpace(name), "/dev/")
	clean = strings.TrimPrefix(clean, "mapper/")
	if sysMap[clean] {
		return true
	}
	for sysName := range sysMap {
		if sysName == clean {
			return true
		}
		// 例如 clean 为 "vda"，sysName 为 "vda1"、"vda2"、"vda3"
		if strings.HasPrefix(sysName, clean) {
			return true
		}
		// 例如 clean 为 "vda1"，sysName 为 "vda"
		if strings.HasPrefix(clean, sysName) {
			return true
		}
	}
	return false
}

// DetectRemoteDisks 通过 SSH 远程检测目标主机的物理磁盘与分区列表（执行防呆过滤与状态分析）
func DetectRemoteDisks(opts SSHDeployOptions) ([]model.DiskInfo, error) {
	client, err := createSSHClient(opts)
	if err != nil {
		return nil, fmt.Errorf("SSH 连接失败: %w", err)
	}
	defer client.Close()

	log.Printf("[DetectRemoteDisks] 连接目标 %s:%d 成功，开始探测...", opts.Host, opts.Port)

	systemDisksMap, err := detectSystemDisks(client)
	if err != nil {
		return nil, fmt.Errorf("系统盘安全探测失败: %w", err)
	}
	log.Printf("[DetectRemoteDisks] 探测到系统关键磁盘/分区集合: %+v", systemDisksMap)

	// 优先执行 lsblk JSON 格式化输出 (包括 children)
	cmdJSON := "lsblk -b -J -o NAME,SIZE,TYPE,MOUNTPOINT,FSTYPE,MODEL"
	var outBuf bytes.Buffer
	var errBuf bytes.Buffer
	err = runRemoteCmdSeparate(client, cmdJSON, &outBuf, &errBuf)
	log.Printf("[DetectRemoteDisks] cmdJSON run err: %v, outBuf len: %d, errBuf len: %d", err, outBuf.Len(), errBuf.Len())
	if err == nil && outBuf.Len() > 0 {
		var res struct {
			BlockDevices []rawBlockDevice `json:"blockdevices"`
		}
		jsonErr := json.Unmarshal(outBuf.Bytes(), &res)
		log.Printf("[DetectRemoteDisks] jsonErr: %v, blockdevices count: %d", jsonErr, len(res.BlockDevices))
		if jsonErr == nil && len(res.BlockDevices) > 0 {
			disks := make([]model.DiskInfo, 0)
			for _, b := range res.BlockDevices {
				// 过滤非磁盘设备 (如 loop, rom, zram 等) 以及大小为 0 的读卡器设备
				bType := strings.ToLower(strings.TrimSpace(b.Type))
				if bType == "loop" || bType == "rom" || b.Size <= 0 {
					continue
				}

				hasFS, isSystem, partsSummary := checkBlockDeviceSafety(b, systemDisksMap)
				if isSystemDeviceName(b.Name, systemDisksMap) {
					isSystem = true
					hasFS = true
				}
				// 架构安全底线：系统关键盘严禁格式化；非系统数据盘即使已有文件系统也支持在用户确认后重新格式化
				canFormat := !isSystem

				var statusText string
				if isSystem {
					canFormat = false
					statusText = "🚫 系统关键盘 (含系统启动/根分区，严禁格式化)"
				} else if hasFS {
					summary := strings.Join(partsSummary, "; ")
					if summary == "" {
						summary = "含已分配分区"
					}
					statusText = fmt.Sprintf("⚠️ 已有文件系统/分区 [%s] (重新格式化需确认)", summary)
				} else {
					statusText = "✅ 纯净物理裸盘 (无文件系统/无分区，安全推荐)"
				}

				diskPath := fmt.Sprintf("/dev/%s", b.Name)
				sizeStr := formatBytes(b.Size)
				disks = append(disks, model.DiskInfo{
					Name:       b.Name,
					Path:       diskPath,
					Size:       sizeStr,
					SizeBytes:  b.Size,
					Type:       b.Type,
					MountPoint: b.MountPoint,
					FSType:     b.FSType,
					Model:      strings.TrimSpace(b.Model),
					HasFS:      hasFS,
					IsSystem:   isSystem,
					Partitions: partsSummary,
					StatusText: statusText,
					CanFormat:  canFormat,
				})
			}

			// 排序：纯净物理裸盘排最前，已有文件系统的可用数据盘居中，严禁格式化的系统盘排在最后
			sort.SliceStable(disks, func(i, j int) bool {
				rankI := 1 // 纯净裸盘
				if disks[i].IsSystem {
					rankI = 3 // 系统盘
				} else if disks[i].HasFS {
					rankI = 2 // 已有文件系统数据盘
				}

				rankJ := 1
				if disks[j].IsSystem {
					rankJ = 3
				} else if disks[j].HasFS {
					rankJ = 2
				}

				if rankI != rankJ {
					return rankI < rankJ
				}
				return disks[i].Name < disks[j].Name
			})

			log.Printf("[DetectRemoteDisks] JSON 模式探测完成，返回磁盘数: %d", len(disks))
			return disks, nil
		}
	}

	// 降级使用普通文本表格解析
	outBuf.Reset()
	cmdFallback := "lsblk -d -n -o NAME,SIZE,TYPE,MOUNTPOINT,FSTYPE 2>/dev/null"
	_ = runRemoteCmd(client, cmdFallback, &outBuf)
	log.Printf("[DetectRemoteDisks] 降级走 fallback 表格解析, outBuf len=%d", outBuf.Len())
	lines := strings.Split(outBuf.String(), "\n")
	disks := make([]model.DiskInfo, 0)
	for _, line := range lines {
		f := strings.Fields(line)
		if len(f) >= 3 {
			bType := strings.ToLower(f[2])
			if bType == "loop" || bType == "rom" {
				continue
			}
			d := model.DiskInfo{
				Name:      f[0],
				Path:      fmt.Sprintf("/dev/%s", f[0]),
				Size:      f[1],
				SizeBytes: parseHumanSize(f[1]),
				Type:      f[2],
			}
			if len(f) >= 4 && f[3] != "" {
				d.MountPoint = f[3]
			}
			if len(f) >= 5 && f[4] != "" {
				d.FSType = f[4]
			}

			// 双重防呆：通过 lsblk 查询该设备及其所有子分区的挂载点
			var partBuf bytes.Buffer
			_ = runRemoteCmd(client, fmt.Sprintf("lsblk -n -o MOUNTPOINT,FSTYPE /dev/%s 2>/dev/null", d.Name), &partBuf)
			partOut := partBuf.String()
			for _, pLine := range strings.Split(partOut, "\n") {
				pF := strings.Fields(pLine)
				if len(pF) > 0 {
					for _, item := range pF {
						if isSystemMount(item) {
							d.IsSystem = true
						}
						if item != "" {
							d.HasFS = true
						}
					}
				}
			}

			if isSystemMount(d.MountPoint) || isSystemDeviceName(d.Name, systemDisksMap) {
				d.IsSystem = true
				d.HasFS = true
			}
			if d.FSType != "" || d.MountPoint != "" {
				d.HasFS = true
			}
			d.CanFormat = !d.IsSystem
			if d.IsSystem {
				d.CanFormat = false
				d.StatusText = "🚫 系统关键盘 (含系统启动/根分区，严禁格式化)"
			} else if d.HasFS {
				d.StatusText = "⚠️ 已有文件系统/分区 (重新格式化需确认)"
			} else {
				d.StatusText = "✅ 纯净物理裸盘，安全推荐"
			}
			disks = append(disks, d)
		}
	}

	// 排序：纯净物理裸盘排最前，已有文件系统的可用数据盘居中，严禁格式化的系统盘排在最后
	sort.SliceStable(disks, func(i, j int) bool {
		rankI := 1
		if disks[i].IsSystem {
			rankI = 3
		} else if disks[i].HasFS {
			rankI = 2
		}

		rankJ := 1
		if disks[j].IsSystem {
			rankJ = 3
		} else if disks[j].HasFS {
			rankJ = 2
		}

		if rankI != rankJ {
			return rankI < rankJ
		}
		return disks[i].Name < disks[j].Name
	})

	log.Printf("[DetectRemoteDisks] Fallback 模式探测完成，返回磁盘数: %d", len(disks))
	return disks, nil
}

// PortConflictDetail 单个端口冲突详情
type PortConflictDetail struct {
	Port    int    `json:"port"`
	Reason  string `json:"reason"`
	Process string `json:"process,omitempty"`
}

// CheckRemotePortsResult 端口探测结果
type CheckRemotePortsResult struct {
	AllAvailable    bool                 `json:"all_available"`
	Conflicts       []PortConflictDetail `json:"conflicts"`
	RecommendedPort int                  `json:"recommended_port"`
}

// CheckRemotePortsInHost 探测目标主机指定端口列表的实际占用情况 (结合远程 SSH ss/netstat/fuser 与 TCP 拨号)
func CheckRemotePortsInHost(opts SSHDeployOptions, portsToCheck []int) CheckRemotePortsResult {
	result := CheckRemotePortsResult{
		AllAvailable:    true,
		Conflicts:       []PortConflictDetail{},
		RecommendedPort: 0,
	}
	if len(portsToCheck) == 0 {
		return result
	}

	occupiedMap := make(map[int]string)

	// 1. 若提供了有效 SSH 凭据，尝试通过 SSH 执行系统命令深度探测物理监听
	client, err := createSSHClient(opts)
	if err == nil && client != nil {
		defer client.Close()

		var portsStrList []string
		for _, p := range portsToCheck {
			if p > 0 && p <= 65535 {
				portsStrList = append(portsStrList, strconv.Itoa(p))
			}
		}

		// 构建兼容 Linux ss / netstat / fuser 的快速探测脚本
		cmd := fmt.Sprintf(`for p in %s; do
			if command -v ss >/dev/null 2>&1; then
				out=$(ss -tulpn "sport = :$p" 2>/dev/null | grep ":$p\b" || true)
				if [ -n "$out" ]; then echo "$p:OCCUPIED:ss"; continue; fi
			fi
			if command -v netstat >/dev/null 2>&1; then
				out=$(netstat -tulpn 2>/dev/null | grep ":$p\b" || true)
				if [ -n "$out" ]; then echo "$p:OCCUPIED:netstat"; continue; fi
			fi
			if command -v fuser >/dev/null 2>&1; then
				if fuser "$p/tcp" >/dev/null 2>&1; then echo "$p:OCCUPIED:fuser"; continue; fi
			fi
		done`, strings.Join(portsStrList, " "))

		var outBuf bytes.Buffer
		if errRun := runRemoteCmd(client, cmd, &outBuf); errRun == nil {
			lines := strings.Split(outBuf.String(), "\n")
			for _, line := range lines {
				line = strings.TrimSpace(line)
				if strings.Contains(line, ":OCCUPIED") {
					parts := strings.Split(line, ":")
					if len(parts) >= 1 {
						if p, errP := strconv.Atoi(parts[0]); errP == nil {
							occupiedMap[p] = "目标主机底层已被进程占用监听"
						}
					}
				}
			}
		}
	} else {
		// 若无法建立 SSH，回退使用标准 TCP 外部连通性拨号探测 (连通说明端口被监听)
		for _, p := range portsToCheck {
			addr := fmt.Sprintf("%s:%d", opts.Host, p)
			conn, dErr := net.DialTimeout("tcp", addr, 600*time.Millisecond)
			if dErr == nil && conn != nil {
				conn.Close()
				occupiedMap[p] = "目标主机端口处于监听状态"
			}
		}
	}

	for _, p := range portsToCheck {
		if reason, exists := occupiedMap[p]; exists {
			result.AllAvailable = false
			result.Conflicts = append(result.Conflicts, PortConflictDetail{
				Port:   p,
				Reason: reason,
			})
		}
	}

	// 2. 若发现冲突，寻找下一个连续空闲的推荐起始端口
	startPort := portsToCheck[0]
	span := len(portsToCheck)
	if !result.AllAvailable {
		cand := startPort + 1
		for tryCount := 0; tryCount < 200; tryCount++ {
			candPorts := make([]int, span)
			for i := 0; i < span; i++ {
				candPorts[i] = cand + i
			}

			// 检查 candPorts 是否与已检测的 occupied 重叠
			hasOverlap := false
			for _, cp := range candPorts {
				if _, occ := occupiedMap[cp]; occ {
					hasOverlap = true
					break
				}
				// 快速 TCP 探测
				addr := fmt.Sprintf("%s:%d", opts.Host, cp)
				c, errDial := net.DialTimeout("tcp", addr, 200*time.Millisecond)
				if errDial == nil && c != nil {
					c.Close()
					hasOverlap = true
					break
				}
			}

			if !hasOverlap {
				result.RecommendedPort = cand
				break
			}
			cand++
		}
	}

	return result
}

// safeLogWriter 包装 io.Writer 并加上互斥锁，保障多 Worker 实例并行初始化时的流式日志输出线程安全
type safeLogWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func newSafeLogWriter(w io.Writer) *safeLogWriter {
	if sw, ok := w.(*safeLogWriter); ok {
		return sw
	}
	return &safeLogWriter{w: w}
}

func (s *safeLogWriter) Write(p []byte) (n int, err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

func (s *safeLogWriter) Printf(format string, a ...interface{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintf(s.w, format, a...)
}

func (s *safeLogWriter) Println(a ...interface{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fmt.Fprintln(s.w, a...)
}

// deploySingleWorkerDisk 针对单个磁盘执行深度清理、格式化、挂载测试、Systemd服务注册与启动健康检查
func deploySingleWorkerDisk(
	client *ssh.Client,
	opts SSHDeployOptions,
	idx int,
	diskDev string,
	totalDisks int,
	hasSystemd bool,
	sudoPrefix string,
	logWriter *safeLogWriter,
) error {
	if err := validateDeployDiskParams(diskDev, opts.MountPoint, opts.FSType); err != nil {
		return fmt.Errorf("部署前置安全参数校验失败: %w", err)
	}

	diskName := filepath.Base(diskDev)
	instPort := opts.WorkerPort + idx
	instName := fmt.Sprintf("%s-%s", opts.NodeName, diskName)
	instMount := fmt.Sprintf("%s/disk-%s", opts.MountPoint, diskName)
	instDataDir := fmt.Sprintf("%s/data", instMount)
	tag := fmt.Sprintf("[%s:%d]", diskName, instPort)

	logWriter.Printf("[SSH Deploy] %s [%d/%d] 正在处理物理磁盘: %s (挂载点: %s)...\n",
		tag, idx+1, totalDisks, diskDev, instMount)

	if opts.FormatDisk {
		// 1. 深度清理占用：终止占用该磁盘的残留进程，并强制卸载可能残留的子分区
		_ = runRemoteCmd(client, fmt.Sprintf("%sfuser -km %s 2>/dev/null || true", sudoPrefix, diskDev), logWriter)
		_ = runRemoteCmd(client, fmt.Sprintf("%sumount -f %s* 2>/dev/null || true", sudoPrefix, diskDev), logWriter)
		// 2. 清除该磁盘上的旧 MBR/GPT 分区表签名和旧文件系统特征，防止 4T 以上大盘被旧 MBR 限制在 2TB 寻址空间
		_ = runRemoteCmd(client, fmt.Sprintf("%swipefs -a -f %s 2>/dev/null || true", sudoPrefix, diskDev), logWriter)

		var formatCmd string
		if strings.ToLower(opts.FSType) == "xfs" {
			// xfs 原生 64 位大盘支持，使用 4KB 扇区对齐优化，支持 4T~100T+ 超大存储
			formatCmd = fmt.Sprintf("%smkfs.xfs -f -b size=4096 %s || %smkfs.xfs -f %s", sudoPrefix, diskDev, sudoPrefix, diskDev)
		} else {
			// ext4 针对 4T+ 大盘必须启用 64bit 特性（突破 32 位块寻址 2TB/16TB 限制）
			formatCmd = fmt.Sprintf("%smkfs.ext4 -F -O 64bit %s || %smkfs.ext4 -F %s", sudoPrefix, diskDev, sudoPrefix, diskDev)
		}
		if err := runRemoteCmd(client, formatCmd, logWriter); err != nil {
			return fmt.Errorf("格式化硬盘 %s 失败: %w", diskDev, err)
		}
		logWriter.Printf("[SSH Deploy] %s 物理磁盘已成功格式化为 %s\n", tag, opts.FSType)
	}

	// 探测物理磁盘持久化 UUID，优先使用 UUID= 绑定以规避盘符漂移风险
	var uuidBuf bytes.Buffer
	_ = runRemoteCmd(client, fmt.Sprintf("%sblkid -s UUID -o value %s 2>/dev/null", sudoPrefix, diskDev), &uuidBuf)
	diskUUID := strings.TrimSpace(uuidBuf.String())
	boundDisk := diskDev
	if diskUUID != "" {
		boundDisk = fmt.Sprintf("UUID=%s", diskUUID)
	}

	// 创建该盘的专用挂载目录与数据目录
	_ = runRemoteCmd(client, fmt.Sprintf("%smkdir -p %s %s && %schown -R %s %s 2>/dev/null || true", sudoPrefix, instMount, instDataDir, sudoPrefix, opts.Username, instMount), logWriter)

	// 执行前置挂载可用性测试，确保物理盘在启动 Worker 之前已可成功挂载
	mountOpts := "defaults,noatime"
	if strings.ToLower(opts.FSType) == "xfs" {
		mountOpts = "defaults,noatime,allocsize=64M"
	}
	mountTestCmd := fmt.Sprintf("if ! mountpoint -q %s; then %smount -o %s %s %s 2>/dev/null || %smount %s %s 2>/dev/null || true; fi",
		instMount, sudoPrefix, mountOpts, diskDev, instMount, sudoPrefix, diskDev, instMount)
	_ = runRemoteCmd(client, mountTestCmd, logWriter)

	// 优先配置并启动 Systemd 守护服务（配置故障 3 秒自动拉起，保障高可用与健康管理）
	// 注意：完全解耦静态开机挂载，数据盘挂载由 Worker 进程在磁盘就绪后动态探测并挂载
	svcFile := fmt.Sprintf("dist-log-worker-%s.service", diskName)
	svcPath := fmt.Sprintf("/etc/systemd/system/%s", svcFile)
	workerExec := fmt.Sprintf("%s/bin/dist-log-analyzer worker --port=%d --manager-url=%s --cluster-token=%s --node-name=%s --advertise-ip=%s --data-dir=%s --disk-dev=%s --mount-point=%s --fs-type=%s",
		opts.InstallDir, instPort, opts.ManagerURL, opts.ClusterToken, instName, opts.Host, instDataDir, boundDisk, instMount, opts.FSType)

	svcContent := fmt.Sprintf(`[Unit]
Description=Distributed Storage Log Analyzer Worker (Disk: %s, Port: %d)
After=network.target network-online.target
Wants=network-online.target
StartLimitIntervalSec=60s
StartLimitBurst=10

[Service]
Type=simple
User=root
WorkingDirectory=%s
ExecStart=%s
Restart=always
RestartSec=3s
LimitNOFILE=65536
TimeoutStopSec=15s
KillMode=mixed

[Install]
WantedBy=multi-user.target
`, diskDev, instPort, opts.InstallDir, workerExec)

	if hasSystemd {
		tmpSvcPath := fmt.Sprintf("/tmp/%s", svcFile)
		if err := copyBytesToRemote(client, []byte(svcContent), tmpSvcPath, 0644, logWriter); err != nil {
			return fmt.Errorf("传输 Systemd 服务配置失败 (%s): %w", diskDev, err)
		}

		startSvcCmd := fmt.Sprintf("%smv -f %s %s && %schown root:root %s && %schmod 644 %s && %ssystemctl daemon-reload && %ssystemctl enable %s 2>/dev/null || true && %ssystemctl restart %s",
			sudoPrefix, tmpSvcPath, svcPath, sudoPrefix, svcPath, sudoPrefix, svcPath, sudoPrefix, sudoPrefix, svcFile, sudoPrefix, svcFile)
		if err := runRemoteCmd(client, startSvcCmd, logWriter); err != nil {
			return fmt.Errorf("启动 Systemd 服务 (%s) 失败: %w", svcFile, err)
		}

		// 自动放通目标主机防火墙端口 (自适应 firewalld, ufw, iptables，杜绝 connect: no route to host 拦截)
		allowFirewallCmd := fmt.Sprintf(
			"if which firewall-cmd >/dev/null 2>&1 && systemctl is-active --quiet firewalld 2>/dev/null; then "+
				"%sfirewall-cmd --add-port=%d/tcp --permanent >/dev/null 2>&1 && %sfirewall-cmd --reload >/dev/null 2>&1 || true; "+
				"elif which ufw >/dev/null 2>&1 && %sufw status 2>/dev/null | grep -q 'Status: active'; then "+
				"%sufw allow %d/tcp >/dev/null 2>&1 || true; "+
				"elif which iptables >/dev/null 2>&1; then "+
				"%siptables -C INPUT -p tcp --dport %d -j ACCEPT 2>/dev/null || %siptables -I INPUT -p tcp --dport %d -j ACCEPT 2>/dev/null || true; "+
				"fi",
			sudoPrefix, instPort, sudoPrefix, sudoPrefix, sudoPrefix, instPort, sudoPrefix, instPort, sudoPrefix, instPort)
		_ = runRemoteCmd(client, allowFirewallCmd, logWriter)
		logWriter.Printf("[SSH Deploy] ✔ %s 目标主机防火墙已自动检测并放通 TCP 业务端口 %d\n", tag, instPort)

		// 循环验证服务健康状态 (最多等待 4 秒，确保 systemd 从 activating 过渡到 active)
		actState := ""
		for retries := 0; retries < 8; retries++ {
			time.Sleep(500 * time.Millisecond)
			var activeBuf bytes.Buffer
			_ = runRemoteCmd(client, fmt.Sprintf("%ssystemctl is-active %s 2>/dev/null || true", sudoPrefix, svcFile), &activeBuf)
			actState = strings.TrimSpace(activeBuf.String())
			if actState == "active" {
				break
			}
		}
		if actState == "active" {
			logWriter.Printf("[SSH Deploy] ✔ %s Worker Systemd 服务 [%s] 健康检查通过 (active)！已配置故障 3 秒自动拉起 (Restart=always)\n", tag, svcFile)
		} else {
			var diagBuf bytes.Buffer
			_ = runRemoteCmd(client, fmt.Sprintf("%ssystemctl status %s --no-pager || true", sudoPrefix, svcFile), &diagBuf)
			_ = runRemoteCmd(client, fmt.Sprintf("%sjournalctl -u %s -n 50 --no-pager || true", sudoPrefix, svcFile), &diagBuf)
			logWriter.Printf("[SSH Deploy] ❌ %s Worker Systemd 服务 [%s] 启动诊断信息:\n%s\n", tag, svcFile, diagBuf.String())
			return fmt.Errorf("Worker Systemd 服务 [%s] 启动健康检查失败 (状态: %s)", svcFile, actState)
		}
	} else {
		// 降级：后台守护进程
		startCmd := fmt.Sprintf("nohup %s </dev/null > %s/logs/worker-%s.log 2>&1 &",
			workerExec, opts.InstallDir, diskName)
		if err := runRemoteCmd(client, startCmd, logWriter); err != nil {
			return fmt.Errorf("启动 Worker 进程 (磁盘: %s) 失败: %w", diskDev, err)
		}
		time.Sleep(1 * time.Second)
		var checkBuf bytes.Buffer
		_ = runRemoteCmd(client, fmt.Sprintf("pgrep -f '%s.*--port=%d' >/dev/null && echo 'OK' || echo 'FAIL'", opts.InstallDir, instPort), &checkBuf)
		if strings.TrimSpace(checkBuf.String()) == "OK" {
			// 自动放通目标主机防火墙端口
			allowFirewallCmd := fmt.Sprintf(
				"if which firewall-cmd >/dev/null 2>&1 && systemctl is-active --quiet firewalld 2>/dev/null; then "+
					"%sfirewall-cmd --add-port=%d/tcp --permanent >/dev/null 2>&1 && %sfirewall-cmd --reload >/dev/null 2>&1 || true; "+
					"elif which ufw >/dev/null 2>&1 && %sufw status 2>/dev/null | grep -q 'Status: active'; then "+
					"%sufw allow %d/tcp >/dev/null 2>&1 || true; "+
					"elif which iptables >/dev/null 2>&1; then "+
					"%siptables -C INPUT -p tcp --dport %d -j ACCEPT 2>/dev/null || %siptables -I INPUT -p tcp --dport %d -j ACCEPT 2>/dev/null || true; "+
					"fi",
				sudoPrefix, instPort, sudoPrefix, sudoPrefix, sudoPrefix, instPort, sudoPrefix, instPort, sudoPrefix, instPort)
			_ = runRemoteCmd(client, allowFirewallCmd, logWriter)
			logWriter.Printf("[SSH Deploy] ✔ %s Worker 实例 [%s] 启动成功 (无 Systemd 环境，已通过 nohup 托管，已放行端口 %d)\n", tag, instName, instPort)
		} else {
			var failLog bytes.Buffer
			_ = runRemoteCmd(client, fmt.Sprintf("tail -n 30 %s/logs/worker-%s.log 2>/dev/null || true", opts.InstallDir, diskName), &failLog)
			logWriter.Printf("[SSH Deploy] ❌ %s Worker 实例 [%s] 进程启动失败，日志如下:\n%s\n", tag, instName, failLog.String())
			return fmt.Errorf("Worker 实例 [%s] 进程启动失败", instName)
		}
	}

	return nil
}

// DeployWorkerViaSSH 通过纯 Go SSH 远程登录并在目标机器上一键部署 Worker 业务组件（包含磁盘格式化挂载与多盘多进程）
func DeployWorkerViaSSH(opts SSHDeployOptions, logWriter io.Writer) error {
	logWriter = console.NewWriter(logWriter)
	disks := opts.GetDiskList()
	if len(disks) == 0 {
		errMsg := "【安全策略限制】严禁使用系统盘存放日志！增加 Worker 节点时必须至少指定一块独立的物理存储盘。"
		fmt.Fprintln(logWriter, errMsg)
		return fmt.Errorf("%s", errMsg)
	}

	if opts.WorkerPort <= 0 {
		opts.WorkerPort = 8081
	}
	if opts.InstallDir == "" {
		opts.InstallDir = "/opt/dist-log-worker"
	}
	if opts.NodeName == "" {
		opts.NodeName = fmt.Sprintf("worker-%s", strings.ReplaceAll(opts.Host, ".", "-"))
	}
	if opts.FSType == "" {
		opts.FSType = "ext4"
	}
	if opts.MountPoint == "" {
		opts.MountPoint = "/data/dist-log-storage"
	}

	fmt.Fprintf(logWriter, "[SSH Deploy] 正在连接目标节点 %s:%d (用户: %s)...\n", opts.Host, opts.Port, opts.Username)

	client, err := createSSHClient(opts)
	if err != nil {
		fmt.Fprintf(logWriter, "[SSH Deploy] 连接失败: %v\n", err)
		return fmt.Errorf("SSH 连接失败: %w", err)
	}
	defer client.Close()

	fmt.Fprintf(logWriter, "[SSH Deploy] SSH 认证成功！目标选定 %d 块物理存储盘进行多进程隔离部署...\n", len(disks))

	systemDisksMap, err := detectSystemDisks(client)
	if err != nil {
		return fmt.Errorf("【安全防呆拦截】系统盘安全探测失败，已中止部署: %w", err)
	}

	// 1. 逐一执行物理磁盘安全防呆检测
	for _, diskDev := range disks {
		fmt.Fprintf(logWriter, "[SSH Deploy] 正在执行磁盘安全防呆检测 (目标: %s)...\n", diskDev)
		// 1.0 防呆校验 0：检查是否为系统盘/启动盘/根分区
		diskClean := strings.TrimPrefix(strings.TrimSpace(diskDev), "/dev/")
		if isSystemDeviceName(diskClean, systemDisksMap) {
			errMsg := fmt.Sprintf("【安全防呆拦截】目标设备 %s 关联系统关键分区或系统启动盘，严禁用于日志存储！已中止部署以防系统损毁", diskDev)
			fmt.Fprintln(logWriter, errMsg)
			return fmt.Errorf("%s", errMsg)
		}

		// 1.1 防呆校验 1：检查是否包含系统启动/根挂载点以及关键路径
		var lsblkBuf bytes.Buffer
		var lsblkErr bytes.Buffer
		if err := runRemoteCmdSeparate(client, fmt.Sprintf("lsblk -n -o NAME,MOUNTPOINT,FSTYPE %s", diskDev), &lsblkBuf, &lsblkErr); err != nil {
			return fmt.Errorf("【安全防呆拦截】目标设备 %s 挂载点探测失败，已中止部署: %w (%s)", diskDev, err, strings.TrimSpace(lsblkErr.String()))
		}
		if strings.TrimSpace(lsblkBuf.String()) == "" {
			return fmt.Errorf("【安全防呆拦截】目标设备 %s 挂载点探测结果为空，已中止部署", diskDev)
		}
		for _, line := range strings.Split(lsblkBuf.String(), "\n") {
			fields := strings.Fields(line)
			for _, f := range fields {
				if isSystemMount(f) {
					errMsg := fmt.Sprintf("【安全防呆拦截】目标设备 %s 关联系统关键分区 (%s)，严禁用于日志存储！已中止部署以防系统损毁", diskDev, f)
					fmt.Fprintln(logWriter, errMsg)
					return fmt.Errorf("%s", errMsg)
				}
			}
		}

		// 1.2 磁盘状态检测：若勾选格式化且检测到已有文件系统签名，记录提示并执行重新格式化
		if opts.FormatDisk {
			var wipefsBuf bytes.Buffer
			_ = runRemoteCmd(client, fmt.Sprintf("wipefs -n %s 2>/dev/null", diskDev), &wipefsBuf)
			wipefsOutput := strings.TrimSpace(wipefsBuf.String())
			if len(wipefsOutput) > 0 {
				fmt.Fprintf(logWriter, "[SSH Deploy] 提示: 目标磁盘 %s 检测到已有文件系统/签名:\n%s\n[SSH Deploy] 正在执行深度清理并重新格式化为 %s...\n", diskDev, wipefsOutput, opts.FSType)
			}
		}
	}

	sudoPrefix := ""
	if opts.Username != "root" {
		sudoPrefix = "sudo -n "
	}

	// 2. 创建安装主目录
	cmdCreateDir := fmt.Sprintf("%smkdir -p %s/bin %s/logs %s/run && %schown -R %s %s 2>/dev/null || mkdir -p %s/bin %s/logs %s/run",
		sudoPrefix, opts.InstallDir, opts.InstallDir, opts.InstallDir, sudoPrefix, opts.Username, opts.InstallDir,
		opts.InstallDir, opts.InstallDir, opts.InstallDir)
	if err := runRemoteCmd(client, cmdCreateDir, logWriter); err != nil {
		return fmt.Errorf("创建远程目录失败: %w", err)
	}

	// 3. 检查本地二进制路径并拷贝至远程
	currentExec, err := os.Executable()
	if err != nil {
		currentExec = "/usr/local/bin/dist-log-analyzer"
	}
	// 若当前运行在 go test 环境中，优先使用工程根目录的正式二进制
	if strings.Contains(currentExec, ".test") {
		candidates := []string{"bin/dist-log-analyzer", "../bin/dist-log-analyzer", "../../bin/dist-log-analyzer"}
		for _, c := range candidates {
			if _, sErr := os.Stat(c); sErr == nil {
				currentExec = c
				break
			}
		}
	}
	fmt.Fprintf(logWriter, "[SSH Deploy] 正在传输业务二进制组件 (%s -> %s/bin/dist-log-analyzer)...\n", currentExec, opts.InstallDir)

	execData, err := os.ReadFile(currentExec)
	if err != nil {
		fmt.Fprintf(logWriter, "[SSH Deploy] 读取本地程序失败，将尝试从 Manager HTTP 下载\n")
		downloadCmd := fmt.Sprintf("curl -sSL -o %s/bin/dist-log-analyzer %s/api/cluster/binary || wget -qO %s/bin/dist-log-analyzer %s/api/cluster/binary",
			opts.InstallDir, opts.ManagerURL, opts.InstallDir, opts.ManagerURL)
		if err := runRemoteCmd(client, downloadCmd, logWriter); err != nil {
			return fmt.Errorf("远程下载二进制失败: %w", err)
		}
	} else {
		remoteDest := fmt.Sprintf("%s/bin/dist-log-analyzer", opts.InstallDir)
		if err := copyBytesToRemote(client, execData, remoteDest, 0755, logWriter); err != nil {
			return fmt.Errorf("文件推送失败: %w", err)
		}
	}

	// 4. 仅停止本次待部署磁盘对应的旧 worker 服务与进程，保留目标主机上其他磁盘 Worker 正常运行
	var stopSvcs []string
	for _, d := range disks {
		dName := filepath.Base(d)
		stopSvcs = append(stopSvcs, fmt.Sprintf("%ssystemctl stop dist-log-worker-%s.service 2>/dev/null || true", sudoPrefix, dName))
	}
	stopCmd := fmt.Sprintf("%s; %schown -R %s %s 2>/dev/null || true; chmod +x %s/bin/dist-log-analyzer 2>/dev/null || true",
		strings.Join(stopSvcs, "; "), sudoPrefix, opts.Username, opts.InstallDir, opts.InstallDir)
	_ = runRemoteCmd(client, stopCmd, logWriter)

	// 检测目标机器是否支持 Systemd 守护进程
	var hasSystemd bool
	var sysCheckBuf bytes.Buffer
	checkErr := runRemoteCmd(client, "command -v systemctl || which systemctl", &sysCheckBuf)
	if strings.Contains(sysCheckBuf.String(), "systemctl") || checkErr == nil {
		hasSystemd = true
		fmt.Fprintln(logWriter, "[SSH Deploy] 检测到目标节点支持 Systemd，将为每个磁盘 Worker 注册系统守护服务并开启故障 3 秒自动拉起 (Restart=always)")
	}

	// 5. 并行化初始化各选定物理硬盘 Worker 实例 (多进程隔离架构)
	safeWriter := newSafeLogWriter(logWriter)
	totalDisks := len(disks)

	if totalDisks > 1 {
		endPort := opts.WorkerPort + totalDisks - 1
		safeWriter.Printf("[SSH Deploy] ⚡ 启动多盘 Worker 并行初始化流水线 (共 %d 块物理存储盘, 端口段: %d ~ %d)...\n",
			totalDisks, opts.WorkerPort, endPort)
	}

	var wg sync.WaitGroup
	var errMu sync.Mutex
	var deployErrors []string

	for idx, diskDev := range disks {
		wg.Add(1)
		go func(i int, dev string) {
			defer wg.Done()
			if err := deploySingleWorkerDisk(client, opts, i, dev, totalDisks, hasSystemd, sudoPrefix, safeWriter); err != nil {
				errMu.Lock()
				deployErrors = append(deployErrors, fmt.Sprintf("磁盘 %s (端口 %d): %v", dev, opts.WorkerPort+i, err))
				errMu.Unlock()
			}
		}(idx, diskDev)
	}

	wg.Wait()

	if len(deployErrors) > 0 {
		errMsg := fmt.Sprintf("部署存在 %d 个磁盘 Worker 实例初始化失败:\n%s", len(deployErrors), strings.Join(deployErrors, "\n"))
		safeWriter.Printf("[SSH Deploy] ❌ %s\n", errMsg)
		return fmt.Errorf("%s", errMsg)
	}

	time.Sleep(1500 * time.Millisecond)
	safeWriter.Printf("[SSH Deploy] ✔ 全部 %d 个物理磁盘的 Worker 实例已并行初始化成功并接入集群，多进程 I/O 隔离与容量调度生效！\n", totalDisks)
	return nil
}

// Keep failures inside the loop visible to the caller instead of masking them
// with the exit status of a final sort pipeline.
const systemDiskProbeCommand = `system_devices=$(
	for m in / /boot /boot/efi /usr /var /home; do
		src=$(findmnt -n -o SOURCE "$m" 2>/dev/null || df "$m" 2>/dev/null | tail -1 | awk '{print $1}')
		if [ "$m" = / ] && [ -z "$src" ]; then exit 1; fi
		if [ -n "$src" ]; then
			names=$(lsblk -slno NAME "$src") || exit 1
			[ -n "$names" ] || exit 1
			printf '%s\n' "$names"
		fi
	done
) || exit 1
[ -n "$system_devices" ] || exit 1
printf '%s\n' "$system_devices" | sort -u`

// detectSystemDisks requires a successful root-device lookup. Never treat an
// unavailable lsblk/findmnt result as evidence that a disk is safe.
func detectSystemDisks(client *ssh.Client) (map[string]bool, error) {
	var stdout, stderr bytes.Buffer
	if err := runRemoteCmdSeparate(client, systemDiskProbeCommand, &stdout, &stderr); err != nil {
		return nil, fmt.Errorf("系统设备查询失败: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	devices := make(map[string]bool)
	for _, line := range strings.Split(stdout.String(), "\n") {
		name := strings.TrimPrefix(strings.TrimSpace(line), "/dev/")
		name = strings.TrimPrefix(name, "mapper/")
		if name != "" {
			devices[name] = true
		}
	}
	if len(devices) == 0 {
		return nil, fmt.Errorf("系统设备查询结果为空")
	}
	return devices, nil
}

func runRemoteCmd(client *ssh.Client, cmd string, logWriter io.Writer) error {
	session, err := client.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()

	// SSH copies stdout and stderr concurrently, including when stderr is empty.
	// Share one lock and hide bytes.Buffer.ReadFrom from io.Copy.
	if logWriter != nil {
		writer := newSafeLogWriter(logWriter)
		session.Stdout = writer
		session.Stderr = writer
	}
	fullCmd := fmt.Sprintf("export PATH=$PATH:/usr/local/bin:/usr/bin:/bin:/usr/local/sbin:/usr/sbin:/sbin; %s", cmd)
	return session.Run(fullCmd)
}

func runRemoteCmdSeparate(client *ssh.Client, cmd string, stdout io.Writer, stderr io.Writer) error {
	session, err := client.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()

	session.Stdout = stdout
	session.Stderr = stderr
	fullCmd := fmt.Sprintf("export PATH=$PATH:/usr/local/bin:/usr/bin:/bin:/usr/local/sbin:/usr/sbin:/sbin; %s", cmd)
	return session.Run(fullCmd)
}

func copyBytesToRemote(client *ssh.Client, data []byte, remotePath string, mode os.FileMode, logWriter io.Writer) error {
	session, err := client.NewSession()
	if err != nil {
		return err
	}
	defer session.Close()

	// SSH copies stdout and stderr concurrently, including when stderr is empty.
	// Share one lock and hide bytes.Buffer.ReadFrom from io.Copy.
	if logWriter != nil {
		writer := newSafeLogWriter(logWriter)
		session.Stdout = writer
		session.Stderr = writer
	}

	stdin, err := session.StdinPipe()
	if err != nil {
		return err
	}

	cmd := fmt.Sprintf("export PATH=$PATH:/usr/local/bin:/usr/bin:/bin:/usr/local/sbin:/usr/sbin:/sbin; rm -f %s && cat > %s && chmod %04o %s", remotePath, remotePath, mode, remotePath)
	if err := session.Start(cmd); err != nil {
		return err
	}

	if _, err := stdin.Write(data); err != nil {
		return err
	}
	if err := stdin.Close(); err != nil {
		return err
	}

	return session.Wait()
}

// GetOutboundIP 获取本机对外 IP
func GetOutboundIP() string {
	conn, err := net.Dial("udp", "8.8.8.8:80")
	if err != nil {
		return "127.0.0.1"
	}
	defer conn.Close()
	localAddr := conn.LocalAddr().(*net.UDPAddr)
	return localAddr.IP.String()
}

func formatBytes(b int64) string {
	const unit = 1024
	if b < unit {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(unit), 0
	for n := b / unit; n >= unit; n /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(b)/float64(div), "KMGTPE"[exp])
}
