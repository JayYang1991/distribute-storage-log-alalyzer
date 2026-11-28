//go:build linux

package diagnosisclient

import (
	"bytes"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

type linuxProcEntry struct {
	pid  int
	ppid int
	comm string
}

func inspectProcessTree(rootPID int, token string) processTreeSnapshot {
	if rootPID <= 0 {
		return processTreeSnapshot{}
	}
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return processTreeSnapshot{}
	}

	procs := make(map[int]linuxProcEntry, len(entries))
	children := make(map[int][]int)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid, convErr := strconv.Atoi(entry.Name())
		if convErr != nil || pid <= 0 {
			continue
		}
		pe, ok := readLinuxProcStat(pid)
		if !ok {
			continue
		}
		procs[pid] = pe
		children[pe.ppid] = append(children[pe.ppid], pid)
	}

	if _, ok := procs[rootPID]; !ok {
		return processTreeSnapshot{}
	}

	snap := processTreeSnapshot{HasRoot: true}
	queue := []int{rootPID}
	visited := make(map[int]bool, 16)
	var leafPIDs []int

	for len(queue) > 0 {
		pid := queue[0]
		queue = queue[1:]
		if visited[pid] {
			continue
		}
		visited[pid] = true
		snap.ProcCount++
		snap.TotalRSSBytes += readLinuxProcRSS(pid)

		kids := children[pid]
		if len(kids) == 0 {
			if pid != rootPID || len(children[rootPID]) == 0 {
				leafPIDs = append(leafPIDs, pid)
			}
			continue
		}
		for _, k := range kids {
			if !visited[k] {
				queue = append(queue, k)
			}
		}
	}

	sort.Ints(leafPIDs)
	maxLeaves := 3
	for _, pid := range leafPIDs {
		cmd := readLinuxProcCmdline(pid, token)
		if cmd == "" {
			cmd = procs[pid].comm
		}
		cmd = truncateTraceText(cmd, 110)
		if cmd == "" {
			continue
		}
		snap.ActiveLeaves = append(snap.ActiveLeaves, cmd)
		if len(snap.ActiveLeaves) >= maxLeaves {
			break
		}
	}
	return snap
}

func readLinuxProcStat(pid int) (linuxProcEntry, bool) {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return linuxProcEntry{}, false
	}
	raw := string(data)
	lp := strings.IndexByte(raw, '(')
	rp := strings.LastIndexByte(raw, ')')
	if lp < 0 || rp <= lp || rp+2 >= len(raw) {
		return linuxProcEntry{}, false
	}
	comm := raw[lp+1 : rp]
	fields := strings.Fields(raw[rp+1:])
	if len(fields) < 2 {
		return linuxProcEntry{}, false
	}
	ppid, err := strconv.Atoi(fields[1])
	if err != nil {
		return linuxProcEntry{}, false
	}
	return linuxProcEntry{pid: pid, ppid: ppid, comm: comm}, true
}

func readLinuxProcRSS(pid int) uint64 {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "status"))
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "VmRSS:") {
			continue
		}
		fields := strings.Fields(strings.TrimPrefix(line, "VmRSS:"))
		if len(fields) == 0 {
			return 0
		}
		kb, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil {
			return 0
		}
		return kb * 1024
	}
	return 0
}

func readLinuxProcCmdline(pid int, token string) string {
	data, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	if err != nil || len(data) == 0 {
		return ""
	}
	parts := bytes.Split(bytes.TrimRight(data, "\x00"), []byte{0})
	tokens := make([]string, 0, len(parts))
	for _, part := range parts {
		if len(part) == 0 {
			continue
		}
		s := string(part)
		if token != "" {
			s = strings.ReplaceAll(s, token, "[REDACTED]")
		}
		tokens = append(tokens, s)
	}
	return strings.Join(tokens, " ")
}
