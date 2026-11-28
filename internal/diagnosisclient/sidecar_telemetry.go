package diagnosisclient

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	defaultTelemetryInterval = 15 * time.Second
	defaultStallWarningAfter = 90 * time.Second
)

type processTreeSnapshot struct {
	HasRoot       bool
	ProcCount     int
	TotalRSSBytes uint64
	ActiveLeaves  []string
}

type outputsDirSnapshot struct {
	FileCount     int
	TotalBytes    int64
	NewestFile    string
	NewestModTime time.Time
}

type sidecarTelemetryConfig struct {
	RootPID      int
	Token        string
	OutputsDir   string
	ExecutorID   string
	Reporter     *streamingReporter
	LastActivity *atomic.Int64
	Interval     time.Duration
	StallAfter   time.Duration
	StartedAt    time.Time
	OnAction     func(string)
	Logf         func(string, ...any)
}

func inspectOutputsSnapshot(outputsDir string) outputsDirSnapshot {
	dir := strings.TrimSpace(outputsDir)
	if dir == "" {
		return outputsDirSnapshot{}
	}
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return outputsDirSnapshot{}
	}

	var snap outputsDirSnapshot
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil || d == nil || d.IsDir() {
			return nil
		}
		fi, err := d.Info()
		if err != nil {
			return nil
		}
		snap.FileCount++
		snap.TotalBytes += fi.Size()
		modTime := fi.ModTime()
		if modTime.After(snap.NewestModTime) {
			snap.NewestModTime = modTime
			rel, relErr := filepath.Rel(dir, path)
			if relErr != nil || rel == "" {
				rel = d.Name()
			}
			snap.NewestFile = filepath.ToSlash(rel)
		}
		return nil
	})
	return snap
}

func startSidecarTelemetry(ctx context.Context, cfg sidecarTelemetryConfig) (stop func()) {
	if cfg.Reporter == nil {
		return func() {}
	}
	interval := cfg.Interval
	if interval <= 0 {
		interval = defaultTelemetryInterval
	}
	stallAfter := cfg.StallAfter
	if stallAfter <= 0 {
		stallAfter = defaultStallWarningAfter
	}
	startedAt := cfg.StartedAt
	if startedAt.IsZero() {
		startedAt = time.Now()
	}

	var stopOnce sync.Once
	stopCh := make(chan struct{})
	doneCh := make(chan struct{})

	stopFn := func() {
		stopOnce.Do(func() {
			close(stopCh)
			<-doneCh
		})
	}

	go func() {
		defer close(doneCh)

		prevOutputs := inspectOutputsSnapshot(cfg.OutputsDir)
		var lastWatchdogAt time.Time

		ticker := time.NewTicker(interval)
		defer ticker.Stop()

		for {
			select {
			case <-stopCh:
				return
			case <-ctx.Done():
				return
			case now := <-ticker.C:
				tree := inspectProcessTree(cfg.RootPID, cfg.Token)
				outputs := inspectOutputsSnapshot(cfg.OutputsDir)

				outputsChanged := outputs.FileCount != prevOutputs.FileCount ||
					outputs.TotalBytes != prevOutputs.TotalBytes ||
					outputs.NewestModTime.After(prevOutputs.NewestModTime)
				if outputsChanged && cfg.LastActivity != nil {
					cfg.LastActivity.Store(now.UnixNano())
				}
				prevOutputs = outputs

				var idleFor time.Duration
				if cfg.LastActivity != nil {
					if lastNano := cfg.LastActivity.Load(); lastNano > 0 {
						idleFor = now.Sub(time.Unix(0, lastNano))
						if idleFor < 0 {
							idleFor = 0
						}
					}
				}
				elapsed := now.Sub(startedAt)
				if elapsed < 0 {
					elapsed = 0
				}

				line := formatSidecarStatusLine(elapsed, idleFor, tree, outputs)
				cfg.Reporter.Append(line + "\n")

				stalled := stallAfter > 0 && idleFor >= stallAfter
				if stalled && (lastWatchdogAt.IsZero() || now.Sub(lastWatchdogAt) >= stallAfter) {
					lastWatchdogAt = now
					warnLine := formatWatchdogAlertLine(idleFor, tree)
					cfg.Reporter.Append(warnLine + "\n")
					if cfg.Logf != nil {
						cfg.Logf("[AgentClient][WATCHDOG] executor=%q %s", cfg.ExecutorID, warnLine)
					}
					if cfg.OnAction != nil {
						cfg.OnAction(fmt.Sprintf("watchdog: silent %s", formatShortDuration(idleFor)))
					}
				} else if cfg.OnAction != nil && idleFor >= interval {
					action := formatSidecarAction(tree, outputs, idleFor)
					if action != "" {
						cfg.OnAction(action)
					}
				}
				cfg.Reporter.Flush()
			}
		}
	}()

	return stopFn
}

