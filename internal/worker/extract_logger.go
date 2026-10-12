package worker

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	"dist-log-analyzer/internal/model"
)

const (
	maxScriptOutputBytes = 1024 * 1024 // 1MB 保护单次脚本输出上限，防 OOM
)

// ExtractProcessLogger 负责解压流水线流式日志与自定义解压脚本运行记录的落盘与查询
type ExtractProcessLogger struct {
	mu         sync.Mutex
	dataDir    string
	username   string
	archiveID  string
	logDir     string
	processLog string
	scriptRuns string
}

// NewExtractProcessLogger 创建解压日志记录器
func NewExtractProcessLogger(dataDir, username, archiveID string) *ExtractProcessLogger {
	var logDir string
	if dataDir != "" && username != "" && archiveID != "" {
		logDir = filepath.Join(dataDir, "users", username, "logs", archiveID)
	}
	return &ExtractProcessLogger{
		dataDir:    dataDir,
		username:   username,
		archiveID:  archiveID,
		logDir:     logDir,
		processLog: filepath.Join(logDir, "extract_process.log"),
		scriptRuns: filepath.Join(logDir, "script_runs.json"),
	}
}

// ResetLogs 彻底重置清空当前归档包的历史解压流水线日志与脚本执行记录，防止重新解包时日志无限追加膨胀
func (l *ExtractProcessLogger) ResetLogs() {
	if l == nil || l.logDir == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	_ = os.Remove(l.processLog)
	_ = os.Remove(l.scriptRuns)
	_ = os.MkdirAll(l.logDir, 0755)
}

// Log 格式化写入一条流水线日志
func (l *ExtractProcessLogger) Log(level, format string, args ...interface{}) {
	if l == nil || l.logDir == "" {
		return
	}
	msg := fmt.Sprintf(format, args...)
	timestamp := time.Now().Format("2006-01-02 15:04:05.000")
	line := fmt.Sprintf("[%s] [%s] %s\n", timestamp, level, msg)

	l.mu.Lock()
	defer l.mu.Unlock()

	_ = os.MkdirAll(l.logDir, 0755)
	f, err := os.OpenFile(l.processLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err == nil {
		_, _ = f.WriteString(line)
		_ = f.Close()
	}
}

func (l *ExtractProcessLogger) Infof(format string, args ...interface{}) {
	l.Log("INFO", format, args...)
}

func (l *ExtractProcessLogger) Info(format string, args ...interface{}) {
	l.Log("INFO", format, args...)
}

func (l *ExtractProcessLogger) Warnf(format string, args ...interface{}) {
	l.Log("WARN", format, args...)
}

func (l *ExtractProcessLogger) Warn(format string, args ...interface{}) {
	l.Log("WARN", format, args...)
}

func (l *ExtractProcessLogger) Errorf(format string, args ...interface{}) {
	l.Log("ERROR", format, args...)
}

func (l *ExtractProcessLogger) Error(format string, args ...interface{}) {
	l.Log("ERROR", format, args...)
}

func (l *ExtractProcessLogger) Successf(format string, args ...interface{}) {
	l.Log("SUCCESS", format, args...)
}

func (l *ExtractProcessLogger) Success(format string, args ...interface{}) {
	l.Log("SUCCESS", format, args...)
}

// StartSection 写入阶段分隔符（如重新解压时写入清晰的隔离横幅）
func (l *ExtractProcessLogger) StartSection(title string) {
	if l == nil || l.logDir == "" {
		return
	}
	timestamp := time.Now().Format("2006-01-02 15:04:05")
	banner := fmt.Sprintf("\n==================== [%s] %s ====================\n", timestamp, title)

	l.mu.Lock()
	defer l.mu.Unlock()

	_ = os.MkdirAll(l.logDir, 0755)
	f, err := os.OpenFile(l.processLog, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
	if err == nil {
		_, _ = f.WriteString(banner)
		_ = f.Close()
	}
}

// RecordScriptRun 追加保存一条自定义脚本执行记录
func (l *ExtractProcessLogger) RecordScriptRun(rec *model.ExtractScriptExecRecord) {
	if l == nil || l.logDir == "" || rec == nil {
		return
	}
	// 超长内容安全截断
	rec.Stdout = truncateOutput(rec.Stdout, maxScriptOutputBytes)
	rec.Stderr = truncateOutput(rec.Stderr, maxScriptOutputBytes)

	l.mu.Lock()
	defer l.mu.Unlock()

	_ = os.MkdirAll(l.logDir, 0755)

	var list []*model.ExtractScriptExecRecord
	data, err := os.ReadFile(l.scriptRuns)
	if err == nil && len(data) > 0 {
		_ = json.Unmarshal(data, &list)
	}

	list = append(list, rec)
	updated, err := json.MarshalIndent(list, "", "  ")
	if err == nil {
		_ = os.WriteFile(l.scriptRuns, updated, 0644)
	}
}

// GetLogs 读取当前归档包的流水线日志与脚本执行记录
func (l *ExtractProcessLogger) GetLogs() (string, []*model.ExtractScriptExecRecord, error) {
	if l == nil || l.logDir == "" {
		return "", nil, nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	var processLogContent string
	if logData, err := os.ReadFile(l.processLog); err == nil {
		processLogContent = string(logData)
	}

	var scriptRecords []*model.ExtractScriptExecRecord
	if scriptData, err := os.ReadFile(l.scriptRuns); err == nil && len(scriptData) > 0 {
		_ = json.Unmarshal(scriptData, &scriptRecords)
	}

	return processLogContent, scriptRecords, nil
}

// ReadExtractLogs 静态读取特定归档包的日志与脚本执行记录
func ReadExtractLogs(dataDir, username, archiveID string) (string, []*model.ExtractScriptExecRecord, error) {
	logger := NewExtractProcessLogger(dataDir, username, archiveID)
	return logger.GetLogs()
}

// RemoveExtractLogs 清理指定归档包的解压审计日志目录
func RemoveExtractLogs(dataDir, username, archiveID string) error {
	if dataDir == "" || username == "" || archiveID == "" {
		return nil
	}
	logDir := filepath.Join(dataDir, "users", username, "logs", archiveID)
	return os.RemoveAll(logDir)
}

func truncateOutput(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	half := limit / 2
	head := s[:half]
	tail := s[len(s)-half:]
	return fmt.Sprintf("%s\n\n... [TRUNCATED: 输出超过 %d 字节，中间内容已自动截断以保护内存] ...\n\n%s", head, limit, tail)
}
