package agentcli

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type rotatingLog struct {
	mu   sync.Mutex
	file *os.File
	path string
	size int64
}

func openLog(dir string) (*rotatingLog, error) {
	path := filepath.Join(dir, "agent-cli.log")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	stat, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	return &rotatingLog{file: file, path: path, size: stat.Size()}, nil
}

func (l *rotatingLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.size+int64(len(p)) > 10<<20 {
		if err := l.file.Close(); err != nil {
			return 0, err
		}
		for n := 3; n >= 1; n-- {
			target := fmt.Sprintf("%s.%d", l.path, n)
			source := l.path
			if n > 1 {
				source = fmt.Sprintf("%s.%d", l.path, n-1)
			}
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				return 0, err
			}
			if err := os.Rename(source, target); err != nil && !os.IsNotExist(err) {
				return 0, err
			}
		}
		var err error
		l.file, err = os.OpenFile(l.path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			return 0, err
		}
		l.size = 0
	}
	n, err := l.file.Write(p)
	l.size += int64(n)
	return n, err
}

func appendUpgradeAuditLog(dir, message string) {
	if dir == "" || message == "" {
		return
	}
	appendUpgradeLog(dir, message)
	f, err := os.OpenFile(filepath.Join(dir, "agent-cli.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "[%s] %s\n", time.Now().UTC().Format("2006-01-02T15:04:05Z"), message)
}

const maxUpgradeLogSize = 5 << 20

var upgradeLogMu sync.Mutex

// appendUpgradeLog records Supervisor and upgrade lifecycle diagnostics into
// a dedicated rotating upgrade.log isolated from worker agent-cli.log rotation.
func appendUpgradeLog(dir, message string) {
	if dir == "" || message == "" {
		return
	}
	upgradeLogMu.Lock()
	defer upgradeLogMu.Unlock()

	if err := os.MkdirAll(dir, 0700); err != nil {
		return
	}
	path := filepath.Join(dir, "upgrade.log")
	line := fmt.Sprintf("[%s] %s\n", time.Now().UTC().Format("2006-01-02T15:04:05Z"), message)

	if fi, err := os.Stat(path); err == nil && fi.Size()+int64(len(line)) > maxUpgradeLogSize {
		for n := 3; n >= 1; n-- {
			target := fmt.Sprintf("%s.%d", path, n)
			source := path
			if n > 1 {
				source = fmt.Sprintf("%s.%d", path, n-1)
			}
			_ = os.Remove(target)
			_ = os.Rename(source, target)
		}
	}

	f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.WriteString(line)
}

func readUpgradeLogTail(dir string, maxLines, maxBytes int) string {
	if dir == "" {
		return ""
	}
	if maxLines <= 0 {
		maxLines = 80
	}
	if maxBytes <= 0 {
		maxBytes = 16 * 1024
	}
	upgradeLogMu.Lock()
	defer upgradeLogMu.Unlock()

	f, err := os.Open(filepath.Join(dir, "upgrade.log"))
	if err != nil {
		return ""
	}
	defer f.Close()

	st, err := f.Stat()
	if err != nil || st.Size() == 0 {
		return ""
	}
	size := st.Size()
	start := int64(0)
	truncatedBytes := false
	if size > int64(maxBytes) {
		start = size - int64(maxBytes)
		truncatedBytes = true
		if _, err := f.Seek(start, io.SeekStart); err != nil {
			return ""
		}
	}
	data, err := io.ReadAll(io.LimitReader(f, int64(maxBytes)))
	if err != nil || len(data) == 0 {
		return ""
	}
	text := strings.TrimRight(string(data), "\r\n")
	if truncatedBytes {
		if idx := strings.IndexByte(text, '\n'); idx >= 0 && idx+1 < len(text) {
			text = text[idx+1:]
		}
	}
	lines := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	if len(lines) > maxLines {
		lines = lines[len(lines)-maxLines:]
	}
	return strings.Join(lines, "\n")
}

func (l *rotatingLog) Close() error { l.mu.Lock(); defer l.mu.Unlock(); return l.file.Close() }
