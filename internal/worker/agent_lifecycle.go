package worker

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func (a *Agent) heartbeatLoop(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()

	// 启动先立即注册一次
	a.sendHeartbeat()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			a.mu.Lock()
			decom := a.isDecommissioned
			a.mu.Unlock()
			if decom {
				return
			}
			a.sendHeartbeat()
		}
	}
}

func (a *Agent) sendHeartbeat() {
	a.mu.Lock()
	if a.isDecommissioned {
		a.mu.Unlock()
		return
	}
	tasks := a.activeTask
	a.mu.Unlock()

	res := a.collectSystemResource()

	// 业务组件健康自检与主动上报告警 (磁盘满、只读挂载、内存超高)
	status := "online"
	if !a.isDiskReady() {
		status = "disk_waiting"
	}

	node := &model.Node{
		ID:            a.nodeID,
		Name:          a.cfg.NodeName,
		IP:            a.cfg.AdvertiseIP,
		Port:          a.cfg.Port,
		Role:          "worker",
		Status:        status,
		Version:       config.DisplayVersion(),
		Resource:      res,
		MountPoint:    a.cfg.DataDir,
		ActiveTasks:   tasks,
		SandboxStatus: a.cachedSandboxStatus(context.Background()),
		LastHeartbeat: time.Now(),
	}

	data, _ := json.Marshal(node)

	// 支持多个以逗号分隔的 Manager URL (主备高可用架构)
	mgrURLs := strings.Split(a.cfg.ManagerURL, ",")
	client := &http.Client{Timeout: 3 * time.Second}

	for _, rawURL := range mgrURLs {
		cleanURL := strings.TrimSpace(rawURL)
		if cleanURL == "" {
			continue
		}
		targetURL := fmt.Sprintf("%s/api/cluster/heartbeat", strings.TrimRight(cleanURL, "/"))
		req, err := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(data))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Cluster-Token", a.cfg.ClusterToken)

		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusGone {
				log.Printf("[Worker] 收到管理节点 410 Gone (该节点已从集群移除注销)，执行自动下线停止...")
				model.SafeGo("worker_auto_decommission", func() {
					a.executeDecommission()
				})
				return
			}
			if resp.StatusCode == http.StatusOK {
				// 心跳成功送达当前活跃的管理节点
				return
			}
		}
	}
	log.Printf("[Worker] 向管理节点 (%s) 发送心跳均未能成功响应", a.cfg.ManagerURL)
}

func (a *Agent) handleDecommission(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !a.VerifyClusterToken(token) {
		http.Error(w, "Token 验证失败", http.StatusUnauthorized)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":  "ok",
		"message": "Worker 已收到下线注销指令，正在执行清理并停止服务",
	})

	model.SafeGo("worker_manual_decommission", func() {
		a.executeDecommission()
	})
}

func (a *Agent) executeDecommission() {
	a.mu.Lock()
	if a.isDecommissioned {
		a.mu.Unlock()
		return
	}
	a.isDecommissioned = true
	a.mu.Unlock()

	log.Printf("[Worker Agent] 收到集群注销指令，正在停用服务与注销守护进程...")

	// 1. 如果存在由 Manager 一键部署注册的 Systemd 服务，主动停止并禁用服务文件，防止 Systemd 自动拉起
	stopServiceCmd := fmt.Sprintf(`
		for svc in /etc/systemd/system/dist-log-worker-*.service /etc/systemd/system/dist-log-worker.service; do
			if [ -f "$svc" ]; then
				sname=$(basename "$svc")
				if grep -q "port=%d" "$svc" 2>/dev/null || grep -q "%s" "$svc" 2>/dev/null; then
					sudo -n systemctl stop "$sname" 2>/dev/null || systemctl stop "$sname" 2>/dev/null || true
					sudo -n systemctl disable "$sname" 2>/dev/null || systemctl disable "$sname" 2>/dev/null || true
					sudo -n rm -f "$svc" 2>/dev/null || rm -f "$svc" 2>/dev/null || true
					sudo -n systemctl daemon-reload 2>/dev/null || systemctl daemon-reload 2>/dev/null || true
				fi
			fi
		done
	`, a.cfg.Port, a.cfg.DataDir)
	_ = exec.Command("sh", "-c", stopServiceCmd).Run()

	// 2. 异步优雅停止 HTTP 服务并退出
	model.SafeGo("worker_shutdown_exit", func() {
		time.Sleep(500 * time.Millisecond)
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if a.server != nil {
			_ = a.server.Shutdown(ctx)
		}
		os.Exit(0)
	})
}

