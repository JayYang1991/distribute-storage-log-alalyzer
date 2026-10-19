package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
)

// Existing inference fixtures count only inference requests. Capability reads
// must not advance their scripted chat responses or fault injection counters.
func completionOnlyHandler(fn http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || !strings.HasSuffix(r.URL.Path, "/chat/completions") {
			http.NotFound(w, r)
			return
		}
		fn(w, r)
	}
}

func TestModelCapabilitiesAutomatic64KBeforeGuard(t *testing.T) {
	var metadata, completions atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer customer-key" {
			t.Error("metadata/inference lost credentials")
		}
		switch r.URL.Path {
		case "/gateway/v1/models":
			metadata.Add(1)
			fmt.Fprint(w, `{"data":[{"id":"other","max_model_len":1024},{"id":"customer-alias","max_model_len":65536}]}`)
		case "/gateway/v1/chat/completions":
			completions.Add(1)
			var payload struct {
				MaxTokens int `json:"max_tokens"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
			}
			if payload.MaxTokens != 32768 {
				t.Errorf("output = %d, want half of 64k", payload.MaxTokens)
			}
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
		default:
			http.NotFound(w, r)
		}
	}))
	defer ts.Close()
	cfg := model.AIConfig{Provider: "vllm", BaseURL: ts.URL + "/gateway/v1", APIKey: "customer-key", Model: "customer-alias", MaxTokens: 65536}
	// No connection-test button or previous metadata warmup is required.
	for i := 0; i < 2; i++ {
		c := NewClient(cfg)
		if err := c.StreamChat(context.Background(), strings.Repeat("large log ", 5000), AssemblyResult{}, func(string) error { return nil }); err != nil {
			t.Fatal(err)
		}
		if spec := c.modelSpec(); spec.ContextWindow != 65536 || spec.Source != "api" {
			t.Fatalf("spec = %+v", spec)
		}
	}
	if metadata.Load() != 1 || completions.Load() != 2 {
		t.Fatalf("metadata=%d completions=%d", metadata.Load(), completions.Load())
	}
}

func TestModelCapabilitiesDeploymentAndCredentialIsolation(t *testing.T) {
	makeServer := func(limit int) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			n := limit
			if r.Header.Get("Authorization") == "Bearer smaller-tenant" {
				n = 4096
			}
			fmt.Fprintf(w, `{"data":[{"id":"same-name","max_model_len":%d}]}`, n)
		}))
	}
	a, b := makeServer(65536), makeServer(8192)
	defer a.Close()
	defer b.Close()
	large := NewClient(model.AIConfig{BaseURL: a.URL, Model: "same-name"})
	small := NewClient(model.AIConfig{BaseURL: b.URL, Model: "same-name"})
	tenant := NewClient(model.AIConfig{BaseURL: a.URL, Model: "same-name", APIKey: "smaller-tenant"})
	for _, tc := range []struct {
		c    *Client
		want int
	}{{large, 65536}, {small, 8192}, {tenant, 4096}} {
		if got := tc.c.resolveModelSpec(context.Background()).ContextWindow; got != tc.want {
			t.Fatalf("got %d want %d", got, tc.want)
		}
	}
	large.learnModelContext("maximum context length is 32768 tokens")
	if small.modelSpec().ContextWindow != 8192 || tenant.modelSpec().ContextWindow != 4096 {
		t.Fatal("error learning leaked across deployments")
	}
	if GetDefaultTokenSpecManager().GetModelSpec("same-name").ContextWindow != 8192 {
		t.Fatal("error learning polluted model-name fallback")
	}
	entry := large.capabilityEntry()
	entry.mu.Lock()
	entry.expires = time.Time{}
	entry.mu.Unlock()
	if large.resolveModelSpec(context.Background()).ContextWindow != 65536 {
		t.Fatal("did not refresh changed deployment after TTL")
	}
}

func TestModelCapabilitiesOllamaServingLimit(t *testing.T) {
	for _, loaded := range []bool{true, false} {
		t.Run(fmt.Sprint(loaded), func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "Bearer private" {
					t.Error("missing Ollama auth")
				}
				switch r.URL.Path {
				case "/proxy/api/ps":
					if loaded {
						fmt.Fprint(w, `{"models":[{"name":"custom:latest","context_length":65536}]}`)
					} else {
						fmt.Fprint(w, `{"models":[]}`)
					}
				case "/proxy/api/show":
					fmt.Fprint(w, `{"parameters":"num_ctx 32768","model_info":{"llama.context_length":131072}}`)
				default:
					t.Errorf("wrong Ollama endpoint %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer ts.Close()
			c := NewClient(model.AIConfig{Provider: "ollama", BaseURL: ts.URL + "/proxy/v1", Model: "custom", APIKey: "private"})
			want := 32768
			if loaded {
				want = 65536
			}
			if spec := c.resolveModelSpec(context.Background()); spec.ContextWindow != want {
				t.Fatalf("spec=%+v", spec)
			}
		})
	}
}

func TestModelCapabilitiesFallbackAndSmallerRuntime(t *testing.T) {
	for _, data := range []string{`{"id":"alias","max_tokens":65536}`, `{"id":"wrong-model","context_length":131072}`, `{"id":"alias","context_length":8192}`, `{"id":"alias","context_length":65536}`} {
		t.Run(data, func(t *testing.T) {
			ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/models/alias") {
					fmt.Fprint(w, data)
				} else {
					http.NotFound(w, r)
				}
			}))
			defer ts.Close()
			c := NewClient(model.AIConfig{BaseURL: ts.URL, Model: "alias", ContextWindow: 65536})
			want := 65536
			if strings.Contains(data, `"context_length":8192`) {
				want = 8192
			}
			if spec := c.resolveModelSpec(context.Background()); spec.ContextWindow != want {
				t.Fatalf("spec=%+v want %d", spec, want)
			}
		})
	}
}

func TestModelCapabilitiesConcurrentProbeAndCancellation(t *testing.T) {
	var calls atomic.Int32
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		fmt.Fprint(w, `{"data":[{"id":"parallel","context_window":65536}]}`)
	}))
	defer ts.Close()
	cfg := model.AIConfig{BaseURL: ts.URL, Model: "parallel"}
	var wg sync.WaitGroup
	for i := 0; i < 20; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if NewClient(cfg).resolveModelSpec(context.Background()).ContextWindow != 65536 {
				t.Error("wrong concurrent limit")
			}
		}()
	}
	wg.Wait()
	if calls.Load() != 1 {
		t.Fatalf("duplicate probes: %d", calls.Load())
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	NewClient(model.AIConfig{BaseURL: ts.URL, Model: "cancelled"}).resolveModelSpec(ctx)
	if calls.Load() != 1 {
		t.Fatal("cancelled caller sent metadata")
	}
}

func TestModelCapabilitiesCancelledProbeDoesNotPoisonCache(t *testing.T) {
	started := make(chan struct{}, 1)
	var blocked atomic.Bool
	blocked.Store(true)
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if blocked.Load() {
			started <- struct{}{}
			<-r.Context().Done()
			return
		}
		fmt.Fprint(w, `{"data":[{"id":"cancel-retry","max_model_len":65536}]}`)
	}))
	defer ts.Close()
	c := NewClient(model.AIConfig{BaseURL: ts.URL, Model: "cancel-retry"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	go func() { c.resolveModelSpec(ctx); close(done) }()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("probe did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("probe ignored cancellation")
	}
	blocked.Store(false)
	if c.resolveModelSpec(context.Background()).ContextWindow != 65536 {
		t.Fatal("cancelled probe poisoned the capability cache")
	}
}

func TestModelCapabilitiesRedirectDoesNotForwardCredentials(t *testing.T) {
	var leaked atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { leaked.Add(1) }))
	defer other.Close()
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, other.URL, http.StatusFound) }))
	defer ts.Close()
	c := NewClient(model.AIConfig{BaseURL: ts.URL, Model: "redirect", APIKey: "private", ContextWindow: 65536})
	if c.resolveModelSpec(context.Background()).ContextWindow != 65536 {
		t.Fatal("metadata failure lost configured fallback")
	}
	if leaked.Load() != 0 {
		t.Fatal("metadata followed redirect to another endpoint")
	}
	if _, ok := c.learnModelContext("max_tokens exceeds the maximum of 8192 tokens"); ok {
		t.Fatal("output limit was learned as context limit")
	}
}
