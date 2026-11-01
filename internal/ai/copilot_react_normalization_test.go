package ai

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"

	"dist-log-analyzer/internal/model"
	"dist-log-analyzer/internal/react"
)

func TestCopilot_ReActNormalization_MultiStepReasoning(t *testing.T) {
	engine := react.NewEngine()

	var turnCount int32
	mockInvoker := func(ctx context.Context, system, prompt string) (string, error) {
		turn := atomic.AddInt32(&turnCount, 1)
		switch turn {
		case 1:
			return "Thought: 用户正在排查 osd.2 读写超时，先通过 list_archive_files 查询文件\nAction: list_archive_files\nAction Input: {}\n", nil
		case 2:
			return "Thought: 已知存在 ceph-osd.2.log，调用 read_log_context 检索错误行\nAction: read_log_context\nAction Input: {\"file\":\"ceph-osd.2.log\",\"start_line\":10}\n", nil
		case 3:
			return "Thought: 经查证，第 12 行出现物理磁盘坏道错误，直接给出排查结论\nFinal Answer: 本次故障由于 osd.2 所在存储磁盘 /dev/nvme0n1 产生大量物理扇区坏道，导致心跳阻塞，建议立即下线更换坏盘并触发数据重平衡。\n", nil
		default:
			return "Final Answer: 排查完毕", nil
		}
	}

	mockToolExecutor := func(ctx context.Context, call react.ToolCall) react.ToolOutcome {
		switch call.Name {
		case "list_archive_files":
			out := `{"files":["ceph-osd.2.log","ceph-mon.a.log"]}`
			return react.ToolOutcome{
				Name:       call.Name,
				InputRaw:   call.InputRaw,
				Output:     []byte(out),
				OutputText: out,
				Status:     "success",
			}
		case "read_log_context":
			out := `{"lines":[{"num":12,"text":"CRITICAL I/O error on device nvme0n1 sector 4882812"}]}`
			return react.ToolOutcome{
				Name:       call.Name,
				InputRaw:   call.InputRaw,
				Output:     []byte(out),
				OutputText: out,
				Status:     "success",
			}
		default:
			return react.ToolOutcome{
				Name:        call.Name,
				OutputText:  "tool not found",
				ErrorString: "tool not found",
				Status:      "failed",
			}
		}
	}

	currentStep := 0
	sink := copilotStepSink{step: &currentStep}

	req := react.RunRequest{
		SystemPrompt: "你是一位分布式系统专家级 AI 运维排障助手 (AI SRE Copilot)。",
		BasePrompt:   "为什么 osd.2 会发生读写超时？",
		SliceLimit:   4,
		Policy:       model.DefaultCopilotReActPolicy(),
		Codec:        &copilotCodec{currentStep: &currentStep, maxSteps: 4},
		ModelInvoker: mockInvoker,
		ToolExecutor: mockToolExecutor,
		EventSink:    sink,
	}

	runRes, err := engine.Run(context.Background(), req)
	if err != nil {
		t.Fatalf("Copilot ReAct Engine run failed: %v", err)
	}

	if runRes.FinalStep == nil || !runRes.FinalStep.IsFinal {
		t.Fatalf("expected final deliverable step, got: %+v", runRes.FinalStep)
	}

	if !strings.Contains(runRes.FinalStep.FinalText, "物理扇区坏道") {
		t.Fatalf("expected conclusion about bad sectors, got: %s", runRes.FinalStep.FinalText)
	}

	if len(runRes.Traces) != 2 {
		t.Fatalf("expected 2 ReAct traces, got %d: %v", len(runRes.Traces), runRes.Traces)
	}

	if !strings.Contains(runRes.Traces[0], "list_archive_files") {
		t.Errorf("trace 0 missing tool name: %s", runRes.Traces[0])
	}
	if !strings.Contains(runRes.Traces[1], "CRITICAL I/O error") {
		t.Errorf("trace 1 missing observation: %s", runRes.Traces[1])
	}
}

func TestCopilot_ReActNormalization_LoopGuardProtection(t *testing.T) {
	engine := react.NewEngine()

	// 模拟模型陷入死循环，连续发起相同参数的探针查询
	mockInvoker := func(ctx context.Context, system, prompt string) (string, error) {
		if strings.Contains(prompt, "LOOP GUARD BLOCKED") || strings.Contains(prompt, "死循环拦截") {
			return "Final Answer: 检测到工具查询死循环，根据已有信息终止排查并告警。", nil
		}
		return "Thought: 检查 osd.2 日志\nAction: search_logs\nAction Input: {\"query\":\"error\"}\n", nil
	}

	mockToolExecutor := func(ctx context.Context, call react.ToolCall) react.ToolOutcome {
		out := `{"match_count":0,"matches":[]}`
		return react.ToolOutcome{
			Name:       call.Name,
			InputRaw:   call.InputRaw,
			Output:     []byte(out),
			OutputText: out,
			Status:     "success",
		}
	}

	policy := model.DefaultCopilotReActPolicy()
	policy.LoopGuardMaxDuplicates = 2
	policy.LoopGuardMaxZeroHits = 2

	currentStep := 0
	sink := copilotStepSink{step: &currentStep}

	req := react.RunRequest{
		SystemPrompt: "AI Copilot System",
		BasePrompt:   "排查异常",
		SliceLimit:   5,
		Policy:       policy,
		Codec:        &copilotCodec{currentStep: &currentStep, maxSteps: 5},
		ModelInvoker: mockInvoker,
		ToolExecutor: mockToolExecutor,
		EventSink:    sink,
	}

	runRes, err := engine.Run(context.Background(), req)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if runRes.FinalStep == nil || !strings.Contains(runRes.FinalStep.FinalText, "终止排查并告警") {
		t.Fatalf("expected loop guard self-healing final text, got: %+v", runRes.FinalStep)
	}
}
