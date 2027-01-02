//go:build !linux && !windows

package agentcli

func handoffPromotedSupervisor(_ string, _ string, _ []string, _ func()) error {
	return nil
}
