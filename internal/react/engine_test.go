package react

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"dist-log-analyzer/internal/model"
)

func TestObservationMasker(t *testing.T) {
	shortText := "Short observation"
	if masked := MaskObservation(shortText, 200); masked != shortText {
		t.Fatalf("expected unchanged text, got %q", masked)
	}

	longText := strings.Repeat("A", 1000)
	masked := MaskObservation(longText, 200)
	if !strings.Contains(masked, "[已折叠") {
		t.Fatalf("expected folding message in masked text, got %q", masked)
	}
	if len(masked) >= len(longText) {
		t.Fatalf("expected shorter masked text, got len=%d vs %d", len(masked), len(longText))
	}
}

func TestEvidenceLedger(t *testing.T) {
	ledger := NewEvidenceLedger()
	text1 := "Found event ev-101 and ev-102 in logs."
	newIDs := ledger.Record(text1)
	if len(newIDs) != 2 || newIDs[0] != "ev-101" || newIDs[1] != "ev-102" {
		t.Fatalf("unexpected newIDs: %v", newIDs)
	}

	text2 := "Duplicate ev-101 and new ev-103."
	newIDs2 := ledger.Record(text2)
	if len(newIDs2) != 1 || newIDs2[0] != "ev-103" {
		t.Fatalf("unexpected newIDs2: %v", newIDs2)
	}

	all := ledger.List()
	if len(all) != 3 {
		t.Fatalf("expected 3 total items, got %d", len(all))
	}
}

func TestLoopGuard(t *testing.T) {
	guard := NewLoopGuard(2, 2, DefaultIsSearchTool)

	call := ToolCall{Name: "search_logs", InputRaw: `{"query":"timeout"}`}

	// Call 1: ok
	if blocked, _ := guard.CheckCall(call); blocked {
		t.Fatal("call 1 should not be blocked")
	}
	guard.RecordResult(call, []byte(`{"match_count":0}`), nil)

	// Call 2: ok
	if blocked, _ := guard.CheckCall(call); blocked {
		t.Fatal("call 2 should not be blocked")
	}
	guard.RecordResult(call, []byte(`{"match_count":0}`), nil)

	// Call 3: duplicate blocked
	if blocked, reason := guard.CheckCall(call); !blocked || !strings.Contains(reason, "死循环拦截") {
		t.Fatalf("call 3 should be blocked by loop guard, got blocked=%v, reason=%s", blocked, reason)
	}

	// Test zero hits meltdown on different search queries
	guard2 := NewLoopGuard(5, 2, DefaultIsSearchTool)
	callA := ToolCall{Name: "search_logs", InputRaw: `{"query":"q1"}`}
	callB := ToolCall{Name: "search_logs", InputRaw: `{"query":"q2"}`}
	callC := ToolCall{Name: "search_logs", InputRaw: `{"query":"q3"}`}

	guard2.CheckCall(callA)
	guard2.RecordResult(callA, []byte(`{"match_count":0}`), nil)

	guard2.CheckCall(callB)
	guard2.RecordResult(callB, []byte(`{"match_count":0}`), nil)

	// Third consecutive zero hit should be blocked
	if blocked, reason := guard2.CheckCall(callC); !blocked || !strings.Contains(reason, "连续零命中熔断") {
		t.Fatalf("callC should be blocked by zero hits meltdown, got blocked=%v reason=%s", blocked, reason)
	}
}

