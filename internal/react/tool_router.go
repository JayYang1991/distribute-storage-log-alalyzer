package react

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"

	"dist-log-analyzer/internal/aicontext"
)

// ToolRouter handles dispatching, concurrency control, loop guarding, and error recovery for tool calls.
type ToolRouter struct {
	Guard            *LoopGuard
	Executor         ToolExecutor
	MaxParallelTools int
	AvailableTools   []string
	ToolHelpProvider func(name string) any
	Ledger           *EvidenceLedger
	EventSink        EventSink
	IsReadOnlyTool   func(name string) bool
}

// NewToolRouter creates a new ToolRouter.
func NewToolRouter(
	guard *LoopGuard,
	exec ToolExecutor,
	maxParallel int,
	avail []string,
	help func(name string) any,
	ledger *EvidenceLedger,
	sink EventSink,
	isReadOnly func(name string) bool,
) *ToolRouter {
	if maxParallel <= 0 {
		maxParallel = 1
	}
	if sink == nil {
		sink = NopEventSink{}
	}
	return &ToolRouter{
		Guard:            guard,
		Executor:         exec,
		MaxParallelTools: maxParallel,
		AvailableTools:   avail,
		ToolHelpProvider: help,
		Ledger:           ledger,
		EventSink:        sink,
		IsReadOnlyTool:   isReadOnly,
	}
}

// ExecuteSingle processes a single tool call with loop guard checks and error formatting.
func (r *ToolRouter) ExecuteSingle(ctx context.Context, call ToolCall) ToolOutcome {
	r.EventSink.OnToolStart(call)

	var reqJSON []byte
	if call.InputRaw != "" {
		reqJSON = []byte(call.InputRaw)
	} else if len(call.Args) > 0 {
		reqJSON, _ = json.Marshal(call.Args)
	} else {
		reqJSON = []byte("{}")
	}

	callLog := fmt.Sprintf("\n[TOOL CALL] %s\n%s\n", call.Name, string(reqJSON))

	// Loop guard check
	if r.Guard != nil {
		if blocked, blockReason := r.Guard.CheckCall(call); blocked {
			errMap := map[string]any{
				"error": blockReason,
			}
			outBytes, _ := json.Marshal(errMap)
			resLog := fmt.Sprintf("[TOOL RESULT BLOCKED] %s\n%s\n\n", call.Name, string(outBytes))
			outcome := ToolOutcome{
				CallID:      call.ID,
				Name:        call.Name,
				InputRaw:    call.InputRaw,
				Output:      outBytes,
				OutputText:  string(outBytes),
				Err:         errors.New(blockReason),
				ErrorString: blockReason,
				IsBlocked:   true,
				BlockReason: blockReason,
				ToolCallLog: callLog,
				ToolResLog:  resLog,
			}
			r.EventSink.OnToolEnd(call, outcome)
			return outcome
		}
	}

	outcome := r.Executor(ctx, call)
	outcome.CallID = call.ID
	outcome.Name = call.Name
	if outcome.InputRaw == "" {
		outcome.InputRaw = call.InputRaw
	}
	outcome.ToolCallLog = callLog

	if aicontext.IsPersistence(outcome.Err) {
		r.EventSink.OnToolEnd(call, outcome)
		return outcome
	}

	if outcome.Err != nil {
		var help any
		if r.ToolHelpProvider != nil {
			help = r.ToolHelpProvider(call.Name)
			if help != nil {
				if val := reflect.ValueOf(help); val.Kind() == reflect.Ptr && val.IsNil() {
					help = nil
				}
			}
		}
		recoveryMsg := "Use the task.tools catalog or list_tools. Correct parameters."
		if help == nil {
			recoveryMsg = fmt.Sprintf("Tool %q is not available in this stage. Available tools: [%s]. If no further tools are needed, output final results/deliverables.", call.Name, strings.Join(r.AvailableTools, ", "))
		}
		errMap := map[string]any{
			"error":     outcome.Err.Error(),
			"tool_help": help,
			"recovery":  recoveryMsg,
		}
		if help == nil && len(r.AvailableTools) > 0 {
			errMap["available_tools"] = r.AvailableTools
		}
		outBytes, _ := json.Marshal(errMap)
		outcome.Output = outBytes
		outcome.OutputText = string(outBytes)
		outcome.ErrorString = outcome.Err.Error()
	}

	if outcome.OutputText == "" && len(outcome.Output) > 0 {
		outcome.OutputText = string(outcome.Output)
	}

	resLog := fmt.Sprintf("[TOOL RESULT] %s\n%s\n\n", call.Name, outcome.OutputText)
	if outcome.Err != nil {
		resLog = fmt.Sprintf("[TOOL RESULT ERROR] %s\n%s\n\n", call.Name, outcome.OutputText)
	}
	outcome.ToolResLog = resLog

	r.EventSink.OnToolEnd(call, outcome)
	return outcome
}

// ExecuteBatch executes an array of tool calls, concurrently if read-only and allowed.
func (r *ToolRouter) ExecuteBatch(ctx context.Context, calls []ToolCall) ([]ToolOutcome, error) {
	if len(calls) == 0 {
		return nil, nil
	}

	outcomes := make([]ToolOutcome, len(calls))

	allReadOnly := true
	for _, c := range calls {
		isRO := c.IsReadOnly
		if !isRO && r.IsReadOnlyTool != nil {
			isRO = r.IsReadOnlyTool(c.Name)
		}
		if !isRO {
			allReadOnly = false
			break
		}
	}

	if len(calls) > 1 && allReadOnly && r.MaxParallelTools > 1 {
		maxWorkers := r.MaxParallelTools
		if maxWorkers > len(calls) {
			maxWorkers = len(calls)
		}
		sem := make(chan struct{}, maxWorkers)
		var wg sync.WaitGroup
		for idx, call := range calls {
			wg.Add(1)
			sem <- struct{}{}
			go func(i int, c ToolCall) {
				defer func() {
					<-sem
					wg.Done()
				}()
				outcomes[i] = r.ExecuteSingle(ctx, c)
			}(idx, call)
		}
		wg.Wait()
	} else {
		for idx, call := range calls {
			out := r.ExecuteSingle(ctx, call)
			outcomes[idx] = out
			if aicontext.IsPersistence(out.Err) {
				return outcomes, out.Err
			}
		}
	}

	// Update guard and ledger
	for _, out := range outcomes {
		if aicontext.IsPersistence(out.Err) {
			return outcomes, out.Err
		}
		if r.Guard != nil {
			r.Guard.RecordResult(ToolCall{Name: out.Name, InputRaw: out.InputRaw}, out.Output, out.Err)
		}
		if r.Ledger != nil && len(out.Output) > 0 {
			r.Ledger.Record(string(out.Output))
		}
	}

	return outcomes, nil
}
