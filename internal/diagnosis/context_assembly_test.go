package diagnosis

import (
	"context"
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
	"errors"
	"strings"
	"testing"
)

func TestFirstTurnBudgetCompactsHistoryAndKeepsContract(t *testing.T) {
	ctx := aicontext.WithPlanner(context.Background(), func(_ context.Context, s, p string) aicontext.Budget {
		return aicontext.Budget{Window: 20000, Input: len(s) + len(p), Output: 100}
	})
	task := Task{Issue: model.DiagnosisIssue{ID: "current", Question: "immutable target"}, Squad: &SquadContext{Tasks: []SquadTaskView{{ID: "old", Report: strings.Repeat("historical", 10000)}}}}
	called := false
	_, err := Execute(ctx, task, func(_ context.Context, s, p string) (string, error) {
		called = true
		if !strings.Contains(p, "immutable target") || strings.Contains(p, strings.Repeat("historical", 100)) {
			t.Fatal("bad assembly")
		}
		return "", errors.New("fixture")
	}, nil, nil)
	if !called || err == nil {
		t.Fatal("first turn assembly not used", err)
	}
	if task.Squad.Tasks[0].Report == "" {
		t.Fatal("source mutated")
	}
}
func TestFirstTurnRejectsOversizedContractBeforeInvocation(t *testing.T) {
	ctx := aicontext.WithPlanner(context.Background(), func(_ context.Context, s, p string) aicontext.Budget {
		return aicontext.Budget{Window: 20, Input: len(s) + len(p), Output: 1}
	})
	_, err := Execute(ctx, Task{}, func(context.Context, string, string) (string, error) {
		t.Fatal("oversized request sent")
		return "", nil
	}, nil, nil)
	if !errors.Is(err, aicontext.ErrExceeded) {
		t.Fatal(err)
	}
}