func TestCodecs(t *testing.T) {
	// 1. JSON Envelope Codec
	jsonCodec := &JSONEnvelopeCodec{}
	toolRaw := `{"tool":{"name":"search_logs","query":"error"},"memory":"searching"}`
	step, err := jsonCodec.Decode(toolRaw)
	if err != nil {
		t.Fatalf("failed to decode tool json: %v", err)
	}
	if len(step.ToolCalls) != 1 || step.ToolCalls[0].Name != "search_logs" {
		t.Fatalf("unexpected step tool calls: %+v", step.ToolCalls)
	}
	if step.IsFinal {
		t.Fatal("expected non-final step")
	}

	resultRaw := `{"result":{"summary":"all good","verdict":"supported"}}`
	stepResult, err := jsonCodec.Decode(resultRaw)
	if err != nil {
		t.Fatalf("failed to decode result json: %v", err)
	}
	if !stepResult.IsFinal || stepResult.ResultFinding == nil || stepResult.ResultFinding.Summary != "all good" {
		t.Fatalf("unexpected final finding: %+v", stepResult.ResultFinding)
	}

	// 2. Hybrid ReAct Codec
	hybridCodec := &HybridReActCodec{}
	hybridToolRaw := "Thought: need to find error\nAction: global_search\nAction Input: {\"keyword\":\"panic\"}"
	hStep, err := hybridCodec.Decode(hybridToolRaw)
	if err != nil {
		t.Fatalf("failed to decode hybrid react tool: %v", err)
	}
	if len(hStep.ToolCalls) != 1 || hStep.ToolCalls[0].Name != "global_search" {
		t.Fatalf("unexpected hybrid tool: %+v", hStep.ToolCalls)
	}
	if hStep.Thought != "need to find error" {
		t.Fatalf("unexpected thought: %q", hStep.Thought)
	}

	hybridFinalRaw := "Thought: found the problem\nFinal Answer: Service restarted due to OOM."
	hStepFinal, err := hybridCodec.Decode(hybridFinalRaw)
	if err != nil {
		t.Fatalf("failed to decode hybrid final: %v", err)
	}
	if !hStepFinal.IsFinal || !strings.Contains(hStepFinal.FinalText, "Service restarted due to OOM") {
		t.Fatalf("unexpected hybrid final step: %+v", hStepFinal)
	}
}

func TestEngine_ExecutionWithToolsAndValidation(t *testing.T) {
	engine := NewEngine()

	var turnCount int32
	mockInvoker := func(ctx context.Context, system, prompt string) (string, error) {
		turn := atomic.AddInt32(&turnCount, 1)
		switch turn {
		case 1:
			// Model calls a tool
			return `{"tool":{"name":"search_logs","query":"timeout"},"memory":"check timeout ev-001"}`, nil
		case 2:
			// Model returns invalid finding first (missing verification in acceptance criteria or failing validation)
			return `{"result":{"summary":"investigation done","verdict":"partial"}}`, nil
		case 3:
			// Model corrected itself upon in-loop validation feedback
			return `{"result":{"summary":"investigation verified","verdict":"supported","report":"detailed report"}}`, nil
		default:
			return "", errors.New("unexpected turn")
		}
	}

	mockExecutor := func(ctx context.Context, call ToolCall) ToolOutcome {
		if call.Name == "search_logs" {
			out := `{"match_count":1,"matches":[{"line":10,"text":"connection timeout ev-001"}]}`
			return ToolOutcome{
				Name:       call.Name,
				Output:     []byte(out),
				OutputText: out,
			}
		}
		return ToolOutcome{Name: call.Name, Err: errors.New("tool not found")}
	}

	var validationCalls int32
	mockValidator := func(step *ParsedStep) error {
		vCount := atomic.AddInt32(&validationCalls, 1)
		if vCount == 1 {
			return errors.New("verdict cannot be partial when timeout is verified")
		}
		return nil
	}

	req := RunRequest{
		SystemPrompt:         "system prompt",
		BasePrompt:           "user task",
		SliceLimit:           6,
		ModelInvoker:         mockInvoker,
		ToolExecutor:         mockExecutor,
		DeliverableValidator: mockValidator,
		Policy: model.ReActEnginePolicy{
			InLoopValidationRetries: 2,
			LoopGuardMaxDuplicates:  2,
			LoopGuardMaxZeroHits:    2,
			MaxParallelTools:        2,
		},
	}

	res, err := engine.Run(context.Background(), req)
	if err != nil {
		t.Fatalf("engine.Run failed: %v", err)
	}

	if res.FinalFinding == nil || res.FinalFinding.Summary != "investigation verified" {
		t.Fatalf("unexpected final finding: %+v", res.FinalFinding)
	}
	if len(res.EvidenceLedger) == 0 || res.EvidenceLedger[0] != "ev-001" {
		t.Fatalf("expected evidence ledger to have ev-001, got: %v", res.EvidenceLedger)
	}
	if res.StepsCompleted != 3 {
		t.Fatalf("expected 3 completed steps, got %d", res.StepsCompleted)
	}
}

