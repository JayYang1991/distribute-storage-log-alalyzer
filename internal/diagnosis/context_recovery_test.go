package diagnosis

import (
	"context"
	"dist-log-analyzer/internal/ai"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestExecuteRecoversContextWithoutReplayingTool(t *testing.T) {
	calls, tools, saves := 0, 0, 0
	_, err := Execute(context.Background(), Task{}, func(_ context.Context, sys, prompt string) (string, error) {
		calls++
		switch calls {
		case 1, 2:
			return `{"tool":{"name":"list_tools"},"memory":"keep evidence anchor"}`, nil
		case 3:
			return "", ai.ErrModelContextExceeded
		default:
			if !strings.Contains(prompt, "keep evidence anchor") || strings.Count(prompt, "Tool result:") != 1 {
				t.Error("lost checkpoint or retained old tool bodies")
			}
			return "", errors.New("test stop")
		}
	}, func(context.Context, ToolRequest) (json.RawMessage, error) {
		tools++
		return json.RawMessage(`{"items":["` + strings.Repeat("x", 1000) + `"]}`), nil
	}, func(memory, phase string, log ...string) error {
		if phase == "context_recovery" {
			saves++
		}
		return nil
	})
	if err == nil || calls != 4 || tools != 2 || saves != 1 {
		t.Fatalf("calls=%d tools=%d saves=%d err=%v", calls, tools, saves, err)
	}
}

func TestRecoveryCheckpointRecordsFailedToolHonestly(t *testing.T) {
	r := newRecoveryReceipt("read_log", []byte(`{"file":"a"}`), []byte("unavailable"), errors.New("offline"))
	var saved struct {
		Version  int               `json:"context_checkpoint_version"`
		Memory   string            `json:"memory"`
		Receipts []recoveryReceipt `json:"completed_tool_receipts"`
	}
	if err := json.Unmarshal([]byte(recoverySnapshot("evidence unchanged", []recoveryReceipt{r})), &saved); err != nil {
		t.Fatal(err)
	}
	if saved.Version != 1 || saved.Memory != "evidence unchanged" || len(saved.Receipts) != 1 || saved.Receipts[0].Succeeded || len(saved.Receipts[0].RequestHash) != 64 {
		t.Fatalf("invalid persisted recovery state: %+v", saved)
	}
}

func TestRecoveryCheckpointResumeDoesNotNest(t *testing.T) {
	r := newRecoveryReceipt("read", []byte("request"), []byte("result"), nil)
	snapshot := recoverySnapshot("physical evidence #L42", []recoveryReceipt{r})
	for i := 0; i < 30; i++ {
		snapshot = recoverySnapshot(snapshot, []recoveryReceipt{r})
	}
	if len(snapshot) > 1000 || strings.Count(snapshot, "physical evidence") != 1 || strings.Count(snapshot, "request_hash") != 1 {
		t.Fatalf("checkpoint grew on resume: %s", snapshot)
	}
}