// ReportAlarm 业务组件向管理节点主动上报告警事件 (支持多 Manager 故障自动转移与防风暴消抖)
func (a *Agent) ReportAlarm(alarmType, severity, title, message string) {
	a.alarmMu.Lock()
	lastTime, exists := a.alarmCooldown[alarmType]
	if exists && time.Since(lastTime) < 30*time.Second {
		a.alarmMu.Unlock()
		return // 30秒内同类告警限频消抖
	}
	a.alarmCooldown[alarmType] = time.Now()
	a.alarmMu.Unlock()

	reqPayload := model.AlarmReportReq{
		NodeID:    a.nodeID,
		AlarmType: alarmType,
		Severity:  severity,
		Title:     title,
		Message:   message,
	}
	data, _ := json.Marshal(reqPayload)

	mgrURLs := strings.Split(a.cfg.ManagerURL, ",")
	client := &http.Client{Timeout: 3 * time.Second}

	for _, rawURL := range mgrURLs {
		cleanURL := strings.TrimSpace(rawURL)
		if cleanURL == "" {
			continue
		}
		targetURL := fmt.Sprintf("%s/api/alarms/report", strings.TrimRight(cleanURL, "/"))
		req, err := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(data))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Cluster-Token", a.cfg.ClusterToken)

		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				log.Printf("[Worker Alarm] 成功上报告警 [%s] 到管理节点 (%s): %s", alarmType, cleanURL, title)
				return
			}
		}
	}
	log.Printf("[Worker Alarm] 上报告警 [%s] 到管理节点失败: %s", alarmType, title)
}

// ResolveAlarm 向管理节点上报故障自愈，自动将 active 状态的告警标记为 resolved
func (a *Agent) ResolveAlarm(alarmType string) {
	reqPayload := model.AlarmReportReq{
		NodeID:    a.nodeID,
		AlarmType: alarmType,
		Action:    "resolve",
	}
	data, _ := json.Marshal(reqPayload)

	mgrURLs := strings.Split(a.cfg.ManagerURL, ",")
	client := &http.Client{Timeout: 3 * time.Second}

	for _, rawURL := range mgrURLs {
		cleanURL := strings.TrimSpace(rawURL)
		if cleanURL == "" {
			continue
		}
		targetURL := fmt.Sprintf("%s/api/alarms/report", strings.TrimRight(cleanURL, "/"))
		req, err := http.NewRequest(http.MethodPost, targetURL, bytes.NewReader(data))
		if err != nil {
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Cluster-Token", a.cfg.ClusterToken)

		resp, err := client.Do(req)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
		}
	}
}

