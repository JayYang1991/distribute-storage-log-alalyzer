package manager

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestModelProxyAtomicLeaseAndFirstChunkRaceFree(t *testing.T) {
	req := &modelProxyRequest{}
	var wg sync.WaitGroup
	base := time.Now()
	for i := 0; i < 32; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			ts := base.Add(time.Duration(idx) * time.Millisecond)
			req.markFirstChunk(ts)
			req.setLeaseUntil(ts.Add(modelProxyLeaseDuration))
			_ = req.getFirstChunkAt()
			_ = req.getLeaseUntil()
		}(i)
	}
	wg.Wait()
	if req.getFirstChunkAt().IsZero() || req.getLeaseUntil().IsZero() {
		t.Fatalf("expected atomic firstChunkAt and leaseUntil populated")
	}
}

func TestHandleSquadTasksETag304AndPagination(t *testing.T) {
	s, _ := diagnosisServer(t)
	admin := &model.User{Username: "admin", Role: "admin", Status: "active"}
	if err := s.store.SaveUser(admin); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{
		SREAgentID: "leader",
		Agents:     []model.DiagnosisAgent{{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin"}},
		Squads:     []model.AgentSquad{{ID: "sq1", Name: "Squad", LeaderAgentID: "leader", MemberIDs: []string{"leader"}}},
	}
	var firstJobID string
	for i := 0; i < 4; i++ {
		j, err := diagnosis.NewSquadJobWithArchive("admin", fmt.Sprintf("sq-job-%d", i), fmt.Sprintf("title-%d", i), "sq1", "", cfg)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			firstJobID = j.ID
		}
		if err := s.store.CreateDiagnosis(j); err != nil {
			t.Fatal(err)
		}
	}

	// First request returns 200 with ETag.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "/api/diagnosis/squad-tasks", nil)
	s.handleSquadTasks(rec, req, []string{"squad-tasks"}, admin)
	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatalf("expected ETag header")
	}

	// Conditional request with matching ETag returns 304.
	rec304 := httptest.NewRecorder()
	req304 := httptest.NewRequest(http.MethodGet, "/api/diagnosis/squad-tasks", nil)
	req304.Header.Set("If-None-Match", etag)
	s.handleSquadTasks(rec304, req304, []string{"squad-tasks"}, admin)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified, got %d", rec304.Code)
	}

	// Pagination limit/offset slices cleanly.
	recPage := httptest.NewRecorder()
	reqPage := httptest.NewRequest(http.MethodGet, "/api/diagnosis/squad-tasks?offset=1&limit=2", nil)
	s.handleSquadTasks(recPage, reqPage, []string{"squad-tasks"}, admin)
	if recPage.Code != http.StatusOK {
		t.Fatalf("expected 200 for paged query, got %d", recPage.Code)
	}
	var items []map[string]interface{}
	if err := json.Unmarshal(recPage.Body.Bytes(), &items); err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 {
		t.Fatalf("expected 2 paged items, got %d", len(items))
	}

	// After a write advances TxID, stale ETag returns fresh 200.
	if err := s.store.UpdateDiagnosis(firstJobID, func(j *model.DiagnosisJob) error {
		j.TaskDescription = "updated"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	recFresh := httptest.NewRecorder()
	reqFresh := httptest.NewRequest(http.MethodGet, "/api/diagnosis/squad-tasks", nil)
	reqFresh.Header.Set("If-None-Match", etag)
	s.handleSquadTasks(recFresh, reqFresh, []string{"squad-tasks"}, admin)
	if recFresh.Code != http.StatusOK {
		t.Fatalf("expected fresh 200 after write, got %d", recFresh.Code)
	}
}

func TestLogKBSingleflightAndTEIEmbedCache(t *testing.T) {
	// Verify concurrent cold loads via singleflight return identical parsed cards.
	tmpDir := t.TempDir()
	jsonlPath := filepath.Join(tmpDir, "cards.jsonl")
	if err := os.WriteFile(jsonlPath, []byte(`{"card_id":"c1","module":"osd","log":{"raw_format":"timeout waiting for pg"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cards, err := loadParsedLogKBBundle(jsonlPath)
			if err != nil {
				errCh <- err
				return
			}
			if len(cards) != 1 || cards[0].raw.CardID != "c1" {
				errCh <- fmt.Errorf("unexpected cards: %+v", cards)
			}
		}()
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}

	// Verify vector normalization produces unit-length fast cosine similarity.
	v1 := normalizeVectorFloat32([]float32{3, 4})
	if sim := cosineSimFloat32(v1, v1); sim < 0.999 || sim > 1.001 {
		t.Fatalf("expected self cosine sim ~1.0, got %v", sim)
	}

	// Verify TEI embedding LRU cache prevents duplicate HTTP RPCs.
	var teiHits atomic.Int32
	teiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		teiHits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"data":[{"embedding":[3,4]}]}`))
	}))
	defer teiSrv.Close()

	s, _ := diagnosisServer(t)
	if err := s.store.SaveTEIDeployment(&model.TEIDeployment{
		ID:          "tei-batch4",
		Status:      "running",
		EndpointURL: teiSrv.URL,
		Dimensions:  2,
		ModelName:   "test-embed",
	}); err != nil {
		t.Fatal(err)
	}
	q := "unique-batch4-query-token"
	vec1 := s.embedQueryWithRunningTEI(context.Background(), 2, q)
	vec2 := s.embedQueryWithRunningTEI(context.Background(), 2, q)
	if len(vec1) != 2 || len(vec2) != 2 {
		t.Fatalf("expected 2-dim cached embeddings, got %v %v", vec1, vec2)
	}
	if got := teiHits.Load(); got != 1 {
		t.Fatalf("expected TEI server called once (cache hit on second call), got %d", got)
	}
}

