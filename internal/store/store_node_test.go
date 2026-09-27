package store

import (
	"os"
	"testing"
	"time"

	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/model"
)

func createTestNodeStore(t *testing.T) (*Store, func()) {
	tmpDir, err := os.MkdirTemp("", "store_node_test_*")
	if err != nil {
		t.Fatalf("failed to create temp dir: %v", err)
	}

	cfg := config.DefaultConfig()
	cfg.DataDir = tmpDir

	s, err := NewStore(cfg)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		t.Fatalf("failed to create store: %v", err)
	}

	cleanup := func() {
		_ = s.Close()
		_ = os.RemoveAll(tmpDir)
	}
	return s, cleanup
}

func TestStore_NodeCRUD(t *testing.T) {
	s, cleanup := createTestNodeStore(t)
	defer cleanup()

	// 1. SaveNode
	node := &model.Node{
		ID:            "worker-node-1",
		Role:          "worker",
		IP:            "192.168.1.101",
		Port:          8081,
		Status:        "online",
		LastHeartbeat: time.Now(),
		JoinedAt:      time.Now(),
	}
	if err := s.SaveNode(node); err != nil {
		t.Fatalf("SaveNode failed: %v", err)
	}

	// 2. GetNode by ID
	retrieved, err := s.GetNode("worker-node-1")
	if err != nil {
		t.Fatalf("GetNode failed: %v", err)
	}
	if retrieved.IP != "192.168.1.101" || retrieved.Port != 8081 {
		t.Errorf("GetNode returned unexpected info: %+v", retrieved)
	}

	// Query non-existent node
	_, err = s.GetNode("non-existent-node")
	if err == nil {
		t.Errorf("expected error for non-existent node, got nil")
	}

	// 3. GetNodeByAddr
	byAddr, err := s.GetNodeByAddr("192.168.1.101", 8081)
	if err != nil {
		t.Fatalf("GetNodeByAddr failed: %v", err)
	}
	if byAddr.ID != "worker-node-1" {
		t.Errorf("GetNodeByAddr ID mismatch: got %s, want worker-node-1", byAddr.ID)
	}

	// Query non-existent addr
	_, err = s.GetNodeByAddr("192.168.1.999", 8081)
	if err == nil {
		t.Errorf("expected error for non-existent address, got nil")
	}

	// 4. ListNodes
	nodes, err := s.ListNodes()
	if err != nil {
		t.Fatalf("ListNodes failed: %v", err)
	}
	if len(nodes) != 1 || nodes[0].ID != "worker-node-1" {
		t.Errorf("ListNodes unexpected result: %+v", nodes)
	}

	// 5. DeleteNode
	if err := s.DeleteNode("worker-node-1"); err != nil {
		t.Fatalf("DeleteNode failed: %v", err)
	}
	_, err = s.GetNode("worker-node-1")
	if err == nil {
		t.Errorf("expected error after delete, got nil")
	}

	// 6. DeleteNodeByAddr
	node2 := &model.Node{
		ID:            "worker-node-2",
		Role:          "worker",
		IP:            "192.168.1.102",
		Port:          8082,
		Status:        "online",
		LastHeartbeat: time.Now(),
		JoinedAt:      time.Now(),
	}
	if err := s.SaveNode(node2); err != nil {
		t.Fatalf("SaveNode failed: %v", err)
	}
	if err := s.DeleteNodeByAddr("192.168.1.102", 8082); err != nil {
		t.Fatalf("DeleteNodeByAddr failed: %v", err)
	}
	_, err = s.GetNode("worker-node-2")
	if err == nil {
		t.Errorf("expected error after DeleteNodeByAddr, got nil")
	}
}

