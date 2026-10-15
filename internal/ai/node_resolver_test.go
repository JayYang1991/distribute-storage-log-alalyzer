package ai

import (
	"os"
	"path/filepath"
	"testing"
)

func TestNormalizeIPAndVariants(t *testing.T) {
	tests := []struct {
		input         string
		wantCanonical string
		wantContain   string
	}{
		{
			input:         "192.168.1.10:6800",
			wantCanonical: "192.168.1.10",
			wantContain:   "192_168_1_10",
		},
		{
			input:         "192_168_1_10",
			wantCanonical: "192.168.1.10",
			wantContain:   "192-168-1-10",
		},
		{
			input:         "10-0-1-5",
			wantCanonical: "10.0.1.5",
			wantContain:   "10_0_1_5",
		},
		{
			input:         "[2001:db8::1]:6800",
			wantCanonical: "2001:db8::1",
			wantContain:   "2001_db8__1",
		},
		{
			input:         "2408_8207_7880__10",
			wantCanonical: "2408:8207:7880::10",
			wantContain:   "[2408:8207:7880::10]",
		},
		{
			input:         "fe80__1",
			wantCanonical: "fe80::1",
			wantContain:   "fe80__1",
		},
		{
			input:         "not_an_ip_address_at_all",
			wantCanonical: "",
			wantContain:   "",
		},
	}

	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			canon, vars := NormalizeIPAndVariants(tt.input)
			if canon != tt.wantCanonical {
				t.Errorf("NormalizeIPAndVariants(%q) canonical = %q, want %q", tt.input, canon, tt.wantCanonical)
			}
			if tt.wantContain != "" {
				found := false
				for _, v := range vars {
					if v == tt.wantContain {
						found = true
						break
					}
				}
				if !found {
					t.Errorf("NormalizeIPAndVariants(%q) variants %v did not contain %q", tt.input, vars, tt.wantContain)
				}
			}
		})
	}
}

func TestArchiveNodeIndex_Resolution(t *testing.T) {
	tmpDir := t.TempDir()

	// 构造异构目录结构
	// 1. IP 下划线目录: 192_168_1_10/var/log/ceph/ceph-osd.2.log
	osd2Dir := filepath.Join(tmpDir, "192_168_1_10", "var", "log", "ceph")
	_ = os.MkdirAll(osd2Dir, 0755)
	_ = os.WriteFile(filepath.Join(osd2Dir, "ceph-osd.2.log"), []byte("osd.2 log content"), 0644)

	// 2. IPv6 双下划线目录: 2001_db8__1/osd.3.log
	osd3Dir := filepath.Join(tmpDir, "2001_db8__1")
	_ = os.MkdirAll(osd3Dir, 0755)
	_ = os.WriteFile(filepath.Join(osd3Dir, "osd.3.log"), []byte("osd.3 log content"), 0644)

	// 3. 主机名目录 + hosts 绑定: node-01/ceph.log
	node1Dir := filepath.Join(tmpDir, "node-01")
	_ = os.MkdirAll(node1Dir, 0755)
	_ = os.WriteFile(filepath.Join(node1Dir, "ceph.log"), []byte("node-01 log"), 0644)

	// 4. hosts 文件
	hostsContent := "192.168.1.50 node-01\n"
	_ = os.WriteFile(filepath.Join(tmpDir, "hosts"), []byte(hostsContent), 0644)

	idx, err := BuildArchiveNodeIndex(tmpDir)
	if err != nil {
		t.Fatalf("BuildArchiveNodeIndex failed: %v", err)
	}

	// Case 1: 查点分 IPv4 192.168.1.10 应能自动穿透命中 192_168_1_10/var/log/ceph/ceph-osd.2.log
	matched1, score1 := idx.ResolveTargetToFile("192.168.1.10:6800", "osd")
	if score1 < 80 || !filepath.IsAbs(matched1) && matched1 != "192_168_1_10/var/log/ceph/ceph-osd.2.log" {
		t.Errorf("ResolveTargetToFile(192.168.1.10) = %s (score %d), expected 192_168_1_10/.../ceph-osd.2.log", matched1, score1)
	}

	// Case 2: 查 osd.2 应能直接命中
	matched2, score2 := idx.ResolveTargetToFile("osd.2", "")
	if score2 < 90 || matched2 != "192_168_1_10/var/log/ceph/ceph-osd.2.log" {
		t.Errorf("ResolveTargetToFile(osd.2) = %s (score %d)", matched2, score2)
	}

	// Case 3: 查标准 IPv6 [2001:db8::1] 应能命中 2001_db8__1/osd.3.log
	matched3, score3 := idx.ResolveTargetToFile("[2001:db8::1]", "osd")
	if score3 < 80 || matched3 != "2001_db8__1/osd.3.log" {
		t.Errorf("ResolveTargetToFile(2001:db8::1) = %s (score %d)", matched3, score3)
	}

	// Case 4: 查 hosts 文件中绑定的 IP 192.168.1.50 应能命中 node-01/ceph.log
	matched4, score4 := idx.ResolveTargetToFile("192.168.1.50", "")
	if score4 < 60 || matched4 != "node-01/ceph.log" {
		t.Errorf("ResolveTargetToFile(192.168.1.50 via hosts) = %s (score %d)", matched4, score4)
	}

	// Case 5: 验证拓扑摘要
	summary := idx.GetTopologySummary(10)
	if summary == "" {
		t.Errorf("expected non-empty topology summary")
	}
}
