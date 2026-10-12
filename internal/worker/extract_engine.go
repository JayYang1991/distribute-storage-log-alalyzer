package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"syscall"
	"time"

	"dist-log-analyzer/internal/model"
)

// dangerousCommands 黑名单高危系统级破坏或提权指令
var dangerousCommands = []string{
	"sudo ",
	"su -",
	"su root",
	"mkfs",
	"dd if=",
	"> /dev/sd",
	"> /dev/nvme",
	"> /dev/vd",
	"chmod -R 777 /",
	"chown ",
	"rm -rf /",
	"rm -rf /*",
	"shutdown",
	"reboot",
	":(){ :|:& };:", // Fork bomb
}

// ValidateExtractScriptContent 静态审查解压脚本内容，拦截高危系统破坏指令
func ValidateExtractScriptContent(scriptContent string) error {
	normalized := strings.ToLower(scriptContent)
	for _, cmd := range dangerousCommands {
		if strings.Contains(normalized, strings.ToLower(cmd)) {
			return fmt.Errorf("脚本包含被安全策略禁止的高危指令 [%s]，已被系统阻断", strings.TrimSpace(cmd))
		}
	}
	return nil
}

// FindMatchingExtractRule 根据文件名在规则列表中匹配最高优先级且已启用的定制解压脚本规则
func FindMatchingExtractRule(filename string, rules []*model.ExtractScriptRule) *model.ExtractScriptRule {
	if len(rules) == 0 || filename == "" {
		return nil
	}

	// 复制切片并按优先级降序排序 (Priority 大优先，若相同按创建时间升序)
	sortedRules := make([]*model.ExtractScriptRule, len(rules))
	copy(sortedRules, rules)
	sort.Slice(sortedRules, func(i, j int) bool {
		if sortedRules[i].Priority != sortedRules[j].Priority {
			return sortedRules[i].Priority > sortedRules[j].Priority
		}
		return sortedRules[i].CreatedAt.Before(sortedRules[j].CreatedAt)
	})

	for _, r := range sortedRules {
		if r == nil || !r.Enabled || strings.TrimSpace(r.ArchivePattern) == "" {
			continue
		}
		pattern := strings.TrimSpace(r.ArchivePattern)
		re, err := regexp.Compile(pattern)
		if err != nil {
			// 若非有效正则，尝试精确匹配或后缀匹配
			if strings.EqualFold(pattern, filename) || strings.HasSuffix(strings.ToLower(filename), strings.ToLower(pattern)) {
				return r
			}
			continue
		}
		if re.MatchString(filename) {
			return r
		}
	}
	return nil
}

// ExecuteCustomExtractScript 在受控安全沙箱中执行定制解压脚本 (向后兼容)
func ExecuteCustomExtractScript(ctx context.Context, rule *model.ExtractScriptRule, archivePath, extractDir, archiveID string) error {
	return ExecuteCustomExtractScriptWithLogger(ctx, rule, archivePath, extractDir, archiveID, nil)
}

