//go:build !windows

package agentcli

func swapInstallBinary(candidateExe, installExe string) (string, error) {
	backupPath := ""
	prevPath := installExe + ".prev"
	if copyFileAtomic(installExe, prevPath, 0755) == nil {
		backupPath = prevPath
	}
	if err := copyFileAtomic(candidateExe, installExe, 0755); err != nil {
		return "", err
	}
	return backupPath, nil
}
