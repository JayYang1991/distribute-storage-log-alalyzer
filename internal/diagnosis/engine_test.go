package diagnosis

import (
	"dist-log-analyzer/internal/config"
	"dist-log-analyzer/internal/console"
	"dist-log-analyzer/internal/logdata"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
	"strings"
	"testing"
	"time"
)

func fixture(t *testing.T) *model.DiagnosisJob {
	t.Helper()
	cfg := model.DiagnosisConfig{Agents: []model.DiagnosisAgent{{ID: "expert", Instructions: "inspect", Executor: "builtin"}}, Bindings: []model.DiagnosisBinding{{Component: "storage", AgentID: "expert"}}, SREAgentID: "expert"}
	j, err := NewJob("alice", "archive", "storage 写入持久化异常，磁盘写入超时", cfg)
	if err != nil {
		t.Fatal(err)
	}
	return j
}

func finding() model.DiagnosisFinding {
	return model.DiagnosisFinding{Summary: "缺少证据", Verdict: "insufficient", Unknowns: []string{"missing logs"}, Memory: "checked available evidence"}
}

func TestLeasesRejectStaleResultsAndPreserveMemory(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, err := Claim(j, "builtin", now)
	if err != nil || r == nil {
		t.Fatal(err)
	}
	if err := Checkpoint(j, r.ID, "builtin", "first observation", "searching", "line 1\n", 0, now); err != nil {
		t.Fatal(err)
	}
	if r.Output != "["+now.Format(console.TimeLayout)+"] line 1\n" {
		t.Fatalf("expected output 'line 1\\n', got %q", r.Output)
	}
	timeout := j.Config.GetAgentTimeout()
	Reap(j, now.Add(timeout+time.Minute))
	r2, err := Claim(j, "builtin", now.Add(timeout+time.Minute))
	if err != nil || r2 == nil {
		t.Fatal(err)
	}
	if Issue(j, r2.IssueID).Memory != "first observation" {
		t.Fatal("checkpoint lost")
	}
	if err := Complete(j, r.ID, "builtin", finding(), 1, now.Add(timeout+time.Minute)); err != ErrConflict {
		t.Fatalf("stale result: %v", err)
	}
	if err := Complete(j, r2.ID, "builtin", finding(), 0, now.Add(timeout+time.Minute)); err != ErrConflict {
		t.Fatalf("stale memory: %v", err)
	}
	if err := Complete(j, r2.ID, "builtin", finding(), 1, now.Add(timeout+time.Minute)); err != nil {
		t.Fatal(err)
	}
}

func TestVerificationBlocksSynthesisUntilReviewed(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	r, _ := Claim(j, "builtin", now)
	f := finding()
	f.Followups = []model.DiagnosisFollowup{{TargetIssueID: r.IssueID, Question: "confirm disk timing"}}
	if err := Complete(j, r.ID, "builtin", f, 0, now); err != nil {
		t.Fatal(err)
	}
	r2, _ := Claim(j, "builtin", now)
	if r2 == nil || Issue(j, r2.IssueID).Kind != "verification" {
		t.Fatal("synthesis bypassed pending verification")
	}
	if err := Complete(j, r2.ID, "builtin", finding(), 0, now); err != nil {
		t.Fatal(err)
	}
	r3, _ := Claim(j, "builtin", now)
	if r3 == nil || r3.IssueID != r.IssueID {
		t.Fatal("requester did not resume before synthesis")
	}
	if err := Complete(j, r3.ID, "builtin", finding(), 1, now); err != nil {
		t.Fatal(err)
	}
	sre, _ := Claim(j, "builtin", now)
	if sre == nil || Issue(j, sre.IssueID).Kind != "synthesis" {
		t.Fatal("synthesis did not become ready")
	}
	if err := Complete(j, sre.ID, "builtin", finding(), 0, now); err != nil {
		t.Fatal(err)
	}
	if err := Complete(j, sre.ID, "builtin", finding(), 0, now); err != nil {
		t.Fatal("identical completion was not idempotent", err)
	}
	changed := finding()
	changed.Summary = "changed"
	if err := Complete(j, sre.ID, "builtin", changed, 0, now); err != ErrConflict {
		t.Fatal("changed completion accepted", err)
	}
	if j.Issues[0].Status != "done" {
		t.Fatal("root not finalized")
	}
}

