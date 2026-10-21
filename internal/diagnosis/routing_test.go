package diagnosis

import (
	"dist-log-analyzer/internal/config"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func routingFixture(t *testing.T) *model.DiagnosisJob {
	j := fixture(t)
	j.Config.QueueTimeoutSec = 30
	j.Config.Agents[0].Executor = "remote"
	j.Config.Agents[0].RuntimeIDs = []string{"primary-runtime"}
	j.Config.Agents = append(j.Config.Agents,
		model.DiagnosisAgent{ID: "backup", Executor: "remote", RuntimeIDs: []string{"backup-runtime"}, Instructions: "backup"},
		model.DiagnosisAgent{ID: "general", Executor: "builtin", Instructions: "general"},
		model.DiagnosisAgent{ID: "sre", Executor: "builtin", Instructions: "SRE"})
	j.Config.Bindings[0].FallbackAgentID = "backup"
	j.Config.GeneralAgentID = "general"
	j.Config.SREAgentID = "sre"
	j.Issues[2].AgentID = "sre"
	return j
}

func unavailable(model.DiagnosisAgent) string { return "运行环境离线" }

func TestQueueFallbackIsBoundedAndDoesNotBounce(t *testing.T) {
	j := routingFixture(t)
	now := j.Issues[1].QueuedAt
	if MaintainQueues(j, now.Add(29*time.Second), unavailable) {
		t.Fatal("queue expired early")
	}
	MaintainQueues(j, now.Add(30*time.Second), unavailable)
	if j.Issues[1].AgentID != "backup" {
		t.Fatal("backup not selected", j.Issues[1])
	}
	count := len(j.Events)
	if MaintainQueues(j, now.Add(31*time.Second), unavailable) || len(j.Events) != count {
		t.Fatal("polling churned durable state")
	}
	MaintainQueues(j, now.Add(60*time.Second), unavailable)
	if j.Issues[1].AgentID != "general" {
		t.Fatal("general not selected", j.Issues[1])
	}
	r, err := Claim(j, "builtin", now.Add(60*time.Second))
	if err != nil || r == nil || r.IssueID != j.Issues[1].ID {
		t.Fatal("general could not execute", err)
	}
	if err = Complete(j, r.ID, "builtin", finding(), 0, now.Add(60*time.Second)); err != nil {
		t.Fatal(err)
	}
	if j.Issues[1].Unverified || len(j.Problems) < 4 {
		t.Fatal("successful fallback lost routing problems or became a gap")
	}
}

func TestExhaustedQueueReleasesSREWithMandatoryGaps(t *testing.T) {
	j := routingFixture(t)
	j.Config.GeneralAgentID = ""
	now := j.Issues[1].QueuedAt
	MaintainQueues(j, now.Add(30*time.Second), unavailable)
	MaintainQueues(j, now.Add(60*time.Second), unavailable)
	if !j.Issues[1].Unverified || j.Issues[1].Result.Verdict != "insufficient" {
		t.Fatal("queue exhaustion was not reported")
	}
	r, err := Claim(j, "builtin", now.Add(60*time.Second))
	if err != nil || r == nil || Issue(j, r.IssueID).Kind != "synthesis" {
		t.Fatal("SRE remained stuck", err)
	}
	task := MakeTask(j, *r)
	if len(task.Problems) == 0 || !task.Reports[0].Unverified {
		t.Fatal("SRE did not receive problems and gaps")
	}
	j.Evidence = append(j.Evidence, model.DiagnosisEvidence{ID: "ev-real"})
	f := finding()
	f.Verdict = "supported"
	f.RootCauseComponent = "storage"
	f.Summary = "假设根因已确定"
	f.Hypotheses = []model.DiagnosisClaim{{Statement: "observed", EvidenceIDs: []string{"ev-real"}}}
	if err = Complete(j, r.ID, "builtin", f, 0, now.Add(60*time.Second)); err != nil {
		t.Fatal(err)
	}
	result := Issue(j, r.IssueID).Result
	if result.Verdict != "insufficient" || result.RootCauseComponent != "" || len(result.Unknowns) < 2 || len(result.SchedulingProblems) == 0 || strings.Contains(result.Summary, "已确定") {
		t.Fatal("model erased platform verification gaps", result)
	}
	if j.Issues[0].Status != "done" || !j.Issues[1].Unverified {
		t.Fatal("degraded completion not preserved")
	}
}

func TestUnmatchedVerificationBecomesReportedGap(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, _ := Claim(j, "builtin", now)
	f := finding()
	f.Followups = []model.DiagnosisFollowup{{TargetComponent: "network-outside-workflow", Question: "检查丢包"}}
	if err := Complete(j, r.ID, "builtin", f, 0, now); err != nil {
		t.Fatal(err)
	}
	child := j.Issues[len(j.Issues)-1]
	if child.Kind != "verification" || !child.Unverified || child.Stage != nil || child.AgentID != "" || child.Result.Verdict != "insufficient" {
		t.Fatal("unmatched verification escaped authorized scope", child)
	}
	resumed, _ := Claim(j, "builtin", now)
	if resumed == nil || resumed.IssueID != r.IssueID {
		t.Fatal("unmatched verification did not return to requester")
	}
	if err := Complete(j, resumed.ID, "builtin", finding(), Issue(j, resumed.IssueID).MemoryRevision, now); err != nil {
		t.Fatal(err)
	}
	sre, _ := Claim(j, "builtin", now)
	if sre == nil || Issue(j, sre.IssueID).Kind != "synthesis" {
		t.Fatal("unmatched request stalled SRE")
	}
}

func TestExecutionFailuresEscalateToGeneralThenReleaseSRE(t *testing.T) {
	j := routingFixture(t)
	now := time.Now()
	for _, runtime := range []string{"primary-runtime", "backup-runtime", "builtin"} {
		r, err := Claim(j, runtime, now)
		if err != nil || r == nil || r.IssueID != j.Issues[1].ID {
			t.Fatal("cannot claim route", runtime, err)
		}
		if err = Fail(j, r.ID, runtime, "executor failed", now); err != nil {
			t.Fatal(err)
		}
	}
	MaintainQueues(j, now, unavailable)
	if !j.Issues[1].Unverified || j.Issues[1].Attempts != 3 {
		t.Fatal("failure fallback was not bounded", j.Issues[1])
	}
	sre, _ := Claim(j, "builtin", now)
	if sre == nil || Issue(j, sre.IssueID).Kind != "synthesis" {
		t.Fatal("SRE still blocked by failed component")
	}
}

func TestMissingBindingUsesOnlyExplicitGeneralAuthorization(t *testing.T) {
	for _, general := range []string{"", "expert"} {
		cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "expert", Executor: "builtin", Instructions: "inspect"}}, SREAgentID: "expert", GeneralAgentID: general}
		j, err := NewJob("owner", "archive", model.AIWorkflowDefinition{Name: "flow", Stages: []model.AIWorkflowStage{{Name: "persist", ComponentName: "storage", FilePattern: "storage*.log"}}}, cfg)
		if err != nil {
			t.Fatal(err)
		}
		if j.Issues[1].Unverified != (general == "") || len(j.Problems) == 0 || j.Issues[1].Stage.FilePattern != "storage*.log" {
			t.Fatal("missing binding fallback/scope incorrect", j.Issues[1])
		}
	}
}