func TestEngine_ParallelToolExecution(t *testing.T) {
	engine := NewEngine()

	var turnCount int32
	mockInvoker := func(ctx context.Context, system, prompt string) (string, error) {
		turn := atomic.AddInt32(&turnCount, 1)
		if turn == 1 {
			// Call two read-only tools concurrently
			return `{"tools":[{"name":"search_logs","query":"q1"},{"name":"read_log_context","file":"a.log"}]}`, nil
		}
		return `{"result":{"summary":"concurrent search finished","verdict":"supported"}}`, nil
	}

	var parallelCount int32
	var maxParallelObserved int32

	mockExecutor := func(ctx context.Context, call ToolCall) ToolOutcome {
		cur := atomic.AddInt32(&parallelCount, 1)
		for {
			old := atomic.LoadInt32(&maxParallelObserved)
			if cur <= old || atomic.CompareAndSwapInt32(&maxParallelObserved, old, cur) {
				break
			}
		}
		defer atomic.AddInt32(&parallelCount, -1)

		out := `{"status":"ok"}`
		return ToolOutcome{
			Name:       call.Name,
			Output:     []byte(out),
			OutputText: out,
		}
	}

	req := RunRequest{
		SystemPrompt: "system prompt",
		BasePrompt:   "user task",
		SliceLimit:   4,
		ModelInvoker: mockInvoker,
		ToolExecutor: mockExecutor,
		Policy: model.ReActEnginePolicy{
			MaxParallelTools: 4,
		},
	}

	res, err := engine.Run(context.Background(), req)
	if err != nil {
		t.Fatalf("engine.Run failed: %v", err)
	}

	if res.FinalFinding == nil || res.FinalFinding.Summary != "concurrent search finished" {
		t.Fatalf("unexpected final finding: %+v", res.FinalFinding)
	}
}

func TestReAct_CodecHelpers(t *testing.T) {
	text1 := "我需要查看一下日志上下文。\nThought: 观察到了超时错误，需要下钻。\nAction: read_log_window\nAction Input: {\"file_path\": \"ceph-osd.0.log\", \"start_line\": 10, \"end_line\": 20}\n"
	if !IsReActActionMatch(text1) {
		t.Fatalf("expected action match")
	}
	if IsFinalAnswer(text1) {
		t.Fatalf("expected not final answer")
	}

	act, input := ExtractReActAction(text1)
	if act != "read_log_window" {
		t.Fatalf("unexpected action: %s", act)
	}
	if input != `{"file_path": "ceph-osd.0.log", "start_line": 10, "end_line": 20}` {
		t.Fatalf("unexpected input: %s", input)
	}

	thought := ExtractReActThought(text1)
	if thought != "观察到了超时错误，需要下钻。" {
		t.Fatalf("unexpected thought: %s", thought)
	}

	text2 := "排查发现确实存在心跳超时。\nFinal Answer: 集群因为 OSD.1 崩溃导致心跳无响应。"
	if !IsFinalAnswer(text2) {
		t.Fatalf("expected final answer")
	}
	act2, _ := ExtractReActAction(text2)
	if act2 != "" {
		t.Fatalf("expected empty action for final answer, got: %s", act2)
	}
	report := ExtractReActFinalReport(text2)
	if report != "集群因为 OSD.1 崩溃导致心跳无响应。" {
		t.Fatalf("unexpected report: %s", report)
	}

	// Test IsIncompleteToolJSON
	if !IsIncompleteToolJSON(`{"file": "test.log"`) {
		t.Fatalf("expected incomplete for unclosed brace")
	}
	if IsIncompleteToolJSON(`{"file": "test.log"}`) {
		t.Fatalf("expected complete for valid JSON")
	}
}
