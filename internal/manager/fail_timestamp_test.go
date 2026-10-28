package manager

import (
	"regexp"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

// TestDiagnosis_FailOutputIncludesTimestamp safeguards that when a runtime reports a task failure,
// the appended [ERROR] line in the run's output contains a valid ISO-8601 timestamp.
func TestDiagnosis_FailOutputIncludesTimestamp(t *testing.T) {
	s, _ := diagnosisServer(t)
	rt := seedLegacyRuntime(t, s, "client-node")
	rt.Runtime.Approved = true
	if err := s.store.SaveDiagnosisRuntime(rt.Runtime); err != nil {
		t.Fatalf("failed to update runtime approved: %v", err)
	}

	jobID := "job-timestamp-test"
	runID := "run-timestamp-test"
	now := time.Now().UTC()
	job := &model.DiagnosisJob{
		ID:        jobID,
		ArchiveID: "archive",
		Owner:     "admin",
		Symptom:   "test symptom",
		CreatedAt: now,
		Issues: []model.DiagnosisIssue{{
			ID:        "issue-1",
			Kind:      "root",
			Status:    "in_progress",
			Phase:     "analyzing",
			AgentID:   "expert",
		}},
		Runs: []model.DiagnosisRun{{
			ID:         runID,
			IssueID:    "issue-1",
			RuntimeID:  rt.Runtime.ID,
			Status:     "running",
			StartedAt:  now,
			LeaseUntil: now.Add(3 * time.Minute),
			Deadline:   now.Add(2 * time.Hour),
			Output:     "[2026-10-28T10:00:00.000+08:00] [EXECUTOR OUTPUT START]\n",
		}},
	}
	if err := s.store.CreateDiagnosis(job); err != nil {
		t.Fatalf("failed to create job: %v", err)
	}

	failPayload := map[string]interface{}{
		"job_id": jobID,
		"run_id": runID,
		"error":  "执行失败: context deadline exceeded",
	}

	w := diagnosisRequest(s, "POST", "client/fail", rt.Token, failPayload)
	if w.Code != 200 {
		t.Fatalf("expected HTTP 200, got %d: %s", w.Code, w.Body.String())
	}

	updated, err := s.store.GetDiagnosis(jobID)
	if err != nil {
		t.Fatalf("failed to retrieve updated job: %v", err)
	}
	if len(updated.Runs) == 0 {
		t.Fatal("expected at least 1 run in job")
	}

	runOutput := updated.Runs[0].Output
	// Expected format: [2026-10-28T...Z...] [ERROR] 执行失败: context deadline exceeded
	pattern := regexp.MustCompile(`\[\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}\.\d{3}[^\]]*\] \[ERROR\] 执行失败: context deadline exceeded`)
	if !pattern.MatchString(runOutput) {
		t.Fatalf("expected run output to contain timestamped [ERROR] line matching regex, got:\n%s", runOutput)
	}
}
