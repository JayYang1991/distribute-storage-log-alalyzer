package model

import "testing"

func TestDiagnosisConfigUsesRemoteSandboxDefault(t *testing.T) {
	cases := []struct {
		name string
		cfg  DiagnosisConfig
		want bool
	}{
		{"unset_both_zero", DiagnosisConfig{}, true},
		{"auto_both_zero", DiagnosisConfig{DataAccessMode: "auto"}, true},
		{"explicit_remote_only_even_with_limits", DiagnosisConfig{DataAccessMode: "remote_only", MaxPrefetchTotalMB: 500}, true},
		{"explicit_prefetch_with_zero", DiagnosisConfig{DataAccessMode: "prefetch"}, false},
		{"explicit_total_limit", DiagnosisConfig{MaxPrefetchTotalMB: 200}, false},
		{"explicit_single_limit", DiagnosisConfig{MaxPrefetchSingleFileMB: 50}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.cfg.UsesRemoteSandboxDefault(); got != tc.want {
				t.Fatalf("got %v, want %v for cfg=%+v", got, tc.want, tc.cfg)
			}
		})
	}
}
