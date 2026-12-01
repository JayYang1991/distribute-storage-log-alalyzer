package diagnosisclient

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

func applyWindowsBatchCmdLine(cmd *exec.Cmd) {
	if cmd == nil || len(cmd.Args) < 3 {
		return
	}
	if !strings.EqualFold(cmd.Args[1], "/c") || !isWindowsBatch(cmd.Args[2]) {
		return
	}
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	comspec := cmd.Args[0]
	if comspec == "" {
		comspec = cmd.Path
	}
	cmd.SysProcAttr.CmdLine = windowsBatchCommandLine(comspec, cmd.Args[2], cmd.Args[3:]...)
}

func hideExecutor(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.HideWindow = true
	cmd.SysProcAttr.CreationFlags = 0x08000000 | 0x00004000
	cmd.WaitDelay = 3 * time.Second
}

func prepareExecutorSupervisor(cmd *exec.Cmd, exe string) (func() error, error) {
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return nil, err
	}
	info := windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION{}
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if _, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	if err = windows.SetHandleInformation(job, windows.HANDLE_FLAG_INHERIT, windows.HANDLE_FLAG_INHERIT); err != nil {
		windows.CloseHandle(job)
		return nil, err
	}
	hideExecutor(cmd)
	cmd.SysProcAttr.CmdLine = ""
	cmd.SysProcAttr.AdditionalInheritedHandles = []syscall.Handle{syscall.Handle(job)}
	cmd.Args = append([]string{exe, executorSupervisorArg, strconv.FormatUint(uint64(job), 10), cmd.Path}, cmd.Args...)
	cmd.Path = exe
	var mu sync.Mutex
	closed := false
	release := func() error {
		mu.Lock()
		defer mu.Unlock()
		if closed {
			return nil
		}
		closed = true
		return windows.CloseHandle(job)
	}
	cmd.Cancel = release
	return release, nil
}

func superviseExecutor(control, path string, args []string) int {
	value, err := strconv.ParseUint(control, 10, 64)
	if err != nil {
		return 1
	}
	job := windows.Handle(value)
	// Join before launching the executor. No executor code can run outside the job.
	// Closing our copy leaves the client as sole owner; if it already died this
	// close kills us before we can start an unowned executor.
	if err = windows.AssignProcessToJobObject(job, windows.CurrentProcess()); err != nil {
		windows.CloseHandle(job)
		fmt.Fprintln(os.Stderr, "executor job assignment:", err)
		return 1
	}
	if err = windows.CloseHandle(job); err != nil {
		return 1
	}
	cmd := &exec.Cmd{Path: path, Args: args, Stdin: os.Stdin, Stdout: struct{ io.Writer }{os.Stdout}, Stderr: struct{ io.Writer }{os.Stderr},
		WaitDelay:   100 * time.Millisecond,
		SysProcAttr: &syscall.SysProcAttr{HideWindow: true, CreationFlags: 0x08000000 | 0x00004000}}
	applyWindowsBatchCmdLine(cmd)
	err = cmd.Run()
	// Do not let background descendants keep the supervisor's output handles
	// open. Its exit lets the client close the job and reap those descendants.
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil
	}
	return executorExitCode(err)
}