func TestRejectFabricatedEvidenceAndComponentRootCause(t *testing.T) {
	j := fixture(t)
	i := &j.Issues[1]
	f := finding()
	f.Observations = []model.DiagnosisClaim{{Statement: "disk error", EvidenceIDs: []string{"invented"}}}
	if ValidateFinding(j, i, f) == nil {
		t.Fatal("accepted fake evidence")
	}
	f = finding()
	f.RootCauseComponent = "storage"
	if ValidateFinding(j, i, f) == nil {
		t.Fatal("component assigned final root cause")
	}
}

func TestStoreReopenAndAtomicConflict(t *testing.T) {
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	j := fixture(t)
	if err = s.CreateDiagnosis(j); err != nil {
		t.Fatal(err)
	}
	if err = s.UpdateDiagnosis(j.ID, func(j *model.DiagnosisJob) error { j.Owner = "bad"; return ErrConflict }); err != ErrConflict {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	got, err := s.GetDiagnosis(j.ID)
	if err != nil || got.Owner != "alice" || len(got.Events) != 1 {
		t.Fatalf("recovery failed: %+v %v", got, err)
	}
}

func TestFallbackAndIdempotency(t *testing.T) {
	j := fixture(t)
	j.Config.Agents = append(j.Config.Agents, model.DiagnosisAgent{ID: "backup", Executor: "builtin", Instructions: "backup"})
	j.Config.Bindings[0].FallbackAgentID = "backup"
	r, _ := Claim(j, "builtin", time.Now())
	if err := Fail(j, r.ID, "builtin", "unavailable", time.Now()); err != nil {
		t.Fatal(err)
	}
	i := Issue(j, r.IssueID)
	if i.AgentID != "backup" || i.Status != "todo" {
		t.Fatal("configured fallback not selected")
	}
	cfg := config.DefaultConfig()
	cfg.DataDir = t.TempDir()
	s, err := store.NewStore(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	first, reused, err := s.CreateDiagnosisOnce(j, "request-1", "hash-1")
	if err != nil || reused {
		t.Fatal(err)
	}
	j2 := fixture(t)
	second, reused, err := s.CreateDiagnosisOnce(j2, "request-1", "hash-1")
	if err != nil || !reused || second.ID != first.ID {
		t.Fatal("idempotency retry created a new job")
	}
	if _, _, err = s.CreateDiagnosisOnce(j2, "request-1", "hash-2"); err != ErrConflict {
		t.Fatal("changed payload did not conflict")
	}
}

func TestSRESymptomDispatchAndSynthesis(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "sre-agent", Instructions: "SRE orchestrator", Executor: "builtin"},
			{ID: "storage-agent", Instructions: "storage expert", Executor: "builtin"},
			{ID: "network-agent", Instructions: "network expert", Executor: "builtin"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "storage", AgentID: "storage-agent"},
			{Component: "network", AgentID: "network-agent"},
		},
		SREAgentID: "sre-agent",
	}

	// 1. Symptom explicitly pointing to storage
	j1, err := NewJob("alice", "archive", "存储写入出现频繁超时 (storage node timeout)", cfg)
	if err != nil {
		t.Fatal(err)
	}
	if len(j1.Issues) != 3 { // root, component(storage), synthesis
		t.Fatalf("expected 3 issues, got %d", len(j1.Issues))
	}
	if j1.Issues[0].Kind != "root" || j1.Issues[0].AgentID != "sre-agent" {
		t.Fatalf("expected root SRE issue, got %+v", j1.Issues[0])
	}
	if j1.Issues[1].Kind != "component" || j1.Issues[1].Component != "storage" || j1.Issues[1].AgentID != "storage-agent" {
		t.Fatalf("expected dispatched storage issue, got %+v", j1.Issues[1])
	}
	if j1.Issues[2].Kind != "synthesis" || j1.Issues[2].AgentID != "sre-agent" {
		t.Fatalf("expected synthesis SRE issue, got %+v", j1.Issues[2])
	}

	// 2. Generic symptom mentioning multiple or general system failure -> dispatched to all bindings
	j2, err := NewJob("bob", "archive", "系统出现整体性能骤降和不可用故障", cfg)
	if err != nil {
		t.Fatal(err)
	}
	// root + 2 components (storage, network) + synthesis = 4
	if len(j2.Issues) != 4 {
		t.Fatalf("expected 4 issues for generic symptom, got %d", len(j2.Issues))
	}

	// 3. Empty symptom rejected
	if _, err := NewJob("bob", "archive", "   ", cfg); err == nil {
		t.Fatal("expected error for empty symptom")
	}
}

