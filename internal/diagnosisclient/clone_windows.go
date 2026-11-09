//go:build windows

package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/logdata"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

var (
	kernel32DLL   = windows.NewLazySystemDLL("kernel32.dll")
	procCopyFileW = kernel32DLL.NewProc("CopyFileW")
)

// normalizeWindowsLongPath adds \\?\ prefix to absolute paths exceeding 240 chars
func normalizeWindowsLongPath(p string) string {
	if len(p) < 240 || strings.HasPrefix(p, `\\?\`) {
		return p
	}
	abs, err := filepath.Abs(p)
	if err != nil {
		return p
	}
	if strings.HasPrefix(abs, `\\`) {
		return `\\?\UNC\` + abs[2:]
	}
	return `\\?\` + abs
}

// cloneOrCopyFile uses Win32 CopyFileW for kernel-level page copy when available,
// falling back to buffered streaming copy if needed.
func cloneOrCopyFile(ctx context.Context, src, dst string, size int64, budgetDir string) error {
	srcNorm := normalizeWindowsLongPath(src)
	dstNorm := normalizeWindowsLongPath(dst)

	if budgetDir != "" && size > 0 {
		if err := logdata.Reserve(budgetDir, size); err != nil {
			return err
		}
	}

	// 1. Try Win32 CopyFileW (bypasses userspace copy loop, leverages kernel file cache)
	srcPtr, err1 := windows.UTF16PtrFromString(srcNorm)
	dstPtr, err2 := windows.UTF16PtrFromString(dstNorm)
	if err1 == nil && err2 == nil {
		// bFailIfExists = 0 (false -> overwrite)
		r1, _, _ := procCopyFileW.Call(
			uintptr(unsafe.Pointer(srcPtr)),
			uintptr(unsafe.Pointer(dstPtr)),
			uintptr(0),
		)
		if r1 != 0 {
			return nil
		}
	}

	// 2. Fallback: Buffered streaming copy with logdata budget check
	in, err := os.Open(srcNorm)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dstNorm, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	defer out.Close()

	buf := make([]byte, 128*1024) // 128KB buffer for Windows NTFS throughput
	writer := io.Writer(out)
	if budgetDir != "" && size > 0 {
		writer = logdata.BudgetWriter(out, budgetDir, size)
	}
	reader := logdata.ContextReader{Ctx: ctx, Reader: in}
	_, copyErr := io.CopyBuffer(writer, reader, buf)
	return copyErr
}

// atomicRename renames src to dst on Windows with exponential backoff retry
// to handle transient Windows Defender / Anti-Virus scanning lock contention.
func atomicRename(src, dst string) error {
	srcNorm := normalizeWindowsLongPath(src)
	dstNorm := normalizeWindowsLongPath(dst)

	var lastErr error
	for attempt := 0; attempt < 5; attempt++ {
		err := os.Rename(srcNorm, dstNorm)
		if err == nil {
			return nil
		}
		lastErr = err

		// Check for ERROR_SHARING_VIOLATION (32) or ERROR_ACCESS_DENIED (5)
		var errno syscall.Errno
		if errors.As(err, &errno) {
			if errno == 32 || errno == 5 {
				time.Sleep(time.Duration(5*(1<<attempt)) * time.Millisecond) // 5ms, 10ms, 20ms, 40ms
				continue
			}
		}
		return err
	}
	return lastErr
}
