package diagnosis

import (
	"strings"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestSanitizeAndBuildSkillDistillationRequest(t *testing.T) {
	raw := "osd.2 on node-01.cluster.internal (192.168.10.22:6800) failed auth token=supersecretvalue12345"
	clean := SanitizeDistillationText(raw)
	for _, leaked := range []string{"192.168.10.22", "node-01.cluster.internal", "supersecretvalue12345"} {
		if strings.Contains(clean, leaked) {
			t.Fatalf("expected %q redacted in %q", leaked, clean)
		}
	}
	if !strings.Contains(clean, "<NODE_IP>") || !strings.Contains(clean, "<NODE_HOST>") || !strings.Contains(clean, "<REDACTED_SECRET>") {
		t.Fatalf("missing redaction placeholders in %q", clean)
	}

	job := &model.DiagnosisJob{
		ID:      "dia-1",
		Symptom: "OSD slow requests on 10.20.30.40",
		Issues: []model.DiagnosisIssue{
			{
				ID:        "iss-1",
				Kind:      "component",
				Component: "osd",
				Result: &model.DiagnosisFinding{
					Summary:            "disk queue saturated on 10.20.30.40",
					RootCauseComponent: "osd",
					Observations:       []model.DiagnosisClaim{{Statement: "r_await spiked to 420ms on 10.20.30.40"}},
					Hypotheses:         []model.DiagnosisClaim{{Statement: "slow NVMe caused heartbeat timeout"}},
					CausalLinks:        []model.DiagnosisCausalLink{{From: "disk", To: "osd", Explanation: "slow write blocked op queue"}},
				},
				MemoryRecords: []model.DiagnosisMemoryRecord{
					{ID: "m1", Kind: "excluded", Content: "network MTU mismatch ruled out"},
				},
			},
		},
		Evidence: []model.DiagnosisEvidence{
			{ID: "ev-1", File: "osd.log", LineStart: 10, LineEnd: 12, Content: "ERR 10.20.30.40 heartbeat timeout Bearer abcdefghijkl12345"},
		},
	}

	desc, sample, comps := BuildSkillDistillationRequest(job, "Focus on slow op triage")
	if !strings.Contains(desc, "Focus on slow op triage") || !strings.Contains(desc, "r_await spiked") || !strings.Contains(desc, "network MTU mismatch") {
		t.Fatalf("distillation description missing expected context:\n%s", desc)
	}
	if strings.Contains(desc, "10.20.30.40") || strings.Contains(sample, "10.20.30.40") || strings.Contains(sample, "abcdefghijkl12345") {
		t.Fatalf("distillation output leaked sensitive info:\ndesc=%s\nsample=%s", desc, sample)
	}
	if len(comps) != 1 || comps[0] != "osd" {
		t.Fatalf("expected suggested components [osd], got %v", comps)
	}
}
