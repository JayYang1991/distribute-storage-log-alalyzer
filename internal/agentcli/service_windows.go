package agentcli

import (
	"context"
	"golang.org/x/sys/windows/svc"
)

type windowsService struct{ path, version string }

func (s *windowsService) Execute(_ []string, requests <-chan svc.ChangeRequest, status chan<- svc.Status) (bool, uint32) {
	status <- svc.Status{State: svc.StartPending}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- RunSupervised(ctx, s.path, s.version) }()
	current := svc.Status{State: svc.Running, Accepts: svc.AcceptStop | svc.AcceptShutdown}
	status <- current
	for {
		select {
		case err := <-done:
			if err != nil {
				return false, 1
			}
			return false, 0
		case req := <-requests:
			switch req.Cmd {
			case svc.Interrogate:
				status <- current
			case svc.Stop, svc.Shutdown:
				status <- svc.Status{State: svc.StopPending}
				cancel()
				if <-done != nil {
					return false, 1
				}
				return false, 0
			}
		}
	}
}

func RunService(path, version string) error {
	return svc.Run("DistLogAgentCLI", &windowsService{path: path, version: version})
}