func TestClaimWithConcurrencyMultipleIssuesInSameJob(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "agent-remote", Instructions: "inspect", Executor: "remote", RuntimeIDs: []string{"rt-1"}},
			{ID: "sre-agent", Instructions: "orchestrate", Executor: "builtin"},
		},
		Bindings: []model.DiagnosisBinding{
			{Component: "storage", AgentID: "agent-remote"},
			{Component: "network", AgentID: "agent-remote"},
		},
		SREAgentID: "sre-agent",
	}
	now := time.Now()

	// 1. With maxConcurrency = 1, first claim succeeds, second returns ErrConflict
	j1, err := NewJob("alice", "archive", "整体系统故障，同时出现 storage 和 network 异常", cfg)
	if err != nil {
		t.Fatal(err)
	}
	r1, err := ClaimWithConcurrency(j1, "rt-1", now, 1)
	if err != nil || r1 == nil {
		t.Fatalf("expected r1 claimed, got err: %v", err)
	}
	claimed1 := Issue(j1, r1.IssueID)
	if claimed1 == nil || claimed1.StartedAt.IsZero() {
		t.Fatalf("expected claimed1.StartedAt to be recorded, got: %v", claimed1)
	}
	if !claimed1.StartedAt.Equal(now) {
		t.Fatalf("expected claimed1.StartedAt to equal %v, got %v", now, claimed1.StartedAt)
	}
	r2, err := ClaimWithConcurrency(j1, "rt-1", now, 1)
	if r2 != nil || err != ErrConflict {
		t.Fatalf("expected ErrConflict for second claim under concurrency=1, got r2: %v, err: %v", r2, err)
	}

	// 2. Now test with maxConcurrency = 2 on a fresh job
	j2, err := NewJob("alice", "archive", "整体系统故障，同时出现 storage 和 network 异常", cfg)
	if err != nil {
		t.Fatal(err)
	}
	c1, err := ClaimWithConcurrency(j2, "rt-1", now, 2)
	if err != nil || c1 == nil {
		t.Fatalf("expected c1 claimed, got err: %v", err)
	}
	c2, err := ClaimWithConcurrency(j2, "rt-1", now, 2)
	if err != nil || c2 == nil {
		t.Fatalf("expected c2 claimed concurrently, got err: %v", err)
	}
	if c1.IssueID == c2.IssueID {
		t.Fatalf("expected two different issues claimed, got same: %s", c1.IssueID)
	}
	// 3rd claim should hit capacity (activeInJob=2 >= maxConcurrency=2)
	c3, err := ClaimWithConcurrency(j2, "rt-1", now, 2)
	if c3 != nil || err != ErrConflict {
		t.Fatalf("expected ErrConflict when maxConcurrency=2 reached, got c3: %v, err: %v", c3, err)
	}
}

