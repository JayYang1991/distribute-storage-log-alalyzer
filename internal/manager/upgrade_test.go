package manager

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"os"
	"path/filepath"
	"testing"
)

func TestExtractUpgradeBinary(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "upgrade_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	// 1. 构建一个模拟的 tar.gz 安装包，里面包含一个 mock 脚本作为 dist-log-analyzer 二进制
	mockBinContent := []byte("#!/bin/sh\nif [ \"$1\" = \"--help\" ]; then echo 'mock analyzer v2.0'; exit 0; fi\nexit 0\n")

	var tarGzBuf bytes.Buffer
	gw := gzip.NewWriter(&tarGzBuf)
	tw := tar.NewWriter(gw)

	header := &tar.Header{
		Name: "bin/dist-log-analyzer",
		Mode: 0755,
		Size: int64(len(mockBinContent)),
	}
	if err := tw.WriteHeader(header); err != nil {
		t.Fatalf("WriteHeader failed: %v", err)
	}
	if _, err := tw.Write(mockBinContent); err != nil {
		t.Fatalf("Write failed: %v", err)
	}
	_ = tw.Close()
	_ = gw.Close()

	// 2. 提取并校验升级包
	binPath, err := extractUpgradeBinary(tempDir, "dist-log-analyzer-linux-amd64.tar.gz", &tarGzBuf)
	if err != nil {
		t.Fatalf("extractUpgradeBinary failed: %v", err)
	}

	if filepath.Base(binPath) != "dist-log-analyzer" {
		t.Errorf("expected dist-log-analyzer, got: %s", binPath)
	}

	// 3. 测试非法/损坏升级包拦截
	badBuf := bytes.NewBufferString("corrupted random data")
	_, badErr := extractUpgradeBinary(tempDir, "broken.tar.gz", badBuf)
	if badErr == nil {
		t.Errorf("expected error for corrupted tar.gz, got nil")
	}
}

func TestUpgradePackageWithBundledClientPackages(t *testing.T) {
	tempDir, err := os.MkdirTemp("", "upgrade_pkg_test_*")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(tempDir)

	mockBinContent := []byte("#!/bin/sh\nexit 0\n")
	mockPkgContent := []byte("fake-agent-cli-windows-zip-bundle")

	var tarGzBuf bytes.Buffer
	gw := gzip.NewWriter(&tarGzBuf)
	tw := tar.NewWriter(gw)

	// Binary file
	_ = tw.WriteHeader(&tar.Header{
		Name: "bin/dist-log-analyzer",
		Mode: 0755,
		Size: int64(len(mockBinContent)),
	})
	_, _ = tw.Write(mockBinContent)

	// Client package inside archive
	_ = tw.WriteHeader(&tar.Header{
		Name: "packages/agent-cli/agent-cli-windows-amd64.zip",
		Mode: 0644,
		Size: int64(len(mockPkgContent)),
	})
	_, _ = tw.Write(mockPkgContent)

	_ = tw.Close()
	_ = gw.Close()

	binPath, err := extractUpgradeBinary(tempDir, "dist-log-analyzer-linux-amd64.tar.gz", &tarGzBuf)
	if err != nil {
		t.Fatalf("extractUpgradeBinary failed: %v", err)
	}
	if filepath.Base(binPath) != "dist-log-analyzer" {
		t.Fatalf("unexpected bin: %s", binPath)
	}

	// Verify client package extracted in tempDir
	extractedClientPkg := filepath.Join(tempDir, "packages", "agent-cli", "agent-cli-windows-amd64.zip")
	content, err := os.ReadFile(extractedClientPkg)
	if err != nil || string(content) != string(mockPkgContent) {
		t.Fatalf("client package not extracted properly from upgrade tarball: %v", err)
	}

	// Verify server sync from upgrade
	s, _ := diagnosisServer(t)
	synced := s.syncClientPackagesFromUpgrade(tempDir)
	if synced < 1 {
		t.Fatalf("expected at least 1 synced package, got %d", synced)
	}
	targetFile := filepath.Join(s.getPrimaryClientPackagesDir(), "agent-cli-windows-amd64.zip")
	syncedData, err := os.ReadFile(targetFile)
	if err != nil || string(syncedData) != string(mockPkgContent) {
		t.Fatalf("client package not properly synced to primary packages dir: %v", err)
	}
}
