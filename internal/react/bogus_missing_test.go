package react

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestBogusMissingCheckerTriggersAfterFirstToolStep(t *testing.T) {
	engine := NewEngine()

	var modelCalls int32
	var sawRemoteEvidenceHint atomic.Bool
	var checkerCalls int32

	mockInvoker := func(ctx context.Context, system, prompt string) (string, error) {
		turn := atomic.AddInt32(&modelCalls, 1)
		switch turn {
		case 1:
			// step == 0: invokes a tool (e.g. sandbox probe).
			return `{"tool":{"name":"sandbox_exec","command":"ls /inputs"},"memory":"probing sandbox"}`, nil
		case 2:
			// step == 1: wrongly claims platform tools are unavailable.
			return `{"result":{"summary":"platform tools unavailable in local ToolSearch","verdict":"insufficient"}}`, nil
		default:
			// step == 2: should receive PROTOCOL CORRECTION mentioning register_remote_evidence.
			if strings.Contains(prompt, "PROTOCOL CORRECTION") && strings.Contains(prompt, "register_remote_evidence") {
				sawRemoteEvidenceHint.Store(true)
			}
			return `{"result":{"summary":"recovered via register_remote_evidence","verdict":"supported"}}`, nil
		}
	}

	mockExecutor := func(ctx context.Context, call ToolCall) ToolOutcome {
		out := `{"exit_code":1,"stderr":"Permission denied"}`
		return ToolOutcome{
			Name:       call.Name,
			Output:     []byte(out),
			OutputText: out,
		}
	}

	bogusChecker := func(step *ParsedStep) bool {
		atomic.AddInt32(&checkerCalls, 1)
		return step.ResultFinding != nil && strings.Contains(step.ResultFinding.Summary, "platform tools unavailable")
	}

	res, err := engine.Run(context.Background(), RunRequest{
		SystemPrompt:        "system",
		BasePrompt:          "diagnose mdc",
		SliceLimit:          6,
		ModelInvoker:        mockInvoker,
		ToolExecutor:        mockExecutor,
		BogusMissingChecker: bogusChecker,
		Policy: model.ReActEnginePolicy{
			LoopGuardMaxDuplicates: 2,
			LoopGuardMaxZeroHits:   2,
			MaxParallelTools:       1,
		},
	})
	if err != nil {
		t.Fatalf("engine.Run failed: %v", err)
	}
	if got := atomic.LoadInt32(&modelCalls); got != 3 {
		t.Fatalf("expected 3 model calls (tool -> bogus final -> recovered final), got %d", got)
	}
	if got := atomic.LoadInt32(&checkerCalls); got < 2 {
		t.Fatalf("expected BogusMissingChecker to be invoked after step 0, got %d calls", got)
	}
	if !sawRemoteEvidenceHint.Load() {
		t.Fatal("expected PROTOCOL CORRECTION prompt to include register_remote_evidence guidance")
	}
	if res.FinalFinding == nil || res.FinalFinding.Summary != "recovered via register_remote_evidence" {
		t.Fatalf("unexpected final finding: %+v", res.FinalFinding)
	}
}