func TestFinalRootCauseRequiresMatchingCompletePlatformCoverage(t *testing.T) {
	j := fixture(t)
	var synthesis *model.DiagnosisIssue
	for n := range j.Issues {
		if j.Issues[n].Kind == "synthesis" {
			synthesis = &j.Issues[n]
		}
	}
	j.Evidence = []model.DiagnosisEvidence{{ID: "ev", File: "storage.log", FileVersion: "123-456", Verified: true, Content: "disk timeout"}}
	f := finding()
	f.Verdict = "partial"
	f.RootCauseComponent = "storage"
	f.Hypotheses = []model.DiagnosisClaim{{Statement: "disk is the cause", EvidenceIDs: []string{"ev"}}}
	if e := ValidateFinding(j, synthesis, f); e == nil || !strings.Contains(e.Error(), "complete platform") {
		t.Fatalf("missing coverage accepted: %v", e)
	}
	full := model.LogAnalysisRecord{File: "storage.log", SourceVersion: "123-456", Execution: "platform", Result: logdata.ScanResult{ScanComplete: true, MatchCountExact: true, ResultSetComplete: true}}
	j.LogAnalyses = []model.LogAnalysisRecord{full}
	if e := ValidateFinding(j, synthesis, f); e != nil {
		t.Fatal(e)
	}
	j.LogAnalyses[0].Result.Options.StartTime = "2026-10-26T00:00:00Z"
	if e := ValidateFinding(j, synthesis, f); e == nil {
		t.Fatal("narrow time window accepted as complete job coverage")
	}
	j.LogAnalyses[0] = full
	j.LogAnalyses[0].Execution = "native_client_reported"
	if e := ValidateFinding(j, synthesis, f); e == nil {
		t.Fatal("local self-report accepted as independent verification")
	}
	j.LogAnalyses[0] = full
	j.LogAnalyses[0].Result.UnparsedRecords = 1
	if e := ValidateFinding(j, synthesis, f); e == nil {
		t.Fatal("unparsed evidence accepted as exhaustive")
	}
	j.LogAnalyses[0] = full
	j.LogAnalyses[0].SourceVersion = "old-version"
	if e := ValidateFinding(j, synthesis, f); e == nil {
		t.Fatal("stale coverage accepted")
	}
	f.RootCauseComponent = ""
	if e := ValidateFinding(j, synthesis, f); e != nil {
		t.Fatal("partial hypotheses must remain allowed", e)
	}
}

func TestCheckpointConsoleChunksHaveReceiptTimes(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	run, err := Claim(j, "builtin", now)
	if err != nil || run == nil {
		t.Fatal(err)
	}
	if err = Checkpoint(j, run.ID, "builtin", "", "", "first", 0, now); err != nil {
		t.Fatal(err)
	}
	later := now.Add(time.Second)
	if err = Checkpoint(j, run.ID, "builtin", "", "", " continued\nsecond\n", 0, later); err != nil {
		t.Fatal(err)
	}
	want := "[" + now.Format(console.TimeLayout) + "] first continued\n[" + later.Format(console.TimeLayout) + "] second\n"
	if run.Output != want {
		t.Fatalf("fragmented output timestamps: %q", run.Output)
	}
}