// ExecuteCustomExtractScriptWithLogger 在受控安全沙箱中执行定制解压脚本并记录执行审计
func ExecuteCustomExtractScriptWithLogger(ctx context.Context, rule *model.ExtractScriptRule, archivePath, extractDir, archiveID string, logger *ExtractProcessLogger) error {
	if rule == nil {
		return errors.New("extract script rule is nil")
	}
	if strings.TrimSpace(rule.ScriptContent) == "" {
		return errors.New("script content is empty")
	}

	// 1. 静态高危指令审查
	if err := ValidateExtractScriptContent(rule.ScriptContent); err != nil {
		return err
	}

	// 2. 解释器校验
	interpreter := strings.TrimSpace(rule.Interpreter)
	if interpreter == "" {
		interpreter = "/bin/bash"
	}
	// 验证解释器绝对路径或系统命令合法性
	if !strings.HasPrefix(interpreter, "/") {
		if lp, err := exec.LookPath(interpreter); err != nil {
			return fmt.Errorf("找不到指定的脚本解释器: %s", interpreter)
		} else {
			interpreter = lp
		}
	}

	if err := os.MkdirAll(extractDir, 0755); err != nil {
		return fmt.Errorf("创建解压目标目录失败: %w", err)
	}

	// 3. 写入 0700 受控临时脚本文件
	tmpScriptDir, err := os.MkdirTemp("", ".sec_extract_script_*")
	if err != nil {
		return fmt.Errorf("创建临时脚本沙箱失败: %w", err)
	}
	defer os.RemoveAll(tmpScriptDir)

	scriptExt := ".sh"
	if strings.Contains(interpreter, "python") {
		scriptExt = ".py"
	}
	tmpScript := filepath.Join(tmpScriptDir, "run_extract"+scriptExt)
	if err := os.WriteFile(tmpScript, []byte(rule.ScriptContent), 0700); err != nil {
		return fmt.Errorf("写入临时解压脚本失败: %w", err)
	}

	// 4. 超时看门狗与进程组隔离
	timeoutSec := rule.TimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = 300 // 默认 5 分钟
	}
	if envTimeout := os.Getenv("EXTRACT_SCRIPT_TIMEOUT_SEC"); envTimeout != "" {
		var sec int
		if _, err := fmt.Sscanf(envTimeout, "%d", &sec); err == nil && sec > 0 {
			timeoutSec = sec
		}
	}
	timeout := time.Duration(timeoutSec) * time.Second

	execCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(execCtx, interpreter, tmpScript, archivePath, extractDir)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process != nil && cmd.Process.Pid > 0 {
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		return nil
	}

	// 强制工作目录锁定在目标解压目录内
	cmd.Dir = extractDir

	// 5. 环境变量脱敏白名单过滤与局部临时目录重定向
	localTmp := filepath.Join(extractDir, ".tmp")
	_ = os.MkdirAll(localTmp, 0700)
	defer os.RemoveAll(localTmp)

	basePath := os.Getenv("PATH")
	if basePath == "" {
		basePath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
	}

	// 注入集群自定义工具沙箱目录 (<dataDir>/tools/bin)
	primaryToolsDir, allToolsDirs := ResolveToolsDirs(extractDir, filepath.Dir(archivePath))
	for i := len(allToolsDirs) - 1; i >= 0; i-- {
		tDir := allToolsDirs[i]
		if tDir != "" {
			basePath = fmt.Sprintf("%s:%s", tDir, basePath)
		}
	}
	if primaryToolsDir != "" && !strings.Contains(basePath, primaryToolsDir) {
		basePath = fmt.Sprintf("%s:%s", primaryToolsDir, basePath)
	}

	cmd.Env = []string{
		fmt.Sprintf("PATH=%s", basePath),
		"LANG=en_US.UTF-8",
		"LC_ALL=en_US.UTF-8",
		fmt.Sprintf("TMPDIR=%s", localTmp),
		fmt.Sprintf("ARCHIVE_PATH=%s", archivePath),
		fmt.Sprintf("ARCHIVE_FILENAME=%s", filepath.Base(archivePath)),
		fmt.Sprintf("ARCHIVE_ID=%s", archiveID),
		fmt.Sprintf("EXTRACT_DIR=%s", extractDir),
		fmt.Sprintf("TOOLS_DIR=%s", primaryToolsDir),
		fmt.Sprintf("TOOLS_BIN_DIR=%s", primaryToolsDir),
		fmt.Sprintf("TOOL_DIR=%s", primaryToolsDir),
		fmt.Sprintf("CLUSTER_TOOLS_DIR=%s", primaryToolsDir),
		fmt.Sprintf("TIMEOUT_SEC=%d", timeoutSec),
	}
	if primaryToolsDir != "" {
		cmd.Env = append(cmd.Env, fmt.Sprintf("PYTHONPATH=%s:%s", primaryToolsDir, os.Getenv("PYTHONPATH")))
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	log.Printf("[ExtractEngine] 启动定制解压脚本 [%s] (解释器: %s, 目标: %s, TOOLS_DIR: %s)", rule.Name, interpreter, extractDir, primaryToolsDir)
	if logger != nil {
		logger.Infof("[CustomScript] 启动定制解压脚本 [%s] (解释器: %s, 目标包: %s, TOOLS_DIR: %s)", rule.Name, interpreter, filepath.Base(archivePath), primaryToolsDir)
	}

	startTime := time.Now()
	runErr := cmd.Run()
	endTime := time.Now()
	durationMs := endTime.Sub(startTime).Milliseconds()

	exitCode := 0
	if cmd.ProcessState != nil {
		exitCode = cmd.ProcessState.ExitCode()
	}

	stdoutStr := stdoutBuf.String()
	stderrStr := stderrBuf.String()

	cmdDisplay := fmt.Sprintf("%s %s %s %s", interpreter, rule.Name, filepath.Base(archivePath), extractDir)
	rawCmdLine := fmt.Sprintf("%s %s %s %s", interpreter, tmpScript, archivePath, extractDir)

	rec := &model.ExtractScriptExecRecord{
		ID:             fmt.Sprintf("run_%d", time.Now().UnixNano()),
		ArchiveID:      archiveID,
		ScriptID:       rule.ID,
		ScriptName:     rule.Name,
		TargetFile:     filepath.Base(archivePath),
		ArchivePattern: rule.ArchivePattern,
		FilePattern:    rule.ArchivePattern,
		Interpreter:    interpreter,
		Command:        cmdDisplay,
		CommandLine:    rawCmdLine,
		StartTime:      startTime,
		EndTime:        endTime,
		DurationMs:     durationMs,
		ExitCode:       exitCode,
		Status:         "success",
		Stdout:         stdoutStr,
		Stderr:         stderrStr,
		SecurityOK:     true,
	}

	if runErr != nil {
		if execCtx.Err() == context.DeadlineExceeded {
			rec.Status = "timeout"
			rec.ErrorMsg = fmt.Sprintf("定制解压脚本执行超时 (超过 %v)", timeout)
		} else {
			rec.Status = "failed"
			errMsg := strings.TrimSpace(stderrStr)
			if errMsg == "" {
				errMsg = strings.TrimSpace(stdoutStr)
			}
			if errMsg == "" {
				errMsg = runErr.Error()
			}
			rec.ErrorMsg = fmt.Sprintf("定制解压脚本执行失败 (退出码: %d): %s", exitCode, errMsg)
		}
		if logger != nil {
			logger.RecordScriptRun(rec)
			logger.Errorf("[CustomScript] 脚本 [%s] 执行失败: %s (耗时: %dms, 退出码: %d)", rule.Name, rec.ErrorMsg, durationMs, exitCode)
		}
		return errors.New(rec.ErrorMsg)
	}

	// 6. 解压后产物安全性遍历审查 (Zip-Slip 相对路径穿越与软链接逃逸拦截)
	cleanExtractDir := filepath.Clean(extractDir)
	var traversalErr error

	_ = filepath.WalkDir(extractDir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || traversalErr != nil {
			return nil
		}
		// 排除临时目录本身
		if path == localTmp || strings.HasPrefix(path, localTmp) {
			return nil
		}

		// 6.1 相对路径校验
		rel, rErr := filepath.Rel(cleanExtractDir, path)
		if rErr != nil || strings.HasPrefix(rel, "..") || strings.HasPrefix(rel, string(filepath.Separator)) {
			traversalErr = fmt.Errorf("检测到路径穿越异常路径: %s", path)
			return traversalErr
		}

		// 6.2 符号链接解析审查
		info, lErr := os.Lstat(path)
		if lErr == nil && (info.Mode()&os.ModeSymlink != 0) {
			realPath, evalErr := filepath.EvalSymlinks(path)
			if evalErr != nil {
				// 损坏或不可解析的软链接，直接移除
				_ = os.Remove(path)
				return nil
			}
			cleanReal := filepath.Clean(realPath)
			if !strings.HasPrefix(cleanReal, cleanExtractDir+string(filepath.Separator)) && cleanReal != cleanExtractDir {
				_ = os.Remove(path)
				traversalErr = fmt.Errorf("检测到软链接逃逸指向外部非法路径 [%s -> %s]，已触发安全熔断拦截", path, cleanReal)
				return traversalErr
			}
		}

		return nil
	})

	if traversalErr != nil {
		rec.SecurityOK = false
		rec.Status = "failed"
		rec.ErrorMsg = traversalErr.Error()
		if logger != nil {
			logger.RecordScriptRun(rec)
			logger.Errorf("[CustomScript] 脚本 [%s] 产物安全拦截: %v", rule.Name, traversalErr)
		}
		// 触发安全熔断：清理可能越界的文件并报错
		log.Printf("[ExtractEngine] 严重安全拦截: %v", traversalErr)
		return traversalErr
	}

	if logger != nil {
		logger.RecordScriptRun(rec)
		logger.Successf("[CustomScript] 脚本 [%s] 执行成功 (耗时: %dms, 退出码: 0)", rule.Name, durationMs)
	}

	return nil
}

