package diagnosisclient

import (
	"context"
	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestContextProtocolProbeIsCredentialFreeAndDoesNotRedirect(t *testing.T) {
	var followed atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		followed.Add(1)
		fmt.Fprint(w, `{"context_protocol_version":2}`)
	}))
	defer destination.Close()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("runtime credential sent to protocol probe")
		}
		http.Redirect(w, r, destination.URL, 302)
	}))
	defer server.Close()
	c := Client{ManagerURL: server.URL, Token: "private-runtime-token"}
	if got := c.contextProtocol(context.Background()); got != 0 || followed.Load() != 0 {
		t.Fatal(got, followed.Load())
	}
}
func TestLegacyRegistrationOmitsUnknownProtocolField(t *testing.T) {
	var registered atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/diagnosis/client/capabilities" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path == "/api/diagnosis/client/register" {
			var payload struct {
				Agents []map[string]json.RawMessage `json:"agents"`
			}
			if err := json.NewDecoder(r.Body).Decode(&payload); err != nil {
				t.Error(err)
			}
			for _, agent := range payload.Agents {
				if _, ok := agent["context_protocol_version"]; ok {
					t.Error("legacy registration contains unknown protocol field")
				}
			}
			registered.Store(true)
			fmt.Fprint(w, `{"id":"legacy-runtime","approved":true}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	c := Client{ManagerURL: server.URL, Token: "existing-runtime-token", WorkDir: t.TempDir(), Executors: []Executor{{ID: "api", Kind: "api", Model: model.AIConfig{Provider: "mock", Model: "mock", BaseURL: server.URL}}}}
	if _, err := c.Register(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !registered.Load() {
		t.Fatal("client did not register")
	}
	if diagnosis.ContextProtocolVersion < 2 {
		t.Fatal("test requires operation protocol")
	}
}
