package manager

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/rules"
	"dist-log-analyzer/internal/store"
	"dist-log-analyzer/internal/worker"
)

// Scheduler 分布式任务调度中心
type Scheduler struct {
	store                *store.Store
	clusterToken         string
	onArchiveStateChange func(*model.LogArchive)
	mu                   sync.RWMutex
	analyzeSem           chan struct{} // 本地任务并发信号量
}

func NewScheduler(s *store.Store, clusterToken ...string) *Scheduler {
	sc := &Scheduler{
		store:      s,
		analyzeSem: make(chan struct{}, 4), // 限制最多 4 个并发本地分析任务，防止高并发上传击穿内存
	}
	if len(clusterToken) > 0 {
		sc.clusterToken = clusterToken[0]
	}
	return sc
}

func (sc *Scheduler) SetOnArchiveStateChange(fn func(*model.LogArchive)) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.onArchiveStateChange = fn
}

func (sc *Scheduler) notifyArchiveStateChange(archive *model.LogArchive) {
	sc.mu.RLock()
	fn := sc.onArchiveStateChange
	sc.mu.RUnlock()
	if fn != nil && archive != nil {
		fn(archive)
	}
}

func (sc *Scheduler) SetClusterToken(token string) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.clusterToken = token
}

// DispatchAnalyzeTask 分发归档包解压与规则匹配任务
func (sc *Scheduler) DispatchAnalyzeTask(archive *model.LogArchive) {
	if archive == nil {
		return
	}
	arcCopy := *archive
	model.SafeGo("SchedulerDispatchTask", func() {
		arcCopy.Status = "extracting"
		arcCopy.ExtractStartTime = time.Now()
		// 兜底保障：若任务中自定义合并前缀为空，尝试从系统全局配置中自动补齐
		if len(arcCopy.CustomMergePrefixes) == 0 && sc.store != nil {
			if retCfg, _ := sc.store.GetRetentionConfig(); retCfg != nil && len(retCfg.DefaultMergePrefixes) > 0 {
				arcCopy.CustomMergePrefixes = retCfg.DefaultMergePrefixes
			}
		}
		log.Printf("[Scheduler] 任务 %s (文件: %s) 携带自定义合并规则: %v", arcCopy.ID, arcCopy.Filename, arcCopy.CustomMergePrefixes)
		_ = sc.store.SaveArchive(&arcCopy)

		ruleList, _ := sc.store.ListRules()

		// 选取目标 Worker 节点：
		// 1. 若该日志已有记录的远程存储节点 (StorageNode)，说明原始压缩包存放在该节点，必须分派给该节点
		var workerNode *model.Node
		if arcCopy.StorageNodeIP != "" && arcCopy.StorageNodePort > 0 && arcCopy.StorageNodeID != "manager_primary" {
			if n, err := sc.store.GetNode(arcCopy.StorageNodeID); err == nil && n != nil && n.Status == "online" {
				workerNode = n
			} else {
				workerNode = &model.Node{
					ID:   arcCopy.StorageNodeID,
					Name: arcCopy.StorageNodeName,
					IP:   arcCopy.StorageNodeIP,
					Port: arcCopy.StorageNodePort,
					Role: "worker",
				}
			}
		}
		// 2. 若未指定存储节点且非本地存储模式，挑选可用 Worker
		if workerNode == nil && arcCopy.StorageNodeID != "manager_primary" {
			workerNode = sc.pickAvailableWorker()
		}

		if workerNode != nil {
			// 分发给远程 Worker
			log.Printf("[Scheduler] 将任务 %s 分派给业务节点 %s (%s:%d)", arcCopy.ID, workerNode.Name, workerNode.IP, workerNode.Port)
			arcCopy.AssignedWorker = workerNode.Name
			_ = sc.store.SaveArchive(&arcCopy)

			// 计算目标 Worker 节点的 archivePath 和 extractDir
			// 避免将 Manager 本地数据目录 (例如 /data/dist-log-manager/...) 传递给 Worker 导致 Worker 报 "no such file or directory"
			var workerArchivePath, workerExtractDir string
			isManagerPath := func(p string) bool {
				if p == "" {
					return false
				}
				if sc.store != nil && strings.HasPrefix(p, sc.store.GetDataDir()) {
					return true
				}
				return strings.Contains(p, "dist-log-manager")
			}

			if arcCopy.ExtractPath != "" && !isManagerPath(arcCopy.ExtractPath) {
				workerExtractDir = arcCopy.ExtractPath
				userDir := filepath.Dir(filepath.Dir(arcCopy.ExtractPath))
				workerArchivePath = filepath.Join(userDir, "archives", arcCopy.Filename)
			}

			err := sc.callRemoteWorkerAnalyze(workerNode, &arcCopy, workerArchivePath, workerExtractDir, ruleList)
			if err == nil {
				return
			}
			log.Printf("[Scheduler] 远程 Worker 任务执行异常: %v", err)

			// 检查 Manager 本地是否存在归档文件
			localArchivePath := filepath.Join(sc.store.GetUserArchiveDir(arcCopy.Username), arcCopy.Filename)
			if _, statErr := os.Stat(localArchivePath); statErr != nil {
				// Manager 本地无此文件 (文件在远程业务存储节点上)，不可盲目本地降级，直接记录 Worker 真实错误
				arcCopy.Status = "failed"
				arcCopy.ErrorMsg = fmt.Sprintf("解压失败: %v", err)
				_ = sc.store.SaveArchive(&arcCopy)
				return
			}
			log.Printf("[Scheduler] Manager 本地存在归档文件，降级由 Manager 本地引擎处理")
		}

		// 本地降级处理或单机模式
		localArchivePath := filepath.Join(sc.store.GetUserArchiveDir(arcCopy.Username), arcCopy.Filename)
		localExtractDir := sc.store.GetUserExtractDir(arcCopy.Username, arcCopy.ID)
		sc.runLocalAnalyze(&arcCopy, localArchivePath, localExtractDir, ruleList)
	})
}

