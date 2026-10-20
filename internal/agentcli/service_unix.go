//go:build !windows

package agentcli

import "fmt"

func RunService(path, version string) error {
	return fmt.Errorf("use systemd with agent-cli run --config <path> on Linux")
}
