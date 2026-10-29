package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/md5"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/indexer"
	"dist-log-analyzer/internal/model"
)

func (s *Server) handleHAStatus(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !s.VerifyClusterToken(token) {
		if _, err := s.authenticate(r); err != nil {
			http.Error(w, "未授权访问", http.StatusUnauthorized)
			return
		}
	}
	status := s.ha.GetStatus()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(status)
}

func (s *Server) handleHAConfig(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		token := r.Header.Get("X-Cluster-Token")
		if !s.VerifyClusterToken(token) {
			if _, err := s.authenticate(r); err != nil {
				http.Error(w, "未授权访问", http.StatusUnauthorized)
				return
			}
		}
		cfg := s.ha.GetConfig()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cfg)
	case http.MethodPost:
		user, err := s.authenticate(r)
		if err != nil || user == nil || user.Role != model.RoleAdmin {
			http.Error(w, "需要管理员权限", http.StatusForbidden)
			return
		}
		var req config.HAConfig
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}

		// 持久化到 store
		if err := s.store.SaveHAConfig(&req); err != nil {
			http.Error(w, "持久化保存高可用配置失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		// 动态热更新到运行中的 HAManager
		if err := s.ha.UpdateConfig(req); err != nil {
			http.Error(w, "动态更新高可用配置失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"message": "高可用与网络自检配置已保存并立即热生效",
			"config":  s.ha.GetConfig(),
			"status":  s.ha.GetStatus(),
		})
	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handleHAHeartbeat(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	// 验证集群通信 Token
	token := r.Header.Get("X-Cluster-Token")
	if !s.VerifyClusterToken(token) {
		http.Error(w, "Unauthorized cluster token", http.StatusUnauthorized)
		return
	}

	res := map[string]interface{}{
		"role":      s.ha.role,
		"mode":      s.ha.mode,
		"node_name": s.cfg.NodeName,
		"timestamp": time.Now().Unix(),
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(res)
}

func (s *Server) handleHASnapshot(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !s.VerifyClusterToken(token) {
		http.Error(w, "Unauthorized cluster token", http.StatusUnauthorized)
		return
	}

	// 1. 获取当前最新 TxID
	txID, err := s.store.CurrentTxID()
	if err == nil {
		etag := fmt.Sprintf(`W/"tx-%d"`, txID)
		w.Header().Set("ETag", etag)
		w.Header().Set("X-DB-TxID", strconv.Itoa(txID))

		// 检查条件请求头 If-None-Match 或 X-Last-TxID
		clientETag := r.Header.Get("If-None-Match")
		clientTxIDStr := r.Header.Get("X-Last-TxID")
		if clientETag == etag || (clientTxIDStr != "" && clientTxIDStr == strconv.Itoa(txID)) {
			// 数据无任何变动，直接返回 304 Not Modified，节省全量网络流与备机 DB 重载开销
			w.WriteHeader(http.StatusNotModified)
			return
		}
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename=\"analyzer.db.snapshot\"")

	written, err := s.store.ExportSnapshot(w)
	if err != nil {
		log.Printf("[HA Snapshot] 导出快照流失败: %v (已写入 %d 字节)", err, written)
	} else {
		log.Printf("[HA Snapshot] 成功向备节点输出数据库快照流 (大小: %d 字节, TxID: %d)", written, txID)
	}
}

func (s *Server) handleHASwitchover(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	user, err := s.authenticate(r)
	if err != nil || user == nil || user.Role != model.RoleAdmin {
		http.Error(w, "需要管理员权限", http.StatusForbidden)
		return
	}

	if err := s.ha.Switchover(); err != nil {
		http.Error(w, fmt.Sprintf("主备平滑倒换失败: %v", err), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"message": "主备平滑倒换成功",
		"status":  s.ha.GetStatus(),
	})
}

func (s *Server) handleHAPromote(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !s.VerifyClusterToken(token) {
		http.Error(w, "Unauthorized cluster token", http.StatusUnauthorized)
		return
	}

	if err := s.ha.PromoteToActive("收到对端平滑倒换请求"); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("OK"))
}

func (s *Server) handleHADemote(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	token := r.Header.Get("X-Cluster-Token")
	if !s.VerifyClusterToken(token) {
		http.Error(w, "Unauthorized cluster token", http.StatusUnauthorized)
		return
	}

	if err := s.ha.DemoteToStandby("收到对端平滑倒换请求"); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("OK"))
}

// ================= 告警系统 API 与节点心跳存活后台巡检 =================

// startNodeHealthAndAlarmMonitor 后台定时巡检 Worker 节点心跳，感知失联并自动触发/消警

func (s *Server) handleRetentionSettings(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusUnauthorized)
		return
	}

	if r.Method == http.MethodGet {
		cfg, err := s.store.GetRetentionConfig()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(cfg)
		return
	}

	if r.Method == http.MethodPut || r.Method == http.MethodPost {
		if !currentUser.HasPermission(model.PermRetentionManage) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
			return
		}
		var newCfg model.RetentionConfig
		if err := json.NewDecoder(r.Body).Decode(&newCfg); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}

		if newCfg.RetentionDays < 0 {
			newCfg.RetentionDays = 0
		}
		if newCfg.HighWatermarkPercent <= 0 || newCfg.HighWatermarkPercent > 100 {
			newCfg.HighWatermarkPercent = 85
		}
		if newCfg.EmergencyWatermarkPercent <= 0 || newCfg.EmergencyWatermarkPercent > 100 {
			newCfg.EmergencyWatermarkPercent = 92
		}
		if newCfg.TargetWatermarkPercent <= 0 || newCfg.TargetWatermarkPercent >= newCfg.EmergencyWatermarkPercent {
			newCfg.TargetWatermarkPercent = 75
		}

		var cleanTags []string
		tagSeen := make(map[string]bool)
		for _, t := range newCfg.ExemptTags {
			t = strings.TrimSpace(t)
			if t != "" && !tagSeen[t] {
				tagSeen[t] = true
				cleanTags = append(cleanTags, t)
			}
		}
		newCfg.ExemptTags = cleanTags

		var cleanPrefixes []string
		prefixSeen := make(map[string]bool)
		for _, p := range newCfg.DefaultMergePrefixes {
			for _, part := range strings.FieldsFunc(p, func(r rune) bool {
				return r == ',' || r == '，' || r == ';' || r == '；'
			}) {
				trimmed := strings.TrimSpace(part)
				trimmed = strings.Trim(trimmed, "\"'`“”‘’")
				if trimmed != "" && !prefixSeen[trimmed] {
					prefixSeen[trimmed] = true
					cleanPrefixes = append(cleanPrefixes, trimmed)
				}
			}
		}
		newCfg.DefaultMergePrefixes = cleanPrefixes

		if err := s.store.SaveRetentionConfig(&newCfg); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "system", "retention_update", "retention_config", "生命周期与高水位配置",
			fmt.Sprintf("保留天数: %d, 高水位: %d%%, 紧急水位: %d%%, 目标水位: %d%%",
				newCfg.RetentionDays, newCfg.HighWatermarkPercent, newCfg.EmergencyWatermarkPercent, newCfg.TargetWatermarkPercent),
			"success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(newCfg)
		return
	}

	http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
}

