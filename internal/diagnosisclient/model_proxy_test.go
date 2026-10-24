package diagnosisclient

import (
	"context"
	"os"
	"testing"
	"time"

	"dist-log-analyzer/internal/diagnosis"
	"dist-log-analyzer/internal/model"
)

func TestModelProxyNativeCommand(t *testing.T) {
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	client := Client{WorkDir: t.TempDir(), Token: "must-not-reach-child", Executors: []Executor{{ID: "local", Kind: "command", Command: executable, Env: map[string]string{"TEST_EXECUTOR_HELPER": "model-proxy"}}}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	task := diagnosis.Task{Agent: model.DiagnosisAgent{ExecutorID: "local"}, ModelRequest: &model.ExecutionModelRequest{System: "test-role", Prompt: "test-prompt"}}
	answer, _, err := client.completeModelProxy(ctx, task)
	if err != nil || answer != "Markdown正文\n{\"nested\":true}\n结尾" {
		t.Fatalf("raw command output: %q %v", answer, err)
	}
	files, err := os.ReadDir(client.WorkDir)
	if err != nil || len(files) != 0 {
		t.Fatalf("temporary workspace retained: %v %v", files, err)
	}
	task.Agent.ExecutorID = "unregistered"
	if _, _, err := client.completeModelProxy(ctx, task); err == nil {
		t.Fatal("unregistered executor accepted")
	}
}
