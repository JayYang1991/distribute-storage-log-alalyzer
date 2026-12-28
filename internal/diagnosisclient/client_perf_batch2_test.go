package diagnosisclient

import (
	"fmt"
	"net/http"
	"os"
	"sync"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestClientPrepareScalesHTTPIdlePool(t *testing.T) {
	c := &Client{
		ManagerURL:     "http://127.0.0.1:8080",
		Token:          "tok",
		WorkDir:        t.TempDir(),
		MaxConcurrency: 16,
		Model:          model.AIConfig{BaseURL: "http://127.0.0.1:8080", Model: "test"},
	}
	if err := c.prepare(); err != nil {
		t.Fatal(err)
	}
	tr, ok := c.HTTP.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("expected *http.Transport, got %T", c.HTTP.Transport)
	}
	if tr.MaxIdleConnsPerHost < 64 {
		t.Fatalf("expected MaxIdleConnsPerHost >= 64 for MaxConcurrency=16, got %d", tr.MaxIdleConnsPerHost)
	}

	cDefault := &Client{
		ManagerURL: "http://127.0.0.1:8080",
		Token:      "tok",
		WorkDir:    t.TempDir(),
		Model:      model.AIConfig{BaseURL: "http://127.0.0.1:8080", Model: "test"},
	}
	if err := cDefault.prepare(); err != nil {
		t.Fatal(err)
	}
	trDef := cDefault.HTTP.Transport.(*http.Transport)
	if trDef.MaxIdleConnsPerHost < 32 {
		t.Fatalf("expected default MaxIdleConnsPerHost >= 32, got %d", trDef.MaxIdleConnsPerHost)
	}
}

func TestShouldReapSessionsDebounces(t *testing.T) {
	c := &Client{}
	base := time.Now()
	if !c.shouldReapSessions(base) {
		t.Fatal("first call must allow reaping")
	}
	if c.shouldReapSessions(base.Add(5 * time.Second)) {
		t.Fatal("second call within 30s must be debounced")
	}
	if !c.shouldReapSessions(base.Add(31 * time.Second)) {
		t.Fatal("call after 30s must allow reaping")
	}
}

func TestJobCacheRefsCoalescedAndConcurrent(t *testing.T) {
	baseDir := t.TempDir()
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			jobID := fmt.Sprintf("job-%d", idx%5)
			file := fmt.Sprintf("/tmp/cache-%d.log", idx)
			if err := RecordJobCache(baseDir, jobID, file); err != nil {
				t.Errorf("RecordJobCache failed: %v", err)
			}
		}(i)
	}
	wg.Wait()

	if err := FlushJobCacheRefs(baseDir); err != nil {
		t.Fatalf("FlushJobCacheRefs failed: %v", err)
	}
	if _, err := os.Stat(jobCacheRefsPath(baseDir)); err != nil {
		t.Fatalf("expected job_cache_refs.json flushed to disk: %v", err)
	}
	tracked := TrackedJobIDs(baseDir)
	if len(tracked) != 5 {
		t.Fatalf("expected 5 tracked jobs, got %d (%v)", len(tracked), tracked)
	}
}
