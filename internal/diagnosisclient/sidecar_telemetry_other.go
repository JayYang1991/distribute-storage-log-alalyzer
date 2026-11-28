//go:build !linux

package diagnosisclient

func inspectProcessTree(rootPID int, _ string) processTreeSnapshot {
	if rootPID <= 0 {
		return processTreeSnapshot{}
	}
	return processTreeSnapshot{
		HasRoot:   true,
		ProcCount: 1,
	}
}