func TestCheckpointTruncatedConsoleRetainsTimestamp(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	run, err := Claim(j, "builtin", now)
	if err != nil || run == nil {
		t.Fatal(err)
	}
	// Verify that output up to 250KB is preserved without truncation (expanding beyond former 128KB cap)
	for i := 0; i < 4; i++ {
		if err = Checkpoint(j, run.ID, "builtin", "", "", strings.Repeat("a", 60000), 0, now); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Contains(run.Output, "[earlier output truncated]") {
		t.Fatal("expected 240KB output to be fully preserved under 512KB cap without truncation")
	}

	// Now write additional chunks exceeding 512KB cap (total > 600KB)
	for i := 0; i < 7; i++ {
		if err = Checkpoint(j, run.ID, "builtin", "", "", strings.Repeat("x", 60000), 0, now); err != nil {
			t.Fatal(err)
		}
	}
	if len(run.Output) > 512*1024 || !strings.HasPrefix(run.Output, "["+now.Format(console.TimeLayout)+"] [earlier output truncated] ") {
		t.Fatal("truncated console lost timestamp or exceeded 512KB cap")
	}
}

func TestSanitizeInsufficientFindingAndValidate(t *testing.T) {
	j := fixture(t)
	issue := &j.Issues[1]
	now := time.Now()
	run, err := Claim(j, "builtin/0", now)
	if err != nil || run == nil {
		t.Fatalf("failed to claim run: %v", err)
	}

	// Finding has observation without evidence IDs and empty unknowns initially
	finding := model.DiagnosisFinding{
		Summary: "日志文件不存在且平台工具未搜到数据，证据不足",
		Verdict: "insufficient",
		Memory:  "已检索平台无匹配结果",
		Observations: []model.DiagnosisClaim{
			{Statement: "storage.log 未在 inputs 目录找到，search_logs 返回 0 结果"},
		},
		Hypotheses: []model.DiagnosisClaim{
			{Statement: "可能配置了不存在的日志文件名"},
		},
	}

	// 1. ValidateFinding should sanitize and accept without error
	if err := ValidateFinding(j, issue, finding); err != nil {
		t.Fatalf("ValidateFinding rejected insufficient finding with empty evidence: %v", err)
	}

	// 2. Complete should sanitize observations/hypotheses into unknowns and succeed
	if err := Complete(j, run.ID, "builtin/0", finding, issue.MemoryRevision, now); err != nil {
		t.Fatalf("Complete failed on sanitized insufficient finding: %v", err)
	}

	if issue.Result == nil {
		t.Fatal("expected issue.Result to be saved")
	}
	if len(issue.Result.Observations) != 0 {
		t.Fatalf("expected observations to be cleared, got: %v", issue.Result.Observations)
	}
	if len(issue.Result.Hypotheses) != 0 {
		t.Fatalf("expected hypotheses to be cleared, got: %v", issue.Result.Hypotheses)
	}
	if len(issue.Result.Unknowns) != 2 {
		t.Fatalf("expected 2 migrated unknowns, got: %v", issue.Result.Unknowns)
	}
}

func TestUseFallbackUnrecoverableMissingData(t *testing.T) {
	j := fixture(t)
	now := time.Now()
	run, err := Claim(j, "builtin/0", now)
	if err != nil || run == nil {
		t.Fatalf("failed to claim run: %v", err)
	}
	issue := Issue(j, run.IssueID)

	// Fail with unrecoverable missing log error
	err = Fail(j, run.ID, "builtin/0", "unrecoverable_missing_inputs: storage.log not found in archive", now)
	if err != nil {
		t.Fatalf("Fail returned error: %v", err)
	}

	// Issue should be blocked rather than advanced to fallback/todo
	if issue.Status != "blocked" || issue.Phase != "execution_failed" {
		t.Fatalf("expected issue to stay blocked on unrecoverable missing inputs, got status=%s phase=%s", issue.Status, issue.Phase)
	}
}

func TestValidateConfigOptionalSREAgentID(t *testing.T) {
	cfg := model.DiagnosisConfig{
		Agents: []model.DiagnosisAgent{
			{ID: "worker-1", Name: "Worker", Executor: "builtin", Instructions: "analyze logs"},
		},
	}
	if err := ValidateConfig(cfg); err != nil {
		t.Fatalf("expected empty SREAgentID to be valid, got: %v", err)
	}
	cfg.SREAgentID = "missing-sre"
	if err := ValidateConfig(cfg); err == nil {
		t.Fatal("expected unknown non-empty SREAgentID to be rejected")
	}
}
