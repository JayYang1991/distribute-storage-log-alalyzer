package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"dist-log-analyzer/internal/clientupdate"
)

func TestPublishedClientPackagesHaveVerifiedUpgradeManifest(t *testing.T) {
	for _, target := range []string{"linux-amd64", "linux-arm64", "windows-amd64", "windows-arm64"} {
		t.Run(target, func(t *testing.T) {
			ext := ".tar.gz"
			if strings.HasPrefix(target, "windows") {
				ext = ".zip"
			}
			file := filepath.Join("..", "..", "dist", "agent-cli", "agent-cli-"+target+ext)
			if _, err := os.Stat(file); os.IsNotExist(err) {
				t.Skip("no local distribution package")
			}
			release, err := clientupdate.Inspect(file, target, nil)
			if err != nil || release.Version == "" {
				t.Fatalf("rebuild client packages with tools/build_agent_cli.sh: %v", err)
			}
			if !strings.Contains(release.Version, "-") {
				t.Fatalf("expected client release version to contain commit id (e.g. v1.1.4-657345b), got: %s", release.Version)
			}
		})
	}
}
