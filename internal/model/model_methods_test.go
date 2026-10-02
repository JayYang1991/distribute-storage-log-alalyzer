package model

import (
	"encoding/json"
	"testing"
)

func TestUser_HasPermission(t *testing.T) {
	// Nil user
	var nilUser *User
	if nilUser.HasPermission(PermRuleView) {
		t.Error("nil user should not have any permission")
	}

	// Admin user has all permissions
	admin := &User{Role: RoleAdmin}
	if !admin.HasPermission(PermRuleDelete) {
		t.Error("admin should have PermRuleDelete")
	}
	if !admin.HasPermission("any:arbitrary:perm") {
		t.Error("admin should have arbitrary permissions")
	}

	// Normal user with empty permissions has default ArchiveView and ArchiveUpload
	normal := &User{Role: RoleUser, Permissions: []string{}}
	if !normal.HasPermission(PermArchiveView) {
		t.Error("normal user with empty permissions should have PermArchiveView by default")
	}
	if !normal.HasPermission(PermArchiveUpload) {
		t.Error("normal user with empty permissions should have PermArchiveUpload by default")
	}
	if normal.HasPermission(PermRuleDelete) {
		t.Error("normal user with empty permissions should not have PermRuleDelete")
	}

	// User with explicit permissions
	configuredUser := &User{
		Role:        RoleUser,
		Permissions: []string{PermRuleView, PermRuleAdd},
	}
	if !configuredUser.HasPermission(PermRuleView) {
		t.Error("configured user should have PermRuleView")
	}
	if !configuredUser.HasPermission(PermRuleAdd) {
		t.Error("configured user should have PermRuleAdd")
	}
	if configuredUser.HasPermission(PermRuleDelete) {
		t.Error("configured user should not have PermRuleDelete")
	}

	// Wildcard permission
	wildcardUser := &User{
		Role:        RoleUser,
		Permissions: []string{"*"},
	}
	if !wildcardUser.HasPermission(PermRuleDelete) {
		t.Error("user with '*' should have any permission")
	}
}

func TestUser_CanDeleteArchive(t *testing.T) {
	// Nil user
	var nilUser *User
	if nilUser.CanDeleteArchive("user1") {
		t.Error("nil user should not be able to delete archive")
	}

	// Admin can delete any archive
	admin := &User{Username: "admin", Role: RoleAdmin}
	if !admin.CanDeleteArchive("user1") {
		t.Error("admin should be able to delete anyone's archive")
	}
	if !admin.CanDeleteArchive("") {
		t.Error("admin should be able to delete archive with empty owner")
	}

	// Owner can delete their own archive
	user1 := &User{Username: "user1", Role: RoleUser}
	if !user1.CanDeleteArchive("user1") {
		t.Error("user1 should be able to delete their own archive")
	}
	if user1.CanDeleteArchive("user2") {
		t.Error("user1 should not be able to delete user2's archive without permission")
	}

	// User with PermArchiveDelete can delete other user's archive
	privilegedUser := &User{
		Username:    "user3",
		Role:        RoleUser,
		Permissions: []string{PermArchiveDelete},
	}
	if !privilegedUser.CanDeleteArchive("user2") {
		t.Error("user with PermArchiveDelete should be able to delete user2's archive")
	}
}

func TestRule_UnmarshalJSON(t *testing.T) {
	// 1. ValueMapping as a JSON string
	ruleJSONStr := `{
		"id": "rule_01",
		"name": "Buffer I/O Error Rule",
		"pattern": "Buffer I/O error on dev sda",
		"value_mapping": "{\"sda\":\"系统主盘\"}",
		"enabled": true
	}`
	var r1 Rule
	if err := json.Unmarshal([]byte(ruleJSONStr), &r1); err != nil {
		t.Fatalf("failed to unmarshal r1: %v", err)
	}
	if r1.ID != "rule_01" || !r1.Enabled {
		t.Errorf("unexpected ID or Enabled: %+v", r1)
	}
	if r1.StorageType != "Generic" {
		t.Errorf("expected default StorageType Generic, got %s", r1.StorageType)
	}
	if r1.Layer != LayerHardware || r1.Role != RuleRoleOrigin {
		t.Errorf("expected inferred Layer=1, Role=origin, got Layer=%d, Role=%s", r1.Layer, r1.Role)
	}
	if r1.ValueMapping["sda"] != "系统主盘" {
		t.Errorf("expected ValueMapping sda -> 系统主盘, got %+v", r1.ValueMapping)
	}

	// 2. ValueMapping as an Object with missing Enabled (defaults to true)
	ruleJSONObj := `{
		"id": "rule_02",
		"name": "SCSI Timeout",
		"pattern": "scsi error aborting command",
		"storage_type": "Ceph",
		"value_mapping": {"aborting": "中止指令"}
	}`
	var r2 Rule
	if err := json.Unmarshal([]byte(ruleJSONObj), &r2); err != nil {
		t.Fatalf("failed to unmarshal r2: %v", err)
	}
	if !r2.Enabled {
		t.Error("missing enabled field should default to true")
	}
	if r2.StorageType != "Ceph" {
		t.Errorf("expected storage_type Ceph, got %s", r2.StorageType)
	}
	if r2.Layer != LayerKernel || r2.Role != RuleRoleOrigin {
		t.Errorf("expected Layer=2, Role=origin for scsi, got Layer=%d, Role=%s", r2.Layer, r2.Role)
	}
	if r2.ValueMapping["aborting"] != "中止指令" {
		t.Errorf("expected ValueMapping aborting -> 中止指令, got %+v", r2.ValueMapping)
	}

	// 3. Explicit Enabled = false and explicit Layer & Role
	ruleJSONExplicit := `{
		"id": "rule_03",
		"name": "Custom",
		"pattern": "custom_err",
		"enabled": false,
		"layer": 4,
		"role": "symptom"
	}`
	var r3 Rule
	if err := json.Unmarshal([]byte(ruleJSONExplicit), &r3); err != nil {
		t.Fatalf("failed to unmarshal r3: %v", err)
	}
	if r3.Enabled {
		t.Error("expected Enabled = false")
	}
	if r3.Layer != 4 || r3.Role != "symptom" {
		t.Errorf("expected explicit Layer=4, Role=symptom, got %d, %s", r3.Layer, r3.Role)
	}
}

