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

func TestInferenceBudgetFailureCannotRedispatchToFallback(t *testing.T) {
	j := fixture(t)
	r, err := Claim(j, "builtin", time.Now())
	if err != nil || r == nil {
		t.Fatal(err)
	}
	before := Issue(j, r.IssueID).AgentID
	if err := Fail(j, r.ID, r.RuntimeID, model.ErrInferenceBudget.Error(), time.Now()); err != nil {
		t.Fatal(err)
	}
	stage := Issue(j, r.IssueID)
	if stage.AgentID != before || stage.Status != "blocked" || stage.Phase != "inference_budget_exhausted" {
		t.Fatal(stage)
	}
}

func TestRuntimeUnavailableForConfigReportsRealReasonBeforeBudgetVersion(t *testing.T) {
	now := time.Now()
	cfg := model.DiagnosisConfig{InferenceBudget: &model.InferenceBudgetPolicy{MaxCalls: 1}}
	agent := model.DiagnosisAgent{ID: "agent", Executor: "remote", RuntimeIDs: []string{"runtime"}}

	// Offline runtime should report "运行环境离线", NOT "任务预算要求客户端协议 v3".
	offline := model.DiagnosisRuntime{
		ID:       "runtime",
		Approved: true,
		LastSeen: now.Add(-2 * time.Minute),
		Agents:   []model.DiagnosisCapability{{ID: "exec", Available: true, ContextProtocolVersion: 3}},
	}
	if reason := RuntimeUnavailableForConfig(cfg, agent, []model.DiagnosisRuntime{offline}, now); reason != "运行环境离线" {
		t.Fatalf("expected offline reason without v3 prefix, got %q", reason)
	}

	// Unapproved runtime should report "运行环境未批准或已停用", NOT "v3".
	unapproved := model.DiagnosisRuntime{
		ID:       "runtime",
		Approved: false,
		LastSeen: now,
		Agents:   []model.DiagnosisCapability{{ID: "exec", Available: true, ContextProtocolVersion: 2}},
	}
	if reason := RuntimeUnavailableForConfig(cfg, agent, []model.DiagnosisRuntime{unapproved}, now); reason != "运行环境未批准或已停用" {
		t.Fatalf("expected unapproved reason without v3 prefix, got %q", reason)
	}

	// Online + approved runtime with old protocol version MUST still report v3 upgrade requirement.
	oldOnline := model.DiagnosisRuntime{
		ID:       "runtime",
		Approved: true,
		LastSeen: now,
		Agents:   []model.DiagnosisCapability{{ID: "exec", Available: true, ContextProtocolVersion: 2}},
	}
	if reason := RuntimeUnavailableForConfig(cfg, agent, []model.DiagnosisRuntime{oldOnline}, now); !strings.Contains(reason, "v3") {
		t.Fatalf("expected v3 upgrade reason for online old client, got %q", reason)
	}
}

func TestEffectiveUnavailableQueueTimeout(t *testing.T) {
	base := 10 * time.Minute
	if got := effectiveUnavailableQueueTimeout(base, ""); got != base {
		t.Fatalf("available runtime should keep base timeout %v, got %v", base, got)
	}
	if got := effectiveUnavailableQueueTimeout(base, "运行环境离线"); got != 120*time.Second {
		t.Fatalf("transient offline should use 120s grace window, got %v", got)
	}
	if got := effectiveUnavailableQueueTimeout(45*time.Second, "运行环境离线"); got != 45*time.Second {
		t.Fatalf("shorter base timeout should not be extended, got %v", got)
	}
	if got := effectiveUnavailableQueueTimeout(base, "运行环境未批准或已停用"); got != 30*time.Second {
		t.Fatalf("unapproved runtime should fast-fail in 30s, got %v", got)
	}
	if got := effectiveUnavailableQueueTimeout(base, "任务预算要求客户端协议 v3；请升级已授权执行器：指定执行器未注册或不可用"); got != 30*time.Second {
		t.Fatalf("protocol mismatch should fast-fail in 30s, got %v", got)
	}
}
