package store

import (
	"bytes"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func TestStore_DeadlockPreventionAndCompact(t *testing.T) {
	tempDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.DataDir = tempDir

	st, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("failed to create store: %v", err)
	}
	defer st.Close()

	var stopSignal sync.WaitGroup
	done := make(chan struct{})

	// 启动 10 个高频读快照 / TxID 的协程
	for i := 0; i < 10; i++ {
		stopSignal.Add(1)
		go func(id int) {
			defer stopSignal.Done()
			var buf bytes.Buffer
			for {
				select {
				case <-done:
					return
				default:
					_, _ = st.CurrentTxID()
					buf.Reset()
					_ = st.BackupSnapshot(&buf)
					buf.Reset()
					_, _ = st.ExportSnapshot(&buf)
					time.Sleep(time.Duration(rand.Intn(5)) * time.Millisecond)
				}
			}
		}(i)
	}

	// 启动并发写协程
	for i := 0; i < 5; i++ {
		stopSignal.Add(1)
		go func(id int) {
			defer stopSignal.Done()
			counter := 0
			for {
				select {
				case <-done:
					return
				default:
					counter++
					rule := &model.Rule{
						ID:       fmt.Sprintf("test_rule_%d_%d", id, counter),
						Name:     "Concurrent Test Rule",
						Pattern:  "error",
						Enabled:  true,
						Severity: "WARNING",
					}
					_ = st.SaveRule(rule)
					time.Sleep(time.Duration(rand.Intn(10)) * time.Millisecond)
				}
			}
		}(i)
	}

	// 运行 2 秒并发压力测试
	time.Sleep(2 * time.Second)
	close(done)
	stopSignal.Wait()

	// 验证 Compact 功能
	compactDst := filepath.Join(tempDir, "compacted.db")
	if err := st.Compact(compactDst); err != nil {
		t.Fatalf("Compact failed: %v", err)
	}
	info, err := os.Stat(compactDst)
	if err != nil || info.Size() == 0 {
		t.Fatalf("Compact destination file invalid: err=%v, size=%d", err, info.Size())
	}
}