// checkSelfHealth 检查业务组件健康状态，发现异常及时上报告警；恢复后自动触发自愈消警
func (a *Agent) checkSelfHealth(res model.SystemResource) {
	// 0. 专用物理存储盘挂载就绪状态检查与告警
	if a.cfg.DiskDev != "" || a.cfg.MountPoint != "" {
		if !a.isDiskReady() {
			a.ReportAlarm(
				model.AlarmTypeDiskReadOnly,
				model.SeverityCritical,
				fmt.Sprintf("专用存储磁盘 (%s) 尚未就绪或挂载失败", a.cfg.DiskDev),
				fmt.Sprintf("计算节点 %s 绑定物理磁盘 %s (挂载点: %s) 当前未挂载成功，容量上报置0并已暂停写入以保护系统盘", a.cfg.NodeName, a.cfg.DiskDev, a.cfg.MountPoint),
			)
		} else {
			// 磁盘恢复正常就绪挂载：触发自愈消警
			a.ResolveAlarm(model.AlarmTypeDiskReadOnly)
		}
	}

	// 1. 磁盘空间严重不足检测与自愈
	if res.DiskFreeMB > 0 {
		if res.DiskFreeMB < 1024 {
			a.ReportAlarm(
				model.AlarmTypeDiskFull,
				model.SeverityCritical,
				fmt.Sprintf("业务存储磁盘空间严重不足 (剩余 %d MB)", res.DiskFreeMB),
				fmt.Sprintf("计算节点 %s 存储目录 %s 可用空间仅剩 %d MB (< 1GB)，可能导致日志写入及解压失败，请尽快扩容或清理", a.cfg.NodeName, a.cfg.DataDir, res.DiskFreeMB),
			)
		} else if res.DiskFreeMB > 2048 {
			// 磁盘可用空间恢复至 2GB 以上，自动解除磁盘空间告急告警
			a.ResolveAlarm(model.AlarmTypeDiskFull)
		}
	}

	// 2. 存储挂载目录只读与 I/O 异常检测 (降频至 60s 且复用固定 marker 文件，避免频繁 create/unlink 冲击底层元数据服务 MDS)
	now := time.Now()
	if now.Sub(a.lastDiskCheck) >= 60*time.Second {
		a.lastDiskCheck = now
		markerFile := filepath.Join(a.cfg.DataDir, ".write_health.marker")
		f, err := os.OpenFile(markerFile, os.O_WRONLY|os.O_CREATE, 0644)
		if err != nil {
			a.ReportAlarm(
				model.AlarmTypeDiskReadOnly,
				model.SeverityCritical,
				"业务存储文件系统发生只读或 I/O 写入故障",
				fmt.Sprintf("计算节点 %s 存储目录 %s 无法打开/创建测试标记: %v，可能硬盘损坏或被内核置为只读模式", a.cfg.NodeName, a.cfg.DataDir, err),
			)
		} else {
			if _, wErr := f.WriteAt([]byte("ok\n"), 0); wErr != nil {
				a.ReportAlarm(
					model.AlarmTypeDiskReadOnly,
					model.SeverityCritical,
					"业务存储文件系统发生只读或 I/O 写入故障",
					fmt.Sprintf("计算节点 %s 存储目录 %s 无法写入测试标记: %v", a.cfg.NodeName, a.cfg.DataDir, wErr),
				)
			} else {
				// 磁盘写入正常：触发自愈消警，自动消除可能残留的 DISK_READONLY 故障告警
				a.ResolveAlarm(model.AlarmTypeDiskReadOnly)
			}
			_ = f.Close()
		}
	}

	// 3. 内存超高使用率检测与自愈
	if res.MemTotalMB > 0 {
		usageRatio := float64(res.MemUsedMB) / float64(res.MemTotalMB)
		if usageRatio > 0.92 {
			a.ReportAlarm(
				model.AlarmTypeHighMemory,
				model.SeverityWarning,
				fmt.Sprintf("业务节点内存占用过高 (%.1f%%)", usageRatio*100),
				fmt.Sprintf("计算节点 %s 当前内存已使用 %d MB / %d MB (%.1f%%)，面临 OOM 风险", a.cfg.NodeName, res.MemUsedMB, res.MemTotalMB, usageRatio*100),
			)
		} else if usageRatio < 0.80 {
			// 内存使用率回落至 80% 以下，自动解除高内存告警
			a.ResolveAlarm(model.AlarmTypeHighMemory)
		}
	}
}