// handleSystemBackup 在线无锁热快照导出备份
func (s *Server) handleSystemBackup(w http.ResponseWriter, r *http.Request) {
	// 支持从 Authorization Header 或 URL query ?token=... 鉴权
	token := r.URL.Query().Get("token")
	var currentUser *model.User
	var err error
	if token != "" {
		if u, ok := s.sessions.Load(token); ok {
			currentUser, err = s.store.GetUserByUsername(u.(string))
		}
	}
	if currentUser == nil {
		currentUser, err = s.authenticate(r)
	}
	if err != nil || currentUser == nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅系统管理员可执行数据库热备份导出", http.StatusUnauthorized)
		return
	}

	filename := fmt.Sprintf("analyzer-backup-%s.db", time.Now().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, filename))

	if err := s.store.BackupSnapshot(w); err != nil {
		log.Printf("[Backup] 导出数据库热快照异常: %v", err)
		http.Error(w, fmt.Sprintf("备份失败: %v", err), http.StatusInternalServerError)
		return
	}

	s.RecordAuditLog(r, currentUser, "system", "backup", "snapshot", filename, "导出系统数据库热快照", "success", "", 0)
}

// handleNodeMaintenance 设置节点维护模式 (Drain / Maintenance Mode)

func (s *Server) handleSystemUpgrade(w http.ResponseWriter, r *http.Request) {
	startTime := time.Now()
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil || currentUser.Role != model.RoleAdmin {
		http.Error(w, "仅系统管理员可执行在线平滑升级", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	if err := r.ParseMultipartForm(300 << 20); err != nil {
		http.Error(w, "解析上传表单失败: "+err.Error(), http.StatusBadRequest)
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	file, header, err := r.FormFile("package")
	if err != nil {
		file, header, err = r.FormFile("file")
	}
	if err != nil {
		http.Error(w, "请提供要升级的安装包文件 (package)", http.StatusBadRequest)
		return
	}
	defer file.Close()

	tempDir, err := os.MkdirTemp("", "upgrade_pkg_*")
	if err != nil {
		http.Error(w, "创建升级临时环境失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	targetBin, err := extractUpgradeBinary(tempDir, header.Filename, file)
	if err != nil {
		_ = os.RemoveAll(tempDir)
		s.RecordAuditLog(r, currentUser, "系统升级", "平滑升级系统", header.Filename, "校验安装包", "升级包校验失败: "+err.Error(), "failed", err.Error(), time.Since(startTime).Milliseconds())
		http.Error(w, "升级包校验失败: "+err.Error(), http.StatusBadRequest)
		return
	}

	// 计算目标程序二进制 MD5 校验码
	var packageMD5 string
	if binBytes, readErr := os.ReadFile(targetBin); readErr == nil {
		packageMD5 = fmt.Sprintf("%x", md5.Sum(binBytes))
	}

	currentBin := getSystemInstallBinPath()
	binBak := currentBin + ".bak"
	binDir := filepath.Dir(currentBin)
	_ = os.MkdirAll(binDir, 0755)
	tmpBin := filepath.Join(binDir, fmt.Sprintf(".dist-log-analyzer.upgrade.%d", time.Now().UnixNano()))

	// 先将目标二进制写入同目录临时文件
	if err := copyFile(targetBin, tmpBin); err != nil {
		_ = os.Remove(tmpBin)
		_ = os.RemoveAll(tempDir)
		s.RecordAuditLog(r, currentUser, "系统升级", "平滑升级系统", header.Filename, "写入目标程序", "写入程序失败: "+err.Error(), "failed", err.Error(), time.Since(startTime).Milliseconds())
		http.Error(w, "写入目标程序目录失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	_ = os.Chmod(tmpBin, 0755)

	// 升级前安全护栏：自动对当前 bbolt 核心数据库进行只读一致性事务热快照备份
	backupDir := filepath.Join(s.store.GetDataDir(), "backups")
	_ = os.MkdirAll(backupDir, 0755)
	dbBackupPath := filepath.Join(backupDir, fmt.Sprintf("analyzer_db_pre_upgrade_%s.db", time.Now().Format("20060102_150405")))
	if err := s.store.BackupTo(dbBackupPath); err != nil {
		log.Printf("⚠️ [System Upgrade] 升级前数据库热快照备份失败: %v", err)
	} else {
		log.Printf("✔ [System Upgrade] 升级前核心数据库已安全热备份至: %s", dbBackupPath)
	}

	// 备份当前旧版本至 .bak (通过 rename 或 copy)
	if _, err := os.Stat(currentBin); err == nil {
		_ = os.Rename(currentBin, binBak)
	}

	// 原子覆盖为新版本 (同文件系统 rename 彻底避免 Linux text file busy 问题)
	if err := os.Rename(tmpBin, currentBin); err != nil {
		if _, statErr := os.Stat(binBak); statErr == nil {
			_ = os.Rename(binBak, currentBin)
		}
		_ = os.Remove(tmpBin)
		_ = os.RemoveAll(tempDir)
		s.RecordAuditLog(r, currentUser, "系统升级", "平滑升级系统", header.Filename, "原子替换程序", "原子替换失败: "+err.Error(), "failed", err.Error(), time.Since(startTime).Milliseconds())
		http.Error(w, "原子替换目标程序文件失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	_ = os.Chmod(currentBin, 0755)

	log.Printf("[System Upgrade] 管理员 %s 成功上传并更新了 Manager 本地程序版本 (来源: %s, 目标: %s)，准备协同分发升级各 Worker 节点",
		currentUser.Username, header.Filename, currentBin)

	// 同步提取并更新升级包内附带的各平台 Agent 客户端最新安装包
	updatedPackages := s.syncClientPackagesFromUpgrade(tempDir)
	if updatedPackages > 0 {
		log.Printf("[System Upgrade] 成功随系统升级同步更新了 %d 个平台 Agent 客户端最新安装包至 %s",
			updatedPackages, s.getPrimaryClientPackagesDir())
	}

	// 第二阶段：在 Manager 完成本地升级后，自动协同向各纳管 Worker 节点分发最新二进制并执行平滑升级
	workerResults := s.dispatchUpgradeToWorkers(currentBin)
	durationMs := time.Since(startTime).Milliseconds()

	overallStatus := "success"
	for _, wr := range workerResults {
		if wr.Status == "failed" {
			overallStatus = "partial_success"
			break
		}
	}

	upgradeMessage := fmt.Sprintf("系统已先完成 Manager 管理节点升级，并已协同向 %d 个 Worker 节点推送新版本，集群正在平滑重启生效...", len(workerResults))
	if updatedPackages > 0 {
		upgradeMessage += fmt.Sprintf("（已同步更新 %d 个 Agent 客户端最新安装包）", updatedPackages)
	}

	sourceVersion := config.DisplayVersion()
	targetVersion := detectPackageVersion(tempDir, targetBin, header.Filename)

	// 持久化存储 UpgradeLog
	upgradeLog := &model.UpgradeLog{
		ID:            fmt.Sprintf("upg_%d", startTime.UnixNano()),
		UpgradeTime:   startTime,
		Operator:      currentUser.Username,
		OperatorRole:  currentUser.Role,
		ClientIP:      getClientIP(r),
		PackageName:   header.Filename,
		PackageSize:   header.Size,
		PackageMD5:    packageMD5,
		SourceVersion: sourceVersion,
		TargetVersion: targetVersion,
		Status:        overallStatus,
		Message:       upgradeMessage,
		ManagerUpgrade: model.ManagerUpgradeResult{
			Status:     "success",
			TargetBin:  currentBin,
			BackupFile: binBak,
		},
		WorkerUpgrades: workerResults,
		BackupFile:     binBak,
		DurationMs:     durationMs,
		CreatedAt:      time.Now(),
	}
	if saveErr := s.store.SaveUpgradeLog(upgradeLog); saveErr != nil {
		log.Printf("⚠️ 保存系统升级日志失败: %v", saveErr)
	}

	// 记录系统升级操作审计日志
	s.RecordAuditLog(r, currentUser, "系统升级", "平滑升级系统", header.Filename,
		fmt.Sprintf("平滑升级系统 (版本跃迁: %s ➜ %s, 安装包: %s)", sourceVersion, targetVersion, header.Filename),
		fmt.Sprintf("源版本: %s, 目标版本: %s, 包大小: %d 字节, MD5: %s, 协同节点数: %d, 综合结果: %s",
			sourceVersion, targetVersion, header.Size, packageMD5, len(workerResults), overallStatus),
		"success", "", durationMs)

	// 立即向浏览器客户端返回成功状态，告知客户端全集群已进入升级与重连等待流程
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"status":          "upgrading",
		"message":         upgradeMessage,
		"package":         header.Filename,
		"source_version":  sourceVersion,
		"target_version":  targetVersion,
		"backup_file":     binBak,
		"manager_upgrade": map[string]interface{}{"status": "success", "target_bin": currentBin, "backup_file": binBak},
		"worker_upgrades": workerResults,
		"upgrade_log_id":  upgradeLog.ID,
	})

	// 延迟 800ms 触发滚动重启，确保当前 HTTP 响应已完整交付客户端网络栈
	go func() {
		time.Sleep(800 * time.Millisecond)
		_ = os.RemoveAll(tempDir)
		if _, err := exec.LookPath("systemctl"); err == nil {
			out, _ := exec.Command("systemctl", "list-units", "--type=service", "--state=running", "--no-pager").Output()
			restartedAny := false
			for _, line := range strings.Split(string(out), "\n") {
				if strings.Contains(line, "dist-log-manager") || strings.Contains(line, "dist-log-worker") {
					parts := strings.Fields(line)
					if len(parts) > 0 {
						_ = exec.Command("systemctl", "restart", parts[0]).Run()
						restartedAny = true
					}
				}
			}
			if !restartedAny {
				_ = exec.Command("systemctl", "restart", "dist-log-manager").Run()
			}
		}
	}()
}

// handleAuditLogs 查询用户变更操作审计日志 (支持多维条件过滤与分页)
func (s *Server) handleAuditLogs(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未登录或登录已过期", http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin && !currentUser.HasPermission(model.PermAuditView) {
		http.Error(w, "缺少查看审计日志权限 (audit:view)", http.StatusForbidden)
		return
	}

	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	pageSize, _ := strconv.Atoi(r.URL.Query().Get("page_size"))
	module := r.URL.Query().Get("module")
	action := r.URL.Query().Get("action")
	username := r.URL.Query().Get("username")
	status := r.URL.Query().Get("status")
	keyword := r.URL.Query().Get("keyword")
	startTimeStr := r.URL.Query().Get("start_time")
	endTimeStr := r.URL.Query().Get("end_time")

	filter := model.AuditLogFilter{
		Module:   module,
		Action:   action,
		Username: username,
		Status:   status,
		Keyword:  keyword,
		Page:     page,
		PageSize: pageSize,
	}

	if startTimeStr != "" {
		if t, err := parseFlexTime(startTimeStr); err == nil {
			filter.StartTime = &t
		}
	}
	if endTimeStr != "" {
		if t, err := parseFlexTime(endTimeStr); err == nil {
			filter.EndTime = &t
		}
	}

	logs, total, err := s.store.GetAuditLogs(filter)
	if err != nil {
		http.Error(w, "获取审计日志失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if logs == nil {
		logs = []model.AuditLog{}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"logs":      logs,
		"list":      logs,
		"total":     total,
		"page":      filter.Page,
		"page_size": filter.PageSize,
	})
}

// handleAuditModules 返回审计模块与常见动作字典供前端过滤
func (s *Server) handleAuditModules(w http.ResponseWriter, r *http.Request) {
	if _, err := s.authenticate(r); err != nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}
	modules := []map[string]interface{}{
		{"name": "用户管理", "actions": []string{"创建用户", "修改用户", "删除用户", "修改密码", "导入用户"}},
		{"name": "故障规则", "actions": []string{"新增规则", "修改规则", "删除规则", "批量导入规则", "重置预设规则"}},
		{"name": "误报治理", "actions": []string{"新增误报规则", "提交误报提案", "删除误报规则", "批准误报提案", "驳回误报提案", "删除误报提案"}},
		{"name": "系统升级", "actions": []string{"平滑升级系统"}},
		{"name": "日志归档", "actions": []string{"上传日志包", "删除日志包", "重新分析归档", "修改归档标签"}},
		{"name": "集群节点", "actions": []string{"注册计算节点", "注销计算节点", "切换维护模式", "迁移节点归档"}},
		{"name": "告警运维", "actions": []string{"确认告警", "解除告警", "删除告警", "清理已解除告警"}},
		{"name": "服务分类", "actions": []string{"新增分类", "修改分类", "删除分类"}},
		{"name": "预处理清洗", "actions": []string{"新增预处理规则", "修改预处理规则", "删除预处理规则"}},
		{"name": "AI知识库", "actions": []string{"新增术语", "修改术语", "删除术语", "批量导入术语", "新增业务流程", "修改业务流程", "删除业务流程", "更新AI知识库", "更新模型配置"}},
		{"name": "Token管理", "actions": []string{"创建Token", "删除Token", "启用Token", "吊销Token"}},
		{"name": "认证授权", "actions": []string{"用户登录", "退出登录"}},
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(modules)
}

// handleAuditExport 导出审计日志为标准 CSV 文件
func (s *Server) handleAuditExport(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未登录或登录已过期", http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin && !currentUser.HasPermission(model.PermAuditExport) {
		http.Error(w, "缺少导出审计日志权限 (audit:export)", http.StatusForbidden)
		return
	}

	module := r.URL.Query().Get("module")
	action := r.URL.Query().Get("action")
	username := r.URL.Query().Get("username")
	status := r.URL.Query().Get("status")
	keyword := r.URL.Query().Get("keyword")
	startTimeStr := r.URL.Query().Get("start_time")
	endTimeStr := r.URL.Query().Get("end_time")

	filter := model.AuditLogFilter{
		Module:   module,
		Action:   action,
		Username: username,
		Status:   status,
		Keyword:  keyword,
	}

	if startTimeStr != "" {
		if t, err := parseFlexTime(startTimeStr); err == nil {
			filter.StartTime = &t
		}
	}
	if endTimeStr != "" {
		if t, err := parseFlexTime(endTimeStr); err == nil {
			filter.EndTime = &t
		}
	}

	csvData, err := s.store.ExportAuditLogsCSV(filter)
	if err != nil {
		http.Error(w, "导出审计日志失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	// 记录导出审计日志动作本身
	s.RecordAuditLog(r, currentUser, "系统与安全审计", "导出审计日志", "CSV", "导出用户变更操作审计日志", fmt.Sprintf("模块: %s, 关键字: %s", module, keyword), "success", "", 0)

	filename := fmt.Sprintf("audit_logs_%s.csv", time.Now().Format("20060102_150405"))
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", filename))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(csvData)
}

// handleAuditClear 管理员按时间清理旧审计日志
func (s *Server) handleAuditClear(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil || !currentUser.HasPermission(model.PermAuditClear) {
		http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		Before string `json:"before"` // 截止时间，如 "2026-01-01"
		Days   int    `json:"days"`   // 或者保留天数，如清理 90 天前的日志
	}
	_ = json.NewDecoder(r.Body).Decode(&req)

	var beforeTime time.Time
	if req.Days > 0 {
		beforeTime = time.Now().AddDate(0, 0, -req.Days)
	} else if req.Before != "" {
		if t, err := parseFlexTime(req.Before); err == nil {
			beforeTime = t
		}
	}

	if beforeTime.IsZero() {
		http.Error(w, "请提供合法的清理截止时间 (before) 或保留天数 (days)", http.StatusBadRequest)
		return
	}

	deleted, err := s.store.ClearAuditLogs(beforeTime)
	if err != nil {
		http.Error(w, "清理审计日志失败: "+err.Error(), http.StatusInternalServerError)
		return
	}

	s.RecordAuditLog(r, currentUser, "系统与安全审计", "清理审计日志", "audit_logs", fmt.Sprintf("清理 %s 之前的旧审计日志", beforeTime.Format("2006-01-02 15:04:05")), fmt.Sprintf("清理条数: %d", deleted), "success", "", 0)

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"deleted": deleted,
		"message": fmt.Sprintf("已成功清理 %s 之前的 %d 条旧审计日志", beforeTime.Format("2006-01-02 15:04:05"), deleted),
	})
}

// handleSystemUpgradeLogs 查询系统历次升级日志列表
func (s *Server) handleSystemUpgradeLogs(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未登录或登录已过期", http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin && !currentUser.HasPermission(model.PermUpgradeView) {
		http.Error(w, "缺少查看系统升级日志权限 (upgrade:view)", http.StatusForbidden)
		return
	}

	logs, err := s.store.GetUpgradeLogs()
	if err != nil {
		http.Error(w, "获取系统升级日志失败: "+err.Error(), http.StatusInternalServerError)
		return
	}
	if logs == nil {
		logs = []model.UpgradeLog{}
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(logs)
}

// handleSystemUpgradeLogDetail 查询单次升级日志详情
func (s *Server) handleSystemUpgradeLogDetail(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未登录或登录已过期", http.StatusUnauthorized)
		return
	}
	if currentUser.Role != model.RoleAdmin && !currentUser.HasPermission(model.PermUpgradeView) {
		http.Error(w, "缺少查看系统升级日志权限 (upgrade:view)", http.StatusForbidden)
		return
	}

	id := r.URL.Query().Get("id")
	if id == "" {
		http.Error(w, "缺少升级日志 ID 参数", http.StatusBadRequest)
		return
	}

	logItem, err := s.store.GetUpgradeLog(id)
	if err != nil {
		http.Error(w, "未检索到对应的升级日志: "+err.Error(), http.StatusNotFound)
		return
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(logItem)
}

// WorkerUpgradeItem 记录单个 Worker 节点协同升级的反馈结果 (别名兼容 model.WorkerUpgradeItem)
type WorkerUpgradeItem = model.WorkerUpgradeItem

// dispatchUpgradeToWorkers 将最新版二进制程序协同分发至所有远端纳管的 Worker 节点执行平滑升级
func (s *Server) dispatchUpgradeToWorkers(binPath string) []WorkerUpgradeItem {
	var results []WorkerUpgradeItem
	nodes, err := s.store.ListNodes()
	if err != nil || len(nodes) == 0 {
		return results
	}

	binData, err := os.ReadFile(binPath)
	if err != nil {
		log.Printf("[System Upgrade] 读取待分发二进制文件失败: %v", err)
		return results
	}

	var wg sync.WaitGroup
	var mu sync.Mutex

	for _, n := range nodes {
		// 仅对 Worker 角色节点执行协同升级
		if n.Role != "worker" && n.Role != "" {
			continue
		}

		wg.Add(1)
		go func(node *model.Node) {
			defer wg.Done()
			item := WorkerUpgradeItem{
				NodeID:   node.ID,
				NodeName: node.Name,
				IP:       node.IP,
				Port:     node.Port,
			}

			upgradeURL := fmt.Sprintf("http://%s:%d/api/worker/upgrade", node.IP, node.Port)
			client := &http.Client{Timeout: 60 * time.Second}
			req, rErr := http.NewRequest(http.MethodPost, upgradeURL, bytes.NewReader(binData))
			if rErr != nil {
				item.Status = "failed"
				item.Message = "构造请求失败: " + rErr.Error()
			} else {
				req.Header.Set("X-Cluster-Token", s.cfg.ClusterToken)
				req.Header.Set("Content-Type", "application/octet-stream")
				resp, doErr := client.Do(req)
				if doErr != nil {
					item.Status = "failed"
					item.Message = "连接 Worker 失败: " + doErr.Error()
				} else {
					defer resp.Body.Close()
					respBody, _ := io.ReadAll(resp.Body)
					if resp.StatusCode != http.StatusOK {
						item.Status = "failed"
						item.Message = fmt.Sprintf("Worker 升级失败 (HTTP %d): %s", resp.StatusCode, string(respBody))
					} else {
						item.Status = "success"
						item.Message = "已成功推送新版本二进制并触发平滑热重启"
					}
				}
			}

			mu.Lock()
			results = append(results, item)
			mu.Unlock()
		}(n)
	}

	wg.Wait()
	return results
}

func extractUpgradeBinary(tempDir, filename string, reader io.Reader) (string, error) {
	pkgPath := filepath.Join(tempDir, filename)
	outFile, err := os.OpenFile(pkgPath, os.O_CREATE|os.O_WRONLY, 0755)
	if err != nil {
		return "", fmt.Errorf("创建升级临时文件失败: %v", err)
	}
	if _, err := io.Copy(outFile, reader); err != nil {
		_ = outFile.Close()
		return "", fmt.Errorf("写入升级包失败: %v", err)
	}
	_ = outFile.Close()

	var targetBin string
	if strings.HasSuffix(filename, ".tar.gz") || strings.HasSuffix(filename, ".tgz") {
		f, err := os.Open(pkgPath)
		if err != nil {
			return "", fmt.Errorf("打开升级安装包失败: %w", err)
		}
		defer f.Close()

		gzr, err := gzip.NewReader(f)
		if err != nil {
			return "", fmt.Errorf("解析 gzip 压缩流失败: %w", err)
		}
		defer gzr.Close()

		tr := tar.NewReader(gzr)
		cleanTempDir := filepath.Clean(tempDir) + string(os.PathSeparator)

		for {
			header, err := tr.Next()
			if err == io.EOF {
				break
			}
			if err != nil {
				return "", fmt.Errorf("解包 tar 失败: %w", err)
			}

			target := filepath.Join(tempDir, header.Name)
			cleanTarget := filepath.Clean(target)
			if !strings.HasPrefix(cleanTarget, cleanTempDir) && cleanTarget != filepath.Clean(tempDir) {
				return "", fmt.Errorf("Zip-Slip 路径安全拦截：检测到非法跨目录越界路径: %s", header.Name)
			}

			switch header.Typeflag {
			case tar.TypeDir:
				if err := os.MkdirAll(cleanTarget, 0755); err != nil {
					return "", err
				}
			case tar.TypeReg:
				if err := os.MkdirAll(filepath.Dir(cleanTarget), 0755); err != nil {
					return "", err
				}
				destFile, err := os.OpenFile(cleanTarget, os.O_CREATE|os.O_RDWR|os.O_TRUNC, header.FileInfo().Mode())
				if err != nil {
					return "", err
				}
				if _, err := io.Copy(destFile, tr); err != nil {
					_ = destFile.Close()
					return "", err
				}
				_ = destFile.Close()

				if header.Name == "dist-log-analyzer" || filepath.Base(header.Name) == "dist-log-analyzer" {
					targetBin = cleanTarget
				}
			}
		}
	} else {
		targetBin = pkgPath
	}

	if targetBin == "" {
		return "", fmt.Errorf("升级包内未找到有效的主程序 (dist-log-analyzer)")
	}

	_ = os.Chmod(targetBin, 0755)

	// 校验二进制是否为合法可执行文件 (Linux 下验证 ELF 4 字节魔数或合规可执行脚本)
	if runtime.GOOS == "linux" {
		binF, err := os.Open(targetBin)
		if err == nil {
			magic := make([]byte, 4)
			n, _ := binF.Read(magic)
			_ = binF.Close()
			isELF := n >= 4 && bytes.Equal(magic, []byte{0x7f, 'E', 'L', 'F'})
			isShebang := n >= 2 && bytes.Equal(magic[:2], []byte("#!"))
			if !isELF && !isShebang {
				return "", fmt.Errorf("新版本程序文件非法：未通过 Linux 可执行文件格式校验")
			}
		}
	}

	// 执行架构兼容性与执行探针自检
	testCmd := exec.Command(targetBin, "--help")
	if out, err := testCmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("新版本程序架构兼容性校验失败: %v, 输出: %s", err, string(out))
	}

	return targetBin, nil
}

// detectPackageVersion 智能探测目标安装包或解压后二进制文件的版本号
func detectPackageVersion(tempDir, targetBin, filename string) string {
	// 1. 优先查找解压目录内的 VERSION 文件
	var verFile string
	_ = filepath.Walk(tempDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && filepath.Base(path) == "VERSION" {
			verFile = path
			return filepath.SkipAll
		}
		return nil
	})
	if verFile != "" {
		if b, err := os.ReadFile(verFile); err == nil && len(bytes.TrimSpace(b)) > 0 {
			v := string(bytes.TrimSpace(b))
			if !strings.HasPrefix(v, "v") {
				v = "v" + v
			}
			return v
		}
	}

	// 2. 查找解压目录内的 version.json 文件
	var verJSON string
	_ = filepath.Walk(tempDir, func(path string, info os.FileInfo, err error) error {
		if err == nil && !info.IsDir() && filepath.Base(path) == "version.json" {
			verJSON = path
			return filepath.SkipAll
		}
		return nil
	})
	if verJSON != "" {
		if b, err := os.ReadFile(verJSON); err == nil {
			var v struct {
				Version string `json:"version"`
			}
			if json.Unmarshal(b, &v) == nil && v.Version != "" {
				res := v.Version
				if !strings.HasPrefix(res, "v") {
					res = "v" + res
				}
				return res
			}
		}
	}

	// 3. 执行目标程序探针：targetBin version
	if targetBin != "" {
		cmd := exec.Command(targetBin, "version")
		if out, err := cmd.Output(); err == nil {
			lines := strings.Split(string(out), "\n")
			for _, line := range lines {
				trimmed := strings.TrimSpace(line)
				if strings.HasPrefix(trimmed, "版本:") {
					res := strings.TrimSpace(strings.TrimPrefix(trimmed, "版本:"))
					if !strings.HasPrefix(res, "v") {
						res = "v" + res
					}
					return res
				}
			}
		}
	}

	// 4. 从包文件名尝试提取语义版本正则 (如 v1.1.4-0eb84b4 或 1.1.4)
	re := regexp.MustCompile(`(v?\d+\.\d+\.\d+(?:-[a-zA-Z0-9]+)?)`)
	if match := re.FindString(filename); match != "" {
		if !strings.HasPrefix(match, "v") {
			match = "v" + match
		}
		return match
	}

	return "未知版本"
}

// handleSystemVersion 查询当前系统构建与版本元数据
func (s *Server) handleSystemVersion(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(config.GetVersionInfo())
}

func getSystemInstallBinPath() string {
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

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	_ = os.MkdirAll(filepath.Dir(dst), 0755)
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0755)
	if err != nil {
		return err
	}
	defer out.Close()

	_, err = io.Copy(out, in)
	return err
}

// ================= 管理员文本预处理定制与变量掩码规则 =================

func (s *Server) handlePreprocessRules(w http.ResponseWriter, r *http.Request) {
	switch r.Method {
	case http.MethodGet:
		rules, err := s.store.ListPreprocessRules()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		if rules == nil {
			rules = []*model.PreprocessRule{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rules)

	case http.MethodPost:
		currentUser, err := s.authenticate(r)
		if err != nil || !currentUser.HasPermission(model.PermPreprocessManage) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
			return
		}
		var rule model.PreprocessRule
		if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
			http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}
		rule.Normalize()
		if strings.TrimSpace(rule.Name) == "" || strings.TrimSpace(rule.Pattern) == "" {
			http.Error(w, "规则名称与匹配正则表达式不能为空", http.StatusBadRequest)
			return
		}
		// 校验正则表达式合法性
		if _, err := regexp.Compile(rule.Pattern); err != nil {
			http.Error(w, fmt.Sprintf("无效的正则表达式: %v", err), http.StatusBadRequest)
			return
		}
		if rule.Type == "" {
			rule.Type = model.PreprocessTypeMask
		}
		if rule.Type == model.PreprocessTypeMask && rule.Replacement == "" {
			rule.Replacement = "<*>"
			rule.TargetValue = "<*>"
		}
		if rule.ID == "" {
			rule.ID = fmt.Sprintf("prep_rule_%d", time.Now().UnixNano())
		}
		if err := s.store.SavePreprocessRule(&rule); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "preprocess", "add", rule.ID, rule.Name,
			fmt.Sprintf("模式: %s, 替换目标: %s", rule.Pattern, rule.Replacement), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rule)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

func (s *Server) handlePreprocessRuleItem(w http.ResponseWriter, r *http.Request) {
	ruleID := strings.TrimPrefix(r.URL.Path, "/api/preprocess/rules/")
	if ruleID == "" {
		http.Error(w, "缺少 rule_id", http.StatusBadRequest)
		return
	}

	currentUser, err := s.authenticate(r)
	if err != nil || !currentUser.HasPermission(model.PermPreprocessManage) {
		http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
		return
	}

	switch r.Method {
	case http.MethodPut:
		var req model.PreprocessRule
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		req.Normalize()
		existing, err := s.store.GetPreprocessRule(ruleID)
		if err != nil || existing == nil {
			http.Error(w, "预处理规则未找到", http.StatusNotFound)
			return
		}
		if req.Pattern != "" {
			if _, pErr := regexp.Compile(req.Pattern); pErr != nil {
				http.Error(w, fmt.Sprintf("无效的正则表达式: %v", pErr), http.StatusBadRequest)
				return
			}
			existing.Pattern = req.Pattern
		}
		if req.Name != "" {
			existing.Name = req.Name
		}
		if req.Type != "" {
			existing.Type = req.Type
		}
		existing.Replacement = req.Replacement
		existing.TargetValue = req.TargetValue
		existing.Description = req.Description
		existing.Enabled = req.Enabled
		existing.Order = req.Order
		existing.Priority = req.Priority

		if err := s.store.SavePreprocessRule(existing); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "preprocess", "update", existing.ID, existing.Name,
			fmt.Sprintf("模式: %s, 启用: %v", existing.Pattern, existing.Enabled), "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(existing)

	case http.MethodDelete:
		existing, _ := s.store.GetPreprocessRule(ruleID)
		ruleName := ruleID
		if existing != nil && existing.Name != "" {
			ruleName = existing.Name
		}
		if err := s.store.DeletePreprocessRule(ruleID); err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}

		s.RecordAuditLog(r, currentUser, "preprocess", "delete", ruleID, ruleName,
			"删除预处理清洗规则", "success", "", 0)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "ok"})

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handlePreprocessTest 在线测试预处理与正则清洗效果
func (s *Server) handlePreprocessTest(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
		return
	}

	var req struct {
		SampleLog    string                  `json:"sample_log"`
		RawLog       string                  `json:"raw_log"`
		CustomRules  []*model.PreprocessRule `json:"custom_rules,omitempty"`
		UsePersisted *bool                   `json:"use_persisted"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	logText := req.SampleLog
	if logText == "" {
		logText = req.RawLog
	}

	// 规则集合：若未显式指定 use_persisted 为 false，则默认加载已启用的持久化规则
	usePersisted := true
	if req.UsePersisted != nil {
		usePersisted = *req.UsePersisted
	}

	var rulesToApply []*model.PreprocessRule
	if usePersisted {
		if stored, err := s.store.ListPreprocessRules(); err == nil {
			rulesToApply = append(rulesToApply, stored...)
		}
	}
	if len(req.CustomRules) > 0 {
		rulesToApply = append(rulesToApply, req.CustomRules...)
	}

	for _, r := range rulesToApply {
		r.Normalize()
	}

	cleaned, level, ts, matchedRules := indexer.PreprocessLogWithRulesDetailed(logText, rulesToApply)
	if matchedRules == nil {
		matchedRules = []string{}
	}

	// 进一步推导进入 Drain 聚类器后的模式模板 (Cluster Pattern)
	clusterPattern := ""
	if cleaned != "" {
		tokens := strings.Fields(cleaned)
		clusterPattern = strings.Join(tokens, " ")
	}

	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]interface{}{
		"raw_log":         logText,
		"sample_log":      logText,
		"cleaned":         cleaned,
		"cleaned_log":     cleaned,
		"level":           level,
		"extracted_level": level,
		"timestamp":       ts,
		"matched_rules":   matchedRules,
		"cluster_pattern": clusterPattern,
		"pattern":         clusterPattern,
	})
}

// ================= 自研分布式系统配置差分规则与调试台 API =================

// handleConfigDiffProfiles 列表与新增自研配置差分规则

func (s *Server) handleChartScripts(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}

	switch r.Method {
	case http.MethodGet:
		rules, err := s.store.ListChartScripts()
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rules)

	case http.MethodPost:
		if !currentUser.HasPermission(model.PermChartScriptManage) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
			return
		}

		contentType := r.Header.Get("Content-Type")
		var rule model.ChartScriptRule

		if strings.HasPrefix(contentType, "multipart/form-data") {
			// 表单上传本地脚本文件
			if err := r.ParseMultipartForm(10 << 20); err != nil { // 10MB
				http.Error(w, "解析表单数据失败: "+err.Error(), http.StatusBadRequest)
				return
			}
			defer func() {
				if r.MultipartForm != nil {
					_ = r.MultipartForm.RemoveAll()
				}
			}()
			rule.Name = strings.TrimSpace(r.FormValue("name"))
			rule.FilePattern = strings.TrimSpace(r.FormValue("file_pattern"))
			rule.Interpreter = strings.TrimSpace(r.FormValue("interpreter"))
			rule.Description = strings.TrimSpace(r.FormValue("description"))
			rule.DeviceExcludePattern = strings.TrimSpace(r.FormValue("device_exclude_pattern"))
			rule.DeviceIncludePattern = strings.TrimSpace(r.FormValue("device_include_pattern"))
			rule.Enabled = r.FormValue("enabled") == "true" || r.FormValue("enabled") == "on" || r.FormValue("enabled") == "1"
			rule.EnableCompare = r.FormValue("enable_compare") == "true" || r.FormValue("enable_compare") == "on" || r.FormValue("enable_compare") == "1"

			file, header, err := r.FormFile("script_file")
			if err == nil && header != nil {
				defer file.Close()
				buf := new(bytes.Buffer)
				if _, err := io.Copy(buf, file); err == nil {
					rule.ScriptContent = buf.String()
					rule.ScriptName = header.Filename
				}
			}
			// 若未传独立文件，则取表单中的 script_content 文本
			if rule.ScriptContent == "" {
				rule.ScriptContent = strings.TrimSpace(r.FormValue("script_content"))
			}
		} else {
			// 普通 JSON 提交
			if err := json.NewDecoder(r.Body).Decode(&rule); err != nil {
				http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
				return
			}
		}

		if rule.Name == "" || rule.FilePattern == "" || rule.ScriptContent == "" {
			http.Error(w, "规则名称、目标文件名匹配正则与脚本内容均不可为空", http.StatusBadRequest)
			return
		}
		if rule.Interpreter == "" {
			rule.Interpreter = "/usr/bin/python3"
		}

		// 正则表达式合法性校验
		if _, err := regexp.Compile(rule.FilePattern); err != nil {
			http.Error(w, "文件名匹配正则表达式不合法: "+err.Error(), http.StatusBadRequest)
			return
		}

		// 若为 PUMP 规则，校验服务映射与聚类分组正则表达式合法性
		for _, m := range rule.ClusterMappings {
			if m.FilePattern != "" {
				if _, err := regexp.Compile(m.FilePattern); err != nil {
					http.Error(w, fmt.Sprintf("服务映射 [%s] 文件名正则不合法: %s", m.ServiceName, err.Error()), http.StatusBadRequest)
					return
				}
			}
			for _, c := range m.Clusters {
				if c.Pattern != "" {
					if _, err := regexp.Compile(c.Pattern); err != nil {
						http.Error(w, fmt.Sprintf("聚类分组 [%s] 点位正则不合法: %s", c.Name, err.Error()), http.StatusBadRequest)
						return
					}
				}
			}
			if m.LatencyPointPattern != "" {
				if _, err := regexp.Compile(m.LatencyPointPattern); err != nil {
					http.Error(w, fmt.Sprintf("服务映射 [%s] 时延点位正则不合法: %s", m.ServiceName, err.Error()), http.StatusBadRequest)
					return
				}
			}
			if m.BandwidthPointPattern != "" {
				if _, err := regexp.Compile(m.BandwidthPointPattern); err != nil {
					http.Error(w, fmt.Sprintf("服务映射 [%s] 带宽点位正则不合法: %s", m.ServiceName, err.Error()), http.StatusBadRequest)
					return
				}
			}
			if m.QPSPointPattern != "" {
				if _, err := regexp.Compile(m.QPSPointPattern); err != nil {
					http.Error(w, fmt.Sprintf("服务映射 [%s] 请求数点位正则不合法: %s", m.ServiceName, err.Error()), http.StatusBadRequest)
					return
				}
			}
		}

		if rule.ID == "" {
			rule.ID = fmt.Sprintf("chart_script_%d", time.Now().UnixNano())
		}
		rule.IsBuiltin = false
		rule.IsUserCustomized = true
		rule.CreatedAt = time.Now()
		rule.UpdatedAt = time.Now()

		if err := s.store.SaveChartScript(&rule); err != nil {
			http.Error(w, "保存图表脚本规则失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(rule)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// handleChartScriptItem 单个脚本规则查看、更新、重置与删除
func (s *Server) handleChartScriptItem(w http.ResponseWriter, r *http.Request) {
	currentUser, err := s.authenticate(r)
	if err != nil || currentUser == nil {
		http.Error(w, "未授权访问", http.StatusUnauthorized)
		return
	}

	id := strings.TrimPrefix(r.URL.Path, "/api/chart-scripts/")
	if id == "" {
		http.Error(w, "缺少规则 ID", http.StatusBadRequest)
		return
	}

	// 支持重置为官方内置默认规则: POST /api/chart-scripts/{id}/reset-default
	if strings.HasSuffix(id, "/reset-default") {
		if r.Method != http.MethodPost {
			http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !currentUser.HasPermission(model.PermChartScriptManage) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
			return
		}
		ruleID := strings.TrimSuffix(id, "/reset-default")
		restored, err := s.store.ResetChartScriptToDefault(ruleID)
		if err != nil {
			http.Error(w, "重置规则失败: "+err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(restored)
		return
	}

	switch r.Method {
	case http.MethodGet:
		rule, err := s.store.GetChartScript(id)
		if err != nil {
			http.Error(w, "规则不存在", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(rule)

	case http.MethodPut:
		if !currentUser.HasPermission(model.PermChartScriptManage) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
			return
		}

		existing, err := s.store.GetChartScript(id)
		if err != nil {
			http.Error(w, "规则不存在", http.StatusNotFound)
			return
		}

		var updated model.ChartScriptRule
		if err := json.NewDecoder(r.Body).Decode(&updated); err != nil {
			http.Error(w, "请求格式错误: "+err.Error(), http.StatusBadRequest)
			return
		}

		if updated.Name != "" {
			existing.Name = updated.Name
		}
		if updated.FilePattern != "" {
			if _, err := regexp.Compile(updated.FilePattern); err != nil {
				http.Error(w, "文件名匹配正则表达式不合法: "+err.Error(), http.StatusBadRequest)
				return
			}
			existing.FilePattern = updated.FilePattern
		}
		if updated.Interpreter != "" {
			existing.Interpreter = updated.Interpreter
		}
		if updated.ScriptContent != "" {
			existing.ScriptContent = updated.ScriptContent
		}
		if updated.ScriptName != "" {
			existing.ScriptName = updated.ScriptName
		}
		existing.Description = updated.Description
		existing.DeviceExcludePattern = updated.DeviceExcludePattern
		existing.DeviceIncludePattern = updated.DeviceIncludePattern
		existing.Enabled = updated.Enabled
		existing.EnableCompare = updated.EnableCompare
		existing.ClusterMappings = updated.ClusterMappings

		// 校验更新的 ClusterMappings 中正则合法性
		for _, m := range existing.ClusterMappings {
			if m.FilePattern != "" {
				if _, err := regexp.Compile(m.FilePattern); err != nil {
					http.Error(w, fmt.Sprintf("服务映射 [%s] 文件名正则不合法: %s", m.ServiceName, err.Error()), http.StatusBadRequest)
					return
				}
			}
			for _, c := range m.Clusters {
				if c.Pattern != "" {
					if _, err := regexp.Compile(c.Pattern); err != nil {
						http.Error(w, fmt.Sprintf("聚类分组 [%s] 点位正则不合法: %s", c.Name, err.Error()), http.StatusBadRequest)
						return
					}
				}
			}
			if m.LatencyPointPattern != "" {
				if _, err := regexp.Compile(m.LatencyPointPattern); err != nil {
					http.Error(w, fmt.Sprintf("服务映射 [%s] 时延点位正则不合法: %s", m.ServiceName, err.Error()), http.StatusBadRequest)
					return
				}
			}
			if m.BandwidthPointPattern != "" {
				if _, err := regexp.Compile(m.BandwidthPointPattern); err != nil {
					http.Error(w, fmt.Sprintf("服务映射 [%s] 带宽点位正则不合法: %s", m.ServiceName, err.Error()), http.StatusBadRequest)
					return
				}
			}
			if m.QPSPointPattern != "" {
				if _, err := regexp.Compile(m.QPSPointPattern); err != nil {
					http.Error(w, fmt.Sprintf("服务映射 [%s] 请求数点位正则不合法: %s", m.ServiceName, err.Error()), http.StatusBadRequest)
					return
				}
			}
		}

		// 用户修改显式加锁：标记为用户已自定义，后续系统平滑升级绝对禁止覆盖
		existing.IsUserCustomized = true
		existing.UpdatedAt = time.Now()

		if err := s.store.SaveChartScript(existing); err != nil {
			http.Error(w, "更新脚本规则失败: "+err.Error(), http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(existing)

	case http.MethodDelete:
		if !currentUser.HasPermission(model.PermChartScriptManage) {
			http.Error(w, "缺少此模块的配置变更权限", http.StatusForbidden)
			return
		}

		existing, err := s.store.GetChartScript(id)
		if err == nil && existing != nil && existing.IsBuiltin {
			http.Error(w, "系统出厂内置规则禁止删除；如不希望生效，请将其停用 (禁用状态)", http.StatusBadRequest)
			return
		}

		if err := s.store.DeleteChartScript(id); err != nil {
			http.Error(w, "删除脚本规则失败: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusNoContent)

	default:
		http.Error(w, "Method not allowed", http.StatusMethodNotAllowed)
	}
}

// ================= AI 大模型分析与领域知识 API =================

// handleAIDiagnosisStream SSE 流式生成大模型根因分析报告
