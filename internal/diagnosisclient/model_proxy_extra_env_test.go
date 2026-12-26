package diagnosisclient

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestModelProxyExtraEnvHelper(t *testing.T) {
	if os.Getenv("GO_MODEL_PROXY_EXTRA_ENV_HELPER") != "1" {
		return
	}
	fmt.Printf("TOKEN=%s|BASE=%s|SHARED=%s\n",
		os.Getenv("DLA_MCP_TOKEN"),
		os.Getenv("DLA_MCP_URL"),
		os.Getenv("BASE_SHARED"),
	)
}

func TestModelProxyExtraEnvIsolation(t *testing.T) {
	t.Setenv("GO_MODEL_PROXY_EXTRA_ENV_HELPER", "1")
	dir := t.TempDir()
	c := &Client{
		WorkDir: dir,
		Executors: []Executor{{
			ID:      "im-cmd",
			Kind:    "command",
			Command: os.Args[0],
			Args:    []string{"-test.run=^TestModelProxyExtraEnvHelper$"},
			Env:     map[string]string{"BASE_SHARED": "keep-me"},
		}},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	out, _, err := c.completeModelProxyStream(ctx, diagnosis.Task{
		Kind:  "model_proxy",
		JobID: "job-1",
		Run:   model.DiagnosisRun{ID: "run-1", StartedAt: time.Now().UTC(), Deadline: time.Now().UTC().Add(30 * time.Second)},
		Agent: model.DiagnosisAgent{ExecutorID: "im-cmd"},
		ModelRequest: &model.ExecutionModelRequest{
			System: "sys",
			Prompt: "hi",
			ExtraEnv: map[string]string{
				"DLA_MCP_TOKEN": "dlim_secret_123",
				"DLA_MCP_URL":   "http://127.0.0.1:8080/api/mcp",
			},
		},
	}, nil)
	if err != nil {
		t.Fatalf("completeModelProxyStream failed: %v", err)
	}
	if !strings.Contains(out, "TOKEN=dlim_secret_123|BASE=http://127.0.0.1:8080/api/mcp|SHARED=keep-me") {
		t.Fatalf("unexpected helper output: %q", out)
	}
	// Shared executor Env must remain unmutated.
	if _, leaked := c.Executors[0].Env["DLA_MCP_TOKEN"]; leaked {
		t.Fatalf("DLA_MCP_TOKEN leaked into shared Executor.Env: %+v", c.Executors[0].Env)
	}
}
