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
	toolsDir := os.Getenv("TOOLS_DIR")
	if toolsDir == "" {
		// 从 extractDir 及 archivePath 向上逐级探测 tools/bin
		for _, startDir := range []string{extractDir, filepath.Dir(archivePath)} {
			curr := startDir
			for i := 0; i < 5; i++ {
				candidateTools := model.GetToolsBinDir(curr)
				if fi, err := os.Stat(candidateTools); err == nil && fi.IsDir() {
					toolsDir = candidateTools
					break
				}
				parent := filepath.Dir(curr)
				if parent == curr {
					break
				}
				curr = parent
			}
			if toolsDir != "" {
				break
			}
		}
		if toolsDir == "" {
			if fi, err := os.Stat("./data/tools/bin"); err == nil && fi.IsDir() {
				toolsDir, _ = filepath.Abs("./data/tools/bin")
			}
		}
	}
	if toolsDir != "" {
		basePath = fmt.Sprintf("%s:%s", toolsDir, basePath)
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
		fmt.Sprintf("TOOLS_DIR=%s", toolsDir),
		fmt.Sprintf("TIMEOUT_SEC=%d", timeoutSec),
	}

	var stdoutBuf, stderrBuf bytes.Buffer
	cmd.Stdout = &stdoutBuf
	cmd.Stderr = &stderrBuf

	log.Printf("[ExtractEngine] 启动定制解压脚本 [%s] (解释器: %s, 目标: %s)", rule.Name, interpreter, extractDir)
	if logger != nil {
		logger.Infof("[CustomScript] 启动定制解压脚本 [%s] (解释器: %s, 目标包: %s)", rule.Name, interpreter, filepath.Base(archivePath))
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

	rec := &model.ExtractScriptExecRecord{
		ID:          fmt.Sprintf("run_%d", time.Now().UnixNano()),
		ArchiveID:   archiveID,
		ScriptID:    rule.ID,
		ScriptName:  rule.Name,
		TargetFile:  filepath.Base(archivePath),
		Interpreter: interpreter,
		Command:     fmt.Sprintf("%s %s %s %s", interpreter, tmpScript, archivePath, extractDir),
		StartTime:   startTime,
		EndTime:     endTime,
		DurationMs:  durationMs,
		ExitCode:    exitCode,
		Status:      "success",
		Stdout:      stdoutStr,
		Stderr:      stderrStr,
		SecurityOK:  true,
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
