package model

import (
	"errors"
	"fmt"
	"strings"
	"time"
)

// Prices are configured micro-USD per million tokens, not provider invoices.
type InferencePricing struct {
	InputMicrousdPerMillion  int64 `json:"input_microusd_per_million"`
	OutputMicrousdPerMillion int64 `json:"output_microusd_per_million"`
}
type InferenceBudgetPolicy struct {
	MaxCalls        int64 `json:"max_calls,omitempty"`
	MaxInputTokens  int64 `json:"max_input_tokens,omitempty"`
	MaxOutputTokens int64 `json:"max_output_tokens,omitempty"`
	MaxCostMicrousd int64 `json:"max_cost_microusd,omitempty"`
}

func (p InferenceBudgetPolicy) Effective() InferenceBudgetPolicy {
	if p.MaxCalls == 0 {
		p.MaxCalls = 512
	}
	if p.MaxInputTokens == 0 {
		p.MaxInputTokens = 16000000
	}
	if p.MaxOutputTokens == 0 {
		p.MaxOutputTokens = 4000000
	}
	return p
}
func (p InferenceBudgetPolicy) Validate() error {
	if p.MaxCalls < 0 || p.MaxCalls > 100000 || p.MaxInputTokens < 0 || p.MaxInputTokens > 1000000000 || p.MaxOutputTokens < 0 || p.MaxOutputTokens > 1000000000 || p.MaxCostMicrousd < 0 || p.MaxCostMicrousd > 1000000000000 {
		return errors.New("invalid inference budget limits")
	}
	return nil
}

type InferenceReservation struct {
	ModelID      string            `json:"model_id"`
	InputTokens  int64             `json:"input_tokens"`
	OutputTokens int64             `json:"output_tokens"`
	Estimated    bool              `json:"estimated"`
	Opaque       bool              `json:"opaque,omitempty"`
	Pricing      *InferencePricing `json:"pricing,omitempty"`
}
type InferenceBudgetState struct {
	Calls               int64     `json:"calls"`
	InputTokens         int64     `json:"input_tokens"`
	OutputTokens        int64     `json:"output_tokens"`
	CostMicrousd        int64     `json:"cost_microusd"`
	Estimated           bool      `json:"estimated,omitempty"`
	Opaque              bool      `json:"opaque,omitempty"`
	UnknownCost         bool      `json:"unknown_cost,omitempty"`
	ModelIDs            []string  `json:"model_ids,omitempty"`
	ContextFailedModels []string  `json:"context_failed_models,omitempty"`
	UpdatedAt           time.Time `json:"updated_at"`
}

var ErrInferenceBudget = errors.New("inference budget exhausted or unverifiable")

func ReserveInference(j *DiagnosisJob, req InferenceReservation, now time.Time) error {
	policy := InferenceBudgetPolicy{}
	if j.Config.InferenceBudget != nil {
		policy = *j.Config.InferenceBudget
	}
	if err := policy.Validate(); err != nil {
		return err
	}
	policy = policy.Effective()
	if req.InputTokens < 0 || req.InputTokens > 16000000 || req.OutputTokens <= 0 || req.OutputTokens > 1048576 || len(req.ModelID) > 512 {
		return fmt.Errorf("%w: invalid reservation", ErrInferenceBudget)
	}
	var cost int64
	known := req.Pricing != nil && !req.Opaque && !req.Estimated
	if req.Pricing != nil {
		in, out := req.Pricing.InputMicrousdPerMillion, req.Pricing.OutputMicrousdPerMillion
		if in < 0 || out < 0 || in > 1000000000 || out > 1000000000 {
			return errors.New("invalid configured inference prices")
		}
		cost = (req.InputTokens*in + req.OutputTokens*out + 999999) / 1000000
	}
	if policy.MaxCostMicrousd > 0 && (!known || (j.InferenceBudget != nil && j.InferenceBudget.UnknownCost)) {
		return fmt.Errorf("%w: cost cap requires exact input count, bounded output and configured prices; native/proxy hidden inference is unsupported", ErrInferenceBudget)
	}
	next := InferenceBudgetState{}
	if j.InferenceBudget != nil {
		next = *j.InferenceBudget
	}
	if next.Calls >= policy.MaxCalls || req.InputTokens > policy.MaxInputTokens-next.InputTokens || req.OutputTokens > policy.MaxOutputTokens-next.OutputTokens || (policy.MaxCostMicrousd > 0 && cost > policy.MaxCostMicrousd-next.CostMicrousd) {
		return fmt.Errorf("%w: task call/token/cost reservation limit reached", ErrInferenceBudget)
	}
	next.Calls++
	next.InputTokens += req.InputTokens
	next.OutputTokens += req.OutputTokens
	next.CostMicrousd += cost
	next.Estimated = next.Estimated || req.Estimated
	next.Opaque = next.Opaque || req.Opaque
	next.UnknownCost = next.UnknownCost || !known
	found := false
	for _, id := range next.ModelIDs {
		if id == req.ModelID {
			found = true
		}
	}
	if !found && len(next.ModelIDs) < 64 {
		next.ModelIDs = append(append([]string{}, next.ModelIDs...), req.ModelID)
	}
	next.UpdatedAt = now.UTC()
	j.InferenceBudget = &next
	return nil
}

func IsInferenceBudgetError(err error) bool {
	return errors.Is(err, ErrInferenceBudget) || (err != nil && strings.Contains(err.Error(), ErrInferenceBudget.Error()))
}
