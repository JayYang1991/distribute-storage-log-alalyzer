package diagnosisclient

import "strings"

// restartForContext retires only this issue's transcript; cleanup remains owned
// by the existing session lifecycle. The caller must supply a full checkpoint.
func (s *nativeSession) restartForContext() error {
	if s.ID != "" {
		s.Retired = append(s.Retired, s.ID)
	}
	s.ID, s.Broken, s.RanOnce = "", false, false
	eff := resolveCommandExecutor(s.e)
	isCaptureMode := s.Kind == "command" && strings.EqualFold(strings.TrimSpace(eff.SessionMode), "capture")
	if s.Kind == "command" && !isCaptureMode {
		s.ID = issueSessionID(s.IssueID, s.Retired)
	}
	return s.save()
}
func nativeRecoveryPrompt(base, memory, latest string) string {
	return base + "\n[SESSION RECOVERY] Continue from persisted checkpoint; do not repeat completed operations. Missing observations are unknown, not successful.\n" + memory + "\nLatest platform input:\n" + latest
}
