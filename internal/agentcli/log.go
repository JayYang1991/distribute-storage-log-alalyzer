package agentcli

import (
	"fmt"
	"os"
	"path/filepath"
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
	f, err := os.OpenFile(filepath.Join(dir, "agent-cli.log"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = fmt.Fprintf(f, "[%s] %s\n", time.Now().UTC().Format("2006-01-02T15:04:05Z"), message)
}
func (l *rotatingLog) Close() error { l.mu.Lock(); defer l.mu.Unlock(); return l.file.Close() }
