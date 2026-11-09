//go:build !windows

package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/logdata"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// cloneOrCopyFile attempts an atomic / copy-on-write reflink first (via FICLONE ioctl on Btrfs/XFS/ZFS),
// and gracefully falls back to streaming copy using the specified budget constraint.
func cloneOrCopyFile(ctx context.Context, src, dst string, size int64, budgetDir string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer out.Close()

	// 1. Try Linux / Unix copy-on-write clone (FICLONE)
	if size > 0 {
		if cloneErr := unix.IoctlFileClone(int(out.Fd()), int(in.Fd())); cloneErr == nil {
			return nil
		}
	}

	// 2. Fallback: Buffered streaming copy with logdata budget check
	buf := make([]byte, 64*1024)
	writer := io.Writer(out)
	if budgetDir != "" && size > 0 {
		writer = logdata.BudgetWriter(out, budgetDir, size)
	}
	reader := logdata.ContextReader{Ctx: ctx, Reader: in}
	_, copyErr := io.CopyBuffer(writer, reader, buf)
	return copyErr
}

// atomicRename renames src to dst atomically.
func atomicRename(src, dst string) error {
	return os.Rename(src, dst)
}