func TestSREQueueFailureIsTerminalAndDependenciesDoNotSpendQueueBudget(t *testing.T) {
	j := fixture(t)
	j.Config.QueueTimeoutSec = 30
	now := j.CreatedAt
	MaintainQueues(j, now.Add(10*time.Second), unavailable)
	if !j.Issues[2].QueuedAt.IsZero() {
		t.Fatal("waiting dependency started SRE queue clock")
	}
	j.Issues[1].Status = "in_review"
	MaintainQueues(j, now.Add(time.Hour), unavailable)
	if j.Issues[0].Status != "in_progress" || !j.Issues[2].QueuedAt.Equal(now.Add(time.Hour)) {
		t.Fatal("SRE immediately expired after dependency completion")
	}
	MaintainQueues(j, now.Add(time.Hour+30*time.Second), unavailable)
	if j.Issues[0].Status != "failed" || j.Issues[2].Result.Verdict != "insufficient" || len(j.Problems) == 0 {
		t.Fatal("unavailable SRE waited forever")
	}
}

func TestSREVerificationBudgetCreatesGapRatherThanWaitingAgain(t *testing.T) {
	j := fixture(t)
	j.Issues[1].Status = "in_review"
	now := time.Now()
	j.Issues[2].Attempts = 2
	r, _ := Claim(j, "builtin", now)
	f := finding()
	f.Followups = []model.DiagnosisFollowup{{TargetIssueID: j.Issues[1].ID, Question: "verify once more"}}
	if err := Complete(j, r.ID, "builtin", f, 0, now); err != nil {
		t.Fatal(err)
	}
	if j.Issues[0].Status != "done" || !j.Issues[len(j.Issues)-1].Unverified || Issue(j, r.IssueID).Result.Verdict != "insufficient" {
		t.Fatal("SRE exceeded verification round budget")
	}
}

