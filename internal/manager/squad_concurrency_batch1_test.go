package manager

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/logdata"
	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/store"
)

func TestDiagnosisErrorMapsCapacityExceededTo429(t *testing.T) {
	rec := httptest.NewRecorder()
	diagnosisError(rec, &store.DiagnosisCapacityError{
		Reason:        "queue full",
		RetryAfterSec: 25,
		Running:       50,
		Queued:        150,
	})
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("expected HTTP 429, got %d", rec.Code)
	}
	if got := rec.Header().Get("Retry-After"); got != "25" {
		t.Fatalf("expected Retry-After=25, got %q", got)
	}

	// Generic wrapped sentinel still maps to 429 with default Retry-After.
	rec2 := httptest.NewRecorder()
	diagnosisError(rec2, fmt.Errorf("wrapped: %w", store.ErrDiagnosisCapacityExceeded))
	if rec2.Code != http.StatusTooManyRequests {
		t.Fatalf("expected HTTP 429 for wrapped sentinel, got %d", rec2.Code)
	}
	if got := rec2.Header().Get("Retry-After"); got != "15" {
		t.Fatalf("expected default Retry-After=15, got %q", got)
	}
}

func TestOrderJobsForClaimPrioritizesInFlightWithinTier(t *testing.T) {
	base := time.Now().UTC()
	jobs := []model.DiagnosisJob{
		{ID: "fresh-older", Owner: "a", Kind: "squad", Priority: 1, CreatedAt: base, Issues: []model.DiagnosisIssue{{ID: "r"}, {ID: "l"}}},
		{ID: "inflight-runs", Owner: "b", Kind: "squad", Priority: 1, CreatedAt: base.Add(5 * time.Second), Runs: []model.DiagnosisRun{{ID: "run-1"}}},
		{ID: "inflight-issues", Owner: "c", Kind: "squad", Priority: 1, CreatedAt: base.Add(6 * time.Second), Issues: []model.DiagnosisIssue{{ID: "r"}, {ID: "l"}, {ID: "m1"}}},
		{ID: "p0-fresh", Owner: "d", Kind: "squad", Priority: 10, CreatedAt: base.Add(10 * time.Second), Issues: []model.DiagnosisIssue{{ID: "r"}, {ID: "l"}}},
	}

	ordered := OrderJobsForClaim(jobs, nil)
	got := []string{ordered[0].ID, ordered[1].ID, ordered[2].ID, ordered[3].ID}
	want := []string{"p0-fresh", "inflight-runs", "inflight-issues", "fresh-older"}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("pos %d: want %s, got %s (full=%v)", i, want[i], got[i], got)
		}
	}
}

