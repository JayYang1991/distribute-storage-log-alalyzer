package store

import (
	"bytes"
	"os"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func TestStore_SnapshotExportAndBackup(t *testing.T) {
	tmpDir, err := os.MkdirTemp("", "snap_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDir)

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	s, err := NewStore(cfg)
	if err != nil {
		t.Fatalf("NewStore failed: %v", err)
	}
	defer s.Close()

	// Initial TxID
	txID, err := s.CurrentTxID()
	if err != nil {
		t.Fatalf("CurrentTxID failed: %v", err)
	}
	if txID <= 0 {
		t.Errorf("expected positive txID, got %d", txID)
	}

	// Insert data to increment tx
	user := &model.User{
		ID:        "usr_snap_1",
		Username:  "snapuser",
		Role:      model.RoleUser,
		Status:    "active",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	if err := s.SaveUser(user); err != nil {
		t.Fatalf("SaveUser failed: %v", err)
	}

	newTxID, err := s.CurrentTxID()
	if err != nil {
		t.Fatalf("CurrentTxID after insert failed: %v", err)
	}
	if newTxID <= txID {
		t.Errorf("expected newTxID > txID, got newTxID=%d, txID=%d", newTxID, txID)
	}

	// BackupSnapshot
	var bufBackup bytes.Buffer
	if err := s.BackupSnapshot(&bufBackup); err != nil {
		t.Fatalf("BackupSnapshot failed: %v", err)
	}
	if bufBackup.Len() == 0 {
		t.Errorf("expected non-empty BackupSnapshot stream")
	}

	// ExportSnapshot
	var bufExport bytes.Buffer
	written, err := s.ExportSnapshot(&bufExport)
	if err != nil {
		t.Fatalf("ExportSnapshot failed: %v", err)
	}
	if written <= 0 || bufExport.Len() == 0 {
		t.Errorf("expected positive written bytes, got %d", written)
	}
	if int64(bufExport.Len()) != written {
		t.Errorf("buffer length %d != written %d", bufExport.Len(), written)
	}
}

func TestStore_ReloadFromSnapshot(t *testing.T) {
	tmpDirPrimary, err := os.MkdirTemp("", "primary_snap_*")
	if err != nil {
		t.Fatalf("failed to create primary temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDirPrimary)

	tmpDirReplica, err := os.MkdirTemp("", "replica_snap_*")
	if err != nil {
		t.Fatalf("failed to create replica temp dir: %v", err)
	}
	defer os.RemoveAll(tmpDirReplica)

	// 1. Primary node store
	cfgPrimary := config.DefaultConfig()
	cfgPrimary.DataDir = tmpDirPrimary

	primary, err := NewStore(cfgPrimary)
	if err != nil {
		t.Fatalf("NewStore primary failed: %v", err)
	}
	defer primary.Close()

	node := &model.Node{
		ID:            "primary-worker-1",
		Role:          "worker",
		IP:            "10.0.1.10",
		Port:          8080,
		Status:        "online",
		LastHeartbeat: time.Now(),
		JoinedAt:      time.Now(),
	}
	if err := primary.SaveNode(node); err != nil {
		t.Fatalf("primary.SaveNode failed: %v", err)
	}

	user := &model.User{
		ID:        "usr_primary_admin",
		Username:  "primary_admin",
		Role:      model.RoleAdmin,
		Status:    "active",
		CreatedAt: time.Now(),
		UpdatedAt: time.Now(),
	}
	if err := primary.SaveUser(user); err != nil {
		t.Fatalf("primary.SaveUser failed: %v", err)
	}

	// Export snapshot from primary
	var snapBuf bytes.Buffer
	if _, err := primary.ExportSnapshot(&snapBuf); err != nil {
		t.Fatalf("primary.ExportSnapshot failed: %v", err)
	}

	// 2. Replica node store (starts empty or with stale data)
	cfgReplica := config.DefaultConfig()
	cfgReplica.DataDir = tmpDirReplica

	replica, err := NewStore(cfgReplica)
	if err != nil {
		t.Fatalf("NewStore replica failed: %v", err)
	}
	defer replica.Close()

	staleNode := &model.Node{
		ID:            "old-replica-worker",
		Role:          "worker",
		IP:            "10.0.2.20",
		Port:          8080,
		Status:        "offline",
		LastHeartbeat: time.Now(),
		JoinedAt:      time.Now(),
	}
	if err := replica.SaveNode(staleNode); err != nil {
		t.Fatalf("replica.SaveNode stale failed: %v", err)
	}

	// 3. Reload replica from snapshot
	reloadedBytes, err := replica.ReloadFromSnapshot(&snapBuf)
	if err != nil {
		t.Fatalf("replica.ReloadFromSnapshot failed: %v", err)
	}
	if reloadedBytes <= 0 {
		t.Errorf("expected positive reloadedBytes, got %d", reloadedBytes)
	}

	// 4. Verify stale data gone, primary data present in replica
	_, err = replica.GetNode("old-replica-worker")
	if err == nil {
		t.Errorf("expected stale node to be gone after reload")
	}

	syncedNode, err := replica.GetNode("primary-worker-1")
	if err != nil {
		t.Fatalf("syncedNode GetNode failed on replica: %v", err)
	}
	if syncedNode.IP != "10.0.1.10" {
		t.Errorf("syncedNode IP mismatch: got %s, want 10.0.1.10", syncedNode.IP)
	}

	syncedUser, err := replica.GetUserByUsername("primary_admin")
	if err != nil {
		t.Fatalf("syncedUser GetUserByUsername failed on replica: %v", err)
	}
	if syncedUser.Username != "primary_admin" {
		t.Errorf("syncedUser Username mismatch: got %s, want primary_admin", syncedUser.Username)
	}

	// 5. Test invalid snapshot reload
	invalidBuf := bytes.NewReader([]byte("not a valid bolt db stream"))
	_, err = replica.ReloadFromSnapshot(invalidBuf)
	if err == nil {
		t.Errorf("expected error when reloading from corrupted snapshot data, got nil")
	}
}