func formatSidecarStatusLine(elapsed, idleFor time.Duration, tree processTreeSnapshot, outputs outputsDirSnapshot) string {
	parts := []string{
		fmt.Sprintf("elapsed=%s", formatShortDuration(elapsed)),
		fmt.Sprintf("idle=%s", formatShortDuration(idleFor)),
	}
	if tree.HasRoot || tree.ProcCount > 0 {
		parts = append(parts, fmt.Sprintf("procs=%d", tree.ProcCount))
		if tree.TotalRSSBytes > 0 {
			parts = append(parts, fmt.Sprintf("rss=%s", formatCompactBytes(tree.TotalRSSBytes)))
		}
	}
	if outputs.FileCount > 0 {
		outStr := fmt.Sprintf("outputs=%d (%s", outputs.FileCount, formatCompactBytes(uint64(outputs.TotalBytes)))
		if outputs.NewestFile != "" {
			outStr += ", latest=" + truncateTraceText(outputs.NewestFile, 48)
		}
		outStr += ")"
		parts = append(parts, outStr)
	} else {
		parts = append(parts, "outputs=0")
	}
	if len(tree.ActiveLeaves) > 0 {
		parts = append(parts, fmt.Sprintf("leaf=%q", strings.Join(tree.ActiveLeaves, "; ")))
	}
	return "[SIDECAR] " + strings.Join(parts, " ")
}

func formatWatchdogAlertLine(idleFor time.Duration, tree processTreeSnapshot) string {
	leaves := "none"
	if len(tree.ActiveLeaves) > 0 {
		leaves = strings.Join(tree.ActiveLeaves, "; ")
	}
	return fmt.Sprintf("[WATCHDOG] 执行器已连续 %s 无标准输出与 outputs 增量: procs=%d rss=%s leaves=%s",
		formatShortDuration(idleFor),
		tree.ProcCount,
		formatCompactBytes(tree.TotalRSSBytes),
		leaves,
	)
}

func formatSidecarAction(tree processTreeSnapshot, outputs outputsDirSnapshot, idleFor time.Duration) string {
	if len(tree.ActiveLeaves) > 0 {
		return "running: " + truncateTraceText(tree.ActiveLeaves[0], 64)
	}
	if outputs.FileCount > 0 && outputs.NewestFile != "" {
		return fmt.Sprintf("outputs: %d files (%s)", outputs.FileCount, truncateTraceText(outputs.NewestFile, 40))
	}
	if tree.ProcCount > 0 {
		return fmt.Sprintf("alive (%d procs, idle %s)", tree.ProcCount, formatShortDuration(idleFor))
	}
	return ""
}

func formatShortDuration(d time.Duration) string {
	if d < time.Second {
		if d < time.Millisecond {
			return "0s"
		}
		return d.Round(time.Millisecond).String()
	}
	d = d.Round(time.Second)
	m := int(d / time.Minute)
	s := int((d % time.Minute) / time.Second)
	h := m / 60
	m = m % 60
	if h > 0 {
		return fmt.Sprintf("%dh%dm%ds", h, m, s)
	}
	if m > 0 {
		return fmt.Sprintf("%dm%ds", m, s)
	}
	return fmt.Sprintf("%ds", s)
}

func formatCompactBytes(b uint64) string {
	const (
		kb = 1024
		mb = 1024 * kb
		gb = 1024 * mb
	)
	switch {
	case b >= gb:
		return fmt.Sprintf("%.1fGB", float64(b)/float64(gb))
	case b >= mb:
		return fmt.Sprintf("%.1fMB", float64(b)/float64(mb))
	case b >= kb:
		return fmt.Sprintf("%.1fKB", float64(b)/float64(kb))
	default:
		return fmt.Sprintf("%dB", b)
	}
}