func TestInferRuleLayerAndRole(t *testing.T) {
	tests := []struct {
		name, pattern, storageType, desc string
		expectedLayer                    int
		expectedRole                     string
	}{
		// Layer 1 - Hardware
		{"Disk Failure", "medium error on sector 123", "BLOCK", "", LayerHardware, RuleRoleOrigin},
		{"NIC Down", "link is down on eth0", "Generic", "", LayerHardware, RuleRoleOrigin},
		{"SMART Alert", "smart error detected", "Generic", "硬件错误告警", LayerHardware, RuleRoleOrigin},
		{"Bad Sector", "bad sector found", "Ceph", "", LayerHardware, RuleRoleOrigin},
		{"Drive Timeout", "drive timeout occurred", "Generic", "", LayerHardware, RuleRoleOrigin},
		{"掉盘检测", "物理磁盘掉线", "Generic", "", LayerHardware, RuleRoleOrigin},

		// Layer 2 - Kernel
		{"SCSI Reset", "kernel scsi reset initiated", "Linux", "", LayerKernel, RuleRoleOrigin},
		{"OOM Killer", "out of memory: killed process", "Linux", "", LayerKernel, RuleRoleOrigin},
		{"Kernel Log", "kern.log error message", "Linux", "", LayerKernel, RuleRoleOrigin},
		{"Hung Task", "hung_task timeout", "Linux", "kern.log warning", LayerKernel, RuleRoleOrigin},

		// Layer 5 - Business
		{"Task Blocked", "task blocked for more than 120 seconds", "Generic", "", LayerBusiness, RuleRoleSymptom},
		{"Read-only FS", "remounted read-only due to errors", "Generic", "", LayerBusiness, RuleRoleSymptom},
		{"Mount Failed", "mount timeout client error", "Generic", "", LayerBusiness, RuleRoleSymptom},
		{"XFS Shutdown", "xfs_force_shutdown triggered", "Generic", "", LayerBusiness, RuleRoleSymptom},

		// Layer 4 - Service
		{"QoS Throttle", "qos token bucket empty", "Ceph", "限流触发", LayerService, RuleRoleSymptom},
		{"Service Gateway", "api gateway retry timeout", "Generic", "超时异常", LayerService, RuleRoleSymptom},
		{"S3 Access", "s3 rgw connection pool full", "MinIO", "令牌耗尽", LayerService, RuleRoleSymptom},

		// Layer 3 - Persistence
		{"OSD Down", "osd down marked", "Ceph", "", LayerPersistence, RuleRoleOrigin},
		{"Index Failure", "write to index failed", "Ceph", "", LayerPersistence, RuleRoleOrigin},
		{"Peering Failed", "peering state failed", "Ceph", "wal verify failed", LayerPersistence, RuleRoleOrigin},
		{"Datanode Error", "datanode heartbeat missing", "HDFS", "", LayerPersistence, RuleRoleOrigin},

		// Default fallback
		{"Unknown", "something went wrong", "Generic", "", LayerPersistence, RuleRoleOrigin},
	}

	for _, tt := range tests {
		l, r := InferRuleLayerAndRole(tt.name, tt.pattern, tt.storageType, tt.desc)
		if l != tt.expectedLayer || r != tt.expectedRole {
			t.Errorf("InferRuleLayerAndRole(%q, %q, %q, %q) = (%d, %s), expected (%d, %s)",
				tt.name, tt.pattern, tt.storageType, tt.desc, l, r, tt.expectedLayer, tt.expectedRole)
		}
	}
}

