package diskutil

import (
	"context"
	"os"
	"testing"
	"time"
)

func TestResolveDiskDevice(t *testing.T) {
	// 空路径直接返回空且就绪
	dev, ready := ResolveDiskDevice("")
	if dev != "" || !ready {
		t.Fatalf("expected empty and true, got dev=%s, ready=%v", dev, ready)
	}

	// 存在的文件路径（使用临时文件模拟）
	tmpFile, err := os.CreateTemp("", "diskutil-test-*")
	if err != nil {
		t.Fatalf("failed to create temp file: %v", err)
	}
	defer os.Remove(tmpFile.Name())
	tmpFile.Close()

	dev, ready = ResolveDiskDevice(tmpFile.Name())
	if dev != tmpFile.Name() || !ready {
		t.Fatalf("expected %s and ready=true, got dev=%s, ready=%v", tmpFile.Name(), dev, ready)
	}

	// 不存在的 UUID
	dev, ready = ResolveDiskDevice("UUID=non-existent-uuid-12345")
	if ready {
		t.Fatalf("expected non-existent UUID to not be ready, got dev=%s", dev)
	}

	// 不存在的 /dev/disk 路径
	dev, ready = ResolveDiskDevice("/dev/disk/by-id/non-existent-id")
	if ready {
		t.Fatalf("expected non-existent id to not be ready, got dev=%s", dev)
	}
}

func TestIsMountPointMounted(t *testing.T) {
	// 检查空路径
	if IsMountPointMounted("") {
		t.Fatalf("expected empty mount point to be false")
	}

	// / 根目录在 linux 上必然处于挂载状态
	if !IsMountPointMounted("/") {
		t.Fatalf("expected root / to be mounted")
	}

	// 不存在的随机挂载点必然未挂载
	if IsMountPointMounted("/non-existent-mount-point-xyz-987") {
		t.Fatalf("expected non-existent mount point to be unmounted")
	}
}

func TestEnsureDiskReadyAndMounted_Empty(t *testing.T) {
	ctx := context.Background()
	// 当磁盘或挂载点为空时，应直接返回 nil
	if err := EnsureDiskReadyAndMounted(ctx, "", "", "ext4", 1*time.Second); err != nil {
		t.Fatalf("expected nil error on empty disk dev, got: %v", err)
	}

	// 当挂载点为已经挂载的目录（如 /）时，直接返回 nil
	if err := EnsureDiskReadyAndMounted(ctx, "/dev/nonexistent", "/", "ext4", 1*time.Second); err != nil {
		t.Fatalf("expected nil when mountpoint already mounted, got: %v", err)
	}

	// 当挂载点不存在且设备不存在时，超时退出
	ctxTimeout, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	err := EnsureDiskReadyAndMounted(ctxTimeout, "UUID=missing-uuid", "/mnt/missing-point-xyz", "ext4", 100*time.Millisecond)
	if err == nil {
		t.Fatalf("expected error on timeout, got nil")
	}
}
