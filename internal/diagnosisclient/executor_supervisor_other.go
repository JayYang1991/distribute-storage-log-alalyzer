//go:build !linux && !windows

package diagnosisclient

// Other Unix platforms retain process-group cleanup.
func prepareSupervisor() error       { return nil }
func reapExecutorDescendants() error { return nil }
