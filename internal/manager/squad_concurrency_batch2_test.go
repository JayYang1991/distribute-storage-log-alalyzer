package manager

import (
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

func TestGzipMiddlewareCompressesJSONAndSkipsStreams(t *testing.T) {
	s, _ := diagnosisServer(t)
	largeJSON := `{"data":"` + strings.Repeat("abcdefghijklmnopqrstuvwxyz0123456789", 50) + `"}`
	mux := http.NewServeMux()
	mux.HandleFunc("/api/test/json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(largeJSON))
	})
	mux.HandleFunc("/api/diagnosis/jobs/1/events", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte("data: ping\n\n"))
	})
	mux.HandleFunc("/api/ha/snapshot", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/octet-stream")
		_, _ = w.Write([]byte("binary-snapshot"))
	})
	handler := s.gzipMiddleware(mux)

	// JSON response must be gzip-compressed when client accepts gzip.
	req := httptest.NewRequest(http.MethodGet, "/api/test/json", nil)
	req.Header.Set("Accept-Encoding", "gzip")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding for JSON, got %q", rec.Header().Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(rec.Body)
	if err != nil {
		t.Fatalf("invalid gzip body: %v", err)
	}
	decoded, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || string(decoded) != largeJSON {
		t.Fatalf("decoded gzip mismatch: err=%v len=%d", err, len(decoded))
	}

	// SSE path must bypass gzip.
	reqSSE := httptest.NewRequest(http.MethodGet, "/api/diagnosis/jobs/1/events", nil)
	reqSSE.Header.Set("Accept-Encoding", "gzip")
	recSSE := httptest.NewRecorder()
	handler.ServeHTTP(recSSE, reqSSE)
	if recSSE.Header().Get("Content-Encoding") != "" {
		t.Fatalf("expected SSE path to skip gzip, got %q", recSSE.Header().Get("Content-Encoding"))
	}

	// HA snapshot path must bypass gzip.
	reqSnap := httptest.NewRequest(http.MethodGet, "/api/ha/snapshot", nil)
	reqSnap.Header.Set("Accept-Encoding", "gzip")
	recSnap := httptest.NewRecorder()
	handler.ServeHTTP(recSnap, reqSnap)
	if recSnap.Header().Get("Content-Encoding") != "" {
		t.Fatalf("expected snapshot path to skip gzip, got %q", recSnap.Header().Get("Content-Encoding"))
	}
}

func TestRuntimeAuthCacheAndInvalidation(t *testing.T) {
	s, _ := diagnosisServer(t)
	token := "rt-secret-token-batch2"
	sum := sha256.Sum256([]byte(token))
	tokenHash := hex.EncodeToString(sum[:])

	rt := model.DiagnosisRuntime{
		ID:        "rt-cache-1",
		Name:      "Initial Name",
		TokenHash: tokenHash,
		Approved:  true,
	}
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}

	req := httptest.NewRequest(http.MethodPost, "/api/diagnosis/client/claim", nil)
	req.Header.Set("Authorization", "Bearer "+token)

	got, err := s.authenticateDiagnosisRuntime(req)
	if err != nil || got.Name != "Initial Name" {
		t.Fatalf("expected Initial Name, got %+v err=%v", got, err)
	}
	epochBefore := s.store.RuntimeCacheEpoch()
	cached, err := s.authenticateDiagnosisRuntime(req)
	if err != nil || cached.Name != "Initial Name" {
		t.Fatalf("expected cached Initial Name at same epoch, got %+v err=%v", cached, err)
	}
	if _, ok := s.runtimeAuthCache.Load(tokenHash); !ok {
		t.Fatalf("expected runtimeAuthCache populated for tokenHash")
	}

	// Updating runtime via store bumps RuntimeCacheEpoch and immediately invalidates stale cache entry.
	rt.Name = "Updated Name"
	if err := s.store.SaveDiagnosisRuntime(rt); err != nil {
		t.Fatal(err)
	}
	if s.store.RuntimeCacheEpoch() <= epochBefore {
		t.Fatalf("expected RuntimeCacheEpoch incremented on SaveDiagnosisRuntime")
	}
	refreshed, err := s.authenticateDiagnosisRuntime(req)
	if err != nil || refreshed.Name != "Updated Name" {
		t.Fatalf("expected immediate Updated Name after store save, got %+v err=%v", refreshed, err)
	}
	s.invalidateRuntimeAuthCache()
	if _, ok := s.runtimeAuthCache.Load(tokenHash); ok {
		t.Fatalf("expected runtimeAuthCache cleared after invalidateRuntimeAuthCache")
	}
}

func TestAPITokenLastUsedDebounced(t *testing.T) {
	s, _ := diagnosisServer(t)
	rawToken := "dlat_batch2_test_token_123456"
	tokSum := sha256.Sum256([]byte(rawToken))
	tok := &model.APIToken{
		ID:        "tok-batch2",
		Name:      "batch2-tok",
		TokenHash: hex.EncodeToString(tokSum[:]),
		Status:    "active",
	}
	if err := s.store.SaveAPIToken(tok); err != nil {
		t.Fatal(err)
	}

	if _, err := s.authenticateAPIToken(rawToken); err != nil {
		t.Fatalf("first auth failed: %v", err)
	}
	v1, ok := s.apiTokenLastUsedAt.Load(tok.ID)
	if !ok {
		t.Fatalf("expected apiTokenLastUsedAt recorded for %s", tok.ID)
	}
	t1 := v1.(time.Time)

	time.Sleep(10 * time.Millisecond)
	if _, err := s.authenticateAPIToken(rawToken); err != nil {
		t.Fatalf("second auth failed: %v", err)
	}
	v2, _ := s.apiTokenLastUsedAt.Load(tok.ID)
	t2 := v2.(time.Time)
	if !t2.Equal(t1) {
		t.Fatalf("expected LastUsed write debounced within 30s (t1=%v, t2=%v)", t1, t2)
	}
}
