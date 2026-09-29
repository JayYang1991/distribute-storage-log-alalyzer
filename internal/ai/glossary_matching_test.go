package ai

import (
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestContainsWithBoundary_Positive(t *testing.T) {
	cases := []struct {
		name   string
		text   string
		target string
	}{
		{"Bracketed OSD", "[OSD.12] daemon crashed", "OSD"},
		{"Colon separated OSD", "OSD: DOWN reported by mon", "OSD"},
		{"Hyphen separated OSD", "ceph-OSD-12 failed to start", "OSD"},
		{"Slash separated", "StorageEngine/OSD/worker.go", "OSD"},
		{"Underscore composite suffix", "CHUNK_SEAL_TIMEOUT in thread 4", "CHUNK_SEAL"},
		{"Parentheses", "state transition to (QUORUM_ACK)", "QUORUM_ACK"},
		{"Function call parenthesis", "failed to invoke SYNC() on block device", "SYNC"},
		{"Port with colon", "bind to PORT: 8080 failed", "PORT"},
		{"Dot separated", "node.RAFT.election failed", "RAFT"},
		{"At text start", "DN registered successfully", "DN"},
		{"At text end", "cannot connect to target DN", "DN"},
		{"Chinese surrounding", "集群正在处理OSD故障转移流程", "OSD"},
		{"Exact match", "OSD", "OSD"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if !ContainsWithBoundary(tc.text, tc.target) {
				t.Errorf("Expected '%s' to match target '%s' with boundary, but got false", tc.text, tc.target)
			}
		})
	}
}

func TestContainsWithBoundary_Negative_PreventFalsePositives(t *testing.T) {
	cases := []struct {
		name   string
		text   string
		target string
		reason string
	}{
		{"Short DN in Wednesday", "Today is Wednesday meeting", "DN", "Embedded in normal English word"},
		{"Short DN in Midnight", "Backup started at Midnight", "DN", "Embedded in word"},
		{"4-letter SYNC in ASYNC", "Trigger ASYNC replication task", "SYNC", "Preceded by A"},
		{"4-letter SYNC in RESYNC", "Trigger RESYNC replication task", "SYNC", "Preceded by RE"},
		{"4-letter PORT in SUPPORT", "Call customer SUPPORT line", "PORT", "Preceded by SUP"},
		{"4-letter PORT in IMPORT", "Cannot IMPORT package internal/store", "PORT", "Preceded by IM"},
		{"4-letter PORT in EXPORT", "EXPORT data to s3 bucket", "PORT", "Preceded by EX"},
		{"4-letter RAFT in CRAFT", "Modern CRAFT techniques", "RAFT", "Preceded by C"},
		{"4-letter RAFT in DRAFT", "Save DRAFT state to database", "RAFT", "Preceded by D"},
		{"4-letter LOCK in BLOCK", "Reading physical BLOCK device 0", "LOCK", "Preceded by B"},
		{"4-letter LOCK in CLOCK", "System CLOCK skew detected", "LOCK", "Preceded by C"},
		{"4-letter PIPE in PIPELINE", "Execution PIPELINE failed", "PIPE", "Followed by LINE"},
		{"5-letter LEASE in RELEASE", "Version RELEASE tag v1.1.0", "LEASE", "Preceded by RE"},
		{"5-letter CLEAN in CLEANUP", "Running garbage CLEANUP job", "CLEAN", "Followed by UP"},
		{"OSD in POSDATA", "Reading POSDATA buffer", "OSD", "Embedded inside POSDATA"},
		{"META in METADATA", "METADATA partition full", "META", "Followed by DATA"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if ContainsWithBoundary(tc.text, tc.target) {
				t.Errorf("Expected '%s' to NOT match target '%s' (%s), but got true", tc.text, tc.target, tc.reason)
			}
		})
	}
}

func TestMatchGlossaryTerm(t *testing.T) {
	term := model.AIGlossaryTerm{
		Term:     "MDS_LEASE",
		FullName: "元数据主备同步租约 (MDS Lease)",
		Module:   "MetadataService",
		CommonPatterns: []string{
			"mds lease expired",
			"lease renew timeout",
			"MDS_LEASE_LOST",
		},
	}

	// 1. Direct Term Match with Boundary
	text1 := "ERROR [mds.a] MDS_LEASE_LOST: failed to renew lease"
	if !MatchGlossaryTerm(text1, term) {
		t.Errorf("Expected text1 to match term via MDS_LEASE_LOST")
	}

	// 2. CommonPattern Match
	text2 := "WARN [mds.b] heartbeat ok but lease renew timeout occurred"
	if !MatchGlossaryTerm(text2, term) {
		t.Errorf("Expected text2 to match term via CommonPatterns 'lease renew timeout'")
	}

	// 3. Substring false positive prevention in pattern
	termPort := model.AIGlossaryTerm{
		Term: "PORT",
		CommonPatterns: []string{
			"port binding error",
		},
	}
	textNegative := "INFO customer support team is investigating"
	if MatchGlossaryTerm(textNegative, termPort) {
		t.Errorf("Expected 'customer support' to NOT match term PORT")
	}

	textPositive := "ERROR port binding error on address 0.0.0.0:80"
	if !MatchGlossaryTerm(textPositive, termPort) {
		t.Errorf("Expected 'port binding error' to match term PORT")
	}
}

func TestAIGlossaryTerm_MatchesCategory(t *testing.T) {
	cases := []struct {
		name        string
		storageType string
		targetCat   string
		expected    bool
	}{
		{"Generic matches generic", "Generic", "Generic", true},
		{"Generic matches Ceph", "Generic", "Ceph", true},
		{"Empty storage_type matches anything", "", "Ceph", true},
		{"ALL matches anything", "ALL", "Kubernetes", true},
		{"Exact single match", "Ceph", "Ceph", true},
		{"Single mismatch", "Ceph", "Kubernetes", false},
		{"Multi-category match first", "Ceph, Kubernetes", "Ceph", true},
		{"Multi-category match second", "Ceph, Kubernetes", "Kubernetes", true},
		{"Multi-category mismatch", "Ceph, Kubernetes", "Kafka", false},
		{"Case insensitive", "ceph, kubernetes", "CEPH", true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			term := model.AIGlossaryTerm{
				Term:        "TEST",
				StorageType: tc.storageType,
			}
			res := term.MatchesCategory(tc.targetCat)
			if res != tc.expected {
				t.Errorf("MatchesCategory(%q) with StorageType %q = %v, expected %v",
					tc.targetCat, tc.storageType, res, tc.expected)
			}
		})
	}
}