func TestQueuedDiagnosisPromotionAndNoJobTimeoutWhileQueued(t *testing.T) {
	s, _ := diagnosisServer(t)
	if err := s.store.SaveUser(&model.User{Username: "admin", Role: "admin", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{
		SREAgentID:           "leader",
		GlobalMaxRunningJobs: 1,
		GlobalMaxQueuedJobs:  5,
		JobTimeoutHours:      1,
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin", MaxConcurrentRuns: 4},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader"}},
		},
	}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}

	j1, err := diagnosis.NewSquadJobWithArchive("admin", "j1", "first", "sq1", "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	j2, err := diagnosis.NewSquadJobWithArchive("admin", "j2", "second", "sq1", "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	j2.CreatedAt = time.Now().UTC().Add(-2 * time.Hour) // older than JobTimeoutHours

	if _, _, err := s.store.CreateDiagnosisOnce(j1, "k1", "fp1"); err != nil {
		t.Fatal(err)
	}
	created2, _, err := s.store.CreateDiagnosisOnce(j2, "k2", "fp2")
	if err != nil {
		t.Fatal(err)
	}
	if created2.Issues[0].Status != "queued" {
		t.Fatalf("expected j2 to be queued, got %s", created2.Issues[0].Status)
	}

	// MaintainSquad must NOT time out a queued job even if CreatedAt is older than JobTimeout.
	if changed := diagnosis.MaintainSquadQueues(created2, time.Now().UTC(), func(model.DiagnosisAgent) string { return "" }); changed {
		t.Fatalf("expected queued job not to be modified by MaintainSquadQueues")
	}
	if created2.Issues[0].Status != "queued" {
		t.Fatalf("expected queued job status preserved, got %s", created2.Issues[0].Status)
	}

	// Finish j1 so j2 can be promoted on next claim.
	if err := s.store.UpdateDiagnosis(j1.ID, func(job *model.DiagnosisJob) error {
		job.Issues[0].Status = "done"
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	task, err := s.claimDiagnosis("builtin/0")
	if err != nil {
		t.Fatal(err)
	}
	if task == nil || task.JobID != j2.ID {
		t.Fatalf("expected promoted j2 to be claimed, got %+v", task)
	}
	reloaded, err := s.store.GetDiagnosis(j2.ID)
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.StartedAt.IsZero() {
		t.Fatalf("expected promoted j2 to have StartedAt set")
	}
	if changed := diagnosis.MaintainSquadQueues(reloaded, reloaded.StartedAt.Add(10*time.Minute), func(model.DiagnosisAgent) string { return "" }); changed && reloaded.Issues[0].Status == "failed" {
		t.Fatalf("promoted job should anchor JobTimeout on StartedAt, not CreatedAt; got error=%s", reloaded.Issues[0].Error)
	}
}

func TestMaintainSquadEnforcesFiniteThrottleWaitTimeout(t *testing.T) {
	now := time.Now().UTC()
	cfg := model.DiagnosisConfig{
		SREAgentID:             "leader",
		ThrottleWaitTimeoutSec: 60,
		QueueTimeoutSec:        600,
		Agents: []model.DiagnosisAgent{
			{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin", MaxConcurrentRuns: 1},
		},
		Squads: []model.AgentSquad{
			{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader"}},
		},
	}
	j, err := diagnosis.NewSquadJobWithArchive("admin", "throttle", "test", "sq1", "", cfg)
	if err != nil {
		t.Fatal(err)
	}
	j.StartedAt = now
	j.Issues[1].QueuedAt = now.Add(-65 * time.Second)

	// Simulate global agent busy so IsAgentGloballyBusy triggers throttle branch.
	changed := diagnosis.MaintainSquadQueuesWithGlobalUsage(j, now, func(model.DiagnosisAgent) string { return "" }, map[string]int{"leader": 1})
	if !changed {
		t.Fatalf("expected MaintainSquadQueuesWithGlobalUsage to block timed-out throttled issue")
	}
	if j.Issues[0].Status != "blocked" {
		t.Fatalf("expected root blocked after throttle timeout, got %s (%s)", j.Issues[0].Status, j.Issues[0].Error)
	}
}

type blockingReader struct {
	data    []byte
	offset  int
	started chan struct{}
	release <-chan struct{}
	once    sync.Once
}

func (r *blockingReader) Read(p []byte) (int, error) {
	r.once.Do(func() {
		if r.started != nil {
			close(r.started)
		}
		if r.release != nil {
			<-r.release
		}
	})
	if r.offset >= len(r.data) {
		return 0, io.EOF
	}
	n := copy(p, r.data[r.offset:])
	r.offset += n
	return n, nil
}

func TestSaveAnalysisDatasetParallelDistinctPathsAndStreamingHash(t *testing.T) {
	s, _ := diagnosisServer(t)
	if err := os.MkdirAll(s.logAnalysisDir(), 0700); err != nil {
		t.Fatal(err)
	}
	payload1 := []byte("dataset-one-content\n")
	payload2 := []byte("dataset-two-content\n")
	sum1 := sha256.Sum256(payload1)
	sum2 := sha256.Sum256(payload2)

	key1 := strings.Repeat("a", 64)
	key2 := strings.Repeat("b", 64)
	keyBad := strings.Repeat("c", 64)
	started1 := make(chan struct{})
	release1 := make(chan struct{})
	done1 := make(chan error, 1)
	done2 := make(chan error, 1)

	go func() {
		done1 <- s.saveAnalysisDataset(context.Background(), key1, &blockingReader{
			data:    payload1,
			started: started1,
			release: release1,
		}, logdata.ScanResult{
			ResultBytes:  int64(len(payload1)),
			ResultSHA256: hex.EncodeToString(sum1[:]),
		})
	}()
	select {
	case <-started1:
	case err := <-done1:
		t.Fatalf("key1 returned early before reading: %v", err)
	case <-time.After(2 * time.Second):
		close(release1)
		t.Fatal("timed out waiting for key1 reader to start")
	}

	// Second distinct key must complete immediately without blocking on key1.
	go func() {
		done2 <- s.saveAnalysisDataset(context.Background(), key2, bytes.NewReader(payload2), logdata.ScanResult{
			ResultBytes:  int64(len(payload2)),
			ResultSHA256: hex.EncodeToString(sum2[:]),
		})
	}()

	select {
	case err := <-done2:
		if err != nil {
			close(release1)
			t.Fatalf("key2 failed: %v", err)
		}
	case <-time.After(2 * time.Second):
		close(release1)
		t.Fatal("key2 was blocked by global lock while key1 was in progress")
	}

	close(release1)
	if err := <-done1; err != nil {
		t.Fatalf("key1 failed: %v", err)
	}

	// Bad hash must still be rejected by streaming SHA-256 verification.
	err := s.saveAnalysisDataset(context.Background(), keyBad, bytes.NewReader(payload2), logdata.ScanResult{
		ResultBytes:  int64(len(payload2)),
		ResultSHA256: "deadbeef",
	})
	if err == nil || errors.Is(err, os.ErrNotExist) {
		t.Fatalf("expected hash mismatch error, got %v", err)
	}
}

func TestMatAndArtifactJobIndexLookup(t *testing.T) {
	s, _ := diagnosisServer(t)
	now := time.Now().UTC()
	job := &model.DiagnosisJob{
		ID:        "job-idx-1",
		Owner:     "admin",
		CreatedAt: now,
		Issues:    []model.DiagnosisIssue{{ID: "root", Kind: "root", Status: "in_progress"}},
		Materializations: map[string]*model.MaterializationRecord{
			"mat-1": {Status: "available"},
		},
		Artifacts: []model.AnalysisArtifact{
			{ID: "art-1", Status: "prepared"},
		},
	}
	if err := s.store.CreateDiagnosis(job); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	foundMat, err := s.findJobForMaterialization(req, "mat-1")
	if err != nil || foundMat.ID != job.ID {
		t.Fatalf("expected job-idx-1 for mat-1, got %+v err=%v", foundMat, err)
	}
	if v, ok := s.matJobIndex.Load("mat-1"); !ok || v != job.ID {
		t.Fatalf("expected matJobIndex populated with %s, got %v", job.ID, v)
	}

	foundArt, err := s.findJobForArtifact(req, "art-1")
	if err != nil || foundArt.ID != job.ID {
		t.Fatalf("expected job-idx-1 for art-1, got %+v err=%v", foundArt, err)
	}
	if v, ok := s.artifactJobIndex.Load("art-1"); !ok || v != job.ID {
		t.Fatalf("expected artifactJobIndex populated with %s, got %v", job.ID, v)
	}
}
