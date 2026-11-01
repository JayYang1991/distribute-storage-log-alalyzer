package diagnosis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/react"
)

func TestReAct_BatchParallelTools(t *testing.T) {
	task := Task{
		JobID: "job-1",
		Run:   model.DiagnosisRun{ID: "run-1"},
		Issue: model.DiagnosisIssue{ID: "issue-1", Kind: "component"},
		Agent: model.DiagnosisAgent{ID: "agent-1", Name: "Expert", Executor: "builtin"},
		ReActPolicy: &model.ReActEnginePolicy{
			MaxParallelTools: 4,
		},
	}

	callCount := int32(0)
	concurrencyPeak := int32(0)
	currentConcurrent := int32(0)

	stepCount := 0
	complete := func(ctx context.Context, system, prompt string) (string, error) {
		stepCount++
		if stepCount == 1 {
			// 返回批量并行工具调用，参数完全符合 ToolRequest 规范
			return `{"tools":[{"name":"search_logs","query":"error"},{"name":"read_log_context","file":"test.log","start_line":10}],"memory":"searching and reading context"}`, nil
		}
		// 第二步返回最终结果
		return `{"result":{"summary":"分析完成","verdict":"insufficient","memory":"已查证","unknowns":["无更多日志"]}}`, nil
	}

	tool := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		cur := atomic.AddInt32(&currentConcurrent, 1)
		for {
			peak := atomic.LoadInt32(&concurrencyPeak)
			if cur <= peak || atomic.CompareAndSwapInt32(&concurrencyPeak, peak, cur) {
				break
			}
		}
		time.Sleep(10 * time.Millisecond) // 模拟轻微延迟以便观察并发
		atomic.AddInt32(&currentConcurrent, -1)
		atomic.AddInt32(&callCount, 1)

		if req.Name == "search_logs" {
			return json.RawMessage(`{"matches":[{"line":10,"text":"error event"}],"match_count":1}`), nil
		}
		return json.RawMessage(`{"content":"context around line 10"}`), nil
	}

	checkpoint := func(memory, phase string, logChunk ...string) error {
		return nil
	}

	finding, err := Execute(context.Background(), task, complete, tool, checkpoint)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if finding.Summary != "分析完成" {
		t.Errorf("expected summary '分析完成', got %q", finding.Summary)
	}
	if atomic.LoadInt32(&callCount) != 2 {
		t.Errorf("expected 2 tool calls, got %d", callCount)
	}
}

func TestReAct_LoopGuardDuplicates(t *testing.T) {
	pol := model.DefaultReActEnginePolicy()
	pol.LoopGuardMaxDuplicates = 2
	pol.MaxStepsPerSlice = 10
	task := Task{
		JobID:       "job-1",
		Run:         model.DiagnosisRun{ID: "run-1"},
		Issue:       model.DiagnosisIssue{ID: "issue-1", Kind: "component"},
		Agent:       model.DiagnosisAgent{ID: "agent-1", Name: "Expert", Executor: "builtin"},
		ReActPolicy: &pol,
	}

	realToolCalls := 0
	completeCalls := 0
	lastPrompt := ""

	complete := func(ctx context.Context, system, prompt string) (string, error) {
		completeCalls++
		lastPrompt = prompt
		if completeCalls <= 4 {
			// 连续发起完全相同参数的请求
			return `{"tool":{"name":"search_logs","query":"same_keyword"},"memory":"searching same"}`, nil
		}
		return `{"result":{"summary":"结束分析","verdict":"insufficient","memory":"mem","unknowns":["无相关证据"]}}`, nil
	}

	tool := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		realToolCalls++
		return json.RawMessage(`{"match_count":1,"matches":[{"line":1}]}`), nil
	}

	checkpoint := func(memory, phase string, logChunk ...string) error {
		return nil
	}

	finding, err := Execute(context.Background(), task, complete, tool, checkpoint)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if finding.Summary != "结束分析" {
		t.Errorf("expected summary '结束分析', got %q", finding.Summary)
	}
	// 前 2 次调用实际放行到底层 tool，第 3、4 次应被 LoopGuard 拦截短路
	if realToolCalls > 2 {
		t.Errorf("expected at most 2 real tool calls due to LoopGuard, but got %d", realToolCalls)
	}
	if !strings.Contains(lastPrompt, "LOOP GUARD BLOCKED") && !strings.Contains(lastPrompt, "死循环拦截") {
		t.Errorf("expected prompt to contain LoopGuard blocked message, got:\n%s", lastPrompt)
	}
}