// collectSystemResource 纯 Go 读取 Linux /proc 系统硬件及状态指标
func (a *Agent) collectSystemResource() model.SystemResource {
	res := model.SystemResource{
		OS:   runtime.GOOS,
		Arch: runtime.GOARCH,
	}

	// 磁盘空间 (采集总容量、已用容量、可用容量与使用率)
	// 防穿透防护：若配置了专用物理存储盘但当前未处于就绪挂载状态，容量置 0，严禁穿透采集宿主机系统根分区
	if (a.cfg.DiskDev != "" || a.cfg.MountPoint != "") && !a.isDiskReady() {
		res.DiskTotalMB = 0
		res.DiskUsedMB = 0
		res.DiskFreeMB = 0
		res.DiskUsedPercent = 0
	} else {
		totalBytes, usedBytes, freeBytes, err := getDiskCapacity(a.cfg.DataDir)
		if err == nil {
			totalMB := totalBytes / (1024 * 1024)
			freeMB := freeBytes / (1024 * 1024)
			usedMB := usedBytes / (1024 * 1024)
			res.DiskTotalMB = totalMB
			res.DiskUsedMB = usedMB
			res.DiskFreeMB = freeMB
			if totalMB > 0 {
				res.DiskUsedPercent = float64(usedMB) / float64(totalMB) * 100
			}
		}
	}

	// 内存读取 /proc/meminfo
	if memData, err := os.ReadFile("/proc/meminfo"); err == nil {
		lines := strings.Split(string(memData), "\n")
		var totalKB, freeKB, buffersKB, cachedKB int64
		for _, line := range lines {
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				val, _ := strconv.ParseInt(fields[1], 10, 64)
				switch fields[0] {
				case "MemTotal:":
					totalKB = val
				case "MemFree:":
					freeKB = val
				case "Buffers:":
					buffersKB = val
				case "Cached:":
					cachedKB = val
				}
			}
		}
		res.MemTotalMB = totalKB / 1024
		usedKB := totalKB - freeKB - buffersKB - cachedKB
		if usedKB < 0 {
			usedKB = 0
		}
		res.MemUsedMB = usedKB / 1024
	}

	// CPU 利用率估算 (读取 /proc/loadavg 1分钟负载折算百分比)
	res.CPUPercent = readCPULoadPercent()
	return res
}

// readCPULoadPercent 读取 Linux /proc/loadavg 计算真实的活跃 CPU 百分比
func readCPULoadPercent() float64 {
	data, err := os.ReadFile("/proc/loadavg")
	if err != nil {
		return 0.0
	}
	fields := strings.Fields(string(data))
	if len(fields) > 0 {
		if load1, err := strconv.ParseFloat(fields[0], 64); err == nil {
			numCPU := float64(runtime.NumCPU())
			if numCPU <= 0 {
				numCPU = 1.0
			}
			pct := (load1 / numCPU) * 100.0
			if pct > 100.0 {
				pct = 100.0
			}
			if pct < 0.0 {
				pct = 0.0
			}
			return pct
		}
	}
	return 0.0
}

func (a *Agent) handleUpgrade(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !a.VerifyClusterToken(token) {
		http.Error(w, "Token 验证失败", http.StatusUnauthorized)
		return
	}

	// 限制二进制上传大小，最大 300MB
	r.Body = http.MaxBytesReader(w, r.Body, 300<<20)

	// 获取 Worker 本地安装二进制路径
	currentBin := getWorkerInstallBinPath()
	binDir := filepath.Dir(currentBin)
	_ = os.MkdirAll(binDir, 0755)

	tmpBin := filepath.Join(binDir, fmt.Sprintf(".dist-log-analyzer.worker_upgrade.%d", time.Now().UnixNano()))
	outFile, err := os.OpenFile(tmpBin, os.O_CREATE|os.O_WRONLY, 0755)
	if err != nil {
		http.Error(w, fmt.Sprintf("创建临时升级文件失败: %v", err), http.StatusInternalServerError)
		return
	}

	_, err = io.Copy(outFile, r.Body)
	_ = outFile.Close()
	if err != nil {
		_ = os.Remove(tmpBin)
		http.Error(w, fmt.Sprintf("写入升级程序失败: %v", err), http.StatusInternalServerError)
		return
	}
	_ = os.Chmod(tmpBin, 0755)

	// 探针自检新二进制合法性
	testCmd := exec.Command(tmpBin, "--help")
	if out, testErr := testCmd.CombinedOutput(); testErr != nil {
		_ = os.Remove(tmpBin)
		http.Error(w, fmt.Sprintf("新版本程序架构兼容性预检失败: %v, 输出: %s", testErr, string(out)), http.StatusBadRequest)
		return
	}

	// 备份旧版本
	binBak := currentBin + ".bak"
	if _, err := os.Stat(currentBin); err == nil {
		_ = os.Rename(currentBin, binBak)
	}

	// 原子替换为新版本
	if err := os.Rename(tmpBin, currentBin); err != nil {
		if _, statErr := os.Stat(binBak); statErr == nil {
			_ = os.Rename(binBak, currentBin)
		}
		_ = os.Remove(tmpBin)
		http.Error(w, fmt.Sprintf("原子覆盖新版本程序失败: %v", err), http.StatusInternalServerError)
		return
	}
	_ = os.Chmod(currentBin, 0755)

	log.Printf("[Worker Agent] 节点 %s 成功接收并升级了主程序二进制 (目标: %s)，准备平滑重启", a.nodeID, currentBin)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":      "ok",
		"message":     fmt.Sprintf("Worker 节点 %s 主程序替换成功，即将平滑热重启", a.nodeID),
		"backup_file": binBak,
	})

	// 异步延迟 500ms 触发平滑重启，让 HTTP 响应顺利完成交付
	model.SafeGo("worker_restart_service", func() {
		time.Sleep(500 * time.Millisecond)
		a.restartWorkerService()
	})
}