func (sc *Scheduler) runLocalAnalyze(archive *model.LogArchive, archivePath, extractDir string, ruleList []*model.Rule) {
	if sc.analyzeSem != nil {
		sc.analyzeSem <- struct{}{}
		defer func() { <-sc.analyzeSem }()
	}

	log.Printf("[Scheduler] 本地引擎开始解压分析: %s", archive.Filename)

	var extractLogger *worker.ExtractProcessLogger
	if sc.store != nil && sc.store.GetDataDir() != "" && archive.ID != "" {
		uname := archive.Username
		if uname == "" {
			uname = archive.UserID
		}
		if uname == "" {
			uname = "default"
		}
		extractLogger = worker.NewExtractProcessLogger(sc.store.GetDataDir(), uname, archive.ID)
		extractLogger.ResetLogs() // 重新解压或重新分析时重置清空历史日志，避免持续追加膨胀
		extractLogger.StartSection("本地调度解包分析流水线")
		extractLogger.Info("开始本地解包: archiveID=%s, filename=%s", archive.ID, archive.Filename)
	}

	extractRules, _ := sc.store.ListExtractScripts()
	// 重新解包前清空历史解包工作区，彻底消除历史未合并碎片遗留
	if extractDir != "" {
		_ = os.RemoveAll(extractDir)
	}
	files, totalLines, appliedRule, err := worker.ExtractArchiveWithCustomRulesAndLogger(archivePath, extractDir, extractRules, extractLogger, archive.CustomMergePrefixes...)
	if err != nil {
		if extractLogger != nil {
			extractLogger.Error("解压缩执行失败: %v", err)
		}
		archive.Status = "failed"
		errMsg := err.Error()
		if strings.Contains(strings.ToLower(errMsg), "no space left on device") {
			errMsg = fmt.Sprintf("存储磁盘空间不足 (no space left on device): %v", err)
		}
		archive.ErrorMsg = fmt.Sprintf("解压失败: %s", errMsg)
		_ = sc.store.SaveArchive(archive)
		sc.notifyArchiveStateChange(archive)
		_ = os.RemoveAll(extractDir)
		return
	}
	if extractLogger != nil {
		extractLogger.Success("解压流程完成，进入规则诊断阶段 (提取文件数: %d, 总有效行数: %d)", len(files), totalLines)
	}

	if appliedRule != nil {
		archive.AppliedExtractScriptID = appliedRule.ID
		archive.AppliedExtractScriptName = appliedRule.Name
	}

	// 自动识别组件分类 (默认为 Generic)
	categories, _ := sc.store.ListCategories()
	archive.Category = rules.IdentifyArchiveCategory(archive.Filename, files, categories)

	// 自动识别软件版本（用户手动指定版本时跳过检测规则与脚本）
	if hasManualSoftwareVersion(archive) {
		log.Printf("[Scheduler] 归档 %s 已手动设置软件版本 (%s)，跳过本地版本检测脚本", archive.ID, archive.SoftwareVersion)
		if extractLogger != nil {
			extractLogger.Info("已手动设置软件版本 (%s)，跳过版本识别规则与检测脚本", archive.SoftwareVersion)
		}
	} else {
		versionRules, _ := sc.store.ListVersionRules()
		if detectedVer, detectedVersions := worker.IdentifyArchiveVersionsForService(context.Background(), extractDir, files, versionRules, archive.Category); len(detectedVersions) > 0 || detectedVer != "" {
			archive.DetectedVersions = detectedVersions
			if detectedVer != "" {
				archive.SoftwareVersion = detectedVer
				archive.SoftwareVersionSource = "auto"
			}
		}
	}

	archive.Status = "analyzing"
	archive.FileCount = len(files)
	archive.TotalLines = totalLines
	archive.ExtractPath = extractDir
	_ = sc.store.SaveArchive(archive)

	// 异步预热构建稀疏行号索引、分块布隆索引与图表时序缓存，消除后续跳转搜索与图表首次加载等待
	go func(targetFiles []*model.LogFileItem, baseDir string) {
		for _, f := range targetFiles {
			if f.IsDirectory {
				continue
			}
			fullPath := filepath.Join(baseDir, f.RelativePath)
			_, _ = worker.GetOrBuildLineIndex(fullPath)
			_, _ = worker.GetOrBuildBloomIndex(fullPath)
		}

		// 异步预热图表时序缓存 (包括内置规则与已启用的客户自定义脚本)
		sc.prewarmChartCaches(targetFiles, baseDir)
	}(files, extractDir)

	// 执行规则匹配诊断 (附带误报过滤与分类执行计划隔离)
	noiseRules, _ := sc.store.GetAINoiseRules()
	engine := rules.NewEngineWithNoise(ruleList, noiseRules)
	report, err := engine.DiagnoseDirectory(archive.ID, archive.UserID, archive.Filename, extractDir, archive.Category)
	if err != nil {
		archive.Status = "failed"
		archive.ErrorMsg = fmt.Sprintf("故障规则匹配失败: %v", err)
		_ = sc.store.SaveArchive(archive)
		sc.notifyArchiveStateChange(archive)
		return
	}
	report.Category = archive.Category

	_ = sc.store.SaveReport(report)

	archive.Status = "ready"
	archive.FinishTime = time.Now()
	_ = sc.store.SaveArchive(archive)
	sc.notifyArchiveStateChange(archive)
	log.Printf("[Scheduler] 日志包 %s (分类: %s) 处理完成！检出 %d 处故障事件，健康得分: %d", archive.Filename, archive.Category, report.TotalEvents, report.HealthScore)
}