func TestReAct_LoopGuardZeroHitsMeltdown(t *testing.T) {
	pol := model.DefaultReActEnginePolicy()
	pol.LoopGuardMaxZeroHits = 3
	pol.MaxStepsPerSlice = 10
	task := Task{
		JobID:       "job-1",
		Run:         model.DiagnosisRun{ID: "run-1"},
		Issue:       model.DiagnosisIssue{ID: "issue-1", Kind: "component"},
		Agent:       model.DiagnosisAgent{ID: "agent-1", Name: "Expert", Executor: "builtin"},
		ReActPolicy: &pol,
	}

	step := 0
	lastPrompt := ""
	complete := func(ctx context.Context, system, prompt string) (string, error) {
		step++
		lastPrompt = prompt
		if step <= 4 {
			// 发起不同关键词但全部返回 0 命中的搜索
			return fmt.Sprintf(`{"tool":{"name":"search_logs","query":"keyword_%d"},"memory":"trying keyword"}`, step), nil
		}
		return `{"result":{"summary":"确认日志缺失","verdict":"insufficient","memory":"mem","unknowns":["无日志命中"]}}`, nil
	}

	toolCalls := 0
	tool := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		toolCalls++
		// 总是返回 0 命中
		return json.RawMessage(`{"match_count":0,"matches":[]}`), nil
	}

	checkpoint := func(memory, phase string, logChunk ...string) error {
		return nil
	}

	finding, err := Execute(context.Background(), task, complete, tool, checkpoint)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if finding.Summary != "确认日志缺失" {
		t.Errorf("expected finding summary '确认日志缺失', got %q", finding.Summary)
	}
	// 前 3 次放行，第 4 次触发连续 0 命中熔断短路
	if toolCalls > 3 {
		t.Errorf("expected at most 3 real tool calls due to zero hits meltdown, got %d", toolCalls)
	}
	if !strings.Contains(lastPrompt, "ZERO HITS MELTDOWN") && !strings.Contains(lastPrompt, "零命中熔断") {
		t.Errorf("expected prompt to contain Zero Hits Meltdown warning, got:\n%s", lastPrompt)
	}
}

func TestReAct_TieredObservationMaskingAndLedger(t *testing.T) {
	pol := model.DefaultReActEnginePolicy()
	pol.ObsMaskHotTurns = 2
	pol.ObsMaskThresholdBytes = 500 // 合法阈值
	pol.MaxStepsPerSlice = 10
	task := Task{
		JobID:       "job-1",
		Run:         model.DiagnosisRun{ID: "run-1"},
		Issue:       model.DiagnosisIssue{ID: "issue-1", Kind: "component"},
		Agent:       model.DiagnosisAgent{ID: "agent-1", Name: "Expert", Executor: "builtin"},
		ReActPolicy: &pol,
	}

	step := 0
	var finalPrompt string
	complete := func(ctx context.Context, system, prompt string) (string, error) {
		step++
		finalPrompt = prompt
		if step == 1 {
			// 第一轮：输出包含真实证据 ev-first-101
			return `{"tool":{"name":"search_logs","query":"q1"},"memory":"found ev-first-101"}`, nil
		}
		if step == 2 {
			// 第二轮：大输出
			return `{"tool":{"name":"search_logs","query":"q2"},"memory":"searching q2"}`, nil
		}
		if step == 3 {
			// 第三轮：大输出
			return `{"tool":{"name":"search_logs","query":"q3"},"memory":"searching q3"}`, nil
		}
		if step == 4 {
			// 第四轮：此时第一轮已超过 ObsMaskHotTurns(2)，应当被折叠
			return `{"tool":{"name":"search_logs","query":"q4"},"memory":"searching q4"}`, nil
		}
		return `{"result":{"summary":"推演成功","verdict":"insufficient","memory":"mem","unknowns":["完成"]}}`, nil
	}

	tool := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		// 返回超过 500 字节的大字符串，并注入证据 ID
		longPadding := strings.Repeat("ABCDEFGHIJ", 120) // 1200 字节
		return json.RawMessage(fmt.Sprintf(`{"match_count":1,"evidence_id":"ev-tool-%s","data":"%s"}`, req.Name, longPadding)), nil
	}

	checkpoint := func(memory, phase string, logChunk ...string) error {
		return nil
	}

	finding, err := Execute(context.Background(), task, complete, tool, checkpoint)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if finding.Summary != "推演成功" {
		t.Errorf("expected finding summary '推演成功', got %q", finding.Summary)
	}

	// 验证常驻证据账本中包含登记的证据
	if !strings.Contains(finalPrompt, "VERIFIED EVIDENCE LEDGER") && !strings.Contains(finalPrompt, "已确认有效证据账本") {
		t.Errorf("expected prompt to contain VERIFIED EVIDENCE LEDGER section")
	}
	if !strings.Contains(finalPrompt, "ev-first-101") {
		t.Errorf("expected prompt to retain permanent evidence ev-first-101 in ledger")
	}
	// 验证历史轮次折叠标记
	if !strings.Contains(finalPrompt, "已折叠") && !strings.Contains(finalPrompt, "历史观测数据") {
		t.Errorf("expected prompt to contain collapsed observation note, got prompt:\n%s", finalPrompt)
	}
}