func (a *Agent) restartWorkerService() {
	// 若当前处于测试环境 (go test)，禁止触发实际服务重启或进程退出
	if strings.Contains(os.Args[0], ".test") || flag.Lookup("test.v") != nil {
		log.Printf("[Worker Agent] 当前处于单元测试环境，跳过真实服务重启")
		return
	}

	// 1. 先探测是否处于真实活跃且运行中的 systemd 环境
	systemdActive := false
	if _, err := exec.LookPath("systemctl"); err == nil {
		if checkOut, checkErr := exec.Command("systemctl", "is-system-running").CombinedOutput(); checkErr == nil {
			systemdActive = true
		} else {
			str := string(checkOut)
			if strings.Contains(str, "running") || strings.Contains(str, "degraded") {
				systemdActive = true
			}
		}
	}

	if systemdActive {
		// 收集所有匹配的 Worker 服务清单，优先重启当前专属磁盘服务
		var targetServices []string
		diskName := ""
		if a.cfg.DiskDev != "" {
			diskName = filepath.Base(a.cfg.DiskDev)
		}
		if diskName != "" {
			targetServices = append(targetServices, fmt.Sprintf("dist-log-worker-%s.service", diskName))
		}

		out, _ := exec.Command("systemctl", "list-units", "--type=service", "--state=running", "--no-pager").Output()
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, "dist-log-worker") {
				fields := strings.Fields(line)
				for _, f := range fields {
					if strings.HasSuffix(f, ".service") && strings.Contains(f, "dist-log-worker") {
						targetServices = append(targetServices, f)
						break
					}
				}
			}
		}
		targetServices = append(targetServices, "dist-log-worker.service")

		restarted := false
		for _, svc := range targetServices {
			if err := exec.Command("systemctl", "restart", svc).Run(); err == nil {
				log.Printf("[Worker Agent] 成功通过 systemctl 重启服务: %s", svc)
				restarted = true
			}
		}
		if restarted {
			return
		}
	}

	// 2. 兜底平滑自重启保障 (非 systemd / 容器 / 脚本直接启动场景)
	log.Printf("[Worker Agent] 未检测到活跃 systemd 守护服务或 systemctl 重启未生效，执行原地自重启...")

	currentBin := getWorkerInstallBinPath()
	cmdArgs := os.Args
	if cmdlineBytes, err := os.ReadFile("/proc/self/cmdline"); err == nil {
		parts := strings.Split(string(cmdlineBytes), "\x00")
		var cleanArgs []string
		for _, p := range parts {
			if p != "" {
				cleanArgs = append(cleanArgs, p)
			}
		}
		if len(cleanArgs) > 0 {
			cmdArgs = cleanArgs
		}
	}

	// 优雅关闭当前老 HTTP 服务器释放端口
	if a.server != nil {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		_ = a.server.Shutdown(ctx)
		cancel()
	}

	// 在独立进程组中拉起新版本二进制
	newCmd := exec.Command(currentBin, cmdArgs[1:]...)
	newCmd.Env = os.Environ()
	newCmd.Stdout = os.Stdout
	newCmd.Stderr = os.Stderr
	setDetachedProcGroup(newCmd)
	if err := newCmd.Start(); err == nil {
		log.Printf("[Worker Agent] 成功平滑拉起新版本 Worker 进程 (PID: %d)，旧进程退出", newCmd.Process.Pid)
		os.Exit(0)
	} else {
		log.Printf("[Worker Agent] 原地拉起新进程失败: %v，尝试退出当前进程由守护程序拉起", err)
		os.Exit(0)
	}
}