func (sc *Scheduler) callRemoteWorkerAnalyze(node *model.Node, archive *model.LogArchive, archivePath, extractDir string, ruleList []*model.Rule) error {
	categories, _ := sc.store.ListCategories()
	noiseRules, _ := sc.store.GetAINoiseRules()
	extractRules, _ := sc.store.ListExtractScripts()
	skipVersionDetect := hasManualSoftwareVersion(archive)
	var versionRules []*model.SoftwareVersionRule
	if !skipVersionDetect {
		versionRules, _ = sc.store.ListVersionRules()
	} else {
		log.Printf("[Scheduler] 归档 %s 已手动设置软件版本 (%s)，通知远程 Worker 跳过版本检测脚本", archive.ID, archive.SoftwareVersion)
	}
	reqBody := worker.AnalyzeTaskRequest{
		ArchiveID:           archive.ID,
		UserID:              archive.UserID,
		Username:            archive.Username,
		Filename:            archive.Filename,
		ArchivePath:         archivePath,
		ExtractDir:          extractDir,
		Rules:               ruleList,
		CustomMergePrefixes: archive.CustomMergePrefixes,
		ExtractRules:        extractRules,
		VersionRules:        versionRules,
		SkipVersionDetect:   skipVersionDetect,
		Categories:          categories,
		NoiseRules:          noiseRules,
	}
	data, _ := json.Marshal(reqBody)
	log.Printf("[Scheduler] 派发任务 %s 至远程 Worker %s (%s:%d), 携带自定义合并规则: %v", archive.ID, node.Name, node.IP, node.Port, reqBody.CustomMergePrefixes)
	url := fmt.Sprintf("http://%s:%d/api/worker/tasks/analyze", node.IP, node.Port)

	client := &http.Client{Timeout: 30 * time.Minute}
	req, err := http.NewRequest("POST", url, bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	sc.mu.RLock()
	token := sc.clusterToken
	sc.mu.RUnlock()
	if token != "" {
		req.Header.Set("X-Cluster-Token", token)
	}

	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		return fmt.Errorf("worker returned status %d: %s", resp.StatusCode, string(b))
	}

	var res struct {
		Files                    []*model.LogFileItem            `json:"files"`
		TotalLines               int64                           `json:"total_lines"`
		Report                   *model.DiagnosisReport          `json:"report"`
		Category                 string                          `json:"category"`
		ExtractPath              string                          `json:"extract_path,omitempty"`
		AppliedExtractScriptID   string                          `json:"applied_extract_script_id,omitempty"`
		AppliedExtractScriptName string                          `json:"applied_extract_script_name,omitempty"`
		SoftwareVersion          string                          `json:"software_version,omitempty"`
		DetectedVersions         []model.DetectedSoftwareVersion `json:"detected_versions,omitempty"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return err
	}

	if res.Category != "" {
		archive.Category = res.Category
	} else if res.Report != nil && res.Report.Category != "" {
		archive.Category = res.Report.Category
	}

	if res.AppliedExtractScriptID != "" {
		archive.AppliedExtractScriptID = res.AppliedExtractScriptID
		archive.AppliedExtractScriptName = res.AppliedExtractScriptName
	}

	if !hasManualSoftwareVersion(archive) {
		if len(res.DetectedVersions) > 0 {
			archive.DetectedVersions = res.DetectedVersions
		}
		if res.SoftwareVersion != "" {
			archive.SoftwareVersion = res.SoftwareVersion
			archive.SoftwareVersionSource = "auto"
		}
	}

	if res.Report != nil {
		_ = sc.store.SaveReport(res.Report)
	}

	archive.Status = "ready"
	archive.FileCount = len(res.Files)
	archive.TotalLines = res.TotalLines
	if res.ExtractPath != "" {
		archive.ExtractPath = res.ExtractPath
	} else if extractDir != "" {
		archive.ExtractPath = extractDir
	}
	archive.FinishTime = time.Now()
	_ = sc.store.SaveArchive(archive)
	sc.notifyArchiveStateChange(archive)
	return nil
}

func (sc *Scheduler) pickAvailableWorker() *model.Node {
	return sc.PickLowestUsageWorker(0)
}

// PickLowestUsageWorker 依据存储容量挑选最优业务节点：优先使用已使用容量低的节点存放日志
func (sc *Scheduler) PickLowestUsageWorker(requiredBytes int64) *model.Node {
	nodes, err := sc.store.ListNodes()
	if err != nil || len(nodes) == 0 {
		return nil
	}

	now := time.Now()
	var candidates []*model.Node

	for _, n := range nodes {
		if n.Role != "worker" || n.Status != "online" {
			continue
		}
		// 超过 15 秒无心跳视为离线
		if now.Sub(n.LastHeartbeat) > 15*time.Second {
			continue
		}

		// 检查剩余磁盘空间是否足够
		if requiredBytes > 0 && n.Resource.DiskFreeMB > 0 {
			reqMB := requiredBytes / (1024 * 1024)
			if n.Resource.DiskFreeMB <= reqMB {
				continue // 剩余容量不足以容纳该日志包
			}
		}

		// 检查节点是否存在磁盘只读故障告警
		if a, _ := sc.store.FindActiveAlarm(n.ID, model.AlarmTypeDiskReadOnly); a != nil {
			continue // 排除文件系统只读故障节点
		}

		candidates = append(candidates, n)
	}

	if len(candidates) == 0 {
		return nil
	}

	// 核心排序策略：优先选用已使用容量最低的节点存放
	best := candidates[0]
	for i := 1; i < len(candidates); i++ {
		cur := candidates[i]
		if isWorkerCapacityLower(cur, best) {
			best = cur
		}
	}
	return best
}

// isWorkerCapacityLower 判定 a 节点的已用容量是否低于 b 节点
func isWorkerCapacityLower(a, b *model.Node) bool {
	// 1. 若双方均上报了物理磁盘已用容量 (MB)，优先比较物理磁盘已用空间 (已用空间越小越优先)
	if a.Resource.DiskUsedMB > 0 && b.Resource.DiskUsedMB > 0 {
		if a.Resource.DiskUsedMB != b.Resource.DiskUsedMB {
			return a.Resource.DiskUsedMB < b.Resource.DiskUsedMB
		}
		// 若已用 MB 相同，比较磁盘使用率百分比
		if a.Resource.DiskUsedPercent != b.Resource.DiskUsedPercent {
			return a.Resource.DiskUsedPercent < b.Resource.DiskUsedPercent
		}
	}

	// 2. 比较节点已存储的日志包总大小 (StorageUsedBytes)
	if a.StorageUsedBytes != b.StorageUsedBytes {
		return a.StorageUsedBytes < b.StorageUsedBytes
	}

	// 3. 比较磁盘可用容量 (可用空间越大多越优先)
	if a.Resource.DiskFreeMB != b.Resource.DiskFreeMB {
		return a.Resource.DiskFreeMB > b.Resource.DiskFreeMB
	}

	return a.ActiveTasks < b.ActiveTasks
}

// CalculateWorkerScore 综合多维度计算 Worker 节点健康调度评分 (0~100)
// 权重：磁盘空闲比例 (35%) + CPU空闲比例 (25%) + 内存空闲比例 (20%) + 活跃任务负载比例 (20%)
func CalculateWorkerScore(n *model.Node) float64 {
	if n == nil {
		return 0
	}
	// 1. 磁盘空闲得分 (0~35)
	var diskScore float64 = 35.0
	if n.Resource.DiskTotalMB > 0 {
		freeRatio := float64(n.Resource.DiskFreeMB) / float64(n.Resource.DiskTotalMB)
		if freeRatio < 0 {
			freeRatio = 0
		} else if freeRatio > 1 {
			freeRatio = 1
		}
		diskScore = freeRatio * 35.0
	} else if n.Resource.DiskUsedPercent > 0 {
		freeRatio := (100.0 - n.Resource.DiskUsedPercent) / 100.0
		if freeRatio < 0 {
			freeRatio = 0
		} else if freeRatio > 1 {
			freeRatio = 1
		}
		diskScore = freeRatio * 35.0
	}

	// 2. CPU 空闲得分 (0~25)
	cpuUsage := n.Resource.CPUPercent
	if cpuUsage < 0 {
		cpuUsage = 0
	} else if cpuUsage > 100 {
		cpuUsage = 100
	}
	cpuScore := (100.0 - cpuUsage) / 100.0 * 25.0

	// 3. 内存空闲得分 (0~20)
	var memScore float64 = 20.0
	if n.Resource.MemTotalMB > 0 {
		memFreeRatio := float64(n.Resource.MemTotalMB-n.Resource.MemUsedMB) / float64(n.Resource.MemTotalMB)
		if memFreeRatio < 0 {
			memFreeRatio = 0
		} else if memFreeRatio > 1 {
			memFreeRatio = 1
		}
		memScore = memFreeRatio * 20.0
	}

	// 4. 活跃任务数负载得分 (0~20)
	taskScore := 20.0 / (1.0 + float64(n.ActiveTasks))

	return diskScore + cpuScore + memScore + taskScore
}

// PickOptimalWorker 基于多维动态加权评分挑选最优业务节点 (综合 CPU、内存、磁盘与活跃任务)
func (sc *Scheduler) PickOptimalWorker(requiredBytes int64) *model.Node {
	nodes, err := sc.store.ListNodes()
	if err != nil || len(nodes) == 0 {
		return nil
	}

	now := time.Now()
	var candidates []*model.Node

	for _, n := range nodes {
		if n.Role != "worker" || n.Status != "online" {
			continue
		}
		if now.Sub(n.LastHeartbeat) > 15*time.Second {
			continue
		}
		if requiredBytes > 0 && n.Resource.DiskFreeMB > 0 {
			reqMB := requiredBytes / (1024 * 1024)
			if n.Resource.DiskFreeMB <= reqMB {
				continue
			}
		}
		if a, _ := sc.store.FindActiveAlarm(n.ID, model.AlarmTypeDiskReadOnly); a != nil {
			continue
		}
		candidates = append(candidates, n)
	}

	if len(candidates) == 0 {
		return nil
	}

	best := candidates[0]
	bestScore := CalculateWorkerScore(best)
	for i := 1; i < len(candidates); i++ {
		cur := candidates[i]
		curScore := CalculateWorkerScore(cur)
		if curScore > bestScore {
			best = cur
			bestScore = curScore
		}
	}
	return best
}

// prewarmChartCaches 在后台静默预执行图表解析并生成持久化全局缓存，消除用户首次访问 100M+ 文件的等待
func (sc *Scheduler) prewarmChartCaches(targetFiles []*model.LogFileItem, baseDir string) {
	chartRules, err := sc.store.ListChartScripts()
	if err != nil || len(chartRules) == 0 {
		return
	}

	type prewarmTask struct {
		rule     *model.ChartScriptRule
		fullPath string
		viewMode string
	}

	var tasks []prewarmTask
	for _, rule := range chartRules {
		if !rule.Enabled || rule.FilePattern == "" {
			continue
		}
		reg, err := regexp.Compile(rule.FilePattern)
		if err != nil {
			continue
		}

		for _, f := range targetFiles {
			if f.IsDirectory {
				continue
			}
			fileName := filepath.Base(f.RelativePath)
			if reg.MatchString(f.RelativePath) || reg.MatchString(fileName) {
				fullPath := filepath.Join(baseDir, f.RelativePath)
				viewMode := "heatmap"
				if rule.Interpreter == "native:pump" {
					viewMode = ""
				}
				tasks = append(tasks, prewarmTask{
					rule:     rule,
					fullPath: fullPath,
					viewMode: viewMode,
				})
			}
		}
	}

	if len(tasks) == 0 {
		return
	}

	// SRE 并发预热池：使用有限并发（4个worker）消除单协程排队阻塞，提速 4~8 倍
	workerCount := 4
	if len(tasks) < workerCount {
		workerCount = len(tasks)
	}

	taskChan := make(chan prewarmTask, len(tasks))
	for _, t := range tasks {
		taskChan <- t
	}
	close(taskChan)

	engine := worker.NewChartEngine()
	var wg sync.WaitGroup
	for i := 0; i < workerCount; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for t := range taskChan {
				ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
				_, _ = engine.ExecuteScriptWithOptions(ctx, t.rule, t.fullPath, worker.ChartEngineOptions{
					TargetGroup: "__all__",
					MaxPoints:   1500,
					BucketCount: 1000,
					ViewMode:    t.viewMode,
				})
				cancel()
			}
		}()
	}
	wg.Wait()
}