func TestReAct_SoftDeadlineAndHardStepLimit(t *testing.T) {
	pol := model.DefaultReActEnginePolicy()
	pol.MaxStepsPerSlice = 5
	pol.SoftDeadlineWarnSteps = 2
	task := Task{
		JobID:       "job-1",
		Run:         model.DiagnosisRun{ID: "run-1"},
		Issue:       model.DiagnosisIssue{ID: "issue-1", Kind: "component"},
		Agent:       model.DiagnosisAgent{ID: "agent-1", Name: "Expert", Executor: "builtin"},
		ReActPolicy: &pol,
	}

	step := 0
	var receivedPrompts []string
	complete := func(ctx context.Context, system, prompt string) (string, error) {
		step++
		receivedPrompts = append(receivedPrompts, prompt)
		// 试图一直在最后一步还在请求工具
		if step < 5 {
			return fmt.Sprintf(`{"tool":{"name":"search_logs","query":"step_%d"},"memory":"stepping"}`, step), nil
		}
		// 第 5 步被硬限制拦截后，第 6 步给出合法结果
		if strings.Contains(prompt, "HARD STEP LIMIT REACHED") || strings.Contains(prompt, "步数预算耗尽") {
			return `{"result":{"summary":"预算耗尽及时收敛","verdict":"insufficient","memory":"mem","unknowns":["未完事项"]}}`, nil
		}
		return `{"tool":{"name":"search_logs","query":"should_be_blocked"},"memory":"greedy"}`, nil
	}

	tool := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		return json.RawMessage(`{"match_count":1,"matches":[{"line":1}]}`), nil
	}

	checkpoint := func(memory, phase string, logChunk ...string) error {
		return nil
	}

	finding, err := Execute(context.Background(), task, complete, tool, checkpoint)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if finding.Summary != "预算耗尽及时收敛" {
		t.Errorf("expected finding summary '预算耗尽及时收敛', got %q", finding.Summary)
	}

	// 检查软截止期警示提示
	foundSoftWarn := false
	for _, p := range receivedPrompts {
		if strings.Contains(p, "BUDGET DEADLINE WARNING") || strings.Contains(p, "预算警示") {
			foundSoftWarn = true
			break
		}
	}
	if !foundSoftWarn {
		t.Errorf("expected to find soft deadline warning before hard step limit")
	}
}

func TestReAct_InLoopValidationSelfHealing(t *testing.T) {
	task := Task{
		JobID: "job-1",
		Run:   model.DiagnosisRun{ID: "run-1"},
		Issue: model.DiagnosisIssue{ID: "issue-1", Kind: "component"},
		Agent: model.DiagnosisAgent{ID: "agent-1", Name: "Expert", Executor: "builtin"},
		ReActPolicy: &model.ReActEnginePolicy{
			InLoopValidationRetries: 2,
		},
		ValidateResult: func(f model.DiagnosisFinding) error {
			if len(f.Unknowns) == 0 {
				return errors.New("insufficient verdict must declare missing unknowns")
			}
			return nil
		},
	}

	step := 0
	var receivedPromptAfterRejection string
	complete := func(ctx context.Context, system, prompt string) (string, error) {
		step++
		if step == 1 {
			// 第一次返回一个有缺陷的 result（缺少 unknowns，触发 ValidateResult 报错）
			return `{"result":{"summary":"初步结论","verdict":"insufficient","memory":"mem","unknowns":[]}}`, nil
		}
		receivedPromptAfterRejection = prompt
		// 第二次自愈纠正：补齐 unknowns
		return `{"result":{"summary":"修复后结论","verdict":"insufficient","memory":"mem","unknowns":["确实缺少网络日志"]}}`, nil
	}

	tool := func(ctx context.Context, req ToolRequest) (json.RawMessage, error) {
		return json.RawMessage(`{}`), nil
	}

	checkpoint := func(memory, phase string, logChunk ...string) error {
		return nil
	}

	finding, err := Execute(context.Background(), task, complete, tool, checkpoint)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if finding.Summary != "修复后结论" {
		t.Errorf("expected finding summary '修复后结论', got %q", finding.Summary)
	}
	if !strings.Contains(receivedPromptAfterRejection, "IN-LOOP VALIDATION FAILED") && !strings.Contains(receivedPromptAfterRejection, "交付结果校验未通过") {
		t.Errorf("expected prompt to contain validation rejection detail, got:\n%s", receivedPromptAfterRejection)
	}
}

// TestReAct_LoopGuard_ConcurrencySafe 看护 LoopGuard 在高并发批量工具执行下的多线程安全性（杜绝 concurrent map writes）
func TestReAct_LoopGuard_ConcurrencySafe(t *testing.T) {
	lg := react.NewLoopGuard(3, 5, isSearchTool)

	var wg sync.WaitGroup
	workers := 20
	iterations := 100

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			for i := 0; i < iterations; i++ {
				call := react.ToolCall{
					Name:     "search_logs",
					InputRaw: fmt.Sprintf(`{"query":"query-%d"}`, (workerID*17+i)%10),
				}
				blocked, _ := lg.CheckCall(call)
				_ = blocked

				res := []byte(`{"matches":[],"match_count":0}`)
				if i%2 == 0 {
					res = []byte(`{"matches":[{"text":"found"}],"match_count":1}`)
				}
				lg.RecordResult(call, res, nil)
			}
		}(w)
	}

	wg.Wait()
}
