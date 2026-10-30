package diagnosis

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestSuccessfulToolThenCheckpointFailureNeverReplays(t *testing.T) {
	calls, tools := 0, 0
	_, err := Execute(context.Background(), Task{}, func(context.Context, string, string) (string, error) {
		calls++
		return `{"tool":{"name":"list_tools"},"memory":"anchor"}`, nil
	}, func(context.Context, ToolRequest) (json.RawMessage, error) {
		tools++
		return json.RawMessage(`{"_result_ref":"durable-result"}`), nil
	}, func(memory, phase string, logs ...string) error {
		if strings.HasPrefix(phase, "工具完成：") {
			return errors.New("injected checkpoint write failure")
		}
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "injected checkpoint write failure") || calls != 1 || tools != 1 {
		t.Fatal("tool replayed after uncertain persistence", err, calls, tools)
	}
}
