package config

import (
	"strings"
	"testing"
)

func TestVersion_Helpers(t *testing.T) {
	full := FullVersion()
	if !strings.HasPrefix(full, "1.1.4") {
		t.Errorf("expected FullVersion to start with 1.1.4, got: %s", full)
	}
	if !strings.Contains(full, GitCommit) {
		t.Errorf("expected FullVersion to contain commit %s, got: %s", GitCommit, full)
	}

	display := DisplayVersion()
	if !strings.HasPrefix(display, "v1.1.4") {
		t.Errorf("expected DisplayVersion to start with v1.1.4, got: %s", display)
	}

	info := GetVersionInfo()
	if info.Version != full {
		t.Errorf("expected info.Version == %s, got %s", full, info.Version)
	}
	if info.BaseVersion != "1.1.4" {
		t.Errorf("expected info.BaseVersion == 1.1.4, got %s", info.BaseVersion)
	}
	if info.Platform == "" || info.GoVersion == "" {
		t.Errorf("expected non-empty Platform and GoVersion")
	}
}