func getWorkerInstallBinPath() string {
	candidates := []string{
		"/opt/dist-log-analyzer/bin/dist-log-analyzer",
	}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, filepath.Join(home, ".dist-log-analyzer", "bin", "dist-log-analyzer"))
	}
	if currentExec, err := os.Executable(); err == nil {
		candidates = append([]string{currentExec}, candidates...)
	}

	for _, p := range candidates {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	return "/opt/dist-log-analyzer/bin/dist-log-analyzer"
}

// handleLogs 获取 Worker 实例的实时运行日志（支持 systemd journal 与本地日志文件）
func (a *Agent) handleLogs(w http.ResponseWriter, r *http.Request) {
	if !a.checkClusterAuth(w, r) {
		return
	}

	linesStr := r.URL.Query().Get("lines")
	lines := 200
	if n, err := strconv.Atoi(linesStr); err == nil && n > 0 {
		if n > 2000 {
			n = 2000
		}
		lines = n
	}

	diskName := ""
	if a.cfg.DiskDev != "" {
		diskName = filepath.Base(a.cfg.DiskDev)
	}

	var logs strings.Builder

	// 1. 优先尝试从 systemd journal 获取精准专属服务日志
	svcCandidates := []string{}
	if diskName != "" {
		svcCandidates = append(svcCandidates, fmt.Sprintf("dist-log-worker-%s.service", diskName))
	}
	svcCandidates = append(svcCandidates, "dist-log-worker.service")

	journalFound := false
	for _, svc := range svcCandidates {
		out, err := exec.Command("journalctl", "-u", svc, "-n", strconv.Itoa(lines), "--no-pager").Output()
		if err == nil && len(bytes.TrimSpace(out)) > 0 {
			logs.WriteString(fmt.Sprintf("# [Systemd Service: %s] 最近 %d 行运行日志:\n", svc, lines))
			logs.Write(out)
			journalFound = true
			break
		}
	}

	// 2. 若未从 journalctl 采集到，则从本地日志目录回退读取
	if !journalFound {
		logDirs := []string{
			filepath.Join(filepath.Dir(a.cfg.DataDir), "logs"),
			"/opt/dist-log-worker/logs",
			"/opt/dist-log-analyzer/logs",
			"./logs",
		}

		fileCandidates := []string{}
		if diskName != "" {
			fileCandidates = append(fileCandidates, fmt.Sprintf("worker-%s.log", diskName))
		}
		fileCandidates = append(fileCandidates, "worker.log", "install.log")

		var targetLogFile string
		for _, dir := range logDirs {
			for _, fn := range fileCandidates {
				fp := filepath.Join(dir, fn)
				if fi, err := os.Stat(fp); err == nil && !fi.IsDir() {
					targetLogFile = fp
					break
				}
			}
			if targetLogFile != "" {
				break
			}
		}

		if targetLogFile != "" {
			out, err := exec.Command("tail", "-n", strconv.Itoa(lines), targetLogFile).Output()
			if err == nil {
				logs.WriteString(fmt.Sprintf("# [Log File: %s] 最近 %d 行日志:\n", targetLogFile, lines))
				logs.Write(out)
			} else {
				logs.WriteString(fmt.Sprintf("读取日志文件失败: %v\n", err))
			}
		} else {
			logs.WriteString(fmt.Sprintf("当前节点未检测到 systemd 守护日志或专属日志文件 (Node: %s, 端口: %d, 磁盘: %s)\n",
				a.cfg.NodeName, a.cfg.Port, a.cfg.DiskDev))
		}
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	_, _ = w.Write([]byte(logs.String()))
}