func TestNormalizeLayer(t *testing.T) {
	cases := []struct {
		input    interface{}
		def      int
		expected int
	}{
		{nil, 3, 3},
		{1, 3, 1},
		{5, 3, 5},
		{6, 3, 3}, // out of range
		{float64(2), 3, 2},
		{float64(0), 3, 3}, // out of range
		{"1", 3, 1},
		{"l1", 3, 1},
		{"hardware", 3, 1},
		{"物理硬件", 3, 1},
		{"2", 3, 2},
		{"l2", 3, 2},
		{"kern", 3, 2},
		{"内核", 3, 2},
		{"3", 1, 3},
		{"l3", 1, 3},
		{"persist", 1, 3},
		{"持久化", 1, 3},
		{"core", 1, 3},
		{"存储核心", 1, 3},
		{"4", 1, 4},
		{"l4", 1, 4},
		{"serv", 1, 4},
		{"服务", 1, 4},
		{"网关", 1, 4},
		{"access", 1, 4},
		{"5", 1, 5},
		{"l5", 1, 5},
		{"busi", 1, 5},
		{"业务", 1, 5},
		{"comp", 1, 5},
		{"unknown", 2, 2},
	}

	for _, c := range cases {
		got := NormalizeLayer(c.input, c.def)
		if got != c.expected {
			t.Errorf("NormalizeLayer(%v, %d) = %d, expected %d", c.input, c.def, got, c.expected)
		}
	}
}

func TestPreprocessRule_Normalize(t *testing.T) {
	// 1. Nil rule
	var nilRule *PreprocessRule
	nilRule.Normalize() // should not panic

	// 2. Replacement empty, TargetValue set
	r1 := &PreprocessRule{TargetValue: "<*>"}
	r1.Normalize()
	if r1.Replacement != "<*>" {
		t.Errorf("expected Replacement to be <*>, got %s", r1.Replacement)
	}

	// 3. TargetValue empty, Replacement set
	r2 := &PreprocessRule{Replacement: "[MASK]"}
	r2.Normalize()
	if r2.TargetValue != "[MASK]" {
		t.Errorf("expected TargetValue to be [MASK], got %s", r2.TargetValue)
	}

	// 4. Order 0, Priority set
	r3 := &PreprocessRule{Priority: 10}
	r3.Normalize()
	if r3.Order != 10 {
		t.Errorf("expected Order to be 10, got %d", r3.Order)
	}

	// 5. Priority 0, Order set
	r4 := &PreprocessRule{Order: 20}
	r4.Normalize()
	if r4.Priority != 20 {
		t.Errorf("expected Priority to be 20, got %d", r4.Priority)
	}
}

func TestAIGlossaryTerm_MatchesCategory(t *testing.T) {
	termAll := &AIGlossaryTerm{StorageType: "ALL"}
	if !termAll.MatchesCategory("Ceph") {
		t.Error("StorageType ALL should match Ceph")
	}

	termWildcard := &AIGlossaryTerm{StorageType: "*"}
	if !termWildcard.MatchesCategory("Kubernetes") {
		t.Error("StorageType * should match Kubernetes")
	}

	termEmpty := &AIGlossaryTerm{StorageType: ""}
	if !termEmpty.MatchesCategory("Generic") {
		t.Error("StorageType '' should match Generic")
	}

	termMulti := &AIGlossaryTerm{StorageType: "Ceph, MinIO, HDFS"}
	if !termMulti.MatchesCategory("ceph") {
		t.Error("should match ceph (case-insensitive)")
	}
	if !termMulti.MatchesCategory("MinIO") {
		t.Error("should match MinIO")
	}
	if termMulti.MatchesCategory("Kafka") {
		t.Error("should not match Kafka")
	}

	// Target category empty -> defaults to Generic
	termGeneric := &AIGlossaryTerm{StorageType: "Generic"}
	if !termGeneric.MatchesCategory("") {
		t.Error("Generic term should match empty category")
	}
}

func TestAIWorkflowDefinition_MatchesCategory(t *testing.T) {
	wfAll := &AIWorkflowDefinition{StorageType: "ALL"}
	if !wfAll.MatchesCategory("Ceph") {
		t.Error("StorageType ALL should match Ceph")
	}

	wfWildcard := &AIWorkflowDefinition{StorageType: "*"}
	if !wfWildcard.MatchesCategory("HDFS") {
		t.Error("StorageType * should match HDFS")
	}

	wfMulti := &AIWorkflowDefinition{StorageType: "Ceph, Kubernetes"}
	if !wfMulti.MatchesCategory("ceph") {
		t.Error("should match ceph")
	}
	if !wfMulti.MatchesCategory("Kubernetes") {
		t.Error("should match Kubernetes")
	}
	if wfMulti.MatchesCategory("GlusterFS") {
		t.Error("should not match GlusterFS")
	}

	wfEmpty := &AIWorkflowDefinition{StorageType: ""}
	if !wfEmpty.MatchesCategory("") {
		t.Error("empty storage type should match empty target (Generic)")
	}
}
