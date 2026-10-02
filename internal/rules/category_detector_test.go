package rules

import (
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestIdentifyArchiveCategory(t *testing.T) {
	categories := []*model.ComponentCategory{
		{
			ID:            "cat_k8s",
			Name:          "Kubernetes",
			DetectPattern: "*k8s*, *kubelet*, regex:^cni.*\\.log$",
		},
		{
			ID:            "cat_ceph",
			Name:          "Ceph",
			DetectPattern: "*ceph*, *osd*, *mon*",
		},
		{
			ID:            "cat_generic",
			Name:          "Generic",
			DetectPattern: "*",
		},
	}

	// 1. Empty categories -> returns Generic
	if got := IdentifyArchiveCategory("some.tar.gz", nil, nil); got != "Generic" {
		t.Errorf("expected Generic for nil categories, got %s", got)
	}

	// 2. Matches archive filename
	gotK8s := IdentifyArchiveCategory("k8s-cluster-dump.tar.gz", nil, categories)
	if gotK8s != "Kubernetes" {
		t.Errorf("expected Kubernetes from filename, got %s", gotK8s)
	}

	// 3. Matches relative path in files
	files := []*model.LogFileItem{
		{RelativePath: "var/log/syslog"},
		{RelativePath: "var/log/ceph/ceph-osd.0.log"},
	}
	gotCeph := IdentifyArchiveCategory("dump.zip", files, categories)
	if gotCeph != "Ceph" {
		t.Errorf("expected Ceph from file relative path, got %s", gotCeph)
	}

	// 4. No matches -> returns Generic
	unmatchedFiles := []*model.LogFileItem{
		{RelativePath: "var/log/app.log"},
	}
	gotGeneric := IdentifyArchiveCategory("app.tar.gz", unmatchedFiles, categories)
	if gotGeneric != "Generic" {
		t.Errorf("expected Generic for unmatched, got %s", gotGeneric)
	}
}

func TestMatchPattern(t *testing.T) {
	cases := []struct {
		text     string
		pattern  string
		expected bool
	}{
		// Wildcard
		{"/var/log/ceph.log", "*ceph*", true},
		{"kubelet.log", "*kubelet*", true},
		{"var/log/k8s/node.log", "*k8s*", true},
		{"syslog.log", "sys?og.log", true},
		{"random.log", "*ceph*", false},

		// Plain substring
		{"my_custom_service.log", "custom", true},
		{"other.log", "custom", false},

		// Regex pattern
		{"cni-bridge.log", `^cni-.*\.log$`, true},
		{"flannel.log", `^cni-.*\.log$`, false},
	}

	for _, c := range cases {
		got := matchPattern(c.text, c.pattern)
		if got != c.expected {
			t.Errorf("matchPattern(%q, %q) = %v, expected %v", c.text, c.pattern, got, c.expected)
		}
	}
}
