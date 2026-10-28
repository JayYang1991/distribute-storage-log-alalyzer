package diagnosisclient

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

func prepareSupervisor() error {
	// Adopt double-forked/setsid children instead of losing them to init.
	return unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0)
}

func reapExecutorDescendants() error {
	deadline := time.Now().Add(3 * time.Second)
	for {
		for {
			pid, err := unix.Wait4(-1, nil, unix.WNOHANG, nil)
			if pid <= 0 || err != nil {
				break
			}
		}
		// Go can start children on any OS thread, so inspect every thread's list.
		lists, err := filepath.Glob("/proc/self/task/*/children")
		if err != nil {
			return err
		}
		live := false
		for _, list := range lists {
			data, err := os.ReadFile(list)
			if os.IsNotExist(err) {
				continue
			} // the runtime retired this thread
			if err != nil {
				return err
			}
			for _, field := range strings.Fields(string(data)) {
				pid, err := strconv.Atoi(field)
				if err != nil || pid <= 0 {
					continue
				}
				live = true
				// These are our own unreaped children: their PIDs cannot be reused until
				// this supervisor calls Wait4 again. Kill parents, then reap their adoptees.
				if err = unix.Kill(pid, unix.SIGKILL); err != nil && err != unix.ESRCH {
					return err
				}
			}
		}
		if !live {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("executor descendants did not exit within cleanup deadline")
		}
		time.Sleep(10 * time.Millisecond)
	}
}
