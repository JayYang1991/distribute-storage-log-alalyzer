package diagnosis

import (
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestFindingAllowsRefutedHypothesisWithOnlyCounterEvidence(t *testing.T) {
	j := fixture(t)
	issue := &j.Issues[1]
	j.Evidence = []model.DiagnosisEvidence{{ID: "ev-link-healthy", File: "storage.log"}}
	finding := model.DiagnosisFinding{
		Summary: "Link failure refuted by healthy link measurements", Verdict: "refuted", Memory: "checked link",
		Hypotheses: []model.DiagnosisClaim{{Statement: "Link failure caused timeout", CounterEvidenceIDs: []string{"ev-link-healthy"}}},
	}
	if err := ValidateFinding(j, issue, finding); err != nil {
		t.Fatalf("registered counterevidence should support a refuted hypothesis: %v", err)
	}
	for _, tc := range []struct {
		name, evidenceID string
		observation      bool
	}{
		{"unknown counterevidence", "ev-invented", false},
		{"out of scope counterevidence", "ev-private", false},
		{"no evidence", "", false},
		{"observation without positive evidence", "ev-link-healthy", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j.Evidence = append(j.Evidence, model.DiagnosisEvidence{ID: "ev-private", File: "secret.key"})
			candidate := finding
			claim := model.DiagnosisClaim{Statement: "claim"}
			if tc.evidenceID != "" {
				claim.CounterEvidenceIDs = []string{tc.evidenceID}
			}
			candidate.Hypotheses = []model.DiagnosisClaim{claim}
			if tc.observation {
				candidate.Observations, candidate.Hypotheses = candidate.Hypotheses, nil
			}
			if err := ValidateFinding(j, issue, candidate); err == nil {
				t.Fatal("expected invalid evidence claim to be rejected")
			}
		})
	}
}