func TestRoutingConfigurationAndRuntimeDiagnostics(t *testing.T) {
	j := fixture(t)
	j.Config.GeneralAgentID = "unknown"
	if ValidateConfig(j.Config) == nil {
		t.Fatal("unconfigured fallback accepted")
	}
	j.Config.GeneralAgentID = ""
	j.Config.QueueTimeoutSec = 1
	if ValidateConfig(j.Config) == nil {
		t.Fatal("unbounded/invalid queue policy accepted")
	}
	now := time.Now()
	a := model.DiagnosisAgent{ID: "expert", Executor: "remote", RuntimeIDs: []string{"rt"}, ExecutorID: "native"}
	rt := model.DiagnosisRuntime{ID: "rt", Approved: true, LastSeen: now}
	if !strings.Contains(RuntimeUnavailable(a, []model.DiagnosisRuntime{rt}, now), "执行器") {
		t.Fatal("missing capability not diagnosed")
	}
	rt.Agents = []model.DiagnosisCapability{{ID: "native", Available: true}}
	if RuntimeUnavailable(a, []model.DiagnosisRuntime{rt}, now) != "" {
		t.Fatal("ready runtime diagnosed unavailable")
	}
	rt.LastSeen = now.Add(-2 * time.Minute)
	if !strings.Contains(RuntimeUnavailable(a, []model.DiagnosisRuntime{rt}, now), "离线") {
		t.Fatal("offline runtime not diagnosed")
	}
}

func TestVerificationIssueBudgetIsReportedWithoutBlockingSRE(t *testing.T) {
	j := fixture(t)
	j.Issues[1].Status = "in_review"
	for len(j.Issues) < 64 {
		j.Issues = append(j.Issues, model.DiagnosisIssue{ID: ID("issue-"), Kind: "verification", Status: "in_review"})
	}
	now := time.Now()
	r, _ := Claim(j, "builtin", now)
	f := finding()
	f.Followups = []model.DiagnosisFollowup{{TargetIssueID: j.Issues[1].ID, Question: "need more validation"}}
	if err := Complete(j, r.ID, "builtin", f, 0, now); err != nil {
		t.Fatal(err)
	}
	result := Issue(j, r.IssueID).Result
	if len(j.Issues) != 64 || j.Issues[0].Status != "done" || result.Verdict != "insufficient" || len(result.SchedulingProblems) == 0 {
		t.Fatal("issue budget caused indefinite wait or hidden validation gap")
	}
}

func TestRoutingDeadlineAndTriedCandidatesSurviveStoreRestart(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	st, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	j := routingFixture(t)
	now := j.Issues[1].QueuedAt
	MaintainQueues(j, now.Add(30*time.Second), unavailable)
	if err = st.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	if err = st.Close(); err != nil {
		t.Fatal(err)
	}
	st, err = store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	loaded, err := st.GetDiagnosis(j.ID)
	if err != nil || !loaded.Issues[1].QueuedAt.Equal(now.Add(30*time.Second)) || !containsString(loaded.Issues[1].RoutingTried, "expert") {
		t.Fatal("routing checkpoint lost", err)
	}
	MaintainQueues(loaded, now.Add(60*time.Second), unavailable)
	if loaded.Issues[1].AgentID != "general" {
		t.Fatal("restart reset queue or returned to failed primary")
	}
}

func TestIssueBudgetGapSurvivesIssueSliceGrowth(t *testing.T) {
	j := fixture(t)
	j.Issues[1].Status = "in_review"
	for len(j.Issues) < 63 {
		j.Issues = append(j.Issues, model.DiagnosisIssue{ID: ID("issue-"), Kind: "verification", Status: "in_review"})
	}
	// Force the first followup to reallocate the slice before the next hits
	// the budget; source mutations must target the live issue, not an old copy.
	exact := make([]model.DiagnosisIssue, len(j.Issues))
	copy(exact, j.Issues)
	j.Issues = exact
	now := time.Now()
	r, _ := Claim(j, "builtin", now)
	f := finding()
	f.Followups = []model.DiagnosisFollowup{{TargetIssueID: j.Issues[1].ID, Question: "first"}, {TargetIssueID: j.Issues[1].ID, Question: "second"}}
	if err := Complete(j, r.ID, "builtin", f, 0, now); err != nil {
		t.Fatal(err)
	}
	if !Issue(j, r.IssueID).Unverified || len(j.Problems) == 0 {
		t.Fatal("source verification gap was lost after append")
	}
}