// ResolveToolsDirs 深度探测并解析本地物理机上所有可用的自定义工具目录 (支持深层嵌套归档、多磁盘实例兄弟目录及全局标准路径)
func ResolveToolsDirs(hintDirs ...string) (string, []string) {
	seen := make(map[string]bool)
	var candidates []string

	addCandidate := func(dir string) {
		if dir == "" {
			return
		}
		clean := filepath.Clean(dir)
		if !seen[clean] {
			seen[clean] = true
			candidates = append(candidates, clean)
		}
	}

	// 1. 若宿主进程显式配置了 TOOLS_DIR，优先录入
	if envTools := strings.TrimSpace(os.Getenv("TOOLS_DIR")); envTools != "" {
		addCandidate(envTools)
	}

	// 2. 从 hintDirs（包括 extractDir, archivePath 等）向上深层探测（最高 25 层，直至根目录）
	for _, hint := range hintDirs {
		if hint == "" {
			continue
		}
		curr := filepath.Clean(hint)
		for i := 0; i < 25; i++ {
			// 仅当 curr 已经脱离 users/ 或 extracted/ 业务归档目录层级时，才探测当前级别的 tools/bin
			isUserWorkspace := strings.Contains(curr, string(filepath.Separator)+"users"+string(filepath.Separator)) ||
				strings.Contains(curr, string(filepath.Separator)+"extracted"+string(filepath.Separator)) ||
				strings.HasSuffix(curr, string(filepath.Separator)+"users") ||
				strings.HasSuffix(curr, string(filepath.Separator)+"extracted")

			if !isUserWorkspace {
				// curr/tools/bin 及 curr/data/tools/bin
				addCandidate(filepath.Join(curr, "tools", "bin"))
				addCandidate(filepath.Join(curr, "data", "tools", "bin"))

				// 检查当前目录下的子目录 (例如 /data/dist-log-storage/ 下的各磁盘挂载点 disk-*/data/tools/bin)
				if entries, err := os.ReadDir(curr); err == nil {
					for _, entry := range entries {
						if entry.IsDir() {
							name := entry.Name()
							if strings.HasPrefix(name, "disk-") || strings.HasPrefix(name, "worker-") || name == "data" {
								addCandidate(filepath.Join(curr, name, "data", "tools", "bin"))
								addCandidate(filepath.Join(curr, name, "tools", "bin"))
							}
						}
					}
				}
			}

			parent := filepath.Dir(curr)
			if parent == curr || parent == "/" || parent == "." {
				break
			}
			curr = parent
		}
	}

	// 3. 常见标准部署根路径通配
	commonPatterns := []string{
		"/data/dist-log-storage/*/data/tools/bin",
		"/data/dist-log-storage/*/tools/bin",
		"/data/dist-log-storage/tools/bin",
		"/data/dist-log-manager/data/tools/bin",
		"/data/dist-log-manager/tools/bin",
		"/data/dist-log-analyzer/data/tools/bin",
		"/data/dist-log-analyzer/tools/bin",
		"/opt/dist-log-*/data/tools/bin",
		"/opt/dist-log-*/tools/bin",
		"/data/tools/bin",
		"./data/tools/bin",
	}
	for _, pattern := range commonPatterns {
		if matches, err := filepath.Glob(pattern); err == nil {
			for _, m := range matches {
				addCandidate(m)
			}
		}
	}

	// 4. 筛选实际存在且为有效目录的候选集合，并检测目录内是否有可用工具程序
	var existingDirs []string
	var dirsWithFiles []string
	var dirsWithTargetTool []string

	for _, c := range candidates {
		// 严禁将业务解压工作区作为 tools/bin
		if strings.Contains(c, string(filepath.Separator)+"extracted"+string(filepath.Separator)) ||
			strings.Contains(c, string(filepath.Separator)+"users"+string(filepath.Separator)) {
			continue
		}
		fi, err := os.Stat(c)
		if err == nil && fi.IsDir() {
			existingDirs = append(existingDirs, c)
			if files, err := os.ReadDir(c); err == nil {
				hasFile := false
				hasTarget := false
				for _, f := range files {
					if !f.IsDir() && !strings.HasPrefix(f.Name(), ".") {
						hasFile = true
						if f.Name() == "statFileTool_stream.py" || strings.HasSuffix(f.Name(), ".py") || strings.HasSuffix(f.Name(), ".sh") {
							hasTarget = true
						}
					}
				}
				if hasTarget {
					dirsWithTargetTool = append(dirsWithTargetTool, c)
				}
				if hasFile {
					dirsWithFiles = append(dirsWithFiles, c)
				}
			}
		}
	}

	primaryDir := ""
	allDirs := existingDirs

	// 5. 确定主 TOOLS_DIR
	// 5.1 极高优先级：包含 statFileTool_stream.py 或脚本工具的目录
	if len(dirsWithTargetTool) > 0 {
		primaryDir = dirsWithTargetTool[0]
	} else if len(dirsWithFiles) > 0 {
		primaryDir = dirsWithFiles[0]
	} else if len(existingDirs) > 0 {
		primaryDir = existingDirs[0]
	} else if len(candidates) > 0 {
		primaryDir = candidates[0]
		allDirs = []string{primaryDir}
	}

	// 6. 跨兄弟目录自动互补复制/硬链接：
	// 若发现某个目录（如 disk-sdo 或 disk-sdaa）存在工具文件，但当前工作区或兄弟磁盘缺少这些工具，自动创建目录并同步互补
	if len(dirsWithFiles) > 0 {
		srcDir := dirsWithFiles[0]
		if len(dirsWithTargetTool) > 0 {
			srcDir = dirsWithTargetTool[0]
		}
		srcFiles, _ := os.ReadDir(srcDir)

		for _, targetDir := range candidates {
			if targetDir == srcDir || !strings.HasSuffix(targetDir, filepath.Join("tools", "bin")) {
				continue
			}
			// 排除用户日志解压目录内部
			if strings.Contains(targetDir, string(filepath.Separator)+"extracted"+string(filepath.Separator)) ||
				strings.Contains(targetDir, string(filepath.Separator)+"users"+string(filepath.Separator)) {
				continue
			}
			// 检查宿主父级目录是否存在（例如 disk-sdo/data 必须存在才创建其下的 tools/bin）
			parentOfTarget := filepath.Dir(filepath.Dir(targetDir)) // 如 disk-sdo/data
			if fi, err := os.Stat(parentOfTarget); err == nil && fi.IsDir() {
				_ = os.MkdirAll(targetDir, 0755)
				for _, sf := range srcFiles {
					if sf.IsDir() || strings.HasPrefix(sf.Name(), ".") {
						continue
					}
					destPath := filepath.Join(targetDir, sf.Name())
					if _, err := os.Stat(destPath); os.IsNotExist(err) {
						srcPath := filepath.Join(srcDir, sf.Name())
						if lErr := os.Link(srcPath, destPath); lErr != nil {
							if data, rErr := os.ReadFile(srcPath); rErr == nil {
								_ = os.WriteFile(destPath, data, 0755)
							}
						}
					}
				}
			}
		}
	}

	return primaryDir, allDirs
}
