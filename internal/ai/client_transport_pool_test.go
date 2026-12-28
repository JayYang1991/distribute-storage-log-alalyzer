package ai

import (
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestSharedHTTPTransportReusedByTimeoutBucket(t *testing.T) {
	c1 := NewClient(model.AIConfig{TimeoutSec: 120})
	c2 := NewAPIForwardClient(model.AIConfig{TimeoutSec: 120})
	c3 := NewClient(model.AIConfig{TimeoutSec: 300})

	if c1.httpClient.Transport != c2.httpClient.Transport {
		t.Fatal("expected NewClient and NewAPIForwardClient with same timeout to share http.Transport")
	}
	if c1.httpClient.Transport == c3.httpClient.Transport {
		t.Fatal("expected different timeouts to use distinct http.Transport buckets")
	}
	if c1.httpClient.CheckRedirect != nil {
		t.Fatal("expected NewClient to keep default redirect policy")
	}
	if c2.httpClient.CheckRedirect == nil {
		t.Fatal("expected NewAPIForwardClient to disable redirects")
	}
}
