package diagnosis

import (
	"context"
	"dist-log-analyzer/internal/ai"
	"dist-log-analyzer/internal/aicontext"
	"dist-log-analyzer/internal/model"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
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

func TestProactiveCompactionPreservesCurrentResult(t *testing.T) {
	ctx := aicontext.WithPlanner(context.Background(), func(context.Context, string, string) aicontext.Budget {
		return aicontext.Budget{Window: 100, Input: 90, Output: 10}
	})
	calls, tools, compactions := 0, 0, 0
	_, err := Execute(ctx, Task{}, func(_ context.Context, system, prompt string) (string, error) {
		calls++
		if calls <= 2 {
			return `{"tool":{"name":"list_tools"},"memory":"evidence #L42"}`, nil
		}
		if strings.Count(prompt, "Tool result:") != 1 || !strings.Contains(prompt, "evidence #L42") || !strings.Contains(prompt, "result_ref") {
			t.Error("compaction lost current evidence/reference")
		}
		return "", errors.New("stop fixture")
	}, func(context.Context, ToolRequest) (json.RawMessage, error) {
		tools++
		return json.RawMessage(`{"_result_ref":"persisted","text":"` + strings.Repeat("x", 2000) + `"}`), nil
	}, func(memory, phase string, log ...string) error {
		if phase == "context_compaction" {
			compactions++
		}
		return nil
	})
	if err == nil || calls != 3 || tools != 2 || compactions != 1 {
		t.Fatalf("calls=%d tools=%d compactions=%d err=%v", calls, tools, compactions, err)
	}
}

func TestLargeSquadContextCompactsOnlyHistoricalBodies(t *testing.T) {
	ctx := aicontext.WithPlanner(context.Background(), func(_ context.Context, system, prompt string) aicontext.Budget {
		return aicontext.Budget{Window: 16384, Input: len(prompt) / 4, Output: 1024, Reserve: 512}
	})
	squad := &SquadContext{}
	for n := 0; n < 32; n++ {
		squad.Tasks = append(squad.Tasks, SquadTaskView{ID: fmt.Sprint(n), Instructions: "historical instructions", Summary: strings.Repeat("summary ", 200), Report: strings.Repeat("historical report ", 250)})
	}
	task := Task{Squad: squad, Issue: model.DiagnosisIssue{ID: "current", Question: "immutable acceptance contract"}}
	_, err := Execute(ctx, task, func(_ context.Context, system, prompt string) (string, error) {
		if !strings.Contains(prompt, "immutable acceptance contract") || strings.Contains(prompt, strings.Repeat("historical report ", 250)) || !strings.Contains(prompt, `"truncated":true`) {
			t.Error("historical compaction violated task contract")
		}
		return "", errors.New("stop fixture")
	}, nil, func(string, string, ...string) error { return nil })
	if err == nil {
		t.Fatal("fixture did not stop")
	}
	if squad.Tasks[0].Report == "" {
		t.Fatal("assembler mutated persisted source context")
	}
}

func TestToolPersistenceFailureStopsBeforeModelReplay(t *testing.T) {
	calls, tools := 0, 0
	_, err := Execute(context.Background(), Task{}, func(context.Context, string, string) (string, error) {
		calls++
		return `{"tool":{"name":"list_tools"}}`, nil
	}, func(context.Context, ToolRequest) (json.RawMessage, error) {
		tools++
		return nil, fmt.Errorf("%w: synthetic storage unavailable", aicontext.ErrPersistence)
	}, func(string, string, ...string) error { return nil })
	if !aicontext.IsPersistence(err) || calls != 1 || tools != 1 {
		t.Fatalf("uncertain tool replayed: calls=%d tools=%d err=%v", calls, tools, err)
	}
}

func TestPersistenceFailureDoesNotRedispatchToFallbackAgent(t *testing.T) {
	j := fixture(t)
	j.Config.Agents = append(j.Config.Agents, model.DiagnosisAgent{ID: "backup", Executor: "builtin"})
	j.Config.Bindings[0].FallbackAgentID = "backup"
	issue := &model.DiagnosisIssue{AgentID: "expert", Component: "storage", Attempts: 1, Status: "blocked", Error: aicontext.ErrPersistence.Error()}
	useFallback(j, issue, time.Now())
	if issue.Status != "blocked" || issue.AgentID != "expert" || len(issue.RoutingTried) != 0 {
		t.Fatal("uncertain operation was automatically redispatched", issue)
	}
}
