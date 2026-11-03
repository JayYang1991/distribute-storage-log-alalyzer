//go:build !windows

package diskutil

import (
	"path/filepath"
	"syscall"
)

// GetDiskCapacity returns total, used, free bytes and usage percent for the filesystem containing path.
func GetDiskCapacity(path string) (DiskCapacity, error) {
	if path == "" {
		path = "."
	}
	absPath, err := filepath.Abs(path)
	if err != nil {
		absPath = path
	}
	var stat syscall.Statfs_t
	if err := syscall.Statfs(absPath, &stat); err != nil {
		return DiskCapacity{Path: absPath}, err
	}
	total := int64(stat.Blocks * uint64(stat.Bsize))
	free := int64(stat.Bavail * uint64(stat.Bsize))
	used := total - free
	if used < 0 {
		used = 0
	}
	pct := 0.0
	if total > 0 {
		pct = float64(used) / float64(total) * 100
	}
	return DiskCapacity{
		Path:        absPath,
		TotalBytes:  total,
		UsedBytes:   used,
		FreeBytes:   free,
		UsedPercent: pct,
	}, nil
}
