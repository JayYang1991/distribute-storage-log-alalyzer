package model

import (
	"errors"
	"testing"
	"time"
)

func TestInferenceBudgetReservationsAreConservative(t *testing.T) {
	cases := []struct {
		name          string
		policy        InferenceBudgetPolicy
		first, second InferenceReservation
		wantFirst     bool
	}{
		{"calls", InferenceBudgetPolicy{MaxCalls: 1}, InferenceReservation{InputTokens: 1, OutputTokens: 1}, InferenceReservation{InputTokens: 1, OutputTokens: 1}, true},
		{"input", InferenceBudgetPolicy{MaxInputTokens: 10}, InferenceReservation{InputTokens: 8, OutputTokens: 1}, InferenceReservation{InputTokens: 3, OutputTokens: 1}, true},
		{"output", InferenceBudgetPolicy{MaxOutputTokens: 10}, InferenceReservation{InputTokens: 1, OutputTokens: 8}, InferenceReservation{InputTokens: 1, OutputTokens: 3}, true},
		{"money", InferenceBudgetPolicy{MaxCostMicrousd: 10}, InferenceReservation{InputTokens: 4, OutputTokens: 4, Pricing: &InferencePricing{1000000, 1000000}}, InferenceReservation{InputTokens: 4, OutputTokens: 4, Pricing: &InferencePricing{1000000, 1000000}}, true},
		{"unknown-price", InferenceBudgetPolicy{MaxCostMicrousd: 10}, InferenceReservation{InputTokens: 1, OutputTokens: 1}, InferenceReservation{}, false},
		{"estimated-count", InferenceBudgetPolicy{MaxCostMicrousd: 10}, InferenceReservation{InputTokens: 1, OutputTokens: 1, Estimated: true, Pricing: &InferencePricing{}}, InferenceReservation{}, false},
		{"hidden-native", InferenceBudgetPolicy{MaxCostMicrousd: 10}, InferenceReservation{InputTokens: 1, OutputTokens: 1, Opaque: true, Pricing: &InferencePricing{}}, InferenceReservation{}, false},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			j := &DiagnosisJob{Config: DiagnosisConfig{InferenceBudget: &tt.policy}}
			err := ReserveInference(j, tt.first, time.Now())
			if (err == nil) != tt.wantFirst {
				t.Fatal(err)
			}
			if tt.wantFirst {
				before := *j.InferenceBudget
				if err := ReserveInference(j, tt.second, time.Now()); !errors.Is(err, ErrInferenceBudget) {
					t.Fatal(err)
				}
				if j.InferenceBudget.Calls != before.Calls || j.InferenceBudget.CostMicrousd != before.CostMicrousd {
					t.Fatal("rejected reservation mutated ledger")
				}
			}
		})
	}
}
func TestFreeModelAndUnknownNativeCostsRemainDistinct(t *testing.T) {
	j := &DiagnosisJob{Config: DiagnosisConfig{InferenceBudget: &InferenceBudgetPolicy{MaxCostMicrousd: 1}}}
	if err := ReserveInference(j, InferenceReservation{InputTokens: 1, OutputTokens: 1, Pricing: &InferencePricing{}}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if j.InferenceBudget.UnknownCost {
		t.Fatal("explicit free price treated unknown")
	}
	j = &DiagnosisJob{}
	if err := ReserveInference(j, InferenceReservation{InputTokens: 1, OutputTokens: 1, Estimated: true, Opaque: true}, time.Now()); err != nil {
		t.Fatal(err)
	}
	if !j.InferenceBudget.UnknownCost || !j.InferenceBudget.Opaque {
		t.Fatal("hidden cost claimed exact")
	}
}