func TestStore_NodeDecommission(t *testing.T) {
	s, cleanup := createTestNodeStore(t)
	defer cleanup()

	nodeID := "worker-node-decom"
	node := &model.Node{
		ID:            nodeID,
		Role:          "worker",
		IP:            "10.0.0.50",
		Port:          9000,
		Status:        "online",
		LastHeartbeat: time.Now(),
	}
	if err := s.SaveNode(node); err != nil {
		t.Fatalf("SaveNode failed: %v", err)
	}

	// Verify not decommissioned
	if s.IsNodeDecommissioned(nodeID) {
		t.Errorf("expected node to not be decommissioned initially")
	}

	// Decommission node
	if err := s.DecommissionNode(nodeID); err != nil {
		t.Fatalf("DecommissionNode failed: %v", err)
	}

	// Verify node is removed from active list and marked decommissioned
	_, err := s.GetNode(nodeID)
	if err == nil {
		t.Errorf("expected GetNode to fail after decommission, got nil")
	}
	if !s.IsNodeDecommissioned(nodeID) {
		t.Errorf("expected node to be decommissioned")
	}

	// ClearDecommissionedNode
	if err := s.ClearDecommissionedNode(nodeID); err != nil {
		t.Fatalf("ClearDecommissionedNode failed: %v", err)
	}
	if s.IsNodeDecommissioned(nodeID) {
		t.Errorf("expected node to not be decommissioned after clear")
	}

	// Test ClearDecommissionedByAddr: re-save node first so metadata (IP/Port) is recorded in decommission entry
	if err := s.SaveNode(node); err != nil {
		t.Fatalf("SaveNode before 2nd decommission failed: %v", err)
	}
	if err := s.DecommissionNode(nodeID); err != nil {
		t.Fatalf("DecommissionNode 2nd failed: %v", err)
	}
	if !s.IsNodeDecommissioned(nodeID) {
		t.Errorf("expected node to be decommissioned again")
	}

	// Clear by address
	if err := s.ClearDecommissionedByAddr("10.0.0.50", 9000); err != nil {
		t.Fatalf("ClearDecommissionedByAddr failed: %v", err)
	}
	if s.IsNodeDecommissioned(nodeID) {
		t.Errorf("expected node to be cleared by addr")
	}
}

func TestStore_CalculateNodeStorageUsageAndArchives(t *testing.T) {
	s, cleanup := createTestNodeStore(t)
	defer cleanup()

	nodeID := "storage-worker-1"
	node := &model.Node{
		ID:            nodeID,
		Role:          "worker",
		IP:            "192.168.10.15",
		Port:          8080,
		Status:        "online",
		LastHeartbeat: time.Now(),
	}
	if err := s.SaveNode(node); err != nil {
		t.Fatalf("SaveNode failed: %v", err)
	}

	// Initially 0 bytes and empty archives
	usage, err := s.CalculateNodeStorageUsage(nodeID)
	if err != nil {
		t.Fatalf("CalculateNodeStorageUsage failed: %v", err)
	}
	if usage != 0 {
		t.Errorf("expected 0 usage, got %d", usage)
	}

	archives, err := s.ListArchivesByNode(nodeID)
	if err != nil {
		t.Fatalf("ListArchivesByNode failed: %v", err)
	}
	if len(archives) != 0 {
		t.Errorf("expected empty archives list, got %d", len(archives))
	}

	// Add archives
	arc1 := &model.LogArchive{
		ID:            "arc_1",
		StorageNodeID: nodeID,
		Size:          1024 * 1024, // 1MB
		UploadTime:    time.Now(),
	}
	arc2 := &model.LogArchive{
		ID:            "arc_2",
		StorageNodeID: nodeID,
		Size:          2048 * 1024, // 2MB
		UploadTime:    time.Now(),
	}
	arcOther := &model.LogArchive{
		ID:            "arc_other",
		StorageNodeID: "storage-worker-2",
		Size:          5000,
		UploadTime:    time.Now(),
	}

	if err := s.SaveArchive(arc1); err != nil {
		t.Fatalf("SaveArchive 1 failed: %v", err)
	}
	if err := s.SaveArchive(arc2); err != nil {
		t.Fatalf("SaveArchive 2 failed: %v", err)
	}
	if err := s.SaveArchive(arcOther); err != nil {
		t.Fatalf("SaveArchive other failed: %v", err)
	}

	// Recalculate
	usage, err = s.CalculateNodeStorageUsage(nodeID)
	if err != nil {
		t.Fatalf("CalculateNodeStorageUsage failed: %v", err)
	}
	expectedUsage := int64(1024*1024 + 2048*1024)
	if usage != expectedUsage {
		t.Errorf("expected %d usage, got %d", expectedUsage, usage)
	}

	archives, err = s.ListArchivesByNode(nodeID)
	if err != nil {
		t.Fatalf("ListArchivesByNode failed: %v", err)
	}
	if len(archives) != 2 {
		t.Errorf("expected 2 archives for node, got %d", len(archives))
	}

	// Verify GetNodeByAddr also dynamically populates StorageUsedBytes
	fetchedNode, err := s.GetNodeByAddr("192.168.10.15", 8080)
	if err != nil {
		t.Fatalf("GetNodeByAddr failed: %v", err)
	}
	if fetchedNode.StorageUsedBytes != expectedUsage {
		t.Errorf("expected StorageUsedBytes %d, got %d", expectedUsage, fetchedNode.StorageUsedBytes)
	}
}