func TestSquad50PlusConcurrentAdmissionAndBatchedHeartbeats(t *testing.T) {
	s, _ := diagnosisServer(t)
	if err := s.store.SaveUser(&model.User{Username: "admin", Role: "admin", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	cfg := model.DiagnosisConfig{
		SREAgentID:           "leader",
		GlobalMaxRunningJobs: 50,
		GlobalMaxQueuedJobs:  20,
		OwnerMaxActiveJobs:   100,
		Agents:               []model.DiagnosisAgent{{ID: "leader", Name: "Leader", Instructions: "lead", Executor: "builtin", MaxConcurrentRuns: 64}},
		Squads:               []model.AgentSquad{{ID: "sq-stress", Name: "Stress", LeaderAgentID: "leader", MemberIDs: []string{"leader"}}},
	}
	if err := s.store.SaveDiagnosisConfig(cfg); err != nil {
		t.Fatal(err)
	}

	const total = 60
	jobIDs := make([]string, total)
	var wg sync.WaitGroup
	errCh := make(chan error, total)
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			key := fmt.Sprintf("stress-%d", idx)
			j, err := diagnosis.NewSquadJobWithArchive("admin", key, fmt.Sprintf("stress %d", idx), "sq-stress", "", cfg)
			if err != nil {
				errCh <- err
				return
			}
			jobIDs[idx] = j.ID
			if _, _, err := s.store.CreateDiagnosisOnce(j, "k-"+key, "fp-"+key); err != nil {
				errCh <- err
				return
			}
		}(i)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatalf("concurrent admission failed: %v", err)
	}

	running, queued, err := s.store.CountActiveDiagnosesByStatus()
	if err != nil {
		t.Fatal(err)
	}
	if running != 50 || queued != 10 {
		t.Fatalf("expected running=50 queued=10, got running=%d queued=%d", running, queued)
	}

	// Send 50 concurrent batched updates simulating simultaneous squad heartbeats.
	var hbWG sync.WaitGroup
	hbErrs := make(chan error, 50)
	for i := 0; i < 50; i++ {
		hbWG.Add(1)
		go func(idx int) {
			defer hbWG.Done()
			id := jobIDs[idx]
			if err := s.updateDiagnosisBatchedWithProblems(id, func(j *model.DiagnosisJob) error {
				j.TaskDescription = fmt.Sprintf("hb-%d", idx)
				return nil
			}); err != nil {
				hbErrs <- err
			}
		}(i)
	}
	hbWG.Wait()
	close(hbErrs)
	for err := range hbErrs {
		t.Fatalf("concurrent batched heartbeat failed: %v", err)
	}
}
