package diagnosis

import (
	"dist-log-analyzer/internal/model"
	"strings"
	"testing"
	"time"
)

func TestBudgetRequiresCompatibleRuntime(t *testing.T) {
	rt := model.DiagnosisRuntime{ID: "runtime", Approved: true, LastSeen: time.Now(), Agents: []model.DiagnosisCapability{{ID: "old", Available: true, ContextProtocolVersion: 2}, {ID: "new", Available: true, ContextProtocolVersion: 3}}}
	if RuntimeSupportsBudget(rt, "") || RuntimeSupportsBudget(rt, "old") || !RuntimeSupportsBudget(rt, "new") {
		t.Fatal("mixed runtime negotiation unsafe")
	}
	cfg := model.DiagnosisConfig{InferenceBudget: &model.InferenceBudgetPolicy{MaxCalls: 1}}
	a := model.DiagnosisAgent{ID: "agent", Executor: "remote", RuntimeIDs: []string{"runtime"}}
	if reason := RuntimeUnavailableForConfig(cfg, a, []model.DiagnosisRuntime{rt}, time.Now()); !strings.Contains(reason, "v3") {
		t.Fatal(reason)
	}
	a.ExecutorID = "new"
	if reason := RuntimeUnavailableForConfig(cfg, a, []model.DiagnosisRuntime{rt}, time.Now()); reason != "" {
		t.Fatal(reason)
	}
}
